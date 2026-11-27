package main

import "testing"

// 导入已有的号时只补空着的字段，已有的密码、Token、备注绝不被覆盖；只有这次真的存进去的 Token 才需要验证。
func TestUpsertImportedFillsBlanksOnly(t *testing.T) {
	a := newTestApp(t)
	orig := Account{Email: "a@gmail.com", Note: "老备注", Password: "old-pw", LoginDate: "2026-11-01", RiskDays: 7}
	if err := a.store.CreateAccount(&orig); err != nil {
		t.Fatal(err)
	}

	in := Account{Email: "a@gmail.com", Note: "辅助邮箱：b@outlook.com", Password: "new-pw", TotpSecret: "JBSWY3DPEHPK3PXP", RefreshToken: "1//tok", LoginDate: "2026-11-26", RiskDays: 7}
	status, id, tokenSet, err := a.upsertImported(in)
	if err != nil || status != importUpdated || id != orig.ID || !tokenSet {
		t.Fatalf("first import: status=%q id=%d tokenSet=%v err=%v", status, id, tokenSet, err)
	}
	got, _ := a.store.GetAccount(orig.ID)
	if got.Password != "old-pw" || got.Note != "老备注" || got.LoginDate != "2026-11-01" {
		t.Fatalf("existing values overwritten: %+v", got)
	}
	if got.TotpSecret != "JBSWY3DPEHPK3PXP" || got.RefreshToken != "1//tok" {
		t.Fatalf("blanks not filled: totp=%q token=%q", got.TotpSecret, got.RefreshToken)
	}

	in.RefreshToken = "1//other"
	status, _, tokenSet, err = a.upsertImported(in)
	if err != nil || status != importUnchanged || tokenSet {
		t.Fatalf("re-import: status=%q tokenSet=%v err=%v", status, tokenSet, err)
	}
	if got, _ := a.store.GetAccount(orig.ID); got.RefreshToken != "1//tok" {
		t.Fatalf("token overwritten: %q", got.RefreshToken)
	}
}

// 备份再恢复到空库，密码、2FA、Token、设备指纹、会员权益、停用状态都要原样回来。
func TestBackupRoundTrip(t *testing.T) {
	src := newTestApp(t)
	acc := Account{
		Email: "x@gmail.com", Note: "n", Tags: []string{"Pro"}, LoginDate: "2026-11-02", RiskDays: 7, CreatedAt: 1700000000,
		RefreshToken: "1//rt", Password: "pw", TotpSecret: "JBSWY3DPEHPK3PXP", PreviousPassword: "old",
		DeviceProfile: `{"machine_id":"m"}`, PerksJSON: `{"web_tier":"PRO"}`, ServiceDisabled: true, ServiceErrorID: "E1", AppealAt: 1700000100,
	}
	if err := src.store.CreateAccount(&acc); err != nil {
		t.Fatal(err)
	}
	saved, _ := src.store.GetAccount(acc.ID)

	dst := newTestApp(t)
	restored := toBackup(saved).account()
	if err := restored.normalize(); err != nil {
		t.Fatal(err)
	}
	if status, _, _, err := dst.upsertImported(restored); err != nil || status != importCreated {
		t.Fatalf("restore: status=%q err=%v", status, err)
	}
	got, err := dst.store.FindByEmail("x@gmail.com")
	if err != nil {
		t.Fatal(err)
	}
	if got.Password != "pw" || got.TotpSecret != "JBSWY3DPEHPK3PXP" || got.RefreshToken != "1//rt" || got.PreviousPassword != "old" ||
		got.DeviceProfile != `{"machine_id":"m"}` || got.PerksJSON != `{"web_tier":"PRO"}` || !got.ServiceDisabled || got.ServiceErrorID != "E1" ||
		got.AppealAt != 1700000100 || got.CreatedAt != 1700000000 || len(got.Tags) != 1 || got.Tags[0] != "Pro" {
		t.Fatalf("round trip lost data: %+v", got)
	}
}
