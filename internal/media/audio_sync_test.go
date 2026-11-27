package media

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestAudioSyncEnvelope(t *testing.T) {
	const framesPerWindow = audioSyncRate * audioSyncWindowMS / 1000
	pcm := make([]byte, (framesPerWindow*4+framesPerWindow/2)*4)
	for _, window := range []int{1, 3} {
		for i := window * framesPerWindow * 4; i < (window+1)*framesPerWindow*4; i += 4 {
			// Opposite stereo channels must still register as loud.
			binary.LittleEndian.PutUint16(pcm[i:], 3600)
			binary.LittleEndian.PutUint16(pcm[i+2:], 61936)
		}
	}
	result, err := readAudioSync(bytes.NewReader(pcm))
	if err != nil {
		t.Fatal(err)
	}
	for _, sample := range []struct {
		at   int64
		want int
	}{{-1, 0}, {0, 0}, {19, 0}, {20, 8}, {39, 8}, {40, 0}, {60, 8}, {80, 0}, {90, 0}} {
		if got := result.Level(sample.at); got != sample.want {
			t.Errorf("Level(%d) = %d, want %d", sample.at, got, sample.want)
		}
	}
	if end := result.Envelope[len(result.Envelope)-1].At; end != 90 {
		t.Errorf("envelope ends at %d ms, want 90 ms", end)
	}
	actions := result.Motion.Actions
	wantTimes := []int64{0, 10, 30, 50, 70, 85, 90}
	wantPositions := []int{0, 0, 80, 0, 80, 0, 0}
	if len(actions) != len(wantTimes) {
		t.Fatalf("unexpected Handy positions: %v", actions)
	}
	for i, action := range actions {
		if action.At != wantTimes[i] || action.Pos != wantPositions[i] {
			t.Errorf("action %d = %+v, want time %d and position %d", i, action, wantTimes[i], wantPositions[i])
		}
	}
}
