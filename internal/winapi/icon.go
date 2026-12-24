package winapi

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
)

// RenderAppIconPNG procedurally renders the crisp AetherDesk dual-display emblem at size×size pixels.
func RenderAppIconPNG(size int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	s := float64(size)

	// Rounded square background with deep midnight-to-indigo gradient + subtle cyan top-left glow
	rad := s * 0.22
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			fx, fy := float64(x)+0.5, float64(y)+0.5
			alpha := roundedRectCoverage(fx, fy, 1, 1, s-2, s-2, rad)
			if alpha <= 0 {
				continue
			}
			t := (fx + fy) / (2 * s)
			// Base gradient: #0f172a -> #1e1b4b
			r := lerp(15, 30, t)
			g := lerp(23, 27, t)
			b := lerp(42, 75, t)

			// Soft cyan ambient glow near top-left
			dGlow := math.Hypot(fx-s*0.28, fy-s*0.26) / (s * 0.72)
			if dGlow < 1 {
				gl := math.Pow(1-dGlow, 2.2) * 0.45
				r = lerp(r, 56, gl)
				g = lerp(g, 189, gl)
				b = lerp(b, 248, gl)
			}

			// Subtle 1px inner border highlight
			innerAlpha := roundedRectCoverage(fx, fy, 2.2, 2.2, s-4.4, s-4.4, math.Max(1, rad-1.2))
			border := math.Max(0, alpha-innerAlpha)
			if border > 0 {
				r = lerp(r, 96, border*0.55)
				g = lerp(g, 210, border*0.55)
				b = lerp(b, 255, border*0.55)
			}

			img.SetNRGBA(x, y, color.NRGBA{
				R: clampByte(r),
				G: clampByte(g),
				B: clampByte(b),
				A: clampByte(alpha * 255),
			})
		}
	}

	// Draw back screen (top-left) - glowing cyan outline
	stroke := math.Max(1.6, s*0.072)
	drawRoundedRectStroke(img, s*0.18, s*0.20, s*0.50, s*0.36, s*0.07, stroke, color.NRGBA{56, 189, 248, 255})

	// Draw front screen (bottom-right) - frosted fill + crisp white-cyan outline
	fillRoundedRect(img, s*0.32, s*0.42, s*0.50, s*0.36, s*0.07, color.NRGBA{14, 165, 233, 92})
	drawRoundedRectStroke(img, s*0.32, s*0.42, s*0.50, s*0.36, s*0.07, stroke, color.NRGBA{224, 242, 254, 255})

	// Small glowing link dot inside overlapping bridge
	cx, cy := s*0.50, s*0.50
	dotR := s * 0.065
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			d := math.Hypot(float64(x)+0.5-cx, float64(y)+0.5-cy)
			if d < dotR+1 {
				cov := clamp01(dotR + 0.5 - d)
				blendPixel(img, x, y, color.NRGBA{52, 211, 153, clampByte(cov * 255)})
			}
		}
	}

	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

// BuildMultiSizeICO builds a valid Windows .ico containing 16, 32, 48, and 256px PNG frames.
func BuildMultiSizeICO() []byte {
	sizes := []int{16, 32, 48, 256}
	frames := make([][]byte, len(sizes))
	for i, sz := range sizes {
		frames[i] = RenderAppIconPNG(sz)
	}
	var buf bytes.Buffer
	// ICONDIR
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // Type 1 = ICO
	_ = binary.Write(&buf, binary.LittleEndian, uint16(len(sizes)))

	offset := uint32(6 + 16*len(sizes))
	for i, sz := range sizes {
		dim := byte(sz)
		if sz >= 256 {
			dim = 0
		}
		buf.WriteByte(dim)
		buf.WriteByte(dim)
		buf.WriteByte(0)
		buf.WriteByte(0)
		_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
		_ = binary.Write(&buf, binary.LittleEndian, uint16(32))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(frames[i])))
		_ = binary.Write(&buf, binary.LittleEndian, offset)
		offset += uint32(len(frames[i]))
	}
	for _, f := range frames {
		buf.Write(f)
	}
	return buf.Bytes()
}

func roundedRectSDF(px, py, x, y, w, h, r float64) float64 {
	cx := x + w/2
	cy := y + h/2
	dx := math.Abs(px-cx) - (w/2 - r)
	dy := math.Abs(py-cy) - (h/2 - r)
	outside := math.Hypot(math.Max(dx, 0), math.Max(dy, 0))
	inside := math.Min(math.Max(dx, dy), 0)
	return outside + inside - r
}

func roundedRectCoverage(px, py, x, y, w, h, r float64) float64 {
	d := roundedRectSDF(px, py, x, y, w, h, r)
	return clamp01(0.5 - d)
}

func fillRoundedRect(img *image.NRGBA, x, y, w, h, r float64, c color.NRGBA) {
	b := img.Bounds()
	for py := b.Min.Y; py < b.Max.Y; py++ {
		for px := b.Min.X; px < b.Max.X; px++ {
			cov := roundedRectCoverage(float64(px)+0.5, float64(py)+0.5, x, y, w, h, r)
			if cov > 0 {
				blendPixel(img, px, py, color.NRGBA{c.R, c.G, c.B, clampByte(float64(c.A) * cov)})
			}
		}
	}
}

func drawRoundedRectStroke(img *image.NRGBA, x, y, w, h, r, stroke float64, c color.NRGBA) {
	b := img.Bounds()
	half := stroke / 2
	for py := b.Min.Y; py < b.Max.Y; py++ {
		for px := b.Min.X; px < b.Max.X; px++ {
			d := math.Abs(roundedRectSDF(float64(px)+0.5, float64(py)+0.5, x, y, w, h, r))
			cov := clamp01(half + 0.5 - d)
			if cov > 0 {
				blendPixel(img, px, py, color.NRGBA{c.R, c.G, c.B, clampByte(float64(c.A) * cov)})
			}
		}
	}
}

func blendPixel(img *image.NRGBA, x, y int, src color.NRGBA) {
	if src.A == 0 {
		return
	}
	dst := img.NRGBAAt(x, y)
	sa := float64(src.A) / 255.0
	da := float64(dst.A) / 255.0
	oa := sa + da*(1-sa)
	if oa <= 0 {
		return
	}
	r := (float64(src.R)*sa + float64(dst.R)*da*(1-sa)) / oa
	g := (float64(src.G)*sa + float64(dst.G)*da*(1-sa)) / oa
	b := (float64(src.B)*sa + float64(dst.B)*da*(1-sa)) / oa
	img.SetNRGBA(x, y, color.NRGBA{clampByte(r), clampByte(g), clampByte(b), clampByte(oa * 255)})
}

func lerp(a, b, t float64) float64 { return a + (b-a)*t }
func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
func clampByte(v float64) byte {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return byte(math.Round(v))
}
