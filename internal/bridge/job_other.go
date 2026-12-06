//go:build !windows

package bridge

import "os/exec"

// 非 Windows 平台不做额外处理：容器里 rg 通常是 1 号进程，退出即整个容器结束。
func assignToJob(cmd *exec.Cmd) {}
