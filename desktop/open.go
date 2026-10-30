package main

import (
	"errors"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// openPath 在系统文件管理器里打开一个目录（「生成记录」「设置」页用）。
func openPath(dir string) error {
	if dir == "" {
		return errors.New("还没有目录可打开")
	}
	if _, err := os.Stat(dir); err != nil {
		return errors.New("目录不存在：" + dir)
	}
	switch runtime.GOOS {
	case "windows":
		// explorer 对目录参数不认引号，直接传原始路径
		return exec.Command("explorer", dir).Start()
	case "darwin":
		return exec.Command("open", dir).Start()
	default:
		return exec.Command("xdg-open", dir).Start()
	}
}

// openURL 用系统默认浏览器打开一个网址（模型卡上的「官网」）。
//
// 只认 http/https：清单是可以被用户随手改的文本文件，别让它变成
// 「点一下就执行任意命令」的口子（`file://` / `javascript:` 一律拒掉）。
func openURL(raw string) error {
	target := strings.TrimSpace(raw)
	if target == "" {
		return errors.New("这个模型没有官网地址")
	}
	parsed, err := url.Parse(target)
	if err != nil {
		return errors.New("网址看不懂：" + target)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("只支持 http/https 网址：" + target)
	}
	if parsed.Host == "" {
		return errors.New("网址缺少域名：" + target)
	}
	switch runtime.GOOS {
	case "windows":
		// 走 URL 协议处理器：rundll32 不解析参数里的 & 和引号
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", parsed.String()).Start()
	case "darwin":
		return exec.Command("open", parsed.String()).Start()
	default:
		return exec.Command("xdg-open", parsed.String()).Start()
	}
}
