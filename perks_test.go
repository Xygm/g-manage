package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func newTestApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	st, err := OpenStore(filepath.Join(dir, "accounts.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { st.db.Close() })
	return &App{
		store:   st,
		dataDir: dir,
		addr:    "127.0.0.1:18080",
		pending: map[string]pendingAuth{},
	}
}

func doAppJSON(t *testing.T, handler http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:18080"+path, &buf)
	req.Host = "127.0.0.1:18080"
	req.Header.Set("X-Requested-With", "gam")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestPerksPatchMergeAndClear(t *testing.T) {
	app := newTestApp(t)
	h := app.routes()

	acc := Account{Email: "pro1@gmail.com", LoginDate: "2026-11-20", RiskDays: 7}
	if err := acc.normalize(); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if err := app.store.CreateAccount(&acc); err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	idStr := strconv.FormatInt(acc.ID, 10)

	// 1. 设置自动续费与扣费日，应自动锁定 billing_manual=true
	rec := doAppJSON(t, h, http.MethodPatch, "/api/accounts/"+idStr+"/perks", map[string]any{
		"tier_override": "pro",
		"billing_state": "auto_renew",
		"renewal_date":  "2026-11-29",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("step 1 status=%d body=%s", rec.Code, rec.Body.String())
	}
	var v AccountView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("unmarshal view: %v", err)
	}
	if v.Perks == nil || v.Perks.TierOverride != "PRO" || v.Perks.BillingState != "auto_renew" || v.Perks.RenewalDate != "2026-11-29" || !v.Perks.BillingManual {
		t.Fatalf("unexpected perks after step 1: %+v", v.Perks)
	}

	// 2. 单独标记本月 API 赠金已领 + Flow 积分，不应冲掉已有的账期与档位
	rec = doAppJSON(t, h, http.MethodPatch, "/api/accounts/"+idStr+"/perks", map[string]any{
		"api_credit_claimed_month": "2026-11",
		"flow_credits":             1050,
		"colab_cu":                 200.5,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("step 2 status=%d body=%s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	if v.Perks == nil || v.Perks.BillingState != "auto_renew" || v.Perks.APICreditClaimedMonth != "2026-11" ||
		v.Perks.FlowCredits == nil || *v.Perks.FlowCredits != 1050 || v.Perks.ColabCU == nil || *v.Perks.ColabCU != 200.5 {
		t.Fatalf("unexpected perks after step 2: %+v", v.Perks)
	}

	// 3. 非法格式应返回 400 且不破坏已有数据
	bad := doAppJSON(t, h, http.MethodPatch, "/api/accounts/"+idStr+"/perks", map[string]any{
		"renewal_date": "2026/13/40",
	})
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid date, got %d", bad.Code)
	}

	// 4. 全部清空后 perks 回归 nil（不留空 JSON 对象）
	rec = doAppJSON(t, h, http.MethodPatch, "/api/accounts/"+idStr+"/perks", map[string]any{
		"tier_override":            "",
		"billing_state":            "",
		"renewal_date":             "",
		"api_credit_claimed_month": "",
		"clear_flow_credits":       true,
		"clear_colab_cu":           true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("step 4 status=%d body=%s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	if v.Perks != nil {
		t.Fatalf("expected nil perks when empty, got %+v", v.Perks)
	}
}

func TestUpdatePerksConcurrentNoLostUpdate(t *testing.T) {
	app := newTestApp(t)
	acc := Account{Email: "race@gmail.com", LoginDate: "2026-11-20", RiskDays: 7}
	_ = acc.normalize()
	if err := app.store.CreateAccount(&acc); err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		_, _ = app.store.UpdatePerks(acc.ID, func(p *AccountPerks) (bool, error) {
			p.BillingState = "cancelled"
			p.RenewalDate = "2026-12-20"
			p.BillingManual = true
			return false, nil
		})
	}()
	go func() {
		defer wg.Done()
		_, _ = app.store.UpdatePerks(acc.ID, func(p *AccountPerks) (bool, error) {
			v := 1045
			p.FlowCredits = &v
			return true, nil
		})
	}()
	go func() {
		defer wg.Done()
		_, _ = app.store.UpdatePerks(acc.ID, func(p *AccountPerks) (bool, error) {
			cu := 1000.0
			p.ColabCU = &cu
			return true, nil
		})
	}()
	go func() {
		defer wg.Done()
		_, _ = app.store.UpdatePerks(acc.ID, func(p *AccountPerks) (bool, error) {
			p.APICreditClaimedMonth = "2026-11"
			return false, nil
		})
	}()
	wg.Wait()

	saved, err := app.store.GetAccount(acc.ID)
	if err != nil {
		t.Fatalf("GetAccount: %v", err)
	}
	v := app.view(saved, "2026-11-26")
	if v.Perks == nil || v.Perks.BillingState != "cancelled" || v.Perks.APICreditClaimedMonth != "2026-11" ||
		v.Perks.FlowCredits == nil || *v.Perks.FlowCredits != 1045 || v.Perks.ColabCU == nil || *v.Perks.ColabCU != 1000 || v.PerksAt == 0 {
		t.Fatalf("concurrent update lost fields: perks=%+v perks_at=%d", v.Perks, v.PerksAt)
	}
}

func TestSingleAccountDetachChromeAndOpenTargets(t *testing.T) {
	app := newTestApp(t)
	h := app.routes()

	a1 := Account{Email: "c1@gmail.com", LoginDate: "2026-11-20", RiskDays: 7, ProfileDir: "/tmp/chrome", ChromeProfile: "Profile 1"}
	a2 := Account{Email: "c2@gmail.com", LoginDate: "2026-11-20", RiskDays: 7, ProfileDir: "/tmp/chrome", ChromeProfile: "Profile 2"}
	_ = a1.normalize()
	_ = a2.normalize()
	_ = app.store.CreateAccount(&a1)
	_ = app.store.CreateAccount(&a2)

	rec := doAppJSON(t, h, http.MethodPost, "/api/accounts/"+strconv.FormatInt(a1.ID, 10)+"/detach-chrome", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("detach single status=%d body=%s", rec.Code, rec.Body.String())
	}
	s1, _ := app.store.GetAccount(a1.ID)
	s2, _ := app.store.GetAccount(a2.ID)
	if s1.ChromeProfile != "" || s1.ProfileDir != "" {
		t.Fatalf("a1 should be detached, got dir=%q profile=%q", s1.ProfileDir, s1.ChromeProfile)
	}
	if s2.ChromeProfile != "Profile 2" {
		t.Fatalf("a2 should remain untouched, got profile=%q", s2.ChromeProfile)
	}

	for _, target := range []string{"one", "one_settings", "subscriptions", "flow", "colab", "benefits", "family"} {
		if openTargets[target] == "" {
			t.Fatalf("missing openTarget %q", target)
		}
	}
}

func TestFamilySeatsAndMetadataPatch(t *testing.T) {
	app := newTestApp(t)
	h := app.routes()

	acc := Account{Email: "head@gmail.com", LoginDate: "2026-11-20", RiskDays: 7}
	_ = acc.normalize()
	if err := app.store.CreateAccount(&acc); err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	idStr := strconv.FormatInt(acc.ID, 10)

	// 1. 直接提交席位列表：应自动升为 manager，并算出已加入 3 人（含车头）+ 待接受 1 人
	rec := doAppJSON(t, h, http.MethodPatch, "/api/accounts/"+idStr+"/perks", map[string]any{
		"account_region":    "us",
		"family_one_shared": false,
		"family_seats": []map[string]any{
			{"slot": 1, "email": "Sub.One@gmail.com", "status": "joined", "note": "自用子号", "expires_at": "2026-12-25"},
			{"slot": 3, "email": "buyer@gmail.com", "status": "invited", "note": "闲鱼老张 ¥35", "expires_at": "2026-12-01"},
			{"slot": 2, "note": "预留车友小李", "expires_at": "2026-12-10"},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch family seats status=%d body=%s", rec.Code, rec.Body.String())
	}
	var v AccountView
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	if v.Perks == nil || v.Perks.FamilyRole != "manager" || v.Perks.FamilyMembers != 3 || v.Perks.FamilyPending != 1 {
		t.Fatalf("unexpected family counts: %+v", v.Perks)
	}
	if v.Perks.AccountRegion != "US" || v.Perks.FamilyOneShared == nil || *v.Perks.FamilyOneShared != false {
		t.Fatalf("unexpected region/shared state: %+v", v.Perks)
	}
	if len(v.Perks.FamilySeats) != 3 || v.Perks.FamilySeats[0].Slot != 1 || v.Perks.FamilySeats[1].Slot != 2 || v.Perks.FamilySeats[2].Slot != 3 {
		t.Fatalf("seats not sorted by slot: %+v", v.Perks.FamilySeats)
	}

	// 2. 同一个 Gmail（即使带点变形）不能重复占两个坑位
	dup := doAppJSON(t, h, http.MethodPatch, "/api/accounts/"+idStr+"/perks", map[string]any{
		"family_seats": []map[string]any{
			{"slot": 1, "email": "subone@gmail.com"},
			{"slot": 2, "email": "sub.one@gmail.com"},
		},
	})
	if dup.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for duplicate canonical Gmail in seats, got %d", dup.Code)
	}

	// 3. 队员绑定车头与记录 12 个月换组退组日期
	sub := Account{Email: "member1@gmail.com", LoginDate: "2026-11-20", RiskDays: 7}
	_ = sub.normalize()
	_ = app.store.CreateAccount(&sub)
	subID := strconv.FormatInt(sub.ID, 10)

	recSub := doAppJSON(t, h, http.MethodPatch, "/api/accounts/"+subID+"/perks", map[string]any{
		"family_manager":   "head@gmail.com",
		"family_left_date": "2026-06-15",
	})
	if recSub.Code != http.StatusOK {
		t.Fatalf("patch member status=%d body=%s", recSub.Code, recSub.Body.String())
	}
	var sv AccountView
	_ = json.Unmarshal(recSub.Body.Bytes(), &sv)
	if sv.Perks == nil || sv.Perks.FamilyRole != "member" || sv.Perks.FamilyManager != "head@gmail.com" || sv.Perks.FamilyLeftDate != "2026-06-15" {
		t.Fatalf("unexpected member perks: %+v", sv.Perks)
	}

	// 4. 验证双向自动归属：sub (member1@gmail.com) 绑定本库主号 head@gmail.com 后，head 的席位台账应自动补入 member1@gmail.com
	headAfter, err := app.store.GetAccount(acc.ID)
	if err != nil {
		t.Fatalf("GetAccount head: %v", err)
	}
	hv := app.view(headAfter, "2026-11-26")
	foundMember1 := false
	for _, s := range hv.Perks.FamilySeats {
		if s.Email == "member1@gmail.com" {
			foundMember1 = true
			break
		}
	}
	if !foundMember1 {
		t.Fatalf("expected member1@gmail.com auto-reconciled into local manager seats, got %+v", hv.Perks.FamilySeats)
	}

	// 5. 验证正向自动归属：主号席位里有 Sub.One@gmail.com，当本库存在 subone@gmail.com 时自动标为归属 head@gmail.com
	subLocal := Account{Email: "subone@gmail.com", LoginDate: "2026-11-20", RiskDays: 7}
	_ = subLocal.normalize()
	_ = app.store.CreateAccount(&subLocal)
	app.reconcileFamilyLinks(headAfter)

	subLocalSaved, _ := app.store.GetAccount(subLocal.ID)
	slv := app.view(subLocalSaved, "2026-11-26")
	if slv.Perks == nil || slv.Perks.FamilyRole != "member" || slv.Perks.FamilyManager != "head@gmail.com" {
		t.Fatalf("expected subone@gmail.com auto-attributed to head@gmail.com, got %+v", slv.Perks)
	}

	// 6. 外部家庭组账号（主号不在本库）应保留外部主号邮箱与姓名标识，且已登录独立浏览器的普通 Free 号也纳入批量同步候选
	extAcc := Account{Email: "extmember@gmail.com", LoginDate: "2026-11-20", RiskDays: 7}
	_ = extAcc.normalize()
	_ = app.store.CreateAccount(&extAcc)
	extID := strconv.FormatInt(extAcc.ID, 10)
	recExt := doAppJSON(t, h, http.MethodPatch, "/api/accounts/"+extID+"/perks", map[string]any{
		"family_role":         "member",
		"family_manager":      "stranger.boss@gmail.com",
		"family_manager_name": "Stranger Boss",
	})
	if recExt.Code != http.StatusOK {
		t.Fatalf("patch external member status=%d body=%s", recExt.Code, recExt.Body.String())
	}
	var ev AccountView
	_ = json.Unmarshal(recExt.Body.Bytes(), &ev)
	if ev.Perks == nil || ev.Perks.FamilyManager != "stranger.boss@gmail.com" || ev.Perks.FamilyManagerName != "Stranger Boss" {
		t.Fatalf("unexpected external member perks: %+v", ev.Perks)
	}

	freeAcc := Account{Email: "freelogged@gmail.com", LoginDate: "2026-11-20", RiskDays: 7}
	_ = freeAcc.normalize()
	_ = app.store.CreateAccount(&freeAcc)
	if app.isPerksCandidate(freeAcc) {
		t.Fatalf("expected uninitialized free account without cookies to be false")
	}
	cookieDir := filepath.Join(app.profilePath(freeAcc), "Default", "Network")
	_ = os.MkdirAll(cookieDir, 0o755)
	_ = os.WriteFile(filepath.Join(cookieDir, "Cookies"), []byte("sqlite-cookie-stub"), 0o644)
	if !app.isPerksCandidate(freeAcc) {
		t.Fatalf("expected standalone-browser account with Cookies to be included in batch perks/family sync")
	}

	// 7. 验证旧串号自愈与同组室友全员名册同步：
	// 假设 sibA (neyehgag@gmail.com) 曾被误标成 manager，当同组室友 sibB (anon3@gmail.com) 同步到真外部管理员「وجدي الحر」及 3 人名册后，
	// sibA 自动纠偏恢复为 member、清空误填的无备注坑位，并同步拿到 3 人完整名册。
	sibA := Account{Email: "neyehgag@gmail.com", LoginDate: "2026-11-20", RiskDays: 7}
	sibB := Account{Email: "anon3@gmail.com", LoginDate: "2026-11-20", RiskDays: 7}
	_ = sibA.normalize()
	_ = sibB.normalize()
	_ = app.store.CreateAccount(&sibA)
	_ = app.store.CreateAccount(&sibB)

	_, _ = app.store.UpdatePerks(sibA.ID, func(p *AccountPerks) (bool, error) {
		p.FamilyRole = "manager"
		p.FamilySeats = []FamilySeat{{Slot: 1, Email: "anon3@gmail.com", Status: "joined"}}
		return true, nil
	})
	savedSibB, _ := app.store.UpdatePerks(sibB.ID, func(p *AccountPerks) (bool, error) {
		p.FamilyRole = "member"
		p.FamilyMembers = 3
		p.FamilyManager = ""
		p.FamilyManagerName = "وجدي الحر"
		p.FamilyRoster = []FamilyRosterMember{
			{Role: "manager", Name: "وجدي الحر"},
			{Role: "member", Email: "neyehgag@gmail.com", Name: "Katelin Graveline"},
			{Role: "member", Email: "anon3@gmail.com", IsSelf: true},
		}
		return true, nil
	})
	app.reconcileFamilyLinks(savedSibB)

	healedA, _ := app.store.GetAccount(sibA.ID)
	hav := app.view(healedA, "2026-11-26")
	if hav.Perks == nil || hav.Perks.FamilyRole != "member" || len(hav.Perks.FamilySeats) != 0 ||
		hav.Perks.FamilyManagerName != "وجدي الحر" || len(hav.Perks.FamilyRoster) != 3 || !hav.Perks.FamilyRoster[1].IsSelf {
		t.Fatalf("expected sibA healed to external group member with 3-person roster, got %+v", hav.Perks)
	}

	// 8. 验证真主号 wjdyalhr@gmail.com 同步及启动期 healStaleFamilyLinks：
	// 即使 neyehgag 之前残留了 perks_at=0 的反向错误 manager 坑位，启动自愈与主号同步都能彻底翻转归正，且不误伤真实双向确认组。
	wjdy := Account{Email: "wjdyalhr@gmail.com", LoginDate: "2026-11-20", RiskDays: 7}
	_ = wjdy.normalize()
	_ = app.store.CreateAccount(&wjdy)
	_, _ = app.store.UpdatePerks(wjdy.ID, func(p *AccountPerks) (bool, error) {
		p.WebTier = "ULTRA_20X"
		p.FamilyRole = "member"
		p.FamilyMembers = 3
		return true, nil
	})
	_, _ = app.store.UpdatePerks(sibA.ID, func(p *AccountPerks) (bool, error) {
		p.FamilyRole = "manager"
		p.FamilyMembers = 3
		p.FamilySeats = []FamilySeat{{Slot: 1, Email: "wjdyalhr@gmail.com", Status: "joined"}}
		return false, nil
	})
	// 把 sibA 的 perks_at 置 0 模拟从未独立同步过的纯反推脏数据
	_, _ = app.store.db.Exec(`UPDATE accounts SET perks_at = 0 WHERE id = ?`, sibA.ID)

	app.healStaleFamilyLinks()
	sibACleaned, _ := app.store.GetAccount(sibA.ID)
	if strings.Contains(sibACleaned.PerksJSON, "wjdyalhr@gmail.com") {
		t.Fatalf("expected healStaleFamilyLinks to remove unbacked wjdyalhr seat from perks_at=0 account, got %s", sibACleaned.PerksJSON)
	}

	// 随后真主号 wjdyalhr 同步出 manager 身份与两个成员（含不在本库的外部第 3 人），sibA 自动归属到 wjdyalhr 名下
	wjdySynced, _ := app.store.UpdatePerks(wjdy.ID, func(p *AccountPerks) (bool, error) {
		p.FamilyRole = "manager"
		p.FamilyMembers = 3
		p.FamilySeats = []FamilySeat{
			{Slot: 1, Email: "neyehgag@gmail.com", Name: "Katelin Graveline", Status: "joined"},
			{Slot: 2, Email: "outsider3@gmail.com", Status: "joined"},
		}
		p.FamilyRoster = []FamilyRosterMember{
			{Role: "manager", Email: "wjdyalhr@gmail.com", Name: "وجدي الحر", IsSelf: true},
			{Role: "member", Email: "neyehgag@gmail.com", Name: "Katelin Graveline"},
			{Role: "member", Email: "outsider3@gmail.com"},
		}
		return true, nil
	})
	app.reconcileFamilyLinks(wjdySynced)

	sibAAttributed, _ := app.store.GetAccount(sibA.ID)
	sav := app.view(sibAAttributed, "2026-11-26")
	if sav.Perks == nil || sav.Perks.FamilyRole != "member" || sav.Perks.FamilyManager != "wjdyalhr@gmail.com" || len(sav.Perks.FamilyRoster) != 3 {
		t.Fatalf("expected neyehgag attributed under wjdyalhr@gmail.com with 3-person roster, got %+v", sav.Perks)
	}
}
