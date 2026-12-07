import { AnimatePresence, motion } from "motion/react";
import { Check, ChevronDown, Copy, Download, FileUp, Fingerprint, Share2, Sparkles, Upload } from "lucide-react";
import { useEffect, useMemo, useRef, useState, type ClipboardEvent, type Dispatch, type DragEvent, type SetStateAction } from "react";
import { ApiError, api } from "../lib/api";
import {
  activeCheckedIds, app, canIdeSandbox, canSwitch, cleanIdleSandboxCache, CLIENTS, copyPlain, exportBackup, importAccounts, openShareExport, reloadAccounts, restoreBackup, saveAccount, saveSettings, unlock, visibleAccounts,
} from "../lib/app";
import { parseImportText, parseSmartLine } from "../lib/lineparse";
import { decodeQrImage, imageFileFromTransfer, secretFromQrText, transferHasFiles } from "../lib/qr";
import { modLabel } from "../lib/bridge";
import { todayStr } from "../lib/format";
import { useStore } from "../lib/store";
import { fade, spring } from "../lib/motion";
import { setThemePref, useThemePref, type ThemePref } from "../lib/theme";
import { errText, toast } from "../lib/toast";
import type { AccountInput, ChromeProfile, ClientStatus, ImportResult, Settings } from "../lib/types";
import { Button, Spinner, cx } from "../ui/button";
import { Avatar } from "../ui/display";
import { Collapse, Field, Segmented, Switch, TextInput } from "../ui/form";
import { ConfirmPop, Sheet } from "../ui/overlay";
import { ProxyProbeButton } from "../ui/ProxyProbeButton";

/** 把后端报错对到具体的输入框上。 */
function fieldOf(msg: string, names: string[]): string {
  const rules: [RegExp, string][] = [
    [/邮箱/, "email"], [/首次登录|登录日期/, "login_date"], [/改密日期/, "pwd_changed_date"], [/默认风控期/, "default_risk_days"], [/风控期/, "risk_days"],
    [/额度门槛|额度池/, "next_threshold"], [/自动刷新/, "auto_refresh_minutes"], [/低额度提醒/, "low_quota_alert"],
    [/Chrome 路径/i, "chrome_path"], [/个人资料文件夹/, "chrome_profile"], [/用户数据目录/, "profile_dir"],
    [/代理/, names.includes("default_proxy") ? "default_proxy" : "proxy"], [/2FA|密钥/i, "totp_secret"], [/Token/i, "refresh_token"], [/标签/, "tags"],
  ];
  return rules.find(([re, n]) => re.test(msg) && names.includes(n))?.[1] ?? "";
}

const noQr = "没认出二维码，换一张更清晰的图";

/** 把识别出的密钥写进表单。邮箱已经有了就不覆盖。 */
function placeQrSecret(prev: AccountInput, qr: { secret: string; email?: string }): { next: AccountInput; notice: string } {
  const email = !prev.email.trim() && qr.email ? qr.email : "";
  return {
    next: { ...prev, totp_secret: qr.secret, clear_totp: false, email: email || prev.email },
    notice: email ? `已填入 2FA 密钥，并识别邮箱 ${email}` : "已从二维码填入 2FA 密钥",
  };
}

function totpHint(hasTotp: boolean | undefined, clearing: boolean | undefined, qr: { busy: boolean; over: boolean }): string {
  if (qr.busy) return "正在识别二维码…";
  if (qr.over) return "松开即可填入密钥";
  if (hasTotp) return clearing ? "保存后会清除已存的密钥" : "已存，留空就不改。拖入或粘贴新二维码会替换";
  return `密钥或 otpauth:// 链接。可拖入二维码，或 ${modLabel("V")}`;
}

function qrDropHandlers(onFile: (file: File | null) => void, setOver: (over: boolean) => void) {
  const carryingFile = (data: DataTransfer | null) => transferHasFiles(data);
  return {
    onPaste(ev: ClipboardEvent<HTMLFormElement>) {
      const file = imageFileFromTransfer(ev.clipboardData);
      if (!file) return;
      ev.preventDefault();
      onFile(file);
    },
    onDragEnter(ev: DragEvent<HTMLFormElement>) {
      if (!carryingFile(ev.dataTransfer)) return;
      ev.preventDefault();
      setOver(true);
    },
    onDragOver(ev: DragEvent<HTMLFormElement>) {
      if (!carryingFile(ev.dataTransfer)) return;
      ev.preventDefault();
      ev.dataTransfer.dropEffect = "copy";
    },
    onDragLeave(ev: DragEvent<HTMLFormElement>) {
      if (ev.relatedTarget instanceof Node && ev.currentTarget.contains(ev.relatedTarget)) return;
      setOver(false);
    },
    onDrop(ev: DragEvent<HTMLFormElement>) {
      if (!carryingFile(ev.dataTransfer)) return;
      ev.preventDefault();
      setOver(false);
      onFile(imageFileFromTransfer(ev.dataTransfer));
    },
  };
}

/** 表单上的拖入和粘贴：图片解码后填进 2FA，文字粘贴照旧交给输入框。 */
function useQrSecret(setF: Dispatch<SetStateAction<AccountInput>>, setErr: Dispatch<SetStateAction<{ field: string; msg: string } | null>>) {
  const [over, setOver] = useState(false);
  const [busy, setBusy] = useState(false);

  const reset = () => {
    setOver(false);
    setBusy(false);
  };

  const read = async (file: File) => {
    setBusy(true);
    setErr(null);
    try {
      const text = await decodeQrImage(file);
      if (!text) {
        setErr({ field: "totp_secret", msg: noQr });
        return;
      }
      const parsed = secretFromQrText(text);
      if (!parsed.ok) {
        setErr({ field: "totp_secret", msg: parsed.error });
        return;
      }
      // 解码完成后再读表单：这段时间用户可能已经填了邮箱，不能盖掉。
      let notice = "";
      setF((prev) => {
        const placed = placeQrSecret(prev, parsed);
        notice = placed.notice;
        return placed.next;
      });
      toast.ok(notice);
    } catch {
      setErr({ field: "totp_secret", msg: noQr });
    } finally {
      setBusy(false);
      setOver(false);
    }
  };

  const take = (file: File | null) => {
    if (!file) {
      setErr({ field: "totp_secret", msg: "请拖入二维码图片" });
      return;
    }
    void read(file);
  };

  return { over, busy, reset, handlers: qrDropHandlers(take, setOver) };
}

/* ───────── 添加 / 编辑账号 ───────── */

type FieldErr = { field: string; msg: string } | null;

function useAccountForm(open: boolean, editId: number, editing: ReturnType<typeof app.get>["accounts"][number] | undefined, prefill: { email: string; note: string }) {
  const defaultRisk = useStore(app, (s) => s.settings?.default_risk_days ?? 7);
  const [f, setF] = useState<AccountInput>(blank(7));
  const [riskStr, setRiskStr] = useState("7");
  const [initialJson, setInitialJson] = useState("");
  const [more, setMore] = useState(false);
  const [err, setErr] = useState<FieldErr>(null);
  const [busy, setBusy] = useState(false);
  const qr = useQrSecret(setF, setErr);

  useEffect(() => {
    if (!open) return;
    setErr(null);
    qr.reset();
    if (editing) {
      const init: AccountInput = {
        email: editing.email, note: editing.note, login_date: editing.login_date, risk_days: editing.risk_days, pwd_changed_date: editing.pwd_changed_date,
        proxy: editing.proxy, profile_dir: editing.profile_dir, chrome_profile: editing.chrome_profile, password: "", totp_secret: "", refresh_token: "",
        clear_password: false, clear_totp: false,
      };
      setF(init);
      setRiskStr(String(editing.risk_days));
      setInitialJson(JSON.stringify({ ...init, riskStr: String(editing.risk_days) }));
      setMore(!!(editing.proxy || editing.profile_dir || editing.chrome_profile));
    } else {
      const init = { ...blank(defaultRisk), email: prefill.email, note: prefill.note };
      setF(init);
      setRiskStr(String(defaultRisk));
      setInitialJson(JSON.stringify({ ...init, riskStr: String(defaultRisk) }));
      setMore(false);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, editId, prefill.email]);

  const dirty = open && initialJson !== "" && JSON.stringify({ ...f, riskStr }) !== initialJson;
  const set = <K extends keyof AccountInput>(k: K, v: AccountInput[K]) => {
    setF((x) => ({ ...x, [k]: v }));
    if (err?.field === k) setErr(null);
  };
  const close = () => app.set({ sheet: null });

  const submit = async () => {
    const parsedRisk = riskStr.trim() === "" ? NaN : Number(riskStr);
    if (!Number.isInteger(parsedRisk) || parsedRisk < 0) {
      setMore(true);
      setErr({ field: "risk_days", msg: "风控期天数请填 0 或正整数" });
      return;
    }
    if (f.pwd_changed_date && f.login_date && f.pwd_changed_date < f.login_date) {
      setMore(true);
      setErr({ field: "pwd_changed_date", msg: "改密日期不能早于首次登录日期" });
      return;
    }
    setBusy(true);
    setErr(null);
    try {
      const saved = await saveAccount({ ...f, risk_days: parsedRisk }, editId || undefined);
      close();
      toast.ok(editId ? "已保存" : `已添加 ${saved.email}`);
    } catch (e) {
      const msg = errText(e);
      const field = fieldOf(msg, ["email", "login_date", "pwd_changed_date", "risk_days", "proxy", "profile_dir", "chrome_profile", "totp_secret", "refresh_token"]);
      if (["login_date", "pwd_changed_date", "risk_days", "proxy", "profile_dir", "chrome_profile", "refresh_token"].includes(field)) setMore(true);
      setErr({ field, msg });
    } finally {
      setBusy(false);
    }
  };

  return { f, setF, riskStr, setRiskStr, more, setMore, err, setErr, busy, qr, dirty, set, close, submit };
}

interface AccountBasicFieldsProps {
  editId: number;
  editing: ReturnType<typeof app.get>["accounts"][number] | undefined;
  f: AccountInput;
  setF: Dispatch<SetStateAction<AccountInput>>;
  set: <K extends keyof AccountInput>(k: K, v: AccountInput[K]) => void;
  setMore: Dispatch<SetStateAction<boolean>>;
  setErr: Dispatch<SetStateAction<FieldErr>>;
  errOf: (k: string) => string | undefined;
  qr: { over: boolean; busy: boolean };
}

function AccountSecretsRow({ editing, f, setF, set, errOf, qr }: Pick<AccountBasicFieldsProps, "editing" | "f" | "setF" | "set" | "errOf" | "qr">) {
  return (
    <div className="grid grid-cols-1 gap-3.5 sm:grid-cols-2">
      <Field label="密码" hint={editing?.has_password ? (f.clear_password ? "保存后会清除已存的密码" : "已存，留空就不改") : "可选"}>
        {(id) => (
          <div className="relative">
            <TextInput id={id} type="password" autoComplete="new-password" value={f.password} disabled={f.clear_password} onChange={(x) => set("password", x.target.value)} placeholder={editing?.has_password ? "••••••••" : ""} className={editing?.has_password ? "pr-16" : ""} />
            {editing?.has_password && (
              <ClearToggle on={!!f.clear_password} onChange={(v) => setF((prev) => ({ ...prev, clear_password: v, password: v ? "" : prev.password }))} />
            )}
          </div>
        )}
      </Field>
      <Field label="2FA 密钥" error={errOf("totp_secret")} hint={totpHint(editing?.has_totp, f.clear_totp, qr)}>
        {(id) => (
          <div className={cx("relative rounded-[10px]", qr.over && "shadow-[0_0_0_1px_var(--accent),0_0_0_4px_var(--accent-soft)]")}>
            <TextInput
              id={id}
              mono
              value={f.totp_secret}
              disabled={f.clear_totp || qr.busy}
              onChange={(x) => {
                const v = x.target.value;
                set("totp_secret", v);
                if (!f.email && v.startsWith("otpauth://")) {
                  const p = parseSmartLine(v);
                  if (p?.email) set("email", p.email);
                }
              }}
              placeholder={qr.busy ? "正在识别…" : editing?.has_totp ? "已存" : "JBSW Y3DP EHPK 3PXP"}
              aria-invalid={!!errOf("totp_secret")}
              aria-busy={qr.busy}
              className={editing?.has_totp ? "pr-16" : ""}
            />
            {editing?.has_totp && (
              <ClearToggle on={!!f.clear_totp} onChange={(v) => setF((prev) => ({ ...prev, clear_totp: v, totp_secret: v ? "" : prev.totp_secret }))} />
            )}
          </div>
        )}
      </Field>
    </div>
  );
}

function AccountBasicFields({ editId, editing, f, setF, set, setMore, setErr, errOf, qr }: AccountBasicFieldsProps) {
  const handleEmailPaste = (ev: ClipboardEvent<HTMLInputElement>) => {
    if (editId) return;
    const parsed = parseSmartLine(ev.clipboardData.getData("text"));
    if (!parsed) return;
    ev.preventDefault();
    setF((prev) => ({
      ...prev,
      email: parsed.email ?? prev.email,
      password: parsed.password ?? prev.password,
      totp_secret: parsed.totp_secret ?? prev.totp_secret,
      refresh_token: parsed.refresh_token ?? prev.refresh_token,
      note: parsed.note ?? prev.note,
    }));
    if (parsed.refresh_token) setMore(true);
    setErr(null);
    const filled = [parsed.email && "邮箱", parsed.password && "密码", parsed.totp_secret && "2FA", parsed.refresh_token && "Refresh Token", parsed.note && "备注"].filter(Boolean);
    if (filled.length > 1) toast.ok(`已自动填入${filled.join("、")}`);
  };

  return (
    <>
      <Field label="邮箱" error={errOf("email")} hint={!editId ? "支持直接粘贴「邮箱----密码----辅助邮箱----2FA----Refresh Token」整行自动分拣" : undefined}>
        {(id) => (
          <TextInput id={id} type="email" value={f.email} onChange={(x) => set("email", x.target.value)} onPaste={handleEmailPaste} placeholder="name@gmail.com" data-autofocus={!editId || undefined} aria-invalid={!!errOf("email")} />
        )}
      </Field>
      <AccountSecretsRow editing={editing} f={f} setF={setF} set={set} errOf={errOf} qr={qr} />
      <Field label="备注">{(id) => <TextInput id={id} value={f.note} onChange={(x) => set("note", x.target.value)} placeholder="用途、来源、状态…" />}</Field>
    </>
  );
}

function AccountAdvancedFields({
  editing,
  f,
  riskStr,
  setRiskStr,
  set,
  err,
  setErr,
  errOf,
}: {
  editing: ReturnType<typeof app.get>["accounts"][number] | undefined;
  f: AccountInput;
  riskStr: string;
  setRiskStr: Dispatch<SetStateAction<string>>;
  set: <K extends keyof AccountInput>(k: K, v: AccountInput[K]) => void;
  err: FieldErr;
  setErr: Dispatch<SetStateAction<FieldErr>>;
  errOf: (k: string) => string | undefined;
}) {
  return (
    <div className="flex flex-col gap-3.5 pb-1 pt-0.5">
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
        <Field label="首次登录" error={errOf("login_date")}>
          {(id) => <TextInput id={id} type="date" max={todayStr()} value={f.login_date} onChange={(x) => set("login_date", x.target.value)} aria-invalid={!!errOf("login_date")} />}
        </Field>
        <Field label="风控期（天）" error={errOf("risk_days")}>
          {(id) => (
            <TextInput
              id={id}
              inputMode="numeric"
              value={riskStr}
              onChange={(x) => {
                setRiskStr(x.target.value.replace(/[^\d]/g, ""));
                if (err?.field === "risk_days") setErr(null);
              }}
              aria-invalid={!!errOf("risk_days")}
            />
          )}
        </Field>
        <Field label="改密日期" error={errOf("pwd_changed_date")} hint="没改过就空着">
          {(id) => <TextInput id={id} type="date" min={f.login_date || undefined} max={todayStr()} value={f.pwd_changed_date} onChange={(x) => set("pwd_changed_date", x.target.value)} aria-invalid={!!errOf("pwd_changed_date")} />}
        </Field>
      </div>
      <Field label="代理" error={errOf("proxy")} hint="空着就用设置里的默认代理。看额度和开浏览器都走它">
        {(id) => (
          <div className="flex flex-wrap items-center gap-2">
            <TextInput id={id} mono value={f.proxy} onChange={(x) => set("proxy", x.target.value)} placeholder="socks5://127.0.0.1:1080" aria-invalid={!!errOf("proxy")} className="min-w-0 flex-1" />
            <ProxyProbeButton proxy={f.proxy} accountId={editing?.id} />
          </div>
        )}
      </Field>
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-[1fr_140px]">
        <Field label="Chrome 用户数据目录" error={errOf("profile_dir")} hint={editing && !f.profile_dir ? `空着 = ${editing.profile_path}` : "空着 = 程序自带的独立资料"}>
          {(id) => <TextInput id={id} mono value={f.profile_dir} onChange={(x) => set("profile_dir", x.target.value)} aria-invalid={!!errOf("profile_dir")} />}
        </Field>
        <Field label="个人资料文件夹" error={errOf("chrome_profile")}>
          {(id) => <TextInput id={id} value={f.chrome_profile} onChange={(x) => set("chrome_profile", x.target.value)} placeholder="Profile 11" aria-invalid={!!errOf("chrome_profile")} />}
        </Field>
      </div>
      <Field label="Refresh Token" error={errOf("refresh_token")} hint="从别的工具迁过来时粘贴；平时用「授权」就行">
        {(id) => <TextInput id={id} type="password" value={f.refresh_token} onChange={(x) => set("refresh_token", x.target.value)} placeholder={editing ? "留空就不改" : ""} aria-invalid={!!errOf("refresh_token")} />}
      </Field>
    </div>
  );
}

export function AccountSheet() {
  const sheet = useStore(app, (s) => s.sheet);
  const open = sheet?.kind === "add" || sheet?.kind === "edit";
  const editId = sheet?.kind === "edit" ? sheet.id : 0;
  const editing = useStore(app, (s) => (editId ? s.accounts.find((a) => a.id === editId) : undefined));
  const prefill = {
    email: sheet?.kind === "add" && sheet.email ? sheet.email : "",
    note: sheet?.kind === "add" && sheet.note ? sheet.note : "",
  };
  const form = useAccountForm(open, editId, editing, prefill);
  const errOf = (k: string) => (form.err?.field === k ? form.err.msg : undefined);

  return (
    <Sheet
      open={open}
      onClose={form.close}
      dirty={form.dirty}
      title={editId ? "编辑账号" : "添加账号"}
      subtitle={editing?.email}
      footer={
        <>
          <AnimatePresence>
            {form.err && !form.err.field && (
              <motion.p initial={{ opacity: 0 }} animate={{ opacity: 1, transition: fade.in }} exit={{ opacity: 0 }} role="alert" className="min-w-0 flex-1 truncate text-xs text-danger">
                {form.err.msg}
              </motion.p>
            )}
          </AnimatePresence>
          <div className="flex-1" />
          <Button variant="ghost" onClick={form.close}>取消</Button>
          <Button variant="primary" busy={form.busy} onClick={form.submit} kbd={modLabel("↵")}>
            {editId ? "保存" : "添加"}
          </Button>
        </>
      }
    >
      <form
        noValidate
        onSubmit={(ev) => { ev.preventDefault(); void form.submit(); }}
        onKeyDown={(ev) => { if (ev.key === "Enter" && (ev.metaKey || ev.ctrlKey)) { ev.preventDefault(); void form.submit(); } }}
        className="flex flex-col gap-3.5"
        {...form.qr.handlers}
      >
        {!editId && (
          <p className="-mb-1 text-xs text-ink-3">
            一次要加很多个？
            <button type="button" onClick={() => app.set({ sheet: { kind: "bulk" } })} className="ml-1 font-medium text-accent hover:underline">批量导入 →</button>
          </p>
        )}
        <AccountBasicFields editId={editId} editing={editing} f={form.f} setF={form.setF} set={form.set} setMore={form.setMore} setErr={form.setErr} errOf={errOf} qr={form.qr} />
        <button type="button" onClick={() => form.setMore((v) => !v)} aria-expanded={form.more} className="-mx-1 flex items-center gap-1.5 self-start rounded-[6px] px-1 py-0.5 text-sm font-medium text-ink-2 hover:text-ink">
          <motion.span animate={{ rotate: form.more ? 0 : -90 }} transition={spring.snap} className="inline-grid">
            <ChevronDown size={14} strokeWidth={2} />
          </motion.span>
          日期、代理和浏览器
          {!form.more && <span className="font-normal text-ink-3">· 首次登录 {form.f.login_date}，风控期 {form.riskStr || 0} 天</span>}
        </button>
        <Collapse open={form.more}>
          <AccountAdvancedFields editing={editing} f={form.f} riskStr={form.riskStr} setRiskStr={form.setRiskStr} set={form.set} err={form.err} setErr={form.setErr} errOf={errOf} />
        </Collapse>
        <button type="submit" hidden />
      </form>
    </Sheet>
  );
}

function ClearToggle({ on, onChange }: { on: boolean; onChange: (v: boolean) => void }) {
  return (
    <button type="button" onClick={() => onChange(!on)} className={cx("absolute right-1.5 top-1/2 -translate-y-1/2 rounded-[6px] px-1.5 py-0.5 text-xs font-medium transition-colors duration-[120ms]", on ? "bg-danger-soft text-danger" : "text-ink-3 hover:bg-fill hover:text-ink-2")}>
      {on ? "撤销" : "清除"}
    </button>
  );
}

function blank(risk: number): AccountInput {
  return { email: "", note: "", login_date: todayStr(), risk_days: risk, pwd_changed_date: "", proxy: "", profile_dir: "", chrome_profile: "", password: "", totp_secret: "", refresh_token: "" };
}

/* ───────── 设置 ───────── */

function useSettingsForm(open: boolean, settings: Settings | null, switchable: boolean) {
  const [f, setF] = useState<Settings | null>(null);
  const [riskStr, setRiskStr] = useState("7");
  const [threshStr, setThreshStr] = useState("10");
  const [autoStr, setAutoStr] = useState("30");
  const [alertStr, setAlertStr] = useState("20");
  const [initialJson, setInitialJson] = useState("");
  const [err, setErr] = useState<FieldErr>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (!open || !settings) return;
    const init = { ...settings };
    const nums = {
      riskStr: String(settings.default_risk_days),
      threshStr: String(settings.next_threshold ?? 10),
      autoStr: String(settings.auto_refresh_minutes ?? 30),
      alertStr: String(settings.low_quota_alert ?? 20),
    };
    setF(init);
    setRiskStr(nums.riskStr);
    setThreshStr(nums.threshStr);
    setAutoStr(nums.autoStr);
    setAlertStr(nums.alertStr);
    setInitialJson(JSON.stringify({ ...init, ...nums }));
    setErr(null);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  const dirty = Boolean(f && open && initialJson !== "" && JSON.stringify({ ...f, riskStr, threshStr, autoStr, alertStr }) !== initialJson);
  const set = <K extends keyof Settings>(k: K, v: Settings[K]) => {
    setF((x) => (x ? { ...x, [k]: v } : x));
    if (err?.field === k) setErr(null);
  };
  const close = () => app.set({ sheet: null });

  const submit = async () => {
    if (!f) return;
    const parsedRisk = riskStr.trim() === "" ? NaN : Number(riskStr);
    const parsedThresh = threshStr.trim() === "" ? NaN : Number(threshStr);
    const parsedAuto = autoStr.trim() === "" ? NaN : Number(autoStr);
    const parsedAlert = alertStr.trim() === "" ? NaN : Number(alertStr);
    if (!Number.isInteger(parsedRisk) || parsedRisk < 0) return setErr({ field: "default_risk_days", msg: "默认风控期天数请填 0 或正整数" });
    if (!Number.isInteger(parsedAuto) || (parsedAuto !== 0 && (parsedAuto < 5 || parsedAuto > 1440))) return setErr({ field: "auto_refresh_minutes", msg: "自动刷新间隔请填 5–1440 分钟，填 0 表示不自动刷新" });
    if (switchable && (!Number.isInteger(parsedThresh) || parsedThresh < 0 || parsedThresh > 99)) return setErr({ field: "next_threshold", msg: "额度门槛请填 0–99 之间的整数" });
    if (switchable && (!Number.isInteger(parsedAlert) || parsedAlert < 0 || parsedAlert > 99)) return setErr({ field: "low_quota_alert", msg: "低额度提醒请填 0–99 之间的整数，填 0 表示不提醒" });
    setBusy(true);
    try {
      await saveSettings({
        ...f,
        default_risk_days: parsedRisk,
        auto_refresh_minutes: parsedAuto,
        next_threshold: switchable ? parsedThresh : f.next_threshold,
        low_quota_alert: switchable ? parsedAlert : f.low_quota_alert,
      });
      close();
      toast.ok("设置已保存");
    } catch (e) {
      const msg = errText(e);
      setErr({ field: fieldOf(msg, ["default_proxy", "chrome_path", "chrome_user_data", "default_risk_days", "next_threshold", "auto_refresh_minutes", "low_quota_alert"]), msg });
    } finally {
      setBusy(false);
    }
  };

  return { f, riskStr, setRiskStr, threshStr, setThreshStr, autoStr, setAutoStr, alertStr, setAlertStr, err, setErr, busy, dirty, set, close, submit };
}

interface SettingsQuotaSectionProps {
  f: Settings;
  switchable: boolean;
  autoStr: string;
  setAutoStr: Dispatch<SetStateAction<string>>;
  alertStr: string;
  setAlertStr: Dispatch<SetStateAction<string>>;
  err: FieldErr;
  setErr: Dispatch<SetStateAction<FieldErr>>;
  errOf: (k: string) => string | undefined;
  set: <K extends keyof Settings>(k: K, v: Settings[K]) => void;
}

function SettingsQuotaSection({ f, switchable, autoStr, setAutoStr, alertStr, setAlertStr, err, setErr, errOf, set }: SettingsQuotaSectionProps) {
  const alertZero = alertStr.trim() === "0" || alertStr.trim() === "";
  return (
    <Section title="额度">
      <Field label="后台自动刷新" error={errOf("auto_refresh_minutes")} hint="仅刷新客户端正在用的号与已到重置时间的号（附带随机时间抖动防风控），闲置号按需查；填 0 = 不自动刷新">
        {(id) => (
          <label className="flex items-center gap-1.5 whitespace-nowrap text-sm text-ink-2">
            <span>每</span>
            <TextInput id={id} wide={false} inputMode="numeric" value={autoStr} onChange={(x) => { setAutoStr(x.target.value.replace(/[^\d]/g, "").slice(0, 4)); if (err?.field === "auto_refresh_minutes") setErr(null); }} className="h-7 w-16 px-2 text-center tnum" aria-invalid={!!errOf("auto_refresh_minutes")} />
            <span>分钟刷新一次</span>
          </label>
        )}
      </Field>
      {switchable && (
        <>
          <Field label="额度快用完时提醒" error={errOf("low_quota_alert")} hint="客户端正在用的号，Gemini 或 Claude 任一额度低于这个比例时弹系统通知；填 0 = 不提醒">
            {(id) => (
              <label className="flex items-center gap-1.5 whitespace-nowrap text-sm text-ink-2">
                <span>低于</span>
                <TextInput id={id} wide={false} inputMode="numeric" value={alertStr} onChange={(x) => { setAlertStr(x.target.value.replace(/[^\d]/g, "").slice(0, 2)); if (err?.field === "low_quota_alert") setErr(null); }} className="h-7 w-14 px-2 text-center tnum" aria-invalid={!!errOf("low_quota_alert")} />
                <span>% 时提醒</span>
              </label>
            )}
          </Field>
          <div className="flex items-center justify-between gap-3 rounded-[10px] bg-surface-2 px-3 py-2.5 shadow-[inset_0_0_0_0.5px_var(--line)]">
            <div className="min-w-0">
              <p className="text-sm font-medium text-ink">CLI / WSL 低额度自动无感切号</p>
              <p className="mt-0.5 text-xs text-ink-3">
                仅在低于低额度告警阈值时自动接力 CLI / WSL，绝不打断桌面 GUI 编辑器
                {alertZero ? "（需先设置大于 0% 的低额度提醒门槛）" : ""}
              </p>
            </div>
            <Switch checked={Boolean(f.auto_switch_cli)} onChange={(v) => set("auto_switch_cli", v)} label="CLI / WSL 低额度自动无感切号" />
          </div>
        </>
      )}
    </Section>
  );
}

interface SettingsClientSectionProps {
  f: Settings;
  switchable: boolean;
  ideSandbox: boolean;
  threshStr: string;
  setThreshStr: Dispatch<SetStateAction<string>>;
  backed: ClientStatus[];
  err: FieldErr;
  setErr: Dispatch<SetStateAction<FieldErr>>;
  errOf: (k: string) => string | undefined;
  set: <K extends keyof Settings>(k: K, v: Settings[K]) => void;
}

function SettingsClientSection({ f, switchable, ideSandbox, threshStr, setThreshStr, backed, err, setErr, errOf, set }: SettingsClientSectionProps) {
  if (switchable) {
    return (
      <Section title="Antigravity 切号">
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <Field label="IDE 程序路径" hint="空着会自动找">
            {(id) => <TextInput id={id} mono value={f.ide_path} onChange={(x) => set("ide_path", x.target.value)} />}
          </Field>
          <Field label="经典款程序路径" hint="空着会自动找">
            {(id) => <TextInput id={id} mono value={f.classic_path} onChange={(x) => set("classic_path", x.target.value)} />}
          </Field>
        </div>
        <Field label="「切下个」看哪个额度" error={errOf("next_threshold")} hint="只挑已授权、过了风控期、这一项额度（5 小时和每周）都够的号；付费等级高、剩得多、最久没用的优先">
          {() => (
            <div className="flex flex-wrap items-center gap-3">
              <Segmented id="pool" size="sm" items={[{ value: "any", label: "两个都要够" }, { value: "gemini", label: "Gemini" }, { value: "claude", label: "Claude / GPT" }]} value={f.next_pool} onChange={(v) => set("next_pool", v)} />
              <label className="flex shrink-0 items-center gap-1.5 whitespace-nowrap text-sm text-ink-2">
                <span>至少剩</span>
                <TextInput wide={false} inputMode="numeric" value={threshStr} onChange={(x) => { setThreshStr(x.target.value.replace(/[^\d]/g, "").slice(0, 2)); if (err?.field === "next_threshold") setErr(null); }} className="h-7 w-14 px-2 text-center tnum" aria-invalid={!!errOf("next_threshold")} />
                <span>%</span>
              </label>
            </div>
          )}
        </Field>
        {backed.length > 0 && <FingerprintRestore clients={backed} />}
        <SandboxCacheCleanRow />
      </Section>
    );
  }
  if (!ideSandbox) return null;
  return (
    <Section title="Antigravity 沙盒多开">
      <Field label="IDE 程序路径" hint="空着会自动在 /Applications 里查找 Antigravity IDE.app 或 Antigravity.app">
        {(id) => <TextInput id={id} mono value={f.ide_path} onChange={(x) => set("ide_path", x.target.value)} placeholder="/Applications/Antigravity IDE.app" />}
      </Field>
      <SandboxCacheCleanRow />
    </Section>
  );
}

export function SettingsSheet() {
  const open = useStore(app, (s) => s.sheet?.kind === "settings");
  const settings = useStore(app, (s) => s.settings);
  const dataDir = useStore(app, (s) => s.dataDir);
  const defaultUserData = useStore(app, (s) => s.defaultUserData);
  const platform = useStore(app, (s) => s.app?.platform);
  const switchable = useStore(app, () => canSwitch());
  const ideSandbox = useStore(app, () => canIdeSandbox());
  const clients = useStore(app, (s) => s.clients, (a, b) => JSON.stringify(a) === JSON.stringify(b));
  const theme = useThemePref();
  const form = useSettingsForm(open, settings, switchable);
  if (!form.f) return <Sheet open={false} onClose={() => {}} title="">{null}</Sheet>;
  const { f } = form;
  const errOf = (k: string) => (form.err?.field === k ? form.err.msg : undefined);
  const chromeHint = platform === "darwin" ? "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" : "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe";
  const backed = clients.filter((c) => c.has_backup);

  return (
    <Sheet
      open={open}
      onClose={form.close}
      dirty={form.dirty}
      title="设置"
      width={560}
      footer={
        <>
          {form.err && !form.err.field && <p className="min-w-0 flex-1 truncate text-xs text-danger">{form.err.msg}</p>}
          <div className="flex-1" />
          <Button variant="ghost" onClick={form.close}>取消</Button>
          <Button variant="primary" busy={form.busy} onClick={form.submit}>保存</Button>
        </>
      }
    >
      <div className="flex flex-col gap-5">
        <Section title="外观">
          <Segmented<ThemePref> id="theme" full items={[{ value: "system", label: "跟随系统" }, { value: "light", label: "浅色" }, { value: "dark", label: "深色" }]} value={theme} onChange={setThemePref} />
        </Section>
        <Section title="新账号">
          <Field label="默认风控期（天）" error={errOf("default_risk_days")} hint="新加的号默认按这个天数算风控期">
            {(id) => (
              <TextInput id={id} wide={false} inputMode="numeric" value={form.riskStr} onChange={(x) => { form.setRiskStr(x.target.value.replace(/[^\d]/g, "")); if (form.err?.field === "default_risk_days") form.setErr(null); }} className="w-28 tnum" aria-invalid={!!errOf("default_risk_days")} />
            )}
          </Field>
        </Section>
        <Section title="网络">
          <Field label="默认代理" error={errOf("default_proxy")} hint="号没单独设代理时用它；国内访问 Google 一般要填">
            {(id) => (
              <div className="flex flex-wrap items-center gap-2">
                <TextInput id={id} mono value={f.default_proxy} onChange={(x) => form.set("default_proxy", x.target.value)} placeholder="http://127.0.0.1:7890（空着 = 直连）" aria-invalid={!!errOf("default_proxy")} className="min-w-0 flex-1" />
                <ProxyProbeButton proxy={f.default_proxy} />
              </div>
            )}
          </Field>
        </Section>
        <SettingsQuotaSection f={f} switchable={switchable} autoStr={form.autoStr} setAutoStr={form.setAutoStr} alertStr={form.alertStr} setAlertStr={form.setAlertStr} err={form.err} setErr={form.setErr} errOf={errOf} set={form.set} />
        <Section title="浏览器">
          <Field label="Chrome 程序" error={errOf("chrome_path")} hint="空着会自动找">
            {(id) => <TextInput id={id} mono value={f.chrome_path} onChange={(x) => form.set("chrome_path", x.target.value)} placeholder={chromeHint} aria-invalid={!!errOf("chrome_path")} />}
          </Field>
          <Field label="日常 Chrome 资料目录" error={errOf("chrome_user_data")} hint="「从 Chrome 导入」从这里读已登录的资料">
            {(id) => <TextInput id={id} mono value={f.chrome_user_data} onChange={(x) => form.set("chrome_user_data", x.target.value)} placeholder={defaultUserData} aria-invalid={!!errOf("chrome_user_data")} />}
          </Field>
        </Section>
        <SettingsClientSection f={f} switchable={switchable} ideSandbox={ideSandbox} threshStr={form.threshStr} setThreshStr={form.setThreshStr} backed={backed} err={form.err} setErr={form.setErr} errOf={errOf} set={form.set} />
        <Section title="数据">
          <div className="flex items-center gap-2 rounded-[8px] bg-fill px-3 py-2">
            <code className="selectable min-w-0 flex-1 truncate font-mono text-xs text-ink-2">{dataDir}</code>
            <Button size="xs" variant="ghost" icon={Copy} onClick={() => copyPlain(dataDir, "数据目录路径已复制")}>复制路径</Button>
          </div>
          <p className="text-xs text-ink-3">账号、密码和 2FA 都存在这个文件夹里。换电脑时整个文件夹拷走就行。</p>
          <BackupControls />
        </Section>
      </div>
    </Sheet>
  );
}

function Section({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section className="flex flex-col gap-3">
      <h3 className="text-xs font-semibold tracking-[0.02em] text-ink-3">{title}</h3>
      {children}
    </section>
  );
}

function SandboxCacheCleanRow() {
  const [cleaning, setCleaning] = useState(false);
  const run = async () => {
    setCleaning(true);
    try {
      await cleanIdleSandboxCache();
    } catch (e) {
      toast.err(errText(e));
    } finally {
      setCleaning(false);
    }
  };
  return (
    <div className="flex items-center justify-between gap-3 rounded-[8px] bg-fill px-3 py-2">
      <div className="min-w-0">
        <p className="text-xs font-medium text-ink-2">清理闲置 IDE 沙盒缓存</p>
        <p className="text-2xs text-ink-3">释放已关闭沙盒的浏览器与 GPU 缓存，完整保留登录态、机器指纹与历史对话</p>
      </div>
      <Button size="xs" variant="secondary" icon={Sparkles} busy={cleaning} onClick={run}>
        清理缓存
      </Button>
    </div>
  );
}

function FingerprintRestore({ clients }: { clients: ClientStatus[] }) {
  const [target, setTarget] = useState<ClientStatus | null>(null);
  const refs = useRef<Record<string, HTMLButtonElement | null>>({});
  const anchor = useMemo(
    () => ({
      get current() {
        return target ? refs.current[target.target] ?? null : null;
      },
    }),
    [target],
  );
  return (
    <div className="flex flex-col gap-1.5">
      <p className="text-sm font-medium text-ink-2">恢复本机原始设备指纹</p>
      <div className="flex flex-wrap gap-1.5">
        {clients.map((c) => (
          <Button
            key={c.target}
            ref={(el) => {
              refs.current[c.target] = el;
            }}
            size="sm"
            icon={Fingerprint}
            onClick={() => setTarget(c)}
          >
            {CLIENTS[c.target].short}
          </Button>
        ))}
      </div>
      <ConfirmPop
        open={!!target}
        onClose={() => setTarget(null)}
        anchor={anchor as React.RefObject<HTMLElement | null>}
        placement="bottom-start"
        title={target ? `恢复 ${CLIENTS[target.target].name} 的原始指纹？` : ""}
        message={target ? `${target.running ? "会先关掉它，恢复后再打开。" : ""}登录的号不变。` : ""}
        confirmLabel="恢复"
        onConfirm={async () => {
          if (!target) return;
          try {
            const r = await api.restoreFingerprint(target.target);
            if (r.warning) toast.err(`已恢复，但${r.warning}`);
            else toast.ok(`${CLIENTS[target.target].short} 已恢复本机原始指纹`);
          } catch (err) {
            toast.err(errText(err));
          }
        }}
      />
    </div>
  );
}

/* ───────── 从 Chrome 导入 ───────── */

export function ImportSheet() {
  const open = useStore(app, (s) => s.sheet?.kind === "import");
  const [data, setData] = useState<{ user_data: string; profiles: ChromeProfile[] } | null>(null);
  const [loadErr, setLoadErr] = useState("");
  const [permErr, setPermErr] = useState(false);
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [busy, setBusy] = useState(false);

  const load = () => {
    setData(null);
    setLoadErr("");
    setPermErr(false);
    api
      .chromeProfiles()
      .then((r) => {
        const profiles = [...r.profiles].sort((x, y) => (y.created || "").localeCompare(x.created || ""));
        setData({ ...r, profiles });
        const importable = profiles.filter((p) => p.email && !p.account_id);
        setPicked(new Set(importable.length <= 5 ? importable.map((p) => p.dir) : []));
      })
      .catch((e) => {
        setPermErr(e instanceof ApiError && e.status === 403);
        setLoadErr(errText(e));
      });
  };

  useEffect(() => {
    if (!open) return;
    load();
  }, [open]);

  const openFullDiskAccess = () => {
    api.openFullDiskAccess().catch((e) => toast.err(errText(e)));
  };
  const revealApp = () => {
    api.revealApp().catch((e) => toast.err(errText(e)));
  };

  const importable = data?.profiles.filter((p) => p.email && !p.account_id) ?? [];
  const allOn = importable.length > 0 && importable.every((p) => picked.has(p.dir));
  const toggle = (dir: string) =>
    setPicked((s) => {
      const n = new Set(s);
      if (n.has(dir)) n.delete(dir);
      else n.add(dir);
      return n;
    });
  const close = () => app.set({ sheet: null });
  const submit = async () => {
    setBusy(true);
    try {
      const r = await api.importProfiles([...picked]);
      close();
      await reloadAccounts();
      const parts = [r.added ? `加了 ${r.added} 个号` : "", r.existed ? `${r.existed} 个已经在列表里` : ""].filter(Boolean);
      toast.ok(parts.length ? `导入好了：${parts.join("，")}` : "没有导入新的号");
    } catch (e) {
      toast.err(errText(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Sheet
      open={open}
      onClose={close}
      title="从 Chrome 导入"
      subtitle={data?.user_data}
      width={600}
      footer={
        <>
          {importable.length > 0 && (
            <button type="button" onClick={() => setPicked(new Set(allOn ? [] : importable.map((p) => p.dir)))} className="text-sm font-medium text-accent hover:underline">
              {allOn ? "全不选" : `全选 ${importable.length} 个`}
            </button>
          )}
          <div className="flex-1" />
          <Button variant="ghost" onClick={close}>
            取消
          </Button>
          <Button variant="primary" busy={busy} disabled={!picked.size} onClick={submit}>
            {picked.size ? `导入 ${picked.size} 个` : "导入"}
          </Button>
        </>
      }
    >
      <p className="mb-3 text-sm text-ink-2">读取日常 Chrome 里已登录 Google 的资料（邮箱、名字、创建日期、头像）。导入后用程序自带的浏览器打开，Chrome 里的旧资料之后可以删掉。</p>
      {permErr ? (
        <div className="space-y-3 rounded-[10px] bg-danger-soft px-3.5 py-3 text-sm text-ink">
          <p className="font-medium text-danger">macOS 拦截了读取 Chrome 资料目录的权限</p>
          <ol className="list-decimal space-y-1 pl-4 text-xs leading-relaxed text-ink-2">
            <li>点下方「打开系统设置」，进入「隐私与安全性 → 完全磁盘访问权限」。</li>
            <li>开启「谷歌账号管理」的开关；若列表中没有，点「在访达中定位本程序」后直接拖进列表（已有旧条目可关闭重开一次）。</li>
            <li>完全退出并重新打开本程序，再点「从 Chrome 导入」。</li>
          </ol>
          <div className="flex flex-wrap items-center gap-2 pt-0.5">
            <Button variant="primary" size="sm" onClick={openFullDiskAccess}>
              打开系统设置
            </Button>
            <Button variant="ghost" size="sm" onClick={revealApp}>
              在访达中定位本程序
            </Button>
            <Button variant="ghost" size="sm" onClick={load}>
              重新读取
            </Button>
          </div>
        </div>
      ) : loadErr ? (
        <p className="rounded-[8px] bg-danger-soft px-3 py-2 text-sm text-danger">{loadErr}</p>
      ) : !data ? (
        <div className="flex items-center gap-2 py-6 text-sm text-ink-3">
          <Spinner /> 正在读取 Chrome 资料…
        </div>
      ) : data.profiles.length === 0 ? (
        <p className="py-6 text-center text-sm text-ink-3">没找到 Chrome 资料</p>
      ) : (
        <ul className="flex flex-col gap-0.5 rounded-[10px] bg-surface-2 p-1 shadow-[inset_0_0_0_0.5px_var(--line)]">
          {data.profiles.map((p) => {
            const can = !!p.email && !p.account_id;
            const on = picked.has(p.dir);
            return (
              <li key={p.dir}>
                <button
                  type="button"
                  disabled={!can}
                  onClick={() => toggle(p.dir)}
                  aria-pressed={on}
                  className={cx("flex w-full items-center gap-3 rounded-[6px] px-2.5 py-2 text-left transition-colors duration-[120ms]", can ? "hover:bg-fill" : "opacity-50", on && "bg-accent-soft hover:bg-accent-soft")}
                >
                  <span className={cx("grid size-[18px] shrink-0 place-items-center rounded-[5px] transition-colors duration-[120ms]", on ? "bg-accent text-white" : "bg-surface shadow-[inset_0_0_0_1px_var(--line-strong)]")}>
                    <AnimatePresence>
                      {on && (
                        <motion.span initial={{ scale: 0.4, opacity: 0 }} animate={{ scale: 1, opacity: 1, transition: spring.press }} exit={{ scale: 0.4, opacity: 0, transition: fade.out }}>
                          <Check size={12} strokeWidth={3} />
                        </motion.span>
                      )}
                    </AnimatePresence>
                  </span>
                  <Avatar src={p.has_avatar ? `/api/chrome-profiles/${encodeURIComponent(p.dir)}/avatar` : undefined} email={p.email || p.name || "?"} size={28} />
                  <span className="min-w-0 flex-1">
                    <span className="block truncate text-sm font-medium text-ink">{p.email || p.name || p.dir}</span>
                    <span className="block truncate text-xs text-ink-3">{p.name || p.gaia_name || p.dir}</span>
                  </span>
                  <span className="shrink-0 text-right text-xs text-ink-3">
                    {!p.email ? "没登录 Google" : p.account_id ? "已在列表里" : p.created ? `${p.created} 建的` : ""}
                    <span className="block font-mono text-2xs">{p.dir}</span>
                  </span>
                </button>
              </li>
            );
          })}
        </ul>
      )}
    </Sheet>
  );
}

/* ───────── 备份与恢复 ───────── */

function BackupControls() {
  const canUnlock = useStore(app, (s) => s.app?.capabilities.os_unlock ?? true);
  const unlocked = useStore(app, (s) => s.vaultUnlocked);
  const osUser = useStore(app, (s) => s.osUser);
  const [asking, setAsking] = useState(false);
  const [pw, setPw] = useState("");
  const [pwErr, setPwErr] = useState("");
  const [busy, setBusy] = useState<"" | "export" | "restore">("");
  const fileRef = useRef<HTMLInputElement>(null);

  const doExport = async () => {
    setBusy("export");
    try {
      const r = await exportBackup();
      setAsking(false);
      toast.ok(`已导出 ${r.count} 个号，备份文件所在的文件夹已打开`, { action: { label: "复制路径", run: () => copyPlain(r.path, "备份文件路径已复制") } });
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) setAsking(true);
      else toast.err(errText(e));
    } finally {
      setBusy("");
    }
  };
  const confirmPw = async () => {
    if (!pw) return;
    setPwErr("");
    try {
      await unlock(pw);
      setPw("");
    } catch (e) {
      setPwErr(errText(e));
      return;
    }
    await doExport();
  };
  const onFile = async (file: File | undefined) => {
    if (!file) return;
    let data: unknown;
    try {
      data = JSON.parse(await file.text());
    } catch {
      toast.err("读不懂这个文件，请选本程序导出的备份（.json）");
      return;
    }
    setBusy("restore");
    try {
      const r = await restoreBackup(data);
      toast.ok(`恢复好了：新增 ${r.created} 个号，补全 ${r.updated} 个，${r.unchanged} 个没有变化`);
      if (r.failed?.length) toast.err(`${r.failed.length} 个号没能恢复：${r.failed.slice(0, 3).join("；")}${r.failed.length > 3 ? "…" : ""}`);
    } catch (e) {
      toast.err(errText(e));
    } finally {
      setBusy("");
    }
  };

  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center gap-2">
        <Button
          size="sm"
          variant="secondary"
          icon={Share2}
          onClick={() => {
            const checked = activeCheckedIds();
            openShareExport(checked.length ? checked : visibleAccounts(app.get()).map((a) => a.id));
          }}
        >
          导出跨机分享包…
        </Button>
        <Button size="sm" variant="secondary" icon={FileUp} onClick={() => app.set({ sheet: { kind: "share_import" } })}>
          导入分享包…
        </Button>
        <Button size="sm" variant="ghost" icon={Download} busy={busy === "export"} disabled={!canUnlock} onClick={() => (unlocked ? doExport() : setAsking(true))}>
          全量备份本机
        </Button>
        <Button size="sm" variant="ghost" icon={Upload} busy={busy === "restore"} onClick={() => fileRef.current?.click()}>
          从本机备份恢复
        </Button>
        <input
          ref={fileRef}
          type="file"
          accept=".json,application/json"
          className="hidden"
          onChange={(ev) => {
            onFile(ev.target.files?.[0]);
            ev.target.value = "";
          }}
        />
      </div>
      <Collapse open={asking && canUnlock}>
        <div className="flex flex-col gap-1.5 rounded-[8px] bg-fill px-3 py-2.5">
          <p className="text-xs text-ink-2">备份里有明文密码，导出前先输入电脑{osUser ? `（${osUser}）` : ""}的登录密码。</p>
          <div className="flex items-center gap-2">
            <TextInput
              type="password"
              value={pw}
              onChange={(x) => {
                setPw(x.target.value);
                setPwErr("");
              }}
              onKeyDown={(ev) => {
                if (ev.key === "Enter") {
                  ev.preventDefault();
                  confirmPw();
                }
              }}
              aria-invalid={!!pwErr}
              className="h-7"
            />
            <Button size="sm" variant="primary" disabled={!pw} busy={busy === "export"} onClick={confirmPw}>
              验证并导出
            </Button>
          </div>
          {pwErr && <p className="text-xs text-danger">{pwErr}</p>}
        </div>
      </Collapse>
      <p className="text-xs text-ink-3">
        {canUnlock
          ? "导出账号、密码、2FA、Refresh Token、设备指纹、会员权益和设置，存到数据目录的 backups 文件夹。恢复时已有的号只补空着的字段，不覆盖现有数据。"
          : "这个系统没法验证电脑密码，不能导出含密码的备份；恢复仍可用。"}
      </p>
    </div>
  );
}

/* ───────── 批量导入 ───────── */

const importStatusText: Record<ImportResult["status"], string> = {
  created: "已添加",
  updated: "已补全空着的字段",
  unchanged: "已在列表里，没有要补的",
  error: "失败",
  skipped: "没导入",
};

export function BulkImportSheet() {
  const open = useStore(app, (s) => s.sheet?.kind === "bulk");
  const accounts = useStore(app, (s) => s.accounts);
  const [text, setText] = useState("");
  const [results, setResults] = useState<ImportResult[] | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (open) {
      setText("");
      setResults(null);
    }
  }, [open]);

  const rows = useMemo(() => parseImportText(text), [text]);
  const existing = useMemo(() => new Set(accounts.map((a) => a.email.toLowerCase())), [accounts]);
  const items = rows.flatMap((r) => (r.item ? [r.item] : []));
  const close = () => app.set({ sheet: null });
  const submit = async () => {
    setBusy(true);
    try {
      setResults(await importAccounts(items));
    } catch (e) {
      toast.err(errText(e));
    } finally {
      setBusy(false);
    }
  };

  const count = (st: ImportResult["status"]) => results?.filter((r) => r.status === st).length ?? 0;
  const tokenOk = results?.filter((r) => r.token === "ok").length ?? 0;
  const tokenBad = results?.filter((r) => r.token === "bad").length ?? 0;

  return (
    <Sheet
      open={open}
      onClose={close}
      dirty={!results && text.trim() !== ""}
      title="批量导入"
      width={720}
      footer={
        results ? (
          <>
            <div className="flex-1" />
            <Button
              variant="ghost"
              onClick={() => {
                setResults(null);
                setText("");
              }}
            >
              继续导入
            </Button>
            <Button variant="primary" onClick={close}>
              完成
            </Button>
          </>
        ) : (
          <>
            {busy && <p className="min-w-0 flex-1 truncate text-xs text-ink-3">正在导入，并逐个验证 Refresh Token 能不能用…</p>}
            <div className="flex-1" />
            <Button variant="ghost" onClick={close}>
              取消
            </Button>
            <Button variant="primary" busy={busy} disabled={!items.length} onClick={submit}>
              {items.length ? `导入 ${items.length} 个` : "导入"}
            </Button>
          </>
        )
      }
    >
      {results ? (
        <div className="flex flex-col gap-3">
          <p className="text-sm text-ink-2">
            新增 {count("created")} 个，补全 {count("updated")} 个，{count("unchanged")} 个没有变化
            {count("error") > 0 && <span className="text-danger">，{count("error")} 个失败</span>}
            {count("skipped") > 0 && <span className="text-danger">，{count("skipped")} 个 Token 查不出邮箱，没导入</span>}
            {(tokenOk > 0 || tokenBad > 0) && (
              <>
                ；Refresh Token {tokenOk} 个能用
                {tokenBad > 0 && <span className="text-danger">，{tokenBad} 个不能用（需要在列表里重新「授权」）</span>}
              </>
            )}
          </p>
          <ul className="flex flex-col gap-0.5 rounded-[10px] bg-surface-2 p-1 shadow-[inset_0_0_0_0.5px_var(--line)]">
            {results.map((r, i) => (
              <li key={i} className="flex items-start gap-3 rounded-[6px] px-2.5 py-1.5 text-sm">
                <span className="min-w-0 flex-1 truncate font-medium text-ink">{r.email}</span>
                <span className="flex shrink-0 flex-col items-end text-right text-xs">
                  <span className={r.status === "error" || r.status === "skipped" ? "text-danger" : r.status === "unchanged" ? "text-ink-3" : "text-ok"}>
                    {importStatusText[r.status]}
                    {r.error ? `：${r.error}` : ""}
                  </span>
                  {r.token === "ok" && <span className="text-ok">Token 能用，额度已查到</span>}
                  {r.token === "bad" && <span className="max-w-[360px] text-danger">{r.token_error}</span>}
                </span>
              </li>
            ))}
          </ul>
        </div>
      ) : (
        <div className="flex flex-col gap-3">
          <p className="text-sm text-ink-2">
            一行一个号，用 <code className="font-mono text-xs">----</code>、制表符（直接从 Excel 复制）或 <code className="font-mono text-xs">|</code> 分隔，顺序随意。
            自动认出邮箱、密码、2FA 密钥和 <code className="font-mono text-xs">1//</code> 开头的 Refresh Token，第二个邮箱记为辅助邮箱放进备注。
            只贴 Refresh Token 也行，导入时用它查出邮箱，查不出的不导入。已在列表里的号只补空着的字段，不覆盖已有的。
          </p>
          <textarea
            value={text}
            onChange={(x) => setText(x.target.value)}
            spellCheck={false}
            data-autofocus
            placeholder={"name@gmail.com----密码----辅助邮箱@outlook.com----2FA密钥----1//0xxxxxxxx\nother@gmail.com----密码"}
            className="h-40 w-full resize-y rounded-[10px] bg-fill px-3 py-2 font-mono text-xs text-ink outline-none placeholder:text-ink-3 focus:bg-surface focus:shadow-[0_0_0_1px_var(--accent),0_0_0_4px_var(--accent-soft)]"
          />
          {rows.length > 0 && (
            <ul className="flex flex-col gap-0.5 rounded-[10px] bg-surface-2 p-1 shadow-[inset_0_0_0_0.5px_var(--line)]">
              {rows.map((r) => (
                <li key={r.line} className="flex items-center gap-2 rounded-[6px] px-2.5 py-1.5 text-sm">
                  <span className="w-7 shrink-0 text-right text-2xs text-ink-3 tnum">{r.line}</span>
                  {r.item ? (
                    <>
                      {r.item.email ? (
                        <span className="min-w-0 flex-1 truncate font-medium text-ink">{r.item.email}</span>
                      ) : (
                        <span className="min-w-0 flex-1 truncate text-ink-3">导入时用 Token 查邮箱</span>
                      )}
                      <span className="flex shrink-0 items-center gap-1">
                        {r.item.password && <FieldChip>密码</FieldChip>}
                        {r.item.totp_secret && <FieldChip>2FA</FieldChip>}
                        {r.item.refresh_token && <FieldChip>Token</FieldChip>}
                      </span>
                      {r.item.note && (
                        <span className="max-w-[180px] shrink truncate text-xs text-ink-3" title={r.item.note}>
                          {r.item.note}
                        </span>
                      )}
                      <span
                        className={cx("w-[88px] shrink-0 text-right text-xs", !r.item.email ? "text-ink-3" : existing.has(r.item.email) ? "text-warn" : "text-ok")}
                      >
                        {!r.item.email ? "待确认" : existing.has(r.item.email) ? "已有，只补空的" : "新号"}
                      </span>
                    </>
                  ) : (
                    <span className="min-w-0 flex-1 truncate text-xs text-danger">{r.problem}</span>
                  )}
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
    </Sheet>
  );
}

function FieldChip({ children }: { children: React.ReactNode }) {
  return <span className="rounded-[5px] bg-accent-soft px-1.5 py-px text-2xs font-medium text-accent">{children}</span>;
}
