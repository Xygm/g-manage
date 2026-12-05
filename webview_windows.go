//go:build windows

package main

// 原生、GC 安全的 Windows WebView2 COM 宿主实现。
// 直接替代 go-webview2/pkg/edge 的三处致命缺陷：
// 1. 严格实现 IUnknown::QueryInterface：仅对 IUnknown 与目标事件处理器 IID 返回 S_OK，其余一律清空 *ppvObject 并返回 E_NOINTERFACE；
// 2. 正确传递 GetPermissionKind / EventRegistrationToken 输出指针，彻底消除空指针解引用与栈指针槽位被整数覆写问题；
// 3. 将内嵌的微软签名 WebView2Loader.dll 落盘到 data/webview/ 后由 Windows 原生加载器载入，彻底绕开 go-winloader 内存映射 PE 缺少 .pdata 展开表的问题；
// 4. 所有 COM 回调对象通过 runtime.Pinner + 原子引用计数固定在堆上，所有消息循环 winMsg 堆分配并 Pin 住，防止 GC 栈缩容/迁移造成悬垂指针。

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

const (
	coinitApartmentThreaded = 0x2

	hrOK             uintptr = 0x00000000
	hrNoInterface    uintptr = 0x80004002
	hrPointer        uintptr = 0x80004003
	hrFail           uintptr = 0x80004005
	hrRPCChangedMode uintptr = 0x80010106

	coreWebView2PermissionKindClipboardRead uint32 = 6
	coreWebView2PermissionStateAllow        uint32 = 1

	coreWebView2MoveFocusProgrammatic uintptr = 0

	coreWebView2ProcessFailedBrowserExited uint32 = 0
	coreWebView2ProcessFailedRenderExited  uint32 = 1

	webviewEmbedTimeout  = 30 * time.Second
	webviewEmbedTimerID  = 0x676d
	webviewEmbedTickMS   = 1000
	webviewInitPending   = 0
	webviewInitSucceeded = 1
	webviewInitFailed    = 2
)

var (
	ole32               = windows.NewLazySystemDLL("ole32.dll")
	pCoInitializeEx     = ole32.NewProc("CoInitializeEx")
	pGetClientRect      = user32.NewProc("GetClientRect")
	pSetTimer           = user32.NewProc("SetTimer")
	pKillTimer          = user32.NewProc("KillTimer")

	// Microsoft WebView2.h 官方 COM 接口 IID 定义。
	iidIUnknown = windows.GUID{
		Data1: 0x00000000, Data2: 0x0000, Data3: 0x0000,
		Data4: [8]byte{0xc0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
	}
	iidEnvCompletedHandler = windows.GUID{
		Data1: 0x4e8a3389, Data2: 0xc9d8, Data3: 0x4bd2,
		Data4: [8]byte{0xb6, 0xb5, 0x12, 0x4f, 0xee, 0x6c, 0xc1, 0x4d},
	}
	iidControllerCompletedHandler = windows.GUID{
		Data1: 0x6c4819f3, Data2: 0xc9b7, Data3: 0x4260,
		Data4: [8]byte{0x81, 0x27, 0xc9, 0xf5, 0xbd, 0xe7, 0xf6, 0x8c},
	}
	iidWebMessageReceivedHandler = windows.GUID{
		Data1: 0x57213f19, Data2: 0x00e6, Data3: 0x49fa,
		Data4: [8]byte{0x8e, 0x07, 0x89, 0x8e, 0xa0, 0x1e, 0xcb, 0xd2},
	}
	iidPermissionRequestedHandler = windows.GUID{
		Data1: 0x15e1c6a3, Data2: 0xc72a, Data3: 0x4df3,
		Data4: [8]byte{0x91, 0xd7, 0xd0, 0x97, 0xfb, 0xec, 0x6b, 0xfd},
	}
	iidProcessFailedHandler = windows.GUID{
		Data1: 0x79e0aea4, Data2: 0x990b, Data3: 0x42d9,
		Data4: [8]byte{0xaa, 0x1d, 0x0f, 0xcc, 0x2e, 0x5b, 0xc7, 0xf1},
	}

	wvLoaderMu  sync.Mutex
	wvCreateEnv *windows.LazyProc

	comRegMu     sync.Mutex
	pinnedComObj = map[*comHandler]*runtime.Pinner{}
)

//go:uintptrescapes
func comCall(fn uintptr, args ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(fn, args...)
	return r
}

func initWebViewCOM() {
	r, _, _ := pCoInitializeEx.Call(0, coinitApartmentThreaded)
	// S_OK (0)、S_FALSE (1) 或 RPC_E_CHANGED_MODE 均为已初始化状态，仅记录其它错误。
	if int32(r) < 0 && uint32(r) != uint32(hrRPCChangedMode) {
		log.Printf("初始化 COM STA 失败：HRESULT=0x%08x", uint32(r))
	}
}

// ensureWebView2LoaderDLL 把微软官方签名的 WebView2Loader.dll 落盘到 data/webview/ 后交由 Windows 原生加载器载入，
// 避免 go-winloader 手工内存映射 PE 缺少 .pdata 异常展开表导致的潜在崩溃。
func ensureWebView2LoaderDLL(dataDir string) (*windows.LazyProc, error) {
	wvLoaderMu.Lock()
	defer wvLoaderMu.Unlock()

	if wvCreateEnv != nil {
		return wvCreateEnv, nil
	}

	dllBytes := webviewloader.WebView2Loader
	if len(dllBytes) == 0 {
		return nil, fmt.Errorf("未找到内嵌的 WebView2Loader.dll")
	}

	webviewDir := filepath.Join(dataDir, "webview")
	if err := os.MkdirAll(webviewDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建 WebView2 目录失败：%w", err)
	}
	dllPath := filepath.Join(webviewDir, "WebView2Loader.dll")

	needWrite := true
	if existing, err := os.ReadFile(dllPath); err == nil && bytes.Equal(existing, dllBytes) {
		needWrite = false
	}
	if needWrite {
		tmpPath := fmt.Sprintf("%s.%d.tmp", dllPath, os.Getpid())
		if err := os.WriteFile(tmpPath, dllBytes, 0o644); err != nil {
			return nil, fmt.Errorf("写入 WebView2Loader.dll 临时文件失败：%w", err)
		}
		if err := os.Rename(tmpPath, dllPath); err != nil {
			_ = os.Remove(tmpPath)
			// 若目标已被同版本实例锁定且大小一致，直接复用。
			fi, statErr := os.Stat(dllPath)
			if statErr != nil || fi.Size() != int64(len(dllBytes)) {
				return nil, fmt.Errorf("落盘 WebView2Loader.dll 失败：%w", err)
			}
		}
	}

	dll := windows.NewLazyDLL(dllPath)
	if err := dll.Load(); err != nil {
		return nil, fmt.Errorf("加载 WebView2Loader.dll 失败：%w", err)
	}
	proc := dll.NewProc("CreateCoreWebView2EnvironmentWithOptions")
	if err := proc.Find(); err != nil {
		return nil, fmt.Errorf("查找 CreateCoreWebView2EnvironmentWithOptions 失败：%w", err)
	}
	wvCreateEnv = proc
	return wvCreateEnv, nil
}

/* ---------- COM 接口 VTable 定义 ---------- */

type iUnknownVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
}

type iCoreWebView2EnvironmentVtbl struct {
	iUnknownVtbl
	CreateCoreWebView2Controller uintptr
}

type iCoreWebView2Environment struct {
	vtbl *iCoreWebView2EnvironmentVtbl
}

type iCoreWebView2ControllerVtbl struct {
	iUnknownVtbl
	GetIsVisible                      uintptr
	PutIsVisible                      uintptr
	GetBounds                         uintptr
	PutBounds                         uintptr
	GetZoomFactor                     uintptr
	PutZoomFactor                     uintptr
	AddZoomFactorChanged              uintptr
	RemoveZoomFactorChanged           uintptr
	SetBoundsAndZoomFactor            uintptr
	MoveFocus                         uintptr
	AddMoveFocusRequested             uintptr
	RemoveMoveFocusRequested          uintptr
	AddGotFocus                       uintptr
	RemoveGotFocus                    uintptr
	AddLostFocus                      uintptr
	RemoveLostFocus                   uintptr
	AddAcceleratorKeyPressed          uintptr
	RemoveAcceleratorKeyPressed       uintptr
	GetParentWindow                   uintptr
	PutParentWindow                   uintptr
	NotifyParentWindowPositionChanged uintptr
	Close                             uintptr
	GetCoreWebView2                   uintptr
}

type iCoreWebView2Controller struct {
	vtbl *iCoreWebView2ControllerVtbl
}

type iCoreWebView2Vtbl struct {
	iUnknownVtbl
	GetSettings                            uintptr
	GetSource                              uintptr
	Navigate                               uintptr
	NavigateToString                       uintptr
	AddNavigationStarting                  uintptr
	RemoveNavigationStarting               uintptr
	AddContentLoading                      uintptr
	RemoveContentLoading                   uintptr
	AddSourceChanged                       uintptr
	RemoveSourceChanged                    uintptr
	AddHistoryChanged                      uintptr
	RemoveHistoryChanged                   uintptr
	AddNavigationCompleted                 uintptr
	RemoveNavigationCompleted              uintptr
	AddFrameNavigationStarting             uintptr
	RemoveFrameNavigationStarting          uintptr
	AddFrameNavigationCompleted            uintptr
	RemoveFrameNavigationCompleted         uintptr
	AddScriptDialogOpening                 uintptr
	RemoveScriptDialogOpening              uintptr
	AddPermissionRequested                 uintptr
	RemovePermissionRequested              uintptr
	AddProcessFailed                       uintptr
	RemoveProcessFailed                    uintptr
	AddScriptToExecuteOnDocumentCreated    uintptr
	RemoveScriptToExecuteOnDocumentCreated uintptr
	ExecuteScript                          uintptr
	CapturePreview                         uintptr
	Reload                                 uintptr
	PostWebMessageAsJSON                   uintptr
	PostWebMessageAsString                 uintptr
	AddWebMessageReceived                  uintptr
	RemoveWebMessageReceived               uintptr
}

type iCoreWebView2 struct {
	vtbl *iCoreWebView2Vtbl
}

type iCoreWebView2SettingsVtbl struct {
	iUnknownVtbl
	GetIsScriptEnabled                uintptr
	PutIsScriptEnabled                uintptr
	GetIsWebMessageEnabled            uintptr
	PutIsWebMessageEnabled            uintptr
	GetAreDefaultScriptDialogsEnabled uintptr
	PutAreDefaultScriptDialogsEnabled uintptr
	GetIsStatusBarEnabled             uintptr
	PutIsStatusBarEnabled             uintptr
	GetAreDevToolsEnabled             uintptr
	PutAreDevToolsEnabled             uintptr
	GetAreDefaultContextMenusEnabled  uintptr
	PutAreDefaultContextMenusEnabled  uintptr
}

type iCoreWebView2Settings struct {
	vtbl *iCoreWebView2SettingsVtbl
}

type iCoreWebView2WebMessageReceivedEventArgsVtbl struct {
	iUnknownVtbl
	GetSource                uintptr
	GetWebMessageAsJSON      uintptr
	TryGetWebMessageAsString uintptr
}

type iCoreWebView2WebMessageReceivedEventArgs struct {
	vtbl *iCoreWebView2WebMessageReceivedEventArgsVtbl
}

type iCoreWebView2PermissionRequestedEventArgsVtbl struct {
	iUnknownVtbl
	GetURI             uintptr
	GetPermissionKind  uintptr
	GetIsUserInitiated uintptr
	GetState           uintptr
	PutState           uintptr
	GetDeferral        uintptr
}

type iCoreWebView2PermissionRequestedEventArgs struct {
	vtbl *iCoreWebView2PermissionRequestedEventArgsVtbl
}

type iCoreWebView2ProcessFailedEventArgsVtbl struct {
	iUnknownVtbl
	GetProcessFailedKind uintptr
}

type iCoreWebView2ProcessFailedEventArgs struct {
	vtbl *iCoreWebView2ProcessFailedEventArgsVtbl
}

/* ---------- 严格 COM 回调对象（防 QueryInterface 伪造 S_OK 与 GC 回收） ---------- */

type comHandlerVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	Invoke         uintptr
}

type comHandler struct {
	vtbl *comHandlerVtbl
	host *webViewHost
	iid  windows.GUID
	refs atomic.Int32
}

var (
	cbComQueryInterface = windows.NewCallback(comHandlerQueryInterface)
	cbComAddRef         = windows.NewCallback(comHandlerAddRef)
	cbComRelease        = windows.NewCallback(comHandlerRelease)

	envCompletedVtbl = comHandlerVtbl{
		QueryInterface: cbComQueryInterface,
		AddRef:         cbComAddRef,
		Release:        cbComRelease,
		Invoke:         windows.NewCallback(comEnvCompletedInvoke),
	}
	ctrlCompletedVtbl = comHandlerVtbl{
		QueryInterface: cbComQueryInterface,
		AddRef:         cbComAddRef,
		Release:        cbComRelease,
		Invoke:         windows.NewCallback(comCtrlCompletedInvoke),
	}
	webMsgReceivedVtbl = comHandlerVtbl{
		QueryInterface: cbComQueryInterface,
		AddRef:         cbComAddRef,
		Release:        cbComRelease,
		Invoke:         windows.NewCallback(comWebMessageInvoke),
	}
	permRequestedVtbl = comHandlerVtbl{
		QueryInterface: cbComQueryInterface,
		AddRef:         cbComAddRef,
		Release:        cbComRelease,
		Invoke:         windows.NewCallback(comPermissionInvoke),
	}
	procFailedVtbl = comHandlerVtbl{
		QueryInterface: cbComQueryInterface,
		AddRef:         cbComAddRef,
		Release:        cbComRelease,
		Invoke:         windows.NewCallback(comProcessFailedInvoke),
	}
)

func newPinnedCOMHandler(vtbl *comHandlerVtbl, host *webViewHost, iid windows.GUID) *comHandler {
	h := &comHandler{
		vtbl: vtbl,
		host: host,
		iid:  iid,
	}
	h.refs.Store(1) // Go 宿主本身持有 1 个引用，Close() 时通过 releaseGoRef 释放。

	p := new(runtime.Pinner)
	p.Pin(h)

	comRegMu.Lock()
	pinnedComObj[h] = p
	comRegMu.Unlock()
	return h
}

func (h *comHandler) releaseGoRef() {
	if h == nil {
		return
	}
	comHandlerRelease(h)
}

// comHandlerQueryInterface 严格遵守 COM IUnknown::QueryInterface 契约：
// 未知接口一律将 *ppvObject 置 0 并返回 E_NOINTERFACE，杜绝调用方解引用空指针；
// 命名返回值预设 hrFail，确保发生 panic 被 notePanic 捕获时不会误返回 hrOK (S_OK)。
func comHandlerQueryInterface(this *comHandler, riid *windows.GUID, ppvObject *uintptr) (hr uintptr) {
	hr = hrFail
	defer notePanic("WebView2 QueryInterface")
	if ppvObject == nil {
		return hrPointer
	}
	*ppvObject = 0
	if this == nil || riid == nil {
		return hrPointer
	}
	if *riid == iidIUnknown || *riid == this.iid {
		*ppvObject = uintptr(unsafe.Pointer(this))
		this.refs.Add(1)
		return hrOK
	}
	return hrNoInterface
}

func comHandlerAddRef(this *comHandler) uintptr {
	defer notePanic("WebView2 AddRef")
	if this == nil {
		return 0
	}
	return uintptr(this.refs.Add(1))
}

func comHandlerRelease(this *comHandler) uintptr {
	defer notePanic("WebView2 Release")
	if this == nil {
		return 0
	}
	n := this.refs.Add(-1)
	if n <= 0 {
		comRegMu.Lock()
		if p, ok := pinnedComObj[this]; ok {
			delete(pinnedComObj, this)
			p.Unpin()
		}
		comRegMu.Unlock()
		return 0
	}
	return uintptr(n)
}

/* ---------- webViewHost 实现 ---------- */

type webViewHost struct {
	dataDir         string
	label           string
	hwnd            uintptr
	onMessage       func(string)
	onBrowserExited func()

	env        *iCoreWebView2Environment
	controller *iCoreWebView2Controller
	webview    *iCoreWebView2

	envHandler  *comHandler
	ctrlHandler *comHandler
	msgHandler  *comHandler
	permHandler *comHandler
	failHandler *comHandler

	msgToken     int64
	permToken    int64
	failToken    int64
	hasMsgToken  bool
	hasPermToken bool
	hasFailToken bool

	initState atomic.Int32
	closed    atomic.Bool
}

func newWebViewHost(dataDir, label string, onMessage func(string), onBrowserExited func()) *webViewHost {
	h := &webViewHost{
		dataDir:         dataDir,
		label:           label,
		onMessage:       onMessage,
		onBrowserExited: onBrowserExited,
	}
	h.envHandler = newPinnedCOMHandler(&envCompletedVtbl, h, iidEnvCompletedHandler)
	h.ctrlHandler = newPinnedCOMHandler(&ctrlCompletedVtbl, h, iidControllerCompletedHandler)
	h.msgHandler = newPinnedCOMHandler(&webMsgReceivedVtbl, h, iidWebMessageReceivedHandler)
	h.permHandler = newPinnedCOMHandler(&permRequestedVtbl, h, iidPermissionRequestedHandler)
	h.failHandler = newPinnedCOMHandler(&procFailedVtbl, h, iidProcessFailedHandler)
	return h
}

func (h *webViewHost) finishInit(state int32) {
	if h.initState.CompareAndSwap(webviewInitPending, state) && h.hwnd != 0 {
		_, _, _ = pPostMessageW.Call(h.hwnd, wmNull, 0, 0)
	}
}

func (h *webViewHost) Embed(hwnd uintptr) bool {
	h.hwnd = hwnd
	createEnvProc, err := ensureWebView2LoaderDLL(h.dataDir)
	if err != nil {
		log.Printf("%s 加载 WebView2Loader 失败：%v", h.label, err)
		h.Close()
		return false
	}

	userDataDir := filepath.Join(h.dataDir, "webview")
	userDataPtr, err := windows.UTF16PtrFromString(userDataDir)
	if err != nil {
		log.Printf("%s 构造 WebView2 目录路径失败：%v", h.label, err)
		h.Close()
		return false
	}

	hr, _, _ := createEnvProc.Call(
		0,
		uintptr(unsafe.Pointer(userDataPtr)),
		0,
		uintptr(unsafe.Pointer(h.envHandler)),
	)
	runtime.KeepAlive(userDataPtr)
	if int32(hr) < 0 {
		log.Printf("%s 创建 WebView2 环境失败：HRESULT=0x%08x", h.label, uint32(hr))
		h.Close()
		return false
	}

	// 初始化等待循环：msg 堆分配并 Pin 住，避免阻塞期间同步回调触发栈迁移导致悬垂指针。
	msg := new(winMsg)
	var msgPin runtime.Pinner
	msgPin.Pin(msg)
	defer msgPin.Unpin()

	_, _, _ = pSetTimer.Call(hwnd, webviewEmbedTimerID, webviewEmbedTickMS, 0)
	defer func() {
		_, _, _ = pKillTimer.Call(hwnd, webviewEmbedTimerID)
	}()

	deadline := time.Now().Add(webviewEmbedTimeout)
	for h.initState.Load() == webviewInitPending {
		if time.Now().After(deadline) {
			log.Printf("%s 初始化 WebView2 超时（%v）", h.label, webviewEmbedTimeout)
			h.finishInit(webviewInitFailed)
			break
		}
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(msg)), 0, 0, 0)
		ret := int32(r)
		if ret <= 0 {
			if ret == 0 {
				_, _, _ = pPostQuitMessage.Call(msg.WParam)
			}
			h.finishInit(webviewInitFailed)
			break
		}
		_, _, _ = pTranslateMessage.Call(uintptr(unsafe.Pointer(msg)))
		_, _, _ = pDispatchMessageW.Call(uintptr(unsafe.Pointer(msg)))
	}
	runtime.KeepAlive(msg)

	if h.initState.Load() != webviewInitSucceeded || h.controller == nil || h.webview == nil {
		h.Close()
		return false
	}

	h.configureSettings()
	h.Init("window.external={invoke:s=>window.chrome.webview.postMessage(s)}")
	return true
}

func (h *webViewHost) configureSettings() {
	if h.webview == nil {
		return
	}
	var settings *iCoreWebView2Settings
	hr := comCall(h.webview.vtbl.GetSettings, uintptr(unsafe.Pointer(h.webview)), uintptr(unsafe.Pointer(&settings)))
	if int32(hr) < 0 || settings == nil {
		log.Printf("%s 获取 WebView2 设置失败：HRESULT=0x%08x", h.label, uint32(hr))
		return
	}
	defer func() {
		comCall(settings.vtbl.Release, uintptr(unsafe.Pointer(settings)))
	}()
	if hr = comCall(settings.vtbl.PutAreDefaultContextMenusEnabled, uintptr(unsafe.Pointer(settings)), 0); int32(hr) < 0 {
		log.Printf("%s 禁用 WebView2 默认右键菜单失败：HRESULT=0x%08x", h.label, uint32(hr))
	}
	if hr = comCall(settings.vtbl.PutAreDevToolsEnabled, uintptr(unsafe.Pointer(settings)), 0); int32(hr) < 0 {
		log.Printf("%s 禁用 WebView2 DevTools 失败：HRESULT=0x%08x", h.label, uint32(hr))
	}
}

func comEnvCompletedInvoke(this *comHandler, res uintptr, env *iCoreWebView2Environment) uintptr {
	defer notePanic("WebView2 EnvironmentCompleted")
	if this == nil || this.host == nil {
		return hrOK
	}
	h := this.host
	if h.closed.Load() {
		return hrOK
	}
	if int32(res) < 0 || env == nil {
		log.Printf("%s 创建 WebView2 环境回调失败：HRESULT=0x%08x", h.label, uint32(res))
		h.finishInit(webviewInitFailed)
		return hrOK
	}
	comCall(env.vtbl.AddRef, uintptr(unsafe.Pointer(env)))
	h.env = env

	hr := comCall(
		env.vtbl.CreateCoreWebView2Controller,
		uintptr(unsafe.Pointer(env)),
		h.hwnd,
		uintptr(unsafe.Pointer(h.ctrlHandler)),
	)
	if int32(hr) < 0 {
		log.Printf("%s 创建 WebView2 控制器调用失败：HRESULT=0x%08x", h.label, uint32(hr))
		h.finishInit(webviewInitFailed)
	}
	return hrOK
}

func comCtrlCompletedInvoke(this *comHandler, res uintptr, ctrl *iCoreWebView2Controller) uintptr {
	defer notePanic("WebView2 ControllerCompleted")
	if this == nil || this.host == nil {
		return hrOK
	}
	h := this.host
	if h.closed.Load() {
		return hrOK
	}
	if int32(res) < 0 || ctrl == nil {
		log.Printf("%s 创建 WebView2 控制器回调失败：HRESULT=0x%08x", h.label, uint32(res))
		h.finishInit(webviewInitFailed)
		return hrOK
	}
	comCall(ctrl.vtbl.AddRef, uintptr(unsafe.Pointer(ctrl)))
	h.controller = ctrl

	var wv *iCoreWebView2
	hr := comCall(ctrl.vtbl.GetCoreWebView2, uintptr(unsafe.Pointer(ctrl)), uintptr(unsafe.Pointer(&wv)))
	if int32(hr) < 0 || wv == nil {
		log.Printf("%s 获取 ICoreWebView2 失败：HRESULT=0x%08x", h.label, uint32(hr))
		h.finishInit(webviewInitFailed)
		return hrOK
	}
	// GetCoreWebView2 为 COM [out, retval] getter，返回的接口指针已持有 1 次引用计数，无需再 AddRef。
	h.webview = wv

	if hr = comCall(wv.vtbl.AddWebMessageReceived, uintptr(unsafe.Pointer(wv)), uintptr(unsafe.Pointer(h.msgHandler)), uintptr(unsafe.Pointer(&h.msgToken))); int32(hr) >= 0 {
		h.hasMsgToken = true
	} else {
		log.Printf("%s 注册 WebView2 WebMessageReceived 事件失败：HRESULT=0x%08x", h.label, uint32(hr))
	}
	if hr = comCall(wv.vtbl.AddPermissionRequested, uintptr(unsafe.Pointer(wv)), uintptr(unsafe.Pointer(h.permHandler)), uintptr(unsafe.Pointer(&h.permToken))); int32(hr) >= 0 {
		h.hasPermToken = true
	} else {
		log.Printf("%s 注册 WebView2 PermissionRequested 事件失败：HRESULT=0x%08x", h.label, uint32(hr))
	}
	if hr = comCall(wv.vtbl.AddProcessFailed, uintptr(unsafe.Pointer(wv)), uintptr(unsafe.Pointer(h.failHandler)), uintptr(unsafe.Pointer(&h.failToken))); int32(hr) >= 0 {
		h.hasFailToken = true
	} else {
		log.Printf("%s 注册 WebView2 ProcessFailed 事件失败：HRESULT=0x%08x", h.label, uint32(hr))
	}

	h.finishInit(webviewInitSucceeded)
	return hrOK
}

func comWebMessageInvoke(this *comHandler, _ *iCoreWebView2, args *iCoreWebView2WebMessageReceivedEventArgs) uintptr {
	defer notePanic("WebView2 WebMessageReceived")
	if this == nil || this.host == nil || this.host.closed.Load() || args == nil {
		return hrOK
	}
	var msgPtr *uint16
	hr := comCall(args.vtbl.TryGetWebMessageAsString, uintptr(unsafe.Pointer(args)), uintptr(unsafe.Pointer(&msgPtr)))
	if msgPtr != nil {
		defer windows.CoTaskMemFree(unsafe.Pointer(msgPtr))
	}
	if int32(hr) < 0 || msgPtr == nil {
		return hrOK
	}
	if fn := this.host.onMessage; fn != nil {
		fn(windows.UTF16PtrToString(msgPtr))
	}
	return hrOK
}

func comPermissionInvoke(this *comHandler, _ *iCoreWebView2, args *iCoreWebView2PermissionRequestedEventArgs) uintptr {
	defer notePanic("WebView2 PermissionRequested")
	if this == nil || this.host == nil || this.host.closed.Load() || args == nil {
		return hrOK
	}
	var kind uint32
	hr := comCall(args.vtbl.GetPermissionKind, uintptr(unsafe.Pointer(args)), uintptr(unsafe.Pointer(&kind)))
	if int32(hr) < 0 {
		log.Printf("%s 读取 WebView2 权限请求类型失败：HRESULT=0x%08x", this.host.label, uint32(hr))
		return hrOK
	}
	if kind == coreWebView2PermissionKindClipboardRead {
		if hr = comCall(args.vtbl.PutState, uintptr(unsafe.Pointer(args)), uintptr(coreWebView2PermissionStateAllow)); int32(hr) < 0 {
			log.Printf("%s 允许 WebView2 剪贴板权限失败：HRESULT=0x%08x", this.host.label, uint32(hr))
		}
	}
	return hrOK
}

func comProcessFailedInvoke(this *comHandler, _ *iCoreWebView2, args *iCoreWebView2ProcessFailedEventArgs) uintptr {
	defer notePanic("WebView2 ProcessFailed")
	if this == nil || this.host == nil || this.host.closed.Load() || args == nil {
		return hrOK
	}
	h := this.host
	var failedKind uint32
	if hr := comCall(args.vtbl.GetProcessFailedKind, uintptr(unsafe.Pointer(args)), uintptr(unsafe.Pointer(&failedKind))); int32(hr) < 0 {
		log.Printf("%s 读取 WebView2 崩溃类型失败：HRESULT=0x%08x", h.label, uint32(hr))
		return hrOK
	}
	log.Printf("%s WebView2 子进程异常退出（类型 %d）", h.label, failedKind)

	switch failedKind {
	case coreWebView2ProcessFailedRenderExited:
		h.Reload()
	case coreWebView2ProcessFailedBrowserExited:
		if h.onBrowserExited != nil {
			h.onBrowserExited()
		}
	}
	return hrOK
}

func (h *webViewHost) Resize() {
	if h == nil || h.closed.Load() || h.controller == nil || h.hwnd == 0 {
		return
	}
	var bounds winRect
	_, _, _ = pGetClientRect.Call(h.hwnd, uintptr(unsafe.Pointer(&bounds)))
	comCall(h.controller.vtbl.PutBounds, uintptr(unsafe.Pointer(h.controller)), uintptr(unsafe.Pointer(&bounds)))
}

func (h *webViewHost) NotifyParentWindowPositionChanged() {
	if h == nil || h.closed.Load() || h.controller == nil {
		return
	}
	comCall(h.controller.vtbl.NotifyParentWindowPositionChanged, uintptr(unsafe.Pointer(h.controller)))
}

func (h *webViewHost) Focus() {
	if h == nil || h.closed.Load() || h.controller == nil {
		return
	}
	comCall(h.controller.vtbl.MoveFocus, uintptr(unsafe.Pointer(h.controller)), coreWebView2MoveFocusProgrammatic)
}

func (h *webViewHost) Show() {
	if h == nil || h.closed.Load() || h.controller == nil {
		return
	}
	comCall(h.controller.vtbl.PutIsVisible, uintptr(unsafe.Pointer(h.controller)), 1)
}

func (h *webViewHost) Hide() {
	if h == nil || h.closed.Load() || h.controller == nil {
		return
	}
	comCall(h.controller.vtbl.PutIsVisible, uintptr(unsafe.Pointer(h.controller)), 0)
}

func (h *webViewHost) Init(script string) {
	if h == nil || h.closed.Load() || h.webview == nil {
		return
	}
	p, err := windows.UTF16PtrFromString(script)
	if err != nil {
		return
	}
	comCall(h.webview.vtbl.AddScriptToExecuteOnDocumentCreated, uintptr(unsafe.Pointer(h.webview)), uintptr(unsafe.Pointer(p)), 0)
	runtime.KeepAlive(p)
}

func (h *webViewHost) Navigate(rawURL string) {
	if h == nil || h.closed.Load() || h.webview == nil {
		return
	}
	p, err := windows.UTF16PtrFromString(rawURL)
	if err != nil {
		return
	}
	comCall(h.webview.vtbl.Navigate, uintptr(unsafe.Pointer(h.webview)), uintptr(unsafe.Pointer(p)))
	runtime.KeepAlive(p)
}

func (h *webViewHost) Eval(script string) {
	if h == nil || h.closed.Load() || h.webview == nil {
		return
	}
	p, err := windows.UTF16PtrFromString(script)
	if err != nil {
		return
	}
	comCall(h.webview.vtbl.ExecuteScript, uintptr(unsafe.Pointer(h.webview)), uintptr(unsafe.Pointer(p)), 0)
	runtime.KeepAlive(p)
}

func (h *webViewHost) Reload() {
	if h == nil || h.closed.Load() || h.webview == nil {
		return
	}
	comCall(h.webview.vtbl.Reload, uintptr(unsafe.Pointer(h.webview)))
}

func (h *webViewHost) Close() {
	if h == nil || !h.closed.CompareAndSwap(false, true) {
		return
	}
	if h.webview != nil {
		if h.hasMsgToken {
			comCall(h.webview.vtbl.RemoveWebMessageReceived, uintptr(unsafe.Pointer(h.webview)), uintptr(h.msgToken))
			h.hasMsgToken = false
		}
		if h.hasPermToken {
			comCall(h.webview.vtbl.RemovePermissionRequested, uintptr(unsafe.Pointer(h.webview)), uintptr(h.permToken))
			h.hasPermToken = false
		}
		if h.hasFailToken {
			comCall(h.webview.vtbl.RemoveProcessFailed, uintptr(unsafe.Pointer(h.webview)), uintptr(h.failToken))
			h.hasFailToken = false
		}
	}
	if h.controller != nil {
		comCall(h.controller.vtbl.Close, uintptr(unsafe.Pointer(h.controller)))
	}
	if h.webview != nil {
		comCall(h.webview.vtbl.Release, uintptr(unsafe.Pointer(h.webview)))
		h.webview = nil
	}
	if h.controller != nil {
		comCall(h.controller.vtbl.Release, uintptr(unsafe.Pointer(h.controller)))
		h.controller = nil
	}
	if h.env != nil {
		comCall(h.env.vtbl.Release, uintptr(unsafe.Pointer(h.env)))
		h.env = nil
	}

	h.envHandler.releaseGoRef()
	h.ctrlHandler.releaseGoRef()
	h.msgHandler.releaseGoRef()
	h.permHandler.releaseGoRef()
	h.failHandler.releaseGoRef()
}
