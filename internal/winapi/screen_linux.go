//go:build linux

package winapi

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image/png"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	monCacheMu sync.RWMutex
	monCache   []Monitor
	monCacheAt time.Time

	xrandrLineRe = regexp.MustCompile(`^(\S+)\s+connected\s+(primary\s+)?(\d+)x(\d+)\+(\d+)\+(\d+)`)
)

func EnableDPIAwareness() {}

func VirtualDesktopBounds() (x, y, w, h int) {
	mons := ListMonitors()
	if len(mons) == 0 {
		return 0, 0, 1920, 1080
	}
	minX, minY := mons[0].X, mons[0].Y
	maxX, maxY := mons[0].X+mons[0].Width, mons[0].Y+mons[0].Height
	for _, m := range mons[1:] {
		if m.X < minX {
			minX = m.X
		}
		if m.Y < minY {
			minY = m.Y
		}
		if m.X+m.Width > maxX {
			maxX = m.X + m.Width
		}
		if m.Y+m.Height > maxY {
			maxY = m.Y + m.Height
		}
	}
	return minX, minY, maxX - minX, maxY - minY
}

func ListMonitors() []Monitor {
	monCacheMu.RLock()
	if len(monCache) > 0 && time.Since(monCacheAt) < 2*time.Second {
		out := make([]Monitor, len(monCache))
		copy(out, monCache)
		monCacheMu.RUnlock()
		return out
	}
	monCacheMu.RUnlock()
	return ListMonitorsUncached()
}

func ListMonitorsUncached() []Monitor {
	var mons []Monitor

	// Primary X11 path: xrandr --query
	if out, err := exec.Command("xrandr", "--query").Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			m := xrandrLineRe.FindStringSubmatch(strings.TrimSpace(line))
			if len(m) == 7 {
				w, _ := strconv.Atoi(m[3])
				h, _ := strconv.Atoi(m[4])
				x, _ := strconv.Atoi(m[5])
				y, _ := strconv.Atoi(m[6])
				if w > 0 && h > 0 {
					mons = append(mons, Monitor{
						Index:     len(mons),
						Name:      m[1],
						X:         x,
						Y:         y,
						Width:     w,
						Height:    h,
						IsPrimary: strings.TrimSpace(m[2]) == "primary",
					})
				}
			}
		}
	}

	// Fallback if headless/Wayland without xrandr geometry
	if len(mons) == 0 {
		mons = append(mons, Monitor{
			Index:     0,
			Name:      "Primary Display",
			X:         0,
			Y:         0,
			Width:     1920,
			Height:    1080,
			IsPrimary: true,
		})
	}

	monCacheMu.Lock()
	monCache = make([]Monitor, len(mons))
	copy(monCache, mons)
	monCacheAt = time.Now()
	monCacheMu.Unlock()
	return mons
}

// ScreenCapturer on Linux uses a persistent zero-spawn ffmpeg x11grab rawvideo BGRA pipe
// (60 FPS straight from X11 MIT-SHM), with Wayland `grim` fallback when no X11 display is active.
type ScreenCapturer struct {
	mu sync.Mutex

	cmd      *exec.Cmd
	stdout   io.ReadCloser
	pipeMon  Monitor
	pipeBuf  []byte
	lastBuf  []byte
	hasFrame bool

	prevFrame      []byte
	lastMonitorIdx int
	lastScalePct   int
	workers        int
}

func NewScreenCapturer() *ScreenCapturer {
	w := runtime.NumCPU()
	if w > 8 {
		w = 8
	}
	if w < 1 {
		w = 1
	}
	return &ScreenCapturer{
		lastMonitorIdx: -1,
		lastScalePct:   100,
		workers:        w,
	}
}

func (s *ScreenCapturer) UsingDXGI() bool {
	return false
}

func (s *ScreenCapturer) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopPipe()
}

func (s *ScreenCapturer) stopPipe() {
	if s.stdout != nil {
		_ = s.stdout.Close()
		s.stdout = nil
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
		_ = s.cmd.Wait()
	}
	s.cmd = nil
	s.pipeBuf = nil
	s.hasFrame = false
}

func (s *ScreenCapturer) ensureX11GrabPipe(mon Monitor) error {
	if s.cmd != nil && s.stdout != nil && s.pipeMon == mon {
		return nil
	}
	s.stopPipe()

	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return fmt.Errorf("ffmpeg not found: install ffmpeg for 60 FPS Linux capture")
	}
	display := os.Getenv("DISPLAY")
	if display == "" {
		display = ":0"
	}
	inputSpec := fmt.Sprintf("%s.0+%d,%d", display, mon.X, mon.Y)
	sizeSpec := fmt.Sprintf("%dx%d", mon.Width, mon.Height)

	cmd := exec.Command(
		"ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-f", "x11grab",
		"-draw_mouse", "1",
		"-framerate", "60",
		"-video_size", sizeSpec,
		"-i", inputSpec,
		"-f", "rawvideo",
		"-pix_fmt", "bgra",
		"pipe:1",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	frameBytes := mon.Width * mon.Height * 4
	s.cmd = cmd
	s.stdout = stdout
	s.pipeMon = mon
	s.pipeBuf = make([]byte, frameBytes)
	s.lastBuf = make([]byte, frameBytes)
	s.hasFrame = false
	return nil
}

func (s *ScreenCapturer) captureGrimWayland(mon Monitor) ([]byte, int, int, int, bool, error) {
	if _, err := exec.LookPath("grim"); err != nil {
		return nil, 0, 0, 0, false, ErrDesktopUnavailable
	}
	out, err := exec.Command("grim", "-t", "png", "-").Output()
	if err != nil {
		return nil, 0, 0, 0, false, ErrDesktopUnavailable
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		return nil, 0, 0, 0, false, err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	pix := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			off := (y*w + x) * 4
			pix[off] = byte(r >> 8)
			pix[off+1] = byte(g >> 8)
			pix[off+2] = byte(bl >> 8)
			pix[off+3] = byte(a >> 8)
		}
	}
	return pix, w, h, w * 4, true, nil
}

func (s *ScreenCapturer) CaptureRawFrame(mon Monitor, forceReturn bool) (pix []byte, w, h, stride int, isRGBA bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if mon.Width <= 0 || mon.Height <= 0 {
		return nil, 0, 0, 0, false, fmt.Errorf("invalid monitor dimensions")
	}

	// Wayland fallback when DISPLAY is unset and WAYLAND_DISPLAY is set
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") != "" {
		return s.captureGrimWayland(mon)
	}

	if err := s.ensureX11GrabPipe(mon); err != nil {
		return s.captureGrimWayland(mon)
	}

	if _, err := io.ReadFull(s.stdout, s.pipeBuf); err != nil {
		s.stopPipe()
		return nil, 0, 0, 0, false, ErrDesktopUnavailable
	}

	if !forceReturn && s.hasFrame && bytes.Equal(s.pipeBuf, s.lastBuf) {
		return nil, 0, 0, 0, false, nil
	}
	copy(s.lastBuf, s.pipeBuf)
	s.hasFrame = true
	return s.lastBuf, mon.Width, mon.Height, mon.Width * 4, false, nil
}

func (s *ScreenCapturer) CaptureDiffPacket(mon Monitor, quality int, scalePct int, forceKeyframe bool, timestampMs int64) ([]byte, int, error) {
	cur, w, h, stride, isRGBA, err := s.CaptureRawFrame(mon, forceKeyframe)
	if err != nil || len(cur) == 0 {
		return nil, 0, err
	}
	if scalePct != 50 && scalePct != 75 && scalePct != 100 {
		scalePct = 100
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	bufSize := stride * h
	if len(s.prevFrame) != bufSize || s.lastMonitorIdx != mon.Index || s.lastScalePct != scalePct {
		s.prevFrame = make([]byte, bufSize)
		s.lastMonitorIdx = mon.Index
		s.lastScalePct = scalePct
		forceKeyframe = true
	}

	prev := s.prevFrame
	var regions []tileRect
	if !forceKeyframe {
		totalTiles := 0
		dirtyTiles := make([]tileRect, 0, 32)
		for ty := 0; ty < h; ty += TileSize {
			th := TileSize
			if ty+th > h {
				th = h - ty
			}
			for tx := 0; tx < w; tx += TileSize {
				tw := TileSize
				if tx+tw > w {
					tw = w - tx
				}
				totalTiles++
				changed := false
				for row := 0; row < th; row++ {
					off := (ty+row)*stride + tx*4
					if !bytes.Equal(cur[off:off+tw*4], prev[off:off+tw*4]) {
						changed = true
						break
					}
				}
				if changed {
					dirtyTiles = append(dirtyTiles, tileRect{x: tx, y: ty, w: tw, h: th})
				}
			}
		}
		if len(dirtyTiles) == 0 {
			return nil, 0, nil
		}
		if totalTiles > 0 && len(dirtyTiles)*100/totalTiles > 55 {
			forceKeyframe = true
		} else {
			regions = dirtyTiles
			for _, r := range regions {
				for row := 0; row < r.h; row++ {
					off := (r.y+row)*stride + r.x*4
					copy(prev[off:off+r.w*4], cur[off:off+r.w*4])
				}
			}
		}
	}

	if forceKeyframe {
		copy(prev, cur)
		strips := s.workers
		if h < 256 {
			strips = 1
		}
		stripH := ((h+strips-1)/strips + 3) / 4 * 4
		for y := 0; y < h; y += stripH {
			sh := stripH
			if y+sh > h {
				sh = h - y
			}
			regions = append(regions, tileRect{x: 0, y: y, w: w, h: sh})
		}
	}

	results := make([]encodedTile, len(regions))
	var wg sync.WaitGroup
	ch := make(chan int, len(regions))
	for i := range regions {
		ch <- i
	}
	close(ch)
	nWorkers := s.workers
	if len(regions) < nWorkers {
		nWorkers = len(regions)
	}
	wg.Add(nWorkers)
	for wi := 0; wi < nWorkers; wi++ {
		go func() {
			defer wg.Done()
			for idx := range ch {
				r := regions[idx]
				data, dx, dy, dw, dh := encodeRegionDirectYCbCr(cur, stride, isRGBA, r, scalePct, quality)
				results[idx] = encodedTile{x: dx, y: dy, w: dw, h: dh, data: data}
			}
		}()
	}
	wg.Wait()

	outW := (w * scalePct) / 100
	outH := (h * scalePct) / 100
	totalBytes := 16
	validCount := 0
	for _, res := range results {
		if len(res.data) > 0 {
			totalBytes += 12 + len(res.data)
			validCount++
		}
	}
	if validCount == 0 {
		return nil, 0, nil
	}

	pkt := make([]byte, 0, totalBytes)
	var hdr [16]byte
	hdr[0] = 0x01
	if forceKeyframe {
		hdr[1] = 0x01
	}
	binary.BigEndian.PutUint16(hdr[2:4], uint16(outW))
	binary.BigEndian.PutUint16(hdr[4:6], uint16(outH))
	binary.BigEndian.PutUint16(hdr[6:8], uint16(validCount))
	binary.BigEndian.PutUint64(hdr[8:16], uint64(timestampMs))
	pkt = append(pkt, hdr[:]...)

	var thdr [12]byte
	for _, res := range results {
		if len(res.data) == 0 {
			continue
		}
		binary.BigEndian.PutUint16(thdr[0:2], uint16(res.x))
		binary.BigEndian.PutUint16(thdr[2:4], uint16(res.y))
		binary.BigEndian.PutUint16(thdr[4:6], uint16(res.w))
		binary.BigEndian.PutUint16(thdr[6:8], uint16(res.h))
		binary.BigEndian.PutUint32(thdr[8:12], uint32(len(res.data)))
		pkt = append(pkt, thdr[:]...)
		pkt = append(pkt, res.data...)
	}
	return pkt, validCount, nil
}
