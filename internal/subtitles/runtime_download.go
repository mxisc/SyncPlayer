package subtitles

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syncplayer/internal/diagnostics"
	"time"
)

const (
	defaultModelSHA256 = "1be3a9b2063867b937e64e2ec7483364a79917e157fa98c5d94b5c1fffea987b"
	defaultCUDASHA256  = "443110ddaad70d4290ab2e77179e31cf712035bbc4fad56bb4519a90c917b39c"
)

type runtimeSpec struct {
	urls   []string
	sha256 string
}

type RuntimeStatus struct {
	ModelInstalled bool   `json:"model_installed"`
	CUDAInstalled  bool   `json:"cuda_installed"`
	Downloading    string `json:"downloading,omitempty"`
	Progress       int    `json:"progress"`
	DownloadedMB   int64  `json:"downloaded_mb"`
	TotalMB        int64  `json:"total_mb"`
	Stage          string `json:"stage,omitempty"`
	Message        string `json:"message,omitempty"`
	Error          string `json:"error,omitempty"`
}

type runtimeDownloader struct {
	mu          sync.Mutex
	downloading string
	progress    int
	downloaded  int64
	total       int64
	stage       string
	message     string
	errMsg      string
	cancel      context.CancelFunc
	gen         uint64

	client    *http.Client
	modelSpec *runtimeSpec
	cudaSpec  *runtimeSpec
}

func defaultModelSpec() runtimeSpec {
	return runtimeSpec{
		urls: []string{
			"https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-small.bin",
			"https://hf-mirror.com/ggerganov/whisper.cpp/resolve/main/ggml-small.bin",
		},
		sha256: defaultModelSHA256,
	}
}

func defaultCUDASpec() runtimeSpec {
	return runtimeSpec{
		urls: []string{
			"https://github.com/ggml-org/whisper.cpp/releases/download/v1.9.2/whisper-cublas-12.4.0-bin-x64.zip",
		},
		sha256: defaultCUDASHA256,
	}
}

func fileReady(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir() && info.Size() > 0
}

func modelInstalled(root string) bool {
	return fileReady(filepath.Join(root, "runtime", "models", "ggml-small.bin"))
}

func cudaInstalled(root string) bool {
	dir := filepath.Join(root, "runtime", "whisper", "cuda")
	return fileReady(filepath.Join(dir, "whisper-cli.exe")) && fileReady(filepath.Join(dir, "ggml-cuda.dll"))
}

func (s *Service) RuntimeStatus() RuntimeStatus {
	d := &s.runtime
	d.mu.Lock()
	st := RuntimeStatus{
		ModelInstalled: modelInstalled(s.root),
		CUDAInstalled:  cudaInstalled(s.root),
		Downloading:    d.downloading,
		Progress:       d.progress,
		DownloadedMB:   d.downloaded / (1024 * 1024),
		TotalMB:        d.total / (1024 * 1024),
		Stage:          d.stage,
		Message:        d.message,
		Error:          d.errMsg,
	}
	d.mu.Unlock()
	return st
}

func (s *Service) CancelRuntimeDownload() {
	d := &s.runtime
	d.mu.Lock()
	cancel := d.cancel
	d.cancel = nil
	d.gen++
	wasDownloading := d.downloading != ""
	d.downloading = ""
	d.progress = 0
	d.downloaded = 0
	d.total = 0
	d.stage = ""
	if wasDownloading {
		d.message = "已取消下载"
		d.errMsg = ""
	}
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Service) DownloadRuntime(component string) error {
	component = strings.TrimSpace(strings.ToLower(component))
	if component != "model" && component != "cuda" {
		return errors.New("不支持的组件类型")
	}
	if component == "model" && modelInstalled(s.root) {
		return nil
	}
	if component == "cuda" && cudaInstalled(s.root) {
		return nil
	}

	d := &s.runtime
	d.mu.Lock()
	if d.downloading != "" {
		d.mu.Unlock()
		return errors.New("已有组件正在下载，请稍候或先取消")
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.gen++
	gen := d.gen
	d.cancel = cancel
	d.downloading = component
	d.progress = 0
	d.downloaded = 0
	d.total = 0
	d.stage = "downloading"
	d.errMsg = ""
	if component == "model" {
		d.message = "正在连接语音模型下载地址…"
	} else {
		d.message = "正在连接 CUDA 加速包下载地址…"
	}
	client := d.client
	var spec runtimeSpec
	if component == "model" {
		if d.modelSpec != nil {
			spec = *d.modelSpec
		} else {
			spec = defaultModelSpec()
		}
	} else {
		if d.cudaSpec != nil {
			spec = *d.cudaSpec
		} else {
			spec = defaultCUDASpec()
		}
	}
	d.mu.Unlock()

	if client == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.ResponseHeaderTimeout = 30 * time.Second
		client = &http.Client{Transport: tr}
	}

	diagnostics.Event("subtitle.runtime.download.start", map[string]any{"component": component})
	go s.runRuntimeDownload(ctx, gen, component, spec, client)
	return nil
}

func (s *Service) updateRuntimeDownload(gen uint64, fn func(d *runtimeDownloader)) {
	d := &s.runtime
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gen != gen {
		return
	}
	fn(d)
}

func (s *Service) runRuntimeDownload(ctx context.Context, gen uint64, component string, spec runtimeSpec, client *http.Client) {
	label := "语音模型"
	if component == "cuda" {
		label = "CUDA 加速包"
	}
	err := s.downloadAndInstall(ctx, gen, component, label, spec, client)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			diagnostics.Event("subtitle.runtime.download.cancel", map[string]any{"component": component})
			return
		}
		diagnostics.Event("subtitle.runtime.download.error", map[string]any{"component": component, "error": err.Error()})
		s.updateRuntimeDownload(gen, func(d *runtimeDownloader) {
			d.downloading = ""
			d.cancel = nil
			d.stage = ""
			d.errMsg = err.Error()
			d.message = label + "下载失败：" + err.Error()
		})
		return
	}
	diagnostics.Event("subtitle.runtime.download.done", map[string]any{"component": component})
	s.updateRuntimeDownload(gen, func(d *runtimeDownloader) {
		d.downloading = ""
		d.cancel = nil
		d.progress = 100
		d.stage = ""
		d.errMsg = ""
		d.message = label + "已安装"
	})
}

func (s *Service) downloadAndInstall(ctx context.Context, gen uint64, component, label string, spec runtimeSpec, client *http.Client) error {
	if len(spec.urls) == 0 {
		return errors.New("未配置下载地址")
	}
	tmpDir := filepath.Join(s.root, "runtime")
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		return fmt.Errorf("无法创建运行目录: %w", err)
	}
	tmpFile, err := os.CreateTemp(tmpDir, ".download-"+component+"-*.part")
	if err != nil {
		return fmt.Errorf("无法创建临时文件: %w", err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	var lastErr error
	downloaded := false
	for idx, rawURL := range spec.urls {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if idx > 0 {
			s.updateRuntimeDownload(gen, func(d *runtimeDownloader) {
				d.progress = 0
				d.downloaded = 0
				d.total = 0
				d.stage = "downloading"
				d.message = fmt.Sprintf("主源不可用，正在切换镜像下载%s…", label)
			})
		}
		gotHash, err := s.fetchToFile(ctx, gen, label, rawURL, tmpPath, client)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return err
			}
			lastErr = err
			continue
		}
		if spec.sha256 != "" && !strings.EqualFold(gotHash, spec.sha256) {
			lastErr = errors.New("文件校验失败，请重试")
			continue
		}
		downloaded = true
		break
	}
	if !downloaded {
		if lastErr == nil {
			lastErr = errors.New("下载失败")
		}
		return lastErr
	}

	if component == "model" {
		targetDir := filepath.Join(s.root, "runtime", "models")
		if err := os.MkdirAll(targetDir, 0755); err != nil {
			return fmt.Errorf("无法创建模型目录: %w", err)
		}
		target := filepath.Join(targetDir, "ggml-small.bin")
		_ = os.Remove(target)
		if err := os.Rename(tmpPath, target); err != nil {
			return fmt.Errorf("保存语音模型失败: %w", err)
		}
		return nil
	}

	s.updateRuntimeDownload(gen, func(d *runtimeDownloader) {
		d.stage = "extracting"
		d.progress = 99
		d.message = "正在解压并安装 CUDA 加速组件…"
	})
	return installCUDAZip(s.root, tmpPath)
}

func (s *Service) fetchToFile(ctx context.Context, gen uint64, label, rawURL, dst string, client *http.Client) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "SyncPlayer")
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("网络连接失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("服务器返回 HTTP %d", resp.StatusCode)
	}

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return "", err
	}
	defer out.Close()

	hasher := sha256.New()
	total := resp.ContentLength
	var written int64
	buf := make([]byte, 256*1024)
	lastReport := time.Time{}

	report := func(force bool) {
		now := time.Now()
		if !force && now.Sub(lastReport) < 200*time.Millisecond {
			return
		}
		lastReport = now
		pct := 0
		if total > 0 {
			pct = int(written * 99 / total)
			if pct > 99 {
				pct = 99
			}
		}
		msg := fmt.Sprintf("正在下载%s (%d MB)", label, written/(1024*1024))
		if total > 0 {
			msg = fmt.Sprintf("正在下载%s %d%% (%d / %d MB)", label, pct, written/(1024*1024), total/(1024*1024))
		}
		s.updateRuntimeDownload(gen, func(d *runtimeDownloader) {
			d.stage = "downloading"
			d.downloaded = written
			d.total = total
			d.progress = pct
			d.message = msg
		})
	}
	report(true)

	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return "", werr
			}
			_, _ = hasher.Write(buf[:n])
			written += int64(n)
			report(false)
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return "", rerr
		}
	}
	if err := out.Sync(); err != nil {
		return "", err
	}
	s.updateRuntimeDownload(gen, func(d *runtimeDownloader) {
		d.stage = "verifying"
		d.downloaded = written
		d.total = total
		d.progress = 99
		d.message = fmt.Sprintf("正在校验%s完整性…", label)
	})
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func wantedCUDAFile(base string) bool {
	low := strings.ToLower(base)
	switch low {
	case "whisper-cli.exe", "whisper.dll", "ggml.dll", "ggml-base.dll", "ggml-cuda.dll",
		"cudart64_12.dll", "cublas64_12.dll", "cublaslt64_12.dll",
		"nvrtc64_120_0.dll", "nvrtc-builtins64_124.dll":
		return true
	}
	return strings.HasPrefix(low, "ggml-cpu-") && strings.HasSuffix(low, ".dll")
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func installCUDAZip(root, zipPath string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("打开 CUDA 压缩包失败: %w", err)
	}
	defer zr.Close()

	whisperDir := filepath.Join(root, "runtime", "whisper")
	if err := os.MkdirAll(whisperDir, 0755); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(whisperDir, ".cuda-staging-")
	if err != nil {
		return err
	}
	cleanupStaging := true
	defer func() {
		if cleanupStaging {
			_ = os.RemoveAll(staging)
		}
	}()

	extracted := map[string]bool{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		clean := strings.ReplaceAll(f.Name, "\\", "/")
		base := path.Base(clean)
		if base == "." || base == "/" || !wantedCUDAFile(base) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		dst := filepath.Join(staging, base)
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
		if err != nil {
			_ = rc.Close()
			return err
		}
		_, copyErr := io.Copy(out, rc)
		closeErr := out.Close()
		_ = rc.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		extracted[strings.ToLower(base)] = true
	}

	if !extracted["whisper-cli.exe"] || !extracted["ggml-cuda.dll"] {
		return errors.New("CUDA 压缩包缺少必要文件")
	}

	// Copy bundled Visual C++ runtime DLLs from runtime/whisper if present so
	// CUDA works on fresh Windows machines without VC++ Redistributable.
	for _, crt := range []string{"msvcp140.dll", "vcruntime140.dll", "vcruntime140_1.dll", "vcomp140.dll"} {
		src := filepath.Join(whisperDir, crt)
		dst := filepath.Join(staging, crt)
		if fileReady(src) && !fileReady(dst) {
			_ = copyFile(src, dst)
		}
	}

	target := filepath.Join(whisperDir, "cuda")
	backup := target + ".old"
	_ = os.RemoveAll(backup)
	hadOld := false
	if _, err := os.Stat(target); err == nil {
		if err := os.Rename(target, backup); err != nil {
			return fmt.Errorf("替换旧版 CUDA 目录失败: %w", err)
		}
		hadOld = true
	}
	if err := os.Rename(staging, target); err != nil {
		if hadOld {
			_ = os.Rename(backup, target)
		}
		return fmt.Errorf("安装 CUDA 目录失败: %w", err)
	}
	cleanupStaging = false
	if hadOld {
		_ = os.RemoveAll(backup)
	}
	return nil
}
