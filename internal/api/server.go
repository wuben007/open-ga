// Package api 实现 RG 管理面 HTTP API 与内嵌前端。
package api

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"rg/internal/backup"
	"rg/internal/bridge"
	"rg/internal/config"
	"rg/internal/crypto"
	"rg/internal/go2rtc"
	"rg/internal/model"
	"rg/internal/push"
	"rg/internal/store"
)

// Version 由 main 在启动时注入，用于健康检查展示。
var Version = "dev"

// Server 管理面 HTTP 服务。
type Server struct {
	cfg          *config.Config
	store        *store.Store
	km           *crypto.Manager
	bridgeStatus func() map[string]any
	backups      *backup.Service
	client       *go2rtc.Client
	bridge       *bridge.Supervisor
	pushMgr      *push.Manager
	logger       *slog.Logger
	sessions     map[string]time.Time // token -> 过期时间
	sessMu       sync.Mutex

	// 由 main 注入，用于在新增 cmcc-v1 流后重建并重启 bridge
	rebuildBridge func() error
}

func New(cfg *config.Config, s *store.Store, km *crypto.Manager, c *go2rtc.Client, logger *slog.Logger) *Server {
	return &Server{
		cfg: cfg, store: s, km: km, backups: backup.New(s, km), client: c,
		logger: logger, sessions: map[string]time.Time{},
	}
}

// SetBridge 注入 andmu-bridge 管理器。
func (s *Server) SetBridge(bs *bridge.Supervisor, rebuild func() error) {
	s.bridge = bs
	s.rebuildBridge = rebuild
}

// SetBridgeStatus 注入插件巡检状态（重启次数、上次错误等），用于 /api/andmu/status。
func (s *Server) SetBridgeStatus(fn func() map[string]any) { s.bridgeStatus = fn }

// SetPush 注入推流管理器，用于界面上的推流目标增删启停。
func (s *Server) SetPush(m *push.Manager) { s.pushMgr = m }

// Handler 返回根 handler。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	// 管理面 API
	mux.HandleFunc("POST /api/login", s.handleLogin)
	mux.HandleFunc("GET /api/streams", s.handleListStreams)
	mux.HandleFunc("POST /api/streams", s.handleCreateStream)
	mux.HandleFunc("PUT /api/streams/{name}", s.handleUpdateStream)
	mux.HandleFunc("DELETE /api/streams/{name}", s.handleDeleteStream)
	mux.HandleFunc("POST /api/streams/{name}/test", s.handleTestStream)
	// 推流到外部平台（RTMP/RTMPS/RTSP）
	mux.HandleFunc("GET /api/streams/{name}/push", s.handleListPush)
	mux.HandleFunc("POST /api/streams/{name}/push", s.handleCreatePush)
	mux.HandleFunc("PUT /api/push/{id}", s.handleUpdatePush)
	mux.HandleFunc("DELETE /api/push/{id}", s.handleDeletePush)
	mux.HandleFunc("GET /api/plugins", s.handlePlugins)
	mux.HandleFunc("GET /api/andmu/status", s.handleAndmuStatus)
	mux.HandleFunc("GET /api/andmu/devices", s.handleAndmuDevices)
	mux.HandleFunc("POST /api/andmu/import", s.handleAndmuImport)
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/events", s.handleEvents)
	mux.HandleFunc("GET /api/logs", s.handleLogs)
	mux.HandleFunc("GET /api/settings", s.handleGetSettings)
	mux.HandleFunc("PUT /api/settings", s.handlePutSettings)
	// 导入导出
	mux.HandleFunc("GET /api/backup/export", s.handleExport)
	mux.HandleFunc("POST /api/backup/import", s.handleImport)
	mux.HandleFunc("POST /api/backup/preview", s.handlePreview)
	mux.HandleFunc("GET /api/backup/files", s.handleListBackups)
	// 密钥管理
	mux.HandleFunc("GET /api/key/status", s.handleKeyStatus)
	mux.HandleFunc("POST /api/key/init", s.handleKeyInit)
	mux.HandleFunc("POST /api/key/unlock", s.handleKeyUnlock)
	mux.HandleFunc("POST /api/key/rotate", s.handleKeyRotate)
	// SP 接口
	mux.HandleFunc("GET /api/streams/{name}/credentials", s.handleSPCredentials)
	// 前端静态资源
	mux.HandleFunc("/", s.handleStatic)

	return withCORS(s.withAuth(mux))
}

// ---- 鉴权中间件 ----

func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		// 白名单：登录、健康检查、前端静态资源
		if path == "/api/login" || path == "/api/health" || !strings.HasPrefix(path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		token := r.Header.Get("X-RG-Token")
		if token == "" {
			token = r.URL.Query().Get("token")
		}
		// 必须是登录时下发的会话 token，且未过期。早先只校验长度，
		// 导致任意 16 位字符串都能读走解密后的摄像头密码。
		if !s.validSession(token) {
			writeError(w, http.StatusUnauthorized, "未登录")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// validSession 校验 token 是否为有效会话，顺手清掉过期项。
func (s *Server) validSession(token string) bool {
	if token == "" {
		return false
	}
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	exp, ok := s.sessions[token]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(s.sessions, token)
		return false
	}
	return true
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-RG-Token")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---- 辅助 ----

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func decodeJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	return dec.Decode(v)
}

// ---- 登录 / 密钥 ----

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// 首次启动：若数据库中无用户，允许用任意用户名+密码创建管理员
	users, _ := s.store.ListUsers()
	if len(users) == 0 {
		if len(req.Password) < 8 {
			writeError(w, http.StatusBadRequest, "初始密码至少 8 位")
			return
		}
		hash := hashPassword(req.Password)
		if err := s.store.UpsertUser(model.User{Username: req.Username, PasswordHash: hash, Role: "admin"}); err != nil {
			writeError(w, 500, err.Error())
			return
		}
	} else {
		u, err := s.store.GetUser(req.Username)
		if err != nil || hashPassword(req.Password) != u.PasswordHash {
			writeError(w, http.StatusUnauthorized, "用户名或密码错误")
			return
		}
	}
	// 生成会话 token
	b := make([]byte, 24)
	rand.Read(b)
	token := hex.EncodeToString(b)
	s.sessMu.Lock()
	s.sessions[token] = time.Now().Add(24 * time.Hour)
	s.sessMu.Unlock()
	writeJSON(w, 200, map[string]any{"token": token, "username": req.Username})
}

func hashPassword(p string) string {
	h := sha256.Sum256([]byte("rg-admin:" + p))
	return hex.EncodeToString(h[:])
}

func (s *Server) handleKeyStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"initialized": s.km.IsInitialized(),
		"locked":      s.km.Locked(),
	})
}

func (s *Server) handleKeyInit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Passphrase string `json:"passphrase"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if s.km.IsInitialized() {
		writeError(w, 400, "主密钥已初始化")
		return
	}
	if err := s.km.Init(req.Passphrase); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleKeyUnlock(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Passphrase string `json:"passphrase"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if err := s.km.Unlock(req.Passphrase); err != nil {
		writeError(w, 401, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleKeyRotate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		NewPassphrase string `json:"new_passphrase"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if s.km.Locked() {
		writeError(w, 423, "请先解锁")
		return
	}
	// 收集所有凭据明文
	creds, err := s.store.ListCredentials()
	if err != nil {
		writeError(w, 500, err.Error())
		return
	}
	type plain struct {
		id  int64
		val string
	}
	plains := []plain{}
	for _, c := range creds {
		v, err := s.km.Decrypt(c.EncryptedValue, c.IV, c.KeyVersion)
		if err != nil {
			writeError(w, 500, "轮转前解密失败: "+err.Error())
			return
		}
		plains = append(plains, plain{id: c.ID, val: v})
	}
	version, err := s.km.Rotate(req.NewPassphrase)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	// 重新加密并写回（在一个事务中）
	err = s.store.ExecTx(func(tx *sql.Tx) error {
		for _, p := range plains {
			ct, iv, ver, err := s.km.Encrypt(p.val)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE credentials SET encrypted_value=?,iv=?,key_version=? WHERE id=?`, ct, iv, ver, p.id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		writeError(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "key_version": version})
}

// ---- Streams ----

func (s *Server) handleListStreams(w http.ResponseWriter, r *http.Request) {
	streams, err := s.store.ListStreams()
	if err != nil {
		writeError(w, 500, err.Error())
		return
	}
	statuses := map[string]model.StreamStatus{}
	if s.client != nil {
		if ss, err := s.client.Streams(); err == nil {
			for name, info := range ss {
				st := model.StreamStatus{Name: name, UpdatedAt: time.Now().UTC()}
				if len(info.Producers) > 0 {
					p := info.Producers[0]
					st.BytesRecv = p.BytesRecv
					st.Codec = p.Codec
					st.ProducerState = p.State
					st.LastError = p.Error
					st.Online = true
				}
				st.Consumers = len(info.Consumers)
				statuses[name] = st
			}
		}
	}
	// 码率取 samples 表最近两个采样点的字节差 / 时间差。
	// 告警引擎每 30s 写一次，界面据此显示 KB/s；此前未赋值，界面恒显示 0 B。
	now := time.Now().UTC()
	for name, st := range statuses {
		samples, err := s.store.ListSamples(name, now.Add(-3*time.Minute))
		if err != nil || len(samples) < 2 {
			continue
		}
		a, b := samples[len(samples)-2], samples[len(samples)-1]
		secs := float64(b.At - a.At) // At 是 Unix 秒
		if secs > 0 && b.BytesRecv >= a.BytesRecv {
			st.Rate = float64(b.BytesRecv-a.BytesRecv) / secs
			statuses[name] = st
		}
	}
	writeJSON(w, 200, map[string]any{"streams": streams, "statuses": statuses, "rtsp": s.rtspInfo()})
}

func (s *Server) handleCreateStream(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name       string            `json:"name"`
		PluginType string            `json:"plugin_type"`
		Fields     map[string]string `json:"fields"`
		Enabled    bool              `json:"enabled"`
		GroupID    string            `json:"group_id"`
		Transcode  bool              `json:"transcode"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if err := store.ValidateName(req.Name); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	// P2P 设备前置校验（FR-2.2）；cmcc-v1 走 andmu-bridge，放行
	if req.PluginType != "cmcc-v1" && isP2PHost(req.Fields) {
		writeJSON(w, 400, map[string]any{
			"error": "该设备不受支持：P2P 云设备在局域网内不开放端口，无法接入 go2rtc。请更换支持 RTSP/ONVIF 的设备，或使用厂商官方 NVR。",
			"code":  "P2P_UNSUPPORTED",
		})
		return
	}
	// 生成源 URL
	source, err := s.buildSource(req.PluginType, req.Fields)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if req.PluginType == "cmcc-v1" {
		mac := req.Fields["mac"]
		if mac == "" {
			writeError(w, 400, "cmcc-v1 插件缺少 mac 字段")
			return
		}
		source = fmt.Sprintf("http://127.0.0.1:%d/hls/%s/index.m3u8",
			s.cfg.AndmuBridgePort, bridge.SafeKey(mac))
	}
	// 先把凭据加密好再落库：否则凭据库锁定时会留下一条没有密码的流，
	// 插件按「有 mac 无账号」的配置去采集，用户只看到一个起不来的摄像头。
	type encField struct {
		key, ct, iv string
		ver         int
	}
	var encs []encField
	for k, v := range req.Fields {
		if k == "url" || k == "cmd" {
			continue
		}
		ct, iv, ver, err := s.km.Encrypt(v)
		if err != nil {
			writeError(w, 423, err.Error())
			return
		}
		encs = append(encs, encField{key: k, ct: ct, iv: iv, ver: ver})
	}
	st := &model.Stream{
		Name: req.Name, PluginType: req.PluginType, SourceTemplate: source,
		Enabled: true, GroupID: req.GroupID, Transcode: req.Transcode,
	}
	if err := s.store.CreateStream(st); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	for _, e := range encs {
		if err := s.store.PutCredential(st.ID, e.key, e.ct, e.iv, e.ver); err != nil {
			_ = s.store.DeleteStream(st.Name)
			writeError(w, 500, err.Error())
			return
		}
	}
	// 注册到 go2rtc
	if s.client != nil {
		if err := s.client.AddStream(st.Name, source); err != nil {
			s.logger.Warn("注册流到 go2rtc 失败", "stream", st.Name, "err", err)
		}
	}
	_ = s.store.AddLog("admin", "create", st.Name, "plugin="+st.PluginType)
	// cmcc-v1 的采集由 andmu-bridge 负责，必须重建配置并重启采集才会真正出流
	if st.PluginType == "cmcc-v1" && s.rebuildBridge != nil {
		if err := s.rebuildBridge(); err != nil {
			s.logger.Warn("重建 andmu-bridge 配置失败", "err", err)
		}
	}
	writeJSON(w, 201, st)
}

func (s *Server) buildSource(plugin string, fields map[string]string) (string, error) {
	plugins, _ := s.store.ListPlugins()
	var tmpl string
	for _, p := range plugins {
		if p.Type == plugin {
			tmpl = p.Template
			break
		}
	}
	if tmpl == "" {
		return "", fmt.Errorf("未知插件类型: %s", plugin)
	}
	out := tmpl
	for k, v := range fields {
		out = strings.ReplaceAll(out, "{"+k+"}", v)
	}
	if strings.Contains(out, "{") {
		return "", fmt.Errorf("缺少必填字段: %s", out)
	}
	return out, nil
}

// isP2PHost 检测已知 P2P 设备特征（FR-2.2）。
func isP2PHost(fields map[string]string) bool {
	v := strings.ToLower(fields["url"] + fields["host"])
	for _, kw := range []string{"andmu", "reservehemu", "closeli", "hejia", "cmcc-v1"} {
		if strings.Contains(v, kw) {
			return true
		}
	}
	return false
}

func (s *Server) handleUpdateStream(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	st, err := s.store.GetStream(name)
	if err != nil {
		writeError(w, 404, "流不存在")
		return
	}
	var req struct {
		Enabled   *bool   `json:"enabled"`
		GroupID   *string `json:"group_id"`
		Transcode *bool   `json:"transcode"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if req.Enabled != nil {
		st.Enabled = *req.Enabled
	}
	if req.GroupID != nil {
		st.GroupID = *req.GroupID
	}
	if req.Transcode != nil {
		st.Transcode = *req.Transcode
	}
	if err := s.store.UpdateStream(st); err != nil {
		writeError(w, 500, err.Error())
		return
	}
	_ = s.store.AddLog("admin", "update", name, "")
	writeJSON(w, 200, st)
}

func (s *Server) handleDeleteStream(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	// 先断推流再删流：否则 go2rtc 里会留一个指向已删流的推流消费者
	if s.pushMgr != nil {
		s.pushMgr.StopStream(name)
	}
	_ = s.store.DeletePushTargetsByStream(name)
	if err := s.store.DeleteStream(name); err != nil {
		writeError(w, 500, err.Error())
		return
	}
	if s.client != nil {
		_ = s.client.DeleteStream(name)
	}
	_ = s.store.AddLog("admin", "delete", name, "")
	// 同步清掉 bridge 配置里的采集项，否则会留下指向已删流的僵尸条目
	if s.rebuildBridge != nil {
		if err := s.rebuildBridge(); err != nil {
			s.logger.Warn("重建 andmu-bridge 配置失败", "err", err)
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleTestStream(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	st, err := s.store.GetStream(name)
	if err != nil {
		writeError(w, 404, "流不存在")
		return
	}
	if s.client == nil {
		writeError(w, 503, "go2rtc 未连接")
		return
	}
	streams, err := s.client.Streams()
	if err != nil {
		writeError(w, 502, "go2rtc 不可用: "+err.Error())
		return
	}
	info, ok := streams[name]
	result := map[string]any{
		"stream": name, "source": st.SourceTemplate,
		"registered": ok, "online": false,
	}
	if ok && len(info.Producers) > 0 {
		p := info.Producers[0]
		result["online"] = true
		result["state"] = p.State
		result["codec"] = p.Codec
		result["bytes_recv"] = p.BytesRecv
		if p.Error != "" {
			result["error"] = p.Error
		}
	}
	writeJSON(w, 200, result)
}

func (s *Server) handlePlugins(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.ListPlugins()
	if err != nil {
		writeError(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"plugins": p})
}

// ---- 和目桥接 ----

func (s *Server) handleAndmuStatus(w http.ResponseWriter, r *http.Request) {
	if s.bridge == nil {
		writeJSON(w, 200, map[string]any{"enabled": false, "running": false})
		return
	}
	h, err := s.bridge.Health()
	if err != nil {
		out := map[string]any{"enabled": true, "running": s.bridge.Running(), "error": err.Error()}
		if s.bridgeStatus != nil {
			for k, v := range s.bridgeStatus() {
				out[k] = v
			}
		}
		writeJSON(w, 200, out)
		return
	}
	h["enabled"] = true
	h["running"] = s.bridge.Running()
	if s.bridgeStatus != nil {
		for k, v := range s.bridgeStatus() {
			h[k] = v
		}
	}
	writeJSON(w, 200, h)
}

func (s *Server) handleAndmuDevices(w http.ResponseWriter, r *http.Request) {
	if s.bridge == nil {
		writeError(w, 503, "andmu-bridge 未启用")
		return
	}
	b, err := s.bridge.GetJSON("/devices")
	if err != nil {
		writeError(w, 502, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	_, _ = w.Write(b)
}

// andmuDevice 是 bridge /devices 与 /discover 返回的统一结构。
type andmuDevice struct {
	CamID  string `json:"camId"`
	MAC    string `json:"mac"`
	Name   string `json:"name"`
	Model  string `json:"model"`
	Online bool   `json:"online"`
	Token  string `json:"token"`
}

// ensureBridge 确保 andmu-bridge 进程与 HTTP 接口就绪。
// 用户可能手动关掉浏览器、Node 进程也可能崩过，这里统一做一次自愈。
func (s *Server) ensureBridge() error {
	if s.bridge == nil {
		return fmt.Errorf("andmu-bridge 未启用，请设置 RG_ANDMU_BRIDGE_ENABLED=1")
	}
	var lastErr error
	// 首次运行 node.exe 可能被杀软扫描导致启动失败，重试两轮即可自愈
	for attempt := 1; attempt <= 3; attempt++ {
		if _, err := s.bridge.Health(); err == nil {
			return nil
		}
		if s.rebuildBridge != nil {
			if err := s.rebuildBridge(); err != nil {
				lastErr = err
				time.Sleep(time.Second)
				continue
			}
		}
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := s.bridge.Health(); err == nil {
				return nil
			}
			time.Sleep(300 * time.Millisecond)
		}
		lastErr = fmt.Errorf("第 %d 次启动未就绪", attempt)
		time.Sleep(time.Second)
	}
	return fmt.Errorf("andmu-bridge 未就绪（%v）：请查看 %s 下的 rg.log，确认 runtime/node.exe 未被安全软件拦截", lastErr, s.cfg.DataDir)
}

// handleAndmuImport 一次导入账号下所有在线摄像头，自动为每台设备创建流。
func (s *Server) handleAndmuImport(w http.ResponseWriter, r *http.Request) {
	// 锁定状态下导入必然在写凭据时失败，先给出明确提示，别让用户白等一次设备发现
	if s.km.Locked() {
		writeError(w, 423, lockMessage(s.km))
		return
	}
	if err := s.ensureBridge(); err != nil {
		writeError(w, 503, err.Error())
		return
	}
	var req struct {
		Account  string `json:"account"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if req.Account == "" || req.Password == "" {
		writeError(w, 400, "请输入和目账号和密码")
		return
	}
	b, err := s.bridge.PostJSONTimeout("/discover", map[string]string{
		"account": req.Account, "password": req.Password,
	}, 150*time.Second)
	if err != nil {
		writeError(w, 502, "发现设备失败: "+err.Error())
		return
	}
	var devices []andmuDevice
	if err := json.Unmarshal(b, &devices); err != nil {
		writeError(w, 502, "解析设备列表失败: "+err.Error())
		return
	}

	created, skipped := 0, 0
	names := []string{}
	for _, d := range devices {
		if !d.Online || d.MAC == "" {
			continue
		}
		name := "andmu_" + strings.ToLower(bridge.SafeKey(d.MAC))
		if _, err := s.store.GetStream(name); err == nil {
			skipped++
			continue
		}
		source := fmt.Sprintf("http://127.0.0.1:%d/hls/%s/index.m3u8",
			s.cfg.AndmuBridgePort, bridge.SafeKey(d.MAC))
		st := &model.Stream{Name: name, PluginType: "cmcc-v1", SourceTemplate: source, Enabled: true}
		if err := s.store.CreateStream(st); err != nil {
			writeError(w, 500, err.Error())
			return
		}
		credOK := true
		for k, v := range map[string]string{
			"account": req.Account, "password": req.Password,
			"mac": strings.ToUpper(d.MAC), "cam_id": d.CamID,
		} {
			ct, iv, ver, err := s.km.Encrypt(v)
			if err != nil {
				credOK = false
				_ = s.store.DeleteStream(name)
				writeError(w, 423, err.Error())
				break
			}
			if err := s.store.PutCredential(st.ID, k, ct, iv, ver); err != nil {
				credOK = false
				_ = s.store.DeleteStream(name)
				writeError(w, 500, err.Error())
				break
			}
		}
		if !credOK {
			return
		}
		if s.client != nil {
			if err := s.client.AddStream(name, source); err != nil {
				s.logger.Warn("注册和目流失败", "stream", name, "err", err)
			}
		}
		created++
		names = append(names, name)
	}
	if s.rebuildBridge != nil {
		if err := s.rebuildBridge(); err != nil {
			s.logger.Warn("重建 andmu-bridge 配置失败", "err", err)
		}
	}
	_ = s.store.AddLog("admin", "andmu-import", "account", fmt.Sprintf("found=%d created=%d skipped=%d", len(devices), created, skipped))
	writeJSON(w, 200, map[string]any{
		"found": len(devices), "created": created, "skipped": skipped, "streams": names,
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	status := "ok"
	go2rtcOK := false
	if s.client != nil && s.client.Ping() == nil {
		go2rtcOK = true
	}
	if !go2rtcOK {
		status = "degraded"
	}
	writeJSON(w, 200, map[string]any{
		"status": status, "go2rtc": go2rtcOK, "version": Version,
		"time": time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	events, err := s.store.ListEvents(limit)
	if err != nil {
		writeError(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"events": events})
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	logs, err := s.store.ListLogs(200)
	if err != nil {
		writeError(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"logs": logs})
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.store.ListSettings()
	if err != nil {
		writeError(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"settings": settings})
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Settings []model.Setting `json:"settings"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	for _, s1 := range req.Settings {
		if err := s.store.SetSetting(s1.Key, s1.Value); err != nil {
			writeError(w, 500, err.Error())
			return
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---- 导入导出 ----

func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	password := r.URL.Query().Get("password")
	opts := backup.DefaultOptions()
	opts.Password = password
	if v := r.URL.Query().Get("include_credentials"); v == "false" {
		opts.IncludeCredentials = false
	}
	if v := r.URL.Query().Get("include_events"); v == "false" {
		opts.IncludeEvents = false
	}
	if v := r.URL.Query().Get("include_logs"); v == "false" {
		opts.IncludeLogs = false
	}
	data, h, err := s.backups.Export(opts)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	// 归档落盘一份，方便用户直接取用
	name := fmt.Sprintf("rg-backup-%s.rgbak", time.Now().Format("20060102-150405"))
	path := filepath.Join(s.cfg.DataDir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		s.logger.Warn("归档落盘失败", "err", err)
	}
	_ = s.store.AddLog("admin", "export", name, fmt.Sprintf("streams=%d", h.StreamCount))

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename=\""+name+"\"")
	w.WriteHeader(200)
	w.Write(data)
}

func (s *Server) handleImport(w http.ResponseWriter, r *http.Request) {
	// multipart 上传
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeError(w, 400, "解析上传失败: "+err.Error())
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		writeError(w, 400, "缺少文件字段: "+err.Error())
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 64<<20))
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	opts := backup.ImportOptions{
		Password:           r.FormValue("password"),
		ConflictPolicy:     backup.ConflictPolicy(r.FormValue("conflict")),
		DryRun:             r.FormValue("dry_run") == "true",
		RestoreCredentials: r.FormValue("restore_credentials") != "false",
	}
	rep, err := s.backups.Import(data, opts)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if !opts.DryRun {
		_ = s.store.AddLog("admin", "import", "archive", fmt.Sprintf("added=%d skipped=%d", rep.StreamsAdded, rep.StreamsSkipped))
	}
	writeJSON(w, 200, rep)
}

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	// 上传文件并只做校验。Query() 返回的是新的 Values 副本，
	// 必须写回 RawQuery，handleImport 的 FormValue 才能读到 dry_run=true。
	q := r.URL.Query()
	q.Set("dry_run", "true")
	r.URL.RawQuery = q.Encode()
	s.handleImport(w, r)
}

func (s *Server) handleListBackups(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(s.cfg.DataDir)
	if err != nil {
		writeError(w, 500, err.Error())
		return
	}
	type item struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
		At   string `json:"at"`
	}
	var files []item
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".rgbak") {
			info, _ := e.Info()
			files = append(files, item{Name: e.Name(), Size: info.Size(), At: info.ModTime().Format(time.RFC3339)})
		}
	}
	writeJSON(w, 200, map[string]any{"files": files})
}

func (s *Server) handleSPCredentials(w http.ResponseWriter, r *http.Request) {
	// SP 接口：返回当前 RTSP 拉流凭据（v1.1 决策：实例级 Basic/Digest）
	v, err := s.store.GetSetting("rtsp_credentials")
	if err != nil {
		writeError(w, 404, "凭据尚未生成")
		return
	}
	writeJSON(w, 200, json.RawMessage(v))
}

// ---- 静态资源 ----

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path == "/" {
		path = "/index.html"
	}
	// 使用 embed.FS（在 main 包注入）
	if staticFS != nil {
		data, err := fsReadFile(staticFS, "dist"+path)
		if err != nil {
			// SPA 回退
			data, err = fsReadFile(staticFS, "dist/index.html")
			if err != nil {
				http.NotFound(w, r)
				return
			}
		}
		w.Header().Set("Content-Type", contentType(path))
		// 前端随 exe 内嵌发布，必须每次校验，否则升级后浏览器会继续跑旧界面
		w.Header().Set("Cache-Control", "no-store, must-revalidate")
		w.Write(data)
		return
	}
	http.NotFound(w, r)
}

var _ = base64.StdEncoding

// lockMessage 根据凭据库状态给出可操作的提示。
func lockMessage(km *crypto.Manager) string {
	if !km.IsInitialized() {
		return crypto.ErrNotInitialized.Error()
	}
	return crypto.ErrLocked.Error()
}
