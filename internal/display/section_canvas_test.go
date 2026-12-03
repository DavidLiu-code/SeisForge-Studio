package display

import (
	"fmt"
	"math"
	"testing"
)

func TestSectionCanvasPhysicalRatesAtDesktopDPI(t *testing.T) {
	// Fixed client-pixel fixture; 17/21/26 are the physical widths used for
	// the simulated native bars at 100/125/150%. Expected indices were
	// independently evaluated at the first/last device pixel centres for an
	// 800×400 canvas. Counts include a partly visible cell at the boundary.
	for _, caseDPI := range []struct {
		dpi, bar      int
		wantTraceRows [2]int
		wantSamples   [2]int
	}{
		{96, 17, [2]int{63, 125}, [2]int{317, 633}},
		{120, 21, [2]int{50, 99}, [2]int{251, 501}},
		{144, 26, [2]int{41, 82}, [2]int{206, 412}},
	} {
		for i, rate := range []float64{3, 6} {
			for j, speed := range []float64{16, 8} {
				t.Run(fmt.Sprintf("%dDPI_%.0ftrcm_%.0fcms", caseDPI.dpi, rate, speed), func(t *testing.T) {
					q := SectionCanvasRequest{Traces: 301, Samples: 2001, SampleUS: 2000, Width: 800, Height: 400, DPI: caseDPI.dpi, BarWidth: caseDPI.bar, BarHeight: caseDPI.bar, TracesCM: rate, CMSec: speed}
					c, ok := PlanSectionCanvas(q)
					if !ok || c.X.Page != 800-caseDPI.bar || c.Y.Page != 400-caseDPI.bar || c.X.MaxOffset <= 0 || c.Y.MaxOffset <= 0 {
						t.Fatalf("fixed-size clipping and bar reservation: %+v, %v", c, ok)
					}
					x0, x1 := c.X.Visible()
					y0, y1 := c.Y.Visible()
					if x0 != 0 || y0 != 0 || x1-x0+1 != caseDPI.wantTraceRows[i] || y1-y0+1 != caseDPI.wantSamples[j] {
						t.Fatalf("visible X=%d..%d Y=%d..%d, want %d traces and %d samples", x0, x1, y0, y1, caseDPI.wantTraceRows[i], caseDPI.wantSamples[j])
					}
					// The sample/pixel result is a physical unit conversion, not
					// a fitted interpolation between visible axes endpoints.
					if xcm := (c.X.CentrePixel(rate) - c.X.CentrePixel(0)) * 2.54 / float64(caseDPI.dpi); math.Abs(xcm-1) > 1e-12 {
						t.Fatalf("%.0f centres occupied %.12g cm, want 1 cm", rate, xcm)
					}
					if ycm := (c.Y.CentrePixel(500) - c.Y.CentrePixel(0)) * 2.54 / float64(caseDPI.dpi); math.Abs(ycm-speed) > 1e-12 {
						t.Fatalf("500 sample intervals occupied %.12g cm, want %.0f cm", ycm, speed)
					}
					q.OffsetX, q.OffsetY = math.MaxInt32, math.MaxInt32
					end, ok := PlanSectionCanvas(q)
					if !ok || end.X.Offset != c.X.MaxOffset || end.Y.Offset != c.Y.MaxOffset {
						t.Fatalf("scroll clamp: start %+v end %+v", c, end)
					}
					if _, last := end.X.Visible(); last != 300 {
						t.Fatalf("last trace changed on scroll to end: %d", last)
					}
					if _, last := end.Y.Visible(); last != 2000 {
						t.Fatalf("last sample changed on scroll to end: %d", last)
					}
				})
			}
		}
	}
}

func TestSectionCanvasShortFixedExtentAndSingleTrace(t *testing.T) {
	for _, dpi := range []int{96, 120, 144} {
		t.Run(fmt.Sprint(dpi), func(t *testing.T) {
			q := SectionCanvasRequest{Traces: 101, Samples: 2001, SampleUS: 2000, Width: 800, Height: 400, DPI: dpi, BarWidth: 17, BarHeight: 17, TracesCM: 6, CMSec: 16}
			if dpi == 96 {
				c, valid := PlanSectionCanvas(q)
				if !valid || c.X.Page != 637 || c.X.MaxOffset != 0 {
					t.Fatalf("fit-only data extent must not stretch to remaining width: %+v", c)
				}
				if first, last := c.X.Visible(); first != 0 || last != 100 {
					t.Fatalf("short fixed raster lost real trace centres: %d..%d", first, last)
				}
			}
			q.Traces, q.TracesCM = 1, 1000 // exercises the 6 DIP single-trace floor
			c, valid := PlanSectionCanvas(q)
			want := int(math.Ceil(6 * float64(dpi) / 96))
			if !valid || c.X.Count != 1 || c.X.Page != want || c.X.MaxOffset != 0 || c.Y.Count != 2001 {
				t.Fatalf("single trace must be a bounded real strip, not full width or empty: %+v", c)
			}
			for px := range want {
				if i, ok := c.X.IndexAt(px); !ok || i != 0 {
					t.Fatalf("single trace pixel %d must remain trace 0: %d, %v", px, i, ok)
				}
			}
			if _, ok := c.X.IndexAt(want); ok {
				t.Fatal("no real data beyond single-trace strip")
			}
		})
	}
}

func TestSectionCanvasDisplaySize101TraceAcceptance(t *testing.T) {
	for _, c := range []struct {
		dpi, bar, density, speed int
		traces, samples          int
	}{
		{96, 17, 3, 16, 63, 317},
		{96, 17, 6, 8, 101, 661},
		{120, 21, 3, 16, 50, 251},
		{120, 21, 6, 8, 99, 501},
		{144, 26, 3, 16, 41, 206},
		{144, 26, 6, 8, 82, 412},
	} {
		q := SectionCanvasRequest{Traces: 101, Samples: 2001, SampleUS: 2000, Width: 800, Height: 400, DPI: c.dpi, BarWidth: c.bar, BarHeight: c.bar, TracesCM: float64(c.density), CMSec: float64(c.speed)}
		v, ok := PlanSectionCanvas(q)
		if !ok {
			t.Fatalf("invalid acceptance geometry for %+v", c)
		}
		first, last := v.X.Visible()
		s0, s1 := v.Y.Visible()
		if first != 0 || s0 != 0 || last+1 != c.traces || s1+1 != c.samples {
			t.Errorf("DPI %d, %d traces/cm, %d cm/s: got %d traces × %d samples, want %d × %d", c.dpi, c.density, c.speed, last+1, s1+1, c.traces, c.samples)
		}
	}
}

func TestSectionCanvasScrollbarCompetesForClientSpace(t *testing.T) {
	// One axis initially fits, then becomes scrollable when the other bar is
	// inserted. The fixpoint must reserve each actual bar exactly once.
	q := SectionCanvasRequest{Traces: 100, Samples: 390, SampleUS: 2000, Width: 800, Height: 400, DPI: 96, BarWidth: 17, BarHeight: 17, TracesCM: 4, CMSec: 13.229166666666666}
	if got, ok := PlanSectionCanvas(q); !ok || got.X.Page != 783 || got.Y.Page != 383 || got.X.MaxOffset != 162 || got.Y.MaxOffset != 7 {
		t.Fatalf("X scrollbar makes Y overflow: %+v, %v", got, ok)
	}
	q.Traces, q.TracesCM, q.Samples = 100, 4.796, 410
	if got, ok := PlanSectionCanvas(q); !ok || got.X.Page != 783 || got.Y.Page != 383 || got.X.MaxOffset != 6 || got.Y.MaxOffset != 27 {
		t.Fatalf("Y scrollbar makes X overflow: %+v, %v", got, ok)
	}
}

func TestSectionCanvasPartialPixelClampsNarrowPhysicalPitches(t *testing.T) {
	// Ten .01 px cells occupy .1 px total, so the sole device pixel
	// overlaps the final cell although its centre lies 40 cells beyond it.
	q := SectionCanvasRequest{Traces: 10, Samples: 10, SampleUS: 2000, Width: 800, Height: 400, DPI: 96,
		TracesCM: 9600 / 2.54, CMSec: .01 * 2.54 / (96 * .002)}
	c, ok := PlanSectionCanvas(q)
	if !ok || c.X.Page != 1 || c.Y.Page != 1 {
		t.Fatalf("fractional canvas: %+v, %v", c, ok)
	}
	for _, a := range []CanvasAxis{c.X, c.Y} {
		if n, hit := a.IndexAt(0); !hit || n != 9 {
			t.Fatalf("partly covered final pixel lost the last real cell: %d, %v", n, hit)
		}
		if _, hit := a.IndexAt(1); hit {
			t.Fatal("outside the raster counted as a valid physical cell")
		}
	}
	a := CanvasAxis{Pitch: math.SmallestNonzeroFloat64, Page: 1, Count: math.MaxInt}
	if n, hit := a.IndexAt(0); !hit || n != math.MaxInt-1 {
		t.Fatalf("fractional layout divided and converted a rank beyond signed int: %d, %v", n, hit)
	}
}
