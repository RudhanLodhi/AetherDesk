package winapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/jpeg"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const TileSize = 128

var (
	ErrDesktopUnavailable = errors.New("desktop capture unavailable (screen may be locked or showing a UAC prompt)")
	ErrDialogCancelled    = errors.New("folder selection cancelled")
)

type Monitor struct {
	Index     int    `json:"index"`
	Name      string `json:"name"`
	X         int    `json:"x"`
	Y         int    `json:"y"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	IsPrimary bool   `json:"isPrimary"`
}

type ClipboardItem struct {
	Kind string // "text" or "image"
	Text string
	PNG  []byte
	Hash string
}

type TrayCallbacks struct {
	OnOpenUI        func()
	OnCopyPIN       func()
	OnOpenReceived  func()
	OnToggleControl func()
	OnDisconnectAll func()
	OnQuit          func()
}

type tileRect struct {
	x, y, w, h int
}

type encodedTile struct {
	x, y, w, h int
	data       []byte
}

func ComputeClipboardHash(kind string, data []byte) string {
	h := sha256.New()
	h.Write([]byte(kind))
	h.Write([]byte("|"))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// WriteWakeFile persists the localhost wake URL so a second launch wakes our UI window cleanly.
func WriteWakeFile(dataDir, wakeURL string) {
	_ = os.WriteFile(filepath.Join(dataDir, ".wake"), []byte(wakeURL), 0600)
}

func RemoveWakeFile(dataDir string) {
	_ = os.Remove(filepath.Join(dataDir, ".wake"))
}

// WakeRunningInstance notifies an already-running AetherDesk instance to open its window.
func WakeRunningInstance(dataDir string) bool {
	b, err := os.ReadFile(filepath.Join(dataDir, ".wake"))
	if err != nil {
		return false
	}
	u := strings.TrimSpace(string(b))
	if !strings.HasPrefix(u, "http://127.0.0.1:") {
		return false
	}
	cli := &http.Client{Timeout: 2 * time.Second}
	resp, err := cli.Post(u, "text/plain", nil)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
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
