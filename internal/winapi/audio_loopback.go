package winapi

import (
	"encoding/binary"
	"math"
	"runtime"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/moutend/go-wca/pkg/wca"
)

// StreamSystemAudio captures Windows desktop playback audio natively via WASAPI Loopback
// and invokes onPacket with binary 0x04 frames:
//   [0]      0x04 (system audio)
//   [1..3]   uint16 BE sampleRate / 100 (e.g. 480 = 48000 Hz)
//   [3]      uint8  channels (1 or 2)
//   [4..]    int16 LE interleaved PCM samples
func StreamSystemAudio(stopCh <-chan struct{}, onPacket func(pkt []byte)) error {
	doneErr := make(chan error, 1)

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer func() {
			if r := recover(); r != nil {
				_ = r
			}
		}()

		if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err != nil {
			doneErr <- err
			return
		}
		defer ole.CoUninitialize()

		var mmde *wca.IMMDeviceEnumerator
		if err := wca.CoCreateInstance(wca.CLSID_MMDeviceEnumerator, 0, wca.CLSCTX_ALL, wca.IID_IMMDeviceEnumerator, &mmde); err != nil {
			doneErr <- err
			return
		}
		defer mmde.Release()

		var mmd *wca.IMMDevice
		if err := mmde.GetDefaultAudioEndpoint(wca.ERender, wca.EConsole, &mmd); err != nil {
			doneErr <- err
			return
		}
		defer mmd.Release()

		var ac *wca.IAudioClient
		if err := mmd.Activate(wca.IID_IAudioClient, wca.CLSCTX_ALL, nil, &ac); err != nil {
			doneErr <- err
			return
		}
		defer ac.Release()

		var wfx *wca.WAVEFORMATEX
		if err := ac.GetMixFormat(&wfx); err != nil {
			doneErr <- err
			return
		}
		defer ole.CoTaskMemFree(uintptr(unsafe.Pointer(wfx)))

		// 40ms buffer in 100ns units
		const bufDur = wca.REFERENCE_TIME(400000)
		if err := ac.Initialize(wca.AUDCLNT_SHAREMODE_SHARED, wca.AUDCLNT_STREAMFLAGS_LOOPBACK, bufDur, 0, wfx, nil); err != nil {
			doneErr <- err
			return
		}

		var acc *wca.IAudioCaptureClient
		if err := ac.GetService(wca.IID_IAudioCaptureClient, &acc); err != nil {
			doneErr <- err
			return
		}
		defer acc.Release()

		if err := ac.Start(); err != nil {
			doneErr <- err
			return
		}
		defer ac.Stop()

		sampleRate := wfx.NSamplesPerSec
		srcChannels := int(wfx.NChannels)
		bitsPerSample := int(wfx.WBitsPerSample)
		outChannels := srcChannels
		if outChannels > 2 {
			outChannels = 2
		}
		if outChannels < 1 {
			outChannels = 1
		}
		srCode := uint16(sampleRate / 100)

		doneErr <- nil

		ticker := time.NewTicker(12 * time.Millisecond)
		defer ticker.Stop()

		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
			}

			for {
				var packetFrames uint32
				if err := acc.GetNextPacketSize(&packetFrames); err != nil || packetFrames == 0 {
					break
				}
				var dataPtr *byte
				var framesToRead uint32
				var flags uint32
				if err := acc.GetBuffer(&dataPtr, &framesToRead, &flags, nil, nil); err != nil {
					break
				}

				if framesToRead > 0 && (flags&wca.AUDCLNT_BUFFERFLAGS_SILENT) == 0 && dataPtr != nil {
					pkt := encodeLoopbackPCM(dataPtr, int(framesToRead), srcChannels, outChannels, bitsPerSample, srCode)
					if len(pkt) > 4 && onPacket != nil {
						onPacket(pkt)
					}
				}
				_ = acc.ReleaseBuffer(framesToRead)
			}
		}
	}()

	return <-doneErr
}

func encodeLoopbackPCM(dataPtr *byte, frames, srcCh, outCh, bps int, srCode uint16) []byte {
	if frames <= 0 || srcCh <= 0 {
		return nil
	}
	bytesPerSample := bps / 8
	if bytesPerSample != 4 && bytesPerSample != 2 {
		return nil
	}
	rawLen := frames * srcCh * bytesPerSample
	raw := unsafe.Slice(dataPtr, rawLen)

	pkt := make([]byte, 4+frames*outCh*2)
	pkt[0] = 0x04
	binary.BigEndian.PutUint16(pkt[1:3], srCode)
	pkt[3] = byte(outCh)

	hasSignal := false
	outPos := 4
	if bytesPerSample == 4 {
		// Standard Windows WASAPI shared mix format: 32-bit IEEE float
		for f := 0; f < frames; f++ {
			base := f * srcCh * 4
			for c := 0; c < outCh; c++ {
				off := base + c*4
				bits := binary.LittleEndian.Uint32(raw[off : off+4])
				val := math.Float32frombits(bits)
				if val > 1.0 {
					val = 1.0
				} else if val < -1.0 {
					val = -1.0
				}
				s16 := int16(val * 32767.0)
				if s16 > 12 || s16 < -12 {
					hasSignal = true
				}
				binary.LittleEndian.PutUint16(pkt[outPos:outPos+2], uint16(s16))
				outPos += 2
			}
		}
	} else {
		// 16-bit signed PCM
		for f := 0; f < frames; f++ {
			base := f * srcCh * 2
			for c := 0; c < outCh; c++ {
				off := base + c*2
				u16 := binary.LittleEndian.Uint16(raw[off : off+2])
				s16 := int16(u16)
				if s16 > 12 || s16 < -12 {
					hasSignal = true
				}
				binary.LittleEndian.PutUint16(pkt[outPos:outPos+2], u16)
				outPos += 2
			}
		}
	}
	if !hasSignal {
		return nil // Skip digital silence to save Wi-Fi airtime
	}
	return pkt
}
