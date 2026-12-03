//go:build windows

package main

import (
	"reflect"
	"sync/atomic"
	"unsafe"

	displaycore "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segyanalysis"
)

// Scientific graph controls remain native Win32 children. The render cache
// covers only the graph below them, and only its dirty rectangle is presented.
// Both cached pixels and hit geometry come from the same completed scene.
type traceGraphKey struct {
	owner                   uintptr
	width, height, top, dpi int
	result                  *traceAnalysisResult
	visible                 [3]bool
	zoom                    traceScientificViewport
	scale                   segyanalysis.AmplitudeScaleMode
	manual                  segyanalysis.DisplayRange
	hasManual               bool
	options                 traceScientificPlotOptions
	knownAxes               [2][2]displaycore.Axis
}

func traceGraphKeyNow(h uintptr, width, height, top int) traceGraphKey {
	d := traceScientificStyle
	k := traceGraphKey{owner: h, width: width, height: height, top: top, dpi: displayDPI(h), result: traceAnalysisCurrent,
		visible: d.visible, zoom: d.zoom, scale: d.mode, manual: d.manual, hasManual: d.hasManual, options: d.options}
	if o := displayOwners[h]; o != nil {
		for i, key := range [...]string{traceScientificWaveKey, traceScientificSpecKey} {
			if e := o.surfaces[key]; e != nil && e.saved != nil && e.s.Identity == traceScientificAxisIdentity(i, d.options.LinearSpectrum) {
				copy(k.knownAxes[i][:], e.saved.Axes)
			}
		}
	}
	return k
}

func (a traceGraphKey) same(b traceGraphKey) bool {
	return a.owner == b.owner && a.width == b.width && a.height == b.height && a.top == b.top && a.dpi == b.dpi && a.result == b.result &&
		a.visible == b.visible && a.zoom == b.zoom && a.scale == b.scale && a.manual == b.manual && a.hasManual == b.hasManual &&
		a.knownAxes == b.knownAxes && reflect.DeepEqual(a.options, b.options)
}

type traceGraphBitmap struct {
	dc, bmp, original uintptr
	width, height     int
}

func (b *traceGraphBitmap) release() {
	if b.dc != 0 {
		if b.original != 0 {
			pSelectObject.Call(b.dc, b.original)
		}
		pDeleteDC.Call(b.dc)
	}
	if b.bmp != 0 {
		pDeleteObject.Call(b.bmp)
	}
	*b = traceGraphBitmap{}
}

func (b *traceGraphBitmap) resize(screen uintptr, width, height int) bool {
	if width <= 0 || height <= 0 || int64(width)*int64(height) > 8<<20 {
		b.release()
		return false
	}
	if b.dc != 0 && b.width == width && b.height == height {
		return true
	}
	b.release()
	b.dc, _, _ = pCreateCompatibleDC.Call(screen)
	b.bmp, _, _ = pCreateCompatibleBitmap.Call(screen, uintptr(width), uintptr(height))
	if b.dc == 0 || b.bmp == 0 {
		b.release()
		return false
	}
	b.original, _, _ = pSelectObject.Call(b.dc, b.bmp)
	if b.original == 0 || b.original == ^uintptr(0) {
		b.original = 0
		b.release()
		return false
	}
	b.width, b.height = width, height
	return true
}

var traceGraphCache struct {
	key    traceGraphKey
	stable traceGraphBitmap
	draft  traceGraphBitmap
}

// These counters make it possible to distinguish native frame work from
// analysis requests and SEG-Y reads in the Win32 idle-drag regression.
var traceGraphCounters struct{ paint, builds, viewChanges uint64 }
var traceGraphFileReads atomic.Uint64
var traceGraphDamageObserver func(uintptr, RECT) // native hidden-window regression's offscreen paint sink

func traceScientificDropGraph() {
	traceGraphCache.stable.release()
	traceGraphCache.draft.release()
	traceGraphCache.key = traceGraphKey{}
	traceScientificActiveScene = traceScientificScene{}
}

func traceScientificIntersect(a, b RECT) (RECT, bool) {
	c := RECT{max(a.Left, b.Left), max(a.Top, b.Top), min(a.Right, b.Right), min(a.Bottom, b.Bottom)}
	return c, c.Right > c.Left && c.Bottom > c.Top
}

func traceScientificInvalidateGraph(h uintptr) {
	if h == 0 {
		return
	}
	r := clientRect(h)
	r.Top = max(r.Top, int32(traceScientificContentTop))
	if r.Right > r.Left && r.Bottom > r.Top {
		traceScientificRequestPaint(h, r)
	}
}

func traceScientificRequestPaint(h uintptr, r RECT) {
	if traceGraphDamageObserver != nil {
		traceGraphDamageObserver(h, r)
	}
	pInvalidateRect.Call(h, uintptr(unsafe.Pointer(&r)), 0)
}

func traceScientificPresentGraph(h, screen uintptr, graph, dirty RECT) {
	area, ok := traceScientificIntersect(graph, dirty)
	if !ok || screen == 0 {
		return
	}
	traceGraphCounters.paint++
	width, height := rectWH(graph)
	top := int(graph.Top)
	cache := &traceGraphCache
	key := traceGraphKeyNow(h, width, height, top)
	hadBacking := cache.stable.dc != 0 && cache.stable.width == width && cache.stable.height == height
	backed := cache.stable.resize(screen, width, height)
	needsScene := !cache.key.same(key) || !hadBacking
	if needsScene {
		traceGraphCounters.builds++
		traceScientificActiveScene = traceScientificPlotScene(width, height, traceAnalysisCurrent, traceScientificOptions(traceAnalysisCurrent))
		displayBeginPaint(h)
		traceScientificActiveScene.registerAxes(h, int(graph.Left), top)
		// A newly registered surface may load an applied style. Compute
		// once with that style before caching, so any invalidation posted by
		// registration is a cache hit (not a re-registration/render loop).
		if adjusted := traceGraphKeyNow(h, width, height, top); !key.same(adjusted) {
			key = adjusted
			traceScientificActiveScene = traceScientificPlotScene(width, height, traceAnalysisCurrent, traceScientificOptions(traceAnalysisCurrent))
			displayBeginPaint(h)
			traceScientificActiveScene.registerAxes(h, int(graph.Left), top)
		}
		cache.key = key
		if backed {
			traceScientificActiveScene.paint(cache.stable.dc, 0, 0)
		}
	}
	box, overlay := traceScientificBoxPixels(h)
	_, overlaysDirty := traceScientificIntersect(area, RECT{box.Left - 2, box.Top - 2, box.Right + 2, box.Bottom + 2})
	drawOverlay := overlay && overlaysDirty
	const overlayInk = 36 | (107 << 8) | (177 << 16)
	if !backed {
		traceScientificActiveScene.paint(screen, int(graph.Left), top)
		if drawOverlay {
			traceScientificTint(screen, box, overlayInk)
		}
		return
	}
	lx, ly := area.Left-graph.Left, area.Top-graph.Top
	w, ht := area.Right-area.Left, area.Bottom-area.Top
	from := cache.stable.dc
	if drawOverlay && cache.draft.resize(screen, width, height) {
		// Draw the changing tint off-screen as well. Copy only the dirty
		// pixels; paint's native clip region decides what reaches the user.
		dc := cache.draft.dc
		pBitBlt.Call(dc, uintptr(lx), uintptr(ly), uintptr(w), uintptr(ht), from, uintptr(lx), uintptr(ly), SRCCOPY)
		state, _, _ := pSaveDC.Call(dc)
		if state != 0 {
			pIntersectClipRect.Call(dc, uintptr(lx), uintptr(ly), uintptr(lx+w), uintptr(ly+ht))
		}
		traceScientificTint(dc, RECT{box.Left - graph.Left, box.Top - graph.Top, box.Right - graph.Left, box.Bottom - graph.Top}, overlayInk)
		if state != 0 {
			pRestoreDC.Call(dc, state)
		}
		from, drawOverlay = dc, false
	}
	pBitBlt.Call(screen, uintptr(area.Left), uintptr(area.Top), uintptr(w), uintptr(ht), from, uintptr(lx), uintptr(ly), SRCCOPY)
	if drawOverlay {
		traceScientificTint(screen, box, overlayInk)
	}
}
