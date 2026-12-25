package main

import (
	"errors"
	"os"
	"sort"
	"syncplayer/internal/diagnostics"
	"syncplayer/internal/playhistory"
	"time"
)

func (a *App) startPlaybackHistory() {
	a.historyStop, a.historyDone = make(chan struct{}), make(chan struct{})
	a.historyMu.Lock()
	a.history = playhistory.New(time.Now())
	a.historyMu.Unlock()
	if err := playhistory.ImportLegacy(a.historyPath); err != nil {
		diagnostics.Event("playback.history.import_failed", nil)
	}
	go func() {
		defer close(a.historyDone)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-a.historyStop:
				a.historyMu.Lock()
				record := a.history.Close(time.Now())
				if err := playhistory.Append(a.historyPath, record); err != nil {
					diagnostics.Event("playback.history.save_failed", nil)
				}
				a.historyMu.Unlock()
				return
			case <-ticker.C:
				state := a.player.Snapshot()
				if a.isDeo() {
					state = a.deo.Snapshot().State
				}
				playing := state.Loaded && !state.Paused && !state.Seeking && !state.Buffering && !state.Ended
				a.historyMu.Lock()
				a.history.Sample(time.Now(), playing)
				a.historyMu.Unlock()
			}
		}
	}()
}

func (a *App) ResetPlaybackHistory() error {
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	if err := os.Remove(a.historyPath); err != nil && !os.IsNotExist(err) {
		return errors.New("无法重置播放记录")
	}
	a.history = playhistory.New(time.Now())
	return nil
}

func (a *App) CurrentPlaybackRecord() playhistory.Record {
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	if a.history == nil {
		return playhistory.Record{}
	}
	return a.history.Record()
}

func (a *App) PlaybackHistory() ([]playhistory.Record, error) {
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	rows, err := playhistory.Read(a.historyPath)
	if err != nil {
		return nil, errors.New("无法读取播放记录")
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].ID > rows[j].ID })
	return rows, nil
}
