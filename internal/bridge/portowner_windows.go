//go:build windows

package bridge

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// KillStaleListener 结束占用指定端口的残留 node.exe（上一次 rg 异常退出留下的插件）。
// 只处理 node.exe，避免误杀其它程序。返回被结束的 pid。
func KillStaleListener(port int) (int, bool) {
	out, err := exec.Command("netstat", "-ano", "-p", "tcp").Output()
	if err != nil {
		return 0, false
	}
	suffix := ":" + strconv.Itoa(port)
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 5 || f[3] != "LISTENING" || !strings.HasSuffix(f[1], suffix) {
			continue
		}
		pid, err := strconv.Atoi(f[4])
		if err != nil || pid <= 4 {
			continue
		}
		if !isNodeProcess(pid) {
			continue
		}
		if err := exec.Command("taskkill", "/F", "/PID", strconv.Itoa(pid)).Run(); err != nil {
			continue
		}
		return pid, true
	}
	return 0, false
}

func isNodeProcess(pid int) bool {
	out, err := exec.Command("tasklist", "/FI", fmt.Sprintf("PID eq %d", pid), "/FO", "CSV", "/NH").Output()
	if err != nil {
		return false
	}
	return strings.Contains(strings.ToLower(string(out)), "node.exe")
}
