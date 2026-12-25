package device

import (
	"encoding/binary"
	"math"
	"syncplayer/internal/script"
	"testing"
	"time"
)

func TestHandyWireFormats(t *testing.T) {
	c := &Controller{handyV4: true}
	packet := c.handyPacket(744, handyV4PositionPayload(.75, 100, false))
	fields, e := wireFields(packet)
	if e != nil || len(fields) != 2 || fields[0].value != 1 {
		t.Fatal("invalid v4 envelope", e)
	}
	req, e := wireFields(fields[1].data)
	if e != nil || req[0].number != 2 || req[0].value != 1 || req[1].number != 744 {
		t.Fatal("invalid v4 request", e)
	}
	params, e := wireFields(req[1].data)
	if e != nil || len(params) != 3 || params[1].number != 2 || params[1].value != 100 || params[2].number != 3 || params[2].value != 0 {
		t.Fatal("HDSP streaming changed duration or enabled stop-on-target", e)
	}
	raw := pf(1, .75)
	if math.Float32frombits(binary.LittleEndian.Uint32(raw[1:])) != .75 {
		t.Fatal("position float encoding")
	}
	ok := append(pv(1, 3), pb(4, pv(1, 1))...)
	if e := checkHandyReply(ok, 1); e != nil {
		t.Fatal(e)
	}
	denied := append(pv(1, 3), pb(4, append(pv(1, 1), pb(2, pv(1, 4000))...))...)
	if checkHandyReply(denied, 1) == nil {
		t.Fatal("device error ignored")
	}
	if checkHandyReply(ok, 2) == nil {
		t.Fatal("wrong response ID accepted")
	}
	for _, bad := range [][]byte{{0x12, 0xff}, {0}, {0xff}} {
		if _, e := wireFields(bad); e == nil {
			t.Fatal("malformed response accepted")
		}
	}
	c.handyV4 = false
	legacy := c.handyPacket(403, pb(3, append(pv(2, 100), pd(3, .75)...)))
	outer, e := wireFields(legacy)
	if e != nil || outer[0].number != 1 {
		t.Fatal("invalid handyplug payload")
	}
	message, _ := wireFields(outer[0].data)
	if message[0].number != 403 {
		t.Fatal("invalid handyplug command")
	}
}

func TestStationaryHandyTargetStopsOnArrival(t *testing.T) {
	params, err := wireFields(handyV4PositionPayload(.5, 500, true))
	if err != nil || len(params) != 3 || params[2].number != 3 || params[2].value != 1 {
		t.Fatal("stationary target did not request hold", err)
	}
}
func TestHandyMoveRejectsOutOfRangeDuration(t *testing.T) {
	c := &Controller{handyV4: true}
	for _, d := range []time.Duration{0, -time.Millisecond, script.MaxSegmentDuration + time.Millisecond} {
		if err := c.handyMove(0.5, d, true); err == nil {
			t.Fatalf("expected error for duration %v", d)
		}
	}
}

func TestSupportedHandyModels(t *testing.T) {
	for _, name := range []string{"The Handy", "OHD_hw0_0904", "OHD_hw4_1234"} {
		if !supportedHandy(name) {
			t.Fatal("missing Handy model")
		}
	}
	for _, name := range []string{"OHD_hw1_1234", "random", "FN010-RX"} {
		if supportedHandy(name) {
			t.Fatal("unrelated device classified as Handy")
		}
	}
}

func TestValidatePatternAndDirectMoveValidation(t *testing.T) {
	// Handy 2 Pro full stroke (105mm) in 100ms = 1050 mm/s <= 1200 mm/s
	if err := ValidatePattern([]script.Action{{At: 0, Pos: 0}, {At: 100, Pos: 100}, {At: 200, Pos: 0}}); err != nil {
		t.Fatalf("valid Handy 2 Pro fast pattern rejected: %v", err)
	}
	// Slow ramp: 0->50 (52.5mm) in 4000ms = 13.1 mm/s >= 5 mm/s
	if err := ValidatePattern([]script.Action{{At: 0, Pos: 0}, {At: 4000, Pos: 50}, {At: 8000, Pos: 0}}); err != nil {
		t.Fatalf("valid slow ramp rejected: %v", err)
	}
	// Stationary hold (delta=0) is allowed
	if err := ValidatePattern([]script.Action{{At: 0, Pos: 50}, {At: 2000, Pos: 50}, {At: 3000, Pos: 100}}); err != nil {
		t.Fatalf("stationary hold rejected: %v", err)
	}
	invalidPatterns := [][]script.Action{
		nil,
		{{At: 0, Pos: 0}},
		{{At: -10, Pos: 0}, {At: 500, Pos: 100}},
		{{At: 30, Pos: 50}, {At: 500, Pos: 100}},
		{{At: 0, Pos: 0}, {At: 0, Pos: 100}},
		{{At: 0, Pos: 0}, {At: 49, Pos: 20}},     // interval < 50ms (> 10Hz)
		{{At: 0, Pos: 0}, {At: 50, Pos: 60}},     // 63mm / 50ms = 1260 mm/s > 1200 mm/s
		{{At: 0, Pos: 0}, {At: 5000, Pos: 10}},   // 10.5mm / 5s = 2.1 mm/s < 5 mm/s
		{{At: 0, Pos: 0}, {At: 10001, Pos: 100}}, // single segment > 10s
		{{At: 0, Pos: 0}, {At: 500, Pos: 101}},
		{{At: 0, Pos: -1}, {At: 500, Pos: 50}},
		{{At: 0, Pos: 0}, {At: 60001, Pos: 100}},
	}
	for i, p := range invalidPatterns {
		if err := ValidatePattern(p); err == nil {
			t.Fatalf("case %d: expected invalid pattern error", i)
		}
	}

	c := New()
	defer c.Disconnect()
	for _, tc := range []struct {
		pos float64
		ms  int64
	}{
		{-1, 500},
		{101, 500},
		{math.NaN(), 500},
		{math.Inf(1), 500},
		{50, 49},
		{50, 10001},
	} {
		if err := c.MoveHandy(tc.pos, tc.ms); err == nil {
			t.Fatalf("expected validation error for pos=%v ms=%d", tc.pos, tc.ms)
		}
	}
	if err := c.MoveHandy(50, 500); err == nil {
		t.Fatal("expected disconnected error from MoveHandy")
	}
	if err := c.RunHandyPattern([]script.Action{{At: 0, Pos: 0}, {At: 500, Pos: 100}}); err == nil {
		t.Fatal("expected disconnected error from RunHandyPattern")
	}
	if err := c.RunHandyPattern([]script.Action{{At: 0, Pos: 0}}); err == nil {
		t.Fatal("expected validation error from RunHandyPattern")
	}
}
