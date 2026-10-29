package main

import (
	"fmt"
	"strings"

	"github.com/oneo-me/nsgo/core"
)

func (u *ui) modelsPage() core.Node {
	list := core.Each(
		func() []ModelInfo { return u.data().models },
		func(m ModelInfo) string { return m.ID },
		func(_ *core.Scope, item func() ModelInfo, _ func() int) core.Node { return u.modelCard(item) },
	)
	body := core.Show{
		When: func() bool { return len(u.data().models) > 0 },
		Then: func(*core.Scope) core.Node { return scrollList([]core.Node{list}) },
		Else: func(*core.Scope) core.Node {
			return u.card(16,
				u.strong(fixed("还没有模型清单"), 15, func() core.Color { return u.pal().Text }),
				u.muted(fixed("后端起来后会自动读取 config/models.toml。"), 12),
			)
		},
	}
	return u.pageRoot("模型", "下载权重 → 启用模型 → 去「合成」说话；启用的模型可以同时有好几个",
		[]core.Node{u.button(fixed("刷新"), buttonQuiet, func() bool { return u.data().busy != "" }, u.refresh)},
		body,
	)
}

// modelCard 是一张模型卡：状态、来源、参数与操作。
// 每张卡只有一个动作按钮：没下完「下载」、下完了没启用「启用」、启用中「禁用」。
// installing 表示这个模型正在装依赖（还没到下载权重那一步）。
func (u *ui) installing(m ModelInfo) bool {
	return m.Runtime.State == "preparing" && m.Weights.State != "downloading"
}

func (u *ui) modelCard(item func() ModelInfo) core.Node {
	anyBusy := func() bool { return u.data().busy != "" }

	titles := func() []core.Node {
		return []core.Node{
			u.strong(func() string { return item().Name }, 17, func() core.Color { return u.pal().Text }),
			u.chip(func() string { return item().Engine }, u.toneNeutral),
			u.chip(func() string { return item().Runtime.State }, u.stateTone(item().Runtime.State)),
			core.View{Style: core.Style{FlexGrow: 1}},
			core.Show{
				When: func() bool { return item().Active },
				Then: func(*core.Scope) core.Node {
					return u.chip(fixed("已启用"), func() core.Color { return u.pal().Success })
				},
			},
		}
	}

	id := item().ID
	weights := func() WeightsStatus { return item().Weights }
	downloading := func() bool { return weights().State == "downloading" }

	// 只给一个按钮：权重没下完就「下载」，下完了「启用」，启用中「禁用」。
	action := core.Dynamic(func(*core.Scope) core.Node {
		w := weights()
		switch {
		case !w.Ready():
			return u.button(func() string {
				switch w.State {
				case "downloading":
					return "下载中…" + percentSuffix(w.Percent)
				case "partial":
					return "继续下载"
				default:
					return "下载"
				}
			}, buttonPrimary, func() bool { return anyBusy() || downloading() }, func() { u.prepareModel(id) }, "download-"+id)
		case item().Active:
			return u.button(fixed("禁用"), buttonQuiet, anyBusy, func() { u.deactivateModel(id) }, "disable-"+id)
		default:
			return u.button(fixed("启用"), buttonPrimary, anyBusy, func() { u.activateModel(id) }, "enable-"+id)
		}
	})

	return core.View{
		StyleFunc: func() core.Style {
			p := u.pal()
			s := core.Style{
				Padding:      core.All(16),
				Gap:          10,
				CornerRadius: 12,
				BorderWidth:  1,
				Background:   p.Surface,
				BorderColor:  p.Border,
			}
			if item().Active {
				s.BorderColor = p.Accent.Faded(0.55)
			}
			return s
		},
		Children: []core.Node{
			row(8, titles()...),
			u.muted(func() string { return item().Description }, 12),
			u.tagChips(func() []string { return item().Tags }),
			u.kv("仓库", func() string {
				m := item()
				if m.Repo == "" {
					return "（本地）"
				}
				return m.Repo
			}),
			u.kv("语言", func() string { return joinOr(item().Languages, "—") }),
			u.kv("音色", func() string { return fmt.Sprintf("%d 个 · %d Hz", len(item().Voices), item().SampleRate) }),
			u.kv("依赖", func() string { return joinOr(item().Extras, "无额外依赖") }),
			u.kv("权重", func() string { return u.weightsText(weights()) }),
			core.Show{
				When: func() bool {
					w := weights()
					return w.State == "downloading" || w.State == "partial" || u.installing(item())
				},
				Then: func(*core.Scope) core.Node {
					w := weights()
					return core.View{
						Style: core.Style{Gap: 4, Padding: core.Edges{Top: 2}},
						Children: []core.Node{
							// 装依赖阶段没有百分比，走不确定态动画（一样是它在动）
							u.progressBar(func() *float64 {
								if u.installing(item()) && w.State != "downloading" && w.State != "partial" {
									return nil
								}
								return w.Percent
							}(), "weights-bar-"+item().ID),
							// 第一行：文件数 + 总体积 + 总百分比（或下载速度、装依赖提示）
							u.muted(func() string {
								if u.installing(item()) && w.State != "downloading" && w.State != "partial" {
									msg := "正在装依赖…（第一次装 hf extras 会比较久）"
									if m := item().Runtime.Message; m != nil && *m != "" {
										msg = *m
									}
									if eta := elapsedSince(item().Runtime.UpdatedAt); eta != "" {
										msg += " · " + eta
									}
									return msg
								}
								if w.State == "partial" {
									return "下载没完成，点「继续下载」从断点接着下（已下载的不会重复下）。· " + u.bytesPair(w)
								}
								line := u.bytesPair(w)
								if m := w.Message; m != nil && *m != "" {
									line += " · " + *m
								}
								return line
							}, 11),
							// 第二行：当前文件名 + 它自己的体积与百分比
							core.Show{
								When: func() bool {
									w := weights()
									return w.State == "downloading" && u.currentFile(w) != ""
								},
								Then: func(*core.Scope) core.Node {
									return core.View{
										TestID: "weights-file-" + item().ID,
										Children: []core.Node{u.text(func() string {
											return u.currentFile(weights())
										}, 11, func() core.Color { return u.pal().Accent })},
									}
								},
							},
						},
					}
				},
			},
			core.Show{
				When: func() bool { return weights().State == "missing" && !u.installing(item()) },
				Then: func(*core.Scope) core.Node {
					return u.muted(fixed("权重还没下载，点「下载」会先装依赖再下载；下完才能启用。"), 11)
				},
			},
			u.kv("状态", func() string {
				m := item()
				parts := []string{}
				if m.Runtime.Message != nil && *m.Runtime.Message != "" {
					parts = append(parts, *m.Runtime.Message)
				}
				if m.Weights.Ready() {
					parts = append(parts, "权重就绪")
				}
				if m.Installed {
					parts = append(parts, "依赖已安装")
				}
				if m.RequiresGPU {
					parts = append(parts, "建议 GPU")
				}
				if len(parts) == 0 {
					return "尚未准备"
				}
				return strings.Join(parts, " · ")
			}),
			u.kv("Hub", u.hubLine(item)),
			core.Dynamic(func(*core.Scope) core.Node {
				m := item()
				if m.SizeHint == "" {
					return core.View{}
				}
				return u.muted(func() string { return "体积参考：" + m.SizeHint }, 11)
			}),
			core.Dynamic(func(*core.Scope) core.Node {
				voices := item().Runtime.Voices
				if len(voices) == 0 {
					return core.View{}
				}
				chips := make([]core.Node, 0, len(voices)+1)
				chips = append(chips, u.muted(fixed("可用音色"), 11))
				for _, v := range voices {
					name := v
					chips = append(chips, u.chip(fixed(name), func() core.Color { return u.pal().Accent }))
				}
				return row(6, chips...)
			}),
			core.View{Style: core.Style{Height: core.Pt(2)}},
			row(8, action),
		},
	}
}

// hubLine 描述 HuggingFace 探测结果。
func (u *ui) hubLine(item func() ModelInfo) func() string {
	return func() string {
		m := item()
		if m.Hub == nil {
			return "未探测"
		}
		h := m.Hub
		if h.Error != nil && *h.Error != "" {
			return "探测失败 · " + *h.Error
		}
		if !h.Reachable {
			return "不可达 · " + h.Endpoint
		}
		parts := []string{fmt.Sprintf("下载 %d", h.Downloads)}
		if h.TotalBytes > 0 {
			parts = append(parts, fmtBytes(h.TotalBytes))
		}
		if h.LibraryName != nil && *h.LibraryName != "" {
			parts = append(parts, *h.LibraryName)
		}
		if h.Gated {
			parts = append(parts, "需授权")
		}
		return strings.Join(parts, " · ")
	}
}
