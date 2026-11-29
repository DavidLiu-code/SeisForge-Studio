//go:build windows

package main

import (
	"fmt"
	"math"
	"sort"
	"strconv"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
)

// Lock the effective tone, including any current asymmetry. If B or C
// follows A, the shared range belongs to A rather than the follower.
func lockProfileColorScale(owner uintptr, panel int) error {
	key := mainDisplayKey
	if owner == compareHwnd {
		if panel < 0 || panel > 2 || compareMode == 2 {
			return fmt.Errorf("当前没有可锁定的叠后剖面色标")
		}
		key = seismicCompareKey(panel)
		if linked, follow := displayCompareOptions(owner, key); panel == 1 && linked || panel == 2 && follow {
			key = seismicCompareKey(0)
		}
	} else if owner != hwnd {
		return fmt.Errorf("当前没有可锁定的叠后剖面色标")
	}
	o := displayOwners[owner]
	if o == nil || o.surfaces[key] == nil || o.surfaces[key].order == 0 {
		return fmt.Errorf("请先打开有效的叠后剖面")
	}
	e := o.surfaces[key]
	s := displayCommittedForApply(owner, key)
	if s.Color == nil {
		return fmt.Errorf("当前剖面没有色标")
	}
	if err := s.Color.FreezeRange(); err != nil {
		return err
	}
	linked, follow := displayCompareOptions(owner, key)
	return displaySubmit(owner, key, e.s.Identity, s, linked, follow)
}

func profileAmplitudeStatus(label string, v float64) string {
	if !seismicFinite(v) {
		return " | " + label + " 缺测"
	}
	return " | " + label + " " + strconv.FormatFloat(v, 'g', -1, 64)
}

func profileRawSampleStatus(f *segy.File, trace int64, sample int, label string) string {
	v, ok := profileReadRawSample(f, trace, sample)
	if !ok {
		return ""
	}
	return profileAmplitudeStatus(label, v)
}

func profileReadRawSample(f *segy.File, trace int64, sample int) (float64, bool) {
	if f == nil || trace < 0 || trace >= f.Info.TraceCount || sample < 0 || sample >= f.Info.SamplesPerTrace {
		return 0, false
	}
	v, err := f.ReadTraceWindow(trace, sample, sample)
	if err != nil || len(v) != 1 {
		return 0, false
	}
	return v[0], true
}

// A raw difference has a published B offset from the base renderer. Refuse
// a cursor readout when the legacy raster's pair does not actually describe
// the same physical sample, rather than reporting a differently aligned value.
func profileRawDifferenceAt(a, b *segy.File, traceA, traceB int64, sampleA, bOffset int) string {
	ac, ea := profileTraceClock(a, traceA)
	bc, eb := profileTraceClock(b, traceB)
	localB := sampleA - bOffset
	const label = "A−B 振幅"
	if ea != nil || eb != nil || ac.IntervalUS != bc.IntervalUS ||
		sampleA < 0 || sampleA >= ac.SampleCount || localB < 0 || localB >= bc.SampleCount ||
		ac.OriginUS+int64(sampleA)*int64(ac.IntervalUS) != bc.OriginUS+int64(localB)*int64(bc.IntervalUS) {
		return " | A−B 无共同有效样点"
	}
	av, okA := profileReadRawSample(a, traceA, sampleA)
	bv, okB := profileReadRawSample(b, traceB, localB)
	if !okA || !okB || !seismicFinite(av) || !seismicFinite(bv) {
		return " | " + label + " 缺测"
	}
	return profileAmplitudeStatus(label, av-bv)
}

func profileSnapshotHoverTrace(s *viewFilterSnapshot, panel int, x float64, exactA bool) (int64, bool) {
	r := &s.rows[panel]
	if !exactA || panel == 0 {
		tr, _, ok := nearestCompareLineTrace(r.traces, r.coords, x)
		return tr, ok
	}
	// Same-place modes paint canvas columns on A's trace lattice. A missing
	// B/C at that exact A position stays missing even if a nearby trace exists.
	_, canonical, ok := nearestCompareLineTrace(s.rows[0].traces, s.rows[0].coords, x)
	if !ok || len(r.traces) != len(r.coords) {
		return 0, false
	}
	i := sort.Search(len(r.coords), func(i int) bool { return r.coords[i] >= canonical })
	if i == len(r.coords) || r.coords[i] != canonical || (i+1 < len(r.coords) && r.coords[i+1] == canonical) {
		return 0, false
	}
	return r.traces[i], true
}

// A-only views may have no committed filter frame. Never use this raw
// fallback when a requested filter or a committed filtered side is active.
func profileCompareUnfilteredHover(panel int, x, y float64) string {
	if compareMode == 2 || panel < 0 || panel > 2 {
		return ""
	}
	for side := range viewFilter.active {
		if (panel == 2 || side == panel) && (viewFilterDesiredSettings()[side].Enabled || viewFilter.active[side].Enabled) {
			return ""
		}
	}
	sample := int(math.Round(y)) // without a composed frame, y is panel-local
	if compareTD == nil && panel == 0 {
		step := int64(max(1, compareTraceStep))
		rank := (x - float64(compareTraceStart+1)) / float64(step)
		return profileRawSampleStatus(sf, compareTraceStart+int64(math.Round(rank))*step, sample, "原样值")
	}
	if compareTD == nil || !poststackWaveCoordinatePresent(panel, x) {
		return ""
	}
	p := seismicComparePanel(panel)
	if p == nil || p.w == 0 || len(p.coords) == 0 || x < float64(p.coords[0]) || x > float64(p.coords[len(p.coords)-1]) {
		return ""
	}
	s, err := compareLineSelectionForWorld(panel, x, y)
	if err != nil {
		return ""
	}
	if panel == 2 && len(s.Targets) == 2 {
		offset := 0
		if compareWorkspaceActive {
			offset, _ = generatedPoststackSourceStart(compareTD.fb.Info.Path)
		}
		return profileRawDifferenceAt(compareTD.fa, compareTD.fb, s.Targets[0].Trace, s.Targets[1].Trace, sample, offset)
	}
	if len(s.Targets) != 1 {
		return ""
	}
	f := compareTD.fa
	if panel == 1 {
		f = compareTD.fb
	}
	return profileRawSampleStatus(f, s.Targets[0].Trace, sample, "原样值")
}
