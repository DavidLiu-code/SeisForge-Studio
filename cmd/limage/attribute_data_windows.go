//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/attribute"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/poststack"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
)

const (
	attributeVisible = iota
	attributeCurrentLine
	attributeWholeVolume
	attributeSelectedVolume
)

func attributeScopeVolume(scope int) bool {
	return scope == attributeWholeVolume || scope == attributeSelectedVolume
}

func validateAttributeVolumeBounds(v [6]float64) error {
	for i, n := range v {
		if !seismicFinite(n) || i < 4 && (n != math.Trunc(n) || n < math.MinInt32 || n > math.MaxInt32) {
			return errors.New("三维范围必须为有效的整数 IL/XL 和记载绝对时间")
		}
		if i%2 == 1 && n < v[i-1] {
			return errors.New("三维范围起点不得大于终点")
		}
	}
	return nil
}

func attributeTraceWindow(q attributeRequest, clock segy.TraceSampleClock) (int, int, bool) {
	if q.Scope == attributeVisible {
		return segy.ExportTimeIndices(min(q.Bounds[2], q.Bounds[3]), max(q.Bounds[2], q.Bounds[3]), clock.OriginUS, clock.IntervalUS, clock.SampleCount)
	}
	if q.Scope == attributeSelectedVolume {
		return segy.ExportTimeIndices(q.Volume[4], q.Volume[5], clock.OriginUS, clock.IntervalUS, clock.SampleCount)
	}
	return 0, clock.SampleCount - 1, clock.SampleCount > 0
}

type attributeLocation struct{ IL, XL int32 }

// Layer data is a frozen import snapshot. Keys are genuine geometry positions
// or zero-based physical trace IDs; times are absolute microseconds.
type attributeLayer struct {
	Name, Version, Dataset string
	TimesUS                map[attributeLocation]float64
	TraceTimesUS           map[int64]float64
}

type attributeSourceChoice struct {
	Label, Path, Dataset string
	Panel                int // 0=A, 1=loaded B, -1=formal result not necessarily loaded
	source               compareExportSource
	order                bool
	mapBytes             compareHeaderMapping
}

type attributeRequest struct {
	Key         viewFilterKey
	Owner       uintptr
	Dimensions  [3][2]int
	Spec        attribute.Params
	Scope, Mode int
	Line        int32
	Bounds      [4]float64 // original coordinates and absolute µs
	Volume      [6]float64 // IL first/last, XL first/last, absolute µs first/last
	Paired      bool
	CanCompare  bool
	Depth       bool
	Sources     [2]attributeSourceChoice
	Layers      [2]*attributeLayer
}

type attributeResultTrace struct {
	Location              attributeLocation
	Coordinate            int32
	Trace, OriginalTrace  int64 // source-local id and source lineage id (both zero-based)
	Mapped                bool
	Clock                 segy.TraceSampleClock
	First                 int
	Input                 []float64
	Values                []float64
	Valid                 []bool
	Windows               []attribute.Window
	Window                attribute.Window
	Statistic             float64
	StatisticValid        bool
	ReferenceMS           float64
	ReferenceOK           bool
	WindowSamples         int
	Confidence            []float32
	SpatialCount          []int32
	StatisticConfidence   float64
	StatisticSpatialCount int
}

type attributeResult struct {
	ID                        string
	Key                       viewFilterKey
	Spec                      attribute.Params
	Mode, Scope               int
	Line                      int32
	Sources                   [2]attributeSourceChoice
	Paired, TraceOrder, IsMap bool
	Depth                     bool
	Rows                      [2][]attributeResultTrace
	Bounds                    [4]float64
	Volume                    [6]float64
	LayerNames, LayerVersions [2]string
	Elapsed                   time.Duration
	DeltaReason               string
	Unit                      string
	SideUnits                 [2]string
	SpacingDescription        string
	ColorBounds               [2]float64
	SideColorBounds           [2][2]float64
	locations                 [2]map[attributeLocation]int
}

func attributeDatasetPath(path string) string {
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return strings.ToLower(filepath.Clean(path))
}

func attributeSourceChoices() []attributeSourceChoice {
	d := compareTD
	if d == nil || d.fa == nil || d.ga == nil || poststackCompareInputPreparing() || compareMode == 2 {
		return nil
	}
	var out []attributeSourceChoice
	for i, f := range [2]*segy.File{d.fa, d.fb} {
		g, order := d.ga, d.traceOrderFallback
		if i == 1 {
			g, order = d.gb, d.bTraceOrderFallback
			if f == nil || f.Info.Path != compareBPath {
				continue
			}
		}
		if g == nil {
			continue
		}
		path := f.Info.Path
		identity, err := f.SourceFileInfo()
		if err != nil {
			continue
		}
		start, end, step := compareTraceRangeForGeometry(f)
		choice := attributeSourceChoice{Panel: i, Path: path, Dataset: attributeDatasetPath(path), order: order,
			mapBytes: compareHeaderMapping{g.InlineByte, g.CrosslineByte}, source: compareExportSource{path: path, identity: identity,
				geometry: g, physical: [3]int64{start, end, step}, dt: f.Info.SampleIntervalUS, samples: f.Info.SamplesPerTrace}}
		if i == 0 {
			choice.Label = "原始 A · " + filepath.Base(path)
		} else if generated := activeGeneratedPoststackResult(); generated != nil && generated.ownsBProduct(path) {
			choice.Label = "已生成 B · " + generated.displayName()
			choice.Dataset = attributeDatasetPath(generated.Section.SourcePath)
			choice.source.generated = generated.Section
			choice.source.sourceOrder = append([]int64(nil), generated.Section.TraceIndices...)
		} else {
			choice.Label = "已加载 B · " + filepath.Base(path)
		}
		out = append(out, choice)
	}
	for _, r := range formalPoststackResults() {
		section := r.Section
		if section == nil || section.Part2 == compareBPath || attributeDatasetPath(section.SourcePath) != attributeDatasetPath(d.fa.Info.Path) {
			continue
		}
		identity, err := os.Stat(section.Part2)
		if err != nil {
			continue
		}
		choice := attributeSourceChoice{Label: "正式结果 · " + r.displayName(), Path: section.Part2,
			Dataset: attributeDatasetPath(section.SourcePath), Panel: -1, order: section.Metadata.Direction == "trace_order",
			mapBytes: compareHeaderMapping{d.ga.InlineByte, d.ga.CrosslineByte}, source: compareExportSource{
				path: section.Part2, identity: identity, generated: section, physical: [3]int64{0, int64(len(section.TraceIndices) - 1), 1},
				dt: section.Metadata.SampleIntervalUS, samples: section.Metadata.SamplesPerTrace, sourceOrder: append([]int64(nil), section.TraceIndices...)}}
		out = append(out, choice)
	}
	return out
}

func attributeCloneLayer(s *attributeLayer) *attributeLayer {
	if s == nil {
		return nil
	}
	r := *s
	r.TimesUS = make(map[attributeLocation]float64, len(s.TimesUS))
	for k, v := range s.TimesUS {
		r.TimesUS[k] = v
	}
	r.TraceTimesUS = make(map[int64]float64, len(s.TraceTimesUS))
	for k, v := range s.TraceTimesUS {
		r.TraceTimesUS[k] = v
	}
	return &r
}

func captureAttributeRequest(choice attributeSourceChoice, spec attribute.Params, scope int, paired bool, layers [2]*attributeLayer) (attributeRequest, error) {
	q := attributeRequest{Spec: spec, Scope: scope, Paired: paired}
	if err := spec.Validate(); err != nil {
		return q, err
	}
	if scope < attributeVisible || scope > attributeSelectedVolume {
		return q, errors.New("无效的属性提取范围")
	}
	current := attributeSourceChoices()
	if len(current) == 0 || current[0].Panel != 0 {
		return q, errors.New("请先打开叠后时间剖面并等待 A 就绪")
	}
	var selected, loadedB attributeSourceChoice
	for _, source := range current {
		if source.Panel == choice.Panel && source.Path == choice.Path && choice.source.identity != nil && os.SameFile(source.source.identity, choice.source.identity) &&
			source.source.identity.Size() == choice.source.identity.Size() && source.source.identity.ModTime().Equal(choice.source.identity.ModTime()) {
			selected = source
		}
		if source.Panel == 1 {
			loadedB = source
		}
	}
	if selected.Path == "" {
		return q, errors.New("提取来源已改变，请重新选择")
	}
	c, err := captureNumericalCompareExport()
	if err != nil {
		return q, err
	}
	q.Key, q.Owner, q.Mode, q.Line = numericExportKey(), compareHwnd, c.key.mode, c.actualLine
	q.Key.data = nil // workers do not retain the workspace's Reader or pane state
	q.Dimensions = viewFilterCurrentStyle().clientSize
	q.Bounds = [4]float64{c.spatial.x0, c.spatial.x1, c.spatial.t0, c.spatial.t1}
	q.Depth = seismicCompareNativeAxesDepth()
	if q.Depth && (spec.Kind == attribute.Frequency || spec.Kind.Spatial() || spec.Mode != attribute.Volume) {
		return q, errors.New("没有可核实的时深转换，不能计算 Hz 或按时间取窗")
	}
	q.Sources[0] = selected
	if paired {
		if loadedB.Path == "" {
			return q, errors.New("请加载 B 后再提取处理前后的同一属性")
		}
		q.Sources = [2]attributeSourceChoice{current[0], loadedB}
		q.CanCompare = compareDifferenceGeometryKnown(compareTD)
	}
	for i, layer := range layers {
		needed := (i == 0 && spec.Mode == attribute.Along) || spec.Mode == attribute.Between
		if !needed {
			continue
		}
		if layer == nil || (len(layer.TimesUS) == 0 && len(layer.TraceTimesUS) == 0) {
			return q, fmt.Errorf("请选择或导入%s层位", [2]string{"参考／顶部", "底部"}[i])
		}
		if layer.Dataset != "" && attributeDatasetPath(layer.Dataset) != q.Sources[0].Dataset {
			return q, fmt.Errorf("层位 %s 未绑定到所选输入", layer.Name)
		}
		q.Layers[i] = attributeCloneLayer(layer)
	}
	if q.Layers[0] != nil && q.Layers[1] != nil && (layers[0] == layers[1] ||
		(q.Layers[0].Version != "" && q.Layers[0].Version == q.Layers[1].Version)) {
		return q, errors.New("顶、底必须分别选择不同层位")
	}
	return q, nil
}

func seismicCompareNativeAxesDepth() bool {
	_, y := seismicCompareNativeAxes(0)
	return y.CanonicalUnit() == "m"
}

func attributeOpenSource(src attributeSourceChoice) (*segy.File, error) {
	if src.source.generated != nil {
		return poststack.OpenSectionResult(src.source.generated, src.Path)
	}
	return segy.Open(src.Path)
}

func attributeCheckSource(f *segy.File, src attributeSourceChoice) error {
	if _, err := viewFilterSourceIdentity(f, src.Path, src.source.identity); err != nil {
		return fmt.Errorf("属性输入 %s 发生变化：%w", src.Label, err)
	}
	if src.source.generated != nil {
		return src.source.generated.SourceUnchanged()
	}
	return nil
}

func attributeSourceGeometry(ctx context.Context, src attributeSourceChoice, f *segy.File) (*segy.GeometryIndex, error) {
	if src.source.geometry != nil {
		return src.source.geometry, nil
	}
	if src.order {
		return poststack.TraceOrderGeometry(src.Path, f.Info.TraceCount, src.source.sourceOrder)
	}
	if !src.mapBytes.valid() {
		return nil, errors.New("正式结果缺少可核实的道头映射")
	}
	g, _, err := f.BuildPoststackSectionGeometryIndexContextProgress(ctx, src.mapBytes.il, src.mapBytes.xl, 0, nil)
	return g, err
}

func attributeInPhysicalRange(id int64, span [3]int64) bool {
	return id >= span[0] && id <= span[1] && (id-span[0])%max(int64(1), span[2]) == 0
}

const attributeMaxRows = 250_000 // bound resident trace metadata for GUI results

func attributePicks(ctx context.Context, q attributeRequest, src attributeSourceChoice, g *segy.GeometryIndex) ([]compareExportPick, bool, error) {
	mapView := q.Scope == attributeWholeVolume && !src.order && g.Rows() > 1 && g.Cols() > 1 &&
		(q.Spec.Mode == attribute.Along || q.Spec.Mode == attribute.Between)
	if attributeScopeVolume(q.Scope) && !src.order && g.Rows() > 0 && g.Cols() > 0 &&
		(mapView || q.Spec.Mode == attribute.Volume || q.Spec.Mode == attribute.Sliding) {
		if q.Scope == attributeWholeVolume && len(g.TraceNumbers) > attributeMaxRows {
			return nil, false, fmt.Errorf("当前体含 %d 道，超过属性结果道数上限 %d；请选择剖面或缩小范围", len(g.TraceNumbers), attributeMaxRows)
		}
		region := volumeRangeExportRequest{
			il0: g.InlineValues[0], il1: g.InlineValues[g.Rows()-1], xl0: g.CrosslineValues[0], xl1: g.CrosslineValues[g.Cols()-1],
		}
		if q.Scope == attributeSelectedVolume {
			region.il0, region.il1, region.xl0, region.xl1 = int32(q.Volume[0]), int32(q.Volume[1]), int32(q.Volume[2]), int32(q.Volume[3])
		}
		picks, err := volumeExportPicks(ctx, g, region)
		if err == nil && (len(picks) == 0 || len(picks) > attributeMaxRows) {
			err = errors.New("所选三维范围没有真实道，或道数超出任务上限")
		}
		return picks, mapView, err
	}
	if q.Scope == attributeSelectedVolume {
		return nil, false, errors.New("所选来源没有可核验的三维时间网格")
	}
	traces, coords, line, err := g.NumericLineTraceNumbers(q.Mode, q.Line)
	if err != nil {
		return nil, false, err
	}
	if line != q.Line && !src.order {
		return nil, false, fmt.Errorf("所选来源没有实际测线 %d，不借用相邻测线 %d", q.Line, line)
	}
	var picks []compareExportPick
	for i, tr := range traces {
		if q.Scope != attributeWholeVolume && !attributeInPhysicalRange(tr, src.source.physical) {
			continue
		}
		coord := coords[i]
		if q.Scope == attributeVisible && (float64(coord) < min(q.Bounds[0], q.Bounds[1]) || float64(coord) > max(q.Bounds[0], q.Bounds[1])) {
			continue
		}
		pick := compareExportPick{trace: tr, il: line, xl: coord, mapped: !src.order}
		if q.Mode == 1 {
			pick.il, pick.xl = coord, line
		}
		picks = append(picks, pick)
	}
	if len(picks) == 0 || len(picks) > attributeMaxRows {
		return nil, false, errors.New("所选来源在当前空间范围没有真实道，或道数超出当前属性任务上限")
	}
	return picks, false, ctx.Err()
}

func (s attributeSourceChoice) originalTrace(trace int64) int64 {
	if trace >= 0 && trace < int64(len(s.source.sourceOrder)) {
		return s.source.sourceOrder[trace]
	}
	return trace
}

func attributeLayerTime(layer *attributeLayer, src attributeSourceChoice, row attributeResultTrace) (float64, bool) {
	if layer == nil {
		return 0, false
	}
	if row.Mapped {
		if v, ok := layer.TimesUS[row.Location]; ok && seismicFinite(v) {
			return v / 1000, true // core gate uses ms
		}
	}
	// Physical ordinal fallbacks are valid only on the surface's own lineage.
	if layer.Dataset == "" || attributeDatasetPath(layer.Dataset) == src.Dataset {
		v, ok := layer.TraceTimesUS[row.OriginalTrace]
		return v / 1000, ok && seismicFinite(v)
	}
	return 0, false
}

func attributeGuided(p attribute.Params) bool {
	return p.Mode == attribute.Along || p.Mode == attribute.Between
}

func attributePickInSection(mode int, line int32, r attributeResultTrace) bool {
	return (mode == 0 && r.Location.IL == line) || (mode == 1 && r.Location.XL == line)
}

func readAttributeInputSamples(f *segy.File, trace int64, first, last int) ([]float64, error) {
	var header [240]byte
	if err := f.ReadTraceHeaderBytes(trace, header[:]); err != nil {
		return nil, err
	}
	var traceCode uint16
	if f.Info.Endian == segy.Big {
		traceCode = binary.BigEndian.Uint16(header[28:30])
	} else {
		traceCode = binary.LittleEndian.Uint16(header[28:30])
	}
	values, err := f.ReadTraceWindow(trace, first, last)
	if err != nil {
		return nil, err
	}
	if traceCode == 2 || traceCode == 3 { // SEG-Y dead and dummy traces, not live zero traces
		for i := range values {
			values[i] = math.NaN()
		}
	}
	return values, nil
}

func attributeProcessTrace(ctx context.Context, f *segy.File, src attributeSourceChoice, q attributeRequest, pick compareExportPick, mapView bool, bytesLeft *atomic.Int64) (attributeResultTrace, error) {
	r := attributeResultTrace{Location: attributeLocation{pick.il, pick.xl}, Coordinate: pick.xl, Trace: pick.trace,
		OriginalTrace: src.originalTrace(pick.trace), Mapped: pick.mapped, First: -1, Statistic: math.NaN(),
		Window: attribute.Window{First: -1, Last: -1, TopMS: math.NaN(), BottomMS: math.NaN(), RequestedTopMS: math.NaN(), RequestedBottomMS: math.NaN()}}
	if q.Mode == 1 {
		r.Coordinate = pick.il
	}
	clock, err := f.ExportTraceSampleClock(pick.trace)
	if err != nil {
		return r, err
	}
	r.Clock = clock
	first, last, selected := attributeTraceWindow(q, clock)
	if !selected && !attributeGuided(q.Spec) {
		return r, nil
	}
	var gate attribute.Gate
	if attributeGuided(q.Spec) {
		gate.TopMS, gate.HasTop = attributeLayerTime(q.Layers[0], src, r)
		gate.BottomMS, gate.HasBottom = attributeLayerTime(q.Layers[1], src, r)
		r.ReferenceMS, r.ReferenceOK = gate.TopMS, gate.HasTop
	}
	// Reserve for the arrays carried by the published result, not for the one
	// per-worker full trace read. For a map only the displayed section keeps a
	// seismic raster; other locations retain the actual gate's samples below.
	reserve := func(n, bytesPerSample int) error {
		if bytesLeft.Add(-int64(n)*int64(bytesPerSample)) < 0 {
			return errors.New("属性结果超过 192 MiB 的内存上限，请缩小提取范围")
		}
		return nil
	}
	if !attributeGuided(q.Spec) {
		cost := 17
		if q.Spec.Mode == attribute.Sliding {
			cost += 56 // six scalar fields plus output windows and alignment
		}
		if err := reserve(last-first+1, cost); err != nil {
			return r, err
		}
	}
	values, err := readAttributeInputSamples(f, pick.trace, 0, clock.SampleCount-1)
	if err != nil {
		return r, err
	}
	loCompute, hiCompute := first, last
	if !selected {
		loCompute, hiCompute = 0, clock.SampleCount-1
	}
	computed, err := attribute.Compute(ctx, attribute.Trace{Values: values, OriginUS: clock.OriginUS,
		IntervalUS: clock.IntervalUS, Depth: q.Depth}, q.Spec, loCompute, hiCompute, gate)
	if err != nil {
		return r, err
	}
	if attributeGuided(q.Spec) {
		r.Statistic, r.StatisticValid, r.Window = computed.Values[0], computed.Valid[0], computed.Windows[0]
		if mapView && !attributePickInSection(q.Mode, q.Line, r) {
			first, last = r.Window.First, r.Window.Last
			selected = first >= 0 && last >= first && last < len(values)
		}
		if selected {
			if err := reserve(last-first+1, 8); err != nil {
				return r, err
			}
		}
	} else {
		r.Values, r.Valid, r.Windows, r.WindowSamples = computed.Values, computed.Valid, computed.Windows, computed.WindowSamples
	}
	if selected {
		r.First = first
		// Copy only the exposed crop: a slice of values would retain the whole
		// read even for a one-sample output on a very long trace.
		r.Input = append([]float64(nil), values[first:last+1]...)
	}
	return r, nil
}

func attributeComputeSource(ctx context.Context, q attributeRequest, src attributeSourceChoice, bytesLeft *atomic.Int64) ([]attributeResultTrace, bool, attributeSpatialMetric, error) {
	f, err := attributeOpenSource(src)
	if err != nil {
		return nil, false, attributeSpatialMetric{}, err
	}
	defer f.Close()
	if err := attributeCheckSource(f, src); err != nil {
		return nil, false, attributeSpatialMetric{}, err
	}
	geometry, err := attributeSourceGeometry(ctx, src, f)
	if err != nil {
		return nil, false, attributeSpatialMetric{}, err
	}
	picks, mapView, err := attributePicks(ctx, q, src, geometry)
	if err != nil {
		return nil, mapView, attributeSpatialMetric{}, err
	}
	var spatial *attributeSpatialSource
	var metric attributeSpatialMetric
	if q.Spec.Kind.Spatial() {
		spatial, err = newAttributeSpatialSource(ctx, f, geometry, q, picks)
		if err != nil {
			return nil, mapView, metric, err
		}
		metric = spatial.metric
	}
	rows := make([]attributeResultTrace, len(picks))
	workerCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var next atomic.Int64
	var firstError error
	var fail sync.Once
	var group sync.WaitGroup
	workers := min(len(picks), max(1, min(runtime.GOMAXPROCS(0), 8)))
	if spatial != nil {
		workers = min(workers, spatial.workers)
	}
	group.Add(workers)
	for range workers {
		go func() {
			defer group.Done()
			for workerCtx.Err() == nil {
				i := int(next.Add(1) - 1)
				if i >= len(picks) {
					return
				}
				var r attributeResultTrace
				var err error
				if spatial != nil {
					r, err = attributeProcessSpatialTrace(workerCtx, spatial, src, q, picks[i], mapView, bytesLeft)
				} else {
					r, err = attributeProcessTrace(workerCtx, f, src, q, picks[i], mapView, bytesLeft)
				}
				if err != nil {
					fail.Do(func() { firstError = fmt.Errorf("道 %d：%w", picks[i].trace+1, err); cancel() })
					return
				}
				rows[i] = r
			}
		}()
	}
	group.Wait()
	if firstError != nil {
		return nil, mapView, metric, firstError
	}
	if err := ctx.Err(); err != nil {
		return nil, mapView, metric, err
	}
	if err := attributeCheckSource(f, src); err != nil {
		return nil, mapView, metric, err
	}
	return rows, mapView, metric, nil
}

func computeAttributeResult(ctx context.Context, q attributeRequest) (*attributeResult, error) {
	if err := q.Spec.Validate(); err != nil {
		return nil, err
	}
	if q.Scope == attributeSelectedVolume {
		if err := validateAttributeVolumeBounds(q.Volume); err != nil {
			return nil, err
		}
		if q.Depth || q.Sources[0].order || attributeGuided(q.Spec) {
			return nil, errors.New("选定三维范围需要有真实 IL/XL 与绝对时间轴的体或滑动属性")
		}
	}
	at := time.Now()
	r := &attributeResult{Key: q.Key, Spec: q.Spec, Mode: q.Mode, Scope: q.Scope, Line: q.Line, Sources: q.Sources,
		Paired: q.Paired, TraceOrder: q.Sources[0].order, Depth: q.Depth, Bounds: q.Bounds, Volume: q.Volume}
	r.Key.data = nil
	for side := range r.Sources {
		// Trace row identities have been captured independently below. The
		// history need not pin any old, possibly very large geometry index.
		r.Sources[side].source.geometry = nil
		r.Sources[side].source.sourceOrder = nil
	}
	for i, layer := range q.Layers {
		if layer != nil {
			r.LayerNames[i], r.LayerVersions[i] = layer.Name, layer.Version
		}
	}
	var metrics [2]attributeSpatialMetric
	var bytesLeft atomic.Int64
	bytesLeft.Store(192 << 20)
	for side, src := range q.Sources {
		if side == 1 && !q.Paired {
			break
		}
		rows, mapView, metric, err := attributeComputeSource(ctx, q, src, &bytesLeft)
		if err != nil {
			return nil, fmt.Errorf("%s：%w", src.Label, err)
		}
		if q.Scope == attributeSelectedVolume && !slices.ContainsFunc(rows, func(t attributeResultTrace) bool { return len(t.Input) > 0 }) {
			return nil, fmt.Errorf("%s：所选三维范围没有实际时间样点", src.Label)
		}
		r.Rows[side], r.IsMap = rows, r.IsMap || mapView
		metrics[side] = metric
		r.SideUnits[side] = metric.unit(q.Spec.Kind)
		r.locations[side] = make(map[attributeLocation]int, len(rows))
		for i, row := range rows {
			if _, exists := r.locations[side][row.Location]; exists {
				r.locations[side][row.Location] = -1 // an ambiguous index is never a cursor match
			} else {
				r.locations[side][row.Location] = i
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.ColorBounds = attributeResultRange(r)
	for side := range r.Rows {
		r.SideColorBounds[side] = attributeRanges(r.Spec.Kind, r.Rows[side])
	}
	r.Unit = r.SideUnits[0]
	if q.Spec.Kind.Spatial() {
		r.SpacingDescription = metrics[0].description()
		if q.Paired && metrics[0] != metrics[1] {
			r.SpacingDescription = "A：" + metrics[0].description() + "；B：" + metrics[1].description()
		}
	}
	if r.Paired {
		r.DeltaReason = attributeDeltaAvailability(ctx, r, q.CanCompare)
		if q.Spec.Kind.Spatial() && !metrics[0].comparable(metrics[1]) {
			r.DeltaReason = "A/B 属性空间尺度或二维/三维口径不同；只可并排查看，不计算差值"
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id := sha256.Sum256([]byte(fmt.Sprintf("%d|%s|%s|%v|%v|%v|%d|%v|%v", at.UnixNano(), q.Sources[0].Path, q.Sources[1].Path,
		q.Spec, q.Bounds, q.Volume, q.Line, r.LayerVersions, q.Paired)))
	r.ID, r.Elapsed = fmt.Sprintf("%x", id[:6]), time.Since(at)
	return r, nil
}

func attributeResultRange(r *attributeResult) [2]float64 {
	return attributeRanges(r.Spec.Kind, r.Rows[0], r.Rows[1])
}

func attributeRanges(kind attribute.Kind, sources ...[]attributeResultTrace) [2]float64 {
	if kind == attribute.Phase {
		return [2]float64{-180, 180}
	}
	if kind == attribute.Semblance {
		return [2]float64{0, 1}
	}
	lo, hi := math.Inf(1), math.Inf(-1)
	add := func(v float64) {
		if seismicFinite(v) {
			lo, hi = min(lo, v), max(hi, v)
		}
	}
	for _, rows := range sources {
		for _, row := range rows {
			if row.StatisticValid {
				add(row.Statistic)
			}
			for j, v := range row.Values {
				if row.Valid[j] {
					add(v)
				}
			}
		}
	}
	if !seismicFinite(lo) {
		return [2]float64{0, 1}
	}
	if kind == attribute.Envelope || kind == attribute.RMS || kind == attribute.MeanAbsolute || kind == attribute.Energy {
		return [2]float64{0, max(1e-30, hi)}
	}
	amp := max(math.Abs(lo), math.Abs(hi), 1e-30)
	return [2]float64{-amp, amp}
}

func (r *attributeResult) rowAt(side int, p attributeLocation) *attributeResultTrace {
	if r == nil || side < 0 || side >= len(r.Rows) {
		return nil
	}
	if i, ok := r.locations[side][p]; ok && i >= 0 {
		return &r.Rows[side][i]
	}
	return nil
}

// Project one actual seismic line alongside a cached surface. A map retains
// windows and scalars for all locations, not a duplicate input amplitude
// volume. Navigation may fetch the newly selected line once; it must not
// re-run the attribute or overwrite the frozen result geometry/window.
func loadAttributeMapLine(ctx context.Context, r *attributeResult, mode int, line int32) (map[attributeLocation]attributeResultTrace, error) {
	if r == nil || !r.IsMap || mode < 0 || mode > 1 {
		return nil, errors.New("当前结果没有可投影的属性平面图")
	}
	src := r.Sources[0]
	f, err := attributeOpenSource(src)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err := attributeCheckSource(f, src); err != nil {
		return nil, err
	}
	// Keep the second, per-view cache bounded independently of result count.
	budget := 64 << 20
	out := make(map[attributeLocation]attributeResultTrace)
	for i, row := range r.Rows[0] {
		if i&127 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !attributePickInSection(mode, line, row) || r.rowAt(0, row.Location) == nil {
			continue
		}
		budget -= 8 * row.Clock.SampleCount
		if budget < 0 {
			return nil, errors.New("当前线的原始波形超过平面图导航的 64 MiB 读取上限")
		}
		if row.First != 0 || len(row.Input) != row.Clock.SampleCount {
			row.Input, err = readAttributeInputSamples(f, row.Trace, 0, row.Clock.SampleCount-1)
			if err != nil {
				return nil, err
			}
			row.First = 0
		}
		out[row.Location] = row
	}
	if len(out) == 0 {
		return nil, errors.New("属性平面图在所选线无可核实的原始地震道")
	}
	if err := attributeCheckSource(f, src); err != nil {
		return nil, err
	}
	return out, ctx.Err()
}

func (r *attributeResultTrace) sampleAt(timeUS int64) (input, value float64, window attribute.Window, inputOK, valueOK bool) {
	if r == nil {
		return 0, 0, window, false, false
	}
	i := r.indexAt(timeUS)
	if i >= 0 && i < len(r.Input) && seismicFinite(r.Input[i]) {
		input, inputOK = r.Input[i], true
	}
	if i >= 0 && i < len(r.Values) && r.Valid[i] {
		value, valueOK = r.Values[i], true
	}
	if i >= 0 && i < len(r.Windows) {
		window = r.Windows[i]
	} else if r.StatisticValid || r.Window.Count > 0 {
		value, valueOK, window = r.Statistic, r.StatisticValid, r.Window
	}
	return
}

func (r *attributeResultTrace) indexAt(timeUS int64) int {
	if r.Clock.IntervalUS > 0 && r.First >= 0 {
		dt := int64(r.Clock.IntervalUS)
		first := r.Clock.OriginUS + int64(r.First)*dt
		count := max(len(r.Input), len(r.Values))
		if count > 0 && timeUS >= first && timeUS <= first+int64(count-1)*dt {
			return int(math.Round(float64(timeUS-first) / float64(dt)))
		}
	}
	return -1
}

func (r *attributeResultTrace) spatialQualityAt(timeUS int64) (confidence float64, support int, available bool) {
	if r == nil {
		return math.NaN(), 0, false
	}
	if i := r.indexAt(timeUS); i >= 0 && i < len(r.SpatialCount) {
		return float64(r.Confidence[i]), int(r.SpatialCount[i]), true
	}
	if r.StatisticSpatialCount > 0 {
		return r.StatisticConfidence, r.StatisticSpatialCount, true
	}
	return math.NaN(), 0, false
}

func attributeDeltaAvailability(ctx context.Context, r *attributeResult, geometryCompatible bool) string {
	if !geometryCompatible {
		return "A/B 缺少可核实的共同几何；可并排查看，不能计算属性差值"
	}
	for p, i := range r.locations[0] {
		if j, ok := r.locations[1][p]; ok {
			if i < 0 || j < 0 {
				return "A/B 存在重复的真实位置；不能唯一确定属性配对"
			}
		}
	}
	for i, a := range r.Rows[0] {
		if i&127 == 0 && ctx.Err() != nil {
			return "属性配对已取消"
		}
		if b := r.rowAt(1, a.Location); b != nil {
			if attributeGuided(r.Spec) {
				if a.StatisticValid && b.StatisticValid && attributeSameWindow(a.Window, b.Window) {
					return ""
				}
			} else if attributeCommonValidSample(ctx, &a, b, r.Spec.Mode == attribute.Sliding) {
				return ""
			}
		}
	}
	return "A/B 没有真实配对且共同有效的属性样点或取窗；不能计算属性差值"
}

func attributeCommonValidSample(ctx context.Context, a, b *attributeResultTrace, matchWindows bool) bool {
	if !attributeClocksAligned(a.Clock, b.Clock) || a.First < 0 || b.First < 0 || len(a.Values) == 0 || len(b.Values) == 0 {
		return false
	}
	a0, b0 := attributeTraceStart(a), attributeTraceStart(b)
	lo, hi := max(a0, b0), min(attributeTraceEnd(a), attributeTraceEnd(b))
	dt := int64(a.Clock.IntervalUS)
	for ms := lo; ms <= hi; ms += dt {
		i, j := int((ms-a0)/dt), int((ms-b0)/dt)
		if i&1023 == 0 && ctx.Err() != nil {
			return false
		}
		if a.Valid[i] && b.Valid[j] && (!matchWindows || attributeSameWindow(a.Windows[i], b.Windows[j])) {
			return true
		}
	}
	return false
}

func attributeTraceStart(row *attributeResultTrace) int64 {
	return row.Clock.OriginUS + int64(row.First)*int64(row.Clock.IntervalUS)
}

func attributeTraceEnd(row *attributeResultTrace) int64 {
	return attributeTraceStart(row) + int64(len(row.Values)-1)*int64(row.Clock.IntervalUS)
}

func attributeClocksAligned(a, b segy.TraceSampleClock) bool {
	return a.IntervalUS > 0 && a.IntervalUS == b.IntervalUS && (a.OriginUS-b.OriginUS)%int64(a.IntervalUS) == 0
}

func (r *attributeResult) differenceAt(location attributeLocation, timeUS int64) (float64, bool) {
	if !r.Paired || r.DeltaReason != "" {
		return 0, false
	}
	a, b := r.rowAt(0, location), r.rowAt(1, location)
	if a == nil || b == nil {
		return 0, false
	}
	if attributeGuided(r.Spec) {
		if !a.StatisticValid || !b.StatisticValid || !attributeSameWindow(a.Window, b.Window) {
			return 0, false
		}
		return attribute.Difference(r.Spec.Kind, a.Statistic, b.Statistic)
	}
	if !attributeClocksAligned(a.Clock, b.Clock) {
		return 0, false
	}
	_, av, aw, _, aok := a.sampleAt(timeUS)
	_, bv, bw, _, bok := b.sampleAt(timeUS)
	if !aok || !bok || (r.Spec.Mode == attribute.Sliding && !attributeSameWindow(aw, bw)) {
		return 0, false
	}
	return attribute.Difference(r.Spec.Kind, av, bv)
}

func attributeSameWindow(a, b attribute.Window) bool {
	return a.Count > 0 && b.Count > 0 && a.TopMS == b.TopMS && a.BottomMS == b.BottomMS
}

func (r *attributeResult) DefaultFilename(side int) string {
	if r == nil {
		return "attribute.sgy"
	}
	src := r.Sources[0]
	if side == 1 && r.Paired {
		src = r.Sources[1]
	}
	stem := numericalExportInputStem(src.Path)
	params := string(r.Spec.Mode)
	switch r.Spec.Mode {
	case attribute.Sliding:
		params = fmt.Sprintf("rms-%gms-min%d", r.Spec.WindowMS, r.Spec.MinValid)
	case attribute.Along:
		params = fmt.Sprintf("along-%+g_%+gms-min%d", r.Spec.TopOffsetMS, r.Spec.BottomOffsetMS, r.Spec.MinValid)
	case attribute.Between:
		params = fmt.Sprintf("between-min%d", r.Spec.MinValid)
	default:
		if r.Spec.Kind != attribute.Envelope {
			params = fmt.Sprintf("threshold-%g", r.Spec.MinEnvelopeFraction)
		}
	}
	if r.Spec.Kind.Spatial() {
		params = fmt.Sprintf("%s-r%d-w%g-d%g-c%g", r.Spec.Mode, r.Spec.NeighborhoodRadius, r.Spec.WindowMS, r.Spec.MaxDip, r.Spec.MinConfidence)
	}
	if side == 2 {
		params += "-AminusB"
	}
	ext := ".sgy"
	if attributeGuided(r.Spec) {
		ext = ".csv"
	}
	return fmt.Sprintf("%s_%s_%s_%s%s", cleanNumericalExportStem(stem, 50), r.Spec.Kind, cleanNumericalExportStem(params, 42), r.ID, ext)
}

func (r *attributeResult) unitFor(side int) string {
	if side >= 0 && side < len(r.SideUnits) && r.SideUnits[side] != "" {
		return r.SideUnits[side]
	}
	if r.Unit != "" {
		return r.Unit
	}
	return r.Spec.Kind.Unit()
}

func exportAttributeResult(ctx context.Context, path string, result *attributeResult, side int) error {
	if result == nil || side < 0 || side > 2 || (side != 0 && !result.Paired) || (side == 2 && result.DeltaReason != "") {
		return errors.New("属性结果或配对差值尚不可导出")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fileSide := side
	if side == 2 {
		fileSide = 0
	}
	rows, source := result.Rows[fileSide], result.Sources[fileSide]
	f, err := attributeOpenSource(source)
	if err != nil {
		return err
	}
	defer f.Close()
	check := func() error {
		if err := attributeCheckSource(f, source); err != nil {
			return err
		}
		if side == 2 {
			other := result.Sources[1]
			info, err := os.Stat(other.Path)
			if err != nil || !os.SameFile(info, other.source.identity) || info.Size() != other.source.identity.Size() || !info.ModTime().Equal(other.source.identity.ModTime()) {
				return errors.New("B 属性输入发生变化，不能发布差值")
			}
			if other.source.generated != nil {
				return other.source.generated.SourceUnchanged()
			}
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	if attributeGuided(result.Spec) {
		return exportAttributeCSV(ctx, path, result, side, rows, check)
	}
	if !segy.NumericalSEGYSuffix(path) || len(rows) == 0 {
		return errors.New("属性剖面需要真实道和 .sgy / .segy 文件名")
	}
	ns := len(rows[0].Values)
	traces := make([]segy.NumericalExportTrace, len(rows))
	for i, row := range rows {
		if row.First < 0 || ns < 1 || len(row.Values) != ns || row.Clock.IntervalUS != f.Info.SampleIntervalUS {
			return errors.New("所选道在当前范围内的真实样点数或间隔不同；请选共同窗口或完整记录后再导出，不补零或删道")
		}
		traces[i] = segy.NumericalExportTrace{Trace: row.Trace, First: row.First}
	}
	var geomIL, geomXL int
	if !source.order {
		geomIL, geomXL = source.mapBytes.il, source.mapBytes.xl
	}
	readValues := func(i int) ([]float64, error) {
		row := rows[i]
		if side != 2 {
			// The numerical kernel supplies NaN for the same invalid mask
			// that the GUI sees. Never use the color or normalized display.
			return row.Values, nil
		}
		values := make([]float64, len(row.Values))
		for j := range values {
			t := row.Clock.OriginUS + int64(row.First+j)*int64(row.Clock.IntervalUS)
			values[j] = math.NaN()
			if v, ok := result.differenceAt(row.Location, t); ok {
				values[j] = v
			}
		}
		return values, nil
	}
	sourceCode := compareExportSourceFormat(f, source.source)
	format, err := attributeOutputFormat(ctx, sourceCode, len(rows), readValues)
	if err != nil {
		return err
	}
	provenance := fmt.Sprintf("attribute/v1 id=%s kind=%s unit=%s; source=%s; mode=%s; range=%v; windowMS=%g; threshold=%g; minValid=%d; derived=%d; sampleFormat=%d (missing=IEEE NaN)",
		result.ID, result.Spec.Kind, result.unitFor(fileSide), filepath.Base(source.Path), result.Spec.Mode, result.Bounds,
		result.Spec.WindowMS, result.Spec.MinEnvelopeFraction, result.Spec.MinValid, side, format) + attributeSpatialProvenance(result.Spec, result.SpacingDescription)
	if result.Scope == attributeSelectedVolume {
		provenance += fmt.Sprintf("; volume=IL/XL/absolute-us %v", result.Volume)
	}
	return f.ExportNumericalSection(ctx, path, segy.NumericalSectionExportOptions{
		Traces: traces, SampleCount: ns, SampleFormat: format, SourceFormatCode: sourceCode,
		GeometryInlineByte: geomIL, GeometryCrosslineByte: geomXL, TraceOrder: source.order, Provenance: provenance,
		OriginalStem: numericalExportInputStem(source.Path), CheckCurrent: check,
		ReadValues: readValues,
	})
}

// Attribute outputs are floating-point quantities even for integer inputs.
// Preserve valid zeros and invalid masks separately; never attempt to store
// NaN in IBM32, or a finite nonzero result as rounded IEEE32 zero by default.
func attributeOutputFormat(ctx context.Context, sourceCode, n int, read func(int) ([]float64, error)) (segy.ExportSampleFormat, error) {
	f, err := segy.ResolveExportSampleFormat(segy.ExportFormatSource, sourceCode)
	if err != nil || f == segy.ExportFormatIEEE64 {
		return f, err
	}
	missing, needs64FromIEEE, needs64FromIBM := false, false, false
	for i := 0; i < n; i++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		values, err := read(i)
		if err != nil {
			return 0, err
		}
		for _, x := range values {
			if !seismicFinite(x) {
				missing = true
				continue
			}
			if x == 0 {
				continue
			}
			abs := math.Abs(x)
			needs64FromIEEE = needs64FromIEEE || abs > math.MaxFloat32 || float32(x) == 0
			// Conservative exact constant edges of normalized IBM short floats.
			needs64FromIBM = needs64FromIBM || abs < math.Ldexp(1, -260) || abs > math.Ldexp(float64(0xffffff), 228)
		}
	}
	if f == segy.ExportFormatIBM32 && missing {
		f = segy.ExportFormatIEEE32
	}
	if f == segy.ExportFormatIBM32 && needs64FromIBM || f == segy.ExportFormatIEEE32 && needs64FromIEEE {
		f = segy.ExportFormatIEEE64
	}
	return f, nil
}

func attributeCSVRecord(result *attributeResult, side int, row attributeResultTrace) []string {
	num := func(v float64) string {
		if !seismicFinite(v) {
			return ""
		}
		return strconv.FormatFloat(v, 'g', -1, 64)
	}
	loc := [2]string{}
	if row.Mapped {
		loc = [2]string{strconv.FormatInt(int64(row.Location.IL), 10), strconv.FormatInt(int64(row.Location.XL), 10)}
	}
	v, valid := row.Statistic, row.StatisticValid
	if side == 2 {
		v, valid = result.differenceAt(row.Location, 0)
	}
	if !valid {
		v = math.NaN()
	}
	input := filepath.Base(result.Sources[0].Path)
	if side == 1 {
		input = filepath.Base(result.Sources[1].Path)
	} else if side == 2 {
		input += " / " + filepath.Base(result.Sources[1].Path)
	}
	return []string{loc[0], loc[1], strconv.FormatInt(row.OriginalTrace+1, 10), num(row.Window.RequestedTopMS), num(row.Window.RequestedBottomMS),
		num(row.Window.TopMS), num(row.Window.BottomMS), strconv.Itoa(row.Window.Count), num(v), result.unitFor(side), strconv.FormatBool(valid),
		result.ID, string(result.Spec.Kind), string(result.Spec.Mode), result.LayerNames[0], result.LayerVersions[0], result.LayerNames[1], result.LayerVersions[1],
		input, "absolute_time_ms", num(result.Spec.TopOffsetMS), num(result.Spec.BottomOffsetMS), strconv.Itoa(result.Spec.MinValid), strconv.Itoa(row.Clock.IntervalUS),
		strconv.Itoa(row.StatisticSpatialCount), num(row.StatisticConfidence), attributeSpatialProvenance(result.Spec, result.SpacingDescription)}
}

func exportAttributeCSV(ctx context.Context, target string, result *attributeResult, side int, rows []attributeResultTrace, check func() error) error {
	if !strings.EqualFold(filepath.Ext(target), ".csv") {
		return errors.New("沿层与层间统计请使用 .csv 文件名")
	}
	if _, err := os.Lstat(target); err == nil {
		return errors.New("目标文件已存在，请改名；属性导出不覆盖已有文件")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(target), ".attribute-*.csv.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	header := []string{"inline", "crossline", "physical_trace_1based", "requested_top_ms", "requested_bottom_ms", "top_ms", "bottom_ms", "valid_sample_count",
		"attribute_value", "unit", "valid", "result_id", "attribute", "mode", "top_or_reference_layer", "top_version", "bottom_layer", "bottom_version",
		"input", "coordinate_domain", "top_offset_ms", "bottom_offset_ms", "minimum_valid_requested", "sampling_interval_us",
		"spatial_support_count", "semblance_confidence", "spatial_parameters"}
	w := csv.NewWriter(out)
	if err := w.Write(header); err != nil {
		return err
	}
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := w.Write(attributeCSVRecord(result, side, row)); err != nil {
			return err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	in, err := os.Open(out.Name())
	if err != nil {
		return err
	}
	defer in.Close()
	reader := csv.NewReader(in)
	verify := func(expected []string) error {
		got, err := reader.Read()
		if err != nil {
			return err
		}
		if len(got) != len(expected) {
			return errors.New("属性 CSV 回读列数不一致")
		}
		for j := range got {
			if got[j] != expected[j] {
				return errors.New("属性 CSV 回读内容不一致")
			}
		}
		return ctx.Err()
	}
	if err := verify(header); err != nil {
		return err
	}
	for _, row := range rows {
		if err := verify(attributeCSVRecord(result, side, row)); err != nil {
			return err
		}
	}
	if _, err := reader.Read(); !errors.Is(err, io.EOF) {
		return errors.New("属性 CSV 回读道数不一致")
	}
	if err := in.Close(); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Link(out.Name(), target)
}
