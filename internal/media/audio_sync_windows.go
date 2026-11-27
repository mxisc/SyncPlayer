package media

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
)

func AnalyzeAudioSync(ctx context.Context, path string) (AudioSync, error) {
	cmd := exec.CommandContext(ctx, ToolPath("ffmpeg"), "-nostdin", "-v", "error",
		"-i", path, "-map", "0:a:0", "-af", "aresample=8000:async=1:first_pts=0",
		"-ac", "2", "-c:a", "pcm_s16le", "-f", "s16le", "pipe:1")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return AudioSync{}, err
	}
	if err = cmd.Start(); err != nil {
		return AudioSync{}, err
	}
	result, readErr := readAudioSync(stdout)
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return AudioSync{}, ctx.Err()
	}
	if readErr != nil {
		return AudioSync{}, readErr
	}
	if waitErr != nil || len(result.Envelope) < 2 {
		return AudioSync{}, errors.New("无法分析音轨，请确认媒体有可读取的音轨且 FFmpeg 可用")
	}
	return result, nil
}
