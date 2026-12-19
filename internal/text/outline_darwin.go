//go:build darwin

package text

import (
	"runtime"
	"slices"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

var (
	glyphPathMu    sync.Mutex
	glyphPathOnce  sync.Once
	glyphPathFn    uintptr
	glyphPathCmds  []glyphPathCmd
	glyphPathFirst bool
	glyphPathMinX  float32
	glyphPathMinY  float32
	glyphPathMaxX  float32
	glyphPathMaxY  float32
)

func noteGlyphPathPoint(x, y float32) {
	if glyphPathFirst {
		glyphPathMinX, glyphPathMaxX = x, x
		glyphPathMinY, glyphPathMaxY = y, y
		glyphPathFirst = false
		return
	}
	glyphPathMinX = min(glyphPathMinX, x)
	glyphPathMaxX = max(glyphPathMaxX, x)
	glyphPathMinY = min(glyphPathMinY, y)
	glyphPathMaxY = max(glyphPathMaxY, y)
}

func (e *coreText) glyphPath(f *Font, id uint32) (*glyphPath, bool) {
	if f == nil || f.color || f.native == 0 {
		return nil, false
	}
	key := glyphPathKey{font: f, id: id}
	if gp, ok := e.paths[key]; ok {
		return gp, gp != nil
	}
	if len(e.paths) >= 4096 {
		clear(e.paths)
	}
	gp := extractCTGlyphPath(f.native, uint16(id))
	runtime.KeepAlive(f)
	e.paths[key] = gp
	return gp, gp != nil
}

func extractCTGlyphPath(font uintptr, glyph uint16) *glyphPath {
	path := ct.fontCreatePath(font, glyph, 0)
	if path == 0 {
		var r cgRect
		ct.fontGetBoundingRects(font, ctFontOrientationDefault, &glyph, &r, 1)
		if r.w <= 0 || r.h <= 0 {
			return &glyphPath{empty: true}
		}
		return nil
	}
	glyphPathMu.Lock()
	defer glyphPathMu.Unlock()
	glyphPathOnce.Do(func() {
		glyphPathFn = purego.NewCallback(func(_ uintptr, el *cgPathElement) uintptr {
			pt := func(i int) (float32, float32) {
				p := unsafe.Slice(el.points, i+1)[i]
				x, y := float32(p.x), float32(-p.y)
				noteGlyphPathPoint(x, y)
				return x, y
			}
			switch el.kind {
			case 0: // kCGPathElementMoveToPoint
				x, y := pt(0)
				glyphPathCmds = append(glyphPathCmds, glyphPathCmd{op: pathMove, pts: [6]float32{x, y}})
			case 1: // kCGPathElementAddLineToPoint
				x, y := pt(0)
				glyphPathCmds = append(glyphPathCmds, glyphPathCmd{op: pathLine, pts: [6]float32{x, y}})
			case 2: // kCGPathElementAddQuadCurveToPoint
				cx, cy := pt(0)
				x, y := pt(1)
				glyphPathCmds = append(glyphPathCmds, glyphPathCmd{op: pathQuad, pts: [6]float32{cx, cy, x, y}})
			case 3: // kCGPathElementAddCurveToPoint
				c1x, c1y := pt(0)
				c2x, c2y := pt(1)
				x, y := pt(2)
				glyphPathCmds = append(glyphPathCmds, glyphPathCmd{op: pathCubic, pts: [6]float32{c1x, c1y, c2x, c2y, x, y}})
			case 4: // kCGPathElementCloseSubpath
				glyphPathCmds = append(glyphPathCmds, glyphPathCmd{op: pathClose})
			}
			return 0
		})
	})
	glyphPathCmds = glyphPathCmds[:0]
	glyphPathFirst = true
	ct.pathApply(path, 0, glyphPathFn)
	ct.pathRelease(path)
	if len(glyphPathCmds) == 0 || glyphPathFirst {
		return &glyphPath{empty: true}
	}
	return &glyphPath{
		cmds: slices.Clone(glyphPathCmds),
		minX: glyphPathMinX,
		minY: glyphPathMinY,
		maxX: glyphPathMaxX,
		maxY: glyphPathMaxY,
	}
}
