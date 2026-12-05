package main

// 后台定时刷新：默认只刷客户端正在用的号与已到重置时间待回血的号（带随机时间抖动与错峰间隔，避免整点全量齐刷）；
// 客户端正在用的号额度见底时触发低额度通知与事件告警，开启自动接力时对 CLI / WSL 执行无感切号。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
)

const (
	autoRefreshJitterRatio   = 0.20
	autoRefreshTickInterval  = 15 * time.Second
	autoRefreshStartupMinMs  = 25_000
	autoRefreshStartupMaxMs  = 55_000
	autoRefreshTimeout       = 3 * time.Minute
	autoRelayTimeout         = 90 * time.Second
	manualRefreshConcurrency = 3
	bgRefreshConcurrency     = 2
	manualRefreshMinGapMs    = 120
	manualRefreshMaxGapMs    = 400
	bgRefreshMinGapMs        = 400
	bgRefreshMaxGapMs        = 1400

	validationRequiredMarker = "VALIDATION_REQUIRED"
	alertKindValidation      = "validation"
	alertKindRevoked         = "revoked"
	alertKindDisabled        = "disabled"

	relayKeySwitchedPrefix = "relay_switched"
	relayKeyEmptyPrefix    = "relay_empty"
	relayKeyFailedPrefix   = "relay_failed"
)

var (
	relayClientStatusesFn = func(a *App) ([]clientStatus, error) { return a.clientStatuses() }
	relaySwitchToFn       = func(a *App, ctx context.Context, acc Account, t clientTarget) (switchResult, error) {
		return a.performSwitch(ctx, acc, t)
	}
	notifyFn = uiNotify
)

// jitterDuration 在基准时长上下按比例做随机抖动（如 ±20%），打散固定整点轮询特征。
func jitterDuration(base time.Duration, ratio float64) time.Duration {
	if base <= 0 || ratio <= 0 {
		return base
	}
	factor := 1 + (rand.Float64()*2-1)*ratio
	return time.Duration(math.Round(float64(base) * factor))
}

func randomDelay(minMs, maxMs int) time.Duration {
	if maxMs <= minMs {
		return time.Duration(minMs) * time.Millisecond
	}
	return time.Duration(minMs+rand.IntN(maxMs-minMs+1)) * time.Millisecond
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// needsBackgroundQuotaRefresh 判断一个账号是否需要参与后台自动刷新：
//   - 客户端正在用的号：额度实时消耗中，必须刷；
//   - 从未查过额度的新授权号：查一次建档后静止；
//   - 曾消耗过额度、且任一窗口已到官方 reset_time（且重置后还没刷过）的闲置号：刷一次让它回满备用；
//   - 其余闲置满额号、未到重置时间的号、已停用或上次查询报错（如 401 / 地区受限 / 需验证）的号：一律跳过。
func needsBackgroundQuotaRefresh(acc Account, inUse map[int64]bool, now time.Time) bool {
	if acc.RefreshToken == "" || acc.ServiceDisabled {
		return false
	}
	if inUse[acc.ID] {
		return true
	}
	if acc.QuotaError != "" {
		return false
	}
	if acc.QuotaJSON == "" {
		return true
	}
	var q QuotaInfo
	if json.Unmarshal([]byte(acc.QuotaJSON), &q) != nil {
		return false
	}
	for _, g := range q.Groups {
		for _, b := range g.Buckets {
			if b.RemainingFraction >= 1 || b.ResetTime == "" {
				continue
			}
			if rt, err := time.Parse(time.RFC3339, b.ResetTime); err == nil && !now.Before(rt) && acc.QuotaAt < rt.Unix() {
				return true
			}
		}
	}
	return false
}

func autoRefreshCandidates(accs []Account, inUse map[int64]bool, now time.Time) []Account {
	out := make([]Account, 0, len(inUse)+2)
	for _, acc := range accs {
		if needsBackgroundQuotaRefresh(acc, inUse, now) {
			out = append(out, acc)
		}
	}
	return out
}

// refreshQuotas 并发刷新这些账号里已授权的号（供手动点「刷新额度」调用）。
func (a *App) refreshQuotas(ctx context.Context, accs []Account, st Settings) {
	a.refreshQuotasWithPacing(ctx, accs, st, false)
}

func (a *App) refreshQuotasWithPacing(ctx context.Context, accs []Account, st Settings, background bool) map[int64]error {
	authed := make([]Account, 0, len(accs))
	for _, acc := range accs {
		if acc.RefreshToken != "" {
			authed = append(authed, acc)
		}
	}
	if len(authed) == 0 {
		return nil
	}
	limit, minGap, maxGap := manualRefreshConcurrency, manualRefreshMinGapMs, manualRefreshMaxGapMs
	if background {
		limit, minGap, maxGap = bgRefreshConcurrency, bgRefreshMinGapMs, bgRefreshMaxGapMs
	}
	sem := make(chan struct{}, limit)
	var (
		wg    sync.WaitGroup
		errMu sync.Mutex
		errs  = make(map[int64]error)
	)
	for idx, acc := range authed {
		wg.Add(1)
		go func(idx int, acc Account) {
			defer notePanic("刷新 " + acc.Email + " 的额度")
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			if idx > 0 && len(authed) > 1 {
				if !sleepWithContext(ctx, randomDelay(minGap, maxGap)) {
					return
				}
			}
			if err := a.refreshQuota(ctx, acc, st); err != nil {
				log.Printf("刷新 %s 的额度失败：%v", acc.Email, err)
				errMu.Lock()
				errs[acc.ID] = err
				errMu.Unlock()
			}
		}(idx, acc)
	}
	wg.Wait()
	return errs
}

func (a *App) activeClientAccountSet(accs []Account) map[int64]bool {
	inUse := map[int64]bool{}
	if statuses, err := relayClientStatusesFn(a); err == nil {
		for _, c := range statuses {
			if c.AccountID != 0 {
				inUse[c.AccountID] = true
			}
		}
	} else {
		log.Printf("定时刷新额度：探测客户端在用账号失败：%v", err)
	}
	ideSlugs, wslSlugs := a.activeSandboxSlugs()
	slotByID, slotByEmail := a.activeSandboxSlotState()
	if len(ideSlugs) > 0 || len(wslSlugs) > 0 || len(slotByID) > 0 || len(slotByEmail) > 0 {
		for _, acc := range accs {
			slug := profileDirName(acc.Email)
			emailKey := strings.ToLower(strings.TrimSpace(acc.Email))
			if ideSlugs[slug] || wslSlugs[slug] || len(slotByID[acc.ID]) > 0 || len(slotByEmail[emailKey]) > 0 {
				inUse[acc.ID] = true
			}
		}
	}
	return inUse
}

type autoRefreshState struct {
	alerted      map[string]bool
	relayAlerted map[string]bool
	errAlerted   map[string]bool
}

func (a *App) runAutoRefreshCycle(st Settings, base time.Duration, now time.Time, isStartupDue bool, state *autoRefreshState) bool {
	accs, err := a.store.ListAccounts()
	if err != nil {
		log.Printf("定时刷新额度：读取账号失败：%v", err)
		return false
	}
	inUse := a.activeClientAccountSet(accs)
	cands := autoRefreshCandidates(accs, inUse, now)
	if isStartupDue {
		stale := cands[:0]
		for _, acc := range cands {
			if acc.QuotaAt == 0 || now.Sub(time.Unix(acc.QuotaAt, 0)) >= base {
				stale = append(stale, acc)
			}
		}
		cands = stale
		if len(cands) == 0 {
			a.postRefreshChecks(st, accs, state)
			return false
		}
	}
	if len(cands) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), autoRefreshTimeout)
		refreshErrs := a.refreshQuotasWithPacing(ctx, cands, st, true)
		cancel()
		if freshAccs, lerr := a.store.ListAccounts(); lerr == nil {
			accs = freshAccs
		} else {
			log.Printf("定时刷新额度：重读账号列表失败：%v", lerr)
		}
		state.errAlerted = a.recordBackgroundRefreshAlerts(accs, refreshErrs, state.errAlerted)
	}
	a.postRefreshChecks(st, accs, state)
	return true
}

func (a *App) postRefreshChecks(st Settings, accs []Account, state *autoRefreshState) {
	relayCtx, cancel := context.WithTimeout(context.Background(), autoRelayTimeout)
	state.relayAlerted = a.autoRelayLowQuotaCLI(relayCtx, st, accs, state.relayAlerted)
	cancel()
	state.alerted = a.alertLowQuota(st, state.alerted)
}

// autoRefreshLoop 后台低噪轮询：仅刷新在用号与到点回血号，且每轮间隔带 ±20% 随机抖动。改了间隔不用重启。
func (a *App) autoRefreshLoop() {
	defer notePanic("定时刷新额度")
	last := time.Now()
	var prevMinutes int
	var nextWait time.Duration
	startupChecked := false
	startupWait := randomDelay(autoRefreshStartupMinMs, autoRefreshStartupMaxMs)
	startedAt := last

	state := &autoRefreshState{
		alerted:      map[string]bool{},
		relayAlerted: map[string]bool{},
		errAlerted:   map[string]bool{},
	}
	tick := time.NewTicker(autoRefreshTickInterval)
	defer tick.Stop()
	for now := range tick.C {
		st, err := a.store.GetSettings()
		if err != nil || st.AutoRefreshMinutes <= 0 {
			prevMinutes = 0
			continue
		}
		base := time.Duration(st.AutoRefreshMinutes) * time.Minute
		if st.AutoRefreshMinutes != prevMinutes {
			prevMinutes = st.AutoRefreshMinutes
			nextWait = jitterDuration(base, autoRefreshJitterRatio)
		}
		// 启动后稍等几十秒做一次按需检查：仅挑距离上次刷新已满间隔的在用号/到点回血号，避免重启即扫全库。
		isStartupDue := !startupChecked && now.Sub(startedAt) >= startupWait
		if !isStartupDue && now.Sub(last) < nextWait {
			continue
		}
		if isStartupDue {
			startupChecked = true
		}
		if a.runAutoRefreshCycle(st, base, now, isStartupDue, state) {
			last = time.Now()
			nextWait = jitterDuration(base, autoRefreshJitterRatio)
		}
	}
}

type backgroundAlertSpec struct {
	tag   string
	level string
	title string
}

func classifyRefreshAlert(err error) (backgroundAlertSpec, bool) {
	if err == nil {
		return backgroundAlertSpec{}, false
	}
	if errors.Is(err, ErrTokenRevoked) {
		return backgroundAlertSpec{tag: alertKindRevoked, level: levelDanger, title: "账号授权已失效"}, true
	}
	if strings.Contains(err.Error(), validationRequiredMarker) {
		return backgroundAlertSpec{tag: alertKindValidation, level: levelWarn, title: "账号需要安全验证"}, true
	}
	if _, disabled := serviceDisabledFromError(err); disabled {
		return backgroundAlertSpec{tag: alertKindDisabled, level: levelDanger, title: "检测到服务停用"}, true
	}
	return backgroundAlertSpec{}, false
}

func isPersistedAlertActive(acc Account, tag string) bool {
	switch tag {
	case alertKindRevoked:
		return acc.QuotaError != "" && strings.Contains(acc.QuotaError, ErrTokenRevoked.Error())
	case alertKindValidation:
		return strings.Contains(acc.QuotaError, validationRequiredMarker)
	case alertKindDisabled:
		return acc.ServiceDisabled
	default:
		return false
	}
}

// recordBackgroundRefreshAlerts 对后台刷新首次出现的授权失效、安全验证或停用错误写入事件告警并按账号去重。
func (a *App) recordBackgroundRefreshAlerts(accs []Account, refreshErrs map[int64]error, alerted map[string]bool) map[string]bool {
	next := map[string]bool{}
	for _, acc := range accs {
		if err := refreshErrs[acc.ID]; err != nil {
			if spec, ok := classifyRefreshAlert(err); ok {
				key := fmt.Sprintf("%d|%s", acc.ID, spec.tag)
				next[key] = true
				if !alerted[key] {
					a.logEvent(acc.ID, acc.Email, eventAlert, spec.level, spec.title, err.Error())
				}
			}
		}
		for _, tag := range []string{alertKindRevoked, alertKindValidation, alertKindDisabled} {
			key := fmt.Sprintf("%d|%s", acc.ID, tag)
			if alerted[key] && !next[key] && isPersistedAlertActive(acc, tag) {
				next[key] = true
			}
		}
	}
	return next
}

var poolNames = map[string]string{poolGemini: "Gemini", poolClaude: "Claude / GPT"}

func (a *App) activeClientLabels(accs []Account) map[int64][]string {
	inUse := map[int64][]string{}
	if statuses, err := relayClientStatusesFn(a); err == nil {
		for _, c := range statuses {
			if c.AccountID != 0 {
				inUse[c.AccountID] = append(inUse[c.AccountID], c.Label)
			}
		}
	} else {
		log.Printf("低额度提醒：探测客户端在用账号失败：%v", err)
	}
	ideSlugs, wslSlugs := a.activeSandboxSlugs()
	slotByID, slotByEmail := a.activeSandboxSlotState()
	for _, acc := range accs {
		slug := profileDirName(acc.Email)
		if ideSlugs[slug] {
			inUse[acc.ID] = append(inUse[acc.ID], "沙盒 IDE")
		}
		slots := slotByID[acc.ID]
		if len(slots) == 0 {
			slots = slotByEmail[strings.ToLower(strings.TrimSpace(acc.Email))]
		}
		for _, slotName := range slots {
			inUse[acc.ID] = append(inUse[acc.ID], slotName)
		}
		if wslSlugs[slug] {
			inUse[acc.ID] = append(inUse[acc.ID], "沙盒 WSL")
		}
	}
	return inUse
}

// alertLowQuota 对客户端正在用、某个额度池剩余低于门槛的号弹系统通知并写入告警事件。
// 同一个号的同一个池只提醒一次，额度回到门槛以上或不再被使用后才会再次提醒。
func (a *App) alertLowQuota(st Settings, alerted map[string]bool) map[string]bool {
	next := map[string]bool{}
	if st.LowQuotaAlert <= 0 {
		return next
	}
	accs, err := a.store.ListAccounts()
	if err != nil {
		log.Printf("低额度提醒：读取账号失败：%v", err)
		return alerted
	}
	inUse := a.activeClientLabels(accs)
	if len(inUse) == 0 {
		return next
	}
	limit := float64(st.LowQuotaAlert) / 100
	for _, acc := range accs {
		clients := inUse[acc.ID]
		var q QuotaInfo
		if len(clients) == 0 || acc.QuotaJSON == "" || json.Unmarshal([]byte(acc.QuotaJSON), &q) != nil {
			continue
		}
		for _, pool := range []string{poolGemini, poolClaude} {
			rem := poolRemaining(q, pool)
			if rem < 0 || rem >= limit {
				continue
			}
			key := fmt.Sprintf("%d|%s", acc.ID, pool)
			next[key] = true
			if alerted[key] {
				continue
			}
			msg := fmt.Sprintf("%s 的 %s 额度只剩 %d%%（%s 正在用），可以切下个号了",
				acc.Email, poolNames[pool], int(math.Round(rem*100)), strings.Join(clients, "、"))
			notifyFn("额度快用完了", msg)
			a.logEvent(acc.ID, acc.Email, eventAlert, levelWarn, "账号额度低于阈值", msg)
		}
	}
	return next
}

/* ---------- CLI / WSL 低额度自动无感接力 ---------- */

func isRelayTarget(t clientTarget) bool {
	return t == targetCLI || t == targetWSL
}

func effectiveNextPool(st Settings) string {
	if st.NextPool == "" {
		return poolAny
	}
	return st.NextPool
}

func relaySettings(st Settings) Settings {
	r := st
	r.NextPool = effectiveNextPool(st)
	if r.NextThreshold < st.LowQuotaAlert {
		r.NextThreshold = st.LowQuotaAlert
	}
	return r
}

func lowQuotaPoolForRelay(q QuotaInfo, st Settings) (pool string, rem float64, low bool) {
	limit := float64(st.LowQuotaAlert) / 100
	targetPool := effectiveNextPool(st)
	if targetPool != poolAny {
		v := poolRemaining(q, targetPool)
		if v >= 0 && v < limit {
			return targetPool, v, true
		}
		return "", 0, false
	}
	for _, p := range []string{poolGemini, poolClaude} {
		v := poolRemaining(q, p)
		if v >= 0 && v < limit && (!low || v < rem) {
			pool, rem, low = p, v, true
		}
	}
	return pool, rem, low
}

func accountPoolPercent(acc Account, pool string) int {
	if acc.QuotaJSON == "" {
		return -1
	}
	var q QuotaInfo
	if json.Unmarshal([]byte(acc.QuotaJSON), &q) != nil {
		return -1
	}
	rem := poolRemaining(q, pool)
	if rem < 0 {
		return -1
	}
	return int(math.Round(rem * 100))
}

func (a *App) relayTargetOne(ctx context.Context, status clientStatus, curAcc Account, st Settings, accs []Account, alerted, next map[string]bool) {
	if curAcc.QuotaJSON == "" {
		return
	}
	var q QuotaInfo
	if err := json.Unmarshal([]byte(curAcc.QuotaJSON), &q); err != nil {
		log.Printf("低额度自动接力：解析 %s 的额度快照失败：%v", curAcc.Email, err)
		return
	}
	lowPool, curRem, low := lowQuotaPoolForRelay(q, st)
	if !low {
		return
	}
	switchKey := fmt.Sprintf("%s|%s|%d", relayKeySwitchedPrefix, status.Target, curAcc.ID)
	if alerted[switchKey] {
		next[switchKey] = true
		return
	}
	curPct := int(math.Round(curRem * 100))
	cand, ok := pickNextAccount(accs, relaySettings(st), today(), curAcc.ID)
	if !ok {
		emptyKey := fmt.Sprintf("%s|%s|%d", relayKeyEmptyPrefix, status.Target, curAcc.ID)
		next[emptyKey] = true
		if !alerted[emptyKey] {
			title := fmt.Sprintf("%s 低额度且无可用接力账号", status.Target.label())
			detail := fmt.Sprintf("%s 当前账号 %s（%s 剩余 %d%%）低于 %d%%，但没有可用的接力候选账号",
				status.Target.label(), curAcc.Email, poolNames[lowPool], curPct, st.LowQuotaAlert)
			a.logEvent(curAcc.ID, curAcc.Email, eventAlert, levelWarn, title, detail)
		}
		return
	}
	res, err := relaySwitchToFn(a, ctx, cand, status.Target)
	if err != nil {
		safeErr := sanitizeEventDetail(err.Error())
		log.Printf("低额度自动接力失败（target=%s, from=%s, to=%s）：%s", status.Target, curAcc.Email, cand.Email, safeErr)
		if !errors.Is(err, errSwitchBusy) {
			failKey := fmt.Sprintf("%s|%s|%d", relayKeyFailedPrefix, status.Target, curAcc.ID)
			next[failKey] = true
			if !alerted[failKey] {
				a.logEvent(curAcc.ID, curAcc.Email, eventAlert, levelWarn,
					fmt.Sprintf("%s 自动接力失败", status.Target.label()),
					fmt.Sprintf("%s -> %s 切换失败：%s", curAcc.Email, cand.Email, safeErr))
			}
		}
		return
	}
	next[switchKey] = true
	candPct := accountPoolPercent(cand, lowPool)
	detail := fmt.Sprintf("%s -> %s（%s 剩余 %d%% -> %d%%）", curAcc.Email, cand.Email, poolNames[lowPool], curPct, candPct)
	if candPct < 0 {
		detail = fmt.Sprintf("%s -> %s（%s 剩余 %d%%）", curAcc.Email, cand.Email, poolNames[lowPool], curPct)
	}
	if res.Warning != "" {
		detail += "；" + res.Warning
	}
	title := fmt.Sprintf("%s 低额度自动接力", status.Target.label())
	a.logEvent(cand.ID, cand.Email, eventSwitch, levelOK, title, detail)
	notifyFn(title, detail)
}

// autoRelayLowQuotaCLI 在开启 AutoSwitchCLI 且 LowQuotaAlert > 0 时，仅对活跃的 CLI / WSL 目标执行低额度自动无感接力。
// 绝不干扰桌面 GUI 编辑器（IDE / 经典款）；返回本轮仍有效的接力去重键集合以防重复切号或告警刷屏。
func (a *App) autoRelayLowQuotaCLI(ctx context.Context, st Settings, accs []Account, alerted map[string]bool) map[string]bool {
	next := map[string]bool{}
	if !st.AutoSwitchCLI || st.LowQuotaAlert <= 0 {
		return next
	}
	statuses, err := relayClientStatusesFn(a)
	if err != nil {
		log.Printf("低额度自动接力：读取客户端状态失败：%v", err)
		return alerted
	}
	byID := make(map[int64]Account, len(accs))
	for _, acc := range accs {
		byID[acc.ID] = acc
	}
	handled := map[clientTarget]bool{}
	for _, status := range statuses {
		if !isRelayTarget(status.Target) || status.AccountID == 0 || handled[status.Target] {
			continue
		}
		curAcc, ok := byID[status.AccountID]
		if !ok {
			continue
		}
		handled[status.Target] = true
		a.relayTargetOne(ctx, status, curAcc, st, accs, alerted, next)
	}
	return next
}
