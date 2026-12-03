package testsegy_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"

	d "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/testsegy"
)

// TestDisplaySizePortableFixture creates public synthetic test data, not a
// copy of the customer's file. Set SEISFORGE_DISPLAY_SIZE_FIXTURE_DIR to an
// existing QA directory to keep a desktop copy without editing the worktree.
func TestDisplaySizePortableFixture(t *testing.T) {
	const (
		traces  = 101
		samples = 2001
		name    = "Synthetic_DisplaySize_101tr_2ms.sgy"
	)
	path := filepath.Join(t.TempDir(), name)
	headers := make([]testsegy.TraceHeader, traces)
	for i := range headers {
		headers[i] = testsegy.TraceHeader{Inline: 1870, Crossline: int32(400 + i), CDP: int32(1 + i), SampleCount: samples, SampleIntervalUS: 2000}
	}
	err := testsegy.Write(path, testsegy.Options{Rows: 1, Cols: traces, Samples: samples, SampleIntervalUS: 2000, TraceHeaders: headers, SampleValue: func(trace, sample int) float32 {
		ms := 2 * sample
		if ms == 1200 {
			return float32(1500 + trace) // exact known marker on every trace
		}
		ricker := func(t, period float64) float64 {
			u := t / period
			return (1 - 2*u*u) * math.Exp(-u*u)
		}
		return float32(850*ricker(float64(ms-700-trace*2), 18) +
			1300*ricker(float64(ms-1200), 22) +
			(550-4*float64(trace))*ricker(float64(ms-1230-trace), 16) -
			930*ricker(float64(ms-1800+2*trace), 32) +
			1100*ricker(float64(ms-2800-trace*3), 38))
	}})
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	card := bytes.Repeat([]byte{' '}, 3200)
	copy(card[0:], "C01 SYNTHETIC SEISFORGE DISPLAY-SIZE ACCEPTANCE; NOT SURVEY DATA")
	copy(card[80:], "C02 INLINE SPACING: 20 M")
	copy(card[160:], "C03 CROSSLINE SPACING: 20 M")
	_, err = file.WriteAt(card, 0)
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("write synthetic text header: %v, close: %v", err, closeErr)
	}

	// Independent wire decoder verifies the generated fixture, not only the
	// inputs passed to its writer. Detect trace identity even for a 1×1 slice.
	wire, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const stride = 240 + samples*4
	bo := binary.BigEndian
	if len(wire) != 3600+traces*stride || bo.Uint16(wire[3216:]) != 2000 || bo.Uint16(wire[3220:]) != samples || bo.Uint16(wire[3224:]) != 5 || bo.Uint16(wire[3504:]) != 0 {
		t.Fatalf("fixture reel header or length invalid (%d bytes)", len(wire))
	}
	for i := range traces {
		row := wire[3600+i*stride:][:stride]
		il, xl := bo.Uint32(row[188:]), bo.Uint32(row[192:])
		delay, dt, n := bo.Uint16(row[108:]), bo.Uint16(row[116:]), bo.Uint16(row[114:])
		marker := math.Float32frombits(bo.Uint32(row[240+600*4:]))
		if il != 1870 || xl != uint32(400+i) || delay != 0 || dt != 2000 || n != samples || marker != float32(1500+i) {
			t.Fatalf("physical trace %d: IL=%d XL=%d t0=%d dt=%d n=%d 1200ms=%g", i+1, il, xl, delay, dt, n, marker)
		}
	}

	src, err := segy.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	geo, _, err := src.BuildPoststackSectionGeometryIndexContextProgress(context.Background(), 189, 193, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	tA, cA, actualA, err := geo.LineTraceNumbers(0, 1870)
	if err != nil || actualA != 1870 || len(tA) != traces || len(cA) != traces || cA[0] != 400 || cA[100] != 500 {
		t.Fatalf("inline mapping: %d / %d, line=%d, %v", len(tA), len(cA), actualA, err)
	}
	tX, cX, actualX, err := geo.LineTraceNumbers(1, 446)
	if err != nil || actualX != 446 || len(tX) != 1 || len(cX) != 1 || tX[0] != 46 || cX[0] != 1870 {
		t.Fatalf("single-trace Crossline mapping: traces=%v coords=%v line=%d, %v", tX, cX, actualX, err)
	}
	m, err := src.ReadTraceWindow(tX[0], 600, 600)
	if err != nil || len(m) != 1 || m[0] != 1546 {
		t.Fatalf("single trace expected amplitude 1546 at 1200 ms: %v, %v", m, err)
	}
	// The legacy fit renderer repeats a one-trace column to the available
	// width. This distinguishes a viewport presentation problem from a
	// missing trace in the file/geometry layer.
	legacy, stats, err := src.RenderTraceIndicesValues(tX, segy.RenderOptions{Width: 4, Height: 3, SampleStart: 599, SampleEnd: 601})
	if err != nil || len(legacy) != 12 || stats.TraceStart != 46 || stats.TraceEnd != 46 {
		t.Fatalf("fit-render legacy trace: %v %+v %v", legacy, stats, err)
	}
	for x := 4; x < 8; x++ {
		if legacy[x] != 1546 {
			t.Fatalf("legacy fit column %d lost marker 1546: %g", x-4, legacy[x])
		}
	}
	xFirst, xLast, ok := d.SectionCentreIndices(cA, d.Range{Min: 400, Max: 500})
	if !ok || xFirst != 0 || xLast != 100 {
		t.Fatalf("inclusive trace centres: %d..%d, %v", xFirst, xLast, ok)
	}
	yFirst, yLast, ok := segy.ExportTimeIndices(1_000_000, 1_400_000, 0, 2000, samples)
	if !ok || yFirst != 500 || yLast != 700 {
		t.Fatalf("inclusive sample centres: %d..%d, %v", yFirst, yLast, ok)
	}

	if dir := os.Getenv("SEISFORGE_DISPLAY_SIZE_FIXTURE_DIR"); dir != "" {
		target := filepath.Join(dir, name)
		source, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer source.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		h := sha256.New()
		n, writeErr := io.Copy(io.MultiWriter(out, h), source)
		closeErr := out.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("write desktop fixture: %v, close: %v", writeErr, closeErr)
		}
		t.Logf("desktop fixture %s: %d bytes, SHA-256 %x", target, n, h.Sum(nil))
	}
	t.Logf("1870 / XL 400–500, %d traces × %d samples, 0–4000 ms at 2 ms; XL446 contains only IL1870, value 1546 at 1200 ms", traces, samples)
}
