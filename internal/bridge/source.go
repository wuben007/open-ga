package bridge

import "strings"

// NormalizeSource 修正历史上写错的 HLS 源地址。
//
// go2rtc 的源协议注册表里没有 hls，只有 http/https（按 .m3u8 扩展名或
// Content-Type: application/vnd.apple.mpegurl 自动走 HLS 解复用）。
// 早期模板写成 hls://http://127.0.0.1:1985/hls/{mac}/index.m3u8，
// go2rtc 找不到 hls 这个 scheme，注册直接失败，于是 RTSP 一直没输出。
//
// 这里做一次兜底转换，让升级前已存在的流记录也能正常工作。
func NormalizeSource(src string) string {
	src = strings.TrimSpace(src)
	lower := strings.ToLower(src)
	if strings.HasPrefix(lower, "hls://http://") || strings.HasPrefix(lower, "hls://https://") {
		return src[len("hls://"):]
	}
	return src
}
