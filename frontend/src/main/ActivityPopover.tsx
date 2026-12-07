import { AlertTriangle, ArrowUpRight, Bell, Inbox, RefreshCw, Trash2 } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api } from "../lib/api";
import { app, EVENTS_CHANGED_TOPIC, jumpToAccount, notifyEventsChanged, visibleAccounts } from "../lib/app";
import { canonicalGmail, fmtTime, fromNow } from "../lib/format";
import { useNow } from "../lib/hooks";
import { useStore } from "../lib/store";
import { errText, toast } from "../lib/toast";
import type { Account, AccountEvent } from "../lib/types";
import { Button, IconButton, Tooltip, cx } from "../ui/button";
import { Segmented, type SegItem } from "../ui/form";
import { Card, CardTitle } from "../ui/layout";
import { ConfirmPop, Popover } from "../ui/overlay";

export type { AccountEvent } from "../lib/types";

const LAST_SEEN_EVENT_KEY = "gam-events-last-seen-id";

const GLOBAL_EVENTS_LIMIT = 80;
const ACCOUNT_EVENTS_LIMIT = 8;
const ACTIVITY_POLL_MS = 45_000;
const TIME_TICK_MS = 30_000;

const FILTER_ALL = "all";
const FILTER_SWITCH = "switch";
const FILTER_ALERT = "alert";
type ActivityFilter = typeof FILTER_ALL | typeof FILTER_SWITCH | typeof FILTER_ALERT;

const KIND_LABELS: Record<string, string> = {
  switch: "切号",
  sandbox: "沙盒",
  colab: "Colab",
  alert: "告警",
  auth: "授权",
  perks: "权益",
  password: "改密",
};

const LEVEL_DOT_CLASS: Record<string, string> = {
  ok: "bg-ok-dot",
  info: "bg-accent",
  warn: "bg-warn-dot",
  danger: "bg-danger-dot",
};

export interface ActivityButtonProps {
  className?: string;
  onJumpAccount?: (accountId: number) => void;
}

export interface AccountActivityCardProps {
  accountId: number;
}

async function fetchAccountEvents(opts: { accountId?: number; limit: number; signal?: AbortSignal }): Promise<AccountEvent[]> {
  const data = await api.listEvents(opts.accountId, opts.limit, opts.signal);
  return Array.isArray(data) ? data : [];
}

function readLastSeenEvent(): number {
  try {
    const raw = localStorage.getItem(LAST_SEEN_EVENT_KEY);
    if (!raw) return 0;
    const val = Number(raw);
    return Number.isFinite(val) && val > 0 ? val : 0;
  } catch (err) {
    console.warn("读取活动日志已读位点失败", err);
    return 0;
  }
}

function writeLastSeenEvent(val: number): void {
  try {
    localStorage.setItem(LAST_SEEN_EVENT_KEY, String(val));
  } catch (err) {
    console.warn("写入活动日志已读位点失败", err);
  }
}

function isSwitchKind(ev: AccountEvent): boolean {
  return ev.kind === "switch" || ev.kind === "sandbox";
}

function isAlertEvent(ev: AccountEvent): boolean {
  return ev.kind === "alert" || ev.level === "warn" || ev.level === "danger";
}

function filterEvents(events: readonly AccountEvent[], filter: ActivityFilter): AccountEvent[] {
  if (filter === FILTER_SWITCH) return events.filter(isSwitchKind);
  if (filter === FILTER_ALERT) return events.filter(isAlertEvent);
  return [...events];
}

function unreadAlertTone(events: readonly AccountEvent[], lastSeen: number): "danger" | "warn" | null {
  let hasWarn = false;
  for (const ev of events) {
    if (ev.id <= lastSeen) continue;
    if (ev.level === "danger") return "danger";
    if (ev.level === "warn") hasWarn = true;
  }
  return hasWarn ? "warn" : null;
}

function resolveEventAccountId(ev: AccountEvent, accounts: readonly Account[]): number {
  if (ev.account_id > 0 && accounts.some((a) => a.id === ev.account_id)) return ev.account_id;
  if (ev.email) {
    const target = canonicalGmail(ev.email);
    const match = accounts.find((a) => canonicalGmail(a.email) === target);
    if (match) return match.id;
  }
  return 0;
}

function levelDotCls(level: string): string {
  return LEVEL_DOT_CLASS[level] ?? "bg-ink-3";
}

function useGlobalEvents(open: boolean) {
  const [events, setEvents] = useState<AccountEvent[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [lastSeen, setLastSeen] = useState<number>(readLastSeenEvent);
  const openRef = useRef(open);
  openRef.current = open;
  const eventsRef = useRef(events);
  eventsRef.current = events;

  const markRead = useCallback((list: readonly AccountEvent[]) => {
    const maxVal = list.reduce((m, ev) => (ev.id > m ? ev.id : m), 0);
    if (maxVal > 0) {
      writeLastSeenEvent(maxVal);
      setLastSeen((prev) => (maxVal > prev ? maxVal : prev));
    }
  }, []);

  const load = useCallback(async (silent = false) => {
    if (!silent) setLoading(true);
    setError("");
    try {
      const list = await fetchAccountEvents({ limit: GLOBAL_EVENTS_LIMIT });
      setEvents(list);
      if (openRef.current) markRead(list);
    } catch (err) {
      if (err instanceof DOMException && err.name === "AbortError") return;
      if (!silent || openRef.current) setError(errText(err));
      else console.warn("后台拉取活动日志失败", err);
    } finally {
      if (!silent) setLoading(false);
    }
  }, [markRead]);

  useEffect(() => {
    void load(true);
    const timer = setInterval(() => {
      if (document.visibilityState === "visible") void load(true);
    }, ACTIVITY_POLL_MS);
    const onChanged = () => void load(true);
    window.addEventListener(EVENTS_CHANGED_TOPIC, onChanged);
    return () => {
      clearInterval(timer);
      window.removeEventListener(EVENTS_CHANGED_TOPIC, onChanged);
    };
  }, [load]);

  useEffect(() => {
    if (!open) return;
    markRead(eventsRef.current);
    void load(false);
  }, [open, load, markRead]);

  const clearAll = useCallback(async () => {
    try {
      await api.clearEvents();
      setEvents([]);
      setError("");
      notifyEventsChanged();
      toast.ok("活动日志已清空");
    } catch (err) {
      toast.err(errText(err));
    }
  }, []);

  return { events, loading, error, lastSeen, load, clearAll };
}

function ActivitySkeleton() {
  return (
    <div className="flex flex-col gap-2 px-1 py-2">
      {[0, 1, 2].map((idx) => (
        <div key={idx} className="flex items-start gap-2 rounded-[8px] px-2 py-1.5">
          <span className="mt-1.5 size-1.5 shrink-0 rounded-full skeleton" />
          <div className="flex flex-1 flex-col gap-1.5">
            <span className="h-3.5 w-3/5 rounded-[4px] skeleton" />
            <span className="h-3 w-4/5 rounded-[4px] skeleton" />
          </div>
        </div>
      ))}
    </div>
  );
}

function ActivityEventRow({
  ev,
  jumpId,
  now,
  onJump,
}: {
  ev: AccountEvent;
  jumpId: number;
  now: number;
  onJump: (id: number) => void;
}) {
  const kindLabel = KIND_LABELS[ev.kind] || ev.kind;
  const clickable = jumpId > 0;
  const badgeCls = ev.level === "danger"
    ? "bg-danger-soft text-danger"
    : ev.level === "warn"
      ? "bg-warn-soft text-warn"
      : "bg-fill text-ink-3";

  const content = (
    <>
      <span className={cx("mt-1.5 size-1.5 shrink-0 rounded-full", levelDotCls(ev.level))} />
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-1.5">
          <span className={cx("shrink-0 rounded-[4px] px-1 py-px text-2xs font-medium leading-[14px]", badgeCls)}>
            {kindLabel}
          </span>
          <span className="min-w-0 flex-1 truncate text-xs font-medium text-ink">{ev.title}</span>
          <Tooltip label={fmtTime(ev.created_at)}>
            <span className="shrink-0 text-2xs tnum text-ink-3">{fromNow(ev.created_at, now)}</span>
          </Tooltip>
        </div>
        {ev.detail && <p className="mt-0.5 line-clamp-2 break-words text-2xs text-ink-2">{ev.detail}</p>}
        {ev.email && (
          <div className="mt-1 flex items-center gap-1 text-2xs text-ink-3">
            <span className="truncate">{ev.email}</span>
            {clickable && <ArrowUpRight size={11} strokeWidth={2} className="shrink-0 text-accent" />}
          </div>
        )}
      </div>
    </>
  );

  if (clickable) {
    return (
      <button
        type="button"
        onClick={() => onJump(jumpId)}
        className="flex w-full items-start gap-2 rounded-[8px] px-2 py-2 text-left transition-colors duration-[100ms] hover:bg-fill"
      >
        {content}
      </button>
    );
  }
  return <div className="flex items-start gap-2 rounded-[8px] px-2 py-2">{content}</div>;
}

function ActivityPanelBody({
  events,
  filter,
  loading,
  error,
  now,
  accounts,
  onRetry,
  onJump,
}: {
  events: readonly AccountEvent[];
  filter: ActivityFilter;
  loading: boolean;
  error: string;
  now: number;
  accounts: readonly Account[];
  onRetry: () => void;
  onJump: (id: number) => void;
}) {
  if (loading && events.length === 0) return <ActivitySkeleton />;
  if (error && events.length === 0) {
    return (
      <div className="flex flex-col items-center gap-2 px-4 py-8 text-center">
        <AlertTriangle size={18} strokeWidth={2} className="text-danger" />
        <p className="text-xs text-danger">{error}</p>
        <Button size="xs" variant="secondary" icon={RefreshCw} onClick={onRetry}>
          重试
        </Button>
      </div>
    );
  }
  const filtered = filterEvents(events, filter);
  if (filtered.length === 0) {
    return (
      <div className="flex flex-col items-center gap-1.5 px-4 py-10 text-center text-ink-3">
        <Inbox size={20} strokeWidth={1.7} />
        <p className="text-xs">{events.length === 0 ? "暂无活动记录" : "当前筛选下没有记录"}</p>
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-0.5">
      {error && (
        <div className="mb-1 flex items-center justify-between gap-2 rounded-[7px] bg-danger-soft px-2.5 py-1.5 text-2xs text-danger">
          <span className="truncate">{error}</span>
          <button type="button" onClick={onRetry} className="shrink-0 font-semibold hover:underline">
            重试
          </button>
        </div>
      )}
      {filtered.map((ev) => (
        <ActivityEventRow
          key={ev.id}
          ev={ev}
          jumpId={resolveEventAccountId(ev, accounts)}
          now={now}
          onJump={onJump}
        />
      ))}
    </div>
  );
}

function buildActivityFilterItems(events: readonly AccountEvent[]): SegItem<ActivityFilter>[] {
  const switchCount = events.filter(isSwitchKind).length;
  const alertCount = events.filter(isAlertEvent).length;
  const hasDanger = events.some((ev) => ev.level === "danger");
  return [
    { value: FILTER_ALL, label: "全部", count: events.length },
    { value: FILTER_SWITCH, label: "切号沙盒", count: switchCount },
    { value: FILTER_ALERT, label: "异常告警", count: alertCount, tone: alertCount > 0 ? (hasDanger ? "danger" : "warn") : undefined },
  ];
}

function ActivityPopoverHeader({
  count,
  loading,
  clearRef,
  onRefresh,
  onAskClear,
}: {
  count: number;
  loading: boolean;
  clearRef: React.RefObject<HTMLButtonElement | null>;
  onRefresh: () => void;
  onAskClear: () => void;
}) {
  return (
    <div className="hairline-b flex items-center gap-1.5 px-3 py-2.5">
      <span className="flex-1 text-sm font-semibold text-ink">
        活动日志
        {count > 0 && <span className="ml-1.5 text-xs font-normal tnum text-ink-3">{count}</span>}
      </span>
      <IconButton icon={RefreshCw} size="xs" busy={loading} label="刷新活动日志" onClick={onRefresh} />
      <IconButton ref={clearRef} icon={Trash2} size="xs" tone="danger" disabled={count === 0} label="清空全部日志" onClick={onAskClear} />
    </div>
  );
}

/** 顶栏「活动日志时间线」图标按钮与弹层。 */
export function ActivityButton({ className, onJumpAccount }: ActivityButtonProps) {
  const accounts = useStore(app, visibleAccounts);
  const now = useNow(TIME_TICK_MS);
  const [open, setOpen] = useState(false);
  const [filter, setFilter] = useState<ActivityFilter>(FILTER_ALL);
  const [confirmClear, setConfirmClear] = useState(false);
  const btnRef = useRef<HTMLButtonElement>(null);
  const clearRef = useRef<HTMLButtonElement>(null);

  const { events, loading, error, lastSeen, load, clearAll } = useGlobalEvents(open);
  const badgeTone = useMemo(() => (open ? null : unreadAlertTone(events, lastSeen)), [events, lastSeen, open]);
  const filterItems = useMemo(() => buildActivityFilterItems(events), [events]);

  const handleJump = (accountId: number) => {
    setOpen(false);
    if (onJumpAccount) onJumpAccount(accountId);
    else jumpToAccount(accountId);
  };

  return (
    <>
      <span className={cx("relative inline-flex", className)}>
        <IconButton ref={btnRef} icon={Bell} label="活动日志与健康告警" active={open} onClick={() => setOpen((v) => !v)} />
        {badgeTone && (
          <span
            aria-label="有未读告警"
            className={cx(
              "pointer-events-none absolute right-1 top-1 size-2 rounded-full shadow-[0_0_0_1.5px_var(--tray)]",
              badgeTone === "danger" ? "bg-danger-dot" : "bg-warn-dot",
            )}
          />
        )}
      </span>
      <Popover open={open} onClose={() => { if (!confirmClear) setOpen(false); }} anchor={btnRef} placement="bottom-end" className="w-[380px] overflow-hidden p-0">
        <ActivityPopoverHeader count={events.length} loading={loading} clearRef={clearRef} onRefresh={() => void load(false)} onAskClear={() => setConfirmClear(true)} />
        <div className="px-2.5 pb-1.5 pt-2">
          <Segmented id="activity-filter" size="sm" full items={filterItems} value={filter} onChange={setFilter} />
        </div>
        <div className="thin-scroll max-h-[360px] overflow-y-auto px-1.5 pb-2">
          <ActivityPanelBody events={events} filter={filter} loading={loading} error={error} now={now} accounts={accounts} onRetry={() => void load(false)} onJump={handleJump} />
        </div>
      </Popover>
      <ConfirmPop
        open={confirmClear}
        onClose={() => setConfirmClear(false)}
        anchor={clearRef}
        placement="bottom-end"
        title="清空全部活动日志？"
        message="清空后无法恢复；仅删除审计记录，不影响任何账号与凭据。"
        confirmLabel="清空日志"
        danger
        onConfirm={clearAll}
      />
    </>
  );
}

function AccountEventTimeline({ events, now }: { events: readonly AccountEvent[]; now: number }) {
  return (
    <div className="flex flex-col gap-2">
      {events.map((ev) => (
        <div key={ev.id} className="flex items-start gap-2">
          <span className={cx("mt-1.5 size-1.5 shrink-0 rounded-full", levelDotCls(ev.level))} />
          <div className="min-w-0 flex-1">
            <div className="flex items-baseline justify-between gap-2">
              <span className="truncate text-xs font-medium text-ink">{ev.title}</span>
              <Tooltip label={fmtTime(ev.created_at)}>
                <span className="shrink-0 text-2xs tnum text-ink-3">{fromNow(ev.created_at, now)}</span>
              </Tooltip>
            </div>
            {ev.detail && <p className="mt-0.5 line-clamp-2 break-words text-2xs text-ink-3">{ev.detail}</p>}
          </div>
        </div>
      ))}
    </div>
  );
}

/** Inspector 底部挂载的当前账号专属健康时间线卡片；无事件时返回 null。 */
export function AccountActivityCard({ accountId }: AccountActivityCardProps) {
  const [events, setEvents] = useState<AccountEvent[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const now = useNow(TIME_TICK_MS);

  const loadAccountEvents = useCallback(async (signal?: AbortSignal, manual = false) => {
    if (!accountId || accountId <= 0) {
      setEvents([]);
      return;
    }
    if (manual) setBusy(true);
    setError("");
    try {
      const list = await fetchAccountEvents({ accountId, limit: ACCOUNT_EVENTS_LIMIT, signal });
      setEvents(list);
    } catch (err) {
      if (err instanceof DOMException && err.name === "AbortError") return;
      if (manual) setError(errText(err));
      else console.warn(`加载账号 ${accountId} 活动记录失败`, err);
    } finally {
      if (manual) setBusy(false);
    }
  }, [accountId]);

  useEffect(() => {
    setEvents([]);
    setError("");
    const ctrl = new AbortController();
    void loadAccountEvents(ctrl.signal, false);
    const onChanged = () => void loadAccountEvents(undefined, false);
    window.addEventListener(EVENTS_CHANGED_TOPIC, onChanged);
    return () => {
      ctrl.abort();
      window.removeEventListener(EVENTS_CHANGED_TOPIC, onChanged);
    };
  }, [loadAccountEvents]);

  if (events.length === 0) return null;

  return (
    <Card>
      <CardTitle right={<IconButton icon={RefreshCw} size="xs" busy={busy} label="刷新该账号最近活动" onClick={() => void loadAccountEvents(undefined, true)} />}>
        最近活动
      </CardTitle>
      {error && <p className="mb-2 rounded-[6px] bg-danger-soft px-2 py-1 text-2xs text-danger">{error}</p>}
      <AccountEventTimeline events={events} now={now} />
    </Card>
  );
}
