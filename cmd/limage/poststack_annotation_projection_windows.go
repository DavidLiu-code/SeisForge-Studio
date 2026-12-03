//go:build windows

package main

import "math"

type sectionScreenPoint struct{ x, y float64 }

type sectionProjection struct {
	box    RECT
	role   string
	toData func(x, y float64) (sectionAnnotationPoint, bool)
	pixel  func(p sectionAnnotationPoint) (sectionScreenPoint, bool)
}

func annotationScopeNow() sectionAnnotationScope {
	s := sectionAnnotationScope{Mode: compareMode, Line: compareLineCoord, Domain: "time"}
	if compareTD != nil && compareTD.ga != nil && !compareTD.traceOrderFallback {
		s.ILByte, s.XLByte = compareTD.ga.InlineByte, compareTD.ga.CrosslineByte
	}
	if compareMode == 2 {
		s.Domain, s.Line = "time-slice", 0
		if compareTD != nil {
			s.SliceMS = seismicCompareTimeMS(0, float64(compareTD.sampleA))
		}
	} else if seismicCompareNativeAxesDepth() {
		s.Domain = "depth"
	}
	return s
}

func annotationPanelRole(panel int) string {
	if panel < 0 || panel > 2 {
		return ""
	}
	if attributeViewIsOpen() && compareMode != 2 {
		v := attributeView.plots[panel].component
		if v >= 0 && v <= 4 {
			return [...]string{"attribute-input", "attribute-value", "attribute-fusion", "attribute-after", "attribute-difference"}[v]
		}
		return ""
	}
	return [...]string{"a", "b", "c"}[panel]
}

func annotationPhysicalPlot(p profileCanvasPlot, role string) (sectionProjection, bool) {
	if profileCanvas.frame == nil || p.view.X.Pitch <= 0 || p.view.Y.Pitch <= 0 {
		return sectionProjection{}, false
	}
	row := profileCanvas.frame.rows[0]
	y0, dt := float64(viewFilterSampleTime(row, row.first))/1000, float64(row.dt)/1000
	if dt <= 0 {
		return sectionProjection{}, false
	}
	return sectionProjection{p.plot, role,
		func(x, y float64) (sectionAnnotationPoint, bool) {
			x, y = x-float64(p.plot.Left), y-float64(p.plot.Top)
			if p.rx {
				x = float64(p.view.X.Page-1) - x
			}
			if p.ry {
				y = float64(p.view.Y.Page-1) - y
			}
			rank := clampFloat(p.view.X.FractionAt(x), 0, float64(p.view.X.Count-1))
			sample := clampFloat(p.view.Y.FractionAt(y), 0, float64(p.view.Y.Count-1))
			return sectionAnnotationPoint{profileCanvas.grid.native(rank), y0 + sample*dt}, true
		},
		func(q sectionAnnotationPoint) (sectionScreenPoint, bool) {
			i, ok := profileCanvas.grid.rank(q.X)
			if !ok {
				return sectionScreenPoint{}, false
			}
			x, y := p.view.X.CentrePixel(i), p.view.Y.CentrePixel((q.Y-y0)/dt)
			if p.rx {
				x = float64(p.view.X.Page-1) - x
			}
			if p.ry {
				y = float64(p.view.Y.Page-1) - y
			}
			return sectionScreenPoint{x + float64(p.plot.Left), y + float64(p.plot.Top)}, true
		}}, true
}

func annotationAttrProjection(p attributeViewPlot, role string) (sectionProjection, bool) {
	w, h := rectWH(p.box)
	if p.mapPlot || p.curve || w < 2 || h < 2 || len(p.coords) == 0 {
		return sectionProjection{}, false
	}
	if p.fixed.valid {
		return annotationPhysicalPlot(p.fixed, role)
	}
	xAt := func(f float64) (float64, bool) {
		if p.distance != nil {
			return p.distance.Native(p.x.View.At(f))
		}
		if p.grid > 0 || len(p.coords) == 1 {
			return p.native0 + f*(p.end-p.native0), true
		}
		a, ao := seismicAcrossFraction(p.coords, p.native0)
		b, bo := seismicAcrossFraction(p.coords, p.end)
		return seismicAcrossAt(p.coords, a+f*(b-a)), ao && bo
	}
	fractionAt := func(v float64) (float64, bool) {
		if p.distance != nil {
			m, ok := p.distance.Metres(v)
			return attrFrac(p.x.View, m), ok
		}
		if p.grid > 0 || len(p.coords) == 1 {
			if p.native0 == p.end && v != p.native0 {
				return 0, false
			}
			return attrFracRange(p.native0, p.end, v), true
		}
		a, ao := seismicAcrossFraction(p.coords, p.native0)
		b, bo := seismicAcrossFraction(p.coords, p.end)
		x, xo := seismicAcrossFraction(p.coords, v)
		return attrFracRange(a, b, x), ao && bo && xo
	}
	return sectionProjection{p.box, role,
		func(x, y float64) (sectionAnnotationPoint, bool) {
			x, y = (x-float64(p.box.Left))/float64(w-1), (y-float64(p.box.Top))/float64(h-1)
			if p.x.Reverse {
				x = 1 - x
			}
			if p.y.Reverse == p.y.Down {
				y = 1 - y
			}
			v, ok := xAt(x)
			return sectionAnnotationPoint{v, p.y.View.At(y)}, ok
		},
		func(q sectionAnnotationPoint) (sectionScreenPoint, bool) {
			x, ok := fractionAt(q.X)
			y := attrFrac(p.y.View, q.Y)
			if p.x.Reverse {
				x = 1 - x
			}
			if p.y.Reverse == p.y.Down {
				y = 1 - y
			}
			return sectionScreenPoint{float64(p.box.Left) + x*float64(w-1), float64(p.box.Top) + y*float64(h-1)}, ok
		}}, true
}

func attrFracRange(a, b, value float64) float64 {
	if a == b {
		return .5
	}
	return (value - a) / (b - a)
}

func annotationCurrentProjection(panel int) (sectionProjection, bool) {
	role := annotationPanelRole(panel)
	if role == "" {
		return sectionProjection{}, false
	}
	if attributeViewIsOpen() && compareMode != 2 {
		return annotationAttrProjection(attributeView.plots[panel], role)
	}
	if panel != 0 && !compareActiveB() {
		return sectionProjection{}, false
	}
	if p, ok := profileCanvasPlotAt(panel); ok {
		return annotationPhysicalPlot(p, role)
	}
	r := compareZoomRectForPanel(panel)
	w, h := rectWH(r)
	if w < 2 || h < 2 {
		return sectionProjection{}, false
	}
	x0, a, ok0 := compareWorldAtPixel(panel, int(r.Left), int(r.Top))
	x1, b, ok1 := compareWorldAtPixel(panel, int(r.Right)-1, int(r.Bottom)-1)
	if !ok0 || !ok1 {
		return sectionProjection{}, false
	}
	mode := compareMode
	t := func(s float64) float64 {
		if mode == 2 {
			return s
		}
		return seismicCompareTimeMS(panel, s)
	}
	y0, y1 := t(a), t(b)
	c0, c1 := a, b
	if mode != 2 {
		c0, c1 = seismicPanelCanonicalSample(panel, a), seismicPanelCanonicalSample(panel, b)
	}
	return sectionProjection{r, role,
		func(x, y float64) (sectionAnnotationPoint, bool) {
			u, v, ok := compareWorldAtPixel(panel, clampInt(int(math.Round(x)), int(r.Left), int(r.Right)-1), clampInt(int(math.Round(y)), int(r.Top), int(r.Bottom)-1))
			return sectionAnnotationPoint{u, t(v)}, ok
		},
		func(q sectionAnnotationPoint) (sectionScreenPoint, bool) {
			if q.X == x0 || x0 != x1 {
				fx, fy := attrFracRange(x0, x1, q.X), attrFracRange(y0, y1, q.Y)
				c := c0 + fy*(c1-c0)
				if x, y, ok := comparePixelAtWorld(panel, q.X, c); ok {
					return sectionScreenPoint{float64(x), float64(y)}, true
				}
				// The ordinary viewport projection deliberately rejects pixels
				// outside the window. Keep clipped line/polygon segments visible.
				if fx < 0 || fx > 1 || fy < 0 || fy > 1 {
					return sectionScreenPoint{float64(r.Left) + fx*float64(w-1), float64(r.Top) + fy*float64(h-1)}, true
				}
			}
			return sectionScreenPoint{}, false
		}}, true
}

func annotationProjectionAt(x, y int) (int, sectionProjection, bool) {
	panel := profileComparePanelAtPixel(x, y)
	p, ok := annotationCurrentProjection(panel)
	return panel, p, ok && comparePointInRect(x, y, p.box)
}

func annotationReproject(a sectionAnnotation, v sectionProjection) ([]sectionScreenPoint, bool) {
	p := make([]sectionScreenPoint, 0, len(a.Points))
	for _, vtx := range a.Points {
		q, ok := v.pixel(vtx)
		if !ok || !seismicFinite(q.x) || !seismicFinite(q.y) {
			return nil, false
		}
		// GDI has a signed coordinate range. Clamp distant coordinates
		// well outside the current viewport before the per-panel clip.
		q.x, q.y = clampFloat(q.x, -1e6, 1e6), clampFloat(q.y, -1e6, 1e6)
		p = append(p, q)
	}
	return p, len(p) != 0
}

func annotationRectangle(a sectionAnnotation) (x0, x1, y0, y1 float64, ok bool) {
	if a.Kind != sectionRect || len(a.Points) != 2 {
		return 0, 0, 0, 0, false
	}
	p, q := a.Points[0], a.Points[1]
	return min(p.X, q.X), max(p.X, q.X), min(p.Y, q.Y), max(p.Y, q.Y), p.X != q.X && p.Y != q.Y
}
