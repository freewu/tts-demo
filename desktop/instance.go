package main

import (
	"fmt"
	"net"
	"strings"
	"time"
)

// instancePort 是「已经有一个我在跑」的本机标记端口。
//
// 用它而不是锁文件：进程被任务栏/任务管理器杀掉时端口立刻释放，不会像锁文件
// 那样留下假锁；也不像窗口标题匹配那样受语言、重命名影响。
const instancePort = 47821

// instanceGreeting 是握手前缀：端口被别的程序占着时不能拿它当自己人。
const instanceGreeting = "tts-manager"

// claimInstance 抢占唯一实例。
//
// 抢到：返回 stop（退出前调用，释放端口）和 true。
// 没抢到：通知已经在跑的那个实例把窗口叫到前面，返回 nil, false —— 调用方直接退出。
func claimInstance(onShow func()) (func(), bool) {
	return claimInstanceAt(instancePort, onShow)
}

func claimInstanceAt(port int, onShow func()) (func(), bool) {
	addr := net.JoinHostPort("127.0.0.1", fmt.Sprint(port))
	// 上一个实例刚退出时端口可能还在收尾，重试几次再认命。
	for attempt := 0; attempt < 3; attempt++ {
		ln, err := net.Listen("tcp", addr)
		if err == nil {
			go serveInstance(ln, onShow)
			return func() { _ = ln.Close() }, true
		}
		if notifyInstance(addr) {
			return nil, false
		}
		time.Sleep(150 * time.Millisecond)
	}
	// 端口被别人占着、又不是我们的程序：照常启动（单实例这次守不住，
	// 但也别因为一个端口就不让用户用）。
	return func() {}, true
}

// serveInstance 一个连接一条命令：目前只有 show。
func serveInstance(ln net.Listener, onShow func()) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return // 监听关了（正常退出）
		}
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 32)
		n, _ := conn.Read(buf)
		if strings.HasPrefix(strings.TrimSpace(string(buf[:n])), "show") && onShow != nil {
			onShow()
		}
		_, _ = conn.Write([]byte(instanceGreeting + " ok\n"))
		_ = conn.Close()
	}
}

// notifyInstance 让已经在跑的那个实例露个脸。返回 true 表示对面确实是它。
func notifyInstance(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, 700*time.Millisecond)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte("show\n")); err != nil {
		return false
	}
	buf := make([]byte, 32)
	n, _ := conn.Read(buf)
	return strings.HasPrefix(string(buf[:n]), instanceGreeting)
}
