package ui

import (
	"math"
	"runtime"
	"testing"

	"github.com/egoist/mygo/internal/scene"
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

func TestMasterOpticalScaleZeroSettleJumpAndSharedGlyphs(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS has optical font scaling")
	}
	const sample = "Transformer Self-Attention 缩放彻底零跳动 120Hz"
	var (
		zooming          = false
		anchorX, anchorY = float64(42.3), float64(68.7)
		anchorZ          = float64(1.0)
		liveX, liveY     = float64(31.85), float64(54.15)
		liveZ            = float64(1.37)
		cardX, cardY     = float64(18.4), float64(24.6)
	)
	tt := NewTester(func(c *Context) {
		SetMasterOpticalScale(c, 2.0)
		world := Box(c.Key("world")).Absolute().Top(0).Left(0).Right(0).Bottom(0)
		SetSubpixelBoxes(world)
		camX, camY, camZ := liveX, liveY, liveZ
		if zooming {
			ratio := float32(liveZ / anchorZ)
			tx := float32((liveX - anchorX) * liveZ)
			ty := float32((liveY - anchorY) * liveZ)
			world.TransformOrigin(0, 0).Scale(ratio, ratio).Translate(tx, ty)
			camX, camY, camZ = anchorX, anchorY, anchorZ
		}
		world.Children(func() {
			z := float32(camZ)
			left := float32((camX + cardX) * camZ)
			top := float32((camY + cardY) * camZ)
			Box(c.Key("card")).Absolute().Left(left).Top(top).
				Width(320 * z).Padding(16 * z).Radius(12 * z).
				Background(RGB(255, 255, 255)).Border(1*z, RGB(200, 200, 200)).
				OpticalScale(z).
				Children(func() {
					Text(c, sample).FontSize(14 * z).LineHeight(1.6).TextColor(RGB(20, 20, 20))
				})
		})
	}, 900, 600)
	tt.SetScale(2)

	type screenGlyph struct {
		x, y, w, h     float32
		u, v, uw, vh   uint16
	}
	collect := func() (fills []scene.Op, glyphs []screenGlyph) {
		s := &tt.rt.scene
		for _, op := range s.Ops {
			switch op.Kind {
			case scene.OpFill:
				fills = append(fills, op)
			case scene.OpGlyphs:
				m := op.Transform
				for _, g := range s.Glyphs[op.Start:op.End] {
					gx, gy, gw, gh := g.X, g.Y, g.W, g.H
					if m.Set {
						gx, gy = m.Point(gx, gy)
						gw, gh = gw*m.A, gh*m.D
					}
					glyphs = append(glyphs, screenGlyph{
						x: gx, y: gy, w: gw, h: gh,
						u: g.U, v: g.V, uw: g.UW, vh: g.VH,
					})
				}
			}
		}
		return fills, glyphs
	}

	// 1. Verify zero glyph re-rasterizations across 0.5x..2.0x zoom range.
	zooming = false
	liveZ = 0.5
	tt.Frame() // drive a fresh frame after SetScale
	if !tt.rt.text.MaskAtlas.Mipmapped {
		t.Fatal("MaskAtlas.Mipmapped = false, want true")
	}
	_, baseGlyphs := collect()
	if len(baseGlyphs) == 0 {
		t.Fatal("no glyphs painted")
	}
	atlasVer := tt.rt.text.MaskAtlas.Version()
	for _, z := range []float64{0.73, 1.0, 1.37, 1.85, 2.0} {
		liveZ = z
		tt.Frame()
		_, got := collect()
		if len(got) != len(baseGlyphs) {
			t.Fatalf("zoom %v: %d glyphs, want %d", z, len(got), len(baseGlyphs))
		}
		for i := range got {
			if got[i].u != baseGlyphs[i].u || got[i].v != baseGlyphs[i].v || got[i].uw != baseGlyphs[i].uw || got[i].vh != baseGlyphs[i].vh {
				t.Fatalf("zoom %v glyph %d swapped atlas bitmap: got (%d,%d %dx%d), want (%d,%d %dx%d)",
					z, i, got[i].u, got[i].v, got[i].uw, got[i].vh, baseGlyphs[i].u, baseGlyphs[i].v, baseGlyphs[i].uw, baseGlyphs[i].vh)
			}
		}
		if gotVer := tt.rt.text.MaskAtlas.Version(); gotVer != atlasVer {
			t.Fatalf("zoom %v re-rasterized into MaskAtlas: version %d -> %d", z, atlasVer, gotVer)
		}
	}

	// 2. Verify 0.00px settle identity between frozen-layout world.Scale and settled native layout.
	anchorZ, liveZ = 1.0, 1.37
	zooming = true
	tt.Frame()
	zoomFills, zoomGlyphs := collect()

	zooming = false
	tt.Frame()
	settledFills, settledGlyphs := collect()

	if len(zoomFills) != len(settledFills) {
		t.Fatalf("fill count changed on settle: %d -> %d", len(zoomFills), len(settledFills))
	}
	for i := range zoomFills {
		a, b := zoomFills[i], settledFills[i]
		if math.Abs(float64(a.Rect.X-b.Rect.X)) > 1e-2 ||
			math.Abs(float64(a.Rect.Y-b.Rect.Y)) > 1e-2 ||
			math.Abs(float64(a.Rect.W-b.Rect.W)) > 1e-2 ||
			math.Abs(float64(a.Rect.H-b.Rect.H)) > 1e-2 ||
			math.Abs(float64(a.Border[0]-b.Border[0])) > 1e-2 {
			t.Fatalf("fill %d jumped on settle:\n  zooming: rect=%+v border=%v\n  settled: rect=%+v border=%v",
				i, a.Rect, a.Border, b.Rect, b.Border)
		}
	}
	if len(zoomGlyphs) != len(settledGlyphs) {
		t.Fatalf("glyph count changed on settle: %d -> %d", len(zoomGlyphs), len(settledGlyphs))
	}
	for i := range zoomGlyphs {
		a, b := zoomGlyphs[i], settledGlyphs[i]
		if math.Abs(float64(a.x-b.x)) > 1e-2 ||
			math.Abs(float64(a.y-b.y)) > 1e-2 ||
			math.Abs(float64(a.w-b.w)) > 1e-2 ||
			math.Abs(float64(a.h-b.h)) > 1e-2 ||
			a.u != b.u || a.v != b.v {
			t.Fatalf("glyph %d jumped on settle:\n  zooming: %+v\n  settled: %+v", i, a, b)
		}
	}
}
