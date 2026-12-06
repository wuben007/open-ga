package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"rg/internal/config"
	"rg/internal/crypto"
	"rg/internal/go2rtc"
	"rg/internal/store"
)

// newTestServer 起一个内存里的 API 服务，返回 handler 与登录辅助函数。
func newTestServer(t *testing.T) (http.Handler, *crypto.Manager, func(*http.Request)) {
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
	srv := New(cfg, st, km, go2rtc.New("http://127.0.0.1:1"),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	h := srv.Handler()

	loginReq := httptest.NewRequest(http.MethodPost, "/api/login",
		strings.NewReader(`{"username":"admin","password":"testpass123"}`))
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var lr struct{ Token string }
	if err := json.Unmarshal(loginRec.Body.Bytes(), &lr); err != nil || lr.Token == "" {
		t.Fatalf("login token: %v %s", err, loginRec.Body.String())
	}
	return h, km, func(r *http.Request) { r.Header.Set("X-RG-Token", lr.Token) }
}

func keyStatus(t *testing.T, h http.Handler, auth func(*http.Request)) (initialized, locked bool) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/key/status", nil)
	auth(req)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("key/status: %d %s", rec.Code, rec.Body.String())
	}
	var ks struct {
		Initialized bool `json:"initialized"`
		Locked      bool `json:"locked"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ks); err != nil {
		t.Fatal(err)
	}
	return ks.Initialized, ks.Locked
}

// 前端靠这两个字段区分「首次设置」与「重启后解锁」，不能退化。
func TestKeyStatusDistinguishesInitAndLocked(t *testing.T) {
	h, km, auth := newTestServer(t)

	initialized, locked := keyStatus(t, h, auth)
	if initialized || !locked {
		t.Fatalf("全新数据目录应未初始化且锁定，实际 initialized=%v locked=%v", initialized, locked)
	}

	initReq := httptest.NewRequest(http.MethodPost, "/api/key/init",
		strings.NewReader(`{"passphrase":"master-1234"}`))
	auth(initReq)
	initRec := httptest.NewRecorder()
	h.ServeHTTP(initRec, initReq)
	if initRec.Code != http.StatusOK {
		t.Fatalf("key/init: %d %s", initRec.Code, initRec.Body.String())
	}

	initialized, locked = keyStatus(t, h, auth)
	if !initialized || locked {
		t.Fatalf("设置主密码后应已初始化且解锁，实际 initialized=%v locked=%v", initialized, locked)
	}
	_ = km
}

// 锁定状态下导入必须立刻返回 423 和可操作提示，而不是先花 150 秒发现设备再失败。
func TestAndmuImportFailsFastWhenLocked(t *testing.T) {
	h, _, auth := newTestServer(t)

	req := httptest.NewRequest(http.MethodPost, "/api/andmu/import",
		strings.NewReader(`{"account":"13800000000","password":"secret123"}`))
	auth(req)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusLocked {
		t.Fatalf("锁定状态导入应返回 423，实际 %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "凭据库未解锁: 凭据库") {
		t.Fatalf("错误信息重复前缀: %s", body)
	}
	if !strings.Contains(body, "主密码") {
		t.Fatalf("错误信息未提示主密码: %s", body)
	}
}

// 前端随 exe 内嵌发布，静态资源必须禁用缓存，否则升级后仍会跑旧界面。
func TestStaticAssetsNotCached(t *testing.T) {
	SetStaticFS(fstest.MapFS{
		"dist/index.html": &fstest.MapFile{Data: []byte("<html>rg</html>")},
	})
	t.Cleanup(func() { SetStaticFS(nil) })

	s := &Server{}
	rec := httptest.NewRecorder()
	s.handleStatic(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("static: %d", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("静态资源应带 no-store，实际 %q", cc)
	}
}

// 未登录时任何伪造 token 都不能读接口：这些接口能拿到解密后的摄像头密码。
func TestAuthRejectsForgedToken(t *testing.T) {
	h, _, auth := newTestServer(t)

	for _, tok := range []string{"", "1234567890123456", "aaaaaaaaaaaaaaaaaaaaaaaa"} {
		req := httptest.NewRequest(http.MethodGet, "/api/streams", nil)
		if tok != "" {
			req.Header.Set("X-RG-Token", tok)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("token=%q 应被拒绝，实际 %d %s", tok, rec.Code, rec.Body.String())
		}
	}

	// 合法会话仍然可用
	req := httptest.NewRequest(http.MethodGet, "/api/streams", nil)
	auth(req)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("合法 token 应通过，实际 %d %s", rec.Code, rec.Body.String())
	}
}

// 凭据库锁定时创建带凭据的流必须失败，且不能留下一条没有密码的半成品记录。
func TestCreateStreamDoesNotLeaveHalfWrittenRow(t *testing.T) {
	h, _, auth := newTestServer(t)

	req := httptest.NewRequest(http.MethodPost, "/api/streams", strings.NewReader(
		`{"name":"cam-x","plugin_type":"cmcc-v1","enabled":true,"fields":{"mac":"AA:BB:CC:DD:EE:02","account":"1","password":"2"}}`))
	auth(req)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusLocked {
		t.Fatalf("锁定状态建流应返回 423，实际 %d %s", rec.Code, rec.Body.String())
	}

	listReq := httptest.NewRequest(http.MethodGet, "/api/streams", nil)
	auth(listReq)
	listRec := httptest.NewRecorder()
	h.ServeHTTP(listRec, listReq)
	if strings.Contains(listRec.Body.String(), "cam-x") {
		t.Fatalf("建流失败后不应残留记录: %s", listRec.Body.String())
	}
}
