//go:build windows

package main

import (
	"context"
	"fmt"
	"math"
	"sort"
	"unsafe"

	disp "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
)

type profileCompareMode uint8

const (
	profileParallel profileCompareMode = iota
	profileFlip
	profileWipe
	profileBlend
	profileWiggle
)

const (
	profileCompareTabsID    = 5161
	profileCompareOpacityID = 5162
)

type profileCompareControls struct {
	mode                    profileCompareMode
	side, previous, opacity int
	displacement            float64
	wipeDragging            bool
	owner, tabs, slider     uintptr
	opacityLabel            uintptr
	modeLabel               uintptr
	tabSet                  int
}

var profileModes = profileCompareControls{previous: 1, opacity: 50, displacement: .5}

var profileSeismicLayout struct {
	key   displayCompareLayoutKey
	plans [3]displayPlotLayout
	valid bool
}

type profileSkins [3]struct {
	bounds disp.Range
	table  [256]disp.RGB
}

var profileRaster struct {
	frame          *viewFilterSnapshot
	w, h           int
	colors         profileSkins
	agc, rx, ry    bool
	distance       *disp.DistanceReference
	grid           float64
	waveStyle      poststackWaveStyle
	waveReference  float64
	layers         [3][]byte // A, B and residual; invalid pixels have alpha 0
	blend, wiggle  []byte
	wiggleDPI      int
	appliedOpacity int
}

func profileCompareModeValue() int { return int(profileModes.mode) }

func profileCompareTemplateMode() (mode int, opacity float64) {
	return int(profileModes.mode), float64(profileModes.opacity) / 100
}

func profileCompareApplyTemplateMode(mode int, opacity float64) {
	profileCompareApplyModeValue(mode)
	if seismicFinite(opacity) {
		profileModes.opacity = clampInt(int(math.Round(opacity*100)), 0, 100)
		if profileModes.slider != 0 {
			pSendMessageW.Call(profileModes.slider, TBM_SETPOS, 1, uintptr(profileModes.opacity))
		}
		profileCompareLayoutControls()
		invalidateCompareBase()
	}
}

func profileCompareAnchorPanel(x, y int) int { return profileComparePanelAtPixel(x, y) }

func profileCompareApplyModeValue(mode int) {
	if mode >= int(profileParallel) && mode <= int(profileWiggle) {
		profileCompareSetMode(profileCompareMode(mode))
	}
}

func profileCompareSameSpotRequested() bool {
	return !attributeViewIsOpen() && profileModes.mode != profileParallel && compareWorkspaceActive && compareActiveB() && (compareMode == 0 || compareMode == 1)
}

// The standard side-by-side Compare also needs the exact common sample grid
// when legacy derived-B assumptions no longer describe an external B.
func profileCompareParallelClockNeeded() bool {
	if _, generated := generatedPoststackSourceStart(compareBPath); generated {
		// A generated crop already carries the exact A-local offset used by
		// the native split renderer. It does not need a second snapshot to
		// show its initial residual.
		return false
	}
	return compareWorkspaceActive && compareActiveB() && compareMode != 2 &&
		compareTD != nil && compareTD.fa != nil && compareTD.fb != nil && compareTD.fb.Info.Path == compareBPath &&
		compareA.sampleDtUS > 0 && compareA.sampleDtUS == compareB.sampleDtUS &&
		(compareA.sampleOriginUS != compareB.sampleOriginUS || compareTD.fa.Info.SamplesPerTrace != compareTD.fb.Info.SamplesPerTrace)
}

func profileCompareCompositeFrame() *viewFilterSnapshot {
	if !profileCompareSameSpotRequested() {
		return nil
	}
	if profilePhysicalActive() {
		if profileFixedOverlay() {
			return profileCanvas.frame
		}
		return nil
	}
	if f := committedViewFilter(); f != nil && f.profileReady {
		return f
	}
	return nil
}

func profileCompareWaitingForViewport() bool {
	return profileCompareSameSpotRequested() && profileCompareCompositeFrame() == nil && viewFilterIsPending() && profileRaster.frame != nil &&
		viewFilterSameComparePair(profileRaster.frame.key, viewFilterCurrentKey())
}

// Index origins may differ across sides, but the common section axes currently
// describe one reference clock per side. When an individual row has a different
// clock, fail closed and preserve independent panels instead of shifting it to an
// incorrect position. The numerical exporter still uses every trace's own clock.
func profileValidateSnapshotClocks(ctx context.Context, files [2]*segy.File, f *viewFilterSnapshot) string {
	a, b := &f.rows[0], &f.rows[1]
	if a.dt <= 0 || a.dt != b.dt {
		return "A/B 采样间隔不同，不能按共同时间网格叠加"
	}
	delta := b.originUS - a.originUS
	if delta%int64(a.dt) != 0 {
		return "A/B 绝对起时不是整数样点错位，未做重采样"
	}
	offset := int(delta / int64(a.dt))
	for side, file := range files {
		row := &f.rows[side]
		for _, trace := range row.traces {
			if err := ctx.Err(); err != nil {
				return err.Error()
			}
			clock, err := profileTraceClock(file, trace)
			if err != nil {
				return fmt.Sprintf("%c 道 %d 的物理时间不可用：%v", 'A'+side, trace+1, err)
			}
			if clock.OriginUS != row.originUS || clock.IntervalUS != row.dt || clock.SampleCount <= row.last {
				return fmt.Sprintf("%c 道 %d 的真实起时、采样间隔或有效范围不同；保留并排查看", 'A'+side, trace+1)
			}
		}
	}
	if max(a.first, b.first+offset) > min(a.last, b.last+offset) {
		return "A/B 当前窗没有共同物理样点"
	}
	b.offset = offset
	return ""
}

func profileCompareSetMode(mode profileCompareMode) {
	if mode != profileParallel && !compareWorkspaceActive {
		if compareAPath == "" {
			setText(cc.status, "请先打开 A 数据。")
			return
		}
		setPoststackCompareWorkspace(true)
	}
	if profileModes.mode == mode {
		return
	}
	profileCompareCompositeCancel(compareHwnd)
	profileModes.mode = mode
	if profilePhysicalActive() {
		profileEnsurePhysicalCanvas()
	} else if profileCompareSameSpotRequested() && profileCompareCompositeFrame() == nil {
		if current := committedViewFilter(); current != nil && current.profileReason != "" {
			setText(cc.status, "保留并排查看："+current.profileReason)
		} else {
			scheduleCurrentViewFilter() // cache raw sample-domain rows; no processing result is replaced
		}
	} else if mode != profileParallel && !profileCompareSameSpotRequested() {
		setText(cc.status, "同位对比需要已加载的 A/B 时间剖面；保留并排查看。")
	}
	if mode == profileParallel {
		profileRaster.frame = nil
		profileRaster.layers = [3][]byte{}
		profileRaster.blend, profileRaster.wiggle = nil, nil
	}
	profileCompareLayoutControls()
	invalidateCompareBase()
}

func profileCompareReset() {
	profileCompareCompositeCancel(compareHwnd)
	profileModes.mode, profileModes.side, profileModes.previous = profileParallel, 0, 1
	profileModes.opacity, profileModes.displacement = 50, .5
	profileRaster.frame, profileRaster.blend, profileRaster.wiggle = nil, nil, nil
	profileRaster.layers = [3][]byte{}
	profileSeismicLayout.valid = false
	profileCompareLayoutControls()
}

func profileCompareClose() {
	profileCompareReset()
	profileModes.owner, profileModes.tabs, profileModes.slider, profileModes.opacityLabel, profileModes.modeLabel = 0, 0, 0, 0, 0
}

func profileCompareSelectSide(side int) {
	if side < 0 || side > 2 || side == profileModes.side {
		return
	}
	profileModes.previous, profileModes.side = profileModes.side, side
	numericalExportActivePanel = side
	if profileModes.tabs != 0 {
		pSendMessageW.Call(profileModes.tabs, TCM_FIRST+12, uintptr(side), 0)
	}
	invalidateCompareBase()
}

func profileCompareCompositeShortcut(h, key uintptr) bool {
	r := attributeCurrentResult()
	attr := attributeViewIsOpen() && attributeCompareFlips(r, attributeView.form)
	if h != compareHwnd || !attr && (!profileCompareSameSpotRequested() || profileModes.mode != profileFlip) {
		return false
	}
	ctrl, _, _ := poststackGetKeyState.Call(0x11)
	alt, _, _ := poststackGetKeyState.Call(0x12)
	if ctrl&0x8000 == 0 || alt&0x8000 != 0 {
		return false
	}
	selectSide, previous := profileCompareSelectSide, profileModes.previous
	if attr {
		selectSide, previous = attributeCompareSelectSide, attributeView.previous
	}
	switch key {
	case '1', '2', '3':
		selectSide(int(key - '1'))
	case 9: // Ctrl+Tab returns to the last comparison identity.
		selectSide(previous)
	default:
		return false
	}
	return true
}

func translateProfileCompareTabShortcut(target, key uintptr) bool {
	return target != 0 && (target == profileModes.tabs || profileFixedScrollbarChild(compareHwnd, target)) &&
		profileCompareCompositeShortcut(compareHwnd, key)
}

func showProfileCompareCompositeMenu(owner, control, lp uintptr) bool {
	if cc.compare == 0 || control != cc.compare {
		return false
	}
	pt := POINT{X: int32(int16(lp)), Y: int32(int16(lp >> 16))}
	if pt.X == -1 && pt.Y == -1 {
		r := clientRect(control)
		pt = POINT{X: r.Right / 2, Y: r.Bottom}
		displayClientToScreen.Call(control, uintptr(unsafe.Pointer(&pt)))
	}
	menu, _, _ := displayCreatePopup.Call()
	if menu == 0 {
		return true
	}
	defer displayDestroyMenu.Call(menu)
	cc.toolbar.popTooltip()
	add := func(id int, title string, checked, disabled bool) {
		var flags uintptr
		if checked {
			flags |= 8 // MF_CHECKED
		}
		if disabled {
			flags |= 1 // MF_GRAYED
		}
		displayAppendMenu.Call(menu, flags, uintptr(id), uintptr(unsafe.Pointer(u16(title))))
	}
	isAttr := attributeViewIsOpen()
	r := attributeCurrentResult()
	add(17, "地震对比 A／B", !isAttr, compareAPath == "")
	add(14, "属性对比 · 地震与属性", isAttr, compareAPath == "" || compareMode == 2)
	add(15, "属性提取与结果选择…", false, compareAPath == "" || compareMode == 2)
	if choices := attributeResultChoices(); compareMode != 2 && len(choices) > 0 {
		if results, _, _ := displayCreatePopup.Call(); results != 0 {
			for i, title := range choices {
				flags := uintptr(0)
				if isAttr && i == attributeWorkspace.index {
					flags = 8
				}
				displayAppendMenu.Call(results, flags, uintptr(100+i), uintptr(unsafe.Pointer(u16(title))))
			}
			displayAppendMenu.Call(menu, 0x10, results, uintptr(unsafe.Pointer(u16("选择属性结果"))))
		}
	}
	displayAppendMenu.Call(menu, 0x800, 0, 0)
	if isAttr && r != nil {
		for i, title := range attributeViewForms(r) {
			add(30+i, title, i == attributeView.form, r.Paired && (i == 3 || i == attributePairedTriple) && r.DeltaReason != "")
		}
		if attributeCompareFlips(r, attributeView.form) {
			add(10, "切回上一幅\tCtrl+Tab", false, false)
		}
	} else {
		add(11, "双联 A／B", profileModes.mode == profileParallel && !compareShowDiff, false)
		add(12, "三联 A／B／C", profileModes.mode == profileParallel && compareShowDiff, !compareHasB())
		for i, title := range []string{"选项卡／同位翻看 A／B／C", "卷帘 · 拖动分界线", "透明叠加 · 0–100%", "A 波形叠 B 变密度"} {
			mode := profileFlip + profileCompareMode(i)
			add(int(mode)+1, title, mode == profileModes.mode, false)
		}
		if profileModes.mode == profileFlip {
			add(10, "切回上一幅\tCtrl+Tab", false, false)
		}
	}
	if profileFixedLinkMenuAvailable(owner) {
		displayAppendMenu.Call(menu, 0x800, 0, 0)
		add(13, "联动位置（固定比例）", profileFixedLink(owner), false)
	}
	if attributeViewIsOpen() && !profilePhysicalActive() {
		add(16, "联动位置（属性）", attributeFitLink(), false)
	}
	command, _, _ := displayTrackPopup.Call(menu, 0x0102, uintptr(pt.X), uintptr(pt.Y), 0, owner, 0)
	switch {
	case command == 14:
		if attributeCurrentResult() == nil {
			showAttributeDialog(owner)
		} else {
			attributeSetViewOpen(true)
		}
	case command == 15:
		showAttributeDialog(owner)
	case command == 17:
		attributeSetViewOpen(false)
		if !compareWorkspaceActive {
			setPoststackCompareWorkspace(true)
		}
	case command >= 100 && command < 124:
		attributeSelectResult(int(command) - 100)
	case command >= 30 && command <= 36:
		attributeSetPresentation(int(command) - 30)
	case command == 16:
		attributeToggleFitLink()
	case command == 13:
		profileFixedSetLink(owner, !profileFixedLink(owner))
		profileSyncFixedScrollbars()
	case command == 11 || command == 12:
		attributeSetViewOpen(false)
		if compareAPath != "" && !compareWorkspaceActive {
			setPoststackCompareWorkspace(true)
		}
		profileCompareSetMode(profileParallel)
		profileCompareSetThirdPane(owner, command == 12)
	case command == 10:
		if isAttr {
			attributeCompareSelectSide(attributeView.previous)
		} else {
			profileCompareSelectSide(profileModes.previous)
		}
	case command >= 2 && command <= 5:
		attributeSetViewOpen(false)
		profileCompareSetMode(profileCompareMode(command - 1))
	}
	return true
}

func profileCompareSetThirdPane(owner uintptr, show bool) {
	if owner == compareHwnd && cc.diff != 0 && compareActiveB() && compareShowDiff != show {
		pSendMessageW.Call(cc.diff, BM_SETCHECK, uintptr(boolToInt(show)), 0)
		pSendMessageW.Call(owner, WM_COMMAND, IDCMP_DIFF, 0)
	}
}

// Reuse the existing third chrome row. Width is reserved from the status text
// only; changing the presentation never inserts a new row above the section.
func profileCompareControlReserve(w int) int {
	if n := attributeViewControlReserve(w); n > 0 {
		return n
	}
	if profileCompareCompositeFrame() == nil && !profileCompareWaitingForViewport() {
		return 0
	}
	dpi := displayDPI(compareHwnd)
	target := 310.0
	if profileModes.mode == profileBlend {
		target = 345
	} else if profileModes.mode == profileWipe || profileModes.mode == profileWiggle {
		target = 290
	}
	return min(displayPixelDIP(target, dpi)+8, max(0, w-compareChromeRowLeft-190))
}

func profileCompareLayoutControls() {
	owner := compareHwnd
	if owner == 0 {
		return
	}
	attributeRefreshViewControls()
	r := attributeCurrentResult()
	isAttr := attributeViewIsOpen()
	flip := isAttr && attributeCompareFlips(r, attributeView.form)
	blend := isAttr && attributeCompareAlpha(r)
	wipe := isAttr && attributeCompareWipe(r)
	ready := profileCompareCompositeFrame() != nil || profileCompareWaitingForViewport()
	if (ready || flip || blend || wipe) && profileModes.owner != owner {
		profileModes.owner = owner
		profileModes.tabs = createCtrl(owner, "SysTabControl32", "", WS_CHILD|WS_TABSTOP|poststackToolbarClipSiblings, 0, 0, 1, 1, profileCompareTabsID)
		profileModes.tabSet = 0
		for i, label := range []string{"A · 输入", "B · 对比", "C · 残差 A−B"} {
			t := TCITEM{Mask: TCIF_TEXT, PszText: u16(label)}
			pSendMessageW.Call(profileModes.tabs, TCM_INSERTITEMW, uintptr(i), uintptr(unsafe.Pointer(&t)))
		}
		profileModes.slider = createCtrl(owner, "msctls_trackbar32", "B 叠加透明度", WS_CHILD|WS_TABSTOP|poststackToolbarClipSiblings, 0, 0, 1, 1, profileCompareOpacityID)
		pSendMessageW.Call(profileModes.slider, TBM_SETRANGE, 1, 100<<16)
		pSendMessageW.Call(profileModes.slider, TBM_SETPOS, 1, uintptr(profileModes.opacity))
		profileModes.opacityLabel = createCtrl(owner, "STATIC", "", WS_CHILD|0x200 /* SS_CENTERIMAGE */, 0, 0, 1, 1, 0)
		profileModes.modeLabel = createCtrl(owner, "STATIC", "", WS_CHILD|0x200, 0, 0, 1, 1, 0)
	}
	if profileModes.owner != owner {
		return
	}
	if !ready {
		profileRaster.frame, profileRaster.blend, profileRaster.wiggle = nil, nil, nil
		profileRaster.layers = [3][]byte{}
	}
	if !isAttr {
		flip, blend, wipe = ready && profileModes.mode == profileFlip, ready && profileModes.mode == profileBlend, ready && profileModes.mode == profileWipe
	}
	if flip {
		tabSet, side := 0, profileModes.side
		if isAttr {
			tabSet, side = 1, attributeView.side
			if r.Paired {
				tabSet = 2
			}
		}
		if tabSet != profileModes.tabSet {
			labels := [3][3]string{{"A · 输入", "B · 对比", "C · 残差 A−B"}, {"A · 输入", "B · 属性", "C · 融合"}, {"A · 属性", "B · 属性", "C · 属性差"}}
			for i, label := range labels[tabSet] {
				t := TCITEM{Mask: TCIF_TEXT, PszText: u16(label)}
				pSendMessageW.Call(profileModes.tabs, TCM_FIRST+61, uintptr(i), uintptr(unsafe.Pointer(&t)))
			}
			profileModes.tabSet = tabSet
		}
		pSendMessageW.Call(profileModes.tabs, TCM_FIRST+12, uintptr(side), 0)
	}
	value, description := profileModes.opacity, "B"
	if isAttr {
		value, description = attributeView.opacity, "属性"
	}
	pSendMessageW.Call(profileModes.slider, TBM_SETPOS, 1, uintptr(value))
	cw, _ := clientSize(owner)
	reserve := profileCompareControlReserve(cw)
	x, width := cw-reserve, max(0, reserve-10)
	dpi := displayDPI(owner)
	d := func(v float64) int { return displayPixelDIP(v, dpi) }
	blendLabelW := min(d(96), width/2)
	buttons := []struct {
		h    uintptr
		show bool
		x, w int
	}{
		{profileModes.tabs, flip, x, width},
		{profileModes.slider, blend && !flip, x + blendLabelW, width - blendLabelW},
		{profileModes.opacityLabel, blend && !flip, x, blendLabelW},
		{profileModes.modeLabel, wipe || ready && profileModes.mode == profileWiggle, x, width},
	}
	if wipe && isAttr {
		setText(profileModes.modeLabel, "卷帘：输入左／属性右，拖动分界线")
	} else if wipe {
		setText(profileModes.modeLabel, "卷帘：A 左／B 右，拖动图内分界线")
	} else if profileModes.mode == profileWiggle {
		setText(profileModes.modeLabel, "A 正／负极性波形 · B 变密度")
	}
	setText(profileModes.opacityLabel, fmt.Sprintf("%s %d%%", description, value))
	for _, b := range buttons {
		show := uintptr(SW_HIDE)
		if b.show && b.w > 0 {
			show = SW_SHOW
			pMoveWindow.Call(b.h, uintptr(b.x), 67, uintptr(b.w), 24, 0)
		}
		pShowWindow.Call(b.h, show)
	}
	layoutCompareStatusProgress()
}

func profileCompareTabNotify(lp uintptr) bool {
	if lp == 0 || profileModes.tabs == 0 {
		return false
	}
	n := (*NMHDR)(unsafe.Pointer(lp))
	if n.HwndFrom != profileModes.tabs || n.Code != TCN_SELCHANGE {
		return false
	}
	side, _, _ := pSendMessageW.Call(profileModes.tabs, TCM_GETCURSEL, 0, 0)
	if attributeViewIsOpen() {
		attributeCompareSelectSide(int(side))
	} else {
		profileCompareSelectSide(int(side))
	}
	return true
}

func profileCompareOpacityScroll(slider uintptr) bool {
	if slider == 0 || slider != profileModes.slider {
		return false
	}
	value, _, _ := pSendMessageW.Call(slider, TBM_GETPOS, 0, 0)
	if attributeViewIsOpen() {
		if !attributeCompareAlpha(attributeCurrentResult()) {
			return false
		}
		attributeView.opacity = clampInt(int(value), 0, 100)
		setText(profileModes.opacityLabel, fmt.Sprintf("属性 %d%%", attributeView.opacity))
		invalidateCompareBase()
		return true
	}
	if profileModes.mode != profileBlend {
		return false
	}
	profileModes.opacity = clampInt(int(value), 0, 100)
	setText(profileModes.opacityLabel, fmt.Sprintf("B 叠加 %d%%", profileModes.opacity))
	invalidateCompareBase()
	return true
}

// All three tab identities share the same measured plot, including its
// offset. A long independent C legend cannot make the reflectors jump.
func profileCompareLayouts() [3]displayPlotLayout {
	w, h := clientSize(compareHwnd)
	dpi := displayDPI(compareHwnd)
	key := seismicCompareLayoutKey(w, h, dpi, 3)
	if profileSeismicLayout.valid && key == profileSeismicLayout.key {
		return profileSeismicLayout.plans
	}
	dc, done := displayMeasurementDC(compareHwnd)
	defer done()
	m := displayMetrics(dc, dpi)
	outer := RECT{Top: int32(90 + displayPixelDIP(12, dpi)), Right: int32(w), Bottom: int32(h)}
	if outer.Bottom <= outer.Top {
		outer.Bottom = outer.Top + 1
	}
	x, y := seismicCompareEffectiveAxes(0)
	var pos func(float64) float64
	if x.BaseUnit != "m" {
		pos = seismicSurfacePosition(compareHwnd, seismicCompareKey(0), x.View)
	}
	var inputs [3]displayPlotInput
	for i := range inputs {
		c := seismicPanelColor(i, *seismicComparePanel(i))
		inputs[i] = displayPlotInput{X: x, Y: y, Position: pos, CompareTitle: seismicComparePlotTitle(i),
			Color: &c, LegendTitle: displayColorTitle(c)}
		if i == 2 {
			inputs[i].CompareTitle = "C · 残差 " + inputs[i].CompareTitle
		}
		fonts, release := displayCompareTypographyFor(dc, dpi, inputs[i], seismicPlotTitleFont(compareHwnd, seismicCompareKey(i)))
		defer release()
		inputs[i].Typography = fonts
	}
	var in displayPlotInsets
	pw, ph := rectWH(outer)
	width, height := pw, ph
	for pass := 0; pass < 4; pass++ {
		for _, item := range inputs {
			s, _, _ := displayCompareMeasuredInsets(item, width, height)
			in.Left, in.Right = max(in.Left, s.Left), max(in.Right, s.Right)
			in.Top, in.Bottom = max(in.Top, s.Top), max(in.Bottom, s.Bottom)
		}
		width, height = max(1, pw-in.Left-in.Right), max(1, ph-in.Top-in.Bottom)
	}
	left, top := min(in.Left, max(0, pw-width)), min(in.Top, max(0, ph-height))
	r := RECT{Left: int32(left), Top: outer.Top + int32(top), Right: int32(left + width), Bottom: outer.Top + int32(top+height)}
	frozen := displayFreezeMetrics(m)
	var out [3]displayPlotLayout
	for i, item := range inputs {
		_, ticks, colorTicks := displayCompareMeasuredInsets(item, width, height)
		bar, gradient := RECT{}, RECT{}
		if !item.Color.Hidden {
			fonts := item.Typography
			l := r.Right + int32(displayPixelDIP(displayCompareBarGapDIP, dpi))
			gradient = RECT{Left: l, Top: r.Top, Right: min(outer.Right, l+int32(displayPixelDIP(displayCompareBarWidthDIP, dpi))), Bottom: r.Bottom}
			bar = RECT{Left: l, Top: r.Top - int32(fonts.ColorTitle.Height+(fonts.ColorTick.Height+1)/2+displayPixelDIP(5, dpi)), Right: outer.Right,
				Bottom: min(outer.Bottom, r.Bottom+int32((fonts.ColorTick.Height+1)/2))}
		}
		out[i] = displayPlotLayout{Outer: outer, Plot: r, AxisTicks: ticks, ColorTicks: colorTicks, ColorRegion: bar, ColorGradient: gradient,
			Compare: true, CompareTitle: item.CompareTitle, LegendTitle: item.LegendTitle, Metrics: frozen, Typography: item.Typography.frozen(),
			Regions: map[string]RECT{
				x.ID: {Left: r.Left, Top: r.Bottom, Right: r.Right, Bottom: outer.Bottom},
				y.ID: {Left: outer.Left, Top: r.Top, Right: r.Left, Bottom: r.Bottom},
			}, HorizontalAxis: displayCompareHorizontalRows(item, ticks[x.ID], ticks[y.ID], colorTicks, width)}
	}
	profileSeismicLayout.key, profileSeismicLayout.plans, profileSeismicLayout.valid = key, out, true
	return out
}

func profileCompareVisiblePanels() []int {
	if attributeViewIsOpen() && compareMode != 2 {
		return attributeViewPanels()
	}
	if profilePhysicalActive() && profileCanvas.frame != nil {
		if profileFixedOverlay() {
			if profileModes.mode == profileFlip {
				return []int{profileModes.side}
			}
			return []int{0}
		}
		return []int{0, 1, 2}[:comparePanelCount()]
	}
	if profileCompareWaitingForViewport() {
		return nil
	}
	if profileCompareCompositeFrame() != nil {
		if profileModes.mode == profileFlip {
			return []int{profileModes.side}
		}
		return []int{0} // overlays have one physical plotting rectangle
	}
	return []int{0, 1, 2}[:comparePanelCount()]
}

func profileComparePanelAtPixel(x, y int) int {
	if attributeViewIsOpen() && compareMode != 2 {
		return attributeViewPanelAt(x, y)
	}
	if profilePhysicalActive() && profileCanvas.frame != nil {
		for _, panel := range profileCompareVisiblePanels() {
			if p, ok := profileCanvasPlotAt(panel); ok && comparePointInRect(x, y, p.plot) {
				if profileFixedOverlay() && (profileModes.mode == profileWiggle || profileModes.mode == profileWipe && x >= profileCompareDividerX(p.plot)) {
					return 1
				}
				return panel
			}
		}
		return -1
	}
	if profileCompareCompositeFrame() != nil {
		r := profileCompareLayouts()[0].Plot
		if !comparePointInRect(x, y, r) {
			return -1
		}
		if profileModes.mode == profileFlip {
			return profileModes.side
		}
		if profileModes.mode == profileWipe && x >= profileCompareDividerX(r) || profileModes.mode == profileWiggle {
			return 1
		}
		return 0
	}
	for i, r := range comparePanelRectsAll() {
		if i < comparePanelCount() && comparePointInRect(x, y, r) {
			return i
		}
	}
	return -1
}

func profileCompareNativeX(f float64) (float64, bool) {
	if displayDistanceReference(compareHwnd) != nil {
		return displayCompareNativeAtFraction(0, f)
	}
	if len(compareA.coords) == 0 {
		return 0, false
	}
	return seismicAcrossAt(compareA.coords, f), true
}

func profileCompareWorldAtPixel(panel, px, py int) (float64, float64, bool) {
	r := profileCompareLayouts()[0].Plot
	w, h := rectWH(r)
	if panel < 0 || panel > 2 || !comparePointInRect(px, py, r) || w < 2 || h < 2 {
		return 0, 0, false
	}
	fx, fy := float64(px-int(r.Left))/float64(w-1), float64(py-int(r.Top))/float64(h-1)
	rx, ry := seismicCompareReverse(0)
	if rx {
		fx = 1 - fx
	}
	if ry {
		fy = 1 - fy
	}
	x, ok := profileCompareNativeX(fx)
	first, last := seismicPanelTimeWindow(0)
	return x, seismicPanelLocalSample(panel, float64(first)+fy*float64(last-first)), ok
}

func profileCompareCoveredPoint(panel int, x, displayedY float64) (float64, bool) {
	frame := profileCompareCompositeFrame()
	if frame == nil {
		return x, !profileCompareWaitingForViewport()
	}
	if panel < 0 || panel >= len(frame.rows) {
		return x, false
	}
	row := frame.rows[panel]
	coord, ok := profileTraceAtX(frame.rows[0].coords, x, profileCompareGridStep())
	if !ok {
		return x, false
	}
	values := profileTraceLookup(row, coord)
	_, ok = profileAlignedSample(row, values, viewFilterSampleTime(row, int(math.Round(displayedY))-row.offset))
	return float64(coord), ok
}

func profileComparePixelAtWorld(x, y float64) (int, int, bool) {
	r := profileCompareLayouts()[0].Plot
	w, h := rectWH(r)
	if w < 2 || h < 2 {
		return 0, 0, false
	}
	fx, ok := seismicAcrossFraction(compareA.coords, x)
	if displayDistanceReference(compareHwnd) != nil {
		fx, ok = displayCompareDistanceFraction(0, x)
	}
	first, last := seismicPanelTimeWindow(0)
	fy := .5
	if last != first {
		fy = (y - float64(first)) / float64(last-first)
	} else if y != float64(first) {
		return 0, 0, false
	}
	if !ok || fx < 0 || fx > 1 || fy < 0 || fy > 1 {
		return 0, 0, false
	}
	rx, ry := seismicCompareReverse(0)
	if rx {
		fx = 1 - fx
	}
	if ry {
		fy = 1 - fy
	}
	return int(r.Left) + int(math.Round(fx*float64(w-1))), int(r.Top) + int(math.Round(fy*float64(h-1))), true
}

func profileCompareDividerX(r RECT) int {
	return int(r.Left) + int(math.Round(profileModes.displacement*float64(max(0, int(r.Right-r.Left)-1))))
}

func profileCompareCompositePointer(h uintptr, msg uint32, x, y int) bool {
	r, ok := profileCompareWipeRect()
	if !ok || h != compareHwnd {
		return false
	}
	if msg == WM_LBUTTONDOWN {
		if compareTool != poststackToolIdle || !comparePointInRect(x, y, r) || absInt(x-profileCompareDividerX(r)) > displayPixelDIP(10, displayDPI(h)) {
			return false
		}
		profileModes.wipeDragging = true
		pSetFocus.Call(h)
		pSetCapture.Call(h)
		return true
	}
	if !profileModes.wipeDragging || msg != WM_MOUSEMOVE && msg != WM_LBUTTONUP {
		return false
	}
	fraction := max(0, min(1, float64(x-int(r.Left))/float64(max(1, int(r.Right-r.Left)-1))))
	if fraction != profileModes.displacement {
		profileModes.displacement = fraction
		invalidateCompareBase()
	}
	if msg == WM_LBUTTONUP {
		profileCompareCompositeCancel(h)
	}
	return true
}

func profileCompareCompositeCancel(h uintptr) bool {
	if !profileModes.wipeDragging {
		return false
	}
	profileModes.wipeDragging = false
	if capture, _, _ := displayGetCapture.Call(); h != 0 && capture == h {
		pReleaseCapture.Call()
	}
	return true
}

func profileCompareWipeCursor(h uintptr) bool {
	r, ok := profileCompareWipeRect()
	if !ok || compareTool != poststackToolIdle {
		return false
	}
	var pt POINT
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	pScreenToClient.Call(h, uintptr(unsafe.Pointer(&pt)))
	if !profileModes.wipeDragging && (!comparePointInRect(int(pt.X), int(pt.Y), r) || absInt(int(pt.X)-profileCompareDividerX(r)) > displayPixelDIP(10, displayDPI(h))) {
		return false
	}
	cursor, _, _ := pLoadCursorW.Call(0, IDC_SIZEWE)
	pSetCursor.Call(cursor)
	return true
}

func profileCompareWipeRect() (RECT, bool) {
	if attributeViewIsOpen() {
		if !attributeCompareWipe(attributeCurrentResult()) {
			return RECT{}, false
		}
		return attributeViewRect(0)
	}
	if profileModes.mode == profileWipe && profileCompareCompositeFrame() != nil {
		return profileCompareLayouts()[0].Plot, true
	}
	return RECT{}, false
}

func profileCompareSkins() profileSkins {
	var skins profileSkins
	for i := range skins {
		color := seismicPanelColor(i, *seismicComparePanel(i))
		skins[i].bounds = color.Range
		for j := range skins[i].table {
			skins[i].table[j] = color.ColorAtPosition(float64(j) / 255)
		}
	}
	return skins
}

// Nearest is used only inside an actual trace cell on the A canvas. B/C then
// match the selected A coordinate exactly and cannot acquire neighboring data.
func profileTraceAtX(coords []int32, x, grid float64) (int32, bool) {
	if len(coords) == 0 || !seismicFinite(x) || x < float64(coords[0]) || x > float64(coords[len(coords)-1]) {
		return 0, false
	}
	i := sort.Search(len(coords), func(i int) bool { return float64(coords[i]) >= x })
	if i > 0 && x-float64(coords[i-1]) <= float64(coords[i])-x {
		i--
	}
	value := coords[i]
	if grid > 0 && math.Abs(x-float64(value)) > grid/2+1e-8 {
		return 0, false
	}
	return value, true
}

func profileAlignedSample(row viewFilterRows, values []float64, timeUS int64) (float64, bool) {
	if row.dt <= 0 || len(values) != row.last-row.first+1 {
		return 0, false
	}
	delta := timeUS - row.originUS
	if delta%int64(row.dt) != 0 {
		return 0, false
	}
	i := delta/int64(row.dt) - int64(row.first)
	if i < 0 || i >= int64(len(values)) || !seismicFinite(values[i]) {
		return 0, false
	}
	return values[i], true
}

func profileTraceLookup(row viewFilterRows, coord int32) []float64 {
	i := sort.Search(len(row.coords), func(i int) bool { return row.coords[i] >= coord })
	if i == len(row.coords) || row.coords[i] != coord || i >= len(row.traces) {
		return nil
	}
	return row.values[row.traces[i]]
}

func profileWaveRMS(values []float64) float64 {
	peak, n := 0.0, 0
	for _, v := range values {
		if seismicFinite(v) {
			peak, n = max(peak, math.Abs(v)), n+1
		}
	}
	if peak == 0 || n == 0 {
		return 1
	}
	sum := 0.0
	for _, v := range values {
		if seismicFinite(v) {
			t := v / peak
			sum += t * t
		}
	}
	// Evaluate fraction first so multiplying by peak remains representable.
	rms := peak * math.Sqrt(sum/float64(n))
	if rms == 0 {
		return peak
	}
	return rms
}

func profileCompareGridStep() float64 {
	if s := displayDistances[compareHwnd]; s != nil && s.gridStep > 0 {
		return s.gridStep
	}
	if compareTD != nil && compareTD.ga != nil {
		ids := compareTD.ga.CrosslineValues
		if compareMode == 1 {
			ids = compareTD.ga.InlineValues
		}
		return disp.KnownGridStep(ids)
	}
	return 0
}

func profileBuildRaster(frame *viewFilterSnapshot, w, h int, rx, ry, normalized bool, grid float64, skins profileSkins, nativeAt func(float64) (float64, bool)) [3][]byte {
	var result [3][]byte
	for i := range result {
		result[i] = make([]byte, w*h*4)
	}
	a := frame.rows[0]
	type columnEntry struct {
		rowValues [3][]float64
		rms       [3]float64
	}
	columns := make([]columnEntry, w)
	for x := range w {
		fx := float64(x) / float64(max(1, w-1))
		if rx {
			fx = 1 - fx
		}
		native, ok := nativeAt(fx)
		if !ok {
			continue
		}
		coord, ok := profileTraceAtX(a.coords, native, grid)
		if !ok {
			continue
		}
		for side, row := range frame.rows {
			columns[x].rowValues[side] = profileTraceLookup(row, coord)
			columns[x].rms[side] = 1
			if normalized && side < 2 {
				columns[x].rms[side] = profileWaveRMS(columns[x].rowValues[side])
			}
		}
	}
	for y := range h {
		fy := float64(y) / float64(max(1, h-1))
		if ry {
			fy = 1 - fy
		}
		sample := a.first + int(math.Round(fy*float64(a.last-a.first)))
		timeUS := viewFilterSampleTime(a, sample)
		for x, col := range columns {
			at := (y*w + x) * 4
			for side, row := range frame.rows {
				dst := result[side]
				if v, ok := profileAlignedSample(row, col.rowValues[side], timeUS); ok {
					index := int(math.Round(255 * skins[side].bounds.Fraction(v/col.rms[side])))
					c := skins[side].table[clampInt(index, 0, 255)]
					dst[at], dst[at+1], dst[at+2], dst[at+3] = c.B, c.G, c.R, 255
				} else {
					// DIB display ignores alpha. Preserve a separate validity
					// byte so alpha comparison does not blend in missing B.
					dst[at], dst[at+1], dst[at+2] = 255, 255, 255
				}
			}
		}
	}
	return result
}

func profileBlendPixels(dst, a, b []byte, alpha int) {
	if alpha == 0 {
		copy(dst, a)
		return
	}
	for i := 0; i+3 < len(dst); i += 4 {
		if b[i+3] == 0 {
			copy(dst[i:i+4], a[i:i+4])
			continue
		}
		for off := 0; off < 3; off++ {
			dst[i+off] = byte(((100-alpha)*int(a[i+off]) + alpha*int(b[i+off]) + 50) / 100)
		}
		dst[i+3] = 255
	}
}

func profilePrepareRaster(frame *viewFilterSnapshot, r RECT) {
	w, h := rectWH(r)
	w, h = clampInt(w, 2, 1100), clampInt(h, 2, 1000)
	skins := profileCompareSkins()
	rx, ry := seismicCompareReverse(0)
	distance, grid := displayDistanceReference(compareHwnd), profileCompareGridStep()
	if profileRaster.frame == frame && profileRaster.w == w && profileRaster.h == h && profileRaster.colors == skins &&
		profileRaster.rx == rx && profileRaster.ry == ry && profileRaster.agc == agc && profileRaster.distance == distance && profileRaster.grid == grid {
		return
	}
	coords := frame.rows[0].coords
	nativeAt := func(f float64) (float64, bool) { return seismicAcrossAt(coords, f), len(coords) > 0 }
	if distance != nil {
		bounds, valid := displayCompareVisibleDistanceBounds(0)
		metres, rangeOK := displayDistanceRange(distance, bounds)
		nativeAt = func(f float64) (float64, bool) {
			if !valid || !rangeOK {
				return 0, false
			}
			if bounds.IsPoint() {
				return bounds.Min, true
			}
			return distance.Native(metres.At(f))
		}
	}
	profileRaster.layers = profileBuildRaster(frame, w, h, rx, ry, agc, grid, skins, nativeAt)
	profileRaster.frame, profileRaster.w, profileRaster.h, profileRaster.colors = frame, w, h, skins
	profileRaster.rx, profileRaster.ry, profileRaster.agc, profileRaster.distance, profileRaster.grid = rx, ry, agc, distance, grid
	profileRaster.blend, profileRaster.wiggle = nil, nil
}

func profilePrepareWave(frame *viewFilterSnapshot) []byte {
	style := poststackWaveDisplay.effective()
	style.Mode = poststackPlotWiggle
	dpi := displayDPI(compareHwnd)
	f := frame.rows[0]
	w, h := profileRaster.w, profileRaster.h
	if profileRaster.wiggle != nil && profileRaster.waveStyle == style && profileRaster.wiggleDPI == dpi &&
		(style.Amplitude > 0 || profileRaster.waveReference == poststackWaveReferencePercentile()) {
		return profileRaster.wiggle
	}
	coords := poststackWaveCoordinates(f.traces, f.coords)
	pick := poststackSelectWaveform(coords, poststackWaveWidthDIP(w, dpi), f.last-f.first+1, style)
	frameA := poststackBuildWaveFrame(f.traces, coords, f.first, f.last, f.ns, f.dt, pick, f.read)
	if frameA == nil {
		return profileRaster.layers[1]
	}
	amp := style.Amplitude
	if amp <= 0 || !seismicFinite(amp) {
		amp = frameA.amplitudes.reference(poststackWaveReferencePercentile())
	}
	ink := poststackWaveInks(style)
	raster := newPoststackWaveRaster(w, h, true, [2]bool{})
	copy(raster.bgra, profileRaster.layers[1]) // retain B's density as background
	swing := poststackWaveBaseSwing(w, frameA.traceCount, dpi) * style.Swing
	if profileRaster.rx {
		swing = -swing
	}
	timeStep := poststackWaveTimeStep(style, f.dt, f.last-f.first+1)
	lineWidth := style.LineWidth * float64(dpi) / 96
	for _, row := range frameA.rows {
		fx, ok := seismicAcrossFraction(f.coords, row.coord)
		if profileRaster.distance != nil {
			fx, ok = displayCompareDistanceFraction(0, row.coord)
		}
		if !ok {
			continue
		}
		if profileRaster.rx {
			fx = 1 - fx
		}
		base := .5 + fx*float64(w-1)
		point := func(v poststackWaveVertex) poststackWavePoint {
			fy := .5
			if f.last > f.first {
				fy = v.t / float64(f.last-f.first)
			}
			if profileRaster.ry {
				fy = 1 - fy
			}
			displace := max(-1e6, min(1e6, swing*(v.amp/amp)))
			return poststackWavePoint{base + displace, .5 + fy*float64(h-1)}
		}
		poststackWaveSegments(row.values, timeStep, func(a, b poststackWaveVertex, negative bool) {
			raster.stroke(raster.line[boolToInt(negative)], point(a), point(b), lineWidth)
		})
		if len(row.values) == 1 && seismicFinite(row.values[0]) {
			p := point(poststackWaveVertex{amp: row.values[0]})
			raster.stroke(raster.line[boolToInt(row.values[0] < 0)], p, p, lineWidth)
		}
	}
	raster.finish(ink, 0)
	profileRaster.wiggle, profileRaster.waveStyle, profileRaster.wiggleDPI, profileRaster.waveReference = raster.bgra, style, dpi, poststackWaveReferencePercentile()
	return profileRaster.wiggle
}

func profilePaintCompareComposite(dc uintptr, dy int, register bool) bool {
	frame := profileCompareCompositeFrame()
	if frame == nil {
		if profileCompareWaitingForViewport() {
			r := displayTranslateRect(profileCompareLayouts()[0].Plot, 0, int32(dy))
			paintComparePlaceholder(dc, r, "同位对比", "正在更新当前视窗", "等待真实道和绝对时间配准，不使用旧范围。")
			return true
		}
		return false
	}
	plans := profileCompareLayouts()
	panel := 0
	switch profileModes.mode {
	case profileFlip:
		panel = profileModes.side
	case profileWiggle:
		panel = 1
	}
	layout := plans[panel]
	if register {
		seismicRegisterCompare(layout.Plot, *seismicComparePanel(panel), panel)
	}
	r := displayTranslateRect(layout.Plot, 0, int32(dy))
	layout = displayTranslateLayout(layout, r)
	profilePrepareRaster(frame, r)
	w, h := profileRaster.w, profileRaster.h
	switch profileModes.mode {
	case profileFlip:
		seismicPlot(dc, r, profileRaster.layers[panel], w, h, false, false)
	case profileWipe:
		divide := profileCompareDividerX(r)
		for side, span := range [2][2]int{{int(r.Left), divide}, {divide, int(r.Right)}} {
			if span[1] <= span[0] {
				continue
			}
			state, _, _ := pSaveDC.Call(dc)
			if state == 0 {
				continue
			}
			pIntersectClipRect.Call(dc, uintptr(span[0]), uintptr(r.Top), uintptr(span[1]), uintptr(r.Bottom))
			seismicPlot(dc, r, profileRaster.layers[side], w, h, false, false)
			pRestoreDC.Call(dc, state)
		}
		pen, _, _ := pCreatePen.Call(PS_SOLID, uintptr(max(1, displayPixelDIP(2, displayDPI(compareHwnd)))), rgbRef(250, 165, 37))
		old, _, _ := pSelectObject.Call(dc, pen)
		drawLine(dc, divide, int(r.Top), divide, int(r.Bottom)-1)
		pSelectObject.Call(dc, old)
		pDeleteObject.Call(pen)
		layout.CompareTitle = "卷帘 · A 左 / B 右"
	case profileBlend:
		if profileRaster.blend == nil || profileRaster.appliedOpacity != profileModes.opacity {
			if profileRaster.blend == nil {
				profileRaster.blend = make([]byte, w*h*4)
			}
			profileBlendPixels(profileRaster.blend, profileRaster.layers[0], profileRaster.layers[1], profileModes.opacity)
			profileRaster.appliedOpacity = profileModes.opacity
		}
		seismicPlot(dc, r, profileRaster.blend, w, h, false, false)
		layout.CompareTitle = fmt.Sprintf("透明叠加 · B %d%%（缺 B 处保留 A）", profileModes.opacity)
	case profileWiggle:
		seismicPlot(dc, r, profilePrepareWave(frame), w, h, false, false)
		layout.CompareTitle = "A 波形叠 B 变密度"
	}
	if panel == 2 && len(frame.rows[2].traces) == 0 {
		note := frame.deltaReason
		if note == "" {
			note = "当前视窗无有效残差"
		}
		paintComparePlaceholder(dc, r, layout.CompareTitle, "C · 残差不可用", note)
	}
	x, y := seismicCompareEffectiveAxes(0)
	displayDrawMeasuredCompareTitle(dc, layout)
	var position func(float64) float64
	if x.BaseUnit != "m" {
		position = seismicSurfacePosition(compareHwnd, seismicCompareKey(0), x.View)
	}
	displayDrawMeasuredCompareAxes(dc, layout, x, y, position)
	// A/B can use independent palettes; a mixed image may not be described
	// by one legend. The single tab and B density modes have real legends.
	if profileModes.mode == profileFlip || profileModes.mode == profileWiggle {
		displayDrawMeasuredCompareColorbar(dc, layout, seismicPanelColor(panel, *seismicComparePanel(panel)))
	}
	return true
}
