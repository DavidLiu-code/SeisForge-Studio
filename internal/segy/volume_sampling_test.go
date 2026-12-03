package segy

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
)

type volumeClockFixtureTrace struct {
	delay, dt, samples int
	peak               float32
}

func writeVolumeClockFixture(t *testing.T, filename string, traces []volumeClockFixtureTrace) *File {
	t.Helper()
	const ns = 32
	path := filepath.Join(t.TempDir(), filename)
	wire := make([]byte, 3600+len(traces)*(240+ns*4))
	binary.BigEndian.PutUint16(wire[3216:], 2000)
	binary.BigEndian.PutUint16(wire[3220:], ns)
	binary.BigEndian.PutUint16(wire[3224:], 5)
	for i, tr := range traces {
		b := wire[3600+i*(240+ns*4):]
		binary.BigEndian.PutUint16(b[108:], uint16(tr.delay))
		binary.BigEndian.PutUint16(b[114:], uint16(tr.samples))
		binary.BigEndian.PutUint16(b[116:], uint16(tr.dt))
		if toUS := (820 - tr.delay) * 1000; toUS >= 0 && toUS%tr.dt == 0 && toUS/tr.dt < ns {
			binary.BigEndian.PutUint32(b[240+toUS/tr.dt*4:], math.Float32bits(tr.peak))
		}
	}
	if err := os.WriteFile(path, wire, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func TestVolumeViewSamplesShareExportPhysicalClock(t *testing.T) {
	a := writeVolumeClockFixture(t, "left.sgy", []volumeClockFixtureTrace{{800, 2000, 32, 1}, {800, 2000, 32, 3}, {800, 2000, 32, 0}})
	b := writeVolumeClockFixture(t, "right.sgy", []volumeClockFixtureTrace{{804, 2000, 32, 3}, {804, 2000, 32, .75}, {805, 2000, 32, 0}, {804, 4000, 32, 0}, {804, 2000, 6, 0}})
	axis := TraceSampleClock{OriginUS: 800_000, IntervalUS: 2000, SampleCount: 32}
	// On A's reference axis, 808–832 ms is rows 4–16; the shared
	// reflection at 820 ms is output row 6 (B local sample 8, not 10).
	for _, tc := range []struct {
		traceA, traceB int64
		peak           float64
	}{{0, 1, .25}, {1, 0, 0}} {
		residual, err := ReadVolumeDifferenceWindow(a, b, axis, tc.traceA, tc.traceB, 4, 16)
		if err != nil || len(residual) != 13 {
			t.Fatalf("%+v: residual shape=%d error=%v", tc, len(residual), err)
		}
		for i, v := range residual {
			want := 0.0
			if i == 6 {
				want = tc.peak
			}
			if v != want {
				t.Errorf("%+v: row %d got %v want %v", tc, i, v, want)
			}
		}
	}
	old, err := b.ReadSample(1, 10) // old volume residual compared equal indices
	if err != nil || old != 0 {
		t.Fatalf("legacy same-index B example=%v, %v; wanted zero, producing a spurious residual of 1", old, err)
	}
	for _, trace := range []int64{-1, 2, 3, 4} {
		values, err := ReadVolumeDifferenceWindow(a, b, axis, 2, trace, 10, 10)
		if err != nil || len(values) != 1 || !math.IsNaN(values[0]) {
			t.Errorf("uncovered, shifted off-grid or incompatible B trace %d = %v (%v)", trace, values, err)
		}
	}
	for _, trace := range []int64{1, 4} {
		values, err := b.ReadVolumeTraceWindow(axis, trace, 0, 10)
		if err != nil || !math.IsNaN(values[0]) || !math.IsNaN(values[1]) || values[2] != 0 {
			t.Errorf("B physical section must leave 800/802 blank and keep a real 804 zero: %v (%v)", values, err)
		}
	}
	g := &GeometryIndex{TraceNumbers: []int64{0, 1, 2}}
	cache := NewAlignedDifferenceTimeSliceCache(a, b, g, axis, []int64{1, 0, -1})
	vals, _, err := cache.GetSlice(10)
	if err != nil || len(vals) != 3 || vals[0] != .25 || vals[1] != 0 || !math.IsNaN(float64(vals[2])) {
		t.Fatalf("820 ms geometry-order residual slice=%v, err=%v", vals, err)
	}
	before, stat, err := cache.GetSlice(0)
	if err != nil || !stat.CacheHit || len(before) != 3 || !math.IsNaN(float64(before[0])) || !math.IsNaN(float64(before[1])) {
		t.Fatalf("800 ms time slice should re-use slab and leave uncovered rows invalid: %v, %+v, %v", before, stat, err)
	}
	sideCache := NewAlignedTimeSliceCache(b, &GeometryIndex{TraceNumbers: []int64{1, 2, 4}}, axis)
	side, _, err := sideCache.GetSlice(10)
	if err != nil || len(side) != 3 || side[0] != .75 || !math.IsNaN(float64(side[1])) || !math.IsNaN(float64(side[2])) {
		t.Fatalf("820 ms B time slice=%v, err=%v", side, err)
	}
}
