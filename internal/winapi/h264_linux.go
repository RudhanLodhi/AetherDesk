//go:build linux

package winapi

import (
	"encoding/binary"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// H264Encoder on Linux runs a persistent zero-latency FFmpeg H.264 Annex B pipe
// (auto-detecting NVIDIA h264_nvenc or Intel/AMD h264_vaapi hardware encoders first,
// falling back cleanly to libx264 -preset ultrafast -tune zerolatency -profile:v baseline -bf 0).
type H264Encoder struct {
	Width   int
	Height  int
	FPS     int
	Bitrate uint32

	mu      sync.Mutex
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	auCh    chan []byte
	nv12Buf []byte
	workers int
	closed  bool
}

func detectLinuxH264Codec() string {
	out, err := exec.Command("ffmpeg", "-hide_banner", "-encoders").Output()
	if err == nil {
		txt := string(out)
		if strings.Contains(txt, "h264_nvenc") && testLinuxEncoder("h264_nvenc") {
			return "h264_nvenc"
		}
		if strings.Contains(txt, "h264_vaapi") && testLinuxEncoder("h264_vaapi") {
			return "h264_vaapi"
		}
	}
	return "libx264"
}

func testLinuxEncoder(enc string) bool {
	var args []string
	if enc == "h264_vaapi" {
		args = []string{"-hide_banner", "-loglevel", "error", "-vaapi_device", "/dev/dri/renderD128", "-f", "lavfi", "-i", "color=black:s=128x128:d=0.04", "-vf", "format=nv12,hwupload", "-c:v", "h264_vaapi", "-f", "null", "-"}
	} else {
		args = []string{"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "color=black:s=128x128:d=0.04", "-c:v", enc, "-f", "null", "-"}
	}
	return exec.Command("ffmpeg", args...).Run() == nil
}

var (
	linuxCodecOnce sync.Once
	linuxCodecName string
)

func NewH264Encoder(width, height, fps int, bitrate uint32) (*H264Encoder, error) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return nil, fmt.Errorf("ffmpeg not found (falling back to MJPEG)")
	}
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

	linuxCodecOnce.Do(func() {
		linuxCodecName = detectLinuxH264Codec()
	})

	enc := &H264Encoder{
		Width:   width,
		Height:  height,
		FPS:     fps,
		Bitrate: bitrate,
		nv12Buf: make([]byte, width*height*3/2),
		workers: runtime.NumCPU(),
	}
	if enc.workers > 8 {
		enc.workers = 8
	}
	if enc.workers < 1 {
		enc.workers = 1
	}

	if err := enc.startProcess(); err != nil {
		return nil, err
	}
	return enc, nil
}

func (e *H264Encoder) startProcess() error {
	sizeSpec := fmt.Sprintf("%dx%d", e.Width, e.Height)
	brK := fmt.Sprintf("%dk", e.Bitrate/1000)
	maxK := fmt.Sprintf("%dk", (e.Bitrate*5/4)/1000)
	bufK := fmt.Sprintf("%dk", (e.Bitrate/4)/1000)
	gop := strconv.Itoa(e.FPS * 3)

	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-fflags", "nobuffer",
		"-f", "rawvideo",
		"-pix_fmt", "nv12",
		"-s", sizeSpec,
		"-r", strconv.Itoa(e.FPS),
		"-i", "pipe:0",
	}

	switch linuxCodecName {
	case "h264_nvenc":
		args = append(args,
			"-c:v", "h264_nvenc",
			"-preset", "p1",
			"-tune", "ull",
			"-profile:v", "baseline",
			"-bf", "0",
			"-g", gop,
			"-b:v", brK, "-maxrate", maxK, "-bufsize", bufK,
		)
	case "h264_vaapi":
		args = append(args,
			"-vaapi_device", "/dev/dri/renderD128",
			"-vf", "format=nv12,hwupload",
			"-c:v", "h264_vaapi",
			"-profile:v", "constrained_baseline",
			"-bf", "0",
			"-g", gop,
			"-b:v", brK, "-maxrate", maxK, "-bufsize", bufK,
		)
	default:
		args = append(args,
			"-c:v", "libx264",
			"-preset", "ultrafast",
			"-tune", "zerolatency",
			"-profile:v", "baseline",
			"-bf", "0",
			"-g", gop,
			"-x264-params", "repeat-headers=1:sliced-threads=1:rc-lookahead=0:sync-lookahead=0",
			"-b:v", brK, "-maxrate", maxK, "-bufsize", bufK,
		)
	}

	args = append(args, "-f", "h264", "-flush_packets", "1", "pipe:1")

	cmd := exec.Command("ffmpeg", args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	auCh := make(chan []byte, 4)
	e.cmd = cmd
	e.stdin = stdin
	e.auCh = auCh

	go readAnnexBAccessUnits(stdout, auCh)
	return nil
}

// readAnnexBAccessUnits splits a continuous Annex B byte stream from FFmpeg stdout into individual frames.
func readAnnexBAccessUnits(r io.Reader, out chan<- []byte) {
	defer close(out)
	buf := make([]byte, 64*1024)
	var acc []byte
	var currentAU []byte
	hasVCL := false

	flushAU := func() {
		if len(currentAU) > 0 {
			cp := make([]byte, len(currentAU))
			copy(cp, currentAU)
			select {
			case out <- cp:
			default:
			}
			currentAU = currentAU[:0]
			hasVCL = false
		}
	}

	for {
		n, err := r.Read(buf)
		if n > 0 {
			acc = append(acc, buf[:n]...)
			// Scan NAL units delimited by 00 00 00 01
			for {
				idx := findStartCode4(acc, 0)
				if idx < 0 {
					break
				}
				next := findStartCode4(acc, idx+4)
				if next < 0 {
					// Emit trailing AU if we already accumulated a complete VCL NAL and no more data arrived immediately
					if idx > 0 {
						acc = acc[idx:]
					}
					break
				}
				nal := acc[idx:next]
				acc = acc[next:]
				if len(nal) > 4 {
					nalType := nal[4] & 0x1F
					// SPS/PPS/AUD or a new VCL slice starts a fresh access unit once we already have a VCL
					if hasVCL && (nalType == 1 || nalType == 5 || nalType == 7 || nalType == 9) {
						flushAU()
					}
					currentAU = append(currentAU, nal...)
					if nalType == 1 || nalType == 5 {
						hasVCL = true
					}
				}
			}
			if hasVCL && len(acc) == 0 {
				flushAU()
			}
		}
		if err != nil {
			if len(acc) > 0 {
				currentAU = append(currentAU, acc...)
			}
			flushAU()
			return
		}
	}
}

func findStartCode4(b []byte, from int) int {
	for i := from; i <= len(b)-4; i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 0 && b[i+3] == 1 {
			return i
		}
	}
	return -1
}

func (e *H264Encoder) stopProcess() {
	if e.stdin != nil {
		_ = e.stdin.Close()
		e.stdin = nil
	}
	if e.cmd != nil && e.cmd.Process != nil {
		_ = e.cmd.Process.Kill()
		_ = e.cmd.Wait()
	}
	e.cmd = nil
}

func (e *H264Encoder) SetBitrate(bitrate uint32) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || bitrate < 400_000 {
		return
	}
	e.Bitrate = bitrate
	e.stopProcess()
	_ = e.startProcess()
}

func (e *H264Encoder) Close() {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	e.closed = true
	e.stopProcess()
}

func (e *H264Encoder) EncodePacket(src []byte, srcW, srcH, srcStride int, isRGBA bool, forceIDR bool, tsMs int64) ([]byte, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, false, fmt.Errorf("encoder closed")
	}
	if forceIDR && e.cmd != nil {
		// Restarting ultrafast pipe guarantees an immediate SPS+PPS+IDR on frame 0
		e.stopProcess()
		if err := e.startProcess(); err != nil {
			return nil, false, err
		}
	}
	if e.stdin == nil {
		return nil, false, fmt.Errorf("encoder pipe not running")
	}

	rgbToNV12Parallel(src, srcW, srcH, srcStride, isRGBA, e.nv12Buf, e.Width, e.Height, e.workers)
	if _, err := e.stdin.Write(e.nv12Buf); err != nil {
		return nil, false, err
	}

	select {
	case au, ok := <-e.auCh:
		if !ok || len(au) == 0 {
			return nil, false, nil
		}
		isIDR := annexBHasIDR(au)
		pkt := make([]byte, 14+len(au))
		pkt[0] = 0x05
		if isIDR {
			pkt[1] = 0x01
		}
		binary.BigEndian.PutUint16(pkt[2:4], uint16(e.Width))
		binary.BigEndian.PutUint16(pkt[4:6], uint16(e.Height))
		binary.BigEndian.PutUint64(pkt[6:14], uint64(tsMs))
		copy(pkt[14:], au)
		return pkt, isIDR, nil
	case <-time.After(120 * time.Millisecond):
		return nil, false, nil
	}
}
