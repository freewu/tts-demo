package main

import (
	"fmt"
	"strings"

	"github.com/oneo-me/nsgo/base"
	"github.com/oneo-me/nsgo/core"
)

func (u *ui) modelsPage() core.Node {
	filter := func() string { return u.modelFilter() }
	visible := func() []ModelInfo { return filterModels(u.data().models, filter()) }

	list := core.Each(
		visible,
		func(m ModelInfo) string { return m.ID },
		func(_ *core.Scope, item func() ModelInfo, _ func() int) core.Node { return u.modelCard(item) },
	)
	body := core.Show{
		When: func() bool { return len(u.data().models) > 0 },
		Then: func(*core.Scope) core.Node {
			return scrollList([]core.Node{
				core.Show{
					// 筛选到空：“筛没了”跟“清单是空的”不是一回事，得说清楚
					When: func() bool { return len(visible()) == 0 },
					Then: func(*core.Scope) core.Node {
						return u.card(16,
							u.strong(func() string { return "没有「" + filterLabel(filter()) + "」的模型" }, 15, func() core.Color { return u.pal().Text }),
							u.muted(fixed("换个筛选条件看看，模型一个都没少。"), 12),
						)
					},
					Else: func(*core.Scope) core.Node { return list },
				},
			})
		},
		Else: func(*core.Scope) core.Node {
			return u.card(16,
				u.strong(fixed("还没有模型清单"), 15, func() core.Color { return u.pal().Text }),
				u.muted(fixed("后端起来后会自动读取 config/models.toml。"), 12),
			)
		},
	}
	return u.pageRoot("模型", "下载权重 → 启用模型 → 去「合成」说话；启用的模型可以同时有好几个",
		[]core.Node{u.button(fixed("刷新"), buttonQuiet, func() bool { return u.data().busy != "" }, u.refresh)},
		u.modelFilters(),
		body,
	)
}

// modelFilters 是模型列表上方那行筛选胶囊 + 数量。
//
// 模型一多，「哪个启用了 / 哪个还没下 / 哪个本机跑不了」逐张卡片翻太慢；
// 每颗胶囊上带着当前的数量，一眼就能看出清单的构成。
func (u *ui) modelFilters() core.Node {
	ids := []string{filterAll, filterActive, filterReady, filterMissing, filterBlocked, filterClone}
	chips := make([]core.Node, 0, len(ids))
	for _, id := range ids {
		chips = append(chips, u.filterChip(id))
	}
	return core.View{Style: core.Style{Gap: 8}, Children: []core.Node{
		core.View{
			Style:    core.Style{Direction: core.Row, Wrap: core.Wrap, Gap: 6, AlignItems: core.AlignCenter},
			Children: chips,
		},
		u.muted(func() string {
			total := len(u.data().models)
			if u.modelFilter() == filterAll {
				return fmt.Sprintf("共 %d 个模型", total)
			}
			return fmt.Sprintf("%s · 显示 %d / 共 %d 个模型", filterLabel(u.modelFilter()), len(filterModels(u.data().models, u.modelFilter())), total)
		}, 11),
	}}
}

// filterChip 是一颗可点的筛选胶囊，右边带着这个维度下的模型数量。
func (u *ui) filterChip(id string) core.Node {
	selected := func() bool { return u.modelFilter() == id }
	count := func() int {
		all := u.data().models
		if id == filterAll {
			return len(all)
		}
		return len(filterModels(all, id))
	}
	return base.Button{
		TestID:   "filter-" + id,
		Selected: selected,
		OnPress:  func(core.PressEvent) { u.filter.Set(id) },
		StyleFunc: func() core.Style {
			p := u.pal()
			s := core.Style{
				Padding:      core.Symmetric(3, 10),
				CornerRadius: 8,
				BorderWidth:  1,
				Background:   p.Surface,
				BorderColor:  p.Border,
				Hover:        &core.Style{Background: p.SurfaceHover},
			}
			if selected() {
				s.Background = p.Accent.Faded(0.16)
				s.BorderColor = p.Accent.Faded(0.5)
			}
			return s
		},
		Children: []core.Node{core.Text{
			ContentFunc: func() string { return fmt.Sprintf("%s %d", filterLabel(id), count()) },
			StyleFunc: func() core.Style {
				c := u.pal().TextMuted
				if selected() {
					c = u.pal().Accent
				}
				return core.Style{FontSize: 12, Color: c, FontWeight: core.FontWeightMedium}
			},
		}},
	}
}

// modelCard 是一张模型卡：状态、来源、参数与操作。
// 每张卡只有一个动作按钮：没下完「下载」、下完了没启用「启用」、启用中「禁用」。
// installing 表示这个模型正在装依赖（还没到下载权重那一步）。
func (u *ui) installing(m ModelInfo) bool {
	return m.Runtime.State == "preparing" && m.Weights.State != "downloading"
}

func (u *ui) modelCard(item func() ModelInfo) core.Node {
	anyBusy := func() bool { return u.data().busy != "" }
	// 本机跑不了的（比如需要 GPU 但没检测到 CUDA）：按钮一律禁用，并把原因写在卡里
	blocked := func() bool { return item().BlockedReason != "" }

	titles := func() []core.Node {
		return []core.Node{
			u.strong(func() string { return item().Name }, 17, func() core.Color { return u.pal().Text }),
			u.chip(func() string { return item().Engine }, u.toneNeutral),
			u.chip(func() string { return item().Runtime.State }, u.stateTone(item().Runtime.State)),
			core.View{Style: core.Style{FlexGrow: 1}},
			core.Show{
				When: blocked,
				Then: func(*core.Scope) core.Node {
					return u.chip(fixed("本机不可用"), func() core.Color { return u.pal().Danger })
				},
			},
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
			}, buttonPrimary, func() bool { return anyBusy() || downloading() || blocked() }, func() { u.prepareModel(id) }, "download-"+id)
		case item().Active:
			return u.button(fixed("禁用"), buttonQuiet, anyBusy, func() { u.deactivateModel(id) }, "disable-"+id)
		default:
			return u.button(fixed("启用"), buttonPrimary, func() bool { return anyBusy() || blocked() }, func() { u.activateModel(id) }, "enable-"+id)
		}
	})

	// 标题整块可点：点一下展开/收起详情（收起时只露三行，模型多了不用滚半天）
	head := base.Button{
		TestID:    "toggle-" + id,
		OnPress:   func(core.PressEvent) { u.toggleModel(id) },
		StyleFunc: func() core.Style { return core.Style{Gap: 2} },
		Children: []core.Node{
			row(8, titles()...),
			core.Text{
				ContentFunc: func() string { return item().Description },
				MaxLines:    map[bool]int{true: 0, false: 2}[u.modelOpen(id)],
				StyleFunc: func() core.Style {
					return core.Style{FontSize: 12, Color: u.pal().TextMuted, LineHeightMultiple: 1.35}
				},
			},
		},
	}
	// 收起时也要能看见「在下载」，否则像卡住了
	summary := core.Show{
		When: func() bool {
			w := weights()
			return !u.modelOpen(id) && (w.State == "downloading" || w.State == "partial" || u.installing(item()))
		},
		Then: func(*core.Scope) core.Node {
			w := weights()
			return core.View{
				Style: core.Style{Gap: 4},
				Children: []core.Node{
					u.progressBar(func() *float64 {
						if w.State == "downloading" || w.State == "partial" {
							return w.Percent
						}
						return nil
					}(), "weights-mini-"+id),
					u.muted(func() string {
						if w.State == "downloading" || w.State == "partial" {
							return u.bytesPair(w)
						}
						return "正在装依赖…"
					}, 11),
				},
			}
		},
	}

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
			// 头一行：左边标题（可点开），右边「详情/收起 + 动作按钮」，都在右上角
			row(10,
				fill(head),
				row(8,
					// 官网 / 项目页：清单里没写也会按 HF 仓库拼，两边都空才置灰
					u.button(fixed("官网"), buttonQuiet, func() bool { return item().Homepage == "" }, func() { u.openHomepage(item()) }, "homepage-"+id),
					// testID 跟着状态走：测试可以据此断言「现在到底是展开还是收起」
					core.Dynamic(func(*core.Scope) core.Node {
						if u.modelOpen(id) {
							return u.button(fixed("收起"), buttonQuiet, nil, func() { u.toggleModel(id) }, "collapse-"+id)
						}
						return u.button(fixed("详情"), buttonQuiet, nil, func() { u.toggleModel(id) }, "expand-"+id)
					}),
					action,
				),
			),
			summary,
			core.Show{
				When: blocked,
				Then: func(*core.Scope) core.Node {
					return u.muted(func() string { return "⚠ " + item().BlockedReason }, 12)
				},
			},
			core.Show{
				When: func() bool { return u.modelOpen(id) },
				Then: func(*core.Scope) core.Node {
					return core.View{Style: core.Style{Gap: 10}, Children: []core.Node{
						u.tagChips(func() []string { return item().Tags }),
						u.kv("官网", func() string {
							if home := item().Homepage; home != "" {
								return home
							}
							return "（这个模型没有官网地址）"
						}),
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
												msg := "正在装依赖…（第一次装 torch 之类的 extras 会比较久）"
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
								if m.BlockedReason != "" {
									parts = append(parts, "本机没有 CUDA")
								} else {
									parts = append(parts, "需要 GPU")
								}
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
					}}
				},
			},
		},
	}
}

// openHomepage 用系统浏览器打开模型的官网 / 项目页。
func (u *ui) openHomepage(m ModelInfo) {
	if err := openURL(m.Homepage); err != nil {
		u.post(func() { u.st.fail(err.Error()) })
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
