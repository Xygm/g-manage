import { ArrowDown, ArrowRightLeft, Cpu, KeyRound, Send, Terminal } from "lucide-react";
import { useLayoutEffect, useRef, useState } from "react";
import type { ColabPendingInput, ColabSessionView } from "../lib/types";
import { Button, cx } from "../ui/button";

const STICK_BOTTOM_THRESHOLD_PX = 36;

export function fmtMemGiB(mib: number): string {
  return `${(mib / 1024).toFixed(1)} GB`;
}

/**
 * 日志输出框智能贴底跟随滚动：
 * - 默认贴底自动滚动（含环形缓冲区满行滚动更新与 \r 末行原地刷新）；
 * - 用户手动向上翻阅历史日志（距底部 > 36px）时暂停自动拉回，滚回底部或点击「最新输出」即恢复跟随。
 */
export function useAutoFollowLogScroll<T extends HTMLElement>(lines: readonly string[], open = true) {
  const boxRef = useRef<T>(null);
  const stickRef = useRef(true);
  const [isAtBottom, setIsAtBottom] = useState(true);
  const lastLine = lines.length > 0 ? lines[lines.length - 1] : "";

  const onScroll = () => {
    const el = boxRef.current;
    if (!el) return;
    const near = el.scrollHeight - el.scrollTop - el.clientHeight <= STICK_BOTTOM_THRESHOLD_PX;
    stickRef.current = near;
    setIsAtBottom((prev) => (prev === near ? prev : near));
  };

  const scrollToBottom = () => {
    stickRef.current = true;
    setIsAtBottom(true);
    const el = boxRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  };

  useLayoutEffect(() => {
    if (!open) return;
    if (lines.length === 0) {
      stickRef.current = true;
      setIsAtBottom(true);
      return;
    }
    const el = boxRef.current;
    if (el && stickRef.current) {
      el.scrollTop = el.scrollHeight;
    }
  }, [open, lines, lines.length, lastLine]);

  return { boxRef, isAtBottom, onScroll, scrollToBottom };
}

export function FollowBottomButton({ visible, onClick }: { visible: boolean; onClick: () => void }) {
  if (!visible) return null;
  return (
    <button
      type="button"
      onClick={onClick}
      className="inline-flex items-center gap-1 rounded-[5px] bg-accent-soft px-1.5 py-0.5 text-2xs font-medium text-accent transition-colors duration-[120ms] hover:bg-fill"
    >
      <ArrowDown size={10} strokeWidth={2.3} />
      <span>最新输出</span>
    </button>
  );
}

/** 紧贴单元格 1 上方的「执行目标实例锚点条」：明确展示下方单元格当前绑定哪台云端实例，支持多实例一键切换。 */
export function NotebookTargetRuntimeBar({
  session,
  isExecuting,
  busySwitch,
  onSwitchEndpoint,
  onConnectDefault,
}: {
  session: ColabSessionView | null;
  isExecuting: boolean;
  busySwitch: boolean;
  onSwitchEndpoint: (endpoint: string) => void;
  onConnectDefault: () => void;
}) {
  const wl = session?.workload;
  const runtimes = wl?.all_runtimes ?? [];
  const boundEp = session?.endpoint || "";
  const isWaiting = !boundEp && (session?.status === "starting" || session?.status === "hunting" || session?.status === "reconnecting");
  const gpuLabel = session?.assigned_gpu || wl?.gpu_name || wl?.accelerator || session?.gpu || "";

  return (
    <div className="flex flex-wrap items-center justify-between gap-2 rounded-[10px] bg-surface-2 px-3 py-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <div className="flex min-w-0 flex-wrap items-center gap-2 text-xs">
        <span
          className={cx(
            "size-2 shrink-0 rounded-full",
            boundEp ? "bg-ok-dot" : isWaiting ? "bg-warn-dot breathe" : "bg-ink-3",
          )}
        />
        <span className="font-medium text-ink-2">下方单元格执行目标：</span>
        {boundEp ? (
          <>
            {gpuLabel && (
              <span className="inline-flex items-center gap-1 rounded-[5px] bg-ok-soft px-1.5 py-0.5 font-mono text-2xs font-medium text-ok">
                <Cpu size={10} />
                <span>{gpuLabel}</span>
              </span>
            )}
            <code className="selectable rounded-[5px] bg-surface px-1.5 py-0.5 font-mono text-2xs font-medium text-ink shadow-[inset_0_0_0_0.5px_var(--line)]">
              {boundEp}
            </code>
            {session?.kernel_id && (
              <span className="font-mono text-2xs tnum text-ink-3">内核 {session.kernel_id.slice(0, 8)}</span>
            )}
          </>
        ) : isWaiting ? (
          <span className="text-warn">正在申请新实例，就绪后自动绑定下方单元格（不会自动运行代码）</span>
        ) : wl?.endpoint ? (
          <span className="text-ink-3">
            尚未绑定托管内核（云端检测到 <code className="font-mono text-ink-2">{wl.endpoint}</code>，点「绑定此卡」即可只连不跑）
          </span>
        ) : (
          <span className="text-ink-3">尚未连接 GPU 实例（点上方「连接」抢卡待命，或直接点单元格 ▶ 运行）</span>
        )}
      </div>
      <div className="flex shrink-0 flex-wrap items-center gap-1">
        {!boundEp && !isWaiting && wl?.endpoint && (
          <Button size="xs" variant="secondary" icon={ArrowRightLeft} busy={busySwitch} onClick={onConnectDefault}>
            绑定此卡
          </Button>
        )}
        {runtimes.length > 1 &&
          runtimes.map((rt, idx) => {
            const active = rt.endpoint === boundEp;
            return (
              <button
                key={rt.endpoint}
                type="button"
                disabled={active || isExecuting || busySwitch}
                onClick={() => onSwitchEndpoint(rt.endpoint)}
                title={active ? `当前下方单元格正运行在 ${rt.endpoint}` : `切换下方单元格到 ${rt.endpoint}`}
                className={cx(
                  "inline-flex h-6 items-center gap-1 rounded-[6px] px-2 font-mono text-2xs font-medium transition-colors duration-[120ms]",
                  active
                    ? "bg-accent text-white"
                    : "bg-surface text-ink-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)] hover:bg-fill disabled:opacity-40",
                )}
              >
                <span className="tnum">实例 {idx + 1}</span>
                <span>· {rt.endpoint.slice(-8)}</span>
                {active && <span>(当前)</span>}
              </button>
            );
          })}
      </div>
    </div>
  );
}

/** 单元格执行遇到 Python input() / getpass.getpass() 时显示的就地非阻塞输入框。 */
export function CellStdinPromptBar({
  pending,
  onSubmit,
}: {
  pending: ColabPendingInput;
  onSubmit: (value: string) => Promise<void>;
}) {
  const [val, setVal] = useState("");
  const [busy, setBusy] = useState(false);

  const send = async () => {
    if (busy) return;
    setBusy(true);
    try {
      await onSubmit(val);
      setVal("");
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="mx-2.5 mb-2 flex flex-col gap-1.5 rounded-[8px] bg-accent-soft px-2.5 py-2 shadow-[inset_0_0_0_0.5px_var(--accent)]">
      <div className="flex items-center gap-1.5 text-2xs font-medium text-accent">
        {pending.password ? <KeyRound size={12} /> : <Terminal size={12} />}
        <span>
          {pending.prompt || (pending.password ? "单元格正在通过 getpass 请求密钥输入（不会回显到日志）：" : "单元格正在等待终端输入：")}
        </span>
      </div>
      <div className="flex items-center gap-1.5">
        <input
          type={pending.password ? "password" : "text"}
          autoFocus
          value={val}
          onChange={(e) => setVal(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              void send();
            }
          }}
          placeholder={pending.password ? "输入密钥 / Token 后按回车提交…" : "输入内容后按回车提交…"}
          className="h-7 min-w-0 flex-1 rounded-[6px] bg-surface px-2.5 font-mono text-xs text-ink shadow-[inset_0_0_0_0.5px_var(--line-strong)] outline-none placeholder:text-ink-3 focus:shadow-[0_0_0_1px_var(--accent)]"
        />
        <Button size="xs" variant="primary" icon={Send} busy={busy} onClick={() => void send()}>
          提交
        </Button>
      </div>
    </div>
  );
}
