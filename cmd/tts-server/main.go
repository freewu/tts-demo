// TTS Manager HTTP 服务入口。
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"runtime"
	"strconv"

	tts "github.com/bluefrog/tts-manager"
	"github.com/bluefrog/tts-manager/internal/api"
	"github.com/bluefrog/tts-manager/internal/core"
)

func main() {
	log.SetFlags(log.Ltime)

	host := flag.String("host", "127.0.0.1", "监听地址")
	defaultPort := 8848
	if raw := os.Getenv("TTS_PORT"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			defaultPort = parsed
		}
	}
	port := flag.Int("port", defaultPort, "监听端口")
	dataDir := flag.String("data-dir", os.Getenv("TTS_HOME"), "自定义数据目录（等价于 TTS_HOME）")
	open := flag.Bool("open", false, "启动后自动打开浏览器")
	flag.Parse()

	var root *string
	if *dataDir != "" {
		root = dataDir
	}
	c, err := core.InitWith(root)
	if err != nil {
		log.Fatalf("初始化失败: %v", err)
	}
	if *open {
		url := fmt.Sprintf("http://%s:%d", *host, *port)
		if err := openBrowser(url); err != nil {
			log.Printf("打开浏览器失败: %v", err)
		}
	}
	log.Printf("TTS Manager %s", tts.Version)
	if err := api.Serve(c, *host, *port); err != nil {
		log.Fatalf("服务退出: %v", err)
	}
}

// openBrowser 打开默认浏览器（--open）。
func openBrowser(url string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("cmd", "/c", "start", "", url).Start()
	case "darwin":
		return exec.Command("open", url).Start()
	default:
		return exec.Command("xdg-open", url).Start()
	}
}
