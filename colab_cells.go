package main

// Colab 官方风格多单元格 Notebook 编排与富输出管理：
// - 支持单账号持久化最多 40 个代码单元格（colab_sessions.cells_json），兼容既有 startup_code；
// - 每个单元格独立维护 [1]/[2] 执行序号、运行耗时、600 行完整文本输出与 Matplotlib PNG 图表输出；
// - 支持开卡后按序全本执行、运行中任意单格点跑（未连卡时点 ▶ 自动开卡并跑该格）、以及不掉卡中断单格执行。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	colabCellIdle    = "idle"
	colabCellQueued  = "queued"
	colabCellRunning = "running"
	colabCellDone    = "done"
	colabCellError   = "error"

	maxColabCells           = 40
	maxColabCellCodeRunes   = 16000
	maxColabCellTitleRunes  = 64
	maxColabCellOutputLines = 600
	maxColabCellImages      = 4
	maxColabImageBase64Len  = 700_000
	colabInterruptTimeout   = 10 * time.Second
)

type ColabCellSpec struct {
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
	Code  string `json:"code"`
}

type ColabPendingInput struct {
	CellID   string `json:"cell_id,omitempty"`
	Prompt   string `json:"prompt"`
	Password bool   `json:"password"`
}

type ColabCellView struct {
	ID         string   `json:"id"`
	Title      string   `json:"title,omitempty"`
	Code       string   `json:"code"`
	ExecCount  int      `json:"exec_count,omitempty"`
	Status     string   `json:"status"`
	StartedAt  int64    `json:"started_at,omitempty"`
	FinishedAt int64    `json:"finished_at,omitempty"`
	ElapsedMS  int64    `json:"elapsed_ms,omitempty"`
	Error      string   `json:"error,omitempty"`
	Outputs    []string `json:"outputs"`
	Images     []string `json:"images,omitempty"`
}

type colabSaveCellsRequest struct {
	Name          string          `json:"name"`
	GPU           string          `json:"gpu"`
	HighRAM       *bool           `json:"high_ram,omitempty"`
	MountDrive    *bool           `json:"mount_drive,omitempty"`
	CheckpointDir string          `json:"checkpoint_dir"`
	AutoResume    *bool           `json:"auto_resume,omitempty"`
	Cells         []ColabCellSpec `json:"cells"`
}

type colabRunCellRequest struct {
	CellID        string          `json:"cell_id"`
	Code          *string         `json:"code,omitempty"`
	RunAll        bool            `json:"run_all"`
	Name          string          `json:"name"`
	GPU           string          `json:"gpu"`
	HighRAM       *bool           `json:"high_ram,omitempty"`
	MountDrive    *bool           `json:"mount_drive,omitempty"`
	CheckpointDir string          `json:"checkpoint_dir"`
	AutoResume    *bool           `json:"auto_resume,omitempty"`
	Cells         []ColabCellSpec `json:"cells,omitempty"`
}

/* ───────── 单元格防封校验与编解码 ───────── */

func checkColabCellSafety(code string) error {
	if len([]rune(code)) > maxColabCellCodeRunes {
		return fmt.Errorf("单个代码单元格不能超过 %d 个字符", maxColabCellCodeRunes)
	}
	low := strings.ToLower(code)
	for _, pat := range forbiddenColabPatterns {
		if strings.Contains(low, pat) {
			return fmt.Errorf(
				"为保护账号免遭 Colab 滥用封禁，禁止在代码单元格中包含内网穿透或 SSH 服务指令（命中 %q）",
				pat,
			)
		}
	}
	return nil
}

func normalizeColabCells(raw []ColabCellSpec, legacyStartupCode string) ([]ColabCellSpec, error) {
	src := raw
	if len(src) == 0 && strings.TrimSpace(legacyStartupCode) != "" {
		src = []ColabCellSpec{{ID: "cell-1", Title: "单元格 1", Code: legacyStartupCode}}
	}
	if len(src) == 0 {
		return []ColabCellSpec{}, nil
	}
	if len(src) > maxColabCells {
		return nil, fmt.Errorf("每个 Notebook 最多支持 %d 个代码单元格", maxColabCells)
	}
	seen := make(map[string]bool, len(src))
	out := make([]ColabCellSpec, 0, len(src))
	for i, c := range src {
		if err := checkColabCellSafety(c.Code); err != nil {
			return nil, fmt.Errorf("第 %d 个单元格：%w", i+1, err)
		}
		id := strings.TrimSpace(c.ID)
		if id == "" || seen[id] {
			id = fmt.Sprintf("cell-%d", i+1)
		}
		for seen[id] {
			id += "-x"
		}
		seen[id] = true
		title := strings.TrimSpace(c.Title)
		if len([]rune(title)) > maxColabCellTitleRunes {
			title = string([]rune(title)[:maxColabCellTitleRunes])
		}
		out = append(out, ColabCellSpec{ID: id, Title: title, Code: c.Code})
	}
	return out, nil
}

func encodeColabCellsJSON(cells []ColabCellSpec) string {
	if len(cells) == 0 {
		return ""
	}
	b, err := json.Marshal(cells)
	if err != nil {
		return ""
	}
	return string(b)
}

func decodeColabCellsJSON(rawJSON, legacyStartupCode string) []ColabCellSpec {
	if strings.TrimSpace(rawJSON) != "" {
		var list []ColabCellSpec
		if json.Unmarshal([]byte(rawJSON), &list) == nil && len(list) > 0 {
			return list
		}
	}
	if strings.TrimSpace(legacyStartupCode) != "" {
		return []ColabCellSpec{{ID: "cell-1", Title: "单元格 1", Code: legacyStartupCode}}
	}
	return []ColabCellSpec{}
}

func joinCellsPreviewCode(cells []ColabCellSpec) string {
	parts := make([]string, 0, len(cells))
	for _, c := range cells {
		if s := strings.TrimSpace(c.Code); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n\n")
}

func buildInitialCellViews(specs []ColabCellSpec) []ColabCellView {
	out := make([]ColabCellView, 0, len(specs))
	for _, s := range specs {
		out = append(out, ColabCellView{
			ID:      s.ID,
			Title:   s.Title,
			Code:    s.Code,
			Status:  colabCellIdle,
			Outputs: []string{},
		})
	}
	return out
}

func mergeCellSpecsIntoViews(cur []ColabCellView, specs []ColabCellSpec) []ColabCellView {
	byID := make(map[string]ColabCellView, len(cur))
	for _, c := range cur {
		byID[c.ID] = c
	}
	out := make([]ColabCellView, 0, len(specs))
	for _, s := range specs {
		if prev, ok := byID[s.ID]; ok {
			prev.Title = s.Title
			prev.Code = s.Code
			out = append(out, prev)
		} else {
			out = append(out, ColabCellView{
				ID:      s.ID,
				Title:   s.Title,
				Code:    s.Code,
				Status:  colabCellIdle,
				Outputs: []string{},
			})
		}
	}
	return out
}

func cloneCellViews(src []ColabCellView) []ColabCellView {
	out := make([]ColabCellView, len(src))
	for i, c := range src {
		outs := make([]string, len(c.Outputs))
		copy(outs, c.Outputs)
		imgs := make([]string, len(c.Images))
		copy(imgs, c.Images)
		c.Outputs = outs
		c.Images = imgs
		out[i] = c
	}
	return out
}

/* ───────── 逐格顺序执行与富输出落态 ───────── */

func (m *colabRuntimeManager) selectTargetCellIDs(live *colabLiveSession, targetCellID string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if targetCellID != "" {
		for i := range live.cells {
			if live.cells[i].ID == targetCellID {
				if strings.TrimSpace(live.cells[i].Code) == "" {
					return nil
				}
				live.cells[i].Status = colabCellQueued
				return []string{targetCellID}
			}
		}
		return nil
	}
	ids := make([]string, 0, len(live.cells))
	for i := range live.cells {
		if strings.TrimSpace(live.cells[i].Code) != "" {
			live.cells[i].Status = colabCellQueued
			ids = append(ids, live.cells[i].ID)
		}
	}
	return ids
}

func (m *colabRuntimeManager) runCellSequence(
	ctx context.Context,
	live *colabLiveSession,
	st *colabLoopSessionState,
	targetCellID string,
) error {
	ids := m.selectTargetCellIDs(live, targetCellID)
	if len(ids) == 0 {
		return nil
	}
	for idx, id := range ids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := m.executeOneLiveCell(ctx, live, st, id, idx+1, len(ids))
		if err != nil {
			if errors.Is(err, errColabKernelDisconnected) || ctx.Err() != nil {
				return err
			}
			// 单格报错或被手动中断：将后续未跑单元格恢复为 idle，保持 A100 内核运行供排查重跑。
			m.clearQueuedCells(live)
			return err
		}
	}
	return nil
}

func (m *colabRuntimeManager) clearQueuedCells(live *colabLiveSession) {
	m.mu.Lock()
	for i := range live.cells {
		if live.cells[i].Status == colabCellQueued {
			live.cells[i].Status = colabCellIdle
		}
	}
	live.activeCellID = ""
	m.mu.Unlock()
	m.flushPersistedRuntime(live)
}

func (m *colabRuntimeManager) beginCellRun(live *colabLiveSession, cellID string, pos, total int) (code, label string, ok bool) {
	m.mu.Lock()
	for i := range live.cells {
		if live.cells[i].ID == cellID {
			c := &live.cells[i]
			c.Status = colabCellRunning
			c.StartedAt = time.Now().Unix()
			c.FinishedAt = 0
			c.ElapsedMS = 0
			c.Error = ""
			c.Outputs = []string{}
			c.Images = nil
			live.activeCellID = cellID
			live.status = colabStatusExecuting
			label = firstNonEmpty(c.Title, fmt.Sprintf("单元格 %d", i+1))
			live.statusText = fmt.Sprintf("%s 正在执行 %s（%d/%d）...", live.cfg.GPU, label, pos, total)
			m.appendLogLocked(live, fmt.Sprintf("▶ 开始执行 %s", label))
			code, ok = c.Code, true
			break
		}
	}
	m.mu.Unlock()
	if ok {
		m.flushPersistedRuntime(live)
	}
	return code, label, ok
}

func (m *colabRuntimeManager) appendCellOutput(live *colabLiveSession, cellID, line string) {
	trimmed := strings.TrimRight(line, "\r\n")
	text, overwrite := collapseCarriageReturnSegment(trimmed)
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range live.cells {
		if live.cells[i].ID == cellID {
			c := &live.cells[i]
			if overwrite && len(c.Outputs) > 0 {
				c.Outputs[len(c.Outputs)-1] = text
			} else {
				c.Outputs = append(c.Outputs, text)
				if len(c.Outputs) > maxColabCellOutputLines {
					c.Outputs = append([]string(nil), c.Outputs[len(c.Outputs)-maxColabCellOutputLines:]...)
				}
			}
			break
		}
	}
	if overwrite {
		live.updatedAt = time.Now().Unix()
	} else {
		m.appendLogLocked(live, text)
	}
	m.scheduleThrottledPersistLocked(live)
}

func (m *colabRuntimeManager) appendCellImage(live *colabLiveSession, cellID, dataURI string) {
	m.mu.Lock()
	for i := range live.cells {
		if live.cells[i].ID == cellID {
			c := &live.cells[i]
			if len(c.Images) < maxColabCellImages {
				c.Images = append(c.Images, dataURI)
			}
			live.updatedAt = time.Now().Unix()
			break
		}
	}
	m.mu.Unlock()
	m.flushPersistedRuntime(live)
}

func (m *colabRuntimeManager) finishCellRun(live *colabLiveSession, cellID, label string, startTime time.Time, runErr error, interrupted bool) {
	m.mu.Lock()
	live.activeCellID = ""
	live.cellCancel = nil
	live.cellInterrupted = false
	elapsed := time.Since(startTime).Milliseconds()
	for i := range live.cells {
		if live.cells[i].ID == cellID {
			c := &live.cells[i]
			c.FinishedAt = time.Now().Unix()
			c.ElapsedMS = elapsed
			live.execSeq++
			c.ExecCount = live.execSeq
			switch {
			case interrupted:
				c.Status = colabCellError
				c.Error = "已手动中断执行"
				m.appendLogLocked(live, fmt.Sprintf("■ %s 已手动中断（云端 A100 仍保持连接）", label))
			case runErr != nil:
				c.Status = colabCellError
				c.Error = runErr.Error()
				m.appendLogLocked(live, fmt.Sprintf("✕ %s 执行出错：%s", label, runErr.Error()))
			default:
				c.Status = colabCellDone
				m.appendLogLocked(live, fmt.Sprintf("✓ %s 执行完成（%.1fs）", label, float64(elapsed)/1000))
			}
			break
		}
	}
	live.updatedAt = time.Now().Unix()
	m.mu.Unlock()
	m.flushPersistedRuntime(live)
}

func (m *colabRuntimeManager) executeOneLiveCell(
	ctx context.Context,
	live *colabLiveSession,
	st *colabLoopSessionState,
	cellID string,
	pos, total int,
) error {
	code, label, ok := m.beginCellRun(live, cellID, pos, total)
	if !ok {
		return nil
	}
	startTime := time.Now()
	cellCtx, cellCancel := context.WithCancel(ctx)
	m.mu.Lock()
	live.cellCancel = cellCancel
	live.cellInterrupted = false
	m.mu.Unlock()
	defer cellCancel()

	cb := jupyterOutputCallbacks{
		allowStdin:     true,
		onLine:         func(line string) { m.appendCellOutput(live, cellID, line) },
		onImage:        func(uri string) { m.appendCellImage(live, cellID, uri) },
		onColabRequest: m.makeDriveColabReqHandler(live, st),
		onInputRequest: func(reqCtx context.Context, prompt string, password bool) (string, error) {
			return m.awaitCellInput(reqCtx, live, cellID, label, prompt, password)
		},
	}
	err := m.execRichWithHeartbeat(cellCtx, live, st, code, cb)
	m.mu.Lock()
	interrupted := live.cellInterrupted
	m.mu.Unlock()
	if errors.Is(err, errColabKernelDisconnected) && cellCtx.Err() == nil && !interrupted {
		err = m.recoverCellWatchLoop(cellCtx, live, st, label, cb)
		m.mu.Lock()
		interrupted = live.cellInterrupted
		m.mu.Unlock()
	}
	m.finishCellRun(live, cellID, label, startTime, err, interrupted)
	if interrupted && ctx.Err() == nil {
		return errors.New("已手动中断当前单元格执行")
	}
	return err
}

func (m *colabRuntimeManager) updateLiveCellsConfig(acc Account, cfg ColabSessionConfig) ColabSessionView {
	m.mu.Lock()
	defer m.mu.Unlock()
	if live, ok := m.sessions[acc.ID]; ok {
		live.email = acc.Email
		live.cfg = cfg
		live.cells = mergeCellSpecsIntoViews(live.cells, cfg.Cells)
		live.updatedAt = time.Now().Unix()
		return m.snapshotLocked(live)
	}
	cells, logs := restorePersistedCellsAndLogs(cfg)
	return ColabSessionView{
		AccountID:     acc.ID,
		Email:         acc.Email,
		Name:          cfg.Name,
		GPU:           cfg.GPU,
		HighRAM:       cfg.HighRAM,
		MountDrive:    cfg.MountDrive,
		CheckpointDir: cfg.CheckpointDir,
		StartupCode:   cfg.StartupCode,
		AutoResume:    cfg.AutoResume,
		Status:        colabStatusIdle,
		StatusText:    "未启动",
		Cells:         cells,
		Logs:          logs,
		UpdatedAt:     cfg.UpdatedAt,
	}
}

func (m *colabRuntimeManager) interruptRunningCell(accountID int64) (ColabSessionView, error) {
	acc, err := m.app.store.GetAccount(accountID)
	if err != nil {
		return ColabSessionView{}, err
	}
	m.mu.Lock()
	live, ok := m.sessions[accountID]
	if !ok || live.kernelID == "" || live.runtimeURL == "" {
		m.mu.Unlock()
		return ColabSessionView{}, errors.New("当前没有运行中的 Colab 内核")
	}
	runtimeURL, proxyToken, kernelID := live.runtimeURL, live.proxyToken, live.kernelID
	cancelCell := live.cellCancel
	live.cellInterrupted = true
	m.appendLogLocked(live, "正在中断当前单元格执行（保留云端 GPU 连接）...")
	view := m.snapshotLocked(live)
	m.mu.Unlock()

	if st, err := m.app.store.GetSettings(); err == nil {
		if g, err := newGoogleClient(proxyFor(acc, st)); err == nil {
			ictx, icancel := context.WithTimeout(context.Background(), colabInterruptTimeout)
			_ = interruptColabJupyterKernel(ictx, g, runtimeURL, proxyToken, kernelID)
			icancel()
		}
	}
	if cancelCell != nil {
		cancelCell()
	}
	return view, nil
}

/* ───────── 多单元格 HTTP 处理器 ───────── */

func (a *App) mergeColabConfigForSave(accountID int64, req colabSaveCellsRequest) (ColabSessionConfig, error) {
	cur, curErr := a.store.GetColabSessionConfigByAccount(accountID)
	gpuRaw := req.GPU
	if strings.TrimSpace(gpuRaw) == "" && curErr == nil {
		gpuRaw = cur.GPU
	}
	gpu, err := normalizeColabGPU(gpuRaw)
	if err != nil {
		return ColabSessionConfig{}, err
	}
	ckptRaw := req.CheckpointDir
	if strings.TrimSpace(ckptRaw) == "" && curErr == nil {
		ckptRaw = cur.CheckpointDir
	}
	ckptDir, err := normalizeColabCheckpointDir(ckptRaw)
	if err != nil {
		return ColabSessionConfig{}, err
	}
	cells, err := normalizeColabCells(req.Cells, "")
	if err != nil {
		return ColabSessionConfig{}, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" && curErr == nil {
		name = cur.Name
	}
	if name == "" {
		name = gpu + " Notebook"
	}
	highRAM, mountDrive, autoResume := true, true, true
	if curErr == nil {
		highRAM, mountDrive, autoResume = cur.HighRAM, cur.MountDrive, cur.AutoResume
	}
	if req.HighRAM != nil {
		highRAM = *req.HighRAM
	}
	if req.MountDrive != nil {
		mountDrive = *req.MountDrive
	}
	if req.AutoResume != nil {
		autoResume = *req.AutoResume
	}
	return ColabSessionConfig{
		AccountID:     accountID,
		Name:          name,
		GPU:           gpu,
		HighRAM:       highRAM,
		MountDrive:    mountDrive,
		CheckpointDir: ckptDir,
		StartupCode:   joinCellsPreviewCode(cells),
		Cells:         cells,
		AutoResume:    autoResume,
	}, nil
}

func (a *App) saveColabCellsHandler(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	acc, err := a.store.GetAccount(accountID)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req colabSaveCellsRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	cfg, err := a.mergeColabConfigForSave(accountID, req)
	if err != nil {
		writeErr(w, err)
		return
	}
	saved, err := a.store.UpsertColabSessionConfig(cfg)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.colabManager().updateLiveCellsConfig(acc, saved))
}

func (a *App) runColabCellHandler(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	acc, err := a.store.GetAccount(accountID)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req colabRunCellRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	savedCfg, targetCellID, err := a.prepareCellsBeforeRun(accountID, req)
	if err != nil {
		writeErr(w, err)
		return
	}
	m := a.colabManager()
	m.updateLiveCellsConfig(acc, savedCfg)

	if view, queued, err := m.tryQueueCellRun(accountID, targetCellID, req.RunAll); err != nil {
		writeErr(w, err)
		return
	} else if queued {
		writeJSON(w, http.StatusOK, map[string]any{"needs_auth": false, "session": view})
		return
	}
	// 尚未开卡时点单元格 ▶：对齐官方 Colab 体验，自动连接 GPU 并运行该单元格（或全部）！
	if strings.TrimSpace(acc.ColabRefreshToken) == "" {
		warning, err := a.startColabOAuthFlow(acc, true)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"needs_auth": true,
			"warning":    warning,
			"session":    m.viewFor(acc, savedCfg),
		})
		return
	}
	onlyID := ""
	if !req.RunAll {
		onlyID = targetCellID
	}
	view := m.startSessionWithInitialCell(acc, savedCfg, onlyID)
	writeJSON(w, http.StatusOK, map[string]any{"needs_auth": false, "session": view})
}

func (a *App) prepareCellsBeforeRun(accountID int64, req colabRunCellRequest) (ColabSessionConfig, string, error) {
	cur, curErr := a.store.GetColabSessionConfigByAccount(accountID)
	cells := req.Cells
	if len(cells) == 0 && curErr == nil {
		cells = cur.Cells
	}
	if req.Code != nil && strings.TrimSpace(req.CellID) != "" {
		updated := false
		for i := range cells {
			if cells[i].ID == req.CellID {
				cells[i].Code = *req.Code
				updated = true
				break
			}
		}
		if !updated {
			cells = append(cells, ColabCellSpec{ID: req.CellID, Code: *req.Code})
		}
	}
	if !req.RunAll && strings.TrimSpace(req.CellID) == "" {
		return ColabSessionConfig{}, "", errors.New("请指定要执行的单元格 ID 或设置 run_all=true")
	}
	cfg, err := a.mergeColabConfigForSave(accountID, colabSaveCellsRequest{
		Name:          req.Name,
		GPU:           req.GPU,
		HighRAM:       req.HighRAM,
		MountDrive:    req.MountDrive,
		CheckpointDir: req.CheckpointDir,
		AutoResume:    req.AutoResume,
		Cells:         cells,
	})
	if err != nil {
		return ColabSessionConfig{}, "", err
	}
	saved, err := a.store.UpsertColabSessionConfig(cfg)
	return saved, strings.TrimSpace(req.CellID), err
}

func (m *colabRuntimeManager) awaitCellInput(
	ctx context.Context,
	live *colabLiveSession,
	cellID, label, prompt string,
	password bool,
) (string, error) {
	for {
		select {
		case <-live.stdinCh:
		default:
			goto drained
		}
	}
drained:
	cleanPrompt := strings.TrimSpace(prompt)
	m.mu.Lock()
	live.pendingInput = &ColabPendingInput{
		CellID:   cellID,
		Prompt:   cleanPrompt,
		Password: password,
	}
	live.updatedAt = time.Now().Unix()
	m.appendLogLocked(live, fmt.Sprintf("⌨ %s 等待输入：%s", label, firstNonEmpty(cleanPrompt, "请在工作台单元格下方输入")))
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		live.pendingInput = nil
		live.updatedAt = time.Now().Unix()
		m.mu.Unlock()
	}()

	select {
	case val := <-live.stdinCh:
		return val, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (m *colabRuntimeManager) submitCellInput(accountID int64, value string) (ColabSessionView, error) {
	m.mu.Lock()
	live, ok := m.sessions[accountID]
	if !ok || live.pendingInput == nil {
		m.mu.Unlock()
		return ColabSessionView{}, errors.New("当前没有等待输入的单元格")
	}
	isSecret := live.pendingInput.Password
	if isSecret {
		m.appendLogLocked(live, "⌨ 已提交隐藏密钥输入（不回显）")
	} else {
		m.appendLogLocked(live, "⌨ 已提交单元格终端输入")
	}
	ch := live.stdinCh
	view := m.snapshotLocked(live)
	m.mu.Unlock()

	select {
	case ch <- value:
		return view, nil
	default:
		return ColabSessionView{}, errors.New("输入通道繁忙，请稍后重试")
	}
}

func (a *App) submitColabSessionInputHandler(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req struct {
		Value string `json:"value"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	view, err := a.colabManager().submitCellInput(accountID, req.Value)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) interruptColabSessionHandler(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	view, err := a.colabManager().interruptRunningCell(accountID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) showColabWindow(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountID int64 `json:"account_id"`
	}
	if r.Body != nil {
		if err := readJSON(w, r, &req); err != nil && !errors.Is(err, io.EOF) && !strings.Contains(err.Error(), "EOF") {
			writeErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"native": uiShowColab(req.AccountID)})
}
