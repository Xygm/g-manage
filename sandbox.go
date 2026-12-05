package main

// IDE 独立沙盒多开（Windows + macOS 双端，同时兼容 Antigravity IDE 与 Antigravity 2.0 Hub）与 WSL agy 独立沙盒终端多开。
// 核心隔离机制：
// 1. --user-data-dir 隔离 Electron 窗口状态、state.vscdb 与 storage.json 设备指纹；
// 2. 注入独立 HOME / USERPROFILE / APPDATA + SSH_CONNECTION 触发 language_server 的 shouldBypassKeyring()，
//    让 v2.36+ 的独立 language_server 直接读取沙盒内的 .gemini/jetski-standalone-oauth-token，
//    彻底绕开 Windows 全局凭据管理器（gemini:antigravity）与 macOS 系统钥匙串，确保多开窗口各自独立登录且绝不互相串号。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type wslProbeResult struct {
	installed bool
	distro    string
	user      string
	home      string
	agyBin    string
	uncRoot   string
}

// resolveWSLUserAndHome 根据 /etc/wsl.conf 的 [user] default 配置与 /etc/passwd 解析 WSL 默认用户名和主目录。
func resolveWSLUserAndHome(wslConfRaw, passwdRaw string, regDefaultUID uint32) (user, home string) {
	inUserSection := false
	wantUser := ""
	for _, rawLine := range strings.Split(strings.ReplaceAll(wslConfRaw, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inUserSection = strings.EqualFold(strings.TrimSpace(line[1:len(line)-1]), "user")
			continue
		}
		if inUserSection {
			k, v, ok := strings.Cut(line, "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "default") {
				wantUser = strings.TrimSpace(v)
				break
			}
		}
	}

	type pwEntry struct {
		name string
		uid  uint32
		home string
	}
	var entries []pwEntry
	for _, rawLine := range strings.Split(strings.ReplaceAll(passwdRaw, "\r\n", "\n"), "\n") {
		parts := strings.Split(strings.TrimSpace(rawLine), ":")
		if len(parts) < 6 || parts[0] == "" || parts[5] == "" {
			continue
		}
		var uid uint32
		_, _ = fmt.Sscanf(parts[2], "%d", &uid)
		entries = append(entries, pwEntry{name: parts[0], uid: uid, home: parts[5]})
	}

	if wantUser != "" {
		for _, e := range entries {
			if e.name == wantUser {
				return e.name, e.home
			}
		}
	}
	for _, e := range entries {
		if e.uid == regDefaultUID {
			// 若注册表 DefaultUid 为 0（root），但存在普通用户（如 uid 1000），继续在下方由调用方按实际 agy 安装位置兜底；此处先记下匹配项
			user, home = e.name, e.home
			if regDefaultUID != 0 {
				return user, home
			}
			break
		}
	}
	// 注册表是 root(0) 且未配 wsl.conf 时，优先检查 uid=1000 普通开发用户，再兜底 root
	for _, e := range entries {
		if e.uid == 1000 {
			return e.name, e.home
		}
	}
	if user != "" {
		return user, home
	}
	return "root", "/root"
}

type wslCachedProbe struct {
	res       wslProbeResult
	expiresAt time.Time
}

const (
	wslProbeTTL          = 60 * time.Second
	keyringBypassSSHMock = "127.0.0.1 1234 127.0.0.1 22"
)

func (a *App) probeWSL() wslProbeResult {
	if runtime.GOOS != "windows" {
		return wslProbeResult{}
	}
	a.sandboxMu.Lock()
	if time.Now().Before(a.wslProbeCache.expiresAt) {
		res := a.wslProbeCache.res
		a.sandboxMu.Unlock()
		return res
	}
	a.sandboxMu.Unlock()

	res := probeWSLImpl()

	a.sandboxMu.Lock()
	a.wslProbeCache = wslCachedProbe{res: res, expiresAt: time.Now().Add(wslProbeTTL)}
	a.sandboxMu.Unlock()
	return res
}

type sandboxEditor struct {
	exe            string // 可执行文件完整路径（macOS 为 .app/Contents/MacOS/<Binary>）
	defaultDataDir string // 本机默认的用户配置目录（首次建沙盒时拷贝 settings.json / keybindings.json）
	extensionsDir  string // 本机已安装的插件目录（通过 --extensions-dir 共享，免重装插件）
}

// resolveMacAppBinary 支持传入 .app 包目录或直接传入包内可执行文件路径。
func resolveMacAppBinary(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	info, err := os.Stat(p)
	if err != nil {
		return ""
	}
	if !info.IsDir() {
		return p
	}
	macOSDir := filepath.Join(p, "Contents", "MacOS")
	for _, name := range []string{"Antigravity IDE", "Antigravity", "Electron"} {
		cand := filepath.Join(macOSDir, name)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	entries, err := os.ReadDir(macOSDir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.IsDir() || strings.Contains(strings.ToLower(e.Name()), "helper") {
			continue
		}
		return filepath.Join(macOSDir, e.Name())
	}
	return ""
}

// locateWindowsSandboxEditor 优先通过配置路径与常见安装目录定位可执行文件，未命中时再扫描进程列表兜底。
func locateWindowsSandboxEditor(st Settings) (sandboxEditor, bool, error) {
	pick := func(procs []procInfo) (sandboxEditor, bool) {
		if ideClient := locateDesktop(targetIDE, st.IDEPath, procs); ideClient.exe != "" {
			return sandboxEditor{exe: ideClient.exe, defaultDataDir: ideClient.dataDir}, false
		}
		if classicClient := locateDesktop(targetClassic, st.ClassicPath, procs); classicClient.exe != "" {
			return sandboxEditor{exe: classicClient.exe, defaultDataDir: classicClient.dataDir}, true
		}
		return sandboxEditor{}, false
	}
	if out, isClassic := pick(nil); out.exe != "" {
		return out, isClassic, nil
	}
	procs, _ := listProcesses()
	if out, isClassic := pick(procs); out.exe != "" {
		return out, isClassic, nil
	}
	return sandboxEditor{}, false, errors.New("没找到 Antigravity 程序，请在「设置」里填写 IDE 程序路径")
}

// locateSandboxEditor 在 Windows 与 macOS 上自动定位可用的 Antigravity 桌面程序（兼容 Antigravity IDE 与 Antigravity 2.0）。
func locateSandboxEditor(st Settings) (sandboxEditor, error) {
	home, _ := os.UserHomeDir()
	var out sandboxEditor
	isClassic := false

	switch runtime.GOOS {
	case "windows":
		var err error
		out, isClassic, err = locateWindowsSandboxEditor(st)
		if err != nil {
			return out, err
		}
	case "darwin":
		type macCand struct {
			path    string
			classic bool
		}
		var cands []macCand
		if st.IDEPath != "" {
			cands = append(cands, macCand{st.IDEPath, false})
		}
		cands = append(cands,
			macCand{"/Applications/Antigravity IDE.app", false},
			macCand{filepath.Join(home, "Applications", "Antigravity IDE.app"), false},
		)
		if st.ClassicPath != "" {
			cands = append(cands, macCand{st.ClassicPath, true})
		}
		cands = append(cands,
			macCand{"/Applications/Antigravity.app", true},
			macCand{filepath.Join(home, "Applications", "Antigravity.app"), true},
		)
		for _, c := range cands {
			if bin := resolveMacAppBinary(c.path); bin != "" {
				out.exe = bin
				isClassic = c.classic
				break
			}
		}
		if out.exe == "" {
			return out, errors.New("没在 /Applications 里找到 Antigravity IDE.app 或 Antigravity.app，请在「设置」里填写程序路径")
		}
		if home != "" {
			appSup := filepath.Join(home, "Library", "Application Support")
			folders := []string{"Antigravity IDE", "Antigravity"}
			if isClassic {
				folders = []string{"Antigravity", "Antigravity IDE"}
			}
			for _, f := range folders {
				if dir := filepath.Join(appSup, f); fileExists(filepath.Join(dir, "User")) || fileExists(filepath.Join(dir, "app_storage.json")) {
					out.defaultDataDir = dir
					break
				}
			}
		}
	default:
		return out, errors.New("当前系统不支持启动桌面 IDE 沙盒")
	}

	if home != "" {
		extFolders := []string{".antigravity-ide", ".antigravity"}
		if isClassic {
			extFolders = []string{".antigravity", ".antigravity-ide"}
		}
		for _, f := range extFolders {
			extDir := filepath.Join(home, f, "extensions")
			if fi, err := os.Stat(extDir); err == nil && fi.IsDir() {
				out.extensionsDir = extDir
				break
			}
		}
	}
	return out, nil
}

func copyFileIfMissing(src, dst string) {
	if src == "" || fileExists(dst) || !fileExists(src) {
		return
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return
	}
	in, err := os.Open(src)
	if err != nil {
		return
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return
	}
	_, _ = io.Copy(out, in)
	_ = out.Close()
}

// seedSandboxEditorPrefs 首次建立该账号的 IDE / Hub 沙盒时，继承本机主编辑器的外观设置与跳过安装向导标记。
func seedSandboxEditorPrefs(sandboxDir, defaultDataDir string) {
	if defaultDataDir != "" {
		for _, name := range []string{"settings.json", "keybindings.json"} {
			copyFileIfMissing(
				filepath.Join(defaultDataDir, "User", name),
				filepath.Join(sandboxDir, "User", name),
			)
		}
	}
	appStoragePath := filepath.Join(sandboxDir, "app_storage.json")
	if !fileExists(appStoragePath) {
		seed := map[string]string{
			"ide-install-wizard-shown": "true",
		}
		if defaultDataDir != "" {
			if raw, err := os.ReadFile(filepath.Join(defaultDataDir, "app_storage.json")); err == nil {
				var srcMap map[string]string
				if json.Unmarshal(raw, &srcMap) == nil {
					for _, k := range []string{"hubSurfaceBackgroundColor", "browserSubagentWebviewUx", "enable-wcv-three-layer-stack"} {
						if v, ok := srcMap[k]; ok {
							seed[k] = v
						}
					}
				}
			}
		}
		if b, err := json.MarshalIndent(seed, "", "  "); err == nil {
			_ = os.WriteFile(appStoragePath, b, 0o644)
		}
	}
}

func sandboxHomeDir(sandboxDir string) string {
	return filepath.Join(sandboxDir, "_home")
}

// prepareSandboxHome 为沙盒子进程构造独立的 HOME / USERPROFILE 目录，写入文件级 OAuth 凭证与独立机器标识，
// 并复用宿主机的 git / ssh / shell 基础配置，确保沙盒内终端与 Agent 工具链开箱可用。
func prepareSandboxHome(sbHome, realHome string, creds agyCreds, profile deviceProfile) error {
	gemDir := filepath.Join(sbHome, ".gemini")
	if err := writeFileCredentials(gemDir, creds, true); err != nil {
		return fmt.Errorf("写入沙盒 .gemini 凭据失败：%w", err)
	}
	for _, sub := range []string{"antigravity", "antigravity-ide", "antigravity-cli"} {
		subDir := filepath.Join(gemDir, sub)
		if err := os.MkdirAll(subDir, 0o700); err != nil {
			return err
		}
		if profile.DevDeviceID != "" {
			_ = os.WriteFile(filepath.Join(subDir, "installation_id"), []byte(profile.DevDeviceID), 0o644)
		}
	}
	// 预建宿主 OS 对应的应用配置子目录，防止 language_server 首次查找报错
	if runtime.GOOS == "windows" {
		_ = os.MkdirAll(filepath.Join(sbHome, "AppData", "Roaming", "Antigravity"), 0o755)
	} else if runtime.GOOS == "darwin" {
		_ = os.MkdirAll(filepath.Join(sbHome, "Library", "Application Support", "Antigravity"), 0o755)
	}

	if realHome != "" {
		for _, f := range []string{".gitconfig", ".npmrc", ".bashrc", ".zshrc", ".profile", ".bash_profile"} {
			copyFileIfMissing(filepath.Join(realHome, f), filepath.Join(sbHome, f))
		}
		linkDirIfMissing(filepath.Join(realHome, ".ssh"), filepath.Join(sbHome, ".ssh"))

		realGem := filepath.Join(realHome, ".gemini")
		for _, f := range []string{"GEMINI.md", "settings.json"} {
			copyFileIfMissing(filepath.Join(realGem, f), filepath.Join(gemDir, f))
		}
		for _, f := range []string{"browserAllowlist.txt", "mcp_config.json"} {
			copyFileIfMissing(filepath.Join(realGem, "antigravity", f), filepath.Join(gemDir, "antigravity", f))
		}
	}
	return nil
}

// prepareIDESandboxDir 为指定账号初始化或刷新独立 IDE / Hub 沙盒目录（同时写入 state.vscdb 与 _home/.gemini 双通道凭据）。
func prepareIDESandboxDir(sandboxDir, defaultDataDir string, creds agyCreds, profile deviceProfile) error {
	if err := os.MkdirAll(filepath.Join(sandboxDir, "User", "globalStorage"), 0o755); err != nil {
		return fmt.Errorf("创建沙盒目录失败：%w", err)
	}
	seedSandboxEditorPrefs(sandboxDir, defaultDataDir)
	if profile.DevDeviceID != "" {
		_ = os.WriteFile(filepath.Join(sandboxDir, "machineid"), []byte(profile.DevDeviceID), 0o644)
	}
	d := desktopClient{target: targetIDE, dataDir: sandboxDir}
	if err := injectStateDB(d.statePath(), creds); err != nil {
		return fmt.Errorf("写入沙盒登录状态失败：%w", err)
	}
	if err := applyDeviceProfile(d, profile); err != nil {
		return fmt.Errorf("写入沙盒设备指纹失败：%w", err)
	}
	realHome, _ := os.UserHomeDir()
	if err := prepareSandboxHome(sandboxHomeDir(sandboxDir), realHome, creds, profile); err != nil {
		return err
	}
	return nil
}

func buildProxyEnv(base []string, proxy string) []string {
	if proxy == "" {
		return base
	}
	skip := map[string]bool{
		"http_proxy": true, "https_proxy": true, "all_proxy": true, "no_proxy": true,
	}
	out := make([]string, 0, len(base)+8)
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if skip[strings.ToLower(k)] {
			continue
		}
		out = append(out, kv)
	}
	return append(out,
		"HTTP_PROXY="+proxy,
		"HTTPS_PROXY="+proxy,
		"ALL_PROXY="+proxy,
		"http_proxy="+proxy,
		"https_proxy="+proxy,
		"all_proxy="+proxy,
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
	)
}

// buildIDESandboxEnv 构造隔离的环境变量：
// 通过 SSH_CONNECTION 激活 language_server 内置的 shouldBypassKeyring()，强制其读写沙盒 _home/.gemini 下的文件凭据，
// 避免读取或覆盖 Windows 全局凭据管理器（gemini:antigravity）与 macOS 系统钥匙串。
func buildIDESandboxEnv(base []string, sbHome, proxy string) []string {
	skip := map[string]bool{
		"home":                     true,
		"userprofile":              true,
		"homedrive":                true,
		"homepath":                 true,
		"appdata":                  true,
		"ssh_connection":           true,
		"dbus_session_bus_address": true,
		"keyring_backend":          true,
	}
	out := make([]string, 0, len(base)+12)
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if skip[strings.ToLower(k)] {
			continue
		}
		out = append(out, kv)
	}
	out = append(out,
		"HOME="+sbHome,
		"SSH_CONNECTION="+keyringBypassSSHMock,
		"DBUS_SESSION_BUS_ADDRESS=",
		"KEYRING_BACKEND=null",
	)
	if runtime.GOOS == "windows" {
		out = append(out,
			"USERPROFILE="+sbHome,
			"APPDATA="+filepath.Join(sbHome, "AppData", "Roaming"),
		)
		if vol := filepath.VolumeName(sbHome); vol != "" {
			out = append(out,
				"HOMEDRIVE="+vol,
				"HOMEPATH="+strings.TrimPrefix(sbHome, vol),
			)
		}
	}
	return buildProxyEnv(out, proxy)
}

func (a *App) ideSandboxDir(email string) string {
	return filepath.Join(a.dataDir, "sandboxes", "ide", profileDirName(email))
}

func (a *App) launchIDESandbox(ctx context.Context, acc Account) (alreadyRunning bool, warning string, err error) {
	if acc.RefreshToken == "" {
		return false, "", fmt.Errorf("%s 还没授权，先点「授权」", acc.Email)
	}
	st, err := a.store.GetSettings()
	if err != nil {
		return false, "", err
	}
	ed, err := locateSandboxEditor(st)
	if err != nil {
		return false, "", err
	}

	sandboxDir := a.ideSandboxDir(acc.Email)
	proxy := proxyFor(acc, st)

	a.sandboxMu.Lock()
	running := electronSandboxRunning(sandboxDir)
	if !running {
		creds, ferr := a.freshCreds(ctx, acc, st)
		if ferr != nil {
			a.sandboxMu.Unlock()
			return false, "", ferr
		}
		profile, perr := a.deviceProfileFor(acc)
		if perr != nil {
			a.sandboxMu.Unlock()
			return false, "", perr
		}
		if ierr := prepareIDESandboxDir(sandboxDir, ed.defaultDataDir, creds, profile); ierr != nil {
			a.sandboxMu.Unlock()
			return false, "", ierr
		}
	}
	a.sandboxMu.Unlock()

	args := []string{"--user-data-dir=" + sandboxDir}
	if ed.extensionsDir != "" {
		args = append(args, "--extensions-dir="+ed.extensionsDir)
	}
	if !running {
		args = append(args, "--new-window")
	}
	if proxy != "" {
		args = append(args, "--proxy-server="+proxy)
	}
	env := buildIDESandboxEnv(os.Environ(), sandboxHomeDir(sandboxDir), proxy)
	if err := startProcessDetached(ed.exe, args, env); err != nil {
		return running, "", fmt.Errorf("启动沙盒 IDE 失败：%w", err)
	}
	if !running {
		_ = a.store.SetSwitchedAt(acc.ID, time.Now().Unix())
		a.logEvent(acc.ID, acc.Email, eventSandbox, levelInfo, "启动独立 IDE 沙盒", "已拉起隔离沙盒窗口")
		log.Printf("已为 %s 启动独立沙盒 IDE（%s）", acc.Email, sandboxDir)
	} else {
		a.logEvent(acc.ID, acc.Email, eventSandbox, levelInfo, "唤醒独立 IDE 沙盒", "目标沙盒已在运行")
	}
	return running, warning, nil
}

func (a *App) openAccountIDESandbox(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	acc, err := a.store.GetAccount(id)
	if err != nil {
		writeErr(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	alreadyRunning, warning, err := a.launchIDESandbox(ctx, acc)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"email":           acc.Email,
		"already_running": alreadyRunning,
		"warning":         warning,
	})
}

func (a *App) openAccountWSLSandbox(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	acc, err := a.store.GetAccount(id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if acc.RefreshToken == "" {
		writeErr(w, fmt.Errorf("%s 还没授权，先点「授权」", acc.Email))
		return
	}
	st, err := a.store.GetSettings()
	if err != nil {
		writeErr(w, err)
		return
	}
	probe := a.probeWSL()
	if !probe.installed {
		writeErr(w, errors.New("未检测到可用的 WSL 或 WSL 内未安装 agy 命令行"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	creds, err := a.freshCreds(ctx, acc, st)
	if err != nil {
		writeErr(w, err)
		return
	}
	profile, err := a.deviceProfileFor(acc)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := launchWSLCLISandbox(probe, acc.Email, creds, profile.DevDeviceID, proxyFor(acc, st)); err != nil {
		writeErr(w, err)
		return
	}
	_ = a.store.SetSwitchedAt(acc.ID, time.Now().Unix())
	a.logEvent(acc.ID, acc.Email, eventSandbox, levelInfo, "启动独立 WSL 沙盒", "已拉起隔离 WSL agy 终端")
	log.Printf("已为 %s 启动独立 WSL agy 沙盒终端", acc.Email)
	writeJSON(w, http.StatusOK, map[string]any{
		"email": acc.Email,
	})
}

// activeSandboxSlugs 返回当前正在运行的 IDE 沙盒目录名集合与近期活跃的 WSL 沙盒目录名集合。
func (a *App) activeSandboxSlugs() (ideSlugs, wslSlugs map[string]bool) {
	ideSlugs = map[string]bool{}
	ideRoot := filepath.Join(a.dataDir, "sandboxes", "ide")
	if entries, err := os.ReadDir(ideRoot); err == nil {
		for _, e := range entries {
			if e.IsDir() && electronSandboxRunning(filepath.Join(ideRoot, e.Name())) {
				ideSlugs[e.Name()] = true
			}
		}
	}
	if runtime.GOOS == "windows" {
		if probe := a.probeWSL(); probe.installed {
			wslSlugs = activeWSLSandboxSlugs(probe)
		}
	}
	return ideSlugs, wslSlugs
}

func dirSizeBytes(path string) int64 {
	var total int64
	_ = filepath.WalkDir(path, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			total += fi.Size()
		}
		return nil
	})
	return total
}

var sandboxTransientDirs = []string{
	"Cache",
	"Code Cache",
	"GPUCache",
	"GPUPersistentCache",
	"DawnGraphiteCache",
	"DawnWebGPUCache",
	"GrShaderCache",
	"ShaderCache",
	"Crashpad",
	"blob_storage",
	filepath.Join("Service Worker", "CacheStorage"),
	filepath.Join("Service Worker", "ScriptCache"),
}

func cleanSandboxCacheInRoot(root string) (cleanedBoxes, skippedRunning int, freedBytes int64, err error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, 0, nil
	}
	if err != nil {
		return 0, 0, 0, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		sbDir := filepath.Join(root, e.Name())
		if electronSandboxRunning(sbDir) {
			skippedRunning++
			continue
		}
		var boxFreed int64
		for _, rel := range sandboxTransientDirs {
			target := filepath.Join(sbDir, rel)
			if fi, statErr := os.Stat(target); statErr == nil && fi.IsDir() {
				sz := dirSizeBytes(target)
				if os.RemoveAll(target) == nil {
					boxFreed += sz
				}
			}
		}
		if boxFreed > 0 {
			cleanedBoxes++
			freedBytes += boxFreed
		}
	}
	return cleanedBoxes, skippedRunning, freedBytes, nil
}

// cleanSandboxCache 清理所有未在运行的 IDE 沙盒（含多槽位 slots 与旧按号 ide 目录）中的浏览器/GPU 运行缓存，保留登录态、设备指纹与全部历史对话。
func (a *App) cleanSandboxCache(w http.ResponseWriter, r *http.Request) {
	roots := []string{
		filepath.Join(a.dataDir, "sandboxes", sandboxSlotsDirName),
		filepath.Join(a.dataDir, "sandboxes", "ide"),
	}
	cleanedBoxes := 0
	skippedRunning := 0
	var freedBytes int64

	a.sandboxMu.Lock()
	defer a.sandboxMu.Unlock()

	for _, root := range roots {
		c, s, f, err := cleanSandboxCacheInRoot(root)
		if err != nil {
			writeErr(w, err)
			return
		}
		cleanedBoxes += c
		skippedRunning += s
		freedBytes += f
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"cleaned_boxes":   cleanedBoxes,
		"skipped_running": skippedRunning,
		"freed_bytes":     freedBytes,
	})
}
