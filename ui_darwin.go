//go:build darwin

package main

// macOS 桌面界面：主控制台窗口 + 菜单栏图标 + 菜单栏小窗，用 Cocoa + WKWebView 实现（ui_darwin.m）。
// NSApplication 必须跑在主线程上；其它 goroutine 的请求都派发到主队列执行。

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework WebKit -framework QuartzCore -framework CoreGraphics
#include <stdlib.h>

void gamRun(const char *pageURL, int devtools);
void gamShowMainAsync(void);
void gamShowColabAsync(long long accountID);
void gamApplyPrefsAsync(void);
void gamShowMain(void);
void gamHideMini(void);
void gamQuit(void);
void gamDragWindow(int win);
void gamZoomWindow(int win);
void gamSetClipboard(const char *text);
void gamSetAppearance(const char *mode);
void gamShowError(const char *msg);
int gamPidHasWindow(int pid);
*/
import "C"

import (
	"log"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"unsafe"
)

// Cocoa 要求界面跑在主线程：main goroutine 在 init 时就固定在主线程上。
func init() { runtime.LockOSThread() }

// 与 ui_darwin.m 里的 kMain / kMini 对应。
const (
	macWinMain = 0
	macWinMini = 1
)

var macUI struct {
	loadPrefs func() UIPrefs
}

func runUI(pageURL, dataDir string, loadPrefs func() UIPrefs) {
	// GAM_HEADLESS=1：只跑内核不开窗口（前端开发、自动化截图用）。
	if os.Getenv("GAM_HEADLESS") == "1" {
		log.Printf("无界面模式：用浏览器打开 %s", pageURL)
		select {}
	}
	macUI.loadPrefs = loadPrefs
	devtools := 0
	if os.Getenv("GAM_DEVTOOLS") == "1" {
		devtools = 1
	}
	cURL := C.CString(pageURL)
	defer C.free(unsafe.Pointer(cURL))
	C.gamRun(cURL, C.int(devtools)) // 退出时 AppKit 直接结束进程
}

// uiShowMain 可在任意线程调用：让主线程把主控制台调到前台。
func uiShowMain() { C.gamShowMainAsync() }

// uiShowColab 可在任意线程调用：让主线程打开或置顶 Colab 多单元格独立工作台窗口。
func uiShowColab(accountID int64) bool {
	if os.Getenv("GAM_HEADLESS") == "1" {
		return false
	}
	C.gamShowColabAsync(C.longlong(accountID))
	return true
}

// uiApplyPrefs 可在任意线程调用：小窗偏好改了，让主线程重新读取并生效。
func uiApplyPrefs() { C.gamApplyPrefsAsync() }

// uiNotify 用 osascript 弹一条通知中心通知。可在任意线程调用。
func uiNotify(title, msg string) {
	esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	script := `display notification "` + esc.Replace(msg) + `" with title "` + esc.Replace(title) + `"`
	if err := exec.Command("osascript", "-e", script).Run(); err != nil {
		log.Printf("弹系统通知失败：%v（%s：%s）", err, title, msg)
	}
}

func showError(msg string) {
	if os.Getenv("GAM_HEADLESS") == "1" {
		os.Stderr.WriteString(msg + "\n")
		return
	}
	c := C.CString(msg)
	defer C.free(unsafe.Pointer(c))
	C.gamShowError(c)
}

// goGamOnMessage 处理页面通过 webkit.messageHandlers.gam.postMessage 发来的指令（主线程）。
//
//export goGamOnMessage
func goGamOnMessage(win C.int, msg *C.char) {
	m := C.GoString(msg)
	switch {
	case m == "mini:hide":
		C.gamHideMini()
	case m == "main:show":
		if win == macWinMini {
			C.gamHideMini()
		}
		C.gamShowMain()
	case m == "app:quit":
		C.gamQuit()
	case m == "window:drag":
		C.gamDragWindow(win)
	case m == "window:zoom":
		C.gamZoomWindow(win)
	case strings.HasPrefix(m, "clip:"):
		c := C.CString(strings.TrimPrefix(m, "clip:"))
		C.gamSetClipboard(c)
		C.free(unsafe.Pointer(c))
	case strings.HasPrefix(m, "theme:"):
		c := C.CString(strings.TrimPrefix(m, "theme:"))
		C.gamSetAppearance(c)
		C.free(unsafe.Pointer(c))
	}
}

// goGamLoadPrefs 供主线程读取小窗偏好。
//
//export goGamLoadPrefs
func goGamLoadPrefs(lightweight, pinned *C.int) {
	var p UIPrefs
	if macUI.loadPrefs != nil {
		p = macUI.loadPrefs()
	}
	*lightweight, *pinned = 0, 0
	if p.Lightweight {
		*lightweight = 1
	}
	if p.MiniPinned {
		*pinned = 1
	}
}

//export goGamLog
func goGamLog(msg *C.char) { log.Print(C.GoString(msg)) }

// processHasVisibleWindow 判断指定 PID 在 macOS 上是否仍拥有至少一个实际窗口（含其它桌面空间、全屏、⌘M 最小化与 ⌘H 隐藏）。
// 当用户在 Mac 上点红叉（⌘W）关光所有浏览器窗口、仅剩 Dock 驻留空壳进程时返回 false。
func processHasVisibleWindow(pid int) bool {
	if pid <= 0 {
		return false
	}
	return C.gamPidHasWindow(C.int(pid)) != 0
}
