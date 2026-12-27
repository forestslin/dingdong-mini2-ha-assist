package main

import (
	"path/filepath"
	"testing"
	"time"
)

func TestAlarmManagerLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alarms.json")
	m := loadAlarmManager(path)
	now := time.Date(2026, 12, 27, 20, 0, 0, 0, time.FixedZone("CST", 8*3600))

	// Add 10s timer
	tm, err := m.Add(AlarmAddRequest{Label: "关火", Mode: "timer", Seconds: 10}, now)
	if err != nil {
		t.Fatalf("add timer: %v", err)
	}
	// Add daily 07:30 alarm
	da, err := m.Add(AlarmAddRequest{Label: "起床", Mode: "daily", Time: "07:30"}, now)
	if err != nil {
		t.Fatalf("add daily: %v", err)
	}
	// Add once 20:05 alarm
	oa, err := m.Add(AlarmAddRequest{Label: "吃药", Mode: "once", Time: "20:05"}, now)
	if err != nil {
		t.Fatalf("add once: %v", err)
	}

	// Reload from disk
	m2 := loadAlarmManager(path)
	if len(m2.Items) != 3 {
		t.Fatalf("expected 3 items after reload, got %d", len(m2.Items))
	}

	// Before due: none fire
	if due := m2.CheckDue(now.Add(5 * time.Second)); len(due) != 0 {
		t.Fatalf("expected 0 due, got %v", due)
	}
	// Timer fires at +10s and auto-removes
	due := m2.CheckDue(now.Add(10 * time.Second))
	if len(due) != 1 || due[0].ID != tm.ID {
		t.Fatalf("expected timer %s to fire, got %+v", tm.ID, due)
	}
	if len(m2.Items) != 2 {
		t.Fatalf("expected timer auto-removed, got %d items", len(m2.Items))
	}

	// Once fires at 20:05 and disables itself
	due = m2.CheckDue(now.Add(5 * time.Minute))
	if len(due) != 1 || due[0].ID != oa.ID {
		t.Fatalf("expected once %s to fire, got %+v", oa.ID, due)
	}
	if m2.ActiveCount() != 1 {
		t.Fatalf("expected 1 active (daily), got %d", m2.ActiveCount())
	}

	// Daily fires next morning 07:30 and does NOT double-fire in same minute
	nextMorning := time.Date(2026, 12, 28, 7, 30, 5, 0, now.Location())
	due = m2.CheckDue(nextMorning)
	if len(due) != 1 || due[0].ID != da.ID {
		t.Fatalf("expected daily %s to fire, got %+v", da.ID, due)
	}
	if due2 := m2.CheckDue(nextMorning.Add(10 * time.Second)); len(due2) != 0 {
		t.Fatalf("daily double-fired!")
	}

	// Fuzzy delete by label
	rem, err := m2.Delete("起床")
	if err != nil || rem != 1 {
		t.Fatalf("fuzzy delete failed: rem=%d err=%v", rem, err)
	}
}
