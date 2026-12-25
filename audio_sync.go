package main

import (
	"context"
	"errors"
	"time"

	"syncplayer/internal/media"
	"syncplayer/internal/script"
)

func (a *App) setAudioMediaLocked(path, deoSource string) {
	if a.audioCancel != nil {
		a.audioCancel()
		a.audioCancel = nil
	}
	a.audioGeneration++
	a.audioPath = path
	a.audioDeoSource = deoSource
	a.audioSync = media.AudioSync{}
	a.audioAnalyzedPath = ""
}

func (a *App) SetSyncSource(source string) error {
	if source != "script" && source != "audio" {
		return errors.New("同步来源无效")
	}
	a.outputMu.Lock()
	defer a.outputMu.Unlock()
	if err := a.stopOutput(); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.syncSource = source
	if source == "script" && a.audioCancel != nil {
		a.audioCancel()
		a.audioCancel = nil
		a.audioGeneration++
	}
	return nil
}

func (a *App) AudioSyncEnvelope() ([]script.Action, error) {
	a.mu.Lock()
	if a.syncSource != "audio" || a.audioPath == "" {
		a.mu.Unlock()
		return nil, errors.New("找不到可分析的本地媒体文件")
	}
	if len(a.audioSync.Envelope) != 0 || a.audioAnalyzedPath == a.audioPath {
		points := a.audioSync.Envelope
		a.mu.Unlock()
		return points, nil
	}
	if a.audioCancel != nil {
		a.audioCancel()
	}
	a.audioGeneration++
	generation := a.audioGeneration
	path := a.audioPath
	parent := a.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	a.audioCancel = cancel
	a.mu.Unlock()
	defer cancel()

	result, err := media.AnalyzeAudioSync(ctx, path)
	a.mu.Lock()
	defer a.mu.Unlock()
	if generation != a.audioGeneration {
		return nil, context.Canceled
	}
	a.audioCancel = nil
	if err != nil {
		return nil, err
	}
	a.audioSync = result
	a.audioAnalyzedPath = path
	return result.Envelope, nil
}
