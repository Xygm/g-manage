package main

import (
	"net/http"
	"runtime"
)

// appInfo 告诉界面当前运行的平台和可用的功能，界面据此隐藏不支持的入口。
func (a *App) appInfo(w http.ResponseWriter, r *http.Request) {
	win := runtime.GOOS == "windows"
	mac := runtime.GOOS == "darwin"
	wslOK := win && a.probeWSL().installed
	writeJSON(w, http.StatusOK, map[string]any{
		"platform": runtime.GOOS,
		"capabilities": map[string]bool{
			"switch_clients":       win,        // 切号：改 Windows 凭据管理器、WSL 默认凭据、重启桌面端
			"ide_sandbox":          win || mac, // IDE 独立沙盒多开：Windows 与 macOS 双端支持
			"wsl_sandbox":          wslOK,      // WSL agy 独立沙盒终端多开：检测到 WSL + agy 时开启
			"chrome_password_sync": win,        // 写入 Chrome 密码库：依赖 Windows DPAPI
			"os_unlock":            win || mac,
			"tray":                 true,
		},
		"os_user": osUserName(),
	})
}
