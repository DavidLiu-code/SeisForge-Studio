//go:build windows

package main

import (
	"math"
	"testing"
)

func TestProfileFixedProjectionAndScrollShareClinicalCoordinates(t *testing.T) {
	w, _ := displayNativeEditorFixture(t, true)
	saved, oldH, oldPath, oldMode, oldTD, oldModes := profileCanvas, compareHwnd, compareAPath, compareMode, compareTD, profileModes
	compareHwnd, compareAPath, compareMode, compareTD = w.owner, "fixture", 0, nil
	profileModes.mode = profileParallel
	t.Cleanup(func() {
		profileCanvas, compareHwnd, compareAPath, compareMode, compareTD, profileModes = saved, oldH, oldPath, oldMode, oldTD, oldModes
		delete(profileCanvasStyles, w.owner)
	})

	coords := make([]int32, 101)
	for i := range coords {
		coords[i] = int32(400 + i)
	}
	const first = 0
	frame := &viewFilterSnapshot{}
	frame.rows[0] = viewFilterRows{coords: coords, first: first, last: 2000, dt: 2000, originUS: 800000}
	profileCanvasStyles[w.owner] = profileCanvasStyle{fixed: true, density: 3, speed: 16, amp: 100}
	profileCanvas.frame, profileCanvas.owner, profileCanvas.linked = frame, w.owner, true
	profileCanvas.anchor = [3][2]float64{}
	profileCanvas.grid = profileCanvasGrid{coords: coords, step: 1, count: len(coords)}
	main, side := RECT{Left: 70, Top: 120, Right: 870, Bottom: 520}, RECT{Left: 490, Top: 120, Right: 770, Bottom: 520}
	layout := func() {
		profileCanvas.plots[0] = profileCanvasMakePlot(0, main)
		profileCanvas.plots[1] = profileCanvasMakePlot(1, side)
	}
	layout()
	a, b := profileCanvas.plots[0], profileCanvas.plots[1]
	if !a.valid || !b.valid || a.view.X.Pitch != b.view.X.Pitch || a.view.Y.Pitch != b.view.Y.Pitch {
		t.Fatalf("physical pitch changed between single and compare panels: %+v %+v", a.view, b.view)
	}
	i0, i1 := a.view.X.Visible()
	j0, j1 := b.view.X.Visible()
	if i1-i0 <= j1-j0 || a.hbar == (RECT{}) || a.vbar == (RECT{}) {
		t.Fatalf("compare width or native scroll reservations were not used: A %+v B %+v", a, b)
	}
	if !profileFixedScrollTo(w.owner, 0, false, a.view.X.MaxOffset, false) ||
		!profileFixedScrollTo(w.owner, 0, true, a.view.Y.MaxOffset, false) {
		t.Fatal("fixed frame did not accept scroll to the far edges")
	}
	layout()
	got := profileCanvas.plots[0]
	px, py, ok := profileCanvasPixelAt(0, 500, 2000)
	x, y, hit := profileCanvasWorldAt(0, px, py)
	if !ok || !hit || x != 500 || math.Abs(y-2000) > 1 || viewFilterSampleTime(frame.rows[0], 2000) != 4800000 || profileCanvas.frame != frame {
		t.Fatalf("end of scroll does not pick the original coordinates: pixel %d,%d, hit %.2f,%.2f flags %v/%v view %+v", px, py, x, y, ok, hit, got.view)
	}
	if _, _, _, _, ok := profileCanvasFirstLast(1); !ok || profileCanvas.plots[1].view.Y.Offset != got.view.Y.Offset {
		t.Fatal("linked compare lost the physical time position")
	}
	profileFixedSetLink(w.owner, false)
	if !profileFixedScrollTo(w.owner, 1, true, 0, false) {
		t.Fatal("unlinked B did not accept scroll")
	}
	layout()
	if profileCanvas.plots[1].view.Y.Offset != 0 || profileCanvas.plots[0].view.Y.Offset != got.view.Y.Offset {
		t.Fatal("unlinked scroll moved the other compare panel")
	}
	profileCanvas.grid = profileCanvasGrid{coords: []int32{446}, count: 1}
	profileCanvas.anchor = [3][2]float64{}
	layout()
	one := profileCanvas.plots[0]
	x, _, hit = profileCanvasWorldAt(0, int(one.plot.Left)+one.view.X.Page/2, int(one.plot.Top))
	if !one.valid || !hit || x != 446 || one.view.X.Page < 6 || one.view.X.Page > 32 || one.hbar != (RECT{}) || one.vbar == (RECT{}) {
		t.Fatalf("single trace must be visible at fixed width and keep its vertical scrollbar: plot %+v x %.2f hit=%v", one, x, hit)
	}
}
