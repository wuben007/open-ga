//go:build !windows

package go2rtc

import (
	"os/exec"
	"syscall"
	"time"
)

func setNoWindow(cmd *exec.Cmd) {
	// Linux 无需特殊处理
}

// terminateProcess 先发 SIGTERM，超时后 SIGKILL。
// 注意：cmd.Wait() 由 Supervisor.Start 启动的 goroutine 独占调用，
// 这里不重复 Wait，避免 "Wait was already called" 错误。
func terminateProcess(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	// 给进程 5 秒体面退出；Start 中的 Wait goroutine 会清理状态。
	timer := time.NewTimer(5 * time.Second)
	go func() {
		<-timer.C
		// 若进程仍在，Kill 是安全的（对已退出进程调用返回错误但无副作用）
		_ = cmd.Process.Kill()
	}()
	return nil
}
