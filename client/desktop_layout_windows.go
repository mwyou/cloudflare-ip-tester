package main

import (
	"github.com/lxn/walk"
	d "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

func styledButton(ptr **walk.PushButton, role, title string, width, height int, clicked func()) d.PushButton {
	b := button(ptr, title, clicked)
	b.Name = role
	b.MinSize = d.Size{Width: width, Height: height}
	b.MaxSize = d.Size{Width: width, Height: height}
	return b
}

func textLabel(role, value string) d.Label {
	return d.Label{Name: role, Text: value, NoPrefix: true}
}

func (a *desktopApp) navigation() d.Composite {
	nav := func(i int, title string) d.PushButton {
		b := styledButton(&a.nav[i], "module", title, 108, 44, func() { a.showModule(i) })
		b.Accessibility = d.Accessibility{Name: title, Role: d.AccRolePagetab}
		b.OnKeyDown = func(k walk.Key) {
			if k == walk.KeyLeft || k == walk.KeyRight {
				a.showModule(1 - i)
				a.nav[1-i].SetFocus()
			}
		}
		return b
	}
	brand := d.Composite{Layout: desktopRow{columns: []int{28, 0}, height: 40, gap: 7, padX: 8},
		Children: []d.Widget{textLabel("brandMark", "\uEC4A"), textLabel("brand", "Cloudflare IP Tester")}}
	switcher := d.Composite{Accessibility: d.Accessibility{Name: "模块切换", Role: d.AccRolePageTabList},
		Layout: desktopRow{columns: []int{0, 0}, height: 44}, Children: []d.Widget{nav(0, "WARP"), nav(1, "CDN")}}
	menu := styledButton(&a.menu, "appMenu", "菜单", 74, 40, func() { openButtonMenu(a.menu) })
	menu.ToolTipText = "应用菜单 (F10)"
	menu.Accessibility = d.Accessibility{Name: "应用菜单", Role: d.AccRoleButtonMenu}
	menu.ContextMenuItems = []d.MenuItem{
		d.Action{Text: "导入 WireGuard 配置…", OnTriggered: a.warp.chooseConfig},
		d.Action{Text: "导入 CDN 结果…", OnTriggered: a.cdn.chooseResult},
		d.Separator{}, d.Action{Text: "节点命名…", OnTriggered: a.warp.editName},
		d.Action{Text: "拟物外观…", OnTriggered: a.editAppearance},
		d.Separator{}, d.Action{Text: "第三方许可…", OnTriggered: a.licenses},
		d.Action{Text: "保存 CFST 源码…", OnTriggered: func() {
			data, err := workspaceAssets.ReadFile("third_party/cfst/source.zip")
			if err == nil {
				a.save(a.window, "CFST 源码", "cfst-source.zip", "ZIP (*.zip)|*.zip", data)
			}
		}},
		d.Separator{}, d.Action{Text: "退出", OnTriggered: func() { a.window.Close() }},
	}
	actions := []d.Widget{d.HSpacer{}, menu}
	for i, label := range []string{"最小化", "最大化", "关闭"} {
		b := styledButton(&a.caption[i], "caption", label, 40, 40, func() { a.windowCommand(i) })
		b.ToolTipText = label
		actions = append(actions, b)
	}
	right := d.Composite{Layout: d.HBox{MarginsZero: true, SpacingZero: true}, Children: actions}
	return d.Composite{AssignTo: &a.header, MinSize: d.Size{Height: 60}, MaxSize: d.Size{Height: 60},
		Layout:   desktopRow{columns: []int{0, 216, 0}, height: 60, padX: 12},
		Children: []d.Widget{brand, switcher, right}}
}

func (a *desktopApp) showModule(i int) {
	if a.modules[i] == nil || a.active == i {
		return
	}
	a.active = i
	// Leave painting enabled while changing pages so Windows invalidates the
	// newly exposed child controls, including pages with unchanged bounds.
	for j, m := range a.modules {
		// Walk traverses hidden containers during every form layout. Detach
		// the inactive body's layout while keeping its controls and model.
		if i != j {
			setVisible(m, false)
			a.moduleBodies[j].SetLayout(nil)
		}
	}
	a.moduleBodies[i].SetLayout(a.bodyLayouts[i])
	setVisible(a.modules[i], true)
	for j, tab := range a.nav {
		state := walk.AccStateFocusable | walk.AccStateSelectable
		if i == j {
			state |= walk.AccStateSelected
		}
		h := tab.Handle()
		style := win.GetWindowLong(h, win.GWL_STYLE) &^ win.WS_TABSTOP
		if i == j {
			style |= win.WS_TABSTOP
		}
		win.SetWindowLong(h, win.GWL_STYLE, style)
		tab.Accessibility().SetState(state)
		tab.Invalidate()
	}
}

const optionsWidth = 350

func (j *desktopJob) buttons(action string, start func()) d.Composite {
	j.startCaption = action
	return d.Composite{Layout: desktopRow{columns: []int{0}, height: 50}, Children: []d.Widget{
		styledButton(&j.actionButton, "primary", action, 0, 50, func() {
			if j.cancel != nil {
				j.stop()
				return
			}
			start()
		}),
	}}
}

func (a *desktopApp) modulePage(i int, job *desktopJob, left, right d.Widget) d.Composite {
	return d.Composite{AssignTo: &a.modules[i], Visible: i == 0, StretchFactor: 1,
		Layout: d.VBox{Margins: d.Margins{Left: 8, Right: 8, Bottom: 8}, Spacing: 4},
		Children: []d.Widget{
			d.Composite{AssignTo: &a.moduleBodies[i], StretchFactor: 1, Layout: desktopRow{columns: []int{optionsWidth, 0}}, Children: []d.Widget{left, right}},
			d.Composite{Layout: desktopRow{columns: []int{statusMarkerSlot, 0}, height: 22, gap: 6, padX: 19}, Children: []d.Widget{
				a.theme.statusMarker(),
				d.Label{AssignTo: &job.status, Name: "subtitle", Text: "就绪", NoPrefix: true, EllipsisMode: d.EllipsisEnd},
			}},
		}}
}

func (j *desktopJob) updateActions() {
	caption := j.startCaption
	if j.cancel != nil {
		caption = "停止"
	}
	if j.actionButton.Text() != caption {
		j.actionButton.SetText(caption)
	}
}

// Check the control's own style. A hidden module still needs to remember
// which of its children will be visible the next time it is shown.
func setVisible(w walk.Widget, visible bool) {
	if (win.GetWindowLong(w.Handle(), win.GWL_STYLE)&win.WS_VISIBLE != 0) != visible {
		w.SetVisible(visible)
	}
}

func setEnabled(w walk.Widget, enabled bool) {
	if w.AsWindowBase().Enabled() != enabled {
		w.SetEnabled(enabled)
	}
}

func (t *desktopTheme) panel(name string, margins d.Margins, spacing int, children ...d.Widget) d.Composite {
	return d.Composite{Name: name, Layout: d.VBox{Margins: margins, Spacing: spacing, Alignment: d.AlignHNearVNear}, Children: children}
}

// Keep the same grid and visual hierarchy on both module pages.
func sectionHeading(icon, label string, actions ...d.Widget) d.Composite {
	cols := []int{22, 0}
	if len(actions) > 0 {
		cols = append(cols, 94)
	}
	children := []d.Widget{textLabel("sectionIcon", icon), textLabel("cardTitle", label)}
	return sidebarRow(34, cols, append(children, actions...)...)
}

func (t *desktopTheme) workspace(labels [3]string, values *[3]*walk.Label, results d.Composite) d.Composite {
	results.StretchFactor = 1
	return d.Composite{StretchFactor: 1, Layout: d.VBox{Margins: d.Margins{Left: 4, Right: 4, Top: 4, Bottom: 4}, Spacing: 4}, Children: []d.Widget{t.readouts(labels, values), results}}
}

func (t *desktopTheme) readouts(labels [3]string, values *[3]*walk.Label) d.Composite {
	var captions, icons [3]*walk.Label
	cells := make([]d.Widget, 0, 3)
	for i, label := range labels {
		glyph := "\uE8FD"
		switch label {
		case "验证通过":
			glyph = "\uE73E"
		case "最快下载 · Mbps":
			glyph = "\uE896"
		case "最低延迟 · ms":
			glyph = "\uE916"
		}
		info := d.Composite{Layout: d.VBox{MarginsZero: true, Spacing: 2, Alignment: d.AlignHNearVCenter}, Children: []d.Widget{
			d.Label{AssignTo: &captions[i], Name: "metricLabel", Text: label, ToolTipText: label, NoPrefix: true},
			d.Label{AssignTo: &values[i], Name: "metricValue", Text: "—", NoPrefix: true},
		}}
		cell := d.Composite{Name: "meter", MinSize: d.Size{Height: 105}, MaxSize: d.Size{Height: 105},
			Layout: desktopRow{columns: []int{0, 32}, padX: 24, padY: 23, gap: 6, flexMin: 50}, Children: []d.Widget{info,
				d.Label{AssignTo: &icons[i], Name: "metricIcon", Text: glyph, TextAlignment: d.AlignCenter}}}
		cells = append(cells, cell)
	}
	var panel *walk.Composite
	return d.Composite{AssignTo: &panel, Layout: desktopRow{columns: []int{0, 0, 0}, height: 105, flexMin: 115}, Children: cells, OnSizeChanged: func() {
		if panel == nil {
			return
		}
		for i, name := range labels {
			if captions[i] == nil || icons[i] == nil {
				continue
			}
			width := panel.ClientBounds().Width
			setVisible(icons[i], width >= 712)
			if width < 560 {
				switch name {
				case "最快下载 · Mbps":
					name = "下载 Mbps"
				case "最低延迟 · ms":
					name = "延迟 ms"
				}
			}
			if captions[i].Text() != name {
				captions[i].SetText(name)
			}
		}
	}}
}

type desktopEmpty struct {
	box         *walk.Composite
	title, hint *walk.Label
}

func (e *desktopEmpty) build(t *desktopTheme) d.Composite {
	return d.Composite{AssignTo: &e.box, StretchFactor: 1, Layout: d.VBox{MarginsZero: true, Spacing: 6, Alignment: d.AlignHCenterVCenter}, Children: []d.Widget{
		d.VSpacer{}, t.dialWidget(),
		d.Label{AssignTo: &e.title, Name: "emptyTitle", TextAlignment: d.AlignCenter, Text: "等待测速结果"},
		d.Label{AssignTo: &e.hint, Name: "subtitle", TextAlignment: d.AlignCenter, NoPrefix: true, Text: "点击上方按钮开始。"},
		d.VSpacer{},
	}}
}
func (e *desktopEmpty) update(show bool, title, hint string) {
	if show {
		if e.title.Text() != title {
			e.title.SetText(title)
		}
		if e.hint.Text() != hint {
			e.hint.SetText(hint)
		}
	}
	setVisible(e.box, show)
}

func openButtonMenu(btn *walk.PushButton) {
	var r win.RECT
	win.GetWindowRect(btn.Handle(), &r)
	win.SendMessage(btn.Handle(), win.WM_CONTEXTMENU, uintptr(btn.Handle()), uintptr(win.MAKELONG(uint16(r.Left), uint16(r.Bottom))))
}

func desktopList(ptr **walk.TableView, title string, model *desktopTable, checks bool, activated func(), cols ...d.TableViewColumn) d.TableView {
	return d.TableView{AssignTo: ptr, Accessibility: d.Accessibility{Name: title}, Model: model, CheckBoxes: checks, StretchFactor: 1,
		CustomRowHeight: 40, CustomHeaderHeight: 40, LastColumnStretched: true, ColumnsSizable: true, AlternatingRowBG: true,
		OnItemActivated: activated, Columns: cols}
}

func metricTexts(labels [3]*walk.Label, values [3]string) {
	for i, label := range labels {
		if label.Text() != values[i] {
			label.SetText(values[i])
		}
	}
}
