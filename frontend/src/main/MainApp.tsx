import { AnimatePresence, motion } from "motion/react";
import { FileUp } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import {
  app, clearMultiSelection, deleteWithUndo, displayRows, loadAll, moveSelection, openColabWorkspace, openTarget, accountById, copyTotp,
  copyPassword, pickPreferredColabAccount, refreshAll, refreshOne, reloadAccounts, select, selectAllDisplayed, visibleAccounts,
} from "../lib/app";
import { bindTitlebar, isNativeMac } from "../lib/bridge";
import { hasTextSelection, typing, useMedia } from "../lib/hooks";
import { transferHasFiles } from "../lib/qr";
import { useStore } from "../lib/store";
import { fade, spring } from "../lib/motion";
import { toast } from "../lib/toast";
import { Drawer } from "../ui/overlay";
import { Toaster } from "../ui/toaster";
import { cx } from "../ui/button";
import { Header } from "./Header";
import { Toolbar } from "./Toolbar";
import { AccountList } from "./AccountList";
import { BatchBar } from "./BatchBar";
import { Inspector } from "./Inspector";
import { Palette } from "./Palette";
import { AccountSheet, BulkImportSheet, ImportSheet, SettingsSheet } from "./Sheets";
import { RtUnlockSheet, ShareExportSheet, ShareImportSheet } from "./ShareSheets";
import { ShortcutsSheet } from "./ShortcutsSheet";
import { ColabNotebookSheet } from "./ColabNotebookSheet";
import { ChromeBanner } from "./ChromeBanner";

const FOCUS_RELOAD_DEBOUNCE_MS = 3000;

function isShareFile(f: File): boolean {
  const n = f.name.toLowerCase();
  return n.endsWith(".gam") || n.endsWith(".json") || f.type === "application/json";
}

function isIpynbFile(f: File): boolean {
  return f.name.toLowerCase().endsWith(".ipynb");
}

function useShareFileDrop(): boolean {
  const [droppingShare, setDroppingShare] = useState(false);
  useEffect(() => {
    let depth = 0;
    const shouldYield = () => {
      const k = app.get().sheet?.kind;
      return k === "add" || k === "edit" || k === "share_import" || k === "colab_notebook";
    };
    const onEnter = (e: DragEvent) => {
      if (shouldYield() || !transferHasFiles(e.dataTransfer)) return;
      e.preventDefault();
      depth++;
      setDroppingShare(true);
    };
    const onOver = (e: DragEvent) => {
      if (shouldYield() || !transferHasFiles(e.dataTransfer)) return;
      e.preventDefault();
      if (e.dataTransfer) e.dataTransfer.dropEffect = "copy";
    };
    const onLeave = (e: DragEvent) => {
      if (shouldYield()) return;
      depth = Math.max(0, depth - 1);
      if (depth === 0 || e.relatedTarget === null) {
        depth = 0;
        setDroppingShare(false);
      }
    };
    const onDrop = (e: DragEvent) => {
      if (shouldYield() || !transferHasFiles(e.dataTransfer)) return;
      e.preventDefault();
      depth = 0;
      setDroppingShare(false);
      const file = e.dataTransfer?.files?.[0];
      if (!file) return;
      if (isIpynbFile(file)) {
        app.set({ palette: false, sheet: { kind: "colab_notebook", initialFile: file } });
        return;
      }
      if (!isShareFile(file)) {
        toast.err("请拖入 .ipynb Notebook、.gam 分享包或 .json 备份文件");
        return;
      }
      app.set({ palette: false, sheet: { kind: "share_import", initialFile: file } });
    };
    window.addEventListener("dragenter", onEnter);
    window.addEventListener("dragover", onOver);
    window.addEventListener("dragleave", onLeave);
    window.addEventListener("drop", onDrop);
    return () => {
      window.removeEventListener("dragenter", onEnter);
      window.removeEventListener("dragover", onOver);
      window.removeEventListener("dragleave", onLeave);
      window.removeEventListener("drop", onDrop);
    };
  }, []);
  return droppingShare;
}

function handleMainKeydown(e: KeyboardEvent, wide: boolean): void {
  const mod = e.metaKey || e.ctrlKey;
  const s = app.get();
  const modalOpen = !!s.sheet || s.palette;
  if (mod && e.key.toLowerCase() === "k") {
    e.preventDefault();
    app.set({ palette: !s.palette });
    return;
  }
  if (modalOpen) return;
  if (mod && e.key === ",") {
    e.preventDefault();
    app.set({ sheet: { kind: "settings" } });
    return;
  }
  if (mod && e.key.toLowerCase() === "n") {
    e.preventDefault();
    app.set({ sheet: { kind: "add" } });
    return;
  }
  if (mod && e.key.toLowerCase() === "r") {
    e.preventDefault();
    if (e.shiftKey) refreshAll();
    else if (s.selectedId) refreshOne(s.selectedId);
    return;
  }
  if (mod && e.key.toLowerCase() === "f") {
    e.preventDefault();
    document.getElementById("list-search")?.focus();
    return;
  }
  if (mod && !e.shiftKey && !e.altKey && e.key.toLowerCase() === "b") {
    e.preventDefault();
    const target = pickPreferredColabAccount(visibleAccounts(s), s.colabSessions, 0, s.selectedId);
    void openColabWorkspace(target?.id);
    return;
  }
  if (typing()) return;
  if (e.key === "?" && !mod && !e.altKey) {
    e.preventDefault();
    app.set({ sheet: { kind: "shortcuts" } });
    return;
  }
  if (e.key === "Escape" && s.checkedIds.length > 0) {
    e.preventDefault();
    clearMultiSelection();
    return;
  }
  if (mod && e.key.toLowerCase() === "a") {
    e.preventDefault();
    selectAllDisplayed();
    return;
  }
  handleAccountShortcut(e, mod, wide, s.selectedId);
}

function handleAccountShortcut(e: KeyboardEvent, mod: boolean, wide: boolean, selectedId: number): void {
  const a = selectedId ? accountById(selectedId) : undefined;
  if (e.key === "/" && !mod) {
    e.preventDefault();
    document.getElementById("list-search")?.focus();
  } else if ((e.key === "ArrowDown" || e.key === "j") && !mod) {
    e.preventDefault();
    moveSelection(1);
  } else if ((e.key === "ArrowUp" || e.key === "k") && !mod) {
    e.preventDefault();
    moveSelection(-1);
  } else if (a && mod && e.key.toLowerCase() === "o") {
    e.preventDefault();
    openTarget(a, "browser");
  } else if (a && mod && e.key.toLowerCase() === "c" && !hasTextSelection()) {
    e.preventDefault();
    if (e.shiftKey) {
      if (a.has_password) copyPassword(a);
    } else if (a.has_totp) copyTotp(a);
  } else if (a && mod && e.key.toLowerCase() === "e") {
    e.preventDefault();
    app.set({ sheet: { kind: "edit", id: a.id } });
  } else if (a && mod && e.key === "Backspace") {
    e.preventDefault();
    deleteWithUndo(a);
  } else if (e.key === "Escape" && !wide && selectedId) {
    app.set({ selectedId: 0 });
  }
}

function ShareDropOverlay({ visible }: { visible: boolean }) {
  return (
    <AnimatePresence>
      {visible && (
        <motion.div
          initial={{ opacity: 0 }}
          animate={{ opacity: 1, transition: fade.in }}
          exit={{ opacity: 0, transition: fade.out }}
          className="pointer-events-none fixed inset-3 z-50 grid place-items-center rounded-[20px] bg-[color-mix(in_srgb,var(--surface)_88%,transparent)] backdrop-blur-xs shadow-[inset_0_0_0_2px_var(--accent)]"
        >
          <div className="flex flex-col items-center gap-2 text-center">
            <span className="grid size-12 place-items-center rounded-full bg-accent-soft text-accent">
              <FileUp size={24} strokeWidth={2} />
            </span>
            <p className="text-lg font-semibold text-ink">松开即可预览并导入分享包</p>
            <p className="text-sm text-ink-3">支持 .ipynb Colab Notebook、.gam 分享包与 .json 备份文件</p>
          </div>
        </motion.div>
      )}
    </AnimatePresence>
  );
}

function useMainEffects(wide: boolean, loaded: boolean, selectedId: number, rows: ReturnType<typeof displayRows>, headerRef: React.RefObject<HTMLElement | null>) {
  useEffect(() => {
    loadAll();
    bindTitlebar(headerRef.current);
  }, [headerRef]);

  useEffect(() => {
    if (!wide || !loaded || !rows.length) return;
    if (!selectedId || !rows.some((r) => r.a.id === selectedId)) {
      select(rows[0].a.id);
    }
  }, [wide, loaded, selectedId, rows]);

  useEffect(() => {
    let last = 0;
    const onFocus = () => {
      if (Date.now() - last < FOCUS_RELOAD_DEBOUNCE_MS) return;
      last = Date.now();
      reloadAccounts();
    };
    window.addEventListener("focus", onFocus);
    return () => window.removeEventListener("focus", onFocus);
  }, []);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => handleMainKeydown(e, wide);
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [wide]);
}

export function MainApp() {
  const wide = useMedia("(min-width: 1040px)");
  const loaded = useStore(app, (s) => s.loaded);
  const selectedId = useStore(app, (s) => s.selectedId);
  const shortcutsOpen = useStore(app, (s) => s.sheet?.kind === "shortcuts");
  const rows = useStore(app, displayRows);
  const hasDrawerSelection = useStore(app, (s) => !!s.selectedId && visibleAccounts(s).some((a) => a.id === s.selectedId));
  const droppingShare = useShareFileDrop();
  const headerRef = useRef<HTMLElement>(null);

  useMainEffects(wide, loaded, selectedId, rows, headerRef);

  return (
    <>
      <div className="flex h-full flex-col">
        <Header ref={headerRef} />
        <main className={cx("flex min-h-0 flex-1 gap-2 px-2 pb-2", isNativeMac && "pt-0")}>
          <section className="flex min-w-0 flex-1 flex-col rounded-[20px] bg-tray-deep p-1.5 shadow-tray">
            <Toolbar />
            <ChromeBanner />
            <div className="relative min-h-0 flex-1 overflow-hidden rounded-[14px] bg-surface shadow-raised">
              <AccountList />
              <BatchBar />
            </div>
          </section>
          <AnimatePresence initial={false}>
            {wide && (
              <motion.aside
                key="inspector"
                initial={{ opacity: 0, x: 16 }}
                animate={{ opacity: 1, x: 0, transition: spring.glide }}
                exit={{ opacity: 0, x: 16, transition: fade.out }}
                className="flex w-[392px] shrink-0 flex-col rounded-[20px] bg-tray-deep p-1.5 shadow-tray"
              >
                <div className="relative min-h-0 flex-1 overflow-hidden rounded-[14px] bg-surface shadow-raised">
                  <Inspector id={selectedId} />
                </div>
              </motion.aside>
            )}
          </AnimatePresence>
        </main>
      </div>
      {!wide && (
        <Drawer open={hasDrawerSelection} onClose={() => app.set({ selectedId: 0, unlockFor: null })}>
          <Inspector id={selectedId} inDrawer />
        </Drawer>
      )}
      <Palette />
      <AccountSheet />
      <SettingsSheet />
      <ShortcutsSheet open={shortcutsOpen} onClose={() => app.set({ sheet: null })} />
      <ImportSheet />
      <BulkImportSheet />
      <ShareExportSheet />
      <ShareImportSheet />
      <RtUnlockSheet />
      <ColabNotebookSheet />
      <ShareDropOverlay visible={droppingShare} />
      <Toaster />
    </>
  );
}
