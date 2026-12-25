package subtitles

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func waitDownloadDone(t *testing.T, s *Service) RuntimeStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := s.RuntimeStatus()
		if st.Downloading == "" {
			return st
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("download timed out: %+v", s.RuntimeStatus())
	return RuntimeStatus{}
}

func TestDownloadModelFallbackAndVerify(t *testing.T) {
	payload := []byte("fake-whisper-small-model-content-123456")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fail" {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	root := t.TempDir()
	svc := New(root, root)
	svc.runtime.client = srv.Client()
	svc.runtime.modelSpec = &runtimeSpec{
		urls:   []string{srv.URL + "/fail", srv.URL + "/ok"},
		sha256: sha256Hex(payload),
	}

	if st := svc.RuntimeStatus(); st.ModelInstalled || st.CUDAInstalled {
		t.Fatalf("expected neither installed initially: %+v", st)
	}
	if err := svc.DownloadRuntime("model"); err != nil {
		t.Fatalf("DownloadRuntime(model): %v", err)
	}
	st := waitDownloadDone(t, svc)
	if st.Error != "" || !st.ModelInstalled {
		t.Fatalf("expected model installed cleanly, got %+v", st)
	}
	got, err := os.ReadFile(filepath.Join(root, "runtime", "models", "ggml-small.bin"))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("installed model mismatch: err=%v len=%d", err, len(got))
	}
}

func TestDownloadModelRejectsBadHash(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("corrupted"))
	}))
	defer srv.Close()

	root := t.TempDir()
	svc := New(root, root)
	svc.runtime.client = srv.Client()
	svc.runtime.modelSpec = &runtimeSpec{
		urls:   []string{srv.URL + "/bad"},
		sha256: sha256Hex([]byte("expected")),
	}
	if err := svc.DownloadRuntime("model"); err != nil {
		t.Fatalf("DownloadRuntime: %v", err)
	}
	st := waitDownloadDone(t, svc)
	if st.ModelInstalled || st.Error == "" {
		t.Fatalf("expected hash mismatch failure, got %+v", st)
	}
}

func TestDownloadCUDAExtractsAndCopiesCRT(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range map[string]string{
		"Release/whisper-cli.exe":    "cli",
		"Release/ggml-cuda.dll":      "cuda",
		"Release/ggml-cpu-x64.dll":   "cpu",
		"Release/unrelated-file.txt": "skip",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := buf.Bytes()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(zipBytes)
	}))
	defer srv.Close()

	root := t.TempDir()
	whisperDir := filepath.Join(root, "runtime", "whisper")
	if err := os.MkdirAll(whisperDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(whisperDir, "msvcp140.dll"), []byte("crt"), 0644); err != nil {
		t.Fatal(err)
	}

	svc := New(root, root)
	svc.runtime.client = srv.Client()
	svc.runtime.cudaSpec = &runtimeSpec{
		urls:   []string{srv.URL + "/cuda.zip"},
		sha256: sha256Hex(zipBytes),
	}
	if err := svc.DownloadRuntime("cuda"); err != nil {
		t.Fatalf("DownloadRuntime(cuda): %v", err)
	}
	st := waitDownloadDone(t, svc)
	if st.Error != "" || !st.CUDAInstalled {
		t.Fatalf("expected cuda installed cleanly, got %+v", st)
	}
	cudaDir := filepath.Join(whisperDir, "cuda")
	for _, mustExist := range []string{"whisper-cli.exe", "ggml-cuda.dll", "ggml-cpu-x64.dll", "msvcp140.dll"} {
		if !fileReady(filepath.Join(cudaDir, mustExist)) {
			t.Fatalf("missing expected extracted file: %s", mustExist)
		}
	}
	if fileReady(filepath.Join(cudaDir, "unrelated-file.txt")) {
		t.Fatalf("unexpected non-whitelisted file extracted")
	}
}
