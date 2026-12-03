package display

import (
	"math"
	"testing"
)

func TestProfileAmplitudeBoundsMissingZeroAndExactLargeCoverage(t *testing.T) {
	bounds := Range{Min: -1000, Max: 1000}
	rows := []float64{-2000, -1000, 0, 1000, 2000, math.NaN()}
	stat := StatsForMappingRange(bounds)
	for _, v := range rows {
		stat.Add(v)
	}
	peak, ok := stat.Raw.PeakMagnitude()
	c, exact := stat.ExactMappingCoverage(bounds)
	if !ok || !exact || peak != 2000 || stat.Raw.Count != 5 || !c.Valid || c.Estimated ||
		c.LowSaturation != 20 || c.HighSaturation != 20 || c.Covered != 60 {
		t.Fatalf("strict endpoint percentages or valid count incorrect: %+v, peak=%v, n=%d", c, peak, stat.Raw.Count)
	}
	for i := 1; i < 4000; i++ {
		for _, v := range rows {
			stat.Add(v)
		}
	}
	if got := stat.MappingCoverage(bounds); got != c || stat.Raw.Count != 20000 || len(stat.Raw.Samples) >= int(stat.Raw.Count) {
		t.Fatalf("large-section percentages should be exact despite a sampled histogram: %+v, n=%d (reservoir=%d)", got, stat.Raw.Count, len(stat.Raw.Samples))
	}
	stat.AddMapped(0)
	stat.AddMapped(math.Inf(1))
	if got := stat.MappingCoverage(bounds); !got.Valid || got.Covered != 100 || stat.Mapping().Count != 1 {
		t.Fatalf("AGC coverage did not use its own finite display values: %+v", got)
	}
}

func TestProfileAmplitudeLockIsExactAndIndependentFromPalette(t *testing.T) {
	want := Range{Min: -27.12345678901234, Max: 89.12345678901234}
	m := ColorMapping{Range: want, Auto: true, Symmetric: true}
	if err := m.FreezeRange(); err != nil || !m.LockRange || m.Symmetric || m.Auto || m.Range != want {
		t.Fatalf("freeze did not preserve the exact displayed bounds: %+v %v", m, err)
	}
	stat := Stats{}
	stat.Add(-1e6)
	stat.Add(1e8)
	got, err := m.ResolveMappingRange(BuildRangeDistribution(stat.Raw))
	if got.Range != want || err != nil {
		t.Fatalf("pan changed a locked color range: %+v, %v", got, err)
	}
	m.SetRangePolicy(FullRange)
	if m.LockRange {
		t.Fatal("automatic mode did not unlock")
	}
}
