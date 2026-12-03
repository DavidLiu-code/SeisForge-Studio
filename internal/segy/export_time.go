package segy

import (
	"errors"
	"fmt"
	"math"
)

// TraceSampleClock describes the real, readable time axis of one physical trace.
type TraceSampleClock struct {
	OriginUS                int64
	IntervalUS, SampleCount int
}

// ExportTraceSampleClock respects a shorter trace-header count without reading
// past the file's readable fixed stride. An absent header interval falls back
// to the binary header; an explicit interval is not overwritten.
func (s *File) ExportTraceSampleClock(trace int64) (TraceSampleClock, error) {
	if s == nil || s.f == nil {
		return TraceSampleClock{}, errors.New("nil SEG-Y reader")
	}
	h, err := s.rawTraceHeader(trace)
	if err != nil {
		return TraceSampleClock{}, err
	}
	e := s.Info.Endian
	if s.hasDeclaredNonUnityTimeScalar(h) {
		return TraceSampleClock{}, fmt.Errorf("道 %d 使用非单位 SEG-Y 时间比例因子；当前不能保证精确的绝对时间", trace+1)
	}
	origin := int64(signed16(h[108:110], e)) * 1000
	if source, ok := s.f.(interface{ TraceTimeOriginUS(int64) (int64, error) }); ok {
		origin, err = source.TraceTimeOriginUS(trace)
		if err != nil {
			return TraceSampleClock{}, err
		}
	}
	dt, ns := s.Info.SampleIntervalUS, s.Info.SamplesPerTrace
	if interval := u16(h[116:118], e); interval != 0 {
		dt = interval
	}
	if count := u16(h[114:116], e); count > 0 {
		ns = min(ns, count)
	}
	if dt <= 0 || ns <= 0 {
		return TraceSampleClock{}, fmt.Errorf("trace %d has an invalid sample interval or count", trace+1)
	}
	return TraceSampleClock{OriginUS: origin, IntervalUS: dt, SampleCount: ns}, nil
}

func (s *File) hasDeclaredNonUnityTimeScalar(h []byte) bool {
	scalar := signed16(h[214:216], s.Info.Endian)
	return scalar != 0 && scalar != 1 && scalar != -1 && (s.metadataOpenBinary[300] != 0 || s.metadataOpenBinary[301] != 0)
}

type ExportAlignedTimeWindow struct {
	FirstA, FirstB, Samples int
	StartUS, EndUS          int64
}

// AlignExportTimeWindow intersects an inclusive physical request with the
// actual trace clocks. B is optional. Distinct offsets are intentional; no
// interpolation or zero padding is performed. ok=false is an empty window,
// distinct from incompatible sampling clocks.
func AlignExportTimeWindow(firstUS, lastUS float64, a TraceSampleClock, b *TraceSampleClock) (window ExportAlignedTimeWindow, ok bool, err error) {
	if math.IsNaN(firstUS) || math.IsNaN(lastUS) || math.IsInf(firstUS, 0) || math.IsInf(lastUS, 0) || firstUS > lastUS {
		return window, false, errors.New("invalid absolute time range")
	}
	if a.IntervalUS <= 0 || a.SampleCount <= 0 || (b != nil && (b.IntervalUS <= 0 || b.SampleCount <= 0)) {
		return window, false, errors.New("invalid trace sample clock")
	}
	dt := int64(a.IntervalUS)
	if b != nil {
		if a.IntervalUS != b.IntervalUS {
			return window, false, fmt.Errorf("sample intervals differ: %d / %d µs", a.IntervalUS, b.IntervalUS)
		}
		if (a.OriginUS-b.OriginUS)%dt != 0 {
			return window, false, fmt.Errorf("time origins %.9g / %.9g ms are not on a common sample grid", float64(a.OriginUS)/1000, float64(b.OriginUS)/1000)
		}
		firstUS = max(firstUS, float64(b.OriginUS))
		lastUS = min(lastUS, float64(b.OriginUS+int64(b.SampleCount-1)*dt))
	}
	first, last, ok := ExportTimeIndices(firstUS, lastUS, a.OriginUS, a.IntervalUS, a.SampleCount)
	if !ok {
		return window, false, nil
	}
	window = ExportAlignedTimeWindow{FirstA: first, Samples: last - first + 1, StartUS: a.OriginUS + int64(first)*dt, EndUS: a.OriginUS + int64(last)*dt}
	if b != nil {
		window.FirstB = int((window.StartUS - b.OriginUS) / dt)
	}
	return window, true, nil
}
