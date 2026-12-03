//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

// One real mode determines cursor, drag routing, and the check states. The
// crosshair/fixed-cache toggles are independent of this exclusive group.
type poststackCanvasTool int

type poststackDoubleAction uint8

const (
	poststackDoubleNone poststackDoubleAction = iota
	poststackDoubleReset
	poststackDoubleTrace
)

// Axis/legend and annotation double-clicks are resolved before this plot
// decision. Ctrl+Down asks the same question as the eventual DBLCLK.
func poststackDoubleClickAction(keys uintptr, panel int, tool poststackCanvasTool) poststackDoubleAction {
	if panel < 0 || tool != poststackToolIdle && tool != poststackToolZoom && tool != poststackToolTrace {
		return poststackDoubleNone
	}
	if keys&8 != 0 {
		return poststackDoubleTrace
	}
	if tool != poststackToolTrace {
		return poststackDoubleReset
	}
	return poststackDoubleNone
}

const (
	poststackToolIdle poststackCanvasTool = iota
	poststackToolRect
	poststackToolEllipse
	poststackToolLine
	poststackToolZoom
	poststackToolTrace
	poststackToolArrow
	poststackToolAnnotationText
	poststackToolPolyline
	poststackToolPolygon
	poststackToolAnnotationEdit
)

func poststackAnnotationKind(tool poststackCanvasTool) int {
	if tool >= poststackToolRect && tool <= poststackToolLine {
		return int(tool - poststackToolRect)
	}
	if tool >= poststackToolArrow && tool <= poststackToolPolygon {
		return sectionArrow + int(tool-poststackToolArrow)
	}
	return -1
}

func syncPoststackCompareToolButtons() {
	buttons := [...]struct {
		hwnd uintptr
		tool poststackCanvasTool
	}{{cc.zoom, poststackToolZoom}, {cc.traceInspect, poststackToolTrace}, {cc.rectTool, poststackToolRect}, {cc.ellipseTool, poststackToolEllipse}, {cc.lineTool, poststackToolLine}}
	for _, b := range buttons {
		if b.hwnd != 0 && pSendMessageWCheck(b.hwnd) != (compareTool == b.tool) {
			pSendMessageW.Call(b.hwnd, BM_SETCHECK, uintptr(boolToInt(compareTool == b.tool)), 0)
		}
	}
}

func cancelPoststackCompareToolDrag(release bool) {
	annotationCancel(release)
	if !compareZoomDragging && !compareFilterPanDragging {
		return
	}
	compareZoomDragging, compareFilterPanDragging = false, false
	if release && compareHwnd != 0 {
		if capture, _, _ := displayGetCapture.Call(); capture == compareHwnd {
			pReleaseCapture.Call()
		}
	}
	if compareHwnd != 0 {
		invalidateCompareOverlayAll()
	}
}

func setPoststackCompareTool(tool poststackCanvasTool) {
	profileCancelPan(true)
	cancelPoststackCompareToolDrag(true)
	compareTool = tool
	syncPoststackCompareToolButtons()
	if compareHwnd != 0 && len(compareA.bgra) != 0 {
		setPoststackCompareToolCursor(compareHwnd)
	}
	if cc.status == 0 {
		return
	}
	switch tool {
	case poststackToolZoom:
		setText(cc.status, "缩放：左拖框选，滚轮以光标为锚；右击缩放按钮选横轴／纵轴，Esc 返回手形浏览。")
	case poststackToolTrace:
		setText(cc.status, "单道分析：单击 A、B 或差值图选择一道；Esc 退出选道。")
	case poststackToolRect, poststackToolEllipse, poststackToolLine, poststackToolArrow:
		setText(cc.status, "标注模式：在 A／B／C 剖面中拖动；默认同剖面同步，Esc 取消。")
	case poststackToolPolyline, poststackToolPolygon:
		setText(cc.status, "标注模式：单击增加顶点，Enter／双击完成，Esc 取消。")
	case poststackToolAnnotationText:
		setText(cc.status, "文字标注：在剖面点击放置位置，再输入文字。")
	case poststackToolAnnotationEdit:
		setText(cc.status, "选择标注：拖线移动，拖控制点调整；双击改样式，Delete 删除。")
	default:
		setText(cc.status, "浏览：左拖移动已放大的剖面；Shift+左拖临时框选，滚轮缩放，Ctrl+滚轮只缩放纵轴。")
	}
}

func togglePoststackCompareTool(tool poststackCanvasTool) {
	if compareTool == tool {
		tool = poststackToolIdle
	}
	setPoststackCompareTool(tool)
}

func poststackCompareToolCursor(tool poststackCanvasTool, panning bool) uintptr {
	if panning {
		return IDC_SIZEALL
	}
	if tool != poststackToolIdle {
		return IDC_CROSS
	}
	return IDC_HAND
}

func setPoststackCompareToolCursor(owner uintptr) bool {
	if compareAPath == "" || len(compareA.bgra) == 0 {
		return false
	}
	var pt POINT
	if ok, _, _ := pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt))); ok == 0 {
		return false
	}
	pScreenToClient.Call(owner, uintptr(unsafe.Pointer(&pt)))
	if !compareFilterPanDragging && profileDragging == nil {
		inside := profileComparePanelAtPixel(int(pt.X), int(pt.Y)) >= 0
		if !inside {
			return false
		}
	}
	cursor := poststackCompareToolCursor(compareTool, compareFilterPanDragging || profileDragging != nil)
	if compareMode == 2 && compareTool == poststackToolIdle && profileDragging == nil {
		cursor = IDC_ARROW
	}
	c, _, _ := pLoadCursorW.Call(0, cursor)
	if c == 0 {
		return false
	}
	pSetCursor.Call(c)
	return true
}

// Esc on a focused toolbar pushbutton belongs to its owner; Esc on an
// EDIT or COMBOBOX remains native, as do all keys in owned settings windows.
func translatePoststackToolEscape(target, owner uintptr, key uintptr) bool {
	if key != VK_ESCAPE || target == 0 || owner == 0 || target == owner {
		return false
	}
	if child, _, _ := pIsChild.Call(owner, target); child == 0 {
		return false
	}
	var buf [64]uint16
	n, _, _ := poststackGetClassName.Call(target, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 || n >= uintptr(len(buf)) || !poststackShortcutFocus(target, owner, syscall.UTF16ToString(buf[:n]), false) {
		return false
	}
	if owner == compareHwnd && compareTool == poststackToolIdle && !compareFilterPanDragging {
		return false
	}
	if owner == hwnd && !zoomMode {
		return false
	}
	pSendMessageW.Call(owner, WM_KEYDOWN, key, 0)
	return true
}
