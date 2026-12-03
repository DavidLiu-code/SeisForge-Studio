//go:build windows

package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/testsegy"
)

func profileSizeEditorFixture(t *testing.T) *displayEditor {
	t.Helper()
	w, _ := displayNativeEditorFixture(t, true)
	path := filepath.Join(t.TempDir(), "fit-data.sgy")
	if err := testsegy.Write(path, testsegy.Options{Rows: 1, Cols: 40, Samples: 256, SampleIntervalUS: 2000}); err != nil {
		t.Fatal(err)
	}
	f, err := segy.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	oldH, oldF, oldOrigin := hwnd, sf, originValid
	hwnd, sf, originValid = w.owner, f, false
	t.Cleanup(func() {
		_ = f.Close()
		hwnd, sf, originValid = oldH, oldF, oldOrigin
		delete(profileCanvasStyles, w.owner)
	})
	return w
}

func profileSizeEditorSelect(w *displayEditor, mode int) {
	pSendMessageW.Call(w.controls[profileSizeMode], CB_SETCURSEL, uintptr(mode), 0)
	displayEditorCommand(w, profileSizeMode, 1) // CBN_SELCHANGE
}

func profileSizeControlStyle(h uintptr) uintptr {
	if h == 0 {
		return 0
	}
	s, _, _ := algorithmGetWindowStyle.Call(h, ^uintptr(15))
	return s
}

func TestProfileSizeEditorNativeLayoutAndPaintPageOwnership(t *testing.T) {
	w := profileSizeEditorFixture(t)
	for _, dpi := range []int{96, 120, 144} {
		for _, size := range [][2]int{{540, 533}, {840, 710}} {
			pSetWindowPos.Call(w.handle, 0, 0, 0, uintptr(size[0]*dpi/96), uintptr(size[1]*dpi/96), 0x16)
			for _, mode := range []int{profileSizeFitChoice, profileSizeFixedChoice, profileSizeSpanChoice, profileSizeEndpointsChoice} {
				displayEditorCommand(w, deProfileSize, 0)
				profileSizeEditorSelect(w, mode)
				displayLayoutEditorAtDPI(w, dpi)
				if !w.profileSize || w.preview != (RECT{}) || w.gradient != (RECT{}) || w.graph != (RECT{}) || w.rangeBar != (RECT{}) {
					t.Fatalf("mode %d retained another page's paint or hit state at DPI %d", mode, dpi)
				}
				for _, id := range []int{deSummary, deSummaryTitle, deRangePolicy, deMin, deMax, dePreset, deAdd, deSubTabs} {
					if profileSizeControlStyle(w.controls[id])&WS_VISIBLE != 0 {
						t.Fatalf("color control %d overlaps sizing mode %d", id, mode)
					}
				}
				bounds := displayNativeRect(w.body)
				var visible []RECT
				for _, set := range []map[int]uintptr{w.controls, w.labels} {
					for id, h := range set {
						if id < profileSizeMode || id > profileSizeAmplitudeSlider || profileSizeControlStyle(h)&WS_VISIBLE == 0 {
							continue
						}
						r := displayNativeRect(h)
						if r.Left < bounds.Left || r.Top < bounds.Top || r.Right > bounds.Right || r.Bottom > bounds.Bottom || r.Bottom <= r.Top || r.Right <= r.Left {
							t.Fatalf("DPI %d, mode %d, field %d outside body: field %+v body %+v", dpi, mode, id, r, bounds)
						}
						for _, prev := range visible {
							if max(r.Left, prev.Left) < min(r.Right, prev.Right) && max(r.Top, prev.Top) < min(r.Bottom, prev.Bottom) {
								t.Fatalf("DPI %d, mode %d, field %d overlaps: %+v and %+v", dpi, mode, id, r, prev)
							}
						}
						visible = append(visible, r)
					}
				}
				for _, id := range []int{profileSizeAmplitude, profileSizeAmplitudeSlider} {
					if profileSizeControlStyle(w.controls[id])&(WS_VISIBLE|WS_DISABLED|WS_TABSTOP) != WS_VISIBLE|WS_TABSTOP {
						t.Fatalf("amplitude control not keyboard-accessible in mode %d", mode)
					}
				}
				displayEditorCommand(w, deColor, 0)
				if w.profileSize || profileSizeControlStyle(w.controls[profileSizeAmplitudeSlider])&WS_VISIBLE != 0 || profileSizeControlStyle(w.controls[deRangePolicy])&WS_VISIBLE == 0 {
					t.Fatal("returning to color page did not exchange controls")
				}
			}
		}
	}
}

func TestProfileSizeEditorEditsSlidersAndAppliedState(t *testing.T) {
	w := profileSizeEditorFixture(t)
	displayEditorCommand(w, deProfileSize, 0)
	if got := displaySelection(w.controls[profileSizeMode]); got != profileSizeFitChoice || profileSizeControlStyle(w.controls[profileSizeDensity])&WS_DISABLED == 0 {
		t.Fatalf("fresh mode = %d; default fit must disable fixed density", got)
	}
	profileSizeEditorSelect(w, profileSizeFixedChoice)
	if profileSizeControlStyle(w.controls[profileSizeDensity])&(WS_VISIBLE|WS_DISABLED|WS_TABSTOP) != WS_VISIBLE|WS_TABSTOP {
		t.Fatal("fixed density edit cannot take keyboard input")
	}
	edit := w.controls[profileSizeDensity]
	pSendMessageW.Call(edit, 0x00b1, 0, ^uintptr(0)) // EM_SETSEL
	for _, char := range "7.125" {
		pSendMessageW.Call(edit, 0x0102, uintptr(char), 1) // WM_CHAR
	}
	if got := getText(edit); got != "7.125" {
		t.Fatalf("keyboard numeric entry was blocked or quantized: %q", got)
	}
	if pos, _, _ := pSendMessageW.Call(w.controls[profileSizeDensitySlider], WM_USER, 0, 0); int(pos) != profileSizingFields[0].position(7.125) {
		t.Fatalf("typing did not synchronize native density slider: %d", pos)
	}
	slider := w.controls[profileSizeTimeSlider]
	pSendMessageW.Call(slider, TBM_SETPOS, 1, profileSizeSliderMax)
	pSendMessageW.Call(w.body, WM_HSCROLL, 5, slider) // TB_THUMBTRACK
	if got := getText(w.controls[profileSizeTimeScale]); got != "100" || !strings.Contains(getText(w.controls[profileSizePreview]), "100 cm/s") {
		t.Fatalf("native time slider did not update its own draft or preview: %q", got)
	}
	displayEditorCommand(w, deColor, 0)
	displayEditorCommand(w, deProfileSize, 0)
	if got := getText(edit); got != "7.125" {
		t.Fatalf("cross-tab draft lost exact value: %q", got)
	}
	profileSizeEditorSelect(w, profileSizeEndpointsChoice)
	setText(w.controls[profileSizeYEnd], "174.125")
	profileSizeEditorSelect(w, profileSizeSpanChoice)
	if got := getText(w.controls[profileSizeYEnd]); got != "" {
		t.Fatalf("explicit endpoint leaked into a span: %q", got)
	}
	setText(w.controls[profileSizeYEnd], "121.25")
	profileSizeEditorSelect(w, profileSizeEndpointsChoice)
	if got := getText(w.controls[profileSizeYEnd]); got != "174.125" {
		t.Fatalf("span draft replaced explicit endpoint: %q", got)
	}
	profileSizeEditorSelect(w, profileSizeSpanChoice)
	if got := getText(w.controls[profileSizeYEnd]); got != "121.25" {
		t.Fatalf("revisited span lost its own draft: %q", got)
	}
	profileSizeEditorSelect(w, profileSizeFitChoice)
	setText(w.controls[profileSizeAmplitude], "157.25")
	if _, _, _, amp := profileGetDisplaySizing(w.owner); amp != 100 {
		t.Fatalf("a mere draft applied amplitude: %g", amp)
	}
	displayEditorCommand(w, deApply, 0)
	if fixed, _, _, amp := profileGetDisplaySizing(w.owner); fixed || amp != 157.25 {
		t.Fatalf("fit mode did not accept independent amplitude: fixed=%t amp=%g (%s)", fixed, amp, getText(w.status))
	}
	setText(w.controls[profileSizeAmplitude], "NaN")
	if profileSizeControlStyle(w.controls[deApply])&WS_DISABLED == 0 {
		t.Fatal("non-finite amplitude was allowed to apply")
	}
	if _, _, _, amp := profileGetDisplaySizing(w.owner); amp != 157.25 {
		t.Fatalf("invalid amplitude modified last applied value: %g", amp)
	}
}

func TestProfileScrollbarsRequireAppliedFixedSizingForCurrentA(t *testing.T) {
	w := profileSizeEditorFixture(t)
	savedCanvas, savedBars, savedModes := profileCanvas, profileFixedScrollbars, profileModes
	oldH, oldA, oldMode, oldTD, oldWorkspace := compareHwnd, compareAPath, compareMode, compareTD, compareWorkspaceActive
	compareHwnd, compareAPath, compareMode, compareTD, compareWorkspaceActive = w.owner, sf.Info.Path, 0, nil, false
	profileCanvas.owner = 0
	profileFixedCloseScrollbars(profileFixedScrollbars.owner)
	profileModes.mode = profileParallel
	t.Cleanup(func() {
		profileCanvas, profileFixedScrollbars, profileModes = savedCanvas, savedBars, savedModes
		compareHwnd, compareAPath, compareMode, compareTD, compareWorkspaceActive = oldH, oldA, oldMode, oldTD, oldWorkspace
	})

	// Kicking the child-control synchronization directly also checks that the
	// hidden Win32 parent doesn't have to paint for old bars to be hidden.
	assertBars := func(context string, shown bool) {
		t.Helper()
		for axis, c := range profileFixedScrollbars.controls[0] {
			visible := profileSizeControlStyle(c.handle)&WS_VISIBLE != 0
			if c.shown != shown || visible != shown {
				t.Fatalf("%s: axis %d visibility: bookkeeping=%v native=%v, want %v", context, axis, c.shown, visible, shown)
			}
		}
	}
	seedFrame := func() {
		coords := make([]int32, 101)
		for i := range coords {
			coords[i] = int32(400 + i)
		}
		frame := &viewFilterSnapshot{}
		frame.rows[0] = viewFilterRows{coords: coords, first: 0, last: 2000, dt: 2000}
		profileCanvas.owner, profileCanvas.frame, profileCanvas.source = w.owner, frame, profilePhysicalSource()
		profileCanvas.grid = profileCanvasGrid{coords: coords, step: 1, count: len(coords)}
	}
	layout := func() {
		profileCanvas.plots[0] = profileCanvasMakePlot(0, RECT{Left: 70, Top: 120, Right: 470, Bottom: 420})
		profileSyncFixedScrollbars()
	}

	displayEditorCommand(w, deProfileSize, 0)
	profileSyncFixedScrollbars()
	assertBars("open in fit", false)
	if profileFixedScrollbars.owner != 0 {
		t.Fatal("fit must not allocate scroll controls")
	}
	profileSizeEditorSelect(w, profileSizeFixedChoice)
	profileSyncFixedScrollbars()
	assertBars("unapplied draft", false)
	if profilePhysicalActive() {
		t.Fatal("selecting the fixed mode without applying activated it")
	}
	seedFrame()
	displayEditorCommand(w, deApply, 0)
	layout()
	assertBars("applied fixed with overflow", true)
	compareWorkspaceActive = true
	layout()
	assertBars("same A in Compare", true)
	profileSizeEditorSelect(w, profileSizeFitChoice)
	displayEditorCommand(w, deApply, 0)
	assertBars("applied fit without waiting for paint", false)

	profileSizeEditorSelect(w, profileSizeFixedChoice)
	seedFrame()
	displayEditorCommand(w, deApply, 0)
	layout()
	assertBars("fixed applied again", true)
	setCompareAForNewLoad(compareAPath) // even reopening the same pathname starts in fit
	assertBars("reopened A without waiting for paint", false)
	if profilePhysicalActive() || profileCanvas.frame != nil {
		t.Fatal("reopening A kept fixed sizing or its frame")
	}
	displayEditorCommand(w, deApply, 0) // old fixed draft must not re-enable scrolling
	if profilePhysicalActive() || displaySelection(w.controls[profileSizeMode]) != profileSizeFitChoice {
		t.Fatal("stale sizing draft re-enabled scrolling after A changed")
	}
}
