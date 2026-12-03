package attribute

import (
	"context"
	"errors"
	"math"
	"testing"
)

func sineTrace(n int, scale float64) Trace {
	x := Trace{Values: make([]float64, n), OriginUS: 800000, IntervalUS: 2000}
	for i := range x.Values {
		x.Values[i] = scale * math.Sin(2*math.Pi*25*0.002*float64(i))
	}
	return x
}

func result(t testing.TB, x Trace, p Params, first, last int, gate Gate) Result {
	t.Helper()
	r, err := Compute(context.Background(), x, p, first, last, gate)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestInstantaneousPhysicalUnitsAndCropInvariance(t *testing.T) {
	x := sineTrace(1000, 2)
	var worstEnvelope, worstPhase, worstFrequency float64
	for _, tc := range []struct {
		kind      Kind
		tolerance float64
		wanted    func(int) float64
		worst     *float64
	}{
		{Envelope, 0.02, func(int) float64 { return 2 }, &worstEnvelope},
		{Phase, 0.6, func(i int) float64 { return math.Remainder(360*25*0.002*float64(i)-90, 360) }, &worstPhase},
		{Frequency, 0.35, func(int) float64 { return 25 }, &worstFrequency},
	} {
		p := Params{Kind: tc.kind, Mode: Volume, MinEnvelopeFraction: DefaultMinEnvelopeFraction}
		all := result(t, x, p, 0, len(x.Values)-1, Gate{})
		local := result(t, x, p, 250, 749, Gate{})
		for i, v := range local.Values {
			j := i + 250
			if !local.Valid[i] || !all.Valid[j] || local.Values[i] != all.Values[j] {
				t.Fatalf("%v sample %d changed after cropping: got %.16g and %.16g", tc.kind, j, v, all.Values[j])
			}
			d := v - tc.wanted(j)
			if tc.kind == Phase {
				d = math.Remainder(d, 360)
			}
			*tc.worst = math.Max(*tc.worst, math.Abs(d))
		}
		if *tc.worst > tc.tolerance {
			t.Errorf("%v worst interior error %.8g exceeds tolerance %.8g", tc.kind, *tc.worst, tc.tolerance)
		}
	}
	t.Logf("25 Hz, amplitude 2, dt=2 ms; worst errors over indices 250…749: envelope %.9g, phase %.9g°, frequency %.9g Hz", worstEnvelope, worstPhase, worstFrequency)
}

func TestConstantZeroMissingAndDepthConversion(t *testing.T) {
	for _, value := range []float64{0, -3, math.MaxFloat64, math.SmallestNonzeroFloat64} {
		x := Trace{Values: make([]float64, 29), OriginUS: 800000, IntervalUS: 2000}
		for i := range x.Values {
			x.Values[i] = value
		}
		x.Valid = make([]bool, len(x.Values))
		for i := range x.Valid {
			x.Valid[i] = i != 14
		}
		x.Values[20] = math.NaN()
		a := result(t, x, Params{Kind: Envelope, Mode: Volume}, 0, 28, Gate{})
		p := result(t, x, Params{Kind: Phase, Mode: Volume, MinEnvelopeFraction: DefaultMinEnvelopeFraction}, 0, 28, Gate{})
		f := result(t, x, Params{Kind: Frequency, Mode: Volume, MinEnvelopeFraction: DefaultMinEnvelopeFraction}, 0, 28, Gate{})
		for i := range x.Values {
			ok := i != 14 && i != 20
			if a.Valid[i] != ok || (ok && a.Values[i] != math.Abs(value)) || (!ok && !math.IsNaN(a.Values[i])) {
				t.Fatalf("envelope %.3g index %d: want finite=%v, got %v %g", value, i, ok, a.Valid[i], a.Values[i])
			}
			freqOK := ok && value != 0 && i != 0 && i != 28 && i != 13 && i != 15 && i != 19 && i != 21
			if f.Valid[i] != freqOK || (freqOK && f.Values[i] != 0) || (!freqOK && !math.IsNaN(f.Values[i])) {
				t.Fatalf("frequency %.3g index %d: want valid=%v, got %v %g", value, i, freqOK, f.Valid[i], f.Values[i])
			}
			if p.Valid[i] != (ok && value != 0) || (p.Valid[i] && value < 0 && math.Abs(p.Values[i]) != 180) {
				t.Fatalf("phase %.3g index %d: got %v %g", value, i, p.Valid[i], p.Values[i])
			}
		}
	}
	time := sineTrace(1000, 2)
	time.Depth = true
	p := Params{Kind: Frequency, Mode: Volume}
	if _, err := Compute(context.Background(), time, p, 499, 499, Gate{}); !errors.Is(err, ErrTimeConversion) {
		t.Fatalf("unmapped depth frequency: %v", err)
	}
	result(t, time, Params{Kind: Envelope, Mode: Volume}, 499, 499, Gate{})
	time.TimesSeconds = make([]float64, len(time.Values))
	for i := range time.Values {
		time.TimesSeconds[i] = 0.8 + 0.002*float64(i)
	}
	f := result(t, time, p, 499, 499, Gate{})
	if !f.Valid[0] || math.Abs(f.Values[0]-25) > 0.35 {
		t.Fatalf("depth-to-time frequency: got %v %g", f.Valid[0], f.Values[0])
	}
	time.TimesSeconds[12] = time.TimesSeconds[11]
	if _, err := Compute(context.Background(), time, p, 499, 499, Gate{}); !errors.Is(err, ErrTimeConversion) {
		t.Fatalf("nonmonotone depth-to-time table: %v", err)
	}
}

func TestSharedAnalyticSignalAndLowEnvelopeMask(t *testing.T) {
	x := sineTrace(1000, 1)
	for i := range x.Values {
		x.Values[i] *= 1 + 0.95*math.Cos(2*math.Pi*1.25*0.002*float64(i))
	}
	kinds := []Kind{Envelope, Phase, Frequency}
	const first, last, threshold = 350, 650, 0.15
	together, err := ComputeInstantaneous(context.Background(), x, kinds, threshold, first, last)
	if err != nil {
		t.Fatal(err)
	}
	for j, kind := range kinds {
		p := Params{Kind: kind, Mode: Volume, MinEnvelopeFraction: threshold}
		one := result(t, x, p, first, last, Gate{})
		for i, v := range together[j].Values {
			if one.Valid[i] != together[j].Valid[i] || (one.Valid[i] && one.Values[i] != v) {
				t.Fatalf("%s shared analytic traces differ at sample %d", kind, first+i)
			}
		}
	}
	high, low := 400-first, 600-first
	if !together[0].Valid[low] || together[0].Values[low] > 0.15 || together[1].Valid[low] || together[2].Valid[low] || !together[1].Valid[high] || !together[2].Valid[high] {
		t.Fatal("near-zero envelope did not mask phase and frequency independently of envelope")
	}
}

func TestSlidingCenteredRMSAndScale(t *testing.T) {
	x, half := sineTrace(1000, 2), sineTrace(1000, 1)
	p := Params{Kind: RMS, Mode: Sliding, WindowMS: 40}
	a := result(t, x, p, 250, 749, Gate{})
	b := result(t, half, p, 250, 749, Gate{})
	if a.WindowSamples != 20 || a.Windows[0] != (Window{First: 240, Last: 259, Count: 20, TopMS: 1280, BottomMS: 1318, RequestedTopMS: 1280, RequestedBottomMS: 1318}) {
		t.Fatalf("wrong full-cycle centered RMS physical window: %d %+v", a.WindowSamples, a.Windows[0])
	}
	identity := result(t, x, p, 250, 749, Gate{})
	var worst, scaleError float64
	for i, av := range a.Values {
		if !a.Valid[i] || !b.Valid[i] {
			t.Fatalf("full-cycle window %d is invalid", i)
		}
		worst = math.Max(worst, math.Abs(av-math.Sqrt2))
		scaleError = math.Max(scaleError, math.Abs(b.Values[i]-0.5*av))
		if d, ok := Difference(RMS, av, identity.Values[i]); !ok || d != 0 {
			t.Fatalf("RMS identity difference = %g valid=%v", d, ok)
		}
	}
	if worst > 1e-12 || scaleError > 1e-12 {
		t.Fatalf("RMS errors sqrt(2) %.8g, B=0.5A %.8g", worst, scaleError)
	}
	t.Logf("RMS worst difference from √2: %.9g; B=0.5A scaling error: %.9g", worst, scaleError)
	ea, eb := result(t, x, Params{Kind: Envelope, Mode: Volume}, 250, 749, Gate{}), result(t, half, Params{Kind: Envelope, Mode: Volume}, 250, 749, Gate{})
	for i := range ea.Values {
		if !ea.Valid[i] || !eb.Valid[i] || eb.Values[i] != 0.5*ea.Values[i] {
			t.Fatalf("envelope scaling failed at center %d", i)
		}
	}
	short := Trace{Values: []float64{0, 2, math.NaN(), 4, 99, -2}, Valid: []bool{true, true, true, true, false, true}, IntervalUS: 2000}
	r := result(t, short, Params{Kind: RMS, Mode: Sliding, WindowMS: 8}, 0, 5, Gate{})
	// At the final sample the acquired centers are 3, 4, 5, so two valid
	// samples suffice; both invalid centers stay invalid in the output.
	if !r.Valid[0] || r.Windows[0].Count != 2 || math.Abs(r.Values[0]-math.Sqrt2) > 1e-14 || r.Valid[2] || r.Valid[4] || !r.Valid[5] || r.Windows[5].Count != 2 || math.Abs(r.Values[5]-math.Sqrt(10)) > 1e-14 {
		t.Fatalf("invalid, real-zero and clipped-edge treatment: %+v", r)
	}
	large := Trace{Values: []float64{math.MaxFloat64, 1, 1e-80, 1e-80, 1e-80, 1e-80}, IntervalUS: 2000}
	high := result(t, large, Params{Kind: RMS, Mode: Sliding, WindowMS: 6}, 0, 5, Gate{})
	if !finite(high.Values[0]) || high.Values[0] < 1e307 || high.Values[3] != 1e-80 {
		t.Fatalf("window lost dynamic range after an outlier left the queue: %v", high.Values)
	}
}

func TestLayerWindowsAgainstIndependentSamples(t *testing.T) {
	p := Params{Kind: RMS, Mode: Along, TopOffsetMS: 4, BottomOffsetMS: 12}
	for _, index := range []int{8, 13, 20} {
		x := Trace{Values: make([]float64, 32), OriginUS: 800000, IntervalUS: 2000}
		x.Values[index], x.Values[index+2], x.Values[index+4] = 20, -1, 0.5
		layer := Gate{TopMS: 800 + float64(index*2), HasTop: true}
		r := result(t, x, p, 0, 3, layer) // gate must be independent of displayed time crop
		w := r.Windows[0]
		if !r.Valid[0] || math.Abs(r.Values[0]-0.5) > 1e-15 || w.First != index+2 || w.Last != index+6 || w.Count != 5 || w.TopMS != layer.TopMS+4 || w.BottomMS != layer.TopMS+12 {
			t.Fatalf("trace %d expected sqrt((1+0.25)/5)=0.5, got %+v", index, r)
		}
		between := Gate{TopMS: layer.TopMS + 4, BottomMS: layer.TopMS + 12, HasTop: true, HasBottom: true}
		for k, want := range map[Kind]float64{Maximum: 0.5, Minimum: -1, RMS: 0.5} {
			y := result(t, x, Params{Kind: k, Mode: Between}, 0, 31, between)
			if !y.Valid[0] || math.Abs(y.Values[0]-want) > 1e-15 || y.Windows[0] != w {
				t.Fatalf("trace %d %s: got %+v, want %g", index, k, y, want)
			}
		}
		for _, invalid := range []Gate{{}, {TopMS: layer.TopMS, HasTop: true}, {TopMS: 830, BottomMS: 820, HasTop: true, HasBottom: true}, {TopMS: 799, BottomMS: 802, HasTop: true, HasBottom: true}} {
			y := result(t, x, Params{Kind: RMS, Mode: Between}, 0, 31, invalid)
			if y.Valid[0] || !math.IsNaN(y.Values[0]) {
				t.Fatalf("missing/reversed/outside layer produced data: %+v -> %+v", invalid, y)
			}
		}
		x.Values[index+2] = math.NaN()
		x.Values[index+3] = math.NaN()
		x.Values[index+4] = math.NaN()
		y := result(t, x, p, 0, 31, layer)
		if y.Valid[0] || y.Windows[0].Count != 2 {
			t.Fatalf("insufficient valid samples were not rejected: %+v", y)
		}
	}
	for _, tc := range [][3]float64{{179, -179, -2}, {-179, 179, 2}, {360, 0, 0}} {
		if got, ok := Difference(Phase, tc[0], tc[1]); !ok || got != tc[2] {
			t.Fatalf("circular difference %v got %v, %g", tc, ok, got)
		}
	}
}

func TestCancellationDoesNotPublishResult(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	stop()
	got, err := Compute(ctx, sineTrace(200, 1), Params{Kind: Envelope, Mode: Volume}, 0, 199, Gate{})
	if !errors.Is(err, context.Canceled) || got.Values != nil {
		t.Fatalf("cancel returned %+v, %v", got, err)
	}
}

func BenchmarkSection101x2001(b *testing.B) {
	x := sineTrace(2001, 2)
	for _, p := range []Params{{Kind: RMS, Mode: Sliding, WindowMS: 20}, {Kind: Envelope, Mode: Volume}} {
		b.Run(string(p.Kind), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				for j := 0; j < 101; j++ {
					result(b, x, p, 0, 2000, Gate{})
				}
			}
		})
	}
}
