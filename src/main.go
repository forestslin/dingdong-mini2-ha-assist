package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hajimehoshi/go-mp3"
)

type Config struct {
	HAURL          string  `json:"ha_url"`
	HAToken        string  `json:"ha_token"`
	PipelineID     string  `json:"pipeline_id"`
	WakeTemplate   string  `json:"wake_template"`
	WakeThresh     float64 `json:"wake_thresh"`
	BargeThresh    float64 `json:"barge_thresh,omitempty"`
	MicDBThresh    float64 `json:"mic_db_thresh"`
	Volume         int     `json:"volume"`
	Muted          bool    `json:"muted,omitempty"`
	QwenTTSKey     string  `json:"qwen_tts_key"`
	QwenTTSBaseURL string  `json:"qwen_tts_base_url"`
	QwenTTSModel   string  `json:"qwen_tts_model"`
	QwenTTSVoice   string  `json:"qwen_tts_voice"`
	QwenASRModel   string  `json:"qwen_asr_model,omitempty"`
	HAAgentID      string  `json:"ha_agent_id,omitempty"`
}

const (
	defaultCfgPath = "/data/opt/ha-assist.json"
	logFilePath    = "/data/opt/ha-assist.log"
)

var (
	logMu sync.Mutex
)

func logf(format string, args ...interface{}) {
	msg := fmt.Sprintf("[%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, args...))
	fmt.Print(msg)
	logMu.Lock()
	defer logMu.Unlock()
	if st, err := os.Stat(logFilePath); err == nil && st.Size() > 131072 {
		_ = os.Rename(logFilePath, logFilePath+".old")
	}
	if f, err := os.OpenFile(logFilePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644); err == nil {
		_, _ = f.WriteString(msg)
		_ = f.Close()
	}
}

func loadConfig(path string) Config {
	cfg := Config{
		HAURL:        "http://homeassistant.local:8123",
		WakeTemplate: "/data/opt/wake.tmpl",
		WakeThresh:   16.5,
		MicDBThresh:  -42.0,
		Volume:       75,
	}
	b, err := os.ReadFile(path)
	if err == nil {
		_ = json.Unmarshal(b, &cfg)
	}
	if cfg.WakeThresh <= 0 {
		cfg.WakeThresh = 16.5
	}
	if cfg.Volume <= 0 || cfg.Volume > 100 {
		cfg.Volume = 75
	}
	return cfg
}

func saveConfig(path string, cfg Config) {
	b, _ := json.MarshalIndent(cfg, "", "  ")
	_ = os.WriteFile(path, b, 0600)
}

func initAudioPath() {
	cmds := [][]string{
		{"amixer", "-c", "0", "cset", "name=O03 I05 Switch", "1"},
		{"amixer", "-c", "0", "cset", "name=O04 I06 Switch", "1"},
		{"amixer", "-c", "0", "cset", "name=INT ADDA O03_O04 Switch", "1"},
		{"amixer", "-c", "0", "cset", "name=HPOUT Mux", "AUDIO_AMP"},
		{"amixer", "-c", "0", "cset", "name=HP Ext Amp Switch", "1"},
		{"amixer", "-c", "0", "cset", "name=O05 I05 Switch", "1"},
		{"amixer", "-c", "0", "cset", "name=O06 I06 Switch", "1"},
		{"amixer", "-c", "0", "cset", "name=Codec_DL_Switch", "1"},
		{"amixer", "-c", "0", "cset", "name=Master Volume", "100"},
		{"amixer", "-c", "0", "cset", "name=Master Switch", "1"},
		{"amixer", "-c", "0", "cset", "name=DAC Master Volume", "30"},
		{"amixer", "-c", "0", "cset", "name=Audio Amp Playback Volume", "2"},
		{"amixer", "-c", "0", "cset", "name=Channel Switch", "1"},
		{"amixer", "-c", "0", "cset", "name=Channel1 enable", "1"},
		{"amixer", "-c", "0", "cset", "name=Channel2 enable", "1"},
		{"amixer", "-c", "0", "cset", "name=Channel3 enable", "1"},
		{"amixer", "-c", "0", "cset", "name=Channel4 enable", "1"},
	}
	for _, c := range cmds {
		_ = exec.Command(c[0], c[1:]...).Run()
	}
	_ = os.WriteFile("/sys/class/accdet/accdet/switch_attrs/switch_control", []byte("1"), 0644)
}

func genToneStereo(rate int, freq float64, durMs int, vol float64) []int16 {
	n := rate * durMs / 1000
	out := make([]int16, n*2)
	for i := 0; i < n; i++ {
		t := float64(i) / float64(rate)
		env := 1.0
		if i < rate/100 {
			env = float64(i) / float64(rate/100)
		} else if i > n-rate/50 {
			env = float64(n-i) / float64(rate/50)
		}
		v := int16(math.Sin(2*math.Pi*freq*t) * env * vol * 16000)
		out[i*2] = v
		out[i*2+1] = v
	}
	return out
}

type speakerPlayer struct {
	mu      sync.Mutex
	volPct  int32
	playing int32
	refRing *refRingBuffer
}

func (s *speakerPlayer) setVolume(pct int) {
	if pct < 5 {
		pct = 5
	}
	if pct > 100 {
		pct = 100
	}
	atomic.StoreInt32(&s.volPct, int32(pct))
	logf("Volume set to %d%%", pct)
}

func (s *speakerPlayer) scaleStereo(buf []int16) {
	gain := float64(atomic.LoadInt32(&s.volPct)) / 100.0
	for i := range buf {
		v := float64(buf[i]) * gain
		if v > 32767 {
			buf[i] = 32767
		} else if v < -32768 {
			buf[i] = -32768
		} else {
			buf[i] = int16(v)
		}
	}
}

func resampleStereo(in []int16, inRate, outRate uint32) []int16 {
	if inRate == outRate || len(in) < 4 {
		return in
	}
	inFrames := len(in) / 2
	outFrames := int(uint64(inFrames) * uint64(outRate) / uint64(inRate))
	if outFrames <= 0 {
		return nil
	}
	out := make([]int16, outFrames*2)
	ratio := float64(inRate) / float64(outRate)
	for i := 0; i < outFrames; i++ {
		pos := float64(i) * ratio
		idx := int(pos)
		frac := pos - float64(idx)
		if idx >= inFrames-1 {
			out[i*2] = in[(inFrames-1)*2]
			out[i*2+1] = in[(inFrames-1)*2+1]
		} else {
			l0, r0 := float64(in[idx*2]), float64(in[idx*2+1])
			l1, r1 := float64(in[(idx+1)*2]), float64(in[(idx+1)*2+1])
			out[i*2] = int16(l0 + (l1-l0)*frac)
			out[i*2+1] = int16(r0 + (r1-r0)*frac)
		}
	}
	return out
}

func openPlaybackAuto(rate uint32) (*alsaPCM, uint32, error) {
	candidates := []uint32{rate, 48000, 44100, 16000}
	var lastErr error
	seen := make(map[uint32]bool)
	for _, r := range candidates {
		if r == 0 || seen[r] {
			continue
		}
		seen[r] = true
		dev, err := openPCM("/dev/snd/pcmC0D0p", false, 2, r, 1024, 4)
		if err == nil {
			return dev, r, nil
		}
		lastErr = err
	}
	return nil, 0, lastErr
}

func (s *speakerPlayer) playStereo(ctx context.Context, rate uint32, pcm []int16) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	atomic.StoreInt32(&s.playing, 1)
	defer atomic.StoreInt32(&s.playing, 0)

	dev, actualRate, err := openPlaybackAuto(rate)
	if err != nil {
		return err
	}
	defer dev.close()
	if actualRate != rate {
		pcm = resampleStereo(pcm, rate, actualRate)
	}

	const chunk = 2048 // 1024 stereo frames
	buf := make([]int16, chunk)
	for i := 0; i < len(pcm); i += chunk {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		end := i + chunk
		if end > len(pcm) {
			end = len(pcm)
		}
		n := copy(buf, pcm[i:end])
		s.scaleStereo(buf[:n])
		if _, err := dev.writeFrames(buf[:n]); err != nil {
			return err
		}
	}
	dev.drain()
	return nil
}

func (s *speakerPlayer) playChime(notes []float64, durMs int) {
	var all []int16
	for _, f := range notes {
		all = append(all, genToneStereo(48000, f, durMs, 0.7)...)
	}
	if err := s.playStereo(context.Background(), 48000, all); err != nil {
		logf("playChime err: %v", err)
	}
}

func (s *speakerPlayer) playAudioBytes(ctx context.Context, data []byte, ctype string) error {
	// WAV check
	if len(data) > 44 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WAVE" {
		rate := binary.LittleEndian.Uint32(data[24:28])
		ch := int(binary.LittleEndian.Uint16(data[22:24]))
		raw := data[44:]
		if ch == 1 {
			n := len(raw) / 2
			st := make([]int16, n*2)
			for i := 0; i < n; i++ {
				v := int16(binary.LittleEndian.Uint16(raw[i*2 : i*2+2]))
				st[i*2], st[i*2+1] = v, v
			}
			return s.playStereo(ctx, rate, st)
		}
		n := len(raw) / 2
		st := make([]int16, n)
		for i := 0; i < n; i++ {
			st[i] = int16(binary.LittleEndian.Uint16(raw[i*2 : i*2+2]))
		}
		return s.playStereo(ctx, rate, st)
	}

	// Streaming MP3 decode -> resample -> play immediately (low time-to-first-audio!)
	dec, err := mp3.NewDecoder(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("mp3 decode: %w (ctype=%s len=%d)", err, ctype, len(data))
	}
	rate := uint32(dec.SampleRate())
	s.mu.Lock()
	defer s.mu.Unlock()
	atomic.StoreInt32(&s.playing, 1)
	defer atomic.StoreInt32(&s.playing, 0)

	dev, actualRate, err := openPlaybackAuto(rate)
	if err != nil {
		return err
	}
	defer dev.close()
	if s.refRing != nil {
		s.refRing.reset()
	}

	// Write in 20ms stereo chunks (960 frames @ 48kHz = 1920 int16) so refRing stays tight (<2ms jitter) for AEC!
	step := int(actualRate) / 50 * 2
	if step < 640 {
		step = 640
	}
	rawBuf := make([]byte, 4096)
	var pcmIn []int16
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		n, rerr := dec.Read(rawBuf)
		if n > 0 {
			ns := n / 2
			if cap(pcmIn) < ns {
				pcmIn = make([]int16, ns)
			} else {
				pcmIn = pcmIn[:ns]
			}
			for i := 0; i < ns; i++ {
				pcmIn[i] = int16(binary.LittleEndian.Uint16(rawBuf[i*2 : i*2+2]))
			}
			out := pcmIn
			if actualRate != rate {
				out = resampleStereo(pcmIn, rate, actualRate)
			}
			s.scaleStereo(out)
			for off := 0; off < len(out); off += step {
				select {
				case <-ctx.Done():
					return ctx.Err()
				default:
				}
				end := off + step
				if end > len(out) {
					end = len(out)
				}
				sub := out[off:end]
				if s.refRing != nil {
					s.refRing.pushStereoResampled(sub, actualRate)
				}
				if _, werr := dev.writeFrames(sub); werr != nil {
					return werr
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	dev.drain()
	return nil
}

func rmsDB(samples []int16) float64 {
	if len(samples) == 0 {
		return -100
	}
	var sum float64
	for _, s := range samples {
		v := float64(s)
		sum += v * v
	}
	rms := math.Sqrt(sum / float64(len(samples)))
	if rms < 1e-6 {
		return -100
	}
	return 20 * math.Log10(rms/32768.0)
}

func readAECChunk32(capDev *alsaPCM, aec *nlmsAEC, raw []int32, mic, rL, rR []float64, out []int16) ([]int16, error) {
	frames, err := capDev.readFrames32(raw)
	if err != nil || frames <= 0 {
		return out[:0], err
	}
	_ = aec
	_ = rL
	_ = rR
	if cap(out) < frames {
		out = make([]int16, frames)
	} else {
		out = out[:frames]
	}
	for i := 0; i < frames; i++ {
		base := i * 8
		// Verified on 2019-10-12 Samsung LS-TOP2: ch0..ch3 are active mics (ch4=0, ch5..7 mirror ch1..3).
		m := (float64(raw[base+0]>>16) + float64(raw[base+1]>>16) + float64(raw[base+2]>>16) + float64(raw[base+3]>>16)) / 4.0
		if m > 32767 {
			m = 32767
		} else if m < -32768 {
			m = -32768
		}
		out[i] = int16(m)
	}
	return out, nil
}

func runEnroll(cfg Config, count int) {
	initAudioPath()
	led := newLEDController()
	player := &speakerPlayer{refRing: newRefRingBuffer(48000)}
	player.setVolume(cfg.Volume)
	ext := newMFCCExtractor()
	aec := newNLMSAEC(128, 0.25)

	capDev, err := openPCMFormat("/dev/snd/pcmC0D1c", true, pcmFormatS32LE, 8, 16000, 320, 4)
	if err != nil {
		logf("enroll open capture err: %v", err)
		os.Exit(1)
	}
	defer capDev.close()

	const frames = 320 // 20ms
	raw := make([]int32, frames*8)
	mic := make([]float64, frames)
	rL := make([]float64, frames)
	rR := make([]float64, frames)
	mono := make([]int16, frames)

	var tmpls []wakeTemplate
	// Use the exact same frame-by-frame MFCC segmentation as runDaemon (60ms pre-roll + trailing silence trimmed!)
	const enrollPreRoll = 6
	const enrollSilentStop = 28 // 280ms pause ends the wake word cleanly
	logf("=== 开始录制 %d 条「智能管家」唤醒词模板 ===", count)
	fmt.Println("提示：请用【平时自然语速】说「智能管家」（不要刻意拖慢），听到提示音后直接说即可！")
	for i := 1; i <= count; i++ {
		fmt.Printf("\n[%d/%d] 听到提示音且蓝灯亮起后，请说「智能管家」...\n", i, count)
		led.Set(ledWake)
		player.playChime([]float64{660, 880}, 110)
		time.Sleep(150 * time.Millisecond)
		led.Set(ledListening)

		var (
			hopBuf    []int16
			preRoll   [][]float32
			segFrames [][]float32
			inSeg     bool
			segSilent int
		)
		for t := 0; t < 180; t++ { // 180 * 20ms = 3.6s max
			chunk, err := readAECChunk32(capDev, aec, raw, mic, rL, rR, mono)
			if err != nil || len(chunk) == 0 {
				continue
			}
			hopBuf = append(hopBuf, chunk...)
			done := false
			for len(hopBuf) >= wakeWinLen {
				vec, db := ext.frame(hopBuf[:wakeWinLen])
				hopBuf = hopBuf[wakeHop:]
				if !inSeg {
					if db > cfg.MicDBThresh {
						inSeg = true
						segFrames = append(segFrames[:0], preRoll...)
						segFrames = append(segFrames, vec)
						segSilent = 0
					} else {
						preRoll = append(preRoll, vec)
						if len(preRoll) > enrollPreRoll {
							preRoll = preRoll[len(preRoll)-enrollPreRoll:]
						}
					}
				} else {
					segFrames = append(segFrames, vec)
					if db < cfg.MicDBThresh-3 {
						segSilent++
						if segSilent >= enrollSilentStop {
							done = true
							break
						}
					} else {
						segSilent = 0
					}
					if len(segFrames) >= 200 {
						done = true
						break
					}
				}
			}
			if done {
				break
			}
		}
		led.Set(ledThinking)
		end := len(segFrames) - segSilent
		if end < 0 {
			end = 0
		}
		seq := segFrames[:end]
		if len(seq) < 35 {
			fmt.Printf("  太短 (%d 帧)，请靠近一点再说一遍\n", len(seq))
			led.Set(ledError)
			i--
			time.Sleep(1 * time.Second)
			continue
		}
		norm := cmnNormalize(seq)
		tmpls = append(tmpls, wakeTemplate{frames: norm})
		fmt.Printf("  OK! 录制完成 (%d 帧 / %.2fs)\n", len(norm), float64(len(norm))*0.01)
		player.playChime([]float64{988}, 90)
		led.Set(ledIdle)
		time.Sleep(700 * time.Millisecond)
	}

	if err := saveWakeTemplates(cfg.WakeTemplate, tmpls); err != nil {
		logf("save template err: %v", err)
		os.Exit(1)
	}
	for i := 0; i < len(tmpls); i++ {
		for j := i + 1; j < len(tmpls); j++ {
			fmt.Printf("  模板一致性 T%d(%d)-T%d(%d): DTW=%.2f\n", i+1, len(tmpls[i].frames), j+1, len(tmpls[j].frames), dtwDistance(tmpls[i].frames, tmpls[j].frames))
		}
	}
	logf("已保存 %d 条唤醒词模板 -> %s", len(tmpls), cfg.WakeTemplate)
}

func isGoodbyePhrase(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return false
	}
	goodbyes := []string{"退下", "再见", "拜拜", "不用了", "没事了", "可以了", "结束对话", "停止", "闭嘴", "安静", "晚安"}
	for _, g := range goodbyes {
		if strings.Contains(s, g) {
			return true
		}
	}
	return false
}

func runDaemon(cfg Config) {
	initAudioPath()
	led := newLEDController()
	player := &speakerPlayer{refRing: newRefRingBuffer(48000)}
	player.setVolume(cfg.Volume)

	led.Set(ledBoot)
	player.playChime([]float64{523, 659, 784}, 90)
	time.Sleep(400 * time.Millisecond)
	led.Set(ledIdle)

	var tmpls []wakeTemplate
	loadTmpls := func() {
		if t, err := loadWakeTemplates(cfg.WakeTemplate); err == nil && len(t) > 0 {
			tmpls = t
			logf("Loaded %d wake template(s) from %s (thresh=%.2f)", len(tmpls), cfg.WakeTemplate, cfg.WakeThresh)
		} else {
			logf("No wake template yet at %s (button O/Mic wake ready; run 'enroll' to enable voice wake)", cfg.WakeTemplate)
		}
	}
	loadTmpls()

	var (
		turnMu     sync.Mutex
		turnCancel context.CancelFunc
		inTurn     int32
		muted      int32
		lastConvID string
	)
	if cfg.Muted {
		atomic.StoreInt32(&muted, 1)
	}
	wakeReqCh := make(chan string, 1)
	bridge := newHADashboardBridge(&cfg, len(tmpls))
	if cfg.Muted {
		bridge.setMuted(true)
	}
	stopBridge := make(chan struct{})
	defer close(stopBridge)

	speakDirect := func(ctx context.Context, text string) error {
		bridge.setState("播报中")
		defer bridge.setState("待机")
		var (
			data  []byte
			ctype string
			err   error
		)
		if cfg.QwenTTSKey != "" {
			data, ctype, err = synthesizeQwenTTS(ctx, cfg, text)
			if err != nil {
				logf("qwen-tts err (%v), falling back to HA Piper", err)
			}
		}
		if err != nil || cfg.QwenTTSKey == "" {
			data, ctype, err = synthesizeHATTSFallback(ctx, cfg, text)
			if err != nil {
				return err
			}
		}
		led.Set(ledSpeaking)
		defer led.Set(ledIdle)
		return player.playAudioBytes(ctx, data, ctype)
	}

	stopTurn := func() {
		turnMu.Lock()
		if turnCancel != nil {
			turnCancel()
			turnCancel = nil
		}
		turnMu.Unlock()
		led.Set(ledStop)
		bridge.setState("待机")
	}

	triggerWake := func(reason string) {
		if atomic.LoadInt32(&inTurn) == 1 {
			logf("Barge-in (%s): cancelling current turn", reason)
			turnMu.Lock()
			if turnCancel != nil {
				turnCancel()
				turnCancel = nil
			}
			turnMu.Unlock()
			time.Sleep(100 * time.Millisecond)
		}
		select {
		case wakeReqCh <- reason:
		default:
		}
	}

	bridge.onSpeak = func(text string) error {
		logf("Remote speak: %q", text)
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		return speakDirect(ctx, text)
	}
	bridge.onSetVolume = func(level int) {
		player.setVolume(level)
		v := int(atomic.LoadInt32(&player.volPct))
		cfg.Volume = v
		saveConfig(defaultCfgPath, cfg)
		bridge.setVolume(v)
	}
	bridge.onSetMute = func(m bool) {
		if m {
			atomic.StoreInt32(&muted, 1)
			logf("Mic wake MUTED")
		} else {
			atomic.StoreInt32(&muted, 0)
			logf("Mic wake UNMUTED")
		}
		cfg.Muted = m
		saveConfig(defaultCfgPath, cfg)
		bridge.setMuted(m)
	}
	bridge.onWake = triggerWake
	bridge.onStop = stopTurn
	bridge.onChime = func() {
		player.playChime([]float64{659, 988}, 80)
	}
	bridge.start(stopBridge)

	startKeyListener(
		func() { triggerWake("button") },
		func() { stopTurn() },
		func(delta int) {
			cur := int(atomic.LoadInt32(&player.volPct))
			nxt := cur + delta*10
			player.setVolume(nxt)
			v := int(atomic.LoadInt32(&player.volPct))
			cfg.Volume = v
			saveConfig(defaultCfgPath, cfg)
			bridge.setVolume(v)
		},
	)

	// Open 8ch mic + loopback capture (S32_LE)
	capDev, err := openPCMFormat("/dev/snd/pcmC0D1c", true, pcmFormatS32LE, 8, 16000, 320, 4)
	if err != nil {
		logf("FATAL open capture pcmC0D1c: %v", err)
		led.Set(ledError)
		os.Exit(1)
	}
	defer capDev.close()
	logf("Capture pcmC0D1c open (8ch S32_LE 16kHz). ha-assist ready -> HA %s (pipeline=%s)", cfg.HAURL, cfg.PipelineID)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	const frames = 320 // 20ms
	raw := make([]int32, frames*8)
	mic := make([]float64, frames)
	rL := make([]float64, frames)
	rR := make([]float64, frames)
	mono := make([]int16, frames)

	ext := newMFCCExtractor()
	aec := newNLMSAEC(128, 0.25)

	// Ring state for local wake word segmentation (with 150ms pre-roll so initial '智' is never clipped!)
	var (
		inSeg        bool
		segFrames    [][]float32
		preRoll      [][]float32
		segSilent    int
		segTotal     int
		hopBuf       []int16
		lastWakeTime time.Time
	)

	// Monitor mic during TTS playback with ENVELOPE-ALIGNED MEL-DOMAIN SPECTRAL ECHO SUPPRESSION
	// + sliding-window DTW! Immune to ALSA jitter, amp phase shift, and speaker nonlinearity.
	waitPlayWithBargeIn := func(ctx context.Context, cancel context.CancelFunc, playErrCh <-chan error) (barged bool, bargeReason string, playErr error) {
		var (
			pHop        []int16
			ringRaw     [][]float32
			ringClean   [][]float32
			hopCount    int
			minRawScore = 999.0
			minSupScore = 999.0
			minWin      int
			envLag      int
			envCorr     float64
			lagLocked   bool
			micEnvHist  []float64
			refEnvHist  []float64
			refSnap     = make([]float64, 24000)
			refFrameI16 = make([]int16, wakeWinLen)
			micMel      = make([]float64, wakeNMel)
			refMel      = make([]float64, wakeNMel)
			cleanMel    = make([]float64, wakeNMel)
			sumMicPow   = 0.0
			sumClnPow   = 0.0
			cntPow      = 0
			refExt      = newMFCCExtractor()
			melSup      = newMelEchoSuppressor()
		)
		const maxRing = 96
		startAt := time.Now()
		bargeThresh := cfg.BargeThresh
		if bargeThresh <= 0 {
			bargeThresh = cfg.WakeThresh - 1.5
		}
		if bargeThresh < 19.5 {
			bargeThresh = 19.5
		}
		defer func() {
			if cntPow > 0 {
				erle := 10.0 * math.Log10((sumMicPow+1e-9)/(sumClnPow+1e-9))
				logf("barge mel: locked=%v envLag=%dms envCorr=%.2f melERLE=%.1fdB minRaw=%.2f minSup=%.2f(win=%d) thresh=%.2f",
					lagLocked, envLag*10, envCorr, erle, minRawScore, minSupScore, minWin, bargeThresh)
			}
		}()
		for {
			select {
			case err := <-playErrCh:
				return false, "", err
			case <-ctx.Done():
				return false, "", ctx.Err()
			default:
			}
			chunk, err := readAECChunk32(capDev, aec, raw, mic, rL, rR, mono)
			if err != nil || len(chunk) == 0 {
				time.Sleep(5 * time.Millisecond)
				continue
			}
			if len(tmpls) == 0 || atomic.LoadInt32(&muted) == 1 || time.Since(startAt) < 250*time.Millisecond {
				continue
			}
			pHop = append(pHop, chunk...)
			for len(pHop) >= wakeWinLen {
				var db float64
				micMel, db = ext.melPower(pHop[:wakeWinLen], micMel)
				pHop = pHop[wakeHop:]
				rawVec := ext.mfccFromMel(micMel)
				ringRaw = append(ringRaw, rawVec)
				if len(ringRaw) > maxRing {
					ringRaw = ringRaw[len(ringRaw)-maxRing:]
				}

				// Record 10ms RMS envelope for phase-invariant lag estimation (up to 650ms!)
				if !lagLocked && player.refRing != nil {
					micEnvHist = append(micEnvHist, math.Pow(10.0, db/20.0))
					if len(micEnvHist) >= 60 {
						// Build ref 10ms envelope from last 1500ms (24000 samples)
						got := player.refRing.snapshotRecent(refSnap, 24000)
						nEnv := (got - wakeWinLen) / wakeHop
						if nEnv > len(micEnvHist)+12 {
							refEnvHist = refEnvHist[:0]
							for pos := 0; pos+wakeWinLen <= got; pos += wakeHop {
								var ss float64
								for k := 0; k < wakeWinLen; k += 2 {
									v := refSnap[pos+k]
									ss += v * v
								}
								refEnvHist = append(refEnvHist, math.Sqrt(ss/float64(wakeWinLen/2))/32768.0)
							}
							bl, bc := estimateEnvLag(micEnvHist, refEnvHist, 65)
							if bc > envCorr {
								envCorr = bc
							}
							if bc >= 0.50 {
								envLag = bl
								lagLocked = true
								melSup.reset()
							} else if len(micEnvHist) > 90 {
								micEnvHist = micEnvHist[len(micEnvHist)-55:]
							}
						}
					}
				}

				cleanVec := rawVec
				if lagLocked && player.refRing != nil {
					need := wakeWinLen + envLag*wakeHop
					if need <= len(refSnap) {
						got := player.refRing.snapshotRecent(refSnap, need)
						if got >= need {
							for k := 0; k < wakeWinLen; k++ {
								v := refSnap[k]
								if v > 32767 {
									v = 32767
								} else if v < -32768 {
									v = -32768
								}
								refFrameI16[k] = int16(v)
							}
							refMel, _ = refExt.melPower(refFrameI16, refMel)
							cleanMel = melSup.apply(micMel, refMel, cleanMel)
							cleanVec = ext.mfccFromMel(cleanMel)
							var sm, sc float64
							for m := 0; m < wakeNMel; m++ {
								sm += micMel[m]
								sc += cleanMel[m]
							}
							sumMicPow += sm
							sumClnPow += sc
							cntPow++
						}
					}
				}
				ringClean = append(ringClean, cleanVec)
				if len(ringClean) > maxRing {
					ringClean = ringClean[len(ringClean)-maxRing:]
				}

				hopCount++
				if hopCount%10 == 0 && len(ringRaw) >= 68 {
					for _, wlen := range []int{68, 76, 84} {
						if len(ringRaw) < wlen {
							continue
						}
						sr := bestDTWScore(cmnNormalize(ringRaw[len(ringRaw)-wlen:]), tmpls)
						if sr < minRawScore {
							minRawScore = sr
						}
						sc := sr
						if lagLocked {
							sup := bestDTWScore(cmnNormalize(ringClean[len(ringClean)-wlen:]), tmpls)
							if sup < minSupScore {
								minSupScore = sup
								minWin = wlen
							}
							// Never let low-ERLE suppression worsen the raw match score
							if sup < sc {
								sc = sup
							}
						} else if sr < minSupScore {
							minSupScore = sr
							minWin = wlen
						}
						if sc <= bargeThresh {
							logf("VOICE BARGE-IN! score=%.2f raw=%.2f (win=%d, thresh=%.2f, envLag=%dms, corr=%.2f)", sc, sr, wlen, bargeThresh, envLag*10, envCorr)
							cancel()
							<-playErrCh
							return true, fmt.Sprintf("barge:%.2f", sc), nil
						}
					}
				}
			}
		}
	}

	// runTurn executes one voice turn; returns (followUp, bargeReason)
	runTurn := func(reason string, followUp bool) (nextFollowUp bool, bargeReason string) {
		atomic.StoreInt32(&inTurn, 1)
		ctx, cancel := context.WithCancel(context.Background())
		turnMu.Lock()
		turnCancel = cancel
		turnMu.Unlock()
		defer func() {
			turnMu.Lock()
			turnCancel = nil
			turnMu.Unlock()
			cancel()
			atomic.StoreInt32(&inTurn, 0)
		}()

		tWake := time.Now()
		if followUp {
			logf("=== FOLLOW-UP (conv=%s) ===", lastConvID)
		} else {
			logf("=== WAKE (%s) ===", reason)
		}
		led.Set(ledWake)
		bridge.recordWake()
		bridge.setState("聆听中")

		useQwenASR := cfg.QwenTTSKey != "" && cfg.QwenASRModel != ""
		convToSend := ""
		if followUp {
			convToSend = lastConvID
		}

		// Capture audio locally (and stream to HA Whisper in parallel only if Qwen ASR isn't active)
		var (
			audioCh   chan []int16
			ttsDone   chan struct{}
			pcmBuf    []int16
			heardText string
			ttsURL    string
			replyText string
			outConvID string
			haErr     error
		)
		if !useQwenASR {
			audioCh = make(chan []int16, 128)
			ttsDone = make(chan struct{})
			go func() {
				defer close(ttsDone)
				heardText, ttsURL, replyText, outConvID, haErr = runHAPipelineTurn(ctx, cfg, convToSend, audioCh, led.Set, logf)
			}()
		}
		if followUp {
			player.playChime([]float64{784}, 55)
		} else {
			player.playChime([]float64{659, 988}, 60)
		}

		// Capture user speech up to 12s; wait 5s in follow-up window (3.6s after wake)
		led.Set(ledListening)
		speechStarted := false
		silentTicks := 0
		maxTicks := 600 // 12s
		minWaitTicks := 180
		if followUp {
			minWaitTicks = 250 // 5.0s follow-up window!
		}
		tEndSpeech := time.Now()
		for t := 0; t < maxTicks; t++ {
			if !useQwenASR {
				select {
				case <-ctx.Done():
					close(audioCh)
					<-ttsDone
					return false, ""
				case <-ttsDone:
					close(audioCh)
					goto afterHA
				default:
				}
			} else {
				select {
				case <-ctx.Done():
					return false, ""
				default:
				}
			}
			chunk, err := readAECChunk32(capDev, aec, raw, mic, rL, rR, mono)
			if err != nil || len(chunk) == 0 {
				continue
			}
			if useQwenASR {
				pcmBuf = append(pcmBuf, chunk...)
			} else {
				cp := make([]int16, len(chunk))
				copy(cp, chunk)
				select {
				case audioCh <- cp:
				default:
				}
			}
			db := rmsDB(chunk)
			if !speechStarted {
				if db > cfg.MicDBThresh {
					speechStarted = true
					silentTicks = 0
				} else if t > minWaitTicks {
					if followUp {
						logf("Follow-up window silent, returning to idle")
					} else {
						logf("No speech detected, closing turn")
					}
					break
				}
			} else {
				if db < cfg.MicDBThresh-3 {
					silentTicks++
					if silentTicks >= 23 { // 460ms silence (snappy turn-taking!)
						break
					}
				} else {
					silentTicks = 0
				}
			}
		}
		tEndSpeech = time.Now()
		if !useQwenASR {
			close(audioCh)
		}
		if !speechStarted {
			if !useQwenASR {
				cancel()
				<-ttsDone
			}
			led.Set(ledIdle)
			bridge.setState("待机")
			if followUp {
				lastConvID = ""
			}
			return false, ""
		}
		logf("Speech ended (+%dms from wake), waiting HA...", tEndSpeech.Sub(tWake).Milliseconds())
		led.Set(ledThinking)
		bridge.setState("思考中")
		if useQwenASR {
			tASR := time.Now()
			asrText, aerr := transcribeQwenASR(ctx, cfg, pcmBuf)
			if aerr != nil {
				logf("qwen-asr err (%v), falling back to HA Whisper", aerr)
				fbCh := make(chan []int16, 1)
				fbDone := make(chan struct{})
				go func() {
					defer close(fbDone)
					heardText, ttsURL, replyText, outConvID, haErr = runHAPipelineTurn(ctx, cfg, convToSend, fbCh, led.Set, logf)
				}()
				// Send buffered audio in 320-sample chunks
				for i := 0; i < len(pcmBuf); i += 320 {
					end := i + 320
					if end > len(pcmBuf) {
						end = len(pcmBuf)
					}
					fbCh <- pcmBuf[i:end]
				}
				close(fbCh)
				<-fbDone
			} else if strings.TrimSpace(asrText) == "" {
				logf("QwenASR empty transcript (+%dms)", time.Since(tASR).Milliseconds())
				led.Set(ledIdle)
				bridge.setState("待机")
				return false, ""
			} else {
				heardText = asrText
				logf("STT(qwen +%dms): %q", time.Since(tASR).Milliseconds(), heardText)
				replyText, outConvID, haErr = callHAConversation(ctx, cfg, heardText, convToSend)
				if haErr == nil {
					logf("INTENT: %q", replyText)
				}
			}
		} else {
			<-ttsDone
		}

	afterHA:
		tHAResp := time.Now()
		if outConvID != "" {
			lastConvID = outConvID
		}
		if haErr != nil && ttsURL == "" && replyText == "" {
			logf("HA turn error: %v", haErr)
			led.Set(ledError)
			bridge.setState("异常")
			time.AfterFunc(3*time.Second, func() { bridge.setState("待机") })
			return false, ""
		}
		if heardText != "" || replyText != "" {
			bridge.recordTurn(heardText, replyText, tHAResp.Sub(tEndSpeech).Milliseconds())
		}
		wantFollowUp := !isGoodbyePhrase(heardText)
		if cfg.QwenTTSKey != "" && replyText != "" {
			chunks := splitSentencesForTTS(replyText)
			type ttsItem struct {
				data  []byte
				ctype string
				err   error
				ms    int64
			}
			// Synthesize ALL sentence chunks concurrently in parallel — chunk #1 starts playing in ~0.5s!
			chans := make([]chan ttsItem, len(chunks))
			for i, seg := range chunks {
				ch := make(chan ttsItem, 1)
				chans[i] = ch
				go func(text string, out chan<- ttsItem) {
					ts := time.Now()
					d, ct, e := synthesizeQwenTTS(ctx, cfg, text)
					out <- ttsItem{data: d, ctype: ct, err: e, ms: time.Since(ts).Milliseconds()}
				}(seg, ch)
			}

			// Wait ONLY for chunk #1 before starting playback!
			first := <-chans[0]
			if first.err != nil {
				logf("qwen-tts chunk0 err: %v — falling back to HA Piper", first.err)
				data, ctype, err := synthesizeHATTSFallback(ctx, cfg, replyText)
				if err != nil {
					logf("piper fallback err: %v", err)
					led.Set(ledError)
					bridge.setState("异常")
					return false, ""
				}
				first = ttsItem{data: data, ctype: ctype, ms: time.Since(tHAResp).Milliseconds()}
				chans = chans[:1]
			} else {
				logf("QwenTTS(%s) TTFA %dms (HA+%dms, %d chunks, c0=%dB) -> playing", cfg.QwenTTSVoice, first.ms, tHAResp.Sub(tEndSpeech).Milliseconds(), len(chunks), len(first.data))
			}

			bridge.recordTurn(heardText, replyText, time.Since(tEndSpeech).Milliseconds())
			bridge.setState("播报中")
			led.Set(ledSpeaking)
			playErrCh := make(chan error, 1)
			go func() {
				if err := player.playAudioBytes(ctx, first.data, first.ctype); err != nil {
					playErrCh <- err
					return
				}
				for i := 1; i < len(chans); i++ {
					select {
					case <-ctx.Done():
						playErrCh <- ctx.Err()
						return
					case nxt := <-chans[i]:
						if nxt.err != nil {
							logf("qwen-tts chunk%d err: %v", i, nxt.err)
							continue
						}
						if err := player.playAudioBytes(ctx, nxt.data, nxt.ctype); err != nil {
							playErrCh <- err
							return
						}
					}
				}
				playErrCh <- nil
			}()
			barged, br, perr := waitPlayWithBargeIn(ctx, cancel, playErrCh)
			if barged {
				return false, br
			}
			if perr != nil && perr != context.Canceled {
				logf("TTS playback err: %v", perr)
				led.Set(ledError)
				bridge.setState("异常")
				return false, ""
			}
			if perr == context.Canceled {
				return false, ""
			}
			led.Set(ledIdle)
			bridge.setState("待机")
			return wantFollowUp, ""
		}
		if ttsURL != "" {
			data, ctype, err := downloadTTS(cfg, ttsURL)
			if err != nil {
				logf("TTS download err: %v", err)
				led.Set(ledError)
				bridge.setState("异常")
				return false, ""
			}
			logf("TTS ready (%dB, HA+%dms, dl+%dms) -> streaming play", len(data), tHAResp.Sub(tEndSpeech).Milliseconds(), time.Since(tHAResp).Milliseconds())
			bridge.recordTurn(heardText, replyText, time.Since(tEndSpeech).Milliseconds())
			bridge.setState("播报中")
			led.Set(ledSpeaking)
			playErrCh := make(chan error, 1)
			go func() {
				playErrCh <- player.playAudioBytes(ctx, data, ctype)
			}()
			barged, br, perr := waitPlayWithBargeIn(ctx, cancel, playErrCh)
			if barged {
				return false, br
			}
			if perr != nil && perr != context.Canceled {
				logf("TTS playback err: %v", perr)
				led.Set(ledError)
				bridge.setState("异常")
				return false, ""
			}
			if perr == context.Canceled {
				return false, ""
			}
			led.Set(ledIdle)
			bridge.setState("待机")
			return wantFollowUp, ""
		}
		led.Set(ledIdle)
		bridge.setState("待机")
		return false, ""
	}

	// Execute a full conversation session (initial wake + voice barge-in + continuous follow-ups)
	runSession := func(initialReason string) {
		reason := initialReason
		followUp := false
		for {
			nextFU, bargeR := runTurn(reason, followUp)
			if bargeR != "" {
				reason = bargeR
				followUp = false
				continue
			}
			if nextFU {
				// Short pause so trailing speaker echo fades before follow-up listening
				time.Sleep(220 * time.Millisecond)
				followUp = true
				reason = "follow-up"
				continue
			}
			lastConvID = ""
			return
		}
	}

	// Main capture + local wake loop
	for {
		select {
		case <-sigCh:
			logf("Shutting down...")
			led.Set(ledIdle)
			return
		case reason := <-wakeReqCh:
			runSession(reason)
			inSeg = false
			segFrames = segFrames[:0]
			segSilent = 0
			hopBuf = hopBuf[:0]
			continue
		default:
		}

		chunk, err := readAECChunk32(capDev, aec, raw, mic, rL, rR, mono)
		if err != nil || len(chunk) == 0 {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		if len(tmpls) == 0 || atomic.LoadInt32(&muted) == 1 {
			continue
		}

		hopBuf = append(hopBuf, chunk...)
		for len(hopBuf) >= wakeWinLen {
			vec, db := ext.frame(hopBuf[:wakeWinLen])
			hopBuf = hopBuf[wakeHop:]
			if !inSeg {
				if db > cfg.MicDBThresh {
					inSeg = true
					segFrames = append(segFrames[:0], preRoll...)
					segFrames = append(segFrames, vec)
					segSilent = 0
					segTotal = len(segFrames)
				} else {
					preRoll = append(preRoll, vec)
					if len(preRoll) > 6 { // 60ms pre-roll — matches runEnroll exactly!
						preRoll = preRoll[len(preRoll)-6:]
					}
				}
			} else {
				segFrames = append(segFrames, vec)
				segTotal++
				if db < cfg.MicDBThresh-3 {
					segSilent++
				} else {
					segSilent = 0
				}
				if segSilent >= 28 || segTotal >= 240 { // 280ms pause (matches runEnroll!) or 2.4s max
					end := len(segFrames) - segSilent
					if end >= 35 && end <= 190 {
						score := bestDTWScore(cmnNormalize(segFrames[:end]), tmpls)
						if time.Since(lastWakeTime) > 1500*time.Millisecond {
							if score <= cfg.WakeThresh {
								logf("WAKE HIT! score=%.2f (thresh=%.2f, frames=%d)", score, cfg.WakeThresh, end)
								lastWakeTime = time.Now()
								inSeg = false
								segFrames = segFrames[:0]
								hopBuf = hopBuf[:0]
								runSession(fmt.Sprintf("voice:%.2f", score))
								break
							} else if score < 32.0 {
								logf("wake cand: score=%.2f frames=%d (thresh=%.2f)", score, end, cfg.WakeThresh)
							}
						}
					}
					inSeg = false
					segFrames = segFrames[:0]
					segSilent = 0
				}
			}
		}
	}
}

func runRecTest() {
	initAudioPath()
	player := &speakerPlayer{}
	player.setVolume(70)
	capDev, err := openPCMFormat("/dev/snd/pcmC0D1c", true, pcmFormatS32LE, 8, 16000, 320, 4)
	if err != nil {
		fmt.Printf("OPEN ERR: %v\n", err)
		os.Exit(1)
	}
	defer capDev.close()
	raw := make([]int32, 320*8)
	done := make(chan struct{})
	fmt.Println("=== playing 880Hz test tone & reading mics ===")
	go func() {
		defer close(done)
		time.Sleep(250 * time.Millisecond)
		err := player.playStereo(context.Background(), 48000, genToneStereo(48000, 880, 700, 0.9))
		fmt.Printf("playStereo err=%v\n", err)
	}()
	for i := 0; i < 65; i++ {
		n, err := capDev.readFrames32(raw)
		if err != nil {
			fmt.Printf("READ %d ERR: %v\n", i, err)
			continue
		}
		var sums [8]float64
		for f := 0; f < n; f++ {
			for c := 0; c < 8; c++ {
				v := float64(raw[f*8+c] >> 16)
				sums[c] += v * v
			}
		}
		if i%5 == 0 {
			fmt.Printf("c%02d rms:", i)
			for c := 0; c < 8; c++ {
				fmt.Printf(" %d=%.0f", c, math.Sqrt(sums[c]/float64(n)))
			}
			fmt.Println()
		}
	}
	<-done
}

func runTestTTS(cfg Config) {
	initAudioPath()
	led := newLEDController()
	player := &speakerPlayer{refRing: newRefRingBuffer(48000)}
	player.setVolume(cfg.Volume)
	// Test direct HA TTS download + playback via a silent-then-speak? Even simpler: synthesize via HA /api/services/tts/speak or just test WS auth!
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	audioCh := make(chan []int16, 1)
	close(audioCh)
	_, _, _, _, err := runHAPipelineTurn(ctx, cfg, "", audioCh, led.Set, logf)
	fmt.Printf("HA_WS_TEST err=%v\n", err)
}

func main() {
	cmd := "run"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	cfg := loadConfig(defaultCfgPath)

	switch cmd {
	case "run":
		runDaemon(cfg)
	case "chime":
		initAudioPath()
		led := newLEDController()
		player := &speakerPlayer{}
		player.setVolume(cfg.Volume)
		led.Set(ledBoot)
		player.playChime([]float64{523, 659, 784, 1047}, 130)
		time.Sleep(800 * time.Millisecond)
		led.Set(ledIdle)
		fmt.Println("CHIME_AND_LED_OK")
	case "rec-test":
		runRecTest()
	case "ws-test":
		runTestTTS(cfg)
	case "speak":
		txt := "你好呀，我是你的智能管家，现在已经换上自然温柔的新声音啦。"
		if len(os.Args) > 2 {
			txt = os.Args[2]
		}
		initAudioPath()
		led := newLEDController()
		player := &speakerPlayer{}
		player.setVolume(cfg.Volume)
		t0 := time.Now()
		data, ctype, err := synthesizeQwenTTS(context.Background(), cfg, txt)
		if err != nil {
			fmt.Printf("SPEAK ERR: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("SPEAK OK: bytes=%d ctype=%s synth+dl=%dms\n", len(data), ctype, time.Since(t0).Milliseconds())
		led.Set(ledSpeaking)
		if err := player.playAudioBytes(context.Background(), data, ctype); err != nil {
			fmt.Printf("PLAY ERR: %v\n", err)
		}
		led.Set(ledIdle)
	case "speak-silent":
		txt := "你好，这是一条静音合成测试。"
		if len(os.Args) > 2 {
			txt = os.Args[2]
		}
		t0 := time.Now()
		data, ctype, err := synthesizeQwenTTS(context.Background(), cfg, txt)
		if err != nil {
			fmt.Printf("SPEAK_SILENT ERR: %v\n", err)
			os.Exit(1)
		}
		dec, derr := mp3.NewDecoder(bytes.NewReader(data))
		if derr != nil {
			fmt.Printf("SPEAK_SILENT MP3 ERR: %v\n", derr)
			os.Exit(1)
		}
		fmt.Printf("SPEAK_SILENT OK: model=%s voice=%s bytes=%d ctype=%s rate=%d synth+dl=%dms\n",
			cfg.QwenTTSModel, cfg.QwenTTSVoice, len(data), ctype, dec.SampleRate(), time.Since(t0).Milliseconds())
	case "enroll":
		cnt := 4
		if len(os.Args) > 2 {
			_, _ = fmt.Sscanf(os.Args[2], "%d", &cnt)
		}
		runEnroll(cfg, cnt)
	default:
		fmt.Println("usage: ha-assist [run|chime|rec-test|enroll [count]]")
	}
}
