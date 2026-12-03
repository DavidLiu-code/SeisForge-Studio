//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/testsegy"
)

type volumeExportFixtureTrace struct {
	il, xl int32
	amp    float32
}

var volumeExportFixtureTraces = []volumeExportFixtureTrace{
	{1870, 184, 1}, {1870, 185, 2}, {1870, 186, 3},
	{1871, 184, 4}, {1871, 185, 5}, {1871, 186, 0}, // a real zero-valued trace
}

func writeVolumeExportAlignmentFixture(t *testing.T, path string, delay, dt int, traces []volumeExportFixtureTrace) {
	t.Helper()
	writeVolumeExportAlignmentFixtureClocks(t, path, dt, traces, func(int) (int, int) { return delay, 32 })
}

func writeVolumeExportAlignmentFixtureClocks(t *testing.T, path string, dt int, traces []volumeExportFixtureTrace, clock func(int) (delay, samples int)) {
	t.Helper()
	headers := make([]testsegy.TraceHeader, len(traces))
	for i, tr := range traces {
		delay, samples := clock(i)
		headers[i] = testsegy.TraceHeader{Inline: tr.il, Crossline: tr.xl, DelayMS: delay,
			CDP: (tr.il-1870)*100 + tr.xl, SampleCount: samples, SampleIntervalUS: dt}
	}
	if err := testsegy.Write(path, testsegy.Options{Rows: 1, Cols: len(traces), Samples: 32,
		SampleIntervalUS: dt, TraceHeaders: headers, SampleValue: func(trace, sample int) float32 {
			if headers[trace].DelayMS*1000+sample*dt == 820000 {
				return traces[trace].amp
			}
			return 0
		}}); err != nil {
		t.Fatal(err)
	}
}

type volumeExportWireTrace struct {
	il, xl, cdp int32
	delay, dt   int
	samples     []float64
}

// Decode the bytes with standard word offsets, without using the SEG-Y reader under test.
func readVolumeExportAlignmentWire(t *testing.T, path string) []volumeExportWireTrace {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 3600 {
		t.Fatalf("truncated reel header: %d bytes", len(raw))
	}
	bo := binary.BigEndian
	reelDT, reelNS, format, ext := int(bo.Uint16(raw[3216:])), int(bo.Uint16(raw[3220:])), bo.Uint16(raw[3224:]), int(bo.Uint16(raw[3504:]))
	size := 4
	if format == 6 {
		size = 8
	} else if format != 5 {
		t.Fatalf("unexpected fixture output format %d", format)
	}
	dataStart, stride := 3600+3200*ext, 240+size*reelNS
	if reelNS == 0 || dataStart > len(raw) || (len(raw)-dataStart)%stride != 0 {
		t.Fatalf("bad trace block: file=%d data-start=%d stride=%d", len(raw), dataStart, stride)
	}
	var traces []volumeExportWireTrace
	for at := dataStart; at < len(raw); at += stride {
		row := raw[at : at+stride]
		ns, dt := int(bo.Uint16(row[114:])), int(bo.Uint16(row[116:]))
		if ns != reelNS || dt != reelDT {
			t.Fatalf("trace %d binary/trace axis mismatch: ns=%d/%d dt=%d/%d", len(traces), reelNS, ns, reelDT, dt)
		}
		tr := volumeExportWireTrace{il: int32(bo.Uint32(row[188:])), xl: int32(bo.Uint32(row[192:])), cdp: int32(bo.Uint32(row[20:])),
			delay: int(int16(bo.Uint16(row[108:]))), dt: dt, samples: make([]float64, ns)}
		for i := range tr.samples {
			word := row[240+i*size:]
			if size == 4 {
				tr.samples[i] = float64(math.Float32frombits(bo.Uint32(word)))
			} else {
				tr.samples[i] = math.Float64frombits(bo.Uint64(word))
			}
		}
		traces = append(traces, tr)
	}
	return traces
}

func volumeAlignmentReorderedB(control bool) []volumeExportFixtureTrace {
	traces := make([]volumeExportFixtureTrace, len(volumeExportFixtureTraces))
	for i, tr := range volumeExportFixtureTraces {
		if i == 0 && control {
			tr.amp = 0.75
		}
		traces[len(traces)-1-i] = tr
	}
	return traces
}

func volumeAlignmentRequest(a, b compareExportSource, kind int) volumeRangeExportRequest {
	return volumeRangeExportRequest{kind: kind, sources: [2]volumeRangeExportSource{
		{path: a.path, geometry: a.geometry, identity: a.identity}, {path: b.path, geometry: b.geometry, identity: b.identity},
	}, il0: 1870, il1: 1871, xl0: 184, xl1: 186, t0: 808, t1: 832}
}

func verifyVolumeAlignmentWire(t *testing.T, got []volumeExportWireTrace, want []volumeExportFixtureTrace) float64 {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("trace count %d, want %d", len(got), len(want))
	}
	var maximum float64
	for i, tr := range got {
		w := want[i]
		if tr.il != w.il || tr.xl != w.xl || tr.cdp != (w.il-1870)*100+w.xl || tr.delay != 808 || tr.dt != 2000 || len(tr.samples) != 13 {
			t.Fatalf("wire trace %d: got IL=%d XL=%d CDP=%d Delay=%d ms dt=%d μs ns=%d; want IL=%d XL=%d CDP=%d Delay=808 ms dt=2000 μs ns=13", i, tr.il, tr.xl, tr.cdp, tr.delay, tr.dt, len(tr.samples), w.il, w.xl, (w.il-1870)*100+w.xl)
		}
		for k, sample := range tr.samples {
			expected := 0.0
			if k == 6 { // 808 + 6*2 = 820 ms, regardless of either source's Delay.
				expected = float64(w.amp)
			}
			if sample != expected {
				t.Fatalf("wire trace IL%d XL%d sample %d (%d ms)=%g, want %g", tr.il, tr.xl, k, 808+2*k, sample, expected)
			}
			maximum = math.Max(maximum, math.Abs(sample))
		}
	}
	return maximum
}

func TestVolumeRangeExportPhysicalTime(t *testing.T) {
	ctx := context.Background()
	for _, control := range []bool{false, true} {
		name := "equal-reflections"
		if control {
			name = "quarter-amplitude-control"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			pathA, pathB := filepath.Join(dir, "VolumeQA_A.sgy"), filepath.Join(dir, "VolumeQA_B.sgy")
			writeVolumeExportAlignmentFixture(t, pathA, 800, 2000, volumeExportFixtureTraces)
			writeVolumeExportAlignmentFixture(t, pathB, 804, 2000, volumeAlignmentReorderedB(control))
			read := func(path string) []byte {
				t.Helper()
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			beforeA, beforeB := read(pathA), read(pathB)
			a, b := numericalExportFixtureSource(t, pathA), numericalExportFixtureSource(t, pathB)
			for kind, label := range []string{"A", "B", "Delta"} {
				req := volumeAlignmentRequest(a, b, kind)
				plan, err := planVolumeRangeExport(ctx, req)
				if err != nil {
					t.Fatalf("plan %s: %v", label, err)
				}
				out := filepath.Join(dir, label+"-3D.sgy")
				if err := executeVolumeRangeExport(ctx, out, plan, nil, nil); err != nil {
					t.Fatalf("execute %s: %v", label, err)
				}
				want := append([]volumeExportFixtureTrace(nil), volumeExportFixtureTraces...)
				if kind == 1 && control {
					want[0].amp = .75
				}
				if kind == 2 {
					for i := range want {
						want[i].amp = 0
					}
					if control {
						want[0].amp = .25
					}
				}
				got := readVolumeExportAlignmentWire(t, out)
				maximum := verifyVolumeAlignmentWire(t, got, want)
				t.Logf("%s wire readback: %d traces × %d samples; dt=%d μs; Delay=%d ms; first trace sample[6]=%g; max |amplitude|=%g", label, len(got), len(got[0].samples), got[0].dt, got[0].delay, got[0].samples[6], maximum)
				lineReq := req
				lineReq.il1 = lineReq.il0
				linePlan, err := planVolumeRangeExport(ctx, lineReq)
				if err != nil {
					t.Fatal(err)
				}
				line3D := filepath.Join(dir, label+"-inline-3D.sgy")
				if err := executeVolumeRangeExport(ctx, line3D, linePlan, nil, nil); err != nil {
					t.Fatal(err)
				}
				capture := compareExportCapture{key: viewFilterKey{line: 1870}, actualLine: 1870, hasGeometry: true,
					axis: "Inline", axisUnits: "Crossline", sources: [2]compareExportSource{a, b}}
				line2D, err := planNumericalCompareExport(ctx, capture, compareExportSelection{kind: kind,
					scope: compareExportManual, manual: compareExportBounds{184, 186, 808000, 832000}})
				if err != nil {
					t.Fatalf("plan matching 2-D Inline %s: %v", label, err)
				}
				out2D := filepath.Join(dir, label+"-inline-2D.sgy")
				if err := executeNumericalCompareExport(ctx, out2D, line2D, nil); err != nil {
					t.Fatalf("execute matching 2-D Inline %s: %v", label, err)
				}
				rows3D, rows2D := readVolumeExportAlignmentWire(t, line3D), readVolumeExportAlignmentWire(t, out2D)
				verifyVolumeAlignmentWire(t, rows3D, want[:3])
				if !reflect.DeepEqual(rows3D, rows2D) {
					t.Fatalf("%s 2-D and 3-D Inline disagree: 2D=%+v 3D=%+v", label, rows2D, rows3D)
				}
				t.Logf("%s Inline 1870: 3 decoded rows, IL/XL/CDP/Delay/dt and all samples are identical between 2D and 3D", label)
			}
			if !bytes.Equal(read(pathA), beforeA) || !bytes.Equal(read(pathB), beforeB) {
				t.Fatal("source SEG-Y modified")
			}
		})
	}
}

func TestVolumeRangeExportGeometryAndClockBoundaries(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	aPath := filepath.Join(dir, "base.sgy")
	writeVolumeExportAlignmentFixture(t, aPath, 800, 2000, volumeExportFixtureTraces)
	base := numericalExportFixtureSource(t, aPath)
	orderedB := volumeAlignmentReorderedB(false)
	for _, tc := range []struct {
		name              string
		rows              []volumeExportFixtureTrace
		delay, dt         int
		duplicateA        bool
		wantErrorsContain []string
	}{
		{"reordered-missing-interior", append(append([]volumeExportFixtureTrace(nil), orderedB[:4]...), orderedB[5]), 804, 2000, false, nil},
		{"ambiguous-duplicate-B", append(orderedB[:len(orderedB):len(orderedB)], orderedB[0]), 804, 2000, false, []string{"重复", "歧义", "duplicate", "ambiguous"}},
		{"ambiguous-duplicate-A", orderedB, 804, 2000, true, []string{"重复", "歧义", "duplicate", "ambiguous"}},
		{"different-interval", orderedB, 804, 1000, false, []string{"采样间隔", "sample interval"}},
		{"fractional-grid-offset", orderedB, 805, 2000, false, []string{"网格", "偏移", "common sample grid"}},
		{"no-common-time", orderedB, 900, 2000, false, []string{"没有", "交集", "overlap", "no common"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bPath := filepath.Join(dir, tc.name+"-B.sgy")
			writeVolumeExportAlignmentFixture(t, bPath, tc.delay, tc.dt, tc.rows)
			b := numericalExportFixtureSource(t, bPath)
			a := base
			if tc.duplicateA {
				path := filepath.Join(dir, "duplicate-A.sgy")
				traces := append(append([]volumeExportFixtureTrace(nil), volumeExportFixtureTraces...), volumeExportFixtureTraces[0])
				writeVolumeExportAlignmentFixture(t, path, 800, 2000, traces)
				a = numericalExportFixtureSource(t, path)
			}
			plan, err := planVolumeRangeExport(ctx, volumeAlignmentRequest(a, b, 2))
			if len(tc.wantErrorsContain) > 0 {
				if err == nil {
					t.Fatal("invalid comparison was accepted")
				}
				for _, want := range tc.wantErrorsContain {
					if strings.Contains(err.Error(), want) {
						t.Log(err)
						return
					}
				}
				t.Fatalf("unexpected diagnostic: %v (want one of %q)", err, tc.wantErrorsContain)
			}
			if err != nil {
				t.Fatal(err)
			}
			if plan.skippedGeometry != 1 || plan.skippedTime != 0 {
				t.Fatalf("sparse summary: skipped geometry=%d time=%d", plan.skippedGeometry, plan.skippedTime)
			}
			out := filepath.Join(dir, "sparse-difference.sgy")
			if err := executeVolumeRangeExport(ctx, out, plan, nil, nil); err != nil {
				t.Fatal(err)
			}
			verifyVolumeAlignmentWire(t, readVolumeExportAlignmentWire(t, out), []volumeExportFixtureTrace{
				{1870, 184, 0}, {1870, 186, 0}, {1871, 184, 0}, {1871, 185, 0}, {1871, 186, 0},
			})
			t.Log("missing IL1870/XL185 is absent; real all-zero IL1871/XL186 is present")
			if err := executeVolumeRangeExport(ctx, out, plan, nil, nil); !errors.Is(err, os.ErrExist) {
				t.Fatalf("unconfirmed replacement: %v", err)
			}
			if err := executeVolumeRangeExport(ctx, bPath, plan, b.identity, nil); err == nil || errors.Is(err, os.ErrExist) {
				t.Fatalf("a source B that was explicitly approved must still not be accepted as destination: %v", err)
			}
			cancelled, cancel := context.WithCancel(ctx)
			defer cancel()
			cancelPath := filepath.Join(dir, "cancelled.sgy")
			if err := executeVolumeRangeExport(cancelled, cancelPath, plan, nil, func(done, total int) {
				if done == 1 {
					cancel()
				}
			}); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled execution: %v", err)
			}
			if _, err := os.Stat(cancelPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("cancelled export published a target: %v", err)
			}
			matches, err := filepath.Glob(filepath.Join(dir, ".cancelled.sgy.*"))
			if err != nil || len(matches) != 0 {
				t.Fatalf("cancelled export left a temporary file: %v (%v)", matches, err)
			}
		})
	}
}

func TestVolumeRangeExportUsesEveryTraceClock(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	pathA, pathB := filepath.Join(dir, "A.sgy"), filepath.Join(dir, "B.sgy")
	writeVolumeExportAlignmentFixtureClocks(t, pathA, 2000, volumeExportFixtureTraces, func(i int) (int, int) {
		return 800 + i%3*2, 32
	})
	writeVolumeExportAlignmentFixtureClocks(t, pathB, 2000, volumeAlignmentReorderedB(true), func(i int) (int, int) {
		if i == 0 { // IL1871/XL186 ends at 832 ms despite the longer physical trace record.
			return 806, 14
		}
		return 802 + i%3*2, 32
	})
	a, b := numericalExportFixtureSource(t, pathA), numericalExportFixtureSource(t, pathB)
	req := volumeAlignmentRequest(a, b, 2)
	req.t0, req.t1 = 807.1, 833.9 // absolute endpoints land between samples; select only contained centers
	plan, err := planVolumeRangeExport(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if plan.t0 != 808000 || plan.t1 != 832000 || plan.samples != 13 {
		t.Fatalf("actual sample centers: %d–%d μs, %d samples", plan.t0, plan.t1, plan.samples)
	}
	out := filepath.Join(dir, "difference.sgy")
	if err := executeVolumeRangeExport(ctx, out, plan, nil, nil); err != nil {
		t.Fatal(err)
	}
	verifyVolumeAlignmentWire(t, readVolumeExportAlignmentWire(t, out), []volumeExportFixtureTrace{
		{1870, 184, 0.25}, {1870, 185, 0}, {1870, 186, 0}, {1871, 184, 0}, {1871, 185, 0}, {1871, 186, 0},
	})
	req.t1 = 834 // all traces but one include this sample; never pad or silently drop it
	if _, err := planVolumeRangeExport(ctx, req); err == nil || !strings.Contains(err.Error(), "样点数不一致") {
		t.Fatalf("shorter real trace coverage accepted or diagnostic missing: %v", err)
	}
}
