//go:build windows

package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/attribute"
)

const IDCMP_ATTRIBUTE = 27830

const (
	attributeSourceID = 27840 + iota
	attributeKindID
	attributeModeID
	attributeScopeID
	attributeFirstID
	attributeLastID
	attributeThresholdID
	attributeMinValidID
	attributeTopID
	attributeBottomID
	attributeImportID
	attributePairID
	attributeResultsID
	attributePreviewID
	attributeRunID
	attributeExportID
	attributeCancelID
	attributeLeaveID
	attributeForgetLayerID
	attributeGroupID
	attributeSpatialAdvancedID
	attributeSpatialRadiusID
	attributeSpatialWindowID
	attributeSpatialMaxDipID
	attributeSpatialStepID
	attributeSpatialConfidenceID
	attributeSpatialAlignmentID
	attributeSpatialMinimumID
	attributeVolumeILMinID
	attributeVolumeILMaxID
	attributeVolumeXLMinID
	attributeVolumeXLMaxID
	attributeVolumeTMinID
	attributeVolumeTMaxID
)

const attributeDialogTimer = 0x4154

var attributeKinds = []attribute.Kind{attribute.Envelope, attribute.Phase, attribute.Frequency, attribute.RMS, attribute.Maximum, attribute.Minimum, attribute.MeanAbsolute, attribute.Energy, attribute.Dip, attribute.Semblance, attribute.StructuralCurvatureMax, attribute.StructuralCurvatureMin, attribute.AmplitudeCurvatureMax, attribute.AmplitudeCurvatureMin}
var attributeKindLabels = []string{"瞬时包络", "瞬时相位", "瞬时频率", "RMS 振幅", "最大振幅（带符号）", "最小振幅（带符号）", "平均绝对振幅", "窗内平均能量", "局部视倾角", "倾角引导相似性", "结构曲率 · 较大分量", "结构曲率 · 较小分量", "沿反射面振幅曲率 · 较大分量", "沿反射面振幅曲率 · 较小分量"}
var attributeKindGroups = [][]attribute.Kind{attributeKinds[3:8], attributeKinds[:3], attributeKinds[8:]}

func attributeKindName(k attribute.Kind) string {
	for i, v := range attributeKinds {
		if v == k {
			return attributeKindLabels[i]
		}
	}
	return string(k)
}

type attributeWorkspaceState struct {
	owner     uintptr
	open      bool
	index     int
	selection uint64
	items     []*attributeResult
	layers    []*attributeLayer
	draft     *attributeDialogDraft
}

var attributeWorkspace attributeWorkspaceState

func attributeCurrentResult() *attributeResult {
	s := &attributeWorkspace
	if s.owner != compareHwnd || s.index < 0 || s.index >= len(s.items) {
		return nil
	}
	return s.items[s.index]
}

func attributeViewIsOpen() bool {
	return attributeWorkspace.open && compareMode != 2 && attributeCurrentResult() != nil
}

func attributeSetViewOpen(open bool) {
	if !open && attributeWorkspace.open {
		// Explicitly leaving the view during a request must not allow a late
		// preview to force it open again. It may still enter the catalogue.
		attributeWorkspace.selection++
	}
	attributeWorkspace.open = open && attributeCurrentResult() != nil && compareMode != 2
	if attributeWorkspace.open {
		volumeAttributeSelectionChanged(attributeCurrentResult())
	}
	if cc.compare != 0 {
		checked := compareWorkspaceActive || attributeViewIsOpen()
		pSendMessageW.Call(cc.compare, BM_SETCHECK, uintptr(boolToInt(checked)), 0)
		layoutComparePathLabels()
	}
	profileCompareLayoutControls()
	invalidateCompareBase()
}

func attributeCloseForNewA() {
	volumeAttributeUnlink()
	if d := activeAttributeDialog; d != nil {
		closeOwnedSettingsWindow(d.h, d.nativeHost())
	}
	attributeWorkspace = attributeWorkspaceState{index: -1}
	attributeViewReset()
}

type attributeTaskKey struct {
	view      viewFilterKey
	pathB     string
	width, ht int32
	position  [4]float64
	workspace bool
}

func attributeTaskIdentity() attributeTaskKey {
	r := clientRect(compareHwnd)
	k := attributeTaskKey{view: viewFilterCurrentKey(), pathB: compareBPath, width: r.Right - r.Left, ht: r.Bottom - r.Top, workspace: compareWorkspaceActive}
	if x0, x1, first, last, ok := profileCanvasFirstLast(0); ok {
		k.position = [4]float64{x0, x1, float64(first), float64(last)}
	}
	return k
}

func (k attributeTaskKey) stillMatches(current attributeTaskKey, detached bool) bool {
	if !detached {
		return k == current
	}
	// An explicit file export or selected/whole volume is independent of
	// later navigation; its ownership, dataset, geometry and processing
	// generation must still match. The texture/display workers validate
	// their own render dimensions when the saved result is projected.
	a, b := k.view, current.view
	return a.owner == b.owner && a.data == b.data && a.epoch == b.epoch && a.dataset == b.dataset && a.geometry == b.geometry &&
		a.a == b.a && k.pathB == current.pathB && a.aVersion == b.aVersion && a.bVersion == b.bVersion
}

type attributeDialogCompletion struct {
	result *attributeResult
	layers []*attributeLayer
	path   string
	err    error
}

type attributeDialogSourceRef struct {
	path, dataset string
	panel         int
}

func attributeSourceRef(s attributeSourceChoice) attributeDialogSourceRef {
	return attributeDialogSourceRef{s.Path, s.Dataset, s.Panel}
}

type attributeDialogLayerRef struct {
	name, dataset, version string
}

func attributeLayerRef(l *attributeLayer) attributeDialogLayerRef {
	if l == nil {
		return attributeDialogLayerRef{}
	}
	return attributeDialogLayerRef{l.Name, l.Dataset, l.Version}
}

type attributeDialogDraft struct {
	source            attributeDialogSourceRef
	kind              attribute.Kind
	mode              attribute.Mode
	scope             int
	paired, advanced  bool
	layer             [2]attributeDialogLayerRef
	values            map[int]string
	windowMS, topMS   string
	status            string
	volumeInitialized bool
}

type attributeDialog struct {
	h, owner, host, summary, hints, status uintptr
	fields, labels                         map[int]uintptr
	sources                                []attributeSourceChoice
	kindOptions                            []attribute.Kind
	layers                                 []*attributeLayer
	modes                                  []attribute.Mode
	busy                                   context.CancelFunc
	ctx                                    context.Context
	done                                   <-chan attributeDialogCompletion
	key                                    attributeTaskKey
	detached                               bool
	selection                              uint64
	sourceRef                              attributeDialogSourceRef
	firstMode                              attribute.Mode
	windowMS, topMS                        string
	volumeInitialized                      bool
	initializing                           bool
	lastSourceRefresh                      time.Time
}

var activeAttributeDialog *attributeDialog
var attributeDialogRegistered bool
var attributeDialogCallback = syscall.NewCallback(attributeDialogProc)
var attributeIsDialogMessage = user32.NewProc("IsDialogMessageW")
var attributeSetNativeOwner = user32.NewProc("SetWindowLongPtrW")
var attributeDialogPlacement RECT

func showAttributeDialog(owner uintptr) {
	showAttributeDialogHosted(owner, owner, "")
}

// A volume menu may use the same editor/catalog when its actual source is
// available in the active Compare workspace. No second dialog or copy of the
// result data is needed; the native host only controls window placement.
func showAttributeDialogForVolume(host uintptr) bool {
	if host == 0 || host != volumeHwnd || volumePath == "" {
		return false
	}
	want := attributeDatasetPath(volumePath)
	for _, c := range attributeSourceChoices() {
		if c.Dataset == want {
			showAttributeDialogHosted(compareHwnd, host, c.Path)
			return true
		}
	}
	return false
}

func showAttributeDialogHosted(owner, host uintptr, preferredSource string) {
	openAttributeDialog(owner, host, preferredSource, true)
}

func openAttributeDialog(owner, host uintptr, preferredSource string, activate bool) {
	if owner == 0 || owner != compareHwnd || compareAPath == "" || compareMode == 2 {
		if cc.status != 0 {
			setText(cc.status, "属性提取需要已打开的 Inline／Crossline 时间剖面。")
		}
		return
	}
	if d := activeAttributeDialog; d != nil {
		d.refreshSources(false)
		if host != d.nativeHost() {
			attributeSetNativeOwner.Call(d.h, ^uintptr(7), host) // GWLP_HWNDPARENT, top-level owned tool
			d.host = host
		}
		d.selectSourcePath(preferredSource)
		d.refreshResults()
		if activate {
			showOwnedSettingsWindow(d.h)
		}
		return
	}
	if attributeWorkspace.owner != owner {
		attributeWorkspace = attributeWorkspaceState{owner: owner, index: -1}
	}
	const class = "SeisForgePoststackAttribute"
	hi, _, _ := pGetModuleHandleW.Call(0)
	if !attributeDialogRegistered {
		cur, _, _ := pLoadCursorW.Call(0, IDC_ARROW)
		registerClass(class, attributeDialogCallback, COLOR_BTNFACE+1, hi, cur)
		attributeDialogRegistered = true
	}
	frame := attributeOpenFrame(host, owner, attributeDialogPlacement)
	h, _, _ := pCreateWindowExW.Call(settingsToolWindowStyle|0x10000, uintptr(unsafe.Pointer(u16(class))), uintptr(unsafe.Pointer(u16("属性提取 — SeisForge Studio"))),
		WS_CAPTION|WS_SYSMENU|WS_CLIPCHILDREN|0x00040000, uintptr(frame.Left), uintptr(frame.Top), uintptr(frame.Right-frame.Left), uintptr(frame.Bottom-frame.Top), host, 0, hi, 0) // WS_THICKFRAME
	if h == 0 {
		return
	}
	d := &attributeDialog{h: h, owner: owner, host: host, fields: make(map[int]uintptr), labels: make(map[int]uintptr), initializing: true, windowMS: "20", topMS: "-4"}
	activeAttributeDialog = d
	label := func(text string) uintptr { return createCtrl(h, "STATIC", text, WS_CHILD|0x80, 0, 0, 1, 1, 0) }
	combo := func(id int, title string) {
		d.labels[id] = label(title)
		d.fields[id] = createCtrl(h, "COMBOBOX", "", WS_CHILD|WS_TABSTOP|CBS_DROPDOWNLIST|CBS_HASSTRINGS|WS_VSCROLL, 0, 0, 1, 200, id)
	}
	edit := func(id int, title, text string) {
		d.labels[id] = label(title)
		d.fields[id] = createCtrl(h, "EDIT", text, WS_CHILD|WS_TABSTOP|WS_BORDER|ES_AUTOHSCROLL, 0, 0, 1, 1, id)
	}
	button := func(id int, title string) {
		d.fields[id] = createPoststackNamedToolButton(h, id, 0, title, BS_PUSHBUTTON, 0, 0, 1, 1)
	}
	d.summary, d.hints, d.status = label(""), label(""), label("就绪。原始 A、B 和已有结果不被替换。")
	combo(attributeSourceID, "输入地震")
	combo(attributeGroupID, "属性分类")
	combo(attributeKindID, "属性")
	combo(attributeModeID, "提取方式")
	combo(attributeScopeID, "计算范围")
	combo(attributeTopID, "参考／顶层位")
	combo(attributeBottomID, "底层位")
	edit(attributeFirstID, "窗长（ms）", "20")
	edit(attributeLastID, "下偏移（ms）", "12")
	edit(attributeThresholdID, "低包络门限（%）", "1")
	edit(attributeMinValidID, "最少有效样点", "2")
	edit(attributeSpatialRadiusID, "IL／XL 半径（道）", "1")
	edit(attributeSpatialWindowID, "倾角时窗（ms）", "24")
	edit(attributeSpatialMaxDipID, "最大时移（ms/邻道）", "6")
	edit(attributeSpatialStepID, "搜索步长（ms/邻道）", "2")
	edit(attributeSpatialConfidenceID, "最低相似性（0–1）", "0.35")
	edit(attributeSpatialAlignmentID, "局部对齐半窗（ms）", "6")
	edit(attributeSpatialMinimumID, "最少有效邻道", "3")
	for _, f := range []struct {
		id    int
		label string
	}{
		{attributeVolumeILMinID, "Inline 起"}, {attributeVolumeILMaxID, "Inline 止"},
		{attributeVolumeXLMinID, "Crossline 起"}, {attributeVolumeXLMaxID, "Crossline 止"},
		{attributeVolumeTMinID, "时间起（绝对 ms）"}, {attributeVolumeTMaxID, "时间止（绝对 ms）"},
	} {
		edit(f.id, f.label, "")
	}
	d.fields[attributeSpatialAdvancedID] = createCtrl(h, "BUTTON", "显示高级参数", WS_CHILD|WS_TABSTOP|BS_AUTOCHECKBOX, 0, 0, 1, 1, attributeSpatialAdvancedID)
	combo(attributeResultsID, "属性结果")
	d.fields[attributePairID] = createCtrl(h, "BUTTON", "处理前后提取同一属性（原始 A 与当前 B）", WS_CHILD|WS_TABSTOP|BS_AUTOCHECKBOX, 0, 0, 1, 1, attributePairID)
	for _, b := range []struct {
		id    int
		title string
	}{{attributeImportID, "导入层位…"}, {attributeForgetLayerID, "移除所选层位"}, {attributePreviewID, "预览当前剖面"}, {attributeRunID, "计算并保存结果"}, {attributeExportID, "导出所选结果…"}, {attributeCancelID, "取消计算"}, {attributeLeaveID, "关闭"}} {
		button(b.id, b.title)
	}
	displayEditorCombo(d.fields[attributeGroupID], []string{"振幅与能量", "瞬时属性", "构造与连续性"}, 1)
	d.setKinds(attribute.Envelope)
	d.refreshSources(true)
	d.setModes()
	d.refreshLayers(false)
	d.restoreDraft(attributeWorkspace.draft)
	d.selectSourcePath(preferredSource)
	if preferredSource != "" && attributeWorkspace.draft == nil {
		pSendMessageW.Call(d.fields[attributeScopeID], CB_SETCURSEL, attributeSelectedVolume, 0)
	}
	d.defaultVolumeRange()
	d.refreshResults()
	d.initializing = false
	d.update()
	pSetTimer.Call(h, attributeDialogTimer, 120, 0)
	if activate {
		showOwnedSettingsWindow(h)
		pSetFocus.Call(d.fields[attributeSourceID])
	}
}

func (d *attributeDialog) nativeHost() uintptr {
	if d.host != 0 {
		return d.host
	}
	return d.owner
}

func attributeClampFrame(work, saved RECT, width, height int, avoid POINT) RECT {
	width = max(1, min(width, int(work.Right-work.Left)))
	height = max(1, min(height, int(work.Bottom-work.Top)))
	x := int(work.Right) - width - 12
	y := int(work.Top) + 44
	if saved.Right > saved.Left && saved.Bottom > saved.Top {
		x, y = int(saved.Left), int(saved.Top)
	} else if avoid.X >= int32(x-16) && avoid.Y >= int32(y-16) && avoid.Y < int32(y+height+16) {
		x = int(work.Left) + 12
	}
	x = min(max(x, int(work.Left)), int(work.Right)-width)
	y = min(max(y, int(work.Top)), int(work.Bottom)-height)
	return RECT{Left: int32(x), Top: int32(y), Right: int32(x + width), Bottom: int32(y + height)}
}

func attributeOpenFrame(host, dataOwner uintptr, saved RECT) RECT {
	dpi, area := displayDPI(host), algorithmMonitorArea(host)
	width, height := displayPixelDIP(690, dpi), displayPixelDIP(580, dpi)
	avoid := POINT{X: area.Left + (area.Right-area.Left)/2, Y: area.Top + (area.Bottom-area.Top)/2}
	if saved.Right > saved.Left && saved.Bottom > saved.Top {
		if mon, _, _ := algorithmMonitorFromRect.Call(uintptr(unsafe.Pointer(&saved)), 2); mon != 0 {
			if m, ok := algorithmMonitorWorkArea(mon); ok {
				area = m
			}
		}
		width, height = max(int(saved.Right-saved.Left), displayPixelDIP(600, dpi)), max(int(saved.Bottom-saved.Top), displayPixelDIP(510, dpi))
	} else if host == dataOwner {
		if r, q := attributeCurrentResult(), attributeView.pin; r != nil && q.valid {
			if x, y, ok := attributeViewPointPixel(r, q.panel, q); ok {
				avoid = POINT{X: int32(x), Y: int32(y)}
				displayClientToScreen.Call(host, uintptr(unsafe.Pointer(&avoid)))
			}
		}
	}
	return attributeClampFrame(area, saved, width, height, avoid)
}

func (d *attributeDialog) rememberFrame() {
	var r RECT
	if ok, _, _ := algorithmGetWindowRect.Call(d.h, uintptr(unsafe.Pointer(&r))); ok != 0 && r.Right > r.Left && r.Bottom > r.Top {
		attributeDialogPlacement = r
	}
}

var attributeDraftInputs = []int{
	attributeLastID, attributeThresholdID, attributeMinValidID, attributeSpatialRadiusID, attributeSpatialWindowID, attributeSpatialMaxDipID,
	attributeSpatialStepID, attributeSpatialConfidenceID, attributeSpatialAlignmentID, attributeSpatialMinimumID, attributeVolumeILMinID,
	attributeVolumeILMaxID, attributeVolumeXLMinID, attributeVolumeXLMaxID, attributeVolumeTMinID, attributeVolumeTMaxID,
}

func (d *attributeDialog) rememberFirstInput() {
	switch d.firstMode {
	case attribute.Along:
		d.topMS = getText(d.fields[attributeFirstID])
	case attribute.Sliding:
		d.windowMS = getText(d.fields[attributeFirstID])
	}
}

func (d *attributeDialog) swapFirstInput(mode attribute.Mode) {
	if d.firstMode == "" {
		if d.windowMS == "" {
			d.windowMS = "20"
		}
		if d.topMS == "" {
			d.topMS = "-4"
		}
	}
	if d.firstMode == mode {
		return
	}
	d.rememberFirstInput()
	d.firstMode = mode
	switch mode {
	case attribute.Along:
		setText(d.fields[attributeFirstID], d.topMS)
	case attribute.Sliding:
		setText(d.fields[attributeFirstID], d.windowMS)
	}
}

func (d *attributeDialog) captureDraft() *attributeDialogDraft {
	d.rememberFirstInput()
	s := &attributeDialogDraft{source: d.sourceRef, kind: d.kind(), mode: d.mode(), scope: displaySelection(d.fields[attributeScopeID]),
		paired: isChecked(d.fields[attributePairID]), advanced: isChecked(d.fields[attributeSpatialAdvancedID]),
		layer:  [2]attributeDialogLayerRef{attributeLayerRef(d.layer(attributeTopID)), attributeLayerRef(d.layer(attributeBottomID))},
		values: make(map[int]string, len(attributeDraftInputs)), windowMS: d.windowMS, topMS: d.topMS, status: getText(d.status), volumeInitialized: d.volumeInitialized}
	if source, ok := d.currentSource(); ok {
		s.source = attributeSourceRef(source)
	}
	for _, id := range attributeDraftInputs {
		s.values[id] = getText(d.fields[id])
	}
	if d.busy != nil {
		s.status = "关闭时已取消未完成的任务；已计算结果仍可选择。"
	}
	return s
}

func (d *attributeDialog) restoreDraft(s *attributeDialogDraft) {
	if s == nil {
		return
	}
	d.sourceRef = s.source
	d.volumeInitialized = s.volumeInitialized
	if d.sourceRef.path != "" {
		i := -1
		for j, c := range d.sources {
			if attributeSourceRef(c) == d.sourceRef {
				i = j
				break
			}
		}
		pSendMessageW.Call(d.fields[attributeSourceID], CB_SETCURSEL, uintptr(i), 0)
	}
	for group, kinds := range attributeKindGroups {
		for _, k := range kinds {
			if k == s.kind {
				pSendMessageW.Call(d.fields[attributeGroupID], CB_SETCURSEL, uintptr(group), 0)
			}
		}
	}
	d.setKinds(s.kind)
	d.setModes()
	for i, m := range d.modes {
		if m == s.mode {
			pSendMessageW.Call(d.fields[attributeModeID], CB_SETCURSEL, uintptr(i), 0)
			break
		}
	}
	d.swapFirstInput(d.mode())
	d.windowMS, d.topMS = s.windowMS, s.topMS
	switch d.mode() {
	case attribute.Sliding:
		setText(d.fields[attributeFirstID], s.windowMS)
	case attribute.Along:
		setText(d.fields[attributeFirstID], s.topMS)
	}
	for id, v := range s.values {
		setText(d.fields[id], v)
	}
	pSendMessageW.Call(d.fields[attributeScopeID], CB_SETCURSEL, uintptr(s.scope), 0)
	pSendMessageW.Call(d.fields[attributePairID], BM_SETCHECK, uintptr(boolToInt(s.paired)), 0)
	pSendMessageW.Call(d.fields[attributeSpatialAdvancedID], BM_SETCHECK, uintptr(boolToInt(s.advanced)), 0)
	d.refreshLayers(false)
	for i, id := range []int{attributeTopID, attributeBottomID} {
		for j, l := range d.layers {
			if s.layer[i] == attributeLayerRef(l) {
				pSendMessageW.Call(d.fields[id], CB_SETCURSEL, uintptr(j+1), 0)
				break
			}
		}
	}
	if s.status != "" {
		setText(d.status, s.status)
	}
}

func (d *attributeDialog) selectSourcePath(path string) {
	if path == "" {
		return
	}
	for i, c := range d.sources {
		if c.Path == path {
			pSendMessageW.Call(d.fields[attributeSourceID], CB_SETCURSEL, uintptr(i), 0)
			d.sourceRef = attributeSourceRef(c)
			d.refreshLayers(true)
			d.update()
			break
		}
	}
}

func (d *attributeDialog) currentSource() (attributeSourceChoice, bool) {
	i := displaySelection(d.fields[attributeSourceID])
	if i < 0 || i >= len(d.sources) {
		return attributeSourceChoice{}, false
	}
	return d.sources[i], true
}

func (d *attributeDialog) refreshSources(first bool) {
	d.lastSourceRefresh = time.Now()
	old, wasOK := d.currentSource()
	if wasOK {
		d.sourceRef = attributeSourceRef(old)
	}
	choices := attributeSourceChoices()
	changed := len(choices) != len(d.sources)
	if !changed {
		for i, c := range choices {
			if c.Path != d.sources[i].Path || c.Label != d.sources[i].Label || c.Dataset != d.sources[i].Dataset || c.Panel != d.sources[i].Panel {
				changed = true
				break
			}
		}
	}
	d.sources = choices // refresh the captured Reader identity even if display labels are unchanged
	if !changed && !first {
		return
	}
	selected := 0
	if d.sourceRef.path != "" {
		selected = -1 // losing B must never silently turn a draft into an A request
	}
	var shownSource string
	if first && attributeViewIsOpen() {
		shownSource = attributeCurrentResult().Sources[0].Path
	}
	labels := make([]string, len(choices))
	for i, c := range choices {
		labels[i] = c.Label
		if d.sourceRef.path != "" && attributeSourceRef(c) == d.sourceRef || d.sourceRef.path == "" && first &&
			(shownSource != "" && c.Path == shownSource || shownSource == "" && c.Panel == numericalExportActivePanel && (c.Panel == 0 || c.Panel == 1)) {
			selected = i
		}
	}
	displayEditorCombo(d.fields[attributeSourceID], labels, selected)
	if len(choices) != 0 && selected < 0 {
		pSendMessageW.Call(d.fields[attributeSourceID], CB_SETCURSEL, ^uintptr(0), 0)
	}
	d.refreshLayers(true)
	d.update()
}

func (d *attributeDialog) kind() attribute.Kind {
	kinds := d.kindOptions
	if len(kinds) == 0 {
		kinds = attributeKinds
	}
	return kinds[clampInt(displaySelection(d.fields[attributeKindID]), 0, len(kinds)-1)]
}

func (d *attributeDialog) setKinds(preferred attribute.Kind) {
	d.kindOptions = attributeKindGroups[clampInt(displaySelection(d.fields[attributeGroupID]), 0, len(attributeKindGroups)-1)]
	names := make([]string, len(d.kindOptions))
	index := 0
	for i, k := range d.kindOptions {
		names[i] = attributeKindName(k)
		if k == preferred {
			index = i
		}
	}
	displayEditorCombo(d.fields[attributeKindID], names, index)
}

func (d *attributeDialog) mode() attribute.Mode {
	if i := displaySelection(d.fields[attributeModeID]); i >= 0 && i < len(d.modes) {
		return d.modes[i]
	}
	return attribute.Volume
}

func (d *attributeDialog) setModes() {
	old := d.mode()
	var names []string
	switch d.kind() {
	case attribute.RMS, attribute.MeanAbsolute, attribute.Energy:
		d.modes, names = []attribute.Mode{attribute.Sliding, attribute.Along, attribute.Between}, []string{"滑动窗", "单层位＋上下偏移", "顶层位至底层位"}
	case attribute.Maximum, attribute.Minimum:
		d.modes, names = []attribute.Mode{attribute.Along, attribute.Between}, []string{"单层位＋上下偏移", "顶层位至底层位"}
	case attribute.StructuralCurvatureMax, attribute.StructuralCurvatureMin, attribute.AmplitudeCurvatureMax, attribute.AmplitudeCurvatureMin:
		d.modes, names = []attribute.Mode{attribute.Volume, attribute.Along}, []string{"自动倾角 · 体属性", "层位引导 · 平面属性"}
	case attribute.Dip, attribute.Semblance:
		d.modes, names = []attribute.Mode{attribute.Volume}, []string{"局部反射面 · 体属性"}
	default:
		d.modes, names = []attribute.Mode{attribute.Volume}, []string{"逐道瞬时属性"}
	}
	idx := 0
	for i, m := range d.modes {
		if old == m {
			idx = i
		}
	}
	displayEditorCombo(d.fields[attributeModeID], names, idx)
	d.swapFirstInput(d.modes[idx])
	d.refreshScopes(true)
}

func (d *attributeDialog) refreshScopes(keep bool) {
	i := displaySelection(d.fields[attributeScopeID])
	if !keep {
		i = 0
	}
	names := []string{"当前可见范围", "当前完整剖面", "整个三维网格（正式计算）", "选定三维范围（正式计算）"}
	displayEditorCombo(d.fields[attributeScopeID], names, clampInt(i, 0, len(names)-1))
}

var attributeVolumeInputs = [...]int{attributeVolumeILMinID, attributeVolumeILMaxID, attributeVolumeXLMinID, attributeVolumeXLMaxID, attributeVolumeTMinID, attributeVolumeTMaxID}

func (d *attributeDialog) defaultVolumeRange() {
	if d.volumeInitialized {
		return
	}
	source, ok := d.currentSource()
	if !ok || source.source.geometry == nil || source.order || source.source.geometry.Rows() < 2 || source.source.geometry.Cols() < 2 {
		return
	}
	g := source.source.geometry.Bounds()
	_, y := seismicCompareNativeAxes(max(0, source.Panel))
	lo, hi := y.View.Min, y.View.Max
	if d.nativeHost() == volumeHwnd && volumeF != nil {
		lo, hi = volumeActiveTimeUS(float64(volumeSampleMin))/1000, volumeActiveTimeUS(float64(volumeSampleMax))/1000
	}
	defaults := []float64{float64(g.InlineMin), float64(g.InlineMax), float64(g.CrosslineMin), float64(g.CrosslineMax), lo, hi}
	for i, id := range attributeVolumeInputs {
		if f := d.fields[id]; f != 0 && strings.TrimSpace(getText(f)) == "" {
			setText(f, strconv.FormatFloat(defaults[i], 'f', -1, 64))
		}
	}
	d.volumeInitialized = true
}

func (d *attributeDialog) volumeBounds() ([6]float64, error) {
	var b [6]float64
	for i, id := range attributeVolumeInputs {
		s := strings.TrimSpace(getText(d.fields[id]))
		if i < 4 {
			n, err := strconv.ParseInt(s, 10, 32)
			if err != nil {
				return b, fmt.Errorf("请输入有效的 %s（整数线号）", getText(d.labels[id]))
			}
			b[i] = float64(n)
		} else {
			n, err := strconv.ParseFloat(s, 64)
			if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || math.Abs(n) > 1e9 {
				return b, fmt.Errorf("请输入有效的 %s", getText(d.labels[id]))
			}
			b[i] = 1000 * n // form in absolute ms; captured requests in µs
		}
	}
	if b[0] > b[1] || b[2] > b[3] || b[4] > b[5] {
		return b, fmt.Errorf("Inline、Crossline 和绝对时间的起点不能大于止点")
	}
	return b, nil
}

func (d *attributeDialog) boundDataset() string {
	if isChecked(d.fields[attributePairID]) && len(d.sources) > 0 {
		return d.sources[0].Dataset
	}
	if source, ok := d.currentSource(); ok {
		return source.Dataset
	}
	return ""
}

func (d *attributeDialog) layer(id int) *attributeLayer {
	i := displaySelection(d.fields[id]) - 1
	if i < 0 || i >= len(d.layers) {
		return nil
	}
	return d.layers[i]
}

func (d *attributeDialog) refreshLayers(keep bool) {
	prev := [2]*attributeLayer{d.layer(attributeTopID), d.layer(attributeBottomID)}
	d.layers = nil
	names := []string{"请选择已有层位"}
	for _, v := range attributeWorkspace.layers {
		if v.Dataset == d.boundDataset() {
			d.layers = append(d.layers, v)
			names = append(names, fmt.Sprintf("%s · %d 点 · 绝对 ms", v.Name, len(v.TimesUS)+len(v.TraceTimesUS)))
		}
	}
	for i, id := range []int{attributeTopID, attributeBottomID} {
		index := 0
		for j, layer := range d.layers {
			if keep && layer == prev[i] {
				index = j + 1
			}
		}
		displayEditorCombo(d.fields[id], names, index)
	}
}

// attributeResultChoices is the native dialog and Compare menu's shared
// catalogue. A position corresponds to attributeSelectResult.
func attributeResultChoices() []string {
	if attributeWorkspace.owner != compareHwnd {
		return nil
	}
	var names []string
	for i, r := range attributeWorkspace.items {
		name := fmt.Sprintf("%d · %s · %s", i+1, attributeViewTitle(r), r.Sources[0].Label)
		if r.Spec.Kind.Spatial() {
			name += fmt.Sprintf(" · 邻道半径 %d / %g ms", r.Spec.NeighborhoodRadius, r.Spec.WindowMS)
		} else if r.Spec.Kind == attribute.Phase || r.Spec.Kind == attribute.Frequency {
			name += fmt.Sprintf(" · 低包络门限 %g%%", 100*r.Spec.MinEnvelopeFraction)
		}
		if r.Scope == attributeSelectedVolume {
			name += fmt.Sprintf(" · IL %g–%g / XL %g–%g / %g–%g ms", r.Volume[0], r.Volume[1], r.Volume[2], r.Volume[3], r.Volume[4]/1000, r.Volume[5]/1000)
		}
		for role, version := range r.LayerVersions {
			if version == "" {
				continue
			}
			current := false
			for _, layer := range attributeWorkspace.layers {
				if layer.Dataset == r.Sources[0].Dataset && layer.Name == r.LayerNames[role] && layer.Version == version {
					current = true
					break
				}
			}
			if !current {
				name = "[旧层位] " + name
				break
			}
		}
		names = append(names, name)
	}
	return names
}

func (d *attributeDialog) refreshResults() {
	names := attributeResultChoices()
	displayEditorCombo(d.fields[attributeResultsID], names, attributeWorkspace.index)
	pEnableWindow.Call(d.fields[attributeExportID], uintptr(boolToInt(attributeCurrentResult() != nil && d.busy == nil)))
}

func (d *attributeDialog) update() {
	if d.initializing {
		return
	}
	d.layout()
	mode := d.mode()
	busy := d.busy != nil
	paired := isChecked(d.fields[attributePairID])
	_, sourceOK := d.currentSource()
	_, ready := d.params()
	canRun := ready == nil && sourceOK && (!paired || compareHasB()) && !busy && compareMode != 2
	selectedVolume := displaySelection(d.fields[attributeScopeID]) == attributeSelectedVolume
	var volumeErr error
	if selectedVolume {
		_, volumeErr = d.volumeBounds()
		if src, ok := d.currentSource(); ok && (src.order || src.source.geometry != nil && (src.source.geometry.Rows() < 2 || src.source.geometry.Cols() < 2)) {
			volumeErr = fmt.Errorf("选定三维范围需要可核实的三维 Inline／Crossline 几何")
		}
	}
	// Inputs remain editable during calculation. The worker owns only the
	// request captured at submission; edits are draft for the next run.
	pEnableWindow.Call(d.fields[attributeSourceID], uintptr(boolToInt(!paired)))
	pEnableWindow.Call(d.fields[attributeImportID], uintptr(boolToInt(!busy)))
	pEnableWindow.Call(d.fields[attributeForgetLayerID], uintptr(boolToInt(!busy)))
	command := "计算并保存结果"
	if selectedVolume {
		command = "计算选定三维范围"
	}
	if getText(d.fields[attributeRunID]) != command {
		setText(d.fields[attributeRunID], command)
	}
	pEnableWindow.Call(d.fields[attributePreviewID], uintptr(boolToInt(canRun)))
	pEnableWindow.Call(d.fields[attributeRunID], uintptr(boolToInt(canRun && volumeErr == nil)))
	pEnableWindow.Call(d.fields[attributeCancelID], uintptr(boolToInt(busy)))
	pEnableWindow.Call(d.fields[attributeExportID], uintptr(boolToInt(!busy && attributeCurrentResult() != nil)))
	if paired {
		setText(d.summary, "输入：原始 A 与当前 B；同属性、同参数、按真实道和绝对时间配准。")
	} else if s, ok := d.currentSource(); ok {
		setText(d.summary, "实际输入："+s.Label+" · 使用数值，不使用显示增益或色标。")
	} else {
		setText(d.summary, "没有可用地震输入。")
	}
	if ready != nil {
		setText(d.hints, ready.Error())
		return
	}
	if paired && !compareHasB() {
		setText(d.hints, "处理前后同属性比较需要先加载 B。")
		return
	}
	if volumeErr != nil {
		setText(d.hints, volumeErr.Error()+"；仍可预览当前剖面。")
		return
	}
	if d.kind().Spatial() {
		hint := "沿真实邻道估计；物理坐标可验证时使用米，否则标明编号／道序单位。"
		if d.kind().Curvature() {
			hint += " 有符号 Hessian 分量；不是几何主曲率。"
		}
		if mode == attribute.Along {
			hint += " 必须选参考层位。"
		}
		setText(d.hints, hint)
		return
	}
	switch mode {
	case attribute.Volume:
		setText(d.hints, "使用完整有效道段计算解析信号。相位／频率在低包络处标记为无效。")
	case attribute.Sliding:
		p, _ := d.params()
		s, _ := d.currentSource()
		if paired && len(d.sources) > 0 {
			s = d.sources[0]
		}
		if dt := s.source.dt; dt > 0 {
			if n, err := attribute.SlidingSamples(p.WindowMS, dt); err == nil {
				setText(d.hints, fmt.Sprintf("输入 dt %g ms：请求 %g ms，窗为连续 %d 个样点；边缘只使用实际覆盖，有效样点不足时留空。", float64(dt)/1000, p.WindowMS, n))
				return
			}
		}
		setText(d.hints, "滑动窗按每道实际采样间隔换算为连续样点，保留记录边缘和缺测。")
	default:
		setText(d.hints, "绝对时窗按真实 IL／XL 或物理道匹配；不会跨越缺道或外推缺失层位。")
	}
}

func (d *attributeDialog) params() (attribute.Params, error) {
	p := attribute.Params{Kind: d.kind(), Mode: d.mode(), MinValid: 1}
	read := func(id int) (float64, error) {
		v, err := strconv.ParseFloat(strings.TrimSpace(getText(d.fields[id])), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, fmt.Errorf("请输入有效的 %s", getText(d.labels[id]))
		}
		return v, nil
	}
	var err error
	if p.Kind.Spatial() {
		for _, field := range []struct {
			id int
			v  *int
		}{{attributeSpatialRadiusID, &p.NeighborhoodRadius}, {attributeSpatialMinimumID, &p.MinTraces}} {
			*field.v, err = strconv.Atoi(strings.TrimSpace(getText(d.fields[field.id])))
			if err != nil {
				return p, fmt.Errorf("请输入有效的 %s", getText(d.labels[field.id]))
			}
		}
		for _, field := range []struct {
			id int
			v  *float64
		}{{attributeSpatialWindowID, &p.WindowMS}, {attributeSpatialMaxDipID, &p.MaxDip}, {attributeSpatialStepID, &p.DipStep}, {attributeSpatialConfidenceID, &p.MinConfidence}, {attributeSpatialAlignmentID, &p.AlignRadiusMS}} {
			*field.v, err = read(field.id)
			if err != nil {
				return p, err
			}
		}
		if p.Mode == attribute.Along && d.layer(attributeTopID) == nil {
			return p, fmt.Errorf("沿层曲率需要有效参考层位：请选择或导入。")
		}
		return p, p.Validate()
	}
	switch p.Mode {
	case attribute.Volume:
		if p.Kind == attribute.Phase || p.Kind == attribute.Frequency {
			p.MinEnvelopeFraction, err = read(attributeThresholdID)
			p.MinEnvelopeFraction /= 100
		}
	case attribute.Sliding:
		p.WindowMS, err = read(attributeFirstID)
	case attribute.Along:
		p.TopOffsetMS, err = read(attributeFirstID)
		if err == nil {
			p.BottomOffsetMS, err = read(attributeLastID)
		}
		if err == nil && d.layer(attributeTopID) == nil {
			err = fmt.Errorf("沿层提取需要参考层位：选择已有层位或导入层位。")
		}
	case attribute.Between:
		a, b := d.layer(attributeTopID), d.layer(attributeBottomID)
		if a == nil || b == nil || a == b {
			err = fmt.Errorf("层间提取需要两条不同的顶／底层位。")
		}
	}
	if err != nil {
		return p, err
	}
	if p.Mode != attribute.Volume {
		n, e := strconv.Atoi(strings.TrimSpace(getText(d.fields[attributeMinValidID])))
		if e != nil || n < 1 {
			return p, fmt.Errorf("最少有效样点必须是正整数。")
		}
		p.MinValid = n
	}
	return p, p.Validate()
}

func (d *attributeDialog) layout() {
	dpi := displayDPI(d.h)
	px := func(n int) int { return displayPixelDIP(float64(n), dpi) }
	r := clientRect(d.h)
	w, h := int(r.Right), int(r.Bottom)
	pad, gap, row, lh := px(15), px(9), px(31), px(23)
	if h < px(525) {
		row = px(26)
	}
	if h < px(492) {
		row, lh = px(22), px(20)
	}
	seen := make(map[uintptr]bool)
	set := func(c uintptr, x, y, ww, hh int) {
		if c == 0 {
			return
		}
		seen[c] = true
		pMoveWindow.Call(c, uintptr(x), uintptr(y), uintptr(max(1, ww)), uintptr(hh), 1)
		if style, _, _ := poststackToolGetStyle.Call(c, ^uintptr(15)); style&WS_VISIBLE == 0 {
			pShowWindow.Call(c, SW_SHOWNA)
		}
	}
	span := w - 2*pad
	half := (span - gap) / 2
	f := func(id, x, y, width, labelW int) {
		set(d.labels[id], x, y+px(3), labelW, lh)
		hh := lh
		switch id {
		case attributeSourceID, attributeGroupID, attributeKindID, attributeModeID, attributeScopeID, attributeTopID, attributeBottomID, attributeResultsID:
			hh = px(210)
		}
		set(d.fields[id], x+labelW, y, width-labelW, hh)
	}
	y := px(12)
	f(attributeSourceID, pad, y, span, px(76))
	y += row
	set(d.summary, pad, y, span, lh)
	y += row
	f(attributeGroupID, pad, y, half, px(76))
	f(attributeKindID, pad+half+gap, y, half, px(76))
	y += row
	f(attributeModeID, pad, y, half, px(76))
	f(attributeScopeID, pad+half+gap, y, half, px(76))
	y += row
	set(d.fields[attributePairID], pad, y, span, lh)
	y += row
	if displaySelection(d.fields[attributeScopeID]) == attributeSelectedVolume {
		quarter := (span - 3*gap) / 4
		for i, id := range attributeVolumeInputs {
			if i < 4 {
				labelW := 64
				if i > 1 {
					labelW = 78
				}
				f(id, pad+i*(quarter+gap), y, quarter, px(labelW))
			} else {
				f(id, pad+(i-4)*(half+gap), y+row, half, px(130))
			}
		}
		y += 2 * row
	}
	if d.kind().Spatial() {
		if d.mode() == attribute.Along {
			f(attributeTopID, pad, y, half, px(105))
			set(d.fields[attributeImportID], pad+half+gap, y, px(106), lh)
			set(d.fields[attributeForgetLayerID], pad+half+px(106)+2*gap, y, px(112), lh)
			y += row
		}
		f(attributeSpatialRadiusID, pad, y, half, px(145))
		f(attributeSpatialWindowID, pad+half+gap, y, half, px(145))
		y += row
		set(d.fields[attributeSpatialAdvancedID], pad, y, half, lh)
		f(attributeSpatialMinimumID, pad+half+gap, y, half, px(145))
		y += row
		if isChecked(d.fields[attributeSpatialAdvancedID]) {
			f(attributeSpatialMaxDipID, pad, y, half, px(155))
			f(attributeSpatialStepID, pad+half+gap, y, half, px(155))
			y += row
			f(attributeSpatialConfidenceID, pad, y, half, px(155))
			f(attributeSpatialAlignmentID, pad+half+gap, y, half, px(155))
			y += row
		}
	} else {
		switch d.mode() {
		case attribute.Volume:
			if d.kind() == attribute.Phase || d.kind() == attribute.Frequency {
				f(attributeThresholdID, pad, y, half, px(124))
				y += row
			}
		case attribute.Sliding:
			setText(d.labels[attributeFirstID], "窗长（ms）")
			f(attributeFirstID, pad, y, half, px(124))
			f(attributeMinValidID, pad+half+gap, y, half, px(108))
			y += row
		case attribute.Along, attribute.Between:
			f(attributeTopID, pad, y, half, px(105))
			if d.mode() == attribute.Between {
				f(attributeBottomID, pad+half+gap, y, half, px(108))
			}
			y += row
			set(d.fields[attributeImportID], pad, y, px(106), lh)
			set(d.fields[attributeForgetLayerID], pad+px(106)+gap, y, px(112), lh)
			y += row
			if d.mode() == attribute.Along {
				setText(d.labels[attributeFirstID], "上偏移（ms）")
				f(attributeFirstID, pad, y, half, px(124))
				f(attributeLastID, pad+half+gap, y, half, px(108))
				y += row
			}
			f(attributeMinValidID, pad, y, half, px(124))
			y += row
		}
	}
	set(d.hints, pad, y, span, px(37))
	f(attributeResultsID, pad, h-px(104), span, px(76))
	set(d.status, pad, h-px(70), span, px(29))
	buttons := []struct{ id, width int }{{attributeLeaveID, 52}, {attributeCancelID, 72}, {attributeExportID, 106}, {attributeRunID, 132}, {attributePreviewID, 106}}
	x := w - pad
	for _, b := range buttons {
		bw := px(b.width)
		x -= bw
		set(d.fields[b.id], x, h-px(39), bw, px(26))
		x -= gap
	}
	for _, group := range []map[int]uintptr{d.fields, d.labels} {
		for _, c := range group {
			if c != 0 && !seen[c] {
				pShowWindow.Call(c, SW_HIDE)
			}
		}
	}
}

func (d *attributeDialog) begin(action string, detached bool, work func(context.Context) attributeDialogCompletion) {
	if d.busy != nil || d.owner != compareHwnd || activeAttributeDialog != d {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.busy, d.ctx, d.key = cancel, ctx, attributeTaskIdentity()
	d.detached, d.selection = detached, attributeWorkspace.selection
	done := make(chan attributeDialogCompletion, 1)
	d.done = done
	setText(d.status, action+"…")
	d.update()
	go func() { done <- work(ctx) }()
}

func (d *attributeDialog) finish() {
	if d.done == nil || activeAttributeDialog != d {
		return
	}
	stale := !d.key.stillMatches(attributeTaskIdentity(), d.detached) || attributeWorkspace.owner != d.owner
	if stale {
		d.busy()
	}
	select {
	case got := <-d.done:
		canceled := d.ctx != nil && d.ctx.Err() != nil
		d.busy()
		d.busy, d.ctx, d.done = nil, nil, nil
		selectResult := d.selection == attributeWorkspace.selection
		switch {
		case stale:
			setText(d.status, "资料或视窗已变化；已舍弃旧任务结果。")
		case canceled:
			setText(d.status, "任务已取消；参数草稿保留。")
		case got.err != nil:
			setText(d.status, got.err.Error())
			if got.result != nil {
				d.publishResult(got.result, selectResult)
			}
		case len(got.layers) > 0:
			for _, a := range got.layers {
				updated := false
				for i, b := range attributeWorkspace.layers {
					if a.Name == b.Name && a.Dataset == b.Dataset {
						attributeWorkspace.layers[i] = a
						updated = true
						break
					}
				}
				if !updated {
					attributeWorkspace.layers = append(attributeWorkspace.layers, a)
				}
			}
			d.refreshLayers(true)
			d.refreshResults()
			if d.layer(attributeTopID) == nil {
				for i, v := range d.layers {
					if v == got.layers[0] {
						pSendMessageW.Call(d.fields[attributeTopID], CB_SETCURSEL, uintptr(i+1), 0)
						break
					}
				}
			}
			setText(d.status, fmt.Sprintf("已导入 %d 条层位；旧结果保留计算时的层位版本。", len(got.layers)))
		case got.result != nil:
			d.publishResult(got.result, selectResult)
			status := fmt.Sprintf("完成 · %d 道 · 计算 %s", len(got.result.Rows[0]), got.result.Elapsed.Round(time.Millisecond))
			if got.path != "" {
				status += " · 已保存 " + filepath.Base(got.path)
			}
			if !selectResult {
				status += " · 已登记，保留当前显示选择"
			}
			setText(d.status, status)
		case got.path != "":
			setText(d.status, "已导出 "+filepath.Base(got.path))
		}
		d.refreshSources(false)
		d.update()
	default:
	}
}

func (d *attributeDialog) publishResult(r *attributeResult, selectResult bool) {
	// A single result is itself bounded by the numerical reader. Also limit
	// total retained arrays across many results without touching the B cache.
	const maxBytes = 384 << 20
	bytes := func(r *attributeResult) int64 {
		var n int64
		for _, side := range r.Rows {
			for _, tr := range side {
				n += int64(256 + 8*len(tr.Input) + 8*len(tr.Values) + len(tr.Valid) + 56*len(tr.Windows) + 4*len(tr.SpatialCount) + 4*len(tr.Confidence))
			}
		}
		return n
	}
	total := bytes(r)
	for _, old := range attributeWorkspace.items {
		total += bytes(old)
	}
	for len(attributeWorkspace.items) > 0 && (len(attributeWorkspace.items) >= 24 || total > maxBytes) {
		total -= bytes(attributeWorkspace.items[0])
		attributeWorkspace.items[0] = nil
		attributeWorkspace.items = attributeWorkspace.items[1:]
		attributeWorkspace.index--
	}
	attributeWorkspace.items = append(attributeWorkspace.items, r)
	if selectResult {
		attributeWorkspace.index = len(attributeWorkspace.items) - 1
		attributeSetViewOpen(true)
		if d.nativeHost() == volumeHwnd && volumeHwnd != 0 {
			volumeAttributePublishForVolume(r)
		}
	} else if attributeWorkspace.index < 0 {
		attributeSetViewOpen(false)
	}
	d.refreshResults()
}

func attributeFileDialog(owner uintptr, def string, saving bool) string {
	buf := make([]uint16, 32768)
	copy(buf, syscall.StringToUTF16(def))
	filter := []uint16{'C', 'S', 'V', '/', 'T', 'S', 'V', 0, '*', '.', 'c', 's', 'v', ';', '*', '.', 't', 's', 'v', ';', '*', '.', 't', 'x', 't', 0, 0}
	flags := uint32(OFN_EXPLORER | OFN_FILEMUSTEXIST | OFN_HIDEREADONLY)
	if saving {
		flags = OFN_EXPLORER
	}
	f := OPENFILENAME{LStructSize: uint32(unsafe.Sizeof(OPENFILENAME{})), HwndOwner: owner, LpstrFilter: uintptr(unsafe.Pointer(&filter[0])), NFilterIndex: 1, LpstrFile: uintptr(unsafe.Pointer(&buf[0])), NMaxFile: uint32(len(buf)), Flags: flags, LpstrDefExt: uintptr(unsafe.Pointer(u16("csv")))}
	var ok uintptr
	if saving {
		ok, _, _ = pGetSaveFileNameW.Call(uintptr(unsafe.Pointer(&f)))
	} else {
		ok, _, _ = pGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&f)))
	}
	if ok == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

func attributeChooseSave(owner uintptr, name string) string {
	if strings.EqualFold(filepath.Ext(name), ".csv") {
		return attributeFileDialog(owner, name, true)
	}
	return saveSegyDialogWithOverwrite(owner, name, false)
}

func attributeAlternateSaveName(path string, n int) string {
	ext := filepath.Ext(path)
	return fmt.Sprintf("%s_%d%s", strings.TrimSuffix(path, ext), n, ext)
}

func (d *attributeDialog) run(formal bool) {
	p, err := d.params()
	if err != nil {
		setText(d.hints, err.Error())
		return
	}
	source, ok := d.currentSource()
	if !ok {
		return
	}
	scope := displaySelection(d.fields[attributeScopeID])
	if scope < 0 {
		scope = attributeVisible
	}
	if !formal && scope == attributeWholeVolume {
		scope = attributeCurrentLine
	} else if !formal && scope == attributeSelectedVolume {
		scope = attributeVisible
	}
	selectedVolume := scope == attributeSelectedVolume
	paired := isChecked(d.fields[attributePairID])
	q, err := captureAttributeRequest(source, p, scope, paired, [2]*attributeLayer{d.layer(attributeTopID), d.layer(attributeBottomID)})
	if err != nil {
		setText(d.status, err.Error())
		return
	}
	if selectedVolume {
		if q.Volume, err = d.volumeBounds(); err != nil {
			setText(d.status, err.Error())
			return
		}
		d.begin("计算选定三维范围", true, func(ctx context.Context) attributeDialogCompletion {
			r, err := computeAttributeResult(ctx, q)
			return attributeDialogCompletion{result: r, err: err}
		})
		return
	}
	if formal {
		// Prompt before starting work. A project can choose its output path
		// without freezing the UI or implicitly overwriting another result.
		template := attributeResult{ID: time.Now().Format("20060102_150405"), Spec: p, Sources: q.Sources, Paired: paired}
		name := template.DefaultFilename(0)
		key := attributeTaskIdentity()
		path := attributeChooseSave(d.h, name)
		if path == "" || !key.stillMatches(attributeTaskIdentity(), attributeScopeVolume(scope)) || activeAttributeDialog != d {
			return
		}
		var pairedPath string
		if paired {
			ext := filepath.Ext(path)
			pairedPath = strings.TrimSuffix(path, ext) + "_B" + ext
		}
		d.begin("计算并保存属性", attributeScopeVolume(scope), func(ctx context.Context) attributeDialogCompletion {
			if pairedPath != "" {
				if _, err := os.Stat(pairedPath); err == nil {
					return attributeDialogCompletion{err: fmt.Errorf("B 属性目标已存在：%s；请另选 A 目标名", filepath.Base(pairedPath))}
				}
			}
			r, err := computeAttributeResult(ctx, q)
			if err != nil {
				return attributeDialogCompletion{err: err}
			}
			if err = exportAttributeResult(ctx, path, r, 0); err != nil {
				return attributeDialogCompletion{err: err}
			}
			if pairedPath != "" {
				if err = exportAttributeResult(ctx, pairedPath, r, 1); err != nil {
					return attributeDialogCompletion{result: r, path: path, err: fmt.Errorf("A 属性已保存；B 未保存：%w", err)}
				}
			}
			return attributeDialogCompletion{result: r, path: path}
		})
		return
	}
	d.begin("计算当前剖面属性", false, func(ctx context.Context) attributeDialogCompletion {
		r, err := computeAttributeResult(ctx, q)
		return attributeDialogCompletion{result: r, err: err}
	})
}

func (d *attributeDialog) export() {
	r := attributeCurrentResult()
	if r == nil {
		return
	}
	side := 0
	if r.Paired {
		switch askYesNoCancel(d.h, "导出属性", "是：导出处理后 B 属性\n否：导出原始 A 属性\n取消：不导出") {
		case 6:
			side = 1
		case 7:
		default:
			return
		}
	}
	name := r.DefaultFilename(side)
	key := attributeTaskIdentity()
	path := attributeChooseSave(d.h, name)
	if path == "" || !key.stillMatches(attributeTaskIdentity(), true) {
		return
	}
	d.begin("导出属性", true, func(ctx context.Context) attributeDialogCompletion {
		if _, err := os.Stat(path); err == nil {
			return attributeDialogCompletion{err: fmt.Errorf("目标已存在，可换用 %s", filepath.Base(attributeAlternateSaveName(path, 2)))}
		}
		return attributeDialogCompletion{path: path, err: exportAttributeResult(ctx, path, r, side)}
	})
}

func attributeDialogProc(h uintptr, msg uint32, wp, lp uintptr) uintptr {
	d := activeAttributeDialog
	if d != nil && d.h == h && !d.initializing {
		switch msg {
		case WM_SIZE:
			d.layout()
			return 0
		case WM_GETMINMAXINFO:
			if lp != 0 {
				m := (*MINMAXINFO)(unsafe.Pointer(lp))
				area, dpi := algorithmMonitorArea(d.h), displayDPI(d.h)
				m.PtMinTrackSize.X = min(area.Right-area.Left, int32(displayPixelDIP(600, dpi)))
				m.PtMinTrackSize.Y = min(area.Bottom-area.Top, int32(displayPixelDIP(510, dpi)))
			}
			return 0
		case 0x02e0: // WM_DPICHANGED
			if lp != 0 {
				r := *(*RECT)(unsafe.Pointer(lp))
				pSetWindowPos.Call(h, 0, uintptr(r.Left), uintptr(r.Top), uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top), 0x14)
			}
			d.layout()
			return 0
		case 0x0113:
			if wp == attributeDialogTimer {
				d.finish()
				if time.Since(d.lastSourceRefresh) > time.Second {
					d.refreshSources(false)
				}
				return 0
			}
		case WM_COMMAND:
			id, code := int(wp&0xffff), int(wp>>16&0xffff)
			switch id {
			case 2, attributeLeaveID:
				closeOwnedSettingsWindow(h, d.nativeHost())
			case attributeCancelID:
				if d.busy != nil {
					d.busy()
					setText(d.status, "正在取消…")
				}
			case attributeGroupID:
				if code == 1 {
					d.setKinds(d.kind())
					d.setModes()
					d.update()
				}
			case attributeSpatialAdvancedID:
				d.update()
			case attributeKindID:
				if code == 1 {
					d.setModes()
					d.update()
				}
			case attributeModeID:
				if code == 1 {
					d.swapFirstInput(d.mode())
					d.update()
				}
			case attributeScopeID:
				if code == 1 {
					d.defaultVolumeRange()
					d.update()
				}
			case attributeSourceID:
				if code == 1 {
					if source, ok := d.currentSource(); ok {
						d.sourceRef = attributeSourceRef(source)
					}
					d.refreshLayers(true)
					d.defaultVolumeRange()
					d.update()
				}
			case attributePairID:
				d.refreshLayers(true)
				d.update()
			case attributeTopID, attributeBottomID:
				if code == 1 {
					d.update()
				}
			case attributeFirstID, attributeLastID, attributeThresholdID, attributeMinValidID, attributeSpatialRadiusID, attributeSpatialWindowID, attributeSpatialMaxDipID, attributeSpatialStepID, attributeSpatialConfidenceID, attributeSpatialAlignmentID, attributeSpatialMinimumID, attributeVolumeILMinID, attributeVolumeILMaxID, attributeVolumeXLMinID, attributeVolumeXLMaxID, attributeVolumeTMinID, attributeVolumeTMaxID:
				if code == 0x0300 {
					d.update()
				}
			case attributeImportID:
				binding := d.boundDataset()
				if binding != "" && d.busy == nil {
					path := attributeFileDialog(h, "", false)
					if path != "" {
						d.begin("读取层位", true, func(ctx context.Context) attributeDialogCompletion {
							v, e := attributeImportLayers(ctx, path, binding)
							return attributeDialogCompletion{layers: v, err: e}
						})
					}
				}
			case attributeForgetLayerID:
				if layer := d.layer(attributeTopID); layer != nil && d.busy == nil {
					for i, v := range attributeWorkspace.layers {
						if v == layer {
							attributeWorkspace.layers = append(attributeWorkspace.layers[:i], attributeWorkspace.layers[i+1:]...)
							break
						}
					}
					d.refreshLayers(true)
					d.refreshResults()
					d.update()
					setText(d.status, "层位已从选择列表移除；旧结果保留原层位快照。")
				}
			case attributeResultsID:
				if code == 1 {
					attributeSelectResult(displaySelection(d.fields[id]))
					d.update()
				}
			case attributePreviewID:
				if d.busy == nil {
					d.run(false)
				}
			case attributeRunID:
				if d.busy == nil {
					d.run(true)
				}
			case attributeExportID:
				if d.busy == nil {
					d.export()
				}
			}
			return 0
		case WM_CLOSE:
			closeOwnedSettingsWindow(h, d.nativeHost())
			return 0
		case WM_DESTROY:
			d.rememberFrame()
			if attributeWorkspace.owner == d.owner {
				attributeWorkspace.draft = d.captureDraft()
			}
			if d.busy != nil {
				d.busy()
			}
			pKillTimer.Call(h, attributeDialogTimer)
			activeAttributeDialog = nil
			return 0
		}
	}
	r, _, _ := pDefWindowProcW.Call(h, uintptr(msg), wp, lp)
	return r
}

func attributeSelectResult(index int) {
	if attributeWorkspace.owner != compareHwnd || index < 0 || index >= len(attributeWorkspace.items) {
		return
	}
	attributeWorkspace.index = index
	attributeWorkspace.selection++
	attributeSetViewOpen(true)
	if d := activeAttributeDialog; d != nil && d.owner == compareHwnd && displaySelection(d.fields[attributeResultsID]) != index {
		pSendMessageW.Call(d.fields[attributeResultsID], CB_SETCURSEL, uintptr(index), 0)
	}
}

func attributePreTranslate(m *MSG) bool {
	if d := activeAttributeDialog; d != nil {
		if child, _, _ := pIsChild.Call(d.h, m.Hwnd); m.Hwnd != d.h && child == 0 {
			return false
		}
		if m.Message == WM_KEYDOWN && m.WParam == 0x1b {
			closeOwnedSettingsWindow(d.h, d.nativeHost())
			return true
		}
		r, _, _ := attributeIsDialogMessage.Call(d.h, uintptr(unsafe.Pointer(m)))
		return r != 0
	}
	return false
}
