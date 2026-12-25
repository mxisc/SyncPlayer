package subtitles

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestExternalSRTLoadTranslateCacheAndClear(t *testing.T) {
	dir := t.TempDir()
	srtPath := filepath.Join(dir, "sample.srt")
	srtBody := "1\n00:00:01,000 --> 00:00:02,000\nINHALE\n\n" +
		"2\n00:00:03,000 --> 00:00:04,000\nHOLD IT\n\n" +
		"3\n00:00:05,000 --> 00:00:06,000\nINHALE\n"
	if err := os.WriteFile(srtPath, []byte(srtBody), 0600); err != nil {
		t.Fatal(err)
	}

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
		if len(payload.Items) != 2 {
			t.Fatalf("expected deduplicated 2 items, got %d", len(payload.Items))
		}
		out := map[string]any{
			"items": []map[string]any{
				{"id": 0, "text": "吸气"},
				{"id": 1, "text": "屏住呼吸"},
			},
		}
		encoded, _ := json.Marshal(out)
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

	state, err := svc.LoadExternal(srtPath)
	if err != nil {
		t.Fatalf("LoadExternal failed: %v", err)
	}
	if !state.Loaded || state.Name != "sample.srt" || state.Translated || len(state.Cues) != 3 {
		t.Fatalf("unexpected initial state: %+v", state)
	}

	// Simulate ASR state independently active; Stop() must not disturb external SRT.
	svc.mu.Lock()
	svc.state = State{Running: true, Message: "正在识别音频", Cues: []Cue{{Original: "speech", Translation: "语音"}}}
	svc.mu.Unlock()
	svc.Stop()
	if ext := svc.ExternalSnapshot(); !ext.Loaded || len(ext.Cues) != 3 {
		t.Fatalf("ASR Stop() disturbed external state: %+v", ext)
	}

	if err := svc.TranslateExternal(""); err != nil {
		t.Fatalf("TranslateExternal failed: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		state = svc.ExternalSnapshot()
		if !state.Running && state.Translated {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !state.Translated || state.Cues[0].Translation != "吸气" || state.Cues[1].Translation != "屏住呼吸" || state.Cues[2].Translation != "吸气" {
		t.Fatalf("unexpected translated state: %+v", state)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 translation API call, got %d", calls.Load())
	}

	// Reloading the same SRT should hit cache without calling the API again.
	reloaded, err := svc.LoadExternal(srtPath)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	if !reloaded.Translated || reloaded.Cues[0].Translation != "吸气" {
		t.Fatalf("expected cached translation on reload, got %+v", reloaded)
	}

	// ClearExternal must not disturb ASR state.
	svc.mu.Lock()
	svc.state = State{Running: false, Message: "字幕已就绪", Cues: []Cue{{Original: "keep", Translation: "保留"}}}
	svc.mu.Unlock()

	cleared := svc.ClearExternal()
	if cleared.Loaded || cleared.Name != "" || len(cleared.Cues) != 0 {
		t.Fatalf("expected cleared external state, got %+v", cleared)
	}
	if asr := svc.Snapshot(0); len(asr.Cues) != 1 || asr.Cues[0].Translation != "保留" {
		t.Fatalf("ClearExternal disturbed ASR state: %+v", asr)
	}
}
