package main

import (
	"github.com/oneo-me/nsgo/core"
)

// settingsPage 是「设置」页：权重目录 + 产物目录。
func (u *ui) settingsPage() core.Node {
	body := scrollList([]core.Node{
		u.dirCard(dirField{
			title:   "权重目录",
			hint:    "模型权重与 HuggingFace 缓存（HF_HOME）都存在这里",
			note:    "换目录后旧权重不会跟过来：回到原来的目录（或在文件管理器里拷过去）还能看到它们。",
			value:   u.modelsDir,
			editID:  "settings-models-dir",
			valueFn: func(s *SettingsResponse) string { return s.DirPair.ModelsDir },
			defaultFn: func(s *SettingsResponse) string {
				return s.Defaults.ModelsDir
			},
		}),
		u.dirCard(dirField{
			title:   "生成音频目录",
			hint:    "合成的 wav / mp3 与「生成记录」的 sidecar 都写在这里",
			note:    "留空就用默认目录；改完对下一次合成立刻生效，「生成记录」也会跟着换。",
			value:   u.outDir,
			editID:  "settings-out-dir",
			valueFn: func(s *SettingsResponse) string { return s.DirPair.OutDir },
			defaultFn: func(s *SettingsResponse) string {
				return s.Defaults.OutDir
			},
		}),
		u.settingsActions(),
	})

	return u.pageRoot("设置", "把权重和产物放到你习惯的位置（比如另一个盘）", nil, body)
}

type dirField struct {
	title     string
	hint      string
	note      string
	value     *core.Signal[string]
	editID    string
	valueFn   func(*SettingsResponse) string
	defaultFn func(*SettingsResponse) string
}

func (u *ui) dirCard(f dirField) core.Node {
	busy := func() bool { return u.data().busy != "" }
	effective := func() string {
		s := u.data().settings
		if s == nil {
			return "—"
		}
		return f.valueFn(s)
	}
	fallback := func() string {
		s := u.data().settings
		if s == nil {
			return "—"
		}
		return f.defaultFn(s)
	}
	return u.card(16,
		row(8,
			u.strong(fixed(f.title), 15, func() core.Color { return u.pal().Text }),
			core.View{Style: core.Style{FlexGrow: 1}},
			u.button(fixed("打开目录"), buttonQuiet, func() bool { return u.data().settings == nil }, func() {
				if err := openPath(effective()); err != nil {
					u.post(func() { u.st.fail(err.Error()) })
				}
			}, "open-"+f.editID),
		),
		u.muted(fixed(f.hint), 12),
		u.input(f.value, "留空 = 使用默认目录", false, 0),
		u.kv("当前生效", effective),
		u.kv("默认路径", fallback),
		u.muted(fixed(f.note), 11),
		core.View{
			Style: core.Style{Direction: core.Row, Gap: 8},
			Children: []core.Node{
				u.button(fixed("保存"), buttonPrimary, busy, u.saveSettings, "settings-save-"+f.editID),
				u.button(fixed("清空"), buttonQuiet, busy, func() { f.value.Set("") }, "settings-clear-"+f.editID),
			},
		},
	)
}

func (u *ui) settingsActions() core.Node {
	busy := func() bool { return u.data().busy != "" }
	return u.card(14,
		row(8,
			u.muted(fixed("两个目录都留空、或点下面的按钮，就回到数据目录下的默认位置。"), 11),
			core.View{Style: core.Style{FlexGrow: 1}},
			u.button(fixed("恢复默认目录"), buttonQuiet, busy, u.resetSettings, "settings-reset"),
			u.button(fixed("重新读取"), buttonQuiet, busy, u.refreshSettings, "settings-reload"),
		),
		core.Dynamic(func(*core.Scope) core.Node {
			s := u.data().settings
			if s == nil {
				return u.muted(fixed("还没读到后端设置（看看左下角的连接状态）。"), 11)
			}
			return u.muted(fixed("数据目录："+s.Root), 11)
		}),
	)
}
