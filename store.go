package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const dateLayout = "2006-01-02"

var (
	ErrNotFound  = errors.New("账号不存在")
	ErrDuplicate = errors.New("这个邮箱已经存在")
)

type Account struct {
	ID             int64    `json:"id"`
	Email          string   `json:"email"`
	Note           string   `json:"note"`
	Tags           []string `json:"tags"`             // 账号标签列表，如 ["Jio", "印度Pro"]
	LoginDate      string   `json:"login_date"`       // 首次登录日期 YYYY-MM-DD
	RiskDays       int      `json:"risk_days"`        // 风控期天数
	PwdChangedDate string   `json:"pwd_changed_date"` // 改密日期，空 = 本次登录后还没改
	Proxy          string   `json:"proxy"`            // 空 = 用设置里的默认代理
	ProfileDir     string   `json:"profile_dir"`      // Chrome 用户数据目录；空 = 数据目录/profiles/<邮箱>
	ChromeProfile  string   `json:"chrome_profile"`   // 用户数据目录里的个人资料文件夹，如 "Profile 11"；空 = 独立浏览器
	CreatedAt      int64    `json:"created_at"`

	// 只写：提交时非空才覆盖，返回给界面前清空。
	RefreshToken      string `json:"refresh_token,omitempty"`
	ColabRefreshToken string `json:"colab_refresh_token,omitempty"`
	Password          string `json:"password,omitempty"`    // 账号密码，明文保存
	TotpSecret   string `json:"totp_secret,omitempty"` // 2FA 密钥（规范化的 Base32），明文保存
	// 提交时为 true 表示清除已保存的密码 / 2FA 密钥（同时填了新值则以新值为准）。
	ClearPassword bool `json:"clear_password,omitempty"`
	ClearTotp     bool `json:"clear_totp,omitempty"`

	PendingPassword  string `json:"-"` // 改密时生成、还没确认改成功的新密码
	PreviousPassword string `json:"-"` // 上一次确认改密前的旧密码

	QuotaJSON  string `json:"-"`           // QuotaInfo 的 JSON，空 = 还没查到过
	QuotaError string `json:"quota_error"` // 最近一次查询失败的原因
	QuotaAt    int64  `json:"quota_at"`    // 最近一次查询时间（Unix 秒）

	DeviceProfile string `json:"-"` // 切号时写给 Antigravity 的设备指纹（deviceProfile 的 JSON），空 = 还没切过
	SwitchedAt    int64  `json:"-"` // 最近一次被切成客户端当前账号的时间（Unix 秒），「切下个」按它轮换

	ServiceDisabled  bool   `json:"service_disabled"`   // 有明确的 Antigravity ToS 停用证据
	ServiceErrorID   string `json:"service_error_id"`   // Google 返回的 Error ID；没有就不伪造
	AppealAt         int64  `json:"appeal_at"`          // 最近一次成功打开官方申诉页的时间（Unix 秒）
	ServiceCheckedAt int64  `json:"service_checked_at"` // 最近一次服务检测时间（Unix 秒）

	PerksJSON string `json:"-"`        // AccountPerks 的 JSON，空 = 还没记过会员权益
	PerksAt   int64  `json:"perks_at"` // 最近一次自动同步会员权益的时间（Unix 秒）
}

type Settings struct {
	ChromePath      string            `json:"chrome_path"`
	ChromeUserData  string            `json:"chrome_user_data"` // 日常 Chrome 的用户数据目录，空 = 默认位置
	DefaultProxy    string            `json:"default_proxy"`
	DefaultRiskDays int               `json:"default_risk_days"`
	TagColors       map[string]string `json:"tag_colors,omitempty"` // 标签名（小写）→ 调色板名称
	IDEPath         string            `json:"ide_path"`             // Antigravity IDE 程序路径，空 = 自动查找
	ClassicPath     string            `json:"classic_path"`         // Antigravity 经典款程序路径，空 = 自动查找
	NextPool        string            `json:"next_pool"`            // 「切下个」看哪个额度池：any / gemini / claude
	NextThreshold   int               `json:"next_threshold"`       // 「切下个」要求该池剩余额度至少多少 %
	// 后台每隔多少分钟刷新一次所有已授权号的额度，0 = 不自动刷新。
	AutoRefreshMinutes int `json:"auto_refresh_minutes"`
	// 客户端正在用的号，任一额度池剩余低于这个 % 时弹系统通知，0 = 不提醒。
	LowQuotaAlert int `json:"low_quota_alert"`
	// CLI / WSL 在用账号低于低额度阈值时，自动无感接力切到下一个可用账号（不干扰桌面 IDE/经典款）。
	AutoSwitchCLI bool `json:"auto_switch_cli,omitempty"`
}

var defaultSettings = Settings{DefaultRiskDays: 7, NextPool: poolAny, NextThreshold: 10, AutoRefreshMinutes: 30, LowQuotaAlert: 20}

// UIPrefs 是界面与托盘小窗的偏好，和设置弹窗分开存，避免保存设置时被覆盖。
type UIPrefs struct {
	Lightweight bool            `json:"lightweight"`           // 关闭主控制台时直接销毁窗口释放内存（否则只隐藏）
	MiniPinned  bool            `json:"mini_pinned"`           // 小窗置顶且失焦不收起
	ListMode    string          `json:"list_mode,omitempty"`   // "auto" | "custom"
	ListCols    map[string]bool `json:"list_cols,omitempty"`   // 自定义模式下列表各列的开关
}

func today() string { return time.Now().Format(dateLayout) }

// parseProxy 接受 host:port、http://、https://、socks5://；
// 账号密码不支持（Chrome 的 --proxy-server 不支持）。
func parseProxy(p string) (*url.URL, error) {
	if !strings.Contains(p, "://") {
		p = "http://" + p
	}
	u, err := url.Parse(p)
	if err != nil || u.Hostname() == "" || u.Port() == "" {
		return nil, errors.New("代理格式应为 socks5://IP:端口 或 http://IP:端口")
	}
	switch u.Scheme {
	case "http", "https", "socks5":
	default:
		return nil, errors.New("代理只支持 http / https / socks5")
	}
	if u.User != nil {
		return nil, errors.New("代理不支持账号密码，请先用本地代理软件转成无密码端口")
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

func normalizeProxy(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	u, err := parseProxy(p)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

func (a *Account) normalize() error {
	a.Email = strings.ToLower(strings.TrimSpace(a.Email))
	a.Note = strings.TrimSpace(a.Note)
	tags, err := normalizeTags(a.Tags)
	if err != nil {
		return err
	}
	a.Tags = tags
	a.LoginDate = strings.TrimSpace(a.LoginDate)
	a.PwdChangedDate = strings.TrimSpace(a.PwdChangedDate)
	a.ProfileDir = strings.TrimSpace(a.ProfileDir)
	a.ChromeProfile = strings.TrimSpace(a.ChromeProfile)
	a.RefreshToken = strings.TrimSpace(a.RefreshToken)
	a.ColabRefreshToken = strings.TrimSpace(a.ColabRefreshToken)

	if at := strings.IndexByte(a.Email, '@'); at <= 0 || at == len(a.Email)-1 {
		return errors.New("邮箱格式不对")
	}
	if _, err := time.Parse(dateLayout, a.LoginDate); err != nil {
		return errors.New("首次登录日期格式应为 YYYY-MM-DD")
	}
	if a.LoginDate > today() {
		return errors.New("首次登录日期不能晚于今天")
	}
	if a.PwdChangedDate != "" {
		if _, err := time.Parse(dateLayout, a.PwdChangedDate); err != nil {
			return errors.New("改密日期格式应为 YYYY-MM-DD")
		}
	}
	if a.RiskDays < 0 {
		return errors.New("风控期天数不能是负数")
	}
	if a.TotpSecret != "" {
		if a.TotpSecret, err = parseTotpSecret(a.TotpSecret); err != nil {
			return err
		}
	}
	if a.ChromeProfile != "" && (strings.ContainsAny(a.ChromeProfile, `/\`) || strings.Contains(a.ChromeProfile, "..")) {
		return errors.New("个人资料文件夹只填文件夹名，如 Profile 11")
	}
	if a.ChromeProfile != "" && a.ProfileDir == "" {
		return errors.New("填了个人资料文件夹，就要同时填 Chrome 用户数据目录")
	}
	a.Proxy, err = normalizeProxy(a.Proxy)
	return err
}

// normalizeTags 逐条去空格、校验长度并按不区分大小写去重（不按逗号拆，一个就是一条）。
func normalizeTags(items []string) ([]string, error) {
	seen := map[string]bool{}
	tags := make([]string, 0, len(items))
	for _, item := range items {
		tag := strings.TrimSpace(item)
		if tag == "" {
			continue
		}
		if len([]rune(tag)) > 30 {
			return nil, errors.New("单个标签不能超过 30 个字符")
		}
		key := strings.ToLower(tag)
		if !seen[key] {
			seen[key] = true
			tags = append(tags, tag)
		}
	}
	if len(tags) > 20 {
		return nil, errors.New("每个账号最多 20 个标签")
	}
	return tags, nil
}

func encodeTags(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	b, _ := json.Marshal(tags)
	return string(b)
}

// decodeTags 兼容新格式 JSON 数组与旧格式逗号分隔字符串。
func decodeTags(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []string{}
	}
	if strings.HasPrefix(raw, "[") {
		var list []string
		if json.Unmarshal([]byte(raw), &list) == nil {
			if list == nil {
				return []string{}
			}
			return list
		}
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '；'
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

type Store struct {
	db      *sql.DB
	mu      sync.Mutex // 保护 account_events 的原子读写与裁剪
	perksMu sync.Mutex // 保护 perks_json 的「读出 → 字段合并 → 写回」原子性
}

const initSchemaSQL = `
PRAGMA busy_timeout = 5000;
PRAGMA journal_mode = WAL;
CREATE TABLE IF NOT EXISTS accounts (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	email            TEXT    NOT NULL UNIQUE COLLATE NOCASE,
	note             TEXT    NOT NULL DEFAULT '',
	login_date       TEXT    NOT NULL,
	risk_days        INTEGER NOT NULL,
	pwd_changed_date TEXT    NOT NULL DEFAULT '',
	proxy            TEXT    NOT NULL DEFAULT '',
	profile_dir      TEXT    NOT NULL DEFAULT '',
	created_at       INTEGER NOT NULL,
	refresh_token    TEXT    NOT NULL DEFAULT '',
	quota_json       TEXT    NOT NULL DEFAULT '',
	quota_error      TEXT    NOT NULL DEFAULT '',
	quota_at         INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS account_events (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	account_id INTEGER NOT NULL DEFAULT 0,
	email      TEXT    NOT NULL DEFAULT '',
	kind       TEXT    NOT NULL,
	level      TEXT    NOT NULL,
	title      TEXT    NOT NULL,
	detail     TEXT    NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_account_events_created ON account_events(created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_account_events_acc ON account_events(account_id, created_at DESC, id DESC);
CREATE TABLE IF NOT EXISTS sandbox_slots (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	name         TEXT    NOT NULL,
	slug         TEXT    NOT NULL UNIQUE,
	account_id   INTEGER NOT NULL DEFAULT 0,
	email        TEXT    NOT NULL DEFAULT '',
	last_sync_at INTEGER NOT NULL DEFAULT 0,
	updated_at   INTEGER NOT NULL DEFAULT 0,
	created_at   INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS colab_bookmarks (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	name       TEXT    NOT NULL,
	url        TEXT    NOT NULL,
	gpu        TEXT    NOT NULL DEFAULT 'A100',
	high_ram   INTEGER NOT NULL DEFAULT 1,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS colab_sessions (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	account_id     INTEGER NOT NULL UNIQUE,
	name           TEXT    NOT NULL DEFAULT '',
	gpu            TEXT    NOT NULL DEFAULT 'A100',
	high_ram       INTEGER NOT NULL DEFAULT 1,
	mount_drive    INTEGER NOT NULL DEFAULT 1,
	checkpoint_dir TEXT    NOT NULL DEFAULT 'colab_checkpoints',
	startup_code   TEXT    NOT NULL DEFAULT '',
	cells_json     TEXT    NOT NULL DEFAULT '',
	runtime_json   TEXT    NOT NULL DEFAULT '',
	auto_resume    INTEGER NOT NULL DEFAULT 1,
	created_at     INTEGER NOT NULL,
	updated_at     INTEGER NOT NULL
);`

func OpenStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// 单连接：本地单用户程序，避免 SQLite 写锁竞争，PRAGMA 也只需设一次。
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(initSchemaSQL); err != nil {
		db.Close()
		return nil, fmt.Errorf("初始化数据库：%w", err)
	}
	// 旧版本建的表缺少后加的列，在这里补上。
	for _, c := range []struct{ name, def string }{
		{"chrome_profile", `TEXT NOT NULL DEFAULT ''`},
		{"tags", `TEXT NOT NULL DEFAULT ''`},
		{"password", `TEXT NOT NULL DEFAULT ''`},
		{"totp_secret", `TEXT NOT NULL DEFAULT ''`},
		{"pending_password", `TEXT NOT NULL DEFAULT ''`},
		{"previous_password", `TEXT NOT NULL DEFAULT ''`},
		{"device_profile", `TEXT NOT NULL DEFAULT ''`},
		{"switched_at", `INTEGER NOT NULL DEFAULT 0`},
		{"service_disabled", `INTEGER NOT NULL DEFAULT 0`},
		{"service_error_id", `TEXT NOT NULL DEFAULT ''`},
		{"appeal_at", `INTEGER NOT NULL DEFAULT 0`},
		{"service_checked_at", `INTEGER NOT NULL DEFAULT 0`},
		{"perks_json", `TEXT NOT NULL DEFAULT ''`},
		{"perks_at", `INTEGER NOT NULL DEFAULT 0`},
		{"colab_refresh_token", `TEXT NOT NULL DEFAULT ''`},
	} {
		if err := addColumnIfMissing(db, "accounts", c.name, c.def); err != nil {
			db.Close()
			return nil, fmt.Errorf("升级数据库：%w", err)
		}
	}
	if err := addColumnIfMissing(db, "colab_sessions", "cells_json", `TEXT NOT NULL DEFAULT ''`); err != nil {
		db.Close()
		return nil, fmt.Errorf("升级数据库：%w", err)
	}
	if err := addColumnIfMissing(db, "colab_sessions", "runtime_json", `TEXT NOT NULL DEFAULT ''`); err != nil {
		db.Close()
		return nil, fmt.Errorf("升级数据库：%w", err)
	}
	return &Store{db: db}, nil
}

func addColumnIfMissing(db *sql.DB, table, column, def string) error {
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	_, err = db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + def)
	return err
}

const accountCols = `id, email, note, tags, login_date, risk_days, pwd_changed_date, proxy, profile_dir, chrome_profile, created_at,
	refresh_token, colab_refresh_token, quota_json, quota_error, quota_at, password, totp_secret, pending_password, previous_password, device_profile, switched_at,
	service_disabled, service_error_id, appeal_at, service_checked_at, perks_json, perks_at`

func scanAccount(row interface{ Scan(...any) error }) (Account, error) {
	var a Account
	var tagsRaw string
	err := row.Scan(&a.ID, &a.Email, &a.Note, &tagsRaw, &a.LoginDate, &a.RiskDays, &a.PwdChangedDate, &a.Proxy, &a.ProfileDir, &a.ChromeProfile, &a.CreatedAt,
		&a.RefreshToken, &a.ColabRefreshToken, &a.QuotaJSON, &a.QuotaError, &a.QuotaAt, &a.Password, &a.TotpSecret, &a.PendingPassword, &a.PreviousPassword, &a.DeviceProfile, &a.SwitchedAt,
		&a.ServiceDisabled, &a.ServiceErrorID, &a.AppealAt, &a.ServiceCheckedAt, &a.PerksJSON, &a.PerksAt)
	a.Tags = decodeTags(tagsRaw)
	return a, err
}

func (s *Store) ListAccounts() ([]Account, error) {
	rows, err := s.db.Query(`SELECT ` + accountCols + ` FROM accounts ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) GetAccount(id int64) (Account, error) {
	a, err := scanAccount(s.db.QueryRow(`SELECT `+accountCols+` FROM accounts WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

func isUniqueErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// CreateAccount 新建账号。导入 / 恢复时会带上改密流程、设备指纹、额度快照、会员权益、停用状态等字段，平时这些都是零值；
// CreatedAt 为 0 时取当前时间（恢复备份时保留原值）。
func (s *Store) CreateAccount(a *Account) error {
	if a.CreatedAt == 0 {
		a.CreatedAt = time.Now().Unix()
	}
	res, err := s.db.Exec(`INSERT INTO accounts (email, note, tags, login_date, risk_days, pwd_changed_date, proxy, profile_dir, chrome_profile, created_at, refresh_token, colab_refresh_token,
		quota_json, quota_at, password, totp_secret, pending_password, previous_password, device_profile, perks_json, perks_at, service_disabled, service_error_id, appeal_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.Email, a.Note, encodeTags(a.Tags), a.LoginDate, a.RiskDays, a.PwdChangedDate, a.Proxy, a.ProfileDir, a.ChromeProfile, a.CreatedAt, a.RefreshToken, a.ColabRefreshToken,
		a.QuotaJSON, a.QuotaAt, a.Password, a.TotpSecret, a.PendingPassword, a.PreviousPassword, a.DeviceProfile, a.PerksJSON, a.PerksAt, a.ServiceDisabled, a.ServiceErrorID, a.AppealAt)
	if isUniqueErr(err) {
		return ErrDuplicate
	}
	if err != nil {
		return err
	}
	a.ID, err = res.LastInsertId()
	return err
}

// UpdateImported 写回导入 / 恢复时补上的字段（调用方已在 fillBlanks 里决定了每个字段的最终值）。
func (s *Store) UpdateImported(a Account) error {
	s.perksMu.Lock() // perks_json 也在这里写，和权益同步的「读出 → 合并 → 写回」互斥
	defer s.perksMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := affectedOne(tx.Exec(`UPDATE accounts SET note = ?, tags = ?, login_date = ?, risk_days = ?, pwd_changed_date = ?, proxy = ?,
		refresh_token = ?, colab_refresh_token = ?, quota_json = ?, quota_error = ?, quota_at = ?, password = ?, totp_secret = ?,
		pending_password = ?, previous_password = ?, device_profile = ?, perks_json = ?, perks_at = ?,
		service_disabled = ?, service_error_id = ?, appeal_at = ? WHERE id = ?`,
		a.Note, encodeTags(a.Tags), a.LoginDate, a.RiskDays, a.PwdChangedDate, a.Proxy,
		a.RefreshToken, a.ColabRefreshToken, a.QuotaJSON, a.QuotaError, a.QuotaAt, a.Password, a.TotpSecret,
		a.PendingPassword, a.PreviousPassword, a.DeviceProfile, a.PerksJSON, a.PerksAt,
		a.ServiceDisabled, a.ServiceErrorID, a.AppealAt, a.ID)); err != nil {
		return err
	}
	return tx.Commit()
}

// UpsertShareAccount 在 perksMu 与数据库事务内原子完成分享包导入的「按邮箱/Gmail 归一查找 → 新建或合并 → 写回」。
func (s *Store) UpsertShareAccount(incoming Account, matchID int64, merge func(cur *Account) bool) (status string, saved Account, err error) {
	s.perksMu.Lock()
	defer s.perksMu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return "", Account{}, err
	}
	defer tx.Rollback()

	var cur Account
	var qErr error
	if matchID > 0 {
		cur, qErr = scanAccount(tx.QueryRow(`SELECT `+accountCols+` FROM accounts WHERE id = ?`, matchID))
	} else {
		cur, qErr = scanAccount(tx.QueryRow(`SELECT `+accountCols+` FROM accounts WHERE email = ?`, incoming.Email))
	}
	if errors.Is(qErr, sql.ErrNoRows) {
		if incoming.CreatedAt == 0 {
			incoming.CreatedAt = time.Now().Unix()
		}
		res, err := tx.Exec(`INSERT INTO accounts (email, note, tags, login_date, risk_days, pwd_changed_date, proxy, profile_dir, chrome_profile, created_at, refresh_token, colab_refresh_token,
			quota_json, quota_at, password, totp_secret, pending_password, previous_password, device_profile, perks_json, perks_at, service_disabled, service_error_id, appeal_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			incoming.Email, incoming.Note, encodeTags(incoming.Tags), incoming.LoginDate, incoming.RiskDays, incoming.PwdChangedDate, incoming.Proxy, incoming.ProfileDir, incoming.ChromeProfile, incoming.CreatedAt, incoming.RefreshToken, incoming.ColabRefreshToken,
			incoming.QuotaJSON, incoming.QuotaAt, incoming.Password, incoming.TotpSecret, incoming.PendingPassword, incoming.PreviousPassword, incoming.DeviceProfile, incoming.PerksJSON, incoming.PerksAt, incoming.ServiceDisabled, incoming.ServiceErrorID, incoming.AppealAt)
		if isUniqueErr(err) {
			return "", Account{}, ErrDuplicate
		}
		if err != nil {
			return "", Account{}, err
		}
		incoming.ID, err = res.LastInsertId()
		if err != nil {
			return "", Account{}, err
		}
		if err := tx.Commit(); err != nil {
			return "", Account{}, err
		}
		return importCreated, incoming, nil
	}
	if qErr != nil {
		return "", Account{}, qErr
	}

	if !merge(&cur) {
		return importUnchanged, cur, nil
	}
	if err := affectedOne(tx.Exec(`UPDATE accounts SET note = ?, tags = ?, login_date = ?, risk_days = ?, pwd_changed_date = ?, proxy = ?,
		refresh_token = ?, colab_refresh_token = ?, quota_json = ?, quota_error = ?, quota_at = ?, password = ?, totp_secret = ?,
		pending_password = ?, previous_password = ?, device_profile = ?, perks_json = ?, perks_at = ?,
		service_disabled = ?, service_error_id = ?, appeal_at = ? WHERE id = ?`,
		cur.Note, encodeTags(cur.Tags), cur.LoginDate, cur.RiskDays, cur.PwdChangedDate, cur.Proxy,
		cur.RefreshToken, cur.ColabRefreshToken, cur.QuotaJSON, cur.QuotaError, cur.QuotaAt, cur.Password, cur.TotpSecret,
		cur.PendingPassword, cur.PreviousPassword, cur.DeviceProfile, cur.PerksJSON, cur.PerksAt,
		cur.ServiceDisabled, cur.ServiceErrorID, cur.AppealAt, cur.ID)); err != nil {
		return "", Account{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", Account{}, err
	}
	return importUpdated, cur, nil
}

// UpdateAccount 更新编辑弹窗里的字段（不动标签，标签由列表行内 SetTags 独立保存）。
// RefreshToken、Password、TotpSecret 为空时保留原值；ClearPassword / ClearTotp 为 true 且没填新值时清除。
func (s *Store) UpdateAccount(a Account) error {
	setPassword := a.Password != "" || a.ClearPassword
	setTotp := a.TotpSecret != "" || a.ClearTotp
	res, err := s.db.Exec(`UPDATE accounts SET email = ?, note = ?, login_date = ?, risk_days = ?, pwd_changed_date = ?, proxy = ?, profile_dir = ?, chrome_profile = ?,
		refresh_token = CASE WHEN ? = '' THEN refresh_token ELSE ? END,
		colab_refresh_token = CASE WHEN ? = '' THEN colab_refresh_token ELSE ? END,
		password = CASE WHEN ? THEN ? ELSE password END,
		totp_secret = CASE WHEN ? THEN ? ELSE totp_secret END
		WHERE id = ?`,
		a.Email, a.Note, a.LoginDate, a.RiskDays, a.PwdChangedDate, a.Proxy, a.ProfileDir, a.ChromeProfile,
		a.RefreshToken, a.RefreshToken, a.ColabRefreshToken, a.ColabRefreshToken,
		setPassword, a.Password, setTotp, a.TotpSecret, a.ID)
	if isUniqueErr(err) {
		return ErrDuplicate
	}
	return affectedOne(res, err)
}

func (s *Store) SetTags(id int64, tags []string) error {
	return affectedOne(s.db.Exec(`UPDATE accounts SET tags = ? WHERE id = ?`, encodeTags(tags), id))
}

func (s *Store) SetRefreshToken(id int64, token string) error {
	return affectedOne(s.db.Exec(`UPDATE accounts SET refresh_token = ? WHERE id = ?`, token, id))
}

func (s *Store) SetColabRefreshToken(id int64, token string) error {
	return affectedOne(s.db.Exec(`UPDATE accounts SET colab_refresh_token = ? WHERE id = ?`, token, id))
}

func (s *Store) SetPendingPassword(id int64, pw string) error {
	return affectedOne(s.db.Exec(`UPDATE accounts SET pending_password = ? WHERE id = ?`, pw, id))
}

// ConfirmPasswordChange 把待确认的新密码转为当前密码，旧密码存入 previous_password，并记录改密日期。
func (s *Store) ConfirmPasswordChange(id int64, date string) error {
	res, err := s.db.Exec(`UPDATE accounts SET previous_password = password, password = pending_password, pending_password = '', pwd_changed_date = ?
		WHERE id = ? AND pending_password != ''`, date, id)
	err = affectedOne(res, err)
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	if _, err := s.GetAccount(id); err != nil {
		return err // 账号本身不存在
	}
	return errNoPendingPassword
}

// SetBrowserProfile 设置账号用哪个浏览器资料打开；两者都为空 = 程序自带的独立浏览器。
func (s *Store) SetBrowserProfile(id int64, userDataDir, profile string) error {
	return affectedOne(s.db.Exec(`UPDATE accounts SET profile_dir = ?, chrome_profile = ? WHERE id = ?`, userDataDir, profile, id))
}

// FindByEmail 按邮箱查账号（不区分大小写）。
func (s *Store) FindByEmail(email string) (Account, error) {
	a, err := scanAccount(s.db.QueryRow(`SELECT `+accountCols+` FROM accounts WHERE email = ?`, email))
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

// SetQuota 记录一次额度查询结果：成功时覆盖额度并清掉错误；失败时保留上次的额度，只记错误。
func (s *Store) SetQuota(id int64, info *QuotaInfo, queryErr error) error {
	now := time.Now().Unix()
	if queryErr != nil {
		return affectedOne(s.db.Exec(`UPDATE accounts SET quota_error = ?, quota_at = ? WHERE id = ?`, queryErr.Error(), now, id))
	}
	raw, err := json.Marshal(info)
	if err != nil {
		return err
	}
	return affectedOne(s.db.Exec(`UPDATE accounts SET quota_json = ?, quota_error = '', quota_at = ? WHERE id = ?`, string(raw), now, id))
}

func (s *Store) SetServiceDisabled(id int64, errorID string) error {
	now := time.Now().Unix()
	return affectedOne(s.db.Exec(`UPDATE accounts SET service_disabled = 1,
		service_error_id = CASE WHEN ? = '' THEN service_error_id ELSE ? END,
		service_checked_at = ? WHERE id = ?`, errorID, errorID, now, id))
}

func (s *Store) SetServiceChecked(id int64) error {
	return affectedOne(s.db.Exec(`UPDATE accounts SET service_checked_at = ? WHERE id = ?`, time.Now().Unix(), id))
}

func (s *Store) MarkAppeal(id int64) error {
	return affectedOne(s.db.Exec(`UPDATE accounts SET appeal_at = ? WHERE id = ?`, time.Now().Unix(), id))
}

func (s *Store) ClearServiceDisabled(id int64) error {
	return affectedOne(s.db.Exec(`UPDATE accounts SET service_disabled = 0, service_error_id = '', appeal_at = 0, service_checked_at = ? WHERE id = ?`, time.Now().Unix(), id))
}

func (s *Store) SetPasswordChanged(id int64, date string) error {
	return affectedOne(s.db.Exec(`UPDATE accounts SET pwd_changed_date = ? WHERE id = ?`, date, id))
}

func (s *Store) SetDeviceProfile(id int64, raw string) error {
	return affectedOne(s.db.Exec(`UPDATE accounts SET device_profile = ? WHERE id = ?`, raw, id))
}

func (s *Store) SetSwitchedAt(id int64, at int64) error {
	return affectedOne(s.db.Exec(`UPDATE accounts SET switched_at = ? WHERE id = ?`, at, id))
}

func (s *Store) DeleteAccount(id int64) error {
	return affectedOne(s.db.Exec(`DELETE FROM accounts WHERE id = ?`, id))
}

// BatchUpdateTags 在单事务内为一批账号批量追加和/或移除标签。
func (s *Store) BatchUpdateTags(ids []int64, addTags, removeTags []string) (int, error) {
	normAdd, err := normalizeTags(addTags)
	if err != nil {
		return 0, err
	}
	remSet := map[string]bool{}
	for _, t := range removeTags {
		if k := strings.ToLower(strings.TrimSpace(t)); k != "" {
			remSet[k] = true
		}
	}
	if len(normAdd) == 0 && len(remSet) == 0 {
		return 0, errors.New("请指定要添加或移除的标签")
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	updated := 0
	for _, id := range ids {
		var raw string
		if err := tx.QueryRow(`SELECT tags FROM accounts WHERE id = ?`, id).Scan(&raw); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return 0, err
		}
		cur := decodeTags(raw)
		next := make([]string, 0, len(cur)+len(normAdd))
		seen := map[string]bool{}
		for _, t := range cur {
			k := strings.ToLower(strings.TrimSpace(t))
			if k == "" || remSet[k] || seen[k] {
				continue
			}
			seen[k] = true
			next = append(next, t)
		}
		for _, t := range normAdd {
			k := strings.ToLower(t)
			if remSet[k] || seen[k] {
				continue
			}
			if len(next) >= 20 {
				break
			}
			seen[k] = true
			next = append(next, t)
		}
		enc := encodeTags(next)
		if enc == encodeTags(cur) {
			continue
		}
		if _, err := tx.Exec(`UPDATE accounts SET tags = ? WHERE id = ?`, enc, id); err != nil {
			return 0, err
		}
		updated++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return updated, nil
}

// BatchSetProxy 在单事务内为一批账号统一设置单号代理（proxy 已规范化，空串代表清空改走默认代理）。
func (s *Store) BatchSetProxy(ids []int64, proxy string) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	updated := 0
	for _, id := range ids {
		res, err := tx.Exec(`UPDATE accounts SET proxy = ? WHERE id = ?`, proxy, id)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			updated++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return updated, nil
}

// BatchDeleteAccounts 在单事务内批量删除指定账号。
func (s *Store) BatchDeleteAccounts(ids []int64) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	deleted := 0
	for _, id := range ids {
		res, err := tx.Exec(`DELETE FROM accounts WHERE id = ?`, id)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			deleted++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return deleted, nil
}

func affectedOne(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) GetSettings() (Settings, error) {
	st := defaultSettings
	var raw string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = 'app'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal([]byte(raw), &st)
}

func (s *Store) SaveSettings(st Settings) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO settings (key, value) VALUES ('app', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, string(raw))
	return err
}

func (s *Store) GetUIPrefs() (UIPrefs, error) {
	var p UIPrefs
	var raw string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = 'ui'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal([]byte(raw), &p)
}

func (s *Store) SaveUIPrefs(p UIPrefs) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO settings (key, value) VALUES ('ui', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, string(raw))
	return err
}
