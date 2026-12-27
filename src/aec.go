package main

// Dual-channel NLMS echo canceller using hw:0,1 ch6/ch7 speaker loopback refs.
type nlmsAEC struct {
	taps  int
	mu    float64
	wL    []float64
	wR    []float64
	histL []float64
	histR []float64
	extL  []float64
	extR  []float64
}

func newNLMSAEC(taps int, mu float64) *nlmsAEC {
	return &nlmsAEC{
		taps:  taps,
		mu:    mu,
		wL:    make([]float64, taps),
		wR:    make([]float64, taps),
		histL: make([]float64, taps-1),
		histR: make([]float64, taps-1),
	}
}

func (a *nlmsAEC) processBlock(mic, refL, refR []float64, dst []int16) []int16 {
	n := len(mic)
	if n == 0 {
		return dst
	}
	taps := a.taps
	need := taps - 1 + n
	if cap(a.extL) < need {
		a.extL = make([]float64, need)
		a.extR = make([]float64, need)
	} else {
		a.extL = a.extL[:need]
		a.extR = a.extR[:need]
	}
	copy(a.extL, a.histL)
	copy(a.extR, a.histR)
	copy(a.extL[taps-1:], refL[:n])
	copy(a.extR[taps-1:], refR[:n])

	wL, wR := a.wL, a.wR
	extL, extR := a.extL, a.extR

	norm := 0.0
	for k := 0; k < taps; k++ {
		x, y := extL[k], extR[k]
		norm += x*x + y*y
	}

	for i := 0; i < n; i++ {
		vL := extL[i : i+taps]
		vR := extR[i : i+taps]
		var yhat float64
		for k := 0; k < taps; k++ {
			yhat += wL[k]*vL[k] + wR[k]*vR[k]
		}
		e := mic[i] - yhat
		if e > 32767 {
			dst = append(dst, 32767)
		} else if e < -32768 {
			dst = append(dst, -32768)
		} else if e >= 0 {
			dst = append(dst, int16(e+0.5))
		} else {
			dst = append(dst, int16(e-0.5))
		}
		if norm > 1e-12 {
			g := a.mu * e / (norm + 1e-6)
			for k := 0; k < taps; k++ {
				wL[k] += g * vL[k]
				wR[k] += g * vR[k]
			}
		}
		if i+1 < n {
			norm += extL[i+taps]*extL[i+taps] - extL[i]*extL[i]
			norm += extR[i+taps]*extR[i+taps] - extR[i]*extR[i]
			if norm < 1e-12 {
				norm = 0
			}
		}
	}

	if taps > 1 {
		copy(a.histL, extL[n:n+taps-1])
		copy(a.histR, extR[n:n+taps-1])
	}
	return dst
}
