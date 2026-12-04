// Package alert 实现 PRD 3.5 的告警引擎。
//
// 核心决策：不引入 Prometheus。每 30s 拉取 go2rtc /api/streams，
// 用 bytes_recv 差值计算速率，判定四条规则。
// FR-4.2 "有连接无数据" 不要求 consumers > 0 —— 常驻模式下无人观看也要告警。
package alert

import (
	"fmt"
	"log/slog"
	"sync"
	"time"

	"rg/internal/go2rtc"
	"rg/internal/model"
	"rg/internal/store"
)

// Notifier 通知出口（邮件 / webhook）。
type Notifier interface {
	Notify(event model.AlertEvent) error
}

// Engine 告警引擎。
type Engine struct {
	store    *store.Store
	client   *go2rtc.Client
	notifier Notifier
	logger   *slog.Logger
	interval time.Duration
	alwaysOn bool
	stop     chan struct{}
	mu       sync.Mutex
	running  bool

	// 每条流的规则状态
	states map[string]*streamState
}

type streamState struct {
	noDataSince  time.Time
	lowRateSince time.Time
	offlineSince time.Time
	lastBytes    int64
	lastAt       time.Time
	samples      int
	active       map[string]int64 // rule -> event ID
	lastNotify   map[string]time.Time
	reconnectAt  []time.Time
}

func New(s *store.Store, c *go2rtc.Client, n Notifier, logger *slog.Logger, interval time.Duration, alwaysOn bool) *Engine {
	return &Engine{
		store: s, client: c, notifier: n, logger: logger,
		interval: interval, alwaysOn: alwaysOn,
		stop: make(chan struct{}), states: map[string]*streamState{},
	}
}

// Start 启动采样循环。
func (e *Engine) Start() {
	e.mu.Lock()
	if e.running {
		e.mu.Unlock()
		return
	}
	e.running = true
	e.mu.Unlock()
	go e.loop()
}

// Stop 停止采样循环。
func (e *Engine) Stop() {
	e.mu.Lock()
	if !e.running {
		e.mu.Unlock()
		return
	}
	e.running = false
	e.mu.Unlock()
	close(e.stop)
}

func (e *Engine) loop() {
	ticker := time.NewTicker(e.interval)
	defer ticker.Stop()
	for {
		select {
		case <-e.stop:
			return
		case <-ticker.C:
			if err := e.Sample(); err != nil {
				e.logger.Warn("告警采样失败", "err", err)
			}
		}
	}
}

// Sample 执行一次采样与规则判定。
func (e *Engine) Sample() error {
	streams, err := e.client.Streams()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	rules, err := e.store.ListRules()
	if err != nil {
		return err
	}
	ruleMap := map[string]model.AlertRule{}
	for _, r := range rules {
		ruleMap[r.RuleType] = r
	}

	// 清理超过 2 小时的采样点
	defer e.store.PruneSamples(now.Add(-2 * time.Hour))

	for name, info := range streams {
		var totalBytes int64
		var producerState, codec, lastErr string
		online := false
		if len(info.Producers) > 0 {
			p := info.Producers[0]
			totalBytes = p.BytesRecv
			producerState = p.State
			codec = p.Codec
			lastErr = p.Error
			online = true
		}
		_ = e.store.AddSample(name, now, totalBytes, online)

		st := e.states[name]
		if st == nil {
			st = &streamState{
				active: map[string]int64{}, lastNotify: map[string]time.Time{},
			}
			e.states[name] = st
		}

		// 计数器归零（go2rtc 重启）：重置基线，本轮不判定
		if st.samples > 0 && totalBytes < st.lastBytes {
			st.lastBytes = totalBytes
			st.lastAt = now
			e.logger.Info("检测到字节计数器归零，重置基线", "stream", name)
			continue
		}
		rate := float64(0)
		if st.samples > 0 && !st.lastAt.IsZero() {
			secs := now.Sub(st.lastAt).Seconds()
			if secs > 0 {
				rate = float64(totalBytes-st.lastBytes) / secs
			}
		}
		st.lastBytes = totalBytes
		st.lastAt = now
		// 至少 3 个采样点才开始判定（避免首采误报）
		st.samples++
		if st.samples < 3 {
			continue
		}

		// FR-4.1 流离线：producer 消失或 bytes 连续 N 秒无增长
		e.evalOffline(name, online, rate, ruleMap["offline"], st, now)
		// FR-4.2 有连接无数据：rate==0 且持续 N 秒，不要求 consumers>0
		e.evalNoData(name, online, rate, ruleMap["no_data"], st, now)
		// FR-4.3 码率过低：rate < 阈值且 > 0
		e.evalLowRate(name, rate, ruleMap["low_rate"], st, now)
		// FR-4.4 重连频繁
		e.evalReconnect(name, online, producerState, ruleMap["reconnect"], st, now)

		_ = codec
		_ = lastErr
	}
	return nil
}

func (e *Engine) evalOffline(name string, online bool, rate float64, rule model.AlertRule, st *streamState, now time.Time) {
	if !rule.Enabled {
		return
	}
	if !online || rate == 0 {
		if st.offlineSince.IsZero() {
			st.offlineSince = now
		}
		if now.Sub(st.offlineSince) >= time.Duration(rule.Duration)*time.Second {
			e.trigger(name, "offline", fmt.Sprintf("流离线或无数据增长（%d 秒）", rule.Duration), st, now, rule)
		}
	} else {
		if !st.offlineSince.IsZero() {
			st.offlineSince = time.Time{}
			e.recover(name, "offline", st, now)
		}
	}
}

func (e *Engine) evalNoData(name string, online bool, rate float64, rule model.AlertRule, st *streamState, now time.Time) {
	if !rule.Enabled {
		return
	}
	// 关键：这里刻意不检查 consumers。常驻模式下无人观看时断了也要告警。
	if online && rate == 0 {
		if st.noDataSince.IsZero() {
			st.noDataSince = now
		}
		if now.Sub(st.noDataSince) >= time.Duration(rule.Duration)*time.Second {
			e.trigger(name, "no_data", fmt.Sprintf("有连接但码率为 0（%d 秒）", rule.Duration), st, now, rule)
		}
	} else {
		if !st.noDataSince.IsZero() {
			st.noDataSince = time.Time{}
			e.recover(name, "no_data", st, now)
		}
	}
}

func (e *Engine) evalLowRate(name string, rate float64, rule model.AlertRule, st *streamState, now time.Time) {
	if !rule.Enabled || rule.Threshold <= 0 {
		return
	}
	// rate == 0 交给 no_data 处理，避免重复告警
	if rate > 0 && rate < rule.Threshold {
		if st.lowRateSince.IsZero() {
			st.lowRateSince = now
		}
		if now.Sub(st.lowRateSince) >= time.Duration(rule.Duration)*time.Second {
			e.trigger(name, "low_rate", fmt.Sprintf("码率过低：%.1f B/s < %.0f B/s", rate, rule.Threshold), st, now, rule)
		}
	} else {
		if !st.lowRateSince.IsZero() {
			st.lowRateSince = time.Time{}
			e.recover(name, "low_rate", st, now)
		}
	}
}

func (e *Engine) evalReconnect(name string, online bool, producerState string, rule model.AlertRule, st *streamState, now time.Time) {
	if !rule.Enabled {
		return
	}
	// producer 状态从离线变为在线视为一次重连
	if online && producerState == "live" && st.samples > 3 {
		st.reconnectAt = append(st.reconnectAt, now)
	}
	cutoff := now.Add(-time.Duration(rule.Duration) * time.Second)
	kept := st.reconnectAt[:0]
	for _, t := range st.reconnectAt {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	st.reconnectAt = kept
	if float64(len(st.reconnectAt)) > rule.Threshold {
		e.trigger(name, "reconnect", fmt.Sprintf("10 分钟内重连 %d 次", len(st.reconnectAt)), st, now, rule)
	}
}

func (e *Engine) trigger(stream, rule, msg string, st *streamState, now time.Time, cfg model.AlertRule) {
	// 静默期：同流同规则在触发后一段时间内不重复通知
	if last, ok := st.lastNotify[rule]; ok && now.Sub(last) < time.Duration(cfg.SilencePeriod)*time.Second {
		return
	}
	if _, active := st.active[rule]; active {
		return
	}
	event := model.AlertEvent{
		Stream: stream, Rule: rule, State: "triggered",
		Message: msg, TriggeredAt: now,
	}
	if err := e.store.AddEvent(&event); err != nil {
		e.logger.Error("写入告警事件失败", "err", err)
		return
	}
	st.active[rule] = event.ID
	st.lastNotify[rule] = now
	e.logger.Warn("告警触发", "stream", stream, "rule", rule, "msg", msg)
	if e.notifier != nil {
		if err := e.notifier.Notify(event); err != nil {
			e.logger.Error("发送告警通知失败", "err", err)
		}
	}
}

func (e *Engine) recover(stream, rule string, st *streamState, now time.Time) {
	id, ok := st.active[rule]
	if !ok {
		return
	}
	if err := e.store.UpdateEventRecovery(id, now); err != nil {
		e.logger.Error("更新告警恢复失败", "err", err)
		return
	}
	delete(st.active, rule)
	e.logger.Info("告警恢复", "stream", stream, "rule", rule)
	event := model.AlertEvent{
		Stream: stream, Rule: rule, State: "recovered",
		Message: "告警已恢复", TriggeredAt: now,
	}
	if e.notifier != nil {
		_ = e.notifier.Notify(event)
	}
}
