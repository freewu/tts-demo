//go:build windows

package main

import "testing"

// TestHiddenProcAttr 守住「后端启动不弹 cmd 窗口」：
// 少了 HideWindow / CREATE_NO_WINDOW，桌面壳一起来就会闪黑框。
func TestHiddenProcAttr(t *testing.T) {
	attr := hiddenProcAttr()
	if attr == nil {
		t.Fatal("windows 上必须给出 SysProcAttr")
	}
	if !attr.HideWindow {
		t.Fatal("子进程要 HideWindow")
	}
	if attr.CreationFlags != createNoWindow {
		t.Fatalf("CreationFlags 应该是 CREATE_NO_WINDOW(0x%x)，拿到 0x%x", createNoWindow, attr.CreationFlags)
	}
	if createNoWindow != 0x08000000 {
		t.Fatalf("CREATE_NO_WINDOW 常量写错了：0x%x", createNoWindow)
	}
}
