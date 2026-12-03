package attribute

import "math"

// SurfacePoint is one valid sample of a time, depth, or signed-amplitude
// surface. Invalid positions are omitted; no value is borrowed from a neighbor.
// X/Y must have compatible lateral units when comparing Hessian eigenvalues.
type SurfacePoint struct{ X, Y, Z float64 }

// CurvatureResult describes a local graph quadratic at the requested location.
// Maximum and Minimum are the signed HESSIAN eigenvalues, not the geometric
// principal curvatures of a metric surface; units are Z/(lateral unit)^2.
// A directional line fit places its sole curvature in DXX (and Maximum).
type CurvatureResult struct {
	DX, DY, DXX, DXY, DYY            float64
	Mean, Gaussian, Maximum, Minimum float64
	Count                            int
}

// FitCurvature includes both pure squared terms and the mixed term. A
// rank-deficient or one-sided neighborhood is invalid rather than extrapolated.
func FitCurvature(points []SurfacePoint, atX, atY float64) (CurvatureResult, bool) {
	return fitCurvature(points, atX, atY, false)
}

// FitCurvature1D fits a directional second derivative along the supplied line.
// It does not fabricate a second principal direction.
func FitCurvature1D(points []SurfacePoint, atX float64) (CurvatureResult, bool) {
	return fitCurvature(points, atX, 0, true)
}

func fitCurvature(points []SurfacePoint, atX, atY float64, line bool) (CurvatureResult, bool) {
	invalid := CurvatureResult{}
	if !finite(atX) || !finite(atY) || len(points) > 1681 {
		return invalid, false
	}
	ncols := 6
	if line {
		ncols = 3
	}
	pointsIn := make([]SurfacePoint, 0, len(points))
	seen := make(map[[2]float64]float64, len(points))
	minX, maxX, minY, maxY, peakZ := 0.0, 0.0, 0.0, 0.0, 0.0
	for _, p := range points {
		if line {
			p.Y = atY
		}
		if !finite(p.X) || !finite(p.Y) || !finite(p.Z) {
			continue
		}
		p.X, p.Y = p.X-atX, p.Y-atY
		if !finite(p.X) || !finite(p.Y) {
			continue
		}
		key := [2]float64{p.X, p.Y}
		if z, ok := seen[key]; ok {
			if z != p.Z {
				return invalid, false // ambiguous physical position
			}
			continue
		}
		seen[key] = p.Z
		minX, maxX, minY, maxY = min(minX, p.X), max(maxX, p.X), min(minY, p.Y), max(maxY, p.Y)
		peakZ = max(peakZ, math.Abs(p.Z))
		pointsIn = append(pointsIn, p)
	}
	n := len(pointsIn)
	if n < ncols || minX >= 0 || maxX <= 0 || !line && (minY >= 0 || maxY <= 0) {
		return invalid, false
	}
	xs, ys := max(-minX, maxX), max(-minY, maxY)
	if line {
		ys = 1
	}
	_, exp := math.Frexp(peakZ)
	anchor := math.Ldexp(pointsIn[0].Z, -exp)
	work := make([]float64, (ncols+1)*n)
	var cols [6][]float64
	for j := range ncols {
		cols[j] = work[j*n : (j+1)*n]
	}
	b := work[ncols*n:]
	for i, p := range pointsIn {
		x, y := p.X/xs, p.Y/ys
		cols[0][i], cols[1][i] = 1, x
		if line {
			cols[2][i] = .5 * x * x
		} else {
			cols[2][i], cols[3][i], cols[4][i], cols[5][i] = y, .5*x*x, x*y, .5*y*y
		}
		b[i] = math.Ldexp(p.Z, -exp) - anchor
	}
	co, ok := graphQuadraticQR(cols[:ncols], b)
	if !ok {
		return invalid, false
	}
	escale := func(v, a, b float64) float64 { return math.Ldexp(v/a/b, exp) }
	out := CurvatureResult{DX: escale(co[1], xs, 1), Count: n}
	if line {
		if out.DXX = escale(co[2], xs, xs); !finite(out.DX) || !finite(out.DXX) {
			return invalid, false
		}
		out.Maximum = out.DXX
		out.Minimum, out.Mean, out.Gaussian = math.NaN(), math.NaN(), math.NaN()
		return out, true
	}
	out.DY, out.DXX, out.DXY, out.DYY = escale(co[2], ys, 1), escale(co[3], xs, xs), escale(co[4], xs, ys), escale(co[5], ys, ys)
	for _, a := range []float64{out.DX, out.DY, out.DXX, out.DXY, out.DYY} {
		if !finite(a) {
			return invalid, false
		}
	}
	out.Mean = out.DXX*.5 + out.DYY*.5
	d := math.Hypot(out.DXX*.5-out.DYY*.5, out.DXY)
	out.Maximum, out.Minimum = out.Mean+d, out.Mean-d
	if !finite(out.Maximum) || !finite(out.Minimum) {
		return invalid, false
	}
	out.Gaussian = out.Maximum * out.Minimum
	if !finite(out.Gaussian) {
		out.Gaussian = math.NaN() // product is optional, the individual curvatures are finite
	}
	return out, true
}

// Re-orthogonalized modified Gram-Schmidt on normalized design columns avoids
// squaring the condition number of a sparse or irregular acquisition grid.
func graphQuadraticQR(cols [][]float64, b []float64) ([6]float64, bool) {
	var upper [6][6]float64
	var rhs [6]float64
	dot := func(a, b []float64) float64 {
		var r float64
		for i, v := range a {
			r += v * b[i]
		}
		return r
	}
	for j := range cols {
		x := cols[j]
		for range 2 {
			for i := 0; i < j; i++ {
				y := cols[i]
				k := dot(y, x)
				upper[i][j] += k
				for l, v := range y {
					x[l] -= k * v
				}
			}
		}
		norm := math.Sqrt(dot(x, x))
		if !finite(norm) || norm <= 4e-12*math.Sqrt(float64(len(b))) {
			return rhs, false
		}
		upper[j][j] = norm
		for i := range x {
			x[i] /= norm
		}
		rhs[j] = dot(x, b)
	}
	for i := len(cols) - 1; i >= 0; i-- {
		for j := i + 1; j < len(cols); j++ {
			rhs[i] -= upper[i][j] * rhs[j]
		}
		rhs[i] /= upper[i][i]
	}
	return rhs, true
}
