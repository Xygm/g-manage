import { AnimatePresence, motion } from "motion/react";
import { Gauge } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { api, ApiError } from "../lib/api";
import { swap } from "../lib/motion";
import { errText, toast } from "../lib/toast";
import type { ProxyProbeResult } from "../lib/types";
import { Button, cx } from "./button";

export type { ProxyProbeResult } from "../lib/types";

const TIMEOUT_ERR_RE = /timeout|deadline|timed\s*out|超时/i;
const INVALID_PROXY_ERR_RE = /格式|非法|invalid|unsupported|scheme|代理地址/i;

export interface ProxyProbeButtonProps {
  proxy?: string;
  accountId?: number;
  className?: string;
  onResult?: (res: ProxyProbeResult) => void;
}

interface ProxyProbePayload {
  proxy?: string;
  account_id?: number;
}

function shortFailureLabel(error?: string): string {
  const msg = (error || "").trim();
  if (TIMEOUT_ERR_RE.test(msg)) return "超时";
  if (INVALID_PROXY_ERR_RE.test(msg)) return "格式无效";
  return "不通";
}

function buildProbeTooltip(res: ProxyProbeResult): string {
  if (!res.ok) {
    const parts = [res.error || "代理连通检测失败"];
    if (res.proxy) parts.push(`节点：${res.proxy}`);
    return parts.join(" · ");
  }
  const parts: string[] = [];
  if (res.region_mismatch) {
    parts.push(`出口地区（${res.exit_region || "未知"}）与账号锁区（${res.account_region || "未知"}）不一致`);
  } else if (res.exit_region) {
    parts.push(`出口地区：${res.exit_region}`);
  }
  if (res.exit_ip) parts.push(`出口 IP：${res.exit_ip}`);
  parts.push(`延迟：${res.latency_ms}ms`);
  parts.push(`链路：${res.proxy || "直连"}`);
  return parts.join(" · ");
}

function ProbeResultBadge({ res }: { res: ProxyProbeResult }) {
  const tooltip = buildProbeTooltip(res);
  if (!res.ok) {
    return (
      <span
        role="status"
        title={tooltip}
        className="inline-flex h-6 max-w-[180px] shrink-0 items-center gap-1.5 rounded-full bg-danger-soft px-2 text-xs font-medium text-danger shadow-[inset_0_0_0_0.5px_color-mix(in_srgb,var(--danger)_24%,transparent)]"
      >
        <span className="size-1.5 shrink-0 rounded-full bg-danger-dot" />
        <span className="truncate">{shortFailureLabel(res.error)}</span>
      </span>
    );
  }
  if (res.region_mismatch) {
    return (
      <span
        role="status"
        title={tooltip}
        className="inline-flex h-6 max-w-[220px] shrink-0 items-center gap-1.5 rounded-full bg-warn-soft px-2 text-xs font-medium text-warn shadow-[inset_0_0_0_0.5px_color-mix(in_srgb,var(--warn)_24%,transparent)]"
      >
        <span className="size-1.5 shrink-0 rounded-full bg-warn-dot" />
        <span className="truncate tnum">
          {res.latency_ms}ms · {res.exit_region || "未知"} ≠ 账号 {res.account_region || "?"}
        </span>
      </span>
    );
  }
  return (
    <span
      role="status"
      title={tooltip}
      className="inline-flex h-6 max-w-[180px] shrink-0 items-center gap-1.5 rounded-full bg-ok-soft px-2 text-xs font-medium text-ok shadow-[inset_0_0_0_0.5px_color-mix(in_srgb,var(--ok)_24%,transparent)]"
    >
      <span className="size-1.5 shrink-0 rounded-full bg-ok-dot" />
      <span className="truncate tnum">
        {res.latency_ms}ms{res.exit_region ? ` · ${res.exit_region}` : ""}
      </span>
    </span>
  );
}

/** 代理节点内联测速与出口地区体检按钮。 */
export function ProxyProbeButton({ proxy, accountId, className, onResult }: ProxyProbeButtonProps) {
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<ProxyProbeResult | null>(null);
  const reqSeqRef = useRef(0);

  useEffect(() => {
    reqSeqRef.current += 1;
    setResult(null);
    setBusy(false);
  }, [proxy, accountId]);

  const handleProbe = async () => {
    if (busy) return;
    const seq = ++reqSeqRef.current;
    setBusy(true);
    const trimmedProxy = proxy?.trim();
    const payload: ProxyProbePayload = {};
    if (trimmedProxy) payload.proxy = trimmedProxy;
    if (accountId && accountId > 0) payload.account_id = accountId;

    try {
      const res = await api.probeProxy(payload);
      if (reqSeqRef.current !== seq) return;
      setResult(res);
      onResult?.(res);
    } catch (err) {
      if (reqSeqRef.current !== seq) return;
      const msg = errText(err);
      const failed: ProxyProbeResult = {
        ok: false,
        proxy: trimmedProxy || "",
        latency_ms: 0,
        error: msg,
      };
      setResult(failed);
      onResult?.(failed);
      if (err instanceof ApiError && (err.status === 0 || err.status === 400 || err.status >= 500)) {
        toast.err(msg);
      }
    } finally {
      if (reqSeqRef.current === seq) setBusy(false);
    }
  };

  return (
    <span className={cx("inline-flex flex-wrap items-center gap-1.5", className)}>
      <Button size="xs" variant="secondary" icon={Gauge} busy={busy} onClick={handleProbe}>
        {busy ? "测速中…" : result ? "重测" : "测速"}
      </Button>
      <AnimatePresence initial={false} mode="popLayout">
        {result && (
          <motion.span key={`${result.ok}-${result.latency_ms}-${result.exit_region ?? ""}-${result.error ?? ""}`} {...swap} className="inline-flex">
            <ProbeResultBadge res={result} />
          </motion.span>
        )}
      </AnimatePresence>
    </span>
  );
}
