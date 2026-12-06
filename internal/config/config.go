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
	RTSPBind     string `json:"rtsp_bind"`    // go2rtc RTSP/WebRTC 监听地址，默认仅本机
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
	// AndmuBridgeWatchSeconds 插件巡检间隔（秒），0 表示用默认 30 秒。
	AndmuBridgeWatchSeconds int `json:"andmu_bridge_watch_seconds"`
}

// Default 返回默认配置。Windows 用 ProgramData，Linux 用 /var/lib/rg。
func Default() *Config {
	dataDir := "/var/lib/rg"
	if os.PathSeparator == '\\' {
		dataDir = filepath.Join(os.Getenv("ProgramData"), "rg")
	}
	return &Config{
		Listen:      "0.0.0.0:8080",
		DataDir:     dataDir,
		Go2rtcAPI:   "http://127.0.0.1:1984",
		Go2rtcBin:   "",
		RTSPPort:    8554,
		RTSPBind:    "127.0.0.1",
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
