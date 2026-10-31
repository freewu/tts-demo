package main

import (
	"fmt"
	"path/filepath"
	"strings"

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
//
// 启用状态是记在盘上的（`config/state.toml`），所以切了环境组以后可能出现
// 「已启用但本机不能用」的模型（另一个组的模型被互斥拦下）；这种不进下拉框，
// 免得选了才发现不能用。
func (u *ui) enabledModels() []ModelInfo {
	out := make([]ModelInfo, 0, len(u.st.models))
	for _, m := range u.data().models {
		if m.Active && m.BlockedReason == "" {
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

// modelPicker 是一个就地展开的下拉框：只列「已启用」的模型，选中的立刻生效。
//
// 不用 base.Menu 的弹出层：菜单的弹出是设备浮层，窗口小/滚动容器里
// 很容易被裁剪或点不开；就地展开在任何尺寸下都能看到全部选项。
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
		arrow := "▾"
		if u.pickOpen.Get() {
			arrow = "▴"
		}
		return m.Name + "  " + arrow
	}

	options := core.Show{
		When: func() bool { return u.pickOpen.Get() && len(u.enabledModels()) > 0 },
		Then: func(*core.Scope) core.Node {
			rows := make([]core.Node, 0, len(u.enabledModels()))
			for _, m := range u.enabledModels() {
				id, name, repo := m.ID, m.Name, m.Repo
				voices := len(m.Runtime.Voices)
				if voices == 0 {
					voices = len(m.Voices)
				}
				selected := func() bool { return u.model.Get() == id }
				rows = append(rows, base.Button{
					TestID:   "pick-" + id,
					Selected: selected,
					OnPress: func(core.PressEvent) {
						u.selectModel(id)
						u.pickOpen.Set(false)
					},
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
						if selected() {
							s.Background = p.Accent.Faded(0.16)
						}
						return s
					},
					Children: []core.Node{
						core.View{Style: core.Style{FlexGrow: 1, FlexShrink: 1, Gap: 2}, Children: []core.Node{
							core.Text{ContentFunc: fixed(name), StyleFunc: func() core.Style {
								c := u.pal().Text
								if selected() {
									c = u.pal().Accent
								}
								return core.Style{FontSize: 13, Color: c, FontWeight: core.FontWeightMedium}
							}},
							core.Text{ContentFunc: fixed(mutedLine(repo, voices)), StyleFunc: func() core.Style {
								return core.Style{FontSize: 11, Color: u.pal().TextMuted}
							}},
						}},
						core.Show{
							When: selected,
							Then: func(*core.Scope) core.Node {
								return u.chip(fixed("使用中"), func() core.Color { return u.pal().Accent })
							},
						},
					},
				})
			}
			return core.View{
				StyleFunc: func() core.Style {
					p := u.pal()
					return core.Style{
						Gap:          2,
						Padding:      core.All(6),
						CornerRadius: 9,
						BorderWidth:  1,
						BorderColor:  p.Border,
						Background:   p.Background,
					}
				},
				Children: rows,
			}
		},
	}

	return u.card(14,
		row(8,
			u.strong(fixed("模型"), 14, func() core.Color { return u.pal().Text }),
			u.muted(fixed("只有「已启用」的模型会出现在这里；去「模型」页下载/启用/禁用"), 11),
		),
		core.Show{
			When: func() bool { return len(u.enabledModels()) > 0 },
			Then: func(*core.Scope) core.Node {
				return base.Button{
					TestID:  "synth-model",
					OnPress: func(core.PressEvent) { u.pickOpen.Set(!u.pickOpen.Get()) },
					StyleFunc: func() core.Style {
						p := u.pal()
						return core.Style{
							Direction:    core.Row,
							AlignItems:   core.AlignCenter,
							Padding:      core.Symmetric(7, 12),
							CornerRadius: 9,
							BorderWidth:  1,
							Background:   p.Surface,
							BorderColor:  p.Border,
							Hover:        &core.Style{Background: p.SurfaceHover},
						}
					},
					Children: []core.Node{core.Text{
						ContentFunc: label,
						StyleFunc: func() core.Style {
							return core.Style{FontSize: 13, Color: u.pal().Text, FontWeight: core.FontWeightMedium}
						},
					}},
				}
			},
			Else: func(*core.Scope) core.Node {
				return row(10,
					u.muted(fixed("一个都没启用：先去「模型」页点「启用」（权重没下完就先「下载」）。"), 12),
					u.button(fixed("去模型页"), buttonPrimary, nil, func() { u.page.Set("models") }, "synth-goto-models"),
				)
			},
		},
		options,
	)
}

// mutedLine 是下拉项的第二行：仓库 + 音色数。
func mutedLine(repo string, voices int) string {
	parts := []string{}
	if repo != "" {
		parts = append(parts, repo)
	} else {
		parts = append(parts, "本地 / 在线")
	}
	if voices > 0 {
		parts = append(parts, fmt.Sprintf("%d 个音色", voices))
	}
	return strings.Join(parts, " · ")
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

// voiceIDs 是模型的音色 id 列表：worker 报上来的优先，其次清单里写的。
func voiceIDs(m ModelInfo) []string {
	if len(m.Runtime.Voices) > 0 {
		return m.Runtime.Voices
	}
	out := make([]string, 0, len(m.Voices))
	for _, v := range m.Voices {
		out = append(out, v.ID)
	}
	return out
}

// voicesOf 返回当前模型的音色 id 列表。
func (u *ui) voicesOf() []string {
	// 读一下 rev，模型列表晚到时列表也能刷新。
	u.rev.Get()
	if m, ok := u.modelByID(u.model.Get()); ok {
		return voiceIDs(m)
	}
	return nil
}

// selectModel 切模型：音色必须跟着落到新模型的第一个。
// 留着旧模型的音色名去合成，后端不认，听起来就跟没换模型一样。
func (u *ui) selectModel(id string) {
	u.model.Set(id)
	u.voice.Set(u.firstVoiceOf(id))
}

// firstVoiceOf 返回某个模型的第一个音色（这个模型没有音色时是空串）。
func (u *ui) firstVoiceOf(id string) string {
	m, ok := u.modelByID(id)
	if !ok {
		return ""
	}
	if voices := voiceIDs(m); len(voices) > 0 {
		return voices[0]
	}
	return ""
}

// clampVoice 让音色跟当前模型对得上：空串、或者不在当前模型的列表里，就落回第一个。
//
// 启动时（音色还是空集）、模型列表刷新、worker 报上新音色都走这里：
// 之前只有在合成页的下拉里切模型才会重算音色，别处换掉模型（重启恢复、
// 列表刷新后落到另一个）音色就还是旧的，看着像模型没生效。
func (u *ui) clampVoice() {
	cur := u.voice.Get()
	voices := u.voicesOf()
	if len(voices) == 0 {
		if cur != "" {
			u.voice.Set("")
		}
		return
	}
	for _, id := range voices {
		if id == cur {
			return
		}
	}
	u.voice.Set(voices[0])
}

// cloneChips 是参考音频库的横向列表：点一下就用这条克隆音色，右边带个删除。
//
// 用 core.Each（而不是把列表算完拼成静态节点）：导入/删除之后列表会变，
// Each 才会按 key 递增地更新，否则一进页面就把当时的库"冻"在界面上了。
func (u *ui) cloneChips() core.Node {
	chips := core.Each(
		func() []VoiceFile { return u.data().clones },
		func(v VoiceFile) string { return v.ID },
		func(_ *core.Scope, item func() VoiceFile, _ func() int) core.Node {
			picked := func() bool { return u.refAudio.Get() == item().ID }
			name := func() string {
				label := item().Name
				if v := item().DurationMS; v > 0 {
					label += fmt.Sprintf("（%.1fs）", float64(v)/1000)
				}
				return label
			}
			return core.View{
				Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 6},
				Children: []core.Node{
					base.Button{
						TestID:   "clone-" + item().ID,
						Selected: picked,
						OnPress: func(core.PressEvent) {
							if picked() {
								u.pickRef("")
								return
							}
							u.pickRef(item().ID)
						},
						StyleFunc: func() core.Style {
							p := u.pal()
							style := core.Style{
								Padding:      core.Symmetric(4, 10),
								CornerRadius: 7,
								BorderWidth:  1,
								BorderColor:  p.Border,
								Background:   p.Background,
								Hover:        &core.Style{Background: p.SurfaceHover},
							}
							if picked() {
								style.BorderColor = p.Accent
								style.Background = p.Accent.Faded(0.14)
							}
							return style
						},
						Children: []core.Node{core.Text{
							ContentFunc: name,
							StyleFunc: func() core.Style {
								c := u.pal().TextMuted
								if picked() {
									c = u.pal().Accent
								}
								return core.Style{FontSize: 12, Color: c}
							},
						}},
					},
					base.Button{
						TestID:  "clone-play-" + item().ID,
						OnPress: func(core.PressEvent) { u.playVoice(item().ID) },
						StyleFunc: func() core.Style {
							playing := u.data().playing == filepath.Join(u.data().cloneAt, item().ID)
							style := core.Style{
								Padding:      core.Symmetric(4, 7),
								CornerRadius: 7,
								BorderWidth:  1,
								BorderColor:  u.pal().Border,
								Hover:        &core.Style{Background: u.pal().SurfaceHover},
							}
							if playing {
								style.BorderColor = u.pal().Accent
								style.Background = u.pal().Accent.Faded(0.14)
							}
							return style
						},
						Children: []core.Node{core.Text{
							ContentFunc: func() string {
								if u.data().playing == filepath.Join(u.data().cloneAt, item().ID) {
									return "■"
								}
								return "▶"
							},
							StyleFunc: func() core.Style {
								c := u.pal().TextMuted
								if u.data().playing == filepath.Join(u.data().cloneAt, item().ID) {
									c = u.pal().Accent
								}
								return core.Style{FontSize: 12, Color: c}
							},
						}},
					},
					base.Button{
						TestID:  "clone-del-" + item().ID,
						OnPress: func(core.PressEvent) { u.deleteClone(item().ID) },
						StyleFunc: func() core.Style {
							return core.Style{
								Padding:      core.Symmetric(4, 7),
								CornerRadius: 7,
								BorderWidth:  1,
								BorderColor:  u.pal().Border,
								Hover:        &core.Style{Background: u.pal().SurfaceHover},
							}
						},
						Children: []core.Node{core.Text{
							ContentFunc: fixed("×"),
							StyleFunc: func() core.Style {
								return core.Style{FontSize: 12, Color: u.pal().Danger}
							},
						}},
					},
				},
			}
		},
	)
	return core.View{
		Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 6, Wrap: core.Wrap},
		Children: []core.Node{
			core.Show{
				When: func() bool { return len(u.data().clones) > 0 },
				Then: func(*core.Scope) core.Node { return u.muted(fixed("已导入"), 12) },
			},
			core.Show{
				When: func() bool { return len(u.data().clones) == 0 },
				Then: func(*core.Scope) core.Node {
					return u.muted(fixed("参考音频库还是空的：下面填个路径导入一段 wav。"), 11)
				},
			},
			chips,
		},
	}
}

func (u *ui) synthForm() core.Node {
	voiceChips := core.Show{
		When: func() bool { return len(u.voicesOf()) > 0 },
		Then: func(*core.Scope) core.Node {
			// 音色列表跟着模型走，必须用 core.Each：Show 只在条件翻转时重建，
			// 换模型时条件一直为真，拼成静态节点的话列表就“冻”在旧模型上了。
			chips := core.Each(
				u.voicesOf,
				func(id string) string { return id },
				func(_ *core.Scope, item func() string, _ func() int) core.Node {
					name := func() string { return item() }
					selected := func() bool { return u.voice.Get() == name() }
					return base.Button{
						Selected: selected,
						OnPress:  func(core.PressEvent) { u.voice.Set(name()) },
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
							ContentFunc: name,
							StyleFunc: func() core.Style {
								c := u.pal().TextMuted
								if selected() {
									c = u.pal().Accent
								}
								return core.Style{FontSize: 12, Color: c}
							},
						}},
					}
				})
			return row(6, append([]core.Node{u.muted(fixed("音色"), 12)}, chips)...)
		},
	}

	// 克隆音色：只有清单里 clone = true 的模型才露出这块
	clone := core.Show{
		When: func() bool {
			m, ok := u.modelByIDIn(u.enabledModels(), u.model.Get())
			return ok && m.Clone
		},
		Then: func(*core.Scope) core.Node {
			return core.View{
				Style: core.Style{Gap: 8},
				Children: []core.Node{
					row(8,
						u.muted(fixed("克隆音色"), 12),
						u.muted(func() string {
							if id := u.refAudio.Get(); id != "" {
								return "正在用：" + u.cloneName(id)
							}
							return "上传一段 3~15 秒的参考音频，就能复制那个人的音色"
						}, 11),
						core.View{Style: core.Style{FlexGrow: 1}},
						u.button(fixed("不用克隆"), buttonQuiet, func() bool {
							return u.refAudio.Get() == ""
						}, func() { u.stopVoice(); u.pickRef("") }, "clone-clear"),
					),
					u.cloneChips(),
					row(6,
						core.View{
							Style:    core.Style{FlexGrow: 1},
							Children: []core.Node{u.input(u.clonePath, "音频文件的完整路径（例如 D:/ref.wav），或点右边的「选择音频文件…」", false, 0, "clone-path")},
						},
						// 录音只有 Windows 壳实现（MCI 的 waveaudio），别的平台不露出
						core.Show{
							When: audioSupported,
							Then: func(*core.Scope) core.Node {
								return u.button(func() string {
									if isRecording() {
										return "■ 停止录音" + u.recClock()
									}
									return "● 录制声音"
								}, buttonRec, nil, u.recordToggle, "clone-record")
							},
						},
						u.button(func() string {
							if u.picking.Get() {
								return "选择中…"
							}
							return "选择音频文件…"
						}, buttonPrimary, func() bool { return u.picking.Get() }, u.pickClone, "clone-pick"),
						u.button(fixed("导入路径"), buttonQuiet, nil, u.importClone, "clone-import"),
						u.button(fixed("打开目录"), buttonQuiet, func() bool {
							return u.data().cloneAt == ""
						}, func() {
							if dir := u.data().cloneAt; dir != "" {
								if err := openPath(dir); err != nil {
									u.post(func() { u.st.fail(err.Error()) })
								}
							}
						}, "clone-open-dir"),
					),
					core.Show{
						When: func() bool { return u.refAudio.Get() != "" },
						Then: func(*core.Scope) core.Node {
							return u.input(u.refText, "参考文本（这段音频说的是什么；Breeze / Qwen3-TTS 克隆必填）", false, 0, "clone-ref-text")
						},
					},
					u.muted(func() string {
						dir := u.data().cloneAt
						if dir == "" {
							return "参考音频存在数据目录的 voices/ 里，所有能克隆的模型共用。"
						}
						return "参考音频放在 " + dir + "：选中的文件不是 wav 时会先转成 wav 再入库。"
					}, 11),
				},
			}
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
		clone,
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
					u.muted(func() string {
						// 有任务就看任务自己的耗时（后端算的，最准），排队/建 worker 阶段回落到本地起始时间
						if ms := u.data().jobElapsed; ms > 0 {
							return elapsedMS(ms)
						}
						return elapsedSince(u.data().busySince)
					}, 11),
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
							u.post(func() { u.st.fail(err.Error()) })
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
