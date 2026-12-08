import {
  AlertTriangle, ArrowDown, ArrowUp, ChevronDown, ChevronRight, Copy, Download, ExternalLink, FileCode2,
  FolderOpen, KeyRound, Play, Plug, Plus, Radar, Save, Sparkles, Square, Terminal, Trash2, Upload,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState, type DragEvent, type KeyboardEvent } from "react";
import {
  app, closeColabNotebookSheet, copyPlain, inspectColabRuntime, interruptColabSession, isColabSessionActive,
  openColabSessionBrowser, openColabWorkspace, releaseColabRuntimeEndpoint, runColabCell, saveColabCells,
  startColabSession, stopColabSession, submitColabSessionInput, switchColabRuntimeEndpoint, visibleAccounts,
} from "../lib/app";
import {
  buildLocalIpynbJson, COLAB_GPU_OPTIONS, COLAB_MULTI_CELL_TEMPLATE, detectUnsafeColabSnippet, formatColabRuntimeEst,
  hasColabGPU, parseIpynbToNotebook, pickBestColabAccount,
} from "../lib/colab";
import { useStore } from "../lib/store";
import { errText, toast } from "../lib/toast";
import type {
  Account, ColabCellSpec, ColabCellView, ColabGpuType, ColabPendingInput, ColabSessionView,
} from "../lib/types";
import { Button, IconButton, cx } from "../ui/button";
import { Switch } from "../ui/form";
import { ConfirmPop, Sheet } from "../ui/overlay";
import {
  CellStdinPromptBar, fmtMemGiB, FollowBottomButton, NotebookTargetRuntimeBar, useAutoFollowLogScroll,
} from "./ColabRuntimeBars";
import { ColabWorkloadCard } from "./ColabWorkloadCard";

const MAX_CKPT_DIR = 64;

function asGpu(raw?: string): ColabGpuType {
  const up = (raw ?? "A100").trim().toUpperCase();
  return (COLAB_GPU_OPTIONS as readonly string[]).includes(up) ? (up as ColabGpuType) : "A100";
}

export function makeCellId(): string {
  return `cell-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;
}

function defaultCells(session: ColabSessionView | null, allSessions?: readonly ColabSessionView[]): ColabCellSpec[] {
  if (session?.cells && session.cells.length > 0) {
    return session.cells.map((c) => ({ id: c.id, title: c.title, code: c.code }));
  }
  if (session?.startup_code?.trim()) {
    return [{ id: "cell-1", title: "单元格 1", code: session.startup_code }];
  }
  const latest = allSessions?.find((s) => s.cells && s.cells.length > 0);
  if (latest?.cells && latest.cells.length > 0) {
    return latest.cells.map((c) => ({ id: c.id, title: c.title, code: c.code }));
  }
  return COLAB_MULTI_CELL_TEMPLATE.map((c) => ({ ...c }));
}

function fmtElapsed(ms?: number): string {
  if (!ms || ms <= 0) return "";
  if (ms < 1000) return `${ms}ms`;
  return `${(ms / 1000).toFixed(1)}s`;
}

export function downloadTextFile(filename: string, content: string) {
  const blob = new Blob([content], { type: "application/x-ipynb+json;charset=utf-8" });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename.endsWith(".ipynb") ? filename : `${filename}.ipynb`;
  document.body.appendChild(a);
  a.click();
  a.remove();
  URL.revokeObjectURL(url);
}

/** 带显式 /content/drive/MyDrive/ 路径前缀的云盘断点目录输入框，避免裸框令人疑惑。 */
export function DriveCheckpointInput({
  value,
  onChange,
  compact,
}: {
  value: string;
  onChange: (next: string) => void;
  compact?: boolean;
}) {
  return (
    <div className="flex flex-col gap-1">
      <div className="flex items-center justify-between gap-2">
        <span className="text-2xs font-medium text-ink-2">Google Drive 断点存档目录</span>
        {!compact && <span className="text-2xs text-ink-3">断线重连后自动从该目录恢复 Checkpoint</span>}
      </div>
      <div className="flex h-7 items-center overflow-hidden rounded-[6px] bg-surface shadow-[inset_0_0_0_0.5px_var(--line-strong)] focus-within:shadow-[0_0_0_1px_var(--accent)]">
        <span className="shrink-0 bg-fill px-2 py-1 font-mono text-2xs text-ink-3 select-none">
          /content/drive/MyDrive/
        </span>
        <input
          value={value}
          maxLength={MAX_CKPT_DIR}
          onChange={(e) => onChange(e.target.value)}
          placeholder="colab_checkpoints"
          className="h-full min-w-0 flex-1 bg-transparent px-2 font-mono text-2xs text-ink outline-none placeholder:text-ink-3"
        />
      </div>
      {compact && (
        <span className="text-2xs text-ink-3">模型断点与日志将存入你 Google 云盘的该文件夹，断线换卡不丢进度</span>
      )}
    </div>
  );
}

interface CellOutputPaneProps {
  outputs: readonly string[];
  images?: readonly string[];
  error?: string;
  isRunning?: boolean;
  collapsed: boolean;
  onToggle: () => void;
}

function CellOutputPane({ outputs, images, error, isRunning, collapsed, onToggle }: CellOutputPaneProps) {
  const { boxRef, isAtBottom, onScroll, scrollToBottom } = useAutoFollowLogScroll<HTMLPreElement>(outputs, !collapsed);
  if (outputs.length === 0 && !images?.length && !error && !isRunning) return null;

  return (
    <div className="border-t border-line bg-surface px-3 py-2">
      <div className="flex items-center justify-between gap-2">
        <button
          type="button"
          onClick={onToggle}
          className="inline-flex items-center gap-1 text-2xs font-medium text-ink-2 hover:text-ink"
        >
          {collapsed ? <ChevronRight size={12} /> : <ChevronDown size={12} />}
          <span>运行输出</span>
          <span className="tnum text-ink-3">
            · {outputs.length} 行{images?.length ? ` · ${images.length} 张图` : ""}
          </span>
        </button>
        {outputs.length > 0 && (
          <div className="flex items-center gap-1.5">
            <FollowBottomButton visible={!collapsed && !isAtBottom} onClick={scrollToBottom} />
            <IconButton
              icon={Copy}
              size="xs"
              label="复制该单元格全部输出"
              onClick={() => void copyPlain(outputs.join("\n"), "已复制单元格输出")}
            />
          </div>
        )}
      </div>
      {!collapsed && (
        <div className="mt-1.5 flex flex-col gap-2">
          {error && (
            <div className="rounded-[7px] bg-danger-soft px-2.5 py-1.5 font-mono text-2xs text-danger">
              {error}
            </div>
          )}
          {outputs.length > 0 ? (
            <pre
              ref={boxRef}
              onScroll={onScroll}
              className="max-h-72 overflow-y-auto thin-scroll rounded-[8px] bg-tray-deep px-3 py-2 font-mono text-xs leading-relaxed text-ink shadow-[inset_0_0_0_0.5px_var(--line-strong)] whitespace-pre-wrap break-words selectable"
            >
              {outputs.join("\n")}
            </pre>
          ) : isRunning && !images?.length && !error ? (
            <div className="rounded-[8px] bg-tray-deep px-3 py-2 font-mono text-xs text-ink-3 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
              云端内核正在执行此单元格，等待新日志输出…
            </div>
          ) : null}
          {images && images.length > 0 && (
            <div className="flex flex-wrap gap-2">
              {images.map((src, i) => (
                <img
                  key={i}
                  src={src}
                  alt={`单元格输出图表 ${i + 1}`}
                  className="max-h-80 max-w-full rounded-[8px] bg-surface shadow-[inset_0_0_0_0.5px_var(--line-strong)]"
                />
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  );
}

function NotebookCellHeader({
  cell,
  live,
  index,
  total,
  busyRun,
  onRun,
  onInterrupt,
  onTitleChange,
  onMove,
  onInsertBelow,
  onDelete,
}: {
  cell: ColabCellSpec;
  live?: ColabCellView;
  index: number;
  total: number;
  busyRun: boolean;
  onRun: () => void;
  onInterrupt: () => void;
  onTitleChange: (title: string) => void;
  onMove: (delta: -1 | 1) => void;
  onInsertBelow: () => void;
  onDelete: () => void;
}) {
  const isRunning = live?.status === "running";
  const isQueued = live?.status === "queued";
  const execTag = isRunning ? "[*]" : live?.exec_count ? `[${live.exec_count}]` : "[ ]";
  const elapsed = fmtElapsed(live?.elapsed_ms);

  return (
    <div className="flex items-center gap-2 px-2.5 py-1.5">
      <button
        type="button"
        disabled={busyRun && !isRunning}
        onClick={isRunning ? onInterrupt : onRun}
        title={isRunning ? "中断当前单元格（保留云端 GPU 连接）" : "运行此单元格（Shift+Enter）"}
        className={cx(
          "grid size-6 shrink-0 place-items-center rounded-full transition-colors duration-[120ms]",
          isRunning
            ? "bg-accent text-white breathe"
            : "bg-fill text-ink hover:bg-accent hover:text-white disabled:opacity-40",
        )}
      >
        {isRunning ? <Square size={10} strokeWidth={2.5} /> : <Play size={11} strokeWidth={2.4} className="translate-x-px" />}
      </button>
      <span className="w-7 shrink-0 font-mono text-2xs font-medium tnum text-ink-3">{execTag}</span>
      <input
        value={cell.title ?? ""}
        onChange={(e) => onTitleChange(e.target.value)}
        placeholder={`单元格 ${index + 1}`}
        className="min-w-0 flex-1 bg-transparent text-xs font-medium text-ink outline-none placeholder:text-ink-3"
      />
      {isRunning && <span className="rounded-full bg-accent-soft px-2 py-0.5 text-2xs font-medium text-accent">运行中…</span>}
      {isQueued && <span className="rounded-full bg-warn-soft px-2 py-0.5 text-2xs font-medium text-warn">排队中</span>}
      {live?.status === "done" && (
        <span className="rounded-full bg-ok-soft px-2 py-0.5 text-2xs font-medium tnum text-ok">
          完成{elapsed ? ` · ${elapsed}` : ""}
        </span>
      )}
      {live?.status === "error" && (
        <span className="rounded-full bg-danger-soft px-2 py-0.5 text-2xs font-medium text-danger">出错</span>
      )}
      <div className="flex items-center gap-0.5">
        <IconButton icon={ArrowUp} size="xs" label="上移单元格" disabled={index === 0} onClick={() => onMove(-1)} />
        <IconButton icon={ArrowDown} size="xs" label="下移单元格" disabled={index === total - 1} onClick={() => onMove(1)} />
        <IconButton icon={Plus} size="xs" label="在下方插入代码单元格" onClick={onInsertBelow} />
        <IconButton icon={Trash2} size="xs" label="删除该单元格" disabled={total <= 1} onClick={onDelete} />
      </div>
    </div>
  );
}

interface NotebookCellCardProps {
  cell: ColabCellSpec;
  live?: ColabCellView;
  pendingInput?: ColabPendingInput;
  index: number;
  total: number;
  busyRun: boolean;
  textareaRef: (el: HTMLTextAreaElement | null) => void;
  onChange: (patch: Partial<ColabCellSpec>) => void;
  onRun: () => void;
  onRunAndNext: () => void;
  onInterrupt: () => void;
  onSubmitInput: (value: string) => Promise<void>;
  onMove: (delta: -1 | 1) => void;
  onInsertBelow: () => void;
  onDelete: () => void;
}

function NotebookCellCard({
  cell, live, pendingInput, index, total, busyRun, textareaRef,
  onChange, onRun, onRunAndNext, onInterrupt, onSubmitInput, onMove, onInsertBelow, onDelete,
}: NotebookCellCardProps) {
  const [collapsed, setCollapsed] = useState(false);
  const unsafeHit = useMemo(() => detectUnsafeColabSnippet(cell.code), [cell.code]);
  const lineCount = Math.max(3, Math.min(18, cell.code.split("\n").length + 1));
  const isRunning = live?.status === "running";

  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === "Enter" && e.shiftKey) {
      e.preventDefault();
      if (!unsafeHit) onRunAndNext();
    } else if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) {
      e.preventDefault();
      if (!unsafeHit) onRun();
    }
  };

  return (
    <div
      className={cx(
        "overflow-hidden rounded-[12px] bg-surface-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)]",
        isRunning && "shadow-[0_0_0_1.5px_var(--accent)]",
      )}
    >
      <NotebookCellHeader
        cell={cell} live={live} index={index} total={total} busyRun={busyRun}
        onRun={onRun} onInterrupt={onInterrupt} onTitleChange={(title) => onChange({ title })}
        onMove={onMove} onInsertBelow={onInsertBelow} onDelete={onDelete}
      />
      <div className="px-2.5 pb-2.5">
        <textarea
          ref={textareaRef}
          rows={lineCount}
          spellCheck={false}
          value={cell.code}
          onChange={(e) => onChange({ code: e.target.value })}
          onKeyDown={onKeyDown}
          placeholder="# 输入 Python 代码或 !shell 命令（Shift+Enter 运行当前格并跳到下一格）"
          className="w-full resize-y rounded-[8px] bg-surface px-3 py-2 font-mono text-sm leading-relaxed text-ink shadow-[inset_0_0_0_0.5px_var(--line)] outline-none placeholder:text-ink-3 focus:shadow-[0_0_0_1px_var(--accent)]"
        />
        {unsafeHit && (
          <div className="mt-1.5 flex items-center gap-1.5 rounded-[7px] bg-warn-soft px-2 py-1 text-2xs text-warn">
            <AlertTriangle size={12} strokeWidth={2.2} className="shrink-0" />
            <span>已拦截高危封号词「{unsafeHit}」：Colab 严禁运行内网穿透或 SSH 服务。</span>
          </div>
        )}
      </div>
      {pendingInput && <CellStdinPromptBar pending={pendingInput} onSubmit={onSubmitInput} />}
      <CellOutputPane
        outputs={live?.outputs ?? []}
        images={live?.images}
        error={live?.error}
        isRunning={isRunning}
        collapsed={collapsed}
        onToggle={() => setCollapsed((v) => !v)}
      />
    </div>
  );
}

function runtimeStatusStyle(status?: ColabSessionView["status"]): { dot: string; text: string } {
  switch (status) {
    case "error":
      return { dot: "bg-danger-dot", text: "text-danger" };
    case "hunting":
    case "reconnecting":
      return { dot: "bg-warn-dot breathe", text: "text-warn" };
    case "starting":
    case "executing":
    case "stopping":
      return { dot: "bg-accent breathe", text: "text-ink-2" };
    case "running":
      return { dot: "bg-ok-dot breathe", text: "text-ok" };
    default:
      return { dot: "bg-ink-3", text: "text-ink-2" };
  }
}

function NotebookRuntimeStatusLine({
  target,
  session,
  gpu,
  logsOpen,
  onToggleLogs,
}: {
  target: Account;
  session: ColabSessionView | null;
  gpu: ColabGpuType;
  logsOpen: boolean;
  onToggleLogs: () => void;
}) {
  const active = isColabSessionActive(session);
  const [nowSec, setNowSec] = useState(() => Math.floor(Date.now() / 1000));
  useEffect(() => {
    if (!active) return;
    const t = setInterval(() => setNowSec(Math.floor(Date.now() / 1000)), 1000);
    return () => clearInterval(t);
  }, [active]);

  const retryLeft = session?.next_retry_at && session.next_retry_at > nowSec ? session.next_retry_at - nowSec : 0;
  const stStyle = runtimeStatusStyle(session?.status);
  const cu = target.perks?.colab_cu;
  const est = cu && hasColabGPU(target, gpu) ? formatColabRuntimeEst(cu, gpu) : "";
  const logCount = session?.logs?.length ?? 0;
  const wl = session?.workload;

  return (
    <div className="flex flex-wrap items-center justify-between gap-2 text-2xs text-ink-3">
      <span className="inline-flex min-w-0 flex-wrap items-center gap-1.5 tnum">
        <span className={cx("size-1.5 shrink-0 rounded-full", stStyle.dot)} />
        <span className={cx("truncate font-medium", stStyle.text)}>{session?.status_text || "尚未连接云端运行时"}</span>
        {retryLeft > 0 && <span className="shrink-0 font-medium text-warn">· {retryLeft}s 后自动重试</span>}
        {session?.assigned_gpu && (
          <span className="inline-flex shrink-0 items-center gap-1 rounded-[5px] bg-ok-soft px-1.5 py-0.5 font-mono text-ok">
            <Sparkles size={10} />
            {session.assigned_gpu}
          </span>
        )}
        {wl && wl.vram_total_mib > 0 && (
          <span className="shrink-0 font-mono text-ink-2">
            显存 {wl.vram_used_mib.toLocaleString("en-US")}/{wl.vram_total_mib.toLocaleString("en-US")} MiB
          </span>
        )}
        {wl && (wl.ram_total_mib ?? 0) > 0 && (
          <span className="shrink-0 font-mono text-ink-2">
            · 内存 {fmtMemGiB(wl.ram_used_mib ?? 0)}/{fmtMemGiB(wl.ram_total_mib ?? 0)}
          </span>
        )}
      </span>
      <span className="inline-flex shrink-0 items-center gap-2 tnum">
        <span>
          {cu !== undefined ? `余 ${cu} CU${est ? ` · ${gpu} ${est}` : ""}` : "未同步 CU"}
          {session && session.reconnect_count > 0 ? ` · 已自动续跑 ${session.reconnect_count} 次` : ""}
        </span>
        {logCount > 0 && (
          <button
            type="button"
            onClick={onToggleLogs}
            className="inline-flex items-center gap-1 rounded-[5px] bg-surface px-1.5 py-0.5 text-2xs font-medium text-ink-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)] transition-colors duration-[120ms] hover:bg-fill"
          >
            <Terminal size={10} strokeWidth={2} />
            <span>连接日志 ({logCount})</span>
            {logsOpen ? <ChevronDown size={10} /> : <ChevronRight size={10} />}
          </button>
        )}
      </span>
    </div>
  );
}

function NotebookRuntimeDiagnostics({
  session,
  logsOpen,
}: {
  session: ColabSessionView | null;
  logsOpen: boolean;
}) {
  const logs = session?.logs ?? [];
  const { boxRef, isAtBottom, onScroll, scrollToBottom } = useAutoFollowLogScroll<HTMLDivElement>(logs, logsOpen);

  const showErr = session?.status === "error" && Boolean(session.last_error);
  if (!showErr && (!logsOpen || logs.length === 0)) return null;

  return (
    <div className="flex flex-col gap-1.5">
      {showErr && (
        <div className="flex items-start gap-2 rounded-[8px] bg-danger-soft px-2.5 py-2 text-xs text-danger">
          <AlertTriangle size={14} strokeWidth={2.2} className="mt-0.5 shrink-0" />
          <div className="min-w-0 flex-1">
            <span className="font-medium">连接/运行失败原因：</span>
            <span className="selectable break-all font-mono text-2xs">{session.last_error}</span>
          </div>
          <IconButton
            icon={Copy}
            size="xs"
            label="复制错误详情"
            onClick={() => void copyPlain(session.last_error || "", "已复制错误详情")}
          />
        </div>
      )}
      {logsOpen && logs.length > 0 && (
        <div className="rounded-[8px] bg-tray-deep p-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
          <div className="mb-1 flex items-center justify-between gap-2 text-2xs text-ink-3">
            <span>云端连接与调度日志</span>
            <div className="flex items-center gap-1.5">
              <FollowBottomButton visible={!isAtBottom} onClick={scrollToBottom} />
              <IconButton
                icon={Copy}
                size="xs"
                label="复制全部连接日志"
                onClick={() => void copyPlain(logs.join("\n"), "已复制连接日志")}
              />
            </div>
          </div>
          <div
            ref={boxRef}
            onScroll={onScroll}
            className="max-h-36 overflow-y-auto thin-scroll font-mono text-xs leading-relaxed text-ink-2"
          >
            {logs.map((line, i) => (
              <div key={i} className="selectable break-all whitespace-pre-wrap">
                {line}
              </div>
            ))}
          </div>
        </div>
      )}
    </div>
  );
}

interface NotebookRuntimeControlsProps {
  target: Account;
  session: ColabSessionView | null;
  gpu: ColabGpuType;
  unsafeAny: boolean;
  busyRun: boolean;
  busyInspect: boolean;
  busyConnect: boolean;
  busyFreshNew: boolean;
  awaitingAuth: boolean;
  onConnectOnly: () => void;
  onRunAll: () => void;
  onInspect: () => void;
  onStartFreshNew: () => void;
  onInterrupt: () => void;
  onStop: () => Promise<void>;
}

function NotebookRuntimeControls({
  target, session, gpu, unsafeAny, busyRun, busyInspect, busyConnect, busyFreshNew, awaitingAuth,
  onConnectOnly, onRunAll, onInspect, onStartFreshNew, onInterrupt, onStop,
}: NotebookRuntimeControlsProps) {
  const [confirmStop, setConfirmStop] = useState(false);
  const stopBtnRef = useRef<HTMLButtonElement>(null);
  const active = isColabSessionActive(session);
  const isExecuting = session?.status === "executing";

  return (
    <div className="flex flex-wrap items-center gap-1.5">
      {target.has_colab_auth && !session?.workload && (
        <Button size="sm" variant="secondary" icon={Radar} busy={busyInspect} onClick={onInspect}>
          探测云端实况
        </Button>
      )}
      {!active ? (
        <>
          <Button
            size="sm"
            variant="primary"
            icon={target.has_colab_auth ? Plug : KeyRound}
            busy={busyConnect || awaitingAuth}
            disabled={unsafeAny}
            onClick={onConnectOnly}
          >
            {awaitingAuth ? "等待授权…" : target.has_colab_auth ? `连接 ${gpu}` : `授权并连接 ${gpu}`}
          </Button>
          <Button size="sm" variant="secondary" icon={Play} busy={busyRun} disabled={unsafeAny} onClick={onRunAll}>
            全部运行
          </Button>
        </>
      ) : (
        <Button size="sm" variant="primary" icon={Play} busy={busyRun} disabled={unsafeAny || isExecuting} onClick={onRunAll}>
          全部运行
        </Button>
      )}
      {target.has_colab_auth && (active || Boolean(session?.workload)) && !isExecuting && (
        <Button size="sm" variant="secondary" icon={Plus} busy={busyFreshNew} disabled={unsafeAny} onClick={onStartFreshNew}>
          另开新卡
        </Button>
      )}
      {isExecuting && (
        <Button size="sm" variant="secondary" icon={Square} onClick={onInterrupt}>
          中断当前格
        </Button>
      )}
      {session?.attach_url && (
        <Button size="sm" variant="secondary" icon={ExternalLink} onClick={() => void openColabSessionBrowser(target.id)}>
          浏览器接管
        </Button>
      )}
      {active && (
        <>
          <Button
            ref={stopBtnRef}
            size="sm"
            variant="danger"
            onClick={() => (session?.endpoint ? setConfirmStop(true) : void onStop())}
          >
            {session?.endpoint ? "断开并释放 GPU" : "停止蹲卡"}
          </Button>
          <ConfirmPop
            open={confirmStop}
            onClose={() => setConfirmStop(false)}
            anchor={stopBtnRef}
            title={`销毁云端 ${gpu} 实例并停表？`}
            confirmLabel="立即释放"
            danger
            onConfirm={onStop}
          />
        </>
      )}
    </div>
  );
}

interface NotebookRuntimeToolbarProps {
  target: Account;
  session: ColabSessionView | null;
  gpu: ColabGpuType;
  highRAM: boolean;
  autoResume: boolean;
  mountDrive: boolean;
  ckptDir: string;
  unsafeAny: boolean;
  busyRun: boolean;
  busyInspect: boolean;
  busyConnect: boolean;
  busyFreshNew: boolean;
  awaitingAuth: boolean;
  onPatchCfg: (p: { gpu?: ColabGpuType; highRAM?: boolean; autoResume?: boolean; mountDrive?: boolean; ckptDir?: string }) => void;
  onConnectOnly: () => void;
  onRunAll: () => void;
  onInspect: () => void;
  onStartFreshNew: () => void;
  onInterrupt: () => void;
  onStop: () => Promise<void>;
}

function NotebookRuntimeToolbar({
  target, session, gpu, highRAM, autoResume, mountDrive, ckptDir, unsafeAny, busyRun, busyInspect,
  busyConnect, busyFreshNew, awaitingAuth, onPatchCfg, onConnectOnly, onRunAll, onInspect, onStartFreshNew,
  onInterrupt, onStop,
}: NotebookRuntimeToolbarProps) {
  const [logsOpen, setLogsOpen] = useState(false);
  return (
    <div className="flex flex-col gap-2 rounded-[12px] bg-surface-2 p-3 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-1.5">
          {COLAB_GPU_OPTIONS.map((g) => (
            <button
              key={g}
              type="button"
              onClick={() => onPatchCfg({ gpu: g })}
              className={cx(
                "h-6 rounded-[6px] px-2 font-mono text-xs font-medium transition-colors duration-[120ms]",
                gpu === g ? "bg-accent text-white" : "bg-surface text-ink-2 hover:bg-fill",
              )}
            >
              {g}
            </button>
          ))}
          <label className="ml-1 inline-flex items-center gap-1 text-xs text-ink-2">
            <span>高内存</span>
            <Switch checked={highRAM} onChange={(v) => onPatchCfg({ highRAM: v })} label="高内存" />
          </label>
          <label className="ml-1 inline-flex items-center gap-1 text-xs text-ink-2">
            <span>断线续跑</span>
            <Switch checked={autoResume} onChange={(v) => onPatchCfg({ autoResume: v })} label="断线自动重连续跑" />
          </label>
          <label className="ml-1 inline-flex items-center gap-1 text-xs text-ink-2">
            <span>挂载 Drive</span>
            <Switch checked={mountDrive} onChange={(v) => onPatchCfg({ mountDrive: v })} label="挂载 Google Drive" />
          </label>
        </div>
        <NotebookRuntimeControls
          target={target}
          session={session}
          gpu={gpu}
          unsafeAny={unsafeAny}
          busyRun={busyRun}
          busyInspect={busyInspect}
          busyConnect={busyConnect}
          busyFreshNew={busyFreshNew}
          awaitingAuth={awaitingAuth}
          onConnectOnly={onConnectOnly}
          onRunAll={onRunAll}
          onInspect={onInspect}
          onStartFreshNew={onStartFreshNew}
          onInterrupt={onInterrupt}
          onStop={onStop}
        />
      </div>
      {mountDrive && <DriveCheckpointInput value={ckptDir} onChange={(v) => onPatchCfg({ ckptDir: v })} />}
      <NotebookRuntimeStatusLine
        target={target}
        session={session}
        gpu={gpu}
        logsOpen={logsOpen}
        onToggleLogs={() => setLogsOpen((v) => !v)}
      />
      <NotebookRuntimeDiagnostics session={session} logsOpen={logsOpen} />
    </div>
  );
}

export interface NotebookEditorCfg {
  name: string;
  gpu: ColabGpuType;
  highRAM: boolean;
  mountDrive: boolean;
  ckptDir: string;
  autoResume: boolean;
}

const AUTOSAVE_DEBOUNCE_MS = 800;

function useNotebookAutoSave(
  open: boolean,
  targetId: number | undefined,
  cfg: NotebookEditorCfg,
  cells: readonly ColabCellSpec[],
  dirtyRef: React.MutableRefObject<boolean>,
  buildPayload: () => Parameters<typeof saveColabCells>[1],
  onSaved: (ts: number) => void,
) {
  const pendingRef = useRef<{ accountId: number; req: Parameters<typeof saveColabCells>[1] } | null>(null);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const flush = () => {
    if (timerRef.current) {
      clearTimeout(timerRef.current);
      timerRef.current = null;
    }
    const job = pendingRef.current;
    if (!job) return;
    pendingRef.current = null;
    dirtyRef.current = false;
    void saveColabCells(job.accountId, job.req, true).then((saved) => {
      if (saved) onSaved(Date.now());
    });
  };

  useEffect(() => {
    if (!open || !targetId || !dirtyRef.current) return;
    if (cells.some((c) => Boolean(detectUnsafeColabSnippet(c.code)))) return;
    pendingRef.current = { accountId: targetId, req: buildPayload() };
    if (timerRef.current) clearTimeout(timerRef.current);
    timerRef.current = setTimeout(flush, AUTOSAVE_DEBOUNCE_MS);
    return () => {
      if (timerRef.current) {
        clearTimeout(timerRef.current);
        timerRef.current = null;
      }
    };
  }, [open, targetId, cfg, cells]);

  useEffect(() => {
    const onHide = () => { if (document.visibilityState === "hidden") flush(); };
    window.addEventListener("pagehide", flush);
    window.addEventListener("beforeunload", flush);
    document.addEventListener("visibilitychange", onHide);
    return () => {
      window.removeEventListener("pagehide", flush);
      window.removeEventListener("beforeunload", flush);
      document.removeEventListener("visibilitychange", onHide);
    };
  }, []);

  return flush;
}

function buildInitialEditorCfg(target: Account, session: ColabSessionView | null): NotebookEditorCfg {
  return {
    name: session?.name || `${target.email.split("@")[0]}-a100`,
    gpu: asGpu(session?.gpu),
    highRAM: session?.high_ram ?? true,
    mountDrive: session?.mount_drive ?? true,
    ckptDir: session?.checkpoint_dir || "colab_checkpoints",
    autoResume: session?.auto_resume ?? true,
  };
}

function moveCellItem(cur: ColabCellSpec[], idx: number, delta: -1 | 1): ColabCellSpec[] {
  const next = idx + delta;
  if (next < 0 || next >= cur.length) return cur;
  const copy = [...cur];
  const [picked] = copy.splice(idx, 1);
  copy.splice(next, 0, picked);
  return copy;
}

export function useNotebookEditor(open: boolean, target: Account | null, session: ColabSessionView | null, initialFile?: File) {
  const sessionsLoaded = useStore(app, (s) => s.colabSessionsLoaded);
  const allSessions = useStore(app, (s) => s.colabSessions);
  const [cfg, setCfg] = useState<NotebookEditorCfg>({
    name: "a100-notebook", gpu: "A100", highRAM: true, mountDrive: true, ckptDir: "colab_checkpoints", autoResume: true,
  });
  const [cells, setCells] = useState<ColabCellSpec[]>(() => COLAB_MULTI_CELL_TEMPLATE.map((c) => ({ ...c })));
  const [autoSavedAt, setAutoSavedAt] = useState<number>(0);
  const hydratedRef = useRef<{ accId: number; fromSaved: boolean }>({ accId: 0, fromSaved: false });
  const dirtyRef = useRef<boolean>(false);

  const updateCfg = (u: React.SetStateAction<NotebookEditorCfg>) => { dirtyRef.current = true; setCfg(u); };
  const updateCells = (u: React.SetStateAction<ColabCellSpec[]>) => { dirtyRef.current = true; setCells(u); };
  const payload = () => ({
    name: cfg.name.trim() || `${cfg.gpu} Notebook`, gpu: cfg.gpu, high_ram: cfg.highRAM, mount_drive: cfg.mountDrive,
    checkpoint_dir: cfg.ckptDir.trim() || "colab_checkpoints", auto_resume: cfg.autoResume, cells,
  });

  const flushAutoSave = useNotebookAutoSave(open, target?.id, cfg, cells, dirtyRef, payload, setAutoSavedAt);

  useEffect(() => {
    if (!open || !target) {
      flushAutoSave();
      hydratedRef.current = { accId: 0, fromSaved: false };
      dirtyRef.current = false;
      return;
    }
    if (!sessionsLoaded && !session) return;
    const hasSaved = Boolean(session?.cells?.length || session?.startup_code?.trim());
    const switching = hydratedRef.current.accId !== target.id;
    const lateArrived = !switching && !hydratedRef.current.fromSaved && hasSaved && !dirtyRef.current;
    if (!switching && !lateArrived) return;
    if (switching && hydratedRef.current.accId > 0) flushAutoSave();
    hydratedRef.current = { accId: target.id, fromSaved: hasSaved };
    dirtyRef.current = false;
    setCfg(buildInitialEditorCfg(target, session));
    setCells(defaultCells(session, allSessions));
  }, [open, target, session, sessionsLoaded, allSessions]);

  const importIpynbFile = async (file: File) => {
    try {
      const parsed = parseIpynbToNotebook(await file.text(), file.name);
      const nextCfg = { ...cfg, name: parsed.name || cfg.name, gpu: parsed.gpu || cfg.gpu, highRAM: parsed.highRAM ?? cfg.highRAM };
      dirtyRef.current = false;
      if (target) hydratedRef.current = { accId: target.id, fromSaved: true };
      setCfg(nextCfg);
      setCells(parsed.cells);
      if (target) {
        const saved = await saveColabCells(target.id, {
          name: nextCfg.name, gpu: nextCfg.gpu, high_ram: nextCfg.highRAM, mount_drive: nextCfg.mountDrive,
          checkpoint_dir: nextCfg.ckptDir, auto_resume: nextCfg.autoResume, cells: parsed.cells,
        }, true);
        if (saved) setAutoSavedAt(Date.now());
      }
      toast.ok(`已导入 ${file.name}（共 ${parsed.cells.length} 个代码单元格）`);
    } catch (e) {
      toast.err(errText(e));
    }
  };

  useEffect(() => { if (open && initialFile) void importIpynbFile(initialFile); }, [open, initialFile]);

  const moveCell = (idx: number, delta: -1 | 1) => updateCells((cur) => moveCellItem(cur, idx, delta));
  const insertCellAt = (afterIdx: number, focusFn?: (id: string) => void) => {
    const id = makeCellId();
    updateCells((cur) => [...cur.slice(0, afterIdx + 1), { id, title: `单元格 ${cur.length + 1}`, code: "" }, ...cur.slice(afterIdx + 1)]);
    if (focusFn) setTimeout(() => focusFn(id), 30);
  };

  return { cfg, setCfg: updateCfg, cells, setCells: updateCells, importIpynbFile, payload, moveCell, insertCellAt, autoSavedAt };
}

export function NotebookFooterBar({
  onAddCell,
  onPickFile,
  onFillTemplate,
  onExportIpynb,
  onSave,
  unsafeAny,
  autoSavedAt,
}: {
  onAddCell: () => void;
  onPickFile: () => void;
  onFillTemplate: () => void;
  onExportIpynb: () => void;
  onSave: () => void;
  unsafeAny: boolean;
  autoSavedAt?: number;
}) {
  return (
    <div className="flex w-full flex-wrap items-center justify-between gap-2">
      <div className="flex items-center gap-1.5">
        <Button size="sm" variant="secondary" icon={Plus} onClick={onAddCell}>
          添加代码单元格
        </Button>
        <Button size="sm" variant="ghost" icon={Upload} onClick={onPickFile}>
          导入 .ipynb
        </Button>
        <Button size="sm" variant="ghost" icon={FolderOpen} onClick={onFillTemplate}>
          填入续训多格模板
        </Button>
      </div>
      <div className="flex items-center gap-2">
        {autoSavedAt ? <span className="text-2xs text-ink-3">草稿已自动保存</span> : null}
        <Button size="sm" variant="secondary" icon={Download} onClick={onExportIpynb}>
          导出 .ipynb
        </Button>
        <Button size="sm" variant="primary" icon={Save} disabled={unsafeAny} onClick={onSave}>
          保存全部单元格
        </Button>
      </div>
    </div>
  );
}

interface NotebookSheetBodyProps {
  target: Account;
  session: ColabSessionView | null;
  cfg: NotebookEditorCfg;
  cells: readonly ColabCellSpec[];
  liveById: ReadonlyMap<string, ColabCellView>;
  unsafeAny: boolean;
  busyRun: boolean;
  awaitingAuth: boolean;
  dragging: boolean;
  cellRefs: React.MutableRefObject<Record<string, HTMLTextAreaElement | null>>;
  onPatchCfg: (p: Partial<NotebookEditorCfg>) => void;
  onSetCells: React.Dispatch<React.SetStateAction<ColabCellSpec[]>>;
  onRunTarget: (cellId?: string, focusNextIdx?: number) => void;
  onInsertCellAt: (afterIdx: number) => void;
  onMoveCell: (idx: number, delta: -1 | 1) => void;
  onDragState: (v: boolean) => void;
  onDropFile: (e: DragEvent<HTMLDivElement>) => void;
}

function useColabRuntimeMonitor(target: Account, cfg: NotebookEditorCfg, cells: readonly ColabCellSpec[]) {
  const [busyInspect, setBusyInspect] = useState(false);
  const [busyMonitor, setBusyMonitor] = useState(false);
  const [busyFreshNew, setBusyFreshNew] = useState(false);
  const [busySwitch, setBusySwitch] = useState(false);
  const autoInspectedAccRef = useRef<number>(0);

  const runInspect = async (silent: boolean) => {
    if (!target.has_colab_auth || busyInspect) return;
    setBusyInspect(true);
    try {
      await inspectColabRuntime(target.id, silent);
    } finally {
      setBusyInspect(false);
    }
  };

  useEffect(() => {
    if (!target.has_colab_auth || autoInspectedAccRef.current === target.id) return;
    autoInspectedAccRef.current = target.id;
    void runInspect(true);
  }, [target.id, target.has_colab_auth]);

  const buildStartReq = (extra: { connect_only?: boolean; force_new?: boolean }) => ({
    account_id: target.id,
    name: cfg.name.trim() || `${cfg.gpu} Notebook`,
    gpu: cfg.gpu,
    high_ram: cfg.highRAM,
    mount_drive: cfg.mountDrive,
    checkpoint_dir: cfg.ckptDir.trim() || "colab_checkpoints",
    auto_resume: cfg.autoResume,
    cells: [...cells],
    ...extra,
  });

  const monitorOnly = async () => {
    if (busyMonitor) return;
    setBusyMonitor(true);
    try {
      await startColabSession(buildStartReq({ connect_only: true }));
    } finally {
      setBusyMonitor(false);
    }
  };

  const startFreshNew = async () => {
    if (busyFreshNew) return;
    setBusyFreshNew(true);
    try {
      await startColabSession(buildStartReq({ connect_only: true, force_new: true }));
    } finally {
      setBusyFreshNew(false);
    }
  };

  const switchEndpoint = async (endpoint: string) => {
    if (busySwitch) return;
    setBusySwitch(true);
    try {
      await switchColabRuntimeEndpoint(target.id, endpoint);
    } finally {
      setBusySwitch(false);
    }
  };

  const releaseEndpoint = async (endpoint: string) => {
    await releaseColabRuntimeEndpoint(target.id, endpoint);
  };

  return {
    busyInspect, busyMonitor, busyFreshNew, busySwitch,
    runInspect, monitorOnly, startFreshNew, switchEndpoint, releaseEndpoint,
  };
}

export function NotebookSheetBody({
  target, session, cfg, cells, liveById, unsafeAny, busyRun, awaitingAuth, dragging, cellRefs,
  onPatchCfg, onSetCells, onRunTarget, onInsertCellAt, onMoveCell, onDragState, onDropFile,
}: NotebookSheetBodyProps) {
  const {
    busyInspect, busyMonitor, busyFreshNew, busySwitch,
    runInspect, monitorOnly, startFreshNew, switchEndpoint, releaseEndpoint,
  } = useColabRuntimeMonitor(target, cfg, cells);
  const isExecuting = session?.status === "executing";
  const pendingInput = session?.pending_input;

  return (
    <div
      onDragOver={(e) => { e.preventDefault(); onDragState(true); }}
      onDragLeave={() => onDragState(false)}
      onDrop={onDropFile}
      className={cx("flex flex-col gap-3 rounded-[14px] transition-colors duration-[120ms]", dragging && "bg-accent-soft p-1")}
    >
      <NotebookRuntimeToolbar
        target={target} session={session} gpu={cfg.gpu} highRAM={cfg.highRAM} autoResume={cfg.autoResume}
        mountDrive={cfg.mountDrive} ckptDir={cfg.ckptDir} unsafeAny={unsafeAny} busyRun={busyRun} busyInspect={busyInspect}
        busyConnect={busyMonitor} busyFreshNew={busyFreshNew} awaitingAuth={awaitingAuth} onPatchCfg={onPatchCfg}
        onConnectOnly={() => void monitorOnly()}
        onRunAll={() => onRunTarget()}
        onInspect={() => void runInspect(false)}
        onStartFreshNew={() => void startFreshNew()}
        onInterrupt={() => void interruptColabSession(target.id)}
        onStop={async () => { await stopColabSession(target.id, false); }}
      />
      {session?.workload && (
        <ColabWorkloadCard
          workload={session.workload}
          sessionActive={isColabSessionActive(session)}
          isExecuting={isExecuting}
          unsafeAny={unsafeAny}
          busyInspect={busyInspect}
          busyMonitor={busyMonitor}
          busyFreshNew={busyFreshNew}
          busySwitch={busySwitch}
          onRefresh={() => void runInspect(false)}
          onMonitorOnly={() => void monitorOnly()}
          onStartFreshNew={() => void startFreshNew()}
          onSwitchEndpoint={(ep) => void switchEndpoint(ep)}
          onOpenBrowser={(ep) => void openColabSessionBrowser(target.id, ep)}
          onReleaseEndpoint={releaseEndpoint}
        />
      )}
      <NotebookTargetRuntimeBar
        session={session}
        isExecuting={isExecuting}
        busySwitch={busySwitch}
        onSwitchEndpoint={(ep) => void switchEndpoint(ep)}
        onConnectDefault={() => void monitorOnly()}
      />
      {cells.map((cell, idx) => {
        const cellPending =
          pendingInput &&
          (pendingInput.cell_id === cell.id || (!pendingInput.cell_id && session?.active_cell_id === cell.id))
            ? pendingInput
            : undefined;
        return (
          <NotebookCellCard
            key={cell.id} cell={cell} live={liveById.get(cell.id)} pendingInput={cellPending}
            index={idx} total={cells.length} busyRun={busyRun}
            textareaRef={(el) => { cellRefs.current[cell.id] = el; }}
            onChange={(patch) => onSetCells((cur) => cur.map((x) => (x.id === cell.id ? { ...x, ...patch } : x)))}
            onRun={() => onRunTarget(cell.id)}
            onRunAndNext={() => onRunTarget(cell.id, idx + 1 < cells.length ? idx + 1 : undefined)}
            onInterrupt={() => void interruptColabSession(target.id)}
            onSubmitInput={async (v) => { await submitColabSessionInput(target.id, v); }}
            onMove={(delta) => onMoveCell(idx, delta)}
            onInsertBelow={() => onInsertCellAt(idx)}
            onDelete={() => onSetCells((cur) => (cur.length > 1 ? cur.filter((x) => x.id !== cell.id) : cur))}
          />
        );
      })}
    </div>
  );
}

export function exportNotebookCells(
  cfg: NotebookEditorCfg,
  cells: readonly ColabCellSpec[],
  liveById: ReadonlyMap<string, ColabCellView>,
) {
  const merged = cells.map((c) => ({ ...c, ...(liveById.get(c.id) ?? {}) }));
  downloadTextFile(cfg.name || "colab-notebook", buildLocalIpynbJson(cfg.name, cfg.gpu, cfg.highRAM, merged));
  toast.ok("已导出含输出的 .ipynb 文件");
}

/** 官方 Colab 风格多单元格 Notebook 大窗工作台（支持导入 .ipynb、单格/全本执行与单格富输出/图表查看）。 */
export function ColabNotebookSheet() {
  const sheet = useStore(app, (s) => s.sheet);
  const accounts = useStore(app, visibleAccounts);
  const selectedId = useStore(app, (s) => s.selectedId);
  const sessions = useStore(app, (s) => s.colabSessions);
  const awaitingIds = useStore(app, (s) => s.awaitingColabAuthIds);
  const open = sheet?.kind === "colab_notebook";
  const reqAccountId = sheet?.kind === "colab_notebook" ? sheet.accountId : undefined;
  const initialFile = sheet?.kind === "colab_notebook" ? sheet.initialFile : undefined;

  const target = useMemo(() => {
    const hit = reqAccountId ? accounts.find((a) => a.id === reqAccountId && !a.service_disabled) : null;
    return hit ?? pickBestColabAccount(accounts, selectedId, "A100");
  }, [accounts, reqAccountId, selectedId]);
  const session = useMemo(() => (target ? sessions.find((x) => x.account_id === target.id) ?? null : null), [sessions, target]);
  const { cfg, setCfg, cells, setCells, importIpynbFile, payload, moveCell, insertCellAt, autoSavedAt } = useNotebookEditor(open, target, session, initialFile);
  const [busyRun, setBusyRun] = useState(false);
  const [dragging, setDragging] = useState(false);
  const fileInputRef = useRef<HTMLInputElement>(null);
  const cellRefs = useRef<Record<string, HTMLTextAreaElement | null>>({});

  const liveById = useMemo(() => new Map((session?.cells ?? []).map((c) => [c.id, c])), [session?.cells]);
  const unsafeAny = useMemo(() => cells.some((c) => Boolean(detectUnsafeColabSnippet(c.code))), [cells]);
  const focusCell = (id: string) => cellRefs.current[id]?.focus();

  const runTarget = async (cellId?: string, focusNextIdx?: number) => {
    if (!target || busyRun || unsafeAny) return;
    setBusyRun(true);
    try {
      const code = cellId ? cells.find((c) => c.id === cellId)?.code : undefined;
      await runColabCell(target.id, cellId ? { ...payload(), cell_id: cellId, code } : { ...payload(), run_all: true });
      if (focusNextIdx !== undefined && cells[focusNextIdx]) focusCell(cells[focusNextIdx].id);
    } finally {
      setBusyRun(false);
    }
  };

  return (
    <Sheet
      open={open} onClose={closeColabNotebookSheet} width={940}
      title={
        <span className="inline-flex items-center gap-2">
          <FileCode2 size={17} className="text-accent" />
          <span>Colab 多单元格 Notebook 工作台</span>
          {target && <Button size="xs" variant="ghost" icon={ExternalLink} onClick={() => void openColabWorkspace(target.id)}>弹出独立窗口</Button>}
        </span>
      }
      subtitle={target ? `当前账号：${target.email} · 严格单号托管（Shift+Enter 逐格运行，支持拖入 .ipynb）` : "请先添加至少 1 个账号"}
      footer={target && (
        <NotebookFooterBar
          unsafeAny={unsafeAny} autoSavedAt={autoSavedAt} onAddCell={() => insertCellAt(cells.length - 1, focusCell)} onPickFile={() => fileInputRef.current?.click()}
          onFillTemplate={() => setCells(COLAB_MULTI_CELL_TEMPLATE.map((c) => ({ ...c, id: makeCellId() })))}
          onExportIpynb={() => exportNotebookCells(cfg, cells, liveById)}
          onSave={() => void saveColabCells(target.id, payload())}
        />
      )}
    >
      <input ref={fileInputRef} type="file" accept=".ipynb,.json" className="hidden" onChange={(e) => { const f = e.target.files?.[0]; if (f) void importIpynbFile(f); e.target.value = ""; }} />
      {target ? (
        <NotebookSheetBody
          target={target} session={session} cfg={cfg} cells={cells} liveById={liveById} unsafeAny={unsafeAny}
          busyRun={busyRun} awaitingAuth={awaitingIds.includes(target.id)} dragging={dragging} cellRefs={cellRefs}
          onPatchCfg={(p) => setCfg((cur) => ({ ...cur, ...p }))} onSetCells={setCells}
          onRunTarget={(id, nextIdx) => void runTarget(id, nextIdx)} onInsertCellAt={(i) => insertCellAt(i, focusCell)} onMoveCell={moveCell}
          onDragState={setDragging} onDropFile={(e) => { e.preventDefault(); setDragging(false); const f = e.dataTransfer?.files?.[0]; if (f) void importIpynbFile(f); }}
        />
      ) : (
        <p className="py-6 text-center text-sm text-ink-3">暂未选择可用账号，请先在列表中添加账号。</p>
      )}
    </Sheet>
  );
}
