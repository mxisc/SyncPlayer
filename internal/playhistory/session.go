package playhistory

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const minuteLayout = "2006-01-02 15:04"
const Filename = "playback-history.jsonl"
const zeroDuration = "0 分钟"

type Record struct {
	ID          string `json:"id"`
	Opened      string `json:"opened"`
	PlaybackEnd string `json:"playback_end"`
	Closed      string `json:"closed"`
	Duration    string `json:"duration"`
}

type Session struct {
	id                           string
	opened, sampled, playbackEnd time.Time
	playing                      bool
	watched                      time.Duration
}

func New(now time.Time) *Session {
	return &Session{id: fmt.Sprintf("%s-%d", now.Format("20060102-150405.000000000"), os.Getpid()), opened: now, sampled: now}
}

func (s *Session) Sample(now time.Time, playing bool) {
	elapsed := now.Sub(s.sampled)
	if s.playing && elapsed > 0 && elapsed <= 3*time.Second {
		s.watched += elapsed
		s.playbackEnd = now
	}
	s.playing, s.sampled = playing, now
}

func (s *Session) Record() Record {
	duration := fmt.Sprintf("%d 分钟", s.watched/time.Minute)
	if s.watched > 0 && s.watched < time.Minute {
		duration = "不足 1 分钟"
	}
	r := Record{ID: s.id, Opened: s.opened.Format(minuteLayout), Duration: duration}
	if !s.playbackEnd.IsZero() {
		r.PlaybackEnd = s.playbackEnd.Format(minuteLayout)
	}
	return r
}

func (s *Session) Close(now time.Time) Record {
	s.Sample(now, false)
	r := s.Record()
	r.Closed = now.Format(minuteLayout)
	return r
}

func Append(path string, r Record) error {
	if r.Duration == zeroDuration {
		return nil
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(append(line, '\n'))
	return errors.Join(writeErr, f.Sync(), f.Close())
}

func Read(path string) ([]Record, error) {
	rows := []Record{}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return rows, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var r Record
		if json.Unmarshal(scanner.Bytes(), &r) == nil && r.ID != "" && r.Duration != zeroDuration {
			rows = append(rows, r)
		}
	}
	return rows, scanner.Err()
}

var legacyName = regexp.MustCompile(`^\d{8}-\d{6}\.\d{9}-\d+\.txt$`)

// Consolidate previous per-session files after the combined entry is saved.
func ImportLegacy(path string) error {
	dir := filepath.Join(filepath.Dir(path), "playback-history")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	rows, err := Read(path)
	if err != nil {
		return err
	}
	seen := make(map[string]bool, len(rows))
	for _, r := range rows {
		seen[r.ID] = true
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !legacyName.MatchString(e.Name()) {
			continue
		}
		src := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		var r Record
		n := 0
		for _, line := range strings.Split(string(data), "\n") {
			key, value, ok := strings.Cut(strings.TrimSpace(line), "：")
			if !ok {
				continue
			}
			if value == "—" {
				value = ""
			}
			switch key {
			case "打开播放器":
				r.Opened = value
			case "累计播放":
				r.Duration = value
			case "最后播放到":
				r.PlaybackEnd = value
			case "关闭播放器":
				r.Closed = value
			default:
				continue
			}
			n++
		}
		if n != 4 || r.Opened == "" || r.Duration == "" || r.Duration == zeroDuration {
			continue
		}
		r.ID = strings.TrimSuffix(e.Name(), ".txt")
		if !seen[r.ID] {
			if err := Append(path, r); err != nil {
				return err
			}
		}
		if err := os.Remove(src); err != nil {
			return err
		}
	}
	return nil
}
