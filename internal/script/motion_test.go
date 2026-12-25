package script

import (
	"math"
	"testing"
	"time"
)

func TestMotionKeepsEverySub100msTurn(t *testing.T) {
	actions := []Action{{0, 0}, {20, 100}, {40, 0}, {60, 100}, {80, 0}, {100, 100}}
	for _, rate := range []float64{1, 2, .5} {
		start := time.Unix(100, 0)
		clock := MotionClock{Actions: actions, MS: 0, Rate: rate, Anchor: start}
		now := start
		for _, action := range actions[1:] {
			pos, duration, deadline, ok := clock.Next(now)
			want := start.Add(time.Duration(float64(action.At) / rate * float64(time.Millisecond)))
			if !ok || pos != float64(action.Pos)/100 || !deadline.Equal(want) || duration != want.Sub(now) {
				t.Fatalf("lost endpoint at %d ms (rate %v): pos=%v duration=%v deadline=%v", action.At, rate, pos, duration, deadline.Sub(start))
			}
			now = deadline
		}
		if _, _, _, ok := clock.Next(now); ok {
			t.Fatal("finished script scheduled another action")
		}
	}
}

func TestMotionSplitsLongSegmentsWithoutSkippingTurns(t *testing.T) {
	start := time.Unix(100, 0)
	// Slow ramps under MaxSegmentDuration must be sent unbroken so the slider does not oscillate.
	slow := MotionClock{Actions: []Action{{0, 0}, {4800, 50}, {11000, 0}}, Rate: 1, Anchor: start}
	now := start
	for _, want := range []struct {
		ms       int
		duration time.Duration
		pos      float64
	}{
		{4800, 4800 * time.Millisecond, 0.5},
		{11000, 6200 * time.Millisecond, 0},
	} {
		pos, duration, deadline, ok := slow.Next(now)
		if !ok || math.Abs(pos-want.pos) > 1e-9 || duration != want.duration || deadline.Sub(start) != time.Duration(want.ms)*time.Millisecond || !slow.StopOnTarget {
			t.Fatalf("incorrect slow-ramp scheduling: pos=%v dur=%v deadline=%v stop=%v", pos, duration, deadline.Sub(start), slow.StopOnTarget)
		}
		now = deadline
	}

	// Ultra-long segments exceeding MaxSegmentDuration split at 10s without skipping turns.
	clock := MotionClock{Actions: []Action{{0, 0}, {24000, 100}, {24050, 0}}, Rate: 1, Anchor: start}
	now = start
	for _, want := range []struct {
		ms   int
		pos  float64
		stop bool
	}{{10000, 10.0 / 24, true}, {20000, 20.0 / 24, true}, {24000, 1, true}, {24050, 0, false}} {
		pos, duration, deadline, ok := clock.Next(now)
		if !ok || math.Abs(pos-want.pos) > 1e-9 || deadline.Sub(start) != time.Duration(want.ms)*time.Millisecond || duration > MaxSegmentDuration || clock.StopOnTarget != want.stop {
			t.Fatalf("incorrect ultra-long scheduling: %v %v %v stop=%v", pos, duration, deadline.Sub(start), clock.StopOnTarget)
		}
		now = deadline
	}
}

func TestMotionStopOnTargetDistinguishesFastAndSlow(t *testing.T) {
	start := time.Unix(100, 0)
	fast := MotionClock{Actions: []Action{{0, 0}, {400, 100}, {800, 0}}, Rate: 1, Anchor: start}
	now := start
	for _, wantPos := range []float64{1, 0} {
		pos, duration, deadline, ok := fast.Next(now)
		if !ok || pos != wantPos || duration != 400*time.Millisecond || fast.Hold || fast.StopOnTarget {
			t.Fatalf("fast stroke got pos=%v dur=%v hold=%v stop=%v", pos, duration, fast.Hold, fast.StopOnTarget)
		}
		now = deadline
	}

	// Short remaining tail of a slow ramp (10.4%/s < 35%/s) still enables StopOnTarget.
	slowTail := MotionClock{Actions: []Action{{0, 0}, {4800, 50}}, Rate: 1, MS: 4500, Anchor: start}
	pos, duration, _, ok := slowTail.Next(start)
	if !ok || pos != 0.5 || duration != 300*time.Millisecond || slowTail.Hold || !slowTail.StopOnTarget {
		t.Fatalf("slow tail got pos=%v dur=%v hold=%v stop=%v", pos, duration, slowTail.Hold, slowTail.StopOnTarget)
	}
}

func TestMotionDelayPreservesExpiredCommandsInOrder(t *testing.T) {
	start := time.Unix(100, 0)
	actions := []Action{{0, 0}, {20, 100}, {40, 0}, {60, 100}, {80, 0}, {200, 100}}
	clock := MotionClock{Actions: actions, Rate: 1, Anchor: start}
	for _, action := range actions[1:] {
		pos, duration, deadline, ok := clock.Next(start.Add(95 * time.Millisecond))
		want := time.Millisecond
		if action.At > 95 {
			want = time.Duration(action.At-95) * time.Millisecond
		}
		if !ok || pos != float64(action.Pos)/100 || duration != want || deadline.Sub(start) != time.Duration(action.At)*time.Millisecond {
			t.Fatal("delayed scheduler dropped or reordered an endpoint")
		}
	}
	if !clock.Matches(actions, 100, 1, start.Add(100*time.Millisecond)) {
		t.Fatal("ordinary progress heartbeat interrupted endpoint schedule")
	}
	if clock.Matches(actions, 500, 1, start.Add(100*time.Millisecond)) {
		t.Fatal("seek did not invalidate anchor")
	}
	if clock.Matches(actions, 100, 2, start.Add(100*time.Millisecond)) {
		t.Fatal("speed change did not invalidate anchor")
	}
	replacement := append([]Action(nil), actions...)
	if clock.Matches(replacement, 100, 1, start.Add(100*time.Millisecond)) {
		t.Fatal("new script did not invalidate anchor")
	}
}

func TestMotionQueuesOneHundredOneMillisecondPoints(t *testing.T) {
	start := time.Unix(100, 0)
	actions := []Action{{At: 0, Pos: 0}}
	for i := 1; i <= 100; i++ {
		actions = append(actions, Action{At: int64(i), Pos: i % 2 * 100})
	}
	clock := MotionClock{Actions: actions, Rate: 1, Anchor: start}
	// Simulate slow submissions: every original point must still be returned once.
	for i := 1; i <= 100; i++ {
		pos, _, deadline, ok := clock.Next(start.Add(time.Duration(i*5) * time.Millisecond))
		if !ok || pos != float64(actions[i].Pos)/100 || deadline.Sub(start) != time.Duration(i)*time.Millisecond {
			t.Fatalf("missing endpoint %d", i)
		}
	}
	if _, _, _, ok := clock.Next(start.Add(time.Second)); ok {
		t.Fatal("endpoint duplicated")
	}
}

func TestLongMidpointPlateauHoldsUntilFirstRealMovement(t *testing.T) {
	start := time.Unix(100, 0)
	clock := MotionClock{Actions: []Action{{0, 50}, {318270, 50}, {320671, 100}}, Rate: 1, MS: 50, Anchor: start}
	pos, duration, deadline, ok := clock.Next(start)
	if !ok || pos != .5 || !clock.Hold || !clock.StopOnTarget || duration != 500*time.Millisecond || deadline.Sub(start) != 318220*time.Millisecond {
		t.Fatal("initial flat section was scheduled as continuous motion")
	}
	pos, duration, _, ok = clock.Next(deadline)
	if !ok || clock.Hold || !clock.StopOnTarget || pos != 1 || duration != 2401*time.Millisecond {
		t.Fatalf("movement did not resume as unbroken slow ramp after the plateau: pos=%v dur=%v hold=%v stop=%v", pos, duration, clock.Hold, clock.StopOnTarget)
	}
}

func TestPlaybackEndDrainsOverduePointsButNotFutureContent(t *testing.T) {
	start := time.Unix(100, 0)
	clock := MotionClock{Actions: []Action{{0, 0}, {20, 100}, {40, 0}, {60, 100}, {80, 0}, {200, 100}}, Rate: 1, Anchor: start}
	clock.Finish(start.Add(95 * time.Millisecond))
	clock.Finish(start.Add(time.Second)) // Repeated EOF ticks cannot extend playback.
	for _, want := range []float64{1, 0, 1, 0} {
		pos, _, _, ok := clock.Next(start.Add(time.Second))
		if !ok || pos != want {
			t.Fatal("EOF discarded a pending endpoint")
		}
	}
	if _, _, _, ok := clock.Next(start.Add(time.Second)); ok {
		t.Fatal("EOF emitted future script content")
	}
}
