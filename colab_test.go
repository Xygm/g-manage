package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newColabTestApp(t *testing.T) (*App, http.Handler) {
	t.Helper()
	dir := t.TempDir()
	st, err := OpenStore(filepath.Join(dir, "gam.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = st.db.Close() })
	a := &App{store: st, dataDir: dir, addr: "127.0.0.1:17800", pending: map[string]pendingAuth{}}
	return a, a.routes()
}

func doColabReq(h http.Handler, method, path string, body any, withHeader bool) *httptest.ResponseRecorder {
	var r *http.Request
	if body != nil {
		b, _ := json.Marshal(body)
		r = httptest.NewRequest(method, "http://127.0.0.1:17800"+path, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, "http://127.0.0.1:17800"+path, nil)
	}
	r.Host = "127.0.0.1:17800"
	if withHeader {
		r.Header.Set("X-Requested-With", "gam")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestParseColabCCUDetail(t *testing.T) {
	raw := ")]}'\n[986.456,13.084,1,[\"H100\",\"A100\",\"L4\",\"T4\"],null,null]"
	d, ok := parseColabCCUDetail(raw)
	if !ok {
		t.Fatalf("expected parseColabCCUDetail ok")
	}
	if d.CU != 986.46 {
		t.Fatalf("CU = %v, want 986.46", d.CU)
	}
	if d.BurnRate == nil || *d.BurnRate != 13.08 {
		t.Fatalf("BurnRate = %v, want 13.08", d.BurnRate)
	}
	if d.ActiveRuntimes == nil || *d.ActiveRuntimes != 1 {
		t.Fatalf("ActiveRuntimes = %v, want 1", d.ActiveRuntimes)
	}
	if len(d.GPUs) != 4 || d.GPUs[1] != "A100" {
		t.Fatalf("unexpected GPUs: %v", d.GPUs)
	}
	if _, ok := parseColabCCUDetail("not-json"); ok {
		t.Fatal("invalid json should fail")
	}
	if _, ok := parseColabCCUDetail("[-5,0,0,[]]"); ok {
		t.Fatal("negative CU should fail")
	}

	// 官方 colab-cli /tun/m/ccu-info JSON 对象格式
	objRaw := ")]}'\n{\"currentBalance\":2500.0,\"consumptionRateHourly\":13.08,\"assignmentsCount\":1,\"eligibleGpus\":[\"A100\",\"H100\"]}"
	objD, ok := parseColabCCUDetail(objRaw)
	if !ok || objD.CU != 2500 || objD.BurnRate == nil || *objD.BurnRate != 13.08 || objD.ActiveRuntimes == nil || *objD.ActiveRuntimes != 1 || len(objD.GPUs) != 2 {
		t.Fatalf("expected colab-cli JSON object parse ok, got %+v ok=%v", objD, ok)
	}

	// 官方 colab-vscode v1/user-info JSON 对象格式
	vscRaw := `{"paidComputeUnitsBalance":420.5,"consumptionRateHourly":0,"assignmentsCount":0,"eligibleAccelerators":[{"variant":"VARIANT_GPU","models":["a100","t4"]},{"variant":"VARIANT_TPU","models":["V5E1"]}]}`
	vscD, ok := parseColabCCUDetail(vscRaw)
	if !ok || vscD.CU != 420.5 || len(vscD.GPUs) != 2 || vscD.GPUs[0] != "A100" {
		t.Fatalf("expected colab-vscode JSON object parse ok, got %+v ok=%v", vscD, ok)
	}

	// 官方 HIGH_MEM_MACHINES 白名单校验（仅 A100/T4 支持 shape=hm，H100/L4/G4 不传 shape=hm 防 400）
	if !colabSupportsHighMemParam("A100") || !colabSupportsHighMemParam("T4") {
		t.Fatal("A100 and T4 should support shape=hm")
	}
	if colabSupportsHighMemParam("H100") || colabSupportsHighMemParam("L4") || colabSupportsHighMemParam("G4") {
		t.Fatal("H100/L4/G4 must not send shape=hm")
	}
}

func TestValidateColabBookmarkURL(t *testing.T) {
	valid := []string{
		"https://colab.research.google.com/",
		"https://colab.research.google.com/drive/1AbCdEfGhIjKlMnOpQrStUvWxYz",
		"https://colab.research.google.com/github/google/jax/blob/main/docs/notebooks/quickstart.ipynb",
	}
	for _, raw := range valid {
		if got, err := validateColabBookmarkURL(raw); err != nil || !strings.HasPrefix(got, "https://colab.research.google.com/") {
			t.Fatalf("expected valid URL %q, got %q err=%v", raw, got, err)
		}
	}

	invalid := []string{
		"",
		"-https://colab.research.google.com/",
		"http://colab.research.google.com/drive/123",
		"https://evil.example.com/colab.research.google.com",
		"https://user:pass@colab.research.google.com/drive/123",
		"https://colab.research.google.com/" + strings.Repeat("a", maxColabBookmarkURLLen),
	}
	for _, raw := range invalid {
		if _, err := validateColabBookmarkURL(raw); err == nil {
			t.Fatalf("expected URL %q to be rejected", raw)
		}
	}
}

func TestCheckColabCodeSafety(t *testing.T) {
	blocked := []string{
		"!cloudflared tunnel --url http://localhost:8888",
		"from pyngrok import ngrok\nngrok.connect(22)",
		"!apt-get install -y openssh-server && service ssh start",
		"!pip install colab-ssh",
		"!tailscale up --authkey=tskey",
	}
	for _, snippet := range blocked {
		if err := checkColabCodeSafety(snippet); err == nil {
			t.Fatalf("expected unsafe snippet to be blocked: %q", snippet)
		}
	}

	safe := "import torch\nckpt = find_latest_checkpoint()\nprint('resume from', ckpt)\n"
	if err := checkColabCodeSafety(safe); err != nil {
		t.Fatalf("expected compliant training code to pass, got: %v", err)
	}
}

func TestColabBookmarksCRUDAndOpenAPI(t *testing.T) {
	a, h := newColabTestApp(t)
	acc := Account{Email: "gpu.owner@gmail.com", LoginDate: today(), RiskDays: 7}
	if err := a.store.CreateAccount(&acc); err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}

	// CSRF 防护：不带 X-Requested-With 写接口必须被 403 拦下
	if w := doColabReq(h, http.MethodPost, "/api/colab/bookmarks", map[string]any{
		"name": "主训练本", "url": "https://colab.research.google.com/drive/abc",
	}, false); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without header, got %d", w.Code)
	}

	// 非法域名被拒
	if w := doColabReq(h, http.MethodPost, "/api/colab/bookmarks", map[string]any{
		"name": "非法", "url": "https://example.com/a.ipynb",
	}, true); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-colab host, got %d", w.Code)
	}

	// 正向新增、查询、更新
	w := doColabReq(h, http.MethodPost, "/api/colab/bookmarks", map[string]any{
		"name": "LoRA 主本", "url": "https://colab.research.google.com/drive/1abc", "gpu": "a100", "high_ram": true,
	}, true)
	if w.Code != http.StatusCreated {
		t.Fatalf("create bookmark got %d: %s", w.Code, w.Body.String())
	}
	var created ColabBookmark
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID <= 0 || created.GPU != colabGPUA100 {
		t.Fatalf("unexpected created bookmark: %+v err=%v", created, err)
	}

	var openedURL string
	prevLaunch := launchColabBrowserFn
	launchColabBrowserFn = func(_ *App, gotAcc Account, targetURL string) (string, error) {
		if gotAcc.ID != acc.ID {
			t.Errorf("unexpected account id %d", gotAcc.ID)
		}
		openedURL = targetURL
		return "", nil
	}
	t.Cleanup(func() { launchColabBrowserFn = prevLaunch })

	wOpen := doColabReq(h, http.MethodPost, "/api/accounts/1/colab/open", map[string]any{
		"bookmark_id": created.ID,
	}, true)
	if wOpen.Code != http.StatusOK || openedURL != created.URL {
		t.Fatalf("open bookmark got %d url=%q body=%s", wOpen.Code, openedURL, wOpen.Body.String())
	}

	wDel := doColabReq(h, http.MethodDelete, "/api/colab/bookmarks/1", nil, true)
	if wDel.Code != http.StatusOK {
		t.Fatalf("delete bookmark got %d: %s", wDel.Code, wDel.Body.String())
	}
	if wMissing := doColabReq(h, http.MethodDelete, "/api/colab/bookmarks/1", nil, true); wMissing.Code != http.StatusNotFound {
		t.Fatalf("delete missing bookmark got %d, want 404", wMissing.Code)
	}
}

func TestBuildSafeColabNotebookAndExportAPI(t *testing.T) {
	a, h := newColabTestApp(t)
	acc := Account{Email: "a100.user@gmail.com", LoginDate: today(), RiskDays: 7}
	if err := a.store.CreateAccount(&acc); err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}

	var revealedPath, launchedURL string
	prevReveal, prevLaunch := revealColabFileFn, launchColabBrowserFn
	revealColabFileFn = func(p string) { revealedPath = p }
	launchColabBrowserFn = func(_ *App, _ Account, targetURL string) (string, error) {
		launchedURL = targetURL
		return "", nil
	}
	t.Cleanup(func() {
		revealColabFileFn = prevReveal
		launchColabBrowserFn = prevLaunch
	})

	// 高危穿透代码必须被拒绝
	wBlocked := doColabReq(h, http.MethodPost, "/api/colab/notebook/export", map[string]any{
		"name": "bad", "gpu": "A100", "custom_code": "!cloudflared tunnel --url http://localhost:7860",
	}, true)
	if wBlocked.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsafe custom code, got %d", wBlocked.Code)
	}

	// 合规导出 A100 + High-RAM + Drive 断点续训模板并打开干净 Colab
	w := doColabReq(h, http.MethodPost, "/api/colab/notebook/export", map[string]any{
		"name": "train-lora", "gpu": "A100", "high_ram": true, "mount_drive": true,
		"checkpoint_dir": "runs/lora_v1", "custom_code": "print('start training')",
		"reveal": true, "open_account_id": acc.ID,
	}, true)
	if w.Code != http.StatusOK {
		t.Fatalf("export got %d: %s", w.Code, w.Body.String())
	}
	var resp colabNotebookExportResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal export response: %v", err)
	}
	assertExportedNotebookMetadata(t, resp.Path, revealedPath, launchedURL)
}

func assertExportedNotebookMetadata(t *testing.T, path, revealedPath, launchedURL string) {
	t.Helper()
	if revealedPath != path || launchedURL != colabHomeURL {
		t.Fatalf("reveal=%q launched=%q want path=%q url=%q", revealedPath, launchedURL, path, colabHomeURL)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	var nb struct {
		NBFormat int `json:"nbformat"`
		Metadata struct {
			Accelerator string `json:"accelerator"`
			Colab       struct {
				GPUType      string `json:"gpuType"`
				MachineShape string `json:"machine_shape"`
			} `json:"colab"`
		} `json:"metadata"`
		Cells []jupyterCell `json:"cells"`
	}
	if err := json.Unmarshal(raw, &nb); err != nil {
		t.Fatalf("parse ipynb: %v", err)
	}
	if nb.NBFormat != 4 || nb.Metadata.Accelerator != "GPU" || nb.Metadata.Colab.GPUType != "A100" || nb.Metadata.Colab.MachineShape != "hm" {
		t.Fatalf("unexpected notebook metadata: %+v", nb.Metadata)
	}
	if len(nb.Cells) != 4 {
		t.Fatalf("expected 4 cells (md + gpu + drive + custom), got %d", len(nb.Cells))
	}
}
