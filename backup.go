package main

// 备份与恢复：把账号（含密码、2FA、Refresh Token、设备指纹、会员权益）和设置导出成一个 JSON 文件，
// 换电脑或误删后再导回来。导出含明文密码，要先验证电脑密码；恢复只补空着的字段，不覆盖现有数据。

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

const (
	backupAppName = "g-manage"
	backupVersion = 1
)

type backupFile struct {
	App        string          `json:"app"`
	Version    int             `json:"version"`
	ExportedAt string          `json:"exported_at"`
	Settings   Settings        `json:"settings"`
	Accounts   []backupAccount `json:"accounts"`
}

type backupAccount struct {
	Email            string          `json:"email"`
	Note             string          `json:"note,omitempty"`
	Tags             []string        `json:"tags,omitempty"`
	LoginDate        string          `json:"login_date"`
	RiskDays         int             `json:"risk_days"`
	PwdChangedDate   string          `json:"pwd_changed_date,omitempty"`
	Proxy            string          `json:"proxy,omitempty"`
	ProfileDir       string          `json:"profile_dir,omitempty"`
	ChromeProfile    string          `json:"chrome_profile,omitempty"`
	CreatedAt         int64           `json:"created_at"`
	RefreshToken      string          `json:"refresh_token,omitempty"`
	ColabRefreshToken string          `json:"colab_refresh_token,omitempty"`
	Password          string          `json:"password,omitempty"`
	TotpSecret       string          `json:"totp_secret,omitempty"`
	PendingPassword  string          `json:"pending_password,omitempty"`
	PreviousPassword string          `json:"previous_password,omitempty"`
	DeviceProfile    json.RawMessage `json:"device_profile,omitempty"`
	Perks            json.RawMessage `json:"perks,omitempty"`
	ServiceDisabled  bool            `json:"service_disabled,omitempty"`
	ServiceErrorID   string          `json:"service_error_id,omitempty"`
	AppealAt         int64           `json:"appeal_at,omitempty"`
}

func rawJSON(s string) json.RawMessage {
	if s == "" || !json.Valid([]byte(s)) {
		return nil
	}
	return json.RawMessage(s)
}

func toBackup(a Account) backupAccount {
	return backupAccount{
		Email: a.Email, Note: a.Note, Tags: a.Tags, LoginDate: a.LoginDate, RiskDays: a.RiskDays, PwdChangedDate: a.PwdChangedDate,
		Proxy: a.Proxy, ProfileDir: a.ProfileDir, ChromeProfile: a.ChromeProfile, CreatedAt: a.CreatedAt,
		RefreshToken: a.RefreshToken, ColabRefreshToken: a.ColabRefreshToken, Password: a.Password, TotpSecret: a.TotpSecret,
		PendingPassword: a.PendingPassword, PreviousPassword: a.PreviousPassword,
		DeviceProfile: rawJSON(a.DeviceProfile), Perks: rawJSON(a.PerksJSON),
		ServiceDisabled: a.ServiceDisabled, ServiceErrorID: a.ServiceErrorID, AppealAt: a.AppealAt,
	}
}

func (b backupAccount) account() Account {
	return Account{
		Email: b.Email, Note: b.Note, Tags: b.Tags, LoginDate: b.LoginDate, RiskDays: b.RiskDays, PwdChangedDate: b.PwdChangedDate,
		Proxy: b.Proxy, ProfileDir: b.ProfileDir, ChromeProfile: b.ChromeProfile, CreatedAt: b.CreatedAt,
		RefreshToken: b.RefreshToken, ColabRefreshToken: b.ColabRefreshToken, Password: b.Password, TotpSecret: b.TotpSecret,
		PendingPassword: b.PendingPassword, PreviousPassword: b.PreviousPassword,
		DeviceProfile: string(b.DeviceProfile), PerksJSON: string(b.Perks),
		ServiceDisabled: b.ServiceDisabled, ServiceErrorID: b.ServiceErrorID, AppealAt: b.AppealAt,
	}
}

// exportBackup 把全部账号和设置写到 数据目录/backups 下的一个 JSON 文件，并在文件管理器里打开这个文件夹。
func (a *App) exportBackup(w http.ResponseWriter, r *http.Request) {
	if !a.vaultUnlocked() {
		writeErr(w, ErrVaultLocked)
		return
	}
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
	now := time.Now()
	b := backupFile{App: backupAppName, Version: backupVersion, ExportedAt: now.Format(time.RFC3339), Settings: st, Accounts: make([]backupAccount, 0, len(accs))}
	for _, acc := range accs {
		b.Accounts = append(b.Accounts, toBackup(acc))
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		writeErr(w, err)
		return
	}
	dir := filepath.Join(a.dataDir, "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		writeErr(w, err)
		return
	}
	path := filepath.Join(dir, "g-manage-backup-"+now.Format("20060102-150405")+".json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		writeErr(w, fmt.Errorf("写备份文件失败：%w", err))
		return
	}
	revealFile(path)
	writeJSON(w, http.StatusOK, map[string]any{"path": path, "count": len(accs)})
}

// revealFile 在文件管理器里显示刚写好的文件（打不开也不影响导出结果）。
func revealFile(path string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("explorer", filepath.Dir(path))
	case "darwin":
		cmd = exec.Command("open", "-R", path)
	default:
		return
	}
	if err := cmd.Start(); err != nil {
		log.Printf("打开备份所在文件夹失败：%v", err)
		return
	}
	go cmd.Wait()
}

// restoreBackup 导入备份：邮箱不存在的号新建，已有的号只补空着的字段；设置也只补空着的路径、代理和标签颜色。
func (a *App) restoreBackup(w http.ResponseWriter, r *http.Request) {
	var b backupFile
	if err := readJSONLimit(w, r, &b, 64<<20); err != nil {
		writeErr(w, err)
		return
	}
	if b.App != backupAppName || b.Version != backupVersion {
		writeErr(w, errors.New("这不是本程序导出的备份文件"))
		return
	}
	created, updated, unchanged := 0, 0, 0
	var failed []string
	for _, ba := range b.Accounts {
		acc := ba.account()
		if err := acc.normalize(); err != nil {
			failed = append(failed, fmt.Sprintf("%s：%v", ba.Email, err))
			continue
		}
		status, _, _, err := a.upsertImported(acc)
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s：%v", ba.Email, err))
			continue
		}
		switch status {
		case importCreated:
			created++
		case importUpdated:
			updated++
		default:
			unchanged++
		}
	}
	st, err := a.store.GetSettings()
	if err != nil {
		writeErr(w, err)
		return
	}
	if fillSettingsBlanks(&st, b.Settings) {
		if err := a.store.SaveSettings(st); err != nil {
			writeErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"created": created, "updated": updated, "unchanged": unchanged, "failed": failed})
}

// fillSettingsBlanks 只补本机设置里空着的路径和代理，以及缺少的标签颜色。
func fillSettingsBlanks(cur *Settings, b Settings) bool {
	changed := false
	for _, f := range []struct {
		dst *string
		v   string
	}{
		{&cur.ChromePath, b.ChromePath}, {&cur.ChromeUserData, b.ChromeUserData}, {&cur.DefaultProxy, b.DefaultProxy},
		{&cur.IDEPath, b.IDEPath}, {&cur.ClassicPath, b.ClassicPath},
	} {
		if *f.dst == "" && f.v != "" {
			*f.dst = f.v
			changed = true
		}
	}
	for tag, hue := range b.TagColors {
		if _, ok := cur.TagColors[tag]; !ok && validTagHues[hue] {
			if cur.TagColors == nil {
				cur.TagColors = map[string]string{}
			}
			cur.TagColors[tag] = hue
			changed = true
		}
	}
	return changed
}
