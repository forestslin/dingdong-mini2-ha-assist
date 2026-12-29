package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type speakerSnapshot struct {
	State           string  `json:"state"`
	IP              string  `json:"ip"`
	SSID            string  `json:"ssid"`
	Volume          int     `json:"volume"`
	Muted           bool    `json:"muted"`
	TTSVoice        string  `json:"tts_voice"`
	TTSModel        string  `json:"tts_model"`
	WakeThresh      float64 `json:"wake_thresh"`
	WakeTemplates   int     `json:"wake_templates"`
	SpeakerCount    int         `json:"speaker_count"`
	LastSpeaker     string      `json:"last_speaker"`
	LastSpeakerConf int         `json:"last_speaker_conf"`
	AlarmCount      int         `json:"alarm_count"`
	AlarmRinging    bool        `json:"alarm_ringing"`
	AlarmLabel      string      `json:"alarm_label"`
	Alarms          []AlarmView `json:"alarms"`
	LastHeard       string  `json:"last_heard"`
	LastReply       string  `json:"last_reply"`
	LastWakeTime    string  `json:"last_wake_time"`
	LastTurnMs      int64   `json:"last_turn_ms"`
	MemFreeMB       int     `json:"mem_free_mb"`
	UptimeMin       int     `json:"uptime_min"`
	ControlURL      string      `json:"control_url"`
	DeviceModel     string      `json:"device_model"`
	DeviceID        string      `json:"device_id"`
	Room            string      `json:"room"`
	FriendlyName    string      `json:"friendly_name"`
	Peers           []PeerInfo  `json:"peers"`
	Roon            map[string]interface{} `json:"roon,omitempty"`
}

type haDashboardBridge struct {
	cfg      *Config
	cfgMu    sync.Mutex
	mu       sync.RWMutex
	snap     speakerSnapshot
	pushCh   chan struct{}
	startAt  time.Time
	client   *http.Client

	peer *peerCoord
	slim *slimClient

	onSpeak     func(text string) error
	onSetVolume func(level int)
	onSetMute   func(muted bool)
	onWake      func(reason string)
	onStop      func()
	onChime     func()
	onIntercom  func(wav []byte, from string) error

	onListTemplates  func() []map[string]int
	onDeleteTemplate func(idx int) (int, error)
	onEnroll         func(count int, appendMode bool) (map[string]interface{}, error)
	onListSpeakers   func() []map[string]interface{}
	onDeleteSpeaker  func(name string) (int, error)
	onEnrollSpeaker  func(name string, appendSample bool) (map[string]interface{}, error)
	onTestSpeaker    func() (SpeakerIDResult, error)
	onListAlarms     func() ([]AlarmView, bool, string)
	onAddAlarm       func(req AlarmAddRequest) (AlarmItem, error)
	onDeleteAlarm    func(target string) (int, error)
	onToggleAlarm    func(id string, enabled bool) (AlarmItem, error)
	onStopAlarm      func()
	onGetSettings    func() map[string]interface{}
	onSaveSettings   func(voice string, ttsRate, wakeT, bargeT, micDB, spkT *float64, spkEn, spkInj, followUpEn *bool) error
}

func newHADashboardBridge(cfg *Config, wakeTmplCount int) *haDashboardBridge {
	b := &haDashboardBridge{
		cfg:     cfg,
		pushCh:  make(chan struct{}, 4),
		startAt: time.Now(),
		client:  &http.Client{Timeout: 5 * time.Second},
		snap: speakerSnapshot{
			State:         "待机",
			Volume:        cfg.Volume,
			TTSVoice:      cfg.QwenTTSVoice,
			TTSModel:      cfg.QwenTTSModel,
			WakeThresh:    cfg.WakeThresh,
			WakeTemplates: wakeTmplCount,
			DeviceModel:   "DingDong mini2 (LS-TOP2)",
			DeviceID:      cfg.effectiveDeviceID(),
			Room:          cfg.Room,
			FriendlyName:  cfg.effectiveFriendlyName(),
		},
	}
	b.refreshSystemStats()
	return b
}

func (b *haDashboardBridge) setWakeTemplates(n int) {
	b.mu.Lock()
	b.snap.WakeTemplates = n
	b.mu.Unlock()
	b.notifyPush()
}

func (b *haDashboardBridge) setSpeakerCount(n int) {
	b.mu.Lock()
	b.snap.SpeakerCount = n
	b.mu.Unlock()
	b.notifyPush()
}

func (b *haDashboardBridge) recordSpeaker(name string, conf int) {
	b.mu.Lock()
	b.snap.LastSpeaker = name
	b.snap.LastSpeakerConf = conf
	b.mu.Unlock()
	b.notifyPush()
}

func (b *haDashboardBridge) updateAlarms(items []AlarmView, ringing bool, label string) {
	cnt := 0
	for _, it := range items {
		if it.Enabled {
			cnt++
		}
	}
	b.mu.Lock()
	b.snap.AlarmCount = cnt
	b.snap.AlarmRinging = ringing
	b.snap.AlarmLabel = label
	b.snap.Alarms = items
	b.mu.Unlock()
	b.notifyPush()
}

func (b *haDashboardBridge) setState(state string) {
	b.mu.Lock()
	if b.snap.Muted && state == "待机" {
		state = "已静音"
	}
	b.snap.State = state
	b.mu.Unlock()
	b.notifyPush()
}

func (b *haDashboardBridge) setMuted(muted bool) {
	b.mu.Lock()
	b.snap.Muted = muted
	if muted && b.snap.State == "待机" {
		b.snap.State = "已静音"
	} else if !muted && b.snap.State == "已静音" {
		b.snap.State = "待机"
	}
	b.mu.Unlock()
	b.notifyPush()
}

func (b *haDashboardBridge) setVolume(vol int) {
	b.mu.Lock()
	b.snap.Volume = vol
	b.mu.Unlock()
	b.notifyPush()
}

func (b *haDashboardBridge) recordWake() {
	b.mu.Lock()
	b.snap.LastWakeTime = time.Now().Format("2006-01-02 15:04:05")
	b.mu.Unlock()
}

func (b *haDashboardBridge) recordTurn(heard, reply string, turnMs int64) {
	b.mu.Lock()
	if heard != "" {
		b.snap.LastHeard = heard
	}
	if reply != "" {
		b.snap.LastReply = reply
	}
	if turnMs > 0 {
		b.snap.LastTurnMs = turnMs
	}
	b.mu.Unlock()
	b.notifyPush()
}

func (b *haDashboardBridge) snapshot() speakerSnapshot {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.snap
}

func (b *haDashboardBridge) notifyPush() {
	select {
	case b.pushCh <- struct{}{}:
	default:
	}
}

func localWLANIP() string {
	iface, err := net.InterfaceByName("wlan0")
	if err != nil {
		return ""
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
			return ipn.IP.String()
		}
	}
	return ""
}

func readWLANSSID() string {
	out, err := exec.Command("wpa_cli", "-p", "/tmp/wpa_supplicant", "-i", "wlan0", "status").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "ssid=") {
			return strings.TrimSpace(strings.TrimPrefix(line, "ssid="))
		}
	}
	return ""
}

func readMemFreeMB() int {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "MemAvailable:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, _ := strconv.Atoi(fields[1])
				return kb / 1024
			}
		}
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "MemFree:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, _ := strconv.Atoi(fields[1])
				return kb / 1024
			}
		}
	}
	return 0
}

func (b *haDashboardBridge) refreshSystemStats() {
	ip := localWLANIP()
	ssid := readWLANSSID()
	memMB := readMemFreeMB()
	upMin := int(time.Since(b.startAt).Minutes())
	ctrl := ""
	if ip != "" {
		ctrl = fmt.Sprintf("http://%s:8090", ip)
	}
	b.mu.Lock()
	b.snap.IP = ip
	if ssid != "" {
		b.snap.SSID = ssid
	}
	b.snap.MemFreeMB = memMB
	b.snap.UptimeMin = upMin
	b.snap.ControlURL = ctrl
	b.mu.Unlock()
}

func truncRunes(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return string(r[:max]) + "…"
}

func (b *haDashboardBridge) postState(entityID, state string, attrs map[string]interface{}) {
	b.cfgMu.Lock()
	baseURL := strings.TrimRight(b.cfg.HAURL, "/")
	token := b.cfg.HAToken
	b.cfgMu.Unlock()
	if baseURL == "" || token == "" {
		return
	}
	body, _ := json.Marshal(map[string]interface{}{
		"state":      state,
		"attributes": attrs,
	})
	req, err := http.NewRequest("POST", baseURL+"/api/states/"+entityID, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		return
	}
	_ = resp.Body.Close()
}

func (b *haDashboardBridge) pushAll() {
	b.refreshSystemStats()
	if b.peer != nil {
		b.mu.Lock()
		b.snap.Peers = b.peer.listPeers()
		b.mu.Unlock()
	}
	s := b.snapshot()
	pfx := "sensor." + b.cfg.effectiveDeviceID()
	fn := b.cfg.effectiveFriendlyName()

	stateAttrs := map[string]interface{}{
		"friendly_name":  fn + "状态",
		"icon":           "mdi:speaker-wireless",
		"device_id":      s.DeviceID,
		"room":           s.Room,
		"ip":             s.IP,
		"ssid":           s.SSID,
		"volume":         s.Volume,
		"muted":          s.Muted,
		"tts_voice":      s.TTSVoice,
		"tts_model":      s.TTSModel,
		"wake_thresh":    s.WakeThresh,
		"wake_templates": s.WakeTemplates,
		"last_heard":     s.LastHeard,
		"last_reply":     s.LastReply,
		"last_wake_time": s.LastWakeTime,
		"last_turn_ms":   s.LastTurnMs,
		"mem_free_mb":    s.MemFreeMB,
		"uptime_min":     s.UptimeMin,
		"control_url":    s.ControlURL,
		"device_model":   s.DeviceModel,
	}
	if s.Muted {
		stateAttrs["icon"] = "mdi:microphone-off"
	} else if s.State == "聆听中" || s.State == "唤醒" {
		stateAttrs["icon"] = "mdi:microphone"
	} else if s.State == "思考中" {
		stateAttrs["icon"] = "mdi:brain"
	} else if s.State == "播报中" {
		stateAttrs["icon"] = "mdi:account-voice"
	}
	b.postState(pfx+"_state", s.State, stateAttrs)

	heardState := truncRunes(s.LastHeard, 240)
	if heardState == "" {
		heardState = "暂无"
	}
	b.postState(pfx+"_last_heard", heardState, map[string]interface{}{
		"friendly_name": fn + "最后识别",
		"icon":          "mdi:microphone-message",
		"full_text":     s.LastHeard,
		"time":          s.LastWakeTime,
	})

	replyState := truncRunes(s.LastReply, 240)
	if replyState == "" {
		replyState = "暂无"
	}
	b.postState(pfx+"_last_reply", replyState, map[string]interface{}{
		"friendly_name": fn + "最后回复",
		"icon":          "mdi:message-reply-text",
		"full_text":     s.LastReply,
		"turn_ms":       s.LastTurnMs,
	})

	b.postState(pfx+"_volume", strconv.Itoa(s.Volume), map[string]interface{}{
		"friendly_name":       fn + "音量",
		"unit_of_measurement": "%",
		"icon":                "mdi:volume-high",
	})

	spkState := s.LastSpeaker
	if spkState == "" {
		spkState = "暂无"
	}
	b.postState(pfx+"_speaker", spkState, map[string]interface{}{
		"friendly_name":  fn + "说话人",
		"icon":           "mdi:account-voice",
		"confidence":     s.LastSpeakerConf,
		"enrolled_count": s.SpeakerCount,
		"time":           s.LastWakeTime,
	})

	alarmState := strconv.Itoa(s.AlarmCount)
	if s.AlarmRinging {
		alarmState = "响铃中: " + s.AlarmLabel
	}
	alarmItems := s.Alarms
	if alarmItems == nil {
		alarmItems = []AlarmView{}
	}
	b.postState(pfx+"_alarms", alarmState, map[string]interface{}{
		"friendly_name": fn + "闹钟与倒计时",
		"icon":          "mdi:alarm",
		"active_count":  s.AlarmCount,
		"ringing":       s.AlarmRinging,
		"ringing_label": s.AlarmLabel,
		"items":         alarmItems,
	})
}

func (b *haDashboardBridge) handleCommand(action, text string, level int, hasLevel bool, muted bool, hasMuted bool) (string, error) {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "speak":
		if strings.TrimSpace(text) == "" {
			return "", fmt.Errorf("missing text")
		}
		if b.onSpeak != nil {
			go func(t string) {
				if err := b.onSpeak(t); err != nil {
					logf("remote speak err: %v", err)
				}
			}(text)
		}
		return "speaking", nil
	case "volume":
		if !hasLevel {
			return "", fmt.Errorf("missing level")
		}
		if b.onSetVolume != nil {
			b.onSetVolume(level)
		}
		return fmt.Sprintf("volume=%d", level), nil
	case "mute":
		nxt := muted
		if !hasMuted {
			nxt = !b.snapshot().Muted
		}
		if b.onSetMute != nil {
			b.onSetMute(nxt)
		}
		return fmt.Sprintf("muted=%v", nxt), nil
	case "wake":
		if b.onWake != nil {
			b.onWake("ha-cmd")
		}
		return "waking", nil
	case "stop":
		if b.onStop != nil {
			b.onStop()
		}
		return "stopped", nil
	case "chime":
		if b.onChime != nil {
			go b.onChime()
		}
		return "chimed", nil
	default:
		return "", fmt.Errorf("unknown action: %s", action)
	}
}

func (b *haDashboardBridge) startHTTPServer() {
	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, code int, v interface{}) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(webAdminHTML))
	})
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		b.refreshSystemStats()
		if b.peer != nil {
			b.mu.Lock()
			b.snap.Peers = b.peer.listPeers()
			b.mu.Unlock()
		}
		if b.slim != nil {
			b.mu.Lock()
			b.snap.Roon = b.slim.status()
			b.mu.Unlock()
		}
		writeJSON(w, 200, b.snapshot())
	})
	mux.HandleFunc("/peers", func(w http.ResponseWriter, r *http.Request) {
		if b.peer == nil {
			writeJSON(w, 200, map[string]interface{}{"peers": []interface{}{}})
			return
		}
		writeJSON(w, 200, map[string]interface{}{"peers": b.peer.listPeers()})
	})
	mux.HandleFunc("/broadcast", func(w http.ResponseWriter, r *http.Request) {
		txt := r.URL.Query().Get("text")
		if txt == "" && r.Body != nil {
			var body struct {
				Text string `json:"text"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			txt = body.Text
		}
		if strings.TrimSpace(txt) == "" {
			writeJSON(w, 400, map[string]string{"error": "missing text"})
			return
		}
		_, _ = b.handleCommand("speak", txt, 0, false, false, false)
		relayed := 0
		if b.peer != nil {
			relayed = b.peer.broadcastSpeak(txt)
		}
		writeJSON(w, 200, map[string]interface{}{"ok": true, "relayed": relayed})
	})
	mux.HandleFunc("/intercom", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			writeJSON(w, 405, map[string]string{"error": "POST required"})
			return
		}
		if b.onIntercom == nil {
			writeJSON(w, 503, map[string]string{"error": "intercom not ready"})
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2*1024*1024))
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if len(data) <= 44 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
			writeJSON(w, 400, map[string]string{"error": "expected WAV audio"})
			return
		}
		from := strings.TrimSpace(r.URL.Query().Get("from"))
		if from == "" {
			from = "其他音箱"
		}
		if err := b.onIntercom(data, from); err != nil {
			writeJSON(w, 503, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]interface{}{"ok": true, "bytes": len(data)})
	})
	mux.HandleFunc("/speak", func(w http.ResponseWriter, r *http.Request) {
		txt := r.URL.Query().Get("text")
		if txt == "" && r.Body != nil {
			var body struct {
				Text string `json:"text"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			txt = body.Text
		}
		msg, err := b.handleCommand("speak", txt, 0, false, false, false)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"ok": msg})
	})
	mux.HandleFunc("/volume", func(w http.ResponseWriter, r *http.Request) {
		lvStr := r.URL.Query().Get("level")
		lv := 0
		has := false
		if lvStr != "" {
			if n, err := strconv.Atoi(lvStr); err == nil {
				lv, has = n, true
			}
		} else if r.Body != nil {
			var body struct {
				Level *int `json:"level"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Level != nil {
				lv, has = *body.Level, true
			}
		}
		msg, err := b.handleCommand("volume", "", lv, has, false, false)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"ok": msg})
	})
	mux.HandleFunc("/mute", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("on")
		m, has := false, false
		if q != "" {
			q = strings.ToLower(q)
			m = (q == "1" || q == "true" || q == "on" || q == "yes")
			has = true
		}
		msg, err := b.handleCommand("mute", "", 0, false, m, has)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"ok": msg})
	})
	mux.HandleFunc("/wake", func(w http.ResponseWriter, r *http.Request) {
		msg, _ := b.handleCommand("wake", "", 0, false, false, false)
		writeJSON(w, 200, map[string]string{"ok": msg})
	})
	mux.HandleFunc("/stop", func(w http.ResponseWriter, r *http.Request) {
		msg, _ := b.handleCommand("stop", "", 0, false, false, false)
		writeJSON(w, 200, map[string]string{"ok": msg})
	})
	mux.HandleFunc("/chime", func(w http.ResponseWriter, r *http.Request) {
		msg, _ := b.handleCommand("chime", "", 0, false, false, false)
		writeJSON(w, 200, map[string]string{"ok": msg})
	})
	mux.HandleFunc("/log", func(w http.ResponseWriter, r *http.Request) {
		data, err := os.ReadFile(logFilePath)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		lines := strings.Split(string(data), "\n")
		if len(lines) > 80 {
			lines = lines[len(lines)-80:]
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(strings.Join(lines, "\n")))
	})
	mux.HandleFunc("/templates", func(w http.ResponseWriter, r *http.Request) {
		if b.onListTemplates == nil {
			writeJSON(w, 200, map[string]interface{}{"templates": []interface{}{}})
			return
		}
		writeJSON(w, 200, map[string]interface{}{"templates": b.onListTemplates()})
	})
	mux.HandleFunc("/templates/delete", func(w http.ResponseWriter, r *http.Request) {
		idx, err := strconv.Atoi(r.URL.Query().Get("index"))
		if err != nil || idx < 0 {
			writeJSON(w, 400, map[string]string{"error": "invalid index"})
			return
		}
		if b.onDeleteTemplate == nil {
			writeJSON(w, 500, map[string]string{"error": "not available"})
			return
		}
		total, derr := b.onDeleteTemplate(idx)
		if derr != nil {
			writeJSON(w, 400, map[string]string{"error": derr.Error()})
			return
		}
		writeJSON(w, 200, map[string]interface{}{"ok": true, "total": total})
	})
	mux.HandleFunc("/enroll", func(w http.ResponseWriter, r *http.Request) {
		cnt := 3
		if v := r.URL.Query().Get("count"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 8 {
				cnt = n
			}
		}
		appendMode := r.URL.Query().Get("append") != "0"
		if b.onEnroll == nil {
			writeJSON(w, 500, map[string]string{"error": "not available"})
			return
		}
		res, err := b.onEnroll(cnt, appendMode)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, res)
	})
	mux.HandleFunc("/speakers", func(w http.ResponseWriter, r *http.Request) {
		if b.onListSpeakers == nil {
			writeJSON(w, 200, map[string]interface{}{"speakers": []interface{}{}})
			return
		}
		writeJSON(w, 200, map[string]interface{}{"speakers": b.onListSpeakers()})
	})
	mux.HandleFunc("/speakers/delete", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSpace(r.URL.Query().Get("name"))
		if name == "" {
			writeJSON(w, 400, map[string]string{"error": "missing name"})
			return
		}
		if b.onDeleteSpeaker == nil {
			writeJSON(w, 500, map[string]string{"error": "not available"})
			return
		}
		total, derr := b.onDeleteSpeaker(name)
		if derr != nil {
			writeJSON(w, 400, map[string]string{"error": derr.Error()})
			return
		}
		writeJSON(w, 200, map[string]interface{}{"ok": true, "total": total})
	})
	mux.HandleFunc("/speakers/enroll", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSpace(r.URL.Query().Get("name"))
		if name == "" && r.Body != nil {
			var body struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			name = strings.TrimSpace(body.Name)
		}
		if name == "" {
			writeJSON(w, 400, map[string]string{"error": "请输入姓名或称呼"})
			return
		}
		appendSample := r.URL.Query().Get("append") == "1"
		if b.onEnrollSpeaker == nil {
			writeJSON(w, 500, map[string]string{"error": "not available"})
			return
		}
		res, err := b.onEnrollSpeaker(name, appendSample)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, res)
	})
	mux.HandleFunc("/speakers/test", func(w http.ResponseWriter, r *http.Request) {
		if b.onTestSpeaker == nil {
			writeJSON(w, 500, map[string]string{"error": "not available"})
			return
		}
		res, err := b.onTestSpeaker()
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, res)
	})
	mux.HandleFunc("/alarms", func(w http.ResponseWriter, r *http.Request) {
		if b.onListAlarms == nil {
			writeJSON(w, 200, map[string]interface{}{"alarms": []interface{}{}, "ringing": false})
			return
		}
		items, ringing, label := b.onListAlarms()
		writeJSON(w, 200, map[string]interface{}{"alarms": items, "ringing": ringing, "ringing_label": label})
	})
	mux.HandleFunc("/alarms/add", func(w http.ResponseWriter, r *http.Request) {
		if b.onAddAlarm == nil {
			writeJSON(w, 500, map[string]string{"error": "not available"})
			return
		}
		var req AlarmAddRequest
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&req)
		}
		if q := r.URL.Query(); q.Get("label") != "" || q.Get("time") != "" || q.Get("seconds") != "" || q.Get("mode") != "" {
			if v := q.Get("label"); v != "" {
				req.Label = v
			}
			if v := q.Get("mode"); v != "" {
				req.Mode = v
			}
			if v := q.Get("time"); v != "" {
				req.Time = v
			}
			if v := q.Get("date"); v != "" {
				req.Date = v
			}
			if v := q.Get("seconds"); v != "" {
				req.Seconds, _ = strconv.Atoi(v)
			}
		}
		it, err := b.onAddAlarm(req)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]interface{}{"ok": true, "alarm": it})
	})
	mux.HandleFunc("/alarms/delete", func(w http.ResponseWriter, r *http.Request) {
		if b.onDeleteAlarm == nil {
			writeJSON(w, 500, map[string]string{"error": "not available"})
			return
		}
		target := r.URL.Query().Get("id")
		if target == "" {
			target = r.URL.Query().Get("target")
		}
		n, err := b.onDeleteAlarm(target)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]interface{}{"ok": true, "removed": n})
	})
	mux.HandleFunc("/alarms/toggle", func(w http.ResponseWriter, r *http.Request) {
		if b.onToggleAlarm == nil {
			writeJSON(w, 500, map[string]string{"error": "not available"})
			return
		}
		id := r.URL.Query().Get("id")
		en := r.URL.Query().Get("enabled") != "0" && strings.ToLower(r.URL.Query().Get("enabled")) != "false"
		it, err := b.onToggleAlarm(id, en)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]interface{}{"ok": true, "alarm": it})
	})
	mux.HandleFunc("/alarms/stop", func(w http.ResponseWriter, r *http.Request) {
		if b.onStopAlarm != nil {
			b.onStopAlarm()
		}
		writeJSON(w, 200, map[string]interface{}{"ok": true})
	})
	mux.HandleFunc("/settings", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if b.onGetSettings == nil {
				writeJSON(w, 200, map[string]interface{}{})
				return
			}
			writeJSON(w, 200, b.onGetSettings())
			return
		}
		var body struct {
			QwenTTSVoice    string   `json:"qwen_tts_voice"`
			QwenTTSRate     *float64 `json:"qwen_tts_rate"`
			WakeThresh      *float64 `json:"wake_thresh"`
			BargeThresh     *float64 `json:"barge_thresh"`
			MicDBThresh     *float64 `json:"mic_db_thresh"`
			SpeakerThresh   *float64 `json:"speaker_thresh"`
			SpeakerEnabled  *bool    `json:"speaker_enabled"`
			SpeakerInject   *bool    `json:"speaker_inject"`
			FollowUpEnabled *bool    `json:"follow_up_enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if b.onSaveSettings == nil {
			writeJSON(w, 500, map[string]string{"error": "not available"})
			return
		}
		if err := b.onSaveSettings(body.QwenTTSVoice, body.QwenTTSRate, body.WakeThresh, body.BargeThresh, body.MicDBThresh, body.SpeakerThresh, body.SpeakerEnabled, body.SpeakerInject, body.FollowUpEnabled); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]interface{}{"ok": true})
	})

	go func() {
		srv := &http.Server{
			Addr:              ":8090",
			Handler:           mux,
			ReadHeaderTimeout: 5 * time.Second,
		}
		logf("Control HTTP API listening on :8090")
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logf("Control HTTP API err: %v", err)
		}
	}()
}

func (b *haDashboardBridge) runWSEventLoop(stop <-chan struct{}) {
	var msgID int64
	for {
		select {
		case <-stop:
			return
		default:
		}
		b.cfgMu.Lock()
		haURL := strings.TrimRight(b.cfg.HAURL, "/")
		token := b.cfg.HAToken
		b.cfgMu.Unlock()
		if haURL == "" || token == "" {
			time.Sleep(10 * time.Second)
			continue
		}
		wsURL := strings.Replace(haURL, "http://", "ws://", 1)
		wsURL = strings.Replace(wsURL, "https://", "wss://", 1) + "/api/websocket"
		ws, err := dialWS(wsURL, 5*time.Second)
		if err != nil {
			time.Sleep(10 * time.Second)
			continue
		}
		func() {
			defer ws.close()
			if _, err := ws.readText(time.Now().Add(5 * time.Second)); err != nil {
				return
			}
			if err := ws.sendJSON(map[string]string{"type": "auth", "access_token": token}); err != nil {
				return
			}
			raw, err := ws.readText(time.Now().Add(5 * time.Second))
			if err != nil || !strings.Contains(string(raw), `"auth_ok"`) {
				return
			}
			ownEvent := b.cfg.effectiveDeviceID() + "_cmd"
			events := []string{ownEvent, "dingdong_all_cmd"}
			for _, evName := range events {
				id := atomic.AddInt64(&msgID, 1)
				if err := ws.sendJSON(map[string]interface{}{
					"id":         id,
					"type":       "subscribe_events",
					"event_type": evName,
				}); err != nil {
					return
				}
			}
			logf("Subscribed to HA events: %s, dingdong_all_cmd", ownEvent)
			b.notifyPush()
			for {
				select {
				case <-stop:
					return
				default:
				}
				msg, err := ws.readText(time.Now().Add(90 * time.Second))
				if err != nil {
					if ne, ok := err.(net.Error); ok && ne.Timeout() {
						pid := atomic.AddInt64(&msgID, 1)
						if err := ws.sendJSON(map[string]interface{}{"id": pid, "type": "ping"}); err != nil {
							return
						}
						continue
					}
					return
				}
				var ev struct {
					Type  string `json:"type"`
					Event struct {
						EventType string `json:"event_type"`
						Data      struct {
							Action  string `json:"action"`
							Text    string `json:"text"`
							Level   *int   `json:"level"`
							On      *bool  `json:"on"`
							Label   string `json:"label"`
							Mode    string `json:"mode"`
							Time    string `json:"time"`
							Date    string `json:"date"`
							Seconds int    `json:"seconds"`
							Target  string `json:"target"`
							ID      string `json:"id"`
						} `json:"data"`
					} `json:"event"`
				}
				if json.Unmarshal(msg, &ev) != nil || ev.Type != "event" || (ev.Event.EventType != ownEvent && ev.Event.EventType != "dingdong_all_cmd") {
					continue
				}
				d := ev.Event.Data
				act := strings.ToLower(strings.TrimSpace(d.Action))
				if act == "alarm_add" || act == "timer_add" {
					mode := d.Mode
					if act == "timer_add" && mode == "" {
						mode = "timer"
					}
					logf("HA alarm_add: mode=%q time=%q date=%q sec=%d label=%q", mode, d.Time, d.Date, d.Seconds, d.Label)
					if b.onAddAlarm != nil {
						if _, err := b.onAddAlarm(AlarmAddRequest{Label: d.Label, Mode: mode, Time: d.Time, Date: d.Date, Seconds: d.Seconds}); err != nil {
							logf("HA alarm_add err: %v", err)
						}
					}
					continue
				}
				if act == "alarm_delete" || act == "timer_delete" {
					tgt := d.Target
					if tgt == "" {
						tgt = d.ID
					}
					if tgt == "" {
						tgt = d.Label
					}
					if tgt == "" {
						tgt = d.Time
					}
					if tgt == "" && act == "timer_delete" {
						tgt = "timers"
					}
					logf("HA alarm_delete: target=%q", tgt)
					if b.onDeleteAlarm != nil {
						if _, err := b.onDeleteAlarm(tgt); err != nil {
							logf("HA alarm_delete err: %v", err)
						}
					}
					continue
				}
				if act == "alarm_stop" {
					if b.onStopAlarm != nil {
						b.onStopAlarm()
					}
					continue
				}
				lv, hasLv := 0, false
				if d.Level != nil {
					lv, hasLv = *d.Level, true
				}
				on, hasOn := false, false
				if d.On != nil {
					on, hasOn = *d.On, true
				}
				logf("HA cmd event: action=%q text=%q hasLv=%v lv=%d hasOn=%v on=%v", d.Action, truncRunes(d.Text, 40), hasLv, lv, hasOn, on)
				_, _ = b.handleCommand(d.Action, d.Text, lv, hasLv, on, hasOn)
			}
		}()
		time.Sleep(8 * time.Second)
	}
}

func (b *haDashboardBridge) start(stop <-chan struct{}) {
	b.startHTTPServer()
	go func() {
		// Initial push soon after startup
		b.pushAll()
		tick := time.NewTicker(60 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-b.pushCh:
				b.pushAll()
			case <-tick.C:
				b.pushAll()
			}
		}
	}()
	go b.runWSEventLoop(stop)
}

func encodeTextQuery(text string) string {
	return url.QueryEscape(text)
}
