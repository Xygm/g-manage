package main

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockColabServer struct {
	srv *httptest.Server

	mu                 sync.Mutex
	assignCalls        int
	failFirst503       bool
	wrongGPUFirst      bool
	returnHTMLChallenge bool
	activeAssignments  map[string]colabAssignment
	unassignedHistory   []string
	executedCodes       []string
	interruptCount      int
	useBinaryFrameNext  bool
}

func newMockColabServer(t *testing.T) *mockColabServer {
	t.Helper()
	m := &mockColabServer{
		activeAssignments: map[string]colabAssignment{},
	}
	m.srv = httptest.NewServer(http.HandlerFunc(m.serveHTTP))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockColabServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/oauth/token":
		m.handleOAuthToken(w, r)
	case r.URL.Path == "/oauth/userinfo":
		writeJSON(w, http.StatusOK, map[string]string{"email": "a100@example.com"})
	case r.URL.Path == "/tun/m/ccu-info":
		m.handleCCUInfo(w)
	case r.URL.Path == "/tun/m/assign":
		m.handleAssign(w, r)
	case r.URL.Path == "/tun/m/assignments":
		m.handleAssignments(w)
	case strings.HasPrefix(r.URL.Path, "/tun/m/unassign/"):
		m.handleUnassign(w, r)
	case r.URL.Path == "/v1/credential-propagation:enable":
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case r.URL.Path == "/api/kernels":
		m.handleKernels(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/kernels/") && strings.HasSuffix(r.URL.Path, "/channels"):
		m.handleKernelWS(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/kernels/") && strings.HasSuffix(r.URL.Path, "/interrupt"):
		m.mu.Lock()
		m.interruptCount++
		m.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(r.URL.Path, "/api/kernels/"):
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func (m *mockColabServer) handleOAuthToken(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	if r.FormValue("grant_type") == "authorization_code" {
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token":  "mock-colab-access",
			"refresh_token": "mock-colab-refresh-new",
			"expires_in":    3600,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": "mock-colab-access",
		"expires_in":   3600,
	})
}

func (m *mockColabServer) handleCCUInfo(w http.ResponseWriter) {
	m.mu.Lock()
	activeCount := len(m.activeAssignments)
	htmlBlock := m.returnHTMLChallenge
	m.mu.Unlock()
	if htmlBlock {
		_, _ = io.WriteString(w, "<html><body>Please verify captcha</body></html>")
		return
	}
	burn := 0.0
	if activeCount > 0 {
		burn = 13.08
	}
	_, _ = fmt.Fprintf(w, ")]}'\n[240.0,%.2f,%d,[\"A100\",\"H100\",\"L4\",\"T4\"]]", burn, activeCount)
}

func (m *mockColabServer) handleAssign(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.returnHTMLChallenge {
		_, _ = io.WriteString(w, "<html><body>Captcha Required</body></html>")
		return
	}
	if r.Method == http.MethodGet {
		m.assignCalls++
		if m.failFirst503 && m.assignCalls == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "out of stock")
			return
		}
		_, _ = io.WriteString(w, ")]}'\n{\"acc\":\"A100\",\"nbh\":\"nbh\",\"token\":\"xsrf-assign-1\",\"variant\":\"GPU\"}")
		return
	}
	if r.Header.Get(colabXSRFHeader) != "xsrf-assign-1" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	gpu := r.URL.Query().Get("accelerator")
	ep := fmt.Sprintf("m-s-a100-%d", m.assignCalls)
	if m.wrongGPUFirst && m.assignCalls == 1 {
		gpu = colabGPUT4
		ep = "m-s-wrong-t4"
	}
	asgn := colabAssignment{
		Accelerator: gpu,
		Endpoint:    ep,
		Variant:     1,
		RuntimeProxyInfo: colabRuntimeProxyInfo{
			Token:                 "proxy-tok-" + ep,
			TokenExpiresInSeconds: 3600,
			URL:                   m.srv.URL,
		},
	}
	m.activeAssignments[ep] = asgn
	b, _ := json.Marshal(asgn)
	_, _ = io.WriteString(w, ")]}'\n"+string(b))
}

func (m *mockColabServer) handleAssignments(w http.ResponseWriter) {
	m.mu.Lock()
	list := make([]colabAssignment, 0, len(m.activeAssignments))
	for _, v := range m.activeAssignments {
		list = append(list, v)
	}
	m.mu.Unlock()
	b, _ := json.Marshal(map[string]any{"assignments": list})
	_, _ = io.WriteString(w, ")]}'\n"+string(b))
}

func (m *mockColabServer) handleUnassign(w http.ResponseWriter, r *http.Request) {
	ep := strings.TrimPrefix(r.URL.Path, "/tun/m/unassign/")
	if r.Method == http.MethodGet {
		_, _ = io.WriteString(w, ")]}'\n{\"token\":\"xsrf-unassign-1\"}")
		return
	}
	if r.Header.Get(colabXSRFHeader) != "xsrf-unassign-1" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	m.mu.Lock()
	delete(m.activeAssignments, ep)
	m.unassignedHistory = append(m.unassignedHistory, ep)
	m.mu.Unlock()
	_, _ = io.WriteString(w, ")]}'\n{}")
}

func (m *mockColabServer) handleKernels(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, []jupyterKernelInfo{})
		return
	}
	writeJSON(w, http.StatusCreated, jupyterKernelInfo{ID: "kernel-py3-1", Name: "python3"})
}

func (m *mockColabServer) handleKernelWS(w http.ResponseWriter, r *http.Request) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()

	secKey := r.Header.Get("Sec-WebSocket-Key")
	sum := sha1.Sum([]byte(secKey + wsGUID))
	accept := base64.StdEncoding.EncodeToString(sum[:])
	_, _ = rw.WriteString(
		"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n\r\n",
	)
	_ = rw.Flush()

	payload, err := readMaskedClientTextFrame(rw.Reader)
	if err != nil {
		return
	}
	var req struct {
		Header  jupyterHeader `json:"header"`
		Content struct {
			Code string `json:"code"`
		} `json:"content"`
	}
	if json.Unmarshal(payload, &req) != nil {
		return
	}
	m.mu.Lock()
	m.executedCodes = append(m.executedCodes, req.Content.Code)
	sendBin := m.useBinaryFrameNext
	m.useBinaryFrameNext = !m.useBinaryFrameNext
	m.mu.Unlock()

	outText := mockKernelOutputForCode(req.Content.Code)
	_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "status", req.Header.MsgID, map[string]any{"execution_state": "busy"}))
	if strings.Contains(req.Content.Code, "time.sleep(99)") {
		time.Sleep(800 * time.Millisecond)
	}
	if sendBin {
		_ = writeUnmaskedServerFrame(conn, 0x2, mockJupyterBinary("iopub", "stream", req.Header.MsgID, map[string]any{"name": "stdout", "text": outText}))
	} else {
		_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "stream", req.Header.MsgID, map[string]any{"name": "stdout", "text": outText}))
	}
	if strings.Contains(req.Content.Code, "plt.show()") {
		_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "display_data", req.Header.MsgID, map[string]any{
			"data": map[string]any{
				"text/plain": "<Figure size 640x480>",
				"image/png":  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=",
			},
		}))
	}
	_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("shell", "execute_reply", req.Header.MsgID, map[string]any{"status": "ok"}))
	_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "status", req.Header.MsgID, map[string]any{"execution_state": "idle"}))
}

func mockKernelOutputForCode(code string) string {
	switch {
	case strings.Contains(code, "nvidia-smi"):
		return "NVIDIA A100-SXM4-40GB, 40960 MiB\n"
	case strings.Contains(code, "find_latest_checkpoint"):
		return "Google Drive 断点目录就绪: /content/drive/MyDrive/colab_checkpoints\n"
	default:
		return "EXEC_OK:" + strings.TrimSpace(code) + "\n"
	}
}

func mockJupyterJSON(channel, msgType, parentID string, content map[string]any) []byte {
	b, _ := json.Marshal(map[string]any{
		"channel":       channel,
		"header":        map[string]any{"msg_id": "srv-" + msgType, "msg_type": msgType},
		"parent_header": map[string]any{"msg_id": parentID},
		"metadata":      map[string]any{},
		"content":       content,
	})
	return b
}

func mockJupyterBinary(channel, msgType, parentID string, content map[string]any) []byte {
	h, _ := json.Marshal(map[string]any{"msg_id": "srv-" + msgType, "msg_type": msgType})
	p, _ := json.Marshal(map[string]any{"msg_id": parentID})
	meta := []byte("{}")
	c, _ := json.Marshal(content)
	parts := [][]byte{[]byte(channel), h, p, meta, c}
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint64(len(parts)))
	off := (len(parts) + 1) * 8
	for _, part := range parts {
		_ = binary.Write(&buf, binary.BigEndian, uint64(off))
		off += len(part)
	}
	for _, part := range parts {
		buf.Write(part)
	}
	return buf.Bytes()
}

func readMaskedClientTextFrame(br *bufio.Reader) ([]byte, error) {
	var h [2]byte
	if _, err := io.ReadFull(br, h[:]); err != nil {
		return nil, err
	}
	length := int(h[1] & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return nil, err
		}
		length = int(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return nil, err
		}
		length = int(binary.BigEndian.Uint64(ext[:]))
	}
	var mask [4]byte
	if (h[1] & 0x80) != 0 {
		if _, err := io.ReadFull(br, mask[:]); err != nil {
			return nil, err
		}
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(br, data); err != nil {
		return nil, err
	}
	if (h[1] & 0x80) != 0 {
		for i := range data {
			data[i] ^= mask[i&3]
		}
	}
	return data, nil
}

func writeUnmaskedServerFrame(w io.Writer, opcode byte, payload []byte) error {
	var hdr [10]byte
	hdr[0] = 0x80 | (opcode & 0x0f)
	n := len(payload)
	pos := 2
	switch {
	case n <= 125:
		hdr[1] = byte(n)
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		pos = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		pos = 10
	}
	if _, err := w.Write(hdr[:pos]); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

func setupColabRuntimeTestEnv(t *testing.T, mock *mockColabServer) (*App, Account, http.Handler) {
	t.Helper()
	origBase, origTok, origUser, origPA := colabBaseURL, colabOAuthTokenURL, colabUserInfoURL, colabPABaseURL
	origHunt, origHB, origReconn := colabHuntRetryInterval, colabHeartbeatInterval, colabReconnectDelay
	colabBaseURL = mock.srv.URL
	colabOAuthTokenURL = mock.srv.URL + "/oauth/token"
	colabUserInfoURL = mock.srv.URL + "/oauth/userinfo"
	colabPABaseURL = mock.srv.URL
	colabHuntRetryInterval = 30 * time.Millisecond
	colabHeartbeatInterval = 60 * time.Millisecond
	colabReconnectDelay = 30 * time.Millisecond
	t.Cleanup(func() {
		colabBaseURL, colabOAuthTokenURL, colabUserInfoURL, colabPABaseURL = origBase, origTok, origUser, origPA
		colabHuntRetryInterval, colabHeartbeatInterval, colabReconnectDelay = origHunt, origHB, origReconn
	})

	a, h := newColabTestApp(t)
	acc := Account{
		Email:             "a100@example.com",
		LoginDate:         today(),
		RiskDays:          7,
		ColabRefreshToken: "mock-refresh-tok",
	}
	if err := a.store.CreateAccount(&acc); err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	t.Cleanup(func() { a.cleanupAccountColabSession(acc.ID) })
	return a, acc, h
}

func waitForSessionStatus(t *testing.T, h http.Handler, accountID int64, match func(ColabSessionView) bool) ColabSessionView {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		rec := doColabReq(h, http.MethodGet, "/api/colab/sessions", nil, false)
		var list []ColabSessionView
		if json.Unmarshal(rec.Body.Bytes(), &list) == nil {
			for _, item := range list {
				if item.AccountID == accountID && match(item) {
					return item
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("等待账号 %d 会话状态超时", accountID)
	return ColabSessionView{}
}

func TestColabRuntimeHuntExecAndStopUnassign(t *testing.T) {
	mock := newMockColabServer(t)
	mock.failFirst503 = true
	a, acc, h := setupColabRuntimeTestEnv(t, mock)

	// 1. 启动 A100 托管任务（首次 503 触发温和蹲卡，第二次成功分配并执行 nvidia-smi + 启动脚本）
	rec := doColabReq(h, http.MethodPost, "/api/colab/sessions/start", map[string]any{
		"account_id":   acc.ID,
		"gpu":          "A100",
		"high_ram":     true,
		"mount_drive":  true,
		"startup_code": "print('train_step_1')",
		"auto_resume":  true,
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("start 应返回 200，得到 %d: %s", rec.Code, rec.Body.String())
	}
	running := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning
	})
	if running.AttemptCount < 1 {
		t.Fatalf("首次 503 应记录至少 1 次蹲卡重试，got %d", running.AttemptCount)
	}
	if !strings.Contains(running.AssignedGPU, "A100") {
		t.Fatalf("应记录 nvidia-smi 实测 A100 型号，got %q", running.AssignedGPU)
	}
	if !strings.Contains(running.AttachURL, "/notebooks/empty.ipynb?dbu=") {
		t.Fatalf("应生成官方免重分配直连 URL，got %q", running.AttachURL)
	}

	// 2. 在线追加执行命令
	rec = doColabReq(h, http.MethodPost, fmt.Sprintf("/api/colab/sessions/%d/exec", acc.ID), map[string]any{"code": "print('adhoc_ping')"}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("exec 应返回 200，得到 %d: %s", rec.Code, rec.Body.String())
	}
	afterExec := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return strings.Contains(strings.Join(v.Logs, "\n"), "EXEC_OK:print('adhoc_ping')")
	})
	if afterExec.Endpoint == "" {
		t.Fatal("运行中会话应保留 endpoint")
	}

	// 3. 一键停止并释放云端 GPU（验证两步式 unassign 被精确调用）
	rec = doColabReq(h, http.MethodPost, fmt.Sprintf("/api/colab/sessions/%d/stop", acc.ID), map[string]any{}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("stop 应返回 200，得到 %d: %s", rec.Code, rec.Body.String())
	}
	mock.mu.Lock()
	unassigned := append([]string(nil), mock.unassignedHistory...)
	mock.mu.Unlock()
	if len(unassigned) == 0 || unassigned[len(unassigned)-1] != running.Endpoint {
		t.Fatalf("停止任务必须调用 unassign 释放 %s，got %v", running.Endpoint, unassigned)
	}
	savedAcc, _ := a.store.GetAccount(acc.ID)
	var perks AccountPerks
	_ = json.Unmarshal([]byte(savedAcc.PerksJSON), &perks)
	if perks.ColabActiveRuntimes == nil || *perks.ColabActiveRuntimes != 0 {
		t.Fatalf("释放 GPU 后活跃实例数应归零，got %+v", perks.ColabActiveRuntimes)
	}
}

func TestColabRuntimeWrongGPUReleasedAndAutoReconnect(t *testing.T) {
	mock := newMockColabServer(t)
	mock.wrongGPUFirst = true
	_, acc, h := setupColabRuntimeTestEnv(t, mock)

	rec := doColabReq(h, http.MethodPost, "/api/colab/sessions/start", map[string]any{
		"account_id":   acc.ID,
		"gpu":          "A100",
		"high_ram":     true,
		"mount_drive":  false,
		"startup_code": "print('resume_job')",
		"auto_resume":  true,
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("start 失败 %d: %s", rec.Code, rec.Body.String())
	}
	running := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning
	})
	mock.mu.Lock()
	unassigned := append([]string(nil), mock.unassignedHistory...)
	mock.mu.Unlock()
	if len(unassigned) == 0 || unassigned[0] != "m-s-wrong-t4" {
		t.Fatalf("分配到降级 T4 时必须立刻 unassign 释放零扣费，got %v", unassigned)
	}

	// 模拟云端断线：清空 /tun/m/assignments，验证自动重连续跑
	mock.mu.Lock()
	mock.activeAssignments = map[string]colabAssignment{}
	mock.mu.Unlock()

	reconnected := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning && v.ReconnectCount >= 1 && v.Endpoint != "" && v.Endpoint != running.Endpoint
	})
	if reconnected.ReconnectCount < 1 {
		t.Fatalf("断线后应自动递增 reconnect_count，got %d", reconnected.ReconnectCount)
	}
}

func TestColabRuntimeSafetyCSRFChallengeAndOAuthAutoStart(t *testing.T) {
	mock := newMockColabServer(t)
	a, acc, h := setupColabRuntimeTestEnv(t, mock)

	// 1. CSRF 缺失拒绝 403
	rec := doColabReq(h, http.MethodPost, "/api/colab/sessions/start", map[string]any{"account_id": acc.ID, "gpu": "A100"}, false)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("缺少 X-Requested-With 应返回 403，得到 %d", rec.Code)
	}

	// 2. 防封高危穿透指令在 start 和 exec 均被拦截 400
	rec = doColabReq(h, http.MethodPost, "/api/colab/sessions/start", map[string]any{
		"account_id":   acc.ID,
		"gpu":          "A100",
		"startup_code": "!cloudflared tunnel --url http://localhost:8888",
	}, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("高危启动代码应被拦下 400，得到 %d", rec.Code)
	}
	rec = doColabReq(h, http.MethodPost, fmt.Sprintf("/api/colab/sessions/%d/exec", acc.ID), map[string]any{"code": "!sshd -D"}, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("高危在线代码应被拦下 400，得到 %d", rec.Code)
	}

	// 3. HTML 人机校验页必须立即硬停机转 error，不死循环重试
	mock.mu.Lock()
	mock.returnHTMLChallenge = true
	mock.mu.Unlock()
	rec = doColabReq(h, http.MethodPost, "/api/colab/sessions/start", map[string]any{"account_id": acc.ID, "gpu": "A100"}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("start 应返回 200，得到 %d", rec.Code)
	}
	errView := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusError
	})
	if !strings.Contains(errView.LastError, "人机验证") {
		t.Fatalf("HTML 挑战页应触发防绕过停机告警，got %q", errView.LastError)
	}

	// 4. 未授权账号点击一键开卡 -> 返回 needs_auth:true 并在回调完成授权后自动拉起开卡
	mock.mu.Lock()
	mock.returnHTMLChallenge = false
	mock.mu.Unlock()
	_ = a.store.SetColabRefreshToken(acc.ID, "")
	var launchedURL string
	origLaunch := launchColabBrowserFn
	launchColabBrowserFn = func(_ *App, _ Account, targetURL string) (string, error) {
		launchedURL = targetURL
		return "", nil
	}
	t.Cleanup(func() { launchColabBrowserFn = origLaunch })

	rec = doColabReq(h, http.MethodPost, "/api/colab/sessions/start", map[string]any{
		"account_id":  acc.ID,
		"gpu":         "A100",
		"mount_drive": false,
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("未授权 start 应返回 200，得到 %d: %s", rec.Code, rec.Body.String())
	}
	var startResp struct {
		NeedsAuth bool `json:"needs_auth"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &startResp)
	if !startResp.NeedsAuth || !strings.Contains(launchedURL, "colaboratory") {
		t.Fatalf("应返回 needs_auth=true 并打开 Colab OAuth URL，got needs_auth=%v url=%q", startResp.NeedsAuth, launchedURL)
	}
	parsedAuth, _ := url.Parse(launchedURL)
	state := parsedAuth.Query().Get("state")
	cbRec := doColabReq(h, http.MethodGet, "/oauth/callback?state="+url.QueryEscape(state)+"&code=mock-code", nil, false)
	if cbRec.Code != http.StatusOK {
		t.Fatalf("Colab OAuth 回调应返回 200，得到 %d: %s", cbRec.Code, cbRec.Body.String())
	}
	_ = waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning
	})
}
