// Package rgbridge 让 RG 网关在自身进程内启动 go2rtc。
//
// go2rtc 的模块均为 internal 包，只有 go2rtc module 内部的代码可以导入。
// 本包位于 go2rtc module 内，因此可以把初始化逻辑暴露给外部宿主（RG）。
// 调度顺序与 go2rtc 官方 main.go 保持一致。
package rgbridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"

	"github.com/AlexxIT/go2rtc/internal/alsa"
	"github.com/AlexxIT/go2rtc/internal/api"
	"github.com/AlexxIT/go2rtc/internal/api/ws"
	"github.com/AlexxIT/go2rtc/internal/app"
	"github.com/AlexxIT/go2rtc/internal/bubble"
	"github.com/AlexxIT/go2rtc/internal/debug"
	"github.com/AlexxIT/go2rtc/internal/doorbird"
	"github.com/AlexxIT/go2rtc/internal/dvrip"
	"github.com/AlexxIT/go2rtc/internal/echo"
	"github.com/AlexxIT/go2rtc/internal/eseecloud"
	"github.com/AlexxIT/go2rtc/internal/exec"
	"github.com/AlexxIT/go2rtc/internal/expr"
	"github.com/AlexxIT/go2rtc/internal/ffmpeg"
	"github.com/AlexxIT/go2rtc/internal/flussonic"
	"github.com/AlexxIT/go2rtc/internal/gopro"
	"github.com/AlexxIT/go2rtc/internal/hass"
	"github.com/AlexxIT/go2rtc/internal/hls"
	"github.com/AlexxIT/go2rtc/internal/homekit"
	"github.com/AlexxIT/go2rtc/internal/http"
	"github.com/AlexxIT/go2rtc/internal/isapi"
	"github.com/AlexxIT/go2rtc/internal/ivideon"
	"github.com/AlexxIT/go2rtc/internal/mjpeg"
	"github.com/AlexxIT/go2rtc/internal/mp4"
	"github.com/AlexxIT/go2rtc/internal/mpegts"
	"github.com/AlexxIT/go2rtc/internal/nest"
	"github.com/AlexxIT/go2rtc/internal/ngrok"
	"github.com/AlexxIT/go2rtc/internal/onvif"
	"github.com/AlexxIT/go2rtc/internal/ring"
	"github.com/AlexxIT/go2rtc/internal/roborock"
	"github.com/AlexxIT/go2rtc/internal/rtmp"
	"github.com/AlexxIT/go2rtc/internal/rtsp"
	"github.com/AlexxIT/go2rtc/internal/srtp"
	"github.com/AlexxIT/go2rtc/internal/streams"
	"github.com/AlexxIT/go2rtc/internal/tapo"
	"github.com/AlexxIT/go2rtc/internal/v4l2"
	"github.com/AlexxIT/go2rtc/internal/webrtc"
	"github.com/AlexxIT/go2rtc/internal/webtorrent"
	"github.com/AlexxIT/go2rtc/internal/wyoming"
	"github.com/AlexxIT/go2rtc/internal/yandex"
)

// Version 是内嵌 go2rtc 的版本号。
const Version = "1.9.12"

var (
	startOnce sync.Once
	startErr  error
	started   bool
	mu        sync.RWMutex
)

type module struct {
	name string
	init func()
}

// modules 顺序与 go2rtc 官方 main.go 完全一致。
func modules() []module {
	return []module{
		{"", app.Init},
		{"api", api.Init},
		{"ws", ws.Init},
		{"", streams.Init},
		{"http", http.Init},
		{"rtsp", rtsp.Init},
		{"webrtc", webrtc.Init},
		{"mp4", mp4.Init},
		{"hls", hls.Init},
		{"mjpeg", mjpeg.Init},
		{"hass", hass.Init},
		{"homekit", homekit.Init},
		{"onvif", onvif.Init},
		{"rtmp", rtmp.Init},
		{"webtorrent", webtorrent.Init},
		{"wyoming", wyoming.Init},
		{"echo", echo.Init},
		{"exec", exec.Init},
		{"expr", expr.Init},
		{"ffmpeg", ffmpeg.Init},
		{"alsa", alsa.Init},
		{"v4l2", v4l2.Init},
		{"bubble", bubble.Init},
		{"doorbird", doorbird.Init},
		{"dvrip", dvrip.Init},
		{"eseecloud", eseecloud.Init},
		{"flussonic", flussonic.Init},
		{"gopro", gopro.Init},
		{"isapi", isapi.Init},
		{"ivideon", ivideon.Init},
		{"mpegts", mpegts.Init},
		{"nest", nest.Init},
		{"ring", ring.Init},
		{"roborock", roborock.Init},
		{"tapo", tapo.Init},
		{"yandex", yandex.Init},
		{"debug", debug.Init},
		{"ngrok", ngrok.Init},
		{"srtp", srtp.Init},
	}
}

// Start 在进程内启动 go2rtc。configPath 为 YAML/JSON 配置文件路径。
// 只能调用一次；重复调用返回第一次的结果。
func Start(configPath string) error {
	startOnce.Do(func() {
		startErr = start(configPath)
		if startErr == nil {
			mu.Lock()
			started = true
			mu.Unlock()
		}
	})
	return startErr
}

func start(configPath string) error {
	if configPath == "" {
		return errors.New("go2rtc 配置文件路径不能为空")
	}
	if _, err := os.Stat(configPath); err != nil {
		return fmt.Errorf("go2rtc 配置文件不可读: %w", err)
	}

	app.Version = Version
	app.UserAgent = "go2rtc/" + Version
	app.Info["version"] = Version

	// go2rtc 官方 app.Init 依赖 flag.Parse()，宿主 RG 使用自己的参数解析。
	// 这里临时替换 os.Args，只传递配置文件，解析后恢复。
	oldArgs := os.Args
	os.Args = []string{oldArgs[0], "-config", configPath}
	func() {
		defer func() { os.Args = oldArgs }()
		for _, m := range modules() {
			if app.Modules == nil || m.name == "" || slices.Contains(app.Modules, m.name) {
				m.init()
			}
		}
	}()
	return nil
}

// Running 返回 go2rtc 是否已在进程内启动。
func Running() bool {
	mu.RLock()
	defer mu.RUnlock()
	return started
}

// Streams 返回全部流状态，结构与 go2rtc GET /api/streams 一致。
func Streams() (map[string]json.RawMessage, error) {
	if !Running() {
		return nil, errors.New("go2rtc 未启动")
	}
	out := make(map[string]json.RawMessage)
	for name := range streams.GetAllSources() {
		s := streams.Get(name)
		if s == nil {
			continue
		}
		b, err := json.Marshal(s)
		if err != nil {
			return nil, err
		}
		out[name] = b
	}
	return out, nil
}

// AddStream 注册或替换一路流（等价于 go2rtc 的 PATCH /api/streams）。
func AddStream(name, source string) error {
	if !Running() {
		return errors.New("go2rtc 未启动")
	}
	if name == "" || source == "" {
		return errors.New("流名称与源地址不能为空")
	}
	_, err := streams.Patch(name, source)
	return err
}

// DeleteStream 删除一路流。
func DeleteStream(name string) error {
	if !Running() {
		return errors.New("go2rtc 未启动")
	}
	streams.Delete(name)
	return nil
}
