package bridge

import (
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"rg/internal/config"
	"rg/internal/crypto"
	"rg/internal/model"
	"rg/internal/store"
)

func newManagerFixture(t *testing.T) (*Manager, *store.Store, *crypto.Manager) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "rg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := config.Default()
	cfg.DataDir = dir
	km := crypto.New(dir)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := &Manager{
		cfg: cfg, st: st, km: km,
		cfgPath: filepath.Join(dir, "andmu-bridge.json"),
		logger:  logger,
		sup:     New("node", filepath.Join(dir, "index.js"), filepath.Join(dir, "andmu-bridge.json"), 1985, nil),
	}
	return m, st, km
}

// 没配账号时不应该拉起插件（空跑会占内存还弹浏览器）。
func TestAccountConfiguredRequiresEnabledAndmuStream(t *testing.T) {
	m, st, _ := newManagerFixture(t)

	if m.AccountConfigured() {
		t.Fatal("空库不应认为已配置账号")
	}

	disabled := &model.Stream{Name: "a", PluginType: "cmcc-v1", Enabled: false}
	if err := st.CreateStream(disabled); err != nil {
		t.Fatal(err)
	}
	if m.AccountConfigured() {
		t.Fatal("停用的流不应触发插件启动")
	}

	other := &model.Stream{Name: "b", PluginType: "rtsp", Enabled: true}
	if err := st.CreateStream(other); err != nil {
		t.Fatal(err)
	}
	if m.AccountConfigured() {
		t.Fatal("非 cmcc-v1 流不应触发插件启动")
	}

	enabled := &model.Stream{Name: "c", PluginType: "cmcc-v1", Enabled: true}
	if err := st.CreateStream(enabled); err != nil {
		t.Fatal(err)
	}
	if !m.AccountConfigured() {
		t.Fatal("启用中的 cmcc-v1 流应触发插件启动")
	}
}

// 凭据库锁定时不要重启插件：拿不到摄像头密码，重启只会反复失败刷日志。
func TestEnsureRefusesWhenVaultLocked(t *testing.T) {
	m, _, km := newManagerFixture(t)
	if err := km.Init("master-pass-123"); err != nil {
		t.Fatal(err)
	}
	// 模拟进程重启：新实例内存里没有主密钥
	m.km = crypto.New(m.cfg.DataDir)
	if !m.km.Locked() {
		t.Fatal("新实例应为锁定状态")
	}

	err := m.Ensure()
	if err == nil {
		t.Fatal("锁定状态下 Ensure 应返回错误")
	}
	if !strings.Contains(err.Error(), "凭据库已锁定") {
		t.Fatalf("错误信息应提示解锁，实际: %v", err)
	}
	if st := m.Status(); st["last_error"] == "" {
		t.Fatal("状态里应记录上次错误")
	}
}
