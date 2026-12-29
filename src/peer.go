package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	peerUDPPort    = 8091
	peerTTL        = 55 * time.Second
	claimWaitDur   = 160 * time.Millisecond
	claimWindowMs  = 1800
)

type peerPacket struct {
	Type  string  `json:"t"`             // "hb" or "claim"
	ID    string  `json:"id"`
	Room  string  `json:"room"`
	Name  string  `json:"name"`
	IP    string  `json:"ip"`
	Port  int     `json:"port"`
	Str   float64 `json:"str,omitempty"` // higher = closer speaker (rmsDB - wakeScore*0.15)
	Score float64 `json:"sc,omitempty"`
	DB    float64 `json:"db,omitempty"`
	TsMs  int64   `json:"ts"`
}

type PeerInfo struct {
	ID       string `json:"id"`
	Room     string `json:"room"`
	Name     string `json:"name"`
	IP       string `json:"ip"`
	Port     int    `json:"port"`
	URL      string `json:"url"`
	LastSeen int64  `json:"last_seen"`
}

type peerCoord struct {
	id        string
	room      string
	name      string
	httpPort  int
	enabled   bool
	conn      *net.UDPConn
	mu        sync.Mutex
	peers     map[string]PeerInfo
	claims    []peerPacket
	stopCh    chan struct{}
}

func newPeerCoord(id, room, name string, httpPort int, enabled bool) *peerCoord {
	if id == "" {
		id = "dingdong_mini2"
	}
	if name == "" {
		if room != "" {
			name = room + "叮咚"
		} else {
			name = "叮咚 mini2"
		}
	}
	return &peerCoord{
		id:       id,
		room:     room,
		name:     name,
		httpPort: httpPort,
		enabled:  enabled,
		peers:    make(map[string]PeerInfo),
		stopCh:   make(chan struct{}),
	}
}

func (p *peerCoord) start() {
	addr := &net.UDPAddr{IP: net.IPv4zero, Port: peerUDPPort}
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		logf("Peer UDP :%d listen err: %v (multi-speaker arbitration disabled)", peerUDPPort, err)
		return
	}
	p.conn = conn
	logf("Peer coord listening UDP :%d (id=%s room=%q name=%q arb=%v)", peerUDPPort, p.id, p.room, p.name, p.enabled)

	go func() {
		buf := make([]byte, 1024)
		for {
			n, raddr, err := conn.ReadFromUDP(buf)
			if err != nil {
				select {
				case <-p.stopCh:
					return
				default:
					continue
				}
			}
			var pkt peerPacket
			if json.Unmarshal(buf[:n], &pkt) != nil || pkt.ID == "" || pkt.ID == p.id {
				continue
			}
			ip := pkt.IP
			if ip == "" && raddr != nil {
				ip = raddr.IP.String()
			}
			port := pkt.Port
			if port <= 0 {
				port = 8090
			}
			p.mu.Lock()
			if ip != "" {
				p.peers[pkt.ID] = PeerInfo{
					ID:       pkt.ID,
					Room:     pkt.Room,
					Name:     pkt.Name,
					IP:       ip,
					Port:     port,
					URL:      fmt.Sprintf("http://%s:%d", ip, port),
					LastSeen: time.Now().Unix(),
				}
			}
			if pkt.Type == "claim" {
				p.claims = append(p.claims, pkt)
				cutoff := time.Now().UnixMilli() - 5000
				keep := p.claims[:0]
				for _, c := range p.claims {
					if c.TsMs >= cutoff {
						keep = append(keep, c)
					}
				}
				p.claims = keep
			}
			p.mu.Unlock()
		}
	}()

	go func() {
		p.sendHeartbeat()
		tk := time.NewTicker(15 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-p.stopCh:
				return
			case <-tk.C:
				p.sendHeartbeat()
			}
		}
	}()
}

func (p *peerCoord) close() {
	select {
	case <-p.stopCh:
	default:
		close(p.stopCh)
	}
	if p.conn != nil {
		_ = p.conn.Close()
	}
}

func (p *peerCoord) sendPacket(pkt peerPacket) {
	if p.conn == nil {
		return
	}
	pkt.ID = p.id
	pkt.Room = p.room
	pkt.Name = p.name
	pkt.IP = localWLANIP()
	pkt.Port = p.httpPort
	b, err := json.Marshal(pkt)
	if err != nil {
		return
	}
	// Send to subnet broadcast + global broadcast + all known peer unicast IPs
	targets := map[string]bool{"255.255.255.255": true}
	if ip := net.ParseIP(pkt.IP).To4(); ip != nil {
		targets[fmt.Sprintf("%d.%d.%d.255", ip[0], ip[1], ip[2])] = true
	}
	p.mu.Lock()
	for _, peer := range p.peers {
		if peer.IP != "" {
			targets[peer.IP] = true
		}
	}
	p.mu.Unlock()
	for host := range targets {
		dst := net.ParseIP(host)
		if dst == nil {
			continue
		}
		_, _ = p.conn.WriteToUDP(b, &net.UDPAddr{IP: dst, Port: peerUDPPort})
	}
}

func (p *peerCoord) sendHeartbeat() {
	p.sendPacket(peerPacket{Type: "hb", TsMs: time.Now().UnixMilli()})
}

func (p *peerCoord) listPeers() []PeerInfo {
	cutoff := time.Now().Add(-peerTTL).Unix()
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]PeerInfo, 0, len(p.peers))
	for k, v := range p.peers {
		if v.LastSeen < cutoff {
			delete(p.peers, k)
			continue
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func computeWakeStrength(rmsDB, wakeScore float64) float64 {
	return math.Round((rmsDB-wakeScore*0.15)*100) / 100
}

// claimWake broadcasts a wake claim and waits briefly to let the closest (loudest) speaker win.
// Returns (win=true, winnerDesc).
func (p *peerCoord) claimWake(rmsDB, wakeScore float64) (bool, string) {
	if !p.enabled || p.conn == nil || len(p.listPeers()) == 0 {
		return true, "solo"
	}
	nowMs := time.Now().UnixMilli()
	myStr := computeWakeStrength(rmsDB, wakeScore)
	pkt := peerPacket{
		Type:  "claim",
		Str:   myStr,
		Score: wakeScore,
		DB:    rmsDB,
		TsMs:  nowMs,
	}
	p.sendPacket(pkt)
	time.Sleep(25 * time.Millisecond)
	p.sendPacket(pkt)
	time.Sleep(claimWaitDur - 25*time.Millisecond)

	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.claims {
		if abs64(c.TsMs-nowMs) > claimWindowMs {
			continue
		}
		// Peer wins if strictly stronger, or exact tie with smaller device ID
		if c.Str > myStr+0.05 || (math.Abs(c.Str-myStr) <= 0.05 && c.ID < p.id) {
			who := c.Name
			if who == "" {
				who = c.ID
			}
			return false, fmt.Sprintf("%s(my=%.2f vs peer=%.2f, db=%.1f vs %.1f)", who, myStr, c.Str, rmsDB, c.DB)
		}
	}
	return true, fmt.Sprintf("won(str=%.2f db=%.1f sc=%.2f)", myStr, rmsDB, wakeScore)
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// broadcastSpeak sends /speak to every discovered peer asynchronously.
func (p *peerCoord) broadcastSpeak(text string) int {
	peers := p.listPeers()
	if strings.TrimSpace(text) == "" || len(peers) == 0 {
		return 0
	}
	cli := &http.Client{Timeout: 4 * time.Second}
	body, _ := json.Marshal(map[string]string{"text": text})
	for _, peer := range peers {
		go func(u string) {
			resp, err := cli.Post(u+"/speak", "application/json", bytes.NewReader(body))
			if err == nil {
				_ = resp.Body.Close()
			}
		}(peer.URL)
	}
	return len(peers)
}

// broadcastAudio sends a raw 16kHz WAV voice broadcast to every discovered peer asynchronously.
func (p *peerCoord) broadcastAudio(wav []byte, from string) int {
	peers := p.listPeers()
	if len(wav) <= 44 || len(peers) == 0 {
		return 0
	}
	cli := &http.Client{Timeout: 8 * time.Second}
	q := url.QueryEscape(from)
	for _, peer := range peers {
		go func(info PeerInfo) {
			req, err := http.NewRequest("POST", info.URL+"/intercom?from="+q, bytes.NewReader(wav))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "audio/wav")
			resp, err := cli.Do(req)
			if err != nil {
				logf("Broadcast audio -> %s (%s) err: %v", info.Name, info.IP, err)
				return
			}
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				logf("Broadcast audio -> %s (%s) OK (%d bytes)", info.Name, info.IP, len(wav))
			} else {
				logf("Broadcast audio -> %s (%s) HTTP %d", info.Name, info.IP, resp.StatusCode)
			}
		}(peer)
	}
	return len(peers)
}
