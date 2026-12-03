//go:build windows

package main

import (
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestTraceGraphNativeCaptureAndIdlePaint(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const class = "SeisForgeTraceGraphNativeRegression"
	var observed []uint32
	inst, _, _ := pGetModuleHandleW.Call(0)
	registerClass(class, syscall.NewCallback(func(h uintptr, msg uint32, wp, lp uintptr) uintptr {
		// Use the production handler for paint and every tested gesture, while
		// not showing a desktop window or populating unrelated toolbar controls.
		if msg == WM_CREATE || msg == WM_DESTROY {
			return 0
		}
		if msg == WM_RBUTTONDOWN || msg == WM_CAPTURECHANGED || msg == WM_KILLFOCUS || msg == 0x0006 || msg == WM_CANCELMODE {
			observed = append(observed, msg)
		}
		return traceAnalysisWndProc(h, msg, wp, lp)
	}), COLOR_WINDOW+1, inst, 0)
	defer user32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(u16(class))), inst)
	owner, _, _ := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16(class))), 0, WS_OVERLAPPEDWINDOW, 0, 0, 1040, 690, 0, 0, inst, 0)
	if owner == 0 {
		t.Fatal("could not create native hidden graph owner")
	}
	defer pDestroyWindow.Call(owner)
	oldHwnd, oldPage, oldResult, oldTop := traceAnalysisHwnd, traceAnalysisPage, traceAnalysisCurrent, traceScientificContentTop
	oldStyle, oldScene, oldCache, oldCounters := traceScientificStyle, traceScientificActiveScene, traceGraphCache, traceGraphCounters
	oldBox, oldPan := traceScientificBox, traceScientificPan
	traceGraphCache.stable, traceGraphCache.draft, traceGraphCache.key = traceGraphBitmap{}, traceGraphBitmap{}, traceGraphKey{}
	traceGraphCounters = struct{ paint, builds, viewChanges uint64 }{}
	t.Cleanup(func() {
		traceScientificDropGraph()
		displayCloseOwner(owner)
		traceAnalysisHwnd, traceAnalysisPage, traceAnalysisCurrent, traceScientificContentTop = oldHwnd, oldPage, oldResult, oldTop
		traceScientificStyle, traceScientificActiveScene, traceGraphCache, traceGraphCounters = oldStyle, oldScene, oldCache, oldCounters
		traceScientificBox, traceScientificPan = oldBox, oldPan
	})
	path := filepath.Join(t.TempDir(), "gesture.sgy")
	writeTraceScientificFixture(t, path, 1)
	beforeReads := traceGraphFileReads.Load()
	r := buildTraceAnalysisResult(1, traceAnalysisSelection{Context: "native gesture fixture",
		Targets: []traceAnalysisTarget{{Role: "A", Path: path, Trace: 0, SampleEnd: 350}}}, false)
	if r.snapshot == nil || len(r.snapshot.Series) != 1 || traceGraphFileReads.Load() != beforeReads+1 {
		t.Fatal("failed to initialize one committed SEG-Y analysis")
	}
	traceAnalysisHwnd, traceAnalysisPage, traceAnalysisCurrent, traceScientificContentTop = owner, 2, r, 74
	traceScientificStyle = traceScientificDisplay{visible: [3]bool{true}, options: traceScientificPlotOptions{TimeInMS: true}}
	traceScientificBox, traceScientificPan = traceScientificBoxDrag{}, traceScientificPanDrag{}

	send := func(msg uint32, wp, lp uintptr) { pSendMessageW.Call(owner, uintptr(msg), wp, lp) }
	// A hidden HWND has no native update region. Dispatch real input messages
	// but present the exact requested damage through the production GDI path
	// to a bitmap. This gives a raster and event-count check, not a desktop claim.
	graph := clientRect(owner)
	graph.Top = int32(traceScientificContentTop)
	dc, _, _ := displayGetDC.Call(owner)
	defer displayReleaseDC.Call(owner, dc)
	var target traceGraphBitmap
	if !target.resize(dc, int(graph.Right), int(graph.Bottom)) {
		t.Fatal("could not create offscreen GDI output target")
	}
	defer target.release()
	var damage RECT
	oldObserver := traceGraphDamageObserver
	traceGraphDamageObserver = func(h uintptr, r RECT) {
		if h != owner {
			return
		}
		if (damage == RECT{}) {
			damage = r
		} else {
			damage = RECT{min(damage.Left, r.Left), min(damage.Top, r.Top), max(damage.Right, r.Right), max(damage.Bottom, r.Bottom)}
		}
	}
	defer func() { traceGraphDamageObserver = oldObserver }()
	dirty := func() bool { return damage != (RECT{}) }
	drainGraph := func() {
		t.Helper()
		for i := 0; i < 5; i++ {
			if !dirty() {
				return
			}
			r := damage
			damage = RECT{}
			traceScientificPresentGraph(owner, target.dc, graph, r)
		}
		if dirty() {
			t.Fatal("native WM_PAINT did not consume the update region")
		}
	}
	mouse := func(msg uint32, keys uintptr, x, y int) {
		send(msg, keys, uintptr(uint16(x))|(uintptr(uint16(y))<<16))
	}
	traceScientificInvalidateGraph(owner)
	drainGraph()
	if traceGraphCounters.builds != 1 || traceGraphCache.stable.dc == 0 || len(traceScientificActiveScene.WaveBounds) == 0 {
		t.Fatalf("base scene/cache not built once: %+v", traceGraphCounters)
	}
	generation := atomic.LoadInt64(&traceAnalysisGeneration)
	counts := traceGraphCounters
	plot := traceScientificActiveScene.WaveBounds[0]
	x, y := int(plot.l+plot.width()*.23), int(plot.t+plot.height()*.27)+traceScientificContentTop
	endX, endY := int(plot.l+plot.width()*.67), int(plot.t+plot.height()*.63)+traceScientificContentTop
	mouse(WM_LBUTTONDOWN, 1, x, y)
	mouse(WM_MOUSEMOVE, 1, x+1, y+1)
	mouse(WM_LBUTTONUP, 0, x+1, y+1)
	drainGraph()
	if traceGraphCounters != counts || traceScientificBox.owner != 0 {
		t.Fatalf("click/below-threshold jitter repainted or retained a gesture: before %+v after %+v", counts, traceGraphCounters)
	}

	mouse(WM_LBUTTONDOWN, 1, x, y)
	mouse(WM_MOUSEMOVE, 1, endX, endY)
	if !dirty() || damage.Right-damage.Left >= graph.Right-graph.Left || damage.Bottom-damage.Top >= graph.Bottom-graph.Top {
		t.Fatalf("drawing a box invalidated more than its local rectangle: %+v", damage)
	}
	drainGraph()
	if traceGraphCounters.paint != counts.paint+1 || traceGraphCounters.builds != counts.builds || traceGraphCounters.viewChanges != counts.viewChanges || traceGraphCache.draft.dc == 0 {
		t.Fatalf("drag should compose one partial overlay without layout or zoom: %+v → %+v", counts, traceGraphCounters)
	}
	box, ok := traceScientificBoxPixels(owner)
	if !ok {
		t.Fatal("selection was not visible")
	}
	pixel := gdi32.NewProc("GetPixel")
	px, py := uintptr((box.Left+box.Right)/2), uintptr((box.Top+box.Bottom)/2-int32(traceScientificContentTop))
	a, _, _ := pixel.Call(traceGraphCache.stable.dc, px, py)
	b, _, _ := pixel.Call(traceGraphCache.draft.dc, px, py)
	if a == b || b == ^uintptr(0) {
		t.Fatal("overlay did not tint the composited pixels")
	}
	counts = traceGraphCounters
	for range 80 {
		mouse(WM_MOUSEMOVE, 1, endX, endY)
	}
	drainGraph()
	if traceGraphCounters != counts {
		t.Fatal("stationary duplicate mouse events still request painting")
	}
	// An HWND capture sends the release to the graph even when the point is
	// outside the window. Clamp to the original graph and commit exactly once.
	mouse(WM_LBUTTONUP, 0, 1200, 900)
	drainGraph()
	if traceGraphCounters.paint != counts.paint+1 || traceGraphCounters.builds != counts.builds+1 || traceGraphCounters.viewChanges != counts.viewChanges+1 ||
		traceScientificBox.owner != 0 || !traceScientificStyle.zoom.waveX.Valid() || !traceScientificStyle.zoom.waveY.Valid() {
		t.Fatalf("out-of-window release should produce one final zoom: %+v → %+v", counts, traceGraphCounters)
	}
	if capture, _, _ := displayGetCapture.Call(); capture == owner {
		t.Fatal("released zoom still has HWND capture")
	}
	applied := traceScientificStyle.zoom
	for _, stop := range []uint32{WM_KILLFOCUS, WM_CANCELMODE, WM_CAPTURECHANGED, WM_KEYDOWN, 0x0006} {
		plot = traceScientificActiveScene.WaveBounds[0]
		x, y = int(plot.l+plot.width()*.2), int(plot.t+plot.height()*.25)+traceScientificContentTop
		mouse(WM_LBUTTONDOWN, 1, x, y)
		mouse(WM_MOUSEMOVE, 1, x+30, y+30)
		if traceScientificBox.owner != owner {
			t.Fatalf("box did not arm before cancellation %#x", stop)
		}
		wp := uintptr(0)
		if stop == WM_KEYDOWN {
			wp = VK_ESCAPE
		}
		if capture, _, _ := displayGetCapture.Call(); stop == WM_CAPTURECHANGED && capture == owner {
			pReleaseCapture.Call() // synchronously sends native WM_CAPTURECHANGED
		} else {
			send(stop, wp, 0)
		}
		if live, _, _ := user32.NewProc("IsWindow").Call(owner); live == 0 {
			t.Fatalf("cancellation %#x destroyed the analysis window", stop)
		}
		mouse(WM_LBUTTONUP, 0, x+45, y+45)
		drainGraph()
		if traceScientificBox.owner != 0 || traceScientificStyle.zoom != applied {
			t.Fatalf("cancellation %#x applied the provisional box: %+v", stop, traceScientificStyle.zoom)
		}
	}
	// Right pan is continuous only after the threshold. Repeated coordinates
	// and button-up at the same coordinate must not present a second frame.
	counts = traceGraphCounters
	observed = nil
	mouse(WM_RBUTTONDOWN, 2, x, y)
	if traceScientificPan.owner != owner {
		t.Fatalf("right button did not arm pan: point %d,%d plot %+v effective %+v owner=%#x want %#x box=%#x messages=%#x", x, y, plot, traceScientificActiveScene.effectiveAxes[0].y.View, traceScientificPan.owner, owner, traceScientificBox.owner, observed)
	}
	mouse(WM_MOUSEMOVE, 2, x, y+1)
	drainGraph()
	if traceGraphCounters != counts {
		t.Fatal("sub-threshold pan performed paint work")
	}
	mouse(WM_MOUSEMOVE, 2, x, y+30)
	drainGraph()
	if traceGraphCounters.viewChanges != counts.viewChanges+1 || traceGraphCounters.builds != counts.builds+1 {
		t.Fatalf("real pan did not publish exactly one change: %+v → %+v", counts, traceGraphCounters)
	}
	counts = traceGraphCounters
	mouse(WM_MOUSEMOVE, 2, x, y+30)
	mouse(WM_RBUTTONUP, 0, x, y+30)
	drainGraph()
	if traceGraphCounters != counts || traceScientificPan.owner != 0 {
		t.Fatalf("pan release at same coordinate still requested repaint: %+v → %+v", counts, traceGraphCounters)
	}
	poll := user32.NewProc("PeekMessageW")
	idleUntil := time.Now().Add(5 * time.Second)
	for time.Now().Before(idleUntil) {
		var m MSG
		for {
			w, _, _ := poll.Call(uintptr(unsafe.Pointer(&m)), owner, 0, 0, 1)
			if w == 0 {
				break
			}
			pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		if dirty() || traceGraphCounters != counts || traceAnalysisCurrent != r ||
			generation != atomic.LoadInt64(&traceAnalysisGeneration) || traceGraphFileReads.Load() != beforeReads+1 {
			t.Fatal("idle graph repainted, requested analysis, or reread SEG-Y")
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Logf("5 seconds Win32 hidden HWND idle: 0 plot paints, 0 builds, 0 viewport commits, 0 analysis requests, 0 SEG-Y sample reads; left drag 1 cached overlay and 1 final rebuild")
}
