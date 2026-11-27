package main

// 后台定时刷新所有已授权号的额度；客户端正在用的号额度见底时弹一次系统通知。

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"strings"
	"sync"
	"time"
)

// refreshQuotas 并发刷新这些账号里已授权的号（并发上限 4，避免短时间内大量请求）。
func (a *App) refreshQuotas(ctx context.Context, accs []Account, st Settings) {
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, acc := range accs {
		if acc.RefreshToken == "" {
			continue
		}
		wg.Add(1)
		go func(acc Account) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if err := a.refreshQuota(ctx, acc, st); err != nil {
				log.Printf("刷新 %s 的额度失败：%v", acc.Email, err)
			}
		}(acc)
	}
	wg.Wait()
}

// autoRefreshLoop 每分钟看一次设置：到了间隔就刷新全部额度，再检查要不要提醒。改了间隔不用重启。
func (a *App) autoRefreshLoop() {
	var last time.Time
	alerted := map[string]bool{}
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for range tick.C {
		st, err := a.store.GetSettings()
		if err != nil || st.AutoRefreshMinutes <= 0 || time.Since(last) < time.Duration(st.AutoRefreshMinutes)*time.Minute {
			continue
		}
		last = time.Now()
		accs, err := a.store.ListAccounts()
		if err != nil {
			log.Printf("定时刷新额度：读取账号失败：%v", err)
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		a.refreshQuotas(ctx, accs, st)
		cancel()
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
	statuses, err := a.clientStatuses()
	if err != nil {
		log.Printf("低额度提醒：读取客户端状态失败：%v", err)
		return alerted
	}
	inUse := map[int64][]string{}
	for _, c := range statuses {
		if c.AccountID != 0 {
			inUse[c.AccountID] = append(inUse[c.AccountID], c.Label)
		}
	}
	if len(inUse) == 0 {
		return next
	}
	accs, err := a.store.ListAccounts()
	if err != nil {
		return alerted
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
