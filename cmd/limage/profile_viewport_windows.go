//go:build windows

package main

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	d "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
)

const profileResizeMessage = 0x807b

const (
	profileSizeMode = 25820 + iota
	profileSizeLine
	profileSizeXUnit
	profileSizeYUnit
	profileSizeXStart
	profileSizeXEnd
	profileSizeYStart
	profileSizeYEnd
	profileSizeSpacing
	profileSizePreview
)

type profileViewport struct {
	owner                 uintptr
	file                  *segy.File
	line                  int32
	lineMode              int
	domain                string
	x, y                  d.Axis
	distance, ordinal     *d.DistanceReference
	distanceSource        string
	coords                []int32
	originUS              int64
	dt, first, last       int
	traceStart, traceStep int64 // without a geometry line
	hasLine               bool
}

type profileSizeDraft struct {
	mode             d.SectionSizing
	line             int32
	xUnit, yUnit     int
	x, y             d.Range
	changeX, changeY bool
}

type profileSizePlan struct {
	v                     profileViewport
	q                     profileSizeDraft
	x                     d.Range // native trace coordinate
	first, last           int
	firstTrace, lastTrace float64
	traceCount            int64
}

type profileFixedScale struct {
	path   string
	mode   int
	q      profileSizeDraft
	timer  *time.Timer
	serial uintptr
}

var profileFixedScales = map[uintptr]*profileFixedScale{}
var profileResizeSerial uintptr

func profileEditorSupports(w *displayEditor) bool {
	return w != nil && (w.owner == compareHwnd && compareMode != 2 && (sf != nil || compareTD != nil) || w.owner == hwnd && sf != nil)
}

func profileNativeViewport(owner uintptr, line *int32) (v profileViewport, err error) {
	v.owner, v.file, v.lineMode, v.domain = owner, sf, -1, "time"
	if owner == compareHwnd && compareHwnd != 0 && compareMode != 2 {
		v.x, v.y = seismicCompareNativeAxes(0)
		v.line, v.lineMode = compareLineCoord, compareMode
		if compareTD != nil && compareTD.fa != nil {
			v.file = compareTD.fa
			geometry := compareTD.ga
			if geometry != nil {
				v.hasLine = !compareTD.traceOrderFallback
				if line != nil {
					if !v.hasLine && *line != v.line {
						return v, fmt.Errorf("当前为按物理道浏览，没有可换的几何测线")
					}
					v.line = *line
				}
				ids, coords, actual, e := geometry.LineTraceNumbers(v.lineMode, v.line)
				if e != nil || actual != v.line || len(coords) == 0 {
					return v, fmt.Errorf("没有该测线：%d", v.line)
				}
				lo, hi, step := compareTraceRangeForGeometry(v.file)
				selected, positions := filterPhysicalTraceRange(ids, coords, lo, hi, step)
				v.coords = positions
				if len(v.coords) == 0 {
					return v, fmt.Errorf("该测线没有位于资料加载范围内的道")
				}
				v.x.Data = d.Range{Min: float64(v.coords[0]), Max: float64(v.coords[len(v.coords)-1])}
				if compareLineCoord != v.line {
					v.x.View = v.x.Data
					clock, e := profileTraceClock(v.file, selected[0])
					if e != nil {
						return v, e
					}
					v.originUS, v.dt = clock.OriginUS, clock.IntervalUS
				}
				if v.hasLine {
					axisIDs := geometry.CrosslineValues
					if v.lineMode == 1 {
						axisIDs = geometry.InlineValues
					}
					v.ordinal = d.SectionTraceReference(coords, d.KnownGridStep(axisIDs))
				}
			}
		}
		v.traceStart, v.traceStep = compareOriginTraceStart+1, maxInt64(1, compareOriginTraceStep)
		if v.dt == 0 {
			v.originUS = int64(math.Round(seismicCompareTimeMS(0, 0) * 1000))
		}
		if v.file != nil {
			v.first, v.last = seismicCompareSampleBounds(v.file)
		}
	} else if owner == hwnd && hwnd != 0 && sf != nil {
		v.x, v.y = seismicMainNativeAxes()
		v.traceStart, v.traceStep = 1, 1
		v.originUS = int64(math.Round(mainDisplayOriginMS * 1000))
		if originValid {
			v.first, v.last = originSampleStart, originSampleEnd
			v.traceStart, v.traceStep = originTraceStart+1, maxInt64(1, traceStep)
		} else {
			v.first, v.last = 0, sf.Info.SamplesPerTrace-1
		}
	} else {
		return v, fmt.Errorf("当前窗口没有可导航的剖面")
	}
	if v.file == nil || v.last < v.first {
		return v, fmt.Errorf("剖面尚未就绪")
	}
	if v.dt == 0 {
		v.dt = v.file.Info.SampleIntervalUS
	}
	if v.dt <= 0 {
		return v, fmt.Errorf("没有有效的纵向采样间隔")
	}
	if v.y.CanonicalUnit() == "m" {
		v.domain = "depth"
	}
	if v.y.CanonicalUnit() == "ms" {
		v.y.Data = d.Range{Min: float64(v.originUS+int64(v.first)*int64(v.dt)) / 1000, Max: float64(v.originUS+int64(v.last)*int64(v.dt)) / 1000}
	}
	if v.ordinal == nil && v.x.Data.Valid() && !v.hasLine {
		v.ordinal = d.RegularDistance(v.x.Data.Min, v.x.Data.Max, 1, 1)
	}
	return v, nil
}

func (v profileViewport) withDistance() (profileViewport, error) {
	s := displayDistanceSettingsFor(v.owner)
	key := displayDistanceCurrentKey(v.owner)
	if key.file == nil {
		return v, fmt.Errorf("无法确定横向道距")
	}
	if !v.hasLine || key.line == v.line {
		v.distance = displayReferenceFor(v.owner, key, s)
		v.distanceSource = displayDistanceSource(v.owner)
		if st := displayDistances[v.owner]; !s.Manual && st != nil && st.actual == nil && st.cancel != nil {
			return v, fmt.Errorf("正在读取实测道距；请等待，或在「坐标 → 距离」中设置手动道距")
		}
	} else {
		// Reuse the normal geometry reader for a new explicit line. Bound
		// synchronous header I/O; very large lines can be selected first and
		// prepared by the existing asynchronous distance reader.
		if !s.Manual {
			if len(v.coords) > 4096 {
				return v, fmt.Errorf("请先切到此测线，待实测距离准备好后再按 m/km 定位")
			}
			v.distance = readDisplayDistanceReference(context.Background(), v.file.Info.Path, key.geometry, v.lineMode, v.line, v.file.Info.TraceCount, nil, &v.distanceSource)
		}
		if v.distance == nil {
			spacing := float64(d.DefaultDistanceSpacingM)
			v.distanceSource = "默认 20 m（规则间距假设）"
			if s.Manual {
				spacing = s.SpacingM
				v.distanceSource = fmt.Sprintf("手动规则间距 %s m", displayNum(spacing))
			}
			_, ids, _, e := key.geometry.LineTraceNumbers(v.lineMode, v.line)
			if e == nil && len(ids) > 1 {
				native := make([]float64, len(ids))
				for i, id := range ids {
					native[i] = float64(id)
				}
				all := key.geometry.CrosslineValues
				if v.lineMode == 1 {
					all = key.geometry.InlineValues
				}
				v.distance = displayDistanceFallback(native[0], native[len(native)-1], d.KnownGridStep(all), spacing, native)
			}
		}
	}
	if v.distance == nil {
		return v, fmt.Errorf("此测线没有可用的距离坐标")
	}
	return v, nil
}

func profilePlotSize(owner uintptr) (width, height, dpi int) {
	if owner == compareHwnd {
		width, height = rectWH(comparePanelRect(0))
	} else {
		width, height = rectWH(seismicMainLayout().Plot)
	}
	return width, height, displayDPI(owner)
}

func profileSizedAxis(unit, mode int, req, now, data d.Range, reference *d.DistanceReference, px, dpi int) (d.Range, error) {
	scale := 1.0
	if unit == 1 {
		scale = 1000
	}
	if reference != nil {
		var ok, ok2 bool
		now, ok = displayDistanceRange(reference, now)
		data, ok2 = displayDistanceRange(reference, data)
		if !ok || !ok2 {
			return d.Range{}, fmt.Errorf("无法转换横向显示范围")
		}
	}
	req.Min, req.Max = req.Min*scale, req.Max*scale
	result, err := d.ResolveSectionAxis(d.SectionAxisRequest{Size: d.SectionSizing(mode), Values: req, Current: now, Data: data, Centre: now.Min + (now.Max-now.Min)/2, Pixels: px, DPI: dpi, WholeSlots: unit == 2})
	if err != nil || reference == nil {
		return result, err
	}
	a, ao := reference.Native(result.Min)
	b, bo := reference.Native(result.Max)
	if !ao || !bo {
		return d.Range{}, fmt.Errorf("横向范围无法对应到原始道")
	}
	return d.Range{Min: a, Max: b}, nil
}

func profilePlanSize(v profileViewport, q profileSizeDraft) (p profileSizePlan, err error) {
	p.v, p.q, p.x = v, q, v.x.View
	plotW, plotH, dpi := profilePlotSize(v.owner)
	if q.changeX {
		req := q.x
		var ref *d.DistanceReference
		switch q.xUnit {
		case 0, 1:
			v, err = v.withDistance()
			p.v.distanceSource = v.distanceSource
			ref = v.distance
		case 2:
			ref = v.ordinal
			if ref == nil && q.mode == d.SectionSpan && req.Max == 1 {
				p.x = d.Range{Min: v.x.View.Min, Max: v.x.View.Min}
			} else if ref == nil {
				err = fmt.Errorf("当前线没有可用的道序坐标")
			}
			if q.mode == d.SectionSpan {
				req.Max--
			}
			if q.mode == d.SectionEndpoints {
				req.Min, req.Max = req.Min-1, req.Max-1
			}
		case 3:
			if q.mode != d.SectionEndpoints {
				err = fmt.Errorf("真实编号只支持起止；跨度请选择 m、km 或道数")
			}
		}
		if err != nil {
			return p, err
		}
		if !(q.xUnit == 2 && ref == nil) {
			p.x, err = profileSizedAxis(q.xUnit, int(q.mode), req, v.x.View, v.x.Data, ref, plotW, dpi)
			if err != nil {
				return p, fmt.Errorf("横向：%w", err)
			}
		}
	}
	y := v.y.View
	if q.changeY {
		y, err = profileSizedAxis(q.yUnit, int(q.mode), q.y, v.y.View, v.y.Data, nil, plotH, dpi)
		if err != nil {
			return p, fmt.Errorf("纵向：%w", err)
		}
	}
	if v.domain != "time" {
		return p, fmt.Errorf("此版本没有可验证的深度采样轴，不能把时间换算成深度")
	}
	f, l, ok := segy.ExportTimeIndices(y.Min*1000, y.Max*1000, v.originUS, v.dt, v.file.Info.SamplesPerTrace)
	p.first, p.last = max(f, v.first), min(l, v.last)
	if !ok || p.first > p.last {
		return p, fmt.Errorf("所选纵向范围内没有实际样点")
	}
	if len(v.coords) > 0 {
		f, l, ok := d.SectionCentreIndices(v.coords, p.x)
		if !ok {
			return p, fmt.Errorf("所选横向范围内没有有效道")
		}
		p.traceCount, p.firstTrace, p.lastTrace = int64(l-f+1), float64(v.coords[f]), float64(v.coords[l])
	} else {
		step := float64(v.traceStep)
		p.firstTrace = float64(v.traceStart) + math.Ceil((p.x.Min-float64(v.traceStart))/step-1e-9)*step
		p.lastTrace = float64(v.traceStart) + math.Floor((p.x.Max-float64(v.traceStart))/step+1e-9)*step
		if p.firstTrace > p.lastTrace {
			return p, fmt.Errorf("所选横向范围内没有有效道")
		}
		p.traceCount = int64((p.lastTrace-p.firstTrace)/step) + 1
	}
	return p, nil
}

func (p profileSizePlan) summary() string {
	t := func(i int) float64 { return float64(p.v.originUS+int64(i)*int64(p.v.dt)) / 1000 }
	return fmt.Sprintf("实际覆盖：%d 道（%s–%s） · %d 样点（%d–%d，从 1 起）\r\n实际时间：%s–%s ms", p.traceCount, displayNum(p.firstTrace), displayNum(p.lastTrace), p.last-p.first+1, p.first+1, p.last+1, displayNum(t(p.first)), displayNum(t(p.last)))
}

func profileApplySizePlan(p profileSizePlan, remember bool) error {
	v := p.v
	if v.owner == compareHwnd && compareMode != 2 {
		s, ok := currentCompareViewSnapshot()
		if !ok {
			return fmt.Errorf("当前视窗不可用")
		}
		oldLine := compareLineCoord
		changed := (v.hasLine && oldLine != v.line) || s.lineXMin != p.x.Min || s.lineXMax != p.x.Max || s.sampleStart != p.first || s.sampleEnd != p.last
		if remember && changed {
			profileRememberView()
		}
		if v.hasLine {
			compareLineCoord = v.line
		}
		s.lineXMin, s.lineXMax = p.x.Min, p.x.Max
		s.sampleStart, s.sampleEnd = p.first, p.last
		if changed && compareTD == nil {
			compareTraceStart, compareTraceEnd = int64(p.firstTrace)-1, int64(p.lastTrace)-1
			compareSampleStart, compareSampleEnd = p.first, p.last
			compareLineXMin, compareLineXMax = p.x.Min, p.x.Max
			renderCompareSection()
		} else if changed && !applyCompareViewSnapshot(s) {
			compareLineCoord = oldLine
			return fmt.Errorf("无法绘制该测线或范围")
		}
		if v.hasLine && oldLine != v.line {
			configureCompareModeSlider()
		}
	} else if v.owner == hwnd {
		oldX0, oldX1, oldS0, oldS1 := traceStart, traceEnd, sampleStart, sampleEnd
		traceStart, traceEnd, sampleStart, sampleEnd = int64(p.firstTrace)-1, int64(p.lastTrace)-1, p.first, p.last
		if (oldX0 != traceStart || oldX1 != traceEnd || oldS0 != sampleStart || oldS1 != sampleEnd) && !rerender() {
			traceStart, traceEnd, sampleStart, sampleEnd = oldX0, oldX1, oldS0, oldS1
			return fmt.Errorf("无法绘制该剖面范围")
		}
		pInvalidateRect.Call(v.owner, 0, 0)
	} else {
		return fmt.Errorf("原剖面已关闭")
	}
	if p.q.changeX {
		set := displayDistanceSettingsFor(v.owner)
		enabled := p.q.xUnit == 0 || p.q.xUnit == 1
		if set.Enabled != enabled && displayDistanceCanUse(v.owner) {
			set.Enabled = enabled
			if err := displaySetDistanceSettings(v.owner, set); err == nil {
				displayCompareLayoutCache.valid = false
				displayInvalidateProfile(v.owner)
			}
		}
	}
	displayRefreshEditorLive(v.owner)
	return nil
}

func profileSchedulePhysicalResize(owner uintptr) {
	s := profileFixedScales[owner]
	if s == nil || !s.q.changeX && !s.q.changeY {
		return
	}
	if s.timer != nil {
		s.timer.Stop()
	}
	profileResizeSerial++
	s.serial = profileResizeSerial
	serial := s.serial
	s.timer = time.AfterFunc(90*time.Millisecond, func() { pPostMessageW.Call(owner, profileResizeMessage, serial, 0) })
}

func profileApplyPhysicalResize(owner, serial uintptr) {
	s := profileFixedScales[owner]
	if s == nil || s.serial != serial {
		return
	}
	v, err := profileNativeViewport(owner, nil)
	if err != nil || v.file.Info.Path != s.path || v.lineMode != s.mode {
		return
	}
	q := s.q
	q.line = v.line
	p, err := profilePlanSize(v, q)
	if err == nil {
		_ = profileApplySizePlan(p, false)
	}
}

func profileCloseViewport(owner uintptr) {
	if s := profileFixedScales[owner]; s != nil && s.timer != nil {
		s.timer.Stop()
	}
	delete(profileFixedScales, owner)
}

func profileParseSize(w *displayEditor) (profileSizePlan, error) {
	q := profileSizeDraft{mode: d.SectionSizing(displaySelection(w.controls[profileSizeMode])), xUnit: displaySelection(w.controls[profileSizeXUnit]), yUnit: displaySelection(w.controls[profileSizeYUnit])}
	var line *int32
	v, err := profileNativeViewport(w.owner, nil)
	if err != nil {
		return profileSizePlan{}, err
	}
	if v.hasLine {
		id, e := strconv.ParseInt(strings.TrimSpace(getText(w.controls[profileSizeLine])), 10, 32)
		if e != nil {
			return profileSizePlan{}, fmt.Errorf("请输入整数测线号")
		}
		value := int32(id)
		line = &value
		if value != v.line {
			v, err = profileNativeViewport(w.owner, line)
			if err != nil {
				return profileSizePlan{}, err
			}
		}
	}
	q.line = v.line
	read := func(a, b int) (d.Range, bool, error) {
		s, t := strings.TrimSpace(getText(w.controls[a])), strings.TrimSpace(getText(w.controls[b]))
		if q.mode != d.SectionEndpoints {
			s = ""
		}
		if s == "" && t == "" {
			return d.Range{}, false, nil
		}
		var r d.Range
		var err error
		if q.mode == d.SectionEndpoints {
			r.Min, err = strconv.ParseFloat(s, 64)
		}
		if err == nil {
			r.Max, err = strconv.ParseFloat(t, 64)
		}
		if err != nil || !seismicFinite(r.Min) || !seismicFinite(r.Max) || q.mode != d.SectionEndpoints && r.Max <= 0 {
			return r, true, fmt.Errorf("输入必须为有限数；跨度和固定比例必须大于零")
		}
		return r, true, nil
	}
	q.x, q.changeX, err = read(profileSizeXStart, profileSizeXEnd)
	if err != nil {
		return profileSizePlan{}, err
	}
	q.y, q.changeY, err = read(profileSizeYStart, profileSizeYEnd)
	if err != nil {
		return profileSizePlan{}, err
	}
	if q.xUnit == 2 && q.changeX && q.mode == d.SectionSpan && math.Trunc(q.x.Max) != q.x.Max {
		return profileSizePlan{}, fmt.Errorf("按道数设置跨度时请输入整数")
	}
	return profilePlanSize(v, q)
}

func profileMakeSizeControls(w *displayEditor) {
	for _, f := range []struct {
		id    int
		label string
		combo bool
	}{
		{profileSizeMode, "显示方式", true}, {profileSizeLine, "测线号", false},
		{profileSizeXUnit, "横向单位", true}, {profileSizeYUnit, "纵向单位", true},
		{profileSizeXStart, "横向起点", false}, {profileSizeXEnd, "横向止点", false},
		{profileSizeYStart, "绝对时间起点", false}, {profileSizeYEnd, "绝对时间止点", false},
	} {
		kind, style := "EDIT", uint32(WS_BORDER|ES_AUTOHSCROLL)
		if f.combo {
			kind, style = "COMBOBOX", CBS_DROPDOWNLIST|CBS_HASSTRINGS|WS_VSCROLL
		}
		w.controls[f.id] = createCtrl(w.body, kind, "", WS_CHILD|WS_TABSTOP|poststackToolbarClipSiblings|style, 0, 0, 1, 1, f.id)
		w.labels[f.id] = createCtrl(w.body, "STATIC", f.label, WS_CHILD|poststackToolbarClipSiblings|0x4000, 0, 0, 1, 1, 0)
	}
	for _, id := range []int{profileSizeSpacing, profileSizePreview} {
		w.controls[id] = createCtrl(w.body, "STATIC", "", WS_CHILD|poststackToolbarClipSiblings, 0, 0, 1, 1, id)
	}
}

func profileInitSizeControls(w *displayEditor, force bool) {
	v, err := profileNativeViewport(w.owner, nil)
	if err != nil {
		setText(w.controls[profileSizePreview], err.Error())
		return
	}
	token := fmt.Sprintf("%s/%d", v.file.Info.Path, v.lineMode)
	if !force && w.profileSizeToken == token {
		return
	}
	w.profileSizeToken = token
	loading := w.loading
	w.loading = true
	defer func() { w.loading = loading }()
	displayEditorCombo(w.controls[profileSizeMode], []string{"按跨度（窗宽变化时保持范围）", "按起止（测线与绝对范围）", "固定比例（单位 / cm）"}, 1)
	displayEditorCombo(w.controls[profileSizeXUnit], []string{"m", "km", "道序（从 1 起）", "真实编号"}, 3)
	displayEditorCombo(w.controls[profileSizeYUnit], []string{"ms", "s"}, 0)
	setText(w.controls[profileSizeLine], strconv.FormatInt(int64(v.line), 10))
	for _, e := range []struct {
		id    int
		value float64
	}{{profileSizeXStart, v.x.View.Min}, {profileSizeXEnd, v.x.View.Max}, {profileSizeYStart, v.y.View.Min}, {profileSizeYEnd, v.y.View.Max}} {
		setText(w.controls[e.id], displayNum(e.value))
	}
	if saved := profileFixedScales[w.owner]; saved != nil && saved.path == v.file.Info.Path && saved.mode == v.lineMode && !force {
		pSendMessageW.Call(w.controls[profileSizeMode], CB_SETCURSEL, uintptr(d.SectionScale), 0)
		for i, e := range []struct {
			id, start, end, unit int
			use                  bool
			value                float64
		}{{profileSizeXUnit, profileSizeXStart, profileSizeXEnd, saved.q.xUnit, saved.q.changeX, saved.q.x.Max}, {profileSizeYUnit, profileSizeYStart, profileSizeYEnd, saved.q.yUnit, saved.q.changeY, saved.q.y.Max}} {
			unit := e.unit
			if !e.use && i == 0 {
				unit = 2
			}
			pSendMessageW.Call(w.controls[e.id], CB_SETCURSEL, uintptr(unit), 0)
			setText(w.controls[e.start], "")
			setText(w.controls[e.end], "")
			if e.use {
				setText(w.controls[e.end], displayNum(e.value))
			}
		}
	}
	displayEnable(w.controls[profileSizeLine], v.hasLine)
}

func profileRefreshSizePreview(w *displayEditor) {
	if !w.profileSize || w.loading {
		return
	}
	plan, err := profileParseSize(w)
	text := ""
	xUnit := displaySelection(w.controls[profileSizeXUnit])
	if xUnit == 0 || xUnit == 1 {
		source := plan.v.distanceSource
		if source == "" {
			source = displayDistanceSource(w.owner)
		}
		text = "道距来源：" + source
	}
	if xUnit == 2 {
		text = "道序按真实道中心计；已知规则网格保留缺道。"
	}
	if xUnit == 3 {
		text = "真实编号不是距离；Inline 与 Crossline 由当前方向决定。"
	}
	setText(w.controls[profileSizeSpacing], text)
	if err == nil {
		setText(w.controls[profileSizePreview], plan.summary())
	} else {
		setText(w.controls[profileSizePreview], err.Error())
	}
	displayEnable(w.controls[deApply], err == nil)
	displayEnable(w.controls[deOK], err == nil)
}

func profileSizeLayout(w *displayEditor, fields func(...int), textRow func(int, int)) {
	w.preview, w.graph, w.gradient, w.rangeBar, w.nodeBand = RECT{}, RECT{}, RECT{}, RECT{}, RECT{}
	mode := d.SectionSizing(displaySelection(w.controls[profileSizeMode]))
	xUnit, yUnit := "m", "ms"
	if n := displaySelection(w.controls[profileSizeXUnit]); n >= 0 && n <= 3 {
		xUnit = []string{"m", "km", "道", "编号"}[n]
	}
	if displaySelection(w.controls[profileSizeYUnit]) == 1 {
		yUnit = "s"
	}
	switch mode {
	case d.SectionEndpoints:
		for _, f := range []struct {
			id   int
			text string
		}{{profileSizeXStart, "横向起点 (" + xUnit + ")"}, {profileSizeXEnd, "横向止点 (" + xUnit + ")"}, {profileSizeYStart, "绝对时间起点 (" + yUnit + ")"}, {profileSizeYEnd, "绝对时间止点 (" + yUnit + ")"}} {
			setText(w.labels[f.id], f.text)
		}
	case d.SectionSpan, d.SectionScale:
		if mode == d.SectionScale {
			xUnit += "/cm"
			yUnit += "/cm"
		}
		setText(w.labels[profileSizeXEnd], "横向大小 ("+xUnit+")")
		setText(w.labels[profileSizeYEnd], "纵向大小 ("+yUnit+")")
	}
	fields(profileSizeMode, profileSizeLine)
	fields(profileSizeXUnit, profileSizeYUnit)
	if mode == d.SectionEndpoints {
		fields(profileSizeXStart, profileSizeXEnd)
		fields(profileSizeYStart, profileSizeYEnd)
	} else {
		fields(profileSizeXEnd, profileSizeYEnd)
	}
	textRow(profileSizeSpacing, 2)
	textRow(profileSizePreview, 3)
}

func profileSizeCommand(w *displayEditor, id, code int) bool {
	if id < profileSizeMode || id > profileSizePreview {
		return false
	}
	if !w.profileSize || w.loading {
		return true
	}
	if id == profileSizeMode && code == 1 {
		w.loading = true
		mode := d.SectionSizing(displaySelection(w.controls[profileSizeMode]))
		xu := displaySelection(w.controls[profileSizeXUnit])
		if mode != d.SectionEndpoints && xu == 3 {
			pSendMessageW.Call(w.controls[profileSizeXUnit], CB_SETCURSEL, 2, 0)
		}
		for _, n := range []int{profileSizeXStart, profileSizeXEnd, profileSizeYStart, profileSizeYEnd} {
			setText(w.controls[n], "")
		}
		w.loading = false
		displayLayoutEditor(w)
	}
	if (id == profileSizeXUnit || id == profileSizeYUnit) && code == 1 {
		w.loading = true
		ids := []int{profileSizeXStart, profileSizeXEnd}
		if id == profileSizeYUnit {
			ids = []int{profileSizeYStart, profileSizeYEnd}
		}
		for _, n := range ids {
			setText(w.controls[n], "")
		}
		w.loading = false
		displayLayoutEditor(w)
	}
	// Read a newly typed explicit line at focus loss, not at every intermediate
	// keystroke. The current line's geometry does not need new amplitude I/O.
	if id != profileSizeLine || code == 0x0200 {
		profileRefreshSizePreview(w)
	}
	return true
}

func profileCommitSizeEditor(w *displayEditor, close bool) {
	p, err := profileParseSize(w)
	if err == nil {
		err = profileApplySizePlan(p, true)
	}
	if err != nil {
		setText(w.status, err.Error())
		return
	}
	old := profileFixedScales[w.owner]
	if old != nil && old.timer != nil {
		old.timer.Stop()
	}
	config := profileSizeDraft{mode: d.SectionScale}
	if old != nil && old.path == p.v.file.Info.Path && old.mode == p.v.lineMode {
		config = old.q
	}
	if p.q.changeX {
		config.changeX, config.xUnit, config.x = p.q.mode == d.SectionScale, p.q.xUnit, p.q.x
	}
	if p.q.changeY {
		config.changeY, config.yUnit, config.y = p.q.mode == d.SectionScale, p.q.yUnit, p.q.y
	}
	if config.changeX || config.changeY {
		profileFixedScales[w.owner] = &profileFixedScale{path: p.v.file.Info.Path, mode: p.v.lineMode, q: config}
	} else {
		delete(profileFixedScales, w.owner)
	}
	setText(w.status, "已应用显示大小。")
	if close {
		displayDestroyEditor(w)
	}
}
