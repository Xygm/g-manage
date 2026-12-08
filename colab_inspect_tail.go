package main

// Colab 零内核并行 HTTP 实况采集 + 管理器级无写入只读 IOPub 实时输出监听器：
// - 通过并行 HTTP GET /api/colab/resources、/api/contents/proc/uptime、/api/contents/content、/api/sessions 与 /api/kernels，
//   在不冷启动 Python 内核的情况下 ~2 秒内即可拿到 GPU 型号/显存/利用率、24h 已运行时长、工作目录与网页 Notebook 列表；
// - 在 colabRuntimeManager 级别维护每账号只读 WebSocket 旁路监听器，无论处于打开探测、接管监控还是另开新卡蹲卡阶段，
//   只要检测到外部 busy 网页内核，立刻被动订阅 iopub 实时捕获 execute_input（正在运行的单元格代码）、stream、display_data 与 error；
// - 严禁向外部网页内核发送任何 shell/control 执行帧或 colab.output_ack，保证对浏览器端 100% 无损。

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	colabHTTPTelemetryTimeout = 12 * time.Second
	colabTailerIdleTTL        = 30 * time.Minute
	colabTailerFirstDataWait  = 900 * time.Millisecond
	maxColabTailerLines       = 200
	maxColabActiveCells         = 6
	maxColabRemoteCellCodeRunes = 600
)

type colabHTTPResources struct {
	GPUName      string
	GPUUtilPct   int
	VRAMUsedMiB  int
	VRAMTotalMiB int
	RAMUsedMiB   int
	RAMTotalMiB  int
	DiskUsedGB   int
	DiskTotalGB  int
}

type colabExternalTailer struct {
	mu           sync.Mutex
	accountID    int64
	endpoint     string
	kernelID     string
	notebookName string
	activeCode   string
	execCount    int
	lines        []string
	firstOnce    sync.Once
	firstDataCh  chan struct{}
	cancel       context.CancelFunc
	done         chan struct{}
	lastUsedAt   time.Time
}

func populateColabHTTPTelemetry(
	ctx context.Context,
	g *googleClient,
	rtURL, rtToken string,
	snap *ColabWorkloadSnapshot,
	ownKernels map[string]bool,
) []jupyterKernelInfo {
	subCtx, cancel := context.WithTimeout(ctx, colabHTTPTelemetryTimeout)
	defer cancel()

	var (
		wg        sync.WaitGroup
		notebooks []ColabRemoteNotebook
		kernels   []jupyterKernelInfo
		res       colabHTTPResources
		uptimeSec int64
		files     []ColabRemoteFile
	)
	wg.Add(4)
	go func() {
		defer wg.Done()
		notebooks, kernels = fetchColabRemoteNotebooksWithFallback(subCtx, g, rtURL, rtToken, ownKernels)
	}()
	go func() {
		defer wg.Done()
		res = fetchColabHTTPResources(subCtx, g, rtURL, rtToken)
	}()
	go func() {
		defer wg.Done()
		uptimeSec = fetchColabHTTPUptime(subCtx, g, rtURL, rtToken)
	}()
	go func() {
		defer wg.Done()
		files = fetchColabHTTPWorkspaceFiles(subCtx, g, rtURL, rtToken)
	}()
	wg.Wait()

	if len(notebooks) > 0 {
		snap.Notebooks = notebooks
	}
	if res.GPUName != "" {
		snap.GPUName = res.GPUName
	}
	if res.VRAMTotalMiB > 0 {
		snap.VRAMUsedMiB = res.VRAMUsedMiB
		snap.VRAMTotalMiB = res.VRAMTotalMiB
		snap.GPUUtilPct = res.GPUUtilPct
	}
	if res.RAMTotalMiB > 0 {
		snap.RAMUsedMiB = res.RAMUsedMiB
		snap.RAMTotalMiB = res.RAMTotalMiB
	}
	if res.DiskTotalGB > 0 {
		snap.DiskUsedGB = res.DiskUsedGB
		snap.DiskTotalGB = res.DiskTotalGB
	}
	if uptimeSec > 0 {
		snap.UptimeSec = uptimeSec
	}
	if len(files) > 0 {
		snap.WorkspaceFiles = files
	}
	return kernels
}

func fetchColabRemoteNotebooksWithFallback(
	ctx context.Context,
	g *googleClient,
	rtURL, rtToken string,
	ownKernels map[string]bool,
) ([]ColabRemoteNotebook, []jupyterKernelInfo) {
	notebooks := fetchColabRemoteNotebooks(ctx, g, rtURL, rtToken)
	seen := make(map[string]bool, len(notebooks))
	for _, nb := range notebooks {
		if nb.KernelID != "" {
			seen[nb.KernelID] = true
		}
	}
	endpoint := strings.TrimRight(strings.TrimSpace(rtURL), "/") + "/api/kernels"
	raw, status, err := doJupyterKernelReq(ctx, g, http.MethodGet, endpoint, rtToken, nil)
	if err != nil || status/100 != 2 {
		return notebooks, nil
	}
	var kernels []jupyterKernelInfo
	if json.Unmarshal(raw, &kernels) != nil {
		return notebooks, nil
	}
	for _, k := range kernels {
		kid := strings.TrimSpace(k.ID)
		if kid == "" || seen[kid] || ownKernels[kid] {
			continue
		}
		state := strings.ToLower(strings.TrimSpace(k.ExecutionState))
		if state != "busy" {
			continue
		}
		shortID := kid
		if len(shortID) > 8 {
			shortID = shortID[:8]
		}
		notebooks = append(notebooks, ColabRemoteNotebook{
			Name:           "后台内核 " + shortID,
			KernelID:       kid,
			ExecutionState: strings.TrimSpace(k.ExecutionState),
			Connections:    k.Connections,
			Headless:       true,
		})
	}
	return notebooks, kernels
}

func fetchColabHTTPResources(ctx context.Context, g *googleClient, rtURL, rtToken string) colabHTTPResources {
	endpoint := strings.TrimRight(strings.TrimSpace(rtURL), "/") + "/api/colab/resources"
	raw, status, err := doJupyterKernelReq(ctx, g, http.MethodGet, endpoint, rtToken, nil)
	if err != nil || status/100 != 2 {
		return colabHTTPResources{}
	}
	var resp struct {
		Memory struct {
			TotalBytes int64 `json:"totalBytes"`
			FreeBytes  int64 `json:"freeBytes"`
		} `json:"memory"`
		Disks []struct {
			Filesystem struct {
				Label      string `json:"label"`
				TotalBytes int64  `json:"totalBytes"`
				UsedBytes  int64  `json:"usedBytes"`
			} `json:"filesystem"`
		} `json:"disks"`
		GPUs []struct {
			Name             string  `json:"name"`
			MemoryUsedBytes  int64   `json:"memoryUsedBytes"`
			MemoryTotalBytes int64   `json:"memoryTotalBytes"`
			GPUUtilization   float64 `json:"gpuUtilization"`
		} `json:"gpus"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return colabHTTPResources{}
	}
	var out colabHTTPResources
	if len(resp.GPUs) > 0 {
		gpu := resp.GPUs[0]
		util := gpu.GPUUtilization
		if util > 0 && util <= 1.0 {
			util *= 100
		}
		out.GPUName = strings.TrimSpace(gpu.Name)
		out.GPUUtilPct = int(math.Round(util))
		out.VRAMUsedMiB = int(gpu.MemoryUsedBytes / (1024 * 1024))
		out.VRAMTotalMiB = int(gpu.MemoryTotalBytes / (1024 * 1024))
	}
	if resp.Memory.TotalBytes > 0 {
		usedBytes := resp.Memory.TotalBytes - resp.Memory.FreeBytes
		if usedBytes < 0 {
			usedBytes = 0
		}
		out.RAMTotalMiB = int(resp.Memory.TotalBytes / (1024 * 1024))
		out.RAMUsedMiB = int(usedBytes / (1024 * 1024))
	}
	if len(resp.Disks) > 0 {
		chosen := resp.Disks[0].Filesystem
		for _, d := range resp.Disks {
			if strings.EqualFold(strings.TrimSpace(d.Filesystem.Label), "kernel") {
				chosen = d.Filesystem
				break
			}
		}
		if chosen.TotalBytes > 0 {
			out.DiskTotalGB = int(math.Round(float64(chosen.TotalBytes) / (1024 * 1024 * 1024)))
			out.DiskUsedGB = int(math.Round(float64(chosen.UsedBytes) / (1024 * 1024 * 1024)))
		}
	}
	return out
}

func fetchColabHTTPUptime(ctx context.Context, g *googleClient, rtURL, rtToken string) int64 {
	endpoint := strings.TrimRight(strings.TrimSpace(rtURL), "/") + "/api/contents/proc/uptime"
	raw, status, err := doJupyterKernelReq(ctx, g, http.MethodGet, endpoint, rtToken, nil)
	if err != nil || status/100 != 2 {
		return 0
	}
	var resp struct {
		Content string `json:"content"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return 0
	}
	fields := strings.Fields(resp.Content)
	if len(fields) == 0 {
		return 0
	}
	sec, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || sec <= 0 {
		return 0
	}
	return int64(sec)
}

func fetchColabHTTPWorkspaceFiles(ctx context.Context, g *googleClient, rtURL, rtToken string) []ColabRemoteFile {
	endpoint := strings.TrimRight(strings.TrimSpace(rtURL), "/") + "/api/contents/content"
	raw, status, err := doJupyterKernelReq(ctx, g, http.MethodGet, endpoint, rtToken, nil)
	if err != nil || status/100 != 2 {
		return nil
	}
	var resp struct {
		Content []struct {
			Name string `json:"name"`
			Type string `json:"type"`
			Size int64  `json:"size"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return nil
	}
	out := make([]ColabRemoteFile, 0, min(len(resp.Content), maxColabWorkloadFiles))
	for _, it := range resp.Content {
		name := strings.TrimSpace(it.Name)
		if name == "" || name == ".config" || name == "sample_data" {
			continue
		}
		isDir := strings.EqualFold(it.Type, "directory")
		size := it.Size
		if isDir {
			size = 0
		}
		out = append(out, ColabRemoteFile{Name: name, IsDir: isDir, Size: size})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	if len(out) > maxColabWorkloadFiles {
		out = out[:maxColabWorkloadFiles]
	}
	return out
}

func truncateRunes(s string, maxLen int) string {
	rs := []rune(s)
	if len(rs) <= maxLen {
		return s
	}
	return string(rs[:maxLen]) + "…"
}

func (t *colabExternalTailer) markFirstData() {
	t.firstOnce.Do(func() { close(t.firstDataCh) })
}

func (t *colabExternalTailer) isAlive() bool {
	select {
	case <-t.done:
		return false
	default:
		return true
	}
}

func (t *colabExternalTailer) seedInitialLogs(recent []string) {
	if len(recent) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.lines) > 0 {
		return
	}
	for _, ln := range recent {
		cleaned := sanitizeColabWorkloadText(strings.TrimRight(ln, "\r\n"))
		if strings.TrimSpace(cleaned) == "" {
			continue
		}
		t.lines = append(t.lines, cleaned)
	}
	if len(t.lines) > maxColabTailerLines {
		t.lines = append([]string(nil), t.lines[len(t.lines)-maxColabTailerLines:]...)
	}
}

func (t *colabExternalTailer) appendLine(line string) {
	cleaned := sanitizeColabWorkloadText(strings.TrimRight(line, "\r\n"))
	if strings.TrimSpace(cleaned) == "" {
		return
	}
	t.mu.Lock()
	t.lines = append(t.lines, cleaned)
	if len(t.lines) > maxColabTailerLines {
		t.lines = append([]string(nil), t.lines[len(t.lines)-maxColabTailerLines:]...)
	}
	t.lastUsedAt = time.Now()
	t.mu.Unlock()
	t.markFirstData()
}

func collapseCarriageReturnSegment(seg string) (string, bool) {
	if !strings.ContainsRune(seg, '\r') {
		return seg, false
	}
	overwrite := strings.HasPrefix(seg, "\r")
	parts := strings.Split(seg, "\r")
	last := ""
	for i := len(parts) - 1; i >= 0; i-- {
		if strings.TrimSpace(parts[i]) != "" {
			last = parts[i]
			break
		}
	}
	return last, overwrite || len(parts) > 1
}

func (t *colabExternalTailer) appendStreamText(raw string) {
	if raw == "" {
		return
	}
	cleaned := ansiEscapeRe.ReplaceAllString(strings.ReplaceAll(raw, "\r\n", "\n"), "")
	segs := strings.Split(strings.TrimRight(cleaned, "\n"), "\n")
	added := false
	t.mu.Lock()
	for idx, seg := range segs {
		text, overwrite := collapseCarriageReturnSegment(seg)
		text = sanitizeColabWorkloadText(text)
		if strings.TrimSpace(text) == "" {
			continue
		}
		if overwrite && idx == 0 && len(t.lines) > 0 {
			t.lines[len(t.lines)-1] = text
		} else {
			t.lines = append(t.lines, text)
		}
		added = true
	}
	if len(t.lines) > maxColabTailerLines {
		t.lines = append([]string(nil), t.lines[len(t.lines)-maxColabTailerLines:]...)
	}
	if added {
		t.lastUsedAt = time.Now()
	}
	t.mu.Unlock()
	if added {
		t.markFirstData()
	}
}

func (t *colabExternalTailer) setActiveInput(code string, execCount int) {
	cleaned := strings.TrimSpace(sanitizeColabWorkloadText(code))
	if cleaned == "" {
		return
	}
	preview := truncateRunes(cleaned, maxColabRemoteCellCodeRunes)
	t.mu.Lock()
	t.activeCode = preview
	t.execCount = execCount
	if execCount > 0 {
		t.lines = append(t.lines, fmt.Sprintf(">>> [In %d] 开始运行单元格", execCount))
		if len(t.lines) > maxColabTailerLines {
			t.lines = append([]string(nil), t.lines[len(t.lines)-maxColabTailerLines:]...)
		}
	}
	t.lastUsedAt = time.Now()
	t.mu.Unlock()
	t.markFirstData()
}

func (t *colabExternalTailer) snapshot() (endpoint, kernelID, notebookName, activeCode string, lines []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	lines = append([]string(nil), t.lines...)
	return t.endpoint, t.kernelID, t.notebookName, t.activeCode, lines
}

func (m *colabRuntimeManager) stopTailer(accountID int64) {
	m.mu.Lock()
	t := m.tailers[accountID]
	delete(m.tailers, accountID)
	m.mu.Unlock()
	if t == nil {
		return
	}
	if t.cancel != nil {
		t.cancel()
	}
	select {
	case <-t.done:
	case <-time.After(time.Second):
	}
}

func (m *colabRuntimeManager) stopTailerForEndpoint(accountID int64, endpoint string) {
	m.mu.Lock()
	t := m.tailers[accountID]
	if t == nil || t.endpoint != endpoint {
		m.mu.Unlock()
		return
	}
	delete(m.tailers, accountID)
	m.mu.Unlock()
	if t.cancel != nil {
		t.cancel()
	}
	select {
	case <-t.done:
	case <-time.After(time.Second):
	}
}

func pickExternalBusyNotebook(snap *ColabWorkloadSnapshot, ownKernels map[string]bool) (ColabRemoteNotebook, bool) {
	if snap == nil {
		return ColabRemoteNotebook{}, false
	}
	for _, nb := range snap.Notebooks {
		if nb.KernelID != "" && !ownKernels[nb.KernelID] && strings.EqualFold(nb.ExecutionState, "busy") {
			return nb, true
		}
	}
	return ColabRemoteNotebook{}, false
}

func (m *colabRuntimeManager) ensureEndpointBusyKernelTailer(
	accountID int64,
	proxyRaw string,
	asgn colabAssignment,
	snap *ColabWorkloadSnapshot,
	ownKernels map[string]bool,
	recentDiskLogs []string,
) (*colabExternalTailer, bool) {
	nb, ok := pickExternalBusyNotebook(snap, ownKernels)
	if !ok || asgn.RuntimeProxyInfo.URL == "" {
		return nil, false
	}

	m.mu.Lock()
	if cur := m.tailers[accountID]; cur != nil && cur.endpoint == asgn.Endpoint && cur.kernelID == nb.KernelID && cur.isAlive() {
		m.mu.Unlock()
		cur.seedInitialLogs(recentDiskLogs)
		return cur, false
	}
	prev := m.tailers[accountID]
	ctx, cancel := context.WithTimeout(context.Background(), colabTailerIdleTTL)
	next := &colabExternalTailer{
		accountID:    accountID,
		endpoint:     asgn.Endpoint,
		kernelID:     nb.KernelID,
		notebookName: nb.Name,
		firstDataCh:  make(chan struct{}),
		cancel:       cancel,
		done:         make(chan struct{}),
		lastUsedAt:   time.Now(),
	}
	next.seedInitialLogs(recentDiskLogs)
	m.tailers[accountID] = next
	m.mu.Unlock()

	if prev != nil && prev.cancel != nil {
		prev.cancel()
	}
	go m.runExternalKernelTailer(next, ctx, proxyRaw, asgn.RuntimeProxyInfo.URL, asgn.RuntimeProxyInfo.Token)
	return next, true
}

func (m *colabRuntimeManager) runExternalKernelTailer(
	t *colabExternalTailer,
	ctx context.Context,
	proxyRaw, rtURL, rtToken string,
) {
	defer notePanic("Colab 网页内核输出旁路监听")
	defer close(t.done)

	sessID, err := newRandomUUIDv4()
	if err != nil {
		return
	}
	wsURL, err := buildJupyterWSURL(rtURL, t.kernelID, sessID, rtToken)
	if err != nil {
		return
	}
	ws, err := dialColabWS(ctx, proxyRaw, wsURL, map[string]string{
		colabProxyTokenHeader:  rtToken,
		colabClientAgentHeader: colabClientAgentValue,
	})
	if err != nil {
		return
	}
	defer ws.Close()
	stopCancel := context.AfterFunc(ctx, func() { _ = ws.Close() })
	defer stopCancel()
	stopPing := startColabWSPinger(ctx, ws)
	defer stopPing()

	// 纯被动只读订阅 iopub：不向外部网页内核发送任何 shell/control/stdin 执行指令或 colab.output_ack。
	for {
		raw, err := ws.readMessage()
		if err != nil {
			return
		}
		env, err := decodeJupyterFrame(raw)
		if err != nil {
			continue
		}
		if dispatchTailerFrame(t, env) {
			return
		}
	}
}

func dispatchTailerFrame(t *colabExternalTailer, env jupyterEnvelope) bool {
	switch env.Header.MsgType {
	case "execute_input":
		var in struct {
			Code           string `json:"code"`
			ExecutionCount int    `json:"execution_count"`
		}
		if json.Unmarshal(env.Content, &in) == nil {
			t.setActiveInput(in.Code, in.ExecutionCount)
		}
	case "stream":
		var st struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(env.Content, &st) == nil {
			t.appendStreamText(st.Text)
		}
	case "display_data", "execute_result":
		emitJupyterRichResult(env.Content, jupyterOutputCallbacks{
			onLine: func(ln string) { t.appendLine(ln) },
		})
	case "error":
		_ = emitJupyterError(env.Content, func(ln string) { t.appendLine(ln) })
	case "status":
		if isKernelGoneState(env.Content) {
			return true
		}
	}
	return false
}

func (m *colabRuntimeManager) mergeTailerIntoSnapshotLocked(accountID int64, src *ColabWorkloadSnapshot) *ColabWorkloadSnapshot {
	cp := cloneWorkloadSnapshot(src, nil)
	if cp == nil {
		return nil
	}
	t := m.tailers[accountID]
	if t == nil {
		return cp
	}
	ep, kid, nbName, activeCode, lines := t.snapshot()
	if ep != cp.Endpoint {
		return cp
	}
	if len(lines) > 0 {
		cp.LiveOutputs = lines
	}
	if activeCode != "" {
		merged := make([]ColabRemoteCellInput, 0, len(cp.ActiveCells)+1)
		merged = append(merged, ColabRemoteCellInput{
			Notebook: nbName,
			KernelID: kid,
			Source:   "iopub",
			Code:     activeCode,
		})
		for _, c := range cp.ActiveCells {
			if strings.TrimSpace(c.Code) == strings.TrimSpace(activeCode) {
				continue
			}
			if len(merged) >= maxColabActiveCells {
				break
			}
			merged = append(merged, c)
		}
		cp.ActiveCells = merged
	}
	return cp
}
