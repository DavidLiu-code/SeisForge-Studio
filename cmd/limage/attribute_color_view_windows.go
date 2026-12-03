//go:build windows

package main

import (
	"context"
	"fmt"
	"slices"

	core "github.com/DavidLiu-code/SeisForge-Studio/internal/attribute"
	d "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
)

var attributeLiveColors = map[string]d.ColorMapping{}
var attributeLegendVisibility = map[string]bool{}

func attributeLegendKey(r *attributeResult, panel, c int) string {
	return fmt.Sprintf("%d/%d/%s", panel, c, attributeViewColorKey(r, c))
}

func attributeViewColorKey(r *attributeResult, c int) string {
	role := "attribute"
	if c == 0 {
		return "input/" + r.Sources[0].Path
	} else if c == 4 {
		role = "difference"
	} else if c == 2 {
		role = "fusion"
	} else if r.Paired && r.unitFor(0) != r.unitFor(1) {
		role += "/" + r.unitFor(boolToInt(c == 3))
	}
	// A/B before/after deliberately share one mapping, separate from the
	// input amplitudes and any derived difference.
	return string(r.Spec.Kind) + "/" + role
}

func attributeViewDisplayKey(panel int) string { return fmt.Sprintf("attribute-panel-%d", panel) }

func attributeOpenToolbarColor() bool {
	if attributeViewIsOpen() {
		for _, i := range []int{1, 0, 2} {
			if p := attributeView.plots[i]; p.box.Right > p.box.Left && p.component != 0 && !p.curve {
				return displayOpenToolbarColor(compareHwnd, attributeViewDisplayKey(i))
			}
		}
	}
	return false
}

func attributeViewColorOverride(r *attributeResult, c int, fallback d.ColorMapping) d.ColorMapping {
	m, ok := attributeLiveColors[attributeViewColorKey(r, c)]
	if !ok && c == 2 {
		// Fusion initially follows B's attribute colors; an explicit fusion
		// edit can retain a separate mapping and show its own legend.
		m, ok = attributeLiveColors[attributeViewColorKey(r, 1)]
		m.Hidden, m.VisibilitySet = fallback.Hidden, fallback.VisibilitySet
	}
	if ok {
		if m.EffectiveRangePolicy() != d.ManualRange || c != 0 && r.Spec.Kind == core.Phase {
			m.Range = fallback.Range
		}
		if c != 0 && r.Spec.Kind == core.Phase {
			m.Stops = fallback.Stops // preserve the cyclic endpoints
		}
		return m
	}
	return fallback
}

func attributeRegisterViewColor(r *attributeResult, panel, component int, layout displayPlotLayout, mapping d.ColorMapping) {
	key := attributeViewDisplayKey(panel)
	id := r.ID + "/" + attributeViewColorKey(r, component)
	set := func(s d.Settings) error {
		if !attributeViewIsOpen() || attributeCurrentResult() != r || s.Color == nil {
			return fmt.Errorf("属性视图已经更换")
		}
		m := *s.Color
		m.Stops = slices.Clone(m.Stops)
		if m.VisibilitySet {
			attributeLegendVisibility[attributeLegendKey(r, panel, component)] = !m.Hidden
		}
		attributeLiveColors[attributeViewColorKey(r, component)] = m
		attributeView.rasters = [3]attributeViewRaster{}
		attributeView.flips = [3]attributeViewRaster{}
		attributeView.wipe = [2]attributeViewRaster{}
		volumeAttributeInvalidateMapping(r)
		invalidateCompareBase()
		return nil
	}
	read := func(ctx context.Context) (d.Stats, error) {
		var s d.Stats
		for side, rows := range r.Rows {
			for _, row := range rows {
				if err := ctx.Err(); err != nil {
					return s, err
				}
				if component == 0 {
					if side == 0 {
						for _, v := range row.Input {
							s.Add(v)
						}
					}
				} else if component == 4 {
					if side == 0 && attributeViewGuided(r) {
						if v, ok := r.differenceAt(row.Location, 0); ok {
							s.Add(v)
						}
					} else if side == 0 {
						start := row.Clock.OriginUS + int64(row.First)*int64(row.Clock.IntervalUS)
						for j := range row.Values {
							if v, ok := r.differenceAt(row.Location, start+int64(j)*int64(row.Clock.IntervalUS)); ok {
								s.Add(v)
							}
						}
					}
				} else if attributeViewGuided(r) {
					if row.StatisticValid {
						s.Add(row.Statistic)
					}
				} else {
					for j, v := range row.Values {
						if j < len(row.Valid) && row.Valid[j] {
							s.Add(v)
						}
					}
				}
			}
		}
		return s, nil
	}
	previous := false
	if o := displayOwners[compareHwnd]; o != nil {
		if e := o.surfaces[key]; e != nil && e.s.Identity == id {
			previous = true
		}
	}
	displayRegister(compareHwnd, key, displaySurface{Title: layout.CompareTitle, Identity: id, StatsVersion: id,
		ColorDomain: attributeViewColorKey(r, component), Color: &mapping, Plot: layout.Plot, ColorRegion: layout.ColorRegion, ColorTicks: layout.ColorTicks, ReadStats: read, Apply: set})
	if !previous {
		// Unlike legacy seismic A, a new attribute needs a visible units
		// legend so frequency, phase and amplitude cannot look interchangeable.
		displayOwners[compareHwnd].surfaces[key].legendShown = !mapping.Hidden
	}
}

func attributeRememberLegend(owner uintptr, key string, shown bool) {
	if owner != compareHwnd || !attributeViewIsOpen() {
		return
	}
	for i, p := range attributeView.plots {
		if key == attributeViewDisplayKey(i) && p.box.Right > p.box.Left {
			attributeLegendVisibility[attributeLegendKey(attributeCurrentResult(), i, p.component)] = shown
			return
		}
	}
}
