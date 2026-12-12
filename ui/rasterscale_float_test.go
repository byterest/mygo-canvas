package ui

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/internal/gpu"
	"github.com/egoist/mygo/internal/scene"
)

// TestUniformScaleZoomProducesZeroGPUClipMasks verifies that zooming a canvas
// container of rounded clipped cards (including inner rounded code/table boxes
// inset by card padding) folds all clips, fills, and shadows into untransformed
// screen geometry so Metal's gpu.Builder rasterizes ZERO CPU clip masks.
func TestUniformScaleZoomProducesZeroGPUClipMasks(t *testing.T) {
	scale := float32(1.0)
	tx, ty := float32(0), float32(0)
	tt := newScaleTester(func(c *context) {
		world := coreBox(c).Key("world").Absolute().Top(0).Left(0).Size(1200, 800)
		if scale != 1 || tx != 0 || ty != 0 {
			world.TransformOrigin(0, 0).Scale(scale, scale).Translate(tx, ty)
		}
		world.Children(func() {
			for i := range 4 {
				card := coreBox(c).Key(fmt.Sprintf("card:%d", i)).
					Absolute().Left(float32(40 + (i%2)*440)).Top(float32(40 + (i/2)*320)).
					Size(380, 280).Radius(12).Clip().
					Background(RGB(255, 255, 255)).Border(1, RGBA(0, 0, 0, 0.12)).
					Shadow(0, 2, 12, 0, RGBA(0, 0, 0, 0.04)).Padding(16)
				card.Children(func() {
					coreColumn(c).FillWidth().Gap(8).Children(func() {
						coreText(c, "Transformer Attention 卡片标题").FontSize(18).FontWeight(700)
						coreText(c, "缩放期间锁定排版并折叠等比缩放圆角裁剪，0 次 CPU 遮罩重绘。").FontSize(14).LineHeight(1.65)
						code := coreBox(c).FillWidth().Radius(8).Clip().Background(RGBA(0, 0, 0, 0.04)).Padding(12)
						code.Children(func() {
							coreText(c, "func Attention(q, k, v Tensor) Tensor").Font("monospace").FontSize(13)
						})
					})
				})
			}
		})
	}, 1200, 800, 2)

	var b gpu.Builder
	b.Classes, b.ClipSkip = true, true
	b.SplitCorners() // Metal configuration
	defer b.Release()

	for step := 1; step <= 30; step++ {
		scale = 1.0 + float32(step)*0.02
		tx = -float32(step) * 4.5
		ty = -float32(step) * 3.0
		tt.rt.requestFrame()
		tt.frame(8 * time.Millisecond)

		masks := 0
		b.Build(&tt.rt.scene, func(*scene.Image) uintptr {
			masks++
			return uintptr(masks)
		})
		if masks != 0 {
			t.Fatalf("step %d (scale=%.2f): rasterized %d CPU clip masks, want 0", step, scale, masks)
		}
	}
}

// TestScaledGlyphsKeepSubpixelPositionsAndSmoothTrajectory verifies that text
// painted through a continuous scale transform preserves fractional glyph
// coordinates in both scene and GPU instances and moves monotonically without
// 1px sawtooth jumps across frames or bucket transitions.
func TestScaledGlyphsKeepSubpixelPositionsAndSmoothTrajectory(t *testing.T) {
	scale := float32(1.0)
	tt := newScaleTester(func(c *context) {
		coreBox(c).Key("stage").Absolute().Top(0).Left(0).Size(600, 400).
			TransformOrigin(0, 0).Scale(scale, scale).Children(func() {
			coreText(c, "Transformer Attention 缩放测试").Key("sample").
				Absolute().Left(80).Top(60).FontSize(14).LineHeight(1.65)
		})
	}, 600, 400, 2)

	var b gpu.Builder
	defer b.Release()

	var prevX, prevY float64
	hasFracScene, hasFracGPU := false, false
	for step := 1; step <= 60; step++ {
		scale = 1.0 + float32(step)*0.01
		tt.rt.requestFrame()
		tt.frame(8 * time.Millisecond)

		sc := &tt.rt.scene
		var glyphOp *scene.Op
		for i := range sc.Ops {
			if sc.Ops[i].Kind == scene.OpGlyphs {
				glyphOp = &sc.Ops[i]
				break
			}
		}
		if glyphOp == nil || glyphOp.End <= glyphOp.Start {
			t.Fatalf("step %d: missing glyph op", step)
		}
		for _, g := range sc.Glyphs[glyphOp.Start:glyphOp.End] {
			if math.Abs(float64(g.X)-math.Round(float64(g.X))) > 1e-3 ||
				math.Abs(float64(g.Y)-math.Round(float64(g.Y))) > 1e-3 {
				hasFracScene = true
			}
		}

		// Screen center of a representative glyph mid-line (index 5).
		idx := min(int(glyphOp.Start)+5, int(glyphOp.End)-1)
		g := sc.Glyphs[idx]
		m := glyphOp.Transform.Mul(g.Transform)
		cx, cy := m.Point(g.X+float32(g.UW)*0.5, g.Y+float32(g.VH)*0.5)
		if step > 1 {
			if float64(cx) <= prevX || float64(cy) <= prevY {
				t.Fatalf("step %d (scale=%.2f): glyph center moved backwards (%f,%f) -> (%f,%f)", step, scale, prevX, prevY, cx, cy)
			}
		}
		prevX, prevY = float64(cx), float64(cy)

		b.Build(sc, func(*scene.Image) uintptr { return 1 })
		for _, in := range b.Instances {
			if in.Params[0] != 2 && in.Params[0] != 3 && in.Params[0] != 5 {
				continue
			}
			if math.Abs(float64(in.Rect[0])-math.Round(float64(in.Rect[0]))) > 1e-3 ||
				math.Abs(float64(in.Rect[1])-math.Round(float64(in.Rect[1]))) > 1e-3 {
				hasFracGPU = true
				break
			}
		}
	}
	if !hasFracScene || !hasFracGPU {
		t.Fatalf("expected fractional glyph coords in scene (%v) and GPU (%v)", hasFracScene, hasFracGPU)
	}
}

func BenchmarkUniformScaleZoomGPUPipeline(b *testing.B) {
	scale := float32(1.0)
	tx, ty := float32(0), float32(0)
	tt := newScaleTester(func(c *context) {
		world := coreBox(c).Key("world").Absolute().Top(0).Left(0).Size(1600, 1000)
		world.TransformOrigin(0, 0).Scale(scale, scale).Translate(tx, ty)
		world.Children(func() {
			for i := range 12 {
				card := coreBox(c).Key(fmt.Sprintf("card:%d", i)).
					Absolute().Left(float32(40 + (i%4)*390)).Top(float32(40 + (i/4)*310)).
					Size(360, 280).Radius(12).Clip().
					Background(RGB(255, 255, 255)).Border(1, RGBA(0, 0, 0, 0.12)).
					Shadow(0, 2, 12, 0, RGBA(0, 0, 0, 0.04)).Padding(16)
				card.Children(func() {
					coreColumn(c).FillWidth().Gap(8).Children(func() {
						coreText(c, "Transformer Attention 卡片标题").FontSize(18).FontWeight(700)
						coreText(c, "缩放期间锁定排版并折叠等比缩放圆角裁剪，0 次 CPU 遮罩重绘，亚像素平滑移动。").FontSize(14).LineHeight(1.65)
						code := coreBox(c).FillWidth().Radius(8).Clip().Background(RGBA(0, 0, 0, 0.04)).Padding(12)
						code.Children(func() {
							coreText(c, "func Attention(q, k, v Tensor) Tensor").Font("monospace").FontSize(13)
						})
					})
				})
			}
		})
	}, 1600, 1000, 2)
	tt.rt.transientScale = true

	var gb gpu.Builder
	gb.Classes, gb.ClipSkip = true, true
	gb.SplitCorners()
	defer gb.Release()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		step := i % 120
		if step >= 60 {
			step = 120 - step
		}
		scale = 1.0 + float32(step)*0.008
		tx = -float32(step) * 3.2
		ty = -float32(step) * 2.0
		tt.rt.requestFrame()
		tt.frame(8 * time.Millisecond)
		masks := 0
		gb.Build(&tt.rt.scene, func(*scene.Image) uintptr {
			masks++
			return uintptr(masks)
		})
		if masks != 0 {
			b.Fatalf("unexpected CPU clip mask upload: %d", masks)
		}
	}
}

