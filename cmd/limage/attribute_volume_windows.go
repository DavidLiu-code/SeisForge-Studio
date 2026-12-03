//go:build windows

package main

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	d "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
	workspacecore "github.com/DavidLiu-code/SeisForge-Studio/internal/workspace"
)

const volumeAttributeControlID = 27881
const wmVolumeAttributeReady = WM_USER + 343

const (
	volumeAttributeRaw = iota
	volumeAttributeOnly
	volumeAttributeFusion
	volumeAttributeSplit
)

var volumeAttributeModeNames = []string{"翻看 · 输入地震", "翻看 · 属性结果", "当前切片融合 · 50%", "输入／属性双联"}

type volumeAttributeSelection struct {
	location attributeLocation
	index    int
	us       int64
}

type volumeAttributeFrameKey struct {
	result              *attributeResult
	clock               segy.TraceSampleClock
	first, last, sample int
	il, xl              int32
	mode                int
	mapping             string
	inputPointers       [3]*byte // identity only, background receives copies
	owner               uintptr
	generation          int64
	dimensions          [2]int
	patches             [4]*attributeResult
}

type volumeAttributeFrame struct {
	key    volumeAttributeFrameKey
	panels [3]comparePanel
}

var volumeAttribute struct {
	control      uintptr
	result       *attributeResult
	mode         int
	previousMode int
	paintMap     *d.ColorMapping
	anchor       *volumeAttributeSelection
	key          volumeAttributeFrameKey
	frames       [3]*volumeAttributeFrame
	ready        chan volumeAttributeFrame
	cancel       context.CancelFunc
	lastRead     time.Time
}

// Only the UI thread sets this during the synchronous workspace switch. The
// volume adapter copies the source before starting its background preparation.
var volumeAttributeOpenIntent *attributeResult

func attributeOpenVolume() bool {
	r := attributeCurrentResult()
	if !attributeViewIsOpen() || r == nil {
		return false
	}
	if !volumeAttributeCompatible(r) {
		setText(cc.status, "三维联动需要物理 SEG-Y 的单来源体属性；请选择「整个三维网格」或「计算选定三维范围」。")
		return true
	}
	var anchor *volumeAttributeSelection
	if q := attributeView.pin; q.valid {
		anchor = &volumeAttributeSelection{location: q.location, us: q.us}
	}
	// A retired/hidden scene can have a live HWND and Readers. Reusing it
	// outside the active 3-D generation would drop the next WM_VOLUME_READY.
	if application != nil && volumeHwnd != 0 && phase1VolumeResultCurrent() {
		scene := captureVolumeSceneState()
		if volumeCompareMode {
			scene = volumeScenes[0]
		}
		if volumeAttributeMatchesScene(r, scene) {
			if volumeCompareMode {
				// Park B without loading it again or changing the 2-D catalog.
				startVolumeCompare()
			}
			volumeAttributeSetResult(r, volumeAttributeSplit)
			volumeAttribute.anchor = anchor
			volumeAttributePositionOnReady()
			pShowWindow.Call(volumeHwnd, SW_SHOW)
			pSetForeground.Call(volumeHwnd)
			return true
		}
	}
	if err := openAttributeVolumeWorkspace(r); err != nil {
		setText(cc.status, "打开三维属性对比失败："+err.Error())
		return true
	}
	volumeAttributeSetResult(r, volumeAttributeSplit)
	volumeAttribute.anchor = anchor
	volumeAttributePositionOnReady()
	return true
}

func openAttributeVolumeWorkspace(r *attributeResult) error {
	s := r.Sources[0]
	// Reject an already replaced/edited source before changing either window.
	// The preparation worker verifies again using its own independent Reader.
	f, err := segy.Open(s.Path)
	if err != nil {
		return err
	}
	_, checkErr := viewFilterSourceIdentity(f, s.Path, s.source.identity)
	closeErr := f.Close()
	if checkErr != nil {
		return fmt.Errorf("无法核对当前属性输入，请重新计算: %w", checkErr)
	}
	if closeErr != nil {
		return closeErr
	}
	if application == nil {
		if err := initializePhase1Application(); err != nil {
			return err
		}
	}
	// Route the actual attribute source, not the 2-D workspace's A: a
	// physically loaded B can also be the input. Opening through the 3-D
	// adapter establishes the generation needed by handleVolumeReady.
	old := volumeAttributeOpenIntent
	volumeAttributeOpenIntent = r
	defer func() { volumeAttributeOpenIntent = old }()
	_, err = application.OpenPath(workspacecore.Kind3D, s.Path)
	return err
}

func volumeAttributeCompatible(r *attributeResult) bool {
	return r != nil && attributeScopeVolume(r.Scope) && !r.TraceOrder && !r.Paired && !attributeViewGuided(r) &&
		!r.Depth && !isPoststackArtifactResult(r.Sources[0].Path)
}

func volumeAttributeSetResult(r *attributeResult, mode int) {
	if r != volumeAttribute.result {
		volumeAttributeClearFrame()
		volumeAttributeResetCoverage()
	}
	volumeAttribute.result = r
	volumeAttributeSetMode(mode)
}

func volumeAttributeSetMode(mode int) {
	if mode < 0 || mode >= len(volumeAttributeModeNames) {
		return
	}
	if volumeAttribute.mode != mode {
		volumeAttribute.previousMode, volumeAttribute.mode = volumeAttribute.mode, mode
		volumeAttributeCancelPaint()
	}
	volumeAttributeControlVisibility()
	invalidateVolumeBase()
}

func volumeAttributeSplitActive() bool {
	return volumeAttributeApplicable() && volumeAttribute.mode == volumeAttributeSplit && volumeFocusPanel < 0
}

func volumeAttributeSplitRects(width, height, dpi int) (out [2]RECT) {
	return volumeAttributeSplitRectsBelow(width, height, dpi, 0)
}

func volumeAttributeSplitTitleBand(dpi, statusBottom int) (top, bottom int) {
	px := func(n float64) int { return displayPixelDIP(n, dpi) }
	// The volume status is a native child. A title painted behind that child
	// is clipped by WS_CLIPCHILDREN regardless of its text flags.
	if statusBottom <= 0 {
		statusBottom = px(82)
	}
	top = statusBottom + px(5)
	return top, top + px(22)
}

func volumeAttributeStatusBottom() int {
	if volumeHwnd == 0 || vc.status == 0 {
		return 0
	}
	var bounds RECT
	if ok, _, _ := algorithmGetWindowRect.Call(vc.status, uintptr(unsafe.Pointer(&bounds))); ok == 0 {
		return 0
	}
	p := POINT{X: bounds.Left, Y: bounds.Bottom}
	if ok, _, _ := pScreenToClient.Call(volumeHwnd, uintptr(unsafe.Pointer(&p))); ok == 0 {
		return 0
	}
	return int(p.Y)
}

func volumeAttributeSplitRectsBelow(width, height, dpi, statusBottom int) (out [2]RECT) {
	px := func(n float64) int { return displayPixelDIP(n, dpi) }
	outer := min(px(42), width/12)
	axis := min(px(30), width/24)
	legend := min(px(105), width/5)
	// Keep the gap between decorations small; reserve the attr label/legend
	// only on the outside, and make both data viewports pixel-identical.
	gap := px(16) + axis
	_, titleBottom := volumeAttributeSplitTitleBand(dpi, statusBottom)
	top, bottom := titleBottom+px(4), px(26)
	each := max(1, (width-outer*2-gap-legend)/2)
	for i := range out {
		left := outer + i*(each+gap)
		out[i] = RECT{Left: int32(left), Top: int32(top), Right: int32(left + each), Bottom: int32(max(top+1, height-bottom))}
	}
	return
}

func volumeAttributeSceneAt(x, y int) (RECT, bool) {
	w, h := clientSize(volumeHwnd)
	for _, r := range volumeAttributeSplitRectsBelow(w, h, displayDPI(volumeHwnd), volumeAttributeStatusBottom()) {
		if comparePointInRect(x, y, r) {
			return r, true
		}
	}
	return RECT{}, false
}

func volumeAttributeFlatRects(area RECT, dpi int) (out [3]RECT) {
	// The small views on each side still share the same physical axis and
	// orientation as the established volume orthoslice renderer. Give each
	// cut its own left label gutter: in the usual viewport an endpoint label
	// must not be painted over the previous cut's raster.
	w, h := rectWH(area)
	pad := volumeAttributeFlatAxisGutter(w, dpi)
	top, bottom := displayPixelDIP(25, dpi), displayPixelDIP(25, dpi)
	each := max(1, (w-pad*3)/3)
	for i := range out {
		l := area.Left + int32(pad+i*(each+pad))
		out[i] = RECT{Left: l, Top: area.Top + int32(top), Right: l + int32(each), Bottom: area.Top + int32(max(top+1, h-bottom))}
	}
	return
}

func volumeAttributeFlatAxisGutter(width, dpi int) int {
	return min(displayPixelDIP(60, dpi), max(0, (width-3)/7))
}

func volumeAttributeFlatSliceTitle(title string) string {
	// The group heading already identifies the attribute and the legend shows
	// its unit. Reserve each smaller cut's title for its direction/location.
	cut, _, _ := strings.Cut(title, " · ")
	return cut
}

func drawVolumeAttributeSplit(hdc uintptr) {
	w, h := clientSize(volumeHwnd)
	dpi := displayDPI(volumeHwnd)
	statusBottom := volumeAttributeStatusBottom()
	titleTop, titleBottom := volumeAttributeSplitTitleBand(dpi, statusBottom)
	for side, r := range volumeAttributeSplitRectsBelow(w, h, dpi, statusBottom) {
		func() {
			volumeRenderRectOverride = &r
			displayVolumeDrawingSide = side
			defer func() { volumeRenderRectOverride = nil; displayVolumeDrawingSide = -1 }()
			title := "输入地震 · " + shortPath(volumeAttribute.result.Sources[0].Path, 31)
			if side == 1 {
				restore := volumeAttributePaintSetup()
				defer restore()
				title = "属性 · " + attributeViewTitle(volumeAttribute.result)
				if volumeAttribute.paintMap == nil {
					title += "（正在准备，暂显示输入）"
				}
			}
			drawVolumeViewport(hdc)
			drawAxisText(hdc, title, int(r.Left), titleTop, int(r.Right), titleBottom, DT_CENTER|DT_VCENTER|0x0800 /* DT_NOPREFIX */)
		}()
	}
}

func volumeAttributeSelectionChanged(r *attributeResult) {
	// For the same measured source, only replace the color textures; the
	// existing volume camera and intersections stay put.
	old := volumeAttribute.result
	if !volumeAttributeApplicable() || r == old || !volumeAttributeCompatible(r) ||
		r.Sources[0].mapBytes != old.Sources[0].mapBytes || r.Sources[0].Dataset != old.Sources[0].Dataset || volumeF == nil {
		return
	}
	s := r.Sources[0]
	if _, err := viewFilterSourceIdentity(volumeF, s.Path, s.source.identity); err != nil {
		return
	}
	volumeAttributeSetResult(r, volumeAttribute.mode)
}

func volumeAttributeUnlink() {
	if volumeAttribute.result == nil {
		return
	}
	volumeAttributeClearFrame()
	volumeAttributeResetCoverage()
	volumeAttribute.result, volumeAttribute.anchor = nil, nil
	volumeAttributeControlVisibility()
	invalidateVolumeBase()
}

func volumeAttributeFollowProfile(r *attributeResult, point attributeViewPoint) {
	if r != volumeAttribute.result || !point.valid || !volumeAttributeApplicable() || volumeF == nil || volumeG == nil {
		return
	}
	ax := activeVolumeSampleClock()
	if ax.IntervalUS <= 0 {
		return
	}
	q, ok := volumeAttributePick(volumeG, ax, volumeSampleMin, volumeSampleMax, float64(point.location.IL), float64(point.location.XL),
		float64(point.us-ax.OriginUS)/float64(ax.IntervalUS))
	if !ok {
		return
	}
	volumeAttribute.anchor = &q
	volumeAttributePosition(q)
	updateVolumeStatusLine(volumeAttributeReadout(q))
}

func volumeAttributeApplicable() bool {
	r := volumeAttribute.result
	return volumeHwnd != 0 && r != nil && !volumeCompareMode && (volumePath == "" || attributeDatasetPath(volumePath) == attributeDatasetPath(r.Sources[0].Path))
}

func volumeAttributeSource(path string, side int) *attributeSourceChoice {
	r := volumeAttributeOpenIntent
	if r == nil {
		r = volumeAttribute.result
	}
	if side != 0 || r == nil || attributeDatasetPath(path) != attributeDatasetPath(r.Sources[0].Path) {
		return nil
	}
	s := r.Sources[0]
	if s.mapBytes.il < 1 || s.mapBytes.xl < 1 {
		return nil
	}
	return &s
}

func volumeAttributeCreateControls() {
	volumeAttribute.control = createCtrl(volumeHwnd, "COMBOBOX", "三维属性对比布局", WS_CHILD|WS_TABSTOP|CBS_DROPDOWNLIST|CBS_HASSTRINGS, 686, 35, 137, 146, volumeAttributeControlID)
	displayEditorCombo(volumeAttribute.control, volumeAttributeModeNames, volumeAttribute.mode)
	volumeAttributeControlVisibility()
}

func volumeAttributeMatchesScene(r *attributeResult, scene volumeSceneState) bool {
	if !volumeAttributeCompatible(r) || !scene.valid || scene.f == nil || scene.g == nil {
		return false
	}
	s := r.Sources[0]
	if attributeDatasetPath(s.Path) != attributeDatasetPath(scene.path) ||
		s.mapBytes.il != scene.g.InlineByte || s.mapBytes.xl != scene.g.CrosslineByte {
		return false
	}
	_, err := viewFilterSourceIdentity(scene.f, s.Path, s.source.identity)
	return err == nil
}

func volumeAttributePublishForVolume(r *attributeResult) bool {
	if volumeHwnd == 0 || volumeF == nil {
		return false
	}
	scene := captureVolumeSceneState()
	if volumeCompareMode {
		scene = volumeScenes[0]
	}
	if !volumeAttributeMatchesScene(r, scene) {
		return false
	}
	if volumeCompareMode {
		startVolumeCompare()
	}
	mode := volumeAttributeSplit
	if volumeAttributeApplicable() {
		mode = volumeAttribute.mode
	}
	volumeAttributeSetResult(r, mode)
	return true
}

func volumeAttributeInvalidateMapping(r *attributeResult) {
	if r == volumeAttribute.result && volumeAttributeApplicable() {
		invalidateVolumeBase()
	}
}

func showVolumeCompareMenu() {
	h, _, _ := displayCreatePopup.Call()
	if h == 0 {
		return
	}
	defer displayDestroyMenu.Call(h)
	item := func(menu, id, flags uintptr, title string) {
		displayAppendMenu.Call(menu, flags, id, uintptr(unsafe.Pointer(u16(title))))
	}
	if volumeCompareMode {
		item(h, 1, 0, "退出地震 A/B 对比")
	} else {
		item(h, 1, 0, "地震 A/B 对比")
	}
	if volumeAttributeApplicable() {
		item(h, 4, 0, "退出属性对比")
	}
	at, _, _ := displayCreatePopup.Call()
	if at == 0 {
		return
	}
	item(h, at, 0x10 /* MF_POPUP */, "属性对比")
	item(at, 2, 0, "计算属性…")
	var results []*attributeResult
	scene := volumeScenes[0]
	if !volumeCompareMode && volumeF != nil {
		scene = captureVolumeSceneState()
	}
	for i := len(attributeWorkspace.items) - 1; i >= 0; i-- {
		r := attributeWorkspace.items[i]
		if volumeAttributeMatchesScene(r, scene) {
			flag := uintptr(0)
			if r == volumeAttribute.result {
				flag = 0x8 /* MF_CHECKED */
			}
			item(at, uintptr(100+len(results)), flag, attributeViewTitle(r)+" · "+r.ID)
			results = append(results, r)
		}
	}
	if len(results) == 0 {
		item(at, 3, 0x1 /* MF_GRAYED */, "此数据暂无可以三向切片的属性结果")
	}
	if r := volumeAttribute.result; r != nil && volumeAttributeApplicable() {
		layout, _, _ := displayCreatePopup.Call()
		if layout != 0 {
			item(h, layout, 0x10, "属性对比布局")
			for i, name := range volumeAttributeModeNames {
				flag := uintptr(0)
				if volumeAttribute.mode == i {
					flag = 0x8
				}
				item(layout, uintptr(20+i), flag, name)
			}
		}
	}
	var rc RECT
	algorithmGetWindowRect.Call(vc.compare, uintptr(unsafe.Pointer(&rc)))
	cmd, _, _ := displayTrackPopup.Call(h, 0x0102, uintptr(rc.Left), uintptr(rc.Bottom), 0, volumeHwnd, 0)
	switch {
	case cmd == 1:
		if volumeAttributeApplicable() {
			volumeAttributeUnlink()
		}
		startVolumeCompare()
	case cmd == 4:
		volumeAttributeUnlink()
		updateVolumeStatusLine("已退出属性对比；原始地震与已加载的 B 保持不变")
	case cmd == 2:
		if !showAttributeDialogForVolume(volumeHwnd) {
			updateVolumeStatusLine("请在二维剖面中打开相同资料；然后在「属」中计算单来源三维属性。")
		}
	case cmd >= 20 && cmd < 20+uintptr(len(volumeAttributeModeNames)):
		volumeAttributeSetMode(int(cmd - 20))
	case cmd >= 100 && int(cmd-100) < len(results):
		if volumeAttributePublishForVolume(results[cmd-100]) {
			updateVolumeStatusLine("属性对比：单击定位三向切面，Ctrl+1/2/3 翻看输入、属性及融合")
		}
	}
}

func volumeAttributeDrawLegend(dc uintptr, area RECT, m d.ColorMapping) {
	dpi := displayDPI(volumeHwnd)
	metrics := displayMetrics(dc, dpi)
	in := displayPlotInput{Color: &m, LegendTitle: displayColorTitle(m)}
	fonts, release := displayCompareTypographyFor(dc, dpi, in, 11)
	defer release()
	px := func(n float64) int32 { return int32(displayPixelDIP(n, dpi)) }
	l, b := area.Right+px(7), area.Bottom-px(12)
	t := area.Top + int32(2*max(1, fonts.ColorTitle.Height)) + px(8)
	out := displayPlotLayout{StableLegend: true, Metrics: metrics, Typography: fonts, LegendTitle: in.LegendTitle,
		ColorGradient: RECT{Left: l, Top: t, Right: l + px(14), Bottom: b},
		ColorRegion:   RECT{Left: l, Top: area.Top + px(4), Right: clientRect(volumeHwnd).Right - px(3), Bottom: area.Bottom}}
	out.ColorTicks = displayEqualColorTicks(fonts.ColorTick, m, int(b-t))
	displayDrawMeasuredCompareColorbar(dc, out, m)
}

func volumeAttributeControlVisibility() {
	if volumeAttribute.control == 0 {
		return
	}
	if volumeAttributeApplicable() {
		pSendMessageW.Call(volumeAttribute.control, CB_SETCURSEL, uintptr(volumeAttribute.mode), 0)
		pShowWindow.Call(volumeAttribute.control, SW_SHOWNA)
	} else {
		pShowWindow.Call(volumeAttribute.control, SW_HIDE)
	}
}

func volumeAttributeCancelPaint() {
	if volumeAttribute.cancel != nil {
		volumeAttribute.cancel()
	}
	volumeAttribute.key, volumeAttribute.ready, volumeAttribute.cancel = volumeAttributeFrameKey{}, nil, nil
}

func volumeAttributeClearFrame() {
	volumeAttributeCancelPaint()
	volumeAttribute.frames = [3]*volumeAttributeFrame{}
}

func volumeAttributeReset() {
	volumeAttributeClearFrame()
	volumeAttributeResetCoverage()
	volumeAttribute.control, volumeAttribute.mode, volumeAttribute.previousMode = 0, 0, 0
	volumeAttribute.result, volumeAttribute.anchor = nil, nil
}

func volumeAttributeMatch(g *segy.GeometryIndex, il, xl float64) (attributeLocation, bool) {
	if g == nil {
		return attributeLocation{}, false
	}
	inline, okI := profileTraceAtX(g.InlineValues, il, d.KnownGridStep(g.InlineValues))
	crossline, okX := profileTraceAtX(g.CrosslineValues, xl, d.KnownGridStep(g.CrosslineValues))
	q := attributeLocation{IL: inline, XL: crossline}
	if !okI || !okX {
		return q, false
	}
	_, ok := g.TraceAt(inline, crossline)
	return q, ok
}

func volumeAttributePick(g *segy.GeometryIndex, clock segy.TraceSampleClock, lo, hi int, il, xl, k float64) (volumeAttributeSelection, bool) {
	q, ok := volumeAttributeMatch(g, il, xl)
	if !ok || clock.IntervalUS <= 0 || clock.SampleCount < 1 || !seismicFinite(k) {
		return volumeAttributeSelection{}, false
	}
	i := int(math.Round(k))
	if i < maxInt(lo, 0) || i > minInt(hi, clock.SampleCount-1) {
		return volumeAttributeSelection{}, false
	}
	return volumeAttributeSelection{q, i, clock.OriginUS + int64(i)*int64(clock.IntervalUS)}, true
}

func volumeAttributeAtPixel(mx, my int) (volumeAttributeSelection, bool) {
	p := volumePanelAtPoint(mx, my)
	if p < 0 {
		return volumeAttributeSelection{}, false
	}
	il, xl, k, ok := volumeWorldAtPixel(p, mx, my)
	if !ok {
		return volumeAttributeSelection{}, false
	}
	return volumeAttributePick(volumeG, activeVolumeSampleClock(), volumeSampleMin, volumeSampleMax, il, xl, k)
}

func volumeAttributeReadout(q volumeAttributeSelection) string {
	r := volumeAttribute.result
	if r == nil {
		return ""
	}
	row := volumeAttributeRow(r, volumeAttributeCoverage.patches, q.location, q.us)
	amp, value, _, ampOK, valueOK := row.sampleAt(q.us)
	f := func(v float64, ok bool) string {
		if !ok {
			return "—"
		}
		return d.FormatCompactNumber(v)
	}
	tail := attributeViewSpatialText(r, row, q.us, false)
	if row == nil && !volumeAttributeResultCovers(r, q.location, q.us) {
		tail = " · 未覆盖（单击定位可请求计算）"
		if volumeAttributeCoverage.note != "" {
			tail = " · " + volumeAttributeCoverage.note
		}
	}
	return fmt.Sprintf("IL %d / XL %d · %s · 输入 %s · %s %s %s%s", q.location.IL, q.location.XL, formatAdaptiveTimeMS(float64(q.us)/1000), f(amp, ampOK), attributeViewKindName(r.Spec.Kind), f(value, valueOK), attributeViewUnit(r), tail)
}

func volumeAttributePosition(q volumeAttributeSelection) {
	if q.location.IL != volumeIL {
		volumeIL = q.location.IL
		renderVolumeInline()
	}
	if q.location.XL != volumeXL {
		volumeXL = q.location.XL
		renderVolumeCrossline()
	}
	if q.index != volumeSample {
		loadVolumeTimeSlice(q.index)
	}
	updateVolumeControls()
	volumeCrossIL, volumeCrossXL, volumeCrossSample = float64(q.location.IL), float64(q.location.XL), float64(q.index)
	volumeCrossValid = true
	invalidateVolumeBase()
}

func volumeAttributePositionOnReady() {
	volumeAttributeControlVisibility()
	if !volumeAttributeApplicable() || volumeF == nil || volumeG == nil || volumeAttribute.anchor == nil {
		return
	}
	q := *volumeAttribute.anchor
	ax := activeVolumeSampleClock()
	if ax.IntervalUS <= 0 {
		return
	}
	if v, ok := volumeAttributePick(volumeG, ax, volumeSampleMin, volumeSampleMax, float64(q.location.IL), float64(q.location.XL), float64(q.us-ax.OriginUS)/float64(ax.IntervalUS)); ok {
		volumeAttribute.anchor = &v
		volumeAttributePosition(v)
	}
}

func volumeAttributeMouse(mx, my int, click, trace bool) bool {
	if !volumeAttributeApplicable() || volumeF == nil || volumeG == nil {
		return false
	}
	q, ok := volumeAttributeAtPixel(mx, my)
	if !ok {
		if volumePanelAtPoint(mx, my) >= 0 && (click || time.Since(volumeAttribute.lastRead) >= 40*time.Millisecond) {
			volumeCrossValid = false
			volumeAttribute.lastRead = time.Now()
			updateVolumeStatusLine("当前位置没有实际 IL／XL 道或时间覆盖")
			return click
		}
		return false
	}
	if !click {
		volumeCrossIL, volumeCrossXL, volumeCrossSample = float64(q.location.IL), float64(q.location.XL), float64(q.index)
		volumeCrossValid = true
		if time.Since(volumeAttribute.lastRead) >= 40*time.Millisecond {
			volumeAttribute.lastRead = time.Now()
			updateVolumeStatusLine(volumeAttributeReadout(q))
		}
		return false
	}
	volumeAttribute.anchor = &q
	volumeAttributePosition(q)
	if r := volumeAttribute.result; r != nil && compareHwnd == attributeWorkspace.owner {
		attributeView.pin = attributeViewPoint{location: q.location, us: q.us, coord: q.location.XL, valid: true}
		if compareMode == 1 {
			attributeView.pin.coord = q.location.IL
		}
		if compareTD != nil && (compareMode == 0 || compareMode == 1) {
			line := q.location.IL
			if compareMode == 1 {
				line = q.location.XL
			}
			if line != compareLineCoord {
				if i, found := compareLineRank(compareNavigationLines(compareTD, compareMode), line); found {
					startLoadComparePosition(i)
				}
			}
		}
		invalidateCompareOverlayAll()
		if trace {
			if row := volumeAttributeRow(r, volumeAttributeCoverage.patches, q.location, q.us); row != nil {
				for _, patch := range volumeAttributeCoverage.patches {
					if !volumeAttributeResultCovers(r, q.location, q.us) && volumeAttributeResultCovers(patch, q.location, q.us) {
						r = patch
						break
					}
				}
				attributeOpenTraceForComponent(r, attributeView.pin, 0)
			}
		}
	}
	updateVolumeStatusLine(volumeAttributeReadout(q))
	return true
}

func volumeAttributeTexture(ctx context.Context, key volumeAttributeFrameKey, g *segy.GeometryIndex, panel int, raw comparePanel, m d.ColorMapping) comparePanel {
	const limit = 768
	w, h := clampInt(raw.w, 2, limit), clampInt(raw.h, 2, limit)
	if raw.w < 2 || raw.h < 2 {
		w, h = 300, 300
	}
	out := comparePanel{w: w, h: h, title: raw.title + " · " + attributeViewTitle(key.result), bgra: make([]byte, 4*w*h)}
	b := g.Bounds()
	xs, ys := g.CrosslineValues, g.InlineValues
	xStep, yStep := d.KnownGridStep(xs), d.KnownGridStep(ys)
	xLoc, yLoc := make([]int32, w), make([]int32, h)
	xOK, yOK := make([]bool, w), make([]bool, h)
	for x := range xLoc {
		f := float64(x) / float64(w-1)
		if panel == 1 {
			xLoc[x], xOK[x] = profileTraceAtX(ys, float64(b.InlineMin)+f*float64(b.InlineMax-b.InlineMin), yStep)
		} else {
			xLoc[x], xOK[x] = profileTraceAtX(xs, float64(b.CrosslineMin)+f*float64(b.CrosslineMax-b.CrosslineMin), xStep)
		}
	}
	for y := range yLoc {
		f := float64(y) / float64(h-1)
		yLoc[y], yOK[y] = profileTraceAtX(ys, float64(b.InlineMin)+f*float64(b.InlineMax-b.InlineMin), yStep)
	}
	for y := range h {
		if ctx.Err() != nil {
			return comparePanel{}
		}
		for x := range w {
			loc, index := attributeLocation{IL: key.il, XL: xLoc[x]}, key.sample
			switch panel {
			case 0:
				index = key.first + int(math.Round(float64(y*(key.last-key.first))/float64(h-1)))
			case 1:
				loc = attributeLocation{IL: xLoc[x], XL: key.xl}
				index = key.first + int(math.Round(float64(y*(key.last-key.first))/float64(h-1)))
			case 2:
				loc.IL = yLoc[y]
			}
			pos := 4 * (y*w + x)
			c := d.RGB{R: 244, G: 246, B: 248}
			var orig []byte
			if key.mode == volumeAttributeFusion && len(raw.bgra) == 4*raw.w*raw.h && raw.w > 0 && raw.h > 0 {
				k := 4 * (y*(raw.h-1)/(h-1)*raw.w + x*(raw.w-1)/(w-1))
				orig = raw.bgra[k : k+4]
				c = d.RGB{R: orig[2], G: orig[1], B: orig[0]}
			}
			if xOK[x] && (panel != 2 || yOK[y]) {
				us := key.clock.OriginUS + int64(index)*int64(key.clock.IntervalUS)
				row := volumeAttributeRow(key.result, key.patches, loc, us)
				_, v, _, _, ok := row.sampleAt(us)
				if ok {
					c = m.ColorAt(v)
					if orig != nil {
						c = d.RGB{R: uint8((int(c.R) + int(orig[2])) / 2), G: uint8((int(c.G) + int(orig[1])) / 2), B: uint8((int(c.B) + int(orig[0])) / 2)}
					}
				}
			}
			out.bgra[pos], out.bgra[pos+1], out.bgra[pos+2], out.bgra[pos+3] = c.B, c.G, c.R, 255
		}
	}
	return out
}

func volumeAttributePaintSetup() func() {
	if !volumeAttributeApplicable() || volumeF == nil || volumeG == nil {
		return func() {}
	}
	volumeAttributePrefetch()
	if volumeAttribute.mode == volumeAttributeRaw {
		return func() {}
	}
	r := volumeAttribute.result
	m := attributeColorMapping(r, 1, false)
	inputs := [3]comparePanel{volumeInline, volumeCrossline, volumeTime}
	w, h := clientSize(volumeHwnd)
	key := volumeAttributeFrameKey{result: r, clock: activeVolumeSampleClock(), first: volumeSampleMin, last: volumeSampleMax, sample: volumeSample, il: volumeIL, xl: volumeXL, mode: volumeAttributeTextureMode(), mapping: fmt.Sprintf("%#v", m), owner: volumeHwnd, generation: atomic.LoadInt64(&volumeGen), dimensions: [2]int{w, h}, patches: volumeAttributeCoverage.patches}
	if key.mode == volumeAttributeFusion {
		for i, p := range inputs {
			if len(p.bgra) > 0 {
				key.inputPointers[i] = &p.bgra[0]
			}
		}
	}
	if frame := volumeAttribute.frames[key.mode]; frame != nil && frame.key == key {
		volumeInline, volumeCrossline, volumeTime = frame.panels[0], frame.panels[1], frame.panels[2]
		volumeAttribute.paintMap = &m
		return func() {
			volumeInline, volumeCrossline, volumeTime = inputs[0], inputs[1], inputs[2]
			volumeAttribute.paintMap = nil
		}
	}
	if volumeAttribute.key != key {
		if volumeAttribute.cancel != nil {
			volumeAttribute.cancel()
		}
		ctx, cancel := context.WithCancel(context.Background())
		ch := make(chan volumeAttributeFrame, 1)
		volumeAttribute.key, volumeAttribute.cancel, volumeAttribute.ready = key, cancel, ch
		g := volumeG // immutable geometry index retained by the request
		frozen := inputs
		for i := range frozen {
			if key.mode == volumeAttributeFusion {
				frozen[i].bgra = slices.Clone(frozen[i].bgra)
			} else {
				frozen[i].bgra = nil
			}
		}
		go func() {
			var f volumeAttributeFrame
			f.key = key
			var wg sync.WaitGroup
			for i := range frozen {
				wg.Add(1)
				go func() { defer wg.Done(); f.panels[i] = volumeAttributeTexture(ctx, key, g, i, frozen[i], m) }()
			}
			wg.Wait()
			if ctx.Err() == nil {
				ch <- f
				pPostMessageW.Call(key.owner, wmVolumeAttributeReady, 0, 0)
			}
		}()
		status := fmt.Sprintf("正在绘制属性切面 · IL %d / XL %d · %s", volumeIL, volumeXL, formatAdaptiveTimeMS(volumeActiveTimeUS(float64(volumeSample))/1000))
		if volumeAttributeCoverage.note != "" {
			status += " · " + volumeAttributeCoverage.note
		}
		updateVolumeStatusLine(status)
	}
	// Never display pixels from a different slice or a different attribute.
	// The base renderer stays available while the current textures prepare.
	return func() {}
}

func volumeAttributeFinish() {
	select {
	case f := <-volumeAttribute.ready:
		if f.key == volumeAttribute.key && f.key.owner == volumeHwnd && f.key.mode == volumeAttributeTextureMode() &&
			f.key.generation == atomic.LoadInt64(&volumeGen) && volumeAttributeApplicable() {
			volumeAttribute.frames[f.key.mode] = &f
			if volumeAttribute.anchor != nil {
				updateVolumeStatusLine(volumeAttributeReadout(*volumeAttribute.anchor))
			} else {
				updateVolumeStatusLine("属性切面已就绪 · 单击联动三向切面，双击查看单道")
			}
			invalidateVolumeBase()
		}
	default:
	}
}

func volumeAttributeTextureMode() int {
	if volumeAttribute.mode == volumeAttributeSplit {
		return volumeAttributeOnly
	}
	return volumeAttribute.mode
}
