//go:build !windows

package main

// NSGo 没有托盘 API，Linux（libayatana / DBus）与 macOS（NSStatusItem）的
// 托盘要各自实现一遍，这里先留空：窗口行为跟以前一样，点 × 就退出。
func startTray(trayActions) {}

func stopTray() {}

func watchMainWindow() {}

func hideWindow() {}
