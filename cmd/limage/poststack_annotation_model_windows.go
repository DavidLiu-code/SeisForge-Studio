//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/poststack"
)

const (
	sectionRect = iota
	sectionEllipse
	sectionLine
	sectionArrow
	sectionText
	sectionPolyline
	sectionPolygon
)

const annotationMaxMarks, annotationMaxVertices, annotationDocumentLimit, annotationHistoryLimit = 2048, 256, 4 << 20, 64

type sectionAnnotationPoint struct {
	X float64 `json:"horizontal_coordinate"`
	Y float64 `json:"vertical_coordinate"` // absolute ms, depth coordinate, or map inline
}

type sectionAnnotationScope struct {
	Mode    int     `json:"direction"` // Inline, Crossline, Time Slice
	Line    int32   `json:"line"`
	SliceMS float64 `json:"slice_absolute_ms,omitempty"`
	Domain  string  `json:"domain"`
	ILByte  int     `json:"inline_byte,omitempty"`
	XLByte  int     `json:"crossline_byte,omitempty"`
}

type sectionAnnotation struct {
	Kind   int                      `json:"kind"`
	Scope  sectionAnnotationScope   `json:"section"`
	Panel  string                   `json:"panel,omitempty"` // empty means any compatible panel
	Points []sectionAnnotationPoint `json:"anchors"`
	Text   string                   `json:"text,omitempty"`
	RGB    uint32                   `json:"rgb"`
	Width  int                      `json:"width_dip"`
}

type sectionAnnotationDocument struct {
	Version int                 `json:"version"`
	Dataset string              `json:"dataset_fingerprint"`
	Marks   []sectionAnnotation `json:"annotations"`
}

func checkSectionAnnotation(a sectionAnnotation) error {
	s := a.Scope
	if s.Mode < 0 || s.Mode > 2 || !seismicFinite(s.SliceMS) || (s.Mode == 2 && s.Domain != "time-slice") ||
		(s.Mode != 2 && s.Domain != "time" && s.Domain != "depth") ||
		s.ILByte < 0 || s.ILByte > 237 || s.XLByte < 0 || s.XLByte > 237 {
		return errors.New("无效的剖面方向、坐标域或映射")
	}
	if a.Width < 1 || a.Width > 8 || a.RGB > 0xffffff || !utf8.ValidString(a.Text) || len([]rune(a.Text)) > 120 ||
		strings.ContainsAny(a.Text, "\r\n\x00") || !validSectionAnnotationPanel(a.Panel) {
		return errors.New("无效的标注样式或显示对象")
	}
	n := len(a.Points)
	switch a.Kind {
	case sectionRect, sectionEllipse, sectionLine, sectionArrow:
		if n != 2 || a.Points[0] == a.Points[1] {
			return errors.New("需要两个不同的有效端点")
		}
	case sectionText:
		if n != 1 || strings.TrimSpace(a.Text) == "" {
			return errors.New("需要一个位置和非空文字")
		}
	case sectionPolyline, sectionPolygon:
		minimum := 2
		if a.Kind == sectionPolygon {
			minimum = 3
		}
		if n < minimum || n > annotationMaxVertices {
			return fmt.Errorf("至少需要 %d 个不同顶点", minimum)
		}
		seen := make(map[sectionAnnotationPoint]bool, n)
		for _, p := range a.Points {
			seen[p] = true
		}
		if len(seen) < minimum {
			return fmt.Errorf("至少需要 %d 个不同顶点", minimum)
		}
	default:
		return errors.New("未知的标注形状")
	}
	for _, p := range a.Points {
		if !seismicFinite(p.X) || !seismicFinite(p.Y) || math.Abs(p.X) > math.MaxInt32 || math.Abs(p.Y) > 1e12 {
			return errors.New("标注位置超出有效坐标")
		}
	}
	return nil
}

func validSectionAnnotationPanel(panel string) bool {
	switch panel {
	case "", "a", "b", "c", "attribute-input", "attribute-value", "attribute-fusion", "attribute-after", "attribute-difference":
		return true
	}
	return false
}

type sectionAnnotationChange struct {
	indices []int
	before  []*sectionAnnotation
	after   []*sectionAnnotation
}

type sectionAnnotationHistory struct {
	marks      []sectionAnnotation
	undo, redo []sectionAnnotationChange
}

func setSectionAnnotationDocument(path, dataset string, marks []sectionAnnotation) error {
	if len(marks) > annotationMaxMarks || dataset == "" {
		return errors.New("资料身份不可用或标注数量过多")
	}
	for _, a := range marks {
		if err := checkSectionAnnotation(a); err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(sectionAnnotationDocument{1, dataset, marks}, "", "  ")
	if err != nil {
		return err
	}
	if len(data) > annotationDocumentLimit {
		return errors.New("标注文档超过 4 MiB；请减少顶点后保存")
	}
	return poststack.AtomicWrite(context.Background(), path, append(data, '\n'), true)
}

func readSectionAnnotationDocument(path, dataset string) ([]sectionAnnotation, error) {
	file, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, annotationDocumentLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > annotationDocumentLimit {
		return nil, errors.New("标注文档超过 4 MiB")
	}
	var d sectionAnnotationDocument
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&d); err != nil {
		return nil, err
	}
	if err = dec.Decode(new(any)); err != io.EOF || d.Version != 1 {
		return nil, errors.New("标注文档版本不支持或包含附加数据")
	}
	if dataset == "" || d.Dataset != dataset {
		return nil, errors.New("标注文档与当前资料 A 不匹配")
	}
	if len(d.Marks) > annotationMaxMarks {
		return nil, errors.New("标注数量过多")
	}
	for i, a := range d.Marks {
		if err := checkSectionAnnotation(a); err != nil {
			return nil, fmt.Errorf("第 %d 个标注：%w", i+1, err)
		}
	}
	return d.Marks, nil
}

// Changes use small immutable snapshots. Clear is a single undoable edit in
// the current section, without copying coordinate arrays or seismic buffers.
func (h *sectionAnnotationHistory) put(index int, a sectionAnnotation) bool {
	if checkSectionAnnotation(a) != nil || index > len(h.marks) || index < 0 ||
		(index == len(h.marks) && len(h.marks) >= annotationMaxMarks) {
		return false
	}
	a.Points = append([]sectionAnnotationPoint(nil), a.Points...)
	var prev *sectionAnnotation
	if index < len(h.marks) {
		t := h.marks[index]
		prev = &t
	}
	h.record(sectionAnnotationChange{[]int{index}, []*sectionAnnotation{prev}, []*sectionAnnotation{&a}})
	return true
}

func (h *sectionAnnotationHistory) remove(indices []int) bool {
	if len(indices) == 0 {
		return false
	}
	c := sectionAnnotationChange{indices: append([]int(nil), indices...), before: make([]*sectionAnnotation, len(indices)), after: make([]*sectionAnnotation, len(indices))}
	for i, index := range indices {
		if index < 0 || index >= len(h.marks) || i > 0 && index <= indices[i-1] {
			return false
		}
		a := h.marks[index]
		c.before[i] = &a
	}
	h.record(c)
	return true
}

func (h *sectionAnnotationHistory) record(c sectionAnnotationChange) {
	h.apply(c, true)
	h.undo = append(h.undo, c)
	if len(h.undo) > annotationHistoryLimit {
		h.undo[0] = sectionAnnotationChange{}
		h.undo = h.undo[1:]
	}
	h.redo = nil
}

func (h *sectionAnnotationHistory) apply(c sectionAnnotationChange, forward bool) {
	source, dest := c.before, c.after
	if !forward {
		source, dest = dest, source
	}
	for j := range c.indices {
		i := j
		if forward {
			i = len(c.indices) - 1 - j
		}
		k := c.indices[i]
		switch {
		case source[i] == nil && dest[i] != nil:
			h.marks = append(h.marks, sectionAnnotation{})
			copy(h.marks[k+1:], h.marks[k:])
			h.marks[k] = *dest[i]
		case source[i] != nil && dest[i] == nil:
			copy(h.marks[k:], h.marks[k+1:])
			h.marks[len(h.marks)-1] = sectionAnnotation{}
			h.marks = h.marks[:len(h.marks)-1]
		case dest[i] != nil:
			h.marks[k] = *dest[i]
		}
	}
}

func (h *sectionAnnotationHistory) step(redo bool) bool {
	src, dst := &h.undo, &h.redo
	if redo {
		src, dst = dst, src
	}
	n := len(*src)
	if n == 0 {
		return false
	}
	c := (*src)[n-1]
	(*src)[n-1] = sectionAnnotationChange{}
	*src = (*src)[:n-1]
	h.apply(c, redo)
	*dst = append(*dst, c)
	return true
}
