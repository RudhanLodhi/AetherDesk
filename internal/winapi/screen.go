package winapi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/kirides/go-d3d/d3d11"
	"github.com/kirides/go-d3d/outputduplication"
)

var (
	user32 = syscall.NewLazyDLL("user32.dll")
	gdi32  = syscall.NewLazyDLL("gdi32.dll")

	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware            = user32.NewProc("SetProcessDPIAware")
	procGetDC                         = user32.NewProc("GetDC")
	procReleaseDC                     = user32.NewProc("ReleaseDC")
	procGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	procEnumDisplayMonitors           = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW               = user32.NewProc("GetMonitorInfoW")
	procGetCursorInfo                 = user32.NewProc("GetCursorInfo")
	procGetIconInfo                   = user32.NewProc("GetIconInfo")
	procDrawIconEx                    = user32.NewProc("DrawIconEx")

	procCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC           = gdi32.NewProc("DeleteDC")
	procCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	procSelectObject       = gdi32.NewProc("SelectObject")
	procDeleteObject       = gdi32.NewProc("DeleteObject")
	procBitBlt             = gdi32.NewProc("BitBlt")
)

var ErrDesktopUnavailable = errors.New("desktop capture unavailable (screen may be locked or showing a UAC prompt)")

const (
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79

	srccopy    = 0x00CC0020
	dibRGBCols = 0
	biRGB      = 0

	cursorShowing = 0x00000001
	diNormal      = 0x0003

	monitorInfoPrimary = 0x00000001

	TileSize = 128
)

type rect struct {
	Left, Top, Right, Bottom int32
}

type point struct {
	X, Y int32
}

type monitorInfoExW struct {
	CbSize    uint32
	RcMonitor rect
	RcWork    rect
	DwFlags   uint32
	SzDevice  [32]uint16
}

type bitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type bitmapInfo struct {
	BmiHeader bitmapInfoHeader
	BmiColors [1]uint32
}

type cursorInfo struct {
	CbSize      uint32
	Flags       uint32
	HCursor     uintptr
	PtScreenPos point
}

type iconInfo struct {
	FIcon    int32
	XHotspot uint32
	YHotspot uint32
	_pad     uint32
	HbmMask  uintptr
	HbmColor uintptr
}

type Monitor struct {
	Index     int    `json:"index"`
	Name      string `json:"name"`
	X         int    `json:"x"`
	Y         int    `json:"y"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	IsPrimary bool   `json:"isPrimary"`
}

func EnableDPIAwareness() {
	const perMonitorAwareV2 = ^uintptr(3)
	if procSetProcessDpiAwarenessContext.Find() == nil {
		ret, _, _ := procSetProcessDpiAwarenessContext.Call(perMonitorAwareV2)
		if ret != 0 {
			return
		}
	}
	if procSetProcessDPIAware.Find() == nil {
		_, _, _ = procSetProcessDPIAware.Call()
	}
}

func VirtualDesktopBounds() (x, y, w, h int) {
	vx, _, _ := procGetSystemMetrics.Call(smXVirtualScreen)
	vy, _, _ := procGetSystemMetrics.Call(smYVirtualScreen)
	vw, _, _ := procGetSystemMetrics.Call(smCXVirtualScreen)
	vh, _, _ := procGetSystemMetrics.Call(smCYVirtualScreen)
	return int(int32(vx)), int(int32(vy)), int(int32(vw)), int(int32(vh))
}

var (
	monitorEnumMu   sync.Mutex
	monitorEnumBuf  []Monitor
	monitorCacheMu  sync.RWMutex
	monitorCache    []Monitor
	monitorCacheAt  time.Time
	monitorEnumOnce sync.Once
	monitorEnumCB   uintptr
)

func initMonitorCallback() {
	monitorEnumOnce.Do(func() {
		monitorEnumCB = syscall.NewCallback(func(hMon uintptr, hdc uintptr, lprc uintptr, lparam uintptr) uintptr {
			var mi monitorInfoExW
			mi.CbSize = uint32(unsafe.Sizeof(mi))
			ret, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi)))
			if ret != 0 {
				name := syscall.UTF16ToString(mi.SzDevice[:])
				if name == "" {
					name = fmt.Sprintf("Display %d", len(monitorEnumBuf)+1)
				}
				monitorEnumBuf = append(monitorEnumBuf, Monitor{
					Index:     len(monitorEnumBuf),
					Name:      name,
					X:         int(mi.RcMonitor.Left),
					Y:         int(mi.RcMonitor.Top),
					Width:     int(mi.RcMonitor.Right - mi.RcMonitor.Left),
					Height:    int(mi.RcMonitor.Bottom - mi.RcMonitor.Top),
					IsPrimary: (mi.DwFlags & monitorInfoPrimary) != 0,
				})
			}
			return 1
		})
	})
}

// ListMonitors enumerates connected displays using a single reusable Win32 callback
// (avoiding Go's 2000-slot Windows syscall.NewCallback limit!) with a short 2s cache.
func ListMonitors() []Monitor {
	monitorCacheMu.RLock()
	if len(monitorCache) > 0 && time.Since(monitorCacheAt) < 2*time.Second {
		out := make([]Monitor, len(monitorCache))
		copy(out, monitorCache)
		monitorCacheMu.RUnlock()
		return out
	}
	monitorCacheMu.RUnlock()

	return ListMonitorsUncached()
}

// ListMonitorsUncached forces an immediate EnumDisplayMonitors syscall while still reusing the single callback.
func ListMonitorsUncached() []Monitor {
	initMonitorCallback()

	monitorEnumMu.Lock()
	monitorEnumBuf = monitorEnumBuf[:0]
	_, _, _ = procEnumDisplayMonitors.Call(0, 0, monitorEnumCB, 0)
	mons := make([]Monitor, len(monitorEnumBuf))
	copy(mons, monitorEnumBuf)
	monitorEnumMu.Unlock()

	if len(mons) == 0 {
		vx, vy, vw, vh := VirtualDesktopBounds()
		if vw > 0 && vh > 0 {
			mons = append(mons, Monitor{
				Index:     0,
				Name:      "Primary Display",
				X:         vx,
				Y:         vy,
				Width:     vw,
				Height:    vh,
				IsPrimary: true,
			})
		}
	}

	monitorCacheMu.Lock()
	monitorCache = make([]Monitor, len(mons))
	copy(monitorCache, mons)
	monitorCacheAt = time.Now()
	monitorCacheMu.Unlock()

	return mons
}

type tileRect struct {
	x, y, w, h int
}

type encodedTile struct {
	x, y, w, h int
	data       []byte
}

// ScreenCapturer uses GPU-accelerated DXGI Desktop Duplication (primary, ~5-15ms)
// with seamless fallback to GDI BitBlt, paired with 8-core direct YCbCr 4:2:0 encoding.
type ScreenCapturer struct {
	mu sync.Mutex

	// DXGI Desktop Duplication state
	d3dDevice  *d3d11.ID3D11Device
	d3dCtx     *d3d11.ID3D11DeviceContext
	dxgiDup    *outputduplication.OutputDuplicator
	dxgiMonIdx int
	dxgiRGBA   *image.RGBA
	dxgiFailed bool
	dxgiHasImg bool

	// GDI fallback state
	lastMonitorIdx int
	lastScalePct   int
	width          int
	height         int
	memDC          uintptr
	hBitmap        uintptr
	oldObj         uintptr
	bitsPtr        unsafe.Pointer
	bufSize        int

	prevFrame []byte
	workers   int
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
		dxgiMonIdx:     -1,
		lastMonitorIdx: -1,
		lastScalePct:   100,
		workers:        w,
	}
}

func (s *ScreenCapturer) UsingDXGI() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dxgiDup != nil && !s.dxgiFailed
}

func (s *ScreenCapturer) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseDXGI()
	s.releaseGDI()
}

func (s *ScreenCapturer) releaseDXGI() {
	if s.dxgiDup != nil {
		s.dxgiDup.Release()
		s.dxgiDup = nil
	}
	if s.d3dCtx != nil {
		s.d3dCtx.Release()
		s.d3dCtx = nil
	}
	if s.d3dDevice != nil {
		s.d3dDevice.Release()
		s.d3dDevice = nil
	}
	s.dxgiMonIdx = -1
	s.dxgiRGBA = nil
	s.dxgiHasImg = false
}

func (s *ScreenCapturer) ensureDXGI(mon Monitor) bool {
	if s.dxgiFailed {
		return false
	}
	if s.dxgiDup != nil && s.dxgiMonIdx == mon.Index && s.dxgiRGBA != nil &&
		s.dxgiRGBA.Bounds().Dx() == mon.Width && s.dxgiRGBA.Bounds().Dy() == mon.Height {
		return true
	}
	s.releaseDXGI()

	dev, ctx, err := d3d11.NewD3D11Device()
	if err != nil {
		s.dxgiFailed = true
		return false
	}
	dup, err := outputduplication.NewIDXGIOutputDuplication(dev, ctx, uint(mon.Index))
	if err != nil {
		ctx.Release()
		dev.Release()
		return false
	}
	bounds, err := dup.GetBounds()
	if err != nil || bounds.Dx() <= 0 || bounds.Dy() <= 0 {
		dup.Release()
		ctx.Release()
		dev.Release()
		return false
	}
	dup.DrawPointer = true
	s.d3dDevice = dev
	s.d3dCtx = ctx
	s.dxgiDup = dup
	s.dxgiMonIdx = mon.Index
	s.dxgiRGBA = image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	s.dxgiHasImg = false
	return true
}

func (s *ScreenCapturer) releaseGDI() {
	if s.memDC != 0 {
		if s.oldObj != 0 {
			_, _, _ = procSelectObject.Call(s.memDC, s.oldObj)
			s.oldObj = 0
		}
		if s.hBitmap != 0 {
			_, _, _ = procDeleteObject.Call(s.hBitmap)
			s.hBitmap = 0
		}
		_, _, _ = procDeleteDC.Call(s.memDC)
		s.memDC = 0
	}
	s.bitsPtr = nil
	s.width = 0
	s.height = 0
	s.bufSize = 0
	s.prevFrame = nil
	s.lastMonitorIdx = -1
}

func (s *ScreenCapturer) ensureGDI(screenDC uintptr, w, h int) error {
	if s.memDC != 0 && s.width == w && s.height == h {
		return nil
	}
	s.releaseGDI()

	memDC, _, err := procCreateCompatibleDC.Call(screenDC)
	if memDC == 0 {
		return fmt.Errorf("CreateCompatibleDC failed: %v", err)
	}

	var bi bitmapInfo
	bi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bi.BmiHeader))
	bi.BmiHeader.BiWidth = int32(w)
	bi.BmiHeader.BiHeight = -int32(h)
	bi.BmiHeader.BiPlanes = 1
	bi.BmiHeader.BiBitCount = 32
	bi.BmiHeader.BiCompression = biRGB

	var bits unsafe.Pointer
	hBmp, _, err := procCreateDIBSection.Call(
		memDC,
		uintptr(unsafe.Pointer(&bi)),
		dibRGBCols,
		uintptr(unsafe.Pointer(&bits)),
		0,
		0,
	)
	if hBmp == 0 || bits == nil {
		_, _, _ = procDeleteDC.Call(memDC)
		return fmt.Errorf("CreateDIBSection failed: %v", err)
	}

	oldObj, _, _ := procSelectObject.Call(memDC, hBmp)
	s.memDC = memDC
	s.hBitmap = hBmp
	s.oldObj = oldObj
	s.bitsPtr = bits
	s.width = w
	s.height = h
	s.bufSize = w * h * 4
	s.prevFrame = make([]byte, s.bufSize)
	return nil
}

func drawCursorOnDC(memDC uintptr, monX, monY int) {
	var ci cursorInfo
	ci.CbSize = uint32(unsafe.Sizeof(ci))
	ret, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci)))
	if ret == 0 || (ci.Flags&cursorShowing) == 0 || ci.HCursor == 0 {
		return
	}
	x := int(ci.PtScreenPos.X) - monX
	y := int(ci.PtScreenPos.Y) - monY

	var ii iconInfo
	if r, _, _ := procGetIconInfo.Call(ci.HCursor, uintptr(unsafe.Pointer(&ii))); r != 0 {
		x -= int(ii.XHotspot)
		y -= int(ii.YHotspot)
		if ii.HbmMask != 0 {
			_, _, _ = procDeleteObject.Call(ii.HbmMask)
		}
		if ii.HbmColor != 0 {
			_, _, _ = procDeleteObject.Call(ii.HbmColor)
		}
	}
	_, _, _ = procDrawIconEx.Call(memDC, uintptr(x), uintptr(y), ci.HCursor, 0, 0, 0, 0, diNormal)
}

// encodeRegionDirectYCbCr converts RGBA or BGRA directly to YCbCr 4:2:0 (optionally scaled) in one fast pass.
func encodeRegionDirectYCbCr(cur []byte, fullStride int, isRGBA bool, r tileRect, scalePct int, quality int) ([]byte, int, int, int, int) {
	dstX := (r.x * scalePct) / 100
	dstY := (r.y * scalePct) / 100
	dstW := (r.w * scalePct) / 100
	dstH := (r.h * scalePct) / 100
	if dstW < 2 {
		dstW = 2
	}
	if dstH < 2 {
		dstH = 2
	}

	rOff, gOff, bOff := 2, 1, 0
	if isRGBA {
		rOff, gOff, bOff = 0, 1, 2
	}

	ycc := image.NewYCbCr(image.Rect(0, 0, dstW, dstH), image.YCbCrSubsampleRatio420)
	yPix := ycc.Y
	cbPix := ycc.Cb
	crPix := ycc.Cr
	yStride := ycc.YStride
	cStride := ycc.CStride

	if scalePct == 100 {
		for row := 0; row < dstH; row++ {
			srcRow := (r.y+row)*fullStride + r.x*4
			yOff := row * yStride
			sampleChroma := (row & 1) == 0
			cOff := (row >> 1) * cStride
			for col := 0; col < dstW; col++ {
				si := srcRow + col*4
				rv := int32(cur[si+rOff])
				g := int32(cur[si+gOff])
				b := int32(cur[si+bOff])
				yPix[yOff+col] = uint8((19595*rv + 38470*g + 7471*b + 1<<15) >> 16)
				if sampleChroma && (col&1) == 0 {
					ci := cOff + (col >> 1)
					cb := (-11056*rv - 21712*g + 32768*b + 257<<15) >> 16
					cr := (32768*rv - 27440*g - 5328*b + 257<<15) >> 16
					if cb < 0 {
						cb = 0
					} else if cb > 255 {
						cb = 255
					}
					if cr < 0 {
						cr = 0
					} else if cr > 255 {
						cr = 255
					}
					cbPix[ci] = uint8(cb)
					crPix[ci] = uint8(cr)
				}
			}
		}
	} else {
		stepX := (r.w << 16) / dstW
		stepY := (r.h << 16) / dstH
		for row := 0; row < dstH; row++ {
			sy := r.y + ((row * stepY) >> 16)
			srcRow := sy * fullStride
			yOff := row * yStride
			sampleChroma := (row & 1) == 0
			cOff := (row >> 1) * cStride
			fx := r.x << 16
			for col := 0; col < dstW; col++ {
				si := srcRow + (fx>>16)*4
				fx += stepX
				rv := int32(cur[si+rOff])
				g := int32(cur[si+gOff])
				b := int32(cur[si+bOff])
				yPix[yOff+col] = uint8((19595*rv + 38470*g + 7471*b + 1<<15) >> 16)
				if sampleChroma && (col&1) == 0 {
					ci := cOff + (col >> 1)
					cb := (-11056*rv - 21712*g + 32768*b + 257<<15) >> 16
					cr := (32768*rv - 27440*g - 5328*b + 257<<15) >> 16
					if cb < 0 {
						cb = 0
					} else if cb > 255 {
						cb = 255
					}
					if cr < 0 {
						cr = 0
					} else if cr > 255 {
						cr = 255
					}
					cbPix[ci] = uint8(cb)
					crPix[ci] = uint8(cr)
				}
			}
		}
	}

	var buf bytes.Buffer
	buf.Grow(dstW * dstH / 10)
	if err := jpeg.Encode(&buf, ycc, &jpeg.Options{Quality: quality}); err != nil {
		return nil, 0, 0, 0, 0
	}
	return buf.Bytes(), dstX, dstY, dstW, dstH
}

func (s *ScreenCapturer) safeDXGIGetImage(timeout uint) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("dxgi panic recovered: %v", r)
		}
	}()
	// Verify bounds match before GetImage (prevents slice-bounds panic when a fullscreen game changes resolution!)
	if bounds, bErr := s.dxgiDup.GetBounds(); bErr == nil && bounds.Dx() > 0 && bounds.Dy() > 0 {
		if s.dxgiRGBA == nil || s.dxgiRGBA.Bounds().Dx() != bounds.Dx() || s.dxgiRGBA.Bounds().Dy() != bounds.Dy() {
			s.dxgiRGBA = image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
			s.dxgiHasImg = false
		}
	}
	return s.dxgiDup.GetImage(s.dxgiRGBA, timeout)
}

// CaptureDiffPacket uses GPU DXGI Desktop Duplication when available (5-15ms!), falling back to GDI BitBlt cleanly.
func (s *ScreenCapturer) CaptureDiffPacket(mon Monitor, quality int, scalePct int, forceKeyframe bool, timestampMs int64) ([]byte, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if mon.Width <= 0 || mon.Height <= 0 {
		return nil, 0, fmt.Errorf("invalid monitor dimensions")
	}
	if scalePct != 50 && scalePct != 75 && scalePct != 100 {
		scalePct = 100
	}

	var cur []byte
	var w, h, stride int
	isRGBA := false

	// Primary Path: GPU-accelerated DXGI Desktop Duplication (panic-safe against fullscreen game mode switches!)
	if s.ensureDXGI(mon) {
		timeout := uint(16)
		if forceKeyframe && !s.dxgiHasImg {
			timeout = 120
		}
		err := s.safeDXGIGetImage(timeout)
		if err == nil {
			s.dxgiHasImg = true
			w = s.dxgiRGBA.Bounds().Dx()
			h = s.dxgiRGBA.Bounds().Dy()
			stride = s.dxgiRGBA.Stride
			cur = s.dxgiRGBA.Pix
			isRGBA = true
		} else if errors.Is(err, outputduplication.ErrNoImageYet) {
			if forceKeyframe && s.dxgiHasImg {
				// Re-encode cached GPU image immediately (e.g. quality/scale switched on static desktop)
				w = s.dxgiRGBA.Bounds().Dx()
				h = s.dxgiRGBA.Bounds().Dy()
				stride = s.dxgiRGBA.Stride
				cur = s.dxgiRGBA.Pix
				isRGBA = true
			} else if !forceKeyframe {
				// Zero GPU/CPU work when screen is completely static!
				return nil, 0, nil
			}
		} else {
			// DXGI session lost (resolution change, exclusive fullscreen game, UAC, lock screen) -> release & fall back to GDI cleanly
			s.releaseDXGI()
		}
	}

	// Fallback Path: Win32 GDI BitBlt
	if cur == nil {
		screenDC, _, _ := procGetDC.Call(0)
		if screenDC == 0 {
			return nil, 0, ErrDesktopUnavailable
		}
		defer procReleaseDC.Call(0, screenDC)

		if err := s.ensureGDI(screenDC, mon.Width, mon.Height); err != nil {
			return nil, 0, err
		}
		ret, _, _ := procBitBlt.Call(
			s.memDC,
			0, 0,
			uintptr(mon.Width), uintptr(mon.Height),
			screenDC,
			uintptr(mon.X), uintptr(mon.Y),
			srccopy,
		)
		if ret == 0 {
			return nil, 0, ErrDesktopUnavailable
		}
		drawCursorOnDC(s.memDC, mon.X, mon.Y)
		cur = unsafe.Slice((*byte)(s.bitsPtr), s.bufSize)
		w = mon.Width
		h = mon.Height
		stride = w * 4
		isRGBA = false
	}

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
	if len(regions) <= 2 || s.workers == 1 {
		for i, r := range regions {
			data, dx, dy, dw, dh := encodeRegionDirectYCbCr(cur, stride, isRGBA, r, scalePct, quality)
			results[i] = encodedTile{x: dx, y: dy, w: dw, h: dh, data: data}
		}
	} else {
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
	}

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

// CaptureRawFrame captures the current monitor image using DXGI Desktop Duplication (or GDI fallback)
// and returns raw RGBA/BGRA pixels directly for zero-copy H.264 MFT encoding.
// Returns (nil, 0, 0, 0, false, nil) when the desktop has not changed since the last frame and forceReturn is false.
func (s *ScreenCapturer) CaptureRawFrame(mon Monitor, forceReturn bool) (pix []byte, w, h, stride int, isRGBA bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if mon.Width <= 0 || mon.Height <= 0 {
		return nil, 0, 0, 0, false, fmt.Errorf("invalid monitor dimensions")
	}

	if s.ensureDXGI(mon) {
		timeout := uint(8) // Tight 8ms wait for true 60 FPS cadence!
		if forceReturn && !s.dxgiHasImg {
			timeout = 120
		}
		err := s.safeDXGIGetImage(timeout)
		if err == nil {
			s.dxgiHasImg = true
			return s.dxgiRGBA.Pix, s.dxgiRGBA.Bounds().Dx(), s.dxgiRGBA.Bounds().Dy(), s.dxgiRGBA.Stride, true, nil
		}
		if errors.Is(err, outputduplication.ErrNoImageYet) {
			if forceReturn && s.dxgiHasImg {
				return s.dxgiRGBA.Pix, s.dxgiRGBA.Bounds().Dx(), s.dxgiRGBA.Bounds().Dy(), s.dxgiRGBA.Stride, true, nil
			}
			if !forceReturn {
				return nil, 0, 0, 0, false, nil
			}
			// forceReturn && !s.dxgiHasImg: desktop was completely static during initial DXGI wait -> fall through to GDI for instant first frame!
		} else {
			s.releaseDXGI()
		}
	}

	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return nil, 0, 0, 0, false, ErrDesktopUnavailable
	}
	defer procReleaseDC.Call(0, screenDC)

	if err := s.ensureGDI(screenDC, mon.Width, mon.Height); err != nil {
		return nil, 0, 0, 0, false, err
	}
	ret, _, _ := procBitBlt.Call(
		s.memDC,
		0, 0,
		uintptr(mon.Width), uintptr(mon.Height),
		screenDC,
		uintptr(mon.X), uintptr(mon.Y),
		srccopy,
	)
	if ret == 0 {
		return nil, 0, 0, 0, false, ErrDesktopUnavailable
	}
	drawCursorOnDC(s.memDC, mon.X, mon.Y)
	cur := unsafe.Slice((*byte)(s.bitsPtr), s.bufSize)
	return cur, mon.Width, mon.Height, mon.Width * 4, false, nil
}
