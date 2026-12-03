//go:build windows

package main

import (
	"math"
	"unsafe"

	displaycore "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
)

// Unlike the applied axis settings, a graph viewport is intentionally erased
// by Reset Zoom. It never owns source samples, filtering, or FFT options.
type traceScientificViewport struct {
	waveX, waveY, specX, specDB, specLinear displaycore.Range
}

func (v traceScientificViewport) apply(o *traceScientificPlotOptions) {
	if v.waveX.Valid() {
		o.AmpSet, o.AmpMin, o.AmpMax = true, v.waveX.Min, v.waveX.Max
	}
	if v.waveY.Valid() {
		o.TimeSet, o.TimeMinUS, o.TimeMaxUS = true, v.waveY.Min*1e6, v.waveY.Max*1e6
	}
	if v.specX.Valid() {
		o.FrequencySet, o.FrequencyMinHz, o.FrequencyMaxHz = true, v.specX.Min, v.specX.Max
	}
	if v.specDB.Valid() {
		o.DBSet, o.DBMin, o.DBMax = true, v.specDB.Min, v.specDB.Max
	}
	if v.specLinear.Valid() {
		o.LinearSet, o.LinearMin, o.LinearMax = true, v.specLinear.Min, v.specLinear.Max
	}
}

type traceScientificBoxDrag struct {
	owner            uintptr
	plot             traceScientificBounds
	start, end       traceScientificPoint
	axes             traceScientificAxes
	spectrum, linear bool
}

type traceScientificPanDrag struct {
	owner    uintptr
	plot     traceScientificBounds
	start    traceScientificPoint
	axis     displaycore.Axis
	spectrum bool
	started  bool
	original traceScientificViewport
}

var (
	traceScientificBox traceScientificBoxDrag
	traceScientificPan traceScientificPanDrag
)

func (d traceScientificBoxDrag) boundedEnd(p traceScientificPoint) traceScientificPoint {
	return traceScientificPoint{max(d.plot.l, min(p.x, d.plot.r)), max(d.plot.t, min(p.y, d.plot.b))}
}

func (d traceScientificBoxDrag) rectangle(threshold float64) (traceScientificBounds, bool) {
	end := d.boundedEnd(d.end)
	r := traceScientificBounds{min(d.start.x, end.x), min(d.start.y, end.y), max(d.start.x, end.x), max(d.start.y, end.y)}
	return r, r.width() >= threshold && r.height() >= threshold
}

func traceScientificUnproject(r traceScientificBounds, axes traceScientificAxes, p traceScientificPoint) (float64, float64) {
	f, g := (p.x-r.l)/r.width(), (p.y-r.t)/r.height()
	if axes.x.Reverse {
		f = 1 - f
	}
	if axes.y.Down == axes.y.Reverse {
		g = 1 - g
	}
	return axes.x.View.Min*(1-f) + axes.x.View.Max*f, axes.y.View.Min*(1-g) + axes.y.View.Max*g
}

func (d traceScientificBoxDrag) ranges(threshold float64) (displaycore.Range, displaycore.Range, bool) {
	r, ok := d.rectangle(threshold)
	if !ok || !d.axes.valid() {
		return displaycore.Range{}, displaycore.Range{}, false
	}
	a, b := traceScientificUnproject(d.plot, d.axes, traceScientificPoint{r.l, r.t})
	x, y := traceScientificUnproject(d.plot, d.axes, traceScientificPoint{r.r, r.b})
	xRange, yRange := displaycore.Range{Min: min(a, x), Max: max(a, x)}, displaycore.Range{Min: min(b, y), Max: max(b, y)}
	return xRange, yRange, xRange.Valid() && yRange.Valid()
}

func traceScientificGestureThreshold(h uintptr) float64 {
	return float64(displayPixelDIP(5, displayDPI(h)))
}

func traceScientificBoxDirty(h uintptr, d traceScientificBoxDrag) RECT {
	if d.owner != h || h == 0 {
		return RECT{}
	}
	if r, ok := d.rectangle(traceScientificGestureThreshold(h)); ok {
		area := traceScientificAxisRECT(r, 0, traceScientificContentTop)
		// Tint border is inclusive; allow a small pad for the edge.
		return RECT{area.Left - 2, area.Top - 2, area.Right + 2, area.Bottom + 2}
	}
	return RECT{}
}

func traceScientificInvalidateBox(h uintptr, before, after traceScientificBoxDrag) {
	a, b := traceScientificBoxDirty(h, before), traceScientificBoxDirty(h, after)
	if a == b {
		return
	}
	if a == (RECT{}) {
		a = b
	} else if b != (RECT{}) {
		a = RECT{min(a.Left, b.Left), min(a.Top, b.Top), max(a.Right, b.Right), max(a.Bottom, b.Bottom)}
	}
	traceScientificRequestPaint(h, a)
}

func traceScientificReleaseCapture(h uintptr) {
	if capture, _, _ := displayGetCapture.Call(); capture == h {
		pReleaseCapture.Call()
	}
}

func traceScientificCancelGesture(h uintptr, release bool) bool {
	if h == 0 || (traceScientificBox.owner != h && traceScientificPan.owner != h) {
		return false
	}
	if traceScientificBox.owner == h {
		before := traceScientificBox
		traceScientificBox = traceScientificBoxDrag{}
		traceScientificInvalidateBox(h, before, traceScientificBox)
	}
	if traceScientificPan.owner == h {
		traceScientificPan = traceScientificPanDrag{}
	}
	if release {
		// WM_CAPTURECHANGED may be sent synchronously. Clear our state
		// first, and never release another control's newly acquired capture.
		traceScientificReleaseCapture(h)
	}
	return true
}

func traceScientificCommitViewport(h uintptr, z traceScientificViewport) {
	if z != traceScientificStyle.zoom {
		traceScientificStyle.zoom = z
		traceGraphCounters.viewChanges++
		traceScientificInvalidateGraph(h)
	}
}

func traceScientificMouseBox(h uintptr, msg uint32, buttons uintptr, p traceScientificPoint) bool {
	if traceScientificBox.owner == h {
		switch msg {
		case WM_MOUSEMOVE:
			if buttons&1 == 0 { // MK_LBUTTON: real mouse-up may be lost outside Windows
				return traceScientificCancelGesture(h, true)
			}
			before := traceScientificBox
			if p = before.boundedEnd(p); p != before.end {
				traceScientificBox.end = p
				traceScientificInvalidateBox(h, before, traceScientificBox)
			}
			return true
		case WM_LBUTTONUP:
			d := traceScientificBox
			d.end = p
			traceScientificCancelGesture(h, true)
			threshold := traceScientificGestureThreshold(h)
			if a, b, ok := d.ranges(threshold); ok {
				z := traceScientificStyle.zoom
				if !d.spectrum {
					z.waveX, z.waveY = a, b
				} else {
					z.specX = a
					if d.linear {
						z.specLinear = b
					} else {
						z.specDB = b
					}
				}
				traceScientificCommitViewport(h, z)
			}
			return true
		case WM_LBUTTONDOWN, WM_RBUTTONDOWN, WM_RBUTTONUP, WM_MOUSEWHEEL:
			return true
		}
	}
	if msg != WM_LBUTTONDOWN || traceScientificPan.owner != 0 {
		return false
	}
	scene := traceScientificActiveScene
	for _, hit := range scene.axisHits {
		r := hit.plot
		// Axes themselves and their exterior labels remain outside the box hit.
		if p.x <= r.l || p.x >= r.r || p.y <= r.t || p.y >= r.b {
			continue
		}
		spec := hit.key == traceScientificSpecKey
		which := 0
		if spec {
			which = 1
		}
		pSetFocus.Call(h)
		traceScientificBox = traceScientificBoxDrag{owner: h, plot: r, start: p, end: p, axes: scene.effectiveAxes[which], spectrum: spec, linear: scene.linearSpectrum}
		pSetCapture.Call(h)
		return true
	}
	return false
}

func traceScientificBoxPixels(h uintptr) (RECT, bool) {
	if traceScientificBox.owner != h {
		return RECT{}, false
	}
	r, visible := traceScientificBox.rectangle(traceScientificGestureThreshold(h))
	return traceScientificAxisRECT(r, 0, traceScientificContentTop), visible
}

func (d *traceScientificPanDrag) apply(h uintptr, p traceScientificPoint) {
	axis, span, motion, pixels := d.axis, d.axis.View.Max-d.axis.View.Min, d.start.x-p.x, d.plot.width()
	reverse := axis.Reverse
	if !d.spectrum {
		motion, pixels = d.start.y-p.y, d.plot.height()
		// A downward positive-time axis moves in the opposite direction
		// to a conventional upward ordinate when the axis is reversed.
		reverse = axis.Down == axis.Reverse
	}
	if (!d.started && math.Abs(motion) < traceScientificGestureThreshold(h)) || pixels <= 0 || !axis.View.Valid() {
		return
	}
	d.started = true
	if motion == 0 {
		traceScientificCommitViewport(h, d.original)
		return
	}
	if reverse {
		motion = -motion
	}
	lo := axis.View.Min + motion/pixels*span
	if d.spectrum {
		lo = max(0, lo)
	}
	rangeNew := displaycore.Range{Min: lo, Max: lo + span}
	if !rangeNew.Valid() {
		return
	}
	z := traceScientificStyle.zoom
	if d.spectrum {
		z.specX = rangeNew
	} else {
		z.waveY = rangeNew
	}
	traceScientificCommitViewport(h, z)
}

func traceScientificCurveMenu() {
	owner := traceAnalysisHwnd
	menu, _, _ := displayCreatePopup.Call()
	if menu == 0 || owner == 0 {
		return
	}
	defer displayDestroyMenu.Call(menu)
	add := func(id, flags uintptr, text string) {
		displayAppendMenu.Call(menu, flags, id, uintptr(unsafe.Pointer(u16(text))))
	}
	o := &traceScientificStyle.options
	flag := func(on bool) uintptr {
		if on {
			return 8 // MF_CHECKED
		}
		return 0
	}
	add(26, flag(!o.ResearchStyle), "当前样式")
	add(27, flag(o.ResearchStyle), "科研简洁")
	add(28, flag(!o.HideGrid), "显示浅色网格")
	add(0, 0x800, "") // MF_SEPARATOR
	for i, role := range []string{"A", "B", "A−B"} {
		base := uintptr(1 + 6*i)
		add(base, 0, role+" 颜色…")
		value := o.CurvePattern[i]
		if value == 0 {
			value = i + 1
		}
		for j, pattern := range []string{"实线", "虚线", "点划线"} {
			flags := uintptr(0)
			if j+1 == value {
				flags = 8
			} // MF_CHECKED
			add(base+uintptr(j+1), flags, role+" · "+pattern)
		}
		add(0, 0x800, "") // MF_SEPARATOR
	}
	add(25, 0, "恢复来源颜色和线型")
	var p POINT
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	command, _, _ := displayTrackPopup.Call(menu, 0x102, uintptr(p.X), uintptr(p.Y), 0, owner, 0)
	if command == 0 || owner != traceAnalysisHwnd {
		return
	}
	switch command {
	case 26, 27:
		o.ResearchStyle = command == 27
	case 28:
		o.HideGrid = !o.HideGrid
	case 25:
		o.CurveColorSet, o.CurvePattern = [3]bool{}, [3]int{}
	default:
		role, action := (int(command)-1)/6, (int(command)-1)%6
		if role < 0 || role >= 3 {
			return
		}
		if action == 0 {
			s := traceScientificScene{dpi: 96, style: *o}
			choice := displayChooseColorData{Owner: owner, Result: s.ink([]string{"A", "B", "A−B"}[role]).ink, Custom: uintptr(unsafe.Pointer(&displayCustomColors[0])), Flags: 3}
			choice.Size = uint32(unsafe.Sizeof(choice))
			if ok, _, _ := displayChooseColor.Call(uintptr(unsafe.Pointer(&choice))); ok == 0 || traceAnalysisHwnd != owner {
				return
			}
			o.CurveColor[role], o.CurveColorSet[role] = choice.Result, true
		} else {
			o.CurvePattern[role] = action
		}
	}
	persistTraceScientificStylePreference()
	traceScientificRepaint()
}
