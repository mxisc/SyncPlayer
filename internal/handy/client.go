// Package handy implements the documented Handy v2 HSSP cloud transport.
package handy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syncplayer/internal/diagnostics"
	"syncplayer/internal/script"
	"time"
)

type Client struct {
	opMu                        sync.Mutex
	mu                          sync.Mutex
	closeOnce                   sync.Once
	http                        *http.Client
	base, upload, key, prepared string
	connected, playing          bool
	message                     string
	offset, anchor              int64
	stamp, heartbeat            time.Time
	patternUntil                time.Time
	lastPos                     float64
	closed                      chan struct{}
	cachedActions               []script.Action
	cachedRate                  float64
	cachedData                  []byte
	cachedHash                  string
}
type State struct {
	Connected bool   `json:"connected"`
	Message   string `json:"message"`
}

func New() *Client {
	c := &Client{http: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, base: "https://www.handyfeeling.com/api/handy/v2", upload: "https://scripts01.handyfeeling.com/api/script/v0/temp/upload", closed: make(chan struct{}), lastPos: 50, message: "Handy 未连接"}
	go func() {
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-c.closed:
				return
			case <-t.C:
				c.opMu.Lock()
				c.mu.Lock()
				timedOut := c.playing && time.Now().After(c.patternUntil) && time.Since(c.heartbeat) > 1500*time.Millisecond
				c.mu.Unlock()
				if timedOut {
					if c.stop() == nil {
						c.mu.Lock()
						c.message = "播放状态超时，已停止同步"
						c.mu.Unlock()
					}
				}
				c.opMu.Unlock()
			}
		}
	}()
	return c
}
func (c *Client) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return State{c.connected, c.message}
}

// Never surface response bodies or transport errors containing private URLs/keys.
func (c *Client) request(method, path string, body any, out any) error {
	var data io.Reader
	if body != nil {
		b, e := json.Marshal(body)
		if e != nil {
			return e
		}
		data = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, method, c.base+path, data)
	if e != nil {
		return errors.New("Handy 请求地址无效")
	}
	c.mu.Lock()
	key := c.key
	c.mu.Unlock()
	req.Header.Set("X-Connection-Key", key)
	req.Header.Set("Content-Type", "application/json")
	resp, e := c.http.Do(req)
	if e != nil {
		return errors.New("Handy 服务请求失败，请检查网络")
	}
	defer resp.Body.Close()
	diagnostics.Event("handy.request", map[string]any{"operation": strings.Split(path, "?")[0], "status": resp.StatusCode})
	raw, e := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if e != nil {
		return errors.New("Handy 响应读取失败")
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("Handy 服务返回 HTTP %d", resp.StatusCode)
	}
	var envelope struct {
		Error  *struct{ Code int } `json:"error"`
		Result *int                `json:"result"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return errors.New("Handy 服务返回了无效 JSON")
	}
	if envelope.Error != nil {
		return fmt.Errorf("Handy 服务错误 %d", envelope.Error.Code)
	}
	if envelope.Result != nil && *envelope.Result < 0 {
		return errors.New("Handy 未接受同步指令")
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}
func (c *Client) Connect(key string) error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	_ = c.stop()
	c.mu.Lock()
	c.connected = false
	c.playing = false
	c.prepared = ""
	c.key = ""
	c.mu.Unlock()
	key = strings.TrimSpace(key)
	if key == "" || strings.ContainsAny(key, "\r\n") {
		return errors.New("请输入有效的 Handy key")
	}
	c.mu.Lock()
	c.key = key
	c.mu.Unlock()
	var online struct{ Connected bool }
	if e := c.request("GET", "/connected", nil, &online); e != nil {
		c.mu.Lock()
		c.key = ""
		c.mu.Unlock()
		return e
	}
	if !online.Connected {
		c.mu.Lock()
		c.key = ""
		c.mu.Unlock()
		return errors.New("Handy 不在线，请检查 Wi-Fi 和 key")
	}
	var best time.Duration = 1<<63 - 1
	var offset int64
	for i := 0; i < 5; i++ {
		start := time.Now()
		var clock struct{ ServerTime int64 }
		if e := c.request("GET", "/servertime", nil, &clock); e != nil {
			c.mu.Lock()
			c.key = ""
			c.mu.Unlock()
			return e
		}
		rtt := time.Since(start)
		if clock.ServerTime <= 0 {
			c.mu.Lock()
			c.key = ""
			c.mu.Unlock()
			return errors.New("Handy 时钟响应无效")
		}
		if rtt < best {
			best = rtt
			offset = clock.ServerTime + int64(rtt/time.Millisecond)/2 - time.Now().UnixMilli()
		}
	}
	if e := c.request("GET", "/hstp/sync?syncCount=10&outliers=2", nil, nil); e != nil {
		c.mu.Lock()
		c.key = ""
		c.mu.Unlock()
		return e
	}
	c.mu.Lock()
	c.offset = offset
	c.connected = true
	c.message = "Handy 已通过互联网连接"
	c.mu.Unlock()
	return nil
}
func (c *Client) stop() error {
	c.mu.Lock()
	playing := c.playing
	c.mu.Unlock()
	if !playing {
		return nil
	}
	// Keep playing=true on failure so the watchdog retries the stop operation.
	if e := c.request("PUT", "/hssp/stop", nil, nil); e != nil {
		return e
	}
	c.mu.Lock()
	c.playing = false
	c.patternUntil = time.Time{}
	c.mu.Unlock()
	return nil
}
func (c *Client) Stop() error { c.opMu.Lock(); defer c.opMu.Unlock(); return c.stop() }
func (c *Client) Disconnect() error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	stopErr := c.stop()
	c.mu.Lock()
	c.key = ""
	c.connected = false
	c.playing = false
	c.patternUntil = time.Time{}
	c.prepared = ""
	c.message = "Handy 已断开"
	c.mu.Unlock()
	return stopErr
}
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		_ = c.Disconnect()
		close(c.closed)
	})
}
func csv(s script.Script, rate float64) ([]byte, error) {
	if rate <= 0 || math.IsNaN(rate) || math.IsInf(rate, 0) || len(s.Actions) < 2 {
		return nil, errors.New("Handy 需要有效速度和至少两个脚本动作")
	}
	var b strings.Builder
	b.WriteString("# SyncPlayer\n")
	last := int64(-1)
	for _, a := range s.Actions {
		at := int64(math.Round(float64(a.At) / rate))
		if at <= last {
			continue
		}
		fmt.Fprintf(&b, "%d,%d\n", at, a.Pos)
		last = at
	}
	if b.Len() > 524288 {
		return nil, errors.New("Handy 脚本超过 512 KiB 限制")
	}
	return []byte(b.String()), nil
}
func (c *Client) host(data []byte) (string, error) {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	f, e := w.CreateFormFile("file", "sync.csv")
	if e != nil {
		return "", e
	}
	f.Write(data)
	w.Close()
	req, e := http.NewRequest("POST", c.upload, &b)
	if e != nil {
		return "", errors.New("脚本上传地址无效")
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, e := c.http.Do(req)
	if e != nil {
		return "", errors.New("Handy 临时脚本上传失败")
	}
	defer resp.Body.Close()
	var result struct {
		URL string `json:"url"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result) != nil {
		return "", errors.New("Handy 临时脚本上传失败")
	}
	u, e := url.Parse(result.URL)
	if e != nil || u.Scheme != "https" || !(u.Hostname() == "handyfeeling.com" || strings.HasSuffix(u.Hostname(), ".handyfeeling.com")) {
		return "", errors.New("脚本托管地址校验失败")
	}
	return result.URL, nil
}
func (c *Client) Tick(s script.Script, ms int64, rate float64, enabled bool) error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if !enabled {
		return c.stop()
	}
	c.mu.Lock()
	connected := c.connected
	c.mu.Unlock()
	if !connected {
		return errors.New("Handy 未连接")
	}
	c.mu.Lock()
	c.heartbeat = time.Now()
	c.mu.Unlock()
	if len(s.Actions) < 2 {
		return errors.New("Handy 需要至少两个脚本动作")
	}
	if len(c.cachedActions) != len(s.Actions) || len(c.cachedActions) == 0 || &c.cachedActions[0] != &s.Actions[0] || c.cachedRate != rate {
		data, e := csv(s, rate)
		if e != nil {
			return e
		}
		sum := sha256.Sum256(data)
		c.cachedActions = s.Actions
		c.cachedRate = rate
		c.cachedData = data
		c.cachedHash = hex.EncodeToString(sum[:])
	}
	data, hash := c.cachedData, c.cachedHash
	var e error
	if hash != c.prepared {
		if e = c.stop(); e != nil {
			return e
		}
		link, e := c.host(data)
		if e != nil {
			return e
		}
		if e = c.request("PUT", "/mode", map[string]int{"mode": 1}, nil); e != nil {
			return e
		}
		if e = c.request("PUT", "/hssp/setup", map[string]string{"url": link, "sha256": hash}, nil); e != nil {
			return e
		}
		c.prepared = hash
		c.mu.Lock()
		c.message = "Handy 脚本已准备，等待最新播放进度"
		c.mu.Unlock()
		return nil
	}
	position := int64(math.Round(float64(ms) / rate))
	c.mu.Lock()
	expected := c.anchor + time.Since(c.stamp).Milliseconds()
	playing := c.playing
	offset := c.offset
	c.mu.Unlock()
	if !playing || math.Abs(float64(position-expected)) > 250 {
		now := time.Now()
		if e = c.request("PUT", "/hssp/play", map[string]int64{"startTime": position, "estimatedServerTime": now.UnixMilli() + offset}, nil); e != nil {
			// A lost response does not prove the device rejected the command.
			c.mu.Lock()
			c.playing = true
			c.mu.Unlock()
			return e
		}
		c.mu.Lock()
		c.anchor = position
		c.stamp = now
		c.playing = true
		c.message = "Handy 正在同步"
		c.mu.Unlock()
	}
	return nil
}

const (
	EffectiveStrokeMM float64 = 105
	MinSegmentMS      int64   = 50
	MaxDurationMS     int64   = 10000
	MinSpeedMMS       float64 = 5
	MaxSpeedMMS       float64 = 1200
)

func checkSegmentSpeed(deltaPct float64, durationMS int64) error {
	distMM := math.Abs(deltaPct) * EffectiveStrokeMM / 100
	if distMM == 0 {
		return nil
	}
	speedMMS := distMM * 1000 / float64(durationMS)
	if speedMMS > MaxSpeedMMS {
		minMS := int64(math.Ceil(distMM * 1000 / MaxSpeedMMS))
		return fmt.Errorf("速度上限保护：移动速度 %.0f mm/s 超过上限 %.0f mm/s（按 105mm 有效行程，该段至少需要 %dms）", speedMMS, MaxSpeedMMS, minMS)
	}
	if speedMMS < MinSpeedMMS {
		maxMS := int64(math.Floor(distMM * 1000 / MinSpeedMMS))
		return fmt.Errorf("速度下限保护：移动速度 %.1f mm/s 低于最低速 %.0f mm/s（该段最长 %dms，否则会提前到达并停顿）", speedMMS, MinSpeedMMS, maxMS)
	}
	return nil
}

func (c *Client) LastPositionPct() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastPos
}

func (c *Client) Move(position float64, durationMS int64) error {
	if math.IsNaN(position) || math.IsInf(position, 0) || position < 0 || position > 100 {
		return errors.New("目标位置必须在 0 到 100 之间")
	}
	if durationMS < MinSegmentMS || durationMS > MaxDurationMS {
		return fmt.Errorf("频率保护：移动耗时必须在 %d 到 %d 毫秒之间", MinSegmentMS, MaxDurationMS)
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.mu.Lock()
	connected := c.connected
	curPos := c.lastPos
	c.mu.Unlock()
	if !connected {
		return errors.New("Handy 未连接")
	}
	if err := checkSegmentSpeed(position-curPos, durationMS); err != nil {
		return err
	}
	if err := c.stop(); err != nil {
		return err
	}
	c.prepared = ""
	if err := c.request("PUT", "/mode", map[string]int{"mode": 2}, nil); err != nil {
		return err
	}
	if err := c.request("PUT", "/hdsp/xpt", map[string]any{
		"position":          position,
		"duration":          durationMS,
		"stopOnTarget":      true,
		"immediateResponse": true,
	}, nil); err != nil {
		return err
	}
	c.mu.Lock()
	c.lastPos = position
	c.message = fmt.Sprintf("Handy 移动到 %.0f%%", position)
	c.mu.Unlock()
	return nil
}

func (c *Client) RunPattern(actions []script.Action) error {
	if len(actions) < 2 || len(actions) > 500 {
		return errors.New("动作序列点数必须在 2 到 500 之间")
	}
	if actions[0].At < 0 {
		return errors.New("动作序列时间不能为负数")
	}
	if actions[0].At > 0 && actions[0].At < MinSegmentMS {
		return fmt.Errorf("频率上限保护：首段动作耗时不能小于 %dms（最高 10Hz）", MinSegmentMS)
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
			if dt < MinSegmentMS {
				return fmt.Errorf("频率上限保护：第 %d 段间隔 %dms 低于下限 %dms（最高往返 10Hz）", i, dt, MinSegmentMS)
			}
			if dt > MaxDurationMS {
				return fmt.Errorf("单段时长超限：第 %d 段耗时 %dms 超过上限 %dms", i, dt, MaxDurationMS)
			}
			if err := checkSegmentSpeed(float64(a.Pos-actions[i-1].Pos), dt); err != nil {
				return fmt.Errorf("第 %d 段%w", i, err)
			}
		}
	}
	lastAt := actions[len(actions)-1].At
	if lastAt <= 0 || lastAt > 60000 {
		return errors.New("动作序列总时长必须在 1ms 到 60000ms 之间")
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.mu.Lock()
	connected := c.connected
	offset := c.offset
	c.mu.Unlock()
	if !connected {
		return errors.New("Handy 未连接")
	}
	if err := c.stop(); err != nil {
		return err
	}
	data, err := csv(script.Script{Actions: actions}, 1)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	link, err := c.host(data)
	if err != nil {
		return err
	}
	if err := c.request("PUT", "/mode", map[string]int{"mode": 1}, nil); err != nil {
		return err
	}
	if err := c.request("PUT", "/hssp/setup", map[string]string{"url": link, "sha256": hash}, nil); err != nil {
		return err
	}
	now := time.Now()
	if err := c.request("PUT", "/hssp/play", map[string]int64{"startTime": 0, "estimatedServerTime": now.UnixMilli() + offset}, nil); err != nil {
		return err
	}
	c.prepared = hash
	c.mu.Lock()
	c.anchor = 0
	c.stamp = now
	c.heartbeat = now
	c.lastPos = float64(actions[len(actions)-1].Pos)
	c.patternUntil = now.Add(time.Duration(lastAt)*time.Millisecond + 500*time.Millisecond)
	c.playing = true
	c.message = "Handy 正在执行动作序列"
	c.mu.Unlock()
	return nil
}
