package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/oneo-me/nsgo/base"
	"github.com/oneo-me/nsgo/core"
)

// 视觉基线：深色为主的管理台，浅色跟随系统切换。

func (u *ui) setupTheme() {
	t := core.DefaultTheme()

	l := &t.Light
	l.Background = core.RGB(0xf5f6f8)
	l.Surface = core.RGB(0xffffff)
	l.SurfaceHover = core.RGB(0xeff1f4)
	l.SurfacePressed = core.RGB(0xe4e7ec)
	l.Border = core.RGB(0xdfe3e9)
	l.Text = core.RGB(0x1b1f27)
	l.TextMuted = core.RGB(0x616b7a)
	l.Accent = core.RGB(0x2f6fed)
	l.AccentHover = core.RGB(0x4a83f2)
	l.AccentPressed = core.RGB(0x2459c6)
	l.AccentText = core.RGB(0xffffff)
	l.Success = core.RGB(0x12885b)
	l.Warning = core.RGB(0xa8700c)
	l.Danger = core.RGB(0xc1343c)
	l.Selection = core.RGBA(0x2f6fed, 0.22)

	d := &t.Dark
	d.Background = core.RGB(0x0e1116)
	d.Surface = core.RGB(0x161a21)
	d.SurfaceHover = core.RGB(0x1d222b)
	d.SurfacePressed = core.RGB(0x252b36)
	d.Border = core.RGB(0x282e3a)
	d.Text = core.RGB(0xe6e9f0)
	d.TextMuted = core.RGB(0x99a2b2)
	d.Accent = core.RGB(0x4c8dff)
	d.AccentHover = core.RGB(0x6ba0ff)
	d.AccentPressed = core.RGB(0x3b78e0)
	d.AccentText = core.RGB(0x0b1020)
	d.Success = core.RGB(0x3ecf8e)
	d.Warning = core.RGB(0xf2b13c)
	d.Danger = core.RGB(0xf0616c)
	d.Selection = core.RGBA(0x4c8dff, 0.32)

	t.Radius = 10
	u.cx.SetTheme(t)
}

func (u *ui) pal() core.Palette { return u.cx.Palette() }

// ---------------------------------------------------------------- 文本

type colorFn func() core.Color

func (u *ui) text(get func() string, size core.Points, color colorFn) core.Node {
	return core.Text{
		ContentFunc: get,
		StyleFunc: func() core.Style {
			return core.Style{FontSize: size, Color: color(), LineHeightMultiple: 1.35}
		},
	}
}

func (u *ui) strong(get func() string, size core.Points, color colorFn) core.Node {
	return core.Text{
		ContentFunc: get,
		StyleFunc: func() core.Style {
			return core.Style{FontSize: size, Color: color(), FontWeight: core.FontWeightSemibold, LineHeightMultiple: 1.3}
		},
	}
}

func (u *ui) muted(get func() string, size core.Points) core.Node {
	return u.text(get, size, func() core.Color { return u.pal().TextMuted })
}

// textNoSelect 是一段「不参与拖选」的文字：放在可拖选的区域里也不会被选进去
// （典型场景：每行右边的「复制」按钮文字）。
func (u *ui) textNoSelect(get func() string, size core.Points, color colorFn) core.Node {
	return core.Text{
		ContentFunc: get,
		Selectable:  core.SelectableOff,
		StyleFunc: func() core.Style {
			return core.Style{FontSize: size, Color: color(), LineHeightMultiple: 1.35}
		},
	}
}

// fixed 把常量包成绑定，省得每次写闭包。
func fixed(s string) func() string { return func() string { return s } }

// ---------------------------------------------------------------- 布局

func row(gap core.Points, children ...core.Node) core.Node {
	return core.View{
		Style:    core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: gap},
		Children: children,
	}
}

// fill 是「占满剩余空间、但可以被压缩」的容器，装文字的地方用它。
//
// nsgo 的默认值照 React Native：FlexShrink 是 0。行里放一段长文本时，容器
// 会按 max-content 撑开而不是折行——模型卡里那段说明就能把整列撑到比窗口还宽，
// 右边「详情 / 启用」按钮直接被挤出屏幕。凡是行里装文字又要占满剩余宽度的地方，
// 都得显式声明愿意被压缩。
func fill(children ...core.Node) core.Node {
	return core.View{Style: core.Style{FlexGrow: 1, FlexShrink: 1}, Children: children}
}

func (u *ui) card(padding core.Points, children ...core.Node) core.Node {
	return core.View{
		StyleFunc: func() core.Style {
			p := u.pal()
			return core.Style{
				Padding:      core.All(padding),
				Gap:          10,
				CornerRadius: 12,
				BorderWidth:  1,
				Background:   p.Surface,
				BorderColor:  p.Border,
			}
		},
		Children: children,
	}
}

func (u *ui) divider() core.Node {
	return core.View{StyleFunc: func() core.Style {
		return core.Style{Height: core.Pt(1), Background: u.pal().Border, Width: core.Pct(100)}
	}}
}

// ---------------------------------------------------------------- 交互件

type buttonKind int

const (
	buttonQuiet buttonKind = iota
	buttonPrimary
	buttonDanger
	// buttonRec 是「录音」那颗：红色描边，录制中会带计时。
	buttonRec
)

// button 是一个按钮；可选的 testID 让 UI 测试能稳定地找到它。
func (u *ui) button(label func() string, kind buttonKind, disabled func() bool, onPress func(), testID ...string) core.Node {
	off := func() bool { return disabled != nil && disabled() }
	id := ""
	if len(testID) > 0 {
		id = testID[0]
	}
	return base.Button{
		TestID:   id,
		Disabled: off,
		OnPress: func(core.PressEvent) {
			if onPress != nil && !off() {
				onPress()
			}
		},
		StyleFunc: func() core.Style {
			p := u.pal()
			s := core.Style{
				Padding:      core.Symmetric(6, 13),
				CornerRadius: 8,
				BorderWidth:  1,
				Background:   p.Surface,
				BorderColor:  p.Border,
				Hover:        &core.Style{Background: p.SurfaceHover},
				Active:       &core.Style{Background: p.SurfacePressed},
			}
			switch kind {
			case buttonPrimary:
				s.Background, s.BorderColor = p.Accent, p.Accent
				s.Hover = &core.Style{Background: p.AccentHover, BorderColor: p.AccentHover}
				s.Active = &core.Style{Background: p.AccentPressed, BorderColor: p.AccentPressed}
			case buttonDanger:
				s.Background, s.BorderColor = p.Surface, p.Border
				s.Hover = &core.Style{Background: p.Danger.Faded(0.16), BorderColor: p.Danger.Faded(0.5)}
			case buttonRec:
				s.Background, s.BorderColor = p.Danger.Faded(0.12), p.Danger.Faded(0.55)
				s.Hover = &core.Style{Background: p.Danger.Faded(0.2), BorderColor: p.Danger}
				s.Active = &core.Style{Background: p.Danger.Faded(0.3), BorderColor: p.Danger}
			}
			if off() {
				s.Opacity = core.Alpha(0.42)
			}
			return s
		},
		Children: []core.Node{core.Text{
			ContentFunc: label,
			StyleFunc: func() core.Style {
				color := u.pal().Text
				switch kind {
				case buttonPrimary:
					color = u.pal().AccentText
				case buttonRec:
					color = u.pal().Danger
				}
				return core.Style{FontSize: 13, Color: color, FontWeight: core.FontWeightMedium}
			},
		}},
	}
}

// chip 是一个小标签；tone 决定文字与底色。
func (u *ui) chip(get func() string, tone colorFn) core.Node {
	return core.View{
		StyleFunc: func() core.Style {
			c := tone()
			return core.Style{
				Padding:      core.Symmetric(2, 8),
				CornerRadius: 6,
				Background:   c.Faded(0.14),
			}
		},
		Children: []core.Node{u.text(get, 11, tone)},
	}
}

// tagChips 把模型的 tags 渲染成一行小标签；`non-commercial` 这类许可证标签
// 用告警色，避免用户错过「不能商用」。
func (u *ui) tagChips(get func() []string) core.Node {
	return core.View{
		Style: core.Style{Direction: core.Row, Wrap: core.Wrap, Gap: 6},
		Children: []core.Node{
			core.Each(get,
				func(tag string) string { return tag },
				func(_ *core.Scope, tag func() string, _ func() int) core.Node {
					return u.chip(tag, func() core.Color {
						if isLicenseTag(tag()) {
							return u.pal().Warning
						}
						return u.pal().Accent
					})
				},
			),
		},
	}
}

// isLicenseTag 判断是不是需要提醒的许可证类标签。
func isLicenseTag(tag string) bool {
	return tag == "non-commercial" || tag == "gpl" || tag == "cc-by-nc"
}

// elapsedSince 把「某状态是什么时候开始的」写成人话，装依赖阶段没有百分比，
// 至少让用户看见时间在走。
func elapsedSince(unixMilli uint64) string {
	if unixMilli == 0 {
		return ""
	}
	d := time.Since(time.UnixMilli(int64(unixMilli)))
	if d < 0 {
		d = 0
	}
	if d < time.Minute {
		return fmt.Sprintf("已 %d 秒", int(d.Seconds()))
	}
	return fmt.Sprintf("已 %d 分 %d 秒", int(d.Minutes()), int(d.Seconds())%60)
}

// elapsedMS 把「已经跑了多少毫秒」写成人话（任务耗时由后端给，不经本地时钟）。
func elapsedMS(ms uint64) string {
	d := time.Duration(ms) * time.Millisecond
	if d < time.Minute {
		return fmt.Sprintf("已 %d 秒", int(d.Seconds()))
	}
	return fmt.Sprintf("已 %d 分 %d 秒", int(d.Minutes()), int(d.Seconds())%60)
}

// recClock 是录音按钮上的计时：不显示时长的话，用户不知道到底录上没有。
func (u *ui) recClock() string {
	ms := u.data().recElapsed
	if ms == 0 {
		return ""
	}
	return fmt.Sprintf("（%.1fs）", float64(ms)/1000)
}

// progressBar 是一条细进度条；percent 为 nil 表示体积不确定（不确定态）。
func (u *ui) progressBar(percent *float64, testID ...string) core.Node {
	p := percent
	fill := func() float32 {
		if p == nil {
			return 100
		}
		v := float32(*p)
		if v < 2 {
			v = 2
		}
		if v > 100 {
			v = 100
		}
		return v
	}
	id := ""
	if len(testID) > 0 {
		id = testID[0]
	}
	return core.View{
		TestID: id,
		StyleFunc: func() core.Style {
			return core.Style{
				Height:       core.Pt(6),
				CornerRadius: 3,
				Background:   u.pal().SurfacePressed,
			}
		},
		Children: []core.Node{core.View{
			StyleFunc: func() core.Style {
				c := u.pal().Accent
				if p == nil {
					c = u.pal().Accent.Faded(0.35)
				}
				return core.Style{
					Width:        core.Pct(fill()),
					Height:       core.Pt(6),
					CornerRadius: 3,
					Background:   c,
				}
			},
		}},
	}
}

// percentSuffix 返回「 42%」这种后缀（没有百分比就空着）。
func percentSuffix(p *float64) string {
	if p == nil {
		return ""
	}
	return fmt.Sprintf(" %d%%", int(*p))
}

// weightsText 是「权重」这一行的摘要。
func (u *ui) weightsText(w WeightsStatus) string {
	switch w.State {
	case "ready":
		if w.DownloadedBytes == 0 {
			return "无需权重"
		}
		return "已就绪 · " + fmtBytes(w.DownloadedBytes)
	case "downloading":
		return "下载中 · " + u.bytesPair(w)
	case "partial":
		return "未下完 · " + u.bytesPair(w)
	default:
		if w.TotalBytes > 0 {
			return "未下载 · 约 " + fmtBytes(w.TotalBytes)
		}
		return "未下载"
	}
}

// bytesPair 是「12/24 文件 · 1.2 GiB / 2.8 GiB · 42%」。
func (u *ui) bytesPair(w WeightsStatus) string {
	parts := make([]string, 0, 4)
	if w.FilesTotal > 0 {
		parts = append(parts, fmt.Sprintf("%d/%d 文件", w.FilesDone, w.FilesTotal))
	}
	out := fmtBytes(w.DownloadedBytes)
	if w.TotalBytes > 0 {
		out += " / " + fmtBytes(w.TotalBytes)
	}
	parts = append(parts, out)
	if w.Percent != nil {
		parts = append(parts, fmt.Sprintf("%.0f%%", *w.Percent))
	}
	return strings.Join(parts, " · ")
}

// currentFile 是「正在下 model-00001-of-00002.safetensors · 1.2 / 2.8 GiB · 42%」。
func (u *ui) currentFile(w WeightsStatus) string {
	if w.File == nil || *w.File == "" {
		return ""
	}
	parts := []string{*w.File}
	if w.FileTotalBytes > 0 {
		parts = append(parts, fmtBytes(w.FileBytes)+" / "+fmtBytes(w.FileTotalBytes))
	} else if w.FileBytes > 0 {
		parts = append(parts, fmtBytes(w.FileBytes))
	}
	if w.FileTotalBytes > 0 {
		parts = append(parts, fmt.Sprintf("%.0f%%", float64(w.FileBytes)/float64(w.FileTotalBytes)*100))
	}
	return strings.Join(parts, " · ")
}

// navItem 是左栏的一颗导航：图标 + 名称 + 一行说明。
func (u *ui) navItem(id, label, hint string, svg *core.SVG) core.Node {
	active := func() bool { return u.page.Get() == id }
	tint := func() core.Color {
		if active() {
			return u.pal().Accent
		}
		return u.pal().TextMuted
	}
	return base.Button{
		TestID:   "nav-" + id,
		Selected: active,
		OnPress:  func(core.PressEvent) { u.page.Set(id) },
		StyleFunc: func() core.Style {
			p := u.pal()
			s := core.Style{
				Direction:    core.Row,
				AlignItems:   core.AlignCenter,
				Gap:          10,
				Padding:      core.Symmetric(7, 10),
				CornerRadius: 8,
				Hover:        &core.Style{Background: p.SurfaceHover},
			}
			if active() {
				s.Background = p.Accent.Faded(0.16)
			}
			return s
		},
		Children: []core.Node{
			core.Icon{SVG: svg, StyleFunc: func() core.Style {
				return core.Style{Width: core.Pt(16), Height: core.Pt(16), Color: tint()}
			}},
			core.View{Style: core.Style{Gap: 1}, Children: []core.Node{
				core.Text{ContentFunc: fixed(label), StyleFunc: func() core.Style {
					return core.Style{FontSize: 14, Color: tint(), FontWeight: core.FontWeightMedium}
				}},
				core.Text{ContentFunc: fixed(hint), StyleFunc: func() core.Style {
					return core.Style{FontSize: 11, Color: u.pal().TextMuted}
				}},
			}},
		},
	}
}

// ---------------------------------------------------------------- 语义色

func (u *ui) toneNeutral() core.Color { return u.pal().TextMuted }

// stateTone 把模型状态映射成颜色。
func (u *ui) stateTone(state string) colorFn {
	return func() core.Color {
		p := u.pal()
		switch state {
		case "running":
			return p.Success
		case "ready":
			return p.Accent
		case "preparing":
			return p.Warning
		case "error":
			return p.Danger
		default:
			return p.TextMuted
		}
	}
}

func (u *ui) levelTone(level string) colorFn {
	return func() core.Color {
		p := u.pal()
		l := strings.ToLower(level)
		switch {
		case l == "error":
			return p.Danger
		case strings.HasPrefix(l, "warn"):
			return p.Warning
		case l == "progress" || l == "status":
			return p.Accent
		case l == "env":
			return p.Success
		default:
			return p.TextMuted
		}
	}
}

// ---------------------------------------------------------------- 组合

// kv 是一行「标签：值」。
func (u *ui) kv(key string, value func() string) core.Node {
	return row(10,
		core.View{
			Style:    core.Style{Width: core.Pt(84)},
			Children: []core.Node{u.muted(fixed(key), 12)},
		},
		core.View{
			Style:    core.Style{FlexGrow: 1, FlexShrink: 1},
			Children: []core.Node{u.text(value, 12, func() core.Color { return u.pal().Text })},
		},
	)
}

// pageHeader 是每个页面的标题区。
func (u *ui) pageHeader(title, subtitle string, actions ...core.Node) core.Node {
	right := core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8}, Children: actions}
	return row(12,
		core.View{Style: core.Style{FlexGrow: 1, FlexShrink: 1, Gap: 2}, Children: []core.Node{
			u.strong(fixed(title), 20, func() core.Color { return u.pal().Text }),
			u.muted(fixed(subtitle), 12),
		}},
		right,
	)
}

// toastLifetime 是一条提示在右下角停多久。
const toastLifetime = 8 * time.Second

// toastText 返回当前要弹的提示（空 = 不弹）。
func (u *ui) toastText() (string, colorFn) {
	d := u.data()
	if d.toastAt == 0 {
		return "", nil
	}
	if time.Since(time.UnixMilli(int64(d.toastAt))) > toastLifetime {
		return "", nil
	}
	if d.err != "" {
		return d.err, func() core.Color { return u.pal().Danger }
	}
	if d.notice != "" {
		return d.notice, func() core.Color { return u.pal().Success }
	}
	return "", nil
}

// toast 是右下角浮起来的提示：不再占据页面布局，错误与成功都走它。
//
// 关闭按钮贴在消息右上角：绝对定位不占流，正文自己留出那一格。
func (u *ui) toast() core.Node {
	return core.Show{
		When: func() bool { text, _ := u.toastText(); return text != "" },
		Then: func(*core.Scope) core.Node {
			text, tone := u.toastText()
			return core.View{
				TestID: "toast",
				StyleFunc: func() core.Style {
					c := tone()
					return core.Style{
						Position:     core.Fixed,
						Right:        core.Pt(22),
						Bottom:       core.Pt(22),
						Width:        core.Pt(380),
						Padding:      core.Symmetric(10, 12),
						CornerRadius: 10,
						BorderWidth:  1,
						BorderColor:  c.Faded(0.45),
						Background:   u.pal().Surface,
					}
				},
				Children: []core.Node{
					core.View{
						// × 的位置让给关闭按钮，正文不到它下面去
						Style:    core.Style{Padding: core.Edges{Top: 0, Right: 22, Bottom: 0, Left: 0}},
						Children: []core.Node{u.text(fixed(text), 12, tone)},
					},
					core.View{
						// TestID 只为测试量位置：按钮本身的坐标是相对这个壳的
						TestID: "toast-close-corner",
						Style:  core.Style{Position: core.Absolute, Top: core.Pt(2), Right: core.Pt(2)},
						Children: []core.Node{u.closeButton(func() {
							u.post(func() { u.st.clearToast() })
						}, "toast-close")},
					},
				},
			}
		},
	}
}

// closeButton 是贴在角落的小 ×：比普通按钮小一圈，不抢消息的视线。
func (u *ui) closeButton(onPress func(), testID string) core.Node {
	return base.Button{
		TestID: testID,
		OnPress: func(core.PressEvent) {
			if onPress != nil {
				onPress()
			}
		},
		StyleFunc: func() core.Style {
			p := u.pal()
			return core.Style{
				Padding:      core.Symmetric(1, 6),
				CornerRadius: 6,
				Hover:        &core.Style{Background: p.SurfaceHover},
				Active:       &core.Style{Background: p.SurfacePressed},
			}
		},
		Children: []core.Node{core.Text{
			ContentFunc: fixed("×"),
			StyleFunc: func() core.Style {
				return core.Style{FontSize: 14, Color: u.pal().TextMuted, FontWeight: core.FontWeightMedium}
			},
		}},
	}
}

func joinOr(values []string, or string) string {
	if len(values) == 0 {
		return or
	}
	return strings.Join(values, " · ")
}

func fmtBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	f, i := float64(n), 0
	for f >= unit && i < len(units) {
		f /= unit
		i++
	}
	if f < 10 {
		return fmt.Sprintf("%.1f %s", f, units[i-1])
	}
	return fmt.Sprintf("%.0f %s", f, units[i-1])
}

// input 是平台原生输入框；value 用信号做受控绑定。
func (u *ui) input(value *core.Signal[string], placeholder string, multiline bool, minHeight core.Points, testID ...string) core.Node {
	id := ""
	if len(testID) > 0 {
		id = testID[0]
	}
	return base.Input{
		TestID:      id,
		Value:       value.Get,
		OnChange:    value.Set,
		Placeholder: placeholder,
		Multiline:   multiline,
		StyleFunc: func() core.Style {
			p := u.pal()
			return core.Style{
				Padding:      core.Symmetric(9, 11),
				CornerRadius: 9,
				BorderWidth:  1,
				BorderColor:  p.Border,
				Background:   p.Background,
				Color:        p.Text,
				FontSize:     14,
				MinHeight:    core.Pt(minHeight),
			}
		},
	}
}
