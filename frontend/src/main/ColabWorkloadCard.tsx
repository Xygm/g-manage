import {
  Activity, ArrowRightLeft, ChevronDown, ChevronRight, Clock, Copy, Cpu, ExternalLink, FileCode2, Folder, Plus,
  Radio, RefreshCw, Server, Terminal, Trash2,
} from "lucide-react";
import { useRef, useState } from "react";
import { copyPlain } from "../lib/app";
import type {
  ColabRemoteCellInput, ColabRemoteFile, ColabRemoteNotebook, ColabRemoteProcess, ColabRuntimeItem,
  ColabWorkloadSnapshot,
} from "../lib/types";
import { Button, IconButton, cx } from "../ui/button";
import { ConfirmPop } from "../ui/overlay";
import { fmtMemGiB, FollowBottomButton, useAutoFollowLogScroll } from "./ColabRuntimeBars";

const VRAM_WARN_RATIO = 0.75;
const VRAM_DANGER_RATIO = 0.92;
const COLAB_HARD_LIMIT_SEC = 24 * 3600;
const UPTIME_WARN_SEC = 20 * 3600;
const UPTIME_DANGER_SEC = 23 * 3600;

function fmtDurationHM(sec: number): string {
  if (sec < 60) return "<1m";
  const h = Math.floor(sec / 3600);
  const m = Math.floor((sec % 3600) / 60);
  if (h > 0) return `${h}h${String(m).padStart(2, "0")}m`;
  return `${m}m`;
}

function fmtBytes(n?: number): string {
  if (!n || n <= 0) return "";
  if (n >= 1024 * 1024 * 1024) return `${(n / (1024 * 1024 * 1024)).toFixed(1)} GB`;
  if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`;
  if (n >= 1024) return `${Math.round(n / 1024)} KB`;
  return `${n} B`;
}

function fmtInspectTime(unixSec: number): string {
  if (!unixSec) return "";
  const d = new Date(unixSec * 1000);
  const pad = (v: number) => String(v).padStart(2, "0");
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

function WorkloadMeterBar({ label, used, total }: { label: string; used: number; total: number }) {
  if (total <= 0) return null;
  const ratio = Math.max(0, Math.min(1, used / total));
  const tone = ratio >= VRAM_DANGER_RATIO ? "bg-danger-dot" : ratio >= VRAM_WARN_RATIO ? "bg-warn-dot" : "bg-accent";
  return (
    <span
      role="meter"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={total}
      aria-valuenow={used}
      className="relative inline-block h-[4.5px] w-16 overflow-hidden rounded-full bg-fill align-middle"
    >
      <span
        style={{ transform: `scaleX(${Math.max(ratio, used > 0 ? 0.03 : 0)})` }}
        className={cx("absolute inset-y-0 left-0 w-full origin-left rounded-full transition-transform duration-[280ms] ease-[var(--ease-out)]", tone)}
      />
    </span>
  );
}

function WorkloadResourceStrip({ workload }: { workload: ColabWorkloadSnapshot }) {
  const hasVram = workload.vram_total_mib > 0;
  const hasRam = (workload.ram_total_mib ?? 0) > 0;
  const hasDisk = (workload.disk_total_gb ?? 0) > 0;
  if (!hasVram && !hasRam && !hasDisk) return null;
  return (
    <>
      {hasVram && (
        <span className="inline-flex items-center gap-1.5 font-mono text-2xs tnum text-ink-2">
          <WorkloadMeterBar label="GPU 显存使用率" used={workload.vram_used_mib} total={workload.vram_total_mib} />
          <span>显存 {workload.vram_used_mib.toLocaleString("en-US")} / {workload.vram_total_mib.toLocaleString("en-US")} MiB</span>
          <span>· GPU {workload.gpu_util_pct}%</span>
          {workload.temp_c ? <span>· {workload.temp_c}°C</span> : null}
        </span>
      )}
      {hasRam && (
        <span className="inline-flex items-center gap-1.5 font-mono text-2xs tnum text-ink-2">
          <WorkloadMeterBar label="系统内存使用率" used={workload.ram_used_mib ?? 0} total={workload.ram_total_mib ?? 0} />
          <span>内存 {fmtMemGiB(workload.ram_used_mib ?? 0)} / {fmtMemGiB(workload.ram_total_mib ?? 0)}</span>
        </span>
      )}
      {hasDisk && (
        <span className="font-mono text-2xs tnum text-ink-3">
          磁盘 {workload.disk_used_gb ?? 0} / {workload.disk_total_gb} GB
        </span>
      )}
    </>
  );
}

function WorkloadNotebooksSection({ notebooks }: { notebooks: readonly ColabRemoteNotebook[] }) {
  if (notebooks.length === 0) return null;
  return (
    <div className="flex flex-col gap-1">
      <div className="flex items-center gap-1 text-2xs font-medium text-ink-3">
        <FileCode2 size={11} />
        <span>当前打开的网页 Notebook 会话</span>
      </div>
      <div className="flex flex-wrap gap-1.5">
        {notebooks.map((nb) => {
          const busy = nb.execution_state.toLowerCase() === "busy";
          return (
            <div
              key={`${nb.kernel_id}-${nb.name}`}
              className="inline-flex items-center gap-1.5 rounded-[7px] bg-surface px-2 py-1 text-xs shadow-[inset_0_0_0_0.5px_var(--line-strong)]"
            >
              <span className={cx("size-1.5 rounded-full", busy ? "bg-accent breathe" : "bg-ok-dot")} />
              <span className="font-medium text-ink">{nb.name || "未命名 Notebook"}</span>
              <span className={cx("rounded-[4px] px-1.5 py-0.5 text-2xs font-medium", busy ? "bg-accent-soft text-accent" : "bg-ok-soft text-ok")}>
                {busy ? "执行中" : nb.execution_state || "空闲"}
              </span>
              <span className="font-mono text-2xs tnum text-ink-3">
                {nb.connections > 0 ? `${nb.connections} 连接 · ` : ""}{nb.kernel_id.slice(0, 8)}
              </span>
            </div>
          );
        })}
      </div>
    </div>
  );
}

const CELL_SOURCE_LABEL: Record<string, string> = {
  iopub: "实时捕获",
  subprocess: "正在执行命令",
  history: "最近单元格输入",
};

function WorkloadActiveCellsSection({ cells }: { cells: readonly ColabRemoteCellInput[] }) {
  if (cells.length === 0) return null;
  return (
    <div className="flex flex-col gap-1">
      <div className="flex items-center gap-1 text-2xs font-medium text-ink-3">
        <FileCode2 size={11} />
        <span className="tnum">正在运行 / 最近执行的单元格输入（{cells.length}）</span>
      </div>
      <div className="flex flex-col gap-1.5">
        {cells.map((cell, i) => {
          const srcLabel = CELL_SOURCE_LABEL[cell.source ?? ""] ?? "运行输入";
          return (
            <div key={i} className="flex flex-col gap-1 rounded-[8px] bg-surface p-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
              <div className="flex items-center justify-between gap-2">
                <div className="flex flex-wrap items-center gap-1.5 text-2xs">
                  <span className="rounded-[4px] bg-accent-soft px-1.5 py-0.5 font-medium text-accent">{srcLabel}</span>
                  {cell.notebook && <span className="font-medium text-ink">{cell.notebook}</span>}
                  {cell.kernel_id && <span className="font-mono tnum text-ink-3">{cell.kernel_id.slice(0, 8)}</span>}
                </div>
                <IconButton icon={Copy} size="xs" label="复制单元格代码" onClick={() => void copyPlain(cell.code, "已复制单元格代码")} />
              </div>
              <pre className="selectable max-h-32 overflow-y-auto thin-scroll rounded-[6px] bg-tray-deep px-2.5 py-1.5 font-mono text-xs leading-relaxed text-ink whitespace-pre-wrap break-all">
                {cell.code}
              </pre>
            </div>
          );
        })}
      </div>
    </div>
  );
}

function WorkloadProcessesSection({
  processes,
  probePartial,
  hasBusyNotebook,
}: {
  processes: readonly ColabRemoteProcess[];
  probePartial: boolean;
  hasBusyNotebook: boolean;
}) {
  const emptyHint = probePartial
    ? "内核进程探针冷启动中，稍候点「刷新实况」可补齐进程明细"
    : hasBusyNotebook
      ? "当前代码直接在网页 Notebook Python 内核内运行（无额外外部子进程）"
      : "当前未检测到用户业务后台进程（GPU 空闲待命）";
  return (
    <div className="flex flex-col gap-1">
      <div className="flex items-center gap-1 text-2xs font-medium text-ink-3">
        <Activity size={11} />
        <span className="tnum">正在运行的任务进程（{processes.length}）</span>
      </div>
      {processes.length === 0 ? (
        <div className="rounded-[7px] bg-surface px-2.5 py-1.5 text-xs text-ink-3 shadow-[inset_0_0_0_0.5px_var(--line)]">
          {emptyHint}
        </div>
      ) : (
        <div className="flex flex-col gap-1">
          {processes.map((p) => (
            <div
              key={p.pid}
              className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5 rounded-[7px] bg-surface px-2.5 py-1.5 shadow-[inset_0_0_0_0.5px_var(--line)]"
            >
              <span className="shrink-0 font-mono text-2xs font-semibold tnum text-ink-2">PID {p.pid}</span>
              {p.vram_mib && p.vram_mib > 0 ? (
                <span className="shrink-0 rounded-[4px] bg-accent-soft px-1.5 py-0.5 font-mono text-2xs font-medium tnum text-accent">
                  显存 {p.vram_mib.toLocaleString("en-US")} MiB
                </span>
              ) : null}
              {p.elapsed ? <span className="shrink-0 font-mono text-2xs tnum text-ink-3">已跑 {p.elapsed}</span> : null}
              <code className="selectable min-w-0 flex-1 break-all font-mono text-xs text-ink">{p.command}</code>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

function WorkloadFilesSection({ files }: { files: readonly ColabRemoteFile[] }) {
  if (files.length === 0) return null;
  return (
    <div className="flex flex-col gap-1">
      <div className="flex items-center gap-1 text-2xs font-medium text-ink-3">
        <Folder size={11} />
        <span>云端 /content 工作目录</span>
      </div>
      <div className="flex flex-wrap gap-1">
        {files.map((f) => (
          <span
            key={f.name}
            className="inline-flex items-center gap-1 rounded-[6px] bg-surface px-2 py-0.5 font-mono text-2xs text-ink-2 shadow-[inset_0_0_0_0.5px_var(--line)]"
          >
            <span>{f.is_dir ? `${f.name}/` : f.name}</span>
            {!f.is_dir && f.size ? <span className="tnum text-ink-3">{fmtBytes(f.size)}</span> : null}
          </span>
        ))}
      </div>
    </div>
  );
}

function WorkloadLiveOutputsSection({
  lines,
  busyNotebookName,
}: {
  lines: readonly string[];
  busyNotebookName?: string;
}) {
  const { boxRef, isAtBottom, onScroll, scrollToBottom } = useAutoFollowLogScroll<HTMLDivElement>(lines, true);
  if (lines.length === 0 && !busyNotebookName) return null;
  return (
    <div className="flex flex-col gap-1">
      <div className="flex items-center justify-between gap-2 text-2xs font-medium text-ink-3">
        <span className="inline-flex items-center gap-1.5">
          <Terminal size={11} />
          <span className="tnum">网页会话实时输出流（{lines.length} 行）</span>
          {busyNotebookName && (
            <span className="inline-flex items-center gap-1 rounded-[4px] bg-accent-soft px-1.5 py-0.5 text-2xs text-accent">
              <span className="size-1.5 rounded-full bg-accent breathe" />
              <span>监听 {busyNotebookName}</span>
            </span>
          )}
        </span>
        {lines.length > 0 && (
          <div className="flex items-center gap-1.5">
            <FollowBottomButton visible={!isAtBottom} onClick={scrollToBottom} />
            <IconButton icon={Copy} size="xs" label="复制实时输出" onClick={() => void copyPlain(lines.join("\n"), "已复制实时输出")} />
          </div>
        )}
      </div>
      {lines.length === 0 ? (
        <div className="rounded-[8px] bg-tray-deep px-2.5 py-2 font-mono text-xs leading-relaxed text-ink-3 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
          已挂载 {busyNotebookName} 只读实时输出通道，正在等待新日志输出…（接入前浏览器已打印的旧日志仅保存在网页端，后续新产生的 stdout / stderr 将在此每 2.5s 自动滚动）
        </div>
      ) : (
        <div
          ref={boxRef}
          onScroll={onScroll}
          className="max-h-48 overflow-y-auto thin-scroll rounded-[8px] bg-tray-deep p-2 font-mono text-xs leading-relaxed text-ink shadow-[inset_0_0_0_0.5px_var(--line-strong)]"
        >
          {lines.map((ln, i) => (
            <div key={i} className="selectable break-all whitespace-pre-wrap">{ln}</div>
          ))}
        </div>
      )}
    </div>
  );
}

function WorkloadUptimeBadge({ uptimeSec }: { uptimeSec?: number }) {
  if (!uptimeSec || uptimeSec <= 0) return null;
  const leftSec = Math.max(0, COLAB_HARD_LIMIT_SEC - uptimeSec);
  const danger = uptimeSec >= UPTIME_DANGER_SEC;
  const warn = !danger && uptimeSec >= UPTIME_WARN_SEC;
  const tone = danger
    ? "bg-danger-soft text-danger"
    : warn
      ? "bg-warn-soft text-warn"
      : "bg-surface text-ink-2 shadow-[inset_0_0_0_0.5px_var(--line)]";
  const label = danger
    ? `已运行 ${fmtDurationHM(uptimeSec)} · 距 24h 回收仅剩 ${leftSec > 0 ? fmtDurationHM(leftSec) : "随时回收"}`
    : warn
      ? `已运行 ${fmtDurationHM(uptimeSec)} · 距 24h 回收约剩 ${fmtDurationHM(leftSec)}`
      : `已运行 ${fmtDurationHM(uptimeSec)}`;
  return (
    <span className={cx("inline-flex items-center gap-1 rounded-[5px] px-1.5 py-0.5 font-mono text-2xs font-medium tnum", tone)}>
      <Clock size={10} />
      <span>{label}</span>
    </span>
  );
}

function WorkloadMultiRuntimeRow({
  item,
  isExecuting,
  busySwitch,
  onSwitchEndpoint,
  onOpenBrowser,
  onReleaseEndpoint,
}: {
  item: ColabRuntimeItem;
  isExecuting: boolean;
  busySwitch: boolean;
  onSwitchEndpoint: (endpoint: string) => void;
  onOpenBrowser: (endpoint: string) => void;
  onReleaseEndpoint: (endpoint: string) => Promise<void>;
}) {
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [busyRelease, setBusyRelease] = useState(false);
  const releaseBtnRef = useRef<HTMLButtonElement>(null);

  const confirmRelease = async () => {
    setBusyRelease(true);
    try {
      await onReleaseEndpoint(item.endpoint);
    } finally {
      setBusyRelease(false);
    }
  };

  return (
    <div className="flex flex-wrap items-center justify-between gap-2 rounded-[7px] bg-surface px-2.5 py-1.5 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <div className="flex min-w-0 flex-wrap items-center gap-1.5">
        <span
          className={cx(
            "rounded-[4px] px-1.5 py-0.5 text-2xs font-medium",
            item.is_managed ? "bg-ok-soft text-ok" : "bg-warn-soft text-warn",
          )}
        >
          {item.is_managed ? "当前单元格绑定" : "并存其他实例"}
        </span>
        {item.accelerator && (
          <span className="rounded-[4px] bg-fill px-1.5 py-0.5 font-mono text-2xs font-medium text-ink-2">
            {item.accelerator}
          </span>
        )}
        <code className="selectable truncate font-mono text-xs text-ink">{item.endpoint}</code>
      </div>
      <div className="flex shrink-0 items-center gap-1">
        {!item.is_managed && (
          <Button
            size="xs"
            variant="secondary"
            icon={ArrowRightLeft}
            busy={busySwitch}
            disabled={isExecuting}
            onClick={() => onSwitchEndpoint(item.endpoint)}
          >
            切换此卡执行
          </Button>
        )}
        {item.attach_url && (
          <Button size="xs" variant="ghost" icon={ExternalLink} onClick={() => onOpenBrowser(item.endpoint)}>
            浏览器打开
          </Button>
        )}
        {!item.is_managed && (
          <>
            <Button
              ref={releaseBtnRef}
              size="xs"
              variant="danger"
              icon={Trash2}
              busy={busyRelease}
              onClick={() => setConfirmOpen(true)}
            >
              单独释放停表
            </Button>
            <ConfirmPop
              open={confirmOpen}
              onClose={() => setConfirmOpen(false)}
              anchor={releaseBtnRef}
              title={`仅销毁实例 ${item.endpoint} 并停表？（保留当前绑定实例不受影响）`}
              confirmLabel="释放该旧卡"
              danger
              onConfirm={confirmRelease}
            />
          </>
        )}
      </div>
    </div>
  );
}

function WorkloadRuntimesSection({
  runtimes,
  isExecuting,
  busySwitch,
  onSwitchEndpoint,
  onOpenBrowser,
  onReleaseEndpoint,
}: {
  runtimes: readonly ColabRuntimeItem[];
  isExecuting: boolean;
  busySwitch: boolean;
  onSwitchEndpoint: (endpoint: string) => void;
  onOpenBrowser: (endpoint: string) => void;
  onReleaseEndpoint: (endpoint: string) => Promise<void>;
}) {
  if (runtimes.length <= 1) return null;
  return (
    <div className="flex flex-col gap-1">
      <div className="flex items-center gap-1 text-2xs font-medium text-warn">
        <Server size={11} />
        <span className="tnum">该账号并行运行实例（{runtimes.length} 台 · 叠加计费中，可一键切换绑定或单独释放旧卡）</span>
      </div>
      <div className="flex flex-col gap-1">
        {runtimes.map((item) => (
          <WorkloadMultiRuntimeRow
            key={item.endpoint}
            item={item}
            isExecuting={isExecuting}
            busySwitch={busySwitch}
            onSwitchEndpoint={onSwitchEndpoint}
            onOpenBrowser={onOpenBrowser}
            onReleaseEndpoint={onReleaseEndpoint}
          />
        ))}
      </div>
    </div>
  );
}

interface ColabWorkloadCardProps {
  workload: ColabWorkloadSnapshot;
  sessionActive: boolean;
  isExecuting: boolean;
  unsafeAny: boolean;
  busyInspect: boolean;
  busyMonitor: boolean;
  busyFreshNew: boolean;
  busySwitch: boolean;
  onRefresh: () => void;
  onMonitorOnly: () => void;
  onStartFreshNew: () => void;
  onSwitchEndpoint: (endpoint: string) => void;
  onOpenBrowser: (endpoint?: string) => void;
  onReleaseEndpoint: (endpoint: string) => Promise<void>;
}

function WorkloadCardHeader({
  workload,
  collapsed,
  sessionActive,
  isExecuting,
  unsafeAny,
  busyInspect,
  busyMonitor,
  busyFreshNew,
  onToggleCollapse,
  onRefresh,
  onMonitorOnly,
  onStartFreshNew,
  onOpenBrowser,
}: Omit<ColabWorkloadCardProps, "onReleaseEndpoint" | "onSwitchEndpoint" | "busySwitch"> & {
  collapsed: boolean;
  onToggleCollapse: () => void;
}) {
  const gpuTitle = workload.gpu_name || workload.accelerator || "GPU";
  return (
    <div className="flex flex-wrap items-center justify-between gap-2">
      <button
        type="button"
        onClick={onToggleCollapse}
        className="inline-flex min-w-0 flex-wrap items-center gap-2 text-left"
      >
        {collapsed ? <ChevronRight size={13} className="text-ink-3" /> : <ChevronDown size={13} className="text-ink-3" />}
        <span className="inline-flex items-center gap-1.5 rounded-[5px] bg-ok-soft px-1.5 py-0.5 text-2xs font-medium text-ok">
          <Cpu size={11} />
          <span>云端运行实况</span>
        </span>
        <span className="font-mono text-xs font-medium text-ink">{gpuTitle}</span>
        <WorkloadUptimeBadge uptimeSec={workload.uptime_sec} />
        <WorkloadResourceStrip workload={workload} />
        <span className="font-mono text-2xs tnum text-ink-3">
          {workload.endpoint}
          {workload.inspected_at ? ` · ${fmtInspectTime(workload.inspected_at)}` : ""}
        </span>
      </button>
      <div className="flex shrink-0 flex-wrap items-center gap-1.5">
        {!sessionActive && (
          <Button size="xs" variant="secondary" icon={Radio} busy={busyMonitor} onClick={onMonitorOnly}>
            接管监控（不重跑）
          </Button>
        )}
        <Button
          size="xs"
          variant="secondary"
          icon={Plus}
          busy={busyFreshNew}
          disabled={isExecuting || unsafeAny}
          onClick={onStartFreshNew}
        >
          同号另开新卡
        </Button>
        {workload.attach_url && (
          <Button size="xs" variant="ghost" icon={ExternalLink} onClick={() => onOpenBrowser(workload.endpoint)}>
            浏览器接管
          </Button>
        )}
        <Button size="xs" variant="ghost" icon={RefreshCw} busy={busyInspect} onClick={onRefresh}>
          刷新实况
        </Button>
      </div>
    </div>
  );
}

/** 展示当前账号云端 Colab GPU 实例正在跑的真实内容（24h 倒计时、显存与高内存、并行多实例切换、网页 Notebook、运行输入、业务进程、/content 文件与实时输出流）。 */
export function ColabWorkloadCard(props: ColabWorkloadCardProps) {
  const [collapsed, setCollapsed] = useState(false);
  const { workload, isExecuting, busySwitch, onSwitchEndpoint, onOpenBrowser, onReleaseEndpoint } = props;
  const busyNb = (workload.notebooks ?? []).find((n) => n.execution_state.toLowerCase() === "busy");

  return (
    <div className="flex flex-col gap-2 rounded-[12px] bg-surface-2 p-3 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <WorkloadCardHeader {...props} collapsed={collapsed} onToggleCollapse={() => setCollapsed((v) => !v)} />
      {!collapsed && (
        <div className="flex flex-col gap-2.5 pt-0.5">
          <WorkloadRuntimesSection
            runtimes={workload.all_runtimes ?? []}
            isExecuting={isExecuting}
            busySwitch={busySwitch}
            onSwitchEndpoint={onSwitchEndpoint}
            onOpenBrowser={(ep) => onOpenBrowser(ep)}
            onReleaseEndpoint={onReleaseEndpoint}
          />
          <WorkloadNotebooksSection notebooks={workload.notebooks ?? []} />
          <WorkloadActiveCellsSection cells={workload.active_cells ?? []} />
          <WorkloadProcessesSection
            processes={workload.processes ?? []}
            probePartial={Boolean(workload.probe_partial)}
            hasBusyNotebook={Boolean(busyNb)}
          />
          <WorkloadFilesSection files={workload.workspace_files ?? []} />
          <WorkloadLiveOutputsSection lines={workload.live_outputs ?? []} busyNotebookName={busyNb?.name} />
        </div>
      )}
    </div>
  );
}
