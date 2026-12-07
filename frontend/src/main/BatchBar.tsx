import { AnimatePresence, motion } from "motion/react";
import { Check, Copy, Crown, Globe, Plus, RefreshCw, Share2, Tag, Trash2, X } from "lucide-react";
import { useMemo, useRef, useState } from "react";
import {
  activeCheckedIds, app, batchModifyProxy, batchModifyTags, batchRefreshSelectedPerks, batchRefreshSelectedQuota, batchRemoveAccounts,
  clearMultiSelection, copySelectedSummary, displayRows, openShareExport, runExportRtJson, selectAllDisplayed, visibleAccounts,
} from "../lib/app";
import { fade, spring } from "../lib/motion";
import { shallowEqual, useStore } from "../lib/store";
import { errText, toast } from "../lib/toast";
import type { Account } from "../lib/types";
import { Button, IconButton, Tooltip, cx } from "../ui/button";
import { RollingNumber, TagChip, tagHue } from "../ui/display";
import { TextInput } from "../ui/form";
import { ConfirmPop, Popover } from "../ui/overlay";

interface BatchTagPopoverProps {
  open: boolean;
  onClose: () => void;
  anchor: React.RefObject<HTMLButtonElement | null>;
  checkedIds: number[];
  allAccounts: readonly Account[];
  selectedAccounts: readonly Account[];
  tagColors?: Record<string, string>;
}

function BatchTagChips({
  existingTags,
  sharedTagCount,
  count,
  tagColors,
  onToggle,
}: {
  existingTags: string[];
  sharedTagCount: Map<string, number>;
  count: number;
  tagColors?: Record<string, string>;
  onToggle: (t: string) => void;
}) {
  if (!existingTags.length) return null;
  return (
    <div className="thin-scroll flex max-h-[180px] flex-wrap gap-1 overflow-y-auto pt-0.5">
      {existingTags.map((t) => {
        const n = sharedTagCount.get(t) ?? 0;
        const allHave = count > 0 && n === count;
        const someHave = n > 0 && n < count;
        return (
          <TagChip
            key={t}
            tag={allHave ? `✓ ${t}` : someHave ? `${t} (${n}/${count})` : `+ ${t}`}
            hue={tagHue(t, tagColors)}
            active={allHave}
            onClick={() => onToggle(t)}
          />
        );
      })}
    </div>
  );
}

function BatchTagPopover({ open, onClose, anchor, checkedIds, allAccounts, selectedAccounts, tagColors }: BatchTagPopoverProps) {
  const [newTag, setNewTag] = useState("");
  const [busy, setBusy] = useState(false);
  const count = checkedIds.length;

  const existingTags = useMemo(() => {
    const set = new Set<string>();
    for (const a of allAccounts) for (const t of a.tags) set.add(t);
    return [...set].sort((x, y) => x.localeCompare(y, "zh-CN"));
  }, [allAccounts]);

  const sharedTagCount = useMemo(() => {
    const m = new Map<string, number>();
    for (const a of selectedAccounts) for (const t of a.tags) m.set(t, (m.get(t) ?? 0) + 1);
    return m;
  }, [selectedAccounts]);

  const runTagOp = async (add: string[], remove: string[], clearInput = false) => {
    if (!count) return;
    setBusy(true);
    try {
      await batchModifyTags(checkedIds, add, remove);
      if (clearInput) setNewTag("");
    } catch (e) {
      toast.err(errText(e));
    } finally {
      setBusy(false);
    }
  };

  const applyAddTag = (raw: string) => {
    const t = raw.trim();
    if (t) void runTagOp([t], [], true);
  };
  const toggleExistingTag = (t: string) => {
    const remove = (sharedTagCount.get(t) ?? 0) === count;
    void runTagOp(remove ? [] : [t], remove ? [t] : []);
  };

  return (
    <Popover open={open} onClose={onClose} anchor={anchor} placement="top-start" className="w-[272px] p-2.5">
      <div className="flex flex-col gap-2">
        <p className="text-xs font-semibold text-ink-2 tnum">批量调整 {count} 个账号的标签</p>
        <div className="flex items-center gap-1.5">
          <TextInput
            value={newTag}
            maxLength={30}
            onChange={(e) => setNewTag(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && !e.nativeEvent.isComposing) {
                e.preventDefault();
                applyAddTag(newTag);
              }
            }}
            placeholder="输入新标签回车添加…"
            className="h-7 text-sm"
          />
          <Button size="xs" variant="primary" icon={Plus} busy={busy} disabled={!newTag.trim()} onClick={() => applyAddTag(newTag)}>
            加上
          </Button>
        </div>
        <BatchTagChips existingTags={existingTags} sharedTagCount={sharedTagCount} count={count} tagColors={tagColors} onToggle={toggleExistingTag} />
        <p className="text-2xs text-ink-3">点已有标签：未全有时统一加上，全都有时统一移除。</p>
      </div>
    </Popover>
  );
}

function BatchProxyPopover({
  open,
  onClose,
  anchor,
  checkedIds,
}: {
  open: boolean;
  onClose: () => void;
  anchor: React.RefObject<HTMLButtonElement | null>;
  checkedIds: number[];
}) {
  const [proxyVal, setProxyVal] = useState("");
  const [busy, setBusy] = useState(false);
  const count = checkedIds.length;

  const applyProxy = async (val: string) => {
    if (!count) return;
    setBusy(true);
    try {
      await batchModifyProxy(checkedIds, val);
      onClose();
      setProxyVal("");
    } catch (e) {
      toast.err(errText(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Popover open={open} onClose={onClose} anchor={anchor} placement="top-start" className="w-[300px] p-3">
      <div className="flex flex-col gap-2">
        <p className="text-xs font-semibold text-ink-2 tnum">为已选 {count} 个账号统一设置代理</p>
        <TextInput
          mono
          value={proxyVal}
          onChange={(e) => setProxyVal(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              void applyProxy(proxyVal);
            }
          }}
          placeholder="socks5://127.0.0.1:10808"
          className="h-7 text-xs"
        />
        <div className="flex items-center justify-between gap-2 pt-0.5">
          <Button size="xs" variant="ghost" busy={busy} onClick={() => void applyProxy("")}>
            清空（走默认代理）
          </Button>
          <Button size="xs" variant="primary" busy={busy} disabled={!proxyVal.trim()} onClick={() => void applyProxy(proxyVal)}>
            统一应用
          </Button>
        </div>
      </div>
    </Popover>
  );
}

function BatchActionButtons({
  count,
  checkedIds,
  refreshingAny,
  syncingAny,
  tagBtnRef,
  proxyBtnRef,
  delBtnRef,
  onToggleTag,
  onToggleProxy,
  onAskDelete,
}: {
  count: number;
  checkedIds: number[];
  refreshingAny: boolean;
  syncingAny: boolean;
  tagBtnRef: React.RefObject<HTMLButtonElement | null>;
  proxyBtnRef: React.RefObject<HTMLButtonElement | null>;
  delBtnRef: React.RefObject<HTMLButtonElement | null>;
  onToggleTag: () => void;
  onToggleProxy: () => void;
  onAskDelete: () => void;
}) {
  return (
    <>
      <Button ref={tagBtnRef} size="sm" variant="ghost" icon={Tag} disabled={!count} onClick={onToggleTag}>
        标签
      </Button>
      <Button ref={proxyBtnRef} size="sm" variant="ghost" icon={Globe} disabled={!count} onClick={onToggleProxy}>
        代理
      </Button>
      <Button size="sm" variant="ghost" icon={RefreshCw} busy={refreshingAny} disabled={!count} onClick={() => void batchRefreshSelectedQuota(checkedIds)}>
        刷额度
      </Button>
      <Button size="sm" variant="ghost" icon={Crown} busy={syncingAny} disabled={!count} onClick={() => void batchRefreshSelectedPerks(checkedIds)}>
        同步权益
      </Button>
      <Tooltip label="复制脱敏摘要（仅含邮箱、套餐、余量与重置时间，不含密码与令牌）">
        <Button size="sm" variant="ghost" icon={Copy} disabled={!count} onClick={() => void copySelectedSummary()}>
          复制摘要
        </Button>
      </Tooltip>
      <Button size="sm" variant="ghost" icon={Share2} disabled={!count} onClick={() => openShareExport([...checkedIds])}>
        导出分享
      </Button>
      <Button size="sm" variant="ghost" icon={Copy} disabled={!count} onClick={() => void runExportRtJson([...checkedIds])}>
        复制RTjson
      </Button>
      <Button ref={delBtnRef} size="sm" variant="danger" icon={Trash2} disabled={!count} onClick={onAskDelete}>
        移出
      </Button>
    </>
  );
}

function BatchSelectAllButton({ count, total, allSelected }: { count: number; total: number; allSelected: boolean }) {
  return (
    <button
      type="button"
      onClick={selectAllDisplayed}
      className="inline-flex h-7 shrink-0 items-center gap-1.5 rounded-[8px] bg-accent-soft px-2.5 text-xs font-semibold text-accent transition-colors duration-[120ms] hover:brightness-95"
      title={allSelected ? "取消全选当前列表" : `全选当前列表 (${total})`}
    >
      <span className={cx("grid size-3.5 place-items-center rounded-[4px]", allSelected ? "bg-accent text-white" : "bg-surface shadow-[inset_0_0_0_1px_var(--accent)]")}>
        {allSelected && <Check size={10} strokeWidth={3} />}
      </span>
      <span className="tnum flex items-center gap-0.5">
        已选 <RollingNumber value={count} />
      </span>
    </button>
  );
}

export function BatchBar() {
  const checkedIds = useStore(app, activeCheckedIds, shallowEqual);
  const rows = useStore(app, displayRows);
  const allAccounts = useStore(app, visibleAccounts);
  const tagColors = useStore(app, (s) => s.settings?.tag_colors);
  const refreshingAny = useStore(app, (s) => s.checkedIds.some((id) => s.refreshingIds.includes(id)));
  const syncingAny = useStore(app, (s) => s.checkedIds.some((id) => s.syncingPerksIds.includes(id)));

  const [tagOpen, setTagOpen] = useState(false);
  const [proxyOpen, setProxyOpen] = useState(false);
  const [confirmDel, setConfirmDel] = useState(false);
  const tagBtnRef = useRef<HTMLButtonElement>(null);
  const proxyBtnRef = useRef<HTMLButtonElement>(null);
  const delBtnRef = useRef<HTMLButtonElement>(null);

  const count = checkedIds.length;
  const open = count > 0;
  const allSelected = rows.length > 0 && rows.every((r) => checkedIds.includes(r.a.id));
  const selectedAccounts = useMemo(() => {
    const set = new Set(checkedIds);
    return allAccounts.filter((a) => set.has(a.id));
  }, [allAccounts, checkedIds]);

  return (
    <>
      <AnimatePresence>
        {open && (
          <motion.div
            initial={{ opacity: 0, y: 18, scale: 0.96 }}
            animate={{ opacity: 1, y: 0, scale: 1, transition: spring.pop }}
            exit={{ opacity: 0, y: 14, scale: 0.97, transition: fade.out }}
            className="pointer-events-auto absolute bottom-3 left-1/2 z-20 flex max-w-[calc(100%-24px)] -translate-x-1/2 items-center gap-1.5 overflow-x-auto rounded-[14px] bg-[color-mix(in_srgb,var(--surface)_92%,transparent)] px-2.5 py-1.5 shadow-pop backdrop-blur-md no-scrollbar"
          >
            <BatchSelectAllButton count={count} total={rows.length} allSelected={allSelected} />
            <div className="mx-0.5 h-4 w-px shrink-0 bg-line-strong" />
            <BatchActionButtons count={count} checkedIds={checkedIds} refreshingAny={refreshingAny} syncingAny={syncingAny} tagBtnRef={tagBtnRef} proxyBtnRef={proxyBtnRef} delBtnRef={delBtnRef} onToggleTag={() => setTagOpen((v) => !v)} onToggleProxy={() => setProxyOpen((v) => !v)} onAskDelete={() => setConfirmDel(true)} />
            <div className="mx-0.5 h-4 w-px shrink-0 bg-line-strong" />
            <Tooltip label="清空已勾选" kbd="Esc">
              <IconButton icon={X} label="清空已勾选" size="sm" tip={false} onClick={clearMultiSelection} />
            </Tooltip>
          </motion.div>
        )}
      </AnimatePresence>
      <BatchTagPopover open={tagOpen} onClose={() => setTagOpen(false)} anchor={tagBtnRef} checkedIds={checkedIds} allAccounts={allAccounts} selectedAccounts={selectedAccounts} tagColors={tagColors} />
      <BatchProxyPopover open={proxyOpen} onClose={() => setProxyOpen(false)} anchor={proxyBtnRef} checkedIds={checkedIds} />
      <ConfirmPop open={confirmDel} onClose={() => setConfirmDel(false)} anchor={delBtnRef} placement="top-end" title={`确定移出选中的 ${count} 个账号？`} message="只会从本程序列表移除记录，不会删除本地独立浏览器目录。" confirmLabel={`移出 ${count} 个`} danger onConfirm={() => batchRemoveAccounts(checkedIds)} />
    </>
  );
}
