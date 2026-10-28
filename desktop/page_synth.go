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
		u.synthProgress(),
		u.resultCard(),
	})
	return u.pageRoot("合成", "在已启用的模型之间切换，挑音色、写一段话，然后播放", nil, body)
}

// enabledModels 只返回「已启用」的模型：合成页只在这几个之间切换。
func (u *ui) enabledModels() []ModelInfo {
	out := make([]ModelInfo, 0, len(u.st.models))
	for _, m := range u.data().models {
		if m.Active {
			out = append(out, m)
		}
	}
	return out
}

func (u *ui) modelByIDIn(list []ModelInfo, id string) (ModelInfo, bool) {
	for _, m := range list {
		if m.ID == id {
			return m, true
		}
	}
	return ModelInfo{}, false
}

// modelPicker 是一个下拉：只列「已启用」的模型，选中的立刻生效。
func (u *ui) modelPicker() core.Node {
	current := func() ModelInfo {
		if m, ok := u.modelByIDIn(u.enabledModels(), u.model.Get()); ok {
			return m
		}
		if list := u.enabledModels(); len(list) > 0 {
			return list[0]
		}
		return ModelInfo{}
	}
	label := func() string {
		m := current()
		if m.ID == "" {
			return "还没有启用的模型"
		}
		return m.Name + "  ▾"
	}

	return u.card(14,
		row(8,
			u.strong(fixed("模型"), 14, func() core.Color { return u.pal().Text }),
			u.muted(fixed("只有「已启用」的模型会出现在这里；去「模型」页下载/启用/禁用"), 11),
		),
		core.Show{
			When: func() bool { return len(u.enabledModels()) > 0 },
			Then: func(*core.Scope) core.Node {
				items := make([]core.Node, 0, len(u.enabledModels()))
				for _, m := range u.enabledModels() {
					id, name := m.ID, m.Name
					selected := func() bool { return u.model.Get() == id }
					items = append(items, base.MenuItem{
						TestID: "pick-" + id,
						Label:  name,
						OnSelect: func() {
							u.pickVoiceFor(id)
						},
						StyleFunc: func() core.Style {
							p := u.pal()
							s := core.Style{
								Padding:      core.Symmetric(7, 12),
								CornerRadius: 8,
								Hover:        &core.Style{Background: p.SurfaceHover},
							}
							if selected() {
								s.Background = p.Accent.Faded(0.16)
							}
							return s
						},
						Children: []core.Node{core.Text{
							ContentFunc: fixed(name),
							StyleFunc: func() core.Style {
								c := u.pal().Text
								if selected() {
									c = u.pal().Accent
								}
								return core.Style{FontSize: 13, Color: c}
							},
						}},
					})
				}
				return base.Menu{
					TestID:    "synth-model",
					Placement: core.PlaceBottom,
					// 触发器就是整块「下拉框」本身：Menu 的包装层负责响应点击，
					// 里面再嵌一个按钮会把点击吞掉（点不开）。
					StyleFunc: func() core.Style {
						p := u.pal()
						return core.Style{
							Padding:      core.Symmetric(7, 12),
							CornerRadius: 9,
							BorderWidth:  1,
							Background:   p.Surface,
							BorderColor:  p.Border,
							Hover:        &core.Style{Background: p.SurfaceHover},
						}
					},
					Trigger: core.Text{
						ContentFunc: label,
						StyleFunc: func() core.Style {
							return core.Style{FontSize: 13, Color: u.pal().Text, FontWeight: core.FontWeightMedium}
						},
					},
					PopupStyle: core.Style{
						Padding:      core.All(6),
						CornerRadius: 10,
						BorderWidth:  1,
						BorderColor:  u.pal().Border,
						Background:   u.pal().Surface,
						Gap:          2,
					},
					Children: items,
				}
			},
			Else: func(*core.Scope) core.Node {
				return row(10,
					u.muted(fixed("一个都没启用：先去「模型」页点「启用」（权重没下完就先「下载」）。"), 12),
					u.button(fixed("去模型页"), buttonPrimary, nil, func() { u.page.Set("models") }, "synth-goto-models"),
				)
			},
		},
	)
}

// selectedReady 当前选中的模型是不是「已启用」且权重就绪（能不能拿来合成）。
func (u *ui) selectedReady() bool {
	id := u.model.Get()
	if id == "" {
		// 还没拿到模型列表（后端没连上）：别提前禁用，让请求把真正的错报出来
		return true
	}
	m, ok := u.modelByID(id)
	if !ok {
		return true
	}
	return m.Active && m.Weights.Ready()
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
			u.button(func() string {
				if u.data().busy != "" {
					return "合成中…"
				}
				return "合成并试听"
			}, buttonPrimary, func() bool {
				// 权重没就绪 / 没启用的模型点了也是 409，直接禁用
				return u.data().busy != "" || !u.selectedReady()
			}, func() {
				u.synthesize()
			}, "synth-run"),
		),
	)
}

// synthProgress 是合成期间的进度条：请求没有百分比，走不确定态 + 已耗时。
func (u *ui) synthProgress() core.Node {
	return core.Show{
		When: func() bool { return u.data().busy != "" },
		Then: func(*core.Scope) core.Node {
			return u.card(14,
				row(8,
					u.strong(func() string { return u.data().busy }, 13, func() core.Color { return u.pal().Accent }),
					core.View{Style: core.Style{FlexGrow: 1}},
					u.muted(func() string { return elapsedSince(u.data().busySince) }, 11),
				),
				u.progressBar(nil, "synth-bar"),
				u.muted(fixed("模型在跑推理，第一次会久一点；完成后会自动出现在「生成记录」里。"), 11),
			)
		},
	}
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
					u.button(fixed("打开目录"), buttonQuiet, nil, func() {
						s := u.st.settings
						if s == nil {
							return
						}
						if err := openPath(s.DirPair.OutDir); err != nil {
							u.post(func() { u.st.err = err.Error() })
						}
					}, "synth-open-dir"),
					u.button(fixed("播放"), buttonPrimary, nil, u.play, "synth-play"),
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
