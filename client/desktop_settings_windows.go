package main

import (
	"github.com/lxn/walk"
	d "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

type desktopTheme struct {
	cfg       appearanceConfig
	tiles     map[surfaceKey]win.HBITMAP
	dials     map[int]*walk.Bitmap
	symbols   map[int]win.HFONT
	switches  map[moduleSwitchKey]win.HBITMAP
	menuBrush win.HBRUSH
}

var createRoundedRegion = windows.NewLazySystemDLL("gdi32.dll").NewProc("CreateRoundRectRgn")
var setWindowRegion = windows.NewLazySystemDLL("user32.dll").NewProc("SetWindowRgn")
var getPopupWindowDC = windows.NewLazySystemDLL("user32.dll").NewProc("GetWindowDC")

func (t *desktopTheme) font() d.Font {
	f := t.cfg.FontFamily
	if f == "" {
		f = "Microsoft YaHei UI"
	}
	return d.Font{Family: f, PointSize: 10 + t.cfg.FontSizeDelta}
}
func blend(a, b walk.Color, amount float64) walk.Color {
	amount = max(0, min(1, amount))
	mix := func(x, y byte) byte { return byte(float64(x)*(1-amount) + float64(y)*amount + .5) }
	return walk.RGB(mix(a.R(), b.R()), mix(a.G(), b.G()), mix(a.B(), b.B()))
}
func (t *desktopTheme) surface() walk.Color   { return walk.RGB(224, 229, 236) }
func (t *desktopTheme) face() walk.Color      { return t.surface() }
func (t *desktopTheme) ink() walk.Color       { return walk.RGB(61, 68, 81) }
func (t *desktopTheme) accent() walk.Color    { return walk.RGB(109, 93, 252) }
func (t *desktopTheme) accentInk() walk.Color { return blend(t.accent(), t.ink(), .24) }

func (t *desktopTheme) apply(a *desktopApp) {
	t.releasePaint()
	t.paintWindow(a.window)
}
func (t *desktopTheme) paintWindow(root walk.Window) {
	spec := t.font()
	base, _ := spec.Create()
	root.SetFont(base)
	muted := blend(t.ink(), t.surface(), .26)
	brushes := map[walk.Color]*walk.SolidColorBrush{}
	brush := func(c walk.Color) *walk.SolidColorBrush {
		if b := brushes[c]; b != nil {
			return b
		}
		b, _ := walk.NewSolidColorBrush(c)
		brushes[c] = b
		return b
	}
	var paint func(walk.Window, walk.Color)
	paint = func(w walk.Window, bg walk.Color) {
		name := w.Name()
		ink, family, delta, style := t.ink(), spec.Family, 0, walk.FontStyle(0)
		switch name {
		case "brand":
			delta = 2
		case "brandMark":
			family, delta, ink = "Segoe MDL2 Assets", 5, t.accentInk()
		case "module":
			family, delta = "Segoe UI Semibold", 1
		case "pageTitle":
			delta = 11
		case "cardTitle", "emptyTitle":
			delta = 4
		case "metricValue":
			family, delta = "Segoe UI Semibold", 10
		case "metricLabel", "subtitle":
			ink = muted
		case "statusLight":
			ink = t.accentInk()
		case "primary":
			ink = t.accentInk()
		}
		switch v := w.(type) {
		case *walk.TableView:
			v.SetCellStyler(walkCellColors{t, v})
			t.styleList(v)
			return
		case *walk.Label:
			v.SetTextColor(ink)
			v.SetBackground(brush(bg))
		case *walk.Composite, *walk.ScrollView, *walk.CustomWidget, *walk.MainWindow, *walk.Dialog, *walk.CheckBox:
			w.SetBackground(brush(bg))
		case *walk.PushButton:
			v.SetBackground(brush(bg))
		case *walk.TextEdit:
			v.SetTextColor(t.ink())
			v.SetBackground(brush(bg))
			removeEditEdge(v.Handle())
		case *walk.LineEdit:
			v.SetTextColor(t.ink())
			v.SetBackground(brush(bg))
			removeEditEdge(v.Handle())
		case *walk.NumberEdit:
			v.SetTextColor(t.ink())
			v.SetBackground(brush(bg))
			removeEditEdge(win.GetWindow(v.Handle(), win.GW_CHILD))
		case *desktopChoice:
			win.SendMessage(v.Handle(), win.CB_SETITEMHEIGHT, 0, uintptr(walk.IntFrom96DPI(32, v.DPI())))
			win.SendMessage(v.Handle(), win.CB_SETITEMHEIGHT, ^uintptr(0), uintptr(walk.IntFrom96DPI(18, v.DPI())))
		}
		if _, ok := w.(*walk.Label); ok || name == "primary" || name == "module" {
			f, err := walk.NewFont(family, spec.PointSize+delta, style)
			if err == nil {
				w.SetFont(f)
			}
		}
		if cont, ok := w.(walk.Container); ok {
			for i := 0; i < cont.Children().Len(); i++ {
				paint(cont.Children().At(i), bg)
			}
		}
	}
	paint(root, t.surface())
	root.Invalidate()
}

type walkCellColors struct {
	t    *desktopTheme
	view *walk.TableView
}

func (s walkCellColors) StyleCell(style *walk.CellStyle) {
	// The native header, checkbox and selection indicators use system colors.
	if style.Row() < 0 {
		if style.Col() < 0 || style.Col() >= s.view.Columns().Len() {
			return
		}
		canvas := style.Canvas()
		b := style.BoundsPixels()
		brush, err := walk.NewSolidColorBrush(s.t.surface())
		if err != nil {
			return
		}
		canvas.FillRectanglePixels(brush, b)
		brush.Dispose()
		b.X += walk.IntFrom96DPI(4, s.view.DPI())
		b.Width -= walk.IntFrom96DPI(8, s.view.DPI())
		canvas.DrawTextPixels(s.view.Columns().At(style.Col()).Title(), s.view.Font(), s.t.ink(), b, walk.TextVCenter|walk.TextSingleLine|walk.TextEndEllipsis)
		return
	}
	if style.Row() == s.view.CurrentIndex() {
		return
	}
	style.BackgroundColor = s.t.surface()
	style.TextColor = s.t.ink()
}
func (a *desktopApp) editAppearance() {
	cfg := a.theme.cfg
	var dlg *walk.Dialog
	var depth, size *desktopChoice
	var ok, cancel *walk.PushButton
	form := d.Dialog{AssignTo: &dlg, Title: "拟物外观", MinSize: d.Size{Width: 330}, Layout: d.VBox{}, DefaultButton: &ok, CancelButton: &cancel, Children: []d.Widget{
		field("阴影", choiceField{AssignTo: &depth, Model: []string{"轻柔", "标准", "立体"}, CurrentIndex: cfg.Neu.Depth}),
		field("字号", choiceField{AssignTo: &size, Model: []string{"小", "标准", "大"}, CurrentIndex: cfg.FontSizeDelta + 1}),
		buttonRow(d.HSpacer{}, button(&ok, "保存", func() {
			cfg.Neu.Depth = depth.CurrentIndex()
			cfg.FontSizeDelta = size.CurrentIndex() - 1
			if err := a.api.store.saveAppearance(&cfg); err != nil {
				walk.MsgBox(dlg, "保存外观", err.Error(), walk.MsgBoxIconError)
				return
			}
			a.theme.cfg = cfg
			a.theme.apply(a)
			dlg.Accept()
		}), button(&cancel, "取消", func() { dlg.Cancel() })),
	}}
	if err := a.runDialog(form, nil); err != nil {
		walk.MsgBox(a.window, "拟物外观", err.Error(), walk.MsgBoxIconError)
	}
}

func (w *warpDesktop) editName() {
	var dlg *walk.Dialog
	var prefix *walk.LineEdit
	var fields [3]*desktopChoice
	var separator *desktopChoice
	var accept, cancel *walk.PushButton
	options := []d.Widget{field("开头", d.LineEdit{AssignTo: &prefix, Text: w.names.Fields[0], StretchFactor: 1})}
	for i, label := range []string{"第二段", "第三段", "第四段"} {
		options = append(options, field(label, choiceField{AssignTo: &fields[i], Editable: true, Model: nameChoices, Value: w.names.Fields[i+1], StretchFactor: 1}))
	}
	options = append(options, field("连接符", choiceField{AssignTo: &separator, Editable: true, Model: separatorChoices, Value: separatorLabel(w.names.Separator), StretchFactor: 1}))
	options = append(options, buttonRow(d.HSpacer{}, button(&accept, "保存", func() {
		n := nameTemplate{Separator: separatorValue(separator.Text())}
		n.Fields[0] = prefix.Text()
		for i, f := range fields {
			n.Fields[i+1] = f.Text()
		}
		if err := saveNameTemplate(w.app.api.store, n); err != nil {
			walk.MsgBox(dlg, "节点命名", err.Error(), walk.MsgBoxIconError)
			return
		}
		w.names = n
		dlg.Accept()
	}), button(&cancel, "取消", func() { dlg.Cancel() })))
	form := d.Dialog{AssignTo: &dlg, Title: "节点命名", MinSize: d.Size{Width: 380}, Layout: d.VBox{}, DefaultButton: &accept, CancelButton: &cancel, Children: options}
	if err := w.app.runDialog(form, func() {
		for i, f := range fields {
			f.SetText(w.names.Fields[i+1])
		}
		separator.SetText(separatorLabel(w.names.Separator))
	}); err != nil {
		w.say(err.Error())
	}
}
