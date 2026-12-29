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

type CustomVoice struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}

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
	QwenTTSRate    float64 `json:"qwen_tts_rate,omitempty"`
	CustomVoices   []CustomVoice `json:"custom_voices,omitempty"`
	QwenASRModel   string   `json:"qwen_asr_model,omitempty"`
	HAAgentID      string   `json:"ha_agent_id,omitempty"`
	SpeakerEnabled  *bool    `json:"speaker_enabled,omitempty"`
	SpeakerInject   *bool    `json:"speaker_inject,omitempty"`
	SpeakerThresh   float64  `json:"speaker_thresh,omitempty"`
	FollowUpEnabled *bool    `json:"follow_up_enabled,omitempty"`
	DeviceID        string   `json:"device_id,omitempty"`
	Room            string   `json:"room,omitempty"`
	FriendlyName    string   `json:"friendly_name,omitempty"`
	PeerArbitration *bool    `json:"peer_arbitration,omitempty"`
	RoonEnabled     *bool    `json:"roon_enabled,omitempty"`
	RoonServerIP    string   `json:"roon_server_ip,omitempty"`
	RoonEntityID    string   `json:"roon_entity_id,omitempty"`
}

func (c Config) effectiveTTSRate() float64 {
	if c.QwenTTSRate < 0.5 || c.QwenTTSRate > 2.0 {
		return 1.0
	}
	return c.QwenTTSRate
}

func (c Config) isRoonEnabled() bool {
	if c.RoonEnabled == nil {
		return true
	}
	return *c.RoonEnabled
}

func (c Config) effectiveDeviceID() string {
	id := strings.TrimSpace(c.DeviceID)
	if id == "" {
		return "dingdong_mini2"
	}
	return id
}

func (c Config) effectiveFriendlyName() string {
	if fn := strings.TrimSpace(c.FriendlyName); fn != "" {
		return fn
	}
	if rm := strings.TrimSpace(c.Room); rm != "" {
		return rm + "叮咚"
	}
	return "叮咚音箱"
}

func (c Config) isPeerArbitrationEnabled() bool {
	if c.PeerArbitration == nil {
		return true
	}
	return *c.PeerArbitration
}

func (c Config) isFollowUpEnabled() bool {
	if c.FollowUpEnabled == nil {
		return false // Off by default per user preference; re-wake with 「智能管家」
	}
	return *c.FollowUpEnabled
}

func (c Config) isSpeakerEnabled() bool {
	if c.SpeakerEnabled == nil {
		return true
	}
	return *c.SpeakerEnabled
}

func (c Config) isSpeakerInject() bool {
	if c.SpeakerInject == nil {
		return true
	}
	return *c.SpeakerInject
}

func (c Config) effectiveSpeakerThresh() float64 {
	if c.SpeakerThresh <= 0 || c.SpeakerThresh > 95 {
		return 65.0
	}
	return c.SpeakerThresh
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
		HAURL:        "http://192.168.1.233:8123",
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
	slim    *slimClient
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
	if s.slim != nil {
		s.slim.setDucked(true)
		defer s.slim.setDucked(false)
	}
	atomic.StoreInt32(&s.playing, 1)
	defer atomic.StoreInt32(&s.playing, 0)

	dev, actualRate, err := openPlaybackAuto(rate)
	if err != nil && s.slim != nil {
		// Give Slimproto goroutine a brief moment to release ALSA PCM device
		time.Sleep(80 * time.Millisecond)
		dev, actualRate, err = openPlaybackAuto(rate)
	}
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

func needsConfirmFollowUp(reply string) bool {
	if reply == "" {
		return false
	}
	keys := []string{"确定要在", "确认后我再", "确认后", "确认播放", "要放音乐吗", "放音乐吗", "放歌吗", "播放吗"}
	for _, k := range keys {
		if strings.Contains(reply, k) {
			return true
		}
	}
	return false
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

	var tmplMu sync.RWMutex
	var tmpls []wakeTemplate
	loadTmpls := func() {
		if t, err := loadWakeTemplates(cfg.WakeTemplate); err == nil && len(t) > 0 {
			tmplMu.Lock()
			tmpls = t
			tmplMu.Unlock()
			logf("Loaded %d wake template(s) from %s (thresh=%.2f)", len(t), cfg.WakeTemplate, cfg.WakeThresh)
		} else {
			logf("No wake template yet at %s (button O/Mic wake ready; run 'enroll' to enable voice wake)", cfg.WakeTemplate)
		}
	}
	loadTmpls()
	speakerDB := loadSpeakerDB(vpPath)
	logf("Loaded %d speaker voiceprint(s) from %s (enabled=%v thresh=%.1f)", speakerDB.Count(), vpPath, cfg.isSpeakerEnabled(), cfg.effectiveSpeakerThresh())
	alarmMgr := loadAlarmManager(alarmsPath)
	logf("Loaded %d alarm(s)/timer(s) from %s (active=%d)", len(alarmMgr.Items), alarmsPath, alarmMgr.ActiveCount())

	var (
		ringMu     sync.Mutex
		ringCancel context.CancelFunc
		ringActive bool
		ringLabel  string
		bridge     *haDashboardBridge
	)
	stopAlarmRing := func() {
		ringMu.Lock()
		was := ringActive
		if ringCancel != nil {
			ringCancel()
			ringCancel = nil
		}
		ringActive = false
		ringLabel = ""
		ringMu.Unlock()
		if was {
			logf("Alarm ringing stopped")
			led.Set(ledIdle)
			if bridge != nil {
				bridge.setState("待机")
			}
		}
	}

	type enrollJob struct {
		count      int
		appendMode bool
		done       chan struct {
			res map[string]interface{}
			err error
		}
	}
	enrollReqCh := make(chan enrollJob, 1)

	type speakerJob struct {
		mode         string // "enroll" or "test"
		name         string
		appendSample bool
		done         chan struct {
			res     map[string]interface{}
			testRes SpeakerIDResult
			err     error
		}
	}
	speakerJobCh := make(chan speakerJob, 1)

	var (
		turnMu      sync.Mutex
		turnCancel  context.CancelFunc
		inTurn      int32
		muted       int32
		lastConvID  string
		lastWakePCM []int16
		lastSpkName string
		wakePCMMu   sync.Mutex
	)
	if cfg.Muted {
		atomic.StoreInt32(&muted, 1)
	}
	wakeReqCh := make(chan string, 1)
	bcastStartCh := make(chan struct{}, 1)
	bcastStopCh := make(chan struct{}, 1)
	var bcastActive int32
	type intercomMsg struct {
		wav  []byte
		from string
	}
	intercomCh := make(chan intercomMsg, 4)
	bridge = newHADashboardBridge(&cfg, len(tmpls))
	peer := newPeerCoord(cfg.effectiveDeviceID(), cfg.Room, cfg.effectiveFriendlyName(), 8090, cfg.isPeerArbitrationEnabled())
	peer.start()
	defer peer.close()
	bridge.peer = peer
	slim := newSlimClient(cfg.effectiveDeviceID(), cfg.effectiveFriendlyName(), cfg.RoonServerIP, player, cfg.isRoonEnabled())
	slim.setHAConfig(cfg.HAURL, cfg.HAToken, cfg.Room, cfg.RoonEntityID)
	slim.onVolume = func(pct int) {
		player.setVolume(pct)
		v := int(atomic.LoadInt32(&player.volPct))
		cfg.Volume = v
		saveConfig(defaultCfgPath, cfg)
		bridge.setVolume(v)
		led.ShowVolume(v)
	}
	applyLocalVolume := func(pct int) {
		player.setVolume(pct)
		v := int(atomic.LoadInt32(&player.volPct))
		cfg.Volume = v
		saveConfig(defaultCfgPath, cfg)
		bridge.setVolume(v)
		led.ShowVolume(v)
		slim.pushVolumeToRoon(v)
	}
	player.slim = slim
	slim.start()
	defer slim.close()
	bridge.slim = slim
	bridge.setSpeakerCount(speakerDB.Count())
	syncAlarmsToBridge := func() {
		ringMu.Lock()
		ra, rl := ringActive, ringLabel
		ringMu.Unlock()
		bridge.updateAlarms(alarmMgr.ListViews(time.Now()), ra, rl)
	}
	alarmMgr.onDirty = syncAlarmsToBridge
	syncAlarmsToBridge()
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
		stopAlarmRing()
		if atomic.CompareAndSwapInt32(&bcastActive, 1, 0) {
			select {
			case bcastStopCh <- struct{}{}:
			default:
			}
		}
		if player.slim != nil {
			player.slim.pauseFromButton()
		}
		turnMu.Lock()
		if turnCancel != nil {
			turnCancel()
			turnCancel = nil
		}
		turnMu.Unlock()
		led.Set(ledStop)
		bridge.setState("待机")
		syncAlarmsToBridge()
	}

	triggerWake := func(reason string) {
		stopAlarmRing()
		syncAlarmsToBridge()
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
		applyLocalVolume(level)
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
	bridge.onIntercom = func(wav []byte, from string) error {
		select {
		case intercomCh <- intercomMsg{wav: wav, from: from}:
			return nil
		default:
			return fmt.Errorf("intercom queue full")
		}
	}
	go func() {
		for msg := range intercomCh {
			logf("Received voice broadcast from %q (%d bytes)", msg.from, len(msg.wav))
			bridge.setState("收到广播 · " + msg.from)
			if player.slim != nil {
				player.slim.setDucked(true)
			}
			led.Set(ledBroadcast)
			player.playChime([]float64{784, 1046}, 85)
			time.Sleep(80 * time.Millisecond)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			if err := player.playAudioBytes(ctx, msg.wav, "audio/wav"); err != nil {
				logf("Intercom playback err: %v", err)
			}
			cancel()
			if player.slim != nil {
				player.slim.setDucked(false)
			}
			led.Set(ledIdle)
			bridge.setState("待机")
		}
	}()
	bridge.onListTemplates = func() []map[string]int {
		tmplMu.RLock()
		defer tmplMu.RUnlock()
		out := make([]map[string]int, len(tmpls))
		for i, t := range tmpls {
			out[i] = map[string]int{"index": i, "frames": len(t.frames)}
		}
		return out
	}
	bridge.onDeleteTemplate = func(idx int) (int, error) {
		tmplMu.Lock()
		defer tmplMu.Unlock()
		if idx < 0 || idx >= len(tmpls) {
			return len(tmpls), fmt.Errorf("index out of range")
		}
		tmpls = append(tmpls[:idx], tmpls[idx+1:]...)
		if err := saveWakeTemplates(cfg.WakeTemplate, tmpls); err != nil {
			return len(tmpls), err
		}
		bridge.setWakeTemplates(len(tmpls))
		logf("Deleted wake template #%d (remaining=%d)", idx+1, len(tmpls))
		return len(tmpls), nil
	}
	bridge.onEnroll = func(count int, appendMode bool) (map[string]interface{}, error) {
		if atomic.LoadInt32(&inTurn) == 1 {
			return nil, fmt.Errorf("当前正在对话中，请稍后再试")
		}
		ch := make(chan struct {
			res map[string]interface{}
			err error
		}, 1)
		select {
		case enrollReqCh <- enrollJob{count: count, appendMode: appendMode, done: ch}:
		default:
			return nil, fmt.Errorf("正在录制中，请稍候")
		}
		select {
		case r := <-ch:
			return r.res, r.err
		case <-time.After(60 * time.Second):
			return nil, fmt.Errorf("录制超时")
		}
	}
	bridge.onListSpeakers = func() []map[string]interface{} {
		return speakerDB.ListSummary()
	}
	bridge.onDeleteSpeaker = func(name string) (int, error) {
		total, err := speakerDB.Delete(name)
		if err == nil {
			bridge.setSpeakerCount(total)
			logf("Deleted speaker voiceprint: %q (remaining=%d)", name, total)
		}
		return total, err
	}
	bridge.onEnrollSpeaker = func(name string, appendSample bool) (map[string]interface{}, error) {
		if atomic.LoadInt32(&inTurn) == 1 {
			return nil, fmt.Errorf("当前正在对话中，请稍后再试")
		}
		ch := make(chan struct {
			res     map[string]interface{}
			testRes SpeakerIDResult
			err     error
		}, 1)
		select {
		case speakerJobCh <- speakerJob{mode: "enroll", name: name, appendSample: appendSample, done: ch}:
		default:
			return nil, fmt.Errorf("正在录制中，请稍候")
		}
		select {
		case r := <-ch:
			return r.res, r.err
		case <-time.After(30 * time.Second):
			return nil, fmt.Errorf("录制超时")
		}
	}
	bridge.onTestSpeaker = func() (SpeakerIDResult, error) {
		if atomic.LoadInt32(&inTurn) == 1 {
			return SpeakerIDResult{}, fmt.Errorf("当前正在对话中，请稍后再试")
		}
		ch := make(chan struct {
			res     map[string]interface{}
			testRes SpeakerIDResult
			err     error
		}, 1)
		select {
		case speakerJobCh <- speakerJob{mode: "test", done: ch}:
		default:
			return SpeakerIDResult{}, fmt.Errorf("正在录制中，请稍候")
		}
		select {
		case r := <-ch:
			return r.testRes, r.err
		case <-time.After(30 * time.Second):
			return SpeakerIDResult{}, fmt.Errorf("测试超时")
		}
	}
	bridge.onGetSettings = func() map[string]interface{} {
		bt := cfg.BargeThresh
		if bt <= 0 {
			bt = cfg.WakeThresh - 1.5
		}
		return map[string]interface{}{
			"qwen_tts_voice":  cfg.QwenTTSVoice,
			"qwen_tts_rate":   cfg.effectiveTTSRate(),
			"custom_voices":   cfg.CustomVoices,
			"wake_thresh":     cfg.WakeThresh,
			"barge_thresh":    bt,
			"mic_db_thresh":   cfg.MicDBThresh,
			"speaker_thresh":    cfg.effectiveSpeakerThresh(),
			"speaker_enabled":   cfg.isSpeakerEnabled(),
			"speaker_inject":    cfg.isSpeakerInject(),
			"follow_up_enabled": cfg.isFollowUpEnabled(),
		}
	}
	bridge.onSaveSettings = func(voice string, ttsRate, wakeT, bargeT, micDB, spkT *float64, spkEn, spkInj, followUpEn *bool) error {
		if strings.TrimSpace(voice) != "" {
			cfg.QwenTTSVoice = strings.TrimSpace(voice)
		}
		if ttsRate != nil && *ttsRate >= 0.5 && *ttsRate <= 2.0 {
			cfg.QwenTTSRate = *ttsRate
		}
		if wakeT != nil && *wakeT >= 8 && *wakeT <= 40 {
			cfg.WakeThresh = *wakeT
		}
		if bargeT != nil && *bargeT >= 8 && *bargeT <= 40 {
			cfg.BargeThresh = *bargeT
		}
		if micDB != nil && *micDB >= -70 && *micDB <= -10 {
			cfg.MicDBThresh = *micDB
		}
		if spkT != nil && *spkT >= 30 && *spkT <= 95 {
			cfg.SpeakerThresh = *spkT
		}
		if spkEn != nil {
			v := *spkEn
			cfg.SpeakerEnabled = &v
		}
		if spkInj != nil {
			v := *spkInj
			cfg.SpeakerInject = &v
		}
		if followUpEn != nil {
			v := *followUpEn
			cfg.FollowUpEnabled = &v
		}
		saveConfig(defaultCfgPath, cfg)
		bridge.mu.Lock()
		bridge.snap.TTSVoice = cfg.QwenTTSVoice
		bridge.snap.WakeThresh = cfg.WakeThresh
		bridge.mu.Unlock()
		bridge.notifyPush()
		logf("Settings updated via Web UI: voice=%s wake=%.2f barge=%.2f micDB=%.1f spkEn=%v spkInj=%v spkT=%.1f followUp=%v",
			cfg.QwenTTSVoice, cfg.WakeThresh, cfg.BargeThresh, cfg.MicDBThresh, cfg.isSpeakerEnabled(), cfg.isSpeakerInject(), cfg.effectiveSpeakerThresh(), cfg.isFollowUpEnabled())
		return nil
	}
	bridge.onListAlarms = func() ([]AlarmView, bool, string) {
		ringMu.Lock()
		ra, rl := ringActive, ringLabel
		ringMu.Unlock()
		return alarmMgr.ListViews(time.Now()), ra, rl
	}
	bridge.onAddAlarm = func(req AlarmAddRequest) (AlarmItem, error) {
		it, err := alarmMgr.Add(req, time.Now())
		if err == nil {
			logf("Alarm added: id=%s mode=%s label=%q %02d:%02d fireAt=%d", it.ID, it.Mode, it.Label, it.Hour, it.Minute, it.FireAt)
			go player.playChime([]float64{784, 1047}, 65)
		}
		return it, err
	}
	bridge.onDeleteAlarm = func(target string) (int, error) {
		n, err := alarmMgr.Delete(target)
		if err == nil {
			logf("Alarm deleted: target=%q removed=%d", target, n)
			go player.playChime([]float64{523}, 65)
		}
		return n, err
	}
	bridge.onToggleAlarm = func(id string, enabled bool) (AlarmItem, error) {
		return alarmMgr.Toggle(id, enabled)
	}
	bridge.onStopAlarm = func() {
		stopAlarmRing()
		syncAlarmsToBridge()
	}
	bridge.start(stopBridge)

	// Background alarm & timer ticker (rings chime + gentle voice reminder up to 90s until stopped)
	go func() {
		tk := time.NewTicker(1 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-stopBridge:
				return
			case now := <-tk.C:
				due := alarmMgr.CheckDue(now)
				if len(due) == 0 {
					continue
				}
				labels := make([]string, len(due))
				for i, d := range due {
					labels[i] = d.Label
				}
				msg := strings.Join(labels, "，")
				logf("ALARM RINGING: %q", msg)
				stopAlarmRing()
				rctx, rcancel := context.WithCancel(context.Background())
				ringMu.Lock()
				ringCancel = rcancel
				ringActive = true
				ringLabel = msg
				ringMu.Unlock()
				syncAlarmsToBridge()
				go func(text string, ctx context.Context) {
					defer func() {
						ringMu.Lock()
						ringActive = false
						ringLabel = ""
						ringCancel = nil
						ringMu.Unlock()
						led.Set(ledIdle)
						bridge.setState("待机")
						syncAlarmsToBridge()
					}()
					spoken := "时间到啦！提醒您：" + text
					deadline := time.Now().Add(90 * time.Second)
					for time.Now().Before(deadline) {
						select {
						case <-ctx.Done():
							return
						default:
						}
						if atomic.LoadInt32(&inTurn) == 1 {
							time.Sleep(500 * time.Millisecond)
							continue
						}
						led.Set(ledWake)
						bridge.setState("响铃中: " + text)
						player.playChime([]float64{659, 784, 988, 784, 659}, 140)
						select {
						case <-ctx.Done():
							return
						default:
						}
						_ = speakDirect(ctx, spoken)
						for k := 0; k < 25; k++ {
							select {
							case <-ctx.Done():
								return
							default:
								time.Sleep(200 * time.Millisecond)
							}
						}
					}
				}(msg, rctx)
			}
		}
	}()

	startKeyListenerWithHold(
		func() { triggerWake("button") },
		func() { stopTurn() },
		func(delta int) {
			cur := int(atomic.LoadInt32(&player.volPct))
			applyLocalVolume(cur + delta*5)
		},
		func() {
			stopAlarmRing()
			syncAlarmsToBridge()
			if atomic.LoadInt32(&inTurn) == 1 {
				turnMu.Lock()
				if turnCancel != nil {
					turnCancel()
					turnCancel = nil
				}
				turnMu.Unlock()
			}
			select {
			case <-bcastStopCh:
			default:
			}
			atomic.StoreInt32(&bcastActive, 1)
			select {
			case bcastStartCh <- struct{}{}:
			default:
			}
		},
		func() {
			atomic.StoreInt32(&bcastActive, 0)
			select {
			case bcastStopCh <- struct{}{}:
			default:
			}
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
		wakePCMRing  []int16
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
			tmplMu.RLock()
			curTmpls := tmpls
			tmplMu.RUnlock()
			if len(curTmpls) == 0 || atomic.LoadInt32(&muted) == 1 || time.Since(startAt) < 250*time.Millisecond {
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
						sr := bestDTWScore(cmnNormalize(ringRaw[len(ringRaw)-wlen:]), curTmpls)
						if sr < minRawScore {
							minRawScore = sr
						}
						sc := sr
						if lagLocked {
							sup := bestDTWScore(cmnNormalize(ringClean[len(ringClean)-wlen:]), curTmpls)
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
			spkCh     chan SpeakerIDResult
		)
		waitSpeaker := func() (SpeakerIDResult, bool) {
			if spkCh == nil {
				return SpeakerIDResult{}, false
			}
			r := <-spkCh
			spkCh = nil
			// If follow-up utterance was too short, keep the session's speaker
			if r.Reason == "too_short" && followUp && lastSpkName != "" {
				r.Name = lastSpkName
				r.Matched = true
			} else if r.Matched {
				lastSpkName = r.Name
			}
			candParts := make([]string, 0, len(r.Candidates))
			for i, c := range r.Candidates {
				if i >= 3 {
					break
				}
				candParts = append(candParts, fmt.Sprintf("%s:%.0f%%(d=%.2f,ΔF0=%.1f)", c.Name, c.Score, c.MFCCDist, c.F0DiffSemi))
			}
			logf("SPEAKER: %s (conf=%d%% margin=%.1f f0=%.0fHz voiced=%d %dms %s [%s])",
				r.Name, r.Confidence, r.Margin, r.F0Hz, r.Voiced, r.ElapsedMs, r.Reason, strings.Join(candParts, " "))
			bridge.recordSpeaker(r.Name, r.Confidence)
			return r, true
		}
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

		// Run local voiceprint speaker ID in parallel with ASR (0ms added latency!)
		if cfg.isSpeakerEnabled() && speakerDB.Count() > 0 && len(pcmBuf) > 0 {
			spkCh = make(chan SpeakerIDResult, 1)
			var wakeClip []int16
			if !followUp {
				wakePCMMu.Lock()
				if len(lastWakePCM) > 0 {
					wakeClip = make([]int16, len(lastWakePCM))
					copy(wakeClip, lastWakePCM)
				}
				wakePCMMu.Unlock()
			}
			idPCM := make([]int16, 0, len(wakeClip)+len(pcmBuf))
			idPCM = append(idPCM, wakeClip...)
			idPCM = append(idPCM, pcmBuf...)
			thresh := cfg.effectiveSpeakerThresh()
			go func() {
				spkCh <- speakerDB.Identify(idPCM, thresh)
			}()
		}

		if useQwenASR {
			tASR := time.Now()
			asrText, aerr := transcribeQwenASR(ctx, cfg, pcmBuf)
			if aerr != nil {
				if strings.Contains(aerr.Error(), "ASR_RESPONSE_HAVE_NO_WORDS") {
					logf("QwenASR no speech (+%dms), returning to idle", time.Since(tASR).Milliseconds())
					led.Set(ledIdle)
					bridge.setState("待机")
					return false, ""
				}
				logf("qwen-asr err (%v), falling back to HA Whisper", aerr)
				_, _ = waitSpeaker()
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
				textForLLM := heardText
				prefixes := ""
				if rm := strings.TrimSpace(cfg.Room); rm != "" {
					prefixes += fmt.Sprintf("[设备位置：%s]", rm)
				}
				if spk, ok := waitSpeaker(); ok && cfg.isSpeakerInject() {
					prefixes += fmt.Sprintf("[当前说话人：%s]", spk.Name)
				}
				if prefixes != "" {
					textForLLM = prefixes + " " + heardText
				}
				replyText, outConvID, haErr = callHAConversation(ctx, cfg, textForLLM, convToSend)
				if haErr == nil {
					logf("INTENT: %q", replyText)
				}
			}
		} else {
			<-ttsDone
			_, _ = waitSpeaker()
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
		wantFollowUp := (cfg.isFollowUpEnabled() && !isGoodbyePhrase(heardText)) || needsConfirmFollowUp(replyText)
		if cfg.QwenTTSKey != "" && replyText != "" {
			chunks := splitSentencesForTTS(replyText)
			type ttsItem struct {
				data  []byte
				ctype string
				err   error
				ms    int64
			}
			// Limit concurrent TTS requests to 2 to avoid DashScope HTTP 429 throttling while keeping chunk #1 fast!
			ttsSem := make(chan struct{}, 2)
			chans := make([]chan ttsItem, len(chunks))
			for i, seg := range chunks {
				ch := make(chan ttsItem, 1)
				chans[i] = ch
				go func(text string, out chan<- ttsItem) {
					ttsSem <- struct{}{}
					defer func() { <-ttsSem }()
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
			lastSpkName = ""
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
		case job := <-speakerJobCh:
			if job.mode == "enroll" {
				bridge.setState("录入声纹")
				logf("Web speaker enroll start: name=%q append=%v", job.name, job.appendSample)
			} else {
				bridge.setState("测试认人")
				logf("Web speaker test start")
			}
			led.Set(ledWake)
			player.playChime([]float64{660, 880}, 110)
			time.Sleep(150 * time.Millisecond)
			led.Set(ledListening)
			var spkPCM []int16
			started := false
			sil := 0
			for t := 0; t < 400; t++ { // up to 8s
				ch, err := readAECChunk32(capDev, aec, raw, mic, rL, rR, mono)
				if err != nil || len(ch) == 0 {
					continue
				}
				spkPCM = append(spkPCM, ch...)
				db := rmsDB(ch)
				if !started {
					if db > cfg.MicDBThresh {
						started = true
						sil = 0
					} else if t > 220 { // 4.4s waiting to start
						break
					}
				} else {
					if db < cfg.MicDBThresh-3 {
						sil++
						if sil >= 40 && len(spkPCM) >= 16000*2 { // 800ms pause once ≥2s spoken
							break
						}
					} else {
						sil = 0
					}
				}
			}
			if !started || len(spkPCM) < 12000 {
				led.Set(ledError)
				player.playChime([]float64{330}, 120)
				time.Sleep(300 * time.Millisecond)
				led.Set(ledIdle)
				bridge.setState("待机")
				job.done <- struct {
					res     map[string]interface{}
					testRes SpeakerIDResult
					err     error
				}{nil, SpeakerIDResult{}, fmt.Errorf("未检测到足够语音，请靠近音箱朗读一整句话（约 3~5 秒）")}
				continue
			}
			if job.mode == "enroll" {
				p, eerr := speakerDB.Enroll(job.name, spkPCM, job.appendSample)
				if eerr != nil {
					led.Set(ledError)
					player.playChime([]float64{330}, 120)
					led.Set(ledIdle)
					bridge.setState("待机")
					job.done <- struct {
						res     map[string]interface{}
						testRes SpeakerIDResult
						err     error
					}{nil, SpeakerIDResult{}, eerr}
				} else {
					player.playChime([]float64{988}, 90)
					led.Set(ledIdle)
					bridge.setSpeakerCount(speakerDB.Count())
					bridge.setState("待机")
					logf("Speaker enrolled: %q samples=%d frames=%d dur=%.1fs f0=%.1fHz", p.Name, p.Samples, p.TotalFrames, p.DurationSec, p.F0Hz)
					job.done <- struct {
						res     map[string]interface{}
						testRes SpeakerIDResult
						err     error
					}{map[string]interface{}{
						"name":         p.Name,
						"samples":      p.Samples,
						"frames":       p.TotalFrames,
						"duration_sec": p.DurationSec,
						"f0_hz":        p.F0Hz,
						"total":        speakerDB.Count(),
					}, SpeakerIDResult{}, nil}
				}
			} else {
				tr := speakerDB.Identify(spkPCM, cfg.effectiveSpeakerThresh())
				player.playChime([]float64{988}, 80)
				led.Set(ledIdle)
				bridge.recordSpeaker(tr.Name, tr.Confidence)
				bridge.setState("待机")
				candParts := make([]string, 0, len(tr.Candidates))
				for i, c := range tr.Candidates {
					if i >= 3 {
						break
					}
					candParts = append(candParts, fmt.Sprintf("%s:%.0f%%(d=%.2f,ΔF0=%.1f)", c.Name, c.Score, c.MFCCDist, c.F0DiffSemi))
				}
				logf("Web speaker test: %s (conf=%d%% f0=%.0fHz voiced=%d %dms %s [%s])", tr.Name, tr.Confidence, tr.F0Hz, tr.Voiced, tr.ElapsedMs, tr.Reason, strings.Join(candParts, " "))
				job.done <- struct {
					res     map[string]interface{}
					testRes SpeakerIDResult
					err     error
				}{nil, tr, nil}
			}
			inSeg = false
			segFrames = segFrames[:0]
			segSilent = 0
			hopBuf = hopBuf[:0]
			wakePCMRing = wakePCMRing[:0]
			continue
		case job := <-enrollReqCh:
			bridge.setState("录制唤醒词")
			logf("Web enroll start: count=%d append=%v", job.count, job.appendMode)
			var added []wakeTemplate
			var frameLens []int
			for i := 1; i <= job.count; i++ {
				led.Set(ledWake)
				player.playChime([]float64{660, 880}, 110)
				time.Sleep(150 * time.Millisecond)
				led.Set(ledListening)
				var eHop []int16
				var ePre [][]float32
				var eSeg [][]float32
				var eIn bool
				var eSil int
				for t := 0; t < 200; t++ { // up to 4s per sample
					ch, err := readAECChunk32(capDev, aec, raw, mic, rL, rR, mono)
					if err != nil || len(ch) == 0 {
						continue
					}
					eHop = append(eHop, ch...)
					done := false
					for len(eHop) >= wakeWinLen {
						vec, db := ext.frame(eHop[:wakeWinLen])
						eHop = eHop[wakeHop:]
						if !eIn {
							if db > cfg.MicDBThresh {
								eIn = true
								eSeg = append(eSeg[:0], ePre...)
								eSeg = append(eSeg, vec)
								eSil = 0
							} else {
								ePre = append(ePre, vec)
								if len(ePre) > 6 {
									ePre = ePre[len(ePre)-6:]
								}
							}
						} else {
							eSeg = append(eSeg, vec)
							if db < cfg.MicDBThresh-3 {
								eSil++
								if eSil >= 28 {
									done = true
									break
								}
							} else {
								eSil = 0
							}
							if len(eSeg) >= 200 {
								done = true
								break
							}
						}
					}
					if done {
						break
					}
				}
				end := len(eSeg) - eSil
				if end < 35 {
					logf("Web enroll sample %d too short (%d frames), skipped", i, end)
					led.Set(ledError)
					player.playChime([]float64{330}, 120)
					time.Sleep(500 * time.Millisecond)
					continue
				}
				norm := cmnNormalize(eSeg[:end])
				added = append(added, wakeTemplate{frames: norm})
				frameLens = append(frameLens, len(norm))
				logf("Web enroll sample %d/%d OK (%d frames)", i, job.count, len(norm))
				player.playChime([]float64{988}, 90)
				led.Set(ledIdle)
				time.Sleep(700 * time.Millisecond)
			}
			if len(added) == 0 {
				bridge.setState("待机")
				job.done <- struct {
					res map[string]interface{}
					err error
				}{nil, fmt.Errorf("未检测到有效语音，请靠近音箱再试一次")}
				continue
			}
			tmplMu.Lock()
			if job.appendMode {
				tmpls = append(tmpls, added...)
			} else {
				tmpls = added
			}
			saveErr := saveWakeTemplates(cfg.WakeTemplate, tmpls)
			total := len(tmpls)
			tmplMu.Unlock()
			bridge.setWakeTemplates(total)
			bridge.setState("待机")
			if saveErr != nil {
				job.done <- struct {
					res map[string]interface{}
					err error
				}{nil, saveErr}
			} else {
				job.done <- struct {
					res map[string]interface{}
					err error
				}{map[string]interface{}{"added": len(added), "total": total, "frames": frameLens}, nil}
			}
			inSeg = false
			segFrames = segFrames[:0]
			segSilent = 0
			hopBuf = hopBuf[:0]
			continue
		case <-bcastStartCh:
			if atomic.LoadInt32(&bcastActive) == 0 {
				continue
			}
			logf("=== VOICE BROADCAST RECORD START (hold O) ===")
			bridge.setState("广播录音中")
			if player.slim != nil {
				player.slim.setDucked(true)
			}
			led.Set(ledBroadcast)
			player.playChime([]float64{660, 990}, 55)
			// Flush ~80ms of buffered ALSA capture frames so the start chime does not leak into the broadcast
			for k := 0; k < 4; k++ {
				_, _ = readAECChunk32(capDev, aec, raw, mic, rL, rR, mono)
			}
			var bPCM []int16
			bStart := time.Now()
			const maxBcastSamples = 16000 * 15
			for atomic.LoadInt32(&bcastActive) == 1 && len(bPCM) < maxBcastSamples && time.Since(bStart) < 15*time.Second {
				select {
				case <-bcastStopCh:
					atomic.StoreInt32(&bcastActive, 0)
				default:
				}
				if atomic.LoadInt32(&bcastActive) == 0 {
					break
				}
				bc, err := readAECChunk32(capDev, aec, raw, mic, rL, rR, mono)
				if err != nil || len(bc) == 0 {
					time.Sleep(5 * time.Millisecond)
					continue
				}
				bPCM = append(bPCM, bc...)
			}
			atomic.StoreInt32(&bcastActive, 0)
			// Trim trailing 60ms so button-release click is not sent
			if len(bPCM) > 960 {
				bPCM = bPCM[:len(bPCM)-960]
			}
			if len(bPCM) < 16000*35/100 { // < 350ms accidental hold
				logf("Voice broadcast cancelled (too short: %d samples)", len(bPCM))
				if player.slim != nil {
					player.slim.setDucked(false)
				}
				led.Set(ledIdle)
				bridge.setState("待机")
			} else {
				peak := 0
				for _, s := range bPCM {
					v := int(s)
					if v < 0 {
						v = -v
					}
					if v > peak {
						peak = v
					}
				}
				if peak >= 150 {
					gain := 24000.0 / float64(peak)
					if gain > 6.0 {
						gain = 6.0
					}
					if gain > 1.0 {
						for i, s := range bPCM {
							v := float64(s) * gain
							if v > 32767 {
								bPCM[i] = 32767
							} else if v < -32768 {
								bPCM[i] = -32768
							} else {
								bPCM[i] = int16(v)
							}
						}
					}
				}
				wav := encodeWAV16k(bPCM)
				nPeers := peer.broadcastAudio(wav, cfg.effectiveFriendlyName())
				if nPeers > 0 {
					player.playChime([]float64{880, 660}, 45)
					logf("Voice broadcast sent (%.2fs, %d bytes, peak=%d) -> %d peer(s)", float64(len(bPCM))/16000.0, len(wav), peak, nPeers)
				} else {
					player.playChime([]float64{330}, 120)
					logf("Voice broadcast: no peers online (%.2fs recorded)", float64(len(bPCM))/16000.0)
				}
				if player.slim != nil {
					player.slim.setDucked(false)
				}
				led.Set(ledIdle)
				bridge.setState("待机")
			}
			inSeg = false
			segFrames = segFrames[:0]
			segSilent = 0
			hopBuf = hopBuf[:0]
			continue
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
		tmplMu.RLock()
		curTmpls := tmpls
		tmplMu.RUnlock()
		if len(curTmpls) == 0 || atomic.LoadInt32(&muted) == 1 {
			continue
		}

		wakePCMRing = append(wakePCMRing, chunk...)
		if len(wakePCMRing) > 22400 { // keep last ~1.4s for short-command voiceprint boost
			wakePCMRing = wakePCMRing[len(wakePCMRing)-22400:]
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
						score := bestDTWScore(cmnNormalize(segFrames[:end]), curTmpls)
						if time.Since(lastWakeTime) > 1500*time.Millisecond {
							if score <= cfg.WakeThresh {
								// Compute utterance loudness (dBFS proxy from wakePCMRing) for closest-speaker arbitration
								peakDB := -40.0
								if len(wakePCMRing) > 0 {
									peakDB = rmsDB(wakePCMRing)
								}
								win, arbDesc := peer.claimWake(peakDB, score)
								if !win {
									logf("WAKE YIELD -> %s (score=%.2f, db=%.1f)", arbDesc, score, peakDB)
									lastWakeTime = time.Now()
									inSeg = false
									segFrames = segFrames[:0]
									hopBuf = hopBuf[:0]
									break
								}
								logf("WAKE HIT! score=%.2f (thresh=%.2f, frames=%d, db=%.1f, arb=%s)", score, cfg.WakeThresh, end, peakDB, arbDesc)
								lastWakeTime = time.Now()
								wakePCMMu.Lock()
								lastWakePCM = make([]int16, len(wakePCMRing))
								copy(lastWakePCM, wakePCMRing)
								wakePCMMu.Unlock()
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
