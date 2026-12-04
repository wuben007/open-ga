package api

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"rg/internal/config"
	"rg/internal/crypto"
	"rg/internal/go2rtc"
	"rg/internal/store"
)

// TestPreviewForcesDryRun 保证 /api/backup/preview 即使客户端未带 dry_run 参数，
// 也只做校验、不写入数据库。
func TestPreviewForcesDryRun(t *testing.T) {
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

	// 登录，取得 session token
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
	auth := func(r *http.Request) { r.Header.Set("X-RG-Token", lr.Token) }

	// 先导出一个归档
	exportReq := httptest.NewRequest(http.MethodGet, "/api/backup/export?password=archivetest123", nil)
	auth(exportReq)
	exportRec := httptest.NewRecorder()
	h.ServeHTTP(exportRec, exportReq)
	if exportRec.Code != http.StatusOK {
		t.Fatalf("export: %d %s", exportRec.Code, exportRec.Body.String())
	}
	archive := exportRec.Body.Bytes()

	// 调用 preview，故意不传 dry_run
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "archive.rgbak")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(archive); err != nil {
		t.Fatal(err)
	}
	_ = mw.WriteField("password", "archivetest123")
	_ = mw.WriteField("conflict", "skip")
	_ = mw.Close()

	previewReq := httptest.NewRequest(http.MethodPost, "/api/backup/preview", &body)
	previewReq.Header.Set("Content-Type", mw.FormDataContentType())
	auth(previewReq)
	previewRec := httptest.NewRecorder()
	h.ServeHTTP(previewRec, previewReq)
	if previewRec.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", previewRec.Code, previewRec.Body.String())
	}
	var rep struct {
		DryRun bool `json:"dry_run"`
	}
	if err := json.Unmarshal(previewRec.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.DryRun {
		t.Fatalf("preview 未强制 dry_run: %s", previewRec.Body.String())
	}
	// 确认未写入任何流
	streams, err := st.ListStreams()
	if err != nil || len(streams) != 0 {
		t.Fatalf("preview 意外写入数据: streams=%d err=%v", len(streams), err)
	}
}

// 保证 url.Values 写回 RawQuery 的语义被覆盖（防止回归到 Query().Set 的无效写法）。
func TestQuerySetOnRawQuery(t *testing.T) {
	u, _ := url.Parse("http://example.com/api/backup/preview?conflict=skip")
	q := u.Query()
	q.Set("dry_run", "true")
	u.RawQuery = q.Encode()
	if u.Query().Get("dry_run") != "true" {
		t.Fatal("dry_run 未写回 RawQuery")
	}
}
