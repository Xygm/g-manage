import { motion } from "motion/react";
import {
  AlertTriangle, Bookmark, ChevronDown, ExternalLink, FileCode2, Filter, KeyRound, Pencil, Plus, RefreshCw,
  ShieldCheck, Trash2,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState, type RefObject } from "react";
import {
  app, authorizeColabAccount, createColabBookmark, deleteColabBookmark, exportColabNotebook, isColabSessionActive,
  openAccountColab, openColabWorkspace, pickPreferredColabAccount, refreshColabOne, setColabPopoverOpen,
  updateColabBookmark, visibleAccounts,
} from "../lib/app";
import { modLabel } from "../lib/bridge";
import {
  COLAB_GPU_OPTIONS, COLAB_GPU_RATES, detectUnsafeColabSnippet, formatColabRuntimeEst, hasColabGPU,
  pickBestColabAccount, summarizeColabPool,
} from "../lib/colab";
import { effectiveRegion, effectiveTier, fmtCompactNum } from "../lib/format";
import { PRESS_SCALE, spring } from "../lib/motion";
import { useStore } from "../lib/store";
import type { Account, ColabBookmark, ColabGpuType, ColabSessionView } from "../lib/types";
import { Button, IconButton, Tooltip, cx } from "../ui/button";
import { Avatar, TierBadge } from "../ui/display";
import { Collapse, Segmented, Switch } from "../ui/form";
import { ConfirmPop, Menu, Popover, type MenuItem } from "../ui/overlay";
import { ColabSessionPanel } from "./ColabSessionPanel";

const MAX_BOOKMARK_NAME = 48;
const MAX_NOTEBOOK_NAME = 64;
const MAX_CKPT_DIR = 64;

function asGpuType(raw: string): ColabGpuType {
  const up = raw.trim().toUpperCase();
  return (COLAB_GPU_OPTIONS as readonly string[]).includes(up) ? (up as ColabGpuType) : "A100";
}

function ColabSummaryBanner({
  a100Count,
  a100TotalCU,
  a100TotalHours,
  activeRuntimes,
  onFilterA100,
}: {
  a100Count: number;
  a100TotalCU: number;
  a100TotalHours: number | null;
  activeRuntimes: number;
  onFilterA100: () => void;
}) {
  const est = a100TotalHours !== null ? formatColabRuntimeEst(a100TotalCU, "A100") : "";
  return (
    <div className="rounded-[10px] bg-surface-2 px-3 py-2.5 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-1.5">
          <span className={cx("size-1.5 rounded-full", a100Count > 0 ? "bg-ok-dot" : "bg-ink-3")} />
          <span className="text-xs font-medium text-ink-2">
            {a100Count > 0 ? `${a100Count} 个账号可开 A100` : "暂未同步出 A100 账号"}
          </span>
        </div>
        {a100Count > 0 && (
          <Button size="xs" variant="ghost" icon={Filter} onClick={onFilterA100}>
            只看 A100 号
          </Button>
        )}
      </div>
      <div className="mt-1.5 flex flex-wrap items-baseline gap-x-2 gap-y-0.5">
        <span className="text-lg font-semibold leading-6 tnum text-ink">
          {fmtCompactNum(Math.round(a100TotalCU))}
          <span className="ml-1 text-xs font-normal text-ink-3">CU</span>
        </span>
        {est && (
          <span className="text-xs font-medium tnum text-accent">
            A100 {est}
          </span>
        )}
        <span className="text-2xs tnum text-ink-3">按 {COLAB_GPU_RATES.A100} CU/h 估算</span>
      </div>
      <div className="mt-1.5 flex items-center gap-1.5 text-2xs text-ink-3">
        <ShieldCheck size={12} strokeWidth={2.1} className="shrink-0 text-ok" />
        <span className="truncate">
          官方协议托管：单号自动开卡续跑，不做跨号换号与假点击穿透
          {activeRuntimes > 0 ? ` · ${activeRuntimes} 实例运行中` : ""}
        </span>
      </div>
    </div>
  );
}

function ColabAccountPicker({
  accounts,
  target,
  onPick,
}: {
  accounts: readonly Account[];
  target: Account | null;
  onPick: (id: number) => void;
}) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLButtonElement>(null);
  const candidates = useMemo(() => {
    const active = accounts.filter((a) => !a.service_disabled);
    return [...active].sort((x, y) => {
      const gx = Number(hasColabGPU(x, "A100"));
      const gy = Number(hasColabGPU(y, "A100"));
      if (gx !== gy) return gy - gx;
      return (y.perks?.colab_cu ?? -1) - (x.perks?.colab_cu ?? -1) || x.id - y.id;
    });
  }, [accounts]);

  const items: MenuItem[] = candidates.slice(0, 30).map((a) => {
    const cu = a.perks?.colab_cu;
    const est = cu && cu > 0 && hasColabGPU(a, "A100") ? ` · A100 ${formatColabRuntimeEst(cu, "A100")}` : "";
    const hint = cu !== undefined ? `${Math.round(cu)} CU${est}` : hasColabGPU(a, "A100") ? "A100" : undefined;
    return {
      label: a.email,
      hint,
      checked: target?.id === a.id,
      onSelect: () => onPick(a.id),
    };
  });

  return (
    <>
      <button
        ref={ref}
        type="button"
        onClick={() => setOpen((v) => !v)}
        className="flex min-w-0 flex-1 items-center gap-2 rounded-[8px] bg-surface px-2 py-1.5 text-left shadow-[inset_0_0_0_0.5px_var(--line-strong)] transition-colors duration-[120ms] hover:bg-fill/70"
      >
        {target ? (
          <>
            <Avatar src={target.has_avatar ? `/api/accounts/${target.id}/avatar` : undefined} email={target.email} size={24} />
            <div className="min-w-0 flex-1">
              <div className="flex items-center gap-1">
                <span className="truncate text-xs font-medium text-ink">{target.email}</span>
                <TierBadge tier={effectiveTier(target)} />
              </div>
              <p className="truncate text-2xs tnum text-ink-3">
                {target.perks?.colab_cu !== undefined ? `${target.perks.colab_cu} CU` : "未同步 CU"}
                {hasColabGPU(target, "A100") && target.perks?.colab_cu ? ` · A100 ${formatColabRuntimeEst(target.perks.colab_cu, "A100")}` : ""}
                {effectiveRegion(target) ? ` · ${effectiveRegion(target)}` : ""}
              </p>
            </div>
          </>
        ) : (
          <span className="flex-1 text-xs text-ink-3">选择要打开 Colab 的账号</span>
        )}
        <ChevronDown size={13} strokeWidth={2} className="shrink-0 text-ink-3" />
      </button>
      <Popover open={open} onClose={() => setOpen(false)} anchor={ref} placement="bottom-start" className="max-h-72 overflow-y-auto">
        <Menu onClose={() => setOpen(false)} items={items.length ? items : [{ label: "暂无可用账号", disabled: true, onSelect: () => {} }]} />
      </Popover>
    </>
  );
}

function ColabTargetAccountBar({
  accounts,
  target,
  refreshing,
  onPick,
  onOpenHome,
  onOpenNew,
  onRefreshCU,
  onAuthorize,
}: {
  accounts: readonly Account[];
  target: Account | null;
  refreshing: boolean;
  onPick: (id: number) => void;
  onOpenHome: () => void;
  onOpenNew: () => void;
  onRefreshCU: () => void;
  onAuthorize: () => void;
}) {
  const canRefresh = Boolean(target && (target.has_colab_auth || !target.chrome_profile));
  return (
    <div className="flex flex-col gap-1.5 rounded-[10px] bg-surface-2 p-2.5 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <div className="flex items-center justify-between gap-1.5">
        <span className="text-xs font-medium text-ink-2">当前开卡账号</span>
        {target?.has_colab_auth ? (
          <span className="rounded-full bg-ok-soft px-1.5 py-0.5 text-2xs font-medium text-ok">Colab 已授权</span>
        ) : target ? (
          <button
            type="button"
            onClick={onAuthorize}
            className="inline-flex items-center gap-1 text-2xs font-medium text-accent hover:underline"
          >
            <KeyRound size={11} strokeWidth={2.2} />
            <span>官方授权</span>
          </button>
        ) : null}
      </div>
      <div className="flex items-center gap-1.5">
        <ColabAccountPicker accounts={accounts} target={target} onPick={onPick} />
        {canRefresh && (
          <IconButton
            icon={RefreshCw}
            size="sm"
            busy={refreshing}
            label={target?.has_colab_auth ? "0.3 秒极速刷新该号 Colab 剩余 CU 与实例状态" : "极速只读刷新该号 Colab 剩余 CU（需先关闭该号独立浏览器）"}
            onClick={onRefreshCU}
          />
        )}
      </div>
      {target && (
        <div className="flex items-center gap-1.5">
          <Button size="sm" variant="secondary" icon={ExternalLink} onClick={onOpenHome} className="flex-1 justify-center">
            干净打开 Colab
          </Button>
          <Button size="sm" variant="secondary" icon={Plus} onClick={onOpenNew}>
            新建空白本
          </Button>
        </div>
      )}
    </div>
  );
}

function BookmarkEditorForm({
  initial,
  onSave,
  onCancel,
}: {
  initial?: ColabBookmark;
  onSave: (name: string, url: string, gpu: ColabGpuType, highRAM: boolean) => Promise<void>;
  onCancel: () => void;
}) {
  const [name, setName] = useState(initial?.name ?? "");
  const [url, setUrl] = useState(initial?.url ?? "");
  const [gpu, setGpu] = useState<ColabGpuType>(asGpuType(initial?.gpu ?? "A100"));
  const [highRAM, setHighRAM] = useState(initial?.high_ram ?? true);
  const [busy, setBusy] = useState(false);

  const submit = async () => {
    if (busy) return;
    setBusy(true);
    try {
      await onSave(name, url, gpu, highRAM);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex flex-col gap-1.5 rounded-[8px] bg-surface p-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <input
        value={name}
        maxLength={MAX_BOOKMARK_NAME}
        onChange={(e) => setName(e.target.value)}
        placeholder="书签名称，如：LoRA 断点续训主本"
        className="h-7 rounded-[6px] bg-fill px-2 text-xs text-ink outline-none placeholder:text-ink-3 focus:shadow-[0_0_0_1px_var(--accent)]"
      />
      <input
        value={url}
        onChange={(e) => setUrl(e.target.value)}
        placeholder="https://colab.research.google.com/drive/..."
        className="h-7 rounded-[6px] bg-fill px-2 font-mono text-2xs text-ink outline-none placeholder:text-ink-3 focus:shadow-[0_0_0_1px_var(--accent)]"
      />
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-1">
          {COLAB_GPU_OPTIONS.slice(0, 4).map((g) => (
            <button
              key={g}
              type="button"
              onClick={() => setGpu(g)}
              className={cx(
                "h-5 rounded-[5px] px-1.5 font-mono text-2xs font-medium transition-colors duration-[120ms]",
                gpu === g ? "bg-accent text-white" : "bg-fill text-ink-2 hover:bg-fill-strong",
              )}
            >
              {g}
            </button>
          ))}
        </div>
        <label className="flex items-center gap-1.5 text-2xs text-ink-2">
          <span>高内存</span>
          <Switch checked={highRAM} onChange={setHighRAM} label="高内存（High-RAM）" />
        </label>
      </div>
      <div className="flex justify-end gap-1.5 pt-0.5">
        <Button size="xs" variant="ghost" onClick={onCancel}>
          取消
        </Button>
        <Button size="xs" variant="primary" busy={busy} disabled={!name.trim() || !url.trim()} onClick={() => void submit()}>
          {initial ? "保存修改" : "保存书签"}
        </Button>
      </div>
    </div>
  );
}

function BookmarkRow({
  bookmark,
  target,
  onOpen,
  onEdit,
  onDelete,
  onConfirmHold,
}: {
  bookmark: ColabBookmark;
  target: Account | null;
  onOpen: () => void;
  onEdit: () => void;
  onDelete: () => void;
  onConfirmHold: (held: boolean) => void;
}) {
  const [confirmOpen, setConfirmOpen] = useState(false);
  const delRef = useRef<HTMLButtonElement>(null);
  const setHold = (next: boolean) => {
    setConfirmOpen(next);
    onConfirmHold(next);
  };
  return (
    <div className="group flex items-center gap-1.5 rounded-[7px] bg-surface px-2 py-1.5 shadow-[inset_0_0_0_0.5px_var(--line)] transition-colors duration-[120ms] hover:bg-fill/70">
      <button
        type="button"
        disabled={!target}
        onClick={onOpen}
        title={target ? `用 ${target.email} 干净打开 ${bookmark.url}` : "请先选择账号"}
        className="flex min-w-0 flex-1 items-center gap-1.5 text-left disabled:opacity-50"
      >
        <Bookmark size={12} strokeWidth={2} className="shrink-0 text-accent" />
        <span className="truncate text-xs font-medium text-ink">{bookmark.name}</span>
        <span className="shrink-0 rounded-[4px] bg-fill px-1 font-mono text-2xs text-ink-2">
          {bookmark.gpu}
          {bookmark.high_ram ? " · HM" : ""}
        </span>
      </button>
      <IconButton icon={Pencil} size="xs" label="编辑书签" onClick={onEdit} className="opacity-0 group-hover:opacity-100" />
      <IconButton ref={delRef} icon={Trash2} size="xs" label="删除书签" onClick={() => setHold(true)} className="opacity-0 group-hover:opacity-100" />
      <ConfirmPop
        open={confirmOpen}
        onClose={() => setHold(false)}
        anchor={delRef}
        title={`删除书签「${bookmark.name}」？`}
        confirmLabel="删除"
        danger
        onConfirm={onDelete}
      />
    </div>
  );
}

function ColabBookmarkSection({
  bookmarks,
  target,
  onOpenBookmark,
  onConfirmHold,
}: {
  bookmarks: readonly ColabBookmark[];
  target: Account | null;
  onOpenBookmark: (bm: ColabBookmark) => void;
  onConfirmHold: (held: boolean) => void;
}) {
  const [adding, setAdding] = useState(false);
  const [editingId, setEditingId] = useState<number | null>(null);

  return (
    <div className="flex flex-col gap-1.5 rounded-[10px] bg-surface-2 p-2.5 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <div className="flex items-center justify-between gap-2">
        <span className="text-xs font-medium text-ink-2">常用 Notebook 书签</span>
        {!adding && editingId === null && (
          <Button size="xs" variant="ghost" icon={Plus} onClick={() => setAdding(true)}>
            添加书签
          </Button>
        )}
      </div>
      {adding && (
        <BookmarkEditorForm
          onCancel={() => setAdding(false)}
          onSave={async (name, url, gpu, highRAM) => {
            const ok = await createColabBookmark({ name, url, gpu, high_ram: highRAM });
            if (ok) setAdding(false);
          }}
        />
      )}
      {bookmarks.length === 0 && !adding ? (
        <p className="py-1 text-2xs text-ink-3">收藏常用的 Drive / GitHub Colab 链接，切好账号后一键干净直达</p>
      ) : (
        <div className="flex max-h-36 flex-col gap-1 overflow-y-auto thin-scroll">
          {bookmarks.map((bm) =>
            editingId === bm.id ? (
              <BookmarkEditorForm
                key={bm.id}
                initial={bm}
                onCancel={() => setEditingId(null)}
                onSave={async (name, url, gpu, highRAM) => {
                  const ok = await updateColabBookmark(bm.id, { name, url, gpu, high_ram: highRAM });
                  if (ok) setEditingId(null);
                }}
              />
            ) : (
              <BookmarkRow
                key={bm.id}
                bookmark={bm}
                target={target}
                onOpen={() => onOpenBookmark(bm)}
                onEdit={() => {
                  setAdding(false);
                  setEditingId(bm.id);
                }}
                onDelete={() => void deleteColabBookmark(bm.id, bm.name)}
                onConfirmHold={onConfirmHold}
              />
            ),
          )}
        </div>
      )}
    </div>
  );
}

interface NotebookDraft {
  name: string;
  gpu: ColabGpuType;
  highRAM: boolean;
  mountDrive: boolean;
  ckptDir: string;
  customCode: string;
}

function ColabNotebookFormBody({
  draft,
  onPatch,
  unsafeHit,
  busy,
  hasTarget,
  onExport,
}: {
  draft: NotebookDraft;
  onPatch: (p: Partial<NotebookDraft>) => void;
  unsafeHit: string | null;
  busy: boolean;
  hasTarget: boolean;
  onExport: (openBrowser: boolean) => void;
}) {
  return (
    <div className="mt-2 flex flex-col gap-2">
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
          <Switch checked={draft.highRAM} onChange={(highRAM) => onPatch({ highRAM })} label="预设高内存" />
        </label>
      </div>
      <div className="grid grid-cols-2 gap-1.5">
        <input
          value={draft.name}
          maxLength={MAX_NOTEBOOK_NAME}
          onChange={(e) => onPatch({ name: e.target.value })}
          placeholder="文件名（如 lora-train）"
          className="h-7 rounded-[6px] bg-surface px-2 text-xs text-ink shadow-[inset_0_0_0_0.5px_var(--line-strong)] outline-none focus:shadow-[0_0_0_1px_var(--accent)]"
        />
        <input
          value={draft.ckptDir}
          maxLength={MAX_CKPT_DIR}
          disabled={!draft.mountDrive}
          onChange={(e) => onPatch({ ckptDir: e.target.value })}
          placeholder="Drive 断点目录"
          className="h-7 rounded-[6px] bg-surface px-2 font-mono text-2xs text-ink shadow-[inset_0_0_0_0.5px_var(--line-strong)] outline-none disabled:opacity-50 focus:shadow-[0_0_0_1px_var(--accent)]"
        />
      </div>
      <label className="flex items-center justify-between gap-2 text-2xs text-ink-2">
        <span>内置 Google Drive 挂载与原子 Checkpoint 续训助手</span>
        <Switch checked={draft.mountDrive} onChange={(mountDrive) => onPatch({ mountDrive })} label="挂载 Google Drive 续训" />
      </label>
      <textarea
        rows={2}
        value={draft.customCode}
        onChange={(e) => onPatch({ customCode: e.target.value })}
        placeholder="可选附加合规 Python / 训练命令（禁止含内网穿透或 SSH 指令）"
        className="resize-none rounded-[6px] bg-surface px-2 py-1.5 font-mono text-2xs text-ink shadow-[inset_0_0_0_0.5px_var(--line-strong)] outline-none placeholder:text-ink-3 focus:shadow-[0_0_0_1px_var(--accent)]"
      />
      {unsafeHit && (
        <div className="flex items-start gap-1.5 rounded-[7px] bg-warn-soft px-2 py-1.5 text-2xs text-warn">
          <AlertTriangle size={12} strokeWidth={2.2} className="mt-0.5 shrink-0" />
          <span>检测到高危封号关键词「{unsafeHit}」：Colab 严禁内网穿透/SSH，请移除后再生成。</span>
        </div>
      )}
      <div className="flex items-center gap-1.5">
        <Button size="sm" variant="primary" busy={busy} disabled={Boolean(unsafeHit)} onClick={() => onExport(hasTarget)} className="flex-1 justify-center">
          {hasTarget ? `生成 ${draft.gpu} .ipynb 并打开 Colab` : `生成 ${draft.gpu} 续训 .ipynb`}
        </Button>
        {hasTarget && (
          <Button size="sm" variant="secondary" busy={busy} disabled={Boolean(unsafeHit)} onClick={() => onExport(false)}>
            仅生成
          </Button>
        )}
      </div>
    </div>
  );
}

function ColabNotebookGenerator({
  target,
  onAfterExport,
}: {
  target: Account | null;
  onAfterExport: () => void;
}) {
  const [open, setOpen] = useState(false);
  const [draft, setDraft] = useState<NotebookDraft>({
    name: "a100-resume", gpu: "A100", highRAM: true, mountDrive: true, ckptDir: "colab_checkpoints", customCode: "",
  });
  const [busy, setBusy] = useState(false);
  const unsafeHit = useMemo(() => detectUnsafeColabSnippet(draft.customCode), [draft.customCode]);

  const handleExport = async (openBrowser: boolean) => {
    if (busy || unsafeHit) return;
    setBusy(true);
    try {
      const res = await exportColabNotebook({
        name: draft.name.trim(),
        gpu: draft.gpu,
        high_ram: draft.highRAM,
        mount_drive: draft.mountDrive,
        checkpoint_dir: draft.ckptDir.trim(),
        custom_code: draft.customCode,
        reveal: true,
        open_account_id: openBrowser && target ? target.id : 0,
      });
      if (res && openBrowser) onAfterExport();
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="rounded-[10px] bg-surface-2 p-2.5 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
      <button type="button" onClick={() => setOpen((v) => !v)} className="flex w-full items-center justify-between gap-2 text-left">
        <span className="inline-flex items-center gap-1.5 text-xs font-medium text-ink-2">
          <FileCode2 size={13} strokeWidth={2} className="text-accent" />
          合规断点续训 .ipynb 生成器
        </span>
        <motion.span animate={{ rotate: open ? 180 : 0 }} transition={spring.snap} className="text-ink-3">
          <ChevronDown size={13} strokeWidth={2} />
        </motion.span>
      </button>
      <Collapse open={open}>
        <ColabNotebookFormBody
          draft={draft}
          onPatch={(p) => setDraft((cur) => ({ ...cur, ...p }))}
          unsafeHit={unsafeHit}
          busy={busy}
          hasTarget={Boolean(target)}
          onExport={(openBrowser) => void handleExport(openBrowser)}
        />
      </Collapse>
    </div>
  );
}

type ColabTab = "auto" | "tools";

function ColabPopoverContent({
  accounts,
  target,
  bookmarks,
  activeSessions,
  refreshing,
  onPick,
  onConfirmHold,
  onClose,
}: {
  accounts: readonly Account[];
  target: Account | null;
  bookmarks: readonly ColabBookmark[];
  activeSessions: readonly ColabSessionView[];
  refreshing: boolean;
  onPick: (id: number) => void;
  onConfirmHold: (held: boolean) => void;
  onClose: () => void;
}) {
  const [tab, setTab] = useState<ColabTab>("auto");
  const summary = useMemo(() => summarizeColabPool(accounts), [accounts]);
  return (
    <div className="flex flex-col gap-2.5">
      <div className="flex items-center justify-between gap-2">
        <span className="text-sm font-semibold text-ink">Colab GPU 托管台</span>
        <div className="flex items-center gap-1.5">
          <Button
            size="xs"
            variant="soft"
            icon={ExternalLink}
            onClick={() => {
              onClose();
              void openColabWorkspace(target?.id);
            }}
          >
            独立窗口
          </Button>
          <span className="rounded-full bg-ok-soft px-2 py-0.5 text-2xs font-medium text-ok">官方协议防封</span>
        </div>
      </div>
      <ColabSummaryBanner
        a100Count={summary.a100Count}
        a100TotalCU={summary.a100TotalCU}
        a100TotalHours={summary.a100TotalHours}
        activeRuntimes={Math.max(summary.activeRuntimes, activeSessions.filter((s) => Boolean(s.endpoint)).length)}
        onFilterA100={() => {
          app.set({ filter: "all", scope: "colab_a100", tag: "", query: "", sort: "colab", sortDesc: true });
          onClose();
        }}
      />
      <ColabTargetAccountBar
        accounts={accounts}
        target={target}
        refreshing={refreshing}
        onPick={onPick}
        onOpenHome={() => {
          if (!target) return;
          void openAccountColab(target, {});
          onClose();
        }}
        onOpenNew={() => {
          if (!target) return;
          void openAccountColab(target, { create_new: true });
          onClose();
        }}
        onRefreshCU={() => {
          if (target) void refreshColabOne(target);
        }}
        onAuthorize={() => {
          if (target) void authorizeColabAccount(target);
        }}
      />
      <Segmented<ColabTab>
        id="colab-mode"
        size="sm"
        full
        value={tab}
        onChange={setTab}
        items={[
          { value: "auto", label: "自动开卡与续跑", count: activeSessions.length || undefined },
          { value: "tools", label: "书签与 .ipynb", count: bookmarks.length || undefined },
        ]}
      />
      {tab === "auto" ? (
        <ColabSessionPanel target={target} onConfirmHold={onConfirmHold} onOpenStudio={() => onClose()} />
      ) : (
        <div className="flex flex-col gap-2">
          <ColabBookmarkSection
            bookmarks={bookmarks}
            target={target}
            onConfirmHold={onConfirmHold}
            onOpenBookmark={(bm) => {
              if (!target) return;
              void openAccountColab(target, { bookmark_id: bm.id }, bm.name);
              onClose();
            }}
          />
          <ColabNotebookGenerator target={target} onAfterExport={onClose} />
        </div>
      )}
    </div>
  );
}

function activePillLabel(active: readonly ColabSessionView[], a100Count: number): { badge: string; tone: "ok" | "warn" | "idle" } {
  if (active.length === 0) return { badge: a100Count > 0 ? `A100×${a100Count}` : "", tone: "idle" };
  const first = active[0];
  if (first.status === "running" || first.status === "executing") {
    return { badge: active.length > 1 ? `${first.gpu}×${active.length} 运行中` : `${first.gpu} 运行中`, tone: "ok" };
  }
  return {
    badge: first.status === "reconnecting" ? `${first.gpu} 续卡中` : `${first.gpu} 蹲卡中`,
    tone: "warn",
  };
}

function resolveColabTarget(
  accounts: readonly Account[],
  activeSessions: readonly ColabSessionView[],
  pickedId: number,
  selectedId: number,
): Account | null {
  if (pickedId > 0) {
    const hit = accounts.find((a) => a.id === pickedId && !a.service_disabled);
    if (hit) return hit;
  }
  if (activeSessions.length > 0) {
    const runningAcc = accounts.find((a) => a.id === activeSessions[0].account_id && !a.service_disabled);
    if (runningAcc) return runningAcc;
  }
  return pickBestColabAccount(accounts, selectedId, "A100");
}

function splitToneClass(tone: "ok" | "warn" | "idle"): string {
  if (tone === "ok") {
    return "bg-ok-soft text-ok shadow-[inset_0_0_0_0.5px_color-mix(in_srgb,var(--ok)_34%,transparent)]";
  }
  if (tone === "warn") {
    return "bg-warn-soft text-warn shadow-[inset_0_0_0_0.5px_color-mix(in_srgb,var(--warn-dot)_40%,transparent)]";
  }
  return "bg-accent-soft text-accent shadow-[inset_0_0_0_0.5px_color-mix(in_srgb,var(--accent)_32%,transparent)]";
}

function ColabSplitTrigger({
  anchorRef,
  pill,
  open,
  className,
  onOpenWorkspace,
  onTogglePopover,
}: {
  anchorRef: RefObject<HTMLDivElement | null>;
  pill: { badge: string; tone: "ok" | "warn" | "idle" };
  open: boolean;
  className?: string;
  onOpenWorkspace: () => void;
  onTogglePopover: () => void;
}) {
  return (
    <div
      ref={anchorRef}
      className={cx(
        "inline-flex h-7 shrink-0 items-stretch rounded-[8px] transition-[background-color,box-shadow] duration-[120ms]",
        splitToneClass(pill.tone),
        open && "shadow-[0_0_0_1px_var(--accent)]",
        className,
      )}
    >
      <Tooltip label="独立窗口打开 Colab A100 多单元格工作台（自动开卡、跑代码看输出、断线续跑）" kbd={modLabel("B")}>
        <motion.button
          type="button"
          whileTap={{ scale: PRESS_SCALE }}
          transition={spring.press}
          onClick={onOpenWorkspace}
          className="inline-flex h-full items-center gap-1.5 whitespace-nowrap rounded-l-[8px] pl-2.5 pr-2 text-xs font-semibold transition-colors duration-[120ms] hover:bg-fill"
        >
          {pill.tone !== "idle" ? (
            <span className={cx("size-2 shrink-0 rounded-full breathe", pill.tone === "ok" ? "bg-ok-dot" : "bg-warn-dot")} />
          ) : (
            <FileCode2 size={13} strokeWidth={2.1} className="shrink-0" />
          )}
          <span>Colab 工作台</span>
          {pill.badge && (
            <span
              className={cx(
                "rounded-[4px] bg-surface/80 px-1 py-px font-mono text-2xs font-semibold leading-none tnum",
                pill.tone === "idle" ? "text-ok" : "text-current",
              )}
            >
              {pill.badge}
            </span>
          )}
        </motion.button>
      </Tooltip>
      <span aria-hidden className="my-1.5 w-[0.5px] shrink-0 bg-current opacity-25" />
      <Tooltip label="展开 Colab 算力概览、快捷开卡与书签">
        <button
          type="button"
          aria-label="展开 Colab 算力概览与快捷开卡弹层"
          aria-haspopup="dialog"
          aria-expanded={open}
          onClick={onTogglePopover}
          className="grid h-full w-6 shrink-0 place-items-center rounded-r-[8px] transition-colors duration-[120ms] hover:bg-fill"
        >
          <motion.span animate={{ rotate: open ? 180 : 0 }} transition={spring.snap} className="inline-grid">
            <ChevronDown size={12} strokeWidth={2.2} />
          </motion.span>
        </button>
      </Tooltip>
    </div>
  );
}

/** 顶栏「Colab 工作台」分体式直达胶囊与算力速览弹层。 */
export function ColabButton({ className }: { className?: string }) {
  const accounts = useStore(app, visibleAccounts);
  const selectedId = useStore(app, (s) => s.selectedId);
  const bookmarks = useStore(app, (s) => s.colabBookmarks);
  const sessions = useStore(app, (s) => s.colabSessions);
  const refreshingIds = useStore(app, (s) => s.refreshingColabIds);
  const [open, setOpen] = useState(false);
  const [confirmHeld, setConfirmHeld] = useState(false);
  const [pickedId, setPickedId] = useState<number>(0);
  const anchorRef = useRef<HTMLDivElement>(null);

  const a100Count = useMemo(() => summarizeColabPool(accounts).a100Count, [accounts]);
  const activeSessions = useMemo(() => sessions.filter(isColabSessionActive), [sessions]);
  const pill = useMemo(() => activePillLabel(activeSessions, a100Count), [activeSessions, a100Count]);
  const target = useMemo(
    () => resolveColabTarget(accounts, activeSessions, pickedId, selectedId),
    [accounts, activeSessions, pickedId, selectedId],
  );
  const workspaceTarget = useMemo(
    () => pickPreferredColabAccount(accounts, sessions, pickedId, selectedId),
    [accounts, sessions, pickedId, selectedId],
  );

  useEffect(() => {
    setColabPopoverOpen(open);
    if (!open) setPickedId(0);
    return () => setColabPopoverOpen(false);
  }, [open]);

  const closePopover = () => {
    setConfirmHeld(false);
    setOpen(false);
  };

  return (
    <>
      <ColabSplitTrigger
        anchorRef={anchorRef}
        pill={pill}
        open={open}
        className={className}
        onOpenWorkspace={() => {
          closePopover();
          void openColabWorkspace(workspaceTarget?.id);
        }}
        onTogglePopover={() => setOpen((v) => !v)}
      />
      <Popover
        open={open}
        onClose={() => { if (!confirmHeld) closePopover(); }}
        anchor={anchorRef}
        placement="bottom-start"
        className="w-[416px] max-w-[calc(100vw-24px)] max-h-[calc(100vh-72px)] overflow-y-auto thin-scroll p-3"
      >
        <ColabPopoverContent
          accounts={accounts}
          target={target}
          bookmarks={bookmarks}
          activeSessions={activeSessions}
          refreshing={target ? refreshingIds.includes(target.id) : false}
          onPick={setPickedId}
          onConfirmHold={setConfirmHeld}
          onClose={closePopover}
        />
      </Popover>
    </>
  );
}
