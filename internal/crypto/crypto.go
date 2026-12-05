// Package crypto 实现凭据加密（PRD 3.6）。
//
// 设计要点：
//   - 主密钥优先从 OS keyring 读取；不可用时回退到"首次启动设置的主密码"
//   - Argon2id 派生。主密码不落盘，只存派生校验值。
//   - 每条凭据独立随机 IV，AES-256-GCM。
//   - 凭据带 key_version，支持平滑轮转。
//   - 威胁模型：防数据库文件被拷走后泄露；不防同机 root。
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/crypto/argon2"
)

const (
	KeySize    = 32
	IVSize     = 12
	KeyVersion = 1
)

// ErrLocked 表示主密钥尚未设置或无法解锁。
var ErrLocked = errors.New("凭据库已锁定：请输入主密码解锁")

// ErrNotInitialized 表示从未设置过主密码。
var ErrNotInitialized = errors.New("尚未设置主密码：请先设置凭据主密码")

// Manager 管理主密钥与凭据加解密。
type Manager struct {
	mu         sync.RWMutex
	masterKey  []byte
	keyVersion int
	metaPath   string
}

// New 创建 Manager。metaPath 存放密钥元数据（不含主密钥本身）。
func New(dataDir string) *Manager {
	return &Manager{metaPath: filepath.Join(dataDir, "key.meta"), keyVersion: KeyVersion}
}

// meta 是不含主密钥的持久化元数据。
type meta struct {
	Salt       string `json:"salt"`
	VerifyHash string `json:"verify_hash"` // Argon2id(主密码) 的 SHA256，用于校验密码正确性
	KeyVersion int    `json:"key_version"`
}

// IsInitialized 判断主密码是否已设置。
func (m *Manager) IsInitialized() bool {
	b, err := os.ReadFile(m.metaPath)
	return err == nil && len(b) > 0
}

// wrapPath 是本机自动解锁用的包装密钥文件（Windows 下由 DPAPI 保护）。
func (m *Manager) wrapPath() string { return m.metaPath + ".wrap" }

// saveWrap 保存自动解锁用的包装密钥。失败不影响主流程，只是下次启动需要手动输入密码。
func (m *Manager) saveWrap(key []byte) {
	w, err := wrapKey(key)
	if err != nil || len(w) == 0 {
		return
	}
	_ = os.WriteFile(m.wrapPath(), w, 0o600)
}

// verifyKey 用 meta 里的校验值确认密钥与当前主密码匹配。
func (m *Manager) verifyKey(key []byte) bool {
	b, err := os.ReadFile(m.metaPath)
	if err != nil {
		return false
	}
	var mt meta
	if err := json.Unmarshal(b, &mt); err != nil {
		return false
	}
	verify := sha256.Sum256(append([]byte("rg-verify"), key...))
	return hex.EncodeToString(verify[:]) == mt.VerifyHash
}

// AutoUnlock 用本机保存的包装密钥自动解锁，避免每次重启都要重新输入主密码。
// 返回 true 表示已解锁。仅 Windows（DPAPI）支持，其它平台返回 false。
func (m *Manager) AutoUnlock() bool {
	if m.Locked() == false {
		return true
	}
	if !m.IsInitialized() {
		return false
	}
	b, err := os.ReadFile(m.wrapPath())
	if err != nil || len(b) == 0 {
		return false
	}
	key, err := unwrapKey(b)
	if err != nil || len(key) != KeySize {
		return false
	}
	if !m.verifyKey(key) {
		// 包装文件与 meta 不匹配（例如换了机器或改过主密码），丢弃后回退到手动解锁
		_ = os.Remove(m.wrapPath())
		return false
	}
	_ = m.UnlockWithKey(key, 0)
	return true
}

// Init 用主密码初始化密钥（首次启动）。主密码不写入磁盘。
func (m *Manager) Init(passphrase string) error {
	if len(passphrase) < 8 {
		return errors.New("主密码至少 8 位")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	key := derive(passphrase, salt)
	verify := sha256.Sum256(append([]byte("rg-verify"), key...))
	mt := meta{
		Salt:       hex.EncodeToString(salt),
		VerifyHash: hex.EncodeToString(verify[:]),
		KeyVersion: m.keyVersion,
	}
	b, _ := json.Marshal(mt)
	if err := os.WriteFile(m.metaPath, b, 0o600); err != nil {
		return err
	}
	m.mu.Lock()
	m.masterKey = key
	m.mu.Unlock()
	m.saveWrap(key)
	return nil
}

// Unlock 用主密码解锁。
func (m *Manager) Unlock(passphrase string) error {
	b, err := os.ReadFile(m.metaPath)
	if err != nil {
		return ErrLocked
	}
	var mt meta
	if err := json.Unmarshal(b, &mt); err != nil {
		return err
	}
	salt, err := hex.DecodeString(mt.Salt)
	if err != nil {
		return err
	}
	key := derive(passphrase, salt)
	verify := sha256.Sum256(append([]byte("rg-verify"), key...))
	if hex.EncodeToString(verify[:]) != mt.VerifyHash {
		return errors.New("主密码错误")
	}
	m.mu.Lock()
	m.masterKey = key
	m.keyVersion = mt.KeyVersion
	m.mu.Unlock()
	m.saveWrap(key)
	return nil
}

// UnlockWithKey 用外部提供的主密钥解锁（例如 keyring）。
func (m *Manager) UnlockWithKey(key []byte, version int) error {
	if len(key) != KeySize {
		return fmt.Errorf("主密钥长度须为 %d", KeySize)
	}
	m.mu.Lock()
	m.masterKey = append([]byte(nil), key...)
	if version > 0 {
		m.keyVersion = version
	}
	m.mu.Unlock()
	return nil
}

// Locked 返回是否已解锁。
func (m *Manager) Locked() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.masterKey) != KeySize
}

// Encrypt 加密明文，返回 base64(密文)、base64(iv)、keyVersion。
func (m *Manager) Encrypt(plaintext string) (cipherText, ivB64 string, version int, err error) {
	m.mu.RLock()
	key := append([]byte(nil), m.masterKey...)
	version = m.keyVersion
	m.mu.RUnlock()
	if len(key) != KeySize {
		return "", "", 0, ErrLocked
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", "", 0, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", 0, err
	}
	iv := make([]byte, IVSize)
	if _, err := rand.Read(iv); err != nil {
		return "", "", 0, err
	}
	sealed := gcm.Seal(nil, iv, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(sealed),
		base64.StdEncoding.EncodeToString(iv), version, nil
}

// Decrypt 解密。version 参数保留用于将来多密钥版本并存。
func (m *Manager) Decrypt(cipherText, ivB64 string, version int) (string, error) {
	m.mu.RLock()
	key := append([]byte(nil), m.masterKey...)
	m.mu.RUnlock()
	if len(key) != KeySize {
		return "", ErrLocked
	}
	raw, err := base64.StdEncoding.DecodeString(cipherText)
	if err != nil {
		return "", err
	}
	iv, err := base64.StdEncoding.DecodeString(ivB64)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	plain, err := gcm.Open(nil, iv, raw, nil)
	if err != nil {
		return "", errors.New("解密失败：主密钥不匹配或数据损坏")
	}
	return string(plain), nil
}

// Rotate 用新主密码重新加密全部凭据，由调用方逐条更新数据库。
// 这里只负责生成新密钥并落元数据；调用方需保证原子性。
func (m *Manager) Rotate(newPassphrase string) (newVersion int, err error) {
	if len(newPassphrase) < 8 {
		return 0, errors.New("主密码至少 8 位")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return 0, err
	}
	key := derive(newPassphrase, salt)
	verify := sha256.Sum256(append([]byte("rg-verify"), key...))
	mt := meta{
		Salt:       hex.EncodeToString(salt),
		VerifyHash: hex.EncodeToString(verify[:]),
		KeyVersion: m.keyVersion + 1,
	}
	b, _ := json.Marshal(mt)
	if err := os.WriteFile(m.metaPath, b, 0o600); err != nil {
		return 0, err
	}
	m.mu.Lock()
	m.masterKey = key
	m.keyVersion = mt.KeyVersion
	m.mu.Unlock()
	m.saveWrap(key)
	return mt.KeyVersion, nil
}

// ExportKey 导出当前主密钥（仅用于加密归档，调用方负责用归档密码二次加密）。
func (m *Manager) ExportKey() []byte {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]byte(nil), m.masterKey...)
}

func derive(passphrase string, salt []byte) []byte {
	return argon2.IDKey([]byte(passphrase), salt, 3, 64*1024, 4, KeySize)
}
