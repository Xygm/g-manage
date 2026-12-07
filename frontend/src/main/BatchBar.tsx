import { AnimatePresence, motion } from "motion/react";
import { Check, Copy, Crown, Globe, Plus, RefreshCw, Share2, Tag, Trash2, X } from "lucide-react";
import { useMemo, useRef, useState } from "react";
import {
  activeCheckedIds, app, batchModifyProxy, batchModifyTags, batchRefreshSelectedPerks, batchRefreshSelectedQuota, batchRemoveAccounts,
  clearMultiSelection, displayRows, openShareExport, runExportRtJson, selectAllDisplayed, visibleAccounts,
} from "../lib/app";
import { fade, spring } from "../lib/motion";
import { shallowEqual, useStore } from "../lib/store";
import { errText, toast } from "../lib/toast";
import { Button, IconButton, Tooltip, cx } from "../ui/button";
import { RollingNumber, TagChip, tagHue } from "../ui/display";
import { TextInput } from "../ui/form";
import { ConfirmPop, Popover } from "../ui/overlay";

export function BatchBar() {
  const checkedIds = useStore(app, activeCheckedIds, shallowEqual);
  const rows = useStore(app, displayRows);
  const allAccounts = useStore(app, visibleAccounts);
  const tagColors = useStore(app, (s) => s.settings?.tag_colors);
  const refreshingAny = useStore(app, (s) => s.checkedIds.some((id) => s.refreshingIds.includes(id)));
  const syncingAny = useStore(app, (s) => s.checkedIds.some((id) => s.syncingPerksIds.includes(id)));

  const [tagOpen, setTagOpen] = useState(false);
  const [newTag, setNewTag] = useState("");
  const [tagBusy, setTagBusy] = useState(false);

  const [proxyOpen, setProxyOpen] = useState(false);
  const [proxyVal, setProxyVal] = useState("");
  const [proxyBusy, setProxyBusy] = useState(false);

  const [confirmDel, setConfirmDel] = useState(false);

  const tagBtnRef = useRef<HTMLButtonElement>(null);
  const proxyBtnRef = useRef<HTMLButtonElement>(null);
  const delBtnRef = useRef<HTMLButtonElement>(null);

  const count = checkedIds.length;
  const open = count > 0;
  const allDisplayedSelected = rows.length > 0 && rows.every((r) => checkedIds.includes(r.a.id));

  const selectedAccounts = useMemo(() => {
    const set = new Set(checkedIds);
    return allAccounts.filter((a) => set.has(a.id));
  }, [allAccounts, checkedIds]);

  const existingTags = useMemo(() => {
    const map = new Map<string, number>();
    for (const a of allAccounts) {
      for (const t of a.tags) {
        map.set(t, (map.get(t) ?? 0) + 1);
      }
    }
    return [...map.keys()].sort((x, y) => x.localeCompare(y, "zh-CN"));
  }, [allAccounts]);

  const sharedTagCount = useMemo(() => {
    const m = new Map<string, number>();
    for (const a of selectedAccounts) {
      for (const t of a.tags) {
        m.set(t, (m.get(t) ?? 0) + 1);
      }
    }
    return m;
  }, [selectedAccounts]);

  const applyAddTag = async (raw: string) => {
    const t = raw.trim();
    if (!t || !count) return;
    setTagBusy(true);
    try {
      await batchModifyTags(checkedIds, [t], []);
      setNewTag("");
    } catch (e) {
      toast.err(errText(e));
    } finally {
      setTagBusy(false);
    }
  };

  const toggleExistingTag = async (t: string) => {
    if (!count) return;
    const hasCount = sharedTagCount.get(t) ?? 0;
    const remove = hasCount === count;
    setTagBusy(true);
    try {
      await batchModifyTags(checkedIds, remove ? [] : [t], remove ? [t] : []);
    } catch (e) {
      toast.err(errText(e));
    } finally {
      setTagBusy(false);
    }
  };

  const applyProxy = async (val: string) => {
    if (!count) return;
    setProxyBusy(true);
    try {
      await batchModifyProxy(checkedIds, val);
      setProxyOpen(false);
      setProxyVal("");
    } catch (e) {
      toast.err(errText(e));
    } finally {
      setProxyBusy(false);
    }
  };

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
            <button
              type="button"
              onClick={selectAllDisplayed}
              className="inline-flex h-7 shrink-0 items-center gap-1.5 rounded-[8px] bg-accent-soft px-2.5 text-xs font-semibold text-accent transition-colors duration-[120ms] hover:brightness-95"
              title={allDisplayedSelected ? "取消全选当前列表" : `全选当前列表 (${rows.length})`}
            >
              <span className={cx("grid size-3.5 place-items-center rounded-[4px]", allDisplayedSelected ? "bg-accent text-white" : "bg-surface shadow-[inset_0_0_0_1px_var(--accent)]")}>
                {allDisplayedSelected && <Check size={10} strokeWidth={3} />}
              </span>
              <span className="tnum flex items-center gap-0.5">
                已选 <RollingNumber value={count} />
              </span>
            </button>

            <div className="mx-0.5 h-4 w-px shrink-0 bg-line-strong" />

            <Button
              ref={tagBtnRef}
              size="sm"
              variant="ghost"
              icon={Tag}
              disabled={!count}
              onClick={() => setTagOpen((v) => !v)}
            >
              标签
            </Button>

            <Button
              ref={proxyBtnRef}
              size="sm"
              variant="ghost"
              icon={Globe}
              disabled={!count}
              onClick={() => setProxyOpen((v) => !v)}
            >
              代理
            </Button>

            <Button
              size="sm"
              variant="ghost"
              icon={RefreshCw}
              busy={refreshingAny}
              disabled={!count}
              onClick={() => void batchRefreshSelectedQuota(checkedIds)}
            >
              刷额度
            </Button>

            <Button
              size="sm"
              variant="ghost"
              icon={Crown}
              busy={syncingAny}
              disabled={!count}
              onClick={() => void batchRefreshSelectedPerks(checkedIds)}
            >
              同步权益
            </Button>

            <Button
              size="sm"
              variant="ghost"
              icon={Share2}
              disabled={!count}
              onClick={() => openShareExport([...checkedIds])}
            >
              导出分享
            </Button>

            <Button
              size="sm"
              variant="ghost"
              icon={Copy}
              disabled={!count}
              onClick={() => void runExportRtJson([...checkedIds])}
            >
              复制RTjson
            </Button>

            <Button
              ref={delBtnRef}
              size="sm"
              variant="danger"
              icon={Trash2}
              disabled={!count}
              onClick={() => setConfirmDel(true)}
            >
              移出
            </Button>

            <div className="mx-0.5 h-4 w-px shrink-0 bg-line-strong" />

            <Tooltip label="清空已勾选" kbd="Esc">
              <IconButton icon={X} label="清空已勾选" size="sm" tip={false} onClick={clearMultiSelection} />
            </Tooltip>
          </motion.div>
        )}
      </AnimatePresence>

      {/* 批量标签弹层 */}
      <Popover open={tagOpen} onClose={() => setTagOpen(false)} anchor={tagBtnRef} placement="top-start" className="w-[272px] p-2.5">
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
                  void applyAddTag(newTag);
                }
              }}
              placeholder="输入新标签回车添加…"
              className="h-7 text-sm"
            />
            <Button size="xs" variant="primary" icon={Plus} busy={tagBusy} disabled={!newTag.trim()} onClick={() => void applyAddTag(newTag)}>
              加上
            </Button>
          </div>
          {existingTags.length > 0 && (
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
                    onClick={() => void toggleExistingTag(t)}
                  />
                );
              })}
            </div>
          )}
          <p className="text-2xs text-ink-3">点已有标签：未全有时统一加上，全都有时统一移除。</p>
        </div>
      </Popover>

      {/* 批量代理弹层 */}
      <Popover open={proxyOpen} onClose={() => setProxyOpen(false)} anchor={proxyBtnRef} placement="top-start" className="w-[300px] p-3">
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
            <Button size="xs" variant="ghost" busy={proxyBusy} onClick={() => void applyProxy("")}>
              清空（走默认代理）
            </Button>
            <Button size="xs" variant="primary" busy={proxyBusy} disabled={!proxyVal.trim()} onClick={() => void applyProxy(proxyVal)}>
              统一应用
            </Button>
          </div>
        </div>
      </Popover>

      {/* 批量移出原地确认 */}
      <ConfirmPop
        open={confirmDel}
        onClose={() => setConfirmDel(false)}
        anchor={delBtnRef}
        placement="top-end"
        title={`确定移出选中的 ${count} 个账号？`}
        message="只会从本程序列表移除记录，不会删除本地独立浏览器目录。"
        confirmLabel={`移出 ${count} 个`}
        danger
        onConfirm={async () => {
          await batchRemoveAccounts(checkedIds);
        }}
      />
    </>
  );
}
