//go:build windows

package main

import (
	"math"
	"path/filepath"
	"strings"
	"testing"

	displaycore "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/testsegy"
)

func TestProfileAmplitudeReadoutRemainsUnclipped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "amplitudes.sgy")
	samples := [6]float32{-2000, -1000, 0, 1000, 2000, float32(math.NaN())}
	if err := testsegy.Write(path, testsegy.Options{Rows: 1, Cols: 1, Samples: len(samples),
		SampleValue: func(_, i int) float32 { return samples[i] }}); err != nil {
		t.Fatal(err)
	}
	f, err := segy.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m := displaycore.ColorMapping{Range: displaycore.Range{Min: -1000, Max: 1000}, Stops: displayPreset(0)}
	if m.ColorAt(1000) != m.ColorAt(2000) {
		t.Fatal("fixture does not exercise saturation")
	}
	for _, expect := range []struct {
		sample int
		value  string
	}{{4, " | 原样值 2000"}, {2, " | 原样值 0"}, {5, " | 原样值 缺测"}} {
		if got := profileRawSampleStatus(f, 0, expect.sample, "原样值"); got != expect.value {
			t.Fatalf("sample %d readout = %q, want %q", expect.sample, got, expect.value)
		}
	}
}

func TestProfileAmplitudeRawResidualRequiresSamePhysicalSample(t *testing.T) {
	root := t.TempDir()
	open := func(name string, delay, reflection int, amplitude float32) *segy.File {
		path := filepath.Join(root, name)
		if err := testsegy.Write(path, testsegy.Options{Rows: 1, Cols: 1, Samples: 32, SampleIntervalUS: 2000,
			TraceHeaders: []testsegy.TraceHeader{{DelayMS: delay, SampleCount: 32, SampleIntervalUS: 2000}},
			SampleValue: func(_, i int) float32 {
				if i == reflection {
					return amplitude
				}
				return 0
			}}); err != nil {
			t.Fatal(err)
		}
		f, err := segy.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	a, b := open("data-a.sgy", 800, 10, 2000), open("data-b.sgy", 804, 8, 800)
	if got := profileRawDifferenceAt(a, b, 0, 0, 10, 2); got != " | A−B 振幅 1200" {
		t.Fatalf("820 ms residual = %q, want unclipped +1200", got)
	}
	if got := profileRawDifferenceAt(a, b, 0, 0, 10, 0); got != " | A−B 无共同有效样点" {
		t.Fatalf("unaligned displayed pair produced a misleading raw value: %q", got)
	}
}

func TestProfileAmplitudeSamePlaceHoverReadsOnlyMatchedTrace(t *testing.T) {
	s := &viewFilterSnapshot{}
	s.rows[0] = viewFilterRows{coords: []int32{4, 9, 26, 57}, traces: []int64{2, 4, 6, 8}}
	s.rows[1] = viewFilterRows{coords: []int32{4, 26, 57, 57}, traces: []int64{8, 2, 5, 7}}
	for _, x := range []float64{9.25, 56.75} {
		if tr, ok := profileSnapshotHoverTrace(s, 1, x, true); ok {
			t.Fatalf("a missing or duplicate matched location at %.2f produced B trace %d", x, tr)
		}
	}
	if tr, ok := profileSnapshotHoverTrace(s, 1, 26.1, true); !ok || tr != 2 {
		t.Fatalf("valid shuffled B coordinate gave trace %d, %t", tr, ok)
	}
}

func TestProfileAmplitudeEditorSymmetricAndFreezeModes(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	prefs, prefsLoaded := displayPrefs, displayPrefsLoaded
	displayPrefsLoaded = false
	t.Cleanup(func() { displayPrefs, displayPrefsLoaded = prefs, prefsLoaded })
	w, e := displayNativeEditorFixture(t, true)
	old := hwnd
	hwnd = w.owner
	t.Cleanup(func() { hwnd = old })
	displayOwners[w.owner].surfaces[mainDisplayKey] = e
	w.key, w.identity = mainDisplayKey, e.s.Identity
	base := displaycore.Range{Min: -50.123456789, Max: 123.876543211}
	e.s.Color.Range = base
	e.s.StatsVersion, e.statsVersion, e.order = "synthetic", "synthetic", 1
	for _, v := range []float64{-2000, -1000, 0, 1000, 2000, math.NaN()} {
		e.stats.Add(v)
	}
	displayLoadDraft(w)
	pSendMessageW.Call(w.controls[deRangePolicy], CB_SETCURSEL, displayProfileSymmetricChoice, 0)
	displayEditorCommand(w, deRangePolicy, 1)
	setText(w.controls[deMax], "1000")
	displayEditorCommand(w, deMax, 0x0300)
	state := displayEditorResolveRangeState(w)
	if !state.Ready || !state.Draft.Symmetric || state.Draft.Range != (displaycore.Range{Min: -1000, Max: 1000}) {
		t.Fatalf("symmetric entry did not use M from the input: %+v (%s)", state.Draft, getText(w.status))
	}
	if got := getText(w.controls[deCoverage]); !strings.Contains(got, "低于下限 20%") || !strings.Contains(got, "高于上限 20%") {
		t.Fatalf("hidden editor did not display the expected 20%% and 20%%: %q", got)
	}
	setText(w.controls[deMax], "-1")
	if state := displayEditorResolveRangeState(w); state.Ready || state.Err == nil {
		t.Fatal("negative M was incorrectly accepted")
	}
	pSendMessageW.Call(w.controls[deRangePolicy], CB_SETCURSEL, displayProfileLockedChoice, 0)
	displayEditorCommand(w, deRangePolicy, 1)
	state = displayEditorResolveRangeState(w)
	if !state.Ready || !state.Draft.LockRange || state.Draft.Range != base || state.Applied.LockRange {
		t.Fatalf("lock must stage the exact effective bounds without immediate mutation: %+v", state)
	}
	if !strings.Contains(getText(w.controls[deCoverage]), "锁定") {
		t.Fatal("range preview does not mark the lock")
	}
	displayApplyEditor(w, false)
	// Simulate a changed display auto-range from panning; the effective
	// locked scale must keep its original exact range.
	e.s.Color.Range = displaycore.Range{Min: -1000, Max: 1000}
	applied, _ := displayCommitted(w.owner, w.key)
	if !applied.Color.LockRange || applied.Color.Range != base {
		t.Fatalf("Apply or viewport update lost locked range: %+v (%s)", applied.Color, getText(w.status))
	}
}
