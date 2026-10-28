package main

import (
	"fmt"
	"time"

	"github.com/oneo-me/nsgo/core"
)

// historyPage 是「生成记录」页：产物目录里的音频，新的在前。
func (u *ui) historyPage() core.Node {
	busy := func() bool { return u.data().busy != "" }
	items := func() []HistoryEntry { return u.data().history }

	header := []core.Node{
		u.muted(func() string {
			s := u.data().settings
			if s == nil {
				return ""
			}
			return s.DirPair.OutDir
		}, 11),
		core.View{Style: core.Style{FlexGrow: 1}},
		u.button(fixed("打开目录"), buttonQuiet, func() bool {
			s := u.data().settings
			return s == nil
		}, func() {
			s := u.st.settings
			if s == nil {
				return
			}
			if err := openPath(s.DirPair.OutDir); err != nil {
				u.post(func() { u.st.err = err.Error() })
			}
		}, "history-open"),
		u.button(fixed("刷新"), buttonQuiet, busy, u.refreshHistory, "history-refresh"),
	}

	body := core.Show{
		When: func() bool { return len(items()) > 0 },
		Then: func(*core.Scope) core.Node {
			return scrollList([]core.Node{
				core.View{
					Style: core.Style{Direction: core.Row, Gap: 8},
					Children: []core.Node{
						u.muted(func() string { return fmt.Sprintf("共 %d 条", len(items())) }, 11),
						core.View{Style: core.Style{FlexGrow: 1}},
					},
				},
				core.Each(
					items,
					func(e HistoryEntry) string { return e.File },
					func(_ *core.Scope, item func() HistoryEntry, _ func() int) core.Node {
						return u.historyRow(item)
					},
				),
			})
		},
		Else: func(*core.Scope) core.Node {
			return u.card(18,
				u.strong(fixed("还没有生成记录"), 15, func() core.Color { return u.pal().Text }),
				u.muted(fixed("去「合成」页说一句话，音频会写进上面这个目录，并在这里列出来。"), 12),
				core.View{Style: core.Style{Direction: core.Row, Gap: 8}, Children: []core.Node{
					u.button(fixed("去合成"), buttonPrimary, nil, func() { u.page.Set("synth") }, "history-goto-synth"),
				}},
			)
		},
	}

	return u.pageRoot("生成记录", "播放、删除、打开目录；文件就在这里，换台机器拷走也能用", header, body)
}

func (u *ui) historyRow(item func() HistoryEntry) core.Node {
	busy := func() bool { return u.data().busy != "" }
	when := func() string {
		e := item()
		if e.CreatedAt == 0 {
			return "—"
		}
		return time.UnixMilli(int64(e.CreatedAt)).Format("2006-01-02 15:04:05")
	}
	duration := func() string {
		e := item()
		if e.DurationMS == nil || *e.DurationMS == 0 {
			return ""
		}
		return fmt.Sprintf("%.2f 秒", float64(*e.DurationMS)/1000)
	}
	return core.View{
		StyleFunc: func() core.Style {
			p := u.pal()
			return core.Style{
				Padding:      core.All(12),
				Gap:          8,
				CornerRadius: 11,
				BorderWidth:  1,
				Background:   p.Surface,
				BorderColor:  p.Border,
			}
		},
		Children: []core.Node{
			row(8,
				u.strong(func() string {
					e := item()
					if e.Model == nil || *e.Model == "" {
						return "未知模型"
					}
					return *e.Model
				}, 14, func() core.Color { return u.pal().Text }),
				u.chip(func() string {
					e := item()
					if e.Voice == nil || *e.Voice == "" {
						return "默认音色"
					}
					return *e.Voice
				}, u.toneNeutral),
				core.View{Style: core.Style{FlexGrow: 1}},
				u.muted(when, 11),
			),
			core.Dynamic(func(*core.Scope) core.Node {
				e := item()
				if e.Text == nil || *e.Text == "" {
					return core.View{}
				}
				return u.muted(func() string { return "“" + *e.Text + "”" }, 12)
			}),
			row(10,
				u.muted(duration, 11),
				u.muted(func() string { return fmtBytes(item().Bytes) }, 11),
				u.muted(func() string { return item().File }, 11),
				core.View{Style: core.Style{FlexGrow: 1}},
				u.button(fixed("播放"), buttonPrimary, nil, func() { u.playEntry(item()) }, "history-play-"+item().File),
				u.button(fixed("删除"), buttonDanger, busy, func() { u.deleteHistory(item().File) }, "history-delete-"+item().File),
			),
		},
	}
}
