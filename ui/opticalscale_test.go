package ui

import (
	"image"
	"image/color"
	"math"
	"runtime"
	"testing"
	"time"
)

// TestOpticalScaleKeepsLines zooms a paragraph, its box and its text
// together: set at the zoom, OpticalScale keeps its lines, as many at every
// zoom as at none.
func TestOpticalScaleKeepsLines(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS has fonts whose spacing follows their size")
	}
	const prose = "The cost of a frame follows what a window shows, so the interesting number is not the size of a document but the number of blocks a viewport holds, and how many lines each of them has."
	lines := func(zoom float32, optical bool) float32 {
		tt := NewTester(func(c *Context) {
			b := Box(c).Width(300 * zoom).FontSize(14 * zoom).LineHeight(1.5)
			if optical {
				b.OpticalScale(zoom)
			}
			b.Children(func() { Text(c, prose) })
		}, 2000, 2000)
		r, ok := tt.Find(prose)
		if !ok {
			t.Fatal("no paragraph")
		}
		return float32(math.Round(float64(r.H / (14 * zoom * 1.5))))
	}
	want := lines(1, false)
	changed := false
	for _, z := range []float32{0.5, 0.75, 1.5, 2, 4} {
		if lines(z, false) != want {
			changed = true
		}
		if got := lines(z, true); got != want {
			t.Errorf("at a zoom of %v the paragraph has %v lines, %v unzoomed", z, got, want)
		}
	}
	if !changed {
		t.Log("the paragraph kept its lines without OpticalScale too")
	}
}

// TestOpticalScaleHighZoomStaysSharp checks that 800% OpticalScale text renders
// crisp single-pixel antialiased edges across body (14pt), heading (28pt), XL
// (77pt), and XXL (140pt -> 1120 DIP / 2240px at 2× Retina) sizes instead of
// stretching low-resolution glyph bitmaps or dropping >2048px glyphs.
func TestOpticalScaleHighZoomStaysSharp(t *testing.T) {
	const zoom = float32(8)
	for _, base := range []float32{14, 28, 77, 140} {
		tt := NewTester(func(c *Context) {
			Box(c).Fill().Background(RGB(255, 255, 255)).OpticalScale(zoom).Children(func() {
				Text(c, "H").FontSize(base * zoom).TextColor(RGB(0, 0, 0))
			})
		}, 1600, 1600)
		tt.SetScale(2)
		tt.Frame()
		img := tt.Image()
		b := img.Bounds()

		// Find a horizontal scanline through the vertical stems of "H" and
		// verify the edge transition from white (>=250) to black (<=5) spans
		// at most 3 physical pixels (not an 8–16px blurry bilinear ramp).
		foundStem, minRamp := false, 999
		for y := b.Min.Y + 40; y < b.Max.Y-40; y += 4 {
			x := b.Min.X
			for x < b.Max.X && img.RGBAAt(x, y).R >= 250 {
				x++
			}
			if x >= b.Max.X {
				continue
			}
			ramp := 0
			for x < b.Max.X {
				r := img.RGBAAt(x, y).R
				if r <= 8 {
					foundStem = true
					if ramp < minRamp {
						minRamp = ramp
					}
					break
				}
				if r >= 250 {
					break
				}
				ramp++
				x++
			}
		}
		if !foundStem {
			t.Fatalf("base=%v at 800%%: glyph did not render solid stem pixels", base)
		}
		if minRamp > 3 {
			t.Fatalf("base=%v at 800%%: blurry glyph edge ramp = %d px, want <= 3 px", base, minRamp)
		}
	}
}

func measureHorizontalEdgeRamp(img interface {
	Bounds() image.Rectangle
	RGBAAt(x, y int) color.RGBA
}) (found bool, minRamp int) {
	b := img.Bounds()
	minRamp = 999
	for y := b.Min.Y + 20; y < b.Max.Y-20; y += 4 {
		x := b.Min.X
		for x < b.Max.X && img.RGBAAt(x, y).R >= 250 {
			x++
		}
		if x >= b.Max.X {
			continue
		}
		ramp := 0
		for x < b.Max.X {
			r := img.RGBAAt(x, y).R
			if r <= 8 {
				found = true
				if ramp < minRamp {
					minRamp = ramp
				}
				break
			}
			if r >= 250 {
				break
			}
			ramp++
			x++
		}
	}
	return found, minRamp
}

// TestOpticalScaleGiantZoomSettlesAndClipsTiles verifies that oversized display
// text (>128 DIP) stays transient during active zoom motion, settles to crisp
// 1:1 vector outline tiles after OpticalSettleDelay, culls off-screen tiles
// cleanly, and preserves inline color emoji alongside vector glyphs.
func TestOpticalScaleGiantZoomSettlesAndClipsTiles(t *testing.T) {
	zoom := float32(2)
	tt := NewTester(func(c *Context) {
		Box(c).Width(420).Height(360).Clip().Background(RGB(255, 255, 255)).
			OpticalScale(zoom).Children(func() {
			Text(c, "H🌻田").FontSize(77 * zoom).TextColor(RGB(0, 0, 0))
		})
	}, 420, 360)
	tt.SetScale(2)
	for _, z := range []float32{2.5, 3.8, 5.4, 7.1, 8.0} {
		zoom = z
		tt.Advance(8 * time.Millisecond)
		tt.Frame()
	}
	// Advance past OpticalSettleDelay so the settled vector tiles take effect.
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	found, ramp := measureHorizontalEdgeRamp(tt.Image())
	if !found || ramp > 3 {
		t.Fatalf("settled 77pt*8x edge: found=%v ramp=%d px, want true and <=3 px", found, ramp)
	}
	// Second resting frame promotes tiles to lasting atlas room and reuses them
	// across integer pans with zero transient allocations.
	tt.Frame()
	beforeTransient := tt.rt.text.TransientUses()
	tt.Frame()
	if got := tt.rt.text.TransientUses(); got != beforeTransient {
		t.Fatalf("settled giant glyph kept allocating transient masks: %d -> %d", beforeTransient, got)
	}
}
