import { AnimatePresence, motion } from "motion/react";
import { ChevronDown, Command, Copy, Crown, Download, FileUp, ListPlus, LockOpen, Plus, RefreshCw, Settings2, Share2 } from "lucide-react";
import { forwardRef, useRef, useState } from "react";
import { activeCheckedIds, app, lockVault, openShareExport, refreshAll, refreshPerksAll, runExportRtJson, visibleAccounts } from "../lib/app";
import { isNativeMac, modLabel } from "../lib/bridge";
import { useStore } from "../lib/store";
import { fade, spring } from "../lib/motion";
import { Button, IconButton, Tooltip, cx } from "../ui/button";
import { Menu, Popover } from "../ui/overlay";
import { ActivityButton } from "./ActivityPopover";
import { ColabButton } from "./ColabPopover";
import { PoolPulseButton } from "./PoolPopover";
import { SandboxButton } from "./SandboxPopover";

export const Header = forwardRef<HTMLElement>(function Header(_, ref) {
  const refreshing = useStore(app, (s) => s.refreshingAll);
  const syncingPerks = useStore(app, (s) => s.syncingAllPerks);
  const hasAccounts = useStore(app, (s) => visibleAccounts(s).length > 0);
  const hasAuthed = useStore(app, (s) => s.accounts.some((a) => a.has_token));
  const hasSyncable = useStore(app, (s) => s.accounts.some((a) => !a.chrome_profile));
  return (
    <header ref={ref} className={cx("flex h-[52px] shrink-0 items-center gap-2 pr-3", isNativeMac ? "pl-[84px]" : "pl-4")}>
      <PoolPulseButton />
      <SandboxButton />
      <ColabButton />
      <VaultPill />
      <div className="flex-1" />
      <Tooltip label="搜索账号或执行命令" kbd={modLabel("K")}>
        <button
          type="button"
          onClick={() => app.set({ palette: true })}
          className="hidden h-7 items-center gap-2 rounded-[8px] bg-fill pl-2.5 pr-1.5 text-sm text-ink-3 transition-colors duration-[120ms] hover:bg-fill-strong hover:text-ink-2 md:inline-flex"
        >
          <Command size={13} strokeWidth={2} />
          <span>命令</span>
          <kbd className="rounded-[5px] bg-surface px-1.5 font-sans text-2xs font-medium text-ink-3 shadow-[0_0_0_0.5px_var(--line-strong)]">{modLabel("K")}</kbd>
        </button>
      </Tooltip>
      {hasSyncable && (
        <Tooltip label="从各号独立浏览器自动同步会员权益、积分与家庭组归属">
          <Button icon={Crown} busy={syncingPerks} onClick={refreshPerksAll} className={cx("rounded-[8px]", syncingPerks && "beam")}>
            <span className="hidden lg:inline">{syncingPerks ? "正在同步权益" : "同步权益"}</span>
          </Button>
        </Tooltip>
      )}
      {hasAuthed && (
        <Tooltip label="刷新所有已授权号的额度" kbd={modLabel("⇧R")}>
          <Button icon={RefreshCw} busy={refreshing} onClick={refreshAll} className={cx("rounded-[8px]", refreshing && "beam")}>
            <span className="hidden sm:inline">{refreshing ? "正在刷新" : "刷新额度"}</span>
          </Button>
        </Tooltip>
      )}
      <TransferMenu hasAccounts={hasAccounts} />
      <ActivityButton />
      <IconButton icon={Settings2} label="设置" kbd={modLabel(",")} onClick={() => app.set({ sheet: { kind: "settings" } })} />
      <Tooltip label="添加账号" kbd={modLabel("N")}>
        <Button variant="primary" icon={Plus} onClick={() => app.set({ sheet: { kind: "add" } })}>
          <span className="hidden sm:inline">添加账号</span>
        </Button>
      </Tooltip>
    </header>
  );
});

function TransferMenu({ hasAccounts }: { hasAccounts: boolean }) {
  const checkedCount = useStore(app, (s) => activeCheckedIds(s).length);
  const [open, setOpen] = useState(false);
  const btnRef = useRef<HTMLButtonElement>(null);
  return (
    <>
      <Button
        ref={btnRef}
        icon={Share2}
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
        className="hidden rounded-[8px] sm:inline-flex"
      >
        <span className="hidden lg:inline">导入 / 分享</span>
        <span className="lg:hidden">分享</span>
        <motion.span animate={{ rotate: open ? 180 : 0 }} transition={spring.snap} className="-mr-0.5 inline-grid text-ink-3">
          <ChevronDown size={13} strokeWidth={2} />
        </motion.span>
      </Button>
      <Popover open={open} onClose={() => setOpen(false)} anchor={btnRef} placement="bottom-end">
        <Menu
          onClose={() => setOpen(false)}
          items={[
            {
              icon: Share2,
              label: "导出跨机分享包…",
              hint: checkedCount > 0 ? `已选 ${checkedCount} 个` : "先勾选",
              disabled: !hasAccounts,
              onSelect: () => openShareExport(),
            },
            {
              icon: Copy,
              label: "复制RTjson",
              hint: checkedCount > 0 ? `已选 ${checkedCount} 个` : "先勾选",
              disabled: !hasAccounts,
              onSelect: () => void runExportRtJson(),
            },
            {
              icon: FileUp,
              label: "导入跨机分享包…",
              hint: ".gam / .json",
              onSelect: () => app.set({ sheet: { kind: "share_import" } }),
            },
            "sep",
            {
              icon: Download,
              label: "从日常 Chrome 导入…",
              onSelect: () => app.set({ sheet: { kind: "import" } }),
            },
            {
              icon: ListPlus,
              label: "批量粘贴文本导入…",
              onSelect: () => app.set({ sheet: { kind: "bulk" } }),
            },
          ]}
        />
      </Popover>
    </>
  );
}

/** 解锁期间才出现：点一下立即锁上。 */
function VaultPill() {
  const unlocked = useStore(app, (s) => s.vaultUnlocked);
  return (
    <AnimatePresence initial={false}>
      {unlocked && (
        <motion.span
          key="vault"
          initial={{ opacity: 0, width: 0 }}
          animate={{ opacity: 1, width: "auto", transition: { width: spring.snap, opacity: fade.in } }}
          exit={{ opacity: 0, width: 0, transition: { width: spring.snap, opacity: fade.out } }}
          className="overflow-hidden"
        >
          <Tooltip label="凭据查看已解锁（退出程序自动上锁），点一下立即锁上">
            <button
              type="button"
              onClick={lockVault}
              className="ml-0.5 inline-flex h-[22px] items-center gap-1 whitespace-nowrap rounded-full bg-ok-soft pl-1.5 pr-2 text-xs font-medium text-ok transition-colors duration-[120ms] hover:brightness-95"
            >
              <LockOpen size={12} strokeWidth={2.2} />
              <span>已解锁</span>
            </button>
          </Tooltip>
        </motion.span>
      )}
    </AnimatePresence>
  );
}
