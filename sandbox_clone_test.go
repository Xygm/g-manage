package main

import (
	"bytes"
	"context"
	"database/sql"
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

func writeFileWithTime(t *testing.T, path string, data []byte, mod time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
}

func TestSyncIncrementalDirAndPreservesNewerTarget(t *testing.T) {
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst")
	t1 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(10 * time.Minute)
	t3 := t2.Add(10 * time.Minute)

	writeFileWithTime(t, filepath.Join(srcDir, "a.pb"), []byte("conv-a-v1"), t1)
	writeFileWithTime(t, filepath.Join(srcDir, "nested", "b.md"), []byte("brain-b-v1"), t1)
	writeFileWithTime(t, filepath.Join(dstDir, "keep-only.pb"), []byte("sandbox-only"), t1)

	n, err := syncIncrementalDir(srcDir, dstDir)
	if err != nil || n != 2 {
		t.Fatalf("first sync = (%d, %v), want (2, nil)", n, err)
	}
	// 第二次无变更应幂等跳过
	if n2, err := syncIncrementalDir(srcDir, dstDir); err != nil || n2 != 0 {
		t.Fatalf("idempotent sync = (%d, %v), want (0, nil)", n2, err)
	}

	// 目标文件 mtime 更新：绝不覆盖目标新文件
	writeFileWithTime(t, filepath.Join(dstDir, "a.pb"), []byte("sandbox-newer"), t2)
	// 源文件同 mtime 但大小变化：应复制更新
	writeFileWithTime(t, filepath.Join(srcDir, "nested", "b.md"), []byte("brain-b-v1-longer"), t1)

	n3, err := syncIncrementalDir(srcDir, dstDir)
	if err != nil || n3 != 1 {
		t.Fatalf("third sync = (%d, %v), want (1, nil)", n3, err)
	}
	gotA, _ := os.ReadFile(filepath.Join(dstDir, "a.pb"))
	if string(gotA) != "sandbox-newer" {
		t.Fatalf("newer target file was overwritten: got %q", gotA)
	}
	gotB, _ := os.ReadFile(filepath.Join(dstDir, "nested", "b.md"))
	if string(gotB) != "brain-b-v1-longer" {
		t.Fatalf("same-mtime size-changed file not updated: got %q", gotB)
	}
	// 源 mtime 比目标更新时应覆盖，且目标独有文件不被删除
	writeFileWithTime(t, filepath.Join(srcDir, "a.pb"), []byte("host-newest"), t3)
	if n4, err := syncIncrementalDir(srcDir, dstDir); err != nil || n4 != 1 {
		t.Fatalf("fourth sync = (%d, %v), want (1, nil)", n4, err)
	}
	if !fileExists(filepath.Join(dstDir, "keep-only.pb")) {
		t.Fatal("target-only file should never be deleted")
	}
}

func TestCloneIsolationProtectsSensitiveFilesAndDirs(t *testing.T) {
	root := t.TempDir()
	srcAgy := filepath.Join(root, "host", ".gemini", "antigravity")
	sandboxDir := filepath.Join(root, "sandbox")
	dstAgy := sandboxAntigravityDir(sandboxDir)
	now := time.Now().Truncate(time.Second)

	writeFileWithTime(t, filepath.Join(srcAgy, "conversations", "c1.pb"), []byte("ok-conv"), now)
	writeFileWithTime(t, filepath.Join(srcAgy, "brain", "b1", "task.md"), []byte("ok-brain"), now)
	// 在源目录中放入所有黑名单敏感文件与运行时目录，模拟异常污染场景
	for _, blocked := range []string{
		"jetski-standalone-oauth-token", "antigravity-oauth-token", "oauth_creds.json",
		"installation_id", "machineid", "storage.json", "state.vscdb",
	} {
		writeFileWithTime(t, filepath.Join(srcAgy, "conversations", blocked), []byte("HOST-SECRET"), now)
		writeFileWithTime(t, filepath.Join(srcAgy, "brain", blocked), []byte("HOST-SECRET"), now)
		writeFileWithTime(t, filepath.Join(srcAgy, blocked), []byte("HOST-SECRET"), now)
	}
	writeFileWithTime(t, filepath.Join(srcAgy, "conversations", "daemon", "sock.pid"), []byte("999"), now)
	writeFileWithTime(t, filepath.Join(srcAgy, "brain", "presence", "live.json"), []byte("{}"), now)
	writeFileWithTime(t, filepath.Join(srcAgy, "daemon", "host.lock"), []byte("1"), now)
	writeFileWithTime(t, filepath.Join(srcAgy, "presence", "host.json"), []byte("1"), now)

	// 预置目标沙盒专属凭据与设备指纹
	sbGem := filepath.Join(sandboxHomeDir(sandboxDir), ".gemini")
	writeFileWithTime(t, filepath.Join(sbGem, "jetski-standalone-oauth-token"), []byte("SANDBOX-TOKEN"), now.Add(-time.Hour))
	writeFileWithTime(t, filepath.Join(dstAgy, "installation_id"), []byte("SANDBOX-DEVICE"), now.Add(-time.Hour))
	writeFileWithTime(t, filepath.Join(sandboxDir, "machineid"), []byte("SANDBOX-MACHINE"), now.Add(-time.Hour))

	res, err := cloneAntigravityData(context.Background(), Account{ID: 1, Email: "sb@gmail.com"}, srcAgy, dstAgy, "", sandboxDir)
	if err != nil {
		t.Fatalf("cloneAntigravityData: %v", err)
	}
	if res.ClonedConversations != 1 || res.ClonedBrains != 1 {
		t.Fatalf("unexpected counts: conv=%d brain=%d, want 1,1", res.ClonedConversations, res.ClonedBrains)
	}
	for _, badPath := range []string{
		filepath.Join(dstAgy, "conversations", "oauth_creds.json"),
		filepath.Join(dstAgy, "conversations", "state.vscdb"),
		filepath.Join(dstAgy, "conversations", "daemon", "sock.pid"),
		filepath.Join(dstAgy, "brain", "storage.json"),
		filepath.Join(dstAgy, "brain", "presence", "live.json"),
		filepath.Join(dstAgy, "daemon", "host.lock"),
		filepath.Join(dstAgy, "presence", "host.json"),
	} {
		if fileExists(badPath) {
			t.Fatalf("blocked sensitive path must not be copied: %s", badPath)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(dstAgy, "installation_id")); string(got) != "SANDBOX-DEVICE" {
		t.Fatalf("sandbox installation_id corrupted: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(sbGem, "jetski-standalone-oauth-token")); string(got) != "SANDBOX-TOKEN" {
		t.Fatalf("sandbox oauth token corrupted: %q", got)
	}
}

func TestMergeAppStorageProjectsOrderLossless(t *testing.T) {
	root := t.TempDir()
	// 场景 1：JSON 数组格式 + 保留其它任意类型字段与目标原有顺序
	src1 := filepath.Join(root, "src1.json")
	dst1 := filepath.Join(root, "dst1.json")
	_ = os.WriteFile(src1, []byte(`{"projectsOrder":["/shared","/host/b","/host/c"],"ignored":"x"}`), 0o644)
	_ = os.WriteFile(dst1, []byte(`{"projectsOrder":["/sb/a","/shared"],"hubSurfaceBackgroundColor":"#111","flags":{"ok":true}}`), 0o644)

	if err := mergeAppStorageProjectsOrder(src1, dst1); err != nil {
		t.Fatalf("merge array format: %v", err)
	}
	got1, err := readJSONObjectMap(dst1)
	if err != nil {
		t.Fatal(err)
	}
	items1, asStr1, ok1 := decodeProjectsOrder(got1[projectsOrderKey])
	want1 := []string{"/sb/a", "/shared", "/host/b", "/host/c"}
	if !ok1 || asStr1 || !slices.Equal(items1, want1) {
		t.Fatalf("merged array = (%v, asStr=%v, ok=%v), want %v", items1, asStr1, ok1, want1)
	}
	var flags struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(got1["flags"], &flags); err != nil || !flags.OK || string(got1["hubSurfaceBackgroundColor"]) != `"#111"` {
		t.Fatalf("other fields not preserved: hub=%s flags=%s", got1["hubSurfaceBackgroundColor"], got1["flags"])
	}

	// 场景 2：字符串化 JSON 数组格式（Electron app_storage map[string]string）
	src2 := filepath.Join(root, "src2.json")
	dst2 := filepath.Join(root, "dst2.json")
	_ = os.WriteFile(src2, []byte(`{"projectsOrder":"[\"/p1\",\"/p2\"]"}`), 0o644)
	_ = os.WriteFile(dst2, []byte(`{"projectsOrder":"[\"/p0\",\"/p1\"]","ide-install-wizard-shown":"true"}`), 0o644)

	if err := mergeAppStorageProjectsOrder(src2, dst2); err != nil {
		t.Fatalf("merge stringified format: %v", err)
	}
	got2, err := readJSONObjectMap(dst2)
	if err != nil {
		t.Fatal(err)
	}
	items2, asStr2, ok2 := decodeProjectsOrder(got2[projectsOrderKey])
	want2 := []string{"/p0", "/p1", "/p2"}
	if !ok2 || !asStr2 || !slices.Equal(items2, want2) {
		t.Fatalf("merged stringified = (%v, asStr=%v, ok=%v), want %v", items2, asStr2, ok2, want2)
	}
}

func TestCopySQLiteConsistentSnapshotAndSidecarCleanup(t *testing.T) {
	root := t.TempDir()
	srcDBPath := filepath.Join(root, "host space dir", summaryDBFileName)
	dstDBPath := filepath.Join(root, "sandbox dir", summaryDBFileName)
	if err := os.MkdirAll(filepath.Dir(srcDBPath), 0o755); err != nil {
		t.Fatal(err)
	}

	// 建立 WAL 模式源库并保持打开（写入未主动 checkpoint 的数据）
	srcDB, err := sql.Open("sqlite", srcDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer srcDB.Close()
	if _, err := srcDB.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE summaries (id TEXT PRIMARY KEY, title TEXT); INSERT INTO summaries VALUES ('c1', 'hello wal');`); err != nil {
		t.Fatal(err)
	}

	// 目标侧预先放置陈旧的 -wal / -shm 文件
	if err := os.MkdirAll(filepath.Dir(dstDBPath), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(dstDBPath+sqliteWALSuffix, []byte("stale-wal"), 0o644)
	_ = os.WriteFile(dstDBPath+sqliteSHMSuffix, []byte("stale-shm"), 0o644)

	if err := copySQLiteConsistentSnapshot(context.Background(), srcDBPath, dstDBPath); err != nil {
		t.Fatalf("copySQLiteConsistentSnapshot: %v", err)
	}
	if fileExists(dstDBPath+sqliteWALSuffix) || fileExists(dstDBPath+sqliteSHMSuffix) {
		t.Fatal("stale target -wal / -shm sidecars should be removed")
	}

	checkDB, err := sql.Open("sqlite", dstDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer checkDB.Close()
	var title string
	if err := checkDB.QueryRow(`SELECT title FROM summaries WHERE id = 'c1'`).Scan(&title); err != nil || title != "hello wal" {
		t.Fatalf("snapshot row = (%q, %v), want ('hello wal', nil)", title, err)
	}

	// 源文件缺失时应跳过无报错
	if err := copySQLiteConsistentSnapshot(context.Background(), filepath.Join(root, "missing.db"), dstDBPath); err != nil {
		t.Fatalf("missing source db should return nil, got %v", err)
	}
}

func TestCopySQLiteLockedDBDegradesToWarning(t *testing.T) {
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst")
	srcDBPath := filepath.Join(srcDir, summaryDBFileName)
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", srcDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA journal_mode=DELETE; CREATE TABLE t (id INT);`); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), `BEGIN EXCLUSIVE`); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(context.Background(), `ROLLBACK`)

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	warns := cloneSummaryArtifacts(ctx, Account{ID: 7, Email: "lock@gmail.com"}, srcDir, dstDir)
	if len(warns) == 0 {
		t.Fatal("locked summary db should emit non-fatal warning")
	}
}

func setupCloneTestEnv(t *testing.T, hostHome, defaultDataDir string, running bool) (app *App, mux *http.ServeMux, launched *[]string) {
	t.Helper()
	app, _ = newShareTestApp(t)
	origHome, origRun, origLoc, origStart, origCreds := cloneHostHomeDirFn, cloneSandboxRunningFn, cloneLocateEditorFn, cloneStartDetachedFn, cloneFreshCredsFn
	t.Cleanup(func() {
		cloneHostHomeDirFn = origHome
		cloneSandboxRunningFn = origRun
		cloneLocateEditorFn = origLoc
		cloneStartDetachedFn = origStart
		cloneFreshCredsFn = origCreds
	})

	var calls []string
	cloneHostHomeDirFn = func() (string, error) { return hostHome, nil }
	cloneSandboxRunningFn = func(string) bool { return running }
	cloneLocateEditorFn = func(Settings) (sandboxEditor, error) {
		return sandboxEditor{exe: "/fake/antigravity", defaultDataDir: defaultDataDir}, nil
	}
	cloneStartDetachedFn = func(exe string, args []string, _ []string) error {
		calls = append(calls, exe+" "+strings.Join(args, " "))
		return nil
	}
	cloneFreshCredsFn = func(_ *App, _ context.Context, acc Account, _ Settings) (agyCreds, error) {
		return agyCreds{
			Email: acc.Email, AccessToken: "ya29.test", RefreshToken: acc.RefreshToken,
			IDToken: fakeIDToken(acc.Email), Expiry: time.Now().Add(time.Hour),
		}, nil
	}
	mux = http.NewServeMux()
	mux.HandleFunc("POST /api/accounts/{id}/sandbox/ide-clone", app.openAccountIDESandboxWithClone)
	return app, mux, &calls
}

func doCloneHTTP(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestOpenAccountIDESandboxWithCloneHTTPFlows(t *testing.T) {
	root := t.TempDir()
	hostHome := filepath.Join(root, "host-home")
	defaultData := filepath.Join(root, "default-ide")
	now := time.Now().Truncate(time.Second)

	// 准备宿主机对话、Brain、proto 摘要与 app_storage.json
	hostAgy := filepath.Join(hostHome, ".gemini", "antigravity")
	writeFileWithTime(t, filepath.Join(hostAgy, "conversations", "conv-1.pb"), []byte("proto-1"), now)
	writeFileWithTime(t, filepath.Join(hostAgy, "brain", "conv-1", "task.md"), []byte("# task"), now)
	writeFileWithTime(t, filepath.Join(hostAgy, summaryProtoFileName), []byte("summary-pb"), now)
	writeFileWithTime(t, filepath.Join(defaultData, appStorageFileName), []byte(`{"projectsOrder":["/proj/main"]}`), now)

	app, mux, calls := setupCloneTestEnv(t, hostHome, defaultData, false)
	noAuth := Account{Email: "noauth@gmail.com", LoginDate: "2026-11-01", RiskDays: 7}
	authed := Account{Email: "relay@gmail.com", LoginDate: "2026-11-01", RiskDays: 7, RefreshToken: "1//rt-relay"}
	if err := app.store.CreateAccount(&noAuth); err != nil {
		t.Fatal(err)
	}
	if err := app.store.CreateAccount(&authed); err != nil {
		t.Fatal(err)
	}

	// 1. 未授权账号被拒绝（400）
	recNoAuth := doCloneHTTP(t, mux, "/api/accounts/1/sandbox/ide-clone")
	if recNoAuth.Code != http.StatusBadRequest || !strings.Contains(recNoAuth.Body.String(), "还没授权") {
		t.Fatalf("unauthed resp = %d %s", recNoAuth.Code, recNoAuth.Body.String())
	}

	// 2. 沙盒运行中返回 409 Conflict
	cloneSandboxRunningFn = func(string) bool { return true }
	recConflict := doCloneHTTP(t, mux, "/api/accounts/2/sandbox/ide-clone")
	if recConflict.Code != http.StatusConflict {
		t.Fatalf("running sandbox resp = %d %s, want 409", recConflict.Code, recConflict.Body.String())
	}

	// 3. 正常克隆并拉起沙盒 IDE
	cloneSandboxRunningFn = func(string) bool { return false }
	recOK := doCloneHTTP(t, mux, "/api/accounts/2/sandbox/ide-clone")
	if recOK.Code != http.StatusOK {
		t.Fatalf("clone resp = %d %s", recOK.Code, recOK.Body.String())
	}
	var res cloneSandboxResult
	if err := json.Unmarshal(recOK.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Email != authed.Email || res.ClonedConversations != 1 || res.ClonedBrains != 1 || len(*calls) != 1 {
		t.Fatalf("unexpected clone result: %+v calls=%v", res, *calls)
	}
	dstAgy := sandboxAntigravityDir(app.ideSandboxDir(authed.Email))
	if !fileExists(filepath.Join(dstAgy, "conversations", "conv-1.pb")) || !fileExists(filepath.Join(dstAgy, summaryProtoFileName)) {
		t.Fatal("cloned conversation or summary proto missing in target sandbox")
	}
	after, _ := app.store.GetAccount(authed.ID)
	if after.SwitchedAt == 0 {
		t.Fatal("expected SwitchedAt updated after sandbox clone launch")
	}
}

func TestCloneGracefulDegradeWhenHostDirMissingOrDBCorrupt(t *testing.T) {
	root := t.TempDir()
	emptyHost := filepath.Join(root, "empty-home")
	app, mux, calls := setupCloneTestEnv(t, emptyHost, "", false)

	acc := Account{Email: "grace@gmail.com", LoginDate: "2026-11-01", RiskDays: 7, RefreshToken: "1//rt-grace"}
	if err := app.store.CreateAccount(&acc); err != nil {
		t.Fatal(err)
	}
	// 源目录缺失时不应阻断启动，应优雅降级返回 warning
	rec := doCloneHTTP(t, mux, "/api/accounts/1/sandbox/ide-clone")
	if rec.Code != http.StatusOK {
		t.Fatalf("missing host dir should gracefully succeed, got %d %s", rec.Code, rec.Body.String())
	}
	var res cloneSandboxResult
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if res.ClonedConversations != 0 || res.Warning == "" || len(*calls) != 1 {
		t.Fatalf("unexpected graceful degrade result: %+v calls=%v", res, *calls)
	}

	// 源摘要库损坏/不可读时返回非致命 warning 而非阻断
	badSrc := filepath.Join(emptyHost, ".gemini", "antigravity", summaryDBFileName)
	writeFileWithTime(t, badSrc, []byte("not-a-valid-sqlite-database"), time.Now())
	warns := cloneSummaryArtifacts(context.Background(), acc, filepath.Dir(badSrc), filepath.Join(root, "dst"))
	if len(warns) == 0 {
		t.Fatal("corrupt summary db should emit non-fatal warning")
	}
}

func TestCloneSkipsSystemGeneratedAndOversizedFiles(t *testing.T) {
	root := t.TempDir()
	srcAgy := filepath.Join(root, "host", ".gemini", "antigravity")
	dstAgy := filepath.Join(root, "dst", ".gemini", "antigravity")
	now := time.Now().Truncate(time.Second)

	origMaxBytes := cloneMaxBrainFileBytes
	cloneMaxBrainFileBytes = 64
	t.Cleanup(func() { cloneMaxBrainFileBytes = origMaxBytes })

	writeFileWithTime(t, filepath.Join(srcAgy, "brain", "conv-a", "plan.md"), []byte("# ok"), now)
	writeFileWithTime(t, filepath.Join(srcAgy, "brain", "conv-a", ".system_generated", "steps", "1", "output.txt"), []byte("noise"), now)
	writeFileWithTime(t, filepath.Join(srcAgy, "brain", "conv-a", "browser_sandbox", "cap.png"), []byte("noise"), now)
	writeFileWithTime(t, filepath.Join(srcAgy, "brain", "conv-a", "big.mp4"), bytes.Repeat([]byte("v"), 128), now)

	res, err := cloneAntigravityFiles(context.Background(), Account{ID: 1, Email: "fast@gmail.com"}, srcAgy, dstAgy)
	if err != nil {
		t.Fatalf("cloneAntigravityFiles: %v", err)
	}
	if res.ClonedBrains != 1 {
		t.Fatalf("ClonedBrains = %d, want 1", res.ClonedBrains)
	}
	if !fileExists(filepath.Join(dstAgy, "brain", "conv-a", "plan.md")) {
		t.Fatal("expected small artifact plan.md to be copied")
	}
	for _, skipped := range []string{
		filepath.Join(dstAgy, "brain", "conv-a", ".system_generated", "steps", "1", "output.txt"),
		filepath.Join(dstAgy, "brain", "conv-a", "browser_sandbox", "cap.png"),
		filepath.Join(dstAgy, "brain", "conv-a", "big.mp4"),
	} {
		if fileExists(skipped) {
			t.Fatalf("transient or oversized file must be skipped: %s", skipped)
		}
	}
}

func TestCloneRecentLimitActiveWALAndSummaryIdempotent(t *testing.T) {
	root := t.TempDir()
	srcAgy := filepath.Join(root, "host", ".gemini", "antigravity")
	dstAgy := filepath.Join(root, "dst", ".gemini", "antigravity")
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	origMaxConvs := cloneMaxRecentConversations
	cloneMaxRecentConversations = 2
	t.Cleanup(func() { cloneMaxRecentConversations = origMaxConvs })

	// 写入 3 个会话：old.pb、mid.pb 与带未落盘 WAL 的 active.db
	writeFileWithTime(t, filepath.Join(srcAgy, "conversations", "old.pb"), []byte("old"), base)
	writeFileWithTime(t, filepath.Join(srcAgy, "conversations", "mid.pb"), []byte("mid"), base.Add(time.Minute))

	activeDBPath := filepath.Join(srcAgy, "conversations", "active.db")
	if err := os.MkdirAll(filepath.Dir(activeDBPath), 0o755); err != nil {
		t.Fatal(err)
	}
	activeDB, err := sql.Open("sqlite", activeDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer activeDB.Close()
	if _, err := activeDB.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE msgs (body TEXT); INSERT INTO msgs VALUES ('live-wal-turn');`); err != nil {
		t.Fatal(err)
	}

	// 建立摘要库
	sumPath := filepath.Join(srcAgy, summaryDBFileName)
	sumDB, err := sql.Open("sqlite", sumPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sumDB.Exec(`CREATE TABLE s (k TEXT); INSERT INTO s VALUES ('v1');`); err != nil {
		t.Fatal(err)
	}
	_ = sumDB.Close()

	acc := Account{ID: 2, Email: "limit@gmail.com"}
	res, err := cloneAntigravityFiles(context.Background(), acc, srcAgy, dstAgy)
	if err != nil {
		t.Fatalf("cloneAntigravityFiles: %v", err)
	}
	if res.ClonedConversations != 2 {
		t.Fatalf("ClonedConversations = %d, want 2", res.ClonedConversations)
	}
	if fileExists(filepath.Join(dstAgy, "conversations", "old.pb")) {
		t.Fatal("oldest conversation beyond limit should not be cloned")
	}
	checkDB, err := sql.Open("sqlite", filepath.Join(dstAgy, "conversations", "active.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer checkDB.Close()
	var body string
	if err := checkDB.QueryRow(`SELECT body FROM msgs`).Scan(&body); err != nil || body != "live-wal-turn" {
		t.Fatalf("active WAL conversation row = (%q, %v), want live-wal-turn", body, err)
	}
	needs, _, err := sqliteSnapshotNeedsSync(sumPath, filepath.Join(dstAgy, summaryDBFileName))
	if err != nil || needs {
		t.Fatalf("unchanged summary db should skip sync: needs=%v err=%v", needs, err)
	}
}
