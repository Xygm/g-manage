import type {
  Account, AccountEvent, AccountInput, AppInfo, BatchRequest, BatchResponse, ChromeProfile, ClientStatus, ClientTarget,
  CloneSandboxResult, ColabBookmark, ColabBookmarkInput, ColabNotebookExportRequest, ColabNotebookExportResponse,
  ColabOpenRequest, ColabRunCellRequest, ColabSaveCellsRequest, ColabSessionStartRequest, ColabSessionStartResponse,
  ColabSessionView, ImportItem, ImportResult,
  OpenTarget, PerksPatch, ProxyProbeResult, RestoreResult, RtExportResponse,
  SandboxCacheCleanResult, SandboxLaunchResult, SandboxSlot, SandboxSlotCreateResult, SandboxSlotSwitchResult,
  ServiceCheckResponse, Settings, SettingsResponse,
  ShareConflictMode, ShareExportRequest, ShareExportResponse, SharePreviewResponse, SwitchResult, TotpResponse, UIPrefs,
} from "./types";

export class ApiError extends Error {
  status: number;
  constructor(message: string, status: number) {
    super(message);
    this.status = status;
  }
}

async function request<T>(
  method: string,
  path: string,
  body?: unknown,
  opts?: boolean | { keepalive?: boolean; signal?: AbortSignal },
): Promise<T> {
  const keepalive = typeof opts === "boolean" ? opts : Boolean(opts?.keepalive);
  const signal = typeof opts === "object" ? opts?.signal : undefined;
  const headers: Record<string, string> = { "X-Requested-With": "gam" };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  let res: Response;
  try {
    res = await fetch(path, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      keepalive,
      signal,
    });
  } catch (err) {
    if (err instanceof DOMException && err.name === "AbortError") throw err;
    throw new ApiError("连不上程序内核，请确认程序还在运行", 0);
  }
  const text = await res.text();
  let data: unknown = null;
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = { error: text.trim() };
    }
  }
  if (!res.ok) {
    const e = data && typeof data === "object" && "error" in data ? String((data as { error: unknown }).error) : "";
    const msg = e || `${res.status} ${res.statusText}`;
    throw new ApiError(msg, res.status);
  }
  return data as T;
}

const enc = encodeURIComponent;

// 仅开发预览：?demo 时假装能切号，并给出三个假客户端，方便看切号相关界面。
const DEMO = import.meta.env.DEV && new URLSearchParams(location.search).has("demo");
const demoClients: ClientStatus[] = [
  { target: "agy", label: "CLI", installed: true, running: true, account_id: 1, email: "", has_backup: false },
  { target: "wsl", label: "WSL", installed: true, running: false, account_id: 0, email: "", has_backup: false },
  { target: "ide", label: "IDE", installed: true, running: true, account_id: 2, email: "", has_backup: true },
  { target: "classic", label: "经典款", installed: false, running: false, account_id: 0, email: "", has_backup: false },
];

export const api = {
  app: async (): Promise<AppInfo> => {
    try {
      const info = await request<AppInfo>("GET", "/api/app");
      return DEMO ? { ...info, capabilities: { ...info.capabilities, switch_clients: true, ide_sandbox: true, wsl_sandbox: true } } : info;
    } catch {
      // 旧内核没有这个接口：按 Windows 能力兜底。
      return {
        platform: "windows",
        os_user: "",
        capabilities: { switch_clients: true, ide_sandbox: true, wsl_sandbox: false, chrome_password_sync: true, os_unlock: true, tray: true },
      };
    }
  },
  accounts: () => request<Account[]>("GET", "/api/accounts"),
  createAccount: (b: AccountInput) => request<Account>("POST", "/api/accounts", b),
  batchAccounts: (b: BatchRequest) => request<BatchResponse>("POST", "/api/accounts/batch", b),
  updateAccount: (id: number, b: AccountInput) => request<Account>("PUT", `/api/accounts/${id}`, b),
  importAccounts: (items: ImportItem[]) => request<{ results: ImportResult[] }>("POST", "/api/accounts/import", { items }),
  exportBackup: () => request<{ path: string; count: number }>("POST", "/api/backup/export"),
  restoreBackup: (backup: unknown) => request<RestoreResult>("POST", "/api/backup/restore", backup),
  exportShare: (req: ShareExportRequest) => request<ShareExportResponse>("POST", "/api/share/export", req),
  exportRt: (ids: number[]) => request<RtExportResponse>("POST", "/api/accounts/export-rt", { ids }),
  previewShare: (raw: string, passphrase = "") => request<SharePreviewResponse>("POST", "/api/share/preview", { raw, passphrase }),
  importShare: (raw: string, opts: { passphrase?: string; emails?: string[]; mode: ShareConflictMode }) =>
    request<RestoreResult>("POST", "/api/share/import", { raw, ...opts }),
  deleteAccount: (id: number, keepalive = false) => request<void>("DELETE", `/api/accounts/${id}`, undefined, keepalive),
  setTags: (id: number, tags: string[]) => request<Account>("PUT", `/api/accounts/${id}/tags`, { tags }),
  patchPerks: (id: number, patch: PerksPatch) => request<Account>("PATCH", `/api/accounts/${id}/perks`, patch),
  refreshAccountPerks: (id: number) => request<Account>("POST", `/api/accounts/${id}/perks/refresh`),
  refreshAllPerks: (ids?: number[]) => request<Account[]>("POST", ids && ids.length ? `/api/perks/refresh?ids=${ids.join(",")}` : "/api/perks/refresh"),
  open: (id: number, target: OpenTarget) => request<{ warning: string }>("POST", `/api/accounts/${id}/open?target=${target}`),
  openUrl: (id: number, url: string) => request<{ warning: string }>("POST", `/api/accounts/${id}/open?url=${enc(url)}`),
  authorize: (id: number) => request<{ warning: string }>("POST", `/api/accounts/${id}/authorize`),
  markChanged: (id: number) => request<Account>("POST", `/api/accounts/${id}/password-changed`),
  refreshQuota: (ids?: number[]) => request<Account[]>("POST", ids && ids.length ? `/api/quota/refresh?ids=${ids.join(",")}` : "/api/quota/refresh"),
  appeal: (id: number) => request<{ warning: string }>("POST", `/api/accounts/${id}/appeal`),
  serviceCheck: (id: number, force = false) => request<ServiceCheckResponse>("POST", `/api/accounts/${id}/service-check${force ? "?force=1" : ""}`),
  chromeProfiles: () => request<{ user_data: string; profiles: ChromeProfile[] }>("GET", "/api/chrome-profiles"),
  importProfiles: (dirs: string[]) => request<{ added: number; existed: number }>("POST", "/api/chrome-profiles/import", { dirs }),
  detachChrome: () => request<{ converted: number }>("POST", "/api/accounts/detach-chrome"),
  detachAccountChrome: (id: number) => request<Account>("POST", `/api/accounts/${id}/detach-chrome`),
  revealPassword: (id: number) => request<{ password: string; previous_password: string; totp_secret: string }>("POST", `/api/accounts/${id}/reveal-password`),
  pwStart: (id: number, regenerate = false) => request<{ current_password: string; new_password: string }>("POST", `/api/accounts/${id}/password-change/start`, { regenerate }),
  pwConfirm: (id: number) => request<Account>("POST", `/api/accounts/${id}/password-change/confirm`),
  pwCancel: (id: number) => request<void>("POST", `/api/accounts/${id}/password-change/cancel`),
  totp: () => request<TotpResponse>("GET", "/api/totp"),
  vault: () => request<{ unlocked: boolean; user: string }>("GET", "/api/vault"),
  unlock: (password: string) => request<{ unlocked: boolean }>("POST", "/api/vault/unlock", { password }),
  lock: () => request<void>("POST", "/api/vault/lock"),
  settings: () => request<SettingsResponse>("GET", "/api/settings"),
  saveSettings: (s: Settings) => request<Settings>("PUT", "/api/settings", s),
  tagColor: (tag: string, color: string) => request<{ tag_colors: Record<string, string> }>("PUT", "/api/tag-colors", { tag, color }),
  clients: () => (DEMO ? Promise.resolve(demoClients) : request<ClientStatus[]>("GET", "/api/clients")),
  switchTo: (id: number, target: ClientTarget) => request<SwitchResult>("POST", `/api/accounts/${id}/switch?target=${target}`),
  openIdeSandbox: (id: number) => request<SandboxLaunchResult>("POST", `/api/accounts/${id}/sandbox/ide`),
  openIdeSandboxClone: (id: number) => request<CloneSandboxResult>("POST", `/api/accounts/${id}/sandbox/ide-clone`),
  openWslSandbox: (id: number) => request<SandboxLaunchResult>("POST", `/api/accounts/${id}/sandbox/wsl`),
  listSandboxes: () => request<SandboxSlot[]>("GET", "/api/sandboxes"),
  createSandbox: (req: { name?: string; account_id: number; clone_from_main: boolean; open?: boolean }) =>
    request<SandboxSlotCreateResult>("POST", "/api/sandboxes", req),
  renameSandbox: (id: number, name: string) => request<SandboxSlot>("PATCH", `/api/sandboxes/${id}`, { name }),
  launchSandbox: (id: number) => request<SandboxSlot>("POST", `/api/sandboxes/${id}/launch`),
  switchSandbox: (id: number, req: { account_id?: number; next?: boolean }) =>
    request<SandboxSlotSwitchResult>("POST", `/api/sandboxes/${id}/switch`, req),
  syncSandboxMain: (id: number, restart = false) =>
    request<SandboxSlotCreateResult>("POST", `/api/sandboxes/${id}/sync-main`, { restart }),
  deleteSandbox: (id: number) => request<{ ok: boolean }>("DELETE", `/api/sandboxes/${id}`),
  cleanSandboxCache: () => request<SandboxCacheCleanResult>("POST", "/api/sandboxes/clean-cache"),
  listColabBookmarks: () => request<ColabBookmark[]>("GET", "/api/colab/bookmarks"),
  createColabBookmark: (req: ColabBookmarkInput) => request<ColabBookmark>("POST", "/api/colab/bookmarks", req),
  updateColabBookmark: (id: number, req: ColabBookmarkInput) => request<ColabBookmark>("PUT", `/api/colab/bookmarks/${id}`, req),
  deleteColabBookmark: (id: number) => request<{ ok: boolean }>("DELETE", `/api/colab/bookmarks/${id}`),
  openAccountColab: (id: number, req: ColabOpenRequest = {}) =>
    request<{ url: string; warning?: string }>("POST", `/api/accounts/${id}/colab/open`, req),
  refreshAccountColab: (id: number) => request<Account>("POST", `/api/accounts/${id}/colab/refresh`),
  authorizeAccountColab: (id: number) => request<{ warning?: string }>("POST", `/api/accounts/${id}/colab/authorize`),
  exportColabNotebook: (req: ColabNotebookExportRequest) =>
    request<ColabNotebookExportResponse>("POST", "/api/colab/notebook/export", req),
  listColabSessions: () => request<ColabSessionView[]>("GET", "/api/colab/sessions"),
  startColabSession: (req: ColabSessionStartRequest) =>
    request<ColabSessionStartResponse>("POST", "/api/colab/sessions/start", req),
  saveColabCells: (accountId: number, req: ColabSaveCellsRequest) =>
    request<ColabSessionView>("PUT", `/api/colab/sessions/${accountId}/cells`, req),
  runColabCell: (accountId: number, req: ColabRunCellRequest) =>
    request<ColabSessionStartResponse>("POST", `/api/colab/sessions/${accountId}/run-cell`, req),
  interruptColabSession: (accountId: number) =>
    request<ColabSessionView>("POST", `/api/colab/sessions/${accountId}/interrupt`),
  stopColabSession: (accountId: number, keepRuntime = false) =>
    request<ColabSessionView>("POST", `/api/colab/sessions/${accountId}/stop`, { keep_runtime: keepRuntime }),
  execColabSession: (accountId: number, code: string) =>
    request<ColabSessionView>("POST", `/api/colab/sessions/${accountId}/exec`, { code }),
  inspectColabSession: (accountId: number) =>
    request<{ has_runtime: boolean; session: ColabSessionView }>("POST", `/api/colab/sessions/${accountId}/inspect`),
  switchColabRuntimeEndpoint: (accountId: number, endpoint: string) =>
    request<ColabSessionView>("POST", `/api/colab/sessions/${accountId}/switch-runtime`, { endpoint }),
  submitColabSessionInput: (accountId: number, value: string) =>
    request<ColabSessionView>("POST", `/api/colab/sessions/${accountId}/input`, { value }),
  openColabSessionBrowser: (accountId: number, endpoint?: string) =>
    request<{ url: string; warning?: string }>("POST", `/api/colab/sessions/${accountId}/open-browser`, endpoint ? { endpoint } : {}),
  releaseColabRuntimeEndpoint: (accountId: number, endpoint: string) =>
    request<ColabSessionView>("POST", `/api/colab/sessions/${accountId}/release-runtime`, { endpoint }),
  deleteColabSession: (accountId: number) =>
    request<{ ok: boolean }>("DELETE", `/api/colab/sessions/${accountId}`),
  probeProxy: (req: { proxy?: string; account_id?: number }) => request<ProxyProbeResult>("POST", "/api/proxy/probe", req),
  listEvents: (accountId?: number, limit?: number, signal?: AbortSignal) => {
    const params = new URLSearchParams();
    if (accountId && accountId > 0) params.set("account_id", String(accountId));
    if (limit && limit > 0) params.set("limit", String(limit));
    const qs = params.toString();
    return request<AccountEvent[]>("GET", qs ? `/api/events?${qs}` : "/api/events", undefined, { signal });
  },
  clearEvents: () => request<{ ok: boolean }>("DELETE", "/api/events"),
  switchNext: (target: ClientTarget) => request<SwitchResult>("POST", `/api/clients/${target}/next`),
  restoreFingerprint: (target: ClientTarget) => request<{ warning: string }>("POST", `/api/clients/${target}/restore-fingerprint`),
  uiPrefs: () => request<UIPrefs>("GET", "/api/ui-prefs"),
  saveUiPrefs: (p: UIPrefs) => request<UIPrefs>("PUT", "/api/ui-prefs", p),
  showMain: () => request<void>("POST", "/api/ui/show-main"),
  showColabWindow: (accountId?: number) =>
    request<{ native: boolean }>("POST", "/api/ui/show-colab", accountId ? { account_id: accountId } : {}),
  openFullDiskAccess: () => request<void>("POST", "/api/system/full-disk-access"),
  revealApp: () => request<void>("POST", "/api/system/reveal-app"),
};
