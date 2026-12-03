package attribute

import (
	"context"
	"errors"
	"math"
	"testing"
)

func TestHorizonCurvatureMetricMixedAndMissing(t *testing.T) {
	const east, north = 513456.0, 4203627.0
	var surface, plane []SurfacePoint
	for j, y := range []float64{-50, -25, 0, 25, 50} {
		for i, x := range []float64{-40, -20, 0, 20, 40} {
			if (i == 0 && j == 0) || (i == 3 && j == 4) {
				continue
			}
			linear := 1200 + .4*x - .14*y
			surface = append(surface, SurfacePoint{east + x, north + y, linear + .003*x*x + .004*x*y - .001*y*y})
			plane = append(plane, SurfacePoint{east + x, north + y, linear})
		}
	}
	surface = append(surface, SurfacePoint{east + 5, north - 10, math.NaN()})
	c, ok := FitCurvature(surface, east, north)
	if !ok || c.Count != 23 {
		t.Fatalf("expected valid 23-point sparse fit, got %+v %v", c, ok)
	}
	const tol = 1e-12
	eigenDelta := math.Sqrt(0.004*0.004 + 0.004*0.004)
	for _, v := range [][2]float64{{c.DX, .4}, {c.DY, -.14}, {c.DXX, .006}, {c.DXY, .004}, {c.DYY, -.002}, {c.Maximum, .002 + eigenDelta}, {c.Minimum, .002 - eigenDelta}} {
		if math.Abs(v[0]-v[1]) > tol {
			t.Fatalf("metric Hessian mismatch: got %.12g, expected %.12g; %+v", v[0], v[1], c)
		}
	}
	tilt, ok := FitCurvature(plane, east, north)
	if !ok || math.Abs(tilt.Maximum) > tol || math.Abs(tilt.Minimum) > tol {
		t.Fatalf("planar tilted horizon produced nonzero curvature: %+v", tilt)
	}
	// Curvature is not available on the map edge or on collinear data.
	if _, ok := FitCurvature(surface, east-40, north); ok {
		t.Fatal("a one-sided edge quietly extrapolated")
	}
	var line []SurfacePoint
	for _, x := range []float64{-40, -20, 0, 20, 80} {
		line = append(line, SurfacePoint{east + x, north, 810 + .3*x - .0001*x*x})
	}
	if _, ok := FitCurvature(line, east, north); ok {
		t.Fatal("a single line returned two principal components")
	}
	d, ok := FitCurvature1D(line, east)
	if !ok || math.Abs(d.DXX-(-.0002)) > tol || math.Abs(d.DX-.3) > tol || !math.IsNaN(d.Minimum) {
		t.Fatalf("wrong directional fit: %+v", d)
	}
	line = append(line, SurfacePoint{east, north, 811})
	if _, ok := FitCurvature1D(line, east); ok {
		t.Fatal("ambiguous geometry participated in a fit")
	}
	t.Logf("Horizon Hessian over 20 m × 25 m: Dxx=%.9g, Dxy=%.9g, Dyy=%.9g, signed eigenvalues %.9g / %.9g ms/m²", c.DXX, c.DXY, c.DYY, c.Maximum, c.Minimum)
}

func TestSignedWindowMeanAbsoluteAndEnergyKeepTrueZero(t *testing.T) {
	x := Trace{Values: []float64{-3, 0, 123, 4, -8}, Valid: []bool{true, true, false, true, true}, OriginUS: 800000, IntervalUS: 2000}
	gate := Gate{TopMS: 800, BottomMS: 808, HasTop: true, HasBottom: true}
	for _, tc := range []struct {
		kind Kind
		want float64
	}{{MeanAbsolute, 3.75}, {Energy, 22.25}} {
		y := result(t, x, Params{Kind: tc.kind, Mode: Between}, 1, 3, gate)
		if !y.Valid[0] || math.Abs(y.Values[0]-tc.want) > 1e-13 || y.Windows[0].Count != 4 {
			t.Fatalf("%s wrong mean or zero/mask count: %+v", tc.kind, y)
		}
		y = result(t, x, Params{Kind: tc.kind, Mode: Sliding, WindowMS: 6}, 2, 3, Gate{})
		want := 6.0
		if tc.kind == Energy {
			want = 40
		}
		if y.Valid[0] || !y.Valid[1] || math.Abs(y.Values[1]-want) > 1e-13 || y.Windows[1].Count != 2 {
			t.Fatalf("%s sliding result was %+v", tc.kind, y)
		}
	}
	strong := Trace{Values: []float64{math.MaxFloat64, math.MaxFloat64}, OriginUS: 800000, IntervalUS: 2000}
	m := result(t, strong, Params{Kind: MeanAbsolute, Mode: Sliding, WindowMS: 4}, 1, 1, Gate{})
	if !m.Valid[0] || m.Values[0] != math.MaxFloat64 {
		t.Fatal("finite mean magnitude overflowed")
	}
	if _, err := Compute(context.Background(), strong, Params{Kind: Energy, Mode: Sliding, WindowMS: 4}, 1, 1, Gate{}); err == nil {
		t.Fatal("unrepresentable physical mean square did not fail")
	}
}

func testReflectorTrace(x, y, t0, peak, amp float64) NeighborTrace {
	tr := Trace{Values: make([]float64, 72), OriginUS: int64(t0 * 1000), IntervalUS: 2000}
	for i := range tr.Values {
		d := (t0 + 2*float64(i) - peak) / 6
		tr.Values[i] = amp * (1 - 2*d*d) * math.Exp(-d*d)
	}
	return NeighborTrace{Offset: x, OffsetY: y, Trace: tr}
}

func TestDipGuidedSemblanceUsesAbsoluteTimeAndOffsets(t *testing.T) {
	var line []NeighborTrace
	for i, x := range []float64{-20, -10, 0, 10, 20} {
		line = append(line, testReflectorTrace(x, 0, 794+2*float64(i), 842+.2*x, -3))
	}
	spec := ReflectionSpec{CenterMS: 842, WindowMS: 26, MaxDip: .5, Step: .1, MinConfidence: .7, MinTraces: 4, MinValid: 8, Align: true, AlignRadiusMS: 6}
	r, err := FitReflection(context.Background(), line, spec)
	if err != nil || !r.Valid || math.Abs(r.Dip-.2) > 1e-12 || r.DipY != 0 || math.Abs(r.Semblance-1) > 1e-12 || r.Count != 5 || r.SampleCount != 13 || len(r.Aligned) != 5 {
		t.Fatalf("absolute origins or dip-guided semblance mismatch: %+v %v", r, err)
	}
	var pts []SurfacePoint
	for _, p := range r.Aligned {
		if math.Abs(p.TimeMS-(842+.2*p.X)) > 1e-12 || math.Abs(p.Amplitude-(-3)) > 1e-12 {
			t.Fatalf("tilted constant signed amplitude must align at physical event, got %+v", p)
		}
		pts = append(pts, SurfacePoint{X: p.X, Z: p.Amplitude})
	}
	d, ok := FitCurvature1D(pts, 0)
	if !ok || math.Abs(d.DXX) > 1e-12 {
		t.Fatalf("event timing was misinterpreted as amplitude curvature: %+v", d)
	}
	unguided := spec
	unguided.MaxDip = 0
	unguided.Step = 0
	unguided.MinConfidence = 0
	unguided.Align = false
	u, err := FitReflection(context.Background(), line, unguided)
	if err != nil || !u.Valid || u.Semblance >= .75 {
		t.Fatalf("unaligned similarity should be lower: %+v %v", u, err)
	}
	t.Logf("Nonzero and different per-trace origins, known +0.2 ms/m: estimated %.9g, semblance guided %.9g vs no guide %.9g", r.Dip, r.Semblance, u.Semblance)
}

func TestVolumeReflectorCurvatureSeparatesTimingAndAmplitude(t *testing.T) {
	for _, tc := range []struct {
		name           string
		curveT, curveA bool
	}{
		{"tilted plane with constant amplitude", false, false},
		{"curved time surface with constant amplitude", true, false},
		{"tilted plane with quadratic signed amplitude", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var traces []NeighborTrace
			for j, y := range []float64{-30, 0, 30} {
				for i, x := range []float64{-20, 0, 20} {
					if i == 0 && j == 0 {
						continue // one true hole, no extra zero-valued trace
					}
					at, amp := 842+.2*x-2.0/15*y, -5.0
					if tc.curveT {
						at += .005*x*x - (1.0/450)*y*y + x*y/300
					}
					if tc.curveA {
						amp += .001*x*x - .0008*y*y + .0012*x*y
					}
					traces = append(traces, testReflectorTrace(x, y, 796+2*float64(i+j), at, amp))
				}
			}
			spec := ReflectionSpec{CenterMS: 842, WindowMS: 26, MaxDip: .5, Step: .1,
				MinConfidence: .45, MinTraces: 6, MinValid: 8, TwoDimensional: true, Align: true, AlignRadiusMS: 10}
			r, err := FitReflection(context.Background(), traces, spec)
			if err != nil || !r.Valid || len(r.Aligned) != 8 {
				t.Fatalf("event alignment %+v: %v", r, err)
			}
			var timing, amplitude []SurfacePoint
			for _, p := range r.Aligned {
				timing = append(timing, SurfacePoint{p.X, p.Y, p.TimeMS})
				amplitude = append(amplitude, SurfacePoint{p.X, p.Y, p.Amplitude})
			}
			for i, a := range [][]SurfacePoint{timing, amplitude} {
				expected := [2]float64{}
				switch {
				case i == 0 && tc.curveT:
					expected = [2]float64{.0107321228, -.00517656726}
				case i == 1 && tc.curveA:
					expected = [2]float64{.00236333077, -.00196333077}
				}
				c, ok := FitCurvature(a, 0, 0)
				if !ok || math.Abs(c.Maximum-expected[0]) > 1e-9 || math.Abs(c.Minimum-expected[1]) > 1e-9 {
					t.Fatalf("surface %d eigenvalues %+.10f / %+.10f, want %v", i, c.Maximum, c.Minimum, expected)
				}
				t.Logf("surface %d max=%+.10g min=%+.10g", i, c.Maximum, c.Minimum)
			}
		})
	}
}

func TestVolumeStructuralAndSignedAmplitudeCurvatureFollowSamePhase(t *testing.T) {
	velocitySurface := func(x, y float64) float64 {
		return 842 + .2*x - .13333333333333333*y + .005*x*x - (1.0/450)*y*y + (1.0/300)*x*y
	}
	amplitudeSurface := func(x, y float64) float64 { return -4 + .03*x - .02*y + .001*x*x - .0008*y*y + .0012*x*y }
	var plane []NeighborTrace
	for j, y := range []float64{-30, 0, 30} {
		for i, x := range []float64{-20, 0, 20} {
			if i == 0 && j == 0 {
				continue
			}
			plane = append(plane, testReflectorTrace(x, y, 796+2*float64(i+j), velocitySurface(x, y), amplitudeSurface(x, y)))
		}
	}
	spec := ReflectionSpec{CenterMS: 842, WindowMS: 26, MaxDip: .5, Step: .1, MinConfidence: .45, MinTraces: 6, MinValid: 8, TwoDimensional: true, Align: true, AlignRadiusMS: 10}
	r, err := FitReflection(context.Background(), plane, spec)
	if err != nil || !r.Valid || len(r.Aligned) != 8 {
		t.Fatalf("incomplete 3D event alignment or missing trace filled: %+v %v", r, err)
	}
	var maxTimeError, maxAmpError float64
	var tPts, aPts []SurfacePoint
	for _, p := range r.Aligned {
		maxTimeError = max(maxTimeError, math.Abs(p.TimeMS-velocitySurface(p.X, p.Y)))
		maxAmpError = max(maxAmpError, math.Abs(p.Amplitude-amplitudeSurface(p.X, p.Y)))
		tPts = append(tPts, SurfacePoint{p.X, p.Y, p.TimeMS})
		aPts = append(aPts, SurfacePoint{p.X, p.Y, p.Amplitude})
	}
	if maxTimeError > .10 || maxAmpError > .15 {
		t.Fatalf("same-phase alignment error time=%gms amplitude=%g, %+v", maxTimeError, maxAmpError, r)
	}
	for _, q := range []struct {
		name            string
		pts             []SurfacePoint
		xx, xy, yy, tol float64
	}{{"time", tPts, .01, 1.0 / 300, -1.0 / 225, .0004}, {"signed amplitude", aPts, .002, .0012, -.0016, .0004}} {
		c, ok := FitCurvature(q.pts, 0, 0)
		avg := (q.xx + q.yy) / 2
		dev := math.Sqrt((q.xx-q.yy)*(q.xx-q.yy)/4 + q.xy*q.xy)
		if !ok || math.Abs(c.Maximum-(avg+dev)) > q.tol || math.Abs(c.Minimum-(avg-dev)) > q.tol || math.Abs(c.DXY-q.xy) > q.tol {
			t.Fatalf("%s dip-following Hessian or eigenvalues wrong: %+v, wanted %.9g / %.9g", q.name, c, avg+dev, avg-dev)
		}
		t.Logf("3D curved %s signed eigenvalues %.9g / %.9g, analytic %.9g / %.9g, event time max %.6g ms / amplitude max %.6g", q.name, c.Maximum, c.Minimum, avg+dev, avg-dev, maxTimeError, maxAmpError)
	}
}

func TestReflectionRejectedWhenTimeGeometryOrConfidenceUnavailable(t *testing.T) {
	x := Trace{Values: []float64{1, 0, 99, 3}, Valid: []bool{true, true, false, true}, OriginUS: 800000, IntervalUS: 2000}
	if v, ok := InterpolateAtMS(x, 802); !ok || v != 0 {
		t.Fatal("real zero did not remain valid")
	}
	for _, tms := range []float64{799, 803, 804, 805, 807} {
		if _, ok := InterpolateAtMS(x, tms); ok {
			t.Fatalf("missing or extrapolated sample at %g ms", tms)
		}
	}
	var collinear []NeighborTrace
	for _, i := range []float64{-2, -1, 0, 1, 2} {
		collinear = append(collinear, testReflectorTrace(i, 2*i, 800, 842+2*i, 1+i*.3))
	}
	spec := ReflectionSpec{CenterMS: 842, WindowMS: 26, MaxDip: 4, Step: 1, MinConfidence: .5, MinTraces: 3, TwoDimensional: true}
	if r, err := FitReflection(context.Background(), collinear, spec); err != nil || r.Valid {
		t.Fatalf("unidentifiable plane got %+v %v", r, err)
	}
	for i := range collinear {
		collinear[i].OffsetY = 0
	}
	spec.TwoDimensional = false
	spec.MinConfidence = .995
	if r, err := FitReflection(context.Background(), collinear, spec); err != nil || r.Valid || r.Count != 5 || !(r.Semblance > 0 && r.Semblance < .995) {
		t.Fatalf("below-confidence coherent energy ratio got %+v %v", r, err)
	}
	spec.MinConfidence = .5
	for i := range collinear {
		for j := range collinear[i].Trace.Values {
			collinear[i].Trace.Values[j] = 2
		}
	}
	if r, err := FitReflection(context.Background(), collinear, spec); err != nil || r.Valid {
		t.Fatalf("constant record has no event dip: %+v %v", r, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if r, err := FitReflection(ctx, collinear, spec); !errors.Is(err, context.Canceled) || r.Valid {
		t.Fatalf("canceled fit returned %+v %v", r, err)
	}
}

func BenchmarkSpatialReflection(b *testing.B) {
	var plane []NeighborTrace
	for j, y := range []float64{-30, 0, 30} {
		for i, x := range []float64{-20, 0, 20} {
			peak := 842 + .2*x - .1333333333333*y + .005*x*x - y*y/450 + x*y/300
			plane = append(plane, testReflectorTrace(x, y, 796+2*float64(i+j), peak, -3))
		}
	}
	for _, align := range []bool{false, true} {
		name := "dip-semblance"
		if align {
			name = "dip-and-event-alignment"
		}
		b.Run(name, func(b *testing.B) {
			spec := ReflectionSpec{CenterMS: 842, WindowMS: 24, MaxDip: .3, Step: .1, MinConfidence: .35, MinTraces: 6, MinValid: 6,
				TwoDimensional: true, Align: align, AlignRadiusMS: 8}
			ctx := context.Background()
			b.ReportAllocs()
			for range b.N {
				if r, err := FitReflection(ctx, plane, spec); err != nil || !r.Valid {
					b.Fatalf("test reflection unavailable: %+v %v", r, err)
				}
			}
		})
	}
}
