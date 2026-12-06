package bridge

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"rg/internal/config"
	"rg/internal/crypto"
	"rg/internal/store"
)

// Manager 负责 andmu-bridge 插件的按需启动与存活巡检。
//
// 设计要点：
//   - 只有配置了和目账号（存在启用的 cmcc-v1 流）才启动插件，避免空跑
//   - 每 30 秒巡检一次，进程不在或健康检查连续失败就重新拉起
//   - 凭据库锁定时不重启（重启也拿不到摄像头密码），只打一条节流日志
type Manager struct {
	cfg     *config.Config
	st      *store.Store
	km      *crypto.Manager
	cfgPath string
	logger  *slog.Logger
	sup     *Supervisor

	guard       time.Duration
	mu          sync.Mutex
	restarts    int
	failStreak  int
	nextAttempt time.Time
	lastErr     string
	lastStart   time.Time
	lastWarn    time.Time
}

// NewManager 解析 Node 运行时与脚本路径，构造插件管理器。
func NewManager(cfg *config.Config, st *store.Store, km *crypto.Manager, cfgPath string, logger *slog.Logger) (*Manager, error) {
	script := cfg.AndmuBridgeScript
	if script == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		script = filepath.Join(filepath.Dir(exe), "bridge", "andmu-bridge", "index.js")
	}
	if _, err := os.Stat(script); err != nil {
		return nil, fmt.Errorf("未找到 andmu-bridge 脚本: %s", script)
	}
	nodeBin, err := ResolveNode(cfg.AndmuBridgeNode)
	if err != nil {
		return nil, err
	}
	logger.Info("andmu-bridge 运行时", "node", nodeBin, "browser", ResolveBrowser(cfg.AndmuBridgeEdgeBin))
	onLog := func(line string) { logger.Info("andmu-bridge", "line", line) }
	sup := New(nodeBin, script, cfgPath, cfg.AndmuBridgePort, onLog)
	return &Manager{cfg: cfg, st: st, km: km, cfgPath: cfgPath, logger: logger, sup: sup, guard: 60 * time.Second}, nil
}

// Supervisor 返回底层进程管理器，供 API 代理请求使用。
func (m *Manager) Supervisor() *Supervisor { return m.sup }

// AccountConfigured 判断是否配置了和目账号（存在启用的 cmcc-v1 流）。
func (m *Manager) AccountConfigured() bool {
	streams, err := m.st.ListStreams()
	if err != nil {
		return false
	}
	for _, s := range streams {
		if s.PluginType == "cmcc-v1" && s.Enabled {
			return true
		}
	}
	return false
}

// Ensure 重建配置并（重新）启动插件，等健康检查通过才返回。
func (m *Manager) Ensure() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ensureLocked()
}

func (m *Manager) ensureLocked() error {
	if m.km.IsInitialized() && m.km.Locked() {
		err := fmt.Errorf("凭据库已锁定，请先在 Web 界面输入主密码解锁")
		m.lastErr = err.Error()
		return err
	}
	bc, err := BuildConfig(m.cfg, m.st, m.km)
	if err != nil {
		m.lastErr = err.Error()
		return err
	}
	if err := WriteConfig(m.cfgPath, bc); err != nil {
		m.lastErr = err.Error()
		return err
	}
	// 进程已退出（崩溃或被杀）时也要重新拉起，否则配置更新后永远不生效
	if m.sup.Running() {
		_ = m.sup.Stop()
	}
	// 端口没释放就拉起新进程会 bind 失败并瞬间退出（表现为没有日志的 exit status 5）。
	// 上一次 rg 被直接关掉时可能留下仍在监听的 node.exe，这里顺手清理掉。
	if !m.sup.WaitPortFree(2 * time.Second) {
		if pid, ok := KillStaleListener(m.cfg.AndmuBridgePort); ok {
			m.logger.Warn("已清理残留的插件进程", "pid", pid, "port", m.cfg.AndmuBridgePort)
		}
	}
	if !m.sup.WaitPortFree(3 * time.Second) {
		err := fmt.Errorf("端口 %d 仍被占用，无法启动插件（请结束占用该端口的进程后重试）", m.cfg.AndmuBridgePort)
		m.lastErr = err.Error()
		return err
	}
	if err := m.sup.Start(); err != nil {
		m.lastErr = err.Error()
		return err
	}
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := m.sup.Health(); err == nil {
			m.lastErr = ""
			m.lastStart = time.Now()
			m.restarts++
			return nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	err = fmt.Errorf("插件已拉起但健康检查未通过，详见数据目录下的 andmu-bridge.log")
	m.lastErr = err.Error()
	return err
}

// Watch 每 interval 巡检一次：插件没在跑或健康检查失败就重新拉起。
func (m *Manager) Watch(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	// 刚拉起过的保护窗口取两倍巡检间隔，避免启动过程中被自己的巡检打断
	m.guard = 2 * interval
	m.logger.Info("andmu-bridge 巡检已启用", "interval", interval.String())
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.tick()
		}
	}
}

func (m *Manager) tick() {
	if !m.AccountConfigured() {
		// 账号被删干净后不再空跑插件；留 5 分钟缓冲，避免导入过程中被自己停掉
		m.mu.Lock()
		idle := time.Since(m.lastStart) > 5*time.Minute
		m.mu.Unlock()
		if idle && m.sup.Running() {
			_ = m.sup.Stop()
			m.logger.Info("未配置和目账号，插件已停止")
		}
		return
	}
	if m.km.IsInitialized() && m.km.Locked() {
		m.warnThrottled("凭据库已锁定，暂停插件巡检（解锁后自动恢复）")
		return
	}
	if m.sup.Running() {
		if _, err := m.sup.Health(); err == nil {
			m.mu.Lock()
			m.failStreak = 0
			m.mu.Unlock()
			return
		}
	}
	// 刚拉起过就再等一轮，避免启动过程中被自己的巡检打断
	m.mu.Lock()
	recent := time.Since(m.lastStart) < m.guard
	wait := time.Until(m.nextAttempt)
	m.mu.Unlock()
	if recent {
		return
	}
	// 连续失败时逐步退避：插件起不来通常要人工介入（账号错、profile 被占），
	// 每 30 秒拉起一次浏览器只会一直弹窗口。
	if wait > 0 {
		return
	}
	if err := m.Ensure(); err != nil {
		m.mu.Lock()
		m.failStreak++
		backoff := time.Duration(1<<min(m.failStreak, 4)) * time.Minute
		m.nextAttempt = time.Now().Add(backoff)
		streak := m.failStreak
		m.mu.Unlock()
		m.logger.Warn("插件巡检重启失败", "err", err, "streak", streak, "next_retry_in", backoff.String())
		return
	}
	m.mu.Lock()
	n := m.restarts
	m.failStreak = 0
	m.nextAttempt = time.Time{}
	m.mu.Unlock()
	m.logger.Info("插件未运行，已由巡检重新拉起", "restarts", n)
}

// Stop 停止插件进程。
func (m *Manager) Stop() { _ = m.sup.Stop() }

// Status 返回插件运行状态，供 /api/andmu/status 展示。
func (m *Manager) Status() map[string]any {
	m.mu.Lock()
	restarts, lastErr := m.restarts, m.lastErr
	lastStart := m.lastStart
	m.mu.Unlock()
	out := map[string]any{
		"account_configured": m.AccountConfigured(),
		"restarts":           restarts,
		"last_error":         lastErr,
	}
	if !lastStart.IsZero() {
		out["last_start"] = lastStart.Format(time.RFC3339)
	}
	return out
}

// warnThrottled 同一条告警 5 分钟内只打一次，避免巡检刷屏。
func (m *Manager) warnThrottled(msg string) {
	m.mu.Lock()
	skip := time.Since(m.lastWarn) < 5*time.Minute
	m.lastWarn = time.Now()
	m.mu.Unlock()
	if !skip {
		m.logger.Warn(msg)
	}
}
