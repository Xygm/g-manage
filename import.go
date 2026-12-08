package main

// 批量导入（整行「邮箱----密码----辅助邮箱----2FA----Refresh Token」解析后的结果）与备份恢复共用的合并规则：
// 新号直接建；已有的号只补空着的字段，绝不覆盖已有值。

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// fillBlanks 把 b 里有值、cur 里空着的字段补到 cur 上，返回是否补了任何字段。
// 资料目录、个人资料文件夹不补：路径跟机器走，已有的号用的是本机的资料。
func fillBlanks(cur *Account, b Account) bool {
	changed := false
	fill := func(dst *string, v string) {
		if *dst == "" && v != "" {
			*dst = v
			changed = true
		}
	}
	fill(&cur.Note, b.Note)
	fill(&cur.PwdChangedDate, b.PwdChangedDate)
	fill(&cur.Proxy, b.Proxy)
	fill(&cur.RefreshToken, b.RefreshToken)
	fill(&cur.ColabRefreshToken, b.ColabRefreshToken)
	fill(&cur.Password, b.Password)
	fill(&cur.TotpSecret, b.TotpSecret)
	fill(&cur.PendingPassword, b.PendingPassword)
	fill(&cur.PreviousPassword, b.PreviousPassword)
	fill(&cur.DeviceProfile, b.DeviceProfile)
	if cur.QuotaJSON == "" && b.QuotaJSON != "" {
		cur.QuotaJSON = b.QuotaJSON
		cur.QuotaAt = b.QuotaAt
		changed = true
	}
	if cur.PerksJSON == "" && b.PerksJSON != "" {
		cur.PerksJSON = b.PerksJSON
		if cur.PerksAt == 0 && b.PerksAt > 0 {
			cur.PerksAt = b.PerksAt
		}
		changed = true
	}
	if len(cur.Tags) == 0 && len(b.Tags) > 0 {
		cur.Tags = b.Tags
		changed = true
	}
	return changed
}

const (
	importCreated   = "created"
	importUpdated   = "updated"
	importUnchanged = "unchanged"
)

// upsertImported 按邮箱合并一个已规范化的账号，返回 importCreated / importUpdated / importUnchanged、账号 ID，
// 以及这次是否把 acc 里的 Refresh Token 存了进去（已有的号原本就有 Token 时不覆盖，也就不用验证）。
func (a *App) upsertImported(acc Account) (status string, id int64, tokenSet bool, err error) {
	cur, err := a.store.FindByEmail(acc.Email)
	if errors.Is(err, ErrNotFound) {
		if err := a.store.CreateAccount(&acc); err != nil {
			return "", 0, false, err
		}
		return importCreated, acc.ID, acc.RefreshToken != "", nil
	}
	if err != nil {
		return "", 0, false, err
	}
	tokenSet = cur.RefreshToken == "" && acc.RefreshToken != ""
	if !fillBlanks(&cur, acc) {
		return importUnchanged, cur.ID, false, nil
	}
	return importUpdated, cur.ID, tokenSet, a.store.UpdateImported(cur)
}

type importItem struct {
	Email        string `json:"email"`
	Password     string `json:"password"`
	TotpSecret   string `json:"totp_secret"`
	RefreshToken string `json:"refresh_token"`
	Note         string `json:"note"`
}

type importResult struct {
	Email  string `json:"email"`
	Status string `json:"status"` // created / updated / unchanged / error / skipped（只有 Token、换不出邮箱，没导入）
	Error  string `json:"error,omitempty"`
	// Token 只在这一行带了 Refresh Token 时有值：ok = 能用；bad = 不能用（原因在 TokenError）。
	Token      string `json:"token,omitempty"`
	TokenError string `json:"token_error,omitempty"`
}

// importAccounts 批量导入。没写邮箱、只带 Refresh Token 的行先用 Token 查出邮箱，查不出的跳过不导入；
// 带了 Token 的行会顺手验证它是不是这个号的、能不能查到额度。
func (a *App) importAccounts(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Items []importItem `json:"items"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if len(req.Items) == 0 {
		writeErr(w, errors.New("没有要导入的账号"))
		return
	}
	st, err := a.store.GetSettings()
	if err != nil {
		writeErr(w, err)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	results := make([]importResult, len(req.Items))
	a.resolveTokenEmails(ctx, req.Items, results, st)

	type tokenCheck struct {
		idx int
		id  int64
	}
	var checks []tokenCheck
	for i, it := range req.Items {
		res := &results[i]
		if res.Status == "skipped" {
			continue
		}
		acc := Account{
			Email: it.Email, Note: it.Note, Password: it.Password, TotpSecret: it.TotpSecret, RefreshToken: it.RefreshToken,
			LoginDate: today(), RiskDays: st.DefaultRiskDays,
		}
		res.Email = it.Email
		if err := acc.normalize(); err != nil {
			res.Status, res.Error = "error", err.Error()
			continue
		}
		res.Email = acc.Email
		status, id, tokenSet, err := a.upsertImported(acc)
		if err != nil {
			res.Status, res.Error = "error", err.Error()
			continue
		}
		res.Status = status
		if tokenSet {
			checks = append(checks, tokenCheck{i, id})
		}
	}

	sem := make(chan struct{}, 4) // 与刷新额度同样的并发上限
	var wg sync.WaitGroup
	for _, c := range checks {
		wg.Add(1)
		go func(c tokenCheck) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			res := &results[c.idx]
			if err := a.checkImportedToken(ctx, c.id, st); err != nil {
				res.Token, res.TokenError = "bad", err.Error()
			} else {
				res.Token = "ok"
			}
		}(c)
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// resolveTokenEmails 给没写邮箱、只带 Refresh Token 的行用 Token 查出邮箱（走默认代理），查不出的标成 skipped。
func (a *App) resolveTokenEmails(ctx context.Context, items []importItem, results []importResult, st Settings) {
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i := range items {
		if items[i].Email != "" || items[i].RefreshToken == "" {
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			email, err := tokenEmail(ctx, items[i].RefreshToken, st.DefaultProxy)
			if err != nil {
				rt := items[i].RefreshToken
				results[i] = importResult{Email: "Token " + rt[:min(len(rt), 10)] + "…", Status: "skipped", Error: err.Error()}
				return
			}
			items[i].Email = email
		}(i)
	}
	wg.Wait()
}

// tokenEmail 用 Refresh Token 换 access token，再读出它属于哪个邮箱。
func tokenEmail(ctx context.Context, refreshToken, proxy string) (string, error) {
	g, err := newGoogleClient(proxy)
	if err != nil {
		return "", err
	}
	tok, _, err := g.refreshAccess(ctx, refreshToken)
	if err != nil {
		if errors.Is(err, ErrTokenRevoked) {
			return "", errors.New("Token 已失效")
		}
		var ge *googleError
		if errors.As(err, &ge) && (strings.Contains(ge.body, "unauthorized_client") || strings.Contains(ge.body, "invalid_client")) {
			return "", errors.New("Token 不是 Antigravity 签发的")
		}
		return "", fmt.Errorf("验证 Token 失败：%w", err)
	}
	email, err := g.userEmail(ctx, tok.AccessToken)
	if err != nil {
		return "", fmt.Errorf("读取 Token 所属账号失败：%w", err)
	}
	return email, nil
}

// checkImportedToken 确认导入的 Refresh Token 属于这个邮箱（不是就清掉，免得切号切成别的号），再查一次额度。
func (a *App) checkImportedToken(ctx context.Context, id int64, st Settings) error {
	acc, err := a.store.GetAccount(id)
	if err != nil {
		return err
	}
	email, err := tokenEmail(ctx, acc.RefreshToken, proxyFor(acc, st))
	if err != nil {
		return fmt.Errorf("%v，需要在本程序里重新授权", err)
	}
	if !sameGoogleAccount(email, acc.Email) {
		if err := a.store.SetRefreshToken(acc.ID, ""); err != nil {
			return err
		}
		return fmt.Errorf("Token 属于 %s，不是这个号，已丢弃", email)
	}
	return a.refreshQuota(ctx, acc, st)
}
