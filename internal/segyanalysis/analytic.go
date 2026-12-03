package segyanalysis

import (
	"context"
	"fmt"
	"math"
)

// MaximumAnalyticSamples bounds per-trace workspace. Unlike a display spectrum,
// an analytic attribute cannot truncate an input without changing its samples.
const MaximumAnalyticSamples = 1 << 18

// AnalyticSignal computes the analytic form of one contiguous finite segment.
// Reflection extends the record to a radix-2 workspace before constructing the
// one-sided spectrum. Callers must split at gaps rather than fill them with zero.
// The returned signal is power-of-two scaled; multiply by 2^exponent (using
// Ldexp) only when a physical magnitude is needed. Phase is scale-independent.
func AnalyticSignal(ctx context.Context, samples []float64) (signal []complex128, exponent int, err error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	n := len(samples)
	if n == 0 || n > MaximumAnalyticSamples {
		return nil, 0, fmt.Errorf("analytic signal requires 1–%d samples per valid segment", MaximumAnalyticSamples)
	}
	peak, constant := 0.0, true
	for _, v := range samples {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, 0, fmt.Errorf("analytic signal input segment contains a non-finite sample")
		}
		peak = math.Max(peak, math.Abs(v))
		constant = constant && v == samples[0]
	}
	_, exponent = math.Frexp(peak)
	if constant {
		signal = make([]complex128, n)
		v := complex(math.Ldexp(samples[0], -exponent), 0)
		for i := range signal {
			signal[i] = v
		}
		return signal, exponent, ctx.Err()
	}
	// Mirror on both ends (half-sample reflection), then crop the original
	// segment back out. At least half a record of padding remains on each side.
	nfft := 1
	for nfft < 2*n {
		nfft <<= 1
	}
	start := (nfft - n) / 2
	work := make([]complex128, nfft)
	for i := range work {
		j := (i - start) % (2 * n)
		if j < 0 {
			j += 2 * n
		}
		if j >= n {
			j = 2*n - 1 - j
		}
		work[i] = complex(math.Ldexp(samples[j], -exponent), 0)
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	fftRadix2(work)
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	for k := 1; k < nfft/2; k++ {
		work[k] *= 2
	}
	// The DC and Nyquist coefficients are retained without doubling.
	clear(work[nfft/2+1:])
	for i, v := range work {
		work[i] = complex(real(v), -imag(v))
	}
	fftRadix2(work)
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	signal = make([]complex128, n)
	factor := 1 / float64(nfft)
	for i := range signal {
		// Use the exact real input: small inverse-FFT roundoff does not need
		// to contaminate a sample whose real part is already known.
		signal[i] = complex(math.Ldexp(samples[i], -exponent), -imag(work[start+i])*factor)
	}
	return signal, exponent, nil
}
