//go:build windows

package main

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/testsegy"
)

func ordinaryCompareClockFixture(t *testing.T, name string, coords []int32, origin, dt, ns int, b bool, edit func([]testsegy.TraceHeader)) *segy.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), name+".sgy")
	headers := make([]testsegy.TraceHeader, len(coords))
	for i, coord := range coords {
		headers[i] = testsegy.TraceHeader{Inline: 1870, Crossline: coord, DelayMS: origin, SampleCount: ns, SampleIntervalUS: dt}
	}
	if edit != nil {
		edit(headers)
	}
	if err := testsegy.Write(path, testsegy.Options{Rows: 1, Cols: len(coords), Samples: ns, SampleIntervalUS: dt,
		TraceHeaders: headers, SampleValue: func(trace, sample int) float32 {
			timeUS := origin*1000 + sample*dt
			if coords[trace] == 10 && ((!b && timeUS == 810000) || (b && timeUS == 808000)) {
				return float32(math.NaN())
			}
			if coords[trace] == 12 && timeUS == 812000 {
				return 0 // A true zero must not become a missing sample.
			}
			value := float32(int(coords[trace])*100 + (timeUS-800000)/2000)
			if b {
				value -= 3
			}
			return value
		}}); err != nil {
		t.Fatal(err)
	}
	f, err := segy.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// Capture the real ordinary Compare request after a snapshot has been painted:
// viewAxes is populated, but the old raster's sampleDtUS is deliberately zero.
func ordinaryCompareClockRequest(t *testing.T, a, b *segy.File) viewFilterRequest {
	t.Helper()
	ga, _, err := a.BuildPoststackSectionGeometryIndexContextProgress(context.Background(), 189, 193, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	gb, _, err := b.BuildPoststackSectionGeometryIndexContextProgress(context.Background(), 189, 193, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	oldH, oldData, oldAPath, oldBPath := compareHwnd, compareTD, compareAPath, compareBPath
	oldMode, oldActive, oldVisible, oldDiff := compareMode, compareWorkspaceActive, compareBVisible, compareShowDiff
	oldLine, oldX0, oldX1 := compareLineCoord, compareLineXMin, compareLineXMax
	oldFirst, oldLast, oldT0, oldT1, oldStep := compareSampleStart, compareSampleEnd, compareTraceStart, compareTraceEnd, compareTraceStep
	oldA, oldB, oldD := compareA, compareB, compareD
	oldFilter, oldModes, oldAttributes := viewFilter, profileModes, attributeWorkspace
	oldLayout, oldProfileLayout := displayCompareLayoutCache, profileSeismicLayout
	t.Cleanup(func() {
		compareHwnd, compareTD, compareAPath, compareBPath = oldH, oldData, oldAPath, oldBPath
		compareMode, compareWorkspaceActive, compareBVisible, compareShowDiff = oldMode, oldActive, oldVisible, oldDiff
		compareLineCoord, compareLineXMin, compareLineXMax = oldLine, oldX0, oldX1
		compareSampleStart, compareSampleEnd, compareTraceStart, compareTraceEnd, compareTraceStep = oldFirst, oldLast, oldT0, oldT1, oldStep
		compareA, compareB, compareD = oldA, oldB, oldD
		viewFilter, profileModes, attributeWorkspace = oldFilter, oldModes, oldAttributes
		displayCompareLayoutCache, profileSeismicLayout = oldLayout, oldProfileLayout
	})
	compareHwnd, compareTD = 0, &compareTimeData{fa: a, fb: b, ga: ga, gb: gb}
	compareAPath, compareBPath = a.Info.Path, b.Info.Path
	compareMode, compareWorkspaceActive, compareBVisible, compareShowDiff = 0, true, true, true
	compareLineCoord, compareLineXMin, compareLineXMax = 1870, 10, 12
	compareSampleStart, compareSampleEnd, compareTraceStart, compareTraceEnd, compareTraceStep = 0, a.Info.SamplesPerTrace-1, 0, -1, 1
	compareA, compareB, compareD = comparePanel{viewAxes: true}, comparePanel{viewAxes: true}, comparePanel{}
	profileModes.mode, attributeWorkspace.open = profileParallel, false
	viewFilter.frame, viewFilter.requested = nil, nil
	viewFilter.active, viewFilter.baseTone = [2]SideFilterState{}, viewFilterTone{}
	displayCompareLayoutCache.valid, profileSeismicLayout.valid = false, false
	r, err := makeViewFilterRequest([2]SideFilterState{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if r.style.profileSameSpot {
		t.Fatal("ordinary request accidentally used the same-place presentation to validate its clock")
	}
	r.style = viewFilterStyle{size: [3][2]int{{3, 8}, {3, 8}, {3, 8}}, mode: segy.DisplayNearest}
	return r
}

func TestOrdinaryCompareDifferenceSharesPhysicalTimeWithSameSpot(t *testing.T) {
	for _, tc := range []struct {
		name       string
		origin, ns int
		first, end int
	}{
		{"later same length", 804, 8, 2, 7},
		{"earlier same length", 796, 8, 0, 5},
		{"earlier longer record", 796, 12, 0, 7},
		{"later shorter record", 804, 4, 2, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := ordinaryCompareClockFixture(t, "A", []int32{10, 11, 12}, 800, 2000, 8, false, nil)
			b := ordinaryCompareClockFixture(t, "B", []int32{12, 10}, tc.origin, 2000, tc.ns, true, nil)
			beforeA, err := os.ReadFile(a.Info.Path)
			if err != nil {
				t.Fatal(err)
			}
			beforeB, err := os.ReadFile(b.Info.Path)
			if err != nil {
				t.Fatal(err)
			}
			r := ordinaryCompareClockRequest(t, a, b)
			if !r.rows[1].physicalTimeWindow || !slices.Equal(r.pairedA, []int64{0, 2}) || !slices.Equal(r.pairedB, []int64{1, 0}) {
				t.Fatalf("production request lost physical pairing: %+v", r)
			}
			ordinary, err := computeViewFilterSnapshot(context.Background(), r)
			if err != nil || ordinary == nil {
				t.Fatalf("ordinary snapshot: %v", err)
			}
			r.style.profileSameSpot = true
			sameSpot, err := computeViewFilterSnapshotWithCache(context.Background(), r, ordinary)
			if err != nil || sameSpot == nil {
				t.Fatalf("same-place snapshot: %v", err)
			}
			for _, frame := range []*viewFilterSnapshot{ordinary, sameSpot} {
				d := frame.rows[2]
				if frame.deltaReason != "" || !frame.profileReady || d.first != tc.first || d.last != tc.end || d.originUS != 800000 ||
					frame.rows[1].offset != (tc.origin-800)/2 || !slices.Equal(d.coords, []int32{10, 12}) || len(d.values) != 2 {
					t.Fatalf("wrong physical intersection: reason=%q ready=%t Boffset=%d Delta=%+v", frame.deltaReason, frame.profileReady, frame.rows[1].offset, d)
				}
				if _, err := d.read(1, tc.first, tc.end); err == nil {
					t.Fatal("missing XL11 acquired a fabricated residual")
				}
				if _, err := d.read(0, tc.first-1, tc.end); err == nil {
					t.Fatal("residual exposed a sample outside the real intersection")
				}
				for _, sample := range []int{tc.first, tc.end} {
					timeUS := int64(800000 + sample*2000)
					value, ok := profileAlignedSample(d, profileTraceLookup(d, 12), timeUS)
					if !ok || value != 3 {
						t.Fatalf("XL12 endpoint at %d us: %g, valid=%t", timeUS, value, ok)
					}
				}
				for _, trace := range d.traces {
					for k, value := range d.values[trace] {
						timeUS := d.originUS + int64(d.first+k)*int64(d.dt)
						want := float64(3)
						if trace == 0 && (timeUS == 808000 || timeUS == 810000) {
							if !math.IsNaN(value) {
								t.Fatalf("missing amplitude became %g at %d us", value, timeUS)
							}
							continue
						}
						if trace == 2 && timeUS == 812000 {
							want = 0
						}
						if value != want {
							t.Fatalf("trace %d at %d us: %g, want %g", trace, timeUS, value, want)
						}
					}
				}
			}
			x, err := renderViewFilterSnapshot(context.Background(), ordinary, r.style)
			if err != nil {
				t.Fatal(err)
			}
			y, err := renderViewFilterSnapshot(context.Background(), sameSpot, r.style)
			if err != nil || len(x[2].indices) != 24 || !bytes.Equal(x[2].indices, y[2].indices) ||
				x[2].filterT0 != float64(800+2*tc.first) || x[2].filterT1 != float64(800+2*tc.end) {
				t.Fatalf("ordinary/same-place rendered residual or absolute axes differ: %v", err)
			}
			// The actual ordinary display clips the residual raster to this
			// physical subinterval of A. A-only leading/trailing time stays
			// unpainted rather than acquiring a zero residual.
			compareA, compareB, compareD = x[0], x[1], x[2]
			compareA.bgra, compareD.bgra = comparePaletteBGRA(x[0].indices), comparePaletteBGRA(x[2].indices)
			viewFilter.frame = ordinary
			lo, hi, ok := seismicComparePartial(2, true)
			if !ok || math.Abs(lo-float64(tc.first)/7) > 1e-12 || math.Abs(hi-float64(tc.end)/7) > 1e-12 {
				t.Fatalf("ordinary raster would cover A-only time: lo=%g hi=%g valid=%t", lo, hi, ok)
			}
			var skins profileSkins
			for i := range skins {
				skins[i].bounds.Min, skins[i].bounds.Max = -3, 3
			}
			layers := profileBuildRaster(ordinary, 3, 8, false, false, false, 1, skins, func(f float64) (float64, bool) { return 10 + 2*f, true })
			for sample := range 8 {
				for col := range 3 {
					alpha := layers[2][(sample*3+col)*4+3]
					missing := sample < tc.first || sample > tc.end || col == 1 || col == 0 && (sample == 4 || sample == 5)
					if missing && alpha != 0 || !missing && alpha != 255 {
						t.Fatalf("XL%d at %d us: alpha=%d, missing=%t", 10+col, 800000+sample*2000, alpha, missing)
					}
				}
			}
			t.Logf("ordinary and same-place: XL12 residual=3 at both %d and %d ms; missing XL11/NaN and A-only time stay blank", 800+2*tc.first, 800+2*tc.end)
			for path, before := range map[string][]byte{a.Info.Path: beforeA, b.Info.Path: beforeB} {
				after, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(before, after) {
					t.Fatalf("source changed: %v", err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := computeViewFilterSnapshot(ctx, r); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled request returned %v", err)
			}
		})
	}
}

func TestOrdinaryCompareDifferenceRejectsIncompatiblePhysicalClocks(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		origin, dt   int
		edit         func([]testsegy.TraceHeader)
	}{
		{name: "fractional sample offset", reason: "整数样点", origin: 801, dt: 2000},
		{name: "different interval", reason: "采样间隔不同", origin: 804, dt: 4000},
		{name: "per-trace origin", reason: "真实起时", origin: 804, dt: 2000, edit: func(h []testsegy.TraceHeader) { h[0].DelayMS = 806 }},
		{name: "per-trace interval", reason: "采样间隔", origin: 804, dt: 2000, edit: func(h []testsegy.TraceHeader) { h[0].SampleIntervalUS = 4000 }},
		{name: "short trace header", reason: "有效范围", origin: 804, dt: 2000, edit: func(h []testsegy.TraceHeader) { h[0].SampleCount = 3 }},
		{name: "no absolute overlap", reason: "没有对应样点", origin: 900, dt: 2000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := ordinaryCompareClockFixture(t, "A", []int32{10, 11, 12}, 800, 2000, 8, false, nil)
			b := ordinaryCompareClockFixture(t, "B", []int32{12, 10}, tc.origin, tc.dt, 8, true, tc.edit)
			r := ordinaryCompareClockRequest(t, a, b)
			frame, err := computeViewFilterSnapshot(context.Background(), r)
			if err != nil || frame == nil || frame.profileReady || len(frame.rows[2].values) != 0 || !strings.Contains(frame.deltaReason, tc.reason) {
				t.Fatalf("incompatible clock produced a residual: err=%v frame=%+v", err, frame)
			}
			if len(frame.rows[0].values) != 3 || tc.origin != 900 && len(frame.rows[1].values) != 2 {
				t.Fatal("rejecting a residual discarded the independently readable A/B panels")
			}
		})
	}
}
