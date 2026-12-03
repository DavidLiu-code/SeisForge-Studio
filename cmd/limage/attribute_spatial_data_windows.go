//go:build windows

package main

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/attribute"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/display"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
)

type attributeSpatialMetric struct {
	metres, planar, traceOrder bool
	metresPerUnit              float64
	xlSpacingM, ilSpacingM     float64 // explicit unit-bearing directional SEG-Y text declarations
}

func (m attributeSpatialMetric) measuredXY() bool { return m.metres && m.metresPerUnit > 0 }

func (m attributeSpatialMetric) comparable(n attributeSpatialMetric) bool {
	return m.metres == n.metres && m.planar == n.planar && (m.metres || m.traceOrder == n.traceOrder)
}

func (m attributeSpatialMetric) unit(kind attribute.Kind) string {
	space := "网格步"
	if m.metres {
		space = "m"
	} else if !m.planar {
		space = "道"
	}
	switch {
	case kind == attribute.Dip:
		return "ms/" + space
	case kind == attribute.Semblance:
		return "无量纲"
	case kind.Curvature() && kind.Structural():
		return "ms/" + space + "²"
	case kind.Curvature():
		return "振幅/" + space + "²"
	default:
		return kind.Unit()
	}
}

func (m attributeSpatialMetric) description() string {
	axis := "三维 IL/XL 双方向"
	if !m.planar {
		axis = "二维沿线方向"
	}
	if m.measuredXY() {
		return axis + " · 实际 CDP XY（应用坐标标量，统一为 m）"
	}
	if m.metres {
		return fmt.Sprintf("%s · SEG-Y 卷头声明间距（XL=%g m，IL=%g m；0 表示单线固定轴）", axis, m.xlSpacingM, m.ilSpacingM)
	}
	return axis + " · 未验证可信 XY；使用实际网格／道序步长，不假定米"
}

type attributeSpatialCell struct{ i, j int }

type attributeSpatialNeighbor struct {
	cell     attributeSpatialCell
	location attributeLocation
	id       int64
	x, y     float64 // metric displacement in the selected Inline/Crossline basis
	row      *attributeSpatialTrace
}

type attributeSpatialTrace struct {
	id    int64
	clock segy.TraceSampleClock
	x, y  float64
	xy    bool
	data  []float64
}

// Cache only read-only trace data from the current task. Full traces provide
// genuine time halo, but the LRU keeps resident source data bounded; no work
// depends on current plot dimensions and no full volume is copied into memory.
type attributeSpatialSource struct {
	f              *segy.File
	g              *segy.GeometryIndex
	metric         attributeSpatialMetric
	radius         int
	workers        int
	ilStep, xlStep float64
	lookup         map[attributeSpatialCell]int64 // only the requested spatial bounding rectangle plus halo
	mu             sync.Mutex
	cache          map[int64]*list.Element
	lru            list.List
	bytes          int
}

func attributeSpatialIndex(g *segy.GeometryIndex, p attributeLocation) (out attributeSpatialCell, ok bool) {
	i := sort.Search(len(g.InlineValues), func(i int) bool { return g.InlineValues[i] >= p.IL })
	j := sort.Search(len(g.CrosslineValues), func(j int) bool { return g.CrosslineValues[j] >= p.XL })
	return attributeSpatialCell{i, j}, i < len(g.InlineValues) && j < len(g.CrosslineValues) && g.InlineValues[i] == p.IL && g.CrosslineValues[j] == p.XL
}

func newAttributeSpatialSource(ctx context.Context, f *segy.File, g *segy.GeometryIndex, q attributeRequest, picks []compareExportPick) (*attributeSpatialSource, error) {
	if g == nil || g.Rows() < 1 || g.Cols() < 1 || len(picks) == 0 {
		return nil, errors.New("空间属性需要已建立的真实剖面几何")
	}
	if q.Depth {
		return nil, errors.New("当前没有可信时深转换，空间时间窗和视倾角不能以 ms 计算")
	}
	radius := q.Spec.NeighborhoodRadius
	if radius == 0 {
		radius = 1
		if g.Rows() < 2 || g.Cols() < 2 {
			radius = 2 // enough directional context at a real line boundary
		}
	}
	s := &attributeSpatialSource{f: f, g: g, radius: radius, cache: make(map[int64]*list.Element),
		metric: attributeSpatialMetric{planar: g.Rows() > 1 && g.Cols() > 1, traceOrder: !picks[0].mapped}}
	if !s.metric.planar && (q.Spec.Kind == attribute.StructuralCurvatureMin || q.Spec.Kind == attribute.AmplitudeCurvatureMin) {
		return nil, errors.New("二维测线只有一个带符号方向曲率；请选择“最大／沿线”项，不伪造第二个主分量")
	}
	maxWindowBytes := min(2*radius+1, g.Rows()) * min(2*radius+1, g.Cols()) * max(f.Info.SamplesPerTrace, 1) * 8
	if maxWindowBytes > 64<<20 {
		return nil, errors.New("单点空间邻域的真实时间上下文超过 64 MiB；请减小邻域半径")
	}
	s.workers = min(8, (128<<20)/max(1, maxWindowBytes))
	s.ilStep, s.xlStep = display.KnownGridStep(g.InlineValues), display.KnownGridStep(g.CrosslineValues)
	if h, err := f.ReadBinaryHeader(); err == nil && (h.MeasurementSystem == 1 || h.MeasurementSystem == 2) {
		s.metric.metresPerUnit = 1
		if h.MeasurementSystem == 2 {
			s.metric.metresPerUnit = .3048
		}
		// Require at least two distinct measured positions in the used source.
		// Unknown or constant XY is not silently interpreted as (0,0) metres.
		var firstX, firstY float64
		first := false
		for k := 0; k < min(32, len(g.TraceNumbers)); k++ {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			i := k * (len(g.TraceNumbers) - 1) / max(1, min(32, len(g.TraceNumbers))-1)
			c, err := f.ReadTraceCoordinate(g.TraceNumbers[i], segy.DefaultCoordinateSpec())
			if err != nil || !c.Valid || c.Units != 1 {
				continue
			}
			if first && math.Hypot(c.X-firstX, c.Y-firstY) > 0 {
				s.metric.metres = true
				break
			}
			firstX, firstY, first = c.X, c.Y, true
		}
	}
	// If XY could not be verified, a textual declaration supports physical
	// derivatives only when each varying label axis also supports a grid.
	// In particular, a nominal spacing cannot convert arbitrary trace IDs
	// or an unknown number of missing positions into measured metres.
	if !s.metric.metres && picks[0].mapped && f.Info.ExtendedTextHeaders >= 0 && f.Info.ExtendedTextHeaders <= 64 {
		if headers, err := f.ReadTextHeaders(); err == nil {
			xl, x := displayDeclaredSpacing(headers, 0)
			il, y := displayDeclaredSpacing(headers, 1)
			if (g.Cols() == 1 || x && s.xlStep > 0) && (g.Rows() == 1 || y && s.ilStep > 0) && (g.Rows() > 1 || g.Cols() > 1) {
				s.metric.metres, s.metric.metresPerUnit = true, 0
				if g.Cols() > 1 {
					s.metric.xlSpacingM = xl
				}
				if g.Rows() > 1 {
					s.metric.ilSpacingM = il
				}
			}
		}
	}
	// The shared exact-bin lookup is fast on ordinary dense geometry. On
	// sparse/duplicated layouts build a request-bounded unique-cell lookup
	// instead; duplicates never pick an arbitrary seismic trace.
	if g.DuplicateCount > 0 || int64(g.Rows())*int64(g.Cols()) > 8_000_000 {
		lo, hi := attributeSpatialCell{g.Rows(), g.Cols()}, attributeSpatialCell{-1, -1}
		for _, p := range picks {
			if cell, ok := attributeSpatialIndex(g, attributeLocation{p.il, p.xl}); ok {
				lo.i, lo.j, hi.i, hi.j = min(lo.i, cell.i-radius), min(lo.j, cell.j-radius), max(hi.i, cell.i+radius), max(hi.j, cell.j+radius)
			}
		}
		s.lookup = make(map[attributeSpatialCell]int64)
		for j := 0; j < min(len(g.TraceNumbers), len(g.RowOfTrace), len(g.ColOfTrace)); j++ {
			if j%1024 == 0 && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			cell := attributeSpatialCell{int(g.RowOfTrace[j]), int(g.ColOfTrace[j])}
			if cell.i < lo.i || cell.i > hi.i || cell.j < lo.j || cell.j > hi.j {
				continue
			}
			if _, dup := s.lookup[cell]; dup {
				s.lookup[cell] = -1
				continue
			}
			if len(s.lookup) >= 1_000_000 {
				return nil, errors.New("空间邻域索引超过上限；请选择较小范围")
			}
			s.lookup[cell] = g.TraceNumbers[j]
		}
	}
	return s, ctx.Err()
}

func (s *attributeSpatialSource) traceAt(cell attributeSpatialCell) (int64, bool) {
	if cell.i < 0 || cell.j < 0 || cell.i >= s.g.Rows() || cell.j >= s.g.Cols() {
		return 0, false
	}
	if s.lookup != nil {
		id, ok := s.lookup[cell]
		return id, ok && id >= 0
	}
	return s.g.TraceAt(s.g.InlineValues[cell.i], s.g.CrosslineValues[cell.j])
}

func (s *attributeSpatialSource) trace(ctx context.Context, id int64) (*attributeSpatialTrace, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if hit := s.cache[id]; hit != nil {
		s.lru.MoveToFront(hit)
		s.mu.Unlock()
		return hit.Value.(*attributeSpatialTrace), nil
	}
	s.mu.Unlock()
	clock, err := s.f.ExportTraceSampleClock(id)
	if err != nil {
		return nil, err
	}
	r := &attributeSpatialTrace{id: id, clock: clock}
	r.data, err = readAttributeInputSamples(s.f, id, 0, clock.SampleCount-1)
	if err != nil {
		return nil, err
	}
	if s.metric.measuredXY() {
		c, e := s.f.ReadTraceCoordinate(id, segy.DefaultCoordinateSpec())
		if e != nil {
			return nil, e
		}
		if c.Valid && c.Units == 1 {
			r.x, r.y, r.xy = c.X*s.metric.metresPerUnit, c.Y*s.metric.metresPerUnit, true
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if hit := s.cache[id]; hit != nil {
		s.lru.MoveToFront(hit)
		return hit.Value.(*attributeSpatialTrace), nil
	}
	const budget = 24 << 20
	for s.bytes+len(r.data)*8 > budget && s.lru.Len() > 0 {
		tail := s.lru.Back()
		item := tail.Value.(*attributeSpatialTrace)
		s.bytes -= len(item.data) * 8
		delete(s.cache, item.id)
		s.lru.Remove(tail)
	}
	// Each individual readable SEG-Y trace is well below the cache budget.
	s.cache[id] = s.lru.PushFront(r)
	s.bytes += len(r.data) * 8
	return r, nil
}

func (s *attributeSpatialSource) neighbors(ctx context.Context, mode int, p attributeLocation, center *attributeSpatialTrace) ([]attributeSpatialNeighbor, float64, error) {
	anchor, ok := attributeSpatialIndex(s.g, p)
	id, unique := s.traceAt(anchor)
	if !ok || !unique || id != center.id || s.metric.measuredXY() && !center.xy {
		return nil, 0, nil
	}
	// XL increases horizontally on an Inline; IL increases horizontally on
	// a Crossline. A true 2D line always uses its sole varying grid axis.
	var alongIL bool
	if s.g.Cols() == 1 || s.g.Rows() > 1 && mode == 1 {
		alongIL = true
	}
	neighbors := make([]attributeSpatialNeighbor, 0, (2*s.radius+1)*(2*s.radius+1))
	bestRank, axisX, axisY := math.MaxInt, 0.0, 0.0
	for i := max(0, anchor.i-s.radius); i <= min(s.g.Rows()-1, anchor.i+s.radius); i++ {
		for j := max(0, anchor.j-s.radius); j <= min(s.g.Cols()-1, anchor.j+s.radius); j++ {
			gridX, gridY := float64(j-anchor.j), float64(i-anchor.i)
			if s.xlStep > 0 {
				gridX = float64(int64(s.g.CrosslineValues[j])-int64(s.g.CrosslineValues[anchor.j])) / s.xlStep
			}
			if s.ilStep > 0 {
				gridY = float64(int64(s.g.InlineValues[i])-int64(s.g.InlineValues[anchor.i])) / s.ilStep
			}
			if math.Abs(gridX) > float64(s.radius) || math.Abs(gridY) > float64(s.radius) {
				continue // an entirely missing known grid rank is not closed up
			}
			cell := attributeSpatialCell{i, j}
			id, ok := s.traceAt(cell)
			if !ok {
				continue
			}
			row, err := s.trace(ctx, id)
			if err != nil {
				return nil, 0, err
			}
			if s.metric.measuredXY() && !row.xy {
				continue
			}
			if s.metric.metres && !s.metric.measuredXY() {
				gridX *= s.metric.xlSpacingM
				gridY *= s.metric.ilSpacingM
			}
			x, y := gridX, gridY
			if alongIL {
				x, y = y, x
			}
			if s.metric.measuredXY() {
				a, b := x, y
				x, y = row.x-center.x, row.y-center.y
				if id != center.id && x == 0 && y == 0 {
					continue // no fabricated extra support at a duplicate coordinate
				}
				if rank := int(math.Abs(a)); b == 0 && rank > 0 && rank < bestRank {
					bestRank, axisX, axisY = rank, x*math.Copysign(1, a), y*math.Copysign(1, a)
				}
			}
			neighbors = append(neighbors, attributeSpatialNeighbor{cell: cell, location: attributeLocation{s.g.InlineValues[i], s.g.CrosslineValues[j]}, id: id, row: row, x: x, y: y})
		}
	}
	ref := 1.0
	if s.metric.measuredXY() {
		if bestRank == math.MaxInt { // requested direction has no measured neighboring cell
			return nil, 0, nil
		}
		length := math.Hypot(axisX, axisY)
		ref = length / float64(bestRank)
		ux, uy := axisX/length, axisY/length
		for i := range neighbors {
			n := &neighbors[i]
			n.x, n.y = ux*n.x+uy*n.y, -uy*n.x+ux*n.y
			if !s.metric.planar {
				n.y = 0
			}
		}
	}
	if s.metric.metres {
		positions := make(map[[2]float64]int, len(neighbors))
		for _, n := range neighbors {
			positions[[2]float64{n.x, n.y}]++
		}
		kept := neighbors[:0]
		for _, n := range neighbors {
			if positions[[2]float64{n.x, n.y}] == 1 {
				kept = append(kept, n)
			}
		}
		neighbors = kept
	} else if s.metric.metres {
		ref = s.metric.xlSpacingM
		if alongIL {
			ref = s.metric.ilSpacingM
		}
	}
	return neighbors, ref, nil
}

func attributeSpatialSample(row *attributeSpatialTrace, ms float64) (float64, bool) {
	return attribute.InterpolateAtMS(attribute.Trace{Values: row.data, OriginUS: row.clock.OriginUS, IntervalUS: row.clock.IntervalUS}, ms)
}

func attributeSpatialFit(points []attribute.SurfacePoint, planar bool, kind attribute.Kind, minTraces int) (float64, int, bool) {
	var fit attribute.CurvatureResult
	var ok bool
	if len(points) < minTraces {
		return 0, len(points), false
	}
	if planar {
		fit, ok = attribute.FitCurvature(points, 0, 0)
	} else {
		fit, ok = attribute.FitCurvature1D(points, 0)
	}
	value := fit.Maximum
	if kind == attribute.StructuralCurvatureMin || kind == attribute.AmplitudeCurvatureMin {
		value = fit.Minimum
	}
	if !ok {
		// Support and rank are different diagnostics: several usable points
		// may still fail to span a plane or a complete quadratic fit.
		return 0, len(points), false
	}
	return value, fit.Count, ok && seismicFinite(value)
}

func attributeProcessSpatialTrace(ctx context.Context, s *attributeSpatialSource, src attributeSourceChoice, q attributeRequest, pick compareExportPick, mapView bool, bytesLeft *atomic.Int64) (attributeResultTrace, error) {
	p := q.Spec
	r := attributeResultTrace{Location: attributeLocation{pick.il, pick.xl}, Coordinate: pick.xl, Trace: pick.trace,
		OriginalTrace: src.originalTrace(pick.trace), Mapped: pick.mapped, First: -1, Statistic: math.NaN(), StatisticConfidence: math.NaN(),
		Window: attribute.Window{First: -1, Last: -1, TopMS: math.NaN(), BottomMS: math.NaN(), RequestedTopMS: math.NaN(), RequestedBottomMS: math.NaN()}}
	if q.Mode == 1 {
		r.Coordinate = pick.il
	}
	center, err := s.trace(ctx, pick.trace)
	if err != nil {
		return r, err
	}
	r.Clock = center.clock
	first, last, selected := attributeTraceWindow(q, r.Clock)
	if !selected && !attributeGuided(p) {
		return r, nil
	}
	neighbors, ref, err := s.neighbors(ctx, q.Mode, r.Location, center)
	if err != nil {
		return r, err
	}
	window := p.WindowMS
	if window == 0 {
		window = 24
	}
	minSupport := p.MinTraces
	if minSupport == 0 {
		minSupport = 3
		if s.metric.planar && p.Kind.Curvature() {
			minSupport = 6
		}
	}
	reserve := func(n, size int) error {
		if bytesLeft.Add(-int64(n)*int64(size)) < 0 {
			return errors.New("空间属性结果超过 192 MiB 上限；请缩小计算范围")
		}
		return nil
	}
	if attributeGuided(p) {
		r.ReferenceMS, r.ReferenceOK = attributeLayerTime(q.Layers[0], src, r)
		if r.ReferenceOK {
			// An Along curvature fits an existing interpretation surface, not
			// a scalar histogram of the earlier along-layer RMS input window.
			centerMS := r.ReferenceMS + p.TopOffsetMS
			local := make([]attribute.SurfacePoint, 0, len(neighbors))
			if _, ok := attributeSpatialSample(center, centerMS); ok {
				for _, n := range neighbors {
					row := attributeResultTrace{Location: n.location, Mapped: pick.mapped, OriginalTrace: src.originalTrace(n.id)}
					ms, valid := attributeLayerTime(q.Layers[0], src, row)
					if !valid {
						continue
					}
					ms += p.TopOffsetMS
					amplitude, usable := attributeSpatialSample(n.row, ms)
					if !usable {
						continue
					}
					z := amplitude
					if p.Kind.Structural() {
						z = ms
					}
					local = append(local, attribute.SurfacePoint{X: n.x, Y: n.y, Z: z})
				}
			}
			val, count, ok := attributeSpatialFit(local, s.metric.planar, p.Kind, minSupport)
			r.Statistic, r.StatisticValid, r.StatisticSpatialCount = math.NaN(), ok, count
			if ok {
				r.Statistic = val
			}
			r.Window = attributeSpatialCenterWindow(center, centerMS, window)
		}
		if mapView && !attributePickInSection(q.Mode, q.Line, r) {
			first, last = r.Window.First, r.Window.Last
			selected = first >= 0 && last >= first && last < len(center.data)
		}
		if selected {
			if err := reserve(last-first+1, 8); err != nil {
				return r, err
			}
			r.First, r.Input = first, append([]float64(nil), center.data[first:last+1]...)
		}
		return r, ctx.Err()
	}
	ns := last - first + 1
	if err := reserve(ns, 25); err != nil { // input+output+mask+confidence+support count
		return r, err
	}
	r.First, r.Input = first, append([]float64(nil), center.data[first:last+1]...)
	r.Values, r.Valid, r.Confidence, r.SpatialCount = make([]float64, ns), make([]bool, ns), make([]float32, ns), make([]int32, ns)
	traces := make([]attribute.NeighborTrace, len(neighbors))
	for i, n := range neighbors {
		traces[i] = attribute.NeighborTrace{Offset: n.x, OffsetY: n.y,
			Trace: attribute.Trace{Values: n.row.data, OriginUS: n.row.clock.OriginUS, IntervalUS: n.row.clock.IntervalUS}}
	}
	for i := range ns {
		r.Values[i], r.Confidence[i] = math.NaN(), float32(math.NaN())
		if err := ctx.Err(); err != nil {
			return r, err
		}
		if !seismicFinite(r.Input[i]) || len(traces) < minSupport || ref <= 0 {
			continue
		}
		ms := float64(r.Clock.OriginUS+int64(first+i)*int64(r.Clock.IntervalUS)) / 1000
		maxDip, step := p.MaxDip/ref, p.DipStep/ref
		if maxDip > 0 && step == 0 {
			step = maxDip / 3
		}
		spec := attribute.ReflectionSpec{CenterMS: ms, WindowMS: window, MaxDip: maxDip, Step: step, MinConfidence: p.MinConfidence,
			AlignRadiusMS: p.AlignRadiusMS, MinTraces: minSupport, MinValid: p.MinValid, TwoDimensional: s.metric.planar, Align: p.Kind.Curvature()}
		fit, err := attribute.FitReflection(ctx, traces, spec)
		if err != nil {
			return r, err
		}
		r.SpatialCount[i] = int32(fit.Count)
		if seismicFinite(fit.Semblance) && fit.Count > 0 {
			r.Confidence[i] = float32(fit.Semblance)
		}
		if !fit.Valid {
			continue
		}
		switch {
		case p.Kind == attribute.Dip:
			r.Values[i], r.Valid[i] = fit.Dip, true
		case p.Kind == attribute.Semblance:
			r.Values[i], r.Valid[i] = fit.Semblance, true
		case p.Kind.Curvature():
			points := make([]attribute.SurfacePoint, 0, len(fit.Aligned))
			for _, a := range fit.Aligned {
				z := a.Amplitude
				if p.Kind.Structural() {
					z = a.TimeMS
				}
				points = append(points, attribute.SurfacePoint{X: a.X, Y: a.Y, Z: z})
			}
			v, count, ok := attributeSpatialFit(points, s.metric.planar, p.Kind, minSupport)
			r.SpatialCount[i] = int32(count)
			if ok {
				r.Values[i], r.Valid[i] = v, true
			}
		}
	}
	return r, ctx.Err()
}

func attributeSpatialCenterWindow(row *attributeSpatialTrace, centerMS, windowMS float64) attribute.Window {
	firstMS, lastMS := centerMS-windowMS/2, centerMS+windowMS/2
	r := attribute.Window{First: -1, Last: -1, TopMS: math.NaN(), BottomMS: math.NaN(), RequestedTopMS: firstMS, RequestedBottomMS: lastMS}
	first, last, ok := segy.ExportTimeIndices(firstMS*1000, lastMS*1000, row.clock.OriginUS, row.clock.IntervalUS, row.clock.SampleCount)
	if ok {
		r.First, r.Last = first, last
		r.TopMS = float64(row.clock.OriginUS+int64(first)*int64(row.clock.IntervalUS)) / 1000
		r.BottomMS = float64(row.clock.OriginUS+int64(last)*int64(row.clock.IntervalUS)) / 1000
		for _, value := range row.data[first : last+1] {
			if seismicFinite(value) {
				r.Count++
			}
		}
	}
	return r
}

func attributeSpatialProvenance(p attribute.Params, spacing string) string {
	if !p.Kind.Spatial() {
		return ""
	}
	return fmt.Sprintf("; radius=%d; maxDipPerReference=%g; dipStepPerReference=%g; minimumConfidence=%g; alignmentRadiusMS=%g; minimumNeighbors=%d; spacing=%s",
		p.NeighborhoodRadius, p.MaxDip, p.DipStep, p.MinConfidence, p.AlignRadiusMS, p.MinTraces, spacing)
}
