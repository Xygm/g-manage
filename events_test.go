package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestEventsApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "gam.db"))
	if err != nil {
		t.Fatalf("OpenStore failed: %v", err)
	}
	t.Cleanup(func() { _ = store.db.Close() })
	return &App{
		store:   store,
		dataDir: dir,
		addr:    "127.0.0.1:17800",
		pending: map[string]pendingAuth{},
	}
}

func makeRelayAccount(id int64, email, tier string, gemini, claude float64) Account {
	return Account{
		ID:             id,
		Email:          email,
		RefreshToken:   "1//test-refresh-" + email,
		LoginDate:      "2026-01-01",
		RiskDays:       7,
		PwdChangedDate: "2026-02-01",
		QuotaJSON:      quotaJSON(tier, gemini, claude),
	}
}

func TestEventsTableIndexesAndCRUD(t *testing.T) {
	app := newTestEventsApp(t)

	// 验证表与两个索引均已由 OpenStore 建出。
	var idxCount int
	err := app.store.db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name IN ('idx_account_events_created','idx_account_events_acc')`,
	).Scan(&idxCount)
	if err != nil || idxCount != 2 {
		t.Fatalf("expected 2 account_events indexes, got %d (err=%v)", idxCount, err)
	}

	// 空库返回非 nil 空切片，保证 JSON 序列化为 []。
	empty, err := app.store.ListEvents(0, 0)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("ListEvents empty = %#v, err=%v", empty, err)
	}

	baseTS := int64(1760000000)
	fixtures := []AccountEvent{
		{AccountID: 1, Email: "a@gmail.com", Kind: eventSwitch, Level: levelOK, Title: "t1", Detail: "d1", CreatedAt: baseTS + 1},
		{AccountID: 2, Email: "b@gmail.com", Kind: eventAlert, Level: levelWarn, Title: "t2", Detail: "d2", CreatedAt: baseTS + 2},
		{AccountID: 1, Email: "a@gmail.com", Kind: eventPassword, Level: levelOK, Title: "t3", Detail: "d3", CreatedAt: baseTS + 3},
	}
	for _, ev := range fixtures {
		if err := app.store.RecordEvent(ev); err != nil {
			t.Fatalf("RecordEvent failed: %v", err)
		}
	}

	all, err := app.store.ListEvents(0, 10)
	if err != nil || len(all) != 3 || all[0].Title != "t3" || all[2].Title != "t1" {
		t.Fatalf("ListEvents all = %+v, err=%v", all, err)
	}
	onlyOne, err := app.store.ListEvents(1, 10)
	if err != nil || len(onlyOne) != 2 || onlyOne[0].Title != "t3" || onlyOne[1].Title != "t1" {
		t.Fatalf("ListEvents(account=1) = %+v, err=%v", onlyOne, err)
	}

	if err := app.store.ClearEvents(); err != nil {
		t.Fatalf("ClearEvents failed: %v", err)
	}
	afterClear, err := app.store.ListEvents(0, 10)
	if err != nil || len(afterClear) != 0 {
		t.Fatalf("ListEvents after clear = %+v, err=%v", afterClear, err)
	}
}

func TestEventsAutoTrimToMaxStored(t *testing.T) {
	app := newTestEventsApp(t)
	const total = maxStoredEvents + 25
	for i := 1; i <= total; i++ {
		err := app.store.RecordEvent(AccountEvent{
			AccountID: int64(i%5 + 1),
			Email:     "trim@gmail.com",
			Kind:      eventAlert,
			Level:     levelInfo,
			Title:     fmt.Sprintf("ev-%03d", i),
			CreatedAt: int64(1760000000 + i),
		})
		if err != nil {
			t.Fatalf("RecordEvent #%d failed: %v", i, err)
		}
	}

	var count int
	if err := app.store.db.QueryRow(`SELECT COUNT(*) FROM account_events`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != maxStoredEvents {
		t.Fatalf("stored events = %d, want %d", count, maxStoredEvents)
	}

	// 验证 limit 上限裁剪为 maxEventLimit (200) 且最新记录保留正确。
	top, err := app.store.ListEvents(0, 999)
	if err != nil {
		t.Fatal(err)
	}
	if len(top) != maxEventLimit {
		t.Fatalf("ListEvents(limit=999) len = %d, want %d", len(top), maxEventLimit)
	}
	if top[0].Title != fmt.Sprintf("ev-%03d", total) {
		t.Fatalf("newest event = %q, want ev-%03d", top[0].Title, total)
	}

	var oldestTitle string
	if err := app.store.db.QueryRow(`SELECT title FROM account_events ORDER BY id ASC LIMIT 1`).Scan(&oldestTitle); err != nil {
		t.Fatal(err)
	}
	if oldestTitle != fmt.Sprintf("ev-%03d", 26) {
		t.Fatalf("oldest retained event = %q, want ev-026", oldestTitle)
	}
}

func TestSanitizeEventDetail(t *testing.T) {
	raw := strings.Join([]string{
		"账号 alice@gmail.com 需要验证 https://accounts.google.com/verify?token=secret123&continue=https%3A%2F%2Ffoo",
		"代理 http://proxyuser:p@ssword@127.0.0.1:7890/api?key=abc",
		"socks5://admin:topsecret@10.0.0.2:1080",
		"Authorization: Bearer ya29.a0AfH6SMBxSecretAccessToken",
		"rt=1//0gAbCdEfGhIjKlMnOpQrStUvWxYz",
		"GOCSPX-TestClientSecretValue123",
		"jwt=" + fakeIDToken("alice@gmail.com"),
		"password=MyPlainPassword!99 totp_secret=JBSWY3DPEHPK3PXP",
	}, " | ")

	got := sanitizeEventDetail(raw)
	for _, leaked := range []string{
		"secret123", "continue=", "proxyuser", "p@ssword", "key=abc",
		"topsecret", "ya29.a0AfH6SMBxSecretAccessToken", "1//0gAbCdEf",
		"GOCSPX-TestClientSecretValue123", "eyJhbGciOiJSUzI1NiJ9",
		"MyPlainPassword!99", "JBSWY3DPEHPK3PXP",
	} {
		if strings.Contains(got, leaked) {
			t.Errorf("sanitized detail leaked %q: %s", leaked, got)
		}
	}
	if !strings.Contains(got, "alice@gmail.com") || !strings.Contains(got, "https://accounts.google.com/verify") {
		t.Fatalf("legitimate context stripped unexpectedly: %s", got)
	}
	// 无空格中文标点紧邻普通 URL 与邮箱时，不误伤邮箱与代理地址。
	noSpace := sanitizeEventDetail("连不上 http://127.0.0.1:7890，账号alice@gmail.com")
	if !strings.Contains(noSpace, "http://127.0.0.1:7890") || !strings.Contains(noSpace, "alice@gmail.com") {
		t.Fatalf("unexpected redaction across punctuation: %s", noSpace)
	}

	// 验证超长文本被截断在 maxEventDetailRunes 以内。
	longText := strings.Repeat("测", maxEventDetailRunes+80)
	truncated := sanitizeEventDetail(longText)
	if n := len([]rune(truncated)); n != maxEventDetailRunes || !strings.HasSuffix(truncated, "…") {
		t.Fatalf("truncated rune len = %d (want %d), suffix ok = %v", n, maxEventDetailRunes, strings.HasSuffix(truncated, "…"))
	}
}

func TestEventsHTTPHandlers(t *testing.T) {
	app := newTestEventsApp(t)

	// 空库返回 200 和 JSON []。
	rec := httptest.NewRecorder()
	app.listEvents(rec, httptest.NewRequest(http.MethodGet, "/api/events", nil))
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("empty GET /api/events = %d %q", rec.Code, rec.Body.String())
	}

	app.logEvent(10, "u10@gmail.com", eventSwitch, levelOK, "切换 CLI 账号", "详情1")
	app.logEvent(20, "u20@gmail.com", eventAlert, levelWarn, "低额度", "详情2")

	// 按 account_id 与 limit 过滤。
	rec = httptest.NewRecorder()
	app.listEvents(rec, httptest.NewRequest(http.MethodGet, "/api/events?account_id=10&limit=5", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered GET /api/events = %d %s", rec.Code, rec.Body.String())
	}
	var got []AccountEvent
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 1 || got[0].AccountID != 10 {
		t.Fatalf("filtered events = %+v, err=%v", got, err)
	}

	// 非法参数返回 400。
	for _, badURL := range []string{
		"/api/events?account_id=abc",
		"/api/events?account_id=-1",
		"/api/events?limit=abc",
		"/api/events?limit=0",
		"/api/events?limit=-3",
	} {
		badRec := httptest.NewRecorder()
		app.listEvents(badRec, httptest.NewRequest(http.MethodGet, badURL, nil))
		if badRec.Code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", badURL, badRec.Code)
		}
	}

	// DELETE /api/events 返回 {"ok": true} 并清空记录。
	delRec := httptest.NewRecorder()
	app.clearEvents(delRec, httptest.NewRequest(http.MethodDelete, "/api/events", nil))
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/events = %d %s", delRec.Code, delRec.Body.String())
	}
	var delResp map[string]bool
	if err := json.Unmarshal(delRec.Body.Bytes(), &delResp); err != nil || !delResp["ok"] {
		t.Fatalf("DELETE response = %s", delRec.Body.String())
	}
	after, _ := app.store.ListEvents(0, 10)
	if len(after) != 0 {
		t.Fatalf("events still remain after DELETE: %+v", after)
	}
}

func TestSettingsAutoSwitchCLIPersistence(t *testing.T) {
	app := newTestEventsApp(t)

	// 兼容旧配置（未包含 auto_switch_cli 字段时默认为 false）。
	_, err := app.store.db.Exec(
		`INSERT INTO settings (key, value) VALUES ('app', ?)`,
		`{"default_risk_days":7,"next_pool":"any","next_threshold":10,"auto_refresh_minutes":30,"low_quota_alert":20}`,
	)
	if err != nil {
		t.Fatal(err)
	}
	st, err := app.store.GetSettings()
	if err != nil || st.AutoSwitchCLI {
		t.Fatalf("legacy settings AutoSwitchCLI = %v, err=%v; want false", st.AutoSwitchCLI, err)
	}

	st.AutoSwitchCLI = true
	if err := app.store.SaveSettings(st); err != nil {
		t.Fatal(err)
	}
	reloaded, err := app.store.GetSettings()
	if err != nil || !reloaded.AutoSwitchCLI {
		t.Fatalf("reloaded AutoSwitchCLI = %v, err=%v; want true", reloaded.AutoSwitchCLI, err)
	}
}

func TestPasswordAndServiceEventInstrumentation(t *testing.T) {
	app := newTestEventsApp(t)
	acc := Account{Email: "audit@gmail.com", LoginDate: today(), RiskDays: 7, Password: "OldSecret#Password1", PendingPassword: "NewSecret#Password2"}
	if err := acc.normalize(); err != nil {
		t.Fatal(err)
	}
	if err := app.store.CreateAccount(&acc); err != nil {
		t.Fatal(err)
	}

	// 改密确认事件不得包含任何明文密码。
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/accounts/%d/password-change/confirm", acc.ID), nil)
	req.SetPathValue("id", fmt.Sprintf("%d", acc.ID))
	rec := httptest.NewRecorder()
	app.confirmPasswordChange(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("confirmPasswordChange = %d %s", rec.Code, rec.Body.String())
	}

	// 服务停用与恢复事件。
	rec = httptest.NewRecorder()
	app.handleServiceProbeOutcome(rec, acc, "disabled", "err-id-001", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("disabled outcome = %d %s", rec.Code, rec.Body.String())
	}
	acc.ServiceDisabled = true
	rec = httptest.NewRecorder()
	app.handleServiceProbeOutcome(rec, acc, "available", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("available outcome = %d %s", rec.Code, rec.Body.String())
	}

	evs, err := app.store.ListEvents(acc.ID, 20)
	if err != nil || len(evs) != 3 {
		t.Fatalf("expected 3 events (password, disabled, recovered), got %+v (err=%v)", evs, err)
	}
	if evs[0].Kind != eventAlert || evs[0].Level != levelOK || evs[1].Kind != eventAlert || evs[1].Level != levelDanger || evs[2].Kind != eventPassword {
		t.Fatalf("unexpected event kinds/levels: %+v", evs)
	}
	for _, ev := range evs {
		if strings.Contains(ev.Title+ev.Detail, "OldSecret") || strings.Contains(ev.Title+ev.Detail, "NewSecret") {
			t.Fatalf("password leaked into event: %+v", ev)
		}
	}
}

func TestBackgroundRefreshAlertsDedupAndReset(t *testing.T) {
	app := newTestEventsApp(t)
	accVal := Account{ID: 1, Email: "val@gmail.com"}
	accRev := Account{ID: 2, Email: "rev@gmail.com"}

	valErr := errors.New("账号需要完成安全验证（VALIDATION_REQUIRED）：请验证 https://accounts.google.com/v?token=abc123")
	errs := map[int64]error{1: valErr, 2: ErrTokenRevoked}

	alerted := app.recordBackgroundRefreshAlerts([]Account{accVal, accRev}, errs, map[string]bool{})
	evs, _ := app.store.ListEvents(0, 20)
	if len(evs) != 2 {
		t.Fatalf("first round expected 2 alert events, got %+v", evs)
	}
	for _, ev := range evs {
		if strings.Contains(ev.Detail, "token=abc123") {
			t.Fatalf("validation URL query not stripped: %+v", ev)
		}
	}

	// 同错误再次出现时应去重，不重复写入。
	accVal.QuotaError = valErr.Error()
	accRev.QuotaError = ErrTokenRevoked.Error()
	alerted = app.recordBackgroundRefreshAlerts([]Account{accVal, accRev}, errs, alerted)
	evs, _ = app.store.ListEvents(0, 20)
	if len(evs) != 2 {
		t.Fatalf("duplicate alerts should be suppressed, got %d", len(evs))
	}

	// 错误清零后再复发应允许重新记录。
	accRev.QuotaError = ""
	alerted = app.recordBackgroundRefreshAlerts([]Account{accVal, accRev}, nil, alerted)
	alerted = app.recordBackgroundRefreshAlerts([]Account{accVal, accRev}, map[int64]error{2: ErrTokenRevoked}, alerted)
	evs, _ = app.store.ListEvents(2, 20)
	if len(evs) != 2 {
		t.Fatalf("revoked alert after recovery should record again, got %d", len(evs))
	}
}

func withRelayTestHooks(
	t *testing.T,
	statusesFn func(*App) ([]clientStatus, error),
	switchFn func(*App, context.Context, Account, clientTarget) (switchResult, error),
	notifyCapture func(title, msg string),
) {
	t.Helper()
	origStatuses, origSwitch, origNotify := relayClientStatusesFn, relaySwitchToFn, notifyFn
	relayClientStatusesFn = statusesFn
	relaySwitchToFn = switchFn
	notifyFn = notifyCapture
	t.Cleanup(func() {
		relayClientStatusesFn = origStatuses
		relaySwitchToFn = origSwitch
		notifyFn = origNotify
	})
}

func TestAutoRelayLowQuotaCLIGuards(t *testing.T) {
	app := newTestEventsApp(t)
	lowAcc := makeRelayAccount(1, "low@gmail.com", "PRO", 0.9, 0.10)
	highAcc := makeRelayAccount(2, "high@gmail.com", "PRO", 0.9, 0.90)
	accs := []Account{lowAcc, highAcc}

	switched := 0
	withRelayTestHooks(
		t,
		func(*App) ([]clientStatus, error) {
			return []clientStatus{
				{Target: targetCLI, Label: "CLI", Installed: true, AccountID: lowAcc.ID, Email: lowAcc.Email},
				{Target: targetIDE, Label: "IDE", Installed: true, AccountID: lowAcc.ID, Email: lowAcc.Email},
			}, nil
		},
		func(*App, context.Context, Account, clientTarget) (switchResult, error) {
			switched++
			return switchResult{}, nil
		},
		func(string, string) {},
	)

	// 1. 开关关闭不切号。
	stOff := Settings{AutoSwitchCLI: false, LowQuotaAlert: 20, NextPool: poolAny, NextThreshold: 10}
	app.autoRelayLowQuotaCLI(context.Background(), stOff, accs, map[string]bool{})
	if switched != 0 {
		t.Fatalf("expected 0 switches when AutoSwitchCLI=false, got %d", switched)
	}

	// 2. 仅有 IDE/经典款低额度时绝不切号。
	relayClientStatusesFn = func(*App) ([]clientStatus, error) {
		return []clientStatus{
			{Target: targetIDE, Label: "IDE", Installed: true, AccountID: lowAcc.ID, Email: lowAcc.Email},
			{Target: targetClassic, Label: "经典款", Installed: true, AccountID: lowAcc.ID, Email: lowAcc.Email},
		}, nil
	}
	stOn := Settings{AutoSwitchCLI: true, LowQuotaAlert: 20, NextPool: poolAny, NextThreshold: 10}
	app.autoRelayLowQuotaCLI(context.Background(), stOn, accs, map[string]bool{})
	if switched != 0 {
		t.Fatalf("GUI clients must never be auto-relayed, got %d switches", switched)
	}

	// 3. 活跃 CLI 高于阈值不切号。
	relayClientStatusesFn = func(*App) ([]clientStatus, error) {
		return []clientStatus{
			{Target: targetCLI, Label: "CLI", Installed: true, AccountID: highAcc.ID, Email: highAcc.Email},
		}, nil
	}
	app.autoRelayLowQuotaCLI(context.Background(), stOn, accs, map[string]bool{})
	if switched != 0 {
		t.Fatalf("healthy CLI account should not relay, got %d switches", switched)
	}
}

func TestAutoRelayLowQuotaCLISuccessAndAntiOscillation(t *testing.T) {
	app := newTestEventsApp(t)
	lowAcc := makeRelayAccount(1, "low@gmail.com", "PRO", 0.85, 0.08)
	disabledAcc := makeRelayAccount(2, "ban@gmail.com", "ULTRA", 1.0, 1.0)
	disabledAcc.ServiceDisabled = true
	bestAcc := makeRelayAccount(3, "best@gmail.com", "PRO", 0.95, 0.92)
	accs := []Account{lowAcc, disabledAcc, bestAcc}

	var switchedTargets []clientTarget
	var switchedEmails []string
	var notifications []string
	withRelayTestHooks(
		t,
		func(*App) ([]clientStatus, error) {
			return []clientStatus{
				{Target: targetCLI, Label: "CLI", Installed: true, AccountID: lowAcc.ID, Email: lowAcc.Email},
				{Target: targetWSL, Label: "WSL", Installed: true, AccountID: lowAcc.ID, Email: lowAcc.Email},
			}, nil
		},
		func(_ *App, _ context.Context, acc Account, target clientTarget) (switchResult, error) {
			switchedTargets = append(switchedTargets, target)
			switchedEmails = append(switchedEmails, acc.Email)
			return switchResult{Target: target, Email: acc.Email}, nil
		},
		func(title, msg string) { notifications = append(notifications, title+"|"+msg) },
	)

	st := Settings{AutoSwitchCLI: true, LowQuotaAlert: 20, NextPool: poolAny, NextThreshold: 10}
	alerted := app.autoRelayLowQuotaCLI(context.Background(), st, accs, map[string]bool{})
	if len(switchedTargets) != 2 || switchedEmails[0] != bestAcc.Email || switchedEmails[1] != bestAcc.Email {
		t.Fatalf("switches = targets:%v emails:%v, want CLI & WSL -> %s", switchedTargets, switchedEmails, bestAcc.Email)
	}
	if len(notifications) != 2 {
		t.Fatalf("expected 2 relay notifications, got %v", notifications)
	}

	evs, err := app.store.ListEvents(0, 20)
	if err != nil || len(evs) != 2 {
		t.Fatalf("expected 2 relay switch events, got %+v (err=%v)", evs, err)
	}
	for _, ev := range evs {
		if ev.Kind != eventSwitch || ev.Level != levelOK || !strings.Contains(ev.Detail, lowAcc.Email+" -> "+bestAcc.Email) {
			t.Fatalf("unexpected relay event: %+v", ev)
		}
	}

	// 下一轮若状态仍滞留在 lowAcc，防震荡去重必须阻止重复切号。
	alerted = app.autoRelayLowQuotaCLI(context.Background(), st, accs, alerted)
	if len(switchedTargets) != 2 || len(alerted) != 2 {
		t.Fatalf("anti-oscillation failed: switches=%d alerted=%v", len(switchedTargets), alerted)
	}
}

func TestAutoRelayLowQuotaCLINoCandidateDedup(t *testing.T) {
	app := newTestEventsApp(t)
	lowAcc := makeRelayAccount(1, "only@gmail.com", "PRO", 0.5, 0.05)
	alsoLow := makeRelayAccount(2, "low2@gmail.com", "PRO", 0.5, 0.15) // 低于 LowQuotaAlert=20，不可作为接力候选
	accs := []Account{lowAcc, alsoLow}

	switched := 0
	withRelayTestHooks(
		t,
		func(*App) ([]clientStatus, error) {
			return []clientStatus{
				{Target: targetCLI, Label: "CLI", Installed: true, AccountID: lowAcc.ID, Email: lowAcc.Email},
			}, nil
		},
		func(*App, context.Context, Account, clientTarget) (switchResult, error) {
			switched++
			return switchResult{}, nil
		},
		func(string, string) {},
	)

	st := Settings{AutoSwitchCLI: true, LowQuotaAlert: 20, NextPool: poolAny, NextThreshold: 10}
	alerted := app.autoRelayLowQuotaCLI(context.Background(), st, accs, map[string]bool{})
	alerted = app.autoRelayLowQuotaCLI(context.Background(), st, accs, alerted)
	if switched != 0 {
		t.Fatalf("expected 0 switches when no healthy candidate, got %d", switched)
	}

	evs, err := app.store.ListEvents(lowAcc.ID, 10)
	if err != nil || len(evs) != 1 {
		t.Fatalf("expected 1 deduped no-candidate alert event, got %+v (err=%v)", evs, err)
	}
	if evs[0].Kind != eventAlert || evs[0].Level != levelWarn || evs[0].Title != "CLI 低额度且无可用接力账号" {
		t.Fatalf("unexpected no-candidate event: %+v", evs[0])
	}
}

func TestAlertLowQuotaLogsEventOnce(t *testing.T) {
	app := newTestEventsApp(t)
	acc := makeRelayAccount(0, "warn@gmail.com", "PRO", 0.9, 0.12)
	acc.LoginDate = today()
	if err := app.store.CreateAccount(&acc); err != nil {
		t.Fatal(err)
	}
	var notified int
	withRelayTestHooks(
		t,
		func(*App) ([]clientStatus, error) {
			return []clientStatus{
				{Target: targetIDE, Label: "IDE", Installed: true, AccountID: acc.ID, Email: acc.Email},
			}, nil
		},
		func(*App, context.Context, Account, clientTarget) (switchResult, error) { return switchResult{}, nil },
		func(string, string) { notified++ },
	)

	st := Settings{LowQuotaAlert: 20}
	alerted := app.alertLowQuota(st, map[string]bool{})
	alerted = app.alertLowQuota(st, alerted)
	if notified != 1 || len(alerted) != 1 {
		t.Fatalf("notified=%d alerted=%v, want 1", notified, alerted)
	}
	evs, err := app.store.ListEvents(acc.ID, 10)
	if err != nil || len(evs) != 1 || evs[0].Kind != eventAlert || evs[0].Level != levelWarn {
		t.Fatalf("expected 1 low-quota alert event, got %+v (err=%v)", evs, err)
	}
	if time.Unix(evs[0].CreatedAt, 0).IsZero() {
		t.Fatalf("event created_at should be set: %+v", evs[0])
	}
}

func TestSandboxServiceLogAndRelayFailureEvents(t *testing.T) {
	app := newTestEventsApp(t)
	acc := makeRelayAccount(0, "sbx@gmail.com", "PRO", 0.9, 0.05)
	acc.LoginDate = today()
	if err := app.store.CreateAccount(&acc); err != nil {
		t.Fatal(err)
	}
	// 沙盒日志首次标记停用写一条事件，重复相同 Error ID 去重。
	app.markSandboxServiceLogDisabled(profileDirName(acc.Email), "err-sbx-1", time.Now())
	app.markSandboxServiceLogDisabled(profileDirName(acc.Email), "err-sbx-1", time.Now())
	evs, err := app.store.ListEvents(acc.ID, 10)
	if err != nil || len(evs) != 1 || evs[0].Kind != eventAlert || evs[0].Level != levelDanger {
		t.Fatalf("expected 1 sandbox disabled alert event, got %+v (err=%v)", evs, err)
	}

	// 自动接力切号失败应写告警事件并去重（errSwitchBusy 不锁死后续重试）。
	cand := makeRelayAccount(99, "cand@gmail.com", "PRO", 0.95, 0.95)
	withRelayTestHooks(
		t,
		func(*App) ([]clientStatus, error) {
			return []clientStatus{{Target: targetCLI, Label: "CLI", Installed: true, AccountID: acc.ID, Email: acc.Email}}, nil
		},
		func(*App, context.Context, Account, clientTarget) (switchResult, error) {
			return switchResult{}, errors.New("network timeout with Bearer ya29.secret")
		},
		func(string, string) {},
	)
	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(origOut) })

	st := Settings{AutoSwitchCLI: true, LowQuotaAlert: 20, NextPool: poolAny, NextThreshold: 10}
	alerted := app.autoRelayLowQuotaCLI(context.Background(), st, []Account{acc, cand}, map[string]bool{})
	alerted = app.autoRelayLowQuotaCLI(context.Background(), st, []Account{acc, cand}, alerted)
	evs, _ = app.store.ListEvents(acc.ID, 10)
	if len(evs) != 2 || evs[0].Title != "CLI 自动接力失败" || strings.Contains(evs[0].Detail, "ya29.secret") {
		t.Fatalf("unexpected relay failure events: %+v", evs)
	}
	if strings.Contains(logBuf.String(), "ya29.secret") || !strings.Contains(logBuf.String(), eventRedactedToken) {
		t.Fatalf("relay failure log leaked or missed redaction: %s", logBuf.String())
	}
}

func TestWiredRoutesAndCSRFOriginGuard(t *testing.T) {
	app := newTestApp(t)
	h := app.routes()

	// 1. 无 CSRF 头写接口一律 403。
	for _, tc := range []struct{ method, path string }{
		{http.MethodDelete, "/api/events"},
		{http.MethodPost, "/api/proxy/probe"},
		{http.MethodPost, "/api/accounts/1/sandbox/ide-clone"},
	} {
		req := httptest.NewRequest(tc.method, "http://127.0.0.1:18080"+tc.path, strings.NewReader("{}"))
		req.Host = "127.0.0.1:18080"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s without CSRF header = %d, want 403", tc.method, tc.path, rec.Code)
		}
	}

	// 2. 携带非法 Origin 即使带 X-Requested-With 也必须 403。
	badOriginReq := httptest.NewRequest(http.MethodDelete, "http://127.0.0.1:18080/api/events", nil)
	badOriginReq.Host = "127.0.0.1:18080"
	badOriginReq.Header.Set("X-Requested-With", "gam")
	badOriginReq.Header.Set("Origin", "https://evil.example")
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badOriginReq)
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("foreign Origin = %d, want 403", badRec.Code)
	}

	// 3. 合法请求可正常命中 4 条新注册路由。
	getRec := doAppJSON(t, h, http.MethodGet, "/api/events", nil)
	if getRec.Code != http.StatusOK || strings.TrimSpace(getRec.Body.String()) != "[]" {
		t.Fatalf("GET /api/events = %d %s", getRec.Code, getRec.Body.String())
	}
	delRec := doAppJSON(t, h, http.MethodDelete, "/api/events", nil)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/events = %d %s", delRec.Code, delRec.Body.String())
	}
	probeRec := doAppJSON(t, h, http.MethodPost, "/api/proxy/probe", map[string]string{"proxy": "ftp://bad.example"})
	if probeRec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/proxy/probe invalid = %d %s, want 400", probeRec.Code, probeRec.Body.String())
	}
	cloneRec := doAppJSON(t, h, http.MethodPost, "/api/accounts/999999/sandbox/ide-clone", nil)
	if cloneRec.Code != http.StatusNotFound {
		t.Fatalf("POST /api/accounts/999999/sandbox/ide-clone = %d %s, want 404", cloneRec.Code, cloneRec.Body.String())
	}
}
