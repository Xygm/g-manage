package main

import (
	"testing"
	"time"
)

func TestParseRealGooglePayloads(t *testing.T) {
	// 1. Flow 真实线上包体（10,050 积分 + Unix 1797960385 到账时间）
	flowRaw := ")]}'\n\n141\n[[\"wrb.fr\",\"nzlxg\",\"[10050,8,9,3,null,10050,[1797960385]]\",null,null,null,\"generic\"],[\"di\",158],[\"af.httprm\",157,\"-6667184832881757922\",0]]\n25\n[[\"e\",4,null,null,177]]\n"
	credits, nextGrant, ok := parseFlowBatchExecute(flowRaw)
	if !ok || credits != 10050 || nextGrant == "" {
		t.Fatalf("parseFlowBatchExecute got ok=%v credits=%d nextGrant=%q", ok, credits, nextGrant)
	}

	// 2. Colab 真实线上 ccu-info 包体（1,000 CU + H100/A100 等 GPU）
	colabRaw := ")]}'\n[1000,0,0,[\"H100\",\"G4\",\"A100\",\"L4\",\"T4\"],null,null,[\"V6E1\",\"V5E1\"]]"
	cu, gpus, ok := parseColabCCUInfo(colabRaw)
	if !ok || cu != 1000 || len(gpus) != 5 || gpus[0] != "H100" {
		t.Fatalf("parseColabCCUInfo got ok=%v cu=%v gpus=%v", ok, cu, gpus)
	}

	// 3. Subscriptions 真实文本（Renews vs Expires）
	st, ymd, ok := parseSubscriptionsText("Managed by Google\nYouTube Premium\nFamily subscription\nRenews on Dec 22, 2026\n")
	if !ok || st != "auto_renew" || ymd != "2026-12-22" {
		t.Fatalf("parseSubscriptionsText renews got ok=%v st=%q ymd=%q", ok, st, ymd)
	}
	st2, ymd2, ok2 := parseSubscriptionsText("Google AI Pro\nExpires on Jan 5, 2027")
	if !ok2 || st2 != "cancelled" || ymd2 != "2027-01-05" {
		t.Fatalf("parseSubscriptionsText expires got ok=%v st=%q ymd=%q", ok2, st2, ymd2)
	}

	// 4. Developer Program 真实文本（$40 monthly -> ULTRA_5X, Remaining balance: $35.74）
	benefitsText := "November '26\n$40 monthly Gen AI & Cloud credits\nBilling account\nMy Billing Account\nRemaining balance: $35.74"
	tot, bal, month, tier := parseDeveloperBenefitsText(benefitsText, time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local))
	if tot != 40 || bal == nil || *bal != 35.74 || month != "2026-11" || tier != "ULTRA_5X" {
		t.Fatalf("parseDeveloperBenefitsText got tot=%d bal=%v month=%q tier=%q", tot, bal, month, tier)
	}

	// 5. Google One Plans & Family 真实文本
	wt, src := parseOnePlansText(
		"Current plan\nGoogle AI Ultra\n20 TB\nTRY 1,989.99 / month\ngo to Apple Settings on your iPhone",
		`"Gemini app with usage limits that are 5x higher than the AI Pro plan"`,
	)
	if wt != "ULTRA" || src != "apple" {
		t.Fatalf("parseOnePlansText got tier=%q src=%q", wt, src)
	}

	// Pro 号的套餐页同样列出 Ultra（以及它「20x higher」的介绍），只能认「Current plan」所在的那张卡片。
	wt, _ = parseOnePlansText(
		"Google AI Pro\nCurrent plan\n2 TB\nJPY 2,900 / month\nGoogle AI Ultra\n30 TB\nUpgrade",
		`"usage limits that are 20x higher than the AI Pro plan"`,
	)
	if wt != "PRO" {
		t.Fatalf("parseOnePlansText on a Pro account got tier=%q", wt)
	}

	// 退订降级后存下的档位要跟着降，笼统的 ULTRA 不覆盖已细分的 20x。
	if got := observeWebTier("ULTRA_20X", "PRO"); got != "PRO" {
		t.Fatalf("observeWebTier downgrade got %q", got)
	}
	if got := observeWebTier("ULTRA_20X", "ULTRA"); got != "ULTRA_20X" {
		t.Fatalf("observeWebTier generic ultra got %q", got)
	}

	role, mem, pend, ft := parseFamilyDetailsText("Google AI Ultra plan\nYour family on Google\nYou can create a Family Group with up to 6 people\nGet started")
	if role != "none" || mem != 0 || pend != 0 || ft != "ULTRA" {
		t.Fatalf("parseFamilyDetailsText got role=%q mem=%d pend=%d tier=%q", role, mem, pend, ft)
	}

	// 6. 锁区币种识别、家庭共享开关核查与成员名册智能合并（保留备注与到期日）
	if got := inferRegionFromPlansText("Google AI Ultra\nTRY 1,989.99 / month"); got != "TR" {
		t.Fatalf("inferRegion TRY got %q", got)
	}
	if got := inferRegionFromPlansText("Google AI Pro\nJPY 2,900 / month"); got != "JP" {
		t.Fatalf("inferRegion JPY got %q", got)
	}
	if got := inferRegionFromPlansText("Google AI Pro\n$19.99 / month"); got != "US" {
		t.Fatalf("inferRegion USD got %q", got)
	}
	if sh := parseOneFamilySharing("Family settings\nShare Google One with your family\nStart sharing", ""); sh == nil || *sh != false {
		t.Fatalf("expected unshared=false, got %v", sh)
	}
	if sh := parseOneFamilySharing("Family settings\nShare Google One with your family", "true"); sh == nil || *sh != true {
		t.Fatalf("expected shared=true, got %v", sh)
	}

	famPage := "Your family on Google\nHead Boss (You)\nFamily manager\ncarol.wu@gmail.com\nInvitation sent\nAlice Smith\nalice@gmail.com\nMember\nSend invitations"
	seats, roster, mgrEmail, mgrName := parseFamilyDetailsRoster(famPage, nil, "headboss@gmail.com", "manager")
	if mgrEmail != "" || mgrName != "" || len(seats) != 2 || len(roster) != 3 {
		t.Fatalf("parseFamilyDetailsRoster manager view got seats=%+v roster=%+v mgr=%q mgrName=%q", seats, roster, mgrEmail, mgrName)
	}
	// 原有坑位上记着闲鱼备注和到期日，且 carol 之前是 invited 现变为 joined 时：自动升级状态且不丢备注与到期日
	existing := []FamilySeat{
		{Slot: 3, Email: "carolwu@gmail.com", Status: "invited", Note: "闲鱼老张 ¥35", ExpiresAt: "2026-12-20"},
	}
	merged := mergeScrapedFamilySeats(existing, []FamilySeat{
		{Email: "carol.wu@gmail.com", Name: "Carol Wu", Status: "joined"},
		{Email: "alice@gmail.com", Name: "Alice Smith", Status: "joined"},
	})
	if len(merged) != 2 {
		t.Fatalf("mergeScrapedFamilySeats expected 2 seats, got %+v", merged)
	}
	var carol *FamilySeat
	for i := range merged {
		if merged[i].Slot == 3 {
			carol = &merged[i]
		}
	}
	if carol == nil || carol.Status != "joined" || carol.Note != "闲鱼老张 ¥35" || carol.ExpiresAt != "2026-12-20" {
		t.Fatalf("mergeScrapedFamilySeats lost user ledger or status upgrade: %+v", carol)
	}

	// 队员视角：概览页仅显示主号姓名、子页深抓拿到主号真实邮箱时，同时识别出邮箱与姓名，并完整记录非本库成员
	memberOverview := "Your family on Google\nExternal Boss\nFamily manager\nMe (You)\nMember\nStranger Kid\nMember\nLeave family group"
	deepCards := []rawFamilyCard{
		{Name: "External Boss", Email: "ext.boss@gmail.com", Status: "manager", MemberID: "101"},
		{Name: "Me", Email: "me@gmail.com", Status: "member", MemberID: "102", IsSelf: true},
		{Name: "Stranger Kid", Email: "", Status: "member", MemberID: "103"},
	}
	_, mRoster, gotMgr, gotMgrName := parseFamilyDetailsRoster(memberOverview, deepCards, "me@gmail.com", "member")
	if gotMgr != "ext.boss@gmail.com" || gotMgrName != "External Boss" || len(mRoster) != 3 {
		t.Fatalf("expected manager ext.boss@gmail.com (External Boss) and 3 roster items, got email=%q name=%q roster=%+v", gotMgr, gotMgrName, mRoster)
	}

	// 6/6 满员家长视角（页面无 Send invitations 按钮）+ 含无昵称外部成员行不丢不重
	fullMgrText := "Your family on Google\nMy Main (You)\nFamily manager\nAlice Smith\nMember\nMember"
	fRole, fMem, fPend, _ := parseFamilyDetailsText(fullMgrText)
	if fRole != "manager" || fMem != 3 || fPend != 0 {
		t.Fatalf("expected 6/6 style self-manager role=manager mem=3, got role=%q mem=%d pend=%d", fRole, fMem, fPend)
	}
	mgrCards := []rawFamilyCard{
		{Name: "My Main", Status: "manager", MemberID: "1", IsSelf: true},
		{Name: "Alice Smith", Email: "alice@gmail.com", Status: "member", MemberID: "2"},
		{Name: "", Email: "", Status: "member", MemberID: "3"},
	}
	mgrSeats, mgrRoster, _, _ := parseFamilyDetailsRoster(fullMgrText, mgrCards, "mymain@gmail.com", "manager")
	if len(mgrSeats) != 2 || mgrSeats[0].Email != "alice@gmail.com" || mgrSeats[1].Name == "" || len(mgrRoster) != 3 {
		t.Fatalf("expected 2 seats (including unnamed external member) and 3 roster entries, got seats=%+v roster=%+v", mgrSeats, mgrRoster)
	}

	// 真实线上中文「家人群组管理员」+ 无 (您) 标记 + 无昵称第 3 成员：绝不把同组室友邮箱张冠李戴给外部管理员，且全组 3 人全部入册
	realZhGroup := "借助家人群组，您可与亲友共享 Google 服务。 了解详情\nوجدي الحر\n家人群组管理员\nKatelin Graveline\n成员\n成员\n退出家人群组"
	zhRole, zhMem, zhPend, _ := parseFamilyDetailsText(realZhGroup)
	if zhRole != "member" || zhMem != 3 || zhPend != 0 {
		t.Fatalf("expected zh 3-person group role=member mem=3 pend=0, got role=%q mem=%d pend=%d", zhRole, zhMem, zhPend)
	}
	realCards := []rawFamilyCard{
		{Name: "وجدي الحر", Email: "", Status: "manager", MemberID: "1001"},
		{Name: "Katelin Graveline", Email: "neyehgag@gmail.com", Status: "member", MemberID: "1002"},
		{Name: "", Email: "", Status: "member", MemberID: "1003"},
	}
	_, realRoster, realMgrEmail, realMgrName := parseFamilyDetailsRoster(realZhGroup, realCards, "anon3@gmail.com", "member")
	if realMgrEmail != "" || realMgrName != "وجدي الحر" {
		t.Fatalf("manager must NOT steal sibling email! got email=%q name=%q", realMgrEmail, realMgrName)
	}
	if len(realRoster) != 3 || !realRoster[2].IsSelf || realRoster[2].Email != "anon3@gmail.com" || realRoster[1].Email != "neyehgag@gmail.com" {
		t.Fatalf("expected all 3 members in roster with anon3 self-matched, got %+v", realRoster)
	}

	// 真主号 wjdyalhr@gmail.com 视角：页面无 (You) 且按钮文案为 "Delete your family group" 时必须准确判定为 manager
	wjdyPage := "Your family on Google\nوجدي الحر\nFamily manager\nKatelin Graveline\nMember\nMember\nDelete your family group"
	wRole, wMem, _, _ := parseFamilyDetailsText(wjdyPage)
	if wRole != "manager" || wMem != 3 {
		t.Fatalf("expected wjdyalhr page role=manager mem=3, got role=%q mem=%d", wRole, wMem)
	}
}
