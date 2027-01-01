//go:build linux

package winapi

import (
	"encoding/binary"
	"fmt"
	"io"
	"os/exec"
)

// StreamSystemAudio on Linux captures desktop loopback audio natively via PipeWire (`pw-record`)
// or PulseAudio (`parec --device=@DEFAULT_MONITOR@`), compresses 4:1 via stateless IMA-ADPCM
// (`EncodeIMAADPCMPacket`), and streams 0x04 packets over the Direct UDP Media Plane!
func StreamSystemAudio(stopCh <-chan struct{}, onPacket func(pkt []byte)) error {
	var cmd *exec.Cmd
	if _, err := exec.LookPath("parec"); err == nil {
		cmd = exec.Command(
			"parec",
			"--format=s16le",
			"--rate=48000",
			"--channels=2",
			"--latency-msec=12",
			"--device=@DEFAULT_MONITOR@",
		)
	} else if _, err := exec.LookPath("pw-record"); err == nil {
		cmd = exec.Command(
			"pw-record",
			"--target=@DEFAULT_AUDIO_SINK@",
			"--format=s16",
			"--rate=48000",
			"--channels=2",
			"-",
		)
	} else {
		return fmt.Errorf("neither parec (pulseaudio-utils) nor pw-record (pipewire-utils) found")
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	go func() {
		<-stopCh
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}()

	go func() {
		defer func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		}()

		const frames = 576 // 12ms @ 48 kHz stereo = 2304 raw bytes -> 587B IMA-ADPCM (1 UDP datagram!)
		rawBuf := make([]byte, frames*2*2)
		samples := make([]int16, frames*2)

		for {
			select {
			case <-stopCh:
				return
			default:
			}
			if _, err := io.ReadFull(stdout, rawBuf); err != nil {
				return
			}
			hasSignal := false
			for i := 0; i < len(samples); i++ {
				s16 := int16(binary.LittleEndian.Uint16(rawBuf[i*2 : i*2+2]))
				if s16 > 12 || s16 < -12 {
					hasSignal = true
				}
				samples[i] = s16
			}
			if !hasSignal {
				continue
			}
			pkt := EncodeIMAADPCMPacket(samples, frames, 2, 480)
			if len(pkt) > 4 && onPacket != nil {
				onPacket(pkt)
			}
		}
	}()

	return nil
}
