package go2rtc

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNewEmbedded(t *testing.T) {
	c := NewEmbedded()
	if !c.Embedded() {
		t.Fatal("NewEmbedded 应返回进程内模式")
	}
	if c.BaseURL != "" {
		t.Fatalf("进程内模式不应有 BaseURL，得到 %q", c.BaseURL)
	}
}

func TestNewHTTP(t *testing.T) {
	c := New("http://127.0.0.1:1984/")
	if c.Embedded() {
		t.Fatal("New 应返回 HTTP 模式")
	}
	if c.BaseURL != "http://127.0.0.1:1984" {
		t.Fatalf("BaseURL 未正确归一化: %q", c.BaseURL)
	}
}

// TestHTTPAddStreamPath 验证 HTTP 模式使用 go2rtc 真实支持的 PATCH /api/streams。
func TestHTTPAddStreamPath(t *testing.T) {
	var gotMethod, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotQuery = r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := New(srv.URL)
	if err := c.AddStream("cam1", "rtsp://127.0.0.1/live"); err != nil {
		t.Fatalf("AddStream 失败: %v", err)
	}
	if gotMethod != http.MethodPatch {
		t.Fatalf("期望 PATCH，得到 %s", gotMethod)
	}
	if gotQuery != "src=rtsp%3A%2F%2F127.0.0.1%2Flive&name=cam1" {
		t.Fatalf("查询参数不符: %s", gotQuery)
	}
}

func TestHTTPDeleteStreamPath(t *testing.T) {
	var gotMethod, gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := New(srv.URL)
	if err := c.DeleteStream("cam1"); err != nil {
		t.Fatalf("DeleteStream 失败: %v", err)
	}
	if gotMethod != http.MethodDelete || gotPath != "/api/streams" {
		t.Fatalf("期望 DELETE /api/streams，得到 %s %s", gotMethod, gotPath)
	}
	if gotQuery != "src=cam1" {
		t.Fatalf("查询参数不符: %s", gotQuery)
	}
}

func TestEmbeddedStreamsUnmarshal(t *testing.T) {
	// 模拟 go2rtc /api/streams 的真实响应：id 是数字，不是字符串。
	// 回归：id 声明为 string 时 Unmarshal 报错，embeddedStreams 会丢掉整路流，
	// 导致 bytes_recv 恒为 0、界面码率恒显示 0 B。
	payload := map[string]json.RawMessage{
		"cam1": json.RawMessage(`{"producers":[{"id":4,"url":"rtsp://x","state":"live","bytes_recv":1234,"receivers":[{"id":5,"bytes":1234}]}],"consumers":[{"id":3,"protocol":"rtsp+tcp"}]}`),
	}
	out := make(StreamsResponse, len(payload))
	for name, data := range payload {
		var info StreamInfo
		if err := json.Unmarshal(data, &info); err != nil {
			t.Fatal(err)
		}
		out[name] = info
	}
	if len(out["cam1"].Producers) != 1 {
		t.Fatal("producer 解析失败")
	}
	if out["cam1"].Producers[0].BytesRecv != 1234 {
		t.Fatalf("bytes_recv 解析失败: %d", out["cam1"].Producers[0].BytesRecv)
	}
}
