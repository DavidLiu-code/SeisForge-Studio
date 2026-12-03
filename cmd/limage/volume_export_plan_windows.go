//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
)

type volumeRangeExportSource struct {
	path     string
	geometry *segy.GeometryIndex
	identity os.FileInfo
}

type volumeRangeExportRequest struct {
	sources            [2]volumeRangeExportSource
	kind               int // 0=A, 1=B, 2=A−B
	il0, il1, xl0, xl1 int32
	t0, t1             float64 // absolute ms, inclusive
}

type volumeRangeExportPlan struct {
	request                      volumeRangeExportRequest
	rows                         [][2]segy.NumericalExportTrace
	headerSide, dt, samples      int
	skippedGeometry, skippedTime int
	il0, il1, xl0, xl1           int32
	t0, t1                       int64 // actual absolute µs
}

func volumeExportPicks(ctx context.Context, g *segy.GeometryIndex, q volumeRangeExportRequest) ([]compareExportPick, error) {
	if g == nil {
		return nil, errors.New("三维几何尚未就绪")
	}
	var out []compareExportPick
	for i := 0; i < min(len(g.TraceNumbers), len(g.RowOfTrace), len(g.ColOfTrace)); i++ {
		if i%2048 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		r, c := int(g.RowOfTrace[i]), int(g.ColOfTrace[i])
		if r < 0 || r >= len(g.InlineValues) || c < 0 || c >= len(g.CrosslineValues) {
			continue
		}
		il, xl := g.InlineValues[r], g.CrosslineValues[c]
		if il >= q.il0 && il <= q.il1 && xl >= q.xl0 && xl <= q.xl1 {
			if len(out) >= maximumNumericalExportRows {
				return nil, errors.New("三维导出道数超过元数据索引上限，请缩小空间范围")
			}
			out = append(out, compareExportPick{trace: g.TraceNumbers[i], il: il, xl: xl, mapped: true})
		}
	}
	// The same Inline reads in the same true Crossline order as the 2D exporter,
	// independent of the order of records in either input SEG-Y.
	slices.SortFunc(out, func(a, b compareExportPick) int {
		if a.il != b.il {
			if a.il < b.il {
				return -1
			}
			return 1
		}
		if a.xl != b.xl {
			if a.xl < b.xl {
				return -1
			}
			return 1
		}
		if a.trace < b.trace {
			return -1
		}
		if a.trace > b.trace {
			return 1
		}
		return 0
	})
	return out, ctx.Err()
}

func tracePairsInVolumeRange(a, b []compareExportPick) (pairs [][2]compareExportPick, skipped int, err error) {
	before := func(a, b compareExportPick) bool { return a.il < b.il || (a.il == b.il && a.xl < b.xl) }
	equal := func(a, b compareExportPick) bool { return a.il == b.il && a.xl == b.xl }
	for i, j := 0, 0; i < len(a) && j < len(b); {
		switch {
		case before(a[i], b[j]):
			i++
		case before(b[j], a[i]):
			j++
		default:
			if (i+1 < len(a) && equal(a[i], a[i+1])) || (j+1 < len(b) && equal(b[j], b[j+1])) {
				return nil, 0, fmt.Errorf("IL %d / XL %d 存在重复位置，无法唯一配对 A/B", a[i].il, a[i].xl)
			}
			pairs = append(pairs, [2]compareExportPick{a[i], b[j]})
			i++
			j++
		}
	}
	return pairs, len(a) - len(pairs), nil
}

func volumeExportUsesSide(kind, side int) bool { return kind == side || kind == 2 }

func planVolumeRangeExport(ctx context.Context, q volumeRangeExportRequest) (p volumeRangeExportPlan, err error) {
	if q.kind < 0 || q.kind > 2 || math.IsNaN(q.t0*1000) || math.IsNaN(q.t1*1000) || math.IsInf(q.t0*1000, 0) || math.IsInf(q.t1*1000, 0) || q.t0 > q.t1 {
		return p, errors.New("请输入有效的绝对时间起止（ms），起始不得大于终止")
	}
	p.request = q
	if q.kind == 1 {
		p.headerSide = 1
	}
	var files [2]*segy.File
	var picks [2][]compareExportPick
	for side, source := range q.sources {
		if !volumeExportUsesSide(q.kind, side) {
			continue
		}
		if source.path == "" || source.geometry == nil {
			return p, fmt.Errorf("%c 数据或几何尚未就绪", 'A'+side)
		}
		f, err := segy.Open(source.path)
		if err != nil {
			return p, err
		}
		defer f.Close()
		files[side] = f
		identity, err := viewFilterSourceIdentity(f, source.path, source.identity)
		if err != nil {
			return p, fmt.Errorf("%c 输入文件已变更：%w", 'A'+side, err)
		}
		p.request.sources[side].identity = identity
		picks[side], err = volumeExportPicks(ctx, source.geometry, q)
		if err != nil {
			return p, err
		}
	}
	p.dt = files[p.headerSide].Info.SampleIntervalUS
	if p.dt < 1 || p.dt > 65535 {
		return p, errors.New("无效的 SEG-Y 导出采样间隔")
	}
	if q.kind == 2 && files[1].Info.SampleIntervalUS != p.dt {
		return p, errors.New("A/B 的采样间隔不同，不能导出差值")
	}
	var pairs [][2]compareExportPick
	if q.kind == 2 {
		pairs, p.skippedGeometry, err = tracePairsInVolumeRange(picks[0], picks[1])
		if err != nil {
			return p, err
		}
	} else {
		pairs = make([][2]compareExportPick, len(picks[p.headerSide]))
		for i, pick := range picks[p.headerSide] {
			pairs[i][p.headerSide] = pick
		}
	}
	if len(pairs) == 0 {
		return p, errors.New("所选空间范围内没有可导出的道（差值需要共同物理道）")
	}
	p.t0, p.t1 = math.MaxInt64, math.MinInt64
	p.il0, p.il1, p.xl0, p.xl1 = math.MaxInt32, math.MinInt32, math.MaxInt32, math.MinInt32
	p.rows = make([][2]segy.NumericalExportTrace, 0, len(pairs))
	for _, pair := range pairs {
		if err := ctx.Err(); err != nil {
			return p, err
		}
		var clocks [2]segy.TraceSampleClock
		var row [2]segy.NumericalExportTrace
		pick := pair[p.headerSide]
		for side, file := range files {
			if file == nil {
				continue
			}
			id := pair[side].trace
			clock, err := file.ExportTraceSampleClock(id)
			if err != nil {
				return p, err
			}
			if clock.IntervalUS != p.dt {
				return p, fmt.Errorf("%c 道 %d（IL %d / XL %d）采样间隔为 %d µs，不能写成统一 %d µs 的子体", 'A'+side, id+1, pick.il, pick.xl, clock.IntervalUS, p.dt)
			}
			clocks[side], row[side].Trace = clock, id
		}
		var b *segy.TraceSampleClock
		if q.kind == 2 {
			b = &clocks[1]
		}
		win, ok, err := segy.AlignExportTimeWindow(q.t0*1000, q.t1*1000, clocks[p.headerSide], b)
		if err != nil {
			return p, fmt.Errorf("IL %d / XL %d 的时间轴不兼容：%w", pick.il, pick.xl, err)
		}
		if !ok {
			p.skippedTime++
			continue
		}
		if win.StartUS%1000 != 0 || win.StartUS/1000 < math.MinInt16 || win.StartUS/1000 > math.MaxInt16 {
			return p, fmt.Errorf("IL %d / XL %d 起时 %.9g ms 无法用 SEG-Y Delay 精确表示", pick.il, pick.xl, float64(win.StartUS)/1000)
		}
		if p.samples != 0 && win.Samples != p.samples {
			return p, errors.New("逐道时间交集的样点数不一致；固定长度 SEG-Y 不补零或截短其它道，请缩小到共同时间窗")
		}
		p.samples = win.Samples
		row[p.headerSide].First = win.FirstA
		if b != nil {
			row[1].First = win.FirstB
		}
		p.rows = append(p.rows, row)
		p.t0, p.t1 = min(p.t0, win.StartUS), max(p.t1, win.EndUS)
		p.il0, p.il1, p.xl0, p.xl1 = min(p.il0, pick.il), max(p.il1, pick.il), min(p.xl0, pick.xl), max(p.xl1, pick.xl)
	}
	if len(p.rows) == 0 {
		return p, errors.New("请求的绝对时间窗与所选道没有共同样点")
	}
	if q.kind != 2 && p.skippedTime > 0 {
		return p, errors.New("请求的时间窗不覆盖部分所选道；请调整到共有时间范围，不会静默删道")
	}
	return p, ctx.Err()
}

func executeVolumeRangeExport(ctx context.Context, path string, p volumeRangeExportPlan, replace os.FileInfo, progress func(int, int)) error {
	if !segy.NumericalSEGYSuffix(path) {
		return errors.New("输出文件须使用 .sgy 或 .segy 后缀")
	}
	target, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	var files [2]*segy.File
	for side, source := range p.request.sources {
		if source.path == "" {
			continue
		}
		input, err := filepath.Abs(source.path)
		if err != nil {
			return err
		}
		if strings.EqualFold(target, input) || (replace != nil && source.identity != nil && os.SameFile(replace, source.identity)) {
			return errors.New("输出文件不能覆盖当前输入 A 或 B")
		}
		if !volumeExportUsesSide(p.request.kind, side) {
			continue
		}
		f, err := segy.Open(source.path)
		if err != nil {
			return err
		}
		defer f.Close()
		files[side] = f
	}
	checkCurrent := func() error {
		for i, file := range files {
			if file != nil {
				source := p.request.sources[i]
				if _, err := viewFilterSourceIdentity(file, source.path, source.identity); err != nil {
					return fmt.Errorf("%c 输入文件已变更：%w", 'A'+i, err)
				}
			}
		}
		return nil
	}
	traces := make([]segy.NumericalExportTrace, len(p.rows))
	for i, row := range p.rows {
		traces[i] = row[p.headerSide]
	}
	f := files[p.headerSide]
	g := p.request.sources[p.headerSide].geometry
	kind := [...]string{"A", "B", "A-B"}[p.request.kind]
	read := func(side, i int) ([]float64, error) {
		r := p.rows[i][side]
		return files[side].ReadTraceWindow(r.Trace, r.First, r.First+p.samples-1)
	}
	return f.ExportNumericalSection(ctx, path, segy.NumericalSectionExportOptions{
		Traces: traces, SampleCount: p.samples, ReplaceExisting: replace, CheckCurrent: checkCurrent, Progress: progress,
		GeometryInlineByte: g.InlineByte, GeometryCrosslineByte: g.CrosslineByte,
		SampleFormat: segy.ExportFormatSource, SourceFormatCode: f.Info.FormatCode,
		PreserveSourceHeaders: p.request.kind != 2 && f.CanPreserveNumericalExportHeaders(g.InlineByte, g.CrosslineByte),
		Provenance:            fmt.Sprintf("volume %s; absolute %g..%g ms; unmatched A=%d; time-empty pairs=%d", kind, float64(p.t0)/1000, float64(p.t1)/1000, p.skippedGeometry, p.skippedTime),
		ReadValues: func(i int) ([]float64, error) {
			a, err := read(p.headerSide, i)
			if err != nil || p.request.kind != 2 {
				return a, err
			}
			b, err := read(1, i)
			if err != nil {
				return nil, err
			}
			for j := range a {
				a[j] -= b[j]
			}
			return a, nil
		},
	})
}
