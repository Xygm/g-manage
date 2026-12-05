//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQueryProcessImageAndCmdSelf(t *testing.T) {
	exe, cmdLine := queryProcessImageAndCmd(uint32(os.Getpid()))
	if exe == "" {
		t.Fatal("queryProcessImageAndCmd returned empty exe for current test process")
	}
	wantExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(filepath.Clean(exe), filepath.Clean(wantExe)) {
		t.Fatalf("exe = %q, want %q", exe, wantExe)
	}
	if cmdLine == "" {
		t.Fatal("queryProcessImageAndCmd returned empty cmdLine for current test process")
	}
	if !strings.Contains(strings.ToLower(cmdLine), strings.ToLower(filepath.Base(wantExe))) {
		t.Fatalf("cmdLine %q does not reference executable %q", cmdLine, filepath.Base(wantExe))
	}
}
