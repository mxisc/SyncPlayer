package player

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syncplayer/internal/diagnostics"
	"syscall"
	"time"
	"unsafe"
)

type State struct {
	Time      float64 `json:"time"`
	Duration  float64 `json:"duration"`
	Paused    bool    `json:"paused"`
	Seeking   bool    `json:"seeking"`
	Buffering bool    `json:"buffering"`
	Loaded    bool    `json:"loaded"`
	Ended     bool    `json:"ended"`
	Message   string  `json:"message"`
}
type Player struct {
	mu           sync.Mutex
	write        sync.Mutex
	start        sync.Mutex
	conn         net.Conn
	cmd          *exec.Cmd
	child        uintptr
	cursorProc   uintptr
	cursorHidden bool // Only accessed on the native UI thread.
	visible      bool
	state        State
	done         chan struct{}
	root         string
	dataDir      string
	subtitle     string
	ui           chan func()
	uiStop       chan struct{}
	uiDone       chan struct{}
	request      int
	pending      chan string
	subMu        sync.Mutex
	extSubMu     sync.Mutex
	seekGen      uint64
}

var (
	user                    = windows.NewLazySystemDLL("user32.dll")
	gdi32DLL                = windows.NewLazySystemDLL("gdi32.dll")
	enumWindowsProc         = user.NewProc("EnumWindows")
	getWindowTextWProc      = user.NewProc("GetWindowTextW")
	isWindowVisibleProc     = user.NewProc("IsWindowVisible")
	getWindowThreadPIDProc  = user.NewProc("GetWindowThreadProcessId")
	createWindow            = user.NewProc("CreateWindowExW")
	destroyWindowProc       = user.NewProc("DestroyWindow")
	setPosition             = user.NewProc("SetWindowPos")
	getRect                 = user.NewProc("GetClientRect")
	showWindowProc          = user.NewProc("ShowWindow")
	setWindowRgnProc        = user.NewProc("SetWindowRgn")
	isChildProc             = user.NewProc("IsChild")
	peekMessageProc         = user.NewProc("PeekMessageW")
	translateMessageProc    = user.NewProc("TranslateMessage")
	dispatchMessageProc     = user.NewProc("DispatchMessageW")
	setCursorProc           = user.NewProc("SetCursor")
	getCursorPosProc        = user.NewProc("GetCursorPos")
	windowFromPointProc     = user.NewProc("WindowFromPoint")
	getForegroundWindowProc = user.NewProc("GetForegroundWindow")
	getAncestorProc         = user.NewProc("GetAncestor")
	loadCursorWProc         = user.NewProc("LoadCursorW")
	createRectRgnProc       = gdi32DLL.NewProc("CreateRectRgn")
	deleteObjectProc        = gdi32DLL.NewProc("DeleteObject")
)

func New(root, dataDir string) *Player {
	p := &Player{root: root, dataDir: dataDir, state: State{Paused: true}, ui: make(chan func(), 16), uiStop: make(chan struct{}), uiDone: make(chan struct{})}
	go func() {
		defer close(p.uiDone)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		var msg struct {
			Window  uintptr
			ID      uint32
			Wparam  uintptr
			Lparam  uintptr
			Time    uint32
			X, Y    int32
			Private uint32
		}
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-p.uiStop:
				return
			case job := <-p.ui:
				job()
			case <-ticker.C:
			}
			for {
				ok, _, _ := peekMessageProc.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, 1)
				if ok == 0 {
					break
				}
				translateMessageProc.Call(uintptr(unsafe.Pointer(&msg)))
				dispatchMessageProc.Call(uintptr(unsafe.Pointer(&msg)))
			}
		}
	}()
	return p
}
func (p *Player) Layout(x, y, w, h, viewport, overlay float64) error {
	result := make(chan error, 1)
	select {
	case p.ui <- func() { result <- p.layout(x, y, w, h, viewport, overlay) }:
	case <-p.uiDone:
		return errors.New("播放器已关闭")
	}
	return <-result
}
func (p *Player) Visible(visible bool) {
	done := make(chan struct{})
	select {
	case p.ui <- func() {
		p.mu.Lock()
		p.visible = visible
		child := p.child
		p.mu.Unlock()
		if child != 0 {
			flag := uintptr(0)
			if visible {
				flag = 5
				// The WebView is a sibling window. Bring video above it without
				// stealing focus when returning from audio or the library dialog.
				setPosition.Call(child, 0, 0, 0, 0, 0, 0x0010|0x0001|0x0002|0x0040)
			}
			showWindowProc.Call(child, flag)
		}
		close(done)
	}:
	case <-p.uiDone:
		return
	}
	<-done
}
func findOwnWindowByTitle(title string) uintptr {
	targetPID := uint32(os.Getpid())
	var fallback uintptr
	var found uintptr
	cb := syscall.NewCallback(func(hwnd, lparam uintptr) uintptr {
		var pid uint32
		getWindowThreadPIDProc.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		if pid != targetPID {
			return 1
		}
		var buf [128]uint16
		n, _, _ := getWindowTextWProc.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if syscall.UTF16ToString(buf[:n]) != title {
			return 1
		}
		if vis, _, _ := isWindowVisibleProc.Call(hwnd); vis != 0 {
			found = hwnd
			return 0
		}
		if fallback == 0 {
			fallback = hwnd
		}
		return 1
	})
	enumWindowsProc.Call(cb, 0)
	if found != 0 {
		return found
	}
	return fallback
}
func (p *Player) layout(x, y, w, h, viewport, overlay float64) error {
	parent := findOwnWindowByTitle("SyncPlayer")
	if parent == 0 {
		return errors.New("播放器窗口尚未就绪")
	}
	var r struct{ Left, Top, Right, Bottom int32 }
	getRect.Call(parent, uintptr(unsafe.Pointer(&r)))
	scale := 1.0
	if viewport > 0 {
		scale = float64(r.Right) / viewport
	}
	p.mu.Lock()
	child := p.child
	visible := p.visible
	p.mu.Unlock()
	if child == 0 {
		class, _ := syscall.UTF16PtrFromString("STATIC")
		// SS_BLACKRECT keeps the native surface dark before mpv renders a frame.
		created, _, _ := createWindow.Call(0, uintptr(unsafe.Pointer(class)), 0, 0x40000000|0x02000000|0x00000004, 0, 0, 1, 1, parent, 0, 0, 0)
		if created == 0 {
			return errors.New("无法创建视频区域")
		}
		p.mu.Lock()
		p.child = created
		p.mu.Unlock()
		if err := p.installCursorHandler(); err != nil {
			destroyWindowProc.Call(created)
			p.mu.Lock()
			if p.child == created {
				p.child = 0
			}
			p.mu.Unlock()
			return err
		}
		child = created
	}
	flags := uintptr(0x0010) // Keep focus; HWND_TOP places video above the WebView.
	if visible {
		flags |= 0x0040
	}
	setPosition.Call(child, 0, uintptr(int(x*scale)), uintptr(int(y*scale)), uintptr(int(w*scale)), uintptr(int(h*scale)), flags)
	// Keep the mpv viewport full-sized. Expose the WebView's opaque controls
	// by clipping only the covered strip, rather than shrinking the video.
	if overlay > 0 {
		region, _, _ := createRectRgnProc.Call(0, 0, uintptr(max(1, int(w*scale))), uintptr(max(0, int((h-math.Min(h, overlay))*scale))))
		if region == 0 {
			return errors.New("无法设置播放控制区域")
		}
		ok, _, _ := setWindowRgnProc.Call(child, region, 1)
		if ok == 0 {
			deleteObjectProc.Call(region)
			return errors.New("无法更新播放控制区域")
		}
	} else {
		setWindowRgnProc.Call(child, 0, 1)
	}
	return nil
}
func (p *Player) ensure() error {
	p.start.Lock()
	defer p.start.Unlock()
	p.mu.Lock()
	if p.conn != nil {
		p.mu.Unlock()
		return nil
	}
	child := p.child
	previous, previousDone := p.cmd, p.done
	p.mu.Unlock()
	if previous != nil {
		select {
		case <-previousDone:
		default:
			previous.Process.Kill()
			<-previousDone
		}
	}
	if child == 0 {
		return errors.New("视频区域尚未就绪")
	}
	binary := filepath.Join(p.root, "runtime", "mpv", "mpv.exe")
	if _, e := os.Stat(binary); e != nil {
		return errors.New("缺少 mpv 播放内核")
	}
	pipe := fmt.Sprintf(`\\.\pipe\syncplayer-mpv-%d-%d`, os.Getpid(), time.Now().UnixNano())
	cmd := exec.Command(binary, "--no-config", "--idle=yes", "--keep-open=yes", "--force-window=yes", "--pause=yes", "--terminal=no", "--osc=no", "--osd-align-x=center", "--osd-align-y=center", "--cursor-autohide=no", "--input-default-bindings=no", "--input-vo-keyboard=no", "--hwdec=auto-safe", "--vo=gpu", "--gpu-api=d3d11", "--gpu-context=d3d11", "--sub-auto=no", fmt.Sprintf("--wid=%d", uint32(child)), "--input-ipc-server="+pipe)
	cmd.Args = append(cmd.Args, "--sub-font=Microsoft YaHei", "--sub-font-size=36", "--sub-color=#F1F4FA", "--sub-border-color=#101722", "--sub-border-size=1.5", "--sub-shadow-offset=1", "--sub-margin-y=36")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if e := cmd.Start(); e != nil {
		return errors.New("mpv 启动失败")
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	var c net.Conn
	var err error
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		timeout := 200 * time.Millisecond
		c, err = winio.DialPipe(pipe, &timeout)
		if err == nil {
			break
		}
		select {
		case <-done:
			return errors.New("mpv 提前退出")
		default:
		}
		time.Sleep(50 * time.Millisecond)
	}
	if c == nil {
		cmd.Process.Kill()
		return errors.New("mpv 控制通道连接失败")
	}
	p.mu.Lock()
	p.cmd = cmd
	p.done = done
	p.conn = c
	p.mu.Unlock()
	go p.read(c)
	for i, name := range []string{"time-pos", "duration", "pause", "seeking", "paused-for-cache", "idle-active", "eof-reached", "video-format", "hwdec-current", "width", "height"} {
		if err = p.Command("observe_property", i+1, name); err != nil {
			p.mu.Lock()
			if p.conn == c {
				p.conn = nil
			}
			p.mu.Unlock()
			c.Close()
			cmd.Process.Kill()
			return err
		}
	}
	diagnostics.Event("mpv.started", nil)
	return nil
}
func (p *Player) Command(args ...any) error {
	if len(args) == 0 {
		return errors.New("mpv 指令为空")
	}
	p.write.Lock()
	defer p.write.Unlock()
	p.mu.Lock()
	c := p.conn
	if c == nil {
		p.mu.Unlock()
		return errors.New("mpv 未启动")
	}
	p.request++
	id := p.request
	reply := make(chan string, 1)
	p.pending = reply
	p.mu.Unlock()
	b, err := json.Marshal(map[string]any{"command": args, "request_id": id})
	if err != nil {
		return err
	}
	c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, e := c.Write(append(b, '\n'))
	if e != nil {
		return e
	}
	select {
	case result := <-reply:
		if result != "success" {
			diagnostics.Event("mpv.command.error", map[string]any{"command": args[0], "error": result})
			return fmt.Errorf("mpv 操作失败：%s", result)
		}
		return nil
	case <-time.After(3 * time.Second):
		return errors.New("mpv 操作超时")
	}
}
func (p *Player) Load(path string) error {
	if e := p.ensure(); e != nil {
		return e
	}
	p.mu.Lock()
	p.state = State{Paused: true}
	oldSub := p.subtitle
	p.subtitle = ""
	p.mu.Unlock()
	if oldSub != "" {
		_ = os.Remove(oldSub)
	}
	if e := p.Command("set_property", "pause", true); e != nil {
		return e
	}
	_ = p.Command("osd-overlay", externalSubtitleOverlayID, "none", "")
	return p.Command("loadfile", path, "replace")
}
func (p *Player) Snapshot() State { p.mu.Lock(); defer p.mu.Unlock(); return p.state }

// OwnsWindow includes mpv's cross-process render window embedded in our host.
func (p *Player) OwnsWindow(window uintptr) bool {
	p.mu.Lock()
	child, visible := p.child, p.visible
	p.mu.Unlock()
	if child == 0 || window == 0 || !visible {
		return false
	}
	if window == child {
		return true
	}
	inside, _, _ := isChildProc.Call(child, window)
	return inside != 0
}
func (p *Player) Seek(seconds float64) error {
	s := p.Snapshot()
	if s.Duration > 0 {
		seconds = math.Min(seconds, math.Max(0, s.Duration-0.05))
	}
	p.mu.Lock()
	p.seekGen++
	gen := p.seekGen
	p.mu.Unlock()
	if err := p.Command("seek", seconds, "absolute+exact"); err != nil {
		return err
	}
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(8 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case <-ticker.C:
			p.mu.Lock()
			superseded := p.seekGen != gen
			s = p.state
			p.mu.Unlock()
			if superseded {
				return nil
			}
			if !s.Loaded {
				return errors.New("视频播放通道已关闭")
			}
			if !s.Seeking && (math.Abs(s.Time-seconds) < 0.75 || (s.Ended && s.Duration > 0 && seconds >= s.Duration-1.0)) {
				return nil
			}
		case <-timeout.C:
			return errors.New("视频跳转尚未完成，请重试")
		}
	}
}
func (p *Player) read(c net.Conn) {
	scanner := bufio.NewScanner(c)
	scanner.Buffer(make([]byte, 4096), 2<<20)
	for scanner.Scan() {
		var v struct {
			Event     string          `json:"event"`
			Name      string          `json:"name"`
			Data      json.RawMessage `json:"data"`
			Error     string          `json:"error"`
			Reason    string          `json:"reason"`
			RequestID int             `json:"request_id"`
		}
		if json.Unmarshal(scanner.Bytes(), &v) != nil {
			continue
		}
		p.mu.Lock()
		if v.RequestID != 0 && v.RequestID == p.request && p.pending != nil {
			select {
			case p.pending <- v.Error:
			default:
			}
		}
		switch v.Event {
		case "property-change":
			switch v.Name {
			case "time-pos":
				json.Unmarshal(v.Data, &p.state.Time)
			case "duration":
				json.Unmarshal(v.Data, &p.state.Duration)
			case "pause":
				json.Unmarshal(v.Data, &p.state.Paused)
			case "seeking":
				json.Unmarshal(v.Data, &p.state.Seeking)
			case "paused-for-cache":
				json.Unmarshal(v.Data, &p.state.Buffering)
			case "idle-active":
				var idle bool
				json.Unmarshal(v.Data, &idle)
				if idle {
					p.state.Loaded = false
				}
			case "eof-reached":
				var end bool
				json.Unmarshal(v.Data, &end)
				p.state.Ended = end
				if end {
					p.state.Paused = true
				}
			case "video-format", "hwdec-current", "width", "height":
				var value any
				if json.Unmarshal(v.Data, &value) == nil && value != nil {
					diagnostics.Event("mpv.decoder", map[string]any{"property": v.Name, "value": value})
				}
			}
		case "file-loaded":
			p.state.Loaded = true
		case "end-file":
			p.state.Paused = true
			if v.Reason == "error" {
				p.state.Message = "mpv 无法播放此视频"
			}
		}
		p.mu.Unlock()
		if v.Event == "file-loaded" || v.Event == "end-file" {
			diagnostics.Event("mpv."+v.Event, map[string]any{"reason": v.Reason})
		}
	}
	p.mu.Lock()
	if p.conn == c {
		if p.pending != nil {
			select {
			case p.pending <- "控制通道已关闭":
			default:
			}
		}
		p.conn = nil
		p.state.Paused = true
		p.state.Loaded = false
		p.state.Message = "mpv 播放通道已关闭"
	}
	p.mu.Unlock()
	c.Close()
	diagnostics.Event("mpv.disconnected", nil)
}
const externalSubtitleOverlayID = 42

func assPositionTag(position string) (string, error) {
	switch position {
	case "top-left":
		return `\an7\pos(40,32)`, nil
	case "top-center":
		return `\an8\pos(640,32)`, nil
	case "top-right":
		return `\an9\pos(1240,32)`, nil
	case "middle-left":
		return `\an4\pos(40,360)`, nil
	case "center":
		return `\an5\pos(640,360)`, nil
	case "middle-right":
		return `\an6\pos(1240,360)`, nil
	case "bottom-left":
		return `\an1\pos(40,688)`, nil
	case "bottom-center", "":
		return `\an2\pos(640,688)`, nil
	case "bottom-right":
		return `\an3\pos(1240,688)`, nil
	default:
		return "", errors.New("字幕位置无效")
	}
}

func escapeASSText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.ReplaceAll(s, "{", "｛")
	s = strings.ReplaceAll(s, "}", "｝")
	s = strings.ReplaceAll(s, `\`, "\\\u2060")
	return strings.ReplaceAll(s, "\n", `\N`)
}

func buildExternalSubtitleASS(original, translation, position string) (string, error) {
	orig := strings.TrimSpace(original)
	trans := strings.TrimSpace(translation)
	if orig == "" && trans == "" {
		return "", nil
	}
	posTag, err := assPositionTag(position)
	if err != nil {
		return "", err
	}
	if orig != "" && trans != "" {
		return fmt.Sprintf(`{%s\fnMicrosoft YaHei\fs28\1c&HCDB7A8&\3c&H221710&\bord1.5\shad1}%s\N{\fs38\b1\1c&HFAF4F1&\bord2}%s`, posTag, escapeASSText(orig), escapeASSText(trans)), nil
	}
	text := trans
	if text == "" {
		text = orig
	}
	return fmt.Sprintf(`{%s\fnMicrosoft YaHei\fs38\b1\1c&HFAF4F1&\3c&H221710&\bord2\shad1}%s`, posTag, escapeASSText(text)), nil
}

func (p *Player) ExternalSubtitle(original, translation, position string) error {
	p.extSubMu.Lock()
	defer p.extSubMu.Unlock()
	event, err := buildExternalSubtitleASS(original, translation, position)
	if err != nil {
		return err
	}
	p.mu.Lock()
	connected := p.conn != nil
	p.mu.Unlock()
	if !connected {
		return nil
	}
	if event == "" {
		return p.Command("osd-overlay", externalSubtitleOverlayID, "none", "")
	}
	return p.Command("osd-overlay", externalSubtitleOverlayID, "ass-events", event, 1280, 720)
}

func (p *Player) Subtitle(text string) error {
	p.subMu.Lock()
	defer p.subMu.Unlock()
	if text == "" {
		return p.Command("set_property", "sub-visibility", false)
	}
	p.mu.Lock()
	old := p.subtitle
	dir := p.dataDir
	if dir == "" {
		dir = p.root
	}
	file := filepath.Join(dir, "subtitle-cache", fmt.Sprintf("mpv-%d-%d.srt", os.Getpid(), time.Now().UnixNano()))
	p.mu.Unlock()
	if e := os.MkdirAll(filepath.Dir(file), 0700); e != nil {
		return e
	}
	if e := os.WriteFile(file, []byte(text), 0600); e != nil {
		return e
	}
	p.Command("set_property", "sub-visibility", true)
	if old != "" {
		p.Command("sub-remove")
	}
	if e := p.Command("sub-add", file, "select"); e != nil {
		os.Remove(file)
		return e
	}
	p.mu.Lock()
	p.subtitle = file
	p.mu.Unlock()
	if old != "" {
		os.Remove(old)
	}
	return nil
}
func (p *Player) Close() {
	p.start.Lock()
	defer p.start.Unlock()
	p.mu.Lock()
	cmd, done, c, sub, child := p.cmd, p.done, p.conn, p.subtitle, p.child
	p.child = 0
	p.mu.Unlock()
	if c != nil {
		_ = p.Command("quit")
		c.Close()
	}
	if cmd != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			cmd.Process.Kill()
		}
	}
	if sub != "" {
		_ = os.Remove(sub)
	}
	if child != 0 {
		select {
		case p.ui <- func() { destroyWindowProc.Call(child) }:
		case <-time.After(200 * time.Millisecond):
		}
	}
	select {
	case <-p.uiStop:
	default:
		close(p.uiStop)
	}
	select {
	case <-p.uiDone:
	case <-time.After(500 * time.Millisecond):
	}
}
