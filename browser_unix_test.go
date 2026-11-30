//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMatchUserDataDirAndDirtyFlags(t *testing.T) {
	want := "--user-data-dir=/Users/demo/profiles/test@gmail.com"
	if !matchUserDataDirArg("/Applications/Google Chrome --user-data-dir=/Users/demo/profiles/test@gmail.com --no-first-run", want) {
		t.Fatal("expected exact user-data-dir arg to match")
	}
	if matchUserDataDirArg("/Applications/Google Chrome --user-data-dir=/Users/demo/profiles/test@gmail.com_other --no-first-run", want) {
		t.Fatal("expected prefix-only user-data-dir arg NOT to match")
	}
	if !hasDirtyChromeFlags("/Applications/Google Chrome --user-data-dir=/tmp/a --remote-debugging-port=0") {
		t.Fatal("expected --remote-debugging-port=0 to be flagged dirty")
	}
	if !hasDirtyChromeFlags("/Applications/Google Chrome --headless=new --user-data-dir=/tmp/a") {
		t.Fatal("expected --headless=new to be flagged dirty")
	}
	if hasDirtyChromeFlags("/Applications/Google Chrome --user-data-dir=/tmp/a --no-first-run --no-default-browser-check") {
		t.Fatal("expected clean visible Chrome command line NOT to be flagged dirty")
	}

	dir := t.TempDir()
	portFile := filepath.Join(dir, "DevToolsActivePort")
	if err := os.WriteFile(portFile, []byte("9222\n/devtools/browser/abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	retireDirtyChrome(dir)
	if _, err := os.Stat(portFile); !os.IsNotExist(err) {
		t.Fatal("expected retireDirtyChrome to remove stale DevToolsActivePort when Chrome is not running")
	}
}
