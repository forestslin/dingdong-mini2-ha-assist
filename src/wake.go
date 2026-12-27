package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
)

const (
	wakeSampleRate = 16000
	wakeWinLen     = 400 // 25ms
	wakeHop        = 160 // 10ms
	wakeNFFT       = 512
	wakeNMel       = 26
	wakeNMFCC      = 12
	wakeMagic      = "WKT1"
)

type mfccExtractor struct {
	window []float64
	mel    [][]float64
	dct    [][]float64
	re     []float64
	im     []float64
	pw     []float64
}

func newMFCCExtractor() *mfccExtractor {
	e := &mfccExtractor{
		window: make([]float64, wakeWinLen),
		mel:    make([][]float64, wakeNMel),
		dct:    make([][]float64, wakeNMFCC),
		re:     make([]float64, wakeNFFT),
		im:     make([]float64, wakeNFFT),
		pw:     make([]float64, wakeNFFT/2+1),
	}
	for i := 0; i < wakeWinLen; i++ {
		e.window[i] = 0.54 - 0.46*math.Cos(2*math.Pi*float64(i)/float64(wakeWinLen-1))
	}
	hzToMel := func(hz float64) float64 { return 2595 * math.Log10(1+hz/700) }
	melToHz := func(m float64) float64 { return 700 * (math.Pow(10, m/2595) - 1) }
	lo, hi := hzToMel(60), hzToMel(float64(wakeSampleRate)/2)
	pts := make([]float64, wakeNMel+2)
	for i := range pts {
		pts[i] = melToHz(lo + (hi-lo)*float64(i)/float64(wakeNMel+1))
	}
	nbins := wakeNFFT/2 + 1
	for m := 0; m < wakeNMel; m++ {
		e.mel[m] = make([]float64, nbins)
		f0, f1, f2 := pts[m], pts[m+1], pts[m+2]
		for k := 0; k < nbins; k++ {
			f := float64(k) * wakeSampleRate / wakeNFFT
			if f >= f0 && f <= f1 {
				e.mel[m][k] = (f - f0) / (f1 - f0)
			} else if f > f1 && f <= f2 {
				e.mel[m][k] = (f2 - f) / (f2 - f1)
			}
		}
	}
	for k := 0; k < wakeNMFCC; k++ {
		e.dct[k] = make([]float64, wakeNMel)
		for m := 0; m < wakeNMel; m++ {
			e.dct[k][m] = math.Cos(math.Pi * float64(k+1) * (float64(m) + 0.5) / float64(wakeNMel))
		}
	}
	return e
}

func fftInplace(re, im []float64) {
	n := len(re)
	j := 0
	for i := 1; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			re[i], re[j] = re[j], re[i]
			im[i], im[j] = im[j], im[i]
		}
	}
	for length := 2; length <= n; length <<= 1 {
		ang := -2 * math.Pi / float64(length)
		wr, wi := math.Cos(ang), math.Sin(ang)
		half := length / 2
		for i := 0; i < n; i += length {
			cr, ci := 1.0, 0.0
			for k := 0; k < half; k++ {
				ur, ui := re[i+k], im[i+k]
				vr := re[i+k+half]*cr - im[i+k+half]*ci
				vi := re[i+k+half]*ci + im[i+k+half]*cr
				re[i+k], im[i+k] = ur+vr, ui+vi
				re[i+k+half], im[i+k+half] = ur-vr, ui-vi
				cr, ci = cr*wr-ci*wi, cr*wi+ci*wr
			}
		}
	}
}

func (e *mfccExtractor) melPower(x []int16, out []float64) ([]float64, float64) {
	var sumSq float64
	prev := float64(x[0])
	for i := 0; i < wakeWinLen; i++ {
		v := float64(x[i])
		sumSq += v * v
		d := v
		if i > 0 {
			d = v - 0.97*prev
		}
		prev = v
		e.re[i] = d * e.window[i]
		e.im[i] = 0
	}
	for i := wakeWinLen; i < wakeNFFT; i++ {
		e.re[i] = 0
		e.im[i] = 0
	}
	fftInplace(e.re, e.im)
	nbins := wakeNFFT/2 + 1
	for k := 0; k < nbins; k++ {
		e.pw[k] = e.re[k]*e.re[k] + e.im[k]*e.im[k]
	}
	if cap(out) < wakeNMel {
		out = make([]float64, wakeNMel)
	} else {
		out = out[:wakeNMel]
	}
	for m := 0; m < wakeNMel; m++ {
		var s float64
		row := e.mel[m]
		for k := 0; k < nbins; k++ {
			s += row[k] * e.pw[k]
		}
		out[m] = s
	}
	rms := math.Sqrt(sumSq / float64(wakeWinLen))
	db := -100.0
	if rms > 1e-6 {
		db = 20 * math.Log10(rms/32768.0)
	}
	return out, db
}

func (e *mfccExtractor) mfccFromMel(melE []float64) []float32 {
	var logE [wakeNMel]float64
	for m := 0; m < wakeNMel; m++ {
		s := melE[m]
		if s < 1e-10 {
			s = 1e-10
		}
		logE[m] = math.Log(s)
	}
	c := make([]float32, wakeNMFCC)
	for k := 0; k < wakeNMFCC; k++ {
		var s float64
		row := e.dct[k]
		for m := 0; m < wakeNMel; m++ {
			s += row[m] * logE[m]
		}
		c[k] = float32(s)
	}
	return c
}

func (e *mfccExtractor) frame(x []int16) ([]float32, float64) {
	var melBuf [wakeNMel]float64
	m, db := e.melPower(x, melBuf[:0])
	return e.mfccFromMel(m), db
}

func cmnNormalize(seq [][]float32) [][]float32 {
	if len(seq) == 0 {
		return nil
	}
	var mean [wakeNMFCC]float64
	for _, f := range seq {
		for k := 0; k < wakeNMFCC; k++ {
			mean[k] += float64(f[k])
		}
	}
	inv := 1.0 / float64(len(seq))
	for k := 0; k < wakeNMFCC; k++ {
		mean[k] *= inv
	}
	out := make([][]float32, len(seq))
	for i, f := range seq {
		nf := make([]float32, wakeNMFCC)
		for k := 0; k < wakeNMFCC; k++ {
			nf[k] = float32(float64(f[k]) - mean[k])
		}
		out[i] = nf
	}
	return out
}

func dtwDistance(a, b [][]float32) float64 {
	na, nb := len(a), len(b)
	if na == 0 || nb == 0 {
		return 999
	}
	// Reject extreme length mismatch early (allow natural casual speed variation).
	if float64(na)*2.5 < float64(nb) || float64(nb)*2.5 < float64(na) {
		return 999
	}
	band := na/2 + 8
	if nb/2+8 > band {
		band = nb/2 + 8
	}
	const inf = 1e18
	prev := make([]float64, nb+1)
	cur := make([]float64, nb+1)
	for j := 0; j <= nb; j++ {
		prev[j] = inf
	}
	prev[0] = 0
	for i := 1; i <= na; i++ {
		cur[0] = inf
		j0 := i*nb/na - band
		j1 := i*nb/na + band
		if j0 < 1 {
			j0 = 1
		}
		if j1 > nb {
			j1 = nb
		}
		for j := 1; j < j0; j++ {
			cur[j] = inf
		}
		for j := j1 + 1; j <= nb; j++ {
			cur[j] = inf
		}
		fa := a[i-1]
		for j := j0; j <= j1; j++ {
			fb := b[j-1]
			var d float64
			for k := 0; k < wakeNMFCC; k++ {
				diff := float64(fa[k] - fb[k])
				d += diff * diff
			}
			d = math.Sqrt(d)
			m := prev[j-1]
			if prev[j] < m {
				m = prev[j]
			}
			if cur[j-1] < m {
				m = cur[j-1]
			}
			cur[j] = d + m
		}
		prev, cur = cur, prev
	}
	return prev[nb] / float64(na+nb) * 2.0
}

type wakeTemplate struct {
	frames [][]float32
}

func loadWakeTemplates(path string) ([]wakeTemplate, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) < 8 || string(b[0:4]) != wakeMagic {
		return nil, fmt.Errorf("bad wake template magic")
	}
	cnt := int(binary.LittleEndian.Uint32(b[4:8]))
	off := 8
	out := make([]wakeTemplate, 0, cnt)
	for i := 0; i < cnt; i++ {
		if off+8 > len(b) {
			break
		}
		nf := int(binary.LittleEndian.Uint32(b[off : off+4]))
		d := int(binary.LittleEndian.Uint32(b[off+4 : off+8]))
		off += 8
		if d != wakeNMFCC || nf <= 0 || off+nf*d*4 > len(b) {
			return nil, fmt.Errorf("corrupt template %d", i)
		}
		frames := make([][]float32, nf)
		for f := 0; f < nf; f++ {
			vec := make([]float32, d)
			for k := 0; k < d; k++ {
				vec[k] = math.Float32frombits(binary.LittleEndian.Uint32(b[off : off+4]))
				off += 4
			}
			frames[f] = vec
		}
		out = append(out, wakeTemplate{frames: frames})
	}
	return out, nil
}

func saveWakeTemplates(path string, tmpls []wakeTemplate) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, _ = f.Write([]byte(wakeMagic))
	_ = binary.Write(f, binary.LittleEndian, uint32(len(tmpls)))
	for _, t := range tmpls {
		_ = binary.Write(f, binary.LittleEndian, uint32(len(t.frames)))
		_ = binary.Write(f, binary.LittleEndian, uint32(wakeNMFCC))
		for _, vec := range t.frames {
			for k := 0; k < wakeNMFCC; k++ {
				_ = binary.Write(f, binary.LittleEndian, math.Float32bits(vec[k]))
			}
		}
	}
	return nil
}

func bestDTWScore(seq [][]float32, tmpls []wakeTemplate) float64 {
	best := 999.0
	for _, t := range tmpls {
		s := dtwDistance(seq, t.frames)
		if s < best {
			best = s
		}
	}
	return best
}
