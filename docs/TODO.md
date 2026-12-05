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
