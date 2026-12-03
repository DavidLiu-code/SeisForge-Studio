//go:build windows

package main

import (
	"fmt"
	"math"
	"runtime"
	"testing"
	"unsafe"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/attribute"
	d "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
)

func TestAttributeDecorationsFitNativeGDI(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for _, dpi := range []int{96, 120, 144} {
		for _, width := range []int{940, 1930} {
			t.Run(fmt.Sprintf("DPI%d_width%d", dpi, width), func(t *testing.T) {
				const height = 560
				dc, _, _ := pCreateCompatibleDC.Call(0)
				if dc == 0 {
					t.Fatal("create GDI DC")
				}
				defer pDeleteDC.Call(dc)
				bmi := BITMAPINFO{Header: BITMAPINFOHEADER{Size: uint32(unsafe.Sizeof(BITMAPINFOHEADER{})), Width: int32(width), Height: -height, Planes: 1, BitCount: 32, Compression: BI_RGB}}
				var bits uintptr
				bm, _, _ := pCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&bmi)), DIB_RGB_COLORS, uintptr(unsafe.Pointer(&bits)), 0, 0)
				if bm == 0 || bits == 0 {
					t.Fatal("create GDI DIB")
				}
				defer pDeleteObject.Call(bm)
				old, _, _ := pSelectObject.Call(dc, bm)
				defer pSelectObject.Call(dc, old)
				pixels := unsafe.Slice((*uint32)(unsafe.Pointer(bits)), width*height)
				for i := range pixels {
					pixels[i] = 0xffffff
				}
				c := d.ColorMapping{Title: "结构曲率较大有符号分量", Unit: "毫秒/实际米平方（长单位）", Range: d.Range{Min: -2.89e-11, Max: 2.72e-11}, Format: d.ScientificFormat, Digits: 8, Divisions: 4}
				xr, yr := d.Range{Min: 400, Max: 500}, d.Range{Min: 0, Max: 4000}
				x, y := seismicAxis("xl", "Crossline", "", xr, xr, false), seismicAxis("ms", "时间", "ms", yr, yr, true)
				inputs := make([]displayPlotInput, 3)
				for i := range inputs {
					inputs[i] = displayPlotInput{X: x, Y: y, Color: &c, CompareTitle: "输入 · 原始合成数据", LegendTitle: displayColorTitle(c)}
					font, release := displayCompareTypographyFor(dc, dpi, inputs[i], 0)
					defer release()
					inputs[i].Typography = font
				}
				plans := attributeSceneLayouts(displayMetrics(dc, dpi), RECT{Right: int32(width), Bottom: height}, inputs)
				first, last := plans[0], plans[2]
				first.Typography, last.Typography = inputs[0].Typography, inputs[2].Typography
				lines, used := displayAttributeLegendHeadingPlan(dc, last)
				if !attributeHeadingComplete(lines, last.LegendTitle) {
					t.Fatalf("heading or unit shortened at %d pt: %+v for %q", int(used.PT), lines, last.LegendTitle)
				}
				labelTop := last.Plot.Top - int32(last.Typography.PlotTitle.Height+displayPixelDIP(attributePanelHeadingGapDIP, dpi))
				for _, line := range lines {
					if line.box.Left < last.Outer.Left || line.box.Right > last.Outer.Right-int32(displayPixelDIP(5, dpi)) || line.box.Bottom > labelTop {
						t.Fatalf("heading overlaps panel title/cell edge: %+v", line)
					}
				}
				displayDrawMeasuredCompareAxes(dc, first, x, y, nil)
				displayDrawMeasuredCompareColorbar(dc, last, c)
				gdi32.NewProc("GdiFlush").Call()
				inkRange := func(b RECT) (int32, int32) {
					lo, hi := b.Right, int32(-1)
					for py := b.Top; py < b.Bottom; py++ {
						for px := b.Left; px < b.Right; px++ {
							if pixels[int(py)*width+int(px)]&255 < 210 {
								lo, hi = min(lo, px), max(hi, px)
							}
						}
					}
					return lo, hi
				}
				centerY := (first.Plot.Top + first.Plot.Bottom) / 2
				lo, hi := inkRange(RECT{Left: first.Outer.Left, Top: centerY - 30, Right: first.Plot.Left - int32(displayPixelDIP(12, dpi)), Bottom: centerY + 30})
				if hi < lo || lo < first.Outer.Left+int32(displayPixelDIP(4, dpi)) {
					t.Fatalf("Y title missing or ink against client edge: x=%d..%d", lo, hi)
				}
				for _, line := range lines {
					lo, hi := inkRange(RECT{Left: last.Outer.Left, Top: line.box.Top, Right: last.Outer.Right, Bottom: line.box.Bottom})
					if hi < lo || hi >= last.Outer.Right-int32(displayPixelDIP(2, dpi)) || lo < line.box.Left-2 {
						t.Fatalf("legend ink outside its planned header: x=%d..%d; %+v", lo, hi, line)
					}
				}
				t.Logf("legend %s in %d row(s) at %.0f pt; Y title ink starts x=%d", last.LegendTitle, len(lines), used.PT, lo)
			})
		}
	}
}

func TestAttributeStableLayoutAndAnchorsTwentySwitches(t *testing.T) {
	variants := []d.ColorMapping{
		{Title: "瞬时频率", Unit: "Hz", Range: d.Range{Min: -186.683, Max: 186.683}, Divisions: 4},
		{Title: "RMS", Unit: "振幅", Range: d.Range{Min: 0, Max: .849261}, Divisions: 4},
		{Title: "瞬时相位", Unit: "°", Range: d.Range{Min: -180, Max: 180}, Divisions: 8},
		{Title: "结构曲率的有符号较大分量", Unit: "毫秒/实际米平方（长单位）", Range: d.Range{Min: -1.3e-14, Max: 2.5e-13}, Format: d.ScientificFormat, Digits: 10},
	}
	for _, dpi := range []int{96, 144} {
		for _, width := range []int{940, 1930, 2170} {
			for n := 1; n <= 3; n++ {
				t.Run(fmt.Sprintf("DPI%d_width%d_panels%d", dpi, width, n), func(t *testing.T) {
					m := displayLayoutTestMetrics(dpi)
					f := displayPlotFontMetrics{PT: 10, DPI: dpi, Height: m.Height, Ascent: m.Height - 2, Measure: m.Measure}
					font := displayCompareTypography{f, f, f, f, f, f, f}
					xr, yr := d.Range{Min: 400, Max: 500}, d.Range{Min: 800, Max: 1800}
					x, y := seismicAxis("xl", "Crossline", "", xr, xr, false), seismicAxis("ms", "时间", "ms", yr, yr, true)
					known := [3]struct {
						x int32
						y float64
					}{{400, 800}, {474, 1276}, {500, 1800}}
					type snapshot struct {
						rect, legend RECT
						points       [3]POINT
					}
					var base [3]snapshot
					for round := 0; round < 20; round++ {
						for sequence, idx := range []int{0, 1, 2, 3, 0} {
							c := variants[idx]
							c.Hidden = (round+sequence)%3 == 1
							inputs := make([]displayPlotInput, n)
							for i := range inputs {
								inputs[i] = displayPlotInput{X: x, Y: y, Color: &c, CompareTitle: c.Title, LegendTitle: displayColorTitle(c), Typography: font}
							}
							plans := attributeSceneLayouts(m, RECT{Top: 102, Right: int32(width), Bottom: 977}, inputs)
							for i, l := range plans {
								a := snapshot{rect: l.Plot, legend: l.ColorGradient}
								p := attributeViewPlot{x: x, y: y, box: l.Plot, native0: 400, end: 500, coords: []int32{400, 474, 500}, grid: 1}
								for j, z := range known {
									u, ok := attributeViewPixelX(p, l.Plot, z.x)
									if !ok {
										t.Fatalf("test point %v out of layout", z)
									}
									a.points[j] = POINT{X: int32(u), Y: int32(attributeViewPixelY(p, l.Plot, z.y))}
								}
								if round == 0 && sequence == 0 {
									base[i] = a
								} else if a != base[i] {
									t.Fatalf("switch %d/%d panel %d drift: %+v -> %+v", round, sequence, i, base[i], a)
								}
								if !c.Hidden {
									last := l.ColorTicks.Ticks[len(l.ColorTicks.Ticks)-1]
									space := int(l.ColorRegion.Right-l.ColorGradient.Right) - 2
									gap := displayPixelDIP(displayCompareBarLabelGapDIP, dpi)
									tick := min(displayPixelDIP(c.MajorTickDIP(), dpi), max(0, (space-gap)/5))
									good := attributeLegendNumber(last.Label, last.Value, space-gap-tick, f.Measure)
									if good == "" || f.Measure(good).Width > space || l.ColorGradient.Right > l.Outer.Right || l.ColorGradient.Top != l.Plot.Top || l.ColorGradient.Bottom != l.Plot.Bottom {
										t.Fatalf("legend escaped: %+v", l)
									}
								}
							}
						}
					}
					t.Logf("rectangles and points, exact zero drift: %+v", base[:n])
				})
			}
		}
	}
}

func TestAttributeFusionMappingFollowsBUntilEdited(t *testing.T) {
	old := attributeLiveColors
	t.Cleanup(func() { attributeLiveColors = old })
	attributeLiveColors = map[string]d.ColorMapping{}
	r := &attributeResult{Spec: attribute.Params{Kind: attribute.RMS}}
	base := d.ColorMapping{Range: d.Range{Min: 0, Max: 10}}
	b := base
	b.Range = d.Range{Min: 1, Max: 7}
	b.SetRangePolicy(d.ManualRange)
	attributeLiveColors[attributeViewColorKey(r, 1)] = b
	if got := attributeViewColorOverride(r, 2, base); got.Range != b.Range || got.Hidden {
		t.Fatalf("fusion should follow B's mapping without inheriting its visibility: %+v", got)
	}
	c := base
	c.Range = d.Range{Min: 2, Max: 4}
	c.SetRangePolicy(d.ManualRange)
	attributeLiveColors[attributeViewColorKey(r, 2)] = c
	if got := attributeViewColorOverride(r, 2, base); got.Range != c.Range {
		t.Fatalf("user edited C range lost: %+v", got)
	}
	if got := attributeViewColorOverride(r, 1, base); got.Range != b.Range {
		t.Fatalf("editing fusion changed B: %+v", got)
	}
}

func TestAttributeCompareComponentsAndTightFixedPitch(t *testing.T) {
	r := &attributeResult{Spec: attribute.Params{Kind: attribute.RMS, Mode: attribute.Sliding}}
	for _, c := range []struct {
		form, side int
		components string
	}{
		{attributeDual, 0, "[0 1]"}, {attributeAlpha, 0, "[0 1 2]"}, {attributeWiggle, 0, "[0 1 2]"},
		{attributeAlphaFull, 0, "[2]"}, {attributeFlip, 0, "[0]"}, {attributeFlip, 1, "[1]"}, {attributeFlip, 2, "[2]"}, {attributeWipe, 0, "[5]"},
	} {
		if got := fmt.Sprint(attributeViewComponents(r, c.form, c.side)); got != c.components {
			t.Errorf("form %d side %d: %s", c.form, c.side, got)
		}
	}
	r.Paired = true
	if got := fmt.Sprint(attributeViewComponents(r, attributePairedTriple, 0)); got != "[1 3 4]" {
		t.Fatal(got)
	}
	for _, dpi := range []int{96, 144} {
		m := displayLayoutTestMetrics(dpi)
		f := displayPlotFontMetrics{PT: 10, DPI: dpi, Height: m.Height, Ascent: m.Height - 2, Measure: m.Measure}
		font := displayCompareTypography{f, f, f, f, f, f, f}
		x, y := d.Range{Min: 400, Max: 500}, d.Range{Min: 0, Max: 4000}
		for _, n := range []int{2, 3} {
			inputs := make([]displayPlotInput, n)
			for i := range inputs {
				inputs[i] = displayPlotInput{X: seismicAxis("x", "Crossline", "", x, x, false), Y: seismicAxis("time", "时间", "ms", y, y, true), Typography: font}
			}
			out := attributeSceneLayouts(m, RECT{Top: 102, Right: 1930, Bottom: 977}, inputs)
			for i, l := range out {
				w, h := rectWH(l.Plot)
				if i > 0 {
					old := out[i-1]
					if l.Plot.Top != old.Plot.Top || l.Plot.Bottom != old.Plot.Bottom || l.Plot.Right-l.Plot.Left != old.Plot.Right-old.Plot.Left {
						t.Fatalf("panel not aligned at DPI %d", dpi)
					}
					gap := l.Plot.Left - old.Plot.Right
					if gap >= int32(displayPixelDIP(175, dpi)) {
						t.Fatalf("old wide gutter (%d) was kept at DPI %d", gap, dpi)
					}
					t.Logf("DPI %d, %d panels: gutter %d px; plot %d x %d", dpi, n, gap, w, h)
				}
				p, ok := d.PlanSectionCanvas(d.SectionCanvasRequest{Traces: 101, Samples: 2001, SampleUS: 2000, Width: w, Height: h, DPI: dpi, BarWidth: 17, BarHeight: 17, TracesCM: 3, CMSec: 16})
				if !ok || math.Abs(p.X.Pitch-float64(dpi)/2.54/3) > 1e-10 || math.Abs(p.Y.Pitch-float64(dpi)/2.54*.032) > 1e-10 {
					t.Fatalf("fixed pitch changed: %+v", p)
				}
			}
		}
	}
}

func TestPoststackDoubleClickRoutesOnlyPlotAndReservedCtrlGesture(t *testing.T) {
	for _, tool := range []poststackCanvasTool{poststackToolIdle, poststackToolZoom} {
		for panel := 0; panel < 3; panel++ {
			if poststackDoubleClickAction(0, panel, tool) != poststackDoubleReset || poststackDoubleClickAction(8, panel, tool) != poststackDoubleTrace {
				t.Fatalf("data panel %d missed doubles", panel)
			}
		}
	}
	for _, tool := range []poststackCanvasTool{poststackToolRect, poststackToolPolygon, poststackToolAnnotationEdit} {
		if poststackDoubleClickAction(0, 0, tool) != poststackDoubleNone || poststackDoubleClickAction(8, 0, tool) != poststackDoubleNone {
			t.Fatal("editing tool bypassed")
		}
	}
	if poststackDoubleClickAction(8, -1, poststackToolIdle) != poststackDoubleNone {
		t.Fatal("decoration was treated as data")
	}
}
