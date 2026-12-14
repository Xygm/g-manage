//go:build windows

package main

// 把账号密码写进程序自带浏览器（独立 Chrome 资料）的密码库，打开 Google 登录页时可以直接从下拉里选。
//
// Chrome 新写入的密码用 App-Bound 加密（v20，外部程序无法生成），但仍能读取旧格式 v10：
// AES-256-GCM，密钥在 Local State 的 os_crypt.encrypted_key 里、由当前 Windows 用户的 DPAPI 保护。
// 只能在这个资料的 Chrome 没运行时写，运行中的 Chrome 独占着数据库。

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	googleSignonRealm = "https://accounts.google.com/"
	chromeV10Prefix   = "v10"
	// PasswordForm::Type::kImported，和 Chrome「导入密码」写入的条目一样。
	passwordTypeImported = 4
)

var errChromeRunning = errors.New("这个账号的浏览器正开着，下次关掉后再打开时会自动写入")

// syncChromePassword 确保独立浏览器资料里存着这个账号的 Google 密码；已经一致时不动。
func syncChromePassword(chrome, userDataDir, proxy, email, password string) error {
	if err := ensureChromeProfile(chrome, userDataDir, proxy); err != nil {
		return err
	}
	if chromeRunning(userDataDir) {
		return errChromeRunning
	}
	key, err := chromeOSCryptKey(userDataDir)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(userDataDir, "Default", "Login Data")+"?_pragma=busy_timeout(0)")
	if err != nil {
		return err
	}
	defer db.Close()

	rows, err := db.Query(`SELECT id, password_value FROM logins WHERE signon_realm = ? AND username_value = ?`, googleSignonRealm, email)
	if err != nil {
		return fmt.Errorf("读取浏览器密码库失败：%w", err)
	}
	var stale []int64
	found := false
	for rows.Next() {
		var id int64
		var blob []byte
		if err := rows.Scan(&id, &blob); err != nil {
			rows.Close()
			return err
		}
		found = true
		if plain, ok := decryptV10(key, blob); !ok || plain != password {
			stale = append(stale, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if found && len(stale) == 0 {
		return nil // 已是最新
	}

	blob, err := encryptV10(key, password)
	if err != nil {
		return err
	}
	now := chromeTime(time.Now())
	if !found {
		_, err = db.Exec(`INSERT INTO logins (origin_url, action_url, username_element, username_value, password_element, password_value,
			submit_element, signon_realm, date_created, blacklisted_by_user, scheme, password_type, times_used, date_password_modified)
			VALUES (?, '', '', ?, '', ?, '', ?, ?, 0, 0, ?, 0, ?)`,
			googleSignonRealm, email, blob, googleSignonRealm, now, passwordTypeImported, now)
	} else {
		for _, id := range stale {
			if _, err = db.Exec(`UPDATE logins SET password_value = ?, date_password_modified = ? WHERE id = ?`, blob, now, id); err != nil {
				break
			}
		}
	}
	if err != nil {
		return fmt.Errorf("写入浏览器密码库失败：%w", err)
	}
	return nil
}

// chromeRunning：使用只读独占句柄试探 user-data-dir\lockfile，不再依赖 os.Remove 副作用。
func chromeRunning(userDataDir string) bool {
	return windowsLockfileHeld(filepath.Join(userDataDir, "lockfile"))
}

// loginDataHasTable 确认 Login Data 不仅文件存在，且 Chrome 已完成 logins 表初始化建表事务。
func loginDataHasTable(loginDataPath string) bool {
	fi, err := os.Stat(loginDataPath)
	if err != nil || fi.IsDir() || fi.Size() == 0 {
		return false
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(loginDataPath)+"?mode=ro&_pragma=busy_timeout(200)")
	if err != nil {
		return false
	}
	defer db.Close()
	var ok int
	if err := db.QueryRow(`SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'logins' LIMIT 1`).Scan(&ok); err != nil {
		return false
	}
	return ok == 1
}

// ensureChromeProfile：资料还没被 Chrome 完整初始化（缺少密钥或 logins 表尚未建好）时，用无界面模式启动一次让它生成。
// 注意：Windows 下运行中的 Chrome 独占锁定 Default\Login Data，运行期间外部无法用 SQLite 打开该库；
// 因此运行期仅等待 Local State 密钥与调试端点就绪且 Login Data 落盘，随后通过 CDP Browser.close 让无头实例优雅刷盘退出，
// 等文件锁释放后再校验 logins 表结构。
func ensureChromeProfile(chrome, userDataDir, proxy string) error {
	loginDataPath := filepath.Join(userDataDir, "Default", "Login Data")
	ready := func() bool {
		if _, err := chromeOSCryptKey(userDataDir); err != nil {
			return false
		}
		return loginDataHasTable(loginDataPath)
	}
	if ready() {
		return nil
	}
	if chromeRunning(userDataDir) {
		return errChromeRunning
	}
	// 自愈历史残留的 0 字节或缺表半成品 Login Data
	if fileExists(loginDataPath) && !loginDataHasTable(loginDataPath) {
		for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
			_ = os.Remove(loginDataPath + suffix)
		}
	}
	if err := os.MkdirAll(userDataDir, 0o755); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(userDataDir, "DevToolsActivePort"))

	args := []string{
		"--headless=new",
		"--user-data-dir=" + userDataDir,
		"--remote-debugging-port=0",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-features=" + chromeQuietFeatures,
	}
	if proxy != "" {
		args = append(args, "--proxy-server="+proxy)
	}
	cmd := exec.Command(chrome, append(args, "about:blank")...)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("初始化浏览器资料失败：%w", err)
	}

	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()

	var stopOnce sync.Once
	stopHeadless := func() {
		stopOnce.Do(func() {
			dctx, dcancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
			if cli, err := dialCDPFromDir(dctx, userDataDir); err == nil {
				cctx, ccancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
				_ = cli.call(cctx, "", "Browser.close", nil, nil)
				ccancel()
				_ = cli.Close()
			}
			dcancel()

			select {
			case <-exited:
			case <-time.After(2 * time.Second):
				if cmd.Process != nil {
					taskkill([]uint32{uint32(cmd.Process.Pid)}, true)
				}
				<-exited
			}
			for deadline := time.Now().Add(3 * time.Second); chromeRunning(userDataDir) && time.Now().Before(deadline); {
				time.Sleep(100 * time.Millisecond)
			}
			_ = os.Remove(filepath.Join(userDataDir, "DevToolsActivePort"))
		})
	}
	defer stopHeadless()

	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(150 * time.Millisecond) {
		select {
		case <-exited:
			if ready() {
				return nil
			}
			return errors.New("浏览器资料初始化进程提前退出")
		default:
		}
		if _, _, err := readDevToolsEndpoint(userDataDir); err != nil {
			continue
		}
		if _, err := chromeOSCryptKey(userDataDir); err != nil {
			continue
		}
		if fileExists(loginDataPath) {
			// 给 PasswordStore 后台线程留短暂窗口完成初始化，再通过 Browser.close 触发正常刷盘退出释放锁
			time.Sleep(300 * time.Millisecond)
			stopHeadless()
			if ready() {
				return nil
			}
			break
		}
	}
	return errors.New("初始化浏览器资料超时")
}

func chromeOSCryptKey(userDataDir string) ([]byte, error) {
	raw, err := os.ReadFile(filepath.Join(userDataDir, "Local State"))
	if err != nil {
		return nil, err
	}
	var ls struct {
		OSCrypt struct {
			EncryptedKey string `json:"encrypted_key"`
		} `json:"os_crypt"`
	}
	if err := json.Unmarshal(raw, &ls); err != nil {
		return nil, err
	}
	enc, err := base64.StdEncoding.DecodeString(ls.OSCrypt.EncryptedKey)
	if err != nil || !bytes.HasPrefix(enc, []byte("DPAPI")) {
		return nil, errors.New("浏览器资料里没有可用的加密密钥")
	}
	enc = enc[len("DPAPI"):]
	in := windows.DataBlob{Size: uint32(len(enc)), Data: unsafe.SliceData(enc)}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, fmt.Errorf("解开浏览器密钥失败：%w", err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	key := append([]byte(nil), unsafe.Slice(out.Data, out.Size)...)
	if len(key) != 32 {
		return nil, errors.New("浏览器密钥长度不对")
	}
	return key, nil
}

func encryptV10(key []byte, plain string) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := append([]byte(chromeV10Prefix), nonce...)
	return gcm.Seal(out, nonce, []byte(plain), nil), nil
}

func decryptV10(key, blob []byte) (string, bool) {
	gcm, err := newGCM(key)
	if err != nil || !bytes.HasPrefix(blob, []byte(chromeV10Prefix)) {
		return "", false
	}
	blob = blob[len(chromeV10Prefix):]
	if len(blob) < gcm.NonceSize() {
		return "", false
	}
	plain, err := gcm.Open(nil, blob[:gcm.NonceSize()], blob[gcm.NonceSize():], nil)
	return string(plain), err == nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// chromeTime：Chrome 的时间戳是从 1601-01-01 起的微秒数。
func chromeTime(t time.Time) int64 {
	return t.UnixMicro() + 11644473600*1_000_000
}

func retireDirtyChrome(userDataDir string) {
	if userDataDir == "" {
		return
	}
	if !chromeRunning(userDataDir) {
		_ = os.Remove(filepath.Join(userDataDir, "DevToolsActivePort"))
		return
	}
	if _, _, err := readDevToolsEndpoint(userDataDir); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	cli, err := dialCDPFromDir(ctx, userDataDir)
	cancel()
	if err != nil {
		return
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	_ = cli.call(closeCtx, "", "Browser.close", nil, nil)
	closeCancel()
	_ = cli.Close()
	for deadline := time.Now().Add(3 * time.Second); chromeRunning(userDataDir) && time.Now().Before(deadline); {
		time.Sleep(100 * time.Millisecond)
	}
	if !chromeRunning(userDataDir) {
		_ = os.Remove(filepath.Join(userDataDir, "DevToolsActivePort"))
	}
}

func retireIdleBrowser(userDataDir string) {}
