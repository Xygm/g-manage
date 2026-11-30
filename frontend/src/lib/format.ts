import type { Account, QuotaInfo } from "./types";

/* ───────── 时间 ───────── */

export function toDate(s: string | number): Date | null {
  const d = typeof s === "number" ? new Date(s * 1000) : new Date(s);
  return isNaN(d.getTime()) ? null : d;
}

export function fmtTime(s: string | number): string {
  const d = toDate(s);
  return d ? d.toLocaleString("zh-CN", { hour12: false }) : "";
}

export function fromNow(s: string | number, now = Date.now()): string {
  const d = toDate(s);
  if (!d) return "";
  const diff = (d.getTime() - now) / 1000;
  const abs = Math.abs(diff);
  if (abs < 60) return "刚刚";
  const [n, unit] = abs < 3600 ? [Math.round(abs / 60), "分钟"] : abs < 86400 ? [Math.round(abs / 3600), "小时"] : [Math.round(abs / 86400), "天"];
  return diff < 0 ? `${n} ${unit}前` : `${n} ${unit}后`;
}

/** 额度重置倒计时：超过一天「6天14时」，否则「2时05分」。 */
export function fmtCountdown(s: string, now = Date.now()): string {
  const d = toDate(s);
  if (!d) return "";
  const left = Math.floor((d.getTime() - now) / 60000);
  if (left <= 0) return "即将重置";
  const days = Math.floor(left / 1440);
  const hours = Math.floor((left % 1440) / 60);
  const mins = left % 60;
  if (days) return `${days}天${hours}时`;
  if (hours) return `${hours}时${String(mins).padStart(2, "0")}分`;
  return `${mins}分`;
}

export function todayStr(): string {
  const d = new Date();
  const p = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`;
}

export function currentMonthStr(now = Date.now()): string {
  const d = new Date(now);
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}`;
}

/** 按本机日历零点解析 YYYY-MM-DD，返回距今天的天数（0=今天，<0=已过），消除 UTC 时区跨天偏差。 */
export function calendarDaysUntil(ymd: string | undefined, now = Date.now()): number | null {
  if (!ymd) return null;
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(ymd.trim());
  if (!m) return null;
  const y = Number(m[1]);
  const mo = Number(m[2]) - 1;
  const day = Number(m[3]);
  const target = new Date(y, mo, day);
  if (target.getFullYear() !== y || target.getMonth() !== mo || target.getDate() !== day) return null;
  const cur = new Date(now);
  const todayZero = new Date(cur.getFullYear(), cur.getMonth(), cur.getDate());
  return Math.round((target.getTime() - todayZero.getTime()) / 86_400_000);
}

/* ───────── 额度 ───────── */

export type Pool = "gemini" | "claude";

export function poolOf(groupName: string): Pool {
  return /claude|gpt/i.test(groupName) ? "claude" : "gemini";
}

export function shortGroupName(name: string): string {
  const n = (name || "").trim();
  if (/^gemini\s+models$/i.test(n)) return "Gemini";
  if (/^claude\s+and\s+gpt\s+models$/i.test(n)) return "Claude / GPT";
  return n.replace(/\s+models$/i, "") || "默认";
}

export const windowLabel = (w: string) => (w === "5h" ? "5 小时" : w === "weekly" ? "每周" : w);

/** 某个额度池在各窗口中最低的剩余比例（0–1），没有数据返回 null。 */
export function poolRemaining(q: QuotaInfo | null, pool: Pool): number | null {
  if (!q) return null;
  let min: number | null = null;
  for (const g of q.groups || []) {
    if (poolOf(g.display_name) !== pool) continue;
    for (const b of g.buckets || []) min = min === null ? b.remaining_fraction : Math.min(min, b.remaining_fraction);
  }
  return min;
}

export function pct(fraction: number): number {
  return Math.max(0, Math.min(100, Math.round(fraction * 100)));
}

export type Level = "zero" | "low" | "ok";
export function level(p: number): Level {
  return p <= 0 ? "zero" : p < 20 ? "low" : "ok";
}

/**
 * 档位优先级：手动设定 > 授权接口 > 网页识别。授权接口是 Google 官方返回的，但只分得出 Pro / Ultra；
 * 网页识别（开发者权益页的月度赠金）只用来把 Ultra 细分成 5x / 20x，或给没授权的号补上档位。
 */
export function effectiveTier(a: Account): string {
  const override = (a.perks?.tier_override || "").toUpperCase();
  if (override) return override;
  const oauth = (a.quota?.tier || "").toUpperCase();
  const web = (a.perks?.web_tier || "").toUpperCase();
  if (!oauth) return web;
  return oauth === "ULTRA" && web.startsWith("ULTRA_") ? web : oauth;
}

export function isPaidTier(tier: string): boolean {
  const t = (tier || "").toUpperCase();
  return t === "PRO" || t === "ULTRA" || t === "ULTRA_5X" || t === "ULTRA_20X";
}

export function isUltraTier(tier: string): boolean {
  return (tier || "").toUpperCase().startsWith("ULTRA");
}

export function tierLabel(tier: string): string {
  const t = (tier || "").toUpperCase();
  if (t === "FREE") return "Free";
  if (t === "PRO") return "Pro";
  if (t === "ULTRA") return "Ultra";
  if (t === "ULTRA_5X") return "Ultra 5x";
  if (t === "ULTRA_20X") return "Ultra 20x";
  if (t === "ENTERPRISE") return "Enterprise";
  return tier;
}

export function apiCreditAmountLabel(tier: string): string {
  const t = (tier || "").toUpperCase();
  if (t === "PRO") return "$10/月";
  if (t === "ULTRA_5X") return "$40/月";
  if (t === "ULTRA_20X") return "$100/月";
  if (t === "ULTRA") return "$40–$100/月";
  return "月度赠金";
}

/** 适配紧凑数字指标列：99,999 以内精确展示千分位（不吞掉 +50 日签等零头），十万级起缩写为 105k。 */
export function fmtCompactNum(n: number): string {
  if (Math.abs(n) >= 100_000) {
    return `${(n / 1000).toFixed(0)}k`;
  }
  return Number.isInteger(n) ? n.toLocaleString("en-US") : n.toFixed(1).replace(/\.0$/, "");
}

/** 把后端存下的原始报错翻译成人话，并提取需要去 Google 验证的链接。 */
export function humanQuotaError(raw: string): { text: string; verifyUrl: string; revoked: boolean } {
  if (!raw) return { text: "", verifyUrl: "", revoked: false };
  let s = String(raw).trim();
  if (s.includes("授权已失效")) return { text: "授权已过期，重新授权一次就好", verifyUrl: "", revoked: true };
  if (s.includes("SUBSCRIPTION_REQUIRED") || s.includes("#3501")) {
    return { text: "这个号没有可用的免费额度资格，常见原因是代理节点或账号所在地区不受支持", verifyUrl: "", revoked: false };
  }
  const brace = s.indexOf("{");
  if (brace >= 0 && s.includes('"error"')) {
    try {
      const parsed = JSON.parse(s.slice(brace));
      const err = parsed?.error;
      if (err?.message) s = `Google 返回：${err.message}`;
    } catch {
      /* 保留原文 */
    }
  }
  const m = s.match(/https:\/\/(?:[a-z0-9-]+\.)*google\.com\/[^\s)"]*/i);
  const verifyUrl = m && s.includes("VALIDATION_REQUIRED") ? m[0] : "";
  if (verifyUrl) return { text: "Google 要求先验证一下这个号", verifyUrl, revoked: false };
  if (/proxyconnect|dial tcp|timeout|deadline|connection refused|no such host/i.test(s)) {
    return { text: "连不上 Google，检查一下代理设置", verifyUrl: "", revoked: false };
  }
  return { text: s.length > 140 ? `${s.slice(0, 140)}…` : s, verifyUrl: "", revoked: false };
}

/* ───────── 邮箱规范化、锁区与家庭组冷却 ───────── */

export function canonicalGmail(email: string): string {
  const s = (email || "").trim().toLowerCase();
  const at = s.indexOf("@");
  if (at <= 0) return s;
  let local = s.slice(0, at);
  const domain = s.slice(at + 1);
  if (domain !== "gmail.com" && domain !== "googlemail.com") return s;
  const plus = local.indexOf("+");
  if (plus >= 0) local = local.slice(0, plus);
  return `${local.replace(/\./g, "")}@gmail.com`;
}

export function sameGoogleEmail(a?: string, b?: string): boolean {
  if (!a || !b) return false;
  return canonicalGmail(a) === canonicalGmail(b);
}

/** 提取邮箱短前缀用于行内紧凑徽标（如 bossman@gmail.com -> bossman，超长截断）。 */
export function shortEmailPrefix(emailOrName?: string, maxLen = 11): string {
  const s = (emailOrName || "").trim();
  if (!s) return "";
  const at = s.indexOf("@");
  const head = at > 0 ? s.slice(0, at) : s;
  return head.length > maxLen ? `${head.slice(0, maxLen - 1)}…` : head;
}

export const REGION_CHOICES: { code: string; name: string }[] = [
  { code: "US", name: "美区" },
  { code: "IN", name: "印区" },
  { code: "JP", name: "日区" },
  { code: "TR", name: "土区" },
  { code: "SG", name: "新区" },
  { code: "HK", name: "港区" },
  { code: "TW", name: "台区" },
  { code: "GB", name: "英区" },
  { code: "KR", name: "韩区" },
  { code: "EU", name: "欧区" },
];

const regionNames: Record<string, string> = Object.fromEntries(REGION_CHOICES.map((r) => [r.code, r.name]));

export function regionLabel(code?: string): string {
  const c = (code || "").trim().toUpperCase();
  if (!c) return "";
  return regionNames[c] ? `${c} ${regionNames[c]}` : c;
}

/** 优先读显式保存/同步到的锁区；未设时尝试从常见国家标签（如 Jio、印度Pro、美区）智能推断。 */
export function effectiveRegion(a: Account): string {
  const explicit = (a.perks?.account_region || "").trim().toUpperCase();
  if (explicit) return explicit;
  for (const raw of a.tags || []) {
    const t = raw.trim().toLowerCase();
    if (/(?:^|\b)us(?:\b|$)|美区|美国/.test(t)) return "US";
    if (/(?:^|\b)in(?:\b|$)|jio|印区|印度/.test(t)) return "IN";
    if (/(?:^|\b)jp(?:\b|$)|日区|日本/.test(t)) return "JP";
    if (/(?:^|\b)tr(?:\b|$)|土区|土耳其/.test(t)) return "TR";
    if (/(?:^|\b)sg(?:\b|$)|新区|新加坡/.test(t)) return "SG";
    if (/(?:^|\b)hk(?:\b|$)|港区|香港/.test(t)) return "HK";
    if (/(?:^|\b)tw(?:\b|$)|台区|台湾/.test(t)) return "TW";
    if (/(?:^|\b)(?:gb|uk)(?:\b|$)|英区|英国/.test(t)) return "GB";
    if (/(?:^|\b)kr(?:\b|$)|韩区|韩国/.test(t)) return "KR";
  }
  return "";
}

/** Google 规则：退出家庭组后满 12 个月才能加入新家庭组。 */
export function familyCooldownOf(leftYmd: string | undefined, now = Date.now()): { active: boolean; daysLeft: number; untilDate: string } | null {
  if (!leftYmd) return null;
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(leftYmd.trim());
  if (!m) return null;
  const y = Number(m[1]);
  const mo = Number(m[2]) - 1;
  const d = Number(m[3]);
  const src = new Date(y, mo, d);
  if (src.getFullYear() !== y || src.getMonth() !== mo || src.getDate() !== d) return null;
  const until = new Date(y + 1, mo, d);
  const p = (n: number) => String(n).padStart(2, "0");
  const untilDate = `${until.getFullYear()}-${p(until.getMonth() + 1)}-${p(until.getDate())}`;
  const daysLeft = calendarDaysUntil(untilDate, now);
  if (daysLeft === null) return null;
  return { active: daysLeft > 0, daysLeft, untilDate };
}

/* ───────── 搜索 ───────── */

export function matchesQuery(a: Account, q: string): boolean {
  if (!q) return true;
  const s = q.toLowerCase();
  if (a.email.includes(s) || a.note.toLowerCase().includes(s) || a.tags.some((t) => t.toLowerCase().includes(s))) {
    return true;
  }
  const p = a.perks;
  if (!p) return false;
  if (
    p.account_region?.toLowerCase().includes(s) ||
    p.family_manager?.toLowerCase().includes(s) ||
    p.family_manager_name?.toLowerCase().includes(s)
  ) {
    return true;
  }
  if (
    p.family_seats?.some(
      (seat) =>
        seat.email?.toLowerCase().includes(s) ||
        seat.name?.toLowerCase().includes(s) ||
        seat.note?.toLowerCase().includes(s),
    )
  ) {
    return true;
  }
  return Boolean(
    p.family_roster?.some(
      (r) => r.email?.toLowerCase().includes(s) || r.name?.toLowerCase().includes(s),
    ),
  );
}

/** 简单模糊打分：前缀 > 包含 > 子序列。 */
export function fuzzyScore(text: string, q: string): number {
  const t = text.toLowerCase();
  const s = q.toLowerCase();
  if (!s) return 1;
  if (t.startsWith(s)) return 100 - t.length * 0.01;
  const i = t.indexOf(s);
  if (i >= 0) return 60 - i * 0.1;
  let ti = 0;
  for (const ch of s) {
    ti = t.indexOf(ch, ti);
    if (ti < 0) return 0;
    ti++;
  }
  return 20;
}
