//go:build windows

package main

import (
	"context"
	"encoding/binary"
	"encoding/csv"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/attribute"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/testsegy"
)

func attributeSpatialWireFixture(t testing.TB, path string, rows, cols int, coords bool, value func(x, y, ms int) float32) attributeSourceChoice {
	t.Helper()
	const samples = 121
	o := testsegy.Options{Rows: rows, Cols: cols, Samples: samples, SampleIntervalUS: 2000}
	for i := range rows {
		for j := range cols {
			o.TraceHeaders = append(o.TraceHeaders, testsegy.TraceHeader{Inline: 700 + int32(i)*2, Crossline: 100 + int32(j)*5,
				SampleCount: samples, SampleIntervalUS: 2000, DelayMS: 800 + 2*((i+j)%3), Scalar: -10, Units: 1})
		}
	}
	o.SampleValue = func(tr, k int) float32 { return value(tr%cols, tr/cols, o.TraceHeaders[tr].DelayMS+k*2) }
	if err := testsegy.Write(path, o); err != nil {
		t.Fatal(err)
	}
	if coords {
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteAt([]byte{0, 1}, 3254); err != nil { // SEG-Y measurement system metres
			_ = f.Close()
			t.Fatal(err)
		}
		for i := range rows * cols {
			var xy [8]byte
			binary.BigEndian.PutUint32(xy[:4], uint32(10000+200*(i%cols))) // −10 scalar → 20 m spacing
			binary.BigEndian.PutUint32(xy[4:], uint32(20000+200*(i/cols)))
			if _, err := f.WriteAt(xy[:], int64(3600+i*(240+samples*4)+180)); err != nil {
				_ = f.Close()
				t.Fatal(err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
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
	return attributeSourceChoice{Label: filepath.Base(path), Path: path, Dataset: attributeDatasetPath(path), mapBytes: compareHeaderMapping{189, 193},
		source: compareExportSource{path: path, identity: id, geometry: g, physical: [3]int64{0, int64(rows*cols - 1), 1}, dt: 2000, samples: samples}}
}

func attributeSpatialWireWave(dt int) float64 {
	z := float64(dt) * .14
	return (1 - 2*z*z) * math.Exp(-z*z)
}

func TestAttributeWindowsSpatialPreviewUsesHaloAndAbsoluteTime(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	// The 3D slope plane has +4 ms/XL step and −2 ms/IL step. Physical
	// trace origins cycle by two samples and therefore cannot be used as a
	// shortcut for physical times. Preview retains only one voxel center.
	source := attributeSpatialWireFixture(t, filepath.Join(base, "plane.sgy"), 5, 5, false, func(x, y, ms int) float32 {
		center := 900 + 4*(x-2) - 2*(y-2)
		return float32(attributeSpatialWireWave(ms - center))
	})
	q := attributeRequest{Scope: attributeVisible, Mode: 0, Line: 704, Bounds: [4]float64{110, 110, 900_000, 900_000},
		Sources: [2]attributeSourceChoice{source}, Spec: attribute.Params{Kind: attribute.Dip, Mode: attribute.Volume, WindowMS: 20,
			NeighborhoodRadius: 1, MaxDip: 6, DipStep: 2, MinConfidence: .95, MinTraces: 7}}
	r, err := computeAttributeResult(ctx, q)
	if err != nil || len(r.Rows[0]) != 1 {
		t.Fatalf("one-voxel preview failed: %+v (%v)", r, err)
	}
	row := r.rowAt(0, attributeLocation{704, 110})
	if row == nil || !row.Valid[0] || math.Abs(row.Values[0]-4) > .1 || row.SpatialCount[0] != 9 || row.Confidence[0] < .99999 || r.Unit != "ms/网格步" {
		t.Fatalf("incomplete 3D halo/physical time alignment: %+v %s %q", row, r.Unit, r.SpacingDescription)
	}
	q.Spec.Kind = attribute.Semblance
	semb, err := computeAttributeResult(ctx, q)
	if err != nil || !semb.Rows[0][0].Valid[0] || math.Abs(semb.Rows[0][0].Values[0]-1) > 1e-10 {
		t.Fatalf("dip-guided coherence did not align physical event: %+v / %v", semb, err)
	}
	path := filepath.Join(base, r.DefaultFilename(0))
	if err := exportAttributeResult(ctx, path, r, 0); err != nil {
		t.Fatal(err)
	}
	f, err := segy.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h, eh := f.ReadTraceHeader(0)
	v, ev := f.ReadSample(0, 0)
	if eh != nil || ev != nil || h.Inline != 704 || h.Crossline != 110 || h.DelayMS != 900 || f.Info.SamplesPerTrace != 1 || v != 4 {
		t.Fatalf("spatial volume export wrong sample: %+v %.9g (%v / %v)", h, v, eh, ev)
	}
	t.Logf("one voxel 5×5×121 survey: dip=%g ms/step, confidence=%g, actual neighboring traces=%d, output time=900 ms", v, row.Confidence[0], row.SpatialCount[0])
}

func TestAttributeWindowsSpatialCurvatureUsesSignedHessianAndMeasuredXY(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	// In grid steps the signed time Hessian is diag(+4, −8). Each actual
	// bin spacing is 20 m, so expected physical eigenvalues are +.01/−.02.
	timeAt := func(x, y int) int { return 900 + 2*(x-2)*(x-2) - 4*(y-2)*(y-2) }
	ampAt := func(x, y int) float64 { return 20 + 2*float64((x-2)*(x-2)) - 1.5*float64((y-2)*(y-2)) }
	source := attributeSpatialWireFixture(t, filepath.Join(dir, "measured.sgy"), 5, 5, true, func(x, y, ms int) float32 {
		return float32(ampAt(x, y) * attributeSpatialWireWave(ms-timeAt(x, y)))
	})
	layer := &attributeLayer{Name: "curved reference", Version: "curved-v1", Dataset: source.Dataset, TimesUS: make(map[attributeLocation]float64)}
	for i := range 5 {
		for j := range 5 {
			layer.TimesUS[attributeLocation{700 + int32(i)*2, 100 + int32(j)*5}] = float64(timeAt(j, i)) * 1000
		}
	}
	q := attributeRequest{Scope: attributeWholeVolume, Mode: 0, Line: 704, Sources: [2]attributeSourceChoice{source}, Layers: [2]*attributeLayer{layer},
		Spec: attribute.Params{Mode: attribute.Along, WindowMS: 20, NeighborhoodRadius: 1, MinTraces: 6}}
	for _, tt := range []struct {
		kind attribute.Kind
		want float64
		unit string
	}{
		{attribute.StructuralCurvatureMax, .01, "ms/m²"}, {attribute.StructuralCurvatureMin, -.02, "ms/m²"},
		{attribute.AmplitudeCurvatureMax, .01, "振幅/m²"}, {attribute.AmplitudeCurvatureMin, -.0075, "振幅/m²"},
	} {
		q.Spec.Kind = tt.kind
		r, err := computeAttributeResult(ctx, q)
		if err != nil || !r.IsMap {
			t.Fatalf("spatial map %s failed: %v", tt.kind, err)
		}
		row, edge := r.rowAt(0, attributeLocation{704, 110}), r.rowAt(0, attributeLocation{700, 100})
		if row == nil || !row.StatisticValid || math.Abs(row.Statistic-tt.want) > 1e-8 || r.Unit != tt.unit || row.StatisticSpatialCount != 9 || edge == nil || edge.StatisticValid {
			t.Fatalf("%s signed Hessian wrong or fabricated edge: %+v · %+v %q", tt.kind, row, edge, r.Unit)
		}
		if tt.kind != attribute.StructuralCurvatureMin {
			continue
		}
		path := filepath.Join(dir, r.DefaultFilename(0))
		if err := exportAttributeResult(ctx, path, r, 0); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		actual, err := csv.NewReader(f).ReadAll()
		closeErr := f.Close()
		if err != nil || closeErr != nil || len(actual) != 26 || actual[1][8] != "" || actual[13][9] != tt.unit || actual[13][24] != "9" || !strings.Contains(actual[13][26], "实际 CDP XY") {
			t.Fatalf("CSV failed to retain curvature units, mask, physical coordinates, or provenance: %v %v", err, closeErr)
		}
		v, err := strconv.ParseFloat(actual[13][8], 64)
		if err != nil || math.Abs(v-tt.want) > 1e-8 {
			t.Fatalf("CSV signed curvature=%g (%v), want %g", v, err, tt.want)
		}
	}
	delete(layer.TimesUS, attributeLocation{704, 110})
	q.Spec.Kind = attribute.StructuralCurvatureMax
	missing, err := computeAttributeResult(ctx, q)
	if err != nil || missing.rowAt(0, attributeLocation{704, 110}).StatisticValid {
		t.Fatal("missing central horizon vertex was fabricated")
	}
}

func TestAttributeWindowsSpatialDirectionalAutomaticAndDeclaredSpacing(t *testing.T) {
	ctx := context.Background()
	source := attributeSpatialWireFixture(t, filepath.Join(t.TempDir(), "section.sgy"), 1, 7, false, func(x, _ int, ms int) float32 {
		dx := (x - 3) * (x - 3)
		return float32(float64(-20+2*dx) * attributeSpatialWireWave(ms-(900-2*dx)))
	})
	f, err := os.OpenFile(source.Path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	line := "C 1 CROSSLINE SPACING: 20 M"
	_, writeErr := f.WriteAt([]byte(line+strings.Repeat(" ", 80-len(line))), 0)
	if closeErr := f.Close(); writeErr != nil || closeErr != nil {
		t.Fatalf("write synthetic nominal spacing: %v / %v", writeErr, closeErr)
	}
	source.source.identity, err = os.Stat(source.Path)
	if err != nil {
		t.Fatal(err)
	}
	q := attributeRequest{Scope: attributeVisible, Mode: 0, Line: 700, Bounds: [4]float64{115, 115, 900_000, 900_000},
		Sources: [2]attributeSourceChoice{source}, Spec: attribute.Params{Kind: attribute.StructuralCurvatureMax, Mode: attribute.Volume, WindowMS: 24,
			NeighborhoodRadius: 1, MaxDip: 4, DipStep: 2, AlignRadiusMS: 6, MinConfidence: .5, MinTraces: 3}}
	assert := func(k attribute.Kind, want float64) {
		t.Helper()
		q.Spec.Kind = k
		r, err := computeAttributeResult(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		row := r.rowAt(0, attributeLocation{700, 115})
		if row == nil || !row.Valid[0] || row.SpatialCount[0] != 3 || math.Abs(row.Values[0]-want) > 1e-7 || !strings.Contains(r.SpacingDescription, "XL=20 m") || !strings.Contains(r.SpacingDescription, "二维沿线方向") {
			t.Fatalf("directional %s should be %g with three real neighbors: %+v (%s)", k, want, row, r.SpacingDescription)
		}
	}
	assert(attribute.StructuralCurvatureMax, -.01) // d²t/dx²=−4 ms/step² with 20 m spacing.
	assert(attribute.AmplitudeCurvatureMax, .01)   // signed negative event never converted to |amplitude|.
	q.Spec.Kind = attribute.StructuralCurvatureMin
	if _, err := computeAttributeResult(ctx, q); err == nil || !strings.Contains(err.Error(), "只有一个") {
		t.Fatalf("one physical varying axis must not invent a second component: %v", err)
	}
}

func BenchmarkAttributeWindowsSpatialPreview(b *testing.B) {
	source := attributeSpatialWireFixture(b, filepath.Join(b.TempDir(), "preview.sgy"), 5, 5, false, func(x, y, ms int) float32 {
		return float32(attributeSpatialWireWave(ms - (920 + 4*(x-2) - 2*(y-2))))
	})
	q := attributeRequest{Scope: attributeVisible, Mode: 0, Line: 704, Bounds: [4]float64{100, 120, 860_000, 980_000},
		Sources: [2]attributeSourceChoice{source}, Spec: attribute.Params{Kind: attribute.Semblance, Mode: attribute.Volume, WindowMS: 24,
			NeighborhoodRadius: 1, MaxDip: 6, DipStep: 2, MinConfidence: .35, MinTraces: 5}}
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r, err := computeAttributeResult(ctx, q)
		if err != nil || len(r.Rows[0]) != 5 || len(r.Rows[0][2].Values) != 61 {
			b.Fatalf("spatial preview failed: %v", err)
		}
	}
	b.ReportMetric(5*61, "output_voxels/op")
}

func TestAttributeWindowsSpatialSelectAndWholeOverlapHasNoSeams(t *testing.T) {
	ctx := context.Background()
	source := attributeSpatialWireFixture(t, filepath.Join(t.TempDir(), "chunks.sgy"), 5, 5, false, func(x, y, ms int) float32 {
		return float32((1 + .1*float64(x)) * attributeSpatialWireWave(ms-(900+4*(x-2)-2*(y-2))))
	})
	q := attributeRequest{Scope: attributeWholeVolume, Mode: 0, Line: 704,
		Sources: [2]attributeSourceChoice{source}, Spec: attribute.Params{Kind: attribute.Semblance, Mode: attribute.Volume,
			WindowMS: 20, NeighborhoodRadius: 1, MaxDip: 6, DipStep: 2, MinConfidence: .5, MinTraces: 5}}
	full, err := computeAttributeResult(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	q.Scope = attributeVisible
	valid := 0
	for _, request := range []struct {
		mode int
		line int32
		gate [4]float64
	}{
		{0, 704, [4]float64{100, 110, 880000, 900000}},
		{0, 704, [4]float64{100, 110, 902000, 920000}},
		{0, 704, [4]float64{115, 120, 880000, 920000}},
		{1, 110, [4]float64{700, 708, 880000, 920000}},
	} {
		q.Mode, q.Line, q.Bounds = request.mode, request.line, request.gate
		sub, err := computeAttributeResult(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range sub.Rows[0] {
			for k, value := range row.Values {
				us := row.Clock.OriginUS + int64(row.First+k)*int64(row.Clock.IntervalUS)
				_, want, _, _, ok := full.rowAt(0, row.Location).sampleAt(us)
				if ok != row.Valid[k] || ok && math.Abs(value-want) > 1e-12 {
					t.Fatalf("%+v @%d µs: whole %.12g / %v, cut %.12g / %v", row.Location, us, want, ok, value, row.Valid[k])
				}
				if ok {
					valid++
				}
			}
		}
	}
	if valid < 50 {
		t.Fatalf("test unexpectedly compared only %d valid values", valid)
	}
	t.Logf("%d valid output samples and matching unavailable cells; no seam across horizontal/time cuts or orthogonal profile", valid)
}
