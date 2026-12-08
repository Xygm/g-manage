package main

// 账号活动审计日志：负责事件落库、自动滚动裁剪、敏感信息强制脱敏及 HTTP 查询/清空接口。

import (
	"database/sql"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	maxStoredEvents     = 500
	defaultEventLimit   = 80
	maxEventLimit       = 200
	maxEventDetailRunes = 400
	maxEventTitleRunes  = 120
	eventRedactedToken  = "[REDACTED]"

	eventSwitch   = "switch"
	eventSandbox  = "sandbox"
	eventColab    = "colab"
	eventAlert    = "alert"
	eventAuth     = "auth"
	eventPerks    = "perks"
	eventPassword = "password"

	levelOK     = "ok"
	levelInfo   = "info"
	levelWarn   = "warn"
	levelDanger = "danger"
)

const eventSelectCols = `id, account_id, email, kind, level, title, detail, created_at`

type AccountEvent struct {
	ID        int64  `json:"id"`
	AccountID int64  `json:"account_id"`
	Email     string `json:"email"`
	Kind      string `json:"kind"`
	Level     string `json:"level"`
	Title     string `json:"title"`
	Detail    string `json:"detail"`
	CreatedAt int64  `json:"created_at"`
}

var (
	reEventURLUserInfo   = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^\s/"'<>，。；;（）()]+@`)
	reEventURLQuery      = regexp.MustCompile(`((?:https?|socks5h?|socks4)://[^\s"'<>?#）），。；;]+)[?#][^\s"'<>）），。；;]*`)
	reEventBearer        = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]+`)
	reEventGoogleAccess  = regexp.MustCompile(`\bya29\.[A-Za-z0-9._-]+`)
	reEventGoogleRefresh = regexp.MustCompile(`\b1//[A-Za-z0-9._-]+`)
	reEventGoogleSecret  = regexp.MustCompile(`\bGOCSPX-[A-Za-z0-9._-]+`)
	reEventJWT           = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]+`)
	reEventSecretKV      = regexp.MustCompile(`(?i)\b(access_token|refresh_token|id_token|client_secret|password|totp_secret|secret)\s*[:=]\s*["']?[^\s"',;}{]+["']?`)
)

func sanitizeEventText(text string, maxRunes int) string {
	cleaned := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if cleaned == "" {
		return ""
	}
	cleaned = reEventURLUserInfo.ReplaceAllString(cleaned, "$1")
	cleaned = reEventURLQuery.ReplaceAllString(cleaned, "$1")
	cleaned = reEventBearer.ReplaceAllString(cleaned, "Bearer "+eventRedactedToken)
	cleaned = reEventGoogleAccess.ReplaceAllString(cleaned, eventRedactedToken)
	cleaned = reEventGoogleRefresh.ReplaceAllString(cleaned, eventRedactedToken)
	cleaned = reEventGoogleSecret.ReplaceAllString(cleaned, eventRedactedToken)
	cleaned = reEventJWT.ReplaceAllString(cleaned, eventRedactedToken)
	cleaned = reEventSecretKV.ReplaceAllString(cleaned, "$1="+eventRedactedToken)

	runes := []rune(cleaned)
	if maxRunes > 1 && len(runes) > maxRunes {
		return string(runes[:maxRunes-1]) + "…"
	}
	return cleaned
}

// sanitizeEventDetail 强制清洗 URL 查询参数、代理账密、OAuth 令牌与敏感字段，并截断超长文本。
func sanitizeEventDetail(detail string) string {
	return sanitizeEventText(detail, maxEventDetailRunes)
}

func normalizeEventLimit(limit int) int {
	if limit <= 0 {
		return defaultEventLimit
	}
	if limit > maxEventLimit {
		return maxEventLimit
	}
	return limit
}

// RecordEvent 在互斥锁与事务内原子写入单条活动事件，并自动裁剪保留最新 maxStoredEvents 条。
func (s *Store) RecordEvent(ev AccountEvent) error {
	if ev.CreatedAt == 0 {
		ev.CreatedAt = time.Now().Unix()
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(
		`INSERT INTO account_events (account_id, email, kind, level, title, detail, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		ev.AccountID, ev.Email, ev.Kind, ev.Level, ev.Title, ev.Detail, ev.CreatedAt,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`DELETE FROM account_events WHERE id NOT IN (SELECT id FROM account_events ORDER BY id DESC LIMIT ?)`,
		maxStoredEvents,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// ListEvents 在互斥锁与只读事务内按时间倒序查询活动事件；accountID > 0 时按账号过滤。
func (s *Store) ListEvents(accountID int64, limit int) ([]AccountEvent, error) {
	limit = normalizeEventLimit(limit)
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var rows *sql.Rows
	if accountID > 0 {
		rows, err = tx.Query(
			`SELECT `+eventSelectCols+` FROM account_events WHERE account_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`,
			accountID, limit,
		)
	} else {
		rows, err = tx.Query(
			`SELECT `+eventSelectCols+` FROM account_events ORDER BY created_at DESC, id DESC LIMIT ?`,
			limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []AccountEvent{}
	for rows.Next() {
		var ev AccountEvent
		if err := rows.Scan(&ev.ID, &ev.AccountID, &ev.Email, &ev.Kind, &ev.Level, &ev.Title, &ev.Detail, &ev.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

// ClearEvents 在互斥锁与事务内原子清空所有活动审计日志。
func (s *Store) ClearEvents() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM account_events`); err != nil {
		return err
	}
	return tx.Commit()
}

// logEvent 是 App 侧统一审计日志收口点：强制脱敏后入库，入库失败只写带上下文日志，绝不阻断主业务流。
func (a *App) logEvent(accountID int64, email, kind, level, title, detail string) {
	if a == nil || a.store == nil {
		return
	}
	ev := AccountEvent{
		AccountID: accountID,
		Email:     strings.ToLower(strings.TrimSpace(email)),
		Kind:      strings.TrimSpace(kind),
		Level:     strings.TrimSpace(level),
		Title:     sanitizeEventText(title, maxEventTitleRunes),
		Detail:    sanitizeEventDetail(detail),
		CreatedAt: time.Now().Unix(),
	}
	if err := a.store.RecordEvent(ev); err != nil {
		log.Printf("写入活动事件失败（account_id=%d, email=%s, kind=%s）：%v", ev.AccountID, ev.Email, ev.Kind, err)
	}
}

func parseEventsQuery(r *http.Request) (accountID int64, limit int, err error) {
	q := r.URL.Query()
	if rawID := strings.TrimSpace(q.Get("account_id")); rawID != "" {
		id, perr := strconv.ParseInt(rawID, 10, 64)
		if perr != nil || id < 0 {
			return 0, 0, errors.New("account_id 必须为非负整数")
		}
		accountID = id
	}
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		n, perr := strconv.Atoi(rawLimit)
		if perr != nil || n <= 0 {
			return 0, 0, errors.New("limit 必须为正整数")
		}
		limit = n
	}
	return accountID, limit, nil
}

func (a *App) listEvents(w http.ResponseWriter, r *http.Request) {
	accountID, limit, err := parseEventsQuery(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	events, err := a.store.ListEvents(accountID, limit)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, events)
}

func (a *App) clearEvents(w http.ResponseWriter, r *http.Request) {
	if err := a.store.ClearEvents(); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
