package crypto

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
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

// 重启后凭据库应能靠本机包装密钥自动解锁（Windows DPAPI）。
func TestAutoUnlockAfterRestart(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("自动解锁依赖 Windows DPAPI")
	}
	dir := t.TempDir()
	m := New(dir)
	if err := m.Init("master-password-123"); err != nil {
		t.Fatal(err)
	}
	ct, iv, ver, err := m.Encrypt("camera-secret")
	if err != nil {
		t.Fatal(err)
	}

	// 模拟进程重启
	m2 := New(dir)
	if !m2.Locked() {
		t.Fatal("新实例应为锁定状态")
	}
	if !m2.AutoUnlock() {
		t.Fatal("应能用包装密钥自动解锁")
	}
	if m2.Locked() {
		t.Fatal("自动解锁后仍处于锁定状态")
	}
	plain, err := m2.Decrypt(ct, iv, ver)
	if err != nil || plain != "camera-secret" {
		t.Fatalf("自动解锁后解密失败: %q, %v", plain, err)
	}
}

// 包装文件与 meta 不匹配时（换机器/改过主密码）应回退到手动解锁，而不是报错崩溃。
func TestAutoUnlockRejectsStaleWrap(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("自动解锁依赖 Windows DPAPI")
	}
	dir := t.TempDir()
	if err := New(dir).Init("first-password"); err != nil {
		t.Fatal(err)
	}
	// 用另一个目录的 meta 覆盖，模拟从别的机器恢复了 key.meta（包装文件与本机不匹配）
	other := t.TempDir()
	if err := New(other).Init("second-password"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(other, "key.meta"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "key.meta"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	m := New(dir)
	if m.AutoUnlock() {
		t.Fatal("过期包装文件不应解锁成功")
	}
	if !m.Locked() {
		t.Fatal("应保持锁定，等待手动输入主密码")
	}
	if _, err := os.Stat(filepath.Join(dir, "key.meta.wrap")); err == nil {
		t.Fatal("不匹配的包装文件应被删除")
	}
}
