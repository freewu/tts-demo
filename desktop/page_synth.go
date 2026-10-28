package main

import (
	"fmt"

	"github.com/oneo-me/nsgo/base"
	"github.com/oneo-me/nsgo/core"
)

func (u *ui) synthPage() core.Node {
	body := scrollList([]core.Node{
		u.modelPicker(),
		u.synthForm(),
		u.resultCard(),
	})
	return u.pageRoot("合成", "选模型、挑音色、写一段话，然后播放", nil, body)
}

// modelPicker 是模型选择条。
func (u *ui) modelPicker() core.Node {
	return u.card(14,
		row(8,
			u.strong(fixed("模型"), 14, func() core.Color { return u.pal().Text }),
			u.muted(fixed("点击切换当前使用的模型（权重没下完的模型不能选，先去「模型」页准备）"), 11),
		),
		core.Each(
			func() []ModelInfo { return u.data().models },
			func(m ModelInfo) string { return m.ID },
			func(_ *core.Scope, item func() ModelInfo, _ func() int) core.Node {
				selected := func() bool { return u.model.Get() == item().ID }
				// 权重没下完的模型不许选：选了也是个必然失败的请求
				usable := func() bool { return item().Weights.Ready() }
				return base.Button{
					Selected: selected,
					Label:    item().Name,
					TestID:   "pick-" + item().ID,
					Disabled: func() bool { return !usable() },
					OnPress:  func(core.PressEvent) { u.pickVoiceFor(item().ID) },
					StyleFunc: func() core.Style {
						p := u.pal()
						s := core.Style{
							Padding:      core.Symmetric(6, 12),
							CornerRadius: 999,
							BorderWidth:  1,
							BorderColor:  p.Border,
							Background:   p.Background,
							Hover:        &core.Style{Background: p.SurfaceHover},
						}
						if selected() {
							s.BorderColor = p.Accent
							s.Background = p.Accent.Faded(0.14)
						}
						if !usable() {
							s.Opacity = core.Alpha(0.45)
						}
						return s
					},
					Children: []core.Node{core.Text{
						ContentFunc: func() string {
							if usable() {
								return item().Name
							}
							return item().Name + "（未就绪）"
						},
						StyleFunc: func() core.Style {
							c := u.pal().Text
							if selected() {
								c = u.pal().Accent
							}
							return core.Style{FontSize: 13, Color: c, FontWeight: core.FontWeightMedium}
						},
					}},
				}
			},
		),
	)
}

// selectedReady 当前选中的模型权重是否就绪（能不能拿来合成）。
func (u *ui) selectedReady() bool {
	id := u.model.Get()
	if id == "" {
		// 还没拿到模型列表（后端没连上）：别提前禁用，让请求把真正的错报出来
		return true
	}
	m, ok := u.modelByID(id)
	return !ok || m.Weights.Ready()
}

// pickVoiceFor 切模型时顺手把音色重置成该模型的第一个。
func (u *ui) pickVoiceFor(id string) {
	u.model.Set(id)
	u.voice.Set("")
	for _, m := range u.st.models {
		if m.ID != id {
			continue
		}
		voices := m.Runtime.Voices
		if len(voices) == 0 {
			for _, v := range m.Voices {
				voices = append(voices, v.ID)
			}
		}
		if len(voices) > 0 {
			u.voice.Set(voices[0])
		}
	}
}

// voicesOf 返回当前模型的音色 id 列表。
func (u *ui) voicesOf() []string {
	// 读一下 rev，模型列表晚到时列表也能刷新。
	u.rev.Get()
	id := u.model.Get()
	for _, m := range u.st.models {
		if m.ID != id {
			continue
		}
		if len(m.Runtime.Voices) > 0 {
			return m.Runtime.Voices
		}
		out := make([]string, 0, len(m.Voices))
		for _, v := range m.Voices {
			out = append(out, v.ID)
		}
		return out
	}
	return nil
}

func (u *ui) synthForm() core.Node {
	voiceChips := core.Show{
		When: func() bool { return len(u.voicesOf()) > 0 },
		Then: func(*core.Scope) core.Node {
			chips := make([]core.Node, 0, 6)
			chips = append(chips, u.muted(fixed("音色"), 12))
			for _, id := range u.voicesOf() {
				name := id
				selected := func() bool { return u.voice.Get() == name }
				chips = append(chips, base.Button{
					Selected: selected,
					OnPress:  func(core.PressEvent) { u.voice.Set(name) },
					StyleFunc: func() core.Style {
						p := u.pal()
						s := core.Style{
							Padding:      core.Symmetric(4, 10),
							CornerRadius: 7,
							BorderWidth:  1,
							BorderColor:  p.Border,
							Background:   p.Background,
							Hover:        &core.Style{Background: p.SurfaceHover},
						}
						if selected() {
							s.BorderColor = p.Accent
							s.Background = p.Accent.Faded(0.14)
						}
						return s
					},
					Children: []core.Node{core.Text{
						ContentFunc: fixed(name),
						StyleFunc: func() core.Style {
							c := u.pal().TextMuted
							if selected() {
								c = u.pal().Accent
							}
							return core.Style{FontSize: 12, Color: c}
						},
					}},
				})
			}
			return row(6, chips...)
		},
	}

	speed := row(6,
		u.muted(fixed("语速"), 12),
		u.button(fixed("−"), buttonQuiet, func() bool { return u.speed.Get() <= 0.5 }, func() {
			u.speed.Set(max(0.5, u.speed.Get()-0.1))
		}),
		u.text(func() string { return fmt.Sprintf("%.1fx", u.speed.Get()) }, 13, func() core.Color { return u.pal().Text }),
		u.button(fixed("+"), buttonQuiet, func() bool { return u.speed.Get() >= 2 }, func() {
			u.speed.Set(min(2, u.speed.Get()+0.1))
		}),
	)

	return u.card(16,
		row(8,
			u.strong(fixed("文本"), 14, func() core.Color { return u.pal().Text }),
			u.muted(fixed("先挑音色，再决定要不要调语速"), 11),
			core.View{Style: core.Style{FlexGrow: 1}},
			u.button(fixed("填入示例"), buttonQuiet, nil, func() {
				u.draft.Set("你好，这是一段用 TTS Manager 合成的示例语音。")
			}, "synth-sample"),
		),
		u.input(u.draft, "输入要合成的文本…", true, 120),
		voiceChips,
		row(14,
			speed,
			core.View{Style: core.Style{FlexGrow: 1}},
			u.button(fixed("合成并试听"), buttonPrimary, func() bool {
				// 权重没就绪的模型点了也是 409，直接禁用
				return u.data().busy != "" || !u.selectedReady()
			}, func() {
				u.synthesize()
			}, "synth-run"),
		),
	)
}

func (u *ui) resultCard() core.Node {
	return core.Show{
		When: func() bool { return u.data().result != nil },
		Then: func(*core.Scope) core.Node {
			result := func() *SynthResult { return u.data().result }
			return u.card(16,
				row(8,
					u.strong(fixed("最近一次合成"), 14, func() core.Color { return u.pal().Text }),
					core.View{Style: core.Style{FlexGrow: 1}},
					u.button(fixed("播放"), buttonPrimary, nil, u.play),
				),
				u.kv("模型", func() string {
					if r := result(); r != nil {
						return r.Model
					}
					return "—"
				}),
				u.kv("音色", func() string {
					r := result()
					if r == nil || r.Voice == nil || *r.Voice == "" {
						return "默认"
					}
					return *r.Voice
				}),
				u.kv("参数", func() string {
					r := result()
					if r == nil {
						return "—"
					}
					return fmt.Sprintf("%d Hz · %.2f 秒", r.SampleRate, float64(r.DurationMS)/1000)
				}),
				u.kv("文件", func() string {
					if r := result(); r != nil {
						return r.AudioPath
					}
					return "—"
				}),
			)
		},
	}
}
