//go:build windows

package main

import (
	"bytes"
	"math"
	"path/filepath"
	"strings"
	"testing"

	core "github.com/DavidLiu-code/SeisForge-Studio/internal/attribute"
	d "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segyanalysis"
)

func attributeRasterFixture() (*attributeResult, attributeViewPlot) {
	const nTrace, nSample = 101, 351
	r := &attributeResult{ID: "synthetic-view", Line: 1870, Paired: true, Spec: core.Params{Kind: core.RMS, Mode: core.Sliding}}
	var coords []int32
	for side := range r.Rows {
		r.locations[side] = make(map[attributeLocation]int)
		for i := range nTrace {
			coord := int32(184 + i)
			if side == 0 {
				coords = append(coords, coord)
			}
			key := attributeLocation{IL: r.Line, XL: coord}
			t := attributeResultTrace{Location: key, Coordinate: coord, Trace: int64(i), Clock: segy.TraceSampleClock{OriginUS: 800000, IntervalUS: 2000, SampleCount: nSample},
				Input: make([]float64, nSample), Values: make([]float64, nSample), Valid: make([]bool, nSample)}
			for j := range nSample {
				t.Input[j] = math.Sin(.1*float64(i+j)) / float64(side+1)
				t.Values[j], t.Valid[j] = math.Abs(t.Input[j]), true
			}
			r.locations[side][key] = len(r.Rows[side])
			r.Rows[side] = append(r.Rows[side], t)
		}
	}
	x, y := d.Range{Min: 184, Max: 284}, d.Range{Min: 800, Max: 1500}
	p := attributeViewPlot{box: RECT{Left: 0, Top: 0, Right: 800, Bottom: 400}, x: d.Axis{View: x}, y: d.Axis{View: y, Down: true},
		coords: coords, native0: x.Min, end: x.Max, grid: 1}
	return r, p
}

func TestAttributeCachedPairedFlipUsesSeparateBuffers(t *testing.T) {
	defer func() {
		attributeView.form, attributeView.flips, attributeView.rasters = 0, [3]attributeViewRaster{}, [3]attributeViewRaster{}
	}()
	r, p := attributeRasterFixture()
	oldLine, oldMode := compareLineCoord, compareMode
	compareLineCoord, compareMode = r.Line, 0
	defer func() { compareLineCoord, compareMode = oldLine, oldMode }()
	attributeView.form = 1
	a := attributePrepareRaster(r, 0, p, 1)
	attributeView.form = 2
	b := attributePrepareRaster(r, 0, p, 3)
	attributeView.form = 1
	ac := attributePrepareRaster(r, 0, p, 1)
	if len(a.pixels) != 800*400*4 || len(b.pixels) != len(a.pixels) || &a.pixels[0] != &ac.pixels[0] || &a.pixels[0] == &b.pixels[0] {
		t.Fatalf("paired cached flip discarded or shared two different attributes' buffers")
	}
}

func BenchmarkAttributeViewRasterCachedFlip(b *testing.B) {
	r, p := attributeRasterFixture()
	oldLine, oldMode := compareLineCoord, compareMode
	compareLineCoord, compareMode = r.Line, 0
	defer func() { compareLineCoord, compareMode = oldLine, oldMode; attributeView.form = 0 }()
	for i, component := range []int{1, 3} {
		attributeView.form = i + 1
		attributePrepareRaster(r, 0, p, component)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		attributeView.form = i%2 + 1
		attributePrepareRaster(r, 0, p, 1+2*(i%2))
	}
}

func TestAttributeViewProjectionKeepsAbsoluteTimeAndMissingTrace(t *testing.T) {
	oldLine, oldMode := compareLineCoord, compareMode
	compareLineCoord, compareMode = 1870, 0
	t.Cleanup(func() { compareLineCoord, compareMode = oldLine, oldMode })
	r := &attributeResult{Spec: core.Params{Kind: core.RMS, Mode: core.Sliding}}
	key := attributeLocation{IL: 1870, XL: 20}
	row := attributeResultTrace{Location: key, Coordinate: 20, Trace: 42, Clock: segy.TraceSampleClock{OriginUS: 800000, IntervalUS: 2000, SampleCount: 4},
		Input: []float64{2, 0, 6, -3}, Values: []float64{2, 3, 4, 5}, Valid: []bool{true, true, true, true}, Windows: []core.Window{{}, {}, {First: 1, Last: 3, Count: 3, TopMS: 802, BottomMS: 806}}}
	r.Rows[0] = []attributeResultTrace{row}
	r.locations[0] = map[attributeLocation]int{key: 0}
	p := attributeViewPlot{box: RECT{Left: 10, Top: 20, Right: 111, Bottom: 81},
		x: d.Axis{View: d.Range{Min: 20, Max: 22}}, y: d.Axis{View: d.Range{Min: 800, Max: 806}, Down: true},
		coords: []int32{20, 22}, native0: 20, end: 22, grid: 1}
	point := attributeViewPointAtPlot(r, 1, p, 10, 60)
	if point.us != 804000 || point.location != key || !point.valid {
		t.Fatalf("picked %+v; want IL1870/XL20 @ 804 ms", point)
	}
	if p2 := attributeViewPointAtPlot(r, 1, p, 60, 60); p2.valid {
		t.Fatalf("known XL21 gap was assigned to a neighboring trace: %+v", p2)
	}
	status := attributeViewReport(r, point)
	for _, want := range []string{"IL 1870 / XL 20", "804 ms", "输入振幅 6", "RMS 4", "802 至窗底 806 ms", "3 有效样点"} {
		if !strings.Contains(status, want) {
			t.Fatalf("expected %q in %q", want, status)
		}
	}
	if got := attributeViewReadout(r, point, false); len([]rune(got)) >= len([]rune(status)) || !strings.Contains(got, "输入 6 · RMS 4 振幅 · 窗 802–806 ms / 3 点") {
		t.Fatalf("compact main strip should retain both values and the gate: %q", got)
	}
	p.y.Reverse = true
	if q := attributeViewPointAtPlot(r, 0, p, 10, 40); q.us != point.us {
		t.Fatalf("reversed vertical view lost time identity: %+v", q)
	}
	for _, u := range []int64{799999, 806001} {
		at := attributeViewTimeAt(&row, u)
		_, _, _, inputOK, valueOK := row.sampleAt(at)
		if at != u || inputOK || valueOK {
			t.Fatalf("cursor outside the result's recorded range became valid: %d -> %d", u, at)
		}
	}
}

func TestAttributeViewSameTypeUsesSharedRangeAndPhaseIsCyclic(t *testing.T) {
	defer func() { attributeViewRanges.r = nil; clear(attributeLiveColors) }()
	r := &attributeResult{Paired: true, Spec: core.Params{Kind: core.RMS, Mode: core.Sliding}}
	r.Rows[0] = []attributeResultTrace{{Values: []float64{2, 999}, Valid: []bool{true, false}}}
	r.Rows[1] = []attributeResultTrace{{Values: []float64{1}, Valid: []bool{true}}}
	a, b := attributeColorMapping(r, 1, false), attributeColorMapping(r, 3, false)
	if a.Range != b.Range || a.Range != (d.Range{Min: 0, Max: 2}) || a.ColorAtPosition(0.5) != b.ColorAtPosition(0.5) {
		t.Fatalf("paired attributes don't share an exact range: %+v %+v", a.Range, b.Range)
	}
	manual := a
	manual.Auto, manual.Range = false, d.Range{Min: 0, Max: 3}
	attributeLiveColors[attributeViewColorKey(r, 3)] = manual
	if got := attributeColorMapping(r, 1, false).Range; got != manual.Range {
		t.Fatalf("manual B range did not apply identically to A: %v", got)
	}
	phase := &attributeResult{Spec: core.Params{Kind: core.Phase, Mode: core.Volume}}
	c := attributeColorMapping(phase, 1, false)
	if c.Range != (d.Range{Min: -180, Max: 180}) || c.ColorAtPosition(0) != c.ColorAtPosition(1) {
		t.Fatalf("discontinuous phase palette: %+v", c)
	}
}

func TestAttributeViewTraceSceneShowsWindowAndKeepsSharedPhysicalTime(t *testing.T) {
	dataset := segyanalysis.BuildTraceSnapshot([]segyanalysis.TraceInput{{Role: "A", StartUS: 800000, IntervalUS: 2000, Samples: []float64{0, 2, -1, 3, 0}}}, false)
	r := &traceAnalysisResult{snapshot: &dataset, selection: traceAnalysisSelection{Attribute: &traceAttributePresentation{Title: "滑动 RMS", Unit: "振幅", Kind: core.RMS,
		StartUS: 800000, IntervalUS: 2000, Values: []float64{0, 1, 2, 1, 0}, Mask: []bool{true, true, true, true, true},
		Window: core.Window{First: 1, Last: 3, Count: 3, TopMS: 802, BottomMS: 806}, MarkerUS: 804000}}}
	s := traceScientificPlotScene(1020, 640, r, traceScientificPlotOptions{DPI: 96, TimeInMS: true})
	if !s.WaveAvailable || s.SpectrumAvailable {
		t.Fatal("attribute scene did not keep waveform and replace the spectrum pane")
	}
	for _, want := range []string{"滑动 RMS", "窗顶 802 ms", "窗底 806 ms", "3 有效样点"} {
		found := false
		for _, a := range s.text {
			found = found || strings.Contains(a.text, want)
		}
		if !found {
			t.Fatalf("missing scientific renderer label %q", want)
		}
	}
	pen := uint32(rgbRef(119, 72, 158))
	var waveY, attrY []float64
	for _, a := range s.paths {
		if a.stroke.ink != pen || len(a.runs) != 1 || len(a.runs[0]) != 2 {
			continue
		}
		if a.runs[0][0].x < 500 {
			waveY = append(waveY, a.runs[0][0].y)
		} else {
			attrY = append(attrY, a.runs[0][0].y)
		}
	}
	if len(waveY) != 2 || len(attrY) != 2 || waveY[0] != attrY[0] || waveY[1] != attrY[1] {
		t.Fatalf("window boundary pixels don't share one time transform: %v / %v", waveY, attrY)
	}
}

func TestAttributeTraceShowsSelectedProvenanceInsteadOfStorageSlot(t *testing.T) {
	loc := []attributeLocation{{1870, 184}, {1870, 191}, {1870, 225}}
	key := loc[1]
	makeSource := func(file, label string, panel, origin, amplitude int) attributeSourceChoice {
		source := attributeDataSourceFixture(t, filepath.Join(t.TempDir(), file), 64, loc, origin, func(_ attributeLocation, ms int) float32 {
			return float32(amplitude + (ms-origin)/2)
		})
		source.Panel, source.Label = panel, label
		return source
	}
	a := makeSource("input.sgy", "原始 A · input.sgy", 0, 800, 100)
	b := makeSource("half.sgy", "已加载 B · half.sgy", 1, 804, 50)
	formal := makeSource("formal.sgy", "正式结果 · formal.sgy", -1, 804, 20)
	for _, tt := range []struct {
		name, role        string
		source            attributeSourceChoice
		paired            bool
		component, slot   int
		origin, amplitude int
	}{
		{"A in slot zero", "A", a, false, 1, 0, 800, 100},
		{"B in slot zero", "B", b, false, 1, 1, 804, 50},
		{"paired B in slot one", "B", b, true, 3, 1, 804, 50},
		{"formal result in slot zero", "正式结果", formal, false, 1, 0, 804, 20},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result := &attributeResult{ID: "trace-provenance", Paired: tt.paired, Spec: core.Params{Kind: core.RMS, Mode: core.Sliding}}
			storage := 0
			if result.Paired {
				storage = 1
				result.Sources[0] = a
			}
			result.Sources[storage] = tt.source
			result.Rows[storage] = []attributeResultTrace{{Location: key, Trace: 1, Clock: segy.TraceSampleClock{OriginUS: int64(tt.origin) * 1000, IntervalUS: 2000, SampleCount: 64}}}
			result.locations[storage] = map[attributeLocation]int{key: 0}
			point := attributeViewPoint{location: key, us: 812000, valid: true}
			selection, ok := attributeTraceSelection(result, point, tt.component, 0, d.Range{Min: 808, Max: 884})
			if !ok || len(selection.Targets) != 1 {
				t.Fatalf("expected one trace: %+v", selection)
			}
			target := selection.Targets[0]
			if target.Role != tt.role || target.Path != tt.source.Path || target.Trace != 1 || target.Inline != 1870 || target.Crossline != 191 || target.MarkerSample != (812-tt.origin)/2 {
				t.Fatalf("incorrect source, geometry, or times: %+v", target)
			}
			var wantRoles [3]string
			wantRoles[tt.slot] = tt.role
			if roles := traceScientificCheckboxRoleNames(selection); roles != wantRoles || traceScientificCheckboxCaption(roles[tt.slot]) != tt.role {
				t.Fatalf("native checkbox role = %v; want %v", roles, wantRoles)
			}
			r := buildTraceAnalysisResult(1, selection, false)
			if r.snapshot == nil || len(r.snapshot.Series) != 1 {
				t.Fatalf("source not read: %+v", r.files)
			}
			series := r.snapshot.Series[0]
			if series.Role != tt.role || r.snapshot.Reference.Role != tt.role || series.StartUS != 808000 || series.IntervalUS != 2000 || len(series.Samples) != 39 ||
				series.Samples[0] != float64(tt.amplitude+(808-tt.origin)/2) || series.Samples[38] != float64(tt.amplitude+(884-tt.origin)/2) {
				t.Fatalf("waveform or reference changed provenance: %+v", series)
			}
			style := traceScientificStyle
			t.Cleanup(func() { traceScientificStyle = style })
			traceScientificStyle.attributeVisible, traceScientificStyle.visible = true, [3]bool{true, false, true}
			o := traceScientificOptions(r)
			curve := traceScientificPlotData(r, o).curves
			if len(curve) != 1 || curve[0].role != tt.role {
				t.Fatalf("wrong display curve after checkbox mapping: %+v", curve)
			}
			scene := traceScientificPlotScene(980, 560, r, o)
			var svg bytes.Buffer
			if err := scene.svg(&svg); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(svg.String(), ">"+tt.role+"</text>") || tt.role != "A" && strings.Contains(svg.String(), ">A</text>") {
				t.Fatalf("shared scene and SVG legend mislabeled for %q", tt.role)
			}
			stats := makeTraceStatsTable(r)
			if stats.headers[tt.slot+1] != tt.role || !strings.Contains(stats.context, tt.role+" 非直流谱峰") || !strings.Contains(stats.snr, "不计算 A/B 信噪比") {
				t.Fatalf("statistics header/reference mislabeled: %+v", stats)
			}
			traceScientificStyle.attributeVisible = false
			if opts := traceScientificOptions(r); len(opts.VisibleRoles) != 0 || !traceScientificStyle.roleChecked(traceAnalysisSelection{}, 0) || traceScientificStyle.roleChecked(traceAnalysisSelection{}, 1) || traceScientificCheckboxRoleNames(traceAnalysisSelection{}) != [3]string{"A", "B", "A−B"} {
				t.Fatalf("attribute visibility changed the standard A/B/Δ toggles: %+v", opts.VisibleRoles)
			}
		})
	}
}

func TestAttributeViewTraceDifferenceAxisRetainsNegativeRMS(t *testing.T) {
	q := &traceAttributePresentation{Kind: core.RMS, Component: 4, Values: []float64{-2, -1}, Mask: []bool{true, true}}
	v := traceAttributeAxes(d.Axis{}, q).x.View
	if v.Min != -2 || v.Max != -1 {
		t.Fatalf("signed RMS difference was clipped by a nonnegative scale: %+v", v)
	}
}

func TestAttributeViewPairedReadoutDoesNotHideValidB(t *testing.T) {
	key := attributeLocation{IL: 1870, XL: 20}
	r := &attributeResult{Paired: true, Spec: core.Params{Kind: core.RMS, Mode: core.Sliding}}
	r.Rows[1] = []attributeResultTrace{{Location: key, Clock: segy.TraceSampleClock{OriginUS: 804000, IntervalUS: 2000},
		Input: []float64{5}, Values: []float64{8}, Valid: []bool{true}}}
	r.locations[1] = map[attributeLocation]int{key: 0}
	q := attributeViewReport(r, attributeViewPoint{location: key, coord: 20, us: 804000, valid: true, panel: 1})
	for _, text := range []string{"804 ms", "输入振幅 A 无有效数据 / B 5", "属性 A 无有效数据 / B 8", "差 无有效数据"} {
		if !strings.Contains(q, text) {
			t.Fatalf("paired readout lost %q: %q", text, q)
		}
	}
}

func TestAttributeStatusPrioritizesQuantitiesWithoutOverlappingControls(t *testing.T) {
	for _, width := range []int{300, 700, 1000, 1510} {
		base, got := compareChromeStatusRects(width, false), compareChromeAttributeStatusRects(width)
		if got.coordinates.Left != base.coordinates.Left || got.status.Right != base.status.Right || got.coordinates.Right > got.status.Left || got.coordinates.Right < base.coordinates.Right {
			t.Fatalf("width %d: default %+v, attribute %+v", width, base, got)
		}
		if width == 1510 && got.coordinates.Right-got.coordinates.Left < 800 {
			t.Fatalf("attribute coordinates still narrow: %+v", got.coordinates)
		}
	}
}

func TestAttributeMapTraceKeepsTimeZoomAndEntireGate(t *testing.T) {
	clock := segy.TraceSampleClock{OriginUS: 800000, IntervalUS: 2000, SampleCount: 501}
	gate := core.Window{TopMS: 1276, BottomMS: 1292, Count: 9}
	for _, tc := range []struct {
		rangeMS     d.Range
		first, last int
	}{
		{d.Range{Min: 1080, Max: 1490}, 140, 345},
		{d.Range{Min: 1282, Max: 1288}, 238, 246},
	} {
		if first, last := attributeMapTraceIndices(clock, tc.rangeMS, gate); first != tc.first || last != tc.last {
			t.Fatalf("visible %+v: got %d–%d, want %d–%d", tc.rangeMS, first, last, tc.first, tc.last)
		}
	}
	q := &traceAttributePresentation{Title: "沿层 RMS", Kind: core.RMS, Unit: "振幅", Window: gate, Statistic: .815247, HasValue: true, MarkerUS: 1284000}
	time := d.Axis{View: d.Range{Min: .8, Max: 1.8}}
	axes := traceAttributeAxes(time, q)
	if !(axes.x.View.Max > q.Statistic) {
		t.Fatalf("along-horizon scalar would be clipped at the right frame: %+v", axes.x.View)
	}
	s := &traceScientificScene{dpi: 96}
	s.plotAttributeWindow(traceScientificBounds{l: 50, t: 20, r: 450, b: 420}, axes, q, true)
	if len(s.paths) != 3 || len(s.text) != 1 || !strings.Contains(s.text[0].text, "窗顶 1276 ms / 窗底 1292 ms") {
		t.Fatalf("close gate labels should share one baseline: paths=%d text=%+v", len(s.paths), s.text)
	}
}
