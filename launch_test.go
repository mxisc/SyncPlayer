package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveLaunchMedia(t *testing.T) {
	dir := t.TempDir()
	videoPath := filepath.Join(dir, "clip.mp4")
	audioPath := filepath.Join(dir, "voice.mp3")
	scriptPath := filepath.Join(dir, "clip.funscript")
	textPath := filepath.Join(dir, "notes.txt")
	subDir := filepath.Join(dir, "folder.mp4")

	for _, p := range []string{videoPath, audioPath, scriptPath, textPath} {
		if err := os.WriteFile(p, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(subDir, 0700); err != nil {
		t.Fatal(err)
	}

	if got := resolveLaunchMedia([]string{`"` + videoPath + `"`}, ""); got != videoPath {
		t.Fatalf("expected quoted video path %q, got %q", videoPath, got)
	}
	if got := resolveLaunchMedia([]string{"--flag", "notes.txt", "voice.mp3"}, dir); got != audioPath {
		t.Fatalf("expected relative audio path %q, got %q", audioPath, got)
	}
	if got := resolveLaunchMedia([]string{"clip.funscript", "folder.mp4", "missing.mp4"}, dir); got != "" {
		t.Fatalf("expected empty result for non-media/dir/missing, got %q", got)
	}
	if got := resolveLaunchMedia(nil, dir); got != "" {
		t.Fatalf("expected empty result for nil args, got %q", got)
	}
}
