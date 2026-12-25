package media

import (
	"path/filepath"
	"strings"
)

type VRFormat struct {
	ScreenType string `json:"screen_type"`
	StereoMode string `json:"stereo_mode"`
	Source     string `json:"source,omitempty"`
}

type VRFormatInfo struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ScreenType string `json:"screen_type"`
	StereoMode string `json:"stereo_mode"`
	Is3D       bool   `json:"is3d"`
	Source     string `json:"source"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
}

type VisualProbeResult struct {
	StereoMode string `json:"stereo_mode"`
	Fisheye    bool   `json:"fisheye"`
}

var validScreenTypes = map[string]bool{
	"flat":    true,
	"dome":    true,
	"sphere":  true,
	"fisheye": true,
	"mkx200":  true,
	"rf52":    true,
}

var validStereoModes = map[string]bool{
	"off": true,
	"sbs": true,
	"tb":  true,
}

func tokenizeFilenameVR(name string) []string {
	base := filepath.Base(name)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	lower := strings.ToLower(stem)
	return strings.FieldsFunc(lower, func(r rune) bool {
		switch r {
		case '_', '-', '.', ' ', '(', ')', '[', ']', '/', '\\':
			return true
		}
		return false
	})
}

func parseFilenameVR(name string) (screenType, stereoMode string) {
	tokens := tokenizeFilenameVR(name)
	if len(tokens) == 0 {
		return "", ""
	}

	var explicitStereo string
	var monoHint string

	// Precedence: mkx200 > rf52 > fisheye > dome > sphere > flat.
	const (
		precNone = iota
		precFlat
		precSphere
		precDome
		precFisheye
		precRF52
		precMKX200
	)
	bestProj := ""
	bestPrec := precNone
	setProj := func(proj string, prec int) {
		if prec > bestPrec {
			bestProj = proj
			bestPrec = prec
		}
	}

	for i, tok := range tokens {
		switch tok {
		case "sbs", "lr", "rl", "3dh", "hsbs", "fsbs", "lrf", "rlf", "sbsl", "sbsr", "full_sbs", "half_sbs":
			if explicitStereo == "" {
				explicitStereo = "sbs"
			}
		case "tb", "ou", "bt", "3dv", "htb", "ftb", "tbf", "ouf", "ab", "overunder", "full_tb", "half_tb":
			if explicitStereo == "" {
				explicitStereo = "tb"
			}
		case "mono", "2d":
			if monoHint == "" {
				monoHint = "off"
			}
		}

		switch tok {
		case "mkx200", "mkx220":
			setProj("mkx200", precMKX200)
		case "rf52", "canon190", "fisheye190", "vr190":
			setProj("rf52", precRF52)
		case "fisheye", "fisheye180", "vrca220", "f180":
			setProj("fisheye", precFisheye)
		case "vr180", "180x180", "180", "dome", "dh":
			setProj("dome", precDome)
		case "vr360", "360x180", "360", "sphere":
			setProj("sphere", precSphere)
		case "flat", "lrf", "rlf", "tbf", "ouf", "3df", "fsbs", "hsbs", "ftb", "htb":
			setProj("flat", precFlat)
		}

		if i+1 < len(tokens) {
			pair := tok + "_" + tokens[i+1]
			switch pair {
			case "full_sbs", "half_sbs", "left_right":
				if explicitStereo == "" {
					explicitStereo = "sbs"
				}
			case "full_tb", "half_tb", "top_bottom", "over_under":
				if explicitStereo == "" {
					explicitStereo = "tb"
				}
			}
			switch pair {
			case "full_sbs", "half_sbs", "full_tb", "half_tb":
				setProj("flat", precFlat)
			}
		}
	}

	if explicitStereo != "" {
		stereoMode = explicitStereo
	} else if monoHint != "" {
		stereoMode = monoHint
	}
	return bestProj, stereoMode
}

func inferScreenTypeFromGeometry(width, height int, sar float64, stereoMode string) (string, bool) {
	if width <= 0 || height <= 0 {
		return "", false
	}
	if sar <= 0 {
		sar = 1.0
	}
	dar := (float64(width) * sar) / float64(height)
	switch stereoMode {
	case "sbs":
		if dar >= 2.8 {
			return "flat", true
		}
		if dar >= 1.85 && dar <= 2.35 {
			return "dome", true
		}
	case "tb":
		if dar >= 0.85 && dar <= 1.25 {
			return "sphere", true
		}
		if dar >= 0.42 && dar <= 0.60 {
			return "dome", true
		}
	}
	return "", false
}

func NeedsVisualProbe(meta VideoMetadata) bool {
	return meta.MetaStereoMode == "" || (meta.MetaScreenType == "" && meta.MetaStereoMode != "off")
}

func ResolveVRFormat(name string, meta VideoMetadata, visual *VisualProbeResult) VRFormat {
	fileScreen, fileStereo := parseFilenameVR(name)

	var stereo, stereoSrc string
	if meta.MetaStereoMode != "" {
		stereo, stereoSrc = meta.MetaStereoMode, "metadata"
	} else if visual != nil && visual.StereoMode != "" {
		stereo, stereoSrc = visual.StereoMode, "visual"
	} else if fileStereo != "" {
		stereo, stereoSrc = fileStereo, "filename"
	} else {
		stereo, stereoSrc = "off", "default"
	}

	var screen, screenSrc string
	if meta.MetaScreenType != "" {
		screen, screenSrc = meta.MetaScreenType, "metadata"
	} else if visual != nil && visual.Fisheye {
		screen, screenSrc = "fisheye", "visual"
	} else if geoScreen, ok := inferScreenTypeFromGeometry(meta.Width, meta.Height, meta.SAR, stereo); ok {
		screen, screenSrc = geoScreen, "geometry"
	} else if fileScreen != "" {
		screen, screenSrc = fileScreen, "filename"
	} else {
		screen, screenSrc = "flat", "default"
	}

	src := combineFormatSources(stereoSrc, screenSrc)
	return VRFormat{ScreenType: screen, StereoMode: stereo, Source: src}
}

func combineFormatSources(stereoSrc, screenSrc string) string {
	rank := map[string]int{
		"metadata": 5,
		"visual":   4,
		"geometry": 3,
		"filename": 2,
		"default":  1,
	}
	if rank[stereoSrc] >= rank[screenSrc] && stereoSrc != "" {
		return stereoSrc
	}
	if screenSrc != "" {
		return screenSrc
	}
	return "default"
}
