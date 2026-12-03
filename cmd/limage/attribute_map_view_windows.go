//go:build windows

package main

import (
	"context"
	"sync"
	"sync/atomic"
)

const attributeMapLineReady = 0x807e

type attributeMapProjectionKey struct {
	owner             uintptr
	r                 *attributeResult
	mode              int
	line              int32
	geometry, dataset int64
	width, height     int
}

type attributeMapProjectionResult struct {
	key  attributeMapProjectionKey
	rows map[attributeLocation]attributeResultTrace
	err  error
}

var attributeMapProjection struct {
	key     attributeMapProjectionKey
	cancel  context.CancelFunc
	result  *attributeMapProjectionResult
	serial  uintptr
	pending struct {
		sync.Mutex
		r      *attributeMapProjectionResult
		serial uintptr
	}
}

func attributeMapProjectionClear() {
	if attributeMapProjection.cancel != nil {
		attributeMapProjection.cancel()
	}
	attributeMapProjection.serial++
	attributeMapProjection.key, attributeMapProjection.cancel, attributeMapProjection.result = attributeMapProjectionKey{}, nil, nil
	attributeMapProjection.pending.Lock()
	attributeMapProjection.pending.r = nil
	attributeMapProjection.pending.Unlock()
}

func attributeMapProjectionCurrentKey(r *attributeResult) attributeMapProjectionKey {
	w, h := clientSize(compareHwnd)
	return attributeMapProjectionKey{compareHwnd, r, compareMode, compareLineCoord, atomic.LoadInt64(&compareGeomGen), atomic.LoadInt64(&compareGen), w, h}
}

func attributeEnsureMapProjection(r *attributeResult) {
	if !r.IsMap || (r.Line == compareLineCoord && r.Mode == compareMode) {
		if attributeMapProjection.key.r != nil {
			attributeMapProjectionClear()
		}
		return
	}
	k := attributeMapProjectionCurrentKey(r)
	if k == attributeMapProjection.key {
		return
	}
	// Already-accepted raw trace samples remain independent of screen size.
	// Only an in-flight asynchronous result must revalidate the active size.
	if v := attributeMapProjection.result; v != nil && v.err == nil {
		previous := v.key
		previous.width, previous.height = k.width, k.height
		if previous == k {
			attributeMapProjection.key = k
			return
		}
	}
	attributeMapProjectionClear()
	ctx, cancel := context.WithCancel(context.Background())
	attributeMapProjection.cancel, attributeMapProjection.key = cancel, k
	serial := attributeMapProjection.serial
	go func() {
		rows, err := loadAttributeMapLine(ctx, r, k.mode, k.line)
		if ctx.Err() != nil {
			return
		}
		p := &attributeMapProjection.pending
		p.Lock()
		if p.serial <= serial && ctx.Err() == nil {
			p.r, p.serial = &attributeMapProjectionResult{k, rows, err}, serial
		}
		p.Unlock()
		if posted, _, _ := pPostMessageW.Call(k.owner, attributeMapLineReady, serial, 0); posted == 0 {
			p.Lock()
			if p.serial == serial {
				p.r = nil
			}
			p.Unlock()
		}
	}()
}

func attributeReceiveMapProjection(owner, serial uintptr) {
	p := &attributeMapProjection.pending
	p.Lock()
	var r *attributeMapProjectionResult
	if p.serial == serial {
		r, p.r = p.r, nil
	}
	p.Unlock()
	if owner != compareHwnd || !attributeViewIsOpen() || r == nil || serial != attributeMapProjection.serial || r.key != attributeMapProjectionCurrentKey(attributeCurrentResult()) {
		return
	}
	if attributeMapProjection.cancel != nil {
		attributeMapProjection.cancel()
		attributeMapProjection.cancel = nil
	}
	attributeMapProjection.result = r
	if r.err != nil {
		setText(cc.status, "属性平面图："+r.err.Error())
	}
	invalidateCompareBase()
}

func attributeViewSourceRow(r *attributeResult, loc attributeLocation, side int) *attributeResultTrace {
	if p := attributeMapProjection.result; side == 0 && p != nil && p.key.r == r && p.key.line == compareLineCoord && p.key.mode == compareMode {
		if row, ok := p.rows[loc]; ok {
			return &row
		}
	}
	return r.rowAt(side, loc)
}
