package main

// 读取 Gmail 未读邮件：借用这个号自带浏览器里的登录状态，在后台无头 Chrome 里取 Gmail 的未读邮件订阅（Atom），
// 不需要另外授权。只能拿到最近约 20 封未读的发件人、标题、摘要和时间，看全文要在这个号的浏览器里打开。

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
)

const gmailFeedURL = "https://mail.google.com/mail/u/0/feed/atom"

const (
	mailOK         = "ok"
	mailNeedsLogin = "needs_login" // 这个号的浏览器还没登录 Gmail，或登录已失效
)

type MailItem struct {
	From      string `json:"from"`
	FromEmail string `json:"from_email"`
	Subject   string `json:"subject"`
	Snippet   string `json:"snippet"`
	Link      string `json:"link"`
	At        int64  `json:"at"`                 // 收到时间（Unix 秒）
	Security  bool   `json:"security,omitempty"` // Google 发来的账号安全提醒
	Code      string `json:"code,omitempty"`     // 从标题 / 摘要里认出的验证码
}

type MailInfo struct {
	Status string     `json:"status"`
	Unread int        `json:"unread"` // Gmail 报的未读总数（可能多于 Items）
	Items  []MailItem `json:"items"`
}

type atomFeed struct {
	Title     string `xml:"title"`
	FullCount int    `xml:"fullcount"`
	Entries   []struct {
		Title   string `xml:"title"`
		Summary string `xml:"summary"`
		Link    struct {
			Href string `xml:"href,attr"`
		} `xml:"link"`
		Issued string `xml:"issued"`
		Author struct {
			Name  string `xml:"name"`
			Email string `xml:"email"`
		} `xml:"author"`
	} `xml:"entry"`
}

var (
	reFeedEmail = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	// 安全提醒：Google 账号相关域名发来、标题里有登录 / 密码 / 安全 / 停用等字样。
	reSecuritySubject = regexp.MustCompile(`(?i)security|sign-?in|password|recovery|suspend|disabled|2-step|verify|安全|登录|密码|恢复|停用|已停用|两步验证|验证`)
	// 验证码：标题或摘要里先要有「验证码 / code」这类字样，再取第一个 4–8 位数字（可带 G- 前缀）。
	reCodeHint = regexp.MustCompile(`(?i)code|otp|pin|验证码|代码|校验码|確認碼|驗證碼`)
	reCode     = regexp.MustCompile(`(?:^|[^\d])(?:G-)?(\d{4,8})(?:[^\d]|$)`)
)

func isGoogleSender(addr string) bool {
	addr = strings.ToLower(addr)
	at := strings.LastIndexByte(addr, '@')
	if at < 0 {
		return false
	}
	domain := addr[at+1:]
	return domain == "google.com" || strings.HasSuffix(domain, ".google.com")
}

// parseGmailFeed 解析 Atom 订阅；安全提醒排最前，其余按时间从新到旧。
func parseGmailFeed(raw []byte) (MailInfo, string, error) {
	var f atomFeed
	if err := xml.Unmarshal(raw, &f); err != nil {
		return MailInfo{}, "", fmt.Errorf("解析 Gmail 订阅失败：%w", err)
	}
	info := MailInfo{Status: mailOK, Unread: f.FullCount, Items: make([]MailItem, 0, len(f.Entries))}
	for _, e := range f.Entries {
		it := MailItem{
			From: strings.TrimSpace(e.Author.Name), FromEmail: strings.ToLower(strings.TrimSpace(e.Author.Email)),
			Subject: strings.TrimSpace(e.Title), Snippet: strings.TrimSpace(e.Summary), Link: e.Link.Href,
		}
		if it.From == "" {
			it.From = it.FromEmail
		}
		if t, err := time.Parse(time.RFC3339, strings.TrimSpace(e.Issued)); err == nil {
			it.At = t.Unix()
		}
		it.Security = isGoogleSender(it.FromEmail) && reSecuritySubject.MatchString(it.Subject)
		text := it.Subject + " " + it.Snippet
		if reCodeHint.MatchString(text) {
			if m := reCode.FindStringSubmatch(text); m != nil {
				it.Code = m[1]
			}
		}
		info.Items = append(info.Items, it)
	}
	if info.Unread < len(info.Items) {
		info.Unread = len(info.Items)
	}
	sort.SliceStable(info.Items, func(i, j int) bool {
		if info.Items[i].Security != info.Items[j].Security {
			return info.Items[i].Security
		}
		return info.Items[i].At > info.Items[j].At
	})
	return info, reFeedEmail.FindString(f.Title), nil
}

// 在 mail.google.com 页面里带着登录 Cookie 取订阅原文。
const jsFetchGmailFeed = `fetch(location.href, {credentials: "include"})
  .then(async (r) => JSON.stringify({url: r.url, status: r.status, body: await r.text()}))
  .catch((e) => JSON.stringify({error: String(e)}))`

// readGmail 用这个号自带浏览器的登录状态读一次未读邮件并存下来。浏览器开着时读不了（会报错，保留上次结果）。
func (a *App) readGmail(ctx context.Context, acc Account, st Settings) error {
	var info MailInfo
	err := a.runHeadless(ctx, acc, st, 40*time.Second, func(ctx context.Context, cli *cdpClient, sessionID string) error {
		_ = cli.call(ctx, sessionID, "Page.enable", nil, nil)
		applyCleanUA(ctx, cli, sessionID)
		navigateAndSettle(ctx, cli, sessionID, gmailFeedURL, 600*time.Millisecond, nil)
		if href, _ := evalString(ctx, cli, sessionID, "location.href", false); isSignInURL(href) {
			info = MailInfo{Status: mailNeedsLogin}
			return nil
		}
		raw, err := evalString(ctx, cli, sessionID, jsFetchGmailFeed, true)
		if err != nil {
			return fmt.Errorf("读取 Gmail 失败：%w", err)
		}
		var res struct {
			URL    string `json:"url"`
			Status int    `json:"status"`
			Body   string `json:"body"`
			Error  string `json:"error"`
		}
		if err := json.Unmarshal([]byte(raw), &res); err != nil {
			return fmt.Errorf("读取 Gmail 失败：%w", err)
		}
		if res.Error != "" {
			return fmt.Errorf("读取 Gmail 失败：%s", res.Error)
		}
		if isSignInURL(res.URL) || res.Status == http.StatusUnauthorized {
			info = MailInfo{Status: mailNeedsLogin}
			return nil
		}
		if res.Status != http.StatusOK {
			return fmt.Errorf("读取 Gmail 失败（HTTP %d）", res.Status)
		}
		parsed, owner, err := parseGmailFeed([]byte(res.Body))
		if err != nil {
			return err
		}
		if owner != "" && !sameGoogleAccount(owner, acc.Email) {
			return fmt.Errorf("这个号的浏览器里登录的是 %s，不是 %s", owner, acc.Email)
		}
		info = parsed
		return nil
	})
	if err != nil {
		return err
	}
	return a.store.SetMail(acc.ID, info)
}

// refreshAccountMail 手动读取一个号的 Gmail 未读邮件，返回更新后的账号。
func (a *App) refreshAccountMail(w http.ResponseWriter, r *http.Request) {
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
	if err := a.readGmail(r.Context(), acc, st); err != nil {
		if errors.Is(err, context.Canceled) {
			err = errors.New("读取已取消")
		}
		writeErr(w, err)
		return
	}
	saved, err := a.store.GetAccount(id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.view(saved, today()))
}
