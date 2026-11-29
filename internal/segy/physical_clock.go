package segy

import "fmt"

// PhysicalSampleClock describes the readable, absolute sample grid of a trace.
// It is used by view/analysis callers before treating two coordinates as the
// same physical sample. Unsupported declared time scalars are not guessed.
type PhysicalSampleClock struct {
	OriginUS                int64
	IntervalUS, SampleCount int
}

func (s *File) PhysicalTraceClock(trace int64) (PhysicalSampleClock, error) {
	var h [240]byte
	if err := s.ReadTraceHeaderBytes(trace, h[:]); err != nil {
		return PhysicalSampleClock{}, err
	}
	e := s.Info.Endian
	scalar := signed16(h[214:216], e)
	if scalar != 0 && scalar != 1 && scalar != -1 && (s.metadataOpenBinary[300] != 0 || s.metadataOpenBinary[301] != 0) {
		return PhysicalSampleClock{}, fmt.Errorf("道 %d 使用无法配准的非单位时间比例因子", trace+1)
	}
	origin := int64(signed16(h[108:110], e)) * 1000
	if exact, ok := s.f.(interface{ TraceTimeOriginUS(int64) (int64, error) }); ok {
		var err error
		origin, err = exact.TraceTimeOriginUS(trace)
		if err != nil {
			return PhysicalSampleClock{}, err
		}
	}
	dt, ns := s.Info.SampleIntervalUS, s.Info.SamplesPerTrace
	if v := u16(h[116:118], e); v > 0 {
		dt = v
	}
	if v := u16(h[114:116], e); v > 0 {
		ns = min(ns, v)
	}
	if dt <= 0 || ns <= 0 {
		return PhysicalSampleClock{}, fmt.Errorf("道 %d 的采样间隔或样点数无效", trace+1)
	}
	return PhysicalSampleClock{OriginUS: origin, IntervalUS: dt, SampleCount: ns}, nil
}
