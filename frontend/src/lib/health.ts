import { isColabA100Ready } from "./colab";
import type { Account, ClientStatus, FamilySeat } from "./types";
import { calendarDaysUntil, canonicalGmail, currentMonthStr, effectiveTier, humanQuotaError, isPaidTier, isUltraTier } from "./format";

/**
 * 系统替用户判断的「健康状态」（决定胶囊文案），优先级从高到低：
 *  disabled Antigravity 对话服务被限制（需申诉或待审核）
 *  pending  新密码待确认（不处理可能丢密码）
 *  due      风控期已过，该改密
 *  revoked  授权过期，查不了额度
 *  unauth   从没授权
 *  risk     风控期内
 *  changed  本次登录后已改过密码
 */
export type Health = "disabled" | "pending" | "due" | "revoked" | "unauth" | "risk" | "changed";

export function healthOf(a: Account): Health {
  if (a.service_disabled) return "disabled";
  if (a.has_pending_password) return "pending";
  if (a.status === "due") return "due";
  if (a.has_token && a.quota_error && humanQuotaError(a.quota_error).revoked) return "revoked";
  if (!a.has_token) return "unauth";
  if (a.status === "risk") return "risk";
  return "changed";
}

export const needsPassword = (h: Health) => h === "pending" || h === "due";
export const needsAuth = (h: Health) => h === "revoked" || h === "unauth";
export const accountNeedsPassword = (a: Account) => a.has_pending_password || a.status === "due";
export const accountNeedsAuth = (a: Account) => !a.has_token || Boolean(a.quota_error && humanQuotaError(a.quota_error).revoked);

/**
 * 与 healthOf 完全正交的会员账期防反撸提醒（绝不篡改 Health 枚举，避免影响重新授权按钮与切号门禁）。
 */
export interface BillingAlert {
  kind: "overdue" | "imminent" | "expiring" | "downgraded";
  tone: "danger" | "warn";
  text: string;
  hint: string;
  urgent: boolean;
  daysLeft: number | null;
}

export function billingAlertOf(a: Account, now = Date.now()): BillingAlert | null {
  const p = a.perks;
  if (!p) return null;
  const days = calendarDaysUntil(p.renewal_date, now);
  if (p.billing_state === "auto_renew") {
    if (a.quota?.tier === "FREE" && !p.tier_override && (days === null || days < 0)) {
      return {
        kind: "downgraded",
        tone: "warn",
        text: "已降 Free · 查续费",
        hint: "OAuth 档位已变为 Free，请核实自动续费是否已取消",
        urgent: true,
        daysLeft: days,
      };
    }
    if (days !== null) {
      if (days < 0) {
        return {
          kind: "overdue",
          tone: "danger",
          text: "已过扣费日",
          hint: `原定 ${p.renewal_date} 自动扣费，请确认是否已退订或更新下一账期`,
          urgent: true,
          daysLeft: days,
        };
      }
      if (days === 0) {
        return {
          kind: "imminent",
          tone: "danger",
          text: "今天自动扣费",
          hint: `今天（${p.renewal_date}）自动续费，不用了请立即去关自动续费`,
          urgent: true,
          daysLeft: 0,
        };
      }
      if (days <= 5) {
        return {
          kind: "imminent",
          tone: days <= 2 ? "danger" : "warn",
          text: `${days} 天后扣费`,
          hint: `${p.renewal_date} 自动续费，不用了请提前关掉自动续费`,
          urgent: true,
          daysLeft: days,
        };
      }
    }
  } else if (p.billing_state === "cancelled" && days !== null && days >= 0 && days <= 5) {
    const extras: string[] = [];
    if (p.flow_credits && p.flow_credits > 0) extras.push(`Flow 剩 ${p.flow_credits.toLocaleString("en-US")}`);
    if (p.colab_cu && p.colab_cu > 0) extras.push(`Colab 剩 ${p.colab_cu} CU`);
    const extraHint = extras.length ? `（${extras.join(" · ")}，到期前优先用完）` : "";
    return {
      kind: "expiring",
      tone: "warn",
      text: days === 0 ? "今天到期" : `${days} 天后到期`,
      hint: `${p.renewal_date} 会员到期，已关自动续费${extraHint}`,
      urgent: false,
      daysLeft: days,
    };
  }
  return null;
}

export const hasUrgentBilling = (a: Account, now = Date.now()) => Boolean(billingAlertOf(a, now)?.urgent);
export const isPaidAccount = (a: Account) => isPaidTier(effectiveTier(a));

/* ───────── 家庭组席位、到期提醒与子母号拓扑 ───────── */

/** 计算账号剩余可上车的空家庭席位数（0–5）：已建组家长按剩余空位算，未建组的在期 Pro/Ultra 号按 5 空位算。 */
export function openFamilySeatsOf(a: Account): number {
  const p = a.perks;
  if (p?.billing_state === "expired") return 0;
  if (p?.family_role === "manager") {
    const used = Math.max(1, (p.family_members || 1) + (p.family_pending || 0));
    return Math.max(0, 6 - used);
  }
  if (p?.family_role === "none" && isPaidAccount(a)) {
    return 5;
  }
  return 0;
}

export const hasOpenFamilySeats = (a: Account) => openFamilySeatsOf(a) > 0;

export interface FamilyAlert {
  kind: "seat_overdue" | "seat_imminent" | "unshared";
  tone: "danger" | "warn";
  text: string;
  hint: string;
  count: number;
}

/** 家庭组异常与拼车到期提醒：席位 3 天内到期/已逾期，或家长漏开 Google One 家庭权益共享开关。 */
export function familyAlertOf(a: Account, now = Date.now()): FamilyAlert | null {
  const p = a.perks;
  if (!p) return null;

  let overdue = 0;
  let imminent = 0;
  let minDays = 999;
  for (const s of p.family_seats || []) {
    const d = calendarDaysUntil(s.expires_at, now);
    if (d === null) continue;
    if (d < 0) {
      overdue++;
      minDays = Math.min(minDays, d);
    } else if (d <= 3) {
      imminent++;
      minDays = Math.min(minDays, d);
    }
  }
  if (overdue > 0) {
    return {
      kind: "seat_overdue",
      tone: "danger",
      text: overdue > 1 ? `${overdue} 车位超期` : "车位已超期",
      hint: `有 ${overdue} 个拼车席位已过到期日，请确认续费或前往家庭组清退`,
      count: overdue + imminent,
    };
  }
  if (imminent > 0) {
    return {
      kind: "seat_imminent",
      tone: minDays === 0 ? "danger" : "warn",
      text: minDays === 0 ? "车位今到期" : `${minDays}天后车位到期`,
      hint: `有 ${imminent} 个拼车席位即将到期，可提前联系续费`,
      count: imminent,
    };
  }
  if (p.family_role === "manager" && p.family_one_shared === false && isPaidAccount(a)) {
    return {
      kind: "unshared",
      tone: "warn",
      text: "未开家庭共享",
      hint: "尚未开启「与家庭成员共享 Google One」，组内子号无法共享 Pro/Ultra 权益",
      count: 1,
    };
  }
  return null;
}

export const hasFamilyAttention = (a: Account, now = Date.now()) => Boolean(familyAlertOf(a, now));

export interface LinkedChild {
  account?: Account;
  seat: FamilySeat;
}

export interface LinkedManager {
  manager?: Account;
  managerEmail: string;
  managerName?: string;
  isExternal: boolean;
  seat?: FamilySeat;
}

export interface FamilyTopology {
  managerOfId: Map<number, LinkedManager>;
  childrenOfManagerId: Map<number, LinkedChild[]>;
}

/**
 * 跨全量可见账号双向配对「主号 ↔ 队员」，并自动区分本库归属与外部家庭组：
 * - 主号在本库：isExternal=false，双向互跳并纳入一拖五树状归属；
 * - 主号不在本库：isExternal=true，醒目展示「外部家庭组 · 主号邮箱/姓名」。
 */
export function buildFamilyTopology(accounts: readonly Account[]): FamilyTopology {
  const byEmail = new Map<string, Account>();
  for (const a of accounts) {
    byEmail.set(canonicalGmail(a.email), a);
  }
  const managerOfId = new Map<number, LinkedManager>();
  const childrenOfManagerId = new Map<number, LinkedChild[]>();

  // 1. 先从所有本库主号的 family_seats 正向认领本地子号（明确为 member/none 的号不当作主号）
  for (const mgr of accounts) {
    if (mgr.perks?.family_role === "member" || mgr.perks?.family_role === "none") continue;
    const seats = mgr.perks?.family_seats;
    if (!seats?.length) continue;
    const list: LinkedChild[] = [];
    for (const seat of seats) {
      const child = seat.email ? byEmail.get(canonicalGmail(seat.email)) : undefined;
      const validChild = child && child.id !== mgr.id ? child : undefined;
      list.push({ account: validChild, seat });
      if (validChild && !managerOfId.has(validChild.id)) {
        managerOfId.set(validChild.id, { manager: mgr, managerEmail: mgr.email, isExternal: false, seat });
      }
    }
    if (list.length) childrenOfManagerId.set(mgr.id, list);
  }

  // 2. 再从队员自身的 family_manager / family_manager_name / member 身份判定归属本库或外部家庭组
  for (const sub of accounts) {
    const rawMgrEmail = sub.perks?.family_manager?.trim() || "";
    const rawMgrName = sub.perks?.family_manager_name?.trim() || "";
    const mgr = rawMgrEmail ? byEmail.get(canonicalGmail(rawMgrEmail)) : undefined;
    const validMgr = mgr && mgr.id !== sub.id && mgr.perks?.family_role !== "member" ? mgr : undefined;

    if (validMgr) {
      const prev = managerOfId.get(sub.id);
      managerOfId.set(sub.id, {
        manager: validMgr,
        managerEmail: validMgr.email,
        managerName: rawMgrName || prev?.managerName || undefined,
        isExternal: false,
        seat: prev?.seat,
      });
      const list = childrenOfManagerId.get(validMgr.id) ?? [];
      if (!list.some((x) => x.account?.id === sub.id)) {
        list.push({
          account: sub,
          seat: { slot: list.length + 1, email: sub.email, status: "joined" },
        });
        childrenOfManagerId.set(validMgr.id, list);
      }
    } else if (!managerOfId.has(sub.id) && (rawMgrEmail || rawMgrName || sub.perks?.family_role === "member")) {
      managerOfId.set(sub.id, {
        manager: undefined,
        managerEmail: rawMgrEmail.toLowerCase(),
        managerName: rawMgrName || undefined,
        isExternal: true,
      });
    }
  }

  return { managerOfId, childrenOfManagerId };
}

export function isExternalFamilyMember(a: Account, topo: FamilyTopology): boolean {
  return Boolean(topo.managerOfId.get(a.id)?.isExternal);
}

/** 订阅档位分组（Ultra 5x / 20x 都算 Ultra）；Enterprise 或还不知道档位的号不属于任何一组。 */
export type TierGroup = "ultra" | "pro" | "free";
export function tierGroupOf(a: Account): TierGroup | null {
  const t = effectiveTier(a);
  if (isUltraTier(t)) return "ultra";
  if (t === "PRO") return "pro";
  if (t === "FREE") return "free";
  return null;
}

/** 列表范围：全部、待退订、有空车位、车位待处理、外部家庭组、可开 Colab A100，或某个订阅档位。 */
export type Scope = "all" | "billing" | "family_open" | "family_due" | "family_external" | "colab_a100" | TierGroup;
export type Sort = "smart" | "email" | "days" | "quota" | "renewal" | "flow" | "colab" | "api" | "family";

function minQuota(a: Account): number {
  let m = 2;
  for (const g of a.quota?.groups || []) for (const b of g.buckets || []) m = Math.min(m, b.remaining_fraction);
  return m;
}

function renewalRank(a: Account): number {
  const d = calendarDaysUntil(a.perks?.renewal_date);
  return d === null ? 999_999 : d;
}

function apiCreditScore(a: Account): number {
  const p = a.perks;
  if (p?.api_credit_balance !== undefined) return 1000 + p.api_credit_balance;
  if (p?.api_credit_claimed_month === currentMonthStr()) return 500;
  if (isPaidTier(effectiveTier(a))) return 100; // 待领排在无资格免费号前面
  return -1;
}

function familySortScore(a: Account): number {
  const open = openFamilySeatsOf(a);
  if (a.perks?.family_role === "manager") return 100 + open * 10 + (hasFamilyAttention(a) ? 5 : 0);
  if (open > 0) return 50 + open; // 尚未建组但可开 5 席的会员号
  if (a.perks?.family_role === "member") return 10;
  return -1;
}

/** clients 是各客户端当前登录的号，默认排序把这些号放最上面。 */
export function comparer(sort: Sort, desc: boolean, clients: readonly ClientStatus[]): (x: Account, y: Account) => number {
  const base = ((): ((x: Account, y: Account) => number) => {
    switch (sort) {
      case "email":
        return (x, y) => x.email.localeCompare(y.email);
      case "days":
        return (x, y) => y.login_days - x.login_days;
      case "quota":
        return (x, y) => {
          const mx = minQuota(x);
          const my = minQuota(y);
          if (mx > 1 && my > 1) return 0;
          if (mx > 1) return 1;
          if (my > 1) return -1;
          return my - mx;
        };
      case "renewal":
        return (x, y) => renewalRank(x) - renewalRank(y);
      case "flow":
        return (x, y) => (y.perks?.flow_credits ?? -1) - (x.perks?.flow_credits ?? -1);
      case "colab":
        return (x, y) => (y.perks?.colab_cu ?? -1) - (x.perks?.colab_cu ?? -1);
      case "api":
        return (x, y) => apiCreditScore(y) - apiCreditScore(x);
      case "family":
        return (x, y) => familySortScore(y) - familySortScore(x);
      default: {
        const inUse = new Set(clients.map((c) => c.account_id));
        return (x, y) => {
          const rx = rank(x, healthOf(x), inUse);
          return rx - rank(y, healthOf(y), inUse) || (rx === rankRisk ? x.risk_left - y.risk_left : 0);
        };
      }
    }
  })();
  if (desc || sort === "smart") {
    return (x, y) => base(x, y) || x.id - y.id;
  }
  return (x, y) => -base(x, y) || x.id - y.id;
}

const rankRisk = 1;

/**
 * 默认排序的分组，从上到下：切进 Antigravity 客户端在用的号 → 已授权（风控中、已改密）→ 授权过期、未授权
 * → 待改密 → 服务已停用还没申诉 → 申诉审核中。
 */
function rank(a: Account, h: Health, inUse: ReadonlySet<number>): number {
  if (inUse.has(a.id)) return 0;
  switch (h) {
    case "risk":
      return rankRisk;
    case "changed":
      return 2;
    case "revoked":
      return 3;
    case "unauth":
      return 4;
    case "pending":
      return 5;
    case "due":
      return 6;
    case "disabled":
      return a.appeal_at > 0 ? 8 : 7;
  }
}

export function matchesScope(a: Account, scope: Scope, topo?: FamilyTopology): boolean {
  if (scope === "all") return true;
  if (scope === "billing") return hasUrgentBilling(a);
  if (scope === "family_open") return hasOpenFamilySeats(a);
  if (scope === "family_due") return hasFamilyAttention(a);
  if (scope === "family_external") {
    return topo ? isExternalFamilyMember(a, topo) : Boolean(a.perks?.family_role === "member" || a.perks?.family_manager);
  }
  if (scope === "colab_a100") return isColabA100Ready(a);
  return tierGroupOf(a) === scope;
}

/** 筛选按「要做什么」分：停用申诉、改密、授权异常。 */
export type Filter = "all" | "disabled" | "password" | "auth" | "risk" | "changed";

export function matchesFilter(a: Account, f: Filter): boolean {
  const h = healthOf(a);
  switch (f) {
    case "all":
      return true;
    case "disabled":
      return a.service_disabled;
    case "password":
      return accountNeedsPassword(a);
    case "auth":
      return accountNeedsAuth(a);
    case "risk":
      return h === "risk";
    case "changed":
      return h === "changed";
  }
}

/** 胶囊文案：一眼看懂原因。 */
export function healthLabel(a: Account): { text: string; hint: string } {
  switch (healthOf(a)) {
    case "disabled":
      return a.appeal_at > 0
        ? { text: "申诉审核中", hint: "已打开过官方申诉表单，可点「重新检测」确认是否恢复" }
        : { text: "服务已停用", hint: "Antigravity 对话服务被限制，需要提交官方申诉" };
    case "pending":
      return { text: "待确认新密码", hint: "改密还没收尾，点「我改好了」才会替换旧密码" };
    case "due":
      return { text: `该改密 · 已满 ${a.risk_days} 天`, hint: "风控期已过，可以改密码了" };
    case "revoked":
      return { text: "授权过期", hint: "重新授权后才能看额度、切号" };
    case "unauth":
      return { text: "未授权", hint: "授权后可以看额度、切号" };
    case "risk":
      return { text: `风控中 · 剩 ${a.risk_left} 天`, hint: `已登录 ${a.login_days} 天，风控期 ${a.risk_days} 天` };
    case "changed":
      return { text: "已改密", hint: a.pwd_changed_date ? `${a.pwd_changed_date} 改的` : "" };
  }
}
