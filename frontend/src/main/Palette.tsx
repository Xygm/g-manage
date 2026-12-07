import { AnimatePresence, LayoutGroup, motion } from "motion/react";
import {
  AlertTriangle, AppWindow, Copy, CopyPlus, Cpu, Crown, Download, ExternalLink, FileCode2, FileUp, GitBranch, Keyboard, KeyRound, ListChecks,
  ListPlus, Lock, Monitor, Moon, Plus, RefreshCw, Search, Settings2, Share2, SkipForward, Sparkles, Sun, Terminal, Users,
  type LucideIcon,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import {
  accountById, app, canIdeSandbox, canSwitch, canWslSandbox, cleanIdleSandboxCache, CLIENTS, copyPassword, copyTotp,
  createSandboxSlot, familyTopology, launchSandboxSlot, lockVault, openAccountColab, openColabWorkspace, openShareExport, openTarget,
  openWslSandbox, refreshAll, refreshColabOne, refreshPerksAll, refreshPerksOne, resetListViewAuto, runExportRtJson, select, selectAllDisplayed,
  switchNext, switchSandboxSlotAccount, toggleFamilyTree, visibleAccounts,
} from "../lib/app";
import { isColabA100Ready } from "../lib/colab";
import { fuzzyScore } from "../lib/format";
import {
  accountNeedsAuth, hasFamilyAttention, hasOpenFamilySeats, hasUrgentBilling, healthLabel, healthOf, isExternalFamilyMember,
  tierGroupOf, type FamilyTopology,
} from "../lib/health";
import { modLabel } from "../lib/bridge";
import { useStore } from "../lib/store";
import { fade, spring } from "../lib/motion";
import { setThemePref } from "../lib/theme";
import type { Account, ClientStatus, SandboxSlot } from "../lib/types";
import { Kbd, cx } from "../ui/button";
import { Avatar } from "../ui/display";
import { useFocusTrap } from "../ui/overlay";

interface Cmd {
  id: string;
  icon: LucideIcon;
  label: string;
  keywords?: string;
  kbd?: string;
  run: () => void;
}

type Item = { kind: "acc"; a: Account; score: number } | { kind: "cmd"; c: Cmd; score: number };

function buildBaseCommands(accounts: readonly Account[]): Cmd[] {
  const cmds: Cmd[] = [
    { id: "add", icon: Plus, label: "添加账号", keywords: "新建 add", kbd: modLabel("N"), run: () => app.set({ sheet: { kind: "add" } }) },
    { id: "share-export", icon: Share2, label: "导出已勾选账号的跨机分享包", keywords: "share export 分享 导出 迁移 跨机 打包 gam", run: () => openShareExport() },
    { id: "rt-export", icon: Copy, label: "复制RTjson（已勾选账号）", keywords: "rt json copy export 复制 导出 卡密 token 密码 2fa", run: () => void runExportRtJson() },
    { id: "share-import", icon: FileUp, label: "导入跨机分享包", keywords: "share import 分享 导入 迁移 跨机 解密 gam json", run: () => app.set({ sheet: { kind: "share_import" } }) },
    { id: "import", icon: Download, label: "从 Chrome 导入", keywords: "import 导入", run: () => app.set({ sheet: { kind: "import" } }) },
    { id: "bulk", icon: ListPlus, label: "批量导入账号", keywords: "import bulk 批量 导入 粘贴 refresh token", run: () => app.set({ sheet: { kind: "bulk" } }) },
    { id: "backup", icon: Settings2, label: "本机全量备份与恢复", keywords: "backup restore export 备份 导出 恢复", run: () => app.set({ sheet: { kind: "settings" } }) },
    { id: "refresh", icon: RefreshCw, label: "刷新所有额度", keywords: "quota 额度 刷新", kbd: modLabel("⇧R"), run: refreshAll },
    { id: "select-all", icon: ListChecks, label: "全选 / 取消全选当前列表", keywords: "batch select all 全选 批量 勾选", kbd: modLabel("A"), run: selectAllDisplayed },
    ...(canIdeSandbox() ? [{ id: "clean-sb-cache", icon: Sparkles, label: "清理闲置 IDE 沙盒运行缓存", keywords: "sandbox cache clean 沙盒 缓存 清理 释放空间", run: () => void cleanIdleSandboxCache() }] : []),
    { id: "colab-studio", icon: FileCode2, label: "打开 Colab A100 多单元格独立工作台", keywords: "colab a100 gpu notebook 工作台 多单元格 ipynb 独立窗口", kbd: modLabel("B"), run: () => void openColabWorkspace() },
    { id: "shortcuts", icon: Keyboard, label: "查看快捷键全览", keywords: "shortcuts keys help 快捷键 帮助 键位 ?", kbd: "?", run: () => app.set({ sheet: { kind: "shortcuts" } }) },
    { id: "settings", icon: Settings2, label: "打开设置", keywords: "settings 设置 代理", kbd: modLabel(","), run: () => app.set({ sheet: { kind: "settings" } }) },
  ];
  if (accounts.some((x) => !x.chrome_profile)) {
    cmds.push({ id: "sync-perks-all", icon: Crown, label: "同步所有独立浏览器号的权益与家庭组归属", keywords: "perks flow colab family 会员 家庭组 归属 主号 积分 同步 刷新", run: refreshPerksAll });
  }
  return cmds;
}

function buildSelectedAccountCommands(sel: Account, sandboxes: readonly SandboxSlot[]): Cmd[] {
  const cmds: Cmd[] = [
    {
      id: "share-export-one",
      icon: Share2,
      label: `导出 ${sel.email} 的跨机分享包`,
      keywords: "share export 分享 导出 迁移 打包",
      run: () => openShareExport([sel.id]),
    },
    {
      id: "rt-export-one",
      icon: Copy,
      label: `复制 ${sel.email} 的 RTjson`,
      keywords: "rt json copy export 复制 导出 卡密 token",
      run: () => void runExportRtJson([sel.id]),
    },
  ];
  if (sel.has_token && !accountNeedsAuth(sel)) {
    if (canIdeSandbox()) {
      for (const slot of sandboxes) {
        const same = slot.account_id === sel.id;
        cmds.push({
          id: `sandbox-slot-${slot.id}-${sel.id}`,
          icon: AppWindow,
          label: same ? `打开「${slot.name}」（${sel.email}）` : `将「${slot.name}」切号为 ${sel.email}（共享对话）`,
          keywords: `sandbox slot switch 沙盒 切号 共享 对话 ${slot.name}`,
          run: () => (same ? void launchSandboxSlot(slot.id) : void switchSandboxSlotAccount(slot.id, { accountId: sel.id })),
        });
      }
      cmds.push(
        {
          id: "sandbox-ide-clone-one",
          icon: CopyPlus,
          label: `复制主端会话并新建沙盒（${sel.email}）`,
          keywords: "sandbox ide clone relay 复制 克隆 主端 对话 沙盒 接力 无缝",
          run: () => void createSandboxSlot(sel.id, true),
        },
        {
          id: "sandbox-ide-one",
          icon: AppWindow,
          label: `新建空白沙盒并打开（${sel.email}）`,
          keywords: "sandbox ide 沙盒 多开 窗口 空白",
          run: () => void createSandboxSlot(sel.id, false),
        },
      );
    }
    if (canWslSandbox()) {
      cmds.push({
        id: "sandbox-wsl-one",
        icon: Terminal,
        label: `沙盒多开 ${sel.email} 的 WSL CLI 终端`,
        keywords: "sandbox wsl agy cli 沙盒 多开 终端",
        run: () => openWslSandbox(sel),
      });
    }
  }
  if (!sel.chrome_profile) {
    cmds.push(
      { id: "sync-perks-one", icon: RefreshCw, label: `同步 ${sel.email} 的权益与家庭组归属`, keywords: "perks flow colab family 家庭组 主号 同步 刷新 积分", run: () => refreshPerksOne(sel) },
      { id: "refresh-colab-one", icon: Cpu, label: `极速刷新 ${sel.email} 的 Colab 计算单元`, keywords: "colab cu a100 gpu 算力 刷新 余额", run: () => void refreshColabOne(sel) },
    );
  }
  cmds.push(
    { id: "open-sub", icon: ExternalLink, label: `打开 ${sel.email} 的订阅管理`, keywords: "subscription google one 订阅 退订 自动续费", run: () => openTarget(sel, "subscriptions") },
    { id: "open-flow", icon: ExternalLink, label: `打开 ${sel.email} 的 Flow`, keywords: "flow veo 视频 积分", run: () => openTarget(sel, "flow") },
    { id: "open-colab-studio-one", icon: FileCode2, label: `在独立窗口打开 ${sel.email} 的 Colab 工作台`, keywords: "colab a100 gpu notebook 工作台 多单元格 ipynb 独立窗口", kbd: modLabel("B"), run: () => void openColabWorkspace(sel.id) },
    { id: "open-colab", icon: Cpu, label: `干净打开 ${sel.email} 的 Colab`, keywords: "colab a100 gpu cu 计算单元 算力", run: () => void openAccountColab(sel, {}) },
    { id: "open-benefits", icon: ExternalLink, label: `打开 ${sel.email} 的 API 赠金领取页`, keywords: "benefits api 赠金 10 40 100 cloud", run: () => openTarget(sel, "benefits") },
  );
  return cmds;
}

function buildFilterAndClientCommands(
  accounts: readonly Account[],
  clients: readonly ClientStatus[],
  familyTree: boolean,
  isCustomCols: boolean,
  topo: FamilyTopology,
  unlocked: boolean,
): Cmd[] {
  const cmds: Cmd[] = [];
  if (accounts.some((x) => hasUrgentBilling(x))) {
    cmds.push({ id: "f-bill", icon: AlertTriangle, label: "只看待退订 / 即将扣费的号", keywords: "筛选 待退订 扣费 自动续费 防反撸 billing", run: () => app.set({ filter: "all", scope: "billing", tag: "", query: "" }) });
  }
  if (accounts.some((x) => hasOpenFamilySeats(x))) {
    cmds.push({ id: "f-fam-open", icon: Users, label: "只看有空家庭车位的车头号", keywords: "筛选 家庭组 拼车 空位 车位 family seat", run: () => app.set({ filter: "all", scope: "family_open", tag: "", query: "" }) });
  }
  if (accounts.some((x) => hasFamilyAttention(x))) {
    cmds.push({ id: "f-fam-due", icon: Users, label: "只看车位到期 / 漏开家庭共享的号", keywords: "筛选 家庭组 拼车 到期 共享 family", run: () => app.set({ filter: "all", scope: "family_due", tag: "", query: "" }) });
  }
  if (accounts.some((x) => isExternalFamilyMember(x, topo))) {
    cmds.push({ id: "f-fam-ext", icon: Users, label: "只看外部家庭组的号（主号不在本库）", keywords: "筛选 外部 家庭组 外组 非本库 external family", run: () => app.set({ filter: "all", scope: "family_external", tag: "", query: "" }) });
  }
  if (accounts.some((x) => isColabA100Ready(x))) {
    cmds.push({
      id: "f-colab-a100",
      icon: Cpu,
      label: "只看可开 Colab A100 的号（按 CU 排序）",
      keywords: "筛选 colab a100 gpu cu 算力",
      run: () => app.set({ filter: "all", scope: "colab_a100", tag: "", query: "", sort: "colab", sortDesc: true }),
    });
  }
  cmds.push({
    id: "toggle-fam-tree",
    icon: GitBranch,
    label: familyTree ? "关闭家庭组一拖五树状视图" : "开启家庭组一拖五树状折叠视图",
    keywords: "家庭组 一拖五 树状 折叠 车头 子号 family tree",
    run: toggleFamilyTree,
  });
  for (const [g, name] of [["ultra", "Ultra"], ["pro", "Pro"], ["free", "Free"]] as const) {
    if (accounts.some((x) => tierGroupOf(x) === g)) {
      cmds.push({ id: `f-${g}`, icon: Crown, label: `只看 ${name} 号`, keywords: `筛选 档位 会员 ${g} ${name}`, run: () => app.set({ filter: "all", scope: g, tag: "", query: "" }) });
    }
  }
  cmds.push(
    { id: "f-dis", icon: AlertTriangle, label: "只看服务停用的号", keywords: "筛选 停用 封号 申诉 disabled", run: () => app.set({ filter: "disabled", scope: "all", tag: "", query: "" }) },
    { id: "f-pw", icon: KeyRound, label: "只看待改密的号", keywords: "筛选 改密 due", run: () => app.set({ filter: "password", scope: "all", tag: "", query: "" }) },
    { id: "f-auth", icon: KeyRound, label: "只看授权异常的号", keywords: "筛选 授权 过期", run: () => app.set({ filter: "auth", scope: "all", tag: "", query: "" }) },
    { id: "t-sys", icon: Monitor, label: "外观：跟随系统", keywords: "主题 theme 外观", run: () => setThemePref("system") },
    { id: "t-light", icon: Sun, label: "外观：浅色", keywords: "主题 theme 外观 light", run: () => setThemePref("light") },
    { id: "t-dark", icon: Moon, label: "外观：深色", keywords: "主题 theme 外观 dark 暗", run: () => setThemePref("dark") },
  );
  if (isCustomCols) {
    cmds.push({ id: "reset-cols", icon: Sparkles, label: "列表显示列：恢复智能自动", keywords: "columns 列 表头 自动 默认", run: resetListViewAuto });
  }
  if (unlocked) cmds.push({ id: "lock", icon: Lock, label: "锁上凭据查看", keywords: "lock 锁 密码 2fa", run: lockVault });
  if (canSwitch()) {
    for (const c of clients.filter((x) => x.installed)) {
      cmds.push({ id: `next-${c.target}`, icon: SkipForward, label: `${CLIENTS[c.target].short} 切下个号`, keywords: `切号 next ${c.target}`, run: () => switchNext(c.target) });
    }
  }
  return cmds;
}

function PaletteRow({
  it,
  idx,
  active,
  showSectionHeader,
  onHover,
  onSelect,
}: {
  it: Item;
  idx: number;
  active: boolean;
  showSectionHeader: boolean;
  onHover: () => void;
  onSelect: (meta: boolean) => void;
}) {
  return (
    <div>
      {showSectionHeader && (
        <p className="px-2.5 pb-1 pt-2 text-2xs font-semibold tracking-[0.04em] text-ink-3">
          {it.kind === "acc" ? "账号" : "命令"}
        </p>
      )}
      <button
        type="button"
        data-idx={idx}
        tabIndex={-1}
        onMouseMove={onHover}
        onClick={(e) => onSelect(e.metaKey || e.ctrlKey)}
        className={cx("relative flex h-10 w-full items-center gap-3 rounded-[10px] px-2.5 text-left", active ? "text-ink" : "text-ink-2")}
      >
        {active && <motion.span layoutId="palette-active" transition={spring.snap} className="absolute inset-0 rounded-[10px] bg-fill" />}
        {it.kind === "acc" ? (
          <>
            <Avatar src={it.a.has_avatar ? `/api/accounts/${it.a.id}/avatar` : undefined} email={it.a.email} size={22} className="relative" />
            <span className="relative min-w-0 flex-1 truncate text-base">{it.a.email}</span>
            <span className={cx("relative shrink-0 text-xs", healthOf(it.a) === "due" || healthOf(it.a) === "pending" ? "text-warn" : healthOf(it.a) === "revoked" || healthOf(it.a) === "disabled" ? "text-danger" : "text-ink-3")}>
              {healthLabel(it.a).text}
            </span>
            {active && (
              <span className="relative hidden shrink-0 items-center gap-1.5 text-2xs text-ink-3 sm:flex">
                <Kbd>↵</Kbd>查看
                <Kbd>{modLabel("↵")}</Kbd>浏览器
                {it.a.has_totp && (
                  <>
                    <Kbd>{modLabel("C")}</Kbd>2FA
                  </>
                )}
              </span>
            )}
          </>
        ) : (
          <>
            <it.c.icon size={16} strokeWidth={1.8} className="relative text-ink-3" />
            <span className="relative flex-1 truncate text-base">{it.c.label}</span>
            {it.c.kbd && <Kbd className="relative">{it.c.kbd}</Kbd>}
          </>
        )}
      </button>
    </div>
  );
}

function usePaletteItems(open: boolean, q: string): Item[] {
  const accounts = useStore(app, visibleAccounts);
  const clients = useStore(app, (s) => s.clients);
  const sandboxes = useStore(app, (s) => s.sandboxes);
  const selectedId = useStore(app, (s) => s.selectedId);
  const isCustomCols = useStore(app, (s) => s.listView.mode === "custom");
  const familyTree = useStore(app, (s) => s.familyTree);
  const unlocked = useStore(app, (s) => s.vaultUnlocked);
  const topo = useStore(app, familyTopology);

  const commands = useMemo<Cmd[]>(() => {
    const sel = selectedId ? accountById(selectedId) : undefined;
    const slotNextCmds: Cmd[] = canIdeSandbox()
      ? sandboxes.map((slot) => ({
          id: `sandbox-next-${slot.id}`,
          icon: SkipForward,
          label: `「${slot.name}」一键换号接力（保留对话）`,
          keywords: `sandbox next switch 沙盒 换号 接力 切下个 ${slot.name}`,
          run: () => void switchSandboxSlotAccount(slot.id, { next: true }),
        }))
      : [];
    return [
      ...buildBaseCommands(accounts),
      ...slotNextCmds,
      ...(sel ? buildSelectedAccountCommands(sel, sandboxes) : []),
      ...buildFilterAndClientCommands(accounts, clients, familyTree, isCustomCols, topo, unlocked),
    ];
  }, [accounts, clients, sandboxes, familyTree, isCustomCols, open, selectedId, topo, unlocked]);

  return useMemo<Item[]>(() => {
    const s = q.trim();
    const accs: Item[] = accounts
      .map((a) => ({ kind: "acc" as const, a, score: s ? Math.max(fuzzyScore(a.email, s), fuzzyScore(a.note, s) * 0.8, ...a.tags.map((t) => fuzzyScore(t, s) * 0.7)) : 0 }))
      .filter((x) => !s || x.score > 0)
      .sort((x, y) => y.score - x.score)
      .slice(0, s ? 8 : 0);
    const cmds: Item[] = commands
      .map((c) => ({ kind: "cmd" as const, c, score: s ? Math.max(fuzzyScore(c.label, s), fuzzyScore(c.keywords || "", s) * 0.9) : 1 }))
      .filter((x) => x.score > 0)
      .slice(0, s ? 5 : 22);
    return [...accs, ...cmds];
  }, [q, accounts, commands]);
}

function executePaletteItem(it: Item | undefined, action: "enter" | "open" | "copy2fa" | "copypw", close: () => void) {
  if (!it) return;
  close();
  if (it.kind === "cmd") return it.c.run();
  if (action === "open") openTarget(it.a, "browser");
  else if (action === "copy2fa") copyTotp(it.a);
  else if (action === "copypw") copyPassword(it.a);
  else select(it.a.id);
}

/** ⌘K：搜号直达，或直接执行命令。 */
export function Palette() {
  const open = useStore(app, (s) => s.palette);
  const [q, setQ] = useState("");
  const [i, setI] = useState(0);
  const dialogRef = useRef<HTMLDivElement>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const close = () => app.set({ palette: false });
  const items = usePaletteItems(open, q);

  useFocusTrap(open, dialogRef);
  useEffect(() => { if (open) { setQ(""); setI(0); } }, [open]);
  useEffect(() => setI(0), [q]);
  useEffect(() => { listRef.current?.querySelector(`[data-idx="${i}"]`)?.scrollIntoView({ block: "nearest" }); }, [i]);

  const onKey = (e: React.KeyboardEvent<HTMLInputElement>) => {
    const mod = e.metaKey || e.ctrlKey;
    const noSelection = (e.currentTarget.selectionStart ?? 0) === (e.currentTarget.selectionEnd ?? 0);
    if (e.key === "ArrowDown") { e.preventDefault(); setI((x) => Math.min(Math.max(0, items.length - 1), x + 1)); }
    else if (e.key === "ArrowUp") { e.preventDefault(); setI((x) => Math.max(0, x - 1)); }
    else if (e.key === "Enter") { e.preventDefault(); executePaletteItem(items[i], mod ? "open" : "enter", close); }
    else if (mod && e.key.toLowerCase() === "c" && items[i]?.kind === "acc" && noSelection) {
      const a = items[i].a;
      if (e.shiftKey && a.has_password) { e.preventDefault(); executePaletteItem(items[i], "copypw", close); }
      else if (!e.shiftKey && a.has_totp) { e.preventDefault(); executePaletteItem(items[i], "copy2fa", close); }
    } else if (e.key === "Escape") { e.preventDefault(); close(); }
  };

  const firstCmd = items.findIndex((x) => x.kind === "cmd");
  return createPortal(
    <AnimatePresence>
      {open && (
        <div className="fixed inset-0 z-50 flex justify-center px-4 pt-[14vh]">
          <motion.div className="absolute inset-0 bg-[var(--scrim)]" initial={{ opacity: 0 }} animate={{ opacity: 0.6, transition: fade.in }} exit={{ opacity: 0, transition: fade.out }} onClick={close} />
          <motion.div ref={dialogRef} role="dialog" aria-modal="true" aria-label="命令面板" initial={{ opacity: 0, scale: 0.97, y: -6 }} animate={{ opacity: 1, scale: 1, y: 0, transition: spring.pop }} exit={{ opacity: 0, scale: 0.98, transition: fade.out }} className="relative flex max-h-[min(520px,70vh)] w-full max-w-[600px] flex-col overflow-hidden rounded-[16px] bg-surface shadow-pop">
            <div className="hairline-b flex h-12 items-center gap-2.5 px-4">
              <Search size={16} strokeWidth={2} className="text-ink-3" />
              <input data-autofocus value={q} onChange={(e) => setQ(e.target.value)} onKeyDown={onKey} placeholder="搜邮箱、备注、标签，或输入命令" spellCheck={false} className="h-full flex-1 bg-transparent text-md text-ink outline-none placeholder:text-ink-3" />
              <Kbd>Esc</Kbd>
            </div>
            <LayoutGroup id="palette-list">
              <div ref={listRef} className="thin-scroll min-h-0 flex-1 overflow-y-auto p-1.5">
                {items.length === 0 && <p className="px-3 py-8 text-center text-sm text-ink-3">没有匹配的号或命令</p>}
                {items.map((it, idx) => (
                  <PaletteRow key={it.kind === "acc" ? `a${it.a.id}` : it.c.id} it={it} idx={idx} active={idx === i} showSectionHeader={(idx === 0 && it.kind === "acc") || idx === firstCmd} onHover={() => setI(idx)} onSelect={(meta) => executePaletteItem(it, meta ? "open" : "enter", close)} />
                ))}
              </div>
            </LayoutGroup>
          </motion.div>
        </div>
      )}
    </AnimatePresence>,
    document.body,
  );
}
