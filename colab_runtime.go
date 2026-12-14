package main

// Colab 单号官方协议托管调度器与 HTTP 接口：
// - 每账号独立持久化配置（colab_sessions 表，account_id UNIQUE），严禁跨号自动切号抢卡；
// - 完整状态机：starting -> hunting（缺货温和单号重试）-> executing（nvidia-smi 验卡 + Drive 断点 + 启动脚本）
//   -> running（心跳保活 + 在线追加 exec）-> reconnecting（断线自动重连续跑）-> idle/stopped（两步 unassign 立刻停表）；
// - 支持官方免重分配直连 URL，在干净独立 Chrome 中随时接管当前云端 A100 实例。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	colabStatusIdle         = "idle"
	colabStatusStarting     = "starting"
	colabStatusHunting      = "hunting"
	colabStatusExecuting    = "executing"
	colabStatusRunning      = "running"
	colabStatusReconnecting = "reconnecting"
	colabStatusStopping     = "stopping"
	colabStatusError        = "error"

	maxColabSessionNameRunes = 48
	maxColabConsoleLines     = 160
	colabTokenRefreshAge     = 40 * time.Minute
	colabStopTimeout         = 25 * time.Second
	colabGPUProbeTimeout     = 45 * time.Second
	colabDriveMountTimeout   = 35 * time.Second
	colabExecQueueSize       = 4
	colabGPUProbeCmd         = "!nvidia-smi --query-gpu=name,memory.total --format=csv,noheader"
)

var (
	errColabSessionNotFound = errors.New("未找到该账号的 Colab 托管任务")

	// 可在单测中调小以毫秒级确定性验证蹲卡重试、心跳保活与断线自动续跑。
	colabHuntRetryInterval = 75 * time.Second
	colabNetRetryInterval  = 15 * time.Second
	colabHeartbeatInterval = 45 * time.Second
	colabReconnectDelay    = 5 * time.Second
	minColabAutoResumeCU   = 2.0
)

type ColabSessionConfig struct {
	ID            int64           `json:"id"`
	AccountID     int64           `json:"account_id"`
	Name          string          `json:"name"`
	GPU           string          `json:"gpu"`
	HighRAM       bool            `json:"high_ram"`
	MountDrive    bool            `json:"mount_drive"`
	CheckpointDir string          `json:"checkpoint_dir"`
	StartupCode   string          `json:"startup_code"`
	Cells         []ColabCellSpec `json:"cells"`
	RuntimeJSON   string          `json:"-"`
	AutoResume    bool            `json:"auto_resume"`
	CreatedAt     int64           `json:"created_at"`
	UpdatedAt     int64           `json:"updated_at"`
}

type ColabSessionView struct {
	AccountID      int64           `json:"account_id"`
	Email          string          `json:"email"`
	Name           string          `json:"name"`
	GPU            string          `json:"gpu"`
	HighRAM        bool            `json:"high_ram"`
	MountDrive     bool            `json:"mount_drive"`
	CheckpointDir  string          `json:"checkpoint_dir"`
	StartupCode    string          `json:"startup_code"`
	AutoResume     bool            `json:"auto_resume"`
	Status         string          `json:"status"`
	StatusText     string          `json:"status_text"`
	Endpoint       string          `json:"endpoint,omitempty"`
	KernelID       string          `json:"kernel_id,omitempty"`
	AssignedGPU    string          `json:"assigned_gpu,omitempty"`
	AttachURL      string          `json:"attach_url,omitempty"`
	ActiveCellID   string          `json:"active_cell_id,omitempty"`
	StartedAt      int64           `json:"started_at,omitempty"`
	NextRetryAt    int64           `json:"next_retry_at,omitempty"`
	AttemptCount   int             `json:"attempt_count"`
	ReconnectCount int             `json:"reconnect_count"`
	LastError      string                 `json:"last_error,omitempty"`
	Cells          []ColabCellView        `json:"cells"`
	Logs           []string               `json:"logs"`
	Workload       *ColabWorkloadSnapshot `json:"workload,omitempty"`
	PendingInput   *ColabPendingInput     `json:"pending_input,omitempty"`
	UpdatedAt      int64                  `json:"updated_at"`
}

type colabSessionStartRequest struct {
	AccountID     int64           `json:"account_id"`
	Name          string          `json:"name"`
	GPU           string          `json:"gpu"`
	HighRAM       *bool           `json:"high_ram,omitempty"`
	MountDrive    *bool           `json:"mount_drive,omitempty"`
	CheckpointDir string          `json:"checkpoint_dir"`
	StartupCode   string          `json:"startup_code"`
	Cells         []ColabCellSpec `json:"cells,omitempty"`
	AutoResume    *bool           `json:"auto_resume,omitempty"`
	ConnectOnly   bool            `json:"connect_only,omitempty"`
	ForceNew      bool            `json:"force_new,omitempty"`
}

type colabSessionStopRequest struct {
	KeepRuntime bool `json:"keep_runtime"`
}

type colabSessionExecRequest struct {
	Code string `json:"code"`
}

/* ───────── Store 持久化（colab_sessions） ───────── */

func scanColabSessionConfig(row interface{ Scan(...any) error }) (ColabSessionConfig, error) {
	var c ColabSessionConfig
	var highRAM, mountDrive, autoResume int
	var cellsJSON string
	err := row.Scan(
		&c.ID, &c.AccountID, &c.Name, &c.GPU, &highRAM, &mountDrive,
		&c.CheckpointDir, &c.StartupCode, &cellsJSON, &c.RuntimeJSON, &autoResume, &c.CreatedAt, &c.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ColabSessionConfig{}, errColabSessionNotFound
	}
	c.HighRAM = highRAM != 0
	c.MountDrive = mountDrive != 0
	c.AutoResume = autoResume != 0
	c.Cells = decodeColabCellsJSON(cellsJSON, c.StartupCode)
	return c, err
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func (s *Store) UpsertColabSessionConfig(c ColabSessionConfig) (ColabSessionConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	cellsJSON := encodeColabCellsJSON(c.Cells)
	_, err := s.db.Exec(
		`INSERT INTO colab_sessions (account_id, name, gpu, high_ram, mount_drive, checkpoint_dir, startup_code, cells_json, auto_resume, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(account_id) DO UPDATE SET
		   name = excluded.name,
		   gpu = excluded.gpu,
		   high_ram = excluded.high_ram,
		   mount_drive = excluded.mount_drive,
		   checkpoint_dir = excluded.checkpoint_dir,
		   startup_code = excluded.startup_code,
		   cells_json = excluded.cells_json,
		   auto_resume = excluded.auto_resume,
		   updated_at = excluded.updated_at`,
		c.AccountID, c.Name, c.GPU, boolToInt(c.HighRAM), boolToInt(c.MountDrive),
		c.CheckpointDir, c.StartupCode, cellsJSON, boolToInt(c.AutoResume), now, now,
	)
	if err != nil {
		return ColabSessionConfig{}, err
	}
	return scanColabSessionConfig(s.db.QueryRow(
		`SELECT id, account_id, name, gpu, high_ram, mount_drive, checkpoint_dir, startup_code, cells_json, runtime_json, auto_resume, created_at, updated_at
		 FROM colab_sessions WHERE account_id = ?`, c.AccountID,
	))
}

func (s *Store) GetColabSessionConfigByAccount(accountID int64) (ColabSessionConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return scanColabSessionConfig(s.db.QueryRow(
		`SELECT id, account_id, name, gpu, high_ram, mount_drive, checkpoint_dir, startup_code, cells_json, runtime_json, auto_resume, created_at, updated_at
		 FROM colab_sessions WHERE account_id = ?`, accountID,
	))
}

func (s *Store) ListColabSessionConfigs() ([]ColabSessionConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT id, account_id, name, gpu, high_ram, mount_drive, checkpoint_dir, startup_code, cells_json, runtime_json, auto_resume, created_at, updated_at
		 FROM colab_sessions ORDER BY updated_at DESC, id DESC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ColabSessionConfig, 0)
	for rows.Next() {
		cfg, err := scanColabSessionConfig(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, cfg)
	}
	return out, rows.Err()
}

func (s *Store) DeleteColabSessionConfigByAccount(accountID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM colab_sessions WHERE account_id = ?`, accountID)
	return err
}

func (s *Store) SaveColabSessionRuntimeJSON(accountID int64, runtimeJSON string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE colab_sessions SET runtime_json = ? WHERE account_id = ?`, runtimeJSON, accountID)
	return err
}

/* ───────── 托管运行时管理器 ───────── */

type colabExecTask struct {
	code   string
	cellID string
	runAll bool
}

type colabLiveSession struct {
	cfg             ColabSessionConfig
	email           string
	status          string
	statusText      string
	endpoint        string
	runtimeURL      string
	proxyToken      string
	kernelID        string
	assignedGPU     string
	attachURL       string
	activeCellID    string
	initialCellID   string
	startedAt       int64
	nextRetryAt     int64
	attemptCount    int
	reconnectCount  int
	execSeq         int
	lastError       string
	cells            []ColabCellView
	logs             []string
	workload         *ColabWorkloadSnapshot
	connectOnly      bool
	forceNew         bool
	targetEndpoint   string
	targetKernelID   string
	reattachCellID   string
	excludeEndpoints map[string]bool
	pendingInput     *ColabPendingInput
	updatedAt        int64
	cellInterrupted  bool
	persistDirty     bool
	persistTimer     *time.Timer
	lastPersistAt    time.Time

	cancel     context.CancelFunc
	cellCancel context.CancelFunc
	done       chan struct{}
	execCh     chan colabExecTask
	stdinCh    chan string
}

type colabRuntimeManager struct {
	app              *App
	mu               sync.Mutex
	sessions         map[int64]*colabLiveSession
	workloads        map[int64]*ColabWorkloadSnapshot
	inspectorKernels map[string]string
	tailers          map[int64]*colabExternalTailer
}

func (a *App) colabManager() *colabRuntimeManager {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.colabRT == nil {
		a.colabRT = &colabRuntimeManager{
			app:              a,
			sessions:         map[int64]*colabLiveSession{},
			workloads:        map[int64]*ColabWorkloadSnapshot{},
			inspectorKernels: map[string]string{},
			tailers:          map[int64]*colabExternalTailer{},
		}
	}
	return a.colabRT
}

func isColabSessionActiveStatus(st string) bool {
	switch st {
	case colabStatusStarting, colabStatusHunting, colabStatusExecuting, colabStatusRunning, colabStatusReconnecting, colabStatusStopping:
		return true
	}
	return false
}

func (m *colabRuntimeManager) appendLogLocked(s *colabLiveSession, line string) {
	trimmed := strings.TrimRight(line, "\r\n")
	if trimmed == "" {
		return
	}
	ts := time.Now().Format("15:04:05")
	s.logs = append(s.logs, fmt.Sprintf("[%s] %s", ts, trimmed))
	if len(s.logs) > maxColabConsoleLines {
		s.logs = append([]string(nil), s.logs[len(s.logs)-maxColabConsoleLines:]...)
	}
	s.updatedAt = time.Now().Unix()
}

func (m *colabRuntimeManager) appendLog(s *colabLiveSession, line string) {
	m.mu.Lock()
	m.appendLogLocked(s, line)
	m.mu.Unlock()
}

func (m *colabRuntimeManager) setStatus(s *colabLiveSession, status, text string) {
	m.mu.Lock()
	s.status = status
	s.statusText = text
	s.updatedAt = time.Now().Unix()
	m.mu.Unlock()
}

func (m *colabRuntimeManager) snapshotLocked(s *colabLiveSession) ColabSessionView {
	logsCopy := make([]string, len(s.logs))
	copy(logsCopy, s.logs)
	var pendingCopy *ColabPendingInput
	if s.pendingInput != nil {
		cp := *s.pendingInput
		pendingCopy = &cp
	}
	return ColabSessionView{
		AccountID:      s.cfg.AccountID,
		Email:          s.email,
		Name:           s.cfg.Name,
		GPU:            s.cfg.GPU,
		HighRAM:        s.cfg.HighRAM,
		MountDrive:     s.cfg.MountDrive,
		CheckpointDir:  s.cfg.CheckpointDir,
		StartupCode:    s.cfg.StartupCode,
		AutoResume:     s.cfg.AutoResume,
		Status:         s.status,
		StatusText:     s.statusText,
		Endpoint:       s.endpoint,
		KernelID:       s.kernelID,
		AssignedGPU:    s.assignedGPU,
		AttachURL:      s.attachURL,
		ActiveCellID:   s.activeCellID,
		StartedAt:      s.startedAt,
		NextRetryAt:    s.nextRetryAt,
		AttemptCount:   s.attemptCount,
		ReconnectCount: s.reconnectCount,
		LastError:      s.lastError,
		Cells:          cloneCellViews(s.cells),
		Logs:           logsCopy,
		Workload:       m.mergeTailerIntoSnapshotLocked(s.cfg.AccountID, s.workload),
		PendingInput:   pendingCopy,
		UpdatedAt:      s.updatedAt,
	}
}

func (m *colabRuntimeManager) liveConfig(s *colabLiveSession) ColabSessionConfig {
	m.mu.Lock()
	cfg := s.cfg
	if len(cfg.Cells) > 0 {
		cellsCopy := make([]ColabCellSpec, len(cfg.Cells))
		copy(cellsCopy, cfg.Cells)
		cfg.Cells = cellsCopy
	}
	m.mu.Unlock()
	return cfg
}

func (m *colabRuntimeManager) viewFor(acc Account, cfg ColabSessionConfig) ColabSessionView {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[acc.ID]; ok {
		s.email = acc.Email
		if s.workload == nil && m.workloads[acc.ID] != nil {
			s.workload = m.workloads[acc.ID]
		}
		return m.snapshotLocked(s)
	}
	wl := m.mergeTailerIntoSnapshotLocked(acc.ID, m.workloads[acc.ID])
	attachURL := ""
	if wl != nil {
		attachURL = wl.AttachURL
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
		AttachURL:     attachURL,
		Cells:         cells,
		Logs:          logs,
		Workload:      wl,
		UpdatedAt:     cfg.UpdatedAt,
	}
}

func (m *colabRuntimeManager) listViews() ([]ColabSessionView, error) {
	cfgs, err := m.app.store.ListColabSessionConfigs()
	if err != nil {
		return nil, err
	}
	accs, err := m.app.store.ListAccounts()
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]Account, len(accs))
	for _, acc := range accs {
		byID[acc.ID] = acc
	}
	seen := make(map[int64]bool, len(cfgs))
	out := make([]ColabSessionView, 0, len(cfgs))
	for _, cfg := range cfgs {
		acc, ok := byID[cfg.AccountID]
		if !ok {
			continue
		}
		seen[cfg.AccountID] = true
		out = append(out, m.viewFor(acc, cfg))
	}
	m.mu.Lock()
	extraIDs := make([]int64, 0, len(m.workloads))
	for id := range m.workloads {
		if !seen[id] {
			extraIDs = append(extraIDs, id)
		}
	}
	m.mu.Unlock()
	for _, id := range extraIDs {
		if acc, ok := byID[id]; ok {
			out = append(out, m.viewForAccount(acc))
		}
	}
	return out, nil
}

func (m *colabRuntimeManager) startSession(acc Account, cfg ColabSessionConfig) ColabSessionView {
	return m.startSessionWithOptions(acc, cfg, "", false, false)
}

func (m *colabRuntimeManager) startSessionWithInitialCell(acc Account, cfg ColabSessionConfig, onlyCellID string) ColabSessionView {
	return m.startSessionWithOptions(acc, cfg, onlyCellID, false, false)
}

func (m *colabRuntimeManager) startSessionWithOptions(acc Account, cfg ColabSessionConfig, onlyCellID string, connectOnly, forceNew bool) ColabSessionView {
	return m.startSessionInternal(acc, cfg, onlyCellID, connectOnly, forceNew, "")
}

func (m *colabRuntimeManager) startSessionOnEndpoint(acc Account, cfg ColabSessionConfig, targetEndpoint string) ColabSessionView {
	return m.startSessionInternal(acc, cfg, "", true, false, strings.TrimSpace(targetEndpoint))
}

func (m *colabRuntimeManager) startSessionInternal(acc Account, cfg ColabSessionConfig, onlyCellID string, connectOnly, forceNew bool, targetEndpoint string) ColabSessionView {
	m.stopRunnerOnly(acc.ID)

	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now().Unix()
	m.mu.Lock()
	prevWorkload := m.workloads[acc.ID]
	m.mu.Unlock()
	restoredCells, restoredLogs, restoredSeq := restoreForNewLiveSession(cfg)
	live := &colabLiveSession{
		cfg:            cfg,
		email:          acc.Email,
		status:         colabStatusStarting,
		statusText:     fmt.Sprintf("正在为 %s 连接 %s GPU...", acc.Email, cfg.GPU),
		initialCellID:  onlyCellID,
		connectOnly:    connectOnly,
		forceNew:       forceNew,
		targetEndpoint: targetEndpoint,
		startedAt:      now,
		updatedAt:      now,
		execSeq:        restoredSeq,
		cells:          restoredCells,
		logs:           restoredLogs,
		workload:       prevWorkload,
		cancel:         cancel,
		done:           make(chan struct{}),
		execCh:         make(chan colabExecTask, colabExecQueueSize),
		stdinCh:        make(chan string, 1),
	}
	m.mu.Lock()
	modeHint := "单号托管，绝不自动换号"
	if targetEndpoint != "" {
		modeHint = "切换绑定目标实例 " + targetEndpoint + "（不自动执行单元格）"
	} else if forceNew && connectOnly {
		modeHint = "提前另开新实例热备模式，保留旧实例且不自动执行单元格"
	} else if connectOnly {
		modeHint = "仅连接待命模式，不自动执行单元格"
	} else if forceNew {
		modeHint = "提前另开新实例热备模式，保留已有旧实例不中断"
	}
	m.appendLogLocked(live, fmt.Sprintf("任务启动：目标 %s%s（%s）", cfg.GPU, map[bool]string{true: " · 高内存", false: ""}[cfg.HighRAM], modeHint))
	m.sessions[acc.ID] = live
	view := m.snapshotLocked(live)
	m.mu.Unlock()

	go m.runSessionLoop(ctx, live)
	return view
}

func (m *colabRuntimeManager) stopRunnerOnly(accountID int64) {
	m.mu.Lock()
	prev := m.sessions[accountID]
	var cancel context.CancelFunc
	var done chan struct{}
	if prev != nil {
		cancel, done = prev.cancel, prev.done
	}
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
}

func (m *colabRuntimeManager) stopSession(accountID int64, unassign bool) (ColabSessionView, error) {
	acc, err := m.app.store.GetAccount(accountID)
	if err != nil {
		return ColabSessionView{}, err
	}
	cfg, cfgErr := m.app.store.GetColabSessionConfigByAccount(accountID)

	m.mu.Lock()
	live := m.sessions[accountID]
	var endpoint, runtimeURL, proxyToken, kernelID string
	var cancel context.CancelFunc
	var done chan struct{}
	if live != nil {
		endpoint, runtimeURL, proxyToken, kernelID = live.endpoint, live.runtimeURL, live.proxyToken, live.kernelID
		cancel, done = live.cancel, live.done
		live.status = colabStatusStopping
		live.statusText = "正在停止并释放云端 GPU..."
		live.nextRetryAt = 0
		m.appendLogLocked(live, "收到停止指令，正在释放云端实例...")
	}
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
	var releaseErr error
	if unassign && endpoint != "" {
		m.stopTailerForEndpoint(accountID, endpoint)
		releaseErr = m.releaseCloudRuntime(acc, endpoint, runtimeURL, proxyToken, kernelID)
	}

	m.mu.Lock()
	if live != nil {
		live.endpoint, live.runtimeURL, live.proxyToken, live.kernelID, live.attachURL = "", "", "", "", ""
		live.activeCellID = ""
		live.nextRetryAt = 0
		if releaseErr != nil {
			live.status = colabStatusError
			live.lastError = releaseErr.Error()
			live.statusText = "本地已停止，云端释放失败"
			m.appendLogLocked(live, "云端释放失败："+releaseErr.Error())
		} else {
			live.status = colabStatusIdle
			live.lastError = ""
			live.statusText = "已停止并释放 GPU"
			if unassign {
				live.workload = nil
				delete(m.workloads, accountID)
				if endpoint != "" {
					delete(m.inspectorKernels, endpoint)
				}
			}
			m.appendLogLocked(live, "已彻底销毁云端 GPU 实例，停止扣费")
		}
		view := m.snapshotLocked(live)
		m.mu.Unlock()
		m.flushPersistedRuntime(live)
		return view, releaseErr
	}
	m.mu.Unlock()
	if cfgErr != nil {
		return ColabSessionView{AccountID: acc.ID, Email: acc.Email, Status: colabStatusIdle, StatusText: "未启动", Logs: []string{}}, nil
	}
	cells, logs := restorePersistedCellsAndLogs(cfg)
	return ColabSessionView{
		AccountID: acc.ID, Email: acc.Email, Name: cfg.Name, GPU: cfg.GPU, HighRAM: cfg.HighRAM,
		MountDrive: cfg.MountDrive, CheckpointDir: cfg.CheckpointDir, StartupCode: cfg.StartupCode,
		AutoResume: cfg.AutoResume, Status: colabStatusIdle, StatusText: "已停止",
		Cells: cells, Logs: logs, UpdatedAt: cfg.UpdatedAt,
	}, nil
}

func (m *colabRuntimeManager) releaseCloudRuntime(acc Account, endpoint, runtimeURL, proxyToken, kernelID string) error {
	if strings.TrimSpace(acc.ColabRefreshToken) == "" {
		return nil
	}
	st, err := m.app.store.GetSettings()
	if err != nil {
		return err
	}
	g, err := newGoogleClient(proxyFor(acc, st))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), colabStopTimeout)
	defer cancel()
	accessToken, err := refreshColabAccessToken(ctx, g, acc.ColabRefreshToken)
	if err != nil {
		return err
	}
	deleteColabJupyterKernel(ctx, g, runtimeURL, proxyToken, kernelID)
	cli := newColabTunnelClient(g)
	if err := cli.unassignRuntime(ctx, accessToken, endpoint); err != nil {
		return err
	}
	if _, _, err := m.app.syncAccountColabWithToken(ctx, g, acc, accessToken); err != nil {
		log.Printf("释放 %s Colab 实例后刷新 CU 失败：%s", acc.Email, sanitizeEventDetail(err.Error()))
	}
	m.app.logEvent(acc.ID, acc.Email, eventColab, levelInfo, "已销毁云端 Colab 实例并停表", endpoint)
	return nil
}

func (m *colabRuntimeManager) queueExec(accountID int64, code string) (ColabSessionView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	live, ok := m.sessions[accountID]
	if !ok || live.status != colabStatusRunning {
		return ColabSessionView{}, errors.New("当前账号没有处于「运行中」的 Colab 内核，暂不可投递指令")
	}
	select {
	case live.execCh <- colabExecTask{code: code}:
		m.appendLogLocked(live, "已投递在线执行指令，正在发送至云端内核...")
		return m.snapshotLocked(live), nil
	default:
		return ColabSessionView{}, errors.New("指令队列已满，请等待当前命令执行完毕")
	}
}

func (m *colabRuntimeManager) tryQueueCellRun(accountID int64, cellID string, runAll bool) (ColabSessionView, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	live, ok := m.sessions[accountID]
	if !ok || !isColabSessionActiveStatus(live.status) || live.status == colabStatusStopping {
		return ColabSessionView{}, false, nil
	}
	if live.status != colabStatusRunning {
		return ColabSessionView{}, false, errors.New("当前 GPU 仍在准备或执行中，请等待就绪或先点「中断」")
	}
	select {
	case live.execCh <- colabExecTask{cellID: cellID, runAll: runAll}:
		if runAll {
			m.appendLogLocked(live, "已排队：按序执行全部代码单元格...")
		} else {
			m.appendLogLocked(live, "已排队：执行指定代码单元格...")
		}
		return m.snapshotLocked(live), true, nil
	default:
		return ColabSessionView{}, false, errors.New("执行队列已满，请等待当前单元格执行完毕")
	}
}

func (m *colabRuntimeManager) getAttachURL(accountID int64) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if live, ok := m.sessions[accountID]; ok && strings.TrimSpace(live.attachURL) != "" {
		return live.attachURL, nil
	}
	if wl := m.workloads[accountID]; wl != nil && strings.TrimSpace(wl.AttachURL) != "" {
		return wl.AttachURL, nil
	}
	return "", errors.New("当前尚未分配到运行中的云端实例，暂不可浏览器接管")
}

/* ───────── 后台状态机主循环 ───────── */

type colabLoopSessionState struct {
	mu           sync.Mutex
	acc          Account
	proxyRaw     string
	g            *googleClient
	cli          *colabTunnelClient
	accessToken  string
	tokenFetched time.Time
	assignment   colabAssignment
	kernelID     string
}

func (m *colabRuntimeManager) runSessionLoop(ctx context.Context, live *colabLiveSession) {
	defer notePanic("Colab 托管调度")
	defer close(live.done)
	defer m.flushPersistedRuntime(live)

	for {
		if ctx.Err() != nil {
			return
		}
		state, retry, err := m.acquireAndPrepareRuntime(ctx, live)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if retry {
				if !m.waitHuntRetry(ctx, live, err) {
					return
				}
				continue
			}
			m.failSession(live, err)
			return
		}
		disconnected, err := m.driveAssignedRuntime(ctx, live, state)
		if ctx.Err() != nil {
			return
		}
		if err != nil && !disconnected {
			m.failSession(live, err)
			return
		}
		if !m.liveConfig(live).AutoResume {
			m.failSession(live, errors.New("云端 GPU 实例已断开（未开启断线自动重连续跑）"))
			return
		}
		if !m.prepareAutoReconnect(ctx, live) {
			return
		}
	}
}

func (m *colabRuntimeManager) acquireAndPrepareRuntime(ctx context.Context, live *colabLiveSession) (*colabLoopSessionState, bool, error) {
	cfg := m.liveConfig(live)
	acc, st, g, accessToken, err := m.prepareAccountAuth(ctx, cfg.AccountID)
	if err != nil {
		return nil, isColabRetryableNetError(err), err
	}
	cli := newColabTunnelClient(g)
	if detail, err := cli.fetchCCUInfo(ctx, accessToken); err == nil {
		_, _ = m.app.store.UpdatePerks(acc.ID, func(p *AccountPerks) (bool, error) {
			applyColabDetailToPerks(p, detail, time.Now())
			return true, nil
		})
		if detail.CU > 0 && detail.CU < minColabAutoResumeCU {
			return nil, false, fmt.Errorf("剩余计算单元仅 %.1f CU（低于 %.1f CU 安全下限），已停止自动开卡", detail.CU, minColabAutoResumeCU)
		}
	}
	nbh, err := newColabNotebookHash()
	if err != nil {
		return nil, false, err
	}
	asgn, err := m.acquireTargetOrAssign(ctx, live, cli, accessToken, nbh, cfg)
	if err != nil {
		if errors.Is(err, errColabOutOfStock) || isColabRetryableNetError(err) {
			return nil, true, err
		}
		return nil, false, err
	}
	kernelID, err := m.acquireOrEnsureKernel(ctx, live, g, asgn.RuntimeProxyInfo.URL, asgn.RuntimeProxyInfo.Token)
	if err != nil {
		// 绝不因内核握手超时或唤醒瞬时断网自动销毁已分配/已有 GPU，保留云端实例待下轮温和重连。
		return nil, true, fmt.Errorf("云端实例 %s 内核暂未就绪，已保留 GPU 稍后自动重连（%v）", asgn.Endpoint, err)
	}
	attachURL := buildColabDirectAttachURL(cli.baseURL, asgn.Endpoint)
	m.recordAssignedRuntime(live, asgn, kernelID, attachURL)
	m.app.logEvent(acc.ID, acc.Email, eventColab, levelOK, fmt.Sprintf("已自动分配 %s 实例", cfg.GPU), asgn.Endpoint)
	return &colabLoopSessionState{
		acc: acc, proxyRaw: proxyFor(acc, st), g: g, cli: cli,
		accessToken: accessToken, tokenFetched: time.Now(),
		assignment: asgn, kernelID: kernelID,
	}, false, nil
}

func (m *colabRuntimeManager) acquireTargetOrAssign(
	ctx context.Context,
	live *colabLiveSession,
	cli *colabTunnelClient,
	accessToken, nbh string,
	cfg ColabSessionConfig,
) (colabAssignment, error) {
	m.mu.Lock()
	targetEp := live.targetEndpoint
	m.mu.Unlock()
	if targetEp != "" {
		m.setStatus(live, colabStatusStarting, fmt.Sprintf("正在绑定并接入指定实例 %s...", targetEp))
		m.appendLog(live, "正在切换到指定云端实例："+targetEp)
		items, err := cli.listAssignments(ctx, accessToken)
		if err != nil {
			return colabAssignment{}, err
		}
		for _, it := range items {
			if it.Endpoint == targetEp && it.RuntimeProxyInfo.URL != "" {
				it.Adopted = true
				return it, nil
			}
		}
		m.mu.Lock()
		live.targetEndpoint = ""
		m.mu.Unlock()
		return colabAssignment{}, errors.New("目标云端实例已不存在，无法绑定切换")
	}
	exclude := m.captureExcludedEndpoints(ctx, live, cli, accessToken)
	shapeLabel := map[bool]string{true: " 高内存", false: ""}[cfg.HighRAM]
	if len(exclude) > 0 {
		m.setStatus(live, colabStatusStarting, fmt.Sprintf("正在保留旧实例并另开全新 %s%s 实例（通常需 20~90 秒）...", cfg.GPU, shapeLabel))
		m.appendLog(live, fmt.Sprintf("跳过已有 %d 台旧实例，正在向 Google Colab 额外申请全新 %s%s 热备实例...", len(exclude), cfg.GPU, shapeLabel))
	} else {
		m.setStatus(live, colabStatusStarting, fmt.Sprintf("正在申请并冷启动 %s%s 实例（通常需 20~90 秒）...", cfg.GPU, shapeLabel))
		m.appendLog(live, fmt.Sprintf("正在向 Google Colab 申请分配 %s%s 实例（冷启动通常需 20~90 秒，请稍候）...", cfg.GPU, shapeLabel))
	}
	return cli.assignRuntimeWithExclude(ctx, accessToken, nbh, cfg.GPU, cfg.HighRAM, exclude)
}

func (m *colabRuntimeManager) captureExcludedEndpoints(
	ctx context.Context,
	live *colabLiveSession,
	cli *colabTunnelClient,
	accessToken string,
) map[string]bool {
	m.mu.Lock()
	needCapture := live.forceNew
	var out map[string]bool
	if !needCapture && len(live.excludeEndpoints) > 0 {
		out = make(map[string]bool, len(live.excludeEndpoints))
		for k, v := range live.excludeEndpoints {
			out[k] = v
		}
	}
	m.mu.Unlock()
	if !needCapture {
		return out
	}
	captured := map[string]bool{}
	if items, err := cli.listAssignments(ctx, accessToken); err == nil {
		for _, it := range items {
			if ep := strings.TrimSpace(it.Endpoint); ep != "" {
				captured[ep] = true
			}
		}
	}
	if len(captured) > 0 {
		out = make(map[string]bool, len(captured))
		for k, v := range captured {
			out[k] = v
		}
	}
	m.mu.Lock()
	live.forceNew = false
	live.excludeEndpoints = captured
	m.mu.Unlock()
	return out
}

func (m *colabRuntimeManager) prepareAccountAuth(ctx context.Context, accountID int64) (Account, Settings, *googleClient, string, error) {
	acc, err := m.app.store.GetAccount(accountID)
	if err != nil {
		return Account{}, Settings{}, nil, "", err
	}
	if strings.TrimSpace(acc.ColabRefreshToken) == "" {
		return acc, Settings{}, nil, "", errors.New("该账号尚未完成 Colab 官方 OAuth 授权")
	}
	st, err := m.app.store.GetSettings()
	if err != nil {
		return acc, Settings{}, nil, "", err
	}
	g, err := newGoogleClient(proxyFor(acc, st))
	if err != nil {
		return acc, st, nil, "", err
	}
	accessToken, err := refreshColabAccessToken(ctx, g, acc.ColabRefreshToken)
	if err != nil {
		if errors.Is(err, ErrTokenRevoked) {
			_ = m.app.store.SetColabRefreshToken(acc.ID, "")
		}
		return acc, st, g, "", err
	}
	return acc, st, g, accessToken, nil
}

func (m *colabRuntimeManager) recordAssignedRuntime(live *colabLiveSession, asgn colabAssignment, kernelID, attachURL string) {
	m.mu.Lock()
	live.endpoint = asgn.Endpoint
	live.runtimeURL = asgn.RuntimeProxyInfo.URL
	live.proxyToken = asgn.RuntimeProxyInfo.Token
	live.kernelID = kernelID
	live.attachURL = attachURL
	live.nextRetryAt = 0
	live.lastError = ""
	live.status = colabStatusExecuting
	if asgn.Adopted {
		live.statusText = fmt.Sprintf("已复用运行中 %s，正在验卡并执行初始化...", live.cfg.GPU)
		m.appendLogLocked(live, fmt.Sprintf("检测到该账号已有运行中的 %s 实例，已直接复用接管：%s（独立内核 %s）", live.cfg.GPU, asgn.Endpoint, kernelID))
	} else {
		live.statusText = fmt.Sprintf("已分配新 %s，正在验卡并执行初始化...", live.cfg.GPU)
		m.appendLogLocked(live, fmt.Sprintf("新实例分配成功：%s（内核 %s）", asgn.Endpoint, kernelID))
	}
	m.mu.Unlock()
	m.flushPersistedRuntime(live)
}

func (m *colabRuntimeManager) waitHuntRetry(ctx context.Context, live *colabLiveSession, cause error) bool {
	delay := colabHuntRetryInterval
	isStock := errors.Is(cause, errColabOutOfStock)
	if !isStock {
		delay = colabNetRetryInterval
	}
	nextAt := time.Now().Add(delay)
	m.mu.Lock()
	live.attemptCount++
	attempt := live.attemptCount
	live.status = colabStatusHunting
	live.nextRetryAt = nextAt.Unix()
	live.lastError = cause.Error()
	if isStock {
		live.statusText = fmt.Sprintf("%s 暂缺，单号第 %d 次温和蹲卡重试中", live.cfg.GPU, attempt)
	} else {
		live.statusText = fmt.Sprintf("网络/内核暂未就绪，第 %d 次自动重连中（保留 GPU）", attempt)
	}
	m.appendLogLocked(live, fmt.Sprintf("%s（第 %d 次重试，%s 后再试）", cause.Error(), attempt, delay.Round(time.Second)))
	m.mu.Unlock()

	select {
	case <-ctx.Done():
		return false
	case <-time.After(delay):
		return true
	}
}

func (m *colabRuntimeManager) failSession(live *colabLiveSession, err error) {
	m.mu.Lock()
	live.status = colabStatusError
	live.lastError = err.Error()
	live.nextRetryAt = 0
	live.statusText = "已停止（发生错误）"
	m.appendLogLocked(live, "错误："+err.Error())
	email := live.email
	accID := live.cfg.AccountID
	m.mu.Unlock()
	m.app.logEvent(accID, email, eventColab, levelWarn, "Colab 托管任务异常停止", err.Error())
}

func (m *colabRuntimeManager) prepareAutoReconnect(ctx context.Context, live *colabLiveSession) bool {
	m.mu.Lock()
	live.reconnectCount++
	cnt := live.reconnectCount
	live.endpoint, live.runtimeURL, live.proxyToken, live.kernelID, live.attachURL = "", "", "", "", ""
	live.status = colabStatusReconnecting
	live.statusText = fmt.Sprintf("云端实例已断开，正在第 %d 次自动重连续跑...", cnt)
	live.nextRetryAt = time.Now().Add(colabReconnectDelay).Unix()
	m.appendLogLocked(live, fmt.Sprintf("检测到云端实例断开，%s 后自动重申请 %s 并继续执行...", colabReconnectDelay.Round(time.Second), live.cfg.GPU))
	email := live.email
	accID := live.cfg.AccountID
	m.mu.Unlock()
	m.app.logEvent(accID, email, eventColab, levelWarn, "检测到 Colab 断线，正在自动续卡重跑", fmt.Sprintf("第 %d 次重连", cnt))

	select {
	case <-ctx.Done():
		return false
	case <-time.After(colabReconnectDelay):
		return true
	}
}

func (m *colabRuntimeManager) driveAssignedRuntime(ctx context.Context, live *colabLiveSession, st *colabLoopSessionState) (bool, error) {
	if err := m.runInitialPipeline(ctx, live, st); err != nil {
		if errors.Is(err, errColabKernelDisconnected) {
			return true, err
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		m.appendLog(live, "启动脚本返回异常："+err.Error()+"（实例仍保持运行，可通过在线指令排查或一键释放）")
	}
	m.setStatus(live, colabStatusRunning, fmt.Sprintf("%s 运行中（心跳保活与 CU 监控已开启）", m.liveConfig(live).GPU))
	return m.runIdleHeartbeatLoop(ctx, live, st)
}

func (m *colabRuntimeManager) runInitialPipeline(ctx context.Context, live *colabLiveSession, st *colabLoopSessionState) error {
	if reattachID := m.consumeReattachCellID(live); reattachID != "" {
		return m.watchReattachedLiveCell(ctx, live, st, reattachID)
	}
	cfg := m.liveConfig(live)
	if err := m.runGPUProbeStep(ctx, live, st); err != nil {
		return err
	}
	m.refreshLiveWorkload(ctx, live, st)
	m.mu.Lock()
	connectOnly := live.connectOnly
	m.mu.Unlock()
	if connectOnly {
		m.appendLog(live, "GPU 实例已就绪并开启心跳保活，请点击下方单元格 ▶ 手动运行（未自动执行单元格）")
		return nil
	}
	if cfg.MountDrive {
		if err := m.runDriveMountStep(ctx, live, st, cfg.CheckpointDir); err != nil {
			return err
		}
	}
	// 3. 按单元格顺序执行（断线重连后始终整本重跑；首次开卡若由单格 ▶ 触发则只跑该格）
	m.mu.Lock()
	onlyID := live.initialCellID
	live.initialCellID = ""
	hasCells := len(live.cells) > 0
	startupCode := live.cfg.StartupCode
	gpu := live.cfg.GPU
	m.mu.Unlock()
	if hasCells {
		return m.runCellSequence(ctx, live, st, onlyID)
	}
	if code := strings.TrimSpace(startupCode); code != "" {
		m.setStatus(live, colabStatusExecuting, fmt.Sprintf("%s 正在执行启动/续训脚本...", gpu))
		m.appendLog(live, "开始执行自定义启动脚本...")
		if err := m.execWithHeartbeat(ctx, live, st, code, func(line string) {
			m.appendLog(live, line)
		}); err != nil {
			return err
		}
		m.appendLog(live, "启动脚本执行完成")
	}
	return nil
}

func (m *colabRuntimeManager) runGPUProbeStep(ctx context.Context, live *colabLiveSession, st *colabLoopSessionState) error {
	probeCtx, cancel := context.WithTimeout(ctx, colabGPUProbeTimeout)
	defer cancel()
	var gpuLines []string
	err := m.execWithHeartbeat(probeCtx, live, st, colabGPUProbeCmd, func(line string) {
		gpuLines = append(gpuLines, line)
		m.appendLog(live, line)
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return fmt.Errorf("%w（nvidia-smi 验卡超时）", errColabKernelDisconnected)
		}
		return err
	}
	if len(gpuLines) > 0 {
		gpuInfo := strings.TrimSpace(gpuLines[0])
		m.mu.Lock()
		live.assignedGPU = gpuInfo
		m.mu.Unlock()
		m.appendLog(live, "硬件验卡通过："+gpuInfo)
	}
	m.setStatus(live, colabStatusExecuting, "硬件验卡完成，正在准备运行环境并执行单元格...")
	return nil
}

func (m *colabRuntimeManager) makeDriveColabReqHandler(
	live *colabLiveSession,
	st *colabLoopSessionState,
) func(context.Context, jupyterEnvelope) error {
	var propOnce sync.Once
	return func(reqCtx context.Context, env jupyterEnvelope) error {
		var payload struct {
			Request struct {
				AuthType string `json:"authType"`
			} `json:"request"`
		}
		if json.Unmarshal(env.Content, &payload) == nil && payload.Request.AuthType == "dfs_ephemeral" {
			propOnce.Do(func() {
				st.mu.Lock()
				tok, ep := st.accessToken, st.assignment.Endpoint
				st.mu.Unlock()
				if err := st.cli.propagateDriveCredentials(reqCtx, tok, ep); err != nil {
					m.appendLog(live, "提示："+err.Error()+"（将自动回退本地目录继续执行，不阻塞单元格）")
				}
			})
		}
		return nil
	}
}

func (m *colabRuntimeManager) runDriveMountStep(ctx context.Context, live *colabLiveSession, st *colabLoopSessionState, ckptDir string) error {
	driveCtx, cancel := context.WithTimeout(ctx, colabDriveMountTimeout)
	defer cancel()

	err := m.execRichWithHeartbeat(driveCtx, live, st, buildManagedDrivePrelude(ckptDir), jupyterOutputCallbacks{
		onLine:         func(line string) { m.appendLog(live, line) },
		onColabRequest: m.makeDriveColabReqHandler(live, st),
	})
	if err != nil {
		if errors.Is(err, errColabKernelDisconnected) {
			return err
		}
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			m.appendLog(live, "提示：Google Drive 挂载等待超时，已跳过并继续执行后续单元格")
		}
	}
	return nil
}

func buildManagedDrivePrelude(ckptDir string) string {
	return fmt.Sprintf(
		"import os\n"+
			"from pathlib import Path\n"+
			"CKPT_DIR = Path('/content/drive/MyDrive/%s')\n"+
			"try:\n"+
			"    from google.colab import drive\n"+
			"    drive.mount('/content/drive', force_remount=False)\n"+
			"    CKPT_DIR.mkdir(parents=True, exist_ok=True)\n"+
			"    print('Google Drive 断点目录就绪:', CKPT_DIR)\n"+
			"except Exception as _e:\n"+
			"    CKPT_DIR = Path('/content/%s')\n"+
			"    CKPT_DIR.mkdir(parents=True, exist_ok=True)\n"+
			"    print('云盘暂未自动挂载，已回退本地临时目录:', CKPT_DIR, '原因:', _e)\n"+
			"def find_latest_checkpoint(patterns=('*.pt','*.pth','*.ckpt','*.safetensors')):\n"+
			"    files = [p for pat in patterns for p in CKPT_DIR.glob(pat) if p.is_file()]\n"+
			"    return max(files, key=lambda p: p.stat().st_mtime) if files else None\n"+
			"def save_checkpoint_atomic(write_fn, filename='latest.pt'):\n"+
			"    target = CKPT_DIR / filename\n"+
			"    tmp = CKPT_DIR / (filename + '.tmp')\n"+
			"    write_fn(tmp)\n"+
			"    os.replace(tmp, target)\n"+
			"    return target\n",
		ckptDir, ckptDir,
	)
}

func (m *colabRuntimeManager) execWithHeartbeat(
	ctx context.Context,
	live *colabLiveSession,
	st *colabLoopSessionState,
	code string,
	onLine func(string),
) error {
	return m.execRichWithHeartbeat(ctx, live, st, code, jupyterOutputCallbacks{onLine: onLine})
}

func (m *colabRuntimeManager) execRichWithHeartbeat(
	ctx context.Context,
	live *colabLiveSession,
	st *colabLoopSessionState,
	code string,
	cb jupyterOutputCallbacks,
) error {
	execCtx, execCancel := context.WithCancel(ctx)
	defer execCancel()
	hbDone := make(chan struct{})
	var hbDisconnected bool
	var hbMu sync.Mutex

	st.mu.Lock()
	proxyRaw := st.proxyRaw
	rtURL := st.assignment.RuntimeProxyInfo.URL
	rtToken := st.assignment.RuntimeProxyInfo.Token
	kernelID := st.kernelID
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

	err := executeColabJupyterRich(execCtx, proxyRaw, rtURL, rtToken, kernelID, code, cb)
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

func (m *colabRuntimeManager) runIdleHeartbeatLoop(ctx context.Context, live *colabLiveSession, st *colabLoopSessionState) (bool, error) {
	ticker := time.NewTicker(colabHeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case task := <-live.execCh:
			var err error
			if task.runAll || task.cellID != "" {
				targetID := task.cellID
				if task.runAll {
					targetID = ""
				}
				err = m.runCellSequence(ctx, live, st, targetID)
			} else {
				m.setStatus(live, colabStatusExecuting, fmt.Sprintf("%s 正在执行在线指令...", m.liveConfig(live).GPU))
				err = m.execWithHeartbeat(ctx, live, st, task.code, func(line string) {
					m.appendLog(live, line)
				})
				if err != nil && ctx.Err() == nil && !errors.Is(err, errColabKernelDisconnected) {
					m.appendLog(live, "指令执行返回错误："+err.Error())
				}
			}
			if errors.Is(err, errColabKernelDisconnected) {
				return true, err
			}
			m.setStatus(live, colabStatusRunning, fmt.Sprintf("%s 运行中（心跳保活与 CU 监控已开启）", m.liveConfig(live).GPU))
		case <-ticker.C:
			alive, err := m.heartbeatOnce(ctx, live, st)
			if err != nil && errors.Is(err, ErrTokenRevoked) {
				return false, err
			}
			if !alive {
				return true, errColabKernelDisconnected
			}
			m.refreshLiveWorkload(ctx, live, st)
		}
	}
}

func needsColabTokenRefresh(tokenFetched time.Time) bool {
	if tokenFetched.IsZero() {
		return true
	}
	if time.Since(tokenFetched) >= colabTokenRefreshAge {
		return true
	}
	// 系统休眠期间单调时钟会暂停，Round(0) 剥离单调时钟以核对真实墙钟差值。
	return time.Since(tokenFetched.Round(0)) >= colabTokenRefreshAge
}

func (m *colabRuntimeManager) refreshLoopAccessToken(ctx context.Context, st *colabLoopSessionState) (string, error) {
	fresh, err := refreshColabAccessToken(ctx, st.g, st.acc.ColabRefreshToken)
	if err != nil {
		if errors.Is(err, ErrTokenRevoked) {
			_ = m.app.store.SetColabRefreshToken(st.acc.ID, "")
		}
		return "", err
	}
	st.mu.Lock()
	st.accessToken = fresh
	st.tokenFetched = time.Now()
	st.mu.Unlock()
	return fresh, nil
}

func (m *colabRuntimeManager) heartbeatOnce(ctx context.Context, live *colabLiveSession, st *colabLoopSessionState) (bool, error) {
	st.mu.Lock()
	accessToken := st.accessToken
	tokenFetched := st.tokenFetched
	endpoint := st.assignment.Endpoint
	st.mu.Unlock()

	if needsColabTokenRefresh(tokenFetched) {
		fresh, err := m.refreshLoopAccessToken(ctx, st)
		if err != nil {
			if errors.Is(err, ErrTokenRevoked) {
				return false, err
			}
			return true, err
		}
		accessToken = fresh
	}
	items, err := st.cli.listAssignments(ctx, accessToken)
	if err != nil && errors.Is(err, ErrTokenRevoked) {
		// 休眠唤醒后 access_token 可能先于本地计时过期，收到 401 时先用 refresh_token 刷新重试一次。
		fresh, rerr := m.refreshLoopAccessToken(ctx, st)
		if rerr != nil {
			if errors.Is(rerr, ErrTokenRevoked) {
				return false, rerr
			}
			return true, rerr
		}
		accessToken = fresh
		items, err = st.cli.listAssignments(ctx, accessToken)
	}
	if err != nil {
		if errors.Is(err, ErrTokenRevoked) {
			return false, err
		}
		return true, err
	}
	found := false
	for _, it := range items {
		if it.Endpoint == endpoint {
			found = true
			if it.RuntimeProxyInfo.Token != "" {
				st.mu.Lock()
				st.assignment.RuntimeProxyInfo.Token = it.RuntimeProxyInfo.Token
				if it.RuntimeProxyInfo.URL != "" {
					st.assignment.RuntimeProxyInfo.URL = it.RuntimeProxyInfo.URL
				}
				st.mu.Unlock()
				m.mu.Lock()
				live.proxyToken = it.RuntimeProxyInfo.Token
				if it.RuntimeProxyInfo.URL != "" {
					live.runtimeURL = it.RuntimeProxyInfo.URL
				}
				m.mu.Unlock()
			}
			break
		}
	}
	if _, _, err := m.app.syncAccountColabWithToken(ctx, st.g, st.acc, accessToken); err != nil {
		log.Printf("心跳刷新 %s Colab CU 失败：%s", st.acc.Email, sanitizeEventDetail(err.Error()))
	}
	return found, nil
}

/* ───────── 供 OAuth 回调与删号复用的内部入口 ───────── */

func (a *App) startSavedColabSessionAfterAuth(accountID int64) error {
	acc, err := a.store.GetAccount(accountID)
	if err != nil {
		return err
	}
	cfg, err := a.store.GetColabSessionConfigByAccount(accountID)
	if err != nil {
		return err
	}
	a.colabManager().startSession(acc, cfg)
	return nil
}

func (a *App) cleanupAccountColabSession(accountID int64) {
	_, _ = a.colabManager().stopSession(accountID, true)
	m := a.colabManager()
	m.stopTailer(accountID)
	m.mu.Lock()
	delete(m.sessions, accountID)
	delete(m.workloads, accountID)
	m.mu.Unlock()
	_ = a.store.DeleteColabSessionConfigByAccount(accountID)
}

/* ───────── HTTP 处理器 ───────── */

func normalizeColabSessionInput(req colabSessionStartRequest) (ColabSessionConfig, error) {
	if req.AccountID <= 0 {
		return ColabSessionConfig{}, errors.New("请先选择要开卡的账号")
	}
	gpu, err := normalizeColabGPU(req.GPU)
	if err != nil {
		return ColabSessionConfig{}, err
	}
	ckptDir, err := normalizeColabCheckpointDir(req.CheckpointDir)
	if err != nil {
		return ColabSessionConfig{}, err
	}
	cells, err := normalizeColabCells(req.Cells, req.StartupCode)
	if err != nil {
		return ColabSessionConfig{}, err
	}
	if len(req.Cells) == 0 {
		if err := checkColabCodeSafety(req.StartupCode); err != nil {
			return ColabSessionConfig{}, err
		}
	}
	name := strings.TrimSpace(req.Name)
	if len([]rune(name)) > maxColabSessionNameRunes {
		return ColabSessionConfig{}, fmt.Errorf("任务名称不能超过 %d 个字", maxColabSessionNameRunes)
	}
	if name == "" {
		name = gpu + " 自动托管"
	}
	highRAM, mountDrive, autoResume := true, true, true
	if req.HighRAM != nil {
		highRAM = *req.HighRAM
	}
	if req.MountDrive != nil {
		mountDrive = *req.MountDrive
	}
	if req.AutoResume != nil {
		autoResume = *req.AutoResume
	}
	startup := req.StartupCode
	if len(cells) > 0 {
		startup = joinCellsPreviewCode(cells)
	}
	return ColabSessionConfig{
		AccountID:     req.AccountID,
		Name:          name,
		GPU:           gpu,
		HighRAM:       highRAM,
		MountDrive:    mountDrive,
		CheckpointDir: ckptDir,
		StartupCode:   startup,
		Cells:         cells,
		AutoResume:    autoResume,
	}, nil
}

func (a *App) authorizeAccountColabHandler(w http.ResponseWriter, r *http.Request) {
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
	warning, err := a.startColabOAuthFlow(acc, false)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeLaunched(w, warning)
}

func (a *App) listColabSessionsHandler(w http.ResponseWriter, r *http.Request) {
	views, err := a.colabManager().listViews()
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, views)
}

func (a *App) startColabSessionHandler(w http.ResponseWriter, r *http.Request) {
	var req colabSessionStartRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	cfg, err := normalizeColabSessionInput(req)
	if err != nil {
		writeErr(w, err)
		return
	}
	acc, err := a.store.GetAccount(cfg.AccountID)
	if err != nil {
		writeErr(w, err)
		return
	}
	savedCfg, err := a.store.UpsertColabSessionConfig(cfg)
	if err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(acc.ColabRefreshToken) == "" {
		warning, err := a.startColabOAuthFlow(acc, true)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"needs_auth": true,
			"warning":    warning,
			"session":    a.colabManager().viewFor(acc, savedCfg),
		})
		return
	}
	view := a.colabManager().startSessionWithOptions(acc, savedCfg, "", req.ConnectOnly, req.ForceNew)
	writeJSON(w, http.StatusOK, map[string]any{
		"needs_auth": false,
		"session":    view,
	})
}

func (a *App) stopColabSessionHandler(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req colabSessionStopRequest
	if r.Body != nil {
		if err := readJSON(w, r, &req); err != nil && !errors.Is(err, io.EOF) && !strings.Contains(err.Error(), "EOF") {
			writeErr(w, err)
			return
		}
	}
	view, stopErr := a.colabManager().stopSession(accountID, !req.KeepRuntime)
	if stopErr != nil && view.AccountID == 0 {
		writeErr(w, stopErr)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) execColabSessionHandler(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req colabSessionExecRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	code := strings.TrimSpace(req.Code)
	if code == "" {
		writeErr(w, errors.New("执行代码不能为空"))
		return
	}
	if err := checkColabCodeSafety(code); err != nil {
		writeErr(w, err)
		return
	}
	view, err := a.colabManager().queueExec(accountID, code)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) openColabSessionBrowserHandler(w http.ResponseWriter, r *http.Request) {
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
	var req struct {
		Endpoint string `json:"endpoint"`
	}
	if r.Body != nil {
		_ = readJSON(w, r, &req)
	}
	var attachURL string
	if ep := strings.TrimSpace(req.Endpoint); ep != "" {
		attachURL = buildColabDirectAttachURL(colabBaseURL, ep)
	} else {
		attachURL, err = a.colabManager().getAttachURL(accountID)
		if err != nil {
			writeErr(w, err)
			return
		}
	}
	warning, err := a.launchColabBrowser(acc, attachURL)
	if err != nil {
		writeErr(w, err)
		return
	}
	a.logEvent(acc.ID, acc.Email, eventColab, levelInfo, "已用独立浏览器接管运行中 Colab 实例", attachURL)
	writeJSON(w, http.StatusOK, map[string]string{"url": attachURL, "warning": warning})
}

func (a *App) deleteColabSessionHandler(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	a.cleanupAccountColabSession(accountID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
