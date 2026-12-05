package main

// 多槽位独立沙盒（Sandbox Slots）：
// 将「沙盒目录」与「账号」解耦，用户可独立创建多个命名沙盒（如 沙盒 1 / 沙盒 2），
// 一键复制主客户端最近对话快照到沙盒中，并在任意沙盒内随时切号而保留该沙盒的全部历史对话与窗口状态；
// 切号或同步时仅关闭目标沙盒自身的 --user-data-dir 进程树，绝不误关主端或其它沙盒。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	sandboxSlotsDirName      = "slots"
	sandboxSlotSlugPrefix    = "slot-"
	sandboxSlotDefaultPrefix = "沙盒 "
	maxSandboxSlotNameRunes  = 32
	sandboxStopPollInterval  = 100 * time.Millisecond
	sandboxStopPollTimeout   = 3 * time.Second
)

var (
	errSandboxSlotNotFound    = errors.New("沙盒不存在")
	stopSandboxDirProcessesFn = stopSandboxDirProcessesPlatform
)

type SandboxSlot struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Slug       string `json:"slug"`
	AccountID  int64  `json:"account_id"`
	Email      string `json:"email"`
	LastSyncAt int64  `json:"last_sync_at"`
	UpdatedAt  int64  `json:"updated_at"`
	CreatedAt  int64  `json:"created_at"`
}

type SandboxSlotView struct {
	SandboxSlot
	Running bool `json:"running"`
}

type createSandboxSlotRequest struct {
	Name          string `json:"name"`
	AccountID     int64  `json:"account_id"`
	CloneFromMain bool   `json:"clone_from_main"`
	Open          *bool  `json:"open,omitempty"`
}

type createSandboxSlotResponse struct {
	Slot                SandboxSlotView `json:"slot"`
	ClonedConversations int             `json:"cloned_conversations"`
	ClonedBrains        int             `json:"cloned_brains"`
	Warning             string          `json:"warning,omitempty"`
}

type renameSandboxSlotRequest struct {
	Name string `json:"name"`
}

type switchSandboxSlotRequest struct {
	AccountID int64 `json:"account_id"`
	Next      bool  `json:"next"`
}

type switchSandboxSlotResponse struct {
	Slot          SandboxSlotView `json:"slot"`
	PreviousEmail string          `json:"previous_email,omitempty"`
	Warning       string          `json:"warning,omitempty"`
}

type syncSandboxSlotRequest struct {
	Restart bool `json:"restart"`
}

/* ---------- Store 槽位持久化 ---------- */

func scanSandboxSlot(row interface{ Scan(...any) error }) (SandboxSlot, error) {
	var s SandboxSlot
	err := row.Scan(&s.ID, &s.Name, &s.Slug, &s.AccountID, &s.Email, &s.LastSyncAt, &s.UpdatedAt, &s.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return SandboxSlot{}, errSandboxSlotNotFound
	}
	return s, err
}

func (s *Store) ListSandboxSlots() ([]SandboxSlot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT id, name, slug, account_id, email, last_sync_at, updated_at, created_at FROM sandbox_slots ORDER BY id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SandboxSlot, 0)
	for rows.Next() {
		slot, err := scanSandboxSlot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, slot)
	}
	return out, rows.Err()
}

func (s *Store) GetSandboxSlot(id int64) (SandboxSlot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return scanSandboxSlot(s.db.QueryRow(
		`SELECT id, name, slug, account_id, email, last_sync_at, updated_at, created_at FROM sandbox_slots WHERE id = ?`, id,
	))
}

func (s *Store) GetSandboxSlotBySlug(slug string) (SandboxSlot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return scanSandboxSlot(s.db.QueryRow(
		`SELECT id, name, slug, account_id, email, last_sync_at, updated_at, created_at FROM sandbox_slots WHERE slug = ?`, slug,
	))
}

func (s *Store) CreateSandboxSlot(slot *SandboxSlot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	if slot.CreatedAt == 0 {
		slot.CreatedAt = now
	}
	if slot.UpdatedAt == 0 {
		slot.UpdatedAt = now
	}
	res, err := s.db.Exec(
		`INSERT INTO sandbox_slots (name, slug, account_id, email, last_sync_at, updated_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		slot.Name, slot.Slug, slot.AccountID, slot.Email, slot.LastSyncAt, slot.UpdatedAt, slot.CreatedAt,
	)
	if err != nil {
		return err
	}
	slot.ID, _ = res.LastInsertId()
	return nil
}

func (s *Store) UpdateSandboxSlotName(id int64, name string) (SandboxSlot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE sandbox_slots SET name = ? WHERE id = ?`, name, id)
	if err != nil {
		return SandboxSlot{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return SandboxSlot{}, errSandboxSlotNotFound
	}
	return scanSandboxSlot(s.db.QueryRow(
		`SELECT id, name, slug, account_id, email, last_sync_at, updated_at, created_at FROM sandbox_slots WHERE id = ?`, id,
	))
}

func (s *Store) UpdateSandboxSlotAccount(id, accountID int64, email string, updatedAt int64) (SandboxSlot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		`UPDATE sandbox_slots SET account_id = ?, email = ?, updated_at = ? WHERE id = ?`,
		accountID, email, updatedAt, id,
	)
	if err != nil {
		return SandboxSlot{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return SandboxSlot{}, errSandboxSlotNotFound
	}
	return scanSandboxSlot(s.db.QueryRow(
		`SELECT id, name, slug, account_id, email, last_sync_at, updated_at, created_at FROM sandbox_slots WHERE id = ?`, id,
	))
}

func (s *Store) UpdateSandboxSlotSyncAt(id int64, syncAt int64) (SandboxSlot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE sandbox_slots SET last_sync_at = ? WHERE id = ?`, syncAt, id)
	if err != nil {
		return SandboxSlot{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return SandboxSlot{}, errSandboxSlotNotFound
	}
	return scanSandboxSlot(s.db.QueryRow(
		`SELECT id, name, slug, account_id, email, last_sync_at, updated_at, created_at FROM sandbox_slots WHERE id = ?`, id,
	))
}

func (s *Store) DeleteSandboxSlot(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM sandbox_slots WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errSandboxSlotNotFound
	}
	return nil
}

/* ---------- 路径、命名与单沙盒进程关闭 ---------- */

func (a *App) sandboxSlotDir(slug string) string {
	return filepath.Join(a.dataDir, "sandboxes", sandboxSlotsDirName, slug)
}

func (a *App) slotView(slot SandboxSlot) SandboxSlotView {
	return SandboxSlotView{
		SandboxSlot: slot,
		Running:     cloneSandboxRunningFn(a.sandboxSlotDir(slot.Slug)),
	}
}

func normalizeSandboxSlotName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", errors.New("沙盒名称不能为空")
	}
	if len([]rune(name)) > maxSandboxSlotNameRunes {
		return "", fmt.Errorf("沙盒名称不能超过 %d 个字符", maxSandboxSlotNameRunes)
	}
	return name, nil
}

func nextDefaultSandboxName(existing []SandboxSlot) string {
	used := make(map[string]bool, len(existing))
	for _, s := range existing {
		used[strings.ToLower(strings.TrimSpace(s.Name))] = true
	}
	for i := 1; ; i++ {
		cand := fmt.Sprintf("%s%d", sandboxSlotDefaultPrefix, i)
		if !used[strings.ToLower(cand)] {
			return cand
		}
	}
}

func newSandboxSlotSlug() string {
	return sandboxSlotSlugPrefix + strconv.FormatInt(time.Now().UnixNano(), 36)
}

func cleanStoppedSandboxRuntimeLocks(slotDir string) {
	agyDir := sandboxAntigravityDir(slotDir)
	_ = os.RemoveAll(filepath.Join(agyDir, "daemon"))
	_ = os.RemoveAll(filepath.Join(agyDir, "presence"))
}

func closeSandboxDirProcesses(slotDir string) error {
	if !cloneSandboxRunningFn(slotDir) {
		cleanStoppedSandboxRuntimeLocks(slotDir)
		return nil
	}
	if err := stopSandboxDirProcessesFn(slotDir); err != nil {
		return err
	}
	deadline := time.Now().Add(sandboxStopPollTimeout)
	for time.Now().Before(deadline) {
		if !cloneSandboxRunningFn(slotDir) {
			cleanStoppedSandboxRuntimeLocks(slotDir)
			return nil
		}
		time.Sleep(sandboxStopPollInterval)
	}
	if cloneSandboxRunningFn(slotDir) {
		return errors.New("目标沙盒窗口未能关闭，请手动关闭该沙盒窗口后重试")
	}
	cleanStoppedSandboxRuntimeLocks(slotDir)
	return nil
}

func (a *App) activeSandboxSlotState() (byAccID map[int64][]string, byEmail map[string][]string) {
	byAccID = map[int64][]string{}
	byEmail = map[string][]string{}
	slots, err := a.store.ListSandboxSlots()
	if err != nil {
		return byAccID, byEmail
	}
	for _, slot := range slots {
		if !cloneSandboxRunningFn(a.sandboxSlotDir(slot.Slug)) {
			continue
		}
		if slot.AccountID > 0 {
			byAccID[slot.AccountID] = append(byAccID[slot.AccountID], slot.Name)
		}
		if slot.Email != "" {
			key := strings.ToLower(strings.TrimSpace(slot.Email))
			byEmail[key] = append(byEmail[key], slot.Name)
		}
	}
	return byAccID, byEmail
}

/* ---------- 业务编排：建槽 / 启动 / 切号 / 同步 / 删除 ---------- */

func (a *App) prepareNewSlotDirLocked(
	ctx context.Context,
	acc Account,
	st Settings,
	ed sandboxEditor,
	slotDir string,
	cloneFromMain bool,
) (cloneSandboxResult, error) {
	a.sandboxMu.Lock()
	defer a.sandboxMu.Unlock()

	profile, err := a.deviceProfileFor(acc)
	if err != nil {
		return cloneSandboxResult{}, err
	}
	type credsRes struct {
		creds agyCreds
		err   error
	}
	credsCh := make(chan credsRes, 1)
	go func() {
		c, cerr := cloneFreshCredsFn(a, ctx, acc, st)
		credsCh <- credsRes{creds: c, err: cerr}
	}()

	res := cloneSandboxResult{Email: acc.Email}
	var cloneErr error
	if cloneFromMain {
		res, cloneErr = cloneHostAntigravitySnapshot(ctx, acc, slotDir)
	}
	cr := <-credsCh
	if cr.err != nil {
		return cloneSandboxResult{}, cr.err
	}
	if cloneErr != nil {
		return cloneSandboxResult{}, cloneErr
	}
	if err := prepareIDESandboxDir(slotDir, ed.defaultDataDir, cr.creds, profile); err != nil {
		return cloneSandboxResult{}, err
	}
	if cloneFromMain {
		appendAppStorageOrderWarning(acc, ed.defaultDataDir, slotDir, &res)
	}
	return res, nil
}

func (a *App) createSandboxSlot(ctx context.Context, req createSandboxSlotRequest) (createSandboxSlotResponse, error) {
	acc, err := a.store.GetAccount(req.AccountID)
	if err != nil {
		return createSandboxSlotResponse{}, err
	}
	if acc.RefreshToken == "" {
		return createSandboxSlotResponse{}, fmt.Errorf("%s 还没授权，先点「授权」", acc.Email)
	}
	existing, err := a.store.ListSandboxSlots()
	if err != nil {
		return createSandboxSlotResponse{}, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = nextDefaultSandboxName(existing)
	} else if name, err = normalizeSandboxSlotName(name); err != nil {
		return createSandboxSlotResponse{}, err
	}
	st, err := a.store.GetSettings()
	if err != nil {
		return createSandboxSlotResponse{}, err
	}
	ed, err := cloneLocateEditorFn(st)
	if err != nil {
		return createSandboxSlotResponse{}, err
	}
	slug := newSandboxSlotSlug()
	slotDir := a.sandboxSlotDir(slug)
	started := time.Now()
	cloneRes, err := a.prepareNewSlotDirLocked(ctx, acc, st, ed, slotDir, req.CloneFromMain)
	if err != nil {
		_ = os.RemoveAll(slotDir)
		return createSandboxSlotResponse{}, err
	}
	now := time.Now().Unix()
	slot := SandboxSlot{Name: name, Slug: slug, AccountID: acc.ID, Email: acc.Email, UpdatedAt: now, CreatedAt: now}
	if req.CloneFromMain {
		slot.LastSyncAt = now
	}
	if err := a.store.CreateSandboxSlot(&slot); err != nil {
		_ = os.RemoveAll(slotDir)
		return createSandboxSlotResponse{}, err
	}
	shouldOpen := req.Open == nil || *req.Open
	if shouldOpen {
		if err := launchClonedIDESandbox(ed, slotDir, proxyFor(acc, st)); err != nil {
			log.Printf("新建沙盒启动 IDE 失败 slot=%s email=%s err=%v", slot.Slug, maskEmailForLog(acc.Email), err)
			return createSandboxSlotResponse{}, fmt.Errorf("沙盒已创建，但启动 IDE 失败：%w", err)
		}
		_ = a.store.SetSwitchedAt(acc.ID, now)
	}
	a.recordCreateSlotEvent(slot, acc, req.CloneFromMain, cloneRes, time.Since(started))
	return createSandboxSlotResponse{
		Slot:                a.slotView(slot),
		ClonedConversations: cloneRes.ClonedConversations,
		ClonedBrains:        cloneRes.ClonedBrains,
		Warning:             cloneRes.Warning,
	}, nil
}

func (a *App) recordCreateSlotEvent(slot SandboxSlot, acc Account, cloned bool, res cloneSandboxResult, elapsed time.Duration) {
	title := fmt.Sprintf("新建独立沙盒「%s」", slot.Name)
	detail := fmt.Sprintf("绑定账号 %s（耗时 %dms）", acc.Email, elapsed.Milliseconds())
	if cloned {
		title = fmt.Sprintf("复制主会话并新建「%s」", slot.Name)
		detail = fmt.Sprintf("绑定 %s，克隆 %d 个对话、%d 个 brain（耗时 %dms）", acc.Email, res.ClonedConversations, res.ClonedBrains, elapsed.Milliseconds())
		if res.Warning != "" {
			detail += "（" + res.Warning + "）"
		}
	}
	a.logEvent(acc.ID, acc.Email, eventSandbox, levelOK, title, detail)
	log.Printf("已创建独立沙盒 slot=%s name=%s email=%s cloned=%v conv=%d brain=%d elapsed_ms=%d",
		slot.Slug, slot.Name, maskEmailForLog(acc.Email), cloned, res.ClonedConversations, res.ClonedBrains, elapsed.Milliseconds())
}

func launchSlotWindow(ed sandboxEditor, slotDir, proxy string, alreadyRunning bool) error {
	args := []string{"--user-data-dir=" + slotDir}
	if ed.extensionsDir != "" {
		args = append(args, "--extensions-dir="+ed.extensionsDir)
	}
	if !alreadyRunning {
		args = append(args, "--new-window")
	}
	if proxy != "" {
		args = append(args, "--proxy-server="+proxy)
	}
	env := buildIDESandboxEnv(os.Environ(), sandboxHomeDir(slotDir), proxy)
	return cloneStartDetachedFn(ed.exe, args, env)
}

func (a *App) launchSandboxSlot(ctx context.Context, slotID int64) (SandboxSlotView, error) {
	slot, err := a.store.GetSandboxSlot(slotID)
	if err != nil {
		return SandboxSlotView{}, err
	}
	acc, err := a.store.GetAccount(slot.AccountID)
	if err != nil {
		return SandboxSlotView{}, errors.New("该沙盒当前绑定的账号已不存在，请先为它切入一个已授权账号")
	}
	if acc.RefreshToken == "" {
		return SandboxSlotView{}, fmt.Errorf("%s 还没授权，请先授权或为该沙盒切换其它账号", acc.Email)
	}
	st, err := a.store.GetSettings()
	if err != nil {
		return SandboxSlotView{}, err
	}
	ed, err := cloneLocateEditorFn(st)
	if err != nil {
		return SandboxSlotView{}, err
	}
	slotDir := a.sandboxSlotDir(slot.Slug)

	a.sandboxMu.Lock()
	running := cloneSandboxRunningFn(slotDir)
	if !running {
		creds, ferr := cloneFreshCredsFn(a, ctx, acc, st)
		if ferr != nil {
			a.sandboxMu.Unlock()
			return SandboxSlotView{}, ferr
		}
		profile, perr := a.deviceProfileFor(acc)
		if perr != nil {
			a.sandboxMu.Unlock()
			return SandboxSlotView{}, perr
		}
		cleanStoppedSandboxRuntimeLocks(slotDir)
		if ierr := prepareIDESandboxDir(slotDir, ed.defaultDataDir, creds, profile); ierr != nil {
			a.sandboxMu.Unlock()
			return SandboxSlotView{}, ierr
		}
	}
	a.sandboxMu.Unlock()

	if err := launchSlotWindow(ed, slotDir, proxyFor(acc, st), running); err != nil {
		return SandboxSlotView{}, fmt.Errorf("启动沙盒 IDE 失败：%w", err)
	}
	if !running {
		now := time.Now().Unix()
		_ = a.store.SetSwitchedAt(acc.ID, now)
		if updated, uerr := a.store.UpdateSandboxSlotAccount(slot.ID, acc.ID, acc.Email, now); uerr == nil {
			slot = updated
		}
		a.logEvent(acc.ID, acc.Email, eventSandbox, levelInfo, fmt.Sprintf("启动沙盒「%s」", slot.Name), "保留全部沙盒对话并启动窗口")
	}
	return a.slotView(slot), nil
}

func (a *App) resolveSwitchTargetAccount(slot SandboxSlot, st Settings, req switchSandboxSlotRequest) (Account, error) {
	if req.Next {
		accs, err := a.store.ListAccounts()
		if err != nil {
			return Account{}, err
		}
		cand, ok := pickNextAccount(accs, st, today(), slot.AccountID)
		if !ok {
			return Account{}, fmt.Errorf("没有符合条件的高额度候选账号（目标池 %s，阈值 %d%%）", st.NextPool, st.NextThreshold)
		}
		return cand, nil
	}
	acc, err := a.store.GetAccount(req.AccountID)
	if err != nil {
		return Account{}, err
	}
	if acc.RefreshToken == "" {
		return Account{}, fmt.Errorf("%s 还没授权，先点「授权」", acc.Email)
	}
	return acc, nil
}

func (a *App) switchSandboxSlotAccount(ctx context.Context, slotID int64, req switchSandboxSlotRequest) (switchSandboxSlotResponse, error) {
	slot, err := a.store.GetSandboxSlot(slotID)
	if err != nil {
		return switchSandboxSlotResponse{}, err
	}
	st, err := a.store.GetSettings()
	if err != nil {
		return switchSandboxSlotResponse{}, err
	}
	targetAcc, err := a.resolveSwitchTargetAccount(slot, st, req)
	if err != nil {
		return switchSandboxSlotResponse{}, err
	}
	ed, err := cloneLocateEditorFn(st)
	if err != nil {
		return switchSandboxSlotResponse{}, err
	}
	slotDir := a.sandboxSlotDir(slot.Slug)
	prevEmail := slot.Email

	// 先联网刷新新账号凭据，确保网络正常再关闭目标沙盒窗口，避免凭据失败时白关窗口。
	creds, err := cloneFreshCredsFn(a, ctx, targetAcc, st)
	if err != nil {
		return switchSandboxSlotResponse{}, err
	}
	profile, err := a.deviceProfileFor(targetAcc)
	if err != nil {
		return switchSandboxSlotResponse{}, err
	}

	a.sandboxMu.Lock()
	if err := closeSandboxDirProcesses(slotDir); err != nil {
		a.sandboxMu.Unlock()
		return switchSandboxSlotResponse{}, err
	}
	if err := prepareIDESandboxDir(slotDir, ed.defaultDataDir, creds, profile); err != nil {
		a.sandboxMu.Unlock()
		return switchSandboxSlotResponse{}, err
	}
	a.sandboxMu.Unlock()

	now := time.Now().Unix()
	updated, err := a.store.UpdateSandboxSlotAccount(slot.ID, targetAcc.ID, targetAcc.Email, now)
	if err != nil {
		return switchSandboxSlotResponse{}, err
	}
	_ = a.store.SetSwitchedAt(targetAcc.ID, now)

	warning := ""
	if err := launchSlotWindow(ed, slotDir, proxyFor(targetAcc, st), false); err != nil {
		warning = "账号已切好，但自动重开沙盒失败：" + err.Error()
		log.Printf("沙盒切号后重开失败 slot=%s email=%s err=%v", slot.Slug, maskEmailForLog(targetAcc.Email), err)
	}
	detail := fmt.Sprintf("沙盒「%s」已切换为 %s（保留全部历史对话）", updated.Name, targetAcc.Email)
	if prevEmail != "" && !sameGoogleAccount(prevEmail, targetAcc.Email) {
		detail = fmt.Sprintf("沙盒「%s」已由 %s 切换为 %s（保留全部历史对话）", updated.Name, prevEmail, targetAcc.Email)
	}
	a.logEvent(targetAcc.ID, targetAcc.Email, eventSwitch, levelOK, fmt.Sprintf("沙盒「%s」切号接力", updated.Name), detail)
	log.Printf("已完成沙盒切号 slot=%s name=%s from=%s to=%s", slot.Slug, updated.Name, maskEmailForLog(prevEmail), maskEmailForLog(targetAcc.Email))
	return switchSandboxSlotResponse{Slot: a.slotView(updated), PreviousEmail: prevEmail, Warning: warning}, nil
}

func (a *App) syncSandboxSlotFromMain(ctx context.Context, slotID int64, restart bool) (createSandboxSlotResponse, error) {
	slot, err := a.store.GetSandboxSlot(slotID)
	if err != nil {
		return createSandboxSlotResponse{}, err
	}
	st, err := a.store.GetSettings()
	if err != nil {
		return createSandboxSlotResponse{}, err
	}
	ed, err := cloneLocateEditorFn(st)
	if err != nil {
		return createSandboxSlotResponse{}, err
	}
	slotDir := a.sandboxSlotDir(slot.Slug)
	acc, _ := a.store.GetAccount(slot.AccountID)
	if acc.Email == "" {
		acc.Email = slot.Email
	}

	a.sandboxMu.Lock()
	wasRunning := cloneSandboxRunningFn(slotDir)
	if wasRunning && !restart {
		a.sandboxMu.Unlock()
		return createSandboxSlotResponse{}, errSandboxRunning
	}
	if wasRunning {
		if err := closeSandboxDirProcesses(slotDir); err != nil {
			a.sandboxMu.Unlock()
			return createSandboxSlotResponse{}, err
		}
	}
	res, err := cloneHostAntigravitySnapshot(ctx, acc, slotDir)
	if err == nil {
		appendAppStorageOrderWarning(acc, ed.defaultDataDir, slotDir, &res)
	}
	a.sandboxMu.Unlock()
	if err != nil {
		return createSandboxSlotResponse{}, err
	}

	updated, uerr := a.store.UpdateSandboxSlotSyncAt(slot.ID, time.Now().Unix())
	if uerr == nil {
		slot = updated
	}
	if wasRunning && restart {
		if lerr := launchSlotWindow(ed, slotDir, proxyFor(acc, st), false); lerr != nil {
			msg := "同步完成但自动重开失败：" + lerr.Error()
			if res.Warning == "" {
				res.Warning = msg
			} else {
				res.Warning += "；" + msg
			}
		}
	}
	detail := fmt.Sprintf("向沙盒「%s」增量同步 %d 个对话、%d 个 brain 文件", slot.Name, res.ClonedConversations, res.ClonedBrains)
	a.logEvent(slot.AccountID, slot.Email, eventSandbox, levelOK, fmt.Sprintf("同步主端会话到「%s」", slot.Name), detail)
	return createSandboxSlotResponse{
		Slot:                a.slotView(slot),
		ClonedConversations: res.ClonedConversations,
		ClonedBrains:        res.ClonedBrains,
		Warning:             res.Warning,
	}, nil
}

func (a *App) deleteSandboxSlot(slotID int64) error {
	slot, err := a.store.GetSandboxSlot(slotID)
	if err != nil {
		return err
	}
	slotDir := a.sandboxSlotDir(slot.Slug)
	a.sandboxMu.Lock()
	err = closeSandboxDirProcesses(slotDir)
	if err == nil {
		err = os.RemoveAll(slotDir)
	}
	a.sandboxMu.Unlock()
	if err != nil {
		return fmt.Errorf("删除沙盒目录失败：%w", err)
	}
	if err := a.store.DeleteSandboxSlot(slot.ID); err != nil {
		return err
	}
	a.logEvent(slot.AccountID, slot.Email, eventSandbox, levelInfo, fmt.Sprintf("删除沙盒「%s」", slot.Name), "已清理沙盒目录并释放磁盘空间")
	return nil
}

/* ---------- HTTP Handlers ---------- */

func writeSandboxSlotErr(w http.ResponseWriter, err error) {
	if errors.Is(err, errSandboxSlotNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if errors.Is(err, errSandboxRunning) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeErr(w, err)
}

func (a *App) listSandboxSlotsHandler(w http.ResponseWriter, _ *http.Request) {
	slots, err := a.store.ListSandboxSlots()
	if err != nil {
		writeErr(w, err)
		return
	}
	views := make([]SandboxSlotView, 0, len(slots))
	for _, s := range slots {
		views = append(views, a.slotView(s))
	}
	writeJSON(w, http.StatusOK, views)
}

func (a *App) createSandboxSlotHandler(w http.ResponseWriter, r *http.Request) {
	var req createSandboxSlotRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sandboxCloneTimeout)
	defer cancel()
	res, err := a.createSandboxSlot(ctx, req)
	if err != nil {
		writeSandboxSlotErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (a *App) renameSandboxSlotHandler(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req renameSandboxSlotRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	name, err := normalizeSandboxSlotName(req.Name)
	if err != nil {
		writeErr(w, err)
		return
	}
	slot, err := a.store.UpdateSandboxSlotName(id, name)
	if err != nil {
		writeSandboxSlotErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.slotView(slot))
}

func (a *App) launchSandboxSlotHandler(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sandboxCloneTimeout)
	defer cancel()
	view, err := a.launchSandboxSlot(ctx, id)
	if err != nil {
		writeSandboxSlotErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) switchSandboxSlotHandler(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req switchSandboxSlotRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sandboxCloneTimeout)
	defer cancel()
	res, err := a.switchSandboxSlotAccount(ctx, id, req)
	if err != nil {
		writeSandboxSlotErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *App) syncSandboxSlotMainHandler(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req syncSandboxSlotRequest
	if r.ContentLength > 0 {
		if err := readJSON(w, r, &req); err != nil {
			writeErr(w, err)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), sandboxCloneTimeout)
	defer cancel()
	res, err := a.syncSandboxSlotFromMain(ctx, id, req.Restart)
	if err != nil {
		writeSandboxSlotErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *App) deleteSandboxSlotHandler(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.deleteSandboxSlot(id); err != nil {
		writeSandboxSlotErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
