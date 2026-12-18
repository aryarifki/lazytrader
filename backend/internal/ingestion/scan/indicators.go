package scan

import "math"

// NaN mirrors pandas' missing marker so ports keep identical NaN behaviour.
var nan = math.NaN()

func isNaN(v float64) bool { return math.IsNaN(v) }

// clipf is numpy.clip: clips to lo then to hi, so lo > hi yields hi.
func clipf(v, lo, hi float64) float64 {
	if v < lo {
		v = lo
	}
	if v > hi {
		v = hi
	}
	return v
}

// shiftK returns x shifted right by k (leading values NaN), like Series.shift(k).
func shiftK(x []float64, k int) []float64 {
	out := make([]float64, len(x))
	for i := range out {
		if i-k >= 0 && i-k < len(x) {
			out[i] = x[i-k]
		} else {
			out[i] = nan
		}
	}
	return out
}

// rollingSum matches Series.rolling(w).sum(): NaN until w observations exist
// and NaN whenever any observation inside the window is NaN.
func rollingSum(x []float64, w int) []float64 {
	out := make([]float64, len(x))
	for i := range out {
		if i < w-1 {
			out[i] = nan
			continue
		}
		var s float64
		ok := true
		for _, v := range x[i-w+1 : i+1] {
			if isNaN(v) {
				ok = false
				break
			}
			s += v
		}
		if ok {
			out[i] = s
		} else {
			out[i] = nan
		}
	}
	return out
}

// rollingMean matches Series.rolling(w).mean().
func rollingMean(x []float64, w int) []float64 {
	sum := rollingSum(x, w)
	out := make([]float64, len(x))
	for i := range out {
		if isNaN(sum[i]) {
			out[i] = nan
		} else {
			out[i] = sum[i] / float64(w)
		}
	}
	return out
}

// ewmMean matches Series.ewm(alpha=a, min_periods=mp, adjust=False).mean().
// The recursion starts at the first non-NaN observation; NaN before mp
// observations are available.
func ewmMean(x []float64, alpha float64, minPeriods int) []float64 {
	out := make([]float64, len(x))
	var y float64
	seen := 0
	started := false
	for i, v := range x {
		if isNaN(v) {
			out[i] = nan
			continue
		}
		if !started {
			y = v
			started = true
		} else {
			y = (1-alpha)*y + alpha*v
		}
		seen++
		if seen < minPeriods {
			out[i] = nan
		} else {
			out[i] = y
		}
	}
	return out
}

// fillNa replaces NaN with v.
func fillNa(x []float64, v float64) []float64 {
	out := make([]float64, len(x))
	for i := range x {
		if isNaN(x[i]) {
			out[i] = v
		} else {
			out[i] = x[i]
		}
	}
	return out
}

// lastOr returns the final element or def when NaN/empty.
func lastOr(x []float64, def float64) float64 {
	if len(x) == 0 {
		return def
	}
	v := x[len(x)-1]
	if isNaN(v) {
		return def
	}
	return v
}

// last returns the final element (NaN when empty).
func last(x []float64) float64 {
	if len(x) == 0 {
		return nan
	}
	return x[len(x)-1]
}

// tailMax is Series.tail(k).max(); NaN when empty.
func tailMax(x []float64, k int) float64 {
	if len(x) == 0 {
		return nan
	}
	if k > len(x) {
		k = len(x)
	}
	m := x[len(x)-k]
	for _, v := range x[len(x)-k:] {
		if v > m {
			m = v
		}
	}
	return m
}

// tailMin is Series.tail(k).min().
func tailMin(x []float64, k int) float64 {
	if len(x) == 0 {
		return nan
	}
	if k > len(x) {
		k = len(x)
	}
	m := x[len(x)-k]
	for _, v := range x[len(x)-k:] {
		if v < m {
			m = v
		}
	}
	return m
}

// tailMean is Series.tail(k).mean().
func tailMean(x []float64, k int) float64 {
	if len(x) == 0 {
		return nan
	}
	if k > len(x) {
		k = len(x)
	}
	var s float64
	for _, v := range x[len(x)-k:] {
		s += v
	}
	return s / float64(k)
}

// maxOf is max(axis) skipping NaN like pandas.
func maxOf(vals ...float64) float64 {
	out := nan
	for _, v := range vals {
		if isNaN(v) {
			continue
		}
		if isNaN(out) || v > out {
			out = v
		}
	}
	return out
}

// CMF is scanner.cmf.
func CMF(h, l, c, v []float64, p int) []float64 {
	n := len(c)
	clv := make([]float64, n)
	cv := make([]float64, n)
	for i := 0; i < n; i++ {
		hl := h[i] - l[i]
		var raw float64
		if hl == 0 {
			raw = nan
		} else {
			raw = ((c[i] - l[i]) - (h[i] - c[i])) / hl
		}
		if isNaN(raw) {
			raw = 0
		}
		clv[i] = raw
		cv[i] = raw * v[i]
	}
	num := rollingSum(cv, p)
	den := rollingSum(v, p)
	out := make([]float64, n)
	for i := 0; i < n; i++ {
		if isNaN(num[i]) || isNaN(den[i]) || den[i] == 0 {
			out[i] = 0
		} else {
			out[i] = num[i] / den[i]
		}
	}
	return out
}

// OBV is scanner.obv.
func OBV(c, v []float64) []float64 {
	n := len(c)
	out := make([]float64, n)
	var acc float64
	for i := 0; i < n; i++ {
		var sign float64
		if i > 0 {
			switch {
			case c[i] > c[i-1]:
				sign = 1
			case c[i] < c[i-1]:
				sign = -1
			}
		}
		acc += sign * v[i]
		out[i] = acc
	}
	return out
}

// MFI is scanner.mfi with MFI_BUG_FIXED semantics (pure buying -> 100).
func MFI(h, l, c, v []float64, p int, bugFixed bool) []float64 {
	n := len(c)
	tp := make([]float64, n)
	mf := make([]float64, n)
	for i := 0; i < n; i++ {
		tp[i] = (h[i] + l[i] + c[i]) / 3
		mf[i] = tp[i] * v[i]
	}
	prev := shiftK(tp, 1)
	posIn := make([]float64, n)
	negIn := make([]float64, n)
	for i := 0; i < n; i++ {
		if i > 0 && tp[i] > prev[i] {
			posIn[i] = mf[i]
		}
		if i > 0 && tp[i] < prev[i] {
			negIn[i] = mf[i]
		}
	}
	pos := rollingSum(posIn, p)
	neg := rollingSum(negIn, p)
	out := make([]float64, n)
	for i := 0; i < n; i++ {
		if isNaN(pos[i]) || isNaN(neg[i]) {
			out[i] = 50
			continue
		}
		var res float64
		switch {
		case neg[i] == 0 && pos[i] > 0:
			if bugFixed {
				res = 100
			} else {
				res = 50
			}
		case neg[i] == 0:
			res = 50
		default:
			mfr := pos[i] / neg[i]
			res = 100 - (100 / (1 + mfr))
		}
		out[i] = res
	}
	return out
}

// ATR is scanner.atr (Wilder smoothing with rolling-mean fallback).
func ATR(h, l, c []float64, p int) []float64 {
	n := len(c)
	hl := make([]float64, n)
	tr := make([]float64, n)
	prev := shiftK(c, 1)
	for i := 0; i < n; i++ {
		hl[i] = h[i] - l[i]
		hc := nan
		lc := nan
		if i > 0 {
			hc = math.Abs(h[i] - prev[i])
			lc = math.Abs(l[i] - prev[i])
		}
		tr[i] = maxOf(hl[i], hc, lc)
	}
	ew := ewmMean(tr, 1.0/float64(p), p)
	fb := rollingMean(hl, p)
	out := make([]float64, n)
	for i := 0; i < n; i++ {
		switch {
		case !isNaN(ew[i]):
			out[i] = ew[i]
		case !isNaN(fb[i]):
			out[i] = fb[i]
		default:
			out[i] = 0
		}
	}
	return out
}

// RSI is scanner.rsi (Wilder smoothing).
func RSI(c []float64, p int) []float64 {
	n := len(c)
	gainIn := make([]float64, n)
	lossIn := make([]float64, n)
	// pandas s.diff() yields NaN at index 0; seed both series with NaN so
	// Wilder's ewm(adjust=False) starts from the first real delta like Python.
	if n > 0 {
		gainIn[0] = nan
		lossIn[0] = nan
	}
	for i := 1; i < n; i++ {
		d := c[i] - c[i-1]
		if d > 0 {
			gainIn[i] = d
		} else {
			lossIn[i] = -d
		}
	}
	alpha := 1.0 / float64(p)
	avgG := ewmMean(gainIn, alpha, p)
	avgL := ewmMean(lossIn, alpha, p)
	out := make([]float64, n)
	for i := 0; i < n; i++ {
		g, l := avgG[i], avgL[i]
		if isNaN(g) || isNaN(l) {
			out[i] = 50
			continue
		}
		var res float64
		switch {
		case l == 0 && g > 0:
			res = 100
		case g == 0 && l > 0:
			res = 0
		case l == 0:
			res = 50
		default:
			rs := g / l
			res = 100 - (100 / (1 + rs))
		}
		out[i] = res
	}
	return out
}

// percentile matches numpy.percentile(..., q) linear interpolation.
func percentile(sorted []float64, q float64) float64 {
	n := len(sorted)
	if n == 0 {
		return nan
	}
	if n == 1 {
		return sorted[0]
	}
	pos := (float64(n) - 1) * q / 100.0
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo < 0 {
		lo = 0
	}
	if hi >= n {
		hi = n - 1
	}
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo] + (sorted[hi]-sorted[lo])*frac
}
