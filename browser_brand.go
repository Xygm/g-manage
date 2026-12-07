package main

// 独立浏览器窗口身份烙印：
// 多开多个 Google 账号的独立 Chrome 窗口时，自动为每个窗口注入与列表头像同色系的专属标题栏/标签栏主题色，
// 并在地址栏正下方常驻置顶一枚只读身份签（● 邮箱 [档位 · 锁区 · 家庭角色]），一眼区分窗口防误操作。
// 仅在独立浏览器未运行时无损合并写入 Default/Preferences 与 Default/Bookmarks，绝不动日常 Chrome 资料与用户已有书签。

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

const gamIdentityBookmarkGUID = "00000000-0000-4000-8000-676d616e6167"

// 与前端 Avatar 组件（ui/display.tsx）保持完全相同的 8 组色相顺序与哈希算法，使浏览器边框色与列表头像颜色一一呼应。
var browserIdentityColors = [8]uint32{
	0xFF5B8DEF, // 海蓝
	0xFF9B6CF0, // 鸢尾紫
	0xFF2FB37A, // 翡翠绿
	0xFFE8A23A, // 琥珀黄
	0xFFE2637B, // 珊瑚红
	0xFF2BB3C8, // 青碧
	0xFFEF7D3C, // 暖橙
	0xFF6474E5, // 靛青
}

// 与上述 8 组色相一一对应的系统原生彩色圆标，使 Windows 任务栏按钮与 Alt+Tab 缩略图直接带颜色区分。
var browserIdentityDots = [8]string{
	"🔵",
	"🟣",
	"🟢",
	"🟡",
	"🔴",
	"🟦",
	"🟠",
	"🔷",
}

func browserIdentityIndex(email string) int {
	var h uint32
	for _, r := range email {
		h = h*31 + uint32(r)
	}
	return int(h % uint32(len(browserIdentityColors)))
}

func browserThemeARGB(email string) uint32 {
	return browserIdentityColors[browserIdentityIndex(email)]
}

func browserThemeSkColor(email string) int32 {
	return int32(browserThemeARGB(email))
}

// encodeSavedLocalTheme 生成 Chrome 125+ ThemeService 优先读取的 SavedLocalTheme Protobuf（Base64），
// 防止已有资料目录中的默认 "CAAQAEgB" 在启动时把 user_color2 覆盖回系统默认灰白主题。
func encodeSavedLocalTheme(argb uint32) string {
	var colorVarint [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(colorVarint[:], uint64(argb))
	sub := make([]byte, 0, 1+n+2)
	sub = append(sub, 0x08) // UserColorTheme.color (field 1, varint)
	sub = append(sub, colorVarint[:n]...)
	sub = append(sub, 0x10, 0x02) // UserColorTheme.browser_color_variant = TONAL_SPOT (2)

	msg := make([]byte, 0, 6+len(sub)+2)
	msg = append(msg, 0x08, 0x00, 0x10, 0x00) // color_scheme=0, follow_device=0
	msg = append(msg, 0x3a, byte(len(sub)))   // user_color_theme (field 7)
	msg = append(msg, sub...)
	msg = append(msg, 0x48, 0x01) //SavedLocalTheme tail flag
	return base64.StdEncoding.EncodeToString(msg)
}

func accountTierLabel(acc Account) (tierLabel string, hasPerks bool, p AccountPerks) {
	hasPerks = acc.PerksJSON != "" && json.Unmarshal([]byte(acc.PerksJSON), &p) == nil
	tier := ""
	if hasPerks {
		if p.TierOverride != "" {
			tier = strings.ToUpper(p.TierOverride)
		} else if p.WebTier != "" {
			tier = strings.ToUpper(p.WebTier)
		}
	}
	if tier == "" && acc.QuotaJSON != "" {
		var q QuotaInfo
		if json.Unmarshal([]byte(acc.QuotaJSON), &q) == nil && q.Tier != "" {
			tier = strings.ToUpper(q.Tier)
		}
	}
	switch tier {
	case "ULTRA_20X":
		tierLabel = "Ultra 20x"
	case "ULTRA_5X":
		tierLabel = "Ultra 5x"
	case "ULTRA":
		tierLabel = "Ultra"
	case "PRO":
		tierLabel = "Pro"
	}
	return tierLabel, hasPerks, p
}

// buildBrowserWindowName 生成传给 --window-name 的紧凑身份标题，
// 让 Windows 任务栏按钮（仅显示前 ~18 个字符）与 Alt+Tab 缩略图直接显示「彩色圆点 + 邮箱前缀 + 档位/备注」，而非千篇一律的「Google 账号」。
func buildBrowserWindowName(acc Account) string {
	dot := browserIdentityDots[browserIdentityIndex(acc.Email)]
	shortEmail := acc.Email
	if before, after, ok := strings.Cut(acc.Email, "@"); ok && strings.EqualFold(after, "gmail.com") && before != "" {
		shortEmail = before
	}
	parts := []string{dot + " " + shortEmail}
	tierLabel, _, _ := accountTierLabel(acc)
	if tierLabel != "" {
		parts = append(parts, tierLabel)
	}
	if note := strings.TrimSpace(acc.Note); note != "" {
		runes := []rune(note)
		if len(runes) > 10 {
			note = string(runes[:10]) + "…"
		}
		parts = append(parts, note)
	}
	return strings.Join(parts, " · ")
}

func buildBrowserIdentityTitle(acc Account) string {
	var meta []string
	tierLabel, hasPerks, p := accountTierLabel(acc)
	if tierLabel != "" {
		meta = append(meta, tierLabel)
	}

	if hasPerks {
		if p.AccountRegion != "" {
			meta = append(meta, strings.ToUpper(p.AccountRegion))
		}
		switch p.FamilyRole {
		case "manager":
			meta = append(meta, "车头")
		case "member":
			meta = append(meta, "家庭成员")
		}
	}

	if note := strings.TrimSpace(acc.Note); note != "" {
		runes := []rune(note)
		if len(runes) > 12 {
			note = string(runes[:12]) + "…"
		}
		meta = append(meta, note)
	}

	if len(meta) == 0 {
		return "● 当前账号：" + acc.Email
	}
	return "● " + acc.Email + "  [" + strings.Join(meta, " · ") + "]"
}

func ensureSubMap(parent map[string]any, key string) map[string]any {
	if sub, ok := parent[key].(map[string]any); ok && sub != nil {
		return sub
	}
	sub := map[string]any{}
	parent[key] = sub
	return sub
}

func writeJSONAtomic(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".gam-tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func jsonIntEquals(v any, want int32) bool {
	switch n := v.(type) {
	case float64:
		return int64(n) == int64(want) && float64(want) == n
	case int32:
		return n == want
	case int:
		return int64(n) == int64(want)
	case int64:
		return n == int64(want)
	}
	return false
}

// stampBrowserIdentity 在独立浏览器未运行时幂等写入主题色、资料名与常驻书签栏身份签（内容一致时零写盘，失败静默，绝不阻塞打开浏览器）。
func stampBrowserIdentity(userDataDir string, acc Account) error {
	if userDataDir == "" || acc.ChromeProfile != "" || chromeRunning(userDataDir) {
		return nil
	}
	defaultDir := filepath.Join(userDataDir, "Default")
	if err := os.MkdirAll(defaultDir, 0o755); err != nil {
		return err
	}

	// 1. 合并写入 Default/Preferences：开启常驻书签栏、资料名称与专属颜色主题（已一致则跳过重写）
	prefsPath := filepath.Join(defaultDir, "Preferences")
	prefs := map[string]any{}
	hasPrefsFile := false
	if raw, err := os.ReadFile(prefsPath); err == nil && len(raw) > 0 {
		if json.Unmarshal(raw, &prefs) == nil {
			hasPrefsFile = true
		} else {
			prefs = map[string]any{}
		}
	}
	argb := browserThemeARGB(acc.Email)
	skColor := int32(argb)
	savedTheme := encodeSavedLocalTheme(argb)

	bmBar := ensureSubMap(prefs, "bookmark_bar")
	prof := ensureSubMap(prefs, "profile")
	browserMap := ensureSubMap(prefs, "browser")
	themeMap := ensureSubMap(browserMap, "theme")
	autoGen := ensureSubMap(prefs, "autogenerated")
	autoTheme := ensureSubMap(autoGen, "theme")

	prefsMatch := hasPrefsFile &&
		bmBar["show_on_all_tabs"] == true &&
		prof["name"] == acc.Email &&
		jsonIntEquals(themeMap["user_color2"], skColor) &&
		jsonIntEquals(themeMap["color_variant2"], 1) &&
		themeMap["follows_system_colors"] == false &&
		themeMap["saved_local_theme"] == savedTheme &&
		jsonIntEquals(autoTheme["color"], skColor)

	if !prefsMatch {
		bmBar["show_on_all_tabs"] = true
		prof["name"] = acc.Email
		themeMap["user_color2"] = skColor
		themeMap["color_variant2"] = 1 // TonalSpot
		themeMap["follows_system_colors"] = false
		themeMap["saved_local_theme"] = savedTheme
		autoTheme["color"] = skColor
		if err := writeJSONAtomic(prefsPath, prefs); err != nil {
			return err
		}
	}

	// 1b. 若已存在 Local State，同步更新 Default 资料的颜色种子与名称（已一致则跳过重写）
	localStatePath := filepath.Join(userDataDir, "Local State")
	if rawLS, err := os.ReadFile(localStatePath); err == nil && len(rawLS) > 0 {
		ls := map[string]any{}
		if json.Unmarshal(rawLS, &ls) == nil {
			if pMap, ok := ls["profile"].(map[string]any); ok {
				if icMap, ok := pMap["info_cache"].(map[string]any); ok {
					if defMap, ok := icMap["Default"].(map[string]any); ok {
						lsMatch := jsonIntEquals(defMap["profile_color_seed"], skColor) &&
							jsonIntEquals(defMap["profile_highlight_color"], skColor) &&
							jsonIntEquals(defMap["default_avatar_fill_color"], skColor) &&
							defMap["name"] == acc.Email &&
							defMap["is_using_default_name"] == false
						if !lsMatch {
							defMap["profile_color_seed"] = skColor
							defMap["profile_highlight_color"] = skColor
							defMap["default_avatar_fill_color"] = skColor
							defMap["name"] = acc.Email
							defMap["is_using_default_name"] = false
							_ = writeJSONAtomic(localStatePath, ls)
						}
					}
				}
			}
		}
	}

	// 2. 合并写入 Default/Bookmarks：在书签栏第 1 位维护唯一身份签（已一致则跳过重写并保留 Chrome 已算好的 checksum）
	bmPath := filepath.Join(defaultDir, "Bookmarks")
	bmDoc := map[string]any{}
	hasBmFile := false
	if raw, err := os.ReadFile(bmPath); err == nil && len(raw) > 0 {
		if json.Unmarshal(raw, &bmDoc) == nil {
			hasBmFile = true
		} else {
			bmDoc = map[string]any{}
		}
	}

	wantTitle := buildBrowserIdentityTitle(acc)
	if hasBmFile {
		if rootsMap, ok := bmDoc["roots"].(map[string]any); ok {
			if barMap, ok := rootsMap["bookmark_bar"].(map[string]any); ok {
				if existing, ok := barMap["children"].([]any); ok && len(existing) > 0 {
					first, ok0 := existing[0].(map[string]any)
					dup := false
					for _, item := range existing[1:] {
						if m, ok := item.(map[string]any); ok && m["guid"] == gamIdentityBookmarkGUID {
							dup = true
							break
						}
					}
					if ok0 && !dup &&
						first["guid"] == gamIdentityBookmarkGUID &&
						first["name"] == wantTitle &&
						first["url"] == "https://myaccount.google.com/" {
						return nil
					}
				}
			}
		}
	}

	// 删除旧 checksum，让 Chrome 启动时按新书签树自动重算校验和而不会回滚
	delete(bmDoc, "checksum")
	if _, ok := bmDoc["version"]; !ok {
		bmDoc["version"] = 1
	}
	roots := ensureSubMap(bmDoc, "roots")
	barNode := ensureSubMap(roots, "bookmark_bar")
	if _, ok := barNode["guid"]; !ok {
		barNode["guid"] = "00000000-0000-4000-a000-000000000004"
	}
	if _, ok := barNode["id"]; !ok {
		barNode["id"] = "1"
	}
	if _, ok := barNode["name"]; !ok {
		barNode["name"] = "Bookmarks bar"
	}
	barNode["type"] = "folder"

	for k, meta := range map[string][2]string{
		"other":  {"2", "00000000-0000-4000-a000-000000000005"},
		"synced": {"3", "00000000-0000-4000-a000-000000000006"},
	} {
		node := ensureSubMap(roots, k)
		if _, ok := node["id"]; !ok {
			node["id"] = meta[0]
		}
		if _, ok := node["guid"]; !ok {
			node["guid"] = meta[1]
		}
		if _, ok := node["type"]; !ok {
			node["type"] = "folder"
		}
		if _, ok := node["children"]; !ok {
			node["children"] = []any{}
		}
	}

	badgeItem := map[string]any{
		"date_added": "13350000000000000",
		"guid":       gamIdentityBookmarkGUID,
		"id":         "900001",
		"name":       wantTitle,
		"type":       "url",
		"url":        "https://myaccount.google.com/",
	}

	var kept []any
	if existing, ok := barNode["children"].([]any); ok {
		for _, item := range existing {
			if m, ok := item.(map[string]any); ok && m["guid"] == gamIdentityBookmarkGUID {
				continue
			}
			kept = append(kept, item)
		}
	}
	barNode["children"] = append([]any{badgeItem}, kept...)

	return writeJSONAtomic(bmPath, bmDoc)
}
