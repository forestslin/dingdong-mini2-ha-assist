package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Minimal RFC 6455 WebSocket client over stdlib net.Conn (zero extra deps).
type wsConn struct {
	conn net.Conn
	r    *bufio.Reader
	wmu  sync.Mutex
}

func dialWS(wsURL string, timeout time.Duration) (*wsConn, error) {
	u, err := url.Parse(wsURL)
	if err != nil {
		return nil, err
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		if u.Scheme == "wss" {
			host += ":443"
		} else {
			host += ":80"
		}
	}
	conn, err := net.DialTimeout("tcp", host, timeout)
	if err != nil {
		return nil, err
	}
	var keyBytes [16]byte
	_, _ = rand.Read(keyBytes[:])
	key := base64.StdEncoding.EncodeToString(keyBytes[:])
	path := u.RequestURI()
	if path == "" {
		path = "/"
	}
	req := fmt.Sprintf(
		"GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		path, u.Host, key,
	)
	if _, err := conn.Write([]byte(req)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	r := bufio.NewReaderSize(conn, 65536)
	statusLine, err := r.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		_ = conn.Close()
		return nil, fmt.Errorf("ws handshake failed: %q err=%v", strings.TrimSpace(statusLine), err)
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	return &wsConn{conn: conn, r: r}, nil
}

func (w *wsConn) close() {
	if w != nil && w.conn != nil {
		_ = w.conn.Close()
	}
}

func (w *wsConn) sendFrame(op byte, payload []byte) error {
	w.wmu.Lock()
	defer w.wmu.Unlock()
	var hdr bytes.Buffer
	hdr.WriteByte(0x80 | op)
	n := len(payload)
	if n < 126 {
		hdr.WriteByte(0x80 | byte(n))
	} else if n < 65536 {
		hdr.WriteByte(0x80 | 126)
		_ = binary.Write(&hdr, binary.BigEndian, uint16(n))
	} else {
		hdr.WriteByte(0x80 | 127)
		_ = binary.Write(&hdr, binary.BigEndian, uint64(n))
	}
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	hdr.Write(mask[:])
	masked := make([]byte, n)
	for i := 0; i < n; i++ {
		masked[i] = payload[i] ^ mask[i&3]
	}
	_, err := w.conn.Write(append(hdr.Bytes(), masked...))
	return err
}

func (w *wsConn) sendJSON(v interface{}) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return w.sendFrame(0x1, b)
}

func (w *wsConn) sendBinary(b []byte) error {
	return w.sendFrame(0x2, b)
}

func (w *wsConn) readText(deadline time.Time) ([]byte, error) {
	if !deadline.IsZero() {
		_ = w.conn.SetReadDeadline(deadline)
	}
	var acc bytes.Buffer
	for {
		b0, err := w.r.ReadByte()
		if err != nil {
			return nil, err
		}
		b1, err := w.r.ReadByte()
		if err != nil {
			return nil, err
		}
		fin := (b0 & 0x80) != 0
		op := b0 & 0x0F
		length := uint64(b1 & 0x7F)
		switch length {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(w.r, ext[:]); err != nil {
				return nil, err
			}
			length = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(w.r, ext[:]); err != nil {
				return nil, err
			}
			length = binary.BigEndian.Uint64(ext[:])
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(w.r, payload); err != nil {
			return nil, err
		}
		switch op {
		case 0x9: // ping
			_ = w.sendFrame(0xA, payload)
		case 0xA: // pong
			continue
		case 0x8: // close
			return nil, io.EOF
		case 0x1, 0x0:
			acc.Write(payload)
			if fin {
				return acc.Bytes(), nil
			}
		}
	}
}

type haEvent struct {
	Type  string `json:"type"`
	Event struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	} `json:"event"`
	Success bool `json:"success"`
}

func runHAPipelineTurn(
	ctx context.Context,
	cfg Config,
	conversationID string,
	audioCh <-chan []int16,
	onState func(ledState),
	onLog func(string, ...interface{}),
) (heardText string, ttsURL string, replyText string, outConvID string, err error) {
	wsURL := strings.Replace(strings.TrimRight(cfg.HAURL, "/"), "http://", "ws://", 1)
	wsURL = strings.Replace(wsURL, "https://", "wss://", 1) + "/api/websocket"

	ws, err := dialWS(wsURL, 5*time.Second)
	if err != nil {
		return "", "", "", conversationID, fmt.Errorf("dial HA WS: %w", err)
	}
	defer ws.close()

	// Auth handshake
	if _, err := ws.readText(time.Now().Add(5 * time.Second)); err != nil {
		return "", "", "", conversationID, fmt.Errorf("read auth_required: %w", err)
	}
	if err := ws.sendJSON(map[string]string{"type": "auth", "access_token": cfg.HAToken}); err != nil {
		return "", "", "", conversationID, err
	}
	raw, err := ws.readText(time.Now().Add(5 * time.Second))
	if err != nil {
		return "", "", "", conversationID, fmt.Errorf("read auth_ok: %w", err)
	}
	if !strings.Contains(string(raw), `"auth_ok"`) {
		return "", "", "", conversationID, fmt.Errorf("HA auth failed: %s", string(raw))
	}

	endStage := "tts"
	if cfg.QwenTTSKey != "" {
		// Skip HA TTS completely; synthesize locally with Beijing DashScope qwen-audio-3.1-tts-flash!
		endStage = "intent"
	}
	req := map[string]interface{}{
		"id":          1,
		"type":        "assist_pipeline/run",
		"start_stage": "stt",
		"end_stage":   endStage,
		"input":       map[string]interface{}{"sample_rate": 16000},
	}
	if conversationID != "" {
		req["conversation_id"] = conversationID
	}
	if cfg.PipelineID != "" {
		req["pipeline"] = cfg.PipelineID
	}
	if err := ws.sendJSON(req); err != nil {
		return "", "", "", conversationID, err
	}

	handlerCh := make(chan byte, 1)
	doneCh := make(chan struct{})
	var readErr error
	var gotHeard string
	var gotTTS string
	var gotReply string
	gotConvID := conversationID

	go func() {
		defer close(doneCh)
		for {
			msg, err := ws.readText(time.Now().Add(45 * time.Second))
			if err != nil {
				readErr = err
				return
			}
			var ev haEvent
			if err := json.Unmarshal(msg, &ev); err != nil {
				continue
			}
			if ev.Type != "event" {
				if ev.Type == "result" && !ev.Success {
					readErr = fmt.Errorf("pipeline error: %s", string(msg))
					return
				}
				continue
			}
			switch ev.Event.Type {
			case "run-start":
				var d struct {
					RunnerData struct {
						STTBinaryHandlerID int `json:"stt_binary_handler_id"`
					} `json:"runner_data"`
				}
				if json.Unmarshal(ev.Event.Data, &d) == nil {
					select {
					case handlerCh <- byte(d.RunnerData.STTBinaryHandlerID):
					default:
					}
				}
				onState(ledListening)
			case "stt-end":
				var d struct {
					STTOutput struct {
						Text string `json:"text"`
					} `json:"stt_output"`
				}
				_ = json.Unmarshal(ev.Event.Data, &d)
				gotHeard = d.STTOutput.Text
				onLog("STT: %q", gotHeard)
				onState(ledThinking)
			case "intent-start":
				onState(ledThinking)
			case "intent-end":
				var d struct {
					IntentOutput struct {
						ConversationID string `json:"conversation_id"`
						Response       struct {
							Speech struct {
								Plain struct {
									Speech string `json:"speech"`
								} `json:"plain"`
							} `json:"speech"`
						} `json:"response"`
					} `json:"intent_output"`
				}
				_ = json.Unmarshal(ev.Event.Data, &d)
				if d.IntentOutput.ConversationID != "" {
					gotConvID = d.IntentOutput.ConversationID
				}
				gotReply = d.IntentOutput.Response.Speech.Plain.Speech
				onLog("INTENT: %q", gotReply)
			case "tts-end":
				var d struct {
					TTSOutput struct {
						URL string `json:"url"`
					} `json:"tts_output"`
				}
				_ = json.Unmarshal(ev.Event.Data, &d)
				gotTTS = d.TTSOutput.URL
				onLog("TTS URL: %s", gotTTS)
			case "run-end":
				return
			case "error":
				readErr = fmt.Errorf("HA pipeline event error: %s", string(ev.Event.Data))
				return
			}
		}
	}()

	var handlerID byte
	select {
	case handlerID = <-handlerCh:
	case <-doneCh:
		return "", "", "", gotConvID, readErr
	case <-ctx.Done():
		return "", "", "", gotConvID, ctx.Err()
	case <-time.After(6 * time.Second):
		return "", "", "", gotConvID, fmt.Errorf("timeout waiting for run-start")
	}

	// Stream audio chunks until channel closes, ctx cancels, or HA ends STT.
streamLoop:
	for {
		select {
		case <-ctx.Done():
			_ = ws.sendBinary([]byte{handlerID})
			return "", "", "", gotConvID, ctx.Err()
		case <-doneCh:
			break streamLoop
		case pcm, ok := <-audioCh:
			if !ok {
				_ = ws.sendBinary([]byte{handlerID})
				break streamLoop
			}
			pkt := make([]byte, 1+len(pcm)*2)
			pkt[0] = handlerID
			for i, s := range pcm {
				binary.LittleEndian.PutUint16(pkt[1+i*2:3+i*2], uint16(s))
			}
			if err := ws.sendBinary(pkt); err != nil {
				break streamLoop
			}
		}
	}

	select {
	case <-doneCh:
	case <-ctx.Done():
		return "", "", "", gotConvID, ctx.Err()
	case <-time.After(35 * time.Second):
		return "", "", "", gotConvID, fmt.Errorf("timeout waiting for HA response")
	}
	if readErr != nil && gotTTS == "" && gotReply == "" {
		return gotHeard, "", "", gotConvID, readErr
	}
	return gotHeard, gotTTS, gotReply, gotConvID, nil
}

func synthesizeQwenTTS(ctx context.Context, cfg Config, text string) ([]byte, string, error) {
	baseURL := strings.TrimRight(cfg.QwenTTSBaseURL, "/")
	if baseURL == "" {
		baseURL = "https://dashscope.aliyuncs.com"
	}
	voice := cfg.QwenTTSVoice
	if voice == "" {
		voice = "longxiaoxia_v3.1"
	}
	model := cfg.QwenTTSModel
	if model == "" {
		model = "qwen-audio-3.1-tts-flash"
	}
	// Truncate safely at 580 runes
	runes := []rune(strings.TrimSpace(text))
	if len(runes) > 580 {
		text = string(runes[:580])
	}
	inputMap := map[string]interface{}{
		"text":   text,
		"voice":  voice,
		"format": "mp3",
	}
	if cfg.QwenTTSRate > 0 {
		rate := cfg.QwenTTSRate
		if rate < 0.5 {
			rate = 0.5
		}
		if rate > 2.0 {
			rate = 2.0
		}
		inputMap["rate"] = rate
	}
	payload := map[string]interface{}{
		"model": model,
		"input": inputMap,
	}
	body, _ := json.Marshal(payload)
	endpoint := baseURL + "/api/v1/services/audio/tts/SpeechSynthesizer"
	cli := &http.Client{Timeout: 15 * time.Second}
	var respBody []byte
	var lastStatus int
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, "", err
		}
		req.Header.Set("Authorization", "Bearer "+cfg.QwenTTSKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := cli.Do(req)
		if err != nil {
			return nil, "", err
		}
		respBody, _ = io.ReadAll(resp.Body)
		lastStatus = resp.StatusCode
		_ = resp.Body.Close()
		if lastStatus == 429 && attempt == 0 {
			time.Sleep(250 * time.Millisecond)
			continue
		}
		break
	}
	if lastStatus >= 300 {
		return nil, "", fmt.Errorf("qwen-tts HTTP %d: %s", lastStatus, string(respBody))
	}
	var parsed struct {
		Output struct {
			Audio struct {
				URL  string `json:"url"`
				Data string `json:"data"`
			} `json:"audio"`
		} `json:"output"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, "", fmt.Errorf("qwen-tts parse: %w", err)
	}
	if parsed.Output.Audio.Data != "" {
		raw, err := base64.StdEncoding.DecodeString(parsed.Output.Audio.Data)
		if err == nil {
			return raw, "audio/mpeg", nil
		}
	}
	if parsed.Output.Audio.URL == "" {
		return nil, "", fmt.Errorf("qwen-tts empty audio url: %s", string(respBody))
	}
	areq, err := http.NewRequestWithContext(ctx, "GET", parsed.Output.Audio.URL, nil)
	if err != nil {
		return nil, "", err
	}
	aresp, err := cli.Do(areq)
	if err != nil {
		return nil, "", err
	}
	defer aresp.Body.Close()
	if aresp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("qwen-tts audio HTTP %d", aresp.StatusCode)
	}
	audioBytes, err := io.ReadAll(aresp.Body)
	return audioBytes, aresp.Header.Get("Content-Type"), err
}

// splitSentencesForTTS splits a reply into natural spoken chunks so chunk #1
// (short, ~10-35 chars) synthesizes and starts speaking in ~0.5s while remaining
// chunks synthesize in parallel in the background!
func splitSentencesForTTS(text string) []string {
	t := strings.TrimSpace(text)
	if t == "" {
		return nil
	}
	var out []string
	var cur []rune
	runes := []rune(t)
	flush := func() {
		s := strings.TrimSpace(string(cur))
		if s != "" {
			out = append(out, s)
		}
		cur = cur[:0]
	}
	for i, r := range runes {
		cur = append(cur, r)
		isStrong := r == '。' || r == '！' || r == '？' || r == '!' || r == '?' || r == '\n'
		isSoft := r == '；' || r == ';' || r == '，' || r == ','
		// First chunk: flush eagerly at >=10 runes on strong break or >=14 runes on comma for ultra-fast TTFA!
		if len(out) == 0 {
			if (isStrong && len(cur) >= 6) || (isSoft && len(cur) >= 14) {
				flush()
				continue
			}
		} else {
			// Subsequent chunks: group up to ~65 runes cleanly on sentence boundaries
			if (isStrong && len(cur) >= 24) || (isSoft && len(cur) >= 55) {
				flush()
				continue
			}
		}
		if i == len(runes)-1 {
			flush()
		}
	}
	if len(out) == 0 {
		return []string{t}
	}
	return out
}

func downloadTTS(cfg Config, relOrAbsURL string) ([]byte, string, error) {
	full := relOrAbsURL
	if strings.HasPrefix(full, "/") {
		full = strings.TrimRight(cfg.HAURL, "/") + full
	}
	req, err := http.NewRequest("GET", full, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.HAToken)
	cli := &http.Client{Timeout: 20 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("TTS HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	return b, resp.Header.Get("Content-Type"), err
}

func encodeWAV16k(pcm []int16) []byte {
	dataSize := len(pcm) * 2
	buf := make([]byte, 44+dataSize)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataSize))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(buf[22:24], 1) // mono
	binary.LittleEndian.PutUint32(buf[24:28], 16000)
	binary.LittleEndian.PutUint32(buf[28:32], 32000)
	binary.LittleEndian.PutUint16(buf[32:34], 2)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataSize))
	for i, s := range pcm {
		binary.LittleEndian.PutUint16(buf[44+i*2:46+i*2], uint16(s))
	}
	return buf
}

func transcribeQwenASR(ctx context.Context, cfg Config, pcm []int16) (string, error) {
	baseURL := strings.TrimRight(cfg.QwenTTSBaseURL, "/")
	if baseURL == "" {
		baseURL = "https://dashscope.aliyuncs.com"
	}
	model := cfg.QwenASRModel
	if model == "" {
		model = "qwen-audio-3.1-asr-flash"
	}
	wav := encodeWAV16k(pcm)
	b64 := base64.StdEncoding.EncodeToString(wav)
	payload := map[string]interface{}{
		"model": model,
		"input": map[string]interface{}{
			"messages": []map[string]interface{}{
				{
					"role": "user",
					"content": []map[string]string{
						{"audio": "data:audio/wav;base64," + b64},
					},
				},
			},
		},
		"parameters": map[string]interface{}{
			"format": "wav",
		},
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, "POST", baseURL+"/api/v1/services/aigc/multimodal-generation/generation", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.QwenTTSKey)
	req.Header.Set("Content-Type", "application/json")
	cli := &http.Client{Timeout: 12 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("qwen-asr HTTP %d: %s", resp.StatusCode, string(rb))
	}
	var parsed struct {
		Text     string `json:"text"`
		Sentence struct {
			Text string `json:"text"`
		} `json:"sentence"`
		Output struct {
			Text     string `json:"text"`
			Sentence struct {
				Text string `json:"text"`
			} `json:"sentence"`
		} `json:"output"`
	}
	if err := json.Unmarshal(rb, &parsed); err != nil {
		return "", fmt.Errorf("qwen-asr parse: %w", err)
	}
	for _, cand := range []string{parsed.Text, parsed.Sentence.Text, parsed.Output.Text, parsed.Output.Sentence.Text} {
		if t := strings.TrimSpace(cand); t != "" {
			return t, nil
		}
	}
	return "", nil
}

func callHAConversation(ctx context.Context, cfg Config, text, convID string) (replyText string, outConvID string, err error) {
	baseURL := strings.TrimRight(cfg.HAURL, "/")
	agentID := cfg.HAAgentID
	if agentID == "" {
		agentID = "conversation.extended_openai_conversation"
	}
	bodyMap := map[string]interface{}{
		"text":     text,
		"agent_id": agentID,
		"language": "zh-CN",
	}
	if convID != "" {
		bodyMap["conversation_id"] = convID
	}
	body, _ := json.Marshal(bodyMap)
	req, err := http.NewRequestWithContext(ctx, "POST", baseURL+"/api/conversation/process", bytes.NewReader(body))
	if err != nil {
		return "", convID, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.HAToken)
	req.Header.Set("Content-Type", "application/json")
	cli := &http.Client{Timeout: 30 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return "", convID, err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return "", convID, fmt.Errorf("HA conversation HTTP %d: %s", resp.StatusCode, string(rb))
	}
	var parsed struct {
		ConversationID string `json:"conversation_id"`
		Response       struct {
			Speech struct {
				Plain struct {
					Speech string `json:"speech"`
				} `json:"plain"`
			} `json:"speech"`
		} `json:"response"`
	}
	if err := json.Unmarshal(rb, &parsed); err != nil {
		return "", convID, err
	}
	oc := parsed.ConversationID
	if oc == "" {
		oc = convID
	}
	return parsed.Response.Speech.Plain.Speech, oc, nil
}

func synthesizeHATTSFallback(ctx context.Context, cfg Config, text string) ([]byte, string, error) {
	baseURL := strings.TrimRight(cfg.HAURL, "/")
	body, _ := json.Marshal(map[string]interface{}{
		"platform": "tts.piper",
		"language": "zh-CN",
		"message":  strings.TrimSpace(text),
	})
	req, err := http.NewRequestWithContext(ctx, "POST", baseURL+"/api/tts_get_url", bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.HAToken)
	req.Header.Set("Content-Type", "application/json")
	cli := &http.Client{Timeout: 12 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("HA tts_get_url HTTP %d: %s", resp.StatusCode, string(rb))
	}
	var res struct {
		URL  string `json:"url"`
		Path string `json:"path"`
	}
	if err := json.Unmarshal(rb, &res); err != nil {
		return nil, "", err
	}
	u := res.Path
	if u == "" {
		u = res.URL
	}
	if u == "" {
		return nil, "", fmt.Errorf("HA tts_get_url empty url: %s", string(rb))
	}
	return downloadTTS(cfg, u)
}
