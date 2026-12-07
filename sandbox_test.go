package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPrepareIDESandboxDirSeedsPrefsAndWritesAuthAndProfile(t *testing.T) {
	root := t.TempDir()
	defaultDir := filepath.Join(root, "default-ide")
	if err := os.MkdirAll(filepath.Join(defaultDir, "User"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defaultDir, "User", "settings.json"), []byte(`{"editor.fontSize":15}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defaultDir, "User", "keybindings.json"), []byte(`[{"key":"ctrl+l"}]`), 0o644); err != nil {
		t.Fatal(err)
	}

	sandboxDir := filepath.Join(root, "sandboxes", "ide", "alice@gmail.com")
	creds := agyCreds{
		Email:        "alice@gmail.com",
		AccessToken:  "ya29.sandbox",
		RefreshToken: "1//sandbox-rt",
		IDToken:      fakeIDToken("alice@gmail.com"),
		Expiry:       time.Now().Add(time.Hour),
	}
	prof := newDeviceProfile()

	// 首次初始化全新沙盒：即使 state.vscdb 原本不存在，也必须自动建表、写入凭证、同步 serviceMachineId，并继承 settings.json
	if err := prepareIDESandboxDir(sandboxDir, defaultDir, creds, prof); err != nil {
		t.Fatalf("prepareIDESandboxDir first run: %v", err)
	}

	statePath := filepath.Join(sandboxDir, "User", "globalStorage", "state.vscdb")
	rt, email, err := readStateDB(statePath)
	if err != nil || rt != "1//sandbox-rt" || email != "alice@gmail.com" {
		t.Fatalf("readStateDB = %q %q %v", rt, email, err)
	}
	if gotID, ok := itemValue(t, statePath, "storage.serviceMachineId"); !ok || gotID != prof.DevDeviceID {
		t.Fatalf("state.vscdb serviceMachineId = %q (ok=%v), want %q", gotID, ok, prof.DevDeviceID)
	}
	gotProf, err := readDeviceProfile(filepath.Join(sandboxDir, "User", "globalStorage", "storage.json"))
	if err != nil || gotProf != prof {
		t.Fatalf("readDeviceProfile = %+v %v, want %+v", gotProf, err, prof)
	}
	copiedSettings, err := os.ReadFile(filepath.Join(sandboxDir, "User", "settings.json"))
	if err != nil || string(copiedSettings) != `{"editor.fontSize":15}` {
		t.Fatalf("settings.json not seeded: %q %v", copiedSettings, err)
	}

	// 用户在沙盒内改过自己的 settings.json 后，再次打开沙盒刷新 Token 不应覆盖用户的沙盒内设置
	if err := os.WriteFile(filepath.Join(sandboxDir, "User", "settings.json"), []byte(`{"editor.fontSize":18}`), 0o644); err != nil {
		t.Fatal(err)
	}
	creds2 := creds
	creds2.RefreshToken = "1//sandbox-rt-2"
	if err := prepareIDESandboxDir(sandboxDir, defaultDir, creds2, prof); err != nil {
		t.Fatalf("prepareIDESandboxDir second run: %v", err)
	}
	afterSettings, _ := os.ReadFile(filepath.Join(sandboxDir, "User", "settings.json"))
	if string(afterSettings) != `{"editor.fontSize":18}` {
		t.Fatalf("existing sandbox settings.json must not be overwritten: %s", afterSettings)
	}
	if rt2, _, err := readStateDB(statePath); err != nil || rt2 != "1//sandbox-rt-2" {
		t.Fatalf("token not updated on second run: %q %v", rt2, err)
	}

	// 验证 Antigravity 2.36+ 独立 language_server 所需的 _home/.gemini/jetski-standalone-oauth-token 与 SSH_CONNECTION 环境变量
	standaloneRaw, err := os.ReadFile(filepath.Join(sandboxHomeDir(sandboxDir), ".gemini", "jetski-standalone-oauth-token"))
	if err != nil {
		t.Fatalf("missing standalone oauth token in sandbox _home: %v", err)
	}
	if rtFile, emFile, err := parseCredential(standaloneRaw); err != nil || rtFile != "1//sandbox-rt-2" || emFile != "alice@gmail.com" {
		t.Fatalf("standalone token parse = %q %q %v", rtFile, emFile, err)
	}
	sbEnv := strings.Join(buildIDESandboxEnv([]string{"USERPROFILE=C:\\Old", "HOME=/old"}, sandboxHomeDir(sandboxDir), ""), "\n")
	if !strings.Contains(sbEnv, "SSH_CONNECTION="+keyringBypassSSHMock) || strings.Contains(sbEnv, "C:\\Old") || !strings.Contains(sbEnv, "HOME="+sandboxHomeDir(sandboxDir)) {
		t.Fatalf("unexpected sandbox env:\n%s", sbEnv)
	}
}

func TestResolveMacAppBinaryAndWSLTarget(t *testing.T) {
	root := t.TempDir()

	// 1. 标准 Antigravity IDE.app 包结构
	ideApp := filepath.Join(root, "Antigravity IDE.app")
	macDir1 := filepath.Join(ideApp, "Contents", "MacOS")
	if err := os.MkdirAll(macDir1, 0o755); err != nil {
		t.Fatal(err)
	}
	bin1 := filepath.Join(macDir1, "Antigravity IDE")
	_ = os.WriteFile(filepath.Join(macDir1, "Antigravity Helper"), []byte("helper"), 0o755)
	_ = os.WriteFile(bin1, []byte("main"), 0o755)
	if got := resolveMacAppBinary(ideApp); got != bin1 {
		t.Fatalf("resolveMacAppBinary(.app) = %q, want %q", got, bin1)
	}
	if got := resolveMacAppBinary(bin1); got != bin1 {
		t.Fatalf("resolveMacAppBinary(direct binary) = %q, want %q", got, bin1)
	}

	// 2. 自定义名称包（自动跳过 Helper 挑主程序）
	customApp := filepath.Join(root, "Custom.app")
	macDir2 := filepath.Join(customApp, "Contents", "MacOS")
	_ = os.MkdirAll(macDir2, 0o755)
	_ = os.WriteFile(filepath.Join(macDir2, "Custom Helper (GPU)"), []byte("h"), 0o755)
	bin2 := filepath.Join(macDir2, "CustomMain")
	_ = os.WriteFile(bin2, []byte("m"), 0o755)
	if got := resolveMacAppBinary(customApp); got != bin2 {
		t.Fatalf("resolveMacAppBinary(custom) = %q, want %q", got, bin2)
	}

	// 3. WSL target 解析与代理环境变量替换
	tgt, err := parseTarget("wsl")
	if err != nil || tgt != targetWSL || tgt.label() != "WSL" {
		t.Fatalf("parseTarget(wsl) = %q %v", tgt, err)
	}
	env := buildProxyEnv([]string{"PATH=/usr/bin", "HTTP_PROXY=http://old:1", "https_proxy=http://old:2"}, "socks5://127.0.0.1:10808")
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "http://old:") || !strings.Contains(joined, "HTTPS_PROXY=socks5://127.0.0.1:10808") {
		t.Fatalf("unexpected proxy env:\n%s", joined)
	}

	// 4. WSL /etc/wsl.conf + /etc/passwd 用户解析（覆盖注册表 DefaultUid=0 但 wsl.conf 指定 default=g 的真实场景）
	wslConf := "[boot]\nsystemd=true\n\n[user]\ndefault=g\n"
	passwd := "root:x:0:0:root:/root:/bin/bash\ng:x:1000:1000::/home/g:/bin/bash\n"
	u, h := resolveWSLUserAndHome(wslConf, passwd, 0)
	if u != "g" || h != "/home/g" {
		t.Fatalf("resolveWSLUserAndHome = (%q, %q), want (g, /home/g)", u, h)
	}
	u2, h2 := resolveWSLUserAndHome("", passwd, 0)
	if u2 != "g" || h2 != "/home/g" {
		t.Fatalf("resolveWSLUserAndHome fallback uid 1000 = (%q, %q), want (g, /home/g)", u2, h2)
	}
}

func TestBrowserIdentityStampPreservesUserBookmarks(t *testing.T) {
	profileDir := t.TempDir()
	defaultDir := filepath.Join(profileDir, "Default")
	if err := os.MkdirAll(defaultDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// 预置用户原有的自定义设置与书签
	_ = os.WriteFile(filepath.Join(defaultDir, "Preferences"), []byte(`{"intl":{"accept_languages":"zh-CN"}}`), 0o644)
	_ = os.WriteFile(filepath.Join(defaultDir, "Bookmarks"), []byte(`{
  "checksum": "oldchecksum",
  "roots": {
    "bookmark_bar": {
      "children": [
        { "guid": "11111111-1111-4111-8111-111111111111", "id": "5", "name": "My Docs", "type": "url", "url": "https://docs.google.com/" }
      ],
      "guid": "00000000-0000-4000-a000-000000000004",
      "id": "1",
      "name": "Bookmarks bar",
      "type": "folder"
    }
  },
  "version": 1
}`), 0o644)

	acc := Account{
		Email:     "captain@gmail.com",
		Note:      "美区主号",
		PerksJSON: `{"web_tier":"ULTRA","account_region":"US","family_role":"manager"}`,
	}
	if err := stampBrowserIdentity(profileDir, acc); err != nil {
		t.Fatalf("stampBrowserIdentity: %v", err)
	}
	// 再次执行应原地更新第 1 枚身份签，绝不重复插入，且保留用户书签
	acc.Note = "新备注"
	if err := stampBrowserIdentity(profileDir, acc); err != nil {
		t.Fatalf("stampBrowserIdentity second run: %v", err)
	}

	prefsRaw, err := os.ReadFile(filepath.Join(defaultDir, "Preferences"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prefsRaw), `"show_on_all_tabs": true`) || !strings.Contains(string(prefsRaw), `"accept_languages": "zh-CN"`) || !strings.Contains(string(prefsRaw), `"saved_local_theme":`) {
		t.Fatalf("Preferences missing expected fields: %s", prefsRaw)
	}
	if gotProto := encodeSavedLocalTheme(0xFFE3AB9A); gotProto != "CAAQADoICJrXjv8PEAJIAQ==" {
		t.Fatalf("encodeSavedLocalTheme mismatch: got %q", gotProto)
	}
	winName := buildBrowserWindowName(acc)
	if !strings.Contains(winName, "captain") || !strings.Contains(winName, "Ultra") || !strings.Contains(winName, "新备注") {
		t.Fatalf("unexpected window name: %q", winName)
	}

	bmRaw, err := os.ReadFile(filepath.Join(defaultDir, "Bookmarks"))
	if err != nil {
		t.Fatal(err)
	}
	var bm map[string]any
	if err := json.Unmarshal(bmRaw, &bm); err != nil {
		t.Fatal(err)
	}
	if _, hasChecksum := bm["checksum"]; hasChecksum {
		t.Fatal("stale checksum should be stripped so Chrome recomputes cleanly")
	}
	children := bm["roots"].(map[string]any)["bookmark_bar"].(map[string]any)["children"].([]any)
	if len(children) != 2 {
		t.Fatalf("expected 2 bookmarks (1 identity + 1 user), got %d: %s", len(children), bmRaw)
	}
	first := children[0].(map[string]any)["name"].(string)
	second := children[1].(map[string]any)["name"].(string)
	if !strings.Contains(first, "captain@gmail.com") || !strings.Contains(first, "Ultra") || !strings.Contains(first, "新备注") || second != "My Docs" {
		t.Fatalf("unexpected bookmark order/names: [0]=%q [1]=%q", first, second)
	}

	// 模拟 Chrome 启动后写回 checksum：账号信息未变动时再次调用应保持幂等零写盘，保留 checksum
	bm["checksum"] = "chrome_computed_hash"
	bmWithSum, _ := json.MarshalIndent(bm, "", "  ")
	if err := os.WriteFile(filepath.Join(defaultDir, "Bookmarks"), bmWithSum, 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-10 * time.Second)
	_ = os.Chtimes(filepath.Join(defaultDir, "Preferences"), past, past)
	_ = os.Chtimes(filepath.Join(defaultDir, "Bookmarks"), past, past)

	if err := stampBrowserIdentity(profileDir, acc); err != nil {
		t.Fatalf("stampBrowserIdentity idempotent run: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(defaultDir, "Preferences")); err != nil || !fi.ModTime().Equal(past) {
		t.Fatalf("expected Preferences not to be rewritten when unchanged, got mtime=%v want=%v", fi.ModTime(), past)
	}
	bmAfterRaw, err := os.ReadFile(filepath.Join(defaultDir, "Bookmarks"))
	if err != nil {
		t.Fatal(err)
	}
	var bmAfter map[string]any
	if err := json.Unmarshal(bmAfterRaw, &bmAfter); err != nil {
		t.Fatal(err)
	}
	if bmAfter["checksum"] != "chrome_computed_hash" {
		t.Fatalf("expected unchanged Bookmarks to keep Chrome checksum, got %v", bmAfter["checksum"])
	}
}

func TestBatchOperationsSandboxCacheCleanAndSandboxLogMonitor(t *testing.T) {
	app, h := newShareTestApp(t)

	a1 := Account{Email: "u1@gmail.com", LoginDate: "2026-11-01", RiskDays: 7, Tags: []string{"旧标签"}}
	a2 := Account{Email: "u2@gmail.com", LoginDate: "2026-11-01", RiskDays: 7, Tags: []string{"旧标签", "保留"}}
	if err := app.store.CreateAccount(&a1); err != nil {
		t.Fatal(err)
	}
	if err := app.store.CreateAccount(&a2); err != nil {
		t.Fatal(err)
	}

	// 1. 批量加新标签并移除旧标签
	recTag := doGamPost(t, h, "/api/accounts/batch", map[string]any{
		"ids":         []int64{a1.ID, a2.ID},
		"action":      "tags",
		"add_tags":    []string{"12月批处理"},
		"remove_tags": []string{"旧标签"},
	})
	if recTag.Code != http.StatusOK {
		t.Fatalf("batch tags failed: %s", recTag.Body.String())
	}
	got1, _ := app.store.GetAccount(a1.ID)
	got2, _ := app.store.GetAccount(a2.ID)
	if len(got1.Tags) != 1 || got1.Tags[0] != "12月批处理" || len(got2.Tags) != 2 {
		t.Fatalf("unexpected tags after batch: a1=%v a2=%v", got1.Tags, got2.Tags)
	}

	// 2. 批量设代理
	recProxy := doGamPost(t, h, "/api/accounts/batch", map[string]any{
		"ids":    []int64{a1.ID, a2.ID},
		"action": "proxy",
		"proxy":  "socks5://127.0.0.1:10808",
	})
	if recProxy.Code != http.StatusOK {
		t.Fatalf("batch proxy failed: %s", recProxy.Body.String())
	}
	got1, _ = app.store.GetAccount(a1.ID)
	if got1.Proxy != "socks5://127.0.0.1:10808" {
		t.Fatalf("expected batch proxy set, got %q", got1.Proxy)
	}

	// 3. 沙盒日志监听 + 沙盒缓存清理（保留登录态）
	sbDir := app.ideSandboxDir(a1.Email)
	_ = os.MkdirAll(filepath.Join(sbDir, "Cache"), 0o755)
	_ = os.WriteFile(filepath.Join(sbDir, "Cache", "chunk.bin"), []byte("1234567890"), 0o644)
	_ = os.MkdirAll(filepath.Join(sbDir, "User", "globalStorage"), 0o755)
	_ = os.WriteFile(filepath.Join(sbDir, "User", "globalStorage", "storage.json"), []byte(`{"keep":true}`), 0o644)

	logDir := filepath.Join(sbDir, "logs")
	_ = os.MkdirAll(logDir, 0o755)
	logPath := filepath.Join(logDir, "language_server.log")
	_ = os.WriteFile(logPath, []byte("boot\n"), 0o644)

	cursors := map[string]*serviceLogCursor{}
	app.initSandboxLogCursors(cursors) // 启动时跳过旧日志
	_ = os.WriteFile(logPath, []byte("boot\nERROR: transport error (PermissionDenied, HTTP 403): This service has been disabled in this account for violation of Terms of Service. Error ID: deadbeef-1234\n"), 0o644)
	app.scanServiceLogs(nil, cursors) // 增量识别封号 + Error ID

	afterLog1, _ := app.store.GetAccount(a1.ID)
	afterLog2, _ := app.store.GetAccount(a2.ID)
	if !afterLog1.ServiceDisabled || afterLog1.ServiceErrorID != "deadbeef-1234" || afterLog2.ServiceDisabled {
		t.Fatalf("sandbox log should disable only a1 with errorID: a1=%v(%q) a2=%v", afterLog1.ServiceDisabled, afterLog1.ServiceErrorID, afterLog2.ServiceDisabled)
	}

	recClean := doGamPost(t, h, "/api/sandboxes/clean-cache", map[string]any{})
	if recClean.Code != http.StatusOK || !strings.Contains(recClean.Body.String(), `"cleaned_boxes":1`) {
		t.Fatalf("clean cache unexpected resp: %s", recClean.Body.String())
	}
	if fileExists(filepath.Join(sbDir, "Cache")) || !fileExists(filepath.Join(sbDir, "User", "globalStorage", "storage.json")) {
		t.Fatal("Cache should be removed while User/globalStorage/storage.json is preserved")
	}

	// 4. 批量移出
	recDel := doGamPost(t, h, "/api/accounts/batch", map[string]any{
		"ids":    []int64{a2.ID},
		"action": "delete",
	})
	if recDel.Code != http.StatusOK {
		t.Fatalf("batch delete failed: %s", recDel.Body.String())
	}
	if _, err := app.store.GetAccount(a2.ID); err == nil {
		t.Fatal("a2 should be deleted")
	}
}
