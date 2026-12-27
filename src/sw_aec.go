package main

import (
	"math"
	"sync"
)

// refRingBuffer stores the most recent 16kHz mono playback samples as an
// exact software echo reference (works even when hardware loopback is absent).
type refRingBuffer struct {
	mu      sync.Mutex
	buf     []float64
	pos     int
	written uint64
}

func newRefRingBuffer(size int) *refRingBuffer {
	return &refRingBuffer{buf: make([]float64, size)}
}

func (r *refRingBuffer) reset() {
	r.mu.Lock()
	for i := range r.buf {
		r.buf[i] = 0
	}
	r.pos = 0
	r.written = 0
	r.mu.Unlock()
}

// pushStereoResampled writes a 16kHz mono copy of stereo PCM played at `rate`.
func (r *refRingBuffer) pushStereoResampled(pcm []int16, rate uint32) {
	if len(pcm) < 2 || rate == 0 {
		return
	}
	inFrames := len(pcm) / 2
	outFrames := int(uint64(inFrames) * 16000 / uint64(rate))
	if outFrames <= 0 {
		return
	}
	step := float64(rate) / 16000.0
	r.mu.Lock()
	n := len(r.buf)
	for i := 0; i < outFrames; i++ {
		idx := int(float64(i) * step)
		if idx >= inFrames {
			idx = inFrames - 1
		}
		m := (float64(pcm[idx*2]) + float64(pcm[idx*2+1])) * 0.5
		r.buf[r.pos] = m
		r.pos++
		if r.pos >= n {
			r.pos = 0
		}
		r.written++
	}
	r.mu.Unlock()
}

// snapshotRecent copies the last `count` samples in chronological order into dst.
func (r *refRingBuffer) snapshotRecent(dst []float64, count int) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	avail := int(r.written)
	if avail > len(r.buf) {
		avail = len(r.buf)
	}
	if count > avail {
		count = avail
	}
	if cap(dst) < count {
		return 0
	}
	n := len(r.buf)
	start := r.pos - count
	if start < 0 {
		start += n
	}
	for i := 0; i < count; i++ {
		idx := start + i
		if idx >= n {
			idx -= n
		}
		dst[i] = r.buf[idx]
	}
	return count
}

// estimateLag finds the lag (in 16kHz samples, searching 0..maxLag) where `ref`
// (recent history, length >= len(mic)+maxLag) best correlates with `mic`.
func estimateLag(mic, ref []float64, maxLag int) (bestLag int, bestCorr float64) {
	nm := len(mic)
	nr := len(ref)
	if nm < 320 || nr < nm+16 {
		return 0, 0
	}
	if maxLag > nr-nm {
		maxLag = nr - nm
	}
	var micE float64
	for i := 0; i < nm; i += 2 {
		micE += mic[i] * mic[i]
	}
	if micE < 1e4 {
		return 0, 0
	}
	// Coarse search every 4 samples
	step := 4
	for lag := 0; lag <= maxLag; lag += step {
		start := nr - nm - lag
		var dot, refE float64
		for i := 0; i < nm; i += 2 {
			rv := ref[start+i]
			dot += mic[i] * rv
			refE += rv * rv
		}
		if refE < 1e4 {
			continue
		}
		c := math.Abs(dot) / math.Sqrt(micE*refE)
		if c > bestCorr {
			bestCorr = c
			bestLag = lag
		}
	}
	// Fine search around bestLag
	lo := bestLag - step
	if lo < 0 {
		lo = 0
	}
	hi := bestLag + step
	if hi > maxLag {
		hi = maxLag
	}
	for lag := lo; lag <= hi; lag++ {
		start := nr - nm - lag
		var dot, refE float64
		for i := 0; i < nm; i++ {
			rv := ref[start+i]
			dot += mic[i] * rv
			refE += rv * rv
		}
		if refE < 1e4 {
			continue
		}
		c := math.Abs(dot) / math.Sqrt(micE*refE)
		if c > bestCorr {
			bestCorr = c
			bestLag = lag
		}
	}
	return bestLag, bestCorr
}

// singleNLMS cancels acoustic echo using an aligned single-channel playback reference.
type singleNLMS struct {
	taps int
	mu   float64
	w    []float64
	hist []float64
	ext  []float64
}

func newSingleNLMS(taps int, mu float64) *singleNLMS {
	return &singleNLMS{
		taps: taps,
		mu:   mu,
		w:    make([]float64, taps),
		hist: make([]float64, taps-1),
	}
}

func (a *singleNLMS) reset() {
	for i := range a.w {
		a.w[i] = 0
	}
	for i := range a.hist {
		a.hist[i] = 0
	}
}

// process cancels echo from mic using ref (same length n) and returns cleaned int16 samples.
// Uses double-talk protection: skips weight updates when output error is much larger than
// expected residual echo (e.g., user speaking right over the loudspeaker).
func (a *singleNLMS) process(mic, ref []float64, dst []int16) []int16 {
	n := len(mic)
	if n == 0 || len(ref) < n {
		return dst[:0]
	}
	taps := a.taps
	need := taps - 1 + n
	if cap(a.ext) < need {
		a.ext = make([]float64, need)
	} else {
		a.ext = a.ext[:need]
	}
	copy(a.ext, a.hist)
	copy(a.ext[taps-1:], ref[:n])
	if cap(dst) < n {
		dst = make([]int16, n)
	} else {
		dst = dst[:n]
	}

	w := a.w
	ext := a.ext
	norm := 0.0
	for k := 0; k < taps; k++ {
		x := ext[k]
		norm += x * x
	}
	for i := 0; i < n; i++ {
		v := ext[i : i+taps]
		var yhat float64
		for k := 0; k < taps; k++ {
			yhat += w[k] * v[k]
		}
		e := mic[i] - yhat
		if e > 32767 {
			dst[i] = 32767
		} else if e < -32768 {
			dst[i] = -32768
		} else {
			dst[i] = int16(e)
		}
		// Only adapt when reference has energy and error isn't pure double-talk spike
		if norm > 1e5 && math.Abs(e) < math.Abs(yhat)*2.5+4000 {
			g := a.mu * e / (norm + 1e4)
			for k := 0; k < taps; k++ {
				w[k] += g * v[k]
			}
		}
		if i+1 < n {
			norm += ext[i+taps]*ext[i+taps] - ext[i]*ext[i]
			if norm < 1e-6 {
				norm = 0
			}
		}
	}
	if taps > 1 {
		copy(a.hist, ext[n:n+taps-1])
	}
	return dst
}

// estimateEnvLag aligns playback reference to microphone using 10ms RMS envelopes.
// Completely immune to acoustic phase shifts, bass-port coloration, and sub-frame jitter.
func estimateEnvLag(micEnv, refEnv []float64, maxLag int) (bestLag int, bestCorr float64) {
	nm := len(micEnv)
	nr := len(refEnv)
	if nm < 20 || nr < nm+4 {
		return 0, 0
	}
	if maxLag > nr-nm {
		maxLag = nr - nm
	}
	var mMean float64
	for _, v := range micEnv {
		mMean += v
	}
	mMean /= float64(nm)
	var mVar float64
	for _, v := range micEnv {
		d := v - mMean
		mVar += d * d
	}
	if mVar < 1e-6 {
		return 0, 0
	}
	for lag := 0; lag <= maxLag; lag++ {
		start := nr - nm - lag
		var rMean float64
		for i := 0; i < nm; i++ {
			rMean += refEnv[start+i]
		}
		rMean /= float64(nm)
		var dot, rVar float64
		for i := 0; i < nm; i++ {
			md := micEnv[i] - mMean
			rd := refEnv[start+i] - rMean
			dot += md * rd
			rVar += rd * rd
		}
		if rVar < 1e-6 {
			continue
		}
		c := dot / math.Sqrt(mVar*rVar)
		if c > bestCorr {
			bestCorr = c
			bestLag = lag
		}
	}
	return bestLag, bestCorr
}

// melEchoSuppressor performs adaptive per-band power-domain spectral echo suppression
// in the 26-band Mel filterbank domain (phase-invariant & jitter-tolerant).
type melEchoSuppressor struct {
	gain   [wakeNMel]float64
	num    [wakeNMel]float64
	den    [wakeNMel]float64
	alpha  float64
	floor  float64
	frames int
}

func newMelEchoSuppressor() *melEchoSuppressor {
	return &melEchoSuppressor{alpha: 1.0, floor: 0.08}
}

func (s *melEchoSuppressor) reset() {
	for m := 0; m < wakeNMel; m++ {
		s.gain[m] = 0
		s.num[m] = 0
		s.den[m] = 0
	}
	s.frames = 0
}

// apply updates per-band echo gain (during single-talk frames) and writes suppressed Mel power to out.
func (s *melEchoSuppressor) apply(micMel, refMel []float64, out []float64) []float64 {
	if cap(out) < wakeNMel {
		out = make([]float64, wakeNMel)
	} else {
		out = out[:wakeNMel]
	}
	var sumMic, sumEst float64
	for m := 0; m < wakeNMel; m++ {
		sumMic += micMel[m]
		sumEst += s.gain[m] * refMel[m]
	}
	freeze := s.frames > 30 && sumEst > 1e6 && sumMic > sumEst*3.0

	const decay = 0.992
	for m := 0; m < wakeNMel; m++ {
		mm := micMel[m]
		rm := refMel[m]
		if !freeze && rm > 1e4 {
			s.num[m] = s.num[m]*decay + mm*rm
			s.den[m] = s.den[m]*decay + rm*rm
			if s.den[m] > 1e6 {
				g := s.num[m] / s.den[m]
				if g < 0 {
					g = 0
				} else if g > 20.0 {
					g = 20.0
				}
				s.gain[m] = g
			}
		}
		clean := mm - s.alpha*s.gain[m]*rm
		minFloor := s.floor * mm
		if clean < minFloor {
			clean = minFloor
		}
		out[m] = clean
	}
	s.frames++
	return out
}
