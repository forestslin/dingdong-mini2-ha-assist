package main

import (
	"encoding/binary"
	"os"
	"time"
)

// DingDong mini2 evdev key map (arm64 input_event = 24 bytes).
const (
	evdevEventSize = 24
	evKeyType      = 1
	keyVolUp       = 115
	keyVolDownMute = 113
	keyVolDown     = 114
	keyOButton     = 237 // Bluetooth / O circle button -> WAKE / BARGE-IN
	keyMicMute     = 248 // Mic button -> WAKE / BARGE-IN
	keyMoon        = 249 // Power / Moon button -> STOP / CANCEL
)

func startKeyListener(onWake, onStop func(), onVol func(delta int)) {
	devs := []string{"/dev/input/event0", "/dev/input/event1"}
	lastMS := make(map[uint16]int64)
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
					if typ != evKeyType || val != 1 { // key down only
						continue
					}
					now := time.Now().UnixMilli()
					if now-lastMS[code] < 220 {
						continue
					}
					lastMS[code] = now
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
