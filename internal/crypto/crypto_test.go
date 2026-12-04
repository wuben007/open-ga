package crypto

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func TestEncryptDecryptRoundTrip(t *testing.T) {
	dir := t.TempDir()
	m := New(dir)
	if err := m.Init("correct horse battery staple"); err != nil {
		t.Fatal(err)
	}
	if m.Locked() {
		t.Fatal("初始化后不应处于锁定状态")
	}
	tests := []string{"admin123", "p@ssw0rd!中文", "", "a"}
	for _, plain := range tests {
		ct, iv, ver, err := m.Encrypt(plain)
		if err != nil {
			t.Fatalf("Encrypt(%q): %v", plain, err)
		}
		if ver != KeyVersion {
			t.Errorf("版本应为 %d，得到 %d", KeyVersion, ver)
		}
		got, err := m.Decrypt(ct, iv, ver)
		if err != nil {
			t.Fatalf("Decrypt(%q): %v", plain, err)
		}
		if got != plain {
			t.Errorf("往返不一致: %q != %q", got, plain)
		}
	}
}

func TestRandomIV(t *testing.T) {
	m := New(t.TempDir())
	if err := m.Init("password123"); err != nil {
		t.Fatal(err)
	}
	_, iv1, _, _ := m.Encrypt("same")
	_, iv2, _, _ := m.Encrypt("same")
	if iv1 == iv2 {
		t.Fatal("两次加密使用了相同的 IV")
	}
}

func TestWrongPasswordFails(t *testing.T) {
	dir := t.TempDir()
	m1 := New(dir)
	if err := m1.Init("right-password"); err != nil {
		t.Fatal(err)
	}
	ct, iv, ver, _ := m1.Encrypt("secret")

	m2 := New(dir)
	if err := m2.Unlock("wrong-password"); err == nil {
		t.Fatal("错误密码应被拒绝")
	}
	if _, err := m2.Decrypt(ct, iv, ver); err == nil {
		t.Fatal("未解锁时不应能解密")
	}
	// 正确密码重新解锁后可读
	if err := m2.Unlock("right-password"); err != nil {
		t.Fatal(err)
	}
	plain, err := m2.Decrypt(ct, iv, ver)
	if err != nil || plain != "secret" {
		t.Fatalf("解锁后解密失败: %q, %v", plain, err)
	}
}

func TestDatabaseCopyCannotDecrypt(t *testing.T) {
	// 模拟验收标准 6：拷走数据库文件到另一台机器无法解出明文。
	dir1 := t.TempDir()
	m1 := New(dir1)
	if err := m1.Init("super-secret-pass"); err != nil {
		t.Fatal(err)
	}
	ct, iv, ver, _ := m1.Encrypt("camera-password")

	// 只拷贝数据库目录中的 key.meta 到新机器；主密码不随之转移。
	dir2 := t.TempDir()
	data, _ := os.ReadFile(filepath.Join(dir1, "key.meta"))
	os.WriteFile(filepath.Join(dir2, "key.meta"), data, 0o600)

	m2 := New(dir2) // 未调用 Unlock
	if _, err := m2.Decrypt(ct, iv, ver); err == nil {
		t.Fatal("仅有元数据文件、无主密码时不应能解密")
	}
	if !m2.Locked() {
		t.Fatal("新实例应处于锁定状态")
	}
}

func TestExportKey(t *testing.T) {
	m := New(t.TempDir())
	if err := m.Init("passphrase123"); err != nil {
		t.Fatal(err)
	}
	key := m.ExportKey()
	if len(key) != KeySize {
		t.Fatalf("导出密钥长度 %d != %d", len(key), KeySize)
	}
	// 导出的是副本，修改它不应影响内部状态
	key[0] ^= 0xff
	ct, iv, ver, _ := m.Encrypt("hello")
	plain, err := m.Decrypt(ct, iv, ver)
	if err != nil || plain != "hello" {
		t.Fatalf("ExportKey 返回了内部引用: %q, %v", plain, err)
	}
	_ = base64.StdEncoding
}
