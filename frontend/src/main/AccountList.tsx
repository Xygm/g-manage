import { AnimatePresence, LayoutGroup, motion } from "motion/react";
import { AlertTriangle, ArrowDown, ArrowUp, Check, ChevronDown, ChevronRight, Download, Globe, Plus, SearchX, Sparkles } from "lucide-react";
import { memo, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import {
  activeCheckedIds, app, clientsOf, CLIENTS, copyTotp, displayRows, familyTopology, handleListRowClick, jumpToAccount, openTarget, select,
  selectAllDisplayed, toggleCheckedId, toggleCollapseFamily, toggleSortBy, visibleAccounts, type DisplayRow,
} from "../lib/app";
import { resolveColumns, type ColSpec, type ResolvedLayout } from "../lib/columns";
import { billingAlertOf, familyAlertOf, healthLabel, healthOf, openFamilySeatsOf, type Health, type LinkedManager, type Sort } from "../lib/health";
import {
  apiCreditAmountLabel, currentMonthStr, effectiveRegion, effectiveTier, familyCooldownOf, fmtCompactNum, humanQuotaError,
  isPaidTier, pct, poolRemaining, shortEmailPrefix,
} from "../lib/format";
import { modLabel } from "../lib/bridge";
import { useStore, shallowEqual } from "../lib/store";
import { fade, spring } from "../lib/motion";
import type { Account, ListColId } from "../lib/types";
import { Button, IconButton, Tooltip, cx, useFlash } from "../ui/button";
import { Avatar, Pill, QuotaBar, TagChip, TierBadge, TotpDigits, TotpRing, tagHue, type PillTone } from "../ui/display";

const HEADER_H = 28;
const ROW_H = 54;
const OVERSCAN = 8;

export function AccountList() {
  const loaded = useStore(app, (s) => s.loaded);
  const loadError = useStore(app, (s) => s.loadError);
  const allVisible = useStore(app, visibleAccounts);
  const rows = useStore(app, displayRows);
  const topo = useStore(app, familyTopology);
  const total = allVisible.length;
  const viewKey = useStore(app, (s) => `${s.filter}|${s.scope}|${s.tag}|${s.sort}|${s.sortDesc ? "d" : "a"}|${s.familyTree ? "t" : ""}|${s.query ? "q" : ""}`);
  const filter = useStore(app, (s) => s.filter);
  const sort = useStore(app, (s) => s.sort);
  const sortDesc = useStore(app, (s) => s.sortDesc);
  const listView = useStore(app, (s) => s.listView);
  const batchOpen = useStore(app, (s) => activeCheckedIds(s).length > 0);
  const scroller = useRef<HTMLDivElement>(null);
  const [range, setRange] = useState({ top: 0, height: 900, width: 860 });

  useLayoutEffect(() => {
    const el = scroller.current;
    if (!el) return;
    let raf = 0;
    const sync = () => {
      raf = 0;
      const top = el.scrollTop;
      const height = el.clientHeight || 900;
      const width = el.clientWidth || 860;
      setRange((prev) => (prev.top === top && prev.height === height && prev.width === width ? prev : { top, height, width }));
    };
    const onScroll = () => {
      if (!raf) raf = requestAnimationFrame(sync);
    };
    sync();
    el.addEventListener("scroll", onScroll, { passive: true });
    const ro = new ResizeObserver(sync);
    ro.observe(el);
    return () => {
      if (raf) cancelAnimationFrame(raf);
      el.removeEventListener("scroll", onScroll);
      ro.disconnect();
    };
  }, [loaded, total]);

  // 切换筛选条件时回到列表顶部，保留已挂载行节点复用，避免大批量销毁重建。
  useLayoutEffect(() => {
    if (scroller.current) scroller.current.scrollTop = 0;
  }, [viewKey]);

  const layout = useMemo(
    () => resolveColumns(allVisible, range.width, listView, sort),
    [allVisible, range.width, listView, sort],
  );

  if (!loaded) return <Skeleton />;
  if (loadError) return <Empty icon={AlertTriangle} title="读不到账号数据" desc={loadError} />;
  if (!total) {
    return (
      <Empty icon={Sparkles} title="还没有账号" desc="从日常 Chrome 里导入已登录的号，或者手动加一个">
        <Button icon={Download} onClick={() => app.set({ sheet: { kind: "import" } })}>
          从 Chrome 导入
        </Button>
        <Button variant="primary" icon={Plus} onClick={() => app.set({ sheet: { kind: "add" } })}>
          添加账号
        </Button>
      </Empty>
    );
  }

  if (rows.length === 0) {
    return (
      <div ref={scroller} role="listbox" aria-label="账号" className="h-full overflow-hidden">
        <EmptyFiltered filter={filter} />
      </div>
    );
  }

  const virtual = rows.length > 36;
  const contentTop = Math.max(0, range.top - HEADER_H);
  const start = virtual ? Math.max(0, Math.floor(contentTop / ROW_H) - OVERSCAN) : 0;
  const end = virtual ? Math.min(rows.length, Math.ceil((contentTop + range.height) / ROW_H) + OVERSCAN) : rows.length;
  const slice = virtual ? rows.slice(start, end) : rows;
  const padTop = start * ROW_H;
  const padBottom = (rows.length - end) * ROW_H + (batchOpen ? 58 : 0);
  const curMonth = currentMonthStr();

  return (
    <div ref={scroller} role="listbox" aria-label="账号" className="thin-scroll relative h-full overflow-y-auto overscroll-contain">
      <ListHeader cols={layout.cols} rows={rows} sort={sort} sortDesc={sortDesc} />
      <LayoutGroup id={`list-${viewKey}`}>
        <div
          className="relative px-1 pb-1"
          style={virtual ? { paddingTop: padTop + 2, paddingBottom: padBottom + 4 } : { paddingTop: 2, paddingBottom: batchOpen ? 60 : 4 }}
        >
          {virtual ? (
            slice.map((r, idx) => (
              <Row
                key={r.a.id}
                row={r}
                linkedMgr={topo.managerOfId.get(r.a.id)}
                nextId={rows[start + idx + 1]?.a.id}
                layout={layout}
                curMonth={curMonth}
                isLast={start + idx === rows.length - 1}
                viewKey={viewKey}
                animated={false}
              />
            ))
          ) : (
            <AnimatePresence initial={false}>
              {slice.map((r, idx) => (
                <Row
                  key={r.a.id}
                  row={r}
                  linkedMgr={topo.managerOfId.get(r.a.id)}
                  nextId={slice[idx + 1]?.a.id}
                  layout={layout}
                  curMonth={curMonth}
                  isLast={idx === slice.length - 1}
                  viewKey={viewKey}
                  animated
                />
              ))}
            </AnimatePresence>
          )}
        </div>
      </LayoutGroup>
      <ScrollSelectedIntoView scroller={scroller} rows={rows} />
    </div>
  );
}

/* ───────── 28px 吸顶微表头：自明列义 + 点击列头直接排序 ───────── */

function ListHeader({
  cols,
  rows,
  sort,
  sortDesc,
}: {
  cols: ColSpec[];
  rows: DisplayRow[];
  sort: Sort;
  sortDesc: boolean;
}) {
  const count = rows.length;
  const checkedInView = useStore(app, (s) => {
    if (!s.checkedIds.length || !rows.length) return 0;
    const set = new Set(s.checkedIds);
    let n = 0;
    for (const r of rows) {
      if (set.has(r.a.id)) n++;
    }
    return n;
  });
  const allChecked = count > 0 && checkedInView === count;
  const someChecked = checkedInView > 0 && !allChecked;
  const emailActive = sort === "email";
  return (
    <div
      role="presentation"
      className="sticky top-0 z-20 flex h-[28px] select-none items-center gap-2 bg-[color-mix(in_srgb,var(--surface)_84%,transparent)] px-3.5 text-[11px] font-medium tracking-[0.02em] text-ink-3 shadow-[inset_0_-0.5px_0_var(--line-strong)] backdrop-blur-md backdrop-saturate-150"
    >
      <button
        type="button"
        aria-label={allChecked ? "取消全选当前列表" : "全选当前列表"}
        aria-pressed={allChecked}
        title={allChecked ? "取消全选当前列表" : `全选当前列表 (${count})`}
        onClick={selectAllDisplayed}
        className={cx(
          "grid size-[16px] shrink-0 place-items-center rounded-[4.5px] transition-colors duration-[120ms]",
          allChecked
            ? "bg-accent text-white"
            : someChecked
              ? "bg-accent-soft text-accent shadow-[inset_0_0_0_1px_var(--accent)]"
              : "bg-surface shadow-[inset_0_0_0_1px_var(--line-strong)] hover:bg-fill",
        )}
      >
        {allChecked ? (
          <Check size={10} strokeWidth={3} />
        ) : someChecked ? (
          <span className="h-[1.5px] w-2 rounded-full bg-accent" />
        ) : null}
      </button>
      <div className="flex min-w-0 flex-1 items-center">
        <button
          type="button"
          onClick={() => toggleSortBy("email")}
          className={cx(
            "-ml-1 inline-flex h-5 items-center gap-1 rounded-[5px] px-1 transition-colors duration-[100ms] hover:bg-fill/80 hover:text-ink-2",
            emailActive && "font-semibold text-accent hover:text-accent",
          )}
        >
          <span>账号</span>
          <span className="font-normal tnum text-ink-3/75">{count}</span>
          {emailActive && (sortDesc ? <ArrowUp size={10} strokeWidth={2.4} /> : <ArrowDown size={10} strokeWidth={2.4} />)}
        </button>
      </div>
      {cols.map((c) => {
        const active = !!c.sortKey && sort === c.sortKey && c.sortKey !== "smart";
        // 额度列内容是「进度条 + 百分比」两格，表头居中横跨两格，不只标在百分比上
        const center = c.id === "quota";
        const right = c.align === "right" && !center;
        if (!c.sortKey) {
          return (
            <div key={c.id} style={{ width: c.width }} className={cx("shrink-0", right && "text-right", center && "text-center")}>
              {c.shortLabel}
            </div>
          );
        }
        return (
          <div
            key={c.id}
            style={{ width: c.width }}
            className={cx("flex shrink-0 items-center", center ? "justify-center" : right ? "justify-end" : "justify-start")}
          >
            <button
              type="button"
              title={`点击按「${c.label}」排序`}
              onClick={() => toggleSortBy(c.sortKey!)}
              className={cx(
                "inline-flex h-5 items-center gap-0.5 rounded-[5px] px-1 transition-colors duration-[100ms] hover:bg-fill/80 hover:text-ink-2",
                right ? "-mr-1" : center ? "" : "-ml-1",
                active && "font-semibold text-accent hover:text-accent",
              )}
            >
              {right && active && (sortDesc ? <ArrowDown size={10} strokeWidth={2.4} /> : <ArrowUp size={10} strokeWidth={2.4} />)}
              <span>{c.shortLabel}</span>
              {!right && active && (sortDesc ? <ArrowDown size={10} strokeWidth={2.4} /> : <ArrowUp size={10} strokeWidth={2.4} />)}
            </button>
          </div>
        );
      })}
      <div className="w-[28px] shrink-0" aria-hidden />
    </div>
  );
}

/** 按行号精确滚动，并扣除 28px 吸顶表头高度，避免键盘 ↑ 切号时选中行钻到表头下面。 */
function ScrollSelectedIntoView({ scroller, rows }: { scroller: React.RefObject<HTMLDivElement | null>; rows: DisplayRow[] }) {
  const id = useStore(app, (s) => s.selectedId);
  useEffect(() => {
    const el = scroller.current;
    if (!el || !id) return;
    const idx = rows.findIndex((r) => r.a.id === id);
    if (idx < 0) return;
    const rowTop = HEADER_H + idx * ROW_H + 2;
    const rowBottom = rowTop + ROW_H + 4;
    if (rowTop < el.scrollTop + HEADER_H + 2) el.scrollTop = Math.max(0, rowTop - HEADER_H - 2);
    else if (rowBottom > el.scrollTop + el.clientHeight) el.scrollTop = rowBottom - el.clientHeight;
  }, [id, rows, scroller]);
  return null;
}

const toneOf: Record<Health, PillTone> = { disabled: "danger", pending: "warn", due: "warn", revoked: "danger", unauth: "neutral", risk: "neutral", changed: "ok" };

const Row = memo(function Row({
  row,
  linkedMgr,
  nextId,
  layout,
  curMonth,
  isLast,
  viewKey,
  animated,
}: {
  row: DisplayRow;
  linkedMgr?: LinkedManager;
  nextId?: number;
  layout: ResolvedLayout;
  curMonth: string;
  isLast: boolean;
  viewKey: string;
  animated: boolean;
}) {
  const a = row.a;
  const selected = useStore(app, (s) => s.selectedId === a.id);
  const beforeSelected = useStore(app, (s) => nextId !== undefined && s.selectedId === nextId);
  const checked = useStore(app, (s) => s.checkedIds.includes(a.id));
  const clients = useStore(app, (s) => clientsOf(s, a.id), (x, y) => x.length === y.length && x.every((c, i) => c.target === y[i].target));
  const awaiting = useStore(app, (s) => s.awaitingAuth.includes(a.id));
  const syncingPerks = useStore(app, (s) => s.syncingPerksIds.includes(a.id) || (s.syncingAllPerks && !a.chrome_profile));
  const flashAt = useStore(app, (s) => (s.flash?.id === a.id ? s.flash.at : 0));
  const colors = useStore(app, (s) => s.settings?.tag_colors);
  const tag = useStore(app, (s) => s.tag);
  const h = healthOf(a);
  const label = healthLabel(a);
  const bill = billingAlertOf(a);
  const showBill = !!bill && h !== "disabled" && h !== "pending" && (bill.urgent || h === "risk" || h === "changed");
  const tier = a.service_disabled && a.appeal_at > 0 ? "" : effectiveTier(a);
  const paid = isPaidTier(tier);
  const qerr = a.has_token && a.quota_error ? humanQuotaError(a.quota_error) : null;
  const g = poolRemaining(a.quota, "gemini");
  const c = poolRemaining(a.quota, "claude");
  const isChild = row.treeRole === "child";
  const hasTreeChildren = row.treeRole === "manager" && (row.childCount ?? 0) > 0;
  const subNote = row.seatNote && !a.note ? `坑位：${row.seatNote}` : a.note;

  const hasSubLine = layout.hasInlineStatus || Boolean(subNote) || (layout.hasInlineTags && a.tags.length > 0);

  const inner = (
    <div
      data-row={a.id}
      role="option"
      aria-selected={selected || checked}
      tabIndex={selected ? 0 : -1}
      onMouseDown={(e) => {
        if (e.button !== 0) return;
        if (e.shiftKey) e.preventDefault(); // 防止 Shift 连选触发浏览器长段文字反白
        handleListRowClick(a.id, e.metaKey || e.ctrlKey, e.shiftKey);
      }}
      onFocus={() => {
        select(a.id);
      }}
      onDoubleClick={() => {
        openTarget(a, "browser");
      }}
      className={cx(
        "group relative flex h-[54px] items-center gap-2 rounded-[10px] px-2.5 outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent",
        !selected && !checked && !beforeSelected && !isLast && "after:pointer-events-none after:absolute after:bottom-0 after:left-[72px] after:right-2.5 after:h-[0.5px] after:bg-line hover:after:opacity-0",
      )}
    >
      {/* 选中高亮：立体浮雕微内框 + 左侧 2.5px 指示锚条 */}
      {selected && !checked && (
        <motion.span
          layoutId={`row-selection-${viewKey}`}
          transition={spring.snap}
          className="pointer-events-none absolute inset-0 rounded-[10px] bg-[color-mix(in_srgb,var(--accent)_8%,transparent)] shadow-[inset_0_0_0_0.5px_color-mix(in_srgb,var(--accent)_26%,transparent),inset_0_1px_0_rgb(255_255_255/0.08)]"
        >
          <span className="absolute left-1 top-1/2 h-[20px] w-[2.5px] -translate-y-1/2 rounded-full bg-accent" />
        </motion.span>
      )}
      {checked && (
        <span className="pointer-events-none absolute inset-0 rounded-[10px] bg-[color-mix(in_srgb,var(--accent)_9%,transparent)] shadow-[inset_0_0_0_0.5px_color-mix(in_srgb,var(--accent)_28%,transparent)]">
          {selected && <span className="absolute left-1 top-1/2 h-[20px] w-[2.5px] -translate-y-1/2 rounded-full bg-accent" />}
        </span>
      )}
      {!selected && !checked && <span className="pointer-events-none absolute inset-0 rounded-[10px] transition-colors duration-[100ms] group-hover:bg-fill/55" />}
      {flashAt > 0 && (
        <motion.span
          key={flashAt}
          initial={{ opacity: 0.9 }}
          animate={{ opacity: 0, transition: { duration: 0.6, ease: "easeOut" } }}
          className="pointer-events-none absolute inset-0 rounded-[10px] bg-ok-soft"
        />
      )}

      <button
        type="button"
        aria-label={checked ? `取消勾选 ${a.email}` : `勾选 ${a.email}`}
        aria-pressed={checked}
        onMouseDown={(e) => {
          e.stopPropagation();
          if (e.shiftKey) e.preventDefault();
        }}
        onClick={(e) => {
          e.stopPropagation();
          toggleCheckedId(a.id, e.shiftKey);
        }}
        className={cx(
          "relative grid size-[16px] shrink-0 place-items-center rounded-[4.5px] transition-colors duration-[120ms]",
          checked ? "bg-accent text-white" : "bg-surface shadow-[inset_0_0_0_1px_var(--line-strong)] hover:bg-fill",
        )}
      >
        {checked && <Check size={10} strokeWidth={3} />}
      </button>

      {isChild && (
        <span aria-hidden className="relative ml-1 mr-0.5 flex h-full w-3.5 shrink-0 items-center justify-center">
          <span
            className={cx(
              "absolute left-1 w-px bg-line-strong",
              row.isLastChild ? "top-0 h-1/2" : "inset-y-0",
            )}
          />
          <span className="absolute left-1 top-1/2 h-px w-2.5 bg-line-strong" />
        </span>
      )}

      <Avatar src={a.has_avatar ? `/api/accounts/${a.id}/avatar` : undefined} email={a.email} size={isChild ? 24 : 28} className="relative ml-0.5" />

      <div className="relative flex min-w-0 flex-1 flex-col justify-center pl-0.5">
        <div className="flex min-w-0 items-center gap-1">
          <span className={cx("truncate text-[13.5px] tracking-[-0.008em] text-ink", selected ? "font-semibold" : "font-medium")}>{a.email}</span>
          <TierBadge tier={tier} />
          {!isChild && linkedMgr && !linkedMgr.isExternal && linkedMgr.manager && (
            <Tooltip label={`已归属本库主号：${linkedMgr.manager.email}（点击跳转主号）`}>
              <button
                type="button"
                onMouseDown={(e) => e.stopPropagation()}
                onClick={(e) => {
                  e.stopPropagation();
                  jumpToAccount(linkedMgr.manager!.id);
                }}
                className="inline-flex h-[17px] shrink-0 items-center gap-0.5 rounded-[5px] bg-accent-soft px-1.5 text-2xs font-medium text-accent transition-colors duration-[100ms] hover:brightness-95"
              >
                <span>归属 · {shortEmailPrefix(linkedMgr.manager.email, 10)}</span>
              </button>
            </Tooltip>
          )}
          {linkedMgr?.isExternal && (() => {
            const extRef = linkedMgr.managerEmail || linkedMgr.managerName || "";
            const extShort = shortEmailPrefix(extRef, 10);
            const extFull =
              linkedMgr.managerEmail && linkedMgr.managerName
                ? `${linkedMgr.managerEmail}（${linkedMgr.managerName}）`
                : extRef || "主号未识别";
            return (
              <Tooltip label={`外部家庭组（主号不在本库）：${extFull}`}>
                <span className="inline-flex h-[17px] shrink-0 items-center gap-0.5 rounded-[5px] bg-warn-soft px-1.5 text-2xs font-medium text-warn">
                  <span>{extShort ? `外部组 · ${extShort}` : "外部组"}</span>
                </span>
              </Tooltip>
            );
          })()}
          {hasTreeChildren && (
            <Tooltip label={row.collapsed ? `展开名下 ${row.childCount} 个本地队员号` : `折叠名下 ${row.childCount} 个本地队员号`}>
              <button
                type="button"
                onMouseDown={(e) => e.stopPropagation()}
                onClick={(e) => {
                  e.stopPropagation();
                  toggleCollapseFamily(a.id);
                }}
                className="inline-flex h-[17px] shrink-0 items-center gap-0.5 rounded-[5px] bg-fill px-1 text-2xs font-medium text-ink-2 transition-colors duration-[100ms] hover:bg-fill-strong hover:text-ink"
              >
                {row.collapsed ? <ChevronRight size={10} strokeWidth={2.4} /> : <ChevronDown size={10} strokeWidth={2.4} />}
                <span className="tnum">{row.childCount} 子号</span>
              </button>
            </Tooltip>
          )}
          {clients.map((cl) => (
            <Tooltip key={cl.target} label={`${CLIENTS[cl.target].name} 正在用这个号`}>
              <span className="shrink-0 rounded-[5px] bg-accent px-1 text-2xs font-semibold leading-4 text-accent-fg shadow-[inset_0_0.5px_0_rgb(255_255_255/0.25)]">
                {CLIENTS[cl.target].short}
              </span>
            </Tooltip>
          ))}
          {a.sandbox_ide && (
            <Tooltip label="独立沙盒 IDE 窗口正在运行这个号">
              <span className="shrink-0 rounded-[5px] bg-ok-soft px-1 text-2xs font-semibold leading-4 text-ok shadow-[inset_0_0_0_0.5px_color-mix(in_srgb,var(--ok)_28%,transparent)]">
                沙盒IDE
              </span>
            </Tooltip>
          )}
          {a.sandbox_wsl && (
            <Tooltip label="独立沙盒 WSL CLI 终端正在使用这个号">
              <span className="shrink-0 rounded-[5px] bg-ok-soft px-1 text-2xs font-semibold leading-4 text-ok shadow-[inset_0_0_0_0.5px_color-mix(in_srgb,var(--ok)_28%,transparent)]">
                沙盒WSL
              </span>
            </Tooltip>
          )}
        </div>
        {hasSubLine && (
          <div className="mt-0.5 flex min-w-0 items-center gap-1.5 text-xs text-ink-3">
            {layout.hasInlineStatus && <StatusText a={a} h={h} awaiting={awaiting} bill={showBill ? bill : null} />}
            {subNote && <span className="truncate">{subNote}</span>}
            {layout.hasInlineTags && a.tags.length > 0 && (
              <span className="flex min-w-0 shrink-0 items-center gap-1">
                {a.tags.slice(0, 2).map((t) => (
                  <TagChip
                    key={t}
                    tag={t}
                    hue={tagHue(t, colors)}
                    active={tag === t}
                    className="h-[17px] max-w-[5.5rem] text-2xs"
                    onClick={(e) => {
                      e.stopPropagation();
                      app.set({ tag: tag === t ? "" : t });
                    }}
                  />
                ))}
                {a.tags.length > 2 && <span className="text-2xs text-ink-3">+{a.tags.length - 2}</span>}
              </span>
            )}
          </div>
        )}
      </div>

      {layout.cols.map((col) => (
        <RowCell
          key={col.id}
          colId={col.id}
          width={col.width}
          a={a}
          h={h}
          label={label}
          bill={bill}
          showBill={showBill}
          awaiting={awaiting}
          syncingPerks={syncingPerks}
          paid={paid}
          tier={tier}
          curMonth={curMonth}
          qerr={qerr}
          g={g}
          c={c}
          colors={colors}
          activeTag={tag}
          linkedMgr={linkedMgr}
        />
      ))}

      <div className="relative flex w-[28px] shrink-0 justify-end">
        <IconButton
          icon={Globe}
          label="打开这个号的独立浏览器"
          kbd={modLabel("O")}
          onClick={(e) => {
            e.stopPropagation();
            openTarget(a, "browser");
          }}
          onMouseDown={(e) => e.stopPropagation()}
        />
      </div>
    </div>
  );

  if (!animated) return inner;
  return (
    <motion.div
      initial={{ opacity: 0, height: 0 }}
      animate={{ opacity: 1, height: ROW_H, transition: { height: spring.snap, opacity: fade.in } }}
      exit={{ opacity: 0, height: 0, transition: { height: spring.snap, opacity: fade.out } }}
      className="relative overflow-hidden"
    >
      {inner}
    </motion.div>
  );
});

/* ───────── 固定列宽单元格：像素级同轴对齐，空值统一显示 — ───────── */

function QuietDash({ hint }: { hint?: string }) {
  const dash = <span className="block select-none text-right text-xs text-ink-3/45">—</span>;
  return hint ? <Tooltip label={hint}>{dash}</Tooltip> : dash;
}

/**
 * 额度列每一行都分成同样的两格：左格 32px 放图形（进度条 / 警告图标），右格 28px 放文字（百分比 / 异常 / —），
 * 不同状态的行因此共用同一条左右边线，不会一行一个起点。
 */
function QuotaSlots({ left, right, rightCls }: { left?: React.ReactNode; right: React.ReactNode; rightCls?: string }) {
  return (
    <span className="flex items-center justify-end gap-1">
      <span className="flex w-[32px] shrink-0 flex-col gap-[3px]">{left}</span>
      <span className={cx("w-[28px] shrink-0 text-right text-xs tnum", rightCls)}>{right}</span>
    </span>
  );
}

function PerksShimmer() {
  return <span className="ml-auto block h-2.5 w-8 rounded-full skeleton" />;
}

function RowCell({
  colId,
  width,
  a,
  h,
  label,
  bill,
  showBill,
  awaiting,
  syncingPerks,
  paid,
  tier,
  curMonth,
  qerr,
  g,
  c,
  colors,
  activeTag,
  linkedMgr,
}: {
  colId: ListColId;
  width: number;
  a: Account;
  h: Health;
  label: { text: string; hint: string };
  bill: ReturnType<typeof billingAlertOf>;
  showBill: boolean;
  awaiting: boolean;
  syncingPerks: boolean;
  paid: boolean;
  tier: string;
  curMonth: string;
  qerr: ReturnType<typeof humanQuotaError> | null;
  g: number | null;
  c: number | null;
  colors: Record<string, string> | undefined;
  activeTag: string;
  linkedMgr?: LinkedManager;
}) {
  const p = a.perks;
  const style = { width };

  switch (colId) {
    case "tags":
      return (
        <div style={style} className="relative flex shrink-0 items-center gap-1 overflow-hidden">
          {a.tags.slice(0, 2).map((t) => (
            <TagChip
              key={t}
              tag={t}
              hue={tagHue(t, colors)}
              active={activeTag === t}
              className="max-w-[4.7rem]"
              onClick={(e) => {
                e.stopPropagation();
                app.set({ tag: activeTag === t ? "" : t });
              }}
            />
          ))}
          {a.tags.length > 2 && <span className="shrink-0 text-2xs text-ink-3">+{a.tags.length - 2}</span>}
        </div>
      );

    case "status":
      return (
        <div style={style} className="relative shrink-0">
          {awaiting ? (
            <Pill tone="accent" dot className="[&>span:first-child]:breathe">
              等待授权…
            </Pill>
          ) : showBill && bill ? (
            <Pill tone={bill.tone} dot title={bill.hint}>
              {bill.text}
            </Pill>
          ) : h === "changed" ? (
            /* 健康常态不再用无边框漂浮胶囊，圆点与上方各行胶囊严格穿成一条垂直线 */
            <span title={label.hint} className="inline-flex h-[22px] max-w-full items-center gap-1.5 pl-2 text-xs text-ink-3">
              <span className="size-1.5 shrink-0 rounded-full bg-ok-dot/75" />
              <span className="truncate">已改密</span>
            </span>
          ) : (
            <Pill tone={toneOf[h]} dot={h !== "risk"} progress={h === "risk" && a.risk_days ? a.login_days / a.risk_days : undefined} title={label.hint}>
              {label.text}
            </Pill>
          )}
        </div>
      );

    case "flow": {
      if (syncingPerks && p?.flow_credits === undefined) {
        return (
          <div style={style} className="relative shrink-0">
            <PerksShimmer />
          </div>
        );
      }
      if (p?.flow_credits !== undefined) {
        const tip = `Flow 剩余 ${p.flow_credits.toLocaleString("en-US")} 积分${p.flow_next_grant_at ? ` · 下次到账 ${p.flow_next_grant_at}` : ""}`;
        return (
          <div style={style} className="relative shrink-0">
            <Tooltip label={tip}>
              <span className={cx("block text-right text-sm font-medium tnum", p.flow_credits > 0 ? "text-ink" : "text-ink-3")}>
                {fmtCompactNum(p.flow_credits)}
              </span>
            </Tooltip>
          </div>
        );
      }
      return (
        <div style={style} className="relative shrink-0">
          <QuietDash hint={paid ? "会员号尚未同步 Flow 积分，可在右侧卡片点 ↻ 读取" : undefined} />
        </div>
      );
    }

    case "colab": {
      if (syncingPerks && p?.colab_cu === undefined) {
        return (
          <div style={style} className="relative shrink-0">
            <PerksShimmer />
          </div>
        );
      }
      if (p?.colab_cu !== undefined) {
        const gpuTip = p.colab_gpus?.length ? ` · 可用 ${p.colab_gpus.slice(0, 4).join(" / ")}` : "";
        // 列宽有限，整数显示（1,000 / 2,495）不带单位；精确值和单位在悬停提示里
        return (
          <div style={style} className="relative shrink-0">
            <Tooltip label={`Colab 剩余 ${p.colab_cu} 计算单元（CU）${gpuTip}`}>
              <span className={cx("block text-right text-sm font-medium tnum", p.colab_cu > 0 ? "text-ink" : "text-ink-3")}>
                {fmtCompactNum(Math.round(p.colab_cu))}
              </span>
            </Tooltip>
          </div>
        );
      }
      return (
        <div style={style} className="relative shrink-0">
          <QuietDash hint={paid ? "会员号尚未同步 Colab 算力" : undefined} />
        </div>
      );
    }

    case "api": {
      if (syncingPerks && p?.api_credit_balance === undefined && !p?.api_credit_claimed_month) {
        return (
          <div style={style} className="relative shrink-0">
            <PerksShimmer />
          </div>
        );
      }
      const claimedNow = p?.api_credit_claimed_month === curMonth;
      if (claimedNow && p?.api_credit_balance !== undefined) {
        const amt = p.api_credit_balance >= 100 ? `$${Math.round(p.api_credit_balance)}` : `$${p.api_credit_balance.toFixed(1).replace(/\.0$/, "")}`;
        return (
          <div style={style} className="relative shrink-0">
            <Tooltip label={`本月 API 赠金已激活 · 剩余 $${p.api_credit_balance.toFixed(2)}${p.api_credit_total ? ` / $${p.api_credit_total}` : ""}`}>
              <span className={cx("block text-right text-sm font-medium tnum", p.api_credit_balance > 0 ? "text-ok" : "text-ink-3")}>{amt}</span>
            </Tooltip>
          </div>
        );
      }
      if (claimedNow) {
        return (
          <div style={style} className="relative shrink-0">
            <Tooltip label={`已记录 ${curMonth} 开发者赠金已领取`}>
              <span className="block text-right text-xs font-medium text-ok">已领</span>
            </Tooltip>
          </div>
        );
      }
      if (paid) {
        return (
          <div style={style} className="relative shrink-0">
            <Tooltip label={`本月 ${p?.api_credit_total ? `$${p.api_credit_total}/月` : apiCreditAmountLabel(tier)} 赠金待激活或确认`}>
              <span className="block text-right text-xs font-medium text-warn">待领</span>
            </Tooltip>
          </div>
        );
      }
      return (
        <div style={style} className="relative shrink-0">
          <QuietDash />
        </div>
      );
    }

    case "family": {
      if (syncingPerks && !p?.family_role && !p?.family_seats?.length) {
        return (
          <div style={style} className="relative shrink-0">
            <PerksShimmer />
          </div>
        );
      }
      const famAlert = familyAlertOf(a);
      const reg = effectiveRegion(a);
      const regTip = reg ? ` · ${reg}` : "";
      if (famAlert) {
        const short = famAlert.kind === "unshared" ? "未共享" : famAlert.kind === "seat_overdue" ? "车位超期" : "车位临期";
        return (
          <div style={style} className="relative shrink-0">
            <Tooltip label={famAlert.hint}>
              <span className={cx("block text-right text-xs font-medium", famAlert.tone === "danger" ? "text-danger" : "text-warn")}>
                {short}
              </span>
            </Tooltip>
          </div>
        );
      }
      if (p?.family_role === "manager") {
        const openSeats = openFamilySeatsOf(a);
        const used = Math.max(0, 5 - openSeats);
        return (
          <div style={style} className="relative shrink-0">
            <Tooltip label={`家庭组车头${regTip} · 已占 ${used}/5 席，空余 ${openSeats} 席`}>
              <span className={cx("block text-right text-xs font-medium tnum", openSeats > 0 ? "text-ok" : "text-ink-3")}>
                {openSeats > 0 ? `空 ${openSeats}/5` : "满 5/5"}
              </span>
            </Tooltip>
          </div>
        );
      }
      if (p?.family_role === "member" || linkedMgr) {
        if (linkedMgr && !linkedMgr.isExternal && linkedMgr.manager) {
          return (
            <div style={style} className="relative shrink-0">
              <Tooltip label={`本库家庭组子号 · 归属主号：${linkedMgr.manager.email}${regTip}`}>
                <span className="block text-right text-xs font-medium text-accent">本库子号</span>
              </Tooltip>
            </div>
          );
        }
        const extDesc =
          linkedMgr?.managerEmail && linkedMgr?.managerName
            ? `${linkedMgr.managerEmail}（${linkedMgr.managerName}）`
            : linkedMgr?.managerEmail || linkedMgr?.managerName || "主号不在本库";
        return (
          <div style={style} className="relative shrink-0">
            <Tooltip label={`外部家庭组 · 主号：${extDesc}${regTip}`}>
              <span className="block text-right text-xs font-medium text-warn">外部组</span>
            </Tooltip>
          </div>
        );
      }
      const cd = familyCooldownOf(p?.family_left_date);
      if (cd?.active) {
        return (
          <div style={style} className="relative shrink-0">
            <Tooltip label={`12 个月换组冷却中 · 还剩 ${cd.daysLeft} 天（至 ${cd.untilDate}）`}>
              <span className="block text-right text-xs font-medium text-warn">冷却中</span>
            </Tooltip>
          </div>
        );
      }
      if (p?.family_role === "none" && paid) {
        return (
          <div style={style} className="relative shrink-0">
            <Tooltip label={`未建家庭组${regTip} · 可拉 5 个成员共享会员`}>
              <span className="block text-right text-xs text-ink-3">未建组</span>
            </Tooltip>
          </div>
        );
      }
      return (
        <div style={style} className="relative shrink-0">
          <QuietDash />
        </div>
      );
    }

    case "renewal": {
      if (syncingPerks && !p?.renewal_date) {
        return (
          <div style={style} className="relative shrink-0">
            <PerksShimmer />
          </div>
        );
      }
      if (p?.renewal_date) {
        const auto = p.billing_state === "auto_renew";
        const suffix = auto ? "续" : p.billing_state === "cancelled" ? "止" : "";
        const toneCls =
          bill?.urgent && bill.tone === "danger"
            ? "font-semibold text-danger"
            : bill
              ? "font-medium text-warn"
              : "text-ink-2";
        const tip = `${p.renewal_date} ${auto ? "自动扣费" : "到期"}${bill ? `（${bill.text}）` : ""}`;
        return (
          <div style={style} className="relative shrink-0">
            <Tooltip label={tip}>
              <span className={cx("flex items-baseline justify-end gap-0.5 font-mono text-xs tnum", toneCls)}>
                <span>{p.renewal_date.slice(5)}</span>
                {suffix && <span className={cx("font-sans text-2xs", bill?.urgent ? "opacity-90" : "text-ink-3")}>{suffix}</span>}
              </span>
            </Tooltip>
          </div>
        );
      }
      if (p?.billing_state === "expired") {
        return (
          <div style={style} className="relative shrink-0 text-right text-xs text-ink-3">
            已到期
          </div>
        );
      }
      return (
        <div style={style} className="relative shrink-0">
          <QuietDash hint={paid ? "尚未记录订阅到期或扣费日" : undefined} />
        </div>
      );
    }

    case "quota": {
      if (a.has_token && a.quota && !(a.service_disabled && a.appeal_at > 0)) {
        const gp = g === null ? null : pct(g);
        const cp = c === null ? null : pct(c);
        const minP = gp !== null && cp !== null ? Math.min(gp, cp) : gp ?? cp;
        return (
          <div style={style} className={cx("relative shrink-0", qerr && "opacity-50")}>
            <Tooltip label={`Gemini ${gp === null ? "—" : gp + "%"} · Claude / GPT ${cp === null ? "—" : cp + "%"}（右侧显示较低池百分比）`}>
              <QuotaSlots
                left={
                  <>
                    <QuotaBar fraction={g} thin label="Gemini 剩余" />
                    <QuotaBar fraction={c} thin label="Claude 剩余" className="[--bar-ok:var(--violet)]" />
                  </>
                }
                right={minP === null ? "—" : `${minP}%`}
                rightCls={cx("font-medium", minP === null ? "text-ink-3" : minP <= 0 ? "text-danger" : minP < 20 ? "text-warn" : "text-ink-2")}
              />
            </Tooltip>
          </div>
        );
      }
      if (qerr && !qerr.revoked && !(a.service_disabled && a.appeal_at > 0)) {
        return (
          <div style={style} className="relative shrink-0">
            <Tooltip label={qerr.text}>
              <QuotaSlots
                left={<AlertTriangle size={11} strokeWidth={2.1} className="self-end text-danger" />}
                right="异常"
                rightCls="text-danger"
              />
            </Tooltip>
          </div>
        );
      }
      return (
        <div style={style} className="relative shrink-0">
          <QuotaSlots right="—" rightCls="select-none text-ink-3/45" />
        </div>
      );
    }

    case "totp":
      return (
        <div style={style} className="relative flex shrink-0 justify-end">
          {/* 空值的 — 与验证码按钮内文字右缘对齐（按钮有 4px 内边距） */}
          {a.has_totp ? <TotpButton a={a} /> : <span className="pr-1"><QuietDash /></span>}
        </div>
      );
  }
}

function StatusText({ a, h, awaiting, bill }: { a: Account; h: Health; awaiting: boolean; bill: ReturnType<typeof billingAlertOf> }) {
  if (awaiting) return <span className="text-accent">等待授权…</span>;
  if (bill) return <span className={cx("whitespace-nowrap", bill.tone === "danger" ? "text-danger" : "text-warn")}>{bill.text}</span>;
  const l = healthLabel(a);
  const cls = h === "pending" || h === "due" ? "text-warn" : h === "revoked" || h === "disabled" ? "text-danger" : "";
  return <span className={cx("whitespace-nowrap", cls)}>{l.text}</span>;
}

/** 列表里直接点验证码复制：登录时最常用的动作。 */
function TotpButton({ a }: { a: Account }) {
  const code = useStore(app, (s) => s.totp.codes[String(a.id)]);
  const err = useStore(app, (s) => s.totp.errors[String(a.id)]);
  const timing = useStore(app, (s) => ({ end: s.totp.periodEnd, period: s.totp.period }), shallowEqual);
  const [done, flash] = useFlash();
  if (err) {
    return (
      <Tooltip label={`2FA 密钥有问题：${err}`}>
        <span className="px-2 text-xs text-danger">2FA 无效</span>
      </Tooltip>
    );
  }
  return (
    <Tooltip label={done ? "已复制" : "点一下复制验证码"} kbd={modLabel("C")}>
      <motion.button
        type="button"
        whileTap={{ scale: 0.95 }}
        transition={spring.press}
        onMouseDown={(e) => e.stopPropagation()}
        onClick={async (e) => {
          e.stopPropagation();
          select(a.id);
          if (await copyTotp(a)) flash();
        }}
        className={cx(
          "flex h-7 items-center gap-1 rounded-[8px] px-1 text-sm font-medium transition-colors duration-[120ms]",
          done ? "bg-ok-soft text-ok" : "text-ink-2 hover:bg-fill hover:text-ink",
        )}
      >
        <TotpDigits code={code} />
        <TotpRing periodEnd={timing.end} period={timing.period} />
      </motion.button>
    </Tooltip>
  );
}

/* ───────── 空状态 / 加载 ───────── */

function Empty({ icon: Icon, title, desc, children }: { icon: typeof Sparkles; title: string; desc?: string; children?: React.ReactNode }) {
  return (
    <motion.div initial={{ opacity: 0, y: 6 }} animate={{ opacity: 1, y: 0, transition: spring.glide }} className="flex h-full flex-col items-center justify-center gap-3 p-8 text-center">
      <span className="grid size-12 place-items-center rounded-[14px] bg-fill text-ink-3">
        <Icon size={22} strokeWidth={1.7} />
      </span>
      <div>
        <p className="text-md font-semibold text-ink">{title}</p>
        {desc && <p className="mt-1 max-w-[340px] text-sm text-ink-3">{desc}</p>}
      </div>
      {children && <div className="mt-1 flex gap-2">{children}</div>}
    </motion.div>
  );
}

function EmptyFiltered({ filter }: { filter: string }) {
  const scope = useStore(app, (s) => s.scope);
  const hasQuery = useStore(app, (s) => !!s.query || !!s.tag || s.scope !== "all");
  const reset = () => app.set({ filter: "all", scope: "all", tag: "", query: "" });
  if (scope === "billing" && !app.get().query && !app.get().tag) {
    return (
      <Empty icon={Sparkles} title="没有急着退订的号" desc="5 天内自动扣费的号会出现在这里">
        <Button onClick={reset}>查看全部账号</Button>
      </Empty>
    );
  }
  if (scope === "family_open" && !app.get().query && !app.get().tag) {
    return (
      <Empty icon={Sparkles} title="暂时没有空余车位" desc="未满员的车头号或尚未建组的 Pro / Ultra 会员号会出现在这里">
        <Button onClick={reset}>查看全部账号</Button>
      </Empty>
    );
  }
  if (scope === "family_due" && !app.get().query && !app.get().tag) {
    return (
      <Empty icon={Sparkles} title="家庭组车位与共享都正常" desc="拼车席位临期或漏开 Google One 家庭共享的车头会出现在这里">
        <Button onClick={reset}>查看全部账号</Button>
      </Empty>
    );
  }
  if (scope === "family_external" && !app.get().query && !app.get().tag) {
    return (
      <Empty icon={Sparkles} title="没有外部家庭组的账号" desc="加入了他人的外部家庭组（主号不在本库）的账号会在这里单独列出">
        <Button onClick={reset}>查看全部账号</Button>
      </Empty>
    );
  }
  if (!hasQuery && filter === "disabled") return <Empty icon={Sparkles} title="没有服务停用的号" desc="Antigravity 对话服务受限的号会出现在这里" />;
  if (!hasQuery && filter === "password") return <Empty icon={Sparkles} title="手头改密的事都清了" desc="风控期满的号会自动出现在这里" />;
  if (!hasQuery && filter === "auth") return <Empty icon={Sparkles} title="授权都正常" desc="授权过期的号会自动出现在这里" />;
  return (
    <Empty icon={SearchX} title="没找到符合条件的号" desc="换个关键词，或者清空筛选看看">
      <Button onClick={reset}>清空筛选</Button>
    </Empty>
  );
}

function Skeleton() {
  const rows = useMemo(() => Array.from({ length: 9 }, (_, i) => i), []);
  return (
    <div className="p-1" aria-busy>
      {rows.map((i) => (
        <div key={i} className="flex h-[54px] items-center gap-3 px-2.5">
          <span className="skeleton size-[30px] rounded-full" />
          <span className="flex flex-1 flex-col gap-1.5">
            <span className="skeleton h-3 w-[38%] rounded" />
            <span className="skeleton h-2.5 w-[22%] rounded" />
          </span>
          <span className="skeleton h-5 w-24 rounded-full" />
        </div>
      ))}
    </div>
  );
}
