package main

// 跨机分享包（.gam）：支持按账号/标签/家庭组灵活勾选、按需剥离敏感凭据或代理、
// 可选口令加密（PBKDF2-HMAC-SHA256 + AES-256-GCM），以及导入前的解密预览与冲突策略选择。
// 分享包自动剥离本机浏览器目录等机器绑定路径，确保 Windows 与 macOS 双向无缝互导。

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	shareKind        = "share"
	shareVersion     = 2
	shareKDF         = "pbkdf2-sha256"
	shareKDFIter     = 210_000
	shareMinKDFIter  = 10_000
	shareMaxKDFIter  = 1_000_000
	shareMaxAvatar   = 512 << 10 // 单个头像上限 512KB
	shareImportFill  = "fill"
	shareImportOver  = "overwrite"
)

var shareAAD = []byte("g-manage:share:v2")

type shareEnvelope struct {
	App        string        `json:"app"`
	Kind       string        `json:"kind,omitempty"`
	Version    int           `json:"version"`
	ExportedAt string        `json:"exported_at"`
	Encrypted  bool          `json:"encrypted"`
	KDF        string        `json:"kdf,omitempty"`
	Iter       int           `json:"iter,omitempty"`
	Salt       string        `json:"salt,omitempty"`
	Nonce      string        `json:"nonce,omitempty"`
	Ciphertext string        `json:"ciphertext,omitempty"`
	Payload    *sharePayload `json:"payload,omitempty"`
}

type shareOptions struct {
	IncludeCredentials bool `json:"include_credentials"`
	IncludeAuth        bool `json:"include_auth"`
	IncludePerks       bool `json:"include_perks"`
	IncludeProxy       bool `json:"include_proxy"`
}

type sharePayload struct {
	Options   shareOptions      `json:"options"`
	TagColors map[string]string `json:"tag_colors,omitempty"`
	Accounts  []shareAccount    `json:"accounts"`
}

// shareAccount 不含 ProfileDir / ChromeProfile 等本机路径字段，跨系统导入后自动使用目标机器自己的独立浏览器目录。
type shareAccount struct {
	Email            string          `json:"email"`
	Note             string          `json:"note,omitempty"`
	Tags             []string        `json:"tags,omitempty"`
	LoginDate        string          `json:"login_date"`
	RiskDays         int             `json:"risk_days"`
	PwdChangedDate   string          `json:"pwd_changed_date,omitempty"`
	Proxy            string          `json:"proxy,omitempty"`
	CreatedAt         int64           `json:"created_at,omitempty"`
	RefreshToken      string          `json:"refresh_token,omitempty"`
	ColabRefreshToken string          `json:"colab_refresh_token,omitempty"`
	Quota             json.RawMessage `json:"quota,omitempty"`
	QuotaAt          int64           `json:"quota_at,omitempty"`
	Password         string          `json:"password,omitempty"`
	TotpSecret       string          `json:"totp_secret,omitempty"`
	PendingPassword  string          `json:"pending_password,omitempty"`
	PreviousPassword string          `json:"previous_password,omitempty"`
	DeviceProfile    json.RawMessage `json:"device_profile,omitempty"`
	Perks            json.RawMessage `json:"perks,omitempty"`
	PerksAt          int64           `json:"perks_at,omitempty"`
	ServiceDisabled  bool            `json:"service_disabled,omitempty"`
	ServiceErrorID   string          `json:"service_error_id,omitempty"`
	AppealAt         int64           `json:"appeal_at,omitempty"`
	AvatarPNG        []byte          `json:"avatar_png,omitempty"`
}

func (sa shareAccount) account(nowDate string, defaultRisk int) Account {
	loginDate := strings.TrimSpace(sa.LoginDate)
	if loginDate == "" || loginDate > nowDate {
		loginDate = nowDate
	}
	pwdChanged := strings.TrimSpace(sa.PwdChangedDate)
	if pwdChanged > nowDate {
		pwdChanged = nowDate
	}
	riskDays := sa.RiskDays
	if riskDays < 0 {
		riskDays = defaultRisk
	}
	return Account{
		Email:            sa.Email,
		Note:             sa.Note,
		Tags:             sa.Tags,
		LoginDate:        loginDate,
		RiskDays:         riskDays,
		PwdChangedDate:   pwdChanged,
		Proxy:            sa.Proxy,
		CreatedAt:         sa.CreatedAt,
		RefreshToken:      sa.RefreshToken,
		ColabRefreshToken: sa.ColabRefreshToken,
		QuotaJSON:         string(sa.Quota),
		QuotaAt:          sa.QuotaAt,
		Password:         sa.Password,
		TotpSecret:       sa.TotpSecret,
		PendingPassword:  sa.PendingPassword,
		PreviousPassword: sa.PreviousPassword,
		DeviceProfile:    string(sa.DeviceProfile),
		PerksJSON:        string(sa.Perks),
		PerksAt:          sa.PerksAt,
		ServiceDisabled:  sa.ServiceDisabled,
		ServiceErrorID:   sa.ServiceErrorID,
		AppealAt:         sa.AppealAt,
	}
}

func encryptSharePayload(p sharePayload, passphrase, exportedAt string) (shareEnvelope, error) {
	plain, err := json.Marshal(p)
	if err != nil {
		return shareEnvelope{}, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return shareEnvelope{}, err
	}
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, shareKDFIter, 32)
	if err != nil {
		return shareEnvelope{}, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return shareEnvelope{}, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return shareEnvelope{}, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return shareEnvelope{}, err
	}
	ct := gcm.Seal(nil, nonce, plain, shareAAD)
	return shareEnvelope{
		App:        backupAppName,
		Kind:       shareKind,
		Version:    shareVersion,
		ExportedAt: exportedAt,
		Encrypted:  true,
		KDF:        shareKDF,
		Iter:       shareKDFIter,
		Salt:       base64.StdEncoding.EncodeToString(salt),
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(ct),
	}, nil
}

type parsedShare struct {
	ExportedAt string
	Encrypted  bool
	FromLegacy bool
	Payload    sharePayload
}

// parseSharePackage 同时兼容 v2 分享包（明文或口令加密）与 v1 本机备份文件。
func parseSharePackage(raw, passphrase string) (out *parsedShare, needsPassphrase bool, exportedAt string, err error) {
	cleaned := bytes.TrimSpace(bytes.TrimPrefix([]byte(raw), []byte("\xef\xbb\xbf")))
	if len(cleaned) == 0 {
		return nil, false, "", errors.New("文件内容为空")
	}

	var head struct {
		App        string `json:"app"`
		Kind       string `json:"kind"`
		Version    int    `json:"version"`
		ExportedAt string `json:"exported_at"`
		Encrypted  bool   `json:"encrypted"`
	}
	if err := json.Unmarshal(cleaned, &head); err != nil {
		return nil, false, "", errors.New("读不懂这个文件，请选择 g-manage 导出的 .gam 或 .json 文件")
	}
	if head.App != backupAppName {
		return nil, false, "", errors.New("这不是 g-manage 导出的分享包或备份文件")
	}

	// 兼容旧版 v1 本机备份文件（自动剥离原机器的 ProfileDir / ChromeProfile）
	if head.Kind == "" && head.Version == backupVersion {
		var b backupFile
		if err := json.Unmarshal(cleaned, &b); err != nil {
			return nil, false, "", errors.New("备份文件格式损坏：" + err.Error())
		}
		p := sharePayload{
			Options: shareOptions{
				IncludeCredentials: true,
				IncludeAuth:        true,
				IncludePerks:       true,
				IncludeProxy:       true,
			},
			TagColors: b.Settings.TagColors,
			Accounts:  make([]shareAccount, 0, len(b.Accounts)),
		}
		for _, ba := range b.Accounts {
			p.Accounts = append(p.Accounts, shareAccount{
				Email:            ba.Email,
				Note:             ba.Note,
				Tags:             ba.Tags,
				LoginDate:        ba.LoginDate,
				RiskDays:         ba.RiskDays,
				PwdChangedDate:   ba.PwdChangedDate,
				Proxy:            ba.Proxy,
				CreatedAt:        ba.CreatedAt,
				RefreshToken:     ba.RefreshToken,
				Password:         ba.Password,
				TotpSecret:       ba.TotpSecret,
				PendingPassword:  ba.PendingPassword,
				PreviousPassword: ba.PreviousPassword,
				DeviceProfile:    ba.DeviceProfile,
				Perks:            ba.Perks,
				ServiceDisabled:  ba.ServiceDisabled,
				ServiceErrorID:   ba.ServiceErrorID,
				AppealAt:         ba.AppealAt,
			})
		}
		return &parsedShare{ExportedAt: b.ExportedAt, FromLegacy: true, Payload: p}, false, b.ExportedAt, nil
	}

	if head.Kind != shareKind || head.Version != shareVersion {
		return nil, false, "", fmt.Errorf("不支持的分享包版本（v%d），请升级两端 g-manage 后再试", head.Version)
	}

	var env shareEnvelope
	if err := json.Unmarshal(cleaned, &env); err != nil {
		return nil, false, "", errors.New("分享包结构损坏：" + err.Error())
	}
	if !env.Encrypted {
		if env.Payload == nil {
			return nil, false, "", errors.New("分享包缺少有效数据载荷")
		}
		return &parsedShare{ExportedAt: env.ExportedAt, Payload: *env.Payload}, false, env.ExportedAt, nil
	}

	if passphrase == "" {
		return nil, true, env.ExportedAt, nil
	}
	if env.KDF != shareKDF || env.Iter < shareMinKDFIter || env.Iter > shareMaxKDFIter {
		return nil, false, env.ExportedAt, errors.New("分享包加密参数不受支持")
	}
	salt, err := base64.StdEncoding.DecodeString(env.Salt)
	if err != nil || len(salt) < 8 {
		return nil, false, env.ExportedAt, errors.New("分享包盐值损坏")
	}
	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil {
		return nil, false, env.ExportedAt, errors.New("分享包随机数损坏")
	}
	ct, err := base64.StdEncoding.DecodeString(env.Ciphertext)
	if err != nil || len(ct) == 0 {
		return nil, false, env.ExportedAt, errors.New("分享包密文损坏")
	}
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, env.Iter, 32)
	if err != nil {
		return nil, false, env.ExportedAt, errors.New("派生密钥失败")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, false, env.ExportedAt, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil || len(nonce) != gcm.NonceSize() {
		return nil, false, env.ExportedAt, errors.New("分享包随机数长度不合法")
	}
	plain, err := gcm.Open(nil, nonce, ct, shareAAD)
	if err != nil {
		return nil, false, env.ExportedAt, errors.New("提取口令不对，或分享包已被篡改")
	}
	var p sharePayload
	if err := json.Unmarshal(plain, &p); err != nil {
		return nil, false, env.ExportedAt, errors.New("解密后数据损坏：" + err.Error())
	}
	return &parsedShare{ExportedAt: env.ExportedAt, Encrypted: true, Payload: p}, false, env.ExportedAt, nil
}

func (a *App) readExportAvatar(acc Account) []byte {
	p := a.avatarPath(acc)
	info, err := os.Stat(p)
	if err != nil || info.IsDir() || info.Size() <= 0 || info.Size() > shareMaxAvatar {
		return nil
	}
	data, err := os.ReadFile(p)
	if err != nil || !strings.HasPrefix(http.DetectContentType(data), "image/") {
		return nil
	}
	return data
}

func (a *App) saveShareAvatar(email string, data []byte, overwrite bool) {
	if len(data) == 0 || len(data) > shareMaxAvatar || !strings.HasPrefix(http.DetectContentType(data), "image/") {
		return
	}
	dst := a.savedAvatarPath(email)
	if !overwrite && fileExists(dst) {
		return
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		log.Printf("创建头像目录失败：%v", err)
		return
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		log.Printf("保存分享包头像 %s 失败：%v", email, err)
	}
}

func safeShareSlug(email string) string {
	local, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(email)), "@")
	var b strings.Builder
	for _, r := range local {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
		if b.Len() >= 20 {
			break
		}
	}
	if b.Len() == 0 {
		return "account"
	}
	return b.String()
}

type shareExportReq struct {
	IDs                []int64 `json:"ids"`
	IncludeCredentials bool    `json:"include_credentials"`
	IncludeAuth        bool    `json:"include_auth"`
	IncludePerks       bool    `json:"include_perks"`
	IncludeProxy       bool    `json:"include_proxy"`
	Passphrase         string  `json:"passphrase"`
}

// exportShare 按勾选的账号与字段生成跨机分享包（.gam），写入 data/exports 并在文件管理器定位。
func (a *App) exportShare(w http.ResponseWriter, r *http.Request) {
	var req shareExportReq
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	all, err := a.store.ListAccounts()
	if err != nil {
		writeErr(w, err)
		return
	}
	if len(all) == 0 {
		writeErr(w, errors.New("当前还没有可导出的账号"))
		return
	}

	var picked []Account
	if len(req.IDs) == 0 {
		picked = all
	} else {
		want := make(map[int64]bool, len(req.IDs))
		for _, id := range req.IDs {
			want[id] = true
		}
		for _, acc := range all {
			if want[acc.ID] {
				picked = append(picked, acc)
			}
		}
	}
	if len(picked) == 0 {
		writeErr(w, errors.New("请先勾选至少 1 个要导出的账号"))
		return
	}

	// 只有勾选了「包含密码与 2FA」且所选账号里确实存有密码时，才要求先验证本机系统登录密码。
	if req.IncludeCredentials {
		hasSecretPwd := false
		for _, acc := range picked {
			if acc.Password != "" || acc.PendingPassword != "" || acc.PreviousPassword != "" {
				hasSecretPwd = true
				break
			}
		}
		if hasSecretPwd && !a.vaultUnlocked() {
			writeErr(w, ErrVaultLocked)
			return
		}
	}

	st, err := a.store.GetSettings()
	if err != nil {
		writeErr(w, err)
		return
	}

	payload := sharePayload{
		Options: shareOptions{
			IncludeCredentials: req.IncludeCredentials,
			IncludeAuth:        req.IncludeAuth,
			IncludePerks:       req.IncludePerks,
			IncludeProxy:       req.IncludeProxy,
		},
		Accounts: make([]shareAccount, 0, len(picked)),
	}

	usedTags := map[string]bool{}
	for _, acc := range picked {
		sa := shareAccount{
			Email:     acc.Email,
			Note:      acc.Note,
			Tags:      acc.Tags,
			LoginDate: acc.LoginDate,
			RiskDays:  acc.RiskDays,
			CreatedAt: acc.CreatedAt,
		}
		for _, t := range acc.Tags {
			usedTags[strings.ToLower(strings.TrimSpace(t))] = true
		}
		if req.IncludeCredentials {
			sa.Password = acc.Password
			sa.TotpSecret = acc.TotpSecret
			sa.PendingPassword = acc.PendingPassword
			sa.PreviousPassword = acc.PreviousPassword
			sa.PwdChangedDate = acc.PwdChangedDate
		}
		if req.IncludeAuth {
			sa.RefreshToken = acc.RefreshToken
			sa.ColabRefreshToken = acc.ColabRefreshToken
			sa.DeviceProfile = rawJSON(acc.DeviceProfile)
			sa.Quota = rawJSON(acc.QuotaJSON)
			sa.QuotaAt = acc.QuotaAt
			sa.ServiceDisabled = acc.ServiceDisabled
			sa.ServiceErrorID = acc.ServiceErrorID
			sa.AppealAt = acc.AppealAt
		}
		if req.IncludePerks {
			sa.Perks = rawJSON(acc.PerksJSON)
			sa.PerksAt = acc.PerksAt
			sa.AvatarPNG = a.readExportAvatar(acc)
		}
		if req.IncludeProxy {
			sa.Proxy = acc.Proxy
		}
		payload.Accounts = append(payload.Accounts, sa)
	}

	if len(st.TagColors) > 0 && len(usedTags) > 0 {
		tc := map[string]string{}
		for tag, hue := range st.TagColors {
			if usedTags[strings.ToLower(tag)] && validTagHues[hue] {
				tc[strings.ToLower(tag)] = hue
			}
		}
		if len(tc) > 0 {
			payload.TagColors = tc
		}
	}

	now := time.Now()
	exportedAt := now.Format(time.RFC3339)
	var env shareEnvelope
	if req.Passphrase != "" {
		env, err = encryptSharePayload(payload, req.Passphrase, exportedAt)
		if err != nil {
			writeErr(w, fmt.Errorf("加密分享包失败：%w", err))
			return
		}
	} else {
		env = shareEnvelope{
			App:        backupAppName,
			Kind:       shareKind,
			Version:    shareVersion,
			ExportedAt: exportedAt,
			Encrypted:  false,
			Payload:    &payload,
		}
	}

	raw, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		writeErr(w, err)
		return
	}
	dir := filepath.Join(a.dataDir, "exports")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		writeErr(w, err)
		return
	}
	label := fmt.Sprintf("%daccounts", len(picked))
	if len(picked) == 1 {
		label = safeShareSlug(picked[0].Email)
	}
	filename := fmt.Sprintf("g-manage-share-%s-%s.gam", label, now.Format("20060102-150405"))
	path := filepath.Join(dir, filename)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		writeErr(w, fmt.Errorf("写入分享包失败：%w", err))
		return
	}
	revealFile(path)
	writeJSON(w, http.StatusOK, map[string]any{
		"path":      path,
		"filename":  filename,
		"count":     len(picked),
		"encrypted": req.Passphrase != "",
	})
}

type sharePreviewAccount struct {
	Email       string   `json:"email"`
	Note        string   `json:"note,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Tier        string   `json:"tier,omitempty"`
	FamilyRole  string   `json:"family_role,omitempty"`
	Exists      bool     `json:"exists"`
	HasPassword bool     `json:"has_password"`
	HasTotp     bool     `json:"has_totp"`
	HasToken    bool     `json:"has_token"`
	HasPerks    bool     `json:"has_perks"`
	HasProxy    bool     `json:"has_proxy"`
	HasAvatar   bool     `json:"has_avatar"`
}

func shareTierAndRole(sa shareAccount) (tier, familyRole string) {
	var p AccountPerks
	if len(sa.Perks) > 0 && json.Unmarshal(sa.Perks, &p) == nil {
		familyRole = p.FamilyRole
		if p.TierOverride != "" {
			tier = strings.ToUpper(p.TierOverride)
		} else if p.WebTier != "" {
			tier = strings.ToUpper(p.WebTier)
		}
	}
	if tier == "" && len(sa.Quota) > 0 {
		var q QuotaInfo
		if json.Unmarshal(sa.Quota, &q) == nil && q.Tier != "" {
			tier = strings.ToUpper(q.Tier)
		}
	}
	return tier, familyRole
}

// previewShare 解密并检查分享包，在真正入库前向用户展示账号清单、能力标记与本机重名冲突数。
func (a *App) previewShare(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Raw        string `json:"raw"`
		Passphrase string `json:"passphrase"`
	}
	if err := readJSONLimit(w, r, &req, 64<<20); err != nil {
		writeErr(w, err)
		return
	}
	parsed, needsPw, exportedAt, err := parseSharePackage(req.Raw, req.Passphrase)
	if err != nil {
		writeErr(w, err)
		return
	}
	if needsPw {
		writeJSON(w, http.StatusOK, map[string]any{
			"needs_passphrase": true,
			"exported_at":      exportedAt,
		})
		return
	}

	localAccs, err := a.store.ListAccounts()
	if err != nil {
		writeErr(w, err)
		return
	}
	localByEmail := make(map[string]bool, len(localAccs)*2)
	for _, acc := range localAccs {
		localByEmail[strings.ToLower(strings.TrimSpace(acc.Email))] = true
		localByEmail[canonicalGmail(acc.Email)] = true
	}

	items := make([]sharePreviewAccount, 0, len(parsed.Payload.Accounts))
	newCount, existingCount := 0, 0
	hasPwd, hasTotp, hasToken, hasPerks, hasProxy := false, false, false, false, false
	seenInPkg := map[string]bool{}

	for _, sa := range parsed.Payload.Accounts {
		email := strings.ToLower(strings.TrimSpace(sa.Email))
		if email == "" {
			continue
		}
		canon := canonicalGmail(email)
		if seenInPkg[canon] {
			continue
		}
		seenInPkg[canon] = true

		exists := localByEmail[email] || localByEmail[canon]
		if exists {
			existingCount++
		} else {
			newCount++
		}
		tier, famRole := shareTierAndRole(sa)
		pw := sa.Password != ""
		totp := sa.TotpSecret != ""
		tok := sa.RefreshToken != "" || sa.ColabRefreshToken != ""
		pk := len(sa.Perks) > 0
		px := sa.Proxy != ""
		if pw {
			hasPwd = true
		}
		if totp {
			hasTotp = true
		}
		if tok {
			hasToken = true
		}
		if pk {
			hasPerks = true
		}
		if px {
			hasProxy = true
		}
		items = append(items, sharePreviewAccount{
			Email:       email,
			Note:        sa.Note,
			Tags:        sa.Tags,
			Tier:        tier,
			FamilyRole:  famRole,
			Exists:      exists,
			HasPassword: pw,
			HasTotp:     totp,
			HasToken:    tok,
			HasPerks:    pk,
			HasProxy:    px,
			HasAvatar:   len(sa.AvatarPNG) > 0,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"needs_passphrase": false,
		"exported_at":      parsed.ExportedAt,
		"encrypted":        parsed.Encrypted,
		"from_legacy":      parsed.FromLegacy,
		"count":            len(items),
		"new_count":        newCount,
		"existing_count":   existingCount,
		"has_passwords":    hasPwd,
		"has_totp":         hasTotp,
		"has_tokens":       hasToken,
		"has_perks":        hasPerks,
		"has_proxies":      hasProxy,
		"accounts":         items,
	})
}

// mergeOverwrittenPerks 在用户显式选择「覆盖更新同名号」时用分享包权益更新本机，
// 同时若本机曾手动锁定账期/档位且分享包对应项为空，予以保留，避免无意冲掉本地手工备注。
func mergeOverwrittenPerks(curRaw, incomingRaw string) string {
	if incomingRaw == "" {
		return curRaw
	}
	if curRaw == "" {
		return incomingRaw
	}
	var curP, incP AccountPerks
	if json.Unmarshal([]byte(curRaw), &curP) != nil || json.Unmarshal([]byte(incomingRaw), &incP) != nil {
		return incomingRaw
	}
	if curP.TierOverride != "" && incP.TierOverride == "" {
		incP.TierOverride = curP.TierOverride
	}
	if curP.BillingManual && !incP.BillingManual && incP.BillingState == "" && incP.RenewalDate == "" {
		incP.BillingManual = true
		incP.BillingState = curP.BillingState
		incP.RenewalDate = curP.RenewalDate
	}
	b, err := json.Marshal(incP)
	if err != nil {
		return incomingRaw
	}
	return string(b)
}

// overwriteShareFields 把分享包 b 中非空的字段覆盖到已有的本机账号 cur 上（不动本机浏览器目录）。
func overwriteShareFields(cur *Account, b Account) bool {
	changed := false
	setStr := func(dst *string, v string) {
		if v != "" && *dst != v {
			*dst = v
			changed = true
		}
	}
	setStr(&cur.Note, b.Note)
	setStr(&cur.LoginDate, b.LoginDate)
	if b.RiskDays > 0 && cur.RiskDays != b.RiskDays {
		cur.RiskDays = b.RiskDays
		changed = true
	}
	setStr(&cur.PwdChangedDate, b.PwdChangedDate)
	setStr(&cur.Proxy, b.Proxy)
	setStr(&cur.RefreshToken, b.RefreshToken)
	setStr(&cur.ColabRefreshToken, b.ColabRefreshToken)
	setStr(&cur.Password, b.Password)
	setStr(&cur.TotpSecret, b.TotpSecret)
	setStr(&cur.PendingPassword, b.PendingPassword)
	setStr(&cur.PreviousPassword, b.PreviousPassword)
	setStr(&cur.DeviceProfile, b.DeviceProfile)

	if len(b.Tags) > 0 {
		merged, err := normalizeTags(append(append([]string{}, b.Tags...), cur.Tags...))
		if err != nil {
			merged = b.Tags
		}
		if encodeTags(cur.Tags) != encodeTags(merged) {
			cur.Tags = merged
			changed = true
		}
	}
	if b.QuotaJSON != "" && (cur.QuotaJSON == "" || b.QuotaAt >= cur.QuotaAt) {
		if cur.QuotaJSON != b.QuotaJSON || cur.QuotaAt != b.QuotaAt {
			cur.QuotaJSON = b.QuotaJSON
			cur.QuotaAt = b.QuotaAt
			cur.QuotaError = ""
			changed = true
		}
	}
	if b.PerksJSON != "" {
		nextPerks := mergeOverwrittenPerks(cur.PerksJSON, b.PerksJSON)
		nextAt := cur.PerksAt
		if b.PerksAt > nextAt {
			nextAt = b.PerksAt
		}
		if cur.PerksJSON != nextPerks || cur.PerksAt != nextAt {
			cur.PerksJSON = nextPerks
			cur.PerksAt = nextAt
			changed = true
		}
	}
	if b.ServiceDisabled && !cur.ServiceDisabled {
		cur.ServiceDisabled = true
		cur.ServiceErrorID = b.ServiceErrorID
		cur.AppealAt = b.AppealAt
		changed = true
	}
	return changed
}

// importShare 执行分享包导入：支持仅导入勾选子集，以及 fill（仅补空白）与 overwrite（覆盖非空项）两种同名策略。
func (a *App) importShare(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Raw        string   `json:"raw"`
		Passphrase string   `json:"passphrase"`
		Emails     []string `json:"emails"` // 非空时只导入勾选的邮箱
		Mode       string   `json:"mode"`   // "fill"（默认）| "overwrite"
	}
	if err := readJSONLimit(w, r, &req, 64<<20); err != nil {
		writeErr(w, err)
		return
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = shareImportFill
	}
	if mode != shareImportFill && mode != shareImportOver {
		writeErr(w, errors.New("冲突处理模式只能是 fill 或 overwrite"))
		return
	}

	parsed, needsPw, _, err := parseSharePackage(req.Raw, req.Passphrase)
	if err != nil {
		writeErr(w, err)
		return
	}
	if needsPw {
		writeErr(w, errors.New("这个分享包设了提取口令，请先输入口令解密"))
		return
	}

	st, err := a.store.GetSettings()
	if err != nil {
		writeErr(w, err)
		return
	}
	localAccs, err := a.store.ListAccounts()
	if err != nil {
		writeErr(w, err)
		return
	}
	idByEmail := make(map[string]int64, len(localAccs)*2)
	for _, acc := range localAccs {
		idByEmail[strings.ToLower(strings.TrimSpace(acc.Email))] = acc.ID
		idByEmail[canonicalGmail(acc.Email)] = acc.ID
	}

	var allow map[string]bool
	if req.Emails != nil {
		allow = make(map[string]bool, len(req.Emails)*2)
		for _, em := range req.Emails {
			clean := strings.ToLower(strings.TrimSpace(em))
			if clean != "" {
				allow[clean] = true
				allow[canonicalGmail(clean)] = true
			}
		}
		if len(allow) == 0 {
			writeErr(w, errors.New("请至少勾选 1 个要导入的账号"))
			return
		}
	}

	nowDate := today()
	created, updated, unchanged := 0, 0, 0
	var failed []string
	var familyReconcile []Account
	importedTags := map[string]bool{}
	seenInPkg := map[string]bool{}

	for _, sa := range parsed.Payload.Accounts {
		rawEmail := strings.ToLower(strings.TrimSpace(sa.Email))
		canon := canonicalGmail(rawEmail)
		if allow != nil && !allow[rawEmail] && !allow[canon] {
			continue
		}
		if seenInPkg[canon] {
			continue
		}
		seenInPkg[canon] = true

		acc := sa.account(nowDate, st.DefaultRiskDays)
		if err := acc.normalize(); err != nil {
			failed = append(failed, fmt.Sprintf("%s：%v", sa.Email, err))
			continue
		}

		matchID := idByEmail[acc.Email]
		if matchID == 0 {
			matchID = idByEmail[canon]
		}
		mergeFn := func(cur *Account) bool {
			if mode == shareImportOver {
				return overwriteShareFields(cur, acc)
			}
			return fillBlanks(cur, acc)
		}
		status, saved, err := a.store.UpsertShareAccount(acc, matchID, mergeFn)
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s：%v", sa.Email, err))
			continue
		}

		idByEmail[saved.Email] = saved.ID
		idByEmail[canonicalGmail(saved.Email)] = saved.ID
		for _, t := range saved.Tags {
			importedTags[strings.ToLower(strings.TrimSpace(t))] = true
		}
		if len(sa.AvatarPNG) > 0 {
			a.saveShareAvatar(saved.Email, sa.AvatarPNG, status == importCreated || mode == shareImportOver)
		}
		if saved.PerksJSON != "" && (status == importCreated || status == importUpdated) {
			familyReconcile = append(familyReconcile, saved)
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

	// 同步分享包携带的标签配色（仅补本机尚未自定义配色的标签，或覆盖模式且本机未设时写入）
	if len(parsed.Payload.TagColors) > 0 && len(importedTags) > 0 {
		tagChanged := false
		for tag, hue := range parsed.Payload.TagColors {
			key := strings.ToLower(strings.TrimSpace(tag))
			if !importedTags[key] || !validTagHues[hue] {
				continue
			}
			if _, exists := st.TagColors[key]; !exists {
				if st.TagColors == nil {
					st.TagColors = map[string]string{}
				}
				st.TagColors[key] = hue
				tagChanged = true
			}
		}
		if tagChanged {
			_ = a.store.SaveSettings(st)
		}
	}

	// 对带家庭组关系的导入账号自动对账本机主子号双向链接
	for _, saved := range familyReconcile {
		a.reconcileFamilyLinks(saved)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"created":   created,
		"updated":   updated,
		"unchanged": unchanged,
		"failed":    failed,
	})
}

type exportRTReq struct {
	IDs []int64 `json:"ids"`
}

// exportRT 将所选账号按「邮箱----密码----2FA密钥----RefreshToken」逐行拼好返回前端写入剪贴板（不生成本地文件）。
func (a *App) exportRT(w http.ResponseWriter, r *http.Request) {
	var req exportRTReq
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if len(req.IDs) == 0 {
		writeErr(w, errors.New("请先在列表勾选要复制的账号"))
		return
	}

	all, err := a.store.ListAccounts()
	if err != nil {
		writeErr(w, err)
		return
	}
	byID := make(map[int64]Account, len(all))
	for _, acc := range all {
		byID[acc.ID] = acc
	}

	seen := make(map[int64]bool, len(req.IDs))
	picked := make([]Account, 0, len(req.IDs))
	for _, id := range req.IDs {
		if id <= 0 || seen[id] {
			continue
		}
		if acc, ok := byID[id]; ok {
			seen[id] = true
			picked = append(picked, acc)
		}
	}
	if len(picked) == 0 {
		writeErr(w, errors.New("请先在列表勾选至少 1 个有效账号"))
		return
	}

	needVault := false
	for _, acc := range picked {
		if acc.Password != "" || acc.TotpSecret != "" {
			needVault = true
			break
		}
	}
	if needVault && !a.vaultUnlocked() {
		writeErr(w, ErrVaultLocked)
		return
	}

	lines := make([]string, 0, len(picked))
	for _, acc := range picked {
		lines = append(lines, fmt.Sprintf("%s----%s----%s----%s", acc.Email, acc.Password, acc.TotpSecret, acc.RefreshToken))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count":   len(picked),
		"content": strings.Join(lines, "\n"),
	})
}
