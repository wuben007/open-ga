package alert

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"rg/internal/go2rtc"
	"rg/internal/model"
	"rg/internal/store"
)

type fakeNotifier struct{ events []model.AlertEvent }

func (f *fakeNotifier) Notify(e model.AlertEvent) error {
	f.events = append(f.events, e)
	return nil
}

// TestNoDataAlertWithZeroConsumers 验证 FR-4.2 的关键修复：
// 没有消费者时，流断仍须告警（旧逻辑要求 consumers>0，会漏报）。
func TestNoDataAlertWithZeroConsumers(t *testing.T) {
	var response string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, response)
	}))
	defer server.Close()

	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// 缩短规则持续时间便于测试
	_ = s.UpsertRule(model.AlertRule{RuleType: "no_data", Duration: 1, SilencePeriod: 60, Enabled: true})
	_ = s.UpsertRule(model.AlertRule{RuleType: "offline", Duration: 99, SilencePeriod: 60, Enabled: true})
	_ = s.UpsertRule(model.AlertRule{RuleType: "low_rate", Duration: 99, Threshold: 32768, SilencePeriod: 60, Enabled: true})
	_ = s.UpsertRule(model.AlertRule{RuleType: "reconnect", Duration: 99, Threshold: 999, SilencePeriod: 60, Enabled: true})

	n := &fakeNotifier{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := go2rtc.New(server.URL)
	e := New(s, client, n, logger, 100*time.Millisecond, true)

	// 前 4 次采样：字节数持续增长（正常）
	for i := 1; i <= 4; i++ {
		response = jsonStream(1000 * int64(i))
		if err := e.Sample(); err != nil {
			t.Fatal(err)
		}
	}
	// 后续采样：字节数不再增长，且 consumers 始终为空数组
	response = jsonStream(4000)
	// 先触发一次采样开始计时
	if err := e.Sample(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	// 再采样一次，持续时间已满足
	if err := e.Sample(); err != nil {
		t.Fatal(err)
	}

	events, _ := s.ListEvents(100)
	found := false
	for _, ev := range events {
		if ev.Rule == "no_data" && ev.State == "triggered" && ev.Stream == "cam1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("consumers=0 时流断应触发 no_data 告警，实际事件: %+v", events)
	}
	if len(n.events) == 0 {
		t.Fatal("通知未发出")
	}
}

// TestLowRateSkipsZeroRate 验证 FR-4.3：rate==0 不触发 low_rate（由 no_data 负责）。
func TestLowRateSkipsZeroRate(t *testing.T) {
	var response string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, response)
	}))
	defer server.Close()

	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_ = s.UpsertRule(model.AlertRule{RuleType: "no_data", Duration: 999, SilencePeriod: 60, Enabled: false})
	_ = s.UpsertRule(model.AlertRule{RuleType: "offline", Duration: 999, SilencePeriod: 60, Enabled: false})
	_ = s.UpsertRule(model.AlertRule{RuleType: "low_rate", Duration: 1, Threshold: 32768, SilencePeriod: 60, Enabled: true})
	_ = s.UpsertRule(model.AlertRule{RuleType: "reconnect", Duration: 999, Threshold: 999, SilencePeriod: 60, Enabled: false})

	n := &fakeNotifier{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := New(s, go2rtc.New(server.URL), n, logger, 100*time.Millisecond, true)

	response = jsonStream(0)
	for i := 0; i < 8; i++ {
		if err := e.Sample(); err != nil {
			t.Fatal(err)
		}
	}
	events, _ := s.ListEvents(100)
	for _, ev := range events {
		if ev.Rule == "low_rate" {
			t.Fatalf("rate=0 不应触发 low_rate: %+v", ev)
		}
	}
}

func jsonStream(bytes int64) string {
	return `{"cam1":{"producers":[{"id":"p1","state":"live","bytes_recv":` +
		itoa(bytes) + `}],"consumers":[]}}`
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
