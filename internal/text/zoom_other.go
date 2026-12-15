//go:build !darwin || ios

package text

type zoomGlyphs struct{}

func (*zoomGlyphs) neighbor(k, fk, size float32) float32              { return 0 }
func (*zoomGlyphs) note(f, base *Font, next float32)                  {}
func (*zoomGlyphs) request(s *System, key glyphKey, scale float32)    {}
func (*zoomGlyphs) upload(s *System, key glyphKey) (GlyphImage, bool) { return GlyphImage{}, false }
func (*zoomGlyphs) finish(s *System)                                  {}

func (*System) PrepareZoomLine([]Glyph, float32, float32, float32, float32, Shade) {}
