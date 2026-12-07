import type { Account, ColabCellSpec, ColabCellView, ColabGpuType } from "./types";

/** 参考 Google Colab 官方公开/实测每小时计算单元消耗率（CU/h），用于统一估算可跑时长。 */
export const COLAB_GPU_RATES: Record<ColabGpuType, number> = {
  H100: 21.16,
  A100: 13.08,
  G4: 5.4,
  L4: 4.82,
  T4: 1.96,
};

export const COLAB_GPU_OPTIONS: readonly ColabGpuType[] = ["A100", "H100", "L4", "G4", "T4"];

const UNSAFE_COLAB_PATTERNS: readonly string[] = [
  "cloudflared",
  "trycloudflare",
  "ngrok",
  "colab-ssh",
  "openssh-server",
  "sshd",
  "frpc",
  "tailscale",
  "localtunnel",
  "bore.pub",
  "chisel",
  "xmrig",
];

const HOURS_INTEGER_THRESHOLD = 10;
const MINUTES_PER_HOUR = 60;

export function hasColabGPU(a: Account, gpu: string = "A100"): boolean {
  const want = gpu.trim().toUpperCase();
  if (!want) return false;
  const gpus = a.perks?.colab_gpus;
  if (!gpus?.length) return false;
  return gpus.some((item) => item.trim().toUpperCase() === want);
}

/** 该号未停用、Colab CU > 0 且可用 GPU 列表包含 A100。 */
export function isColabA100Ready(a: Account): boolean {
  return !a.service_disabled && (a.perks?.colab_cu ?? 0) > 0 && hasColabGPU(a, "A100");
}

export function estimateColabHours(cu: number | undefined, gpu: ColabGpuType = "A100"): number | null {
  if (cu === undefined || !Number.isFinite(cu) || cu <= 0) return null;
  const rate = COLAB_GPU_RATES[gpu] || COLAB_GPU_RATES.A100;
  return cu / rate;
}

export function formatColabRuntimeEst(cu: number | undefined, gpu: ColabGpuType = "A100"): string {
  const hours = estimateColabHours(cu, gpu);
  if (hours === null) return "";
  if (hours >= HOURS_INTEGER_THRESHOLD) return `约 ${Math.round(hours)}h`;
  if (hours >= 1) return `约 ${hours.toFixed(1).replace(/\.0$/, "")}h`;
  return `约 ${Math.max(1, Math.round(hours * MINUTES_PER_HOUR))}m`;
}

/** 挑选最适合打开 Colab 目标 GPU 的账号：优先当前选中且具备该 GPU + CU 的独立浏览器号，否则按 CU 从高到低。 */
export function pickBestColabAccount(
  accounts: readonly Account[],
  selectedId: number,
  gpu: ColabGpuType = "A100",
): Account | null {
  const active = accounts.filter((a) => !a.service_disabled);
  if (!active.length) return null;

  const selected = active.find((a) => a.id === selectedId);
  if (selected && !selected.chrome_profile && (selected.perks?.colab_cu ?? 0) > 0 && hasColabGPU(selected, gpu)) {
    return selected;
  }

  const score = (a: Account): number => {
    const cu = a.perks?.colab_cu ?? 0;
    const independent = a.chrome_profile ? 0 : 1;
    const hasGpu = hasColabGPU(a, gpu) ? 1 : 0;
    const hasCu = cu > 0 ? 1 : 0;
    return hasGpu * 1_000_000_000 + hasCu * 100_000_000 + independent * 10_000_000 + Math.min(cu, 9_999_999);
  };

  return [...active].sort((x, y) => score(y) - score(x) || x.id - y.id)[0] ?? null;
}

export interface ColabPoolSummary {
  a100Count: number;
  a100TotalCU: number;
  a100TotalHours: number | null;
  anyCuCount: number;
  anyTotalCU: number;
  activeRuntimes: number;
  topA100Id: number;
}

export function summarizeColabPool(accounts: readonly Account[]): ColabPoolSummary {
  let a100Count = 0;
  let a100TotalCU = 0;
  let anyCuCount = 0;
  let anyTotalCU = 0;
  let activeRuntimes = 0;
  let topA100Id = 0;
  let topA100CU = -1;

  for (const a of accounts) {
    if (a.service_disabled) continue;
    const cu = a.perks?.colab_cu ?? 0;
    if (cu > 0) {
      anyCuCount++;
      anyTotalCU += cu;
    }
    if ((a.perks?.colab_active_runtimes ?? 0) > 0) {
      activeRuntimes += a.perks?.colab_active_runtimes ?? 0;
    }
    if (isColabA100Ready(a)) {
      a100Count++;
      a100TotalCU += cu;
      if (cu > topA100CU) {
        topA100CU = cu;
        topA100Id = a.id;
      }
    }
  }
  return {
    a100Count,
    a100TotalCU,
    a100TotalHours: estimateColabHours(a100TotalCU, "A100"),
    anyCuCount,
    anyTotalCU,
    activeRuntimes,
    topA100Id,
  };
}

/** 前端即时防封检测：命中高危内网穿透 / SSH 关键字时返回命中的词。 */
export function detectUnsafeColabSnippet(code: string): string | null {
  const low = code.toLowerCase();
  for (const pat of UNSAFE_COLAB_PATTERNS) {
    if (low.includes(pat)) return pat;
  }
  return null;
}

export const COLAB_MULTI_CELL_TEMPLATE: readonly ColabCellSpec[] = [
  {
    id: "cell-1",
    title: "单元格 1：确认 A100 与环境",
    code: [
      "!nvidia-smi --query-gpu=name,memory.total --format=csv,noheader",
      "import torch",
      "print('PyTorch:', torch.__version__, '| CUDA:', torch.cuda.is_available())",
    ].join("\n"),
  },
  {
    id: "cell-2",
    title: "单元格 2：读取 Google Drive 断点",
    code: [
      "latest = find_latest_checkpoint() if 'find_latest_checkpoint' in globals() else None",
      "print('断点目录:', CKPT_DIR if 'CKPT_DIR' in globals() else '未挂载 Drive')",
      "print('检测到最新断点:' if latest else '暂无历史断点，将从头开始:', latest)",
    ].join("\n"),
  },
  {
    id: "cell-3",
    title: "单元格 3：正式执行任务并输出日志",
    code: [
      "for step in range(1, 4):",
      "    print(f'step={step} | status=running')",
      "# 在此替换为你的训练或推理脚本，例如 !python train.py --resume",
    ].join("\n"),
  },
];

export interface ParsedIpynbResult {
  name?: string;
  gpu?: ColabGpuType;
  highRAM?: boolean;
  cells: ColabCellSpec[];
}

function joinNotebookSource(src: unknown): string {
  if (typeof src === "string") return src;
  if (Array.isArray(src)) return src.map((x) => (typeof x === "string" ? x : "")).join("");
  return "";
}

/** 解析标准 Jupyter .ipynb 文件，提取全部代码单元格及官方 Colab 硬件预设。 */
export function parseIpynbToNotebook(rawText: string, filename?: string): ParsedIpynbResult {
  let doc: Record<string, unknown>;
  try {
    doc = JSON.parse(rawText) as Record<string, unknown>;
  } catch {
    throw new Error("不是合法的 .ipynb JSON 文件");
  }
  const rawCells = Array.isArray(doc.cells) ? doc.cells : [];
  const cells: ColabCellSpec[] = [];
  let idx = 0;
  for (const item of rawCells) {
    if (!item || typeof item !== "object") continue;
    const cell = item as Record<string, unknown>;
    if (cell.cell_type !== "code") continue;
    idx++;
    const code = joinNotebookSource(cell.source);
    const meta = (cell.metadata && typeof cell.metadata === "object" ? cell.metadata : {}) as Record<string, unknown>;
    const rawId = typeof cell.id === "string" && cell.id.trim() ? cell.id.trim() : `cell-${idx}`;
    const title = typeof meta.name === "string" && meta.name.trim() ? meta.name.trim() : `单元格 ${idx}`;
    cells.push({ id: rawId, title, code });
  }
  if (cells.length === 0) {
    throw new Error("该 .ipynb 中未找到任何代码单元格（code cell）");
  }
  const metadata = (doc.metadata && typeof doc.metadata === "object" ? doc.metadata : {}) as Record<string, unknown>;
  const colabMeta = (metadata.colab && typeof metadata.colab === "object" ? metadata.colab : {}) as Record<string, unknown>;
  const rawGpu = typeof colabMeta.gpuType === "string" ? colabMeta.gpuType.trim().toUpperCase() : "";
  const gpu = (COLAB_GPU_OPTIONS as readonly string[]).includes(rawGpu) ? (rawGpu as ColabGpuType) : undefined;
  const highRAM = colabMeta.machine_shape === "hm" ? true : undefined;
  const stem = filename ? filename.replace(/\.ipynb$/i, "").trim() : "";
  return { name: stem || undefined, gpu, highRAM, cells };
}

/** 将当前多单元格及文本输出打包为标准 nbformat 4 .ipynb JSON 字符串，便于本地存档或上传官方 Colab。 */
export function buildLocalIpynbJson(
  name: string,
  gpu: ColabGpuType,
  highRAM: boolean,
  cells: readonly (ColabCellSpec & Partial<ColabCellView>)[],
): string {
  const splitSrc = (text: string) => {
    const norm = text.replace(/\r\n/g, "\n");
    if (!norm) return [];
    const lines = norm.split("\n");
    return lines.map((l, i) => (i < lines.length - 1 ? `${l}\n` : l));
  };
  const nb = {
    nbformat: 4,
    nbformat_minor: 0,
    metadata: {
      accelerator: "GPU",
      colab: {
        name: `${name || "colab-notebook"}.ipynb`,
        gpuType: gpu,
        ...(highRAM ? { machine_shape: "hm" } : {}),
        provenance: [],
      },
      kernelspec: { display_name: "Python 3", name: "python3" },
      language_info: { name: "python" },
    },
    cells: cells.map((c) => ({
      cell_type: "code",
      execution_count: c.exec_count ?? null,
      metadata: c.title ? { name: c.title } : {},
      source: splitSrc(c.code),
      outputs: c.outputs?.length
        ? [{ output_type: "stream", name: "stdout", text: c.outputs.map((l) => `${l}\n`) }]
        : [],
    })),
  };
  return JSON.stringify(nb, null, 2);
}
