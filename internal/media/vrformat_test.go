package media

import (
	"path/filepath"
	"testing"
)

func TestParseFilenameVR(t *testing.T) {
	cases := []struct {
		name   string
		screen string
		stereo string
	}{
		{"VaM MiniMovie - Eva The Bad Student_8K_60FPS_LR_180.mp4", "dome", "sbs"},
		{"7.1 KAFKA - VR3D_LRF_Full_SBS.mp4", "flat", "sbs"},
		{"The Flatmates.mp4", "", ""},
		{"Video_1800p.mp4", "", ""},
		{"Clip_180_Full_SBS.mp4", "dome", "sbs"},
		{"Clip_MKX200_SBS.mp4", "mkx200", "sbs"},
		{"Clip_RF52_LR.mp4", "rf52", "sbs"},
		{"Clip_360_TB.mp4", "sphere", "tb"},
		{"Clip_Half_TB.mp4", "flat", "tb"},
	}
	for _, tc := range cases {
		st, sm := parseFilenameVR(tc.name)
		if st != tc.screen || sm != tc.stereo {
			t.Fatalf("parseFilenameVR(%q) = (%q, %q), want (%q, %q)", tc.name, st, sm, tc.screen, tc.stereo)
		}
	}
}

func TestResolveVRFormatPriority(t *testing.T) {
	meta := VideoMetadata{Width: 7680, Height: 2160, SAR: 1, MetaScreenType: "sphere", MetaStereoMode: "tb"}
	// Metadata overrides conflicting filename.
	got := ResolveVRFormat("Clip_LR_180.mp4", meta, nil)
	if got.ScreenType != "sphere" || got.StereoMode != "tb" || got.Source != "metadata" {
		t.Fatalf("metadata priority failed: %+v", got)
	}

}

func TestGeometryInference(t *testing.T) {
	cases := []struct {
		w, h   int
		stereo string
		want   string
	}{
		{7680, 2160, "sbs", "flat"},
		{7680, 3840, "sbs", "dome"},
		{4096, 4096, "tb", "sphere"},
		{3840, 1920, "off", "flat"},
	}
	for _, tc := range cases {
		got := ResolveVRFormat("untitled.mp4", VideoMetadata{Width: tc.w, Height: tc.h, SAR: 1}, &VisualProbeResult{StereoMode: tc.stereo})
		if got.ScreenType != tc.want || got.StereoMode != tc.stereo {
			t.Fatalf("geometry(%dx%d, %s) = %+v, want %s", tc.w, tc.h, tc.stereo, got, tc.want)
		}
	}
}

func TestResolveVRFormatUsesPictureBeforeFilename(t *testing.T) {
	meta := VideoMetadata{Width: 7680, Height: 2160}
	if !NeedsVisualProbe(meta) {
		t.Fatal("expected a visual probe when metadata lacks VR tags")
	}
	visual := &VisualProbeResult{StereoMode: "sbs"}
	got := ResolveVRFormat("Clip_TB_180.mp4", meta, visual)
	if got.ScreenType != "flat" || got.StereoMode != "sbs" {
		t.Fatalf("picture should take priority over filename: %+v", got)
	}

	meta.Height = 4320
	got = ResolveVRFormat("Clip_TB_180.mp4", meta, visual)
	if got.ScreenType != "dome" || got.StereoMode != "sbs" {
		t.Fatalf("filename should supply projection when geometry is inconclusive: %+v", got)
	}
}

func makeTexturedEye(ew, eh int, offset int) []byte {
	buf := make([]byte, ew*eh)
	for y := 0; y < eh; y++ {
		for x := 0; x < ew; x++ {
			sx := x + offset
			v := 128 + ((sx*17 + y*11) % 90) - 45
			if (sx/8+y/6)%2 == 0 {
				v += 25
			}
			if v < 0 {
				v = 0
			}
			if v > 255 {
				v = 255
			}
			buf[y*ew+x] = byte(v)
		}
	}
	return buf
}

func TestAnalyzeGrayFrames(t *testing.T) {
	w, h := visualWidth, visualHeight
	halfW, halfH := w/2, h/2

	// Synthetic SBS with 2px horizontal disparity.
	sbs := make([]byte, w*h)
	left := makeTexturedEye(halfW, h, 0)
	right := makeTexturedEye(halfW, h, 2)
	for y := 0; y < h; y++ {
		copy(sbs[y*w:y*w+halfW], left[y*halfW:(y+1)*halfW])
		copy(sbs[y*w+halfW:(y+1)*w], right[y*halfW:(y+1)*halfW])
	}
	blank := make([]byte, w*h)
	res := analyzeGrayFrames([][]byte{blank, sbs}, w, h)
	if res.StereoMode != "sbs" || res.Fisheye {
		t.Fatalf("expected sbs non-fisheye, got %+v", res)
	}

	// Synthetic TB with 2px horizontal disparity.
	tb := make([]byte, w*h)
	top := makeTexturedEye(w, halfH, 0)
	bot := makeTexturedEye(w, halfH, 2)
	copy(tb[:w*halfH], top)
	copy(tb[w*halfH:], bot)
	res = analyzeGrayFrames([][]byte{tb}, w, h)
	if res.StereoMode != "tb" || res.Fisheye {
		t.Fatalf("expected tb non-fisheye, got %+v", res)
	}

	// Horizontally mirrored 2D scene must NOT trigger SBS.
	mirrored := make([]byte, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < halfW; x++ {
			v := left[y*halfW+x]
			mirrored[y*w+x] = v
			mirrored[y*w+(w-1-x)] = v
		}
	}
	res = analyzeGrayFrames([][]byte{mirrored}, w, h)
	if res.StereoMode != "off" {
		t.Fatalf("mirrored 2D falsely detected as %q", res.StereoMode)
	}

	// Circular black-corner fisheye SBS.
	fisheye := make([]byte, w*h)
	copy(fisheye, sbs)
	for eye := 0; eye < 2; eye++ {
		x0 := eye * halfW
		cx := float64(halfW-1) / 2.0
		cy := float64(h-1) / 2.0
		rx := float64(halfW) / 2.0
		ry := float64(h) / 2.0
		for y := 0; y < h; y++ {
			for x := 0; x < halfW; x++ {
				dx := (float64(x) - cx) / rx
				dy := (float64(y) - cy) / ry
				if dx*dx+dy*dy > 0.92*0.92 {
					fisheye[y*w+x0+x] = 0
				}
			}
		}
	}
	res = analyzeGrayFrames([][]byte{fisheye}, w, h)
	if res.StereoMode != "sbs" || !res.Fisheye {
		t.Fatalf("expected sbs fisheye, got %+v", res)
	}
}

func TestVRStorePersistenceAndInvalidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vr-formats.json")
	store := newVRStore(path)
	if err := store.setOverride("id1", VRFormat{ScreenType: "dome", StereoMode: "sbs"}, false); err != nil {
		t.Fatal(err)
	}
	store.setVisual("id1", 1000, 2000, VisualProbeResult{StereoMode: "sbs", Fisheye: false})

	reloaded := newVRStore(path)
	ov, ok := reloaded.getOverride("id1")
	if !ok || ov.ScreenType != "dome" || ov.StereoMode != "sbs" {
		t.Fatalf("override reload mismatch: %+v, ok=%v", ov, ok)
	}
	vis, ok := reloaded.getVisual("id1", 1000, 2000)
	if !ok || vis.StereoMode != "sbs" {
		t.Fatalf("visual reload mismatch: %+v, ok=%v", vis, ok)
	}
	if _, ok := reloaded.getVisual("id1", 1001, 2000); ok {
		t.Fatal("visual cache must invalidate on size/mtime change")
	}
}
