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
	colabKernelReadyTimeout  = 25 * time.Second
	colabJupyterProtocolVer  = "5.3"
	colabKernelNamePython3   = "python3"
	colabDefaultBinMinBufs   = 2
	colabV1BinMinParts       = 4
)

var (
	errColabKernelDisconnected = errors.New("Colab 云端内核连接已断开")
	ansiEscapeRe               = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)
	colabKernelReadyProbeWait  = 1500 * time.Millisecond
	colabKernelIdleDrainWait   = 150 * time.Millisecond
	colabExecCompanionGrace    = 10 * time.Second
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

func resolveEffectiveWSProxy(proxyRaw string, wsURL *url.URL) string {
	if p := strings.TrimSpace(proxyRaw); p != "" {
		return p
	}
	if wsURL == nil {
		return ""
	}
	probe := *wsURL
	switch probe.Scheme {
	case "wss":
		probe.Scheme = "https"
	case "ws":
		probe.Scheme = "http"
	}
	proxyURL, err := http.ProxyFromEnvironment(&http.Request{URL: &probe})
	if err != nil || proxyURL == nil {
		return ""
	}
	return proxyURL.String()
}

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
	effectiveProxy := resolveEffectiveWSProxy(proxyRaw, u)
	conn, err := dialColabTCP(ctx, effectiveProxy, targetAddr)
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
	ID             string `json:"id"`
	Name           string `json:"name"`
	ExecutionState string `json:"execution_state"`
	Connections    int    `json:"connections"`
}

// isReusableIdleKernel 仅复用无外部连接占用且处于空闲态的存量内核；
// 若内核正处于 busy 或已被浏览器 Notebook 会话占用（connections > 0），一律新建独立内核，避免排死在网页阻塞格后或互相串扰。
func isReusableIdleKernel(k jupyterKernelInfo) bool {
	if strings.TrimSpace(k.ID) == "" || k.Connections > 0 {
		return false
	}
	state := strings.ToLower(strings.TrimSpace(k.ExecutionState))
	return state == "" || state == "idle"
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
				if isReusableIdleKernel(k) {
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
	MsgID    string `json:"msg_id"`
	Username string `json:"username,omitempty"`
	Session  string `json:"session,omitempty"`
	Date     string `json:"date,omitempty"`
	MsgType  string `json:"msg_type"`
	Version  string `json:"version,omitempty"`
}

type jupyterEnvelope struct {
	Channel      string          `json:"channel"`
	Header       jupyterHeader   `json:"header"`
	ParentHeader jupyterHeader   `json:"parent_header"`
	Metadata     json.RawMessage `json:"metadata"`
	Content      json.RawMessage `json:"content"`
}

// decodeJupyterFrame 兼容 Jupyter 文本 JSON 帧与官方二进制帧（默认 4 字节大端 / v1 8 字节小端 / 8 字节大端）。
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
	if env, err := decodeJupyterDefaultBinaryFrame(raw); err == nil {
		return env, nil
	}
	if env, err := decodeJupyterOffsetBinaryFrame(raw, binary.LittleEndian); err == nil {
		return env, nil
	}
	return decodeJupyterOffsetBinaryFrame(raw, binary.BigEndian)
}

// decodeJupyterDefaultBinaryFrame 按 jupyter-server 默认子协议解析：4 字节大端 nbufs + nbufs 个 4 字节偏移，第 0 段为完整 JSON。
func decodeJupyterDefaultBinaryFrame(raw []byte) (jupyterEnvelope, error) {
	if len(raw) < 12 {
		return jupyterEnvelope{}, errors.New("默认二进制帧过短")
	}
	nbufs := int(binary.BigEndian.Uint32(raw[0:4]))
	if nbufs < colabDefaultBinMinBufs || len(raw) < (nbufs+1)*4 {
		return jupyterEnvelope{}, errors.New("默认二进制帧偏移表无效")
	}
	start := int(binary.BigEndian.Uint32(raw[4:8]))
	stop := int(binary.BigEndian.Uint32(raw[8:12]))
	if start < (nbufs+1)*4 || stop <= start || stop > len(raw) {
		return jupyterEnvelope{}, errors.New("默认二进制帧边界越界")
	}
	var env jupyterEnvelope
	if err := json.Unmarshal(bytes.TrimSpace(raw[start:stop]), &env); err != nil {
		return jupyterEnvelope{}, err
	}
	if env.Header.MsgType == "" {
		return jupyterEnvelope{}, errors.New("默认二进制帧缺少 msg_type")
	}
	return env, nil
}

func decodeJupyterOffsetBinaryFrame(raw []byte, order binary.ByteOrder) (jupyterEnvelope, error) {
	if len(raw) < 8 {
		return jupyterEnvelope{}, errors.New("Jupyter 二进制帧过短")
	}
	n := int(order.Uint64(raw[0:8]))
	if n < colabV1BinMinParts || n > 64 || len(raw) < (n+1)*8 {
		return jupyterEnvelope{}, errors.New("Jupyter 二进制帧偏移表无效")
	}
	offsets := make([]int, n+1)
	for i := 0; i < n; i++ {
		offsets[i] = int(order.Uint64(raw[(i+1)*8 : (i+2)*8]))
		if offsets[i] < 0 || offsets[i] > len(raw) {
			return jupyterEnvelope{}, errors.New("Jupyter 二进制帧偏移越界")
		}
	}
	offsets[n] = len(raw)
	if offsets[0] < (n+1)*8 {
		return jupyterEnvelope{}, errors.New("Jupyter 二进制帧起始越界")
	}
	// v1/v5 分段布局：[channel?, header, parent_header, metadata, content, ...buffers]
	start := 0
	var channel string
	if offsets[1] > offsets[0] {
		first := bytes.TrimSpace(raw[offsets[0]:offsets[1]])
		if len(first) > 0 && first[0] != '{' && n >= 5 {
			channel = string(first)
			start = 1
		}
	}
	if start+4 > n || offsets[start] >= offsets[start+1] || offsets[start+3] > offsets[start+4] {
		return jupyterEnvelope{}, errors.New("Jupyter 二进制帧分段越界")
	}
	var env jupyterEnvelope
	env.Channel = channel
	if err := json.Unmarshal(raw[offsets[start]:offsets[start+1]], &env.Header); err != nil {
		return jupyterEnvelope{}, err
	}
	_ = json.Unmarshal(raw[offsets[start+1]:offsets[start+2]], &env.ParentHeader)
	if offsets[start+2] <= offsets[start+3] {
		env.Metadata = append([]byte(nil), raw[offsets[start+2]:offsets[start+3]]...)
	}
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
	allowStdin     bool
	onLine         func(string)
	onImage        func(string)
	onColabRequest func(context.Context, jupyterEnvelope) error
	onInputRequest func(ctx context.Context, prompt string, password bool) (string, error)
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

	if err := waitForJupyterKernelReady(ctx, ws, sessID); err != nil {
		return err
	}
	allowStdin := cb.allowStdin || cb.onColabRequest != nil || cb.onInputRequest != nil
	reqBytes, err := marshalJupyterExecuteReq(msgID, sessID, code, allowStdin)
	if err != nil {
		return err
	}
	if err := ws.writeFrame(0x1, reqBytes); err != nil {
		return fmt.Errorf("%w：%v", errColabKernelDisconnected, err)
	}
	return readJupyterExecutionLoop(ctx, ws, sessID, msgID, cb)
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

func marshalJupyterMsg(channel, msgType, msgID, sessID string, parent any, content map[string]any) ([]byte, error) {
	if parent == nil {
		parent = map[string]any{}
	}
	if content == nil {
		content = map[string]any{}
	}
	payload := map[string]any{
		"channel":  channel,
		"msg_id":   msgID,
		"msg_type": msgType,
		"header": map[string]any{
			"msg_id":   msgID,
			"username": "colab",
			"session":  sessID,
			"date":     time.Now().UTC().Format(time.RFC3339Nano),
			"msg_type": msgType,
			"version":  colabJupyterProtocolVer,
		},
		"parent_header": parent,
		"metadata":      map[string]any{},
		"content":       content,
	}
	return json.Marshal(payload)
}

func marshalJupyterExecuteReq(msgID, sessID, code string, allowStdin bool) ([]byte, error) {
	return marshalJupyterMsg("shell", "execute_request", msgID, sessID, map[string]any{}, map[string]any{
		"code":             code,
		"silent":           false,
		"store_history":    true,
		"user_expressions": map[string]any{},
		"allow_stdin":      allowStdin,
		"stop_on_error":    true,
	})
}

func marshalJupyterKernelInfoReq(msgID, sessID string) ([]byte, error) {
	return marshalJupyterMsg("shell", "kernel_info_request", msgID, sessID, map[string]any{}, map[string]any{})
}

func marshalJupyterColabReply(sessID string, parent jupyterHeader, colabMsgID any) ([]byte, error) {
	replyID, err := newRandomUUIDv4()
	if err != nil {
		return nil, err
	}
	return marshalJupyterMsg("stdin", "input_reply", replyID, sessID, parent, map[string]any{
		"value": map[string]any{
			"type":         "colab_reply",
			"colab_msg_id": colabMsgID,
		},
	})
}

func marshalJupyterStdinReply(sessID string, parent jupyterHeader, value string) ([]byte, error) {
	replyID, err := newRandomUUIDv4()
	if err != nil {
		return nil, err
	}
	return marshalJupyterMsg("stdin", "input_reply", replyID, sessID, parent, map[string]any{
		"value": value,
	})
}

func isNetTimeoutErr(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func isKernelGoneState(content json.RawMessage) bool {
	return isKernelState(content, "dead") || isKernelState(content, "restarting")
}

// waitForJupyterKernelReady 对齐官方 jupyter-kernel-client wait_for_ready：
// 冷启动 POST /api/kernels 后先通过 kernel_info_request 确认 Tornado ZMQChannelsHandler.nudge() 已完成订阅，
// 避免首条 execute_request 在订阅前发出而永久丢失回复。
func waitForJupyterKernelReady(ctx context.Context, ws *wsConn, sessID string) error {
	deadline := time.Now().Add(colabKernelReadyTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	defer func() { _ = ws.conn.SetReadDeadline(time.Time{}) }()

	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		probeID, err := newRandomUUIDv4()
		if err != nil {
			return err
		}
		reqBytes, err := marshalJupyterKernelInfoReq(probeID, sessID)
		if err != nil {
			return err
		}
		if err := ws.writeFrame(0x1, reqBytes); err != nil {
			return fmt.Errorf("%w：%v", errColabKernelDisconnected, err)
		}
		probeDeadline := time.Now().Add(colabKernelReadyProbeWait)
		if deadline.Before(probeDeadline) {
			probeDeadline = deadline
		}
		_ = ws.conn.SetReadDeadline(probeDeadline)
		ready, err := readKernelInfoProbeReply(ctx, ws, probeID)
		if err != nil {
			return err
		}
		if ready {
			drainKernelProbeIdle(ws, probeID)
			return nil
		}
	}
	return fmt.Errorf("%w（内核启动就绪握手超时）", errColabKernelDisconnected)
}

func readKernelInfoProbeReply(ctx context.Context, ws *wsConn, probeID string) (bool, error) {
	for {
		raw, err := ws.readMessage()
		if err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			if isNetTimeoutErr(err) {
				return false, nil
			}
			return false, fmt.Errorf("%w：%v", errColabKernelDisconnected, err)
		}
		env, err := decodeJupyterFrame(raw)
		if err != nil {
			continue
		}
		if env.Header.MsgType == "status" && isKernelGoneState(env.Content) {
			return false, errColabKernelDisconnected
		}
		if env.Header.MsgType == "kernel_info_reply" && env.ParentHeader.MsgID == probeID {
			return true, nil
		}
	}
}

func drainKernelProbeIdle(ws *wsConn, probeID string) {
	_ = ws.conn.SetReadDeadline(time.Now().Add(colabKernelIdleDrainWait))
	for {
		raw, err := ws.readMessage()
		if err != nil {
			return
		}
		env, err := decodeJupyterFrame(raw)
		if err != nil {
			continue
		}
		if env.ParentHeader.MsgID == probeID && env.Header.MsgType == "status" && isKernelState(env.Content, "idle") {
			return
		}
	}
}

func handleColabKernelRequest(
	ctx context.Context,
	ws *wsConn,
	sessID string,
	env jupyterEnvelope,
	handler func(context.Context, jupyterEnvelope) error,
) {
	if handler != nil {
		_ = handler(ctx, env)
	}
	var meta map[string]any
	_ = json.Unmarshal(env.Metadata, &meta)
	replyBytes, err := marshalJupyterColabReply(sessID, env.Header, meta["colab_msg_id"])
	if err == nil {
		_ = ws.writeFrame(0x1, replyBytes)
	}
}

func handleJupyterInputRequest(
	ctx context.Context,
	ws *wsConn,
	sessID string,
	env jupyterEnvelope,
	handler func(context.Context, string, bool) (string, error),
) error {
	var req struct {
		Prompt   string `json:"prompt"`
		Password bool   `json:"password"`
	}
	_ = json.Unmarshal(env.Content, &req)
	val, err := handler(ctx, req.Prompt, req.Password)
	if err != nil {
		return err
	}
	replyBytes, err := marshalJupyterStdinReply(sessID, env.Header, val)
	if err != nil {
		return err
	}
	if err := ws.writeFrame(0x1, replyBytes); err != nil {
		return fmt.Errorf("%w：%v", errColabKernelDisconnected, err)
	}
	return nil
}

func readJupyterExecutionLoop(ctx context.Context, ws *wsConn, sessID, msgID string, cb jupyterOutputCallbacks) error {
	var (
		gotReply bool
		gotIdle  bool
		graceSet bool
		execErr  error
	)
	defer func() { _ = ws.conn.SetReadDeadline(time.Time{}) }()
	for {
		raw, err := ws.readMessage()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if graceSet && (gotIdle || gotReply) && isNetTimeoutErr(err) {
				return execErr
			}
			return fmt.Errorf("%w：%v", errColabKernelDisconnected, err)
		}
		env, err := decodeJupyterFrame(raw)
		if err != nil {
			continue
		}
		if env.Header.MsgType == "status" && isKernelGoneState(env.Content) {
			return errColabKernelDisconnected
		}
		if env.Header.MsgType == "colab_request" && cb.onColabRequest != nil {
			handleColabKernelRequest(ctx, ws, sessID, env, cb.onColabRequest)
			continue
		}
		if env.ParentHeader.MsgID != msgID {
			continue
		}
		if env.Header.MsgType == "input_request" && cb.onInputRequest != nil {
			if err := handleJupyterInputRequest(ctx, ws, sessID, env, cb.onInputRequest); err != nil {
				return err
			}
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
		if (gotIdle || gotReply) && !graceSet {
			graceSet = true
			_ = ws.conn.SetReadDeadline(time.Now().Add(colabExecCompanionGrace))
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
