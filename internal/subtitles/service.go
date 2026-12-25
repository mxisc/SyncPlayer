package subtitles

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"encoding/json"
	"errors"
	"fmt"

	"os"

	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syncplayer/internal/diagnostics"

	"time"
)

type Cue struct {
	StartMS     int64  `json:"start_ms"`
	EndMS       int64  `json:"end_ms"`
	Original    string `json:"original"`
	Translation string `json:"translation"`
}
type State struct {
	Running     bool   `json:"running"`
	Message     string `json:"message"`
	ProcessedMS int64  `json:"processed_ms"`
	Progress    int    `json:"progress"`
	Cues        []Cue  `json:"cues"`
}
type ExternalState struct {
	Loaded     bool   `json:"loaded"`
	Name       string `json:"name"`
	Running    bool   `json:"running"`
	Message    string `json:"message"`
	Progress   int    `json:"progress"`
	Translated bool   `json:"translated"`
	Cues       []Cue  `json:"cues"`
}
type cache struct {
	Cues   []Cue      `json:"cues"`
	Ranges [][2]int64 `json:"ranges"`
}
type Service struct {
	ai         *aiStore
	profile    storedProfile
	mu         sync.Mutex
	root       string
	dataDir    string
	path       string
	key        string
	language   string
	lowSpeech  bool
	position   int64
	start      int64
	generation uint64
	cancel     context.CancelFunc
	state      State
	cache      cache
	cachePath  string
	fullExport      bool
	exportPath      string
	exportBilingual bool

	extPath            string
	extCues            []Cue
	extState           ExternalState
	extGen             uint64
	extCancel          context.CancelFunc
	extExportPath      string
	extExportBilingual bool

	runtime runtimeDownloader
}

func cloneCues(cues []Cue) []Cue {
	if len(cues) == 0 {
		return []Cue{}
	}
	out := make([]Cue, len(cues))
	copy(out, cues)
	return out
}

func New(root, dataDir string) *Service {
	return &Service{
		root:     root,
		dataDir:  dataDir,
		ai:       newAIStore(dataDir),
		state:    State{Message: "未开启", Cues: []Cue{}},
		extState: ExternalState{Cues: []Cue{}},
	}
}
func (s *Service) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.generation++
	s.state.Running = false
	s.state.Progress = 0
	s.state.Message = "已停止"
	s.key = ""
	s.fullExport = false
	s.exportPath = ""
	s.exportBilingual = false
}
func (s *Service) Select(path string) {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	if s.extCancel != nil {
		s.extCancel()
		s.extCancel = nil
	}
	s.generation++
	s.extGen++
	s.key = ""
	s.path = path
	s.state = State{Message: "未开启", Cues: []Cue{}}
	s.cache = cache{}
	s.fullExport = false
	s.exportPath = ""
	s.exportBilingual = false
	s.extPath = ""
	s.extCues = nil
	s.extState = ExternalState{Cues: []Cue{}}
	s.extExportPath = ""
	s.extExportBilingual = false
	s.mu.Unlock()
}
func (s *Service) selectAIProfile(key string) (storedProfile, error) {
	if strings.TrimSpace(key) != "" {
		settings, err := s.ai.Snapshot()
		if err != nil {
			return storedProfile{}, err
		}
		for _, p := range settings.Profiles {
			if p.Provider == settings.Selected {
				if _, err = s.ai.Save(p, key); err != nil {
					return storedProfile{}, err
				}
				break
			}
		}
	}
	return s.ai.selected()
}
func (s *Service) Start(key, language string, position int64, lowSpeech bool) error {
	profile, err := s.selectAIProfile(key)
	if err != nil {
		return err
	}
	if language != "" && language != "ja" && language != "en" && language != "zh" {
		return errors.New("识别语言无效")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" {
		return errors.New("请先打开媒体")
	}
	if position < 0 {
		position = 0
	}
	if err := checkNativeRuntime(s.root); err != nil {
		return err
	}
	cachePath, legacy, err := s.cacheFilesLocked(profile, language, lowSpeech)
	if err != nil {
		return err
	}
	s.cachePath = cachePath
	s.cache = cache{}
	data, err := os.ReadFile(cachePath)
	if os.IsNotExist(err) {
		if old, readErr := os.ReadFile(legacy); readErr == nil && json.Unmarshal(old, &s.cache) == nil {
			// Promote the existing cache without asking the translation service again.
			if err := os.WriteFile(cachePath, old, 0600); err != nil {
				return errors.New("无法保存字幕缓存")
			}
		}
	} else if err == nil {
		_ = json.Unmarshal(data, &s.cache)
	}
	s.key = profile.Key
	s.profile = profile
	s.language = language
	s.lowSpeech = lowSpeech
	s.position = position
	s.fullExport = false
	s.exportPath = ""
	s.exportBilingual = false
	s.startJobLocked(position)
	return nil
}

// GenerateSRT runs full-video recognition and translation offline and writes <video>.zh.srt.
func (s *Service) GenerateSRT(mediaPath, key, language string, lowSpeech, bilingual bool) error {
	info, err := os.Stat(mediaPath)
	if err != nil || info.IsDir() {
		return errors.New("媒体文件无法读取")
	}
	if language != "" && language != "ja" && language != "en" && language != "zh" {
		return errors.New("识别语言无效")
	}
	profile, err := s.selectAIProfile(key)
	if err != nil {
		return err
	}
	if err := checkNativeRuntime(s.root); err != nil {
		return err
	}
	s.Select(mediaPath)
	s.mu.Lock()
	defer s.mu.Unlock()
	cachePath, legacy, err := s.cacheFilesLocked(profile, language, lowSpeech)
	if err != nil {
		return err
	}
	s.cachePath = cachePath
	s.cache = cache{}
	data, err := os.ReadFile(cachePath)
	if os.IsNotExist(err) {
		if old, readErr := os.ReadFile(legacy); readErr == nil && json.Unmarshal(old, &s.cache) == nil {
			if err := os.WriteFile(cachePath, old, 0600); err != nil {
				return errors.New("无法保存字幕缓存")
			}
		}
	} else if err == nil {
		_ = json.Unmarshal(data, &s.cache)
	}
	s.key = profile.Key
	s.profile = profile
	s.language = language
	s.lowSpeech = lowSpeech
	s.position = 0
	s.fullExport = true
	s.exportPath = TranslatedSRTPathForMedia(mediaPath)
	s.exportBilingual = bilingual
	if s.cancel != nil {
		s.cancel()
	}
	s.generation++
	generation := s.generation
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.start = 0
	s.state = State{Running: true, Message: "正在准备音频", ProcessedMS: 0, Cues: append([]Cue{}, s.cache.Cues...)}
	go s.runFullExport(ctx, generation, mediaPath, profile, language, cachePath, lowSpeech, s.exportPath, bilingual)
	return nil
}

// ExportCurrentSRT writes the currently recognized/translated cues to <video>.zh.srt.
func (s *Service) ExportCurrentSRT(bilingual bool) (string, error) {
	s.mu.Lock()
	mediaPath := s.path
	cues := cloneCues(s.state.Cues)
	s.mu.Unlock()
	if mediaPath == "" || len(cues) == 0 {
		return "", errors.New("暂无可导出的字幕")
	}
	outPath := TranslatedSRTPathForMedia(mediaPath)
	if err := WriteSRT(outPath, cues, bilingual); err != nil {
		return "", err
	}
	diagnostics.Event("subtitle.export", map[string]any{"mode": "current", "cues": len(cues), "bilingual": bilingual})
	return filepath.Base(outPath), nil
}

const maxExternalSRTBytes = 8 << 20
const externalBatchSize = 40
const fullExportBatchSize = 20
const translationConcurrency = 4

func translateSliceResilient(ctx context.Context, profile storedProfile, batch []Cue, fallbackCount *atomic.Int32) error {
	err := translate(ctx, profile, batch)
	if err == nil || !isBatchRecoverable(err) || ctx.Err() != nil {
		return err
	}
	if len(batch) == 1 {
		batch[0].Translation = batch[0].Original
		if fallbackCount != nil {
			fallbackCount.Add(1)
		}
		return nil
	}
	mid := len(batch) / 2
	if err := translateSliceResilient(ctx, profile, batch[:mid], fallbackCount); err != nil {
		return err
	}
	return translateSliceResilient(ctx, profile, batch[mid:], fallbackCount)
}

func translateBatched(ctx context.Context, profile storedProfile, items []Cue, batchSize, concurrency int, resilient bool, onBatchDone func(completed int)) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	if batchSize <= 0 {
		batchSize = externalBatchSize
	}
	if concurrency <= 0 {
		concurrency = 1
	}
	batchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		firstErr  error
		completed int
		fallbacks atomic.Int32
		sem       = make(chan struct{}, concurrency)
	)
	for start := 0; start < len(items); start += batchSize {
		end := start + batchSize
		if end > len(items) {
			end = len(items)
		}
		batch := items[start:end]
		select {
		case sem <- struct{}{}:
		case <-batchCtx.Done():
			break
		}
		if batchCtx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(b []Cue) {
			defer wg.Done()
			defer func() { <-sem }()
			var err error
			if resilient {
				err = translateSliceResilient(batchCtx, profile, b, &fallbacks)
			} else {
				err = translate(batchCtx, profile, b)
			}
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				mu.Unlock()
				return
			}
			mu.Lock()
			completed += len(b)
			done := completed
			mu.Unlock()
			if onBatchDone != nil {
				onBatchDone(done)
			}
		}(batch)
	}
	wg.Wait()
	if firstErr != nil {
		return int(fallbacks.Load()), firstErr
	}
	return int(fallbacks.Load()), ctx.Err()
}

func (s *Service) externalCacheFileLocked(srtPath string) (string, error) {
	info, err := os.Stat(srtPath)
	if err != nil {
		return "", errors.New("外挂字幕无法读取")
	}
	dir := filepath.Join(s.dataDir, "subtitle-cache")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", errors.New("无法创建字幕缓存")
	}
	identity := fmt.Sprintf("srt-v1|%s|%d|%d", srtPath, info.Size(), info.ModTime().UnixNano())
	return filepath.Join(dir, fmt.Sprintf("%x.json", sha256.Sum256([]byte(identity)))), nil
}

func (s *Service) LoadExternal(srtPath string) (ExternalState, error) {
	info, err := os.Stat(srtPath)
	if err != nil {
		return ExternalState{}, errors.New("外挂字幕无法读取")
	}
	if info.Size() > maxExternalSRTBytes {
		return ExternalState{}, errors.New("外挂字幕文件过大")
	}
	data, err := os.ReadFile(srtPath)
	if err != nil {
		return ExternalState{}, errors.New("外挂字幕读取失败")
	}
	parsed, err := ParseSRT(data)
	if err != nil {
		return ExternalState{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.extCancel != nil {
		s.extCancel()
		s.extCancel = nil
	}
	s.extGen++
	s.extPath = srtPath
	s.extCues = cloneCues(parsed)

	cues := cloneCues(parsed)
	translated := false
	if cachePath, err := s.externalCacheFileLocked(srtPath); err == nil {
		if raw, readErr := os.ReadFile(cachePath); readErr == nil {
			var cached cache
			if json.Unmarshal(raw, &cached) == nil && len(cached.Cues) == len(cues) {
				matched := true
				for i := range cues {
					if cached.Cues[i].Original != cues[i].Original || strings.TrimSpace(cached.Cues[i].Translation) == "" {
						matched = false
						break
					}
					cues[i].Translation = cached.Cues[i].Translation
				}
				translated = matched
			}
		}
	}
	message := "已加载外挂字幕"
	if translated {
		message = "外挂字幕已加载（含缓存译文）"
	}
	s.extState = ExternalState{
		Loaded:     true,
		Name:       filepath.Base(srtPath),
		Running:    false,
		Message:    message,
		Translated: translated,
		Cues:       cues,
	}
	out := s.extState
	out.Cues = cloneCues(s.extState.Cues)
	return out, nil
}

func (s *Service) ClearExternal() ExternalState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.extCancel != nil {
		s.extCancel()
		s.extCancel = nil
	}
	s.extGen++
	s.extPath = ""
	s.extCues = nil
	s.extState = ExternalState{Cues: []Cue{}}
	s.extExportPath = ""
	s.extExportBilingual = false
	return ExternalState{Cues: []Cue{}}
}

func (s *Service) StopExternalTranslation() {
	s.mu.Lock()
	defer s.mu.Unlock()
	wasRunning := s.extState.Running
	if s.extCancel != nil {
		s.extCancel()
		s.extCancel = nil
	}
	s.extGen++
	s.extState.Running = false
	s.extState.Progress = 0
	s.extExportPath = ""
	s.extExportBilingual = false
	if wasRunning && !s.extState.Translated && s.extPath != "" {
		s.extState.Message = "已停止翻译"
	}
}

func (s *Service) ExternalSnapshot() ExternalState {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.extState
	out.Cues = cloneCues(s.extState.Cues)
	return out
}

func (s *Service) TranslateExternal(key string) error {
	profile, err := s.selectAIProfile(key)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.extPath == "" || len(s.extCues) == 0 {
		return errors.New("请先选择外挂字幕")
	}
	allTranslated := len(s.extState.Cues) == len(s.extCues)
	if allTranslated {
		for _, c := range s.extState.Cues {
			if strings.TrimSpace(c.Translation) == "" {
				allTranslated = false
				break
			}
		}
	}
	if allTranslated {
		s.extState.Running = false
		s.extState.Translated = true
		s.extState.Message = "外挂字幕已翻译"
		return nil
	}
	cachePath, err := s.externalCacheFileLocked(s.extPath)
	if err != nil {
		return err
	}
	if s.extCancel != nil {
		s.extCancel()
	}
	s.extGen++
	gen := s.extGen
	ctx, cancel := context.WithCancel(context.Background())
	s.extCancel = cancel
	s.extExportPath = ""
	s.extExportBilingual = false
	s.extState.Running = true
	s.extState.Progress = 0
	s.extState.Message = "正在翻译外挂字幕"
	cues := cloneCues(s.extCues)
	go s.runExternalTranslation(ctx, gen, profile, cachePath, cues, "", false)
	return nil
}

// TranslateAndExportExternalSRT translates srtPath and writes the result to <mediaPath>.zh.srt.
func (s *Service) TranslateAndExportExternalSRT(mediaPath, srtPath, key string, bilingual bool) error {
	if mediaPath == "" || srtPath == "" {
		return errors.New("请先选择视频和字幕文件")
	}
	if _, err := s.LoadExternal(srtPath); err != nil {
		return err
	}
	profile, err := s.selectAIProfile(key)
	if err != nil {
		return err
	}
	outPath := TranslatedSRTPathForMedia(mediaPath)
	s.mu.Lock()
	allTranslated := len(s.extState.Cues) == len(s.extCues) && len(s.extCues) > 0
	if allTranslated {
		for _, c := range s.extState.Cues {
			if strings.TrimSpace(c.Translation) == "" {
				allTranslated = false
				break
			}
		}
	}
	if allTranslated {
		cues := cloneCues(s.extState.Cues)
		s.mu.Unlock()
		if err := WriteSRT(outPath, cues, bilingual); err != nil {
			return err
		}
		s.mu.Lock()
		s.extState.Running = false
		s.extState.Translated = true
		s.extState.Message = "已导出 " + filepath.Base(outPath)
		s.mu.Unlock()
		diagnostics.Event("subtitle.export", map[string]any{"mode": "external", "cues": len(cues), "bilingual": bilingual})
		return nil
	}
	cachePath, err := s.externalCacheFileLocked(s.extPath)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	if s.extCancel != nil {
		s.extCancel()
	}
	s.extGen++
	gen := s.extGen
	ctx, cancel := context.WithCancel(context.Background())
	s.extCancel = cancel
	s.extExportPath = outPath
	s.extExportBilingual = bilingual
	s.extState.Running = true
	s.extState.Progress = 0
	s.extState.Message = "正在翻译外挂字幕"
	cues := cloneCues(s.extCues)
	s.mu.Unlock()
	go s.runExternalTranslation(ctx, gen, profile, cachePath, cues, outPath, bilingual)
	return nil
}

func (s *Service) runExternalTranslation(ctx context.Context, gen uint64, profile storedProfile, cachePath string, cues []Cue, exportPath string, exportBilingual bool) {
	diagnostics.Event("subtitle.external.translate.begin", map[string]any{"generation": gen, "cues": len(cues), "provider": profile.Provider})
	defer diagnostics.Event("subtitle.external.translate.end", map[string]any{"generation": gen})

	seen := make(map[string]bool, len(cues))
	unique := make([]Cue, 0, len(cues))
	for _, c := range cues {
		if c.Original != "" && !seen[c.Original] {
			seen[c.Original] = true
			unique = append(unique, Cue{Original: c.Original})
		}
	}
	translatedMap := make(map[string]string, len(unique))
	_, err := translateBatched(ctx, profile, unique, externalBatchSize, translationConcurrency, true, func(done int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.extGen != gen || ctx.Err() != nil {
			return
		}
		for _, item := range unique {
			if item.Translation != "" {
				translatedMap[item.Original] = item.Translation
			}
		}
		for i := range cues {
			if tr, ok := translatedMap[cues[i].Original]; ok {
				cues[i].Translation = tr
			}
		}
		s.extState.Cues = cloneCues(cues)
		s.extState.Progress = done * 100 / len(unique)
		s.extState.Message = fmt.Sprintf("正在翻译外挂字幕（%d/%d）", done, len(unique))
	})
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		if s.extGen == gen {
			s.extState.Running = false
			s.extState.Message = err.Error()
		}
		s.mu.Unlock()
		return
	}
	for _, item := range unique {
		translatedMap[item.Original] = item.Translation
	}
	for i := range cues {
		if tr, ok := translatedMap[cues[i].Original]; ok {
			cues[i].Translation = tr
		}
	}

	s.mu.Lock()
	if s.extGen != gen || ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	s.extState.Cues = cloneCues(cues)
	s.extState.Translated = true
	s.extState.Running = false
	s.extState.Progress = 100
	s.extState.Message = "外挂字幕已翻译"
	data, _ := json.Marshal(cache{Cues: cues})
	if err := os.WriteFile(cachePath+".tmp", data, 0600); err == nil {
		if err = os.Rename(cachePath+".tmp", cachePath); err != nil {
			diagnostics.Event("subtitle.cache.error", map[string]any{"operation": "replace_external"})
		}
	}
	s.mu.Unlock()
	if exportPath != "" {
		if err := WriteSRT(exportPath, cues, exportBilingual); err != nil {
			s.mu.Lock()
			if s.extGen == gen {
				s.extState.Message = "导出字幕失败：" + err.Error()
			}
			s.mu.Unlock()
			return
		}
		diagnostics.Event("subtitle.export", map[string]any{"mode": "external", "cues": len(cues), "bilingual": exportBilingual})
		s.mu.Lock()
		if s.extGen == gen {
			s.extState.Message = "已导出 " + filepath.Base(exportPath)
		}
		s.mu.Unlock()
	}
}

func (s *Service) cacheFilesLocked(profile storedProfile, language string, lowSpeech bool) (string, string, error) {
	info, err := os.Stat(s.path)
	if err != nil {
		return "", "", errors.New("媒体文件无法读取")
	}
	dir := filepath.Join(s.dataDir, "subtitle-cache")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", "", errors.New("无法创建字幕缓存")
	}
	pathFor := func(identity string) string {
		return filepath.Join(dir, fmt.Sprintf("%x.json", sha256.Sum256([]byte(identity))))
	}
	media := pathFor(fmt.Sprintf("media-v2|%s|%d|%d|%s|low=%t", s.path, info.Size(), info.ModTime().UnixNano(), language, lowSpeech))
	legacy := pathFor(fmt.Sprintf("native-v4|%s|%d|%d|%s|small|%s|%s|%s|json=%t|low=%t", s.path, info.Size(), info.ModTime().UnixNano(), language, profile.Provider, profile.BaseURL, profile.Model, profile.JSONMode, lowSpeech))
	return media, legacy, nil
}

type asrCache struct {
	EndMS int64 `json:"end_ms"`
	Cues  []Cue `json:"cues"`
}

func (s *Service) asrCacheFileLocked(language string, lowSpeech bool) (string, error) {
	info, err := os.Stat(s.path)
	if err != nil {
		return "", errors.New("媒体文件无法读取")
	}
	dir := filepath.Join(s.dataDir, "subtitle-cache")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", errors.New("无法创建字幕缓存")
	}
	identity := fmt.Sprintf("asr-v1|%s|%d|%d|%s|low=%t", s.path, info.Size(), info.ModTime().UnixNano(), language, lowSpeech)
	return filepath.Join(dir, fmt.Sprintf("%x.json", sha256.Sum256([]byte(identity)))), nil
}

func (s *Service) ResetCache() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(s.dataDir, "subtitle-cache")
	files, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return errors.New("无法读取字幕缓存目录")
	}
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	if s.extCancel != nil {
		s.extCancel()
		s.extCancel = nil
	}
	s.generation++
	s.extGen++
	s.key = ""
	s.cache = cache{}
	s.fullExport = false
	s.exportPath = ""
	s.exportBilingual = false
	s.extExportPath = ""
	s.extExportBilingual = false
	s.state = State{Message: "所有字幕缓存已重置", Cues: []Cue{}}
	if s.extPath != "" {
		s.extState.Running = false
		s.extState.Translated = false
		s.extState.Cues = cloneCues(s.extCues)
		s.extState.Message = "已加载外挂字幕"
	}
	failed := false
	for _, file := range files {
		name := file.Name()
		hash, ok := strings.CutSuffix(strings.TrimSuffix(name, ".tmp"), ".json")
		if file.IsDir() || !ok || len(hash) != sha256.Size*2 {
			continue
		}
		if _, err := hex.DecodeString(hash); err != nil {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			failed = true
		}
	}
	if failed {
		return errors.New("部分字幕缓存无法删除，请稍后重试")
	}
	return nil
}
func (s *Service) coveredLocked(position int64) bool {
	for _, r := range s.cache.Ranges {
		if position >= r[0] && position < r[1] {
			return true
		}
	}
	return false
}
func (s *Service) rangeCoveredLocked(start, end int64) bool {
	if end <= start {
		return true
	}
	pos := start
	for pos < end {
		next := pos
		for _, r := range s.cache.Ranges {
			if pos >= r[0] && pos < r[1] && r[1] > next {
				next = r[1]
			}
		}
		if next == pos {
			return false
		}
		pos = next
	}
	return true
}
func (s *Service) startJobLocked(position int64) {
	if s.cancel != nil {
		s.cancel()
	}
	s.generation++
	generation := s.generation
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	// Resume after cached contiguous audio to avoid charging twice.
	start := position
	for {
		next := start
		for _, r := range s.cache.Ranges {
			if start >= r[0] && start < r[1] && r[1] > next {
				next = r[1]
			}
		}
		if next == start {
			break
		}
		start = next
	}
	s.start = start
	s.state = State{Running: true, Message: "正在加载语音模型", ProcessedMS: start, Cues: append([]Cue{}, s.cache.Cues...)}
	path, profile, language, cachePath := s.path, s.profile, s.language, s.cachePath
	fullExport, exportPath, exportBilingual := s.fullExport, s.exportPath, s.exportBilingual
	go s.run(ctx, generation, path, profile, language, cachePath, start, s.lowSpeech, fullExport, exportPath, exportBilingual)
}
func (s *Service) Snapshot(position int64) State {
	if position < 0 {
		position = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.position
	s.position = position
	if s.key != "" && !s.fullExport && (position < previous-30000 || position > previous+30000) && !s.coveredLocked(position) {
		s.startJobLocked(position)
	}
	state := s.state
	state.Cues = append([]Cue{}, s.state.Cues...)
	return state
}
func (s *Service) update(generation uint64, message string, running bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation != generation {
		return
	}
	s.state.Message = message
	s.state.Running = running
}

// Report failures only for the active job. Seeking or stopping can kill a
// native process with an exit error instead of returning context.Canceled.
func (s *Service) fail(ctx context.Context, generation uint64, message string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation != generation || ctx.Err() != nil {
		return false
	}
	s.state.Message = message
	s.state.Running = false
	s.key = ""
	return true
}

// Bound how far ahead a new recognition chunk may start.
const subtitleLookaheadMS = 60_000

func (s *Service) awaitBudget(ctx context.Context, target int64) bool {
	for {
		s.mu.Lock()
		position := s.position
		s.mu.Unlock()
		if target <= position+subtitleLookaheadMS {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(250 * time.Millisecond):
		}
	}
}
func (s *Service) finishExport(ctx context.Context, generation uint64, exportPath string, exportBilingual bool, fallbacks int) {
	s.mu.Lock()
	if s.generation != generation || ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	cues := cloneCues(s.cache.Cues)
	s.mu.Unlock()
	if err := WriteSRT(exportPath, cues, exportBilingual); err != nil {
		s.fail(ctx, generation, "导出字幕失败："+err.Error())
		return
	}
	diagnostics.Event("subtitle.export", map[string]any{"mode": "asr", "cues": len(cues), "bilingual": exportBilingual, "fallbacks": fallbacks})
	msg := "已导出 " + filepath.Base(exportPath)
	if fallbacks > 0 {
		msg = fmt.Sprintf("已导出 %s（%d 条保留原文）", filepath.Base(exportPath), fallbacks)
	}
	s.mu.Lock()
	if s.generation == generation && ctx.Err() == nil {
		s.state.Progress = 100
		s.state.Message = msg
		s.state.Running = false
	}
	s.mu.Unlock()
}

func (s *Service) runFullExport(ctx context.Context, generation uint64, path string, profile storedProfile, language, cachePath string, lowSpeech bool, exportPath string, exportBilingual bool) {
	diagnostics.Event("subtitle.job.begin", map[string]any{"generation": generation, "start_ms": 0, "language": language, "provider": profile.Provider, "full_export": true})
	defer diagnostics.Event("subtitle.job.end", map[string]any{"generation": generation})

	totalDurMS := probeAudioDurationMS(ctx, s.root, path)
	if totalDurMS > 0 {
		s.mu.Lock()
		covered := s.generation == generation && len(s.cache.Cues) > 0 && s.rangeCoveredLocked(0, max(0, totalDurMS-1000))
		s.mu.Unlock()
		if covered {
			s.finishExport(ctx, generation, exportPath, exportBilingual, 0)
			return
		}
	}

	s.mu.Lock()
	asrCachePath, asrErr := s.asrCacheFileLocked(language, lowSpeech)
	s.mu.Unlock()

	var event recognitionEvent
	loadedASR := false
	if asrErr == nil && asrCachePath != "" {
		if raw, err := os.ReadFile(asrCachePath); err == nil {
			var cachedASR asrCache
			if json.Unmarshal(raw, &cachedASR) == nil && cachedASR.EndMS > 0 && len(cachedASR.Cues) > 0 {
				event = recognitionEvent{Type: "chunk", StartMS: 0, EndMS: cachedASR.EndMS, Cues: cachedASR.Cues}
				loadedASR = true
			}
		}
	}

	if !loadedASR {
		onStage := func(stage string, pct int, processedMS int64) {
			if pct < 0 {
				pct = 0
			}
			if pct > 100 {
				pct = 100
			}
			var overall int
			var msg string
			switch stage {
			case "extract":
				overall = pct * 20 / 100
				if totalDurMS > 0 {
					msg = fmt.Sprintf("正在提取音频（%d%%）", pct)
				} else {
					msg = "正在提取音频"
				}
			case "recognize":
				overall = 20 + pct*65/100
				msg = fmt.Sprintf("正在识别音频（%d%%）", pct)
			default:
				return
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.generation != generation || ctx.Err() != nil {
				return
			}
			s.state.Message = msg
			if overall > s.state.Progress {
				s.state.Progress = overall
			}
			if processedMS > s.state.ProcessedMS {
				s.state.ProcessedMS = processedMS
			}
		}

		var err error
		event, err = recognizeFull(ctx, s.root, path, language, lowSpeech, totalDurMS, onStage)
		if err != nil {
			if s.fail(ctx, generation, "本地识别失败（原生引擎）") {
				diagnostics.Event("subtitle.recognition.error", map[string]any{"stage": "native", "mode": "full"})
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
	}
	switch event.Type {
	case "error":
		message := "本地识别失败：" + event.Code
		if event.Code == "no_audio" {
			message = "媒体没有音轨"
		}
		if s.fail(ctx, generation, message) {
			diagnostics.Event("subtitle.recognition.error", map[string]any{"code": event.Code, "mode": "full"})
		}
		return
	case "done":
		s.finishExport(ctx, generation, exportPath, exportBilingual, 0)
		return
	case "chunk":
		total := len(event.Cues)
		if !loadedASR {
			diagnostics.Event("subtitle.recognition.chunk", map[string]any{"start_ms": event.StartMS, "end_ms": event.EndMS, "segments": total, "input_seconds": event.InputSeconds, "low_speech": event.LowSpeech, "mode": "full"})
			if asrErr == nil && asrCachePath != "" && total > 0 && event.EndMS > 0 {
				if asrBytes, mErr := json.Marshal(asrCache{EndMS: event.EndMS, Cues: event.Cues}); mErr == nil {
					if os.WriteFile(asrCachePath+".tmp", asrBytes, 0600) == nil {
						_ = os.Rename(asrCachePath+".tmp", asrCachePath)
					}
				}
			}
		}
		fallbacks := 0
		if total > 0 {
			s.mu.Lock()
			if s.generation == generation && ctx.Err() == nil {
				s.state.Progress = 85
				if event.EndMS > s.state.ProcessedMS {
					s.state.ProcessedMS = event.EndMS
				}
				s.state.Message = fmt.Sprintf("正在翻译字幕（0/%d）", total)
				s.state.Running = true
			}
			s.mu.Unlock()
			var err error
			fallbacks, err = translateBatched(ctx, profile, event.Cues, fullExportBatchSize, translationConcurrency, true, func(done int) {
				s.mu.Lock()
				if s.generation == generation && ctx.Err() == nil {
					s.state.Progress = 85 + done*15/total
					s.state.Message = fmt.Sprintf("正在翻译字幕（%d/%d）", done, total)
					s.state.Running = true
				}
				s.mu.Unlock()
			})
			if err != nil {
				s.fail(ctx, generation, err.Error())
				return
			}
		}
		sort.Slice(event.Cues, func(i, j int) bool { return event.Cues[i].StartMS < event.Cues[j].StartMS })
		s.mu.Lock()
		if s.generation != generation || ctx.Err() != nil {
			s.mu.Unlock()
			return
		}
		s.cache = cache{
			Cues:   append([]Cue{}, event.Cues...),
			Ranges: [][2]int64{{0, event.EndMS}},
		}
		s.state.Cues = append([]Cue{}, s.cache.Cues...)
		s.state.ProcessedMS = event.EndMS
		data, _ := json.Marshal(s.cache)
		if err := os.WriteFile(cachePath+".tmp", data, 0600); err == nil {
			if err = os.Rename(cachePath+".tmp", cachePath); err != nil {
				diagnostics.Event("subtitle.cache.error", map[string]any{"operation": "replace"})
			}
		}
		s.mu.Unlock()
		s.finishExport(ctx, generation, exportPath, exportBilingual, fallbacks)
	}
}

func (s *Service) run(ctx context.Context, generation uint64, path string, profile storedProfile, language, cachePath string, start int64, lowSpeech, fullExport bool, exportPath string, exportBilingual bool) {
	diagnostics.Event("subtitle.job.begin", map[string]any{"generation": generation, "start_ms": start, "language": language, "provider": profile.Provider, "full_export": fullExport})
	defer diagnostics.Event("subtitle.job.end", map[string]any{"generation": generation})
	for offset := start; ctx.Err() == nil; offset += 29000 {
		if !fullExport && !s.awaitBudget(ctx, offset) {
			return
		}
		s.mu.Lock()
		skipChunk := s.rangeCoveredLocked(offset, offset+30000)
		s.mu.Unlock()
		if skipChunk {
			continue
		}
		s.update(generation, "正在识别音频", true)
		event, err := recognizeChunk(ctx, s.root, path, language, offset, lowSpeech)
		if err != nil {
			if s.fail(ctx, generation, "本地识别失败（原生引擎）") {
				diagnostics.Event("subtitle.recognition.error", map[string]any{"stage": "native"})
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		switch event.Type {
		case "status":
			s.update(generation, event.Message, true)
		case "error":
			message := "本地识别失败：" + event.Code
			if event.Code == "no_audio" {
				message = "媒体没有音轨"
			}
			if s.fail(ctx, generation, message) {
				diagnostics.Event("subtitle.recognition.error", map[string]any{"code": event.Code})
			}
			return
		case "chunk":
			diagnostics.Event("subtitle.recognition.chunk", map[string]any{"start_ms": event.StartMS, "end_ms": event.EndMS, "segments": len(event.Cues), "input_seconds": event.InputSeconds, "speech_seconds": event.SpeechSeconds, "rms": event.RMS, "low_speech": event.LowSpeech})
			if !fullExport && !s.awaitBudget(ctx, event.StartMS) {
				return
			}
			s.mu.Lock()
			cached := s.rangeCoveredLocked(event.StartMS, event.EndMS)
			s.mu.Unlock()
			if !cached && len(event.Cues) > 0 {
				s.update(generation, "正在翻译字幕", true)
				if err := translate(ctx, profile, event.Cues); err != nil {
					s.fail(ctx, generation, err.Error())
					return
				}
			}
			s.mu.Lock()
			if s.generation != generation {
				s.mu.Unlock()
				return
			}
			if !cached {
				s.cache.Cues = mergeSubtitleCues(s.cache.Cues, event.Cues, event.StartMS)
				s.cache.Ranges = append(s.cache.Ranges, [2]int64{event.StartMS, event.EndMS})
				sort.Slice(s.cache.Cues, func(i, j int) bool { return s.cache.Cues[i].StartMS < s.cache.Cues[j].StartMS })
			}
			s.state.Cues = append([]Cue{}, s.cache.Cues...)
			s.state.ProcessedMS = event.EndMS
			s.state.Message = "字幕已就绪"
			data, _ := json.Marshal(s.cache)
			// Hold the generation lock through the atomic cache replacement.
			if err := os.WriteFile(cachePath+".tmp", data, 0600); err == nil {
				if err = os.Rename(cachePath+".tmp", cachePath); err != nil {
					diagnostics.Event("subtitle.cache.error", map[string]any{"operation": "replace"})
				}
			}
			s.mu.Unlock()
			if event.EndMS-event.StartMS < 29000 {
				if fullExport && exportPath != "" {
					s.finishExport(ctx, generation, exportPath, exportBilingual, 0)
				} else {
					s.update(generation, "字幕已生成", false)
				}
				return
			}
			if !fullExport && !s.awaitBudget(ctx, event.EndMS) {
				return
			}

		case "done":
			if fullExport && exportPath != "" {
				s.finishExport(ctx, generation, exportPath, exportBilingual, 0)
			} else {
				s.update(generation, "字幕已生成", false)
			}
			return
		}
	}
	if ctx.Err() == nil {
		s.fail(ctx, generation, "识别进程意外结束")
	}
}
