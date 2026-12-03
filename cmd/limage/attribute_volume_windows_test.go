//go:build windows

package main

import (
	"context"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/attribute"
	d "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/testsegy"
)

func TestAttributeVolumeFlatLayoutKeepsAxisLabelsOutOfAdjacentRasters(t *testing.T) {
	for _, tc := range []struct{ dpi, width, height, gutter int }{
		{96, 720, 570, 60}, {120, 720, 570, 75}, {144, 900, 680, 90},
		{144, 340, 400, 48},
	} {
		area := RECT{Left: 17, Top: 131, Right: int32(17 + tc.width), Bottom: int32(131 + tc.height)}
		r := volumeAttributeFlatRects(area, tc.dpi)
		for i, plot := range r {
			prevRight := area.Left
			if i != 0 {
				prevRight = r[i-1].Right
			}
			if plot.Left-prevRight != int32(tc.gutter) || plot.Right > area.Right || plot.Right <= plot.Left || plot.Bottom > area.Bottom ||
				plot.Top != r[0].Top || plot.Bottom != r[0].Bottom || plot.Right-plot.Left != r[0].Right-r[0].Left {
				t.Fatalf("DPI %d, width %d, cut %d: axis/raster separation failed: %+v", tc.dpi, tc.width, i, r)
			}
		}
	}
	for _, title := range []string{"Inline 1873", "Crossline 475", "Time Slice 1.28 s"} {
		if got := volumeAttributeFlatSliceTitle(title + " · 沿反射面振幅曲率（振幅/m²）"); got != title {
			t.Fatalf("split cut title lost physical identity: %q", got)
		}
		if got := volumeAttributeFlatSliceTitle(title); got != title {
			t.Fatalf("split raw cut title changed: %q", got)
		}
	}
}

func TestAttributeVolumeThreeOrthogonalPicksAndTexture(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	path := filepath.Join(t.TempDir(), "orthogonal.sgy")
	il := []int32{702, 700, 704, 700, 702, 704, 704, 700}
	xl := []int32{110, 100, 105, 110, 105, 110, 100, 105}
	o := testsegy.Options{Rows: 1, Cols: len(il), Samples: 32, SampleIntervalUS: 2000}
	for i := range il {
		o.TraceHeaders = append(o.TraceHeaders, testsegy.TraceHeader{Inline: il[i], Crossline: xl[i], SampleCount: 32,
			DelayMS: 800 + 2*(i%2), SampleIntervalUS: 2000})
	}
	o.SampleValue = func(i, k int) float32 {
		if o.TraceHeaders[i].DelayMS+k*2 == 820 {
			return float32(i + 1)
		}
		return 0
	}
	if err := testsegy.Write(path, o); err != nil {
		t.Fatal(err)
	}
	f, err := segy.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	g, _, err := f.BuildGeometryIndexCached(189, 193, 1)
	if err != nil {
		t.Fatal(err)
	}
	id, err := f.SourceFileInfo()
	if err != nil {
		t.Fatal(err)
	}
	src := attributeSourceChoice{Label: "A", Path: path, Dataset: attributeDatasetPath(path), mapBytes: compareHeaderMapping{189, 193},
		source: compareExportSource{path: path, identity: id, geometry: g, physical: [3]int64{0, 7, 1}, samples: 32, dt: 2000}}
	q := attributeRequest{Scope: attributeWholeVolume, Mode: 0, Line: 702, Sources: [2]attributeSourceChoice{src},
		Spec: attribute.Params{Kind: attribute.RMS, Mode: attribute.Sliding, WindowMS: 2, MinValid: 1}}
	ctx := context.Background()
	res, err := computeAttributeResult(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	clock := segy.TraceSampleClock{OriginUS: 800000, IntervalUS: 2000, SampleCount: 32}
	h, _, _ := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("STATIC"))), 0, WS_POPUP, 0, 0, 1544, 962, 0, 0, 0, 0)
	if h == 0 {
		t.Fatal("hidden volume geometry window")
	}
	defer pDestroyWindow.Call(h)
	oldH, oldG, old3D, oldFocus := volumeHwnd, volumeG, volume3D, volumeFocusPanel
	a, b, c, e, s := volumeIL, volumeXL, volumeSampleMin, volumeSampleMax, volumeSample
	volumeHwnd, volumeG, volume3D, volumeFocusPanel = h, g, false, -1
	volumeIL, volumeXL, volumeSampleMin, volumeSampleMax, volumeSample = 702, 105, 0, 31, 10
	defer func() {
		volumeHwnd, volumeG, volume3D, volumeFocusPanel = oldH, oldG, old3D, oldFocus
		volumeIL, volumeXL, volumeSampleMin, volumeSampleMax, volumeSample = a, b, c, e, s
	}()
	for panel, direction := range []string{"Inline", "Crossline", "Time Slice"} {
		x, y, ok := volumePixelAtWorld(panel, 702, 105, 10)
		i, j, k, mapped := volumeWorldAtPixel(panel, x, y)
		pick, live := volumeAttributePick(g, clock, 0, 31, i, j, k)
		if !ok || !mapped || !live || pick.location != (attributeLocation{702, 105}) || pick.us != 820000 {
			t.Fatalf("%s screen (%d,%d) -> got %+v (%v/%v/%v)", direction, x, y, pick, ok, mapped, live)
		}
		row := res.rowAt(0, pick.location)
		input, value, _, inputOK, valueOK := row.sampleAt(pick.us)
		if row.Trace != 4 || !inputOK || !valueOK || input != 5 || value != 5 {
			t.Fatalf("%s input %g, RMS %g, trace %d", direction, input, value, row.Trace)
		}
		key := volumeAttributeFrameKey{result: res, clock: clock, first: 0, last: 31, sample: 10, il: 702, xl: 105, mode: 1}
		height := 32
		if panel == 2 {
			height = 3
		}
		mapping := d.ColorMapping{Range: d.Range{Min: 0, Max: 5}, Stops: []d.GradientStop{{Position: 0, Color: d.RGB{}}, {Position: 1, Color: d.RGB{R: 255}}}}
		texture := volumeAttributeTexture(ctx, key, g, panel, comparePanel{w: 3, h: height}, mapping)
		y = 10
		if panel == 2 {
			y = 1
		}
		pos := (y*3 + 1) * 4
		if len(texture.bgra) != 12*height || texture.bgra[pos+2] != 255 {
			t.Fatalf("%s did not render the known attribute peak", direction)
		}
		if panel == 2 && texture.bgra[(1*3)*4+2] != 244 {
			t.Fatal("missing IL702/XL100 was painted with another trace")
		}
		t.Logf("%s picked IL702/XL105 at 820ms, source physical trace 5, amplitude=5 RMS=5", direction)
	}
	if _, ok := volumeAttributePick(g, clock, 0, 31, 702, 100, 10); ok {
		t.Fatal("missing trace picked")
	}
}

func TestAttributeVolumeSelectedRangeLinkedSplitAndFusion(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "selected-volume.sgy")
	const ni, nx, ns = 17, 21, 501
	const targetUS, targetIndex = 1240000, 220
	target := attributeLocation{1024, 2050}
	missing := attributeLocation{1024, 2045}
	opt := testsegy.Options{Rows: 1, Cols: ni*nx - 1, Samples: ns, SampleIntervalUS: 2000}
	var amplitudes []float32
	for i := ni - 1; i >= 0; i-- {
		for j := nx - 1; j >= 0; j-- {
			loc := attributeLocation{int32(1000 + 3*i), int32(2000 + 5*j)}
			if loc == missing {
				continue
			}
			opt.TraceHeaders = append(opt.TraceHeaders, testsegy.TraceHeader{Inline: loc.IL, Crossline: loc.XL,
				DelayMS: 800 + 2*((i+j)%3), SampleCount: ns, SampleIntervalUS: 2000})
			amplitudes = append(amplitudes, float32(10+i+2*j))
		}
	}
	opt.SampleValue = func(tr, k int) float32 {
		if opt.TraceHeaders[tr].DelayMS+2*k == targetUS/1000 {
			return amplitudes[tr]
		}
		return 0
	}
	if err := testsegy.Write(path, opt); err != nil {
		t.Fatal(err)
	}
	f, err := segy.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	g, _, err := f.BuildGeometryIndexCached(189, 193, 1)
	if err != nil {
		t.Fatal(err)
	}
	id, err := f.SourceFileInfo()
	if err != nil {
		t.Fatal(err)
	}
	src := attributeSourceChoice{Label: "bounded volume", Path: path, Dataset: attributeDatasetPath(path), mapBytes: compareHeaderMapping{189, 193},
		source: compareExportSource{path: path, identity: id, geometry: g, physical: [3]int64{0, ni*nx - 2, 1}, samples: ns, dt: 2000}}
	region := [6]float64{1018, 1030, 2040, 2060, 1180000, 1320000}
	params := attribute.Params{Kind: attribute.RMS, Mode: attribute.Sliding, WindowMS: 2, MinValid: 1}
	q := attributeRequest{Scope: attributeSelectedVolume, Line: target.IL, Volume: region, Sources: [2]attributeSourceChoice{src}, Spec: params}
	res, err := computeAttributeResult(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows[0]) != 24 || res.Volume != region || res.rowAt(0, missing) != nil || !volumeAttributeCompatible(res) {
		t.Fatalf("bounded region not preserved: %d rows %v", len(res.Rows[0]), res.Volume)
	}
	row := res.rowAt(0, target)
	amp, value, win, ampOK, valueOK := row.sampleAt(targetUS)
	if amp != 38 || value != 38 || !ampOK || !valueOK || win.Count != 1 || len(row.Values) != 71 {
		t.Fatalf("expected clip with target 38 at 1240ms; got amp/value %g/%g, gates %+v, row samples %d", amp, value, win, len(row.Values))
	}
	if _, _, _, input, a := row.sampleAt(1178000); input || a {
		t.Fatal("primary result silently extrapolated an uncomputed sample")
	}
	q.Volume[0], q.Volume[1] = q.Volume[1], q.Volume[0]
	if _, err := computeAttributeResult(ctx, q); err == nil {
		t.Fatal("flipped physical bounds were accepted")
	}
	clock := segy.TraceSampleClock{OriginUS: 800000, IntervalUS: 2000, SampleCount: ns}
	m := d.ColorMapping{Range: d.Range{Min: 0, Max: 38}, Stops: []d.GradientStop{{Position: 0, Color: d.RGB{}}, {Position: 1, Color: d.RGB{R: 200}}}}
	for p, dimensions := range [3][2]int{{nx, ns}, {ni, ns}, {nx, ni}} {
		key := volumeAttributeFrameKey{result: res, clock: clock, first: 0, last: ns - 1, sample: targetIndex, il: target.IL, xl: target.XL, mode: volumeAttributeOnly}
		w, h := dimensions[0], dimensions[1]
		raw := comparePanel{w: w, h: h, bgra: make([]byte, 4*w*h)}
		for i := 0; i < len(raw.bgra); i += 4 {
			raw.bgra[i], raw.bgra[i+1], raw.bgra[i+2] = 10, 20, 30
		}
		pixels := volumeAttributeTexture(ctx, key, g, p, raw, m)
		i := 4 * (targetIndex*w + 10)
		if p == 1 {
			i = 4 * (targetIndex*w + 8)
		} else if p == 2 {
			i = 4 * (8*w + 10)
		}
		if pixels.bgra[i+2] != 200 {
			t.Fatalf("direction %d physical target not visible in attribute colors; R=%d", p, pixels.bgra[i+2])
		}
		key.mode = volumeAttributeFusion
		fused := volumeAttributeTexture(ctx, key, g, p, raw, m)
		if got := fused.bgra[i : i+4]; got[0] != 5 || got[1] != 10 || got[2] != 115 {
			t.Fatalf("direction %d misregistered fusion: got BGRA %v", p, got)
		}
	}
	h, _, _ := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("STATIC"))), 0, WS_POPUP, 0, 0, 1544, 900, 0, 0, 0, 0)
	if h == 0 {
		t.Fatal("hidden HWND")
	}
	defer pDestroyWindow.Call(h)
	oldH, oldState, oldAttr, oldCoverage, old3D, oldFocus, oldCmp, oldVC := volumeHwnd, captureVolumeSceneState(), volumeAttribute, volumeAttributeCoverage, volume3D, volumeFocusPanel, volumeCompareMode, vc
	volumeHwnd, volumePath, volumeF, volumeG, volumeClock, volume3D, volumeFocusPanel, volumeCompareMode = h, path, f, g, clock, false, -1, false
	volumeIL, volumeXL, volumeSample, volumeSampleMin, volumeSampleMax = target.IL, target.XL, targetIndex, 0, ns-1
	volumeAttribute.result, volumeAttribute.mode = res, volumeAttributeSplit
	volumeAttributeCoverage.patches = [4]*attributeResult{}
	vc = volumeControls{}
	defer func() {
		volumeAttributeResetCoverage()
		volumeHwnd, volumeAttribute, volumeAttributeCoverage, volume3D, volumeFocusPanel, volumeCompareMode, vc =
			oldH, oldAttr, oldCoverage, old3D, oldFocus, oldCmp, oldVC
		applyVolumeSceneState(oldState)
	}()
	if !volumeAttributeMatchesScene(res, captureVolumeSceneState()) {
		t.Fatal("same identity rejected")
	}
	bad := *res
	bad.Sources[0].mapBytes.xl = 21
	if volumeAttributeMatchesScene(&bad, captureVolumeSceneState()) {
		t.Fatal("wrong geometry mapping accepted")
	}
	w, hg := clientSize(h)
	dpi := displayDPI(h)
	for side, viewport := range volumeAttributeSplitRects(w, hg, dpi) {
		for p := 0; p < 3; p++ {
			volumeRenderRectOverride = &viewport
			x, y, ok := volumePixelAtWorld(p, float64(target.IL), float64(target.XL), targetIndex)
			volumeRenderRectOverride = nil
			pick, picked := volumeAttributeAtPixel(x, y)
			if !ok || !picked || pick.location != target || pick.us != targetUS {
				t.Fatalf("side %d direction %d screen %d/%d picks %+v", side, p, x, y, pick)
			}
		}
	}
	volumeSample = 85
	volumeAttributePrefetch()
	ch := volumeAttributeCoverage.ch
	if ch == nil {
		t.Fatal("navigation to an uncomputed region did not request background samples")
	}
	select {
	case got := <-ch:
		ch <- got
		volumeAttributeSubsetFinish()
	case <-time.After(8 * time.Second):
		t.Fatal("background region timed out")
	}
	supplement := volumeAttributeRow(res, volumeAttributeCoverage.patches, target, 970000)
	if supplement == nil || volumeAttributeResultCovers(res, target, 970000) || res.Volume != region || len(res.Rows[0]) != 24 {
		t.Fatal("supplement missing or original result/export coverage changed")
	}
	if a, v, _, v0, v1 := supplement.sampleAt(970000); a != 0 || v != 0 || !v0 || !v1 {
		t.Fatalf("true zero in on-demand region lost: %g / %g %t %t", a, v, v0, v1)
	}
	if primaryAgain := volumeAttributeRow(res, volumeAttributeCoverage.patches, target, targetUS); primaryAgain != row {
		t.Fatal("background result replaced the selected result")
	}
	stale := volumeAttributeSubsetKey{primary: res, region: region, owner: h, generation: atomic.LoadInt64(&volumeGen) - 1}
	volumeAttributeCoverage.request, volumeAttributeCoverage.ch = stale, make(chan volumeAttributeSubset, 1)
	patches := volumeAttributeCoverage.patches
	volumeAttributeCoverage.ch <- volumeAttributeSubset{key: stale, result: res}
	volumeAttributeSubsetFinish()
	if volumeAttributeCoverage.patches != patches {
		t.Fatal("stale background completion was accepted after generation change")
	}
	t.Log("17×21×501 phased SEG-Y (3/5 numbering, 800 ms + trace delay, one missing bin): both sides × three cuts and fusion match IL1024/XL2050, 1240 ms, input/attribute 38")
}

func TestAttributeVolumeSplitKeepsEqualRectangles(t *testing.T) {
	for _, dpi := range []int{96, 120, 144} {
		for _, width := range []int{920, 1500, 1930} {
			a := volumeAttributeSplitRects(width, 977, dpi)
			if a[0].Right-a[0].Left != a[1].Right-a[1].Left || a[0].Top != a[1].Top || a[0].Bottom != a[1].Bottom {
				t.Fatalf("misaligned at %d dpi: %v", dpi, a)
			}
			if a[1].Left <= a[0].Right || int(a[1].Right) >= width {
				t.Fatalf("overlap or missing outside legend room: %v", a)
			}
			statusBottom := displayPixelDIP(104, dpi) // status band taller than the fallback
			top, bottom := volumeAttributeSplitTitleBand(dpi, statusBottom)
			live := volumeAttributeSplitRectsBelow(width, 977, dpi, statusBottom)
			if top <= statusBottom || bottom-top < displayPixelDIP(20, dpi) ||
				int(live[0].Top) <= bottom || live[0].Top != live[1].Top || live[0].Top <= a[0].Top {
				t.Fatalf("heading overlaps native status or plots at %d DPI: status=%d title=%d:%d default=%v live=%v", dpi, statusBottom, top, bottom, a, live)
			}
		}
	}
}
