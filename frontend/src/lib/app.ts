import { api, ApiError } from "./api";
import { copyText } from "./bridge";
import { pickBestColabAccount } from "./colab";
import { DEFAULT_CUSTOM_COLS, loadLocalListView, saveLocalListView, type ListViewPrefs } from "./columns";
import {
  buildFamilyTopology, comparer, hasFamilyAttention, hasUrgentBilling, isExternalFamilyMember, matchesFilter, matchesScope,
  type FamilyTopology, type Filter, type Scope, type Sort,
} from "./health";
import {
  effectiveRegion, effectiveTier, fmtCompactNum, fmtCountdown, matchesQuery, pct, poolOf, regionLabel, tierLabel,
  type Pool,
} from "./format";
import { createStore } from "./store";
import { errText, toast } from "./toast";
import type {
  Account, AccountInput, AppInfo, ClientStatus, ClientTarget, ColabBookmark, ColabBookmarkInput,
  ColabNotebookExportRequest, ColabOpenRequest, ColabRunCellRequest, ColabSaveCellsRequest,
  ColabSessionStartRequest, ColabSessionStatus, ColabSessionView,
  ImportItem, ListColId, OpenTarget, PerksPatch,
  SandboxSlot, Settings, ShareConflictMode, ShareExportRequest,
} from "./types";

export type UnlockThen = "reveal" | "reveal_totp" | "copy" | "pwchange" | "pwresume";

export interface RevealedCreds {
  password: string;
  previous: string;
  totpSecret: string;
  showPassword?: boolean;
  showTotp?: boolean;
}

export interface AppState {
  accounts: Account[];
  loaded: boolean;
  loadError: string;
  clients: ClientStatus[];
  sandboxes: SandboxSlot[];
  busySandboxSlotId: number | null;
  colabBookmarks: ColabBookmark[];
  colabSessions: ColabSessionView[];
  colabSessionsLoaded: boolean;
  colabPopoverOpen: boolean;
  awaitingColabAuthIds: number[];
  refreshingColabIds: number[];
  settings: Settings | null;
  dataDir: string;
  defaultUserData: string;
  app: AppInfo | null;
  vaultUnlocked: boolean;
  osUser: string;
  revealed: Record<number, RevealedCreds>;
  totp: { codes: Record<string, string>; errors: Record<string, string>; periodEnd: number; period: number };
  filter: Filter;
  scope: Scope;
  sort: Sort;
  sortDesc: boolean;
  listView: ListViewPrefs;
  familyTree: boolean;
  collapsedFamilies: number[];
  tag: string;
  query: string;
  selectedId: number;
  multiMode: boolean;
  checkedIds: number[];
  anchorId: number;
  hidden: number[]; // 已删除、还在「可撤销」窗口里的账号
  refreshingAll: boolean;
  refreshingIds: number[];
  syncingAllPerks: boolean;
  syncingPerksIds: number[];
  checkingIds: number[];
  awaitingAuth: number[];
  switching: ClientTarget | null;
  openingSandbox: { id: number; kind: "ide" | "ide-clone" | "wsl" } | null;
  flash: { id: number; at: number } | null; // 刚完成一件事的账号：浅绿闪一下
  unlockFor: { id: number; then: UnlockThen } | null;
  pwchange: { id: number; current: string; next: string } | null;
  sheet:
    | null
    | { kind: "add"; email?: string; note?: string }
    | { kind: "edit"; id: number }
    | { kind: "settings" }
    | { kind: "shortcuts" }
    | { kind: "import" }
    | { kind: "bulk" }
    | { kind: "share_export"; initialIds?: number[] }
    | { kind: "share_import"; initialFile?: File }
    | { kind: "rt_unlock"; ids: number[] }
    | { kind: "colab_notebook"; accountId?: number; initialFile?: File };
  palette: boolean;
  bannerDismissed: boolean;
}

function readFlag(k: string) {
  try {
    return localStorage.getItem(k) === "1";
  } catch {
    return false;
  }
}

export const app = createStore<AppState>({
  accounts: [],
  loaded: false,
  loadError: "",
  clients: [],
  sandboxes: [],
  busySandboxSlotId: null,
  colabBookmarks: [],
  colabSessions: [],
  colabSessionsLoaded: false,
  colabPopoverOpen: false,
  awaitingColabAuthIds: [],
  refreshingColabIds: [],
  settings: null,
  dataDir: "",
  defaultUserData: "",
  app: null,
  vaultUnlocked: false,
  osUser: "",
  revealed: {},
  totp: { codes: {}, errors: {}, periodEnd: 0, period: 30 },
  filter: "all",
  scope: "all",
  sort: "smart",
  sortDesc: true,
  listView: loadLocalListView(),
  familyTree: readFlag("gam-family-tree"),
  collapsedFamilies: [],
  tag: "",
  query: "",
  selectedId: 0,
  multiMode: false,
  checkedIds: [],
  anchorId: 0,
  hidden: [],
  refreshingAll: false,
  refreshingIds: [],
  syncingAllPerks: false,
  syncingPerksIds: [],
  checkingIds: [],
  awaitingAuth: [],
  switching: null,
  openingSandbox: null,
  flash: null,
  unlockFor: null,
  pwchange: null,
  sheet: null,
  palette: false,
  bannerDismissed: readFlag("gam-banner-dismissed"),
});

export function dismissBanner() {
  try {
    localStorage.setItem("gam-banner-dismissed", "1");
  } catch {
    /* 忽略 */
  }
  app.set({ bannerDismissed: true });
}

function flashDone(id: number) {
  app.set({ flash: { id, at: Date.now() } });
}

const now = () => Date.now() / 1000;

/* ───────── 派生 ───────── */

let visCache: { accs: Account[]; hid: number[]; out: Account[] } | null = null;
export function visibleAccounts(s: AppState): Account[] {
  if (visCache && visCache.accs === s.accounts && visCache.hid === s.hidden) return visCache.out;
  const hidden = new Set(s.hidden);
  const out = hidden.size ? s.accounts.filter((a) => !hidden.has(a.id)) : s.accounts;
  visCache = { accs: s.accounts, hid: s.hidden, out };
  return out;
}

let filtCache: { vis: Account[]; clients: ClientStatus[]; filter: Filter; scope: Scope; tag: string; sort: Sort; sortDesc: boolean; query: string; out: Account[] } | null = null;
export function filteredAccounts(s: AppState): Account[] {
  const vis = visibleAccounts(s);
  if (
    filtCache &&
    filtCache.vis === vis &&
    filtCache.clients === s.clients &&
    filtCache.filter === s.filter &&
    filtCache.scope === s.scope &&
    filtCache.tag === s.tag &&
    filtCache.sort === s.sort &&
    filtCache.sortDesc === s.sortDesc &&
    filtCache.query === s.query
  ) {
    return filtCache.out;
  }
  const topo = s.scope === "family_external" ? familyTopology(s) : undefined;
  const out = vis
    .filter((a) => matchesFilter(a, s.filter) && matchesScope(a, s.scope, topo) && (!s.tag || a.tags.includes(s.tag)) && matchesQuery(a, s.query))
    .sort(comparer(s.sort, s.sortDesc, s.clients));
  filtCache = { vis, clients: s.clients, filter: s.filter, scope: s.scope, tag: s.tag, sort: s.sort, sortDesc: s.sortDesc, query: s.query, out };
  return out;
}

let topoCache: { vis: Account[]; out: FamilyTopology } | null = null;
export function familyTopology(s: AppState): FamilyTopology {
  const vis = visibleAccounts(s);
  if (topoCache && topoCache.vis === vis) return topoCache.out;
  const out = buildFamilyTopology(vis);
  topoCache = { vis, out };
  return out;
}

export interface DisplayRow {
  a: Account;
  treeRole?: "manager" | "child";
  childCount?: number;
  collapsed?: boolean;
  managerId?: number;
  isLastChild?: boolean;
  seatNote?: string;
}

let rowsCache: { filt: Account[]; vis: Account[]; tree: boolean; collapsed: number[]; out: DisplayRow[] } | null = null;
export function displayRows(s: AppState): DisplayRow[] {
  const filt = filteredAccounts(s);
  const vis = visibleAccounts(s);
  if (
    rowsCache &&
    rowsCache.filt === filt &&
    rowsCache.vis === vis &&
    rowsCache.tree === s.familyTree &&
    rowsCache.collapsed === s.collapsedFamilies
  ) {
    return rowsCache.out;
  }
  if (!s.familyTree) {
    const out = filt.map((a) => ({ a }));
    rowsCache = { filt, vis, tree: false, collapsed: s.collapsedFamilies, out };
    return out;
  }

  const topo = familyTopology(s);
  const filtIds = new Set(filt.map((a) => a.id));
  const collapsedSet = new Set(s.collapsedFamilies);
  const sortedVis = [...vis].sort(comparer(s.sort, s.sortDesc, s.clients));
  const emitted = new Set<number>();
  const out: DisplayRow[] = [];

  for (const mgr of sortedVis) {
    if (emitted.has(mgr.id)) continue;
    const links = topo.childrenOfManagerId.get(mgr.id) ?? [];
    const localLinks = links.filter((x): x is { account: Account; seat: typeof x.seat } => Boolean(x.account && !emitted.has(x.account.id)));
    const isMgr = mgr.perks?.family_role === "manager" || localLinks.length > 0;
    if (!isMgr) continue;

    const mgrMatches = filtIds.has(mgr.id);
    const matchingChildren = localLinks.filter((x) => filtIds.has(x.account.id));
    if (!mgrMatches && matchingChildren.length === 0) continue;

    const childrenToShow = s.query || s.tag || s.filter !== "all" ? (mgrMatches ? localLinks : matchingChildren) : localLinks;
    const isCollapsed = collapsedSet.has(mgr.id);
    emitted.add(mgr.id);
    out.push({
      a: mgr,
      treeRole: "manager",
      childCount: childrenToShow.length,
      collapsed: isCollapsed,
    });

    if (!isCollapsed) {
      childrenToShow.forEach((item, idx) => {
        if (emitted.has(item.account.id)) return;
        emitted.add(item.account.id);
        out.push({
          a: item.account,
          treeRole: "child",
          managerId: mgr.id,
          isLastChild: idx === childrenToShow.length - 1,
          seatNote: item.seat.note,
        });
      });
    } else {
      // 折叠时隐藏名下队员，避免队员又掉到底部独立区重复出现
      for (const item of childrenToShow) emitted.add(item.account.id);
    }
  }

  for (const a of filt) {
    if (!emitted.has(a.id)) {
      emitted.add(a.id);
      out.push({ a });
    }
  }

  rowsCache = { filt, vis, tree: true, collapsed: s.collapsedFamilies, out };
  return out;
}

export function toggleFamilyTree() {
  const next = !app.get().familyTree;
  try {
    localStorage.setItem("gam-family-tree", next ? "1" : "0");
  } catch {
    /* 忽略 */
  }
  app.set({ familyTree: next });
}

export function toggleCollapseFamily(managerId: number) {
  app.set((s) => ({
    collapsedFamilies: s.collapsedFamilies.includes(managerId)
      ? s.collapsedFamilies.filter((id) => id !== managerId)
      : [...s.collapsedFamilies, managerId],
  }));
}

export function accountById(id: number): Account | undefined {
  return app.get().accounts.find((a) => a.id === id);
}

export const canSwitch = () => !!app.get().app?.capabilities.switch_clients;
export const canIdeSandbox = () => !!app.get().app?.capabilities.ide_sandbox;
export const canWslSandbox = () => !!app.get().app?.capabilities.wsl_sandbox;
export const clientRestartsOnSwitch = (t: ClientTarget) => t === "ide" || t === "classic";

/* ───────── 加载 ───────── */

export async function loadAll() {
  try {
    const [info, st, accounts, vault, uiPrefs, colabSessions] = await Promise.all([
      api.app(),
      api.settings(),
      api.accounts(),
      api.vault(),
      api.uiPrefs().catch(() => null),
      api.listColabSessions().catch(() => null),
    ]);
    const patch: Partial<AppState> = {
      app: info,
      settings: st.settings,
      dataDir: st.data_dir,
      defaultUserData: st.default_chrome_user_data,
      accounts,
      loaded: true,
      loadError: "",
      vaultUnlocked: vault.unlocked,
      osUser: vault.user || info.os_user,
    };
    if (Array.isArray(colabSessions)) {
      patch.colabSessions = colabSessions;
      patch.colabSessionsLoaded = true;
    }
    if (uiPrefs && (uiPrefs.list_mode === "auto" || uiPrefs.list_mode === "custom")) {
      const lv: ListViewPrefs = {
        mode: uiPrefs.list_mode,
        cols: { ...DEFAULT_CUSTOM_COLS, ...(uiPrefs.list_cols || {}) },
      };
      patch.listView = lv;
      saveLocalListView(lv);
    }
    app.set(patch);
    if (info.capabilities.switch_clients) loadClients();
    if (info.capabilities.ide_sandbox) loadSandboxes();
    void loadColabBookmarks();
    if (Array.isArray(colabSessions)) syncColabPollingTimer();
    else void loadColabSessions();
    loadTotp();
    startBackgroundSync();
  } catch (e) {
    app.set({ loaded: true, colabSessionsLoaded: true, loadError: errText(e) });
  }
}

let syncTimer: ReturnType<typeof setInterval> | undefined;
/** 内核会按设置定时刷新额度：界面每分钟静默拉一次账号列表，让后台刷新的结果自己显示出来。 */
function startBackgroundSync() {
  if (syncTimer) return;
  window.addEventListener("focus", () => {
    void syncVaultQuiet();
  });
  syncTimer = setInterval(() => {
    if (document.visibilityState === "visible") reloadAccountsQuiet();
  }, 60_000);
}

export function setListView(next: ListViewPrefs) {
  app.set({ listView: next });
  saveLocalListView(next);
  api
    .uiPrefs()
    .then((cur) => api.saveUiPrefs({ ...cur, list_mode: next.mode, list_cols: next.cols }))
    .catch(() => {});
}

export function toggleListCol(id: ListColId, currentResolved: Record<ListColId, boolean>) {
  const prev = app.get().listView;
  const base = prev.mode === "custom" ? prev.cols : currentResolved;
  const nextCols = { ...base, [id]: !base[id] };
  setListView({ mode: "custom", cols: nextCols });
}

export function resetListViewAuto() {
  const cur = app.get().listView;
  setListView({ mode: "auto", cols: cur.cols });
}

export function toggleSortBy(key: Sort) {
  const s = app.get();
  if (key === "smart") {
    app.set({ sort: "smart", sortDesc: true });
    return;
  }
  if (s.sort === key) {
    // 再次点击当前列头：切反向；第三次回到智能默认排序。
    if (s.sortDesc) app.set({ sortDesc: false });
    else app.set({ sort: "smart", sortDesc: true });
  } else {
    app.set({ sort: key, sortDesc: true });
  }
}

export async function reloadAccounts() {
  try {
    const [accounts] = await Promise.all([
      api.accounts(),
      canSwitch() ? loadClients() : Promise.resolve(),
      canIdeSandbox() ? loadSandboxes() : Promise.resolve(),
    ]);
    app.set({ accounts, loadError: "" });
    loadTotp();
  } catch (e) {
    toast.err(errText(e));
  }
}

export async function loadSandboxes() {
  try {
    app.set({ sandboxes: await api.listSandboxes() });
  } catch (e) {
    console.warn("读取沙盒列表失败", e);
  }
}

export async function loadClients() {
  try {
    app.set({ clients: await api.clients() });
  } catch {
    app.set({ clients: [] });
  }
}

function replaceAccount(a: Account) {
  app.set((s) => ({ accounts: s.accounts.map((x) => (x.id === a.id ? a : x)) }));
}

/* ───────── 2FA ───────── */

let totpTimer: ReturnType<typeof setTimeout> | undefined;
export async function loadTotp() {
  clearTimeout(totpTimer);
  if (!app.get().accounts.some((a) => a.has_totp)) return;
  try {
    const r = await api.totp();
    app.set({ totp: { codes: r.codes, errors: r.errors, periodEnd: r.period_end, period: r.period } });
    totpTimer = setTimeout(loadTotp, Math.max(500, (r.period_end - now()) * 1000 + 250));
  } catch {
    totpTimer = setTimeout(loadTotp, 5000);
  }
}

/* ───────── 解锁 ───────── */

function setVault(unlocked: boolean) {
  app.set(unlocked ? { vaultUnlocked: true } : { vaultUnlocked: false, revealed: {} });
}

export const isUnlocked = () => app.get().vaultUnlocked;

export async function syncVaultQuiet(): Promise<boolean> {
  try {
    const v = await api.vault();
    setVault(v.unlocked);
    return v.unlocked;
  } catch {
    return app.get().vaultUnlocked;
  }
}

export async function unlock(password: string): Promise<void> {
  const r = await api.unlock(password);
  setVault(r.unlocked);
  const req = app.get().unlockFor;
  app.set({ unlockFor: null });
  if (req) {
    const a = accountById(req.id);
    if (a) runAfterUnlock(a, req.then);
  }
}

export function lockVault() {
  api.lock().catch(() => {});
  setVault(false);
  toast.info("已锁上，再看密码或密钥要重新验证");
}

function runAfterUnlock(a: Account, then: UnlockThen) {
  if (then === "reveal") reveal(a);
  else if (then === "reveal_totp") revealTotpSecret(a);
  else if (then === "copy") copyPassword(a);
  else if (then === "pwresume") startPasswordChange(a, false);
  else startPasswordChange(a, true);
}

/** 需要解锁时，把解锁请求交给该账号的凭据卡（在原地输入，不弹框）。 */
function needUnlock(a: Account, then: UnlockThen) {
  app.set({ selectedId: a.id, unlockFor: { id: a.id, then } });
}

async function withVault<T>(a: Account, then: UnlockThen, fn: () => Promise<T>): Promise<T | undefined> {
  if (!isUnlocked() && !(await syncVaultQuiet())) {
    needUnlock(a, then);
    return undefined;
  }
  try {
    return await fn();
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) {
      setVault(false);
      needUnlock(a, then);
      return undefined;
    }
    throw e;
  }
}

async function fetchCreds(id: number): Promise<RevealedCreds> {
  const cur = app.get().revealed[id];
  if (cur) return cur;
  const r = await api.revealPassword(id);
  return { password: r.password, previous: r.previous_password, totpSecret: r.totp_secret };
}

export async function reveal(a: Account) {
  if (app.get().revealed[a.id]?.showPassword) {
    app.set((s) => {
      const cur = s.revealed[a.id];
      if (!cur) return {};
      return { revealed: { ...s.revealed, [a.id]: { ...cur, showPassword: false } } };
    });
    return;
  }
  try {
    await withVault(a, "reveal", async () => {
      const creds = await fetchCreds(a.id);
      app.set((s) => ({
        revealed: { ...s.revealed, [a.id]: { ...(s.revealed[a.id] ?? creds), showPassword: true } },
      }));
    });
  } catch (e) {
    toast.err(errText(e));
  }
}

export async function revealTotpSecret(a: Account) {
  if (app.get().revealed[a.id]?.showTotp) {
    app.set((s) => {
      const cur = s.revealed[a.id];
      if (!cur) return {};
      return { revealed: { ...s.revealed, [a.id]: { ...cur, showTotp: false } } };
    });
    return;
  }
  try {
    await withVault(a, "reveal_totp", async () => {
      const creds = await fetchCreds(a.id);
      app.set((s) => ({
        revealed: { ...s.revealed, [a.id]: { ...(s.revealed[a.id] ?? creds), showTotp: true } },
      }));
    });
  } catch (e) {
    toast.err(errText(e));
  }
}

export async function copyPassword(a: Account): Promise<boolean> {
  try {
    const done = await withVault(a, "copy", async () => {
      const creds = await fetchCreds(a.id);
      if (!creds.password) {
        toast.err("这个账号没有保存密码");
        return false;
      }
      await copyText(creds.password);
      toast.ok("密码已复制");
      return true;
    });
    return !!done;
  } catch (e) {
    toast.err(errText(e));
    return false;
  }
}

export async function copyTotp(a: Account): Promise<boolean> {
  const code = app.get().totp.codes[String(a.id)];
  if (!code) return false;
  try {
    await copyText(code);
    toast.ok(`验证码 ${code.slice(0, 3)} ${code.slice(3)} 已复制`);
    return true;
  } catch (e) {
    toast.err(`复制失败：${errText(e)}`);
    return false;
  }
}

export async function copyPlain(text: string, msg: string): Promise<boolean> {
  try {
    await copyText(text);
    toast.ok(msg);
    return true;
  } catch (e) {
    toast.err(`复制失败：${errText(e)}`);
    return false;
  }
}

/* ───────── 浏览器 / 授权 ───────── */

function launched(r: { warning?: string }, msg: string) {
  if (r.warning) toast.err(`${msg}，但${r.warning}`);
  else toast.ok(msg);
}

const openTargetMsg: Record<OpenTarget, string> = {
  browser: "已打开这个号的浏览器",
  mail: "已打开 Gmail",
  password: "已打开改密页",
  one: "已打开 Google One 设置",
  one_settings: "已打开 Google One 家庭共享设置",
  subscriptions: "已打开 Google 订阅管理",
  flow: "已打开 Flow",
  colab: "已打开 Colab",
  benefits: "已打开开发者赠金领取页",
  family: "已打开 Google 家庭组",
};

export async function openTarget(a: Account, target: OpenTarget) {
  try {
    const r = await api.open(a.id, target);
    launched(r, openTargetMsg[target]);
  } catch (e) {
    toast.err(errText(e));
  }
}

export async function patchPerks(
  a: Account,
  patch: PerksPatch,
  opts?: { okMsg?: string; undoPatch?: PerksPatch; flash?: boolean },
): Promise<Account | undefined> {
  try {
    const saved = await api.patchPerks(a.id, patch);
    replaceAccount(saved);
    if (patch.family_role !== undefined || patch.family_seats !== undefined || patch.family_manager !== undefined) {
      await reloadAccountsQuiet();
    }
    if (opts?.flash) flashDone(a.id);
    // 若正在「待退订」等专项筛选下把最后一个目标号处理完，自动平滑切回全部列表，避免页面悬空。
    const st = app.get();
    if (st.scope === "billing" && !visibleAccounts(st).some((x) => hasUrgentBilling(x))) {
      app.set({ scope: "all" });
    } else if (st.scope === "family_due" && !visibleAccounts(st).some((x) => hasFamilyAttention(x))) {
      app.set({ scope: "all" });
    } else if (st.scope === "family_external" && !visibleAccounts(st).some((x) => isExternalFamilyMember(x, familyTopology(st)))) {
      app.set({ scope: "all" });
    }
    if (opts?.okMsg) {
      toast.ok(
        opts.okMsg,
        opts.undoPatch
          ? {
              action: {
                label: "撤销",
                run: async () => {
                  try {
                    replaceAccount(await api.patchPerks(a.id, opts.undoPatch!));
                  } catch (e) {
                    toast.err(errText(e));
                  }
                },
              },
            }
          : undefined,
      );
    }
    return saved;
  } catch (e) {
    toast.err(errText(e));
    return undefined;
  }
}

export async function detachOneChrome(a: Account) {
  try {
    const saved = await api.detachAccountChrome(a.id);
    replaceAccount(saved);
    flashDone(a.id);
    toast.ok("已改为自带独立浏览器，下次打开登录一次即可");
  } catch (e) {
    toast.err(errText(e));
  }
}

export async function refreshPerksOne(a: Account) {
  if (app.get().syncingPerksIds.includes(a.id)) return;
  app.set((s) => ({ syncingPerksIds: [...s.syncingPerksIds, a.id] }));
  try {
    const saved = await api.refreshAccountPerks(a.id);
    replaceAccount(saved);
    await reloadAccountsQuiet();
    if (saved.perks?.web_status === "needs_login") {
      toast.err("这个号的独立浏览器还没登录 Google，请先点「浏览器」登录一次");
    } else if (saved.perks?.web_status === "account_mismatch") {
      toast.err(saved.perks.web_error || "浏览器里登录的 Google 账号与该条目不一致");
    } else {
      flashDone(a.id);
      const linked = familyTopology(app.get()).managerOfId.get(saved.id);
      if (saved.perks?.family_role === "member") {
        if (linked?.manager) {
          toast.ok(`已同步 · 自动归属本库主号 ${linked.manager.email}`);
        } else {
          const extLabel = linked?.managerEmail || linked?.managerName || "主号不在本库";
          toast.ok(`已同步 · 标识为外部家庭组（${extLabel}）`);
        }
      } else if (saved.perks?.family_role === "manager") {
        toast.ok(`已同步 · 家庭组主号（${saved.perks.family_members || 1}/6 人）及会员权益已更新`);
      } else {
        toast.ok(`${a.email} 的会员权益与家庭组状态已同步`);
      }
    }
  } catch (e) {
    toast.err(errText(e));
  } finally {
    app.set((s) => ({ syncingPerksIds: s.syncingPerksIds.filter((x) => x !== a.id) }));
  }
}

export async function refreshPerksAll() {
  if (app.get().syncingAllPerks) return;
  app.set({ syncingAllPerks: true });
  try {
    const accounts = await api.refreshAllPerks();
    app.set({ accounts });
    const needLogin = accounts.filter((a) => a.perks?.web_status === "needs_login").length;
    if (needLogin) toast.info(`权益与家庭组已同步，其中 ${needLogin} 个号需在独立浏览器登录一次`);
    else toast.ok("所有独立浏览器账号的会员权益与家庭组归属已同步");
  } catch (e) {
    toast.err(errText(e));
  } finally {
    app.set({ syncingAllPerks: false });
  }
}

export async function openUrl(a: Account, url: string) {
  try {
    launched(await api.openUrl(a.id, url), "已在这个号的浏览器里打开验证页");
  } catch (e) {
    toast.err(errText(e));
  }
}

const authPolls = new Map<number, ReturnType<typeof setInterval>>();

export function cancelAwaitAuth(id: number) {
  clearInterval(authPolls.get(id));
  authPolls.delete(id);
  app.set((s) => ({ awaitingAuth: s.awaitingAuth.filter((x) => x !== id) }));
}

/** 授权在该号浏览器里完成；这边每 3 秒看一眼，拿到新授权就收尾（最多等 5 分钟）。 */
export async function authorize(a: Account) {
  try {
    launched(await api.authorize(a.id), "授权页已在这个号的浏览器里打开");
  } catch (e) {
    toast.err(errText(e));
    return;
  }
  cancelAwaitAuth(a.id);
  const before = { has: a.has_token, at: a.quota_at };
  const started = Date.now();
  app.set((s) => ({ awaitingAuth: [...s.awaitingAuth, a.id] }));
  authPolls.set(
    a.id,
    setInterval(async () => {
      if (Date.now() - started > 5 * 60 * 1000) {
        cancelAwaitAuth(a.id);
        return;
      }
      try {
        const accounts = await api.accounts();
        const cur = accounts.find((x) => x.id === a.id);
        app.set({ accounts });
        if (cur && cur.has_token && (!before.has || cur.quota_at > before.at)) {
          cancelAwaitAuth(a.id);
          flashDone(a.id);
          toast.ok(`${cur.email} 授权好了`);
        }
      } catch {
        /* 下次再看 */
      }
    }, 3000),
  );
}

/* ───────── 额度 ───────── */

export async function refreshAll() {
  if (app.get().refreshingAll) return;
  app.set({ refreshingAll: true });
  try {
    const accounts = await api.refreshQuota();
    app.set({ accounts });
    const failed = accounts.filter((a) => a.has_token && a.quota_error).length;
    const total = accounts.filter((a) => a.has_token).length;
    if (!total) toast.info("还没有授权过的号，先授权才能看额度");
    else if (failed) toast.err(`额度已刷新，${failed} 个号没查到，原因写在各自的额度卡里`);
    else toast.ok(`${total} 个号的额度已刷新`);
  } catch (e) {
    toast.err(errText(e));
  } finally {
    app.set({ refreshingAll: false });
  }
}

const autoTried = new Set<number>();
export async function refreshOne(id: number, silent = false) {
  if (app.get().refreshingIds.includes(id)) return;
  if (silent) {
    if (autoTried.has(id)) return;
    autoTried.add(id);
  }
  app.set((s) => ({ refreshingIds: [...s.refreshingIds, id] }));
  try {
    const accounts = await api.refreshQuota([id]);
    app.set({ accounts });
    const a = accounts.find((x) => x.id === id);
    if (!silent) {
      if (a?.quota_error) toast.err("额度没查到，原因写在额度卡里");
      else toast.ok("额度已更新");
    }
  } catch (e) {
    if (!silent) toast.err(errText(e));
  } finally {
    app.set((s) => ({ refreshingIds: s.refreshingIds.filter((x) => x !== id) }));
  }
}

/* ───────── Antigravity 服务停用申诉与真实对话检测 ───────── */

export async function appealAccount(a: Account) {
  try {
    const r = await api.appeal(a.id);
    await reloadAccountsQuiet();
    launched(r, `已在 ${a.email} 的浏览器中打开两个官方申诉页面`);
  } catch (e) {
    toast.err(errText(e));
  }
}

export async function checkAccountService(a: Account, force = false) {
  if (app.get().checkingIds.includes(a.id)) return;
  app.set((s) => ({ checkingIds: [...s.checkingIds, a.id] }));
  try {
    const r = await api.serviceCheck(a.id, force);
    app.set({ accounts: r.accounts });
    if (r.status === "disabled") {
      toast.err(r.message);
    } else {
      flashDone(a.id);
      toast.ok(r.message);
    }
  } catch (e) {
    toast.err(errText(e));
    await reloadAccountsQuiet();
  } finally {
    app.set((s) => ({ checkingIds: s.checkingIds.filter((x) => x !== a.id) }));
  }
}

/* ───────── 标签 ───────── */

export async function setTags(a: Account, tags: string[]) {
  const prev = a.tags;
  replaceAccount({ ...a, tags }); // 先在界面上生效，失败再退回
  try {
    replaceAccount(await api.setTags(a.id, tags));
  } catch (e) {
    const cur = accountById(a.id);
    if (cur) replaceAccount({ ...cur, tags: prev });
    toast.err(errText(e));
  }
}

export async function setTagColor(tag: string, color: string) {
  try {
    const r = await api.tagColor(tag, color);
    app.set((s) => ({ settings: s.settings ? { ...s.settings, tag_colors: r.tag_colors } : s.settings }));
  } catch (e) {
    toast.err(errText(e));
  }
}

/* ───────── 删除（可撤销） ───────── */

const pendingDeletes = new Map<number, ReturnType<typeof setTimeout>>();

function commitDelete(id: number, keepalive = false) {
  clearTimeout(pendingDeletes.get(id));
  pendingDeletes.delete(id);
  return api
    .deleteAccount(id, keepalive)
    .then(() =>
      app.set((s) => ({
        accounts: s.accounts.filter((a) => a.id !== id),
        hidden: s.hidden.filter((x) => x !== id),
        checkedIds: s.checkedIds.filter((x) => x !== id),
      })),
    )
    .catch((e) => {
      app.set((s) => ({ hidden: s.hidden.filter((x) => x !== id) }));
      toast.err(`没删掉：${errText(e)}`);
    });
}

export function deleteWithUndo(a: Account) {
  const s = app.get();
  const list = filteredAccounts(s);
  const idx = list.findIndex((x) => x.id === a.id);
  const nextSel = s.selectedId === a.id ? (list[idx + 1] ?? list[idx - 1])?.id ?? 0 : s.selectedId;
  app.set((st) => ({ hidden: [...st.hidden, a.id], selectedId: nextSel }));
  pendingDeletes.set(a.id, setTimeout(() => commitDelete(a.id), 8500));
  toast.info(`已移出 ${a.email}`, {
    duration: 8000,
    action: {
      label: "撤销",
      run: () => {
        clearTimeout(pendingDeletes.get(a.id));
        pendingDeletes.delete(a.id);
        app.set((st) => ({ hidden: st.hidden.filter((x) => x !== a.id), selectedId: a.id }));
      },
    },
  });
}

// 关窗前把还在撤销窗口里的删除真正提交。
window.addEventListener("pagehide", () => {
  for (const id of [...pendingDeletes.keys()]) commitDelete(id, true);
});

/* ───────── 改密 ───────── */

export function inputOf(a: Account): AccountInput {
  return {
    email: a.email, note: a.note, login_date: a.login_date, risk_days: a.risk_days,
    pwd_changed_date: a.pwd_changed_date, proxy: a.proxy, profile_dir: a.profile_dir, chrome_profile: a.chrome_profile,
  };
}

export async function markChanged(a: Account) {
  try {
    const updated = await api.markChanged(a.id);
    replaceAccount(updated);
    flashDone(a.id);
    toast.ok("已记为今天改密", {
      action: {
        label: "撤销",
        run: async () => {
          try {
            replaceAccount(await api.updateAccount(a.id, inputOf(a)));
          } catch (e) {
            toast.err(errText(e));
          }
        },
      },
    });
  } catch (e) {
    toast.err(errText(e));
  }
}

export async function startPasswordChange(a: Account, openBrowser = true) {
  try {
    await withVault(a, openBrowser ? "pwchange" : "pwresume", async () => {
      const r = await api.pwStart(a.id);
      app.set({ pwchange: { id: a.id, current: r.current_password, next: r.new_password } });
      if (!a.has_pending_password) replaceAccount({ ...a, has_pending_password: true });
      if (openBrowser) {
        api.open(a.id, "password").catch((e) => toast.err(errText(e)));
      }
    });
  } catch (e) {
    toast.err(errText(e));
  }
}

export async function regeneratePassword(id: number) {
  const a = accountById(id);
  if (!a) return;
  try {
    await withVault(a, "pwchange", async () => {
      const r = await api.pwStart(id, true);
      app.set({ pwchange: { id, current: r.current_password, next: r.new_password } });
      toast.ok("换了一个新密码");
    });
  } catch (e) {
    toast.err(errText(e));
  }
}

export async function confirmPasswordChange(id: number) {
  const updated = await api.pwConfirm(id);
  replaceAccount(updated);
  flashDone(id);
  app.set((s) => {
    const r = { ...s.revealed };
    delete r[id];
    return { pwchange: null, revealed: r };
  });
  toast.ok("新密码生效了，改密日期记为今天");
}

export async function cancelPasswordChange(id: number) {
  await api.pwCancel(id);
  const a = accountById(id);
  if (a) replaceAccount({ ...a, has_pending_password: false });
  app.set({ pwchange: null });
  toast.info("已放弃新密码，原密码不变");
}

/* ───────── 账号 / 设置 / 导入 ───────── */

export async function saveAccount(input: AccountInput, id?: number): Promise<Account> {
  const saved = id ? await api.updateAccount(id, input) : await api.createAccount(input);
  if (id) {
    replaceAccount(saved);
    app.set((s) => {
      const r = { ...s.revealed };
      delete r[id];
      return { revealed: r };
    });
  } else {
    app.set((s) => ({ accounts: [...s.accounts, saved], selectedId: saved.id, filter: "all", scope: "all", tag: "", query: "" }));
  }
  loadTotp();
  return saved;
}

export async function saveSettings(st: Settings) {
  const saved = await api.saveSettings(st);
  app.set({ settings: saved });
}

/** 批量导入：返回每一行的结果，并把列表换成导入后的最新数据。 */
export async function importAccounts(items: ImportItem[]) {
  const r = await api.importAccounts(items);
  await reloadAccounts();
  return r.results;
}

/** 导出备份（需要已验证电脑密码）。返回写好的文件路径和账号数。 */
export async function exportBackup() {
  try {
    return await api.exportBackup();
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) setVault(false);
    throw e;
  }
}

/** 从备份文件恢复：已有的号只补空着的字段。 */
export async function restoreBackup(backup: unknown) {
  const r = await api.restoreBackup(backup);
  const [st] = await Promise.all([api.settings(), reloadAccounts()]);
  app.set({ settings: st.settings });
  return r;
}

/** 导出跨机分享包（勾选包含密码且所选号存有密码时需已验证电脑密码）。 */
export async function exportSharePackage(req: ShareExportRequest) {
  try {
    return await api.exportShare(req);
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) setVault(false);
    throw e;
  }
}

/** 导入跨机分享包：刷新本机账号、2FA 与标签配色。 */
export async function importSharePackage(raw: string, opts: { passphrase?: string; emails?: string[]; mode: ShareConflictMode }) {
  const r = await api.importShare(raw, opts);
  const [st] = await Promise.all([api.settings(), reloadAccounts()]);
  app.set({ settings: st.settings });
  return r;
}

/** 按当前列表展示顺序整理有效已勾选账号 ID（被筛选暂时隐藏的已勾选项附在末尾，已删除项自动剔除）。 */
export function activeCheckedIds(s: AppState = app.get()): number[] {
  if (!s.checkedIds.length) return [];
  const visSet = new Set(visibleAccounts(s).map((a) => a.id));
  const pickedSet = new Set(s.checkedIds.filter((id) => visSet.has(id)));
  if (!pickedSet.size) return [];
  const ordered: number[] = [];
  const emitted = new Set<number>();
  for (const r of displayRows(s)) {
    if (pickedSet.has(r.a.id) && !emitted.has(r.a.id)) {
      emitted.add(r.a.id);
      ordered.push(r.a.id);
    }
  }
  for (const id of s.checkedIds) {
    if (pickedSet.has(id) && !emitted.has(id)) {
      emitted.add(id);
      ordered.push(id);
    }
  }
  return ordered;
}

export function openShareExport(explicitIds?: number[]) {
  const ids = explicitIds ?? activeCheckedIds();
  if (!ids.length) {
    toast.info("请先在列表左侧勾选要导出的账号");
    return;
  }
  app.set({ sheet: { kind: "share_export", initialIds: ids } });
}

export async function runExportRtJson(explicitIds?: number[]) {
  const ids = explicitIds ?? activeCheckedIds();
  if (!ids.length) {
    toast.info("请先在列表左侧勾选要复制的账号");
    return;
  }
  const s = app.get();
  const idSet = new Set(ids);
  const needSecret = s.accounts.some((a) => idSet.has(a.id) && (a.has_password || a.has_totp));
  const canUnlock = s.app?.capabilities.os_unlock ?? true;
  if (needSecret && canUnlock && !isUnlocked() && !(await syncVaultQuiet())) {
    app.set({ sheet: { kind: "rt_unlock", ids } });
    return;
  }
  try {
    const r = await api.exportRt(ids);
    await copyText(r.content);
    toast.ok(r.count === 1 ? "已复制该号的 RTjson" : `已复制 ${r.count} 个号的 RTjson`);
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) {
      setVault(false);
      app.set({ sheet: { kind: "rt_unlock", ids } });
      return;
    }
    toast.err(errText(e));
  }
}
/** 给定任意车头或本地子号 ID，返回该家庭组在本库内的完整整车账号 ID 列表（车头 + 所有在库子号）。 */
export function familyGroupIdsOf(s: AppState, accountId: number): number[] {
  const topo = familyTopology(s);
  let mgrId = accountId;
  const linkedMgr = topo.managerOfId.get(accountId);
  if (linkedMgr?.manager) {
    mgrId = linkedMgr.manager.id;
  }
  const children = topo.childrenOfManagerId.get(mgrId) ?? [];
  const ids = [mgrId];
  for (const item of children) {
    if (item.account && !ids.includes(item.account.id)) {
      ids.push(item.account.id);
    }
  }
  return ids;
}

export const EVENTS_CHANGED_TOPIC = "gam-events-changed";

export function notifyEventsChanged() {
  window.dispatchEvent(new Event(EVENTS_CHANGED_TOPIC));
}

export async function switchClient(a: Account, target: ClientTarget) {
  if (app.get().switching) return;
  app.set({ switching: target });
  try {
    const r = await api.switchTo(a.id, target);
    await loadClients();
    notifyEventsChanged();
    const name = CLIENTS[target].short;
    flashDone(a.id);
    if (r.warning) toast.err(`${name} 已切到 ${r.email}，但${r.warning}`);
    else toast.ok(`${name} 已切到 ${r.email}`);
  } catch (e) {
    toast.err(errText(e));
  } finally {
    app.set({ switching: null });
  }
}

function refreshSandboxStateLater() {
  setTimeout(() => {
    void loadSandboxes();
    void reloadAccountsQuiet();
  }, 900);
}

export async function createSandboxSlot(accountId: number, cloneFromMain: boolean, name?: string): Promise<SandboxSlot | null> {
  if (app.get().openingSandbox || app.get().busySandboxSlotId !== null) return null;
  app.set({ openingSandbox: { id: accountId, kind: cloneFromMain ? "ide-clone" : "ide" } });
  try {
    const r = await api.createSandbox({ name, account_id: accountId, clone_from_main: cloneFromMain, open: true });
    flashDone(accountId);
    notifyEventsChanged();
    await loadSandboxes();
    refreshSandboxStateLater();
    if (cloneFromMain) {
      const counts = `克隆 ${r.cloned_conversations} 个对话、${r.cloned_brains} 个 brain`;
      if (r.warning) toast.info(`已创建「${r.slot.name}」并启动（${counts}；提示：${r.warning}）`);
      else toast.ok(`已${counts}并打开「${r.slot.name}」（后续可直接在沙盒内切号共享对话）`);
    } else {
      toast.ok(`已新建「${r.slot.name}」并用 ${r.slot.email} 打开`);
    }
    return r.slot;
  } catch (e) {
    toast.err(errText(e));
    return null;
  } finally {
    app.set({ openingSandbox: null });
  }
}

export async function launchSandboxSlot(slotId: number) {
  if (app.get().busySandboxSlotId !== null) return;
  app.set({ busySandboxSlotId: slotId });
  try {
    const slot = await api.launchSandbox(slotId);
    if (slot.account_id) flashDone(slot.account_id);
    notifyEventsChanged();
    await loadSandboxes();
    refreshSandboxStateLater();
    toast.ok(slot.running ? `已唤起「${slot.name}」窗口` : `已启动「${slot.name}」（${slot.email}）`);
  } catch (e) {
    toast.err(errText(e));
  } finally {
    app.set({ busySandboxSlotId: null });
  }
}

export async function switchSandboxSlotAccount(slotId: number, opts: { accountId?: number; next?: boolean }) {
  if (app.get().busySandboxSlotId !== null) return;
  app.set({ busySandboxSlotId: slotId });
  try {
    const r = await api.switchSandbox(slotId, { account_id: opts.accountId, next: opts.next });
    if (r.slot.account_id) flashDone(r.slot.account_id);
    notifyEventsChanged();
    await loadSandboxes();
    refreshSandboxStateLater();
    if (r.warning) toast.info(`「${r.slot.name}」已切为 ${r.slot.email}（保留全部对话），但${r.warning}`);
    else toast.ok(`「${r.slot.name}」已切为 ${r.slot.email}（保留全部历史对话）`);
  } catch (e) {
    toast.err(errText(e));
  } finally {
    app.set({ busySandboxSlotId: null });
  }
}

export async function syncSandboxSlotFromMain(slotId: number, restart: boolean) {
  if (app.get().busySandboxSlotId !== null) return;
  app.set({ busySandboxSlotId: slotId });
  try {
    const r = await api.syncSandboxMain(slotId, restart);
    notifyEventsChanged();
    await loadSandboxes();
    refreshSandboxStateLater();
    const counts = `同步 ${r.cloned_conversations} 个对话、${r.cloned_brains} 个 brain`;
    if (r.warning) toast.info(`「${r.slot.name}」已${counts}（提示：${r.warning}）`);
    else toast.ok(`「${r.slot.name}」已增量${counts}`);
  } catch (e) {
    toast.err(errText(e));
  } finally {
    app.set({ busySandboxSlotId: null });
  }
}

export async function renameSandboxSlot(slotId: number, name: string): Promise<boolean> {
  try {
    await api.renameSandbox(slotId, name);
    await loadSandboxes();
    toast.ok(`沙盒已重命名为「${name.trim()}」`);
    return true;
  } catch (e) {
    toast.err(errText(e));
    return false;
  }
}

export async function removeSandboxSlot(slotId: number) {
  if (app.get().busySandboxSlotId !== null) return;
  app.set({ busySandboxSlotId: slotId });
  try {
    await api.deleteSandbox(slotId);
    notifyEventsChanged();
    await Promise.all([loadSandboxes(), reloadAccountsQuiet()]);
    toast.ok("已删除该沙盒并释放目录空间");
  } catch (e) {
    toast.err(errText(e));
  } finally {
    app.set({ busySandboxSlotId: null });
  }
}

export async function openIdeSandbox(a: Account) {
  const existing = app.get().sandboxes.find((s) => s.account_id === a.id);
  if (existing) {
    await launchSandboxSlot(existing.id);
    return;
  }
  await createSandboxSlot(a.id, false);
}

export async function openIdeSandboxClone(a: Account) {
  await createSandboxSlot(a.id, true);
}

export async function openWslSandbox(a: Account) {
  if (app.get().openingSandbox) return;
  app.set({ openingSandbox: { id: a.id, kind: "wsl" } });
  try {
    const r = await api.openWslSandbox(a.id);
    flashDone(a.id);
    notifyEventsChanged();
    setTimeout(() => void reloadAccountsQuiet(), 1500);
    toast.ok(`已为 ${r.email} 打开独立沙盒 WSL agy 终端`);
  } catch (e) {
    toast.err(errText(e));
  } finally {
    app.set({ openingSandbox: null });
  }
}

export async function cleanIdleSandboxCache() {
  const r = await api.cleanSandboxCache();
  const mb = (r.freed_bytes / (1024 * 1024)).toFixed(1);
  if (r.cleaned_boxes > 0) {
    toast.ok(`已清理 ${r.cleaned_boxes} 个闲置沙盒缓存，释放 ${mb} MB${r.skipped_running ? `（已跳过 ${r.skipped_running} 个正在运行的沙盒）` : ""}`);
  } else if (r.skipped_running > 0) {
    toast.info(`当前 ${r.skipped_running} 个沙盒正在运行，未清理缓存（关闭沙盒窗口后可清理）`);
  } else {
    toast.info("暂无需要清理的沙盒缓存");
  }
  return r;
}

/* ───────── 列表多选与批量操作 ───────── */

export function clearMultiSelection() {
  app.set({ multiMode: false, checkedIds: [], anchorId: 0 });
}

export function selectAllDisplayed() {
  const s = app.get();
  const ids = displayRows(s).map((r) => r.a.id);
  if (!ids.length) return;
  const allOn = ids.every((id) => s.checkedIds.includes(id));
  if (allOn) {
    const drop = new Set(ids);
    app.set({ multiMode: false, checkedIds: s.checkedIds.filter((id) => !drop.has(id)) });
  } else {
    app.set({ multiMode: false, checkedIds: [...new Set([...s.checkedIds, ...ids])] });
  }
}

export function toggleCheckedId(id: number, shift = false) {
  const s = app.get();
  if (shift && s.anchorId) {
    const rows = displayRows(s);
    const i1 = rows.findIndex((r) => r.a.id === s.anchorId);
    const i2 = rows.findIndex((r) => r.a.id === id);
    if (i1 >= 0 && i2 >= 0) {
      const [lo, hi] = i1 <= i2 ? [i1, i2] : [i2, i1];
      const rangeIds = rows.slice(lo, hi + 1).map((r) => r.a.id);
      const merged = [...new Set([...s.checkedIds, ...rangeIds])];
      app.set({ multiMode: false, checkedIds: merged, anchorId: id, selectedId: s.selectedId || id, unlockFor: null });
      return;
    }
  }
  const has = s.checkedIds.includes(id);
  const next = has ? s.checkedIds.filter((x) => x !== id) : [...s.checkedIds, id];
  app.set({
    multiMode: false,
    checkedIds: next,
    anchorId: id,
    selectedId: s.selectedId || id,
    unlockFor: null,
  });
}

export function handleListRowClick(id: number, mod: boolean, shift: boolean) {
  const s = app.get();
  if (shift) {
    const rows = displayRows(s);
    const anchor = s.anchorId || s.selectedId || id;
    const i1 = rows.findIndex((r) => r.a.id === anchor);
    const i2 = rows.findIndex((r) => r.a.id === id);
    if (i1 >= 0 && i2 >= 0) {
      const [lo, hi] = i1 <= i2 ? [i1, i2] : [i2, i1];
      const rangeIds = rows.slice(lo, hi + 1).map((r) => r.a.id);
      const merged = mod ? [...new Set([...s.checkedIds, ...rangeIds])] : [...new Set([...s.checkedIds, ...rangeIds])];
      app.set({ multiMode: false, checkedIds: merged, anchorId: id, selectedId: id, unlockFor: null });
      return;
    }
  }
  if (mod) {
    const has = s.checkedIds.includes(id);
    const next = has ? s.checkedIds.filter((x) => x !== id) : [...s.checkedIds, id];
    app.set({ multiMode: false, checkedIds: next, anchorId: id, selectedId: id, unlockFor: null });
    return;
  }
  select(id);
  app.set({ anchorId: id });
}

export async function batchModifyTags(ids: number[], addTags: string[], removeTags: string[]) {
  const r = await api.batchAccounts({ ids, action: "tags", add_tags: addTags, remove_tags: removeTags });
  app.set({ accounts: r.accounts });
  toast.ok(r.affected > 0 ? `已更新 ${r.affected} 个账号的标签` : "所选账号标签无变化");
}

export async function batchModifyProxy(ids: number[], proxy: string) {
  const r = await api.batchAccounts({ ids, action: "proxy", proxy });
  app.set({ accounts: r.accounts });
  toast.ok(proxy.trim() ? `已为 ${r.affected} 个账号设置独立代理` : `已清空 ${r.affected} 个账号的独立代理（改走默认代理）`);
}

export async function batchRemoveAccounts(ids: number[]) {
  const r = await api.batchAccounts({ ids, action: "delete" });
  const removed = new Set(ids);
  app.set((s) => ({
    accounts: r.accounts,
    checkedIds: s.checkedIds.filter((x) => !removed.has(x)),
    multiMode: false,
    selectedId: removed.has(s.selectedId) ? 0 : s.selectedId,
  }));
  loadTotp();
  toast.ok(`已批量移出 ${r.affected} 个账号`);
}

export async function batchRefreshSelectedQuota(ids: number[]) {
  const s = app.get();
  const authedIds = ids.filter((id) => s.accounts.some((a) => a.id === id && a.has_token));
  if (!authedIds.length) {
    toast.info("所选账号里还没有完成授权的号");
    return;
  }
  app.set((prev) => ({ refreshingIds: [...new Set([...prev.refreshingIds, ...authedIds])] }));
  try {
    const accounts = await api.refreshQuota(authedIds);
    app.set({ accounts });
    toast.ok(`已刷新 ${authedIds.length} 个所选账号的额度`);
  } catch (e) {
    toast.err(errText(e));
  } finally {
    const doneSet = new Set(authedIds);
    app.set((prev) => ({ refreshingIds: prev.refreshingIds.filter((x) => !doneSet.has(x)) }));
  }
}

export async function batchRefreshSelectedPerks(ids: number[]) {
  const s = app.get();
  const syncableIds = ids.filter((id) => s.accounts.some((a) => a.id === id && !a.chrome_profile));
  if (!syncableIds.length) {
    toast.info("所选账号里没有使用独立浏览器的号");
    return;
  }
  app.set((prev) => ({ syncingPerksIds: [...new Set([...prev.syncingPerksIds, ...syncableIds])] }));
  try {
    const accounts = await api.refreshAllPerks(syncableIds);
    app.set({ accounts });
    toast.ok(`已同步 ${syncableIds.length} 个所选账号的会员与家庭组权益`);
  } catch (e) {
    toast.err(errText(e));
  } finally {
    const doneSet = new Set(syncableIds);
    app.set((prev) => ({ syncingPerksIds: prev.syncingPerksIds.filter((x) => !doneSet.has(x)) }));
  }
}

function formatPoolSummary(a: Account, pool: Pool, label: string, nowMs: number): string {
  const groups = a.quota?.groups;
  if (!groups?.length) return `${label} —`;
  let minFrac: number | null = null;
  let soonestReset = "";
  let soonestMs = Number.POSITIVE_INFINITY;
  for (const g of groups) {
    if (poolOf(g.display_name) !== pool) continue;
    for (const b of g.buckets || []) {
      minFrac = minFrac === null ? b.remaining_fraction : Math.min(minFrac, b.remaining_fraction);
      if (b.reset_time) {
        const ts = Date.parse(b.reset_time);
        if (Number.isFinite(ts) && ts < soonestMs) {
          soonestMs = ts;
          soonestReset = b.reset_time;
        }
      }
    }
  }
  if (minFrac === null) return `${label} —`;
  const pctStr = `${pct(minFrac)}%`;
  const resetStr = soonestReset ? fmtCountdown(soonestReset, nowMs) : "";
  return resetStr ? `${label} ${pctStr}（${resetStr}重置）` : `${label} ${pctStr}`;
}

function formatAccountSummaryLine(a: Account, nowMs: number): string {
  const tier = tierLabel(effectiveTier(a)) || "未识别";
  const quotaText = a.service_disabled
    ? "服务已停用"
    : !a.has_token
      ? "未授权"
      : `${formatPoolSummary(a, "gemini", "Gemini", nowMs)} / ${formatPoolSummary(a, "claude", "Claude", nowMs)}`;
  const extras: string[] = [];
  if (a.perks?.flow_credits !== undefined) extras.push(`Flow ${fmtCompactNum(a.perks.flow_credits)}`);
  if (a.perks?.colab_cu !== undefined) extras.push(`Colab ${fmtCompactNum(a.perks.colab_cu)} CU`);
  const region = regionLabel(effectiveRegion(a));
  if (region) extras.push(region);
  const cols = [a.email, tier, quotaText];
  if (extras.length) cols.push(extras.join(" · "));
  return `- ${cols.join(" | ")}`;
}

/** 将当前多选账号汇总为脱敏 Markdown 摘要（绝不含密码、2FA、令牌与代理账密）并复制到剪贴板。 */
export async function copySelectedSummary(): Promise<boolean> {
  const s = app.get();
  const checked = new Set(s.checkedIds);
  const picked = displayRows(s)
    .map((r) => r.a)
    .filter((a) => checked.has(a.id));
  if (!picked.length) {
    toast.info("请先勾选需要复制摘要的账号");
    return false;
  }
  const nowMs = Date.now();
  const lines = [
    `### 账号摘要（共 ${picked.length} 个 · 已脱敏）`,
    ...picked.map((a) => formatAccountSummaryLine(a, nowMs)),
  ];
  try {
    await copyText(lines.join("\n"));
    toast.ok(`已复制 ${picked.length} 个账号的脱敏摘要`);
    return true;
  } catch (e) {
    toast.err(`复制失败：${errText(e)}`);
    return false;
  }
}

export async function switchNext(target: ClientTarget) {
  if (app.get().switching) return;
  app.set({ switching: target });
  try {
    const r = await api.switchNext(target);
    await Promise.all([loadClients(), reloadAccountsQuiet()]);
    notifyEventsChanged();
    const id = app.get().clients.find((c) => c.target === target)?.account_id;
    if (id) flashDone(id);
    const name = CLIENTS[target].short;
    if (r.warning) toast.err(`${name} 已切到 ${r.email}，但${r.warning}`);
    else toast.ok(`${name} 已切到 ${r.email}`);
  } catch (e) {
    const msg = errText(e);
    toast.err(msg.includes("没有可切换") ? "没有合适的备用号：要已授权、过了风控期、额度够" : msg);
  } finally {
    app.set({ switching: null });
  }
}

async function reloadAccountsQuiet() {
  try {
    app.set({ accounts: await api.accounts() });
  } catch {
    /* 忽略 */
  }
}

/** 某个号此刻被哪些客户端登录着。 */
export function clientsOf(s: AppState, id: number): ClientStatus[] {
  return s.clients.filter((c) => c.account_id === id);
}

export const CLIENTS: Record<ClientTarget, { short: string; name: string }> = {
  agy: { short: "CLI", name: "Antigravity CLI" },
  wsl: { short: "WSL", name: "WSL CLI" },
  ide: { short: "IDE", name: "Antigravity IDE" },
  classic: { short: "经典款", name: "Antigravity 经典款" },
};
export const clientName = (t: ClientTarget) => CLIENTS[t].name;

/* ───────── 选择与筛选 ───────── */

export function select(id: number) {
  if (app.get().selectedId !== id) app.set({ selectedId: id, unlockFor: null });
}

/** 跨家庭组认亲互跳：若目标账号被当前筛选或树折叠隐藏，自动展开并放开筛选精准定位。 */
export function jumpToAccount(id: number) {
  const s = app.get();
  if (displayRows(s).some((r) => r.a.id === id)) {
    app.set({ selectedId: id, unlockFor: null });
  } else {
    app.set({
      filter: "all",
      scope: "all",
      tag: "",
      query: "",
      collapsedFamilies: [],
      selectedId: id,
      unlockFor: null,
    });
  }
  flashDone(id);
}

export function setFilter(filter: Filter) {
  app.set({ filter });
}

export function moveSelection(delta: number) {
  const s = app.get();
  const rows = displayRows(s);
  if (!rows.length) return;
  const i = rows.findIndex((r) => r.a.id === s.selectedId);
  const next = i < 0 ? (delta > 0 ? 0 : rows.length - 1) : Math.max(0, Math.min(rows.length - 1, i + delta));
  const id = rows[next].a.id;
  select(id);
  requestAnimationFrame(() => {
    document.querySelector<HTMLElement>(`[data-row="${id}"]`)?.focus({ preventScroll: true });
  });
}

/** 判断账号是否满足「切下个」的候选条件（与后端 nextScore 口径一致）。 */
export function isNextCandidate(a: Account, settings: Settings | null, currentId: number): boolean {
  if (a.service_disabled || !a.has_token || a.id === currentId || a.status === "risk") return false;
  if (!a.quota || !a.quota.groups?.length) return false;
  const pool = settings?.next_pool || "any";
  const need = (settings?.next_threshold ?? 10) / 100;
  let checked = 0;
  for (const g of a.quota.groups) {
    const isClaude = /claude|gpt/i.test(g.display_name);
    if (pool === "gemini" && isClaude) continue;
    if (pool === "claude" && !isClaude) continue;
    for (const b of g.buckets || []) {
      checked++;
      if (b.remaining_fraction < need) return false;
    }
  }
  return checked > 0;
}

/* ───────── Colab A100 安全辅助工作台 ───────── */

export async function loadColabBookmarks() {
  try {
    const items = await api.listColabBookmarks();
    app.set({ colabBookmarks: Array.isArray(items) ? items : [] });
  } catch (e) {
    console.warn("加载 Colab 书签失败:", e);
  }
}

export async function createColabBookmark(input: ColabBookmarkInput): Promise<ColabBookmark | null> {
  try {
    const created = await api.createColabBookmark(input);
    app.set((s) => ({ colabBookmarks: [created, ...s.colabBookmarks] }));
    toast.ok(`已保存书签「${created.name}」`);
    return created;
  } catch (e) {
    toast.err(errText(e));
    return null;
  }
}

export async function updateColabBookmark(id: number, input: ColabBookmarkInput): Promise<ColabBookmark | null> {
  try {
    const saved = await api.updateColabBookmark(id, input);
    app.set((s) => ({ colabBookmarks: s.colabBookmarks.map((b) => (b.id === id ? saved : b)) }));
    toast.ok(`已更新书签「${saved.name}」`);
    return saved;
  } catch (e) {
    toast.err(errText(e));
    return null;
  }
}

export async function deleteColabBookmark(id: number, name: string): Promise<boolean> {
  try {
    await api.deleteColabBookmark(id);
    app.set((s) => ({ colabBookmarks: s.colabBookmarks.filter((b) => b.id !== id) }));
    toast.ok(`已删除书签「${name}」`);
    return true;
  } catch (e) {
    toast.err(errText(e));
    return false;
  }
}

export async function openAccountColab(a: Account, req: ColabOpenRequest = {}, label?: string): Promise<boolean> {
  try {
    const res = await api.openAccountColab(a.id, req);
    notifyEventsChanged();
    const targetText = label ? `「${label}」` : req.create_new ? "新建空白 Notebook" : "Colab";
    if (res.warning) toast.err(`已用 ${a.email} 打开${targetText}，但${res.warning}`);
    else toast.ok(`已用 ${a.email} 干净打开${targetText}`);
    return true;
  } catch (e) {
    toast.err(errText(e));
    return false;
  }
}

export async function refreshColabOne(a: Account): Promise<boolean> {
  if (app.get().refreshingColabIds.includes(a.id)) return false;
  app.set((s) => ({ refreshingColabIds: [...s.refreshingColabIds, a.id] }));
  try {
    const updated = await api.refreshAccountColab(a.id);
    replaceAccount(updated);
    notifyEventsChanged();
    flashDone(a.id);
    const cu = updated.perks?.colab_cu;
    toast.ok(cu !== undefined ? `${a.email} Colab 余额已更新：${cu} CU` : `${a.email} Colab 余额已更新`);
    return true;
  } catch (e) {
    toast.err(errText(e));
    return false;
  } finally {
    app.set((s) => ({ refreshingColabIds: s.refreshingColabIds.filter((x) => x !== a.id) }));
  }
}

export async function exportColabNotebook(req: ColabNotebookExportRequest) {
  try {
    const res = await api.exportColabNotebook(req);
    notifyEventsChanged();
    const tail = req.open_account_id ? "，并已干净打开 Colab（上传即可按预设卡型连接）" : "，已定位文件所在目录";
    if (res.warning) toast.err(`已生成 ${res.filename}，但${res.warning}`);
    else toast.ok(`已生成 ${res.filename}（${res.gpu}${res.high_ram ? " · 高内存" : ""}）${tail}`);
    return res;
  } catch (e) {
    toast.err(errText(e));
    return null;
  }
}

const ACTIVE_COLAB_STATUSES = new Set<ColabSessionStatus>([
  "starting", "hunting", "executing", "running", "reconnecting", "stopping",
]);
const COLAB_POLL_FAST_MS = 1500;
const COLAB_POLL_MS = 3000;
const COLAB_AUTH_WAIT_MS = 5 * 60 * 1000;

export function isColabSessionActive(s?: ColabSessionView | null): boolean {
  return Boolean(s && ACTIVE_COLAB_STATUSES.has(s.status));
}

let colabPollTimer: ReturnType<typeof setInterval> | null = null;
let colabPollIntervalMs = 0;
const colabAuthDeadlines = new Map<number, number>();

function upsertColabSessionInStore(session: ColabSessionView) {
  app.set((s) => {
    const exists = s.colabSessions.some((x) => x.account_id === session.account_id);
    const next = exists
      ? s.colabSessions.map((x) => (x.account_id === session.account_id ? session : x))
      : [session, ...s.colabSessions];
    return { colabSessions: next };
  });
}

function isStandaloneColabView(): boolean {
  return typeof location !== "undefined" && new URLSearchParams(location.search).get("view") === "colab";
}

function syncColabPollingTimer() {
  const s = app.get();
  const sheetOpen = s.sheet?.kind === "colab_notebook" || isStandaloneColabView();
  const hasActive = s.colabSessions.some(isColabSessionActive);
  const hasExecuting = s.colabSessions.some((x) => x.status === "executing" || Boolean(x.active_cell_id));
  const hasBusyExternal = s.colabSessions.some((x) =>
    x.workload?.notebooks?.some((n) => n.execution_state.toLowerCase() === "busy"),
  );
  const need = s.colabPopoverOpen || sheetOpen || hasActive || s.awaitingColabAuthIds.length > 0;
  const targetMs = !need ? 0 : hasExecuting || (sheetOpen && (hasActive || hasBusyExternal)) ? COLAB_POLL_FAST_MS : COLAB_POLL_MS;
  if (targetMs === colabPollIntervalMs) return;
  if (colabPollTimer) {
    clearInterval(colabPollTimer);
    colabPollTimer = null;
  }
  colabPollIntervalMs = targetMs;
  if (targetMs > 0) {
    colabPollTimer = setInterval(() => {
      if (document.visibilityState === "visible") void pollColabState();
    }, targetMs);
  }
}

async function pollColabState() {
  const awaiting = app.get().awaitingColabAuthIds;
  await loadColabSessions();
  if (awaiting.length > 0) {
    await checkAwaitingColabAuth(awaiting);
  }
  if (app.get().colabSessions.some(isColabSessionActive)) {
    await reloadAccountsQuiet();
  }
  syncColabPollingTimer();
}

async function checkAwaitingColabAuth(awaiting: readonly number[]) {
  const nowMs = Date.now();
  try {
    const accounts = await api.accounts();
    app.set({ accounts });
    const doneIds: number[] = [];
    for (const id of awaiting) {
      const acc = accounts.find((x) => x.id === id);
      const expired = (colabAuthDeadlines.get(id) ?? 0) < nowMs;
      if (acc?.has_colab_auth) {
        doneIds.push(id);
        colabAuthDeadlines.delete(id);
        flashDone(id);
        toast.ok(`${acc.email} Colab 官方授权已完成`);
      } else if (expired) {
        doneIds.push(id);
        colabAuthDeadlines.delete(id);
      }
    }
    if (doneIds.length > 0) {
      app.set((s) => ({ awaitingColabAuthIds: s.awaitingColabAuthIds.filter((id) => !doneIds.includes(id)) }));
    }
  } catch (e) {
    console.warn("轮询 Colab 授权状态失败:", e);
  }
}

export function setColabPopoverOpen(open: boolean) {
  app.set({ colabPopoverOpen: open });
  if (open) void loadColabSessions();
  syncColabPollingTimer();
}

const COLAB_LAST_ACCOUNT_KEY = "gam-colab-last-account";

export function getLastColabAccountId(): number {
  try {
    const raw = localStorage.getItem(COLAB_LAST_ACCOUNT_KEY);
    const n = raw ? Number.parseInt(raw, 10) : 0;
    return Number.isFinite(n) && n > 0 ? n : 0;
  } catch {
    return 0;
  }
}

export function setLastColabAccountId(accountId: number) {
  if (!Number.isFinite(accountId) || accountId <= 0) return;
  try {
    localStorage.setItem(COLAB_LAST_ACCOUNT_KEY, String(accountId));
  } catch (e) {
    console.warn("保存最近 Colab 工作台账号失败:", e);
  }
}

export function pickPreferredColabAccount(
  accounts: readonly Account[],
  sessions: readonly ColabSessionView[],
  explicitId = 0,
  selectedId = 0,
): Account | null {
  const valid = (id: number) => (id > 0 ? accounts.find((a) => a.id === id && !a.service_disabled) ?? null : null);
  const direct = valid(explicitId);
  if (direct) return direct;
  const active = sessions.find(isColabSessionActive);
  if (active) {
    const hit = valid(active.account_id);
    if (hit) return hit;
  }
  const last = valid(getLastColabAccountId());
  if (last) return last;
  const saved = sessions.find((s) => (s.cells?.length ?? 0) > 0 || Boolean(s.startup_code?.trim()));
  if (saved) {
    const hit = valid(saved.account_id);
    if (hit) return hit;
  }
  return pickBestColabAccount(accounts, selectedId, "A100");
}

export async function loadColabSessions() {
  try {
    const items = await api.listColabSessions();
    app.set({ colabSessions: Array.isArray(items) ? items : [], colabSessionsLoaded: true });
    syncColabPollingTimer();
  } catch (e) {
    app.set({ colabSessionsLoaded: true });
    console.warn("加载 Colab 托管会话失败:", e);
  }
}

function trackColabAuthWait(accountId: number) {
  colabAuthDeadlines.set(accountId, Date.now() + COLAB_AUTH_WAIT_MS);
  app.set((s) => ({
    awaitingColabAuthIds: s.awaitingColabAuthIds.includes(accountId)
      ? s.awaitingColabAuthIds
      : [...s.awaitingColabAuthIds, accountId],
  }));
  syncColabPollingTimer();
}

export async function authorizeColabAccount(a: Account): Promise<boolean> {
  try {
    const res = await api.authorizeAccountColab(a.id);
    trackColabAuthWait(a.id);
    launched(res, `已在 ${a.email} 的独立浏览器打开 Colab 授权页`);
    return true;
  } catch (e) {
    toast.err(errText(e));
    return false;
  }
}

export async function startColabSession(req: ColabSessionStartRequest) {
  try {
    setLastColabAccountId(req.account_id);
    const res = await api.startColabSession(req);
    upsertColabSessionInStore(res.session);
    notifyEventsChanged();
    if (res.needs_auth) {
      trackColabAuthWait(req.account_id);
      launched(res, "请在独立浏览器完成 1 次 Colab 授权，通过后将自动开卡并执行");
    } else {
      syncColabPollingTimer();
      toast.ok(
        req.force_new
          ? `正在同号另开全新 ${req.gpu} 实例（抢到后待命，不自动跑单元格）`
          : req.connect_only
            ? `正在连接 ${req.gpu} 实例（就绪后可手动点单元格运行）`
            : `已启动 ${req.gpu} 自动托管任务（单号模式）`,
      );
    }
    return res;
  } catch (e) {
    toast.err(errText(e));
    return null;
  }
}

export async function stopColabSession(accountId: number, keepRuntime = false) {
  try {
    const view = await api.stopColabSession(accountId, keepRuntime);
    upsertColabSessionInStore(view);
    notifyEventsChanged();
    await reloadAccountsQuiet();
    syncColabPollingTimer();
    toast.ok(keepRuntime ? "已停止本地托管（保留云端实例）" : "已停止任务并销毁云端 GPU 实例，停止扣费");
    return view;
  } catch (e) {
    toast.err(errText(e));
    return null;
  }
}

export async function execColabSession(accountId: number, code: string) {
  try {
    const view = await api.execColabSession(accountId, code);
    upsertColabSessionInStore(view);
    syncColabPollingTimer();
    return view;
  } catch (e) {
    toast.err(errText(e));
    return null;
  }
}

export async function openColabSessionBrowser(accountId: number, endpoint?: string) {
  try {
    const res = await api.openColabSessionBrowser(accountId, endpoint);
    notifyEventsChanged();
    launched(res, "已用独立浏览器直连当前运行中的云端 GPU 实例");
    return true;
  } catch (e) {
    toast.err(errText(e));
    return false;
  }
}

export async function releaseColabRuntimeEndpoint(accountId: number, endpoint: string) {
  try {
    const view = await api.releaseColabRuntimeEndpoint(accountId, endpoint);
    upsertColabSessionInStore(view);
    notifyEventsChanged();
    await reloadAccountsQuiet();
    syncColabPollingTimer();
    toast.ok("已单独释放旧实例并停表");
    return view;
  } catch (e) {
    toast.err(errText(e));
    return null;
  }
}

export async function switchColabRuntimeEndpoint(accountId: number, endpoint: string) {
  try {
    setLastColabAccountId(accountId);
    const view = await api.switchColabRuntimeEndpoint(accountId, endpoint);
    upsertColabSessionInStore(view);
    notifyEventsChanged();
    syncColabPollingTimer();
    toast.ok(`已将下方单元格绑定到实例 ${endpoint}`);
    return view;
  } catch (e) {
    toast.err(errText(e));
    return null;
  }
}

export async function submitColabSessionInput(accountId: number, value: string) {
  try {
    const view = await api.submitColabSessionInput(accountId, value);
    upsertColabSessionInStore(view);
    syncColabPollingTimer();
    return view;
  } catch (e) {
    toast.err(errText(e));
    return null;
  }
}

export async function deleteColabSession(accountId: number) {
  try {
    await api.deleteColabSession(accountId);
    app.set((s) => ({ colabSessions: s.colabSessions.filter((x) => x.account_id !== accountId) }));
    syncColabPollingTimer();
    toast.ok("已移除托管配置");
    return true;
  } catch (e) {
    toast.err(errText(e));
    return false;
  }
}

export function openColabNotebookSheet(accountId?: number, initialFile?: File) {
  app.set({ palette: false, sheet: { kind: "colab_notebook", accountId, initialFile } });
  void loadColabSessions();
  syncColabPollingTimer();
}

/** 打开独立原生窗口版 Colab 多单元格 Notebook 工作台（浏览器开发模式回退独立浏览器窗口或内嵌工作台）。 */
export async function openColabWorkspace(accountId?: number) {
  app.set({ palette: false });
  if (isStandaloneColabView()) {
    if (accountId && window.gamColabSelect) window.gamColabSelect(accountId);
    return;
  }
  try {
    const res = await api.showColabWindow(accountId);
    if (res.native) {
      if (app.get().sheet?.kind === "colab_notebook") closeColabNotebookSheet();
      return;
    }
  } catch (e) {
    console.warn("唤起原生 Colab 独立窗口失败，回退网页独立窗口:", e);
  }
  const url = accountId ? `/?view=colab&account=${accountId}` : "/?view=colab";
  const popup = window.open(url, "gam-colab-studio", "width=1120,height=800,resizable=yes,scrollbars=yes");
  if (!popup) openColabNotebookSheet(accountId);
}

export function closeColabNotebookSheet() {
  app.set({ sheet: null });
  syncColabPollingTimer();
}

export async function saveColabCells(accountId: number, req: ColabSaveCellsRequest, silent = false) {
  try {
    setLastColabAccountId(accountId);
    const view = await api.saveColabCells(accountId, req);
    upsertColabSessionInStore(view);
    if (!silent) toast.ok("Notebook 单元格已保存");
    return view;
  } catch (e) {
    toast.err(errText(e));
    return null;
  }
}

export async function runColabCell(accountId: number, req: ColabRunCellRequest) {
  try {
    setLastColabAccountId(accountId);
    const res = await api.runColabCell(accountId, req);
    upsertColabSessionInStore(res.session);
    notifyEventsChanged();
    if (res.needs_auth) {
      trackColabAuthWait(accountId);
      launched(res, "请在独立浏览器完成 1 次 Colab 授权，通过后将自动开卡并运行");
    } else {
      syncColabPollingTimer();
    }
    return res;
  } catch (e) {
    toast.err(errText(e));
    return null;
  }
}

export async function interruptColabSession(accountId: number) {
  try {
    const view = await api.interruptColabSession(accountId);
    upsertColabSessionInStore(view);
    syncColabPollingTimer();
    toast.info("已发送中断信号（保留当前云端 GPU 实例）");
    return view;
  } catch (e) {
    toast.err(errText(e));
    return null;
  }
}

export async function inspectColabRuntime(accountId: number, silent = false) {
  try {
    const res = await api.inspectColabSession(accountId);
    if (res.session) upsertColabSessionInStore(res.session);
    await reloadAccountsQuiet();
    if (!silent) {
      if (res.has_runtime) toast.ok("已刷新云端实例运行实况");
      else toast.info("该账号云端当前没有运行中的 GPU 实例");
    }
    return res;
  } catch (e) {
    if (!silent) toast.err(errText(e));
    else console.warn("探测 Colab 云端实例实况失败:", e);
    return null;
  }
}
