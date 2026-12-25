package media

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"hash/crc32"
	"html/template"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syncplayer/internal/diagnostics"
	"syncplayer/internal/lanhttps"
	"syscall"
	"time"
)

type CatalogEntry struct {
	Name string
	Path string
}

// DeoVR parses video IDs as signed 32-bit integers. Keep file-routing IDs
// unchanged and assign the same numeric ID to feed entries and descriptions.
func deoVideoIDs(entries map[string]CatalogEntry) map[string]int32 {
	keys := make([]string, 0, len(entries))
	for key := range entries {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	ids := make(map[string]int32, len(keys))
	used := make(map[int32]bool, len(keys))
	for _, key := range keys {
		id := int32(crc32.ChecksumIEEE([]byte(key)) & 0x7fffffff)
		for id == 0 || used[id] {
			id = int32((uint32(id) + 1) & 0x7fffffff)
		}
		ids[key] = id
		used[id] = true
	}
	return ids
}

func (s *Server) start(host string) error {
	lan := !net.ParseIP(host).IsLoopback()
	s.mu.Lock()
	if s.server != nil {
		sameMode := s.lan == lan
		s.mu.Unlock()
		if sameMode {
			return nil
		}
		return errors.New("媒体服务模式冲突")
	}
	s.mu.Unlock()

	port := "0"
	if lan {
		port = "8787"
	}
	var httpsManager *lanhttps.Manager
	if lan {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		httpsManager, err = lanhttps.Open(filepath.Join(filepath.Dir(exe), "settings", "https"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if httpsManager != nil {
			port = "443"
			if err := httpsManager.Ensure(); err != nil && !httpsManager.HasValidCertificate() {
				return err
			}
		}
	}
	l, err := net.Listen("tcp4", net.JoinHostPort(host, port))
	if err != nil {
		return err
	}
	baseURL := "http://" + l.Addr().String()
	var tlsCancel context.CancelFunc
	if httpsManager != nil {
		baseURL = "https://" + httpsManager.Domain()
		l = tls.NewListener(l, httpsManager.TLSConfig())
		var ctx context.Context
		ctx, tlsCancel = context.WithCancel(context.Background())
		go httpsManager.Renew(ctx, func(err error) {
			diagnostics.Event("media.https.renew", map[string]any{"success": err == nil})
		})
	}
	s.mu.Lock()
	if s.server != nil {
		s.mu.Unlock()
		if tlsCancel != nil {
			tlsCancel()
		}
		_ = l.Close()
		return nil
	}
	if s.thumbCtx == nil || s.thumbCtx.Err() != nil {
		s.thumbCtx, s.thumbCancel = context.WithCancel(context.Background())
	}
	s.baseURL = baseURL
	s.tlsCancel = tlsCancel
	s.lan = lan
	s.server = &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	server := s.server
	s.mu.Unlock()
	go server.Serve(l)
	return nil
}
func (s *Server) StartLAN() error {
	conn, err := net.Dial("udp4", "1.1.1.1:53")
	if err != nil {
		return errors.New("未找到局域网地址")
	}
	ip := conn.LocalAddr().(*net.UDPAddr).IP
	conn.Close()
	if !ip.IsPrivate() {
		return errors.New("媒体服务需要家庭局域网地址")
	}
	return s.start(ip.String())
}
func (s *Server) Address() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.server == nil {
		return ""
	}
	if s.lan {
		return s.baseURL
	}
	return s.baseURL + "/" + s.token + "/"
}
func (s *Server) matchesHost(host string) bool {
	if base, err := url.Parse(s.baseURL); err == nil && base.Host != "" && host == base.Host {
		return true
	}
	return false
}
func extractCatalogID(path, prefix string) string {
	if filePrefix := prefix + "file/"; strings.HasPrefix(path, filePrefix) {
		return strings.Split(strings.TrimPrefix(path, filePrefix), "/")[0]
	}
	if hsItemPrefix := prefix + "heresphere/item/"; strings.HasPrefix(path, hsItemPrefix) {
		id := strings.TrimSuffix(strings.TrimPrefix(path, hsItemPrefix), ".json")
		if id != "" && !strings.Contains(id, "/") {
			return id
		}
	}
	if itemPrefix := prefix + "item/"; strings.HasPrefix(path, itemPrefix) && strings.HasSuffix(path, ".json") {
		id := strings.TrimSuffix(strings.TrimPrefix(path, itemPrefix), ".json")
		if id != "" && !strings.Contains(id, "/") {
			return id
		}
	}
	return ""
}
func (s *Server) SetCatalog(entries map[string]CatalogEntry) {
	cloned := make(map[string]CatalogEntry, len(entries))
	for k, v := range entries {
		cloned[k] = v
	}
	s.mu.Lock()
	s.catalog = cloned
	s.mu.Unlock()
	s.probeCatalog(cloned)
}
func (s *Server) ResolveID(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.server == nil || !s.matchesHost(u.Host) {
		return ""
	}
	return extractCatalogID(u.Path, s.catalogPrefix())
}
func (s *Server) Resolve(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.server == nil || !s.matchesHost(u.Host) {
		return ""
	}
	if s.path != "" && u.Path == s.route() {
		return s.path
	}
	if id := extractCatalogID(u.Path, s.catalogPrefix()); id != "" {
		return s.catalog[id].Path
	}
	return ""
}
func matchingSRT(video string) string {
	path := strings.TrimSuffix(video, filepath.Ext(video)) + ".srt"
	if stat, err := os.Lstat(path); err == nil && stat.Mode().IsRegular() {
		return path
	}
	return ""
}

func (s *Server) serveCatalog(w http.ResponseWriter, r *http.Request) bool {
	s.mu.RLock()
	prefix := s.catalogPrefix()
	base := s.baseURL
	entries := s.catalog
	s.mu.RUnlock()

	if !strings.HasPrefix(r.URL.Path, prefix) {
		return false
	}
	route := strings.TrimPrefix(r.URL.Path, prefix)
	if route == "" && isHereSphereRootRequest(r) {
		if isHereSphereBrowserPageRequest(r) {
			w.Header().Set("HereSphere-JSON-Version", "1")
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, prefix+"heresphere", http.StatusFound)
			return true
		}
		return s.serveHereSphere(w, r, base, prefix, "heresphere", entries)
	}
	if route == "heresphere" || route == "heresphere/" || route == "heresphere.json" || strings.HasPrefix(route, "heresphere/") {
		return s.serveHereSphere(w, r, base, prefix, route, entries)
	}
	if route == "web" {
		s.portal(w, r, base, prefix, entries)
		return true
	}
	if route == "" || route == "deovr" || route == "deovr/" || route == "deovr.json" || route == "catalog.json" {
		if !s.awaitMetadata(r.Context()) {
			http.Error(w, "视频信息读取中，请稍后重试", 503)
			return true
		}
		numericIDs := deoVideoIDs(entries)
		list := []any{}
		ids := make([]string, 0, len(entries))
		for id := range entries {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool {
			return strings.ToLower(entries[ids[i]].Name) < strings.ToLower(entries[ids[j]].Name)
		})
		for _, id := range ids {
			e := entries[id]
			m, ok := s.videoMetadata(id)
			if !ok {
				continue
			}
			list = append(list, map[string]any{"id": numericIDs[id], "title": e.Name, "videoLength": int(math.Ceil(m.Duration)), "video_url": base + prefix + "item/" + id + ".json", "thumbnailUrl": base + prefix + "thumbnail/" + id + ".png"})
		}
		if len(entries) > 0 && len(list) == 0 {
			http.Error(w, "视频信息读取失败，请查看播放器诊断日志", 503)
			return true
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(map[string]any{"scenes": []any{map[string]any{"name": "媒体库", "list": list}}, "authorized": "0"})
		return true
	}

	if strings.HasPrefix(route, "thumbnail/") {
		id := strings.TrimSuffix(strings.TrimPrefix(route, "thumbnail/"), ".png")
		e, ok := entries[id]
		if !ok {
			http.NotFound(w, r)
			return true
		}
		s.serveThumbnail(w, r, e.Path)
		return true
	}

	if strings.HasPrefix(route, "subtitles/") && strings.HasSuffix(route, ".srt") {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return true
		}
		id := strings.TrimSuffix(strings.TrimPrefix(route, "subtitles/"), ".srt")
		entry, ok := entries[id]
		if !ok {
			http.NotFound(w, r)
			return true
		}
		path := matchingSRT(entry.Path)
		if path == "" {
			http.NotFound(w, r)
			return true
		}
		w.Header().Set("Content-Type", "application/x-subrip")
		w.Header().Set("Cache-Control", "no-store")
		http.ServeFile(w, r, path)
		return true
	}
	if strings.HasPrefix(route, "item/") {
		id := strings.TrimSuffix(strings.TrimPrefix(route, "item/"), ".json")
		e, ok := entries[id]
		if !ok {
			http.NotFound(w, r)
			return true
		}
		if !s.awaitMetadata(r.Context()) {
			http.Error(w, "视频信息读取中，请稍后重试", 503)
			return true
		}
		metadata, ready := s.videoMetadata(id)
		if !ready {
			http.Error(w, "无法读取真实视频信息", 503)
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		numericIDs := deoVideoIDs(entries)
		info := s.resolveItemVRFormat(r.Context(), id, e, metadata, true)
		description := map[string]any{
			"id":           numericIDs[id],
			"title":        e.Name,
			"videoLength":  int(math.Ceil(metadata.Duration)),
			"encodings":    []any{map[string]any{"name": metadata.Codec, "videoSources": []any{map[string]any{"resolution": metadata.Height, "url": base + prefix + "file/" + id + "/" + url.PathEscape(filepath.Base(e.Path))}}}},
			"thumbnailUrl": base + prefix + "thumbnail/" + id + ".png",
			"is3d":         info.Is3D,
			"stereoMode":   info.StereoMode,
			"screenType":   info.ScreenType,
		}
		if matchingSRT(e.Path) != "" {
			description["plugins"] = []any{map[string]any{
				"type": "subtitles", "pluginId": "subtitlesAI",
				"payload": map[string]any{"title": "简体中文", "language": "zh", "isAi": false, "version": "1.0.0"},
				"links": []any{map[string]string{"name": "zh", "url": base + prefix + "subtitles/" + id + ".srt"}},
			}}
		}
		diagnostics.Event("media.deovr.format", map[string]any{
			"screen_type": info.ScreenType,
			"stereo_mode": info.StereoMode,
			"is3d":        info.Is3D,
			"source":      info.Source,
			"width":       metadata.Width,
			"height":      metadata.Height,
		})
		json.NewEncoder(w).Encode(description)
		return true
	}
	if strings.HasPrefix(route, "file/") {
		id := strings.Split(strings.TrimPrefix(route, "file/"), "/")[0]
		e, ok := entries[id]
		if !ok {
			http.NotFound(w, r)
			return true
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			w.WriteHeader(405)
			return true
		}
		s.recordVideoClient(r)
		http.ServeFile(w, r, e.Path)
		return true
	}
	return false
}

// Called only while the server mutex is held.
func (s *Server) catalogPrefix() string {
	if s.lan {
		return "/"
	}
	return "/" + s.token + "/"
}

func (s *Server) recordVideoClient(r *http.Request) {
	if r.Method != "GET" {
		return
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsPrivate() || ip.IsLoopback() {
		return
	}
	s.mu.Lock()
	if s.lan {
		s.videoClient = ip.String()
	}
	s.mu.Unlock()
}
func (s *Server) VideoClient() string { s.mu.RLock(); defer s.mu.RUnlock(); return s.videoClient }

func (s *Server) awaitMetadata(ctx context.Context) bool {
	for {
		s.mu.RLock()
		ready := s.metadataReady
		gen := s.metadataGeneration
		s.mu.RUnlock()
		if ready == nil {
			return true
		}
		select {
		case <-ready:
			s.mu.RLock()
			same := s.metadataGeneration == gen
			s.mu.RUnlock()
			if same {
				return true
			}
		case <-ctx.Done():
			return false
		}
	}
}
func (s *Server) portal(w http.ResponseWriter, r *http.Request, base, prefix string, entries map[string]CatalogEntry) {
	type item struct{ Name, URL, Open string }
	items := []item{}
	for id, e := range entries {
		items = append(items, item{e.Name, base + prefix + "file/" + id + "/" + url.PathEscape(filepath.Base(e.Path)), "deovr://" + base + prefix + "item/" + id + ".json"})
	}
	sort.Slice(items, func(i, j int) bool { return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name) })
	page := template.Must(template.New("portal").Parse(`<!doctype html><html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>SyncPlayer 媒体库</title><style>body{background:#10141d;color:#e2e8f2;font:18px system-ui;margin:0;padding:24px}main{max-width:1000px;margin:auto}h1{font-size:26px}a{color:#a9e6db;text-decoration:none}.open{display:inline-block;background:#2c4b48;padding:16px;border-radius:12px;margin-bottom:20px}.item{background:#1c2432;border-radius:12px;margin:10px 0;padding:18px;display:flex;gap:16px;justify-content:space-between;align-items:center}.title{overflow-wrap:anywhere}.action{flex-shrink:0;font-size:15px}small{display:block;color:#a6b2c6;margin-top:6px}</style><main><h1>媒体库</h1><a class="open" href="{{.Open}}">在 DeoVR 打开媒体库</a><a href="{{.Catalog}}"> JSON 接口</a>{{range .Items}}<div class="item"><a class="title" href="{{.URL}}">{{.Name}}</a><a class="action" href="{{.Open}}">DeoVR 播放</a></div>{{end}}</main></html>`))
	// Custom URI scheme is deliberately generated by this server, never from filenames.
	type viewItem struct {
		Name, URL string
		Open      template.URL
	}
	view := []viewItem{}
	for _, i := range items {
		view = append(view, viewItem{i.Name, i.URL, template.URL(i.Open)})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	page.Execute(w, map[string]any{"Items": view, "Open": template.URL("deovr://" + base + prefix + "deovr"), "Catalog": base + prefix + "deovr"})
}

func (s *Server) getVRStore() *vrStore {
	s.mu.RLock()
	store := s.vrStore
	s.mu.RUnlock()
	return store
}

func (s *Server) ensureVisualProbe(ctx context.Context, id string, e CatalogEntry, meta VideoMetadata) *VisualProbeResult {
	store := s.getVRStore()
	info, err := os.Stat(e.Path)
	var size, modTime int64
	if err == nil {
		size = info.Size()
		modTime = info.ModTime().Unix()
		if cached, ok := store.getVisual(id, size, modTime); ok {
			return &cached
		}
	}
	s.visualOnce.Do(func() { s.visualSlots = make(chan struct{}, 2) })
	val, err, _ := s.visualGroup.Do(id, func() (any, error) {
		if size > 0 {
			if cached, ok := store.getVisual(id, size, modTime); ok {
				return cached, nil
			}
		}
		select {
		case s.visualSlots <- struct{}{}:
			defer func() { <-s.visualSlots }()
		case <-ctx.Done():
			return VisualProbeResult{}, ctx.Err()
		}
		res, err := probeVisual(ctx, e.Path, meta.Duration)
		if err != nil {
			return VisualProbeResult{}, err
		}
		if size > 0 {
			store.setVisual(id, size, modTime, res)
		}
		return res, nil
	})
	if err != nil {
		return nil
	}
	res, ok := val.(VisualProbeResult)
	if !ok {
		return nil
	}
	return &res
}

func (s *Server) resolveItemVRFormat(ctx context.Context, id string, e CatalogEntry, meta VideoMetadata, allowVisual bool) VRFormatInfo {
	store := s.getVRStore()
	var visualPtr *VisualProbeResult
	if allowVisual && NeedsVisualProbe(meta) {
		visualPtr = s.ensureVisualProbe(ctx, id, e, meta)
	} else if !allowVisual {
		if info, err := os.Stat(e.Path); err == nil {
			if cached, ok := store.getVisual(id, info.Size(), info.ModTime().Unix()); ok {
				visualPtr = &cached
			}
		}
	}

	finalFmt := ResolveVRFormat(e.Name, meta, visualPtr)
	out := VRFormatInfo{
		ID:         id,
		Name:       e.Name,
		ScreenType: finalFmt.ScreenType,
		StereoMode: finalFmt.StereoMode,
		Is3D:       finalFmt.StereoMode != "off",
		Source:     finalFmt.Source,

		Width:  meta.Width,
		Height: meta.Height,
	}
	return out
}

func (s *Server) probeSingleMetadata(ctx context.Context, id string, path string) (VideoMetadata, bool) {
	if m, ok := s.videoMetadata(id); ok {
		return m, true
	}
	pc, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pc, ToolPath("ffprobe"), "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=codec_name,width,height,sample_aspect_ratio,r_frame_rate,duration:stream_tags:stream_side_data:format=duration:format_tags", "-of", "json", path)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	data, err := cmd.Output()
	if err != nil {
		return VideoMetadata{}, false
	}
	m, err := parseMetadata(data)
	if err != nil {
		return VideoMetadata{}, false
	}
	m.ID = id
	s.mu.Lock()
	if s.metadata == nil {
		s.metadata = map[string]VideoMetadata{}
	}
	s.metadata[id] = m
	s.mu.Unlock()
	return m, true
}

func (s *Server) CatalogVRFormats() []VRFormatInfo {
	s.mu.RLock()
	entries := make(map[string]CatalogEntry, len(s.catalog))
	for k, v := range s.catalog {
		entries[k] = v
	}
	metas := make(map[string]VideoMetadata, len(s.metadata))
	for k, v := range s.metadata {
		metas[k] = v
	}
	s.mu.RUnlock()

	ids := make([]string, 0, len(entries))
	for id := range entries {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		return strings.ToLower(entries[ids[i]].Name) < strings.ToLower(entries[ids[j]].Name)
	})
	out := make([]VRFormatInfo, 0, len(ids))
	for _, id := range ids {
		out = append(out, s.resolveItemVRFormat(context.Background(), id, entries[id], metas[id], false))
	}
	return out
}

func (s *Server) ItemVRFormat(ctx context.Context, id string) (VRFormatInfo, error) {
	s.mu.RLock()
	e, ok := s.catalog[id]
	s.mu.RUnlock()
	if !ok {
		return VRFormatInfo{}, errors.New("未找到该视频条目")
	}
	meta, _ := s.probeSingleMetadata(ctx, id, e.Path)
	return s.resolveItemVRFormat(ctx, id, e, meta, true), nil
}
