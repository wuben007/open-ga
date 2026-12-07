package bridge

import "testing"

// go2rtc 没有 hls 源协议，历史配置里的 hls://http:// 前缀会让注册静默失败，
// 表现为 RTSP 地址能连上但没有任何媒体。
func TestNormalizeSourceStripsHLSWrapper(t *testing.T) {
	cases := []struct{ in, want string }{
		{"hls://http://127.0.0.1:1985/hls/AA/index.m3u8", "http://127.0.0.1:1985/hls/AA/index.m3u8"},
		{"HLS://HTTPS://example.com/a.m3u8", "HTTPS://example.com/a.m3u8"},
		{"http://127.0.0.1:1985/hls/AA/index.m3u8", "http://127.0.0.1:1985/hls/AA/index.m3u8"},
		{"rtsp://192.168.1.10/live", "rtsp://192.168.1.10/live"},
		{"  hls://http://x/y.m3u8  ", "http://x/y.m3u8"},
		{"hls://rtsp://x", "hls://rtsp://x"}, // 非 http 的 hls 包装不动，避免误伤
	}
	for _, c := range cases {
		if got := NormalizeSource(c.in); got != c.want {
			t.Errorf("NormalizeSource(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
