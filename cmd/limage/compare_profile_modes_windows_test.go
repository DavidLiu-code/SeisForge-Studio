//go:build windows

package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	disp "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/testsegy"
)

func writeProfileModesFixture(t *testing.T, name string, coords []int32, origin, dt, weakMS int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name+".sgy")
	headers := make([]testsegy.TraceHeader, len(coords))
	for i, coord := range coords {
		headers[i] = testsegy.TraceHeader{Inline: 1870, Crossline: coord, DelayMS: origin,
			SampleCount: 32, SampleIntervalUS: dt}
	}
	err := testsegy.Write(path, testsegy.Options{Rows: 1, Cols: len(coords), Samples: 32, SampleIntervalUS: dt,
		TraceHeaders: headers, SampleValue: func(trace, sample int) float32 {
			time := origin*1000 + sample*dt
			if time == 1200000 {
				return float32(coords[trace] - 9) // each wire trace has its own strong amplitude
			}
			if coords[trace] == 10 && time == weakMS*1000 {
				return .25
			}
			return 0
		}})
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProfileComparePhysicalTimeFlipWipeBlend(t *testing.T) {
	pathA := writeProfileModesFixture(t, "a", []int32{10, 11, 12}, 1190, 2000, 1212)
	for _, scenario := range []struct {
		name                     string
		origin, interval, weakMS int
		wantOffset               int
		failure                  string
	}{
		{name: "real one-sample difference", origin: 1190, interval: 2000, weakMS: 1214},
		{name: "equal reflector with shifted origin", origin: 1194, interval: 2000, weakMS: 1212, wantOffset: 2},
		{name: "non-integral offset refused", origin: 1191, interval: 2000, weakMS: 1212, failure: "整数样点"},
		{name: "different sample interval refused", origin: 1192, interval: 4000, weakMS: 1212, failure: "采样间隔不同"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			// Physical B order is reversed, and a genuine gap at XL 11 must
			// be transparent while a zero-valued sample at XL 12 is valid.
			pathB := writeProfileModesFixture(t, "b", []int32{12, 10}, scenario.origin, scenario.interval, scenario.weakMS)
			req := viewFilterRequest{key: viewFilterKey{a: pathA, b: pathB, first: 0, last: 31},
				style: viewFilterStyle{profileSameSpot: true},
				rows: [2]viewFilterRows{
					{path: pathA, traces: []int64{0, 1, 2}, coords: []int32{10, 11, 12}, ns: 32, dt: 2000},
					{path: pathB, traces: []int64{1, 0}, coords: []int32{10, 12}, ns: 32, dt: scenario.interval,
						physicalTimeWindow: true, requestFirstUS: 1190000, requestLastUS: 1252000},
				},
				pairedA: []int64{0, 2}, pairedB: []int64{1, 0}, pairCoords: []int32{10, 12}}
			frame, err := computeViewFilterSnapshot(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if scenario.failure != "" {
				if frame.profileReady || !strings.Contains(frame.profileReason, scenario.failure) {
					t.Fatalf("incompatible pair was not refused with reason: %t %q", frame.profileReady, frame.profileReason)
				}
				return
			}
			if !frame.profileReady || frame.rows[1].offset != scenario.wantOffset {
				t.Fatalf("frame not physically aligned: %v offset %d (%s)", frame.profileReady, frame.rows[1].offset, frame.profileReason)
			}
			a, b, delta := frame.rows[0], frame.rows[1], frame.rows[2]
			assertAt := func(row viewFilterRows, coord int32, time int64, expected float64) {
				t.Helper()
				v, valid := profileAlignedSample(row, profileTraceLookup(row, coord), time)
				if !valid || v != expected {
					t.Fatalf("XL %d at %d us = %g (valid=%t), want %g", coord, time, v, valid, expected)
				}
			}
			assertAt(a, 10, 1200000, 1)
			assertAt(b, 10, 1200000, 1)
			assertAt(b, 12, 1200000, 3)
			assertAt(delta, 12, 1200000, 0)
			assertAt(a, 10, 1212000, .25)
			assertAt(b, 10, int64(scenario.weakMS)*1000, .25)
			for i, residual := range delta.values[0] {
				actualTime := int(delta.originUS) + (delta.first+i)*2000
				var want float64
				if scenario.weakMS == 1214 {
					if actualTime == 1212000 {
						want = .25
					} else if actualTime == 1214000 {
						want = -.25
					}
				}
				if residual != want {
					t.Fatalf("residual at %d us = %g, want %g", actualTime, residual, want)
				}
			}

			var skins profileSkins
			for i := range skins {
				skins[i].bounds = disp.Range{Min: -1, Max: 3}
				for j := range skins[i].table {
					skins[i].table[j] = disp.RGB{R: uint8(j), G: uint8(j), B: uint8(j)}
				}
			}
			layers := profileBuildRaster(frame, 3, 32, false, false, false, 1, skins, func(f float64) (float64, bool) { return 10 + 2*f, true })
			pixel := func(layer []byte, x, k int) []byte { pos := (k*3 + x) * 4; return layer[pos : pos+4] }
			if pixel(layers[1], 1, 11)[3] != 0 || pixel(layers[1], 2, 11)[3] != 255 ||
				!bytes.Equal(pixel(layers[0], 0, 5), pixel(layers[1], 0, 5)) {
				t.Fatal("validity or rendered same-position clock differs")
			}
			if scenario.weakMS == 1212 && !bytes.Equal(pixel(layers[0], 0, 11), pixel(layers[1], 0, 11)) {
				t.Fatal("shifted file origin caused a false reflector shift")
			}
			blend := make([]byte, len(layers[0]))
			profileBlendPixels(blend, layers[0], layers[1], 0)
			if !bytes.Equal(blend, layers[0]) {
				t.Fatal("0% B opacity did not preserve A")
			}
			profileBlendPixels(blend, layers[0], layers[1], 100)
			if !bytes.Equal(pixel(blend, 1, 11), pixel(layers[0], 1, 11)) ||
				!bytes.Equal(pixel(blend, 0, 11), pixel(layers[1], 0, 11)) {
				t.Fatal("100% B opacity invented B in a missing trace or did not show B in a valid one")
			}
		})
	}
}

func TestProfileCompareKnownGridGapIsNotFictitiousTrace(t *testing.T) {
	coords := []int32{184, 185, 190, 191}
	if _, ok := profileTraceAtX(coords, 188, 1); ok {
		t.Fatal("known missing cell selected a neighboring trace")
	}
	if actual, ok := profileTraceAtX(coords, 190, 1); !ok || actual != 190 {
		t.Fatalf("real trace yielded %d, %t", actual, ok)
	}
}

func TestProfileCompareCachedPresentationDoesNotScheduleOrReplaceB(t *testing.T) {
	owner, pathA, pathB := compareHwnd, compareAPath, compareBPath
	active, visible, mode, selected := compareWorkspaceActive, compareBVisible, compareMode, numericalExportActivePanel
	filter, controls, dirty := viewFilter, profileModes, compareBaseDirty
	t.Cleanup(func() {
		compareHwnd, compareAPath, compareBPath = owner, pathA, pathB
		compareWorkspaceActive, compareBVisible, compareMode, numericalExportActivePanel = active, visible, mode, selected
		viewFilter, profileModes, compareBaseDirty = filter, controls, dirty
	})
	// No desktop or source Reader is needed: this is the exact publication
	// state after a successful immutable raw A/B snapshot.
	compareHwnd, compareAPath, compareBPath = 0, "fixture-A", "fixture-B"
	compareWorkspaceActive, compareBVisible, compareMode = true, true, 0
	profileModes = profileCompareControls{opacity: 50, displacement: .5}
	viewFilter.id, viewFilter.cancel, viewFilter.scheduled = 42, nil, false
	frame := &viewFilterSnapshot{key: viewFilterCurrentKey(), profileReady: true}
	viewFilter.frame = frame
	for range 100 {
		profileCompareSetMode(profileFlip)
		profileCompareSelectSide(1)
		profileCompareSelectSide(2)
		profileCompareSelectSide(0)
		profileCompareSetMode(profileWipe)
		profileCompareApplyTemplateMode(int(profileBlend), .35)
		profileCompareSetMode(profileWiggle)
	}
	if viewFilter.id != 42 || viewFilter.frame != frame || viewFilterIsPending() || compareBPath != "fixture-B" {
		t.Fatal("changing presentation started processing, replaced B, or discarded the matching numerical snapshot")
	}
}

func BenchmarkProfileCompareCachedOpacity(b *testing.B) {
	const bytesPerLayer = 1100 * 900 * 4
	a, layerB, dst := make([]byte, bytesPerLayer), make([]byte, bytesPerLayer), make([]byte, bytesPerLayer)
	for i := 3; i < len(layerB); i += 4 {
		layerB[i] = 255
	}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		profileBlendPixels(dst, a, layerB, i%101)
	}
}
