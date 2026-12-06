package config

import (
	"os"
	"path/filepath"
	"testing"
)

// 首次启动会生成配置文件；生成的默认值必须能被原样读回，否则用户改完重启就丢设置。
func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := DefaultPath(dir)

	c := Default()
	c.DataDir = dir
	c.AndmuBridgeHeadless = true
	c.AndmuBridgeWatchSeconds = 45
	if err := c.Save(path); err != nil {
		t.Fatal(err)
	}

	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.AndmuBridgeHeadless {
		t.Fatalf("headless 未持久化: %+v", got)
	}
	if got.AndmuBridgeWatchSeconds != 45 {
		t.Fatalf("巡检间隔未持久化: %d", got.AndmuBridgeWatchSeconds)
	}
	if got.Listen != c.Listen || got.AndmuBridgePort != c.AndmuBridgePort {
		t.Fatalf("其他字段不一致: %+v", got)
	}
}

// 配置文件与 Docker 的 env 用法都要保留：环境变量必须能覆盖文件。
func TestEnvOverridesFile(t *testing.T) {
	dir := t.TempDir()
	path := DefaultPath(dir)
	c := Default()
	c.DataDir = dir
	c.AndmuBridgeHeadless = false
	if err := c.Save(path); err != nil {
		t.Fatal(err)
	}

	t.Setenv("RG_DATA_DIR", dir)
	t.Setenv("RG_ANDMU_BRIDGE_HEADLESS", "1")
	t.Setenv("RG_ANDMU_BRIDGE_WATCH_SECONDS", "15")

	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.AndmuBridgeHeadless {
		t.Fatal("RG_ANDMU_BRIDGE_HEADLESS=1 应覆盖文件里的 false")
	}
	if got.AndmuBridgeWatchSeconds != 15 {
		t.Fatalf("RG_ANDMU_BRIDGE_WATCH_SECONDS 未生效: %d", got.AndmuBridgeWatchSeconds)
	}
}

// 未指定 RG_DATA_DIR 时，配置文件应落在默认数据目录下。
func TestDefaultPathUnderDataDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RG_DATA_DIR", dir)
	if got := DefaultDataDir(); got != dir {
		t.Fatalf("DefaultDataDir 应跟随 RG_DATA_DIR: %s", got)
	}
	if got := DefaultPath(DefaultDataDir()); got != filepath.Join(dir, "config.json") {
		t.Fatalf("默认配置路径不对: %s", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(err) {
		t.Fatal("Load 之前不应存在配置文件")
	}
}
