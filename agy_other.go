//go:build !windows

package main

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// 非 Windows：保留传统凭据管理器切号为不支持，同时提供 macOS / Unix 下 IDE 独立沙盒多开所需的进程能力。

func credRead(string) ([]byte, error)        { return nil, errUnsupportedOS }
func credWrite(string, string, []byte) error { return errUnsupportedOS }
func listProcesses() ([]procInfo, error)     { return nil, nil }

func closeProcessTrees([]uint32, time.Duration) error { return errUnsupportedOS }
func startProgram(string) error                       { return errUnsupportedOS }

func startProcessDetached(exe string, args []string, env []string) error {
	cmd := exec.Command(exe, args...)
	if len(env) > 0 {
		cmd.Env = env
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

func readSingletonLockPID(userDataDir string) (int, bool) {
	target, err := os.Readlink(filepath.Join(userDataDir, "SingletonLock"))
	if err != nil {
		return 0, false
	}
	idx := strings.LastIndexByte(target, '-')
	if idx < 0 || idx == len(target)-1 {
		return 0, false
	}
	pid, err := strconv.Atoi(target[idx+1:])
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

// electronSandboxRunning 检测指定 --user-data-dir 的 Electron / IDE 实例是否正在运行。
func electronSandboxRunning(userDataDir string) bool {
	sock := filepath.Join(userDataDir, "SingletonSocket")
	if c, err := net.DialTimeout("unix", sock, 150*time.Millisecond); err == nil {
		_ = c.Close()
		return true
	}
	pid, ok := readSingletonLockPID(userDataDir)
	if !ok {
		return false
	}
	if err := syscall.Kill(pid, 0); err != nil {
		return false
	}
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	if err != nil {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(string(out)))
	return strings.Contains(low, "antigravity") || strings.Contains(low, "electron")
}

// stopSandboxDirProcessesPlatform 在 macOS / Unix 下优雅通知指定沙盒进程退出（绝不使用 SIGKILL）。
func stopSandboxDirProcessesPlatform(userDataDir string) error {
	pid, ok := readSingletonLockPID(userDataDir)
	if !ok {
		return nil
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	deadline := time.Now().Add(closeTimeout[targetIDE])
	for time.Now().Before(deadline) {
		if !electronSandboxRunning(userDataDir) {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return nil
}

func linkDirIfMissing(src, dst string) {
	fi, err := os.Stat(src)
	if err != nil || !fi.IsDir() || fileExists(dst) {
		return
	}
	_ = os.MkdirAll(filepath.Dir(dst), 0o755)
	_ = os.Symlink(src, dst)
}

func probeWSLImpl() wslProbeResult                                  { return wslProbeResult{} }
func wslCLIRunning(wslProbeResult) bool                             { return false }
func activeWSLSandboxSlugs(wslProbeResult) map[string]bool          { return nil }
func readWSLCLICredential(wslProbeResult) (string, string, error)   { return "", "", errUnsupportedOS }
func writeWSLCLICredentials(wslProbeResult, agyCreds, string) error { return errUnsupportedOS }
func launchWSLCLISandbox(wslProbeResult, string, agyCreds, string, string) error {
	return errUnsupportedOS
}
