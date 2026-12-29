package main

import (
	"math"
	"sync"
	"syscall"
	"time"
)

const (
	ledsEnPath = "/sys/bus/i2c/devices/1-003f/leds_en"
	ledDevPath = "/dev/leds_control"
)

type ledState int

const (
	ledIdle ledState = iota
	ledBoot
	ledWake
	ledListening
	ledThinking
	ledSpeaking
	ledBroadcast
	ledStop
	ledError
)

type ledController struct {
	mu     sync.Mutex
	state  ledState
	volSeq uint64
}

func newLEDController() *ledController {
	return &ledController{state: ledIdle}
}

func ledSetEn(on bool) {
	c := byte('0')
	if on {
		c = '1'
	}
	fd, err := syscall.Open(ledsEnPath, syscall.O_WRONLY, 0)
	if err != nil {
		return
	}
	_, _ = syscall.Write(fd, []byte{c})
	_ = syscall.Close(fd)
}

// Kernel driver expects 12-byte header [delay(10ms), repeat(0=forever), nframes, mode(1=stop)]
// followed by nframes * 36 bytes (12 LEDs x BGR). Driver returns 0 on success.
func ledSendFrames(delay, repeat, nframes, mode int, data []byte) {
	ln := 12 + nframes*36
	if ln > 0x2000 || delay <= 0 || nframes > 0xff {
		return
	}
	buf := make([]byte, ln)
	buf[0] = byte(delay)
	buf[1] = byte(repeat)
	buf[2] = byte(nframes)
	buf[3] = byte(mode)
	if nframes > 0 && data != nil {
		copy(buf[12:], data[:nframes*36])
	}
	fd, err := syscall.Open(ledDevPath, syscall.O_WRONLY, 0)
	if err != nil {
		return
	}
	_, _ = syscall.Write(fd, buf)
	_ = syscall.Close(fd)
}

func setLED(frame []byte, idx int, r, g, b byte) {
	off := idx * 3
	frame[off+0] = b
	frame[off+1] = g
	frame[off+2] = r
}

func (l *ledController) Set(st ledState) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.volSeq++ // cancel any pending volume-bar auto-restore
	if l.state == st && st != ledWake && st != ledStop && st != ledError {
		return
	}
	l.state = st
	l.applyLocked(st)
}

// ShowVolume displays a proportional 12-LED ring gauge (1..12 LEDs) for 1.6s, then restores the previous LED state.
func (l *ledController) ShowVolume(pct int) {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	lit := (pct*12 + 50) / 100
	if pct > 0 && lit < 1 {
		lit = 1
	}
	if lit > 12 {
		lit = 12
	}
	l.mu.Lock()
	l.volSeq++
	mySeq := l.volSeq
	ledSetEn(true)
	frame := make([]byte, 36)
	for i := 0; i < lit; i++ {
		if i >= 9 {
			setLED(frame, i, 255, 145, 20) // warm amber for high volume (80-100%)
		} else {
			setLED(frame, i, 90, 200, 255) // crisp sky-blue/white for normal volume
		}
	}
	ledSendFrames(20, 0, 1, 0, frame)
	l.mu.Unlock()

	go func() {
		time.Sleep(1600 * time.Millisecond)
		l.mu.Lock()
		if l.volSeq == mySeq {
			l.applyLocked(l.state)
		}
		l.mu.Unlock()
	}()
}

func (l *ledController) applyLocked(st ledState) {
	switch st {
	case ledIdle:
		ledSendFrames(10, 1, 0, 1, nil)
		ledSetEn(false)

	case ledBoot:
		ledSetEn(true)
		nf := 12
		data := make([]byte, nf*36)
		for f := 0; f < nf; f++ {
			fr := data[f*36 : (f+1)*36]
			for i := 0; i < 12; i++ {
				d := (f - i + 12) % 12
				if d == 0 {
					setLED(fr, i, 0, 180, 220)
				} else if d == 1 {
					setLED(fr, i, 0, 90, 120)
				} else if d == 2 {
					setLED(fr, i, 0, 30, 45)
				}
			}
		}
		ledSendFrames(6, 0, nf, 0, data)

	case ledWake:
		ledSetEn(true)
		data := make([]byte, 2*36)
		for i := 0; i < 12; i++ {
			setLED(data[0:36], i, 240, 170, 0)
			setLED(data[36:72], i, 40, 25, 0)
		}
		ledSendFrames(18, 0, 2, 0, data)

	case ledListening:
		ledSetEn(true)
		nf := 12
		data := make([]byte, nf*36)
		for f := 0; f < nf; f++ {
			fr := data[f*36 : (f+1)*36]
			for i := 0; i < 12; i++ {
				d := (f - i + 12) % 12
				if d == 0 {
					setLED(fr, i, 0, 140, 255)
				} else if d == 1 {
					setLED(fr, i, 0, 65, 160)
				} else if d == 2 {
					setLED(fr, i, 0, 20, 60)
				}
			}
		}
		ledSendFrames(6, 0, nf, 0, data)

	case ledThinking:
		ledSetEn(true)
		nf := 12
		data := make([]byte, nf*36)
		for f := 0; f < nf; f++ {
			fr := data[f*36 : (f+1)*36]
			for i := 0; i < 12; i++ {
				d := (f - i + 12) % 12
				if d == 0 {
					setLED(fr, i, 180, 40, 255)
				} else if d == 1 {
					setLED(fr, i, 90, 15, 150)
				} else if d == 2 {
					setLED(fr, i, 30, 5, 50)
				}
			}
		}
		ledSendFrames(6, 0, nf, 0, data)

	case ledSpeaking:
		ledSetEn(true)
		nf := 20
		data := make([]byte, nf*36)
		for f := 0; f < nf; f++ {
			fr := data[f*36 : (f+1)*36]
			v := 0.2 + 0.8*0.5*(1-math.Cos(2*math.Pi*float64(f)/float64(nf)))
			g := byte(220 * v)
			b := byte(90 * v)
			for i := 0; i < 12; i++ {
				setLED(fr, i, 0, g, b)
			}
		}
		ledSendFrames(5, 0, nf, 0, data)

	case ledBroadcast:
		ledSetEn(true)
		nf := 16
		data := make([]byte, nf*36)
		for f := 0; f < nf; f++ {
			fr := data[f*36 : (f+1)*36]
			v := 0.25 + 0.75*0.5*(1-math.Cos(2*math.Pi*float64(f)/float64(nf)))
			r := byte(240 * v)
			g := byte(195 * v)
			b := byte(30 * v)
			for i := 0; i < 12; i++ {
				setLED(fr, i, r, g, b)
			}
		}
		ledSendFrames(4, 0, nf, 0, data)

	case ledStop, ledError:
		ledSetEn(true)
		data := make([]byte, 4*36)
		for i := 0; i < 12; i++ {
			setLED(data[0:36], i, 220, 10, 10)
			setLED(data[72:108], i, 220, 10, 10)
		}
		ledSendFrames(14, 1, 4, 0, data)
		go func() {
			time.Sleep(750 * time.Millisecond)
			l.mu.Lock()
			if l.state == st {
				l.state = ledIdle
				l.applyLocked(ledIdle)
			}
			l.mu.Unlock()
		}()
	}
}
