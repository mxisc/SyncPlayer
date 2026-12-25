package media

import (
	"context"
	"fmt"
	"math"
	"os/exec"
	"syscall"
	"time"
)

const (
	visualWidth  = 160
	visualHeight = 90
)

func frameStdDev(gray []byte) float64 {
	if len(gray) == 0 {
		return 0
	}
	var sum, sumSq float64
	for _, b := range gray {
		v := float64(b)
		sum += v
		sumSq += v * v
	}
	n := float64(len(gray))
	mean := sum / n
	variance := sumSq/n - mean*mean
	if variance <= 0 {
		return 0
	}
	return math.Sqrt(variance)
}

func regionNCC(gray []byte, w int, x0, y0, x1, y1, rw, rh, dx int) float64 {
	const margin = 5
	if rw <= margin*2 || rh <= 0 {
		return 0
	}
	var sumA, sumB, sumAA, sumBB, sumAB float64
	var count float64
	for y := 0; y < rh; y++ {
		rowA := (y0 + y) * w
		rowB := (y1 + y) * w
		for x := margin; x < rw-margin; x++ {
			ax := x0 + x
			bx := x1 + x + dx
			va := float64(gray[rowA+ax])
			vb := float64(gray[rowB+bx])
			ea := float64(gray[rowA+ax+1]) - float64(gray[rowA+ax-1])
			eb := float64(gray[rowB+bx+1]) - float64(gray[rowB+bx-1])
			a := 0.5*va + 0.5*ea
			b := 0.5*vb + 0.5*eb
			sumA += a
			sumB += b
			sumAA += a * a
			sumBB += b * b
			sumAB += a * b
			count++
		}
	}
	if count == 0 {
		return 0
	}
	meanA := sumA / count
	meanB := sumB / count
	varA := sumAA/count - meanA*meanA
	varB := sumBB/count - meanB*meanB
	if varA <= 1e-6 || varB <= 1e-6 {
		return 0
	}
	cov := sumAB/count - meanA*meanB
	return cov / math.Sqrt(varA*varB)
}

func stereoCorrelations(gray []byte, w, h int) (sbsCorr, tbCorr float64) {
	halfW := w / 2
	sbsCorr = -1
	for dx := -4; dx <= 4; dx++ {
		c := regionNCC(gray, w, 0, 0, halfW, 0, halfW, h, dx)
		if c > sbsCorr {
			sbsCorr = c
		}
	}

	halfH := h / 2
	tbCorr = -1
	for dx := -4; dx <= 4; dx++ {
		c := regionNCC(gray, w, 0, 0, 0, halfH, w, halfH, dx)
		if c > tbCorr {
			tbCorr = c
		}
	}
	return sbsCorr, tbCorr
}

func eyeIsFisheye(gray []byte, w, x0, y0, ew, eh int) bool {
	if ew < 16 || eh < 16 {
		return false
	}
	cx := float64(ew-1) / 2.0
	cy := float64(eh-1) / 2.0
	rx := float64(ew) / 2.0
	ry := float64(eh) / 2.0

	var cornerCount, cornerDark int
	var cornerSum float64
	var innerCount int
	var innerSum, innerSq float64

	for y := 0; y < eh; y++ {
		row := (y0 + y) * w
		dy := (float64(y) - cy) / ry
		for x := 0; x < ew; x++ {
			dx := (float64(x) - cx) / rx
			r := math.Hypot(dx, dy)
			v := float64(gray[row+x0+x])
			if r > 1.05 {
				cornerCount++
				cornerSum += v
				if v < 18 {
					cornerDark++
				}
			} else if r < 0.75 {
				innerCount++
				innerSum += v
				innerSq += v * v
			}
		}
	}
	if cornerCount < 16 || innerCount < 16 {
		return false
	}
	cornerMean := cornerSum / float64(cornerCount)
	cornerDarkRatio := float64(cornerDark) / float64(cornerCount)
	if cornerMean >= 12.0 || cornerDarkRatio < 0.92 {
		return false
	}
	innerMean := innerSum / float64(innerCount)
	innerVar := innerSq/float64(innerCount) - innerMean*innerMean
	if innerMean <= 28.0 || innerVar <= 144.0 {
		return false
	}
	return true
}

func detectFisheye(gray []byte, w, h int, stereoMode string) bool {
	switch stereoMode {
	case "sbs":
		halfW := w / 2
		return eyeIsFisheye(gray, w, 0, 0, halfW, h) && eyeIsFisheye(gray, w, halfW, 0, w-halfW, h)
	case "tb":
		halfH := h / 2
		return eyeIsFisheye(gray, w, 0, 0, w, halfH) && eyeIsFisheye(gray, w, 0, halfH, w, h-halfH)
	default:
		return eyeIsFisheye(gray, w, 0, 0, w, h)
	}
}

func analyzeGrayFrames(frames [][]byte, w, h int) VisualProbeResult {
	expected := w * h
	var valid [][]byte
	for _, f := range frames {
		if len(f) == expected && frameStdDev(f) >= 8.0 {
			valid = append(valid, f)
		}
	}
	if len(valid) == 0 {
		return VisualProbeResult{}
	}

	var sumSBS, sumTB float64
	for _, f := range valid {
		sbs, tb := stereoCorrelations(f, w, h)
		sumSBS += sbs
		sumTB += tb
	}
	n := float64(len(valid))
	avgSBS := sumSBS / n
	avgTB := sumTB / n

	stereo := "off"
	if avgSBS >= 0.72 && avgSBS-avgTB >= 0.15 {
		stereo = "sbs"
	} else if avgTB >= 0.72 && avgTB-avgSBS >= 0.15 {
		stereo = "tb"
	}

	fisheyeHits := 0
	for _, f := range valid {
		if detectFisheye(f, w, h, stereo) {
			fisheyeHits++
		}
	}
	return VisualProbeResult{
		StereoMode: stereo,
		Fisheye:    fisheyeHits*2 >= len(valid),
	}
}

func extractGrayFrame(ctx context.Context, path string, sec float64) ([]byte, error) {
	ts := fmt.Sprintf("%.3f", sec)
	cmd := exec.CommandContext(ctx, ToolPath("ffmpeg"),
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-ss", ts, "-i", path,
		"-map", "0:v:0", "-an", "-sn", "-dn", "-frames:v", "1",
		"-vf", fmt.Sprintf("scale=%d:%d,format=gray", visualWidth, visualHeight),
		"-f", "rawvideo", "-pix_fmt", "gray", "pipe:1",
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Output()
}

func probeVisual(ctx context.Context, path string, duration float64) (VisualProbeResult, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	var timestamps []float64
	if duration > 6 {
		timestamps = []float64{duration * 0.25, duration * 0.60, duration * 0.40}
	} else {
		t := duration * 0.30
		if t < 0.2 {
			t = 0.2
		}
		timestamps = []float64{t}
	}

	var frames [][]byte
	validCount := 0
	expected := visualWidth * visualHeight
	for i, ts := range timestamps {
		if i == 2 && validCount >= 2 {
			break
		}
		if probeCtx.Err() != nil {
			break
		}
		raw, err := extractGrayFrame(probeCtx, path, ts)
		if err != nil || len(raw) != expected {
			continue
		}
		frames = append(frames, raw)
		if frameStdDev(raw) >= 8.0 {
			validCount++
		}
	}
	if len(frames) == 0 && probeCtx.Err() != nil {
		return VisualProbeResult{}, probeCtx.Err()
	}
	return analyzeGrayFrames(frames, visualWidth, visualHeight), nil
}
