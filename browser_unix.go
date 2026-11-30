//go:build !windows

package main

import (
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// chromeRunning 判断指定 user-data-dir 的 Chrome 是否仍在运行。
// 注意：macOS / Linux 绝不可像 Windows 那样 os.Remove 锁文件（POSIX unlink 会删掉运行中进程的软链）。
// 优先探测 Chrome 监听的 SingletonSocket，再回退校验 SingletonLock 软链里的 PID 与进程名，避免崩溃残留 PID 被其它进程复用造成误判。
func chromeRunning(userDataDir string) bool {
	sock := filepath.Join(userDataDir, "SingletonSocket")
	if c, err := net.DialTimeout("unix", sock, 200*time.Millisecond); err == nil {
		_ = c.Close()
		return true
	}

	pid, _ := singletonLockChromePID(userDataDir)
	return pid > 0
}

func singletonLockChromePID(userDataDir string) (int, string) {
	target, err := os.Readlink(filepath.Join(userDataDir, "SingletonLock"))
	if err != nil {
		return 0, ""
	}
	idx := strings.LastIndexByte(target, '-')
	if idx < 0 || idx == len(target)-1 {
		return 0, ""
	}
	pid, err := strconv.Atoi(target[idx+1:])
	if err != nil || pid <= 0 {
		return 0, ""
	}
	if err := syscall.Kill(pid, 0); err != nil {
		return 0, ""
	}
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	if err != nil {
		return 0, ""
	}
	cmdline := strings.TrimSpace(string(out))
	low := strings.ToLower(cmdline)
	if !strings.Contains(low, "chrome") && !strings.Contains(low, "chromium") {
		return 0, ""
	}
	return pid, cmdline
}

// chromeOwnerProcess 查找持有指定 user-data-dir 的 Chrome 主进程 PID 与完整启动命令行。
func chromeOwnerProcess(userDataDir string) (int, string) {
	cleanDir := filepath.Clean(userDataDir)
	if pid, cmdline := singletonLockChromePID(cleanDir); pid > 0 {
		return pid, cmdline
	}
	// 兜底：若 SingletonSocket 活着但 SingletonLock 软链缺失，扫描主进程命令行精确匹配 --user-data-dir=
	out, err := exec.Command("ps", "-ax", "-o", "pid=,command=").Output()
	if err != nil {
		return 0, ""
	}
	wantFlag := "--user-data-dir=" + cleanDir
	for _, rawLine := range strings.Split(string(out), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.Contains(line, "--type=") {
			continue
		}
		if !matchUserDataDirArg(line, wantFlag) {
			continue
		}
		sp := strings.IndexAny(line, " \t")
		if sp <= 0 {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(line[:sp]))
		if err != nil || pid <= 0 {
			continue
		}
		cmd := strings.TrimSpace(line[sp:])
		low := strings.ToLower(cmd)
		if strings.Contains(low, "chrome") || strings.Contains(low, "chromium") {
			return pid, cmd
		}
	}
	return 0, ""
}

func matchUserDataDirArg(cmdline, wantFlag string) bool {
	idx := strings.Index(cmdline, wantFlag)
	if idx < 0 {
		return false
	}
	after := idx + len(wantFlag)
	if after == len(cmdline) {
		return true
	}
	next := cmdline[after]
	return next == ' ' || next == '\t' || next == '"' || next == '\''
}

func hasDirtyChromeFlags(cmdline string) bool {
	low := strings.ToLower(cmdline)
	return strings.Contains(low, "--remote-debugging-port") ||
		strings.Contains(low, "--headless") ||
		strings.Contains(low, "--enable-automation")
}

func gracefulStopChrome(userDataDir string, pid int, allowForceKill bool) bool {
	if pid <= 0 {
		return true
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	deadline := time.Now().Add(3500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !chromeRunning(userDataDir) && syscall.Kill(pid, 0) != nil {
			_ = os.Remove(filepath.Join(userDataDir, "DevToolsActivePort"))
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	if allowForceKill {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		for i := 0; i < 10; i++ {
			if syscall.Kill(pid, 0) != nil {
				break
			}
			time.Sleep(80 * time.Millisecond)
		}
		_ = os.Remove(filepath.Join(userDataDir, "DevToolsActivePort"))
		return !chromeRunning(userDataDir)
	}
	return !chromeRunning(userDataDir)
}

// retireDirtyChrome 在手动打开浏览器或发起 OAuth 授权前，自动清理旧版遗留的带 --remote-debugging-port / --headless 脏进程，
// 防止新标签页复用带调试端口的驻留 Chrome 进程而触发 Google「此浏览器或应用可能不安全」。
func retireDirtyChrome(userDataDir string) {
	if userDataDir == "" {
		return
	}
	cleanDir := filepath.Clean(userDataDir)
	pid, cmdline := chromeOwnerProcess(cleanDir)
	if pid > 0 && hasDirtyChromeFlags(cmdline) {
		log.Printf("检测到 %s 存在带调试/无头参数的残留 Chrome 进程 (PID %d)，正在优雅退出后干净重开", filepath.Base(cleanDir), pid)
		isHeadless := strings.Contains(strings.ToLower(cmdline), "--headless")
		gracefulStopChrome(cleanDir, pid, isHeadless)
	}
	if !chromeRunning(cleanDir) {
		_ = os.Remove(filepath.Join(cleanDir, "DevToolsActivePort"))
	}
}

// retireIdleBrowser 在后台同步权益前，自动回收两类阻塞进程：
//  1. 异常残留的无头/调试进程；
//  2. macOS 上用户已点左上角红叉（⌘W）关掉全部窗口、仅挂在 Dock 里的无窗口空壳 Chrome 进程。
func retireIdleBrowser(userDataDir string) {
	if userDataDir == "" {
		return
	}
	cleanDir := filepath.Clean(userDataDir)
	pid, cmdline := chromeOwnerProcess(cleanDir)
	if pid <= 0 {
		return
	}
	if hasDirtyChromeFlags(cmdline) {
		log.Printf("清理 %s 残留调试/无头进程 (PID %d)", filepath.Base(cleanDir), pid)
		isHeadless := strings.Contains(strings.ToLower(cmdline), "--headless")
		gracefulStopChrome(cleanDir, pid, isHeadless)
		return
	}
	if runtime.GOOS == "darwin" && !processHasVisibleWindow(pid) {
		log.Printf("macOS 检测到 %s 的 Chrome 已关闭所有窗口（PID %d），自动优雅退出以执行后台同步", filepath.Base(cleanDir), pid)
		gracefulStopChrome(cleanDir, pid, false)
	}
}
