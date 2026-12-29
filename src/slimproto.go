package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hajimehoshi/go-mp3"
	"github.com/mewkiz/flac"
)

const (
	slimProtoPort = 3483
)

type slimClient struct {
	deviceID  string
	name      string
	serverIP  string // optional explicit Roon Server IP (empty = auto UDP discover)
	mac       [6]byte
	uuid      [16]byte
	player    *speakerPlayer
	startAt   time.Time
	enabled   bool
	stopCh    chan struct{}

	mu             sync.Mutex
	ctrlConn       net.Conn
	streamConn     net.Conn
	streamDone     chan struct{}
	connected      bool
	playing        bool
	paused         bool
	ducked         int32
	gain           float64 // 0..1.5 from audg
	onVolume       func(pct int)
	lastAudgPct    int
	room           string
	haURL          string
	haToken        string
	roonEntityID   string // optional explicit HA media_player entity_id (auto-matched if empty)
	resolvedEntity string
	entityLookupAt time.Time
	pushTimer      *time.Timer
	pendingPushPct int
	pushSeq        uint64
	lastPushPct    int
	lastPushAt     time.Time
	httpClient     *http.Client
	bytesRecv      uint64
	elapsedMs      uint32
	curServer      string
}

func newSlimClient(deviceID, name, serverIP string, player *speakerPlayer, enabled bool) *slimClient {
	if deviceID == "" {
		deviceID = "dingdong_mini2"
	}
	if name == "" {
		name = "叮咚音箱"
	}
	sum := sha256.Sum256([]byte("dingdong-slim:" + deviceID))
	var mac [6]byte
	mac[0] = 0x02 // locally administered unicast
	copy(mac[1:], sum[:5])
	var uuid [16]byte
	copy(uuid[:], sum[5:21])
	return &slimClient{
		deviceID: deviceID,
		name:     name,
		serverIP: strings.TrimSpace(serverIP),
		mac:      mac,
		uuid:     uuid,
		player:   player,
		startAt:  time.Now(),
		enabled:  enabled,
		gain:     0.8,
		stopCh:   make(chan struct{}),
	}
}

func (s *slimClient) setDucked(on bool) {
	if on {
		atomic.StoreInt32(&s.ducked, 1)
	} else {
		atomic.StoreInt32(&s.ducked, 0)
	}
}

func (s *slimClient) status() map[string]interface{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]interface{}{
		"enabled":   s.enabled,
		"connected": s.connected,
		"playing":   s.playing && !s.paused,
		"paused":    s.paused,
		"server":    s.curServer,
		"mac":       fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", s.mac[0], s.mac[1], s.mac[2], s.mac[3], s.mac[4], s.mac[5]),
		"name":      s.name,
	}
}

func (s *slimClient) start() {
	if !s.enabled {
		return
	}
	go s.runLoop()
}

func (s *slimClient) setHAConfig(haURL, haToken, room, entityID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.haURL = strings.TrimRight(strings.TrimSpace(haURL), "/")
	s.haToken = strings.TrimSpace(haToken)
	s.room = strings.TrimSpace(room)
	s.roonEntityID = strings.TrimSpace(entityID)
	s.resolvedEntity = ""
	s.entityLookupAt = time.Time{}
	if s.httpClient == nil {
		s.httpClient = &http.Client{Timeout: 4 * time.Second}
	}
}

func normMatchName(str string) string {
	str = strings.ToLower(strings.TrimSpace(str))
	r := strings.NewReplacer(" ", "", "\t", "", "_", "", "-", "", "(", "", ")", "", "（", "", "）", "")
	return r.Replace(str)
}

func intAbs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func (s *slimClient) resolveHAEntityID() string {
	s.mu.Lock()
	if s.roonEntityID != "" {
		eid := s.roonEntityID
		s.mu.Unlock()
		return eid
	}
	if s.resolvedEntity != "" {
		eid := s.resolvedEntity
		s.mu.Unlock()
		return eid
	}
	if !s.entityLookupAt.IsZero() && time.Since(s.entityLookupAt) < 60*time.Second {
		s.mu.Unlock()
		return ""
	}
	s.entityLookupAt = time.Now()
	haURL, haToken, sName, sRoom, client := s.haURL, s.haToken, s.name, s.room, s.httpClient
	s.mu.Unlock()

	if haURL == "" || haToken == "" || client == nil {
		return ""
	}
	req, err := http.NewRequest("GET", haURL+"/api/states", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+haToken)
	resp, err := client.Do(req)
	if err != nil {
		logf("Roon HA entity lookup err: %v", err)
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	var states []struct {
		EntityID   string `json:"entity_id"`
		Attributes struct {
			FriendlyName string `json:"friendly_name"`
		} `json:"attributes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&states); err != nil {
		return ""
	}
	wantName := normMatchName(sName)
	wantRoom := normMatchName(sRoom)
	var exactMatches []string
	var roomMatches []string
	for _, st := range states {
		if !strings.HasPrefix(st.EntityID, "media_player.") {
			continue
		}
		fn := normMatchName(st.Attributes.FriendlyName)
		if wantName != "" && fn == wantName {
			exactMatches = append(exactMatches, st.EntityID)
		}
		if wantRoom != "" && strings.Contains(fn, "dingdong") && strings.Contains(fn, wantRoom) {
			roomMatches = append(roomMatches, st.EntityID)
		}
	}
	found := ""
	if len(exactMatches) == 1 {
		found = exactMatches[0]
	} else if len(roomMatches) == 1 {
		found = roomMatches[0]
	}
	if found != "" {
		s.mu.Lock()
		s.resolvedEntity = found
		s.mu.Unlock()
		logf("Roon HA entity auto-matched: %s (name=%q room=%q)", found, sName, sRoom)
	}
	return found
}

// pushVolumeToRoon debounces local mini2 volume changes and syncs them back to Roon via HA media_player.volume_set.
func (s *slimClient) pushVolumeToRoon(pct int) {
	if !s.enabled {
		return
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	s.mu.Lock()
	if s.haURL == "" || s.haToken == "" || !s.connected {
		s.mu.Unlock()
		return
	}
	s.pendingPushPct = pct
	s.pushSeq++
	s.lastPushPct = pct
	s.lastPushAt = time.Now()
	if s.pushTimer != nil {
		s.pushTimer.Stop()
	}
	s.pushTimer = time.AfterFunc(120*time.Millisecond, s.flushVolumePush)
	s.mu.Unlock()
}

func (s *slimClient) flushVolumePush() {
	s.mu.Lock()
	s.pushTimer = nil
	pct := s.pendingPushPct
	seq := s.pushSeq
	haURL, haToken, client := s.haURL, s.haToken, s.httpClient
	s.mu.Unlock()
	if haURL == "" || haToken == "" || client == nil {
		return
	}
	eid := s.resolveHAEntityID()
	if eid == "" {
		return
	}
	body, _ := json.Marshal(map[string]interface{}{
		"entity_id":    eid,
		"volume_level": float64(pct) / 100.0,
	})
	req, err := http.NewRequest("POST", haURL+"/api/services/media_player/volume_set", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+haToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		logf("Roon volume push err (%s=%d%%): %v", eid, pct, err)
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		s.mu.Lock()
		if s.pushSeq == seq {
			s.lastAudgPct = pct
			s.lastPushPct = pct
			s.lastPushAt = time.Now()
		}
		s.mu.Unlock()
		logf("Roon volume synced -> %s = %d%%", eid, pct)
	} else {
		logf("Roon volume push HTTP %d (%s=%d%%)", resp.StatusCode, eid, pct)
	}
}

func (s *slimClient) close() {
	select {
	case <-s.stopCh:
	default:
		close(s.stopCh)
	}
	s.stopStream()
	s.mu.Lock()
	if s.pushTimer != nil {
		s.pushTimer.Stop()
		s.pushTimer = nil
	}
	if s.ctrlConn != nil {
		_ = s.ctrlConn.Close()
		s.ctrlConn = nil
	}
	s.mu.Unlock()
}

func (s *slimClient) discoverServer() string {
	if s.serverIP != "" {
		return s.serverIP
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return ""
	}
	defer conn.Close()
	// Slimproto TLV discovery query: 'e' + IPAD\0 + NAME\0 + JSON\0
	pkt := []byte("eIPAD\x00NAME\x00JSON\x00")
	targets := []string{"255.255.255.255"}
	if ip := net.ParseIP(localWLANIP()).To4(); ip != nil {
		targets = append(targets, fmt.Sprintf("%d.%d.%d.255", ip[0], ip[1], ip[2]))
	}
	for _, host := range targets {
		if dst := net.ParseIP(host); dst != nil {
			_, _ = conn.WriteToUDP(pkt, &net.UDPAddr{IP: dst, Port: slimProtoPort})
		}
	}
	_ = conn.SetReadDeadline(time.Now().Add(2500 * time.Millisecond))
	buf := make([]byte, 1024)
	n, raddr, err := conn.ReadFromUDP(buf)
	if err != nil || n == 0 || raddr == nil {
		return ""
	}
	if buf[0] == 'E' {
		return raddr.IP.String()
	}
	return ""
}

func (s *slimClient) sendFrame(tag string, payload []byte) error {
	s.mu.Lock()
	c := s.ctrlConn
	s.mu.Unlock()
	if c == nil {
		return io.EOF
	}
	buf := make([]byte, 8+len(payload))
	copy(buf[0:4], tag)
	binary.BigEndian.PutUint32(buf[4:8], uint32(len(payload)))
	copy(buf[8:], payload)
	_ = c.SetWriteDeadline(time.Now().Add(4 * time.Second))
	_, err := c.Write(buf)
	return err
}

func (s *slimClient) sendHELO() error {
	caps := "Model=squeezelite,AccuratePlayPoints=1,HasDigitalOut=0,ModelName=DingDong-mini2,MaxSampleRate=48000,flc,pcm,mp3"
	payload := make([]byte, 36+len(caps))
	payload[0] = 12 // squeezelite (widely supported by Roon Squeezebox!)
	payload[1] = 0  // revision
	copy(payload[2:8], s.mac[:])
	copy(payload[8:24], s.uuid[:])
	// wlan channel list = 0 (24..25)
	// bytes received = 0 (26..33)
	copy(payload[34:36], "EN")
	copy(payload[36:], caps)
	return s.sendFrame("HELO", payload)
}

func (s *slimClient) sendSTAT(code string, serverTimestamp uint32) {
	s.mu.Lock()
	br := s.bytesRecv
	em := s.elapsedMs
	s.mu.Unlock()
	p := make([]byte, 53)
	copy(p[0:4], code)
	p[4] = 0 // crlf
	p[5] = 0 // mas init
	p[6] = 0 // mas mode
	binary.BigEndian.PutUint32(p[7:11], 2*1024*1024) // buffer size
	bufFull := uint32(0)
	if s.playing {
		bufFull = 131072
	}
	binary.BigEndian.PutUint32(p[11:15], bufFull)
	binary.BigEndian.PutUint64(p[15:23], br)
	binary.BigEndian.PutUint16(p[23:25], 0) // signal
	jiff := uint32(time.Since(s.startAt).Milliseconds())
	binary.BigEndian.PutUint32(p[25:29], jiff)
	binary.BigEndian.PutUint32(p[29:33], 2*1024*1024) // output buffer size
	binary.BigEndian.PutUint32(p[33:37], bufFull)
	binary.BigEndian.PutUint32(p[37:41], em/1000) // elapsed seconds
	binary.BigEndian.PutUint16(p[41:43], 0)       // voltage
	binary.BigEndian.PutUint32(p[43:47], em)      // elapsed ms
	binary.BigEndian.PutUint32(p[47:51], serverTimestamp)
	binary.BigEndian.PutUint16(p[51:53], 0) // error code
	_ = s.sendFrame("STAT", p)
}

func (s *slimClient) sendSETDName() {
	p := make([]byte, 1+len(s.name)+1)
	p[0] = 0
	copy(p[1:], s.name)
	_ = s.sendFrame("SETD", p)
}

func (s *slimClient) stopStream() {
	s.mu.Lock()
	sc := s.streamConn
	s.streamConn = nil
	s.playing = false
	s.paused = false
	s.mu.Unlock()
	if sc != nil {
		_ = sc.Close()
	}
}

// pauseFromButton pauses active Roon playback via Slimproto IR pause code and closes the local audio stream.
func (s *slimClient) pauseFromButton() bool {
	s.mu.Lock()
	wasPlaying := s.playing && !s.paused
	s.mu.Unlock()
	if !wasPlaying {
		return false
	}
	// Slimproto IR frame: [jiffies(4 BE), format(1=0x01), no_bits(1=0x20), ir_code(4 BE)]
	// 0x768920df = Logitech Squeezebox Pause IR code (recognized natively by Roon Server)
	p := make([]byte, 10)
	binary.BigEndian.PutUint32(p[0:4], uint32(time.Since(s.startAt).Milliseconds()))
	p[4] = 0x01
	p[5] = 0x20
	binary.BigEndian.PutUint32(p[6:10], 0x768920df)
	_ = s.sendFrame("IR  ", p)
	s.stopStream()
	s.sendSTAT("STMp", 0)
	logf("Roon(Slimproto) paused by stop button/cmd")
	return true
}

func slimSampleRate(code byte) uint32 {
	switch code {
	case '0':
		return 11025
	case '1':
		return 22050
	case '2':
		return 32000
	case '3':
		return 44100
	case '4':
		return 48000
	case '5':
		return 8000
	case '6':
		return 12000
	case '7':
		return 16000
	case '8':
		return 24000
	case '9':
		return 96000
	default:
		return 44100
	}
}

func (s *slimClient) handleStrm(ctrlIP string, data []byte) {
	if len(data) < 24 {
		return
	}
	cmd := data[0]
	format := data[2]
	sampleSizeCode := data[3]
	sampleRate := slimSampleRate(data[4])
	channels := 2
	if data[5] == '1' {
		channels = 1
	}
	bigEndian := data[6] == '0'
	replayGain := binary.BigEndian.Uint32(data[14:18])
	srvPort := binary.BigEndian.Uint16(data[18:20])
	srvIP := net.IPv4(data[20], data[21], data[22], data[23]).String()
	if srvIP == "0.0.0.0" {
		srvIP = ctrlIP
	}
	reqHeader := string(data[24:])

	switch cmd {
	case 't':
		s.sendSTAT("STMt", replayGain)
	case 'p':
		s.mu.Lock()
		s.paused = true
		s.mu.Unlock()
		s.sendSTAT("STMp", 0)
	case 'u':
		s.mu.Lock()
		s.paused = false
		s.mu.Unlock()
		s.sendSTAT("STMr", 0)
	case 'q', 'f':
		s.stopStream()
		s.sendSTAT("STMf", 0)
	case 's':
		s.stopStream()
		if srvPort == 0 {
			srvPort = 9000
		}
		addr := fmt.Sprintf("%s:%d", srvIP, srvPort)
		s.sendSTAT("STMc", 0)
		logf("Roon(Slimproto) start stream: fmt=%c rate=%d ch=%d sz=%c be=%v addr=%s", format, sampleRate, channels, sampleSizeCode, bigEndian, addr)
		go s.playHTTPStream(addr, reqHeader, format, sampleSizeCode, sampleRate, channels, bigEndian)
	}
}

func (s *slimClient) playHTTPStream(addr, reqHeader string, format, sampleSizeCode byte, inRate uint32, channels int, bigEndian bool) {
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		logf("Roon stream dial %s err: %v", addr, err)
		s.sendSTAT("STMn", 0)
		return
	}
	s.mu.Lock()
	s.streamConn = conn
	s.playing = true
	s.paused = false
	s.bytesRecv = 0
	s.elapsedMs = 0
	s.mu.Unlock()
	defer func() {
		_ = conn.Close()
		s.mu.Lock()
		if s.streamConn == conn {
			s.streamConn = nil
			s.playing = false
			s.paused = false
		}
		s.mu.Unlock()
	}()

	if strings.TrimSpace(reqHeader) != "" {
		if _, err := conn.Write([]byte(reqHeader)); err != nil {
			s.sendSTAT("STMn", 0)
			return
		}
	}

	// Read HTTP response headers line-by-line until \r\n\r\n
	hdrBuf := make([]byte, 0, 1024)
	tmp := make([]byte, 1)
	for len(hdrBuf) < 8192 {
		n, err := conn.Read(tmp)
		if err != nil || n == 0 {
			return
		}
		hdrBuf = append(hdrBuf, tmp[0])
		if len(hdrBuf) >= 4 && string(hdrBuf[len(hdrBuf)-4:]) == "\r\n\r\n" {
			break
		}
	}
	s.sendSTAT("STMe", 0)
	s.sendSTAT("STMs", 0)

	// Wait if ha-assist voice turn is speaking; otherwise hold playback device
	openDev := func() (*alsaPCM, uint32, error) {
		return openPlaybackAuto(48000)
	}
	var dev *alsaPCM
	var outRate uint32
	closeDev := func() {
		if dev != nil {
			dev.close()
			dev = nil
		}
	}
	defer closeDev()

	writeStereo := func(pcm []int16, srcRate uint32) bool {
		if len(pcm) == 0 {
			return true
		}
		// Pause cleanly while ha-assist is speaking TTS/chime so ALSA never EBUSYs!
		for s.isPausedOrDucked() {
			closeDev()
			s.mu.Lock()
			stillMine := s.streamConn == conn
			s.mu.Unlock()
			if !stillMine {
				return false
			}
			time.Sleep(40 * time.Millisecond)
		}
		if dev == nil {
			var err error
			dev, outRate, err = openDev()
			if err != nil {
				time.Sleep(60 * time.Millisecond)
				return true
			}
		}
		out := pcm
		if srcRate != outRate {
			out = resampleStereo(pcm, srcRate, outRate)
		}
		s.mu.Lock()
		g := s.gain
		if s.onVolume != nil && g > 0 {
			g = 1.0 // unified 1:1 volume with player.volPct (no double attenuation!)
		}
		s.mu.Unlock()
		volGain := float64(atomic.LoadInt32(&s.player.volPct)) / 100.0 * g
		for i := range out {
			v := float64(out[i]) * volGain
			if v > 32767 {
				out[i] = 32767
			} else if v < -32768 {
				out[i] = -32768
			} else {
				out[i] = int16(v)
			}
		}
		if _, err := dev.writeFrames(out); err != nil {
			closeDev()
		}
		return true
	}

	if format == 'f' {
		stream, err := flac.New(conn)
		if err != nil {
			logf("Roon FLAC init err: %v", err)
			s.sendSTAT("STMn", 0)
			return
		}
		defer stream.Close()
		srcRate := stream.Info.SampleRate
		bps := stream.Info.BitsPerSample
		nCh := int(stream.Info.NChannels)
		logf("Roon FLAC stream ready: %dHz %d-bit %dch", srcRate, bps, nCh)
		var totalFrames uint64
		for {
			s.mu.Lock()
			stillMine := s.streamConn == conn
			s.mu.Unlock()
			if !stillMine {
				return
			}
			frame, err := stream.ParseNext()
			if err != nil {
				if err != io.EOF {
					logf("Roon FLAC frame err: %v", err)
				}
				break
			}
			if frame == nil || len(frame.Subframes) == 0 {
				continue
			}
			nf := len(frame.Subframes[0].Samples)
			if nf == 0 {
				continue
			}
			shift := 0
			if bps > 16 {
				shift = int(bps - 16)
			}
			pcm := make([]int16, nf*2)
			lSub := frame.Subframes[0].Samples
			rSub := lSub
			if nCh >= 2 && len(frame.Subframes) >= 2 {
				rSub = frame.Subframes[1].Samples
			}
			for i := 0; i < nf; i++ {
				lv := lSub[i]
				rv := rSub[i]
				if shift > 0 {
					lv >>= shift
					rv >>= shift
				} else if bps == 8 {
					lv <<= 8
					rv <<= 8
				}
				if lv > 32767 {
					lv = 32767
				} else if lv < -32768 {
					lv = -32768
				}
				if rv > 32767 {
					rv = 32767
				} else if rv < -32768 {
					rv = -32768
				}
				pcm[i*2] = int16(lv)
				pcm[i*2+1] = int16(rv)
			}
			totalFrames += uint64(nf)
			s.mu.Lock()
			s.bytesRecv += uint64(nf * nCh * int(bps/8))
			s.elapsedMs = uint32(totalFrames * 1000 / uint64(srcRate))
			s.mu.Unlock()
			if !writeStereo(pcm, srcRate) {
				return
			}
		}
		s.sendSTAT("STMd", 0)
		s.sendSTAT("STMu", 0)
		return
	}

	if format == 'm' {
		dec, err := mp3.NewDecoder(conn)
		if err != nil {
			logf("Roon MP3 decode err: %v", err)
			s.sendSTAT("STMn", 0)
			return
		}
		srcRate := uint32(dec.SampleRate())
		buf := make([]byte, 4096)
		var totalFrames uint64
		for {
			n, err := dec.Read(buf)
			if n >= 4 {
				samples := n / 2
				pcm := make([]int16, samples)
				for i := 0; i < samples; i++ {
					pcm[i] = int16(binary.LittleEndian.Uint16(buf[i*2 : i*2+2]))
				}
				totalFrames += uint64(samples / 2)
				s.mu.Lock()
				s.bytesRecv += uint64(n)
				s.elapsedMs = uint32(totalFrames * 1000 / uint64(srcRate))
				s.mu.Unlock()
				if !writeStereo(pcm, srcRate) {
					return
				}
			}
			if err != nil {
				break
			}
		}
		s.sendSTAT("STMd", 0)
		s.sendSTAT("STMu", 0)
		return
	}

	if format != 'p' {
		logf("Roon unsupported format %q — ignoring to avoid noise", format)
		s.sendSTAT("STMn", 0)
		return
	}

	// Default: raw PCM ('p') — 16-bit / 24-bit / 32-bit stereo/mono
	bytesPerSample := 2
	switch sampleSizeCode {
	case '0':
		bytesPerSample = 1
	case '1':
		bytesPerSample = 2
	case '2':
		bytesPerSample = 3
	case '3':
		bytesPerSample = 4
	}
	frameBytes := bytesPerSample * channels
	chunk := make([]byte, frameBytes*1024)
	carry := 0
	var totalFrames uint64
	for {
		s.mu.Lock()
		stillMine := s.streamConn == conn
		s.mu.Unlock()
		if !stillMine {
			return
		}
		n, err := conn.Read(chunk[carry:])
		total := carry + n
		if total >= frameBytes {
			nf := total / frameBytes
			used := nf * frameBytes
			pcm := make([]int16, nf*2)
			for i := 0; i < nf; i++ {
				for c := 0; c < channels; c++ {
					off := i*frameBytes + c*bytesPerSample
					var val int16
					switch bytesPerSample {
					case 2:
						if bigEndian {
							val = int16(binary.BigEndian.Uint16(chunk[off : off+2]))
						} else {
							val = int16(binary.LittleEndian.Uint16(chunk[off : off+2]))
						}
					case 3:
						if bigEndian {
							val = int16(binary.BigEndian.Uint16(chunk[off : off+2]))
						} else {
							val = int16(binary.LittleEndian.Uint16(chunk[off+1 : off+3]))
						}
					case 4:
						if bigEndian {
							val = int16(binary.BigEndian.Uint16(chunk[off : off+2]))
						} else {
							val = int16(binary.LittleEndian.Uint16(chunk[off+2 : off+4]))
						}
					case 1:
						val = int16(chunk[off]) << 8
					}
					if channels == 1 {
						pcm[i*2] = val
						pcm[i*2+1] = val
					} else if c < 2 {
						pcm[i*2+c] = val
					}
				}
			}
			carry = total - used
			if carry > 0 {
				copy(chunk[:carry], chunk[used:total])
			}
			totalFrames += uint64(nf)
			s.mu.Lock()
			s.bytesRecv += uint64(used)
			s.elapsedMs = uint32(totalFrames * 1000 / uint64(inRate))
			s.mu.Unlock()
			if !writeStereo(pcm, inRate) {
				return
			}
		} else {
			carry = total
		}
		if err != nil {
			break
		}
	}
	s.sendSTAT("STMd", 0)
	s.sendSTAT("STMu", 0)
}

func (s *slimClient) isPausedOrDucked() bool {
	if atomic.LoadInt32(&s.ducked) == 1 || atomic.LoadInt32(&s.player.playing) == 1 {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paused
}

func (s *slimClient) runLoop() {
	for {
		select {
		case <-s.stopCh:
			return
		default:
		}
		srv := s.discoverServer()
		if srv == "" {
			time.Sleep(6 * time.Second)
			continue
		}
		addr := fmt.Sprintf("%s:%d", srv, slimProtoPort)
		conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			time.Sleep(6 * time.Second)
			continue
		}
		s.mu.Lock()
		s.ctrlConn = conn
		s.connected = true
		s.curServer = srv
		s.mu.Unlock()
		logf("Roon(Slimproto) connected to %s as %q", addr, s.name)
		_ = s.sendHELO()
		s.sendSETDName()

		hdr := make([]byte, 2)
		for {
			_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
			if _, err := io.ReadFull(conn, hdr); err != nil {
				break
			}
			ln := int(binary.BigEndian.Uint16(hdr))
			if ln < 4 {
				break
			}
			body := make([]byte, ln)
			if _, err := io.ReadFull(conn, body); err != nil {
				break
			}
			tag := string(body[0:4])
			data := body[4:]
			switch tag {
			case "strm":
				s.handleStrm(srv, data)
			case "audg":
				if len(data) >= 18 {
					oldL := binary.BigEndian.Uint32(data[0:4])
					nl := binary.BigEndian.Uint32(data[10:14])
					g := float64(nl) / 65536.0
					if g < 0 {
						g = 0
					}
					if g > 1.0 {
						g = 1.0
					}
					// Roon Squeezebox encodes its 0..100 slider as 0.5 dB/step (-50 dB..0 dB) in newL (nl/65536),
					// while oldL is a legacy 0..128 Squeezebox curve (e.g. UI 90% -> old=110, UI 38% -> old=30).
					var pct int
					if g > 0 {
						pct = int(math.Round(100.0 + 40.0*math.Log10(g)))
						if pct < 0 {
							pct = 0
						}
						if pct > 100 {
							pct = 100
						}
					}
					s.mu.Lock()
					prevPct := s.lastAudgPct
					s.lastAudgPct = pct
					echoSuppressed := !s.lastPushAt.IsZero() && time.Since(s.lastPushAt) < 2*time.Second && intAbs(pct-s.lastPushPct) <= 2
					pushedPct := s.lastPushPct
					if nl == 0 {
						s.gain = 0 // allow Roon mute/0 without silencing voice assistant
					} else {
						s.gain = 1.0
					}
					cb := s.onVolume
					s.mu.Unlock()
					// Ignore echoed audg right after pushing local volume to Roon, and ignore the very first audg on reconnect (prevPct==0)
					// so we never blast saved 100% unexpectedly; every subsequent Roon slider change syncs mini2 1:1!
					if echoSuppressed {
						if prevPct != pct {
							logf("Roon audg: old=%d new=%.4f ui=%d (echo suppressed, pushed=%d%%)", oldL, g, pct, pushedPct)
						}
					} else if cb != nil && prevPct > 0 && pct >= 5 && pct != prevPct {
						logf("Roon audg: old=%d new=%.4f -> sync mini2 volume=%d%%", oldL, g, pct)
						cb(pct)
					} else if prevPct != pct {
						logf("Roon audg: old=%d new=%.4f ui=%d (init/muted/unchanged, prev=%d)", oldL, g, pct, prevPct)
					}
				}
			case "setd":
				if len(data) >= 1 && data[0] == 0 {
					if len(data) == 1 {
						s.sendSETDName()
					} else {
						nm := strings.TrimRight(string(data[1:]), "\x00")
						if nm != "" {
							s.mu.Lock()
							if s.name != nm {
								s.name = nm
								s.resolvedEntity = ""
								s.entityLookupAt = time.Time{}
							}
							s.mu.Unlock()
							logf("Roon(Slimproto) renamed to %q", nm)
						}
						s.sendSETDName()
					}
				}
			case "vers":
				s.sendSTAT("STMt", 0)
			}
		}

		s.stopStream()
		_ = conn.Close()
		s.mu.Lock()
		s.ctrlConn = nil
		s.connected = false
		s.mu.Unlock()
		logf("Roon(Slimproto) disconnected from %s, retrying...", addr)
		time.Sleep(5 * time.Second)
	}
}
