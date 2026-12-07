//go:build windows

package main

import (
	"io"
	"os"
	"runtime/debug"

	"golang.org/x/sys/windows"
)

// setupCrashOutput 把 Go 运行时崩溃输出绑定到日志文件，并在无控制台的 GUI 模式下重定向 STD_ERROR_HANDLE，
// 避免未捕获 panic / runtime.throw / 底层异常堆栈写入空句柄后静默丢失。
func setupCrashOutput(f *os.File) io.Writer {
	_ = debug.SetCrashOutput(f, debug.CrashOptions{})

	h, err := windows.GetStdHandle(windows.STD_ERROR_HANDLE)
	if err != nil || h == 0 || h == windows.InvalidHandle {
		_ = windows.SetStdHandle(windows.STD_ERROR_HANDLE, windows.Handle(f.Fd()))
		return f
	}
	return io.MultiWriter(f, os.Stderr)
}
