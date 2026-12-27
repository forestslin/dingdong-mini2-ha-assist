package main

import (
	"math"
	"path/filepath"
	"testing"
)

// synthMultiVowelVoice mimics a speaker speaking different vowels by sweeping formants around their vocal-tract baseline.
func synthMultiVowelVoice(f0, vtScale, amp, durSec float64, phaseOffset int) []int16 {
	// Typical vowel (F1, F2) pairs for a neutral adult male (vtScale=1.0); female ~1.22, child ~1.48
	vowels := [][2]float64{
		{700, 1200}, // a
		{450, 2100}, // e
		{300, 2300}, // i
		{500, 900},  // o
		{350, 750},  // u
	}
	n := int(vpSampleRate * durSec)
	out := make([]int16, n)
	for i := 0; i < n; i++ {
		t := float64(i) / float64(vpSampleRate)
		vi := (i/3200 + phaseOffset) % len(vowels)
		f1 := vowels[vi][0] * vtScale
		f2 := vowels[vi][1] * vtScale
		// Natural pitch contour variation
		fi := f0 * (1.0 + 0.06*math.Sin(2*math.Pi*1.7*t) + 0.03*math.Cos(2*math.Pi*3.1*t))
		var s float64
		for h := 1; h <= 24; h++ {
			fh := float64(h) * fi
			if fh > 7500 {
				break
			}
			g1 := math.Exp(-math.Pow((fh-f1)/180.0, 2))
			g2 := math.Exp(-math.Pow((fh-f2)/280.0, 2))
			env := 0.22 + 1.0*g1 + 0.75*g2
			s += (env / float64(h)) * math.Sin(2*math.Pi*fh*t)
		}
		// Add brief pauses between syllables
		if (i/4000)%6 == 5 {
			s *= 0.015
		}
		v := s * amp * 12000
		if v > 32767 {
			v = 32767
		} else if v < -32768 {
			v = -32768
		}
		out[i] = int16(v)
	}
	return out
}

func TestVoiceprintEnrollIdentifyRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "speakers.json")
	db := loadSpeakerDB(path)

	dadEnroll := synthMultiVowelVoice(125, 1.00, 0.9, 5.0, 0)
	momEnroll := synthMultiVowelVoice(220, 1.24, 0.8, 5.0, 1)

	pDad, err := db.Enroll("爸爸", dadEnroll, false)
	if err != nil {
		t.Fatalf("enroll dad: %v", err)
	}
	pMom, err := db.Enroll("妈妈", momEnroll, false)
	if err != nil {
		t.Fatalf("enroll mom: %v", err)
	}
	t.Logf("enrolled dad selfScore=%.2f f0=%.1fHz; mom selfScore=%.2f f0=%.1fHz", pDad.SelfScore, pDad.F0Hz, pMom.SelfScore, pMom.F0Hz)

	// Reload from disk to verify JSON round-trip
	db2 := loadSpeakerDB(path)
	if db2.Count() != 2 {
		t.Fatalf("expected 2 profiles after reload, got %d", db2.Count())
	}

	// Different sentence (shifted vowel order), softer volume, slight pitch shift for dad
	dadTest := synthMultiVowelVoice(133, 1.01, 0.35, 2.2, 3)
	rDad := db2.Identify(dadTest, 76)
	t.Logf("dad test: %+v", rDad)
	if !rDad.Matched || rDad.Name != "爸爸" {
		t.Fatalf("expected 爸爸, got %s (matched=%v conf=%d)", rDad.Name, rDad.Matched, rDad.Confidence)
	}

	// Different sentence, softer volume, slight pitch shift for mom
	momTest := synthMultiVowelVoice(212, 1.22, 0.5, 2.2, 4)
	rMom := db2.Identify(momTest, 76)
	t.Logf("mom test: %+v", rMom)
	if !rMom.Matched || rMom.Name != "妈妈" {
		t.Fatalf("expected 妈妈, got %s (matched=%v conf=%d)", rMom.Name, rMom.Matched, rMom.Confidence)
	}

	// Different adult male (stranger) should be lower than dad; child stranger should be rejected!
	maleStranger := synthMultiVowelVoice(168, 1.11, 0.7, 2.2, 2)
	rMale := db2.Identify(maleStranger, 76)
	t.Logf("male stranger test: %+v", rMale)
	if rMale.Matched {
		t.Fatalf("expected unknown guest for male stranger, got %s (conf=%d)", rMale.Name, rMale.Confidence)
	}

	kidTest := synthMultiVowelVoice(315, 1.48, 0.7, 2.2, 2)
	rKid := db2.Identify(kidTest, 76)
	t.Logf("kid stranger test: %+v", rKid)
	if rKid.Matched {
		t.Fatalf("expected unknown guest for kid, got %s (conf=%d)", rKid.Name, rKid.Confidence)
	}
}
