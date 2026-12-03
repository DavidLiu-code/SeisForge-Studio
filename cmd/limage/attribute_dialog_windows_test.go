//go:build windows

package main

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/attribute"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
)

func TestAttributeLayerProjectCSVAndLegacyTSV(t *testing.T) {
	ctx := context.Background()
	const dataset = "fixture-dataset"
	const csv = "\ufeffhorizon,domain,unit,inline,crossline,physical_trace,value,missing,unmatched\r\n" +
		"煤顶,time,s,1870,451,,0.8175,false,false\r\n" +
		"煤底,time,ms,1870,449,,828,false,false\r\n" +
		"煤顶,time,ms,1870,443,,812,false,false\r\n" +
		"煤顶,time,ms,1870,451,,817.5,false,false\r\n" + // identical position in different units
		"煤顶,time,ms,1870,449,,null,false,false\r\n" +
		"煤顶,time,ms,1870,452,,816,yes,false\r\n" +
		"煤顶,time,ms,1870,453,,816,false,1\r\n"
	path := filepath.Join(t.TempDir(), "frozen-layers.csv")
	if err := os.WriteFile(path, []byte(csv), 0o600); err != nil {
		t.Fatal(err)
	}
	layers, err := attributeImportLayers(ctx, path, dataset)
	if err != nil {
		t.Fatal(err)
	}
	if len(layers) != 2 || layers[0].Name != "煤顶" || layers[1].Name != "煤底" || layers[0].Dataset != dataset || layers[1].Dataset != dataset {
		t.Fatalf("loss of names, order or dataset identity: %+v", layers)
	}
	top, bottom := layers[0], layers[1]
	if len(top.TimesUS) != 2 || top.TimesUS[attributeLocation{1870, 443}] != 812000 || top.TimesUS[attributeLocation{1870, 451}] != 817500 ||
		len(bottom.TimesUS) != 1 || bottom.TimesUS[attributeLocation{1870, 449}] != 828000 {
		t.Fatalf("wrong units, guessed gaps, or row-order dependence: top=%v bottom=%v", top.TimesUS, bottom.TimesUS)
	}
	if !strings.HasSuffix(top.Version, ":煤顶") || len(strings.SplitN(top.Version, ":", 2)[0]) != 64 || top.Version == bottom.Version {
		t.Fatalf("source fingerprint/layer identity missing: %q %q", top.Version, bottom.Version)
	}
	again, err := attributeReadLayers(ctx, strings.NewReader(csv), "other-fallback", dataset)
	if err != nil || again[0].Version != top.Version {
		t.Fatalf("the same byte snapshot must have a stable layer version: %+v %v", again, err)
	}
	newer, err := attributeReadLayers(ctx, strings.NewReader(strings.Replace(csv, ",812,false", ",813,false", 1)), "fallback", dataset)
	if err != nil || newer[0].Version == top.Version || top.TimesUS[attributeLocation{1870, 443}] != 812000 {
		t.Fatalf("a layer edit did not get a distinct snapshot version or changed a previous import: %v", err)
	}

	const legacy = "Layer\tIL\tXLINE\tTrace\tTime_S\tMissing\n" +
		"Reference\t-12\t901\t\t0.822\tfalse\n" +
		"\t\t\t71\t0.808\tfalse\n" +
		"\t\t\t17\t0.806\tfalse\n" +
		"\t\t\t70\t0.818\ttrue\n"
	legacyRows, err := attributeReadLayers(ctx, strings.NewReader(legacy), "Old-2D-Reference", dataset)
	if err != nil {
		t.Fatal(err)
	}
	if len(legacyRows) != 2 || legacyRows[0].TimesUS[attributeLocation{-12, 901}] != 822000 || legacyRows[1].Name != "Old-2D-Reference" ||
		len(legacyRows[1].TraceTimesUS) != 2 || legacyRows[1].TraceTimesUS[70] != 808000 || legacyRows[1].TraceTimesUS[16] != 806000 {
		t.Fatalf("legacy TSV aliases, fallback name, or 1-based physical IDs changed: %+v", legacyRows)
	}
}

func TestAttributeLayerParserRejectsConflictsAndNeverReturnsPartialLayers(t *testing.T) {
	for _, tc := range []struct{ name, text, reason string }{
		{"conflicting absolute-time coordinate", "il,xl,time_ms\n1870,443,804\n1870,443,806\n", "有冲突值"},
		{"conflicting physical trace", "physical_trace,time_s\n5,0.804\n5,0.806\n", "有冲突值"},
		{"unit contradicts column", "il,xl,time_ms,unit\n1870,443,0.8,s\n", "不一致"},
		{"unlabelled units", "il,xl,value\n1870,443,812\n", "value,unit"},
		{"incomplete line identity", "il,xl,time_ms\n1870,,804\n", "均为有效整数"},
		{"trace numbers are one based", "trace,time_ms\n0,804\n", "从 1 起算"},
		{"invalid nonfinite value", "trace,time_ms\n1,804\n2,Inf\n", "时间无效"},
		{"uncalibrated depth domain", "trace,value,unit,domain\n1,804,ms,time\n2,806,ms,depth\n", "时深转换"},
		{"no valid points", "trace,time_ms,missing\n1,,false\n2,822,1\n3,NaN,false\n", "没有有效层位点"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := attributeReadLayers(context.Background(), strings.NewReader(tc.text), "fixture", "fixture-dataset")
			if len(got) != 0 || err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("wanted precise rejection %q without partial layer publication, got %+v %v", tc.reason, got, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := attributeReadLayers(ctx, strings.NewReader("trace,time_ms\n1,804\n"), "fixture", "fixture-dataset"); len(got) != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel published %+v or lost context error: %v", got, err)
	}
}

func TestAttributeDialogNativeLayerGateUsesSelectedDataset(t *testing.T) {
	w, _ := displayNativeEditorFixture(t, true)
	dir := t.TempDir()
	aPath := filepath.Join(dir, "Attribute_A.sgy")
	bPath := filepath.Join(dir, "Attribute_B.sgy")
	open := func(path string, gain float64) (*segy.File, *segy.GeometryIndex) {
		writeNumericalRegressionFixture(t, path, 3, 41, 800, func(i int) (int, int) { return []int{443, 449, 451}[i], i + 1 }, func(i, j int) float64 {
			return gain * (float64(i+1) * math.Sin(2*math.Pi*25*0.002*float64(j)))
		})
		f, err := segy.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		g, _, err := f.BuildPoststackSectionGeometryIndexContextProgress(context.Background(), 189, 193, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		return f, g
	}
	a, ga := open(aPath, 1)
	b, gb := open(bPath, .5)
	oldH, oldTD, oldA, oldB, oldMode := compareHwnd, compareTD, compareAPath, compareBPath, compareMode
	oldWorkspace, oldFocused := attributeWorkspace, numericalExportActivePanel
	oldPrepare, oldGeoPending := comparePrepareCancel, compareAlgorithmGeometryPending
	oldCompare, oldBVisible := compareWorkspaceActive, compareBVisible
	compareHwnd, compareTD, compareAPath, compareBPath, compareMode = w.owner, &compareTimeData{fa: a, fb: b, ga: ga, gb: gb}, aPath, bPath, 0
	attributeWorkspace = attributeWorkspaceState{owner: w.owner, index: -1}
	comparePrepareCancel, compareAlgorithmGeometryPending, numericalExportActivePanel = nil, 0, 0
	compareWorkspaceActive, compareBVisible = true, true
	t.Cleanup(func() {
		attributeWorkspace, numericalExportActivePanel = oldWorkspace, oldFocused
		compareHwnd, compareTD, compareAPath, compareBPath, compareMode = oldH, oldTD, oldA, oldB, oldMode
		comparePrepareCancel, compareAlgorithmGeometryPending = oldPrepare, oldGeoPending
		compareWorkspaceActive, compareBVisible = oldCompare, oldBVisible
	})

	// Native Win32 children under the hidden test-owned HWND: no interactive
	// desktop, launch, file-dialog automation, or synthetic POSIX widget mock.
	d := &attributeDialog{h: w.handle, owner: w.owner, fields: make(map[int]uintptr), labels: make(map[int]uintptr), initializing: true}
	newChild := func(class, caption string, style uint32, id int) uintptr {
		h := createCtrl(d.h, class, caption, WS_CHILD|style, 0, 0, 1, 1, id)
		if h == 0 {
			t.Fatalf("could not create native attribute %s %d", class, id)
		}
		return h
	}
	d.hints, d.summary, d.status = newChild("STATIC", "", 0, 0), newChild("STATIC", "", 0, 0), newChild("STATIC", "", 0, 0)
	for _, id := range []int{attributeSourceID, attributeKindID, attributeModeID, attributeScopeID, attributeTopID, attributeBottomID, attributeResultsID} {
		d.labels[id] = newChild("STATIC", "Field", 0, 0)
		d.fields[id] = newChild("COMBOBOX", "", CBS_DROPDOWNLIST|CBS_HASSTRINGS|WS_TABSTOP, id)
	}
	for id, value := range map[int]string{attributeFirstID: "20", attributeLastID: "12", attributeMinValidID: "2", attributeThresholdID: "1"} {
		d.labels[id] = newChild("STATIC", "Parameter", 0, 0)
		d.fields[id] = newChild("EDIT", value, WS_TABSTOP|ES_AUTOHSCROLL, id)
	}
	d.fields[attributePairID] = newChild("BUTTON", "Pair", BS_AUTOCHECKBOX|WS_TABSTOP, attributePairID)
	for _, id := range []int{attributeImportID, attributeForgetLayerID, attributePreviewID, attributeRunID, attributeExportID, attributeCancelID, attributeLeaveID} {
		d.fields[id] = newChild("BUTTON", "Command", BS_PUSHBUTTON|WS_TABSTOP, id)
	}
	displayEditorCombo(d.fields[attributeKindID], attributeKindLabels, 0)
	d.refreshSources(true)
	d.setModes()
	d.refreshLayers(false)
	d.refreshResults()
	d.initializing = false
	d.update()
	enabled := func(id int) bool {
		ok, _, _ := settingsWindowEnabled.Call(d.fields[id])
		return ok != 0
	}
	shown := func(id int) bool { return profileSizeControlStyle(d.fields[id])&WS_VISIBLE != 0 }
	assertRun := func(want bool) {
		t.Helper()
		if enabled(attributePreviewID) != want || enabled(attributeRunID) != want {
			t.Fatalf("preview/run enabled mismatch want %v, hint %q", want, getText(d.hints))
		}
	}
	selectAt := func(id, i int) { pSendMessageW.Call(d.fields[id], CB_SETCURSEL, uintptr(i), 0) }
	assertRun(true)
	if shown(attributeFirstID) || shown(attributeTopID) || shown(attributeThresholdID) || shown(attributeImportID) || !strings.Contains(getText(d.summary), "Attribute_A.sgy") {
		t.Fatal("an instant envelope should use real A and hide unrelated layer, window, and threshold controls")
	}
	selectAt(attributeKindID, 3) // RMS
	d.setModes()
	d.update()
	assertRun(true)
	if d.mode() != attribute.Sliding || !shown(attributeFirstID) || shown(attributeLastID) || !strings.Contains(getText(d.hints), "10 个样点") {
		t.Fatalf("20 ms / 2 ms must show 10 nominal window samples: %q", getText(d.hints))
	}
	selectAt(attributeModeID, 1) // single-horizon offsets
	setText(d.fields[attributeFirstID], "-4")
	d.update()
	assertRun(false)
	if !shown(attributeImportID) || !shown(attributeTopID) || shown(attributeBottomID) || !strings.Contains(getText(d.hints), "参考层位") {
		t.Fatalf("single-horizon parameter gating is unclear: %q", getText(d.hints))
	}
	add := func(dataset, name, contents string) {
		t.Helper()
		layers, err := attributeReadLayers(context.Background(), strings.NewReader(contents), name, dataset)
		if err != nil {
			t.Fatal(err)
		}
		attributeWorkspace.layers = append(attributeWorkspace.layers, layers...)
	}
	add(attributeDatasetPath(aPath), "A-top", "il,xl,time_ms\n1870,443,810\n1870,451,822\n")
	add(attributeDatasetPath(aPath), "A-bottom", "il,xl,time_s\n1870,443,0.828\n1870,451,0.84\n")
	add(attributeDatasetPath(bPath), "B-top", "il,xl,time_ms\n1870,449,812\n")
	d.refreshLayers(true)
	selectAt(attributeTopID, 1)
	d.update()
	assertRun(true)
	if len(d.layers) != 2 || len(d.layer(attributeTopID).TimesUS) != 2 || d.boundDataset() != attributeDatasetPath(aPath) {
		t.Fatal("layer combo did not bind only the selected source, or reported missing XL as a match")
	}
	selectAt(attributeModeID, 2) // top/bottom distinct
	d.update()
	assertRun(false)
	selectAt(attributeBottomID, 1)
	d.update()
	assertRun(false)
	selectAt(attributeBottomID, 2)
	d.update()
	assertRun(true)
	if !shown(attributeBottomID) || shown(attributeFirstID) || shown(attributeLastID) {
		t.Fatal("between picks require the bottom field but not offsets")
	}
	selectAt(attributeSourceID, 1)
	d.refreshLayers(true)
	d.update()
	assertRun(false)
	if len(d.layers) != 1 || d.layers[0].Name != "B-top" || d.layer(attributeTopID) != nil || !strings.Contains(getText(d.summary), "Attribute_B.sgy") {
		t.Fatal("changing to B reused the previously bound A gate")
	}
	pSendMessageW.Call(d.fields[attributePairID], BM_SETCHECK, BST_CHECKED, 0)
	d.refreshLayers(true)
	d.update()
	if enabled(attributeSourceID) || d.boundDataset() != attributeDatasetPath(aPath) || !strings.Contains(getText(d.summary), "原始 A 与当前 B") {
		t.Fatal("paired mode did not take ownership of the common A reference layer selection")
	}
	selectAt(attributeTopID, 1)
	selectAt(attributeBottomID, 2)
	d.update()
	assertRun(true)
	if compareAPath != aPath || compareBPath != bPath || compareTD.fa != a || compareTD.fb != b || len(attributeWorkspace.items) != 0 {
		t.Fatal("editing attributes changed A/B or started computation")
	}

	pSendMessageW.Call(d.fields[attributePairID], BM_SETCHECK, 0, 0)
	selectAt(attributeSourceID, 1)
	compareTD.fb, compareTD.gb, compareBPath = nil, nil, ""
	d.refreshSources(false)
	if _, selected := d.currentSource(); selected || d.sourceRef.path != bPath {
		t.Fatal("losing B must not silently switch the pending request to A")
	}
	assertRun(false)
	compareTD.fb, compareTD.gb, compareBPath = b, gb, bPath
	d.refreshSources(false)
	if src, selected := d.currentSource(); !selected || src.Path != bPath {
		t.Fatal("same explicit source was not restored when it became available")
	}
}

func TestAttributeDialogNativeCompletionKeepsWindowAndNextDraft(t *testing.T) {
	w, _ := displayNativeEditorFixture(t, true)
	path := filepath.Join(t.TempDir(), "Attribute_Draft.sgy")
	writeNumericalRegressionFixture(t, path, 3, 41, 800,
		func(i int) (int, int) { return 400 + i*2, i + 1 },
		func(i, k int) float64 { return float64(i+1) * math.Sin(.1*float64(k)) })
	f, err := segy.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	g, _, err := f.BuildPoststackSectionGeometryIndexContextProgress(context.Background(), 189, 193, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	oldH, oldTD, oldA, oldB, oldMode, oldLine := compareHwnd, compareTD, compareAPath, compareBPath, compareMode, compareLineCoord
	oldWorkspace, oldDialog, oldFrame := attributeWorkspace, activeAttributeDialog, attributeDialogPlacement
	oldView := attributeView
	oldPrepare, oldPending := comparePrepareCancel, compareAlgorithmGeometryPending
	compareHwnd, compareTD, compareAPath, compareBPath, compareMode, compareLineCoord = w.owner, &compareTimeData{fa: f, ga: g}, path, "", 0, 1870
	attributeWorkspace, activeAttributeDialog, attributeDialogPlacement = attributeWorkspaceState{owner: w.owner, index: -1}, nil, RECT{}
	comparePrepareCancel, compareAlgorithmGeometryPending = nil, 0
	t.Cleanup(func() {
		if d := activeAttributeDialog; d != nil {
			closeOwnedSettingsWindow(d.h, d.nativeHost())
		}
		attributeWorkspace, activeAttributeDialog, attributeDialogPlacement = oldWorkspace, oldDialog, oldFrame
		attributeView = oldView
		compareHwnd, compareTD, compareAPath, compareBPath, compareMode, compareLineCoord = oldH, oldTD, oldA, oldB, oldMode, oldLine
		comparePrepareCancel, compareAlgorithmGeometryPending = oldPrepare, oldPending
	})

	openAttributeDialog(w.owner, w.owner, "", false)
	d := activeAttributeDialog
	if d == nil || d.owner != w.owner {
		t.Fatal("could not create native modeless attribute tool")
	}
	frameAt := func(h uintptr) RECT {
		var r RECT
		algorithmGetWindowRect.Call(h, uintptr(unsafe.Pointer(&r)))
		return r
	}
	initial := frameAt(d.h)
	fg, _, _ := pGetForegroundWindow.Call()
	pSendMessageW.Call(d.fields[attributeGroupID], CB_SETCURSEL, 0, 0)
	d.setKinds(attribute.RMS)
	d.setModes()
	d.update()
	snapshot, err := d.params()
	if err != nil || snapshot.WindowMS != 20 {
		t.Fatalf("initial draft %+v: %v", snapshot, err)
	}
	source, ok := d.currentSource()
	if !ok {
		t.Fatal("source missing")
	}
	run := func(name string, detached bool, work func(context.Context) attributeDialogCompletion) chan struct{} {
		t.Helper()
		rel := make(chan struct{})
		d.begin(name, detached, func(ctx context.Context) attributeDialogCompletion {
			select {
			case <-rel:
				return work(ctx)
			case <-ctx.Done():
				return attributeDialogCompletion{err: ctx.Err()}
			}
		})
		if d.done == nil {
			t.Fatal("job did not start")
		}
		return rel
	}
	wait := func() {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for len(d.done) == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if len(d.done) == 0 {
			t.Fatal("scheduled job did not finish")
		}
	}
	finish := func() {
		t.Helper()
		d.finish()
		if activeAttributeDialog != d || frameAt(d.h) != initial || d.done != nil {
			t.Fatalf("completion closed/moved the HWND or did not settle: %p %+v", activeAttributeDialog, frameAt(d.h))
		}
		fgAfter, _, _ := pGetForegroundWindow.Call()
		if fgAfter != fg {
			t.Fatal("completion stole the foreground")
		}
	}
	build := func(id string, p attribute.Params) func(context.Context) attributeDialogCompletion {
		return func(ctx context.Context) attributeDialogCompletion {
			r, e := computeAttributeResult(ctx, attributeRequest{Spec: p, Scope: attributeCurrentLine, Mode: 0, Line: 1870,
				Sources: [2]attributeSourceChoice{source}})
			if r != nil {
				r.ID = id
			}
			return attributeDialogCompletion{result: r, err: e}
		}
	}
	release := run("计算当前剖面属性", false, build("draft-old", snapshot))
	if en, _, _ := settingsWindowEnabled.Call(d.fields[attributeFirstID]); en == 0 {
		t.Fatal("parameters must remain editable for the next request")
	}
	setText(d.fields[attributeFirstID], "38")
	close(release)
	wait()
	finish()
	if r := attributeCurrentResult(); r == nil || r.ID != "draft-old" || r.Spec.WindowMS != 20 || getText(d.fields[attributeFirstID]) != "38" ||
		!strings.Contains(getText(d.status), "完成") {
		t.Fatalf("completion lost old immutable result or new draft: %+v, text %q, status %q", r, getText(d.fields[attributeFirstID]), getText(d.status))
	}

	release = run("失败", false, func(context.Context) attributeDialogCompletion {
		return attributeDialogCompletion{err: errors.New("确定的测试失败")}
	})
	close(release)
	wait()
	finish()
	if !strings.Contains(getText(d.status), "确定的测试失败") || getText(d.fields[attributeFirstID]) != "38" {
		t.Fatal("failure did not retain the draft/status")
	}

	release = run("取消", false, build("do-not-publish", snapshot))
	close(release)
	wait()
	attributeDialogProc(d.h, WM_COMMAND, attributeCancelID, 0)
	finish()
	if len(attributeWorkspace.items) != 1 || getText(d.fields[attributeFirstID]) != "38" || !strings.Contains(getText(d.status), "任务已取消") {
		t.Fatal("canceled buffered completion was committed or discarded user edits")
	}

	release = run("运行时另选已存在结果", false, build("draft-next", snapshot))
	attributeSelectResult(0)
	close(release)
	wait()
	finish()
	if len(attributeWorkspace.items) != 2 || attributeCurrentResult().ID != "draft-old" {
		t.Fatal("late completion replaced the result explicitly picked during calculation")
	}

	release = run("已回到普通对比", false, build("retained-not-shown", snapshot))
	attributeSetViewOpen(false)
	close(release)
	wait()
	finish()
	if len(attributeWorkspace.items) != 3 || attributeCurrentResult().ID != "draft-old" || attributeViewIsOpen() {
		t.Fatal("late completion unexpectedly reopened the view that the user left")
	}

	pSendMessageW.Call(d.fields[attributeModeID], CB_SETCURSEL, 1, 0)
	attributeDialogProc(d.h, WM_COMMAND, uintptr(attributeModeID|1<<16), 0)
	setText(d.fields[attributeFirstID], "-12")
	for i, id := range attributeVolumeInputs {
		setText(d.fields[id], []string{"1870", "1904", "440", "500", "800.5", "840"}[i])
	}
	volume, err := d.volumeBounds()
	if err != nil || volume != [6]float64{1870, 1904, 440, 500, 800500, 840000} {
		t.Fatalf("volume edit is not true IL/XL and absolute microsecond time: %v %v", volume, err)
	}
	area := algorithmMonitorArea(d.h)
	moved := initial
	moved.Left, moved.Right = moved.Left-53, moved.Right-53
	moved.Top, moved.Bottom = moved.Top+20, moved.Bottom+36
	moved = attributeClampFrame(area, moved, int(moved.Right-moved.Left), int(moved.Bottom-moved.Top), POINT{})
	pSetWindowPos.Call(d.h, 0, uintptr(moved.Left), uintptr(moved.Top), uintptr(moved.Right-moved.Left), uintptr(moved.Bottom-moved.Top), SWP_NOZORDER|SWP_NOACTIVATE)
	moved = frameAt(d.h)
	if moved == initial {
		t.Fatal("moving/resizing the modeless tool did not change its position")
	}
	run("关闭时待完成", false, build("do-not-publish-on-close", snapshot))
	abandoned := d.done
	attributeDialogProc(d.h, WM_CLOSE, 0, 0)
	if activeAttributeDialog != nil || attributeWorkspace.draft == nil || attributeDialogPlacement != moved {
		t.Fatal("explicit close lost draft or position")
	}
	select {
	case got := <-abandoned:
		if !errors.Is(got.err, context.Canceled) || len(attributeWorkspace.items) != 3 {
			t.Fatalf("closing window failed to abandon only its own work: %v", got.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("closed HWND retained running task")
	}
	openAttributeDialog(w.owner, w.owner, "", false)
	d = activeAttributeDialog
	if d == nil || frameAt(d.h) != moved || d.kind() != attribute.RMS || d.mode() != attribute.Along ||
		getText(d.fields[attributeFirstID]) != "-12" || getText(d.fields[attributeVolumeTMinID]) != "800.5" {
		t.Fatal("reopen did not restore native placement/mode/range")
	}
	pSendMessageW.Call(d.fields[attributeModeID], CB_SETCURSEL, 0, 0)
	attributeDialogProc(d.h, WM_COMMAND, uintptr(attributeModeID|1<<16), 0)
	if getText(d.fields[attributeFirstID]) != "38" || displaySelection(d.fields[attributeResultsID]) != 0 {
		t.Fatal("switching modes overwrote an independently edited window or selected result")
	}
}

func TestAttributeDialogTaskOwnershipAndClampedPlacement(t *testing.T) {
	a := attributeTaskKey{view: viewFilterKey{owner: 8, epoch: 1, dataset: 2, geometry: 3, render: 4, line: 5, aVersion: 6, bVersion: 7, a: "a", b: "b"},
		pathB: "b", width: 1600, ht: 800, workspace: true, position: [4]float64{10, 20, 300, 400}}
	b := a
	b.view.line++
	b.view.render++
	b.width -= 200
	if a.stillMatches(b, false) || !a.stillMatches(b, true) {
		t.Fatal("current-line previews must reject stale navigation; bounded-volume requests remain valid")
	}
	b.view.geometry++
	if a.stillMatches(b, true) {
		t.Fatal("detached results still require unchanged data/geometry")
	}
	work := RECT{Left: 300, Top: 40, Right: 1440, Bottom: 850}
	if r := attributeClampFrame(work, RECT{}, 600, 500, POINT{X: 1200, Y: 400}); r.Left >= 750 {
		t.Fatalf("initial tool should avoid the known right side point: %+v", r)
	}
	if r := attributeClampFrame(work, RECT{Left: -300, Top: -120, Right: 400, Bottom: 470}, 700, 590, POINT{}); r != (RECT{Left: 300, Top: 40, Right: 1000, Bottom: 630}) {
		t.Fatalf("obsolete monitor placement must clamp without losing size: %+v", r)
	}
}
