package media

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syncplayer/internal/diagnostics"
)

type hereSphereLibrary struct {
	Access  int                        `json:"access"`
	Library []hereSphereLibrarySection `json:"library"`
}

type hereSphereLibrarySection struct {
	Name string   `json:"name"`
	List []string `json:"list"`
}

type hereSphereVideo struct {
	Access         int                  `json:"access"`
	Title          string               `json:"title"`
	ThumbnailImage string               `json:"thumbnailImage"`
	Duration       int64                `json:"duration"`
	Projection     string               `json:"projection,omitempty"`
	Stereo         string               `json:"stereo,omitempty"`
	FOV            float64              `json:"fov,omitempty"`
	Lens           string               `json:"lens,omitempty"`
	Subtitles      []hereSphereSubtitle `json:"subtitles,omitempty"`
	Media          []hereSphereMedia    `json:"media"`
	WriteFavorite  bool                 `json:"writeFavorite"`
	WriteRating    bool                 `json:"writeRating"`
	WriteTags      bool                 `json:"writeTags"`
	WriteHSP       bool                 `json:"writeHSP"`
}

type hereSphereSubtitle struct {
	Name     string `json:"name"`
	Language string `json:"language"`
	URL      string `json:"url"`
}

type hereSphereMedia struct {
	Name    string             `json:"name"`
	Sources []hereSphereSource `json:"sources"`
}

type hereSphereSource struct {
	Resolution int    `json:"resolution"`
	Height     int    `json:"height"`
	Width      int    `json:"width"`
	Size       int64  `json:"size,omitempty"`
	URL        string `json:"url"`
}

type matchedSubtitle struct {
	Path     string
	Name     string
	Language string
	Ext      string
	Exact    bool
}

func hereSphereFormat(info VRFormatInfo) (projection, stereo string, fov float64, lens string) {
	switch info.StereoMode {
	case "sbs":
		stereo = "sbs"
	case "tb":
		stereo = "tb"
	default:
		stereo = "mono"
	}

	switch info.ScreenType {
	case "dome":
		return "equirectangular", stereo, 180, "Linear"
	case "sphere":
		return "equirectangular360", stereo, 360, "Linear"
	case "fisheye":
		return "fisheye", stereo, 180, "Linear"
	case "rf52":
		return "fisheye", stereo, 190, "Linear"
	case "mkx200":
		return "fisheye", stereo, 200, "MKX200"
	default:
		return "perspective", stereo, 0, ""
	}
}

func normalizeSubtitleLanguage(tag string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(tag)) {
	case "zh", "zh-cn", "zh-tw", "zh-hans", "zh-hant", "chs", "cht", "cn", "sc", "tc":
		return "zh", true
	case "en", "eng":
		return "en", true
	case "ja", "jp", "jpn":
		return "ja", true
	case "ko", "kor":
		return "ko", true
	case "fr", "de", "es", "ru", "pt", "it", "bilingual":
		return strings.ToLower(strings.TrimSpace(tag)), true
	default:
		return "", false
	}
}

func subtitleExtRank(ext string) int {
	switch ext {
	case ".srt":
		return 0
	case ".ass":
		return 1
	case ".ssa":
		return 2
	default:
		return 3
	}
}

func subtitlePriority(sub matchedSubtitle) int {
	if !sub.Exact && sub.Language == "zh" {
		return 0
	}
	if sub.Exact {
		return 1
	}
	return 2
}

func matchingHereSphereSubtitles(video string) []matchedSubtitle {
	dir := filepath.Dir(video)
	base := filepath.Base(video)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if stem == "" {
		return nil
	}
	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var subs []matchedSubtitle
	for _, de := range dirEntries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		ext := strings.ToLower(filepath.Ext(name))
		if ext != ".srt" && ext != ".ass" && ext != ".ssa" {
			continue
		}
		subStem := strings.TrimSuffix(name, filepath.Ext(name))
		var exact bool
		var lang string
		if strings.EqualFold(subStem, stem) {
			exact = true
			lang = "zh"
		} else if len(subStem) > len(stem)+1 && strings.EqualFold(subStem[:len(stem)], stem) && subStem[len(stem)] == '.' {
			tag := subStem[len(stem)+1:]
			if strings.Contains(tag, ".") {
				continue
			}
			normalized, ok := normalizeSubtitleLanguage(tag)
			if !ok {
				continue
			}
			lang = normalized
		} else {
			continue
		}
		fullPath := filepath.Join(dir, name)
		stat, err := os.Lstat(fullPath)
		if err != nil || !stat.Mode().IsRegular() {
			continue
		}
		subs = append(subs, matchedSubtitle{
			Path:     fullPath,
			Name:     name,
			Language: lang,
			Ext:      ext,
			Exact:    exact,
		})
	}
	sort.Slice(subs, func(i, j int) bool {
		pi, pj := subtitlePriority(subs[i]), subtitlePriority(subs[j])
		if pi != pj {
			return pi < pj
		}
		ri, rj := subtitleExtRank(subs[i].Ext), subtitleExtRank(subs[j].Ext)
		if ri != rj {
			return ri < rj
		}
		return strings.ToLower(subs[i].Name) < strings.ToLower(subs[j].Name)
	})
	return subs
}

func drainHereSphereBody(r *http.Request) {
	if r != nil && r.Body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
	}
}

func isHereSphereRootRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.Method == http.MethodPost {
		return true
	}
	if strings.TrimSpace(r.Header.Get("HereSphere-JSON-Version")) != "" {
		return true
	}
	return strings.Contains(strings.ToLower(r.UserAgent()), "heresphere")
}

func isHereSphereBrowserPageRequest(r *http.Request) bool {
	if r == nil || r.Method != http.MethodGet || !isHereSphereRootRequest(r) {
		return false
	}
	ua := strings.ToLower(r.UserAgent())
	accept := strings.ToLower(r.Header.Get("Accept"))
	return strings.Contains(ua, "oculusbrowser") || strings.Contains(accept, "text/html")
}

func hereSphereNeedsMediaSource(r *http.Request) bool {
	if r == nil || r.Body == nil || r.Method != http.MethodPost {
		drainHereSphereBody(r)
		return true
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil || len(body) == 0 {
		return true
	}
	var req struct {
		NeedsMediaSource *bool `json:"needsMediaSource"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.NeedsMediaSource == nil {
		return true
	}
	return *req.NeedsMediaSource
}

func (s *Server) serveHereSphere(w http.ResponseWriter, r *http.Request, base, prefix, route string, entries map[string]CatalogEntry) bool {
	if route == "heresphere" || route == "heresphere/" || route == "heresphere.json" {
		w.Header().Set("HereSphere-JSON-Version", "1")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet && r.Method != http.MethodPost && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, POST, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return true
		}
		drainHereSphereBody(r)
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return true
		}
		if !s.awaitMetadata(r.Context()) {
			http.Error(w, "视频信息读取中，请稍后重试", http.StatusServiceUnavailable)
			return true
		}
		ids := make([]string, 0, len(entries))
		for id := range entries {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool {
			return strings.ToLower(entries[ids[i]].Name) < strings.ToLower(entries[ids[j]].Name)
		})
		list := make([]string, 0, len(ids))
		for _, id := range ids {
			if _, ok := s.videoMetadata(id); !ok {
				continue
			}
			list = append(list, base+prefix+"heresphere/item/"+id)
		}
		if len(entries) > 0 && len(list) == 0 {
			http.Error(w, "视频信息读取失败，请查看播放器诊断日志", http.StatusServiceUnavailable)
			return true
		}
		_ = json.NewEncoder(w).Encode(hereSphereLibrary{
			Access:  1,
			Library: []hereSphereLibrarySection{{Name: "媒体库", List: list}},
		})
		return true
	}

	if strings.HasPrefix(route, "heresphere/item/") {
		w.Header().Set("HereSphere-JSON-Version", "1")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet && r.Method != http.MethodPost && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, POST, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return true
		}
		needsMediaSource := hereSphereNeedsMediaSource(r)
		id := strings.TrimSuffix(strings.TrimPrefix(route, "heresphere/item/"), ".json")
		if id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return true
		}
		e, ok := entries[id]
		if !ok {
			http.NotFound(w, r)
			return true
		}
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return true
		}
		if !s.awaitMetadata(r.Context()) {
			http.Error(w, "视频信息读取中，请稍后重试", http.StatusServiceUnavailable)
			return true
		}
		metadata, ready := s.videoMetadata(id)
		if !ready {
			http.Error(w, "无法读取真实视频信息", http.StatusServiceUnavailable)
			return true
		}
		info := s.resolveItemVRFormat(r.Context(), id, e, metadata, needsMediaSource)
		projection, stereo, fov, lens := hereSphereFormat(info)

		var size int64
		if stat, err := os.Stat(e.Path); err == nil {
			size = stat.Size()
		}

		matchedSubs := matchingHereSphereSubtitles(e.Path)
		var subs []hereSphereSubtitle
		if len(matchedSubs) > 0 {
			subs = make([]hereSphereSubtitle, 0, len(matchedSubs))
			for i, sub := range matchedSubs {
				subs = append(subs, hereSphereSubtitle{
					Name:     sub.Name,
					Language: sub.Language,
					URL:      base + prefix + "heresphere/subtitles/" + id + "/" + strconv.Itoa(i) + "/" + url.PathEscape(sub.Name),
				})
			}
		}

		diagnostics.Event("media.heresphere.format", map[string]any{
			"projection":         projection,
			"stereo":             stereo,
			"fov":                fov,
			"lens":               lens,
			"source":             info.Source,
			"needs_media_source": needsMediaSource,
			"subtitles":          len(subs),
			"width":              metadata.Width,
			"height":             metadata.Height,
		})

		_ = json.NewEncoder(w).Encode(hereSphereVideo{
			Access:         1,
			Title:          e.Name,
			ThumbnailImage: base + prefix + "thumbnail/" + id + ".png",
			Duration:       int64(math.Round(metadata.Duration * 1000)),
			Projection:     projection,
			Stereo:         stereo,
			FOV:            fov,
			Lens:           lens,
			Subtitles:      subs,
			Media: []hereSphereMedia{{
				Name: metadata.Codec,
				Sources: []hereSphereSource{{
					Resolution: metadata.Height,
					Height:     metadata.Height,
					Width:      metadata.Width,
					Size:       size,
					URL:        base + prefix + "file/" + id + "/" + url.PathEscape(filepath.Base(e.Path)),
				}},
			}},
		})
		return true
	}

	if strings.HasPrefix(route, "heresphere/subtitles/") {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return true
		}
		parts := strings.Split(strings.TrimPrefix(route, "heresphere/subtitles/"), "/")
		if len(parts) != 3 {
			http.NotFound(w, r)
			return true
		}
		entry, ok := entries[parts[0]]
		if !ok {
			http.NotFound(w, r)
			return true
		}
		idx, err := strconv.Atoi(parts[1])
		if err != nil || idx < 0 {
			http.NotFound(w, r)
			return true
		}
		subs := matchingHereSphereSubtitles(entry.Path)
		if idx >= len(subs) || parts[2] != subs[idx].Name {
			http.NotFound(w, r)
			return true
		}
		if subs[idx].Ext == ".srt" {
			w.Header().Set("Content-Type", "application/x-subrip; charset=utf-8")
		} else {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		}
		w.Header().Set("Cache-Control", "no-store")
		http.ServeFile(w, r, subs[idx].Path)
		return true
	}

	http.NotFound(w, r)
	return true
}
