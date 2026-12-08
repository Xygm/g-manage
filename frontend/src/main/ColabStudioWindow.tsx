import { AppWindow, ChevronDown, FileCode2, Moon, Sun } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { api } from "../lib/api";
import {
  app, isColabSessionActive, loadAll, runColabCell, saveColabCells, visibleAccounts,
} from "../lib/app";
import { bindTitlebar, isNativeMac, post } from "../lib/bridge";
import {
  COLAB_MULTI_CELL_TEMPLATE, detectUnsafeColabSnippet, formatColabRuntimeEst, hasColabGPU, pickBestColabAccount,
} from "../lib/colab";
import { effectiveTier } from "../lib/format";
import { useStore } from "../lib/store";
import { setThemePref, useThemePref } from "../lib/theme";
import type { Account, ColabSessionView } from "../lib/types";
import { Button, IconButton, cx } from "../ui/button";
import { Avatar, TierBadge } from "../ui/display";
import { Menu, Popover, type MenuItem } from "../ui/overlay";
import { Toaster } from "../ui/toaster";
import {
  exportNotebookCells, makeCellId, NotebookFooterBar, NotebookSheetBody, useNotebookEditor,
} from "./ColabNotebookSheet";

function parseInitialAccountId(): number {
  const raw = new URLSearchParams(location.search).get("account");
  const n = raw ? Number.parseInt(raw, 10) : 0;
  return Number.isFinite(n) && n > 0 ? n : 0;
}

function StudioAccountSwitcher({
  accounts,
  sessions,
  target,
  onPick,
}: {
  accounts: readonly Account[];
  sessions: readonly ColabSessionView[];
  target: Account | null;
  onPick: (id: number) => void;
}) {
  const [open, setOpen] = useState(false);
  const btnRef = useRef<HTMLButtonElement>(null);
  const activeSet = useMemo(() => new Set(sessions.filter(isColabSessionActive).map((s) => s.account_id)), [sessions]);

  const sorted = useMemo(() => {
    const valid = accounts.filter((a) => !a.service_disabled);
    return [...valid].sort((x, y) => {
      const ax = Number(activeSet.has(x.id));
      const ay = Number(activeSet.has(y.id));
      if (ax !== ay) return ay - ax;
      const gx = Number(hasColabGPU(x, "A100"));
      const gy = Number(hasColabGPU(y, "A100"));
      if (gx !== gy) return gy - gx;
      return (y.perks?.colab_cu ?? -1) - (x.perks?.colab_cu ?? -1) || x.id - y.id;
    });
  }, [accounts, activeSet]);

  const items: MenuItem[] = sorted.slice(0, 40).map((a) => {
    const cu = a.perks?.colab_cu;
    const est = cu && cu > 0 && hasColabGPU(a, "A100") ? ` · ${formatColabRuntimeEst(cu, "A100")}` : "";
    const tag = activeSet.has(a.id) ? "运行中" : cu !== undefined ? `${Math.round(cu)} CU${est}` : undefined;
    return { label: a.email, hint: tag, checked: target?.id === a.id, onSelect: () => onPick(a.id) };
  });

  return (
    <>
      <button
        ref={btnRef}
        type="button"
        onClick={() => setOpen((v) => !v)}
        className="flex min-w-0 max-w-[340px] items-center gap-2 rounded-[8px] bg-surface px-2.5 py-1 text-left shadow-raised transition-colors duration-[120ms] hover:bg-surface-2"
      >
        {target ? (
          <>
            <Avatar src={target.has_avatar ? `/api/accounts/${target.id}/avatar` : undefined} email={target.email} size={20} />
            <span className="truncate text-xs font-medium text-ink">{target.email}</span>
            <TierBadge tier={effectiveTier(target)} />
          </>
        ) : (
          <span className="text-xs text-ink-3">选择账号</span>
        )}
        <ChevronDown size={12} className="shrink-0 text-ink-3" />
      </button>
      <Popover open={open} onClose={() => setOpen(false)} anchor={btnRef} placement="bottom-start" className="max-h-80 overflow-y-auto">
        <Menu onClose={() => setOpen(false)} items={items.length ? items : [{ label: "暂无可用账号", disabled: true, onSelect: () => {} }]} />
      </Popover>
    </>
  );
}

function StudioHeader({
  accounts,
  sessions,
  target,
  onPick,
}: {
  accounts: readonly Account[];
  sessions: readonly ColabSessionView[];
  target: Account | null;
  onPick: (id: number) => void;
}) {
  const headerRef = useRef<HTMLElement>(null);
  const theme = useThemePref();
  const isDark = theme === "dark" || (theme === "system" && window.matchMedia("(prefers-color-scheme: dark)").matches);

  useEffect(() => {
    bindTitlebar(headerRef.current);
  }, []);

  const showMainWindow = () => {
    if (!post("main:show")) void api.showMain();
  };

  return (
    <header
      ref={headerRef}
      className={cx("flex h-12 shrink-0 items-center justify-between gap-2 px-3 select-none", isNativeMac && "pl-[84px]")}
    >
      <div className="flex min-w-0 items-center gap-2.5">
        <span className="inline-flex shrink-0 items-center gap-1.5 text-sm font-semibold text-ink">
          <FileCode2 size={16} className="text-accent" />
          <span>Colab A100 工作台</span>
        </span>
        <StudioAccountSwitcher accounts={accounts} sessions={sessions} target={target} onPick={onPick} />
      </div>
      <div className="flex shrink-0 items-center gap-1.5">
        <Button size="sm" variant="secondary" icon={AppWindow} onClick={showMainWindow}>
          主控制台
        </Button>
        <IconButton
          icon={isDark ? Sun : Moon}
          size="sm"
          label={isDark ? "切换浅色外观" : "切换深色外观"}
          onClick={() => setThemePref(isDark ? "light" : "dark")}
        />
      </div>
    </header>
  );
}

function resolveStudioTarget(accounts: readonly Account[], sessions: readonly ColabSessionView[], pickedId: number): Account | null {
  if (pickedId > 0) {
    const hit = accounts.find((a) => a.id === pickedId && !a.service_disabled);
    if (hit) return hit;
  }
  const active = sessions.find(isColabSessionActive);
  if (active) {
    const hit = accounts.find((a) => a.id === active.account_id && !a.service_disabled);
    if (hit) return hit;
  }
  return pickBestColabAccount(accounts, 0, "A100");
}

/** 独立原生窗口版 Colab 多单元格 Notebook 工作台（与主控制台并排互不打断，自动防丢保存草稿）。 */
export function ColabStudioWindow() {
  const accounts = useStore(app, visibleAccounts);
  const loaded = useStore(app, (s) => s.loaded);
  const sessions = useStore(app, (s) => s.colabSessions);
  const awaitingIds = useStore(app, (s) => s.awaitingColabAuthIds);
  const [pickedId, setPickedId] = useState<number>(parseInitialAccountId);
  const [busyRun, setBusyRun] = useState(false);
  const [dragging, setDragging] = useState(false);
  const fileInputRef = useRef<HTMLInputElement>(null);
  const cellRefs = useRef<Record<string, HTMLTextAreaElement | null>>({});

  useEffect(() => {
    document.title = "Colab A100 工作台 — 谷歌账号管理";
    void loadAll();
    window.gamColabSelect = (id: number) => { if (id > 0) setPickedId(id); };
    return () => { delete window.gamColabSelect; };
  }, []);

  const target = useMemo(() => resolveStudioTarget(accounts, sessions, pickedId), [accounts, sessions, pickedId]);
  const session = useMemo(() => (target ? sessions.find((x) => x.account_id === target.id) ?? null : null), [sessions, target]);
  const { cfg, setCfg, cells, setCells, importIpynbFile, payload, moveCell, insertCellAt, autoSavedAt } = useNotebookEditor(true, target, session);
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
    <div className="flex h-full flex-col bg-tray">
      <StudioHeader accounts={accounts} sessions={sessions} target={target} onPick={setPickedId} />
      <input ref={fileInputRef} type="file" accept=".ipynb,.json" className="hidden" onChange={(e) => { const f = e.target.files?.[0]; if (f) void importIpynbFile(f); e.target.value = ""; }} />
      <main className="flex min-h-0 flex-1 flex-col px-2 pb-2">
        <div className="flex min-h-0 flex-1 flex-col rounded-[20px] bg-tray-deep p-1.5 shadow-tray">
          <div className="flex min-h-0 flex-1 flex-col overflow-hidden rounded-[14px] bg-surface shadow-raised">
            <div className="thin-scroll min-h-0 flex-1 overflow-y-auto p-4">
              {target ? (
                <NotebookSheetBody
                  target={target} session={session} cfg={cfg} cells={cells} liveById={liveById} unsafeAny={unsafeAny}
                  busyRun={busyRun} awaitingAuth={awaitingIds.includes(target.id)} dragging={dragging} cellRefs={cellRefs}
                  onPatchCfg={(p) => setCfg((cur) => ({ ...cur, ...p }))} onSetCells={setCells}
                  onRunTarget={(id, nextIdx) => void runTarget(id, nextIdx)} onInsertCellAt={(i) => insertCellAt(i, focusCell)}
                  onMoveCell={moveCell} onDragState={setDragging}
                  onDropFile={(e) => { e.preventDefault(); setDragging(false); const f = e.dataTransfer?.files?.[0]; if (f) void importIpynbFile(f); }}
                />
              ) : (
                <p className="py-12 text-center text-sm text-ink-3">{loaded ? "请先在主控制台添加至少 1 个账号" : "正在加载账号与托管会话…"}</p>
              )}
            </div>
            {target && (
              <footer className="hairline-t bg-surface-2 px-4 py-2.5">
                <NotebookFooterBar
                  unsafeAny={unsafeAny} autoSavedAt={autoSavedAt} onAddCell={() => insertCellAt(cells.length - 1, focusCell)}
                  onPickFile={() => fileInputRef.current?.click()}
                  onFillTemplate={() => setCells(COLAB_MULTI_CELL_TEMPLATE.map((c) => ({ ...c, id: makeCellId() })))}
                  onExportIpynb={() => exportNotebookCells(cfg, cells, liveById)}
                  onSave={() => void saveColabCells(target.id, payload())}
                />
              </footer>
            )}
          </div>
        </div>
      </main>
      <Toaster />
    </div>
  );
}
