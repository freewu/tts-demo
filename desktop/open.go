package main

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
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
