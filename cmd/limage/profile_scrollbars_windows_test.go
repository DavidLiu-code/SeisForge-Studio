//go:build windows

package main

import (
	"math"
	"testing"
)

func TestProfileFixedNativeScrollRangeIncludesPage(t *testing.T) {
	const position, page, offsetMax = 98765, 733, 135000
	s := profileNativeScroll(position, page, offsetMax)
	// SCROLLINFO.nMax is inclusive and the thumb stops nPage−1
	// positions before nMax. It must still reach the exact far edge.
	if s.position != position || s.page != page || s.last-s.page+1 != offsetMax {
		t.Fatalf("unexpected native range: %+v", s)
	}
	if actual := s.toPixels(s.position, offsetMax); actual != position {
		t.Fatalf("track position above 65535 was truncated: %d", actual)
	}
	if actual := s.toPixels(s.last-s.page+1, offsetMax); actual != offsetMax {
		t.Fatalf("far edge = %d, want %d", actual, offsetMax)
	}
}

func TestProfileFixedNativeScrollHugeViewportPreservesBothEdges(t *testing.T) {
	request := int64(math.MaxInt32) * 16
	if int64(int(request)) != request {
		t.Skip("large logical offset requires a 64-bit host")
	}
	lenMax, rawPage := int(request), 2200
	s := profileNativeScroll(lenMax/2, rawPage, lenMax)
	if s.last >= math.MaxInt32 || s.page < 1 || s.position <= 0 || s.position >= s.last {
		t.Fatalf("range exceeds native limits: %+v", s)
	}
	if got := s.toPixels(0, lenMax); got != 0 {
		t.Errorf("scroll start = %d", got)
	}
	if got := s.toPixels(s.last-s.page+1, lenMax); got != lenMax {
		t.Errorf("scroll end = %d, want %d", got, lenMax)
	}
	if got := s.toPixels(s.position, lenMax); got < lenMax/2-16 || got > lenMax/2+16 {
		t.Errorf("quantized midpoint = %d, want %d ±16 physical pixels", got, lenMax/2)
	}
}

func TestProfileFixedScrollCommandClampsAndKeepsPageContext(t *testing.T) {
	for _, tc := range []struct{ action, pos, track, want int }{
		{profileScrollLineBack, 3, 0, 0},
		{profileScrollLineNext, 72, 0, 88},
		{profileScrollPageBack, 600, 0, 216},
		{profileScrollPageNext, 732, 0, 1000},
		{profileScrollTrack, 100, 620, 620},
		{profileScrollThumb, 100, 503, 503},
		{profileScrollStart, 100, 0, 0},
		{profileScrollEnd, 100, 0, 1000},
		{profileScrollDone, 100, 0, 100},
	} {
		if actual := profileFixedRequestedOffset(tc.action, tc.pos, 400, 1000, 16, tc.track); actual != tc.want {
			t.Errorf("action %d with pos %d = %d, want %d", tc.action, tc.pos, actual, tc.want)
		}
	}
}
