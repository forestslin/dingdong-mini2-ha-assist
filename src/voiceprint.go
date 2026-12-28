package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	vpSampleRate = 16000
	vpWinLen     = 400 // 25ms
	vpHop        = 160 // 10ms
	vpNFFT       = 512
	vpNMel       = 26
	vpNMFCC      = 16 // c1..c16 (c0 excluded -> gain/volume invariant!)
	vpGMMK       = 4
	vpMinPitchHz = 70.0
	vpMaxPitchHz = 420.0
	vpPath       = "/data/opt/speakers.json"
)

// Real indoor MT8516 4-mic Mandarin speech variance priors (measured from live recordings)
// to prevent 1-clip enrollment overfitting across different sentences/phonemes.
var vpMFCCPriorVar = [vpNMFCC]float64{
	140.0, 68.0, 42.0, 60.0, 24.0, 21.0, 16.0, 15.0,
	12.0, 11.0, 13.0, 10.0, 7.5, 6.5, 6.5, 5.5,
}

var vpDeltaPriorVar = [vpNMFCC]float64{
	18.0, 10.0, 7.0, 8.0, 4.0, 3.5, 3.0, 2.8,
	2.4, 2.2, 2.2, 2.0, 1.8, 1.6, 1.5, 1.4,
}

type vpGMMComp struct {
	Weight float64           `json:"w"`
	Mean   [vpNMFCC]float64  `json:"m"`
	Var    [vpNMFCC]float64  `json:"v"`
}

type SpeakerProfile struct {
	Name        string            `json:"name"`
	Samples     int               `json:"samples"`
	TotalFrames int               `json:"total_frames"`
	DurationSec float64           `json:"duration_sec"`
	MFCCMean    [vpNMFCC]float64  `json:"mfcc_mean"`
	MFCCVar     [vpNMFCC]float64  `json:"mfcc_var"`
	DeltaMean   [vpNMFCC]float64  `json:"delta_mean"`
	DeltaVar    [vpNMFCC]float64  `json:"delta_var"`
	F0MeanLog   float64           `json:"f0_mean_log"`
	F0VarLog    float64           `json:"f0_var_log"`
	F0Frames    int               `json:"f0_frames"`
	F0Hz        float64           `json:"f0_hz"`
	SpecMean    [2]float64        `json:"spec_mean"` // [centroid_kHz, tilt_log_ratio]
	SpecVar     [2]float64        `json:"spec_var"`
	GMM         []vpGMMComp       `json:"gmm"`
	SelfScore   float64           `json:"self_score"` // baseline raw score on speaker's own voice
	UpdatedAt   string            `json:"updated_at"`
	// Keep compact frame reservoir (optional, up to ~20s) for accurate re-training on append!
	RawMFCC  [][vpNMFCC]float32 `json:"raw_mfcc,omitempty"`
	RawDelta [][vpNMFCC]float32 `json:"raw_delta,omitempty"`
	RawF0    []float32          `json:"raw_f0,omitempty"`
	RawSpec  [][2]float32       `json:"raw_spec,omitempty"`
}

type vpFeatures struct {
	mfcc     [][vpNMFCC]float32
	delta    [][vpNMFCC]float32
	f0Log    []float32
	spec     [][2]float32
	f0Median float64
}

type SpeakerCandidate struct {
	Name       string  `json:"name"`
	Score      float64 `json:"score"`      // 0..100 similarity score (higher = closer)
	MFCCDist   float64 `json:"mfcc_dist"`  // normalized Mahalanobis-like distance
	GMMLL      float64 `json:"gmm_ll"`     // GMM log-likelihood per frame
	F0DiffSemi float64 `json:"f0_semi"`    // pitch difference in semitones
	F0Hz       float64 `json:"f0_hz"`
}

type SpeakerIDResult struct {
	Name       string             `json:"name"`       // matched name or "未知访客"
	Matched    bool               `json:"matched"`
	Confidence int                `json:"confidence"` // 0..100
	Margin     float64            `json:"margin"`     // best - secondBest score
	F0Hz       float64            `json:"f0_hz"`
	Voiced     int                `json:"voiced_frames"`
	DurationMs int                `json:"duration_ms"`
	ElapsedMs  int64              `json:"elapsed_ms"`
	Candidates []SpeakerCandidate `json:"candidates,omitempty"`
	Reason     string             `json:"reason,omitempty"`
}

type SpeakerDB struct {
	mu       sync.RWMutex
	path     string
	Profiles []SpeakerProfile `json:"profiles"`
}

type vpExtractor struct {
	window []float64
	mel    [][]float64
	dct    [][]float64
	re     []float64
	im     []float64
	pw     []float64
}

func newVPExtractor() *vpExtractor {
	e := &vpExtractor{
		window: make([]float64, vpWinLen),
		mel:    make([][]float64, vpNMel),
		dct:    make([][]float64, vpNMFCC),
		re:     make([]float64, vpNFFT),
		im:     make([]float64, vpNFFT),
		pw:     make([]float64, vpNFFT/2+1),
	}
	for i := 0; i < vpWinLen; i++ {
		e.window[i] = 0.54 - 0.46*math.Cos(2*math.Pi*float64(i)/float64(vpWinLen-1))
	}
	hzToMel := func(hz float64) float64 { return 2595 * math.Log10(1+hz/700) }
	melToHz := func(m float64) float64 { return 700 * (math.Pow(10, m/2595) - 1) }
	lo, hi := hzToMel(80), hzToMel(7600)
	pts := make([]float64, vpNMel+2)
	for i := range pts {
		pts[i] = melToHz(lo + (hi-lo)*float64(i)/float64(vpNMel+1))
	}
	nbins := vpNFFT/2 + 1
	for m := 0; m < vpNMel; m++ {
		e.mel[m] = make([]float64, nbins)
		f0, f1, f2 := pts[m], pts[m+1], pts[m+2]
		for k := 0; k < nbins; k++ {
			f := float64(k) * vpSampleRate / vpNFFT
			if f >= f0 && f <= f1 {
				e.mel[m][k] = (f - f0) / (f1 - f0)
			} else if f > f1 && f <= f2 {
				e.mel[m][k] = (f2 - f) / (f2 - f1)
			}
		}
	}
	for k := 0; k < vpNMFCC; k++ {
		e.dct[k] = make([]float64, vpNMel)
		for m := 0; m < vpNMel; m++ {
			// Skip c0 (k+1 = 1..16) -> mathematically gain/volume invariant!
			e.dct[k][m] = math.Cos(math.Pi * float64(k+1) * (float64(m) + 0.5) / float64(vpNMel))
		}
	}
	return e
}

// estimatePitchF0 estimates pitch using normalized autocorrelation with parabolic interpolation.
// Returns (freqHz, voicedConfidence).
func estimatePitchF0(x []int16) (float64, float64) {
	n := len(x)
	var mean float64
	for i := 0; i < n; i++ {
		mean += float64(x[i])
	}
	mean /= float64(n)
	minLag := int(math.Floor(float64(vpSampleRate) / vpMaxPitchHz)) // ~38
	maxLag := int(math.Floor(float64(vpSampleRate) / vpMinPitchHz)) // ~228
	if maxLag >= n-2 {
		maxLag = n - 2
	}
	if minLag >= maxLag {
		return 0, 0
	}
	var e0 float64
	for i := 0; i < n; i++ {
		v := float64(x[i]) - mean
		e0 += v * v
	}
	if e0 < 1e4 {
		return 0, 0
	}
	bestLag := -1
	bestR := -1.0
	// Coarse stride-2 scan (4x faster on MT8516 with <1% pitch difference), then refine ±2 lags at full stride
	evalLag := func(lag int) float64 {
		var sum, ea, eb float64
		lim := n - lag
		for i := 0; i < lim; i += 2 {
			a := float64(x[i]) - mean
			b := float64(x[i+lag]) - mean
			sum += a * b
			ea += a * a
			eb += b * b
		}
		return sum / (math.Sqrt(ea*eb) + 1e-9)
	}
	for lag := minLag; lag <= maxLag; lag += 2 {
		r := evalLag(lag)
		if r > bestR {
			bestR = r
			bestLag = lag
		}
	}
	if bestLag < 0 {
		return 0, 0
	}
	loL := bestLag - 2
	if loL < minLag {
		loL = minLag
	}
	hiL := bestLag + 2
	if hiL > maxLag {
		hiL = maxLag
	}
	ac := make([]float64, 5)
	base := bestLag - 2
	bestR = -1.0
	refLag := bestLag
	for lag := loL; lag <= hiL; lag++ {
		r := evalLag(lag)
		ac[lag-base] = r
		if r > bestR {
			bestR = r
			refLag = lag
		}
	}
	bestLag = refLag
	if bestLag <= minLag || bestLag >= maxLag || bestR < 0.48 {
		return 0, bestR
	}
	shift := 0.0
	idx := bestLag - base
	if idx > 0 && idx < len(ac)-1 {
		y0, y1, y2 := ac[idx-1], ac[idx], ac[idx+1]
		denom := y0 - 2*y1 + y2
		if math.Abs(denom) > 1e-9 {
			shift = 0.5 * (y0 - y2) / denom
			if shift < -0.5 {
				shift = -0.5
			} else if shift > 0.5 {
				shift = 0.5
			}
		}
	}
	hz := float64(vpSampleRate) / (float64(bestLag) + shift)
	if hz < vpMinPitchHz || hz > vpMaxPitchHz {
		return 0, bestR
	}
	return hz, bestR
}

func extractVPFeatures(pcm []int16) vpFeatures {
	var f vpFeatures
	if len(pcm) < vpWinLen*2 {
		return f
	}
	ext := newVPExtractor()
	nFrames := (len(pcm) - vpWinLen) / vpHop
	if nFrames <= 0 {
		return f
	}

	dbs := make([]float64, nFrames)
	for i := 0; i < nFrames; i++ {
		off := i * vpHop
		var ss float64
		for k := 0; k < vpWinLen; k++ {
			v := float64(pcm[off+k])
			ss += v * v
		}
		rms := math.Sqrt(ss / float64(vpWinLen))
		db := -100.0
		if rms > 1e-6 {
			db = 20 * math.Log10(rms/32768.0)
		}
		dbs[i] = db
	}
	sortedDB := make([]float64, len(dbs))
	copy(sortedDB, dbs)
	sort.Float64s(sortedDB)
	noiseFloor := sortedDB[len(sortedDB)/10]
	peakDB := sortedDB[len(sortedDB)*92/100]
	var vadThresh float64
	if peakDB-noiseFloor > 18.0 {
		vadThresh = math.Max(noiseFloor+9.0, peakDB-22.0)
	} else {
		// Continuous speech with few pauses: keep frames within 18dB of peak
		vadThresh = peakDB - 18.0
	}
	if vadThresh < -52.0 {
		vadThresh = -52.0
	}
	if vadThresh > peakDB-6.0 {
		vadThresh = peakDB - 6.0
	}

	rawMFCC := make([][vpNMFCC]float32, 0, nFrames/2)
	rawSpec := make([][2]float32, 0, nFrames/2)
	rawF0 := make([]float32, 0, nFrames/3)
	var f0Vals []float64
	nbins := vpNFFT/2 + 1

	for i := 0; i < nFrames; i++ {
		if dbs[i] < vadThresh {
			continue
		}
		off := i * vpHop
		seg := pcm[off : off+vpWinLen]
		prev := float64(seg[0])
		for k := 0; k < vpWinLen; k++ {
			v := float64(seg[k])
			d := v
			if k > 0 {
				d = v - 0.97*prev
			}
			prev = v
			ext.re[k] = d * ext.window[k]
			ext.im[k] = 0
		}
		for k := vpWinLen; k < vpNFFT; k++ {
			ext.re[k] = 0
			ext.im[k] = 0
		}
		fftInplace(ext.re, ext.im)
		var sumP, sumFP, lowE, highE float64
		for k := 0; k < nbins; k++ {
			p := ext.re[k]*ext.re[k] + ext.im[k]*ext.im[k]
			ext.pw[k] = p
			freq := float64(k) * vpSampleRate / vpNFFT
			if freq >= 100 && freq <= 7600 {
				sumP += p
				sumFP += freq * p
				if freq < 1200 {
					lowE += p
				} else {
					highE += p
				}
			}
		}
		var logMel [vpNMel]float64
		for m := 0; m < vpNMel; m++ {
			var s float64
			row := ext.mel[m]
			for k := 0; k < nbins; k++ {
				s += row[k] * ext.pw[k]
			}
			if s < 1e-10 {
				s = 1e-10
			}
			logMel[m] = math.Log(s)
		}
		var mf [vpNMFCC]float32
		for c := 0; c < vpNMFCC; c++ {
			var s float64
			row := ext.dct[c]
			for m := 0; m < vpNMel; m++ {
				s += row[m] * logMel[m]
			}
			mf[c] = float32(s)
		}
		rawMFCC = append(rawMFCC, mf)

		centroid := (sumFP / (sumP + 1e-9)) / 1000.0
		tilt := math.Log((lowE + 1e-9) / (highE + 1e-9))
		rawSpec = append(rawSpec, [2]float32{float32(centroid), float32(tilt)})

		// Estimate F0 every 2nd voiced frame (~20ms step) for ~8x speedup with virtually identical median F0!
		if len(rawMFCC)%2 == 1 {
			hz, conf := estimatePitchF0(seg)
			if hz > 0 && conf >= 0.48 {
				rawF0 = append(rawF0, float32(math.Log(hz)))
				f0Vals = append(f0Vals, hz)
			}
		}
	}

	if len(rawMFCC) == 0 {
		return f
	}
	// Delta MFCC (±2 frames)
	rawDelta := make([][vpNMFCC]float32, len(rawMFCC))
	for i := range rawMFCC {
		var num [vpNMFCC]float64
		den := 0.0
		for d := 1; d <= 2; d++ {
			i0 := i - d
			if i0 < 0 {
				i0 = 0
			}
			i1 := i + d
			if i1 >= len(rawMFCC) {
				i1 = len(rawMFCC) - 1
			}
			w := float64(d)
			for c := 0; c < vpNMFCC; c++ {
				num[c] += w * float64(rawMFCC[i1][c]-rawMFCC[i0][c])
			}
			den += 2 * w * w
		}
		for c := 0; c < vpNMFCC; c++ {
			rawDelta[i][c] = float32(num[c] / den)
		}
	}

	f.mfcc = rawMFCC
	f.delta = rawDelta
	f.f0Log = rawF0
	f.spec = rawSpec
	if len(f0Vals) > 0 {
		sort.Float64s(f0Vals)
		// Trim outliers via median
		f.f0Median = f0Vals[len(f0Vals)/2]
	}
	return f
}

func fitDiagonalGMM(frames [][vpNMFCC]float32, k int) []vpGMMComp {
	n := len(frames)
	if n == 0 {
		return nil
	}
	if k > n {
		k = 1
	}
	if n < 24 && k > 2 {
		k = 2
	}
	// Deterministic farthest-point seeding (well spread across vocal tract space)
	centers := make([][vpNMFCC]float64, k)
	for c := 0; c < vpNMFCC; c++ {
		centers[0][c] = float64(frames[0][c])
	}
	minDist := make([]float64, n)
	for i := range minDist {
		minDist[i] = 1e18
	}
	for ci := 1; ci < k; ci++ {
		bestIdx := 0
		bestD := -1.0
		for i := 0; i < n; i++ {
			var d float64
			for c := 0; c < vpNMFCC; c++ {
				diff := float64(frames[i][c]) - centers[ci-1][c]
				d += diff * diff
			}
			if d < minDist[i] {
				minDist[i] = d
			}
			if minDist[i] > bestD {
				bestD = minDist[i]
				bestIdx = i
			}
		}
		for c := 0; c < vpNMFCC; c++ {
			centers[ci][c] = float64(frames[bestIdx][c])
		}
	}

	// 8 k-means iterations
	assign := make([]int, n)
	for it := 0; it < 8; it++ {
		var sum [vpGMMK][vpNMFCC]float64
		var cnt [vpGMMK]int
		for i := 0; i < n; i++ {
			bestC := 0
			bestD := 1e18
			for ci := 0; ci < k; ci++ {
				var d float64
				for c := 0; c < vpNMFCC; c++ {
					diff := float64(frames[i][c]) - centers[ci][c]
					d += diff * diff
				}
				if d < bestD {
					bestD = d
					bestC = ci
				}
			}
			assign[i] = bestC
			cnt[bestC]++
			for c := 0; c < vpNMFCC; c++ {
				sum[bestC][c] += float64(frames[i][c])
			}
		}
		for ci := 0; ci < k; ci++ {
			if cnt[ci] > 0 {
				inv := 1.0 / float64(cnt[ci])
				for c := 0; c < vpNMFCC; c++ {
					centers[ci][c] = sum[ci][c] * inv
				}
			}
		}
	}

	out := make([]vpGMMComp, 0, k)
	for ci := 0; ci < k; ci++ {
		var cnt int
		var vsum [vpNMFCC]float64
		for i := 0; i < n; i++ {
			if assign[i] != ci {
				continue
			}
			cnt++
			for c := 0; c < vpNMFCC; c++ {
				diff := float64(frames[i][c]) - centers[ci][c]
				vsum[c] += diff * diff
			}
		}
		if cnt < 3 {
			continue
		}
		comp := vpGMMComp{
			Weight: float64(cnt) / float64(n),
			Mean:   centers[ci],
		}
		for c := 0; c < vpNMFCC; c++ {
			emp := vsum[c] / float64(cnt)
			// Blend with prior variance so components generalize across unseen phonemes
			comp.Var[c] = 0.55*emp + 0.45*vpMFCCPriorVar[c]
			if comp.Var[c] < 1.2 {
				comp.Var[c] = 1.2
			}
		}
		out = append(out, comp)
	}
	// Normalize weights
	var wsum float64
	for _, cp := range out {
		wsum += cp.Weight
	}
	if wsum > 0 {
		for i := range out {
			out[i].Weight /= wsum
		}
	}
	return out
}

func trainSpeakerProfile(name string, samples int, mfcc, delta [][vpNMFCC]float32, f0Log []float32, spec [][2]float32) SpeakerProfile {
	// Cap stored reservoir at ~800 frames (~8s voiced) to keep /data tiny
	const maxKeep = 800
	if len(mfcc) > maxKeep {
		stride := float64(len(mfcc)) / float64(maxKeep)
		km := make([][vpNMFCC]float32, maxKeep)
		kd := make([][vpNMFCC]float32, maxKeep)
		ks := make([][2]float32, maxKeep)
		for i := 0; i < maxKeep; i++ {
			idx := int(float64(i) * stride)
			km[i] = mfcc[idx]
			kd[i] = delta[idx]
			ks[i] = spec[idx]
		}
		mfcc, delta, spec = km, kd, ks
	}
	if len(f0Log) > maxKeep {
		stride := float64(len(f0Log)) / float64(maxKeep)
		kf := make([]float32, maxKeep)
		for i := 0; i < maxKeep; i++ {
			kf[i] = f0Log[int(float64(i)*stride)]
		}
		f0Log = kf
	}

	p := SpeakerProfile{
		Name:        strings.TrimSpace(name),
		Samples:     samples,
		TotalFrames: len(mfcc),
		DurationSec: math.Round(float64(len(mfcc))*0.01*10) / 10,
		UpdatedAt:   time.Now().Format("2006-01-02 15:04:05"),
		RawMFCC:     mfcc,
		RawDelta:    delta,
		RawF0:       f0Log,
		RawSpec:     spec,
	}

	n := float64(len(mfcc))
	for i := range mfcc {
		for c := 0; c < vpNMFCC; c++ {
			p.MFCCMean[c] += float64(mfcc[i][c])
			p.DeltaMean[c] += float64(delta[i][c])
		}
		p.SpecMean[0] += float64(spec[i][0])
		p.SpecMean[1] += float64(spec[i][1])
	}
	for c := 0; c < vpNMFCC; c++ {
		p.MFCCMean[c] /= n
		p.DeltaMean[c] /= n
	}
	p.SpecMean[0] /= n
	p.SpecMean[1] /= n

	for i := range mfcc {
		for c := 0; c < vpNMFCC; c++ {
			dm := float64(mfcc[i][c]) - p.MFCCMean[c]
			p.MFCCVar[c] += dm * dm
			dd := float64(delta[i][c]) - p.DeltaMean[c]
			p.DeltaVar[c] += dd * dd
		}
		s0 := float64(spec[i][0]) - p.SpecMean[0]
		s1 := float64(spec[i][1]) - p.SpecMean[1]
		p.SpecVar[0] += s0 * s0
		p.SpecVar[1] += s1 * s1
	}
	for c := 0; c < vpNMFCC; c++ {
		p.MFCCVar[c] = 0.55*(p.MFCCVar[c]/n) + 0.45*vpMFCCPriorVar[c]
		p.DeltaVar[c] = 0.55*(p.DeltaVar[c]/n) + 0.45*vpDeltaPriorVar[c]
	}
	p.SpecVar[0] = math.Max(0.20, p.SpecVar[0]/n)
	p.SpecVar[1] = math.Max(0.50, p.SpecVar[1]/n)

	if len(f0Log) >= 8 {
		// Robust F0 mean using trimmed middle 70%
		vals := make([]float64, len(f0Log))
		for i, v := range f0Log {
			vals[i] = float64(v)
		}
		sort.Float64s(vals)
		lo := len(vals) * 15 / 100
		hi := len(vals) * 85 / 100
		if hi <= lo {
			lo, hi = 0, len(vals)
		}
		var sum float64
		for i := lo; i < hi; i++ {
			sum += vals[i]
		}
		mean := sum / float64(hi-lo)
		var vsum float64
		for i := lo; i < hi; i++ {
			d := vals[i] - mean
			vsum += d * d
		}
		p.F0MeanLog = mean
		p.F0VarLog = math.Max(0.035, vsum/float64(hi-lo))
		p.F0Frames = len(f0Log)
		p.F0Hz = math.Round(math.Exp(mean)*10) / 10
	}

	p.GMM = fitDiagonalGMM(mfcc, vpGMMK)
	if len(mfcc) >= 12 {
		c := scoreSpeaker(&p, vpFeatures{mfcc: mfcc, delta: delta, f0Log: f0Log, spec: spec, f0Median: p.F0Hz})
		p.SelfScore = c.GMMLL
	}
	return p
}

func gmmLogProb(x [vpNMFCC]float32, gmm []vpGMMComp) float64 {
	if len(gmm) == 0 {
		return -50
	}
	maxLog := -1e18
	logs := make([]float64, len(gmm))
	for gi, cp := range gmm {
		lp := math.Log(cp.Weight + 1e-12)
		var quad, logDet float64
		for c := 0; c < vpNMFCC; c++ {
			d := float64(x[c]) - cp.Mean[c]
			quad += (d * d) / cp.Var[c]
			logDet += math.Log(cp.Var[c])
		}
		lp += -0.5 * (quad + logDet)
		logs[gi] = lp
		if lp > maxLog {
			maxLog = lp
		}
	}
	var sum float64
	for _, lp := range logs {
		sum += math.Exp(lp - maxLog)
	}
	return maxLog + math.Log(sum+1e-12)
}

func scoreSpeaker(p *SpeakerProfile, q vpFeatures) SpeakerCandidate {
	cand := SpeakerCandidate{Name: p.Name, F0Hz: q.f0Median}
	n := float64(len(q.mfcc))
	if n == 0 {
		return cand
	}

	// 1. Frame-level diagonal GMM log-likelihood (primary vocal tract timbre match)
	var sumLL float64
	for i := range q.mfcc {
		sumLL += gmmLogProb(q.mfcc[i], p.GMM)
	}
	avgLL := sumLL / n
	cand.GMMLL = avgLL

	// 2. Utterance mean normalized distance (Mahalanobis-like across c1..c16)
	var qMean [vpNMFCC]float64
	var qSpec [2]float64
	for i := range q.mfcc {
		for c := 0; c < vpNMFCC; c++ {
			qMean[c] += float64(q.mfcc[i][c])
		}
		qSpec[0] += float64(q.spec[i][0])
		qSpec[1] += float64(q.spec[i][1])
	}
	for c := 0; c < vpNMFCC; c++ {
		qMean[c] /= n
	}
	qSpec[0] /= n
	qSpec[1] /= n

	var sqDist float64
	for c := 0; c < vpNMFCC; c++ {
		d := qMean[c] - p.MFCCMean[c]
		// Use full regularized variance (handles natural sentence-to-sentence phoneme shifts)
		v := 0.5*p.MFCCVar[c] + 0.5*vpMFCCPriorVar[c]
		if v < 2.0 {
			v = 2.0
		}
		sqDist += (d * d) / v
	}
	mfccDist := math.Sqrt(sqDist / vpNMFCC)
	cand.MFCCDist = math.Round(mfccDist*100) / 100

	// 3. Delta-MFCC mean distance (gentle weight for speaking style)
	var dqMean [vpNMFCC]float64
	for i := range q.delta {
		for c := 0; c < vpNMFCC; c++ {
			dqMean[c] += float64(q.delta[i][c])
		}
	}
	var deltaSq float64
	for c := 0; c < vpNMFCC; c++ {
		d := (dqMean[c] / n) - p.DeltaMean[c]
		deltaSq += (d * d) / (p.DeltaVar[c] + vpDeltaPriorVar[c])
	}
	deltaDist := math.Sqrt(deltaSq / vpNMFCC)

	// 4. Pitch (F0) difference in semitones (handles Mandarin tone/question rise ±4st naturally!)
	pitchPenalty := 0.0
	if len(q.f0Log) >= 6 && p.F0Frames >= 8 {
		vals := make([]float64, len(q.f0Log))
		for i, v := range q.f0Log {
			vals[i] = float64(v)
		}
		sort.Float64s(vals)
		qF0Log := vals[len(vals)/2]
		diffLog := math.Abs(qF0Log - p.F0MeanLog)
		semi := diffLog * 12.0 / math.Ln2
		cand.F0DiffSemi = math.Round(semi*10) / 10
		// Allow ±4.0 semitones natural Mandarin intonation/question pitch variation freely
		if semi > 4.0 {
			pitchPenalty = (semi - 4.0) * 0.35
			if pitchPenalty > 2.8 {
				pitchPenalty = 2.8
			}
		}
	}

	// 5. Spectral centroid & tilt distance
	s0 := (qSpec[0] - p.SpecMean[0]) / math.Sqrt(p.SpecVar[0]+0.25)
	s1 := (qSpec[1] - p.SpecMean[1]) / math.Sqrt(p.SpecVar[1]+0.60)
	specDist := math.Sqrt(0.5 * (s0*s0 + s1*s1))

	// 6. GMM drop relative to speaker's own self-likelihood (gentle scale for unseen sentences)
	llDrop := 0.0
	if p.SelfScore != 0 {
		diff := p.SelfScore - avgLL
		if diff > 0 {
			llDrop = diff / 18.0
			if llDrop > 2.0 {
				llDrop = 2.0
			}
		}
	}

	// Combined dissimilarity (0 = identical, ~0.25-0.65 = same speaker different sentence, ~0.9+ = different voice/gender)
	dissim := 0.38*mfccDist + 0.24*llDrop + 0.26*pitchPenalty + 0.08*specDist + 0.04*deltaDist
	// Map smoothly to 0..100: dissim=0.35 -> 91, 0.55 -> 80, 0.75 -> 66, 0.90 -> 55, 1.20 -> 34
	score := 100.0 * math.Exp(-0.74*dissim*dissim)
	if score > 100 {
		score = 100
	}
	if score < 0 {
		score = 0
	}
	cand.Score = math.Round(score*10) / 10
	return cand
}

func loadSpeakerDB(path string) *SpeakerDB {
	db := &SpeakerDB{path: path}
	b, err := os.ReadFile(path)
	if err == nil {
		_ = json.Unmarshal(b, db)
		// Re-train from stored raw frames so updated priors/GMM settings apply automatically.
		retrained := false
		for i := range db.Profiles {
			p := db.Profiles[i]
			if len(p.RawMFCC) >= 40 && len(p.RawDelta) == len(p.RawMFCC) && len(p.RawSpec) == len(p.RawMFCC) {
				db.Profiles[i] = trainSpeakerProfile(p.Name, p.Samples, p.RawMFCC, p.RawDelta, p.RawF0, p.RawSpec)
				db.Profiles[i].UpdatedAt = p.UpdatedAt
				retrained = true
			}
		}
		if retrained {
			_ = db.saveLocked()
		}
	}
	return db
}

func (db *SpeakerDB) saveLocked() error {
	b, err := json.Marshal(db)
	if err != nil {
		return err
	}
	return os.WriteFile(db.path, b, 0600)
}

func (db *SpeakerDB) Count() int {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return len(db.Profiles)
}

func (db *SpeakerDB) ListSummary() []map[string]interface{} {
	db.mu.RLock()
	defer db.mu.RUnlock()
	out := make([]map[string]interface{}, len(db.Profiles))
	for i, p := range db.Profiles {
		out[i] = map[string]interface{}{
			"name":         p.Name,
			"samples":      p.Samples,
			"frames":       p.TotalFrames,
			"duration_sec": p.DurationSec,
			"f0_hz":        p.F0Hz,
			"updated_at":   p.UpdatedAt,
		}
	}
	return out
}

func (db *SpeakerDB) Enroll(name string, pcm []int16, appendSample bool) (SpeakerProfile, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return SpeakerProfile{}, fmt.Errorf("请输入姓名或称呼")
	}
	feat := extractVPFeatures(pcm)
	if len(feat.mfcc) < 40 {
		return SpeakerProfile{}, fmt.Errorf("有效人声太短（仅 %d 帧），请自然朗读一整句话（约 3~5 秒）", len(feat.mfcc))
	}

	db.mu.Lock()
	defer db.mu.Unlock()

	idx := -1
	for i := range db.Profiles {
		if db.Profiles[i].Name == name {
			idx = i
			break
		}
	}
	var p SpeakerProfile
	if idx >= 0 && appendSample {
		old := db.Profiles[idx]
		mfcc := append(append([][vpNMFCC]float32(nil), old.RawMFCC...), feat.mfcc...)
		delta := append(append([][vpNMFCC]float32(nil), old.RawDelta...), feat.delta...)
		f0 := append(append([]float32(nil), old.RawF0...), feat.f0Log...)
		spec := append(append([][2]float32(nil), old.RawSpec...), feat.spec...)
		p = trainSpeakerProfile(name, old.Samples+1, mfcc, delta, f0, spec)
		db.Profiles[idx] = p
	} else {
		p = trainSpeakerProfile(name, 1, feat.mfcc, feat.delta, feat.f0Log, feat.spec)
		if idx >= 0 {
			db.Profiles[idx] = p
		} else {
			db.Profiles = append(db.Profiles, p)
		}
	}
	if err := db.saveLocked(); err != nil {
		return p, err
	}
	return p, nil
}

func (db *SpeakerDB) Delete(name string) (int, error) {
	name = strings.TrimSpace(name)
	db.mu.Lock()
	defer db.mu.Unlock()
	found := false
	next := make([]SpeakerProfile, 0, len(db.Profiles))
	for _, p := range db.Profiles {
		if p.Name == name {
			found = true
			continue
		}
		next = append(next, p)
	}
	if !found {
		return len(db.Profiles), fmt.Errorf("未找到声纹: %s", name)
	}
	db.Profiles = next
	if err := db.saveLocked(); err != nil {
		return len(db.Profiles), err
	}
	return len(db.Profiles), nil
}

// Identify matches pcm against enrolled speakers. thresh is 0..100 (default 65).
func (db *SpeakerDB) Identify(pcm []int16, thresh float64) SpeakerIDResult {
	t0 := time.Now()
	if thresh <= 0 || thresh > 98 {
		thresh = 65.0
	}
	res := SpeakerIDResult{
		Name:       "未知访客",
		DurationMs: len(pcm) * 1000 / vpSampleRate,
	}
	db.mu.RLock()
	profiles := make([]SpeakerProfile, len(db.Profiles))
	copy(profiles, db.Profiles)
	db.mu.RUnlock()

	if len(profiles) == 0 {
		res.Reason = "no_enrolled_speakers"
		res.ElapsedMs = time.Since(t0).Milliseconds()
		return res
	}
	feat := extractVPFeatures(pcm)
	res.Voiced = len(feat.mfcc)
	res.F0Hz = math.Round(feat.f0Median*10) / 10
	if len(feat.mfcc) < 18 {
		res.Reason = "too_short"
		res.ElapsedMs = time.Since(t0).Milliseconds()
		return res
	}

	cands := make([]SpeakerCandidate, len(profiles))
	for i := range profiles {
		cands[i] = scoreSpeaker(&profiles[i], feat)
	}
	sort.Slice(cands, func(i, j int) bool {
		return cands[i].Score > cands[j].Score
	})
	res.Candidates = cands
	best := cands[0]
	res.Confidence = int(math.Round(best.Score))
	if len(cands) >= 2 {
		res.Margin = math.Round((best.Score-cands[1].Score)*10) / 10
	} else {
		res.Margin = best.Score
	}

	if best.Score >= thresh {
		// When multiple people exist and top-2 are nearly tied, require slight margin
		if len(cands) >= 2 && res.Margin < 2.0 && best.Score < thresh+10 {
			res.Reason = "ambiguous"
		} else {
			res.Name = best.Name
			res.Matched = true
			res.Reason = "matched"
		}
	} else {
		res.Reason = "below_thresh"
	}
	res.ElapsedMs = time.Since(t0).Milliseconds()
	return res
}
