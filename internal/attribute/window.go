package attribute

import (
	"context"
	"fmt"
	"math"
)

// A scaled Euclidean norm avoids overflow on float64 amplitudes and does not
// lose small windows following an arbitrarily large sample to subtraction of
// two prefix sums. The count is independent of scale, so true zeros count.
type norm struct {
	load, sum float64
	abs       float64
	count     int
}

func normOf(t Trace, i int) norm {
	if !t.isValid(i) {
		return norm{}
	}
	v := math.Abs(t.Values[i])
	if v == 0 {
		return norm{count: 1}
	}
	return norm{load: v, sum: 1, abs: 1, count: 1}
}

func merge(a, b norm) norm {
	if b.load > a.load {
		a, b = b, a
	}
	a.count += b.count
	if a.load > 0 {
		r := b.load / a.load
		a.sum += b.sum * r * r
		a.abs += b.abs * r
	}
	return a
}

func (n norm) rms() float64 {
	// A norm per sample cannot exceed the largest valid absolute sample.
	// Guard the mathematical upper bound against harmless summation rounding.
	return n.load * math.Sqrt(math.Min(1, n.sum/float64(n.count)))
}

func (n norm) meanAbsolute() float64 {
	return n.load * math.Min(1, n.abs/float64(n.count))
}

func (n norm) statistic(kind Kind) float64 {
	switch kind {
	case MeanAbsolute:
		return n.meanAbsolute()
	case Energy:
		// Square the binary mantissa, not the potentially enormous sample
		// scale. This is E[x²] directly and avoids a sqrt/square round trip.
		f, e := math.Frexp(n.load)
		return math.Ldexp(f*f*math.Min(1, n.sum/float64(n.count)), 2*e)
	default:
		return n.rms()
	}
}

type normEntry struct {
	v, acc norm
}

type norms []normEntry

func (s norms) aggregate() norm {
	if len(s) == 0 {
		return norm{}
	}
	return s[len(s)-1].acc
}

func (s *norms) push(v norm) { *s = append(*s, normEntry{v, merge(s.aggregate(), v)}) }

// Two aggregate stacks give amortized O(1) window moves without subtracting
// large terms, including when an outlier leaves an otherwise quiet window.
type normQueue struct{ left, right norms }

func (q *normQueue) shift() {
	if len(q.left) == 0 {
		for i := len(q.right) - 1; i >= 0; i-- {
			q.left.push(q.right[i].v)
		}
		q.right = q.right[:0]
	}
	q.left = q.left[:len(q.left)-1]
}

func makeWindow(t Trace, lo, hi, count int, top, bottom float64) Window {
	w := Window{First: -1, Last: -1, Count: count, TopMS: math.NaN(), BottomMS: math.NaN(), RequestedTopMS: top, RequestedBottomMS: bottom}
	if lo >= 0 && hi >= lo && hi < len(t.Values) {
		w.First, w.Last, w.TopMS, w.BottomMS = lo, hi, t.TimeMS(lo), t.TimeMS(hi)
	}
	return w
}

func sliding(ctx context.Context, t Trace, p Params, first, last int) (Result, error) {
	r := newResult(last-first+1, true)
	if !t.Depth {
		n, err := SlidingSamples(p.WindowMS, t.IntervalUS)
		if err != nil {
			return Result{}, err
		}
		r.WindowSamples = n
	}
	next, head := -1, -1
	queue := normQueue{}
	for i := first; i <= last; i++ {
		if i&255 == 0 {
			if err := ctx.Err(); err != nil {
				return Result{}, err
			}
		}
		var lo, hi, nominal int
		var top, bottom float64
		if t.Depth {
			// A calibrated nonuniform clock uses a physical-duration interval,
			// not a fictitious constant time increment. Left inclusive/right
			// exclusive agrees with the even-sized regular time-window rule.
			top = t.TimeMS(i) - p.WindowMS/2
			bottom = t.TimeMS(i) + p.WindowMS/2
			lo, hi = quantizedGate(t, top, bottom)
			if hi >= lo && math.Abs(t.TimeMS(hi)-bottom) < 1e-9 && hi > i {
				hi--
			}
			nominal = hi - lo + 1
		} else {
			nominal = r.WindowSamples
			lo = i - nominal/2
			hi = lo + nominal - 1
			top, bottom = t.TimeMS(lo), t.TimeMS(hi)
			lo, hi = max(0, lo), min(len(t.Values)-1, hi)
		}
		if next < 0 {
			head, next = lo, lo
		}
		for head < lo && head < next {
			queue.shift()
			head++
		}
		if next < lo { // gaps in a nonuniform clock can advance both endpoints
			head, next = lo, lo
		}
		for next <= hi {
			queue.right.push(normOf(t, next))
			next++
		}
		s := merge(queue.left.aggregate(), queue.right.aggregate())
		o := i - first
		r.Windows[o] = makeWindow(t, lo, hi, s.count, top, bottom)
		if t.isValid(i) && s.count >= atLeast(p.MinValid, nominal) {
			v := s.statistic(p.Kind)
			if !finite(v) {
				return Result{}, fmt.Errorf("第 %d 个样点的窗属性超出有限浮点数范围", i+1)
			}
			r.Values[o], r.Valid[o] = v, true
		}
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	return r, nil
}

func gated(ctx context.Context, t Trace, p Params, gate Gate) (Result, error) {
	r := newResult(1, true)
	if !gate.HasTop || (p.Mode == Between && !gate.HasBottom) {
		return r, nil
	}
	top, bottom := gate.TopMS, gate.BottomMS
	if p.Mode == Along {
		top, bottom = gate.TopMS+p.TopOffsetMS, gate.TopMS+p.BottomOffsetMS
	}
	r.Windows[0] = makeWindow(t, -1, -1, 0, top, bottom)
	// Do not quietly crop a geological gate: two traces must represent the
	// same explicit or layer-relative interval. Missing edges can be visualized
	// with the requested metadata but cannot produce a statistical result.
	const eps = 1e-9
	if !finite(top) || !finite(bottom) || top > bottom || (p.Mode == Between && top == bottom) ||
		top < t.TimeMS(0)-eps || bottom > t.TimeMS(len(t.Values)-1)+eps {
		return r, nil
	}
	lo, hi := quantizedGate(t, top, bottom)
	if lo > hi {
		return r, nil
	}
	s := norm{}
	minimum, maximum := math.Inf(1), math.Inf(-1)
	for i := lo; i <= hi; i++ {
		if i&255 == 0 {
			if err := ctx.Err(); err != nil {
				return Result{}, err
			}
		}
		x := normOf(t, i)
		if x.count != 0 {
			s = merge(s, x)
			minimum = math.Min(minimum, t.Values[i])
			maximum = math.Max(maximum, t.Values[i])
		}
	}
	r.Windows[0] = makeWindow(t, lo, hi, s.count, top, bottom)
	if s.count >= atLeast(p.MinValid, hi-lo+1) {
		r.Valid[0] = true
		switch p.Kind {
		case RMS, MeanAbsolute, Energy:
			r.Values[0] = s.statistic(p.Kind)
			if !finite(r.Values[0]) {
				return Result{}, fmt.Errorf("层位窗属性超出有限浮点数范围")
			}
		case Maximum:
			r.Values[0] = maximum
		case Minimum:
			r.Values[0] = minimum
		}
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	return r, nil
}
