package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFindUserDataDirPIDsTargetsOnlyRequestedSlot(t *testing.T) {
	exe := `C:\Programs\Antigravity\Antigravity.exe`
	slot1 := `D:\Antigravity Tools\g-manage\dist\data\sandboxes\slots\slot-1`
	slot2 := `D:\Antigravity Tools\g-manage\dist\data\sandboxes\slots\slot-2`
	procs := []procInfo{
		{pid: 100, ppid: 1, exe: exe, cmdLine: `"` + exe + `"`},
		{pid: 101, ppid: 100, exe: exe, cmdLine: `"` + exe + `" --type=renderer --user-data-dir="C:\Users\u\AppData\Roaming\Antigravity"`},
		{pid: 200, ppid: 1, exe: exe, cmdLine: `"` + exe + `" "--user-data-dir=` + slot1 + `" --new-window`},
		{pid: 201, ppid: 200, exe: exe, cmdLine: `"` + exe + `" --type=renderer --user-data-dir="` + slot1 + `"`},
		{pid: 202, ppid: 200, exe: "", cmdLine: ""},
		{pid: 203, ppid: 202, exe: exe, cmdLine: `"` + exe + `" --import=file:///D:/Antigravity%20Tools/g-manage/dist/data/sandboxes/slots/slot-1/_home/main.mjs`},
		{pid: 300, ppid: 1, exe: exe, cmdLine: `"` + exe + `" "--user-data-dir=` + slot2 + `" --new-window`},
		{pid: 301, ppid: 300, exe: exe, cmdLine: `"` + exe + `" --type=renderer --user-data-dir="` + slot2 + `"`},
	}
	got1 := findUserDataDirPIDs(slot1, procs)
	if !slices.Equal(got1, []uint32{200}) {
		t.Fatalf("findUserDataDirPIDs(slot1) = %v, want [200]", got1)
	}
	got2 := findUserDataDirPIDs(slot2, procs)
	if !slices.Equal(got2, []uint32{300}) {
		t.Fatalf("findUserDataDirPIDs(slot2) = %v, want [300]", got2)
	}
}

func doGamReq(t *testing.T, h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Host = "127.0.0.1:17800"
	req.Header.Set("X-Requested-With", "gam")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func setupSlotTestEnv(t *testing.T, hostHome, defaultData string) (*App, http.Handler, map[string]bool, *[]string) {
	t.Helper()
	app, h := newShareTestApp(t)
	origHome, origRun, origLoc := cloneHostHomeDirFn, cloneSandboxRunningFn, cloneLocateEditorFn
	origStart, origCreds, origStop := cloneStartDetachedFn, cloneFreshCredsFn, stopSandboxDirProcessesFn
	t.Cleanup(func() {
		cloneHostHomeDirFn, cloneSandboxRunningFn, cloneLocateEditorFn = origHome, origRun, origLoc
		cloneStartDetachedFn, cloneFreshCredsFn, stopSandboxDirProcessesFn = origStart, origCreds, origStop
	})

	runningMap := map[string]bool{}
	var stoppedDirs []string
	cloneHostHomeDirFn = func() (string, error) { return hostHome, nil }
	cloneSandboxRunningFn = func(dir string) bool { return runningMap[filepath.Clean(dir)] }
	cloneLocateEditorFn = func(Settings) (sandboxEditor, error) {
		return sandboxEditor{exe: "/fake/Antigravity", defaultDataDir: defaultData}, nil
	}
	cloneStartDetachedFn = func(_ string, args []string, _ []string) error {
		for _, a := range args {
			if strings.HasPrefix(a, "--user-data-dir=") {
				runningMap[filepath.Clean(strings.TrimPrefix(a, "--user-data-dir="))] = true
			}
		}
		return nil
	}
	stopSandboxDirProcessesFn = func(dir string) error {
		clean := filepath.Clean(dir)
		stoppedDirs = append(stoppedDirs, clean)
		runningMap[clean] = false
		return nil
	}
	cloneFreshCredsFn = func(_ *App, _ context.Context, acc Account, _ Settings) (agyCreds, error) {
		return agyCreds{
			Email: acc.Email, AccessToken: "ya29." + acc.Email, RefreshToken: acc.RefreshToken,
			IDToken: fakeIDToken(acc.Email), Expiry: time.Now().Add(time.Hour),
		}, nil
	}
	return app, h, runningMap, &stoppedDirs
}

func seedSlotTestAccounts(t *testing.T, app *App) (Account, Account, Account) {
	t.Helper()
	a := Account{Email: "alpha@gmail.com", LoginDate: "2026-01-01", RiskDays: 7, PwdChangedDate: "2026-01-10", RefreshToken: "1//rt-a", QuotaJSON: quotaJSON("PRO", 0.4, 0.4)}
	b := Account{Email: "beta@gmail.com", LoginDate: "2026-01-01", RiskDays: 7, PwdChangedDate: "2026-01-10", RefreshToken: "1//rt-b", QuotaJSON: quotaJSON("PRO", 0.6, 0.6)}
	c := Account{Email: "ultra@gmail.com", LoginDate: "2026-01-01", RiskDays: 7, PwdChangedDate: "2026-01-10", RefreshToken: "1//rt-c", QuotaJSON: quotaJSON("ULTRA", 0.95, 0.95)}
	for _, ptr := range []*Account{&a, &b, &c} {
		if err := app.store.CreateAccount(ptr); err != nil {
			t.Fatal(err)
		}
	}
	return a, b, c
}

func assertSlotCredsAndConversations(t *testing.T, slotDir string, want Account, convFiles ...string) {
	t.Helper()
	for _, p := range convFiles {
		if !fileExists(p) {
			t.Fatalf("conversation file lost after account switch: %s", p)
		}
	}
	rt, email, err := readStateDB(filepath.Join(slotDir, "User", "globalStorage", "state.vscdb"))
	if err != nil || rt != want.RefreshToken || email != want.Email {
		t.Fatalf("slot state.vscdb = (%q, %q, %v), want %q", rt, email, err, want.Email)
	}
	tokenRaw, _ := os.ReadFile(filepath.Join(sandboxHomeDir(slotDir), ".gemini", "jetski-standalone-oauth-token"))
	if rtFile, emFile, err := parseCredential(tokenRaw); err != nil || rtFile != want.RefreshToken || emFile != want.Email {
		t.Fatalf("slot standalone token = (%q, %q, %v), want %q", rtFile, emFile, err, want.Email)
	}
}

func TestSandboxSlotCreateCloneSwitchPreservesConversations(t *testing.T) {
	root := t.TempDir()
	hostHome := filepath.Join(root, "host")
	defaultData := filepath.Join(root, "default")
	now := time.Now().Truncate(time.Second)
	writeFileWithTime(t, filepath.Join(hostHome, ".gemini", "antigravity", "conversations", "main-c1.pb"), []byte("main-chat"), now)
	writeFileWithTime(t, filepath.Join(defaultData, appStorageFileName), []byte(`{"projectsOrder":["/proj/main"]}`), now)

	app, h, runningMap, stoppedDirs := setupSlotTestEnv(t, hostHome, defaultData)
	accA, accB, accC := seedSlotTestAccounts(t, app)

	// 1. 缺 CSRF 头拦截 403
	badReq := httptest.NewRequest(http.MethodPost, "/api/sandboxes", strings.NewReader(`{"account_id":1}`))
	badReq.Host = "127.0.0.1:17800"
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF header got %d, want 403", badRec.Code)
	}

	// 2. 复制主会话新建沙盒 1（绑定 accA）
	recCreate := doGamReq(t, h, http.MethodPost, "/api/sandboxes", map[string]any{
		"account_id": accA.ID, "clone_from_main": true,
	})
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("create slot = %d %s", recCreate.Code, recCreate.Body.String())
	}
	var created createSandboxSlotResponse
	_ = json.Unmarshal(recCreate.Body.Bytes(), &created)
	if created.Slot.Name != "沙盒 1" || created.ClonedConversations != 1 || !created.Slot.Running {
		t.Fatalf("unexpected created slot: %+v", created)
	}

	// 3. 在沙盒 1 内产生新对话，并另建独立沙盒 2
	slot1Dir := app.sandboxSlotDir(created.Slot.Slug)
	inSlotChat := filepath.Join(sandboxAntigravityDir(slot1Dir), "conversations", "in-slot-chat.pb")
	writeFileWithTime(t, inSlotChat, []byte("continued-in-slot"), now.Add(time.Minute))

	recCreate2 := doGamReq(t, h, http.MethodPost, "/api/sandboxes", map[string]any{
		"account_id": accC.ID, "clone_from_main": false,
	})
	if recCreate2.Code != http.StatusCreated {
		t.Fatalf("create slot 2 = %d %s", recCreate2.Code, recCreate2.Body.String())
	}
	var created2 createSandboxSlotResponse
	_ = json.Unmarshal(recCreate2.Body.Bytes(), &created2)
	slot2Dir := app.sandboxSlotDir(created2.Slot.Slug)

	// 4. 在沙盒 1 内切号到 accB：只停沙盒 1（不动沙盒 2），保留全部对话并更新凭据为 accB
	recSwitch := doGamReq(t, h, http.MethodPost, "/api/sandboxes/1/switch", map[string]any{"account_id": accB.ID})
	if recSwitch.Code != http.StatusOK {
		t.Fatalf("switch slot 1 = %d %s", recSwitch.Code, recSwitch.Body.String())
	}
	if !runningMap[filepath.Clean(slot2Dir)] || len(*stoppedDirs) != 1 || (*stoppedDirs)[0] != filepath.Clean(slot1Dir) {
		t.Fatalf("unexpected stop isolation: slot2Running=%v stopped=%v", runningMap[filepath.Clean(slot2Dir)], *stoppedDirs)
	}
	assertSlotCredsAndConversations(t, slot1Dir, accB,
		filepath.Join(sandboxAntigravityDir(slot1Dir), "conversations", "main-c1.pb"), inSlotChat)

	// 5. 一键换号接力（next=true）自动选出最高额度的 accC (ULTRA)
	recNext := doGamReq(t, h, http.MethodPost, "/api/sandboxes/1/switch", map[string]any{"next": true})
	if recNext.Code != http.StatusOK {
		t.Fatalf("switch next = %d %s", recNext.Code, recNext.Body.String())
	}
	var switchedNext switchSandboxSlotResponse
	_ = json.Unmarshal(recNext.Body.Bytes(), &switchedNext)
	if switchedNext.Slot.AccountID != accC.ID || switchedNext.Slot.Email != accC.Email {
		t.Fatalf("next switch picked %+v, want accC", switchedNext.Slot)
	}
}

func TestSandboxSlotRenameSyncDeleteAndLogAttribution(t *testing.T) {
	root := t.TempDir()
	hostHome := filepath.Join(root, "host")
	now := time.Now().Truncate(time.Second)
	writeFileWithTime(t, filepath.Join(hostHome, ".gemini", "antigravity", "conversations", "c1.pb"), []byte("v1"), now)

	app, h, _, _ := setupSlotTestEnv(t, hostHome, "")
	accA, accB, _ := seedSlotTestAccounts(t, app)

	recCreate := doGamReq(t, h, http.MethodPost, "/api/sandboxes", map[string]any{
		"account_id": accA.ID, "clone_from_main": true,
	})
	var created createSandboxSlotResponse
	_ = json.Unmarshal(recCreate.Body.Bytes(), &created)
	slotDir := app.sandboxSlotDir(created.Slot.Slug)

	// 重命名
	recRename := doGamReq(t, h, http.MethodPatch, "/api/sandboxes/1", map[string]any{"name": "前端重构"})
	if recRename.Code != http.StatusOK || !strings.Contains(recRename.Body.String(), "前端重构") {
		t.Fatalf("rename = %d %s", recRename.Code, recRename.Body.String())
	}

	// 运行中不带 restart 同步返回 409，带 restart=true 成功同步新增主会话
	writeFileWithTime(t, filepath.Join(hostHome, ".gemini", "antigravity", "conversations", "c2.pb"), []byte("v2"), now.Add(time.Minute))
	recConflict := doGamReq(t, h, http.MethodPost, "/api/sandboxes/1/sync-main", map[string]any{"restart": false})
	if recConflict.Code != http.StatusConflict {
		t.Fatalf("running sync without restart = %d, want 409", recConflict.Code)
	}
	recSync := doGamReq(t, h, http.MethodPost, "/api/sandboxes/1/sync-main", map[string]any{"restart": true})
	if recSync.Code != http.StatusOK || !fileExists(filepath.Join(sandboxAntigravityDir(slotDir), "conversations", "c2.pb")) {
		t.Fatalf("sync with restart failed: %d %s", recSync.Code, recSync.Body.String())
	}

	// 槽位日志归因：切号到 accB 后，切号前的旧日志时间不应误伤 accB，切号后的日志才标记 accB 停用
	_ = doGamReq(t, h, http.MethodPost, "/api/sandboxes/1/switch", map[string]any{"account_id": accB.ID})
	slotAfter, _ := app.store.GetSandboxSlot(1)
	app.markSlotServiceLogDisabled(slotAfter.Slug, "err-old", time.Unix(slotAfter.UpdatedAt-60, 0))
	if gotB, _ := app.store.GetAccount(accB.ID); gotB.ServiceDisabled {
		t.Fatal("stale pre-switch log must not disable newly switched account")
	}
	app.markSlotServiceLogDisabled(slotAfter.Slug, "err-new", time.Unix(slotAfter.UpdatedAt+5, 0))
	if gotB, _ := app.store.GetAccount(accB.ID); !gotB.ServiceDisabled || gotB.ServiceErrorID != "err-new" {
		t.Fatalf("post-switch log should disable accB with err-new, got %v %q", gotB.ServiceDisabled, gotB.ServiceErrorID)
	}

	// 删除沙盒：清理目录与数据库记录
	recDel := doGamReq(t, h, http.MethodDelete, "/api/sandboxes/1", nil)
	if recDel.Code != http.StatusOK || fileExists(slotDir) {
		t.Fatalf("delete slot failed: code=%d dirExists=%v", recDel.Code, fileExists(slotDir))
	}
	if slots, _ := app.store.ListSandboxSlots(); len(slots) != 0 {
		t.Fatalf("expected 0 slots after delete, got %d", len(slots))
	}
}
