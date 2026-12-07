package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func setupProbeTestApp(t *testing.T, googleURL, traceURL string) (*App, *http.ServeMux) {
	t.Helper()
	app, _ := newShareTestApp(t)
	origGoogle, origTrace, origWait := probeGoogleURL, probeTraceURL, probeTraceWait
	probeGoogleURL = googleURL
	probeTraceURL = traceURL
	t.Cleanup(func() {
		probeGoogleURL = origGoogle
		probeTraceURL = origTrace
		probeTraceWait = origWait
	})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/proxy/probe", app.probeProxy)
	return app, mux
}

func doProbePost(t *testing.T, h http.Handler, rawBody string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/proxy/probe", strings.NewReader(rawBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func doProbeJSON(t *testing.T, h http.Handler, payload any) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/proxy/probe", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// newMockHTTPForwardProxy 创建一个仅在本地监听的简易 HTTP 正向代理，用于验证真实代理转发链路。
func newMockHTTPForwardProxy(t *testing.T, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		outReq, err := http.NewRequestWithContext(r.Context(), r.Method, r.RequestURI, r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		resp, err := http.DefaultTransport.RoundTrip(outReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vals := range resp.Header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
}

func TestProbeProxyDirectAndViaHTTPProxy(t *testing.T) {
	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer googleSrv.Close()

	traceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "fl=1\nip=38.145.62.12\nloc=US\n")
	}))
	defer traceSrv.Close()

	var proxyHits atomic.Int32
	proxySrv := newMockHTTPForwardProxy(t, &proxyHits)
	defer proxySrv.Close()

	_, mux := setupProbeTestApp(t, googleSrv.URL, traceSrv.URL)

	// 1. 直连测速成功
	recDirect := doProbeJSON(t, mux, proxyProbeRequest{})
	if recDirect.Code != http.StatusOK {
		t.Fatalf("direct status = %d %s", recDirect.Code, recDirect.Body.String())
	}
	var resDirect proxyProbeResult
	_ = json.Unmarshal(recDirect.Body.Bytes(), &resDirect)
	if !resDirect.OK || resDirect.Proxy != "" || resDirect.LatencyMS < 1 || resDirect.ExitRegion != "US" || resDirect.ExitIP != "38.*.*.12" {
		t.Fatalf("unexpected direct result: %+v", resDirect)
	}

	// 2. 经由 HTTP 代理测速成功
	recProxy := doProbeJSON(t, mux, proxyProbeRequest{Proxy: proxySrv.URL})
	if recProxy.Code != http.StatusOK {
		t.Fatalf("proxy status = %d %s", recProxy.Code, recProxy.Body.String())
	}
	var resProxy proxyProbeResult
	_ = json.Unmarshal(recProxy.Body.Bytes(), &resProxy)
	if !resProxy.OK || resProxy.Proxy != proxySrv.URL || resProxy.ExitRegion != "US" || proxyHits.Load() < 2 {
		t.Fatalf("unexpected proxy result: %+v hits=%d", resProxy, proxyHits.Load())
	}
}

func TestProbeProxyRegionMatchMismatchAndFallbackSelection(t *testing.T) {
	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer googleSrv.Close()

	traceLoc := "us"
	traceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, "ip=2001:4860:4860::8888\nloc=%s\n", traceLoc)
	}))
	defer traceSrv.Close()

	var proxyHits atomic.Int32
	proxySrv := newMockHTTPForwardProxy(t, &proxyHits)
	defer proxySrv.Close()

	app, mux := setupProbeTestApp(t, googleSrv.URL, traceSrv.URL)
	if err := app.store.SaveSettings(Settings{DefaultProxy: proxySrv.URL}); err != nil {
		t.Fatal(err)
	}
	acc := Account{
		Email:     "us-acc@gmail.com",
		LoginDate: "2026-11-01",
		RiskDays:  7,
		PerksJSON: `{"account_region":"US"}`,
	}
	if err := app.store.CreateAccount(&acc); err != nil {
		t.Fatal(err)
	}

	// 1. 地区一致（忽略大小写）且自动回退至默认代理
	recMatch := doProbeJSON(t, mux, proxyProbeRequest{AccountID: acc.ID})
	var resMatch proxyProbeResult
	_ = json.Unmarshal(recMatch.Body.Bytes(), &resMatch)
	if !resMatch.OK || resMatch.AccountRegion != "US" || resMatch.ExitRegion != "US" || resMatch.RegionMismatch || resMatch.ExitIP != "2001:*:*:8888" || resMatch.Proxy != proxySrv.URL {
		t.Fatalf("unexpected match result: %+v", resMatch)
	}

	// 2. 出口地区与账号地区不匹配 -> region_mismatch = true
	traceLoc = "JP"
	recMismatch := doProbeJSON(t, mux, proxyProbeRequest{AccountID: acc.ID})
	var resMismatch proxyProbeResult
	_ = json.Unmarshal(recMismatch.Body.Bytes(), &resMismatch)
	if !resMismatch.OK || !resMismatch.RegionMismatch || resMismatch.ExitRegion != "JP" || resMismatch.AccountRegion != "US" {
		t.Fatalf("expected region_mismatch=true, got %+v", resMismatch)
	}
}

func TestMaskExitIPAndRedactProxyURL(t *testing.T) {
	ipCases := []struct{ in, want string }{
		{"38.145.62.12", "38.*.*.12"},
		{"::ffff:38.145.62.12", "38.*.*.12"},
		{"2001:4860:4860::8888", "2001:*:*:8888"},
		{"2400:cb00:2048:1:2:3:c629:d7a2", "2400:*:*:d7a2"},
		{"not-an-ip", ""},
	}
	for _, tc := range ipCases {
		if got := maskExitIP(tc.in); got != tc.want {
			t.Errorf("maskExitIP(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	proxyCases := []struct{ in, want string }{
		{"http://user:secret@127.0.0.1:7890", "http://127.0.0.1:7890"},
		{"socks5://admin:p@ss@proxy.local:1080", "socks5://proxy.local:1080"},
		{"https://tok@proxy.local:8443?foo=bar", "https://proxy.local:8443"},
		{"http://127.0.0.1:7890", "http://127.0.0.1:7890"},
		{"", ""},
	}
	for _, tc := range proxyCases {
		got := redactProxyURL(tc.in)
		if got != tc.want {
			t.Errorf("redactProxyURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if strings.Contains(got, "secret") || strings.Contains(got, "p@ss") || strings.Contains(got, "tok@") {
			t.Errorf("redactProxyURL leaked credentials: %q", got)
		}
	}
}

func TestProbeProxyTraceTimeoutGracefulDegrade(t *testing.T) {
	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer googleSrv.Close()

	traceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(600 * time.Millisecond):
			_, _ = fmt.Fprint(w, "ip=1.2.3.4\nloc=US\n")
		case <-r.Context().Done():
		}
	}))
	defer traceSrv.Close()

	_, mux := setupProbeTestApp(t, googleSrv.URL, traceSrv.URL)
	probeTraceWait = 120 * time.Millisecond

	rec := doProbeJSON(t, mux, proxyProbeRequest{})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var res proxyProbeResult
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if !res.OK || res.ExitRegion != "" || res.ExitIP != "" || res.Error != "" {
		t.Fatalf("trace timeout should degrade cleanly without failing Google 204: %+v", res)
	}
}

func TestProbeProxyMainFailureReturnsOKFalse(t *testing.T) {
	// 场景 1：上游返回非 200/204 状态码
	badGoogle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer badGoogle.Close()
	traceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "ip=1.2.3.4\nloc=US\n")
	}))
	defer traceSrv.Close()

	_, mux := setupProbeTestApp(t, badGoogle.URL, traceSrv.URL)
	rec502 := doProbeJSON(t, mux, proxyProbeRequest{})
	if rec502.Code != http.StatusOK {
		t.Fatalf("probe failure should still return HTTP 200, got %d", rec502.Code)
	}
	var res502 proxyProbeResult
	_ = json.Unmarshal(rec502.Body.Bytes(), &res502)
	if res502.OK || !strings.Contains(res502.Error, "502") {
		t.Fatalf("unexpected 502 probe result: %+v", res502)
	}

	// 场景 2：代理端口未监听（连接被拒绝）
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := ln.Addr().String()
	_ = ln.Close()

	recDead := doProbeJSON(t, mux, proxyProbeRequest{Proxy: "http://" + deadAddr})
	if recDead.Code != http.StatusOK {
		t.Fatalf("dead proxy should return HTTP 200 ok=false, got %d", recDead.Code)
	}
	var resDead proxyProbeResult
	_ = json.Unmarshal(recDead.Body.Bytes(), &resDead)
	if resDead.OK || resDead.Error == "" {
		t.Fatalf("dead proxy should report ok=false with readable error: %+v", resDead)
	}
}

func TestProbeProxyInvalidRequestsReturn400Or404(t *testing.T) {
	_, mux := setupProbeTestApp(t, "http://127.0.0.1:1", "http://127.0.0.1:1")

	badCases := []struct {
		name string
		body string
		code int
	}{
		{"invalid syntax", `{"proxy":"not-a-valid-proxy"}`, http.StatusBadRequest},
		{"unsupported scheme", `{"proxy":"ftp://127.0.0.1:21"}`, http.StatusBadRequest},
		{"proxy with userinfo", `{"proxy":"http://user:pass@127.0.0.1:7890"}`, http.StatusBadRequest},
		{"invalid json", `{bad`, http.StatusBadRequest},
		{"negative account id", `{"account_id":-1}`, http.StatusBadRequest},
		{"missing account", `{"account_id":99999}`, http.StatusNotFound},
	}
	for _, tc := range badCases {
		rec := doProbePost(t, mux, tc.body)
		if rec.Code != tc.code {
			t.Errorf("%s: got status %d (%s), want %d", tc.name, rec.Code, rec.Body.String(), tc.code)
		}
		if strings.Contains(rec.Body.String(), "user:pass") {
			t.Errorf("%s: response leaked proxy credentials: %s", tc.name, rec.Body.String())
		}
	}
}
