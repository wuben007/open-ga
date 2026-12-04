// Package backup 实现全量数据的加密导出与原子导入。
//
// 归档格式（.rgbak）：
//
//	[magic 8B "RGBAK\x01\x00\x00"] [json header] [ciphertext]
//	header 含版本号、导出时间、是否含凭据；payload 是 Snapshot 的 JSON，
//	整体用归档密码经 Argon2id 派生密钥后 AES-256-GCM 加密。
//
// "所有数据"包括：streams、credentials、plugins、alert_rules、
// alert_events、users、op_logs、settings。凭据仅在加密归档内以明文出现。
package backup

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"golang.org/x/crypto/argon2"

	"rg/internal/crypto"
	"rg/internal/model"
	"rg/internal/store"
)

var magic = []byte{'R', 'G', 'B', 'A', 'K', 1, 0, 0}

const (
	FormatVersion = 1
	minPassLen    = 8
)

// ErrBadPassword 归档密码错误。
var ErrBadPassword = errors.New("归档密码错误或文件损坏")

// Options 控制导出内容。
type Options struct {
	Password           string `json:"password"`            // 归档加密密码，至少 8 位
	IncludeCredentials bool   `json:"include_credentials"` // 是否导出凭据明文（加密归档内）
	IncludeEvents      bool   `json:"include_events"`      // 是否导出告警历史
	IncludeLogs        bool   `json:"include_logs"`        // 是否导出操作日志
}

// DefaultOptions 默认导出全部数据（含凭据），因为恢复后要能正常拉流。
func DefaultOptions() Options {
	return Options{IncludeCredentials: true, IncludeEvents: true, IncludeLogs: true}
}

// Header 明文头部，用于在不解密的情况下读取元信息。
type Header struct {
	Format         string    `json:"format"`
	Version        int       `json:"version"`
	ExportedAt     time.Time `json:"exported_at"`
	HasCredentials bool      `json:"has_credentials"`
	StreamCount    int       `json:"stream_count"`
}

// Service 组合 store 与凭据管理器。
type Service struct {
	store *store.Store
	km    *crypto.Manager
}

func New(s *store.Store, km *crypto.Manager) *Service {
	return &Service{store: s, km: km}
}

// BuildSnapshot 从数据库构建全量快照。凭据在此处解密为明文，
// 仅在随后整体加密后才允许落盘。
func (b *Service) BuildSnapshot(opts Options) (*model.Snapshot, error) {
	snap := &model.Snapshot{
		Format:     "rg-snapshot",
		Version:    FormatVersion,
		ExportedAt: time.Now().UTC(),
	}
	var err error
	if snap.Streams, err = b.store.ListStreams(); err != nil {
		return nil, err
	}
	if snap.Plugins, err = b.store.ListPlugins(); err != nil {
		return nil, err
	}
	if snap.AlertRules, err = b.store.ListRules(); err != nil {
		return nil, err
	}
	if snap.Users, err = b.store.ListUsers(); err != nil {
		return nil, err
	}
	if snap.Settings, err = b.store.ListSettings(); err != nil {
		return nil, err
	}
	if opts.IncludeEvents {
		if snap.AlertEvents, err = b.store.ListEvents(10000); err != nil {
			return nil, err
		}
	}
	if opts.IncludeLogs {
		if snap.OpLogs, err = b.store.ListLogs(10000); err != nil {
			return nil, err
		}
	}
	if opts.IncludeCredentials {
		creds, err := b.store.ListCredentials()
		if err != nil {
			return nil, err
		}
		// stream_id -> name
		names := map[int64]string{}
		for _, s := range snap.Streams {
			names[s.ID] = s.Name
		}
		for _, c := range creds {
			plain, err := b.km.Decrypt(c.EncryptedValue, c.IV, c.KeyVersion)
			if err != nil {
				return nil, fmt.Errorf("解密凭据 %d/%s 失败: %w", c.StreamID, c.FieldKey, err)
			}
			snap.Credentials = append(snap.Credentials, model.ExportedCredential{
				StreamName: names[c.StreamID],
				FieldKey:   c.FieldKey,
				Value:      plain,
			})
		}
	}
	return snap, nil
}

// Export 生成加密归档字节。
func (b *Service) Export(opts Options) ([]byte, Header, error) {
	var h Header
	if len(opts.Password) < minPassLen {
		return nil, h, fmt.Errorf("归档密码至少 %d 位", minPassLen)
	}
	snap, err := b.BuildSnapshot(opts)
	if err != nil {
		return nil, h, err
	}
	h = Header{
		Format:         "rg-snapshot",
		Version:        FormatVersion,
		ExportedAt:     snap.ExportedAt,
		HasCredentials: opts.IncludeCredentials,
		StreamCount:    len(snap.Streams),
	}
	payload, err := json.Marshal(snap)
	if err != nil {
		return nil, h, err
	}
	headerJSON, _ := json.Marshal(h)

	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, h, err
	}
	key := argon2.IDKey([]byte(opts.Password), salt, 3, 64*1024, 4, 32)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, h, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, h, err
	}
	iv := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(iv); err != nil {
		return nil, h, err
	}
	sealed := gcm.Seal(nil, iv, payload, salt) // salt 作为 AAD 绑定

	var buf bytes.Buffer
	buf.Write(magic)
	var hdrLen [4]byte
	binary.BigEndian.PutUint32(hdrLen[:], uint32(len(headerJSON)))
	buf.Write(hdrLen[:])
	buf.Write(headerJSON)
	buf.Write(salt)
	buf.Write(iv)
	buf.Write(sealed)
	return buf.Bytes(), h, nil
}

// PeekHeader 只读取归档头部，不解密。
func PeekHeader(r io.Reader) (Header, error) {
	var h Header
	var buf [8]byte
	if _, err := io.ReadFull(r, buf[:]); err != nil {
		return h, errors.New("不是有效的 .rgbak 文件")
	}
	if !bytes.Equal(buf[:], magic) {
		return h, errors.New("不是有效的 .rgbak 文件或版本不匹配")
	}
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return h, err
	}
	n := binary.BigEndian.Uint32(lenBuf[:])
	if n > 1<<20 {
		return h, errors.New("归档头过大")
	}
	headerJSON := make([]byte, n)
	if _, err := io.ReadFull(r, headerJSON); err != nil {
		return h, err
	}
	if err := json.Unmarshal(headerJSON, &h); err != nil {
		return h, err
	}
	return h, nil
}

// Decrypt 解密归档，返回 Snapshot（含明文凭据，仅在内存中）。
func Decrypt(data []byte, password string) (*model.Snapshot, error) {
	if len(data) < len(magic)+4 {
		return nil, errors.New("归档文件过短")
	}
	if !bytes.Equal(data[:len(magic)], magic) {
		return nil, errors.New("不是有效的 .rgbak 文件")
	}
	off := len(magic)
	if len(data) < off+4 {
		return nil, errors.New("归档文件损坏")
	}
	n := int(binary.BigEndian.Uint32(data[off : off+4]))
	off += 4 + n
	if len(data) < off+16+12 {
		return nil, errors.New("归档文件损坏")
	}
	salt := data[off : off+16]
	off += 16
	iv := data[off : off+12]
	off += 12
	sealed := data[off:]

	key := argon2.IDKey([]byte(password), salt, 3, 64*1024, 4, 32)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, iv, sealed, salt)
	if err != nil {
		return nil, ErrBadPassword
	}
	var snap model.Snapshot
	if err := json.Unmarshal(plain, &snap); err != nil {
		return nil, fmt.Errorf("解析归档内容失败: %w", err)
	}
	if snap.Format != "rg-snapshot" {
		return nil, errors.New("归档格式不受支持")
	}
	if snap.Version > FormatVersion {
		return nil, fmt.Errorf("归档版本 %d 高于当前支持的版本 %d", snap.Version, FormatVersion)
	}
	return &snap, nil
}

// ConflictPolicy 导入冲突策略。
type ConflictPolicy string

const (
	ConflictSkip      ConflictPolicy = "skip"      // 跳过已存在的流
	ConflictOverwrite ConflictPolicy = "overwrite" // 覆盖已存在的流
	ConflictFail      ConflictPolicy = "fail"      // 遇到冲突即失败
)

// ImportOptions 导入选项。
type ImportOptions struct {
	Password           string
	ConflictPolicy     ConflictPolicy
	DryRun             bool // 仅校验，不写入
	RestoreCredentials bool
}

// ImportReport 导入结果。
type ImportReport struct {
	DryRun              bool     `json:"dry_run"`
	StreamsAdded        int      `json:"streams_added"`
	StreamsSkipped      int      `json:"streams_skipped"`
	CredentialsRestored int      `json:"credentials_restored"`
	Warnings            []string `json:"warnings"`
}

// Validate 在不写入的前提下校验快照完整性和冲突情况。
func (b *Service) Validate(snap *model.Snapshot, opts ImportOptions) (*ImportReport, error) {
	rep := &ImportReport{DryRun: opts.DryRun, Warnings: []string{}}
	seen := map[string]bool{}
	for _, s := range snap.Streams {
		if err := store.ValidateName(s.Name); err != nil {
			return nil, fmt.Errorf("流 %q 名称非法: %w", s.Name, err)
		}
		if seen[s.Name] {
			return nil, fmt.Errorf("归档中流名重复: %s", s.Name)
		}
		seen[s.Name] = true
		existing, err := b.store.GetStream(s.Name)
		if err == nil && existing != nil {
			switch opts.ConflictPolicy {
			case ConflictFail:
				return nil, fmt.Errorf("流 %s 已存在", s.Name)
			case ConflictSkip:
				rep.StreamsSkipped++
			case ConflictOverwrite:
				rep.StreamsAdded++ // 覆盖也算作会写入的一条
			}
		} else {
			// 库中不存在：导入时会新建（dry-run 需要如实报告）
			rep.StreamsAdded++
		}
	}
	// 凭据引用的流必须存在于归档中
	for _, c := range snap.Credentials {
		if !seen[c.StreamName] {
			return nil, fmt.Errorf("凭据引用了归档中不存在的流: %s", c.StreamName)
		}
	}
	if len(snap.Credentials) > 0 && !opts.RestoreCredentials {
		rep.Warnings = append(rep.Warnings, "归档含凭据，但未启用凭据恢复")
	}
	return rep, nil
}

// Import 原子导入：所有写入在一个事务内完成。
func (b *Service) Import(data []byte, opts ImportOptions) (*ImportReport, error) {
	if opts.ConflictPolicy == "" {
		opts.ConflictPolicy = ConflictSkip
	}
	snap, err := Decrypt(data, opts.Password)
	if err != nil {
		return nil, err
	}
	rep, err := b.Validate(snap, opts)
	if err != nil {
		return nil, err
	}
	if opts.DryRun {
		return rep, nil
	}
	// Validate 给出的是预测值；实际导入重新计数，避免叠加。
	rep.StreamsAdded = 0
	rep.StreamsSkipped = 0
	rep.CredentialsRestored = 0

	err = b.store.ExecTx(func(tx *sql.Tx) error {
		// 先建立归档中流名 -> 数据库 ID 的映射
		nameToID := map[string]int64{}

		for _, s := range snap.Streams {
			var existingID int64
			err := tx.QueryRow(`SELECT id FROM streams WHERE name=?`, s.Name).Scan(&existingID)
			if err == nil {
				if opts.ConflictPolicy == ConflictSkip {
					nameToID[s.Name] = existingID
					rep.StreamsSkipped++
					continue
				}
				// overwrite：保留 ID（凭据外键依赖），更新内容
				_, err = tx.Exec(`UPDATE streams SET plugin_type=?,source_template=?,enabled=?,group_id=?,codec=?,transcode=?,updated_at=? WHERE id=?`,
					s.PluginType, s.SourceTemplate, boolInt(s.Enabled), s.GroupID, s.Codec, boolInt(s.Transcode),
					time.Now().UTC().Format(time.RFC3339), existingID)
				if err != nil {
					return err
				}
				nameToID[s.Name] = existingID
				continue
			}
			if err != sql.ErrNoRows {
				return err
			}
			now := time.Now().UTC().Format(time.RFC3339)
			res, err := tx.Exec(`INSERT INTO streams(name,plugin_type,source_template,enabled,group_id,codec,transcode,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`,
				s.Name, s.PluginType, s.SourceTemplate, boolInt(s.Enabled), s.GroupID, s.Codec, boolInt(s.Transcode), now, now)
			if err != nil {
				return err
			}
			id, _ := res.LastInsertId()
			nameToID[s.Name] = id
			rep.StreamsAdded++
		}

		if opts.RestoreCredentials {
			for _, c := range snap.Credentials {
				id, ok := nameToID[c.StreamName]
				if !ok {
					continue
				}
				ct, iv, ver, err := b.km.Encrypt(c.Value)
				if err != nil {
					return fmt.Errorf("加密凭据 %s/%s: %w", c.StreamName, c.FieldKey, err)
				}
				_, err = tx.Exec(`INSERT INTO credentials(stream_id,field_key,encrypted_value,iv,key_version) VALUES(?,?,?,?,?)
					ON CONFLICT(stream_id,field_key) DO UPDATE SET encrypted_value=excluded.encrypted_value,iv=excluded.iv,key_version=excluded.key_version`,
					id, c.FieldKey, ct, iv, ver)
				if err != nil {
					return err
				}
				rep.CredentialsRestored++
			}
		}

		for _, p := range snap.Plugins {
			if _, err := tx.Exec(`INSERT INTO plugins(type,go2rtc_source,required_fields,template,built_in) VALUES(?,?,?,?,?)
				ON CONFLICT(type) DO UPDATE SET go2rtc_source=excluded.go2rtc_source,required_fields=excluded.required_fields,template=excluded.template`,
				p.Type, p.Go2rtcSource, p.RequiredFields, p.Template, boolInt(p.BuiltIn)); err != nil {
				return err
			}
		}
		for _, r := range snap.AlertRules {
			if _, err := tx.Exec(`INSERT INTO alert_rules(rule_type,threshold,duration,silence_period,enabled) VALUES(?,?,?,?,?)
				ON CONFLICT(rule_type) DO UPDATE SET threshold=excluded.threshold,duration=excluded.duration,silence_period=excluded.silence_period,enabled=excluded.enabled`,
				r.RuleType, r.Threshold, r.Duration, r.SilencePeriod, boolInt(r.Enabled)); err != nil {
				return err
			}
		}
		for _, e := range snap.AlertEvents {
			var recov any
			if e.RecoveredAt != nil {
				recov = e.RecoveredAt.UTC().Format(time.RFC3339)
			}
			if _, err := tx.Exec(`INSERT INTO alert_events(stream,rule,state,message,triggered_at,recovered_at) VALUES(?,?,?,?,?,?)`,
				e.Stream, e.Rule, e.State, e.Message, e.TriggeredAt.UTC().Format(time.RFC3339), recov); err != nil {
				return err
			}
		}
		for _, u := range snap.Users {
			if _, err := tx.Exec(`INSERT INTO users(username,password_hash,role) VALUES(?,?,?)
				ON CONFLICT(username) DO UPDATE SET password_hash=excluded.password_hash,role=excluded.role`,
				u.Username, u.PasswordHash, u.Role); err != nil {
				return err
			}
		}
		for _, l := range snap.OpLogs {
			if _, err := tx.Exec(`INSERT INTO op_logs(at,actor,action,target,detail) VALUES(?,?,?,?,?)`,
				l.At.UTC().Format(time.RFC3339), l.Actor, l.Action, l.Target, l.Detail); err != nil {
				return err
			}
		}
		for _, s := range snap.Settings {
			if _, err := tx.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
				s.Key, s.Value); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rep, nil
}

// ExportToFile 便捷方法：导出到指定文件。
func (b *Service) ExportToFile(path string, opts Options) (Header, error) {
	data, h, err := b.Export(opts)
	if err != nil {
		return h, err
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return h, err
	}
	return h, nil
}

// ImportFromFile 便捷方法：从文件导入。
func (b *Service) ImportFromFile(path string, opts ImportOptions) (*ImportReport, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return b.Import(data, opts)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
