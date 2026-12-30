package winapi

import (
	"encoding/binary"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/go-ole/go-ole"
)

var (
	mfplatDLL = syscall.NewLazyDLL("mfplat.dll")

	procMFStartup            = mfplatDLL.NewProc("MFStartup")
	procMFShutdown           = mfplatDLL.NewProc("MFShutdown")
	procMFCreateMediaType    = mfplatDLL.NewProc("MFCreateMediaType")
	procMFCreateSample       = mfplatDLL.NewProc("MFCreateSample")
	procMFCreateMemoryBuffer = mfplatDLL.NewProc("MFCreateMemoryBuffer")
)

const (
	mfVersion                   = 0x00020070 // MF_SDK_VERSION=2, MF_API_VERSION=0x0070
	mfStartupLite               = 1
	mfETransformNeedMoreInput   = 0xC00D6D72
	mfETransformStreamChange    = 0xC00D6D61
	mftMessageNotifyBeginStream = 0x10000000
	mftMessageNotifyStartStream = 0x10000003
	mftMessageCommandFlush      = 0x00000000
	mftOutputStreamProvidesSamp = 0x00000100
	mftOutputStreamCanProvide   = 0x00000200

	mfVideoInterlaceProgressive = 2
	avEncH264VProfileBase       = 66
	avEncRateControlCBR         = 0

	vtBool = 11
	vtUI4  = 19
)

var (
	clsidCMSH264EncoderMFT = ole.NewGUID("{6ca50344-051a-4ded-9779-a43305165e35}")
	iidIMFTransform        = ole.NewGUID("{bf94c121-5b05-4e6f-8000-ba598961414d}")
	iidICodecAPI           = ole.NewGUID("{901db4c7-31ce-41a2-85dc-8fa0bf41b8da}")

	mfMediaTypeVideo = ole.NewGUID("{73646976-0000-0010-8000-00aa00389b71}")
	mfVideoFmtH264   = ole.NewGUID("{34363248-0000-0010-8000-00aa00389b71}")
	mfVideoFmtNV12   = ole.NewGUID("{3231564e-0000-0010-8000-00aa00389b71}")

	mfMTMajorType     = ole.NewGUID("{48eba18e-f8c9-4687-bf11-0a74c9f96a8f}")
	mfMTSubtype       = ole.NewGUID("{f7e34c9a-42e8-4714-b74b-cb29d72c35e5}")
	mfMTAvgBitrate    = ole.NewGUID("{20332624-fb0d-4d9e-bd0d-cbf6786c102e}")
	mfMTFrameSize     = ole.NewGUID("{1652c33d-d6b2-4012-b834-72030849a37d}")
	mfMTFrameRate     = ole.NewGUID("{c459a2e8-3d2c-4e44-b132-fee5156c7bb0}")
	mfMTInterlaceMode = ole.NewGUID("{e2724bb8-e676-4806-b4b2-a8d6efb44ccd}")
	mfMTMPEG2Profile  = ole.NewGUID("{ad76a80b-2d5c-4e0b-b375-64e520137036}")

	codecAPILowLatency      = ole.NewGUID("{9c27891a-ed7a-40e1-88e8-b22727a024ee}")
	codecAPIRateControlMode = ole.NewGUID("{1c0608e9-370c-4710-8a58-cb6181c42423}")
	codecAPIMeanBitRate     = ole.NewGUID("{f7222374-2144-4815-b550-a37f8e12ee52}")
	codecAPIMaxBitRate      = ole.NewGUID("{9651eae4-39b9-4ebf-85ef-d7f444ec7465}")
	codecAPIBufferSize      = ole.NewGUID("{0db96574-b6a4-4c8b-8106-3773de0310cd}")
	codecAPIGOPSize         = ole.NewGUID("{95f31b26-95a4-41aa-9303-246a7fc6eef1}")
	codecAPIBPictureCount   = ole.NewGUID("{8d390aac-dc5c-4200-b57f-814d04babab2}")
	codecAPIQualityVsSpeed  = ole.NewGUID("{98332df8-03cd-476b-89fa-3f9e442dec9f}")
	codecAPIForceKeyFrame   = ole.NewGUID("{398c1b98-8353-475a-9ef2-8f265d260345}")
)

type comVariant struct {
	vt  uint16
	r1  uint16
	r2  uint16
	r3  uint16
	val uint64
	pad uint64
}

type mftOutputStreamInfo struct {
	dwFlags     uint32
	cbSize      uint32
	cbAlignment uint32
}

type mftOutputDataBuffer struct {
	dwStreamID uint32
	_pad0      uint32
	pSample    uintptr
	dwStatus   uint32
	_pad1      uint32
	pEvents    uintptr
}

func comMethod(obj uintptr, slot int) uintptr {
	vtbl := *(*uintptr)(unsafe.Pointer(obj))
	return *(*uintptr)(unsafe.Pointer(vtbl + uintptr(slot)*unsafe.Sizeof(uintptr(0))))
}

func comRelease(obj uintptr) {
	if obj != 0 {
		_, _, _ = syscall.SyscallN(comMethod(obj, 2), obj)
	}
}

func comQueryInterface(obj uintptr, iid *ole.GUID) (uintptr, bool) {
	var out uintptr
	hr, _, _ := syscall.SyscallN(comMethod(obj, 0), obj, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	if int32(hr) < 0 || out == 0 {
		return 0, false
	}
	return out, true
}

func mfAttrSetUINT32(attr uintptr, key *ole.GUID, val uint32) int32 {
	hr, _, _ := syscall.SyscallN(comMethod(attr, 21), attr, uintptr(unsafe.Pointer(key)), uintptr(val))
	return int32(hr)
}

func mfAttrSetUINT64(attr uintptr, key *ole.GUID, val uint64) int32 {
	hr, _, _ := syscall.SyscallN(comMethod(attr, 22), attr, uintptr(unsafe.Pointer(key)), uintptr(val))
	return int32(hr)
}

func mfAttrSetGUID(attr uintptr, key *ole.GUID, val *ole.GUID) int32 {
	hr, _, _ := syscall.SyscallN(comMethod(attr, 24), attr, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(val)))
	return int32(hr)
}

func codecAPISetUI4(api uintptr, key *ole.GUID, val uint32) int32 {
	v := comVariant{vt: vtUI4, val: uint64(val)}
	hr, _, _ := syscall.SyscallN(comMethod(api, 9), api, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&v)))
	return int32(hr)
}

func codecAPISetBool(api uintptr, key *ole.GUID, val bool) int32 {
	var b uint64
	if val {
		b = 0xFFFF // VARIANT_TRUE
	}
	v := comVariant{vt: vtBool, val: b}
	hr, _, _ := syscall.SyscallN(comMethod(api, 9), api, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&v)))
	return int32(hr)
}

func packUint64(hi, lo uint32) uint64 {
	return (uint64(hi) << 32) | uint64(lo)
}

type h264Req struct {
	op       int // 1=encode, 2=bitrate, 3=close
	nv12     []byte
	forceIDR bool
	tsMs     int64
	bitrate  uint32
	respCh   chan h264Resp
}

type h264Resp struct {
	data  []byte
	isIDR bool
	err   error
}

// H264Encoder wraps Windows Media Foundation's native H.264 MFT on a dedicated COM OS thread
// with ultra-low-latency Constrained Baseline profile (zero B-frames) and instant IDR forcing.
type H264Encoder struct {
	Width   int
	Height  int
	FPS     int
	Bitrate uint32

	reqCh     chan h264Req
	closeOnce sync.Once
	closed    bool

	nv12Buf []byte
	workers int
}

func NewH264Encoder(width, height, fps int, bitrate uint32) (*H264Encoder, error) {
	// H.264 NV12 requires even dimensions
	width &^= 1
	height &^= 1
	if width < 64 || height < 64 {
		return nil, fmt.Errorf("invalid H.264 dimensions %dx%d", width, height)
	}
	if fps < 5 {
		fps = 30
	}
	if bitrate < 400_000 {
		bitrate = 400_000
	}

	enc := &H264Encoder{
		Width:   width,
		Height:  height,
		FPS:     fps,
		Bitrate: bitrate,
		reqCh:   make(chan h264Req, 1),
		nv12Buf: make([]byte, width*height*3/2),
		workers: runtime.NumCPU(),
	}
	if enc.workers > 8 {
		enc.workers = 8
	}
	if enc.workers < 1 {
		enc.workers = 1
	}

	initErrCh := make(chan error, 1)
	go enc.comWorker(initErrCh)
	if err := <-initErrCh; err != nil {
		return nil, err
	}
	return enc, nil
}

func (e *H264Encoder) comWorker(initErrCh chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	defer func() {
		if r := recover(); r != nil {
			select {
			case initErrCh <- fmt.Errorf("mf h264 panic: %v", r):
			default:
			}
		}
	}()

	if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err != nil {
		initErrCh <- fmt.Errorf("CoInitializeEx: %w", err)
		return
	}
	defer ole.CoUninitialize()

	if err := mfplatDLL.Load(); err != nil {
		initErrCh <- fmt.Errorf("mfplat.dll unavailable: %w", err)
		return
	}
	hr, _, _ := procMFStartup.Call(mfVersion, mfStartupLite)
	if int32(hr) < 0 {
		initErrCh <- fmt.Errorf("MFStartup failed: 0x%08x", uint32(hr))
		return
	}
	defer procMFShutdown.Call()

	unk, err := ole.CreateInstance(clsidCMSH264EncoderMFT, iidIMFTransform)
	if err != nil || unk == nil {
		initErrCh <- fmt.Errorf("CreateInstance CMSH264EncoderMFT failed: %v", err)
		return
	}
	mft := uintptr(unsafe.Pointer(unk))
	defer comRelease(mft)

	codecAPI, hasCodecAPI := comQueryInterface(mft, iidICodecAPI)
	if hasCodecAPI {
		defer comRelease(codecAPI)
	}

	// Enable MF_LOW_LATENCY on MFT attributes AND ICodecAPI BEFORE media type negotiation
	// so CMSH264EncoderMFT disables its internal reorder/lookahead queue (true 1-in, 1-out zero-latency!).
	var mftAttr uintptr
	hr, _, _ = syscall.SyscallN(comMethod(mft, 8), mft, uintptr(unsafe.Pointer(&mftAttr))) // GetAttributes
	if int32(hr) >= 0 && mftAttr != 0 {
		mfAttrSetUINT32(mftAttr, codecAPILowLatency, 1)
		comRelease(mftAttr)
	}
	if hasCodecAPI {
		codecAPISetBool(codecAPI, codecAPILowLatency, true)
		codecAPISetUI4(codecAPI, codecAPIBPictureCount, 0)
		codecAPISetUI4(codecAPI, codecAPIQualityVsSpeed, 0)
	}

	// Step 1: Set Output Type (H.264 Constrained Baseline, Progressive, CBR) BEFORE Input Type
	var outType uintptr
	hr, _, _ = procMFCreateMediaType.Call(uintptr(unsafe.Pointer(&outType)))
	if int32(hr) < 0 || outType == 0 {
		initErrCh <- fmt.Errorf("MFCreateMediaType(out) failed: 0x%08x", uint32(hr))
		return
	}
	mfAttrSetGUID(outType, mfMTMajorType, mfMediaTypeVideo)
	mfAttrSetGUID(outType, mfMTSubtype, mfVideoFmtH264)
	mfAttrSetUINT32(outType, mfMTAvgBitrate, e.Bitrate)
	mfAttrSetUINT32(outType, mfMTInterlaceMode, mfVideoInterlaceProgressive)
	mfAttrSetUINT64(outType, mfMTFrameSize, packUint64(uint32(e.Width), uint32(e.Height)))
	mfAttrSetUINT64(outType, mfMTFrameRate, packUint64(uint32(e.FPS), 1))
	mfAttrSetUINT32(outType, mfMTMPEG2Profile, avEncH264VProfileBase)

	hr, _, _ = syscall.SyscallN(comMethod(mft, 16), mft, 0, outType, 0) // SetOutputType
	comRelease(outType)
	if int32(hr) < 0 {
		initErrCh <- fmt.Errorf("MFT SetOutputType(H264) failed: 0x%08x", uint32(hr))
		return
	}

	// Step 2: Set Input Type (NV12)
	var inType uintptr
	hr, _, _ = procMFCreateMediaType.Call(uintptr(unsafe.Pointer(&inType)))
	if int32(hr) < 0 || inType == 0 {
		initErrCh <- fmt.Errorf("MFCreateMediaType(in) failed: 0x%08x", uint32(hr))
		return
	}
	mfAttrSetGUID(inType, mfMTMajorType, mfMediaTypeVideo)
	mfAttrSetGUID(inType, mfMTSubtype, mfVideoFmtNV12)
	mfAttrSetUINT32(inType, mfMTInterlaceMode, mfVideoInterlaceProgressive)
	mfAttrSetUINT64(inType, mfMTFrameSize, packUint64(uint32(e.Width), uint32(e.Height)))
	mfAttrSetUINT64(inType, mfMTFrameRate, packUint64(uint32(e.FPS), 1))

	hr, _, _ = syscall.SyscallN(comMethod(mft, 15), mft, 0, inType, 0) // SetInputType
	comRelease(inType)
	if int32(hr) < 0 {
		initErrCh <- fmt.Errorf("MFT SetInputType(NV12) failed: 0x%08x", uint32(hr))
		return
	}

	// Step 3: Tune ICodecAPI for zero-B-frame real-time low latency + tight VBV buffer (prevents IDR Wi-Fi spikes!)
	if hasCodecAPI {
		codecAPISetBool(codecAPI, codecAPILowLatency, true)
		codecAPISetUI4(codecAPI, codecAPIRateControlMode, avEncRateControlCBR)
		codecAPISetUI4(codecAPI, codecAPIMeanBitRate, e.Bitrate)
		codecAPISetUI4(codecAPI, codecAPIMaxBitRate, (e.Bitrate*5)/4)
		codecAPISetUI4(codecAPI, codecAPIBufferSize, e.Bitrate/8) // Compact VBV keeps IDR frames lean over 2.4 GHz Wi-Fi
		codecAPISetUI4(codecAPI, codecAPIGOPSize, uint32(e.FPS*4))
		codecAPISetUI4(codecAPI, codecAPIBPictureCount, 0)
		codecAPISetUI4(codecAPI, codecAPIQualityVsSpeed, 0) // Fastest encode speed
	}

	// Step 4: Check output stream allocation requirements & begin streaming
	var outInfo mftOutputStreamInfo
	_, _, _ = syscall.SyscallN(comMethod(mft, 7), mft, 0, uintptr(unsafe.Pointer(&outInfo))) // GetOutputStreamInfo
	mftProvidesSample := (outInfo.dwFlags & (mftOutputStreamProvidesSamp | mftOutputStreamCanProvide)) != 0
	outBufSize := outInfo.cbSize
	if outBufSize < uint32(e.Width*e.Height) {
		outBufSize = uint32(e.Width * e.Height)
	}

	_, _, _ = syscall.SyscallN(comMethod(mft, 23), mft, mftMessageNotifyBeginStream, 0)
	_, _, _ = syscall.SyscallN(comMethod(mft, 23), mft, mftMessageNotifyStartStream, 0)

	// Reusable input sample + buffer
	nv12Size := uint32(e.Width * e.Height * 3 / 2)
	var inSample, inBuf uintptr
	hr, _, _ = procMFCreateSample.Call(uintptr(unsafe.Pointer(&inSample)))
	if int32(hr) < 0 || inSample == 0 {
		initErrCh <- fmt.Errorf("MFCreateSample(in) failed: 0x%08x", uint32(hr))
		return
	}
	defer comRelease(inSample)

	hr, _, _ = procMFCreateMemoryBuffer.Call(uintptr(nv12Size), uintptr(unsafe.Pointer(&inBuf)))
	if int32(hr) < 0 || inBuf == 0 {
		initErrCh <- fmt.Errorf("MFCreateMemoryBuffer(in) failed: 0x%08x", uint32(hr))
		return
	}
	defer comRelease(inBuf)
	_, _, _ = syscall.SyscallN(comMethod(inSample, 42), inSample, inBuf) // AddBuffer

	// Reusable output sample + buffer (when MFT doesn't provide its own)
	var outSample, outBuf uintptr
	if !mftProvidesSample {
		hr, _, _ = procMFCreateSample.Call(uintptr(unsafe.Pointer(&outSample)))
		if int32(hr) < 0 || outSample == 0 {
			initErrCh <- fmt.Errorf("MFCreateSample(out) failed: 0x%08x", uint32(hr))
			return
		}
		defer comRelease(outSample)
		hr, _, _ = procMFCreateMemoryBuffer.Call(uintptr(outBufSize), uintptr(unsafe.Pointer(&outBuf)))
		if int32(hr) < 0 || outBuf == 0 {
			initErrCh <- fmt.Errorf("MFCreateMemoryBuffer(out) failed: 0x%08x", uint32(hr))
			return
		}
		defer comRelease(outBuf)
		_, _, _ = syscall.SyscallN(comMethod(outSample, 42), outSample, outBuf)
	}

	frameDur := int64(10_000_000 / e.FPS) // 100ns units
	var sampleIdx int64

	initErrCh <- nil

	for req := range e.reqCh {
		switch req.op {
		case 3:
			req.respCh <- h264Resp{}
			return
		case 2:
			if hasCodecAPI && req.bitrate >= 400_000 {
				codecAPISetUI4(codecAPI, codecAPIMeanBitRate, req.bitrate)
				codecAPISetUI4(codecAPI, codecAPIMaxBitRate, (req.bitrate*5)/4)
				codecAPISetUI4(codecAPI, codecAPIBufferSize, req.bitrate/8)
			}
			req.respCh <- h264Resp{}
		case 1:
			if req.forceIDR && hasCodecAPI {
				codecAPISetUI4(codecAPI, codecAPIForceKeyFrame, 1)
			}

			// Copy NV12 into input buffer
			var pData uintptr
			hr, _, _ = syscall.SyscallN(comMethod(inBuf, 3), inBuf, uintptr(unsafe.Pointer(&pData)), 0, 0) // Lock
			if int32(hr) < 0 || pData == 0 {
				req.respCh <- h264Resp{err: fmt.Errorf("inBuf Lock failed: 0x%08x", uint32(hr))}
				continue
			}
			dst := unsafe.Slice((*byte)(unsafe.Pointer(pData)), len(req.nv12))
			copy(dst, req.nv12)
			_, _, _ = syscall.SyscallN(comMethod(inBuf, 4), inBuf) // Unlock
			_, _, _ = syscall.SyscallN(comMethod(inBuf, 6), inBuf, uintptr(len(req.nv12)))

			pts := sampleIdx * frameDur
			sampleIdx++
			_, _, _ = syscall.SyscallN(comMethod(inSample, 36), inSample, uintptr(pts))      // SetSampleTime
			_, _, _ = syscall.SyscallN(comMethod(inSample, 38), inSample, uintptr(frameDur)) // SetSampleDuration

			hr, _, _ = syscall.SyscallN(comMethod(mft, 24), mft, 0, inSample, 0) // ProcessInput
			if int32(hr) < 0 {
				req.respCh <- h264Resp{err: fmt.Errorf("ProcessInput failed: 0x%08x", uint32(hr))}
				continue
			}

			// Pull encoded H.264 Annex B output sample immediately
			var outData mftOutputDataBuffer
			if !mftProvidesSample {
				_, _, _ = syscall.SyscallN(comMethod(outBuf, 6), outBuf, 0) // reset length
				outData.pSample = outSample
			}
			var status uint32
			hr, _, _ = syscall.SyscallN(comMethod(mft, 25), mft, 0, 1, uintptr(unsafe.Pointer(&outData)), uintptr(unsafe.Pointer(&status)))
			if outData.pEvents != 0 {
				comRelease(outData.pEvents)
			}
			if uint32(hr) == mfETransformNeedMoreInput {
				// First warm-up frame buffered inside MFT — normal on frame 0
				req.respCh <- h264Resp{}
				continue
			}
			if uint32(hr) == mfETransformStreamChange {
				// Re-query output stream info & pull once more
				_, _, _ = syscall.SyscallN(comMethod(mft, 7), mft, 0, uintptr(unsafe.Pointer(&outInfo)))
				req.respCh <- h264Resp{}
				continue
			}
			if int32(hr) < 0 || outData.pSample == 0 {
				req.respCh <- h264Resp{err: fmt.Errorf("ProcessOutput failed: 0x%08x", uint32(hr))}
				continue
			}

			var contigBuf uintptr
			hr, _, _ = syscall.SyscallN(comMethod(outData.pSample, 41), outData.pSample, uintptr(unsafe.Pointer(&contigBuf))) // ConvertToContiguousBuffer
			if mftProvidesSample {
				comRelease(outData.pSample)
			}
			if int32(hr) < 0 || contigBuf == 0 {
				req.respCh <- h264Resp{err: fmt.Errorf("ConvertToContiguousBuffer failed: 0x%08x", uint32(hr))}
				continue
			}

			var outPtr uintptr
			var outLen uint32
			hr, _, _ = syscall.SyscallN(comMethod(contigBuf, 3), contigBuf, uintptr(unsafe.Pointer(&outPtr)), 0, uintptr(unsafe.Pointer(&outLen)))
			if int32(hr) < 0 || outPtr == 0 || outLen == 0 {
				comRelease(contigBuf)
				req.respCh <- h264Resp{}
				continue
			}
			nalBytes := make([]byte, outLen)
			copy(nalBytes, unsafe.Slice((*byte)(unsafe.Pointer(outPtr)), outLen))
			_, _, _ = syscall.SyscallN(comMethod(contigBuf, 4), contigBuf) // Unlock
			comRelease(contigBuf)

			req.respCh <- h264Resp{
				data:  nalBytes,
				isIDR: annexBHasIDR(nalBytes),
			}
		}
	}
}

// annexBHasIDR scans Annex B start codes (00 00 01 or 00 00 00 01) for NAL type 5 (IDR) or 7 (SPS).
func annexBHasIDR(b []byte) bool {
	n := len(b)
	for i := 0; i < n-4; i++ {
		if b[i] == 0 && b[i+1] == 0 {
			var nalPos int
			if b[i+2] == 1 {
				nalPos = i + 3
			} else if b[i+2] == 0 && b[i+3] == 1 {
				nalPos = i + 4
			} else {
				continue
			}
			if nalPos < n {
				nalType := b[nalPos] & 0x1F
				if nalType == 5 || nalType == 7 {
					return true
				}
			}
			i = nalPos
		}
	}
	return false
}

// SetBitrate dynamically adjusts H.264 CBR target bitrate (bits/sec) on the fly without restarting the encoder!
func (e *H264Encoder) SetBitrate(bitrate uint32) {
	if e == nil || e.closed {
		return
	}
	if bitrate < 400_000 {
		bitrate = 400_000
	}
	e.Bitrate = bitrate
	ch := make(chan h264Resp, 1)
	e.reqCh <- h264Req{op: 2, bitrate: bitrate, respCh: ch}
	<-ch
}

func (e *H264Encoder) Close() {
	if e == nil {
		return
	}
	e.closeOnce.Do(func() {
		e.closed = true
		ch := make(chan h264Resp, 1)
		e.reqCh <- h264Req{op: 3, respCh: ch}
		<-ch
		close(e.reqCh)
	})
}

// EncodePacket converts raw RGBA/BGRA pixels into NV12 in parallel and encodes a 0x05 H.264 Annex B packet:
//   [0]      0x05 (H.264 Annex B)
//   [1]      flags (bit 0 = IDR keyframe)
//   [2..4]   uint16 BE width
//   [4..6]   uint16 BE height
//   [6..14]  uint64 BE timestampMs
//   [14..]   Annex B H.264 bitstream
func (e *H264Encoder) EncodePacket(src []byte, srcW, srcH, srcStride int, isRGBA bool, forceIDR bool, tsMs int64) ([]byte, bool, error) {
	if e == nil || e.closed {
		return nil, false, fmt.Errorf("encoder closed")
	}
	rgbToNV12Parallel(src, srcW, srcH, srcStride, isRGBA, e.nv12Buf, e.Width, e.Height, e.workers)

	ch := make(chan h264Resp, 1)
	e.reqCh <- h264Req{op: 1, nv12: e.nv12Buf, forceIDR: forceIDR, tsMs: tsMs, respCh: ch}
	resp := <-ch
	if resp.err != nil {
		return nil, false, resp.err
	}
	if len(resp.data) == 0 {
		return nil, false, nil
	}

	pkt := make([]byte, 14+len(resp.data))
	pkt[0] = 0x05
	if resp.isIDR {
		pkt[1] = 0x01
	}
	binary.BigEndian.PutUint16(pkt[2:4], uint16(e.Width))
	binary.BigEndian.PutUint16(pkt[4:6], uint16(e.Height))
	binary.BigEndian.PutUint64(pkt[6:14], uint64(tsMs))
	copy(pkt[14:], resp.data)
	return pkt, resp.isIDR, nil
}

// rgbToNV12Parallel converts RGBA or BGRA into BT.601 NV12 (Y plane + interleaved UV plane) across N cores.
func rgbToNV12Parallel(src []byte, srcW, srcH, srcStride int, isRGBA bool, dst []byte, dstW, dstH, workers int) {
	yPlane := dst[:dstW*dstH]
	uvPlane := dst[dstW*dstH:]

	rOff, gOff, bOff := 2, 1, 0
	if isRGBA {
		rOff, gOff, bOff = 0, 1, 2
	}

	sameSize := srcW == dstW && srcH == dstH
	stepX := (srcW << 16) / dstW
	stepY := (srcH << 16) / dstH

	// Partition by pairs of rows so UV plane writes are completely race-free
	rowPairs := dstH / 2
	if workers > rowPairs {
		workers = rowPairs
	}
	if workers < 1 {
		workers = 1
	}

	var wg sync.WaitGroup
	chunk := (rowPairs + workers - 1) / workers
	for wIdx := 0; wIdx < workers; wIdx++ {
		pStart := wIdx * chunk
		if pStart >= rowPairs {
			break
		}
		pEnd := pStart + chunk
		if pEnd > rowPairs {
			pEnd = rowPairs
		}
		wg.Add(1)
		go func(ps, pe int) {
			defer wg.Done()
			if sameSize {
				for p := ps; p < pe; p++ {
					y0 := p * 2
					y1 := y0 + 1
					sRow0 := y0 * srcStride
					sRow1 := y1 * srcStride
					dY0 := y0 * dstW
					dY1 := y1 * dstW
					dUV := p * dstW

					for x := 0; x < dstW; x += 2 {
						i00 := sRow0 + x*4
						r0 := int32(src[i00+rOff])
						g0 := int32(src[i00+gOff])
						b0 := int32(src[i00+bOff])
						yPlane[dY0+x] = uint8(((66*r0 + 129*g0 + 25*b0 + 128) >> 8) + 16)

						i01 := i00 + 4
						r1 := int32(src[i01+rOff])
						g1 := int32(src[i01+gOff])
						b1 := int32(src[i01+bOff])
						yPlane[dY0+x+1] = uint8(((66*r1 + 129*g1 + 25*b1 + 128) >> 8) + 16)

						i10 := sRow1 + x*4
						r2 := int32(src[i10+rOff])
						g2 := int32(src[i10+gOff])
						b2 := int32(src[i10+bOff])
						yPlane[dY1+x] = uint8(((66*r2 + 129*g2 + 25*b2 + 128) >> 8) + 16)

						i11 := i10 + 4
						r3 := int32(src[i11+rOff])
						g3 := int32(src[i11+gOff])
						b3 := int32(src[i11+bOff])
						yPlane[dY1+x+1] = uint8(((66*r3 + 129*g3 + 25*b3 + 128) >> 8) + 16)

						// 2x2 average chroma for crisp, artifact-free text & edges
						ra := (r0 + r1 + r2 + r3 + 2) >> 2
						ga := (g0 + g1 + g2 + g3 + 2) >> 2
						ba := (b0 + b1 + b2 + b3 + 2) >> 2
						uvPlane[dUV+x] = uint8(((-38*ra - 74*ga + 112*ba + 128) >> 8) + 128)
						uvPlane[dUV+x+1] = uint8(((112*ra - 94*ga - 18*ba + 128) >> 8) + 128)
					}
				}
			} else {
				for p := ps; p < pe; p++ {
					y0 := p * 2
					y1 := y0 + 1
					sRow0 := ((y0 * stepY) >> 16) * srcStride
					sRow1 := ((y1 * stepY) >> 16) * srcStride
					dY0 := y0 * dstW
					dY1 := y1 * dstW
					dUV := p * dstW

					fx := 0
					for x := 0; x < dstW; x += 2 {
						sx0 := (fx >> 16) * 4
						fx += stepX
						sx1 := (fx >> 16) * 4
						fx += stepX

						i00 := sRow0 + sx0
						r0 := int32(src[i00+rOff])
						g0 := int32(src[i00+gOff])
						b0 := int32(src[i00+bOff])
						yPlane[dY0+x] = uint8(((66*r0 + 129*g0 + 25*b0 + 128) >> 8) + 16)

						i01 := sRow0 + sx1
						r1 := int32(src[i01+rOff])
						g1 := int32(src[i01+gOff])
						b1 := int32(src[i01+bOff])
						yPlane[dY0+x+1] = uint8(((66*r1 + 129*g1 + 25*b1 + 128) >> 8) + 16)

						i10 := sRow1 + sx0
						r2 := int32(src[i10+rOff])
						g2 := int32(src[i10+gOff])
						b2 := int32(src[i10+bOff])
						yPlane[dY1+x] = uint8(((66*r2 + 129*g2 + 25*b2 + 128) >> 8) + 16)

						i11 := sRow1 + sx1
						r3 := int32(src[i11+rOff])
						g3 := int32(src[i11+gOff])
						b3 := int32(src[i11+bOff])
						yPlane[dY1+x+1] = uint8(((66*r3 + 129*g3 + 25*b3 + 128) >> 8) + 16)

						ra := (r0 + r1 + r2 + r3 + 2) >> 2
						ga := (g0 + g1 + g2 + g3 + 2) >> 2
						ba := (b0 + b1 + b2 + b3 + 2) >> 2
						uvPlane[dUV+x] = uint8(((-38*ra - 74*ga + 112*ba + 128) >> 8) + 128)
						uvPlane[dUV+x+1] = uint8(((112*ra - 94*ga - 18*ba + 128) >> 8) + 128)
					}
				}
			}
		}(pStart, pEnd)
	}
	wg.Wait()
}
