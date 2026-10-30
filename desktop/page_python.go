package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/oneo-me/nsgo/base"
	"github.com/oneo-me/nsgo/core"
)

func (u *ui) pythonPage() core.Node {
	body := scrollList([]core.Node{
		u.groupsCard(),
		u.envCard(),
		u.interpretersCard(),
		u.managedCard(),
		u.installCard(),
	})
	return u.pageRoot("Python 环境", "系统解释器直接用，也可以让应用自己下载一份放着",
		[]core.Node{
			u.button(fixed("重新扫描"), buttonQuiet, func() bool { return u.data().busy != "" }, func() {
				u.refreshPython(true)
			}),
		},
		body,
	)
}

// groupsCard 画环境组切换器：共享环境 + 各模型的专用环境。
//
// 依赖互相打架的模型（IndexTTS 2 要 torch 2.8 / python 3.11，breeze 要
// torch 2.9）各占一个 venv，同一时间只有一组能激活——切过去之后别的组的模型
// 会显示「不可用」，所以这个卡片要一直摆在最上面。
func (u *ui) groupsCard() core.Node {
	groups := func() []EnvGroup { return u.data().groups }
	busy := func() bool { return u.data().busy != "" }

	// 只有一个共享环境时不摆这块（普通用户别被「切换器」吓到）
	if len(groups()) < 2 {
		return row(0)
	}

	list := core.Each(
		groups,
		func(g EnvGroup) string { return g.Name },
		func(_ *core.Scope, item func() EnvGroup, _ func() int) core.Node {
			active := func() bool { return item().Active }
			return core.View{
				StyleFunc: func() core.Style {
					style := core.Style{
						Gap:          6,
						Padding:      core.Symmetric(10, 12),
						CornerRadius: 10,
						BorderWidth:  1,
						BorderColor:  u.pal().Border,
						Background:   u.pal().Surface,
					}
					if active() {
						style.BorderColor = u.pal().Accent.Faded(0.6)
						style.Background = u.pal().Accent.Faded(0.08)
					}
					return style
				},
				Children: []core.Node{
					row(8,
						u.strong(func() string { return item().Label }, 13, func() core.Color { return u.pal().Text }),
						core.Show{
							When: active,
							Then: func(*core.Scope) core.Node {
								return u.chip(fixed("已激活"), func() core.Color { return u.pal().Success })
							},
							Else: func(*core.Scope) core.Node {
								return u.button(fixed("用这组"), buttonQuiet, busy, func() {
									u.activateGroup(item().Name)
								}, groupTestID(item().Name))
							},
						},
						core.View{Style: core.Style{FlexGrow: 1}},
					),
					u.text(func() string {
						parts := []string{}
						if py := item().Python; py != "" {
							parts = append(parts, "python "+py)
						}
						if item().Created {
							parts = append(parts, "venv 已建")
						} else {
							parts = append(parts, "venv 未建")
						}
						parts = append(parts, item().VenvDir)
						return strings.Join(parts, " · ")
					}, 11, func() core.Color { return u.pal().TextMuted }),
					core.Show{
						When: func() bool { return item().Note != "" },
						Then: func(*core.Scope) core.Node {
							return u.text(func() string { return item().Note }, 11, func() core.Color { return u.pal().TextMuted })
						},
					},
					core.Show{
						When: func() bool { return item().Problem != "" },
						Then: func(*core.Scope) core.Node {
							return u.text(func() string { return item().Problem }, 11, func() core.Color { return u.pal().Warning })
						},
					},
				},
			}
		},
	)

	return u.card(16,
		row(8,
			u.strong(fixed("环境组"), 14, func() core.Color { return u.pal().Text }),
			u.text(fixed("依赖互相冲突的模型各用一个 venv，同一时间只能激活一组"), 11,
				func() core.Color { return u.pal().TextMuted }),
			core.View{Style: core.Style{FlexGrow: 1}},
		),
		list,
	)
}

// groupTestID 给每组一个稳定的测试 id（共享环境叫 shared）。
func groupTestID(name string) string {
	if name == "" {
		return "group-shared"
	}
	return "group-" + name
}

func (u *ui) envCard() core.Node {
	report := func() *PythonReport { return u.data().py }
	env := func() EnvStatus { return u.data().env }
	str := func(p *string) string {
		if p == nil || *p == "" {
			return "—"
		}
		return *p
	}

	mismatch := core.Show{
		When: func() bool { return env().BaseMismatch },
		Then: func(*core.Scope) core.Node {
			return core.View{
				StyleFunc: func() core.Style {
					c := u.pal().Danger
					return core.Style{
						Padding:      core.Symmetric(8, 11),
						CornerRadius: 8,
						BorderWidth:  1,
						BorderColor:  c.Faded(0.45),
						Background:   c.Faded(0.1),
						Gap:          8,
					}
				},
				Children: []core.Node{
					row(8,
						u.text(func() string {
							return "当前基础解释器与创建 venv 时用的不一致（" + str(env().VenvBase) + " → " + str(env().BasePython) + "）"
						}, 12, func() core.Color { return u.pal().Danger }),
					),
					row(8,
						u.button(fixed("重建 venv"), buttonPrimary, func() bool { return u.data().busy != "" }, u.recreateVenv),
					),
				},
			}
		},
	}

	return u.card(16,
		row(8,
			u.strong(fixed("虚拟环境"), 14, func() core.Color { return u.pal().Text }),
			u.chip(func() string {
				if env().Ready {
					return "就绪"
				}
				return "未就绪"
			}, func() core.Color {
				if env().Ready {
					return u.pal().Success
				}
				return u.pal().Warning
			}),
			core.View{Style: core.Style{FlexGrow: 1}},
			u.button(fixed("重建 venv"), buttonQuiet, func() bool { return u.data().busy != "" }, u.recreateVenv),
		),
		u.kv("工具", func() string {
			if env().Tool == "" {
				return "uv / venv（自动挑）"
			}
			return env().Tool
		}),
		u.kv("Python", func() string { return str(env().PythonVer) }),
		u.kv("venv", func() string { return str(env().VenvPython) }),
		u.kv("基础解释器", func() string {
			if r := report(); r != nil && r.Selected != nil {
				return *r.Selected
			}
			return str(env().BasePython)
		}),
		u.kv("依赖", func() string {
			mods := env().Modules
			if len(mods) == 0 {
				return "尚未安装（准备模型时会自动 `pip install -e .`）"
			}
			return strings.Join(mods, " · ")
		}),
		mismatch,
	)
}

func (u *ui) interpretersCard() core.Node {
	list := core.Each(
		func() []Interpreter {
			if r := u.data().py; r != nil {
				return r.Interpreters
			}
			return nil
		},
		func(i Interpreter) string { return i.Path },
		func(_ *core.Scope, item func() Interpreter, _ func() int) core.Node {
			selected := func() bool { return item().Selected }
			return core.View{
				StyleFunc: func() core.Style {
					p := u.pal()
					s := core.Style{
						Direction:    core.Row,
						AlignItems:   core.AlignCenter,
						Gap:          8,
						Padding:      core.Symmetric(7, 10),
						CornerRadius: 9,
						BorderWidth:  1,
						BorderColor:  p.Border,
					}
					if selected() {
						s.BorderColor = p.Accent.Faded(0.6)
						s.Background = p.Accent.Faded(0.08)
					}
					return s
				},
				Children: []core.Node{
					u.strong(func() string { return item().Version }, 13, func() core.Color { return u.pal().Text }),
					u.chip(func() string { return item().Source }, u.toneNeutral),
					u.text(func() string { return item().Label }, 11, func() core.Color { return u.pal().TextMuted }),
					core.View{Style: core.Style{FlexGrow: 1}},
					core.Show{
						When: selected,
						Then: func(*core.Scope) core.Node {
							return u.chip(fixed("使用中"), func() core.Color { return u.pal().Success })
						},
					},
					u.button(fixed("使用"), buttonQuiet,
						func() bool { return u.data().busy != "" || selected() || !item().Usable },
						func() { u.selectPython(item().Path) },
					),
				},
			}
		},
	)

	empty := core.Show{
		When: func() bool {
			r := u.data().py
			return r == nil || len(r.Interpreters) == 0
		},
		Then: func(*core.Scope) core.Node {
			return u.muted(fixed("没有找到可用的 python：装一个，或者用下面的「应用内下载」。"), 12)
		},
	}

	return u.card(16,
		row(8,
			u.strong(fixed("解释器"), 14, func() core.Color { return u.pal().Text }),
			u.muted(func() string {
				r := u.data().py
				if r == nil {
					return "正在扫描…"
				}
				return fmt.Sprintf("共 %d 个 · 托管 %d 个（%s）", len(r.Interpreters), len(r.Managed), fmtBytes(r.ManagedBytes))
			}, 11),
		),
		empty,
		list,
		core.Dynamic(func(*core.Scope) core.Node {
			r := u.data().py
			if r == nil || r.Message == "" {
				return core.View{}
			}
			return u.muted(fixed(r.Message), 11)
		}),
	)
}

func (u *ui) managedCard() core.Node {
	return u.card(16,
		row(8,
			u.strong(fixed("应用内托管"), 14, func() core.Color { return u.pal().Text }),
			u.muted(fixed("下载的 CPython 放在 $TTS_HOME/pythons，删除即净"), 11),
		),
		core.Dynamic(func(*core.Scope) core.Node {
			r := u.data().py
			if r == nil || len(r.Managed) == 0 {
				return u.muted(fixed("还没有托管版本。"), 12)
			}
			versions := make([]string, 0, len(r.Managed))
			for v := range r.Managed {
				versions = append(versions, v)
			}
			sort.Sort(sort.Reverse(sort.StringSlice(versions)))
			children := make([]core.Node, 0, len(versions))
			for _, v := range versions {
				version := v
				children = append(children, row(8,
					u.strong(fixed(version), 13, func() core.Color { return u.pal().Text }),
					u.text(func() string { return r.Managed[version] }, 11, func() core.Color { return u.pal().TextMuted }),
					core.View{Style: core.Style{FlexGrow: 1}},
					u.button(fixed("使用"), buttonQuiet, func() bool { return u.data().busy != "" }, func() {
						u.selectPython(r.Managed[version])
					}),
					u.button(fixed("删除"), buttonDanger, func() bool { return u.data().busy != "" }, func() {
						u.removePython(version)
					}),
				))
			}
			return core.View{Style: core.Style{Gap: 6}, Children: children}
		}),
	)
}

func (u *ui) installCard() core.Node {
	recommended := core.Dynamic(func(*core.Scope) core.Node {
		r := u.data().py
		if r == nil || len(r.Recommended) == 0 {
			return core.View{}
		}
		chips := make([]core.Node, 0, len(r.Recommended)+1)
		chips = append(chips, u.muted(fixed("推荐"), 11))
		for _, v := range r.Recommended {
			version := v
			chips = append(chips, base.Button{
				OnPress: func(core.PressEvent) { u.ver.Set(version) },
				StyleFunc: func() core.Style {
					p := u.pal()
					return core.Style{
						Padding:      core.Symmetric(3, 9),
						CornerRadius: 6,
						BorderWidth:  1,
						BorderColor:  p.Border,
						Background:   p.Background,
						Hover:        &core.Style{Background: p.SurfaceHover},
					}
				},
				Children: []core.Node{u.text(fixed(version), 11, func() core.Color { return u.pal().Accent })},
			})
		}
		return row(6, chips...)
	})

	noversions := core.Show{
		When: func() bool {
			r := u.data().py
			return r != nil && !r.CanDownload
		},
		Then: func(*core.Scope) core.Node {
			return u.muted(fixed("当前平台没有对应的 python-build-standalone 构建，只能用系统解释器。"), 11)
		},
	}

	versionList := core.Dynamic(func(*core.Scope) core.Node {
		versions := u.data().versions
		if len(versions) == 0 {
			return core.View{}
		}
		chips := make([]core.Node, 0, len(versions))
		for i, v := range versions {
			if i >= 24 {
				break
			}
			version := v
			chips = append(chips, base.Button{
				OnPress: func(core.PressEvent) { u.ver.Set(version) },
				StyleFunc: func() core.Style {
					p := u.pal()
					return core.Style{
						Padding:      core.Symmetric(3, 9),
						CornerRadius: 6,
						Background:   p.SurfaceHover,
						Hover:        &core.Style{Background: p.SurfacePressed},
					}
				},
				Children: []core.Node{u.text(fixed(version), 11, func() core.Color { return u.pal().Text })},
			})
		}
		return core.View{Style: core.Style{Direction: core.Row, Wrap: core.Wrap, Gap: 6}, Children: chips}
	})

	return u.card(16,
		row(8,
			u.strong(fixed("应用内下载"), 14, func() core.Color { return u.pal().Text }),
			u.muted(fixed("python-build-standalone install_only，解压到 $TTS_HOME/pythons/<版本>"), 11),
		),
		recommended,
		row(8,
			core.View{Style: core.Style{Width: core.Pt(130)}, Children: []core.Node{
				u.input(u.ver, "3.12", false, 34),
			}},
			u.button(fixed("下载并安装"), buttonPrimary, func() bool { return u.data().busy != "" }, func() {
				u.installPython(u.ver.Get())
			}),
			u.button(fixed("查看可下载版本"), buttonQuiet, func() bool { return u.data().busy != "" }, u.fetchVersions),
		),
		noversions,
		versionList,
		u.muted(fixed("直连 GitHub 慢时会自动走镜像；也可以设 TTS_PBS_MIRROR=https://ghfast.top/ 提前指定。"), 11),
	)
}
