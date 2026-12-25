package main

import (
	"errors"
	"math"
	"os"
	"strings"
	"syncplayer/internal/diagnostics"
	"syncplayer/internal/mcpserver"
	"syncplayer/internal/script"

	wr "github.com/wailsapp/wails/v2/pkg/runtime"
)

func mcpListenAddr() string {
	if addr := strings.TrimSpace(os.Getenv("SYNCPLAYER_MCP_ADDR")); addr != "" {
		return addr
	}
	return mcpserver.DefaultAddr
}

func (a *App) startMCP() {
	srv := mcpserver.New(&mcpAdapter{app: a})
	if err := srv.Start(mcpListenAddr()); err != nil {
		diagnostics.Event("mcp.start.error", map[string]any{"error": err.Error()})
		return
	}
	a.mu.Lock()
	a.mcp = srv
	a.mu.Unlock()
}

func (a *App) stopMCP() {
	a.mu.Lock()
	srv := a.mcp
	a.mcp = nil
	a.mu.Unlock()
	if srv != nil {
		_ = srv.Close()
	}
}

type mcpAdapter struct {
	app *App
}

func (m *mcpAdapter) Status() mcpserver.StatusSnapshot {
	a := m.app
	var out mcpserver.StatusSnapshot

	a.mu.Lock()
	deviceMode := a.deviceMode
	playbackMode := a.playbackMode
	deoConnMode := a.deoConnectionMode
	syncSource := a.syncSource
	a.mu.Unlock()

	if syncSource == "" {
		syncSource = "script"
	}

	dev := a.DeviceState()
	out.Device.Connected = dev.Connected
	out.Device.Kind = dev.Kind
	out.Device.Mode = deviceMode
	out.Device.Message = dev.Message

	pb := a.PlaybackState()
	if playbackMode == "deovr" {
		out.Playback.Mode = "vr"
		out.Playback.DeoConnectionMode = deoConnMode
		out.Playback.Connected = pb.Connected
		out.Playback.SyncEnabled = pb.SyncEnabled
		out.Playback.MediaAddress = a.DeoMediaAddress()
	} else {
		out.Playback.Mode = "local"
	}
	out.Playback.Loaded = pb.Loaded
	out.Playback.Paused = pb.Paused
	out.Playback.TimeSec = pb.Time
	out.Playback.DurationSec = pb.Duration
	out.Playback.Seeking = pb.Seeking
	out.Playback.Buffering = pb.Buffering
	out.Playback.Ended = pb.Ended
	out.Playback.Name = pb.Name

	out.SyncSource = syncSource

	lib := a.library.Snapshot()
	out.Library.ItemCount = len(lib.Items)
	out.Library.Scanning = lib.Scanning
	return out
}

func (m *mcpAdapter) ListLibrary(query string, limit int) (int, []mcpserver.LibraryItem) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	q := strings.ToLower(strings.TrimSpace(query))
	snap := m.app.library.Snapshot()
	total := 0
	items := make([]mcpserver.LibraryItem, 0, min(limit, len(snap.Items)))
	for _, it := range snap.Items {
		if q != "" && !strings.Contains(strings.ToLower(it.Name+" "+it.Folder), q) {
			continue
		}
		total++
		if len(items) < limit {
			items = append(items, mcpserver.LibraryItem{
				ID:        it.ID,
				Name:      it.Name,
				Folder:    it.Folder,
				Kind:      it.Kind,
				HasScript: it.HasScript,
			})
		}
	}
	return total, items
}

func (m *mcpAdapter) DiscoverDevices() ([]mcpserver.DiscoveredDevice, error) {
	found, err := m.app.DiscoverDevices()
	if err != nil {
		return nil, err
	}
	out := make([]mcpserver.DiscoveredDevice, 0, len(found))
	for _, d := range found {
		out = append(out, mcpserver.DiscoveredDevice{
			Name:     d.Name,
			Address:  d.Address,
			Identity: d.Identity,
			Signal:   int(d.Signal),
		})
	}
	return out, nil
}

func (m *mcpAdapter) ConnectDevice(mode, name, identity, key string) (string, error) {
	a := m.app
	mode = strings.TrimSpace(strings.ToLower(mode))
	if mode != "" {
		if err := a.SetDeviceMode(mode); err != nil {
			return "", err
		}
	} else {
		a.mu.Lock()
		mode = a.deviceMode
		a.mu.Unlock()
	}
	if mode == "internet" {
		k := strings.TrimSpace(key)
		if k == "" {
			saved, err := a.SavedHandyKey()
			if err != nil {
				return "", err
			}
			k = strings.TrimSpace(saved)
		}
		if k == "" {
			return "", errors.New("未提供 Handy key 且本机没有已保存的 key")
		}
		if err := a.ConnectHandy(k); err != nil {
			return "", err
		}
		return a.DeviceState().Message, nil
	}
	if strings.TrimSpace(name) == "" || strings.TrimSpace(identity) == "" {
		return "", errors.New("蓝牙连接需要提供 name 与 identity")
	}
	if err := a.ConnectDevice(name, identity); err != nil {
		return "", err
	}
	return a.DeviceState().Message, nil
}

func (m *mcpAdapter) emitMotion(payload map[string]any) {
	if m.app.ctx != nil {
		wr.EventsEmit(m.app.ctx, "mcp:motion", payload)
	}
}

func (m *mcpAdapter) DisconnectDevice() error {
	err := m.app.Disconnect()
	m.emitMotion(map[string]any{"kind": "stop"})
	return err
}

func (m *mcpAdapter) StopDevice() error {
	err := m.app.Stop()
	m.emitMotion(map[string]any{"kind": "stop"})
	return err
}

func (m *mcpAdapter) ensureDirectDeviceReady(pausePlayback bool) error {
	a := m.app
	s := a.PlaybackState()
	if s.Loaded && !s.Paused {
		if !pausePlayback {
			return errors.New("当前正在播放，请先暂停播放或传入 pause_playback=true 再发送直接控制指令")
		}
		if err := a.PlaybackPause(true); err != nil {
			return err
		}
		_ = a.Stop()
	}
	return nil
}

func (m *mcpAdapter) MoveDevice(position float64, durationMS int64, pausePlayback bool) error {
	if err := m.ensureDirectDeviceReady(pausePlayback); err != nil {
		return err
	}
	a := m.app
	st := a.DeviceState()
	if !st.Connected {
		return errors.New("当前未连接 Handy 设备")
	}
	var from float64
	var err error
	switch st.Kind {
	case "handy-bluetooth":
		from = a.device.HandyPositionPct()
		err = a.device.MoveHandy(position, durationMS)
	case "handy-internet":
		from = a.handy.LastPositionPct()
		err = a.handy.Move(position, durationMS)
	default:
		return errors.New("当前设备不支持 Handy 位置移动，请使用 device_level")
	}
	if err == nil {
		m.emitMotion(map[string]any{
			"kind": "move",
			"points": []script.Action{
				{At: 0, Pos: int(math.Round(from))},
				{At: durationMS, Pos: int(math.Round(position))},
			},
			"duration_ms": durationMS,
		})
	}
	return err
}

func (m *mcpAdapter) RunPattern(actions []script.Action, pausePlayback bool) error {
	if err := m.ensureDirectDeviceReady(pausePlayback); err != nil {
		return err
	}
	a := m.app
	st := a.DeviceState()
	if !st.Connected {
		return errors.New("当前未连接 Handy 设备")
	}
	var err error
	switch st.Kind {
	case "handy-bluetooth":
		err = a.device.RunHandyPattern(actions)
	case "handy-internet":
		err = a.handy.RunPattern(actions)
	default:
		return errors.New("当前设备不支持 Handy 动作序列，请使用 device_level")
	}
	if err == nil && len(actions) >= 2 {
		m.emitMotion(map[string]any{
			"kind":        "pattern",
			"points":      actions,
			"duration_ms": actions[len(actions)-1].At,
		})
	}
	return err
}

func (m *mcpAdapter) DeviceLevel(mode string, level int, seconds float64, pausePlayback bool) error {
	if err := m.ensureDirectDeviceReady(pausePlayback); err != nil {
		return err
	}
	a := m.app
	if level == 0 {
		err := a.Stop()
		m.emitMotion(map[string]any{"kind": "stop"})
		return err
	}
	st := a.DeviceState()
	if !st.Connected || st.Kind != "bluetooth" {
		return errors.New("当前未连接支持档位控制的蓝牙设备（FN010）")
	}
	err := a.TimedTest(level, mode, seconds)
	if err == nil {
		durMS := max(int64(100), int64(math.Round(seconds*1000)))
		pos := min(100, max(0, level*10))
		m.emitMotion(map[string]any{
			"kind": "level",
			"points": []script.Action{
				{At: 0, Pos: pos},
				{At: durMS, Pos: pos},
			},
			"duration_ms": durMS,
		})
	}
	return err
}

func (m *mcpAdapter) playbackResult() mcpserver.PlaybackResult {
	a := m.app
	pb := a.PlaybackState()
	mode := "local"
	if a.isDeo() {
		mode = "vr"
	}
	return mcpserver.PlaybackResult{
		Loaded:      pb.Loaded,
		Paused:      pb.Paused,
		TimeSec:     pb.Time,
		DurationSec: pb.Duration,
		Mode:        mode,
		Name:        pb.Name,
	}
}

func (m *mcpAdapter) PlaybackControl(action string, seconds *float64, volume *float64) (mcpserver.PlaybackResult, error) {
	a := m.app
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "play":
		if err := a.PlaybackPause(false); err != nil {
			return m.playbackResult(), err
		}
	case "pause":
		if err := a.PlaybackPause(true); err != nil {
			return m.playbackResult(), err
		}
		_ = a.Stop()
	case "toggle":
		s := a.PlaybackState()
		if err := a.PlaybackPause(!s.Paused); err != nil {
			return m.playbackResult(), err
		}
		if !s.Paused {
			_ = a.Stop()
		}
	case "seek":
		if seconds == nil {
			return m.playbackResult(), errors.New("seek 需要提供 seconds")
		}
		if err := a.PlaybackSeek(*seconds); err != nil {
			return m.playbackResult(), err
		}
	case "volume":
		if volume == nil {
			return m.playbackResult(), errors.New("volume 需要提供 volume")
		}
		if err := a.PlaybackVolume(*volume); err != nil {
			return m.playbackResult(), err
		}
	default:
		return m.playbackResult(), errors.New("不支持的播放控制动作")
	}
	return m.playbackResult(), nil
}

func (m *mcpAdapter) OpenLibraryVideo(id string, autoplay bool) (mcpserver.OpenMediaResult, error) {
	a := m.app
	sel, err := a.OpenLibraryVideo(id)
	if err != nil {
		return mcpserver.OpenMediaResult{}, err
	}
	sel.ItemID = id
	shouldPlay := autoplay && !a.isDeo()
	if shouldPlay {
		_ = a.PlaybackPause(false)
	}
	if a.ctx != nil {
		wr.EventsEmit(a.ctx, "mcp:open-media", map[string]any{
			"selection": sel,
			"autoplay":  shouldPlay,
		})
	}
	return mcpserver.OpenMediaResult{
		ID:        id,
		Name:      sel.Name,
		Kind:      sel.Kind,
		HasScript: sel.Script != nil,
		Autoplay:  shouldPlay,
		Warning:   sel.Warning,
	}, nil
}

func (m *mcpAdapter) SetMode(playbackMode, syncSource string) (mcpserver.ModeResult, error) {
	a := m.app
	if pm := strings.ToLower(strings.TrimSpace(playbackMode)); pm != "" {
		target := ""
		switch pm {
		case "local", "mpv":
			target = "mpv"
		case "vr", "deovr":
			target = "deovr"
		default:
			return mcpserver.ModeResult{}, errors.New("无效的 playback_mode")
		}
		if err := a.SetPlaybackMode(target); err != nil {
			return mcpserver.ModeResult{}, err
		}
		if a.ctx != nil {
			wr.EventsEmit(a.ctx, "mcp:playback-mode", target)
		}
	}
	if ss := strings.ToLower(strings.TrimSpace(syncSource)); ss != "" {
		if err := a.SetSyncSource(ss); err != nil {
			return mcpserver.ModeResult{}, err
		}
		if a.ctx != nil {
			wr.EventsEmit(a.ctx, "mcp:sync-source", ss)
		}
	}
	a.mu.Lock()
	pm := a.playbackMode
	ss := a.syncSource
	a.mu.Unlock()
	if pm == "deovr" {
		pm = "vr"
	} else {
		pm = "local"
	}
	if ss == "" {
		ss = "script"
	}
	return mcpserver.ModeResult{PlaybackMode: pm, SyncSource: ss}, nil
}
