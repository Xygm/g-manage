import { AnimatePresence, LayoutGroup, motion } from "motion/react";
import {
  AlertTriangle, AppWindow, ArrowUpRight, Check, ChevronDown, Clock, Copy, CopyPlus, Crown, ExternalLink, Eye, EyeOff, FileCode2, Globe, KeyRound, Lock, Mail,
  MoreHorizontal, Pencil, Plus, RefreshCw, Share2, Shield, ShieldCheck, Shuffle, Terminal, Trash2, UserPlus, Users, X,
} from "lucide-react";
import { useEffect, useRef, useState } from "react";
import {
  appealAccount, app, authorize, cancelAwaitAuth, cancelPasswordChange, canIdeSandbox, canSwitch, canWslSandbox, checkAccountService,
  CLIENTS, clientRestartsOnSwitch, clientsOf, confirmPasswordChange, copyPassword, copyPlain, copyTotp, createSandboxSlot, deleteWithUndo,
  detachOneChrome, familyGroupIdsOf, familyTopology, inputOf, isColabSessionActive, jumpToAccount, launchSandboxSlot, markChanged,
  openAccountColab, openColabSessionBrowser, openColabWorkspace, openIdeSandbox, openShareExport, openTarget, openUrl, openWslSandbox,
  patchPerks, refreshColabOne, refreshOne, refreshPerksOne, regeneratePassword, reveal, revealTotpSecret, runExportRtJson, saveAccount,
  setTagColor, setTags, startPasswordChange, switchClient, switchSandboxSlotAccount, unlock, visibleAccounts,
} from "../lib/app";
import { formatColabRuntimeEst, hasColabGPU } from "../lib/colab";
import {
  apiCreditAmountLabel, calendarDaysUntil, canonicalGmail, currentMonthStr, effectiveRegion, effectiveTier, familyCooldownOf,
  fmtCountdown, fmtTime, fromNow, humanQuotaError, isPaidTier, isUltraTier, pct, REGION_CHOICES, regionLabel, sameGoogleEmail,
  shortGroupName, tierLabel, todayStr, windowLabel,
} from "../lib/format";
import { accountNeedsAuth, billingAlertOf, familyAlertOf, healthOf, openFamilySeatsOf, type LinkedChild, type LinkedManager } from "../lib/health";
import { modLabel } from "../lib/bridge";
import { useNow } from "../lib/hooks";
import { useStore, shallowEqual } from "../lib/store";
import { fade, shake, spring, swap } from "../lib/motion";
import { errText } from "../lib/toast";
import type { Account, ClientStatus, ColabBookmark, FamilyRosterMember, FamilySeat, SandboxSlot } from "../lib/types";
import { Button, CopyButton, IconButton, Tooltip, cx, useFlash } from "../ui/button";
import { Avatar, MiniRing, Pill, QuotaBar, TAG_HUES, TagChip, TierBadge, TotpDigits, TotpRing, tagHue } from "../ui/display";
import { Collapse } from "../ui/form";
import { AutoHeight, Card, CardTitle } from "../ui/layout";
import { ConfirmPop, Menu, Popover, type MenuItem } from "../ui/overlay";
import { ProxyProbeButton } from "../ui/ProxyProbeButton";
import { AccountActivityCard } from "./ActivityPopover";

export function Inspector({ id, inDrawer }: { id: number; inDrawer?: boolean }) {
  const a = useStore(app, (s) => (s.hidden.includes(id) ? undefined : s.accounts.find((x) => x.id === id)));
  if (!a) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-2 p-8 text-center text-ink-3">
        <ShieldCheck size={26} strokeWidth={1.5} />
        <p className="text-sm">选一个号，这里显示它的详情</p>
      </div>
    );
  }
  const urgentBill = Boolean(billingAlertOf(a)?.urgent);
  return (
    <div className="flex h-full flex-col">
      <InspectorHeader a={a} inDrawer={inDrawer} />
      {/* 换号时不滑动整栏，框架不动，内容 110ms 轻淡入。
          卡片一律不被压缩：展开动画外层带 overflow-hidden，内容超出窗口时会被压扁裁掉，应改为整栏滚动 */}
      <motion.div key={a.id} initial={{ opacity: 0.4 }} animate={{ opacity: 1, transition: { duration: 0.11 } }} className="thin-scroll flex min-h-0 flex-1 flex-col gap-1.5 overflow-y-auto p-1.5 pt-0 *:shrink-0">
        <AuthCard a={a} />
        <ServiceCard a={a} />
        {urgentBill && <PerksCard a={a} />}
        <StatusCard a={a} />
        <CredentialsCard a={a} />
        <QuotaCard a={a} />
        {!urgentBill && <PerksCard a={a} />}
        <DetailsCard a={a} />
        <AccountActivityCard accountId={a.id} />
      </motion.div>
    </div>
  );
}

/* ───────── 头部：身份 + 主操作 ───────── */

function InspectorHeader({ a, inDrawer }: { a: Account; inDrawer?: boolean }) {
  const clients = useStore(app, (s) => clientsOf(s, a.id), (x, y) => x.length === y.length && x.every((c, i) => c.target === y[i].target));
  const flashAt = useStore(app, (s) => (s.flash?.id === a.id ? s.flash.at : 0));
  return (
    <div className="relative px-4 pb-3 pt-4">
      {flashAt > 0 && <motion.span key={flashAt} initial={{ opacity: 1 }} animate={{ opacity: 0, transition: { duration: 0.6 } }} className="pointer-events-none absolute inset-1.5 rounded-[10px] bg-ok-soft" />}
      <div className="relative flex items-start gap-3">
        <Avatar src={a.has_avatar ? `/api/accounts/${a.id}/avatar` : undefined} email={a.email} size={40} />
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1">
            <h2 className="selectable truncate text-md font-semibold text-ink">{a.email}</h2>
            <CopyButton label="复制邮箱" onCopy={() => copyPlain(a.email, "邮箱已复制")} />
          </div>
          <NoteEditor a={a} />
        </div>
        {inDrawer && <IconButton icon={X} label="关闭" kbd="Esc" onClick={() => app.set({ selectedId: 0, unlockFor: null })} className="-mr-1 -mt-1" />}
      </div>
      {(clients.length > 0 || a.sandbox_ide || a.sandbox_wsl) && (
        <div className="relative mt-2 flex flex-wrap gap-1">
          {clients.map((c) => (
            <span key={c.target} className="inline-flex h-5 items-center gap-1 rounded-full bg-accent-soft px-2 text-xs font-medium text-accent">
              <span className="size-1.5 rounded-full bg-accent" />
              {CLIENTS[c.target].name} 正在用
            </span>
          ))}
          {a.sandbox_slots?.length ? (
            a.sandbox_slots.map((slotName) => (
              <span key={slotName} className="inline-flex h-5 items-center gap-1 rounded-full bg-ok-soft px-2 text-xs font-medium text-ok">
                <span className="size-1.5 rounded-full bg-ok-dot" />
                {slotName} 运行中
              </span>
            ))
          ) : a.sandbox_ide ? (
            <span className="inline-flex h-5 items-center gap-1 rounded-full bg-ok-soft px-2 text-xs font-medium text-ok">
              <span className="size-1.5 rounded-full bg-ok-dot" />
              独立沙盒 IDE 运行中
            </span>
          ) : null}
          {a.sandbox_wsl && (
            <span className="inline-flex h-5 items-center gap-1 rounded-full bg-ok-soft px-2 text-xs font-medium text-ok">
              <span className="size-1.5 rounded-full bg-ok-dot" />
              独立沙盒 WSL 运行中
            </span>
          )}
        </div>
      )}
      <TagEditor a={a} />
      <ActionsRow a={a} />
    </div>
  );
}

function NoteEditor({ a }: { a: Account }) {
  const [editing, setEditing] = useState(false);
  const [val, setVal] = useState(a.note);
  const ref = useRef<HTMLInputElement>(null);
  useEffect(() => setVal(a.note), [a.note, a.id]);
  useEffect(() => {
    if (editing) ref.current?.select();
  }, [editing]);
  const commit = async () => {
    setEditing(false);
    const note = val.trim();
    if (note === a.note) return;
    try {
      await saveAccount({ ...inputOf(a), note }, a.id);
    } catch (e) {
      setVal(a.note);
      import("../lib/toast").then(({ toast }) => toast.err(errText(e)));
    }
  };
  if (editing) {
    return (
      <input
        ref={ref}
        value={val}
        maxLength={200}
        onChange={(e) => setVal(e.target.value)}
        onBlur={commit}
        onKeyDown={(e) => {
          if (e.key === "Enter" && !e.nativeEvent.isComposing) commit();
          if (e.key === "Escape") {
            e.stopPropagation();
            setVal(a.note);
            setEditing(false);
          }
        }}
        placeholder="用途、来源、状态…"
        className="-ml-1 mt-0.5 h-6 w-full rounded-[6px] bg-fill px-1 text-sm text-ink outline-none focus:shadow-[0_0_0_1px_var(--accent)]"
      />
    );
  }
  return (
    <button type="button" onClick={() => setEditing(true)} className={cx("-ml-1 mt-0.5 block max-w-full truncate rounded-[6px] px-1 text-left text-sm transition-colors duration-[120ms] hover:bg-fill", a.note ? "text-ink-2" : "text-ink-3")}>
      {a.note || "加个备注"}
    </button>
  );
}

function TagEditor({ a }: { a: Account }) {
  const colors = useStore(app, (s) => s.settings?.tag_colors);
  const allTags = useStore(app, (s) => [...new Set(s.accounts.flatMap((x) => x.tags))].sort().join("\n"));
  const [adding, setAdding] = useState(false);
  const [val, setVal] = useState("");
  const inputRef = useRef<HTMLInputElement>(null);
  const suggestions = allTags ? allTags.split("\n").filter((t) => !a.tags.includes(t) && (!val || t.toLowerCase().includes(val.toLowerCase()))).slice(0, 6) : [];

  const add = (t: string, keepOpen: boolean) => {
    const tag = t.trim();
    if (tag && !a.tags.some((x) => x.toLowerCase() === tag.toLowerCase())) setTags(a, [...a.tags, tag]);
    setVal("");
    if (!keepOpen) setAdding(false);
    else requestAnimationFrame(() => inputRef.current?.focus());
  };

  return (
    <LayoutGroup id={`tags-${a.id}`}>
      <div className="relative mt-2.5 flex flex-wrap items-center gap-1">
        <AnimatePresence initial={false} mode="popLayout">
          {a.tags.map((t) => (
            <motion.span key={t} layout initial={{ opacity: 0, scale: 0.8 }} animate={{ opacity: 1, scale: 1, transition: spring.pop }} exit={{ opacity: 0, scale: 0.8, transition: fade.out }} transition={spring.snap} className="group/tag inline-flex">
              <TagChip tag={t} hue={tagHue(t, colors)} className="pr-1">
                <span className="sr-only">标签</span>
              </TagChip>
              <span className="-ml-[18px] flex items-center opacity-0 transition-opacity duration-[120ms] group-hover/tag:opacity-100 focus-within:opacity-100">
                <button type="button" aria-label={`移除标签 ${t}`} onClick={() => setTags(a, a.tags.filter((x) => x !== t))} className="grid size-4 place-items-center rounded-full bg-surface text-ink-3 shadow-thumb hover:text-danger">
                  <X size={9} strokeWidth={2.6} />
                </button>
              </span>
            </motion.span>
          ))}
          {adding ? (
            <motion.span key="__input" layout initial={{ opacity: 0, width: 40 }} animate={{ opacity: 1, width: 126, transition: spring.snap }} exit={{ opacity: 0, transition: fade.out }} className="relative">
              <input
                ref={inputRef}
                autoFocus
                value={val}
                maxLength={30}
                onChange={(e) => setVal(e.target.value)}
                onBlur={() => add(inputRef.current?.value ?? "", false)}
                onKeyDown={(e) => {
                  if (e.nativeEvent.isComposing) return;
                  if (e.key === "Enter") {
                    e.preventDefault();
                    add(val, true);
                  }
                  if (e.key === "Escape") {
                    e.stopPropagation();
                    setVal("");
                    setAdding(false);
                  }
                }}
                placeholder="标签，回车添加"
                className="h-5 w-full rounded-full bg-fill px-2 text-xs text-ink outline-none focus:shadow-[0_0_0_1px_var(--accent)]"
              />
              {suggestions.length > 0 && (
                <div
                  onMouseDown={(e) => e.preventDefault()}
                  className="absolute left-0 top-6 z-10 flex w-max max-w-[240px] flex-wrap gap-1 rounded-[10px] bg-surface p-1.5 shadow-pop"
                >
                  {suggestions.map((t) => (
                    <TagChip key={t} tag={t} hue={tagHue(t, colors)} onClick={() => add(t, true)} />
                  ))}
                </div>
              )}
            </motion.span>
          ) : (
            <motion.button
              key="__add"
              layout
              type="button"
              transition={spring.snap}
              onClick={() => setAdding(true)}
              className="inline-flex h-5 items-center gap-0.5 rounded-full px-1.5 text-xs text-ink-3 shadow-[inset_0_0_0_1px_var(--line-strong)] transition-colors duration-[120ms] hover:bg-fill hover:text-ink-2"
            >
              <Plus size={11} strokeWidth={2.2} /> 标签
            </motion.button>
          )}
        </AnimatePresence>
        {a.tags.length > 0 && <TagColorButton tags={a.tags} />}
      </div>
    </LayoutGroup>
  );
}

/** 标签换色：一个小入口，展开后对每个标签选色。 */
function TagColorButton({ tags }: { tags: string[] }) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLButtonElement>(null);
  const colors = useStore(app, (s) => s.settings?.tag_colors);
  return (
    <>
      <Tooltip label="给标签换颜色">
        <button ref={ref} type="button" aria-label="给标签换颜色" onClick={() => setOpen((v) => !v)} className="grid size-5 place-items-center rounded-full text-ink-3 transition-colors duration-[120ms] hover:bg-fill hover:text-ink-2">
          <span className="size-2.5 rounded-full bg-[conic-gradient(#3b82f6,#8b5cf6,#f43f5e,#f59e0b,#10b981,#3b82f6)]" />
        </button>
      </Tooltip>
      <Popover open={open} onClose={() => setOpen(false)} anchor={ref} placement="bottom-start" className="w-[260px] p-2">
        <div className="flex flex-col gap-2">
          {tags.map((t) => (
            <div key={t} className="flex items-center gap-2">
              <TagChip tag={t} hue={tagHue(t, colors)} className="min-w-0 flex-1" />
              <HuePicker tag={t} inline />
            </div>
          ))}
        </div>
      </Popover>
    </>
  );
}

function HuePicker({ tag, inline, onDone }: { tag: string; inline?: boolean; onDone?: () => void }) {
  const colors = useStore(app, (s) => s.settings?.tag_colors);
  const current = tagHue(tag, colors);
  return (
    <div className={cx("flex items-center gap-1", !inline && "p-1")}>
      {TAG_HUES.map((h) => (
        <motion.button
          key={h.id}
          type="button"
          data-hue={h.id}
          title={h.label}
          aria-label={h.label}
          whileTap={{ scale: 0.85 }}
          transition={spring.press}
          onClick={() => {
            setTagColor(tag, h.id);
            onDone?.();
          }}
          className="tag grid size-[18px] place-items-center rounded-full !bg-[var(--h-dot)]"
        >
          {current === h.id && <Check size={10} strokeWidth={3} className="text-white" />}
        </motion.button>
      ))}
    </div>
  );
}

function buildSandboxMenuItems(a: Account, slots: readonly SandboxSlot[]): (MenuItem | "sep")[] {
  const slotItems: MenuItem[] = slots.map((s) => {
    const same = s.account_id === a.id;
    const prevShort = s.email ? s.email.split("@")[0] : "空闲";
    return {
      icon: AppWindow,
      label: same ? `打开 ${s.name}` : `切到 ${s.name}`,
      hint: same ? (s.running ? "运行中" : "已绑定") : s.running ? `${prevShort} · 切号共享对话` : `${prevShort} · 共享对话`,
      onSelect: () => (same ? void launchSandboxSlot(s.id) : void switchSandboxSlotAccount(s.id, { accountId: a.id })),
    };
  });
  return [
    ...slotItems,
    { icon: CopyPlus, label: "复制主端会话并新建沙盒", hint: "克隆接力", onSelect: () => void createSandboxSlot(a.id, true) },
    { icon: AppWindow, label: "新建空白沙盒并打开", hint: "独立多开", onSelect: () => void createSandboxSlot(a.id, false) },
  ];
}

function buildMoreMenuItems(
  a: Account,
  opts: { needAuth: boolean; ideSandbox: boolean; wslSandbox: boolean; slots: readonly SandboxSlot[]; familyIds: number[]; onProbeService: () => void },
): (MenuItem | "sep")[] {
  const { needAuth, ideSandbox, wslSandbox, slots, familyIds, onProbeService } = opts;
  return [
    { icon: Pencil, label: "编辑资料", kbd: modLabel("E"), onSelect: () => app.set({ sheet: { kind: "edit", id: a.id } }) },
    ...(a.has_token && !needAuth && ideSandbox ? buildSandboxMenuItems(a, slots) : []),
    ...(a.has_token && !needAuth && wslSandbox
      ? [{ icon: Terminal, label: "沙盒多开 WSL CLI 终端", hint: "独立终端", onSelect: () => openWslSandbox(a) }]
      : []),
    { icon: Share2, label: "导出这个号的分享包…", onSelect: () => openShareExport([a.id]) },
    { icon: Copy, label: "复制这个号的 RTjson", onSelect: () => void runExportRtJson([a.id]) },
    ...(familyIds.length >= 2
      ? [
          {
            icon: Users,
            label: `导出所在家庭组整车（${familyIds.length} 个号）…`,
            onSelect: () => openShareExport(familyIds),
          },
        ]
      : []),
    ...(a.has_token ? [{ icon: RefreshCw, label: "刷新额度", kbd: modLabel("R"), onSelect: () => refreshOne(a.id) }] : []),
    ...(!a.chrome_profile ? [{ icon: Crown, label: "同步会员权益", onSelect: () => refreshPerksOne(a) }] : []),
    ...(a.has_token && !needAuth
      ? [
          {
            icon: ShieldCheck,
            label: a.service_disabled ? "重新检测服务" : "检测服务可用性…",
            onSelect: () => (a.service_disabled ? checkAccountService(a) : onProbeService()),
          },
        ]
      : []),
    ...(a.has_token && !needAuth ? [{ icon: Shield, label: "重新授权", onSelect: () => authorize(a) }] : []),
    { icon: KeyRound, label: "打开 Google 改密页", onSelect: () => openTarget(a, "password") },
    "sep",
    { icon: Trash2, label: "移出这个号", kbd: modLabel("⌫"), danger: true, onSelect: () => deleteWithUndo(a) },
  ];
}

function AccountColabActionButton({ a }: { a: Account }) {
  const managed = useStore(app, (s) => s.colabSessions.find((x) => x.account_id === a.id));
  const active = isColabSessionActive(managed);
  const running = managed?.status === "running" || managed?.status === "executing";
  if (active) {
    return (
      <Tooltip label="该号云端 Colab 实例托管中，点击在独立窗口打开多单元格工作台" kbd={modLabel("B")}>
        <Button
          variant={running ? "secondary" : "warn"}
          onClick={() => void openColabWorkspace(a.id)}
          className={cx(running && "!bg-ok-soft !text-ok hover:!brightness-95")}
        >
          <span className={cx("size-1.5 rounded-full breathe", running ? "bg-ok-dot" : "bg-warn-dot")} />
          <span>Colab {managed?.gpu || "A100"} 工作台</span>
        </Button>
      </Tooltip>
    );
  }
  return (
    <Tooltip label="在独立窗口打开该号 Colab A100 多单元格工作台" kbd={modLabel("B")}>
      <Button variant="soft" icon={FileCode2} onClick={() => void openColabWorkspace(a.id)}>
        Colab 工作台
      </Button>
    </Tooltip>
  );
}

function ActionsRow({ a }: { a: Account }) {
  const needAuth = accountNeedsAuth(a);
  const awaiting = useStore(app, (s) => s.awaitingAuth.includes(a.id));
  const switchable = useStore(app, () => canSwitch());
  const ideSandbox = useStore(app, () => canIdeSandbox());
  const wslSandbox = useStore(app, () => canWslSandbox());
  const slots = useStore(app, (s) => s.sandboxes);
  const openingIde = useStore(app, (s) => s.openingSandbox?.id === a.id && (s.openingSandbox.kind === "ide" || s.openingSandbox.kind === "ide-clone"));
  const familyIds = useStore(app, (s) => familyGroupIdsOf(s, a.id), shallowEqual);
  const [more, setMore] = useState(false);
  const [confirmProbe, setConfirmProbe] = useState(false);
  const moreRef = useRef<HTMLButtonElement>(null);
  const moreItems = buildMoreMenuItems(a, {
    needAuth,
    ideSandbox,
    wslSandbox,
    slots,
    familyIds,
    onProbeService: () => setConfirmProbe(true),
  });
  return (
    <div className="relative mt-3 flex flex-wrap items-center gap-1.5">
      {needAuth && !awaiting && (
        <Button variant="primary" icon={Shield} onClick={() => authorize(a)}>
          {a.has_token ? "重新授权" : "去授权"}
        </Button>
      )}
      <Button icon={Globe} onClick={() => openTarget(a, "browser")}>
        浏览器
      </Button>
      <Button icon={Mail} onClick={() => openTarget(a, "mail")}>
        Gmail
      </Button>
      <AccountColabActionButton a={a} />
      {switchable && a.has_token && !needAuth && <SwitchButton a={a} />}
      {!switchable && ideSandbox && a.has_token && !needAuth && (
        <Tooltip label="不关闭现有窗口，用这个号的独立沙盒与独立指纹打开新 IDE 窗口">
          <Button icon={AppWindow} busy={openingIde} onClick={() => openIdeSandbox(a)}>
            {openingIde ? "正在启动…" : "沙盒开 IDE"}
          </Button>
        </Tooltip>
      )}
      <div className="flex-1" />
      <IconButton ref={moreRef} icon={MoreHorizontal} label="更多操作" active={more} onClick={() => setMore((v) => !v)} />
      <Popover open={more} onClose={() => setMore(false)} anchor={moreRef}>
        <Menu onClose={() => setMore(false)} items={moreItems} />
      </Popover>
      <ConfirmPop
        open={confirmProbe}
        onClose={() => setConfirmProbe(false)}
        anchor={moreRef}
        placement="bottom-end"
        title="确定发送对话探测包？"
        message="该号目前未显示停用。此操作会由程序直接向 Google 发送一条测试消息（非官方客户端请求），频繁使用可能增加风控风险；平时点「刷新额度」即可。"
        confirmLabel="仍要检测"
        danger
        onConfirm={() => checkAccountService(a, true)}
      />
    </div>
  );
}

function buildSwitchMenuItems(
  a: Account,
  clients: readonly ClientStatus[],
  slots: readonly SandboxSlot[],
  ideSandbox: boolean,
  wslSandbox: boolean,
  onSelectClient: (c: ClientStatus) => void,
): (MenuItem | "sep")[] {
  const hasSandboxItems = ideSandbox || wslSandbox;
  return [
    ...clients.map((c) => ({
      label: `切到 ${CLIENTS[c.target].name}`,
      hint: c.account_id === a.id ? "正在用" : clientRestartsOnSwitch(c.target) && c.running ? "会重启" : undefined,
      disabled: c.account_id === a.id,
      onSelect: () => onSelectClient(c),
    })),
    ...(clients.length > 0 && hasSandboxItems ? ["sep" as const] : []),
    ...(ideSandbox ? buildSandboxMenuItems(a, slots) : []),
    ...(wslSandbox
      ? [{ icon: Terminal, label: "沙盒多开 WSL CLI 终端", hint: "独立终端", onSelect: () => openWslSandbox(a) }]
      : []),
  ];
}

function SwitchButton({ a }: { a: Account }) {
  const clients = useStore(app, (s) => s.clients.filter((c) => c.installed), (x, y) => JSON.stringify(x) === JSON.stringify(y));
  const slots = useStore(app, (s) => s.sandboxes);
  const switching = useStore(app, (s) => s.switching);
  const busySlot = useStore(app, (s) => s.busySandboxSlotId !== null);
  const ideSandbox = useStore(app, () => canIdeSandbox());
  const wslSandbox = useStore(app, () => canWslSandbox());
  const openingSb = useStore(app, (s) => (s.openingSandbox?.id === a.id ? s.openingSandbox.kind : null));
  const [open, setOpen] = useState(false);
  const [confirm, setConfirm] = useState<ClientStatus | null>(null);
  const ref = useRef<HTMLButtonElement>(null);
  const hasSandboxItems = ideSandbox || wslSandbox;
  if (!clients.length && !hasSandboxItems) return null;

  const go = (c: ClientStatus) => {
    if (c.account_id === a.id) return;
    if (clientRestartsOnSwitch(c.target) && c.running) setConfirm(c);
    else switchClient(a, c.target);
  };
  const isBusy = !!switching || !!openingSb || busySlot;
  const busyLabel = switching
    ? `正在切换 ${CLIENTS[switching].short}…`
    : openingSb === "ide-clone"
      ? "正在复制会话并启动…"
      : openingSb === "ide"
        ? "正在新建沙盒…"
        : busySlot
          ? "正在切换沙盒账号…"
          : openingSb === "wsl"
            ? "正在启动沙盒终端…"
            : null;

  if (clients.length === 1 && !hasSandboxItems) {
    const c = clients[0];
    const current = c.account_id === a.id;
    return (
      <>
        <Tooltip label={current ? `${CLIENTS[c.target].name} 当前正在用这个号` : `把 ${CLIENTS[c.target].name} 切到这个号`}>
          <Button ref={ref} icon={current ? Check : Shuffle} busy={isBusy} disabled={current} onClick={() => go(c)}>
            {busyLabel ?? (current ? `${CLIENTS[c.target].short} 正在用` : `切到 ${CLIENTS[c.target].short}`)}
          </Button>
        </Tooltip>
        <SwitchConfirm c={confirm} a={a} anchor={ref} onClose={() => setConfirm(null)} />
      </>
    );
  }
  const menuItems = buildSwitchMenuItems(a, clients, slots, ideSandbox, wslSandbox, go);
  return (
    <>
      <Button ref={ref} icon={Shuffle} busy={isBusy} onClick={() => setOpen((v) => !v)} aria-haspopup="menu" aria-expanded={open}>
        {busyLabel ?? "切号"}
        {!isBusy && (
          <motion.span animate={{ rotate: open ? 180 : 0 }} transition={spring.snap} className="-mr-0.5 inline-grid">
            <ChevronDown size={13} strokeWidth={2} />
          </motion.span>
        )}
      </Button>
      <Popover open={open} onClose={() => setOpen(false)} anchor={ref} placement="bottom-start">
        <Menu onClose={() => setOpen(false)} items={menuItems} />
      </Popover>
      <SwitchConfirm c={confirm} a={a} anchor={ref} onClose={() => setConfirm(null)} />
    </>
  );
}

function SwitchConfirm({ c, a, anchor, onClose }: { c: ClientStatus | null; a: Account; anchor: React.RefObject<HTMLElement | null>; onClose: () => void }) {
  return (
    <ConfirmPop
      open={!!c}
      onClose={onClose}
      anchor={anchor}
      placement="bottom-start"
      title={c ? `${CLIENTS[c.target].short} 正在运行` : ""}
      message={c ? "切换会先关掉它再重新打开，没保存的内容会丢。" : ""}
      confirmLabel="关掉并切换"
      onConfirm={() => {
        if (c) switchClient(a, c.target);
      }}
    />
  );
}

/* ───────── 授权：等待中原地显示进度 ───────── */

function AuthCard({ a }: { a: Account }) {
  const awaiting = useStore(app, (s) => s.awaitingAuth.includes(a.id));
  return (
    <Collapse open={awaiting}>
      <Card tone="accent">
        <div className="flex items-center gap-2">
          <span className="breathe size-2 rounded-full bg-accent" />
          <p className="flex-1 text-sm font-medium text-ink">等你在浏览器里完成授权…</p>
        </div>
        <p className="mt-1 text-xs text-ink-2">选 {a.email} 这个号并允许；完成后这里会自动更新。</p>
        <div className="mt-2.5 flex gap-1.5">
          <Button size="xs" variant="secondary" icon={ExternalLink} onClick={() => authorize(a)}>
            重新打开授权页
          </Button>
          <Button size="xs" variant="ghost" onClick={() => cancelAwaitAuth(a.id)}>
            不等了
          </Button>
        </div>
      </Card>
    </Collapse>
  );
}

/* ───────── Antigravity 封号停用与官方申诉 ───────── */

function ServiceCard({ a }: { a: Account }) {
  const checking = useStore(app, (s) => s.checkingIds.includes(a.id));
  const now = useNow(30_000);
  const appealed = a.appeal_at > 0;
  return (
    <Collapse open={a.service_disabled}>
      <Card tone="danger">
        <div className="flex items-center gap-2">
          <AlertTriangle size={15} strokeWidth={2.1} className="shrink-0 text-danger" />
          <p className="flex-1 text-sm font-semibold text-danger">{appealed ? "Antigravity 申诉审核中" : "Antigravity 已停用"}</p>
          {appealed && (
            <Tooltip label={fmtTime(a.appeal_at)}>
              <span className="text-2xs text-ink-3">{fromNow(a.appeal_at, now)}已提交</span>
            </Tooltip>
          )}
        </div>
        <p className="mt-1 text-xs text-ink-2">该账号的对话服务已被 Google 限制，需要提交官方申诉。</p>
        {a.service_error_id && (
          <div className="mt-2 flex h-7 items-center gap-1.5 rounded-[6px] bg-surface px-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
            <span className="shrink-0 text-2xs text-ink-3">Error ID</span>
            <code className="selectable min-w-0 flex-1 truncate font-mono text-xs text-ink">{a.service_error_id}</code>
            <CopyButton label="复制 Error ID" onCopy={() => copyPlain(a.service_error_id, "Error ID 已复制")} />
          </div>
        )}
        <div className="mt-2.5 flex flex-wrap items-center gap-1.5">
          <Tooltip label="在这个账号的独立浏览器中同时打开官方申诉页与申诉表单">
            <Button size="sm" variant="secondary" icon={ShieldCheck} onClick={() => appealAccount(a)} className="!text-danger">
              {appealed ? "再次打开申诉" : "去申诉"}
            </Button>
          </Tooltip>
          {a.has_token && (
            <Tooltip label="直接用该账号发送一条最小真实对话，检测服务是否已恢复（无需切号）">
              <Button size="sm" variant="ghost" icon={RefreshCw} busy={checking} onClick={() => checkAccountService(a)}>
                重新检测
              </Button>
            </Tooltip>
          )}
        </div>
      </Card>
    </Collapse>
  );
}

/* ───────── 改密状态：卡片随状态变形，改密流程直接在卡内展开 ───────── */

function StatusCard({ a }: { a: Account }) {
  const flow = useStore(app, (s) => (s.pwchange?.id === a.id ? s.pwchange : null));
  const h = healthOf(a);
  const pending = a.has_pending_password;
  const tone = flow || pending || a.status === "due" ? "warn" : undefined;
  const key = flow ? "flow" : pending ? "pending" : a.status;
  return (
    <Card tone={tone} className="p-0">
      <AutoHeight>
        <AnimatePresence mode="popLayout" initial={false}>
          <motion.div key={key} {...swap} className="p-3">
            {flow ? (
              <PasswordFlow a={a} flow={flow} />
            ) : pending ? (
              <PendingBody a={a} />
            ) : a.status === "due" ? (
              <DueBody a={a} />
            ) : a.status === "risk" ? (
              <div className="flex items-center gap-3">
                <span className="grid size-9 shrink-0 place-items-center text-ink-2">
                  <MiniRing value={a.risk_days ? a.login_days / a.risk_days : 1} size={34} />
                </span>
                <div className="min-w-0">
                  <p className="text-sm font-semibold text-ink">风控中 · 还剩 {a.risk_left} 天</p>
                  <p className="text-xs text-ink-3">
                    已登录 {a.login_days} / {a.risk_days} 天，期满后提醒你改密
                  </p>
                </div>
              </div>
            ) : (
              <div className="flex items-center gap-2.5">
                <span className="grid size-7 place-items-center rounded-full bg-ok-soft text-ok">
                  <Check size={14} strokeWidth={2.6} />
                </span>
                <div>
                  <p className="text-sm font-semibold text-ink">已改密</p>
                  <p className="text-xs text-ink-3">{a.pwd_changed_date ? `${a.pwd_changed_date} 改的` : "本次登录后改过"}</p>
                </div>
              </div>
            )}
          </motion.div>
        </AnimatePresence>
      </AutoHeight>
      <span className="sr-only">{h}</span>
    </Card>
  );
}

function StatusHead({ icon, title }: { icon: React.ReactNode; title: string }) {
  return (
    <div className="flex items-center gap-2">
      {icon}
      <p className="text-sm font-semibold text-ink">{title}</p>
    </div>
  );
}

/** 待确认新密码：就地可直接点「我改好了」或「放弃」，点「查看新密码」只展开不强弹浏览器。 */
function PendingBody({ a }: { a: Account }) {
  const [busy, setBusy] = useState(false);
  const [confirmGiveUp, setConfirmGiveUp] = useState(false);
  const giveUpRef = useRef<HTMLButtonElement>(null);
  return (
    <>
      <StatusHead icon={<KeyRound size={15} strokeWidth={2} className="text-warn" />} title="待确认新密码" />
      <p className="mt-1 text-sm text-ink-2">上次生成了新密码，还没确认是否改成功。</p>
      <div className="mt-3 flex flex-wrap items-center gap-1.5">
        <Button
          variant="primary"
          size="sm"
          icon={Check}
          busy={busy}
          onClick={async () => {
            setBusy(true);
            try {
              await confirmPasswordChange(a.id);
            } catch (e) {
              import("../lib/toast").then(({ toast }) => toast.err(errText(e)));
            } finally {
              setBusy(false);
            }
          }}
        >
          我改好了
        </Button>
        <Button variant="warn" size="sm" icon={KeyRound} onClick={() => startPasswordChange(a, false)}>
          查看新密码
        </Button>
        <Button ref={giveUpRef} variant="danger" size="xs" onClick={() => setConfirmGiveUp(true)}>
          没改成，放弃
        </Button>
      </div>
      <ConfirmPop
        open={confirmGiveUp}
        onClose={() => setConfirmGiveUp(false)}
        anchor={giveUpRef}
        placement="bottom-start"
        title="确定 Google 上没改成？"
        message="放弃后这个新密码会被删掉。要是其实已经改成功了，就再也找不回来。"
        confirmLabel="确实没改成"
        danger
        onConfirm={() => cancelPasswordChange(a.id)}
      />
    </>
  );
}

function DueBody({ a }: { a: Account }) {
  const [confirm, setConfirm] = useState(false);
  const ref = useRef<HTMLButtonElement>(null);
  return (
    <>
      <StatusHead icon={<AlertTriangle size={15} strokeWidth={2} className="text-warn" />} title={`该改密了 · 已满 ${a.risk_days} 天`} />
      <p className="mt-1 text-sm text-ink-2">风控期过了。点「去改密」会生成新密码，并在这个号的浏览器里打开改密页。</p>
      <div className="mt-3 flex gap-1.5">
        <Button variant="warn" icon={KeyRound} onClick={() => startPasswordChange(a, true)}>
          去改密
        </Button>
        <Button ref={ref} variant="ghost" onClick={() => setConfirm(true)}>
          已经改过了
        </Button>
      </div>
      <ConfirmPop open={confirm} onClose={() => setConfirm(false)} anchor={ref} placement="bottom-start" title="记为今天已改密？" message="只改记录，不动密码。记错了可以撤销。" confirmLabel="记为已改密" onConfirm={() => markChanged(a)} />
    </>
  );
}

function PasswordFlow({ a, flow }: { a: Account; flow: { id: number; current: string; next: string } }) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [confirmGiveUp, setConfirmGiveUp] = useState(false);
  const [confirmRegen, setConfirmRegen] = useState(false);
  const giveUpRef = useRef<HTMLButtonElement>(null);
  const regenRef = useRef<HTMLButtonElement>(null);
  const step = "flex gap-2.5";
  const num = "mt-px grid size-[18px] shrink-0 place-items-center rounded-full bg-warn-dot text-2xs font-bold text-white";
  return (
    <div>
      <StatusHead icon={<KeyRound size={15} strokeWidth={2} className="text-warn" />} title="改密助手" />
      <ol className="mt-3 flex flex-col gap-3">
        <li className={step}>
          <span className={num}>1</span>
          <div className="min-w-0 flex-1">
            <p className="text-sm text-ink">在这个号的浏览器里打开 Google 改密页</p>
            <button type="button" onClick={() => openTarget(a, "password")} className="mt-0.5 text-xs font-medium text-accent hover:underline">
              打开 Google 改密页 →
            </button>
          </div>
        </li>
        <li className={step}>
          <span className={num}>2</span>
          <div className="min-w-0 flex-1">
            <p className="text-sm text-ink">Google 要验证身份时用</p>
            <div className="mt-1.5 flex flex-col gap-1">
              <SecretLine label="当前密码" value={flow.current} empty="没存，得你自己输" copyMsg="当前密码已复制" />
              {a.has_totp ? <TotpLine a={a} /> : <SecretLine label="2FA" value="" empty="没存密钥，用手机验证器" copyMsg="" />}
            </div>
          </div>
        </li>
        <li className={step}>
          <span className={num}>3</span>
          <div className="min-w-0 flex-1">
            <p className="text-sm text-ink">把新密码填进「新密码」「确认密码」两栏，提交</p>
            <div className="mt-1.5 flex items-center gap-1 rounded-[6px] bg-surface px-2 py-1 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
              <code className="selectable min-w-0 flex-1 truncate font-mono text-sm font-semibold text-ink">{flow.next}</code>
              <CopyButton label="复制新密码" onCopy={() => copyPlain(flow.next, "新密码已复制")} />
              <Tooltip label="换一个新密码">
                <IconButton ref={regenRef} icon={RefreshCw} label="换一个新密码" size="xs" tip={false} onClick={() => setConfirmRegen(true)} />
              </Tooltip>
            </div>
            <p className="mt-1 text-xs text-ink-3">新密码已先存为「待确认」，关掉也不会丢。</p>
          </div>
        </li>
      </ol>
      <Collapse open={!!err}>
        <p role="alert" className="mt-3 rounded-[6px] bg-danger-soft px-2 py-1.5 text-xs text-danger">
          {err}
        </p>
      </Collapse>
      <div className="mt-3.5 flex items-center gap-1.5">
        <Button ref={giveUpRef} size="xs" variant="danger" onClick={() => setConfirmGiveUp(true)}>
          没改成，放弃
        </Button>
        <div className="flex-1" />
        <Button size="sm" variant="ghost" onClick={() => app.set({ pwchange: null })}>
          收起
        </Button>
        <Button
          size="sm"
          variant="primary"
          icon={Check}
          busy={busy}
          onClick={async () => {
            setBusy(true);
            setErr("");
            try {
              await confirmPasswordChange(a.id);
            } catch (e) {
              setErr(errText(e));
            } finally {
              setBusy(false);
            }
          }}
        >
          我改好了
        </Button>
      </div>
      <ConfirmPop
        open={confirmGiveUp}
        onClose={() => setConfirmGiveUp(false)}
        anchor={giveUpRef}
        placement="top-start"
        title="确定 Google 上没改成？"
        message="放弃后这个新密码会被删掉。要是其实已经改成功了，就再也找不回来。"
        confirmLabel="确实没改成"
        danger
        onConfirm={async () => {
          try {
            await cancelPasswordChange(a.id);
          } catch (e) {
            setErr(errText(e));
          }
        }}
      />
      <ConfirmPop
        open={confirmRegen}
        onClose={() => setConfirmRegen(false)}
        anchor={regenRef}
        title="换一个新密码？"
        message="如果已经在 Google 提交了现在这个，千万别换，否则新密码就丢了。"
        confirmLabel="换一个"
        danger
        onConfirm={() => regeneratePassword(a.id)}
      />
    </div>
  );
}

function SecretLine({ label, value, empty, copyMsg }: { label: string; value: string; empty: string; copyMsg: string }) {
  return (
    <div className="flex h-7 items-center gap-2 rounded-[6px] bg-surface px-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <span className="w-14 shrink-0 text-xs text-ink-3">{label}</span>
      {value ? (
        <>
          <code className="selectable min-w-0 flex-1 truncate font-mono text-sm text-ink">{value}</code>
          <CopyButton label={`复制${label}`} onCopy={() => copyPlain(value, copyMsg)} />
        </>
      ) : (
        <span className="flex-1 truncate text-xs text-ink-3">{empty}</span>
      )}
    </div>
  );
}

function TotpLine({ a }: { a: Account }) {
  const code = useStore(app, (s) => s.totp.codes[String(a.id)]);
  const t = useStore(app, (s) => ({ end: s.totp.periodEnd, period: s.totp.period }), shallowEqual);
  return (
    <div className="flex h-7 items-center gap-2 rounded-[6px] bg-surface px-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <span className="w-14 shrink-0 text-xs text-ink-3">2FA</span>
      <TotpDigits code={code} className="flex-1 text-sm font-semibold text-ink" />
      <TotpRing periodEnd={t.end} period={t.period} />
      <CopyButton label="复制验证码" onCopy={() => copyTotp(a)} />
    </div>
  );
}

/* ───────── 凭据：解锁就在卡片里输入 ───────── */

function CredentialsCard({ a }: { a: Account }) {
  const shown = useStore(app, (s) => (s.revealed[a.id]?.showPassword ? s.revealed[a.id] : undefined));
  const shownTotp = useStore(app, (s) => (s.revealed[a.id]?.showTotp ? s.revealed[a.id]?.totpSecret : undefined));
  const wantUnlock = useStore(app, (s) => s.unlockFor?.id === a.id);
  const canUnlock = useStore(app, (s) => s.app?.capabilities.os_unlock ?? true);
  if (!a.has_password && !a.has_totp) {
    return (
      <Card>
        <CardTitle>密码与 2FA</CardTitle>
        <p className="text-sm text-ink-3">还没存密码和 2FA 密钥。存了以后登录时可以一键复制。</p>
        <Button size="xs" className="mt-2.5" icon={Plus} onClick={() => app.set({ sheet: { kind: "edit", id: a.id } })}>
          补上
        </Button>
      </Card>
    );
  }
  return (
    <Card>
      <CardTitle>密码与 2FA</CardTitle>
      <Collapse open={wantUnlock && canUnlock}>
        <UnlockInline />
      </Collapse>
      <div className="flex flex-col gap-1">
        {a.has_password && (
          <div className="flex h-8 items-center gap-2">
            <span className="w-10 shrink-0 text-xs text-ink-3">密码</span>
            <span className="relative grid min-w-0 flex-1 overflow-hidden">
              <AnimatePresence initial={false} mode="popLayout">
                <motion.code key={shown ? "s" : "m"} {...swap} className={cx("col-start-1 row-start-1 truncate font-mono text-sm", shown ? "selectable text-ink" : "tracking-[0.2em] text-ink-3")}>
                  {shown ? shown.password : "••••••••••"}
                </motion.code>
              </AnimatePresence>
            </span>
            {canUnlock && <IconButton icon={shown ? EyeOff : Eye} label={shown ? "藏起密码" : "显示密码"} size="xs" onClick={() => reveal(a)} />}
            {canUnlock && <CopyButton label="复制密码" onCopy={() => copyPassword(a)} />}
          </div>
        )}
        <Collapse open={!!shown?.previous}>
          <div className="flex h-7 items-center gap-2">
            <span className="w-10 shrink-0 text-xs text-ink-3">上一个</span>
            <code className="selectable min-w-0 flex-1 truncate font-mono text-xs text-ink-2">{shown?.previous}</code>
            <CopyButton label="复制上一个密码" onCopy={() => copyPlain(shown?.previous || "", "上一个密码已复制")} />
          </div>
        </Collapse>
        {a.has_totp && <TotpBig a={a} totpShown={!!shownTotp} canUnlock={canUnlock} />}
        <Collapse open={!!shownTotp}>
          <div className="flex min-h-7 items-center gap-2 py-0.5">
            <span className="w-10 shrink-0 text-xs text-ink-3">密钥</span>
            <code className="selectable min-w-0 flex-1 break-all font-mono text-xs leading-4 text-ink-2">{shownTotp}</code>
            <CopyButton label="复制 2FA 密钥" onCopy={() => copyPlain(shownTotp || "", "2FA 密钥已复制")} />
          </div>
        </Collapse>
      </div>
    </Card>
  );
}

function TotpBig({ a, totpShown, canUnlock }: { a: Account; totpShown: boolean; canUnlock: boolean }) {
  const code = useStore(app, (s) => s.totp.codes[String(a.id)]);
  const err = useStore(app, (s) => s.totp.errors[String(a.id)]);
  const t = useStore(app, (s) => ({ end: s.totp.periodEnd, period: s.totp.period }), shallowEqual);
  const now = useNow(1000);
  const left = Math.max(0, Math.ceil(t.end - now / 1000));
  const [done, flash] = useFlash();
  if (err) {
    return (
      <div className="flex h-9 items-center gap-2">
        <span className="w-10 shrink-0 text-xs text-ink-3">2FA</span>
        <span className="min-w-0 flex-1 truncate text-sm text-danger">密钥有问题，生成不了验证码</span>
        {canUnlock && <IconButton icon={totpShown ? EyeOff : KeyRound} label={totpShown ? "藏起 2FA 密钥" : "查看 2FA 密钥"} active={totpShown} size="xs" onClick={() => revealTotpSecret(a)} />}
      </div>
    );
  }
  const doCopy = async () => {
    const ok = await copyTotp(a);
    if (ok) flash();
    return ok;
  };
  return (
    <div className="flex h-10 items-center gap-2">
      <span className="w-10 shrink-0 text-xs text-ink-3">2FA</span>
      <motion.button
        type="button"
        whileTap={{ scale: 0.97 }}
        transition={spring.press}
        onClick={doCopy}
        className={cx("-ml-1.5 flex flex-1 items-center gap-2 rounded-[6px] px-1.5 py-0.5 text-left transition-colors duration-[120ms]", done ? "bg-ok-soft" : "hover:bg-fill")}
      >
        <TotpDigits code={code} className={cx("text-xl font-semibold tracking-[0.04em]", done ? "text-ok" : "text-ink")} />
        <span className="flex-1" />
        <TotpRing periodEnd={t.end} period={t.period} size={16} />
        <span className={cx("w-6 text-right text-xs tnum", left <= 5 ? "text-warn" : "text-ink-3")}>{left}s</span>
      </motion.button>
      {canUnlock && <IconButton icon={totpShown ? EyeOff : KeyRound} label={totpShown ? "藏起 2FA 密钥" : "查看 2FA 密钥"} active={totpShown} size="xs" onClick={() => revealTotpSecret(a)} />}
      <CopyButton label="复制验证码" copied={done} onCopy={doCopy} />
    </div>
  );
}

function UnlockInline() {
  const user = useStore(app, (s) => s.osUser);
  const platform = useStore(app, (s) => s.app?.platform);
  const [pw, setPw] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const [shakeKey, setShakeKey] = useState(0);
  const wrapRef = useRef<HTMLDivElement>(null);
  const ref = useRef<HTMLInputElement>(null);
  const os = platform === "darwin" ? "Mac" : "Windows";
  useEffect(() => {
    const t = setTimeout(() => {
      wrapRef.current?.scrollIntoView({ block: "nearest", behavior: "smooth" });
      ref.current?.focus({ preventScroll: true });
    }, 60);
    return () => clearTimeout(t);
  }, []);
  const submit = async () => {
    if (!pw || busy) return;
    setBusy(true);
    setErr("");
    try {
      await unlock(pw);
      setPw("");
    } catch (e) {
      setErr(errText(e));
      setShakeKey((k) => k + 1);
      requestAnimationFrame(() => ref.current?.select());
    } finally {
      setBusy(false);
    }
  };
  return (
    <div ref={wrapRef} className="mb-2.5 rounded-[6px] bg-surface p-2.5 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <div className="flex items-center gap-1.5 text-sm font-medium text-ink">
        <Lock size={13} strokeWidth={2.2} className="text-ink-3" />
        先验证一下电脑密码
      </div>
      <p className="mt-0.5 text-xs text-ink-3">
        输入 {os} 用户 {user ? <b className="font-medium text-ink-2">{user}</b> : null} 的登录密码{os === "Windows" ? "（不是 PIN）" : ""}，本次运行期间不用再输。
      </p>
      <motion.form
        key={shakeKey}
        animate={shakeKey ? shake : undefined}
        onSubmit={(e) => {
          e.preventDefault();
          submit();
        }}
        className="mt-2 flex gap-1.5"
      >
        <input
          ref={ref}
          type="password"
          value={pw}
          autoComplete="current-password"
          aria-invalid={!!err}
          aria-label={`${os} 登录密码`}
          onChange={(e) => {
            setPw(e.target.value);
            setErr("");
          }}
          onKeyDown={(e) => {
            if (e.key === "Escape") {
              e.stopPropagation();
              app.set({ unlockFor: null });
            }
          }}
          placeholder={`${os} 登录密码`}
          className="h-7 min-w-0 flex-1 rounded-[7px] bg-fill px-2.5 text-sm text-ink outline-none transition-shadow duration-[120ms] placeholder:text-ink-3 focus:bg-surface focus:shadow-[0_0_0_1px_var(--accent),0_0_0_3px_var(--accent-soft)] aria-[invalid=true]:shadow-[0_0_0_1px_var(--danger),0_0_0_3px_var(--danger-soft)]"
        />
        <Button type="submit" size="sm" variant="primary" busy={busy} disabled={!pw}>
          解锁
        </Button>
        <IconButton icon={X} label="取消" size="sm" onClick={() => app.set({ unlockFor: null })} />
      </motion.form>
      <Collapse open={!!err}>
        <p role="alert" className="pt-1.5 text-xs text-danger">
          {err}
        </p>
      </Collapse>
    </div>
  );
}

/* ───────── 额度 ───────── */

function QuotaCard({ a }: { a: Account }) {
  const refreshing = useStore(app, (s) => s.refreshingIds.includes(a.id) || (s.refreshingAll && a.has_token));
  const awaiting = useStore(app, (s) => s.awaitingAuth.includes(a.id));
  const now = useNow(30_000);
  const q = a.quota;
  const rawErr = a.has_token && a.quota_error ? humanQuotaError(a.quota_error) : null;
  const err = rawErr && !(a.service_disabled && /服务已被停用|violation of terms of service/i.test(rawErr.text)) ? rawErr : null;

  // 能替人做的直接做：选中的号额度超过 10 分钟没更新，且非演示模式时，后台静默刷新一次。
  useEffect(() => {
    const isDemo = import.meta.env.DEV && new URLSearchParams(location.search).has("demo");
    if (!isDemo && !a.service_disabled && a.has_token && !a.quota_error && Date.now() / 1000 - a.quota_at > 600) {
      refreshOne(a.id, true);
    }
  }, [a.id, a.service_disabled, a.has_token, a.quota_at, a.quota_error]);

  if (a.service_disabled && a.appeal_at > 0) return null;

  if (!a.has_token) {
    if (awaiting) return null;
    return (
      <Card>
        <CardTitle>Antigravity 额度</CardTitle>
        <p className="text-sm text-ink-3">授权这个号以后，这里会显示它的额度。</p>
      </Card>
    );
  }

  const timeStatus = refreshing
    ? "正在更新"
    : err
      ? `${fromNow(a.quota_at, now)}重试失败`
      : `${fromNow(a.quota_at, now)}更新`;

  return (
    <Card>
      <CardTitle
        right={
          <>
            {effectiveTier(a) && (
              <Pill tone={isUltraTier(effectiveTier(a)) ? "violet" : effectiveTier(a) === "PRO" ? "accent" : "neutral"} className="h-5">
                {tierLabel(effectiveTier(a))}
              </Pill>
            )}
            {a.quota_at > 0 && (
              <Tooltip label={fmtTime(a.quota_at)}>
                <span className={cx("text-xs transition-opacity", refreshing && "breathe", err ? "text-danger" : "text-ink-3")}>{timeStatus}</span>
              </Tooltip>
            )}
            <IconButton icon={RefreshCw} label="刷新这个号的额度" kbd={modLabel("R")} size="xs" busy={refreshing} onClick={() => refreshOne(a.id)} />
          </>
        }
      >
        Antigravity 额度
      </CardTitle>
      <Collapse open={!!err}>
        {err && (
          <div className="mb-2.5 flex items-start gap-2 rounded-[6px] bg-danger-soft px-2.5 py-2 text-xs text-danger">
            <AlertTriangle size={13} strokeWidth={2.2} className="mt-px shrink-0" />
            <div className="min-w-0 flex-1">
              <p>{err.text}</p>
              {err.verifyUrl && (
                <button type="button" onClick={() => openUrl(a, err.verifyUrl)} className="mt-1 font-semibold underline-offset-2 hover:underline">
                  在这个号的浏览器里去验证 →
                </button>
              )}
              {err.revoked && (
                <button type="button" onClick={() => authorize(a)} className="mt-1 font-semibold underline-offset-2 hover:underline">
                  重新授权 →
                </button>
              )}
            </div>
          </div>
        )}
      </Collapse>
      {q && q.groups?.length ? (
        <div className={cx("flex flex-col gap-3 transition-opacity duration-200", err && "opacity-60")}>
          {err && <p className="-mb-1.5 text-2xs text-ink-3">以下为上次成功记录的额度</p>}
          {q.groups.map((g) => (
            <div key={g.display_name}>
              <p className="mb-1.5 text-sm font-medium text-ink">{shortGroupName(g.display_name)}</p>
              <div className="flex flex-col gap-1.5">
                {g.buckets.map((b) => {
                  const p = pct(b.remaining_fraction);
                  return (
                    <div key={b.window} className="grid grid-cols-[52px_1fr_38px] items-center gap-2">
                      <span className="text-xs text-ink-3">{windowLabel(b.window)}</span>
                      <Tooltip label={b.reset_time ? `${fmtCountdown(b.reset_time, now)}后重置（${fmtTime(b.reset_time)}）` : `剩 ${p}%`}>
                        <span className="block">
                          <QuotaBar fraction={b.remaining_fraction} label={`${shortGroupName(g.display_name)} ${windowLabel(b.window)} 剩余`} className={/claude|gpt/i.test(g.display_name) ? "[--bar-ok:var(--violet)]" : ""} />
                        </span>
                      </Tooltip>
                      <span className={cx("text-right text-xs font-medium tnum", p <= 0 ? "text-danger" : p < 20 ? "text-warn" : "text-ink-2")}>{p}%</span>
                    </div>
                  );
                })}
              </div>
              {g.buckets.some((b) => b.reset_time) && (
                <p className="mt-1 text-2xs text-ink-3">
                  {g.buckets
                    .filter((b) => b.reset_time)
                    .map((b) => `${windowLabel(b.window)} ${fmtCountdown(b.reset_time, now)}后重置`)
                    .join(" · ")}
                </p>
              )}
            </div>
          ))}
        </div>
      ) : !err ? (
        <p className="text-sm text-ink-3">{refreshing ? "正在查询…" : "还没查过额度"}</p>
      ) : null}
    </Card>
  );
}

/* ───────── 会员与附赠权益（防反撸 + 算力积分 + 按月赠金 + 家庭组） ───────── */

const TIER_CHOICES: { value: string; label: string; hint?: string }[] = [
  { value: "", label: "跟随授权自动识别" },
  { value: "PRO", label: "Google AI Pro", hint: "$19.99/月" },
  { value: "ULTRA", label: "Google AI Ultra", hint: "自动细分" },
  { value: "ULTRA_5X", label: "Google AI Ultra 5x", hint: "$99.99/月" },
  { value: "ULTRA_20X", label: "Google AI Ultra 20x", hint: "$199.99/月" },
  { value: "FREE", label: "Free 免费档" },
];

function PerksTierMenu({ a, tier }: { a: Account; tier: string }) {
  const [tierOpen, setTierOpen] = useState(false);
  const tierBtnRef = useRef<HTMLButtonElement>(null);
  const p = a.perks;
  return (
    <>
      <button
        ref={tierBtnRef}
        type="button"
        onClick={() => setTierOpen((v) => !v)}
        className={cx(
          "inline-flex h-5 items-center gap-1 rounded-full px-2 text-xs font-medium transition-colors duration-[120ms] hover:brightness-95",
          isUltraTier(tier) ? "bg-violet-soft text-violet" : tier === "PRO" ? "bg-accent-soft text-accent" : "bg-fill text-ink-2",
        )}
      >
        <span>{tier ? tierLabel(tier) : "设档位"}</span>
        <ChevronDown size={11} strokeWidth={2.2} />
      </button>
      <Popover open={tierOpen} onClose={() => setTierOpen(false)} anchor={tierBtnRef}>
        <Menu
          onClose={() => setTierOpen(false)}
          items={TIER_CHOICES.map((c) => ({
            label: c.label,
            hint: c.hint,
            checked: (p?.tier_override || "") === c.value,
            onSelect: () =>
              patchPerks(a, { tier_override: c.value }, {
                okMsg: c.value ? `已设为 ${tierLabel(c.value)}` : "已恢复跟随授权识别",
                undoPatch: { tier_override: p?.tier_override || "" },
              }),
          }))}
        />
      </Popover>
    </>
  );
}

function BillingPerksBlock({ a, bill, daysLeft }: { a: Account; bill: ReturnType<typeof billingAlertOf>; daysLeft: number | null }) {
  const p = a.perks;
  const prevState = p?.billing_state || "";
  return (
    <div className="rounded-[8px] bg-surface-2 p-2.5 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <div className="flex flex-wrap items-center gap-1.5">
        {bill ? (
          <Pill tone={bill.tone} dot title={bill.hint}>{bill.text}</Pill>
        ) : p?.billing_state === "auto_renew" ? (
          <Pill tone="warn" dot>自动续费中</Pill>
        ) : p?.billing_state === "cancelled" ? (
          <Pill tone="ok" dot>已关续费</Pill>
        ) : p?.billing_state === "expired" ? (
          <Pill tone="neutral">已到期</Pill>
        ) : (
          <Pill tone="neutral">续费状态未记</Pill>
        )}
        <span className="flex-1" />
        {p?.billing_state === "auto_renew" ? (
          <Button size="xs" variant="secondary" icon={Check} onClick={() => patchPerks(a, { billing_state: "cancelled" }, { okMsg: "已记为已关自动续费", undoPatch: { billing_state: prevState }, flash: true })}>
            标为已关续费
          </Button>
        ) : p?.billing_state === "cancelled" ? (
          <Button size="xs" variant="ghost" onClick={() => patchPerks(a, { billing_state: "auto_renew" }, { okMsg: "已改为自动续费中", undoPatch: { billing_state: prevState } })}>
            改为自动续费
          </Button>
        ) : (
          <>
            <Button size="xs" variant="ghost" onClick={() => patchPerks(a, { billing_state: "auto_renew" }, { okMsg: "已记为自动续费中", undoPatch: { billing_state: prevState } })}>
              自动续费
            </Button>
            <Button size="xs" variant="secondary" icon={Check} onClick={() => patchPerks(a, { billing_state: "cancelled" }, { okMsg: "已记为已关续费", undoPatch: { billing_state: prevState }, flash: true })}>
              已关续费
            </Button>
          </>
        )}
        <IconButton icon={ExternalLink} size="xs" label="在浏览器打开 Google 订阅管理" onClick={() => openTarget(a, "subscriptions")} />
      </div>
      <div className="mt-2 flex items-center gap-2 text-xs">
        <span className="shrink-0 text-ink-3">{p?.billing_state === "auto_renew" ? "扣费日" : "到期日"}</span>
        <PerksDateInput
          value={p?.renewal_date || ""}
          onCommit={(next) => patchPerks(a, { renewal_date: next }, { okMsg: next ? `账期日已记为 ${next}` : "已清空账期日", undoPatch: { renewal_date: p?.renewal_date || "" } })}
        />
        <span className="flex-1" />
        {daysLeft !== null && (
          <span className={cx("shrink-0 tnum", bill?.urgent ? "font-medium text-danger" : daysLeft <= 5 && daysLeft >= 0 ? "text-warn" : "text-ink-3")}>
            {daysLeft === 0 ? "今天" : daysLeft > 0 ? `${daysLeft} 天后` : `已过 ${-daysLeft} 天`}
          </span>
        )}
      </div>
    </div>
  );
}

function colabTileSubText(a: Account, managedActive: boolean, managedStatus?: string, managedGpu?: string): string {
  const p = a.perks;
  if (managedActive && managedGpu) {
    const running = managedStatus === "running" || managedStatus === "executing";
    return `${managedGpu} 托管${running ? "运行中" : "蹲卡/续卡中"}`;
  }
  const activeCount = p?.colab_active_runtimes ?? 0;
  if (activeCount > 0) return `${activeCount} 实例运行中${p?.colab_burn_rate ? ` · -${p.colab_burn_rate}/h` : ""}`;
  if (hasColabGPU(a, "A100") && p?.colab_cu) {
    const est = formatColabRuntimeEst(p.colab_cu, "A100");
    return `A100 ${est}${p.colab_gpus?.length ? ` · ${p.colab_gpus.slice(0, 2).join("/")}` : ""}`;
  }
  if (p?.colab_note_date) return `${p.colab_note_date} 过期`;
  if (p?.colab_gpus?.length) return `可用 ${p.colab_gpus.slice(0, 3).join(" · ")}`;
  if (p?.colab_observed_at) return `自 ${p.colab_observed_at.slice(5)} 记录`;
  return "单笔 90 天内有效";
}

function buildColabTileOpenItems(
  a: Account,
  bookmarks: readonly ColabBookmark[],
  attachUrl?: string,
  gpu?: string,
): (MenuItem | "sep")[] {
  const items: (MenuItem | "sep")[] = [
    ...(attachUrl ? [{ icon: ExternalLink, label: `浏览器接管运行中 ${gpu || "GPU"}`, onSelect: () => void openColabSessionBrowser(a.id) }] : []),
    { icon: ExternalLink, label: "干净打开 Colab 首页", onSelect: () => void openAccountColab(a, {}) },
    { icon: Plus, label: "新建空白 Notebook", onSelect: () => void openAccountColab(a, { create_new: true }) },
  ];
  if (bookmarks.length > 0) {
    items.push(
      "sep",
      ...bookmarks.map((bm) => ({
        icon: ExternalLink,
        label: bm.name,
        hint: bm.gpu,
        onSelect: () => void openAccountColab(a, { bookmark_id: bm.id }, bm.name),
      })),
    );
  }
  return items;
}

function ColabPerksTile({ a }: { a: Account }) {
  const p = a.perks;
  const bookmarks = useStore(app, (s) => s.colabBookmarks);
  const managed = useStore(app, (s) => s.colabSessions.find((x) => x.account_id === a.id));
  const refreshingColab = useStore(app, (s) => s.refreshingColabIds.includes(a.id));
  const [menuOpen, setMenuOpen] = useState(false);
  const openBtnRef = useRef<HTMLButtonElement>(null);

  const hasA100 = hasColabGPU(a, "A100");
  const activeCount = p?.colab_active_runtimes ?? 0;
  const managedActive = isColabSessionActive(managed);
  const subText = colabTileSubText(a, managedActive, managed?.status, managed?.gpu);
  const openItems = buildColabTileOpenItems(a, bookmarks, managed?.attach_url, managed?.gpu);
  const hasMenu = bookmarks.length > 0 || Boolean(managed?.attach_url);

  return (
    <div className="flex min-w-0 flex-col rounded-[8px] bg-surface-2 px-2.5 py-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <div className="flex items-center justify-between gap-1">
        <span className="inline-flex min-w-0 items-center gap-1">
          <span className="truncate text-xs font-medium text-ink-2">Colab</span>
          {hasA100 && <span className="shrink-0 rounded-[4px] bg-ok-soft px-1 font-mono text-2xs font-medium text-ok">A100</span>}
        </span>
        <span className="-mr-1 -my-0.5 inline-flex shrink-0 items-center">
          <Tooltip label="在独立窗口打开该号 Colab 多单元格工作台" kbd={modLabel("B")}>
            <button
              type="button"
              onClick={() => void openColabWorkspace(a.id)}
              className={cx(
                "mr-0.5 inline-flex h-5 items-center gap-1 rounded-[5px] px-1.5 text-2xs font-medium transition-colors duration-[120ms]",
                managedActive
                  ? "bg-ok-soft text-ok hover:brightness-95"
                  : "bg-accent-soft text-accent hover:bg-[color-mix(in_srgb,var(--accent)_18%,transparent)]",
              )}
            >
              <FileCode2 size={11} strokeWidth={2.1} />
              <span>工作台</span>
            </button>
          </Tooltip>
          {(a.has_colab_auth || !a.chrome_profile) && (
            <IconButton
              icon={RefreshCw}
              size="xs"
              busy={refreshingColab}
              label={a.has_colab_auth ? "0.3 秒极速刷新该号 Colab 剩余 CU" : "极速只读刷新该号 Colab 剩余 CU（需先关闭该号独立浏览器）"}
              onClick={() => void refreshColabOne(a)}
            />
          )}
          <IconButton
            ref={openBtnRef}
            icon={ExternalLink}
            size="xs"
            label={hasMenu ? "选择 Colab 书签或接管实例" : "用这个号的独立浏览器干净打开 Colab"}
            onClick={() => (hasMenu ? setMenuOpen((v) => !v) : void openAccountColab(a, {}))}
          />
          <Popover open={menuOpen} onClose={() => setMenuOpen(false)} anchor={openBtnRef} placement="bottom-end">
            <Menu onClose={() => setMenuOpen(false)} items={openItems} />
          </Popover>
        </span>
      </div>
      <InlineMetricEditor
        value={p?.colab_cu}
        unit="CU"
        ariaLabel="Colab 剩余计算单元"
        onCommit={(v) => patchPerks(a, v === null ? { clear_colab_cu: true } : { colab_cu: v })}
      />
      <p className={cx("mt-0.5 truncate text-2xs tnum", activeCount > 0 || managedActive ? "font-medium text-ok" : "text-ink-3")}>{subText}</p>
    </div>
  );
}

function ApiCreditPerksRow({ a, tier, curMonth, claimedMonth, claimedNow }: { a: Account; tier: string; curMonth: string; claimedMonth: string; claimedNow: boolean }) {
  const p = a.perks;
  const apiAmt = p?.api_credit_total ? `$${p.api_credit_total}/月` : apiCreditAmountLabel(tier);
  return (
    <div className="mt-1.5 flex flex-col gap-0.5">
      <div className="flex h-8 items-center gap-1.5 rounded-[7px] px-1.5 transition-colors duration-[120ms] hover:bg-fill/45">
        <span className="shrink-0 text-xs font-medium text-ink-2">API 赠金</span>
        <span className="truncate text-2xs text-ink-3">{apiAmt}</span>
        <span className="flex-1" />
        {claimedNow ? (
          <Tooltip label={p?.api_credit_balance !== undefined ? `本月已激活 · 剩余可用 $${p.api_credit_balance.toFixed(2)}` : `已记录 ${curMonth} 激活`}>
            <span className="shrink-0 text-xs font-medium tnum text-ok">
              {p?.api_credit_balance !== undefined ? `剩 $${p.api_credit_balance.toFixed(2).replace(/\.00$/, "")}` : "本月已领"}
            </span>
          </Tooltip>
        ) : claimedMonth ? (
          <Tooltip label={`上次记录领取：${claimedMonth}，本月可领新一期`}>
            <span className="shrink-0 text-xs text-warn">本月待领</span>
          </Tooltip>
        ) : (
          <span className="shrink-0 text-xs text-ink-3">本月待领</span>
        )}
        <Button
          size="xs"
          variant={claimedNow ? "ghost" : "soft"}
          onClick={() =>
            patchPerks(
              a,
              { api_credit_claimed_month: claimedNow ? "" : curMonth },
              { okMsg: claimedNow ? "已撤回本月赠金记录" : `已记为 ${curMonth} 赠金已激活`, undoPatch: { api_credit_claimed_month: claimedMonth }, flash: !claimedNow },
            )
          }
        >
          {claimedNow ? "撤回" : "记已领"}
        </Button>
        <IconButton icon={ExternalLink} size="xs" label="在这个号的浏览器打开开发者赠金页" onClick={() => openTarget(a, "benefits")} />
      </div>
    </div>
  );
}

function PerksWebAlert({ a }: { a: Account }) {
  const p = a.perks;
  const show = p?.web_status === "needs_login" || p?.web_status === "account_mismatch";
  return (
    <Collapse open={show}>
      {show && (
        <div className="mb-2 flex items-start gap-2 rounded-[7px] bg-warn-soft px-2.5 py-2 text-xs text-warn">
          <AlertTriangle size={13} strokeWidth={2.2} className="mt-px shrink-0" />
          <div className="min-w-0 flex-1">
            <p>{p.web_error || "这个号的独立浏览器尚未登录 Google"}</p>
            <button type="button" onClick={() => openTarget(a, "browser")} className="mt-0.5 font-semibold underline-offset-2 hover:underline">
              打开这个号的浏览器去登录 →
            </button>
          </div>
        </div>
      )}
    </Collapse>
  );
}

function FlowPerksTile({ a }: { a: Account }) {
  const p = a.perks;
  return (
    <div className="flex min-w-0 flex-col rounded-[8px] bg-surface-2 px-2.5 py-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <div className="flex items-center justify-between gap-1">
        <span className="truncate text-xs font-medium text-ink-2">Flow 积分</span>
        <IconButton icon={ExternalLink} size="xs" label="在这个号的浏览器打开 Flow" onClick={() => openTarget(a, "flow")} className="-mr-1 -my-0.5" />
      </div>
      <InlineMetricEditor value={p?.flow_credits} integer ariaLabel="Flow 剩余积分" onCommit={(v) => patchPerks(a, v === null ? { clear_flow_credits: true } : { flow_credits: v })} />
      <p className="mt-0.5 truncate text-2xs text-ink-3">{p?.flow_next_grant_at ? `${p.flow_next_grant_at} 到账` : "月度刷新 · 不滚存"}</p>
    </div>
  );
}

function PerksCard({ a }: { a: Account }) {
  const now = useNow(60_000);
  const syncing = useStore(app, (s) => s.syncingPerksIds.includes(a.id) || (s.syncingAllPerks && !a.chrome_profile));
  const topo = useStore(app, familyTopology);
  const [expanded, setExpanded] = useState(false);

  const tier = effectiveTier(a);
  const p = a.perks;
  const linkedMgr = topo.managerOfId.get(a.id);
  const linkedChildren = topo.childrenOfManagerId.get(a.id);
  const hasPerks = isPaidTier(tier) || !!p || !!linkedMgr || Boolean(linkedChildren?.length) || syncing;
  const bill = billingAlertOf(a, now);
  const famAlert = familyAlertOf(a, now);
  const daysLeft = calendarDaysUntil(p?.renewal_date, now);
  const curMonth = currentMonthStr(now);
  const claimedMonth = p?.api_credit_claimed_month || "";

  if (!hasPerks && !expanded) {
    return (
      <Card className="py-2.5">
        <div className="flex items-center gap-1.5">
          <Crown size={13} strokeWidth={1.9} className="shrink-0 text-ink-3" />
          <span className="min-w-0 flex-1 truncate text-xs font-medium text-ink-3">会员与家庭组</span>
          {!a.chrome_profile && <Button size="xs" variant="ghost" icon={RefreshCw} busy={syncing} onClick={() => refreshPerksOne(a)}>自动读取</Button>}
          <Button size="xs" variant="ghost" onClick={() => patchPerks(a, { tier_override: "PRO" }, { okMsg: "已标为 Pro 会员", undoPatch: { tier_override: "" }, flash: true })}>标 Pro</Button>
          <Button size="xs" variant="ghost" onClick={() => setExpanded(true)}>家庭组 / 展开</Button>
        </div>
      </Card>
    );
  }

  const syncLabel = syncing ? "正在读取网页权益…" : a.perks_at > 0 ? `${fromNow(a.perks_at, now)}同步` : "";
  const cardTone = bill?.urgent ? bill.tone : famAlert?.tone === "danger" ? "danger" : undefined;
  const memberFirst = Boolean((p?.family_role === "member" || linkedMgr) && !p?.billing_state && !p?.renewal_date);

  return (
    <Card tone={cardTone}>
      <CardTitle
        right={
          <>
            {syncLabel && (
              <Tooltip label={a.perks_at > 0 ? `最近自动同步：${fmtTime(a.perks_at)}` : "正在通过独立浏览器会话读取权益"}>
                <span className={cx("text-2xs text-ink-3", syncing && "breathe text-accent")}>{syncLabel}</span>
              </Tooltip>
            )}
            <RegionPicker a={a} />
            <PerksTierMenu a={a} tier={tier} />
            {!a.chrome_profile && (
              <IconButton icon={RefreshCw} size="xs" busy={syncing} label="后台同步 Flow 积分、Colab CU 与订阅账期（要先关掉这个号的浏览器）" onClick={() => refreshPerksOne(a)} />
            )}
          </>
        }
      >
        会员与附赠权益
      </CardTitle>
      <PerksWebAlert a={a} />
      {memberFirst && <FamilySection a={a} now={now} linkedMgr={linkedMgr} linkedChildren={linkedChildren} top />}
      <BillingPerksBlock a={a} bill={bill} daysLeft={daysLeft} />
      <div className="mt-1.5 grid grid-cols-2 gap-1.5">
        <FlowPerksTile a={a} />
        <ColabPerksTile a={a} />
      </div>
      <ApiCreditPerksRow a={a} tier={tier} curMonth={curMonth} claimedMonth={claimedMonth} claimedNow={claimedMonth === curMonth} />
      {!memberFirst && <FamilySection a={a} now={now} linkedMgr={linkedMgr} linkedChildren={linkedChildren} />}
    </Card>
  );
}

function PerksDateInput({ value, onCommit }: { value: string; onCommit: (next: string) => void }) {
  const [editing, setEditing] = useState(false);
  const [val, setVal] = useState(value);
  useEffect(() => setVal(value), [value]);

  const commit = (raw: string) => {
    setEditing(false);
    const trimmed = raw.trim();
    if (trimmed === value) return;
    if (trimmed && !/^\d{4}-\d{2}-\d{2}$/.test(trimmed)) {
      setVal(value);
      return;
    }
    onCommit(trimmed);
  };

  if (editing) {
    return (
      <input
        type="date"
        autoFocus
        value={val}
        onChange={(e) => setVal(e.target.value)}
        onBlur={(e) => commit(e.currentTarget.value)}
        onKeyDown={(e) => {
          if (e.key === "Enter") commit(e.currentTarget.value);
          if (e.key === "Escape") {
            e.stopPropagation();
            setVal(value);
            setEditing(false);
          }
        }}
        className="h-6 rounded-[6px] bg-surface px-1.5 font-mono text-xs text-ink outline-none shadow-[0_0_0_1px_var(--accent)]"
      />
    );
  }
  return (
    <span className="inline-flex items-center gap-0.5">
      <button
        type="button"
        onClick={() => setEditing(true)}
        className={cx(
          "h-6 rounded-[6px] px-1.5 font-mono text-xs transition-colors duration-[120ms] hover:bg-fill",
          value ? "text-ink" : "font-sans text-ink-3",
        )}
      >
        {value || "设置日期"}
      </button>
      {value && (
        <button
          type="button"
          aria-label="清空账期日"
          onClick={() => onCommit("")}
          className="grid size-4 place-items-center rounded-full text-ink-3 hover:bg-fill hover:text-ink-2"
        >
          <X size={10} strokeWidth={2.4} />
        </button>
      )}
    </span>
  );
}

function InlineMetricEditor({
  value,
  unit,
  integer,
  ariaLabel,
  onCommit,
}: {
  value: number | undefined;
  unit?: string;
  integer?: boolean;
  ariaLabel: string;
  onCommit: (next: number | null) => void;
}) {
  const [editing, setEditing] = useState(false);
  const [val, setVal] = useState("");

  const start = () => {
    setVal(value === undefined ? "" : String(value));
    setEditing(true);
  };

  const commit = () => {
    setEditing(false);
    const trimmed = val.trim().replace(/,/g, "");
    if (!trimmed) {
      if (value !== undefined) onCommit(null);
      return;
    }
    const n = integer ? parseInt(trimmed, 10) : parseFloat(trimmed);
    if (!Number.isFinite(n) || n < 0) return;
    if (n !== value) onCommit(n);
  };

  if (editing) {
    return (
      <input
        type="text"
        inputMode={integer ? "numeric" : "decimal"}
        autoFocus
        aria-label={ariaLabel}
        value={val}
        placeholder="留空清除"
        onChange={(e) => setVal(e.target.value)}
        onBlur={commit}
        onKeyDown={(e) => {
          if (e.key === "Enter" && !e.nativeEvent.isComposing) commit();
          if (e.key === "Escape") {
            e.stopPropagation();
            setEditing(false);
          }
        }}
        className="mt-1 h-7 w-full rounded-[6px] bg-surface px-1.5 font-mono text-sm font-semibold text-ink outline-none shadow-[0_0_0_1px_var(--accent)]"
      />
    );
  }

  return (
    <button
      type="button"
      onClick={start}
      title="点一下记录或修改余量"
      className="-mx-1 mt-0.5 flex h-7 items-baseline gap-1 rounded-[6px] px-1 text-left transition-colors duration-[120ms] hover:bg-fill"
    >
      {value !== undefined ? (
        <>
          <span className="truncate text-lg font-semibold leading-7 tnum text-ink">
            {integer || Number.isInteger(value) ? value.toLocaleString("en-US") : value.toLocaleString("en-US", { maximumFractionDigits: 1 })}
          </span>
          {unit && <span className="shrink-0 text-xs text-ink-3">{unit}</span>}
        </>
      ) : (
        <span className="text-xs text-ink-3">点此记录</span>
      )}
    </button>
  );
}

function RegionPicker({ a }: { a: Account }) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLButtonElement>(null);
  const explicit = (a.perks?.account_region || "").toUpperCase();
  const reg = effectiveRegion(a);
  const inferred = !explicit && !!reg;

  return (
    <>
      <Tooltip label={reg ? `账号付款/锁区：${regionLabel(reg)}${inferred ? "（从标签推断，点此可固定）" : "（家庭组需同国锁区）"}` : "设置账号锁区国家（防跨区拉家庭组报错）"}>
        <button
          ref={ref}
          type="button"
          onClick={() => setOpen((v) => !v)}
          className={cx(
            "inline-flex h-5 items-center gap-0.5 rounded-full px-1.5 font-mono text-2xs font-semibold transition-colors duration-[120ms] hover:brightness-95",
            reg ? "bg-fill text-ink-2" : "bg-fill/60 font-sans font-normal text-ink-3",
          )}
        >
          <span>{reg || "锁区"}</span>
        </button>
      </Tooltip>
      <Popover open={open} onClose={() => setOpen(false)} anchor={ref}>
        <Menu
          onClose={() => setOpen(false)}
          items={[
            {
              label: "自动识别 / 不指定",
              checked: !explicit,
              onSelect: () => patchPerks(a, { account_region: "" }, { okMsg: "已恢复锁区自动识别", undoPatch: { account_region: explicit } }),
            },
            "sep",
            ...REGION_CHOICES.map((r) => ({
              label: `${r.code} · ${r.name}`,
              checked: explicit === r.code,
              onSelect: () =>
                patchPerks(a, { account_region: r.code }, { okMsg: `锁区已记为 ${r.code} ${r.name}`, undoPatch: { account_region: explicit } }),
            })),
          ]}
        />
      </Popover>
    </>
  );
}

function addMonthsYmd(months: number, baseYmd?: string): string {
  const base = baseYmd && /^\d{4}-\d{2}-\d{2}$/.test(baseYmd) ? new Date(`${baseYmd}T00:00:00`) : new Date();
  const now = new Date();
  const start = base.getTime() > now.getTime() ? base : now;
  const d = new Date(start.getFullYear(), start.getMonth() + months, start.getDate());
  const p = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`;
}

function FamilySection({
  a,
  now,
  linkedMgr,
  linkedChildren,
  top,
}: {
  a: Account;
  now: number;
  linkedMgr?: LinkedManager;
  linkedChildren?: LinkedChild[];
  top?: boolean;
}) {
  const p = a.perks;
  const tier = effectiveTier(a);
  const paid = isPaidTier(tier);
  const role = p?.family_role || (linkedMgr ? "member" : linkedChildren?.length ? "manager" : "");
  const hasSeatsData = Boolean(p?.family_seats?.length || linkedChildren?.length);
  const famAlert = familyAlertOf(a, now);
  const [seatsOpen, setSeatsOpen] = useState(() => hasSeatsData || Boolean(famAlert));
  const [editingSlot, setEditingSlot] = useState<number | null>(null);
  const [bindingMgr, setBindingMgr] = useState(false);

  useEffect(() => {
    if (hasSeatsData || famAlert) setSeatsOpen(true);
  }, [a.id, hasSeatsData, famAlert]);

  const cooldown = familyCooldownOf(p?.family_left_date, now);
  const myRegion = effectiveRegion(a);
  const openSeats = openFamilySeatsOf(a);

  const seatsBySlot = new Map<number, FamilySeat>();
  for (const s of p?.family_seats || []) {
    if (s.slot >= 1 && s.slot <= 5) seatsBySlot.set(s.slot, s);
  }
  // 把反向认亲（队员填了车头但车头还没存进 family_seats）的子号也投影到空槽展示
  if (linkedChildren?.length) {
    for (const lc of linkedChildren) {
      if (!lc.account) continue;
      const already = [...seatsBySlot.values()].some((s) => sameGoogleEmail(s.email, lc.account!.email));
      if (!already) {
        for (let sl = 1; sl <= 5; sl++) {
          if (!seatsBySlot.has(sl)) {
            seatsBySlot.set(sl, { slot: sl, email: lc.account.email, status: "joined" });
            break;
          }
        }
      }
    }
  }

  const updateSeats = (nextList: FamilySeat[], okMsg: string) => {
    const prevSeats = p?.family_seats || [];
    const prevRole = p?.family_role || "";
    const prevMem = p?.family_members || 0;
    const prevPend = p?.family_pending || 0;
    patchPerks(
      a,
      { family_role: "manager", family_seats: nextList },
      {
        okMsg,
        undoPatch: { family_role: prevRole, family_seats: prevSeats, family_members: prevMem, family_pending: prevPend },
        flash: true,
      },
    );
  };

  return (
    <div className={cx(top ? "mb-1.5" : "mt-1.5", "rounded-[8px] bg-surface-2 p-2.5 shadow-[inset_0_0_0_0.5px_var(--line-strong)]")}>
      {/* 顶栏：角色切换 + 席位展开 + 官方直达 */}
      <div className="flex items-center gap-1">
        <Users size={13} strokeWidth={2} className="shrink-0 text-ink-3" />
        <span className="shrink-0 text-xs font-medium text-ink-2">家庭组</span>
        <FamilySeatMenu a={a} />
        <span className="flex-1" />
        {role === "manager" && (
          <button
            type="button"
            onClick={() => setSeatsOpen((v) => !v)}
            className="inline-flex h-6 items-center gap-0.5 rounded-[6px] px-1.5 text-xs font-medium text-accent transition-colors duration-[120ms] hover:bg-accent-soft"
          >
            <span>{seatsOpen ? "收起席位" : `5 席台账${openSeats < 5 ? ` (${5 - openSeats}/5)` : ""}`}</span>
          </button>
        )}
        <IconButton icon={ExternalLink} size="xs" label="在浏览器打开 Google 家庭组管理" onClick={() => openTarget(a, "family")} />
        <IconButton icon={Globe} size="xs" label="在浏览器打开 Google One" onClick={() => openTarget(a, "one")} />
      </div>

      {/* 1. Google One 家庭共享开关漏开检测与核对 */}
      {role === "manager" && paid && p?.family_one_shared === false && (
        <div className="mt-2 flex items-start gap-2 rounded-[7px] bg-warn-soft px-2.5 py-2 text-xs text-warn">
          <AlertTriangle size={13} strokeWidth={2.2} className="mt-0.5 shrink-0" />
          <div className="min-w-0 flex-1">
            <p className="font-medium">未开启「与家庭成员共享 Google One」</p>
            <p className="mt-0.5 text-2xs opacity-90">组员已进组但拿不到 Pro / Ultra 与 2TB 空间，需去设置打开共享开关。</p>
            <div className="mt-1.5 flex flex-wrap gap-1.5">
              <Button size="xs" variant="warn" icon={ExternalLink} onClick={() => openTarget(a, "one_settings")}>
                去打开开关
              </Button>
              <Button
                size="xs"
                variant="ghost"
                icon={Check}
                onClick={() =>
                  patchPerks(a, { family_one_shared: true }, { okMsg: "已标为已开启家庭共享", undoPatch: { family_one_shared: false }, flash: true })
                }
              >
                我已开启
              </Button>
            </div>
          </div>
        </div>
      )}
      {role === "manager" && paid && p?.family_one_shared !== false && (
        <div className="mt-1.5 flex items-center justify-between gap-2 rounded-[6px] bg-surface px-2 py-1 text-2xs">
          {p?.family_one_shared === true ? (
            <>
              <span className="inline-flex items-center gap-1 font-medium text-ok">
                <Check size={11} strokeWidth={2.6} /> 已开启 Google One 家庭权益共享
              </span>
              <button
                type="button"
                onClick={() => patchPerks(a, { family_one_shared: false }, { okMsg: "已改为未开启共享", undoPatch: { family_one_shared: true } })}
                className="text-ink-3 hover:text-ink-2"
              >
                标未开
              </button>
            </>
          ) : (
            <>
              <span className="text-ink-3">家庭共享开关未核实（同步权益可自动查）</span>
              <span className="inline-flex items-center gap-1.5">
                <button type="button" onClick={() => openTarget(a, "one_settings")} className="font-medium text-accent hover:underline">
                  核对设置
                </button>
                <button
                  type="button"
                  onClick={() => patchPerks(a, { family_one_shared: true }, { okMsg: "已记为已开启共享", undoPatch: { clear_family_one_shared: true } })}
                  className="text-ink-2 hover:text-ink"
                >
                  记已开
                </button>
              </span>
            </>
          )}
        </div>
      )}

      {/* 2. 12 个月换组冷却期追踪预警 */}
      {p?.family_left_date && cooldown ? (
        <div
          className={cx(
            "mt-1.5 flex items-center gap-1.5 rounded-[6px] px-2 py-1 text-2xs",
            cooldown.active ? "bg-warn-soft text-warn" : "bg-surface text-ink-3",
          )}
        >
          <Clock size={11} strokeWidth={2.2} className="shrink-0" />
          <span className="min-w-0 flex-1 truncate">
            {cooldown.active
              ? `换组冷却中 · 剩 ${cooldown.daysLeft} 天（${cooldown.untilDate} 解禁）`
              : `退组已满 12 个月（${p.family_left_date}），可进新组`}
          </span>
          <PerksDateInput
            value={p.family_left_date}
            onCommit={(next) =>
              patchPerks(a, { family_left_date: next }, {
                okMsg: next ? `退组日期已更新为 ${next}` : "已清除退组冷却记录",
                undoPatch: { family_left_date: p.family_left_date },
              })
            }
          />
        </div>
      ) : role !== "manager" ? (
        <div className="mt-1.5 flex items-center justify-between gap-1 px-0.5 text-2xs text-ink-3">
          <span>Google 限制 12 个月只能换一次家庭组</span>
          <button
            type="button"
            onClick={() =>
              patchPerks(a, { family_left_date: todayStr() }, { okMsg: "已记录今天退组，开始计算 12 个月冷却期", undoPatch: { family_left_date: "" } })
            }
            className="shrink-0 font-medium text-ink-2 hover:text-accent hover:underline"
          >
            + 记退组冷却
          </button>
        </div>
      ) : null}

      {/* 3. 队员视角：所属车头认亲卡片 + 一键互跳 + 跨区冲突检查 */}
      {(role === "member" || linkedMgr) && (
        <MemberManagerCard
          a={a}
          now={now}
          myRegion={myRegion}
          linkedMgr={linkedMgr}
          binding={bindingMgr}
          setBinding={setBindingMgr}
        />
      )}

      {/* 4. 车头视角：5 席位拼车收租 & 本地子号认亲工作台 */}
      <Collapse open={role === "manager" && seatsOpen}>
        <div className="mt-2 flex flex-col gap-1">
          {[1, 2, 3, 4, 5].map((slot) => (
            <SeatSlotRow
              key={slot}
              manager={a}
              managerRegion={myRegion}
              slot={slot}
              seat={seatsBySlot.get(slot)}
              allSeats={[...seatsBySlot.values()]}
              now={now}
              editing={editingSlot === slot}
              onStartEdit={() => setEditingSlot(slot)}
              onCloseEdit={() => setEditingSlot((cur) => (cur === slot ? null : cur))}
              onSaveSeat={(nextSeat, msg) => {
                const rest = [...seatsBySlot.values()].filter((s) => s.slot !== slot);
                if (nextSeat) rest.push({ ...nextSeat, slot });
                updateSeats(rest, msg);
                setEditingSlot(null);
              }}
            />
          ))}
        </div>
      </Collapse>
    </div>
  );
}

function MemberManagerCard({
  a,
  now,
  myRegion,
  linkedMgr,
  binding,
  setBinding,
}: {
  a: Account;
  now: number;
  myRegion: string;
  linkedMgr?: LinkedManager;
  binding: boolean;
  setBinding: (v: boolean) => void;
}) {
  const allAccounts = useStore(app, visibleAccounts);
  const [customEmail, setCustomEmail] = useState(linkedMgr?.managerEmail || "");
  useEffect(() => setCustomEmail(linkedMgr?.managerEmail || ""), [linkedMgr?.managerEmail, a.id]);

  const mgr = linkedMgr?.manager;
  const mgrRegion = mgr ? effectiveRegion(mgr) : "";
  const regionMismatch = Boolean(myRegion && mgrRegion && myRegion !== mgrRegion);
  const mgrDays = mgr ? calendarDaysUntil(mgr.perks?.renewal_date, now) : null;

  // 组装全组完整成员名册（1–6 人）：包含管理员、本库同组室友（自动按同组本人记录交叉认亲）以及不在本库内的外部号
  const displayRoster: FamilyRosterMember[] = (() => {
    const raw = a.perks?.family_roster;
    let base: FamilyRosterMember[] = [];
    if (raw?.length) {
      base = raw.map((r) => ({ ...r }));
    } else if (mgr) {
      base.push({ role: "manager", email: mgr.email, name: a.perks?.family_manager_name });
      for (const s of mgr.perks?.family_seats || []) {
        base.push({
          role: s.status === "invited" ? "invited" : "member",
          email: s.email,
          name: s.name,
          is_self: sameGoogleEmail(s.email, a.email),
        });
      }
      if (!base.some((r) => r.is_self || sameGoogleEmail(r.email, a.email))) {
        base.push({ role: "member", email: a.email, is_self: true });
      }
    }
    if (!base.length) return base;

    // 同组本库室友交叉补全：即使 Google 对普通成员隐藏了同组他人邮箱，只要另一个号也在本库同步过同一家庭组，即可按本人姓名/席位自动配对
    const myMgrEmail = (mgr?.email || linkedMgr?.managerEmail || "").trim();
    const myMgrName = (a.perks?.family_manager_name || linkedMgr?.managerName || "").trim().toLowerCase();
    if (myMgrEmail || myMgrName) {
      const sameGroupSiblings = allAccounts.filter((x) => {
        if (x.id === a.id || x.perks?.family_role !== "member") return false;
        const xMgrEmail = (x.perks?.family_manager || "").trim();
        const xMgrName = (x.perks?.family_manager_name || "").trim().toLowerCase();
        if (myMgrEmail && xMgrEmail) return sameGoogleEmail(myMgrEmail, xMgrEmail);
        if (!myMgrEmail && !xMgrEmail && myMgrName && xMgrName) return myMgrName === xMgrName;
        return false;
      });
      const usedSiblingIds = new Set<number>();
      for (const item of base) {
        if (item.email) {
          const hit = sameGroupSiblings.find((s) => sameGoogleEmail(s.email, item.email));
          if (hit) usedSiblingIds.add(hit.id);
        }
      }
      // 1) 先按同组室友自己的本人显示名精确匹配（例如 Katelin Graveline -> neyehgag@gmail.com）
      for (const item of base) {
        if (item.role !== "member" || item.is_self || item.email || !item.name) continue;
        const lowName = item.name.trim().toLowerCase();
        const sib = sameGroupSiblings.find((s) => {
          if (usedSiblingIds.has(s.id)) return false;
          const selfEntry = s.perks?.family_roster?.find((r) => r.is_self || sameGoogleEmail(r.email, s.email));
          return selfEntry?.name?.trim().toLowerCase() === lowName;
        });
        if (sib) {
          item.email = sib.email;
          usedSiblingIds.add(sib.id);
        }
      }
      // 2) 若剩余未匹配室友都是无昵称成员且数量刚好唯一对应，自动补齐邮箱
      const anonItems = base.filter((r) => r.role === "member" && !r.is_self && !r.email && !r.name);
      const remainingAnonSibs = sameGroupSiblings.filter((s) => {
        if (usedSiblingIds.has(s.id)) return false;
        const selfEntry = s.perks?.family_roster?.find((r) => r.is_self || sameGoogleEmail(r.email, s.email));
        return !selfEntry?.name;
      });
      if (anonItems.length === 1 && remainingAnonSibs.length === 1) {
        anonItems[0].email = remainingAnonSibs[0].email;
      }
    }
    return base;
  })();
  const totalHeadcount = Math.max((a.perks?.family_members || 0) + (a.perks?.family_pending || 0), displayRoster.length);

  // 本地可选车头：优先有空位的同锁区家长 / Pro / Ultra 会员号
  const managerCandidates = allAccounts
    .filter((x) => x.id !== a.id && (x.perks?.family_role === "manager" || isPaidTier(effectiveTier(x))))
    .sort((x, y) => {
      const rx = myRegion && effectiveRegion(x) === myRegion ? 1 : 0;
      const ry = myRegion && effectiveRegion(y) === myRegion ? 1 : 0;
      if (rx !== ry) return ry - rx;
      return openFamilySeatsOf(y) - openFamilySeatsOf(x);
    });

  const bindTo = (email: string) => {
    const clean = email.trim().toLowerCase();
    const prevMgr = a.perks?.family_manager || "";
    const prevRole = a.perks?.family_role || "";
    patchPerks(
      a,
      { family_role: clean ? "member" : prevRole, family_manager: clean },
      {
        okMsg: clean ? `已绑定所属车头 ${clean}` : "已解除车头绑定",
        undoPatch: { family_role: prevRole, family_manager: prevMgr },
        flash: Boolean(clean),
      },
    );
    setBinding(false);
  };

  return (
    <div className="mt-2 flex flex-col gap-1.5">
      {mgr ? (
        <div className="rounded-[7px] bg-surface p-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
          <div className="mb-1.5 flex items-center justify-between gap-1.5">
            <span className="inline-flex items-center gap-1 rounded-full bg-ok-soft px-2 py-0.5 text-2xs font-semibold text-ok">
              <Check size={10} strokeWidth={2.8} /> 本库家庭组 · 已自动归属
            </span>
            <Button size="xs" variant="ghost" onClick={() => setBinding(!binding)}>
              换绑
            </Button>
          </div>
          <div className="flex items-center gap-2">
            <Avatar src={mgr.has_avatar ? `/api/accounts/${mgr.id}/avatar` : undefined} email={mgr.email} size={24} />
            <div className="min-w-0 flex-1">
              <div className="flex items-center gap-1">
                <span className="text-2xs text-ink-3">主号</span>
                <button
                  type="button"
                  onClick={() => jumpToAccount(mgr.id)}
                  className="inline-flex min-w-0 items-center gap-0.5 truncate text-xs font-semibold text-ink hover:text-accent"
                >
                  <span className="truncate">{mgr.email}</span>
                  <ArrowUpRight size={12} strokeWidth={2.2} className="shrink-0 text-accent" />
                </button>
              </div>
              <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-2xs text-ink-3">
                <TierBadge tier={effectiveTier(mgr)} />
                {mgrRegion && <span className="font-mono">{mgrRegion}</span>}
                {mgrDays !== null && (
                  <span className={cx("tnum", mgrDays <= 3 ? "font-medium text-danger" : mgrDays <= 7 ? "text-warn" : "")}>
                    {mgrDays === 0 ? "主号今天到期" : mgrDays > 0 ? `主号剩 ${mgrDays} 天` : `主号已过 ${-mgrDays} 天`}
                  </span>
                )}
                {linkedMgr?.seat?.expires_at && <span className="tnum">· 坑位至 {linkedMgr.seat.expires_at.slice(5)}</span>}
              </div>
            </div>
          </div>
          {regionMismatch && (
            <p className="mt-1.5 rounded-[5px] bg-danger-soft px-2 py-1 text-2xs font-medium text-danger">
              锁区不一致：主号为 {mgrRegion}，当前号为 {myRegion}（跨国无法共享家庭组）
            </p>
          )}
        </div>
      ) : (
        <div className="rounded-[7px] bg-warn-soft/45 p-2 shadow-[inset_0_0_0_0.5px_color-mix(in_srgb,var(--warn)_35%,transparent)]">
          <div className="flex items-center justify-between gap-1.5">
            <span className="inline-flex items-center gap-1 rounded-full bg-warn-soft px-2 py-0.5 text-2xs font-semibold text-warn">
              外部家庭组 · 主号不在本库
            </span>
            <Button size="xs" variant="ghost" onClick={() => setBinding(!binding)}>
              {linkedMgr?.managerEmail ? "修改" : "手动绑定"}
            </Button>
          </div>
          {linkedMgr?.managerEmail ? (
            <div className="mt-1.5 flex items-center gap-1.5 text-xs">
              <span className="shrink-0 text-ink-3">主号</span>
              <code className="selectable min-w-0 flex-1 truncate font-mono font-semibold text-ink">{linkedMgr.managerEmail}</code>
              {linkedMgr.managerName && <span className="shrink-0 truncate text-2xs text-ink-3">({linkedMgr.managerName})</span>}
              <CopyButton label="复制外部主号邮箱" onCopy={() => copyPlain(linkedMgr.managerEmail, "外部主号邮箱已复制")} />
              <Tooltip label="把这个外部主号添加到软件账号列表">
                <button
                  type="button"
                  onClick={() => app.set({ sheet: { kind: "add", email: linkedMgr.managerEmail, note: linkedMgr.managerName || "" } })}
                  className="shrink-0 rounded-[5px] bg-surface px-1.5 py-0.5 text-2xs font-medium text-accent shadow-[inset_0_0_0_0.5px_var(--line-strong)] hover:bg-fill"
                >
                  + 入库
                </button>
              </Tooltip>
            </div>
          ) : linkedMgr?.managerName ? (
            <div className="mt-1.5 flex items-center gap-1.5 text-xs">
              <span className="shrink-0 text-ink-3">主号</span>
              <span className="min-w-0 flex-1 truncate font-semibold text-ink">{linkedMgr.managerName}</span>
              <span className="shrink-0 text-2xs text-ink-3">（Google 对普通成员隐藏了主号邮箱）</span>
            </div>
          ) : (
            <p className="mt-1.5 text-xs text-ink-2">
              已加入外部家庭组，点右上角「同步」自动读取所属主号，或点「手动绑定」指定。
            </p>
          )}
          <p className="mt-1 text-2xs text-ink-3">若后续将该主号添加进本软件，会自动转为本库家庭组归属。</p>
        </div>
      )}

      {/* 同组完整人员名册：把本库室友与不在本库内的外部管理员/成员全部清晰记录展示 */}
      {displayRoster.length > 0 && (
        <div className="rounded-[7px] bg-surface p-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
          <div className="mb-1 flex items-center justify-between text-2xs text-ink-3">
            <span className="font-semibold text-ink-2">同组全部成员</span>
            <span className="tnum">
              共 {totalHeadcount}/6 人{totalHeadcount < 6 ? ` · 空 ${6 - totalHeadcount}` : " · 已满"}
            </span>
          </div>
          <div className="flex flex-col gap-1">
            {displayRoster.map((r, idx) => {
              const isSelf = Boolean(r.is_self || (r.email && sameGoogleEmail(r.email, a.email)));
              const localAcc = !isSelf && r.email ? allAccounts.find((x) => sameGoogleEmail(x.email, r.email)) : undefined;
              const roleText = r.role === "manager" ? "管理员" : r.role === "invited" ? "待接受" : "成员";
              const primaryLabel = localAcc?.email || r.email || r.name || "未设昵称成员";
              const subName = (localAcc?.email || r.email) && r.name ? r.name : "";
              return (
                <div key={`${r.role}-${r.email || r.name || idx}`} className="flex min-h-[24px] items-center gap-1.5 rounded-[5px] px-1 text-xs hover:bg-fill/60">
                  <span
                    className={cx(
                      "w-10 shrink-0 text-2xs font-medium",
                      r.role === "manager" ? "text-accent" : r.role === "invited" ? "text-warn" : "text-ink-3",
                    )}
                  >
                    {roleText}
                  </span>
                  {localAcc ? (
                    <button
                      type="button"
                      onClick={() => jumpToAccount(localAcc.id)}
                      title={`本库账号 ${localAcc.email} · 点击跳转`}
                      className="inline-flex min-w-0 flex-1 items-center gap-1 truncate text-left font-medium text-ink hover:text-accent"
                    >
                      <span className="truncate">{primaryLabel}</span>
                      {subName && <span className="shrink-0 truncate text-2xs font-normal text-ink-3">({subName})</span>}
                      <ArrowUpRight size={11} strokeWidth={2.2} className="shrink-0 text-accent" />
                    </button>
                  ) : (
                    <span className="inline-flex min-w-0 flex-1 items-center gap-1 truncate text-ink">
                      <span className={cx("truncate", !r.email && !r.name && "text-ink-3")}>{primaryLabel}</span>
                      {subName && <span className="shrink-0 truncate text-2xs text-ink-3">({subName})</span>}
                    </span>
                  )}

                  {isSelf ? (
                    <span className="shrink-0 rounded-[4px] bg-fill px-1.5 py-0.5 text-2xs text-ink-3">本人</span>
                  ) : localAcc ? (
                    <button
                      type="button"
                      onClick={() => jumpToAccount(localAcc.id)}
                      className="shrink-0 rounded-[4px] bg-accent-soft px-1.5 py-0.5 text-2xs font-medium text-accent hover:brightness-95"
                    >
                      本库
                    </button>
                  ) : (
                    <span className="inline-flex shrink-0 items-center gap-1">
                      <span className="rounded-[4px] bg-warn-soft px-1.5 py-0.5 text-2xs font-medium text-warn">外部</span>
                      {r.email && (
                        <>
                          <CopyButton label="复制外部成员邮箱" onCopy={() => copyPlain(r.email!, "外部成员邮箱已复制")} />
                          <Tooltip label="将此外部邮箱加入本库列表">
                            <button
                              type="button"
                              onClick={() => app.set({ sheet: { kind: "add", email: r.email, note: r.name || "" } })}
                              className="rounded-[4px] bg-fill px-1 py-0.5 text-2xs font-medium text-ink-2 hover:bg-fill-strong hover:text-ink"
                            >
                              +入库
                            </button>
                          </Tooltip>
                        </>
                      )}
                    </span>
                  )}
                </div>
              );
            })}
          </div>
        </div>
      )}

      <Collapse open={binding}>
        <div className="rounded-[7px] bg-surface p-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
          <form
            onSubmit={(e) => {
              e.preventDefault();
              bindTo(customEmail);
            }}
            className="flex items-center gap-1.5"
          >
            <input
              type="email"
              value={customEmail}
              onChange={(e) => setCustomEmail(e.target.value)}
              placeholder="输入或点选下方本地车头邮箱"
              className="h-7 min-w-0 flex-1 rounded-[6px] bg-fill px-2 text-xs text-ink outline-none focus:bg-surface focus:shadow-[0_0_0_1px_var(--accent)]"
            />
            <Button type="submit" size="xs" variant="primary">
              保存
            </Button>
            {linkedMgr?.managerEmail && (
              <Button type="button" size="xs" variant="ghost" onClick={() => bindTo("")}>
                解绑
              </Button>
            )}
          </form>
          {managerCandidates.length > 0 && (
            <div className="mt-1.5 flex max-h-[120px] flex-col gap-0.5 overflow-y-auto thin-scroll">
              {managerCandidates.slice(0, 8).map((m) => {
                const mReg = effectiveRegion(m);
                const open = openFamilySeatsOf(m);
                const mismatch = Boolean(myRegion && mReg && myRegion !== mReg);
                return (
                  <button
                    key={m.id}
                    type="button"
                    onClick={() => bindTo(m.email)}
                    className="flex h-6 items-center gap-1.5 rounded-[5px] px-1.5 text-left text-xs hover:bg-fill"
                  >
                    <span className="min-w-0 flex-1 truncate text-ink">{m.email}</span>
                    <TierBadge tier={effectiveTier(m)} />
                    {mReg && <span className={cx("font-mono text-2xs", mismatch ? "text-danger" : "text-ink-3")}>{mReg}</span>}
                    <span className="shrink-0 text-2xs tnum text-ink-3">{open > 0 ? `空${open}` : "满"}</span>
                  </button>
                );
              })}
            </div>
          )}
        </div>
      </Collapse>
    </div>
  );
}

function SeatSlotRow({
  manager,
  managerRegion,
  slot,
  seat,
  allSeats,
  now,
  editing,
  onStartEdit,
  onCloseEdit,
  onSaveSeat,
}: {
  manager: Account;
  managerRegion: string;
  slot: number;
  seat?: FamilySeat;
  allSeats: FamilySeat[];
  now: number;
  editing: boolean;
  onStartEdit: () => void;
  onCloseEdit: () => void;
  onSaveSeat: (next: FamilySeat | null, okMsg: string) => void;
}) {
  const allAccounts = useStore(app, visibleAccounts);
  const topo = useStore(app, familyTopology);
  const [pickOpen, setPickOpen] = useState(false);
  const pickBtnRef = useRef<HTMLButtonElement>(null);

  const [email, setEmail] = useState(seat?.email || "");
  const [note, setNote] = useState(seat?.note || "");
  const [expiresAt, setExpiresAt] = useState(seat?.expires_at || "");
  const [status, setStatus] = useState<"joined" | "invited">(seat?.status === "invited" ? "invited" : "joined");

  useEffect(() => {
    if (editing) {
      setEmail(seat?.email || "");
      setNote(seat?.note || "");
      setExpiresAt(seat?.expires_at || "");
      setStatus(seat?.status === "invited" ? "invited" : "joined");
    }
  }, [editing, seat]);

  const localChild = seat?.email ? allAccounts.find((x) => x.id !== manager.id && sameGoogleEmail(x.email, seat.email)) : undefined;
  const childRegion = localChild ? effectiveRegion(localChild) : "";
  const regionMismatch = Boolean(managerRegion && childRegion && managerRegion !== childRegion);
  const childCooldown = localChild ? familyCooldownOf(localChild.perks?.family_left_date, now) : null;
  const daysLeft = calendarDaysUntil(seat?.expires_at, now);
  const isOverdue = daysLeft !== null && daysLeft < 0;
  const isImminent = daysLeft !== null && daysLeft >= 0 && daysLeft <= 3;

  // 本地可拉上车的候选小号：自动识别冷却期、跨区锁区、已在其它车上的号并给足提示
  const usedEmails = new Set(allSeats.map((s) => (s.email ? canonicalGmail(s.email) : "")).filter(Boolean));
  const localCandidates = allAccounts
    .filter((x) => x.id !== manager.id && !usedEmails.has(canonicalGmail(x.email)) && x.perks?.family_role !== "manager")
    .map((x) => {
      const reg = effectiveRegion(x);
      const cd = familyCooldownOf(x.perks?.family_left_date, now);
      const otherMgr = topo.managerOfId.get(x.id);
      const alreadyInOther = Boolean(otherMgr && otherMgr.manager?.id !== manager.id);
      const mismatch = Boolean(managerRegion && reg && reg !== managerRegion);
      const blocked = Boolean(cd?.active || mismatch || alreadyInOther);
      return { acc: x, reg, cd, alreadyInOther, mismatch, blocked };
    })
    .sort((x, y) => {
      if (x.blocked !== y.blocked) return x.blocked ? 1 : -1;
      const sx = managerRegion && x.reg === managerRegion ? 1 : 0;
      const sy = managerRegion && y.reg === managerRegion ? 1 : 0;
      return sy - sx || x.acc.id - y.acc.id;
    });

  if (editing) {
    const submit = () => {
      const cleanEmail = email.trim().toLowerCase();
      const cleanNote = note.trim();
      const cleanExp = expiresAt.trim();
      if (!cleanEmail && !cleanNote && !cleanExp && !seat?.name) {
        onCloseEdit();
        return;
      }
      onSaveSeat(
        {
          slot,
          email: cleanEmail,
          name: cleanEmail && cleanEmail !== seat?.email ? "" : seat?.name,
          status,
          note: cleanNote,
          expires_at: cleanExp,
        },
        `#${slot} 号车位已保存`,
      );
    };
    return (
      <form
        onSubmit={(e) => {
          e.preventDefault();
          submit();
        }}
        onKeyDown={(e) => {
          if (e.key === "Escape") {
            e.stopPropagation();
            onCloseEdit();
          }
        }}
        className="flex flex-col gap-1.5 rounded-[7px] bg-surface p-2 shadow-[0_0_0_1px_var(--accent)]"
      >
        <div className="flex items-center justify-between gap-1.5 text-2xs">
          <span className="font-semibold text-accent">编辑 #{slot} 号车位</span>
          <div className="inline-flex rounded-[6px] bg-fill p-0.5">
            {(["joined", "invited"] as const).map((st) => (
              <button
                key={st}
                type="button"
                onClick={() => setStatus(st)}
                className={cx(
                  "rounded-[4.5px] px-1.5 py-0.5 text-2xs font-medium transition-colors",
                  status === st ? "bg-surface text-ink shadow-thumb" : "text-ink-3 hover:text-ink-2",
                )}
              >
                {st === "joined" ? "已入组" : "邀请待接受"}
              </button>
            ))}
          </div>
        </div>
        <input
          type="email"
          autoFocus
          value={email}
          onChange={(e) => setEmail(e.target.value)}
          placeholder="成员邮箱（可选，填本地小号邮箱自动认亲）"
          className="h-7 w-full rounded-[6px] bg-fill px-2 font-mono text-xs text-ink outline-none focus:bg-surface focus:shadow-[0_0_0_1px_var(--accent)]"
        />
        <input
          type="text"
          maxLength={80}
          value={note}
          onChange={(e) => setNote(e.target.value)}
          placeholder="车友备注（如：闲鱼老张 ¥35/月、自用小号）"
          className="h-7 w-full rounded-[6px] bg-fill px-2 text-xs text-ink outline-none focus:bg-surface focus:shadow-[0_0_0_1px_var(--accent)]"
        />
        <div className="flex flex-wrap items-center gap-1">
          <span className="text-2xs text-ink-3">到期日</span>
          <input
            type="date"
            value={expiresAt}
            onChange={(e) => setExpiresAt(e.target.value)}
            className="h-6 rounded-[6px] bg-fill px-1.5 font-mono text-2xs text-ink outline-none focus:bg-surface focus:shadow-[0_0_0_1px_var(--accent)]"
          />
          <button
            type="button"
            onClick={() => setExpiresAt(addMonthsYmd(1, expiresAt))}
            className="h-6 rounded-[5px] bg-fill px-1.5 text-2xs font-medium text-ink-2 hover:bg-fill-strong hover:text-ink"
          >
            +1月
          </button>
          <button
            type="button"
            onClick={() => setExpiresAt(addMonthsYmd(3, expiresAt))}
            className="h-6 rounded-[5px] bg-fill px-1.5 text-2xs font-medium text-ink-2 hover:bg-fill-strong hover:text-ink"
          >
            +1季
          </button>
          {expiresAt && (
            <button type="button" onClick={() => setExpiresAt("")} className="text-2xs text-ink-3 hover:text-ink">
              清除
            </button>
          )}
        </div>
        <div className="flex justify-end gap-1.5 pt-0.5">
          <Button type="button" size="xs" variant="ghost" onClick={onCloseEdit}>
            取消
          </Button>
          <Button type="submit" size="xs" variant="primary" icon={Check}>
            保存
          </Button>
        </div>
      </form>
    );
  }

  if (!seat) {
    return (
      <div className="flex h-7 items-center gap-1.5 rounded-[7px] border border-dashed border-[var(--line-strong)] px-2 text-xs">
        <span className="w-4 shrink-0 font-mono text-2xs text-ink-3">#{slot}</span>
        <span className="flex-1 truncate text-ink-3">空车位</span>
        {localCandidates.length > 0 && (
          <>
            <button
              ref={pickBtnRef}
              type="button"
              onClick={() => setPickOpen((v) => !v)}
              className="inline-flex h-5 items-center gap-0.5 rounded-[5px] px-1.5 text-2xs font-medium text-accent hover:bg-accent-soft"
            >
              <UserPlus size={11} strokeWidth={2.1} /> 选小号
            </button>
            <Popover open={pickOpen} onClose={() => setPickOpen(false)} anchor={pickBtnRef} className="max-h-[260px] w-[280px] overflow-y-auto p-1.5 thin-scroll">
              <p className="px-2 py-1 text-2xs font-semibold text-ink-3">
                挑本地账号上 #{slot} 号车位{managerRegion ? `（车头 ${managerRegion}）` : ""}
              </p>
              {localCandidates.map(({ acc, reg, cd, alreadyInOther, mismatch }) => {
                const warnTag = cd?.active
                  ? `冷却剩${cd.daysLeft}天`
                  : mismatch
                    ? `${reg}≠${managerRegion}`
                    : alreadyInOther
                      ? "已在别组"
                      : reg
                        ? reg
                        : "";
                return (
                  <button
                    key={acc.id}
                    type="button"
                    onClick={() => {
                      setPickOpen(false);
                      onSaveSeat({ slot, email: acc.email, status: "joined", note: acc.note ? acc.note.slice(0, 30) : "" }, `已将 ${acc.email} 放入 #${slot} 号车位`);
                    }}
                    className={cx(
                      "flex h-7 w-full items-center gap-1.5 rounded-[6px] px-2 text-left text-xs transition-colors hover:bg-fill",
                      (cd?.active || mismatch || alreadyInOther) && "opacity-60",
                    )}
                  >
                    <Avatar src={acc.has_avatar ? `/api/accounts/${acc.id}/avatar` : undefined} email={acc.email} size={18} />
                    <span className="min-w-0 flex-1 truncate text-ink">{acc.email}</span>
                    {warnTag && (
                      <span
                        className={cx(
                          "shrink-0 rounded-[4px] px-1 text-2xs font-medium",
                          cd?.active || mismatch ? "bg-warn-soft text-warn" : alreadyInOther ? "bg-fill text-ink-3" : "bg-ok-soft text-ok",
                        )}
                      >
                        {warnTag}
                      </span>
                    )}
                  </button>
                );
              })}
            </Popover>
          </>
        )}
        <button
          type="button"
          onClick={onStartEdit}
          className="inline-flex h-5 items-center gap-0.5 rounded-[5px] px-1.5 text-2xs font-medium text-ink-2 hover:bg-fill hover:text-ink"
        >
          <Plus size={11} strokeWidth={2.2} /> 记车友
        </button>
      </div>
    );
  }

  const invited = seat.status === "invited";
  const displayTitle = localChild?.email || seat.email || seat.name || "已占坑位";

  return (
    <div
      className={cx(
        "group/seat flex flex-col gap-0.5 rounded-[7px] bg-surface px-2 py-1.5 shadow-[inset_0_0_0_0.5px_var(--line-strong)]",
        isOverdue && "bg-danger-soft/55 shadow-[inset_0_0_0_0.5px_color-mix(in_srgb,var(--danger)_35%,transparent)]",
        !isOverdue && isImminent && "bg-warn-soft/55 shadow-[inset_0_0_0_0.5px_color-mix(in_srgb,var(--warn)_35%,transparent)]",
      )}
    >
      <div className="flex items-center gap-1.5">
        <span className="w-4 shrink-0 font-mono text-2xs text-ink-3">#{slot}</span>
        <Tooltip label={invited ? "邀请待接受（点一下可改为已入组）" : "已入组（点一下可改为邀请待接受）"}>
          <button
            type="button"
            onClick={() =>
              onSaveSeat(
                { ...seat, status: invited ? "joined" : "invited" },
                invited ? `#${slot} 已标为已入组` : `#${slot} 已标为邀请待接受`,
              )
            }
            className="inline-flex items-center gap-1 rounded-full px-1 py-0.5 hover:bg-fill"
          >
            <span className={cx("size-1.5 rounded-full", invited ? "breathe bg-warn-dot" : "bg-ok-dot")} />
            {invited && <span className="text-2xs font-medium text-warn">待接受</span>}
          </button>
        </Tooltip>

        {localChild ? (
          <button
            type="button"
            onClick={() => jumpToAccount(localChild.id)}
            title="本库子号 · 点击跳转到该账号详情"
            className="inline-flex min-w-0 flex-1 items-center gap-1 truncate text-left text-xs font-medium text-ink hover:text-accent"
          >
            <span className="truncate">{displayTitle}</span>
            {seat.name && localChild.email && <span className="shrink-0 truncate text-2xs font-normal text-ink-3">({seat.name})</span>}
            <ArrowUpRight size={11} strokeWidth={2.2} className="shrink-0 text-accent" />
          </button>
        ) : (
          <span className="inline-flex min-w-0 flex-1 items-center gap-1 truncate text-xs font-medium text-ink">
            <span className="truncate">{displayTitle}</span>
            {seat.email && seat.name && <span className="shrink-0 truncate text-2xs font-normal text-ink-3">({seat.name})</span>}
          </span>
        )}

        {localChild ? (
          <span className="shrink-0 rounded-[4px] bg-accent-soft px-1.5 py-0.5 text-2xs font-medium text-accent">本库</span>
        ) : (
          <span className="shrink-0 rounded-[4px] bg-warn-soft px-1.5 py-0.5 text-2xs font-medium text-warn">外部</span>
        )}

        {regionMismatch && (
          <Tooltip label={`跨区警告：该子号为 ${childRegion}，与车头 ${managerRegion} 锁区不同`}>
            <span className="shrink-0 rounded-[4px] bg-danger-soft px-1 font-mono text-2xs font-semibold text-danger">
              {childRegion}≠{managerRegion}
            </span>
          </Tooltip>
        )}
        {invited && childCooldown?.active && (
          <Tooltip label={`该子号处于 12 个月换组冷却期，还剩 ${childCooldown.daysLeft} 天`}>
            <span className="shrink-0 rounded-[4px] bg-warn-soft px-1 text-2xs font-medium text-warn">冷却中</span>
          </Tooltip>
        )}

        {seat.email && !localChild && (
          <>
            <CopyButton label="复制成员邮箱" onCopy={() => copyPlain(seat.email!, "成员邮箱已复制")} className="opacity-0 group-hover/seat:opacity-100" />
            <Tooltip label="将此外部成员邮箱加入本库列表">
              <button
                type="button"
                onClick={() => app.set({ sheet: { kind: "add", email: seat.email, note: seat.name || seat.note || "" } })}
                className="hidden rounded-[4px] bg-fill px-1 py-0.5 text-2xs font-medium text-ink-2 hover:bg-fill-strong hover:text-ink group-hover/seat:inline-flex"
              >
                +入库
              </button>
            </Tooltip>
          </>
        )}
        <IconButton icon={Pencil} size="xs" label="编辑车位备注与到期日" onClick={onStartEdit} className="-mr-0.5" />
        <IconButton
          icon={X}
          size="xs"
          tone="danger"
          label="清空此车位记录"
          onClick={() => onSaveSeat(null, `已清空 #${slot} 号车位`)}
          className="-mr-1"
        />
      </div>

      <div className="flex items-center gap-1.5 pl-[22px] text-2xs">
        <button
          type="button"
          onClick={onStartEdit}
          className={cx("min-w-0 flex-1 truncate text-left hover:underline", seat.note ? "text-ink-2" : "text-ink-3/75")}
        >
          {seat.note || "+ 备注车友 / 价格"}
        </button>
        {seat.expires_at ? (
          <button
            type="button"
            onClick={onStartEdit}
            className={cx(
              "shrink-0 font-mono tnum hover:underline",
              isOverdue ? "font-semibold text-danger" : isImminent ? "font-medium text-warn" : "text-ink-3",
            )}
          >
            {seat.expires_at.slice(5)}{" "}
            {daysLeft === 0 ? "今到期" : daysLeft !== null && daysLeft < 0 ? `超${-daysLeft}天` : daysLeft !== null && daysLeft <= 7 ? `剩${daysLeft}天` : "到期"}
          </button>
        ) : (
          <button type="button" onClick={onStartEdit} className="shrink-0 text-ink-3/75 hover:text-ink-2">
            + 到期日
          </button>
        )}
      </div>
    </div>
  );
}

function FamilySeatMenu({ a }: { a: Account }) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLButtonElement>(null);
  const p = a.perks;
  const role = p?.family_role || "";
  const used = (p?.family_members || 0) + (p?.family_pending || 0);
  const freeSeats = Math.max(0, 6 - Math.max(1, used));

  const label =
    role === "manager"
      ? `家长 · 空 ${freeSeats}/5`
      : role === "member"
        ? used > 0
          ? `家庭组成员 · ${used}/6 人`
          : "家庭组成员"
        : role === "none"
          ? "未建组"
          : "设角色";

  const choices: { label: string; hint?: string; role: "none" | "manager" | "member" | ""; members: number }[] = [
    { label: "未建家庭组", hint: "可拉 5 人", role: "none", members: 0 },
    { label: "家长 · 空 5/5", hint: "仅自己 1 人", role: "manager", members: 1 },
    { label: "家长 · 空 4/5", hint: "已占 2 人", role: "manager", members: 2 },
    { label: "家长 · 空 3/5", hint: "已占 3 人", role: "manager", members: 3 },
    { label: "家长 · 空 2/5", hint: "已占 4 人", role: "manager", members: 4 },
    { label: "家长 · 空 1/5", hint: "已占 5 人", role: "manager", members: 5 },
    { label: "家长 · 已满 (0/5)", hint: "满员 6 人", role: "manager", members: 6 },
    { label: "家庭组成员", hint: "挂靠车头主号", role: "member", members: 0 },
  ];

  return (
    <>
      <button
        ref={ref}
        type="button"
        onClick={() => setOpen((v) => !v)}
        className="inline-flex h-6 items-center gap-1 rounded-[6px] px-1.5 text-xs text-ink-2 transition-colors duration-[120ms] hover:bg-fill hover:text-ink"
      >
        <span className="tnum">{label}</span>
        <ChevronDown size={11} strokeWidth={2} className="text-ink-3" />
      </button>
      <Popover open={open} onClose={() => setOpen(false)} anchor={ref}>
        <Menu
          onClose={() => setOpen(false)}
          items={choices.map((c) => ({
            label: c.label,
            hint: c.hint,
            checked: role === c.role && (c.role !== "manager" || (p?.family_members || 1) === c.members),
            onSelect: () => {
              const prevRole = p?.family_role || "";
              const prevMem = p?.family_members || 0;
              const prevPend = p?.family_pending || 0;
              const leavingGroup = (prevRole === "member" || prevRole === "manager") && c.role === "none";
              patchPerks(
                a,
                {
                  family_role: c.role,
                  family_members: c.members,
                  family_pending: c.role === "manager" ? p?.family_pending || 0 : 0,
                  ...(leavingGroup && !p?.family_left_date ? { family_left_date: todayStr() } : {}),
                },
                leavingGroup && !p?.family_left_date
                  ? {
                      okMsg: "已改为未建组，并自动记录今天退组（计算 12 个月换组冷却）",
                      undoPatch: { family_role: prevRole, family_members: prevMem, family_pending: prevPend, family_left_date: "" },
                    }
                  : undefined,
              );
            },
          }))}
        />
      </Popover>
    </>
  );
}

/* ───────── 资料 ───────── */

function DetailsCard({ a }: { a: Account }) {
  const defaultProxy = useStore(app, (s) => s.settings?.default_proxy || "");
  const [confirmDetach, setConfirmDetach] = useState(false);
  const detachRef = useRef<HTMLButtonElement>(null);
  const rows: [string, React.ReactNode][] = [
    ["首次登录", `${a.login_date}（${a.login_days} 天前）`],
    ["风控期", `${a.risk_days} 天`],
    ["改密日期", a.pwd_changed_date || "本次登录后还没改"],
    ["代理", (
      <div className="flex flex-wrap items-center gap-1.5">
        <span className="min-w-0 truncate">{a.proxy || (defaultProxy ? `默认 · ${defaultProxy}` : "直连")}</span>
        <ProxyProbeButton accountId={a.id} />
      </div>
    )],
    [
      "浏览器",
      a.chrome_profile ? (
        <span className="inline-flex max-w-full items-center gap-1.5">
          <span className="truncate">日常 Chrome · {a.chrome_profile}</span>
          <button
            ref={detachRef}
            type="button"
            onClick={() => setConfirmDetach(true)}
            className="shrink-0 text-xs font-medium text-accent hover:underline"
          >
            改为自带
          </button>
        </span>
      ) : (
        "自带独立浏览器"
      ),
    ],
  ];
  return (
    <Card>
      <CardTitle
        right={
          <Button size="xs" variant="ghost" icon={Pencil} onClick={() => app.set({ sheet: { kind: "edit", id: a.id } })}>
            编辑
          </Button>
        }
      >
        资料
      </CardTitle>
      <dl className="grid grid-cols-[64px_1fr] gap-x-3 gap-y-1.5 text-sm">
        {rows.map(([k, v]) => (
          <div key={k} className="contents">
            <dt className="text-ink-3">{k}</dt>
            <dd className={cx("selectable min-w-0 text-ink-2", k !== "代理" && "truncate")}>{v}</dd>
          </div>
        ))}
      </dl>
      <Tooltip label={a.profile_path}>
        <button type="button" onClick={() => copyPlain(a.profile_path, "资料目录路径已复制")} className="mt-2 flex max-w-full items-center gap-1 truncate text-2xs text-ink-3 hover:text-ink-2">
          <Copy size={10} strokeWidth={2} className="shrink-0" />
          <span className="truncate font-mono">{a.profile_path}</span>
        </button>
      </Tooltip>
      <ConfirmPop
        open={confirmDetach}
        onClose={() => setConfirmDetach(false)}
        anchor={detachRef}
        title="把这个号换成自带独立浏览器？"
        message="只改当前这一个号，不影响其它账号。下次打开需要登录一次（头像会保留）。"
        confirmLabel="换成自带"
        onConfirm={() => detachOneChrome(a)}
      />
    </Card>
  );
}
