package subtitles

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var assAlignOverrideRe = regexp.MustCompile(`\{\\an[1-9]\}`)

// ExternalPathForMedia returns the expected same-named .srt path next to mediaPath.
func ExternalPathForMedia(mediaPath string) string {
	if mediaPath == "" {
		return ""
	}
	return strings.TrimSuffix(mediaPath, filepath.Ext(mediaPath)) + ".srt"
}

// TranslatedSRTPathForMedia returns the expected .zh.srt path next to mediaPath.
func TranslatedSRTPathForMedia(mediaPath string) string {
	if mediaPath == "" {
		return ""
	}
	return strings.TrimSuffix(mediaPath, filepath.Ext(mediaPath)) + ".zh.srt"
}

func formatSRTTime(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	h := ms / 3600000
	m := (ms / 60000) % 60
	s := (ms / 1000) % 60
	rem := ms % 1000
	return fmt.Sprintf("%02d:%02d:%02d,%03d", h, m, s, rem)
}

// FormatSRT formats subtitle cues into standard UTF-8 SRT text.
func FormatSRT(cues []Cue, bilingual bool) string {
	if len(cues) == 0 {
		return ""
	}
	ordered := cloneCues(cues)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].StartMS != ordered[j].StartMS {
			return ordered[i].StartMS < ordered[j].StartMS
		}
		return ordered[i].EndMS < ordered[j].EndMS
	})
	var b strings.Builder
	index := 0
	for _, c := range ordered {
		if c.EndMS <= c.StartMS {
			continue
		}
		orig := strings.TrimSpace(c.Original)
		tr := strings.TrimSpace(c.Translation)
		var text string
		switch {
		case bilingual && orig != "" && tr != "" && orig != tr:
			text = orig + "\n" + tr
		case tr != "":
			text = tr
		case orig != "":
			text = orig
		default:
			continue
		}
		index++
		fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", index, formatSRTTime(c.StartMS), formatSRTTime(c.EndMS), text)
	}
	return b.String()
}

// WriteSRT atomically writes cues as an SRT file at outPath.
func WriteSRT(outPath string, cues []Cue, bilingual bool) error {
	content := FormatSRT(cues, bilingual)
	if content == "" {
		return errors.New("没有可导出的字幕内容")
	}
	tmpPath := outPath + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(content), 0644); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// ParseSRT parses standard UTF-8 SRT subtitle content into time-ordered cues.
func ParseSRT(data []byte) ([]Cue, error) {
	text := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")

	lines := strings.Split(text, "\n")
	var blocks [][]string
	var cur []string
	flush := func() {
		if len(cur) > 0 {
			blocks = append(blocks, cur)
			cur = nil
		}
	}
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		if _, _, isTime := parseSRTTimestampLine(line); isTime && len(cur) > 0 {
			// If a timestamp line appears in a block that already has a timestamp, split cleanly.
			hasTime := false
			for _, prev := range cur {
				if _, _, ok := parseSRTTimestampLine(prev); ok {
					hasTime = true
					break
				}
			}
			if hasTime {
				var carried []string
				last := cur[len(cur)-1]
				if _, err := strconv.Atoi(strings.TrimSpace(last)); err == nil {
					carried = append(carried, last)
					cur = cur[:len(cur)-1]
				}
				flush()
				cur = append(cur, carried...)
			}
		}
		cur = append(cur, line)
	}
	flush()

	cues := make([]Cue, 0, len(blocks))
	for _, blockLines := range blocks {
		timeIdx := -1
		var startMS, endMS int64
		for i, line := range blockLines {
			if s, e, ok := parseSRTTimestampLine(line); ok {
				timeIdx = i
				startMS = s
				endMS = e
				break
			}
		}
		if timeIdx < 0 || endMS <= startMS {
			continue
		}
		bodyLines := make([]string, 0, len(blockLines)-timeIdx-1)
		for _, line := range blockLines[timeIdx+1:] {
			cleaned := assAlignOverrideRe.ReplaceAllString(line, "")
			cleaned = strings.TrimRight(cleaned, " \t")
			bodyLines = append(bodyLines, cleaned)
		}
		body := strings.TrimSpace(strings.Join(bodyLines, "\n"))
		if body == "" {
			continue
		}
		cues = append(cues, Cue{StartMS: startMS, EndMS: endMS, Original: body})
	}
	if len(cues) == 0 {
		return nil, errors.New("字幕文件没有有效内容")
	}
	sort.SliceStable(cues, func(i, j int) bool {
		if cues[i].StartMS != cues[j].StartMS {
			return cues[i].StartMS < cues[j].StartMS
		}
		return cues[i].EndMS < cues[j].EndMS
	})
	return cues, nil
}

func parseSRTTimestampLine(line string) (int64, int64, bool) {
	idx := strings.Index(line, "-->")
	if idx < 0 {
		return 0, 0, false
	}
	left := strings.TrimSpace(line[:idx])
	right := strings.TrimSpace(line[idx+3:])
	// Ignore optional trailing position/styling metadata after end timestamp.
	if fields := strings.Fields(right); len(fields) > 0 {
		right = fields[0]
	}
	startMS, ok1 := parseSRTTime(left)
	endMS, ok2 := parseSRTTime(right)
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	return startMS, endMS, true
}

func parseSRTTime(raw string) (int64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	dotIdx := strings.IndexAny(raw, ",.")
	if dotIdx < 0 {
		return 0, false
	}
	hms := raw[:dotIdx]
	msPart := raw[dotIdx+1:]
	if len(msPart) == 0 || len(msPart) > 3 {
		return 0, false
	}
	for len(msPart) < 3 {
		msPart += "0"
	}
	ms, err := strconv.ParseInt(msPart, 10, 64)
	if err != nil || ms < 0 {
		return 0, false
	}
	parts := strings.Split(hms, ":")
	if len(parts) != 3 {
		return 0, false
	}
	h, err1 := strconv.ParseInt(parts[0], 10, 64)
	m, err2 := strconv.ParseInt(parts[1], 10, 64)
	s, err3 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || h < 0 || m < 0 || m >= 60 || s < 0 || s >= 60 {
		return 0, false
	}
	return ((h*3600 + m*60 + s) * 1000) + ms, true
}
