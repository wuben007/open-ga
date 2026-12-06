//go:build !windows

package bridge

// KillStaleListener 仅 Windows 需要（清理残留 node.exe 占用的插件端口）。
func KillStaleListener(port int) (int, bool) { return 0, false }
