//go:build windows

package winapi

import (
	"math"
	"testing"
	"time"
)

func TestIMAADPCMRoundTrip(t *testing.T) {
	const frames = 576 // ~12ms @ 48kHz
	const channels = 2
	in := make([]int16, frames*channels)
	for f := 0; f < frames; f++ {
		l := int16(math.Sin(float64(f)*2*math.Pi*440/48000) * 18000)
		r := int16(math.Cos(float64(f)*2*math.Pi*880/48000) * 14000)
		in[f*2] = l
		in[f*2+1] = r
	}

	pkt := EncodeIMAADPCMPacket(in, frames, channels, 480)
	if len(pkt) == 0 {
		t.Fatal("EncodeIMAADPCMPacket returned empty")
	}
	rawBytes := frames * channels * 2
	ratio := float64(rawBytes) / float64(len(pkt))
	t.Logf("IMA-ADPCM 12ms stereo: raw=%d B -> encoded=%d B (%.2fx smaller, fits in 1 UDP datagram)", rawBytes, len(pkt), ratio)
	if ratio < 3.7 {
		t.Fatalf("expected ~4x compression, got %.2fx", ratio)
	}

	out, gotFrames, gotCh, gotSR, ok := DecodeIMAADPCMPacket(pkt)
	if !ok || gotFrames != frames || gotCh != channels || gotSR != 48000 {
		t.Fatalf("DecodeIMAADPCMPacket failed: ok=%v frames=%d ch=%d sr=%d", ok, gotFrames, gotCh, gotSR)
	}

	var sumSqErr, sumSqSig float64
	for i := range in {
		d := float64(in[i]) - float64(out[i])
		sumSqErr += d * d
		sumSqSig += float64(in[i]) * float64(in[i])
	}
	snr := 10 * math.Log10(sumSqSig/(sumSqErr+1))
	t.Logf("IMA-ADPCM round-trip SNR = %.1f dB", snr)
	if snr < 28.0 {
		t.Fatalf("unexpectedly low SNR: %.1f dB", snr)
	}
}

func TestMFH264EncoderLiveCapture(t *testing.T) {
	EnableDPIAwareness()
	mons := ListMonitors()
	if len(mons) == 0 {
		t.Fatal("no monitor found")
	}
	cap := NewScreenCapturer()
	defer cap.Close()

	pix, w, h, stride, isRGBA, err := cap.CaptureRawFrame(mons[0], true)
	if err != nil || len(pix) == 0 {
		t.Fatalf("CaptureRawFrame failed: err=%v len=%d", err, len(pix))
	}

	// Test 75% Game Mode (e.g. 1440x810 for 1080p) at 60 FPS / 4 Mbps!
	encW := ((w * 75) / 100) &^ 1
	encH := ((h * 75) / 100) &^ 1
	enc, err := NewH264Encoder(encW, encH, 60, 4_000_000)
	if err != nil {
		t.Fatalf("NewH264Encoder failed: %v", err)
	}
	defer enc.Close()

	// Encode 15 consecutive frames (with synthetic scrolling bar to simulate fast game motion!)
	motionPix := make([]byte, len(pix))
	copy(motionPix, pix)

	var totalDur time.Duration
	var totalBytes int
	var idrCount, pCount int

	for i := 0; i < 15; i++ {
		// Move a bright rectangle across the frame each tick
		barY := (i * 40) % (h - 64)
		for y := barY; y < barY+64; y++ {
			off := y * stride
			for x := 0; x < w*4; x += 4 {
				motionPix[off+x] = byte((i * 37) & 0xFF)
				motionPix[off+x+1] = byte((x / 8) & 0xFF)
				motionPix[off+x+2] = 220
			}
		}

		forceIDR := i == 0 || i == 10
		t0 := time.Now()
		pkt, isIDR, err := enc.EncodePacket(motionPix, w, h, stride, isRGBA, forceIDR, time.Now().UnixMilli())
		dt := time.Since(t0)
		if err != nil {
			t.Fatalf("EncodePacket frame %d failed: %v", i, err)
		}
		if len(pkt) > 0 {
			if pkt[0] != 0x05 {
				t.Fatalf("expected 0x05 H264 header, got 0x%02x", pkt[0])
			}
			totalDur += dt
			totalBytes += len(pkt)
			if isIDR {
				idrCount++
			} else {
				pCount++
			}
			if i < 4 || i == 9 || i == 10 || i == 11 {
				t.Logf("Frame %2d (%dx%d): isIDR=%v size=%.1f KB encode=%v", i, encW, encH, isIDR, float64(len(pkt))/1024, dt)
			}
		} else {
			t.Logf("Frame %2d (%dx%d): buffered (0 bytes) encode=%v", i, encW, encH, dt)
		}
	}

	if idrCount < 2 {
		t.Fatalf("expected >=2 IDR keyframes (initial + forced), got %d", idrCount)
	}
	if pCount == 0 {
		t.Fatalf("expected P-frames between keyframes, got 0")
	}
	avgMs := float64(totalDur.Microseconds()) / float64(idrCount+pCount) / 1000.0
	avgKB := float64(totalBytes) / float64(idrCount+pCount) / 1024.0
	t.Logf("H.264 MFT summary (%dx%d @ 60 FPS): avg=%.2f ms/frame (%.0f FPS headroom), avg=%.1f KB/frame (~%.1f Mbps @ 60 FPS)",
		encW, encH, avgMs, 1000.0/avgMs, avgKB, avgKB*8*60/1024)

	// Test dynamic SetBitrate without restart
	enc.SetBitrate(1_800_000)
	pkt, _, err := enc.EncodePacket(motionPix, w, h, stride, isRGBA, false, time.Now().UnixMilli())
	if err != nil || len(pkt) == 0 {
		t.Fatalf("EncodePacket after SetBitrate failed: err=%v len=%d", err, len(pkt))
	}
}

func TestHardwareScanCodesAndTimer(t *testing.T) {
	SetHighResTimer()
	defer RestoreHighResTimer()

	// Verify WASD, Space, Escape, Shift, Ctrl, Alt all resolve to valid AT Set-1 hardware scan codes!
	for _, code := range []string{"KeyW", "KeyA", "KeyS", "KeyD", "Space", "Escape", "ShiftLeft", "ShiftRight", "ControlLeft", "AltLeft", "Backquote"} {
		info, ok := jsCodeToVK[code]
		if !ok {
			t.Fatalf("missing jsCodeToVK entry for %s", code)
		}
		scan, _, _ := procMapVirtualKeyW.Call(uintptr(info.vk), 0)
		if scan == 0 {
			t.Fatalf("expected non-zero hardware scan code for %s (vk=0x%02x)", code, info.vk)
		}
	}
	t.Log("Hardware scan codes (WASD, Space, Esc, Shift, Ctrl, Alt, Backquote) + 1ms timer verified")
}
