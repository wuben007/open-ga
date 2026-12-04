package bridge

import (
	"path/filepath"
	"testing"

	"rg/internal/config"
	"rg/internal/crypto"
	"rg/internal/model"
	"rg/internal/store"
)

func TestBuildConfigIncludesAllAndmuStreams(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "rg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	km := crypto.New(dir)
	if err := km.Init("masterpass123"); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.DataDir = dir
	cfg.AndmuBridgePort = 1985

	for _, mac := range []string{"AABBCCDDEEFF", "112233445566"} {
		s := &model.Stream{
			Name: "andmu_" + mac, PluginType: "cmcc-v1",
			SourceTemplate: "hls://x", Enabled: true,
		}
		if err := st.CreateStream(s); err != nil {
			t.Fatal(err)
		}
		for k, v := range map[string]string{"mac": mac, "account": "13000000000", "password": "p"} {
			ct, iv, ver, err := km.Encrypt(v)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.PutCredential(s.ID, k, ct, iv, ver); err != nil {
				t.Fatal(err)
			}
		}
	}

	bc, err := BuildConfig(cfg, st, km)
	if err != nil {
		t.Fatal(err)
	}
	if len(bc.Streams) != 2 {
		t.Fatalf("期望 2 路，实际 %d", len(bc.Streams))
	}
	if bc.Streams[0].Account != "13000000000" || bc.Streams[0].MAC == "" {
		t.Fatalf("凭据未正确写入: %+v", bc.Streams[0])
	}
	if bc.Listen != "127.0.0.1:1985" {
		t.Fatalf("监听地址错误: %s", bc.Listen)
	}
	if SafeKey("a b/c") != "a_b_c" {
		t.Fatal("SafeKey 结果错误")
	}
}
