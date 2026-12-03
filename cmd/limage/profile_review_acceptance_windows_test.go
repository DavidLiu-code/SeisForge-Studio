//go:build windows

package main

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"

	d "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
)

type profileWireTrace struct {
	il, xl    int32
	delay, dt int
	samples   []float64
}

// Decode the isolated synthetic files independently of the production Reader.
func readProfileWire(t *testing.T, path string) []profileWireTrace {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) < 3600 {
		t.Fatalf("read exported wire: %d bytes, %v", len(raw), err)
	}
	bo := binary.BigEndian
	width := 4
	switch code := bo.Uint16(raw[3224:]); code {
	case 5:
	case 6:
		width = 8
	default:
		t.Fatalf("unexpected IEEE sample code %d", code)
	}
	ns, dt := int(bo.Uint16(raw[3220:])), int(bo.Uint16(raw[3216:]))
	start, stride := 3600+int(bo.Uint16(raw[3504:]))*3200, 240+ns*width
	if ns < 1 || start > len(raw) || (len(raw)-start)%stride != 0 {
		t.Fatalf("invalid trace block: %d/%d/%d", ns, start, stride)
	}
	var out []profileWireTrace
	for off := start; off < len(raw); off += stride {
		h := raw[off : off+stride]
		if int(bo.Uint16(h[114:])) != ns || int(bo.Uint16(h[116:])) != dt {
			t.Fatalf("trace %d reel/trace grid mismatch", len(out)+1)
		}
		row := profileWireTrace{il: int32(bo.Uint32(h[188:])), xl: int32(bo.Uint32(h[192:])), delay: int(int16(bo.Uint16(h[108:]))), dt: dt, samples: make([]float64, ns)}
		for i := range row.samples {
			sample := h[240+i*width:]
			if width == 4 {
				row.samples[i] = float64(math.Float32frombits(bo.Uint32(sample)))
			} else {
				row.samples[i] = math.Float64frombits(bo.Uint64(sample))
			}
		}
		out = append(out, row)
	}
	return out
}

func writeProfileReviewFixtures(t *testing.T, dir string) (a, b, same string) {
	t.Helper()
	a, b, same = filepath.Join(dir, "ProfileQA_A.sgy"), filepath.Join(dir, "ProfileQA_B.sgy"), filepath.Join(dir, "ProfileQA_B_SameArrival.sgy")
	geometry := func(i int) (int, int) { return 184 + i, i + 1 }
	for _, f := range []struct {
		path        string
		delay, weak int
	}{{a, 900, 1212}, {b, 900, 1214}, {same, 904, 1212}} {
		writeNumericalRegressionFixture(t, f.path, 221, 252, f.delay, geometry, func(i, j int) float64 {
			ms := f.delay + 2*j
			if ms == 1200 {
				return 2000
			}
			if ms == f.weak {
				return 125 + float64(i%5)
			}
			return 0
		})
	}
	return
}

func TestProfileReviewAbsoluteExportAndMarker(t *testing.T) {
	dir := t.TempDir()
	a, b, same := writeProfileReviewFixtures(t, dir)
	if out := os.Getenv("SEISFORGE_PROFILE_FIXTURE_DIR"); out != "" {
		if _, err := os.Stat(out); err != nil {
			t.Fatal(err)
		} // caller creates the isolated directory
		for _, src := range []string{a, b, same} {
			raw, err := os.ReadFile(src)
			if err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(out, filepath.Base(src))
			h, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = h.Write(raw); err != nil {
				h.Close()
				t.Fatal(err)
			}
			if err = h.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	srcA := numericalExportFixtureSource(t, a)
	ref := d.RegularDistance(184, 404, 1, 20)
	x0, _ := ref.Native(2000)
	x1, _ := ref.Native(4000)
	f0, f1, ok := segy.ExportTimeIndices(1000000, 1400000, 900000, 2000, 252)
	if !ok || f0 != 50 || f1 != 250 || f1-f0+1 != 201 {
		t.Fatalf("absolute A sample indices: %d %d %t", f0, f1, ok)
	}
	f0, f1, ok = segy.ExportTimeIndices(1100000, 1300000, 900000, 2000, 252)
	if !ok || f0 != 100 || f1 != 200 || f1-f0+1 != 101 {
		t.Fatalf("vertical-only zoom: %d %d %t", f0, f1, ok)
	}
	ctx := context.Background()
	for _, f := range []struct {
		path, label string
		same        bool
	}{{b, "shifted", false}, {same, "equal-physical", true}} {
		t.Run(f.label, func(t *testing.T) {
			srcB := numericalExportFixtureSource(t, f.path)
			c := compareExportCapture{key: viewFilterKey{line: 1870}, actualLine: 1870, hasGeometry: true,
				axis: "Inline", axisUnits: "Crossline", sources: [2]compareExportSource{srcA, srcB}}
			for k, label := range []string{"A", "B", "Delta"} {
				p, err := planNumericalCompareExport(ctx, c, compareExportSelection{kind: k, scope: compareExportManual, manual: compareExportBounds{x0, x1, 1000000, 1400000}})
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(dir, f.label+"-"+label+".sgy")
				if err = executeNumericalCompareExport(ctx, path, p, nil); err != nil {
					t.Fatal(err)
				}
				wire := readProfileWire(t, path)
				if len(wire) != 101 {
					t.Fatalf("exported %d traces, want 101", len(wire))
				}
				for i, row := range wire {
					if row.xl != int32(284+i) || row.il != 1870 || row.delay != 1000 || row.dt != 2000 || len(row.samples) != 201 {
						t.Fatalf("trace %d: invalid physical coverage %d/%d/%d/%d/%d", i, row.il, row.xl, row.delay, row.dt, len(row.samples))
					}
					weak := 125 + float64(i%5)
					for sm, v := range row.samples {
						want := 0.0
						if k < 2 && sm == 100 {
							want = 2000
						}
						if k == 0 && sm == 106 || k == 1 && (f.same && sm == 106 || !f.same && sm == 107) {
							want = weak
						}
						if k == 2 && !f.same {
							if sm == 106 {
								want = weak
							}
							if sm == 107 {
								want = -weak
							}
						}
						if v != want {
							t.Fatalf("%s trace %d time %d: %g, want %g", label, row.xl, 1000+sm*2, v, want)
						}
					}
				}
				t.Logf("%s: %d × %d, IL 1870 / XL 284–384, Delay 1000 ms, exact every sample", label, len(wire), len(wire[0].samples))
			}
		})
	}
	// A clipped physical 2000 still reads through the trace clock; this
	// picker operates on true data and never the displayed RGB value.
	f, err := segy.Open(a)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	clock, err := profileTraceClock(f, 100)
	if err != nil {
		t.Fatal(err)
	}
	i, valid := profileMarkerSample(clock, 1200000)
	row, err := f.ReadTraceWindow(100, i, i)
	if !valid || err != nil || len(row) != 1 || math.Abs(row[0]-2000) > 0 {
		t.Fatalf("marker returned %v / %v", row, err)
	}
}

func TestProfileReviewPinnedReadoutsFollowPhysicalGrid(t *testing.T) {
	a, b, same := writeProfileReviewFixtures(t, t.TempDir())
	open := func(path string) compareExportSource { return numericalExportFixtureSource(t, path) }
	fa, err := segy.Open(a)
	if err != nil {
		t.Fatal(err)
	}
	defer fa.Close()
	ga := open(a).geometry
	oldHwnd, oldTD, oldActive, oldVisible, oldA, oldB, oldFilter := compareHwnd, compareTD, compareWorkspaceActive, compareBVisible, compareAPath, compareBPath, viewFilter
	t.Cleanup(func() {
		compareHwnd, compareTD, compareWorkspaceActive, compareBVisible, compareAPath, compareBPath, viewFilter = oldHwnd, oldTD, oldActive, oldVisible, oldA, oldB, oldFilter
	})
	compareHwnd, compareWorkspaceActive, compareBVisible, compareAPath = 1, true, true, a
	viewFilter.active = [2]SideFilterState{}
	for _, tc := range []struct {
		path string
		same bool
	}{{b, false}, {same, true}} {
		fb, err := segy.Open(tc.path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fb.Close() })
		compareBPath = tc.path
		compareTD = &compareTimeData{fa: fa, fb: fb, ga: ga, gb: open(tc.path).geometry}
		p := profileLocation{Geometry: true, IL: 1870, XL: 284, Trace: 100, TimeUS: 1200000}
		if got := profilePinnedValues(compareHwnd, p); got != [3]float64{2000, 2000, 0} {
			t.Fatalf("strong absolute arrival: %v", got)
		}
		p.TimeUS = 1212000
		want := [3]float64{125, 0, 125}
		if tc.same {
			want = [3]float64{125, 125, 0}
		}
		if got := profilePinnedValues(compareHwnd, p); got != want {
			t.Fatalf("weak absolute arrival: got %v want %v", got, want)
		}
		p.TimeUS = 1214000
		want = [3]float64{0, 125, -125}
		if tc.same {
			want = [3]float64{0, 0, 0}
		}
		if got := profilePinnedValues(compareHwnd, p); got != want {
			t.Fatalf("trailing weak arrival: got %v want %v", got, want)
		}
	}
}
