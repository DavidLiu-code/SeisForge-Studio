package display

import (
	"math"
	"testing"
)

func TestSectionViewportDistanceSpanAndDPI(t *testing.T) {
	positions := make([]int32, 221)
	for i := range positions {
		positions[i] = int32(184 + i)
	}
	distance := RegularDistance(184, 404, 1, 20)
	x0, _ := distance.Native(2000)
	x1, _ := distance.Native(4000)
	f, l, ok := SectionCentreIndices(positions, Range{x0, x1})
	if !ok || f != 100 || l != 200 || l-f+1 != 101 {
		t.Fatalf("2–4 km inclusive: f=%d l=%d ok=%t", f, l, ok)
	}
	// Removing a real row, rather than changing the coordinate lattice,
	// leaves the endpoints at 2–4 km and changes only the data count.
	positions = append(positions[:150], positions[151:]...)
	f, l, ok = SectionCentreIndices(positions, Range{x0, x1})
	if !ok || l-f+1 != 100 {
		t.Fatalf("missing internal trace counted as present: %d", l-f+1)
	}
	start := SectionAxisRequest{Size: SectionSpan, Values: Range{Max: 200}, Data: Range{800, 1600}, Centre: 1200, Pixels: 721, DPI: 96}
	for _, dpi := range []int{96, 120, 144} {
		start.DPI = dpi
		y, err := ResolveSectionAxis(start)
		if err != nil || y != (Range{1100, 1300}) {
			t.Fatalf("DPI %d changed fixed span: %+v %v", dpi, y, err)
		}
	}
	fixed := SectionAxisRequest{Size: SectionScale, Values: Range{Max: 20}, Data: Range{0, 20000}, Centre: 10000}
	for _, dpi := range []int{96, 120, 144} {
		fixed.DPI, fixed.Pixels = dpi, dpi*5+1 // 5 inches = 12.7 cm
		r, err := ResolveSectionAxis(fixed)
		if err != nil || math.Abs(r.Max-r.Min-254) > 1e-10 {
			t.Fatalf("DPI %d: got %+v %v", dpi, r, err)
		}
		fixed.Pixels = 2*(fixed.Pixels-1) + 1
		r, err = ResolveSectionAxis(fixed)
		if err != nil || math.Abs(r.Max-r.Min-508) > 1e-10 {
			t.Fatalf("larger plot did not expose more: %+v %v", r, err)
		}
	}
}

func TestSectionViewportCountsEvenTraceSpan(t *testing.T) {
	positions := make([]int32, 201)
	for i := range positions {
		positions[i] = int32(i)
	}
	for _, centre := range []float64{0, 100, 100.5, 200} {
		view, err := ResolveSectionAxis(SectionAxisRequest{Size: SectionSpan, Values: Range{Max: 99}, Data: Range{0, 200}, Centre: centre, WholeSlots: true})
		first, last, ok := SectionCentreIndices(positions, view)
		if err != nil || !ok || last-first+1 != 100 {
			t.Fatalf("centre %g: asked for 100 trace centres, got %d (%+v, %v)", centre, last-first+1, view, err)
		}
	}
}
