package media

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLANFeedRangeAndResolution(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sample_LR_180.mp4")
	if err := os.WriteFile(p, []byte("0123456789"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Address() != "" {
		t.Fatal("service started before requested")
	}
	if err = s.start("127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	// This fixture tests HTTP ranges, not ffprobe; the bytes are not a real video.
	s.mu.Lock()
	s.catalog = map[string]CatalogEntry{"a": {Name: filepath.Base(p), Path: p}}
	s.metadata = map[string]VideoMetadata{"a": {ID: "a", Codec: "h264", Height: 1080, Duration: 1}}
	s.mu.Unlock()
	prefix := "/" + s.token + "/"
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, httptest.NewRequest("GET", prefix, nil))
	var feed map[string]any
	if err = json.Unmarshal(rr.Body.Bytes(), &feed); err != nil || rr.Code != 200 {
		t.Fatal("invalid feed")
	}
	rr = httptest.NewRecorder()
	req := httptest.NewRequest("GET", prefix+"file/a/sample_LR_180.mp4", nil)
	req.Header.Set("Range", "bytes=2-4")
	s.ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent || rr.Body.String() != "234" {
		t.Fatal("range failed")
	}
	raw := s.baseURL + prefix + "file/a/sample_LR_180.mp4"
	if s.Resolve(raw) != p || s.Resolve("http://other.invalid"+prefix+"file/a/sample_LR_180.mp4") != "" {
		t.Fatal("URL matching failed")
	}
	rr = httptest.NewRecorder()
	s.ServeHTTP(rr, httptest.NewRequest("GET", "/invalid/file/a/video.mp4", nil))
	if rr.Code != 404 {
		t.Fatal("unauthorized file exposed")
	}
	s.Close()
	if s.Address() != "" || s.Resolve(raw) != "" {
		t.Fatal("closed service remains available")
	}
}
func TestDeoSameNameSubtitle(t *testing.T) {
	s, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	dir := t.TempDir()
	s.baseURL = "http://localhost"
	s.catalog = map[string]CatalogEntry{"a": {Name: "clip.1.mp4", Path: filepath.Join(dir, "clip.1.mp4")}}
	s.metadata = map[string]VideoMetadata{"a": {MetaStereoMode: "off", Duration: 10, Height: 1080, Codec: "h264"}}
	prefix := s.catalogPrefix()
	get := func(path string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		s.ServeHTTP(rr, httptest.NewRequest("GET", prefix+path, nil))
		return rr
	}
	const subtitle = "1\n00:00:01,000 --> 00:00:03,000\n测试\n"
	for _, name := range []string{"clip.1.zh.srt", "clip.1.srt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(subtitle), 0600); err != nil {
			t.Fatal(err)
		}
		detail := get("item/a.json")
		file := get("subtitles/a.srt")
		if detail.Code != 200 {
			t.Fatal(detail.Code)
		}
		if name == "clip.1.zh.srt" {
			if strings.Contains(detail.Body.String(), "plugins") || file.Code != 404 {
				t.Fatal("non-matching subtitle exposed")
			}
		} else if !strings.Contains(detail.Body.String(), s.baseURL+prefix+"subtitles/a.srt") || file.Code != 200 || file.Body.String() != subtitle {
			t.Fatal("missing subtitle link or incorrect content")
		}
	}
}

func TestVideoClientDetection(t *testing.T) {
	s, err := New()
	if err != nil {
		t.Fatal(err)
	}
	s.lan = true
	for _, address := range []string{"127.0.0.1:1000", "203.0.113.1:1000"} {
		r := httptest.NewRequest("GET", "/file/a/video.mp4", nil)
		r.RemoteAddr = address
		s.recordVideoClient(r)
		if s.VideoClient() != "" {
			t.Fatal("invalid client selected")
		}
	}
	r := httptest.NewRequest("HEAD", "/file/a/video.mp4", nil)
	r.RemoteAddr = "192.168.60.10:1000"
	s.recordVideoClient(r)
	if s.VideoClient() != "" {
		t.Fatal("HEAD selected device")
	}
	r.Method = "GET"
	s.recordVideoClient(r)
	if s.VideoClient() != "192.168.60.10" {
		t.Fatal("video client not recognized")
	}
	s.Close()
	if s.VideoClient() != "" {
		t.Fatal("stale device retained")
	}
}

func TestPortalAndRealMetadataDescription(t *testing.T) {
	s, err := New()
	if err != nil {
		t.Fatal(err)
	}
	s.lan = true
	s.baseURL = "http://192.168.60.2:8787"
	s.catalog = map[string]CatalogEntry{"a": {Name: "sample_LR_180.mp4", Path: "C:/sample_LR_180.mp4"}}
	s.metadata = map[string]VideoMetadata{"a": {ID: "a", Codec: "h265", Height: 2160, Duration: 42.5}}
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, httptest.NewRequest("GET", "/web", nil))
	if !strings.Contains(rr.Header().Get("Content-Type"), "text/html") || !strings.Contains(rr.Body.String(), "deovr://http://192.168.60.2:8787/deovr") {
		t.Fatal("portal entry missing")
	}
	rr = httptest.NewRecorder()
	s.ServeHTTP(rr, httptest.NewRequest("GET", "/deovr", nil))
	var feed struct {
		Scenes []struct {
			List []struct {
				ID          int32  `json:"id"`
				VideoURL    string `json:"video_url"`
				VideoLength int32  `json:"videoLength"`
			} `json:"list"`
		} `json:"scenes"`
	}
	if err = json.Unmarshal(rr.Body.Bytes(), &feed); err != nil || len(feed.Scenes) != 1 || len(feed.Scenes[0].List) != 1 || feed.Scenes[0].List[0].VideoLength != 43 {
		t.Fatal("integer feed duration missing")
	}
	feedID := feed.Scenes[0].List[0].ID
	if feedID <= 0 || feed.Scenes[0].List[0].VideoURL != s.baseURL+"/item/a.json" {
		t.Fatal("feed must use a positive integer ID without changing file-routing IDs")
	}
	rr = httptest.NewRecorder()
	s.ServeHTTP(rr, httptest.NewRequest("GET", "/item/a.json", nil))
	var detail struct {
		VideoLength int32 `json:"videoLength"`
		ID          int32 `json:"id"`
		Encodings   []struct {
			Name    string `json:"name"`
			Sources []struct {
				Resolution int `json:"resolution"`
			} `json:"videoSources"`
		} `json:"encodings"`
	}
	if err = json.Unmarshal(rr.Body.Bytes(), &detail); err != nil || detail.Encodings[0].Name != "h265" || detail.Encodings[0].Sources[0].Resolution != 2160 {
		t.Fatal("codec/resolution missing")
	}
	if detail.VideoLength != 43 {
		t.Fatal("integer detail duration missing")
	}
	if detail.ID != feedID {
		t.Fatal("feed and detail IDs must match")
	}
}
func TestUnifiedDeoEntry(t *testing.T) {
	s, _ := New()
	s.lan = true
	s.baseURL = "http://192.168.60.2:8787"
	s.catalog = map[string]CatalogEntry{}
	s.metadata = map[string]VideoMetadata{}
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, httptest.NewRequest("GET", "/", nil))
	if rr.Code != 200 || !strings.Contains(rr.Header().Get("Content-Type"), "application/json") || rr.Header().Get("Location") != "" {
		t.Fatal("root must directly serve the native feed")
	}
	for _, route := range []string{"/deovr", "/deovr/", "/deovr.json"} {
		rr = httptest.NewRecorder()
		s.ServeHTTP(rr, httptest.NewRequest("GET", route, nil))
		if rr.Code != 200 || !strings.Contains(rr.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("missing feed alias %s", route)
		}
	}
}

func TestDeoItemAlwaysOutputsVRFieldsAndOverride(t *testing.T) {
	s, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetVRStorePath(filepath.Join(t.TempDir(), "vr-formats.json"))
	s.lan = true
	s.baseURL = "http://192.168.60.2:8787"
	s.catalog = map[string]CatalogEntry{
		"eva":   {Name: "Eva_8K_LR_180.mp4", Path: "C:/Eva_8K_LR_180.mp4"},
		"kafka": {Name: "7.1 KAFKA - VR3D_LRF_Full_SBS.mp4", Path: "C:/kafka.mp4"},
		"flat":  {Name: "The Flatmates.mp4", Path: "C:/flatmates.mp4"},
	}
	s.metadata = map[string]VideoMetadata{
		"eva":   {ID: "eva", Codec: "h265", Width: 7680, Height: 4320, SAR: 1, Duration: 60},
		"kafka": {ID: "kafka", Codec: "h265", Width: 7680, Height: 2160, SAR: 1, Duration: 60},
		"flat":  {ID: "flat", Codec: "h264", Width: 1920, Height: 1080, SAR: 1, Duration: 60, MetaStereoMode: "off"},
	}

	assertItem := func(id, wantScreen, wantStereo string, want3D bool) {
		t.Helper()
		rr := httptest.NewRecorder()
		s.ServeHTTP(rr, httptest.NewRequest("GET", "/item/"+id+".json", nil))
		if rr.Code != 200 {
			t.Fatalf("%s status %d", id, rr.Code)
		}
		if rr.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s missing no-store cache header", id)
		}
		var out struct {
			ScreenType string `json:"screenType"`
			StereoMode string `json:"stereoMode"`
			Is3D       bool   `json:"is3d"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.ScreenType != wantScreen || out.StereoMode != wantStereo || out.Is3D != want3D {
			t.Fatalf("%s got %+v, want (%s, %s, %v)", id, out, wantScreen, wantStereo, want3D)
		}
	}

	assertItem("eva", "dome", "sbs", true)
	assertItem("kafka", "flat", "sbs", true)
	assertItem("flat", "flat", "off", false)

	if err := s.getVRStore().setOverride("kafka", VRFormat{ScreenType: "dome", StereoMode: "sbs"}, false); err != nil {
		t.Fatal(err)
	}
	assertItem("kafka", "flat", "sbs", true)
}

func TestRestartRecreatesThumbCtx(t *testing.T) {
	s, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.start("127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.start("127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if s.thumbCtx == nil || s.thumbCtx.Err() != nil {
		t.Fatal("thumbCtx must be active after restart")
	}
}

func TestHereSphereFeedDetailAndSubtitles(t *testing.T) {
	s, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	dir := t.TempDir()
	videoPath := filepath.Join(dir, "clip.mp4")
	if err := os.WriteFile(videoPath, []byte("0123456789"), 0600); err != nil {
		t.Fatal(err)
	}
	const srtText = "1\n00:00:01,000 --> 00:00:03,000\n中文字幕\n"
	const zhSrtText = "1\n00:00:01,000 --> 00:00:03,000\n简体\n"
	const assText = "[Script Info]\nTitle: test\n"
	for name, body := range map[string]string{
		"clip.srt":    srtText,
		"clip.zh.srt": zhSrtText,
		"clip.ass":    assText,
		"clip.1.srt":  "ignored numeric suffix",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}

	s.lan = true
	s.baseURL = "https://vr.example.invalid"
	s.server = &http.Server{}
	s.catalog = map[string]CatalogEntry{
		"a": {Name: "clip.mp4", Path: videoPath},
		"b": {Name: "mkx_test.mp4", Path: filepath.Join(dir, "mkx_test.mp4")},
	}
	s.metadata = map[string]VideoMetadata{
		"a": {ID: "a", Codec: "h265", Width: 7680, Height: 3840, SAR: 1, Duration: 42.5, MetaScreenType: "dome", MetaStereoMode: "sbs"},
		"b": {ID: "b", Codec: "h264", Width: 3840, Height: 1920, SAR: 1, Duration: 10, MetaScreenType: "mkx200", MetaStereoMode: "sbs"},
	}

	if got := s.Address(); got != "https://vr.example.invalid" {
		t.Fatalf("Address = %q", got)
	}

	for _, method := range []string{"HEAD", "GET", "POST"} {
		for _, route := range []string{"/heresphere", "/heresphere/", "/heresphere.json"} {
			rr := httptest.NewRecorder()
			s.ServeHTTP(rr, httptest.NewRequest(method, route, nil))
			if rr.Code != http.StatusOK || rr.Header().Get("HereSphere-JSON-Version") != "1" {
				t.Fatalf("%s %s status=%d ver=%q", method, route, rr.Code, rr.Header().Get("HereSphere-JSON-Version"))
			}
			if method != "HEAD" {
				var idx struct {
					Access  int `json:"access"`
					Library []struct {
						Name string   `json:"name"`
						List []string `json:"list"`
					} `json:"library"`
				}
				if err := json.Unmarshal(rr.Body.Bytes(), &idx); err != nil || idx.Access != 1 || len(idx.Library) != 1 || len(idx.Library[0].List) != 2 {
					t.Fatalf("%s %s invalid index: %s", method, route, rr.Body.String())
				}
				if idx.Library[0].List[0] != "https://vr.example.invalid/heresphere/item/a" {
					t.Fatalf("unexpected item url: %v", idx.Library[0].List)
				}
			}
		}
	}

	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, httptest.NewRequest("POST", "/heresphere/item/a", strings.NewReader(`{"needsMediaSource":true}`)))
	if rr.Code != http.StatusOK || rr.Header().Get("HereSphere-JSON-Version") != "1" {
		t.Fatalf("detail status=%d", rr.Code)
	}
	var detail struct {
		Access     int     `json:"access"`
		Title      string  `json:"title"`
		Duration   int64   `json:"duration"`
		Projection string  `json:"projection"`
		Stereo     string  `json:"stereo"`
		FOV        float64 `json:"fov"`
		Lens       string  `json:"lens"`
		Subtitles  []struct {
			Name     string `json:"name"`
			Language string `json:"language"`
			URL      string `json:"url"`
		} `json:"subtitles"`
		Media []struct {
			Sources []struct {
				Size int64  `json:"size"`
				URL  string `json:"url"`
			} `json:"sources"`
		} `json:"media"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Access != 1 || detail.Duration != 42500 || detail.Projection != "equirectangular" || detail.Stereo != "sbs" || detail.FOV != 180 || detail.Lens != "Linear" {
		t.Fatalf("unexpected detail: %+v", detail)
	}
	if len(detail.Media) != 1 || len(detail.Media[0].Sources) != 1 || detail.Media[0].Sources[0].Size != 10 || detail.Media[0].Sources[0].URL != "https://vr.example.invalid/file/a/clip.mp4" {
		t.Fatalf("unexpected media: %+v", detail.Media)
	}
	if len(detail.Subtitles) != 3 {
		t.Fatalf("expected 3 subtitles (excluding clip.1.srt), got %+v", detail.Subtitles)
	}
	if detail.Subtitles[0].Name != "clip.zh.srt" || detail.Subtitles[0].Language != "zh" || detail.Subtitles[1].Name != "clip.srt" || detail.Subtitles[2].Name != "clip.ass" {
		t.Fatalf("unexpected subtitle order/metadata: %+v", detail.Subtitles)
	}

	subRR := httptest.NewRecorder()
	s.ServeHTTP(subRR, httptest.NewRequest("GET", "/heresphere/subtitles/a/0/clip.zh.srt", nil))
	if subRR.Code != http.StatusOK || !strings.Contains(subRR.Header().Get("Content-Type"), "utf-8") || subRR.Body.String() != zhSrtText {
		t.Fatalf("subtitle fetch failed: code=%d ct=%q", subRR.Code, subRR.Header().Get("Content-Type"))
	}
	badSubRR := httptest.NewRecorder()
	s.ServeHTTP(badSubRR, httptest.NewRequest("GET", "/heresphere/subtitles/a/0/wrong.srt", nil))
	if badSubRR.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for mismatched subtitle name, got %d", badSubRR.Code)
	}

	mkxRR := httptest.NewRecorder()
	s.ServeHTTP(mkxRR, httptest.NewRequest("GET", "/heresphere/item/b", nil))
	var mkxDetail struct {
		Projection string  `json:"projection"`
		FOV        float64 `json:"fov"`
		Lens       string  `json:"lens"`
	}
	if err := json.Unmarshal(mkxRR.Body.Bytes(), &mkxDetail); err != nil || mkxDetail.Projection != "fisheye" || mkxDetail.FOV != 200 || mkxDetail.Lens != "MKX200" {
		t.Fatalf("unexpected mkx200 mapping: %+v err=%v", mkxDetail, err)
	}

	if s.Resolve("https://vr.example.invalid/heresphere/item/a") != videoPath || s.Resolve("http://other.invalid/heresphere/item/a") != "" {
		t.Fatal("Resolve failed for HereSphere item URLs")
	}
	if s.ResolveID("https://vr.example.invalid/heresphere/item/a") != "a" || s.ResolveID("https://vr.example.invalid/file/a/clip.mp4") != "a" {
		t.Fatal("ResolveID failed for HereSphere/file URLs")
	}
}

func TestRootDispatchesDeoVRAndHereSphereByHeaders(t *testing.T) {
	s, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.lan = true
	s.baseURL = "https://vr.example.invalid"
	s.catalog = map[string]CatalogEntry{"a": {Name: "clip.mp4", Path: "C:/clip.mp4"}}
	s.metadata = map[string]VideoMetadata{"a": {ID: "a", Codec: "h265", Width: 3840, Height: 1920, Duration: 30}}

	// POST / -> HereSphere JSON
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64; Quest 3) OculusBrowser/38.4 HereSphere/0.11.6 Quest2")
	s.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || rr.Header().Get("HereSphere-JSON-Version") != "1" || !strings.Contains(rr.Body.String(), `"library"`) {
		t.Fatalf("POST / did not serve HereSphere: code=%d ver=%q body=%s", rr.Code, rr.Header().Get("HereSphere-JSON-Version"), rr.Body.String())
	}

	// GET / from HereSphere 2D browser (OculusBrowser / text/html) -> 302 redirect to /heresphere
	rr = httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64; Quest 3) OculusBrowser/38.4 HereSphere/0.11.6 Quest2")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	s.ServeHTTP(rr, req)
	if rr.Code != http.StatusFound || rr.Header().Get("Location") != "/heresphere" || rr.Header().Get("HereSphere-JSON-Version") != "1" || rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET / from HereSphere browser did not redirect to /heresphere: code=%d loc=%q ver=%q cc=%q", rr.Code, rr.Header().Get("Location"), rr.Header().Get("HereSphere-JSON-Version"), rr.Header().Get("Cache-Control"))
	}
	rrFollow := httptest.NewRecorder()
	reqFollow := httptest.NewRequest("GET", rr.Header().Get("Location"), nil)
	reqFollow.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64; Quest 3) OculusBrowser/38.4 HereSphere/0.11.6 Quest2")
	reqFollow.Header.Set("Accept", "text/html,application/xhtml+xml")
	s.ServeHTTP(rrFollow, reqFollow)
	if rrFollow.Code != http.StatusOK || rrFollow.Header().Get("HereSphere-JSON-Version") != "1" || !strings.Contains(rrFollow.Header().Get("Content-Type"), "application/json") || !strings.Contains(rrFollow.Body.String(), `"library"`) {
		t.Fatalf("followed /heresphere did not serve JSON library: code=%d ct=%q ver=%q body=%s", rrFollow.Code, rrFollow.Header().Get("Content-Type"), rrFollow.Header().Get("HereSphere-JSON-Version"), rrFollow.Body.String())
	}

	// GET / with HereSphere-JSON-Version header (non-browser) -> HereSphere JSON
	rr = httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/", nil)
	req.Header.Set("HereSphere-JSON-Version", "1")
	s.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || rr.Header().Get("HereSphere-JSON-Version") != "1" || !strings.Contains(rr.Body.String(), `"library"`) {
		t.Fatalf("GET / with HereSphere header failed: code=%d", rr.Code)
	}

	// GET / and HEAD / with native HereSphere User-Agent (non-browser) -> HereSphere JSON
	for _, method := range []string{"GET", "HEAD"} {
		rr = httptest.NewRecorder()
		req = httptest.NewRequest(method, "/", nil)
		req.Header.Set("User-Agent", "HereSphere/0.11")
		s.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK || rr.Header().Get("HereSphere-JSON-Version") != "1" {
			t.Fatalf("%s / with HereSphere UA failed: code=%d ver=%q", method, rr.Code, rr.Header().Get("HereSphere-JSON-Version"))
		}
	}

	// GET / with DeoVR User-Agent -> DeoVR JSON without HereSphere header
	rr = httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 HMD/17 [DEO15.10.3947]/meta-store")
	s.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || rr.Header().Get("HereSphere-JSON-Version") != "" || !strings.Contains(rr.Body.String(), `"scenes"`) {
		t.Fatalf("GET / with DeoVR UA failed: code=%d ver=%q body=%s", rr.Code, rr.Header().Get("HereSphere-JSON-Version"), rr.Body.String())
	}
}

func TestHereSphereNeedsMediaSourceParsing(t *testing.T) {
	if hereSphereNeedsMediaSource(httptest.NewRequest("POST", "/heresphere/item/a", strings.NewReader(`{"needsMediaSource":false}`))) {
		t.Fatal("expected false when needsMediaSource is false")
	}
	for _, tc := range []struct {
		method string
		body   string
	}{
		{"POST", `{"needsMediaSource":true}`},
		{"POST", `{}`},
		{"POST", ``},
		{"POST", `{invalid`},
		{"GET", `{"needsMediaSource":false}`},
	} {
		if !hereSphereNeedsMediaSource(httptest.NewRequest(tc.method, "/heresphere/item/a", strings.NewReader(tc.body))) {
			t.Fatalf("expected true for %s %q", tc.method, tc.body)
		}
	}

	s, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.lan = true
	s.baseURL = "https://vr.example.invalid"
	s.catalog = map[string]CatalogEntry{"a": {Name: "clip.mp4", Path: "C:/clip.mp4"}}
	s.metadata = map[string]VideoMetadata{"a": {ID: "a", Codec: "h265", Width: 7680, Height: 2160, SAR: 1, Duration: 30}}

	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, httptest.NewRequest("POST", "/heresphere/item/a", strings.NewReader(`{"needsMediaSource":false}`)))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"title":"clip.mp4"`) {
		t.Fatalf("POST /heresphere/item/a with needsMediaSource=false failed: code=%d body=%s", rr.Code, rr.Body.String())
	}
}
