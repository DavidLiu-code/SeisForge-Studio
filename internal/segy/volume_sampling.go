package segy

import (
	"fmt"
	"math"
)

// volumeClockWindow maps an exact window on a volume's reference lattice to
// a trace's actual coverage. Only whole-sample offsets are allowed. A gap or
// incompatible trace is unplottable, not a value of zero or a nearest sample.
func volumeClockWindow(axis, trace TraceSampleClock, first, last int) (offset, localFirst, localLast int, ok bool) {
	if axis.IntervalUS <= 0 || trace.IntervalUS != axis.IntervalUS || first < 0 || last < first || last >= axis.SampleCount {
		return 0, 0, 0, false
	}
	dt := int64(axis.IntervalUS)
	if (trace.OriginUS-axis.OriginUS)%dt != 0 {
		return 0, 0, 0, false
	}
	start := axis.OriginUS + int64(first)*dt
	end := axis.OriginUS + int64(last)*dt
	localFirst, localLast, ok = ExportTimeIndices(float64(start), float64(end), trace.OriginUS, trace.IntervalUS, trace.SampleCount)
	if !ok {
		return 0, 0, 0, false
	}
	return int((trace.OriginUS + int64(localFirst)*dt - start) / dt), localFirst, localLast, true
}

// ReadVolumeTraceWindow reads a physical window on axis and leaves uncovered
// positions invalid. The returned samples never alter the underlying trace.
func (f *File) ReadVolumeTraceWindow(axis TraceSampleClock, trace int64, first, last int) ([]float64, error) {
	out, err := emptyVolumeWindow(axis, first, last)
	if err != nil || trace < 0 { // missing geometry slot
		return out, err
	}
	clock, err := f.ExportTraceSampleClock(trace)
	if err != nil {
		return nil, err
	}
	offset, localFirst, localLast, ok := volumeClockWindow(axis, clock, first, last)
	if ok {
		values, err := f.ReadTraceWindow(trace, localFirst, localLast)
		if err != nil {
			return nil, err
		}
		copy(out[offset:], values)
	}
	return out, nil
}

// ReadVolumeDifferenceWindow is the line/raster sampling path for A−B. It
// uses exactly the same per-pair time intersection used by numeric export,
// padded to the displayed axis on both sides with invalid (uncovered) rows.
func ReadVolumeDifferenceWindow(a, b *File, axis TraceSampleClock, traceA, traceB int64, first, last int) ([]float64, error) {
	out, err := emptyVolumeWindow(axis, first, last)
	if err != nil || traceA < 0 || traceB < 0 {
		return out, err
	}
	clockA, err := a.ExportTraceSampleClock(traceA)
	if err != nil {
		return nil, err
	}
	clockB, err := b.ExportTraceSampleClock(traceB)
	if err != nil {
		return nil, err
	}
	dt := int64(axis.IntervalUS)
	if clockA.IntervalUS != axis.IntervalUS || (clockA.OriginUS-axis.OriginUS)%dt != 0 {
		return out, nil
	}
	start := axis.OriginUS + int64(first)*dt
	end := axis.OriginUS + int64(last)*dt
	span, ok, alignErr := AlignExportTimeWindow(float64(start), float64(end), clockA, &clockB)
	if alignErr != nil || !ok { // incompatibility is not a valid pixel
		return out, nil
	}
	aValues, err := a.ReadTraceWindow(traceA, span.FirstA, span.FirstA+span.Samples-1)
	if err != nil {
		return nil, err
	}
	bValues, err := b.ReadTraceWindow(traceB, span.FirstB, span.FirstB+span.Samples-1)
	if err != nil {
		return nil, err
	}
	offset := int((span.StartUS - start) / dt)
	for i, av := range aValues {
		bv := bValues[i]
		d := av - bv
		if !math.IsNaN(d) && !math.IsInf(d, 0) {
			out[offset+i] = d
		}
	}
	return out, nil
}

func emptyVolumeWindow(axis TraceSampleClock, first, last int) ([]float64, error) {
	if axis.IntervalUS <= 0 || first < 0 || last < first || last >= axis.SampleCount {
		return nil, fmt.Errorf("invalid volume reference sample window %d–%d", first, last)
	}
	out := make([]float64, last-first+1)
	for i := range out {
		out[i] = math.NaN()
	}
	return out, nil
}
