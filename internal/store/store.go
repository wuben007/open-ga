// Package store 提供 SQLite 持久化。全部查询使用 database/sql + 手写 SQL。
package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"rg/internal/model"

	_ "modernc.org/sqlite"
)

// Store 包装数据库连接。
type Store struct {
	DB *sql.DB
}

// Open 打开数据库并启用 WAL 模式。
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// WAL 是 PRD 4.3 的硬性要求
	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA busy_timeout=5000",
		"PRAGMA foreign_keys=ON",
		"PRAGMA synchronous=NORMAL",
	} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, fmt.Errorf("%s: %w", pragma, err)
		}
	}
	s := &Store{DB: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.seedPlugins(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.DB.Close() }

func (s *Store) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS streams (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL UNIQUE,
  plugin_type TEXT NOT NULL,
  source_template TEXT NOT NULL DEFAULT '',
  enabled INTEGER NOT NULL DEFAULT 1,
  group_id TEXT NOT NULL DEFAULT '',
  codec TEXT NOT NULL DEFAULT '',
  transcode INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS credentials (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  stream_id INTEGER NOT NULL,
  field_key TEXT NOT NULL,
  encrypted_value TEXT NOT NULL,
  iv TEXT NOT NULL,
  key_version INTEGER NOT NULL DEFAULT 1,
  UNIQUE(stream_id, field_key),
  FOREIGN KEY(stream_id) REFERENCES streams(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS plugins (
  type TEXT PRIMARY KEY,
  go2rtc_source TEXT NOT NULL,
  required_fields TEXT NOT NULL DEFAULT '[]',
  template TEXT NOT NULL DEFAULT '',
  built_in INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS alert_rules (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  rule_type TEXT NOT NULL UNIQUE,
  threshold REAL NOT NULL DEFAULT 0,
  duration INTEGER NOT NULL DEFAULT 60,
  silence_period INTEGER NOT NULL DEFAULT 1800,
  enabled INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS alert_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  stream TEXT NOT NULL,
  rule TEXT NOT NULL,
  state TEXT NOT NULL,
  message TEXT NOT NULL DEFAULT '',
  triggered_at TEXT NOT NULL,
  recovered_at TEXT
);
CREATE TABLE IF NOT EXISTS users (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  username TEXT NOT NULL UNIQUE,
  password_hash TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'admin'
);
CREATE TABLE IF NOT EXISTS op_logs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  at TEXT NOT NULL,
  actor TEXT NOT NULL,
  action TEXT NOT NULL,
  target TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS settings (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_cred_stream ON credentials(stream_id);
CREATE INDEX IF NOT EXISTS idx_event_time ON alert_events(triggered_at);
CREATE TABLE IF NOT EXISTS samples (
  stream TEXT NOT NULL,
  at INTEGER NOT NULL,
  bytes_recv INTEGER NOT NULL,
  online INTEGER NOT NULL,
  PRIMARY KEY(stream, at)
);
CREATE TABLE IF NOT EXISTS push_targets (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  stream_name TEXT NOT NULL,
  url TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_push_unique ON push_targets(stream_name, url);
`
	_, err := s.DB.Exec(schema)
	if err != nil {
		return err
	}
	// go2rtc 没有 hls 源协议，HLS 源要写成普通 http 地址（按 .m3u8 识别）。
	// 升级前建的流和插件模板都带着错误的 hls:// 前缀，这里一次性纠正。
	for _, q := range []string{
		`UPDATE streams SET source_template = substr(source_template, 7)
		   WHERE lower(source_template) LIKE 'hls://http://%' OR lower(source_template) LIKE 'hls://https://%'`,
		`UPDATE plugins SET template = substr(template, 7)
		   WHERE lower(template) LIKE 'hls://http://%' OR lower(template) LIKE 'hls://https://%'`,
		`UPDATE plugins SET go2rtc_source = 'http' WHERE type = 'cmcc-v1' AND go2rtc_source = 'hls'`,
	} {
		if _, err := s.DB.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) seedPlugins() error {
	plugins := []model.Plugin{
		{Type: "rtsp", Go2rtcSource: "rtsp", RequiredFields: `["url"]`, Template: "{url}", BuiltIn: true},
		{Type: "onvif", Go2rtcSource: "onvif", RequiredFields: `["host","username","password"]`, Template: "onvif://{username}:{password}@{host}", BuiltIn: true},
		{Type: "tapo", Go2rtcSource: "tapo", RequiredFields: `["username","password","host"]`, Template: "tapo://{username}:{password}@{host}", BuiltIn: true},
		{Type: "wyze", Go2rtcSource: "wyze", RequiredFields: `["username","password","mac"]`, Template: "wyze://{username}:{password}@{mac}", BuiltIn: true},
		{Type: "tuya", Go2rtcSource: "tuya", RequiredFields: `["username","password","device_id"]`, Template: "tuya://{username}:{password}@{device_id}", BuiltIn: true},
		{Type: "dvrip", Go2rtcSource: "dvrip", RequiredFields: `["host","username","password"]`, Template: "dvrip://{username}:{password}@{host}", BuiltIn: true},
		{Type: "ffmpeg", Go2rtcSource: "ffmpeg", RequiredFields: `["cmd"]`, Template: "ffmpeg:{cmd}", BuiltIn: true},
		{Type: "cmcc-v1", Go2rtcSource: "http", RequiredFields: `["mac","account","password"]`, Template: "http://127.0.0.1:1985/hls/{mac}/index.m3u8", BuiltIn: true},
	}
	for _, p := range plugins {
		_, err := s.DB.Exec(`INSERT OR IGNORE INTO plugins(type,go2rtc_source,required_fields,template,built_in) VALUES(?,?,?,?,?)`,
			p.Type, p.Go2rtcSource, p.RequiredFields, p.Template, 1)
		if err != nil {
			return err
		}
	}
	// 默认告警规则（FR-4.1 ~ FR-4.4）
	rules := []model.AlertRule{
		{RuleType: "offline", Duration: 90, SilencePeriod: 1800, Enabled: true},
		{RuleType: "no_data", Duration: 60, SilencePeriod: 1800, Enabled: true},
		{RuleType: "low_rate", Threshold: 32768, Duration: 120, SilencePeriod: 1800, Enabled: true},
		{RuleType: "reconnect", Threshold: 5, Duration: 600, SilencePeriod: 1800, Enabled: true},
	}
	for _, r := range rules {
		_, err := s.DB.Exec(`INSERT OR IGNORE INTO alert_rules(rule_type,threshold,duration,silence_period,enabled) VALUES(?,?,?,?,?)`,
			r.RuleType, r.Threshold, r.Duration, r.SilencePeriod, 1)
		if err != nil {
			return err
		}
	}
	return nil
}

// ---- Streams ----

func scanStream(row interface{ Scan(...any) error }) (*model.Stream, error) {
	var s model.Stream
	var enabled, transcode int
	var created, updated string
	err := row.Scan(&s.ID, &s.Name, &s.PluginType, &s.SourceTemplate, &enabled, &s.GroupID, &s.Codec, &transcode, &created, &updated)
	if err != nil {
		return nil, err
	}
	s.Enabled = enabled != 0
	s.Transcode = transcode != 0
	s.CreatedAt, _ = time.Parse(time.RFC3339, created)
	s.UpdatedAt, _ = time.Parse(time.RFC3339, updated)
	return &s, nil
}

const streamCols = `id,name,plugin_type,source_template,enabled,group_id,codec,transcode,created_at,updated_at`

func (s *Store) ListStreams() ([]model.Stream, error) {
	rows, err := s.DB.Query(`SELECT ` + streamCols + ` FROM streams ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Stream
	for rows.Next() {
		st, err := scanStream(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *st)
	}
	return out, rows.Err()
}

func (s *Store) GetStream(name string) (*model.Stream, error) {
	return scanStream(s.DB.QueryRow(`SELECT `+streamCols+` FROM streams WHERE name=?`, name))
}

func (s *Store) GetStreamByID(id int64) (*model.Stream, error) {
	return scanStream(s.DB.QueryRow(`SELECT `+streamCols+` FROM streams WHERE id=?`, id))
}

func (s *Store) CreateStream(st *model.Stream) error {
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := s.DB.Exec(`INSERT INTO streams(name,plugin_type,source_template,enabled,group_id,codec,transcode,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		st.Name, st.PluginType, st.SourceTemplate, boolInt(st.Enabled), st.GroupID, st.Codec, boolInt(st.Transcode), now, now)
	if err != nil {
		return err
	}
	st.ID, _ = res.LastInsertId()
	st.CreatedAt, _ = time.Parse(time.RFC3339, now)
	st.UpdatedAt = st.CreatedAt
	return nil
}

func (s *Store) UpdateStream(st *model.Stream) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.DB.Exec(`UPDATE streams SET plugin_type=?,source_template=?,enabled=?,group_id=?,codec=?,transcode=?,updated_at=? WHERE id=?`,
		st.PluginType, st.SourceTemplate, boolInt(st.Enabled), st.GroupID, st.Codec, boolInt(st.Transcode), now, st.ID)
	return err
}

func (s *Store) DeleteStream(name string) error {
	_, err := s.DB.Exec(`DELETE FROM streams WHERE name=?`, name)
	return err
}

// ---- Push targets ----

const pushCols = `id,stream_name,url,enabled,created_at,updated_at`

func scanPush(row interface{ Scan(...any) error }) (*model.PushTarget, error) {
	var p model.PushTarget
	var enabled int
	var created, updated string
	if err := row.Scan(&p.ID, &p.Stream, &p.URL, &enabled, &created, &updated); err != nil {
		return nil, err
	}
	p.Enabled = enabled != 0
	p.CreatedAt, _ = time.Parse(time.RFC3339, created)
	p.UpdatedAt, _ = time.Parse(time.RFC3339, updated)
	return &p, nil
}

// ListPushTargets 列出推流目标；stream 为空时返回全部。
func (s *Store) ListPushTargets(stream string) ([]model.PushTarget, error) {
	q := `SELECT ` + pushCols + ` FROM push_targets`
	var args []any
	if stream != "" {
		q += ` WHERE stream_name=?`
		args = append(args, stream)
	}
	q += ` ORDER BY id`
	rows, err := s.DB.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.PushTarget
	for rows.Next() {
		p, err := scanPush(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (s *Store) GetPushTarget(id int64) (*model.PushTarget, error) {
	return scanPush(s.DB.QueryRow(`SELECT `+pushCols+` FROM push_targets WHERE id=?`, id))
}

// CreatePushTarget 新建推流目标。同一路流下地址重复时返回唯一索引错误。
func (s *Store) CreatePushTarget(p *model.PushTarget) error {
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := s.DB.Exec(`INSERT INTO push_targets(stream_name,url,enabled,created_at,updated_at) VALUES(?,?,?,?,?)`,
		p.Stream, p.URL, boolInt(p.Enabled), now, now)
	if err != nil {
		return err
	}
	p.ID, _ = res.LastInsertId()
	p.CreatedAt, _ = time.Parse(time.RFC3339, now)
	p.UpdatedAt = p.CreatedAt
	return nil
}

func (s *Store) SetPushTargetEnabled(id int64, enabled bool) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.DB.Exec(`UPDATE push_targets SET enabled=?,updated_at=? WHERE id=?`, boolInt(enabled), now, id)
	return err
}

func (s *Store) DeletePushTarget(id int64) error {
	_, err := s.DB.Exec(`DELETE FROM push_targets WHERE id=?`, id)
	return err
}

func (s *Store) DeletePushTargetsByStream(stream string) error {
	_, err := s.DB.Exec(`DELETE FROM push_targets WHERE stream_name=?`, stream)
	return err
}

// ---- Credentials ----

func (s *Store) ListCredentials() ([]model.Credential, error) {
	rows, err := s.DB.Query(`SELECT id,stream_id,field_key,encrypted_value,iv,key_version FROM credentials`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Credential
	for rows.Next() {
		var c model.Credential
		if err := rows.Scan(&c.ID, &c.StreamID, &c.FieldKey, &c.EncryptedValue, &c.IV, &c.KeyVersion); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) GetCredentials(streamID int64) ([]model.Credential, error) {
	rows, err := s.DB.Query(`SELECT id,stream_id,field_key,encrypted_value,iv,key_version FROM credentials WHERE stream_id=?`, streamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Credential
	for rows.Next() {
		var c model.Credential
		if err := rows.Scan(&c.ID, &c.StreamID, &c.FieldKey, &c.EncryptedValue, &c.IV, &c.KeyVersion); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) PutCredential(streamID int64, fieldKey, encrypted, iv string, keyVersion int) error {
	_, err := s.DB.Exec(`INSERT INTO credentials(stream_id,field_key,encrypted_value,iv,key_version) VALUES(?,?,?,?,?)
		ON CONFLICT(stream_id,field_key) DO UPDATE SET encrypted_value=excluded.encrypted_value,iv=excluded.iv,key_version=excluded.key_version`,
		streamID, fieldKey, encrypted, iv, keyVersion)
	return err
}

func (s *Store) DeleteCredentials(streamID int64) error {
	_, err := s.DB.Exec(`DELETE FROM credentials WHERE stream_id=?`, streamID)
	return err
}

// ---- Plugins ----

func (s *Store) ListPlugins() ([]model.Plugin, error) {
	rows, err := s.DB.Query(`SELECT type,go2rtc_source,required_fields,template,built_in FROM plugins ORDER BY type`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Plugin
	for rows.Next() {
		var p model.Plugin
		var built int
		if err := rows.Scan(&p.Type, &p.Go2rtcSource, &p.RequiredFields, &p.Template, &built); err != nil {
			return nil, err
		}
		p.BuiltIn = built != 0
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) UpsertPlugin(p model.Plugin) error {
	_, err := s.DB.Exec(`INSERT INTO plugins(type,go2rtc_source,required_fields,template,built_in) VALUES(?,?,?,?,?)
		ON CONFLICT(type) DO UPDATE SET go2rtc_source=excluded.go2rtc_source,required_fields=excluded.required_fields,template=excluded.template`,
		p.Type, p.Go2rtcSource, p.RequiredFields, p.Template, boolInt(p.BuiltIn))
	return err
}

// ---- Alert rules ----

func (s *Store) ListRules() ([]model.AlertRule, error) {
	rows, err := s.DB.Query(`SELECT id,rule_type,threshold,duration,silence_period,enabled FROM alert_rules ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.AlertRule
	for rows.Next() {
		var r model.AlertRule
		var enabled int
		if err := rows.Scan(&r.ID, &r.RuleType, &r.Threshold, &r.Duration, &r.SilencePeriod, &enabled); err != nil {
			return nil, err
		}
		r.Enabled = enabled != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) UpsertRule(r model.AlertRule) error {
	_, err := s.DB.Exec(`INSERT INTO alert_rules(rule_type,threshold,duration,silence_period,enabled) VALUES(?,?,?,?,?)
		ON CONFLICT(rule_type) DO UPDATE SET threshold=excluded.threshold,duration=excluded.duration,silence_period=excluded.silence_period,enabled=excluded.enabled`,
		r.RuleType, r.Threshold, r.Duration, r.SilencePeriod, boolInt(r.Enabled))
	return err
}

// ---- Alert events ----

func (s *Store) ListEvents(limit int) ([]model.AlertEvent, error) {
	rows, err := s.DB.Query(`SELECT id,stream,rule,state,message,triggered_at,recovered_at FROM alert_events ORDER BY triggered_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.AlertEvent
	for rows.Next() {
		var e model.AlertEvent
		var triggered, recovered string
		var recovNull sql.NullString
		if err := rows.Scan(&e.ID, &e.Stream, &e.Rule, &e.State, &e.Message, &triggered, &recovNull); err != nil {
			return nil, err
		}
		_ = recovered
		e.TriggeredAt, _ = time.Parse(time.RFC3339, triggered)
		if recovNull.Valid {
			t, _ := time.Parse(time.RFC3339, recovNull.String)
			e.RecoveredAt = &t
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) AddEvent(e *model.AlertEvent) error {
	var recov any
	if e.RecoveredAt != nil {
		recov = e.RecoveredAt.UTC().Format(time.RFC3339)
	}
	res, err := s.DB.Exec(`INSERT INTO alert_events(stream,rule,state,message,triggered_at,recovered_at) VALUES(?,?,?,?,?,?)`,
		e.Stream, e.Rule, e.State, e.Message, e.TriggeredAt.UTC().Format(time.RFC3339), recov)
	if err != nil {
		return err
	}
	e.ID, _ = res.LastInsertId()
	return nil
}

func (s *Store) UpdateEventRecovery(id int64, at time.Time) error {
	_, err := s.DB.Exec(`UPDATE alert_events SET state='recovered',recovered_at=? WHERE id=?`, at.UTC().Format(time.RFC3339), id)
	return err
}

// ---- Users / settings / logs ----

func (s *Store) ListUsers() ([]model.User, error) {
	rows, err := s.DB.Query(`SELECT id,username,password_hash,role FROM users`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.User
	for rows.Next() {
		var u model.User
		if err := rows.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) GetUser(username string) (*model.User, error) {
	var u model.User
	err := s.DB.QueryRow(`SELECT id,username,password_hash,role FROM users WHERE username=?`, username).
		Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (s *Store) UpsertUser(u model.User) error {
	_, err := s.DB.Exec(`INSERT INTO users(username,password_hash,role) VALUES(?,?,?)
		ON CONFLICT(username) DO UPDATE SET password_hash=excluded.password_hash,role=excluded.role`,
		u.Username, u.PasswordHash, u.Role)
	return err
}

func (s *Store) ListSettings() ([]model.Setting, error) {
	rows, err := s.DB.Query(`SELECT key,value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Setting
	for rows.Next() {
		var s1 model.Setting
		if err := rows.Scan(&s1.Key, &s1.Value); err != nil {
			return nil, err
		}
		out = append(out, s1)
	}
	return out, rows.Err()
}

func (s *Store) GetSetting(key string) (string, error) {
	var v string
	err := s.DB.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	return v, err
}

func (s *Store) SetSetting(key, value string) error {
	_, err := s.DB.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func (s *Store) ListLogs(limit int) ([]model.OpLog, error) {
	rows, err := s.DB.Query(`SELECT id,at,actor,action,target,detail FROM op_logs ORDER BY at DESC,id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.OpLog
	for rows.Next() {
		var l model.OpLog
		var at string
		if err := rows.Scan(&l.ID, &at, &l.Actor, &l.Action, &l.Target, &l.Detail); err != nil {
			return nil, err
		}
		l.At, _ = time.Parse(time.RFC3339, at)
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Store) AddLog(actor, action, target, detail string) error {
	_, err := s.DB.Exec(`INSERT INTO op_logs(at,actor,action,target,detail) VALUES(?,?,?,?,?)`,
		time.Now().UTC().Format(time.RFC3339), actor, action, target, detail)
	return err
}

// ---- Samples（告警采样窗口） ----

func (s *Store) AddSample(stream string, at time.Time, bytes int64, online bool) error {
	_, err := s.DB.Exec(`INSERT OR REPLACE INTO samples(stream,at,bytes_recv,online) VALUES(?,?,?,?)`,
		stream, at.Unix(), bytes, boolInt(online))
	return err
}

func (s *Store) PruneSamples(before time.Time) error {
	_, err := s.DB.Exec(`DELETE FROM samples WHERE at < ?`, before.Unix())
	return err
}

func (s *Store) ListSamples(stream string, since time.Time) ([]model.Sample, error) {
	rows, err := s.DB.Query(`SELECT stream,at,bytes_recv,online FROM samples WHERE stream=? AND at>=? ORDER BY at`, stream, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Sample
	for rows.Next() {
		var m model.Sample
		var online int
		if err := rows.Scan(&m.Stream, &m.At, &m.BytesRecv, &online); err != nil {
			return nil, err
		}
		m.Online = online != 0
		out = append(out, m)
	}
	return out, rows.Err()
}

// ---- 导入导出辅助：直接读取 JSON 数据表 ----

func (s *Store) RawTable(table string) ([]map[string]any, error) {
	// table 只允许白名单，防止注入
	allowed := map[string]bool{"streams": true, "plugins": true, "alert_rules": true,
		"alert_events": true, "users": true, "op_logs": true, "settings": true}
	if !allowed[table] {
		return nil, fmt.Errorf("不允许导出表 %q", table)
	}
	rows, err := s.DB.Query(`SELECT * FROM ` + table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var out []map[string]any
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := map[string]any{}
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				m[c] = string(b)
			} else {
				m[c] = vals[i]
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ExecTx 在事务中执行多条语句，用于原子导入。
func (s *Store) ExecTx(fn func(tx *sql.Tx) error) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ValidateName 校验 stream_name（SP 依赖其作为契约）。
func ValidateName(name string) error {
	if name == "" || len(name) > 64 {
		return fmt.Errorf("流名长度须为 1-64")
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return fmt.Errorf("流名只能包含字母、数字、- 和 _")
	}
	return nil
}

// ParseFields 解析 required_fields JSON 数组。
func ParseFields(s string) []string {
	var out []string
	_ = json.Unmarshal([]byte(s), &out)
	return out
}

// Join 用于调试日志。
func Join(parts ...string) string { return strings.Join(parts, " ") }
