//go:build !windows

package gpu

import "os/exec"

// hideWindow：Linux / macOS 起子进程本来就不弹窗口，用默认属性即可。
func hideWindow(cmd *exec.Cmd) {}
