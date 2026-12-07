// RG 取流网关入口。
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"rg/internal/alert"
	"rg/internal/api"
	"rg/internal/bridge"
	"rg/internal/config"
	"rg/internal/crypto"
	"rg/internal/go2rtc"
	"rg/internal/model"
	"rg/internal/push"
	"rg/internal/store"
	"rg/web"
)

// version 由构建时注入：-X main.version=v0.1.0
var version = "dev"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "-version", "--version", "version":
			fmt.Println("rg " + version)
			return
		}
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)
	logger.Info("RG 取流网关", "version", version)
	api.Version = version

	// 配置来源：RG_CONFIG 指定 > 数据目录下的 config.json。首次启动会自动生成一份，
	// 用户直接改文件即可，不必再记环境变量（环境变量仍然优先生效）。
	cfgPath := os.Getenv("RG_CONFIG")
	explicit := cfgPath != ""
	if !explicit {
		cfgPath = config.DefaultPath(config.DefaultDataDir())
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		logger.Error("加载配置失败", "err", err)
		os.Exit(1)
	}
	if !explicit {
		if _, statErr := os.Stat(cfgPath); os.IsNotExist(statErr) {
			if err := cfg.Save(cfgPath); err != nil {
				logger.Warn("生成配置文件失败", "path", cfgPath, "err", err)
			} else {
				logger.Info("已生成配置文件，可直接编辑后重启生效", "path", cfgPath)
			}
		}
	}
	logger.Info("RG 启动", "listen", cfg.Listen, "data_dir", cfg.DataDir, "config", cfgPath)

	// 控制台 + 文件双写：用户报障时可直接取 <data_dir>/rg.log，不必靠肉眼抄窗口
	logPath := filepath.Join(cfg.DataDir, "rg.log")
	if lf := openLogFile(logPath); lf != nil {
		defer lf.Close()
		logger = slog.New(slog.NewTextHandler(io.MultiWriter(os.Stdout, lf), &slog.HandlerOptions{Level: slog.LevelInfo}))
		slog.SetDefault(logger)
		logger.Info("日志文件", "path", logPath)
	}

	// 数据库
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		logger.Error("打开数据库失败", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	// 凭据管理器
	km := crypto.New(cfg.DataDir)
	// 重启后凭据库会处于锁定状态：优先用环境变量，其次用本机包装密钥自动解锁。
	if km.Locked() && km.IsInitialized() {
		switch {
		case os.Getenv("RG_MASTER_PASSPHRASE") != "":
			if err := km.Unlock(os.Getenv("RG_MASTER_PASSPHRASE")); err != nil {
				logger.Warn("RG_MASTER_PASSPHRASE 解锁失败", "err", err)
			} else {
				logger.Info("凭据库已通过 RG_MASTER_PASSPHRASE 解锁")
			}
		case km.AutoUnlock():
			logger.Info("凭据库已自动解锁")
		default:
			logger.Warn("凭据库已锁定，请在 Web 界面输入主密码解锁")
		}
	}

	// go2rtc 配置与进程
	g2cCfgPath := filepath.Join(cfg.DataDir, "go2rtc.yaml")
	user, pass, err := ensureRTSPCredentials(st)
	if err != nil {
		logger.Error("生成 RTSP 凭据失败", "err", err)
		os.Exit(1)
	}
	if err := go2rtc.WriteConfig(g2cCfgPath, user, pass, cfg.RTSPPort, cfg.RTSPBind); err != nil {
		logger.Error("写入 go2rtc 配置失败", "err", err)
		os.Exit(1)
	}
	// 将凭据暴露给 SP API
	credJSON, _ := json.Marshal(map[string]any{
		"username": user, "password": pass,
		"url_pattern": fmt.Sprintf("rtsp://<RG>:%d/{stream_name}", cfg.RTSPPort),
		// 带凭据的完整模板，VLC/ffplay 直接可用（非本机访问必须带账号密码）
		"url_pattern_auth": fmt.Sprintf("rtsp://%s:%s@<RG>:%d/{stream_name}", user, pass, cfg.RTSPPort),
	})
	_ = st.SetSetting("rtsp_credentials", string(credJSON))

	if cfg.RTSPLoopbackOnly() {
		logger.Warn("RTSP 只监听本机，其他设备/手机无法拉流；需要局域网订阅请把 config.json 的 rtsp_bind 改为 0.0.0.0 后重启",
			"rtsp_bind", cfg.RTSPBind, "port", cfg.RTSPPort)
	} else {
		logger.Info("RTSP 已对外开放（非本机访问需带账号密码）",
			"rtsp_bind", cfg.RTSPBind, "port", cfg.RTSPPort, "user", user)
	}

	// go2rtc 已编译进本程序，在进程内直接启动，无需外部二进制。
	if err := go2rtc.StartEmbedded(g2cCfgPath, cfg.RTSPPort, cfg.RTSPBind); err != nil {
		logger.Error("内嵌 go2rtc 启动失败", "err", err)
		os.Exit(1)
	}
	client := go2rtc.NewEmbedded()
	logger.Info("go2rtc 已内嵌启动", "version", go2rtc.EmbeddedVersion)

	// andmu-bridge：把和目 P2P 摄像头转成 HLS 供 go2rtc 读取。
	// 只有配置了和目账号才启动，另有 30 秒巡检负责把挂掉的插件重新拉起。
	bridgeConfigPath := filepath.Join(cfg.DataDir, "andmu-bridge.json")
	var bridgeMgr *bridge.Manager
	if cfg.AndmuBridgeEnabled {
		mgr, err := bridge.NewManager(cfg, st, km, bridgeConfigPath, logger)
		if err != nil {
			logger.Warn("andmu-bridge 未就绪", "err", err)
		} else {
			bridgeMgr = mgr
			if mgr.AccountConfigured() {
				if err := mgr.Ensure(); err != nil {
					logger.Warn("andmu-bridge 启动失败", "err", err)
				} else {
					logger.Info("andmu-bridge 已启动", "port", cfg.AndmuBridgePort)
				}
			} else {
				logger.Info("尚未配置和目账号，插件按需启动（导入设备时自动拉起）")
			}
			watchCtx, stopWatch := context.WithCancel(context.Background())
			defer stopWatch()
			go mgr.Watch(watchCtx, time.Duration(cfg.AndmuBridgeWatchSeconds)*time.Second)
			defer mgr.Stop()
		}
	}

	// 从数据库恢复流到 go2rtc
	if streams, err := st.ListStreams(); err == nil {
		for _, s := range streams {
			if s.Enabled && s.SourceTemplate != "" {
				if err := client.AddStream(s.Name, bridge.NormalizeSource(s.SourceTemplate)); err != nil {
					logger.Warn("恢复流失败", "stream", s.Name, "err", err)
				}
			}
		}
	}

	// 告警引擎
	var notifiers []alert.Notifier
	if smtpJSON, err := st.GetSetting("smtp"); err == nil {
		var sc alert.SMTPConfig
		if json.Unmarshal([]byte(smtpJSON), &sc) == nil && sc.Host != "" {
			notifiers = append(notifiers, alert.NewMailer(sc))
		}
	}
	if hook, err := st.GetSetting("webhook_url"); err == nil && hook != "" {
		var url string
		json.Unmarshal([]byte(hook), &url)
		if url != "" {
			notifiers = append(notifiers, &alert.WebhookNotifier{URL: url})
		}
	}
	engine := alert.New(st, client, &alert.MultiNotifier{Notifiers: notifiers}, logger,
		time.Duration(cfg.SampleEvery)*time.Second, cfg.AlwaysOn)
	engine.Start()
	defer engine.Stop()

	// HTTP 服务
	api.SetStaticFS(web.FS)
	apiServer := api.New(cfg, st, km, client, logger)
	// 推流目标要在流注册进 go2rtc 之后再恢复，否则首轮会因「流不存在」空转
	pushMgr := push.New(st, logger)
	pushMgr.Start()
	defer pushMgr.Close()
	apiServer.SetPush(pushMgr)
	if bridgeMgr != nil {
		apiServer.SetBridge(bridgeMgr.Supervisor(), bridgeMgr.Ensure)
		apiServer.SetBridgeStatus(bridgeMgr.Status)
	}
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           apiServer.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("管理面已就绪", "url", "http://"+cfg.Listen)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	// 优雅退出
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	select {
	case sig := <-sigCh:
		logger.Info("收到信号，正在退出", "signal", sig)
	case err := <-errCh:
		logger.Error("HTTP 服务错误", "err", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

func ensureRTSPCredentials(st *store.Store) (string, string, error) {
	if v, err := st.GetSetting("rtsp_credentials"); err == nil {
		var existing struct{ Username, Password string }
		if json.Unmarshal([]byte(v), &existing) == nil && existing.Username != "" {
			return existing.Username, existing.Password, nil
		}
	}
	u, p, err := go2rtc.GenerateCredential()
	if err != nil {
		return "", "", err
	}
	_ = u
	_ = p
	// 用可读前缀 + 随机串
	buf := make([]byte, 12)
	rand.Read(buf)
	user := "sp_" + hex.EncodeToString(buf[:6])
	buf = make([]byte, 24)
	rand.Read(buf)
	pass := hex.EncodeToString(buf)
	_ = model.Stream{} // 保持 model 引用
	return user, pass, nil
}

// openLogFile 打开日志文件，超过 8MB 时滚动一份 rg.log.1。
func openLogFile(path string) *logFile {
	if fi, err := os.Stat(path); err == nil && fi.Size() > 8<<20 {
		_ = os.Remove(path + ".1")
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil
	}
	return &logFile{f: f}
}

type logFile struct{ f *os.File }

func (l *logFile) Write(p []byte) (int, error) { return l.f.Write(p) }
func (l *logFile) Close() error                { return l.f.Close() }
