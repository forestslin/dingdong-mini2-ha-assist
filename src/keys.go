package main

import (
	"encoding/binary"
	"os"
	"sync"
	"time"
)

// DingDong mini2 evdev key map (arm64 input_event = 24 bytes).
const (
	evdevEventSize = 24
	evKeyType      = 1
	keyVolUp       = 115
	keyVolDownMute = 113
	keyVolDown     = 114
	keyOButton     = 237 // Bluetooth / O circle button -> short: WAKE, long (>=450ms): VOICE BROADCAST
	keyMicMute     = 248 // Mic button -> WAKE / BARGE-IN
	keyMoon        = 249 // Power / Moon button -> STOP / CANCEL
	oHoldThreshold = 450 * time.Millisecond
)

func startKeyListener(onWake, onStop func(), onVol func(delta int)) {
	startKeyListenerWithHold(onWake, onStop, onVol, nil, nil)
}

func startKeyListenerWithHold(onWake, onStop func(), onVol func(delta int), onHoldStart, onHoldEnd func()) {
	devs := []string{"/dev/input/event0", "/dev/input/event1"}
	var mu sync.Mutex
	lastMS := make(map[uint16]int64)
	var (
		oHolding   bool
		oLongFired bool
		oSeq       uint64
	)
	for _, dev := range devs {
		dev := dev
		go func() {
			buf := make([]byte, evdevEventSize)
			for {
				f, err := os.Open(dev)
				if err != nil {
					time.Sleep(2 * time.Second)
					continue
				}
				for {
					n, err := f.Read(buf)
					if err != nil || n < evdevEventSize {
						break
					}
					typ := binary.LittleEndian.Uint16(buf[16:18])
					code := binary.LittleEndian.Uint16(buf[18:20])
					val := int32(binary.LittleEndian.Uint32(buf[20:24]))
					if typ != evKeyType {
						continue
					}
					if code == keyOButton && onHoldStart != nil {
						if val == 1 {
							mu.Lock()
							now := time.Now().UnixMilli()
							if oHolding || now-lastMS[code] < 200 {
								mu.Unlock()
								continue
							}
							lastMS[code] = now
							oHolding = true
							oLongFired = false
							oSeq++
							mySeq := oSeq
							mu.Unlock()
							go func() {
								time.Sleep(oHoldThreshold)
								mu.Lock()
								fire := oHolding && oSeq == mySeq && !oLongFired
								if fire {
									oLongFired = true
								}
								mu.Unlock()
								if fire {
									onHoldStart()
								}
							}()
						} else if val == 0 {
							mu.Lock()
							if !oHolding {
								mu.Unlock()
								continue
							}
							wasLong := oLongFired
							oHolding = false
							oLongFired = false
							oSeq++
							mu.Unlock()
							if wasLong {
								if onHoldEnd != nil {
									go onHoldEnd()
								}
							} else if onWake != nil {
								go onWake()
							}
						}
						continue
					}
					if val != 1 { // key down only for other buttons
						continue
					}
					mu.Lock()
					now := time.Now().UnixMilli()
					if now-lastMS[code] < 220 {
						mu.Unlock()
						continue
					}
					lastMS[code] = now
					mu.Unlock()
					switch code {
					case keyOButton, keyMicMute:
						if onWake != nil {
							go onWake()
						}
					case keyMoon:
						if onStop != nil {
							go onStop()
						}
					case keyVolUp:
						if onVol != nil {
							go onVol(+1)
						}
					case keyVolDownMute, keyVolDown:
						if onVol != nil {
							go onVol(-1)
						}
					}
				}
				_ = f.Close()
				time.Sleep(500 * time.Millisecond)
			}
		}()
	}
}
