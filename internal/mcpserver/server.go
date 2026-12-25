package mcpserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syncplayer/internal/diagnostics"
	"syncplayer/internal/script"
	"time"
)

const (
	DefaultAddr             = "127.0.0.1:18787"
	maxRequestBody          = 1 << 20
	motionMinInterval       = 50 * time.Millisecond
	motionRateWindow        = 10 * time.Second
	motionMaxCallsPerWindow = 40
)

type StatusSnapshot struct {
	Device struct {
		Connected bool   `json:"connected"`
		Kind      string `json:"kind"`
		Mode      string `json:"mode"`
		Message   string `json:"message"`
	} `json:"device"`
	Playback struct {
		Mode              string  `json:"mode"`
		DeoConnectionMode string  `json:"deo_connection_mode,omitempty"`
		Loaded            bool    `json:"loaded"`
		Paused            bool    `json:"paused"`
		TimeSec           float64 `json:"time_sec"`
		DurationSec       float64 `json:"duration_sec"`
		Seeking           bool    `json:"seeking"`
		Buffering         bool    `json:"buffering"`
		Ended             bool    `json:"ended"`
		Connected         bool    `json:"connected,omitempty"`
		Name              string  `json:"name,omitempty"`
		SyncEnabled       bool    `json:"sync_enabled,omitempty"`
		MediaAddress      string  `json:"media_address,omitempty"`
	} `json:"playback"`
	SyncSource string `json:"sync_source"`
	Library    struct {
		ItemCount int  `json:"item_count"`
		Scanning  bool `json:"scanning"`
	} `json:"library"`
}

type LibraryItem struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Folder    string `json:"folder,omitempty"`
	Kind      string `json:"kind"`
	HasScript bool   `json:"has_script"`
}

type DiscoveredDevice struct {
	Name     string `json:"name"`
	Address  string `json:"address,omitempty"`
	Identity string `json:"identity"`
	Signal   int    `json:"signal,omitempty"`
}

type PlaybackResult struct {
	Loaded      bool    `json:"loaded"`
	Paused      bool    `json:"paused"`
	TimeSec     float64 `json:"time_sec"`
	DurationSec float64 `json:"duration_sec"`
	Mode        string  `json:"mode"`
	Name        string  `json:"name,omitempty"`
}

type OpenMediaResult struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	HasScript bool   `json:"has_script"`
	Autoplay  bool   `json:"autoplay"`
	Warning   string `json:"warning,omitempty"`
}

type ModeResult struct {
	PlaybackMode string `json:"playback_mode"`
	SyncSource   string `json:"sync_source"`
}

type Backend interface {
	Status() StatusSnapshot
	ListLibrary(query string, limit int) (total int, items []LibraryItem)
	DiscoverDevices() ([]DiscoveredDevice, error)
	ConnectDevice(mode, name, identity, key string) (string, error)
	DisconnectDevice() error
	StopDevice() error
	MoveDevice(position float64, durationMS int64, pausePlayback bool) error
	RunPattern(actions []script.Action, pausePlayback bool) error
	DeviceLevel(mode string, level int, seconds float64, pausePlayback bool) error
	PlaybackControl(action string, seconds *float64, volume *float64) (PlaybackResult, error)
	OpenLibraryVideo(id string, autoplay bool) (OpenMediaResult, error)
	SetMode(playbackMode, syncSource string) (ModeResult, error)
}

type motionLimiter struct {
	mu      sync.Mutex
	history []time.Time
}

func (l *motionLimiter) allow(now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-motionRateWindow)
	keep := l.history[:0]
	for _, ts := range l.history {
		if ts.After(cutoff) {
			keep = append(keep, ts)
		}
	}
	l.history = keep
	if len(l.history) > 0 {
		if elapsed := now.Sub(l.history[len(l.history)-1]); elapsed < motionMinInterval {
			return fmt.Errorf("频率保护：硬件指令发送过快（间隔需 >= %dms），已拦截", motionMinInterval.Milliseconds())
		}
	}
	if len(l.history) >= motionMaxCallsPerWindow {
		return fmt.Errorf("频率保护：10 秒内硬件指令次数已达上限（%d 次），请稍后再试", motionMaxCallsPerWindow)
	}
	l.history = append(l.history, now)
	return nil
}

type Server struct {
	backend  Backend
	mu       sync.RWMutex
	server   *http.Server
	addr     string
	sessions map[string]struct{}
	limiter  motionLimiter
	now      func() time.Time
}

func New(backend Backend) *Server {
	return &Server{
		backend:  backend,
		sessions: make(map[string]struct{}),
		now:      time.Now,
	}
}

func isLoopbackHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSpace(strings.ToLower(host))
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) Start(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("无效的 MCP 监听地址: %w", err)
	}
	if !isLoopbackHost(host) {
		return errors.New("MCP 服务只允许绑定本机回环地址")
	}
	listenAddr := net.JoinHostPort(host, port)
	if strings.EqualFold(host, "localhost") {
		listenAddr = net.JoinHostPort("127.0.0.1", port)
	}
	l, err := net.Listen("tcp4", listenAddr)
	if err != nil {
		return err
	}
	httpSrv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	s.mu.Lock()
	if s.server != nil {
		s.mu.Unlock()
		_ = l.Close()
		return errors.New("MCP 服务已在运行")
	}
	s.server = httpSrv
	s.addr = l.Addr().String()
	actualAddr := s.addr
	s.mu.Unlock()

	diagnostics.Event("mcp.start", map[string]any{"url": "http://" + actualAddr + "/mcp"})
	go func() {
		_ = httpSrv.Serve(l)
	}()
	return nil
}

func (s *Server) Close() error {
	s.mu.Lock()
	httpSrv := s.server
	s.server = nil
	s.addr = ""
	s.sessions = make(map[string]struct{})
	s.mu.Unlock()
	if httpSrv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := httpSrv.Shutdown(ctx)
	diagnostics.Event("mcp.stop", map[string]any{"error": err})
	return err
}

func (s *Server) Address() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.addr == "" {
		return ""
	}
	return "http://" + s.addr + "/mcp"
}

func (s *Server) newSession() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	id := hex.EncodeToString(b[:])
	s.mu.Lock()
	if len(s.sessions) > 64 {
		s.sessions = make(map[string]struct{})
	}
	s.sessions[id] = struct{}{}
	s.mu.Unlock()
	return id
}

func (s *Server) deleteSession(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	delete(s.sessions, id)
	s.mu.Unlock()
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/mcp" {
		http.NotFound(w, r)
		return
	}
	if !isLoopbackHost(r.Host) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !isLoopbackHost(u.Hostname()) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
	}
	switch r.Method {
	case http.MethodDelete:
		s.deleteSession(r.Header.Get("Mcp-Session-Id"))
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodGet:
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	case http.MethodPost:
		s.handlePost(w, r)
		return
	default:
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func isNotification(id json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(id))
	return trimmed == "" || trimmed == "null"
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *Server) handlePost(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBody+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "读取请求体失败"}})
		return
	}
	if len(body) > maxRequestBody {
		writeJSON(w, http.StatusRequestEntityTooLarge, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "请求体过大"}})
		return
	}
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		writeJSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "无效的 JSON"}})
		return
	}

	if strings.HasPrefix(trimmed, "[") {
		var batch []rpcRequest
		if err := json.Unmarshal(body, &batch); err != nil || len(batch) == 0 {
			writeJSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "无效的 JSON 批请求"}})
			return
		}
		var responses []rpcResponse
		for _, req := range batch {
			if resp, ok := s.dispatch(w, req); ok {
				responses = append(responses, resp)
			}
		}
		if len(responses) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeJSON(w, http.StatusOK, responses)
		return
	}

	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "无效的 JSON"}})
		return
	}
	resp, ok := s.dispatch(w, req)
	if !ok {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) dispatch(w http.ResponseWriter, req rpcRequest) (rpcResponse, bool) {
	if isNotification(req.ID) || req.Method == "notifications/initialized" {
		return rpcResponse{}, false
	}
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &params)
		proto := "2025-03-26"
		if params.ProtocolVersion == "2024-11-05" || params.ProtocolVersion == "2025-03-26" {
			proto = params.ProtocolVersion
		}
		sessionID := s.newSession()
		w.Header().Set("Mcp-Session-Id", sessionID)
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": proto,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]string{
					"name":    "syncplayer",
					"version": "1.0.0",
				},
			},
		}, true
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}, true
	case "tools/list":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": toolDefinitions()}}, true
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || strings.TrimSpace(params.Name) == "" {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "无效的工具调用参数"},
			}, true
		}
		started := time.Now()
		res, err := s.callTool(params.Name, params.Arguments)
		diagnostics.Event("mcp.tool.call", map[string]any{
			"tool":       params.Name,
			"ok":         err == nil,
			"elapsed_ms": time.Since(started).Milliseconds(),
		})
		if err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  toolTextResult(map[string]any{"error": err.Error()}, true),
			}, true
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  toolTextResult(res, false),
		}, true
	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "未知方法: " + req.Method},
		}, true
	}
}

func toolTextResult(payload any, isError bool) map[string]any {
	b, err := json.Marshal(payload)
	if err != nil {
		b = []byte(`{"error":"序列化响应失败"}`)
		isError = true
	}
	return map[string]any{
		"content": []map[string]string{
			{"type": "text", "text": string(b)},
		},
		"isError": isError,
	}
}

type toolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func toolDefinitions() []toolDefinition {
	return []toolDefinition{
		{
			Name:        "get_status",
			Description: "获取 SyncPlayer 当前设备连接、播放进度、模式、同步来源和媒体库数量状态。",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "list_library",
			Description: "列出或搜索 SyncPlayer 媒体库中的视频/音声条目。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "可选关键词，按文件名或目录模糊搜索"},
					"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 50, "description": "返回最大条数"},
				},
			},
		},
		{
			Name:        "discover_devices",
			Description: "扫描周围支持的蓝牙设备（Handy / FN010）。",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "connect_device",
			Description: "连接硬件设备。互联网模式使用已保存的 Handy key（或传入 key），蓝牙模式需要 name 与 identity。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"mode":     map[string]any{"type": "string", "enum": []string{"bluetooth", "internet"}, "description": "连接模式"},
					"name":     map[string]any{"type": "string", "description": "蓝牙设备名称"},
					"identity": map[string]any{"type": "string", "description": "蓝牙设备标识"},
					"key":      map[string]any{"type": "string", "description": "可选 Handy 互联网连接 Key（留空则使用本机已保存 Key）"},
				},
			},
		},
		{
			Name:        "disconnect_device",
			Description: "断开当前连接的硬件设备。",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "device_stop",
			Description: "立即停止当前硬件设备的一切输出（紧急停止）。",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "device_move",
			Description: "控制 Handy（蓝牙或互联网）在指定耗时内移动到目标位置（0-100）。按 Handy 2 Pro 105mm 有效行程做上下限保护：速度 5–1200 mm/s，耗时 50–10000ms，指令间隔 >=50ms 且 10 秒最多 40 次。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"position":       map[string]any{"type": "number", "minimum": 0, "maximum": 100, "description": "目标位置百分比（0-100）"},
					"duration_ms":    map[string]any{"type": "integer", "minimum": 50, "maximum": 10000, "description": "移动耗时毫秒（50-10000，非静止段速度须在 5–1200 mm/s）"},
					"pause_playback": map[string]any{"type": "boolean", "default": false, "description": "若当前正在播放，是否自动暂停后再执行"},
				},
				"required": []string{"position", "duration_ms"},
			},
		},
		{
			Name:        "device_pattern",
			Description: "向 Handy 发送一段短时动作序列（2-500 个点，总时长不超过 60 秒）。按 Handy 2 Pro 105mm 有效行程做上下限保护：相邻点间隔 50–10000ms（往返最高 10Hz，全行程最高约 5.7Hz），非静止段速度 5–1200 mm/s。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"actions": map[string]any{
						"type":     "array",
						"minItems": 2,
						"maxItems": 500,
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"at":  map[string]any{"type": "integer", "minimum": 0, "maximum": 60000, "description": "时间点（毫秒，严格递增且相邻间隔 50–10000ms）"},
								"pos": map[string]any{"type": "integer", "minimum": 0, "maximum": 100, "description": "位置（0-100）"},
							},
							"required": []string{"at", "pos"},
						},
					},
					"pause_playback": map[string]any{"type": "boolean", "default": false, "description": "若当前正在播放，是否自动暂停后再执行"},
				},
				"required": []string{"actions"},
			},
		},
		{
			Name:        "device_level",
			Description: "控制 FN010 蓝牙设备的伸缩或震动档位（0 停止，1-10 按时长运行；受频率保护，指令间隔 >=50ms，level=0 停止不受限）。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"mode":           map[string]any{"type": "string", "enum": []string{"stroke", "vibration"}, "description": "通道模式"},
					"level":          map[string]any{"type": "integer", "minimum": 0, "maximum": 10, "description": "档位（0 为停止，1-10 运行）"},
					"seconds":        map[string]any{"type": "number", "minimum": 0.1, "maximum": 60, "default": 2, "description": "运行时长（秒，level > 0 时有效）"},
					"pause_playback": map[string]any{"type": "boolean", "default": false, "description": "若当前正在播放，是否自动暂停后再执行"},
				},
				"required": []string{"mode", "level"},
			},
		},
		{
			Name:        "playback_control",
			Description: "控制播放器：播放、暂停、切换、跳转进度或调整音量。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":  map[string]any{"type": "string", "enum": []string{"play", "pause", "toggle", "seek", "volume"}, "description": "播放控制动作"},
					"seconds": map[string]any{"type": "number", "minimum": 0, "description": "seek 目标秒数"},
					"volume":  map[string]any{"type": "number", "minimum": 0, "maximum": 100, "description": "volume 目标音量（0-100）"},
				},
				"required": []string{"action"},
			},
		},
		{
			Name:        "open_library_video",
			Description: "根据媒体库条目 ID 打开视频或音声，可选是否自动开始播放。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":       map[string]any{"type": "string", "description": "list_library 返回的条目 ID"},
					"autoplay": map[string]any{"type": "boolean", "default": false, "description": "打开后是否自动播放（本地模式）"},
				},
				"required": []string{"id"},
			},
		},
		{
			Name:        "set_mode",
			Description: "切换播放模式（local / vr）或同步来源（script / audio）。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"playback_mode": map[string]any{"type": "string", "enum": []string{"local", "vr", "mpv", "deovr"}, "description": "播放模式"},
					"sync_source":   map[string]any{"type": "string", "enum": []string{"script", "audio"}, "description": "同步来源"},
				},
			},
		},
	}
}

func (s *Server) callTool(name string, rawArgs json.RawMessage) (any, error) {
	if len(rawArgs) == 0 {
		rawArgs = json.RawMessage("{}")
	}
	switch name {
	case "get_status":
		return s.backend.Status(), nil
	case "list_library":
		var args struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, errors.New("参数格式错误")
		}
		if args.Limit <= 0 {
			args.Limit = 50
		}
		if args.Limit > 200 {
			args.Limit = 200
		}
		total, items := s.backend.ListLibrary(args.Query, args.Limit)
		if items == nil {
			items = []LibraryItem{}
		}
		return map[string]any{"total": total, "items": items}, nil
	case "discover_devices":
		devices, err := s.backend.DiscoverDevices()
		if err != nil {
			return nil, err
		}
		if devices == nil {
			devices = []DiscoveredDevice{}
		}
		return map[string]any{"devices": devices}, nil
	case "connect_device":
		var args struct {
			Mode     string `json:"mode"`
			Name     string `json:"name"`
			Identity string `json:"identity"`
			Key      string `json:"key"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, errors.New("参数格式错误")
		}
		msg, err := s.backend.ConnectDevice(args.Mode, args.Name, args.Identity, args.Key)
		if err != nil {
			return nil, err
		}
		return map[string]any{"connected": true, "message": msg}, nil
	case "disconnect_device":
		if err := s.backend.DisconnectDevice(); err != nil {
			return nil, err
		}
		return map[string]any{"disconnected": true}, nil
	case "device_stop":
		if err := s.backend.StopDevice(); err != nil {
			return nil, err
		}
		return map[string]any{"stopped": true}, nil
	case "device_move":
		var args struct {
			Position      *float64 `json:"position"`
			DurationMS    *int64   `json:"duration_ms"`
			PausePlayback bool     `json:"pause_playback"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Position == nil || args.DurationMS == nil {
			return nil, errors.New("需要提供 position 与 duration_ms")
		}
		if err := s.limiter.allow(s.now()); err != nil {
			diagnostics.Event("mcp.rate_limited", map[string]any{"tool": name})
			return nil, err
		}
		if err := s.backend.MoveDevice(*args.Position, *args.DurationMS, args.PausePlayback); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "position": *args.Position, "duration_ms": *args.DurationMS}, nil
	case "device_pattern":
		var args struct {
			Actions       []script.Action `json:"actions"`
			PausePlayback bool            `json:"pause_playback"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || len(args.Actions) < 2 {
			return nil, errors.New("需要提供至少 2 个 actions 点")
		}
		if err := s.limiter.allow(s.now()); err != nil {
			diagnostics.Event("mcp.rate_limited", map[string]any{"tool": name})
			return nil, err
		}
		if err := s.backend.RunPattern(args.Actions, args.PausePlayback); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "points": len(args.Actions)}, nil
	case "device_level":
		var args struct {
			Mode          string   `json:"mode"`
			Level         *int     `json:"level"`
			Seconds       *float64 `json:"seconds"`
			PausePlayback bool     `json:"pause_playback"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Level == nil || (args.Mode != "stroke" && args.Mode != "vibration") {
			return nil, errors.New("需要提供有效的 mode（stroke/vibration）与 level（0-10）")
		}
		if *args.Level > 0 {
			if err := s.limiter.allow(s.now()); err != nil {
				diagnostics.Event("mcp.rate_limited", map[string]any{"tool": name})
				return nil, err
			}
		}
		seconds := 2.0
		if args.Seconds != nil {
			seconds = *args.Seconds
		}
		if err := s.backend.DeviceLevel(args.Mode, *args.Level, seconds, args.PausePlayback); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "mode": args.Mode, "level": *args.Level}, nil
	case "playback_control":
		var args struct {
			Action  string   `json:"action"`
			Seconds *float64 `json:"seconds"`
			Volume  *float64 `json:"volume"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Action == "" {
			return nil, errors.New("需要提供 action")
		}
		return s.backend.PlaybackControl(args.Action, args.Seconds, args.Volume)
	case "open_library_video":
		var args struct {
			ID       string `json:"id"`
			Autoplay bool   `json:"autoplay"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.ID) == "" {
			return nil, errors.New("需要提供媒体库条目 id")
		}
		return s.backend.OpenLibraryVideo(args.ID, args.Autoplay)
	case "set_mode":
		var args struct {
			PlaybackMode string `json:"playback_mode"`
			SyncSource   string `json:"sync_source"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, errors.New("参数格式错误")
		}
		if args.PlaybackMode == "" && args.SyncSource == "" {
			return nil, errors.New("至少提供 playback_mode 或 sync_source")
		}
		return s.backend.SetMode(args.PlaybackMode, args.SyncSource)
	default:
		return nil, errors.New("未知工具: " + name)
	}
}
