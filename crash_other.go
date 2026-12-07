//go:build !windows

package main

import (
	"io"
	"os"
	"runtime/debug"
)

// setupCrashOutput 把 Go 运行时崩溃输出绑定到日志文件，并同时保留标准错误输出。
func setupCrashOutput(f *os.File) io.Writer {
	_ = debug.SetCrashOutput(f, debug.CrashOptions{})
	return io.MultiWriter(f, os.Stderr)
}
