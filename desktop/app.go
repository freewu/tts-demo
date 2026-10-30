package main

import (
	"github.com/oneo-me/nsgo/core"
	"github.com/oneo-me/nsgo/icons/lucide"
)

// Root 是 NSGo 应用的入口组件。
func Root(cx *core.Scope) core.Node {
	u := newUI(cx)
	u.setupTheme()
	cx.SetTitle("TTS Manager")
	cx.SetWindowFrame(core.WindowFrame{Width: 1180, Height: 820})
	appShell.bind(cx) // 托盘 / 第二个实例的请求要靠它回到 UI 线程
	u.connect()
	u.poll()

	return core.View{
		StyleFunc: func() core.Style {
			p := u.pal()
			return core.Style{
				Direction:  core.Row,
				Width:      core.Pct(100),
				Height:     core.Pct(100),
				Background: p.Background,
				Color:      p.Text,
				FontSize:   14,
			}
		},
		Children: []core.Node{u.sidebar(), u.content(), u.toast()},
	}
}

func (u *ui) sidebar() core.Node {
	return core.View{
		StyleFunc: func() core.Style {
			p := u.pal()
			return core.Style{
				Width:       core.Pt(232),
				Padding:     core.All(14),
				Gap:         4,
				Background:  p.Surface,
				Borders:     core.Edges{Right: 1},
				BorderColor: p.Border,
			}
		},
		Children: []core.Node{
			core.View{
				Style: core.Style{Padding: core.Edges{Left: 4, Bottom: 12}, Gap: 2},
				Children: []core.Node{
					row(9,
						core.Image{
							Source:     core.ImageSource{Data: iconPNG},
							ResizeMode: core.Contain,
							Label:      "logo",
							TestID:     "brand-logo",
							Style:      core.Style{Width: core.Pt(30), Height: core.Pt(30)},
						},
						core.View{
							Style: core.Style{Gap: 1},
							Children: []core.Node{
								u.strong(fixed("TTS Manager"), 16, func() core.Color { return u.pal().Text }),
								u.muted(fixed("多模型语音合成台"), 11),
							},
						},
					),
				},
			},
			u.navItem("synth", "合成", "试听与参数", lucide.AudioLines()),
			u.navItem("models", "模型", "下载 · 启用 · 禁用", lucide.Boxes()),
			u.navItem("history", "生成记录", "播放 · 删除 · 目录", lucide.Timeline()),
			u.navItem("python", "Python 环境", "解释器与 venv", lucide.Terminal()),
			u.navItem("logs", "日志", "进度与错误", lucide.ScrollText()),
			u.navItem("settings", "设置", "权重与产物目录", lucide.Settings()),
			core.View{Style: core.Style{FlexGrow: 1}},
			u.divider(),
			u.footer(),
		},
	}
}

// footer 显示后端连接情况。
func (u *ui) footer() core.Node {
	dot := core.View{StyleFunc: func() core.Style {
		c := u.pal().Danger
		if u.data().connected {
			c = u.pal().Success
		}
		return core.Style{Width: core.Pt(8), Height: core.Pt(8), CornerRadius: 4, Background: c}
	}}
	return core.View{
		Style: core.Style{Padding: core.Edges{Top: 10}, Gap: 8},
		Children: []core.Node{
			row(7,
				dot,
				u.text(func() string { return u.data().status }, 12, func() core.Color { return u.pal().Text }),
			),
			u.muted(func() string {
				if e := u.data().connErr; e != "" {
					return e
				}
				return "接口 " + u.cl.base
			}, 11),
			u.text(func() string {
				d := u.data()
				if d.busy != "" {
					return d.busy
				}
				return ""
			}, 11, func() core.Color { return u.pal().Accent }),
			core.View{
				Style: core.Style{Direction: core.Row, Gap: 6, Padding: core.Edges{Top: 2}},
				Children: []core.Node{
					u.button(fixed("重连"), buttonQuiet, func() bool { return u.data().busy != "" }, u.connect),
				},
			},
		},
	}
}

func (u *ui) content() core.Node {
	return core.View{
		StyleFunc: func() core.Style {
			return core.Style{FlexGrow: 1, FlexShrink: 1, Height: core.Pct(100), Padding: core.All(20), Gap: 14}
		},
		Children: []core.Node{
			core.Dynamic(func(*core.Scope) core.Node {
				switch u.page.Get() {
				case "synth":
					return u.synthPage()
				case "history":
					return u.historyPage()
				case "settings":
					return u.settingsPage()
				case "python":
					return u.pythonPage()
				case "logs":
					return u.logsPage()
				default:
					return u.modelsPage()
				}
			}),
		},
	}
}

// scrollList 把一组卡片放进可滚动的列里。
func scrollList(children []core.Node) core.Node {
	return core.Scroll{
		TestID: "page-scroll",
		Style:  core.Style{FlexGrow: 1, Width: core.Pct(100)},
		Children: []core.Node{core.View{
			Style:    core.Style{Gap: 12, Padding: core.Edges{Right: 4, Bottom: 8}, Width: core.Pct(100)},
			Children: children,
		}},
	}
}

// pageRoot 是三个页面的共同外壳：标题、提示、内容。
func (u *ui) pageRoot(title, subtitle string, actions []core.Node, body ...core.Node) core.Node {
	head := u.pageHeader(title, subtitle, actions...)
	return core.View{
		Style:    core.Style{FlexGrow: 1, Height: core.Pct(100), Gap: 14},
		Children: append([]core.Node{head}, body...),
	}
}
