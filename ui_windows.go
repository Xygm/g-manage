//go:build windows

package main

// 桌面界面：主控制台窗口 + 托盘图标 + 托盘小窗（无边框，点托盘在图标旁弹出，失焦自动收起，图钉固定后常驻置顶）。
// 窗口、托盘和两个 WebView2 都在同一个系统线程上，由这里的消息循环驱动。

import (
	"log"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// WebView2 要求窗口在创建它的系统线程上运行消息循环。
func init() { runtime.LockOSThread() }

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	dwmapi   = windows.NewLazySystemDLL("dwmapi.dll")
	shcore   = windows.NewLazySystemDLL("shcore.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	pRegisterClassExW              = user32.NewProc("RegisterClassExW")
	pCreateWindowExW               = user32.NewProc("CreateWindowExW")
	pDefWindowProcW                = user32.NewProc("DefWindowProcW")
	pDestroyWindow                 = user32.NewProc("DestroyWindow")
	pShowWindow                    = user32.NewProc("ShowWindow")
	pSetWindowPos                  = user32.NewProc("SetWindowPos")
	pGetMessageW                   = user32.NewProc("GetMessageW")
	pTranslateMessage              = user32.NewProc("TranslateMessage")
	pDispatchMessageW              = user32.NewProc("DispatchMessageW")
	pPostMessageW                  = user32.NewProc("PostMessageW")
	pPostQuitMessage               = user32.NewProc("PostQuitMessage")
	pLoadCursorW                   = user32.NewProc("LoadCursorW")
	pGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	pGetSystemMetricsForDpi        = user32.NewProc("GetSystemMetricsForDpi")
	pSetForegroundWindow           = user32.NewProc("SetForegroundWindow")
	pCreatePopupMenu               = user32.NewProc("CreatePopupMenu")
	pAppendMenuW                   = user32.NewProc("AppendMenuW")
	pTrackPopupMenu                = user32.NewProc("TrackPopupMenu")
	pDestroyMenu                   = user32.NewProc("DestroyMenu")
	pGetCursorPos                  = user32.NewProc("GetCursorPos")
	pMonitorFromPoint              = user32.NewProc("MonitorFromPoint")
	pGetMonitorInfoW               = user32.NewProc("GetMonitorInfoW")
	pRegisterWindowMessageW        = user32.NewProc("RegisterWindowMessageW")
	pIsWindowVisible               = user32.NewProc("IsWindowVisible")
	pIsIconic                      = user32.NewProc("IsIconic")
	pLoadImageW                    = user32.NewProc("LoadImageW")
	pMessageBoxW                   = user32.NewProc("MessageBoxW")
	pSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	pSetProcessDPIAware            = user32.NewProc("SetProcessDPIAware")
	pGetDpiForSystem               = user32.NewProc("GetDpiForSystem")
	pSetProcessDpiAwareness        = shcore.NewProc("SetProcessDpiAwareness")
	pGetDpiForMonitor              = shcore.NewProc("GetDpiForMonitor")
	pRtlMoveMemory                 = kernel32.NewProc("RtlMoveMemory")
	pShellNotifyIconW              = shell32.NewProc("Shell_NotifyIconW")
	pDwmSetWindowAttribute         = dwmapi.NewProc("DwmSetWindowAttribute")

	dpiInitOnce sync.Once
)

const (
	wsOverlappedWindow = 0x00CF0000
	wsPopup            = 0x80000000
	wsClipChildren     = 0x02000000
	wsExToolWindow     = 0x00000080
	csDropShadow       = 0x00020000

	swHide    = 0
	swShow    = 5
	swRestore = 9

	wmDestroy        = 0x0002
	wmMove           = 0x0003
	wmSize           = 0x0005
	wmActivate       = 0x0006
	wmClose          = 0x0010
	wmDpiChanged     = 0x02E0
	wmNull           = 0x0000
	wmLButtonUp      = 0x0202
	wmLButtonDbl     = 0x0203
	wmRButtonUp      = 0x0205
	wmApp            = 0x8000
	wmTray           = wmApp + 1
	wmShowMain       = wmApp + 2
	wmApplyPrefs     = wmApp + 3
	wmRecoverWebView = wmApp + 4
	wmShowColab      = wmApp + 5
	waInactive       = 0
	hwndTopmost      = ^uintptr(0)     // -1
	hwndNoTopmost    = ^uintptr(0) - 1 // -2
	swpNoSize        = 0x0001
	swpNoMove        = 0x0002
	swpNoZOrder      = 0x0004
	swpNoActivate    = 0x0010
	swpShowWindow    = 0x0040

	nimAdd      = 0
	nimModify   = 1
	nimDelete   = 2
	nifMessage  = 1
	nifIcon     = 2
	nifTip      = 4
	nifInfo     = 0x10
	niifWarning = 2

	tpmReturnCmd   = 0x0100
	tpmRightButton = 0x0002
	mfString       = 0x0000
	mfSeparator    = 0x0800

	trayMenuShowMain  = 1
	trayMenuShowMini  = 2
	trayMenuQuit      = 3
	trayMenuShowColab = 4

	smCxScreen = 0
	smCyScreen = 1
	smCxIcon   = 11
	smCxSmIcon = 49

	imageIcon = 1
	appIconID = 1 // tools/mkicon 生成 app.ico / app.syso 并以这个编号编进 exe

	monitorDefaultToNearest = 2
	idcArrow                = 32512
	mbIconError             = 0x10

	dwmwaUseImmersiveDarkMode   = 20
	dwmwaWindowCornerPreference = 33
	dwmwaCaptionColor           = 35
	dwmwcRound                  = 2
	captionColorLight           = 0x00F4F2F2 // COLORREF BGR = #F2F2F4（与页面浅色 --tray 一致）
	captionColorDark            = 0x000D0B0B // COLORREF BGR = #0B0B0D（与页面深色 --tray 一致）

	mainWidth, mainHeight   = 1320, 820
	miniWidth, miniHeight   = 400, 486
	colabWidth, colabHeight = 1120, 800
	miniGap                 = 12
	colabWindowOffset       = 32
	windowWorkMarginY       = 40
	windowCenterYBias       = 20
	defaultAppIconSize      = 32

	baseDPI                               = 96
	dpiAwarenessContextPerMonitorAwareV2  = ^uintptr(3) // (DPI_AWARENESS_CONTEXT)-4
	processPerMonitorDPIAware             = 2
	mdtEffectiveDPI                       = 0
	trayIconID                            = 1
	miniDebounceWindow                    = 400 * time.Millisecond
)

type wndClassExW struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   windows.Handle
	Icon       windows.Handle
	Cursor     windows.Handle
	Background windows.Handle
	MenuName   *uint16
	ClassName  *uint16
	IconSm     windows.Handle
}

type winMsg struct {
	Hwnd     uintptr
	Message  uint32
	WParam   uintptr
	LParam   uintptr
	Time     uint32
	Pt       winPoint
	LPrivate uint32
}

type winPoint struct{ X, Y int32 }

type winRect struct{ Left, Top, Right, Bottom int32 }

type monitorInfo struct {
	Size    uint32
	Monitor winRect
	Work    winRect
	Flags   uint32
}

type notifyIconData struct {
	Size            uint32
	Wnd             uintptr
	ID              uint32
	Flags           uint32
	CallbackMessage uint32
	Icon            uintptr
	Tip             [128]uint16
	State           uint32
	StateMask       uint32
	Info            [256]uint16
	Version         uint32
	InfoTitle       [64]uint16
	InfoFlags       uint32
	GUIDItem        windows.GUID
	BalloonIcon     uintptr
}

type winKind int

const (
	winMain  winKind = 0
	winMini  winKind = 1
	winColab winKind = 2
)

type webWindow struct {
	hwnd uintptr
	view *webViewHost
	kind winKind
}

// uiState 只在界面线程上读写；trayHwnd 供其它线程 PostMessage。
var ui struct {
	pageURL, dataDir  string
	loadPrefs         func() UIPrefs
	prefs             UIPrefs
	instance          windows.Handle
	icon, iconBig     uintptr // 程序图标：小尺寸给托盘和标题栏，大尺寸给 Alt+Tab 和任务栏
	main, mini, colab *webWindow
	windows           map[uintptr]*webWindow
	trayOK            bool
	taskbarCreated    uintptr
	miniHiddenAt      time.Time
	// creating 为 true 表示正在创建 WebView2：创建期间 Embed 会在内部跑消息循环，这时再收到托盘点击
	// 会重入、嵌套再创建一个（本机见过连点托盘后堆出 9 个空小窗、一个都没显示出来）。
	creating bool
	dark     bool // 与页面当前生效的浅色/深色一致，同步给 DWM 标题栏与边框
}

var trayHwnd atomic.Uintptr

func registerWindowClass(name string, style uint32, proc, cursor uintptr) {
	clsName, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return
	}
	wc := wndClassExW{
		Style:     style,
		WndProc:   proc,
		Instance:  ui.instance,
		ClassName: clsName,
		Icon:      windows.Handle(ui.iconBig),
		IconSm:    windows.Handle(ui.icon),
		Cursor:    windows.Handle(cursor),
	}
	wc.Size = uint32(unsafe.Sizeof(wc))
	_, _, _ = pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	runtime.KeepAlive(clsName)
	runtime.KeepAlive(&wc)
}

func createWin32Window(exStyle uintptr, className, title string, style uintptr, x, y, w, h uintptr) uintptr {
	clsPtr, err := windows.UTF16PtrFromString(className)
	if err != nil {
		return 0
	}
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return 0
	}
	hwnd, _, _ := pCreateWindowExW.Call(
		exStyle,
		uintptr(unsafe.Pointer(clsPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		style,
		x, y, w, h,
		0, 0, uintptr(ui.instance), 0,
	)
	runtime.KeepAlive(clsPtr)
	runtime.KeepAlive(titlePtr)
	return hwnd
}

func registerWindowMessage(name string) uintptr {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0
	}
	r, _, _ := pRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(p)))
	runtime.KeepAlive(p)
	return r
}

func appendMenuString(menu, id uintptr, text string) {
	p, err := windows.UTF16PtrFromString(text)
	if err != nil {
		return
	}
	_, _, _ = pAppendMenuW.Call(menu, mfString, id, uintptr(unsafe.Pointer(p)))
	runtime.KeepAlive(p)
}

func enableHighDPIAwareness() {
	dpiInitOnce.Do(func() {
		if pSetProcessDpiAwarenessContext.Find() == nil {
			if r, _, _ := pSetProcessDpiAwarenessContext.Call(dpiAwarenessContextPerMonitorAwareV2); r != 0 {
				return
			}
		}
		if pSetProcessDpiAwareness.Find() == nil {
			if hr, _, _ := pSetProcessDpiAwareness.Call(processPerMonitorDPIAware); hr == 0 {
				return
			}
		}
		if pSetProcessDPIAware.Find() == nil {
			_, _, _ = pSetProcessDPIAware.Call()
		}
	})
}

func systemDPI() int {
	if pGetDpiForSystem.Find() == nil {
		if dpi, _, _ := pGetDpiForSystem.Call(); dpi >= baseDPI {
			return int(dpi)
		}
	}
	return baseDPI
}

func dpiForMonitor(mon uintptr) int {
	if mon != 0 && pGetDpiForMonitor.Find() == nil {
		var dpiX, dpiY uint32
		if hr, _, _ := pGetDpiForMonitor.Call(
			mon, mdtEffectiveDPI, uintptr(unsafe.Pointer(&dpiX)), uintptr(unsafe.Pointer(&dpiY)),
		); hr == 0 && dpiX >= baseDPI {
			return int(dpiX)
		}
	}
	return systemDPI()
}

func scaleDPI(px, dpi int) int {
	if dpi <= 0 {
		dpi = baseDPI
	}
	return (px*dpi + baseDPI/2) / baseDPI
}

func applySuggestedDPIRect(hwnd, lp uintptr) {
	if lp == 0 {
		return
	}
	var suggested winRect
	_, _, _ = pRtlMoveMemory.Call(uintptr(unsafe.Pointer(&suggested)), lp, unsafe.Sizeof(suggested))
	_, _, _ = pSetWindowPos.Call(
		hwnd, 0,
		uintptr(suggested.Left), uintptr(suggested.Top),
		uintptr(suggested.Right-suggested.Left), uintptr(suggested.Bottom-suggested.Top),
		swpNoZOrder|swpNoActivate,
	)
}

func activeMonitorWorkAndDPI() (winRect, int) {
	var pt winPoint
	_, _, _ = pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	mon, _, _ := pMonitorFromPoint.Call(uintptr(uint32(pt.X))|uintptr(uint32(pt.Y))<<32, monitorDefaultToNearest)
	if mon != 0 {
		mi := monitorInfo{Size: uint32(unsafe.Sizeof(monitorInfo{}))}
		if r, _, _ := pGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi))); r != 0 {
			return mi.Work, dpiForMonitor(mon)
		}
	}
	swRaw, _, _ := pGetSystemMetrics.Call(smCxScreen)
	shRaw, _, _ := pGetSystemMetrics.Call(smCyScreen)
	return winRect{Right: int32(swRaw), Bottom: int32(shRaw)}, systemDPI()
}

func runUI(pageURL, dataDir string, loadPrefs func() UIPrefs) {
	enableHighDPIAwareness()
	initWebViewCOM()

	ui.pageURL, ui.dataDir, ui.loadPrefs = pageURL, dataDir, loadPrefs
	ui.prefs = loadPrefs()
	ui.windows = map[uintptr]*webWindow{}
	_ = windows.GetModuleHandleEx(0, nil, &ui.instance)
	ui.icon, ui.iconBig = loadAppIcon(smCxSmIcon), loadAppIcon(smCxIcon)

	proc := windows.NewCallback(wndProc)
	cursor, _, _ := pLoadCursorW.Call(0, idcArrow)
	for _, c := range []struct {
		name  string
		style uint32
	}{{"gamMain", 0}, {"gamMini", csDropShadow}, {"gamTray", 0}} {
		registerWindowClass(c.name, c.style, proc, cursor)
	}

	// 托盘图标挂在一个不显示的顶层窗口上（纯消息窗口收不到资源管理器重启的广播）。
	tray := createWin32Window(0, "gamTray", "谷歌账号管理", 0, 0, 0, 0, 0)
	trayHwnd.Store(tray)
	ui.taskbarCreated = registerWindowMessage("TaskbarCreated")
	ui.trayOK = addTrayIcon()

	if !showMain() {
		fatal("无法创建窗口：本机缺少 Microsoft Edge WebView2 运行时。\n" +
			"请到 https://developer.microsoft.com/microsoft-edge/webview2/ 下载安装「常青版」后重试。")
	}

	// msg 必须堆分配并 Pin 住：GetMessageW 阻塞期间若通过 wndProc / WebView2 COM 回调触发
	// Go 协程栈缩容或迁移，栈上的 winMsg 地址会失效并引发 0xC0000005。
	msg := new(winMsg)
	var msgPin runtime.Pinner
	msgPin.Pin(msg)
	defer msgPin.Unpin()

	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(msg)), 0, 0, 0)
		ret := int32(r)
		if ret <= 0 {
			log.Printf("界面消息循环结束（返回 %d），程序退出", ret)
			break
		}
		_, _, _ = pTranslateMessage.Call(uintptr(unsafe.Pointer(msg)))
		_, _, _ = pDispatchMessageW.Call(uintptr(unsafe.Pointer(msg)))
	}
	runtime.KeepAlive(msg)

	shutdownWindows()
	removeTrayIcon()
}

func shutdownWindows() {
	if ui.colab != nil {
		destroyWebWindow(ui.colab)
		ui.colab = nil
	}
	if ui.mini != nil {
		destroyWebWindow(ui.mini)
		ui.mini = nil
	}
	if ui.main != nil {
		destroyWebWindow(ui.main)
		ui.main = nil
	}
}

func destroyWebWindow(w *webWindow) {
	if w == nil {
		return
	}
	if w.view != nil {
		w.view.Close()
		w.view = nil
	}
	if w.hwnd != 0 {
		delete(ui.windows, w.hwnd)
		_, _, _ = pDestroyWindow.Call(w.hwnd)
		w.hwnd = 0
	}
}

func recoverWebWindow(kind winKind) {
	switch kind {
	case winMini:
		if ui.mini == nil {
			return
		}
		wasVisible := isVisible(ui.mini.hwnd)
		destroyWebWindow(ui.mini)
		ui.mini = nil
		if wasVisible {
			log.Printf("小窗 WebView2 已自动重建")
			showMini()
		}
	case winColab:
		if ui.colab == nil {
			return
		}
		wasVisible := isVisible(ui.colab.hwnd)
		destroyWebWindow(ui.colab)
		ui.colab = nil
		if wasVisible {
			log.Printf("Colab 工作台 WebView2 已自动重建")
			showColab(0)
		}
	default:
		if ui.main == nil {
			return
		}
		wasVisible := isVisible(ui.main.hwnd)
		destroyWebWindow(ui.main)
		ui.main = nil
		if wasVisible {
			log.Printf("主控制台 WebView2 已自动重建")
			_ = showMain()
		}
	}
}

func wndProc(hwnd, msg, wp, lp uintptr) uintptr {
	defer notePanic("窗口过程")
	w := ui.windows[hwnd]
	switch {
	case msg == wmSize && w != nil && w.view != nil:
		w.view.Resize()
	case msg == wmMove && w != nil && w.view != nil:
		w.view.NotifyParentWindowPositionChanged()
	case msg == wmDpiChanged && w != nil:
		applySuggestedDPIRect(hwnd, lp)
		return 0
	case msg == wmActivate && w != nil:
		if wp&0xffff == waInactive {
			if w.kind == winMini && !ui.prefs.MiniPinned {
				hideMini()
			}
		} else if w.view != nil {
			w.view.Focus()
		}
	case msg == wmClose && w != nil:
		switch w.kind {
		case winMini:
			hideMini()
		case winColab:
			closeColab()
		default:
			closeMain()
		}
		return 0
	case msg == wmDestroy && w != nil:
		delete(ui.windows, hwnd)
		return 0
	case msg == wmTray:
		switch lp & 0xffff {
		case wmLButtonUp:
			toggleMini()
		case wmLButtonDbl:
			showMain()
		case wmRButtonUp:
			showTrayMenu(hwnd)
		}
		return 0
	case msg == wmShowMain:
		showMain()
		return 0
	case msg == wmShowColab:
		showColab(int64(wp))
		return 0
	case msg == wmApplyPrefs:
		ui.prefs = ui.loadPrefs()
		if ui.mini != nil && isVisible(ui.mini.hwnd) {
			setTopmost(ui.mini.hwnd, ui.prefs.MiniPinned)
		}
		return 0
	case msg == wmRecoverWebView:
		recoverWebWindow(winKind(wp))
		return 0
	case msg == ui.taskbarCreated && msg != 0:
		ui.trayOK = addTrayIcon()
		return 0
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, msg, wp, lp)
	return r
}

// createWebWindow 创建窗口并记录耗时：创建卡住时日志里能看到只有开始没有结束。
func createWebWindow(kind winKind, accountID int64) *webWindow {
	name := "主控制台"
	switch kind {
	case winMini:
		name = "小窗"
	case winColab:
		name = "Colab 工作台"
	}
	start := time.Now()
	log.Printf("开始创建%s", name)
	w := newWebWindow(kind, name, accountID)
	if w == nil {
		log.Printf("创建%s失败", name)
	} else {
		log.Printf("%s创建完成，用时 %v", name, time.Since(start).Round(time.Millisecond))
	}
	return w
}

func createTopLevelHWND(kind winKind) uintptr {
	work, dpi := activeMonitorWorkAndDPI()
	if kind == winMini {
		w := scaleDPI(miniWidth, dpi)
		h := scaleDPI(miniHeight, dpi)
		hwnd := createWin32Window(wsExToolWindow, "gamMini", "谷歌账号管理", wsPopup|wsClipChildren, 0, 0, uintptr(w), uintptr(h))
		if hwnd != 0 {
			corner := uint32(dwmwcRound)
			_, _, _ = pDwmSetWindowAttribute.Call(hwnd, dwmwaWindowCornerPreference, uintptr(unsafe.Pointer(&corner)), 4)
		}
		return hwnd
	}
	workW := int(work.Right - work.Left)
	workH := int(work.Bottom - work.Top)
	wantW, wantH, title, offset := mainWidth, mainHeight, "谷歌账号管理", 0
	if kind == winColab {
		wantW, wantH, title, offset = colabWidth, colabHeight, "Colab A100 工作台 — 谷歌账号管理", colabWindowOffset
	}
	w := min(scaleDPI(wantW, dpi), workW)
	h := min(scaleDPI(wantH, dpi), max(1, workH-scaleDPI(windowWorkMarginY, dpi)))
	off := scaleDPI(offset, dpi)
	yBias := scaleDPI(windowCenterYBias, dpi)
	x := int(work.Left) + max(0, min(workW-w, (workW-w)/2+off))
	y := int(work.Top) + max(0, min(workH-h, (workH-h)/2-yBias+off))
	return createWin32Window(0, "gamMain", title, wsOverlappedWindow|wsClipChildren, uintptr(x), uintptr(y), uintptr(w), uintptr(h))
}

func newWebWindow(kind winKind, label string, accountID int64) *webWindow {
	hwnd := createTopLevelHWND(kind)
	if hwnd == 0 {
		return nil
	}
	applyWindowTheme(hwnd, kind == winMini, ui.dark)
	ww := &webWindow{hwnd: hwnd, kind: kind}
	ui.windows[hwnd] = ww
	if kind != winMini {
		_, _, _ = pShowWindow.Call(hwnd, swShow)
	}

	view := newWebViewHost(
		ui.dataDir,
		label,
		func(m string) { onWebMessage(ww, m) },
		func() { postRecoverWebView(kind) },
	)
	if !view.Embed(hwnd) {
		delete(ui.windows, hwnd)
		_, _, _ = pDestroyWindow.Call(hwnd)
		return nil
	}
	ww.view = view
	view.Resize()
	view.Init("window.gamShell='win'")
	page := ui.pageURL + "?shell=win"
	switch kind {
	case winMini:
		page = ui.pageURL + "mini.html?shell=win"
	case winColab:
		page = ui.pageURL + "?shell=win&view=colab"
		if accountID > 0 {
			page += "&account=" + strconv.FormatInt(accountID, 10)
		}
	}
	view.Navigate(page)
	return ww
}

func postRecoverWebView(kind winKind) {
	h := trayHwnd.Load()
	if h == 0 {
		return
	}
	_, _, _ = pPostMessageW.Call(h, wmRecoverWebView, uintptr(kind), 0)
}

// applyWindowTheme 把页面当前浅色/深色同步给 Windows 10/11 标题栏与边框（旧版系统自动忽略不支持的属性）。
func applyWindowTheme(hwnd uintptr, mini, dark bool) {
	if hwnd == 0 {
		return
	}
	var useDark uint32
	caption := uint32(captionColorLight)
	if dark {
		useDark = 1
		caption = captionColorDark
	}
	_, _, _ = pDwmSetWindowAttribute.Call(hwnd, dwmwaUseImmersiveDarkMode, uintptr(unsafe.Pointer(&useDark)), 4)
	if !mini {
		_, _, _ = pDwmSetWindowAttribute.Call(hwnd, dwmwaCaptionColor, uintptr(unsafe.Pointer(&caption)), 4)
	}
}

// onWebMessage 处理页面通过 chrome.webview.postMessage 发来的指令。
func onWebMessage(w *webWindow, m string) {
	switch {
	case m == "mini:hide":
		hideMini()
	case m == "main:show":
		if w.kind == winMini {
			hideMini()
		}
		showMain()
	case m == "app:quit":
		_, _, _ = pPostQuitMessage.Call(0)
	case strings.HasPrefix(m, "dwm:"):
		ui.dark = strings.TrimPrefix(m, "dwm:") == "dark"
		if ui.main != nil {
			applyWindowTheme(ui.main.hwnd, false, ui.dark)
		}
		if ui.mini != nil {
			applyWindowTheme(ui.mini.hwnd, true, ui.dark)
		}
		if ui.colab != nil {
			applyWindowTheme(ui.colab.hwnd, false, ui.dark)
		}
	default:
		// window:drag / window:zoom / clip: / theme: 仅 macOS 外壳用到，忽略
	}
}

func isVisible(hwnd uintptr) bool {
	r, _, _ := pIsWindowVisible.Call(hwnd)
	return r != 0
}

func setTopmost(hwnd uintptr, on bool) {
	after := hwndNoTopmost
	if on {
		after = hwndTopmost
	}
	_, _, _ = pSetWindowPos.Call(hwnd, after, 0, 0, 0, 0, swpNoMove|swpNoSize)
}

func showMain() bool {
	if ui.main == nil {
		if ui.creating {
			return true
		}
		ui.creating = true
		ui.main = createWebWindow(winMain, 0)
		ui.creating = false
		if ui.main == nil {
			return false
		}
	} else {
		iconic, _, _ := pIsIconic.Call(ui.main.hwnd)
		if iconic != 0 {
			_, _, _ = pShowWindow.Call(ui.main.hwnd, swRestore)
		} else {
			_, _, _ = pShowWindow.Call(ui.main.hwnd, swShow)
		}
		ui.main.view.Show()
	}
	_, _, _ = pSetForegroundWindow.Call(ui.main.hwnd)
	return true
}

func showColab(accountID int64) {
	if ui.colab == nil {
		if ui.creating {
			return
		}
		ui.creating = true
		ui.colab = createWebWindow(winColab, accountID)
		ui.creating = false
		if ui.colab == nil {
			return
		}
	} else {
		iconic, _, _ := pIsIconic.Call(ui.colab.hwnd)
		if iconic != 0 {
			_, _, _ = pShowWindow.Call(ui.colab.hwnd, swRestore)
		} else {
			_, _, _ = pShowWindow.Call(ui.colab.hwnd, swShow)
		}
		ui.colab.view.Show()
		if accountID > 0 {
			ui.colab.view.Eval("window.gamColabSelect && window.gamColabSelect(" + strconv.FormatInt(accountID, 10) + ")")
		}
	}
	_, _, _ = pSetForegroundWindow.Call(ui.colab.hwnd)
}

func closeColab() {
	c := ui.colab
	if c == nil {
		return
	}
	if !ui.prefs.Lightweight {
		c.view.Hide()
		_, _, _ = pShowWindow.Call(c.hwnd, swHide)
		return
	}
	ui.colab = nil
	destroyWebWindow(c)
}

// closeMain：有托盘时关窗只是收到托盘；轻量模式下连 WebView2 一起销毁释放内存，下次打开重新创建。
func closeMain() {
	m := ui.main
	if m == nil {
		return
	}
	if !ui.trayOK {
		_, _, _ = pPostQuitMessage.Call(0)
		return
	}
	if !ui.prefs.Lightweight {
		m.view.Hide()
		_, _, _ = pShowWindow.Call(m.hwnd, swHide)
		return
	}
	ui.main = nil
	destroyWebWindow(m)
}

func toggleMini() {
	if ui.mini != nil && isVisible(ui.mini.hwnd) {
		hideMini()
		return
	}
	// 点托盘图标时小窗先失焦收起，紧接着的这次点击不应再把它打开。
	if time.Since(ui.miniHiddenAt) < miniDebounceWindow {
		return
	}
	showMini()
}

func showMini() {
	x, y, w, h := miniPosition() // 按点击时的鼠标位置与目标屏 DPI 算，创建 WebView2 要一两秒，期间鼠标可能已经移开
	if ui.mini == nil {
		if ui.creating {
			return
		}
		ui.creating = true
		ui.mini = createWebWindow(winMini, 0)
		ui.creating = false
		if ui.mini == nil {
			return
		}
	}
	after := hwndNoTopmost
	if ui.prefs.MiniPinned {
		after = hwndTopmost
	}
	_, _, _ = pSetWindowPos.Call(ui.mini.hwnd, after, uintptr(x), uintptr(y), uintptr(w), uintptr(h), swpShowWindow)
	ui.mini.view.Show()
	_, _, _ = pSetForegroundWindow.Call(ui.mini.hwnd)
	ui.mini.view.Eval("window.gamMini && gamMini.onShow()")
}

func hideMini() {
	if ui.mini == nil || !isVisible(ui.mini.hwnd) {
		return
	}
	_, _, _ = pShowWindow.Call(ui.mini.hwnd, swHide)
	ui.mini.view.Hide()
	ui.miniHiddenAt = time.Now()
	ui.mini.view.Eval("window.gamMini && gamMini.onHide()")
}

// miniPosition 让小窗在鼠标（刚点过的托盘图标）旁弹出：任务栏在下方时往上弹，按目标屏 DPI 缩放并保证不超出屏幕工作区。
// 不用 Shell_NotifyIconGetRect：本机实测它给的位置和图标实际位置对不上（小窗弹到了另一块屏幕上）。
func miniPosition() (int32, int32, int32, int32) {
	var pt winPoint
	_, _, _ = pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	mi := monitorInfo{}
	mi.Size = uint32(unsafe.Sizeof(mi))
	mon, _, _ := pMonitorFromPoint.Call(uintptr(uint32(pt.X))|uintptr(uint32(pt.Y))<<32, monitorDefaultToNearest)
	_, _, _ = pGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi)))
	work := mi.Work
	dpi := dpiForMonitor(mon)
	w := int32(scaleDPI(miniWidth, dpi))
	h := int32(scaleDPI(miniHeight, dpi))
	gap := int32(scaleDPI(miniGap, dpi))
	x := pt.X - w/2
	y := pt.Y + gap
	if pt.Y > (mi.Monitor.Top+mi.Monitor.Bottom)/2 {
		y = pt.Y - h - gap
	}
	x = max(work.Left+gap, min(x, work.Right-w-gap))
	y = max(work.Top+gap, min(y, work.Bottom-h-gap))
	return x, y, w, h
}

func showTrayMenu(hwnd uintptr) {
	menu, _, _ := pCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer func() {
		_, _, _ = pDestroyMenu.Call(menu)
	}()
	appendMenuString(menu, trayMenuShowMain, "打开主控制台")
	appendMenuString(menu, trayMenuShowColab, "Colab A100 工作台")
	appendMenuString(menu, trayMenuShowMini, "额度小窗")
	_, _, _ = pAppendMenuW.Call(menu, mfSeparator, 0, 0)
	appendMenuString(menu, trayMenuQuit, "退出")
	var pt winPoint
	_, _, _ = pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = pSetForegroundWindow.Call(hwnd) // 否则点菜单外不会收起
	cmd, _, _ := pTrackPopupMenu.Call(menu, tpmReturnCmd|tpmRightButton, uintptr(pt.X), uintptr(pt.Y), 0, hwnd, 0)
	_, _, _ = pPostMessageW.Call(hwnd, wmNull, 0, 0)
	switch cmd {
	case trayMenuShowMain:
		showMain()
	case trayMenuShowColab:
		showColab(0)
	case trayMenuShowMini:
		showMini()
	case trayMenuQuit:
		_, _, _ = pPostQuitMessage.Call(0)
	}
}

func trayData() notifyIconData {
	d := notifyIconData{Wnd: trayHwnd.Load(), ID: trayIconID, Flags: nifMessage | nifIcon | nifTip, CallbackMessage: wmTray, Icon: ui.icon}
	d.Size = uint32(unsafe.Sizeof(d))
	tip, _ := windows.UTF16FromString("谷歌账号管理")
	copy(d.Tip[:len(d.Tip)-1], tip)
	return d
}

// uiNotify 在托盘图标上弹一条系统通知（Windows 10/11 显示为右下角的通知横幅）。可在任意线程调用。
func uiNotify(title, msg string) {
	if trayHwnd.Load() == 0 {
		log.Printf("%s：%s", title, msg)
		return
	}
	d := trayData()
	d.Flags = nifInfo
	d.InfoFlags = niifWarning
	t, _ := windows.UTF16FromString(title)
	m, _ := windows.UTF16FromString(msg)
	copy(d.InfoTitle[:len(d.InfoTitle)-1], t)
	copy(d.Info[:len(d.Info)-1], m)
	if r, _, _ := pShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&d))); r == 0 {
		log.Printf("弹系统通知失败：%s：%s", title, msg)
	}
}

func addTrayIcon() bool {
	d := trayData()
	if r, _, _ := pShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&d))); r == 0 {
		log.Print("添加托盘图标失败")
		return false
	}
	return true
}

func removeTrayIcon() {
	d := trayData()
	_, _, _ = pShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&d)))
}

// loadAppIcon 在 Per-Monitor DPI v2 下按系统当前物理 DPI 精确取出托盘与标题栏图标尺寸。
// 没编进资源时返回 0（用系统默认图标）。
func loadAppIcon(metric uintptr) uintptr {
	dpi := systemDPI()
	var size uintptr
	if pGetSystemMetricsForDpi.Find() == nil {
		size, _, _ = pGetSystemMetricsForDpi.Call(metric, uintptr(dpi))
	}
	if size == 0 {
		size, _, _ = pGetSystemMetrics.Call(metric)
	}
	if size == 0 {
		size = defaultAppIconSize
	}
	r, _, _ := pLoadImageW.Call(uintptr(ui.instance), appIconID, imageIcon, size, size, 0)
	return r
}

// uiShowMain 可在任意线程调用：让界面线程把主控制台调到前台。
func uiShowMain() {
	if h := trayHwnd.Load(); h != 0 {
		_, _, _ = pPostMessageW.Call(h, wmShowMain, 0, 0)
	}
}

// uiShowColab 可在任意线程调用：让界面线程弹出或置顶 Colab 多单元格独立工作台窗口。
func uiShowColab(accountID int64) bool {
	if h := trayHwnd.Load(); h != 0 {
		_, _, _ = pPostMessageW.Call(h, wmShowColab, uintptr(accountID), 0)
		return true
	}
	return false
}

// uiApplyPrefs 可在任意线程调用：小窗偏好改了，让界面线程重新读取并生效。
func uiApplyPrefs() {
	if h := trayHwnd.Load(); h != 0 {
		_, _, _ = pPostMessageW.Call(h, wmApplyPrefs, 0, 0)
	}
}

func showError(msg string) {
	enableHighDPIAwareness()
	msgPtr, _ := windows.UTF16PtrFromString(msg)
	titlePtr, _ := windows.UTF16PtrFromString("谷歌账号管理")
	_, _, _ = pMessageBoxW.Call(0, uintptr(unsafe.Pointer(msgPtr)), uintptr(unsafe.Pointer(titlePtr)), mbIconError)
	runtime.KeepAlive(msgPtr)
	runtime.KeepAlive(titlePtr)
}

func processHasVisibleWindow(pid int) bool { return pid > 0 }
