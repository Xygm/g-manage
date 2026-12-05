package main

// 后台定时刷新：默认只刷客户端正在用的号与已到重置时间待回血的号（带随机时间抖动与错峰间隔，避免整点全量齐刷）；
// 客户端正在用的号额度见底时弹一次系统通知。

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
)

const autoRefreshJitterRatio = 0.20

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

func (a *App) refreshQuotasWithPacing(ctx context.Context, accs []Account, st Settings, background bool) {
	authed := make([]Account, 0, len(accs))
	for _, acc := range accs {
		if acc.RefreshToken != "" {
			authed = append(authed, acc)
		}
	}
	if len(authed) == 0 {
		return
	}
	limit := 3
	minGap, maxGap := 120, 400
	if background {
		limit = 2
		minGap, maxGap = 400, 1400
	}
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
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
			}
		}(idx, acc)
	}
	wg.Wait()
}

func (a *App) activeClientAccountSet(accs []Account) map[int64]bool {
	inUse := map[int64]bool{}
	if statuses, err := a.clientStatuses(); err == nil {
		for _, c := range statuses {
			if c.AccountID != 0 {
				inUse[c.AccountID] = true
			}
		}
	}
	ideSlugs, wslSlugs := a.activeSandboxSlugs()
	if len(ideSlugs) > 0 || len(wslSlugs) > 0 {
		for _, acc := range accs {
			slug := profileDirName(acc.Email)
			if ideSlugs[slug] || wslSlugs[slug] {
				inUse[acc.ID] = true
			}
		}
	}
	return inUse
}

// autoRefreshLoop 后台低噪轮询：仅刷新在用号与到点回血号，且每轮间隔带 ±20% 随机抖动。改了间隔不用重启。
func (a *App) autoRefreshLoop() {
	defer notePanic("定时刷新额度")
	last := time.Now()
	var prevMinutes int
	var nextWait time.Duration
	startupChecked := false
	startupWait := randomDelay(25_000, 55_000)
	startedAt := last

	alerted := map[string]bool{}
	tick := time.NewTicker(15 * time.Second)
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

		accs, err := a.store.ListAccounts()
		if err != nil {
			log.Printf("定时刷新额度：读取账号失败：%v", err)
			continue
		}
		inUse := a.activeClientAccountSet(accs)
		cands := autoRefreshCandidates(accs, inUse, now)
		if isStartupDue {
			startupChecked = true
			stale := cands[:0]
			for _, acc := range cands {
				if acc.QuotaAt == 0 || now.Sub(time.Unix(acc.QuotaAt, 0)) >= base {
					stale = append(stale, acc)
				}
			}
			cands = stale
			if len(cands) == 0 {
				alerted = a.alertLowQuota(st, alerted)
				continue
			}
		}

		last = time.Now()
		nextWait = jitterDuration(base, autoRefreshJitterRatio)
		if len(cands) > 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			a.refreshQuotasWithPacing(ctx, cands, st, true)
			cancel()
		}
		alerted = a.alertLowQuota(st, alerted)
	}
}

var poolNames = map[string]string{poolGemini: "Gemini", poolClaude: "Claude / GPT"}

// alertLowQuota 对客户端正在用、某个额度池剩余低于门槛的号弹系统通知。同一个号的同一个池只提醒一次，
// 额度回到门槛以上或不再被使用后才会再次提醒。返回这一轮仍处于「已提醒」状态的键。
func (a *App) alertLowQuota(st Settings, alerted map[string]bool) map[string]bool {
	next := map[string]bool{}
	if st.LowQuotaAlert <= 0 {
		return next
	}
	accs, err := a.store.ListAccounts()
	if err != nil {
		return alerted
	}
	inUse := map[int64][]string{}
	if statuses, err := a.clientStatuses(); err == nil {
		for _, c := range statuses {
			if c.AccountID != 0 {
				inUse[c.AccountID] = append(inUse[c.AccountID], c.Label)
			}
		}
	}
	ideSlugs, wslSlugs := a.activeSandboxSlugs()
	for _, acc := range accs {
		slug := profileDirName(acc.Email)
		if ideSlugs[slug] {
			inUse[acc.ID] = append(inUse[acc.ID], "沙盒 IDE")
		}
		if wslSlugs[slug] {
			inUse[acc.ID] = append(inUse[acc.ID], "沙盒 WSL")
		}
	}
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
			uiNotify("额度快用完了", fmt.Sprintf("%s 的 %s 额度只剩 %d%%（%s 正在用），可以切下个号了",
				acc.Email, poolNames[pool], int(math.Round(rem*100)), strings.Join(clients, "、")))
		}
	}
	return next
}
