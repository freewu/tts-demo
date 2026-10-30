//go:build windows

package main

// 「选择音频文件…」点了没反应那次的回归测试。
//
// 根因不是按钮、不是线程，而是过滤串本身：Win32 的 OPENFILENAMEW 要求
// 「名字\0模式\0…\0\0」，而 syscall.UTF16PtrFromString 碰到中间的 NUL 会直接
// 返回 EINVAL —— 指针拿不到，GetOpenFileNameW 从来没被调用过，界面上一片安静。

import (
	"syscall"
	"testing"
)

// TestAudioFilterKeepsNuls 过滤串必须原样带着 NUL（不能像普通字符串那样转指针）。
func TestAudioFilterKeepsNuls(t *testing.T) {
	buf := utf16Filter(audioFilter)
	nuls := 0
	for _, unit := range buf {
		if unit == 0 {
			nuls++
		}
	}
	// 四组「名字 + 模式」→ 至少 4 个分隔 NUL，再加结尾的双 NUL
	if nuls < 6 {
		t.Fatalf("过滤串里的 NUL 太少（%d 个），Win32 认不出分组：%v", nuls, buf)
	}
	if len(buf) < 2 || buf[len(buf)-1] != 0 || buf[len(buf)-2] != 0 {
		t.Fatalf("过滤串必须以双 NUL 结尾，实际结尾 %v", buf[max(0, len(buf)-4):])
	}
	if len(buf) == 0 || buf[0] == 0 {
		t.Fatal("过滤串开头不能是 NUL")
	}
}

// TestLegacyFilterConversionFails 钉住根因：含 NUL 的串不能走 UTF16PtrFromString。
//
// 这条看着像在测标准库，其实是防止有人「顺手简化」回到老写法 —— 那样对话框
// 会再次静默不弹，而且没有测试会发现。
func TestLegacyFilterConversionFails(t *testing.T) {
	if _, err := syscall.UTF16PtrFromString(audioFilter); err == nil {
		t.Fatal("syscall.UTF16PtrFromString 居然接受带 NUL 的过滤串了，picker_windows.go 的注释需要更新")
	}
}
