//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unsafe"
)

const (
	IDVX_A                    = 7101
	IDVX_B                    = 7102
	IDVX_D                    = 7103
	IDVX_IL0                  = 7104
	IDVX_IL1                  = 7105
	IDVX_XL0                  = 7106
	IDVX_XL1                  = 7107
	IDVX_T0                   = 7108
	IDVX_T1                   = 7109
	IDVX_OK                   = 7110
	IDVX_CANCEL               = 7111
	WM_VOLUME_EXPORT_PROGRESS = WM_USER + 303
)

type volumeExportControls struct {
	a, b, d            uintptr
	il0, il1, xl0, xl1 uintptr
	t0, t1             uintptr
	ok, cancel, note   uintptr
}

type volumeExportJob struct {
	id            uintptr
	dialog, owner uintptr
	ctx           context.Context
	cancel        context.CancelFunc
	events        chan volumeExportEvent
}

type volumeExportEvent struct {
	plan volumeRangeExportPlan
	path string // nonempty only after the write stage
	err  error
}

var (
	volumeExportHwnd uintptr
	vex              volumeExportControls
	volumeExportID   uintptr
	volumeExportTask *volumeExportJob
)

func volumeExportKind() int {
	if vex.d != 0 && isChecked(vex.d) {
		return 2
	}
	if vex.b != 0 && isChecked(vex.b) {
		return 1
	}
	return 0
}

func volumeExportScene(kind int) (volumeSceneState, bool) {
	side := 0
	if kind == 1 {
		side = 1
	}
	if volumeActiveSide == side && volumeF != nil && volumeG != nil {
		return captureVolumeSceneState(), true
	}
	if volumeScenes[side].valid {
		return volumeScenes[side], true
	}
	return volumeSceneState{}, false
}

func setVolumeExportDefaults(kind int) {
	st, ok := volumeExportScene(kind)
	if !ok || st.g == nil || st.f == nil {
		return
	}
	b := st.g.Bounds()
	setText(vex.il0, fmt.Sprintf("%d", b.InlineMin))
	setText(vex.il1, fmt.Sprintf("%d", b.InlineMax))
	setText(vex.xl0, fmt.Sprintf("%d", b.CrosslineMin))
	setText(vex.xl1, fmt.Sprintf("%d", b.CrosslineMax))
	sm0, sm1 := st.sampleMin, st.sampleMax
	if sm0 < 0 {
		sm0 = 0
	}
	if sm1 < sm0 || sm1 >= st.f.Info.SamplesPerTrace {
		sm1 = st.f.Info.SamplesPerTrace - 1
	}
	setText(vex.t0, volumeExportTimeText(volumeSceneTimeUS(st, float64(sm0))/1000))
	setText(vex.t1, volumeExportTimeText(volumeSceneTimeUS(st, float64(sm1))/1000))
	setText(vex.note, "时间为绝对毫秒，含首尾；导出按实际采样位置裁切。")
}

func showVolumeExportDialog() {
	if volumeExportHwnd != 0 {
		pSetForeground.Call(volumeExportHwnd)
		return
	}
	if volumeF == nil || volumeG == nil {
		message(volumeHwnd, "导出三维范围", "当前没有可导出的三维数据。", MB_OK|MB_ICONINFORMATION)
		return
	}
	h, _, _ := pCreateWindowExW.Call(1, uintptr(unsafe.Pointer(u16("Limage64VolumeExport"))), uintptr(unsafe.Pointer(u16("导出三维 SEG-Y 范围"))),
		WS_POPUP|WS_CAPTION|WS_SYSMENU, uintptr(CW_USEDEFAULT), uintptr(CW_USEDEFAULT), 500, 320, volumeHwnd, 0, 0, 0)
	if h == 0 {
		return
	}
	volumeExportHwnd = h
	createVolumeExportUI()
	pShowWindow.Call(h, SW_SHOW)
	pUpdateWindow.Call(h)
}

func createVolumeExportUI() {
	vex = volumeExportControls{}
	createCtrl(volumeExportHwnd, "BUTTON", "导出对象", WS_CHILD|WS_VISIBLE|BS_GROUPBOX, 14, 12, 456, 54, 0)
	vex.a = createCtrl(volumeExportHwnd, "BUTTON", "A", WS_CHILD|WS_VISIBLE|WS_TABSTOP|WS_GROUP|BS_AUTORADIOBUTTON, 30, 34, 54, 18, IDVX_A)
	vex.b = createCtrl(volumeExportHwnd, "BUTTON", "B", WS_CHILD|WS_VISIBLE|WS_TABSTOP|BS_AUTORADIOBUTTON, 112, 34, 54, 18, IDVX_B)
	vex.d = createCtrl(volumeExportHwnd, "BUTTON", "差 A-B", WS_CHILD|WS_VISIBLE|WS_TABSTOP|BS_AUTORADIOBUTTON, 194, 34, 86, 18, IDVX_D)
	if !volumeScenes[1].valid {
		pEnableWindow.Call(vex.b, 0)
		pEnableWindow.Call(vex.d, 0)
	}
	kind := 0
	if volumeCompareMode && volumeActiveSide == 1 && volumeScenes[1].valid {
		kind = 1
	}
	setRadio(vex.a, kind == 0)
	setRadio(vex.b, kind == 1)
	setRadio(vex.d, false)

	createCtrl(volumeExportHwnd, "BUTTON", "空间 / 时间范围", WS_CHILD|WS_VISIBLE|BS_GROUPBOX, 14, 76, 456, 150, 0)
	// Use a wider label column than v1.7.1.  Chinese UI fonts at 125–150% DPI
	// were wrapping/truncating "Inline 起始" / "Crossline 起始" in 76 px.
	createLabel(volumeExportHwnd, "Inline 起始：", 28, 102, 104, 20)
	vex.il0 = createCtrl(volumeExportHwnd, "EDIT", "", WS_CHILD|WS_VISIBLE|WS_TABSTOP|WS_BORDER|ES_AUTOHSCROLL, 136, 99, 92, 22, IDVX_IL0)
	createLabel(volumeExportHwnd, "终止：", 254, 102, 48, 20)
	vex.il1 = createCtrl(volumeExportHwnd, "EDIT", "", WS_CHILD|WS_VISIBLE|WS_TABSTOP|WS_BORDER|ES_AUTOHSCROLL, 306, 99, 94, 22, IDVX_IL1)
	createLabel(volumeExportHwnd, "Crossline 起始：", 28, 136, 104, 20)
	vex.xl0 = createCtrl(volumeExportHwnd, "EDIT", "", WS_CHILD|WS_VISIBLE|WS_TABSTOP|WS_BORDER|ES_AUTOHSCROLL, 136, 133, 92, 22, IDVX_XL0)
	createLabel(volumeExportHwnd, "终止：", 254, 136, 48, 20)
	vex.xl1 = createCtrl(volumeExportHwnd, "EDIT", "", WS_CHILD|WS_VISIBLE|WS_TABSTOP|WS_BORDER|ES_AUTOHSCROLL, 306, 133, 94, 22, IDVX_XL1)
	createLabel(volumeExportHwnd, "绝对时间起始：", 28, 170, 104, 20)
	vex.t0 = createCtrl(volumeExportHwnd, "EDIT", "", WS_CHILD|WS_VISIBLE|WS_TABSTOP|WS_BORDER|ES_AUTOHSCROLL, 136, 167, 92, 22, IDVX_T0)
	createLabel(volumeExportHwnd, "ms", 232, 170, 20, 20)
	createLabel(volumeExportHwnd, "终止：", 254, 170, 48, 20)
	vex.t1 = createCtrl(volumeExportHwnd, "EDIT", "", WS_CHILD|WS_VISIBLE|WS_TABSTOP|WS_BORDER|ES_AUTOHSCROLL, 306, 167, 94, 22, IDVX_T1)
	vex.note = createCtrl(volumeExportHwnd, "STATIC", "", WS_CHILD|WS_VISIBLE, 28, 194, 416, 37, 0)

	vex.ok = createCtrl(volumeExportHwnd, "BUTTON", "导出...", WS_CHILD|WS_VISIBLE|WS_TABSTOP|BS_DEFPUSHBUTTON, 142, 242, 88, 28, IDVX_OK)
	vex.cancel = createCtrl(volumeExportHwnd, "BUTTON", "取消", WS_CHILD|WS_VISIBLE|WS_TABSTOP|BS_PUSHBUTTON, 268, 242, 88, 28, IDVX_CANCEL)
	setVolumeExportDefaults(kind)
}

func parseIntCtrl(h uintptr) (int32, error) {
	v, err := strconv.ParseInt(strings.TrimSpace(getText(h)), 10, 32)
	return int32(v), err
}
func parseFloatCtrl(h uintptr) (float64, error) {
	return strconv.ParseFloat(strings.TrimSpace(getText(h)), 64)
}

func isVolumeExportNumericEdit(h uintptr) bool {
	if volumeExportHwnd == 0 || h == 0 {
		return false
	}
	return h == vex.il0 || h == vex.il1 || h == vex.xl0 || h == vex.xl1 || h == vex.t0 || h == vex.t1
}

// handleVolumeExportNumpadKey makes the physical numeric keypad deterministic
// in the export range fields.  With NumLock on Windows sends VK_NUMPAD0..9;
// with NumLock off the same physical keys become navigation keys (e.g.
// NumPad-1 -> VK_END).  The latter was reported as "NumPad 1 cannot be used".
// Dedicated navigation keys are extended keys, so they keep their normal edit
// behavior while the non-extended keypad variants are converted to digits.
func handleVolumeExportNumpadKey(h, key, lParam uintptr) bool {
	if !isVolumeExportNumericEdit(h) {
		return false
	}
	var ch uintptr
	if key >= VK_NUMPAD0 && key <= VK_NUMPAD9 {
		ch = uintptr('0') + (key - VK_NUMPAD0)
	} else {
		extended := (lParam & (uintptr(1) << 24)) != 0
		switch key {
		case VK_END:
			if !extended {
				ch = '1'
			}
		case VK_DOWN:
			if !extended {
				ch = '2'
			}
		case VK_NEXT:
			if !extended {
				ch = '3'
			}
		case VK_LEFT:
			if !extended {
				ch = '4'
			}
		case VK_CLEAR:
			if !extended {
				ch = '5'
			}
		case VK_RIGHT:
			if !extended {
				ch = '6'
			}
		case VK_HOME:
			if !extended {
				ch = '7'
			}
		case VK_UP:
			if !extended {
				ch = '8'
			}
		case VK_PRIOR:
			if !extended {
				ch = '9'
			}
		case VK_INSERT:
			if !extended {
				ch = '0'
			}
		case VK_DELETE:
			if !extended {
				ch = '.'
			}
		case VK_DECIMAL:
			ch = '.'
		case VK_ADD:
			ch = '+'
		case VK_SUBTRACT:
			ch = '-'
		}
	}
	if ch == 0 {
		return false
	}
	pSendMessageW.Call(h, WM_CHAR, ch, 1)
	return true
}

func volumeExportTimeText(ms float64) string {
	return strconv.FormatFloat(ms, 'f', -1, 64)
}

func defaultVolumeExportName(src, kind string, il0, il1, xl0, xl1 int32, t0, t1 float64) string {
	base := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
	if base == "" {
		base = "SeisForgeStudio"
	}
	return fmt.Sprintf("%s_%s_IL%d-%d_XL%d-%d_T%s-%sms.sgy", base, kind, il0, il1, xl0, xl1, volumeExportTimeText(t0), volumeExportTimeText(t1))
}

func volumeExportSetWorking(working bool, note string) {
	if volumeExportHwnd == 0 {
		return
	}
	var enabled uintptr = 1
	if working {
		enabled = 0
	}
	for _, h := range []uintptr{vex.a, vex.il0, vex.il1, vex.xl0, vex.xl1, vex.t0, vex.t1, vex.ok} {
		pEnableWindow.Call(h, enabled)
	}
	updateVolumeExportAvailability()
	if working {
		setText(vex.cancel, "取消任务")
	} else {
		setText(vex.cancel, "关闭")
	}
	setText(vex.note, note)
}

func updateVolumeExportAvailability() {
	if volumeExportHwnd == 0 {
		return
	}
	var enabled uintptr
	if volumeExportTask == nil && volumeScenes[1].valid {
		enabled = 1
	}
	pEnableWindow.Call(vex.b, enabled)
	pEnableWindow.Call(vex.d, enabled)
}

func startVolumeRangeExport() {
	if volumeExportTask != nil {
		return
	}
	kind := volumeExportKind()
	st, ok := volumeExportScene(kind)
	if !ok || st.f == nil || st.g == nil {
		message(volumeExportHwnd, "导出三维范围", "所选数据不可用。", MB_OK|MB_ICONERROR)
		return
	}
	il0, e0 := parseIntCtrl(vex.il0)
	il1, e1 := parseIntCtrl(vex.il1)
	xl0, e2 := parseIntCtrl(vex.xl0)
	xl1, e3 := parseIntCtrl(vex.xl1)
	t0, e4 := parseFloatCtrl(vex.t0)
	t1, e5 := parseFloatCtrl(vex.t1)
	if e0 != nil || e1 != nil || e2 != nil || e3 != nil || e4 != nil || e5 != nil || math.IsNaN(t0) || math.IsNaN(t1) || math.IsInf(t0, 0) || math.IsInf(t1, 0) || t0 > t1 {
		message(volumeExportHwnd, "导出三维范围", "请输入有效的 IL / XL 和绝对时间（ms），时间起始不得大于终止。", MB_OK|MB_ICONERROR)
		return
	}
	il0, il1 = min(il0, il1), max(il0, il1)
	xl0, xl1 = min(xl0, xl1), max(xl0, xl1)
	bnd := st.g.Bounds()
	if il0 < bnd.InlineMin || il1 > bnd.InlineMax || xl0 < bnd.CrosslineMin || xl1 > bnd.CrosslineMax {
		message(volumeExportHwnd, "导出三维范围", fmt.Sprintf("范围超出当前数据：IL %d..%d，XL %d..%d。", bnd.InlineMin, bnd.InlineMax, bnd.CrosslineMin, bnd.CrosslineMax), MB_OK|MB_ICONERROR)
		return
	}
	q := volumeRangeExportRequest{kind: kind, il0: il0, il1: il1, xl0: xl0, xl1: xl1, t0: t0, t1: t1}
	for side := range q.sources {
		if scene, exists := volumeExportScene(side); exists && scene.f != nil {
			identity, err := scene.f.SourceFileInfo()
			if err != nil {
				message(volumeExportHwnd, "导出三维范围", err.Error(), MB_OK|MB_ICONERROR)
				return
			}
			q.sources[side] = volumeRangeExportSource{path: scene.path, geometry: scene.g, identity: identity}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	volumeExportID++
	job := &volumeExportJob{id: volumeExportID, dialog: volumeExportHwnd, owner: volumeHwnd, ctx: ctx, cancel: cancel, events: make(chan volumeExportEvent, 1)}
	volumeExportTask = job
	volumeExportSetWorking(true, "正在逐道核对真实时间和几何配对…")
	go func() {
		p, err := planVolumeRangeExport(job.ctx, q)
		job.post(volumeExportEvent{plan: p, err: err})
	}()
}

func (job *volumeExportJob) post(event volumeExportEvent) {
	job.events <- event
	pPostMessageW.Call(job.dialog, WM_VOLUME_EXPORT_DONE, job.id, 0)
}

func cancelVolumeRangeExport() {
	if volumeExportTask != nil {
		volumeExportTask.cancel()
	}
}

func volumeExportSummary(plan volumeRangeExportPlan) string {
	s := fmt.Sprintf("实际 %.9g–%.9g ms：%d 道 × %d 样点", float64(plan.t0)/1000, float64(plan.t1)/1000, len(plan.rows), plan.samples)
	if plan.skippedGeometry != 0 || plan.skippedTime != 0 {
		s += fmt.Sprintf("；缺配对 %d 道，无共同时间 %d 道", plan.skippedGeometry, plan.skippedTime)
	}
	return s
}

func finishVolumeExportJob(job *volumeExportJob, note string) {
	if volumeExportTask != job {
		return
	}
	volumeExportTask = nil
	job.cancel()
	volumeExportSetWorking(false, note)
}

func handleVolumeExportEvent(h, id uintptr) {
	job := volumeExportTask
	if job == nil || job.id != id || job.dialog != h || job.owner != volumeHwnd {
		return
	}
	var r volumeExportEvent
	select {
	case r = <-job.events:
	default:
		return
	}
	if (r.path == "" && job.ctx.Err() != nil) || errors.Is(r.err, context.Canceled) {
		finishVolumeExportJob(job, "已取消导出；未发布新文件。")
		return
	}
	if r.err != nil {
		finishVolumeExportJob(job, "导出失败： "+r.err.Error())
		message(h, "导出三维范围", r.err.Error(), MB_OK|MB_ICONERROR)
		return
	}
	summary := volumeExportSummary(r.plan)
	if r.path != "" {
		finishVolumeExportJob(job, "导出完成 · "+summary)
		updateVolumeStatusLine("导出完成 · " + summary)
		message(h, "导出三维范围", "导出完成：\n"+summary+"\n\n"+r.path, MB_OK|MB_ICONINFORMATION)
		return
	}
	setText(vex.note, summary)
	kind := [...]string{"A", "B", "A-B"}[r.plan.request.kind]
	source := r.plan.request.sources[r.plan.headerSide]
	name := defaultVolumeExportName(source.path, kind, r.plan.il0, r.plan.il1, r.plan.xl0, r.plan.xl1, float64(r.plan.t0)/1000, float64(r.plan.t1)/1000)
	path := saveSegyDialogWithOverwrite(h, name, false)
	if volumeExportTask != job {
		return
	}
	if job.ctx.Err() != nil || path == "" {
		finishVolumeExportJob(job, "未写出文件 · "+summary)
		return
	}
	replace, err := os.Lstat(path)
	if err == nil {
		for _, input := range r.plan.request.sources {
			if input.identity != nil && os.SameFile(replace, input.identity) {
				finishVolumeExportJob(job, "输出文件不能覆盖输入 A 或 B。")
				message(h, "导出三维范围", "输出文件不能覆盖输入 A 或 B。", MB_OK|MB_ICONERROR)
				return
			}
		}
		if !replace.Mode().IsRegular() || askYesNoCancel(h, "替换已有文件", "替换此输出文件？\n\n"+path) != 6 {
			finishVolumeExportJob(job, "未替换现有文件。")
			return
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		finishVolumeExportJob(job, err.Error())
		message(h, "导出三维范围", err.Error(), MB_OK|MB_ICONERROR)
		return
	}
	if volumeExportTask != job || job.ctx.Err() != nil {
		finishVolumeExportJob(job, "未写出文件。")
		return
	}
	go func() {
		last := -1
		err := executeVolumeRangeExport(job.ctx, path, r.plan, replace, func(done, total int) {
			if total <= 0 {
				return
			}
			pct := done * 100 / total
			if pct != last {
				last = pct
				pPostMessageW.Call(job.dialog, WM_VOLUME_EXPORT_PROGRESS, job.id, uintptr(pct))
			}
		})
		job.post(volumeExportEvent{plan: r.plan, path: path, err: err})
	}()
}

func volumeExportWndProc(h uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case WM_COMMAND:
		switch int(wParam & 0xffff) {
		case IDVX_A:
			setVolumeExportDefaults(0)
		case IDVX_B:
			setVolumeExportDefaults(1)
		case IDVX_D:
			setVolumeExportDefaults(2)
		case IDVX_OK:
			startVolumeRangeExport()
		case IDVX_CANCEL:
			if volumeExportTask != nil {
				cancelVolumeRangeExport()
				setText(vex.note, "正在取消，等待清理临时文件…")
			} else {
				pDestroyWindow.Call(h)
			}
		}
		return 0
	case WM_VOLUME_EXPORT_DONE:
		handleVolumeExportEvent(h, wParam)
		return 0
	case WM_VOLUME_EXPORT_PROGRESS:
		if task := volumeExportTask; task != nil && task.id == wParam && task.dialog == h && task.ctx.Err() == nil {
			setText(vex.note, fmt.Sprintf("正在写出三维子体… %d%%；完成后回读校验。", int(lParam)))
		}
		return 0
	case WM_CLOSE:
		pDestroyWindow.Call(h)
		return 0
	case WM_DESTROY:
		cancelVolumeRangeExport()
		volumeExportTask = nil
		volumeExportHwnd = 0
		vex = volumeExportControls{}
		return 0
	}
	r, _, _ := pDefWindowProcW.Call(h, uintptr(msg), wParam, lParam)
	return r
}
