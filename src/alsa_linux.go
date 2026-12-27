//go:build linux && arm64

package main

import (
	"encoding/binary"
	"fmt"
	"syscall"
	"unsafe"
)

// Linux arm64 ALSA UAPI ioctl constants (verified unchanged since Linux 2.6).
const (
	sndPCMIoctlHWParams    = 0xc2604111 // _IOWR('A', 0x11, 608)
	sndPCMIoctlSWParams    = 0xc0884113 // _IOWR('A', 0x13, 136)
	sndPCMIoctlPrepare     = 0x00004140 // _IO('A', 0x40)
	sndPCMIoctlDrop        = 0x00004143 // _IO('A', 0x43)
	sndPCMIoctlDrain       = 0x00004144 // _IO('A', 0x44)
	sndPCMIoctlWriteIFrame = 0x40184150 // _IOW('A', 0x50, 24)
	sndPCMIoctlReadIFrame  = 0x80184151 // _IOR('A', 0x51, 24)

	hwParamAccess    = 0
	hwParamFormat    = 1
	hwParamSubformat = 2

	hwIntervalSampleBits  = 0  // param 8
	hwIntervalFrameBits   = 1  // param 9
	hwIntervalChannels    = 2  // param 10
	hwIntervalRate        = 3  // param 11
	hwIntervalPeriodTime  = 4  // param 12
	hwIntervalPeriodSize  = 5  // param 13
	hwIntervalPeriodBytes = 6  // param 14
	hwIntervalPeriods     = 7  // param 15
	hwIntervalBufferTime  = 8  // param 16
	hwIntervalBufferSize  = 9  // param 17
	hwIntervalBufferBytes = 10 // param 18

	pcmAccessRWInterleaved = 3
	pcmFormatS16LE         = 2
	pcmFormatS32LE         = 10
	pcmSubformatSTD        = 0

	hwParamsSize = 608
	swParamsSize = 136
)

func setMaskBit(p []byte, idx int, bit uint) {
	off := 4 + idx*32
	for i := 0; i < 32; i++ {
		p[off+i] = 0
	}
	byteIdx := bit / 8
	p[off+int(byteIdx)] = 1 << (bit % 8)
}

func setInterval(p []byte, idx int, minV, maxV uint32) {
	off := 260 + idx*12
	binary.LittleEndian.PutUint32(p[off:off+4], minV)
	binary.LittleEndian.PutUint32(p[off+4:off+8], maxV)
	flags := uint32(0)
	if minV == maxV {
		flags = 4 // SNDRV_INTERVAL_INTEGER
	}
	binary.LittleEndian.PutUint32(p[off+8:off+12], flags)
}

func getInterval(p []byte, idx int) (uint32, uint32) {
	off := 260 + idx*12
	return binary.LittleEndian.Uint32(p[off : off+4]), binary.LittleEndian.Uint32(p[off+4 : off+8])
}

type sndXferi struct {
	result int64
	buf    uintptr
	frames uint64
}

type alsaPCM struct {
	fd         int
	dev        string
	capture    bool
	channels   uint32
	rate       uint32
	periodSize uint32
}

func ioctl(fd int, req uintptr, ptr unsafe.Pointer) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(ptr))
	if errno != 0 {
		return errno
	}
	return nil
}

func openPCM(dev string, capture bool, channels, rate, periodSize, periods uint32) (*alsaPCM, error) {
	return openPCMFormat(dev, capture, pcmFormatS16LE, channels, rate, periodSize, periods)
}

func openPCMFormat(dev string, capture bool, format, channels, rate, periodSize, periods uint32) (*alsaPCM, error) {
	flags := syscall.O_RDWR | syscall.O_CLOEXEC
	fd, err := syscall.Open(dev, flags, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", dev, err)
	}

	var hw [hwParamsSize]byte
	// Initialize all masks to all-1s and all intervals to [0, 0xffffffff].
	for i := 0; i < 8; i++ {
		for j := 0; j < 32; j++ {
			hw[4+i*32+j] = 0xFF
		}
	}
	for i := 0; i < 21; i++ {
		setInterval(hw[:], i, 0, 0xFFFFFFFF)
	}
	// rmask = all bits
	binary.LittleEndian.PutUint32(hw[512:516], 0xFFFFFFFF)

	setMaskBit(hw[:], hwParamAccess, pcmAccessRWInterleaved)
	setMaskBit(hw[:], hwParamFormat, uint(format))
	setMaskBit(hw[:], hwParamSubformat, pcmSubformatSTD)
	setInterval(hw[:], hwIntervalChannels, channels, channels)
	setInterval(hw[:], hwIntervalRate, rate, rate)
	setInterval(hw[:], hwIntervalPeriodSize, periodSize, periodSize*4)
	setInterval(hw[:], hwIntervalPeriods, periods, periods*4)

	if err := ioctl(fd, sndPCMIoctlHWParams, unsafe.Pointer(&hw[0])); err != nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("HW_PARAMS %s (ch=%d rate=%d): %w", dev, channels, rate, err)
	}

	rMin, _ := getInterval(hw[:], hwIntervalRate)
	pMin, _ := getInterval(hw[:], hwIntervalPeriodSize)
	bMin, _ := getInterval(hw[:], hwIntervalBufferSize)
	if pMin == 0 {
		pMin = periodSize
	}

	var sw [swParamsSize]byte
	// struct snd_pcm_sw_params on arm64 (64-bit):
	//  0: tstamp_mode (u32), 4: period_step (u32), 8: sleep_min (u64? no! u32 + pad)
	// Let's check exact offsets on 64-bit Linux:
	//   0: tstamp_mode (4)
	//   4: period_step (4)
	//   8: sleep_min (4)
	//  12: pad (4)
	//  16: avail_min (8)
	//  24: xfer_align (8)
	//  32: start_threshold (8)
	//  40: stop_threshold (8)
	//  48: silence_threshold (8)
	//  56: silence_size (8)
	//  64: boundary (8)
	//  72: proto (4)
	//  76: tstamp_type (4)
	//  80..136: reserved
	binary.LittleEndian.PutUint32(sw[4:8], 1)                        // period_step
	binary.LittleEndian.PutUint64(sw[16:24], uint64(pMin))           // avail_min
	binary.LittleEndian.PutUint64(sw[24:32], 1)                      // xfer_align
	if capture {
		binary.LittleEndian.PutUint64(sw[32:40], 1)                  // start_threshold
	} else {
		binary.LittleEndian.PutUint64(sw[32:40], uint64(pMin))       // start_threshold
	}
	stopThr := uint64(bMin)
	if stopThr == 0 {
		stopThr = uint64(pMin * periods)
	}
	binary.LittleEndian.PutUint64(sw[40:48], stopThr)                // stop_threshold

	if err := ioctl(fd, sndPCMIoctlSWParams, unsafe.Pointer(&sw[0])); err != nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("SW_PARAMS %s: %w", dev, err)
	}

	if err := ioctl(fd, sndPCMIoctlPrepare, nil); err != nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("PREPARE %s: %w", dev, err)
	}

	return &alsaPCM{
		fd:         fd,
		dev:        dev,
		capture:    capture,
		channels:   channels,
		rate:       rMin,
		periodSize: pMin,
	}, nil
}

func (p *alsaPCM) prepare() error {
	return ioctl(p.fd, sndPCMIoctlPrepare, nil)
}

func (p *alsaPCM) drop() {
	_ = ioctl(p.fd, sndPCMIoctlDrop, nil)
}

func (p *alsaPCM) drain() {
	_ = ioctl(p.fd, sndPCMIoctlDrain, nil)
}

func (p *alsaPCM) close() {
	if p != nil && p.fd >= 0 {
		_ = ioctl(p.fd, sndPCMIoctlDrop, nil)
		_ = syscall.Close(p.fd)
		p.fd = -1
	}
}

func (p *alsaPCM) readFrames(buf []int16) (int, error) {
	frames := uint64(len(buf)) / uint64(p.channels)
	x := sndXferi{
		buf:    uintptr(unsafe.Pointer(&buf[0])),
		frames: frames,
	}
	err := ioctl(p.fd, sndPCMIoctlReadIFrame, unsafe.Pointer(&x))
	if err != nil {
		if err == syscall.EPIPE || err == syscall.ESTRPIPE {
			_ = p.prepare()
			return 0, err
		}
		return 0, err
	}
	return int(x.result), nil
}

func (p *alsaPCM) readFrames32(buf []int32) (int, error) {
	frames := uint64(len(buf)) / uint64(p.channels)
	x := sndXferi{
		buf:    uintptr(unsafe.Pointer(&buf[0])),
		frames: frames,
	}
	err := ioctl(p.fd, sndPCMIoctlReadIFrame, unsafe.Pointer(&x))
	if err != nil {
		if err == syscall.EPIPE || err == syscall.ESTRPIPE {
			_ = p.prepare()
			return 0, err
		}
		return 0, err
	}
	return int(x.result), nil
}

func (p *alsaPCM) writeFrames(buf []int16) (int, error) {
	frames := uint64(len(buf)) / uint64(p.channels)
	written := 0
	for uint64(written) < frames {
		off := written * int(p.channels)
		x := sndXferi{
			buf:    uintptr(unsafe.Pointer(&buf[off])),
			frames: frames - uint64(written),
		}
		err := ioctl(p.fd, sndPCMIoctlWriteIFrame, unsafe.Pointer(&x))
		if err != nil {
			if err == syscall.EPIPE || err == syscall.ESTRPIPE {
				_ = p.prepare()
				continue
			}
			return written, err
		}
		if x.result <= 0 {
			return written, fmt.Errorf("short write: %d", x.result)
		}
		written += int(x.result)
	}
	return written, nil
}
