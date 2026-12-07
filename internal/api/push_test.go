package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"rg/internal/config"
	"rg/internal/crypto"
	"rg/internal/go2rtc"
	"rg/internal/model"
	"rg/internal/store"
)

// 推流地址必须是 go2rtc 有 consumer 实现的协议，否则会静默失败。
func TestNormalizePushURL(t *testing.T) {
	ok := []string{
		"rtmp://push.example.com/live/key",
		"rtmps://push.example.com/live/key",
		"rtsp://10.0.0.2:8554/cam1",
		"  rtmp://a.b/c/d  ",
	}
	for _, in := range ok {
		if _, err := normalizePushURL(in); err != nil {
			t.Errorf("%q 应通过校验: %v", in, err)
		}
	}
	bad := []string{
		"",
		"push.example.com/live/key",
		"http://push.example.com/live/key",
		"srt://push.example.com:9000",
		"rtmp://",
	}
	for _, in := range bad {
		if _, err := normalizePushURL(in); err == nil {
			t.Errorf("%q 应被拒绝", in)
		}
	}
}

// 推流目标的增删启停走完整 HTTP 链路（pushMgr 未注入时只落库，不实际推流）。
func TestPushTargetAPI(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "rg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.Default()
	cfg.DataDir = dir
	srv := New(cfg, st, crypto.New(dir), go2rtc.New("http://127.0.0.1:1"),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	h := srv.Handler()

	login := httptest.NewRequest(http.MethodPost, "/api/login",
		strings.NewReader(`{"username":"admin","password":"testpass123"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, login)
	var lr struct{ Token string }
	if err := json.Unmarshal(rec.Body.Bytes(), &lr); err != nil || lr.Token == "" {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	do := func(method, path, body string) *httptest.ResponseRecorder {
		var r *http.Request
		if body == "" {
			r = httptest.NewRequest(method, path, nil)
		} else {
			r = httptest.NewRequest(method, path, strings.NewReader(body))
		}
		r.Header.Set("X-RG-Token", lr.Token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	if err := st.CreateStream(&model.Stream{Name: "cam1", PluginType: "cmcc-v1", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	// 非法协议要 400
	if w := do(http.MethodPost, "/api/streams/cam1/push", `{"url":"http://x/y"}`); w.Code != 400 {
		t.Fatalf("非法协议应 400，实际 %d %s", w.Code, w.Body.String())
	}
	// 不存在的流要 404
	if w := do(http.MethodPost, "/api/streams/nope/push", `{"url":"rtmp://a/b/c"}`); w.Code != 404 {
		t.Fatalf("不存在的流应 404，实际 %d", w.Code)
	}

	w := do(http.MethodPost, "/api/streams/cam1/push", `{"url":"rtmp://push.example.com/live/key"}`)
	if w.Code != 201 {
		t.Fatalf("新增推流目标: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		ID    int64  `json:"id"`
		State string `json:"state"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID == 0 {
		t.Fatalf("返回体异常: %s", w.Body.String())
	}

	// 重复地址冲突
	if w := do(http.MethodPost, "/api/streams/cam1/push", `{"url":"rtmp://push.example.com/live/key"}`); w.Code != 409 {
		t.Fatalf("重复地址应 409，实际 %d %s", w.Code, w.Body.String())
	}

	// 列表
	w = do(http.MethodGet, "/api/streams/cam1/push", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "push.example.com") {
		t.Fatalf("列表异常: %d %s", w.Code, w.Body.String())
	}

	// 停用
	path := "/api/push/" + strconv.FormatInt(created.ID, 10)
	if w := do(http.MethodPut, path, `{"enabled":false}`); w.Code != 200 {
		t.Fatalf("停用失败: %d %s", w.Code, w.Body.String())
	}
	if t2, _ := st.GetPushTarget(created.ID); t2.Enabled {
		t.Fatal("停用未落库")
	}

	// 删除
	if w := do(http.MethodDelete, path, ""); w.Code != 200 {
		t.Fatalf("删除失败: %d %s", w.Code, w.Body.String())
	}
	if list, _ := st.ListPushTargets("cam1"); len(list) != 0 {
		t.Fatalf("删除后仍有 %d 条", len(list))
	}
}
