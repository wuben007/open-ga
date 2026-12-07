// Package go2rtc 封装 go2rtc REST API 与进程管理。
package go2rtc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	bridge "github.com/AlexxIT/go2rtc/rgbridge"
)

// Client 调用 go2rtc。默认进程内直连（go2rtc 已编译进本程序）；
// BaseURL 非空时走 HTTP 模式，便于对接外部 go2rtc 或测试。
type Client struct {
	BaseURL  string
	HTTP     *http.Client
	embedded bool
}

// New 创建走 HTTP REST 的客户端，主要用于对接外部 go2rtc 与单元测试。
func New(baseURL string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		HTTP:    &http.Client{Timeout: 8 * time.Second},
	}
}

// NewEmbedded 创建进程内直连客户端，go2rtc 与本程序在同一进程运行。
func NewEmbedded() *Client {
	return &Client{embedded: true}
}

// Embedded 返回是否为进程内模式。
func (c *Client) Embedded() bool { return c.embedded }

// StreamsResponse 对应 GET /api/streams 的响应结构。
type StreamsResponse map[string]StreamInfo

type StreamInfo struct {
	Producers []Producer `json:"producers"`
	Consumers []Consumer `json:"consumers"`
}

// Producer.ID / Consumer.ID 用 any：go2rtc 实际返回的是数字（如 "id":4），
// 若声明为 string，json.Unmarshal 会报 "cannot unmarshal number into string"，
// embeddedStreams 随后 continue 丢掉整路流 → 字节数恒为 0、界面码率恒显示 0 B。
// 本程序并不读取这两个 id 的值，只需保证解析不失败。
type Producer struct {
	ID        any    `json:"id"`
	State     string `json:"state"`
	BytesRecv int64  `json:"bytes_recv"`
	Codec     string `json:"codec"`
	Error     string `json:"error"`
	CreatedAt int64  `json:"created_at"`
}

type Consumer struct {
	ID any `json:"id"`
}

// Streams 拉取全部流状态。
func (c *Client) Streams() (StreamsResponse, error) {
	if c.embedded {
		return embeddedStreams()
	}
	resp, err := c.HTTP.Get(c.BaseURL + "/api/streams")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("go2rtc /api/streams 返回 %d: %s", resp.StatusCode, string(body))
	}
	var out StreamsResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// AddStream 注册流。进程内直连 go2rtc streams.Patch；
// HTTP 模式使用 go2rtc 实际支持的 PATCH /api/streams?src=...&name=...。
func (c *Client) AddStream(name, source string) error {
	if c.embedded {
		return bridge.AddStream(name, source)
	}
	req, err := http.NewRequest(http.MethodPatch,
		fmt.Sprintf("%s/api/streams?src=%s&name=%s", c.BaseURL, urlQueryEscape(source), urlQueryEscape(name)), nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("添加流失败 %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

// AddStreamLegacy 保留旧路径以兼容非标准 go2rtc 构建（一般不应使用）。
func (c *Client) AddStreamLegacy(name, source string) error {
	url := fmt.Sprintf("%s/api/streams/add?src=%s&dst=%s", c.BaseURL, urlQueryEscape(source), urlQueryEscape(name))
	resp, err := c.HTTP.Post(url, "application/json", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("添加流失败 %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

// DeleteStream 删除流。
func (c *Client) DeleteStream(name string) error {
	if c.embedded {
		return bridge.DeleteStream(name)
	}
	req, err := http.NewRequest(http.MethodDelete, c.BaseURL+"/api/streams?src="+urlQueryEscape(name), nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("删除流失败 %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

// Ping 检查 go2rtc 是否可达。
func (c *Client) Ping() error {
	_, err := c.Streams()
	return err
}

func urlQueryEscape(s string) string {
	// 使用标准库避免引入额外依赖
	return newURLEncoder(s)
}

// StartEmbedded 在进程内启动 go2rtc（只能调用一次）。
func StartEmbedded(configPath string, rtspPort int, bind string) error {
	// 端口预检：go2rtc 的 listen 失败只写日志不返回错误，而且 1984 探活会打到别的实例上，
	// 所以必须在启动前自己确认端口空闲，否则会出现“显示已启动、实际全都没起来”。
	if bind == "" {
		bind = "127.0.0.1"
	}
	if err := portFree("127.0.0.1:1984"); err != nil {
		return fmt.Errorf("go2rtc API 端口 1984 已被占用（可能有另一个 RG/go2rtc 在运行）: %w", err)
	}
	if err := portFree(net.JoinHostPort(bind, strconv.Itoa(rtspPort))); err != nil {
		return fmt.Errorf("RTSP 端口 %d 已被占用: %w", rtspPort, err)
	}
	if err := portFreeUDP(net.JoinHostPort(bind, "8555")); err != nil {
		return fmt.Errorf("WebRTC 端口 8555/udp 已被占用: %w", err)
	}
	if err := bridge.Start(configPath); err != nil {
		return err
	}
	// 等 API 真正可用；5 秒内不通说明启动过程出了问题
	c := NewEmbedded()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := c.Ping(); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("go2rtc 已加载但 API 不可用，详情见数据目录下 go2rtc.log")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// portFree 检查 TCP 端口能否监听。
func portFree(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return ln.Close()
}

// portFreeUDP 检查 UDP 端口能否监听。
func portFreeUDP(addr string) error {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	return pc.Close()
}

// EmbeddedRunning 返回内嵌 go2rtc 是否已启动。
func EmbeddedRunning() bool { return bridge.Running() }

// EmbeddedVersion 是内嵌 go2rtc 的版本号。
const EmbeddedVersion = bridge.Version

func embeddedStreams() (StreamsResponse, error) {
	raw, err := bridge.Streams()
	if err != nil {
		return nil, err
	}
	out := make(StreamsResponse, len(raw))
	for name, data := range raw {
		var info StreamInfo
		if err := json.Unmarshal(data, &info); err != nil {
			continue
		}
		out[name] = info
	}
	return out, nil
}

// Supervisor 管理 go2rtc 子进程的生命周期。
type Supervisor struct {
	mu         sync.Mutex
	binPath    string
	configPath string
	cmd        *exec.Cmd
	stopping   bool
	onLog      func(string)
}

func NewSupervisor(binPath, configPath string, onLog func(string)) *Supervisor {
	return &Supervisor{binPath: binPath, configPath: configPath, onLog: onLog}
}

// FindBinary 查找 go2rtc 二进制。优先显式配置，其次同目录、PATH。
func FindBinary(explicit string) (string, error) {
	if explicit != "" {
		if _, err := os.Stat(explicit); err == nil {
			return explicit, nil
		}
		return "", fmt.Errorf("配置的 go2rtc 二进制不存在: %s", explicit)
	}
	candidates := []string{
		"go2rtc", "./go2rtc",
		filepath.Join(".", "bin", "go2rtc"+exeSuffix()),
		filepath.Join("/usr/local/bin", "go2rtc"),
	}
	if runtime.GOOS == "windows" {
		candidates = append(candidates, filepath.Join(os.Getenv("ProgramData"), "rg", "go2rtc.exe"))
	}
	for _, c := range candidates {
		if p, err := exec.LookPath(c); err == nil {
			return p, nil
		}
	}
	return "", errorsNew("未找到 go2rtc 二进制，请通过 RG_GO2RTC_BIN 指定路径")
}

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// Start 启动 go2rtc。若已在运行则返回 nil。
func (s *Supervisor) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd != nil && s.cmd.Process != nil {
		return nil
	}
	bin, err := FindBinary(s.binPath)
	if err != nil {
		return err
	}
	args := []string{}
	if s.configPath != "" {
		if _, err := os.Stat(s.configPath); err == nil {
			args = append(args, "-config", s.configPath)
		}
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdout = logWriter{s.onLog}
	cmd.Stderr = logWriter{s.onLog}
	setNoWindow(cmd) // 平台相关：Windows 避免弹窗
	if err := cmd.Start(); err != nil {
		return err
	}
	s.cmd = cmd
	go func() {
		err := cmd.Wait()
		s.mu.Lock()
		stopping := s.stopping
		s.cmd = nil
		s.mu.Unlock()
		if err != nil && !stopping {
			s.logf("go2rtc 进程退出: %v", err)
		}
	}()
	return nil
}

// Stop 停止 go2rtc。
func (s *Supervisor) Stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopping = true
	if s.cmd == nil || s.cmd.Process == nil {
		return nil
	}
	if err := terminateProcess(s.cmd); err != nil {
		return err
	}
	s.cmd = nil
	return nil
}

func (s *Supervisor) logf(format string, args ...any) {
	if s.onLog != nil {
		s.onLog(fmt.Sprintf(format, args...))
	}
}

type logWriter struct{ fn func(string) }

func (w logWriter) Write(p []byte) (int, error) {
	if w.fn != nil {
		w.fn(strings.TrimSpace(string(p)))
	}
	return len(p), nil
}

// WriteConfig 生成 go2rtc 配置。API 只绑定本机，RTSP/WebRTC 绑定 bind 指定的地址，
// 并启用 Basic 鉴权。bind 为空时回落到 127.0.0.1；容器内需要对外供流时传 0.0.0.0。
func WriteConfig(path string, username, password string, rtspPort int, bind string) error {
	bind = strings.TrimSpace(bind)
	if bind == "" {
		bind = "127.0.0.1"
	}
	cfg := map[string]any{
		"api":     map[string]any{"listen": "127.0.0.1:1984"},
		"rtsp":    map[string]any{"listen": net.JoinHostPort(bind, strconv.Itoa(rtspPort)), "username": username, "password": password},
		"webrtc":  map[string]any{"listen": net.JoinHostPort(bind, "8555")},
		"streams": map[string]any{},
		// go2rtc 自带日志默认只打到 stdout，进程被关掉就没了；落盘到数据目录便于排查
		"log": map[string]any{
			"output": "file:" + filepath.Join(filepath.Dir(path), "go2rtc.log"),
			"format": "text",
		},
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// GenerateCredential 生成随机 RTSP 凭据。
func GenerateCredential() (string, string, error) {
	u, err := randomString(16)
	if err != nil {
		return "", "", err
	}
	p, err := randomString(24)
	if err != nil {
		return "", "", err
	}
	return u, p, nil
}

var _ = bytes.MinRead
