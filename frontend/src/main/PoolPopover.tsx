import { motion } from "motion/react";
import {
  AlertTriangle, AppWindow, ArrowUpRight, Clock, Cpu, DollarSign, LocateFixed, RefreshCw, Shuffle, Sparkles, Terminal, Users, Zap,
} from "lucide-react";
import { useMemo, useRef, useState } from "react";
import {
  app, canIdeSandbox, canSwitch, CLIENTS, clientRestartsOnSwitch, isNextCandidate, jumpToAccount, openIdeSandbox, refreshAll,
  select, switchClient, visibleAccounts,
} from "../lib/app";
import { formatColabRuntimeEst, isColabA100Ready } from "../lib/colab";
import {
  currentMonthStr, effectiveTier, fmtCompactNum, fmtCountdown, isPaidTier, level, pct, poolOf, poolRemaining, shortGroupName,
  toDate, windowLabel, type Pool,
} from "../lib/format";
import { hasFamilyAttention, hasUrgentBilling, openFamilySeatsOf } from "../lib/health";
import { useNow } from "../lib/hooks";
import { PRESS_SCALE, spring } from "../lib/motion";
import { useStore } from "../lib/store";
import type { Account, ClientStatus, ClientTarget, Settings } from "../lib/types";
import { Button, IconButton, Tooltip, cx } from "../ui/button";
import { Avatar, QuotaBar, TierBadge } from "../ui/display";
import { ConfirmPop, Popover } from "../ui/overlay";

const POOL_TICK_MS = 30_000;
const DEFAULT_READY_THRESHOLD_PCT = 10;
const COOLDOWN_LOW_PCT = 20;
const MAX_COOLDOWN_ITEMS = 3;
const MS_PER_MINUTE = 60_000;
const MINUTES_PER_HOUR = 60;
const MINUTES_PER_DAY = 1_440;

const TIER_WEIGHTS: Record<string, number> = {
  ULTRA_20X: 5,
  ULTRA_5X: 4,
  ULTRA: 3,
  PRO: 2,
  ENTERPRISE: 1,
};

export interface ModelPoolStats {
  pool: Pool;
  label: string;
  ready: number;
  measured: number;
  avgFraction: number | null;
}

export interface CooldownItem {
  account: Account;
  pool: Pool;
  groupName: string;
  window: string;
  remainingPct: number;
  resetTime: string;
  resetMs: number;
}

export interface AssetTotals {
  flowTotal: number;
  flowAccounts: number;
  topFlowId: number;
  colabTotal: number;
  colabAccounts: number;
  colabA100Count: number;
  colabA100Total: number;
  topColabId: number;
  apiBalanceTotal: number;
  apiClaimedCount: number;
  apiUnclaimedPaidCount: number;
  topApiId: number;
  openSeatsTotal: number;
  openSeatHosts: number;
  urgentBillingCount: number;
  familyDueCount: number;
}

export interface PoolSummary {
  totalCount: number;
  authedCount: number;
  readyCount: number;
  gemini: ModelPoolStats;
  claude: ModelPoolStats;
  bestRelay: Account | null;
  cooldowns: CooldownItem[];
  soonestCooldown: CooldownItem | null;
  assets: AssetTotals;
}

export interface PoolPulseButtonProps {
  className?: string;
  placement?: "bottom-start" | "bottom-end";
  onSelectAccount?: (id: number) => void;
  onSwitchClient?: (a: Account, target: ClientTarget) => void;
  onOpenIdeSandbox?: (a: Account) => void;
}

function tierWeight(a: Account): number {
  return TIER_WEIGHTS[effectiveTier(a).toUpperCase()] ?? 0;
}

/** 顶栏紧凑冷却倒计时（如 12m、2h05m、1d3h）。 */
export function formatShortRecovery(resetMs: number, now: number): string {
  const mins = Math.ceil((resetMs - now) / MS_PER_MINUTE);
  if (mins <= 1) return "<1m";
  if (mins < MINUTES_PER_HOUR) return `${mins}m`;
  const days = Math.floor(mins / MINUTES_PER_DAY);
  const hours = Math.floor((mins % MINUTES_PER_DAY) / MINUTES_PER_HOUR);
  const remMins = mins % MINUTES_PER_HOUR;
  if (days > 0) return hours > 0 ? `${days}d${hours}h` : `${days}d`;
  return remMins > 0 ? `${hours}h${String(remMins).padStart(2, "0")}m` : `${hours}h`;
}

function computeModelPool(accounts: readonly Account[], pool: Pool, threshold: number): ModelPoolStats {
  let ready = 0;
  let measured = 0;
  let sum = 0;
  for (const a of accounts) {
    if (a.service_disabled || !a.has_token) continue;
    const rem = poolRemaining(a.quota, pool);
    if (rem === null) continue;
    measured++;
    sum += rem;
    if (!a.quota_error && a.status !== "risk" && rem >= threshold) ready++;
  }
  return {
    pool,
    label: pool === "gemini" ? "Gemini" : "Claude / GPT",
    ready,
    measured,
    avgFraction: measured > 0 ? sum / measured : null,
  };
}

function computeCooldowns(accounts: readonly Account[], lowPct: number, now: number): CooldownItem[] {
  const items: CooldownItem[] = [];
  for (const a of accounts) {
    if (a.service_disabled || !a.has_token || !a.quota?.groups?.length) continue;
    let soonest: CooldownItem | null = null;
    for (const g of a.quota.groups) {
      const pool = poolOf(g.display_name);
      for (const b of g.buckets || []) {
        const remPct = pct(b.remaining_fraction);
        if (remPct >= lowPct || !b.reset_time) continue;
        const d = toDate(b.reset_time);
        if (!d) continue;
        const resetMs = d.getTime();
        if (resetMs <= now) continue;
        if (!soonest || resetMs < soonest.resetMs) {
          soonest = {
            account: a,
            pool,
            groupName: shortGroupName(g.display_name),
            window: b.window,
            remainingPct: remPct,
            resetTime: b.reset_time,
            resetMs,
          };
        }
      }
    }
    if (soonest) items.push(soonest);
  }
  return items.sort((x, y) => x.resetMs - y.resetMs || x.account.id - y.account.id).slice(0, MAX_COOLDOWN_ITEMS);
}

function targetPoolScore(a: Account, settings: Settings | null): number {
  const g = poolRemaining(a.quota, "gemini");
  const c = poolRemaining(a.quota, "claude");
  const target = settings?.next_pool || "any";
  if (target === "gemini") return g ?? -1;
  if (target === "claude") return c ?? -1;
  if (g !== null && c !== null) return Math.min(g, c);
  return g ?? c ?? -1;
}

function avgPoolScore(a: Account): number {
  const vals = [poolRemaining(a.quota, "gemini"), poolRemaining(a.quota, "claude")].filter((v): v is number => v !== null);
  return vals.length ? vals.reduce((s, v) => s + v, 0) / vals.length : -1;
}

/** 挑选当前最健康的 #1 最佳接力账号（优先未占用空闲号 → 会员档位 → 目标池余量 → 双池均值）。 */
export function pickBestRelayAccount(
  accounts: readonly Account[],
  settings: Settings | null,
  inUseIds: ReadonlySet<number>,
): Account | null {
  const candidates = accounts.filter((a) => !a.quota_error && isNextCandidate(a, settings, 0));
  if (!candidates.length) return null;
  const sorted = [...candidates].sort((x, y) => {
    const idleDiff = Number(inUseIds.has(x.id)) - Number(inUseIds.has(y.id));
    if (idleDiff !== 0) return idleDiff;
    const tierDiff = tierWeight(y) - tierWeight(x);
    if (tierDiff !== 0) return tierDiff;
    const scoreDiff = targetPoolScore(y, settings) - targetPoolScore(x, settings);
    if (Math.abs(scoreDiff) > 1e-6) return scoreDiff;
    const avgDiff = avgPoolScore(y) - avgPoolScore(x);
    if (Math.abs(avgDiff) > 1e-6) return avgDiff;
    return x.id - y.id;
  });
  return sorted[0] ?? null;
}

function computeAssetTotals(accounts: readonly Account[], now: number): AssetTotals {
  const curMonth = currentMonthStr(now);
  const out: AssetTotals = {
    flowTotal: 0, flowAccounts: 0, topFlowId: 0,
    colabTotal: 0, colabAccounts: 0, colabA100Count: 0, colabA100Total: 0, topColabId: 0,
    apiBalanceTotal: 0, apiClaimedCount: 0, apiUnclaimedPaidCount: 0, topApiId: 0,
    openSeatsTotal: 0, openSeatHosts: 0, urgentBillingCount: 0, familyDueCount: 0,
  };
  let bestFlow = -1;
  let bestColab = -1;
  let bestApi = -1;

  for (const a of accounts) {
    const p = a.perks;
    if (p?.flow_credits !== undefined && p.flow_credits > 0) {
      out.flowTotal += p.flow_credits;
      out.flowAccounts++;
      if (p.flow_credits > bestFlow) {
        bestFlow = p.flow_credits;
        out.topFlowId = a.id;
      }
    }
    if (p?.colab_cu !== undefined && p.colab_cu > 0) {
      out.colabTotal += p.colab_cu;
      out.colabAccounts++;
      if (isColabA100Ready(a)) {
        out.colabA100Count++;
        out.colabA100Total += p.colab_cu;
      }
      if (p.colab_cu > bestColab) {
        bestColab = p.colab_cu;
        out.topColabId = a.id;
      }
    }
    const claimedNow = p?.api_credit_claimed_month === curMonth;
    if (claimedNow) out.apiClaimedCount++;
    else if (isPaidTier(effectiveTier(a))) out.apiUnclaimedPaidCount++;
    if (p?.api_credit_balance !== undefined && p.api_credit_balance > 0) {
      out.apiBalanceTotal += p.api_credit_balance;
      if (p.api_credit_balance > bestApi) {
        bestApi = p.api_credit_balance;
        out.topApiId = a.id;
      }
    } else if (out.topApiId === 0 && isPaidTier(effectiveTier(a))) {
      out.topApiId = a.id;
    }
    const seats = openFamilySeatsOf(a);
    if (seats > 0) {
      out.openSeatsTotal += seats;
      out.openSeatHosts++;
    }
    if (hasUrgentBilling(a, now)) out.urgentBillingCount++;
    if (hasFamilyAttention(a, now)) out.familyDueCount++;
  }
  return out;
}

/** 汇总全库算力池可用率、最佳接力推荐、冷却 Top 3 与资产风险指标。 */
export function computePoolSummary(
  accounts: readonly Account[],
  clients: readonly ClientStatus[],
  settings: Settings | null,
  now = Date.now(),
): PoolSummary {
  const thresholdPct = settings?.next_threshold ?? DEFAULT_READY_THRESHOLD_PCT;
  const threshold = thresholdPct / 100;
  const inUseIds = new Set(clients.map((c) => c.account_id).filter((id) => id > 0));
  const authedCount = accounts.filter((a) => a.has_token && !a.service_disabled).length;
  const readyCount = accounts.filter((a) => !a.quota_error && isNextCandidate(a, settings, 0)).length;
  const cooldowns = computeCooldowns(accounts, Math.max(COOLDOWN_LOW_PCT, thresholdPct), now);

  return {
    totalCount: accounts.length,
    authedCount,
    readyCount,
    gemini: computeModelPool(accounts, "gemini", threshold),
    claude: computeModelPool(accounts, "claude", threshold),
    bestRelay: pickBestRelayAccount(accounts, settings, inUseIds),
    cooldowns,
    soonestCooldown: cooldowns[0] ?? null,
    assets: computeAssetTotals(accounts, now),
  };
}

function PoolBarsSection({ gemini, claude }: { gemini: ModelPoolStats; claude: ModelPoolStats }) {
  const rows = [
    { stat: gemini, barCls: "" },
    { stat: claude, barCls: "[--bar-ok:var(--violet)]" },
  ];
  return (
    <div className="flex flex-col gap-2 rounded-[10px] bg-surface-2 p-2.5 shadow-[inset_0_0_0_0.5px_var(--line)]">
      {rows.map(({ stat, barCls }) => {
        const avgPct = stat.avgFraction === null ? null : pct(stat.avgFraction);
        return (
          <div key={stat.pool} className="flex flex-col gap-1">
            <div className="flex items-baseline justify-between gap-2 text-xs">
              <span className="font-medium text-ink">{stat.label}</span>
              <span className="tnum text-ink-3">
                <b className="font-semibold text-ink-2">{stat.ready}</b>/{stat.measured} 就绪
                {avgPct !== null && <span className="ml-1.5">均值 {avgPct}%</span>}
              </span>
            </div>
            <QuotaBar fraction={stat.avgFraction} thin label={`${stat.label} 池平均可用率`} className={barCls} />
          </div>
        );
      })}
    </div>
  );
}

interface RelayActionRowProps {
  account: Account;
  clients: readonly ClientStatus[];
  onSelect: () => void;
  onSwitch: (target: ClientTarget) => void;
  onSandbox: () => void;
  onConfirmHold: (held: boolean) => void;
}

function ClassicSwitchAction({
  accountId,
  client,
  busy,
  onSwitch,
  onConfirmHold,
}: {
  accountId: number;
  client: ClientStatus | undefined;
  busy: boolean;
  onSwitch: () => void;
  onConfirmHold: (held: boolean) => void;
}) {
  const [confirmOpen, setConfirmOpen] = useState(false);
  const btnRef = useRef<HTMLButtonElement>(null);
  const isCurrent = client?.account_id === accountId;
  const disabled = !client?.installed || isCurrent;
  const tip = !client?.installed
    ? "未检测到 Antigravity 经典款"
    : isCurrent
      ? "经典款当前正在用这个号"
      : client.running
        ? "切换到经典款（会重启运行中的窗口）"
        : "切换到 Antigravity 经典款";

  const setConfirm = (next: boolean) => {
    setConfirmOpen(next);
    onConfirmHold(next);
  };

  const handleClick = () => {
    if (disabled) return;
    if (clientRestartsOnSwitch("classic") && client?.running) setConfirm(true);
    else onSwitch();
  };

  return (
    <>
      <Tooltip label={tip}>
        <Button ref={btnRef} size="xs" variant="secondary" icon={Shuffle} busy={busy} disabled={disabled} onClick={handleClick}>
          切 Classic
        </Button>
      </Tooltip>
      <ConfirmPop
        open={confirmOpen}
        onClose={() => setConfirm(false)}
        anchor={btnRef}
        placement="top-start"
        title={`${CLIENTS.classic.short} 正在运行`}
        message="切换会先关闭再重新打开，未保存的内容会丢失。"
        confirmLabel="关掉并切换"
        onConfirm={() => {
          setConfirm(false);
          onSwitch();
        }}
      />
    </>
  );
}

function RelayActionRow({ account, clients, onSelect, onSwitch, onSandbox, onConfirmHold }: RelayActionRowProps) {
  const switching = useStore(app, (s) => s.switching);
  const openingIde = useStore(app, (s) => s.openingSandbox?.id === account.id && s.openingSandbox.kind === "ide");
  const switchable = useStore(app, () => canSwitch());
  const ideSandbox = useStore(app, () => canIdeSandbox());
  const cliClient = clients.find((c) => c.target === "agy");
  const classicClient = clients.find((c) => c.target === "classic");
  const cliDisabled = !cliClient?.installed || cliClient.account_id === account.id;
  const cliTip = !cliClient?.installed
    ? "未检测到 Antigravity CLI"
    : cliClient.account_id === account.id
      ? "CLI 当前正在用这个号"
      : "将 Antigravity CLI 切到此账号";

  return (
    <div className="mt-2.5 flex flex-wrap items-center gap-1.5">
      {switchable && (
        <Tooltip label={cliTip}>
          <Button size="xs" variant="soft" icon={Terminal} busy={switching === "agy"} disabled={cliDisabled} onClick={() => onSwitch("agy")}>
            切 CLI
          </Button>
        </Tooltip>
      )}
      {switchable && (
        <ClassicSwitchAction
          accountId={account.id}
          client={classicClient}
          busy={switching === "classic"}
          onSwitch={() => onSwitch("classic")}
          onConfirmHold={onConfirmHold}
        />
      )}
      {ideSandbox && (
        <Tooltip label="用此账号独立沙盒多开 IDE 窗口（免关窗）">
          <Button size="xs" variant="secondary" icon={AppWindow} busy={openingIde} onClick={onSandbox}>
            沙盒 IDE
          </Button>
        </Tooltip>
      )}
      <Button size="xs" variant="ghost" icon={LocateFixed} onClick={onSelect} className="ml-auto">
        定位账号
      </Button>
    </div>
  );
}

interface BestRelayCardProps {
  account: Account | null;
  authedCount: number;
  clients: readonly ClientStatus[];
  onSelect: (id: number) => void;
  onSwitch: (a: Account, target: ClientTarget) => void;
  onSandbox: (a: Account) => void;
  onConfirmHold: (held: boolean) => void;
}

function quotaToneCls(val: number | null, okCls: string): string {
  if (val === null) return "text-ink-3";
  const lv = level(val);
  return lv === "zero" ? "text-danger" : lv === "low" ? "text-warn" : okCls;
}

function BestRelayCard({ account, authedCount, clients, onSelect, onSwitch, onSandbox, onConfirmHold }: BestRelayCardProps) {
  if (!account) {
    return (
      <div className="rounded-[10px] bg-surface-2 p-3 text-center shadow-[inset_0_0_0_0.5px_var(--line)]">
        <p className="text-xs font-medium text-ink-2">暂无可直接接力的备用号</p>
        <p className="mt-0.5 text-2xs text-ink-3">
          {authedCount > 0 ? "所有已授权号正处于冷却、风控或额度不足状态" : "请先为账号完成授权并刷新额度"}
        </p>
      </div>
    );
  }
  const gRem = poolRemaining(account.quota, "gemini");
  const cRem = poolRemaining(account.quota, "claude");
  const gPct = gRem === null ? null : pct(gRem);
  const cPct = cRem === null ? null : pct(cRem);
  const activeClients = clients.filter((c) => c.account_id === account.id);

  return (
    <div className="rounded-[10px] bg-surface-2 p-2.5 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <div className="mb-2 flex items-center gap-1.5">
        <span className="inline-flex h-[18px] items-center gap-1 rounded-[5px] bg-accent-soft px-1.5 text-2xs font-semibold text-accent">
          <Zap size={10} strokeWidth={2.4} />
          #1 最佳接力
        </span>
        <TierBadge tier={effectiveTier(account)} />
        {activeClients.map((cl) => (
          <span key={cl.target} className="rounded-[5px] bg-fill px-1.5 text-2xs font-medium text-ink-2">
            {CLIENTS[cl.target].short} 在用
          </span>
        ))}
      </div>
      <div className="flex items-center gap-2">
        <Avatar src={account.has_avatar ? `/api/accounts/${account.id}/avatar` : undefined} email={account.email} size={26} />
        <div className="min-w-0 flex-1">
          <p className="truncate text-sm font-semibold text-ink">{account.email}</p>
          <div className="mt-0.5 flex items-center gap-2.5 text-2xs tnum">
            <span className="text-ink-3">
              Gemini <b className={cx("font-semibold", quotaToneCls(gPct, "text-ink-2"))}>{gPct === null ? "—" : `${gPct}%`}</b>
            </span>
            <span className="text-ink-3">
              Claude <b className={cx("font-semibold", quotaToneCls(cPct, "text-violet"))}>{cPct === null ? "—" : `${cPct}%`}</b>
            </span>
          </div>
        </div>
      </div>
      <RelayActionRow
        account={account}
        clients={clients}
        onSelect={() => onSelect(account.id)}
        onSwitch={(target) => onSwitch(account, target)}
        onSandbox={() => onSandbox(account)}
        onConfirmHold={onConfirmHold}
      />
    </div>
  );
}

function CooldownListSection({
  items,
  now,
  onPick,
}: {
  items: readonly CooldownItem[];
  now: number;
  onPick: (id: number) => void;
}) {
  if (!items.length) return null;
  return (
    <div className="rounded-[10px] bg-surface-2 p-2.5 shadow-[inset_0_0_0_0.5px_var(--line)]">
      <div className="mb-1.5 flex items-center justify-between">
        <span className="inline-flex items-center gap-1 text-xs font-semibold text-ink-2">
          <Clock size={12} strokeWidth={2} className="text-ink-3" />
          最快恢复冷却 Top {items.length}
        </span>
        <span className="text-2xs text-ink-3">点击定位账号</span>
      </div>
      <div className="flex flex-col gap-0.5">
        {items.map((item) => (
          <button
            key={`${item.account.id}-${item.pool}-${item.window}`}
            type="button"
            onClick={() => onPick(item.account.id)}
            className="flex h-8 items-center gap-2 rounded-[7px] px-1.5 text-left transition-colors duration-[100ms] hover:bg-fill"
          >
            <span className={cx("size-1.5 shrink-0 rounded-full", item.remainingPct <= 0 ? "bg-danger-dot" : "bg-warn-dot")} />
            <span className="min-w-0 flex-1 truncate text-xs font-medium text-ink">{item.account.email}</span>
            <span className="shrink-0 text-2xs text-ink-3">
              {item.groupName} {windowLabel(item.window)}
            </span>
            <span className={cx("w-7 shrink-0 text-right text-2xs font-semibold tnum", item.remainingPct <= 0 ? "text-danger" : "text-warn")}>
              {item.remainingPct}%
            </span>
            <span className="w-[52px] shrink-0 text-right text-xs font-medium tnum text-ink-2">
              {fmtCountdown(item.resetTime, now)}
            </span>
          </button>
        ))}
      </div>
    </div>
  );
}

function AssetTile({
  icon: Icon,
  label,
  value,
  sub,
  tone,
  title,
  onClick,
}: {
  icon: typeof Sparkles;
  label: string;
  value: string;
  sub: string;
  tone?: "danger" | "warn" | "ok";
  title?: string;
  onClick: () => void;
}) {
  return (
    <button
      type="button"
      title={title}
      onClick={onClick}
      className="group flex min-w-0 flex-col rounded-[8px] bg-surface-2 px-2.5 py-2 text-left shadow-[inset_0_0_0_0.5px_var(--line)] transition-colors duration-[120ms] hover:bg-fill"
    >
      <div className="flex items-center justify-between gap-1 text-2xs text-ink-3">
        <span className="inline-flex min-w-0 items-center gap-1 truncate font-medium text-ink-2">
          <Icon size={11} strokeWidth={2} className="shrink-0 text-ink-3" />
          <span className="truncate">{label}</span>
        </span>
        <ArrowUpRight size={11} strokeWidth={2} className="shrink-0 opacity-0 transition-opacity duration-[120ms] group-hover:opacity-100" />
      </div>
      <p
        className={cx(
          "mt-1 truncate text-md font-semibold leading-5 tnum",
          tone === "danger" ? "text-danger" : tone === "warn" ? "text-warn" : tone === "ok" ? "text-ok" : "text-ink",
        )}
      >
        {value}
      </p>
      <p className="mt-0.5 truncate text-2xs tnum text-ink-3">{sub}</p>
    </button>
  );
}

function riskTileCopy(assets: AssetTotals): { value: string; sub: string; tone?: "danger" | "warn" } {
  if (assets.urgentBillingCount > 0) {
    return { value: `${assets.urgentBillingCount} 待退订`, sub: `家庭空位 ${assets.openSeatsTotal} 席`, tone: "danger" };
  }
  if (assets.familyDueCount > 0) {
    return { value: `${assets.familyDueCount} 车位待办`, sub: `家庭空位 ${assets.openSeatsTotal} 席`, tone: "warn" };
  }
  return {
    value: `${assets.openSeatsTotal} 空席`,
    sub: assets.openSeatHosts > 0 ? `${assets.openSeatHosts} 车头可上车 · 账单正常` : "无临期自动扣费",
  };
}

function AssetGridSection({ assets, onClose }: { assets: AssetTotals; onClose: () => void }) {
  const applySortView = (sort: "flow" | "colab" | "api" | "renewal", focusId: number) => {
    app.set({ filter: "all", scope: "all", tag: "", query: "", sort, sortDesc: true });
    if (focusId > 0) select(focusId);
    onClose();
  };

  const openRiskOrFamily = () => {
    if (assets.urgentBillingCount > 0) app.set({ filter: "all", scope: "billing", tag: "", query: "" });
    else if (assets.familyDueCount > 0) app.set({ filter: "all", scope: "family_due", tag: "", query: "" });
    else if (assets.openSeatsTotal > 0) app.set({ filter: "all", scope: "family_open", tag: "", query: "" });
    else app.set({ filter: "all", scope: "all", tag: "", query: "", sort: "renewal", sortDesc: true });
    onClose();
  };

  const apiVal = assets.apiBalanceTotal > 0
    ? `$${Number.isInteger(assets.apiBalanceTotal) ? assets.apiBalanceTotal.toLocaleString("en-US") : assets.apiBalanceTotal.toFixed(1)}`
    : "$0";
  const apiSub = assets.apiUnclaimedPaidCount > 0 ? `${assets.apiUnclaimedPaidCount} 号本月待领` : `${assets.apiClaimedCount} 号本月已激活`;
  const risk = riskTileCopy(assets);

  return (
    <div className="grid grid-cols-2 gap-1.5">
      <AssetTile
        icon={Sparkles}
        label="Flow 总积分"
        value={fmtCompactNum(assets.flowTotal)}
        sub={assets.flowAccounts > 0 ? `${assets.flowAccounts} 号有积分余量` : "暂无同步积分"}
        title={`Flow 合计 ${assets.flowTotal.toLocaleString("en-US")} 积分 · 点击按 Flow 排序`}
        onClick={() => applySortView("flow", assets.topFlowId)}
      />
      <AssetTile
        icon={Cpu}
        label="Colab 总算力"
        value={`${fmtCompactNum(Math.round(assets.colabTotal))} CU`}
        sub={
          assets.colabA100Count > 0
            ? `${assets.colabA100Count} 号可开 A100 · ${formatColabRuntimeEst(assets.colabA100Total, "A100")}`
            : assets.colabAccounts > 0
              ? `${assets.colabAccounts} 号有 CU 余量`
              : "暂无同步算力"
        }
        title={
          assets.colabA100Count > 0
            ? `Colab 合计 ${assets.colabTotal.toLocaleString("en-US", { maximumFractionDigits: 1 })} CU · ${assets.colabA100Count} 号可开 A100 · 点击筛选 A100 账号`
            : `Colab 合计 ${assets.colabTotal.toLocaleString("en-US", { maximumFractionDigits: 1 })} CU · 点击按 Colab 排序`
        }
        onClick={() => {
          if (assets.colabA100Count > 0) {
            app.set({ filter: "all", scope: "colab_a100", tag: "", query: "", sort: "colab", sortDesc: true });
            if (assets.topColabId > 0) select(assets.topColabId);
            onClose();
          } else {
            applySortView("colab", assets.topColabId);
          }
        }}
      />
      <AssetTile
        icon={DollarSign}
        label="API 赠金总额"
        value={apiVal}
        sub={apiSub}
        tone={assets.apiUnclaimedPaidCount > 0 ? "warn" : assets.apiBalanceTotal > 0 ? "ok" : undefined}
        title="点击按 API 赠金状态排序"
        onClick={() => applySortView("api", assets.topApiId)}
      />
      <AssetTile
        icon={assets.urgentBillingCount > 0 ? AlertTriangle : Users}
        label="家庭空位 / 账单"
        value={risk.value}
        sub={risk.sub}
        tone={risk.tone}
        title="点击直达对应风险或家庭空车位筛选"
        onClick={openRiskOrFamily}
      />
    </div>
  );
}

interface PoolCockpitBodyProps {
  summary: PoolSummary;
  clients: readonly ClientStatus[];
  refreshingAll: boolean;
  now: number;
  onSelect: (id: number) => void;
  onSwitch: (a: Account, target: ClientTarget) => void;
  onSandbox: (a: Account) => void;
  onConfirmHold: (held: boolean) => void;
  onClose: () => void;
}

function PoolCockpitBody({
  summary, clients, refreshingAll, now, onSelect, onSwitch, onSandbox, onConfirmHold, onClose,
}: PoolCockpitBodyProps) {
  return (
    <div className="flex flex-col gap-2.5">
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <span className="text-sm font-semibold text-ink">算力池雷达</span>
          <span className="rounded-full bg-fill px-2 py-0.5 text-2xs font-medium tnum text-ink-2">
            {summary.readyCount} 可接力 / {summary.totalCount} 账号
          </span>
        </div>
        {summary.authedCount > 0 && (
          <IconButton icon={RefreshCw} size="xs" busy={refreshingAll} label="刷新全部账号额度" onClick={() => void refreshAll()} />
        )}
      </div>
      <PoolBarsSection gemini={summary.gemini} claude={summary.claude} />
      <BestRelayCard
        account={summary.bestRelay}
        authedCount={summary.authedCount}
        clients={clients}
        onSelect={onSelect}
        onSwitch={onSwitch}
        onSandbox={onSandbox}
        onConfirmHold={onConfirmHold}
      />
      <CooldownListSection items={summary.cooldowns} now={now} onPick={onSelect} />
      <AssetGridSection assets={summary.assets} onClose={onClose} />
    </div>
  );
}

function PoolTriggerCapsule({
  btnRef,
  open,
  summary,
  now,
  className,
  onToggle,
}: {
  btnRef: React.RefObject<HTMLButtonElement | null>;
  open: boolean;
  summary: PoolSummary;
  now: number;
  className?: string;
  onToggle: () => void;
}) {
  const hasHealthyPool = summary.readyCount > 0 && summary.assets.urgentBillingCount === 0;
  const dotCls = summary.authedCount === 0 ? "bg-ink-3" : hasHealthyPool ? "bg-ok-dot" : "bg-warn-dot";
  return (
    <Tooltip label="查看全库算力池雷达、最佳接力与冷却倒计时">
      <motion.button
        ref={btnRef}
        type="button"
        aria-haspopup="dialog"
        aria-expanded={open}
        whileTap={{ scale: PRESS_SCALE }}
        transition={spring.press}
        onClick={onToggle}
        className={cx(
          "inline-flex h-7 shrink-0 items-center gap-1.5 whitespace-nowrap rounded-[8px] bg-surface px-2.5 text-xs font-medium text-ink shadow-raised transition-[background-color,box-shadow] duration-[120ms] hover:bg-surface-2",
          open && "shadow-[0_0_0_1px_var(--accent)]",
          className,
        )}
      >
        <span className={cx("size-1.5 shrink-0 rounded-full", dotCls)} />
        <span className="tnum">{summary.authedCount > 0 ? `${summary.readyCount}/${summary.authedCount} 就绪` : "算力池"}</span>
        {summary.soonestCooldown && (
          <>
            <span aria-hidden className="text-ink-3">·</span>
            <span className="tnum text-ink-3">{formatShortRecovery(summary.soonestCooldown.resetMs, now)} 恢复</span>
          </>
        )}
      </motion.button>
    </Tooltip>
  );
}

/** 顶栏「算力池雷达」胶囊与实时驾驶舱弹层。 */
export function PoolPulseButton({
  className, placement = "bottom-start", onSelectAccount, onSwitchClient, onOpenIdeSandbox,
}: PoolPulseButtonProps) {
  const accounts = useStore(app, visibleAccounts);
  const clients = useStore(app, (s) => s.clients);
  const settings = useStore(app, (s) => s.settings);
  const refreshingAll = useStore(app, (s) => s.refreshingAll);
  const now = useNow(POOL_TICK_MS);
  const [open, setOpen] = useState(false);
  const [confirmHeld, setConfirmHeld] = useState(false);
  const btnRef = useRef<HTMLButtonElement>(null);

  const summary = useMemo(() => computePoolSummary(accounts, clients, settings, now), [accounts, clients, settings, now]);
  if (accounts.length === 0) return null;

  const closePopover = () => {
    setConfirmHeld(false);
    setOpen(false);
  };
  const handleSelect = (id: number) => {
    closePopover();
    if (onSelectAccount) onSelectAccount(id);
    else jumpToAccount(id);
  };
  const handleSwitch = (a: Account, target: ClientTarget) => {
    closePopover();
    if (onSwitchClient) onSwitchClient(a, target);
    else void switchClient(a, target);
  };
  const handleSandbox = (a: Account) => {
    closePopover();
    if (onOpenIdeSandbox) onOpenIdeSandbox(a);
    else void openIdeSandbox(a);
  };

  return (
    <>
      <PoolTriggerCapsule
        btnRef={btnRef}
        open={open}
        summary={summary}
        now={now}
        className={className}
        onToggle={() => setOpen((v) => !v)}
      />
      <Popover open={open} onClose={() => { if (!confirmHeld) setOpen(false); }} anchor={btnRef} placement={placement} className="w-[388px] p-3">
        <PoolCockpitBody
          summary={summary}
          clients={clients}
          refreshingAll={refreshingAll}
          now={now}
          onSelect={handleSelect}
          onSwitch={handleSwitch}
          onSandbox={handleSandbox}
          onConfirmHold={setConfirmHeld}
          onClose={closePopover}
        />
      </Popover>
    </>
  );
}
