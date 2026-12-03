//go:build windows

package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	d "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
)

func TestSectionAnnotationDocumentScopeAndUndo(t *testing.T) {
	s := sectionAnnotationScope{Mode: 0, Line: 1870, Domain: "time", ILByte: 189, XLByte: 193}
	a := sectionAnnotation{Kind: sectionRect, Scope: s, Points: []sectionAnnotationPoint{{184, 800}, {200, 820}}, RGB: 0xaa6600, Width: 2}
	b := a
	b.Panel, b.Kind = "attribute-value", sectionEllipse
	c := a
	c.Scope.Line++
	h := &sectionAnnotationHistory{}
	for _, i := range []sectionAnnotation{a, c, b} {
		if !h.put(len(h.marks), i) {
			t.Fatalf("failed to accept valid markup %+v", i)
		}
	}
	if annotationValidScope(b, s, "attribute-fusion") || !annotationValidScope(a, s, "attribute-fusion") || annotationValidScope(c, s, "attribute-input") {
		t.Fatal("panel-local marks leaked between panels or sections")
	}
	if !h.remove([]int{0, 2}) || len(h.marks) != 1 || h.marks[0].Scope != c.Scope ||
		!h.step(false) || len(h.marks) != 3 || h.marks[2].Panel != b.Panel || !h.step(true) || len(h.marks) != 1 {
		t.Fatal("section clear did not form one reversible edit")
	}
	if !h.step(false) {
		t.Fatal("undo failed")
	}
	path := filepath.Join(t.TempDir(), "section_annotations.json")
	if err := setSectionAnnotationDocument(path, "deterministic-test-fingerprint", h.marks); err != nil {
		t.Fatal(err)
	}
	opened, err := readSectionAnnotationDocument(path, "deterministic-test-fingerprint")
	if err != nil || len(opened) != 3 || !slices.Equal(opened[0].Points, a.Points) || opened[2].Panel != b.Panel {
		t.Fatalf("annotation document mismatch: %+v / %v", opened, err)
	}
	if _, err = readSectionAnnotationDocument(path, "foreign"); err == nil {
		t.Fatal("foreign document was accepted")
	}
	bad := b
	bad.Kind, bad.Points = sectionPolygon, []sectionAnnotationPoint{{1, 2}, {3, 4}, {1, 2}}
	if err = checkSectionAnnotation(bad); err == nil {
		t.Fatal("two distinct vertices do not form a polygon")
	}
	bad.Points[2].Y = math.NaN()
	if err = checkSectionAnnotation(bad); err == nil {
		t.Fatal("non-finite point was accepted")
	}
}

func TestSectionAnnotationAttributeNativeGesturesAndBMP(t *testing.T) {
	w, _ := displayNativeEditorFixture(t, true)
	oldOwner, oldSource, oldLine, oldMode, oldTool, oldAttr, oldView, oldMarks := compareHwnd, compareAPath, compareLineCoord, compareMode, compareTool, attributeWorkspace, attributeView, sectionAnnotations
	compareHwnd, compareAPath, compareLineCoord, compareMode = w.owner, "synthetic", 1870, 0
	attributeWorkspace = attributeWorkspaceState{owner: w.owner, open: true, index: 0, items: []*attributeResult{{ID: "test", Line: 1870}}}
	sectionAnnotations.history = sectionAnnotationHistory{}
	sectionAnnotations.selected = -1
	t.Cleanup(func() {
		annotationCancel(true)
		compareHwnd, compareAPath, compareLineCoord, compareMode, compareTool, attributeWorkspace, attributeView, sectionAnnotations =
			oldOwner, oldSource, oldLine, oldMode, oldTool, oldAttr, oldView, oldMarks
	})
	store := func(i int, rect RECT) {
		attributeView.plots[i] = attributeViewPlot{component: i, box: rect,
			x: d.Axis{View: d.Range{Min: 200, Max: 300}, Reverse: i == 1}, y: d.Axis{View: d.Range{Min: 800, Max: 900}, Down: true},
			coords: []int32{200, 205, 250, 300}, native0: 200, end: 300, grid: 1}
	}
	store(0, RECT{Left: 10, Top: 10, Right: 111, Bottom: 111})
	store(1, RECT{Left: 125, Top: 10, Right: 226, Bottom: 111})
	store(2, RECT{Left: 240, Top: 10, Right: 341, Bottom: 111})
	for i, shape := range []poststackCanvasTool{poststackToolRect, poststackToolEllipse, poststackToolRect, poststackToolEllipse} {
		compareTool = shape
		panel := i % 3
		r := attributeView.plots[panel].box
		x0, x1, y0, y1 := 20, 60, 20, 60
		if i&1 != 0 {
			x0, x1 = x1, x0
		}
		if i&2 != 0 {
			y0, y1 = y1, y0
		}
		x, y, xx, yy := int(r.Left)+x0, int(r.Top)+y0, int(r.Left)+x1, int(r.Top)+y1
		if !annotationBegin(x, y) || !annotationMove(xx, yy) || !annotationEnd(xx, yy) || len(sectionAnnotations.history.marks) != i+1 {
			t.Fatalf("drag direction %d (panel %d) was not committed", i, panel)
		}
		a := sectionAnnotations.history.marks[i]
		if min(a.Points[0].Y, a.Points[1].Y) != 820 || max(a.Points[0].Y, a.Points[1].Y) != 860 || a.Scope.Line != 1870 {
			t.Fatalf("drag direction %d did not preserve physical Y: %+v", i, a)
		}
	}

	// Capture the actual native overlay in a BMP and compare the same pixels
	// in A/B/C. B reverses X, so the same physical anchor appears mirrored.
	a := sectionAnnotations.history.marks[0]
	sectionAnnotations.history = sectionAnnotationHistory{marks: []sectionAnnotation{a}}
	draw := func(name string) []byte {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		if err := saveSeismicDisplayBMP(path, 350, 120, func(dc uintptr) { annotationPaintCommitted(dc, 0, true) }); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	with := draw("overlay.bmp")
	sectionAnnotations.hideExport = true
	without := draw("clean.bmp")
	pixel := func(buf []byte, x, y int) []byte {
		w, h := int(binary.LittleEndian.Uint32(buf[18:])), int(binary.LittleEndian.Uint32(buf[22:]))
		n := 54 + (h-1-y)*((w*3+3)&^3) + 3*x
		return buf[n : n+3]
	}
	for _, xy := range [][2]int{{50, 30}, {185, 30}, {280, 30}} {
		if !bytes.Equal(pixel(with, xy[0], xy[1]), []byte{0x40, 0x4b, 0xe8}) || !bytes.Equal(pixel(without, xy[0], xy[1]), []byte{255, 255, 255}) {
			t.Fatalf("export toggled wrong pixel at %v: with=%v without=%v", xy, pixel(with, xy[0], xy[1]), pixel(without, xy[0], xy[1]))
		}
	}
	compareLineCoord = 1871
	sectionAnnotations.hideExport = false
	other := draw("other_line.bmp")
	if !bytes.Equal(pixel(other, 50, 30), []byte{255, 255, 255}) {
		t.Fatal("mark from IL1870 incorrectly carried onto IL1871")
	}
	compareLineCoord, compareTool = 1870, poststackToolAnnotationEdit
	if !annotationBegin(50, 30) || !annotationEnd(55, 40) || len(sectionAnnotations.history.undo) != 1 {
		t.Fatal("move did not commit exactly once")
	}
	moved := sectionAnnotations.history.marks[0]
	for i, p := range a.Points {
		if q := moved.Points[i]; math.Abs(q.X-(p.X+5)) > 1e-9 || math.Abs(q.Y-(p.Y+10)) > 1e-9 {
			t.Fatalf("move lost the original geometry: from %+v to %+v", p, q)
		}
	}
	if !annotationBegin(35, 40) || !annotationEnd(40, 45) || !annotationUndo(false) ||
		!slices.Equal(sectionAnnotations.history.marks[0].Points, moved.Points) {
		t.Fatal("resize was not independently undoable")
	}
	if !annotationUndo(true) {
		t.Fatal("redo resize failed")
	}
	if p := sectionAnnotations.history.marks[0].Points[0]; math.Abs(p.X-230) > 1e-9 || math.Abs(p.Y-835) > 1e-9 {
		t.Fatalf("wrong physical resize anchor: %+v", p)
	}
	compareTool = poststackToolPolygon
	for _, point := range [][2]int{{20, 20}, {40, 20}, {40, 50}} {
		if !annotationBegin(point[0], point[1]) {
			t.Fatal("polygon vertex escaped its tool")
		}
	}
	if !annotationKeyboard(VK_ESCAPE) || len(sectionAnnotations.history.marks) != 1 {
		t.Fatal("polygon draft escaped Esc cancellation")
	}
	for _, point := range [][2]int{{20, 20}, {40, 20}, {40, 50}} {
		annotationBegin(point[0], point[1])
	}
	if !annotationDoubleClick(40, 50) || len(sectionAnnotations.history.marks) != 2 ||
		len(sectionAnnotations.history.marks[1].Points) != 3 || !annotationUndo(false) || len(sectionAnnotations.history.marks) != 1 {
		t.Fatal("double-click polygon was not one undoable nonduplicated shape")
	}
}
