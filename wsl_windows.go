//go:build windows

package main

// Windows 宿主操控 WSL 内的 Antigravity CLI（agy）：
// 采用「注册表 Lxss + \\wsl.localhost 原生文件直连」方案（零后台 wsl.exe 进程、耗时 < 1ms、绝不因 .bashrc/网络脚本卡死超时）：
// 1. 默认 WSL CLI 切号：直接读写 \\wsl.localhost\<Distro>\<Home>\.gemini\ 下的凭据文件，与 Windows 桌面端物理隔离；
// 2. WSL agy 独立沙盒多开：直接准备独立 HOME/.gemini + 独立 installation_id，并在启动脚本中自动清除可能劫持 OAuth 的
//    GEMINI_API_KEY / GOOGLE_GEMINI_BASE_URL，一键拉起 Windows Terminal 专属标签页。

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows/registry"
)

type wslDistroReg struct {
	name       string
	defaultUID uint32
}

func listWSLDistrosFromRegistry() []wslDistroReg {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Lxss`, registry.READ)
	if err != nil {
		return nil
	}
	defer k.Close()

	defGUID, _, _ := k.GetStringValue("DefaultDistribution")
	subNames, err := k.ReadSubKeyNames(-1)
	if err != nil {
		return nil
	}

	readOne := func(guid string) (wslDistroReg, bool) {
		sk, err := registry.OpenKey(k, guid, registry.READ)
		if err != nil {
			return wslDistroReg{}, false
		}
		defer sk.Close()
		name, _, err := sk.GetStringValue("DistributionName")
		if err != nil || strings.TrimSpace(name) == "" {
			return wslDistroReg{}, false
		}
		// 跳过 Docker Desktop 内部数据发行版
		low := strings.ToLower(name)
		if strings.HasPrefix(low, "docker-desktop") {
			return wslDistroReg{}, false
		}
		uidVal, _, _ := sk.GetIntegerValue("DefaultUid")
		return wslDistroReg{name: name, defaultUID: uint32(uidVal)}, true
	}

	var out []wslDistroReg
	seen := map[string]bool{}
	if defGUID != "" {
		if d, ok := readOne(defGUID); ok {
			out = append(out, d)
			seen[strings.ToLower(defGUID)] = true
		}
	}
	for _, guid := range subNames {
		if seen[strings.ToLower(guid)] {
			continue
		}
		if d, ok := readOne(guid); ok {
			out = append(out, d)
		}
	}
	return out
}

func wslUNCPath(uncRoot, linuxPath string) string {
	rel := strings.TrimPrefix(linuxPath, "/")
	return filepath.Join(uncRoot, filepath.FromSlash(rel))
}

func findWSLRoot(distro string) string {
	for _, prefix := range []string{`\\wsl.localhost\`, `\\wsl$\`} {
		root := prefix + distro
		if _, err := os.Stat(filepath.Join(root, "etc", "passwd")); err == nil {
			return root
		}
	}
	return ""
}

func findWSLAgyBin(uncRoot, linuxHome string) string {
	candidates := []string{
		linuxHome + "/.local/bin/agy",
		linuxHome + "/.gemini/antigravity-cli/bin/agy",
		linuxHome + "/.gemini/bin/agy",
		"/usr/local/bin/agy",
		"/usr/bin/agy",
	}
	for _, c := range candidates {
		if _, err := os.Lstat(wslUNCPath(uncRoot, c)); err == nil {
			return c
		}
	}
	return ""
}

func probeWSLImpl() wslProbeResult {
	// 先查注册表 Lxss：未安装任何 WSL 发行版时直接返回，避免每分钟扫描整个 PATH。
	distros := listWSLDistrosFromRegistry()
	if len(distros) == 0 {
		return wslProbeResult{}
	}
	if _, err := exec.LookPath("wsl.exe"); err != nil {
		return wslProbeResult{}
	}
	for _, d := range distros {
		uncRoot := findWSLRoot(d.name)
		if uncRoot == "" {
			continue
		}
		passwdBytes, err := os.ReadFile(filepath.Join(uncRoot, "etc", "passwd"))
		if err != nil {
			continue
		}
		wslConfBytes, _ := os.ReadFile(filepath.Join(uncRoot, "etc", "wsl.conf"))
		user, home := resolveWSLUserAndHome(string(wslConfBytes), string(passwdBytes), d.defaultUID)
		agyBin := findWSLAgyBin(uncRoot, home)
		// 若解析出的用户目录下没装 agy，顺手检查 /root 兜底
		if agyBin == "" && user != "root" {
			if rootBin := findWSLAgyBin(uncRoot, "/root"); rootBin != "" {
				user, home, agyBin = "root", "/root", rootBin
			}
		}
		if agyBin != "" {
			return wslProbeResult{
				installed: true,
				distro:    d.name,
				user:      user,
				home:      home,
				agyBin:    agyBin,
				uncRoot:   uncRoot,
			}
		}
	}
	return wslProbeResult{}
}

// wslCLIRunning 通过检查 WSL 内 agy 最近活跃锁/日志判断是否有活跃会话，避免频繁拉起 wsl.exe 子进程。
func wslCLIRunning(probe wslProbeResult) bool {
	if !probe.installed || probe.uncRoot == "" {
		return false
	}
	presenceDir := wslUNCPath(probe.uncRoot, probe.home+"/.gemini/antigravity-cli/presence")
	entries, err := os.ReadDir(presenceDir)
	if err != nil {
		return false
	}
	cutoff := time.Now().Add(-3 * time.Minute)
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && fi.ModTime().After(cutoff) {
			return true
		}
	}
	return false
}

// activeWSLSandboxSlugs 返回当前在 WSL 沙盒中有近期活跃会话的沙盒目录名集合。
func activeWSLSandboxSlugs(probe wslProbeResult) map[string]bool {
	out := map[string]bool{}
	if !probe.installed || probe.uncRoot == "" {
		return out
	}
	root := wslUNCPath(probe.uncRoot, probe.home+"/.cache/g-manage/wsl-sandboxes")
	boxes, err := os.ReadDir(root)
	if err != nil {
		return out
	}
	cutoff := time.Now().Add(-3 * time.Minute)
	for _, b := range boxes {
		if !b.IsDir() {
			continue
		}
		presDir := filepath.Join(root, b.Name(), ".gemini", "antigravity-cli", "presence")
		entries, err := os.ReadDir(presDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if fi, err := e.Info(); err == nil && fi.ModTime().After(cutoff) {
				out[b.Name()] = true
				break
			}
		}
	}
	return out
}

func readWSLCLICredential(probe wslProbeResult) (refreshToken, email string, err error) {
	if !probe.installed || probe.uncRoot == "" {
		return "", "", errors.New("未检测到可用的 WSL 环境")
	}
	for _, rel := range []string{
		probe.home + "/.gemini/antigravity-cli/antigravity-oauth-token",
		probe.home + "/.gemini/jetski-standalone-oauth-token",
	} {
		raw, err := os.ReadFile(wslUNCPath(probe.uncRoot, rel))
		if err == nil && len(raw) > 0 {
			if rt, em, perr := parseCredential(raw); perr == nil && (rt != "" || em != "") {
				return rt, em, nil
			}
		}
	}
	return "", "", errors.New("WSL 中尚未写入 agy 登录凭据")
}

func writeWSLGeminiCredentials(uncGemDir string, c agyCreds, installID string) error {
	if err := writeFileCredentials(uncGemDir, c, true); err != nil {
		return err
	}
	if installID != "" {
		cliDir := filepath.Join(uncGemDir, "antigravity-cli")
		_ = os.MkdirAll(cliDir, 0o700)
		_ = os.WriteFile(filepath.Join(cliDir, "installation_id"), []byte(installID), 0o644)
	}
	return nil
}

func writeWSLCLICredentials(probe wslProbeResult, c agyCreds, installID string) error {
	if !probe.installed || probe.uncRoot == "" {
		return errors.New("未检测到可用的 WSL 环境")
	}
	uncGemDir := wslUNCPath(probe.uncRoot, probe.home+"/.gemini")
	if err := writeWSLGeminiCredentials(uncGemDir, c, installID); err != nil {
		return fmt.Errorf("写入 WSL 凭据失败：%w", err)
	}
	return nil
}

// launchWSLCLISandbox 通过 \\wsl.localhost 直接准备好沙盒目录与純 LF 启动脚本，随后弹出 Windows Terminal 专属标签页。
func launchWSLCLISandbox(probe wslProbeResult, email string, c agyCreds, installID, proxy string) error {
	if !probe.installed || probe.uncRoot == "" {
		return errors.New("未检测到可用的 WSL 环境")
	}
	slug := profileDirName(email)
	sbLinux := probe.home + "/.cache/g-manage/wsl-sandboxes/" + slug
	sbUNC := wslUNCPath(probe.uncRoot, sbLinux)
	sbGemUNC := filepath.Join(sbUNC, ".gemini")

	if err := writeWSLGeminiCredentials(sbGemUNC, c, installID); err != nil {
		return fmt.Errorf("写入 WSL 沙盒凭据失败：%w", err)
	}

	// 首次创建沙盒时继承原 WSL agy 的 settings.json
	origSettingsUNC := wslUNCPath(probe.uncRoot, probe.home+"/.gemini/antigravity-cli/settings.json")
	copyFileIfMissing(origSettingsUNC, filepath.Join(sbGemUNC, "antigravity-cli", "settings.json"))

	// 写入沙盒元数据文件（均不含敏感动态拼接，供静态启动脚本读取）
	metaFiles := map[string]string{
		"gam_orig_home": probe.home,
		"gam_email":     email,
		"gam_proxy":     proxy,
		"gam_agy_bin":   probe.agyBin,
	}
	for name, val := range metaFiles {
		if err := os.WriteFile(filepath.Join(sbGemUNC, name), []byte(val), 0o600); err != nil {
			return fmt.Errorf("写入沙盒配置 %s 失败：%w", name, err)
		}
	}

	// 注意保持纯 LF (\n) 换行，确保 Linux bash 直接执行不报 \r 错误
	launcherLines := []string{
		"#!/usr/bin/env bash",
		`SB_DIR="$(cd "$(dirname "$0")" && pwd)"`,
		`ORIG_HOME="$(cat "$SB_DIR/.gemini/gam_orig_home" 2>/dev/null || echo "$HOME")"`,
		`EMAIL="$(cat "$SB_DIR/.gemini/gam_email" 2>/dev/null || echo "")"`,
		`RAW_PROXY="$(cat "$SB_DIR/.gemini/gam_proxy" 2>/dev/null || echo "")"`,
		`AGY_BIN="$(cat "$SB_DIR/.gemini/gam_agy_bin" 2>/dev/null || echo "agy")"`,
		"",
		`chmod 700 "$SB_DIR/.gemini" "$SB_DIR/.gemini/antigravity-cli" 2>/dev/null || true`,
		`chmod 600 "$SB_DIR/.gemini/"*oauth* "$SB_DIR/.gemini/antigravity-cli/"*oauth* 2>/dev/null || true`,
		"",
		`for item in .gitconfig .ssh .nvm .npmrc .cargo .local .config; do`,
		`  if [ -e "$ORIG_HOME/$item" ] && [ ! -e "$SB_DIR/$item" ] && [ ! -L "$SB_DIR/$item" ]; then`,
		`    ln -s "$ORIG_HOME/$item" "$SB_DIR/$item" 2>/dev/null || true`,
		`  fi`,
		`done`,
		`if [ -d "$ORIG_HOME/.gemini/antigravity-cli/builtin" ] && [ ! -e "$SB_DIR/.gemini/antigravity-cli/builtin" ]; then`,
		`  ln -s "$ORIG_HOME/.gemini/antigravity-cli/builtin" "$SB_DIR/.gemini/antigravity-cli/builtin" 2>/dev/null || true`,
		`fi`,
		"",
		`export HOME="$SB_DIR"`,
		`export DBUS_SESSION_BUS_ADDRESS=""`,
		`export KEYRING_BACKEND="null"`,
		// 清除用户环境里可能存在的第三方反代 API Key，确保 100% 走当前选中 Google 账号的 OAuth 登录态
		`unset GEMINI_API_KEY GOOGLE_API_KEY GOOGLE_GEMINI_BASE_URL AGY_ADC_AUTH`,
		`export PATH="$(dirname "$AGY_BIN"):$ORIG_HOME/.local/bin:$ORIG_HOME/.gemini/bin:/usr/local/bin:$PATH"`,
		"",
		`apply_wsl_proxy() {`,
		`  local p="$1"`,
		`  [ -z "$p" ] && return 0`,
		`  case "$p" in`,
		`    *://127.0.0.1:*|*://localhost:*)`,
		`      local scheme="${p%%://*}"`,
		`      local rest="${p#*://}"`,
		`      local port="${rest##*:}"`,
		`      port="${port%%/*}"`,
		`      if timeout 0.2 bash -c "</dev/tcp/127.0.0.1/$port" 2>/dev/null; then`,
		`        export HTTP_PROXY="$p" HTTPS_PROXY="$p" ALL_PROXY="$p" http_proxy="$p" https_proxy="$p" all_proxy="$p"`,
		`      else`,
		`        local host_ip`,
		`        host_ip="$(ip route show default 2>/dev/null | awk '{print $3; exit}')"`,
		`        if [ -n "$host_ip" ] && timeout 0.2 bash -c "</dev/tcp/$host_ip/$port" 2>/dev/null; then`,
		`          local rewritten="${scheme}://${host_ip}:${port}"`,
		`          export HTTP_PROXY="$rewritten" HTTPS_PROXY="$rewritten" ALL_PROXY="$rewritten" http_proxy="$rewritten" https_proxy="$rewritten" all_proxy="$rewritten"`,
		`        fi`,
		`      fi`,
		`      ;;`,
		`    *)`,
		`      export HTTP_PROXY="$p" HTTPS_PROXY="$p" ALL_PROXY="$p" http_proxy="$p" https_proxy="$p" all_proxy="$p"`,
		`      ;;`,
		`  esac`,
		`  export NO_PROXY="127.0.0.1,localhost" no_proxy="127.0.0.1,localhost"`,
		`}`,
		"",
		`apply_wsl_proxy "$RAW_PROXY"`,
		`printf '\033]0;agy · %s\007' "$EMAIL"`,
		`printf '\033[1;36m● Antigravity CLI 独立沙盒\033[0m · %s\n' "$EMAIL"`,
		`cd "$ORIG_HOME" 2>/dev/null || true`,
		`"$AGY_BIN" "$@"`,
		`exec "${SHELL:-/bin/bash}" -i`,
		"",
	}
	launcherContent := strings.Join(launcherLines, "\n")
	if err := os.WriteFile(filepath.Join(sbUNC, ".launch-agy.sh"), []byte(launcherContent), 0o700); err != nil {
		return fmt.Errorf("写入 WSL 沙盒启动脚本失败：%w", err)
	}

	launchLinuxScript := sbLinux + "/.launch-agy.sh"
	title := "agy · " + email
	wslArgs := []string{"-d", probe.distro}
	if probe.user != "" {
		wslArgs = append(wslArgs, "-u", probe.user)
	}
	wslArgs = append(wslArgs, "--", "bash", launchLinuxScript)

	if wt, err := exec.LookPath("wt.exe"); err == nil {
		wtArgs := append([]string{"-w", "0", "nt", "--title", title, "--", "wsl.exe"}, wslArgs...)
		return startProcessDetached(wt, wtArgs, nil)
	}
	cmdArgs := append([]string{"/c", "start", title, "wsl.exe"}, wslArgs...)
	return startProcessDetached("cmd.exe", cmdArgs, nil)
}
