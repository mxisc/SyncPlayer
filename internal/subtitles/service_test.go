package subtitles

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestSubtitleJobFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := &Service{generation: 2, key: "active", state: State{Running: true, Message: "正在识别音频"}}
	if s.fail(ctx, 2, "cancelled") || s.fail(context.Background(), 1, "old job") {
		t.Fatal("cancelled or replaced job would report an error")
	}
	if !s.state.Running || s.key != "active" || s.state.Message != "正在识别音频" {
		t.Fatal("late failure changed the active job")
	}
	if !s.fail(context.Background(), 2, "engine error") || s.state.Running || s.key != "" || s.state.Message != "engine error" {
		t.Fatal("active job failure was suppressed")
	}
}

func TestStoppedSubtitleJobIgnoresExitError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &Service{generation: 1, cancel: cancel}
	s.Stop()
	if s.fail(ctx, 1, "exit error") || s.state.Message != "已停止" {
		t.Fatal("process exit after Stop was treated as failure")
	}
}

func TestExportCurrentSRTAndTranslateAndExportExternalSRT(t *testing.T) {
	dir := t.TempDir()
	videoPath := filepath.Join(dir, "sample.mp4")
	if err := os.WriteFile(videoPath, []byte("video"), 0600); err != nil {
		t.Fatal(err)
	}
	srtPath := filepath.Join(dir, "sample.srt")
	const origSRT = "1\n00:00:01,000 --> 00:00:02,000\nHello\n"
	if err := os.WriteFile(srtPath, []byte(origSRT), 0600); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		encoded, _ := json.Marshal(map[string]any{
			"items": []map[string]any{{"id": 0, "text": "你好"}},
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"content": string(encoded)},
			}},
		})
	}))
	defer server.Close()

	svc := New(dir, dir)
	if _, err := svc.SaveAIProfile(AIProfile{Provider: "custom", BaseURL: server.URL, Model: "test-model"}, "test-key"); err != nil {
		t.Fatal(err)
	}

	svc.Select(videoPath)
	svc.mu.Lock()
	svc.state.Cues = []Cue{{StartMS: 1000, EndMS: 2000, Original: "Speech", Translation: "语音"}}
	svc.mu.Unlock()
	name, err := svc.ExportCurrentSRT(true)
	if err != nil || name != "sample.zh.srt" {
		t.Fatalf("ExportCurrentSRT = (%q, %v)", name, err)
	}
	zhPath := TranslatedSRTPathForMedia(videoPath)
	data, err := os.ReadFile(zhPath)
	if err != nil || string(data) != "1\n00:00:01,000 --> 00:00:02,000\nSpeech\n语音\n\n" {
		t.Fatalf("unexpected exported current srt: %q err=%v", string(data), err)
	}

	if err := svc.TranslateAndExportExternalSRT(videoPath, srtPath, "", false); err != nil {
		t.Fatalf("TranslateAndExportExternalSRT failed: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := svc.ExternalSnapshot()
		if !st.Running && st.Translated {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	data, err = os.ReadFile(zhPath)
	if err != nil || string(data) != "1\n00:00:01,000 --> 00:00:02,000\n你好\n\n" {
		t.Fatalf("unexpected exported external srt: %q err=%v", string(data), err)
	}
	origData, err := os.ReadFile(srtPath)
	if err != nil || string(origData) != origSRT {
		t.Fatalf("original srt was modified: %q err=%v", string(origData), err)
	}
}

func TestTranslateBatchedConcurrent(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var payload struct {
			Items []struct {
				ID   int    `json:"id"`
				Text string `json:"text"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		outItems := make([]map[string]any, len(payload.Items))
		for i, item := range payload.Items {
			outItems[i] = map[string]any{"id": item.ID, "text": "译:" + item.Text}
		}
		encoded, _ := json.Marshal(map[string]any{"items": outItems})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"content": string(encoded)},
			}},
		})
	}))
	defer server.Close()

	cues := make([]Cue, 95)
	for i := range cues {
		cues[i] = Cue{StartMS: int64(i * 1000), EndMS: int64((i + 1) * 1000), Original: fmt.Sprintf("line-%d", i)}
	}
	var lastDone int
	profile := storedProfile{AIProfile: AIProfile{Provider: "custom", BaseURL: server.URL, Model: "test-model"}, Key: "test-key"}
	fallbacks, err := translateBatched(context.Background(), profile, cues, 40, 4, false, func(done int) { lastDone = done })
	if err != nil || fallbacks != 0 {
		t.Fatalf("translateBatched failed: fallbacks=%d err=%v", fallbacks, err)
	}
	if calls.Load() != 3 || lastDone != 95 {
		t.Fatalf("calls=%d lastDone=%d", calls.Load(), lastDone)
	}
	for i, c := range cues {
		want := fmt.Sprintf("译:line-%d", i)
		if c.Translation != want {
			t.Fatalf("cue %d = %q, want %q", i, c.Translation, want)
		}
	}
}

func TestTranslateBatchedContentFilterBisectFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var payload struct {
			Items []struct {
				ID   int    `json:"id"`
				Text string `json:"text"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, item := range payload.Items {
			if item.Text == "blocked-line" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{
						"finish_reason": "content_filter",
						"message":       map[string]any{"content": ""},
					}},
				})
				return
			}
		}
		outItems := make([]map[string]any, len(payload.Items))
		for i, item := range payload.Items {
			outItems[i] = map[string]any{"id": item.ID, "text": "译:" + item.Text}
		}
		encoded, _ := json.Marshal(map[string]any{"items": outItems})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"content": string(encoded)},
			}},
		})
	}))
	defer server.Close()

	cues := make([]Cue, 45)
	for i := range cues {
		text := fmt.Sprintf("line-%d", i)
		if i == 17 {
			text = "blocked-line"
		}
		cues[i] = Cue{StartMS: int64(i * 1000), EndMS: int64((i + 1) * 1000), Original: text}
	}
	profile := storedProfile{AIProfile: AIProfile{Provider: "custom", BaseURL: server.URL, Model: "test-model"}, Key: "test-key"}
	fallbacks, err := translateBatched(context.Background(), profile, cues, 40, 4, true, nil)
	if err != nil || fallbacks != 1 {
		t.Fatalf("fallbacks=%d err=%v, want (1, nil)", fallbacks, err)
	}
	for i, c := range cues {
		if i == 17 {
			if c.Translation != "blocked-line" {
				t.Fatalf("blocked cue = %q, want original", c.Translation)
			}
		} else if want := fmt.Sprintf("译:line-%d", i); c.Translation != want {
			t.Fatalf("cue %d = %q, want %q", i, c.Translation, want)
		}
	}
}

func TestTranslateBatchedFatalAuthDoesNotFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	cues := []Cue{{StartMS: 0, EndMS: 1000, Original: "hello"}}
	profile := storedProfile{AIProfile: AIProfile{Provider: "custom", BaseURL: server.URL, Model: "test-model"}, Key: "bad-key"}
	fallbacks, err := translateBatched(context.Background(), profile, cues, 20, 4, true, nil)
	if err == nil || fallbacks != 0 {
		t.Fatalf("expected fatal auth error without fallback, got fallbacks=%d err=%v", fallbacks, err)
	}
}
