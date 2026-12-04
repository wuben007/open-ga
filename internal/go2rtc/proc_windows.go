//go:build windows

package go2rtc

import (
	"os/exec"
	"syscall"
)

// setNoWindow 防止 Windows 服务模式下弹出控制台窗口。
func setNoWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags = syscall.CREATE_NEW_PROCESS_GROUP
	cmd.SysProcAttr.HideWindow = true
}

// terminateProcess 终止进程组。
func terminateProcess(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	// 不给 go2rtc 体面退出时间，直接终止（媒体连接由 go2rtc 自己管理）
	return cmd.Process.Kill()
}
