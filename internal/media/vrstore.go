package media

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

type visualCacheEntry struct {
	Size    int64             `json:"size"`
	ModTime int64             `json:"mod_time"`
	Result  VisualProbeResult `json:"result"`
}

type vrStoreDisk struct {
	Overrides map[string]VRFormat         `json:"overrides"`
	Visual    map[string]visualCacheEntry `json:"visual"`
}

type vrStore struct {
	mu        sync.RWMutex
	path      string
	overrides map[string]VRFormat
	visual    map[string]visualCacheEntry
}

func newVRStore(path string) *vrStore {
	s := &vrStore{
		path:      path,
		overrides: map[string]VRFormat{},
		visual:    map[string]visualCacheEntry{},
	}
	if path == "" {
		return s
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return s
	}
	var disk vrStoreDisk
	if json.Unmarshal(data, &disk) != nil {
		return s
	}
	if disk.Overrides != nil {
		s.overrides = disk.Overrides
	}
	if disk.Visual != nil {
		s.visual = disk.Visual
	}
	return s
}

func (s *vrStore) getOverride(id string) (VRFormat, bool) {
	if s == nil {
		return VRFormat{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.overrides[id]
	return v, ok
}

func (s *vrStore) setOverride(id string, format VRFormat, clear bool) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if clear {
		delete(s.overrides, id)
	} else {
		s.overrides[id] = VRFormat{
			ScreenType: format.ScreenType,
			StereoMode: format.StereoMode,
		}
	}
	return s.saveLocked()
}

func (s *vrStore) getVisual(id string, size, modTime int64) (VisualProbeResult, bool) {
	if s == nil {
		return VisualProbeResult{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	entry, ok := s.visual[id]
	if !ok || entry.Size != size || entry.ModTime != modTime {
		return VisualProbeResult{}, false
	}
	return entry.Result, true
}

func (s *vrStore) setVisual(id string, size, modTime int64, res VisualProbeResult) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.visual[id] = visualCacheEntry{
		Size:    size,
		ModTime: modTime,
		Result:  res,
	}
	_ = s.saveLocked()
}

func (s *vrStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(vrStoreDisk{
		Overrides: s.overrides,
		Visual:    s.visual,
	})
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
