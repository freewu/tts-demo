//go:build windows

package gpu

import (
	"os/exec"
	"syscall"
)

// createNoWindow 是 CREATE_NO_WINDOW：探测子进程照常跑，但不弹控制台黑框。
const createNoWindow = 0x08000000

// hideWindow 让 python / nvidia-smi 探测不闪黑框（桌面壳是无控制台的 GUI 程序）。
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}
