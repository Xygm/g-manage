package main

// 代理节点一键测速与出口地区体检：
// 复用了 store.go / google.go / api.go 中的 parseProxy / normalizeProxy / proxyFor，
// 使用独立无复用连接并发探测 Google 204 延迟与 Cloudflare Trace 出口地区/脱敏 IP，
// 并与账号锁区（AccountPerks.AccountRegion）自动比对提示错区风险。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	defaultProbeGoogleURL  = "https://www.gstatic.com/generate_204"
	defaultProbeTraceURL   = "https://www.cloudflare.com/cdn-cgi/trace"
	proxyProbeTotalTimeout = 6 * time.Second
	proxyProbeTraceTimeout = 2500 * time.Millisecond
	proxyProbeBodyLimit    = 16 << 10
	probeMinLatencyMS      = int64(1)
	cloudflareUnknownLoc   = "XX"
)

var (
	probeGoogleURL = defaultProbeGoogleURL
	probeTraceURL  = defaultProbeTraceURL
	probeTraceWait = proxyProbeTraceTimeout

	reProxyUserInfo = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^\s/"'<>]+@`)
)

type proxyProbeRequest struct {
	Proxy     string `json:"proxy"`
	AccountID int64  `json:"account_id"`
}

type proxyProbeResult struct {
	OK             bool   `json:"ok"`
	Proxy          string `json:"proxy"`
	LatencyMS      int64  `json:"latency_ms"`
	ExitRegion     string `json:"exit_region,omitempty"`
	ExitIP         string `json:"exit_ip,omitempty"`
	AccountRegion  string `json:"account_region,omitempty"`
	RegionMismatch bool   `json:"region_mismatch,omitempty"`
	Error          string `json:"error,omitempty"`
}

type probeStatusError struct {
	statusCode int
}

func (e *probeStatusError) Error() string {
	return fmt.Sprintf("HTTP %d", e.statusCode)
}

type traceProbeOutcome struct {
	region string
	ip     string
	err    error
}

// probeProxy 测速指定代理（或账号/默认代理），并发探测出口地区与脱敏 IP，并比对账号锁区。
func (a *App) probeProxy(w http.ResponseWriter, r *http.Request) {
	var req proxyProbeRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := readJSON(w, r, &req); err != nil {
			writeErr(w, err)
			return
		}
	}
	if req.AccountID < 0 {
		writeErr(w, errors.New("账号 ID 无效"))
		return
	}
	proxyURL, maskedProxy, accountRegion, err := a.resolveProbeTarget(req)
	if err != nil {
		log.Printf("代理测速参数校验失败 account_id=%d proxy=%s err=%s",
			req.AccountID, redactProxyURL(req.Proxy), redactSecretsInText(err.Error()))
		writeErr(w, err)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), proxyProbeTotalTimeout)
	defer cancel()
	res := runProxyProbe(ctx, req.AccountID, proxyURL, maskedProxy, accountRegion)
	writeJSON(w, http.StatusOK, res)
}

func (a *App) resolveProbeTarget(req proxyProbeRequest) (proxyURL *url.URL, maskedProxy, accountRegion string, err error) {
	st, err := a.store.GetSettings()
	if err != nil {
		return nil, "", "", err
	}
	var acc Account
	if req.AccountID > 0 {
		acc, err = a.store.GetAccount(req.AccountID)
		if err != nil {
			return nil, "", "", err
		}
		accountRegion = extractAccountRegion(acc)
	}

	var effectiveProxy string
	switch {
	case strings.TrimSpace(req.Proxy) != "":
		effectiveProxy, err = normalizeProxy(req.Proxy)
		if err != nil {
			return nil, "", "", err
		}
	case req.AccountID > 0:
		effectiveProxy = proxyFor(acc, st)
	default:
		effectiveProxy = st.DefaultProxy
	}
	if effectiveProxy == "" {
		return nil, "", accountRegion, nil
	}
	proxyURL, err = parseProxy(effectiveProxy)
	if err != nil {
		return nil, "", "", err
	}
	return proxyURL, redactProxyURL(proxyURL.String()), accountRegion, nil
}

func runProxyProbe(
	ctx context.Context,
	accountID int64,
	proxyURL *url.URL,
	maskedProxy, accountRegion string,
) proxyProbeResult {
	client, cleanup := newProbeHTTPClient(proxyURL)
	defer cleanup()

	traceCtx, traceCancel := context.WithTimeout(ctx, probeTraceWait)
	defer traceCancel()

	traceCh := make(chan traceProbeOutcome, 1)
	go func() {
		region, ip, err := probeCloudflareTrace(traceCtx, client, probeTraceURL)
		traceCh <- traceProbeOutcome{region: region, ip: ip, err: err}
	}()

	latencyMS, mainErr := probeGoogleConnectivity(ctx, client, probeGoogleURL)
	res := proxyProbeResult{
		Proxy:         maskedProxy,
		LatencyMS:     latencyMS,
		AccountRegion: accountRegion,
	}
	if mainErr != nil {
		traceCancel()
		<-traceCh
		res.Error = formatProbeError(mainErr)
		log.Printf("代理连通测速失败 account_id=%d proxy=%s latency_ms=%d err=%s",
			accountID, maskedProxy, latencyMS, redactSecretsInText(mainErr.Error()))
		return res
	}

	res.OK = true
	tr := <-traceCh
	if tr.err != nil {
		log.Printf("代理出口地区探测降级跳过 account_id=%d proxy=%s err=%s",
			accountID, maskedProxy, redactSecretsInText(tr.err.Error()))
		return res
	}
	res.ExitRegion = tr.region
	res.ExitIP = maskExitIP(tr.ip)
	if res.ExitRegion != "" && res.AccountRegion != "" && !strings.EqualFold(res.ExitRegion, res.AccountRegion) {
		res.RegionMismatch = true
	}
	return res
}

func newProbeHTTPClient(proxyURL *url.URL) (*http.Client, func()) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	if proxyURL != nil {
		tr.Proxy = http.ProxyURL(proxyURL)
	}
	client := &http.Client{
		Timeout:   proxyProbeTotalTimeout,
		Transport: tr,
	}
	return client, tr.CloseIdleConnections
}

func probeGoogleConnectivity(ctx context.Context, client *http.Client, targetURL string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return 0, err
	}
	start := time.Now()
	resp, err := client.Do(req)
	elapsed := time.Since(start)
	latencyMS := elapsed.Milliseconds()
	if err != nil {
		return latencyMS, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, proxyProbeBodyLimit))
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return latencyMS, &probeStatusError{statusCode: resp.StatusCode}
	}
	if latencyMS == 0 && elapsed > 0 {
		latencyMS = probeMinLatencyMS
	}
	return latencyMS, nil
}

func probeCloudflareTrace(ctx context.Context, client *http.Client, targetURL string) (region, ip string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return "", "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", &probeStatusError{statusCode: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, proxyProbeBodyLimit))
	if err != nil {
		return "", "", err
	}
	region, ip = parseCloudflareTrace(string(raw))
	return region, ip, nil
}

func parseCloudflareTrace(body string) (region, ip string) {
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	for _, line := range strings.Split(normalized, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		val := strings.TrimSpace(v)
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "loc":
			code := strings.ToUpper(val)
			if code != "" && code != cloudflareUnknownLoc {
				region = code
			}
		case "ip":
			ip = val
		}
	}
	return region, ip
}

func extractAccountRegion(acc Account) string {
	if strings.TrimSpace(acc.PerksJSON) == "" {
		return ""
	}
	var perks AccountPerks
	if err := json.Unmarshal([]byte(acc.PerksJSON), &perks); err != nil {
		log.Printf("解析账号会员权益地区失败 account_id=%d email=%s err=%v",
			acc.ID, maskEmailForLog(acc.Email), err)
		return ""
	}
	return strings.ToUpper(strings.TrimSpace(perks.AccountRegion))
}

// maskExitIP 对出口 IP 脱敏：IPv4 格式化为 38.*.*.12，IPv6 仅保留首尾两段。
func maskExitIP(raw string) string {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	if addr.Is4() {
		b := addr.As4()
		return fmt.Sprintf("%d.*.*.%d", b[0], b[3])
	}
	b := addr.As16()
	first := uint16(b[0])<<8 | uint16(b[1])
	last := uint16(b[14])<<8 | uint16(b[15])
	return fmt.Sprintf("%x:*:*:%x", first, last)
}

// redactProxyURL 移除代理地址中的 user:pass@ 凭据，确保日志与接口响应绝不泄露代理账密。
func redactProxyURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	hasScheme := strings.Contains(trimmed, "://")
	candidate := trimmed
	if !hasScheme {
		candidate = "http://" + trimmed
	}
	if u, err := url.Parse(candidate); err == nil && u.Host != "" {
		u.User = nil
		u.RawQuery = ""
		u.Fragment = ""
		if !hasScheme {
			return u.Host
		}
		return u.String()
	}
	cleaned := redactSecretsInText(trimmed)
	if !hasScheme {
		if idx := strings.LastIndexByte(cleaned, '@'); idx >= 0 {
			return cleaned[idx+1:]
		}
	}
	return cleaned
}

func redactSecretsInText(s string) string {
	return reProxyUserInfo.ReplaceAllString(s, "$1")
}

func formatProbeError(err error) string {
	var stErr *probeStatusError
	if errors.As(err, &stErr) {
		switch stErr.statusCode {
		case http.StatusProxyAuthRequired:
			return "代理需要身份认证（HTTP 407），请改用无密码本地端口"
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return fmt.Sprintf("代理节点或上游异常（HTTP %d）", stErr.statusCode)
		default:
			return fmt.Sprintf("连通探测返回异常状态码（HTTP %d）", stErr.statusCode)
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "连接超时（超过 6 秒），请检查代理节点是否可用"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "连接超时，请检查代理节点延迟或网络连通性"
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "connection refused") || strings.Contains(low, "actively refused"):
		return "代理端口拒绝连接，请确认本地代理软件已启动且端口正确"
	case strings.Contains(low, "no such host"):
		return "域名解析失败，请检查代理节点或本机 DNS 配置"
	case strings.Contains(low, "tls") || strings.Contains(low, "x509"):
		return "TLS 握手失败，当前代理可能存在证书拦截或协议不匹配"
	case strings.Contains(low, "socks"):
		return "SOCKS5 代理握手失败，请检查代理协议与端口"
	default:
		return "无法连接 Google：" + redactSecretsInText(err.Error())
	}
}
