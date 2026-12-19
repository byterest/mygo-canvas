package text

import (
	"encoding/binary"
	"hash/maphash"
	"math"
	"unsafe"

	"github.com/egoist/mygo/internal/scene"
)

// GlyphTile is one device-pixel coverage mask tile of an oversized vector glyph
// in System.MaskAtlas.
type GlyphTile struct {
	X, Y float32
	U, V uint16
	W, H uint16
	Thin bool
}

type pathOp uint8

const (
	pathMove pathOp = iota
	pathLine
	pathQuad
	pathCubic
	pathClose
)

type glyphPathCmd struct {
	op  pathOp
	pts [6]float32 // font points relative to (pen, baseline), y down
}

type glyphPath struct {
	cmds                   []glyphPathCmd
	minX, minY, maxX, maxY float32
	empty                  bool
}

type glyphPathKey struct {
	font *Font
	id   uint32
}

// outlineEngine is implemented by text engines that can extract vector Bézier
// outlines for scalable glyphs.
type outlineEngine interface {
	glyphPath(f *Font, id uint32) (*glyphPath, bool)
}

// largeGlyphTile packs up to eight tiles across a row of a 4096-wide MaskAtlas
// (511 + 1 padding pixel = 512), while single glyphs up to 511×511 use one
// tight bounding-box mask with no tiling overhead.
const largeGlyphTile = 511

var largeGlyphSeed = maphash.MakeSeed()

func largeGlyphTileKey(gen uint64, f *Font, id, scaleKey uint32, qx uint8, col, row int) uint64 {
	var buf [33]byte
	binary.LittleEndian.PutUint64(buf[0:8], gen)
	binary.LittleEndian.PutUint64(buf[8:16], uint64(uintptr(unsafe.Pointer(f))))
	binary.LittleEndian.PutUint32(buf[16:20], id)
	binary.LittleEndian.PutUint32(buf[20:24], scaleKey)
	binary.LittleEndian.PutUint32(buf[24:28], uint32(col))
	binary.LittleEndian.PutUint32(buf[28:32], uint32(row))
	buf[32] = qx
	return maphash.Bytes(largeGlyphSeed, buf[:])
}

// AppendLargeGlyph rasterizes or looks up cached viewport-clipped vector mask
// tiles for (f, id) at targetFontScale device pixels per point of f, with the
// pen at screenPenX and baseline at screenBaselineY (both in device pixels),
// culling tiles outside clipPx. It returns (dst, false) for color or bitmap
// fonts without vector outlines so callers fall back to System.Glyph.
func (s *System) AppendLargeGlyph(dst []GlyphTile, f *Font, id uint32, targetFontScale, screenPenX, screenBaselineY float32, clipPx scene.Rect) ([]GlyphTile, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f == nil || f.color || !(targetFontScale > 0) {
		return dst, false
	}
	oe, ok := s.engine().(outlineEngine)
	if !ok {
		return dst, false
	}
	gp, ok := oe.glyphPath(f, id)
	if !ok {
		return dst, false
	}
	if gp.empty || clipPx.W <= 0 || clipPx.H <= 0 {
		return dst, true
	}
	scaleKey := uint32(targetFontScale*256 + 0.5)
	if scaleKey == 0 {
		return dst, true
	}
	sc := float32(scaleKey) / 256

	ix := int(math.Floor(float64(screenPenX)))
	qx := int(math.Floor((float64(screenPenX)-float64(ix))*4 + 0.5))
	if qx >= 4 {
		ix++
		qx = 0
	}
	dx := float32(qx) * 0.25
	by := int(math.Floor(float64(screenBaselineY) + 0.5))

	left := int(math.Floor(float64(gp.minX*sc+dx))) - 1
	top := int(math.Floor(float64(gp.minY*sc))) - 1
	right := int(math.Ceil(float64(gp.maxX*sc+dx))) + 1
	bottom := int(math.Ceil(float64(gp.maxY*sc))) + 1
	gw, gh := right-left, bottom-top
	if gw <= 0 || gh <= 0 {
		return dst, true
	}

	cols := (gw + largeGlyphTile - 1) / largeGlyphTile
	rows := (gh + largeGlyphTile - 1) / largeGlyphTile
	c0 := max(0, int(math.Floor((float64(clipPx.X)-float64(ix+left))/largeGlyphTile)))
	c1 := min(cols, int(math.Ceil((float64(clipPx.X+clipPx.W)-float64(ix+left))/largeGlyphTile)))
	r0 := max(0, int(math.Floor((float64(clipPx.Y)-float64(by+top))/largeGlyphTile)))
	r1 := min(rows, int(math.Ceil((float64(clipPx.Y+clipPx.H)-float64(by+top))/largeGlyphTile)))
	if c0 >= c1 || r0 >= r1 {
		return dst, true
	}

	for r := r0; r < r1; r++ {
		ty := top + r*largeGlyphTile
		th := min(largeGlyphTile, bottom-ty)
		for c := c0; c < c1; c++ {
			tx := left + c*largeGlyphTile
			tw := min(largeGlyphTile, right-tx)
			key := largeGlyphTileKey(s.gen, f, id, scaleKey, uint8(qx), c, r)
			gi := s.largeTileMaskLocked(key, gp, sc, dx, tx, ty, tw, th)
			if !gi.OK {
				continue
			}
			dst = append(dst, GlyphTile{
				X:    float32(ix + tx),
				Y:    float32(by + ty),
				U:    gi.X,
				V:    gi.Y,
				W:    gi.W,
				H:    gi.H,
				Thin: f.thin,
			})
		}
	}
	return dst, true
}

func (s *System) largeTileMaskLocked(key uint64, gp *glyphPath, sc, dx float32, tx, ty, tw, th int) GlyphImage {
	if e, ok := s.masks[key]; ok {
		e.used = s.frame
		return e.GlyphImage
	}
	if g, ok := s.transient[key]; ok {
		if g.OK {
			s.transientUses++
		}
		return g
	}
	if _, out := s.outMasks[key]; out {
		return GlyphImage{}
	}
	last, seen := s.recent[key]
	lasting := seen && last != s.frame
	seenAt := s.frame
	if lasting {
		seenAt--
	}

	if s.MaskAtlas.Version() == 0 {
		for (tw+1 > s.MaskAtlas.W || th+1 > s.MaskAtlas.H) && s.MaskAtlas.Grow() {
		}
	}
	if tw+1 > s.MaskAtlas.W || th+1 > s.MaskAtlas.H {
		s.recent[key] = seenAt
		s.leftOut(false, tw, th)
		if s.outMasks == nil {
			s.outMasks = map[uint64]struct{}{}
		}
		s.outMasks[key] = struct{}{}
		return GlyphImage{}
	}

	n := tw * th
	if cap(s.vecPix) < n {
		s.vecPix = make([]byte, n)
	}
	pix := s.vecPix[:n]
	z := &s.vecRaster
	z.Reset(tw, th)
	ox, oy := dx-float32(tx), -float32(ty)
	for _, cmd := range gp.cmds {
		switch cmd.op {
		case pathMove:
			z.MoveTo(cmd.pts[0]*sc+ox, cmd.pts[1]*sc+oy)
		case pathLine:
			z.LineTo(cmd.pts[0]*sc+ox, cmd.pts[1]*sc+oy)
		case pathQuad:
			z.QuadTo(cmd.pts[0]*sc+ox, cmd.pts[1]*sc+oy, cmd.pts[2]*sc+ox, cmd.pts[3]*sc+oy)
		case pathCubic:
			z.CubeTo(cmd.pts[0]*sc+ox, cmd.pts[1]*sc+oy, cmd.pts[2]*sc+ox, cmd.pts[3]*sc+oy, cmd.pts[4]*sc+ox, cmd.pts[5]*sc+oy)
		case pathClose:
			z.ClosePath()
		}
	}
	z.Mask(pix, tw)

	nonZero := false
	for _, b := range pix {
		if b != 0 {
			nonZero = true
			break
		}
	}
	if !nonZero {
		if lasting {
			delete(s.recent, key)
			s.masks[key] = &atlasEntry{GlyphImage{}, s.frame}
		} else {
			s.transient[key] = GlyphImage{}
			s.recent[key] = seenAt
		}
		return GlyphImage{}
	}

	var ax, ay int
	var ok bool
	if lasting {
		ax, ay, ok = s.MaskAtlas.Alloc(tw, th)
		if !ok && s.rooms > 0 {
			ax, ay, ok = s.MaskAtlas.AllocTransient(tw, th)
			if ok {
				lasting = false
			}
		}
	} else {
		ax, ay, ok = s.MaskAtlas.AllocTransient(tw, th)
	}
	if !ok {
		s.recent[key] = seenAt
		s.leftOut(false, tw, th)
		if s.outMasks == nil {
			s.outMasks = map[uint64]struct{}{}
		}
		s.outMasks[key] = struct{}{}
		return GlyphImage{}
	}
	s.MaskAtlas.Put(ax, ay, tw, th, pix, tw)
	g := GlyphImage{OK: true, X: uint16(ax), Y: uint16(ay), W: uint16(tw), H: uint16(th)}
	if lasting {
		delete(s.recent, key)
		s.masks[key] = &atlasEntry{g, s.frame}
	} else {
		s.transient[key] = g
		s.recent[key] = seenAt
		s.transientUses++
	}
	return g
}
