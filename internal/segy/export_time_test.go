package segy

import (
	"math"
	"strings"
	"testing"
)

func TestAlignExportTimeWindow(t *testing.T) {
	a := TraceSampleClock{800000, 2000, 32}
	b := TraceSampleClock{804000, 2000, 32}
	for _, tt := range []struct {
		name        string
		first, last float64
		other       *TraceSampleClock
		want        ExportAlignedTimeWindow
		ok          bool
	}{
		{"inclusive", 808000, 832000, &b, ExportAlignedTimeWindow{4, 2, 13, 808000, 832000}, true},
		{"clip to B coverage", 800000, 805900, &b, ExportAlignedTimeWindow{2, 0, 1, 804000, 804000}, true},
		{"clip one trace", 860001, 900000, nil, ExportAlignedTimeWindow{31, 0, 1, 862000, 862000}, true},
		{"float endpoint", math.Nextafter(808000, math.Inf(1)), 808000.1, &b, ExportAlignedTimeWindow{4, 2, 1, 808000, 808000}, true},
		{"no shared window", 800000, 802000, &b, ExportAlignedTimeWindow{}, false},
		{"request between samples", 809000, 809100, &b, ExportAlignedTimeWindow{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok, err := AlignExportTimeWindow(tt.first, tt.last, a, tt.other)
			if got != tt.want || ok != tt.ok || err != nil {
				t.Fatalf("got %+v, %v, %v; want %+v, %v", got, ok, err, tt.want, tt.ok)
			}
		})
	}
	for _, tt := range []struct {
		clock TraceSampleClock
		want  string
	}{
		{TraceSampleClock{804000, 1000, 32}, "intervals differ"},
		{TraceSampleClock{805000, 2000, 32}, "common sample grid"},
	} {
		if _, ok, err := AlignExportTimeWindow(808000, 832000, a, &tt.clock); ok || err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Fatalf("clock %+v: expected %q, got ok=%v err=%v", tt.clock, tt.want, ok, err)
		}
	}
}

func TestExportTraceSampleClockRejectsDeclaredNonUnityTimeScalar(t *testing.T) {
	for _, tt := range []struct {
		name     string
		revision uint16
		scalar   int16
		reject   bool
	}{
		{"standard", 0x0100, -1, false},
		{"legacy unused word", 0, -10, false},
		{"declared fractional time", 0x0100, -10, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			trace := make([]byte, 240)
			putHeaderI16(trace, 109, 1, 804, Big)
			putHeaderU16(trace, 115, 1, 6, Big)
			putHeaderI16(trace, 215, 1, tt.scalar, Big)
			path := writeHeaderFixture(t, Big, makeASCIITextHeader("C 1 TEST CLOCK"), nil, func(h []byte) {
				putHeaderU16(h, 3501, 3201, tt.revision, Big)
			}, [][]byte{trace}, 8)
			f, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			clock, err := f.ExportTraceSampleClock(0)
			if tt.reject {
				if err == nil || !strings.Contains(err.Error(), "时间比例因子") {
					t.Fatalf("declared scalar was not explicitly rejected: %+v, %v", clock, err)
				}
				return
			}
			if want := (TraceSampleClock{804000, 2000, 6}); err != nil || clock != want {
				t.Fatalf("got %+v, %v; want %+v", clock, err, want)
			}
		})
	}
}
