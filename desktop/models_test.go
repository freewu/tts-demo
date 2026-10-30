package main

import (
	"testing"
	"time"
)

// TestModelFilters 模型清单要能按维度筛，而且胶囊上直接带数量。
//
// 假后端固定四条：stub（权重就绪、没启用）、edge-tts（启用中）、
// breeze-tts-2（下载中）、your-tts（可克隆）。
func TestModelFilters(t *testing.T) {
	app := startApp(t)
	app.WaitFor("text:Stub 引擎", 5*time.Second)

	// 胶囊上的数量就是「模型列表到底有多少个」的答案
	app.Find("text:全部 4")
	app.Find("text:已启用 1")
	app.Find("text:权重就绪 3")
	app.Find("text:还没下完 1")
	app.Find("text:本机不可用 0")
	app.Find("text:可克隆 1")
	app.Find("text:共 4 个模型")

	app.Press("id:filter-active")
	app.Settle()
	app.Find("text:Edge TTS")
	if app.Query("text:BreezeTTS 2") != nil {
		t.Fatal("筛「已启用」以后不该还看得到没启用的模型")
	}
	app.Find("text:已启用 · 显示 1 / 共 4 个模型")

	// 筛到空的时候要说「这个筛选下没有」，别让人以为模型丢了
	app.Press("id:filter-blocked")
	app.Settle()
	app.Find("text:没有「本机不可用」的模型")
	if app.Query("text:Edge TTS") != nil {
		t.Fatal("筛「本机不可用」时不该还有模型卡")
	}

	app.Press("id:filter-all")
	app.Settle()
	app.Find("text:BreezeTTS 2")
	app.Find("text:共 4 个模型")
}

// TestModelHomepageEntry 每张模型卡都有「官网」入口，地址跟着模型走。
func TestModelHomepageEntry(t *testing.T) {
	app := startApp(t)
	app.WaitFor("text:Stub 引擎", 5*time.Second)

	for _, id := range []string{"stub", "edge-tts", "breeze-tts-2", "your-tts"} {
		app.Find("id:homepage-" + id)
	}

	// 详情里把地址也写出来：点之前先知道要跳去哪
	expandCard(t, app, "breeze-tts-2")
	app.Find("text:https://huggingface.co/BreezeBlue/Breeze-TTS-2")
}

// TestOpenURLRejectsNonWeb 清单是可以手改的文本，别让它变成「点一下就跑命令」。
func TestOpenURLRejectsNonWeb(t *testing.T) {
	for _, bad := range []string{"", "   ", "file:///C:/Windows/System32/calc.exe", "javascript:alert(1)", "not a url", "https://"} {
		if err := openURL(bad); err == nil {
			t.Fatalf("%q 这种地址不该放行", bad)
		}
	}
}
