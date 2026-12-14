// 后端接口的数据结构（与 Go 里的 JSON 字段一一对应）。

export type AccountStatus = "risk" | "due" | "changed";

export interface QuotaBucket {
  window: string; // "weekly" | "5h"
  display_name?: string;
  remaining_fraction: number;
  reset_time: string;
}

export interface QuotaGroup {
  display_name: string;
  buckets: QuotaBucket[];
}

export interface QuotaInfo {
  tier: string;
  groups: QuotaGroup[];
}

export type OpenTarget =
  | "browser"
  | "mail"
  | "password"
  | "one"
  | "one_settings"
  | "subscriptions"
  | "flow"
  | "colab"
  | "benefits"
  | "family";

export type BillingState = "" | "auto_renew" | "cancelled" | "expired";
export type FamilyRole = "" | "none" | "manager" | "member";
export type FamilySeatStatus = "" | "joined" | "invited";

export interface FamilySeat {
  slot: number;
  email?: string;
  name?: string;
  status?: FamilySeatStatus;
  note?: string;
  expires_at?: string;
}

export interface FamilyRosterMember {
  role: "manager" | "member" | "invited";
  email?: string;
  name?: string;
  is_self?: boolean;
}

export interface AccountPerks {
  tier_override?: string;
  web_tier?: string;
  billing_state?: BillingState;
  renewal_date?: string;
  billing_source?: string;
  billing_manual?: boolean;
  flow_credits?: number;
  flow_next_grant_at?: string;
  colab_cu?: number;
  colab_burn_rate?: number;
  colab_active_runtimes?: number;
  colab_gpus?: string[];
  colab_observed_at?: string;
  colab_note_date?: string;
  api_credit_claimed_month?: string;
  api_credit_balance?: number;
  api_credit_total?: number;
  family_role?: FamilyRole;
  family_members?: number;
  family_pending?: number;
  family_seats?: FamilySeat[];
  family_roster?: FamilyRosterMember[];
  family_manager?: string;
  family_manager_name?: string;
  family_left_date?: string;
  family_one_shared?: boolean;
  account_region?: string;
  web_status?: string;
  billing_auth?: string;
  web_error?: string;
}

export interface PerksPatch {
  tier_override?: string;
  billing_state?: BillingState;
  renewal_date?: string;
  billing_manual?: boolean;
  flow_credits?: number;
  clear_flow_credits?: boolean;
  flow_next_grant_at?: string;
  colab_cu?: number;
  clear_colab_cu?: boolean;
  colab_note_date?: string;
  api_credit_claimed_month?: string;
  family_role?: FamilyRole;
  family_members?: number;
  family_pending?: number;
  family_seats?: FamilySeat[];
  family_roster?: FamilyRosterMember[];
  family_manager?: string;
  family_manager_name?: string;
  family_left_date?: string;
  family_one_shared?: boolean;
  clear_family_one_shared?: boolean;
  account_region?: string;
}

export interface Account {
  id: number;
  email: string;
  note: string;
  tags: string[];
  login_date: string;
  risk_days: number;
  pwd_changed_date: string;
  proxy: string;
  profile_dir: string;
  chrome_profile: string;
  created_at: number;
  quota_error: string;
  quota_at: number;
  perks_at: number;
  service_disabled: boolean;
  service_error_id: string;
  appeal_at: number;
  service_checked_at: number;
  login_days: number;
  risk_left: number;
  status: AccountStatus;
  profile_path: string;
  has_token: boolean;
  has_colab_auth: boolean;
  has_avatar: boolean;
  has_password: boolean;
  has_totp: boolean;
  has_pending_password: boolean;
  sandbox_ide?: boolean;
  sandbox_slots?: string[];
  sandbox_wsl?: boolean;
  quota: QuotaInfo | null;
  perks: AccountPerks | null;
}

export type ClientTarget = "agy" | "wsl" | "ide" | "classic";

export interface ClientStatus {
  target: ClientTarget;
  label: string;
  installed: boolean;
  running: boolean;
  account_id: number;
  email: string;
  has_backup: boolean;
}

export interface Settings {
  chrome_path: string;
  chrome_user_data: string;
  default_proxy: string;
  default_risk_days: number;
  tag_colors?: Record<string, string>;
  ide_path: string;
  classic_path: string;
  next_pool: "any" | "gemini" | "claude";
  next_threshold: number;
  auto_refresh_minutes: number; // 后台每隔多少分钟刷新一次额度，0 = 不自动刷新
  low_quota_alert: number; // 客户端正在用的号低于这个 % 时弹系统通知，0 = 不提醒
  auto_switch_cli?: boolean; // CLI / WSL 低于低额度门槛时自动无感接力切号
}

/** 批量导入的一行（整行文本解析后的结果）。 */
export interface ImportItem {
  email: string;
  password?: string;
  totp_secret?: string;
  refresh_token?: string;
  note?: string;
}

export interface ImportResult {
  email: string;
  status: "created" | "updated" | "unchanged" | "error" | "skipped";
  error?: string;
  token?: "ok" | "bad";
  token_error?: string;
}

export interface RestoreResult {
  created: number;
  updated: number;
  unchanged: number;
  failed: string[] | null;
}

export type ShareConflictMode = "fill" | "overwrite";

export interface ShareExportRequest {
  ids: number[];
  include_credentials: boolean;
  include_auth: boolean;
  include_perks: boolean;
  include_proxy: boolean;
  passphrase?: string;
}

export interface ShareExportResponse {
  path: string;
  filename: string;
  count: number;
  encrypted: boolean;
}

export interface RtExportResponse {
  count: number;
  content: string;
}

export interface SharePreviewItem {
  email: string;
  note?: string;
  tags?: string[];
  tier?: string;
  family_role?: string;
  exists: boolean;
  has_password: boolean;
  has_totp: boolean;
  has_token: boolean;
  has_perks: boolean;
  has_proxy: boolean;
  has_avatar: boolean;
}

export interface SharePreviewResponse {
  needs_passphrase: boolean;
  exported_at: string;
  encrypted?: boolean;
  from_legacy?: boolean;
  count?: number;
  new_count?: number;
  existing_count?: number;
  has_passwords?: boolean;
  has_totp?: boolean;
  has_tokens?: boolean;
  has_perks?: boolean;
  has_proxies?: boolean;
  accounts?: SharePreviewItem[];
}

export interface SettingsResponse {
  settings: Settings;
  data_dir: string;
  default_chrome_user_data: string;
}

export interface AppInfo {
  platform: string;
  os_user: string;
  capabilities: {
    switch_clients: boolean;
    ide_sandbox?: boolean;
    wsl_sandbox?: boolean;
    chrome_password_sync: boolean;
    os_unlock: boolean;
    tray: boolean;
  };
}

export interface SandboxLaunchResult {
  email: string;
  already_running?: boolean;
  warning?: string;
}

export interface CloneSandboxResult {
  email: string;
  cloned_conversations: number;
  cloned_brains: number;
  warning?: string;
}

export interface ProxyProbeResult {
  ok: boolean;
  proxy: string;
  latency_ms: number;
  exit_region?: string;
  exit_ip?: string;
  account_region?: string;
  region_mismatch?: boolean;
  error?: string;
}

export interface AccountEvent {
  id: number;
  account_id: number;
  email: string;
  kind: "switch" | "sandbox" | "colab" | "alert" | "auth" | "perks" | "password" | string;
  level: "ok" | "info" | "warn" | "danger" | string;
  title: string;
  detail: string;
  created_at: number;
}

export interface SandboxCacheCleanResult {
  cleaned_boxes: number;
  skipped_running: number;
  freed_bytes: number;
}

export interface SandboxSlot {
  id: number;
  name: string;
  slug: string;
  account_id: number;
  email: string;
  last_sync_at: number;
  updated_at: number;
  created_at: number;
  running: boolean;
}

export interface SandboxSlotCreateResult {
  slot: SandboxSlot;
  cloned_conversations: number;
  cloned_brains: number;
  warning?: string;
}

export interface SandboxSlotSwitchResult {
  slot: SandboxSlot;
  previous_email?: string;
  warning?: string;
}

export type ColabGpuType = "A100" | "H100" | "G4" | "L4" | "T4";

export interface ColabBookmark {
  id: number;
  name: string;
  url: string;
  gpu: ColabGpuType | string;
  high_ram: boolean;
  created_at: number;
  updated_at: number;
}

export interface ColabBookmarkInput {
  name: string;
  url: string;
  gpu: ColabGpuType;
  high_ram: boolean;
}

export interface ColabOpenRequest {
  bookmark_id?: number;
  url?: string;
  create_new?: boolean;
}

export interface ColabNotebookExportRequest {
  name?: string;
  gpu: ColabGpuType;
  high_ram: boolean;
  mount_drive: boolean;
  checkpoint_dir?: string;
  custom_code?: string;
  reveal?: boolean;
  open_account_id?: number;
}

export interface ColabNotebookExportResponse {
  path: string;
  filename: string;
  gpu: ColabGpuType | string;
  high_ram: boolean;
  warning?: string;
}

export type ColabSessionStatus =
  | "idle"
  | "starting"
  | "hunting"
  | "executing"
  | "running"
  | "reconnecting"
  | "stopping"
  | "error";

export type ColabCellStatus = "idle" | "queued" | "running" | "done" | "error";

export interface ColabCellSpec {
  id: string;
  title?: string;
  code: string;
}

export interface ColabCellView {
  id: string;
  title?: string;
  code: string;
  exec_count?: number;
  status: ColabCellStatus;
  started_at?: number;
  finished_at?: number;
  elapsed_ms?: number;
  error?: string;
  outputs: string[];
  images?: string[];
}

export interface ColabRemoteNotebook {
  name: string;
  path?: string;
  kernel_id: string;
  execution_state: string;
  connections: number;
  last_activity?: string;
}

export interface ColabRemoteProcess {
  pid: number;
  elapsed?: string;
  cpu_pct?: string;
  vram_mib?: number;
  command: string;
}

export interface ColabRemoteFile {
  name: string;
  is_dir: boolean;
  size?: number;
}

export interface ColabRemoteCellInput {
  notebook?: string;
  kernel_id?: string;
  source?: string;
  code: string;
}

export interface ColabRuntimeItem {
  endpoint: string;
  accelerator?: string;
  attach_url?: string;
  is_managed: boolean;
}

export interface ColabWorkloadSnapshot {
  endpoint: string;
  accelerator?: string;
  attach_url?: string;
  gpu_name?: string;
  gpu_util_pct: number;
  vram_used_mib: number;
  vram_total_mib: number;
  ram_used_mib?: number;
  ram_total_mib?: number;
  disk_used_gb?: number;
  disk_total_gb?: number;
  temp_c?: number;
  power_w?: string;
  uptime_sec?: number;
  probe_partial?: boolean;
  notebooks: ColabRemoteNotebook[];
  active_cells?: ColabRemoteCellInput[];
  processes: ColabRemoteProcess[];
  workspace_files: ColabRemoteFile[];
  live_outputs: string[];
  all_runtimes?: ColabRuntimeItem[];
  inspected_at: number;
}

export interface ColabPendingInput {
  cell_id?: string;
  prompt: string;
  password: boolean;
}

export interface ColabSessionView {
  account_id: number;
  email: string;
  name: string;
  gpu: ColabGpuType | string;
  high_ram: boolean;
  mount_drive: boolean;
  checkpoint_dir: string;
  startup_code: string;
  auto_resume: boolean;
  status: ColabSessionStatus;
  status_text: string;
  endpoint?: string;
  kernel_id?: string;
  assigned_gpu?: string;
  attach_url?: string;
  active_cell_id?: string;
  started_at?: number;
  next_retry_at?: number;
  attempt_count: number;
  reconnect_count: number;
  last_error?: string;
  cells?: ColabCellView[];
  logs: string[];
  workload?: ColabWorkloadSnapshot;
  pending_input?: ColabPendingInput;
  updated_at: number;
}

export interface ColabSessionStartRequest {
  account_id: number;
  name?: string;
  gpu: ColabGpuType;
  high_ram: boolean;
  mount_drive: boolean;
  checkpoint_dir?: string;
  startup_code?: string;
  cells?: ColabCellSpec[];
  auto_resume: boolean;
  connect_only?: boolean;
  force_new?: boolean;
}

export interface ColabSaveCellsRequest {
  name?: string;
  gpu?: ColabGpuType;
  high_ram?: boolean;
  mount_drive?: boolean;
  checkpoint_dir?: string;
  auto_resume?: boolean;
  cells: ColabCellSpec[];
}

export interface ColabRunCellRequest {
  cell_id?: string;
  code?: string;
  run_all?: boolean;
  name?: string;
  gpu?: ColabGpuType;
  high_ram?: boolean;
  mount_drive?: boolean;
  checkpoint_dir?: string;
  auto_resume?: boolean;
  cells?: ColabCellSpec[];
}

export interface ColabSessionStartResponse {
  needs_auth: boolean;
  warning?: string;
  session: ColabSessionView;
}

export interface BatchRequest {
  ids: number[];
  action: "tags" | "proxy" | "delete";
  add_tags?: string[];
  remove_tags?: string[];
  proxy?: string;
}

export interface BatchResponse {
  affected: number;
  accounts: Account[];
}

export interface TotpResponse {
  codes: Record<string, string>;
  errors: Record<string, string>;
  period_end: number;
  period: number;
}

export interface ChromeProfile {
  dir: string;
  email: string;
  name: string;
  gaia_name: string;
  created: string;
  has_avatar: boolean;
  account_id: number;
}

export type ListColId = "tags" | "status" | "flow" | "colab" | "api" | "family" | "renewal" | "quota" | "totp";

export interface UIPrefs {
  lightweight: boolean;
  mini_pinned: boolean;
  list_mode?: "auto" | "custom";
  list_cols?: Partial<Record<ListColId, boolean>>;
}

export interface SwitchResult {
  target: ClientTarget;
  email: string;
  warning?: string;
}

export interface ServiceCheckResponse {
  accounts: Account[];
  status: string;
  message: string;
}

/** 账号表单提交体：只写字段为空表示不修改。 */
export interface AccountInput {
  email: string;
  note: string;
  tags?: string[];
  login_date: string;
  risk_days: number;
  pwd_changed_date: string;
  proxy: string;
  profile_dir: string;
  chrome_profile: string;
  refresh_token?: string;
  password?: string;
  totp_secret?: string;
  clear_password?: boolean;
  clear_totp?: boolean;
}
