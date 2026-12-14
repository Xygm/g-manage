package main

// Colab A100 零注入安全辅助模块：
// 1. 仅复用 a.launchFor 打开完全干净的独立 Chrome（绝不挂 --remote-debugging-port / --enable-automation，绝不注入页面自动点击）；
// 2. 管理常用 Google Colab Notebook 书签（colab_bookmarks 表）；
// 3. 生成带官方 metadata.colab.gpuType / machine_shape 的合规断点续训 .ipynb 模板（强制拦截内网穿透 / SSH 等高危封号指令）；
// 4. 提供单号关闭浏览器后的极速只读 /tun/m/ccu-info 余额与燃烧速率刷新。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	colabGPUA100 = "A100"
	colabGPUH100 = "H100"
	colabGPUG4   = "G4"
	colabGPUL4   = "L4"
	colabGPUT4   = "T4"

	colabHomeURL     = "https://colab.research.google.com/"
	colabCreateURL   = "https://colab.research.google.com/#create=true"
	colabSignupEnURL = "https://colab.research.google.com/signup?hl=en"
	colabHost        = "colab.research.google.com"

	maxColabBookmarkNameRunes  = 48
	maxColabBookmarkURLLen     = 1024
	maxColabBookmarks          = 50
	maxColabNotebookNameRunes  = 64
	maxColabCheckpointDirRunes = 64
	maxColabCustomCodeRunes    = 8000
	defaultColabCheckpointDir  = "colab_checkpoints"

	colabQuickSyncTimeout = 25 * time.Second
	colabSettleDelay      = 1200 * time.Millisecond
	colabBrowserOpenErr   = "该号独立浏览器正开着，为防风控不挂载调试端口；关窗后可刷新最新 CU，或直接点击数值手动修改"
)

var (
	errColabBookmarkNotFound = errors.New("Colab 书签不存在")

	// 参考 Google Colab 官方当前公开/实测每小时计算单元消耗率（CU/h），用于前后端一致的续航估算。
	colabGPURateCUPerHour = map[string]float64{
		colabGPUH100: 21.16,
		colabGPUA100: 13.08,
		colabGPUG4:   5.40,
		colabGPUL4:   4.82,
		colabGPUT4:   1.96,
	}

	// 高危封号穿透/滥用特征词：命中即拦截，保护付费账号免遭 Colab 滥用封禁。
	forbiddenColabPatterns = []string{
		"cloudflared",
		"trycloudflare",
		"ngrok",
		"colab-ssh",
		"openssh-server",
		"sshd",
		"frpc",
		"tailscale",
		"localtunnel",
		"bore.pub",
		"chisel",
		"xmrig",
	}

	// 测试钩子：单测中可桩化避免弹出系统文件管理器或真实 Chrome 窗口。
	revealColabFileFn    = revealFile
	launchColabBrowserFn func(*App, Account, string) (string, error)
)

type ColabBookmark struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	URL       string `json:"url"`
	GPU       string `json:"gpu"`
	HighRAM   bool   `json:"high_ram"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

type colabBookmarkRequest struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	GPU     string `json:"gpu"`
	HighRAM *bool  `json:"high_ram,omitempty"`
}

type colabOpenRequest struct {
	BookmarkID int64  `json:"bookmark_id"`
	URL        string `json:"url"`
	CreateNew  bool   `json:"create_new"`
}

type colabNotebookExportRequest struct {
	Name          string `json:"name"`
	GPU           string `json:"gpu"`
	HighRAM       *bool  `json:"high_ram,omitempty"`
	MountDrive    *bool  `json:"mount_drive,omitempty"`
	CheckpointDir string `json:"checkpoint_dir"`
	CustomCode    string `json:"custom_code"`
	Reveal        bool   `json:"reveal"`
	OpenAccountID int64  `json:"open_account_id"`
}

type colabNotebookExportResponse struct {
	Path     string `json:"path"`
	Filename string `json:"filename"`
	GPU      string `json:"gpu"`
	HighRAM  bool   `json:"high_ram"`
	Warning  string `json:"warning,omitempty"`
}

func (a *App) registerColabRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/colab/bookmarks", a.listColabBookmarksHandler)
	mux.HandleFunc("POST /api/colab/bookmarks", a.createColabBookmarkHandler)
	mux.HandleFunc("PUT /api/colab/bookmarks/{id}", a.updateColabBookmarkHandler)
	mux.HandleFunc("DELETE /api/colab/bookmarks/{id}", a.deleteColabBookmarkHandler)
	mux.HandleFunc("POST /api/colab/notebook/export", a.exportColabNotebookHandler)
	mux.HandleFunc("POST /api/accounts/{id}/colab/open", a.openAccountColabHandler)
	mux.HandleFunc("POST /api/accounts/{id}/colab/refresh", a.refreshOneAccountColabHandler)
	mux.HandleFunc("POST /api/accounts/{id}/colab/authorize", a.authorizeAccountColabHandler)
	mux.HandleFunc("GET /api/colab/sessions", a.listColabSessionsHandler)
	mux.HandleFunc("POST /api/colab/sessions/start", a.startColabSessionHandler)
	mux.HandleFunc("PUT /api/colab/sessions/{id}/cells", a.saveColabCellsHandler)
	mux.HandleFunc("POST /api/colab/sessions/{id}/run-cell", a.runColabCellHandler)
	mux.HandleFunc("POST /api/colab/sessions/{id}/interrupt", a.interruptColabSessionHandler)
	mux.HandleFunc("POST /api/colab/sessions/{id}/stop", a.stopColabSessionHandler)
	mux.HandleFunc("POST /api/colab/sessions/{id}/exec", a.execColabSessionHandler)
	mux.HandleFunc("POST /api/colab/sessions/{id}/inspect", a.inspectColabSessionHandler)
	mux.HandleFunc("POST /api/colab/sessions/{id}/switch-runtime", a.switchColabRuntimeEndpointHandler)
	mux.HandleFunc("POST /api/colab/sessions/{id}/input", a.submitColabSessionInputHandler)
	mux.HandleFunc("POST /api/colab/sessions/{id}/release-runtime", a.releaseColabRuntimeEndpointHandler)
	mux.HandleFunc("POST /api/colab/sessions/{id}/open-browser", a.openColabSessionBrowserHandler)
	mux.HandleFunc("DELETE /api/colab/sessions/{id}", a.deleteColabSessionHandler)
}

func (a *App) launchColabBrowser(acc Account, targetURL string) (string, error) {
	if launchColabBrowserFn != nil {
		return launchColabBrowserFn(a, acc, targetURL)
	}
	return a.launchFor(acc, targetURL)
}

/* ───────── 参数校验与防封合规检查 ───────── */

func normalizeColabGPU(raw string) (string, error) {
	gpu := strings.ToUpper(strings.TrimSpace(raw))
	if gpu == "" {
		return colabGPUA100, nil
	}
	if _, ok := colabGPURateCUPerHour[gpu]; !ok {
		return "", errors.New("目标 GPU 只能是 A100 / H100 / G4 / L4 / T4")
	}
	return gpu, nil
}

// validateColabBookmarkURL 仅放行官方 https://colab.research.google.com/... 链接，拒绝命令参数与非官方域名。
func validateColabBookmarkURL(raw string) (string, error) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return "", errors.New("Colab 链接不能为空")
	}
	if strings.HasPrefix(cleaned, "-") {
		return "", errors.New("Colab 链接格式不合法")
	}
	if len(cleaned) > maxColabBookmarkURLLen {
		return "", fmt.Errorf("Colab 链接不能超过 %d 个字符", maxColabBookmarkURLLen)
	}
	u, err := url.Parse(cleaned)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return "", errors.New("仅支持 https://colab.research.google.com/ 官方链接")
	}
	if !strings.EqualFold(u.Hostname(), colabHost) {
		return "", errors.New("仅允许保存 colab.research.google.com 官方域名链接")
	}
	return u.String(), nil
}

// checkColabCodeSafety 拦截高危封号穿透/SSH/挖矿指令，守住防封红线。
func checkColabCodeSafety(code string) error {
	if len([]rune(code)) > maxColabCustomCodeRunes {
		return fmt.Errorf("自定义代码不能超过 %d 个字符", maxColabCustomCodeRunes)
	}
	low := strings.ToLower(code)
	for _, pat := range forbiddenColabPatterns {
		if strings.Contains(low, pat) {
			return fmt.Errorf(
				"为保护账号免遭 Colab 滥用封禁，禁止在模板中包含内网穿透或 SSH 服务指令（命中 %q）；请改用 Google Drive 断点续训或官方 VS Code Colab 扩展",
				pat,
			)
		}
	}
	return nil
}

func normalizeColabBookmarkInput(req colabBookmarkRequest) (ColabBookmark, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return ColabBookmark{}, errors.New("书签名称不能为空")
	}
	if len([]rune(name)) > maxColabBookmarkNameRunes {
		return ColabBookmark{}, fmt.Errorf("书签名称不能超过 %d 个字", maxColabBookmarkNameRunes)
	}
	safeURL, err := validateColabBookmarkURL(req.URL)
	if err != nil {
		return ColabBookmark{}, err
	}
	gpu, err := normalizeColabGPU(req.GPU)
	if err != nil {
		return ColabBookmark{}, err
	}
	highRAM := true
	if req.HighRAM != nil {
		highRAM = *req.HighRAM
	}
	return ColabBookmark{
		Name:    name,
		URL:     safeURL,
		GPU:     gpu,
		HighRAM: highRAM,
	}, nil
}

func normalizeColabCheckpointDir(raw string) (string, error) {
	dir := strings.TrimSpace(strings.ReplaceAll(raw, `\`, "/"))
	dir = strings.Trim(dir, "/")
	if dir == "" {
		return defaultColabCheckpointDir, nil
	}
	if len([]rune(dir)) > maxColabCheckpointDirRunes {
		return "", fmt.Errorf("云盘 Checkpoint 目录名不能超过 %d 个字符", maxColabCheckpointDirRunes)
	}
	if strings.Contains(dir, "..") {
		return "", errors.New("云盘 Checkpoint 目录名不能包含 ..")
	}
	for _, r := range dir {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '_' || r == '-' || r == '/' || r == '.'
		if !ok {
			return "", errors.New("云盘 Checkpoint 目录名仅支持字母、数字、下划线、短横线、点与 /")
		}
	}
	return dir, nil
}

/* ───────── Store 书签持久化 ───────── */

func scanColabBookmark(row interface{ Scan(...any) error }) (ColabBookmark, error) {
	var b ColabBookmark
	var highRAM int
	err := row.Scan(&b.ID, &b.Name, &b.URL, &b.GPU, &highRAM, &b.CreatedAt, &b.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ColabBookmark{}, errColabBookmarkNotFound
	}
	b.HighRAM = highRAM != 0
	return b, err
}

func (s *Store) ListColabBookmarks() ([]ColabBookmark, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT id, name, url, gpu, high_ram, created_at, updated_at FROM colab_bookmarks ORDER BY updated_at DESC, id DESC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ColabBookmark, 0)
	for rows.Next() {
		b, err := scanColabBookmark(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) GetColabBookmark(id int64) (ColabBookmark, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return scanColabBookmark(s.db.QueryRow(
		`SELECT id, name, url, gpu, high_ram, created_at, updated_at FROM colab_bookmarks WHERE id = ?`, id,
	))
}

func (s *Store) CreateColabBookmark(b ColabBookmark) (ColabBookmark, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return ColabBookmark{}, err
	}
	defer tx.Rollback()

	var count int
	if err := tx.QueryRow(`SELECT COUNT(1) FROM colab_bookmarks`).Scan(&count); err != nil {
		return ColabBookmark{}, err
	}
	if count >= maxColabBookmarks {
		return ColabBookmark{}, fmt.Errorf("最多保存 %d 条 Colab 书签", maxColabBookmarks)
	}
	now := time.Now().Unix()
	highRAM := 0
	if b.HighRAM {
		highRAM = 1
	}
	res, err := tx.Exec(
		`INSERT INTO colab_bookmarks (name, url, gpu, high_ram, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		b.Name, b.URL, b.GPU, highRAM, now, now,
	)
	if err != nil {
		return ColabBookmark{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return ColabBookmark{}, err
	}
	if err := tx.Commit(); err != nil {
		return ColabBookmark{}, err
	}
	b.ID, b.CreatedAt, b.UpdatedAt = id, now, now
	return b, nil
}

func (s *Store) UpdateColabBookmark(id int64, b ColabBookmark) (ColabBookmark, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	highRAM := 0
	if b.HighRAM {
		highRAM = 1
	}
	res, err := s.db.Exec(
		`UPDATE colab_bookmarks SET name = ?, url = ?, gpu = ?, high_ram = ?, updated_at = ? WHERE id = ?`,
		b.Name, b.URL, b.GPU, highRAM, now, id,
	)
	if err != nil {
		return ColabBookmark{}, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ColabBookmark{}, errColabBookmarkNotFound
	}
	return scanColabBookmark(s.db.QueryRow(
		`SELECT id, name, url, gpu, high_ram, created_at, updated_at FROM colab_bookmarks WHERE id = ?`, id,
	))
}

func (s *Store) DeleteColabBookmark(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM colab_bookmarks WHERE id = ?`, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return errColabBookmarkNotFound
	}
	return nil
}

/* ───────── 合规断点续训 .ipynb 构建器 ───────── */

type jupyterCell struct {
	CellType       string         `json:"cell_type"`
	ExecutionCount any            `json:"execution_count,omitempty"`
	Metadata       map[string]any `json:"metadata"`
	Outputs        []any          `json:"outputs,omitempty"`
	Source         []string       `json:"source"`
}

func splitNotebookLines(text string) []string {
	normalized := strings.ReplaceAll(strings.TrimRight(text, "\r\n"), "\r\n", "\n")
	if normalized == "" {
		return []string{}
	}
	raw := strings.Split(normalized, "\n")
	out := make([]string, len(raw))
	for i, line := range raw {
		if i < len(raw)-1 {
			out[i] = line + "\n"
		} else {
			out[i] = line
		}
	}
	return out
}

func makeCodeCell(src string) jupyterCell {
	return jupyterCell{
		CellType: "code",
		Metadata: map[string]any{},
		Outputs:  []any{},
		Source:   splitNotebookLines(src),
	}
}

func makeMarkdownCell(src string) jupyterCell {
	return jupyterCell{
		CellType: "markdown",
		Metadata: map[string]any{},
		Source:   splitNotebookLines(src),
	}
}

func safeColabFileStem(rawName, gpu string) string {
	base := strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(rawName, ".ipynb"), ".IPYNB"))
	if base == "" {
		base = "colab-" + strings.ToLower(gpu) + "-resume"
	}
	var b strings.Builder
	for _, r := range base {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('-')
		}
		if b.Len() >= maxColabNotebookNameRunes {
			break
		}
	}
	stem := strings.Trim(b.String(), "-_")
	if stem == "" {
		stem = "colab-" + strings.ToLower(gpu) + "-resume"
	}
	return stem
}

func buildSafeColabNotebook(req colabNotebookExportRequest) ([]byte, string, string, bool, error) {
	gpu, err := normalizeColabGPU(req.GPU)
	if err != nil {
		return nil, "", "", false, err
	}
	ckptDir, err := normalizeColabCheckpointDir(req.CheckpointDir)
	if err != nil {
		return nil, "", "", false, err
	}
	if err := checkColabCodeSafety(req.CustomCode); err != nil {
		return nil, "", "", false, err
	}
	highRAM := true
	if req.HighRAM != nil {
		highRAM = *req.HighRAM
	}
	mountDrive := true
	if req.MountDrive != nil {
		mountDrive = *req.MountDrive
	}

	filename := safeColabFileStem(req.Name, gpu) + ".ipynb"
	colabMeta := map[string]any{
		"name":       filename,
		"gpuType":    gpu,
		"provenance": []any{},
	}
	if highRAM {
		colabMeta["machine_shape"] = "hm"
	}

	cells := buildColabNotebookCells(gpu, highRAM, mountDrive, ckptDir, strings.TrimSpace(req.CustomCode))
	nb := map[string]any{
		"nbformat":       4,
		"nbformat_minor": 0,
		"metadata": map[string]any{
			"accelerator": "GPU",
			"colab":       colabMeta,
			"kernelspec": map[string]any{
				"display_name": "Python 3",
				"name":         "python3",
			},
			"language_info": map[string]any{
				"name": "python",
			},
		},
		"cells": cells,
	}
	raw, err := json.MarshalIndent(nb, "", "  ")
	if err != nil {
		return nil, "", "", false, err
	}
	return raw, filename, gpu, highRAM, nil
}

func buildColabNotebookCells(gpu string, highRAM, mountDrive bool, ckptDir, customCode string) []jupyterCell {
	ramLabel := "标准内存"
	if highRAM {
		ramLabel = "高内存（High-RAM）"
	}
	intro := fmt.Sprintf(
		"# Colab %s 合规断点续训启动本\n\n"+
			"- 目标硬件：`%s GPU` · %s（已写入官方 `.ipynb` 元数据）\n"+
			"- 安全约定：无任何第三方内网穿透 / SSH / 页面假点击脚本；长任务依赖 Google Drive 原子 Checkpoint 断点续训。",
		gpu, gpu, ramLabel,
	)
	gpuCheck := fmt.Sprintf(
		"!nvidia-smi --query-gpu=name,memory.total,driver_version --format=csv,noheader\n"+
			"import torch\n"+
			"assert torch.cuda.is_available(), '未检测到 GPU，请在顶部「代码执行程序 -> 更改运行时类型」确认已选 %s GPU'\n"+
			"gpu_name = torch.cuda.get_device_name(0)\n"+
			"vram_gb = torch.cuda.get_device_properties(0).total_memory / (1024 ** 3)\n"+
			"print(f'当前已分配 GPU: {gpu_name} ({vram_gb:.1f} GB)')\n"+
			"if %q.lower() not in gpu_name.lower():\n"+
			"    print('提示：当前卡型与预设 %s 不一致，建议手动「断开连接并删除运行时」后再重连以免白扣 CU')",
		gpu, gpu, gpu,
	)
	cells := []jupyterCell{makeMarkdownCell(intro), makeCodeCell(gpuCheck)}
	if mountDrive {
		driveCell := fmt.Sprintf(
			"import os\n"+
				"from pathlib import Path\n"+
				"from google.colab import drive\n\n"+
				"drive.mount('/content/drive')\n"+
				"CKPT_DIR = Path('/content/drive/MyDrive/%s')\n"+
				"CKPT_DIR.mkdir(parents=True, exist_ok=True)\n\n"+
				"def find_latest_checkpoint(patterns=('*.pt', '*.pth', '*.ckpt', '*.safetensors')):\n"+
				"    files = [p for pat in patterns for p in CKPT_DIR.glob(pat) if p.is_file()]\n"+
				"    return max(files, key=lambda p: p.stat().st_mtime) if files else None\n\n"+
				"def save_checkpoint_atomic(write_fn, filename='latest.pt'):\n"+
				"    target = CKPT_DIR / filename\n"+
				"    tmp = CKPT_DIR / (filename + '.tmp')\n"+
				"    write_fn(tmp)\n"+
				"    os.replace(tmp, target)\n"+
				"    return target\n\n"+
				"latest = find_latest_checkpoint()\n"+
				"print('Checkpoint 目录:', CKPT_DIR)\n"+
				"print('检测到最新断点:' if latest else '暂无历史断点，将从头开始训练:', latest)",
			ckptDir,
		)
		cells = append(cells, makeCodeCell(driveCell))
	}
	if customCode != "" {
		cells = append(cells, makeCodeCell(customCode))
	}
	return cells
}

/* ───────── 单号极速只读刷新 Colab CU ───────── */

func (a *App) syncAccountColabOnly(parentCtx context.Context, acc Account, st Settings) (Account, error) {
	if strings.TrimSpace(acc.ColabRefreshToken) != "" {
		ctx, cancel := context.WithTimeout(parentCtx, colabQuickSyncTimeout)
		defer cancel()
		saved, _, err := a.syncAccountColabViaOAuth(ctx, acc, st)
		if err != nil {
			return acc, err
		}
		return saved, nil
	}
	var (
		gotDetail  *colabCCUDetail
		needsLogin bool
		mismatch   bool
	)
	err := a.runHeadlessCDPSession(
		parentCtx, acc, st, colabQuickSyncTimeout, colabBrowserOpenErr,
		func(ctx context.Context, cli *cdpClient, sessionID string) error {
			_ = cli.call(ctx, sessionID, "Page.enable", nil, nil)
			applyCleanUA(ctx, cli, sessionID)
			_ = navigateAndSettle(ctx, cli, sessionID, colabSignupEnURL, colabSettleDelay, nil)
			snap, err := inspectDOM(ctx, cli, sessionID)
			if err != nil {
				return fmt.Errorf("读取 Colab 页面状态失败：%w", err)
			}
			if isSignInURL(snap.URL) {
				needsLogin = true
				return nil
			}
			if verifyPageAccount(acc.Email, snap.Email) {
				mismatch = true
				return nil
			}
			if d, ok := fetchColabDetailViaSameOrigin(ctx, cli, sessionID); ok {
				gotDetail = &d
				return nil
			}
			return errors.New("未能从 Colab 读取计算单元余额，请先确认该号已在独立浏览器登录")
		},
	)
	if err != nil {
		return acc, err
	}
	if mismatch {
		return acc, errors.New("独立浏览器当前登录的账号与该条目邮箱不一致")
	}
	if needsLogin {
		return acc, errors.New("该号独立浏览器尚未登录 Google，请先点「浏览器」完成登录")
	}
	now := time.Now()
	saved, err := a.store.UpdatePerks(acc.ID, func(p *AccountPerks) (bool, error) {
		applyColabDetailToPerks(p, *gotDetail, now)
		p.WebStatus = "ok"
		p.WebError = ""
		return true, nil
	})
	if err != nil {
		return acc, err
	}
	return saved, nil
}

/* ───────── HTTP 处理器 ───────── */

func (a *App) listColabBookmarksHandler(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.ListColabBookmarks()
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (a *App) createColabBookmarkHandler(w http.ResponseWriter, r *http.Request) {
	var req colabBookmarkRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	item, err := normalizeColabBookmarkInput(req)
	if err != nil {
		writeErr(w, err)
		return
	}
	saved, err := a.store.CreateColabBookmark(item)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

func (a *App) updateColabBookmarkHandler(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req colabBookmarkRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	item, err := normalizeColabBookmarkInput(req)
	if err != nil {
		writeErr(w, err)
		return
	}
	saved, err := a.store.UpdateColabBookmark(id, item)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (a *App) deleteColabBookmarkHandler(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.store.DeleteColabBookmark(id); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *App) openAccountColabHandler(w http.ResponseWriter, r *http.Request) {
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
	var req colabOpenRequest
	if r.Body != nil {
		if err := readJSON(w, r, &req); err != nil && !errors.Is(err, io.EOF) && !strings.Contains(err.Error(), "EOF") {
			writeErr(w, err)
			return
		}
	}
	targetURL, label, err := a.resolveColabOpenTarget(req)
	if err != nil {
		writeErr(w, err)
		return
	}
	warning, err := a.launchColabBrowser(acc, targetURL)
	if err != nil {
		log.Printf("干净打开 %s 的 Colab 失败：%s", acc.Email, sanitizeEventDetail(err.Error()))
		a.logEvent(acc.ID, acc.Email, eventColab, levelWarn, "打开 Colab 失败", err.Error())
		writeErr(w, err)
		return
	}
	a.logEvent(acc.ID, acc.Email, eventColab, levelInfo, "已干净打开 Colab", label)
	writeJSON(w, http.StatusOK, map[string]string{"url": targetURL, "warning": warning})
}

func (a *App) resolveColabOpenTarget(req colabOpenRequest) (targetURL, label string, err error) {
	if req.BookmarkID > 0 {
		bm, err := a.store.GetColabBookmark(req.BookmarkID)
		if err != nil {
			return "", "", err
		}
		return bm.URL, fmt.Sprintf("%s（预设 %s）", bm.Name, bm.GPU), nil
	}
	if strings.TrimSpace(req.URL) != "" {
		safeURL, err := validateColabBookmarkURL(req.URL)
		if err != nil {
			return "", "", err
		}
		return safeURL, "指定 Colab Notebook", nil
	}
	if req.CreateNew {
		return colabCreateURL, "新建空白 Notebook", nil
	}
	return colabHomeURL, "Colab 首页", nil
}

func (a *App) exportColabNotebookHandler(w http.ResponseWriter, r *http.Request) {
	var req colabNotebookExportRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	raw, filename, gpu, highRAM, err := buildSafeColabNotebook(req)
	if err != nil {
		writeErr(w, err)
		return
	}
	dir := filepath.Join(a.dataDir, "colab")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		writeErr(w, fmt.Errorf("创建 Colab 模板目录失败：%w", err))
		return
	}
	path := filepath.Join(dir, filename)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		writeErr(w, fmt.Errorf("写入 Notebook 文件失败：%w", err))
		return
	}
	if req.Reveal {
		revealColabFileFn(path)
	}
	warning, err := a.maybeOpenColabAfterExport(req.OpenAccountID, filename, gpu, highRAM)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, colabNotebookExportResponse{
		Path:     path,
		Filename: filename,
		GPU:      gpu,
		HighRAM:  highRAM,
		Warning:  warning,
	})
}

func (a *App) maybeOpenColabAfterExport(accountID int64, filename, gpu string, highRAM bool) (string, error) {
	if accountID <= 0 {
		return "", nil
	}
	acc, err := a.store.GetAccount(accountID)
	if err != nil {
		return "", err
	}
	warning, err := a.launchColabBrowser(acc, colabHomeURL)
	if err != nil {
		log.Printf("导出模板后打开 %s 的 Colab 失败：%s", acc.Email, sanitizeEventDetail(err.Error()))
		a.logEvent(acc.ID, acc.Email, eventColab, levelWarn, "打开 Colab 失败", err.Error())
		return "", err
	}
	detail := fmt.Sprintf("已生成 %s（%s%s）并干净打开 Colab", filename, gpu, map[bool]string{true: " · 高内存", false: ""}[highRAM])
	a.logEvent(acc.ID, acc.Email, eventColab, levelOK, "已生成合规续训模板", detail)
	return warning, nil
}

func (a *App) refreshOneAccountColabHandler(w http.ResponseWriter, r *http.Request) {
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
	saved, err := a.syncAccountColabOnly(r.Context(), acc, st)
	if err != nil {
		log.Printf("只读刷新 %s 的 Colab 余额失败：%s", acc.Email, sanitizeEventDetail(err.Error()))
		a.logEvent(acc.ID, acc.Email, eventColab, levelWarn, "Colab 余额刷新失败", err.Error())
		writeErr(w, err)
		return
	}
	a.logEvent(acc.ID, acc.Email, eventColab, levelInfo, "Colab 余额已同步", perksSyncEventDetail(saved))
	writeJSON(w, http.StatusOK, a.view(saved, today()))
}
