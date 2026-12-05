import { AppWindow, ChevronDown, CopyPlus, Pencil, Play, Plus, RefreshCw, Shuffle, Sparkles, Trash2, Zap } from "lucide-react";
import { useMemo, useRef, useState } from "react";
import {
  app, canIdeSandbox, cleanIdleSandboxCache, createSandboxSlot, jumpToAccount, launchSandboxSlot, loadSandboxes,
  removeSandboxSlot, renameSandboxSlot, switchSandboxSlotAccount, syncSandboxSlotFromMain, visibleAccounts,
} from "../lib/app";
import { effectiveTier, fromNow, pct, poolRemaining } from "../lib/format";
import { accountNeedsAuth } from "../lib/health";
import { useNow } from "../lib/hooks";
import { useStore } from "../lib/store";
import { toast } from "../lib/toast";
import type { Account, SandboxSlot } from "../lib/types";
import { Button, IconButton, Tooltip, cx } from "../ui/button";
import { Avatar, TierBadge } from "../ui/display";
import { ConfirmPop, Menu, Popover, type MenuItem } from "../ui/overlay";
import { pickBestRelayAccount } from "./PoolPopover";

const SANDBOX_TIME_TICK_MS = 30_000;
const MAX_SLOT_NAME_LEN = 32;

function pickDefaultSlotAccount(accounts: readonly Account[], selectedId: number): Account | undefined {
  const selected = accounts.find((a) => a.id === selectedId && a.has_token && !a.service_disabled && !accountNeedsAuth(a));
  if (selected) return selected;
  const st = app.get();
  const inUseIds = new Set(st.sandboxes.map((s) => s.account_id).filter((id) => id > 0));
  const best = pickBestRelayAccount(accounts, st.settings, inUseIds);
  if (best) return best;
  return accounts.find((a) => a.has_token && !a.service_disabled && !accountNeedsAuth(a));
}

function SlotNameEditor({ slot }: { slot: SandboxSlot }) {
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(slot.name);

  const commit = async () => {
    setEditing(false);
    const trimmed = draft.trim();
    if (!trimmed || trimmed === slot.name) {
      setDraft(slot.name);
      return;
    }
    const ok = await renameSandboxSlot(slot.id, trimmed);
    if (!ok) setDraft(slot.name);
  };

  if (editing) {
    return (
      <input
        autoFocus
        value={draft}
        maxLength={MAX_SLOT_NAME_LEN}
        onChange={(e) => setDraft(e.target.value)}
        onBlur={() => void commit()}
        onKeyDown={(e) => {
          if (e.key === "Enter" && !e.nativeEvent.isComposing) void commit();
          if (e.key === "Escape") {
            e.stopPropagation();
            setDraft(slot.name);
            setEditing(false);
          }
        }}
        className="h-6 w-36 rounded-[6px] bg-surface px-1.5 text-sm font-semibold text-ink outline-none shadow-[0_0_0_1px_var(--accent)]"
      />
    );
  }
  return (
    <button
      type="button"
      onClick={() => {
        setDraft(slot.name);
        setEditing(true);
      }}
      className="group/name inline-flex min-w-0 items-center gap-1 rounded-[6px] px-1 py-0.5 text-left transition-colors duration-[120ms] hover:bg-fill"
      title="点击重命名沙盒"
    >
      <span className="truncate text-sm font-semibold text-ink">{slot.name}</span>
      <Pencil size={10} strokeWidth={2} className="shrink-0 text-ink-3 opacity-0 transition-opacity duration-[120ms] group-hover/name:opacity-100" />
    </button>
  );
}

function SlotAccountPicker({
  slot,
  accounts,
  busy,
  onDone,
}: {
  slot: SandboxSlot;
  accounts: readonly Account[];
  busy: boolean;
  onDone: () => void;
}) {
  const [open, setOpen] = useState(false);
  const btnRef = useRef<HTMLButtonElement>(null);
  const authed = useMemo(
    () => accounts.filter((a) => a.has_token && !a.service_disabled && !accountNeedsAuth(a)),
    [accounts],
  );
  const items: MenuItem[] = authed.map((a) => {
    const g = poolRemaining(a.quota, "gemini");
    const c = poolRemaining(a.quota, "claude");
    const qHint = g !== null || c !== null ? `G ${g !== null ? pct(g) : "—"}% · C ${c !== null ? pct(c) : "—"}%` : undefined;
    return {
      label: a.email,
      hint: a.id === slot.account_id ? "当前" : qHint,
      disabled: a.id === slot.account_id,
      onSelect: () => {
        onDone();
        void switchSandboxSlotAccount(slot.id, { accountId: a.id });
      },
    };
  });
  return (
    <>
      <Button ref={btnRef} size="xs" icon={Shuffle} disabled={busy || authed.length === 0} onClick={() => setOpen((v) => !v)}>
        选号切入
        <ChevronDown size={11} strokeWidth={2} className="-mr-0.5 text-ink-3" />
      </Button>
      <Popover open={open} onClose={() => setOpen(false)} anchor={btnRef} placement="bottom-end" className="max-h-[260px] w-[260px] overflow-y-auto thin-scroll">
        <Menu onClose={() => setOpen(false)} items={items} />
      </Popover>
    </>
  );
}

function SlotAccountLine({
  slot,
  acc,
  onJump,
}: {
  slot: SandboxSlot;
  acc: Account | undefined;
  onJump: (id: number) => void;
}) {
  const g = acc ? poolRemaining(acc.quota, "gemini") : null;
  const c = acc ? poolRemaining(acc.quota, "claude") : null;
  const tier = acc ? effectiveTier(acc) : "";
  return (
    <div className="mt-2 flex items-center gap-2">
      <Avatar src={acc?.has_avatar ? `/api/accounts/${acc.id}/avatar` : undefined} email={slot.email || "?"} size={22} />
      <button
        type="button"
        disabled={!acc}
        onClick={() => acc && onJump(acc.id)}
        className="min-w-0 flex-1 truncate text-left text-xs font-medium text-ink transition-colors duration-[120ms] hover:text-accent disabled:hover:text-ink"
      >
        {slot.email || "未绑定账号"}
      </button>
      {tier && <TierBadge tier={tier} />}
      {(g !== null || c !== null) && (
        <span className="shrink-0 text-2xs text-ink-3 tnum">
          G {g !== null ? `${pct(g)}%` : "—"} · C {c !== null ? `${pct(c)}%` : "—"}
        </span>
      )}
    </div>
  );
}

function SandboxSlotCard({
  slot,
  accounts,
  nowMs,
  busyId,
  onClosePopover,
}: {
  slot: SandboxSlot;
  accounts: readonly Account[];
  nowMs: number;
  busyId: number | null;
  onClosePopover: () => void;
}) {
  const [confirmDel, setConfirmDel] = useState(false);
  const [confirmSync, setConfirmSync] = useState(false);
  const delRef = useRef<HTMLButtonElement>(null);
  const syncRef = useRef<HTMLButtonElement>(null);
  const acc = useMemo(() => accounts.find((a) => a.id === slot.account_id), [accounts, slot.account_id]);
  const isBusy = busyId === slot.id;
  const anyBusy = busyId !== null;

  return (
    <div className="rounded-[10px] bg-surface-2 p-2.5 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <div className="flex items-center gap-1.5">
        <span className={cx("size-2 shrink-0 rounded-full", slot.running ? "bg-ok-dot" : "bg-ink-3/40")} />
        <SlotNameEditor slot={slot} />
        <span className={cx("shrink-0 rounded-[5px] px-1.5 py-px text-2xs font-medium", slot.running ? "bg-ok-soft text-ok" : "bg-fill text-ink-3")}>
          {slot.running ? "运行中" : "已停止"}
        </span>
        {slot.last_sync_at > 0 && (
          <span className="truncate text-2xs text-ink-3 tnum" title="已同步主客户端历史对话">
            · {fromNow(slot.last_sync_at, nowMs)}同步
          </span>
        )}
        <div className="flex-1" />
        <IconButton
          ref={syncRef}
          icon={RefreshCw}
          size="xs"
          label="增量同步主端新对话到此沙盒"
          disabled={anyBusy}
          onClick={() => (slot.running ? setConfirmSync(true) : void syncSandboxSlotFromMain(slot.id, false))}
        />
        <IconButton ref={delRef} icon={Trash2} size="xs" label="删除该沙盒" disabled={anyBusy} onClick={() => setConfirmDel(true)} />
      </div>

      <SlotAccountLine
        slot={slot}
        acc={acc}
        onJump={(id) => {
          onClosePopover();
          jumpToAccount(id);
        }}
      />

      <div className="mt-2.5 flex flex-wrap items-center gap-1.5">
        <Button size="xs" icon={Play} busy={isBusy} disabled={anyBusy} onClick={() => void launchSandboxSlot(slot.id)}>
          {slot.running ? "唤醒" : "启动"}
        </Button>
        <Tooltip label="自动挑选高额度最优号切入此沙盒（保留全部历史对话）">
          <Button size="xs" variant="primary" icon={Zap} busy={isBusy} disabled={anyBusy} onClick={() => void switchSandboxSlotAccount(slot.id, { next: true })}>
            换号接力
          </Button>
        </Tooltip>
        <SlotAccountPicker slot={slot} accounts={accounts} busy={anyBusy} onDone={onClosePopover} />
      </div>

      <ConfirmPop
        open={confirmSync}
        onClose={() => setConfirmSync(false)}
        anchor={syncRef}
        placement="bottom-end"
        title={`重启「${slot.name}」并同步主端对话？`}
        message="将先优雅关闭此沙盒窗口，增量拉取主客户端最近对话快照后再自动重开（不会影响主端或其它沙盒）。"
        confirmLabel="重启并同步"
        onConfirm={() => void syncSandboxSlotFromMain(slot.id, true)}
      />
      <ConfirmPop
        open={confirmDel}
        onClose={() => setConfirmDel(false)}
        anchor={delRef}
        placement="bottom-end"
        title={`删除沙盒「${slot.name}」？`}
        message={slot.running ? "将先关闭此沙盒窗口，并永久删除其独立沙盒目录与本地对话副本（不影响主客户端与账号本身）。" : "将永久删除该沙盒目录与本地对话副本（不影响主客户端与账号本身）。"}
        confirmLabel="删除沙盒"
        danger
        onConfirm={() => void removeSandboxSlot(slot.id)}
      />
    </div>
  );
}

function SandboxPopoverContent({
  sandboxes,
  accounts,
  runningCount,
  nowMs,
  busySlotId,
  creating,
  creatingKind,
  onCreate,
  onClose,
}: {
  sandboxes: readonly SandboxSlot[];
  accounts: readonly Account[];
  runningCount: number;
  nowMs: number;
  busySlotId: number | null;
  creating: boolean;
  creatingKind: string | undefined;
  onCreate: (cloneFromMain: boolean) => void;
  onClose: () => void;
}) {
  return (
    <>
      <div className="flex items-center justify-between gap-2 pb-2.5">
        <div>
          <p className="text-sm font-semibold text-ink">多开沙盒工作台</p>
          <p className="text-2xs text-ink-3">每个沙盒可独立切号，切号后共享该沙盒全部对话</p>
        </div>
        <div className="flex shrink-0 items-center gap-1">
          <Button size="xs" variant="primary" icon={CopyPlus} busy={creating && creatingKind === "ide-clone"} disabled={creating || busySlotId !== null} onClick={() => onCreate(true)}>
            复制主会话
          </Button>
          <Button size="xs" icon={Plus} busy={creating && creatingKind === "ide"} disabled={creating || busySlotId !== null} onClick={() => onCreate(false)}>
            空白
          </Button>
        </div>
      </div>
      {sandboxes.length === 0 ? (
        <div className="rounded-[10px] bg-surface-2 px-3 py-5 text-center text-xs text-ink-3 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
          <p className="font-medium text-ink-2">还没有独立沙盒</p>
          <p className="mt-1">点右上角「复制主会话」秒建首个沙盒，后续额度用完直接点「换号接力」即可无缝续聊。</p>
        </div>
      ) : (
        <div className="thin-scroll flex max-h-[360px] flex-col gap-2 overflow-y-auto pr-0.5">
          {sandboxes.map((slot) => (
            <SandboxSlotCard
              key={slot.id}
              slot={slot}
              accounts={accounts}
              nowMs={nowMs}
              busyId={busySlotId}
              onClosePopover={onClose}
            />
          ))}
        </div>
      )}
      {sandboxes.length > 0 && (
        <div className="hairline-t mt-2.5 flex items-center justify-between pt-2">
          <span className="text-2xs text-ink-3 tnum">共 {sandboxes.length} 个沙盒 · {runningCount} 个运行中</span>
          <Button size="xs" variant="ghost" icon={Sparkles} onClick={() => void cleanIdleSandboxCache()}>
            清理闲置缓存
          </Button>
        </div>
      )}
    </>
  );
}

export function SandboxButton() {
  const ideSandbox = useStore(app, () => canIdeSandbox());
  const sandboxes = useStore(app, (s) => s.sandboxes);
  const accounts = useStore(app, visibleAccounts);
  const selectedId = useStore(app, (s) => s.selectedId);
  const busySlotId = useStore(app, (s) => s.busySandboxSlotId);
  const openingSandbox = useStore(app, (s) => s.openingSandbox);
  const nowMs = useNow(SANDBOX_TIME_TICK_MS);
  const [open, setOpen] = useState(false);
  const btnRef = useRef<HTMLButtonElement>(null);

  if (!ideSandbox) return null;
  const runningCount = sandboxes.filter((s) => s.running).length;
  const creating = openingSandbox?.kind === "ide" || openingSandbox?.kind === "ide-clone";

  const createQuick = (cloneFromMain: boolean) => {
    const acc = pickDefaultSlotAccount(accounts, selectedId);
    if (!acc) {
      toast.info("请先授权至少一个账号，再创建多开沙盒");
      return;
    }
    void createSandboxSlot(acc.id, cloneFromMain);
  };

  return (
    <>
      <Tooltip label="管理多开沙盒：复制主端会话、独立多开并在沙盒内随时切号共享对话">
        <button
          ref={btnRef}
          type="button"
          onClick={() => {
            const next = !open;
            setOpen(next);
            if (next) void loadSandboxes();
          }}
          className={cx(
            "inline-flex h-7 items-center gap-1.5 rounded-full bg-surface px-2.5 text-xs font-medium shadow-raised transition-colors duration-[120ms] hover:bg-fill",
            runningCount > 0 ? "text-ink" : "text-ink-2",
          )}
        >
          <span className={cx("size-1.5 rounded-full", runningCount > 0 ? "bg-ok-dot" : "bg-ink-3/50")} />
          <AppWindow size={12} strokeWidth={2} className="text-ink-3" />
          <span className="tnum">
            {runningCount > 0 ? `${runningCount} 沙盒运行` : sandboxes.length > 0 ? `沙盒 · ${sandboxes.length}` : "沙盒"}
          </span>
        </button>
      </Tooltip>
      <Popover open={open} onClose={() => setOpen(false)} anchor={btnRef} placement="bottom-start" className="w-[396px] p-3">
        <SandboxPopoverContent
          sandboxes={sandboxes}
          accounts={accounts}
          runningCount={runningCount}
          nowMs={nowMs}
          busySlotId={busySlotId}
          creating={creating}
          creatingKind={openingSandbox?.kind}
          onCreate={createQuick}
          onClose={() => setOpen(false)}
        />
      </Popover>
    </>
  );
}
