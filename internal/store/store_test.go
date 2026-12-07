package store

import (
	"path/filepath"
	"testing"

	"rg/internal/model"
)

// 升级前建的 cmcc-v1 流带着 hls:// 前缀，go2rtc 没有这个源协议，
// 注册会静默失败。打开数据库时应当被一次性纠正为普通 http 地址。
func TestMigrateFixesLegacyHLSSource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rg.db")

	s, err := Open(path)
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	legacy := "hls://http://127.0.0.1:1985/hls/AA_BB/index.m3u8"
	if err := s.CreateStream(&model.Stream{
		Name: "cam-legacy", PluginType: "cmcc-v1", SourceTemplate: legacy, Enabled: true,
	}); err != nil {
		t.Fatalf("写入流失败: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("关闭失败: %v", err)
	}

	// 重新打开触发迁移
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("重新打开失败: %v", err)
	}
	defer s2.Close()

	st, err := s2.GetStream("cam-legacy")
	if err != nil {
		t.Fatalf("读取流失败: %v", err)
	}
	want := "http://127.0.0.1:1985/hls/AA_BB/index.m3u8"
	if st.SourceTemplate != want {
		t.Fatalf("源地址未修正: got %q want %q", st.SourceTemplate, want)
	}

	// 内置插件模板也要跟着改
	plugins, err := s2.ListPlugins()
	if err != nil {
		t.Fatalf("读取插件失败: %v", err)
	}
	for _, p := range plugins {
		if p.Type != "cmcc-v1" {
			continue
		}
		if p.Go2rtcSource != "http" {
			t.Errorf("cmcc-v1 的 go2rtc_source 应为 http，实际 %q", p.Go2rtcSource)
		}
		if p.Template != "http://127.0.0.1:1985/hls/{mac}/index.m3u8" {
			t.Errorf("cmcc-v1 模板未修正: %q", p.Template)
		}
	}
}

// 推流目标要能落库、按流过滤、启停、删除；同一路流下地址不允许重复。
func TestPushTargetCRUD(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "rg.db"))
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	defer s.Close()

	if err := s.CreateStream(&model.Stream{Name: "cam1", PluginType: "cmcc-v1", Enabled: true}); err != nil {
		t.Fatalf("写入流失败: %v", err)
	}
	if err := s.CreateStream(&model.Stream{Name: "cam2", PluginType: "cmcc-v1", Enabled: true}); err != nil {
		t.Fatalf("写入流失败: %v", err)
	}

	a := &model.PushTarget{Stream: "cam1", URL: "rtmp://push.example.com/live/key1", Enabled: true}
	if err := s.CreatePushTarget(a); err != nil {
		t.Fatalf("新增推流目标失败: %v", err)
	}
	if a.ID == 0 {
		t.Fatal("新增后未回填 id")
	}
	// 重复地址应被唯一索引挡住
	if err := s.CreatePushTarget(&model.PushTarget{Stream: "cam1", URL: a.URL, Enabled: true}); err == nil {
		t.Fatal("重复地址应当报错")
	}

	if err := s.CreatePushTarget(&model.PushTarget{Stream: "cam2", URL: "rtmps://b.example.com/live/key2", Enabled: true}); err != nil {
		t.Fatalf("新增第二条失败: %v", err)
	}

	got, err := s.ListPushTargets("cam1")
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(got) != 1 || got[0].URL != a.URL || !got[0].Enabled {
		t.Fatalf("cam1 推流目标不符: %+v", got)
	}
	if all, _ := s.ListPushTargets(""); len(all) != 2 {
		t.Fatalf("全量应为 2 条，实际 %d", len(all))
	}

	if err := s.SetPushTargetEnabled(a.ID, false); err != nil {
		t.Fatalf("停用失败: %v", err)
	}
	if t2, _ := s.GetPushTarget(a.ID); t2.Enabled {
		t.Fatal("停用未生效")
	}

	if err := s.DeletePushTargetsByStream("cam1"); err != nil {
		t.Fatalf("按流删除失败: %v", err)
	}
	if left, _ := s.ListPushTargets(""); len(left) != 1 {
		t.Fatalf("按流删除后应剩 1 条，实际 %d", len(left))
	}
}
