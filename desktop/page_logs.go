package main

import (
	"github.com/oneo-me/nsgo/core"
)

func (u *ui) logsPage() core.Node {
	list := core.Each(
		func() []logLine { return u.data().logs },
		func(l logLine) string { return l.key },
		func(_ *core.Scope, item func() logLine, _ func() int) core.Node {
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
					Style:    core.Style{Padding: core.Edges{Right: 4, Bottom: 8}, Width: core.Pct(100)},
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

	return u.pageRoot("日志", "最新的在最上面，每 2 秒刷新一次",
		[]core.Node{u.button(fixed("刷新"), buttonQuiet, nil, u.refresh)},
		body,
	)
}
