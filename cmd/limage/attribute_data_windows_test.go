//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/attribute"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/testsegy"
)

func attributeDataSourceFixture(t testing.TB, path string, count int, loc []attributeLocation, origin int, value func(attributeLocation, int) float32) attributeSourceChoice {
	t.Helper()
	options := testsegy.Options{Rows: 1, Cols: len(loc), Samples: count, SampleIntervalUS: 2000}
	for _, p := range loc {
		options.TraceHeaders = append(options.TraceHeaders, testsegy.TraceHeader{Inline: p.IL, Crossline: p.XL,
			SampleCount: count, SampleIntervalUS: 2000, DelayMS: origin})
	}
	options.SampleValue = func(trace, sample int) float32 { return value(loc[trace], origin+sample*2) }
	if err := testsegy.Write(path, options); err != nil {
		t.Fatal(err)
	}
	f, err := segy.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	id, err := f.SourceFileInfo()
	if err != nil {
		t.Fatal(err)
	}
	g, _, err := f.BuildPoststackSectionGeometryIndexContextProgress(context.Background(), 189, 193, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	return attributeSourceChoice{Label: filepath.Base(path), Path: path, Dataset: attributeDatasetPath(path),
		mapBytes: compareHeaderMapping{189, 193}, source: compareExportSource{path: path, identity: id, geometry: g,
			physical: [3]int64{0, int64(len(loc) - 1), 1}, dt: 2000, samples: count}}
}

func TestAttributeWindowsPhysicalReadbackAndComparison(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	loc := []attributeLocation{{1870, 184}, {1870, 225}, {1870, 901}}
	otherOrder := []attributeLocation{{1870, 901}, {1870, 184}, {1870, 225}}
	input := func(p attributeLocation, ms int) float32 {
		switch p.XL {
		case 225:
			return 0 // recorded live zero, not a missing trace
		case 901:
			if ms == 1090 {
				return float32(math.NaN())
			}
			return -20
		default:
			return float32(2 * math.Sin(2*math.Pi*25*float64(ms)/1000))
		}
	}
	a := attributeDataSourceFixture(t, filepath.Join(dir, "a.sgy"), 1000, loc, 800, input)
	for _, factor := range []float32{1, .5} {
		for _, spec := range []attribute.Params{
			{Kind: attribute.RMS, Mode: attribute.Sliding, WindowMS: 40}, {Kind: attribute.Envelope, Mode: attribute.Volume},
			{Kind: attribute.MeanAbsolute, Mode: attribute.Sliding, WindowMS: 40}, {Kind: attribute.Energy, Mode: attribute.Sliding, WindowMS: 40},
		} {
			// RMS deliberately exercises distinct recording origins. For the
			// envelope comparison use identical finite-segment support so the
			// mirrored boundary condition is the same in A and B.
			bOrigin := 800
			if spec.Mode == attribute.Sliding {
				bOrigin = 804
			}
			b := attributeDataSourceFixture(t, filepath.Join(dir, fmt.Sprintf("b-%g-%s.sgy", factor, spec.Kind)), 1000, otherOrder, bOrigin,
				func(p attributeLocation, ms int) float32 { return factor * input(p, ms) })
			q := attributeRequest{Scope: attributeVisible, Line: 1870, Bounds: [4]float64{184, 901, 900_000, 1_200_000},
				Sources: [2]attributeSourceChoice{a, b}, Paired: true, CanCompare: true, Spec: spec}
			r, err := computeAttributeResult(ctx, q)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s factor=%g: 2 × %d traces × %d selected samples, compute=%s", spec.Kind, factor, len(loc), len(r.Rows[0][0].Values), r.Elapsed)
			pa, pb := r.rowAt(0, loc[0]), r.rowAt(1, loc[0])
			if r.rowAt(1, attributeLocation{1870, 191}) != nil || pa == nil || pb == nil || pa.Trace != 0 || pb.Trace != 1 || pa.First != 50 || pb.First != (900-bOrigin)/2 {
				t.Fatalf("geometry/crop association lost: A=%+v B=%+v", pa, pb)
			}
			_, av, aw, _, aok := pa.sampleAt(1_100_000)
			_, bv, bw, _, bok := pb.sampleAt(1_100_000)
			want, waveformTolerance := 2.0, 0.04 // mirrored finite-record envelope, inside the record
			scale := float64(factor)
			if spec.Mode == attribute.Sliding {
				waveformTolerance = 1e-6
				switch spec.Kind {
				case attribute.RMS:
					want = math.Sqrt2
				case attribute.MeanAbsolute:
					// The exact sum is twice one positive half-cycle. Each
					// sample is amplitude 2 times a sin(k*pi/10) term.
					want = math.Cos(math.Pi/20) / (5 * math.Sin(math.Pi/20))
				case attribute.Energy:
					want, scale = 2, scale*scale
				}
				if aw.TopMS != 1080 || aw.BottomMS != 1118 || aw.Count != 20 || bw.TopMS != aw.TopMS || bw.BottomMS != aw.BottomMS || bw.Count != 20 {
					t.Fatalf("common discrete 20-sample aperture incorrect: %+v / %+v", aw, bw)
				}
			}
			delta, dok := r.differenceAt(loc[0], 1_100_000)
			if !aok || !bok || !dok || math.Abs(av-want) > waveformTolerance || math.Abs(bv-scale*av) > 1e-6 || math.Abs(delta-(1-scale)*av) > 1e-6 {
				t.Fatalf("%s @1100 ms A=%g B=%g A−B=%g; want amplitudes proportional to %.9f (compatible=%s)", spec.Kind, av, bv, delta, want, r.DeltaReason)
			}
			_, zero, _, zeroInput, zeroOK := r.rowAt(0, loc[1]).sampleAt(1_100_000)
			_, _, _, early, _ := pa.sampleAt(899_999)
			if !zeroInput || !zeroOK || zero != 0 || early {
				t.Fatal("zero trace or out-of-coverage sample was incorrectly classified")
			}
			if factor != .5 || spec.Kind != attribute.Envelope {
				continue
			}
			path := filepath.Join(dir, r.DefaultFilename(1))
			if err := exportAttributeResult(ctx, path, r, 1); err != nil {
				t.Fatal(err)
			}
			f, err := segy.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if f.Info.TraceCount != 3 || f.Info.SamplesPerTrace != 151 || f.Info.SampleIntervalUS != 2000 {
				t.Fatalf("attribute SEG-Y dimensions differ from crop: %+v", f.Info)
			}
			for i, p := range loc {
				hdr, err := f.ReadTraceHeader(int64(i))
				values, err2 := f.ReadTraceWindow(int64(i), 0, 150)
				if err != nil || err2 != nil || hdr.Inline != p.IL || hdr.Crossline != p.XL || hdr.DelayMS != 900 {
					t.Fatalf("SEG-Y row %d lost physical geometry or time: %+v (%v; %v)", i, hdr, err, err2)
				}
				if i == 0 && (math.Abs(values[0]-1) > .08 || math.Abs(values[150]-1) > .08 || values[0] != float64(float32(pb.Values[0])) || values[150] != float64(float32(pb.Values[150]))) {
					t.Fatalf("first/last envelope sample re-read: %g, %g", values[0], values[150])
				}
				if i == 1 && values[100] != 0 || i == 2 && !math.IsNaN(values[95]) {
					t.Fatalf("SEG-Y row %d lost valid zero or missing value mask: zero=%g missing=%g", i, values[100], values[95])
				}
			}
		}
	}
}

func TestAttributeWindowsPairedRequiresACommonFiniteWindow(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	loc := []attributeLocation{{701, 100}, {701, 105}}
	a := attributeDataSourceFixture(t, filepath.Join(base, "a.sgy"), 40, loc, 800, func(p attributeLocation, _ int) float32 {
		if p == loc[0] {
			return 0 // valid zero must not become missing in difference eligibility
		}
		return float32(math.NaN())
	})
	b := attributeDataSourceFixture(t, filepath.Join(base, "b.sgy"), 40, loc, 804, func(p attributeLocation, _ int) float32 {
		if p == loc[1] {
			return 0
		}
		return float32(math.NaN())
	})
	q := attributeRequest{Scope: attributeCurrentLine, Line: 701, Sources: [2]attributeSourceChoice{a, b}, Paired: true, CanCompare: true,
		Spec: attribute.Params{Kind: attribute.Energy, Mode: attribute.Sliding, WindowMS: 8, MinValid: 4}}
	r, err := computeAttributeResult(ctx, q)
	if err != nil || r.DeltaReason == "" {
		t.Fatalf("overlapping trace clocks with disjoint valid positions must not enable the delta: %+v (%v)", r, err)
	}
	q.Sources[1] = a
	r, err = computeAttributeResult(ctx, q)
	if err != nil || r.DeltaReason != "" {
		t.Fatalf("valid matching zero is eligible for comparison: %+v (%v)", r, err)
	}
	if delta, ok := r.differenceAt(loc[0], 820_000); !ok || delta != 0 {
		t.Fatalf("valid zero energy difference=%g, %v", delta, ok)
	}
}

func TestAttributeWindowsSurfaceGatesAndCSVReadback(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	loc := []attributeLocation{{1870, 184}, {1870, 225}, {1870, 901}, {1871, 184}, {1871, 225}, {1871, 901}}
	ref := map[attributeLocation]float64{loc[0]: 820, loc[1]: 826, loc[2]: 832, loc[3]: 838, loc[4]: 901, loc[5]: 850}
	a := attributeDataSourceFixture(t, filepath.Join(dir, "dipping.sgy"), 40, loc, 800, func(p attributeLocation, ms int) float32 {
		if ms == int(ref[p]) {
			return 6
		}
		if ms == int(ref[p])+4 {
			return 2
		}
		return 0
	})
	refTimes, bottomTimes := map[attributeLocation]float64{}, map[attributeLocation]float64{}
	for p, ms := range ref {
		refTimes[p], bottomTimes[p] = ms*1000, (ms+4)*1000
	}
	delete(refTimes, loc[5])                       // genuinely missing interpretation
	bottomTimes[loc[3]] = refTimes[loc[3]] - 2_000 // top/bottom crossing on a real trace
	q := attributeRequest{Scope: attributeWholeVolume, Line: 1870, Sources: [2]attributeSourceChoice{a},
		Spec:   attribute.Params{Kind: attribute.RMS, Mode: attribute.Along, TopOffsetMS: 2, BottomOffsetMS: 6, MinValid: 3},
		Layers: [2]*attributeLayer{{Name: "top", Version: "fixture-top-v1", Dataset: a.Dataset, TimesUS: refTimes}}}
	r, err := computeAttributeResult(ctx, q)
	if err != nil || !r.IsMap {
		t.Fatalf("guided map unavailable: %v", err)
	}
	path := filepath.Join(dir, r.DefaultFilename(0))
	if err := exportAttributeResult(ctx, path, r, 0); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	records, err := csv.NewReader(f).ReadAll()
	if err != nil || len(records) != len(loc)+1 {
		t.Fatalf("guided CSV rows missing: %v / %d", err, len(records))
	}
	for i := 0; i < 4; i++ {
		p := loc[i]
		row := r.rowAt(0, p)
		csvRow := records[i+1]
		read, err := strconv.ParseFloat(csvRow[8], 64)
		// For each dipping trace the requested +2..+6 ms window contains
		// precisely [0, 2, 0]; the strong reflection is outside the gate.
		want := math.Sqrt(4.0 / 3)
		if err != nil || math.Abs(read-want) > 1e-12 || math.Abs(row.Statistic-want) > 1e-12 || row.Window.Count != 3 ||
			row.Window.TopMS != ref[p]+2 || row.Window.BottomMS != ref[p]+6 || csvRow[7] != "3" || csvRow[15] != "fixture-top-v1" {
			t.Fatalf("%+v: RMS/window mismatch: %g, window=%+v csv=%v", p, row.Statistic, row.Window, csvRow)
		}
		if sample, _, _, ok, _ := row.sampleAt(int64((ref[p] + 4) * 1000)); !ok || sample != 2 {
			t.Fatalf("%+v: map pick doesn't resolve real weak reflection: %g (%v)", p, sample, ok)
		}
	}
	if r.rowAt(0, loc[4]).StatisticValid || r.rowAt(0, loc[5]).StatisticValid || records[5][8] != "" || records[6][8] != "" {
		t.Fatal("out-of-coverage or missing horizon exported as a valid number")
	}
	projected, err := loadAttributeMapLine(ctx, r, 0, 1871)
	if err != nil || len(projected) != 3 {
		t.Fatalf("map could not navigate to the actual source line: %v / %d", err, len(projected))
	}
	projectedRow := projected[loc[3]]
	strong, _, _, strongOK, _ := projectedRow.sampleAt(int64(ref[loc[3]] * 1000))
	if !strongOK || strong != 6 || projectedRow.Window != r.rowAt(0, loc[3]).Window || projectedRow.Statistic != r.rowAt(0, loc[3]).Statistic {
		t.Fatal("navigation lost the outside-gate source waveform or recomputed the attribute")
	}
	q.Spec = attribute.Params{Kind: attribute.Maximum, Mode: attribute.Between}
	q.Layers[1] = &attributeLayer{Name: "bottom", Version: "fixture-bottom-v1", Dataset: a.Dataset, TimesUS: bottomTimes}
	btwn, err := computeAttributeResult(ctx, q)
	if err != nil || !btwn.rowAt(0, loc[0]).StatisticValid || btwn.rowAt(0, loc[0]).Statistic != 6 || btwn.rowAt(0, loc[3]).StatisticValid {
		t.Fatalf("between surfaces ignored valid statistic or inverted window: %v", err)
	}
	if err := exportAttributeResult(ctx, path, r, 0); err == nil {
		t.Fatal("second export unexpectedly overwrote CSV")
	}
	t.Logf("guided map: %d traces, independently verified 4 windows, pick at weak arrival, CSV rows=%d, processing=%s", len(loc), len(records)-1, r.Elapsed)
}

func TestAttributeWindowsExportFormatKeepsMasksAndFiniteValues(t *testing.T) {
	for _, sample := range []struct {
		name       string
		input      int
		values     []float64
		wantFormat segy.ExportSampleFormat
	}{
		{"IBM preserved", 1, []float64{0, 0.125, 2.75}, segy.ExportFormatIBM32},
		{"IBM with mask", 1, []float64{0, 0.125, math.NaN()}, segy.ExportFormatIEEE32},
		{"integer source", 2, []float64{0, 0.125, math.NaN()}, segy.ExportFormatIEEE32},
		{"precision floor", 5, []float64{0, 1e-180}, segy.ExportFormatIEEE64},
		{"range and missing", 1, []float64{0, 1e50, math.NaN()}, segy.ExportFormatIEEE64},
	} {
		t.Run(sample.name, func(t *testing.T) {
			got, err := attributeOutputFormat(context.Background(), sample.input, 1, func(int) ([]float64, error) { return sample.values, nil })
			if err != nil || got != sample.wantFormat {
				t.Fatalf("got format %d (%v), want %d", got, err, sample.wantFormat)
			}
		})
	}
}

func TestAttributeWindowsSourceIdentityAndCancellation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.sgy")
	s := attributeDataSourceFixture(t, path, 24, []attributeLocation{{1870, 10}, {1870, 20}, {1870, 30}}, 800,
		func(p attributeLocation, ms int) float32 { return float32(ms - int(p.XL)) })
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	q := attributeRequest{Spec: attribute.Params{Kind: attribute.RMS, Mode: attribute.Sliding, WindowMS: 6}, Scope: attributeCurrentLine, Line: 1870,
		Sources: [2]attributeSourceChoice{s}}
	cc, cancel := context.WithCancel(context.Background())
	cancel()
	if r, err := computeAttributeResult(cc, q); err == nil || r != nil {
		t.Fatal("cancelled work unexpectedly returned a result")
	}
	r, err := computeAttributeResult(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if err := exportAttributeResult(context.Background(), path, r, 0); err == nil {
		t.Fatal("attribute export may not replace its input")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
		t.Fatal("attribute processing or export changed the input bytes")
	}
	newTime := s.source.identity.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(path, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "stale.sgy")
	if err := exportAttributeResult(context.Background(), out, r, 0); err == nil {
		t.Fatal("changed source context unexpectedly allowed re-export")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("stale output found after a rejected export: %v", err)
	}
}

func BenchmarkAttributeWindowsPreviewAndCachedPick(b *testing.B) {
	ctx := context.Background()
	loc := make([]attributeLocation, 101)
	for i := range loc {
		loc[i] = attributeLocation{1870, 184 + int32(i)}
	}
	s := attributeDataSourceFixture(b, filepath.Join(b.TempDir(), "bench.sgy"), 2001, loc, 800,
		func(p attributeLocation, ms int) float32 {
			return float32(2 * math.Sin(2*math.Pi*25*float64(ms)/1000+float64(p.XL)*.01))
		})
	q := attributeRequest{Scope: attributeVisible, Line: 1870, Bounds: [4]float64{184, 284, 1_000_000, 1_400_000},
		Sources: [2]attributeSourceChoice{s}, Spec: attribute.Params{Kind: attribute.RMS, Mode: attribute.Sliding, WindowMS: 20}}
	b.Run("PreviewRMS101x201Context2001", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if _, err := computeAttributeResult(ctx, q); err != nil {
				b.Fatal(err)
			}
		}
	})
	r, err := computeAttributeResult(ctx, q)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("CachedPick", func(b *testing.B) {
		b.ReportAllocs()
		for i := range b.N {
			row := r.rowAt(0, loc[i%len(loc)])
			if _, _, _, _, ok := row.sampleAt(1_200_000); !ok {
				b.Fatal("cached pick is missing")
			}
		}
	})
}
