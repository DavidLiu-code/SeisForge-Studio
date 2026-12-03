package attribute

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
)

// NeighborTrace offsets are lateral physical coordinates relative to the
// center trace, not display columns. Use meters where verified, else a named
// ordinal coordinate system; the returned slopes use exactly those units.
type NeighborTrace struct {
	Offset, OffsetY float64
	Trace           Trace
}

type ReflectionSpec struct {
	CenterMS, WindowMS, MaxDip, Step, MinConfidence, AlignRadiusMS float64
	MinTraces, MinValid                                            int
	TwoDimensional, Align                                          bool // search two lateral directions; optionally refine each neighbor event
}

type ReflectionPoint struct{ X, Y, TimeMS, Amplitude, Similarity float64 }

type ReflectionResult struct {
	Valid                                                     bool
	Dip, DipY, Semblance, MeanAbsolute, RMS, Energy, Max, Min float64
	Count, SampleCount                                        int // actual center-supported traces and accepted template times
	Aligned                                                   []ReflectionPoint
}

// FitReflection estimates slopes of the event's local plane by semblance on
// a centered, absolutely timed window. Valid samples use linear interpolation
// only within two adjacent real samples; edges and gaps are never extended.
// Aligned points are then refined locally by signed normalized correlation
// (the absolute correlation is used to allow polarity reversals).
func FitReflection(ctx context.Context, traces []NeighborTrace, spec ReflectionSpec) (ReflectionResult, error) {
	var invalid ReflectionResult
	if err := ctx.Err(); err != nil {
		return invalid, err
	}
	if !finite(spec.CenterMS) || !finite(spec.WindowMS) || spec.WindowMS <= 0 || !finite(spec.MaxDip) || spec.MaxDip < 0 ||
		!finite(spec.Step) || spec.Step < 0 || spec.MaxDip > 0 && (spec.Step <= 0 || spec.MaxDip/spec.Step > 16) ||
		!finite(spec.MinConfidence) || spec.MinConfidence < 0 || spec.MinConfidence > 1 || !finite(spec.AlignRadiusMS) || spec.AlignRadiusMS < 0 ||
		spec.MinTraces < 0 || spec.MinValid < 0 || len(traces) > 1681 {
		return invalid, errors.New("局部倾角搜索参数无效：时间窗须为正；倾角范围内每侧最多 16 个步长；置信度须在 0～1")
	}
	minTraces := spec.MinTraces
	if minTraces == 0 {
		minTraces = 3
		if spec.TwoDimensional {
			minTraces = 5
		}
	}
	minTraces = max(minTraces, 2)
	if spec.TwoDimensional {
		minTraces = max(minTraces, 3)
	}
	if len(traces) < minTraces {
		return invalid, nil
	}
	seen := make(map[[2]float64]struct{}, len(traces))
	center := -1
	for i, a := range traces {
		if !finite(a.Offset) || !finite(a.OffsetY) || !spec.TwoDimensional && a.OffsetY != 0 ||
			a.Trace.Valid != nil && len(a.Trace.Valid) != len(a.Trace.Values) {
			return invalid, errors.New("空间邻道坐标或有效掩码无效")
		}
		if len(a.Trace.Values) == 0 {
			continue
		}
		if err := a.Trace.validateTime(); err != nil {
			return invalid, err
		}
		key := [2]float64{a.Offset, a.OffsetY}
		if _, bad := seen[key]; bad {
			return invalid, errors.New("空间邻域存在重复／歧义道位置")
		}
		seen[key] = struct{}{}
		if key == [2]float64{} {
			center = i
		}
	}
	if center < 0 || len(seen) < minTraces {
		return invalid, nil
	}
	c := traces[center].Trace
	if _, ok := InterpolateAtMS(c, spec.CenterMS); !ok {
		return invalid, nil
	}
	dt := reflectionIntervalMS(c, spec.CenterMS)
	if !finite(dt) || dt <= 0 {
		return invalid, nil
	}
	length := math.Round(spec.WindowMS / dt)
	if length > 4096 {
		return invalid, fmt.Errorf("倾角搜索窗口超过 4096 样点")
	}
	if length < 3 {
		return invalid, nil
	}
	n := int(length)
	grid := dipGrid(spec.MaxDip, spec.Step)
	candidates := len(grid) + 8
	if spec.TwoDimensional {
		candidates = len(grid)*len(grid) + 32
	}
	// All inputs can be valid but their product too costly for a single
	// output sample. Fail visibly rather than leaving a calculation stuck.
	if int64(len(traces))*int64(n)*int64(candidates) > 16_000_000 {
		return invalid, errors.New("单点倾角搜索超出运算上限；请减小邻域或时窗，或增大倾角步幅")
	}
	need := max(3, atLeast(spec.MinValid, n))
	times, reference := make([]float64, n), make([]float64, n)
	validRef := 0
	refLo, refHi, refPeak := math.Inf(1), math.Inf(-1), 0.0
	for j := range times {
		times[j] = spec.CenterMS + float64(j-n/2)*dt
		if v, ok := InterpolateAtMS(c, times[j]); ok {
			reference[j] = v
			validRef++
			refLo, refHi, refPeak = min(refLo, v), max(refHi, v), max(refPeak, math.Abs(v))
		} else {
			reference[j] = math.NaN()
		}
	}
	// A constant value is not a reflector; no credible dip can be recovered.
	if validRef < need || refPeak == 0 || refHi/refPeak-refLo/refPeak <= 1e-10 {
		return invalid, nil
	}
	model := reflectionSearch{ctx: ctx, traces: traces, spec: spec, times: times, reference: reference, minTraces: minTraces, minSamples: need}
	best := reflectionCandidate{}
	evaluate := func(x, y float64) {
		if math.Abs(x) > spec.MaxDip || math.Abs(y) > spec.MaxDip || ctx.Err() != nil {
			return
		}
		if model.centerSupport(x, y) < minTraces {
			return
		}
		s, samples := model.score(x, y, nil)
		if samples >= need && (s > best.score+1e-12 || s > 0 && math.Abs(s-best.score) <= 1e-12 && math.Hypot(x, y) < math.Hypot(best.x, best.y)) {
			best = reflectionCandidate{x: x, y: y, score: s, samples: samples}
		}
	}
	if spec.TwoDimensional {
		for _, y := range grid {
			if err := ctx.Err(); err != nil {
				return invalid, err
			}
			for _, x := range grid {
				evaluate(x, y)
			}
		}
	} else {
		for _, x := range grid {
			if err := ctx.Err(); err != nil {
				return invalid, err
			}
			evaluate(x, 0)
		}
	}
	if err := ctx.Err(); err != nil {
		return invalid, err
	}
	if best.score <= 0 {
		return invalid, nil
	}
	// Refine both signed slopes locally without changing the caller's bound.
	for step, pass := spec.Step*.5, 0; step > 0 && pass < 4; step, pass = step*.5, pass+1 {
		seed := best
		jy := 0
		if spec.TwoDimensional {
			jy = 1
		}
		for j := -jy; j <= jy; j++ {
			for i := -1; i <= 1; i++ {
				if i != 0 || j != 0 {
					evaluate(seed.x+float64(i)*step, seed.y+float64(j)*step)
				}
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return invalid, err
	}
	count := model.centerSupport(best.x, best.y)
	if count < minTraces {
		return invalid, nil
	}
	if best.score < spec.MinConfidence {
		// Diagnostic only: the score can explain rejection, but no dip or
		// amplitude estimates are valid below the configured threshold.
		return ReflectionResult{Count: count, SampleCount: best.samples, Semblance: best.score}, nil
	}
	var accum reflectionStats
	score, samples := model.score(best.x, best.y, &accum)
	if err := ctx.Err(); err != nil {
		return invalid, err
	}
	out := ReflectionResult{Valid: true, Dip: best.x, DipY: best.y, Semblance: score, Count: count, SampleCount: samples,
		MeanAbsolute: accum.n.meanAbsolute(), RMS: accum.n.rms(), Energy: accum.n.statistic(Energy), Max: accum.hi, Min: accum.lo}
	if !finite(out.Energy) {
		out.Energy = math.NaN()
	} // an optional statistic may overflow without invalidating normalized semblance
	if spec.Align {
		radius := spec.AlignRadiusMS
		if radius == 0 {
			radius = 2 * dt
		}
		if radius/dt > 64 {
			return invalid, errors.New("同相事件对齐半窗不能超过 64 个样点")
		}
		for i, t := range traces {
			if err := ctx.Err(); err != nil {
				return invalid, err
			}
			predicted := best.x*t.Offset + best.y*t.OffsetY
			if i == center {
				v, _ := InterpolateAtMS(t.Trace, spec.CenterMS)
				out.Aligned = append(out.Aligned, ReflectionPoint{X: t.Offset, Y: t.OffsetY, TimeMS: spec.CenterMS, Amplitude: v, Similarity: 1})
				continue
			}
			if p, ok := model.alignOne(t, predicted, radius, dt); ok {
				out.Aligned = append(out.Aligned, p)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return invalid, err
	}
	return out, nil
}

type reflectionCandidate struct {
	x, y, score float64
	samples     int
}

type reflectionSearch struct {
	ctx                   context.Context
	traces                []NeighborTrace
	spec                  ReflectionSpec
	times, reference      []float64
	minTraces, minSamples int
}

func dipGrid(maximum, step float64) []float64 {
	if maximum == 0 {
		return []float64{0}
	}
	steps := int(math.Floor(maximum / step))
	v := make([]float64, 0, 2*steps+3)
	if float64(steps)*step < maximum {
		v = append(v, -maximum)
	}
	for i := -steps; i <= steps; i++ {
		v = append(v, float64(i)*step)
	}
	if float64(steps)*step < maximum {
		v = append(v, maximum)
	}
	return v
}

type reflectionStats struct {
	n      norm
	lo, hi float64
}

func (s *reflectionStats) add(v float64) {
	if s.n.count == 0 {
		s.lo, s.hi = v, v
	} else {
		s.lo, s.hi = min(s.lo, v), max(s.hi, v)
	}
	a := math.Abs(v)
	i := norm{count: 1}
	if a > 0 {
		i.load, i.sum, i.abs = a, 1, 1
	}
	s.n = merge(s.n, i)
}

// score integrates semblance energies over time. Per-time participation may
// vary across true masks; normalization uses the actual trace count at each
// accepted time, not a nominal count filled with artificial zeroes.
func (m reflectionSearch) score(x, y float64, summary *reflectionStats) (float64, int) {
	allPeak, numerator, denominator := 0.0, 0.0, 0.0
	accepted := 0
	for i, t := range m.times {
		if i&63 == 0 && m.ctx.Err() != nil {
			return 0, 0
		}
		if !finite(m.reference[i]) {
			continue
		}
		peak, sum, sq := 0.0, 0.0, 0.0
		count := 0
		var stats reflectionStats
		for _, a := range m.traces {
			v, ok := InterpolateAtMS(a.Trace, t+x*a.Offset+y*a.OffsetY)
			if !ok {
				continue
			}
			count++
			if summary != nil {
				stats.add(v)
			}
			abs := math.Abs(v)
			if abs > peak {
				r := peak / abs
				sum, sq, peak = sum*r, sq*r*r, abs
			}
			if peak > 0 {
				q := v / peak
				sum += q
				sq += q * q
			}
		}
		if count < m.minTraces {
			continue
		}
		accepted++
		if summary != nil {
			if summary.n.count == 0 {
				summary.lo, summary.hi = stats.lo, stats.hi
			} else {
				summary.lo, summary.hi = min(summary.lo, stats.lo), max(summary.hi, stats.hi)
			}
			summary.n = merge(summary.n, stats.n)
		}
		if peak == 0 {
			continue
		}
		if peak > allPeak {
			r := allPeak / peak
			numerator, denominator, allPeak = numerator*r*r, denominator*r*r, peak
		}
		r := peak / allPeak
		numerator += r * r * sum * sum / float64(count)
		denominator += r * r * sq
	}
	if accepted < m.minSamples || denominator <= 0 {
		return 0, accepted
	}
	return min(1, max(0, numerator/denominator)), accepted
}

func (m reflectionSearch) centerSupport(x, y float64) int {
	n := 0
	// Dip in two directions is only identifiable if the participating offsets
	// span an area. In one dimension, at least two distinct X values suffice.
	var primary NeighborTrace
	primaryOK, span := false, false
	for _, t := range m.traces {
		if _, ok := InterpolateAtMS(t.Trace, m.spec.CenterMS+x*t.Offset+y*t.OffsetY); !ok {
			continue
		}
		n++
		if math.Hypot(t.Offset, t.OffsetY) == 0 {
			continue
		}
		if !m.spec.TwoDimensional {
			span = true
			continue
		}
		if !primaryOK {
			primary = t
			primaryOK = true
			continue
		}
		a, b := math.Hypot(primary.Offset, primary.OffsetY), math.Hypot(t.Offset, t.OffsetY)
		cross := primary.Offset/a*t.OffsetY/b - primary.OffsetY/a*t.Offset/b
		if math.Abs(cross) > 1e-9 {
			span = true
		}
	}
	if !span {
		return 0
	}
	return n
}

func (m reflectionSearch) alignOne(a NeighborTrace, predicted, radius, dt float64) (ReflectionPoint, bool) {
	bestShift, best, step := 0.0, 0.0, dt*.5
	try := func(s float64) {
		if math.Abs(s) > radius {
			return
		}
		c := m.correlation(a.Trace, predicted+s)
		if math.Abs(c) > math.Abs(best)+1e-12 || math.Abs(c) > 0 && math.Abs(math.Abs(c)-math.Abs(best)) <= 1e-12 && math.Abs(s) < math.Abs(bestShift) {
			bestShift, best = s, c
		}
	}
	try(0)
	for i := 1; float64(i)*step < radius; i++ {
		try(float64(i) * step)
		try(-float64(i) * step)
	}
	try(-radius)
	try(radius)
	for i := 0; i < 4; i++ {
		step *= .5
		s := bestShift
		try(s - step)
		try(s + step)
	}
	t := m.spec.CenterMS + predicted + bestShift
	v, ok := InterpolateAtMS(a.Trace, t)
	return ReflectionPoint{X: a.Offset, Y: a.OffsetY, TimeMS: t, Amplitude: v, Similarity: best}, ok && math.Abs(best) > 0 && math.Abs(best) >= m.spec.MinConfidence
}

func (m reflectionSearch) correlation(t Trace, shift float64) float64 {
	av, bv, aa, bb, ab := 0.0, 0.0, 0.0, 0.0, 0.0
	n := 0
	for j, x := range m.reference {
		if j&63 == 0 && m.ctx.Err() != nil {
			return 0
		}
		if !finite(x) {
			continue
		}
		y, ok := InterpolateAtMS(t, m.times[j]+shift)
		if !ok {
			continue
		}
		n++
		if v := math.Abs(x); v > av {
			r := av / v
			av, aa, ab = v, aa*r*r, ab*r
		}
		if v := math.Abs(y); v > bv {
			r := bv / v
			bv, bb, ab = v, bb*r*r, ab*r
		}
		if av > 0 {
			x /= av
		}
		if bv > 0 {
			y /= bv
		}
		aa += x * x
		bb += y * y
		ab += x * y
	}
	if n < m.minSamples || aa <= 0 || bb <= 0 {
		return 0
	}
	return min(1, max(-1, ab/math.Sqrt(aa*bb)))
}

func reflectionIntervalMS(t Trace, at float64) float64 {
	if !t.Depth {
		return float64(t.IntervalUS) / 1000
	}
	if len(t.TimesSeconds) < 2 {
		return 0
	}
	i := sort.Search(len(t.TimesSeconds), func(i int) bool { return t.TimesSeconds[i] >= at/1000 })
	i = min(len(t.TimesSeconds)-1, max(1, i))
	return (t.TimesSeconds[i] - t.TimesSeconds[i-1]) * 1000
}

// InterpolateAtMS uses exact sample centers when possible and returns invalid
// outside real coverage or across a missing neighbor. Callers that reuse a
// depth trace should validate its conversion before repeated access.
func InterpolateAtMS(t Trace, ms float64) (float64, bool) {
	if len(t.Values) == 0 || !finite(ms) || t.Valid != nil && len(t.Valid) != len(t.Values) {
		return math.NaN(), false
	}
	const eps = 1e-8 // sample fraction, or milliseconds in the nonuniform clock path
	i, f := 0, 0.0
	if !t.Depth {
		if t.IntervalUS <= 0 {
			return math.NaN(), false
		}
		p := (ms*1000 - float64(t.OriginUS)) / float64(t.IntervalUS)
		if !finite(p) || p < -eps || p > float64(len(t.Values)-1)+eps {
			return math.NaN(), false
		}
		if r := math.Round(p); math.Abs(p-r) <= eps {
			i = int(r)
		} else {
			i = int(math.Floor(p))
			f = p - float64(i)
		}
	} else {
		if len(t.TimesSeconds) != len(t.Values) || ms < t.TimeMS(0)-eps || ms > t.TimeMS(len(t.Values)-1)+eps {
			return math.NaN(), false
		}
		j := sort.Search(len(t.Values), func(j int) bool { return t.TimeMS(j) >= ms-eps })
		if j == len(t.Values) {
			return math.NaN(), false
		}
		if math.Abs(t.TimeMS(j)-ms) <= eps {
			i = j
		} else if j > 0 {
			i = j - 1
			f = (ms - t.TimeMS(i)) / (t.TimeMS(j) - t.TimeMS(i))
		} else {
			return math.NaN(), false
		}
	}
	if i < 0 || i >= len(t.Values) || !t.isValid(i) {
		return math.NaN(), false
	}
	a := t.Values[i]
	if f == 0 {
		return a, true
	}
	if i+1 >= len(t.Values) || !t.isValid(i+1) || !finite(f) || f <= 0 || f >= 1 {
		return math.NaN(), false
	}
	b := t.Values[i+1]
	if a == b {
		return a, true
	}
	v := a*(1-f) + b*f
	return v, finite(v)
}
