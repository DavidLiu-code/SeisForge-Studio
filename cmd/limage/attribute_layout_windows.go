//go:build windows

package main

import (
	"strconv"
	"strings"

	d "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
)

const attributePanelHeadingGapDIP = 5

// Attribute sections use a predictable grid. The data rectangle is a product
// of the window, DPI and panel count, never of the current numbers, unit,
// visibility, text measurement, or attribute result. Measured plans still
// determine drawing and hit-test content within the grid.
func attributeSceneLayouts(m displayPlotMetrics, outer RECT, inputs []displayPlotInput) []displayPlotLayout {
	return displayCompareSceneLayouts(m, outer, inputs, true)
}

type attributeHeadingLine struct {
	text string
	box  RECT
}

func attributeHeadingComplete(lines []attributeHeadingLine, full string) bool {
	var joined strings.Builder
	for _, line := range lines {
		joined.WriteString(line.text)
	}
	return joined.String() == full
}

// The title and the numeric labels have different budgets. The caption can
// extend left of the gradient, but only in its own heading band above the
// panel title; the ticks keep their narrow, fixed rail next to the gradient.
func attributeLegendHeading(l displayPlotLayout, f displayPlotFontMetrics) []attributeHeadingLine {
	if l.ColorRegion.Right <= l.ColorRegion.Left || f.Height <= 0 || f.Measure == nil {
		return nil
	}
	pad := max(2, displayPixelDIP(5, f.DPI))
	left, right := int(l.Outer.Left)+pad, int(l.Outer.Right)-pad
	top := int(l.Outer.Top) + displayPixelDIP(2, f.DPI)
	bottom := int(l.Plot.Top) - l.Typography.PlotTitle.Height - displayPixelDIP(attributePanelHeadingGapDIP+2, f.DPI)
	rows := min(2, (bottom-top)/f.Height)
	if right <= left || rows <= 0 {
		return nil
	}
	lines := attributeLegendLines(l.LegendTitle, right-left, f.Measure, rows)
	var out []attributeHeadingLine
	for i, line := range lines {
		y := top + i*f.Height
		out = append(out, attributeHeadingLine{line, RECT{Left: int32(right - f.Measure(line).Width), Right: int32(right), Top: int32(y), Bottom: int32(y + f.Height)}})
	}
	return out
}

// Reserve measured rotated ink against the outer edge of the cell, not a
// nominal text box at x=0. In a narrow grid compact exceptionally long numbers
// rather than pushing the Y title outside the client or changing the plot.
func attributeYAxisDecoration(l displayPlotLayout, y d.Axis, ticks d.TickPlan, right int) (d.TickPlan, int) {
	f := l.Typography
	gap := max(2, displayPixelDIP(5, f.YTitle.DPI))
	title := displayAxisTitle(y)
	ink := f.YTitle.inkBounds(title)
	minLeft := int(l.Outer.Left) + displayPixelDIP(6, f.YTitle.DPI) - (f.YTitle.Ascent + ink.top)
	inkRight := f.YTitle.Ascent + ink.bottom
	if y.HideTitle || title == "" {
		minLeft, inkRight, gap = int(l.Outer.Left)+displayPixelDIP(4, f.YTick.DPI), 0, 0
	}
	if !y.HideLabels {
		available := max(0, right-minLeft-inkRight-gap)
		if displayCompareLabelWidth(ticks, f.YTick) > available {
			copyTicks := append([]d.Tick(nil), ticks.Ticks...)
			for i, tick := range copyTicks {
				copyTicks[i].Label = attributeLegendNumber(tick.Label, tick.Value, available, f.YTick.Measure)
				if f.YTick.Measure(copyTicks[i].Label).Width > available {
					copyTicks[i].Label = "" // leave the real tick at its position
				}
			}
			ticks.Ticks = copyTicks
		}
		right -= displayCompareLabelWidth(ticks, f.YTick)
	}
	return ticks, max(minLeft, right-gap-inkRight)
}

// Shorten a presentation without changing the underlying tick value. A
// mantissa plus exponent fits significantly more scales than fixed decimals.
func attributeLegendNumber(label string, value float64, width int, measure func(string) displayTextSize) string {
	if measure(label).Width <= width {
		return label
	}
	for digits := 6; digits > 0; digits-- {
		if s := strconv.FormatFloat(value, 'g', digits, 64); measure(s).Width <= width {
			return s
		}
	}
	s := strconv.FormatFloat(value, 'e', 0, 64)
	s = strings.ReplaceAll(strings.ReplaceAll(s, "e+0", "e"), "e-0", "e-")
	return strings.ReplaceAll(s, "e+", "e")
}

// Prefer fitting the full title and unit, with at most two visible lines.
// An unusually long user heading is clipped with a measured ellipsis.
func attributeLegendLines(title string, width int, measure func(string) displayTextSize, rows int) []string {
	var out []string
	for runes := []rune(strings.TrimSpace(title)); len(runes) > 0 && len(out) < rows; {
		end := len(runes)
		more := len(out)+1 < rows
		for end > 0 {
			s := string(runes[:end])
			if !more && end < len(runes) {
				s += "…"
			}
			if measure(s).Width <= width {
				out = append(out, s)
				break
			}
			end--
		}
		if end == 0 {
			return out
		}
		runes = runes[end:]
	}
	return out
}
