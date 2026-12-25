package mcpserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"syncplayer/internal/script"
	"testing"
	"time"
)

type fakeBackend struct {
	stopCalled bool
	movePos    float64
	moveMS     int64
	moveErr    error
	patternLen int
	levelMode  string
	levelVal   int
	levelSec   float64
	pbAction   string
	openID     string
	openAuto   bool
	setPBMode  string
	setSync    string
}

func (f *fakeBackend) Status() StatusSnapshot {
	var s StatusSnapshot
	s.Device.Connected = true
	s.Device.Kind = "handy-bluetooth"
	s.Device.Mode = "bluetooth"
	s.Playback.Mode = "local"
	s.SyncSource = "script"
	s.Library.ItemCount = 2
	return s
}

func (f *fakeBackend) ListLibrary(query string, limit int) (int, []LibraryItem) {
	items := []LibraryItem{
		{ID: "a", Name: "alpha.mp4", Kind: "video", HasScript: true},
		{ID: "b", Name: "beta.mp3", Kind: "audio"},
	}
	if query == "" {
		return len(items), items
	}
	var out []LibraryItem
	for _, it := range items {
		if strings.Contains(strings.ToLower(it.Name), strings.ToLower(query)) {
			out = append(out, it)
		}
	}
	return len(out), out
}

func (f *fakeBackend) DiscoverDevices() ([]DiscoveredDevice, error) {
	return []DiscoveredDevice{{Name: "The Handy", Identity: "id-1"}}, nil
}

func (f *fakeBackend) ConnectDevice(mode, name, identity, key string) (string, error) {
	if mode == "bluetooth" && identity == "" {
		return "", errors.New("missing identity")
	}
	return "connected", nil
}

func (f *fakeBackend) DisconnectDevice() error { return nil }
func (f *fakeBackend) StopDevice() error       { f.stopCalled = true; return nil }
func (f *fakeBackend) MoveDevice(position float64, durationMS int64, pausePlayback bool) error {
	if f.moveErr != nil {
		return f.moveErr
	}
	f.movePos = position
	f.moveMS = durationMS
	return nil
}
func (f *fakeBackend) RunPattern(actions []script.Action, pausePlayback bool) error {
	f.patternLen = len(actions)
	return nil
}
func (f *fakeBackend) DeviceLevel(mode string, level int, seconds float64, pausePlayback bool) error {
	f.levelMode = mode
	f.levelVal = level
	f.levelSec = seconds
	return nil
}
func (f *fakeBackend) PlaybackControl(action string, seconds *float64, volume *float64) (PlaybackResult, error) {
	f.pbAction = action
	return PlaybackResult{Loaded: true, Paused: action == "pause", Mode: "local"}, nil
}
func (f *fakeBackend) OpenLibraryVideo(id string, autoplay bool) (OpenMediaResult, error) {
	f.openID = id
	f.openAuto = autoplay
	return OpenMediaResult{ID: id, Name: "alpha.mp4", Kind: "video", Autoplay: autoplay}, nil
}
func (f *fakeBackend) SetMode(playbackMode, syncSource string) (ModeResult, error) {
	f.setPBMode = playbackMode
	f.setSync = syncSource
	return ModeResult{PlaybackMode: playbackMode, SyncSource: syncSource}, nil
}

func postRPC(s *Server, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18787/mcp", bytes.NewBufferString(body))
	req.Host = "127.0.0.1:18787"
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	return rr
}

func TestMCPHandshakeAndTools(t *testing.T) {
	fb := &fakeBackend{}
	s := New(fb)
	clock := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }

	// initialize
	rr := postRPC(s, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`, nil)
	if rr.Code != http.StatusOK || rr.Header().Get("Mcp-Session-Id") == "" {
		t.Fatalf("initialize failed: code=%d session=%q body=%s", rr.Code, rr.Header().Get("Mcp-Session-Id"), rr.Body.String())
	}
	sessionID := rr.Header().Get("Mcp-Session-Id")

	// notifications/initialized
	rr = postRPC(s, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, map[string]string{"Mcp-Session-Id": sessionID})
	if rr.Code != http.StatusAccepted {
		t.Fatalf("notification status=%d", rr.Code)
	}

	// ping
	rr = postRPC(s, `{"jsonrpc":"2.0","id":2,"method":"ping"}`, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("ping status=%d", rr.Code)
	}

	// tools/list
	rr = postRPC(s, `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`, nil)
	var listResp struct {
		Result struct {
			Tools []toolDefinition `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &listResp); err != nil || len(listResp.Result.Tools) != 12 {
		t.Fatalf("expected 12 tools, got %d err=%v", len(listResp.Result.Tools), err)
	}

	// tools/call: device_move
	rr = postRPC(s, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"device_move","arguments":{"position":80,"duration_ms":350}}}`, nil)
	if rr.Code != http.StatusOK || fb.movePos != 80 || fb.moveMS != 350 || strings.Contains(rr.Body.String(), `"isError":true`) {
		t.Fatalf("device_move failed: code=%d pos=%v ms=%d body=%s", rr.Code, fb.movePos, fb.moveMS, rr.Body.String())
	}

	// tools/call: backend error -> isError: true
	clock = clock.Add(200 * time.Millisecond)
	fb.moveErr = errors.New("paused required")
	rr = postRPC(s, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"device_move","arguments":{"position":50,"duration_ms":300}}}`, nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"isError":true`) || !strings.Contains(rr.Body.String(), "paused required") {
		t.Fatalf("expected isError:true with backend error, got %s", rr.Body.String())
	}

	// tools/call: unknown tool -> isError: true
	rr = postRPC(s, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"nope","arguments":{}}}`, nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"isError":true`) {
		t.Fatalf("expected isError:true for unknown tool, got %s", rr.Body.String())
	}

	// unknown method -> -32601
	rr = postRPC(s, `{"jsonrpc":"2.0","id":7,"method":"unknown/method"}`, nil)
	if !strings.Contains(rr.Body.String(), `-32601`) {
		t.Fatalf("expected -32601, got %s", rr.Body.String())
	}

	// invalid JSON -> -32700
	rr = postRPC(s, `{bad`, nil)
	if !strings.Contains(rr.Body.String(), `-32700`) {
		t.Fatalf("expected -32700, got %s", rr.Body.String())
	}

	// DELETE session -> 204
	delReq := httptest.NewRequest(http.MethodDelete, "http://127.0.0.1:18787/mcp", nil)
	delReq.Host = "127.0.0.1:18787"
	delReq.Header.Set("Mcp-Session-Id", sessionID)
	delRR := httptest.NewRecorder()
	s.ServeHTTP(delRR, delReq)
	if delRR.Code != http.StatusNoContent {
		t.Fatalf("DELETE status=%d", delRR.Code)
	}
}

func TestMCPSecurityBoundaries(t *testing.T) {
	s := New(&fakeBackend{})
	if err := s.Start("0.0.0.0:18787"); err == nil {
		_ = s.Close()
		t.Fatal("non-loopback Start must be rejected")
	}

	// Non-loopback Origin -> 403
	rr := postRPC(s, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{"Origin": "https://evil.example"})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bad origin, got %d", rr.Code)
	}

	// Non-loopback Host -> 403
	badHostReq := httptest.NewRequest(http.MethodPost, "http://evil.example/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	badHostReq.Host = "evil.example"
	badHostRR := httptest.NewRecorder()
	s.ServeHTTP(badHostRR, badHostReq)
	if badHostRR.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bad host, got %d", badHostRR.Code)
	}

	// GET /mcp -> 405
	getReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18787/mcp", nil)
	getReq.Host = "127.0.0.1:18787"
	getRR := httptest.NewRecorder()
	s.ServeHTTP(getRR, getReq)
	if getRR.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET /mcp, got %d", getRR.Code)
	}
}

func TestMCPMotionRateLimit(t *testing.T) {
	fb := &fakeBackend{}
	s := New(fb)
	clock := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }

	// First motion command passes
	rr := postRPC(s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"device_move","arguments":{"position":50,"duration_ms":300}}}`, nil)
	if strings.Contains(rr.Body.String(), `"isError":true`) {
		t.Fatalf("first call should pass: %s", rr.Body.String())
	}

	// Immediate follow-up (< 50ms) is rejected
	clock = clock.Add(30 * time.Millisecond)
	rr = postRPC(s, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"device_move","arguments":{"position":60,"duration_ms":300}}}`, nil)
	if !strings.Contains(rr.Body.String(), `"isError":true`) || !strings.Contains(rr.Body.String(), "频率保护") {
		t.Fatalf("expected min-interval rate limit, got %s", rr.Body.String())
	}

	// Emergency stop is NEVER rate-limited
	rr = postRPC(s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"device_stop","arguments":{}}}`, nil)
	if strings.Contains(rr.Body.String(), `"isError":true`) || !fb.stopCalled {
		t.Fatalf("device_stop must never be rate-limited: %s", rr.Body.String())
	}

	// Exhaust 10s sliding window (already used 1 call; 39 more spaced 100ms apart should succeed)
	for i := 0; i < 39; i++ {
		clock = clock.Add(100 * time.Millisecond)
		rr = postRPC(s, `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"device_move","arguments":{"position":50,"duration_ms":300}}}`, nil)
		if strings.Contains(rr.Body.String(), `"isError":true`) {
			t.Fatalf("call %d inside window should pass: %s", i+2, rr.Body.String())
		}
	}

	// 41st call within 10s window is rejected
	clock = clock.Add(100 * time.Millisecond)
	rr = postRPC(s, `{"jsonrpc":"2.0","id":50,"method":"tools/call","params":{"name":"device_move","arguments":{"position":50,"duration_ms":300}}}`, nil)
	if !strings.Contains(rr.Body.String(), `"isError":true`) || !strings.Contains(rr.Body.String(), "频率保护") {
		t.Fatalf("expected window rate limit on 41st call, got %s", rr.Body.String())
	}

	// After window expires (> 10s), calls are allowed again
	clock = clock.Add(11 * time.Second)
	rr = postRPC(s, `{"jsonrpc":"2.0","id":31,"method":"tools/call","params":{"name":"device_move","arguments":{"position":50,"duration_ms":300}}}`, nil)
	if strings.Contains(rr.Body.String(), `"isError":true`) {
		t.Fatalf("call after window expiry should pass: %s", rr.Body.String())
	}
}
