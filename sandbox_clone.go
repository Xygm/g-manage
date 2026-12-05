package main

// IDE 沙盒对话一键克隆接力：
// 将宿主机 ~/.gemini/antigravity/ 中最近活跃的历史对话、Brain 用户产物、摘要索引库与编辑器工作区顺序
// 单向增量克隆至指定账号的独立 IDE 沙盒（data/sandboxes/ide/<邮箱>/_home/.gemini/antigravity/），
// 过滤 .system_generated / browser_sandbox 等庞大运行日志与超限媒体文件，并行执行远端凭据刷新与本地有界并发拷贝，
// 同时通过白名单 + 黑名单双重隔离防护，严禁覆盖目标沙盒自身的 OAuth 凭据与设备指纹。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	sandboxCloneTimeout         = 90 * time.Second
	summaryDBCloneTimeout       = 10 * time.Second
	sqliteCloneBusyTimeoutMS    = 3000
	sqliteEmptyWALHeaderBytes   = 32
	maxRecentCloneConversations = 30
	cloneCopyConcurrency        = 4
	cloneCopyBufSize            = 1 << 20
	maxCloneBrainFileBytes      = 32 << 20

	cloneDirPerm  = 0o755
	cloneFilePerm = 0o644

	geminiRootDirName     = ".gemini"
	antigravityDirName    = "antigravity"
	conversationsDirName  = "conversations"
	brainDirName          = "brain"
	summaryProtoFileName  = "agyhub_summaries_proto.pb"
	summaryDBFileName     = "conversation_summaries.db"
	appStorageFileName    = "app_storage.json"
	projectsOrderKey      = "projectsOrder"
	cloneTempFileSuffix   = ".gam-clone-tmp"
	sqliteDBExt           = ".db"
	sqliteWALSuffix       = "-wal"
	sqliteSHMSuffix       = "-shm"
	sqliteJournalSuffix   = "-journal"
	emailMaskPlaceholder  = "***"
	minEmailMaskPrefixLen = 2
)

var (
	errSandboxRunning = errors.New("目标沙盒 IDE 正在运行，请先关闭该沙盒窗口再执行对话克隆接力，防止覆盖写入中的会话数据库")

	// 严禁复制或覆盖的敏感凭据、设备指纹与运行态文件黑名单（小写比对）。
	cloneBlockedFileNames = map[string]bool{
		"jetski-standalone-oauth-token": true,
		"antigravity-oauth-token":       true,
		"oauth_creds.json":              true,
		"google_accounts.json":          true,
		"installation_id":               true,
		"machineid":                     true,
		"storage.json":                  true,
		"state.vscdb":                   true,
		"state.vscdb-wal":               true,
		"state.vscdb-shm":               true,
		"state.vscdb.backup":            true,
	}

	// 严禁进入或复制的运行时锁、内部步骤日志与浏览器临时沙盒目录黑名单（小写比对）。
	cloneBlockedDirNames = map[string]bool{
		"daemon":            true,
		"presence":          true,
		".system_generated": true,
		"browser_sandbox":   true,
	}

	cloneCopyBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, cloneCopyBufSize)
			return &b
		},
	}

	// 宿主机、进程与配额阈值注入点，便于单元测试完全隔离于 t.TempDir()。
	cloneHostHomeDirFn          = os.UserHomeDir
	cloneSandboxRunningFn       = electronSandboxRunning
	cloneLocateEditorFn         = locateSandboxEditor
	cloneStartDetachedFn        = startProcessDetached
	cloneMaxRecentConversations = maxRecentCloneConversations
	cloneMaxBrainFileBytes      = int64(maxCloneBrainFileBytes)
	cloneFreshCredsFn           = func(a *App, ctx context.Context, acc Account, st Settings) (agyCreds, error) {
		return a.freshCreds(ctx, acc, st)
	}
)

type cloneSandboxResult struct {
	Email               string `json:"email"`
	ClonedConversations int    `json:"cloned_conversations"`
	ClonedBrains        int    `json:"cloned_brains"`
	Warning             string `json:"warning,omitempty"`
}

type cloneFileTask struct {
	src string
	dst string
}

type convCloneCandidate struct {
	name         string
	id           string
	srcPath      string
	effMod       time.Time
	hasActiveWAL bool
}

// openAccountIDESandboxWithClone 先单向增量克隆主客户端对话快照，再拉起目标账号的独立 IDE 沙盒。
func (a *App) openAccountIDESandboxWithClone(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	acc, err := a.store.GetAccount(id)
	if err != nil {
		writeErr(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sandboxCloneTimeout)
	defer cancel()
	res, err := a.cloneMainConversationsToIDESandbox(ctx, acc)
	if err != nil {
		if errors.Is(err, errSandboxRunning) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// cloneMainConversationsToIDESandbox 校验账号与沙盒状态，完成凭据刷新、增量对话克隆并脱离式启动沙盒 IDE。
func (a *App) cloneMainConversationsToIDESandbox(ctx context.Context, acc Account) (cloneSandboxResult, error) {
	if acc.RefreshToken == "" {
		return cloneSandboxResult{}, fmt.Errorf("%s 还没授权，先点「授权」", acc.Email)
	}
	st, err := a.store.GetSettings()
	if err != nil {
		return cloneSandboxResult{}, err
	}
	ed, err := cloneLocateEditorFn(st)
	if err != nil {
		return cloneSandboxResult{}, err
	}
	sandboxDir := a.ideSandboxDir(acc.Email)
	proxy := proxyFor(acc, st)

	started := time.Now()
	res, err := a.prepareAndCloneSandboxLocked(ctx, acc, st, ed, sandboxDir)
	if err != nil {
		return cloneSandboxResult{}, err
	}
	if err := launchClonedIDESandbox(ed, sandboxDir, proxy); err != nil {
		log.Printf("克隆后启动沙盒 IDE 失败 account_id=%d email=%s sandbox=%s err=%v",
			acc.ID, maskEmailForLog(acc.Email), sandboxDir, err)
		return cloneSandboxResult{}, fmt.Errorf("启动沙盒 IDE 失败：%w", err)
	}
	if err := a.store.SetSwitchedAt(acc.ID, time.Now().Unix()); err != nil {
		log.Printf("克隆沙盒记录切换时间失败 account_id=%d email=%s err=%v",
			acc.ID, maskEmailForLog(acc.Email), err)
	}
	detail := fmt.Sprintf("增量克隆 %d 个对话、%d 个 brain 文件", res.ClonedConversations, res.ClonedBrains)
	if res.Warning != "" {
		detail += "（" + res.Warning + "）"
	}
	a.logEvent(acc.ID, acc.Email, eventSandbox, levelOK, "克隆主端对话并启动 IDE 沙盒", detail)
	log.Printf("已完成对话克隆接力并启动沙盒 IDE account_id=%d email=%s sandbox=%s conv=%d brain=%d elapsed_ms=%d",
		acc.ID, maskEmailForLog(acc.Email), sandboxDir, res.ClonedConversations, res.ClonedBrains, time.Since(started).Milliseconds())
	return res, nil
}

// prepareAndCloneSandboxLocked 在 sandboxMu 保护下并行执行远端凭据刷新与本地增量克隆，再写入目标沙盒凭据指纹并合并工作区顺序。
func (a *App) prepareAndCloneSandboxLocked(
	ctx context.Context,
	acc Account,
	st Settings,
	ed sandboxEditor,
	sandboxDir string,
) (cloneSandboxResult, error) {
	a.sandboxMu.Lock()
	defer a.sandboxMu.Unlock()

	if cloneSandboxRunningFn(sandboxDir) {
		log.Printf("拒绝对话克隆接力：目标沙盒正在运行 account_id=%d email=%s sandbox=%s",
			acc.ID, maskEmailForLog(acc.Email), sandboxDir)
		return cloneSandboxResult{}, errSandboxRunning
	}
	profile, err := a.deviceProfileFor(acc)
	if err != nil {
		return cloneSandboxResult{}, err
	}

	type credsResult struct {
		creds agyCreds
		err   error
	}
	credsCh := make(chan credsResult, 1)
	go func() {
		c, cerr := cloneFreshCredsFn(a, ctx, acc, st)
		credsCh <- credsResult{creds: c, err: cerr}
	}()

	res, cloneErr := cloneHostAntigravitySnapshot(ctx, acc, sandboxDir)
	cr := <-credsCh
	if cr.err != nil {
		return cloneSandboxResult{}, cr.err
	}
	if cloneErr != nil {
		return cloneSandboxResult{}, cloneErr
	}
	if err := prepareIDESandboxDir(sandboxDir, ed.defaultDataDir, cr.creds, profile); err != nil {
		return cloneSandboxResult{}, err
	}
	appendAppStorageOrderWarning(acc, ed.defaultDataDir, sandboxDir, &res)
	return res, nil
}

func cloneHostAntigravitySnapshot(ctx context.Context, acc Account, sandboxDir string) (cloneSandboxResult, error) {
	srcAgyDir, err := resolveHostAntigravityDir()
	if err != nil {
		return cloneSandboxResult{
			Email:   acc.Email,
			Warning: "无法定位主客户端用户目录，已跳过历史对话同步",
		}, nil
	}
	return cloneAntigravityFiles(ctx, acc, srcAgyDir, sandboxAntigravityDir(sandboxDir))
}

func appendAppStorageOrderWarning(acc Account, defaultDataDir, sandboxDir string, res *cloneSandboxResult) {
	if defaultDataDir == "" {
		return
	}
	srcAppStorage := filepath.Join(defaultDataDir, appStorageFileName)
	dstAppStorage := filepath.Join(sandboxDir, appStorageFileName)
	if err := mergeAppStorageProjectsOrder(srcAppStorage, dstAppStorage); err != nil {
		log.Printf("合并 app_storage.json 工作区顺序失败 account_id=%d email=%s target=%s err=%v",
			acc.ID, maskEmailForLog(acc.Email), dstAppStorage, err)
		msg := "合并工作区列表失败：" + err.Error()
		if res.Warning == "" {
			res.Warning = msg
		} else {
			res.Warning += "；" + msg
		}
	}
}

func launchClonedIDESandbox(ed sandboxEditor, sandboxDir, proxy string) error {
	args := []string{"--user-data-dir=" + sandboxDir, "--new-window"}
	if ed.extensionsDir != "" {
		args = append(args, "--extensions-dir="+ed.extensionsDir)
	}
	if proxy != "" {
		args = append(args, "--proxy-server="+proxy)
	}
	env := buildIDESandboxEnv(os.Environ(), sandboxHomeDir(sandboxDir), proxy)
	return cloneStartDetachedFn(ed.exe, args, env)
}

func resolveHostAntigravityDir() (string, error) {
	home, err := cloneHostHomeDirFn()
	if err != nil || strings.TrimSpace(home) == "" {
		if err == nil {
			err = errors.New("用户主目录为空")
		}
		return "", err
	}
	return filepath.Join(home, geminiRootDirName, antigravityDirName), nil
}

func sandboxAntigravityDir(sandboxDir string) string {
	return filepath.Join(sandboxHomeDir(sandboxDir), geminiRootDirName, antigravityDirName)
}

// cloneAntigravityData 按白名单 + 黑名单双重防护执行单向增量克隆与工作区顺序合并。
func cloneAntigravityData(
	ctx context.Context,
	acc Account,
	srcAgyDir, dstAgyDir, defaultDataDir, sandboxDir string,
) (cloneSandboxResult, error) {
	res, err := cloneAntigravityFiles(ctx, acc, srcAgyDir, dstAgyDir)
	if err != nil {
		return cloneSandboxResult{}, err
	}
	appendAppStorageOrderWarning(acc, defaultDataDir, sandboxDir, &res)
	return res, nil
}

func cloneAntigravityFiles(ctx context.Context, acc Account, srcAgyDir, dstAgyDir string) (cloneSandboxResult, error) {
	res := cloneSandboxResult{Email: acc.Email}
	fi, err := os.Stat(srcAgyDir)
	if err != nil || !fi.IsDir() {
		res.Warning = "未找到主客户端对话目录，已跳过对话同步"
		return res, nil
	}

	convCopied, selectedIDs, err := syncRecentConversations(
		ctx,
		acc,
		filepath.Join(srcAgyDir, conversationsDirName),
		filepath.Join(dstAgyDir, conversationsDirName),
	)
	if err != nil {
		return cloneSandboxResult{}, fmt.Errorf("克隆对话目录失败：%w", err)
	}
	brainCopied, err := syncRecentBrains(
		ctx,
		filepath.Join(srcAgyDir, brainDirName),
		filepath.Join(dstAgyDir, brainDirName),
		selectedIDs,
	)
	if err != nil {
		return cloneSandboxResult{}, fmt.Errorf("克隆 Brain 目录失败：%w", err)
	}
	res.ClonedConversations = convCopied
	res.ClonedBrains = brainCopied

	warnings := cloneSummaryArtifacts(ctx, acc, srcAgyDir, dstAgyDir)
	res.Warning = strings.Join(warnings, "；")
	return res, nil
}

func cloneSummaryArtifacts(ctx context.Context, acc Account, srcAgyDir, dstAgyDir string) []string {
	var warnings []string
	srcProto := filepath.Join(srcAgyDir, summaryProtoFileName)
	dstProto := filepath.Join(dstAgyDir, summaryProtoFileName)
	if _, err := copyFileIncremental(srcProto, dstProto); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("同步摘要索引文件失败 account_id=%d email=%s target=%s err=%v",
			acc.ID, maskEmailForLog(acc.Email), dstProto, err)
		warnings = append(warnings, "同步摘要索引快照失败，已跳过")
	}

	srcDB := filepath.Join(srcAgyDir, summaryDBFileName)
	dstDB := filepath.Join(dstAgyDir, summaryDBFileName)
	needs, _, checkErr := sqliteSnapshotNeedsSync(srcDB, dstDB)
	if checkErr != nil {
		log.Printf("检查对话摘要数据库状态失败 account_id=%d email=%s target=%s err=%v",
			acc.ID, maskEmailForLog(acc.Email), dstDB, checkErr)
		warnings = append(warnings, "摘要数据库不可读，已跳过同步（不影响对话文件）")
		return warnings
	}
	if !needs {
		return warnings
	}
	snapCtx, cancel := context.WithTimeout(ctx, summaryDBCloneTimeout)
	defer cancel()
	if err := copySQLiteConsistentSnapshot(snapCtx, srcDB, dstDB); err != nil {
		log.Printf("同步对话摘要数据库失败 account_id=%d email=%s target=%s err=%v",
			acc.ID, maskEmailForLog(acc.Email), dstDB, err)
		warnings = append(warnings, "摘要数据库被占用或不可读，已跳过同步（不影响对话文件）")
	}
	return warnings
}

func isBlockedCloneDir(name string) bool {
	return cloneBlockedDirNames[strings.ToLower(strings.TrimSpace(name))]
}

func isBlockedCloneFile(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return cloneBlockedFileNames[lower] || strings.HasSuffix(lower, cloneTempFileSuffix)
}

func isSQLiteSidecarFile(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return strings.HasSuffix(lower, sqliteWALSuffix) ||
		strings.HasSuffix(lower, sqliteSHMSuffix) ||
		strings.HasSuffix(lower, sqliteJournalSuffix)
}

func collectRecentConversationCandidates(srcRoot string) ([]convCloneCandidate, error) {
	entries, err := os.ReadDir(srcRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []convCloneCandidate
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 || isBlockedCloneFile(name) || isSQLiteSidecarFile(name) {
			continue
		}
		srcPath := filepath.Join(srcRoot, name)
		info, err := os.Lstat(srcPath)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		effMod, activeWAL := sqliteSourceModTime(srcPath, info)
		out = append(out, convCloneCandidate{
			name:         name,
			id:           strings.TrimSuffix(name, filepath.Ext(name)),
			srcPath:      srcPath,
			effMod:       effMod,
			hasActiveWAL: activeWAL,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].effMod.Equal(out[j].effMod) {
			return out[i].effMod.After(out[j].effMod)
		}
		return out[i].name < out[j].name
	})
	if limit := cloneMaxRecentConversations; limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func syncOneConversation(ctx context.Context, acc Account, c convCloneCandidate, dstRoot string) (bool, error) {
	dstPath := filepath.Join(dstRoot, c.name)
	isDB := strings.HasSuffix(strings.ToLower(c.name), sqliteDBExt)
	if isDB && c.hasActiveWAL {
		needs, _, err := sqliteSnapshotNeedsSync(c.srcPath, dstPath)
		if err != nil || !needs {
			return false, err
		}
		snapCtx, cancel := context.WithTimeout(ctx, summaryDBCloneTimeout)
		defer cancel()
		if err := copySQLiteConsistentSnapshot(snapCtx, c.srcPath, dstPath); err == nil {
			return true, nil
		} else {
			log.Printf("活跃会话 WAL 快照回退普通拷贝 account_id=%d email=%s file=%s err=%v",
				acc.ID, maskEmailForLog(acc.Email), c.name, err)
		}
	}
	copied, err := copyFileIncremental(c.srcPath, dstPath)
	if err != nil {
		return false, err
	}
	if copied && isDB {
		removeSQLiteSidecars(dstPath)
	}
	return copied, nil
}

func syncRecentConversations(ctx context.Context, acc Account, srcRoot, dstRoot string) (int, []string, error) {
	candidates, err := collectRecentConversationCandidates(srcRoot)
	if err != nil || len(candidates) == 0 {
		return 0, nil, err
	}
	selectedIDs := make([]string, 0, len(candidates))
	for _, c := range candidates {
		if c.id != "" {
			selectedIDs = append(selectedIDs, c.id)
		}
	}
	jobs := make(chan convCloneCandidate, len(candidates))
	for _, c := range candidates {
		jobs <- c
	}
	close(jobs)

	var copied atomic.Int64
	var firstErr error
	var errMu sync.Mutex
	workers := min(cloneCopyConcurrency, len(candidates))
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for c := range jobs {
				if ctx.Err() != nil {
					return
				}
				ok, cerr := syncOneConversation(ctx, acc, c, dstRoot)
				if cerr != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = cerr
					}
					errMu.Unlock()
					return
				}
				if ok {
					copied.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return int(copied.Load()), selectedIDs, firstErr
	}
	return int(copied.Load()), selectedIDs, nil
}

func selectRecentBrainDirs(entries []os.DirEntry, priorityIDs []string) map[string]bool {
	priority := make(map[string]bool, len(priorityIDs))
	for _, id := range priorityIDs {
		priority[id] = true
	}
	type dirCand struct {
		name string
		mod  time.Time
	}
	var dirs []dirCand
	for _, e := range entries {
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 || isBlockedCloneDir(e.Name()) {
			continue
		}
		var mod time.Time
		if info, err := e.Info(); err == nil {
			mod = info.ModTime()
		}
		dirs = append(dirs, dirCand{name: e.Name(), mod: mod})
	}
	sort.Slice(dirs, func(i, j int) bool {
		if !dirs[i].mod.Equal(dirs[j].mod) {
			return dirs[i].mod.After(dirs[j].mod)
		}
		return dirs[i].name < dirs[j].name
	})
	selected := make(map[string]bool, len(priority)+cloneMaxRecentConversations)
	for _, d := range dirs {
		if priority[d.name] {
			selected[d.name] = true
		}
	}
	limit := cloneMaxRecentConversations
	for i, d := range dirs {
		if limit > 0 && i >= limit {
			break
		}
		selected[d.name] = true
	}
	return selected
}

func collectBrainFileTasks(srcRoot, dstRoot string, priorityIDs []string) ([]cloneFileTask, error) {
	entries, err := os.ReadDir(srcRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	selectedDirs := selectRecentBrainDirs(entries, priorityIDs)
	var tasks []cloneFileTask
	for _, e := range entries {
		name := e.Name()
		if e.Type()&os.ModeSymlink != 0 {
			continue
		}
		if !e.IsDir() {
			if !isBlockedCloneFile(name) && fileWithinBrainLimit(filepath.Join(srcRoot, name)) {
				tasks = append(tasks, cloneFileTask{src: filepath.Join(srcRoot, name), dst: filepath.Join(dstRoot, name)})
			}
			continue
		}
		if !selectedDirs[name] {
			continue
		}
		subSrc := filepath.Join(srcRoot, name)
		subDst := filepath.Join(dstRoot, name)
		if err := appendWalkBrainTasks(subSrc, subDst, &tasks); err != nil {
			return nil, err
		}
	}
	return tasks, nil
}

func appendWalkBrainTasks(subSrc, subDst string, tasks *[]cloneFileTask) error {
	return filepath.WalkDir(subSrc, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == subSrc {
			return nil
		}
		if d.IsDir() {
			if isBlockedCloneDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 || isBlockedCloneFile(d.Name()) {
			return nil
		}
		if info, ierr := d.Info(); ierr != nil || !info.Mode().IsRegular() || (cloneMaxBrainFileBytes > 0 && info.Size() > cloneMaxBrainFileBytes) {
			return nil
		}
		rel, err := filepath.Rel(subSrc, p)
		if err != nil {
			return err
		}
		*tasks = append(*tasks, cloneFileTask{src: p, dst: filepath.Join(subDst, rel)})
		return nil
	})
}

func fileWithinBrainLimit(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	return cloneMaxBrainFileBytes <= 0 || info.Size() <= cloneMaxBrainFileBytes
}

func syncRecentBrains(ctx context.Context, srcRoot, dstRoot string, priorityIDs []string) (int, error) {
	tasks, err := collectBrainFileTasks(srcRoot, dstRoot, priorityIDs)
	if err != nil || len(tasks) == 0 {
		return 0, err
	}
	return runParallelFileCopies(ctx, tasks)
}

func runParallelFileCopies(ctx context.Context, tasks []cloneFileTask) (int, error) {
	jobs := make(chan cloneFileTask, len(tasks))
	for _, t := range tasks {
		jobs <- t
	}
	close(jobs)

	var copied atomic.Int64
	var firstErr error
	var errMu sync.Mutex
	workers := min(cloneCopyConcurrency, len(tasks))
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for t := range jobs {
				if ctx.Err() != nil {
					return
				}
				didCopy, cerr := copyFileIncremental(t.src, t.dst)
				if cerr != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = cerr
					}
					errMu.Unlock()
					return
				}
				if didCopy {
					copied.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	return int(copied.Load()), firstErr
}

// syncIncrementalDir 单向增量复制目录内普通文件，绝不删除或覆盖目标中更新的文件，严格过滤黑名单项。
func syncIncrementalDir(srcRoot, dstRoot string) (int, error) {
	info, err := os.Stat(srcRoot)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil || !info.IsDir() {
		return 0, err
	}
	copied := 0
	walkErr := filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == srcRoot {
			return nil
		}
		if d.IsDir() {
			if isBlockedCloneDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 || isBlockedCloneFile(d.Name()) {
			return nil
		}
		rel, err := filepath.Rel(srcRoot, path)
		if err != nil {
			return err
		}
		didCopy, err := copyFileIncremental(path, filepath.Join(dstRoot, rel))
		if err != nil {
			return err
		}
		if didCopy {
			copied++
		}
		return nil
	})
	return copied, walkErr
}

// copyFileIncremental 仅在目标缺失、源 mtime 更新或同 mtime 且大小变化时以原子替换方式复制普通文件。
func copyFileIncremental(src, dst string) (bool, error) {
	if isBlockedCloneFile(filepath.Base(src)) || isBlockedCloneFile(filepath.Base(dst)) {
		return false, nil
	}
	srcInfo, err := os.Lstat(src)
	if err != nil {
		return false, err
	}
	if !srcInfo.Mode().IsRegular() {
		return false, nil
	}
	if !shouldCopyIncremental(srcInfo, dst) {
		return false, nil
	}
	if err := atomicCopyFile(src, dst, srcInfo.ModTime()); err != nil {
		return false, err
	}
	return true, nil
}

func shouldCopyIncremental(srcInfo os.FileInfo, dst string) bool {
	dstInfo, err := os.Stat(dst)
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	if dstInfo.IsDir() {
		return false
	}
	srcMod := srcInfo.ModTime()
	dstMod := dstInfo.ModTime()
	if dstMod.After(srcMod) {
		return false
	}
	if srcMod.After(dstMod) {
		return true
	}
	return srcInfo.Size() != dstInfo.Size()
}

// atomicCopyFile 使用 1 MB 复用缓冲区写入独立临时副本并原子替换，严禁硬链接以防主端与沙盒共享 inode 互相污染。
func atomicCopyFile(src, dst string, modTime time.Time) error {
	if err := os.MkdirAll(filepath.Dir(dst), cloneDirPerm); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp := dst + cloneTempFileSuffix
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, cloneFilePerm)
	if err != nil {
		return err
	}
	bufPtr := cloneCopyBufPool.Get().(*[]byte)
	_, copyErr := io.CopyBuffer(out, in, *bufPtr)
	cloneCopyBufPool.Put(bufPtr)
	if copyErr != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return copyErr
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Chtimes(tmp, modTime, modTime)
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func sqliteSourceModTime(srcPath string, srcInfo os.FileInfo) (modTime time.Time, hasActiveWAL bool) {
	modTime = srcInfo.ModTime()
	if !strings.HasSuffix(strings.ToLower(srcPath), sqliteDBExt) {
		return modTime, false
	}
	walInfo, err := os.Stat(srcPath + sqliteWALSuffix)
	if err != nil || !walInfo.Mode().IsRegular() {
		return modTime, false
	}
	if walInfo.ModTime().After(modTime) {
		modTime = walInfo.ModTime()
	}
	return modTime, walInfo.Size() > sqliteEmptyWALHeaderBytes
}

func sqliteSnapshotNeedsSync(srcPath, dstPath string) (needs bool, effMod time.Time, err error) {
	srcInfo, err := os.Lstat(srcPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, time.Time{}, nil
	}
	if err != nil {
		return false, time.Time{}, err
	}
	if !srcInfo.Mode().IsRegular() {
		return false, time.Time{}, nil
	}
	effMod, hasActiveWAL := sqliteSourceModTime(srcPath, srcInfo)
	dstInfo, derr := os.Stat(dstPath)
	if derr != nil {
		return errors.Is(derr, os.ErrNotExist), effMod, nil
	}
	if dstInfo.IsDir() || dstInfo.ModTime().After(effMod) {
		return false, effMod, nil
	}
	if effMod.After(dstInfo.ModTime()) {
		return true, effMod, nil
	}
	if hasActiveWAL {
		return true, effMod, nil
	}
	return srcInfo.Size() != dstInfo.Size(), effMod, nil
}

// copySQLiteConsistentSnapshot 以只读方式打开源库并通过 VACUUM INTO 导出一致性快照，再原子替换目标库并清理陈旧 WAL/SHM。
func copySQLiteConsistentSnapshot(ctx context.Context, srcPath, dstPath string) error {
	info, err := os.Lstat(srcPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return err
	}
	effMod, _ := sqliteSourceModTime(srcPath, info)
	if err := os.MkdirAll(filepath.Dir(dstPath), cloneDirPerm); err != nil {
		return err
	}
	tmpPath := dstPath + cloneTempFileSuffix
	_ = os.Remove(tmpPath)

	db, err := sql.Open("sqlite", sqliteReadOnlyURI(srcPath))
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	_, execErr := db.ExecContext(ctx, `VACUUM INTO ?`, tmpPath)
	closeErr := db.Close()
	if execErr != nil {
		_ = os.Remove(tmpPath)
		return execErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return closeErr
	}
	removeSQLiteSidecars(dstPath)
	_ = os.Chtimes(tmpPath, effMod, effMod)
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func sqliteReadOnlyURI(path string) string {
	abs, err := filepath.Abs(path)
	if err == nil {
		path = abs
	}
	slash := filepath.ToSlash(path)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	u := url.URL{
		Scheme:   "file",
		Path:     slash,
		RawQuery: fmt.Sprintf("mode=ro&_pragma=busy_timeout(%d)", sqliteCloneBusyTimeoutMS),
	}
	return u.String()
}

func removeSQLiteSidecars(dbPath string) {
	_ = os.Remove(dbPath + sqliteWALSuffix)
	_ = os.Remove(dbPath + sqliteSHMSuffix)
}

// mergeAppStorageProjectsOrder 无损合并宿主机 app_storage.json 的 projectsOrder 到目标沙盒，保留目标顺序与全部其它字段。
func mergeAppStorageProjectsOrder(srcPath, dstPath string) error {
	srcMap, err := readJSONObjectMap(srcPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	srcRaw, hasSrc := srcMap[projectsOrderKey]
	if !hasSrc {
		return nil
	}
	srcItems, srcAsStr, ok := decodeProjectsOrder(srcRaw)
	if !ok || len(srcItems) == 0 {
		return nil
	}

	dstMap, err := readJSONObjectMap(dstPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if dstMap == nil {
		dstMap = map[string]json.RawMessage{}
	}
	dstItems, dstAsStr, hasDst := decodeProjectsOrder(dstMap[projectsOrderKey])
	asStr := srcAsStr
	if hasDst {
		asStr = dstAsStr
	}

	merged, changed := appendMissingOrderItems(dstItems, srcItems)
	if hasDst && !changed {
		return nil
	}
	encoded, err := encodeProjectsOrder(merged, asStr)
	if err != nil {
		return err
	}
	dstMap[projectsOrderKey] = encoded
	return writeJSONObjectAtomic(dstPath, dstMap)
}

func readJSONObjectMap(path string) (map[string]json.RawMessage, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func decodeProjectsOrder(raw json.RawMessage) (items []string, asString bool, ok bool) {
	if len(raw) == 0 {
		return nil, false, false
	}
	if err := json.Unmarshal(raw, &items); err == nil {
		return items, false, true
	}
	var encoded string
	if err := json.Unmarshal(raw, &encoded); err == nil {
		if err := json.Unmarshal([]byte(encoded), &items); err == nil {
			return items, true, true
		}
	}
	return nil, false, false
}

func encodeProjectsOrder(items []string, asString bool) (json.RawMessage, error) {
	arrBytes, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	if !asString {
		return json.RawMessage(arrBytes), nil
	}
	strBytes, err := json.Marshal(string(arrBytes))
	if err != nil {
		return nil, err
	}
	return json.RawMessage(strBytes), nil
}

func appendMissingOrderItems(dstItems, srcItems []string) ([]string, bool) {
	seen := make(map[string]bool, len(dstItems)+len(srcItems))
	out := make([]string, 0, len(dstItems)+len(srcItems))
	for _, item := range dstItems {
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	changed := false
	for _, item := range srcItems {
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
		changed = true
	}
	return out, changed
}

func writeJSONObjectAtomic(path string, obj map[string]json.RawMessage) error {
	if err := os.MkdirAll(filepath.Dir(path), cloneDirPerm); err != nil {
		return err
	}
	out, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + cloneTempFileSuffix
	if err := os.WriteFile(tmp, out, cloneFilePerm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func maskEmailForLog(email string) string {
	email = strings.TrimSpace(email)
	local, domain, ok := strings.Cut(email, "@")
	if !ok || local == "" {
		return emailMaskPlaceholder
	}
	runes := []rune(local)
	keep := minEmailMaskPrefixLen
	if len(runes) <= keep {
		keep = 1
	}
	return string(runes[:keep]) + emailMaskPlaceholder + "@" + domain
}
