import { Compass, Keyboard, SlidersHorizontal, Zap, type LucideIcon } from "lucide-react";
import { useMemo } from "react";
import { isMac, modKey, modLabel } from "../lib/bridge";
import { Kbd, cx } from "../ui/button";
import { Sheet } from "../ui/overlay";

const SHEET_WIDTH = 560;

export interface ShortcutsSheetProps {
  open: boolean;
  onClose: () => void;
}

interface ShortcutEntry {
  id: string;
  label: string;
  hint?: string;
  combos: string[][];
}

interface ShortcutGroup {
  id: string;
  title: string;
  icon: LucideIcon;
  items: ShortcutEntry[];
}

function modCombo(mac: boolean, ...keys: string[]): string[] {
  return [mac ? "⌘" : modKey, ...keys];
}

function shiftKey(mac: boolean): string {
  return mac ? "⇧" : "Shift";
}

function enterKey(mac: boolean): string {
  return mac ? "↵" : "Enter";
}

function buildNavigationGroup(mac: boolean): ShortcutGroup {
  return {
    id: "nav",
    title: "导航与筛选",
    icon: Compass,
    items: [
      { id: "move", label: "上下切换选中账号", combos: [["↑"], ["↓"], ["K"], ["J"]] },
      { id: "search", label: "聚焦列表搜索框", hint: "搜索框内按回车直达首条", combos: [["/"], modCombo(mac, "F")] },
      { id: "palette", label: "打开 / 关闭命令面板", hint: "模糊搜号与全量指令", combos: [modCombo(mac, "K")] },
      { id: "palette-open", label: "命令面板内直接开浏览器", hint: "回车定位，组合键开窗", combos: [modCombo(mac, enterKey(mac))] },
      { id: "escape", label: "清空搜索 / 退出多选 / 关浮层", combos: [["Esc"]] },
    ],
  };
}

function buildAccountGroup(mac: boolean): ShortcutGroup {
  return {
    id: "account",
    title: "账号与多开操作",
    icon: Zap,
    items: [
      { id: "browser", label: "打开当前账号独立浏览器", hint: "双击列表行同样触发", combos: [modCombo(mac, "O")] },
      { id: "totp", label: "复制当前账号 2FA 验证码", hint: "无选中文本时生效", combos: [modCombo(mac, "C")] },
      { id: "password", label: "复制当前账号密码", hint: "命令面板同样支持", combos: [modCombo(mac, shiftKey(mac), "C")] },
      { id: "refresh-one", label: "刷新当前选中账号额度", combos: [modCombo(mac, "R")] },
      { id: "refresh-all", label: "刷新全部已授权账号额度", combos: [modCombo(mac, shiftKey(mac), "R")] },
      { id: "edit", label: "编辑当前账号资料", combos: [modCombo(mac, "E")] },
      { id: "delete", label: "移出当前账号（8 秒内可撤销）", combos: [modCombo(mac, mac ? "⌫" : "Backspace")] },
      { id: "relay-sandbox", label: "切下个号 / 沙盒多开 IDE 与 WSL", hint: "命令面板输入「切号」「沙盒」", combos: [modCombo(mac, "K")] },
    ],
  };
}

function buildGlobalGroup(mac: boolean): ShortcutGroup {
  return {
    id: "global",
    title: "视图与全局控制",
    icon: SlidersHorizontal,
    items: [
      { id: "shortcuts", label: "打开快捷键全览面板", combos: [["?"]] },
      { id: "colab-studio", label: "独立窗口打开 Colab A100 多单元格工作台", hint: "关窗保现场，支持拖入 .ipynb", combos: [modCombo(mac, "B")] },
      { id: "add", label: "添加新账号", hint: "弹窗内支持组合键回车快速保存", combos: [modCombo(mac, "N")] },
      { id: "settings", label: "打开应用设置", combos: [modCombo(mac, ",")] },
      { id: "multi-click", label: "多选 / 连选账号进入批量栏", combos: [[mac ? "⌘" : "Ctrl", "点击"], ["Shift", "点击"]] },
      { id: "multi-all", label: "全选 / 取消全选当前列表", combos: [modCombo(mac, "A")] },
      { id: "theme-tree", label: "切换浅色深色 / 家庭组树状视图", hint: "命令面板输入「外观」「树状」", combos: [modCombo(mac, "K")] },
    ],
  };
}

function KeyCombos({ combos }: { combos: string[][] }) {
  return (
    <span className="flex shrink-0 items-center gap-1">
      {combos.map((combo, cIdx) => (
        <span key={combo.join("+")} className="inline-flex items-center gap-0.5">
          {cIdx > 0 && <span className="px-0.5 text-2xs text-ink-3">/</span>}
          {combo.map((cap, kIdx) => (
            <Kbd key={`${cap}-${kIdx}`} className="bg-surface px-1.5 text-ink-2 shadow-[inset_0_0_0_0.5px_var(--line-strong)]">
              {cap}
            </Kbd>
          ))}
        </span>
      ))}
    </span>
  );
}

function ShortcutGroupCard({ group }: { group: ShortcutGroup }) {
  const Icon = group.icon;
  return (
    <section className="rounded-[10px] bg-surface-2 p-3 shadow-[inset_0_0_0_0.5px_var(--line)]">
      <div className="mb-2 flex items-center gap-1.5">
        <Icon size={13} strokeWidth={2} className="text-ink-3" />
        <h3 className="text-xs font-semibold tracking-[0.02em] text-ink-2">{group.title}</h3>
      </div>
      <div className="flex flex-col">
        {group.items.map((item, idx) => (
          <div
            key={item.id}
            className={cx(
              "flex min-h-8 items-center justify-between gap-3 py-1.5",
              idx > 0 && "hairline-t",
            )}
          >
            <div className="min-w-0 flex-1">
              <p className="truncate text-sm text-ink">{item.label}</p>
              {item.hint && <p className="truncate text-2xs text-ink-3">{item.hint}</p>}
            </div>
            <KeyCombos combos={item.combos} />
          </div>
        ))}
      </div>
    </section>
  );
}

/** Linear 风格快捷键全览面板。 */
export function ShortcutsSheet({ open, onClose }: ShortcutsSheetProps) {
  const groups = useMemo<ShortcutGroup[]>(
    () => [buildNavigationGroup(isMac), buildAccountGroup(isMac), buildGlobalGroup(isMac)],
    [],
  );

  return (
    <Sheet
      open={open}
      onClose={onClose}
      width={SHEET_WIDTH}
      title={
        <span className="inline-flex items-center gap-2">
          <Keyboard size={17} strokeWidth={1.9} className="text-ink-2" />
          <span>键盘快捷键</span>
        </span>
      }
      subtitle="单键快捷键在输入文字时自动让路，避免误触"
      footer={
        <>
          <span className="text-xs text-ink-3">
            提示：大部分低频操作均可按 <Kbd className="mx-0.5">{modLabel("K")}</Kbd> 模糊搜索直达
          </span>
          <div className="flex-1" />
          <span className="inline-flex items-center gap-1 text-xs text-ink-3">
            按 <Kbd>Esc</Kbd> 关闭
          </span>
        </>
      }
    >
      <div className="flex flex-col gap-3">
        {groups.map((group) => (
          <ShortcutGroupCard key={group.id} group={group} />
        ))}
      </div>
    </Sheet>
  );
}
