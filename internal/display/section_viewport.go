package display

import (
	"errors"
	"math"
	"sort"
)

// SectionSpan holds a physical extent when the window changes size. Only a
// SectionScale request derives its extent from the drawing area and DPI.
type SectionSizing int

const (
	SectionSpan SectionSizing = iota
	SectionEndpoints
	SectionScale
)

type SectionAxisRequest struct {
	Size        SectionSizing
	Values      Range // span or units/cm in Max; endpoints in Min and Max
	Current     Range
	Data        Range
	Centre      float64
	Pixels, DPI int
	WholeSlots  bool // count-mode span, in whole logical trace centres
}

func ResolveSectionAxis(q SectionAxisRequest) (Range, error) {
	if !q.Data.Valid() && !q.Data.IsPoint() {
		return Range{}, errors.New("没有可用的坐标范围")
	}
	if q.Size == SectionEndpoints {
		if !(q.Values.Valid() || q.Values.IsPoint()) || q.Values.Min < q.Data.Min || q.Values.Max > q.Data.Max {
			return Range{}, errors.New("起止须按从小到大排列并位于资料覆盖范围")
		}
		return q.Values, nil
	}
	span := q.Values.Max
	if q.Size == SectionScale {
		if q.Pixels < 2 || q.DPI <= 0 {
			return Range{}, errors.New("绘图区尚未就绪")
		}
		span *= float64(q.Pixels-1) * 2.54 / float64(q.DPI)
	} else if q.Size != SectionSpan {
		return Range{}, errors.New("未知的显示大小模式")
	}
	if !finite(span) || span < 0 || !finite(q.Centre) {
		return Range{}, errors.New("跨度、比例和观察中心须为有效值")
	}
	if span >= q.Data.Max-q.Data.Min {
		return q.Data, nil
	}
	start := math.Max(q.Data.Min, math.Min(q.Data.Max-span, q.Centre-span/2))
	if q.WholeSlots && q.Size == SectionSpan {
		if math.Trunc(span) != span {
			return Range{}, errors.New("道数跨度必须为整数")
		}
		// If the viewport is centred on a trace, an even size otherwise
		// gives two half-slot boundaries and can include one fewer centre.
		start = math.Max(q.Data.Min, math.Min(q.Data.Max-span, q.Data.Min+math.Round(start-q.Data.Min)))
	}
	return Range{Min: start, Max: start + span}, nil
}

// SectionCentreIndices locates actual occupied trace centres in a requested
// window. A skipped or missing grid position is never counted as a real row.
func SectionCentreIndices(centres []int32, view Range) (first, last int, ok bool) {
	if !view.Valid() && !view.IsPoint() {
		return 0, -1, false
	}
	epsilon := 8 * (math.Nextafter(1, 2) - 1) * math.Max(1, math.Max(math.Abs(view.Min), math.Abs(view.Max)))
	first = sort.Search(len(centres), func(i int) bool { return float64(centres[i]) >= view.Min-epsilon })
	last = sort.Search(len(centres), func(i int) bool { return float64(centres[i]) > view.Max+epsilon }) - 1
	return first, last, first <= last
}

// SectionTraceReference represents lattice slots (including known holes) or
// the ordinal of real centres where a regular lattice cannot be established.
// It never interprets the crossline/inline label itself as a trace count.
func SectionTraceReference(centres []int32, grid float64) *DistanceReference {
	if len(centres) < 2 {
		return nil
	}
	if grid > 0 {
		return RegularDistance(float64(centres[0]), float64(centres[len(centres)-1]), grid, 1)
	}
	ranks := make([]float64, len(centres))
	for i, id := range centres {
		ranks[i] = float64(id)
	}
	return RankDistance(ranks, 1)
}
