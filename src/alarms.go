package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const alarmsPath = "/data/opt/alarms.json"

type AlarmItem struct {
	ID            string `json:"id"`
	Label         string `json:"label"`
	Mode          string `json:"mode"` // "once", "daily", "weekdays", "timer"
	Hour          int    `json:"hour"`
	Minute        int    `json:"minute"`
	Date          string `json:"date,omitempty"`            // YYYY-MM-DD for "once"
	FireAt        int64  `json:"fire_at,omitempty"`         // unix seconds for "timer" or "once"
	Enabled       bool   `json:"enabled"`
	LastFiredDate string `json:"last_fired_date,omitempty"` // YYYY-MM-DD to prevent double-fire
	CreatedAt     string `json:"created_at"`
}

type AlarmAddRequest struct {
	Label   string `json:"label"`
	Mode    string `json:"mode"`    // "once", "daily", "weekdays", "timer"
	Time    string `json:"time"`    // "HH:MM"
	Date    string `json:"date"`    // optional "YYYY-MM-DD"
	Seconds int    `json:"seconds"` // for "timer"
}

type AlarmView struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	Mode         string `json:"mode"`
	TimeStr      string `json:"time_str"`
	Enabled      bool   `json:"enabled"`
	NextFireStr  string `json:"next_fire_str"`
	RemainingSec int64  `json:"remaining_sec"`
}

type AlarmManager struct {
	mu      sync.RWMutex
	path    string
	seq     int64
	Items   []AlarmItem `json:"items"`
	onDirty func()
}

func loadAlarmManager(path string) *AlarmManager {
	m := &AlarmManager{path: path, seq: time.Now().Unix() % 100000}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, m)
	}
	return m
}

func (m *AlarmManager) saveLocked() error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.path, b, 0600)
}

func parseHHMM(s string) (int, int, error) {
	s = strings.TrimSpace(strings.ReplaceAll(s, "：", ":"))
	parts := strings.Split(s, ":")
	if len(parts) < 2 {
		return 0, 0, fmt.Errorf("时间格式应为 HH:MM，例如 07:30")
	}
	h, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	min, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || h < 0 || h > 23 || min < 0 || min > 59 {
		return 0, 0, fmt.Errorf("无效的时间: %s", s)
	}
	return h, min, nil
}

func (m *AlarmManager) nextIDLocked() string {
	m.seq++
	return fmt.Sprintf("a%d", m.seq)
}

func (m *AlarmManager) Add(req AlarmAddRequest, now time.Time) (AlarmItem, error) {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		if req.Seconds > 0 {
			mode = "timer"
		} else {
			mode = "once"
		}
	}
	if mode != "once" && mode != "daily" && mode != "weekdays" && mode != "timer" {
		return AlarmItem{}, fmt.Errorf("不支持的模式: %s", mode)
	}
	label := strings.TrimSpace(req.Label)

	m.mu.Lock()
	var item AlarmItem
	switch mode {
	case "timer":
		if req.Seconds <= 0 || req.Seconds > 86400*7 {
			m.mu.Unlock()
			return AlarmItem{}, fmt.Errorf("倒计时秒数须在 1~604800 之间")
		}
		target := now.Add(time.Duration(req.Seconds) * time.Second)
		if label == "" {
			if req.Seconds >= 60 && req.Seconds%60 == 0 {
				label = fmt.Sprintf("%d分钟倒计时", req.Seconds/60)
			} else {
				label = fmt.Sprintf("%d秒倒计时", req.Seconds)
			}
		}
		item = AlarmItem{
			ID:        m.nextIDLocked(),
			Label:     label,
			Mode:      "timer",
			Hour:      target.Hour(),
			Minute:    target.Minute(),
			FireAt:    target.Unix(),
			Enabled:   true,
			CreatedAt: now.Format("2006-01-02 15:04:05"),
		}
	default:
		h, min, err := parseHHMM(req.Time)
		if err != nil {
			m.mu.Unlock()
			return AlarmItem{}, err
		}
		if label == "" {
			label = fmt.Sprintf("%02d:%02d 闹钟", h, min)
		}
		item = AlarmItem{
			ID:        m.nextIDLocked(),
			Label:     label,
			Mode:      mode,
			Hour:      h,
			Minute:    min,
			Enabled:   true,
			CreatedAt: now.Format("2006-01-02 15:04:05"),
		}
		if mode == "once" {
			var target time.Time
			if ds := strings.TrimSpace(req.Date); ds != "" {
				parsed, perr := time.ParseInLocation("2006-01-02", ds, now.Location())
				if perr != nil {
					m.mu.Unlock()
					return AlarmItem{}, fmt.Errorf("日期格式应为 YYYY-MM-DD")
				}
				target = time.Date(parsed.Year(), parsed.Month(), parsed.Day(), h, min, 0, 0, now.Location())
			} else {
				target = time.Date(now.Year(), now.Month(), now.Day(), h, min, 0, 0, now.Location())
				if !target.After(now) {
					target = target.Add(24 * time.Hour)
				}
			}
			item.Date = target.Format("2006-01-02")
			item.FireAt = target.Unix()
		}
	}

	m.Items = append(m.Items, item)
	err := m.saveLocked()
	cb := m.onDirty
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
	return item, err
}

func (m *AlarmManager) Toggle(id string, enabled bool) (AlarmItem, error) {
	m.mu.Lock()
	var found *AlarmItem
	for i := range m.Items {
		if m.Items[i].ID == id {
			m.Items[i].Enabled = enabled
			if enabled && m.Items[i].Mode == "once" {
				now := time.Now()
				t := time.Date(now.Year(), now.Month(), now.Day(), m.Items[i].Hour, m.Items[i].Minute, 0, 0, now.Location())
				if !t.After(now) {
					t = t.Add(24 * time.Hour)
				}
				m.Items[i].Date = t.Format("2006-01-02")
				m.Items[i].FireAt = t.Unix()
			}
			found = &m.Items[i]
			break
		}
	}
	if found == nil {
		m.mu.Unlock()
		return AlarmItem{}, fmt.Errorf("未找到闹钟: %s", id)
	}
	cp := *found
	err := m.saveLocked()
	cb := m.onDirty
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
	return cp, err
}

// Delete removes by exact ID, keyword ("all", "timers", "alarms"), or fuzzy match on label/time.
func (m *AlarmManager) Delete(target string) (int, error) {
	target = strings.TrimSpace(target)
	low := strings.ToLower(target)
	if target == "" {
		return 0, fmt.Errorf("请指定要删除的闹钟或关键词")
	}
	m.mu.Lock()
	removed := 0
	keep := make([]AlarmItem, 0, len(m.Items))
	normTime := strings.ReplaceAll(low, "：", ":")
	for _, it := range m.Items {
		match := false
		tstr := fmt.Sprintf("%02d:%02d", it.Hour, it.Minute)
		switch low {
		case "all", "全部", "所有":
			match = true
		case "timer", "timers", "倒计时":
			match = (it.Mode == "timer")
		case "alarm", "alarms", "闹钟":
			match = (it.Mode != "timer")
		default:
			if it.ID == target ||
				strings.Contains(strings.ToLower(it.Label), low) ||
				strings.Contains(tstr, normTime) ||
				(normTime != "" && strings.TrimLeft(tstr, "0") == strings.TrimLeft(normTime, "0")) {
				match = true
			}
		}
		if match {
			removed++
			continue
		}
		keep = append(keep, it)
	}
	if removed == 0 {
		m.mu.Unlock()
		return 0, fmt.Errorf("未找到匹配的闹钟/倒计时: %s", target)
	}
	m.Items = keep
	err := m.saveLocked()
	cb := m.onDirty
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
	return removed, err
}

func nextFireTime(it AlarmItem, now time.Time) time.Time {
	if !it.Enabled {
		return time.Time{}
	}
	if it.Mode == "timer" || it.Mode == "once" {
		if it.FireAt > 0 {
			return time.Unix(it.FireAt, 0).In(now.Location())
		}
		return time.Time{}
	}
	cand := time.Date(now.Year(), now.Month(), now.Day(), it.Hour, it.Minute, 0, 0, now.Location())
	for d := 0; d < 8; d++ {
		if !cand.After(now) || (it.LastFiredDate == cand.Format("2006-01-02")) {
			cand = cand.Add(24 * time.Hour)
			continue
		}
		if it.Mode == "weekdays" {
			wd := cand.Weekday()
			if wd == time.Saturday || wd == time.Sunday {
				cand = cand.Add(24 * time.Hour)
				continue
			}
		}
		return cand
	}
	return cand
}

func (m *AlarmManager) CheckDue(now time.Time) []AlarmItem {
	m.mu.Lock()
	var due []AlarmItem
	changed := false
	today := now.Format("2006-01-02")
	wd := now.Weekday()
	keep := make([]AlarmItem, 0, len(m.Items))
	for _, it := range m.Items {
		if !it.Enabled {
			keep = append(keep, it)
			continue
		}
		fire := false
		switch it.Mode {
		case "timer":
			if it.FireAt > 0 && now.Unix() >= it.FireAt {
				due = append(due, it)
				changed = true
				continue // remove finished timer
			}
		case "once":
			if it.FireAt > 0 && now.Unix() >= it.FireAt {
				// Ignore wildly stale once-alarms (>30min old) after long power outage
				if now.Unix()-it.FireAt <= 1800 {
					due = append(due, it)
				}
				it.Enabled = false
				changed = true
			}
		case "daily":
			if now.Hour() == it.Hour && now.Minute() == it.Minute && it.LastFiredDate != today {
				fire = true
			}
		case "weekdays":
			if wd != time.Saturday && wd != time.Sunday && now.Hour() == it.Hour && now.Minute() == it.Minute && it.LastFiredDate != today {
				fire = true
			}
		}
		if fire {
			it.LastFiredDate = today
			due = append(due, it)
			changed = true
		}
		keep = append(keep, it)
	}
	if changed {
		m.Items = keep
		_ = m.saveLocked()
	}
	cb := m.onDirty
	m.mu.Unlock()
	if changed && cb != nil {
		cb()
	}
	return due
}

func (m *AlarmManager) ListViews(now time.Time) []AlarmView {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]AlarmView, 0, len(m.Items))
	for _, it := range m.Items {
		v := AlarmView{
			ID:      it.ID,
			Label:   it.Label,
			Mode:    it.Mode,
			TimeStr: fmt.Sprintf("%02d:%02d", it.Hour, it.Minute),
			Enabled: it.Enabled,
		}
		if it.Mode == "timer" {
			v.TimeStr = time.Unix(it.FireAt, 0).In(now.Location()).Format("15:04:05")
		}
		nf := nextFireTime(it, now)
		if !nf.IsZero() {
			v.NextFireStr = nf.Format("01-02 15:04")
			if it.Mode == "timer" {
				v.NextFireStr = nf.Format("15:04:05")
			}
			rem := int64(nf.Sub(now).Seconds())
			if rem < 0 {
				rem = 0
			}
			v.RemainingSec = rem
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Enabled != out[j].Enabled {
			return out[i].Enabled
		}
		return out[i].RemainingSec < out[j].RemainingSec
	})
	return out
}

func (m *AlarmManager) ActiveCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c := 0
	for _, it := range m.Items {
		if it.Enabled {
			c++
		}
	}
	return c
}
