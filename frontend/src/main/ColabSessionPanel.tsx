import {
  AlertTriangle, Copy, ExternalLink, FileCode2, KeyRound, Play, RotateCcw, Send, Sparkles, Square, Terminal,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import {
  app, copyPlain, execColabSession, isColabSessionActive, openColabSessionBrowser, openColabWorkspace,
  startColabSession, stopColabSession,
} from "../lib/app";
import { COLAB_GPU_OPTIONS, detectUnsafeColabSnippet } from "../lib/colab";
import { useStore } from "../lib/store";
import type { Account, ColabGpuType, ColabSessionStatus, ColabSessionView } from "../lib/types";
import { Button, IconButton, cx } from "../ui/button";
import { Switch } from "../ui/form";
import { ConfirmPop } from "../ui/overlay";
import { DriveCheckpointInput } from "./ColabNotebookSheet";
import { FollowBottomButton, useAutoFollowLogScroll } from "./ColabRuntimeBars";

const COLAB_RESUME_EXAMPLE = [
  "import time, torch",
  "print('PyTorch:', torch.__version__, 'CUDA:', torch.cuda.is_available())",
  "latest = find_latest_checkpoint() if 'find_latest_checkpoint' in globals() else None",
  "print('恢复断点:' if latest else '从头开始:', latest)",
  "# 在下方替换为你的训练命令，例如: !python train.py --resume",
].join("\n");

interface SessionDraft {
  gpu: ColabGpuType;
  highRAM: boolean;
  mountDrive: boolean;
  ckptDir: string;
  autoResume: boolean;
  startupCode: string;
}

function asGpu(raw?: string): ColabGpuType {
  const up = (raw ?? "A100").trim().toUpperCase();
  return (COLAB_GPU_OPTIONS as readonly string[]).includes(up) ? (up as ColabGpuType) : "A100";
}

function sessionStatusMeta(status: ColabSessionStatus): { label: string; badgeCls: string; dotCls: string } {
  switch (status) {
    case "running":
      return { label: "运行中", badgeCls: "bg-ok-soft text-ok", dotCls: "bg-ok-dot breathe" };
    case "executing":
      return { label: "执行中", badgeCls: "bg-accent-soft text-accent", dotCls: "bg-accent breathe" };
    case "hunting":
      return { label: "温和蹲卡中", badgeCls: "bg-warn-soft text-warn", dotCls: "bg-warn-dot breathe" };
    case "reconnecting":
      return { label: "自动续卡中", badgeCls: "bg-warn-soft text-warn", dotCls: "bg-warn-dot breathe" };
    case "starting":
    case "stopping":
      return { label: status === "starting" ? "申请中" : "释放中", badgeCls: "bg-accent-soft text-accent", dotCls: "bg-accent breathe" };
    case "error":
      return { label: "异常停止", badgeCls: "bg-danger-soft text-danger", dotCls: "bg-danger-dot" };
    default:
      return { label: "未启动", badgeCls: "bg-fill text-ink-3", dotCls: "bg-ink-3" };
  }
}

function SessionStatusHeader({
  session,
  nowSec,
}: {
  session: ColabSessionView;
  nowSec: number;
}) {
  const meta = sessionStatusMeta(session.status);
  const retryLeft = session.next_retry_at && session.next_retry_at > nowSec ? session.next_retry_at - nowSec : 0;
  return (
    <div className="flex flex-col gap-1.5 rounded-[9px] bg-surface p-2.5 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <div className="flex items-center justify-between gap-2">
        <span className={cx("inline-flex items-center gap-1.5 rounded-full px-2 py-0.5 text-2xs font-medium", meta.badgeCls)}>
          <span className={cx("size-1.5 rounded-full", meta.dotCls)} />
          <span>{meta.label}</span>
          <span className="font-mono">{session.gpu}</span>
        </span>
        <div className="flex items-center gap-1.5 text-2xs tnum text-ink-3">
          {retryLeft > 0 && <span className="font-medium text-warn">{retryLeft}s 后重试</span>}
          {session.attempt_count > 0 && <span>重试 {session.attempt_count}</span>}
          {session.reconnect_count > 0 && <span className="text-accent">已续跑 {session.reconnect_count} 次</span>}
        </div>
      </div>
      <p className="truncate text-xs text-ink-2">{session.status_text}</p>
      {session.assigned_gpu && (
        <div className="flex items-center gap-1.5 rounded-[6px] bg-ok-soft px-2 py-1 font-mono text-2xs font-medium text-ok">
          <Sparkles size={11} strokeWidth={2.2} className="shrink-0" />
          <span className="truncate">{session.assigned_gpu}</span>
        </div>
      )}
    </div>
  );
}

function SessionConsoleBox({ logs }: { logs: readonly string[] }) {
  const { boxRef, isAtBottom, onScroll, scrollToBottom } = useAutoFollowLogScroll<HTMLDivElement>(logs, true);

  return (
    <div className="flex flex-col gap-1">
      <div className="flex items-center justify-between gap-2">
        <span className="inline-flex items-center gap-1 text-2xs font-medium text-ink-2">
          <Terminal size={11} strokeWidth={2} className="text-accent" />
          实时内核输出
        </span>
        {logs.length > 0 && (
          <div className="flex items-center gap-1.5">
            <FollowBottomButton visible={!isAtBottom} onClick={scrollToBottom} />
            <IconButton
              icon={Copy}
              size="xs"
              label="复制全部控制台日志"
              onClick={() => void copyPlain(logs.join("\n"), "已复制 Colab 控制台日志")}
            />
          </div>
        )}
      </div>
      <div
        ref={boxRef}
        onScroll={onScroll}
        className="max-h-40 min-h-[84px] overflow-y-auto thin-scroll rounded-[8px] bg-tray-deep px-2.5 py-2 font-mono text-2xs leading-relaxed text-ink-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)]"
      >
        {logs.length === 0 ? (
          <span className="text-ink-3">等待云端内核输出…</span>
        ) : (
          logs.map((line, i) => (
            <div key={i} className="break-all whitespace-pre-wrap">
              {line}
            </div>
          ))
        )}
      </div>
    </div>
  );
}

function ActiveSessionControls({
  session,
  onConfirmHold,
}: {
  session: ColabSessionView;
  onConfirmHold: (held: boolean) => void;
}) {
  const [cmd, setCmd] = useState("");
  const [sending, setSending] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [confirmOpen, setConfirmOpen] = useState(false);
  const stopRef = useRef<HTMLButtonElement>(null);
  const unsafeHit = useMemo(() => detectUnsafeColabSnippet(cmd), [cmd]);
  const canExec = session.status === "running" && !sending && !unsafeHit && Boolean(cmd.trim());

  const setHold = (next: boolean) => {
    setConfirmOpen(next);
    onConfirmHold(next);
  };

  const sendCmd = async () => {
    if (!canExec) return;
    setSending(true);
    try {
      const ok = await execColabSession(session.account_id, cmd.trim());
      if (ok) setCmd("");
    } finally {
      setSending(false);
    }
  };

  const confirmStop = async () => {
    setHold(false);
    setStopping(true);
    try {
      await stopColabSession(session.account_id, false);
    } finally {
      setStopping(false);
    }
  };

  return (
    <div className="flex flex-col gap-2">
      <div className="flex items-center gap-1.5">
        <input
          value={cmd}
          disabled={session.status !== "running"}
          onChange={(e) => setCmd(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") void sendCmd();
          }}
          placeholder={session.status === "running" ? "向云端内核发送指令，如 !nvidia-smi" : "内核就绪后可在此追加命令"}
          className="h-7 min-w-0 flex-1 rounded-[6px] bg-surface px-2 font-mono text-2xs text-ink shadow-[inset_0_0_0_0.5px_var(--line-strong)] outline-none placeholder:text-ink-3 disabled:opacity-50 focus:shadow-[0_0_0_1px_var(--accent)]"
        />
        <Button size="xs" variant="secondary" icon={Send} busy={sending} disabled={!canExec} onClick={() => void sendCmd()}>
          发送
        </Button>
      </div>
      {unsafeHit && (
        <p className="text-2xs text-warn">已拦截高危封号关键词「{unsafeHit}」，禁止发送穿透/SSH 指令。</p>
      )}
      <div className="flex items-center gap-1.5">
        {session.attach_url && (
          <Button
            size="sm"
            variant="secondary"
            icon={ExternalLink}
            onClick={() => void openColabSessionBrowser(session.account_id)}
            className="flex-1 justify-center"
          >
            浏览器接管
          </Button>
        )}
        <Button
          ref={stopRef}
          size="sm"
          variant="danger"
          icon={Square}
          busy={stopping}
          onClick={() => (session.endpoint ? setHold(true) : void confirmStop())}
          className="flex-1 justify-center"
        >
          {session.endpoint ? "停止并释放 GPU" : "停止蹲卡"}
        </Button>
        <ConfirmPop
          open={confirmOpen}
          onClose={() => setHold(false)}
          anchor={stopRef}
          title={`销毁云端 ${session.gpu} 实例并停表？`}
          confirmLabel="立即释放"
          danger
          onConfirm={() => void confirmStop()}
        />
      </div>
    </div>
  );
}

function SessionConfigFields({
  draft,
  onPatch,
}: {
  draft: SessionDraft;
  onPatch: (p: Partial<SessionDraft>) => void;
}) {
  return (
    <div className="flex flex-col gap-2">
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-1">
          {COLAB_GPU_OPTIONS.map((g) => (
            <button
              key={g}
              type="button"
              onClick={() => onPatch({ gpu: g })}
              className={cx(
                "h-5 rounded-[5px] px-1.5 font-mono text-2xs font-medium transition-colors duration-[120ms]",
                draft.gpu === g ? "bg-accent text-white" : "bg-surface text-ink-2 hover:bg-fill",
              )}
            >
              {g}
            </button>
          ))}
        </div>
        <label className="flex items-center gap-1 text-2xs text-ink-2">
          <span>高内存</span>
          <Switch checked={draft.highRAM} onChange={(highRAM) => onPatch({ highRAM })} label="申请高内存规格" />
        </label>
      </div>
      <div className="grid grid-cols-2 gap-1.5">
        <label className="flex items-center justify-between gap-1.5 rounded-[7px] bg-surface px-2 py-1.5 text-2xs text-ink-2 shadow-[inset_0_0_0_0.5px_var(--line)]">
          <span>断线自动重连续跑</span>
          <Switch checked={draft.autoResume} onChange={(autoResume) => onPatch({ autoResume })} label="断线自动重连续跑" />
        </label>
        <label className="flex items-center justify-between gap-1.5 rounded-[7px] bg-surface px-2 py-1.5 text-2xs text-ink-2 shadow-[inset_0_0_0_0.5px_var(--line)]">
          <span>挂载 Drive 断点</span>
          <Switch checked={draft.mountDrive} onChange={(mountDrive) => onPatch({ mountDrive })} label="挂载 Google Drive 断点目录" />
        </label>
      </div>
      {draft.mountDrive && (
        <DriveCheckpointInput value={draft.ckptDir} onChange={(ckptDir) => onPatch({ ckptDir })} compact />
      )}
    </div>
  );
}

function SessionCodeEditor({
  code,
  unsafeHit,
  onChange,
  onFillExample,
}: {
  code: string;
  unsafeHit: string | null;
  onChange: (next: string) => void;
  onFillExample: () => void;
}) {
  return (
    <>
      <div className="flex flex-col gap-1">
        <div className="flex items-center justify-between gap-2">
          <span className="text-2xs font-medium text-ink-2">分配后自动执行的 Python / Shell 脚本</span>
          <button type="button" onClick={onFillExample} className="text-2xs font-medium text-accent hover:underline">
            填入断点续训示例
          </button>
        </div>
        <textarea
          rows={3}
          value={code}
          onChange={(e) => onChange(e.target.value)}
          placeholder="留空则只自动开卡、nvidia-smi 验卡并保持心跳；填入训练命令可断线自动续跑"
          className="resize-none rounded-[6px] bg-surface px-2 py-1.5 font-mono text-2xs text-ink shadow-[inset_0_0_0_0.5px_var(--line-strong)] outline-none placeholder:text-ink-3 focus:shadow-[0_0_0_1px_var(--accent)]"
        />
      </div>
      {unsafeHit && (
        <div className="flex items-start gap-1.5 rounded-[7px] bg-warn-soft px-2 py-1.5 text-2xs text-warn">
          <AlertTriangle size={12} strokeWidth={2.2} className="mt-0.5 shrink-0" />
          <span>检测到高危封号词「{unsafeHit}」：严禁在 Colab 运行内网穿透或 SSH 服务。</span>
        </div>
      )}
    </>
  );
}

function SessionConfigForm({
  target,
  session,
  awaitingAuth,
}: {
  target: Account;
  session: ColabSessionView | null;
  awaitingAuth: boolean;
}) {
  const [draft, setDraft] = useState<SessionDraft>(() => ({
    gpu: asGpu(session?.gpu),
    highRAM: session?.high_ram ?? true,
    mountDrive: session?.mount_drive ?? true,
    ckptDir: session?.checkpoint_dir || "colab_checkpoints",
    autoResume: session?.auto_resume ?? true,
    startupCode: session?.startup_code ?? "",
  }));
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    setDraft({
      gpu: asGpu(session?.gpu),
      highRAM: session?.high_ram ?? true,
      mountDrive: session?.mount_drive ?? true,
      ckptDir: session?.checkpoint_dir || "colab_checkpoints",
      autoResume: session?.auto_resume ?? true,
      startupCode: session?.startup_code ?? "",
    });
  }, [target.id, session?.updated_at]);

  const unsafeHit = useMemo(() => detectUnsafeColabSnippet(draft.startupCode), [draft.startupCode]);

  const submit = async () => {
    if (busy || unsafeHit) return;
    setBusy(true);
    try {
      await startColabSession({
        account_id: target.id,
        gpu: draft.gpu,
        high_ram: draft.highRAM,
        mount_drive: draft.mountDrive,
        checkpoint_dir: draft.ckptDir.trim(),
        startup_code: draft.startupCode,
        auto_resume: draft.autoResume,
      });
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex flex-col gap-2">
      <SessionConfigFields draft={draft} onPatch={(p) => setDraft((cur) => ({ ...cur, ...p }))} />
      <SessionCodeEditor
        code={draft.startupCode}
        unsafeHit={unsafeHit}
        onChange={(startupCode) => setDraft((cur) => ({ ...cur, startupCode }))}
        onFillExample={() => setDraft((cur) => ({ ...cur, startupCode: COLAB_RESUME_EXAMPLE }))}
      />
      <Button
        size="sm"
        variant="primary"
        icon={target.has_colab_auth ? Play : KeyRound}
        busy={busy || awaitingAuth}
        disabled={Boolean(unsafeHit)}
        onClick={() => void submit()}
        className="w-full justify-center"
      >
        {awaitingAuth
          ? "等待浏览器完成 Colab 官方授权…"
          : target.has_colab_auth
            ? `一键自动开 ${draft.gpu}${draft.startupCode.trim() ? " 并执行脚本" : ""}`
            : `授权并一键自动开 ${draft.gpu}`}
      </Button>
      <p className="text-2xs text-ink-3">
        走 Google 官方 colab-cli 协议：单号温和蹲卡（绝不自动换号）、错卡自动释放防扣费、支持随时浏览器接管。
      </p>
    </div>
  );
}

/** 单号官方协议自动开卡、实时内核执行与断线重连续跑驾驶舱。 */
export function ColabSessionPanel({
  target,
  onConfirmHold,
  onOpenStudio,
}: {
  target: Account | null;
  onConfirmHold: (held: boolean) => void;
  onOpenStudio: (accountId: number) => void;
}) {
  const sessions = useStore(app, (s) => s.colabSessions);
  const awaitingIds = useStore(app, (s) => s.awaitingColabAuthIds);
  const [nowSec, setNowSec] = useState(() => Math.floor(Date.now() / 1000));

  const session = useMemo(
    () => (target ? sessions.find((x) => x.account_id === target.id) ?? null : null),
    [sessions, target],
  );
  const active = isColabSessionActive(session);
  const cellCount = session?.cells?.length ?? 0;

  useEffect(() => {
    if (!active) return;
    const t = setInterval(() => setNowSec(Math.floor(Date.now() / 1000)), 1000);
    return () => clearInterval(t);
  }, [active]);

  if (!target) {
    return (
      <div className="rounded-[10px] bg-surface-2 p-3 text-xs text-ink-3 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
        请先在上方选择一个账号，即可一键自动申请 A100 并托管续跑。
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-2 rounded-[10px] bg-surface-2 p-2.5 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <button
        type="button"
        onClick={() => {
          onOpenStudio(target.id);
          void openColabWorkspace(target.id);
        }}
        className="flex items-center justify-between gap-2 rounded-[8px] bg-accent-soft px-2.5 py-2 text-left text-xs font-medium text-accent transition-colors duration-[120ms] hover:bg-fill"
      >
        <span className="inline-flex items-center gap-1.5">
          <FileCode2 size={14} strokeWidth={2.1} />
          <span>独立窗口打开多单元格工作台</span>
        </span>
        <span className="shrink-0 font-mono text-2xs tnum">
          {cellCount > 0 ? `${cellCount} 格 ↗` : "导入 .ipynb ↗"}
        </span>
      </button>
      {session && active ? (
        <>
          <SessionStatusHeader session={session} nowSec={nowSec} />
          <SessionConsoleBox logs={session.logs} />
          <ActiveSessionControls session={session} onConfirmHold={onConfirmHold} />
        </>
      ) : (
        <>
          {session?.status === "error" && session.last_error && (
            <div className="flex items-start gap-1.5 rounded-[7px] bg-danger-soft px-2 py-1.5 text-2xs text-danger">
              <RotateCcw size={12} strokeWidth={2.2} className="mt-0.5 shrink-0" />
              <span className="break-all">上次任务停止原因：{session.last_error}</span>
            </div>
          )}
          <SessionConfigForm target={target} session={session} awaitingAuth={awaitingIds.includes(target.id)} />
          {session && session.logs.length > 0 && <SessionConsoleBox logs={session.logs} />}
        </>
      )}
    </div>
  );
}
