package backup

import (
	"bytes"
	"path/filepath"
	"testing"
	"time"

	"rg/internal/crypto"
	"rg/internal/model"
	"rg/internal/store"
)

func newTestService(t *testing.T) (*Service, *store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	km := crypto.New(dir)
	if err := km.Init("master-password-123"); err != nil {
		t.Fatal(err)
	}
	return New(s, km), s, dir
}

func seedData(t *testing.T, b *Service, s *store.Store) {
	t.Helper()
	st := &model.Stream{
		Name: "front_door", PluginType: "rtsp",
		SourceTemplate: "rtsp://192.168.10.50/stream1", Enabled: true,
		GroupID: "entrance", Codec: "h264",
	}
	if err := s.CreateStream(st); err != nil {
		t.Fatal(err)
	}
	ct, iv, ver, err := b.km.Encrypt("camera-secret-999")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutCredential(st.ID, "password", ct, iv, ver); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSetting("smtp_host", `{"host":"smtp.example.com"}`); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertRule(model.AlertRule{RuleType: "offline", Duration: 90, SilencePeriod: 1800, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddEvent(&model.AlertEvent{
		Stream: "front_door", Rule: "offline", State: "triggered",
		TriggeredAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddLog("admin", "create", "front_door", "created"); err != nil {
		t.Fatal(err)
	}
}

func TestExportImportRoundTrip(t *testing.T) {
	b, s, _ := newTestService(t)
	defer s.Close()
	seedData(t, b, s)

	opts := DefaultOptions()
	opts.Password = "archive-pass-123"
	data, h, err := b.Export(opts)
	if err != nil {
		t.Fatal(err)
	}
	if h.StreamCount != 1 || !h.HasCredentials {
		t.Fatalf("头部信息不对: %+v", h)
	}
	if len(data) < 200 {
		t.Fatalf("归档文件过小: %d", len(data))
	}

	// 校验头部可在不解密的情况下读取
	ph, err := PeekHeader(bytes.NewReader(data))
	if err != nil || ph.StreamCount != 1 {
		t.Fatalf("PeekHeader 失败: %+v, %v", ph, err)
	}

	// 清空数据库，模拟恢复到空实例
	if _, err := s.DB.Exec(`DELETE FROM streams; DELETE FROM settings; DELETE FROM alert_events; DELETE FROM op_logs;`); err != nil {
		t.Fatal(err)
	}

	streams, _ := s.ListStreams()
	if len(streams) != 0 {
		t.Fatal("清空失败")
	}

	rep, err := b.Import(data, ImportOptions{Password: "archive-pass-123", RestoreCredentials: true})
	if err != nil {
		t.Fatal(err)
	}
	if rep.StreamsAdded != 1 || rep.CredentialsRestored != 1 {
		t.Fatalf("导入报告异常: %+v", rep)
	}

	// 验证数据完整恢复
	st, err := s.GetStream("front_door")
	if err != nil {
		t.Fatal(err)
	}
	if st.SourceTemplate != "rtsp://192.168.10.50/stream1" || st.Codec != "h264" {
		t.Fatalf("流数据不一致: %+v", st)
	}
	creds, _ := s.GetCredentials(st.ID)
	if len(creds) != 1 {
		t.Fatalf("凭据未恢复: %d", len(creds))
	}
	plain, err := b.km.Decrypt(creds[0].EncryptedValue, creds[0].IV, creds[0].KeyVersion)
	if err != nil || plain != "camera-secret-999" {
		t.Fatalf("凭据明文错误: %q, %v", plain, err)
	}
	v, _ := s.GetSetting("smtp_host")
	if v != `{"host":"smtp.example.com"}` {
		t.Fatalf("设置未恢复: %s", v)
	}
	events, _ := s.ListEvents(10)
	if len(events) != 1 {
		t.Fatalf("告警历史未恢复: %d", len(events))
	}
	logs, _ := s.ListLogs(10)
	if len(logs) != 1 {
		t.Fatalf("操作日志未恢复: %d", len(logs))
	}
	rules, _ := s.ListRules()
	if len(rules) < 4 {
		t.Fatalf("告警规则未恢复: %d", len(rules))
	}
}

func TestWrongArchivePassword(t *testing.T) {
	b, s, _ := newTestService(t)
	defer s.Close()
	seedData(t, b, s)
	opts := DefaultOptions()
	opts.Password = "correct-archive-pass"
	data, _, err := b.Export(opts)
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.Import(data, ImportOptions{Password: "wrong-password", RestoreCredentials: true})
	if err != ErrBadPassword {
		t.Fatalf("错误密码应返回 ErrBadPassword，得到 %v", err)
	}
}

func TestDryRunDoesNotWrite(t *testing.T) {
	b, s, _ := newTestService(t)
	defer s.Close()
	seedData(t, b, s)
	opts := DefaultOptions()
	opts.Password = "archive-pass-123"
	data, _, _ := b.Export(opts)

	// 删掉流，然后 dry-run 导入
	s.DB.Exec(`DELETE FROM streams`)
	rep, err := b.Import(data, ImportOptions{
		Password: "archive-pass-123", DryRun: true, RestoreCredentials: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.DryRun || rep.StreamsAdded != 1 {
		t.Fatalf("dry-run 报告异常: %+v", rep)
	}
	streams, _ := s.ListStreams()
	if len(streams) != 0 {
		t.Fatal("dry-run 不应写入数据")
	}
}

func TestConflictPolicies(t *testing.T) {
	b, s, _ := newTestService(t)
	defer s.Close()
	seedData(t, b, s)
	opts := DefaultOptions()
	opts.Password = "archive-pass-123"
	data, _, _ := b.Export(opts)

	// skip：已存在的流被跳过
	rep, err := b.Import(data, ImportOptions{Password: "archive-pass-123", ConflictPolicy: ConflictSkip, RestoreCredentials: true})
	if err != nil || rep.StreamsSkipped != 1 || rep.StreamsAdded != 0 {
		t.Fatalf("skip 策略异常: %+v, %v", rep, err)
	}
	// fail：遇到冲突报错
	_, err = b.Import(data, ImportOptions{Password: "archive-pass-123", ConflictPolicy: ConflictFail, RestoreCredentials: true})
	if err == nil {
		t.Fatal("fail 策略应报错")
	}
	// overwrite：覆盖成功
	rep, err = b.Import(data, ImportOptions{Password: "archive-pass-123", ConflictPolicy: ConflictOverwrite, RestoreCredentials: true})
	if err != nil || rep.StreamsAdded != 0 {
		t.Fatalf("overwrite 策略异常: %+v, %v", rep, err)
	}
}

func TestNoCredentialsExport(t *testing.T) {
	b, s, _ := newTestService(t)
	defer s.Close()
	seedData(t, b, s)
	opts := DefaultOptions()
	opts.Password = "archive-pass-123"
	opts.IncludeCredentials = false
	data, h, err := b.Export(opts)
	if err != nil {
		t.Fatal(err)
	}
	if h.HasCredentials {
		t.Fatal("不应包含凭据")
	}
	snap, err := Decrypt(data, "archive-pass-123")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Credentials) != 0 {
		t.Fatal("脱敏导出不应含凭据")
	}
}
