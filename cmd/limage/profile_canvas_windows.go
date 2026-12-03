//go:build windows

package main

import (
	"context"
	"fmt"
	"math"
	"sort"
	"sync"

	d "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
)

const profileCanvasReady = 0x807c

type profileCanvasStyle struct {
	fixed               bool
	density, speed, amp float64
}

var profileCanvasStyles = map[uintptr]profileCanvasStyle{}

type profileCanvasSource struct {
	owner              uintptr
	a, b               string
	dataset, geometry  int64
	versionA, versionB uint64
	line               int32
	mode               int
	filters            [2]SideFilterState
}
type profileCanvasResult struct {
	serial uintptr
	source profileCanvasSource
	frame  *viewFilterSnapshot
	err    error
}

var profileCanvasPending struct {
	sync.Mutex
	result *profileCanvasResult
}
var profileCanvas struct {
	source             profileCanvasSource
	owner              uintptr
	serial             uintptr
	cancel             context.CancelFunc
	frame              *viewFilterSnapshot
	err                error
	anchor             [3][2]float64 // logical leading cell, invariant under DPI and scale changes
	linked             bool
	activePanel        int
	hoverPanel         int
	scrollPaintPending bool
	plots              [3]profileCanvasPlot
	raster             [3]profileCanvasRaster
	initialX, initialY float64
	initialized        bool
	grid               profileCanvasGrid
}

func profileGetDisplaySizing(owner uintptr) (fixed bool, tracesCM, cmSec, ampPercent float64) {
	s, ok := profileCanvasStyles[owner]
	if !ok {
		return false, 3, 16, 100
	}
	return s.fixed, s.density, s.speed, s.amp
}

func profileApplyDisplayAmplitude(owner uintptr, ampPercent float64) error {
	if !seismicFinite(ampPercent) || ampPercent <= 0 || ampPercent > 10000 {
		return fmt.Errorf("振幅必须大于 0%%，且不能超过 10000%%")
	}
	f, x, y, _ := profileGetDisplaySizing(owner)
	profileCanvasStyles[owner] = profileCanvasStyle{f, x, y, ampPercent}
	if owner == compareHwnd {
		invalidateCompareBase()
	} else if owner != 0 {
		pInvalidateRect.Call(owner, 0, 0)
	}
	return nil
}

func profileClearFixedDisplaySizing(owner uintptr) {
	f, x, y, amp := profileGetDisplaySizing(owner)
	if !f {
		return
	}
	profileCanvasStyles[owner] = profileCanvasStyle{false, x, y, amp}
	if owner == profileCanvas.owner {
		profileResetPhysicalCanvas()
	}
	if owner == compareHwnd {
		profileSyncFixedScrollbars()
		invalidateCompareBase()
	}
}

func profileApplyDisplaySizing(owner uintptr, fixed bool, tracesCM, cmSec, ampPercent float64) error {
	if !seismicFinite(tracesCM) || tracesCM <= 0 || !seismicFinite(cmSec) || cmSec <= 0 {
		return fmt.Errorf("道密度和时间比例必须大于零")
	}
	if fixed && (owner == 0 || owner != compareHwnd || compareMode == 2 || compareAPath == "") {
		return fmt.Errorf("固定显示比例适用于当前已打开的叠后时间剖面")
	}
	if !seismicFinite(ampPercent) || ampPercent <= 0 || ampPercent > 10000 {
		return fmt.Errorf("振幅必须大于 0%%，且不能超过 10000%%")
	}
	was, _, _, _ := profileGetDisplaySizing(owner)
	if was && !fixed {
		profileClearFixedDisplaySizing(owner)
	}
	profileCanvasStyles[owner] = profileCanvasStyle{fixed, tracesCM, cmSec, ampPercent}
	if fixed {
		profileEnsurePhysicalCanvas()
	}
	if owner == compareHwnd {
		invalidateCompareBase()
	} else if owner != 0 {
		pInvalidateRect.Call(owner, 0, 0)
	}
	return nil
}

func profilePhysicalActive() bool {
	return compareHwnd != 0 && compareMode != 2 && compareAPath != "" && profileCanvasStyles[compareHwnd].fixed
}

func profilePhysicalSource() profileCanvasSource {
	k := viewFilterCurrentKey()
	return profileCanvasSource{k.owner, k.a, k.b, k.dataset, k.geometry, k.aVersion, k.bVersion, k.line, k.mode, viewFilter.active}
}

func profileResetPhysicalCanvas() {
	if profileCanvas.cancel != nil {
		profileCanvas.cancel()
		profileCanvas.cancel = nil
	}
	profileCanvasPending.Lock()
	profileCanvasPending.result = nil
	profileCanvasPending.Unlock()
	profileCanvas.serial++
	profileCanvas.owner, profileCanvas.frame, profileCanvas.err = 0, nil, nil
	profileCanvas.plots = [3]profileCanvasPlot{}
	profileCanvas.raster = [3]profileCanvasRaster{}
	profileCanvas.anchor = [3][2]float64{}
	profileCanvas.initialized = false
	profileCanvas.linked = true
	profileCanvas.activePanel = 0
	profileCanvas.hoverPanel, profileCanvas.scrollPaintPending = 0, false
}

func profileClosePhysicalCanvas(owner uintptr) {
	delete(profileCanvasStyles, owner)
	if owner == profileCanvas.owner {
		profileResetPhysicalCanvas()
	}
}

func profileCanvasLoadRequest() (viewFilterRequest, error) {
	if compareTD != nil {
		return makeViewFilterRequestForCanvas(viewFilter.active, 0, true)
	}
	var r viewFilterRequest
	r.key = viewFilterCurrentKey()
	if sf == nil || sf.Info.Path != compareAPath || comparePrepareCancel != nil {
		return r, fmt.Errorf("正在等待当前剖面加载")
	}
	start, end, step := compareOriginTraceStart, compareOriginTraceEnd, maxInt64(1, compareOriginTraceStep)
	if end < start || end >= sf.Info.TraceCount {
		start, end = 0, sf.Info.TraceCount-1
	}
	if end < start || end >= math.MaxInt32 {
		return r, fmt.Errorf("物理道范围不适用于固定比例")
	}
	if (end-start)/step+1 > int64(viewFilterMaxValues/max(1, sf.Info.SamplesPerTrace)) {
		return r, fmt.Errorf("当前剖面超过固定比例缓存上限；请缩小打开范围")
	}
	r.key.first, r.key.last = seismicCompareSampleBounds(sf)
	row := viewFilterRows{path: sf.Info.Path, ns: sf.Info.SamplesPerTrace, dt: sf.Info.SampleIntervalUS}
	for i := start; i <= end; i += step {
		row.traces = append(row.traces, i)
		row.coords = append(row.coords, int32(i+1))
	}
	if len(row.traces) == 0 {
		return r, fmt.Errorf("当前剖面无数据道")
	}
	var err error
	row.originUS, err = sf.TraceTimeOriginUS(row.traces[0])
	if err != nil {
		return r, err
	}
	r.identities[0], err = sf.SourceFileInfo()
	if err != nil {
		return r, err
	}
	r.rows[0], r.title[0] = row, "A · 道序剖面"
	return r, nil
}

func profileEnsurePhysicalCanvas() {
	if !profilePhysicalActive() {
		return
	}
	k := profilePhysicalSource()
	if profileCanvas.owner != k.owner {
		profileResetPhysicalCanvas()
		profileCanvas.owner = k.owner
	}
	if profileCanvas.source == k && (profileCanvas.frame != nil || profileCanvas.cancel != nil || profileCanvas.err != nil) {
		return
	}
	if profileCanvas.cancel != nil {
		profileCanvas.cancel()
		profileCanvas.cancel = nil
	}
	previous := profileCanvas.frame
	sameLine := profileCanvas.source.a == k.a && profileCanvas.source.line == k.line && profileCanvas.source.mode == k.mode
	if !sameLine {
		profileCanvas.initialized = false
		previous = nil
		profileCanvas.anchor = [3][2]float64{}
		profileCanvas.activePanel = 0
	}
	profileCanvas.source, profileCanvas.frame, profileCanvas.err = k, nil, nil
	profileCanvas.plots = [3]profileCanvasPlot{}
	profileCanvas.raster = [3]profileCanvasRaster{}
	if comparePrepareCancel != nil {
		return
	}
	if !profileCanvas.initialized {
		// Keep the point reached with the previous fit/zoom viewport.
		profileCanvas.initialX, profileCanvas.initialY = compareLineXMin, float64(compareSampleStart)
		if compareTD == nil {
			profileCanvas.initialX = float64(compareTraceStart + 1)
		}
	}
	req, err := profileCanvasLoadRequest()
	if err != nil {
		profileCanvas.err = err
		return
	}
	profileCanvas.serial++
	id := profileCanvas.serial
	ctx, cancel := context.WithCancel(context.Background())
	profileCanvas.cancel = cancel
	go func() {
		frame, err := computeViewFilterSnapshotWithCache(ctx, req, previous)
		if ctx.Err() != nil {
			return
		}
		profileCanvasPending.Lock()
		if v := profileCanvasPending.result; v == nil || v.serial < id {
			profileCanvasPending.result = &profileCanvasResult{id, k, frame, err}
		}
		profileCanvasPending.Unlock()
		pPostMessageW.Call(k.owner, profileCanvasReady, id, 0)
	}()
}

func handleProfileCanvasReady(owner, id uintptr) {
	profileCanvasPending.Lock()
	r := profileCanvasPending.result
	if r != nil && r.serial == id {
		profileCanvasPending.result = nil
	}
	profileCanvasPending.Unlock()
	if owner != profileCanvas.owner || id != profileCanvas.serial || r == nil || r.serial != id || r.source != profilePhysicalSource() || !profilePhysicalActive() {
		return
	}
	if profileCanvas.cancel != nil {
		profileCanvas.cancel()
		profileCanvas.cancel = nil
	}
	profileCanvas.frame, profileCanvas.err = r.frame, r.err
	if r.frame != nil {
		profileCanvas.grid = profileCanvasTraceGrid(r.frame)
	}
	if r.frame != nil && r.err == nil && !profileCanvas.initialized {
		grid := profileCanvasTraceGrid(r.frame)
		x, _ := grid.rank(profileCanvas.initialX)
		y := max(0., profileCanvas.initialY-float64(r.frame.rows[0].first))
		for i := range profileCanvas.anchor {
			profileCanvas.anchor[i] = [2]float64{x, y}
		}
		profileCanvas.initialized = true
	}
	if r.err != nil {
		setText(cc.status, "固定显示比例："+r.err.Error())
	}
	invalidateCompareBase()
	displayRefreshEditorLive(owner)
}

type profileCanvasGrid struct {
	coords []int32
	step   float64
	count  int
}

func profileCanvasTraceGrid(frame *viewFilterSnapshot) profileCanvasGrid {
	a := frame.rows[0]
	g := profileCanvasGrid{coords: a.coords, count: len(a.coords)}
	if len(a.coords) < 2 {
		return g
	}
	step := profileCompareGridStep()
	if compareTD == nil {
		step = float64(maxInt64(1, compareOriginTraceStep))
	}
	if step > 0 {
		first := float64(a.coords[0])
		good := true
		for _, c := range a.coords {
			v := (float64(c) - first) / step
			if math.Abs(v-math.Round(v)) > 1e-7 {
				good = false
				break
			}
		}
		n := (float64(a.coords[len(a.coords)-1])-first)/step + 1
		if good && n >= float64(len(a.coords)) && n <= math.MaxInt32 {
			g.step, g.count = step, int(math.Round(n))
		}
	}
	return g
}

func (g profileCanvasGrid) native(rank float64) float64 {
	if len(g.coords) == 0 {
		return math.NaN()
	}
	if g.step > 0 {
		return float64(g.coords[0]) + rank*g.step
	}
	if len(g.coords) == 1 {
		return float64(g.coords[0])
	}
	return seismicAcrossAt(g.coords, rank/float64(len(g.coords)-1))
}

func (g profileCanvasGrid) rank(native float64) (float64, bool) {
	if len(g.coords) == 0 || !seismicFinite(native) {
		return 0, false
	}
	if g.step > 0 {
		return max(0, min(float64(g.count-1), (native-float64(g.coords[0]))/g.step)), true
	}
	if len(g.coords) == 1 {
		return 0, true
	}
	f, ok := seismicAcrossFraction(g.coords, native)
	return f * float64(len(g.coords)-1), ok
}

func (g profileCanvasGrid) coordinate(index int) (int32, bool) {
	if index < 0 || index >= g.count {
		return 0, false
	}
	if g.step == 0 {
		return g.coords[index], true
	}
	coord := int32(math.Round(g.native(float64(index))))
	i := sort.Search(len(g.coords), func(j int) bool { return g.coords[j] >= coord })
	return coord, i < len(g.coords) && g.coords[i] == coord
}

type profileCanvasPlot struct {
	plot, hbar, vbar RECT
	view             d.SectionCanvas
	valid, rx, ry    bool
}

func profileFixedOverlay() bool {
	f := profileCanvas.frame
	return profilePhysicalActive() && f != nil && f.profileReady && profileCompareSameSpotRequested()
}

func profileCanvasMakePlot(panel int, nominal RECT) profileCanvasPlot {
	f := profileCanvas.frame
	if f == nil || panel < 0 || panel > 2 {
		return profileCanvasPlot{}
	}
	a := f.rows[0]
	dpi := displayDPI(compareHwnd)
	w, h := rectWH(nominal)
	s := profileCanvasStyles[compareHwnd]
	dx := float64(dpi) / 2.54 / s.density
	dy := float64(dpi) / 2.54 * s.speed * float64(a.dt) / 1e6
	anchor := panel
	if profileCanvas.linked || profileFixedOverlay() {
		anchor = 0
	}
	o := profileCanvas.anchor[anchor]
	bar := max(12, displayPixelDIP(17, dpi))
	p, ok := d.PlanSectionCanvas(d.SectionCanvasRequest{Traces: profileCanvas.grid.count, Samples: a.last - a.first + 1, SampleUS: a.dt, Width: w, Height: h, DPI: dpi, BarWidth: bar, BarHeight: bar, OffsetX: profileCanvasPixel(o[0] * dx), OffsetY: profileCanvasPixel(o[1] * dy), TracesCM: s.density, CMSec: s.speed})
	if !ok {
		return profileCanvasPlot{}
	}
	axisPanel := panel
	if profileFixedOverlay() {
		axisPanel = 0
	}
	rx, ry := seismicCompareReverse(axisPanel)
	q := profileCanvasPlot{plot: RECT{Left: nominal.Left, Top: nominal.Top, Right: nominal.Left + int32(p.X.Page), Bottom: nominal.Top + int32(p.Y.Page)}, view: p, valid: true, rx: rx, ry: ry}
	// Native bars are within the original plot allocation. The bottom
	// drawing baseline reserves this strip before any ticks are drawn.
	if p.X.MaxOffset > 0 {
		q.hbar = RECT{Left: q.plot.Left, Top: q.plot.Bottom, Right: q.plot.Right, Bottom: q.plot.Bottom + int32(bar)}
	}
	if p.Y.MaxOffset > 0 {
		q.vbar = RECT{Left: q.plot.Right, Top: q.plot.Top, Right: q.plot.Right + int32(bar), Bottom: q.plot.Bottom}
	}
	return q
}

func profileCanvasPixel(f float64) int { return int(math.Round(max(0, min(math.MaxInt32, f)))) }

func profileCanvasPlotAt(panel int) (profileCanvasPlot, bool) {
	if !profilePhysicalActive() || panel < 0 || panel > 2 {
		return profileCanvasPlot{}, false
	}
	p := profileCanvas.plots[panel]
	return p, p.valid
}

func profileFixedBarLayout(panel int) (h, v RECT) {
	if p, ok := profileCanvasPlotAt(panel); ok {
		if profileFixedOverlay() && (profileModes.mode == profileFlip && panel != profileModes.side || profileModes.mode != profileFlip && panel != 0) {
			return h, v
		}
		return p.hbar, p.vbar
	}
	return h, v
}

func profileFixedScrollState(owner uintptr, panel int, vertical bool) (pos, page, maxOffset int, ok bool) {
	if owner != compareHwnd {
		return 0, 0, 0, false
	}
	p, ok := profileCanvasPlotAt(panel)
	if !ok {
		return 0, 0, 0, false
	}
	a, rev := p.view.X, p.rx
	if vertical {
		a, rev = p.view.Y, p.ry
	}
	pos = a.Offset
	if rev {
		pos = a.MaxOffset - pos
	}
	return pos, a.Page, a.MaxOffset, a.MaxOffset > 0
}

func profileFixedLink(owner uintptr) bool { return owner == compareHwnd && profileCanvas.linked }

func profileFixedSetLink(owner uintptr, linked bool) {
	if owner != compareHwnd || !profilePhysicalActive() || profileCanvas.linked == linked {
		return
	}
	anchor := profileCanvas.anchor[0]
	if linked {
		anchor = profileCanvas.anchor[profileCanvas.activePanel]
	}
	for i := range profileCanvas.anchor {
		profileCanvas.anchor[i] = anchor
	}
	profileCanvas.linked = linked
	invalidateCompareBase()
}

func profileFixedScrollTo(owner uintptr, panel int, vertical bool, pos int, commit bool) bool {
	if owner != compareHwnd {
		return false
	}
	p, ok := profileCanvasPlotAt(panel)
	if !ok {
		return false
	}
	a, rev, dim := p.view.X, p.rx, 0
	if vertical {
		a, rev, dim = p.view.Y, p.ry, 1
	}
	if a.MaxOffset <= 0 {
		return false
	}
	pos = max(0, min(a.MaxOffset, pos))
	if rev {
		pos = a.MaxOffset - pos
	}
	profileCanvas.activePanel = panel
	target := panel
	if profileCanvas.linked || profileFixedOverlay() {
		target = 0
	}
	if pos != a.Offset {
		profileCanvas.anchor[target][dim] = float64(pos) / a.Pitch
		if target != 0 && profileCanvas.linked {
			profileCanvas.anchor[0] = profileCanvas.anchor[target]
		}
		profileCanvas.scrollPaintPending = true
		invalidateCompareBase()
	}
	if commit {
		// The editor and linked trace inspector consume the last painted
		// physical viewport; publish the final scroll before refreshing them.
		pUpdateWindow.Call(owner)
		displayRefreshEditorLive(owner)
		refreshViewFilterTraceAnalysis()
	}
	return true
}

func profileCanvasRefreshScrolledReadout() {
	if !profileCanvas.scrollPaintPending {
		return
	}
	profileCanvas.scrollPaintPending = false
	if !profilePhysicalActive() || !compareCrosshairOn || !compareCrosshairValid || poststackTaskBusy() {
		return
	}
	if pin := profilePinnedStatus(compareHwnd); pin != "" {
		setText(cc.coordinates, pin)
		return
	}
	panel := profileCanvas.hoverPanel
	x, y := compareCrosshairWorldX, compareCrosshairWorldY
	if _, _, visible := profileCanvasPixelAt(panel, x, y); !visible {
		setText(cc.coordinates, "上一光标位置不在当前可见范围")
		return
	}
	setText(cc.coordinates, profileCanvasHover(panel, x, y))
}

func profileCanvasFirstLast(panel int) (x0, x1 float64, first, last int, ok bool) {
	p, ok := profileCanvasPlotAt(panel)
	if !ok {
		return
	}
	ix, jx := p.view.X.Visible()
	iy, jy := p.view.Y.Visible()
	a := profileCanvas.frame.rows[0]
	return profileCanvas.grid.native(float64(ix)), profileCanvas.grid.native(float64(jx)), a.first + iy, a.first + jy, true
}

func profileCanvasVisiblePanel() int {
	if profileFixedOverlay() && profileModes.mode == profileFlip {
		return profileModes.side
	}
	if _, ok := profileCanvasPlotAt(profileCanvas.activePanel); ok {
		return profileCanvas.activePanel
	}
	return 0
}

func profileCanvasNumericExportFrame() *viewFilterSnapshot {
	f := profileCanvas.frame
	if profilePhysicalActive() && f != nil && profileCanvas.source == profilePhysicalSource() && f.settings == viewFilter.active {
		return f
	}
	return nil
}

type profileCanvasRaster struct {
	plot      profileCanvasPlot
	color     profileSkin
	amp       float64
	normalize bool
	pix       []byte
}

type profileSkin = struct {
	bounds d.Range
	table  [256]d.RGB
}

func profileCanvasPixels(side int, p profileCanvasPlot, skin profileSkin) []byte {
	entry := &profileCanvas.raster[side]
	frame := profileCanvas.frame
	a, row := frame.rows[0], frame.rows[side]
	style := profileCanvasStyles[compareHwnd]
	normal := agc && side < 2
	if entry.pix != nil && entry.plot == p && entry.color == skin && entry.amp == style.amp && entry.normalize == normal {
		return entry.pix
	}
	w, h := rectWH(p.plot)
	if w < 1 || h < 1 || int64(w)*int64(h) > 8*1024*1024 {
		return nil
	}
	n := w * h * 4
	if cap(entry.pix) < n {
		entry.pix = make([]byte, n)
	} else {
		entry.pix = entry.pix[:n]
	}
	type column struct {
		samples []float64
		rms     float64
	}
	columns := make([]column, w)
	for x := range columns {
		px := x
		if p.rx {
			px = w - 1 - px
		}
		index, ok := p.view.X.IndexAt(px)
		if !ok {
			continue
		}
		coord, ok := profileCanvas.grid.coordinate(index)
		if !ok {
			continue
		}
		if v := profileTraceLookup(row, coord); v != nil {
			columns[x] = column{v, 1}
			if normal {
				columns[x].rms = profileWaveRMS(v)
			}
		}
	}
	for y := range h {
		py := y
		if p.ry {
			py = h - 1 - py
		}
		at, ok := p.view.Y.IndexAt(py)
		us := viewFilterSampleTime(a, a.first+at)
		for x, col := range columns {
			i := (y*w + x) * 4
			v, valid := profileAlignedSample(row, col.samples, us)
			if !ok || !valid {
				entry.pix[i], entry.pix[i+1], entry.pix[i+2], entry.pix[i+3] = 255, 255, 255, 0
				continue
			}
			index := int(math.Round(255 * skin.bounds.Fraction((v/col.rms)*(style.amp/100))))
			c := skin.table[clampInt(index, 0, 255)]
			entry.pix[i], entry.pix[i+1], entry.pix[i+2], entry.pix[i+3] = c.B, c.G, c.R, 255
		}
	}
	entry.plot, entry.color, entry.amp, entry.normalize = p, skin, style.amp, normal
	return entry.pix
}

func profileCanvasAxes(panel int, p profileCanvasPlot) (d.Axis, d.Axis, func(float64) float64, func(float64) float64) {
	x, y := seismicCompareEffectiveAxes(panel)
	if profileFixedOverlay() {
		x, y = seismicCompareEffectiveAxes(0)
	}
	g, a := profileCanvas.grid, profileCanvas.frame.rows[0]
	ix, jx := p.view.X.Visible()
	iy, jy := p.view.Y.Visible()
	x0, x1 := g.native(float64(ix)), g.native(float64(jx))
	x.Data = d.Range{Min: g.native(0), Max: g.native(float64(g.count - 1))}
	x.View = d.Range{Min: x0, Max: x1}
	x.AllowsPoint, y.AllowsPoint = true, true
	var distance *d.DistanceReference
	if x.BaseUnit == "m" {
		distance = displayDistanceReference(compareHwnd)
		if v, ok := displayDistanceRange(distance, x.View); ok {
			x.View = v
		} else {
			distance = nil
			x.BaseUnit = ""
			x.Unit = ""
			x.Title = "道坐标"
		}
		if v, ok := displayDistanceRange(distance, x.Data); ok {
			x.Data = v
		}
	}
	timeMS := func(i int) float64 { return float64(viewFilterSampleTime(a, a.first+i)) / 1000 }
	y.Data = d.Range{Min: timeMS(0), Max: timeMS(p.view.Y.Count - 1)}
	y.View = d.Range{Min: timeMS(iy), Max: timeMS(jy)}
	xposition := func(v float64) float64 {
		if distance != nil {
			native, ok := distance.Native(v)
			if !ok {
				return math.NaN()
			}
			v = native
		}
		rank, ok := g.rank(v)
		if !ok {
			return math.NaN()
		}
		return max(0, min(1, p.view.X.CentrePixel(rank)/float64(max(1, p.view.X.Page-1))))
	}
	yposition := func(v float64) float64 {
		sample := (v - timeMS(0)) * 1000 / float64(a.dt)
		return max(0, min(1, p.view.Y.CentrePixel(sample)/float64(max(1, p.view.Y.Page-1))))
	}
	return x, y, xposition, yposition
}

func profileCanvasPaintWave(dc uintptr, p profileCanvasPlot, plot RECT) {
	a := profileCanvas.frame.rows[0]
	style := poststackWaveDisplay.effective()
	pen, _, _ := pCreatePen.Call(PS_SOLID, 1, rgbRef(22, 36, 53))
	if pen == 0 {
		return
	}
	old, _, _ := pSelectObject.Call(dc, pen)
	defer func() { pSelectObject.Call(dc, old); pDeleteObject.Call(pen) }()
	saved, _, _ := pSaveDC.Call(dc)
	if saved == 0 {
		return
	}
	defer pRestoreDC.Call(dc, saved)
	pIntersectClipRect.Call(dc, uintptr(plot.Left), uintptr(plot.Top), uintptr(plot.Right), uintptr(plot.Bottom))
	x0, x1 := p.view.X.Visible()
	y0, y1 := p.view.Y.Visible()
	stride := max(1, int(math.Ceil(float64(displayPixelDIP(6, displayDPI(compareHwnd)))/p.view.X.Pitch)))
	dir := 1.
	if p.rx {
		dir = -1
	}
	for ix := x0; ix <= x1; ix += stride {
		coord, ok := profileCanvas.grid.coordinate(ix)
		if !ok {
			continue
		}
		row := profileTraceLookup(a, coord)
		if len(row) < y1+1 {
			continue
		}
		ref := style.Amplitude
		if ref <= 0 {
			ref = profileWaveRMS(row) * 2
		}
		x := p.view.X.CentrePixel(float64(ix))
		if p.rx {
			x = float64(p.view.X.Page-1) - x
		}
		var oldX, oldY int
		valid := false
		for j := y0; j <= y1; j++ {
			v := row[j]
			if !seismicFinite(v) {
				valid = false
				continue
			}
			y := p.view.Y.CentrePixel(float64(j))
			if p.ry {
				y = float64(p.view.Y.Page-1) - y
			}
			swing := max(-2., min(2., v/ref)) * p.view.X.Pitch * .32 * style.Swing * dir
			px, py := int(plot.Left)+int(math.Round(x+swing)), int(plot.Top)+int(math.Round(y))
			if valid {
				drawLine(dc, oldX, oldY, px, py)
			}
			oldX, oldY, valid = px, py, true
		}
	}
}

func profilePaintPhysicalCanvas(dc uintptr, dy int, register bool) bool {
	if !profilePhysicalActive() {
		return false
	}
	profileEnsurePhysicalCanvas()
	frame := profileCanvas.frame
	if frame == nil {
		if profileCanvas.err != nil {
			return false
		} // explicitly reported, original fit stays available
		r := displayTranslateRect(seismicCompareLayouts()[0].Plot, 0, int32(dy))
		paintComparePlaceholder(dc, r, "固定显示比例", "正在准备剖面缓存…", "同一剖面内的后续滚动不会重新读取 SEG-Y。")
		return true
	}
	plans := seismicCompareLayouts()
	panels := []int{0, 1, 2}[:len(plans)]
	overlay := profileFixedOverlay()
	if overlay {
		a := profileCompareLayouts()
		plans = a[:]
		panel := 0
		if profileModes.mode == profileFlip {
			panel = profileModes.side
		}
		panels = []int{panel}
	}
	skins := profileCompareSkins()
	if register {
		profileCanvas.plots = [3]profileCanvasPlot{}
	}
	// Fixed-rate tick strings are based on the scrolled viewport, not the
	// fitted range used for the initial layout. Reserve the largest measured
	// bottom row across all panels before creating the native bar rectangles.
	// In particular, a narrow panel may need an extra row for its endpoint.
	for attempt := 0; attempt < 2; attempt++ {
		left, right, extra := 0, 0, 0
		for _, panel := range panels {
			layout := plans[panel]
			p := profileCanvasMakePlot(panel, layout.Plot)
			if !p.valid {
				continue
			}
			x, y, xp, _ := profileCanvasAxes(panel, p)
			color := seismicPanelColor(panel, *seismicComparePanel(panel))
			item := displayPlotInput{X: x, Y: y, Position: xp, Color: &color, Typography: layout.Typography}
			w, h := rectWH(p.plot)
			ins, ticks, colorTicks := displayCompareMeasuredInsets(item, w, h)
			rows := displayCompareHorizontalRows(item, ticks[x.ID], ticks[y.ID], colorTicks, w)
			bottom := max(p.plot.Bottom, p.hbar.Bottom)
			space := int(layout.Outer.Bottom-bottom) - displayPixelDIP(2, layout.Typography.XTick.DPI)
			extra = max(extra, rows.bottom-space)
			left = max(left, ins.Left-int(p.plot.Left-layout.Outer.Left))
			right = max(right, ins.Right-int(layout.Outer.Right-p.plot.Right))
		}
		if left == 0 && right == 0 && extra == 0 {
			break
		}
		// The original layout may be cached by the fitted view.
		plans = append([]displayPlotLayout(nil), plans...)
		for _, panel := range panels {
			q := &plans[panel].Plot
			q.Left = min(q.Right-2, q.Left+int32(left))
			q.Right = max(q.Left+2, q.Right-int32(right))
			q.Bottom = max(q.Top+2, q.Bottom-int32(extra))
		}
	}
	for _, panel := range panels {
		layout := plans[panel]
		if panel == 1 && len(frame.rows[1].traces) == 0 && !overlay || panel == 2 && len(frame.rows[2].traces) == 0 {
			reason := frame.deltaReason
			if panel == 1 && compareBPath == "" {
				reason = "点击「加载 B」选择数据"
			}
			paintComparePlaceholder(dc, displayTranslateRect(layout.Plot, 0, int32(dy)), seismicComparePlotTitle(panel), "当前面板没有可用数据", reason)
			continue
		}
		p := profileCanvasMakePlot(panel, layout.Plot)
		if !p.valid {
			continue
		}
		if register {
			profileCanvas.plots[panel] = p
			if overlay {
				for i := range profileCanvas.plots {
					profileCanvas.plots[i] = p
				}
			}
		}
		x, y, xp, yp := profileCanvasAxes(panel, p)
		if register {
			seismicRegisterCompare(p.plot, *seismicComparePanel(panel), panel)
		}
		w, h := rectWH(p.plot)
		r := displayTranslateRect(p.plot, 0, int32(dy))
		switch {
		case overlay && profileModes.mode == profileWipe:
			divide := profileCompareDividerX(r)
			for side, span := range [2][2]int{{int(r.Left), divide}, {divide, int(r.Right)}} {
				if span[1] <= span[0] {
					continue
				}
				saved, _, _ := pSaveDC.Call(dc)
				if saved == 0 {
					continue
				}
				pIntersectClipRect.Call(dc, uintptr(span[0]), uintptr(r.Top), uintptr(span[1]), uintptr(r.Bottom))
				seismicPlot(dc, r, profileCanvasPixels(side, p, skins[side]), w, h, false, false)
				pRestoreDC.Call(dc, saved)
			}
			drawHomeLine(dc, divide, int(r.Top), divide, int(r.Bottom)-1, rgbRef(250, 165, 37), 2)
			layout.CompareTitle = "卷帘 · A 左 / B 右"
		case overlay && profileModes.mode == profileBlend:
			a, b := profileCanvasPixels(0, p, skins[0]), profileCanvasPixels(1, p, skins[1])
			if len(a) > 0 && len(a) == len(b) {
				pix := make([]byte, len(a))
				profileBlendPixels(pix, a, b, profileModes.opacity)
				seismicPlot(dc, r, pix, w, h, false, false)
			}
			layout.CompareTitle = fmt.Sprintf("透明叠加 · B %d%%", profileModes.opacity)
		case overlay && profileModes.mode == profileWiggle:
			seismicPlot(dc, r, profileCanvasPixels(1, p, skins[1]), w, h, false, false)
			profileCanvasPaintWave(dc, p, r)
			layout.CompareTitle = "A 波形叠 B 变密度"
		default:
			seismicPlot(dc, r, profileCanvasPixels(panel, p, skins[panel]), w, h, false, false)
		}
		color := seismicPanelColor(panel, *seismicComparePanel(panel))
		item := displayPlotInput{X: x, Y: y, Position: xp, Color: &color, Typography: layout.Typography}
		_, layout.AxisTicks, layout.ColorTicks = displayCompareMeasuredInsets(item, w, h)
		layout.HorizontalAxis = displayCompareHorizontalRows(item, layout.AxisTicks[x.ID], layout.AxisTicks[y.ID], layout.ColorTicks, w)
		layout = displayTranslateLayout(layout, r)
		layout.ColorGradient.Top, layout.ColorGradient.Bottom = r.Top, r.Bottom
		displayDrawMeasuredCompareTitle(dc, layout)
		if p.hbar.Bottom > p.hbar.Top {
			layout.Plot.Bottom += p.hbar.Bottom - p.hbar.Top
		}
		displayDrawMeasuredCompareAxes(dc, layout, x, y, xp, func(v float64) float64 {
			return yp(v) * float64(max(1, h-1)) / float64(max(1, int(layout.Plot.Bottom-layout.Plot.Top)-1))
		})
		if !overlay || profileModes.mode == profileFlip {
			displayDrawMeasuredCompareColorbar(dc, layout, color)
		}
	}
	return true
}

func profileCanvasWorldAt(panel, px, py int) (float64, float64, bool) {
	p, ok := profileCanvasPlotAt(panel)
	if !ok || !comparePointInRect(px, py, p.plot) {
		return 0, 0, false
	}
	x, y := px-int(p.plot.Left), py-int(p.plot.Top)
	if p.rx {
		x = p.view.X.Page - 1 - x
	}
	if p.ry {
		y = p.view.Y.Page - 1 - y
	}
	ix, xok := p.view.X.IndexAt(x)
	iy, yok := p.view.Y.IndexAt(y)
	if !xok || !yok {
		return 0, 0, false
	}
	return profileCanvas.grid.native(float64(ix)), float64(profileCanvas.frame.rows[0].first + iy), true
}

func profileCanvasPixelAt(panel int, x, y float64) (int, int, bool) {
	p, ok := profileCanvasPlotAt(panel)
	if !ok {
		return 0, 0, false
	}
	rank, ok := profileCanvas.grid.rank(x)
	if !ok {
		return 0, 0, false
	}
	loc := y - float64(profileCanvas.frame.rows[0].first)
	px, py := p.view.X.CentrePixel(rank), p.view.Y.CentrePixel(loc)
	if px < -p.view.X.Pitch/2 || px > float64(p.view.X.Page-1)+p.view.X.Pitch/2 || py < -p.view.Y.Pitch/2 || py > float64(p.view.Y.Page-1)+p.view.Y.Pitch/2 {
		return 0, 0, false
	}
	ix, iy := clampInt(int(math.Round(px)), 0, p.view.X.Page-1), clampInt(int(math.Round(py)), 0, p.view.Y.Page-1)
	if p.rx {
		ix = p.view.X.Page - 1 - ix
	}
	if p.ry {
		iy = p.view.Y.Page - 1 - iy
	}
	return int(p.plot.Left) + ix, int(p.plot.Top) + iy, true
}

func profileCanvasHover(panel int, x, y float64) string {
	f := profileCanvas.frame
	a := f.rows[0]
	coord := int32(math.Round(x))
	ts := viewFilterSampleTime(a, int(math.Round(y)))
	label := fmt.Sprintf("%s %d | %s %d | Time %s", []string{"Inline", "Crossline"}[compareMode], compareLineCoord, []string{"Crossline", "Inline"}[compareMode], coord, seismicDefaultTimeText(float64(ts)/1000))
	if compareTD == nil || compareTD.traceOrderFallback {
		label = fmt.Sprintf("物理道 %d | Time %s", coord, seismicDefaultTimeText(float64(ts)/1000))
	}
	if value, ok := profileAlignedSample(f.rows[panel], profileTraceLookup(f.rows[panel], coord), ts); ok {
		desc := "原样值"
		if panel == 2 {
			desc = "A−B 振幅"
		} else if f.settings[panel].Enabled {
			desc = "视图滤波样值"
		}
		return label + profileAmplitudeStatus(desc, value)
	}
	return label + " | 无有效样点"
}

func profileCanvasSelectionAt(panel, px, py int) (traceAnalysisSelection, error) {
	x, y, ok := profileCanvasWorldAt(panel, px, py)
	if !ok {
		return traceAnalysisSelection{}, fmt.Errorf("请在地震图像范围内选择一道")
	}
	return profileCanvasSelectionAtWorld(panel, x, y)
}

func profileCanvasSelectionAtWorld(panel int, x, y float64) (traceAnalysisSelection, error) {
	f := profileCanvas.frame
	a := f.rows[0]
	coord := int32(math.Round(x))
	ts := viewFilterSampleTime(a, int(math.Round(y)))
	_, _, first, last, ok := profileCanvasFirstLast(panel)
	if !ok {
		return traceAnalysisSelection{}, fmt.Errorf("当前固定视窗尚未准备完成")
	}
	loUS, hiUS := viewFilterSampleTime(a, first), viewFilterSampleTime(a, last)
	geometry := compareTD != nil && !compareTD.traceOrderFallback
	il, xl := compareLineCoord, coord
	if compareMode == 1 {
		il, xl = coord, compareLineCoord
	}
	s := traceAnalysisSelection{Context: profileCanvasHover(panel, x, y), Difference: panel == 2, FromPoststackView: true}
	for side := 0; side < 2; side++ {
		if side != panel && panel != 2 {
			continue
		}
		r := f.rows[side]
		j := sort.Search(len(r.coords), func(i int) bool { return r.coords[i] >= coord })
		if j >= len(r.coords) || r.coords[j] != coord || j+1 < len(r.coords) && r.coords[j+1] == coord || r.dt <= 0 {
			return traceAnalysisSelection{}, fmt.Errorf("当前位置没有可唯一识别的地震道")
		}
		tr := r.traces[j]
		if _, ok := profileAlignedSample(r, r.values[tr], ts); !ok {
			return traceAnalysisSelection{}, fmt.Errorf("当前位置没有有效样点")
		}
		dt := float64(r.dt)
		target := traceAnalysisTarget{Role: []string{"A", "B"}[side], Path: r.path, Trace: tr, Inline: il, Crossline: xl, HasGeometry: geometry,
			SampleStart: max(r.first, int(math.Ceil(float64(loUS-r.originUS)/dt))), SampleEnd: min(r.last, int(math.Floor(float64(hiUS-r.originUS)/dt))), MarkerSample: int((ts - r.originUS) / int64(r.dt))}
		if side == 1 && isPoststackArtifactResult(r.path) {
			target.SourceSampleOffset = r.offset
		}
		if f.settings[side].Enabled {
			target.Filtered = &f.rows[side]
		}
		s.Targets = append(s.Targets, target)
	}
	s.Anchor = tracePoststackAnchorFor(s, panel)
	s.Anchor.MarkerTimeUS, s.Anchor.HasMarkerTime = float64(ts), true
	return s, nil
}

func profileCanvasFitAmplitude(owner uintptr, panel int, p comparePanel) comparePanel {
	_, _, _, amp := profileGetDisplaySizing(owner)
	if amp == 100 || len(p.displayValues) == 0 {
		return p
	}
	color := seismicPanelColor(panel, p)
	if !color.Range.Valid() {
		return p
	}
	var table [256]d.RGB
	for i := range table {
		table[i] = color.ColorAtPosition(float64(i) / 255)
	}
	p.bgra = make([]byte, len(p.displayValues)*4)
	for i, v := range p.displayValues {
		at := i * 4
		if !seismicFinite(v) {
			p.bgra[at], p.bgra[at+1], p.bgra[at+2] = 255, 255, 255
			continue
		}
		j := clampInt(int(math.Round(255*color.Range.Fraction(v*(amp/100)))), 0, 255)
		c := table[j]
		p.bgra[at], p.bgra[at+1], p.bgra[at+2] = c.B, c.G, c.R
	}
	return p
}
