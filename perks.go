package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"
)

const monthLayout = "2006-01"

// FamilySeat 表示家长（车头）名下最多 5 个家庭成员坑位之一（不含家长本人）。
type FamilySeat struct {
	Slot      int    `json:"slot"`                 // 1–5 坑位序号
	Email     string `json:"email,omitempty"`      // 成员邮箱（小写）
	Name      string `json:"name,omitempty"`       // 页面抓到的成员显示名
	Status    string `json:"status,omitempty"`     // "joined" | "invited"
	Note      string `json:"note,omitempty"`       // 拼车备注，如「闲鱼老张 ¥35」
	ExpiresAt string `json:"expires_at,omitempty"` // 坑位拼车到期日 YYYY-MM-DD
}

func (s FamilySeat) isEmpty() bool {
	return s.Email == "" && s.Name == "" && s.Note == "" && s.ExpiresAt == ""
}

// FamilyRosterMember 记录家庭组内完整人员名册中的一位（1–6 人，含管理员、本人及不在本库内的外部同组号）。
type FamilyRosterMember struct {
	Role   string `json:"role"`             // "manager" | "member" | "invited"
	Email  string `json:"email,omitempty"`  // 抓到的邮箱（小写）
	Name   string `json:"name,omitempty"`   // 页面显示名（未设昵称时可能为空）
	IsSelf bool   `json:"is_self,omitempty"` // 是否当前这个号本人
}

// AccountPerks 记录 Google AI Pro / Ultra 会员的账期防反撸状态与附赠权益。
type AccountPerks struct {
	// 档位：支持未做 Antigravity OAuth 的纯会员号，或细分 Ultra 5x / 20x
	TierOverride string `json:"tier_override,omitempty"` // "" | "FREE" | "PRO" | "ULTRA" | "ULTRA_5X" | "ULTRA_20X"
	WebTier      string `json:"web_tier,omitempty"`      // 网页端识别到的会员档位

	// 1. 订阅账期与防反撸
	BillingState  string `json:"billing_state,omitempty"`  // "" | "auto_renew" | "cancelled" | "expired"
	RenewalDate   string `json:"renewal_date,omitempty"`   // YYYY-MM-DD（本地日历日）
	BillingSource string `json:"billing_source,omitempty"` // "" | "google" | "play_or_carrier" | "apple"
	BillingManual bool   `json:"billing_manual,omitempty"` // true 时自动巡检不覆盖手动锁定的账期与续费状态

	// 2. Flow 月度 AI 积分
	FlowCredits     *int   `json:"flow_credits,omitempty"`
	FlowNextGrantAt string `json:"flow_next_grant_at,omitempty"`

	// 3. Colab 计算单元（CU）
	ColabCU             *float64 `json:"colab_cu,omitempty"`
	ColabBurnRate       *float64 `json:"colab_burn_rate,omitempty"`       // 当前活跃运行时每小时消耗 CU 速率
	ColabActiveRuntimes *int     `json:"colab_active_runtimes,omitempty"` // 当前后端活跃 Colab 实例数
	ColabGPUs           []string `json:"colab_gpus,omitempty"`            // 可用高端 GPU，如 ["H100","A100","L4"]
	ColabObservedAt     string   `json:"colab_observed_at,omitempty"`     // 首次观察到正余额的日期 YYYY-MM-DD
	ColabNoteDate       string   `json:"colab_note_date,omitempty"`       // 用户可选手填的过期提醒日 YYYY-MM-DD

	// 4. API 月度美金赠金（按 YYYY-MM 记录，跨月前端自动复位为本月待领）
	APICreditClaimedMonth string   `json:"api_credit_claimed_month,omitempty"`
	APICreditBalance      *float64 `json:"api_credit_balance,omitempty"` // 当前剩余美金赠金，如 35.74
	APICreditTotal        int      `json:"api_credit_total,omitempty"`   // 月度总额度，如 10 / 40 / 100

	// 5. Google One 家庭组（5 席位拼车台账、子母号认亲、12 个月换组冷却、锁区与共享开关）
	FamilyRole        string       `json:"family_role,omitempty"`         // "" | "none" | "manager" | "member"
	FamilyMembers     int          `json:"family_members,omitempty"`      // 已加入人数（含管理员，1–6）
	FamilyPending     int          `json:"family_pending,omitempty"`      // 已发出待接受邀请数（0–5）
	FamilySeats       []FamilySeat         `json:"family_seats,omitempty"`        // 家长名下最多 5 个坑位（slot 1–5）
	FamilyRoster      []FamilyRosterMember `json:"family_roster,omitempty"`       // 页面实抓的全组完整名册（含不在本库的外部号）
	FamilyManager     string               `json:"family_manager,omitempty"`      // 成员角色时所属车头主号邮箱
	FamilyManagerName string               `json:"family_manager_name,omitempty"` // 成员角色时页面识别到的车头显示名
	FamilyLeftDate    string       `json:"family_left_date,omitempty"`    // 上次退组日期 YYYY-MM-DD（计算 12 个月冷却期）
	FamilyOneShared   *bool        `json:"family_one_shared,omitempty"`   // Google One 家庭权益共享开关：true=已开, false=漏开
	AccountRegion     string       `json:"account_region,omitempty"`      // 账号付款/锁区国家码，如 "US" / "IN" / "JP"

	// 网页会话同步状态（总状态与敏感账单页二次验证状态解耦）
	WebStatus   string `json:"web_status,omitempty"`   // "" | "ok" | "needs_login" | "account_mismatch" | "error"
	BillingAuth string `json:"billing_auth,omitempty"` // "" | "ok" | "needs_reauth"
	WebError    string `json:"web_error,omitempty"`
}

func (p AccountPerks) isEmpty() bool {
	return p.TierOverride == "" &&
		p.WebTier == "" &&
		p.BillingState == "" &&
		p.RenewalDate == "" &&
		p.BillingSource == "" &&
		!p.BillingManual &&
		p.FlowCredits == nil &&
		p.FlowNextGrantAt == "" &&
		p.ColabCU == nil &&
		p.ColabBurnRate == nil &&
		p.ColabActiveRuntimes == nil &&
		len(p.ColabGPUs) == 0 &&
		p.ColabObservedAt == "" &&
		p.ColabNoteDate == "" &&
		p.APICreditClaimedMonth == "" &&
		p.APICreditBalance == nil &&
		p.APICreditTotal == 0 &&
		p.FamilyRole == "" &&
		p.FamilyMembers == 0 &&
		p.FamilyPending == 0 &&
		len(p.FamilySeats) == 0 &&
		len(p.FamilyRoster) == 0 &&
		p.FamilyManager == "" &&
		p.FamilyManagerName == "" &&
		p.FamilyLeftDate == "" &&
		p.FamilyOneShared == nil &&
		p.AccountRegion == "" &&
		p.WebStatus == "" &&
		p.BillingAuth == "" &&
		p.WebError == ""
}

// PerksPatch 支持字段级原子局部更新，未传的指针字段保持原值不变。
type PerksPatch struct {
	TierOverride          *string       `json:"tier_override,omitempty"`
	BillingState          *string       `json:"billing_state,omitempty"`
	RenewalDate           *string       `json:"renewal_date,omitempty"`
	BillingManual         *bool         `json:"billing_manual,omitempty"`
	FlowCredits           *int          `json:"flow_credits,omitempty"`
	ClearFlowCredits      bool          `json:"clear_flow_credits,omitempty"`
	FlowNextGrantAt       *string       `json:"flow_next_grant_at,omitempty"`
	ColabCU               *float64      `json:"colab_cu,omitempty"`
	ClearColabCU          bool          `json:"clear_colab_cu,omitempty"`
	ColabNoteDate         *string       `json:"colab_note_date,omitempty"`
	APICreditClaimedMonth *string       `json:"api_credit_claimed_month,omitempty"`
	FamilyRole            *string       `json:"family_role,omitempty"`
	FamilyMembers         *int          `json:"family_members,omitempty"`
	FamilyPending         *int          `json:"family_pending,omitempty"`
	FamilySeats           *[]FamilySeat `json:"family_seats,omitempty"`
	FamilyManager         *string       `json:"family_manager,omitempty"`
	FamilyManagerName     *string       `json:"family_manager_name,omitempty"`
	FamilyLeftDate        *string       `json:"family_left_date,omitempty"`
	FamilyOneShared       *bool         `json:"family_one_shared,omitempty"`
	ClearFamilyOneShared  bool          `json:"clear_family_one_shared,omitempty"`
	AccountRegion         *string       `json:"account_region,omitempty"`
}

var (
	validTierOverrides = map[string]bool{
		"": true, "FREE": true, "PRO": true, "ULTRA": true, "ULTRA_5X": true, "ULTRA_20X": true,
	}
	validBillingStates = map[string]bool{
		"": true, "auto_renew": true, "cancelled": true, "expired": true,
	}
	validFamilyRoles = map[string]bool{
		"": true, "none": true, "manager": true, "member": true,
	}
)

func applyPerksPatch(p *AccountPerks, patch PerksPatch) error {
	if err := applyPerksBillingPatch(p, patch); err != nil {
		return err
	}
	if err := applyPerksCreditsPatch(p, patch); err != nil {
		return err
	}
	if err := applyPerksFamilyPatch(p, patch); err != nil {
		return err
	}
	return applyPerksRegionPatch(p, patch)
}

func applyPerksBillingPatch(p *AccountPerks, patch PerksPatch) error {
	if patch.TierOverride != nil {
		v := strings.ToUpper(strings.TrimSpace(*patch.TierOverride))
		if !validTierOverrides[v] {
			return errors.New("会员档位只能是 FREE / PRO / ULTRA / ULTRA_5X / ULTRA_20X")
		}
		p.TierOverride = v
	}

	billingTouched := false
	if patch.BillingState != nil {
		v := strings.ToLower(strings.TrimSpace(*patch.BillingState))
		if !validBillingStates[v] {
			return errors.New("续费状态只能是 auto_renew / cancelled / expired")
		}
		p.BillingState = v
		billingTouched = true
	}
	if patch.RenewalDate != nil {
		v := strings.TrimSpace(*patch.RenewalDate)
		if v != "" {
			if _, err := time.Parse(dateLayout, v); err != nil {
				return errors.New("扣费/到期日格式应为 YYYY-MM-DD")
			}
		}
		p.RenewalDate = v
		billingTouched = true
	}
	if patch.BillingManual != nil {
		p.BillingManual = *patch.BillingManual
	} else if billingTouched {
		p.BillingManual = p.BillingState != "" || p.RenewalDate != ""
	}
	return nil
}

func applyPerksCreditsPatch(p *AccountPerks, patch PerksPatch) error {
	if patch.ClearFlowCredits {
		p.FlowCredits = nil
	} else if patch.FlowCredits != nil {
		if *patch.FlowCredits < 0 {
			p.FlowCredits = nil
		} else {
			v := *patch.FlowCredits
			p.FlowCredits = &v
		}
	}
	if patch.FlowNextGrantAt != nil {
		v := strings.TrimSpace(*patch.FlowNextGrantAt)
		if len([]rune(v)) > 64 {
			return errors.New("下次积分到账时间太长")
		}
		p.FlowNextGrantAt = v
	}

	if patch.ClearColabCU {
		p.ColabCU = nil
		p.ColabBurnRate = nil
		p.ColabActiveRuntimes = nil
		p.ColabObservedAt = ""
	} else if patch.ColabCU != nil {
		v := *patch.ColabCU
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return errors.New("Colab 计算单元数值无效")
		}
		if v < 0 {
			p.ColabCU = nil
			p.ColabBurnRate = nil
			p.ColabActiveRuntimes = nil
			p.ColabObservedAt = ""
		} else {
			rounded := math.Round(v*100) / 100
			p.ColabCU = &rounded
			if rounded > 0 && p.ColabObservedAt == "" {
				p.ColabObservedAt = today()
			} else if rounded == 0 {
				p.ColabObservedAt = ""
			}
		}
	}
	if patch.ColabNoteDate != nil {
		v := strings.TrimSpace(*patch.ColabNoteDate)
		if v != "" {
			if _, err := time.Parse(dateLayout, v); err != nil {
				return errors.New("Colab 过期备注日期格式应为 YYYY-MM-DD")
			}
		}
		p.ColabNoteDate = v
	}
	if patch.APICreditClaimedMonth != nil {
		v := strings.TrimSpace(*patch.APICreditClaimedMonth)
		if v != "" {
			if _, err := time.Parse(monthLayout, v); err != nil {
				return errors.New("赠金领取月份格式应为 YYYY-MM")
			}
		}
		p.APICreditClaimedMonth = v
	}
	return nil
}

func applyPerksFamilyPatch(p *AccountPerks, patch PerksPatch) error {
	if patch.FamilyRole != nil {
		v := strings.ToLower(strings.TrimSpace(*patch.FamilyRole))
		if !validFamilyRoles[v] {
			return errors.New("家庭组角色只能是 none / manager / member")
		}
		p.FamilyRole = v
		if v == "" || v == "none" {
			p.FamilyMembers = 0
			p.FamilyPending = 0
			p.FamilyManager = ""
			p.FamilyManagerName = ""
			p.FamilyRoster = nil
		} else if v == "manager" {
			p.FamilyManager = ""
			p.FamilyManagerName = ""
		} else if v == "member" {
			p.FamilySeats = keepPinnedSeatsOnly(p.FamilySeats)
		}
	}
	if patch.FamilySeats != nil {
		seats, joined, invited, err := normalizeFamilySeats(*patch.FamilySeats)
		if err != nil {
			return err
		}
		p.FamilySeats = seats
		if len(seats) > 0 && (p.FamilyRole == "" || p.FamilyRole == "none") && patch.FamilyRole == nil {
			p.FamilyRole = "manager"
			p.FamilyManager = ""
			p.FamilyManagerName = ""
		}
		if p.FamilyRole == "manager" {
			if patch.FamilyMembers == nil {
				p.FamilyMembers = min(6, 1+joined)
			}
			if patch.FamilyPending == nil {
				p.FamilyPending = min(6-p.FamilyMembers, invited)
			}
		}
	}
	return applyPerksFamilyCountsAndMeta(p, patch)
}

func applyPerksFamilyCountsAndMeta(p *AccountPerks, patch PerksPatch) error {
	if patch.FamilyMembers != nil {
		if *patch.FamilyMembers < 0 || *patch.FamilyMembers > 6 {
			return errors.New("家庭组成员数应在 0–6 之间")
		}
		p.FamilyMembers = *patch.FamilyMembers
	}
	if patch.FamilyPending != nil {
		if *patch.FamilyPending < 0 || *patch.FamilyPending > 5 {
			return errors.New("待接受邀请数应在 0–5 之间")
		}
		p.FamilyPending = *patch.FamilyPending
	}
	if p.FamilyMembers+p.FamilyPending > 6 {
		return errors.New("家庭组已加入与待接受邀请总数不能超过 6 人")
	}
	if patch.FamilyManager != nil {
		v := strings.ToLower(strings.TrimSpace(*patch.FamilyManager))
		if v != "" {
			if at := strings.IndexByte(v, '@'); at <= 0 || at == len(v)-1 {
				return errors.New("所属车头邮箱格式不对")
			}
			if (p.FamilyRole == "" || p.FamilyRole == "none") && patch.FamilyRole == nil {
				p.FamilyRole = "member"
			}
			if p.FamilyManager != "" && !sameGoogleAccount(p.FamilyManager, v) && patch.FamilyManagerName == nil {
				p.FamilyManagerName = ""
			}
		} else if patch.FamilyManagerName == nil {
			p.FamilyManagerName = ""
		}
		p.FamilyManager = v
	}
	if patch.FamilyManagerName != nil {
		v := strings.TrimSpace(*patch.FamilyManagerName)
		if len([]rune(v)) > 60 {
			v = string([]rune(v)[:60])
		}
		p.FamilyManagerName = v
	}
	if patch.FamilyLeftDate != nil {
		v := strings.TrimSpace(*patch.FamilyLeftDate)
		if v != "" {
			if _, err := time.Parse(dateLayout, v); err != nil {
				return errors.New("退组日期格式应为 YYYY-MM-DD")
			}
			if v > today() {
				return errors.New("退组日期不能晚于今天")
			}
		}
		p.FamilyLeftDate = v
	}
	if patch.ClearFamilyOneShared {
		p.FamilyOneShared = nil
	} else if patch.FamilyOneShared != nil {
		v := *patch.FamilyOneShared
		p.FamilyOneShared = &v
	}
	return nil
}

func applyPerksRegionPatch(p *AccountPerks, patch PerksPatch) error {
	if patch.AccountRegion != nil {
		v := strings.ToUpper(strings.TrimSpace(*patch.AccountRegion))
		if v != "" {
			if len(v) < 2 || len(v) > 4 {
				return errors.New("锁区代码应为 2–4 位大写字母，如 US / IN / JP")
			}
			for _, r := range v {
				if r < 'A' || r > 'Z' {
					return errors.New("锁区代码只允许英文字母，如 US / IN / JP")
				}
			}
		}
		p.AccountRegion = v
	}
	return nil
}

func normalizeFamilySeats(in []FamilySeat) (out []FamilySeat, joined, invited int, err error) {
	bySlot := map[int]FamilySeat{}
	seenEmails := map[string]int{}
	nextAutoSlot := 1
	for _, raw := range in {
		s := FamilySeat{
			Slot:      raw.Slot,
			Email:     strings.ToLower(strings.TrimSpace(raw.Email)),
			Name:      strings.TrimSpace(raw.Name),
			Status:    strings.ToLower(strings.TrimSpace(raw.Status)),
			Note:      strings.TrimSpace(raw.Note),
			ExpiresAt: strings.TrimSpace(raw.ExpiresAt),
		}
		if s.isEmpty() {
			continue
		}
		if s.Slot < 1 || s.Slot > 5 {
			for nextAutoSlot <= 5 {
				if _, used := bySlot[nextAutoSlot]; !used {
					break
				}
				nextAutoSlot++
			}
			if nextAutoSlot > 5 {
				return nil, 0, 0, errors.New("家庭组最多只有 5 个成员席位")
			}
			s.Slot = nextAutoSlot
		}
		if s.Email != "" {
			if at := strings.IndexByte(s.Email, '@'); at <= 0 || at == len(s.Email)-1 {
				return nil, 0, 0, errors.New("家庭席位邮箱格式不对：" + s.Email)
			}
			key := canonicalGmail(s.Email)
			if prev, dup := seenEmails[key]; dup && prev != s.Slot {
				return nil, 0, 0, errors.New("同一个成员邮箱不能重复占两个席位：" + s.Email)
			}
			seenEmails[key] = s.Slot
		}
		if len([]rune(s.Name)) > 60 {
			s.Name = string([]rune(s.Name)[:60])
		}
		if len([]rune(s.Note)) > 80 {
			return nil, 0, 0, errors.New("单个席位备注不能超过 80 个字符")
		}
		if s.ExpiresAt != "" {
			if _, err := time.Parse(dateLayout, s.ExpiresAt); err != nil {
				return nil, 0, 0, errors.New("席位到期日格式应为 YYYY-MM-DD")
			}
		}
		switch s.Status {
		case "", "joined":
			s.Status = "joined"
		case "invited":
		default:
			return nil, 0, 0, errors.New("席位状态只能是 joined 或 invited")
		}
		bySlot[s.Slot] = s
	}
	if len(bySlot) > 5 {
		return nil, 0, 0, errors.New("家庭组最多只有 5 个成员席位")
	}
	slots := make([]int, 0, len(bySlot))
	for sl := range bySlot {
		slots = append(slots, sl)
	}
	sort.Ints(slots)
	out = make([]FamilySeat, 0, len(slots))
	for _, sl := range slots {
		seat := bySlot[sl]
		if seat.Status == "invited" {
			invited++
		} else {
			joined++
		}
		out = append(out, seat)
	}
	return out, joined, invited, nil
}

// UpdatePerks 在互斥锁与数据库事务内完成「读取最新 perks_json → 字段合并 → 写回」，防止并发覆盖。
func (s *Store) UpdatePerks(id int64, fn func(*AccountPerks) (touchSyncAt bool, err error)) (Account, error) {
	s.perksMu.Lock()
	defer s.perksMu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return Account{}, err
	}
	defer tx.Rollback()

	var raw string
	var perksAt int64
	if err := tx.QueryRow(`SELECT perks_json, perks_at FROM accounts WHERE id = ?`, id).Scan(&raw, &perksAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Account{}, ErrNotFound
		}
		return Account{}, err
	}

	var p AccountPerks
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &p)
	}
	touch, err := fn(&p)
	if err != nil {
		return Account{}, err
	}

	nextRaw := ""
	if !p.isEmpty() {
		b, err := json.Marshal(p)
		if err != nil {
			return Account{}, err
		}
		nextRaw = string(b)
	}
	if touch {
		perksAt = time.Now().Unix()
	}

	if _, err := tx.Exec(`UPDATE accounts SET perks_json = ?, perks_at = ? WHERE id = ?`, nextRaw, perksAt, id); err != nil {
		return Account{}, err
	}
	if err := tx.Commit(); err != nil {
		return Account{}, err
	}
	return s.GetAccount(id)
}

func (a *App) patchAccountPerks(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var patch PerksPatch
	if err := readJSON(w, r, &patch); err != nil {
		writeErr(w, err)
		return
	}
	saved, err := a.store.UpdatePerks(id, func(p *AccountPerks) (bool, error) {
		return false, applyPerksPatch(p, patch)
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	if patch.FamilyRole != nil || patch.FamilySeats != nil || patch.FamilyManager != nil {
		a.reconcileFamilyLinks(saved)
	}
	writeJSON(w, http.StatusOK, a.view(saved, today()))
}
