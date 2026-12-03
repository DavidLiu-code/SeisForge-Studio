//go:build windows

package main

import (
	"fmt"
	"math"
	"sort"
	"time"
	"unsafe"

	displaycore "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
)

type profileZoomAxes uint8

const (
	profileZoomBoth profileZoomAxes = iota
	profileZoomHorizontal
	profileZoomVertical
	profileHistoryLimit = 32
)

type profileViewRecord struct {
	path   string
	line   int32
	window compareViewSnapshot
}

type profileViewHistory struct{ records []profileViewRecord }

func (h *profileViewHistory) push(record profileViewRecord) {
	if len(h.records) != 0 && h.records[len(h.records)-1] == record {
		return
	}
	if len(h.records) >= profileHistoryLimit {
		copy(h.records, h.records[1:])
		h.records = h.records[:profileHistoryLimit-1]
	}
	h.records = append(h.records, record)
}

func (h *profileViewHistory) previous(current profileViewRecord) (profileViewRecord, bool) {
	for i := len(h.records) - 1; i >= 0; i-- {
		r := h.records[i]
		if r.path == current.path && r.window.mode == current.window.mode && r != current {
			h.records = h.records[:i]
			return r, true
		}
	}
	return profileViewRecord{}, false
}

type profileFavoriteScale struct {
	xSpan, ySpan float64 // horizontal distance (when enabled) or trace slots; Y in ms
	distance     bool
	valid        bool
}

var (
	profileHistory   profileViewHistory
	profileZoomMode  profileZoomAxes
	profileFavorites [2]profileFavoriteScale
	profileDragging  *profilePanGesture
	profilePanEnd    displayAxisDragCompletion
	profilePanTiming profilePanTelemetry
	profileSpatial   profileSpatialLine
)

func profileCurrentView() (profileViewRecord, bool) {
	s, ok := currentCompareViewSnapshot()
	return profileViewRecord{path: compareAPath, line: compareLineCoord, window: s}, ok &&
		compareAPath != "" && compareMode >= 0 && compareMode < 2 && compareTD != nil && compareTD.fa != nil &&
		s.lineXMax >= s.lineXMin && s.sampleEnd >= s.sampleStart
}

func profileRememberView() {
	if r, ok := profileCurrentView(); ok {
		profileHistory.push(r)
	}
}

func profileNavigationReset() {
	profileCancelPan(true)
	profileHistory = profileViewHistory{}
	profilePanEnd = displayAxisDragCompletion{}
	profilePanTiming = profilePanTelemetry{}
	profileSpatial = profileSpatialLine{}
}

func profileRestorePreviousView() bool {
	r, ok := profileCurrentView()
	if !ok {
		return false
	}
	if previous, ok := profileHistory.previous(r); ok {
		if previous.line != compareLineCoord {
			compareLineCoord = previous.line
			resetCompareLineBounds()
			configureCompareModeSlider()
		}
		if applyCompareViewSnapshot(previous.window) {
			profileSetNavigationStatus("已恢复上一个剖面视窗。")
			return true
		}
	}
	profileSetNavigationStatus("当前剖面没有上一条视窗历史。")
	return false
}

// A clamp slides the requested span at an edge; unlike independent endpoint
// clamps it cannot accidentally turn a pan into a zoom.
func profilePlaceSpan(data displaycore.Range, left, span float64) displaycore.Range {
	if !data.Valid() || !seismicFinite(left) || !seismicFinite(span) || span <= 0 {
		return data
	}
	if span >= data.Max-data.Min {
		return data
	}
	left = clampFloat(left, data.Min, data.Max-span)
	return displaycore.Range{Min: left, Max: left + span}
}

func profileZoomRange(data, view displaycore.Range, anchor, factor, minSpan float64) displaycore.Range {
	if !view.Valid() || !data.Valid() || !seismicFinite(anchor) || !seismicFinite(factor) || factor <= 0 {
		return view
	}
	span := view.Max - view.Min
	newSpan := math.Min(data.Max-data.Min, math.Max(minSpan, span*factor))
	anchor = clampFloat(anchor, view.Min, view.Max)
	return profilePlaceSpan(data, anchor-(anchor-view.Min)*newSpan/span, newSpan)
}

type profileProjection struct {
	view               profileViewRecord
	x, y, dataX, dataY displaycore.Range
	distance           *displaycore.DistanceReference
	coords             []int32
	dtMS, minSpanX     float64
}

type profileSpatialLine struct {
	geometry          *segy.GeometryIndex
	mode              int
	line              int32
	first, last, step int64
	coords            []int32
}

func profileLineNavigationCoords(d *compareTimeData, mode int, line int32) []int32 {
	first, last, step := compareTraceRangeForGeometry(d.fa)
	if last < first {
		return nil
	}
	k := &profileSpatial
	if k.geometry == d.ga && k.mode == mode && k.line == line && k.first == first && k.last == last && k.step == step {
		return k.coords
	}
	traces, coords, _, err := d.ga.LineTraceNumbers(mode, line)
	if err != nil {
		return nil
	}
	_, coords = filterPhysicalTraceRange(traces, coords, first, last, step)
	*k = profileSpatialLine{geometry: d.ga, mode: mode, line: line, first: first, last: last, step: step, coords: coords}
	return coords
}

func profileReadProjection() (p profileProjection, ok bool) {
	record, ok := profileCurrentView()
	if !ok || compareTD.ga == nil {
		return p, false
	}
	coords := profileLineNavigationCoords(compareTD, compareMode, compareLineCoord)
	if len(coords) == 0 {
		return p, false
	}
	p = profileProjection{view: record, coords: coords, minSpanX: 1, dtMS: float64(compareTD.fa.Info.SampleIntervalUS) / 1000}
	p.distance = displayDistanceReference(compareHwnd)
	native := displaycore.Range{Min: float64(coords[0]), Max: float64(coords[len(coords)-1])}
	if p.distance != nil {
		p.dataX, ok = displayDistanceRange(p.distance, native)
		if !ok {
			p.distance = nil
		} else {
			p.minSpanX = p.distance.GridSpacingM()
			if p.minSpanX <= 0 {
				p.minSpanX = (p.dataX.Max - p.dataX.Min) / float64(max(1, len(coords)-1))
			}
		}
	}
	if p.distance == nil {
		p.dataX = displaycore.Range{Min: 0, Max: float64(len(coords) - 1)}
	}
	a, b := clampFloat(record.window.lineXMin, native.Min, native.Max), clampFloat(record.window.lineXMax, native.Min, native.Max)
	p.x.Min, _ = p.axisX(a)
	p.x.Max, _ = p.axisX(b)
	p.y = displaycore.Range{Min: float64(record.window.sampleStart), Max: float64(record.window.sampleEnd)}
	p.dataY = displaycore.Range{Min: float64(max(0, compareOriginSampleStart)), Max: float64(compareTD.fa.Info.SamplesPerTrace - 1)}
	if compareOriginSampleEnd >= int(p.dataY.Min) {
		p.dataY.Max = math.Min(p.dataY.Max, float64(compareOriginSampleEnd))
	}
	return p, p.x.Max >= p.x.Min && p.y.Max >= p.y.Min
}

func (p profileProjection) axisX(native float64) (float64, bool) {
	if p.distance != nil {
		return p.distance.Metres(native)
	}
	if len(p.coords) < 2 {
		return 0, len(p.coords) == 1 && float64(p.coords[0]) == native
	}
	f, ok := seismicAcrossFraction(p.coords, native)
	return f * p.dataX.Max, ok
}

func (p profileProjection) nativeX(v float64) (float64, bool) {
	if p.distance != nil {
		return p.distance.Native(v)
	}
	if len(p.coords) < 2 {
		return 0, false
	}
	return seismicAcrossAt(p.coords, v/p.dataX.Max), true
}

func (p profileProjection) changed(nextX, nextY displaycore.Range) compareViewSnapshot {
	next := p.view.window
	if nextX != p.x && nextX.Valid() {
		a, oka := p.nativeX(nextX.Min)
		b, okb := p.nativeX(nextX.Max)
		if oka && okb && b > a {
			a, b = profileExactCentre(a), profileExactCentre(b)
			// The existing line renderer requires one real trace; a
			// request wholly inside a known missing interval cannot replace
			// the displayed raster with a stale image from another range.
			i := sort.Search(len(p.coords), func(i int) bool { return float64(p.coords[i]) >= a })
			if i < len(p.coords) && float64(p.coords[i]) <= b {
				next.lineXMin, next.lineXMax = a, b
			}
		}
	}
	if nextY != p.y && nextY.Valid() && p.dataY.Valid() {
		span := min(int(math.Round(p.dataY.Max-p.dataY.Min)), max(1, int(math.Round(nextY.Max-nextY.Min))))
		start := clampInt(int(math.Round(nextY.Min)), int(p.dataY.Min), int(p.dataY.Max)-span)
		next.sampleStart, next.sampleEnd = start, start+span
	}
	return next
}

func profileExactCentre(x float64) float64 {
	if n := math.Round(x); math.Abs(x-n) < 1e-8 {
		return n
	}
	return x
}

func profilePanRanges(p profileProjection, xFrac, yFrac float64) (displaycore.Range, displaycore.Range) {
	x, y := p.x, p.y
	if width := x.Max - x.Min; width > 0 && p.dataX.Valid() {
		x = profilePlaceSpan(p.dataX, x.Min-xFrac*width, width)
	}
	if height := y.Max - y.Min; height > 0 && p.dataY.Valid() {
		y = profilePlaceSpan(p.dataY, y.Min-math.Round(yFrac*height), height)
	}
	return x, y
}

func profileSnapshotZoom(p profileProjection, axes profileZoomAxes, x, y, factor float64) compareViewSnapshot {
	nextX, nextY := p.x, p.y
	if axes != profileZoomVertical {
		nextX = profileZoomRange(p.dataX, p.x, x, factor, p.minSpanX)
	}
	if axes != profileZoomHorizontal {
		nextY = profileZoomRange(p.dataY, p.y, y, factor, 1)
	}
	return p.changed(nextX, nextY)
}

func profileBoxRect(panel int) RECT {
	if compareMode == 2 || attributeViewIsOpen() {
		return compareZoomRectForPanel(panel)
	}
	return comparePanelRect(panel)
}

func profileGestureReverse(panel int) (bool, bool) {
	if attributeViewIsOpen() {
		return seismicCompareReverse(0)
	}
	if profileCompareCompositeFrame() != nil {
		return seismicCompareReverse(0)
	}
	return seismicCompareReverse(panel)
}

func profileBoxSnapshot(p profileProjection, axes profileZoomAxes, x0, x1, y0, y1 float64) compareViewSnapshot {
	x, y := p.x, p.y
	if axes != profileZoomVertical && p.x.Valid() {
		a, b := p.x.At(x0), p.x.At(x1)
		if a < b {
			x = profilePlaceSpan(p.dataX, a, max(p.minSpanX, b-a))
		}
	}
	if axes != profileZoomHorizontal && p.y.Valid() {
		a, b := math.Floor(p.y.At(y0)), math.Ceil(p.y.At(y1))
		if a < b {
			y = profilePlaceSpan(p.dataY, a, b-a)
		}
	}
	return p.changed(x, y)
}

func profileWheelZoom(owner, wParam, lParam uintptr) bool {
	if profileDragging != nil || annotationGestureActive() || compareZoomDragging || profileModes.wipeDragging || compareMode == 2 {
		return false
	}
	delta := int16(wParam >> 16)
	if delta == 0 {
		return false
	}
	cursor := POINT{X: int32(int16(lParam)), Y: int32(int16(lParam >> 16))}
	pScreenToClient.Call(owner, uintptr(unsafe.Pointer(&cursor)))
	panel := profileComparePanelAtPixel(int(cursor.X), int(cursor.Y))
	if panel < 0 {
		return false
	}
	projection, ok := profileReadProjection()
	if !ok {
		return false
	}
	plot := comparePanelRect(panel)
	w, h := rectWH(plot)
	if w < 2 || h < 2 {
		return false
	}
	fx := clampFloat(float64(int(cursor.X)-int(plot.Left))/float64(w-1), 0, 1)
	fy := clampFloat(float64(int(cursor.Y)-int(plot.Top))/float64(h-1), 0, 1)
	rx, ry := profileGestureReverse(panel)
	if rx {
		fx = 1 - fx
	}
	if ry {
		fy = 1 - fy
	}
	axes := profileZoomMode
	switch wParam & 0x000c { // Shift: horizontal, Ctrl: vertical; both: both axes
	case 0x0004:
		axes = profileZoomHorizontal
	case 0x0008:
		axes = profileZoomVertical
	case 0x000c:
		axes = profileZoomBoth
	}
	next := profileSnapshotZoom(projection, axes, projection.x.At(fx), projection.y.At(fy), math.Pow(0.8, float64(delta)/120))
	if next != projection.view.window && applyCompareViewSnapshot(next) {
		profileHistory.push(projection.view)
	}
	return true
}

func profileSetNavigationStatus(text string) {
	if cc.status != 0 {
		setText(cc.status, text)
	}
}

func profileSavePreferredView() bool {
	p, ok := profileReadProjection()
	if !ok || p.dtMS <= 0 || !p.y.Valid() || !p.x.Valid() {
		profileSetNavigationStatus("至少需要横、纵各两个坐标点才能保存常用比例。")
		return false
	}
	profileFavorites[p.view.window.mode] = profileFavoriteScale{p.x.Max - p.x.Min, (p.y.Max - p.y.Min) * p.dtMS, p.distance != nil, true}
	profileSetNavigationStatus("已保存当前横纵跨度为本方向的常用比例。")
	return true
}

func profileRestorePreferredView() bool {
	p, ok := profileReadProjection()
	if !ok || p.dtMS <= 0 {
		return false
	}
	favorite := profileFavorites[p.view.window.mode]
	if !favorite.valid || favorite.distance != (p.distance != nil) {
		profileSetNavigationStatus("请在当前方向及横坐标模式下先保存常用比例。")
		return false
	}
	anchorX, anchorY := p.x.At(.5), p.y.At(.5)
	if compareCrosshairValid {
		if a, ok := p.axisX(compareCrosshairWorldX); ok && a >= p.x.Min && a <= p.x.Max {
			anchorX = a
		}
		if a := compareCrosshairWorldY; a >= p.y.Min && a <= p.y.Max {
			anchorY = a
		}
	}
	if pin, set := profilePins[compareHwnd]; set && profilePinIdentity[compareHwnd] == profileSourceName(compareHwnd) &&
		pin.Mode == p.view.window.mode && pin.Line == p.view.line {
		x := float64(pin.Trace + 1)
		if pin.Geometry {
			x = float64(pin.XL)
			if pin.Mode == 1 {
				x = float64(pin.IL)
			}
		}
		y := (float64(pin.TimeUS)/1000 - seismicCompareTimeMS(0, 0)) / p.dtMS
		if a, ok := p.axisX(x); ok && a >= p.x.Min && a <= p.x.Max && y >= p.y.Min && y <= p.y.Max {
			anchorX, anchorY = a, y
		}
	}
	x := profilePlaceSpan(p.dataX, anchorX-favorite.xSpan/2, favorite.xSpan)
	ySpan := max(1, favorite.ySpan/p.dtMS)
	y := profilePlaceSpan(p.dataY, anchorY-ySpan/2, ySpan)
	if next := p.changed(x, y); next != p.view.window && applyCompareViewSnapshot(next) {
		profileHistory.push(p.view)
	}
	profileSetNavigationStatus("已在当前观察点恢复常用横纵比例。")
	return true
}

type profilePanGesture struct {
	owner                    uintptr
	panel, x0, y0, threshold int
	plot                     RECT
	projection               profileProjection
	candidate                compareViewSnapshot
	fx, fy                   float64 // shift as fraction of original viewport, canonical direction
	rx, ry, active           bool
}

type profilePanTelemetry struct {
	frames    int
	intervals int
	max, sum  time.Duration
	last      time.Time
	released  time.Time
	sharp     time.Duration
}

func profileBeginPan(owner uintptr, panel, x, y int) bool {
	if compareTool != poststackToolIdle || profileDragging != nil {
		return false
	}
	p, ok := profileReadProjection()
	plot := comparePanelRect(panel)
	w, h := rectWH(plot)
	if !ok || w < 2 || h < 2 || !comparePointInRect(x, y, plot) {
		return false
	}
	// Avoid latching a pan if both dimensions are already at full extent.
	if p.x.Max-p.x.Min >= p.dataX.Max-p.dataX.Min && p.y.Max-p.y.Min >= p.dataY.Max-p.dataY.Min {
		return false
	}
	rx, ry := profileGestureReverse(panel)
	profilePanEnd = displayAxisDragCompletion{}
	profileDragging = &profilePanGesture{owner: owner, panel: panel, x0: x, y0: y,
		threshold: max(2, displayPixelDIP(4, displayDPI(owner))), plot: plot,
		projection: p, candidate: p.view.window, rx: rx, ry: ry}
	profilePanTiming = profilePanTelemetry{}
	pSetCapture.Call(owner)
	setPoststackCompareToolCursor(owner)
	return true
}

func profileMovePan(x, y int) bool {
	g := profileDragging
	if g == nil {
		return false
	}
	if current, ok := profileCurrentView(); !ok || current != g.projection.view || comparePanelRect(g.panel) != g.plot {
		profileCancelPan(true)
		return true
	}
	dx, dy := x-g.x0, y-g.y0
	if !g.active && max(absInt(dx), absInt(dy)) < g.threshold {
		return true
	}
	g.active = true
	if g.rx {
		dx = -dx
	}
	if g.ry {
		dy = -dy
	}
	w, h := rectWH(g.plot)
	p := g.projection
	nextX, nextY := profilePanRanges(p, float64(dx)/float64(w-1), float64(dy)/float64(h-1))
	g.candidate = p.changed(nextX, nextY)
	// Paint the horizontal result of the clamp and the snapped vertical
	// shift, not an impossible pointer displacement outside the survey.
	if p.x.Valid() {
		if a, ok := p.axisX(g.candidate.lineXMin); ok {
			g.fx = (p.x.Min - a) / (p.x.Max - p.x.Min)
		}
	}
	if p.y.Valid() {
		g.fy = float64(p.view.window.sampleStart-g.candidate.sampleStart) / (p.y.Max - p.y.Min)
	}
	invalidateCompareOverlayAll()
	return true
}

func profileCancelPan(release bool) bool {
	g := profileDragging
	if g == nil {
		return false
	}
	profileDragging = nil
	if release {
		if captured, _, _ := displayGetCapture.Call(); captured == g.owner {
			pReleaseCapture.Call()
		}
	}
	if g.active {
		invalidateCompareOverlayAll()
	}
	return true
}

func profileEndPan(x, y int) bool {
	if profileDragging == nil {
		return false
	}
	profileMovePan(x, y)
	g := profileDragging
	profileCancelPan(true)
	if g == nil || !g.active {
		return true
	}
	ms, _, _ := displayGetDoubleClickTime.Call()
	profilePanEnd = displayAxisDragCompletion{x: x, y: y, until: time.Now().Add(time.Duration(ms) * time.Millisecond)}
	if g.candidate != g.projection.view.window {
		profilePanTiming.released = time.Now()
		if applyCompareViewSnapshot(g.candidate) {
			profileHistory.push(g.projection.view)
		}
	}
	return true
}

func profilePanSuppressDoubleClick(owner uintptr, x, y int) bool {
	end := profilePanEnd
	profilePanEnd = displayAxisDragCompletion{}
	tolerance := max(2, displayPixelDIP(4, displayDPI(owner)))
	return time.Now().Before(end.until) && absInt(x-end.x) <= tolerance && absInt(y-end.y) <= tolerance
}

func profileBlitPanLayer(dc, source, white uintptr, r RECT, dx, dy int32) {
	pFillRect.Call(dc, uintptr(unsafe.Pointer(&r)), white)
	l, top := max(r.Left, r.Left+dx), max(r.Top, r.Top+dy)
	right, bottom := min(r.Right, r.Right+dx), min(r.Bottom, r.Bottom+dy)
	if right > l && bottom > top {
		pBitBlt.Call(dc, uintptr(l), uintptr(top), uintptr(right-l), uintptr(bottom-top), source, uintptr(l-dx), uintptr(top-dy), SRCCOPY)
	}
}

// Move only the cached diagram pixels during a gesture. No Reader, filter or
// algorithm is called here. Labels are updated on release with the real view.
func profilePaintPanPreview(dc uintptr) bool {
	g := profileDragging
	if g == nil || !g.active || compareBaseDC == 0 {
		return false
	}
	white, _, _ := pGetStockObject.Call(WHITE_BRUSH)
	for _, panel := range profileCompareVisiblePanels() {
		r := comparePanelRect(panel)
		w, h := rectWH(r)
		if w < 1 || h < 1 {
			continue
		}
		fx, fy := g.fx, g.fy
		rx, ry := profileGestureReverse(panel)
		if rx {
			fx = -fx
		}
		if ry {
			fy = -fy
		}
		dx, dy := int32(math.Round(fx*float64(w-1))), int32(math.Round(fy*float64(h-1)))
		profileBlitPanLayer(dc, compareBaseDC, white, r, dx, dy)
	}
	now := time.Now()
	if !profilePanTiming.last.IsZero() {
		interval := now.Sub(profilePanTiming.last)
		profilePanTiming.sum += interval
		profilePanTiming.max = max(profilePanTiming.max, interval)
		profilePanTiming.intervals++
	}
	profilePanTiming.last = now
	profilePanTiming.frames++
	return true
}

func profileNotePanRendered() {
	if !profilePanTiming.released.IsZero() && !viewFilterIsPending() {
		profilePanTiming.sharp = time.Since(profilePanTiming.released)
		profilePanTiming.released = time.Time{}
	}
}

func profileShowPanTiming() {
	t := profilePanTiming
	if t.frames == 0 {
		profileSetNavigationStatus("还没有可统计的拖动预览帧。")
		return
	}
	mean := t.sum / time.Duration(max(1, t.intervals))
	text := fmt.Sprintf("上次拖动：%d 帧，帧间隔平均 %s / 最大 %s", t.frames, mean.Round(time.Millisecond), t.max.Round(time.Millisecond))
	if t.sharp > 0 {
		text += fmt.Sprintf("；松手至清晰图 %s", t.sharp.Round(time.Millisecond))
	}
	profileSetNavigationStatus(text)
}

func showProfileNavigationMenu(owner, control, lParam uintptr) bool {
	zoom := control != 0 && control == cc.zoom
	reset := control != 0 && (control == cc.origin || control == cc.refresh)
	if compareAPath == "" || compareMode == 2 || !zoom && !reset {
		return false
	}
	menu, _, _ := displayCreatePopup.Call()
	if menu == 0 {
		return false
	}
	defer displayDestroyMenu.Call(menu)
	add := func(id int, label string, flags uintptr) {
		displayAppendMenu.Call(menu, flags, uintptr(id), uintptr(unsafe.Pointer(u16(label))))
	}
	if zoom {
		for i, label := range []string{"双轴缩放", "仅横轴缩放（Shift+滚轮）", "仅纵轴缩放（Ctrl+滚轮）"} {
			var flags uintptr
			if profileZoomAxes(i) == profileZoomMode {
				flags = 8 // MF_CHECKED
			}
			add(1+i, label, flags)
		}
	} else {
		add(1, "全图", 0)
		add(2, "上一个视图", 0)
		add(3, "我的常用比例", 0)
		add(4, "保存当前为常用比例", 0)
		add(5, "上次拖动性能", 0)
	}
	p := POINT{X: int32(int16(lParam)), Y: int32(int16(lParam >> 16))}
	if uint32(lParam) == 0xffffffff {
		if ok, _, _ := pGetCursorPos.Call(uintptr(unsafe.Pointer(&p))); ok == 0 {
			return false
		}
	}
	command, _, _ := displayTrackPopup.Call(menu, 0x102, uintptr(p.X), uintptr(p.Y), 0, owner, 0)
	if zoom {
		if command >= 1 && command <= 3 {
			profileZoomMode = profileZoomAxes(command - 1)
			profileSetNavigationStatus([]string{"双轴缩放", "仅横轴缩放", "仅纵轴缩放"}[profileZoomMode] + "：滚轮以光标为锚，Shift+左拖临时框选。")
		}
		return true
	}
	switch command {
	case 1:
		pSendMessageW.Call(owner, WM_COMMAND, IDCMP_REFRESH, 0)
	case 2:
		profileRestorePreviousView()
	case 3:
		profileRestorePreferredView()
	case 4:
		profileSavePreferredView()
	case 5:
		profileShowPanTiming()
	}
	return true
}
