package main

// Colab 单元格输出持久化与客户端重启后运行中内核无损重连：
// - 将单元格历史输出/图表/执行序号及当前绑定的 endpoint/kernel_id/active_cell_id 节流落盘到 colab_sessions.runtime_json；
// - 重启客户端冷启动时零网络延迟还原历史输出，打开工作台探测到云端仍存活内核时自动续接忙碌单元格（或保留空闲内核变量）；
// - 兼容旧版未落盘 runtime_json 时已启动的云端无头忙碌内核，通过容器探针历史代码与子进程脚本名自动认领回对应单元格。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	colabPersistThrottle        = 1200 * time.Millisecond
	colabReattachMinSnippetLen  = 20
	colabShortKernelLen         = 8
	colabReattachKernelsTimeout = 15 * time.Second
	colabReattachIdleCheckWait  = 5 * time.Second
	colabResumeSessionTimeout   = 35 * time.Second
	colabReattachHistoryScore   = 100
	colabReattachFullPathScore  = 25
	colabReattachArgTokenScore  = 4
	colabReattachBaseNameScore  = 3
	colabReattachHelpPenalty    = 5
	colabReattachMinAcceptScore = 6
	colabReattachOverrideMargin = 10
	colabReattachMinArgTokenLen = 5
	colabReattachBannerPrefix   = "[系统提示] 已自动重连云端运行中的内核"
	colabReattachProcPrefix     = "[云端进程实况]"
)

var (
	colabScriptPathRe         = regexp.MustCompile(`[A-Za-z0-9_./-]+\.(?:py|sh)\b`)
	colabSocketRecoverWait    = 3 * time.Second
	colabSocketRecoverMaxWait = 30 * time.Second
)

type colabPersistedRuntime struct {
	Endpoint     string          `json:"endpoint,omitempty"`
	KernelID     string          `json:"kernel_id,omitempty"`
	AssignedGPU  string          `json:"assigned_gpu,omitempty"`
	AttachURL    string          `json:"attach_url,omitempty"`
	ActiveCellID string          `json:"active_cell_id,omitempty"`
	ExecSeq      int             `json:"exec_seq,omitempty"`
	StartedAt    int64           `json:"started_at,omitempty"`
	Cells        []ColabCellView `json:"cells,omitempty"`
	Logs         []string        `json:"logs,omitempty"`
	SavedAt      int64           `json:"saved_at,omitempty"`
}

func decodePersistedRuntime(raw string) colabPersistedRuntime {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return colabPersistedRuntime{}
	}
	var rt colabPersistedRuntime
	if json.Unmarshal([]byte(trimmed), &rt) != nil {
		return colabPersistedRuntime{}
	}
	return rt
}

func normalizeRestoredCells(cells []ColabCellView) []ColabCellView {
	out := cloneCellViews(cells)
	for i := range out {
		if out[i].Status == colabCellRunning || out[i].Status == colabCellQueued {
			out[i].Status = colabCellIdle
		}
	}
	return out
}

func restorePersistedCellsAndLogs(cfg ColabSessionConfig) ([]ColabCellView, []string) {
	rt := decodePersistedRuntime(cfg.RuntimeJSON)
	logs := append([]string(nil), rt.Logs...)
	if logs == nil {
		logs = []string{}
	}
	if len(rt.Cells) == 0 {
		return buildInitialCellViews(cfg.Cells), logs
	}
	merged := mergeCellSpecsIntoViews(rt.Cells, cfg.Cells)
	return normalizeRestoredCells(merged), logs
}

func restoreForNewLiveSession(cfg ColabSessionConfig) ([]ColabCellView, []string, int) {
	rt := decodePersistedRuntime(cfg.RuntimeJSON)
	cells, logs := restorePersistedCellsAndLogs(cfg)
	return cells, logs, rt.ExecSeq
}

func (m *colabRuntimeManager) buildPersistedRuntimeJSONLocked(live *colabLiveSession) (int64, string) {
	rt := colabPersistedRuntime{
		Endpoint:     live.endpoint,
		KernelID:     live.kernelID,
		AssignedGPU:  live.assignedGPU,
		AttachURL:    live.attachURL,
		ActiveCellID: live.activeCellID,
		ExecSeq:      live.execSeq,
		StartedAt:    live.startedAt,
		Cells:        cloneCellViews(live.cells),
		Logs:         append([]string(nil), live.logs...),
		SavedAt:      time.Now().Unix(),
	}
	raw, err := json.Marshal(rt)
	if err != nil {
		return live.cfg.AccountID, ""
	}
	return live.cfg.AccountID, string(raw)
}

func (m *colabRuntimeManager) flushPersistedRuntime(live *colabLiveSession) {
	if live == nil || m.app == nil || m.app.store == nil {
		return
	}
	m.mu.Lock()
	if live.persistTimer != nil {
		live.persistTimer.Stop()
		live.persistTimer = nil
	}
	live.persistDirty = false
	live.lastPersistAt = time.Now()
	accID, raw := m.buildPersistedRuntimeJSONLocked(live)
	m.mu.Unlock()
	if raw != "" {
		_ = m.app.store.SaveColabSessionRuntimeJSON(accID, raw)
	}
}

func (m *colabRuntimeManager) scheduleThrottledPersistLocked(live *colabLiveSession) {
	if live == nil || m.app == nil || m.app.store == nil {
		return
	}
	live.persistDirty = true
	if live.persistTimer != nil {
		return
	}
	wait := colabPersistThrottle - time.Since(live.lastPersistAt)
	if wait < 0 {
		wait = 0
	}
	live.persistTimer = time.AfterFunc(wait, func() {
		m.flushPersistedRuntime(live)
	})
}

func (m *colabRuntimeManager) clearDeadPersistedRuntime(accountID int64) {
	if m.app == nil || m.app.store == nil {
		return
	}
	cfg, err := m.app.store.GetColabSessionConfigByAccount(accountID)
	if err != nil {
		return
	}
	rt := decodePersistedRuntime(cfg.RuntimeJSON)
	if rt.Endpoint == "" && rt.KernelID == "" && rt.ActiveCellID == "" {
		return
	}
	rt.Endpoint = ""
	rt.KernelID = ""
	rt.ActiveCellID = ""
	rt.Cells = normalizeRestoredCells(rt.Cells)
	rt.SavedAt = time.Now().Unix()
	if raw, err := json.Marshal(rt); err == nil {
		_ = m.app.store.SaveColabSessionRuntimeJSON(accountID, string(raw))
	}
}

/* ───────── Jupyter 内核查询与忙碌内核续接 ───────── */

func listColabJupyterKernels(ctx context.Context, g *googleClient, runtimeBaseURL, proxyToken string) []jupyterKernelInfo {
	endpoint := strings.TrimRight(strings.TrimSpace(runtimeBaseURL), "/") + "/api/kernels"
	raw, status, err := doJupyterKernelReq(ctx, g, http.MethodGet, endpoint, proxyToken, nil)
	if err != nil || status/100 != 2 {
		return nil
	}
	var list []jupyterKernelInfo
	if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	return list
}

func findColabJupyterKernel(ctx context.Context, g *googleClient, runtimeBaseURL, proxyToken, kernelID string) (jupyterKernelInfo, bool) {
	want := strings.TrimSpace(kernelID)
	if want == "" {
		return jupyterKernelInfo{}, false
	}
	for _, k := range listColabJupyterKernels(ctx, g, runtimeBaseURL, proxyToken) {
		if strings.TrimSpace(k.ID) == want {
			return k, true
		}
	}
	return jupyterKernelInfo{}, false
}

func (m *colabRuntimeManager) consumeReattachCellID(live *colabLiveSession) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	cid := strings.TrimSpace(live.reattachCellID)
	live.reattachCellID = ""
	return cid
}

func (m *colabRuntimeManager) acquireOrEnsureKernel(
	ctx context.Context,
	live *colabLiveSession,
	g *googleClient,
	rtURL, rtToken string,
) (string, error) {
	m.mu.Lock()
	targetKid := strings.TrimSpace(live.targetKernelID)
	live.targetKernelID = ""
	reattachBusy := strings.TrimSpace(live.reattachCellID) != ""
	m.mu.Unlock()
	if targetKid != "" {
		if reattachBusy {
			return targetKid, nil
		}
		checkCtx, cancel := context.WithTimeout(ctx, colabReattachKernelsTimeout)
		_, ok := findColabJupyterKernel(checkCtx, g, rtURL, rtToken, targetKid)
		cancel()
		if ok {
			return targetKid, nil
		}
	}
	return ensureColabJupyterKernel(ctx, g, rtURL, rtToken)
}

func probeColabKernelState(g *googleClient, runtimeBaseURL, proxyToken, kernelID string) string {
	want := strings.TrimSpace(kernelID)
	if want == "" {
		return "gone"
	}
	checkCtx, cancel := context.WithTimeout(context.Background(), colabReattachIdleCheckWait)
	defer cancel()
	endpoint := strings.TrimRight(strings.TrimSpace(runtimeBaseURL), "/") + "/api/kernels"
	raw, status, err := doJupyterKernelReq(checkCtx, g, http.MethodGet, endpoint, proxyToken, nil)
	if err != nil || status/100 != 2 {
		return "unknown"
	}
	var list []jupyterKernelInfo
	if json.Unmarshal(raw, &list) != nil {
		return "unknown"
	}
	for _, k := range list {
		if strings.TrimSpace(k.ID) == want {
			return strings.ToLower(strings.TrimSpace(k.ExecutionState))
		}
	}
	return "gone"
}

func isColabKernelExplicitlyIdle(g *googleClient, runtimeBaseURL, proxyToken, kernelID string) bool {
	return probeColabKernelState(g, runtimeBaseURL, proxyToken, kernelID) == "idle"
}

func watchColabJupyterBusyKernel(
	ctx context.Context,
	g *googleClient,
	proxyRaw, runtimeBaseURL, proxyToken, kernelID string,
	cb jupyterOutputCallbacks,
) error {
	sessID, err := newRandomUUIDv4()
	if err != nil {
		return err
	}
	wsURL, err := buildJupyterWSURL(runtimeBaseURL, kernelID, sessID, proxyToken)
	if err != nil {
		return err
	}
	ws, err := dialColabWS(ctx, proxyRaw, wsURL, map[string]string{
		colabProxyTokenHeader:  proxyToken,
		colabClientAgentHeader: colabClientAgentValue,
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w：%v", errColabKernelDisconnected, err)
	}
	defer ws.Close()
	stopCancel := context.AfterFunc(ctx, func() { _ = ws.Close() })
	defer stopCancel()
	stopPing := startColabWSPinger(ctx, ws)
	defer stopPing()

	if isColabKernelExplicitlyIdle(g, runtimeBaseURL, proxyToken, kernelID) {
		return nil
	}
	return readReattachedJupyterLoop(ctx, ws, sessID, cb)
}

func readReattachedJupyterLoop(ctx context.Context, ws *wsConn, sessID string, cb jupyterOutputCallbacks) error {
	var execErr error
	for {
		raw, err := ws.readMessage()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("%w：%v", errColabKernelDisconnected, err)
		}
		env, err := decodeJupyterFrame(raw)
		if err != nil {
			continue
		}
		switch env.Header.MsgType {
		case "status":
			if isKernelGoneState(env.Content) {
				return errColabKernelDisconnected
			}
			if isKernelState(env.Content, "idle") {
				return execErr
			}
		case "colab_request":
			if cb.onColabRequest != nil {
				handleColabKernelRequest(ctx, ws, sessID, env, cb.onColabRequest)
			}
		case "input_request":
			if cb.onInputRequest != nil {
				if err := handleJupyterInputRequest(ctx, ws, sessID, env, cb.onInputRequest); err != nil {
					return err
				}
			}
		case "stream":
			emitJupyterStream(env.Content, cb.onLine)
		case "display_data", "execute_result":
			emitJupyterRichResult(env.Content, cb)
		case "error":
			execErr = emitJupyterError(env.Content, cb.onLine)
		}
	}
}

func (m *colabRuntimeManager) watchBusyKernelWithHeartbeat(
	ctx context.Context,
	live *colabLiveSession,
	st *colabLoopSessionState,
	cb jupyterOutputCallbacks,
) error {
	execCtx, execCancel := context.WithCancel(ctx)
	defer execCancel()
	hbDone := make(chan struct{})
	var (
		hbDisconnected bool
		hbMu           sync.Mutex
	)
	st.mu.Lock()
	g, proxyRaw := st.g, st.proxyRaw
	rtURL, rtToken, kernelID := st.assignment.RuntimeProxyInfo.URL, st.assignment.RuntimeProxyInfo.Token, st.kernelID
	st.mu.Unlock()

	go func() {
		defer close(hbDone)
		ticker := time.NewTicker(colabHeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-execCtx.Done():
				return
			case <-ticker.C:
				alive, _ := m.heartbeatOnce(execCtx, live, st)
				if !alive {
					hbMu.Lock()
					hbDisconnected = true
					hbMu.Unlock()
					execCancel()
					return
				}
			}
		}
	}()

	err := watchColabJupyterBusyKernel(execCtx, g, proxyRaw, rtURL, rtToken, kernelID, cb)
	execCancel()
	<-hbDone
	hbMu.Lock()
	lost := hbDisconnected
	hbMu.Unlock()
	if lost {
		return errColabKernelDisconnected
	}
	return err
}

func (m *colabRuntimeManager) recoverCellWatchLoop(
	ctx context.Context,
	live *colabLiveSession,
	st *colabLoopSessionState,
	label string,
	cb jupyterOutputCallbacks,
) error {
	m.setStatus(live, colabStatusExecuting, fmt.Sprintf("本地连接中断，正在确认云端实例并重连 %s 原内核...", label))
	m.appendLog(live, fmt.Sprintf("本地连接中断（可能由电脑休眠或网络切换导致），保留云端 GPU 并尝试重连 %s 原内核...", label))
	wait := colabSocketRecoverWait
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		alive, hbErr := m.heartbeatOnce(ctx, live, st)
		if errors.Is(hbErr, ErrTokenRevoked) {
			return hbErr
		}
		if !alive {
			return errColabKernelDisconnected
		}
		if hbErr == nil {
			st.mu.Lock()
			g, rtURL, rtToken, kid := st.g, st.assignment.RuntimeProxyInfo.URL, st.assignment.RuntimeProxyInfo.Token, st.kernelID
			st.mu.Unlock()
			switch probeColabKernelState(g, rtURL, rtToken, kid) {
			case "idle":
				m.appendLog(live, fmt.Sprintf("✓ 重连成功：%s 在休眠或断网期间已执行完成", label))
				return nil
			case "gone":
				m.appendLog(live, fmt.Sprintf("云端原内核已退出或重启（GPU 实例仍保留），正在准备重新接入 %s...", label))
				return errColabKernelDisconnected
			}
			m.setStatus(live, colabStatusExecuting, fmt.Sprintf("已重连云端运行中内核，正在继续接收 %s 实时输出...", label))
			m.appendLog(live, fmt.Sprintf("↺ 已重新连回云端原内核，继续接收 %s 实时输出", label))
			err := m.watchBusyKernelWithHeartbeat(ctx, live, st, cb)
			if err == nil || ctx.Err() != nil || !errors.Is(err, errColabKernelDisconnected) {
				return err
			}
			wait = colabSocketRecoverWait
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		if wait < colabSocketRecoverMaxWait {
			wait = min(wait*2, colabSocketRecoverMaxWait)
		}
	}
}

func (m *colabRuntimeManager) watchReattachedLiveCell(
	ctx context.Context,
	live *colabLiveSession,
	st *colabLoopSessionState,
	cellID string,
) error {
	startTime := time.Now()
	cellCtx, cellCancel := context.WithCancel(ctx)
	defer cellCancel()

	m.mu.Lock()
	label := "单元格"
	for i := range live.cells {
		if live.cells[i].ID == cellID {
			c := &live.cells[i]
			c.Status = colabCellRunning
			if c.StartedAt > 0 {
				startTime = time.Unix(c.StartedAt, 0)
			} else {
				c.StartedAt = startTime.Unix()
			}
			label = firstNonEmpty(c.Title, fmt.Sprintf("单元格 %d", i+1))
			break
		}
	}
	live.activeCellID = cellID
	live.cellCancel = cellCancel
	live.cellInterrupted = false
	live.status = colabStatusExecuting
	live.statusText = fmt.Sprintf("已重连云端运行中内核，正在继续接收 %s 实时输出...", label)
	m.appendLogLocked(live, fmt.Sprintf("↺ 已重连云端运行中的 %s，继续接收实时输出", label))
	m.mu.Unlock()
	m.flushPersistedRuntime(live)

	cb := jupyterOutputCallbacks{
		allowStdin:     true,
		onLine:         func(line string) { m.appendCellOutput(live, cellID, line) },
		onImage:        func(uri string) { m.appendCellImage(live, cellID, uri) },
		onColabRequest: m.makeDriveColabReqHandler(live, st),
		onInputRequest: func(reqCtx context.Context, prompt string, password bool) (string, error) {
			return m.awaitCellInput(reqCtx, live, cellID, label, prompt, password)
		},
	}
	err := m.watchBusyKernelWithHeartbeat(cellCtx, live, st, cb)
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

/* ───────── 重启后双路径自动认领与重连 ───────── */

func filterOutNotebookByKernel(items []ColabRemoteNotebook, kernelID string) []ColabRemoteNotebook {
	if kernelID == "" || len(items) == 0 {
		return items
	}
	out := make([]ColabRemoteNotebook, 0, len(items))
	for _, nb := range items {
		if nb.KernelID == kernelID {
			continue
		}
		out = append(out, nb)
	}
	return out
}

func (m *colabRuntimeManager) harvestTailerLinesForKernel(accountID int64, endpoint, kernelID string) []string {
	m.mu.Lock()
	t := m.tailers[accountID]
	var wlLines []string
	if wl := m.workloads[accountID]; wl != nil && wl.Endpoint == endpoint {
		wlLines = append([]string(nil), wl.LiveOutputs...)
	}
	if t != nil && t.endpoint == endpoint && t.kernelID == kernelID {
		delete(m.tailers, accountID)
	} else {
		t = nil
	}
	m.mu.Unlock()
	if t != nil {
		_, _, _, _, lines := t.snapshot()
		if t.cancel != nil {
			t.cancel()
		}
		if len(lines) > 0 {
			return lines
		}
	}
	return wlLines
}

func normalizeMatchSnippet(s string) string {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "…"))
	return strings.Join(strings.Fields(s), " ")
}

func collectKernelCommandTexts(kernelID string, snap *ColabWorkloadSnapshot) []string {
	if snap == nil {
		return nil
	}
	var out []string
	for _, ac := range snap.ActiveCells {
		if ac.Source == "subprocess" && (ac.KernelID == "" || ac.KernelID == kernelID) {
			out = append(out, ac.Code)
		}
	}
	for _, p := range snap.Processes {
		out = append(out, p.Command)
	}
	return out
}

func scoreCellAgainstWorkload(cell ColabCellSpec, kernelID string, snap *ColabWorkloadSnapshot) int {
	if snap == nil || strings.TrimSpace(cell.Code) == "" {
		return 0
	}
	normCell := normalizeMatchSnippet(cell.Code)
	for _, ac := range snap.ActiveCells {
		if ac.Source != "history" {
			continue
		}
		snip := normalizeMatchSnippet(ac.Code)
		if len([]rune(snip)) >= colabReattachMinSnippetLen && (strings.HasPrefix(normCell, snip) || strings.Contains(normCell, snip)) {
			return colabReattachHistoryScore
		}
	}
	cmdTexts := collectKernelCommandTexts(kernelID, snap)
	seenPaths := map[string]bool{}
	seenBases := map[string]bool{}
	seenArgs := map[string]bool{}
	cmdHasHelp := false
	score := 0
	for _, txt := range cmdTexts {
		if strings.Contains(txt, "--help") {
			cmdHasHelp = true
		}
		for _, path := range colabScriptPathRe.FindAllString(txt, -1) {
			if strings.ContainsRune(path, '/') && !seenPaths[path] && strings.Contains(cell.Code, path) {
				seenPaths[path] = true
				score += colabReattachFullPathScore
			}
			base := path
			if idx := strings.LastIndexByte(path, '/'); idx >= 0 {
				base = path[idx+1:]
			}
			if len(base) >= 6 && !seenBases[base] && strings.Contains(cell.Code, base) {
				seenBases[base] = true
				score += colabReattachBaseNameScore
			}
		}
		for _, tok := range strings.Fields(txt) {
			clean := strings.Trim(tok, `"'(),;`)
			if len(clean) < colabReattachMinArgTokenLen || seenArgs[clean] {
				continue
			}
			if (strings.HasPrefix(clean, "--") || strings.HasPrefix(clean, "/")) && strings.Contains(cell.Code, clean) {
				seenArgs[clean] = true
				score += colabReattachArgTokenScore
			}
		}
	}
	if !cmdHasHelp && strings.Contains(cell.Code, "--help") {
		score -= colabReattachHelpPenalty
	}
	return score
}

func matchHeadlessKernelToCellScored(kernelID string, snap *ColabWorkloadSnapshot, cells []ColabCellSpec) (string, int) {
	bestID, bestScore := "", 0
	for _, c := range cells {
		sc := scoreCellAgainstWorkload(c, kernelID, snap)
		if sc > bestScore {
			bestScore = sc
			bestID = c.ID
		}
	}
	if bestScore < colabReattachMinAcceptScore {
		return "", 0
	}
	return bestID, bestScore
}

func scoreSingleCellByID(cellID, kernelID string, snap *ColabWorkloadSnapshot, cells []ColabCellSpec) int {
	for _, c := range cells {
		if c.ID == cellID {
			return scoreCellAgainstWorkload(c, kernelID, snap)
		}
	}
	return 0
}

func resolveReattachTarget(
	cfg ColabSessionConfig,
	chosenEndpoint string,
	kernels []jupyterKernelInfo,
	snap *ColabWorkloadSnapshot,
	inspKid string,
) (kernelID, activeCellID string, isBusy, ok bool) {
	rt := decodePersistedRuntime(cfg.RuntimeJSON)
	if rt.Endpoint == chosenEndpoint && rt.KernelID != "" && rt.KernelID != inspKid {
		for _, k := range kernels {
			if strings.TrimSpace(k.ID) != rt.KernelID {
				continue
			}
			busy := strings.EqualFold(strings.TrimSpace(k.ExecutionState), "busy")
			if busy {
				cid := rt.ActiveCellID
				heurID, heurScore := matchHeadlessKernelToCellScored(k.ID, snap, cfg.Cells)
				if cid == "" {
					cid = heurID
				} else if heurID != "" && heurID != cid {
					curScore := scoreSingleCellByID(cid, k.ID, snap, cfg.Cells)
					if heurScore >= curScore+colabReattachOverrideMargin {
						cid = heurID
					}
				}
				if cid != "" {
					return k.ID, cid, true, true
				}
			}
			if strings.EqualFold(strings.TrimSpace(k.ExecutionState), "idle") && k.Connections == 0 {
				return k.ID, "", false, true
			}
		}
	}
	browserKids := map[string]bool{}
	if snap != nil {
		for _, nb := range snap.Notebooks {
			if !nb.Headless && nb.KernelID != "" {
				browserKids[nb.KernelID] = true
			}
		}
	}
	for _, k := range kernels {
		kid := strings.TrimSpace(k.ID)
		if kid == "" || kid == inspKid || browserKids[kid] || !strings.EqualFold(strings.TrimSpace(k.ExecutionState), "busy") {
			continue
		}
		if cid, _ := matchHeadlessKernelToCellScored(kid, snap, cfg.Cells); cid != "" {
			return kid, cid, true, true
		}
	}
	return "", "", false, false
}

func (m *colabRuntimeManager) tryAutoReattachAfterRestart(
	g *googleClient,
	acc Account,
	chosen colabAssignment,
	snap *ColabWorkloadSnapshot,
	kernels []jupyterKernelInfo,
	inspKid string,
) string {
	cfg, err := m.app.store.GetColabSessionConfigByAccount(acc.ID)
	if err != nil || len(cfg.Cells) == 0 {
		return ""
	}
	if len(kernels) == 0 {
		kctx, cancel := context.WithTimeout(context.Background(), colabReattachKernelsTimeout)
		kernels = listColabJupyterKernels(kctx, g, chosen.RuntimeProxyInfo.URL, chosen.RuntimeProxyInfo.Token)
		cancel()
	}
	if len(kernels) == 0 {
		return ""
	}
	kid, cellID, isBusy, ok := resolveReattachTarget(cfg, chosen.Endpoint, kernels, snap, inspKid)
	if !ok {
		return ""
	}
	m.startReattachedSession(acc, cfg, chosen, kid, cellID, isBusy, snap)
	return kid
}

func (a *App) resumePersistedColabSessions() {
	defer notePanic("启动自动恢复 Colab 会话")
	cfgs, err := a.store.ListColabSessionConfigs()
	if err != nil {
		return
	}
	for _, cfg := range cfgs {
		rt := decodePersistedRuntime(cfg.RuntimeJSON)
		if rt.Endpoint == "" || rt.KernelID == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), colabResumeSessionTimeout)
		_, _, _ = a.colabManager().inspectAccountWorkload(ctx, cfg.AccountID)
		cancel()
	}
}

func shortKernelTag(kid string) string {
	if len(kid) > colabShortKernelLen {
		return kid[:colabShortKernelLen]
	}
	return kid
}

func isSyntheticReattachLine(line string) bool {
	return strings.HasPrefix(line, colabReattachBannerPrefix) ||
		strings.HasPrefix(line, colabReattachProcPrefix) ||
		strings.HasPrefix(line, "─── 客户端重启后已自动重连")
}

func hasRealUserOutputs(lines []string) bool {
	for _, ln := range lines {
		if strings.TrimSpace(ln) != "" && !isSyntheticReattachLine(ln) {
			return true
		}
	}
	return false
}

func buildReattachProcessLines(snap *ColabWorkloadSnapshot) []string {
	if snap == nil || len(snap.Processes) == 0 {
		return nil
	}
	var lines []string
	for _, p := range snap.Processes {
		cmd := strings.TrimSpace(p.Command)
		if cmd == "" || strings.Contains(cmd, "<defunct>") || strings.HasPrefix(cmd, "sleep ") || strings.HasPrefix(cmd, "[") {
			continue
		}
		if p.VRAMMiB <= 0 && !colabScriptPathRe.MatchString(cmd) {
			continue
		}
		parts := []string{fmt.Sprintf("%s PID %d", colabReattachProcPrefix, p.PID)}
		if p.Elapsed != "" {
			parts = append(parts, "已运行 "+p.Elapsed)
		}
		if p.VRAMMiB > 0 {
			parts = append(parts, fmt.Sprintf("显存 %d MiB", p.VRAMMiB))
		}
		parts = append(parts, cmd)
		lines = append(lines, strings.Join(parts, " · "))
		if len(lines) >= 2 {
			break
		}
	}
	return lines
}

func prepareReattachedCells(
	cells []ColabCellView,
	activeCellID, kernelID string,
	isBusy bool,
	snap *ColabWorkloadSnapshot,
	harvested []string,
) {
	for i := range cells {
		if cells[i].ID != activeCellID && !hasRealUserOutputs(cells[i].Outputs) && len(cells[i].Outputs) > 0 {
			cells[i].Outputs = []string{}
			cells[i].Status = colabCellIdle
		}
	}
	if !isBusy || activeCellID == "" {
		return
	}
	for i := range cells {
		if cells[i].ID != activeCellID {
			continue
		}
		cells[i].Status = colabCellRunning
		if !hasRealUserOutputs(cells[i].Outputs) {
			initLines := []string{fmt.Sprintf(
				"%s (%s)，后续新日志将在此实时追加并自动落盘（升级前未落盘的旧启动日志无法从云端内存回放）",
				colabReattachBannerPrefix, shortKernelTag(kernelID),
			)}
			initLines = append(initLines, buildReattachProcessLines(snap)...)
			cells[i].Outputs = initLines
		} else {
			cells[i].Outputs = append(cells[i].Outputs, "─── 客户端重启后已自动重连云端运行中内核，继续接收实时输出 ───")
		}
		seen := make(map[string]bool, len(cells[i].Outputs))
		for _, existing := range cells[i].Outputs {
			seen[existing] = true
		}
		for _, ln := range harvested {
			if !seen[ln] {
				cells[i].Outputs = append(cells[i].Outputs, ln)
				seen[ln] = true
			}
		}
		if len(cells[i].Outputs) > maxColabCellOutputLines {
			cells[i].Outputs = append([]string(nil), cells[i].Outputs[len(cells[i].Outputs)-maxColabCellOutputLines:]...)
		}
		break
	}
}

func (m *colabRuntimeManager) startReattachedSession(
	acc Account,
	cfg ColabSessionConfig,
	chosen colabAssignment,
	kernelID, activeCellID string,
	isBusy bool,
	snap *ColabWorkloadSnapshot,
) {
	harvested := m.harvestTailerLinesForKernel(acc.ID, chosen.Endpoint, kernelID)
	cells, logs, execSeq := restoreForNewLiveSession(cfg)
	prepareReattachedCells(cells, activeCellID, kernelID, isBusy, snap, harvested)

	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now().Unix()
	gpuName := ""
	if snap != nil {
		gpuName = snap.GPUName
	}
	live := &colabLiveSession{
		cfg:            cfg,
		email:          acc.Email,
		status:         colabStatusStarting,
		statusText:     fmt.Sprintf("正在重连云端实例 %s...", chosen.Endpoint),
		endpoint:       chosen.Endpoint,
		kernelID:       kernelID,
		assignedGPU:    gpuName,
		attachURL:      buildColabDirectAttachURL(colabBaseURL, chosen.Endpoint),
		activeCellID:   activeCellID,
		connectOnly:    true,
		targetEndpoint: chosen.Endpoint,
		targetKernelID: kernelID,
		reattachCellID: "",
		startedAt:      now,
		updatedAt:      now,
		execSeq:        execSeq,
		cells:          cells,
		logs:           logs,
		workload:       snap,
		cancel:         cancel,
		done:           make(chan struct{}),
		execCh:         make(chan colabExecTask, colabExecQueueSize),
		stdinCh:        make(chan string, 1),
	}
	if isBusy && activeCellID != "" {
		live.reattachCellID = activeCellID
		live.status = colabStatusExecuting
		live.statusText = fmt.Sprintf("正在重连云端运行中内核 (%s)...", shortKernelTag(kernelID))
	}

	m.mu.Lock()
	m.appendLogLocked(live, fmt.Sprintf("检测到客户端重启前云端内核仍在运行，自动重连：%s（内核 %s）", chosen.Endpoint, shortKernelTag(kernelID)))
	m.sessions[acc.ID] = live
	m.mu.Unlock()
	m.flushPersistedRuntime(live)

	go m.runSessionLoop(ctx, live)
}
