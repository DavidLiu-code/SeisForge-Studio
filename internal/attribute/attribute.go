// Package attribute computes poststack attributes from immutable numerical
// traces. It knows nothing about rendering, physical trace identities, or I/O;
// callers must provide whole traces with their real coverage and masks.
package attribute

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/segyanalysis"
)

type Kind string

const (
	Envelope               Kind = "envelope"
	Phase                  Kind = "phase"
	Frequency              Kind = "frequency"
	RMS                    Kind = "rms"
	Maximum                Kind = "maximum"
	Minimum                Kind = "minimum"
	MeanAbsolute           Kind = "mean_absolute_amplitude"
	Energy                 Kind = "mean_energy"
	Dip                    Kind = "apparent_dip"
	Semblance              Kind = "dip_guided_semblance"
	StructuralCurvatureMax Kind = "structural_curvature_max"
	StructuralCurvatureMin Kind = "structural_curvature_min"
	AmplitudeCurvatureMax  Kind = "amplitude_curvature_max"
	AmplitudeCurvatureMin  Kind = "amplitude_curvature_min"
)

func (k Kind) Structural() bool { return k == StructuralCurvatureMax || k == StructuralCurvatureMin }
func (k Kind) Curvature() bool {
	return k.Structural() || k == AmplitudeCurvatureMax || k == AmplitudeCurvatureMin
}
func (k Kind) Spatial() bool { return k == Dip || k == Semblance || k.Curvature() }

func (k Kind) Unit() string {
	switch k {
	case Phase:
		return "°"
	case Frequency:
		return "Hz"
	case Envelope, RMS, Maximum, Minimum, MeanAbsolute:
		return "振幅"
	case Energy:
		return "振幅²"
	case Dip:
		return "ms/横向坐标"
	case Semblance:
		return "无量纲"
	case StructuralCurvatureMax, StructuralCurvatureMin:
		return "垂向单位/横向单位²"
	case AmplitudeCurvatureMax, AmplitudeCurvatureMin:
		return "振幅/横向单位²"
	default:
		return ""
	}
}

type Mode string

const (
	Volume  Mode = "volume"
	Sliding Mode = "sliding"
	Along   Mode = "along"
	Between Mode = "between"
)

type Params struct {
	Kind                                  Kind
	Mode                                  Mode
	WindowMS, TopOffsetMS, BottomOffsetMS float64
	// A suggested default is 0.01 (1% of segment peak). Zero excludes only
	// truly zero analytic magnitudes and never makes zero phase/frequency valid.
	MinEnvelopeFraction float64
	// Zero uses at least half the requested window samples, rounded up.
	MinValid                                      int
	NeighborhoodRadius, MinTraces                 int
	MaxDip, DipStep, MinConfidence, AlignRadiusMS float64
}

const DefaultMinEnvelopeFraction = 0.01

func (p Params) Validate() error {
	if p.MinValid < 0 || p.MinValid > segyanalysis.MaximumAnalyticSamples {
		return errors.New("最少有效样点数超出可用范围")
	}
	if p.Kind.Spatial() {
		if p.Mode != Volume && !(p.Mode == Along && p.Kind.Curvature()) {
			return errors.New("该空间属性仅支持体属性或单层位曲率")
		}
		if p.NeighborhoodRadius < 0 || p.NeighborhoodRadius > 20 || p.MinTraces < 0 || p.MinTraces > 1681 {
			return errors.New("空间邻域半径或最少有效道数超出可用范围")
		}
		if !finite(p.WindowMS) || p.WindowMS < 0 || !finite(p.MaxDip) || p.MaxDip < 0 || !finite(p.DipStep) || p.DipStep < 0 ||
			!finite(p.MinConfidence) || p.MinConfidence < 0 || p.MinConfidence > 1 || !finite(p.AlignRadiusMS) || p.AlignRadiusMS < 0 {
			return errors.New("空间属性参数无效：时间窗、倾角范围／步幅和对齐半窗不能为负，置信度须在 0～1")
		}
		if p.Mode == Along && (!finite(p.TopOffsetMS) || !finite(p.BottomOffsetMS) || p.TopOffsetMS > p.BottomOffsetMS) {
			return errors.New("层位上偏移必须小于或等于下偏移")
		}
		return nil
	}
	switch p.Mode {
	case Volume:
		if p.Kind != Envelope && p.Kind != Phase && p.Kind != Frequency {
			return errors.New("瞬时属性仅支持包络、相位和频率")
		}
		if p.Kind != Envelope && (!finite(p.MinEnvelopeFraction) || p.MinEnvelopeFraction < 0 || p.MinEnvelopeFraction >= 1) {
			return errors.New("低包络判据须在 0%（含）至 100%（不含）之间")
		}
	case Sliding:
		if p.Kind != RMS && p.Kind != MeanAbsolute && p.Kind != Energy || !finite(p.WindowMS) || p.WindowMS <= 0 {
			return errors.New("滑动窗支持 RMS、平均绝对振幅、平均能量；窗长须为有限正数（ms）")
		}
	case Along, Between:
		if p.Kind != RMS && p.Kind != Maximum && p.Kind != Minimum && p.Kind != MeanAbsolute && p.Kind != Energy {
			return errors.New("沿层和层间支持 RMS、平均绝对振幅、平均能量、最大振幅和最小振幅")
		}
		if p.Mode == Along && (!finite(p.TopOffsetMS) || !finite(p.BottomOffsetMS) || p.TopOffsetMS > p.BottomOffsetMS) {
			return errors.New("层位上偏移必须小于或等于下偏移，单位 ms")
		}
	default:
		return errors.New("未知属性提取方式")
	}
	return nil
}

type Trace struct {
	Values     []float64
	Valid      []bool // nil means all finite input values are valid
	OriginUS   int64
	IntervalUS int
	Depth      bool
	// Optional, monotonically increasing absolute time for depth samples.
	// This maps already sampled values, it does not resample amplitudes.
	TimesSeconds []float64
}

type Gate struct {
	TopMS, BottomMS   float64
	HasTop, HasBottom bool
}

type Window struct {
	First, Last, Count                int     // inclusive raw-trace indices and valid sample count
	TopMS, BottomMS                   float64 // actual time of first and last included sample
	RequestedTopMS, RequestedBottomMS float64
}

type Result struct {
	Values        []float64
	Valid         []bool
	Windows       []Window // nil for instantaneous attributes
	WindowSamples int      // nominal discrete count; 0 on gates/nonuniform clocks
}

var ErrTimeConversion = errors.New("当前深度资料没有有效的逐样点时深转换，无法按时间计算")

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func (t Trace) isValid(i int) bool {
	return (t.Valid == nil || t.Valid[i]) && finite(t.Values[i])
}

// TimeMS returns the physical time of the given sample center. For depth, the
// supplied and validated time conversion is required.
func (t Trace) TimeMS(i int) float64 {
	if t.Depth && len(t.TimesSeconds) == len(t.Values) {
		return t.TimesSeconds[i] * 1000
	}
	return (float64(t.OriginUS) + float64(i)*float64(t.IntervalUS)) / 1000
}

func (t Trace) deltaSeconds(i, j int) float64 {
	if t.Depth {
		return t.TimesSeconds[j] - t.TimesSeconds[i]
	}
	return float64(j-i) * float64(t.IntervalUS) / 1e6
}

func (t Trace) validateTime() error {
	if !t.Depth {
		if t.IntervalUS <= 0 {
			return errors.New("实际采样间隔必须大于零")
		}
		return nil
	}
	if len(t.TimesSeconds) != len(t.Values) {
		return ErrTimeConversion
	}
	for i, v := range t.TimesSeconds {
		if !finite(v*1000) || (i > 0 && v <= t.TimesSeconds[i-1]) {
			return ErrTimeConversion
		}
	}
	return nil
}

// SlidingSamples rounds duration/dt to the nearest sample count (ties away
// from zero). The effective discrete window is first=center-count/2 through
// first+count-1: even counts contain one more earlier than later sample.
func SlidingSamples(windowMS float64, dtUS int) (int, error) {
	if !finite(windowMS) || windowMS <= 0 || dtUS <= 0 {
		return 0, errors.New("窗长与实际采样间隔必须为有限正数")
	}
	n := math.Round(windowMS / (float64(dtUS) / 1000))
	if n > segyanalysis.MaximumAnalyticSamples {
		return 0, fmt.Errorf("窗口超过最大支持的 %d 样点", segyanalysis.MaximumAnalyticSamples)
	}
	return int(math.Max(1, n)), nil
}

func newResult(n int, windows bool) Result {
	r := Result{Values: make([]float64, n), Valid: make([]bool, n)}
	for i := range r.Values {
		r.Values[i] = math.NaN()
	}
	if windows {
		r.Windows = make([]Window, n)
		for i := range r.Windows {
			r.Windows[i] = Window{First: -1, Last: -1, TopMS: math.NaN(), BottomMS: math.NaN(), RequestedTopMS: math.NaN(), RequestedBottomMS: math.NaN()}
		}
	}
	return r
}

// Compute uses full-trace context even when only [first,last] (inclusive) is
// requested. Along/between results contain a single value and use their physical
// gate over the entire trace, independent of this display crop. Invalid output
// is both mask=false and NaN, so a missing sample is never a valid zero.
func Compute(ctx context.Context, trace Trace, params Params, first, last int, gate Gate) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := params.Validate(); err != nil {
		return Result{}, err
	}
	if params.Kind.Spatial() {
		return Result{}, errors.New("空间属性需要真实横向邻道与绝对时间配准")
	}
	if n := len(trace.Values); first < 0 || first > last || last >= n || (trace.Valid != nil && len(trace.Valid) != n) {
		return Result{}, errors.New("属性输入的样点范围或有效掩码无效")
	}
	if params.Mode != Volume || params.Kind == Frequency {
		if err := trace.validateTime(); err != nil {
			return Result{}, err
		}
	}
	switch params.Mode {
	case Volume:
		r, err := instant(ctx, trace, []Kind{params.Kind}, params.MinEnvelopeFraction, first, last)
		if err != nil {
			return Result{}, err
		}
		return r[0], nil
	case Sliding:
		return sliding(ctx, trace, params, first, last)
	default:
		return gated(ctx, trace, params, gate)
	}
}

// ComputeInstantaneous serves a group of requested attributes from one shared
// analytic trace per contiguous segment. Results follow the order of kinds.
// This is useful when the host needs multiple attributes of the same input.
func ComputeInstantaneous(ctx context.Context, trace Trace, kinds []Kind, minEnvelopeFraction float64, first, last int) ([]Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if n := len(trace.Values); len(kinds) == 0 || len(kinds) > 3 || first < 0 || first > last || last >= n || (trace.Valid != nil && len(trace.Valid) != n) {
		return nil, errors.New("瞬时属性的选择、样点范围或有效掩码无效")
	}
	for i, k := range kinds {
		if err := (Params{Kind: k, Mode: Volume, MinEnvelopeFraction: minEnvelopeFraction}).Validate(); err != nil {
			return nil, err
		}
		for _, prev := range kinds[:i] {
			if prev == k {
				return nil, errors.New("不能重复请求同一瞬时属性")
			}
		}
		if k == Frequency {
			if err := trace.validateTime(); err != nil {
				return nil, err
			}
		}
	}
	return instant(ctx, trace, kinds, minEnvelopeFraction, first, last)
}

func instant(ctx context.Context, t Trace, kinds []Kind, minEnvelopeFraction float64, first, last int) ([]Result, error) {
	results := make([]Result, len(kinds))
	needPhase := false
	for i, k := range kinds {
		results[i] = newResult(last-first+1, false)
		needPhase = needPhase || k != Envelope
	}
	for start := 0; start <= last; {
		if start&255 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if !t.isValid(start) {
			start++
			continue
		}
		end := start + 1
		for end < len(t.Values) && t.isValid(end) {
			if end&4095 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			end++
		}
		if end > first {
			z, exp, err := segyanalysis.AnalyticSignal(ctx, t.Values[start:end])
			if err != nil {
				return nil, err
			}
			peak := 0.0
			if needPhase && minEnvelopeFraction > 0 {
				for _, c := range z {
					peak = math.Max(peak, amplitude(c))
				}
			}
			threshold := 0.0
			if needPhase {
				threshold = peak * minEnvelopeFraction
			}
			phaseValid := func(j int) bool { return amplitude(z[j]) > threshold }
			for i := max(start, first); i < min(end, last+1); i++ {
				if i&1023 == 0 {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
				}
				j, q := i-start, i-first
				for k, kind := range kinds {
					var v float64
					switch kind {
					case Envelope:
						v = math.Ldexp(amplitude(z[j]), exp)
					case Phase:
						if !phaseValid(j) {
							continue
						}
						v = math.Atan2(imag(z[j]), real(z[j])) * 180 / math.Pi
					case Frequency:
						if j <= 0 || j+1 >= len(z) || !phaseValid(j-1) || !phaseValid(j) || !phaseValid(j+1) {
							continue
						}
						// The locally unwrapped phase increments give the centered
						// derivative without a branch discontinuity or an extra array.
						d := phaseStep(z[j-1], z[j]) + phaseStep(z[j], z[j+1])
						v = d / (2 * math.Pi * t.deltaSeconds(i-1, i+1))
					}
					if !finite(v) {
						return nil, fmt.Errorf("第 %d 个样点的属性超出有限浮点数范围", i+1)
					}
					results[k].Values[q], results[k].Valid[q] = v, true
				}
			}
		}
		start = end
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

func amplitude(z complex128) float64 { return math.Hypot(real(z), imag(z)) }

func phaseStep(from, to complex128) float64 {
	return math.Remainder(math.Atan2(imag(to), real(to))-math.Atan2(imag(from), real(from)), 2*math.Pi)
}

// Difference compares like attributes. The caller must first verify units,
// domain, geometry, sample clocks and masks. Phase uses the shortest signed arc.
func Difference(kind Kind, a, b float64) (float64, bool) {
	if !finite(a) || !finite(b) || kind.Unit() == "" {
		return math.NaN(), false
	}
	v := a - b
	if kind == Phase {
		v = math.Remainder(math.Remainder(a, 360)-math.Remainder(b, 360), 360)
	}
	if !finite(v) {
		return math.NaN(), false
	}
	return v, true
}

func atLeast(required, count int) int {
	if required > 0 {
		return required
	}
	return max(1, (count+1)/2)
}

// quantizedGate returns sample centers inside an inclusive physical interval.
// The epsilon absorbs only the rounding of equivalent decimal time labels.
func quantizedGate(t Trace, top, bottom float64) (lo, hi int) {
	const eps = 1e-9 // ms
	n := len(t.Values)
	lo = sort.Search(n, func(i int) bool { return t.TimeMS(i)+eps >= top })
	hi = sort.Search(n, func(i int) bool { return t.TimeMS(i)-eps > bottom }) - 1
	return
}
