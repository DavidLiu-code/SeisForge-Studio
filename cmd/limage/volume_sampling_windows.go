//go:build windows

package main

import (
	"fmt"
	"math"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
)

// Each volume keeps one stationary absolute axis. Navigation never chooses a
// new reference trace, so a cursor change cannot move the time origin.
func volumeSceneSampleClock(st volumeSceneState) segy.TraceSampleClock {
	if st.clock.IntervalUS > 0 || st.f == nil {
		return st.clock
	}
	if st.g != nil && len(st.g.TraceNumbers) != 0 {
		if clock, err := st.f.ExportTraceSampleClock(st.g.TraceNumbers[0]); err == nil {
			clock.SampleCount = st.f.Info.SamplesPerTrace
			return clock
		}
	}
	return segy.TraceSampleClock{IntervalUS: st.f.Info.SampleIntervalUS, SampleCount: st.f.Info.SamplesPerTrace}
}

func volumeSceneTimeUS(st volumeSceneState, sample float64) float64 {
	clock := volumeSceneSampleClock(st)
	return float64(clock.OriginUS) + sample*float64(clock.IntervalUS)
}

func activeVolumeSampleClock() segy.TraceSampleClock {
	return volumeSceneSampleClock(volumeSceneState{f: volumeF, g: volumeG, clock: volumeClock})
}

func volumeActiveTimeUS(sample float64) float64 {
	clock := activeVolumeSampleClock()
	return float64(clock.OriginUS) + sample*float64(clock.IntervalUS)
}

func volumeResidualLinePairs(a, b *segy.GeometryIndex, axis int, coordinate int32) (traceA, traceB []int64, ok bool) {
	aTraces, aCoords, aLine, errA := a.NumericLineTraceNumbers(axis, coordinate)
	bTraces, bCoords, bLine, errB := b.NumericLineTraceNumbers(axis, coordinate)
	if errA != nil || errB != nil || aLine != coordinate || bLine != coordinate {
		return nil, nil, false
	}
	pairedA, pairedB, pairedCoords := pairLineTracesByCoord(aTraces, aCoords, bTraces, bCoords)
	if len(pairedA) == 0 {
		return nil, nil, false
	}
	// Preserve A's displayed trace order, including unmatched bins. Do not
	// stretch a partial B by packing common coordinates into a shorter line.
	_, slots, _, err := a.LineTraceNumbers(axis, coordinate)
	if err != nil {
		return nil, nil, false
	}
	traceA, traceB = make([]int64, len(slots)), make([]int64, len(slots))
	for i, j := 0, 0; i < len(slots); i++ {
		traceA[i], traceB[i] = -1, -1
		if j < len(pairedCoords) && pairedCoords[j] == slots[i] {
			traceA[i], traceB[i] = pairedA[j], pairedB[j]
			j++
		}
	}
	return traceA, traceB, true
}

type volumeBin struct{ il, xl int32 }

func volumeGeometryBin(g *segy.GeometryIndex, i int) volumeBin {
	return volumeBin{g.InlineValues[g.RowOfTrace[i]], g.CrosslineValues[g.ColOfTrace[i]]}
}

func volumeUniqueTraceMatches(a, b *segy.GeometryIndex) []int64 {
	traces := make([]int64, len(a.TraceNumbers))
	binsB := make(map[volumeBin]int64, len(b.TraceNumbers))
	for i, trace := range b.TraceNumbers {
		bin := volumeGeometryBin(b, i)
		if _, ambiguous := binsB[bin]; ambiguous {
			binsB[bin] = -1
		} else {
			binsB[bin] = trace
		}
	}
	var binsA map[volumeBin]bool
	if a.DuplicateCount > 0 {
		binsA = make(map[volumeBin]bool, len(a.TraceNumbers))
		for i := range a.TraceNumbers {
			bin := volumeGeometryBin(a, i)
			_, seen := binsA[bin]
			binsA[bin] = seen
		}
	}
	for i := range a.TraceNumbers {
		bin := volumeGeometryBin(a, i)
		traces[i] = -1
		if trace, exists := binsB[bin]; exists && !binsA[bin] {
			traces[i] = trace
		}
	}
	return traces
}

type volumeDifferenceCache struct {
	left, right *segy.File
	slices      *segy.TimeSliceCache
}

func (c *volumeDifferenceCache) timeSlice(a, b volumeSceneState) ([]float32, error) {
	if c.left != a.f || c.right != b.f || c.slices == nil {
		c.left, c.right = a.f, b.f
		c.slices = segy.NewAlignedDifferenceTimeSliceCache(a.f, b.f, a.g, volumeSceneSampleClock(a), volumeUniqueTraceMatches(a.g, b.g))
	}
	vals, _, err := c.slices.GetSlice(a.sample)
	return vals, err
}

func renderVolumeResidualLine(a, b volumeSceneState, axis int, coordinate int32, opts segy.RenderOptions) (comparePanel, []float64, error) {
	pairsA, pairsB, ok := volumeResidualLinePairs(a.g, b.g, axis, coordinate)
	if !ok {
		return comparePanel{}, nil, nil
	}
	logical := make([]int64, len(pairsA))
	for i := range logical {
		logical[i] = int64(i)
	}
	clock := volumeSceneSampleClock(a)
	values, st, err := segy.RenderSectionSnapshotValues(logical, clock.SampleCount, opts, func(i int64, first, last int) ([]float64, error) {
		return segy.ReadVolumeDifferenceWindow(a.f, b.f, clock, pairsA[i], pairsB[i], first, last)
	})
	if err != nil {
		return comparePanel{}, nil, err
	}
	for _, v := range values {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			title := fmt.Sprintf("A-B %s %d", []string{"Inline", "Crossline"}[axis], coordinate)
			return comparePanel{w: opts.Width, h: opts.Height, stats: st, title: title}, values, nil
		}
	}
	return comparePanel{}, nil, nil
}
