package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 1x1 透明合法 PNG，用于验证跨机头像随包迁移。
var tinyPNG = func() []byte {
	b, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	if err != nil {
		panic(err)
	}
	return b
}()

func newShareTestApp(t *testing.T) (*App, http.Handler) {
	t.Helper()
	dir := t.TempDir()
	st, err := OpenStore(filepath.Join(dir, "gam.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = st.db.Close() })
	app := &App{store: st, dataDir: dir, addr: "127.0.0.1:17800", pending: map[string]pendingAuth{}}
	return app, app.routes()
}

func doGamPost(t *testing.T, h http.Handler, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal req: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:17800"+path, bytes.NewReader(raw))
	req.Host = "127.0.0.1:17800"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "gam")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestShareEncryptedRoundTripAndPathStripping(t *testing.T) {
	srcApp, srcH := newShareTestApp(t)

	// 写入标签配色与本机特定设置（跨机导出不应携带 ChromePath / DefaultProxy）
	if err := srcApp.store.SaveSettings(Settings{
		ChromePath:   `C:\Program Files\Google\Chrome\Application\chrome.exe`,
		DefaultProxy: "socks5://127.0.0.1:10808",
		TagColors:    map[string]string{"ultra车1": "violet", "闲置": "amber"},
	}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	perksRaw := `{"web_tier":"ULTRA","billing_state":"auto_renew","renewal_date":"2026-12-20","family_role":"manager","family_members":2,"family_seats":[{"slot":1,"email":"kid@gmail.com","status":"joined","note":"朋友拼车"}]}`
	quotaRaw := `{"tier":"ULTRA","groups":[{"display_name":"Claude","buckets":[{"window":"5h","remaining_fraction":0.85}]}]}`

	acc := Account{
		Email:         "boss@gmail.com",
		Note:          "主力车头",
		Tags:          []string{"Ultra车1"},
		LoginDate:     "2026-11-01",
		RiskDays:      7,
		Proxy:         "http://127.0.0.1:7899",
		ProfileDir:    `C:\Users\Alice\AppData\Local\Google\Chrome\User Data`,
		ChromeProfile: "Profile 3",
		RefreshToken:  "1//0g-test-refresh-token",
		QuotaJSON:     quotaRaw,
		QuotaAt:       1700000100,
		Password:      "TopSecret#2026",
		TotpSecret:    "JBSWY3DPEHPK3PXP",
		DeviceProfile: `{"machine_id":"m-123"}`,
		PerksJSON:     perksRaw,
		PerksAt:       1700000200,
	}
	if err := srcApp.store.CreateAccount(&acc); err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	// 写入本机头像文件
	avatarDst := srcApp.savedAvatarPath(acc.Email)
	if err := os.MkdirAll(filepath.Dir(avatarDst), 0o755); err != nil {
		t.Fatalf("mkdir avatar: %v", err)
	}
	if err := os.WriteFile(avatarDst, tinyPNG, 0o644); err != nil {
		t.Fatalf("write avatar: %v", err)
	}

	// 1. 未解锁电脑密码时勾选导出密码应返回 401
	recLocked := doGamPost(t, srcH, "/api/share/export", shareExportReq{
		IDs:                []int64{acc.ID},
		IncludeCredentials: true,
		IncludeAuth:        true,
		IncludePerks:       true,
		IncludeProxy:       false,
		Passphrase:         "my-secret-888",
	})
	if recLocked.Code != http.StatusUnauthorized {
		t.Fatalf("未解锁导出密码应返回 401，实际 %d: %s", recLocked.Code, recLocked.Body.String())
	}

	// 2. 关闭 IncludeCredentials 时，即使未解锁也允许直接导出
	recNoCred := doGamPost(t, srcH, "/api/share/export", shareExportReq{
		IDs:                []int64{acc.ID},
		IncludeCredentials: false,
		IncludeAuth:        true,
		IncludePerks:       true,
		IncludeProxy:       false,
	})
	if recNoCred.Code != http.StatusOK {
		t.Fatalf("不含密码导出应无需解锁直接成功，实际 %d: %s", recNoCred.Code, recNoCred.Body.String())
	}

	// 3. 解锁后带口令加密导出完整包（不含单号代理）
	srcApp.mu.Lock()
	srcApp.vault.unlocked = true
	srcApp.mu.Unlock()

	recExp := doGamPost(t, srcH, "/api/share/export", shareExportReq{
		IDs:                []int64{acc.ID},
		IncludeCredentials: true,
		IncludeAuth:        true,
		IncludePerks:       true,
		IncludeProxy:       false,
		Passphrase:         "my-secret-888",
	})
	if recExp.Code != http.StatusOK {
		t.Fatalf("加密导出失败 %d: %s", recExp.Code, recExp.Body.String())
	}
	var expResp struct {
		Path      string `json:"path"`
		Encrypted bool   `json:"encrypted"`
		Count     int    `json:"count"`
	}
	if err := json.Unmarshal(recExp.Body.Bytes(), &expResp); err != nil {
		t.Fatalf("unmarshal export resp: %v", err)
	}
	if !expResp.Encrypted || expResp.Count != 1 {
		t.Fatalf("导出响应不符合预期: %+v", expResp)
	}
	pkgBytes, err := os.ReadFile(expResp.Path)
	if err != nil {
		t.Fatalf("读取导出的 .gam 文件失败: %v", err)
	}
	pkgStr := string(pkgBytes)
	if strings.Contains(pkgStr, "TopSecret#2026") || strings.Contains(pkgStr, "boss@gmail.com") {
		t.Fatalf("加密分享包不应在明文层暴露邮箱或密码！")
	}

	// 4. 在另一台全新目标实例上预览与导入
	dstApp, dstH := newShareTestApp(t)

	// 4a. 不传口令预览 -> needs_passphrase = true
	recPrevNeed := doGamPost(t, dstH, "/api/share/preview", map[string]string{"raw": pkgStr})
	if recPrevNeed.Code != http.StatusOK {
		t.Fatalf("预览加密包应返回 200 needs_passphrase，实际 %d", recPrevNeed.Code)
	}
	if !strings.Contains(recPrevNeed.Body.String(), `"needs_passphrase":true`) {
		t.Fatalf("预期 needs_passphrase=true，实际 %s", recPrevNeed.Body.String())
	}

	// 4b. 错误口令预览 -> 400
	recPrevBad := doGamPost(t, dstH, "/api/share/preview", map[string]string{"raw": pkgStr, "passphrase": "wrong"})
	if recPrevBad.Code != http.StatusBadRequest {
		t.Fatalf("错误口令应返回 400，实际 %d", recPrevBad.Code)
	}

	// 4c. 篡改密文 -> GCM 认证拦截 400
	var tampered shareEnvelope
	_ = json.Unmarshal(pkgBytes, &tampered)
	tampered.Ciphertext = "AAAA" + tampered.Ciphertext[4:]
	tamperedRaw, _ := json.Marshal(tampered)
	recTampered := doGamPost(t, dstH, "/api/share/preview", map[string]string{"raw": string(tamperedRaw), "passphrase": "my-secret-888"})
	if recTampered.Code != http.StatusBadRequest {
		t.Fatalf("篡改密文应被 AES-GCM 拦截返回 400，实际 %d", recTampered.Code)
	}

	// 4d. 正确口令预览 -> 返回账号摘要，且绝不泄露密码/Token 明文
	recPrevOK := doGamPost(t, dstH, "/api/share/preview", map[string]string{"raw": pkgStr, "passphrase": "my-secret-888"})
	if recPrevOK.Code != http.StatusOK {
		t.Fatalf("正确口令预览失败 %d: %s", recPrevOK.Code, recPrevOK.Body.String())
	}
	if strings.Contains(recPrevOK.Body.String(), "TopSecret#2026") || strings.Contains(recPrevOK.Body.String(), "1//0g-test") {
		t.Fatalf("预览接口不得回传明文密码或 RefreshToken: %s", recPrevOK.Body.String())
	}

	// 4e. 执行导入
	recImp := doGamPost(t, dstH, "/api/share/import", map[string]any{
		"raw":        pkgStr,
		"passphrase": "my-secret-888",
		"mode":       "fill",
	})
	if recImp.Code != http.StatusOK {
		t.Fatalf("导入失败 %d: %s", recImp.Code, recImp.Body.String())
	}

	imported, err := dstApp.store.FindByEmail("boss@gmail.com")
	if err != nil {
		t.Fatalf("FindByEmail: %v", err)
	}
	if imported.Password != "TopSecret#2026" || imported.TotpSecret != "JBSWY3DPEHPK3PXP" || imported.RefreshToken != "1//0g-test-refresh-token" {
		t.Fatalf("凭据或 Token 未完整恢复: %+v", imported)
	}
	if imported.Proxy != "" {
		t.Fatalf("未勾选代理时不应导出单号代理，实际 %q", imported.Proxy)
	}
	if imported.ProfileDir != "" || imported.ChromeProfile != "" {
		t.Fatalf("跨机分享包必须剥离原机浏览器路径，实际 ProfileDir=%q ChromeProfile=%q", imported.ProfileDir, imported.ChromeProfile)
	}
	if imported.QuotaJSON == "" || imported.PerksJSON == "" {
		t.Fatalf("额度快照与会员权益应随包恢复: quota=%q perks=%q", imported.QuotaJSON, imported.PerksJSON)
	}
	if !fileExists(dstApp.savedAvatarPath("boss@gmail.com")) {
		t.Fatalf("头像 PNG 应随分享包落盘到目标机 avatars 目录")
	}
	dstSt, _ := dstApp.store.GetSettings()
	if dstSt.ChromePath != "" || dstSt.DefaultProxy != "" {
		t.Fatalf("跨机分享包不得污染目标机的 ChromePath / DefaultProxy: %+v", dstSt)
	}
	if dstSt.TagColors["ultra车1"] != "violet" || dstSt.TagColors["闲置"] != "" {
		t.Fatalf("应仅携带所选账号用到的标签颜色，实际: %+v", dstSt.TagColors)
	}
}

func TestShareConflictModesAndFamilyReconcile(t *testing.T) {
	dstApp, dstH := newShareTestApp(t)

	// 目标机已存在同名号（有旧密码、手锁了账期、缺 2FA），且已存在子号 kid@gmail.com
	existing := Account{
		Email:      "boss@gmail.com",
		Note:       "本机旧备注",
		Tags:       []string{"本地标签"},
		LoginDate:  "2026-10-01",
		RiskDays:   7,
		Password:   "OldPassword111",
		PerksJSON:  `{"billing_manual":true,"billing_state":"cancelled","renewal_date":"2026-12-31"}`,
		ProfileDir: "/local/custom/profile",
	}
	if err := dstApp.store.CreateAccount(&existing); err != nil {
		t.Fatalf("CreateAccount existing: %v", err)
	}
	kid := Account{
		Email:     "kid@gmail.com",
		LoginDate: "2026-10-05",
		RiskDays:  7,
	}
	if err := dstApp.store.CreateAccount(&kid); err != nil {
		t.Fatalf("CreateAccount kid: %v", err)
	}

	// 构造一个明文 v2 分享包（带新密码、新备注、2FA、车头席位指向 kid@gmail.com）
	env := shareEnvelope{
		App:        backupAppName,
		Kind:       shareKind,
		Version:    shareVersion,
		ExportedAt: time.Now().Format(time.RFC3339),
		Encrypted:  false,
		Payload: &sharePayload{
			Options: shareOptions{IncludeCredentials: true, IncludeAuth: true, IncludePerks: true},
			Accounts: []shareAccount{
				{
					Email:      "b.oss@gmail.com", // Gmail 点号别名也应准确识别为同一账号！
					Note:       "分享包新备注",
					Tags:       []string{"车头标签"},
					LoginDate:  "2099-12-31", // 未来时区日期应自动截断至今天而不报错
					RiskDays:   14,
					Password:   "NewPassword999",
					TotpSecret: "JBSWY3DPEHPK3PXP",
					Perks:      json.RawMessage(`{"web_tier":"ULTRA","family_role":"manager","family_members":2,"family_seats":[{"slot":1,"email":"kid@gmail.com","status":"joined"}]}`),
					PerksAt:    1700000500,
				},
			},
		},
	}
	rawBytes, _ := json.Marshal(env)
	rawStr := string(rawBytes)

	// 1. mode = "fill"：保留 OldPassword111 与本机旧备注，但补上空缺的 TotpSecret
	recFill := doGamPost(t, dstH, "/api/share/import", map[string]any{
		"raw":  rawStr,
		"mode": "fill",
	})
	if recFill.Code != http.StatusOK {
		t.Fatalf("fill import failed: %s", recFill.Body.String())
	}
	afterFill, _ := dstApp.store.GetAccount(existing.ID)
	if afterFill.Password != "OldPassword111" || afterFill.Note != "本机旧备注" {
		t.Fatalf("fill 模式不应覆盖已有密码与备注: %+v", afterFill)
	}
	if afterFill.TotpSecret != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("fill 模式应补齐空缺的 2FA: %+v", afterFill)
	}

	// 2. mode = "overwrite"：更新密码、备注、合并标签、更新家庭组权益，同时保留本机 ProfileDir 与未冲突的 BillingManual！
	recOver := doGamPost(t, dstH, "/api/share/import", map[string]any{
		"raw":  rawStr,
		"mode": "overwrite",
	})
	if recOver.Code != http.StatusOK {
		t.Fatalf("overwrite import failed: %s", recOver.Body.String())
	}
	afterOver, _ := dstApp.store.GetAccount(existing.ID)
	if afterOver.Password != "NewPassword999" || afterOver.Note != "分享包新备注" {
		t.Fatalf("overwrite 模式应更新密码与备注: %+v", afterOver)
	}
	if afterOver.ProfileDir != "/local/custom/profile" {
		t.Fatalf("overwrite 模式绝不能冲掉本机原有的浏览器目录绑定: %q", afterOver.ProfileDir)
	}
	var mergedPerks AccountPerks
	_ = json.Unmarshal([]byte(afterOver.PerksJSON), &mergedPerks)
	if mergedPerks.FamilyRole != "manager" || !mergedPerks.BillingManual || mergedPerks.RenewalDate != "2026-12-31" {
		t.Fatalf("overwrite 模式应更新家庭组并保留未冲突的手工账期锁: %+v", mergedPerks)
	}

	// 验证子号 kid@gmail.com 已被 reconcileFamilyLinks 自动反向关联车头
	afterKid, _ := dstApp.store.GetAccount(kid.ID)
	var kidPerks AccountPerks
	_ = json.Unmarshal([]byte(afterKid.PerksJSON), &kidPerks)
	if kidPerks.FamilyRole != "member" || kidPerks.FamilyManager != "boss@gmail.com" {
		t.Fatalf("导入车头后本机在库子号应自动认亲，实际: %+v", kidPerks)
	}
}

func TestExportRTFormatAndVaultCheck(t *testing.T) {
	app, h := newShareTestApp(t)

	a1 := Account{
		Email:        "first@gmail.com",
		LoginDate:    "2026-11-01",
		RiskDays:     7,
		Password:     "Pw#111",
		TotpSecret:   "JBSWY3DPEHPK3PXP",
		RefreshToken: "1//06token_first",
	}
	a2 := Account{
		Email:        "second@gmail.com",
		LoginDate:    "2026-11-01",
		RiskDays:     7,
		Password:     "Pw#222",
		TotpSecret:   "WER6NE636HISCJBM6JVRVT33RWFYQOJU",
		RefreshToken: "1//06token_second",
	}
	if err := app.store.CreateAccount(&a1); err != nil {
		t.Fatal(err)
	}
	if err := app.store.CreateAccount(&a2); err != nil {
		t.Fatal(err)
	}

	// 1. 未传 IDs 应提示先勾选
	recEmpty := doGamPost(t, h, "/api/accounts/export-rt", exportRTReq{})
	if recEmpty.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when ids empty, got %d", recEmpty.Code)
	}

	// 2. 未解锁电脑密码时导出含密码/2FA 账号应返回 401
	recLocked := doGamPost(t, h, "/api/accounts/export-rt", exportRTReq{IDs: []int64{a2.ID, a1.ID}})
	if recLocked.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when vault locked, got %d: %s", recLocked.Code, recLocked.Body.String())
	}

	// 3. 解锁后按传入 IDs 顺序导出 邮箱----密码----2FA----RT 并落盘
	app.mu.Lock()
	app.vault.unlocked = true
	app.mu.Unlock()

	recOK := doGamPost(t, h, "/api/accounts/export-rt", exportRTReq{IDs: []int64{a2.ID, a1.ID}})
	if recOK.Code != http.StatusOK {
		t.Fatalf("export-rt failed %d: %s", recOK.Code, recOK.Body.String())
	}
	var resp struct {
		Count   int    `json:"count"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(recOK.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	wantContent := "second@gmail.com----Pw#222----WER6NE636HISCJBM6JVRVT33RWFYQOJU----1//06token_second\nfirst@gmail.com----Pw#111----JBSWY3DPEHPK3PXP----1//06token_first"
	if resp.Count != 2 || resp.Content != wantContent {
		t.Fatalf("unexpected resp: count=%d content=%q want=%q", resp.Count, resp.Content, wantContent)
	}
	if _, err := os.Stat(filepath.Join(app.dataDir, "exports")); !os.IsNotExist(err) {
		t.Fatalf("expected export-rt not to write files to exports/, err=%v", err)
	}
}
