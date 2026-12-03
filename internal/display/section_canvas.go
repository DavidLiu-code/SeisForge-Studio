package display

import "math"

// CanvasAxis describes a scrollable axis in device pixels. Samples occupy
// cells; the first centre is one half-pitch from the leading edge.
type CanvasAxis struct {
	Pitch                   float64
	Offset, Page, MaxOffset int
	Count                   int
}

func (a CanvasAxis) FractionAt(pixel float64) float64 {
	return (float64(a.Offset)+pixel+.5)/a.Pitch - .5
}

func (a CanvasAxis) IndexAt(pixel int) (int, bool) {
	if a.Pitch <= 0 || !finite(a.Pitch) || a.Count < 1 || a.Offset < 0 || pixel < 0 || pixel >= a.Page {
		return 0, false
	}
	start := float64(a.Offset) + float64(pixel)
	extent := float64(a.Count) * a.Pitch
	if start >= extent {
		return 0, false
	}
	// A rounded-up final pixel may overlap valid cells even though its
	// centre is beyond the data. Test before dividing: subpixel pitches can
	// put the centre many cells outside, including beyond signed int range.
	if centre := start + .5; centre < extent {
		if rank := math.Floor(centre / a.Pitch); rank < float64(a.Count) {
			return int(rank), true
		}
	}
	return a.Count - 1, true
}

func (a CanvasAxis) CentrePixel(index float64) float64 {
	return (index+.5)*a.Pitch - float64(a.Offset) - .5
}

func (a CanvasAxis) Visible() (first, last int) {
	first, _ = a.IndexAt(0)
	last, _ = a.IndexAt(a.Page - 1)
	return first, last
}

type SectionCanvasRequest struct {
	Traces, Samples, SampleUS, Width, Height, DPI, BarWidth, BarHeight int
	OffsetX, OffsetY                                                   int
	TracesCM, CMSec                                                    float64
}

type SectionCanvas struct{ X, Y CanvasAxis }

// PlanSectionCanvas reserves actual scrollbars before determining the window.
// Adding a bottom bar can make the right bar necessary and vice versa.
func PlanSectionCanvas(q SectionCanvasRequest) (SectionCanvas, bool) {
	if q.Traces < 1 || q.Samples < 1 || q.SampleUS < 1 || q.Width < 1 || q.Height < 1 || q.DPI < 1 || !finite(q.TracesCM) || !finite(q.CMSec) || q.TracesCM <= 0 || q.CMSec <= 0 {
		return SectionCanvas{}, false
	}
	pxCM := float64(q.DPI) / 2.54
	dx, dy := pxCM/q.TracesCM, pxCM*q.CMSec*float64(q.SampleUS)/1e6
	if q.Traces == 1 {
		dx = math.Max(dx, 6*float64(q.DPI)/96)
	}
	tx, ty := math.Ceil(dx*float64(q.Traces)), math.Ceil(dy*float64(q.Samples))
	// SCROLLINFO uses signed 32-bit positions. Refuse unrepresentable sheets.
	if !(dx > 0 && dy > 0 && tx <= math.MaxInt32 && ty <= math.MaxInt32) {
		return SectionCanvas{}, false
	}
	w, h := q.Width, q.Height
	for range 2 {
		if tx > float64(w) {
			h = max(1, q.Height-max(q.BarHeight, 0))
		}
		if ty > float64(h) {
			w = max(1, q.Width-max(q.BarWidth, 0))
		}
	}
	axis := func(p float64, total float64, n, page, offset int) CanvasAxis {
		page = min(page, int(total))
		m := int(total) - page
		return CanvasAxis{Pitch: p, Offset: max(0, min(m, offset)), Page: page, MaxOffset: m, Count: n}
	}
	return SectionCanvas{axis(dx, tx, q.Traces, w, q.OffsetX), axis(dy, ty, q.Samples, h, q.OffsetY)}, true
}
