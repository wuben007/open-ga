// Package model 定义 RG 的全部领域数据结构。
package model

import "time"

// Stream 一路流。Name 创建后不可变（SP 依赖此值）。
type Stream struct {
	ID             int64     `json:"id"`
	Name           string    `json:"name"`
	PluginType     string    `json:"plugin_type"`
	SourceTemplate string    `json:"source_template"`
	Enabled        bool      `json:"enabled"`
	GroupID        string    `json:"group_id"`
	Codec          string    `json:"codec"`
	Transcode      bool      `json:"transcode"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// Credential 一条加密凭据。Value 在 API 层永远是密文。
type Credential struct {
	ID             int64  `json:"id"`
	StreamID       int64  `json:"stream_id"`
	FieldKey       string `json:"field_key"`
	EncryptedValue string `json:"encrypted_value"`
	IV             string `json:"iv"`
	KeyVersion     int    `json:"key_version"`
}

// Plugin 源类型注册表条目。
type Plugin struct {
	Type           string `json:"type"`
	Go2rtcSource   string `json:"go2rtc_source"`
	RequiredFields string `json:"required_fields"` // JSON 数组
	Template       string `json:"template"`
	BuiltIn        bool   `json:"built_in"`
}

// AlertRule 告警规则。
type AlertRule struct {
	ID            int64   `json:"id"`
	RuleType      string  `json:"rule_type"`
	Threshold     float64 `json:"threshold"`
	Duration      int     `json:"duration"`       // 秒
	SilencePeriod int     `json:"silence_period"` // 秒
	Enabled       bool    `json:"enabled"`
}

// AlertEvent 告警事件。
type AlertEvent struct {
	ID          int64      `json:"id"`
	Stream      string     `json:"stream"`
	Rule        string     `json:"rule"`
	State       string     `json:"state"` // triggered / recovered
	Message     string     `json:"message"`
	TriggeredAt time.Time  `json:"triggered_at"`
	RecoveredAt *time.Time `json:"recovered_at"`
}

// User 本地账号。
type User struct {
	ID           int64  `json:"id"`
	Username     string `json:"username"`
	PasswordHash string `json:"-"`
	Role         string `json:"role"` // admin / readonly
}

// OpLog 操作日志。
type OpLog struct {
	ID     int64     `json:"id"`
	At     time.Time `json:"at"`
	Actor  string    `json:"actor"`
	Action string    `json:"action"`
	Target string    `json:"target"`
	Detail string    `json:"detail"`
}

// Setting 系统设置（K/V，值为 JSON）。
type Setting struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// StreamStatus 来自 go2rtc /api/streams 的运行时状态。
type StreamStatus struct {
	Name          string    `json:"name"`
	Online        bool      `json:"online"`
	Rate          float64   `json:"rate"` // B/s
	Consumers     int       `json:"consumers"`
	BytesRecv     int64     `json:"bytes_recv"`
	Codec         string    `json:"codec"`
	ProducerState string    `json:"producer_state"`
	LastError     string    `json:"last_error"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Sample 一次采样点，用于告警速率计算。
type Sample struct {
	Stream    string `json:"stream"`
	At        int64  `json:"at"`
	BytesRecv int64  `json:"bytes_recv"`
	Online    bool   `json:"online"`
}

// PushTarget 一路流的推流目标（rtmp:// / rtmps:// 等）。
// 地址里通常带着平台推流码，属于敏感信息，只在管理面接口返回，不进日志。
type PushTarget struct {
	ID        int64     `json:"id"`
	Stream    string    `json:"stream"`
	URL       string    `json:"url"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Snapshot 是导入导出的全量数据载体。凭据在此结构中为明文，
// 仅在加密归档内部出现；落盘前由 backup 包整体加密。
type Snapshot struct {
	Format      string               `json:"format"`  // "rg-snapshot"
	Version     int                  `json:"version"` // 1
	ExportedAt  time.Time            `json:"exported_at"`
	Streams     []Stream             `json:"streams"`
	Credentials []ExportedCredential `json:"credentials"`
	Plugins     []Plugin             `json:"plugins"`
	AlertRules  []AlertRule          `json:"alert_rules"`
	AlertEvents []AlertEvent         `json:"alert_events"`
	Users       []User               `json:"users"`
	OpLogs      []OpLog              `json:"op_logs"`
	Settings    []Setting            `json:"settings"`
}

// ExportedCredential 导出时的凭据（明文值，仅在加密归档内）。
type ExportedCredential struct {
	StreamName string `json:"stream_name"`
	FieldKey   string `json:"field_key"`
	Value      string `json:"value"`
}
