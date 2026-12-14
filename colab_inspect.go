package main

// Colab 云端运行实况只读探测与多实例按需释放：
// - 先通过 colab_inspect_tail.go 并行 HTTP GET 零内核采集 GPU 显存/利用率、24h 已运行时长、工作目录与网页 Notebook 列表；
// - 再复用空闲专用探测内核执行短耗时只读 Python 探针，补齐业务进程树、正在运行的单元格命令/历史输入与容器近期日志尾行；
// - 自动为检测到的外部 busy 网页内核挂载管理器级无写入只读 WebSocket 旁路监听，随时同步新输出的实时日志。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const (
	colabInspectHTTPTimeout      = 45 * time.Second
	colabInspectProbeBootTimeout = 10 * time.Second
	colabInspectProbeTimeout     = 14 * time.Second
	colabWorkloadPrefix          = "__GAM_WORKLOAD__:"
	maxColabWorkloadProcs        = 16
	maxColabWorkloadFiles        = 24
)

var (
	colabCmdSecretFlagRe = regexp.MustCompile(`(?i)(--?(?:token|api[-_]?key|secret|password|auth)\s*(?:=|\s+))([^\s"']+)`)
	colabCmdBearerRe     = regexp.MustCompile(`(?i)(Bearer\s+)([^\s"']+)`)
	colabCmdWorkerTokRe  = regexp.MustCompile(`\bst_[A-Za-z0-9_-]{8,}\b`)
	colabKernelFileRe    = regexp.MustCompile(`kernel-([0-9a-fA-F-]+)\.json`)
)

type ColabRemoteNotebook struct {
	Name           string `json:"name"`
	Path           string `json:"path,omitempty"`
	KernelID       string `json:"kernel_id"`
	ExecutionState string `json:"execution_state"`
	Connections    int    `json:"connections"`
	LastActivity   string `json:"last_activity,omitempty"`
	Headless       bool   `json:"headless,omitempty"`
}

type ColabRemoteProcess struct {
	PID     int    `json:"pid"`
	Elapsed string `json:"elapsed,omitempty"`
	CPUPct  string `json:"cpu_pct,omitempty"`
	VRAMMiB int    `json:"vram_mib,omitempty"`
	Command string `json:"command"`
}

type ColabRemoteFile struct {
	Name  string `json:"name"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size,omitempty"`
}

type ColabRemoteCellInput struct {
	Notebook string `json:"notebook,omitempty"`
	KernelID string `json:"kernel_id,omitempty"`
	Source   string `json:"source,omitempty"`
	Code     string `json:"code"`
}

type ColabRuntimeItem struct {
	Endpoint    string `json:"endpoint"`
	Accelerator string `json:"accelerator,omitempty"`
	AttachURL   string `json:"attach_url,omitempty"`
	IsManaged   bool   `json:"is_managed"`
}

type ColabWorkloadSnapshot struct {
	Endpoint       string                 `json:"endpoint"`
	Accelerator    string                 `json:"accelerator,omitempty"`
	AttachURL      string                 `json:"attach_url,omitempty"`
	GPUName        string                 `json:"gpu_name,omitempty"`
	GPUUtilPct     int                    `json:"gpu_util_pct"`
	VRAMUsedMiB    int                    `json:"vram_used_mib"`
	VRAMTotalMiB   int                    `json:"vram_total_mib"`
	RAMUsedMiB     int                    `json:"ram_used_mib,omitempty"`
	RAMTotalMiB    int                    `json:"ram_total_mib,omitempty"`
	DiskUsedGB     int                    `json:"disk_used_gb,omitempty"`
	DiskTotalGB    int                    `json:"disk_total_gb,omitempty"`
	TempC          int                    `json:"temp_c,omitempty"`
	PowerW         string                 `json:"power_w,omitempty"`
	UptimeSec      int64                  `json:"uptime_sec,omitempty"`
	ProbePartial   bool                   `json:"probe_partial,omitempty"`
	AllRuntimes    []ColabRuntimeItem     `json:"all_runtimes,omitempty"`
	Notebooks      []ColabRemoteNotebook  `json:"notebooks"`
	ActiveCells    []ColabRemoteCellInput `json:"active_cells,omitempty"`
	Processes      []ColabRemoteProcess   `json:"processes"`
	WorkspaceFiles []ColabRemoteFile      `json:"workspace_files"`
	LiveOutputs    []string               `json:"live_outputs"`
	InspectedAt    int64                  `json:"inspected_at"`
}

const colabWorkloadProbePy = `import json, os, re, sqlite3, subprocess, time
out = {"gpu": {}, "sys": {}, "procs": [], "files": [], "cells": [], "recent_logs": [], "uptime_sec": 0}
try:
    with open("/proc/uptime", "r", encoding="utf-8") as _f:
        out["uptime_sec"] = int(float(_f.read().split()[0]))
except Exception:
    pass
try:
    mi = {}
    with open("/proc/meminfo", "r", encoding="utf-8") as _mf:
        for ln in _mf:
            ps = ln.split()
            if len(ps) >= 2 and ps[0] in ("MemTotal:", "MemAvailable:"):
                mi[ps[0]] = int(ps[1]) // 1024
    if mi.get("MemTotal:", 0) > 0:
        out["sys"]["ram_total"] = mi["MemTotal:"]
        out["sys"]["ram_used"] = max(0, mi["MemTotal:"] - mi.get("MemAvailable:", 0))
    st = os.statvfs("/")
    tot_gb = int(round(st.f_blocks * st.f_frsize / (1024 ** 3)))
    free_gb = int(round(st.f_bavail * st.f_frsize / (1024 ** 3)))
    if tot_gb > 0:
        out["sys"]["disk_total_gb"] = tot_gb
        out["sys"]["disk_used_gb"] = max(0, tot_gb - free_gb)
except Exception:
    pass
try:
    r = subprocess.run(["nvidia-smi", "--query-gpu=name,utilization.gpu,memory.used,memory.total,temperature.gpu,power.draw", "--format=csv,noheader,nounits"], capture_output=True, text=True, timeout=5)
    ln = (r.stdout or "").strip().splitlines()
    if ln:
        p = [x.strip() for x in ln[0].split(",")]
        if len(p) >= 6:
            out["gpu"] = {"name": p[0], "util": int(float(p[1] or 0)), "used": int(float(p[2] or 0)), "total": int(float(p[3] or 0)), "temp": int(float(p[4] or 0)), "power": p[5]}
except Exception:
    pass
vram = {}
try:
    r = subprocess.run(["nvidia-smi", "--query-compute-apps=pid,used_gpu_memory", "--format=csv,noheader,nounits"], capture_output=True, text=True, timeout=5)
    for ln in (r.stdout or "").strip().splitlines():
        p = [x.strip() for x in ln.split(",")]
        if len(p) >= 2 and p[0].isdigit():
            vram[int(p[0])] = int(float(p[1] or 0))
except Exception:
    pass
IGNORE = ("docker-init", "/datalab/run.sh", "/datalab/web/app.js", "oom_monitor.sh", "kernel_manager_proxy", "colab-fileshim.py", "jupyter-server", "DriveFS/Logs", "/usr/sbin/sshd", "ps -eo pid", "__GAM_WORKLOAD__", "chrome-headless-shell --type=")
def fmt_et(sec):
    sec = max(0, int(sec))
    h, rem = divmod(sec, 3600)
    m, s = divmod(rem, 60)
    return f"{h}h{m:02d}m" if h else (f"{m}m{s:02d}s" if m else f"{s}s")
def mask(s):
    s = re.sub(r"(?i)(--?(?:token|api[-_]?key|secret|password|auth)\s*(?:=|\s+))([^\s\"']+)", r"\1<REDACTED>", s)
    return re.sub(r"\bst_[A-Za-z0-9_-]{8,}\b", "<REDACTED>", s)
kernel_pids = {}
try:
    my_pid = os.getpid()
    r = subprocess.run(["ps", "-eo", "pid,ppid,etimes,pcpu,args", "--no-headers"], capture_output=True, text=True, timeout=5)
    raw_rows = []
    for ln in (r.stdout or "").splitlines():
        parts = ln.strip().split(None, 4)
        if len(parts) < 5 or not parts[0].isdigit() or not parts[1].isdigit():
            continue
        pid, ppid, et, cpu, cmd = int(parts[0]), int(parts[1]), parts[2], parts[3], parts[4].strip()
        if pid <= 1 or pid == my_pid:
            continue
        m = re.search(r"kernel-([0-9a-fA-F-]+)\.json", cmd)
        if m and "colab_kernel_launcher" in cmd:
            kernel_pids[pid] = m.group(1)
        raw_rows.append((pid, ppid, et, cpu, cmd))
    parent_map = {row[0]: row[1] for row in raw_rows}
    def owner_kid(pid):
        cur, hop = pid, 0
        while cur > 1 and hop < 12:
            if cur in kernel_pids:
                return kernel_pids[cur]
            cur = parent_map.get(cur, 0)
            hop += 1
        return ""
    procs, cells = [], []
    for pid, ppid, et, cpu, cmd in raw_rows:
        if any(k in cmd for k in IGNORE):
            continue
        if "/bin/bash --noediting" in cmd and "-c" not in cmd:
            continue
        kid = kernel_pids.get(pid, "")
        if kid:
            procs.append({"pid": pid, "kid": kid, "elapsed": fmt_et(et) if et.isdigit() else "", "cpu": cpu, "vram": vram.get(pid, 0), "cmd": mask(cmd)[:240]})
            continue
        procs.append({"pid": pid, "elapsed": fmt_et(et) if et.isdigit() else "", "cpu": cpu, "vram": vram.get(pid, 0), "cmd": mask(cmd)[:240]})
        okid = owner_kid(ppid)
        if okid and len(cells) < 4:
            cells.append({"kernel_id": okid, "source": "subprocess", "code": mask(cmd)[:400]})
    procs.sort(key=lambda x: (-x["vram"], x["pid"]))
    out["procs"] = procs[:16]
    out["cells"] = cells
except Exception:
    pass
try:
    hdb = "/root/.ipython/profile_default/history.sqlite"
    if os.path.exists(hdb):
        con = sqlite3.connect(f"file:{hdb}?mode=ro", uri=True, timeout=1.0)
        for row in con.execute("SELECT source_raw FROM history ORDER BY session DESC, line DESC LIMIT 6"):
            src = (row[0] or "").strip()
            if src and "__GAM_WORKLOAD__" not in src and "nvidia-smi --query-gpu" not in src:
                out["cells"].append({"source": "history", "code": mask(src)[:400]})
        con.close()
except Exception:
    pass
try:
    boot_ts = time.time() - max(0, out["uptime_sec"]) + 10
    cand = []
    for p in ("/var/log/pip.log", "/var/log/apt/term.log"):
        if os.path.isfile(p):
            cand.append(p)
    for root_dir in ("/content",):
        for rdir, dirs, fnames in os.walk(root_dir):
            if rdir.count(os.sep) - root_dir.count(os.sep) >= 2:
                dirs[:] = []
            dirs[:] = [d for d in dirs if d not in (".config", "sample_data", ".git", "__pycache__")]
            for fn in fnames:
                if fn.endswith(".log") or fn == "nohup.out":
                    cand.append(os.path.join(rdir, fn))
    recent = []
    cand_sorted = []
    for p in cand:
        try:
            st = os.stat(p)
            if st.st_size > 0 and st.st_mtime >= boot_ts:
                cand_sorted.append((st.st_mtime, p))
        except Exception:
            pass
    cand_sorted.sort(reverse=True)
    for _, p in cand_sorted[:2]:
        try:
            with open(p, "rb") as _lf:
                _lf.seek(max(0, os.path.getsize(p) - 8192))
                raw_txt = _lf.read().decode("utf-8", "replace")
            tag = os.path.basename(p)
            for ln in raw_txt.splitlines()[-15:]:
                s = ln.strip()
                if s:
                    recent.append(f"[{tag}] {mask(s)[:260]}")
        except Exception:
            pass
    out["recent_logs"] = recent[-30:]
except Exception:
    pass
try:
    items = []
    for ent in os.scandir("/content"):
        if ent.name in (".config", "sample_data"):
            continue
        try:
            st = ent.stat()
            items.append({"name": ent.name, "is_dir": ent.is_dir(), "size": 0 if ent.is_dir() else int(st.st_size)})
        except Exception:
            pass
    items.sort(key=lambda x: (not x["is_dir"], x["name"].lower()))
    out["files"] = items[:24]
except Exception:
    pass
print("__GAM_WORKLOAD__:" + json.dumps(out, ensure_ascii=False))
`

func sanitizeColabWorkloadText(s string) string {
	out := colabCmdSecretFlagRe.ReplaceAllString(s, "${1}<REDACTED>")
	out = colabCmdBearerRe.ReplaceAllString(out, "${1}<REDACTED>")
	out = colabCmdWorkerTokRe.ReplaceAllString(out, "<REDACTED>")
	return out
}

func cloneWorkloadSnapshot(src *ColabWorkloadSnapshot, liveOutputs []string) *ColabWorkloadSnapshot {
	if src == nil {
		return nil
	}
	cp := *src
	cp.AllRuntimes = append([]ColabRuntimeItem(nil), src.AllRuntimes...)
	cp.Notebooks = append([]ColabRemoteNotebook(nil), src.Notebooks...)
	cp.ActiveCells = append([]ColabRemoteCellInput(nil), src.ActiveCells...)
	cp.Processes = append([]ColabRemoteProcess(nil), src.Processes...)
	cp.WorkspaceFiles = append([]ColabRemoteFile(nil), src.WorkspaceFiles...)
	if len(liveOutputs) > 0 {
		cp.LiveOutputs = append([]string(nil), liveOutputs...)
	} else if len(src.LiveOutputs) > 0 {
		cp.LiveOutputs = append([]string(nil), src.LiveOutputs...)
	} else {
		cp.LiveOutputs = []string{}
	}
	return &cp
}

func fetchColabRemoteNotebooks(ctx context.Context, g *googleClient, runtimeBaseURL, proxyToken string) []ColabRemoteNotebook {
	endpoint := strings.TrimRight(strings.TrimSpace(runtimeBaseURL), "/") + "/api/sessions"
	raw, status, err := doJupyterKernelReq(ctx, g, http.MethodGet, endpoint, proxyToken, nil)
	if err != nil || status/100 != 2 {
		return []ColabRemoteNotebook{}
	}
	var items []struct {
		Name   string `json:"name"`
		Path   string `json:"path"`
		Kernel struct {
			ID             string `json:"id"`
			ExecutionState string `json:"execution_state"`
			Connections    int    `json:"connections"`
			LastActivity   string `json:"last_activity"`
		} `json:"kernel"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return []ColabRemoteNotebook{}
	}
	out := make([]ColabRemoteNotebook, 0, len(items))
	for _, it := range items {
		name := strings.TrimSpace(it.Name)
		if name == "" {
			name = strings.TrimSpace(it.Path)
		}
		out = append(out, ColabRemoteNotebook{
			Name:           name,
			Path:           strings.TrimSpace(it.Path),
			KernelID:       strings.TrimSpace(it.Kernel.ID),
			ExecutionState: strings.TrimSpace(it.Kernel.ExecutionState),
			Connections:    it.Kernel.Connections,
			LastActivity:   strings.TrimSpace(it.Kernel.LastActivity),
		})
	}
	return out
}

type colabProbePayload struct {
	GPU struct {
		Name  string `json:"name"`
		Util  int    `json:"util"`
		Used  int    `json:"used"`
		Total int    `json:"total"`
		Temp  int    `json:"temp"`
		Power string `json:"power"`
	} `json:"gpu"`
	Sys struct {
		RAMUsed     int `json:"ram_used"`
		RAMTotal    int `json:"ram_total"`
		DiskUsedGB  int `json:"disk_used_gb"`
		DiskTotalGB int `json:"disk_total_gb"`
	} `json:"sys"`
	Procs []struct {
		PID     int    `json:"pid"`
		KID     string `json:"kid"`
		Elapsed string `json:"elapsed"`
		CPU     string `json:"cpu"`
		VRAM    int    `json:"vram"`
		Cmd     string `json:"cmd"`
	} `json:"procs"`
	Cells []struct {
		KernelID string `json:"kernel_id"`
		Source   string `json:"source"`
		Code     string `json:"code"`
	} `json:"cells"`
	RecentLogs []string `json:"recent_logs"`
	Files      []struct {
		Name  string `json:"name"`
		IsDir bool   `json:"is_dir"`
		Size  int64  `json:"size"`
	} `json:"files"`
	UptimeSec int64 `json:"uptime_sec"`
}

func parseColabWorkloadJSON(line string, dst *ColabWorkloadSnapshot, ownKernels map[string]bool) ([]string, bool) {
	idx := strings.Index(line, colabWorkloadPrefix)
	if idx < 0 {
		return nil, false
	}
	var parsed colabProbePayload
	if json.Unmarshal([]byte(strings.TrimSpace(line[idx+len(colabWorkloadPrefix):])), &parsed) != nil {
		return nil, false
	}
	applyProbeGPUTelemetry(dst, parsed)
	applyProbeProcsAndCells(dst, parsed, ownKernels)
	if len(parsed.Files) > 0 {
		dst.WorkspaceFiles = make([]ColabRemoteFile, 0, min(len(parsed.Files), maxColabWorkloadFiles))
		for _, f := range parsed.Files {
			if len(dst.WorkspaceFiles) >= maxColabWorkloadFiles {
				break
			}
			dst.WorkspaceFiles = append(dst.WorkspaceFiles, ColabRemoteFile{Name: f.Name, IsDir: f.IsDir, Size: f.Size})
		}
	}
	return parsed.RecentLogs, true
}

func applyProbeGPUTelemetry(dst *ColabWorkloadSnapshot, parsed colabProbePayload) {
	if name := strings.TrimSpace(parsed.GPU.Name); name != "" {
		dst.GPUName = name
	}
	if parsed.GPU.Total > 0 {
		dst.GPUUtilPct = parsed.GPU.Util
		dst.VRAMUsedMiB = parsed.GPU.Used
		dst.VRAMTotalMiB = parsed.GPU.Total
		dst.TempC = parsed.GPU.Temp
		dst.PowerW = strings.TrimSpace(parsed.GPU.Power)
	}
	if parsed.UptimeSec > 0 {
		dst.UptimeSec = parsed.UptimeSec
	}
	if parsed.Sys.RAMTotal > 0 {
		dst.RAMUsedMiB = parsed.Sys.RAMUsed
		dst.RAMTotalMiB = parsed.Sys.RAMTotal
	}
	if parsed.Sys.DiskTotalGB > 0 {
		dst.DiskUsedGB = parsed.Sys.DiskUsedGB
		dst.DiskTotalGB = parsed.Sys.DiskTotalGB
	}
}

func applyProbeProcsAndCells(dst *ColabWorkloadSnapshot, parsed colabProbePayload, ownKernels map[string]bool) {
	nbByKid := make(map[string]ColabRemoteNotebook, len(dst.Notebooks))
	for _, nb := range dst.Notebooks {
		if nb.KernelID != "" {
			nbByKid[nb.KernelID] = nb
		}
	}
	dst.Processes = make([]ColabRemoteProcess, 0, min(len(parsed.Procs), maxColabWorkloadProcs))
	for _, p := range parsed.Procs {
		if len(dst.Processes) >= maxColabWorkloadProcs {
			break
		}
		kid := strings.TrimSpace(p.KID)
		if kid == "" {
			if m := colabKernelFileRe.FindStringSubmatch(p.Cmd); len(m) == 2 && strings.Contains(p.Cmd, "colab_kernel_launcher") {
				kid = m[1]
			}
		}
		if kid != "" {
			if ownKernels[kid] {
				continue
			}
			nb, hasNB := nbByKid[kid]
			isBusy := hasNB && strings.EqualFold(nb.ExecutionState, "busy")
			if !isBusy && p.VRAM <= 0 {
				continue
			}
			label := "Notebook Python 内核"
			if hasNB && nb.Name != "" {
				label = nb.Name + " Python 内核"
			}
			shortKid := kid
			if len(shortKid) > 8 {
				shortKid = shortKid[:8]
			}
			dst.Processes = append(dst.Processes, ColabRemoteProcess{
				PID: p.PID, Elapsed: p.Elapsed, CPUPct: p.CPU, VRAMMiB: p.VRAM,
				Command: "[" + label + "] 正在执行单元格代码 (kernel " + shortKid + ")",
			})
			continue
		}
		dst.Processes = append(dst.Processes, ColabRemoteProcess{
			PID: p.PID, Elapsed: p.Elapsed, CPUPct: p.CPU, VRAMMiB: p.VRAM,
			Command: sanitizeColabWorkloadText(strings.TrimSpace(p.Cmd)),
		})
	}
	dst.ActiveCells = make([]ColabRemoteCellInput, 0, min(len(parsed.Cells), maxColabActiveCells))
	seenCode := map[string]bool{}
	for _, c := range parsed.Cells {
		code := truncateRunes(strings.TrimSpace(sanitizeColabWorkloadText(c.Code)), maxColabRemoteCellCodeRunes)
		if code == "" || seenCode[code] || len(dst.ActiveCells) >= maxColabActiveCells {
			continue
		}
		seenCode[code] = true
		nbName := ""
		if nb, ok := nbByKid[strings.TrimSpace(c.KernelID)]; ok {
			nbName = nb.Name
		}
		dst.ActiveCells = append(dst.ActiveCells, ColabRemoteCellInput{
			Notebook: nbName, KernelID: strings.TrimSpace(c.KernelID), Source: strings.TrimSpace(c.Source), Code: code,
		})
	}
}

func (m *colabRuntimeManager) probeRuntimeWorkload(
	ctx context.Context,
	g *googleClient,
	proxyRaw string,
	baseURL string,
	asgn colabAssignment,
	preferredKernelID string,
	managedKernelID string,
) (*ColabWorkloadSnapshot, string, []string, []jupyterKernelInfo) {
	ownKernels := map[string]bool{}
	if kid := strings.TrimSpace(preferredKernelID); kid != "" {
		ownKernels[kid] = true
	}
	if kid := strings.TrimSpace(managedKernelID); kid != "" {
		ownKernels[kid] = true
	}
	m.mu.Lock()
	cachedKid := m.inspectorKernels[asgn.Endpoint]
	m.mu.Unlock()
	if cachedKid != "" {
		ownKernels[cachedKid] = true
	}

	snap := &ColabWorkloadSnapshot{
		Endpoint:       asgn.Endpoint,
		Accelerator:    strings.ToUpper(strings.TrimSpace(asgn.Accelerator)),
		AttachURL:      buildColabDirectAttachURL(baseURL, asgn.Endpoint),
		Notebooks:      []ColabRemoteNotebook{},
		Processes:      []ColabRemoteProcess{},
		WorkspaceFiles: []ColabRemoteFile{},
		LiveOutputs:    []string{},
		InspectedAt:    time.Now().Unix(),
	}
	kernels := populateColabHTTPTelemetry(ctx, g, asgn.RuntimeProxyInfo.URL, asgn.RuntimeProxyInfo.Token, snap, ownKernels)

	kid := strings.TrimSpace(preferredKernelID)
	if kid == "" {
		kid = cachedKid
	}
	if kid == "" {
		bootCtx, bootCancel := context.WithTimeout(ctx, colabInspectProbeBootTimeout)
		created, err := ensureColabJupyterKernel(bootCtx, g, asgn.RuntimeProxyInfo.URL, asgn.RuntimeProxyInfo.Token)
		bootCancel()
		if err == nil {
			kid = created
			ownKernels[kid] = true
			m.mu.Lock()
			m.inspectorKernels[asgn.Endpoint] = kid
			m.mu.Unlock()
		}
	}
	if kid == "" {
		snap.ProbePartial = true
		return snap, "", nil, kernels
	}
	probeCtx, cancel := context.WithTimeout(ctx, colabInspectProbeTimeout)
	defer cancel()
	var (
		parsedOK   bool
		recentLogs []string
	)
	err := executeColabJupyterCode(probeCtx, proxyRaw, asgn.RuntimeProxyInfo.URL, asgn.RuntimeProxyInfo.Token, kid, colabWorkloadProbePy, func(line string) {
		if logs, ok := parseColabWorkloadJSON(line, snap, ownKernels); ok {
			parsedOK = true
			recentLogs = logs
		}
	})
	if err != nil && !parsedOK {
		snap.ProbePartial = true
		if preferredKernelID == "" {
			m.mu.Lock()
			delete(m.inspectorKernels, asgn.Endpoint)
			m.mu.Unlock()
		}
	}
	return snap, kid, recentLogs, kernels
}

func buildColabRuntimeItems(baseURL string, items []colabAssignment, managedEndpoint string) []ColabRuntimeItem {
	out := make([]ColabRuntimeItem, 0, len(items))
	for _, it := range items {
		if strings.TrimSpace(it.Endpoint) == "" {
			continue
		}
		out = append(out, ColabRuntimeItem{
			Endpoint:    it.Endpoint,
			Accelerator: strings.ToUpper(strings.TrimSpace(it.Accelerator)),
			AttachURL:   buildColabDirectAttachURL(baseURL, it.Endpoint),
			IsManaged:   managedEndpoint != "" && it.Endpoint == managedEndpoint,
		})
	}
	return out
}

func pickInspectAssignment(items []colabAssignment, managedEndpoint string) *colabAssignment {
	if managedEndpoint != "" {
		for i := range items {
			if items[i].Endpoint == managedEndpoint && items[i].RuntimeProxyInfo.URL != "" {
				return &items[i]
			}
		}
	}
	for i := range items {
		if items[i].Endpoint != "" && items[i].RuntimeProxyInfo.URL != "" {
			return &items[i]
		}
	}
	return nil
}

func (m *colabRuntimeManager) inspectAccountWorkload(ctx context.Context, accountID int64) (bool, ColabSessionView, error) {
	acc, st, g, accessToken, err := m.prepareAccountAuth(ctx, accountID)
	if err != nil {
		return false, ColabSessionView{}, err
	}
	cli := newColabTunnelClient(g)
	if _, _, err := m.app.syncAccountColabWithToken(ctx, g, acc, accessToken); err != nil {
		_ = err
	}
	items, err := cli.listAssignments(ctx, accessToken)
	if err != nil {
		return false, ColabSessionView{}, err
	}
	m.mu.Lock()
	var managedEndpoint, managedKid, preferredKid string
	var hasActiveLive bool
	if live := m.sessions[accountID]; live != nil {
		hasActiveLive = isColabSessionActiveStatus(live.status)
		managedEndpoint = live.endpoint
		managedKid = live.kernelID
		if live.status == colabStatusRunning {
			preferredKid = live.kernelID
		}
	}
	m.mu.Unlock()

	chosen := pickInspectAssignment(items, managedEndpoint)
	if chosen == nil {
		m.stopTailer(accountID)
		m.mu.Lock()
		delete(m.workloads, accountID)
		if live := m.sessions[accountID]; live != nil {
			live.workload = nil
		}
		m.mu.Unlock()
		m.clearDeadPersistedRuntime(accountID)
		return false, m.viewForAccount(acc), nil
	}
	if chosen.Endpoint != managedEndpoint {
		preferredKid = ""
	}

	proxyRaw := proxyFor(acc, st)
	snap, inspKid, recentLogs, kernels := m.probeRuntimeWorkload(ctx, g, proxyRaw, cli.baseURL, *chosen, preferredKid, managedKid)
	if !hasActiveLive {
		if reattachedKid := m.tryAutoReattachAfterRestart(g, acc, *chosen, snap, kernels, inspKid); reattachedKid != "" {
			managedEndpoint = chosen.Endpoint
			managedKid = reattachedKid
			snap.Notebooks = filterOutNotebookByKernel(snap.Notebooks, reattachedKid)
		}
	}
	snap.AllRuntimes = buildColabRuntimeItems(cli.baseURL, items, managedEndpoint)
	ownKernels := map[string]bool{}
	if managedKid != "" {
		ownKernels[managedKid] = true
	}
	if inspKid != "" {
		ownKernels[inspKid] = true
	}
	tailer, started := m.ensureEndpointBusyKernelTailer(accountID, proxyRaw, *chosen, snap, ownKernels, recentLogs)
	if tailer != nil && started {
		select {
		case <-tailer.firstDataCh:
		case <-time.After(colabTailerFirstDataWait):
		case <-ctx.Done():
		}
	}
	m.mu.Lock()
	m.workloads[accountID] = snap
	if live := m.sessions[accountID]; live != nil {
		live.workload = snap
		if live.attachURL == "" {
			live.attachURL = snap.AttachURL
		}
		if live.assignedGPU == "" && snap.GPUName != "" {
			live.assignedGPU = snap.GPUName
		}
	}
	m.mu.Unlock()
	return true, m.viewForAccount(acc), nil
}

func (m *colabRuntimeManager) viewForAccount(acc Account) ColabSessionView {
	cfg, err := m.app.store.GetColabSessionConfigByAccount(acc.ID)
	if err != nil {
		cfg = ColabSessionConfig{
			AccountID:     acc.ID,
			Name:          acc.Email + " A100",
			GPU:           colabGPUA100,
			HighRAM:       true,
			MountDrive:    true,
			CheckpointDir: defaultColabCheckpointDir,
			AutoResume:    true,
		}
	}
	return m.viewFor(acc, cfg)
}

func (m *colabRuntimeManager) refreshLiveWorkload(ctx context.Context, live *colabLiveSession, st *colabLoopSessionState) {
	st.mu.Lock()
	proxyRaw := st.proxyRaw
	g := st.g
	cli := st.cli
	accessToken := st.accessToken
	asgn := st.assignment
	kid := st.kernelID
	st.mu.Unlock()
	if asgn.Endpoint == "" || asgn.RuntimeProxyInfo.URL == "" {
		return
	}
	snap, inspKid, recentLogs, _ := m.probeRuntimeWorkload(ctx, g, proxyRaw, cli.baseURL, asgn, kid, kid)
	if items, err := cli.listAssignments(ctx, accessToken); err == nil {
		snap.AllRuntimes = buildColabRuntimeItems(cli.baseURL, items, asgn.Endpoint)
	}
	ownKernels := map[string]bool{}
	if kid != "" {
		ownKernels[kid] = true
	}
	if inspKid != "" {
		ownKernels[inspKid] = true
	}
	_, _ = m.ensureEndpointBusyKernelTailer(live.cfg.AccountID, proxyRaw, asgn, snap, ownKernels, recentLogs)
	m.mu.Lock()
	m.workloads[live.cfg.AccountID] = snap
	live.workload = snap
	if snap.GPUName != "" && live.assignedGPU == "" {
		live.assignedGPU = snap.GPUName
	}
	live.updatedAt = time.Now().Unix()
	m.mu.Unlock()
}

func (a *App) inspectColabSessionHandler(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), colabInspectHTTPTimeout)
	defer cancel()
	hasRuntime, view, err := a.colabManager().inspectAccountWorkload(ctx, accountID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"has_runtime": hasRuntime,
		"session":     view,
	})
}

func (m *colabRuntimeManager) releaseSpecificEndpoint(ctx context.Context, accountID int64, endpoint string) (ColabSessionView, error) {
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		return ColabSessionView{}, errors.New("缺少要释放的云端实例 ID")
	}
	m.mu.Lock()
	live := m.sessions[accountID]
	isManaged := live != nil && live.endpoint == ep
	m.mu.Unlock()
	if isManaged {
		return m.stopSession(accountID, true)
	}
	acc, _, g, accessToken, err := m.prepareAccountAuth(ctx, accountID)
	if err != nil {
		return ColabSessionView{}, err
	}
	m.stopTailerForEndpoint(accountID, ep)
	cli := newColabTunnelClient(g)
	if err := cli.unassignRuntime(ctx, accessToken, ep); err != nil {
		return ColabSessionView{}, err
	}
	m.mu.Lock()
	delete(m.inspectorKernels, ep)
	if live := m.sessions[accountID]; live != nil {
		delete(live.excludeEndpoints, ep)
		m.appendLogLocked(live, "已单独释放并停表旧实例："+ep)
	}
	m.mu.Unlock()
	_, view, inspectErr := m.inspectAccountWorkload(ctx, accountID)
	if inspectErr != nil {
		view = m.viewForAccount(acc)
	}
	m.app.logEvent(acc.ID, acc.Email, eventColab, levelInfo, "已单独释放并停表旧 Colab 实例", ep)
	return view, nil
}

func (a *App) releaseColabRuntimeEndpointHandler(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req struct {
		Endpoint string `json:"endpoint"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(req.Endpoint) == "" {
		writeErr(w, errors.New("缺少要释放的云端实例 ID"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), colabStopTimeout)
	defer cancel()
	view, err := a.colabManager().releaseSpecificEndpoint(ctx, accountID, req.Endpoint)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (m *colabRuntimeManager) switchManagedRuntime(ctx context.Context, accountID int64, endpoint string) (ColabSessionView, error) {
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		return ColabSessionView{}, errors.New("缺少要切换的云端实例 ID")
	}
	m.mu.Lock()
	live := m.sessions[accountID]
	if live != nil && live.status == colabStatusExecuting {
		m.mu.Unlock()
		return ColabSessionView{}, errors.New("当前实例正在执行单元格，请先中断或等待完成后再切换实例")
	}
	alreadySame := live != nil && live.endpoint == ep && live.status == colabStatusRunning
	var sameView ColabSessionView
	if alreadySame {
		sameView = m.snapshotLocked(live)
	}
	m.mu.Unlock()
	if alreadySame {
		return sameView, nil
	}

	acc, _, g, accessToken, err := m.prepareAccountAuth(ctx, accountID)
	if err != nil {
		return ColabSessionView{}, err
	}
	cli := newColabTunnelClient(g)
	items, err := cli.listAssignments(ctx, accessToken)
	if err != nil {
		return ColabSessionView{}, err
	}
	found := false
	for _, it := range items {
		if it.Endpoint == ep && it.RuntimeProxyInfo.URL != "" {
			found = true
			break
		}
	}
	if !found {
		return ColabSessionView{}, errors.New("未找到该云端实例，可能已被 Google 回收或释放")
	}
	cfg, cfgErr := m.app.store.GetColabSessionConfigByAccount(accountID)
	if cfgErr != nil {
		cfg = ColabSessionConfig{
			AccountID: acc.ID, Name: acc.Email + " A100", GPU: colabGPUA100,
			HighRAM: true, MountDrive: true, CheckpointDir: defaultColabCheckpointDir, AutoResume: true,
		}
	}
	view := m.startSessionOnEndpoint(acc, cfg, ep)
	m.app.logEvent(acc.ID, acc.Email, eventColab, levelInfo, "已切换工作台单元格绑定实例", ep)
	return view, nil
}

func (a *App) switchColabRuntimeEndpointHandler(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req struct {
		Endpoint string `json:"endpoint"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(req.Endpoint) == "" {
		writeErr(w, errors.New("缺少要切换的云端实例 ID"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), colabInspectHTTPTimeout)
	defer cancel()
	view, err := a.colabManager().switchManagedRuntime(ctx, accountID, req.Endpoint)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}
