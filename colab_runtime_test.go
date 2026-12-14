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

	mu                  sync.Mutex
	assignCalls         int
	failFirst503        bool
	failAssign412       bool
	wrongGPUFirst       bool
	returnHTMLChallenge bool
	slowPostDelay       time.Duration
	nbhAssignments      map[string]colabAssignment
	activeAssignments   map[string]colabAssignment
	unassignedHistory   []string
	executedCodes       []string
	interruptCount      int
	useBinaryFrameNext  bool
	dropFirstKernelInfo bool
	kernelInfoCalls     int
	emitDriveColabReq   bool
	drivePropCalls      int
	colabReplies        []any
	existingKernels     []jupyterKernelInfo
	createdKernelCount  int
	failCreateKernel    bool
	noBrowserSessions      bool
	reattachKernelID       string
	reattachFinishCh       chan struct{}
	versionedAccessTokens  bool
	tokenIssueSeq          int
	rejectAssignmentsToken string
	failAssignmentsCount   int
	dropFirstReattachWS    bool
	reattachWSConnCount    int
}

func newMockColabServer(t *testing.T) *mockColabServer {
	t.Helper()
	m := &mockColabServer{
		nbhAssignments:    map[string]colabAssignment{},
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
		m.handleAssignments(w, r)
	case strings.HasPrefix(r.URL.Path, "/tun/m/unassign/"):
		m.handleUnassign(w, r)
	case strings.HasPrefix(r.URL.Path, "/tun/m/credentials-propagation/"):
		m.handleDrivePropagation(w, r)
	case r.URL.Path == "/v1/credential-propagation:enable":
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case r.URL.Path == "/api/colab/resources":
		m.handleColabResources(w)
	case r.URL.Path == "/api/contents/proc/uptime":
		writeJSON(w, http.StatusOK, map[string]any{"type": "file", "content": "84600.42 12345.0\n"})
	case r.URL.Path == "/api/contents/content":
		writeJSON(w, http.StatusOK, map[string]any{"type": "directory", "content": []map[string]any{
			{"name": "studio_worker", "type": "directory", "size": 0},
			{"name": "sample_data", "type": "directory", "size": 0},
		}})
	case r.URL.Path == "/api/sessions":
		m.handleJupyterSessions(w)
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
	m.mu.Lock()
	m.tokenIssueSeq++
	tok := "mock-colab-access"
	if m.versionedAccessTokens {
		tok = fmt.Sprintf("mock-colab-access-%d", m.tokenIssueSeq)
	}
	m.mu.Unlock()
	if r.FormValue("grant_type") == "authorization_code" {
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token":  tok,
			"refresh_token": "mock-colab-refresh-new",
			"expires_in":    3600,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": tok,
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
	nbh := r.URL.Query().Get("nbh")
	if r.Method == http.MethodGet {
		if prev, ok := m.nbhAssignments[nbh]; ok {
			b, _ := json.Marshal(prev)
			_, _ = io.WriteString(w, ")]}'\n"+string(b))
			return
		}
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
	if m.failAssign412 {
		w.WriteHeader(http.StatusPreconditionFailed)
		_, _ = io.WriteString(w, "too many assignments")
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
	if nbh != "" {
		m.nbhAssignments[nbh] = asgn
	}
	delay := m.slowPostDelay
	if delay > 0 {
		m.mu.Unlock()
		time.Sleep(delay)
		m.mu.Lock()
	}
	b, _ := json.Marshal(asgn)
	_, _ = io.WriteString(w, ")]}'\n"+string(b))
}

func (m *mockColabServer) handleAssignments(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	if m.failAssignmentsCount > 0 {
		m.failAssignmentsCount--
		m.mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "network waking up")
		return
	}
	rejectTok := m.rejectAssignmentsToken
	list := make([]colabAssignment, 0, len(m.activeAssignments))
	for _, v := range m.activeAssignments {
		list = append(list, v)
	}
	m.mu.Unlock()
	if rejectTok != "" && r.Header.Get("Authorization") == "Bearer "+rejectTok {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "access token expired during sleep")
		return
	}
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

func (m *mockColabServer) handleDrivePropagation(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		_, _ = io.WriteString(w, ")]}'\n{\"token\":\"xsrf-drive-1\"}")
		return
	}
	if r.Header.Get(colabXSRFHeader) != "xsrf-drive-1" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	m.mu.Lock()
	m.drivePropCalls++
	m.mu.Unlock()
	_, _ = io.WriteString(w, ")]}'\n{\"success\":true}")
}

func (m *mockColabServer) handleJupyterSessions(w http.ResponseWriter) {
	m.mu.Lock()
	noSess := m.noBrowserSessions
	kernels := append([]jupyterKernelInfo(nil), m.existingKernels...)
	m.mu.Unlock()
	if noSess || len(kernels) == 0 {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	writeJSON(w, http.StatusOK, []map[string]any{{
		"id":   "sess-web-1",
		"name": "Untitled2.ipynb",
		"path": "fileId=mock-file-1",
		"kernel": map[string]any{
			"id":              kernels[0].ID,
			"name":            "python3",
			"execution_state": kernels[0].ExecutionState,
			"connections":     kernels[0].Connections,
			"last_activity":   "2026-12-08T11:34:36Z",
		},
	}})
}

func (m *mockColabServer) handleKernels(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.Method == http.MethodGet {
		if len(m.existingKernels) > 0 {
			writeJSON(w, http.StatusOK, m.existingKernels)
			return
		}
		writeJSON(w, http.StatusOK, []jupyterKernelInfo{})
		return
	}
	if m.failCreateKernel {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "kernel cold boot busy")
		return
	}
	m.createdKernelCount++
	writeJSON(w, http.StatusCreated, jupyterKernelInfo{
		ID:             fmt.Sprintf("kernel-py3-%d", m.createdKernelCount),
		Name:           "python3",
		ExecutionState: "idle",
	})
}

func (m *mockColabServer) handleColabResources(w http.ResponseWriter) {
	writeJSON(w, http.StatusOK, map[string]any{
		"memory": map[string]any{
			"totalBytes": int64(179370455040),
			"freeBytes":  int64(176628404224),
		},
		"disks": []map[string]any{{
			"filesystem": map[string]any{
				"label":      "kernel",
				"totalBytes": int64(253055008768),
				"usedBytes":  int64(257941504),
			},
		}},
		"gpus": []map[string]any{{
			"name":             "NVIDIA A100-SXM4-80GB",
			"memoryUsedBytes":  int64(18420) * 1024 * 1024,
			"memoryTotalBytes": int64(81920) * 1024 * 1024,
			"gpuUtilization":   0.62,
		}},
	})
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

	if strings.Contains(r.URL.Path, "busy-browser-kernel") {
		_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "execute_input", "web-cell-1", map[string]any{
			"code":            "python3 /content/studio_worker/studio_colab_worker.py --token st_tok_12345678",
			"execution_count": 3,
		}))
		_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "stream", "web-cell-1", map[string]any{
			"name": "stdout",
			"text": "worker heartbeat token=st_live_secret_9999\n",
		}))
	}
	m.mu.Lock()
	reattachKid := m.reattachKernelID
	reattachDone := m.reattachFinishCh
	m.mu.Unlock()
	if reattachKid != "" && strings.Contains(r.URL.Path, reattachKid) {
		m.mu.Lock()
		m.reattachWSConnCount++
		wsIdx := m.reattachWSConnCount
		dropFirst := m.dropFirstReattachWS
		m.mu.Unlock()
		if dropFirst && wsIdx == 1 {
			_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "stream", "prev-cell", map[string]any{
				"name": "stdout",
				"text": "BEFORE_SLEEP_LINE\n",
			}))
			m.mu.Lock()
			m.failAssignmentsCount = 1
			m.rejectAssignmentsToken = fmt.Sprintf("mock-colab-access-%d", m.tokenIssueSeq)
			m.mu.Unlock()
			return
		}
		liveLine := "REATTACHED_WORKER_LIVE_LINE\n"
		if dropFirst {
			liveLine = "AFTER_WAKE_LIVE_LINE\n"
		}
		_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "stream", "prev-cell", map[string]any{
			"name": "stdout",
			"text": liveLine,
		}))
		if reattachDone != nil {
			<-reattachDone
		}
		m.mu.Lock()
		for i := range m.existingKernels {
			if m.existingKernels[i].ID == reattachKid {
				m.existingKernels[i].ExecutionState = "idle"
			}
		}
		m.mu.Unlock()
		_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "status", "prev-cell", map[string]any{
			"execution_state": "idle",
		}))
		return
	}

	for {
		payload, err := readMaskedClientTextFrame(rw.Reader)
		if err != nil {
			return
		}
		var req struct {
			Header  jupyterHeader `json:"header"`
			Content struct {
				Code       string         `json:"code"`
				AllowStdin bool           `json:"allow_stdin"`
				Value      map[string]any `json:"value"`
			} `json:"content"`
		}
		if json.Unmarshal(payload, &req) != nil {
			continue
		}
		if req.Header.MsgType == "kernel_info_request" {
			m.handleMockKernelInfo(conn, req.Header.MsgID)
			continue
		}
		if req.Header.MsgType == "execute_request" {
			m.handleMockExecute(conn, rw.Reader, req.Header.MsgID, req.Content.Code, req.Content.AllowStdin)
			return
		}
	}
}

func (m *mockColabServer) handleMockKernelInfo(conn io.Writer, reqID string) {
	m.mu.Lock()
	m.kernelInfoCalls++
	drop := m.dropFirstKernelInfo && m.kernelInfoCalls == 1
	m.mu.Unlock()
	if drop {
		return
	}
	_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "status", reqID, map[string]any{"execution_state": "busy"}))
	_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("shell", "kernel_info_reply", reqID, map[string]any{"status": "ok", "protocol_version": "5.3"}))
	_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "status", reqID, map[string]any{"execution_state": "idle"}))
}

func (m *mockColabServer) handleMockExecute(conn io.Writer, br *bufio.Reader, reqID, code string, allowStdin bool) {
	m.mu.Lock()
	m.executedCodes = append(m.executedCodes, code)
	sendBin := m.useBinaryFrameNext
	m.useBinaryFrameNext = !m.useBinaryFrameNext
	emitDrive := m.emitDriveColabReq && strings.Contains(code, "drive.mount")
	m.mu.Unlock()

	outText := mockKernelOutputForCode(code)
	_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "status", reqID, map[string]any{"execution_state": "busy"}))
	if emitDrive && allowStdin {
		m.handleMockDriveColabReq(conn, br, reqID)
	}
	if strings.Contains(code, "getpass.getpass") {
		if !allowStdin {
			_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "error", reqID, map[string]any{
				"ename": "StdinNotImplementedError", "evalue": "getpass was called, but this frontend does not support input requests.",
			}))
			_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("shell", "execute_reply", reqID, map[string]any{"status": "error"}))
			_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "status", reqID, map[string]any{"execution_state": "idle"}))
			return
		}
		outText = m.handleMockGetpassInputReq(conn, br, reqID)
	}
	if strings.Contains(code, "time.sleep(99)") {
		time.Sleep(800 * time.Millisecond)
	}
	if sendBin {
		_ = writeUnmaskedServerFrame(conn, 0x2, mockJupyterBinary("iopub", "stream", reqID, map[string]any{"name": "stdout", "text": outText}))
	} else {
		_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "stream", reqID, map[string]any{"name": "stdout", "text": outText}))
	}
	if strings.Contains(code, "plt.show()") {
		_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "display_data", reqID, map[string]any{
			"data": map[string]any{
				"text/plain": "<Figure size 640x480>",
				"image/png":  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=",
			},
		}))
	}
	_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("shell", "execute_reply", reqID, map[string]any{"status": "ok"}))
	_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("iopub", "status", reqID, map[string]any{"execution_state": "idle"}))
}

func (m *mockColabServer) handleMockDriveColabReq(conn io.Writer, br *bufio.Reader, parentID string) {
	reqFrame, _ := json.Marshal(map[string]any{
		"channel":       "iopub",
		"header":        map[string]any{"msg_id": "colab-req-1", "msg_type": "colab_request"},
		"parent_header": map[string]any{"msg_id": parentID},
		"metadata":      map[string]any{"colab_msg_id": 7},
		"content":       map[string]any{"request": map[string]any{"authType": "dfs_ephemeral"}},
	})
	_ = writeUnmaskedServerFrame(conn, 0x1, reqFrame)
	replyRaw, err := readMaskedClientTextFrame(br)
	if err != nil {
		return
	}
	var rep struct {
		Header  jupyterHeader `json:"header"`
		Content struct {
			Value map[string]any `json:"value"`
		} `json:"content"`
	}
	if json.Unmarshal(replyRaw, &rep) == nil && rep.Header.MsgType == "input_reply" {
		m.mu.Lock()
		m.colabReplies = append(m.colabReplies, rep.Content.Value["colab_msg_id"])
		m.mu.Unlock()
	}
}

func (m *mockColabServer) handleMockGetpassInputReq(conn io.Writer, br *bufio.Reader, parentID string) string {
	_ = writeUnmaskedServerFrame(conn, 0x1, mockJupyterJSON("stdin", "input_request", parentID, map[string]any{
		"prompt":   "HF Token: ",
		"password": true,
	}))
	replyRaw, err := readMaskedClientTextFrame(br)
	if err != nil {
		return "INPUT_READ_ERR\n"
	}
	var rep struct {
		Header  jupyterHeader `json:"header"`
		Content struct {
			Value string `json:"value"`
		} `json:"content"`
	}
	if json.Unmarshal(replyRaw, &rep) == nil && rep.Header.MsgType == "input_reply" {
		return fmt.Sprintf("GOT_SECRET_LEN:%d\n", len(rep.Content.Value))
	}
	return "INPUT_BAD_REPLY\n"
}

func mockKernelOutputForCode(code string) string {
	switch {
	case strings.Contains(code, "__GAM_WORKLOAD__"):
		return `__GAM_WORKLOAD__:{"uptime_sec":84600,"sys":{"ram_used":2615,"ram_total":171060,"disk_used_gb":24,"disk_total_gb":236},"gpu":{"name":"NVIDIA A100-SXM4-40GB","util":62,"used":18420,"total":40960,"temp":54,"power":"182.5"},"procs":[{"pid":83189,"elapsed":"1h08m","cpu":"12.4","vram":14200,"cmd":"python3 /content/studio_worker/studio_colab_worker.py --token st_secret123456 --api-base https://example.com"}],"files":[{"name":"studio_worker","is_dir":true,"size":0},{"name":"studio_worker.zip","is_dir":false,"size":225063}]}` + "\n"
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
	origHunt, origNet, origHB, origReconn := colabHuntRetryInterval, colabNetRetryInterval, colabHeartbeatInterval, colabReconnectDelay
	origRecWait, origRecMax, origBootWait := colabSocketRecoverWait, colabSocketRecoverMaxWait, colabKernelBootRetryWait
	colabBaseURL = mock.srv.URL
	colabOAuthTokenURL = mock.srv.URL + "/oauth/token"
	colabUserInfoURL = mock.srv.URL + "/oauth/userinfo"
	colabPABaseURL = mock.srv.URL
	colabHuntRetryInterval = 30 * time.Millisecond
	colabNetRetryInterval = 30 * time.Millisecond
	colabHeartbeatInterval = 60 * time.Millisecond
	colabReconnectDelay = 30 * time.Millisecond
	colabSocketRecoverWait = 20 * time.Millisecond
	colabSocketRecoverMaxWait = 50 * time.Millisecond
	colabKernelBootRetryWait = 20 * time.Millisecond
	t.Cleanup(func() {
		colabBaseURL, colabOAuthTokenURL, colabUserInfoURL, colabPABaseURL = origBase, origTok, origUser, origPA
		colabHuntRetryInterval, colabNetRetryInterval, colabHeartbeatInterval, colabReconnectDelay = origHunt, origNet, origHB, origReconn
		colabSocketRecoverWait, colabSocketRecoverMaxWait, colabKernelBootRetryWait = origRecWait, origRecMax, origBootWait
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

func TestColabAssignPostTimeoutReconcilesSameNBH(t *testing.T) {
	mock := newMockColabServer(t)
	mock.slowPostDelay = 120 * time.Millisecond
	origAssignTimeout := colabAssignHTTPTimeout
	colabAssignHTTPTimeout = 40 * time.Millisecond
	t.Cleanup(func() { colabAssignHTTPTimeout = origAssignTimeout })

	_, acc, h := setupColabRuntimeTestEnv(t, mock)
	rec := doColabReq(h, http.MethodPost, "/api/colab/sessions/start", map[string]any{
		"account_id":  acc.ID,
		"gpu":         "A100",
		"high_ram":    true,
		"mount_drive": false,
		"auto_resume": true,
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("start 失败 %d: %s", rec.Code, rec.Body.String())
	}
	running := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning
	})
	if running.AttemptCount != 0 || !strings.Contains(running.AssignedGPU, "A100") {
		t.Fatalf("POST 超时后应通过同一 nbh 直接对账认领 A100，got attempt=%d gpu=%q", running.AttemptCount, running.AssignedGPU)
	}
}

func TestColabColdKernelReadyRetryAndDriveColabRequest(t *testing.T) {
	mock := newMockColabServer(t)
	mock.dropFirstKernelInfo = true
	mock.emitDriveColabReq = true

	origProbe := colabKernelReadyProbeWait
	origDrain := colabKernelIdleDrainWait
	colabKernelReadyProbeWait = 60 * time.Millisecond
	colabKernelIdleDrainWait = 20 * time.Millisecond
	t.Cleanup(func() {
		colabKernelReadyProbeWait = origProbe
		colabKernelIdleDrainWait = origDrain
	})

	_, acc, h := setupColabRuntimeTestEnv(t, mock)
	rec := doColabReq(h, http.MethodPost, "/api/colab/sessions/start", map[string]any{
		"account_id":     acc.ID,
		"gpu":            "A100",
		"high_ram":       true,
		"mount_drive":    true,
		"checkpoint_dir": "colab_checkpoints",
		"auto_resume":    true,
		"cells": []ColabCellSpec{
			{ID: "cell-1", Title: "单元格 1", Code: "print('hello-a100')"},
		},
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("start 失败 %d: %s", rec.Code, rec.Body.String())
	}
	running := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning
	})
	if !strings.Contains(running.AssignedGPU, "A100") {
		t.Fatalf("冷启动重试握手后应完成 nvidia-smi 验卡，got gpu=%q", running.AssignedGPU)
	}
	mock.mu.Lock()
	kiCalls, propCalls, replies := mock.kernelInfoCalls, mock.drivePropCalls, len(mock.colabReplies)
	mock.mu.Unlock()
	if kiCalls < 2 {
		t.Fatalf("首帧 kernel_info_request 丢弃后应自动重探，got kernelInfoCalls=%d", kiCalls)
	}
	if propCalls < 2 || replies != 1 {
		t.Fatalf("drive.mount 触发 colab_request 后应完成隧道凭据传播并回传 colab_reply，got propCalls=%d replies=%d", propCalls, replies)
	}
}

func TestDecodeJupyterBinaryFrameDefaultAndV1(t *testing.T) {
	// 1. jupyter-server 默认子协议：4 字节大端 nbufs + 偏移 + 完整 JSON envelope + buffer
	envJSON := mockJupyterJSON("iopub", "stream", "p-default", map[string]any{"name": "stdout", "text": "ok\n"})
	extraBuf := []byte("bin")
	var defBuf bytes.Buffer
	_ = binary.Write(&defBuf, binary.BigEndian, uint32(2))
	_ = binary.Write(&defBuf, binary.BigEndian, uint32(12))
	_ = binary.Write(&defBuf, binary.BigEndian, uint32(12+len(envJSON)))
	defBuf.Write(envJSON)
	defBuf.Write(extraBuf)
	env, err := decodeJupyterFrame(defBuf.Bytes())
	if err != nil || env.Header.MsgType != "stream" || env.ParentHeader.MsgID != "p-default" {
		t.Fatalf("解析默认 4 字节大端二进制帧失败: env=%+v err=%v", env, err)
	}

	// 2. 官方 v1 子协议：8 字节小端偏移表
	h, _ := json.Marshal(map[string]any{"msg_id": "srv-v1", "msg_type": "execute_reply"})
	p, _ := json.Marshal(map[string]any{"msg_id": "p-v1"})
	parts := [][]byte{[]byte("shell"), h, p, []byte("{}"), []byte(`{"status":"ok"}`)}
	var v1Buf bytes.Buffer
	_ = binary.Write(&v1Buf, binary.LittleEndian, uint64(len(parts)))
	off := (len(parts) + 1) * 8
	for _, part := range parts {
		_ = binary.Write(&v1Buf, binary.LittleEndian, uint64(off))
		off += len(part)
	}
	for _, part := range parts {
		v1Buf.Write(part)
	}
	envV1, err := decodeJupyterFrame(v1Buf.Bytes())
	if err != nil || envV1.Header.MsgType != "execute_reply" || envV1.ParentHeader.MsgID != "p-v1" {
		t.Fatalf("解析 v1 8 字节小端二进制帧失败: env=%+v err=%v", envV1, err)
	}
}

func TestColabSkipsBusyBrowserKernelAndSpawnsCleanKernel(t *testing.T) {
	mock := newMockColabServer(t)
	mock.activeAssignments["gpu-a100-browser-existing"] = colabAssignment{
		Accelerator: colabGPUA100,
		Endpoint:    "gpu-a100-browser-existing",
		Variant:     1,
		RuntimeProxyInfo: colabRuntimeProxyInfo{
			Token:                 "proxy-tok-existing",
			TokenExpiresInSeconds: 3600,
			URL:                   mock.srv.URL,
		},
	}
	mock.existingKernels = []jupyterKernelInfo{
		{ID: "busy-browser-kernel", Name: "python3", ExecutionState: "busy", Connections: 4},
	}

	_, acc, h := setupColabRuntimeTestEnv(t, mock)
	rec := doColabReq(h, http.MethodPost, "/api/colab/sessions/start", map[string]any{
		"account_id":  acc.ID,
		"gpu":         "A100",
		"high_ram":    true,
		"mount_drive": false,
		"auto_resume": true,
		"cells": []ColabCellSpec{
			{ID: "cell-1", Title: "单元格 1", Code: "print('fresh-kernel-ok')"},
		},
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("start 失败 %d: %s", rec.Code, rec.Body.String())
	}
	running := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning
	})
	if running.KernelID == "busy-browser-kernel" || running.KernelID != "kernel-py3-1" {
		t.Fatalf("应跳过网页占用的 busy 内核并新建独立内核，got kernel=%q", running.KernelID)
	}
	if !strings.Contains(running.AssignedGPU, "A100") {
		t.Fatalf("独立内核应完成 nvidia-smi 验卡，got gpu=%q", running.AssignedGPU)
	}
	if !strings.Contains(strings.Join(running.Logs, "\n"), "已直接复用接管") {
		t.Fatalf("复用已有运行中实例时日志应明确标注「已直接复用接管」，got logs=%v", running.Logs)
	}
	mock.mu.Lock()
	created := mock.createdKernelCount
	mock.mu.Unlock()
	if created != 1 {
		t.Fatalf("应调用 POST /api/kernels 新建 1 个独立内核，got created=%d", created)
	}
}

func TestColabInspectAndConnectOnlyMonitor(t *testing.T) {
	mock := newMockColabServer(t)
	mock.activeAssignments["gpu-a100-web-running"] = colabAssignment{
		Accelerator: colabGPUA100,
		Endpoint:    "gpu-a100-web-running",
		Variant:     1,
		RuntimeProxyInfo: colabRuntimeProxyInfo{
			Token:                 "proxy-tok-web",
			TokenExpiresInSeconds: 3600,
			URL:                   mock.srv.URL,
		},
	}
	mock.existingKernels = []jupyterKernelInfo{
		{ID: "busy-browser-kernel", Name: "python3", ExecutionState: "busy", Connections: 3},
	}

	_, acc, h := setupColabRuntimeTestEnv(t, mock)
	rec := doColabReq(h, http.MethodPost, fmt.Sprintf("/api/colab/sessions/%d/inspect", acc.ID), nil, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("inspect 失败 %d: %s", rec.Code, rec.Body.String())
	}
	var insp struct {
		HasRuntime bool             `json:"has_runtime"`
		Session    ColabSessionView `json:"session"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &insp); err != nil {
		t.Fatalf("解析 inspect 响应失败: %v", err)
	}
	if !insp.HasRuntime || insp.Session.Workload == nil {
		t.Fatalf("应探测到运行中的云端实例与 workload: %+v", insp)
	}
	wl := insp.Session.Workload
	if len(wl.Notebooks) != 1 || wl.Notebooks[0].Name != "Untitled2.ipynb" || wl.VRAMUsedMiB != 18420 {
		t.Fatalf("应读取网页 Notebook 与显存信息，got %+v", wl)
	}
	if len(wl.Processes) != 1 || strings.Contains(wl.Processes[0].Command, "st_secret123456") || !strings.Contains(wl.Processes[0].Command, "<REDACTED>") {
		t.Fatalf("进程命令行应存在且完成令牌脱敏，got %+v", wl.Processes)
	}

	// 启动 connect_only 无损接管监控：不得执行本地 cell-1，且应旁路采集网页 busy 内核实时输出并脱敏
	rec = doColabReq(h, http.MethodPost, "/api/colab/sessions/start", map[string]any{
		"account_id":   acc.ID,
		"gpu":          "A100",
		"high_ram":     true,
		"mount_drive":  true,
		"auto_resume":  true,
		"connect_only": true,
		"cells":        []ColabCellSpec{{ID: "cell-1", Title: "单元格 1", Code: "print('DO_NOT_RUN_LOCAL_CELL')"}},
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("connect_only start 失败 %d: %s", rec.Code, rec.Body.String())
	}
	mon := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning && v.Workload != nil && len(v.Workload.LiveOutputs) > 0
	})
	if strings.Contains(strings.Join(mon.Workload.LiveOutputs, "\n"), "st_live_secret_9999") {
		t.Fatalf("实时输出流应脱敏 st_ 令牌，got %v", mon.Workload.LiveOutputs)
	}
	mock.mu.Lock()
	executed := strings.Join(mock.executedCodes, "\n")
	mock.mu.Unlock()
	if strings.Contains(executed, "DO_NOT_RUN_LOCAL_CELL") {
		t.Fatalf("connect_only 模式严禁执行本地单元格，got executed=%q", executed)
	}
}

func TestColabForceNewHotStandbyAndReleaseOldRuntime(t *testing.T) {
	mock := newMockColabServer(t)
	mock.activeAssignments["gpu-a100-old-23h"] = colabAssignment{
		Accelerator: colabGPUA100,
		Endpoint:    "gpu-a100-old-23h",
		Variant:     1,
		RuntimeProxyInfo: colabRuntimeProxyInfo{
			Token: "proxy-tok-old", TokenExpiresInSeconds: 3600, URL: mock.srv.URL,
		},
	}

	_, acc, h := setupColabRuntimeTestEnv(t, mock)
	rec := doColabReq(h, http.MethodPost, "/api/colab/sessions/start", map[string]any{
		"account_id":  acc.ID,
		"gpu":         "A100",
		"high_ram":    true,
		"mount_drive": false,
		"auto_resume": true,
		"force_new":   true,
		"cells":       []ColabCellSpec{{ID: "cell-1", Title: "单元格 1", Code: "print('standby-a100')"}},
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("force_new start 失败 %d: %s", rec.Code, rec.Body.String())
	}
	running := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning && v.Workload != nil
	})
	if running.Endpoint == "" || running.Endpoint == "gpu-a100-old-23h" {
		t.Fatalf("force_new 必须另开全新实例而非复用旧实例，got %q", running.Endpoint)
	}
	if running.Workload.UptimeSec != 84600 || len(running.Workload.AllRuntimes) != 2 {
		t.Fatalf("应返回 uptime_sec=84600 且并行列出 2 台实例，got uptime=%d runtimes=%+v", running.Workload.UptimeSec, running.Workload.AllRuntimes)
	}

	relRec := doColabReq(h, http.MethodPost, fmt.Sprintf("/api/colab/sessions/%d/release-runtime", acc.ID), map[string]any{
		"endpoint": "gpu-a100-old-23h",
	}, true)
	if relRec.Code != http.StatusOK {
		t.Fatalf("release-runtime 失败 %d: %s", relRec.Code, relRec.Body.String())
	}
	var after ColabSessionView
	_ = json.Unmarshal(relRec.Body.Bytes(), &after)
	if after.Endpoint != running.Endpoint || after.Workload == nil || len(after.Workload.AllRuntimes) != 1 {
		t.Fatalf("释放旧卡后新卡应保持托管且仅剩 1 台实例，got endpoint=%q runtimes=%+v", after.Endpoint, after.Workload)
	}
	mock.mu.Lock()
	unassigned := append([]string(nil), mock.unassignedHistory...)
	mock.mu.Unlock()
	if len(unassigned) != 1 || unassigned[0] != "gpu-a100-old-23h" {
		t.Fatalf("应仅释放旧实例 gpu-a100-old-23h，got %v", unassigned)
	}
}

func TestColabForceNew412ConcurrentLimitDoesNotAdoptOld(t *testing.T) {
	mock := newMockColabServer(t)
	mock.failAssign412 = true
	mock.activeAssignments["gpu-a100-old-23h"] = colabAssignment{
		Accelerator: colabGPUA100,
		Endpoint:    "gpu-a100-old-23h",
		Variant:     1,
		RuntimeProxyInfo: colabRuntimeProxyInfo{
			Token: "proxy-tok-old", TokenExpiresInSeconds: 3600, URL: mock.srv.URL,
		},
	}

	_, acc, h := setupColabRuntimeTestEnv(t, mock)
	rec := doColabReq(h, http.MethodPost, "/api/colab/sessions/start", map[string]any{
		"account_id":  acc.ID,
		"gpu":         "A100",
		"high_ram":    true,
		"mount_drive": false,
		"auto_resume": true,
		"force_new":   true,
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("force_new 412 start 失败 %d: %s", rec.Code, rec.Body.String())
	}
	errView := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusError
	})
	if errView.Endpoint != "" || !strings.Contains(errView.LastError, "并发实例上限（412）") {
		t.Fatalf("412 并发上限时不得复用旧卡并应给出明确提示，got ep=%q err=%q", errView.Endpoint, errView.LastError)
	}
}

func TestColabInspectAutoTailsBusyBrowserCellAndHTTPTelemetryFallback(t *testing.T) {
	mock := newMockColabServer(t)
	mock.failCreateKernel = true
	mock.activeAssignments["gpu-a100-old-web"] = colabAssignment{
		Accelerator: colabGPUA100,
		Endpoint:    "gpu-a100-old-web",
		Variant:     1,
		RuntimeProxyInfo: colabRuntimeProxyInfo{
			Token: "proxy-tok-web", TokenExpiresInSeconds: 3600, URL: mock.srv.URL,
		},
	}
	mock.existingKernels = []jupyterKernelInfo{
		{ID: "busy-browser-kernel", Name: "python3", ExecutionState: "busy", Connections: 2},
	}

	_, acc, h := setupColabRuntimeTestEnv(t, mock)
	rec := doColabReq(h, http.MethodPost, fmt.Sprintf("/api/colab/sessions/%d/inspect", acc.ID), nil, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("inspect 失败 %d: %s", rec.Code, rec.Body.String())
	}
	var insp struct {
		HasRuntime bool             `json:"has_runtime"`
		Session    ColabSessionView `json:"session"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &insp); err != nil || !insp.HasRuntime || insp.Session.Workload == nil {
		t.Fatalf("解析 inspect 响应失败: err=%v body=%s", err, rec.Body.String())
	}
	wl := insp.Session.Workload
	if !wl.ProbePartial || wl.GPUName != "NVIDIA A100-SXM4-80GB" || wl.VRAMTotalMiB != 81920 || wl.UptimeSec != 84600 {
		t.Fatalf("即使内核探针不可用，零内核 HTTP 遥测仍应补齐 GPU/显存/24h 运行时长，got %+v", wl)
	}
	if len(wl.WorkspaceFiles) != 1 || wl.WorkspaceFiles[0].Name != "studio_worker" {
		t.Fatalf("零内核 /api/contents/content 应返回 /content 文件并跳过 sample_data，got %+v", wl.WorkspaceFiles)
	}

	// 验证即使未点「启动」处于 idle，GET /api/colab/sessions 也会持续返回被动旁路采集的单元格输入与实时输出（且脱敏）
	polled := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Workload != nil && len(v.Workload.LiveOutputs) > 0 && len(v.Workload.ActiveCells) > 0
	})
	joinedOut := strings.Join(polled.Workload.LiveOutputs, "\n")
	if !strings.Contains(joinedOut, "worker heartbeat") || strings.Contains(joinedOut, "st_live_secret_9999") {
		t.Fatalf("idle 状态下应持续旁路同步并脱敏网页实时日志，got %v", polled.Workload.LiveOutputs)
	}
	cellCode := polled.Workload.ActiveCells[0].Code
	if !strings.Contains(cellCode, "studio_colab_worker.py") || strings.Contains(cellCode, "st_tok_12345678") {
		t.Fatalf("应实时捕获并脱敏网页正在运行的单元格代码，got %+v", polled.Workload.ActiveCells)
	}
}

func TestColabCellStdinGetpassAndSwitchRuntimeWithoutAutoRun(t *testing.T) {
	mock := newMockColabServer(t)
	mock.activeAssignments["gpu-a100-old"] = colabAssignment{
		Accelerator: colabGPUA100, Endpoint: "gpu-a100-old", Variant: 1,
		RuntimeProxyInfo: colabRuntimeProxyInfo{Token: "tok-old", TokenExpiresInSeconds: 3600, URL: mock.srv.URL},
	}
	mock.activeAssignments["gpu-a100-new"] = colabAssignment{
		Accelerator: colabGPUA100, Endpoint: "gpu-a100-new", Variant: 1,
		RuntimeProxyInfo: colabRuntimeProxyInfo{Token: "tok-new", TokenExpiresInSeconds: 3600, URL: mock.srv.URL},
	}
	_, acc, h := setupColabRuntimeTestEnv(t, mock)

	// 1. 仅连接待命：不自动运行任何单元格
	rec := doColabReq(h, http.MethodPost, "/api/colab/sessions/start", map[string]any{
		"account_id": acc.ID, "gpu": "A100", "high_ram": true, "mount_drive": false, "auto_resume": true, "connect_only": true,
		"cells": []ColabCellSpec{{ID: "c1", Title: "单元格 1", Code: "print('NEVER_AUTORUN')"}},
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("connect_only start 失败 %d: %s", rec.Code, rec.Body.String())
	}
	_ = waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool { return v.Status == colabStatusRunning })

	// 2. 切换目标实例到 gpu-a100-new：不销毁旧卡、显示内存与磁盘、不自动运行单元格
	swRec := doColabReq(h, http.MethodPost, fmt.Sprintf("/api/colab/sessions/%d/switch-runtime", acc.ID), map[string]any{"endpoint": "gpu-a100-new"}, true)
	if swRec.Code != http.StatusOK {
		t.Fatalf("switch-runtime 失败 %d: %s", swRec.Code, swRec.Body.String())
	}
	switched := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning && v.Endpoint == "gpu-a100-new" && v.Workload != nil && v.Workload.RAMTotalMiB > 0
	})
	if switched.Workload.DiskTotalGB <= 0 || len(mock.unassignedHistory) != 0 {
		t.Fatalf("切卡应展示内存/磁盘且不销毁旧卡，got disk=%d unassigned=%v", switched.Workload.DiskTotalGB, mock.unassignedHistory)
	}
	mock.mu.Lock()
	execSoFar := strings.Join(mock.executedCodes, "\n")
	mock.mu.Unlock()
	if strings.Contains(execSoFar, "NEVER_AUTORUN") {
		t.Fatalf("连卡/切卡严禁自动执行用户单元格，got %q", execSoFar)
	}

	// 3. 手动点跑包含 getpass.getpass 的单元格，提交隐藏输入且绝不回显密钥
	runRec := doColabReq(h, http.MethodPost, fmt.Sprintf("/api/colab/sessions/%d/run-cell", acc.ID), map[string]any{
		"cell_id": "c2", "code": "import getpass\ntok = getpass.getpass('HF Token: ')",
	}, true)
	if runRec.Code != http.StatusOK {
		t.Fatalf("run-cell 失败 %d: %s", runRec.Code, runRec.Body.String())
	}
	waiting := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.PendingInput != nil && v.PendingInput.Password && v.PendingInput.CellID == "c2"
	})
	if waiting.PendingInput.Prompt != "HF Token:" {
		t.Fatalf("应返回 getpass 提示文案，got %+v", waiting.PendingInput)
	}
	inRec := doColabReq(h, http.MethodPost, fmt.Sprintf("/api/colab/sessions/%d/input", acc.ID), map[string]any{"value": "hf_super_secret_token"}, true)
	if inRec.Code != http.StatusOK {
		t.Fatalf("submit input 失败 %d: %s", inRec.Code, inRec.Body.String())
	}
	done := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		for _, c := range v.Cells {
			if c.ID == "c2" && c.Status == colabCellDone {
				return true
			}
		}
		return false
	})
	var c2Out string
	for _, c := range done.Cells {
		if c.ID == "c2" {
			c2Out = strings.Join(c.Outputs, "\n")
		}
	}
	if !strings.Contains(c2Out, "GOT_SECRET_LEN:21") || strings.Contains(c2Out+strings.Join(done.Logs, "\n"), "hf_super_secret_token") {
		t.Fatalf("getpass 应拿到 21 字节且不泄漏明文，got out=%q logs=%v", c2Out, done.Logs)
	}
}

func TestAppendCellOutputCarriageReturnAndRingCap(t *testing.T) {
	m := &colabRuntimeManager{}
	live := &colabLiveSession{
		cells: []ColabCellView{{ID: "c1", Outputs: []string{}}},
	}

	m.appendCellOutput(live, "c1", "line-1")
	m.appendCellOutput(live, "c1", "Downloading 10%\rDownloading 50%")
	m.appendCellOutput(live, "c1", "\rDownloading 100%")
	if len(live.cells[0].Outputs) != 1 || live.cells[0].Outputs[0] != "Downloading 100%" {
		t.Fatalf("回车进度条应原地覆盖末行，got %v", live.cells[0].Outputs)
	}
	if len(live.logs) != 1 {
		t.Fatalf("进度条原地刷新不应重复刷入连接日志，got %v", live.logs)
	}

	for i := 0; i < maxColabCellOutputLines+25; i++ {
		m.appendCellOutput(live, "c1", fmt.Sprintf("step-%d", i))
	}
	outs := live.cells[0].Outputs
	if len(outs) != maxColabCellOutputLines {
		t.Fatalf("单元格输出应限制在 %d 行，got %d", maxColabCellOutputLines, len(outs))
	}
	wantLast := fmt.Sprintf("step-%d", maxColabCellOutputLines+24)
	if outs[len(outs)-1] != wantLast {
		t.Fatalf("环形滚动末行应为 %q，got %q", wantLast, outs[len(outs)-1])
	}
}

func makeAppHarnessFromStore(t *testing.T, st *Store) (*App, http.Handler) {
	t.Helper()
	app2 := &App{store: st, dataDir: t.TempDir(), addr: "127.0.0.1:17800", pending: map[string]pendingAuth{}}
	t.Cleanup(func() {
		if app2.colabRT != nil {
			app2.colabRT.mu.Lock()
			ids := make([]int64, 0, len(app2.colabRT.sessions))
			for id := range app2.colabRT.sessions {
				ids = append(ids, id)
			}
			app2.colabRT.mu.Unlock()
			for _, id := range ids {
				app2.colabRT.stopRunnerOnly(id)
			}
		}
	})
	return app2, app2.routes()
}

func TestColabPersistOutputsAndReattachBusyCellAfterRestart(t *testing.T) {
	mock := newMockColabServer(t)
	app1, acc, h := setupColabRuntimeTestEnv(t, mock)
	cells := []ColabCellSpec{
		{ID: "c1", Title: "单元格 1", Code: "print('INIT_DONE')"},
		{ID: "c2", Title: "单元格 2", Code: "subprocess.run(['python3', 'studio_colab_worker.py', '--help'], check=True)"},
		{ID: "c4", Title: "单元格 4", Code: "cmd = ['/content/studio_worker/studio_colab_worker.py', '--api-base', 'https://example.com']\nprint('WORKER_BOOT')"},
	}
	// 1. 首次启动并在 c1 执行产生输出，模拟 c4 处于运行态并落盘
	if rec := doColabReq(h, http.MethodPut, fmt.Sprintf("/api/colab/sessions/%d/cells", acc.ID), map[string]any{
		"name": "worker-nb", "gpu": "A100", "high_ram": true, "mount_drive": false, "auto_resume": true, "cells": cells,
	}, true); rec.Code != http.StatusOK {
		t.Fatalf("保存单元格失败 %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doColabReq(h, http.MethodPost, fmt.Sprintf("/api/colab/sessions/%d/run-cell", acc.ID), map[string]any{
		"cell_id": "c1", "code": cells[0].Code,
	}, true); rec.Code != http.StatusOK {
		t.Fatalf("运行 c1 失败 %d: %s", rec.Code, rec.Body.String())
	}
	ran := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning && len(v.Cells) == 3 && v.Cells[0].Status == colabCellDone
	})
	if len(ran.Cells[0].Outputs) == 0 {
		t.Fatalf("c1 应已有输出，got %+v", ran.Cells[0])
	}
	// 写入模拟重启前 c4 正在运行的持久化快照，并停止 app1 本地协程（不销毁云端实例）
	rtSaved := colabPersistedRuntime{
		Endpoint: ran.Endpoint, KernelID: "headless-worker-kernel", AssignedGPU: "NVIDIA A100-SXM4-80GB",
		ActiveCellID: "c4", ExecSeq: 1,
		Cells: []ColabCellView{
			ran.Cells[0],
			ran.Cells[1],
			{ID: "c4", Title: "单元格 4", Code: cells[2].Code, Status: colabCellRunning, Outputs: []string{"PREV_BOOT_LINE_1"}},
		},
		Logs: []string{"[15:40:50] 算力节点已启动"},
	}
	rawRT, _ := json.Marshal(rtSaved)
	app1.colabManager().stopRunnerOnly(acc.ID)
	if err := app1.store.SaveColabSessionRuntimeJSON(acc.ID, string(rawRT)); err != nil {
		t.Fatalf("写入 runtime_json 失败: %v", err)
	}

	// 2. 模拟客户端重启（新建 app2 共享同一 SQLite），冷启动即可见重启前历史输出
	finishCh := make(chan struct{})
	mock.mu.Lock()
	mock.noBrowserSessions = true
	mock.reattachKernelID = "headless-worker-kernel"
	mock.reattachFinishCh = finishCh
	mock.existingKernels = []jupyterKernelInfo{
		{ID: "headless-worker-kernel", Name: "python3", ExecutionState: "busy", Connections: 0},
	}
	mock.mu.Unlock()

	app2, h2 := makeAppHarnessFromStore(t, app1.store)
	coldList := doColabReq(h2, http.MethodGet, "/api/colab/sessions", nil, false)
	if coldList.Code != http.StatusOK || !strings.Contains(coldList.Body.String(), "PREV_BOOT_LINE_1") {
		t.Fatalf("重启后冷启动应立即可见历史输出，code=%d body=%s", coldList.Code, coldList.Body.String())
	}

	// 3. inspect 自动重连云端忙碌内核到 c4，实时接收新日志并在 idle 后落态完成
	inspRec := doColabReq(h2, http.MethodPost, fmt.Sprintf("/api/colab/sessions/%d/inspect", acc.ID), map[string]any{}, true)
	if inspRec.Code != http.StatusOK {
		t.Fatalf("inspect 失败 %d: %s", inspRec.Code, inspRec.Body.String())
	}
	liveView := waitForSessionStatus(t, h2, acc.ID, func(v ColabSessionView) bool {
		return len(v.Cells) == 3 && strings.Contains(strings.Join(v.Cells[2].Outputs, "\n"), "REATTACHED_WORKER_LIVE_LINE")
	})
	c4Joined := strings.Join(liveView.Cells[2].Outputs, "\n")
	if !strings.Contains(c4Joined, "PREV_BOOT_LINE_1") {
		t.Fatalf("重连后应保留历史输出再追加新日志，got %q", c4Joined)
	}
	close(finishCh)
	doneView := waitForSessionStatus(t, h2, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning && len(v.Cells) == 3 && v.Cells[2].Status == colabCellDone
	})
	if doneView.Endpoint != ran.Endpoint {
		t.Fatalf("重连完成后应保持绑定原实例 %s，got %s", ran.Endpoint, doneView.Endpoint)
	}
	app2.colabManager().stopRunnerOnly(acc.ID)
	assertHeuristicOrphanKernelReattach(t, app1.store, mock, acc.ID, ran.Endpoint, cells)
}

func assertHeuristicOrphanKernelReattach(t *testing.T, st *Store, mock *mockColabServer, accountID int64, endpoint string, cells []ColabCellSpec) {
	t.Helper()
	// 故意写入上一轮误绑到 c2（含 --help 同名脚本）的快照，验证新版自动纠偏改绑回 c4 并清掉 c2 误绑提示
	wrongRT, _ := json.Marshal(colabPersistedRuntime{
		Endpoint: endpoint, KernelID: "headless-worker-kernel", ActiveCellID: "c2",
		Cells: []ColabCellView{
			{ID: "c1", Title: "单元格 1", Code: cells[0].Code, Status: colabCellIdle},
			{ID: "c2", Title: "单元格 2", Code: cells[1].Code, Status: colabCellRunning, Outputs: []string{colabReattachBannerPrefix + " (headless)"}},
			{ID: "c4", Title: "单元格 4", Code: cells[2].Code, Status: colabCellIdle},
		},
	})
	if err := st.SaveColabSessionRuntimeJSON(accountID, string(wrongRT)); err != nil {
		t.Fatalf("写入误绑 runtime_json 失败: %v", err)
	}
	finishCh := make(chan struct{})
	mock.mu.Lock()
	mock.reattachFinishCh = finishCh
	mock.existingKernels = []jupyterKernelInfo{
		{ID: "headless-worker-kernel", Name: "python3", ExecutionState: "busy", Connections: 0},
	}
	mock.mu.Unlock()
	app3, h3 := makeAppHarnessFromStore(t, st)
	if rec := doColabReq(h3, http.MethodPost, fmt.Sprintf("/api/colab/sessions/%d/inspect", accountID), map[string]any{}, true); rec.Code != http.StatusOK {
		t.Fatalf("启发式 inspect 失败 %d: %s", rec.Code, rec.Body.String())
	}
	heurView := waitForSessionStatus(t, h3, accountID, func(v ColabSessionView) bool {
		return len(v.Cells) == 3 && strings.Contains(strings.Join(v.Cells[2].Outputs, "\n"), "REATTACHED_WORKER_LIVE_LINE")
	})
	c4Text := strings.Join(heurView.Cells[2].Outputs, "\n")
	if heurView.KernelID != "headless-worker-kernel" || len(heurView.Cells[1].Outputs) != 0 || !strings.Contains(c4Text, "[云端进程实况] PID 83189") {
		t.Fatalf("应自动纠偏绑到 c4、清空 c2 误绑提示并回填云端进程实况，got kid=%q c2=%v c4=%q", heurView.KernelID, heurView.Cells[1].Outputs, c4Text)
	}
	close(finishCh)
	waitForSessionStatus(t, h3, accountID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning && len(v.Cells) == 3 && v.Cells[2].Status == colabCellDone
	})
	app3.colabManager().stopRunnerOnly(accountID)
}

func TestColabReattachWorksWhenProbeFailsUnderHeavyLoadAndSupportsInterrupt(t *testing.T) {
	mock := newMockColabServer(t)
	finishCh := make(chan struct{})
	defer close(finishCh)
	mock.failCreateKernel = true
	mock.noBrowserSessions = true
	mock.reattachKernelID = "headless-worker-kernel"
	mock.reattachFinishCh = finishCh
	mock.activeAssignments["gpu-a100-heavy-load"] = colabAssignment{
		Accelerator: colabGPUA100,
		Endpoint:    "gpu-a100-heavy-load",
		Variant:     1,
		RuntimeProxyInfo: colabRuntimeProxyInfo{
			Token: "tok-heavy", TokenExpiresInSeconds: 3600, URL: mock.srv.URL,
		},
	}
	mock.existingKernels = []jupyterKernelInfo{
		{ID: "headless-worker-kernel", Name: "python3", ExecutionState: "busy", Connections: 0},
	}

	app1, acc, h := setupColabRuntimeTestEnv(t, mock)
	cells := []ColabCellSpec{
		{ID: "c1", Title: "单元格 1", Code: "print('init')"},
		{ID: "c4", Title: "单元格 4", Code: "print('worker-heavy')"},
	}
	if rec := doColabReq(h, http.MethodPut, fmt.Sprintf("/api/colab/sessions/%d/cells", acc.ID), map[string]any{
		"name": "heavy-nb", "gpu": "A100", "high_ram": true, "mount_drive": false, "auto_resume": true, "cells": cells,
	}, true); rec.Code != http.StatusOK {
		t.Fatalf("保存单元格失败 %d: %s", rec.Code, rec.Body.String())
	}
	rtSaved, _ := json.Marshal(colabPersistedRuntime{
		Endpoint: "gpu-a100-heavy-load", KernelID: "headless-worker-kernel", ActiveCellID: "c4",
		Cells: []ColabCellView{
			{ID: "c1", Title: "单元格 1", Code: cells[0].Code, Status: colabCellIdle},
			{ID: "c4", Title: "单元格 4", Code: cells[1].Code, Status: colabCellRunning, Outputs: []string{"PREV_LINE_BEFORE_RESTART"}},
		},
	})
	if err := app1.store.SaveColabSessionRuntimeJSON(acc.ID, string(rtSaved)); err != nil {
		t.Fatalf("写入 runtime_json 失败: %v", err)
	}

	app2, h2 := makeAppHarnessFromStore(t, app1.store)
	app2.resumePersistedColabSessions()

	liveView := waitForSessionStatus(t, h2, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusExecuting &&
			v.ActiveCellID == "c4" &&
			len(v.Cells) == 2 &&
			v.Cells[1].Status == colabCellRunning &&
			strings.Contains(strings.Join(v.Cells[1].Outputs, "\n"), "REATTACHED_WORKER_LIVE_LINE")
	})
	if liveView.Workload == nil || !liveView.Workload.ProbePartial {
		t.Fatalf("应在高负载探针降级（probe_partial=true）下仍成功接回运行态，got workload=%+v", liveView.Workload)
	}
	if !strings.Contains(strings.Join(liveView.Cells[1].Outputs, "\n"), "PREV_LINE_BEFORE_RESTART") {
		t.Fatalf("接回后应保留重启前日志并追加实时流，got %v", liveView.Cells[1].Outputs)
	}

	intRec := doColabReq(h2, http.MethodPost, fmt.Sprintf("/api/colab/sessions/%d/interrupt", acc.ID), map[string]any{}, true)
	if intRec.Code != http.StatusOK {
		t.Fatalf("一键停止运行中单元格失败 %d: %s", intRec.Code, intRec.Body.String())
	}
	mock.mu.Lock()
	interrupts := mock.interruptCount
	mock.mu.Unlock()
	if interrupts < 1 {
		t.Fatalf("点击停止后应向目标内核发送 /interrupt 指令，got interruptCount=%d", interrupts)
	}
	afterStop := waitForSessionStatus(t, h2, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning && len(v.Cells) == 2 && v.Cells[1].Status != colabCellRunning
	})
	if afterStop.ActiveCellID != "" {
		t.Fatalf("中断后应退出运行态并保留 GPU 实例，got active=%q status=%q", afterStop.ActiveCellID, afterStop.Status)
	}
	app2.colabManager().stopRunnerOnly(acc.ID)
}

func TestColabKernelInitFailureNeverUnassignsAdoptedOrNewGPU(t *testing.T) {
	mock := newMockColabServer(t)
	mock.failCreateKernel = true
	mock.activeAssignments["gpu-a100-adopted-keep"] = colabAssignment{
		Accelerator: colabGPUA100,
		Endpoint:    "gpu-a100-adopted-keep",
		Variant:     1,
		RuntimeProxyInfo: colabRuntimeProxyInfo{
			Token: "tok-keep", TokenExpiresInSeconds: 3600, URL: mock.srv.URL,
		},
	}

	_, acc, h := setupColabRuntimeTestEnv(t, mock)
	rec := doColabReq(h, http.MethodPost, "/api/colab/sessions/start", map[string]any{
		"account_id":   acc.ID,
		"gpu":          "A100",
		"high_ram":     true,
		"mount_drive":  false,
		"auto_resume":  true,
		"connect_only": true,
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("start 失败 %d: %s", rec.Code, rec.Body.String())
	}
	_ = waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.AttemptCount >= 2
	})
	mock.mu.Lock()
	unassignedMid := append([]string(nil), mock.unassignedHistory...)
	mock.failCreateKernel = false
	mock.mu.Unlock()
	if len(unassignedMid) != 0 {
		t.Fatalf("内核初始化失败绝不得自动销毁已有云端 GPU，got unassigned=%v", unassignedMid)
	}

	running := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning && v.Endpoint == "gpu-a100-adopted-keep"
	})
	mock.mu.Lock()
	unassignedAfter := append([]string(nil), mock.unassignedHistory...)
	mock.mu.Unlock()
	if len(unassignedAfter) != 0 || running.Endpoint != "gpu-a100-adopted-keep" {
		t.Fatalf("网络恢复后应无缝接入原 A100 且零释放，got ep=%q unassigned=%v", running.Endpoint, unassignedAfter)
	}
}

func TestColabSleepWakeRecoversRunningCellAndRefreshes401Token(t *testing.T) {
	mock := newMockColabServer(t)
	finishCh := make(chan struct{})
	var closeFinish sync.Once
	t.Cleanup(func() { closeFinish.Do(func() { close(finishCh) }) })
	mock.noBrowserSessions = true
	mock.failCreateKernel = true
	mock.versionedAccessTokens = true
	mock.dropFirstReattachWS = true
	mock.reattachKernelID = "headless-worker-kernel"
	mock.reattachFinishCh = finishCh
	mock.activeAssignments["gpu-a100-sleep-keep"] = colabAssignment{
		Accelerator: colabGPUA100, Endpoint: "gpu-a100-sleep-keep", Variant: 1,
		RuntimeProxyInfo: colabRuntimeProxyInfo{Token: "tok-sleep", TokenExpiresInSeconds: 3600, URL: mock.srv.URL},
	}
	mock.existingKernels = []jupyterKernelInfo{
		{ID: "headless-worker-kernel", Name: "python3", ExecutionState: "busy", Connections: 0},
	}

	app1, acc, h := setupColabRuntimeTestEnv(t, mock)
	cells := []ColabCellSpec{
		{ID: "c1", Title: "单元格 1", Code: "print('init')"},
		{ID: "c4", Title: "单元格 4", Code: "print('worker-sleep')"},
	}
	if rec := doColabReq(h, http.MethodPut, fmt.Sprintf("/api/colab/sessions/%d/cells", acc.ID), map[string]any{
		"name": "sleep-nb", "gpu": "A100", "high_ram": true, "mount_drive": false, "auto_resume": true, "cells": cells,
	}, true); rec.Code != http.StatusOK {
		t.Fatalf("保存单元格失败 %d: %s", rec.Code, rec.Body.String())
	}
	rtSaved, _ := json.Marshal(colabPersistedRuntime{
		Endpoint: "gpu-a100-sleep-keep", KernelID: "headless-worker-kernel", ActiveCellID: "c4",
		Cells: []ColabCellView{
			{ID: "c1", Title: "单元格 1", Code: cells[0].Code, Status: colabCellIdle},
			{ID: "c4", Title: "单元格 4", Code: cells[1].Code, Status: colabCellRunning, Outputs: []string{"PREV_BOOT"}},
		},
	})
	if err := app1.store.SaveColabSessionRuntimeJSON(acc.ID, string(rtSaved)); err != nil {
		t.Fatalf("写入 runtime_json 失败: %v", err)
	}

	app2, h2 := makeAppHarnessFromStore(t, app1.store)
	app2.resumePersistedColabSessions()

	recovered := waitForSessionStatus(t, h2, acc.ID, func(v ColabSessionView) bool {
		if v.Status != colabStatusExecuting || v.ActiveCellID != "c4" || len(v.Cells) != 2 {
			return false
		}
		joined := strings.Join(v.Cells[1].Outputs, "\n")
		return strings.Contains(joined, "BEFORE_SLEEP_LINE") && strings.Contains(joined, "AFTER_WAKE_LIVE_LINE")
	})
	if recovered.ReconnectCount != 0 || recovered.Endpoint != "gpu-a100-sleep-keep" {
		t.Fatalf("休眠断网恢复应原地重连原内核而非拆会话重连，got reconn=%d ep=%q", recovered.ReconnectCount, recovered.Endpoint)
	}
	mock.mu.Lock()
	unassigned := append([]string(nil), mock.unassignedHistory...)
	issued := mock.tokenIssueSeq
	mock.mu.Unlock()
	if len(unassigned) != 0 || issued < 3 {
		t.Fatalf("休眠唤醒 401 应刷新令牌且零释放 GPU，got unassigned=%v issued=%d", unassigned, issued)
	}
	if gotAcc, err := app1.store.GetAccount(acc.ID); err != nil || gotAcc.ColabRefreshToken == "" {
		t.Fatalf("401 刷新成功后不得误清 refresh_token，got err=%v tok=%+v", err, gotAcc)
	}

	closeFinish.Do(func() { close(finishCh) })
	doneView := waitForSessionStatus(t, h2, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning && len(v.Cells) == 2 && v.Cells[1].Status == colabCellDone
	})
	if doneView.Endpoint != "gpu-a100-sleep-keep" {
		t.Fatalf("恢复收流完成后应继续保持原 GPU，got %q", doneView.Endpoint)
	}
	app2.colabManager().stopRunnerOnly(acc.ID)
}
