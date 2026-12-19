//go:build darwin && !ios

package text

import (
	"math"
	"runtime"
	"unsafe"
)

// Core Text's first draw at a new size is expensive. During continuous
// optical zoom, prepare a bounded number of visible glyphs for the next
// bucket each frame. Keep the masks out of the atlas until used, so a
// prediction cannot evict current text or cause a repaint.
const (
	zoomBatch = 48
	zoomBytes = 8 << 20
	zoomLimit = 2048
	// Bound the temporary sheet even with unusual font metrics.
	zoomMaxEm   = 2 * maxOpticalFontSize
	zoomMaxSide = 384
	zoomMaxRow  = 4096
)

type zoomGlyphs struct {
	previous, current float32
	mixed             bool
	targets           map[*Font]scaleKey
	pending           map[glyphKey]float32
	immediate         map[glyphKey]float32
	masks             map[glyphKey]bitmap
	bytes             int
	idle              int
	scratch           []byte
}

func (z *zoomGlyphs) neighbor(k, fk, size float32) float32 {
	if z.current != 0 && z.current != k {
		z.mixed = true
	}
	z.current = k
	if z.mixed || z.previous == 0 || z.previous == k || size <= 0 {
		return 0
	}
	// Only look ahead in the half of a bucket nearest the boundary.
	v := math.Log2(float64(k)) * glyphSteps
	step := math.Ceil(v - 1e-4)
	if k > z.previous {
		if step-v > 0.5 {
			return 0
		}
		step++
	} else {
		if step-v < 0.5 {
			return 0
		}
		step--
	}
	next := float32(math.Exp2(step / glyphSteps))
	if next > 1 {
		next = min(next, max(1, maxOpticalFontSize/size))
	}
	if fk == next {
		return 0
	}
	return next
}

func (z *zoomGlyphs) note(f, base *Font, next float32) {
	if f.color {
		return
	}
	if z.targets == nil {
		z.targets = make(map[*Font]scaleKey)
	}
	z.targets[f] = scaleKey{base, next}
}

func (z *zoomGlyphs) request(s *System, key glyphKey, scale float32) {
	if len(z.targets) == 0 || z.mixed || len(z.pending) >= zoomBatch || z.bytes >= zoomBytes || len(z.masks) >= zoomLimit {
		return
	}
	target, ok := z.targets[key.font]
	if !ok || target.f.Size*target.k*scale > zoomMaxEm {
		return
	}
	f := s.eng.(fontScaler).scaledFont(target.f, target.k)
	if f.color || f == key.font {
		return
	}
	key.font = f
	_, n, _ := s.place(f, scale, false, 0)
	for i := 0; i < n && len(z.pending) < zoomBatch; i++ {
		key.subX = uint8(i)
		if s.glyphs[key] != nil || z.masks[key].pix != nil {
			continue
		}
		if z.pending == nil {
			z.pending = make(map[glyphKey]float32)
		}
		z.pending[key] = scale
	}
}

func (z *zoomGlyphs) upload(s *System, k glyphKey) (GlyphImage, bool) {
	b, ok := z.masks[k]
	if !ok {
		return GlyphImage{}, false
	}
	g := s.putGlyph(k.font, b)
	// A full atlas triggers a second paint. Keep the prepared pixels
	// available for that retry.
	if g.OK {
		delete(z.masks, k)
		z.bytes -= len(b.pix)
	}
	return g, true
}

func (z *zoomGlyphs) finish(s *System) {
	if z.current == 0 || z.current == z.previous || z.mixed {
		z.idle++
		if z.idle >= 4 {
			*z = zoomGlyphs{}
			return
		}
	} else {
		z.idle = 0
	}
	if !z.mixed && len(z.pending) > 0 {
		if z.masks == nil {
			z.masks = make(map[glyphKey]bitmap)
		}
		for key, scale := range z.pending {
			if len(z.masks) >= zoomLimit || z.bytes >= zoomBytes {
				break
			}
			z.drawBatch(s, z.pending, key, scale)
		}
	}
	clear(z.targets)
	clear(z.pending)
	if z.current != 0 {
		z.previous = z.current
	}
	if z.mixed {
		z.previous = 0
	}
	z.current, z.mixed = 0, false
}

// PrepareZoomLine batches cold, visible masks when a zoom skips a bucket
// or starts right at its edge. Glyph still performs the authoritative lookup
// and upload, falling back to its ordinary draw for any missing key.
func (s *System) PrepareZoomLine(glyphs []Glyph, scale, penScale, left, right float32, shade Shade) {
	if len(glyphs) < 4 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	z := &s.zoom
	for _, g := range glyphs {
		if g.Object || g.Font == nil || g.Font.color || g.X > right || g.X+g.Advance+g.Size < left || g.Font.Size*scale > zoomMaxEm {
			continue
		}
		q, _, _ := s.place(g.Font, scale, false, g.X*penScale)
		key := glyphKey{font: g.Font, id: g.ID, scale: uint32(scale*256 + .5), subX: uint8(q), shade: g.Font.shadeFor(shade)}
		if s.glyphs[key] != nil || z.masks[key].pix != nil {
			continue
		}
		if z.immediate == nil {
			z.immediate = make(map[glyphKey]float32)
		}
		z.immediate[key] = scale
		if len(z.immediate) == zoomBatch {
			break
		}
	}
	if len(z.immediate) >= 4 && len(z.masks) < zoomLimit && z.bytes < zoomBytes {
		if z.masks == nil {
			z.masks = make(map[glyphKey]bitmap)
		}
		for key := range z.immediate {
			z.drawBatch(s, z.immediate, key, scale)
		}
	}
	clear(z.immediate)
}

// drawBatch packs glyphs of one font, scale and shade side by side.
// Integer offsets preserve the subpixel phase of each individual draw.
// The padded bounds match glyph(), including its flipped Y axis.
func (z *zoomGlyphs) drawBatch(s *System, group map[glyphKey]float32, first glyphKey, scale float32) {
	var keys [zoomBatch]glyphKey
	var ids [zoomBatch]uint16
	var rects [zoomBatch]cgRect
	var pos [zoomBatch]cgPoint
	var boxes [zoomBatch]bitmap
	n := 0
	for k, v := range group {
		if k.font == first.font && k.shade == first.shade && v == scale {
			delete(group, k)
			if s.glyphs[k] != nil || z.masks[k].pix != nil {
				continue
			}
			keys[n], ids[n] = k, uint16(k.id)
			n++
		}
	}
	if n == 0 {
		return
	}
	f := first.font
	ct.fontGetBoundingRects(f.native, ctFontOrientationDefault, &ids[0], &rects[0], n)
	_, phases, _ := s.place(f, scale, false, 0)
	valid := 0
	for i := range n {
		dx := float64(float32(keys[i].subX) / float32(phases))
		b := glyphBox(rects[i], float64(scale), dx, f, first.shade)
		if b.w == 0 || b.w > zoomMaxSide || b.h > zoomMaxSide {
			continue
		}
		keys[valid], ids[valid], boxes[valid] = keys[i], ids[i], b
		valid++
	}
	if valid == 0 {
		return
	}
	for start := 0; start < valid; {
		if len(z.masks) >= zoomLimit || z.bytes >= zoomBytes {
			break
		}
		w, h, end := 0, 0, start
		for end < valid && (end == start || w+boxes[end].w <= zoomMaxRow) {
			b := boxes[end]
			dx := float64(float32(keys[end].subX) / float32(phases))
			pos[end] = cgPoint{(float64(w-b.left) + dx) / float64(scale), float64(b.h+b.top) / float64(scale)}
			w += b.w
			h = max(h, b.h)
			end++
		}
		if w == 0 {
			break
		}
		if cap(z.scratch) < w*h {
			z.scratch = make([]byte, w*h)
		} else {
			z.scratch = z.scratch[:w*h]
			clear(z.scratch)
		}
		pix := z.scratch
		ctx := ct.bitmapContextCreate(unsafe.Pointer(&pix[0]), w, h, 8, w, 0, cgImageAlphaOnly)
		if ctx == 0 {
			return
		}
		configureGlyphContext(ctx, f, first.shade, float64(scale))
		ct.fontDrawGlyphs(f.native, &ids[start], &pos[start], end-start, ctx)
		ct.contextRelease(ctx)
		runtime.KeepAlive(f)
		x := 0
		for i := start; i < end; i++ {
			b := boxes[i]
			if len(z.masks) >= zoomLimit || z.bytes+b.w*b.h > zoomBytes {
				return
			}
			b.pix = make([]byte, b.w*b.h)
			for y := range b.h {
				row := (h-b.h+y)*w + x
				copy(b.pix[y*b.w:], pix[row:row+b.w])
			}
			z.masks[keys[i]] = b
			z.bytes += len(b.pix)
			x += b.w
		}
		start = end
	}
}
