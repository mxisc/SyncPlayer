package subtitles

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"syncplayer/internal/diagnostics"
)

type recognitionEvent struct {
	Type          string
	Message       string
	Code          string
	StartMS       int64
	EndMS         int64
	Cues          []Cue
	InputSeconds  float64
	SpeechSeconds float64
	RMS           float64
	LowSpeech     bool
}

func checkNativeRuntime(root string) error {
	for _, p := range []string{"runtime/ffmpeg/ffmpeg.exe", "runtime/whisper/whisper-cli.exe"} {
		if _, err := os.Stat(filepath.Join(root, p)); err != nil {
			return errors.New("本地识别组件缺失，请使用完整发布包")
		}
	}
	if !modelInstalled(root) {
		return errors.New("尚未下载语音模型，请在「字幕翻译」中点击「下载语音模型」")
	}
	return nil
}
func nativeCommand(ctx context.Context, path string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd
}
func waveDuration(data []byte) (int64, error) {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return 0, errors.New("invalid wav")
	}
	rate := uint32(0)
	for i := 12; i+8 <= len(data); {
		n := int(binary.LittleEndian.Uint32(data[i+4 : i+8]))
		kind := string(data[i : i+4])
		i += 8
		if kind == "fmt " && n >= 16 && i+16 <= len(data) {
			rate = binary.LittleEndian.Uint32(data[i+8 : i+12])
		}
		if kind == "data" && rate > 0 {
			available := len(data) - i
			if n > available {
				n = available
			}
			return int64(n) * 1000 / int64(rate), nil
		}
		if n < 0 || n > len(data)-i {
			break
		}
		i += n + (n & 1)
	}
	return 0, errors.New("missing wav samples")
}

func waveDurationFile(path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	fileSize := info.Size()
	var hdr [12]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return 0, errors.New("invalid wav")
	}
	if string(hdr[:4]) != "RIFF" || string(hdr[8:12]) != "WAVE" {
		return 0, errors.New("invalid wav")
	}
	var byteRate uint32
	for {
		var chunkHdr [8]byte
		if _, err := io.ReadFull(f, chunkHdr[:]); err != nil {
			break
		}
		kind := string(chunkHdr[:4])
		n := int64(binary.LittleEndian.Uint32(chunkHdr[4:8]))
		if kind == "fmt " && n >= 16 {
			var fmtBuf [16]byte
			if _, err := io.ReadFull(f, fmtBuf[:]); err != nil {
				return 0, err
			}
			byteRate = binary.LittleEndian.Uint32(fmtBuf[8:12])
			rem := n - 16 + (n & 1)
			if rem > 0 {
				if _, err := f.Seek(rem, io.SeekCurrent); err != nil {
					return 0, err
				}
			}
			continue
		}
		if kind == "data" && byteRate > 0 {
			curPos, err := f.Seek(0, io.SeekCurrent)
			if err != nil {
				return 0, err
			}
			available := fileSize - curPos
			if available < 0 {
				available = 0
			}
			if n > 0 && n < available {
				available = n
			}
			return available * 1000 / int64(byteRate), nil
		}
		if n < 0 {
			break
		}
		if _, err := f.Seek(n+(n&1), io.SeekCurrent); err != nil {
			break
		}
	}
	return 0, errors.New("missing wav samples")
}

func parseWhisperProgress(line string) (int, bool) {
	idx := strings.Index(line, "progress =")
	if idx < 0 {
		return 0, false
	}
	rest := strings.TrimSpace(line[idx+len("progress ="):])
	pctIdx := strings.IndexByte(rest, '%')
	if pctIdx <= 0 {
		return 0, false
	}
	pct, err := strconv.Atoi(strings.TrimSpace(rest[:pctIdx]))
	if err != nil {
		return 0, false
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return pct, true
}

func parseFFmpegOutTimeMS(line string) (int64, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "out_time_us=") {
		return 0, false
	}
	raw := strings.TrimSpace(strings.TrimPrefix(trimmed, "out_time_us="))
	if raw == "" || strings.EqualFold(raw, "N/A") {
		return 0, false
	}
	us, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || us < 0 {
		return 0, false
	}
	return us / 1000, true
}

func probeAudioDurationMS(parent context.Context, root, path string) int64 {
	ffprobe := filepath.Join(root, "runtime", "ffmpeg", "ffprobe.exe")
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	cmd := nativeCommand(ctx, ffprobe, "-v", "error", "-show_entries", "format=duration", "-of", "default=noprint_wrappers=1:nokey=1", path)
	out, err := cmd.Output()
	if err != nil {
		return 0
	}
	sec, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil || sec <= 0 {
		return 0
	}
	return int64(sec * 1000)
}

type whisperText struct {
	Text    string `json:"text"`
	Offsets struct {
		From int64 `json:"from"`
		To   int64 `json:"to"`
	} `json:"offsets"`
}

// Divide before translation so each phrase keeps its own audio timestamps.
func timedPhrases(cue Cue, tokens []whisperText, offset int64) []Cue {
	var joined strings.Builder
	var out []Cue
	start, last, pos := cue.StartMS, cue.StartMS, 0
	flush := func(end int64) {
		if text := strings.TrimSpace(joined.String()[pos:]); text != "" && end > start {
			out = append(out, Cue{StartMS: start, EndMS: end, Original: text})
			pos = joined.Len()
		}
	}
	for _, tok := range tokens {
		// Skip Whisper control tokens. Validate the reconstructed text below.
		if strings.HasPrefix(tok.Text, "[_") || strings.HasPrefix(tok.Text, "<|") {
			continue
		}
		from := offset + tok.Offsets.From
		to := min(cue.EndMS, offset+tok.Offsets.To)
		word := strings.TrimSpace(tok.Text)
		if word != "" && from >= start && to > from {
			prev := strings.TrimSpace(joined.String()[pos:])
			first, _ := utf8.DecodeRuneInString(word)
			end, _ := utf8.DecodeLastRuneInString(prev)
			cjk := unicode.In(first, unicode.Han, unicode.Hiragana, unicode.Katakana)
			boundary := cjk || strings.HasPrefix(tok.Text, " ")
			limit := 36
			if cjk {
				limit = 16
			}
			pause := from-last >= 600
			sentence := strings.ContainsRune(".!?。！？", end)
			long := to-start > 5000 || utf8.RuneCountInString(prev+tok.Text) > limit
			if prev == "" {
				start = from
			} else if (boundary || pause) && !unicode.IsPunct(first) && (pause || (from-start >= 1000 && (sentence || long))) {
				flush(min(last, from))
				start = from
			}
			last = max(last, to)
		}
		joined.WriteString(tok.Text)
	}
	if strings.TrimSpace(joined.String()) != cue.Original || last <= start {
		return []Cue{cue}
	}
	flush(last)
	return out
}

func parseRecognition(data []byte, offset, end int64) ([]Cue, error) {
	var result struct {
		Transcription []struct {
			whisperText
			Tokens []whisperText `json:"tokens"`
		} `json:"transcription"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	cues := []Cue{}
	for _, part := range result.Transcription {
		text := strings.TrimSpace(part.Text)
		from, to := offset+part.Offsets.From, offset+part.Offsets.To
		if to > end {
			to = end
		}
		if from < offset {
			from = offset
		}
		if text != "" && to > from {
			cues = append(cues, timedPhrases(Cue{StartMS: from, EndMS: to, Original: text}, part.Tokens, offset)...)
		}
	}
	return cues, nil
}

// The CUDA and CPU builds share one model, but each loads its own matching DLLs.
func runWhisper(ctx context.Context, root string, args []string, run func(string, []string) error) error {
	dir := filepath.Join(root, "runtime", "whisper")
	gpu := filepath.Join(dir, "cuda", "whisper-cli.exe")
	if _, err := os.Stat(gpu); err == nil {
		if err := run(gpu, args); err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		diagnostics.Event("subtitle.recognition.cuda_fallback", nil)
	}
	return run(filepath.Join(dir, "whisper-cli.exe"), append(args, "-ng"))
}

func recognizeChunk(parent context.Context, root, path, language string, start int64, lowSpeech bool) (recognitionEvent, error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "syncplayer-asr-")
	if err != nil {
		return recognitionEvent{}, err
	}
	defer os.RemoveAll(dir)
	wav := filepath.Join(dir, "audio.wav")
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-ss", fmt.Sprintf("%.3f", float64(start)/1000), "-i", path, "-t", "30", "-vn", "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le"}
	if lowSpeech {
		args = append(args, "-af", "dynaudnorm=f=500:g=31:p=0.95:m=8")
	}
	args = append(args, wav)
	cmd := nativeCommand(ctx, filepath.Join(root, "runtime/ffmpeg/ffmpeg.exe"), args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err = cmd.Run(); err != nil {
		msg := strings.ToLower(stderr.String())
		if strings.Contains(msg, "does not contain any stream") || strings.Contains(msg, "output file #0 does not contain any stream") || strings.Contains(msg, "matches no streams") {
			return recognitionEvent{Type: "error", Code: "no_audio"}, nil
		}
		return recognitionEvent{}, err
	}
	data, err := os.ReadFile(wav)
	if err != nil {
		return recognitionEvent{}, err
	}
	duration, err := waveDuration(data)
	if err != nil {
		return recognitionEvent{}, err
	}
	if duration < 100 {
		return recognitionEvent{Type: "done"}, nil
	}
	if language == "" {
		language = "auto"
	}
	args = []string{"-m", filepath.Join(root, "runtime/models/ggml-small.bin"), "-f", wav, "-l", language, "-t", "4", "-ojf", "-bs", "3"}
	if lowSpeech {
		args = append(args, "-nth", "0.8")
	}
	var cues []Cue
	err = runWhisper(ctx, root, args, func(exe string, flags []string) error {
		// Keep a failed CUDA attempt's output separate from the CPU retry.
		output := filepath.Join(dir, filepath.Base(filepath.Dir(exe)))
		var log bytes.Buffer
		cmd := nativeCommand(ctx, exe, append(flags, "-of", output)...)
		cmd.Stderr = &log
		if err := cmd.Run(); err != nil {
			return err
		}
		result, err := os.ReadFile(output + ".json")
		if err != nil {
			return err
		}
		cues, err = parseRecognition(result, start, start+duration)
		if err == nil {
			cuda := bytes.Contains(log.Bytes(), []byte("whisper_backend_init_gpu: using CUDA")) &&
				!bytes.Contains(log.Bytes(), []byte("failed to initialize CUDA"))
			diagnostics.Event("subtitle.recognition.backend", map[string]any{"cuda": cuda})
		}
		return err
	})
	if err != nil {
		return recognitionEvent{}, err
	}
	return recognitionEvent{Type: "chunk", StartMS: start, EndMS: start + duration, Cues: cues, InputSeconds: float64(duration) / 1000, LowSpeech: lowSpeech}, nil
}

func scanLinesOrCR(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func recognizeFull(parent context.Context, root, path, language string, lowSpeech bool, totalDurMS int64, onStage func(stage string, pct int, processedMS int64)) (recognitionEvent, error) {
	dir, err := os.MkdirTemp("", "syncplayer-asr-full-")
	if err != nil {
		return recognitionEvent{}, err
	}
	defer os.RemoveAll(dir)

	if onStage != nil {
		onStage("extract", 0, 0)
	}
	wav := filepath.Join(dir, "audio.wav")
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-progress", "pipe:1", "-stats_period", "0.5", "-i", path, "-vn", "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le"}
	if lowSpeech {
		args = append(args, "-af", "dynaudnorm=f=500:g=31:p=0.95:m=8")
	}
	args = append(args, wav)
	cmd := nativeCommand(parent, filepath.Join(root, "runtime/ffmpeg/ffmpeg.exe"), args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return recognitionEvent{}, err
	}
	if err = cmd.Start(); err != nil {
		return recognitionEvent{}, err
	}
	lastExtractPct := 0
	extScanner := bufio.NewScanner(stdout)
	for extScanner.Scan() {
		if ms, ok := parseFFmpegOutTimeMS(extScanner.Text()); ok && totalDurMS > 0 {
			pct := int(ms * 100 / totalDurMS)
			if pct < 0 {
				pct = 0
			}
			if pct > 99 {
				pct = 99
			}
			if pct > lastExtractPct {
				lastExtractPct = pct
				if onStage != nil {
					onStage("extract", pct, ms)
				}
			}
		}
	}
	if err = cmd.Wait(); err != nil {
		if parent.Err() != nil {
			return recognitionEvent{}, parent.Err()
		}
		msg := strings.ToLower(stderr.String())
		if strings.Contains(msg, "does not contain any stream") || strings.Contains(msg, "output file #0 does not contain any stream") || strings.Contains(msg, "matches no streams") {
			return recognitionEvent{Type: "error", Code: "no_audio"}, nil
		}
		return recognitionEvent{}, err
	}

	duration, err := waveDurationFile(wav)
	if err != nil {
		return recognitionEvent{}, err
	}
	if duration < 100 {
		return recognitionEvent{Type: "done"}, nil
	}
	if onStage != nil {
		onStage("extract", 100, duration)
		onStage("recognize", 0, 0)
	}
	if language == "" {
		language = "auto"
	}
	wArgs := []string{"-m", filepath.Join(root, "runtime/models/ggml-small.bin"), "-f", wav, "-l", language, "-t", "4", "-ojf", "-bs", "3", "-pp"}
	if lowSpeech {
		wArgs = append(wArgs, "-nth", "0.8")
	}
	var cues []Cue
	err = runWhisper(parent, root, wArgs, func(exe string, flags []string) error {
		output := filepath.Join(dir, filepath.Base(filepath.Dir(exe)))
		cmd := nativeCommand(parent, exe, append(flags, "-of", output)...)
		pipe, err := cmd.StderrPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return err
		}
		cuda := false
		cudaFailed := false
		lastPct := 0
		scanner := bufio.NewScanner(pipe)
		scanner.Split(scanLinesOrCR)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.Contains(line, "whisper_backend_init_gpu: using CUDA") {
				cuda = true
			}
			if strings.Contains(line, "failed to initialize CUDA") {
				cudaFailed = true
			}
			if pct, ok := parseWhisperProgress(line); ok && pct > lastPct {
				lastPct = pct
				if onStage != nil {
					onStage("recognize", pct, duration*int64(pct)/100)
				}
			}
		}
		if err := cmd.Wait(); err != nil {
			return err
		}
		result, err := os.ReadFile(output + ".json")
		if err != nil {
			return err
		}
		cues, err = parseRecognition(result, 0, duration)
		if err == nil {
			diagnostics.Event("subtitle.recognition.backend", map[string]any{"cuda": cuda && !cudaFailed, "mode": "full"})
		}
		return err
	})
	if err != nil {
		return recognitionEvent{}, err
	}
	return recognitionEvent{Type: "chunk", StartMS: 0, EndMS: duration, Cues: cues, InputSeconds: float64(duration) / 1000, LowSpeech: lowSpeech}, nil
}
