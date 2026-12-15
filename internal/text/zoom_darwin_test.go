//go:build darwin && !ios

package text

import (
	"bytes"
	"testing"
)

func TestZoomGlyphMasksMatchSingleDraw(t *testing.T) {
	s := New()
	defer s.CloseEngine()
	for _, size := range []float32{9.75, 14, 19.799, 29.5, 48} {
		for _, scale := range []float32{1, 2} {
			for _, shade := range []Shade{0, 3, Flat, Thick} {
				l := s.Layout(Params{Text: "田山中文你好。AgjyÉç!_/", Style: Style{Size: size}})
				z := &s.zoom
				z.pending = map[glyphKey]float32{}
				z.masks = map[glyphKey]bitmap{}
				z.bytes = 0
				for _, g := range l.Lines[0].Glyphs {
					if g.Font == nil || g.Font.color {
						continue
					}
					_, n, _ := s.place(g.Font, scale, false, 0)
					for i := range n {
						key := glyphKey{font: g.Font, id: g.ID, scale: uint32(scale * 256), shade: g.Font.shadeFor(shade), subX: uint8(i)}
						if len(z.pending) < zoomBatch {
							z.pending[key] = scale
						}
					}
				}
				count := len(z.pending)
				z.finish(s)
				if len(z.masks) != count || count == 0 {
					t.Fatalf("prepared %d/%d", len(z.masks), count)
				}
				for key, b := range z.masks {
					_, n, _ := s.place(key.font, scale, false, 0)
					want := s.eng.glyph(key.font, key.id, scale, float32(key.subX)/float32(n), key.shade, false)
					if b.left != want.left || b.top != want.top || b.w != want.w || b.h != want.h || !bytes.Equal(b.pix, want.pix) {
						t.Fatalf("size=%g scale=%g shade=%d id=%d phase=%d/%d: batch changed glyph", size, scale, shade, key.id, key.subX, n)
					}
				}
				*z = zoomGlyphs{}
			}
		}
	}
}

func TestZoomPrefetchUsesVisibleGlyphs(t *testing.T) {
	s := New()
	defer s.CloseEngine()
	// Leave room for the visible masks across both buckets.
	s.MaskAtlas.Grow()
	s.MaskAtlas.Grow()
	var letters []rune
	for i := range 100 {
		letters = append(letters, 0x4e00+rune(i))
	}
	frame := func(k float32, visible int) {
		s.BeginFrame()
		l := s.Layout(Params{Text: string(letters), Style: Style{Size: 16 * k, OpticalScale: k}})
		for _, g := range l.Lines[0].Glyphs[:visible] {
			s.Glyph(g.Font, g.ID, 2, 0, 0, false, false)
		}
		s.EndFrame()
	}
	frame(.88, 5)
	if len(s.zoom.masks) != 0 {
		t.Fatal("static layout prepared masks")
	}
	frame(.9, 5)
	if len(s.zoom.masks) != 5 {
		t.Fatalf("prepared %d masks for 5 visible glyphs", len(s.zoom.masks))
	}
	frame(.93, 100)
	if len(s.zoom.masks) != 5+zoomBatch {
		t.Fatalf("frame exceeded budget or repeated work: %d", len(s.zoom.masks))
	}
	frame(1.01, 5)
	if len(s.zoom.masks) != zoomBatch {
		t.Fatalf("prepared masks not consumed: %d", len(s.zoom.masks))
	}
	s.ReleaseShaping()
	if s.zoom.masks != nil || s.zoom.scratch != nil {
		t.Fatal("idle text system retained zoom data")
	}
	s.Reuse() // Start with a cold atlas for the reverse direction.
	frame(1.18, 4)
	frame(1.16, 4)
	if len(s.zoom.masks) == 0 {
		t.Fatal("no masks for decreasing zoom")
	}
	s.Forget()
	if s.zoom.masks != nil || s.zoom.scratch != nil {
		t.Fatal("forgotten fonts retained")
	}
}

func TestZoomLineBatchesVisibleMasksAndRetries(t *testing.T) {
	s := New()
	defer s.CloseEngine()
	line := s.Layout(Params{Text: "甲乙丙丁 戊己庚辛🌻", Style: Style{Size: 21, OpticalScale: 1.05}}).Lines[0]
	s.PrepareZoomLine(line.Glyphs, 2, 2, 0, line.Glyphs[4].X, 0)
	if len(s.zoom.masks) != 4 {
		t.Fatalf("got %d masks, want only 4 visible letters", len(s.zoom.masks))
	}
	first := line.Glyphs[0]
	if _, _, ok := s.MaskAtlas.Alloc(s.MaskAtlas.W-1, s.MaskAtlas.H-1); !ok {
		t.Fatal("failed to fill atlas")
	}
	draw := func() GlyphImage { return s.Glyph(first.Font, first.ID, 2, 0, 0, false, false) }
	if draw().OK || !s.Full() || len(s.zoom.masks) != 4 {
		t.Fatal("full atlas lost a mask")
	}
	s.MakeRoom()
	if !draw().OK || len(s.zoom.masks) != 3 {
		t.Fatal("retry failed to consume mask")
	}
	s.EndFrame() // finish the zoom frame
	for range 4 {
		s.EndFrame()
	}
	if s.zoom.bytes != 0 || s.zoom.masks != nil {
		t.Fatal("unused masks leaked across frames")
	}
}
