//go:build windows

package main

import (
	"fmt"
	"runtime"
	"testing"
	"unsafe"

	displaycore "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
)

func TestProfileNavigationVerticalZoomAndDiagonalPan(t *testing.T) {
	coords := make([]int32, 401)
	for i := range coords {
		coords[i] = int32(1000 + i)
	}
	p := profileProjection{
		view:     profileViewRecord{path: "synthetic", line: 1870, window: compareViewSnapshot{mode: 0, lineXMin: 1100, lineXMax: 1200, sampleStart: 100, sampleEnd: 300}},
		x:        displaycore.Range{Min: 2000, Max: 4000},
		y:        displaycore.Range{Min: 100, Max: 300},
		dataX:    displaycore.Range{Min: 0, Max: 8000},
		dataY:    displaycore.Range{Min: 0, Max: 500},
		distance: displaycore.RegularDistance(1000, 1400, 1, 20), coords: coords, minSpanX: 20,
	}
	// Sample zero is 800 ms, dt=2 ms. Geometry centres (2 km through
	// 4 km inclusive, separated by 20 m) are XL1100 through XL1200.
	if total := int(p.view.window.lineXMax-p.view.window.lineXMin) + 1; total != 101 {
		t.Fatalf("wanted 101 trace centres, got %d", total)
	}
	if actual := p.view.window.sampleEnd - p.view.window.sampleStart + 1; actual != 201 ||
		800+2*p.view.window.sampleStart != 1000 || 800+2*p.view.window.sampleEnd != 1400 {
		t.Fatalf("unzoomed time window: %+v", p.view.window)
	}
	next := profileSnapshotZoom(p, profileZoomVertical, 3000, 200, .5)
	if next.lineXMin != 1100 || next.lineXMax != 1200 ||
		800+2*next.sampleStart != 1100 || 800+2*next.sampleEnd != 1300 {
		t.Fatalf("Y-only zoom changed X or the absolute time window: %+v", next)
	}
	next = profileSnapshotZoom(p, profileZoomHorizontal, 3500, 200, .5)
	if next.lineXMin != 1137.5 || next.lineXMax != 1187.5 || next.sampleStart != 100 || next.sampleEnd != 300 {
		t.Fatalf("X-only zoom changed Y or moved the cursor anchor: %+v", next)
	}
	next = profileSnapshotZoom(p, profileZoomBoth, 3500, 200, .5)
	if next.lineXMin != 1137.5 || next.lineXMax != 1187.5 || next.sampleStart != 150 || next.sampleEnd != 250 {
		t.Fatalf("two-axis zoom did not combine the independent transformations: %+v", next)
	}
	// An off-centre anchor remains at 25% of the zoomed window.
	anchor := profileSnapshotZoom(p, profileZoomVertical, 3000, 150, .5)
	if anchor.sampleStart != 125 || anchor.sampleEnd != 225 {
		t.Fatalf("off-centre anchor shifted physical time: %+v", anchor)
	}
	next = profileBoxSnapshot(p, profileZoomVertical, .1, .4, .25, .75)
	if next.lineXMin != 1100 || next.lineXMax != 1200 || next.sampleStart != 150 || next.sampleEnd != 250 {
		t.Fatalf("vertical box zoom modified X or the requested times: %+v", next)
	}
	x, y := profilePanRanges(p, -.25, -.25)
	next = p.changed(x, y)
	if next.lineXMin != 1125 || next.lineXMax != 1225 || next.sampleStart != 150 || next.sampleEnd != 350 {
		t.Fatalf("diagonal pan must preserve both physical spans: %+v", next)
	}
	x, y = profilePanRanges(p, -4, 4)
	next = p.changed(x, y)
	if next.lineXMin != 1300 || next.lineXMax != 1400 || next.sampleStart != 0 || next.sampleEnd != 200 {
		t.Fatalf("boundary pan changed the view span: %+v", next)
	}
}

func TestProfileNavigationKeepsGapAndHistorySeparate(t *testing.T) {
	p := profileProjection{
		view:     profileViewRecord{path: "synthetic", line: 1870, window: compareViewSnapshot{mode: 0, lineXMin: 10, lineXMax: 17, sampleStart: 1, sampleEnd: 20}},
		x:        displaycore.Range{Min: 0, Max: 140},
		dataX:    displaycore.Range{Min: 0, Max: 140},
		distance: displaycore.RegularDistance(10, 17, 1, 20), coords: []int32{10, 11, 16, 17}, minSpanX: 20,
	}
	if x, ok := p.nativeX(40); !ok || x != 12 {
		t.Fatalf("physical layout compressed the known missing centres: %v", x)
	}
	if next := p.changed(displaycore.Range{Min: 40, Max: 80}, p.y); next != p.view.window {
		t.Fatalf("wholly missing viewport would leave the preceding seismic raster: %+v", next)
	}
	var history profileViewHistory
	history.push(p.view)
	history.push(p.view)
	if len(history.records) != 1 {
		t.Fatalf("one drag should retain only one pre-gesture view")
	}
	next := p.view
	next.line, next.window.sampleStart = 1871, 7
	r, ok := history.previous(next)
	if !ok || r != p.view || len(history.records) != 0 {
		t.Fatalf("previous did not recover line and range together: %+v", r)
	}
}

// This off-screen Windows benchmark isolates the production cached BitBlt
// path. It measures no WM dispatch, monitor/compositor presentation, SEG-Y
// reread, filtering or post-release rerender. A single large scene is split
// into one, two or three linked rectangles of the same total area.
func BenchmarkProfileCachedPanWindows(b *testing.B) {
	const width, height = 1920, 900
	for _, panels := range []int{1, 2, 3} {
		b.Run(fmt.Sprintf("%dpanel", panels), func(b *testing.B) {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			newSurface := func() (dc, bmp, previous uintptr, pixels []uint32) {
				dc, _, _ = pCreateCompatibleDC.Call(0)
				info := BITMAPINFO{Header: BITMAPINFOHEADER{
					Size: uint32(unsafe.Sizeof(BITMAPINFOHEADER{})), Width: width, Height: -height,
					Planes: 1, BitCount: 32, Compression: BI_RGB,
				}}
				var bits uintptr
				bmp, _, _ = pCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&info)), DIB_RGB_COLORS, uintptr(unsafe.Pointer(&bits)), 0, 0)
				if dc == 0 || bmp == 0 || bits == 0 {
					b.Fatal("failed to allocate synthetic Win32 pan surface")
				}
				previous, _, _ = pSelectObject.Call(dc, bmp)
				return dc, bmp, previous, unsafe.Slice((*uint32)(unsafe.Pointer(bits)), width*height)
			}
			source, srcBmp, srcPrev, pixels := newSurface()
			dst, dstBmp, dstPrev, _ := newSurface()
			defer func() {
				pSelectObject.Call(source, srcPrev)
				pDeleteObject.Call(srcBmp)
				pDeleteDC.Call(source)
				pSelectObject.Call(dst, dstPrev)
				pDeleteObject.Call(dstBmp)
				pDeleteDC.Call(dst)
			}()
			for i := range pixels {
				v := uint32((i/width*73 + i%width) & 0xff)
				pixels[i] = v * 0x010101 // nonconstant deterministic synthetic raster
			}
			white, _, _ := pGetStockObject.Call(WHITE_BRUSH)
			flush := gdi32.NewProc("GdiFlush")
			var plots [3]RECT
			for i := 0; i < panels; i++ {
				plots[i] = RECT{Left: int32(i*width/panels + 8), Top: 8, Right: int32((i+1)*width/panels - 8), Bottom: height - 8}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				dx, dy := int32(16+i%19), int32(6+i%13)
				for _, r := range plots[:panels] {
					profileBlitPanLayer(dst, source, white, r, dx, dy)
				}
				flush.Call()
			}
		})
	}
}
