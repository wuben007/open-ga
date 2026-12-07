// Package bridge 管理 andmu-bridge 子进程的生命周期与配置。
package bridge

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
	"regexp"
	"sync"
	"time"

	"rg/internal/config"
	"rg/internal/crypto"
	"rg/internal/store"
)

// StreamConfig 描述一路要采集的和目摄像头。
type StreamConfig struct {
	Name     string `json:"name"`
	MAC      string `json:"mac"`
	CamID    string `json:"cam_id,omitempty"`
	Account  string `json:"account,omitempty"`
	Password string `json:"password,omitempty"`
}

// Config 写入 andmu-bridge 的 JSON 配置。
type Config struct {
	Listen      string         `json:"listen"`
	DebugPort   int            `json:"debug_port"`
	UserDataDir string         `json:"user_data_dir"`
	EdgeBin     string         `json:"edge_bin,omitempty"`
	HlsDir      string         `json:"hls_dir"`
	MaxStreams  int            `json:"max_streams"`
	Headless    bool           `json:"headless,omitempty"`
	Account     string         `json:"account,omitempty"`
	Password    string         `json:"password,omitempty"`
	Streams     []StreamConfig `json:"streams"`
}

// Supervisor 启动/停止 Node 桥接进程。
type Supervisor struct {
	mu         sync.Mutex
	nodeBin    string
	scriptPath string
	configPath string
	apiURL     string
	port       int
	cmd        *exec.Cmd
	stopping   bool
	onLog      func(string)
}

func New(nodeBin, scriptPath, configPath string, port int, onLog func(string)) *Supervisor {
	return &Supervisor{
		nodeBin: nodeBin, scriptPath: scriptPath, configPath: configPath,
		apiURL: fmt.Sprintf("http://127.0.0.1:%d", port), port: port, onLog: onLog,
	}
}

func (s *Supervisor) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd != nil && s.cmd.Process != nil {
		return nil
	}
	if _, err := os.Stat(s.scriptPath); err != nil {
		return fmt.Errorf("andmu-bridge 脚本不存在: %s", s.scriptPath)
	}
	// 端口被残留进程占着时，新进程会立刻退出且只留一句 exit status，用户看不懂
	if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", s.port)); err != nil {
		return fmt.Errorf("端口 %d 已被占用（可能有残留的 andmu-bridge/node 进程），请结束该进程后重试", s.port)
	} else {
		_ = ln.Close()
	}
	cmd := exec.Command(s.nodeBin, s.scriptPath, "--config="+s.configPath)
	// 子进程输出同时落到 <数据目录>/andmu-bridge.log，出问题时不用翻控制台
	var sink io.Writer = logWriter{s.onLog}
	if f, err := os.OpenFile(filepath.Join(filepath.Dir(s.configPath), "andmu-bridge.log"),
		os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		sink = io.MultiWriter(sink, f) // 文件随进程生命周期保持打开，不能 defer 关闭
	}
	cmd.Stdout = sink
	cmd.Stderr = sink
	setNoWindow(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	s.cmd = cmd
	s.stopping = false
	// 加入 Job Object：rg 被强杀时 Windows 会连带结束插件，不留孤儿进程占着端口
	assignToJob(cmd)
	s.logf("andmu-bridge 子进程已拉起 pid=%d", cmd.Process.Pid)
	go func() {
		err := cmd.Wait()
		s.mu.Lock()
		stopping := s.stopping
		s.cmd = nil
		s.mu.Unlock()
		if err != nil && !stopping {
			s.logf("andmu-bridge 进程退出: %v（端口 %d 被占用或浏览器 profile 被锁时会这样，详见 andmu-bridge.log）", err, s.port)
		}
	}()
	return nil
}

func (s *Supervisor) Stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopping = true
	if s.cmd == nil || s.cmd.Process == nil {
		return nil
	}
	err := terminateProcess(s.cmd)
	s.cmd = nil
	return err
}

// WaitPortFree 等待监听端口真正释放。旧进程刚被 kill 时端口可能仍被占用，
// 立刻拉起新进程会 bind 失败并瞬间退出，日志里只剩一句 "exit status"。
func (s *Supervisor) WaitPortFree(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", s.port))
		if err == nil {
			_ = ln.Close()
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func (s *Supervisor) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cmd != nil && s.cmd.Process != nil
}

// Health 查询 bridge 健康状态。
func (s *Supervisor) Health() (map[string]any, error) {
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(s.apiURL + "/health")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("解析 bridge 响应失败: %w", err)
	}
	return out, nil
}

// GetJSON 通用 GET 代理。
func (s *Supervisor) GetJSON(path string) ([]byte, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(s.apiURL + path)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// PostJSON 通用 POST 代理（默认 20s 超时）。
func (s *Supervisor) PostJSON(path string, body any) ([]byte, error) {
	return s.PostJSONTimeout(path, body, 20*time.Second)
}

// PostJSONTimeout 带自定义超时的 POST 代理。和目登录要拉起浏览器并等页面就绪，
// 默认 20s 不够，调用方需按场景放宽。
func (s *Supervisor) PostJSONTimeout(path string, body any, timeout time.Duration) ([]byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Post(s.apiURL+path, "application/json", bytesReader(b))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		// bridge 的报错是 {"error":"..."}，取出来直接给用户看
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(out, &e) == nil && e.Error != "" {
			return nil, fmt.Errorf("%s", e.Error)
		}
		return nil, fmt.Errorf("bridge %s 返回 %d: %s", path, resp.StatusCode, string(out))
	}
	return out, nil
}

func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }

func (s *Supervisor) logf(format string, args ...any) {
	if s.onLog != nil {
		s.onLog(fmt.Sprintf(format, args...))
	}
}

type logWriter struct{ fn func(string) }

func (w logWriter) Write(p []byte) (int, error) {
	if w.fn != nil {
		w.fn(fmt.Sprintf("andmu-bridge: %s", string(p)))
	}
	return len(p), nil
}

var safeNameRE = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// SafeKey 生成 HLS 目录安全名。
// 规则必须与插件侧 lib/hls.js 的 safeKey 完全一致（含 80 字符截断），
// 否则 rg 拼出来的 /hls/<key>/index.m3u8 会指向不存在的目录，播放器拿到 404。
func SafeKey(s string) string {
	out := safeNameRE.ReplaceAllString(s, "_")
	if len(out) > 80 {
		out = out[:80]
	}
	return out
}

// BuildConfig 从 RG 数据库构建 bridge 配置：一个账号下的所有 cmcc-v1 流都会被包含。
func BuildConfig(cfg *config.Config, st *store.Store, km *crypto.Manager) (Config, error) {
	out := Config{
		Listen:      fmt.Sprintf("127.0.0.1:%d", cfg.AndmuBridgePort),
		DebugPort:   9223,
		UserDataDir: cfg.AndmuBridgeProfile,
		EdgeBin:     ResolveBrowser(cfg.AndmuBridgeEdgeBin),
		HlsDir:      filepath.Join(cfg.DataDir, "hls"),
		MaxStreams:  cfg.AndmuBridgeMaxStreams,
		Headless:    cfg.AndmuBridgeHeadless,
	}
	if out.UserDataDir == "" {
		out.UserDataDir = DefaultProfile(cfg.DataDir)
	}
	if out.MaxStreams <= 0 {
		out.MaxStreams = 8
	}
	streams, err := st.ListStreams()
	if err != nil {
		return out, err
	}
	creds, err := st.ListCredentials()
	if err != nil {
		return out, err
	}
	fields := map[int64]map[string]string{}
	for _, c := range creds {
		plain, err := km.Decrypt(c.EncryptedValue, c.IV, c.KeyVersion)
		if err != nil {
			continue
		}
		if fields[c.StreamID] == nil {
			fields[c.StreamID] = map[string]string{}
		}
		fields[c.StreamID][c.FieldKey] = plain
	}
	for _, s := range streams {
		if s.PluginType != "cmcc-v1" || !s.Enabled {
			continue
		}
		f := fields[s.ID]
		sc := StreamConfig{
			Name: s.Name, MAC: f["mac"], CamID: f["cam_id"],
			Account: f["account"], Password: f["password"],
		}
		if sc.MAC == "" {
			sc.MAC = SafeKey(s.Name)
		}
		out.Streams = append(out.Streams, sc)
		if out.Account == "" {
			out.Account = sc.Account
			out.Password = sc.Password
		}
	}
	return out, nil
}

// WriteConfig 原子写入 bridge 配置。
func WriteConfig(path string, cfg Config) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// DefaultProfile 返回浏览器配置目录。
func DefaultProfile(dataDir string) string {
	return filepath.Join(dataDir, "edge-bridge-profile")
}
