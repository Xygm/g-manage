package main

import (
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// 点击按钮后在该账号的浏览器里打开的页面。
var openTargets = map[string]string{
	"browser":       "https://myaccount.google.com/",
	"mail":          "https://mail.google.com/mail/u/0/",
	"password":      "https://myaccount.google.com/signinoptions/password",
	"one":           "https://one.google.com/about/plans",
	"subscriptions": "https://myaccount.google.com/subscriptions",
	"flow":          "https://flow.google.com/",
	"colab":         "https://colab.research.google.com/",
	"benefits":      "https://me.developers.google.com/benefits",
	"family":        "https://myaccount.google.com/family/details",
	"one_settings":  "https://one.google.com/settings",
}

// allowGoogleURL 校验要在账号独立浏览器里打开的 Google 官方链接（如账号安全验证页）。
func allowGoogleURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "-") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host != "google.com" && !strings.HasSuffix(host, ".google.com") {
		return "", false
	}
	return u.String(), true
}

func findChrome(configured string) (string, error) {
	if configured != "" {
		if _, err := os.Stat(configured); err != nil {
			return "", errors.New("设置里的 Chrome 路径不存在：" + configured)
		}
		return configured, nil
	}
	var candidates []string
	switch runtime.GOOS {
	case "windows":
		for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			if base := os.Getenv(env); base != "" {
				candidates = append(candidates, filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"))
			}
		}
	case "darwin":
		candidates = append(candidates, "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome")
	default:
		for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
			if p, err := exec.LookPath(name); err == nil {
				candidates = append(candidates, p)
			}
		}
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", errors.New("没找到 Chrome，请在设置里填写 chrome.exe 的完整路径")
}

// profileDirName 把邮箱变成可用作文件夹名的字符串。
func profileDirName(email string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_', r == '@':
			return r
		}
		return '_'
	}, email)
}

// chromeQuietFeatures 关闭独立账号资料里无需运行的端侧 AI 模型后台下载与预测编译，
// 避免数十个独立 --user-data-dir 各自重复下载解压数十 MB 模型拖慢启动并拉高 CPU（不影响正常浏览、翻译与 Google 登录风控）。
const chromeQuietFeatures = "OptimizationGuideModelDownloading,OptimizationHintsFetching,OptimizationTargetPrediction,OptimizationHints"

// launchChrome 在指定资料目录里打开一个或多个 url（传入多个链接时会在同一资料窗口内同时打开多个标签页）。
// chromeProfile 非空表示用户日常 Chrome 里的某个个人资料（如 "Profile 11"）：这些资料共用一个
// 浏览器进程，此时不传代理与窗口命名参数，避免影响日常浏览器。
func launchChrome(chrome, userDataDir, chromeProfile, proxy, windowName string, urls ...string) error {
	var cleanURLs []string
	for _, u := range urls {
		if u = strings.TrimSpace(u); u != "" {
			cleanURLs = append(cleanURLs, u)
		}
	}
	if len(cleanURLs) == 0 {
		return errors.New("缺少要打开的网址")
	}
	if err := os.MkdirAll(userDataDir, 0o755); err != nil {
		return err
	}
	args := []string{"--user-data-dir=" + userDataDir}
	if chromeProfile != "" {
		args = append(args, "--profile-directory="+chromeProfile)
	} else {
		args = append(args,
			"--no-first-run",
			"--no-default-browser-check",
			"--disable-features="+chromeQuietFeatures,
		)
		if windowName != "" {
			args = append(args, "--window-name="+windowName)
		}
		if proxy != "" {
			args = append(args, "--proxy-server="+proxy)
		}
	}
	args = append(args, cleanURLs...)
	cmd := exec.Command(chrome, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait() // 回收子进程
	return nil
}
