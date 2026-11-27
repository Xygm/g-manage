import type { ImportItem } from "./types";

/** 一行解析出的账号字段；note 里放辅助邮箱和认不出的其它段。 */
export type ParsedLine = Partial<ImportItem>;

const EMAIL = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;
// Google 的 Refresh Token：「1//」开头，后面是 base64url 字符
const REFRESH_TOKEN = /^1\/\/[\w-]{20,}$/;
// 分隔符：三个及以上的 -（常见的 ----）、中文破折号、制表符（Excel）、竖线。
// 不认两个 -，Refresh Token 里可能出现连续的 -。
const SEPARATOR = /\s*(?:-{3,}|——+|\t|\|)\s*/;

function isTotpSecret(s: string): boolean {
  const compact = s.replace(/\s+/g, "");
  return s.startsWith("otpauth://") || (/^[A-Z2-7]+=*$/i.test(compact) && compact.length >= 16 && compact.length <= 64);
}

/**
 * 智能识别整行账号文本，如「邮箱----密码----辅助邮箱----2FA----Refresh Token」或 Excel 制表符分隔，替用户分拣字段。
 * 第一个邮箱是账号本身，其余邮箱记成「辅助邮箱」放进备注。没有邮箱但有 Refresh Token 时照样返回（email 为空，
 * 导入时由内核用 Token 查出邮箱）。不像整行账号文本时返回 null。
 */
export function parseSmartLine(raw: string): ParsedLine | null {
  const s = raw.trim();
  if (!s || (!SEPARATOR.test(s) && !s.startsWith("otpauth://"))) return null;
  if (s.startsWith("otpauth://")) {
    try {
      const m = decodeURIComponent(s).match(/([a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,})/);
      return { email: m ? m[1].toLowerCase() : undefined, totp_secret: s };
    } catch {
      return { totp_secret: s };
    }
  }
  const parts = s.split(SEPARATOR).map((p) => p.trim()).filter(Boolean);
  if (parts.length < 2) return null;
  const emailIdx = parts.findIndex((p) => EMAIL.test(p));
  if (emailIdx < 0 && !parts.some((p) => REFRESH_TOKEN.test(p))) return null;
  const out: ParsedLine = emailIdx < 0 ? {} : { email: parts[emailIdx].toLowerCase() };
  const notes: string[] = [];
  parts.forEach((item, idx) => {
    if (idx === emailIdx) return;
    if (!out.refresh_token && REFRESH_TOKEN.test(item)) out.refresh_token = item;
    else if (EMAIL.test(item)) notes.push(`辅助邮箱：${item}`);
    else if (!out.totp_secret && isTotpSecret(item)) out.totp_secret = item;
    else if (!out.password) out.password = item;
    else notes.push(item);
  });
  if (notes.length) out.note = notes.join(" · ");
  return out;
}

export interface ImportRow {
  line: number; // 原文第几行（从 1 开始）
  item: ImportItem | null;
  problem?: string; // 认不出来或重复时的原因
}

/**
 * 把粘贴的多行文本逐行解析成导入项。只有一个邮箱的行也算（只建号不带其它字段）；只有 Refresh Token、没有邮箱的行
 * email 留空，导入时用 Token 查邮箱，查不出就不导入。同一个邮箱或同一个 Token 只取第一次出现的那行。
 */
export function parseImportText(text: string): ImportRow[] {
  const rows: ImportRow[] = [];
  const seen = new Set<string>();
  text.split(/\r?\n/).forEach((raw, i) => {
    const s = raw.trim();
    if (!s) return;
    // 先按整行拆；拆不出来再看是不是单独一个邮箱或单独一个 Token（宽松的邮箱正则会把「邮箱----密码」整串也当成邮箱）
    const parsed = parseSmartLine(s) ?? (EMAIL.test(s) ? { email: s.toLowerCase() } : REFRESH_TOKEN.test(s) ? { refresh_token: s } : null);
    const key = parsed?.email || parsed?.refresh_token;
    if (!parsed || !key) {
      rows.push({ line: i + 1, item: null, problem: "没认出邮箱，也没有 1// 开头的 Refresh Token" });
      return;
    }
    if (seen.has(key)) {
      rows.push({ line: i + 1, item: null, problem: parsed.email ? `和前面的 ${parsed.email} 重复，跳过` : "和前面的 Token 重复，跳过" });
      return;
    }
    seen.add(key);
    rows.push({ line: i + 1, item: { ...parsed, email: parsed.email ?? "" } });
  });
  return rows;
}
