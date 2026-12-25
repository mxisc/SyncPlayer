package playhistory

import (
	"path/filepath"
	"testing"
	"time"
)

func TestSessionCountsPlaybackButNotPause(t *testing.T) {
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.Local)
	s := New(now)
	s.Sample(now.Add(10*time.Second), true)
	for second := 11; second < 75; second++ {
		s.Sample(now.Add(time.Duration(second)*time.Second), true)
	}
	s.Sample(now.Add(75*time.Second), false)
	r := s.Close(now.Add(5 * time.Minute))
	path := filepath.Join(t.TempDir(), Filename)
	if err := Append(path, r); err != nil {
		t.Fatal(err)
	}
	if s.watched != 65*time.Second {
		t.Fatalf("watched %v, want 65s", s.watched)
	}
	if err := Append(path, New(now.Add(6*time.Minute)).Close(now.Add(7*time.Minute))); err != nil {
		t.Fatal(err)
	}
	rows, err := Read(path)
	if err != nil || len(rows) != 1 || rows[0] != r ||
		r.Duration != "1 分钟" || r.PlaybackEnd != "2026-11-10 09:01" || r.Closed != "2026-11-10 09:05" {
		t.Fatalf("unexpected records: %+v, %v", rows, err)
	}
	short := New(now.Add(8 * time.Minute))
	short.Sample(now.Add(8*time.Minute), true)
	if err := Append(path, short.Close(now.Add(8*time.Minute+time.Second))); err != nil {
		t.Fatal(err)
	}
	rows, err = Read(path)
	if err != nil || len(rows) != 2 || rows[1].Duration != "不足 1 分钟" {
		t.Fatalf("short playback must still be saved: %+v, %v", rows, err)
	}
}
