//go:build windows

package main

import (
	"math"
	"path/filepath"
	"testing"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
)

func TestVolumeResidualRenderMatchesExportClockAndGeometry(t *testing.T) {
	dir := t.TempDir()
	pathA, pathB := filepath.Join(dir, "VolumeViewQA_A.sgy"), filepath.Join(dir, "VolumeViewQA_B.sgy")
	writeVolumeExportAlignmentFixture(t, pathA, 800, 2000, volumeExportFixtureTraces)
	// Leave XL 185 absent on the tested Inline and two B records at an
	// unrelated coordinate. Neither may be substituted for a sample in A.
	control := volumeAlignmentReorderedB(true)
	control[4] = control[0]
	writeVolumeExportAlignmentFixture(t, pathB, 804, 2000, control)
	open := func(path string) volumeSceneState {
		t.Helper()
		f, err := segy.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		g, _, err := f.BuildGeometryIndexCached(189, 193, 0)
		if err != nil {
			t.Fatal(err)
		}
		return volumeSceneState{valid: true, f: f, g: g, sample: 10}
	}
	a, b := open(pathA), open(pathB)
	if x, y := volumeSceneTimeUS(a, 10), volumeSceneTimeUS(b, 8); x != 820000 || y != x {
		t.Fatalf("3D viewer axes used the wrong absolute reflection time: %g / %g", x, y)
	}
	_, vals, err := renderVolumeResidualLine(a, b, 0, 1870, segy.RenderOptions{
		Width: 3, Height: 13, SampleStart: 4, SampleEnd: 16, DisplayMode: segy.DisplayNearest, KeepInvalid: true,
	})
	if err != nil || len(vals) != 39 {
		t.Fatalf("residual shape=%d err=%v", len(vals), err)
	}
	for row := 0; row < 13; row++ {
		first := 0.0
		if row == 6 {
			first = .25
		}
		if v := vals[row*3 : row*3+3]; v[0] != first || !math.IsNaN(v[1]) || v[2] != 0 {
			t.Errorf("%d ms: residual=%v, want [%g, missing, real zero]", 808+row*2, v, first)
		}
	}
	var slices volumeDifferenceCache
	valsAt820, err := slices.timeSlice(a, b)
	if err != nil || len(valsAt820) != 6 || valsAt820[0] != .25 || !math.IsNaN(float64(valsAt820[1])) || valsAt820[2] != 0 || !math.IsNaN(float64(valsAt820[5])) {
		t.Fatalf("820 ms 3D residual must preserve missing, duplicate and real-zero bins: %v, %v", valsAt820, err)
	}
}
