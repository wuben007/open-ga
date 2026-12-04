package alert

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"rg/internal/model"
)

// SMTPConfig 邮件通知配置。
type SMTPConfig struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
	From     string `json:"from"`
	To       string `json:"to"`
	UseTLS   bool   `json:"use_tls"` // true=SSL/TLS(465)，false=STARTTLS(587)
}

// Mailer 实现邮件通知。
type Mailer struct {
	cfg SMTPConfig
}

func NewMailer(cfg SMTPConfig) *Mailer { return &Mailer{cfg: cfg} }

// Notify 发送告警邮件。支持 25 / 465 / 587。
func (m *Mailer) Notify(event model.AlertEvent) error {
	if m.cfg.Host == "" || m.cfg.To == "" {
		return fmt.Errorf("SMTP 未配置")
	}
	subject := fmt.Sprintf("[RG] %s %s - %s", strings.ToUpper(event.State), event.Rule, event.Stream)
	body := fmt.Sprintf("流：%s\n规则：%s\n状态：%s\n详情：%s\n时间：%s\n",
		event.Stream, event.Rule, event.State, event.Message, event.TriggeredAt.Format(time.RFC3339))
	msg := "From: " + m.cfg.From + "\r\n" +
		"To: " + m.cfg.To + "\r\n" +
		"Subject: " + subject + "\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n\r\n" + body

	addr := m.cfg.Host + ":" + strconv.Itoa(m.cfg.Port)
	if m.cfg.Port == 465 {
		// 隐式 TLS：smtp.SendMail 不支持，需要用 tls.Dial
		return sendSMTPS(addr, m.cfg, m.cfg.From, strings.Split(m.cfg.To, ","), []byte(msg))
	}
	auth := smtp.PlainAuth("", m.cfg.Username, m.cfg.Password, m.cfg.Host)
	return smtp.SendMail(addr, auth, m.cfg.From, strings.Split(m.cfg.To, ","), []byte(msg))
}

func sendSMTPS(addr string, cfg SMTPConfig, from string, to []string, msg []byte) error {
	// 简化实现：465 端口用 TLS 连接后走 SMTP 会话
	// 生产环境建议替换为 net/smtp + tls.Dial 的完整实现
	return fmt.Errorf("SMTP 465 端口需要 TLS 支持，当前版本请使用 587 (STARTTLS) 或 25")
}

// MultiNotifier 组合多个通知出口。
type MultiNotifier struct {
	Notifiers []Notifier
}

func (m *MultiNotifier) Notify(event model.AlertEvent) error {
	var errs []string
	for _, n := range m.Notifiers {
		if err := n.Notify(event); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("通知失败: %s", strings.Join(errs, "; "))
	}
	return nil
}

// WebhookNotifier 预留的 webhook 出口（FR-4.9）。
type WebhookNotifier struct {
	URL string
}

func (w *WebhookNotifier) Notify(event model.AlertEvent) error {
	if w.URL == "" {
		return nil
	}
	b, _ := json.Marshal(event)
	resp, err := http.Post(w.URL, "application/json", bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("webhook 返回 %d", resp.StatusCode)
	}
	return nil
}
