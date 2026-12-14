package main

// Google Colab 官方 Tunnel 协议客户端（对齐 googlecolab/google-colab-cli 与 googlecolab/colab-vscode）：
// - 使用官方桌面端 OAuth 客户端换取含 colaboratory / drive.file 的凭证，所有 HTTP 请求统一走账号独立代理；
// - 封装 /tun/m/ccu-info、/tun/m/assign（两步式 GET/POST）、/tun/m/assignments、/tun/m/unassign/{endpoint}；
// - 严格防封：分到降级卡（如求 A100 却给 T4）立即 unassign 释放零扣费；遇到 HTML 人机校验页立即硬停机不绕过。

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	colabOAuthClientID     = "764086051850-6qr4p6gpi6hn506pt8ejuq83di341hur.apps.googleusercontent.com"
	colabOAuthClientSecret = "d-FL95Q19q7MQmFpd7hHD0Ty"

	colabClientAgentHeader = "X-Colab-Client-Agent"
	colabClientAgentValue  = "colab-cli"
	colabXSRFHeader        = "X-Goog-Colab-Token"
	colabProxyTokenHeader  = "X-Colab-Runtime-Proxy-Token"

	colabVariantGPU   = "GPU"
	colabShapeHighMem = "hm"
	colabXSSIPrefix   = ")]}'"
	colabEmptyJSON    = "{}"
	colabMaxRespBytes = 2 << 20
)

var (
	colabOAuthScopes = strings.Join([]string{
		"openid",
		"https://www.googleapis.com/auth/userinfo.email",
		"https://www.googleapis.com/auth/userinfo.profile",
		"https://www.googleapis.com/auth/colaboratory",
		"https://www.googleapis.com/auth/drive.file",
	}, " ")

	// 可在单测中指向本地 httptest.Server 的官方端点地址与分配超时。
	colabBaseURL           = "https://colab.research.google.com"
	colabOAuthTokenURL     = oauthTokenURL
	colabUserInfoURL       = userInfoURL
	colabPABaseURL         = "https://colab.pa.googleapis.com"
	colabAssignHTTPTimeout = 150 * time.Second

	errColabOutOfStock         = errors.New("当前 Colab 目标 GPU 暂时缺货，等待单号温和重试")
	errColabTooManyAssignments = errors.New("该账号已有运行中的其他 Colab 实例（412），请先在网页端或托管台释放后再试")
	errColabConcurrentLimit    = errors.New("该账号已达 Google Colab 单号并发实例上限（412），无法同号同时开第 2 台 GPU；请在左上角切换另一个有 CU 的账号提前抢卡，或先释放旧实例")
	errColabChallengeBlocked   = errors.New("Colab 返回人机验证或登录页，已暂停自动请求；请点「干净打开 Colab」在独立浏览器手动确认")
)

type colabRuntimeProxyInfo struct {
	Token                 string `json:"token"`
	TokenExpiresInSeconds int64  `json:"tokenExpiresInSeconds"`
	URL                   string `json:"url"`
}

type colabAssignment struct {
	Accelerator      string                `json:"accelerator"`
	Endpoint         string                `json:"endpoint"`
	Variant          any                   `json:"variant"`
	MachineShape     any                   `json:"machineShape"`
	RuntimeProxyInfo colabRuntimeProxyInfo `json:"runtimeProxyInfo"`
	Adopted          bool                  `json:"-"`
}

type colabAssignStepResp struct {
	Acc              string                `json:"acc"`
	Accelerator      string                `json:"accelerator"`
	NBH              string                `json:"nbh"`
	Token            string                `json:"token"`
	Endpoint         string                `json:"endpoint"`
	Variant          any                   `json:"variant"`
	MachineShape     any                   `json:"machineShape"`
	RuntimeProxyInfo colabRuntimeProxyInfo `json:"runtimeProxyInfo"`
}

type colabHTTPError struct {
	status int
	body   string
}

func (e *colabHTTPError) Error() string {
	trimmed := strings.TrimSpace(e.body)
	if len(trimmed) > 220 {
		trimmed = trimmed[:220] + "…"
	}
	if trimmed == "" {
		return fmt.Sprintf("Colab 接口返回 HTTP %d", e.status)
	}
	return fmt.Sprintf("Colab 接口返回 HTTP %d：%s", e.status, trimmed)
}

/* ───────── Colab 官方 OAuth2 流程 ───────── */

func colabAuthURL(redirectURI, state, loginHint string) string {
	q := url.Values{
		"client_id":              {colabOAuthClientID},
		"redirect_uri":           {redirectURI},
		"response_type":          {"code"},
		"scope":                  {colabOAuthScopes},
		"access_type":            {"offline"},
		"prompt":                 {"consent"},
		"include_granted_scopes": {"true"},
		"state":                  {state},
		"login_hint":             {loginHint},
	}
	return oauthAuthURL + "?" + q.Encode()
}

func postColabOAuthToken(ctx context.Context, g *googleClient, form url.Values) (tokenResponse, error) {
	var tok tokenResponse
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, colabOAuthTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return tok, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", oauthUserAgent())
	if err := g.do(req, &tok); err != nil {
		return tok, err
	}
	return tok, nil
}

func exchangeColabCode(ctx context.Context, g *googleClient, code, redirectURI string) (tokenResponse, error) {
	return postColabOAuthToken(ctx, g, url.Values{
		"client_id":     {colabOAuthClientID},
		"client_secret": {colabOAuthClientSecret},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"grant_type":    {"authorization_code"},
	})
}

func refreshColabAccessToken(ctx context.Context, g *googleClient, refreshToken string) (string, error) {
	tok, err := postColabOAuthToken(ctx, g, url.Values{
		"client_id":     {colabOAuthClientID},
		"client_secret": {colabOAuthClientSecret},
		"refresh_token": {strings.TrimSpace(refreshToken)},
		"grant_type":    {"refresh_token"},
	})
	if err != nil {
		var ge *googleError
		if errors.As(err, &ge) && (strings.Contains(ge.body, "invalid_grant") || ge.status == http.StatusUnauthorized) {
			return "", ErrTokenRevoked
		}
		return "", err
	}
	if strings.TrimSpace(tok.AccessToken) == "" {
		return "", errors.New("Colab 授权刷新未返回 access_token")
	}
	return tok.AccessToken, nil
}

func fetchColabUserEmail(ctx context.Context, g *googleClient, accessToken string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, colabUserInfoURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	var info struct {
		Email string `json:"email"`
	}
	if err := g.do(req, &info); err != nil {
		return "", err
	}
	return strings.ToLower(strings.TrimSpace(info.Email)), nil
}

/* ───────── 协议辅助：UUID -> 44 字符 nbh、XSSI 剥离与直连 URL ───────── */

func newRandomUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// formatColabNotebookHash 对齐 google-colab-cli uuid_to_web_safe_base64：36 字符 UUID 替换 "-" 为 "_" 后补 8 个 "."（总长 44）。
func formatColabNotebookHash(uuidStr string) string {
	return strings.ReplaceAll(strings.TrimSpace(uuidStr), "-", "_") + "........"
}

func newColabNotebookHash() (string, error) {
	u, err := newRandomUUIDv4()
	if err != nil {
		return "", err
	}
	return formatColabNotebookHash(u), nil
}

// stripColabXSSI 去除 Google 接口前置防劫持字符 )]}'；若返回 HTML 登录/人机校验页则立刻拦截。
func stripColabXSSI(raw []byte) ([]byte, error) {
	s := strings.TrimSpace(strings.TrimPrefix(string(raw), "\uFEFF"))
	if strings.HasPrefix(s, colabXSSIPrefix) {
		s = strings.TrimSpace(strings.TrimPrefix(s, colabXSSIPrefix))
	}
	if strings.HasPrefix(s, "<") {
		return nil, errColabChallengeBlocked
	}
	return []byte(s), nil
}

func buildColabDirectAttachURL(baseURL, endpoint string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = colabBaseURL
	}
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		return colabHomeURL
	}
	backendPath := "/tun/m/" + ep
	return base + "/notebooks/empty.ipynb?dbu=" + url.QueryEscape(backendPath) + "#datalabBackendUrl=" + base + backendPath
}

/* ───────── Tunnel HTTP 请求层 ───────── */

type colabTunnelClient struct {
	g          *googleClient
	assignHTTP *http.Client
	baseURL    string
	paURL      string
}

func newColabTunnelClient(g *googleClient) *colabTunnelClient {
	assignClient := *g.http
	assignClient.Timeout = colabAssignHTTPTimeout
	return &colabTunnelClient{
		g:          g,
		assignHTTP: &assignClient,
		baseURL:    strings.TrimRight(colabBaseURL, "/"),
		paURL:      strings.TrimRight(colabPABaseURL, "/"),
	}
}

func (c *colabTunnelClient) doRaw(
	ctx context.Context,
	method, fullURL, accessToken string,
	extraHeaders map[string]string,
	bodyObj any,
) ([]byte, error) {
	return c.doRawWithClient(ctx, c.g.http, method, fullURL, accessToken, extraHeaders, bodyObj)
}

func (c *colabTunnelClient) doRawWithClient(
	ctx context.Context,
	client *http.Client,
	method, fullURL, accessToken string,
	extraHeaders map[string]string,
	bodyObj any,
) ([]byte, error) {
	var bodyReader io.Reader
	hasJSONBody := false
	if bodyObj != nil {
		b, err := json.Marshal(bodyObj)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(b)
		hasJSONBody = true
	} else if method == http.MethodPost {
		// Google Front-End 对空体 POST 返回 411 Length Required，必须显式发送 {}。
		bodyReader = strings.NewReader(colabEmptyJSON)
		hasJSONBody = true
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set(colabClientAgentHeader, colabClientAgentValue)
	if hasJSONBody {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接 Colab 失败（检查代理）：%w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, colabMaxRespBytes))
	if err != nil {
		return nil, fmt.Errorf("读取 Colab 响应失败：%w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, ErrTokenRevoked
	}
	if resp.StatusCode/100 != 2 {
		return nil, &colabHTTPError{status: resp.StatusCode, body: string(raw)}
	}
	return stripColabXSSI(raw)
}

func (c *colabTunnelClient) fetchCCUInfo(ctx context.Context, accessToken string) (colabCCUDetail, error) {
	raw, err := c.doRaw(ctx, http.MethodGet, c.baseURL+"/tun/m/ccu-info?authuser=0", accessToken, nil, nil)
	if err != nil {
		return colabCCUDetail{}, err
	}
	detail, ok := parseColabCCUDetail(string(raw))
	if !ok {
		return colabCCUDetail{}, errors.New("无法解析 Colab CCU 余额响应")
	}
	return detail, nil
}

func (c *colabTunnelClient) listAssignments(ctx context.Context, accessToken string) ([]colabAssignment, error) {
	raw, err := c.doRaw(ctx, http.MethodGet, c.baseURL+"/tun/m/assignments?authuser=0", accessToken, nil, nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Assignments []colabAssignment `json:"assignments"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("解析 Colab 实例列表失败：%w", err)
	}
	return payload.Assignments, nil
}

func (c *colabTunnelClient) unassignRuntime(ctx context.Context, accessToken, endpoint string) error {
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		return nil
	}
	target := c.baseURL + "/tun/m/unassign/" + url.PathEscape(ep) + "?authuser=0"
	raw, err := c.doRaw(ctx, http.MethodGet, target, accessToken, nil, nil)
	if err != nil {
		var he *colabHTTPError
		if errors.As(err, &he) && he.status == http.StatusNotFound {
			return nil
		}
		return err
	}
	var step1 struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &step1); err != nil || strings.TrimSpace(step1.Token) == "" {
		return errors.New("获取 Colab 销毁确认令牌（XSRF）失败")
	}
	_, err = c.doRaw(ctx, http.MethodPost, target, accessToken, map[string]string{
		colabXSRFHeader: step1.Token,
	}, nil)
	return err
}

// colabSupportsHighMemParam 对齐官方 google-colab-cli HIGH_MEM_MACHINES：
// GPU 卡型中仅 A100 与 T4 在 /tun/m/assign 支持 shape=hm，其余卡型传 shape=hm 会被拒 400。
func colabSupportsHighMemParam(gpu string) bool {
	up := strings.ToUpper(strings.TrimSpace(gpu))
	return up == colabGPUA100 || up == colabGPUT4
}

func buildAssignQueryURL(baseURL, nbh, gpu string, highRAM bool) string {
	q := url.Values{
		"nbh":         {nbh},
		"variant":     {colabVariantGPU},
		"accelerator": {gpu},
		"authuser":    {"0"},
	}
	if highRAM && colabSupportsHighMemParam(gpu) {
		q.Set("shape", colabShapeHighMem)
	}
	return baseURL + "/tun/m/assign?" + q.Encode()
}

func isColabTransientStockStatus(status int) bool {
	return status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}

func isColabTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func isColabRetryableNetError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrTokenRevoked) ||
		errors.Is(err, errColabChallengeBlocked) ||
		errors.Is(err, errColabTooManyAssignments) ||
		errors.Is(err, errColabConcurrentLimit) {
		return false
	}
	var he *colabHTTPError
	if errors.As(err, &he) {
		return he.status >= http.StatusInternalServerError || he.status == http.StatusTooManyRequests
	}
	var ge *googleError
	if errors.As(err, &ge) {
		return ge.status >= http.StatusInternalServerError || ge.status == http.StatusTooManyRequests
	}
	if isColabTimeoutError(err) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "连不上 Google") || strings.Contains(msg, "连接 Colab 失败")
}

func (c *colabTunnelClient) tryAdoptExistingGPU(ctx context.Context, accessToken, wantGPU string) (colabAssignment, bool) {
	return c.tryAdoptExistingGPUExcluding(ctx, accessToken, wantGPU, nil)
}

func (c *colabTunnelClient) tryAdoptExistingGPUExcluding(
	ctx context.Context,
	accessToken, wantGPU string,
	exclude map[string]bool,
) (colabAssignment, bool) {
	items, err := c.listAssignments(ctx, accessToken)
	if err != nil {
		return colabAssignment{}, false
	}
	for _, it := range items {
		if exclude[it.Endpoint] {
			continue
		}
		if strings.EqualFold(it.Accelerator, wantGPU) && it.Endpoint != "" && it.RuntimeProxyInfo.URL != "" {
			it.Adopted = true
			return it, true
		}
	}
	return colabAssignment{}, false
}

func (c *colabTunnelClient) adoptMatchingAssignmentExcluding(
	ctx context.Context,
	accessToken, wantGPU string,
	exclude map[string]bool,
) (colabAssignment, error) {
	if it, ok := c.tryAdoptExistingGPUExcluding(ctx, accessToken, wantGPU, exclude); ok {
		return it, nil
	}
	if len(exclude) > 0 {
		return colabAssignment{}, errColabConcurrentLimit
	}
	return colabAssignment{}, errColabTooManyAssignments
}

func assignmentFromStep(step colabAssignStepResp) colabAssignment {
	return colabAssignment{
		Accelerator:      firstNonEmpty(step.Accelerator, step.Acc),
		Endpoint:         step.Endpoint,
		Variant:          step.Variant,
		MachineShape:     step.MachineShape,
		RuntimeProxyInfo: step.RuntimeProxyInfo,
	}
}

func (c *colabTunnelClient) verifyAssignedGPU(ctx context.Context, accessToken, wantGPU string, got colabAssignment) (colabAssignment, error) {
	if got.Endpoint == "" || got.RuntimeProxyInfo.URL == "" {
		return colabAssignment{}, errColabOutOfStock
	}
	if got.Accelerator != "" && !strings.EqualFold(got.Accelerator, wantGPU) {
		// 严防白扣 CU：求 A100 却被降级分到 T4/L4 时，立刻调用官方 unassign 销毁释放。
		if err := c.unassignRuntime(ctx, accessToken, got.Endpoint); err != nil {
			log.Printf("自动释放非目标卡 %s（%s）失败：%s", got.Accelerator, got.Endpoint, sanitizeEventDetail(err.Error()))
		}
		return colabAssignment{}, fmt.Errorf("%w（实分到 %s，已自动释放防扣费）", errColabOutOfStock, got.Accelerator)
	}
	if got.Accelerator == "" {
		got.Accelerator = wantGPU
	}
	return got, nil
}

func (c *colabTunnelClient) assignRuntime(ctx context.Context, accessToken, nbh, gpu string, highRAM bool) (colabAssignment, error) {
	return c.assignRuntimeWithExclude(ctx, accessToken, nbh, gpu, highRAM, nil)
}

func (c *colabTunnelClient) assignRuntimeWithExclude(
	ctx context.Context,
	accessToken, nbh, gpu string,
	highRAM bool,
	exclude map[string]bool,
) (colabAssignment, error) {
	// 默认优先复用已有同型卡防误扣费；若显式要求另开热备新卡（exclude 非空），仅认领不在排除集中的新实例。
	if existing, ok := c.tryAdoptExistingGPUExcluding(ctx, accessToken, gpu, exclude); ok {
		return existing, nil
	}
	assignURL := buildAssignQueryURL(c.baseURL, nbh, gpu, highRAM)
	raw1, err := c.doRaw(ctx, http.MethodGet, assignURL, accessToken, nil, nil)
	if err != nil {
		return c.handleAssignHTTPError(ctx, accessToken, gpu, exclude, err)
	}
	var step1 colabAssignStepResp
	if err := json.Unmarshal(raw1, &step1); err != nil {
		return colabAssignment{}, fmt.Errorf("解析 Colab 预分配响应失败：%w", err)
	}
	if step1.Endpoint != "" && step1.RuntimeProxyInfo.URL != "" {
		return c.verifyAssignedGPU(ctx, accessToken, gpu, assignmentFromStep(step1))
	}
	if strings.TrimSpace(step1.Token) == "" {
		return colabAssignment{}, errColabOutOfStock
	}
	// Step 2 冷启动分配 A100 实例常需 30~90 秒，使用专用 150s 客户端避免被 30s 通用超时截断。
	raw2, err := c.doRawWithClient(ctx, c.assignHTTP, http.MethodPost, assignURL, accessToken, map[string]string{
		colabXSRFHeader: step1.Token,
	}, nil)
	if err != nil {
		return c.handleAssignPostError(ctx, accessToken, assignURL, gpu, exclude, err)
	}
	var step2 colabAssignStepResp
	if err := json.Unmarshal(raw2, &step2); err != nil {
		return colabAssignment{}, fmt.Errorf("解析 Colab 分配结果失败：%w", err)
	}
	return c.verifyAssignedGPU(ctx, accessToken, gpu, assignmentFromStep(step2))
}

func (c *colabTunnelClient) handleAssignPostError(
	ctx context.Context,
	accessToken, assignURL, wantGPU string,
	exclude map[string]bool,
	err error,
) (colabAssignment, error) {
	var he *colabHTTPError
	if errors.As(err, &he) {
		if he.status == http.StatusPreconditionFailed {
			return c.adoptMatchingAssignmentExcluding(ctx, accessToken, wantGPU, exclude)
		}
		if isColabTransientStockStatus(he.status) {
			return c.reconcileUncertainAssign(ctx, accessToken, assignURL, wantGPU, exclude, err)
		}
		return colabAssignment{}, err
	}
	if isColabTimeoutError(err) && ctx.Err() == nil {
		return c.reconcileUncertainAssign(ctx, accessToken, assignURL, wantGPU, exclude, err)
	}
	return colabAssignment{}, err
}

func (c *colabTunnelClient) reconcileUncertainAssign(
	ctx context.Context,
	accessToken, assignURL, wantGPU string,
	exclude map[string]bool,
	cause error,
) (colabAssignment, error) {
	if raw, err := c.doRaw(ctx, http.MethodGet, assignURL, accessToken, nil, nil); err == nil {
		var step colabAssignStepResp
		if json.Unmarshal(raw, &step) == nil && step.Endpoint != "" && step.RuntimeProxyInfo.URL != "" {
			return c.verifyAssignedGPU(ctx, accessToken, wantGPU, assignmentFromStep(step))
		}
	}
	if existing, ok := c.tryAdoptExistingGPUExcluding(ctx, accessToken, wantGPU, exclude); ok {
		return existing, nil
	}
	if isColabTimeoutError(cause) {
		return colabAssignment{}, fmt.Errorf("%w（云端冷启动响应超时，稍后自动对账重试）", errColabOutOfStock)
	}
	return colabAssignment{}, errColabOutOfStock
}

func (c *colabTunnelClient) handleAssignHTTPError(
	ctx context.Context,
	accessToken, wantGPU string,
	exclude map[string]bool,
	err error,
) (colabAssignment, error) {
	var he *colabHTTPError
	if errors.As(err, &he) {
		if he.status == http.StatusPreconditionFailed {
			return c.adoptMatchingAssignmentExcluding(ctx, accessToken, wantGPU, exclude)
		}
		if isColabTransientStockStatus(he.status) {
			return colabAssignment{}, errColabOutOfStock
		}
	}
	return colabAssignment{}, err
}

func (c *colabTunnelClient) propagateDriveCredentials(ctx context.Context, accessToken, endpoint string) error {
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		return nil
	}
	err := c.propagateDriveTunnel(ctx, accessToken, ep)
	if err == nil {
		return nil
	}
	var he *colabHTTPError
	if errors.As(err, &he) && (he.status == http.StatusNotFound || he.status == http.StatusMethodNotAllowed) {
		return c.propagateDriveLegacyPA(ctx, accessToken, ep)
	}
	return err
}

func (c *colabTunnelClient) propagateDriveTunnel(ctx context.Context, accessToken, endpoint string) error {
	target := c.baseURL + "/tun/m/credentials-propagation/" + url.PathEscape(endpoint)
	q := url.Values{
		"authuser":  {"0"},
		"authtype":  {"dfs_ephemeral"},
		"version":   {"2"},
		"dryrun":    {"true"},
		"propagate": {"true"},
		"record":    {"false"},
	}
	raw, err := c.doRaw(ctx, http.MethodGet, target+"?"+q.Encode(), accessToken, nil, nil)
	if err != nil {
		return err
	}
	var step1 struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &step1); err != nil || strings.TrimSpace(step1.Token) == "" {
		return errors.New("获取 Colab 云盘凭据传播令牌失败")
	}
	dryResp, err := c.postDrivePropagationMultipart(ctx, target+"?"+q.Encode(), accessToken, step1.Token)
	if err != nil {
		return err
	}
	if !dryResp.Success && strings.TrimSpace(dryResp.UnauthorizedRedirectURI) != "" {
		return errors.New("该账号尚未授权 Colab 访问 Google Drive，请点「浏览器接管」完成一次授权")
	}
	q.Set("dryrun", "false")
	_, err = c.postDrivePropagationMultipart(ctx, target+"?"+q.Encode(), accessToken, step1.Token)
	return err
}

type colabDrivePropResp struct {
	Success                 bool   `json:"success"`
	UnauthorizedRedirectURI string `json:"unauthorized_redirect_uri"`
}

func (c *colabTunnelClient) postDrivePropagationMultipart(ctx context.Context, fullURL, accessToken, xsrfToken string) (colabDrivePropResp, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("file_id", "empty.ipynb"); err != nil {
		return colabDrivePropResp{}, err
	}
	if err := mw.Close(); err != nil {
		return colabDrivePropResp{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fullURL, &body)
	if err != nil {
		return colabDrivePropResp{}, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set(colabClientAgentHeader, colabClientAgentValue)
	req.Header.Set(colabXSRFHeader, xsrfToken)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.g.http.Do(req)
	if err != nil {
		return colabDrivePropResp{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, colabMaxRespBytes))
	if err != nil {
		return colabDrivePropResp{}, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return colabDrivePropResp{}, ErrTokenRevoked
	}
	if resp.StatusCode/100 != 2 {
		return colabDrivePropResp{}, &colabHTTPError{status: resp.StatusCode, body: string(raw)}
	}
	clean, err := stripColabXSSI(raw)
	if err != nil {
		return colabDrivePropResp{}, err
	}
	var out colabDrivePropResp
	_ = json.Unmarshal(clean, &out)
	return out, nil
}

func (c *colabTunnelClient) propagateDriveLegacyPA(ctx context.Context, accessToken, endpoint string) error {
	target := c.paURL + "/v1/credential-propagation:enable"
	payload := map[string]any{
		"endpoint":        endpoint,
		"accessTokenType": "ACCESS_TOKEN_TYPE_DFS_EPHEMERAL",
		"dryRun":          false,
		"version":         "2",
	}
	_, err := c.doRaw(ctx, http.MethodPost, target, accessToken, nil, payload)
	return err
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

/* ───────── 账号级 Colab 授权与极速 HTTP CU 同步 ───────── */

func (a *App) syncAccountColabWithToken(ctx context.Context, g *googleClient, acc Account, accessToken string) (Account, colabCCUDetail, error) {
	cli := newColabTunnelClient(g)
	detail, err := cli.fetchCCUInfo(ctx, accessToken)
	if err != nil {
		return acc, colabCCUDetail{}, err
	}
	now := time.Now()
	saved, err := a.store.UpdatePerks(acc.ID, func(p *AccountPerks) (bool, error) {
		applyColabDetailToPerks(p, detail, now)
		if p.WebStatus == "" {
			p.WebStatus = "ok"
		}
		return true, nil
	})
	if err != nil {
		return acc, detail, err
	}
	return saved, detail, nil
}

func (a *App) syncAccountColabViaOAuth(ctx context.Context, acc Account, st Settings) (Account, colabCCUDetail, error) {
	g, err := newGoogleClient(proxyFor(acc, st))
	if err != nil {
		return acc, colabCCUDetail{}, err
	}
	accessToken, err := refreshColabAccessToken(ctx, g, acc.ColabRefreshToken)
	if err != nil {
		if errors.Is(err, ErrTokenRevoked) {
			_ = a.store.SetColabRefreshToken(acc.ID, "")
		}
		return acc, colabCCUDetail{}, err
	}
	return a.syncAccountColabWithToken(ctx, g, acc, accessToken)
}

func (a *App) startColabOAuthFlow(acc Account, autoStart bool) (string, error) {
	state := randomState()
	now := time.Now()
	a.mu.Lock()
	if a.pending == nil {
		a.pending = map[string]pendingAuth{}
	}
	for s, p := range a.pending {
		if now.After(p.expires) {
			delete(a.pending, s)
		}
	}
	a.pending[state] = pendingAuth{
		accountID:      acc.ID,
		expires:        now.Add(authTimeout),
		kind:           authKindColab,
		colabAutoStart: autoStart,
	}
	a.mu.Unlock()
	return a.launchColabBrowser(acc, colabAuthURL(a.redirectURI(), state, acc.Email))
}

func (a *App) finishColabOAuthCallback(
	w http.ResponseWriter,
	ctx context.Context,
	g *googleClient,
	acc Account,
	st Settings,
	code string,
	autoStart bool,
) {
	tok, err := exchangeColabCode(ctx, g, code, a.redirectURI())
	if err != nil {
		renderCallback(w, false, "Colab 授权失败", err.Error())
		return
	}
	if strings.TrimSpace(tok.RefreshToken) == "" {
		renderCallback(w, false, "Colab 授权失败", "Google 未返回 refresh token，请关闭页面后重新授权一次。")
		return
	}
	email, err := fetchColabUserEmail(ctx, g, tok.AccessToken)
	if err != nil {
		renderCallback(w, false, "Colab 授权失败", "读取授权账号邮箱失败："+err.Error())
		return
	}
	if !sameGoogleAccount(email, acc.Email) {
		renderCallback(w, false, "授权的账号不对",
			fmt.Sprintf("这次授权的是 %s，但目标账号是 %s。请在授权页选对账号后重试。", email, acc.Email))
		return
	}
	if err := a.store.SetColabRefreshToken(acc.ID, tok.RefreshToken); err != nil {
		renderCallback(w, false, "保存 Colab 授权失败", err.Error())
		return
	}
	acc.ColabRefreshToken = tok.RefreshToken
	if _, _, err := a.syncAccountColabWithToken(ctx, g, acc, tok.AccessToken); err != nil {
		log.Printf("Colab 授权后同步 %s 余额失败：%s", acc.Email, sanitizeEventDetail(err.Error()))
	}
	a.logEvent(acc.ID, acc.Email, eventColab, levelOK, "已完成 Colab 官方 OAuth 授权", "已支持极速余额刷新与一键自动开卡")
	if autoStart {
		if err := a.startSavedColabSessionAfterAuth(acc.ID); err != nil {
			log.Printf("Colab 授权后自动启动 %s 任务失败：%s", acc.Email, sanitizeEventDetail(err.Error()))
			renderCallback(w, true, "Colab 授权成功", acc.Email+" 授权已完成，但自动开卡启动失败："+err.Error())
			return
		}
		renderCallback(w, true, "Colab 授权成功", acc.Email+" 已完成授权，正在后台自动申请 GPU 并执行续跑任务。")
		return
	}
	renderCallback(w, true, "Colab 授权成功", acc.Email+" 的 Colab 余额已更新，现在可以一键自动开 A100 了。")
}
