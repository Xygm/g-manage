# 待办与候选功能备忘录（Backlog）

本文件用于记录暂缓开发、留待后续按需评估开启的功能方案与实现要点，防止遗忘。

---

## 1. 多槽位独立沙盒与一键复制主端会话接力（已实现）

### 实现说明
- **多槽位解耦架构（`sandbox_slots.go` + `store.go` `sandbox_slots` 表）**：沙盒目录（`data/sandboxes/slots/<slug>/`）与账号彻底解耦，支持同时创建多个命名沙盒（`沙盒 1`、`沙盒 2`…）并支持任意重命名、启动/唤醒、同步主端新会话与删除清理（路由 `GET/POST /api/sandboxes`、`PATCH/DELETE /api/sandboxes/{id}`、`POST /api/sandboxes/{id}/{launch,switch,sync-main}`）。
- **沙盒内切号共享对话**：在任意沙盒内执行指定切号或一键「换号接力（`next: true`）」时，通过 `findUserDataDirPIDs` 按 `--user-data-dir` 精准只关闭该目标沙盒进程树（绝不误关主客户端或其它沙盒），仅替换新账号的 OAuth 凭据（同步清除 `jetskiStateSync.agentManagerInitState`）与专属设备指纹，完整保留沙盒内已有全部历史对话与窗口状态。
- **高速单向增量快照（`sandbox_clone.go`）**：过滤 `.system_generated/`、`browser_sandbox/` 与 `>32MB` 媒体文件，按有效修改时间聚焦最近 30 个活跃会话与对应 Brain 目录，采用 4 协程 + 1MB 复用缓冲并发拷贝（严禁硬链接防共享 inode），活跃 WAL 会话与 `conversation_summaries.db` 走只读 `VACUUM INTO` 一致性快照并支持未变更时 0ms 跳过，同时与远端 `freshCreds` 并行执行；黑+白名单双重防护严禁覆盖目标沙盒凭据与指纹。
- **主端与沙盒进程隔离（`agy_windows.go` + `agy_client.go`）**：Windows 侧通过 `NtQueryInformationProcess` 读取进程命令行并沿父进程链排除所有独立 `--user-data-dir` / `/sandboxes/` 沙盒进程，主号切换 `Antigravity 经典款` / `IDE` 时不再误关任何运行中的沙盒窗口。

### 背景与解决痛点
- **现状**：为了避免多个同时运行的 `language_server` 进程并发争抢同一个 SQLite 摘要库（`conversation_summaries.db`）和整包覆写内存索引快照（`agyhub_summaries_proto.pb`）导致丢记录或坏档，「IDE 独立沙盒多开」采用了一号一沙盒（`data/sandboxes/ide/<邮箱>/_home/.gemini/antigravity/`）完全隔离策略。
- **痛点**：当主客户端某个号聊到一半额度耗尽，用户既不想关闭主客户端窗口，又希望在另一个账号的独立沙盒窗口里**无缝接力刚才那条进行中的对话上下文**时，新沙盒默认看不到主客户端的对话记录。

### 推荐安全实现方案（单向快照拷贝，非实时软链共享）
1. **前置锁检查**：执行克隆前先通过 `electronSandboxRunning(sandboxDir)` 确认目标沙盒窗口处于关闭状态（若开着则提示先关闭目标沙盒，防止覆盖运行中内存状态）。
2. **拷贝范围（源：`~/.gemini/antigravity/` → 目标：`data/sandboxes/ide/<邮箱>/_home/.gemini/antigravity/`）**：
   - 增量拷贝 `conversations/`（会话协议记录）与 `brain/`（会话 Artifacts、上下文产物）；
   - 使用 SQLite 在线备份或只读一致性拷贝 `conversation_summaries.db` 及 `agyhub_summaries_proto.pb`；
   - 同步主客户端 `app_storage.json` 中的 `projectsOrder` 工作区顺序。
3. **严禁覆盖的隔离项（防串号红线）**：
   - **绝不覆盖**目标沙盒自身的 `jetski-standalone-oauth-token`、`antigravity-oauth-token`、`oauth_creds.json`；
   - **绝不覆盖**目标沙盒专属的 `installation_id`、`machineid`、`storage.json` 与 `state.vscdb` 设备指纹；
   - **不拷贝** `daemon/` 与 `presence/` 运行时锁文件。
4. **交互入口建议**：
   - 在账号详情页「切号 ▾」菜单或「更多 `⋯`」菜单下增加 **「同步主端对话快照并打开沙盒 IDE」**（或作为沙盒启动时的可选项）。

---

## 2. Colab A100 官方协议自动托管与零注入安全辅助工作台（已实现）

### 实现说明与防封红线
- **零注入干净开窗（`colab.go` + `api.go`）**：用户打开 Colab（首页、新建空白本或已收藏的 Drive/GitHub Notebook 书签，路由 `POST /api/accounts/{id}/colab/open`）**100% 复用 `a.launchFor` 启动干净独立浏览器**，严禁挂 `--remote-debugging-port` / `--enable-automation`，严禁向 Colab 页面注入 `setInterval` 假点击保活或跨号高频抢卡。
- **官方 `google-colab-cli` 协议自动开卡、执行脚本、断线自动续跑与一键销毁停表（`colab_client.go` + `colab_jupyter.go` + `colab_runtime.go` + `store.go` `colab_sessions` 表）**：
  - 独立持久化 `accounts.colab_refresh_token` 与 `colab_sessions`（`account_id UNIQUE`，严格单号操作，绝不跨号自动换号抢卡）；全链路 HTTP 与 TLS/SOCKS5/HTTP CONNECT WebSocket 统一走该账号专属代理。
  - 支持一次干净浏览器官方 Colab OAuth 授权后无缝自动拉起任务（`POST /api/accounts/{id}/colab/authorize`、`GET /api/colab/sessions`、`POST /api/colab/sessions/start`、`POST /api/colab/sessions/{id}/{stop,exec,open-browser}`、`DELETE /api/colab/sessions/{id}`）；已授权账号的 CU 刷新（`POST /api/accounts/{id}/colab/refresh`）直接走纯 HTTP 0.3s 完成，即使浏览器开着也可用。
  - **防扣费与防封兜底**：若请求 A100 被降级分到 T4/L4 立即自动两步式 `unassign` 释放零扣费；缺货仅在当前单号每 75 秒温和重试；遇到 HTML 人机验证页或 `< 2.0 CU` 立即停机告警绝不绕过；运行中每 45 秒心跳同步 CU 与刷新 proxy token，检测到云端回收断线时自动重新申请目标 GPU 并从 Google Drive Checkpoint 续跑；停止任务时自动调用 `DELETE /api/kernels` + 两步 `unassign` 彻底销毁云端 VM 立即停表；随时可点「浏览器接管」通过官方免重分配直连 URL（`?dbu=/tun/m/<endpoint>`）在干净独立 Chrome 中接手同一台云端 A100。
- **官方 Colab 风格多单元格独立原生窗口工作台（`colab_cells.go` + `ui_windows.go` / `ui_darwin.*` + `ColabStudioWindow.tsx` + `ColabNotebookSheet.tsx` + `store.go` `colab_sessions.cells_json`）**：
  - 支持通过 `POST /api/ui/show-colab` 弹出独立可缩放原生桌面窗口（`Colab A100 工作台 — 谷歌账号管理`，与主控制台并排互不遮挡，关窗保现场、800ms 自动防丢保存草稿）；并在主窗口顶栏常驻分体高亮 **`Colab 工作台`** 直达胶囊（左键一键弹窗、右侧 `▾` 展开算力速览弹层，配全局快捷键 `Ctrl+B` / `⌘B`）、右侧详情置顶主操作栏 **`Colab 工作台`** 按钮、`Colab` 权益卡带文案 **`工作台`** 胶囊、托盘小窗顶部图标与菜单、`Ctrl+K`/`⌘K` 命令面板及系统托盘右键菜单提供全路径一键直达入口。
  - 支持直接拖入/点击导入标准 `.ipynb` 文件（自动提取所有 `code` 单元格及官方 `gpuType`/`machine_shape` 预设）或自由增删/排序多个代码单元格，并支持含输出导出 `.ipynb`。
  - 路由 `PUT /api/colab/sessions/{id}/cells`、`POST /api/colab/sessions/{id}/run-cell`、`POST /api/colab/sessions/{id}/interrupt`：支持未连卡时点任意单元格 `▶`（或 `Shift+Enter`）自动开 A100 并运行该格、已连卡时同内核共享变量逐格点跑或全本运行、不掉卡中断死循环单元格；每个单元格独立展示官方 `[1]/[2]` 执行编号、耗时、可折叠 600 行完整日志、报错高亮与内嵌 Matplotlib PNG 图表输出；断线自动重连后按单元格顺序整本续跑。
- **A100 资格筛选与续航估算（`frontend/src/lib/colab.ts` + `ColabPopover.tsx` + `ColabSessionPanel.tsx`）**：基于 `/tun/m/ccu-info` 同步的 `ColabCU`、`ColabGPUs`、`ColabBurnRate` 与 `ColabActiveRuntimes`，按官方公开/实测每小时费率（`A100 = 13.08 CU/h`）估算剩余可跑时长；支持顶栏工作台实时状态呼吸胶囊、算力池雷达、工具栏与 `⌘K` 命令面板一键筛选 `scope = "colab_a100"`。
- **常用 Notebook 书签（`store.go` `colab_bookmarks` 表）**：严格校验仅放行 `https://colab.research.google.com/...` 官方域名（路由 `GET/POST/PUT/DELETE /api/colab/bookmarks`），配合所选账号一键干净直达。
- **合规断点续训 `.ipynb` 生成器（`POST /api/colab/notebook/export`）**：生成标准 Jupyter `nbformat: 4` 文件，自动写入官方 `metadata.accelerator = "GPU"`、`metadata.colab.gpuType` 与 `machine_shape = "hm"`，内置 GPU 验卡与 Google Drive 原子 Checkpoint 断点续训助手，并在前后端对 `.ipynb` 导出、托管启动脚本与在线 `exec` 指令三重拦截 `cloudflared` / `ngrok` / `sshd` / `tailscale` 等高危封号内网穿透指令。
