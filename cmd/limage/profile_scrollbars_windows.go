//go:build windows

package main

import (
	"fmt"
	"math"
	"unsafe"
)

const (
	profileScrollVertical = 0x0115 // WM_VSCROLL
	profileScrollSizeID   = 26340
)

const (
	profileScrollLineBack = iota // SB_LINELEFT / SB_LINEUP
	profileScrollLineNext
	profileScrollPageBack
	profileScrollPageNext
	profileScrollThumb
	profileScrollTrack
	profileScrollStart
	profileScrollEnd
	profileScrollDone
)

// Coordinates at the projection boundary are device pixels. The native
// protocol has a signed 32-bit inclusive range; compress only controls whose
// virtual content exceeds it. No physical offsets are changed by this mapping.
type profileFixedNativeScroll struct {
	position, page, last int
}

func profileNativeScroll(position, page, offsetMax int) profileFixedNativeScroll {
	const limit = math.MaxInt32 - 2
	page, offsetMax = max(1, page), max(0, offsetMax)
	position = clampInt(position, 0, offsetMax)
	content := float64(page) + float64(offsetMax)
	if content <= limit {
		return profileFixedNativeScroll{position, page, offsetMax + page - 1}
	}
	nativePage := clampInt(int(math.Round(float64(page)/content*limit)), 1, limit)
	if offsetMax > 0 {
		nativePage = min(nativePage, limit-1)
	}
	maximum := limit - nativePage
	var nativePosition int
	if offsetMax > 0 {
		nativePosition = int(math.Round(float64(position) / float64(offsetMax) * float64(maximum)))
	}
	return profileFixedNativeScroll{nativePosition, nativePage, limit - 1}
}

func (s profileFixedNativeScroll) toPixels(position, maxOffset int) int {
	nativeMax := s.last - s.page + 1
	if nativeMax <= 0 || maxOffset <= 0 || position <= 0 {
		return 0
	}
	if position >= nativeMax {
		return maxOffset
	}
	return int(math.Round(float64(position) / float64(nativeMax) * float64(maxOffset)))
}

func profileFixedRequestedOffset(typ, position, page, limit, line, track int) int {
	position = clampInt(position, 0, limit)
	line = max(1, line)
	switch typ {
	case profileScrollLineBack:
		position = max(0, position-line)
	case profileScrollLineNext:
		position += min(line, limit-position)
	case profileScrollPageBack, profileScrollPageNext:
		// A full viewport step, with a small strip of context left visible.
		step := max(1, page-min(line, page/8))
		if typ == profileScrollPageBack {
			position = max(0, position-step)
		} else {
			position += min(step, limit-position)
		}
	case profileScrollThumb, profileScrollTrack:
		position = track
	case profileScrollStart:
		position = 0
	case profileScrollEnd:
		position = limit
	}
	return clampInt(position, 0, limit)
}

type profileFixedScrollControl struct {
	handle    uintptr
	bounds    RECT
	native    profileFixedNativeScroll
	shown     bool
	tracking  bool
	lastTrack int
}

var profileFixedScrollbars struct {
	owner    uintptr
	controls [3][2]profileFixedScrollControl
}

func profileFixedCloseScrollbars(owner uintptr) {
	if profileFixedScrollbars.owner == owner {
		profileFixedScrollbars.owner = 0
		profileFixedScrollbars.controls = [3][2]profileFixedScrollControl{}
	}
}

func profileFixedScrollbarChild(owner, child uintptr) bool {
	if owner == 0 || child == 0 || owner != profileFixedScrollbars.owner {
		return false
	}
	for _, pair := range profileFixedScrollbars.controls {
		for _, c := range pair {
			if c.shown && c.handle == child {
				return true
			}
		}
	}
	return false
}

func profileSyncFixedScrollbars() {
	owner := compareHwnd
	if owner == 0 {
		return
	}
	// In fit mode there is nothing to sync unless old bars must be hidden.
	if !profilePhysicalActive() && profileFixedScrollbars.owner != owner {
		return
	}
	if profileFixedScrollbars.owner != owner {
		profileFixedCloseScrollbars(profileFixedScrollbars.owner)
		profileFixedScrollbars.owner = owner
	}
	for panel := range profileFixedScrollbars.controls {
		horizontal, vertical := profileFixedBarLayout(panel)
		for axis, r := range [2]RECT{horizontal, vertical} {
			pos, page, limit, ok := profileFixedScrollState(owner, panel, axis == 1)
			control := &profileFixedScrollbars.controls[panel][axis]
			w, h := rectWH(r)
			if !ok || limit <= 0 || page <= 0 || w < 2 || h < 2 {
				if control.shown {
					control.shown, control.tracking = false, false
					pShowWindow.Call(control.handle, SW_HIDE)
				}
				continue
			}
			if control.handle == 0 {
				direction := "横向"
				if axis == 1 {
					direction = "纵向"
				}
				caption := fmt.Sprintf("%c 剖面固定比例%s滚动", 'A'+rune(panel), direction)
				control.handle = createCtrl(owner, "SCROLLBAR", caption,
					WS_CHILD|WS_TABSTOP|poststackToolbarClipSiblings|uint32(axis), 0, 0, 1, 1, profileScrollSizeID+panel*2+axis)
				if control.handle == 0 {
					continue
				}
			}
			if control.bounds != r {
				control.bounds = r
				pMoveWindow.Call(control.handle, uintptr(r.Left), uintptr(r.Top), uintptr(w), uintptr(h), 1)
			}
			n := profileNativeScroll(pos, page, limit)
			// A captured thumb already reflects its own drag point; refreshing
			// the scrollbar on each redraw would cause it to fight the mouse.
			if n != control.native && (!control.tracking || n.page != control.native.page || n.last != control.native.last) {
				control.native = n
				ni := prestackScrollInfo{Size: uint32(unsafe.Sizeof(prestackScrollInfo{})), Mask: 0x01 | 0x02 | 0x04,
					Max: int32(n.last), Page: uint32(n.page), Pos: int32(n.position)}
				prestackSetScrollInfo.Call(control.handle, 2 /* SB_CTL */, uintptr(unsafe.Pointer(&ni)), 1)
			}
			if !control.shown {
				control.shown = true
				pShowWindow.Call(control.handle, SW_SHOWNA)
			}
		}
	}
}

func profileHandleFixedScroll(owner uintptr, vertical bool, wp, child uintptr) bool {
	if child == 0 || owner == 0 || owner != profileFixedScrollbars.owner {
		return false
	}
	axis := boolToInt(vertical)
	for panel := range profileFixedScrollbars.controls {
		control := &profileFixedScrollbars.controls[panel][axis]
		if child != control.handle {
			continue
		}
		pos, page, limit, valid := profileFixedScrollState(owner, panel, vertical)
		if !valid || limit <= 0 {
			return true
		}
		action := int(wp & 0xffff)
		trackPos := int(wp >> 16 & 0xffff) // only reliable for short ranges
		var value int
		switch action {
		case profileScrollTrack, profileScrollThumb:
			if action == profileScrollThumb && control.tracking {
				value = control.lastTrack // SB_THUMBPOSITION may truncate to 16 bits.
			} else {
				info := prestackScrollInfo{Size: uint32(unsafe.Sizeof(prestackScrollInfo{})), Mask: 0x10 /* SIF_TRACKPOS */}
				if success, _, _ := prestackGetScrollInfo.Call(child, 2 /* SB_CTL */, uintptr(unsafe.Pointer(&info))); success != 0 {
					trackPos = int(info.Track)
				}
				value = profileNativeScroll(pos, page, limit).toPixels(trackPos, limit)
			}
			control.tracking, control.lastTrack = action == profileScrollTrack, value
		case profileScrollDone:
			if control.tracking {
				control.tracking = false
				profileFixedScrollTo(owner, panel, vertical, clampInt(control.lastTrack, 0, limit), true)
			}
			return true
		case profileScrollLineBack, profileScrollLineNext, profileScrollPageBack, profileScrollPageNext, profileScrollStart, profileScrollEnd:
		default:
			return true
		}
		line := displayPixelDIP(16, displayDPI(owner))
		target := profileFixedRequestedOffset(action, pos, page, limit, line, value)
		profileFixedScrollTo(owner, panel, vertical, target, action != profileScrollTrack)
		return true
	}
	return false
}

func profileFixedLinkMenuAvailable(owner uintptr) bool {
	if owner == 0 || owner != compareHwnd || !attributeViewIsOpen() && (!compareWorkspaceActive || !compareActiveB() || profileModes.mode != profileParallel) {
		return false
	}
	_, _, _, x := profileFixedScrollState(owner, 0, false)
	_, _, _, y := profileFixedScrollState(owner, 0, true)
	return x || y
}
