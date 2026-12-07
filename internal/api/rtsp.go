package api

import (
	"encoding/json"
	"fmt"
	"net"
)

// RTSPInfo 描述对外拉流信息。前端用它拼出「可直接粘贴到 VLC」的地址，
// 避免以前那种 rtsp://<RG>:8554/xxx 的占位符写法——占位符和缺失的账号密码
// 是 VLC 打不开的两个最常见原因。
type RTSPInfo struct {
	Bind         string `json:"bind"`
	Port         int    `json:"port"`
	Username     string `json:"username"`
	Password     string `json:"password"`
	LoopbackOnly bool   `json:"loopback_only"`
	// LocalURL / LANURLs 保留 {name} 占位符，由前端替换成流名称
	LocalURL string   `json:"local_url"`
	LANURLs  []string `json:"lan_urls"`
}

// rtspInfo 汇总当前 RTSP 监听与鉴权信息。
func (s *Server) rtspInfo() RTSPInfo {
	info := RTSPInfo{
		Bind:         s.cfg.RTSPBind,
		Port:         s.cfg.RTSPPort,
		LoopbackOnly: s.cfg.RTSPLoopbackOnly(),
	}
	if v, err := s.store.GetSetting("rtsp_credentials"); err == nil {
		var c struct{ Username, Password string }
		if json.Unmarshal([]byte(v), &c) == nil {
			info.Username, info.Password = c.Username, c.Password
		}
	}
	auth := ""
	if info.Username != "" {
		auth = info.Username + ":" + info.Password + "@"
	}
	info.LocalURL = fmt.Sprintf("rtsp://%s127.0.0.1:%d/{name}", auth, info.Port)
	for _, ip := range lanIPv4() {
		info.LANURLs = append(info.LANURLs, fmt.Sprintf("rtsp://%s%s:%d/{name}", auth, ip, info.Port))
	}
	return info
}

// lanIPv4 返回本机可用的局域网 IPv4 地址（排除回环、未启用、链路本地）。
// 取不到就返回空，前端会退回本机地址。
func lanIPv4() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipnet.IP.To4()
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			out = append(out, ip.String())
		}
	}
	return out
}
