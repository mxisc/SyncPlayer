package media

import (
	"encoding/binary"
	"errors"
	"io"
	"math"

	"syncplayer/internal/script"
)

const (
	audioSyncWindowMS = 20
	audioSyncRate     = 8000
)

// AudioSync holds the RMS envelope and the positions used by Handy devices.
type AudioSync struct {
	Envelope []script.Action
	Motion   script.Script
}

func (s AudioSync) Level(ms int64) int {
	index := ms / audioSyncWindowMS
	if ms < 0 || index >= int64(len(s.Envelope)-1) || ms >= s.Envelope[len(s.Envelope)-1].At {
		return 0
	}
	return (s.Envelope[index].Pos + 9) / 10
}

func readAudioSync(r io.Reader) (AudioSync, error) {
	var result AudioSync
	buf := make([]byte, audioSyncRate*audioSyncWindowMS/1000*4)
	var elapsedFrames int64
	for {
		n, err := io.ReadFull(r, buf)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return AudioSync{}, err
		}
		n -= n % 4
		if n == 0 {
			break
		}
		var energy float64
		for i := 0; i < n; i += 2 {
			sample := float64(int16(binary.LittleEndian.Uint16(buf[i:]))) / 32768
			energy += sample * sample
		}
		db := 10 * math.Log10(energy/float64(n/2))
		// Map a fixed -48 to -12 dBFS range to 0–100, with silence at zero.
		strength := int(math.Round(100 * math.Max(0, math.Min(1, (db+48)/36))))
		at := elapsedFrames * 1000 / audioSyncRate
		result.Envelope = append(result.Envelope, script.Action{At: at, Pos: strength})
		if len(result.Motion.Actions) == 0 {
			result.Motion.Actions = append(result.Motion.Actions, script.Action{At: 0, Pos: 0})
		}
		midpoint := at + max(1, int64(n/4)*500/audioSyncRate)
		result.Motion.Actions = append(result.Motion.Actions, script.Action{At: midpoint, Pos: strength})
		elapsedFrames += int64(n / 4)
		if err != nil {
			break
		}
	}
	if elapsedFrames > 0 {
		end := max(result.Envelope[len(result.Envelope)-1].At+1, elapsedFrames*1000/audioSyncRate)
		result.Envelope = append(result.Envelope, script.Action{At: end, Pos: 0})
		end = max(end, result.Motion.Actions[len(result.Motion.Actions)-1].At+1)
		result.Motion.Actions = append(result.Motion.Actions, script.Action{At: end, Pos: 0})
	}
	return result, nil
}
