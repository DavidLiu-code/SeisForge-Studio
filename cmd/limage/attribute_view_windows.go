//go:build windows

package main

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unsafe"

	core "github.com/DavidLiu-code/SeisForge-Studio/internal/attribute"
	d "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
)

const (
	attributeDual = iota
	attributeAlpha
	attributeWiggle
	attributeAlphaFull
	attributeWiggleFull
	attributeFlip
	attributeWipe
)

const attributePairedTriple = 4

const attributeHoldKey = 0x77 // F8: hold to reveal input in either fusion view.

type attributeViewPoint struct {
	location attributeLocation
	coord    int32
	us       int64
	panel    int
	valid    bool
}

type attributeViewPlot struct {
	box            RECT
	component      int
	x, y           d.Axis
	xpos, ypos     func(float64) float64
	native0, end   float64
	coords         []int32
	grid           float64
	distance       *d.DistanceReference
	fixed          profileCanvasPlot
	mapPlot, curve bool
	mapStepX       float64
	mapStepY       float64
	statistic      d.Range
}

type attributeRasterKey struct {
	Result              *attributeResult
	Panel, Mode, Line   int
	Clock               d.Range
	Native              d.Range
	W, H, Opacity, Form int
	MapX, MapY          d.Range
	XReverse, YReverse  bool
	Hold                bool
	Fixed               profileCanvasPlot
	Distance            *d.DistanceReference
	Projected           *attributeMapProjectionResult
}

type attributeViewRaster struct {
	key    attributeRasterKey
	pixels []byte
	width  int
	height int
}

var attributeView = struct {
	result         *attributeResult
	form, opacity  int
	side, previous int
	hold           bool
	hover, pin     attributeViewPoint
	lastReadout    time.Time
	plots          [3]attributeViewPlot
	rasters        [3]attributeViewRaster
	flips          [3]attributeViewRaster
	wipe           [2]attributeViewRaster
	mapX, mapY     d.Range
}{opacity: 50}

func attributeViewReset() {
	attributeMapProjectionClear()
	attributeCancelFitPan(true)
	attributeFit.off, attributeFit.views = false, [3]attributeFitViewport{}
	attributeView.result = nil
	attributeView.form, attributeView.opacity, attributeView.hold = 0, 50, false
	attributeView.side, attributeView.previous = 0, 1
	attributeView.plots = [3]attributeViewPlot{}
	attributeView.rasters = [3]attributeViewRaster{}
	attributeView.flips = [3]attributeViewRaster{}
	attributeView.wipe = [2]attributeViewRaster{}
	attributeView.pin, attributeView.hover = attributeViewPoint{}, attributeViewPoint{}
	attributeView.mapX, attributeView.mapY = d.Range{}, d.Range{}
	attributeViewRanges.r = nil
	attributeViewMapGeometry.r = nil
	clear(attributeLiveColors)
	clear(attributeLegendVisibility)
}

func attributeViewSameCoordinates(a, b *attributeResult) bool {
	if a == nil || b == nil || a.Depth != b.Depth || a.TraceOrder != b.TraceOrder || a.Sources[0].Dataset != b.Sources[0].Dataset {
		return false
	}
	if a.TraceOrder {
		return a.Sources[0].Path == b.Sources[0].Path
	}
	return attributeScopeVolume(a.Scope) || attributeScopeVolume(b.Scope) || (a.Mode == b.Mode && a.Line == b.Line)
}

func attributeViewKindName(k core.Kind) string {
	switch k {
	case core.Envelope:
		return "瞬时包络"
	case core.Phase:
		return "瞬时相位"
	case core.Frequency:
		return "瞬时频率"
	case core.RMS:
		return "RMS"
	case core.Maximum:
		return "最大振幅"
	case core.Minimum:
		return "最小振幅"
	}
	return attributeKindName(k)
}

func attributeViewUnit(r *attributeResult) string {
	return r.unitFor(0)
}

func attributeViewPositive(k core.Kind) bool {
	return k == core.RMS || k == core.Envelope || k == core.MeanAbsolute || k == core.Energy || k == core.Semblance
}

func attributeViewTitle(r *attributeResult) string {
	s := attributeViewKindName(r.Spec.Kind)
	switch r.Spec.Mode {
	case core.Sliding:
		s = fmt.Sprintf("滑动 %s · %s ms", s, displayNum(r.Spec.WindowMS))
	case core.Along:
		s = fmt.Sprintf("沿层 %s · %s", s, r.LayerNames[0])
	case core.Between:
		s = fmt.Sprintf("层间 %s · %s 至 %s", s, r.LayerNames[0], r.LayerNames[1])
	}
	return s
}

func attributeViewGuided(r *attributeResult) bool {
	return r.Spec.Mode == core.Along || r.Spec.Mode == core.Between
}

func attributeViewForms(r *attributeResult) []string {
	if r.Paired {
		return []string{"双联 · 处理前后属性", "同位翻看 · A 属性", "同位翻看 · B 属性", "同位翻看 · 属性差 A−B", "三联 · A 属性／B 属性／差"}
	}
	if attributeViewGuided(r) {
		return []string{"地震与属性 · 提取窗"}
	}
	return []string{"双联 · 输入／属性", "三联 · 半透明融合", "三联 · 属性底图＋黑波形", "单幅 · 半透明融合", "单幅 · 属性底图＋黑波形", "选项卡／同位翻看 A／B／C", "卷帘 · 输入／属性"}
}

func attributeCompareFlips(r *attributeResult, form int) bool {
	return r != nil && (r.Paired && form >= 1 && form <= 3 || !r.Paired && !attributeViewGuided(r) && form == attributeFlip)
}

func attributeViewComponents(r *attributeResult, form, side int) []int {
	if r.Paired {
		if form == attributePairedTriple {
			return []int{1, 3, 4}
		}
		if attributeCompareFlips(r, form) {
			return []int{[3]int{1, 3, 4}[form-1]}
		}
		return []int{1, 3}
	}
	if !attributeViewGuided(r) {
		switch form {
		case attributeAlpha, attributeWiggle:
			return []int{0, 1, 2}
		case attributeAlphaFull, attributeWiggleFull:
			return []int{2}
		case attributeFlip:
			return []int{clampInt(side, 0, 2)}
		case attributeWipe:
			return []int{5} // two aligned rasters clipped at the shared divider
		}
	}
	return []int{0, 1}
}

func attributeViewCount(r *attributeResult) int {
	return len(attributeViewComponents(r, attributeView.form, attributeView.side))
}

func attributeCompareAlpha(r *attributeResult) bool {
	if r == nil || r.Paired || attributeViewGuided(r) {
		return false
	}
	return attributeView.form == attributeAlpha || attributeView.form == attributeAlphaFull ||
		attributeView.form == attributeFlip && attributeView.side == 2
}

func attributeCompareWipe(r *attributeResult) bool {
	return r != nil && !r.Paired && !attributeViewGuided(r) && attributeView.form == attributeWipe
}

func attributeViewControlReserve(w int) int {
	r := attributeCurrentResult()
	if !attributeViewIsOpen() || !attributeCompareFlips(r, attributeView.form) && !attributeCompareAlpha(r) && !attributeCompareWipe(r) {
		return 0
	}
	return min(displayPixelDIP(330, displayDPI(compareHwnd)), max(0, w-compareChromeRowLeft-150))
}

func attributeRefreshViewControls() {
	r := attributeCurrentResult()
	if !attributeViewIsOpen() {
		attributeCancelFitPan(true)
		if attributeMapProjection.key.r != nil {
			attributeMapProjectionClear()
		}
		attributeView.hold = false
		return
	}
	if attributeView.result != r {
		old := attributeView.result
		same := attributeViewSameCoordinates(old, r)
		if !same {
			attributeFit.views = [3]attributeFitViewport{}
			attributeView.pin, attributeView.hover = attributeViewPoint{}, attributeViewPoint{}
		}
		if !same || old.IsMap != r.IsMap || !slices.Equal(attributeViewForms(old), attributeViewForms(r)) {
			attributeView.form = 0
			attributeView.side, attributeView.previous = 0, 1
			attributeFit.views[1], attributeFit.views[2] = attributeFitViewport{}, attributeFitViewport{}
			attributeView.mapX, attributeView.mapY = d.Range{}, d.Range{}
			attributeView.pin.panel, attributeView.hover.panel = 0, 0
		}
		attributeView.result = r
	}
}

func attributeSetPresentation(n int) {
	r := attributeCurrentResult()
	if !attributeViewIsOpen() || r == nil || n < 0 || n >= len(attributeViewForms(r)) {
		return
	}
	if r.Paired && (n == 3 || n == attributePairedTriple) && r.DeltaReason != "" {
		setText(cc.status, "属性差不可用："+r.DeltaReason)
		return
	}
	profileCompareCompositeCancel(compareHwnd)
	attributeView.form = n
	if r.Paired && attributeCompareFlips(r, n) {
		attributeView.side = n - 1
	}
	profileCompareLayoutControls()
	invalidateCompareBase()
}

func attributeCompareSelectSide(side int) {
	r := attributeCurrentResult()
	if !attributeCompareFlips(r, attributeView.form) || side < 0 || side > 2 || side == attributeView.side {
		return
	}
	if r.Paired && side == 2 && r.DeltaReason != "" {
		setText(cc.status, "属性差不可用："+r.DeltaReason)
		profileCompareLayoutControls()
		return
	}
	attributeView.previous, attributeView.side = attributeView.side, side
	if r.Paired {
		attributeView.form = side + 1
	}
	profileCompareLayoutControls()
	invalidateCompareBase()
}

func attributeViewHold(key uintptr, down bool) bool {
	r := attributeCurrentResult()
	if key != attributeHoldKey || !attributeViewIsOpen() || r == nil || r.Paired || attributeViewGuided(r) ||
		!attributeCompareAlpha(r) && attributeView.form != attributeWiggle && attributeView.form != attributeWiggleFull {
		return false
	}
	if attributeView.hold != down {
		attributeView.hold = down
		invalidateCompareBase()
	}
	return true
}

func attributeViewKeyMessage(m *MSG) bool {
	if m == nil || m.WParam != attributeHoldKey || m.Message != WM_KEYDOWN && m.Message != 0x0101 || compareHwnd == 0 {
		return false
	}
	if child, _, _ := pIsChild.Call(compareHwnd, m.Hwnd); m.Hwnd != compareHwnd && child == 0 {
		return false
	}
	return attributeViewHold(m.WParam, m.Message == WM_KEYDOWN)
}

func attributeViewMinMax(r *attributeResult) (input, attr d.Range) {
	// Callers cache this once per result. Paired attributes always share the
	// same range, including when only one side is temporarily shown.
	input = d.Range{Min: math.Inf(1), Max: math.Inf(-1)}
	attr = input
	add := func(q *d.Range, v float64) {
		if seismicFinite(v) {
			q.Min, q.Max = min(q.Min, v), max(q.Max, v)
		}
	}
	for side, rows := range r.Rows {
		for _, t := range rows {
			if side == 0 {
				for _, v := range t.Input {
					add(&input, v)
				}
			}
			if attributeViewGuided(r) {
				if t.StatisticValid {
					add(&attr, t.Statistic)
				}
				continue
			}
			for j, v := range t.Values {
				if j < len(t.Valid) && t.Valid[j] {
					add(&attr, v)
				}
			}
		}
	}
	peak := max(math.Abs(input.Min), math.Abs(input.Max))
	if peak <= 0 || !seismicFinite(peak) {
		peak = 1
	}
	input = d.Range{Min: -peak, Max: peak}
	if !seismicFinite(attr.Min) || !seismicFinite(attr.Max) {
		attr = d.Range{Min: 0, Max: 1}
	}
	switch r.Spec.Kind {
	case core.Phase:
		attr = d.Range{Min: -180, Max: 180}
	case core.Semblance:
		attr = d.Range{Min: 0, Max: 1}
	case core.RMS, core.Envelope, core.MeanAbsolute, core.Energy:
		attr.Min = 0
		if attr.Max <= 0 {
			attr.Max = 1
		}
	default:
		bound := max(math.Abs(attr.Min), math.Abs(attr.Max))
		if bound <= 0 {
			bound = 1
		}
		attr = d.Range{Min: -bound, Max: bound}
	}
	return input, attr
}

var attributeViewRanges struct {
	r           *attributeResult
	input, attr d.Range
}

func attributeColorMapping(r *attributeResult, component int, diff bool) d.ColorMapping {
	if attributeViewRanges.r != r {
		attributeViewRanges.r = r
		attributeViewRanges.input, attributeViewRanges.attr = attributeViewMinMax(r)
	}
	colors := []d.RGB{{R: 255, G: 255, B: 255}, {R: 123, G: 123, B: 123}, {R: 10, G: 10, B: 10}}
	m := d.ColorMapping{Title: "振幅", Range: attributeViewRanges.input, Hidden: true, Divisions: 4, Auto: true}
	if component != 0 {
		m.Title, m.Unit, m.Hidden, m.Range = attributeViewKindName(r.Spec.Kind), attributeViewUnit(r), false, attributeViewRanges.attr
		if r.Paired && (component == 1 || component == 3) && r.unitFor(0) != r.unitFor(1) {
			side := boolToInt(component == 3)
			m.Unit = r.unitFor(side)
			m.Range = d.Range{Min: r.SideColorBounds[side][0], Max: r.SideColorBounds[side][1]}
		}
		colors = []d.RGB{{R: 36, G: 62, B: 160}, {R: 247, G: 247, B: 242}, {R: 175, G: 34, B: 43}}
		if r.Spec.Kind == core.Phase {
			colors = []d.RGB{{R: 126, G: 30, B: 110}, {R: 203, G: 54, B: 43}, {R: 230, G: 202, B: 72}, {R: 42, G: 143, B: 115}, {R: 46, G: 89, B: 174}, {R: 126, G: 30, B: 110}}
		} else if diff {
			b := m.Range.Max - m.Range.Min
			if seismicFinite(b) {
				m.Range = d.Range{Min: -b, Max: b}
			}
		} else if attributeViewPositive(r.Spec.Kind) {
			colors = []d.RGB{{R: 19, G: 23, B: 70}, {R: 64, G: 58, B: 143}, {R: 180, G: 91, B: 105}, {R: 251, G: 218, B: 113}}
		}
	}
	for i, c := range colors {
		m.Stops = append(m.Stops, d.GradientStop{Position: float64(i) / float64(len(colors)-1), Color: c})
	}
	return attributeViewColorOverride(r, component, m)
}

func attributeViewNativeCoordinates(r *attributeResult) []int32 {
	if compareTD != nil && compareTD.ga != nil && compareTD.fa != nil && !compareTD.traceOrderFallback {
		return profileLineNavigationCoords(compareTD, compareMode, compareLineCoord)
	}
	var out []int32
	for _, t := range r.Rows[0] {
		if r.TraceOrder || compareMode == 0 && t.Location.IL == compareLineCoord || compareMode == 1 && t.Location.XL == compareLineCoord {
			if r.TraceOrder || compareMode == r.Mode {
				out = append(out, t.Coordinate)
			} else if compareMode == 0 {
				out = append(out, t.Location.XL)
			} else {
				out = append(out, t.Location.IL)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func attributeViewXLocation(r *attributeResult, coord int32) attributeLocation {
	if r.TraceOrder {
		return attributeLocation{IL: 1, XL: coord}
	}
	if compareMode == 0 {
		return attributeLocation{IL: compareLineCoord, XL: coord}
	}
	return attributeLocation{IL: coord, XL: compareLineCoord}
}

func (p attributeViewPlot) xy(px, py int) (float64, float64, bool) {
	if !comparePointInRect(px, py, p.box) {
		return 0, 0, false
	}
	w, h := rectWH(p.box)
	x, y := float64(px-int(p.box.Left))/float64(max(1, w-1)), float64(py-int(p.box.Top))/float64(max(1, h-1))
	if p.x.Reverse {
		x = 1 - x
	}
	if p.y.Reverse == p.y.Down {
		y = 1 - y
	}
	return x, y, true
}

func (p attributeViewPlot) coordAt(f float64) (int32, bool) {
	if len(p.coords) == 0 {
		return 0, false
	}
	var native float64
	if p.distance != nil {
		var ok bool
		native, ok = p.distance.Native(p.x.View.At(f))
		if !ok {
			return 0, false
		}
	} else if p.grid > 0 {
		native = p.native0 + f*(p.end-p.native0)
	} else {
		a, aok := seismicAcrossFraction(p.coords, p.native0)
		b, bok := seismicAcrossFraction(p.coords, p.end)
		if !aok || !bok {
			return 0, false
		}
		native = seismicAcrossAt(p.coords, a+f*(b-a))
	}
	return profileTraceAtX(p.coords, native, p.grid)
}

func (p attributeViewPlot) coordPosition(coord int32) (float64, bool) {
	if len(p.coords) == 0 || float64(coord) < p.native0 || float64(coord) > p.end {
		return 0, false
	}
	if p.distance != nil {
		m, ok := p.distance.Metres(float64(coord))
		return attrFrac(p.x.View, m), ok
	}
	if p.grid > 0 {
		return attrFrac(d.Range{Min: p.native0, Max: p.end}, float64(coord)), true
	}
	a, ao := seismicAcrossFraction(p.coords, p.native0)
	b, bo := seismicAcrossFraction(p.coords, p.end)
	v, vo := seismicAcrossFraction(p.coords, float64(coord))
	return attrFrac(d.Range{Min: a, Max: b}, v), ao && bo && vo
}

func attrFrac(r d.Range, v float64) float64 {
	if r.Min == r.Max {
		return .5
	}
	return (v - r.Min) / (r.Max - r.Min)
}

func attributeViewTimeAt(t *attributeResultTrace, yUS int64) int64 {
	if t == nil || t.Clock.IntervalUS <= 0 {
		return yUS
	}
	dt := int64(t.Clock.IntervalUS)
	count := max(len(t.Input), len(t.Values))
	first := t.Clock.OriginUS + int64(t.First)*dt
	// Preserve an outside-coverage cursor as an outside time. A sample
	// centre must not extend a local result into its missing time interval.
	if t.First < 0 || count == 0 || yUS < first || yUS > first+int64(count-1)*dt {
		return yUS
	}
	return t.Clock.OriginUS + int64(math.Round(float64(yUS-t.Clock.OriginUS)/float64(dt)))*dt
}

func attributeViewPointAt(r *attributeResult, panel, px, py int) attributeViewPoint {
	return attributeViewPointAtPlot(r, panel, attributeView.plots[panel], px, py)
}

func attributeViewPointAtPlot(r *attributeResult, panel int, p attributeViewPlot, px, py int) attributeViewPoint {
	x, y, ok := p.xy(px, py)
	if !ok {
		return attributeViewPoint{}
	}
	if p.mapPlot {
		q := p.mapLocation(x, y)
		t := attributeViewSourceRow(r, q, boolToInt(p.component == 3))
		if t == nil {
			return attributeViewPoint{}
		}
		return attributeViewPoint{location: q, coord: t.Coordinate, us: int64(math.Round(500 * (t.Window.TopMS + t.Window.BottomMS))), panel: panel, valid: true}
	}
	coord, present := p.coordAt(x)
	us := int64(math.Round(1000 * p.y.View.At(y)))
	if p.fixed.valid && !p.curve {
		rx, ry := px-int(p.fixed.plot.Left), py-int(p.fixed.plot.Top)
		if p.fixed.rx {
			rx = p.fixed.view.X.Page - 1 - rx
		}
		if p.fixed.ry {
			ry = p.fixed.view.Y.Page - 1 - ry
		}
		ix, xok := p.fixed.view.X.IndexAt(rx)
		iy, yok := p.fixed.view.Y.IndexAt(ry)
		coord, present = profileCanvas.grid.coordinate(ix)
		present = present && xok && yok
		if profileCanvas.frame != nil {
			a := profileCanvas.frame.rows[0]
			us = viewFilterSampleTime(a, a.first+iy)
		}
	}
	if !present {
		return attributeViewPoint{}
	}
	loc := attributeViewXLocation(r, coord)
	if t := attributeViewSourceRow(r, loc, boolToInt(p.component == 3)); t != nil {
		if p.curve {
			us = int64(math.Round(500 * (t.Window.TopMS + t.Window.BottomMS)))
		}
		us = attributeViewTimeAt(t, us)
	}
	return attributeViewPoint{location: loc, coord: coord, us: us, panel: panel, valid: true}
}

func (p attributeViewPlot) mapLocation(x, y float64) attributeLocation {
	coord := func(axis d.Axis, f, step float64) int32 {
		base, at := axis.Data.Min, axis.View.At(f)
		if step <= 0 {
			step = 1
		}
		return int32(math.Round(base + math.Round((at-base)/step)*step))
	}
	return attributeLocation{IL: coord(p.y, y, p.mapStepY), XL: coord(p.x, x, p.mapStepX)}
}

func attributeViewRect(panel int) (RECT, bool) {
	if !attributeViewIsOpen() || panel < 0 || panel > 2 {
		return RECT{}, false
	}
	r := attributeView.plots[panel].box
	return r, r.Right > r.Left && r.Bottom > r.Top
}

func attributeViewPanels() []int {
	var out []int
	for i := range attributeView.plots {
		if _, ok := attributeViewRect(i); ok {
			out = append(out, i)
		}
	}
	return out
}

func attributeViewPanelAt(x, y int) int {
	for _, i := range attributeViewPanels() {
		if comparePointInRect(x, y, attributeView.plots[i].box) {
			return i
		}
	}
	return -1
}

func attributeViewAbsolutePoint(panel, x, y int) (float64, float64, bool) {
	r := attributeCurrentResult()
	if r == nil || panel < 0 || panel > 2 || attributeView.plots[panel].mapPlot {
		return 0, 0, false
	}
	q := attributeViewPointAt(r, panel, x, y)
	if !q.valid {
		return 0, 0, false
	}
	// The existing linked-navigation tools use A's canonical sample index,
	// not the input B's local index. Never pass the physical time as an index.
	first, last := seismicPanelTimeWindow(0)
	a, b := seismicCompareTimeMS(0, float64(first)), seismicCompareTimeMS(0, float64(last))
	return float64(q.coord), float64(first) + attrFrac(d.Range{Min: a, Max: b}, float64(q.us)/1000)*float64(last-first), true
}

func attributeViewPlan(r *attributeResult, panel int, layout displayPlotLayout, x, y d.Axis, coords []int32, native d.Range, mapPlot, curve bool) attributeViewPlot {
	p := attributeViewPlot{box: layout.Plot, x: x, y: y, native0: native.Min, end: native.Max, coords: coords, grid: profileCompareGridStep(), mapPlot: mapPlot, curve: curve}
	if x.BaseUnit == "m" && !mapPlot {
		p.distance = displayDistanceReference(compareHwnd)
	}
	if mapPlot {
		p.mapStepX, p.mapStepY = attributeMapGridSteps(r)
		return p
	}
	if profilePhysicalActive() && profileCanvas.frame != nil {
		p.fixed = profileCanvasMakePlot(panel, layout.Plot)
		if p.fixed.valid {
			fx, fy, xPos, yPos := profileCanvasAxes(0, p.fixed)
			p.box, p.x, p.y, p.xpos, p.ypos = p.fixed.plot, fx, fy, xPos, yPos
			lo, hi := p.fixed.view.X.Visible()
			p.native0, p.end = profileCanvas.grid.native(float64(lo)), profileCanvas.grid.native(float64(hi))
			if curve {
				p.y, p.ypos = y, nil // attribute curve is not a time panel
			}
		}
		return p
	}
	if x.BaseUnit != "m" {
		p.xpos = func(v float64) float64 {
			f, _ := p.coordPosition(int32(math.Round(v)))
			return f
		}
	}
	return p
}

func attributeMapGridSteps(r *attributeResult) (xl, il float64) {
	if attributeViewMapGeometry.r == r {
		return attributeViewMapGeometry.x, attributeViewMapGeometry.y
	}
	axis := [2]map[int32]struct{}{{}, {}}
	for _, row := range r.Rows[0] {
		axis[0][row.Location.XL] = struct{}{}
		axis[1][row.Location.IL] = struct{}{}
	}
	var spacing [2]float64
	for i, a := range axis {
		values := make([]int32, 0, len(a))
		for v := range a {
			values = append(values, v)
		}
		sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
		spacing[i] = d.KnownGridStep(values)
	}
	attributeViewMapGeometry.r, attributeViewMapGeometry.x, attributeViewMapGeometry.y = r, spacing[0], spacing[1]
	return spacing[0], spacing[1]
}

var attributeViewMapGeometry struct {
	r    *attributeResult
	x, y float64
}

func attributeMapAxes(r *attributeResult) (x, y d.Axis) {
	minIL, maxIL := math.Inf(1), math.Inf(-1)
	minXL, maxXL := minIL, maxIL
	for _, t := range r.Rows[0] {
		minIL, maxIL = min(minIL, float64(t.Location.IL)), max(maxIL, float64(t.Location.IL))
		minXL, maxXL = min(minXL, float64(t.Location.XL)), max(maxXL, float64(t.Location.XL))
	}
	xb, yb := d.Range{Min: minXL, Max: maxXL}, d.Range{Min: minIL, Max: maxIL}
	xv, yv := xb, yb
	if attributeView.mapX.Valid() && attributeView.mapY.Valid() {
		xv, yv = attributeView.mapX, attributeView.mapY
	}
	x, y = seismicAxis("crossline", "Crossline", "", xb, xv, false), seismicAxis("inline", "Inline", "", yb, yv, true)
	x.AllowsPoint, y.AllowsPoint = true, true
	return
}

func attributeViewPaint(dc uintptr, dy int, register bool) bool {
	r := attributeCurrentResult()
	if r == nil || !attributeViewIsOpen() || compareMode == 2 {
		return false
	}
	if profilePhysicalActive() {
		profileEnsurePhysicalCanvas()
	}
	if register {
		attributeEnsureMapProjection(r)
	}
	coords := attributeViewNativeCoordinates(r)
	nx, _ := seismicCompareNativeAxes(0)
	x, y := seismicCompareEffectiveAxes(0)
	native := nx.View
	if len(coords) > 0 && (!seismicFinite(native.Min) || !seismicFinite(native.Max) || native.Max < float64(coords[0]) || native.Min > float64(coords[len(coords)-1])) {
		native = d.Range{Min: float64(coords[0]), Max: float64(coords[len(coords)-1])}
		if x.BaseUnit != "m" {
			x.View = native
		}
	}
	if compareTD == nil && len(r.Rows[0]) > 0 {
		// The legacy standalone plot historically labels sample-relative time.
		// Here the source handed to the calculation carries a real trace clock.
		t := r.Rows[0][0].Clock
		y.View = d.Range{Min: float64(t.OriginUS+int64(compareSampleStart)*int64(t.IntervalUS)) / 1000, Max: float64(t.OriginUS+int64(compareSampleEnd)*int64(t.IntervalUS)) / 1000}
	}
	x.AllowsPoint, y.AllowsPoint = true, true
	cw, ch := clientSize(compareHwnd)
	dpi := displayDPI(compareHwnd)
	top := 90 + displayPixelDIP(12, dpi)
	if ch <= top || cw <= 0 {
		return true
	}
	if register {
		attributeView.plots = [3]attributeViewPlot{}
		if profilePhysicalActive() {
			profileCanvas.plots = [3]profileCanvasPlot{}
		}
	}
	inputTitle, attrTitle := "输入 · "+r.Sources[0].Label, "属性 · "+attributeViewTitle(r)
	if compareMode != r.Mode || compareLineCoord != r.Line {
		// A whole volume result can follow the current line. A section-only
		// result deliberately does not silently show its old line.
		if !attributeScopeVolume(r.Scope) && !r.TraceOrder {
			box := RECT{Left: 24, Top: int32(top + 28 + dy), Right: int32(cw - 24), Bottom: int32(ch - 32 + dy)}
			paintComparePlaceholder(dc, box, attrTitle, "当前测线不在此属性结果中", "可返回原测线、从结果中选择其它属性，或重新提取当前测线。")
			return true
		}
	}
	forms := attributeView.form
	components := attributeViewComponents(r, forms, attributeView.side)
	names := [6]string{inputTitle, attrTitle, "C · 融合", "B 属性 · " + r.Sources[1].Label, "属性差 · A−B", "卷帘 · 输入／" + attributeViewTitle(r)}
	if r.Paired {
		names[1] = "A 属性 · " + r.Sources[0].Label
	}
	items := make([]displayPlotInput, len(components))
	legendSuppressed := make([]bool, len(components))
	curves := [3]bool{}
	maps := [3]bool{}
	metrics := displayMetrics(dc, dpi)
	for i := range items {
		item := &items[i]
		item.X, item.Y, _ = attributeFitAxes(i, x, y, native)
		item.CompareTitle = names[components[i]]
		color := attributeColorMapping(r, components[i], components[i] == 4)
		if visible, saved := attributeLegendVisibility[attributeLegendKey(r, i, components[i])]; saved {
			color.Hidden = !visible
		} else if o := displayOwners[compareHwnd]; o != nil {
			if e := o.surfaces[attributeViewDisplayKey(i)]; e != nil && e.s.Identity == r.ID+"/"+attributeViewColorKey(r, components[i]) {
				color.Hidden = !e.legendShown
			}
		}
		if attributeView.hold && components[i] == 2 {
			color.Hidden = true
		}
		if components[i] != 0 && attributeViewGuided(r) {
			maps[i], curves[i] = r.IsMap, !r.IsMap
			if maps[i] {
				item.X, item.Y = attributeMapAxes(r)
			} else {
				item.Y = seismicAxis("statistic", attributeViewKindName(r.Spec.Kind), color.Unit, color.Range, color.Range, false)
				color.Hidden = true
			}
		}
		item.Color, item.LegendTitle = &color, displayColorTitle(color)
		fonts, release := displayCompareTypographyFor(dc, dpi, *item, seismicPlotTitleFont(compareHwnd, seismicCompareKey(0)))
		defer release()
		item.Typography = fonts
	}
	if len(components) == 3 && components[1] == 1 && components[2] == 2 &&
		!items[1].Color.Hidden && !items[2].Color.Hidden && reflect.DeepEqual(*items[1].Color, *items[2].Color) {
		legendSuppressed[1] = true // same quantity, same mapping; right edge owns its legend
	}
	plans := attributeSceneLayouts(metrics, RECT{Top: int32(top), Right: int32(cw), Bottom: int32(ch)}, items)
	for i, layout := range plans {
		item := items[i]
		// These fonts are still open on this DC. The colorbar may choose a
		// new line break and the Y rail may shorten a numeric label, so use
		// real GDI extents instead of the frozen layout cache's fallback for
		// strings that were not present while generating ticks.
		layout.Typography = item.Typography
		_, _, plotNative := attributeFitAxes(i, x, y, native)
		p := attributeViewPlan(r, i, layout, item.X, item.Y, coords, plotNative, maps[i], curves[i])
		p.component = components[i]
		if register {
			attributeView.plots[i] = p
			if p.fixed.valid {
				q := p.fixed
				if p.curve {
					q.vbar = RECT{} // scalar ordinate is not scrolled in time
				}
				profileCanvas.plots[i] = q
			}
		}
		box := displayTranslateRect(p.box, 0, int32(dy))
		layout = displayTranslateLayout(layout, box)
		if p.fixed.valid {
			// Keep the same physical canvas pitches but move axis labelling
			// below the reserved native horizontal-bar strip.
			w, h := rectWH(box)
			item.X, item.Y, item.Position = p.x, p.y, p.xpos
			_, layout.AxisTicks, layout.ColorTicks = displayCompareMeasuredInsets(item, w, h)
			layout.HorizontalAxis = displayCompareHorizontalRows(item, layout.AxisTicks[p.x.ID], layout.AxisTicks[p.y.ID], layout.ColorTicks, w)
			if !item.Color.Hidden {
				s := layout.ColorGradient.Right - layout.ColorGradient.Left
				layout.ColorGradient = RECT{Left: box.Right + int32(displayPixelDIP(displayCompareBarGapDIP, dpi)), Top: box.Top, Right: box.Right + int32(displayPixelDIP(displayCompareBarGapDIP, dpi)) + s, Bottom: box.Bottom}
				layout.ColorRegion.Left = layout.ColorGradient.Left
			}
		}
		if curves[i] {
			attributePaintCurve(dc, r, p, box, components[i])
		} else {
			component := components[i]
			if component == 2 && attributeView.hold {
				component = 0
			}
			if component == 5 {
				attributePaintWipe(dc, r, p, box)
			} else {
				image := attributePrepareRaster(r, i, p, component)
				if len(image.pixels) > 0 {
					seismicPlot(dc, box, image.pixels, image.width, image.height, false, false)
				}
			}
			if component == 2 && (forms == attributeWiggle || forms == attributeWiggleFull) {
				attributePaintWiggle(dc, r, p, box)
			}
			if maps[i] {
				attributePaintMapLine(dc, p, box)
			}
			if attributeViewGuided(r) && i == 0 {
				attributePaintWindows(dc, r, p, box)
			}
		}
		if p.fixed.hbar.Bottom > p.fixed.hbar.Top {
			layout.Plot.Bottom += p.fixed.hbar.Bottom - p.fixed.hbar.Top
		}
		if register && !p.curve {
			if legendSuppressed[i] {
				layout.ColorRegion, layout.ColorGradient = RECT{}, RECT{}
			}
			attributeRegisterViewColor(r, i, p.component, layout, *item.Color)
		}
		displayDrawMeasuredCompareTitle(dc, layout)
		displayDrawMeasuredCompareAxes(dc, layout, p.x, p.y, p.xpos, p.ypos)
		if !legendSuppressed[i] {
			displayDrawMeasuredCompareColorbar(dc, layout, *item.Color)
		}
	}
	return true
}

func attributePaintWipe(dc uintptr, r *attributeResult, p attributeViewPlot, box RECT) {
	line := profileCompareDividerX(box)
	for component, span := range [2][2]int32{{box.Left, int32(line)}, {int32(line), box.Right}} {
		img := attributePrepareRaster(r, 0, p, component)
		if len(img.pixels) == 0 || span[1] <= span[0] {
			continue
		}
		s, _, _ := pSaveDC.Call(dc)
		if s == 0 {
			continue
		}
		pIntersectClipRect.Call(dc, uintptr(span[0]), uintptr(box.Top), uintptr(span[1]), uintptr(box.Bottom))
		seismicPlot(dc, box, img.pixels, img.width, img.height, false, false)
		pRestoreDC.Call(dc, s)
	}
	displayFill(dc, RECT{Left: int32(line), Right: int32(line + 1), Top: box.Top, Bottom: box.Bottom}, d.RGB{R: 219, G: 160, B: 31})
}

func attributePrepareRaster(r *attributeResult, panel int, p attributeViewPlot, component int) attributeViewRaster {
	w, h := rectWH(p.box)
	w, h = clampInt(w, 2, 1000), clampInt(h, 2, 1000)
	key := attributeRasterKey{Result: r, Panel: component, Mode: compareMode, Line: int(compareLineCoord), Clock: p.y.View,
		Native: d.Range{Min: p.native0, Max: p.end}, W: w, H: h, Opacity: attributeView.opacity, Form: attributeView.form,
		MapX: p.x.View, MapY: p.y.View, XReverse: p.x.Reverse, YReverse: p.y.Reverse, Hold: attributeView.hold, Fixed: p.fixed, Distance: p.distance, Projected: attributeMapProjection.result}
	if component != 2 {
		key.Opacity, key.Form, key.Hold = 0, 0, false
	}
	entry := &attributeView.rasters[panel]
	if attributeCompareFlips(r, attributeView.form) {
		index := attributeView.side
		if r.Paired {
			index = attributeView.form - 1
		}
		entry = &attributeView.flips[index]
	} else if attributeCompareWipe(r) && component < 2 {
		entry = &attributeView.wipe[component]
	}
	if entry.key == key && len(entry.pixels) > 0 {
		return *entry
	}
	row0, row1 := make([]*attributeResultTrace, w), make([]*attributeResultTrace, w)
	for x := 0; x < w && !p.mapPlot; x++ {
		px := int(p.box.Left) + int(math.Round(float64(x)*float64(p.box.Right-p.box.Left-1)/float64(w-1)))
		pt := attributeViewPointAtPlot(r, panel, p, px, int(p.box.Top))
		if pt.valid {
			row0[x], row1[x] = attributeViewSourceRow(r, pt.location, 0), r.rowAt(1, pt.location)
		}
	}
	pal := attributeColorMapping(r, component, component == 4)
	inputPal := attributeColorMapping(r, 0, false)
	mapColor := func(m d.ColorMapping) [256]d.RGB {
		var v [256]d.RGB
		for i := range v {
			v[i] = m.ColorAtPosition(float64(i) / 255)
		}
		return v
	}
	palette, inputColors := mapColor(pal), mapColor(inputPal)
	lookup := func(colors *[256]d.RGB, m d.Range, val float64) d.RGB {
		return colors[clampInt(int(math.Round(255*m.Fraction(val))), 0, 255)]
	}
	paint := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		py := int(p.box.Top) + int(math.Round(float64(y)*float64(p.box.Bottom-p.box.Top-1)/float64(h-1)))
		_, fy, _ := p.xy(int(p.box.Left), py)
		us := int64(math.Round(1000 * p.y.View.At(fy)))
		if p.fixed.valid && profileCanvas.frame != nil {
			by := py - int(p.box.Top)
			if p.fixed.ry {
				by = p.fixed.view.Y.Page - 1 - by
			}
			if k, ok := p.fixed.view.Y.IndexAt(by); ok {
				q := profileCanvas.frame.rows[0]
				us = viewFilterSampleTime(q, q.first+k)
			}
		}
		for x := 0; x < w; x++ {
			color := d.RGB{R: 239, G: 240, B: 241}
			a, b := row0[x], row1[x]
			var amp, v, vB float64
			var ampOK, attrOK, bOK bool
			if p.mapPlot {
				px := int(p.box.Left) + int(math.Round(float64(x)*float64(p.box.Right-p.box.Left-1)/float64(w-1)))
				fx, fy, _ := p.xy(px, py)
				pos := p.mapLocation(fx, fy)
				v, attrOK = attributeStatisticAt(r, pos, component)
				if attrOK {
					color = lookup(&palette, pal.Range, v)
				}
			} else {
				if a != nil {
					amp, v, _, ampOK, attrOK = a.sampleAt(us)
				}
				if b != nil && (component == 3 || component == 4) {
					_, vB, _, _, bOK = b.sampleAt(us)
				}
			}
			if !p.mapPlot {
				switch component {
				case 0:
					if ampOK {
						color = lookup(&inputColors, inputPal.Range, amp)
					}
				case 1:
					if attrOK {
						color = lookup(&palette, pal.Range, v)
					}
				case 2:
					if ampOK && (attributeCompareAlpha(r) || !attrOK) {
						color = lookup(&inputColors, inputPal.Range, amp)
					}
					if attrOK {
						q := lookup(&palette, pal.Range, v)
						op := attributeView.opacity
						if attributeView.form == attributeWiggle || attributeView.form == attributeWiggleFull {
							op = 100
						}
						color = d.RGB{R: byte(((100-op)*int(color.R) + op*int(q.R) + 50) / 100), G: byte(((100-op)*int(color.G) + op*int(q.G) + 50) / 100), B: byte(((100-op)*int(color.B) + op*int(q.B) + 50) / 100)}
					}
				case 3:
					if bOK {
						color = lookup(&palette, pal.Range, vB)
					}
				case 4:
					if a != nil && b != nil {
						if delta, ok := r.differenceAt(a.Location, us); ok {
							color = lookup(&palette, pal.Range, delta)
						}
					}
				}
			}
			j := (y*w + x) * 4
			paint[j], paint[j+1], paint[j+2], paint[j+3] = color.B, color.G, color.R, 255
		}
	}
	result := attributeViewRaster{key, paint, w, h}
	*entry = result
	return result
}

func attributeStatisticAt(r *attributeResult, key attributeLocation, component int) (float64, bool) {
	a, b := r.rowAt(0, key), r.rowAt(1, key)
	if component == 3 {
		if b != nil && b.StatisticValid {
			return b.Statistic, true
		}
		return 0, false
	}
	if a == nil || !a.StatisticValid {
		return 0, false
	}
	if component == 4 {
		return r.differenceAt(key, 0)
	}
	return a.Statistic, true
}

func attributePaintCurve(dc uintptr, r *attributeResult, p attributeViewPlot, box RECT, component int) {
	ink := rgbRef(91, 68, 167)
	lastX, lastY, valid := 0, 0, false
	for _, coord := range p.coords {
		v, exists := attributeStatisticAt(r, attributeViewXLocation(r, coord), component)
		px, xx := attributeViewPixelX(p, box, coord)
		if !exists || !xx {
			valid = false
			continue
		}
		py := attributeViewPixelY(p, box, v)
		if valid {
			drawHomeLine(dc, lastX, lastY, px, py, ink, 2)
		}
		drawHomeLine(dc, px-2, py, px+2, py, ink, 1)
		lastX, lastY, valid = px, py, true
	}
}

func attributeViewPixelX(p attributeViewPlot, box RECT, coord int32) (int, bool) {
	f, ok := p.coordPosition(coord)
	if p.mapPlot {
		f, ok = attrFrac(p.x.View, float64(coord)), true
	}
	if p.fixed.valid {
		i, exists := profileCanvas.grid.rank(float64(coord))
		if !exists || math.Abs(profileCanvas.grid.native(i)-float64(coord)) > 1e-6 {
			return 0, false
		}
		x := p.fixed.view.X.CentrePixel(i)
		if p.fixed.rx {
			x = float64(p.fixed.view.X.Page-1) - x
		}
		px := int(box.Left) + int(math.Round(x))
		return px, px >= int(box.Left) && px < int(box.Right)
	}
	if p.x.Reverse {
		f = 1 - f
	}
	return int(box.Left) + int(math.Round(f*float64(box.Right-box.Left-1))), ok && f >= 0 && f <= 1
}

func attributeViewPixelY(p attributeViewPlot, box RECT, value float64) int {
	f := attrFrac(p.y.View, value)
	if p.fixed.valid && !p.curve && profileCanvas.frame != nil {
		a := profileCanvas.frame.rows[0]
		if a.dt > 0 {
			y := p.fixed.view.Y.CentrePixel((value*1000 - float64(viewFilterSampleTime(a, a.first))) / float64(a.dt))
			if p.fixed.ry {
				y = float64(p.fixed.view.Y.Page-1) - y
			}
			return int(box.Top) + int(math.Round(y))
		}
	}
	if p.y.Reverse == p.y.Down {
		f = 1 - f
	}
	return int(box.Top) + int(math.Round(f*float64(box.Bottom-box.Top-1)))
}

func attributePaintMapLine(dc uintptr, p attributeViewPlot, box RECT) {
	if compareMode == 0 && float64(compareLineCoord) >= p.y.View.Min && float64(compareLineCoord) <= p.y.View.Max {
		y := attributeViewPixelY(p, box, float64(compareLineCoord))
		drawHomeLine(dc, int(box.Left), y, int(box.Right)-1, y, rgbRef(253, 230, 138), 2)
	} else if compareMode == 1 {
		if x, ok := attributeViewPixelX(p, box, compareLineCoord); ok {
			drawHomeLine(dc, x, int(box.Top), x, int(box.Bottom)-1, rgbRef(253, 230, 138), 2)
		}
	}
}

func attributePaintWindows(dc uintptr, r *attributeResult, p attributeViewPlot, box RECT) {
	clip, _, _ := pSaveDC.Call(dc)
	if clip == 0 {
		return
	}
	pIntersectClipRect.Call(dc, uintptr(box.Left), uintptr(box.Top), uintptr(box.Right), uintptr(box.Bottom))
	colors := [3]uintptr{rgbRef(222, 90, 37), rgbRef(222, 90, 37), rgbRef(0, 189, 220)}
	var pens [3]uintptr
	for i := range pens {
		pens[i], _, _ = pCreatePen.Call(PS_SOLID, 1, colors[i])
	}
	defer func() {
		// Restore the selected pen before deleting GDI resources.
		pRestoreDC.Call(dc, clip)
		for _, pen := range pens {
			if pen != 0 {
				pDeleteObject.Call(pen)
			}
		}
	}()
	prevX, prevY, prevOK := [3]int{}, [3]int{}, [3]bool{}
	prevCoord := int32(0)
	for _, c := range p.coords {
		x, ok := attributeViewPixelX(p, box, c)
		t := attributeViewSourceRow(r, attributeViewXLocation(r, c), 0)
		if !ok || t == nil || !t.StatisticValid || (p.grid > 0 && float64(c-prevCoord) > p.grid+1e-6) {
			prevOK = [3]bool{}
		}
		prevCoord = c
		if !ok || t == nil || !t.StatisticValid {
			continue
		}
		for i, value := range [3]float64{t.Window.TopMS, t.Window.BottomMS, t.ReferenceMS} {
			if i == 2 && !t.ReferenceOK {
				prevOK[i] = false
				continue
			}
			y := attributeViewPixelY(p, box, value)
			if pens[i] != 0 {
				pSelectObject.Call(dc, pens[i])
				if prevOK[i] {
					drawLine(dc, prevX[i], prevY[i], x, y)
				}
			}
			prevX[i], prevY[i], prevOK[i] = x, y, true
		}
	}
}

func attributePaintWiggle(dc uintptr, r *attributeResult, p attributeViewPlot, box RECT) {
	clip, _, _ := pSaveDC.Call(dc)
	if clip == 0 {
		return
	}
	pIntersectClipRect.Call(dc, uintptr(box.Left), uintptr(box.Top), uintptr(box.Right), uintptr(box.Bottom))
	pen, _, _ := pCreatePen.Call(PS_SOLID, 1, rgbRef(0, 0, 0))
	if pen != 0 {
		pSelectObject.Call(dc, pen)
	}
	defer func() {
		pRestoreDC.Call(dc, clip)
		if pen != 0 {
			pDeleteObject.Call(pen)
		}
	}()
	step := displayPixelDIP(8, displayDPI(compareHwnd))
	ref := attributeColorMapping(r, 0, false).Range.Max
	last := int(box.Left) - step
	if p.x.Reverse {
		last = int(box.Right) + step
	}
	for _, c := range p.coords {
		x, ok := attributeViewPixelX(p, box, c)
		if !ok || absInt(last-x) < step {
			continue
		}
		t := attributeViewSourceRow(r, attributeViewXLocation(r, c), 0)
		if t == nil || t.Clock.IntervalUS <= 0 {
			continue
		}
		last = x
		px, py, valid := 0, 0, false
		for k, amp := range t.Input {
			if !seismicFinite(amp) {
				valid = false
				continue
			}
			ms := float64(t.Clock.OriginUS+int64(t.First+k)*int64(t.Clock.IntervalUS)) / 1000
			y := attributeViewPixelY(p, box, ms)
			q := x + int(math.Round(clampFloat(amp/ref, -2, 2)*float64(step)/2))
			if valid && (py >= int(box.Top) && py < int(box.Bottom) || y >= int(box.Top) && y < int(box.Bottom)) {
				drawLine(dc, px, py, q, y)
			}
			px, py, valid = q, y, true
		}
	}
}

func attributeViewWindowText(window core.Window) string {
	if window.Count <= 0 {
		return ""
	}
	return fmt.Sprintf(" · 窗顶 %s 至窗底 %s ms · %d 有效样点（原道 #%d–%d）", displayNum(window.TopMS), displayNum(window.BottomMS), window.Count, window.First+1, window.Last+1)
}

func attributeViewReport(r *attributeResult, q attributeViewPoint) string {
	return attributeViewReadout(r, q, true)
}

func attributeViewSpatialText(r *attributeResult, t *attributeResultTrace, timeUS int64, detailed bool) string {
	if !r.Spec.Kind.Spatial() {
		return ""
	}
	confidence, count, available := t.spatialQualityAt(timeUS)
	if !available || count <= 0 {
		return " · 无有效邻域"
	}
	s := fmt.Sprintf(" · %d 道邻域", count)
	if seismicFinite(confidence) {
		s += " / 可信度 " + d.FormatCompactNumber(confidence)
	}
	if detailed && r.SpacingDescription != "" {
		s += " · " + r.SpacingDescription
	}
	return s
}

func attributeViewReadout(r *attributeResult, q attributeViewPoint, detailed bool) string {
	if !q.valid {
		return "属性对比：当前位置无有效地震道"
	}
	place := fmt.Sprintf("IL %d / XL %d", q.location.IL, q.location.XL)
	if r.TraceOrder {
		place = fmt.Sprintf("物理道 %d", q.coord)
	}
	t := attributeViewSourceRow(r, q.location, 0)
	amp, value, win, ampOK, valueOK := t.sampleAt(q.us)
	if t != nil && attributeViewGuided(r) {
		value, valueOK, win = t.Statistic, t.StatisticValid, t.Window
	}
	read := func(v float64, ok bool) string {
		if ok {
			return d.FormatCompactNumber(v)
		}
		return "无有效数据"
	}
	windowText := func(w core.Window) string {
		if detailed || w.Count <= 0 {
			return attributeViewWindowText(w)
		}
		return fmt.Sprintf(" · 窗 %s–%s ms / %d 点", d.FormatCompactNumber(w.TopMS), d.FormatCompactNumber(w.BottomMS), w.Count)
	}
	unit := attributeViewUnit(r)
	if r.Paired {
		b := attributeViewSourceRow(r, q.location, 1)
		ampB, attrB, winB, ampBOK, attrBOK := b.sampleAt(q.us)
		if b != nil && attributeViewGuided(r) {
			attrB, attrBOK, winB = b.Statistic, b.StatisticValid, b.Window
		}
		if q.panel >= 0 && q.panel < len(attributeView.plots) && attributeView.plots[q.panel].component == 3 || t == nil {
			win = winB
		}
		delta, comparable := r.differenceAt(q.location, q.us)
		if unit == r.unitFor(1) {
			return fmt.Sprintf("%s · %s ms · 输入振幅 A %s / B %s · 属性 A %s / B %s / 差 %s %s%s%s",
				place, displayNum(float64(q.us)/1000), read(amp, ampOK), read(ampB, ampBOK), read(value, valueOK),
				read(attrB, attrBOK), read(delta, comparable), unit, windowText(win), attributeViewSpatialText(r, t, q.us, detailed))
		}
		return fmt.Sprintf("%s · %s ms · 输入振幅 A %s / B %s · 属性 A %s %s / B %s %s / 差 %s%s%s",
			place, displayNum(float64(q.us)/1000), read(amp, ampOK), read(ampB, ampBOK), read(value, valueOK), unit, read(attrB, attrBOK), r.unitFor(1),
			read(delta, comparable), windowText(win), attributeViewSpatialText(r, t, q.us, detailed))
	}
	if attributeViewGuided(r) {
		return fmt.Sprintf("%s · %s %s %s%s%s", place, attributeViewKindName(r.Spec.Kind), read(value, valueOK), unit, windowText(win), attributeViewSpatialText(r, t, q.us, detailed))
	}
	ampLabel := "输入振幅"
	if !detailed {
		ampLabel = "输入"
	}
	return fmt.Sprintf("%s · %s ms · %s %s · %s %s %s%s%s", place, displayNum(float64(q.us)/1000), ampLabel, read(amp, ampOK), attributeViewKindName(r.Spec.Kind), read(value, valueOK), unit, windowText(win), attributeViewSpatialText(r, t, q.us, detailed))
}

func attributeViewMouseMoved(x, y int) {
	r := attributeCurrentResult()
	if r == nil || !attributeViewIsOpen() {
		return
	}
	panel := attributeViewPanelAt(x, y)
	q := attributeViewPoint{}
	if panel >= 0 {
		q = attributeViewPointAt(r, panel, x, y)
	}
	if q != attributeView.hover {
		old := attributeView.hover
		attributeView.hover = q
		attributeViewInvalidatePoint(r, old)
		attributeViewInvalidatePoint(r, q)
	}
	now := time.Now()
	if now.Sub(attributeView.lastReadout) > 40*time.Millisecond {
		if attributeView.pin.valid {
			q = attributeView.pin
		}
		setText(cc.coordinates, attributeViewReadout(r, q, false))
		attributeView.lastReadout = now
	}
}

func attributeViewPointPixel(r *attributeResult, panel int, q attributeViewPoint) (int, int, bool) {
	p := attributeView.plots[panel]
	rc := p.box
	x, y, ok := 0, 0, false
	if !q.valid {
		return x, y, false
	}
	if p.mapPlot {
		x, ok = attributeViewPixelX(p, rc, q.location.XL)
		y = attributeViewPixelY(p, rc, float64(q.location.IL))
	} else {
		if !r.TraceOrder && (compareMode == 0 && q.location.IL != compareLineCoord || compareMode == 1 && q.location.XL != compareLineCoord) {
			return 0, 0, false
		}
		coord := q.location.XL
		if compareMode == 1 && !r.TraceOrder {
			coord = q.location.IL
		}
		x, ok = attributeViewPixelX(p, rc, coord)
		if p.curve {
			v, okAttr := attributeStatisticAt(r, q.location, p.component)
			y = attributeViewPixelY(p, rc, v)
			ok = ok && okAttr
		} else {
			y = attributeViewPixelY(p, rc, float64(q.us)/1000)
		}
	}
	return x, y, ok && comparePointInRect(x, y, rc)
}

func attributeViewInvalidatePoint(r *attributeResult, q attributeViewPoint) {
	if !compareCrosshairOn || !q.valid {
		return
	}
	for _, i := range attributeViewPanels() {
		if x, y, ok := attributeViewPointPixel(r, i, q); ok {
			v, h := attributeView.plots[i].box, attributeView.plots[i].box
			v.Left, v.Right = int32(x-2), int32(x+3)
			h.Top, h.Bottom = int32(y-2), int32(y+3)
			pInvalidateRect.Call(compareHwnd, uintptr(unsafe.Pointer(&v)), 0)
			pInvalidateRect.Call(compareHwnd, uintptr(unsafe.Pointer(&h)), 0)
		}
	}
}

func attributePaintViewCrosshair(dc uintptr) bool {
	if !attributeViewIsOpen() {
		return false
	}
	r := attributeCurrentResult()
	if r == nil || !compareCrosshairOn {
		return true
	}
	var q = attributeView.hover
	ink := rgbRef(247, 195, 51)
	if attributeView.pin.valid {
		q = attributeView.pin
		ink = rgbRef(29, 177, 226)
	}
	for _, i := range attributeViewPanels() {
		if x, y, ok := attributeViewPointPixel(r, i, q); ok {
			p := attributeView.plots[i]
			b := p.box
			drawHomeLine(dc, x, int(b.Top), x, int(b.Bottom)-1, ink, 1)
			drawHomeLine(dc, int(b.Left), y, int(b.Right)-1, y, ink, 1)
			if !p.mapPlot && !p.curve && attributeViewGuided(r) && attributeView.pin.valid {
				if t := r.rowAt(0, q.location); t != nil && t.StatisticValid {
					y0, y1 := attributeViewPixelY(p, b, t.Window.TopMS), attributeViewPixelY(p, b, t.Window.BottomMS)
					y0, y1 = max(int(b.Top), min(y0, y1)), min(int(b.Bottom)-1, max(y0, y1))
					if y1 >= y0 {
						drawHomeLine(dc, x, y0, x, y1, rgbRef(14, 170, 225), 3)
					}
				}
			}
		}
	}
	return true
}

func attributeViewClearPin() bool {
	if !attributeViewIsOpen() || !attributeView.pin.valid {
		return false
	}
	attributeView.pin = attributeViewPoint{}
	invalidateCompareOverlayAll()
	return true
}

func attributeViewPick(x, y int, trace bool) bool {
	if !attributeViewIsOpen() {
		return false
	}
	r := attributeCurrentResult()
	panel := attributeViewPanelAt(x, y)
	if r == nil || panel < 0 {
		return false
	}
	q := attributeViewPointAt(r, panel, x, y)
	if !q.valid {
		setText(cc.coordinates, attributeViewReadout(r, q, false))
		return true
	}
	attributeView.pin = q
	volumeAttributeFollowProfile(r, q)
	setText(cc.coordinates, attributeViewReadout(r, q, false))
	if attributeView.plots[panel].mapPlot && compareTD != nil {
		line := q.location.IL
		if compareMode == 1 {
			line = q.location.XL
		}
		if compareLineCoord != line {
			lines := compareNavigationLines(compareTD, compareMode)
			if i, ok := compareLineRank(lines, line); ok {
				startLoadComparePosition(i)
			}
		}
	}
	invalidateCompareOverlayAll()
	if trace {
		attributeOpenTrace(r, q)
	}
	return true
}

func attributeViewMapClick(x, y int) bool {
	panel := attributeViewPanelAt(x, y)
	return panel >= 0 && attributeView.plots[panel].mapPlot && attributeViewPick(x, y, false)
}

func attributeViewMapWheel(owner, wp, lp uintptr) bool {
	if !attributeViewIsOpen() {
		return false
	}
	pos := POINT{X: int32(int16(lp)), Y: int32(int16(lp >> 16))}
	pScreenToClient.Call(owner, uintptr(unsafe.Pointer(&pos)))
	i := attributeViewPanelAt(int(pos.X), int(pos.Y))
	if i < 0 || !attributeView.plots[i].mapPlot {
		return false
	}
	p := attributeView.plots[i]
	x, y, ok := p.xy(int(pos.X), int(pos.Y))
	if ok {
		delta := int16(wp >> 16)
		factor := math.Pow(.8, float64(delta)/120)
		attributeView.mapX = profileZoomRange(p.x.Data, p.x.View, p.x.View.At(x), factor, 1)
		attributeView.mapY = profileZoomRange(p.y.Data, p.y.View, p.y.View.At(y), factor, 1)
		invalidateCompareBase()
	}
	return true
}

type traceAttributePresentation struct {
	Title, Unit string
	ResultID    string
	Picked      attributeViewPoint
	Component   int
	Direction   int
	Kind        core.Kind
	StartUS     int64
	IntervalUS  int
	Values      []float64
	Mask        []bool
	Window      core.Window
	Statistic   float64
	HasValue    bool
	MarkerUS    int64
}

func attributeMapTraceIndices(clock segy.TraceSampleClock, visible d.Range, gate core.Window) (first, last int) {
	first, last = 0, clock.SampleCount-1
	if !visible.Valid() {
		return first, last
	}
	if gate.Count > 0 {
		visible.Min = min(visible.Min, gate.TopMS)
		visible.Max = max(visible.Max, gate.BottomMS)
	}
	if a, b, ok := segy.ExportTimeIndices(visible.Min*1000, visible.Max*1000, clock.OriginUS, clock.IntervalUS, clock.SampleCount); ok {
		return a, b
	}
	return first, last
}

func attributeOpenTrace(r *attributeResult, q attributeViewPoint) {
	attributeOpenTraceForComponent(r, q, attributeView.plots[q.panel].component)
}

func attributeOpenTraceForComponent(r *attributeResult, q attributeViewPoint, component int) {
	selection, ok := attributeTraceSelection(r, q, component, compareMode, attributeView.plots[0].y.View)
	if !ok {
		setText(cc.status, "单道分析：属性在该真实道没有有效源数据")
		return
	}
	traceAnalysisWindow = traceAnalysisScope{mode: traceAnalysisFollow}
	traceAnalysisPage = 2
	showTraceAnalysisSelection(selection)
}

func attributeTraceSelection(r *attributeResult, q attributeViewPoint, component, direction int, visibleTime d.Range) (traceAnalysisSelection, bool) {
	side := boolToInt(r.Paired && component == 3)
	row := attributeViewSourceRow(r, q.location, side)
	if row == nil || row.Clock.IntervalUS <= 0 || row.Clock.SampleCount <= 0 {
		return traceAnalysisSelection{}, false
	}
	_, _, window, _, _ := row.sampleAt(q.us)
	if attributeViewGuided(r) {
		window = row.Window
	}
	first, last := row.First, row.First+len(row.Input)-1
	if len(row.Input) == 0 {
		// A whole-map result stores one scalar/window per off-screen trace,
		// not an entire volume. Read the selected trace at the time zoom of
		// the input panel, including the full gate when it straddles an edge.
		first, last = attributeMapTraceIndices(row.Clock, visibleTime, window)
	}
	firstUS := row.Clock.OriginUS + int64(first)*int64(row.Clock.IntervalUS)
	lastUS := row.Clock.OriginUS + int64(last)*int64(row.Clock.IntervalUS)
	marker := int((q.us - row.Clock.OriginUS) / int64(row.Clock.IntervalUS))
	source := r.Sources[side]
	// A single-source result always uses row slot zero, independently of
	// whether its input was A, the loaded/generated B, or a formal result.
	role := "A"
	switch source.Panel {
	case 1:
		role = "B"
	case -1:
		role = "正式结果"
	}
	target := traceAnalysisTarget{Role: role, Path: source.Path, Trace: row.Trace, SampleStart: first, SampleEnd: last,
		MarkerSample: marker, Inline: row.Location.IL, Crossline: row.Location.XL, HasGeometry: !r.TraceOrder,
		FrozenSamples: row.Input, PhysicalWindow: true, FirstUS: firstUS, LastUS: lastUS}
	attr := &traceAttributePresentation{Title: attributeViewTitle(r), Unit: r.unitFor(side), ResultID: r.ID, Picked: q, Component: component, Direction: direction, Kind: r.Spec.Kind, StartUS: firstUS,
		IntervalUS: row.Clock.IntervalUS, Values: row.Values, Mask: row.Valid, Window: window, Statistic: row.Statistic, HasValue: row.StatisticValid, MarkerUS: q.us}
	if r.Paired && component == 4 {
		attr.Title = "A−B · " + attr.Title
		if attributeViewGuided(r) {
			attr.Statistic, attr.HasValue = r.differenceAt(q.location, q.us)
		} else {
			attr.Values, attr.Mask = make([]float64, len(row.Values)), make([]bool, len(row.Values))
			for i := range attr.Values {
				attr.Values[i], attr.Mask[i] = r.differenceAt(q.location, firstUS+int64(i)*int64(row.Clock.IntervalUS))
			}
		}
	}
	return traceAnalysisSelection{Targets: []traceAnalysisTarget{target}, Attribute: attr,
		Context: "输入 · " + source.Label + " · " + attributeViewReport(r, q)}, true
}

func changeAttributeTrace(nav *traceAttributePresentation, delta int64, fromEdit bool) {
	r := attributeCurrentResult()
	if r == nil || r.ID != nav.ResultID || nav.Direction != compareMode {
		traceScientificStyle.status = "属性结果或方向已更换，请从属性图重新选道。"
		traceScientificRepaint()
		return
	}
	q := nav.Picked
	side := boolToInt(r.Paired && nav.Component == 3)
	line := q.location.IL
	if nav.Direction == 1 {
		line = q.location.XL
	}
	target := int64(-1)
	if fromEdit {
		n, err := strconv.ParseInt(strings.TrimSpace(getText(traceAnalysisUI.number)), 10, 64)
		if err == nil && n > 0 {
			target = n - 1
		}
	}
	var chosen *attributeResultTrace
	var coordinate int32
	for i := range r.Rows[side] {
		t := &r.Rows[side][i]
		if !r.TraceOrder && (nav.Direction == 0 && t.Location.IL != line || nav.Direction == 1 && t.Location.XL != line) || r.rowAt(side, t.Location) == nil {
			continue
		}
		at := t.Location.XL
		if nav.Direction == 1 && !r.TraceOrder {
			at = t.Location.IL
		}
		if fromEdit && t.Trace == target || !fromEdit && (delta < 0 && at < q.coord && (chosen == nil || at > coordinate) || delta > 0 && at > q.coord && (chosen == nil || at < coordinate)) {
			chosen, coordinate = t, at
		}
	}
	if chosen == nil {
		traceScientificStyle.status = "该物理道没有当前线的同一属性结果；保留上一次选道。"
		traceScientificRepaint()
		return
	}
	y := attributeViewTimeAt(chosen, q.us)
	if attributeViewGuided(r) && chosen.StatisticValid {
		y = attributeViewTimeAt(chosen, int64(math.Round(500*(chosen.Window.TopMS+chosen.Window.BottomMS))))
	}
	q.location, q.coord, q.us = chosen.Location, coordinate, y
	attributeOpenTraceForComponent(r, q, nav.Component)
}
