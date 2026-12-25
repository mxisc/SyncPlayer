package diagnostics

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sync"
	"time"
)

var mu sync.Mutex
var file *os.File
var directory, prefix string
var part int
var size int64
var lastSync time.Time
var localURL = regexp.MustCompile(`https?://(?:127\.0\.0\.1|localhost|\d{1,3}(?:\.\d{1,3}){3}|[A-Za-z0-9.-]+)(?::\d+)?/[0-9a-f]{48}/[^\s"<>]+|http://(?:127\.0\.0\.1|localhost):\d+/[^\s"<>]+`)

func Init() error {
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	mu.Lock()
	directory = filepath.Join(filepath.Dir(exe), "logs")
	if e = os.MkdirAll(directory, 0700); e != nil {
		mu.Unlock()
		return e
	}
	part = 0
	prefix = time.Now().Format("20060102-150405") + fmt.Sprintf("-%d", os.Getpid())
	if e = rotateLocked(); e != nil {
		mu.Unlock()
		return e
	}
	crash, e := os.OpenFile(filepath.Join(directory, prefix+"-crash.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if e == nil {
		debug.SetCrashOutput(crash, debug.CrashOptions{})
		crash.Close()
	}
	lastSync = time.Now()
	mu.Unlock()
	log.SetOutput(&standardWriter{})
	log.SetFlags(0)
	Event("app.start", map[string]any{"pid": os.Getpid(), "build": "diagnostics-v1"})
	return nil
}
func rotateLocked() error {
	nextPart := part + 1
	name := fmt.Sprintf("%s-%03d.jsonl", prefix, nextPart)
	nextFile, e := os.OpenFile(filepath.Join(directory, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if e != nil {
		return e
	}
	if file != nil {
		_ = file.Sync()
		_ = file.Close()
	}
	file = nextFile
	part = nextPart
	size = 0
	_ = os.WriteFile(filepath.Join(directory, "latest.txt"), []byte(name), 0600)
	return nil
}
func Event(event string, fields map[string]any) {
	mu.Lock()
	defer mu.Unlock()
	if file == nil {
		return
	}
	record := make(map[string]any, len(fields)+2)
	for k, v := range fields {
		if k == "time" || k == "event" {
			continue
		}
		if e, ok := v.(error); ok {
			if e != nil {
				v = e.Error()
			} else {
				v = nil
			}
		}
		if s, ok := v.(string); ok {
			v = localURL.ReplaceAllString(s, "[local-media]")
		}
		record[k] = v
	}
	record["time"] = time.Now().Format(time.RFC3339Nano)
	record["event"] = event
	data, e := json.Marshal(record)
	if e != nil {
		return
	}
	// Redact URLs in nested frontend snapshots as well as top-level fields.
	data = localURL.ReplaceAll(data, []byte("[local-media]"))
	data = append(data, '\n')
	if size+int64(len(data)) > 5*1024*1024 {
		_ = rotateLocked()
	}
	n, _ := file.Write(data)
	size += int64(n)
	if time.Since(lastSync) >= 2*time.Second {
		_ = file.Sync()
		lastSync = time.Now()
	}
}
func Close() {
	Event("app.exit", nil)
	mu.Lock()
	defer mu.Unlock()
	if file != nil {
		file.Sync()
		file.Close()
		file = nil
	}
}

type standardWriter struct{}

func (*standardWriter) Write(p []byte) (int, error) {
	Event("runtime.log", map[string]any{"message": string(p)})
	return len(p), nil
}
