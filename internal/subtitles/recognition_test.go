package subtitles

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestWhisperBackendSelection(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		installed, fail, cancel bool
		want                    []string
	}{
		{"cuda", true, false, false, []string{"cuda"}},
		{"missing", false, false, false, []string{"cpu"}},
		{"fallback", true, true, false, []string{"cuda", "cpu"}},
		{"cancelled", true, true, true, []string{"cuda"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "runtime", "whisper")
			gpu := filepath.Join(dir, "cuda", "whisper-cli.exe")
			if tc.installed {
				if err := os.MkdirAll(filepath.Dir(gpu), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(gpu, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			args := []string{"-m", filepath.Join(root, "runtime", "models", "ggml-small.bin"), "-l", "auto"}
			var calls []string
			err := runWhisper(ctx, root, args, func(exe string, flags []string) error {
				if exe == gpu {
					calls = append(calls, "cuda")
					if !slices.Equal(flags, args) {
						t.Fatal(flags)
					}
					if tc.cancel {
						cancel()
					}
					if tc.fail {
						return errors.New("GPU unavailable")
					}
				} else {
					calls = append(calls, "cpu")
					if exe != filepath.Join(dir, "whisper-cli.exe") || !slices.Equal(flags, append(args, "-ng")) {
						t.Fatal(exe, flags)
					}
				}
				return nil
			})
			if !slices.Equal(calls, tc.want) || err != ctx.Err() {
				t.Fatal(calls, err)
			}
		})
	}
}

func TestNativeRecognitionTiming(t *testing.T) {
	cues, err := parseRecognition([]byte(`{"transcription":[{"text":" 日本語 ","offsets":{"from":250,"to":1200}},{"text":"tail","offsets":{"from":1800,"to":4000}}]}`), 85000, 88000)
	if err != nil || len(cues) != 2 || cues[0].StartMS != 85250 || cues[0].EndMS != 86200 || cues[1].EndMS != 88000 {
		t.Fatalf("timing: %+v %v", cues, err)
	}
}

func TestWhisperPhraseTiming(t *testing.T) {
	data := []byte(`{"transcription":[{"text":" Hello there. Next sentence","offsets":{"from":0,"to":12000},
	"tokens":[{"text":"[_BEG_]"},{"text":" Hello","offsets":{"from":200,"to":1000}},
	{"text":" there","offsets":{"from":1000,"to":2100}},{"text":".","offsets":{"from":2100,"to":2200}},
	{"text":" Next","offsets":{"from":6800,"to":7500}},
	{"text":" sentence","offsets":{"from":7500,"to":9000}},{"text":"[_TT_450]"}]}]}`)
	got, err := parseRecognition(data, 29000, 37500)
	want := []Cue{{StartMS: 29200, EndMS: 31200, Original: "Hello there."}, {StartMS: 35800, EndMS: 37500, Original: "Next sentence"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestWhisperCJKTiming(t *testing.T) {
	data := []byte(`{"transcription":[{"text":"第一句。第二句","offsets":{"from":0,"to":7500},"tokens":[
	{"text":"第一句","offsets":{"from":0,"to":2300}},{"text":"。","offsets":{"from":2300,"to":2400}},
	{"text":"第二句","offsets":{"from":2400,"to":7500}}]}]}`)
	got, err := parseRecognition(data, 0, 7500)
	if err != nil || len(got) != 2 || got[0].Original != "第一句。" || got[1].StartMS != 2400 || got[1].Original != "第二句" {
		t.Fatal(got, err)
	}
}
func TestWaveDuration(t *testing.T) {
	data := make([]byte, 44+32000)
	copy(data, "RIFF")
	copy(data[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(data[16:], 16)
	binary.LittleEndian.PutUint32(data[28:], 32000)
	copy(data[36:], "data")
	binary.LittleEndian.PutUint32(data[40:], 32000)
	ms, err := waveDuration(data)
	if err != nil || ms != 1000 {
		t.Fatalf("duration %d %v", ms, err)
	}
	if _, err = waveDuration([]byte("invalid")); err == nil {
		t.Fatal("invalid WAV accepted")
	}
}

func TestWaveDurationFileAndProgressParser(t *testing.T) {
	// Include a custom metadata chunk before the data chunk to test header seeking.
	data := make([]byte, 12+8+16+8+4+8+64000)
	pos := 0
	copy(data[pos:], "RIFF")
	binary.LittleEndian.PutUint32(data[pos+4:], uint32(len(data)-8))
	copy(data[pos+8:], "WAVE")
	pos += 12

	copy(data[pos:], "fmt ")
	binary.LittleEndian.PutUint32(data[pos+4:], 16)
	binary.LittleEndian.PutUint32(data[pos+8+8:], 32000)
	pos += 24

	copy(data[pos:], "LIST")
	binary.LittleEndian.PutUint32(data[pos+4:], 4)
	pos += 12

	copy(data[pos:], "data")
	binary.LittleEndian.PutUint32(data[pos+4:], 64000)

	wavPath := filepath.Join(t.TempDir(), "test.wav")
	if err := os.WriteFile(wavPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	ms, err := waveDurationFile(wavPath)
	if err != nil || ms != 2000 {
		t.Fatalf("waveDurationFile = (%d, %v), want 2000", ms, err)
	}

	if pct, ok := parseWhisperProgress("whisper_print_progress_callback: progress =  35%"); !ok || pct != 35 {
		t.Fatalf("parseWhisperProgress(35) = (%d, %v)", pct, ok)
	}
	if pct, ok := parseWhisperProgress("progress = 100%"); !ok || pct != 100 {
		t.Fatalf("parseWhisperProgress(100) = (%d, %v)", pct, ok)
	}
	if _, ok := parseWhisperProgress("whisper_backend_init_gpu: using CUDA"); ok {
		t.Fatal("unexpected progress match")
	}

	if ms, ok := parseFFmpegOutTimeMS("out_time_us=12500000"); !ok || ms != 12500 {
		t.Fatalf("parseFFmpegOutTimeMS = (%d, %v), want (12500, true)", ms, ok)
	}
	for _, bad := range []string{"out_time_us=N/A", "out_time_us=-5", "progress=continue", "bitrate=128kbits/s"} {
		if _, ok := parseFFmpegOutTimeMS(bad); ok {
			t.Fatalf("unexpected FFmpeg progress match for %q", bad)
		}
	}
}
