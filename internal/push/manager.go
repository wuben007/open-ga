// Package push 管理「把本地流推到外部平台」的推流目标。
//
// 推流本身由内嵌 go2rtc 完成（flv 封装 + 纯 Go RTMP 客户端，不依赖 ffmpeg，
// 也不做转码）。本包只负责三件事：
//  1. 进程启动时把数据库里 enabled 的目标重新拉起来；
//  2. 断线后自动重连，并把最后一次错误留给界面展示；
//  3. 提供可停止的句柄，界面上点「停止」能立刻断开，不用重启进程。
package push

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"rg/internal/model"
	"rg/internal/store"

	bridge "github.com/AlexxIT/go2rtc/rgbridge"
)

// 断线重连间隔。和 go2rtc 自带 Publish 的节奏保持一致。
const retryInterval = 5 * time.Second

// State 是一个推流目标的运行态。
type State struct {
	State     string `json:"state"` // connecting / pushing / retrying / error / stopped
	LastError string `json:"last_error,omitempty"`
	Since     string `json:"since,omitempty"`
}

// Manager 管理全部推流目标。
type Manager struct {
	store *store.Store
	log   *slog.Logger

	mu     sync.Mutex
	runs   map[int64]*runner
	ctx    context.Context
	cancel context.CancelFunc
}

// New 创建管理器。Start 之前不会拉起任何推流。
func New(st *store.Store, log *slog.Logger) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{store: st, log: log, runs: map[int64]*runner{}, ctx: ctx, cancel: cancel}
}

// Start 恢复所有启用中的推流目标。
// 必须在流已注册进 go2rtc 之后调用，否则首轮会因「流不存在」重试。
func (m *Manager) Start() {
	targets, err := m.store.ListPushTargets("")
	if err != nil {
		m.log.Warn("读取推流目标失败", "err", err)
		return
	}
	for _, t := range targets {
		if t.Enabled {
			m.start(t)
		}
	}
	if len(m.runs) > 0 {
		m.log.Info("已恢复推流目标", "count", len(m.runs))
	}
}

// Close 停止全部推流。
func (m *Manager) Close() {
	m.cancel()
	m.mu.Lock()
	runs := m.runs
	m.runs = map[int64]*runner{}
	m.mu.Unlock()
	for _, r := range runs {
		r.stop()
	}
}

// Add 新建目标并立即开始推流（enabled=false 时只落库不推）。
func (m *Manager) Add(t model.PushTarget) {
	if t.Enabled {
		m.start(t)
	}
}

// Enable 启用/停用目标，运行态随之变化。
func (m *Manager) Enable(t model.PushTarget, enabled bool) {
	if !enabled {
		m.StopTarget(t.ID)
		return
	}
	m.start(t)
}

// StopTarget 停止单个目标。
func (m *Manager) StopTarget(id int64) {
	m.mu.Lock()
	r := m.runs[id]
	delete(m.runs, id)
	m.mu.Unlock()
	if r != nil {
		r.stop()
	}
}

// StopStream 停止某一路流的全部推流（删除流时调用）。
func (m *Manager) StopStream(stream string) {
	m.mu.Lock()
	var stop []*runner
	for id, r := range m.runs {
		if r.stream == stream {
			stop = append(stop, r)
			delete(m.runs, id)
		}
	}
	m.mu.Unlock()
	for _, r := range stop {
		r.stop()
	}
}

// Status 返回运行态；stream 为空时返回全部。没在跑的目标不出现在结果里，
// 由调用方按「已停止」处理。
func (m *Manager) Status(stream string) map[int64]State {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[int64]State, len(m.runs))
	for id, r := range m.runs {
		if stream != "" && r.stream != stream {
			continue
		}
		out[id] = r.snapshot()
	}
	return out
}

func (m *Manager) start(t model.PushTarget) {
	m.mu.Lock()
	if old := m.runs[t.ID]; old != nil {
		m.mu.Unlock()
		old.stop()
		m.mu.Lock()
	}
	ctx, cancel := context.WithCancel(m.ctx)
	r := &runner{id: t.ID, stream: t.Stream, url: t.URL, cancel: cancel, state: "connecting", since: time.Now()}
	m.runs[t.ID] = r
	m.mu.Unlock()

	go r.loop(ctx, m.log)
}

// runner 是单个推流目标的执行体。
type runner struct {
	id     int64
	stream string
	url    string
	cancel context.CancelFunc

	mu      sync.Mutex
	state   string
	lastErr string
	since   time.Time
}

func (r *runner) set(state, errMsg string) {
	r.mu.Lock()
	r.state, r.lastErr, r.since = state, errMsg, time.Now()
	r.mu.Unlock()
}

func (r *runner) snapshot() State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return State{State: r.state, LastError: r.lastErr, Since: r.since.Format(time.RFC3339)}
}

func (r *runner) stop() {
	if r.cancel != nil {
		r.cancel()
	}
}

func (r *runner) loop(ctx context.Context, log *slog.Logger) {
	for {
		if ctx.Err() != nil {
			r.set("stopped", "")
			return
		}
		r.set("connecting", "")
		h, err := bridge.Publish(r.stream, r.url)
		if err != nil {
			// 流还没注册（插件尚未出流）、地址写错、平台拒绝握手都会走这里
			r.set("error", err.Error())
			log.Warn("推流失败，稍后重试", "stream", r.stream, "target", r.id, "err", err)
			if !sleep(ctx, retryInterval) {
				r.set("stopped", "")
				return
			}
			continue
		}
		r.set("pushing", "")
		log.Info("推流已建立", "stream", r.stream, "target", r.id)
		select {
		case <-h.Done():
			h.Stop()
			r.set("retrying", "推流连接已断开，5 秒后重连")
			log.Warn("推流连接断开，稍后重连", "stream", r.stream, "target", r.id)
			if !sleep(ctx, retryInterval) {
				r.set("stopped", "")
				return
			}
		case <-ctx.Done():
			h.Stop()
			r.set("stopped", "")
			log.Info("推流已停止", "stream", r.stream, "target", r.id)
			return
		}
	}
}

// sleep 等待 d，返回 false 表示等待期间被取消。
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
