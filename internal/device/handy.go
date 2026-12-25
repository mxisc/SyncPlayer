package device

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"syncplayer/internal/diagnostics"
	"syncplayer/internal/script"
	"time"
	"tinygo.org/x/bluetooth"
)

// Wire fields follow Sweet Tech's handyplug.proto (FW3) and hdy_rpc (FW4).
const handyService = "1775244d-6b43-439b-877c-060f2d9bed07"
const handyV4Service = "77834d26-40f7-11ee-be56-0242ac120002"

func supportedHandy(name string) bool {
	n := strings.ToLower(name)
	return n == "the handy" || strings.HasPrefix(n, "ohd_hw0_") || strings.HasPrefix(n, "ohd_hw2_") || strings.HasPrefix(n, "ohd_hw3_") || strings.HasPrefix(n, "ohd_hw4_")
}
func pv(field int, v uint64) []byte {
	b := binary.AppendUvarint(nil, uint64(field<<3))
	return binary.AppendUvarint(b, v)
}
func pb(field int, v []byte) []byte {
	b := binary.AppendUvarint(nil, uint64(field<<3|2))
	b = binary.AppendUvarint(b, uint64(len(v)))
	return append(b, v...)
}
func pf(field int, v float32) []byte {
	b := binary.AppendUvarint(nil, uint64(field<<3|5))
	return binary.LittleEndian.AppendUint32(b, math.Float32bits(v))
}
func pd(field int, v float64) []byte {
	b := binary.AppendUvarint(nil, uint64(field<<3|1))
	return binary.LittleEndian.AppendUint64(b, math.Float64bits(v))
}
func (c *Controller) handyPacket(field int, params []byte) []byte {
	c.handySeq++
	if c.handyV4 {
		req := append(pv(2, c.handySeq), pb(field, params)...)
		return append(pv(1, 1), pb(2, req)...)
	}
	inner := append(pv(1, c.handySeq), params...)
	return pb(1, pb(field, inner))
}
func (c *Controller) handyWrite(data []byte) error {
	if c.characteristic == nil {
		return errors.New("Handy 蓝牙未连接")
	}
	var n int
	var e error
	if c.characteristic.Properties()&0x04 != 0 {
		n, e = c.characteristic.WriteWithoutResponse(data)
	} else {
		n, e = c.characteristic.Write(data)
	}
	if e != nil {
		return errors.New("Handy 蓝牙写入失败")
	}
	if n != len(data) {
		return errors.New("Handy 蓝牙指令未完整写入")
	}
	return nil
}

type wireField struct {
	number int
	value  uint64
	data   []byte
}

func wireFields(data []byte) ([]wireField, error) {
	var result []wireField
	for len(data) > 0 {
		tag, n := binary.Uvarint(data)
		if n <= 0 {
			return nil, errors.New("Handy 蓝牙响应格式错误")
		}
		data = data[n:]
		f := wireField{number: int(tag >> 3)}
		switch tag & 7 {
		case 0:
			v, n := binary.Uvarint(data)
			if n <= 0 {
				return nil, errors.New("Handy 蓝牙响应格式错误")
			}
			f.value = v
			data = data[n:]
		case 2:
			size, n := binary.Uvarint(data)
			if n <= 0 || size > uint64(len(data)-n) {
				return nil, errors.New("Handy 蓝牙响应格式错误")
			}
			data = data[n:]
			f.data = data[:int(size)]
			data = data[int(size):]
		case 1:
			if len(data) < 8 {
				return nil, errors.New("Handy 蓝牙响应格式错误")
			}
			data = data[8:]
		case 5:
			if len(data) < 4 {
				return nil, errors.New("Handy 蓝牙响应格式错误")
			}
			data = data[4:]
		default:
			return nil, errors.New("Handy 蓝牙响应格式错误")
		}
		result = append(result, f)
	}
	return result, nil
}
func checkHandyReply(data []byte, expected uint64) error {
	fields, e := wireFields(data)
	if e != nil {
		return e
	}
	response := false
	correctID := false
	for _, f := range fields {
		if f.number == 1 && f.value != 3 {
			return errors.New("Handy 蓝牙返回了非响应消息")
		}
		if f.number == 4 {
			response = true
			inner, e := wireFields(f.data)
			if e != nil {
				return e
			}
			for _, v := range inner {
				if v.number == 1 && v.value == expected {
					correctID = true
				}
				if v.number == 2 && len(v.data) > 0 {
					return errors.New("Handy 拒绝了蓝牙指令")
				}
			}
		}
	}
	if !response || !correctID {
		return errors.New("Handy 蓝牙响应与指令不匹配")
	}
	return nil
}
func (c *Controller) connectHandy(s bluetooth.DeviceService) error {
	c.handy = true
	c.handyV4 = s.UUID().String() == handyV4Service
	c.handySeq = 0
	c.handyTarget = 0.5
	c.handyFrom = 0.5
	c.handyDuration = 0
	c.handyLastMoveLog = time.Time{}
	c.handyReplies = make(chan []byte, 16)
	chars, e := s.DiscoverCharacteristics(nil)
	if e != nil {
		return e
	}
	var session *bluetooth.DeviceCharacteristic
	for i := range chars {
		ch := &chars[i]
		id := ch.UUID().String()
		if id == "1775ff55-6b43-439b-877c-060f2d9bed07" || id == "77835032-40f7-11ee-be56-0242ac120002" {
			c.characteristic = ch
		}
		if id == "1775ff51-6b43-439b-877c-060f2d9bed07" {
			session = ch
		}
		if id == "77835410-40f7-11ee-be56-0242ac120002" {
			replies := c.handyReplies
			if e := ch.EnableNotifications(func(data []byte) {
				select {
				case replies <- append([]byte(nil), data...):
				default:
				}
			}); e != nil {
				return e
			}
		}
	}
	if c.characteristic == nil {
		return errors.New("未发现 Handy 控制特征")
	}
	if c.handyV4 {
		if e := c.handyWrite(c.handyPacket(710, nil)); e != nil {
			return e
		}
		deadline := time.NewTimer(4 * time.Second)
		defer deadline.Stop()
		for {
			select {
			case reply := <-c.handyReplies:
				if e := checkHandyReply(reply, c.handySeq); e == nil {
					goto connectedV4
				}
			case <-deadline.C:
				return errors.New("Handy 蓝牙握手超时")
			}
		}
	connectedV4:
	} else if session != nil {
		if _, e := session.Write(pb(10, pb(20, nil))); e != nil {
			return e
		}
		buf := make([]byte, 128)
		if _, e := session.Read(buf); e != nil {
			return e
		}
		if e := c.handyWrite(c.handyPacket(200, nil)); e != nil {
			return e
		}
		if _, e := c.characteristic.Read(buf); e != nil {
			return e
		}
	}
	c.handyPing = time.Now()
	return nil
}
func (c *Controller) handyKeepalive() error {
	for {
		select {
		case <-c.handyReplies:
		default:
			goto cleared
		}
	}
cleared:
	field := 102
	if c.handyV4 {
		field = 710
	}
	c.handyPing = time.Now()
	return c.handyWrite(c.handyPacket(field, nil))
}
func (c *Controller) handyPosition() float64 {
	if c.handyDuration <= 0 {
		return c.handyTarget
	}
	f := math.Min(1, float64(time.Since(c.handyStart))/float64(c.handyDuration))
	return c.handyFrom + (c.handyTarget-c.handyFrom)*f
}

func handyV4PositionPayload(pos float32, ms uint64, stopOnTarget bool) []byte {
	// Fast continuous segments keep stop-on-target disabled (0) to avoid FW4's
	// asymmetric deceleration; holds and slow/long segments enable it (1) to
	// prevent coasting overshoot. Explicit pause uses RPC 746.
	stop := uint64(0)
	if stopOnTarget {
		stop = 1
	}
	return append(append(pf(1, pos), pv(2, ms)...), pv(3, stop)...)
}

func (c *Controller) handyMove(pos float64, duration time.Duration, stopOnTarget bool) error {
	if duration <= 0 || duration > script.MaxSegmentDuration || math.IsNaN(pos) || math.IsInf(pos, 0) {
		return errors.New("Handy 位置参数无效")
	}
	if c.handyV4 {
		for {
			select {
			case reply := <-c.handyReplies:
				fields, e := wireFields(reply)
				if e != nil {
					return e
				}
				for _, f := range fields {
					if f.number == 4 {
						inner, e := wireFields(f.data)
						if e != nil {
							return e
						}
						for _, v := range inner {
							if v.number == 2 && len(v.data) > 0 {
								return errors.New("Handy 拒绝了蓝牙控制指令")
							}
						}
					}
				}
			default:
				goto drained
			}
		}
	}
drained:
	pos = math.Max(0, math.Min(1, pos))
	ms := uint64(max(1, duration.Milliseconds()))
	var packet []byte
	if c.handyV4 {
		packet = c.handyPacket(744, handyV4PositionPayload(float32(pos), ms, stopOnTarget))
	} else {
		vector := append(pv(2, ms), pd(3, pos)...)
		packet = c.handyPacket(403, pb(3, vector))
	}
	from := c.handyPosition()
	if e := c.handyWrite(packet); e != nil {
		return e
	}
	c.handyFrom = from
	c.handyTarget = pos
	c.handyStart = time.Now()
	c.handyDuration = duration
	return nil
}
func (c *Controller) handyStop() error {
	if c.characteristic == nil || c.handyDuration == 0 {
		return nil
	}
	if c.handyV4 {
		if e := c.handyWrite(c.handyPacket(746, nil)); e != nil {
			return e
		}
	} else {
		if e := c.handyMove(c.handyPosition(), time.Millisecond, true); e != nil {
			return e
		}
	}
	c.handyDuration = 0
	return nil
}

// FollowScript refreshes the playback heartbeat; endpoint writes use their own timer.
func (c *Controller) FollowScript(actions []script.Action, ms int64, rate float64) error {
	return c.call(func() error {
		if !c.handy {
			return errors.New("当前设备不支持位置控制")
		}
		if len(actions) < 2 || rate <= 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
			return errors.New("脚本播放参数无效")
		}
		now := time.Now()
		c.last = now
		c.testUntil = time.Time{}
		if c.handyClock != nil && !c.handyDraining && c.handyClock.Matches(actions, ms, rate, now) {
			c.active = true
			return nil
		}
		if c.handyClock != nil && !c.handyDraining && c.handyClock.Hold && c.handyClock.Rate == rate && len(c.handyClock.Actions) == len(actions) && &c.handyClock.Actions[0] == &actions[0] && ms >= c.handyClock.MS && now.Before(c.handyNext) {
			// Correct future scheduling without cancelling an issued hold.
			c.handyClock.MS = ms
			c.handyClock.Rate = rate
			c.handyClock.Anchor = now
			c.active = true
			return nil
		}
		c.handyDraining = false
		if e := c.handyStop(); e != nil {
			c.release(false, "Handy 蓝牙写入失败，已断开")
			return e
		}
		c.active = true
		c.handyClock = &script.MotionClock{Actions: actions, MS: ms, Rate: rate, Anchor: now}
		diagnostics.Event("device.handy.schedule", map[string]any{"points": len(actions), "time_ms": ms, "rate": rate})
		if e := c.advanceHandyScript(); e != nil {
			c.release(false, "Handy 蓝牙写入失败，已断开")
			return e
		}
		return nil
	})
}

func (c *Controller) advanceHandyScript() error {
	if c.handyClock == nil {
		return nil
	}
	pos, duration, deadline, ok := c.handyClock.Next(time.Now())
	if !ok {
		return c.stopStroke()
	}
	writeStart := time.Now()
	if e := c.handyMove(pos, duration, c.handyClock.StopOnTarget); e != nil {
		return e
	}
	writeMS := time.Since(writeStart).Milliseconds()
	if c.handyClock.Hold {
		diagnostics.Event("device.handy.hold", map[string]any{"position": pos * 100, "arrival_ms": duration.Milliseconds(), "hold_remaining_ms": time.Until(deadline).Milliseconds()})
	} else if duration >= 250*time.Millisecond || c.handyLastMoveLog.IsZero() || time.Since(c.handyLastMoveLog) >= 250*time.Millisecond {
		c.handyLastMoveLog = time.Now()
		diagnostics.Event("device.handy.move", map[string]any{
			"position":       math.Round(pos*1000) / 10,
			"duration_ms":    duration.Milliseconds(),
			"stop_on_target": c.handyClock.StopOnTarget,
			"write_ms":       writeMS,
			"v4":             c.handyV4,
		})
	}
	c.handyNext = deadline
	return nil
}

// End of media drains already queued endpoints; explicit Stop still cancels them.
func (c *Controller) FinishHandyScript() error {
	return c.call(func() error {
		if c.handy && c.handyClock != nil && c.active {
			c.handyClock.Finish(time.Now())
			c.handyDraining = true
		}
		return nil
	})
}

func (c *Controller) TestHandyPosition(position int) error {
	if position != 0 && position != 100 {
		return errors.New("测试位置只能是 0 或 100")
	}
	return c.call(func() error {
		if !c.handy || c.dev == nil {
			return errors.New("请先连接 Handy 蓝牙")
		}
		if e := c.stopStroke(); e != nil {
			return e
		}
		if e := c.handyMove(float64(position)/100, 500*time.Millisecond, true); e != nil {
			c.release(false, "Handy 蓝牙写入失败，已断开")
			return e
		}
		c.active = true
		c.last = time.Now()
		c.testUntil = c.last.Add(time.Second)
		diagnostics.Event("device.handy.endpoint_test", map[string]any{"position": position})
		return nil
	})
}

// Aligned with the user's Handy 2 Pro custom profile:
// 125mm rail with 10mm end buffer on each side => 105mm effective stroke,
// Min speed = 5 mm/s, Max speed = 1200 mm/s, min segment 50ms (<= 10Hz).
const (
	HandyEffectiveStrokeMM float64 = 105
	MinHandySegmentMS      int64   = 50
	MaxHandyDurationMS     int64   = 10000
	MinHandySpeedMMS       float64 = 5
	MaxHandySpeedMMS       float64 = 1200
)

func checkHandySegmentSpeed(deltaPct float64, durationMS int64) error {
	distMM := math.Abs(deltaPct) * HandyEffectiveStrokeMM / 100
	if distMM == 0 {
		return nil
	}
	speedMMS := distMM * 1000 / float64(durationMS)
	if speedMMS > MaxHandySpeedMMS {
		minMS := int64(math.Ceil(distMM * 1000 / MaxHandySpeedMMS))
		return fmt.Errorf("速度上限保护：移动速度 %.0f mm/s 超过上限 %.0f mm/s（按 105mm 有效行程，该段至少需要 %dms）", speedMMS, MaxHandySpeedMMS, minMS)
	}
	if speedMMS < MinHandySpeedMMS {
		maxMS := int64(math.Floor(distMM * 1000 / MinHandySpeedMMS))
		return fmt.Errorf("速度下限保护：移动速度 %.1f mm/s 低于最低速 %.0f mm/s（该段最长 %dms，否则会提前到达并停顿）", speedMMS, MinHandySpeedMMS, maxMS)
	}
	return nil
}

func ValidatePattern(actions []script.Action) error {
	if len(actions) < 2 || len(actions) > 500 {
		return errors.New("动作序列点数必须在 2 到 500 之间")
	}
	if actions[0].At < 0 {
		return errors.New("动作序列时间不能为负数")
	}
	if actions[0].At > 0 && actions[0].At < MinHandySegmentMS {
		return fmt.Errorf("频率上限保护：首段动作耗时不能小于 %dms（最高 10Hz）", MinHandySegmentMS)
	}
	for i, a := range actions {
		if a.Pos < 0 || a.Pos > 100 {
			return errors.New("动作序列位置必须在 0 到 100 之间")
		}
		if i > 0 {
			dt := a.At - actions[i-1].At
			if dt <= 0 {
				return errors.New("动作序列时间必须严格递增")
			}
			if dt < MinHandySegmentMS {
				return fmt.Errorf("频率上限保护：第 %d 段间隔 %dms 低于下限 %dms（最高往返 10Hz）", i, dt, MinHandySegmentMS)
			}
			if dt > MaxHandyDurationMS {
				return fmt.Errorf("单段时长超限：第 %d 段耗时 %dms 超过上限 %dms", i, dt, MaxHandyDurationMS)
			}
			if err := checkHandySegmentSpeed(float64(a.Pos-actions[i-1].Pos), dt); err != nil {
				return fmt.Errorf("第 %d 段%w", i, err)
			}
		}
	}
	lastAt := actions[len(actions)-1].At
	if lastAt <= 0 || lastAt > 60000 {
		return errors.New("动作序列总时长必须在 1ms 到 60000ms 之间")
	}
	return nil
}

func (c *Controller) HandyPositionPct() float64 {
	pos := 50.0
	_ = c.call(func() error {
		if c.handy {
			pos = c.handyPosition() * 100
		}
		return nil
	})
	return pos
}

func (c *Controller) MoveHandy(position float64, durationMS int64) error {
	if math.IsNaN(position) || math.IsInf(position, 0) || position < 0 || position > 100 {
		return errors.New("目标位置必须在 0 到 100 之间")
	}
	if durationMS < MinHandySegmentMS || durationMS > MaxHandyDurationMS {
		return fmt.Errorf("频率保护：移动耗时必须在 %d 到 %d 毫秒之间", MinHandySegmentMS, MaxHandyDurationMS)
	}
	duration := time.Duration(durationMS) * time.Millisecond
	return c.call(func() error {
		if !c.handy || c.dev == nil {
			return errors.New("请先连接 Handy 蓝牙")
		}
		curPct := c.handyPosition() * 100
		if err := checkHandySegmentSpeed(position-curPct, durationMS); err != nil {
			distMM := math.Abs(position-curPct) * HandyEffectiveStrokeMM / 100
			diagnostics.Event("device.handy.safety_reject", map[string]any{"from": math.Round(curPct), "to": position, "duration_ms": durationMS, "speed_mm_s": math.Round(distMM * 1000 / float64(durationMS))})
			return err
		}
		if e := c.stopStroke(); e != nil {
			return e
		}
		if e := c.handyMove(position/100, duration, true); e != nil {
			c.release(false, "Handy 蓝牙写入失败，已断开")
			return e
		}
		c.active = true
		c.last = time.Now()
		c.testUntil = c.last.Add(duration + 250*time.Millisecond)
		diagnostics.Event("device.handy.move_direct", map[string]any{"position": position, "duration_ms": durationMS})
		return nil
	})
}

func (c *Controller) RunHandyPattern(actions []script.Action) error {
	if err := ValidatePattern(actions); err != nil {
		return err
	}
	cloned := append([]script.Action(nil), actions...)
	return c.call(func() error {
		if !c.handy || c.dev == nil {
			return errors.New("请先连接 Handy 蓝牙")
		}
		if e := c.stopStroke(); e != nil {
			return e
		}
		now := time.Now()
		c.active = true
		c.last = now
		c.testUntil = time.Time{}
		c.handyDraining = true
		c.handyClock = &script.MotionClock{Actions: cloned, MS: 0, Rate: 1, Anchor: now}
		diagnostics.Event("device.handy.pattern", map[string]any{"points": len(cloned), "duration_ms": cloned[len(cloned)-1].At})
		if e := c.advanceHandyScript(); e != nil {
			c.release(false, "Handy 蓝牙写入失败，已断开")
			return e
		}
		return nil
	})
}
