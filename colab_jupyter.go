package main

// Colab Jupyter 内核 REST + 代理感知 TLS WebSocket 客户端（零第三方依赖）：
// - 复用 cdp.go 的 wsConn 完成 RFC 6455 帧编解码；
// - 支持账号独立代理（http / https CONNECT 与 socks5 RFC 1928 无密码握手）直连 *.prod.colab.dev；
// - 支持 Jupyter v5.3 Text 与 Binary 帧解析、25s Ping 静默期保活与 ctx 取消即时唤醒。

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	colabTCPDialTimeout      = 20 * time.Second
	colabWSHandshakeTimeout  = 20 * time.Second
	colabWSPingInterval      = 25 * time.Second
	colabKernelBootRetries   = 3
	colabKernelBootRetryWait = 1500 * time.Millisecond
	colabJupyterProtocolVer  = "5.3"
	colabKernelNamePython3   = "python3"
)

var (
	errColabKernelDisconnected = errors.New("Colab 云端内核连接已断开")
	ansiEscapeRe               = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)
)

type bufferedNetConn struct {
	net.Conn
	br *bufio.Reader
}

func (c *bufferedNetConn) Read(p []byte) (int, error) {
	return c.br.Read(p)
}

/* ───────── 代理感知 TCP 拨号（直连 / HTTP(S) CONNECT / SOCKS5） ───────── */

func dialColabTCP(ctx context.Context, proxyRaw, targetAddr string) (net.Conn, error) {
	p := strings.TrimSpace(proxyRaw)
	if p == "" {
		d := &net.Dialer{Timeout: colabTCPDialTimeout}
		return d.DialContext(ctx, "tcp", targetAddr)
	}
	u, err := parseProxy(p)
	if err != nil {
		return nil, err
	}
	switch u.Scheme {
	case "socks5":
		return dialSOCKS5Proxy(ctx, u.Host, targetAddr)
	case "http", "https":
		return dialHTTPConnectProxy(ctx, u, targetAddr)
	default:
		return nil, fmt.Errorf("不支持的代理协议：%s", u.Scheme)
	}
}

func dialHTTPConnectProxy(ctx context.Context, proxyURL *url.URL, targetAddr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: colabTCPDialTimeout}
	rawConn, err := d.DialContext(ctx, "tcp", proxyURL.Host)
	if err != nil {
		return nil, fmt.Errorf("连接 HTTP 代理失败：%w", err)
	}
	conn := rawConn
	if proxyURL.Scheme == "https" {
		tlsConn := tls.Client(rawConn, &tls.Config{ServerName: proxyURL.Hostname(), MinVersion: tls.VersionTLS12})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			rawConn.Close()
			return nil, fmt.Errorf("HTTPS 代理握手失败：%w", err)
		}
		conn = tlsConn
	}
	applyConnDeadline(ctx, conn, colabWSHandshakeTimeout)
	reqLine := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Connection: Keep-Alive\r\n\r\n", targetAddr, targetAddr)
	if _, err := io.WriteString(conn, reqLine); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("读取代理 CONNECT 响应失败：%w", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		conn.Close()
		return nil, fmt.Errorf("代理拒绝建立隧道：%s", resp.Status)
	}
	_ = conn.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		return &bufferedNetConn{Conn: conn, br: br}, nil
	}
	return conn, nil
}

func dialSOCKS5Proxy(ctx context.Context, proxyHost, targetAddr string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(targetAddr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return nil, fmt.Errorf("目标端口无效：%s", portStr)
	}
	d := &net.Dialer{Timeout: colabTCPDialTimeout}
	conn, err := d.DialContext(ctx, "tcp", proxyHost)
	if err != nil {
		return nil, fmt.Errorf("连接 SOCKS5 代理失败：%w", err)
	}
	applyConnDeadline(ctx, conn, colabWSHandshakeTimeout)
	if err := socks5Handshake(conn, host, uint16(port)); err != nil {
		conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

func socks5Handshake(conn net.Conn, host string, port uint16) error {
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		return err
	}
	var greet [2]byte
	if _, err := io.ReadFull(conn, greet[:]); err != nil {
		return err
	}
	if greet[0] != 0x05 || greet[1] != 0x00 {
		return errors.New("SOCKS5 代理握手失败（仅支持无密码代理）")
	}
	req := buildSOCKS5ConnectReq(host, port)
	if _, err := conn.Write(req); err != nil {
		return err
	}
	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return err
	}
	if hdr[0] != 0x05 || hdr[1] != 0x00 {
		return fmt.Errorf("SOCKS5 代理连接目标失败（状态码 0x%02x）", hdr[1])
	}
	return drainSOCKS5BindAddr(conn, hdr[3])
}

func buildSOCKS5ConnectReq(host string, port uint16) []byte {
	req := []byte{0x05, 0x01, 0x00}
	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			req = append(req, 0x01)
			req = append(req, ip4...)
		} else {
			req = append(req, 0x04)
			req = append(req, ip.To16()...)
		}
	} else {
		req = append(req, 0x03, byte(len(host)))
		req = append(req, host...)
	}
	var p [2]byte
	binary.BigEndian.PutUint16(p[:], port)
	return append(req, p[:]...)
}

func drainSOCKS5BindAddr(conn net.Conn, atyp byte) error {
	var discardLen int
	switch atyp {
	case 0x01:
		discardLen = 4 + 2
	case 0x04:
		discardLen = 16 + 2
	case 0x03:
		var n [1]byte
		if _, err := io.ReadFull(conn, n[:]); err != nil {
			return err
		}
		discardLen = int(n[0]) + 2
	default:
		return errors.New("SOCKS5 返回未知地址类型")
	}
	_, err := io.CopyN(io.Discard, conn, int64(discardLen))
	return err
}

func applyConnDeadline(ctx context.Context, conn net.Conn, fallback time.Duration) {
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(fallback))
	}
}

/* ───────── 远程 TLS / Plain WebSocket 握手（复用 cdp.go wsConn） ───────── */

func dialColabWS(ctx context.Context, proxyRaw, rawURL string, headers map[string]string) (*wsConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "wss" && u.Scheme != "ws" {
		return nil, fmt.Errorf("不支持的 WebSocket 协议：%s", u.Scheme)
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "wss" {
			port = "443"
		} else {
			port = "80"
		}
	}
	targetAddr := net.JoinHostPort(u.Hostname(), port)
	conn, err := dialColabTCP(ctx, proxyRaw, targetAddr)
	if err != nil {
		return nil, err
	}
	if u.Scheme == "wss" {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			conn.Close()
			return nil, fmt.Errorf("Colab WebSocket TLS 握手失败：%w", err)
		}
		conn = tlsConn
	}
	return upgradeRemoteWS(ctx, conn, u, headers)
}

func upgradeRemoteWS(ctx context.Context, conn net.Conn, u *url.URL, headers map[string]string) (*wsConn, error) {
	applyConnDeadline(ctx, conn, colabWSHandshakeTimeout)
	var keyBytes [16]byte
	if _, err := rand.Read(keyBytes[:]); err != nil {
		conn.Close()
		return nil, err
	}
	secKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	var reqBuf strings.Builder
	reqBuf.WriteString(fmt.Sprintf(
		"GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n",
		u.RequestURI(), u.Host, secKey,
	))
	for k, v := range headers {
		reqBuf.WriteString(k + ": " + v + "\r\n")
	}
	reqBuf.WriteString("\r\n")
	if _, err := io.WriteString(conn, reqBuf.String()); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReaderSize(conn, 64<<10)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		conn.Close()
		return nil, err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		conn.Close()
		return nil, fmt.Errorf("Colab 内核 WebSocket 握手被拒绝：%s", resp.Status)
	}
	sum := sha1.Sum([]byte(secKey + wsGUID))
	if resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(sum[:]) {
		conn.Close()
		return nil, errors.New("Colab 内核 WebSocket 握手校验失败")
	}
	_ = conn.SetDeadline(time.Time{})
	return &wsConn{conn: conn, br: br}, nil
}

/* ───────── Jupyter Kernel REST 生命周期 ───────── */

type jupyterKernelInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func doJupyterKernelReq(ctx context.Context, g *googleClient, method, fullURL, proxyToken string, body []byte) ([]byte, int, error) {
	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, rdr)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set(colabProxyTokenHeader, proxyToken)
	req.Header.Set(colabClientAgentHeader, colabClientAgentValue)
	req.Header.Set("Accept", "application/json")
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, colabMaxRespBytes))
	return raw, resp.StatusCode, err
}

func ensureColabJupyterKernel(ctx context.Context, g *googleClient, runtimeBaseURL, proxyToken string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(runtimeBaseURL), "/")
	endpoint := base + "/api/kernels"
	var lastErr error
	for attempt := 0; attempt < colabKernelBootRetries; attempt++ {
		if id, err := getOrCreateKernelOnce(ctx, g, endpoint, proxyToken); err == nil {
			return id, nil
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(colabKernelBootRetryWait):
		}
	}
	return "", fmt.Errorf("启动 Colab Python3 内核失败：%w", lastErr)
}

func getOrCreateKernelOnce(ctx context.Context, g *googleClient, endpoint, proxyToken string) (string, error) {
	raw, status, err := doJupyterKernelReq(ctx, g, http.MethodGet, endpoint, proxyToken, nil)
	if err == nil && status/100 == 2 {
		var list []jupyterKernelInfo
		if json.Unmarshal(raw, &list) == nil {
			for _, k := range list {
				if strings.TrimSpace(k.ID) != "" {
					return k.ID, nil
				}
			}
		}
	}
	body, _ := json.Marshal(map[string]string{"name": colabKernelNamePython3})
	raw2, status2, err := doJupyterKernelReq(ctx, g, http.MethodPost, endpoint, proxyToken, body)
	if err != nil {
		return "", err
	}
	if status2/100 != 2 {
		return "", fmt.Errorf("HTTP %d：%s", status2, strings.TrimSpace(string(raw2)))
	}
	var created jupyterKernelInfo
	if err := json.Unmarshal(raw2, &created); err != nil || strings.TrimSpace(created.ID) == "" {
		return "", errors.New("创建内核响应缺少 kernel id")
	}
	return created.ID, nil
}

func deleteColabJupyterKernel(ctx context.Context, g *googleClient, runtimeBaseURL, proxyToken, kernelID string) {
	if strings.TrimSpace(runtimeBaseURL) == "" || strings.TrimSpace(kernelID) == "" {
		return
	}
	target := strings.TrimRight(runtimeBaseURL, "/") + "/api/kernels/" + url.PathEscape(kernelID)
	_, _, _ = doJupyterKernelReq(ctx, g, http.MethodDelete, target, proxyToken, nil)
}

func interruptColabJupyterKernel(ctx context.Context, g *googleClient, runtimeBaseURL, proxyToken, kernelID string) error {
	if strings.TrimSpace(runtimeBaseURL) == "" || strings.TrimSpace(kernelID) == "" {
		return errors.New("当前没有运行中的 Colab 内核")
	}
	target := strings.TrimRight(runtimeBaseURL, "/") + "/api/kernels/" + url.PathEscape(kernelID) + "/interrupt"
	raw, status, err := doJupyterKernelReq(ctx, g, http.MethodPost, target, proxyToken, []byte(colabEmptyJSON))
	if err != nil {
		return err
	}
	if status/100 != 2 {
		return fmt.Errorf("中断内核返回 HTTP %d：%s", status, strings.TrimSpace(string(raw)))
	}
	return nil
}

/* ───────── Jupyter v5.3 WebSocket 执行与流式日志 ───────── */

type jupyterHeader struct {
	MsgID   string `json:"msg_id"`
	MsgType string `json:"msg_type"`
}

type jupyterEnvelope struct {
	Channel      string          `json:"channel"`
	Header       jupyterHeader   `json:"header"`
	ParentHeader jupyterHeader   `json:"parent_header"`
	Content      json.RawMessage `json:"content"`
}

// decodeJupyterFrame 兼容 Jupyter 文本 JSON 帧与官方二进制 v5 帧（8 字节偏移计数 + 4 个 JSON 块偏移）。
func decodeJupyterFrame(raw []byte) (jupyterEnvelope, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return jupyterEnvelope{}, errors.New("空 Jupyter 消息")
	}
	if trimmed[0] == '{' {
		var env jupyterEnvelope
		if err := json.Unmarshal(trimmed, &env); err != nil {
			return jupyterEnvelope{}, err
		}
		return env, nil
	}
	return decodeJupyterBinaryFrame(raw)
}

func decodeJupyterBinaryFrame(raw []byte) (jupyterEnvelope, error) {
	if len(raw) < 8 {
		return jupyterEnvelope{}, errors.New("Jupyter 二进制帧过短")
	}
	n := int(binary.BigEndian.Uint64(raw[0:8]))
	if n < 4 || len(raw) < (n+1)*8 {
		return jupyterEnvelope{}, errors.New("Jupyter 二进制帧偏移表无效")
	}
	offsets := make([]int, n+1)
	for i := 0; i < n; i++ {
		offsets[i] = int(binary.BigEndian.Uint64(raw[(i+1)*8 : (i+2)*8]))
	}
	offsets[n] = len(raw)
	if offsets[0] < (n+1)*8 || offsets[4] > len(raw) {
		return jupyterEnvelope{}, errors.New("Jupyter 二进制帧边界越界")
	}
	// v5 二进制布局：[channel? 或 header, parent_header, metadata, content, ...buffers]
	// 当第 0 段是通道名字符串（如 "iopub"）且 n >= 5 时顺延 1 位。
	start := 0
	var channel string
	first := bytes.TrimSpace(raw[offsets[0]:offsets[1]])
	if len(first) > 0 && first[0] != '{' && n >= 5 {
		channel = string(first)
		start = 1
	}
	var env jupyterEnvelope
	env.Channel = channel
	if err := json.Unmarshal(raw[offsets[start]:offsets[start+1]], &env.Header); err != nil {
		return jupyterEnvelope{}, err
	}
	_ = json.Unmarshal(raw[offsets[start+1]:offsets[start+2]], &env.ParentHeader)
	env.Content = append([]byte(nil), raw[offsets[start+3]:offsets[start+4]]...)
	return env, nil
}

func buildJupyterWSURL(runtimeBaseURL, kernelID, sessionID, proxyToken string) (string, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(runtimeBaseURL), "/"))
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/kernels/" + url.PathEscape(kernelID) + "/channels"
	q := url.Values{
		"session_id":                {sessionID},
		"colab-runtime-proxy-token": {proxyToken},
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

type jupyterOutputCallbacks struct {
	onLine  func(string)
	onImage func(string)
}

func executeColabJupyterCode(
	ctx context.Context,
	proxyRaw, runtimeBaseURL, proxyToken, kernelID, code string,
	onLine func(string),
) error {
	return executeColabJupyterRich(ctx, proxyRaw, runtimeBaseURL, proxyToken, kernelID, code, jupyterOutputCallbacks{
		onLine: onLine,
	})
}

func executeColabJupyterRich(
	ctx context.Context,
	proxyRaw, runtimeBaseURL, proxyToken, kernelID, code string,
	cb jupyterOutputCallbacks,
) error {
	sessID, err := newRandomUUIDv4()
	if err != nil {
		return err
	}
	msgID, err := newRandomUUIDv4()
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
		return err
	}
	defer ws.Close()
	stopCancel := context.AfterFunc(ctx, func() { _ = ws.Close() })
	defer stopCancel()

	stopPing := startColabWSPinger(ctx, ws)
	defer stopPing()

	reqBytes, err := marshalJupyterExecuteReq(msgID, sessID, code)
	if err != nil {
		return err
	}
	if err := ws.writeFrame(0x1, reqBytes); err != nil {
		return fmt.Errorf("%w：%v", errColabKernelDisconnected, err)
	}
	return readJupyterExecutionLoop(ctx, ws, msgID, cb)
}

func startColabWSPinger(ctx context.Context, ws *wsConn) func() {
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		ticker := time.NewTicker(colabWSPingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := ws.writeFrame(0x9, nil); err != nil {
					return
				}
			}
		}
	}()
	return func() {
		close(done)
		<-exited
	}
}

func marshalJupyterExecuteReq(msgID, sessID, code string) ([]byte, error) {
	payload := map[string]any{
		"channel": "shell",
		"header": map[string]any{
			"msg_id":   msgID,
			"username": "colab",
			"session":  sessID,
			"date":     time.Now().UTC().Format(time.RFC3339Nano),
			"msg_type": "execute_request",
			"version":  colabJupyterProtocolVer,
		},
		"parent_header": map[string]any{},
		"metadata":      map[string]any{},
		"content": map[string]any{
			"code":             code,
			"silent":           false,
			"store_history":    true,
			"user_expressions": map[string]any{},
			"allow_stdin":      false,
			"stop_on_error":    true,
		},
		"buffers": []any{},
	}
	return json.Marshal(payload)
}

func readJupyterExecutionLoop(ctx context.Context, ws *wsConn, msgID string, cb jupyterOutputCallbacks) error {
	var (
		gotReply bool
		gotIdle  bool
		execErr  error
	)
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
		if env.Header.MsgType == "status" && isKernelState(env.Content, "dead") {
			return errColabKernelDisconnected
		}
		if env.ParentHeader.MsgID != msgID {
			continue
		}
		switch env.Header.MsgType {
		case "stream":
			emitJupyterStream(env.Content, cb.onLine)
		case "execute_result", "display_data":
			emitJupyterRichResult(env.Content, cb)
		case "error":
			execErr = emitJupyterError(env.Content, cb.onLine)
		case "execute_reply":
			gotReply = true
			if replyErr := parseJupyterReplyError(env.Content); replyErr != nil && execErr == nil {
				execErr = replyErr
			}
		case "status":
			if isKernelState(env.Content, "idle") {
				gotIdle = true
			}
		}
		if gotIdle && gotReply {
			return execErr
		}
	}
}

func isKernelState(content json.RawMessage, want string) bool {
	var st struct {
		ExecutionState string `json:"execution_state"`
	}
	return json.Unmarshal(content, &st) == nil && st.ExecutionState == want
}

func emitJupyterLines(text string, onLine func(string)) {
	if onLine == nil || text == "" {
		return
	}
	cleaned := ansiEscapeRe.ReplaceAllString(strings.ReplaceAll(text, "\r\n", "\n"), "")
	for _, line := range strings.Split(strings.TrimRight(cleaned, "\n"), "\n") {
		onLine(line)
	}
}

func emitJupyterStream(content json.RawMessage, onLine func(string)) {
	var st struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &st) == nil {
		emitJupyterLines(st.Text, onLine)
	}
}

func emitJupyterRichResult(content json.RawMessage, cb jupyterOutputCallbacks) {
	var res struct {
		Data map[string]any `json:"data"`
	}
	if json.Unmarshal(content, &res) != nil || len(res.Data) == 0 {
		return
	}
	if plain, ok := res.Data["text/plain"].(string); ok && strings.TrimSpace(plain) != "" {
		emitJupyterLines(plain, cb.onLine)
	}
	if cb.onImage == nil {
		return
	}
	if rawPNG, ok := res.Data["image/png"].(string); ok {
		clean := strings.Map(func(r rune) rune {
			if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
				return -1
			}
			return r
		}, rawPNG)
		if clean != "" && len(clean) <= maxColabImageBase64Len {
			cb.onImage("data:image/png;base64," + clean)
		}
	}
}

func emitJupyterError(content json.RawMessage, onLine func(string)) error {
	var e struct {
		EName     string   `json:"ename"`
		EValue    string   `json:"evalue"`
		Traceback []string `json:"traceback"`
	}
	if json.Unmarshal(content, &e) != nil {
		return errors.New("脚本执行出错")
	}
	for _, tb := range e.Traceback {
		emitJupyterLines(tb, onLine)
	}
	msg := strings.TrimSpace(e.EName + ": " + e.EValue)
	if msg == ":" || msg == "" {
		return errors.New("脚本执行出错")
	}
	return errors.New(msg)
}

func parseJupyterReplyError(content json.RawMessage) error {
	var rep struct {
		Status string `json:"status"`
		EName  string `json:"ename"`
		EValue string `json:"evalue"`
	}
	if json.Unmarshal(content, &rep) == nil && rep.Status == "error" {
		msg := strings.TrimSpace(rep.EName + ": " + rep.EValue)
		if msg == ":" || msg == "" {
			return errors.New("内核执行失败")
		}
		return errors.New(msg)
	}
	return nil
}
