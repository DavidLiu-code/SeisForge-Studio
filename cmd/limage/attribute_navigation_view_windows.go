//go:build windows

package main

import (
	"math"
	"unsafe"

	d "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
)

type attributeFitViewport struct{ x, y d.Range }

type attributeFitPan struct {
	owner        uintptr
	panel, x, y  int
	dx, dy       int32
	threshold    int
	plot         attributeViewPlot
	page         attributeFitViewport
	isContinuous bool
}

var attributeFit struct {
	off   bool
	views [3]attributeFitViewport
	pan   *attributeFitPan
}

func attributeFitLink() bool { return !attributeFit.off }

func attributeResetNavigation() {
	attributeFit.views = [3]attributeFitViewport{}
	attributeView.mapX, attributeView.mapY = d.Range{}, d.Range{}
}

func attributeToggleFitLink() {
	attributeCancelFitPan(true)
	attributeFit.off = !attributeFit.off
	attributeFit.views = [3]attributeFitViewport{}
	if attributeFit.off {
		setText(cc.status, "位置联动已关闭；各幅属性图可单独缩放或平移。")
	} else {
		setText(cc.status, "位置联动已开启；按相同道号和物理时间浏览。")
	}
	invalidateCompareBase()
}

func attributeFitActive() bool {
	return attributeViewIsOpen() && attributeFit.off && !profilePhysicalActive()
}

func attributeFitAxes(panel int, x, y d.Axis, native d.Range) (d.Axis, d.Axis, d.Range) {
	if !attributeFitActive() {
		return x, y, native
	}
	v := attributeFit.views[panel]
	if v.x.Valid() {
		x.View = v.x
		if x.BaseUnit == "m" {
			if distance := displayDistanceReference(compareHwnd); distance != nil {
				a, aok := distance.Native(v.x.Min)
				b, bok := distance.Native(v.x.Max)
				if aok && bok {
					native = d.Range{Min: a, Max: b}
				}
			}
		} else {
			native = v.x
		}
	}
	if v.y.Valid() {
		y.View = v.y
	}
	return x, y, native
}

func attributeFitWheel(owner, wp, lp uintptr) bool {
	if !attributeFitActive() {
		return false
	}
	pt := POINT{X: int32(int16(lp)), Y: int32(int16(lp >> 16))}
	pScreenToClient.Call(owner, uintptr(unsafe.Pointer(&pt)))
	panel := attributeViewPanelAt(int(pt.X), int(pt.Y))
	if panel < 0 || attributeView.plots[panel].mapPlot {
		return false
	}
	p := attributeView.plots[panel]
	x, y, ok := p.xy(int(pt.X), int(pt.Y))
	if !ok {
		return false
	}
	delta := int16(wp >> 16)
	if delta == 0 {
		return true
	}
	factor := math.Pow(.8, float64(delta)/120)
	v := attributeFitViewport{p.x.View, p.y.View}
	mask := wp & 0x000c
	if mask != 8 && (mask != 0 || profileZoomMode != profileZoomVertical) {
		v.x = profileZoomRange(p.x.Data, p.x.View, p.x.View.At(x), factor, 1)
	}
	if !p.curve && mask != 4 && (mask != 0 || profileZoomMode != profileZoomHorizontal) {
		v.y = profileZoomRange(p.y.Data, p.y.View, p.y.View.At(y), factor, max(.001, float64(compareDtAUS)/1000))
	}
	if v != (attributeFitViewport{p.x.View, p.y.View}) {
		attributeFit.views[panel] = v
		invalidateCompareBase()
	}
	return true
}

func attributeFitBoxZoom(panel, x0, y0, x1, y1 int) bool {
	if !attributeFitActive() || panel < 0 || panel > 2 || attributeView.plots[panel].mapPlot {
		return false
	}
	p := attributeView.plots[panel]
	ax, ay, a := p.xy(x0, y0)
	bx, by, b := p.xy(x1, y1)
	if !a || !b || max(absInt(x1-x0), absInt(y1-y0)) < 4 {
		return true
	}
	v := attributeFitViewport{p.x.View, p.y.View}
	if profileZoomMode != profileZoomVertical && absInt(x0-x1) >= 4 {
		v.x = d.Range{Min: p.x.View.At(min(ax, bx)), Max: p.x.View.At(max(ax, bx))}
	}
	if !p.curve && profileZoomMode != profileZoomHorizontal && absInt(y0-y1) >= 4 {
		v.y = d.Range{Min: p.y.View.At(min(ay, by)), Max: p.y.View.At(max(ay, by))}
	}
	attributeFit.views[panel] = v
	invalidateCompareBase()
	return true
}

func attributeBeginFitPan(owner uintptr, panel, x, y int) bool {
	if !attributeFitActive() || panel < 0 || panel > 2 || attributeView.plots[panel].mapPlot {
		return false
	}
	p := attributeView.plots[panel]
	attributeFit.pan = &attributeFitPan{owner: owner, panel: panel, x: x, y: y, plot: p,
		threshold: max(2, displayPixelDIP(4, displayDPI(owner))), page: attributeFitViewport{p.x.View, p.y.View}}
	pSetCapture.Call(owner)
	return true
}

func attributeMoveFitPan(x, y int) bool {
	g := attributeFit.pan
	if g == nil {
		return false
	}
	if !attributeFitActive() || attributeView.plots[g.panel].box != g.plot.box {
		return attributeCancelFitPan(true)
	}
	dx, dy := x-g.x, y-g.y
	if !g.isContinuous && max(absInt(dx), absInt(dy)) < g.threshold {
		return true
	}
	g.isContinuous = true
	q := g.plot
	w, h := rectWH(q.box)
	calc := func(a d.Axis, dxy, size int, reverse bool) (d.Range, int32) {
		span := a.View.Max - a.View.Min
		if span <= 0 || !a.Data.Valid() {
			return a.View, 0
		}
		frac := float64(dxy) / float64(max(1, size-1))
		dir := 1.0
		if reverse {
			dir = -1
		}
		v := profilePlaceSpan(a.Data, a.View.Min-frac*span*dir, span)
		shift := (a.View.Min - v.Min) * float64(max(1, size-1)) / span * dir
		return v, int32(math.Round(shift))
	}
	g.page.x, g.dx = calc(q.x, dx, w, q.x.Reverse)
	if !q.curve {
		g.page.y, g.dy = calc(q.y, dy, h, q.y.Reverse == q.y.Down)
	}
	invalidateCompareOverlayAll()
	return true
}

func attributeCancelFitPan(release bool) bool {
	g := attributeFit.pan
	if g == nil {
		return false
	}
	attributeFit.pan = nil
	if release {
		if active, _, _ := displayGetCapture.Call(); active == g.owner {
			pReleaseCapture.Call()
		}
	}
	if g.isContinuous {
		invalidateCompareOverlayAll()
	}
	return true
}

func attributeEndFitPan(x, y int) bool {
	if attributeFit.pan == nil {
		return false
	}
	attributeMoveFitPan(x, y)
	g := attributeFit.pan
	attributeCancelFitPan(true)
	if g == nil {
		return true
	}
	if g.isContinuous {
		attributeFit.views[g.panel] = g.page
		invalidateCompareBase()
	} else {
		attributeViewPick(x, y, false)
	}
	return true
}

func attributePaintFitPan(dc uintptr) bool {
	g := attributeFit.pan
	if g == nil || !g.isContinuous || compareBaseDC == 0 {
		return false
	}
	white, _, _ := pGetStockObject.Call(WHITE_BRUSH)
	profileBlitPanLayer(dc, compareBaseDC, white, g.plot.box, g.dx, g.dy)
	return true
}
