//go:build windows

package main

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
)

const wmVolumeAttributeSubsetReady = WM_USER + 344

// Supplements serve navigation only. They never replace the selected
// result, widen its export scope, or publish a second entry to history.
type volumeAttributeSubsetKey struct {
	primary    *attributeResult
	region     [6]float64
	owner      uintptr
	generation int64
	dimensions [2]int
}

type volumeAttributeSubset struct {
	key    volumeAttributeSubsetKey
	result *attributeResult
	err    error
}

var volumeAttributeCoverage struct {
	patches [4]*attributeResult
	request volumeAttributeSubsetKey
	ch      chan volumeAttributeSubset
	cancel  context.CancelFunc
	failed  volumeAttributeSubsetKey
	note    string
}

func volumeAttributeResetCoverage() {
	if volumeAttributeCoverage.cancel != nil {
		volumeAttributeCoverage.cancel()
	}
	volumeAttributeCoverage.patches = [4]*attributeResult{}
	volumeAttributeCoverage.request, volumeAttributeCoverage.failed = volumeAttributeSubsetKey{}, volumeAttributeSubsetKey{}
	volumeAttributeCoverage.ch, volumeAttributeCoverage.cancel, volumeAttributeCoverage.note = nil, nil, ""
}

func volumeAttributeResultCovers(r *attributeResult, loc attributeLocation, us int64) bool {
	if r == nil {
		return false
	}
	if r.Scope == attributeWholeVolume {
		// Covered here means that the request considered the position.
		// True missing/ambiguous rows are invalid; don't re-run them.
		return true
	}
	a := r.Volume
	return r.Scope == attributeSelectedVolume && float64(loc.IL) >= a[0] && float64(loc.IL) <= a[1] &&
		float64(loc.XL) >= a[2] && float64(loc.XL) <= a[3] && float64(us) >= a[4] && float64(us) <= a[5]
}

func volumeAttributeRow(r *attributeResult, patches [4]*attributeResult, loc attributeLocation, us int64) *attributeResultTrace {
	if volumeAttributeResultCovers(r, loc, us) {
		return r.rowAt(0, loc)
	}
	for _, patch := range patches {
		if volumeAttributeResultCovers(patch, loc, us) {
			return patch.rowAt(0, loc)
		}
	}
	return nil
}

func volumeAttributeSubsetRegion(il, xl []int32, loc attributeLocation, center, minimum, maximum, dt int64) ([6]float64, bool) {
	a, iOK := slices.BinarySearch(il, loc.IL)
	b, xOK := slices.BinarySearch(xl, loc.XL)
	if !iOK || !xOK || dt <= 0 || maximum < minimum || center < minimum || center > maximum {
		return [6]float64{}, false
	}
	// Size the neighborhood in recorded bins/samples, not IL/XL numbering.
	// The spatial algorithms still read their full halos outside this output.
	const radius, halfSamples = 5, int64(24)
	return [6]float64{float64(il[max(0, a-radius)]), float64(il[min(len(il)-1, a+radius)]),
		float64(xl[max(0, b-radius)]), float64(xl[min(len(xl)-1, b+radius)]),
		float64(max(minimum, center-halfSamples*dt)), float64(min(maximum, center+halfSamples*dt))}, true
}

func volumeAttributePrefetch() {
	r := volumeAttribute.result
	if r == nil || r.Scope != attributeSelectedVolume || volumeG == nil {
		return
	}
	loc := attributeLocation{IL: volumeIL, XL: volumeXL}
	center := int64(volumeActiveTimeUS(float64(volumeSample)))
	if _, ok := volumeG.TraceAt(loc.IL, loc.XL); !ok || volumeAttributeResultCovers(r, loc, center) {
		return
	}
	for _, patch := range volumeAttributeCoverage.patches {
		if volumeAttributeResultCovers(patch, loc, center) {
			return
		}
	}
	clock := activeVolumeSampleClock()
	region, ok := volumeAttributeSubsetRegion(volumeG.InlineValues, volumeG.CrosslineValues, loc, center,
		int64(volumeActiveTimeUS(float64(volumeSampleMin))), int64(volumeActiveTimeUS(float64(volumeSampleMax))), int64(clock.IntervalUS))
	if !ok {
		return
	}
	w, h := clientSize(volumeHwnd)
	key := volumeAttributeSubsetKey{primary: r, region: region, owner: volumeHwnd, generation: atomic.LoadInt64(&volumeGen), dimensions: [2]int{w, h}}
	if key == volumeAttributeCoverage.request || key == volumeAttributeCoverage.failed {
		return
	}
	if volumeAttributeCoverage.cancel != nil {
		volumeAttributeCoverage.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan volumeAttributeSubset, 1)
	volumeAttributeCoverage.ch, volumeAttributeCoverage.cancel, volumeAttributeCoverage.request = ch, cancel, key
	volumeAttributeCoverage.note = fmt.Sprintf("正在计算未覆盖窗 · IL %d / XL %d · %s", loc.IL, loc.XL, formatAdaptiveTimeMS(float64(center)/1000))
	src := r.Sources[0]
	src.source.geometry = volumeG // immutable index; bg request opens a separate Reader
	q := attributeRequest{Scope: attributeSelectedVolume, Line: volumeIL, Spec: r.Spec, Volume: region,
		Owner: volumeHwnd, Sources: [2]attributeSourceChoice{src}, Dimensions: viewFilterCurrentStyle().clientSize}
	go func() {
		patch, e := computeAttributeResult(ctx, q)
		if ctx.Err() != nil {
			return
		}
		ch <- volumeAttributeSubset{key: key, result: patch, err: e}
		pPostMessageW.Call(key.owner, wmVolumeAttributeSubsetReady, 0, 0)
	}()
}

func volumeAttributeSubsetFinish() {
	select {
	case f := <-volumeAttributeCoverage.ch:
		if f.key != volumeAttributeCoverage.request || f.key.primary != volumeAttribute.result ||
			f.key.owner != volumeHwnd || f.key.generation != atomic.LoadInt64(&volumeGen) || !volumeAttributeApplicable() {
			return
		}
		volumeAttributeCoverage.request, volumeAttributeCoverage.ch, volumeAttributeCoverage.cancel, volumeAttributeCoverage.note = volumeAttributeSubsetKey{}, nil, nil, ""
		if f.err != nil {
			volumeAttributeCoverage.failed = f.key
			volumeAttributeCoverage.note = "无法计算未覆盖窗：" + f.err.Error()
		} else {
			for i := len(volumeAttributeCoverage.patches) - 1; i > 0; i-- {
				volumeAttributeCoverage.patches[i] = volumeAttributeCoverage.patches[i-1]
			}
			volumeAttributeCoverage.patches[0] = f.result
		}
		loc := attributeLocation{volumeIL, volumeXL}
		us := int64(volumeActiveTimeUS(float64(volumeSample)))
		if !volumeAttributeResultCovers(volumeAttribute.result, loc, us) &&
			(us >= int64(f.key.region[4]) && us <= int64(f.key.region[5]) && float64(loc.IL) >= f.key.region[0] && float64(loc.IL) <= f.key.region[1] &&
				float64(loc.XL) >= f.key.region[2] && float64(loc.XL) <= f.key.region[3]) {
			if volumeAttributeCoverage.note != "" {
				updateVolumeStatusLine(volumeAttributeCoverage.note)
			}
			invalidateVolumeBase()
		}
	default:
	}
}
