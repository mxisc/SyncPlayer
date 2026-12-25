package main

import (
	"context"
	"errors"
	"github.com/wailsapp/wails/v2/pkg/options"
	wr "github.com/wailsapp/wails/v2/pkg/runtime"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syncplayer/internal/applayout"
	"syncplayer/internal/deovr"
	"syncplayer/internal/device"
	"syncplayer/internal/diagnostics"
	"syncplayer/internal/handy"
	"syncplayer/internal/library"
	"syncplayer/internal/mcpserver"
	"syncplayer/internal/media"
	"syncplayer/internal/player"
	"syncplayer/internal/playhistory"
	"syncplayer/internal/script"
	"syncplayer/internal/subtitles"
	"time"
)

type App struct {
	seekToastMu         sync.Mutex
	seekToastGeneration uint64
	fullscreenRestore   fullscreenWindowRestore
	historyPath         string
	historyMu           sync.Mutex
	history             *playhistory.Session
	historyStop         chan struct{}
	historyDone         chan struct{}
	ctx                 context.Context
	device              *device.Controller
	handy               *handy.Client
	deviceMode          string
	mu                  sync.Mutex
	modeMu              sync.Mutex
	outputMu            sync.Mutex
	syncSource          string
	audioPath           string
	audioAnalyzedPath   string
	audioDeoSource      string
	audioGeneration     uint64
	audioCancel         context.CancelFunc
	audioSync           media.AudioSync
	script              script.Script
	media               *media.Server
	lastCycle           int
	cycleUntil          time.Time
	fastOutput          bool
	subtitles           *subtitles.Service
	player              *player.Player
	deo                 *deovr.Client
	playbackMode        string
	audioOnly           bool
	mediaLoaded         bool
	libraryOpen         bool
	deoScriptSource     string
	deoItemID           string
	deoMediaPath        string
	vrSubtitlePath      string
	library             *library.Store
	deoConnectionMode   string
	deoAutoCancel       context.CancelFunc
	deoAutoDone         chan struct{}
	launchMu            sync.Mutex
	pendingLaunchPath   string
	mcp                 *mcpserver.Server
}

func NewApp() (*App, error) {
	server, e := media.New()
	if e != nil {
		return nil, e
	}
	exe, e := os.Executable()
	if e != nil {
		server.Close()
		return nil, e
	}
	layout := applayout.Resolve(exe)
	a := &App{device: device.New(), media: server, lastCycle: -1, subtitles: subtitles.New(layout.Root, layout.Data), player: player.New(layout.Root, layout.Data), playbackMode: "mpv", deoConnectionMode: "remote"}
	a.handy = handy.New()
	a.historyPath = filepath.Join(layout.Data, playhistory.Filename)
	a.deviceMode = "bluetooth"
	a.library = library.New(filepath.Join(filepath.Dir(exe), "settings", "library.json"))
	a.media.SetVRStorePath(filepath.Join(filepath.Dir(exe), "settings", "vr-formats.json"))
	a.deo = deovr.New(func(reason string) {
		if reason == "disconnect" || reason == "video.changed" {
			a.mu.Lock()
			if reason == "disconnect" || a.deoScriptSource != a.deo.Snapshot().Source {
				a.script = script.Script{}
				a.deoScriptSource = ""
			}
			if reason == "disconnect" || a.audioDeoSource != a.deo.Snapshot().Source {
				a.setAudioMediaLocked("", "")
			}
			a.deoItemID = ""
			a.deoMediaPath = ""
			a.mu.Unlock()
		}
		go a.Stop()
	})
	return a, nil
}
func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	a.startPlaybackHistory()
	a.startMCP()
	diagnostics.Event("app.ui_ready", nil)
}
func (a *App) shutdown(ctx context.Context) {
	diagnostics.Event("app.shutdown.begin", nil)
	a.stopMCP()
	if a.historyStop != nil {
		close(a.historyStop)
		<-a.historyDone
	}
	a.stopDeoAuto()
	a.mu.Lock()
	a.setAudioMediaLocked("", "")
	a.mu.Unlock()
	a.subtitles.Stop()
	a.subtitles.StopExternalTranslation()
	a.subtitles.CancelRuntimeDownload()
	a.library.Cancel()
	a.deo.Disconnect()
	a.player.Close()
	a.device.Disconnect()
	a.handy.Close()
	a.media.Close()
	diagnostics.Event("app.shutdown.end", nil)
}
func (a *App) Connect(address string) error {
	a.mu.Lock()
	mode := a.deviceMode
	a.mu.Unlock()
	if mode != "bluetooth" {
		return errors.New("请先选择蓝牙模式")
	}
	return a.device.Connect(address)
}
func (a *App) DiscoverDevices() ([]device.DiscoveredDevice, error) { return a.device.Discover() }
func (a *App) ConnectDevice(name, identity string) error {
	a.mu.Lock()
	mode := a.deviceMode
	a.mu.Unlock()
	if mode != "bluetooth" {
		return errors.New("请先选择蓝牙模式")
	}
	return a.device.ConnectDevice(name, identity)
}
func (a *App) Disconnect() error { return errors.Join(a.device.Disconnect(), a.handy.Disconnect()) }
func (a *App) DeviceState() device.State {
	a.mu.Lock()
	mode := a.deviceMode
	a.mu.Unlock()
	if mode == "internet" {
		s := a.handy.State()
		return device.State{Connected: s.Connected, Message: s.Message, Kind: "handy-internet"}
	}
	return a.device.State()
}
func (a *App) SetDeviceMode(mode string) error {
	if mode != "bluetooth" && mode != "internet" {
		return errors.New("设备连接方式无效")
	}
	if e := a.Disconnect(); e != nil {
		return e
	}
	a.mu.Lock()
	a.deviceMode = mode
	a.mu.Unlock()
	return nil
}
func (a *App) ConnectHandy(key string) error {
	a.mu.Lock()
	mode := a.deviceMode
	a.mu.Unlock()
	if mode != "internet" {
		return errors.New("请先选择互联网模式")
	}
	if err := a.handy.Connect(key); err != nil {
		return err
	}
	path, err := handyKeyPath()
	if err == nil {
		err = handy.SaveKey(path, []byte(strings.TrimSpace(key)))
	}
	if err != nil {
		a.handy.Disconnect()
		return errors.New("Handy key 保存失败")
	}
	return nil
}

func handyKeyPath() (string, error) {
	exe, err := os.Executable()
	return filepath.Join(filepath.Dir(exe), "settings", "handy-key.bin"), err
}

func (a *App) SavedHandyKey() (string, error) {
	path, err := handyKeyPath()
	if err != nil {
		return "", errors.New("Handy key 无法读取")
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return "", nil
	}
	data, err := handy.LoadKey(path)
	if err != nil {
		return "", err
	}
	return string(data), nil
}
func (a *App) Stop() error {
	a.outputMu.Lock()
	defer a.outputMu.Unlock()
	return a.stopOutput()
}

func (a *App) stopOutput() error {
	a.mu.Lock()
	a.lastCycle = -1
	a.cycleUntil = time.Time{}
	a.fastOutput = false
	a.mu.Unlock()
	return errors.Join(a.device.Stop(), a.handy.Stop())
}
func (a *App) Level(level int, mode string) error { return a.device.Level(level, mode) }
func (a *App) TimedTest(level int, mode string, seconds float64) error {
	return a.device.TimedTest(level, mode, seconds)
}

func (a *App) TestHandyPosition(position int) error {
	if a.DeviceState().Kind != "handy-bluetooth" {
		return errors.New("请先连接 Handy 蓝牙")
	}
	s := a.PlaybackState()
	if s.Loaded && !s.Paused {
		return errors.New("请先暂停播放")
	}
	return a.device.TestHandyPosition(position)
}
func (a *App) TickDeo(offset int64, stroke, vibration bool) error {
	if !a.isDeo() {
		return errors.New("当前不是 DeoVR 模式")
	}
	state := a.deo.Snapshot()
	ms := int64(math.Round(state.Time*1000)) + offset
	if ms < 0 {
		ms = 0
	}
	return a.Tick(ms, stroke, vibration)
}
func (a *App) Tick(ms int64, stroke bool, vibration bool) error {
	a.outputMu.Lock()
	defer a.outputMu.Unlock()
	if ms < 0 {
		return errors.New("播放参数无效")
	}

	rate := 1.0
	a.mu.Lock()
	vr := a.playbackMode == "deovr"

	matchedSource := a.deoScriptSource
	deviceMode := a.deviceMode
	actions := a.script
	audioMode := a.syncSource == "audio"
	audio := a.audioSync
	if audioMode {
		matchedSource = a.audioDeoSource
		actions = audio.Motion
	}
	a.mu.Unlock()
	if vr {
		state := a.deo.Snapshot()
		if matchedSource != state.Source || !state.Connected || !state.Loaded || state.Paused || state.Seeking || state.Buffering {
			return a.stopOutput()
		}
		rate = state.Rate
		if rate <= 0 {
			return a.stopOutput()
		}
	}
	if deviceMode == "internet" {
		active := stroke && len(actions.Actions) > 1 && ms < actions.Actions[len(actions.Actions)-1].At
		a.outputMu.Unlock()
		err := a.handy.Tick(actions, ms, rate, active)
		a.outputMu.Lock()
		return err
	}
	if a.device.State().Kind == "handy-bluetooth" {
		if !stroke || len(actions.Actions) < 2 {
			return a.device.Stop()
		}
		if ms >= actions.Actions[len(actions.Actions)-1].At {
			return a.device.FinishHandyScript()
		}
		return a.device.FollowScript(actions.Actions, ms, rate)
	}
	if audioMode {
		level := audio.Level(ms)
		vibrationLevel, strokeLevel := 0, 0
		if vibration {
			vibrationLevel = level
		}
		if stroke {
			strokeLevel = level
		}
		if err := a.device.Vibration(vibrationLevel); err != nil {
			return err
		}
		return a.device.Motion(strokeLevel, "stroke")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	vibrationLevel := 0
	if vibration {
		vibrationLevel = actions.Level(ms)
	}
	if e := a.device.Vibration(vibrationLevel); e != nil {
		return e
	}
	if !stroke {
		a.lastCycle = -1
		a.cycleUntil = time.Time{}
		a.fastOutput = false
		return a.device.StopStroke()
	}
	i, cycle, ok := actions.CycleAt(ms)
	if ok && float64(cycle.End-cycle.Start)/rate < script.CycleMS[10] {
		if i != a.lastCycle || !a.fastOutput {
			diagnostics.Event("playback.cycle.saturated", map[string]any{"index": i, "script_period_ms": cycle.End - cycle.Start, "level": 10})
		}
		a.lastCycle = i
		a.fastOutput = true
		a.cycleUntil = time.Time{}
		return a.device.Motion(10, "stroke")
	}
	wasFast := a.fastOutput
	if wasFast {
		a.fastOutput = false
		a.lastCycle = -1
		if e := a.device.StopStroke(); e != nil {
			return e
		}
	}
	// Complete an already-started stroke before considering another cycle.
	if time.Now().Before(a.cycleUntil) {
		return a.device.CycleHeartbeat()
	}
	if !ok || i == a.lastCycle {
		return nil
	}
	a.lastCycle = i
	// On seeking/resuming mid-cycle, wait for the next boundary rather than
	// executing a shortened stroke from an unknown physical position.
	if !wasFast && float64(ms-cycle.Start)/rate > 150 {
		return nil
	}
	level := script.SelectLevel(int64(float64(cycle.End-cycle.Start)/rate), 10)
	runMS := script.CycleMS[level]
	diagnostics.Event("playback.cycle", map[string]any{"index": i, "script_start_ms": cycle.Start, "script_period_ms": cycle.End - cycle.Start, "level": level, "run_ms": runMS, "too_fast": runMS > float64(cycle.End-cycle.Start)})
	if e := a.device.BeginCycle(level, runMS/1000); e != nil {
		return e
	}
	a.cycleUntil = time.Now().Add(time.Duration(runMS * float64(time.Millisecond)))
	return nil
}

func (a *App) FinishPlaybackOutput() error {
	a.outputMu.Lock()
	defer a.outputMu.Unlock()
	if a.DeviceState().Kind == "handy-bluetooth" {
		return a.device.FinishHandyScript()
	}
	return a.stopOutput()
}
func (a *App) OpenScript() (result map[string]interface{}, err error) {
	diagnostics.Event("script.select.begin", nil)
	defer func() {
		diagnostics.Event("script.select.end", map[string]any{"error": err, "selected": result != nil})
	}()
	p, e := wr.OpenFileDialog(a.ctx, wr.OpenDialogOptions{Title: "选择 funscript", Filters: []wr.FileFilter{{DisplayName: "Funscript", Pattern: "*.funscript"}}})
	if e != nil || p == "" {
		return nil, e
	}
	data, e := os.ReadFile(p)
	if e != nil {
		return nil, e
	}
	s, e := script.Parse(data)
	if e != nil {
		return nil, e
	}
	a.Stop()
	a.mu.Lock()
	a.script = s
	if a.playbackMode == "deovr" {
		a.deoScriptSource = a.deo.Snapshot().Source
	}
	a.mu.Unlock()
	diagnostics.Event("script.loaded", map[string]any{"actions": len(s.Actions), "duration_ms": s.Actions[len(s.Actions)-1].At})
	return map[string]interface{}{"name": filepath.Base(p), "actions": len(s.Actions), "duration": s.Actions[len(s.Actions)-1].At, "points": s.Actions}, nil
}

type VideoSelection struct {
	Kind    string                 `json:"kind"`
	Name    string                 `json:"name"`
	URL     string                 `json:"url"`
	ItemID  string                 `json:"item_id,omitempty"`
	Script  map[string]interface{} `json:"script"`
	Warning string                 `json:"warning"`
}

func (a *App) SetInitialLaunchArgs(args []string, workingDir string) {
	if path := resolveLaunchMedia(args, workingDir); path != "" {
		a.launchMu.Lock()
		a.pendingLaunchPath = path
		a.launchMu.Unlock()
	}
}

func (a *App) onSecondInstance(data options.SecondInstanceData) {
	if a.ctx != nil {
		wr.WindowUnminimise(a.ctx)
		wr.WindowShow(a.ctx)
	}
	path := resolveLaunchMedia(data.Args, data.WorkingDirectory)
	if path == "" {
		return
	}
	a.launchMu.Lock()
	a.pendingLaunchPath = path
	a.launchMu.Unlock()
	diagnostics.Event("app.second_instance.open", map[string]any{"extension": filepath.Ext(path)})
	if a.ctx != nil {
		wr.EventsEmit(a.ctx, "launch:open-media")
	}
}

func (a *App) ConsumeLaunchMedia() (*VideoSelection, error) {
	a.launchMu.Lock()
	path := a.pendingLaunchPath
	a.pendingLaunchPath = ""
	a.launchMu.Unlock()
	if path == "" {
		return nil, nil
	}
	return a.loadVideo(path)
}

func (a *App) OpenVideo() (result *VideoSelection, err error) {
	diagnostics.Event("video.select.begin", nil)
	defer func() { diagnostics.Event("video.select.end", map[string]any{"error": err, "selected": result != nil}) }()
	videoPattern := "*.mp4;*.webm;*.mkv;*.mov;*.avi;*.m4v;*.wmv;*.ts;*.mts;*.m2ts"
	audioPattern := "*.mp3;*.wav;*.flac;*.m4a;*.ogg;*.opus;*.aac;*.wma;*.aiff;*.aif"
	options := wr.OpenDialogOptions{Title: "选择媒体", Filters: []wr.FileFilter{{DisplayName: "视频和音声", Pattern: videoPattern + ";" + audioPattern}, {DisplayName: "音声", Pattern: audioPattern}, {DisplayName: "视频", Pattern: videoPattern}}}
	if a.isDeo() {
		options.Title = "选择视频"
		options.Filters = []wr.FileFilter{{DisplayName: "视频", Pattern: videoPattern}}
	}
	p, e := wr.OpenFileDialog(a.ctx, options)
	if e != nil || p == "" {
		return nil, e
	}
	return a.loadVideo(p)
}
func (a *App) loadVideo(p string) (*VideoSelection, error) {
	vr := a.isDeo()
	audio := library.IsAudio(p)
	if vr && audio {
		return nil, errors.New("音声请使用本地播放")
	}
	a.Stop()
	a.mu.Lock()
	a.script = script.Script{}
	a.deoScriptSource = ""
	a.setAudioMediaLocked("", "")
	a.mu.Unlock()
	ext := strings.ToLower(filepath.Ext(p))
	if (ext == ".ts" || ext == ".mts" || ext == ".m2ts") && !library.IsTransportStream(p) {
		diagnostics.Event("video.invalid_transport", nil)
		return nil, errors.New("此文件未识别为 TS 视频，可能是 TypeScript 源码或文件不完整")
	}
	selection := &VideoSelection{Name: filepath.Base(p), URL: "mpv", Kind: "video"}
	if audio {
		selection.Kind = "audio"
	}
	data, e := os.ReadFile(library.ScriptPath(p))
	if e == nil {
		s, parseErr := script.Parse(data)
		if parseErr == nil {
			a.mu.Lock()
			a.script = s
			a.mu.Unlock()
			selection.Script = map[string]interface{}{"name": filepath.Base(library.ScriptPath(p)), "points": s.Actions}
		} else {
			selection.Warning = "同名脚本无法解析，设备同步已关闭"
		}
	} else if !os.IsNotExist(e) {
		selection.Warning = "同名脚本无法读取，设备同步已关闭"
	}
	var loadErr error
	if vr {
		var streamURL string
		streamURL, loadErr = a.media.Select(p)
		if loadErr == nil {
			loadErr = a.deo.Load(streamURL, filepath.Base(p), p)
		}
	} else {
		loadErr = a.player.Load(p)
	}
	if loadErr != nil {
		a.mu.Lock()
		a.script = script.Script{}
		a.deoScriptSource = ""
		a.mu.Unlock()
		return nil, loadErr
	}
	a.subtitles.Select(p)
	if !vr {
		if srtPath := subtitles.ExternalPathForMedia(p); srtPath != "" {
			if info, statErr := os.Stat(srtPath); statErr == nil && !info.IsDir() {
				_, loadErr := a.subtitles.LoadExternal(srtPath)
				diagnostics.Event("subtitle.external.auto", map[string]any{"loaded": loadErr == nil})
			}
		}
	}
	a.mu.Lock()
	if a.playbackMode == "mpv" {
		a.setAudioMediaLocked(p, "")
	} else {
		a.deoScriptSource = a.deo.Snapshot().Source
	}
	a.audioOnly = audio
	a.mediaLoaded = true
	a.mu.Unlock()
	if !a.isDeo() {
		a.player.Visible(!audio)
	}
	diagnostics.Event("library.video.loaded", map[string]any{"has_script": selection.Script != nil, "script_warning": selection.Warning != ""})
	return selection, nil
}
func (a *App) LibraryState() library.State { return a.library.Snapshot() }
func (a *App) ScanLibrary(choose bool) (*library.State, error) {
	dir := a.library.Snapshot().Directory
	if choose {
		selected, e := wr.OpenDirectoryDialog(a.ctx, wr.OpenDialogOptions{Title: "选择媒体目录"})
		if e != nil || selected == "" {
			return nil, e
		}
		dir = selected
	}
	if dir == "" {
		return nil, errors.New("请先选择目录")
	}
	diagnostics.Event("library.scan.begin", nil)
	s, e := a.library.Scan(dir)
	if e == nil && a.isDeo() && a.media.Address() != "" {
		a.refreshDeoCatalog()
	}
	diagnostics.Event("library.scan.end", map[string]any{"items": len(s.Items), "skipped": s.Skipped, "failed": e != nil})
	if e != nil {
		return nil, e
	}
	return &s, nil
}
func (a *App) CancelLibraryScan() { a.library.Cancel() }
func (a *App) OpenLibraryVideo(id string) (*VideoSelection, error) {
	p, e := a.library.Path(id)
	if e != nil {
		return nil, e
	}
	if a.isDeo() {
		a.mu.Lock()
		a.vrSubtitlePath = p
		a.mu.Unlock()
	}
	return a.loadVideo(p)
}

func (a *App) PlaybackLayout(x, y, w, h, viewport, overlay float64) error {
	if a.isDeo() {
		return nil
	}
	err := a.player.Layout(x, y, w, h, viewport, overlay)
	a.mu.Lock()
	show := a.playbackMode == "mpv" && a.mediaLoaded && !a.audioOnly && !a.libraryOpen
	a.mu.Unlock()
	a.player.Visible(show)
	return err
}
func (a *App) isDeo() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.playbackMode == "deovr" }
func (a *App) SetLibraryExpanded(expanded bool) {
	a.mu.Lock()
	a.libraryOpen = expanded
	show := a.playbackMode == "mpv" && a.mediaLoaded && !a.audioOnly && !expanded
	a.mu.Unlock()
	a.player.Visible(show)
}
func (a *App) SetPlaybackMode(mode string) error {
	if mode != "mpv" && mode != "deovr" {
		return errors.New("播放模式无效")
	}
	a.modeMu.Lock()
	defer a.modeMu.Unlock()
	a.stopDeoAuto()
	a.mu.Lock()
	prevMode := a.playbackMode
	target := a.deoConnectionMode
	a.mu.Unlock()
	a.media.Close()
	if mode == "deovr" && target == "remote" {
		if err := a.media.StartLAN(); err != nil {
			if prevMode == "deovr" {
				a.startDeoAuto()
			}
			return err
		}
		a.refreshDeoCatalog()
	}

	a.Stop()
	a.subtitles.Stop()
	a.subtitles.StopExternalTranslation()
	a.subtitles.CancelRuntimeDownload()
	a.player.Command("set_property", "pause", true)
	a.deo.Disconnect()
	a.mu.Lock()
	a.playbackMode = mode
	a.audioOnly = false
	a.mediaLoaded = false
	a.deoItemID = ""
	a.deoMediaPath = ""
	a.setAudioMediaLocked("", "")
	a.mu.Unlock()
	a.player.Visible(false)
	if mode == "deovr" {
		a.startDeoAuto()
	}
	diagnostics.Event("playback.backend", map[string]any{"mode": mode})
	return nil
}
func (a *App) ConnectDeo(host string) error {
	a.modeMu.Lock()
	defer a.modeMu.Unlock()
	if !a.isDeo() {
		return errors.New("请先选择 DeoVR 模式")
	}
	a.stopDeoAuto()
	if err := a.deo.Connect(host); err != nil {
		a.startDeoAuto()
		return err
	}
	return nil
}

// FollowDeoMedia loads only the adjacent script; DeoVR keeps control of playback.
func (a *App) FollowDeoMedia(source string) *VideoSelection {
	result := &VideoSelection{Kind: "video", URL: source}
	if !a.isDeo() {
		return result
	}
	a.Stop()
	a.mu.Lock()
	a.script = script.Script{}
	a.deoScriptSource = ""
	a.deoItemID = ""
	a.deoMediaPath = ""
	a.setAudioMediaLocked("", "")
	a.mu.Unlock()
	reported := a.deo.ReportedPath(source)
	itemID := a.media.ResolveID(reported)
	path := a.media.Resolve(reported)
	if path == "" && a.deo.IsLocal() {
		path = a.deo.LocalFile(source)
	}
	if path == "" {
		raw := reported
		if u, err := url.Parse(raw); err == nil {
			raw = u.Path
		}
		path = a.library.UniqueName(filepath.Base(strings.ReplaceAll(raw, "\\", "/")))
	}
	if itemID == "" && path != "" {
		for _, item := range a.library.Snapshot().Items {
			if item.Kind == "audio" {
				continue
			}
			if p, err := a.library.Path(item.ID); err == nil && strings.EqualFold(filepath.Clean(p), filepath.Clean(path)) {
				itemID = item.ID
				break
			}
		}
	}
	if path == "" {
		result.Warning = "未找到本地视频路径，设备动作已停止"
		return result
	}
	result.Name = filepath.Base(path)
	result.ItemID = itemID
	a.mu.Lock()
	if a.playbackMode == "deovr" && a.deo.Snapshot().Source == source {
		a.deoItemID = itemID
		a.deoMediaPath = path
		a.vrSubtitlePath = ""
		a.setAudioMediaLocked(path, source)
	}
	a.mu.Unlock()
	data, err := os.ReadFile(library.ScriptPath(path))
	if err != nil {
		result.Warning = "未找到同名脚本，设备动作已停止"
		if !os.IsNotExist(err) {
			result.Warning = "同名脚本无法读取，设备动作已停止"
		}
		diagnostics.Event("deovr.script.match", map[string]any{"matched": false, "unreadable": !os.IsNotExist(err)})
		return result
	}
	s, err := script.Parse(data)
	if err != nil {
		result.Warning = "同名脚本无法解析，设备动作已停止"
		return result
	}
	a.mu.Lock()
	if a.playbackMode == "deovr" && a.deo.Snapshot().Source == source {
		a.script = s
		a.deoScriptSource = source
		result.Script = map[string]interface{}{"name": filepath.Base(library.ScriptPath(path)), "points": s.Actions}
	}
	a.mu.Unlock()
	diagnostics.Event("deovr.script.match", map[string]any{"matched": result.Script != nil, "actions": len(s.Actions)})
	return result
}
func (a *App) DisconnectDeo() { a.stopDeoAuto(); a.deo.Disconnect() }
func (a *App) PlaybackState() deovr.State {
	if a.isDeo() {
		s := a.deo.Snapshot()
		s.SyncEnabled = s.Connected
		s.Fullscreen = a.fullscreenState()
		return s
	}
	return deovr.State{State: a.player.Snapshot(), Rate: 1, Fullscreen: a.fullscreenState()}
}
func (a *App) PlaybackPause(paused bool) error {
	if paused {
		a.Stop()
	}
	if a.isDeo() {
		return a.deo.Pause(paused)
	}
	return a.player.Command("set_property", "pause", paused)
}
func (a *App) PlaybackSeek(seconds float64) error {
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 {
		return errors.New("跳转时间无效")
	}
	a.Stop()
	if a.isDeo() {
		return a.deo.Seek(seconds)
	}
	diagnostics.Event("mpv.seek.begin", map[string]any{"target_ms": math.Round(seconds * 1000)})
	err := a.player.Seek(seconds)
	diagnostics.Event("mpv.seek.end", map[string]any{"target_ms": math.Round(seconds * 1000), "actual_ms": math.Round(a.player.Snapshot().Time * 1000), "error": err})
	return err
}
func (a *App) PlaybackVolume(volume float64) error {
	if a.isDeo() {
		return errors.New("请在 DeoVR 中调整音量")
	}
	return a.player.Command("set_property", "volume", volume)
}
func (a *App) PlaybackSubtitle(text string) error {
	if a.isDeo() {
		return nil
	}
	return a.player.Subtitle(text)
}
func (a *App) PlaybackExternalSubtitle(original, translation, position string) error {
	if a.isDeo() {
		return nil
	}
	return a.player.ExternalSubtitle(original, translation, position)
}
func (a *App) OpenSubtitle() (*subtitles.ExternalState, error) {
	if a.isDeo() {
		return nil, errors.New("DeoVR 模式暂不支持外挂字幕")
	}
	p, e := wr.OpenFileDialog(a.ctx, wr.OpenDialogOptions{
		Title:   "选择字幕",
		Filters: []wr.FileFilter{{DisplayName: "SRT 字幕", Pattern: "*.srt"}},
	})
	if e != nil || p == "" {
		return nil, e
	}
	state, err := a.subtitles.LoadExternal(p)
	if err != nil {
		return nil, err
	}
	return &state, nil
}
func (a *App) ClearExternalSubtitle() subtitles.ExternalState {
	return a.subtitles.ClearExternal()
}
func (a *App) ExternalSubtitleState() subtitles.ExternalState {
	return a.subtitles.ExternalSnapshot()
}
func (a *App) StopExternalTranslation() {
	a.subtitles.StopExternalTranslation()
}
func (a *App) TranslateExternalSubtitle(key string) error {
	if a.isDeo() {
		return errors.New("DeoVR 模式暂不支持外挂字幕")
	}
	return a.subtitles.TranslateExternal(key)
}

func (a *App) PlaybackSeekToast(forward bool) error {
	if a.isDeo() {
		return nil
	}
	a.seekToastMu.Lock()
	defer a.seekToastMu.Unlock()
	a.seekToastGeneration++
	generation := a.seekToastGeneration
	icon := `m 12 0 l 0 8 12 16 m 25 0 l 13 8 25 16`
	if forward {
		icon = `m 0 0 l 12 8 0 16 m 13 0 l 25 8 13 16`
	}
	const id = 41
	// Anchor both drawings by their top-left corners on the same canvas.
	box := `{\an7\pos(607,338)\p1\bord1\shad0\1c&H1D1410&\1a&H55&\3c&HFFFFFF&\3a&HC0&}m 0 0 l 66 0 66 44 0 44`
	symbol := `{\an7\pos(627.5,352)\p1\bord0\shad0\1c&HFFFFFF&\1a&H00&}` + icon
	err := a.player.Command("osd-overlay", id, "ass-events", box+"\n"+symbol, 1280, 720)
	time.AfterFunc(850*time.Millisecond, func() {
		a.seekToastMu.Lock()
		defer a.seekToastMu.Unlock()
		if generation == a.seekToastGeneration {
			_ = a.player.Command("osd-overlay", id, "none", "")
		}
	})
	return err
}
func (a *App) PlaybackFullscreen(full bool) {
	a.setPlaybackFullscreen(full)
}

func (a *App) PlaybackCursorHidden(hidden bool) { a.player.CursorHidden(hidden) }

func (a *App) StartSubtitles(key, language string, position int64, lowSpeech bool) error {
	if a.isDeo() {
		return errors.New("DeoVR 模式暂不支持实时翻译字幕")
	}
	return a.subtitles.Start(key, language, position, lowSpeech)
}
func (a *App) AISettings() (subtitles.AISettings, error) { return a.subtitles.AISettings() }
func (a *App) FetchAIModels(provider string) ([]string, error) {
	return a.subtitles.FetchAIModels(provider)
}
func (a *App) SaveAIProfile(profile subtitles.AIProfile, key string) (subtitles.AISettings, error) {
	return a.subtitles.SaveAIProfile(profile, key)
}
func (a *App) DeleteAIKey(provider string) (subtitles.AISettings, error) {
	return a.subtitles.DeleteAIKey(provider)
}
func (a *App) StopSubtitles()                               { a.subtitles.Stop() }
func (a *App) ResetSubtitleCache() error                    { return a.subtitles.ResetCache() }
func (a *App) SubtitleState(position int64) subtitles.State { return a.subtitles.Snapshot(position) }
func (a *App) SubtitleRuntimeStatus() subtitles.RuntimeStatus {
	return a.subtitles.RuntimeStatus()
}
func (a *App) DownloadSubtitleRuntime(component string) error {
	return a.subtitles.DownloadRuntime(component)
}
func (a *App) CancelSubtitleRuntimeDownload() {
	a.subtitles.CancelRuntimeDownload()
}

type VRSubtitleTarget struct {
	Name             string `json:"name"`
	Selected         bool   `json:"selected"`
	HasSRT           bool   `json:"has_srt"`
	HasTranslatedSRT bool   `json:"has_translated_srt"`
}

func (a *App) resolveVRSubtitlePath() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.vrSubtitlePath != "" {
		return a.vrSubtitlePath
	}
	return a.deoMediaPath
}

func isRegularFile(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func vrSubtitleTargetFor(p string) VRSubtitleTarget {
	if p == "" {
		return VRSubtitleTarget{}
	}
	return VRSubtitleTarget{
		Name:             filepath.Base(p),
		Selected:         true,
		HasSRT:           isRegularFile(subtitles.ExternalPathForMedia(p)),
		HasTranslatedSRT: isRegularFile(subtitles.TranslatedSRTPathForMedia(p)),
	}
}

func (a *App) VRSubtitleTarget() VRSubtitleTarget {
	return vrSubtitleTargetFor(a.resolveVRSubtitlePath())
}

func (a *App) SelectVRSubtitleLibraryVideo(id string) (VRSubtitleTarget, error) {
	p, err := a.library.Path(id)
	if err != nil {
		return VRSubtitleTarget{}, err
	}
	a.mu.Lock()
	a.vrSubtitlePath = p
	a.mu.Unlock()
	return a.VRSubtitleTarget(), nil
}

func (a *App) GenerateVRSubtitles(key, language string, lowSpeech, bilingual bool) error {
	p := a.resolveVRSubtitlePath()
	if p == "" {
		return errors.New("请先选择视频")
	}
	return a.subtitles.GenerateSRT(p, key, language, lowSpeech, bilingual)
}

func (a *App) TranslateVRSRT(key string, bilingual bool) (bool, error) {
	p := a.resolveVRSubtitlePath()
	if p == "" {
		return false, errors.New("请先选择视频")
	}
	srtPath := subtitles.ExternalPathForMedia(p)
	if !isRegularFile(srtPath) {
		chosen, err := wr.OpenFileDialog(a.ctx, wr.OpenDialogOptions{
			Title:            "选择字幕",
			DefaultDirectory: filepath.Dir(p),
			Filters:          []wr.FileFilter{{DisplayName: "SRT 字幕", Pattern: "*.srt"}},
		})
		if err != nil || chosen == "" {
			return false, err
		}
		srtPath = chosen
	}
	if err := a.subtitles.TranslateAndExportExternalSRT(p, srtPath, key, bilingual); err != nil {
		return false, err
	}
	return true, nil
}

func (a *App) ExportCurrentSubtitles(bilingual bool) (string, error) {
	return a.subtitles.ExportCurrentSRT(bilingual)
}

type PlaybackSnapshot struct {
	TimeMS           float64 `json:"time_ms"`
	DurationMS       float64 `json:"duration_ms"`
	Paused           bool    `json:"paused"`
	Seeking          bool    `json:"seeking"`
	ReadyState       int     `json:"ready_state"`
	NetworkState     int     `json:"network_state"`
	Armed            bool    `json:"armed"`
	Connected        bool    `json:"connected"`
	HasScript        bool    `json:"has_script"`
	StrokeEnabled    bool    `json:"stroke_enabled"`
	VibrationEnabled bool    `json:"vibration_enabled"`
	Output           int     `json:"output"`
	Mode             string  `json:"mode"`
	Cap              int     `json:"cap"`
	Offset           int     `json:"offset"`
	ErrorCode        int     `json:"error_code"`
	Message          string  `json:"message"`
}

func (a *App) ReportPlayback(event string, s PlaybackSnapshot) {
	switch event {
	case "play", "playing", "pause", "seeking", "seeked", "ended", "waiting", "error", "loadedmetadata", "parameters", "snapshot", "js_error", "sync.attached", "input_error", "cursor_error":
	default:
		return
	}
	if len(s.Message) > 2000 {
		s.Message = s.Message[:2000]
	}
	diagnostics.Event("playback."+event, map[string]any{"snapshot": s, "time_ms": s.TimeMS, "message": s.Message})
}

func (a *App) refreshDeoCatalog() {
	entries := map[string]media.CatalogEntry{}
	for _, item := range a.library.Snapshot().Items {
		if item.Kind == "audio" {
			continue
		}
		if path, err := a.library.Path(item.ID); err == nil {
			entries[item.ID] = media.CatalogEntry{Name: item.Name, Path: path}
		}
	}
	a.media.SetCatalog(entries)
}
func (a *App) DeoMediaAddress() string {
	if !a.isDeo() {
		return ""
	}
	return a.media.Address()
}

func (a *App) CopyDeoMediaAddress() {
	if address := a.DeoMediaAddress(); address != "" {
		wr.ClipboardSetText(a.ctx, address)
	}
}

func (a *App) DeoCatalogVRFormats() []media.VRFormatInfo {
	items := a.media.CatalogVRFormats()
	if len(items) == 0 && len(a.library.Snapshot().Items) > 0 {
		a.refreshDeoCatalog()
		items = a.media.CatalogVRFormats()
	}
	return items
}

func (a *App) DeoCurrentItemID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.deoItemID
}

func (a *App) DeoVRFormat(id string) (media.VRFormatInfo, error) {
	if id == "" {
		a.mu.Lock()
		id = a.deoItemID
		a.mu.Unlock()
	}
	if id == "" {
		return media.VRFormatInfo{}, errors.New("未选择视频")
	}
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return a.media.ItemVRFormat(ctx, id)
}
