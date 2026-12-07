import { AnimatePresence, motion } from "motion/react";
import { Check, Copy, Eye, EyeOff, FileUp, Lock, Share2, ShieldCheck, Upload } from "lucide-react";
import { useEffect, useMemo, useRef, useState, type DragEvent } from "react";
import { ApiError, api } from "../lib/api";
import {
  activeCheckedIds, app, copyPlain, exportSharePackage, importSharePackage, runExportRtJson, unlock, visibleAccounts,
} from "../lib/app";
import { fade, spring } from "../lib/motion";
import { useStore } from "../lib/store";
import { errText, toast } from "../lib/toast";
import type { ShareConflictMode, SharePreviewItem, SharePreviewResponse } from "../lib/types";
import { Button, Spinner, cx } from "../ui/button";
import { Avatar, Pill, TagChip, TierBadge, tagHue } from "../ui/display";
import { Collapse, Field, Segmented, Switch, TextInput } from "../ui/form";
import { Sheet } from "../ui/overlay";

function fmtIsoDate(iso: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/* ───────── 导出跨机分享包（账号已在主列表选定，弹窗不再重复选号） ───────── */

export function ShareExportSheet() {
  const sheet = useStore(app, (s) => (s.sheet?.kind === "share_export" ? s.sheet : null));
  const open = !!sheet;
  const accounts = useStore(app, visibleAccounts);
  const canUnlock = useStore(app, (s) => s.app?.capabilities.os_unlock ?? true);
  const unlocked = useStore(app, (s) => s.vaultUnlocked);
  const osUser = useStore(app, (s) => s.osUser);

  const [targetIds, setTargetIds] = useState<number[]>([]);
  const [incCreds, setIncCreds] = useState(true);
  const [incAuth, setIncAuth] = useState(true);
  const [incPerks, setIncPerks] = useState(true);
  const [incProxy, setIncProxy] = useState(false);
  const [passphrase, setPassphrase] = useState("");
  const [showPass, setShowPass] = useState(false);
  const [askingUnlock, setAskingUnlock] = useState(false);
  const [osPw, setOsPw] = useState("");
  const [osPwErr, setOsPwErr] = useState("");
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (!open) return;
    const visIds = new Set(accounts.map((a) => a.id));
    const init = (sheet?.initialIds ?? activeCheckedIds()).filter((id) => visIds.has(id));
    setTargetIds(init);
    setIncCreds(canUnlock);
    setIncAuth(true);
    setIncPerks(true);
    setIncProxy(false);
    setPassphrase("");
    setShowPass(false);
    setAskingUnlock(false);
    setOsPw("");
    setOsPwErr("");
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  const targetAccounts = useMemo(() => {
    const byId = new Map(accounts.map((a) => [a.id, a]));
    return targetIds.flatMap((id) => {
      const a = byId.get(id);
      return a ? [a] : [];
    });
  }, [accounts, targetIds]);

  const selectedHasPassword = useMemo(
    () => targetAccounts.some((a) => a.has_password || a.has_pending_password),
    [targetAccounts],
  );

  const close = () => app.set({ sheet: null });

  const doExport = async () => {
    if (!targetAccounts.length) return;
    setBusy(true);
    try {
      const r = await exportSharePackage({
        ids: targetAccounts.map((a) => a.id),
        include_credentials: incCreds,
        include_auth: incAuth,
        include_perks: incPerks,
        include_proxy: incProxy,
        passphrase,
      });
      setAskingUnlock(false);
      close();
      toast.ok(
        `已导出 ${r.count} 个号${r.encrypted ? "（已加密）" : ""}，所在文件夹已打开`,
        { action: { label: "复制路径", run: () => copyPlain(r.path, "分享包路径已复制") } },
      );
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) {
        setAskingUnlock(true);
      } else {
        toast.err(errText(e));
      }
    } finally {
      setBusy(false);
    }
  };

  const confirmUnlockAndExport = async () => {
    if (!osPw) return;
    setOsPwErr("");
    setBusy(true);
    try {
      await unlock(osPw);
      setOsPw("");
    } catch (e) {
      setOsPwErr(errText(e));
      setBusy(false);
      return;
    }
    await doExport();
  };

  const onPrimaryClick = () => {
    if (incCreds && selectedHasPassword && !unlocked) {
      if (!canUnlock) {
        toast.err("当前系统不支持验证电脑登录密码，请先关闭「登录密码与 2FA 密钥」后再导出");
        return;
      }
      setAskingUnlock(true);
      return;
    }
    void doExport();
  };

  const previewEmails = targetAccounts.slice(0, 3).map((a) => a.email).join("、");

  return (
    <Sheet
      open={open}
      onClose={close}
      title="导出跨机分享包"
      subtitle="打包列表已勾选的账号，导给另一台 Windows / macOS 的 g-manage"
      width={500}
      footer={
        <>
          <span className="text-xs text-ink-3 tnum">
            将导出 <strong className="font-semibold text-ink">{targetAccounts.length}</strong> 个号
          </span>
          <div className="flex-1" />
          <Button variant="ghost" onClick={close}>
            取消
          </Button>
          <Button variant="primary" icon={Share2} busy={busy} disabled={!targetAccounts.length} onClick={onPrimaryClick}>
            {targetAccounts.length ? `导出 ${targetAccounts.length} 个号` : "导出分享包"}
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-4">
        {/* 顶部只读展示已在列表选好的目标账号摘要 */}
        <div className="flex items-center gap-2.5 rounded-[10px] bg-surface-2 px-3 py-2.5 shadow-[inset_0_0_0_0.5px_var(--line)]">
          <div className="flex -space-x-1.5 shrink-0">
            {targetAccounts.slice(0, 3).map((a) => (
              <Avatar
                key={a.id}
                src={a.has_avatar ? `/api/accounts/${a.id}/avatar` : undefined}
                email={a.email}
                size={24}
                className="ring-2 ring-[var(--surface-2)]"
              />
            ))}
          </div>
          <div className="min-w-0 flex-1">
            <p className="text-sm font-medium text-ink tnum">
              已在列表选定 {targetAccounts.length} 个账号
            </p>
            {previewEmails && (
              <p className="truncate text-xs text-ink-3">
                {previewEmails}
                {targetAccounts.length > 3 ? ` 等 ${targetAccounts.length} 个号` : ""}
              </p>
            )}
          </div>
        </div>

        {/* 1. 包含的数据开关 */}
        <section className="flex flex-col gap-2">
          <span className="text-xs font-semibold tracking-[0.02em] text-ink-3">1. 包含哪些内容</span>
          <div className="flex flex-col divide-y divide-[var(--line)] rounded-[10px] bg-surface-2 px-3 py-1 shadow-[inset_0_0_0_0.5px_var(--line)]">
            <OptionRow
              title="登录密码与 2FA 密钥"
              desc={
                canUnlock
                  ? "包含密码、历史改密记录与 2FA 动态码密钥；关闭后无需验证电脑密码，适合只发 IDE 授权"
                  : "当前系统不支持验证电脑登录密码，仅可导出不含密码的分享包"
              }
              checked={incCreds}
              disabled={!canUnlock}
              onChange={(v) => {
                setIncCreds(v);
                if (!v) setAskingUnlock(false);
              }}
            />
            <OptionRow
              title="Antigravity 授权与额度快照"
              desc="包含 Refresh Token、设备指纹与最新额度，对方导入后可直接看额度、切号，免二次扫码登录"
              checked={incAuth}
              onChange={setIncAuth}
            />
            <OptionRow
              title="会员权益、账期与家庭组台账"
              desc="包含订阅续费日、Flow / Colab / API 赠金、家庭组坑位名册、账号头像与标签配色"
              checked={incPerks}
              onChange={setIncPerks}
            />
            <OptionRow
              title="单号代理配置"
              desc="默认关闭，防止把你自用的独享节点地址一并泄露给别人；给自己换电脑时可打开"
              checked={incProxy}
              onChange={setIncProxy}
            />
          </div>
          <p className="text-xs text-ink-3">本机 Chrome 路径等机器绑定目录会自动剥离，Windows 与 macOS 双向通用。</p>
        </section>

        {/* 2. 可选提取口令 */}
        <section className="flex flex-col gap-1.5">
          <Field
            label="2. 提取口令（可选，推荐跨微信/群聊发送时设置）"
            hint="填写后采用 AES-256-GCM 加密，对方拖入分享包时必须输入同一口令才能预览和导入；留空则不加密"
          >
            {(id) => (
              <div className="relative">
                <TextInput
                  id={id}
                  type={showPass ? "text" : "password"}
                  value={passphrase}
                  onChange={(e) => setPassphrase(e.target.value)}
                  placeholder="留空不加密；或设一个口令发给对方…"
                  className="pr-9"
                />
                <button
                  type="button"
                  aria-label={showPass ? "隐藏口令" : "显示口令"}
                  onClick={() => setShowPass((v) => !v)}
                  className="absolute right-1.5 top-1/2 grid size-6 -translate-y-1/2 place-items-center rounded-[6px] text-ink-3 transition-colors duration-[120ms] hover:bg-fill-strong hover:text-ink-2"
                >
                  {showPass ? <EyeOff size={14} strokeWidth={1.9} /> : <Eye size={14} strokeWidth={1.9} />}
                </button>
              </div>
            )}
          </Field>
        </section>

        {/* 包含明文密码且当前未解锁时，原地验证系统密码 */}
        <Collapse open={askingUnlock && canUnlock && incCreds && selectedHasPassword}>
          <div className="flex flex-col gap-1.5 rounded-[10px] bg-fill px-3.5 py-2.5">
            <p className="text-xs text-ink-2">
              分享包将包含所选账号的登录密码，请先输入本机{osUser ? `（${osUser}）` : ""}的电脑登录密码确认身份：
            </p>
            <div className="flex items-center gap-2">
              <TextInput
                type="password"
                value={osPw}
                onChange={(e) => {
                  setOsPw(e.target.value);
                  setOsPwErr("");
                }}
                onKeyDown={(e) => {
                  if (e.key === "Enter") {
                    e.preventDefault();
                    void confirmUnlockAndExport();
                  }
                }}
                placeholder="电脑开机密码"
                aria-invalid={!!osPwErr}
                className="h-7"
              />
              <Button size="sm" variant="primary" disabled={!osPw} busy={busy} onClick={confirmUnlockAndExport}>
                验证并导出
              </Button>
            </div>
            {osPwErr && <p className="text-xs text-danger">{osPwErr}</p>}
          </div>
        </Collapse>
      </div>
    </Sheet>
  );
}

/* ───────── 首次未解锁时导出 RTjson 的轻量密码验证窗 ───────── */

export function RtUnlockSheet() {
  const sheet = useStore(app, (s) => (s.sheet?.kind === "rt_unlock" ? s.sheet : null));
  const open = !!sheet;
  const osUser = useStore(app, (s) => s.osUser);
  const platform = useStore(app, (s) => s.app?.platform);
  const os = platform === "darwin" ? "Mac" : "Windows";

  const [pw, setPw] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const inputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    if (!open) return;
    setPw("");
    setErr("");
    setBusy(false);
    const t = setTimeout(() => inputRef.current?.focus(), 50);
    return () => clearTimeout(t);
  }, [open]);

  const close = () => app.set({ sheet: null });

  const submit = async () => {
    if (!pw || busy || !sheet) return;
    const ids = sheet.ids;
    setBusy(true);
    setErr("");
    try {
      await unlock(pw);
      setPw("");
      close();
      await runExportRtJson(ids);
    } catch (e) {
      setErr(errText(e));
      requestAnimationFrame(() => inputRef.current?.select());
    } finally {
      setBusy(false);
    }
  };

  return (
    <Sheet
      open={open}
      onClose={close}
      title="验证电脑密码以复制 RTjson"
      subtitle={`即将按「邮箱----密码----2FA----RT」复制已选的 ${sheet?.ids.length ?? 0} 个号`}
      width={420}
      footer={
        <>
          <div className="flex-1" />
          <Button variant="ghost" onClick={close}>
            取消
          </Button>
          <Button variant="primary" icon={Copy} busy={busy} disabled={!pw} onClick={submit}>
            验证并复制
          </Button>
        </>
      }
    >
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void submit();
        }}
        className="flex flex-col gap-2.5"
      >
        <p className="text-xs leading-relaxed text-ink-2">
          复制内容包含明文密码与原始 2FA 密钥。请输入 {os} 用户{osUser ? <strong className="mx-0.5 font-medium text-ink">{osUser}</strong> : ""}的登录密码{os === "Windows" ? "（不是 PIN）" : ""}，本次运行期间验证一次即可。
        </p>
        <TextInput
          ref={inputRef}
          type="password"
          value={pw}
          onChange={(e) => {
            setPw(e.target.value);
            setErr("");
          }}
          placeholder={`${os} 登录密码`}
          aria-invalid={!!err}
        />
        {err && <p className="text-xs text-danger">{err}</p>}
      </form>
    </Sheet>
  );
}

/* ───────── 导入跨机分享包 ───────── */

export function ShareImportSheet() {
  const sheet = useStore(app, (s) => (s.sheet?.kind === "share_import" ? s.sheet : null));
  const open = !!sheet;
  const tagColors = useStore(app, (s) => s.settings?.tag_colors);

  const [fileName, setFileName] = useState("");
  const [rawText, setRawText] = useState("");
  const [passphrase, setPassphrase] = useState("");
  const [showPass, setShowPass] = useState(false);
  const [preview, setPreview] = useState<SharePreviewResponse | null>(null);
  const [pickedEmails, setPickedEmails] = useState<Set<string>>(new Set());
  const [mode, setMode] = useState<ShareConflictMode>("fill");
  const [errMsg, setErrMsg] = useState("");
  const [loadingPreview, setLoadingPreview] = useState(false);
  const [importing, setImporting] = useState(false);
  const [dragOver, setDragOver] = useState(false);
  const fileRef = useRef<HTMLInputElement>(null);

  const resetAll = () => {
    setFileName("");
    setRawText("");
    setPassphrase("");
    setShowPass(false);
    setPreview(null);
    setPickedEmails(new Set());
    setMode("fill");
    setErrMsg("");
    setLoadingPreview(false);
    setImporting(false);
    setDragOver(false);
  };

  const inspectRaw = async (text: string, name: string, pw: string) => {
    setLoadingPreview(true);
    setErrMsg("");
    try {
      const res = await api.previewShare(text, pw);
      setRawText(text);
      setFileName(name);
      setPreview(res);
      if (!res.needs_passphrase && res.accounts) {
        setPickedEmails(new Set(res.accounts.map((x) => x.email)));
      }
    } catch (e) {
      setErrMsg(errText(e));
      if (!rawText) {
        setRawText("");
        setFileName("");
      }
    } finally {
      setLoadingPreview(false);
    }
  };

  const loadFile = async (file: File | null | undefined) => {
    if (!file) return;
    setPassphrase("");
    setPreview(null);
    setErrMsg("");
    try {
      const text = await file.text();
      await inspectRaw(text, file.name, "");
    } catch {
      setErrMsg("读取文件失败，请确认文件没有损坏");
    }
  };

  useEffect(() => {
    if (!open) return;
    resetAll();
    if (sheet?.initialFile) {
      void loadFile(sheet.initialFile);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, sheet?.initialFile]);

  const close = () => app.set({ sheet: null });

  const submitDecrypt = () => {
    if (!rawText || !passphrase) return;
    void inspectRaw(rawText, fileName, passphrase);
  };

  const items: SharePreviewItem[] = preview?.accounts ?? [];
  const existingCount = items.filter((x) => x.exists).length;
  const newItems = items.filter((x) => !x.exists);
  const allOn = items.length > 0 && items.every((x) => pickedEmails.has(x.email));

  const toggleEmail = (email: string) =>
    setPickedEmails((prev) => {
      const next = new Set(prev);
      if (next.has(email)) next.delete(email);
      else next.add(email);
      return next;
    });

  const doImport = async () => {
    if (!rawText || !pickedEmails.size) return;
    setImporting(true);
    setErrMsg("");
    try {
      const r = await importSharePackage(rawText, {
        passphrase,
        emails: [...pickedEmails],
        mode,
      });
      close();
      const parts = [
        r.created ? `新增 ${r.created} 个` : "",
        r.updated ? `${mode === "overwrite" ? "更新" : "补全"} ${r.updated} 个` : "",
        r.unchanged ? `${r.unchanged} 个无变化` : "",
      ].filter(Boolean);
      toast.ok(parts.length ? `分享包已导入：${parts.join("，")}` : "导入完成，没有新增变化");
      if (r.failed?.length) {
        toast.err(`${r.failed.length} 个号未成功：${r.failed.slice(0, 3).join("；")}${r.failed.length > 3 ? "…" : ""}`);
      }
    } catch (e) {
      setErrMsg(errText(e));
    } finally {
      setImporting(false);
    }
  };

  const onDropZone = (ev: DragEvent<HTMLDivElement>) => {
    ev.preventDefault();
    setDragOver(false);
    const f = ev.dataTransfer?.files?.[0];
    if (f) void loadFile(f);
  };

  const readyToImport = !!preview && !preview.needs_passphrase && items.length > 0;

  return (
    <Sheet
      open={open}
      onClose={close}
      title="导入跨机分享包"
      subtitle="预览账号内容与冲突情况后再入库，兼容 .gam 分享包与 .json 备份文件"
      width={640}
      footer={
        <>
          {readyToImport && (
            <div className="flex items-center gap-2.5 text-xs">
              <button
                type="button"
                onClick={() => setPickedEmails(allOn ? new Set() : new Set(items.map((x) => x.email)))}
                className="font-medium text-accent hover:underline"
              >
                {allOn ? "全不选" : `全选 (${items.length})`}
              </button>
              {newItems.length > 0 && existingCount > 0 && (
                <button
                  type="button"
                  onClick={() => setPickedEmails(new Set(newItems.map((x) => x.email)))}
                  className="font-medium text-ink-2 hover:text-ink hover:underline"
                >
                  只选新号 ({newItems.length})
                </button>
              )}
            </div>
          )}
          <div className="flex-1" />
          <Button variant="ghost" onClick={close}>
            取消
          </Button>
          {readyToImport && (
            <Button variant="primary" icon={Upload} busy={importing} disabled={!pickedEmails.size} onClick={doImport}>
              {pickedEmails.size ? `导入 ${pickedEmails.size} 个号` : "导入"}
            </Button>
          )}
        </>
      }
    >
      <input
        ref={fileRef}
        type="file"
        accept=".gam,.json,application/json"
        className="hidden"
        onChange={(ev) => {
          void loadFile(ev.target.files?.[0]);
          ev.target.value = "";
        }}
      />

      <div className="flex flex-col gap-3.5">
        {!preview ? (
          <div
            onDragEnter={(e) => {
              e.preventDefault();
              setDragOver(true);
            }}
            onDragOver={(e) => {
              e.preventDefault();
              e.dataTransfer.dropEffect = "copy";
              setDragOver(true);
            }}
            onDragLeave={(e) => {
              if (e.relatedTarget instanceof Node && e.currentTarget.contains(e.relatedTarget)) return;
              setDragOver(false);
            }}
            onDrop={onDropZone}
            onClick={() => fileRef.current?.click()}
            role="button"
            tabIndex={0}
            onKeyDown={(e) => {
              if (e.key === "Enter" || e.key === " ") {
                e.preventDefault();
                fileRef.current?.click();
              }
            }}
            className={cx(
              "flex cursor-pointer flex-col items-center justify-center gap-2 rounded-[12px] px-6 py-9 text-center outline-none transition-[box-shadow,background-color] duration-[120ms]",
              dragOver
                ? "bg-accent-soft shadow-[inset_0_0_0_1.5px_var(--accent)]"
                : "bg-surface-2 shadow-[inset_0_0_0_1px_var(--line-strong)] hover:bg-fill",
            )}
          >
            {loadingPreview ? (
              <div className="flex items-center gap-2 py-2 text-sm text-ink-2">
                <Spinner /> 正在解析分享包…
              </div>
            ) : (
              <>
                <span className="grid size-10 place-items-center rounded-full bg-fill text-accent">
                  <FileUp size={20} strokeWidth={1.9} />
                </span>
                <p className="text-base font-medium text-ink">把 .gam 或 .json 文件拖到这里，或点击选择</p>
                <p className="text-xs text-ink-3">平时也可以直接把分享包拖进主窗口任意位置一键呼出预览</p>
              </>
            )}
          </div>
        ) : preview.needs_passphrase ? (
          <div className="flex flex-col gap-3 rounded-[12px] bg-surface-2 p-4 shadow-[inset_0_0_0_0.5px_var(--line)]">
            <div className="flex items-start justify-between gap-3">
              <div className="flex items-center gap-2.5 min-w-0">
                <span className="grid size-8 shrink-0 place-items-center rounded-full bg-accent-soft text-accent">
                  <Lock size={15} strokeWidth={2.1} />
                </span>
                <div className="min-w-0">
                  <p className="truncate text-sm font-semibold text-ink">{fileName || "加密分享包"}</p>
                  <p className="text-xs text-ink-3">
                    AES-256 加密保护{preview.exported_at ? ` · 导出于 ${fmtIsoDate(preview.exported_at)}` : ""}
                  </p>
                </div>
              </div>
              <Button size="xs" variant="ghost" onClick={() => fileRef.current?.click()}>
                换个文件
              </Button>
            </div>
            <Field label="请输入发送方提供的提取口令">
              {(id) => (
                <div className="flex items-center gap-2">
                  <div className="relative flex-1">
                    <TextInput
                      id={id}
                      data-autofocus
                      type={showPass ? "text" : "password"}
                      value={passphrase}
                      onChange={(e) => {
                        setPassphrase(e.target.value);
                        setErrMsg("");
                      }}
                      onKeyDown={(e) => {
                        if (e.key === "Enter") {
                          e.preventDefault();
                          submitDecrypt();
                        }
                      }}
                      placeholder="输入口令解密预览…"
                      aria-invalid={!!errMsg}
                      className="pr-9"
                    />
                    <button
                      type="button"
                      aria-label={showPass ? "隐藏口令" : "显示口令"}
                      onClick={() => setShowPass((v) => !v)}
                      className="absolute right-1.5 top-1/2 grid size-6 -translate-y-1/2 place-items-center rounded-[6px] text-ink-3 hover:bg-fill-strong hover:text-ink-2"
                    >
                      {showPass ? <EyeOff size={14} strokeWidth={1.9} /> : <Eye size={14} strokeWidth={1.9} />}
                    </button>
                  </div>
                  <Button variant="primary" disabled={!passphrase} busy={loadingPreview} onClick={submitDecrypt}>
                    解密预览
                  </Button>
                </div>
              )}
            </Field>
          </div>
        ) : (
          <>
            {/* 顶部摘要卡片 */}
            <div className="flex flex-col gap-2.5 rounded-[12px] bg-surface-2 px-3.5 py-3 shadow-[inset_0_0_0_0.5px_var(--line)]">
              <div className="flex items-center justify-between gap-2">
                <div className="flex min-w-0 items-center gap-2">
                  <ShieldCheck size={16} strokeWidth={2} className="shrink-0 text-ok" />
                  <span className="truncate text-sm font-semibold text-ink">{fileName || "分享包"}</span>
                  {preview.encrypted && <Pill tone="accent">已验证口令</Pill>}
                  {preview.from_legacy && <Pill tone="neutral">v1 备份兼容</Pill>}
                </div>
                <Button size="xs" variant="ghost" onClick={() => fileRef.current?.click()}>
                  换个文件
                </Button>
              </div>
              <div className="flex flex-wrap items-center gap-1.5 text-xs text-ink-3">
                <span className="tnum">
                  共 <strong className="font-semibold text-ink">{items.length}</strong> 个账号（新号{" "}
                  <strong className="font-semibold text-ok">{newItems.length}</strong>，本机已有{" "}
                  <strong className={cx("font-semibold", existingCount > 0 ? "text-warn" : "text-ink-2")}>{existingCount}</strong>）
                </span>
                {preview.exported_at && <span>· 导出于 {fmtIsoDate(preview.exported_at)}</span>}
              </div>
              <div className="flex flex-wrap items-center gap-1">
                {preview.has_passwords && <CapBadge>含密码</CapBadge>}
                {preview.has_totp && <CapBadge>含 2FA</CapBadge>}
                {preview.has_tokens && <CapBadge>含 IDE 授权</CapBadge>}
                {preview.has_perks && <CapBadge>含会员与家庭组</CapBadge>}
                {preview.has_proxies && <CapBadge>含单号代理</CapBadge>}
                {!preview.has_passwords && !preview.has_totp && !preview.has_tokens && !preview.has_perks && (
                  <span className="text-2xs text-ink-3">仅含基础邮箱、备注与标签</span>
                )}
              </div>
            </div>

            {/* 存在同名账号时：冲突处理模式选择 */}
            {existingCount > 0 && (
              <div className="flex flex-col gap-1.5 rounded-[10px] bg-fill px-3 py-2.5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-xs font-medium text-ink-2 tnum">检测到本机已有 {existingCount} 个同名账号，合并方式：</span>
                  <Segmented<ShareConflictMode>
                    id="share-conflict-mode"
                    size="sm"
                    items={[
                      { value: "fill", label: "仅补空白项（安全）" },
                      { value: "overwrite", label: "用分享包覆盖更新" },
                    ]}
                    value={mode}
                    onChange={setMode}
                  />
                </div>
                <p className="text-2xs text-ink-3">
                  {mode === "fill"
                    ? "保留本机已有的密码、备注、授权与权益不变，只把本机空缺的字段补齐。"
                    : "用分享包里非空的密码、2FA、授权与会员/家庭组台账更新本机同名号（分享包未勾选的空字段不会清空本机原有数据）。"}
                </p>
              </div>
            )}

            {/* 账号预览勾选清单 */}
            {items.length === 0 ? (
              <p className="py-6 text-center text-sm text-ink-3">这个分享包里没有账号</p>
            ) : (
              <ul className="thin-scroll flex max-h-[260px] flex-col gap-0.5 overflow-y-auto rounded-[10px] bg-surface-2 p-1 shadow-[inset_0_0_0_0.5px_var(--line)]">
                {items.map((it) => {
                  const on = pickedEmails.has(it.email);
                  return (
                    <li key={it.email}>
                      <button
                        type="button"
                        onClick={() => toggleEmail(it.email)}
                        aria-pressed={on}
                        className={cx(
                          "flex w-full items-center gap-2.5 rounded-[7px] px-2.5 py-1.5 text-left transition-colors duration-[120ms]",
                          on ? "bg-accent-soft" : "hover:bg-fill",
                        )}
                      >
                        <CheckBox on={on} />
                        <Avatar email={it.email} size={22} />
                        <div className="min-w-0 flex-1">
                          <div className="flex items-center gap-1.5">
                            <span className="truncate text-sm font-medium text-ink">{it.email}</span>
                            {it.tier && <TierBadge tier={it.tier} />}
                            {it.family_role === "manager" && (
                              <span className="rounded-[5px] bg-violet-soft px-1.5 py-px text-2xs font-medium text-violet">车头</span>
                            )}
                            {it.family_role === "member" && (
                              <span className="rounded-[5px] bg-fill px-1.5 py-px text-2xs font-medium text-ink-2">成员</span>
                            )}
                          </div>
                          {(it.note || (it.tags && it.tags.length > 0)) && (
                            <div className="mt-0.5 flex flex-wrap items-center gap-1">
                              {it.note && <span className="max-w-[180px] truncate text-2xs text-ink-3">{it.note}</span>}
                              {it.tags?.slice(0, 3).map((t) => (
                                <TagChip key={t} tag={t} hue={tagHue(t, tagColors)} className="h-4 text-2xs" />
                              ))}
                            </div>
                          )}
                        </div>
                        <div className="hidden shrink-0 items-center gap-1 sm:flex">
                          {it.has_password && <MiniCap>密</MiniCap>}
                          {it.has_totp && <MiniCap>2FA</MiniCap>}
                          {it.has_token && <MiniCap>授权</MiniCap>}
                          {it.has_perks && <MiniCap>权益</MiniCap>}
                        </div>
                        <span className={cx("w-[76px] shrink-0 text-right text-xs font-medium", it.exists ? "text-warn" : "text-ok")}>
                          {it.exists ? (mode === "overwrite" ? "已有·覆盖" : "已有·补空") : "新号"}
                        </span>
                      </button>
                    </li>
                  );
                })}
              </ul>
            )}
          </>
        )}

        {errMsg && <p className="rounded-[8px] bg-danger-soft px-3 py-2 text-xs text-danger">{errMsg}</p>}
      </div>
    </Sheet>
  );
}

/* ───────── 内部小组件 ───────── */

function CheckBox({ on }: { on: boolean }) {
  return (
    <span
      className={cx(
        "grid size-[17px] shrink-0 place-items-center rounded-[5px] transition-colors duration-[120ms]",
        on ? "bg-accent text-white" : "bg-surface shadow-[inset_0_0_0_1px_var(--line-strong)]",
      )}
    >
      <AnimatePresence>
        {on && (
          <motion.span
            initial={{ scale: 0.4, opacity: 0 }}
            animate={{ scale: 1, opacity: 1, transition: spring.press }}
            exit={{ scale: 0.4, opacity: 0, transition: fade.out }}
          >
            <Check size={11} strokeWidth={3} />
          </motion.span>
        )}
      </AnimatePresence>
    </span>
  );
}

function OptionRow({
  title,
  desc,
  checked,
  disabled,
  onChange,
}: {
  title: string;
  desc: string;
  checked: boolean;
  disabled?: boolean;
  onChange: (v: boolean) => void;
}) {
  return (
    <div className="flex items-center justify-between gap-3 py-2">
      <div className="min-w-0 flex-1">
        <p className="text-sm font-medium text-ink">{title}</p>
        <p className="mt-0.5 text-xs leading-snug text-ink-3">{desc}</p>
      </div>
      <Switch checked={checked} disabled={disabled} label={title} onChange={onChange} />
    </div>
  );
}

function CapBadge({ children }: { children: React.ReactNode }) {
  return <span className="rounded-[6px] bg-accent-soft px-1.5 py-0.5 text-2xs font-medium text-accent">{children}</span>;
}

function MiniCap({ children }: { children: React.ReactNode }) {
  return <span className="rounded-[4px] bg-fill px-1 py-px text-2xs text-ink-2">{children}</span>;
}
