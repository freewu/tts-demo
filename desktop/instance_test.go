package main

import (
	"net"
	"strconv"
	"testing"
	"time"
)

// freePort 找一个当下没人用的端口。
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("找不到空闲端口：%v", err)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	n, _ := strconv.Atoi(port)
	return n
}

// TestSingleInstance 第一个实例占住端口，第二个实例认输并请它露脸。
func TestSingleInstance(t *testing.T) {
	port := freePort(t)
	shown := make(chan struct{}, 1)

	release, first := claimInstanceAt(port, func() { shown <- struct{}{} })
	if !first {
		t.Fatal("第一个实例应该抢到")
	}
	defer release()

	otherRelease, otherFirst := claimInstanceAt(port, func() {})
	if otherFirst {
		if otherRelease != nil {
			otherRelease()
		}
		t.Fatal("第二个实例不该抢到")
	}

	select {
	case <-shown:
	case <-time.After(3 * time.Second):
		t.Fatal("第二个实例没通知第一个实例显示窗口")
	}
}

// TestInstanceReleased 实例释放端口后，下一次启动又能抢到。
func TestInstanceReleased(t *testing.T) {
	port := freePort(t)
	release, first := claimInstanceAt(port, nil)
	if !first {
		t.Fatal("第一次应该抢到")
	}
	release()
	time.Sleep(50 * time.Millisecond)

	second, ok := claimInstanceAt(port, nil)
	if !ok {
		t.Fatal("上一个实例退出后应该能抢到")
	}
	second()
}

// TestInstanceForeignPort 端口被别的程序占着时照常启动，别把用户挡在门外。
func TestInstanceForeignPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("起测试监听失败：%v", err)
	}
	defer ln.Close()
	// 假装是别的程序：连上来也不打招呼（握手认不出来）
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	n, _ := strconv.Atoi(port)

	release, ok := claimInstanceAt(n, nil)
	if !ok {
		t.Fatal("认不出来的端口不该当成自己人")
	}
	release()
}

// TestShellWithoutScopeIsSafe 界面还没起来时收到「显示/隐藏」请求不能崩。
func TestShellWithoutScopeIsSafe(t *testing.T) {
	s := &shell{}
	s.Show()
	s.Hide()
}
