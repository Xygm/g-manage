package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func doGamReq(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "http://127.0.0.1:17800"+path, nil)
	req.Host = "127.0.0.1:17800"
	req.Header.Set("X-Requested-With", "gam")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestVaultSessionLifecycleAndRevealTotpSecret(t *testing.T) {
	app, h := newShareTestApp(t)
	st := app.store

	bothAcc := Account{
		Email:      "both@gmail.com",
		LoginDate:  "2026-11-01",
		RiskDays:   7,
		Password:   "MyPass#123",
		TotpSecret: "JBSWY3DPEHPK3PXP",
	}
	if err := st.CreateAccount(&bothAcc); err != nil {
		t.Fatalf("CreateAccount both: %v", err)
	}

	totpOnlyAcc := Account{
		Email:      "totponly@gmail.com",
		LoginDate:  "2026-11-01",
		RiskDays:   7,
		TotpSecret: "WER6NE636HISCJBM6JVRVT33RWFYQOJU",
	}
	if err := st.CreateAccount(&totpOnlyAcc); err != nil {
		t.Fatalf("CreateAccount totpOnly: %v", err)
	}

	// 1. 刚启动默认未解锁，读取凭据返回 401
	recSt := doGamReq(t, h, http.MethodGet, "/api/vault")
	if recSt.Code != http.StatusOK {
		t.Fatalf("GET /api/vault code = %d", recSt.Code)
	}
	var stResp struct {
		Unlocked bool `json:"unlocked"`
	}
	if err := json.Unmarshal(recSt.Body.Bytes(), &stResp); err != nil || stResp.Unlocked {
		t.Fatalf("初始应为未解锁: %+v, err=%v", stResp, err)
	}

	recLocked := doGamPost(t, h, fmt.Sprintf("/api/accounts/%d/reveal-password", bothAcc.ID), nil)
	if recLocked.Code != http.StatusUnauthorized {
		t.Fatalf("未解锁读取凭据应返回 401，实际 %d: %s", recLocked.Code, recLocked.Body.String())
	}

	// 2. 解锁后在进程运行期间保持解锁，可读取密码与原始 2FA 密钥（含仅存 2FA 密钥的账号）
	app.mu.Lock()
	app.vault.unlocked = true
	app.mu.Unlock()

	recBoth := doGamPost(t, h, fmt.Sprintf("/api/accounts/%d/reveal-password", bothAcc.ID), nil)
	if recBoth.Code != http.StatusOK {
		t.Fatalf("解锁后读取凭据失败 %d: %s", recBoth.Code, recBoth.Body.String())
	}
	var creds struct {
		Password         string `json:"password"`
		PreviousPassword string `json:"previous_password"`
		TotpSecret       string `json:"totp_secret"`
	}
	if err := json.Unmarshal(recBoth.Body.Bytes(), &creds); err != nil {
		t.Fatalf("unmarshal creds: %v", err)
	}
	if creds.Password != "MyPass#123" || creds.TotpSecret != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("返回凭据不匹配: %+v", creds)
	}

	recTotpOnly := doGamPost(t, h, fmt.Sprintf("/api/accounts/%d/reveal-password", totpOnlyAcc.ID), nil)
	if recTotpOnly.Code != http.StatusOK {
		t.Fatalf("仅存 2FA 密钥的账号读取失败 %d: %s", recTotpOnly.Code, recTotpOnly.Body.String())
	}
	var totpCreds struct {
		Password   string `json:"password"`
		TotpSecret string `json:"totp_secret"`
	}
	if err := json.Unmarshal(recTotpOnly.Body.Bytes(), &totpCreds); err != nil {
		t.Fatalf("unmarshal totpCreds: %v", err)
	}
	if totpCreds.Password != "" || totpCreds.TotpSecret != "WER6NE636HISCJBM6JVRVT33RWFYQOJU" {
		t.Fatalf("仅存 2FA 密钥返回不匹配: %+v", totpCreds)
	}

	// 3. 手动上锁后立即失效
	recLock := doGamPost(t, h, "/api/vault/lock", nil)
	if recLock.Code != http.StatusNoContent {
		t.Fatalf("POST /api/vault/lock code = %d", recLock.Code)
	}
	recAfterLock := doGamPost(t, h, fmt.Sprintf("/api/accounts/%d/reveal-password", bothAcc.ID), nil)
	if recAfterLock.Code != http.StatusUnauthorized {
		t.Fatalf("手动上锁后应返回 401，实际 %d", recAfterLock.Code)
	}

	// 4. 模拟退出重开（新建 App 实例连接同一数据库），自动处于未解锁状态
	restartedApp := &App{store: st, dataDir: app.dataDir, pending: map[string]pendingAuth{}}
	if restartedApp.vaultUnlocked() {
		t.Fatal("新启动的实例应处于未解锁状态")
	}
}
