package main

import (
	"fmt"
	"strings"

	"github.com/oneo-me/nsgo/base"
	"github.com/oneo-me/nsgo/core"
)

// logLineText 是一条日志落到剪贴板里的样子：时间 + 级别 + 来源 + 消息。
func logLineText(l logLine) string {
	return fmt.Sprintf("%s  %-5s  %-10s  %s", l.at.Format("2006-01-02 15:04:05"), l.level, l.source, l.message)
}

// copyLogs 把当前这一屏日志整段复制走（按时间正序，粘到别处更好读）。
func (u *ui) copyLogs() {
	lines := u.data().logs
	if len(lines) == 0 {
		u.post(func() { u.st.fail("还没有日志可复制") })
		return
	}
	texts := make([]string, 0, len(lines))
	for i := len(lines) - 1; i >= 0; i-- {
		texts = append(texts, logLineText(lines[i]))
	}
	text := strings.Join(texts, "\n")
	u.post(func() {
		u.cx.SetClipboard(text)
		u.st.say(fmt.Sprintf("已复制 %d 条日志", len(lines)))
	})
}

func (u *ui) logsPage() core.Node {
	list := core.Each(
		func() []logLine { return u.data().logs },
		func(l logLine) string { return l.key },
		func(_ *core.Scope, item func() logLine, _ func() int) core.Node {
			// 单条复制按钮做得薄一点：一行日志里放个「复制」够用，别抢内容的位置
			copied := func(info func() logLine) core.Node {
				return base.Button{
					TestID: "logs-copy-" + info().key,
					OnPress: func(core.PressEvent) {
						text := logLineText(info())
						u.post(func() {
							u.cx.SetClipboard(text)
							u.st.say("已复制这条日志")
						})
					},
					StyleFunc: func() core.Style {
						p := u.pal()
						return core.Style{
							Padding:      core.Symmetric(2, 8),
							CornerRadius: 6,
							BorderWidth:  1,
							BorderColor:  p.Border,
							Hover:        &core.Style{Background: p.SurfaceHover},
						}
					},
					Children: []core.Node{u.textNoSelect(fixed("复制"), 11, func() core.Color { return u.pal().TextMuted })},
				}
			}
			return core.View{
				Style: core.Style{Direction: core.Row, AlignItems: core.AlignStart, Gap: 8, Padding: core.Symmetric(3, 4)},
				Children: []core.Node{
					core.View{
						Style: core.Style{Width: core.Pt(58)},
						Children: []core.Node{core.Text{
							ContentFunc: func() string { return item().at.Format("15:04:05") },
							StyleFunc: func() core.Style {
								return core.Style{FontSize: 11, Color: u.pal().TextMuted, FontFamily: core.FontMonospace}
							},
						}},
					},
					core.View{
						Style: core.Style{Width: core.Pt(64)},
						Children: []core.Node{core.Text{
							ContentFunc: func() string { return item().level },
							StyleFunc:   func() core.Style { return core.Style{FontSize: 11, Color: u.levelTone(item().level)()} },
						}},
					},
					core.View{
						Style: core.Style{Width: core.Pt(78)},
						Children: []core.Node{core.Text{
							ContentFunc: func() string { return item().source },
							StyleFunc: func() core.Style {
								return core.Style{FontSize: 11, Color: u.pal().TextMuted, FontFamily: core.FontMonospace}
							},
						}},
					},
					core.View{
						Style: core.Style{FlexGrow: 1},
						Children: []core.Node{core.Text{
							ContentFunc: func() string { return item().message },
							StyleFunc:   func() core.Style { return core.Style{FontSize: 12, Color: u.pal().Text, LineHeightMultiple: 1.35} },
						}},
					},
					// 单条复制：出问题时要贴给别人看的往往就是这一条
					core.View{
						Style:    core.Style{Padding: core.Edges{Top: 1}},
						Children: []core.Node{copied(item)},
					},
				},
			}
		},
	)

	body := core.Show{
		When: func() bool { return len(u.data().logs) > 0 },
		Then: func(*core.Scope) core.Node {
			return core.Scroll{
				TestID: "page-scroll",
				Style:  core.Style{FlexGrow: 1, Width: core.Pct(100)},
				Children: []core.Node{core.View{
					// 整块日志当网页正文：拖选跨行、Ctrl+A 全选、Ctrl+C 复制。
					// nsgo 里文字默认只在「选区」内可选，不包这层就完全拖不动。
					TestID:     "logs-select",
					Selectable: true,
					StyleFunc: func() core.Style {
						return core.Style{
							Padding:        core.Edges{Right: 4, Bottom: 8},
							Width:          core.Pct(100),
							SelectionColor: u.pal().Selection,
						}
					},
					Children: []core.Node{list},
				}},
			}
		},
		Else: func(*core.Scope) core.Node {
			return u.card(16,
				u.strong(fixed("还没有日志"), 15, func() core.Color { return u.pal().Text }),
				u.muted(fixed("准备模型、下载 python、激活 worker 的进度都会出现在这里。"), 12),
			)
		},
	}

	return u.pageRoot("日志", "最新的在最上面，每 2 秒刷新一次；正文可以直接拖选（Ctrl+A 全选、Ctrl+C 复制），右边「复制」把这一行拿走",
		[]core.Node{
			u.button(fixed("复制全部"), buttonQuiet, func() bool { return len(u.data().logs) == 0 }, u.copyLogs, "logs-copy-all"),
			u.button(fixed("刷新"), buttonQuiet, nil, u.refresh),
		},
		body,
	)
}
