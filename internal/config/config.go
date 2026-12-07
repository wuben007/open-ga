// Package config 管理 RG 配置：YAML 文件 + 环境变量覆盖。
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Config 全局配置。
type Config struct {
	Listen       string `json:"listen"`     // 管理面监听地址
	DataDir      string `json:"data_dir"`   // SQLite 与归档所在目录
	Go2rtcAPI    string `json:"go2rtc_api"` // go2rtc API 地址
	Go2rtcBin    string `json:"go2rtc_bin"` // go2rtc 二进制路径，空则自动查找
	RTSPPort     int    `json:"rtsp_port"`
	RTSPBind     string `json:"rtsp_bind"`    // go2rtc RTSP/WebRTC 监听地址：0.0.0.0 局域网可拉流，127.0.0.1 仅本机
	AlwaysOn     bool   `json:"always_on"`    // 常驻拉流，默认 true
	SampleEvery  int    `json:"sample_every"` // 采样间隔秒
	LogLevel     string `json:"log_level"`
	SessionToken string `json:"-"` // 运行时生成，不落盘

	// andmu-bridge：把和目 P2P 摄像头转为 HLS 的桥接进程
	AndmuBridgeEnabled    bool   `json:"andmu_bridge_enabled"`
	AndmuBridgeNode       string `json:"andmu_bridge_node"`
	AndmuBridgeScript     string `json:"andmu_bridge_script"`
	AndmuBridgePort       int    `json:"andmu_bridge_port"`
	AndmuBridgeProfile    string `json:"andmu_bridge_profile"`
	AndmuBridgeEdgeBin    string `json:"andmu_bridge_edge_bin"`
	AndmuBridgeMaxStreams int    `json:"andmu_bridge_max_streams"`
	// AndmuBridgeHeadless 为 true 时不弹浏览器窗口（取流仍在后台进行）。
	// 首次登录若遇到图形验证码，需要临时关掉才能人工过验证。
	AndmuBridgeHeadless bool `json:"andmu_bridge_headless"`
	// AndmuBridgeWatchSeconds 插件巡检间隔（秒），0 表示用默认 30 秒。
	AndmuBridgeWatchSeconds int `json:"andmu_bridge_watch_seconds"`
}

// DefaultDataDir 返回数据目录：环境变量优先，Windows 用 ProgramData，Linux 用 /var/lib/rg。
func DefaultDataDir() string {
	if v := os.Getenv("RG_DATA_DIR"); v != "" {
		return v
	}
	if os.PathSeparator == '\\' {
		return filepath.Join(os.Getenv("ProgramData"), "rg")
	}
	return "/var/lib/rg"
}

// DefaultPath 返回默认配置文件路径（数据目录下的 config.json）。
func DefaultPath(dataDir string) string { return filepath.Join(dataDir, "config.json") }

// Default 返回默认配置。Windows 用 ProgramData，Linux 用 /var/lib/rg。
func Default() *Config {
	dataDir := DefaultDataDir()
	return &Config{
		Listen:    "0.0.0.0:8080",
		DataDir:   dataDir,
		Go2rtcAPI: "http://127.0.0.1:1984",
		Go2rtcBin: "",
		RTSPPort:  8554,
		// 与 go2rtc 官方默认一致（:8554 监听所有网卡）。RTSP 带随机账号密码，
		// 非本机访问必须鉴权；只想本机用就改成 127.0.0.1。
		RTSPBind:    "0.0.0.0",
		AlwaysOn:    true,
		SampleEvery: 30,
		LogLevel:    "info",

		// 默认开启：发布包自带运行时，双击就能用；脚本缺失时会记警告不影响其他功能
		AndmuBridgeEnabled:    true,
		AndmuBridgeNode:       "node",
		AndmuBridgeScript:     "",
		AndmuBridgePort:       1985,
		AndmuBridgeProfile:    "",
		AndmuBridgeEdgeBin:    "",
		AndmuBridgeMaxStreams: 8,

		AndmuBridgeWatchSeconds: 30,
	}
}

// Load 从 JSON 文件加载配置，然后应用环境变量覆盖。
func Load(path string) (*Config, error) {
	c := Default()
	if path != "" {
		b, err := os.ReadFile(path)
		if err == nil {
			if err := json.Unmarshal(b, c); err != nil {
				return nil, fmt.Errorf("解析配置 %s: %w", path, err)
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	envMap := map[string]*string{
		"RG_LISTEN":                &c.Listen,
		"RG_DATA_DIR":              &c.DataDir,
		"RG_GO2RTC_API":            &c.Go2rtcAPI,
		"RG_GO2RTC_BIN":            &c.Go2rtcBin,
		"RG_LOG_LEVEL":             &c.LogLevel,
		"RG_RTSP_BIND":             &c.RTSPBind,
		"RG_ANDMU_BRIDGE_NODE":     &c.AndmuBridgeNode,
		"RG_ANDMU_BRIDGE_SCRIPT":   &c.AndmuBridgeScript,
		"RG_ANDMU_BRIDGE_PROFILE":  &c.AndmuBridgeProfile,
		"RG_ANDMU_BRIDGE_EDGE_BIN": &c.AndmuBridgeEdgeBin,
	}
	for k, p := range envMap {
		if v := os.Getenv(k); v != "" {
			*p = v
		}
	}
	if v := os.Getenv("RG_ANDMU_BRIDGE_ENABLED"); v != "" {
		c.AndmuBridgeEnabled = v == "1" || strings.EqualFold(v, "true")
	}
	if v := os.Getenv("RG_ANDMU_BRIDGE_HEADLESS"); v != "" {
		c.AndmuBridgeHeadless = v == "1" || strings.EqualFold(v, "true")
	}
	if v := os.Getenv("RG_RTSP_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.RTSPPort = n
		}
	}
	if v := os.Getenv("RG_ANDMU_BRIDGE_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.AndmuBridgePort = n
		}
	}
	if v := os.Getenv("RG_ANDMU_BRIDGE_MAX_STREAMS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.AndmuBridgeMaxStreams = n
		}
	}
	if v := os.Getenv("RG_ANDMU_BRIDGE_WATCH_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			c.AndmuBridgeWatchSeconds = n
		}
	}
	if err := os.MkdirAll(c.DataDir, 0o700); err != nil {
		return nil, err
	}
	return c, nil
}

// DBPath 返回 SQLite 文件路径。
func (c *Config) DBPath() string { return filepath.Join(c.DataDir, "rg.db") }

// RTSPLoopbackOnly 报告 RTSP 是否只监听本机回环。只监听回环时，
// 同一台机器上的 VLC/ffplay 能用 127.0.0.1 拉流，其他设备一律连不上。
func (c *Config) RTSPLoopbackOnly() bool {
	b := strings.TrimSpace(c.RTSPBind)
	return b == "" || b == "localhost" || strings.HasPrefix(b, "127.")
}

// Save 把当前配置写成 JSON 文件（原子写入）。首次启动时会自动生成一份，
// 之后用户直接改这个文件即可，不必再记环境变量。
func (c *Config) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
