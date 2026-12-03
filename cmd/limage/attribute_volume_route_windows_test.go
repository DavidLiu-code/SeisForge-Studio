//go:build windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	appcore "github.com/DavidLiu-code/SeisForge-Studio/internal/app"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/attribute"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/testsegy"
	workspacecore "github.com/DavidLiu-code/SeisForge-Studio/internal/workspace"
)

// Use the production adapter and HWND/Reader lifecycle, but do not activate a
// native desktop window while running the automated regression.
type testHiddenAttributeVolume struct{ volumeWorkspaceAdapter }

func (*testHiddenAttributeVolume) Show() error { return nil }

func TestAttributeVolumeOpenUsesWorkspaceGeneration(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if volumeHwnd != 0 || compareHwnd != 0 {
		t.Fatal("the workspace routing regression requires detached window globals")
	}
	t.Setenv("LOCALAPPDATA", t.TempDir())
	a, b := filepath.Join(t.TempDir(), "original-a.sgy"), filepath.Join(t.TempDir(), "selected-b.sgy")
	if err := testsegy.Write(a, testsegy.Options{Rows: 1, Cols: 3, Samples: 32}); err != nil {
		t.Fatal(err)
	}
	const ilByte, xlByte = 189, 21
	var headers []testsegy.TraceHeader
	for _, il := range []int32{800, 803} {
		for _, xl := range []int32{100, 105, 110} {
			// The native Crossline word is intentionally ambiguous; only the
			// already-confirmed attribute request uses CDP as Crossline.
			headers = append(headers, testsegy.TraceHeader{Inline: il, Crossline: 999, CDP: xl,
				SampleCount: 32, SampleIntervalUS: 2000, DelayMS: 800})
		}
	}
	if err := testsegy.Write(b, testsegy.Options{Rows: 1, Cols: 6, Samples: 32, TraceHeaders: headers,
		SampleValue: func(i, k int) float32 {
			if k == 10 {
				return float32(i + 1)
			}
			return 0
		}}); err != nil {
		t.Fatal(err)
	}
	f, err := segy.Open(b)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	identity, err := f.SourceFileInfo()
	if err != nil {
		t.Fatal(err)
	}
	g, _, err := f.BuildGeometryIndexCached(ilByte, xlByte, 1)
	if err != nil {
		t.Fatal(err)
	}
	s := attributeSourceChoice{Label: "B", Path: b, Dataset: attributeDatasetPath(b), mapBytes: compareHeaderMapping{ilByte, xlByte},
		source: compareExportSource{path: b, identity: identity, geometry: g, physical: [3]int64{0, 5, 1}, samples: 32, dt: 2000}}
	r, err := computeAttributeResult(context.Background(), attributeRequest{Scope: attributeWholeVolume, Line: 800,
		Sources: [2]attributeSourceChoice{s}, Spec: attribute.Params{Kind: attribute.RMS, Mode: attribute.Sliding, WindowMS: 2, MinValid: 1}})
	if err != nil {
		t.Fatal(err)
	}
	oldApp, oldWorkspace, oldPin := application, attributeWorkspace, attributeView.pin
	oldAttr, oldCoverage, oldIntent := volumeAttribute, volumeAttributeCoverage, volumeAttributeOpenIntent
	oldScene, oldScenes, oldDefaults := captureVolumeSceneState(), volumeScenes, captureVolumeViewDefaults()
	oldSide, oldCompare, oldDiff, oldFocus := volumeActiveSide, volumeCompareMode, volumeShowDiff, volumeFocusPanel
	oldMode, old3D, oldForce := activeWorkspaceMode, volume3D, volumeForce3DOnReady
	oldReady, oldDefaultView := volumeDefaultViewReady, volumeDefaultView
	oldOrigin, oldStart, oldEnd := originValid, originSampleStart, originSampleEnd
	oldDataset, oldWorkspaceGen := phase1VolumeDataset, phase1VolumeWorkspaceGeneration
	inst, _, _ := pGetModuleHandleW.Call(0)
	const class = "Limage64Volume" // createVolumeWindowShellMode's production class
	registerClass(class, syscall.NewCallback(volumeWndProc), COLOR_WINDOW+1, inst, 0)
	defer user32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(u16(class))), inst)
	defer func() {
		if volumeHwnd != 0 {
			pDestroyWindow.Call(volumeHwnd)
		}
		application, attributeWorkspace, attributeView.pin = oldApp, oldWorkspace, oldPin
		volumeAttribute, volumeAttributeCoverage, volumeAttributeOpenIntent = oldAttr, oldCoverage, oldIntent
		applyVolumeViewDefaults(oldDefaults)
		applyVolumeSceneState(oldScene)
		volumeScenes, volumeActiveSide, volumeCompareMode, volumeShowDiff, volumeFocusPanel = oldScenes, oldSide, oldCompare, oldDiff, oldFocus
		activeWorkspaceMode, volume3D, volumeForce3DOnReady = oldMode, old3D, oldForce
		volumeDefaultViewReady, volumeDefaultView = oldReady, oldDefaultView
		originValid, originSampleStart, originSampleEnd = oldOrigin, oldStart, oldEnd
		phase1VolumeDataset, phase1VolumeWorkspaceGeneration = oldDataset, oldWorkspaceGen
	}()
	application = appcore.NewDefault(nil)
	for _, adapter := range []workspacecore.Workspace{&lineWorkspaceAdapter{kind: workspacecore.Kind2D}, &testHiddenAttributeVolume{}} {
		if err := application.Workspaces.Register(adapter); err != nil {
			t.Fatal(err)
		}
	}
	data, err := application.Data.Open(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := application.AdoptDataset(workspacecore.Kind2D, data); err != nil {
		t.Fatal(err)
	}
	attributeWorkspace = attributeWorkspaceState{open: true, owner: compareHwnd, index: 0, selection: 9, items: []*attributeResult{r}}
	target := attributeLocation{803, 110}
	attributeView.pin = attributeViewPoint{location: target, us: 820000, valid: true}
	if !attributeOpenVolume() {
		t.Fatal("2-D attribute volume action was not handled")
	}
	gen := atomic.LoadInt64(&volumeGen)
	deadline := time.Now().Add(8 * time.Second)
	for {
		volumePendingMu.Lock()
		ready := volumePending != nil && volumePending.gen == gen
		volumePendingMu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("volume loader did not publish its native completion")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !phase1VolumeResultCurrent() || application.Workspaces.ActiveKind() != workspacecore.Kind3D {
		// Release the prepared Reader through the same stale-result path.
		handleVolumeReady()
		t.Fatal("volume completion would be discarded: the attribute action failed to activate the 3-D workspace generation")
	}
	if got := application.CurrentDataset(); got == nil || attributeDatasetPath(got.Path) != attributeDatasetPath(b) {
		t.Fatalf("entered the wrong dataset, want the selected physical B: %+v", got)
	}
	// Dispatch the actual Win32 completion route on the owner thread.
	volumeWndProc(volumeHwnd, WM_VOLUME_READY, 0, 0)
	if volumeF == nil || volumeG == nil || volumeG.InlineByte != ilByte || volumeG.CrosslineByte != xlByte {
		t.Fatal("volume Reader or confirmed source geometry was not installed")
	}
	if volumeIL != target.IL || volumeXL != target.XL || volumeSample != 10 || activeVolumeSampleClock().OriginUS != 800000 ||
		volumeInline.w == 0 || volumeCrossline.w == 0 || volumeTime.w == 0 {
		t.Fatalf("expected three populated slices at %v / 820 ms; got IL/XL=%v/%v, sample=%d", target, volumeIL, volumeXL, volumeSample)
	}
	if volumeAttributeOpenIntent != nil || volumeAttribute.result != r || volumeAttribute.mode != volumeAttributeSplit {
		t.Fatal("attribute comparison intent was not committed or remained pending")
	}
	pDestroyWindow.Call(volumeHwnd)
	if application.Workspaces.ActiveKind() != workspacecore.Kind2D || attributeCurrentResult() != r ||
		!attributeViewIsOpen() || attributeWorkspace.selection != 9 {
		t.Fatal("closing 3-D did not restore the existing 2-D attribute comparison")
	}
	changed := identity.ModTime().Add(-time.Hour)
	if err := os.Chtimes(b, changed, changed); err != nil {
		t.Fatal(err)
	}
	beforeReject := application.Workspaces.Generation()
	if err := openAttributeVolumeWorkspace(r); err == nil || application.Workspaces.ActiveKind() != workspacecore.Kind2D ||
		application.Workspaces.Generation() != beforeReject || volumeHwnd != 0 || attributeCurrentResult() != r {
		t.Fatalf("a changed file must be rejected before switching workspace: err=%v current=%s", err, application.Workspaces.ActiveKind())
	}
}

func TestVolumePrepareMailboxKeepsLatestAndReleasesClosedOwner(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	h, _, _ := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("STATIC"))), 0, WS_POPUP, 0, 0, 300, 200, 0, 0, 0, 0)
	if h == 0 {
		t.Fatal("hidden completion receiver")
	}
	defer pDestroyWindow.Call(h)
	if volumeHwnd != 0 {
		t.Fatal("test requires the application volume HWND to be detached")
	}
	resetVolumePrepareMailbox(h)
	defer resetVolumePrepareMailbox(0)
	volumePendingMu.Lock()
	owner := volumePendingOwner
	volumePendingMu.Unlock()
	path := filepath.Join(t.TempDir(), "prepare-mailbox.sgy")
	if err := testsegy.Write(path, testsegy.Options{Rows: 2, Cols: 3, Samples: 32, RegularGrid: true}); err != nil {
		t.Fatal(err)
	}
	reader := func() *segy.File {
		f, err := segy.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	gen := atomic.AddInt64(&volumeGen, 2)
	current := &volumePrepareResult{owner: owner, gen: gen, f: reader()}
	stale := &volumePrepareResult{owner: owner, gen: gen - 1, f: reader()}
	postVolumeReady(current)
	postVolumeReady(stale) // The older worker finishes after the newest one.
	volumePendingMu.Lock()
	got := volumePending
	volumePendingMu.Unlock()
	if got != current {
		t.Fatal("late preparation replaced the current mailbox entry")
	}
	if _, err := stale.f.SourceFileInfo(); err == nil {
		t.Fatal("late preparation retained an open Reader")
	}
	if _, err := current.f.SourceFileInfo(); err != nil {
		t.Fatal("late preparation closed the current Reader", err)
	}
	peek := user32.NewProc("PeekMessageW")
	var m MSG
	for _, want := range []uintptr{0, 1} {
		on, _, _ := peek.Call(uintptr(unsafe.Pointer(&m)), h, WM_VOLUME_READY, WM_VOLUME_READY, 1 /* PM_REMOVE */)
		if on == 0 || m.WParam != want {
			t.Fatalf("expected a normal ready message then a stale busy-count acknowledgement; got %#v", m)
		}
	}
	resetVolumePrepareMailbox(0)
	if _, err := current.f.SourceFileInfo(); err == nil {
		t.Fatal("closing the owner retained the pending Reader")
	}
	resetVolumePrepareMailbox(h) // Simulate HWND numeric reuse with a new lifetime.
	closedOwner := &volumePrepareResult{owner: owner, gen: gen, f: reader()}
	postVolumeReady(closedOwner)
	volumePendingMu.Lock()
	got = volumePending
	volumePendingMu.Unlock()
	if got != nil {
		t.Fatal("closed owner populated the new owner's mailbox")
	}
	if _, err := closedOwner.f.SourceFileInfo(); err == nil {
		t.Fatal("owner mismatch did not release the Reader")
	}
	if on, _, _ := peek.Call(uintptr(unsafe.Pointer(&m)), h, WM_VOLUME_READY, WM_VOLUME_READY, 1); on != 0 {
		t.Fatal("closed owner sent a busy-count acknowledgement to a new window")
	}
}
