package bridge

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// exeDir 返回 rg 可执行文件所在目录，用于定位随包分发的运行时。
func exeDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(exe)
}

// ResolveNode 找到可用的 Node 运行时。
// 优先级：显式配置（非 "node"）> 包内 runtime/node(.exe) > PATH 中的 node。
// 发布包自带 Node，用户无需安装任何东西。
func ResolveNode(configured string) (string, error) {
	if configured != "" && configured != "node" {
		if _, err := os.Stat(configured); err == nil {
			return configured, nil
		}
	}
	dir := exeDir()
	names := []string{"node"}
	if runtime.GOOS == "windows" {
		names = []string{"node.exe"}
	}
	for _, n := range names {
		for _, sub := range []string{"runtime", filepath.Join("runtime", "node")} {
			p := filepath.Join(dir, sub, n)
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p, nil
			}
		}
	}
	if p, err := exec.LookPath("node"); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("未找到 Node 运行时：发布包内应包含 runtime/node.exe；若使用源码运行请安装 Node.js 22+")
}

// ResolveBrowser 返回随包分发的浏览器路径；没有则返回空串，
// 由 andmu-bridge 自行查找系统 Edge/Chrome。
func ResolveBrowser(configured string) string {
	if configured != "" {
		if _, err := os.Stat(configured); err == nil {
			return configured
		}
	}
	dir := exeDir()
	candidates := []string{
		filepath.Join(dir, "chromium", "chrome.exe"),
		filepath.Join(dir, "chromium", "chrome-win64", "chrome.exe"),
		filepath.Join(dir, "chromium", "msedge.exe"),
		filepath.Join(dir, "chromium", "chrome-linux64", "chrome"),
		filepath.Join(dir, "chromium", "chrome-linux", "chrome"),
		filepath.Join(dir, "chromium-linux64", "chrome"),
	}
	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	return ""
}
