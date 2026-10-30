// tts 命令行：列表 / 环境 / 准备 / 激活 / 合成 / 起服务。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/bluefrog/tts-manager/internal/api"
	"github.com/bluefrog/tts-manager/internal/core"
	"github.com/bluefrog/tts-manager/internal/events"
)

func usage() {
	fmt.Fprint(os.Stderr, `TTS Manager CLI

用法: tts [全局参数] <命令> [参数]

命令:
  list [--refresh]                    列出模型
  env [--setup] [--model ID]          查看/安装 python 环境
  prepare <model>                     准备模型：装依赖 + 下载权重
  activate <model>                    激活（切换）模型
  deactivate [model]                  卸载模型释放内存
  say <文本...> [--model M] [--voice V] [--speed S] [-o 输出]
  serve [--host H] [--port P] [--open]
  python list|versions|install|remove|use|recreate
  settings [--models-dir D] [--out-dir D] [--reset]
  history [--limit N] [--delete FILE]
  info

全局参数:
  --data-dir DIR    数据目录（等价于 TTS_HOME）
  --verbose         打印后台日志（默认 true）
`)
}

func main() {
	// 全局参数可以在子命令前后任意位置：手工拆分。
	args := os.Args[1:]
	dataDir := ""
	verbose := true
	global := []string{}
	rest := []string{}
	for idx := 0; idx < len(args); idx++ {
		switch args[idx] {
		case "--data-dir":
			if idx+1 < len(args) {
				dataDir = args[idx+1]
				idx++
			}
		case "--verbose":
			verbose = true
		case "--no-verbose":
			verbose = false
		default:
			rest = append(rest, args[idx])
		}
	}
	_ = global
	if dataDir == "" {
		dataDir = os.Getenv("TTS_HOME")
	}
	if len(rest) == 0 {
		usage()
		os.Exit(2)
	}

	var root *string
	if dataDir != "" {
		root = &dataDir
	}
	c, err := core.InitWith(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "初始化失败: %v\n", err)
		os.Exit(1)
	}
	if verbose {
		go printLogs(c)
	}

	switch rest[0] {
	case "list":
		fs := flag.NewFlagSet("list", flag.ExitOnError)
		refresh := fs.Bool("refresh", false, "重新探测 HuggingFace")
		_ = fs.Parse(rest[1:])
		listModels(c, *refresh)
	case "env":
		fs := flag.NewFlagSet("env", flag.ExitOnError)
		setup := fs.Bool("setup", false, "执行安装")
		model := fs.String("model", "", "只安装该模型需要的依赖")
		_ = fs.Parse(rest[1:])
		envCommand(c, *setup, *model)
	case "prepare":
		requireArgs(rest, "prepare <model>")
		if err := c.Prepare(rest[1]); err != nil {
			fail(err)
		}
		fmt.Printf("✅ 模型 %s 准备完成\n", rest[1])
	case "activate":
		requireArgs(rest, "activate <model>")
		runtime, err := c.Activate(rest[1])
		if err != nil {
			fail(err)
		}
		raw, _ := json.Marshal(runtime)
		fmt.Printf("✅ 已激活 %s: %s\n", rest[1], raw)
	case "deactivate":
		if len(rest) > 1 {
			if err := c.Deactivate(rest[1]); err != nil {
				fail(err)
			}
			fmt.Printf("已释放 %s\n", rest[1])
			return
		}
		c.DeactivateAll()
		fmt.Println("已释放全部模型")
	case "say":
		sayCommand(c, rest[1:])
	case "serve":
		fs := flag.NewFlagSet("serve", flag.ExitOnError)
		host := fs.String("host", "127.0.0.1", "监听地址")
		port := fs.Int("port", 8848, "监听端口")
		open := fs.Bool("open", false, "启动后打开浏览器")
		_ = fs.Parse(rest[1:])
		url := fmt.Sprintf("http://%s:%d", *host, *port)
		fmt.Println("TTS Manager API:", url)
		if *open {
			_ = openBrowser(url)
		}
		if err := api.Serve(c, *host, *port); err != nil {
			fail(err)
		}
	case "python":
		pythonCommand(c, rest[1:])
	case "settings":
		settingsCommand(c, rest[1:])
	case "history":
		fs := flag.NewFlagSet("history", flag.ExitOnError)
		limit := fs.Int("limit", 20, "只列前 N 条")
		del := fs.String("delete", "", "删除一条（写文件名）")
		_ = fs.Parse(rest[1:])
		historyCommand(c, *limit, *del)
	case "info":
		raw, _ := json.MarshalIndent(c.Info(), "", "  ")
		fmt.Println(string(raw))
		status, _ := json.MarshalIndent(c.EnvStatus(), "", "  ")
		fmt.Println(string(status))
	default:
		usage()
		os.Exit(2)
	}
}

// splitValueFlags 拆出「带值的 flag」与位置参数，允许 flag 出现在文本后面。
// valued 是去掉前导 '-' 的 flag 名（含单/双横线两种写法）。
func splitValueFlags(args []string, valued []string) (flags []string, positional []string) {
	takesValue := make(map[string]bool, len(valued)*2)
	for _, name := range valued {
		takesValue["-"+name] = true
		takesValue["--"+name] = true
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if len(arg) < 2 || arg[0] != '-' {
			positional = append(positional, arg)
			continue
		}
		flags = append(flags, arg)
		// -model=kokoro-82m 自带值；-model kokoro-82m 要把下一个参数一起收走。
		if strings.Contains(arg, "=") || !takesValue[arg] {
			continue
		}
		if i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return flags, positional
}

func requireArgs(args []string, hint string) {
	if len(args) < 2 {
		fmt.Fprintf(os.Stderr, "缺少参数：%s\n", hint)
		os.Exit(2)
	}
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "❌ %v\n", err)
	os.Exit(1)
}

func listModels(c *core.Core, refresh bool) {
	fmt.Printf("%-18s %-16s %-10s %-28s %-12s 权重\n", "ID", "名称", "引擎", "仓库", "状态")
	for _, m := range c.Models(refresh) {
		state := m.Runtime.State
		if m.Active {
			state = "运行中(active)"
		}
		repo := m.Repo
		if strings.TrimSpace(repo) == "" {
			repo = "-"
		}
		fmt.Printf("%-18s %-16s %-10s %-28s %-12s %s\n",
			m.ID, m.Name, m.Engine, repo, state, weightsCell(m.Repo, m.Weights))
	}
}

// weightsCell 是「权重」这一列：就绪 / 无需权重 / 未下载 / 1.2 GiB / 2.8 GiB (42%)。
//
// 「无需权重」只给真的没有 HF 仓库的模型（edge-tts / your-tts）；
// 有仓库但体积未知（缓存里只剩软链）时显示「就绪」，不能误导成不用下载。
func weightsCell(repo string, w core.WeightsStatus) string {
	noRepo := strings.TrimSpace(repo) == ""
	switch {
	case w.State == "ready" && noRepo:
		return "无需权重"
	case w.State == "ready" && w.DownloadedBytes == 0:
		return "就绪"
	case w.State == "ready":
		return "就绪 " + core.HumanBytes(w.DownloadedBytes)
	case w.State == "missing" && w.TotalBytes == 0:
		return "未下载"
	}
	text := core.HumanBytes(w.DownloadedBytes)
	if w.TotalBytes > 0 {
		text += " / " + core.HumanBytes(w.TotalBytes)
	}
	if w.Percent != nil {
		text += fmt.Sprintf(" (%.0f%%)", *w.Percent)
	}
	return text
}

func envCommand(c *core.Core, setup bool, model string) {
	printJSON(c.EnvStatus())
	if !setup {
		return
	}
	var target *string
	if model != "" {
		target = &model
	}
	if err := c.SetupEnv(target); err != nil {
		fail(err)
	}
	fmt.Println("--- 安装后 ---")
	printJSON(c.EnvStatus())
}

func sayCommand(c *core.Core, args []string) {
	fs := flag.NewFlagSet("say", flag.ExitOnError)
	model := fs.String("model", "", "模型 id（填了就直接用，不填用当前启用的）")
	voice := fs.String("voice", "", "音色")
	speed := fs.Float64("speed", 1.0, "语速")
	out := fs.String("o", "", "复制产物到指定路径")
	fs.StringVar(out, "out", "", "复制产物到指定路径")
	refAudio := fs.String("ref-audio", "", "克隆音色的参考音频（库里的 id 或本机路径）")
	refText := fs.String("ref-text", "", "参考音频的文字稿（Breeze / Qwen3-TTS 克隆要用）")
	// `tts say "你好" --model kokoro-82m` 太自然了，而 flag.Parse 遇到第一个位置参数就停：
	// 自己把「带值的 flag」和文本拆开，两种顺序都认。
	flagArgs, words := splitValueFlags(args, []string{
		"model", "voice", "speed", "o", "out", "ref-audio", "ref-text",
	})
	_ = fs.Parse(flagArgs)
	if len(words) == 0 {
		fmt.Fprintln(os.Stderr, "缺少参数：say <文本...>")
		os.Exit(2)
	}

	modelID := *model
	if modelID == "" {
		// 没指定就用当前启用的：只启用了一个才猜得准，多个就让人自己写
		active := c.ActiveModels()
		switch len(active) {
		case 0:
			fail(fmt.Errorf("没有启用任何模型：先 just activate <model>，或者显式 --model"))
		case 1:
			modelID = active[0]
		default:
			fail(fmt.Errorf("启用了多个模型（%s）：用 --model 指定一个", strings.Join(active, " / ")))
		}
	}

	req := core.SynthRequest{
		Model:    modelID,
		Text:     strings.Join(words, " "),
		Speed:    float32(*speed),
		RefAudio: *refAudio,
		RefText:  *refText,
	}
	if *voice != "" {
		req.Voice = voice
	}
	resp, err := c.Synthesize(req)
	if err != nil {
		fail(err)
	}

	target := resp.AudioPath
	if *out != "" {
		if err := copyFile(resp.AudioPath, *out); err != nil {
			fail(fmt.Errorf("复制音频到 %s 失败: %w", *out, err))
		}
		target = *out
	}
	fmt.Println(target)
	fmt.Printf("采样率 %d Hz / 时长 %d ms\n", resp.SampleRate, resp.Duration)
}

func pythonCommand(c *core.Core, args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "用法: tts python list|versions|install|remove|use|recreate")
		os.Exit(2)
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("python list", flag.ExitOnError)
		refresh := fs.Bool("refresh", false, "重新探测")
		_ = fs.Parse(args[1:])
		report := c.PythonReport(*refresh)
		fmt.Println(report.Message)
		fmt.Printf("平台: %s 可下载: %v\n", report.Platform, report.CanDownload)
		selected := "（自动探测系统 python）"
		if report.Selected != nil {
			selected = *report.Selected
		}
		fmt.Println("当前选择:", selected)
		fmt.Println()
		fmt.Printf("%-3s %-10s %-8s %-40s 路径\n", "", "版本", "来源", "说明")
		for _, it := range report.Interpreters {
			mark := " "
			if it.Selected {
				mark = "*"
			}
			fmt.Printf("%-3s %-10s %-8s %-40s %s\n", mark, it.Version, it.Source, it.Label, it.Path)
		}
		if len(report.Managed) > 0 {
			fmt.Println()
			fmt.Printf("应用内置版本（%d，共 %.1f MB）:\n", len(report.Managed), float64(report.ManagedBytes)/1e6)
			for version, path := range report.Managed {
				fmt.Printf("  %-10s %s\n", version, path)
			}
		}
	case "versions":
		versions, err := c.PythonAvailableVersions()
		if err != nil {
			fail(err)
		}
		for _, version := range versions {
			fmt.Println(version)
		}
	case "install":
		requireArgs(args, "python install <version>")
		installed, err := c.PythonInstall(args[1])
		if err != nil {
			fail(err)
		}
		fmt.Printf("✅ python %s 已安装\n", installed)
		fmt.Println("提示: 用 `tts python use <path>` 切过去，再 `tts python recreate`")
	case "remove":
		requireArgs(args, "python remove <version>")
		if err := c.PythonRemove(args[1]); err != nil {
			fail(err)
		}
		fmt.Printf("✅ 已删除 python %s\n", args[1])
	case "use":
		fs := flag.NewFlagSet("python use", flag.ExitOnError)
		system := fs.Bool("system", false, "回到自动探测")
		_ = fs.Parse(args[1:])
		if *system {
			if err := c.PythonSelect(nil); err != nil {
				fail(err)
			}
		} else {
			rest := fs.Args()
			if len(rest) == 0 {
				fmt.Fprintln(os.Stderr, "请提供解释器路径或 --system")
				os.Exit(2)
			}
			if err := c.PythonSelect(&rest[0]); err != nil {
				fail(err)
			}
		}
		if c.EnvStatus().BaseMismatch {
			fmt.Println("⚠️ venv 仍由旧解释器创建，运行 `tts python recreate` 生效")
		}
	case "recreate":
		fs := flag.NewFlagSet("python recreate", flag.ExitOnError)
		model := fs.String("model", "", "按该模型的 extras 重装")
		_ = fs.Parse(args[1:])
		extras := []string{}
		if *model != "" {
			spec, err := c.Spec(*model)
			if err != nil {
				fail(err)
			}
			extras = append(extras, spec.Extras...)
		}
		if err := c.PythonRecreate(extras); err != nil {
			fail(err)
		}
		fmt.Println("✅ 虚拟环境已重建")
	default:
		fmt.Fprintf(os.Stderr, "未知子命令: python %s\n", args[0])
		os.Exit(2)
	}
}

func settingsCommand(c *core.Core, args []string) {
	fs := flag.NewFlagSet("settings", flag.ExitOnError)
	modelsDir := fs.String("models-dir", "", "新的权重目录")
	outDir := fs.String("out-dir", "", "新的产物目录")
	reset := fs.Bool("reset", false, "恢复默认目录")
	_ = fs.Parse(args)

	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	var layout, err = c.Layout(), error(nil)
	switch {
	case *reset:
		layout, err = c.UpdateLayout(strPtr(""), strPtr(""))
	case set["models-dir"] || set["out-dir"]:
		var models, out *string
		if set["models-dir"] {
			models = modelsDir
		}
		if set["out-dir"] {
			out = outDir
		}
		layout, err = c.UpdateLayout(models, out)
	}
	if err != nil {
		fail(err)
	}

	fmt.Println("权重目录:", c.Paths.ModelsDir())
	fmt.Println("产物目录:", c.Paths.OutDir())
	if layout.ModelsDir != nil || layout.OutDir != nil {
		fmt.Printf("（覆盖配置写在 %s）\n", c.Paths.LayoutFile())
	}
	if *reset {
		fmt.Println("✅ 已恢复默认目录")
	}
}

func historyCommand(c *core.Core, limit int, deleted string) {
	if deleted != "" {
		if err := c.DeleteHistory(deleted); err != nil {
			fail(err)
		}
		fmt.Printf("✅ 已删除 %s\n", deleted)
		return
	}
	items := c.History(limit)
	if len(items) == 0 {
		fmt.Println("还没有生成记录（合成成功后会写进这个目录）")
	}
	for _, item := range items {
		model := "未知模型"
		if item.Model != nil {
			model = *item.Model
		}
		voice := "默认"
		if item.Voice != nil {
			voice = *item.Voice
		}
		duration := 0.0
		if item.DurationMS != nil {
			duration = float64(*item.DurationMS) / 1000
		}
		fmt.Printf("%-20s %-14s %6.2fs  %s\n", model, voice, duration, item.File)
	}
}

func printLogs(c *core.Core) {
	stream, cancel := c.Events.Subscribe()
	defer cancel()
	for ev := range stream {
		switch ev.Type {
		case events.TypeLog:
			fmt.Fprintf(os.Stderr, "[%s/%s] %s\n", ev.Source, ev.Level, deref(ev.Message))
		case events.TypeProgress:
			amount := ""
			if ev.Bytes != nil {
				if ev.Bytes.Total == 0 {
					amount = core.HumanBytes(ev.Bytes.Done) + " "
				} else {
					amount = core.HumanBytes(ev.Bytes.Done) + " / " + core.HumanBytes(ev.Bytes.Total) + " "
				}
			}
			percent := ""
			if ev.Percent != nil {
				percent = fmt.Sprintf("%.0f%% ", *ev.Percent)
			}
			fmt.Fprintf(os.Stderr, "[%s/%s] %s%s%s\n", ev.Source, ev.Stage, amount, percent, deref(ev.Message))
		case events.TypeStatus:
			message := ""
			if ev.Message != nil {
				message = ": " + *ev.Message
			}
			fmt.Fprintf(os.Stderr, "[%s] %s%s\n", ev.Model, ev.State, message)
		case events.TypeEnv:
			fmt.Fprintf(os.Stderr, "[env] %s: %s\n", ev.State, deref(ev.Message))
		}
	}
}

func printJSON(value any) {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		fmt.Println(value)
		return
	}
	fmt.Println(string(raw))
}

func copyFile(src, dest string) error {
	raw, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dest, raw, 0o644)
}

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

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func strPtr(value string) *string { return &value }
