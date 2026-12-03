//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

var annotationRectangleGDI = gdi32.NewProc("Rectangle")

type sectionAnnotationDraft struct {
	kind, panel int
	scope       sectionAnnotationScope
	role        string
	points      []sectionAnnotationPoint
	hover       sectionAnnotationPoint
	showHover   bool
}

type sectionAnnotationDrag struct {
	panel, index, handle int
	a                    sectionAnnotation
	origin               sectionScreenPoint
	x, y                 int
	primed               bool
}

var sectionAnnotations = struct {
	history    sectionAnnotationHistory
	dataset    string
	revision   uint64
	selected   int
	local      bool
	hideExport bool
	drag       *sectionAnnotationDrag
	draft      *sectionAnnotationDraft
}{selected: -1}

func annotationReset() {
	annotationCancel(true)
	if annotationPropertiesWindow != nil {
		pDestroyWindow.Call(annotationPropertiesWindow.h)
	}
	sectionAnnotations.history = sectionAnnotationHistory{}
	sectionAnnotations.revision++
	sectionAnnotations.dataset = ""
	sectionAnnotations.selected = -1
	sectionAnnotations.local, sectionAnnotations.hideExport = false, false
}

func annotationDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 {
		return "", errors.New("未取得有效资料身份")
	}
	h := sha256.New()
	var size [8]byte
	binary.LittleEndian.PutUint64(size[:], uint64(info.Size()))
	_, _ = h.Write(size[:])
	// File size and distributed small probes, not full-volume reads. No
	// path, confidential trace amplitudes or filenames enter the sidecar.
	const probe = int64(48 << 10)
	for _, off := range []int64{0, max(0, (info.Size()-probe)/2), max(0, info.Size()-probe)} {
		if _, err := io.Copy(h, io.NewSectionReader(f, off, min(probe, info.Size()-off))); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func annotationDataset() (string, error) {
	if compareAPath == "" {
		return "", errors.New("请先打开资料 A")
	}
	if sectionAnnotations.dataset == "" {
		v, err := annotationDigest(compareAPath)
		if err != nil {
			return "", err
		}
		sectionAnnotations.dataset = v
	}
	return sectionAnnotations.dataset, nil
}

func annotationValidScope(a sectionAnnotation, s sectionAnnotationScope, role string) bool {
	return a.Scope == s && (a.Panel == "" || a.Panel == role)
}

func annotationDefault(kind int, s sectionAnnotationScope, role string) sectionAnnotation {
	rgb := [...]uint32{0xe84b40, 0x13a551, 0x10a2df, 0xef952a, 0xfee55d, 0x20b7ee, 0xdb70e4}
	a := sectionAnnotation{Kind: kind, Scope: s, RGB: rgb[kind], Width: 2}
	if sectionAnnotations.local {
		a.Panel = role
	}
	return a
}

func annotationNotice(msg string) {
	if cc.status != 0 {
		setText(cc.status, msg)
	}
}

func annotationGestureActive() bool {
	return sectionAnnotations.drag != nil || sectionAnnotations.draft != nil
}

func annotationCancel(release bool) bool {
	active := annotationGestureActive()
	sectionAnnotations.drag, sectionAnnotations.draft = nil, nil
	if active && compareHwnd != 0 {
		if release {
			if capture, _, _ := displayGetCapture.Call(); capture == compareHwnd {
				pReleaseCapture.Call()
			}
		}
		invalidateCompareOverlayAll()
	}
	return active
}

func annotationCommit(index int, a sectionAnnotation) bool {
	if err := checkSectionAnnotation(a); err != nil {
		annotationNotice("标注：" + err.Error())
		return false
	}
	if !sectionAnnotations.history.put(index, a) {
		annotationNotice("标注数量已达上限，或标注已失效。")
		return false
	}
	sectionAnnotations.selected = index
	sectionAnnotations.revision++
	invalidateCompareBase()
	if a.Panel == "" {
		annotationNotice("已保存标注 · 同剖面同步；Ctrl+Z 撤销")
	} else {
		annotationNotice("已保存标注 · 仅当前面板；Ctrl+Z 撤销")
	}
	return true
}

func annotationClearSection() {
	s := annotationScopeNow()
	var indices []int
	for i, a := range sectionAnnotations.history.marks {
		if a.Scope == s {
			indices = append(indices, i)
		}
	}
	if sectionAnnotations.history.remove(indices) {
		sectionAnnotations.selected = -1
		sectionAnnotations.revision++
		invalidateCompareBase()
		annotationNotice("已清除当前剖面的标注；其他测线不变，可撤销。")
	}
}

func annotationUndo(redo bool) bool {
	annotationCancel(true)
	if !sectionAnnotations.history.step(redo) {
		return false
	}
	sectionAnnotations.selected = -1
	sectionAnnotations.revision++
	invalidateCompareBase()
	if redo {
		annotationNotice("已重做标注编辑")
	} else {
		annotationNotice("已撤销标注编辑")
	}
	return true
}

func annotationDelete() bool {
	i := sectionAnnotations.selected
	if i < 0 || i >= len(sectionAnnotations.history.marks) || sectionAnnotations.history.marks[i].Scope != annotationScopeNow() {
		return false
	}
	sectionAnnotations.history.remove([]int{i})
	sectionAnnotations.selected = -1
	sectionAnnotations.revision++
	invalidateCompareBase()
	annotationNotice("已删除所选标注，可撤销。")
	return true
}

func annotationKeyboard(key uintptr) bool {
	if compareAPath == "" {
		return false
	}
	switch key {
	case VK_ESCAPE:
		return annotationCancel(true)
	case VK_RETURN:
		if sectionAnnotations.draft != nil {
			annotationFinishPath()
			return true
		}
	case 0x2e: // Delete — dispatched by the canvas only, never by EDIT.
		return annotationDelete()
	case 'Z', 'Y':
		ctrl, _, _ := poststackGetKeyState.Call(0x11)
		if ctrl&0x8000 != 0 {
			return annotationUndo(key == 'Y')
		}
	}
	return false
}

func annotationBegin(x, y int) bool {
	kind := poststackAnnotationKind(compareTool)
	editing := compareTool == poststackToolAnnotationEdit
	if !editing && kind < 0 {
		return false
	}
	panel, p, ok := annotationProjectionAt(x, y)
	if !ok {
		if profileComparePanelAtPixel(x, y) >= 0 {
			annotationNotice("此图没有可编辑的剖面坐标；请选择时间／深度剖面。")
			return true
		}
		return false
	}
	pSetFocus.Call(compareHwnd)
	if !attributeViewIsOpen() {
		numericalExportActivePanel = panel
	}
	q, ok := p.toData(float64(x), float64(y))
	if !ok {
		return true
	}
	s := annotationScopeNow()
	if editing {
		i, handle := annotationHit(p, s, float64(x), float64(y))
		sectionAnnotations.selected = i
		if i != -1 {
			a := sectionAnnotations.history.marks[i]
			sectionAnnotations.drag = &sectionAnnotationDrag{panel: panel, index: i, handle: handle, a: a, origin: sectionScreenPoint{float64(x), float64(y)}, x: x, y: y}
			pSetCapture.Call(compareHwnd)
			annotationNotice("拖动移动标注；拖方形控制点改变大小；双击编辑样式，Delete 删除。")
		}
		invalidateCompareOverlayAll()
		return true
	}
	if kind == sectionText {
		a := annotationDefault(kind, s, p.role)
		a.Points = []sectionAnnotationPoint{q}
		showAnnotationProperties(len(sectionAnnotations.history.marks), a, p.role)
		return true
	}
	if kind == sectionPolyline || kind == sectionPolygon {
		d := sectionAnnotations.draft
		if d == nil || d.scope != s || d.panel != panel || d.role != p.role {
			d = &sectionAnnotationDraft{kind: kind, panel: panel, scope: s, role: p.role}
			sectionAnnotations.draft = d
		}
		if n := len(d.points); n < annotationMaxVertices && (n == 0 || d.points[n-1] != q) {
			d.points = append(d.points, q)
		}
		d.hover, d.showHover = q, true
		invalidateCompareOverlayAll()
		annotationNotice("单击增加顶点，Enter／双击完成，Esc 取消。")
		return true
	}
	a := annotationDefault(kind, s, p.role)
	a.Points = []sectionAnnotationPoint{q, q}
	sectionAnnotations.drag = &sectionAnnotationDrag{panel: panel, index: -1, handle: -1, a: a, origin: sectionScreenPoint{float64(x), float64(y)}, x: x, y: y}
	pSetCapture.Call(compareHwnd)
	return true
}

func annotationFinishPath() {
	d := sectionAnnotations.draft
	if d == nil {
		return
	}
	if p, ok := annotationCurrentProjection(d.panel); ok && d.scope == annotationScopeNow() && p.role == d.role {
		a := annotationDefault(d.kind, d.scope, d.role)
		a.Points = d.points
		if !annotationCommit(len(sectionAnnotations.history.marks), a) {
			return
		}
	}
	sectionAnnotations.draft = nil
	invalidateCompareOverlayAll()
}

func annotationDoubleClick(x, y int) bool {
	_, p, ok := annotationProjectionAt(x, y)
	if !ok {
		return poststackAnnotationKind(compareTool) >= 0 || compareTool == poststackToolAnnotationEdit
	}
	if sectionAnnotations.draft != nil {
		annotationFinishPath()
		return true
	}
	if poststackAnnotationKind(compareTool) >= 0 {
		return true
	}
	if compareTool != poststackToolIdle && compareTool != poststackToolAnnotationEdit {
		return false
	}
	i, _ := annotationHit(p, annotationScopeNow(), float64(x), float64(y))
	if i < 0 {
		return compareTool == poststackToolAnnotationEdit
	}
	annotationCancel(true)
	sectionAnnotations.selected = i
	showAnnotationProperties(i, sectionAnnotations.history.marks[i], p.role)
	invalidateCompareOverlayAll()
	return true
}

func annotationMove(x, y int) bool {
	if g := sectionAnnotations.drag; g != nil {
		if !g.primed {
			limit := max(2, displayPixelDIP(3, displayDPI(compareHwnd)))
			g.primed = absInt(x-int(math.Round(g.origin.x))) >= limit || absInt(y-int(math.Round(g.origin.y))) >= limit
		}
		g.x, g.y = x, y
		if g.primed {
			invalidateCompareOverlayAll()
		}
		return true
	}
	if d := sectionAnnotations.draft; d != nil {
		if p, ok := annotationCurrentProjection(d.panel); ok && d.scope == annotationScopeNow() && p.role == d.role && comparePointInRect(x, y, p.box) {
			d.hover, d.showHover = p.toData(float64(x), float64(y))
			invalidateCompareOverlayAll()
			return true
		}
		if d.showHover {
			d.showHover = false
			invalidateCompareOverlayAll()
		}
	}
	return false
}

func annotationDragDraft(g *sectionAnnotationDrag, p sectionProjection) (sectionAnnotation, bool) {
	a := g.a
	a.Points = append([]sectionAnnotationPoint(nil), a.Points...)
	q, ok := p.toData(float64(clampInt(g.x, int(p.box.Left), int(p.box.Right)-1)), float64(clampInt(g.y, int(p.box.Top), int(p.box.Bottom)-1)))
	if !ok {
		return a, false
	}
	if g.index < 0 {
		a.Points[1] = q
	} else if g.handle >= 0 {
		if a.Kind == sectionRect || a.Kind == sectionEllipse {
			a.Points[g.handle%2].X = q.X
			a.Points[g.handle/2].Y = q.Y
		} else {
			a.Points[g.handle] = q
		}
	} else {
		o, ok := p.toData(g.origin.x, g.origin.y)
		if !ok {
			return a, false
		}
		for i := range a.Points {
			a.Points[i].X += q.X - o.X
			a.Points[i].Y += q.Y - o.Y
		}
	}
	return a, true
}

func annotationEnd(x, y int) bool {
	g := sectionAnnotations.drag
	if g == nil {
		return false
	}
	annotationMove(x, y)
	sectionAnnotations.drag = nil
	pReleaseCapture.Call()
	if g.primed && g.a.Scope == annotationScopeNow() {
		if p, ok := annotationCurrentProjection(g.panel); ok && (g.a.Panel == "" || g.a.Panel == p.role) {
			if a, ok := annotationDragDraft(g, p); ok {
				index := g.index
				if index < 0 {
					index = len(sectionAnnotations.history.marks)
				}
				annotationCommit(index, a)
			}
		}
	}
	invalidateCompareOverlayAll()
	return true
}

func annotationHandles(a sectionAnnotation, v []sectionScreenPoint) []sectionScreenPoint {
	if a.Kind == sectionRect || a.Kind == sectionEllipse {
		return []sectionScreenPoint{v[0], {v[1].x, v[0].y}, {v[0].x, v[1].y}, v[1]}
	}
	return v
}

func sectionAnnotationSegmentDistance(q, a, b sectionScreenPoint) float64 {
	dx, dy := b.x-a.x, b.y-a.y
	if dx == 0 && dy == 0 {
		return math.Hypot(q.x-a.x, q.y-a.y)
	}
	f := clampFloat(((q.x-a.x)*dx+(q.y-a.y)*dy)/(dx*dx+dy*dy), 0, 1)
	return math.Hypot(q.x-a.x-f*dx, q.y-a.y-f*dy)
}

func annotationShapeHit(a sectionAnnotation, v []sectionScreenPoint, q sectionScreenPoint, tolerance float64) bool {
	switch a.Kind {
	case sectionRect:
		l, r, t, b := min(v[0].x, v[1].x), max(v[0].x, v[1].x), min(v[0].y, v[1].y), max(v[0].y, v[1].y)
		return q.x >= l-tolerance && q.x <= r+tolerance && q.y >= t-tolerance && q.y <= b+tolerance &&
			min(math.Abs(q.x-l), math.Abs(q.x-r), math.Abs(q.y-t), math.Abs(q.y-b)) <= tolerance
	case sectionEllipse:
		rx, ry := math.Abs(v[1].x-v[0].x)/2, math.Abs(v[1].y-v[0].y)/2
		if rx <= 1 || ry <= 1 {
			return sectionAnnotationSegmentDistance(q, v[0], v[1]) <= tolerance
		}
		f := math.Hypot((q.x-(v[0].x+v[1].x)/2)/rx, (q.y-(v[0].y+v[1].y)/2)/ry)
		return math.Abs(f-1)*min(rx, ry) <= tolerance
	case sectionText:
		// The directly selectable label extends to the right of its anchor.
		return q.x >= v[0].x-tolerance && q.x <= v[0].x+float64(len([]rune(a.Text)))*tolerance*1.8 &&
			q.y >= v[0].y-tolerance && q.y <= v[0].y+2.3*tolerance
	default:
		for i := 1; i < len(v); i++ {
			if sectionAnnotationSegmentDistance(q, v[i-1], v[i]) <= tolerance {
				return true
			}
		}
		return a.Kind == sectionPolygon && len(v) > 2 && sectionAnnotationSegmentDistance(q, v[len(v)-1], v[0]) <= tolerance
	}
}

func annotationHit(p sectionProjection, s sectionAnnotationScope, x, y float64) (int, int) {
	tolerance := float64(max(4, displayPixelDIP(7, displayDPI(compareHwnd))))
	items := sectionAnnotations.history.marks
	for i := len(items) - 1; i >= 0; i-- {
		a := items[i]
		if !annotationValidScope(a, s, p.role) {
			continue
		}
		v, ok := annotationReproject(a, p)
		if !ok {
			continue
		}
		for j, t := range annotationHandles(a, v) {
			if a.Kind != sectionText && math.Hypot(t.x-x, t.y-y) <= tolerance {
				return i, j
			}
		}
		if annotationShapeHit(a, v, sectionScreenPoint{x, y}, tolerance) {
			return i, -1
		}
	}
	return -1, -1
}

func annotationColorRef(c uint32) uintptr {
	return rgbRef(byte(c>>16), byte(c>>8), byte(c))
}

func annotationDraw(dc uintptr, p sectionProjection, a sectionAnnotation, dy int, preview bool, handles bool) {
	v, ok := annotationReproject(a, p)
	if !ok {
		return
	}
	shift := float64(dy)
	for i := range v {
		v[i].y += shift
	}
	save, _, _ := pSaveDC.Call(dc)
	if save == 0 {
		return
	}
	defer pRestoreDC.Call(dc, save)
	r := p.box
	pIntersectClipRect.Call(dc, uintptr(r.Left), uintptr(int(r.Top)+dy), uintptr(r.Right), uintptr(int(r.Bottom)+dy))
	dpi := displayDCDPI(dc)
	if compareHwnd != 0 {
		dpi = displayDPI(compareHwnd)
	}
	color := annotationColorRef(a.RGB)
	if preview {
		color = rgbRef(255, 204, 68)
	}
	pen, _, _ := pCreatePen.Call(PS_SOLID, uintptr(max(1, displayPixelDIP(float64(a.Width), dpi))), color)
	if pen == 0 {
		return
	}
	defer pDeleteObject.Call(pen)
	old, _, _ := pSelectObject.Call(dc, pen)
	defer pSelectObject.Call(dc, old)
	pt := func(p sectionScreenPoint) (int, int) { return int(math.Round(p.x)), int(math.Round(p.y)) }
	line := func(a, b sectionScreenPoint) {
		x, y := pt(a)
		xx, yy := pt(b)
		drawLine(dc, x, y, xx, yy)
	}
	if a.Kind == sectionRect || a.Kind == sectionEllipse {
		x0, y0 := pt(v[0])
		x1, y1 := pt(v[1])
		l, r, t, b := min(x0, x1), max(x0, x1), min(y0, y1), max(y0, y1)
		hollow, _, _ := pGetStockObject.Call(HOLLOW_BRUSH)
		pSelectObject.Call(dc, hollow)
		if a.Kind == sectionEllipse {
			pEllipse.Call(dc, uintptr(l), uintptr(t), uintptr(r), uintptr(b))
		} else {
			annotationRectangleGDI.Call(dc, uintptr(l), uintptr(t), uintptr(r), uintptr(b))
		}
	} else if a.Kind != sectionText {
		for i := 1; i < len(v); i++ {
			line(v[i-1], v[i])
		}
		if a.Kind == sectionPolygon && len(v) > 2 && !preview {
			line(v[len(v)-1], v[0])
		}
		if a.Kind == sectionArrow && len(v) == 2 {
			f := math.Atan2(v[1].y-v[0].y, v[1].x-v[0].x)
			size := float64(displayPixelDIP(12, dpi))
			for _, angle := range []float64{f - math.Pi/6, f + math.Pi/6} {
				line(v[1], sectionScreenPoint{v[1].x - size*math.Cos(angle), v[1].y - size*math.Sin(angle)})
			}
		}
	}
	if a.Text != "" {
		x, y := pt(v[0])
		pSetBkMode.Call(dc, TRANSPARENT)
		pSetTextColor.Call(dc, color)
		drawAxisText(dc, a.Text, x+3, y-2, int(r.Right), y+displayPixelDIP(25, dpi), DT_LEFT|0x800)
	}
	if handles {
		n := max(3, displayPixelDIP(4, dpi))
		brush, _, _ := pCreateSolidBrush.Call(rgbRef(255, 252, 236))
		if brush != 0 {
			defer pDeleteObject.Call(brush)
			oldBrush, _, _ := pSelectObject.Call(dc, brush)
			defer pSelectObject.Call(dc, oldBrush)
			for _, h := range annotationHandles(a, v) {
				x, y := pt(h)
				annotationRectangleGDI.Call(dc, uintptr(x-n), uintptr(y-n), uintptr(x+n+1), uintptr(y+n+1))
			}
		}
	}
}

func annotationPaintCommitted(dc uintptr, dy int, exporting bool) {
	if exporting && sectionAnnotations.hideExport || len(sectionAnnotations.history.marks) == 0 {
		return
	}
	s := annotationScopeNow()
	for _, panel := range profileCompareVisiblePanels() {
		if p, ok := annotationCurrentProjection(panel); ok {
			for _, a := range sectionAnnotations.history.marks {
				if annotationValidScope(a, s, p.role) {
					annotationDraw(dc, p, a, dy, false, false)
				}
			}
		}
	}
}

func annotationPaintTransient(dc uintptr) {
	s := annotationScopeNow()
	if g := sectionAnnotations.drag; g != nil && g.primed && s == g.a.Scope {
		if p, ok := annotationCurrentProjection(g.panel); ok {
			if a, ok := annotationDragDraft(g, p); ok {
				annotationDraw(dc, p, a, 0, true, g.index >= 0)
			}
		}
		return
	}
	if d := sectionAnnotations.draft; d != nil && s == d.scope {
		if p, ok := annotationCurrentProjection(d.panel); ok && p.role == d.role {
			a := annotationDefault(d.kind, s, p.role)
			a.Points = append([]sectionAnnotationPoint(nil), d.points...)
			if d.showHover {
				a.Points = append(a.Points, d.hover)
			}
			annotationDraw(dc, p, a, 0, true, true)
		}
		return
	}
	if i := sectionAnnotations.selected; i >= 0 && i < len(sectionAnnotations.history.marks) && compareTool == poststackToolAnnotationEdit {
		a := sectionAnnotations.history.marks[i]
		for _, panel := range profileCompareVisiblePanels() {
			if p, ok := annotationCurrentProjection(panel); ok && annotationValidScope(a, s, p.role) {
				annotationDraw(dc, p, a, 0, false, true)
			}
		}
	}
}

func annotationLastRectangle(scope sectionAnnotationScope, role string) (compareExportBounds, bool) {
	all := sectionAnnotations.history.marks
	for i := len(all) - 1; i >= 0; i-- {
		a := all[i]
		if a.Scope != scope || a.Panel != "" && a.Panel != role {
			continue
		}
		x0, x1, y0, y1, ok := annotationRectangle(a)
		if ok && scope.Domain == "time" {
			return compareExportBounds{x0, x1, 1000 * y0, 1000 * y1}, true
		}
	}
	return compareExportBounds{}, false
}

func annotationFileDialog(owner uintptr, saving bool) string {
	filter := append(syscall.StringToUTF16("剖面标注文档 (*.json)"), syscall.StringToUTF16("*.json")...)
	filter = append(filter, 0)
	buf := make([]uint16, 32768)
	if saving {
		name := filepath.Base(compareAPath)
		name = strings.TrimSuffix(name, filepath.Ext(name)) + "_annotations.json"
		copy(buf, syscall.StringToUTF16(name))
	}
	flags, f := uintptr(OFN_FILEMUSTEXIST), pGetOpenFileNameW
	if saving {
		flags, f = OFN_OVERWRITEPROMPT, pGetSaveFileNameW
	}
	d := OPENFILENAME{LStructSize: uint32(unsafe.Sizeof(OPENFILENAME{})), HwndOwner: owner, LpstrFilter: uintptr(unsafe.Pointer(&filter[0])), NFilterIndex: 1,
		LpstrFile: uintptr(unsafe.Pointer(&buf[0])), NMaxFile: uint32(len(buf)), Flags: uint32(flags | OFN_EXPLORER | 0x00000008 /* OFN_NOCHANGEDIR */ | OFN_HIDEREADONLY), LpstrDefExt: uintptr(unsafe.Pointer(u16("json")))}
	if ok, _, _ := f.Call(uintptr(unsafe.Pointer(&d))); ok == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

func annotationDocumentAction(owner uintptr, save bool) {
	path := annotationFileDialog(owner, save)
	if path == "" {
		return
	}
	aInfo, _ := os.Stat(compareAPath)
	bInfo, _ := os.Stat(compareBPath)
	out, _ := os.Stat(path)
	if save && out != nil && (aInfo != nil && os.SameFile(aInfo, out) || bInfo != nil && os.SameFile(bInfo, out)) {
		annotationNotice("不能覆盖输入 A 或 B。请选择独立的标注文档路径。")
		return
	}
	key, err := annotationDataset()
	if err == nil && save {
		err = setSectionAnnotationDocument(path, key, sectionAnnotations.history.marks)
	} else if err == nil {
		var marks []sectionAnnotation
		if marks, err = readSectionAnnotationDocument(path, key); err == nil {
			if len(sectionAnnotations.history.marks) > 0 && askYesNo(owner, "打开标注文档", "将替换内存中的当前标注。是否继续？") != IDYES {
				return
			}
			annotationCancel(true)
			if annotationPropertiesWindow != nil {
				pDestroyWindow.Call(annotationPropertiesWindow.h)
			}
			sectionAnnotations.history = sectionAnnotationHistory{marks: marks}
			sectionAnnotations.selected = -1
			sectionAnnotations.revision++
			invalidateCompareBase()
		}
	}
	if err != nil {
		annotationNotice("标注文档：" + err.Error())
	} else if save {
		annotationNotice("已保存标注文档 · " + filepath.Base(path))
	} else {
		annotationNotice(fmt.Sprintf("已打开标注文档 · %d 项；仅绘制当前匹配剖面。", len(sectionAnnotations.history.marks)))
	}
}

func annotationMenu(owner, control, lp uintptr, panelMenu bool) bool {
	if compareAPath == "" {
		return false
	}
	if !panelMenu && control != cc.rectTool && control != cc.ellipseTool && control != cc.lineTool && control != cc.clearAnn {
		return false
	}
	menu, _, _ := displayCreatePopup.Call()
	if menu == 0 {
		return true
	}
	defer displayDestroyMenu.Call(menu)
	pt := POINT{X: int32(int16(lp)), Y: int32(int16(lp >> 16))}
	if pt.X == -1 && pt.Y == -1 {
		r := clientRect(control)
		pt = POINT{X: r.Right / 2, Y: r.Bottom}
		displayClientToScreen.Call(control, uintptr(unsafe.Pointer(&pt)))
	} else if panelMenu {
		displayClientToScreen.Call(owner, uintptr(unsafe.Pointer(&pt)))
	}
	cc.toolbar.popTooltip()
	add := func(id int, text string, checked, disabled bool) {
		flags := uintptr(0)
		if checked {
			flags |= 8
		}
		if disabled {
			flags |= 1
		}
		displayAppendMenu.Call(menu, flags, uintptr(id), uintptr(unsafe.Pointer(u16(text))))
	}
	tools := []poststackCanvasTool{poststackToolRect, poststackToolEllipse, poststackToolLine, poststackToolArrow, poststackToolAnnotationText, poststackToolPolyline, poststackToolPolygon, poststackToolAnnotationEdit}
	for i, text := range []string{"矩形标注", "椭圆标注", "线段标注", "箭头标注", "文字标注", "折线标注", "多边形标注", "选择／移动／调整标注"} {
		add(i+1, text, compareTool == tools[i], false)
	}
	displayAppendMenu.Call(menu, 0x800, 0, 0)
	add(20, "新标注仅当前面板", sectionAnnotations.local, false)
	add(21, "删除所选标注\tDelete", false, sectionAnnotations.selected < 0)
	add(22, "撤销标注编辑\tCtrl+Z", false, len(sectionAnnotations.history.undo) == 0)
	add(23, "重做标注编辑\tCtrl+Y", false, len(sectionAnnotations.history.redo) == 0)
	add(24, "清除当前剖面标注", false, len(sectionAnnotations.history.marks) == 0)
	displayAppendMenu.Call(menu, 0x800, 0, 0)
	add(25, "打开标注文档…", false, false)
	add(26, "保存标注文档…", false, false)
	add(27, "导出图像时包含标注", !sectionAnnotations.hideExport, false)
	v, _, _ := displayTrackPopup.Call(menu, 0x0102, uintptr(pt.X), uintptr(pt.Y), 0, owner, 0)
	switch {
	case v >= 1 && v <= uintptr(len(tools)):
		togglePoststackCompareTool(tools[v-1])
	case v == 20:
		sectionAnnotations.local = !sectionAnnotations.local
	case v == 21:
		annotationDelete()
	case v == 22:
		annotationUndo(false)
	case v == 23:
		annotationUndo(true)
	case v == 24:
		annotationClearSection()
	case v == 25 || v == 26:
		annotationDocumentAction(owner, v == 26)
	case v == 27:
		sectionAnnotations.hideExport = !sectionAnnotations.hideExport
	}
	return true
}

func annotationMenuAtPlot(owner, lp uintptr) bool {
	x, y := mousePoint(lp)
	panel, p, ok := annotationProjectionAt(x, y)
	if !ok {
		return false
	}
	i, _ := annotationHit(p, annotationScopeNow(), float64(x), float64(y))
	if i < 0 && compareTool != poststackToolAnnotationEdit {
		return false
	}
	sectionAnnotations.selected = i
	if !attributeViewIsOpen() {
		numericalExportActivePanel = panel
	}
	return annotationMenu(owner, owner, lp, true)
}

type annotationProperties struct {
	h, owner, body, ink, width, local, status uintptr
	index                                     int
	a                                         sectionAnnotation
	revision                                  uint64
	scope                                     sectionAnnotationScope
	role                                      string
}

var annotationPropertiesWindow *annotationProperties
var annotationRegistered bool

func showAnnotationProperties(index int, a sectionAnnotation, role string) {
	if annotationPropertiesWindow != nil {
		showOwnedSettingsWindow(annotationPropertiesWindow.h)
		return
	}
	inst, _, _ := pGetModuleHandleW.Call(0)
	if !annotationRegistered {
		c, _, _ := pLoadCursorW.Call(0, IDC_ARROW)
		registerClass("SeisForgeSectionAnnotation", syscall.NewCallback(annotationPropertiesProc), COLOR_BTNFACE+1, inst, c)
		annotationRegistered = true
	}
	dpi := displayDPI(compareHwnd)
	s := func(n int) int { return displayPixelDIP(float64(n), dpi) }
	box := displayEditorWorkArea(compareHwnd, nil)
	centerX, centerY := (box.Left+box.Right)/2, (box.Top+box.Bottom)/2
	outer := displayEditorFitWorkArea(RECT{centerX - int32(s(240)), centerY - int32(s(125)), centerX + int32(s(240)), centerY + int32(s(125))}, box)
	h, _, _ := pCreateWindowExW.Call(settingsToolWindowStyle, uintptr(unsafe.Pointer(u16("SeisForgeSectionAnnotation"))), uintptr(unsafe.Pointer(u16("标注文字与样式"))),
		WS_CAPTION|WS_SYSMENU, uintptr(outer.Left), uintptr(outer.Top), uintptr(outer.Right-outer.Left), uintptr(outer.Bottom-outer.Top), compareHwnd, 0, inst, 0)
	if h == 0 {
		return
	}
	p := &annotationProperties{h: h, owner: compareHwnd, index: index, a: a, revision: sectionAnnotations.revision, scope: annotationScopeNow(), role: role}
	annotationPropertiesWindow = p
	ctrl := func(class, text string, style uint32, x, y, w, ht, id int) uintptr {
		return createCtrl(h, class, text, WS_CHILD|WS_VISIBLE|style, s(x), s(y), s(w), s(ht), id)
	}
	ctrl("STATIC", "文字", 0, 14, 17, 56, 24, 0)
	p.body = ctrl("EDIT", a.Text, WS_TABSTOP|WS_BORDER|0x0080, 76, 12, 370, 30, 101)
	ctrl("STATIC", "颜色 #RRGGBB", 0, 14, 58, 104, 24, 0)
	p.ink = ctrl("EDIT", fmt.Sprintf("#%06X", a.RGB), WS_TABSTOP|WS_BORDER|0x0080, 122, 53, 100, 30, 102)
	ctrl("STATIC", "线宽 DIP", 0, 246, 58, 82, 24, 0)
	p.width = ctrl("EDIT", strconv.Itoa(a.Width), WS_TABSTOP|WS_BORDER|0x0080, 328, 53, 64, 30, 103)
	p.local = ctrl("BUTTON", "仅当前面板（不勾选时同步同剖面）", WS_TABSTOP|BS_AUTOCHECKBOX, 14, 90, 414, 28, 104)
	pSendMessageW.Call(p.local, BM_SETCHECK, uintptr(boolToInt(a.Panel != "")), 0)
	p.status = ctrl("STATIC", "修改只影响标注，不会更新数据或处理结果。", 0, 14, 134, 425, 23, 105)
	ctrl("BUTTON", "确定", WS_TABSTOP|BS_DEFPUSHBUTTON, 262, 172, 86, 30, 1)
	ctrl("BUTTON", "取消", WS_TABSTOP|BS_PUSHBUTTON, 359, 172, 86, 30, 2)
	showOwnedSettingsWindow(h)
	pSetFocus.Call(p.body)
}

func annotationPropertiesProc(h uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	if p := annotationPropertiesWindow; p != nil && p.h == h {
		switch msg {
		case WM_COMMAND:
			switch wParam & 0xffff {
			case 1:
				if p.scope != annotationScopeNow() || p.owner != compareHwnd || p.revision != sectionAnnotations.revision || p.index > len(sectionAnnotations.history.marks) {
					setText(p.status, "所属测线或选中标注已变化。请关闭后重新选择。")
					return 0
				}
				t := strings.TrimSpace(getText(p.ink))
				ink, e1 := strconv.ParseUint(strings.TrimPrefix(t, "#"), 16, 24)
				width, e2 := strconv.Atoi(strings.TrimSpace(getText(p.width)))
				if e1 != nil || e2 != nil || len(strings.TrimPrefix(t, "#")) != 6 || width < 1 || width > 8 {
					setText(p.status, "请输入 6 位十六进制颜色，线宽 1–8 DIP。")
					return 0
				}
				a := p.a
				a.Text, a.RGB, a.Width = getText(p.body), uint32(ink), width
				a.Panel = ""
				if pSendMessageWCheck(p.local) {
					a.Panel = p.role
				}
				if err := checkSectionAnnotation(a); err != nil {
					setText(p.status, err.Error())
				} else if annotationCommit(p.index, a) {
					closeOwnedSettingsWindow(h, p.owner)
				}
				return 0
			case 2:
				closeOwnedSettingsWindow(h, p.owner)
				return 0
			}
		case WM_CLOSE:
			closeOwnedSettingsWindow(h, p.owner)
			return 0
		case WM_DESTROY:
			annotationPropertiesWindow = nil
			return 0
		}
	}
	r, _, _ := pDefWindowProcW.Call(h, uintptr(msg), wParam, lParam)
	return r
}

func annotationPreTranslate(m *MSG) bool {
	p := annotationPropertiesWindow
	if p == nil || m.Message != WM_KEYDOWN {
		return false
	}
	if child, _, _ := pIsChild.Call(p.h, m.Hwnd); m.Hwnd != p.h && child == 0 {
		return false
	}
	switch m.WParam {
	case VK_RETURN, VK_ESCAPE:
		cmd := uintptr(1)
		if m.WParam == VK_ESCAPE {
			cmd = 2
		}
		pSendMessageW.Call(p.h, WM_COMMAND, cmd, 0)
		return true
	case 0x09: // Tab, keep native tab order and support Shift+Tab.
		handled, _, _ := attributeIsDialogMessage.Call(p.h, uintptr(unsafe.Pointer(m)))
		return handled != 0
	}
	return false
}
