package media

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syncplayer/internal/diagnostics"
	"syscall"
	"time"
)

type VideoMetadata struct {
	ID             string  `json:"id"`
	Codec          string  `json:"codec"`
	Height         int     `json:"height"`
	Width          int     `json:"width"`
	SAR            float64 `json:"sar"`
	FPS            float64 `json:"fps"`
	Duration       float64 `json:"duration"`
	MetaScreenType string  `json:"meta_screen_type,omitempty"`
	MetaStereoMode string  `json:"meta_stereo_mode,omitempty"`
}

func parseSampleAspectRatio(raw string) float64 {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) != 2 {
		return 1.0
	}
	num, err1 := strconv.ParseFloat(parts[0], 64)
	den, err2 := strconv.ParseFloat(parts[1], 64)
	if err1 != nil || err2 != nil || num <= 0 || den <= 0 || math.IsNaN(num) || math.IsNaN(den) {
		return 1.0
	}
	sar := num / den
	if math.IsNaN(sar) || math.IsInf(sar, 0) || sar <= 0 {
		return 1.0
	}
	return sar
}

func lookupTagCaseInsensitive(tags map[string]string, keys ...string) string {
	for _, want := range keys {
		for k, v := range tags {
			if strings.EqualFold(k, want) {
				if trimmed := strings.TrimSpace(v); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return ""
}

func mapTagStereoMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "left_right", "right_left", "side_by_side", "sbs", "block_lr", "block_rl", "1", "11":
		return "sbs"
	case "top_bottom", "bottom_top", "tb", "2", "3":
		return "tb"
	case "mono", "off", "0":
		return "off"
	default:
		return ""
	}
}

func mapTagProjection(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "equirectangular180", "half_equirectangular", "dome":
		return "dome"
	case "equirectangular", "cubemap", "sphere":
		return "sphere"
	case "fisheye":
		return "fisheye"
	case "flat", "rectangular":
		return "flat"
	default:
		return ""
	}
}

func parseMetadata(data []byte) (VideoMetadata, error) {
	var p struct {
		Streams []struct {
			Codec             string            `json:"codec_name"`
			Height            int               `json:"height"`
			Width             int               `json:"width"`
			SampleAspectRatio string            `json:"sample_aspect_ratio"`
			Rate              string            `json:"r_frame_rate"`
			Duration          string            `json:"duration"`
			Tags              map[string]string `json:"tags"`
			SideDataList      []struct {
				SideDataType string  `json:"side_data_type"`
				Type         string  `json:"type"`
				Projection   string  `json:"projection"`
				BoundLeft    float64 `json:"bound_left"`
				BoundRight   float64 `json:"bound_right"`
			} `json:"side_data_list"`
		} `json:"streams"`
		Format struct {
			Duration string            `json:"duration"`
			Tags     map[string]string `json:"tags"`
		} `json:"format"`
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return VideoMetadata{}, err
	}
	if len(p.Streams) == 0 {
		return VideoMetadata{}, errors.New("no video")
	}
	v := p.Streams[0]
	d, _ := strconv.ParseFloat(p.Format.Duration, 64)
	if d <= 0 || math.IsNaN(d) || math.IsInf(d, 0) {
		d, _ = strconv.ParseFloat(v.Duration, 64)
	}
	if v.Height <= 0 || v.Codec == "" || d <= 0 || math.IsNaN(d) || math.IsInf(d, 0) {
		return VideoMetadata{}, errors.New("invalid metadata")
	}
	if v.Codec == "hevc" {
		v.Codec = "h265"
	}
	var fps float64
	if parts := strings.Split(v.Rate, "/"); len(parts) == 2 {
		n, _ := strconv.ParseFloat(parts[0], 64)
		den, _ := strconv.ParseFloat(parts[1], 64)
		if den > 0 {
			fps = n / den
		}
	}
	var metaScreenType, metaStereoMode string
	for _, sd := range v.SideDataList {
		switch strings.ToLower(strings.TrimSpace(sd.SideDataType)) {
		case "stereo 3d":
			if metaStereoMode == "" {
				typ := strings.ToLower(strings.TrimSpace(sd.Type))
				switch {
				case strings.Contains(typ, "side by side"):
					metaStereoMode = "sbs"
				case strings.Contains(typ, "top and bottom"):
					metaStereoMode = "tb"
				case typ == "2d":
					metaStereoMode = "off"
				}
			}
		case "spherical mapping":
			if metaScreenType == "" {
				proj := strings.ToLower(strings.TrimSpace(sd.Projection))
				switch {
				case strings.Contains(proj, "equirectangular"):
					if sd.BoundLeft+sd.BoundRight >= 1500000000 {
						metaScreenType = "dome"
					} else {
						metaScreenType = "sphere"
					}
				case strings.Contains(proj, "fisheye"):
					metaScreenType = "fisheye"
				case strings.Contains(proj, "cubemap"), strings.Contains(proj, "mesh"):
					metaScreenType = "sphere"
				}
			}
		}
	}
	if metaStereoMode == "" {
		if raw := lookupTagCaseInsensitive(v.Tags, "stereo_mode"); raw != "" {
			metaStereoMode = mapTagStereoMode(raw)
		}
	}
	if metaStereoMode == "" {
		if raw := lookupTagCaseInsensitive(p.Format.Tags, "stereo_mode"); raw != "" {
			metaStereoMode = mapTagStereoMode(raw)
		}
	}
	if metaScreenType == "" {
		if raw := lookupTagCaseInsensitive(v.Tags, "projection", "projection_type"); raw != "" {
			metaScreenType = mapTagProjection(raw)
		}
	}
	if metaScreenType == "" {
		if raw := lookupTagCaseInsensitive(p.Format.Tags, "projection", "projection_type"); raw != "" {
			metaScreenType = mapTagProjection(raw)
		}
	}
	if metaScreenType == "" {
		spherical := lookupTagCaseInsensitive(v.Tags, "spherical")
		if spherical == "" {
			spherical = lookupTagCaseInsensitive(p.Format.Tags, "spherical")
		}
		if spherical == "1" || strings.EqualFold(spherical, "true") {
			metaScreenType = "sphere"
		}
	}
	return VideoMetadata{
		Codec:          v.Codec,
		Height:         v.Height,
		Width:          v.Width,
		SAR:            parseSampleAspectRatio(v.SampleAspectRatio),
		FPS:            fps,
		Duration:       d,
		MetaScreenType: metaScreenType,
		MetaStereoMode: metaStereoMode,
	}, nil
}
func (s *Server) videoMetadata(id string) (VideoMetadata, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.metadata[id]
	return m, ok && m.Height > 0 && m.Duration > 0 && m.Codec != ""
}
func (s *Server) probeCatalog(entries map[string]CatalogEntry) {
	s.mu.Lock()
	if s.metadataCancel != nil {
		s.metadataCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	s.metadataCancel = cancel
	s.metadataReady = ready
	s.metadata = map[string]VideoMetadata{}
	s.metadataGeneration++
	generation := s.metadataGeneration
	s.mu.Unlock()
	go func() {
		defer close(ready)
		defer cancel()
		jobs := make(chan string)
		var wg sync.WaitGroup
		count := 0
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for id := range jobs {
					pc, stop := context.WithTimeout(ctx, 15*time.Second)
					cmd := exec.CommandContext(pc, ToolPath("ffprobe"), "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=codec_name,width,height,sample_aspect_ratio,r_frame_rate,duration:stream_tags:stream_side_data:format=duration:format_tags", "-of", "json", entries[id].Path)
					cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
					data, err := cmd.Output()
					stop()
					if err != nil {
						continue
					}
					m, err := parseMetadata(data)
					if err != nil {
						continue
					}
					m.ID = id
					s.mu.Lock()
					if generation == s.metadataGeneration && ctx.Err() == nil {
						s.metadata[id] = m
						count++
					}
					s.mu.Unlock()
				}
			}()
		}
		for id := range entries {
			select {
			case jobs <- id:
			case <-ctx.Done():
				close(jobs)
				wg.Wait()
				return
			}
		}
		close(jobs)
		wg.Wait()
		diagnostics.Event("media.metadata.complete", map[string]any{"total": len(entries), "ready": count, "failed": count != len(entries)})
	}()
}
