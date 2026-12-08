package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type patrolHandle struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// preemptPatrol 在用户主动打开该号浏览器前，先中止正在后台无头运行的权益巡检并等待锁释放。
func (a *App) preemptPatrol(acc Account) {
	key := filepath.Clean(a.profilePath(acc))
	v, ok := a.patrolJobs.Load(key)
	if !ok {
		return
	}
	h := v.(*patrolHandle)
	h.cancel()
	select {
	case <-h.done:
	case <-time.After(4 * time.Second):
	}
}

/* ───────── 解析器（全部基于真实 Google 线上包体与页面文本结构） ───────── */

var (
	reAccountEmailAria = regexp.MustCompile(`(?i)Google Account:[^(]*\(([^)\s]+@[^)\s]+)\)`)
	reSubStatusDate    = regexp.MustCompile(`(?i)\b(Renews|Expires|Cancels|Ends)\s+on\s+([A-Z][a-z]{2,8}\s+\d{1,2},\s+\d{4})`)
	reAPIMonthly       = regexp.MustCompile(`(?i)\$(\d+)\s+monthly\s+Gen\s+AI`)
	reAPIRemaining     = regexp.MustCompile(`(?i)Remaining\s+balance:\s*\$([0-9]+(?:\.[0-9]+)?)`)
	reInlineEmail      = regexp.MustCompile(`(?i)[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}`)
	reISOCurrency      = regexp.MustCompile(`\b(TRY|INR|JPY|GBP|HKD|TWD|SGD|KRW|NGN|PKR|BRL|ARS|PHP|IDR|MYR|VND|THB|CAD|AUD|NZD|CHF|EUR|USD)\s*[0-9]`)
	reUSDPrice         = regexp.MustCompile(`(?:^|[\s(])US?\$\s*[0-9]+(?:\.[0-9]{2})?\s*(?:/|per\s+month|mo\b)`)
	rePlainDollar      = regexp.MustCompile(`(?:^|[\s(])\$\s*(?:19\.99|99\.99|124\.99|199\.99|249\.99)\b`)
)

func stripXSSI(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, ")]}'") {
		s = strings.TrimSpace(s[4:])
	}
	return s
}

// parseFlowBatchExecute 从 flow.google.com 的 batchexecute (rpcid = nzlxg) 响应提取精确积分与下次发放时间。
// 真实样本：[["wrb.fr","nzlxg","[10050,8,9,3,null,10050,[1797960385]]",null,null,null,"generic"]]
func parseFlowBatchExecute(raw string) (credits int, nextGrant string, ok bool) {
	s := stripXSSI(raw)
	if !strings.Contains(s, `"nzlxg"`) {
		return 0, "", false
	}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "[") || !strings.Contains(line, `"nzlxg"`) {
			continue
		}
		var outer []json.RawMessage
		if json.Unmarshal([]byte(line), &outer) != nil {
			continue
		}
		for _, item := range outer {
			var tuple []json.RawMessage
			if json.Unmarshal(item, &tuple) != nil || len(tuple) < 3 {
				continue
			}
			var kind, rpcID, innerStr string
			if json.Unmarshal(tuple[0], &kind) != nil || json.Unmarshal(tuple[1], &rpcID) != nil || json.Unmarshal(tuple[2], &innerStr) != nil {
				continue
			}
			if kind != "wrb.fr" || rpcID != "nzlxg" {
				continue
			}
			var payload []json.RawMessage
			if json.Unmarshal([]byte(innerStr), &payload) != nil || len(payload) == 0 {
				continue
			}
			var c float64
			if json.Unmarshal(payload[0], &c) != nil || c < 0 {
				continue
			}
			credits = int(math.Round(c))
			if len(payload) > 6 {
				var tsArr []int64
				if json.Unmarshal(payload[6], &tsArr) == nil && len(tsArr) > 0 && tsArr[0] > 1_700_000_000 {
					nextGrant = time.Unix(tsArr[0], 0).Local().Format("2006-01-02 15:04")
				}
			}
			return credits, nextGrant, true
		}
	}
	return 0, "", false
}

type colabCCUDetail struct {
	CU             float64
	BurnRate       *float64
	ActiveRuntimes *int
	GPUs           []string
}

const maxParsedColabGPUs = 6

// parseColabCCUObject 解析带 Accept: application/json 时 /tun/m/ccu-info 或 v1/user-info 返回的官方 JSON 对象格式。
func parseColabCCUObject(s string) (colabCCUDetail, bool) {
	var obj struct {
		CurrentBalance          *float64 `json:"currentBalance"`
		PaidComputeUnitsBalance *float64 `json:"paidComputeUnitsBalance"`
		ConsumptionRateHourly   *float64 `json:"consumptionRateHourly"`
		AssignmentsCount        *int     `json:"assignmentsCount"`
		EligibleGPUs            []string `json:"eligibleGpus"`
		EligibleAccelerators    []struct {
			Variant string   `json:"variant"`
			Models  []string `json:"models"`
		} `json:"eligibleAccelerators"`
	}
	if json.Unmarshal([]byte(s), &obj) != nil {
		return colabCCUDetail{}, false
	}
	balPtr := obj.CurrentBalance
	if balPtr == nil {
		balPtr = obj.PaidComputeUnitsBalance
	}
	if balPtr == nil || *balPtr < 0 || math.IsNaN(*balPtr) || math.IsInf(*balPtr, 0) {
		return colabCCUDetail{}, false
	}
	out := colabCCUDetail{CU: math.Round(*balPtr*100) / 100}
	if obj.ConsumptionRateHourly != nil && *obj.ConsumptionRateHourly >= 0 && !math.IsNaN(*obj.ConsumptionRateHourly) && !math.IsInf(*obj.ConsumptionRateHourly, 0) {
		rounded := math.Round(*obj.ConsumptionRateHourly*100) / 100
		out.BurnRate = &rounded
	}
	if obj.AssignmentsCount != nil && *obj.AssignmentsCount >= 0 {
		cnt := *obj.AssignmentsCount
		out.ActiveRuntimes = &cnt
	}
	seen := map[string]bool{}
	addGPU := func(raw string) {
		g := strings.ToUpper(strings.TrimSpace(raw))
		if g == "" || seen[g] || len(out.GPUs) >= maxParsedColabGPUs {
			return
		}
		seen[g] = true
		out.GPUs = append(out.GPUs, g)
	}
	for _, g := range obj.EligibleGPUs {
		addGPU(g)
	}
	for _, acc := range obj.EligibleAccelerators {
		if strings.Contains(strings.ToUpper(acc.Variant), "GPU") {
			for _, m := range acc.Models {
				addGPU(m)
			}
		}
	}
	return out, true
}

// parseColabCCUDetail 解析 https://colab.research.google.com/tun/m/ccu-info?authuser=0 返回体。
// 同时兼容网页端 JSPB 数组格式与 OAuth colab-cli / colab-vscode 官方 JSON 对象格式。
func parseColabCCUDetail(raw string) (colabCCUDetail, bool) {
	s := strings.TrimSpace(stripXSSI(raw))
	if strings.HasPrefix(s, "{") {
		return parseColabCCUObject(s)
	}
	var arr []json.RawMessage
	if json.Unmarshal([]byte(s), &arr) != nil || len(arr) == 0 {
		return colabCCUDetail{}, false
	}
	var cu float64
	if json.Unmarshal(arr[0], &cu) != nil || cu < 0 || math.IsNaN(cu) || math.IsInf(cu, 0) {
		return colabCCUDetail{}, false
	}
	out := colabCCUDetail{CU: math.Round(cu*100) / 100}
	if len(arr) > 1 {
		var rate float64
		if json.Unmarshal(arr[1], &rate) == nil && rate >= 0 && !math.IsNaN(rate) && !math.IsInf(rate, 0) {
			rounded := math.Round(rate*100) / 100
			out.BurnRate = &rounded
		}
	}
	if len(arr) > 2 {
		var active int
		if json.Unmarshal(arr[2], &active) == nil && active >= 0 {
			out.ActiveRuntimes = &active
		}
	}
	if len(arr) > 3 {
		var list []string
		if json.Unmarshal(arr[3], &list) == nil {
			for _, g := range list {
				if g = strings.TrimSpace(g); g != "" && len(out.GPUs) < maxParsedColabGPUs {
					out.GPUs = append(out.GPUs, g)
				}
			}
		}
	}
	return out, true
}

// parseColabCCUInfo 兼容旧调用方，仅返回剩余计算单元与可用高端 GPU 列表。
func parseColabCCUInfo(raw string) (cu float64, gpus []string, ok bool) {
	d, ok := parseColabCCUDetail(raw)
	if !ok {
		return 0, nil, false
	}
	return d.CU, d.GPUs, true
}

// parseSubscriptionsText 从 myaccount.google.com/subscriptions?hl=en 页面文本解析续费态与日期。
func parseSubscriptionsText(text string) (state, ymd string, ok bool) {
	matches := reSubStatusDate.FindAllStringSubmatch(text, -1)
	for _, m := range matches {
		verb := strings.ToLower(m[1])
		parsed, err := time.Parse("Jan 2, 2006", m[2])
		if err != nil {
			parsed, err = time.Parse("January 2, 2006", m[2])
		}
		if err != nil {
			continue
		}
		ymd = parsed.Format(dateLayout)
		if verb == "renews" {
			state = "auto_renew"
		} else {
			state = "cancelled"
		}
		return state, ymd, true
	}
	return "", "", false
}

// parseOnePlansText 从 one.google.com/about/plans?hl=en 识别真实档位与订阅渠道。
// 套餐页会把 Pro、Ultra 全部列出来，只认离「Current plan」标记最近的那个套餐标题；
// Ultra 5x / 20x 由开发者权益页的月度赠金区分，这里不细分（页面上每个套餐的介绍都会出现）。
func parseOnePlansText(text, batchRaw string) (webTier, source string) {
	lines := strings.Split(strings.ToLower(text), "\n")
	best := -1
	for i, l := range lines {
		if !strings.Contains(l, "current plan") {
			continue
		}
		for j, t := range lines {
			var tier string
			switch strings.TrimSpace(t) {
			case "google ai ultra":
				tier = "ULTRA"
			case "google ai pro":
				tier = "PRO"
			default:
				continue
			}
			// 距离相同时取标记后面的标题（标记通常在卡片顶部）
			d := 2 * (j - i)
			if d < 0 {
				d = -d + 1
			}
			if best < 0 || d < best {
				best, webTier = d, tier
			}
		}
	}
	lower := strings.ToLower(text)
	batchLower := strings.ToLower(batchRaw)
	switch {
	case strings.Contains(lower, "apple settings") || strings.Contains(batchLower, "g1.ios."):
		source = "apple"
	case strings.Contains(lower, "google play"):
		source = "play_or_carrier"
	case webTier != "":
		source = "google"
	}
	return webTier, source
}

var isoCurrencyRegion = map[string]string{
	"TRY": "TR", "INR": "IN", "JPY": "JP", "GBP": "GB", "HKD": "HK",
	"TWD": "TW", "SGD": "SG", "KRW": "KR", "NGN": "NG", "PKR": "PK",
	"BRL": "BR", "ARS": "AR", "PHP": "PH", "IDR": "ID", "MYR": "MY",
	"VND": "VN", "THB": "TH", "CAD": "CA", "AUD": "AU", "NZD": "NZ",
	"CHF": "CH", "EUR": "EU", "USD": "US",
}

// inferRegionFromPlansText 从 Google One 套餐页展示的结算币种推断账号锁区国家代码。
func inferRegionFromPlansText(text string) string {
	if m := reISOCurrency.FindStringSubmatch(text); len(m) == 2 {
		if reg, ok := isoCurrencyRegion[m[1]]; ok {
			return reg
		}
	}
	switch {
	case strings.Contains(text, "NT$"):
		return "TW"
	case strings.Contains(text, "HK$"):
		return "HK"
	case strings.Contains(text, "CA$"):
		return "CA"
	case strings.Contains(text, "A$"):
		return "AU"
	case strings.Contains(text, "NZ$"):
		return "NZ"
	case strings.Contains(text, "S$"):
		return "SG"
	case strings.Contains(text, "R$"):
		return "BR"
	case strings.Contains(text, "₹"):
		return "IN"
	case strings.Contains(text, "₺"):
		return "TR"
	case strings.Contains(text, "₩"):
		return "KR"
	case strings.Contains(text, "₱"):
		return "PH"
	case strings.Contains(text, "£"):
		return "GB"
	case strings.Contains(text, "€"):
		return "EU"
	case strings.Contains(text, "¥"):
		return "JP"
	case reUSDPrice.MatchString(text) || rePlainDollar.MatchString(text):
		return "US"
	}
	return ""
}

// parseOneFamilySharing 解析 one.google.com/settings 页面的「与家庭成员共享 Google One」开关状态。
// 返回 nil 表示页面不含该设置项（如未订阅或未建家庭组），避免误报。
func parseOneFamilySharing(text, domSwitch string) *bool {
	switch strings.ToLower(strings.TrimSpace(domSwitch)) {
	case "true":
		v := true
		return &v
	case "false":
		v := false
		return &v
	}
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "share google one with") && !strings.Contains(lower, "family settings") {
		return nil
	}
	if strings.Contains(lower, "stop sharing") {
		v := true
		return &v
	}
	if strings.Contains(lower, "start sharing") {
		v := false
		return &v
	}
	return nil
}

// parseDeveloperBenefitsText 解析 me.developers.google.com/benefits?hl=en 的月度赠金与档位信号。
func parseDeveloperBenefitsText(text string, now time.Time) (total int, balance *float64, claimedMonth, inferredTier string) {
	if m := reAPIMonthly.FindStringSubmatch(text); len(m) == 2 {
		total, _ = strconv.Atoi(m[1])
		switch total {
		case 10:
			inferredTier = "PRO"
		case 40:
			inferredTier = "ULTRA_5X"
		case 100:
			inferredTier = "ULTRA_20X"
		}
	}
	if m := reAPIRemaining.FindStringSubmatch(text); len(m) == 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil && v >= 0 {
			rounded := math.Round(v*100) / 100
			balance = &rounded
			claimedMonth = now.Format(monthLayout)
		}
	} else if total > 0 && (strings.Contains(strings.ToLower(text), "billing account") || strings.Contains(strings.ToLower(text), "always use this billing account")) {
		claimedMonth = now.Format(monthLayout)
	}
	return total, balance, claimedMonth, inferredTier
}

func isSelfLabel(s string) bool {
	low := strings.ToLower(s)
	return strings.Contains(low, "(you)") ||
		strings.Contains(low, "（您）") ||
		strings.Contains(low, "(您)") ||
		strings.Contains(low, "（你）") ||
		strings.Contains(low, "(你)")
}

func stripSelfLabel(s string) string {
	out := s
	for _, tok := range []string{"(You)", "(you)", "（您）", "(您)", "（你）", "(你)"} {
		out = strings.ReplaceAll(out, tok, "")
	}
	return strings.TrimSpace(out)
}

func classifyFamilyRoleLine(s string) string {
	low := strings.ToLower(strings.TrimSpace(s))
	switch {
	case low == "family manager" ||
		low == "家人群组管理员" || low == "家人管理员" || low == "家人群組管理員" ||
		low == "家庭群组管理员" || low == "家庭管理员" || low == "家庭群組管理員":
		return "manager"
	case strings.Contains(low, "invitation sent") || strings.HasPrefix(low, "invited") ||
		strings.Contains(low, "已发送邀请") || strings.Contains(low, "邀请已发送") || strings.Contains(low, "已邀請"):
		return "invited"
	case low == "member" || low == "parent" ||
		low == "家庭成员" || low == "家人成员" || low == "成员" || low == "成員" || low == "家长" || low == "家長":
		return "member"
	default:
		return ""
	}
}

// parseFamilyDetailsText 解析 myaccount.google.com/family/details 页面角色与席位（兼容中英文「家人群组/家庭群组」及 6/6 满员场景）。
func parseFamilyDetailsText(text string) (role string, members, pending int, inferredTier string) {
	lower := strings.ToLower(text)
	if strings.Contains(lower, "google ai ultra plan") || strings.Contains(lower, "google ai ultra 方案") {
		inferredTier = "ULTRA"
	} else if strings.Contains(lower, "google ai pro plan") || strings.Contains(lower, "google ai pro 方案") {
		inferredTier = "PRO"
	}
	for _, createKw := range []string{
		"you can create a family group", "create a family group",
		"创建家庭组", "创建家庭群组", "创建家人群组", "建立家庭群組", "建立家人群組",
	} {
		if strings.Contains(lower, createKw) {
			return "none", 0, 0, inferredTier
		}
	}
	inFamily := false
	for _, famKw := range []string{
		"family manager", "leave family group",
		"家人群组管理员", "家人管理员", "家人群組管理員",
		"家庭群组管理员", "家庭管理员", "家庭群組管理員",
		"退出家人群组", "退出家庭群组", "退出家庭组", "離開家庭群組", "離開家人群組",
	} {
		if strings.Contains(lower, famKw) {
			inFamily = true
			break
		}
	}
	if !inFamily {
		return "", 0, 0, inferredTier
	}

	var clean []string
	for _, l := range strings.Split(text, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			clean = append(clean, t)
		}
	}
	selfIsManager := false
	otherIsManager := false
	for i, l := range clean {
		kind := classifyFamilyRoleLine(l)
		switch kind {
		case "invited":
			pending++
		case "manager":
			members++
			markedSelf := false
			for back := 1; back <= 2 && i-back >= 0; back++ {
				prev := clean[i-back]
				if classifyFamilyRoleLine(prev) != "" {
					break
				}
				if isSelfLabel(prev) {
					markedSelf = true
				}
			}
			if markedSelf {
				selfIsManager = true
			} else {
				otherIsManager = true
			}
		case "member":
			members++
		}
	}

	isMemberAction := strings.Contains(lower, "leave family group") ||
		strings.Contains(lower, "leave your family group") ||
		strings.Contains(lower, "退出您的家人") || strings.Contains(lower, "退出家人") ||
		strings.Contains(lower, "退出您的家庭") || strings.Contains(lower, "退出家庭") ||
		strings.Contains(lower, "離開您的家庭") || strings.Contains(lower, "離開家庭") ||
		strings.Contains(lower, "離開您的家人") || strings.Contains(lower, "離開家人")
	isManagerAction := strings.Contains(lower, "delete family group") ||
		strings.Contains(lower, "delete your family group") ||
		strings.Contains(lower, "send invitations") ||
		strings.Contains(lower, "invite family member") ||
		strings.Contains(lower, "add a family member") ||
		strings.Contains(lower, "resend invitation") ||
		strings.Contains(lower, "删除您的家人") || strings.Contains(lower, "删除家人") ||
		strings.Contains(lower, "删除您的家庭") || strings.Contains(lower, "删除家庭") ||
		strings.Contains(lower, "刪除您的家庭") || strings.Contains(lower, "刪除家庭") ||
		strings.Contains(lower, "刪除您的家人") || strings.Contains(lower, "刪除家人") ||
		strings.Contains(lower, "发送邀请") || strings.Contains(lower, "傳送邀請") ||
		strings.Contains(lower, "邀请家庭成员") || strings.Contains(lower, "邀请家人") ||
		strings.Contains(lower, "添加家庭成员") || strings.Contains(lower, "邀請家庭成員")

	switch {
	case isMemberAction:
		role = "member"
	case isManagerAction || selfIsManager:
		role = "manager"
	case otherIsManager:
		role = "member"
	default:
		role = "member"
	}
	if members == 0 && role != "" {
		members = 1
	}
	if members > 6 {
		members = 6
	}
	if members+pending > 6 {
		pending = 6 - members
	}
	return role, members, pending, inferredTier
}

type rawFamilyCard struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Status   string `json:"status"` // "manager" | "member" | "invited"
	Href     string `json:"href,omitempty"`
	MemberID string `json:"member_id,omitempty"`
	IsSelf   bool   `json:"is_self,omitempty"`
}

func isIgnoredFamilyHeader(line string) bool {
	s := strings.ToLower(strings.TrimSpace(line))
	if s == "" || len([]rune(s)) > 64 {
		return true
	}
	for _, kw := range []string{
		"your family on google", "family group", "family members", "invitations",
		"google ai ", "google one", "send invitations", "invite family member",
		"delete family", "leave family", "manage ", "learn more", "skip to",
		"您在 google 上的家庭", "您在 google 上的家人", "借助家人群组", "家人群组", "家庭群组",
		"家庭成员", "发送邀请", "退出家庭", "退出家人", "删除家庭", "删除家人", "了解详情",
	} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

func validMemberEmail(raw string) string {
	e := strings.ToLower(strings.TrimSpace(raw))
	if e == "" || strings.HasSuffix(e, "@google.com") || strings.Contains(e, "noreply") {
		return ""
	}
	if at := strings.IndexByte(e, '@'); at <= 0 || at == len(e)-1 {
		return ""
	}
	return e
}

// parseFamilyDetailsRoster 从家庭组详情页文本及 DOM/子页提取的卡片信息中解析：
// 1. 家长视角下的最多 5 个成员席位（含无昵称、不在本库的外部成员）；
// 2. 全组完整成员名册 roster（1–6 人，供主号与队员视角完整展示同组所有本库及外部成员）；
// 3. 成员视角下所属主号的真实邮箱与显示名。
func parseFamilyDetailsRoster(text string, cards []rawFamilyCard, selfEmail, selfRole string) (seats []FamilySeat, roster []FamilyRosterMember, managerEmail, managerName string) {
	selfClean := validMemberEmail(selfEmail)

	// 若没有 DOM 卡片（例如纯文本回退或单测），先把纯文本行还原成有序卡片切片统一处理
	work := make([]rawFamilyCard, 0, len(cards))
	if len(cards) > 0 {
		for _, c := range cards {
			work = append(work, rawFamilyCard{
				Name:     stripSelfLabel(c.Name),
				Email:    validMemberEmail(c.Email),
				Status:   c.Status,
				Href:     c.Href,
				MemberID: c.MemberID,
				IsSelf:   c.IsSelf || isSelfLabel(c.Name),
			})
		}
	} else {
		var clean []string
		for _, raw := range strings.Split(text, "\n") {
			if t := strings.TrimSpace(raw); t != "" {
				clean = append(clean, t)
			}
		}
		for i, line := range clean {
			roleKind := classifyFamilyRoleLine(line)
			if roleKind == "" {
				continue
			}
			var foundEmail, foundName string
			isSelf := false
			if m := reInlineEmail.FindString(line); m != "" {
				foundEmail = validMemberEmail(m)
			}
			for back := 1; back <= 2 && i-back >= 0; back++ {
				prev := clean[i-back]
				if classifyFamilyRoleLine(prev) != "" {
					break
				}
				if isSelfLabel(prev) {
					isSelf = true
				}
				if em := validMemberEmail(reInlineEmail.FindString(prev)); em != "" {
					if foundEmail == "" {
						foundEmail = em
					}
					if selfClean != "" && sameGoogleAccount(em, selfClean) {
						isSelf = true
					}
					continue
				}
				if foundName == "" && !isIgnoredFamilyHeader(prev) {
					foundName = stripSelfLabel(prev)
				}
			}
			work = append(work, rawFamilyCard{
				Name:   foundName,
				Email:  foundEmail,
				Status: roleKind,
				IsSelf: isSelf,
			})
		}
	}

	// 校准本人（IsSelf）标记：现代 Google 家人群组列表常省略「(您)/(You)」后缀
	hasSelf := false
	for i := range work {
		if work[i].Email != "" && selfClean != "" && sameGoogleAccount(work[i].Email, selfClean) {
			work[i].IsSelf = true
		}
		if work[i].IsSelf {
			hasSelf = true
			if work[i].Email == "" && selfClean != "" {
				work[i].Email = selfClean
			}
		}
	}
	if !hasSelf && selfClean != "" {
		if selfRole == "manager" {
			for i := range work {
				if work[i].Status == "manager" {
					work[i].IsSelf = true
					work[i].Email = selfClean
					hasSelf = true
					break
				}
			}
		} else if selfRole == "member" {
			// 优先认领无邮箱且无昵称的「成员」空行（如图二第 3 行），否则当其它成员都有非本人邮箱时认领唯一缺邮箱的成员行
			namelessIdx := -1
			noEmailIdxs := []int{}
			for i := range work {
				if work[i].Status != "member" {
					continue
				}
				if work[i].Email == "" {
					noEmailIdxs = append(noEmailIdxs, i)
					if work[i].Name == "" && namelessIdx < 0 {
						namelessIdx = i
					}
				}
			}
			if len(noEmailIdxs) == 1 {
				idx := noEmailIdxs[0]
				work[idx].IsSelf = true
				work[idx].Email = selfClean
				hasSelf = true
			} else if namelessIdx >= 0 {
				work[namelessIdx].IsSelf = true
				work[namelessIdx].Email = selfClean
				hasSelf = true
			}
		}
	}

	seenSeatKey := map[string]bool{}
	unnamedSeq := 0
	for _, c := range work {
		role := c.Status
		if role != "manager" && role != "invited" {
			role = "member"
		}
		if len(roster) < 6 {
			roster = append(roster, FamilyRosterMember{
				Role:   role,
				Email:  c.Email,
				Name:   c.Name,
				IsSelf: c.IsSelf,
			})
		}

		if c.IsSelf || (c.Email != "" && selfClean != "" && sameGoogleAccount(c.Email, selfClean)) {
			continue
		}
		if role == "manager" {
			if managerEmail == "" && c.Email != "" {
				managerEmail = c.Email
			}
			if managerName == "" && c.Name != "" {
				managerName = c.Name
			}
			continue
		}

		if len(seats) >= 5 {
			continue
		}
		seatName := c.Name
		key := ""
		switch {
		case c.Email != "":
			key = "e:" + canonicalGmail(c.Email)
		case c.MemberID != "":
			key = "id:" + c.MemberID
		case seatName != "":
			key = "n:" + strings.ToLower(seatName)
		default:
			unnamedSeq++
			key = fmt.Sprintf("anon:%d", unnamedSeq)
		}
		if seenSeatKey[key] {
			continue
		}
		seenSeatKey[key] = true
		if c.Email == "" && seatName == "" {
			seatName = fmt.Sprintf("未设昵称成员 #%d", len(seats)+1)
		}
		seatStatus := "joined"
		if role == "invited" {
			seatStatus = "invited"
		}
		seats = append(seats, FamilySeat{
			Slot:   len(seats) + 1,
			Email:  c.Email,
			Name:   seatName,
			Status: seatStatus,
		})
	}
	return seats, roster, managerEmail, managerName
}

func keepPinnedSeatsOnly(in []FamilySeat) []FamilySeat {
	if len(in) == 0 {
		return nil
	}
	var kept []FamilySeat
	for _, s := range in {
		if s.Note != "" || s.ExpiresAt != "" {
			kept = append(kept, s)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	out, _, _, err := normalizeFamilySeats(kept)
	if err != nil {
		return nil
	}
	return out
}

// mergeScrapedFamilySeats 将网页抓到的成员合并进已有坑位，保留用户手填的车友备注（Note）、到期日（ExpiresAt）及固定坑位号。
func mergeScrapedFamilySeats(existing []FamilySeat, scraped []FamilySeat) []FamilySeat {
	if len(scraped) == 0 {
		return existing
	}
	bySlot := map[int]FamilySeat{}
	for _, s := range existing {
		if s.Slot >= 1 && s.Slot <= 5 && !s.isEmpty() {
			bySlot[s.Slot] = s
		}
	}

	findExistingSlot := func(sc FamilySeat) int {
		if sc.Email != "" {
			for sl, cur := range bySlot {
				if cur.Email != "" && sameGoogleAccount(cur.Email, sc.Email) {
					return sl
				}
			}
		}
		if sc.Name != "" {
			for sl, cur := range bySlot {
				if cur.Name != "" && strings.EqualFold(cur.Name, sc.Name) && (cur.Email == "" || sc.Email == "") {
					return sl
				}
			}
		}
		return 0
	}

	usedSlots := map[int]bool{}
	for _, sc := range scraped {
		if sl := findExistingSlot(sc); sl > 0 {
			cur := bySlot[sl]
			if sc.Email != "" {
				cur.Email = sc.Email
			}
			if sc.Name != "" {
				cur.Name = sc.Name
			}
			cur.Status = sc.Status
			bySlot[sl] = cur
			usedSlots[sl] = true
			continue
		}
		for sl := 1; sl <= 5; sl++ {
			if _, occupied := bySlot[sl]; !occupied {
				sc.Slot = sl
				bySlot[sl] = sc
				usedSlots[sl] = true
				break
			}
		}
	}

	// 若旧坑位有邮箱但没备注也没到期日，且这次完整抓取到的邮箱列表里已无此人，说明已退组/撤回邀请，自动腾出坑位；
	// 只要用户写过备注或到期日，一律保留不误删。
	scrapedHasEmail := false
	for _, sc := range scraped {
		if sc.Email != "" {
			scrapedHasEmail = true
			break
		}
	}
	if scrapedHasEmail {
		for sl, cur := range bySlot {
			if !usedSlots[sl] && cur.Email != "" && cur.Note == "" && cur.ExpiresAt == "" {
				delete(bySlot, sl)
			}
		}
	}

	out, _, _, err := normalizeFamilySeats(mapValuesSorted(bySlot))
	if err != nil {
		return existing
	}
	return out
}

func mapValuesSorted(m map[int]FamilySeat) []FamilySeat {
	out := make([]FamilySeat, 0, len(m))
	for sl := 1; sl <= 5; sl++ {
		if s, ok := m[sl]; ok {
			out = append(out, s)
		}
	}
	return out
}

// upsertSingleFamilySeat 只增量插入或补齐单个已知成员到家长坑位里（用于同步队员号后反向补齐本库主号坑位，绝不删除主号其它席位）。
func upsertSingleFamilySeat(existing []FamilySeat, incoming FamilySeat) ([]FamilySeat, bool) {
	em := validMemberEmail(incoming.Email)
	if em == "" {
		return existing, false
	}
	bySlot := map[int]FamilySeat{}
	for _, s := range existing {
		if s.Slot >= 1 && s.Slot <= 5 && !s.isEmpty() {
			bySlot[s.Slot] = s
		}
	}
	for sl, cur := range bySlot {
		if cur.Email != "" && sameGoogleAccount(cur.Email, em) {
			changed := false
			if incoming.Status == "joined" && cur.Status == "invited" {
				cur.Status = "joined"
				changed = true
			}
			if cur.Name == "" && incoming.Name != "" {
				cur.Name = incoming.Name
				changed = true
			}
			bySlot[sl] = cur
			if !changed {
				return existing, false
			}
			out, _, _, err := normalizeFamilySeats(mapValuesSorted(bySlot))
			if err != nil {
				return existing, false
			}
			return out, true
		}
	}
	for sl := 1; sl <= 5; sl++ {
		if _, occupied := bySlot[sl]; !occupied {
			st := incoming.Status
			if st != "invited" {
				st = "joined"
			}
			bySlot[sl] = FamilySeat{
				Slot:   sl,
				Email:  em,
				Name:   strings.TrimSpace(incoming.Name),
				Status: st,
			}
			out, _, _, err := normalizeFamilySeats(mapValuesSorted(bySlot))
			if err != nil {
				return existing, false
			}
			return out, true
		}
	}
	return existing, false
}

// removeUnpinnedFamilySeat 当本库某个子号已确认退组（role=none）且主号坑位未写备注与到期日时，自动释放该旧坑位。
func removeUnpinnedFamilySeat(existing []FamilySeat, email string) ([]FamilySeat, bool) {
	if email == "" {
		return existing, false
	}
	kept := make([]FamilySeat, 0, len(existing))
	removed := false
	for _, s := range existing {
		if s.Email != "" && sameGoogleAccount(s.Email, email) && s.Note == "" && s.ExpiresAt == "" {
			removed = true
			continue
		}
		kept = append(kept, s)
	}
	if !removed {
		return existing, false
	}
	out, _, _, err := normalizeFamilySeats(kept)
	if err != nil {
		return existing, false
	}
	return out, true
}

/* ───────── CDP 页面交互与提取执行器 ───────── */

type domSnapshot struct {
	URL   string `json:"url"`
	Email string `json:"email"`
	XSRF  string `json:"xsrf"`
	Tier  string `json:"tier"`
	Text  string `json:"text"`
}

const jsInspectPage = `(() => {
  const wiz = window.WIZ_global_data || {};
  let email = typeof wiz.oPEP7c === "string" ? wiz.oPEP7c : "";
  let tier = "";
  for (const el of document.querySelectorAll("[aria-label]")) {
    const a = el.getAttribute("aria-label") || "";
    if (!email && a.includes("@")) {
      const m = a.match(/\(([^)\s]+@[^)\s]+)\)/);
      if (m) email = m[1];
    }
    if (/^ULTRA\s+tier$/i.test(a)) tier = "ULTRA";
    else if (/^PRO\s+tier$/i.test(a) && !tier) tier = "PRO";
  }
  if (!email) {
    for (const sc of document.querySelectorAll("script")) {
      const t = sc.textContent || "";
      if (t.includes("this.gbar_")) {
        const m = t.match(/"([a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,})"/);
        if (m) { email = m[1]; break; }
      }
    }
  }
  return JSON.stringify({
    url: location.href,
    email: email.toLowerCase(),
    xsrf: typeof wiz.SNlM0e === "string" ? wiz.SNlM0e : "",
    tier,
    text: (document.body ? document.body.innerText : "").slice(0, 16000),
  });
})()`

const jsInspectOneSettings = `(() => {
  const norm = (s) => (s || "").replace(/\s+/g, " ").trim().toLowerCase();
  const candidates = document.querySelectorAll('[role="switch"], input[type="checkbox"], button[aria-checked]');
  for (const el of candidates) {
    let cur = el;
    for (let depth = 0; depth < 6 && cur; depth++, cur = cur.parentElement) {
      const txt = norm(cur.innerText || cur.getAttribute("aria-label") || "");
      if (txt.includes("share google one with") || txt.includes("share with your family")) {
        const aria = el.getAttribute("aria-checked");
        if (aria === "true" || aria === "false") return aria;
        if (typeof el.checked === "boolean") return String(el.checked);
      }
    }
  }
  return "";
})()`

// buildInspectFamilyCardsJS 在 myaccount.google.com/family/details 页面 1:1 提取全组所有行（管理员、已入组、待接受邀请及无昵称成员），
// 并严格按每个成员专属 memberId / 独立子页主区配对真实邮箱，杜绝同组其他成员邮箱张冠李戴。
func buildInspectFamilyCardsJS(selfEmail string) string {
	selfJSON, _ := json.Marshal(strings.ToLower(strings.TrimSpace(selfEmail)))
	return `(async (selfRaw) => {
  const emailRe = /[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}/g;
  const canon = (raw) => {
    const e = (raw || "").trim().toLowerCase();
    const at = e.indexOf("@");
    if (at <= 0) return e;
    let local = e.slice(0, at);
    let dom = e.slice(at + 1);
    if (dom === "googlemail.com") dom = "gmail.com";
    if (dom === "gmail.com") {
      const plus = local.indexOf("+");
      if (plus >= 0) local = local.slice(0, plus);
      local = local.replace(/\./g, "");
    }
    return local + "@" + dom;
  };
  const selfCanon = canon(selfRaw);
  const isValidEmail = (raw) => {
    const e = (raw || "").trim().toLowerCase();
    if (!e || e.endsWith("@google.com") || e.includes("noreply") || e.includes("example.")) return false;
    const at = e.indexOf("@");
    return at > 0 && at < e.length - 1;
  };
  const isSelfMarker = (s) => /\(you\)|（您）|\(您\)|（你）|\(你\)/i.test(s || "");
  const cleanSelf = (s) => (s || "").replace(/\(you\)|（您）|\(您\)|（你）|\(你\)/gi, "").trim();
  const detectStatus = (txt) => {
    const low = (txt || "").toLowerCase();
    if (/family manager|家人群组管理员|家人管理员|家人群組管理員|家庭群组管理员|家庭管理员|家庭群組管理員/i.test(low)) return "manager";
    if (/invitation sent|^invited\b|已发送邀请|邀请已发送|已邀請/im.test(low)) return "invited";
    if (/\b(member|parent)\b|家庭成员|家人成员|^成员$|^成員$|^家长$|^家長$/im.test(low)) return "member";
    return "";
  };
  const isRoleLabelLine = (s) => {
    const ll = (s || "").trim().toLowerCase();
    return ll === "family manager" || ll === "member" || ll === "parent" ||
      ll === "家人群组管理员" || ll === "家人管理员" || ll === "家人群組管理員" ||
      ll === "家庭群组管理员" || ll === "家庭管理员" || ll === "家庭群組管理員" ||
      ll === "家庭成员" || ll === "家人成员" || ll === "成员" || ll === "成員" || ll === "家长" || ll === "家長" ||
      ll.includes("invitation sent") || ll.startsWith("invited") ||
      ll.includes("已发送邀请") || ll.includes("邀请已发送") || ll.includes("已邀請") ||
      ll.startsWith("expires ");
  };
  const extractMemberIdFromHref = (href) => {
    if (!href) return "";
    const m = href.match(/\/family\/(?:member|parent|invitation)\/(?:[a-z]\/)?([^/?#]+)/i);
    return m ? decodeURIComponent(m[1]) : "";
  };
  const ensureHlEn = (rawHref) => {
    if (!rawHref) return "";
    try {
      const u = new URL(rawHref, document.baseURI);
      if (u.protocol !== "https:" || (!u.hostname.endsWith(".google.com") && u.hostname !== "google.com")) return "";
      if (!u.pathname.includes("/family/member") && !u.pathname.includes("/family/invitation") && !u.pathname.includes("/family/parent")) {
        return "";
      }
      if (!u.searchParams.get("hl")) u.searchParams.set("hl", "en");
      return u.href;
    } catch {
      return "";
    }
  };

  // 1. 以视觉行容器（listitem / li / 独立链接）为单位 1:1 采集，保证无昵称成员行不丢、不与其它行合并
  const seenRowEls = new Set();
  const cards = [];
  const rawNodes = document.querySelectorAll('a[href*="family/member"], a[href*="family/invitation"], a[href*="family/parent"], [role="listitem"], li, div[data-member-id]');
  for (const node of rawNodes) {
    let rowEl = node.closest('[role="listitem"], li') || node;
    if (rowEl.querySelectorAll('[role="listitem"]').length > 1 ||
        rowEl.querySelectorAll('a[href*="family/member"], a[href*="family/invitation"], a[href*="family/parent"], [data-member-id]').length > 1) {
      rowEl = node;
    }
    if (rowEl.querySelectorAll('a[href*="family/member"], a[href*="family/invitation"], a[href*="family/parent"], [data-member-id]').length > 1) {
      continue;
    }
    if (seenRowEls.has(rowEl)) continue;

    const raw = (rowEl.innerText || "").trim();
    if (!raw || raw.length > 400) continue;
    const status = detectStatus(raw);
    if (!status) continue;
    seenRowEls.add(rowEl);

    let is_self = isSelfMarker(raw);
    let anchor = rowEl.tagName === "A" ? rowEl : (
      rowEl.querySelector('a[href*="family/member"], a[href*="family/invitation"], a[href*="family/parent"]') ||
      rowEl.closest('a[href*="family/member"], a[href*="family/invitation"], a[href*="family/parent"]')
    );
    let href = anchor ? ensureHlEn(anchor.href) : "";
    let member_id = extractMemberIdFromHref(href);
    if (!member_id) {
      const mid = rowEl.getAttribute("data-member-id") || rowEl.querySelector("[data-member-id]")?.getAttribute("data-member-id") || "";
      if (mid) {
        member_id = mid.trim();
        if (!href && /^\d+$/.test(member_id)) {
          href = ensureHlEn(new URL("family/member/g/" + member_id, document.baseURI).href);
        }
      }
    }

    let email = "";
    const dataEmail = rowEl.getAttribute("data-email") || rowEl.querySelector("[data-email]")?.getAttribute("data-email") || "";
    const dm = dataEmail.match(emailRe);
    if (dm && isValidEmail(dm[0])) email = dm[0].toLowerCase();
    if (!email) {
      const matches = raw.match(emailRe) || [];
      for (const cand of matches) {
        if (isValidEmail(cand)) { email = cand.toLowerCase(); break; }
      }
    }
    if (email && selfCanon && canon(email) === selfCanon) is_self = true;

    const lines = raw.split(/\n+/).map((s) => s.trim()).filter(Boolean);
    let name = "";
    for (const l of lines) {
      if (isRoleLabelLine(l)) continue;
      const onlyEmail = (l.match(emailRe) || [])[0];
      if (onlyEmail && l.toLowerCase() === onlyEmail.toLowerCase()) continue;
      const cleaned = cleanSelf(l);
      if (cleaned) { name = cleaned; break; }
    }

    cards.push({ name, email, status, href, member_id, is_self });
  }

  // 解析页面内 AF_initDataCallback({..., data: [...]}) 的 JSON 数组树，仅在「单人最小子树（唯一邮箱 + 唯一 member_id/唯一姓名）」时配对，绝不跨成员串号
  const parseAFDataArrays = (srcText) => {
    const arrays = [];
    const marker = "AF_initDataCallback(";
    let pos = 0;
    while (true) {
      const idx = srcText.indexOf(marker, pos);
      if (idx < 0) break;
      pos = idx + marker.length;
      const dataKey = srcText.indexOf("data:", pos);
      if (dataKey < 0 || dataKey - pos > 240) continue;
      let start = dataKey + 5;
      while (start < srcText.length && /\s/.test(srcText[start])) start++;
      if (srcText[start] !== "[") continue;
      let depth = 0, inStr = false, esc = false, end = -1;
      for (let i = start; i < srcText.length; i++) {
        const ch = srcText[i];
        if (inStr) {
          if (esc) esc = false;
          else if (ch === "\\") esc = true;
          else if (ch === '"') inStr = false;
          continue;
        }
        if (ch === '"') inStr = true;
        else if (ch === "[") depth++;
        else if (ch === "]") {
          depth--;
          if (depth === 0) { end = i + 1; break; }
        }
      }
      if (end > start) {
        try { arrays.push(JSON.parse(srcText.slice(start, end))); } catch {}
        pos = end;
      }
    }
    return arrays;
  };

  const matchCardsFromAFScripts = (srcText, targetCards, idOnly) => {
    const trees = parseAFDataArrays(srcText);
    if (!trees.length) return;
    const knownIds = new Set(cards.map((c) => c.member_id).filter(Boolean));
    const nameCounts = new Map();
    for (const c of cards) {
      if (c.name) {
        const low = c.name.toLowerCase();
        nameCounts.set(low, (nameCounts.get(low) || 0) + 1);
      }
    }
    const visit = (node) => {
      if (!Array.isArray(node)) return { emails: new Set(), ids: new Set(), names: new Set() };
      const emails = new Set();
      const ids = new Set();
      const names = new Set();
      for (const item of node) {
        if (Array.isArray(item)) {
          const sub = visit(item);
          for (const e of sub.emails) emails.add(e);
          for (const id of sub.ids) ids.add(id);
          for (const nm of sub.names) names.add(nm);
        } else if (typeof item === "string") {
          const trimmed = item.trim();
          if (knownIds.has(trimmed)) ids.add(trimmed);
          const low = trimmed.toLowerCase();
          if (nameCounts.has(low)) names.add(low);
          const ems = trimmed.match(emailRe) || [];
          for (const em of ems) {
            if (isValidEmail(em)) emails.add(em.toLowerCase());
          }
        }
      }
      if (emails.size === 1) {
        const onlyEmail = Array.from(emails)[0];
        if (ids.size === 1) {
          const mid = Array.from(ids)[0];
          const hit = targetCards.find((c) => c.member_id === mid);
          if (hit) {
            if (selfCanon && canon(onlyEmail) === selfCanon) {
              hit.is_self = true;
              hit.email = onlyEmail;
            } else if (!hit.email) {
              hit.email = onlyEmail;
            }
          }
        } else if (!idOnly && ids.size === 0 && names.size === 1) {
          const nm = Array.from(names)[0];
          if (nameCounts.get(nm) === 1) {
            const hit = targetCards.find((c) => !c.member_id && c.name.toLowerCase() === nm);
            if (hit) {
              if (selfCanon && canon(onlyEmail) === selfCanon) {
                hit.is_self = true;
                hit.email = onlyEmail;
              } else if (!hit.email) {
                hit.email = onlyEmail;
              }
            }
          }
        }
      }
      return { emails, ids, names };
    };
    for (const t of trees) visit(t);
  };

  // 2. 先在当前概览页的 AF_initDataCallback 结构化树中按唯一 member_id / 唯一姓名精准提取
  const overviewScripts = Array.from(document.querySelectorAll("script"))
    .map((s) => s.textContent || "")
    .filter((t) => t.includes("AF_initDataCallback"))
    .join("\n");
  if (overviewScripts) {
    matchCardsFromAFScripts(overviewScripts, cards, false);
  }

  // 3. 对仍缺邮箱的卡片并发拉取各自详情子页（只采纳子页 <main> 单人主区邮箱或该卡片自身 member_id 对应的 AF 子树）
  const parseDetailHTML = (html, card) => {
    const res = { email: "", name: "", onlySelf: false };
    try {
      const doc = new DOMParser().parseFromString(html, "text/html");
      for (const junk of doc.querySelectorAll("header, [role='banner'], #gb, [data-ogsr-up], nav, footer, script, style, noscript")) {
        junk.remove();
      }
      const root = doc.querySelector("main, [role='main']");
      const found = new Set();
      if (root) {
        for (const a of root.querySelectorAll('a[href^="mailto:"]')) {
          const em = (a.getAttribute("href") || "").slice(7).split("?")[0].trim().toLowerCase();
          if (isValidEmail(em)) found.add(em);
        }
        for (const de of root.querySelectorAll("[data-email]")) {
          const em = (de.getAttribute("data-email") || "").trim().toLowerCase();
          if (isValidEmail(em)) found.add(em);
        }
        const txtMatches = (root.textContent || "").match(emailRe) || [];
        for (const em of txtMatches) {
          if (isValidEmail(em)) found.add(em.toLowerCase());
        }
        const h = root.querySelector("h1, h2");
        if (h) {
          const ht = cleanSelf((h.textContent || "").trim());
          if (ht && ht.length <= 60 && !isRoleLabelLine(ht) && !(ht.match(emailRe))) {
            res.name = ht;
          }
        }
      }
      const allFound = Array.from(found);
      const nonSelf = allFound.filter((e) => !selfCanon || canon(e) !== selfCanon);
      if (nonSelf.length === 1) {
        res.email = nonSelf[0];
        return res;
      }
      if (allFound.length > 0 && nonSelf.length === 0) {
        res.onlySelf = true;
        return res;
      }
    } catch {}

    if (card.member_id) {
      const temp = { ...card, email: "", is_self: false };
      matchCardsFromAFScripts(html, [temp], true);
      if (temp.is_self) res.onlySelf = true;
      else if (temp.email) res.email = temp.email;
    }
    return res;
  };

  const targets = cards.filter((c) => !c.is_self && !c.email && c.href).slice(0, 6);
  await Promise.all(targets.map(async (card) => {
    const ctl = new AbortController();
    const timer = setTimeout(() => ctl.abort(), 4500);
    try {
      const r = await fetch(card.href, { credentials: "include", signal: ctl.signal });
      if (!r.ok) return;
      if (r.url && !r.url.includes("/family/member") && !r.url.includes("/family/invitation") && !r.url.includes("/family/parent")) {
        return;
      }
      const html = await r.text();
      const info = parseDetailHTML(html, card);
      if (info.onlySelf) {
        card.is_self = true;
        if (selfRaw) card.email = selfRaw;
      } else {
        if (info.email) card.email = info.email;
        if (!card.name && info.name) card.name = info.name;
      }
    } catch {
      /* 忽略单条拉取超时，交由 Go 侧兜底 */
    } finally {
      clearTimeout(timer);
    }
  }));

  return JSON.stringify(cards);
})(` + string(selfJSON) + `)`
}

// buildInspectLiveMemberPageJS 当 fetch 未拿到邮箱时，直接导航进入该成员详情页读取渲染后的 <main> 单人主区（严禁扫全页混合脚本防串号）。
func buildInspectLiveMemberPageJS(selfEmail string) string {
	selfJSON, _ := json.Marshal(strings.ToLower(strings.TrimSpace(selfEmail)))
	return `((selfRaw) => {
  const emailRe = /[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}/g;
  const canon = (raw) => {
    const e = (raw || "").trim().toLowerCase();
    const at = e.indexOf("@");
    if (at <= 0) return e;
    let local = e.slice(0, at);
    let dom = e.slice(at + 1);
    if (dom === "googlemail.com") dom = "gmail.com";
    if (dom === "gmail.com") {
      const plus = local.indexOf("+");
      if (plus >= 0) local = local.slice(0, plus);
      local = local.replace(/\./g, "");
    }
    return local + "@" + dom;
  };
  const selfCanon = canon(selfRaw);
  const isValid = (raw) => {
    const e = (raw || "").trim().toLowerCase();
    if (!e || e.endsWith("@google.com") || e.includes("noreply")) return false;
    const at = e.indexOf("@");
    return at > 0 && at < e.length - 1;
  };
  if (!location.pathname.includes("/family/member") && !location.pathname.includes("/family/invitation") && !location.pathname.includes("/family/parent")) {
    return JSON.stringify({ email: "", name: "", only_self: false });
  }
  const root = document.querySelector("main, [role='main']");
  let email = "";
  let name = "";
  let only_self = false;
  if (root) {
    const found = new Set();
    for (const m of ((root.innerText || "").match(emailRe) || [])) {
      if (isValid(m)) found.add(m.toLowerCase());
    }
    const all = Array.from(found);
    const nonSelf = all.filter((e) => !selfCanon || canon(e) !== selfCanon);
    if (nonSelf.length === 1) {
      email = nonSelf[0];
    } else if (all.length > 0 && nonSelf.length === 0) {
      only_self = true;
    }
    const h = root.querySelector("h1, h2");
    if (h) name = (h.innerText || "").trim();
  }
  return JSON.stringify({ email, name, only_self });
})(` + string(selfJSON) + `)`
}

func resolveMissingCardEmailsByNav(ctx context.Context, cli *cdpClient, sessionID, selfEmail, role string, cards []rawFamilyCard) {
	navCount := 0
	for i := range cards {
		c := &cards[i]
		if c.IsSelf || c.Email != "" || c.Href == "" {
			continue
		}
		if role == "manager" && c.Status == "manager" {
			continue
		}
		safeURL, ok := allowGoogleURL(c.Href)
		if !ok {
			continue
		}
		_ = navigateAndSettle(ctx, cli, sessionID, safeURL, 1300*time.Millisecond, nil)
		raw, err := evalString(ctx, cli, sessionID, buildInspectLiveMemberPageJS(selfEmail), false)
		if err == nil && raw != "" {
			var got struct {
				Email    string `json:"email"`
				Name     string `json:"name"`
				OnlySelf bool   `json:"only_self"`
			}
			if json.Unmarshal([]byte(raw), &got) == nil {
				if got.OnlySelf {
					c.IsSelf = true
					c.Email = strings.ToLower(strings.TrimSpace(selfEmail))
				} else if em := validMemberEmail(got.Email); em != "" && !sameGoogleAccount(em, selfEmail) {
					c.Email = em
				}
				if c.Name == "" && got.Name != "" {
					c.Name = stripSelfLabel(got.Name)
				}
			}
		}
		navCount++
		if navCount >= 5 {
			break
		}
	}
}

func evalString(ctx context.Context, cli *cdpClient, sessionID, expr string, awaitPromise bool) (string, error) {
	var resp struct {
		Result struct {
			Type  string `json:"type"`
			Value any    `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	err := cli.call(ctx, sessionID, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
		"awaitPromise":  awaitPromise,
	}, &resp)
	if err != nil {
		return "", err
	}
	if resp.ExceptionDetails != nil {
		return "", errors.New(resp.ExceptionDetails.Text)
	}
	s, _ := resp.Result.Value.(string)
	return s, nil
}

func inspectDOM(ctx context.Context, cli *cdpClient, sessionID string) (domSnapshot, error) {
	raw, err := evalString(ctx, cli, sessionID, jsInspectPage, false)
	if err != nil {
		return domSnapshot{}, err
	}
	var snap domSnapshot
	err = json.Unmarshal([]byte(raw), &snap)
	return snap, err
}

func isSignInURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "accounts.google.com"
}

// applyCleanUA 在无头实例导航前把 HeadlessChrome 清洗为同版本正常 Chrome UA，避免触发 Google 二次验证或掉登录。
func applyCleanUA(ctx context.Context, cli *cdpClient, sessionID string) {
	var ver struct {
		UserAgent string `json:"userAgent"`
	}
	if cli.call(ctx, "", "Browser.getVersion", nil, &ver) != nil || ver.UserAgent == "" {
		return
	}
	cleanUA := strings.ReplaceAll(ver.UserAgent, "HeadlessChrome/", "Chrome/")
	fullVer := "158.0.0.0"
	major := "158"
	if idx := strings.Index(cleanUA, "Chrome/"); idx >= 0 {
		rest := cleanUA[idx+len("Chrome/"):]
		if sp := strings.IndexByte(rest, ' '); sp > 0 {
			rest = rest[:sp]
		}
		if rest != "" {
			fullVer = rest
			if dot := strings.IndexByte(rest, '.'); dot > 0 {
				major = rest[:dot]
			}
		}
	}
	plat := "Windows"
	platVer := "15.0.0"
	arch := "x86"
	if runtime.GOOS == "darwin" {
		plat = "macOS"
		arch = "arm"
	}
	_ = cli.call(ctx, sessionID, "Emulation.setUserAgentOverride", map[string]any{
		"userAgent":      cleanUA,
		"acceptLanguage": "en-US,en;q=0.9,zh-CN;q=0.8",
		"platform":       plat,
		"userAgentMetadata": map[string]any{
			"brands": []map[string]string{
				{"brand": "Not.A/Brand", "version": "99"},
				{"brand": "Google Chrome", "version": major},
				{"brand": "Chromium", "version": major},
			},
			"fullVersion":     fullVer,
			"platform":        plat,
			"platformVersion": platVer,
			"architecture":    arch,
			"model":           "",
			"mobile":          false,
		},
	}, nil)
}

// navigateAndSettle 导航到指定 URL 并等待 load + 短暂异步渲染，同时收集命中的网络响应体。
func navigateAndSettle(ctx context.Context, cli *cdpClient, sessionID, targetURL string, settle time.Duration, matchURL func(string) bool) []string {
	var (
		mu      sync.Mutex
		reqIDs  []string
		loaded  = make(chan struct{}, 1)
	)
	unsub := cli.subscribe(func(ev cdpEvent) {
		if ev.SessionID != sessionID {
			return
		}
		switch ev.Method {
		case "Page.loadEventFired":
			select {
			case loaded <- struct{}{}:
			default:
			}
		case "Network.responseReceived":
			if matchURL == nil {
				return
			}
			var p struct {
				RequestID string `json:"requestId"`
				Response  struct {
					URL    string `json:"url"`
					Status int    `json:"status"`
				} `json:"response"`
			}
			if json.Unmarshal(ev.Params, &p) == nil && p.Response.Status == 200 && matchURL(p.Response.URL) {
				mu.Lock()
				reqIDs = append(reqIDs, p.RequestID)
				mu.Unlock()
			}
		}
	})
	defer unsub()

	stepCtx, cancel := context.WithTimeout(ctx, 16*time.Second)
	defer cancel()
	_ = cli.call(stepCtx, sessionID, "Page.navigate", map[string]any{"url": targetURL}, nil)

	select {
	case <-loaded:
	case <-stepCtx.Done():
	}

	timer := time.NewTimer(settle)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}

	mu.Lock()
	ids := append([]string(nil), reqIDs...)
	mu.Unlock()

	bodies := make([]string, 0, len(ids))
	for _, rid := range ids {
		var rb struct {
			Body          string `json:"body"`
			Base64Encoded bool   `json:"base64Encoded"`
		}
		bctx, bcancel := context.WithTimeout(ctx, 2*time.Second)
		err := cli.call(bctx, sessionID, "Network.getResponseBody", map[string]string{"requestId": rid}, &rb)
		bcancel()
		if err != nil || rb.Body == "" {
			continue
		}
		text := rb.Body
		if rb.Base64Encoded {
			if dec, err := base64.StdEncoding.DecodeString(rb.Body); err == nil {
				text = string(dec)
			}
		}
		bodies = append(bodies, text)
	}
	return bodies
}

// fetchFlowViaSameOriginRPC 在错过首屏网络包（如模式 A 顺手监听）时，直接在 flow.google.com 同源发起轻量 nzlxg 查询。
func fetchFlowViaSameOriginRPC(ctx context.Context, cli *cdpClient, sessionID string) (int, string, bool) {
	js := `(async () => {
		const at = window.WIZ_global_data?.SNlM0e || "";
		const body = "f.req=" + encodeURIComponent(JSON.stringify([[["nzlxg","[]",null,"generic"]]])) + (at ? "&at=" + encodeURIComponent(at) : "");
		const r = await fetch("/_/AiSandboxAngularFrontend/data/batchexecute?rpcids=nzlxg&source-path=%2F", {
			method: "POST",
			headers: { "Content-Type": "application/x-www-form-urlencoded;charset=UTF-8" },
			body,
		});
		return r.ok ? await r.text() : "";
	})()`
	raw, err := evalString(ctx, cli, sessionID, js, true)
	if err != nil || raw == "" {
		return 0, "", false
	}
	return parseFlowBatchExecute(raw)
}

func fetchColabDetailViaSameOrigin(ctx context.Context, cli *cdpClient, sessionID string) (colabCCUDetail, bool) {
	js := `(async () => {
		const r = await fetch("/tun/m/ccu-info?authuser=0", { headers: { "X-Goog-Colab-Token": "1" } });
		return r.ok ? await r.text() : "";
	})()`
	raw, err := evalString(ctx, cli, sessionID, js, true)
	if err != nil || raw == "" {
		return colabCCUDetail{}, false
	}
	return parseColabCCUDetail(raw)
}

func fetchColabViaSameOrigin(ctx context.Context, cli *cdpClient, sessionID string) (float64, []string, bool) {
	d, ok := fetchColabDetailViaSameOrigin(ctx, cli, sessionID)
	if !ok {
		return 0, nil, false
	}
	return d.CU, d.GPUs, true
}

func applyColabDetailToPerks(p *AccountPerks, d colabCCUDetail, now time.Time) {
	cu := d.CU
	p.ColabCU = &cu
	p.ColabBurnRate = d.BurnRate
	p.ColabActiveRuntimes = d.ActiveRuntimes
	p.ColabGPUs = d.GPUs
	if cu > 0 && p.ColabObservedAt == "" {
		p.ColabObservedAt = now.Format(dateLayout)
	} else if cu == 0 {
		p.ColabObservedAt = ""
	}
}

func verifyPageAccount(accEmail, pageEmail string) (mismatch bool) {
	if pageEmail == "" {
		return false
	}
	return !sameGoogleAccount(accEmail, pageEmail)
}

func rankWebTier(t string) int {
	switch t {
	case "ULTRA_20X":
		return 4
	case "ULTRA_5X":
		return 3
	case "ULTRA":
		return 2
	case "PRO":
		return 1
	}
	return 0
}

// mergeWebTier 合并同一次同步里各页面的档位信号，取最高的。
func mergeWebTier(cur, candidate string) string {
	if rankWebTier(candidate) > rankWebTier(cur) {
		return candidate
	}
	return cur
}

// observeWebTier 用这次看到的档位更新存下的档位：降级、退订也要跟着变，不能只升不降；
// 只有笼统的 ULTRA 不覆盖之前已细分出的 Ultra 5x / 20x。
func observeWebTier(stored, seen string) string {
	if seen == "" || (seen == "ULTRA" && strings.HasPrefix(stored, "ULTRA_")) {
		return stored
	}
	return seen
}

type perksCollectState struct {
	gotAny         bool
	needsLogin     bool
	mismatch       bool
	billingAuth    string
	webTier        string
	flowCredits    *int
	flowGrantAt    string
	colabDetail    *colabCCUDetail
	apiTotal       int
	apiBalance     *float64
	apiMonth       string
	billState      string
	billDate       string
	billSource     string
	inferredReg    string
	oneShared      *bool
	famRole        string
	famMembers     int
	famPending     int
	famSeats       []FamilySeat
	famRoster      []FamilyRosterMember
	famManager     string
	famManagerName string
}

// collectAllPerksOnSession 在单个后台标签页内串行访问目标页采集全部 5 项权益。
func collectAllPerksOnSession(ctx context.Context, cli *cdpClient, sessionID string, acc Account) (func(*AccountPerks) (bool, error), error) {
	_ = cli.call(ctx, sessionID, "Page.enable", nil, nil)
	_ = cli.call(ctx, sessionID, "Network.enable", map[string]any{"maxPostDataSize": 4096}, nil)
	applyCleanUA(ctx, cli, sessionID)

	now := time.Now()
	st := &perksCollectState{}
	st.collectFlowStage(ctx, cli, sessionID, acc)
	if st.mismatch {
		return func(p *AccountPerks) (bool, error) {
			p.WebStatus = "account_mismatch"
			p.WebError = "独立浏览器当前登录的账号与该条目邮箱不一致"
			return false, nil
		}, nil
	}
	st.collectColabStage(ctx, cli, sessionID, acc)
	st.collectBenefitsStage(ctx, cli, sessionID, acc, now)
	st.collectBillingAndOneStage(ctx, cli, sessionID, acc)
	st.collectFamilyStage(ctx, cli, sessionID, acc)
	st.collectOneSharingStage(ctx, cli, sessionID, acc)
	return st.buildPerksMergeFn(now), nil
}

func (st *perksCollectState) collectFlowStage(ctx context.Context, cli *cdpClient, sessionID string, acc Account) {
	flowBodies := navigateAndSettle(ctx, cli, sessionID, "https://flow.google.com/", 3200*time.Millisecond, func(u string) bool {
		return strings.Contains(u, "batchexecute") && strings.Contains(u, "nzlxg")
	})
	snap, err := inspectDOM(ctx, cli, sessionID)
	if err != nil {
		return
	}
	if isSignInURL(snap.URL) || strings.Contains(strings.ToLower(snap.Text), "sign in with google") {
		st.needsLogin = true
		return
	}
	if verifyPageAccount(acc.Email, snap.Email) {
		st.mismatch = true
		return
	}
	st.webTier = mergeWebTier(st.webTier, snap.Tier)
	for _, b := range flowBodies {
		if c, next, ok := parseFlowBatchExecute(b); ok {
			st.flowCredits = &c
			st.flowGrantAt = next
			st.gotAny = true
			return
		}
	}
	if c, next, ok := fetchFlowViaSameOriginRPC(ctx, cli, sessionID); ok {
		st.flowCredits = &c
		st.flowGrantAt = next
		st.gotAny = true
	}
}

func (st *perksCollectState) collectColabStage(ctx context.Context, cli *cdpClient, sessionID string, acc Account) {
	_ = navigateAndSettle(ctx, cli, sessionID, "https://colab.research.google.com/signup?hl=en", 1200*time.Millisecond, nil)
	snap, err := inspectDOM(ctx, cli, sessionID)
	if err != nil || isSignInURL(snap.URL) {
		return
	}
	if verifyPageAccount(acc.Email, snap.Email) {
		st.mismatch = true
		return
	}
	if d, ok := fetchColabDetailViaSameOrigin(ctx, cli, sessionID); ok {
		st.colabDetail = &d
		st.gotAny = true
	}
}

func (st *perksCollectState) collectBenefitsStage(ctx context.Context, cli *cdpClient, sessionID string, acc Account, now time.Time) {
	_ = navigateAndSettle(ctx, cli, sessionID, "https://me.developers.google.com/benefits?hl=en", 2500*time.Millisecond, nil)
	snap, err := inspectDOM(ctx, cli, sessionID)
	if err != nil || isSignInURL(snap.URL) || verifyPageAccount(acc.Email, snap.Email) {
		return
	}
	tot, bal, month, tier := parseDeveloperBenefitsText(snap.Text, now)
	if tot > 0 {
		st.apiTotal = tot
		st.gotAny = true
	}
	if bal != nil {
		st.apiBalance = bal
	}
	if month != "" {
		st.apiMonth = month
	}
	st.webTier = mergeWebTier(st.webTier, tier)
}

func (st *perksCollectState) collectBillingAndOneStage(ctx context.Context, cli *cdpClient, sessionID string, acc Account) {
	_ = navigateAndSettle(ctx, cli, sessionID, "https://myaccount.google.com/subscriptions?hl=en", 2000*time.Millisecond, nil)
	if snap, err := inspectDOM(ctx, cli, sessionID); err == nil {
		if isSignInURL(snap.URL) {
			if strings.Contains(snap.URL, "challenge") || strings.Contains(snap.URL, "reauth") {
				st.billingAuth = "needs_reauth"
			} else {
				st.needsLogin = true
			}
		} else if !verifyPageAccount(acc.Email, snap.Email) {
			if bs, ymd, ok := parseSubscriptionsText(snap.Text); ok {
				st.billState, st.billDate = bs, ymd
				st.gotAny = true
			}
		}
	}

	oneBodies := navigateAndSettle(ctx, cli, sessionID, "https://one.google.com/about/plans?hl=en", 2000*time.Millisecond, func(u string) bool {
		return strings.Contains(u, "batchexecute") && strings.Contains(u, "fS7U4c")
	})
	if snap, err := inspectDOM(ctx, cli, sessionID); err == nil && !isSignInURL(snap.URL) && !verifyPageAccount(acc.Email, snap.Email) {
		t, src := parseOnePlansText(snap.Text, strings.Join(oneBodies, "\n"))
		st.webTier = mergeWebTier(st.webTier, t)
		if src != "" {
			st.billSource = src
		}
		if reg := inferRegionFromPlansText(snap.Text); reg != "" {
			st.inferredReg = reg
		}
		if t != "" {
			st.gotAny = true
		}
	}
}

func (st *perksCollectState) collectFamilyStage(ctx context.Context, cli *cdpClient, sessionID string, acc Account) {
	_ = navigateAndSettle(ctx, cli, sessionID, "https://myaccount.google.com/family/details?hl=en", 1800*time.Millisecond, nil)
	snap, err := inspectDOM(ctx, cli, sessionID)
	if err != nil || isSignInURL(snap.URL) || verifyPageAccount(acc.Email, snap.Email) {
		return
	}
	role, mem, pend, tier := parseFamilyDetailsText(snap.Text)
	st.webTier = mergeWebTier(st.webTier, tier)
	if role == "" {
		return
	}
	var cards []rawFamilyCard
	if role != "none" {
		role, cards = inspectFamilyCardsOnPage(ctx, cli, sessionID, acc.Email, role)
	}
	st.famRole, st.famMembers, st.famPending = role, mem, pend
	st.gotAny = true
	if role == "none" {
		return
	}
	seats, roster, mgrEmail, mgrName := parseFamilyDetailsRoster(snap.Text, cards, acc.Email, role)
	st.famRoster = roster
	if len(cards) > 0 {
		joinedCnt, invCnt := 0, 0
		for _, r := range roster {
			if r.Role == "invited" {
				invCnt++
			} else {
				joinedCnt++
			}
		}
		if joinedCnt > st.famMembers {
			st.famMembers = min(6, joinedCnt)
		}
		if invCnt > st.famPending {
			st.famPending = min(6-st.famMembers, invCnt)
		}
	}
	if role == "manager" {
		st.famSeats = seats
	} else if role == "member" {
		st.famManager = mgrEmail
		st.famManagerName = mgrName
	}
}

func inspectFamilyCardsOnPage(ctx context.Context, cli *cdpClient, sessionID, email, role string) (string, []rawFamilyCard) {
	if linkSig, lerr := evalString(ctx, cli, sessionID, `(() => {
  if (document.querySelector('a[href*="/family/leave"]')) return "member";
  if (document.querySelector('a[href*="/family/delete"], a[href*="/family/invite"]')) return "manager";
  return "";
})()`, false); lerr == nil && (linkSig == "manager" || linkSig == "member") {
		role = linkSig
	}
	var cards []rawFamilyCard
	if rawCards, cerr := evalString(ctx, cli, sessionID, buildInspectFamilyCardsJS(email), true); cerr == nil && rawCards != "" {
		_ = json.Unmarshal([]byte(rawCards), &cards)
	}
	role = calibrateFamilyRoleByCards(cards, email, role)
	resolveMissingCardEmailsByNav(ctx, cli, sessionID, email, role, cards)
	for _, c := range cards {
		if c.IsSelf || (c.Email != "" && sameGoogleAccount(c.Email, email)) {
			if c.Status == "manager" {
				return "manager", cards
			}
			return "member", cards
		}
	}
	return role, cards
}

func calibrateFamilyRoleByCards(cards []rawFamilyCard, email, role string) string {
	mgrNoHref, memberHasHref := false, false
	for _, c := range cards {
		if c.Status == "manager" && c.Href == "" && c.Email == "" {
			mgrNoHref = true
		}
		if c.Status != "manager" && c.Href != "" {
			memberHasHref = true
		}
		if c.IsSelf || (c.Email != "" && sameGoogleAccount(c.Email, email)) {
			if c.Status == "manager" {
				return "manager"
			}
			return "member"
		}
		if c.Status == "manager" && c.Email != "" && !sameGoogleAccount(c.Email, email) {
			return "member"
		}
	}
	if mgrNoHref && memberHasHref {
		return "manager"
	}
	return role
}

func (st *perksCollectState) collectOneSharingStage(ctx context.Context, cli *cdpClient, sessionID string, acc Account) {
	if st.webTier == "" || st.famRole != "manager" {
		return
	}
	_ = navigateAndSettle(ctx, cli, sessionID, "https://one.google.com/settings?hl=en", 1600*time.Millisecond, nil)
	snap, err := inspectDOM(ctx, cli, sessionID)
	if err != nil || isSignInURL(snap.URL) || verifyPageAccount(acc.Email, snap.Email) {
		return
	}
	domSw, _ := evalString(ctx, cli, sessionID, jsInspectOneSettings, false)
	st.oneShared = parseOneFamilySharing(snap.Text, domSw)
}

func (st *perksCollectState) buildPerksMergeFn(now time.Time) func(*AccountPerks) (bool, error) {
	return func(p *AccountPerks) (bool, error) {
		if st.mismatch {
			p.WebStatus = "account_mismatch"
			p.WebError = "独立浏览器当前登录的账号与该条目邮箱不一致"
			return false, nil
		}
		if !st.gotAny && st.needsLogin {
			p.WebStatus = "needs_login"
			p.WebError = "该号独立浏览器尚未登录 Google，请先点「浏览器」完成登录"
			return false, nil
		}
		p.WebTier = observeWebTier(p.WebTier, st.webTier)
		if st.flowCredits != nil {
			p.FlowCredits = st.flowCredits
		}
		if st.flowGrantAt != "" {
			p.FlowNextGrantAt = st.flowGrantAt
		}
		if st.colabDetail != nil {
			applyColabDetailToPerks(p, *st.colabDetail, now)
		}
		if st.apiTotal > 0 {
			p.APICreditTotal = st.apiTotal
		}
		if st.apiBalance != nil {
			p.APICreditBalance = st.apiBalance
		}
		if st.apiMonth != "" {
			p.APICreditClaimedMonth = st.apiMonth
		}
		if st.billSource != "" {
			p.BillingSource = st.billSource
		}
		if st.billState != "" && (!p.BillingManual || p.BillingState == "") {
			p.BillingState = st.billState
		}
		if st.billDate != "" && (!p.BillingManual || p.RenewalDate == "") {
			p.RenewalDate = st.billDate
		}
		if st.inferredReg != "" && p.AccountRegion == "" {
			p.AccountRegion = st.inferredReg
		}
		if st.oneShared != nil {
			p.FamilyOneShared = st.oneShared
		}
		st.applyFamilyResult(p, now)
		p.BillingAuth = st.billingAuth
		p.WebStatus = "ok"
		p.WebError = ""
		return st.gotAny, nil
	}
}

func (st *perksCollectState) applyFamilyResult(p *AccountPerks, now time.Time) {
	if st.famRole == "" {
		return
	}
	prevRole := p.FamilyRole
	p.FamilyRole = st.famRole
	p.FamilyMembers = st.famMembers
	p.FamilyPending = st.famPending
	switch st.famRole {
	case "manager":
		p.FamilyManager = ""
		p.FamilyManagerName = ""
		p.FamilyRoster = st.famRoster
		p.FamilySeats = mergeScrapedFamilySeats(p.FamilySeats, st.famSeats)
		joined, invited := 0, 0
		for _, s := range p.FamilySeats {
			if s.Status == "invited" {
				invited++
			} else {
				joined++
			}
		}
		if 1+joined > p.FamilyMembers {
			p.FamilyMembers = min(6, 1+joined)
		}
		if invited > p.FamilyPending {
			p.FamilyPending = min(6-p.FamilyMembers, invited)
		}
	case "member":
		p.FamilySeats = keepPinnedSeatsOnly(p.FamilySeats)
		p.FamilyRoster = st.famRoster
		if st.famManager != "" {
			p.FamilyManager = st.famManager
			p.FamilyManagerName = st.famManagerName
		} else if st.famManagerName != "" {
			for _, rm := range st.famRoster {
				if rm.Role != "manager" && rm.Email != "" && p.FamilyManager != "" && sameGoogleAccount(rm.Email, p.FamilyManager) {
					p.FamilyManager = ""
					break
				}
			}
			if p.FamilyManagerName != "" && !strings.EqualFold(p.FamilyManagerName, st.famManagerName) {
				p.FamilyManager = ""
			}
			p.FamilyManagerName = st.famManagerName
		}
	case "none":
		p.FamilyManager = ""
		p.FamilyManagerName = ""
		p.FamilyRoster = nil
		p.FamilySeats = keepPinnedSeatsOnly(p.FamilySeats)
		p.FamilyOneShared = nil
		if (prevRole == "member" || prevRole == "manager") && p.FamilyLeftDate == "" {
			p.FamilyLeftDate = now.Format(dateLayout)
		}
	}
}

const (
	perksSyncTimeout       = 75 * time.Second
	headlessCDPDialTimeout = 10 * time.Second
)

// runHeadlessCDPSession 为未打开的独立浏览器拉起临时无头只读会话，供全量权益同步与单号 Colab 快速刷新共用；
// 会话结束后立即优雅退出并清掉 DevToolsActivePort，绝不附着已打开的可见用户浏览器。
func (a *App) runHeadlessCDPSession(
	parentCtx context.Context,
	acc Account,
	st Settings,
	timeout time.Duration,
	runningErr string,
	work func(ctx context.Context, cli *cdpClient, sessionID string) error,
) error {
	if acc.ChromeProfile != "" {
		return errors.New("该账号仍关联日常 Chrome 资料，请先在下方资料卡点「改为自带」后再自动同步")
	}
	chrome, err := findChrome(st.ChromePath)
	if err != nil {
		return err
	}
	dir := filepath.Clean(a.profilePath(acc))
	retireIdleBrowser(dir)
	if chromeRunning(dir) {
		return errors.New(runningErr)
	}

	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	handle := &patrolHandle{cancel: cancel, done: make(chan struct{})}
	if _, loaded := a.patrolJobs.LoadOrStore(dir, handle); loaded {
		cancel()
		return errors.New("这个号正在后台同步中，请稍候")
	}
	defer func() {
		cancel()
		a.patrolJobs.Delete(dir)
		close(handle.done)
	}()

	cmd, err := a.startHeadlessChrome(chrome, dir, acc, st)
	if err != nil {
		return err
	}
	var cli *cdpClient
	defer func() {
		stopHeadlessChrome(cmd, cli, dir)
	}()

	cli, err = waitHeadlessCDP(ctx, dir)
	if err != nil {
		return err
	}
	sessionID, err := attachHeadlessPage(ctx, cli)
	if err != nil {
		return err
	}
	return work(ctx, cli, sessionID)
}

func (a *App) startHeadlessChrome(chrome, dir string, acc Account, st Settings) (*exec.Cmd, error) {
	unlock := a.lockBrowser(acc)
	defer unlock()
	retireIdleBrowser(dir)
	if chromeRunning(dir) {
		return nil, errors.New("这个号的浏览器刚被打开，请稍后再试")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	_ = os.Remove(filepath.Join(dir, "DevToolsActivePort"))

	args := []string{
		"--headless=new",
		"--user-data-dir=" + dir,
		"--remote-debugging-port=0",
		"--window-size=1280,800",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-features=" + chromeQuietFeatures,
		"--disable-session-crashed-bubble",
		"--hide-crash-restore-bubble",
	}
	if p := proxyFor(acc, st); p != "" {
		args = append(args, "--proxy-server="+p)
	}
	args = append(args, "about:blank")

	cmd := exec.Command(chrome, args...)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("启动后台 Chrome 失败：%w", err)
	}
	return cmd, nil
}

func stopHeadlessChrome(cmd *exec.Cmd, cli *cdpClient, dir string) {
	if cli != nil {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = cli.call(closeCtx, "", "Browser.close", nil, nil)
		closeCancel()
		_ = cli.Close()
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		<-exited
	}
	for deadline := time.Now().Add(2 * time.Second); chromeRunning(dir) && time.Now().Before(deadline); {
		time.Sleep(120 * time.Millisecond)
	}
	if !chromeRunning(dir) {
		_ = os.Remove(filepath.Join(dir, "DevToolsActivePort"))
	}
}

func waitHeadlessCDP(ctx context.Context, dir string) (*cdpClient, error) {
	for deadline := time.Now().Add(headlessCDPDialTimeout); time.Now().Before(deadline); {
		if ctx.Err() != nil {
			return nil, errors.New("已为打开浏览器让路，同步已取消")
		}
		dctx, dcancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		c, derr := dialCDPFromDir(dctx, dir)
		dcancel()
		if derr == nil {
			return c, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return nil, errors.New("等待浏览器调试通道就绪超时")
}

func attachHeadlessPage(ctx context.Context, cli *cdpClient) (string, error) {
	var targets struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
		} `json:"targetInfos"`
	}
	if err := cli.call(ctx, "", "Target.getTargets", nil, &targets); err != nil {
		return "", err
	}
	var pageTargetID string
	for _, ti := range targets.TargetInfos {
		if ti.Type == "page" {
			pageTargetID = ti.TargetID
			break
		}
	}
	if pageTargetID == "" {
		var created struct {
			TargetID string `json:"targetId"`
		}
		if err := cli.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &created); err != nil {
			return "", err
		}
		pageTargetID = created.TargetID
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := cli.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": pageTargetID, "flatten": true}, &attached); err != nil {
		return "", err
	}
	return attached.SessionID, nil
}

// syncAccountPerks 执行单个账号的自动权益同步：浏览器关着时拉起无头实例抓完优雅落盘退出。
// 手动打开的浏览器不挂调试通道（Google 登录页会因此拒绝登录），所以开着窗口时不同步。
func (a *App) syncAccountPerks(parentCtx context.Context, acc Account, st Settings) (Account, error) {
	var mergeFn func(*AccountPerks) (bool, error)
	err := a.runHeadlessCDPSession(
		parentCtx, acc, st, perksSyncTimeout,
		"这个号的浏览器正开着，请先关掉该浏览器窗口再同步",
		func(ctx context.Context, cli *cdpClient, sessionID string) error {
			fn, cerr := collectAllPerksOnSession(ctx, cli, sessionID, acc)
			if cerr != nil {
				if ctx.Err() != nil {
					return errors.New("同步已取消或超时")
				}
				return cerr
			}
			mergeFn = fn
			return nil
		},
	)
	if err != nil {
		return acc, err
	}
	saved, err := a.store.UpdatePerks(acc.ID, mergeFn)
	if err != nil {
		return acc, err
	}
	a.reconcileFamilyLinks(saved)
	return saved, nil
}

func cloneRosterForTarget(roster []FamilyRosterMember, targetEmail string) []FamilyRosterMember {
	if len(roster) == 0 {
		return nil
	}
	out := make([]FamilyRosterMember, len(roster))
	for i, r := range roster {
		r.IsSelf = r.Email != "" && targetEmail != "" && sameGoogleAccount(r.Email, targetEmail)
		out[i] = r
	}
	return out
}

// reconcileFamilyLinks 在单个账号同步或修改家庭组信息后，双向关联本库内的主号与同组子号：
//   - 若同步的是主号（manager）：其席位邮箱凡命中本库已有账号，自动把对方标为 member、归属到该主号并共享全组名册；
//   - 若同步的是子号（member）：清理曾被误指认为主号的同组普通成员关系；若真主号在本库则补入主号席位，若同组其它室友在本库也同步全组名册与外部主号信息。
func (a *App) reconcileFamilyLinks(saved Account) {
	if saved.PerksJSON == "" {
		return
	}
	var sp AccountPerks
	if json.Unmarshal([]byte(saved.PerksJSON), &sp) != nil {
		return
	}
	accs, err := a.store.ListAccounts()
	if err != nil {
		return
	}

	switch sp.FamilyRole {
	case "manager":
		// 1. 当前号已确认是家长主号：若其它号曾把当前号误塞进无备注的自动坑位里，自动移除避免循环互挂
		for _, other := range accs {
			if other.ID == saved.ID || other.PerksJSON == "" {
				continue
			}
			var op AccountPerks
			if json.Unmarshal([]byte(other.PerksJSON), &op) != nil {
				continue
			}
			if _, wouldRemove := removeUnpinnedFamilySeat(op.FamilySeats, saved.Email); !wouldRemove {
				continue
			}
			_, _ = a.store.UpdatePerks(other.ID, func(cur *AccountPerks) (bool, error) {
				next, removed := removeUnpinnedFamilySeat(cur.FamilySeats, saved.Email)
				if !removed {
					return false, nil
				}
				cur.FamilySeats = next
				if len(cur.FamilySeats) == 0 && other.PerksAt == 0 && cur.FamilyRole == "manager" {
					cur.FamilyRole = ""
					cur.FamilyMembers = 0
					cur.FamilyPending = 0
				}
				return false, nil
			})
		}

		seatByCanon := map[string]FamilySeat{}
		for _, seat := range sp.FamilySeats {
			if seat.Email != "" {
				seatByCanon[canonicalGmail(seat.Email)] = seat
			}
		}
		if len(seatByCanon) == 0 {
			return
		}
		mgrEmail := strings.ToLower(strings.TrimSpace(saved.Email))
		var mgrSelfName string
		for _, rm := range sp.FamilyRoster {
			if rm.Role == "manager" && rm.Name != "" {
				mgrSelfName = rm.Name
				break
			}
		}
		for _, other := range accs {
			if other.ID == saved.ID {
				continue
			}
			seat, matched := seatByCanon[canonicalGmail(other.Email)]
			if !matched || seat.Status == "invited" {
				continue
			}
			_, _ = a.store.UpdatePerks(other.ID, func(op *AccountPerks) (bool, error) {
				// 既然该号明确出现在真主号的已入组席位里，强制纠偏为该主号名下 member（覆盖旧误判的 manager 状态）
				op.FamilyRole = "member"
				op.FamilyManager = mgrEmail
				if mgrSelfName != "" {
					op.FamilyManagerName = mgrSelfName
				}
				op.FamilySeats = keepPinnedSeatsOnly(op.FamilySeats)
				if len(sp.FamilyRoster) > 0 {
					op.FamilyRoster = cloneRosterForTarget(sp.FamilyRoster, other.Email)
				}
				if sp.FamilyMembers > 0 {
					op.FamilyMembers = sp.FamilyMembers
					op.FamilyPending = sp.FamilyPending
				}
				return false, nil
			})
		}

	case "member":
		// 1. 当前号已确认只是普通成员（绝非管理员）：若本库有其它号曾把当前号误记为 FamilyManager，自动纠正解除
		for _, other := range accs {
			if other.ID == saved.ID || other.PerksJSON == "" {
				continue
			}
			var op AccountPerks
			if json.Unmarshal([]byte(other.PerksJSON), &op) != nil {
				continue
			}
			if op.FamilyManager != "" && sameGoogleAccount(op.FamilyManager, saved.Email) {
				_, _ = a.store.UpdatePerks(other.ID, func(cur *AccountPerks) (bool, error) {
					if sameGoogleAccount(cur.FamilyManager, saved.Email) {
						cur.FamilyManager = sp.FamilyManager
						if sp.FamilyManagerName != "" {
							cur.FamilyManagerName = sp.FamilyManagerName
						}
					}
					return false, nil
				})
			}
		}

		// 2. 若当前号的 FamilyManager 指向了一个已知其实也是 member 的本库室友，同样清理该串号遗留
		if sp.FamilyManager != "" {
			for _, other := range accs {
				if other.ID == saved.ID || !sameGoogleAccount(other.Email, sp.FamilyManager) || other.PerksJSON == "" {
					continue
				}
				var op AccountPerks
				if json.Unmarshal([]byte(other.PerksJSON), &op) == nil && op.FamilyRole == "member" {
					sp.FamilyManager = ""
					_, _ = a.store.UpdatePerks(saved.ID, func(cur *AccountPerks) (bool, error) {
						if sameGoogleAccount(cur.FamilyManager, other.Email) {
							cur.FamilyManager = ""
						}
						return false, nil
					})
				}
				break
			}
		}

		// 3. 若真主号在本库内：自动补入本库主号的 5 席台账
		if sp.FamilyManager != "" {
			for _, mgr := range accs {
				if mgr.ID == saved.ID || !sameGoogleAccount(mgr.Email, sp.FamilyManager) {
					continue
				}
				_, _ = a.store.UpdatePerks(mgr.ID, func(mp *AccountPerks) (bool, error) {
					mp.FamilyRole = "manager"
					mp.FamilyManager = ""
					mp.FamilyManagerName = ""
					updated, changed := upsertSingleFamilySeat(mp.FamilySeats, FamilySeat{
						Email:  strings.ToLower(strings.TrimSpace(saved.Email)),
						Status: "joined",
					})
					if changed {
						mp.FamilySeats = updated
					}
					joined, invited := 0, 0
					for _, s := range mp.FamilySeats {
						if s.Status == "invited" {
							invited++
						} else {
							joined++
						}
					}
					wantMembers := max(mp.FamilyMembers, max(sp.FamilyMembers, 1+joined))
					mp.FamilyMembers = min(6, max(1, wantMembers))
					mp.FamilyPending = min(6-mp.FamilyMembers, max(mp.FamilyPending, invited))
					return false, nil
				})
				break
			}
		}

		// 4. 若全组名册中的同组室友也在本库内：自动把该室友同步为同一家庭组的 member（清理旧误判坑位并共享名册）
		for _, rm := range sp.FamilyRoster {
			if rm.Role != "member" || rm.IsSelf || rm.Email == "" {
				continue
			}
			for _, sib := range accs {
				if sib.ID == saved.ID || !sameGoogleAccount(sib.Email, rm.Email) {
					continue
				}
				_, _ = a.store.UpdatePerks(sib.ID, func(sibP *AccountPerks) (bool, error) {
					sibP.FamilyRole = "member"
					sibP.FamilySeats = keepPinnedSeatsOnly(sibP.FamilySeats)
					sibP.FamilyManager = sp.FamilyManager
					if sp.FamilyManagerName != "" {
						sibP.FamilyManagerName = sp.FamilyManagerName
					}
					if sp.FamilyMembers > 0 {
						sibP.FamilyMembers = sp.FamilyMembers
						sibP.FamilyPending = sp.FamilyPending
					}
					sibP.FamilyRoster = cloneRosterForTarget(sp.FamilyRoster, sib.Email)
					return false, nil
				})
				break
			}
		}

	case "none":
		for _, mgr := range accs {
			if mgr.ID == saved.ID || mgr.PerksJSON == "" {
				continue
			}
			var mp AccountPerks
			if json.Unmarshal([]byte(mgr.PerksJSON), &mp) != nil || mp.FamilyRole != "manager" {
				continue
			}
			if _, wouldRemove := removeUnpinnedFamilySeat(mp.FamilySeats, saved.Email); !wouldRemove {
				continue
			}
			_, _ = a.store.UpdatePerks(mgr.ID, func(cur *AccountPerks) (bool, error) {
				next, removed := removeUnpinnedFamilySeat(cur.FamilySeats, saved.Email)
				if !removed {
					return false, nil
				}
				cur.FamilySeats = next
				joined := 0
				for _, s := range cur.FamilySeats {
					if s.Status != "invited" {
						joined++
					}
				}
				cur.FamilyMembers = min(6, 1+joined)
				return false, nil
			})
		}
	}
}

// healStaleFamilyLinks 启动时自愈旧版因反推串号留在未同步账号（perks_at=0）上的孤立错误坑位，保留一切真实手动记录或双向确认的关联。
func (a *App) healStaleFamilyLinks() {
	accs, err := a.store.ListAccounts()
	if err != nil {
		return
	}
	byCanon := map[string]Account{}
	perksByID := map[int64]AccountPerks{}
	for _, acc := range accs {
		byCanon[canonicalGmail(acc.Email)] = acc
		if acc.PerksJSON != "" {
			var p AccountPerks
			if json.Unmarshal([]byte(acc.PerksJSON), &p) == nil {
				perksByID[acc.ID] = p
			}
		}
	}
	for _, acc := range accs {
		if acc.PerksAt != 0 {
			continue
		}
		p, ok := perksByID[acc.ID]
		if !ok || p.FamilyRole != "manager" || len(p.FamilySeats) == 0 {
			continue
		}
		// 仅检查从未独立同步（perks_at=0）且全无手填备注/到期日的纯自动反推坑位：
		// 若坑位目标账号自身并未把 FamilyManager 指向当前号，说明是旧串号残留，安全剔除。
		var dirtyEmails []string
		for _, seat := range p.FamilySeats {
			if seat.Note != "" || seat.ExpiresAt != "" || seat.Email == "" {
				continue
			}
			child, exists := byCanon[canonicalGmail(seat.Email)]
			if !exists {
				continue
			}
			cp := perksByID[child.ID]
			if cp.FamilyManager == "" || !sameGoogleAccount(cp.FamilyManager, acc.Email) {
				dirtyEmails = append(dirtyEmails, seat.Email)
			}
		}
		if len(dirtyEmails) == 0 {
			continue
		}
		_, _ = a.store.UpdatePerks(acc.ID, func(cur *AccountPerks) (bool, error) {
			next := cur.FamilySeats
			for _, em := range dirtyEmails {
				next, _ = removeUnpinnedFamilySeat(next, em)
			}
			cur.FamilySeats = next
			if len(cur.FamilySeats) == 0 && cur.WebTier == "" && cur.TierOverride == "" && cur.BillingState == "" {
				cur.FamilyRole = ""
				cur.FamilyMembers = 0
				cur.FamilyPending = 0
			}
			return false, nil
		})
	}
}

/* ───────── HTTP 接口 ───────── */

func perksSyncEventDetail(saved Account) string {
	if saved.PerksJSON == "" {
		return "已完成会员权益采集"
	}
	var p AccountPerks
	if err := json.Unmarshal([]byte(saved.PerksJSON), &p); err != nil {
		return "已完成会员权益采集"
	}
	var parts []string
	if tier := strings.TrimSpace(p.TierOverride); tier != "" {
		parts = append(parts, "档位 "+tier)
	} else if tier := strings.TrimSpace(p.WebTier); tier != "" {
		parts = append(parts, "档位 "+tier)
	}
	if p.FlowCredits != nil {
		parts = append(parts, fmt.Sprintf("Flow %d", *p.FlowCredits))
	}
	if p.ColabCU != nil {
		parts = append(parts, fmt.Sprintf("Colab %.0f CU", *p.ColabCU))
	}
	if region := strings.TrimSpace(p.AccountRegion); region != "" {
		parts = append(parts, "地区 "+region)
	}
	if len(parts) == 0 {
		return "已完成会员权益采集"
	}
	return strings.Join(parts, " · ")
}

func (a *App) syncOneAccountPerks(ctx context.Context, acc Account, st Settings) (Account, error) {
	saved, err := a.syncAccountPerks(ctx, acc, st)
	if err != nil {
		a.logEvent(acc.ID, acc.Email, eventPerks, levelWarn, "会员权益同步失败", err.Error())
		return saved, err
	}
	a.logEvent(acc.ID, acc.Email, eventPerks, levelInfo, "会员权益已同步", perksSyncEventDetail(saved))
	return saved, nil
}

func (a *App) refreshOneAccountPerks(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	acc, err := a.store.GetAccount(id)
	if err != nil {
		writeErr(w, err)
		return
	}
	st, err := a.store.GetSettings()
	if err != nil {
		writeErr(w, err)
		return
	}
	saved, err := a.syncOneAccountPerks(r.Context(), acc, st)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.view(saved, today()))
}

func hasBrowserCookies(profileDir string) bool {
	if profileDir == "" {
		return false
	}
	for _, rel := range []string{
		filepath.Join("Default", "Network", "Cookies"),
		filepath.Join("Default", "Cookies"),
	} {
		if fi, err := os.Stat(filepath.Join(profileDir, rel)); err == nil && !fi.IsDir() && fi.Size() > 0 {
			return true
		}
	}
	return false
}

// isPerksCandidate 判断批量「同步权益」时是否应扫描该账号：
// 覆盖所有已初始化独立浏览器会话的账号（含 Free 子号、外部家庭组队员），以及已知会员/家庭组账号。
func (a *App) isPerksCandidate(acc Account) bool {
	if acc.ChromeProfile != "" {
		return false
	}
	if hasBrowserCookies(a.profilePath(acc)) {
		return true
	}
	if acc.PerksJSON != "" {
		var p AccountPerks
		if json.Unmarshal([]byte(acc.PerksJSON), &p) == nil {
			t := strings.ToUpper(p.TierOverride)
			if t == "" {
				t = strings.ToUpper(p.WebTier)
			}
			if t == "PRO" || strings.HasPrefix(t, "ULTRA") || p.BillingState == "auto_renew" ||
				p.FlowCredits != nil || p.ColabCU != nil || p.FamilyRole == "manager" || p.FamilyRole == "member" {
				return true
			}
		}
	}
	if acc.QuotaJSON != "" {
		var q QuotaInfo
		if json.Unmarshal([]byte(acc.QuotaJSON), &q) == nil {
			t := strings.ToUpper(q.Tier)
			if t == "PRO" || strings.HasPrefix(t, "ULTRA") {
				return true
			}
		}
	}
	return false
}

// refreshAllPerks 低并发（上限 2）排队同步所有独立浏览器账号的会员权益与家庭组归属；支持 ?ids=1,2 指定账号。
func (a *App) refreshAllPerks(w http.ResponseWriter, r *http.Request) {
	accs, err := a.store.ListAccounts()
	if err != nil {
		writeErr(w, err)
		return
	}
	st, err := a.store.GetSettings()
	if err != nil {
		writeErr(w, err)
		return
	}
	var only map[int64]bool
	if raw := r.URL.Query().Get("ids"); raw != "" {
		only = map[int64]bool{}
		for _, s := range strings.Split(raw, ",") {
			if id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
				only[id] = true
			}
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()

	sem := make(chan struct{}, 2) // 最多同时运行 2 个后台 Chrome，防止撑爆内存与代理
	var wg sync.WaitGroup
	for _, acc := range accs {
		if only != nil {
			if !only[acc.ID] {
				continue
			}
		} else if !a.isPerksCandidate(acc) {
			continue
		}
		wg.Add(1)
		go func(acc Account) {
			defer notePanic("同步 " + acc.Email + " 的会员权益")
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			if _, err := a.syncOneAccountPerks(ctx, acc, st); err != nil {
				log.Printf("同步 %s 的会员权益失败：%v", acc.Email, err)
			}
		}(acc)
	}
	wg.Wait()
	a.writeViews(w)
}
