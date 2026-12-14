package main

import (
	_ "embed"
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
	d "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

type desktopTheme struct {
	cfg        appearanceConfig
	bodyFamily string
	monoFamily string
	tiles      map[surfaceKey]win.HBITMAP
	graphics   map[graphicKey]*walk.Bitmap
	symbols    map[int]win.HFONT
	switches   map[moduleSwitchKey]win.HBITMAP
	menuBrush  win.HBRUSH
	textFonts  map[win.LOGFONT]win.HFONT
}

var createRoundedRegion = windows.NewLazySystemDLL("gdi32.dll").NewProc("CreateRoundRectRgn")
var setWindowRegion = windows.NewLazySystemDLL("user32.dll").NewProc("SetWindowRgn")
var getPopupWindowDC = windows.NewLazySystemDLL("user32.dll").NewProc("GetWindowDC")
var getTextFace = windows.NewLazySystemDLL("gdi32.dll").NewProc("GetTextFaceW")

// Original Adobe 2.005R TrueType fonts. The UI uses the Medium named instance.
//
//go:embed third_party/source-han-sans/SourceHanSansCN-VF.ttf
var desktopBodyFont string

// The HW version has fixed half-width ASCII and full-width Chinese.
//
//go:embed third_party/source-han-sans/SourceHanSansHWSC-VF.ttf
var desktopMonoFont string

//go:embed third_party/source-han-sans/LICENSE.txt
var desktopFontLicense string

func (t *desktopTheme) font() d.Font {
	family := t.bodyFamily
	if t.cfg.DesktopMonospace {
		family = t.monoFamily
	}
	return d.Font{Family: family, PointSize: 11 + t.cfg.FontSizeDelta}
}

func loadDesktopFont(data, english, chinese, fallback string) (string, win.HANDLE) {
	var count uint32
	resource := win.AddFontMemResourceEx(uintptr(unsafe.Pointer(unsafe.StringData(data))), uint32(len(data)), nil, &count)
	if resource == 0 {
		return fallback, 0
	}
	// GDI can successfully create an unrelated font when the named instance
	// is registered under its localized family name on this Windows install.
	for _, family := range []string{english, chinese} {
		lf := win.LOGFONT{LfHeight: -18, LfWeight: win.FW_NORMAL, LfCharSet: win.DEFAULT_CHARSET, LfOutPrecision: win.OUT_TT_PRECIS}
		copy(lf.LfFaceName[:], syscall.StringToUTF16(family))
		font := win.CreateFontIndirect(&lf)
		if font != 0 {
			face := displayedTextFace(0, win.HGDIOBJ(font))
			win.DeleteObject(win.HGDIOBJ(font))
			if face == english || face == chinese {
				return family, resource
			}
		}
	}
	win.RemoveFontMemResourceEx(resource)
	return fallback, 0
}
func blend(a, b walk.Color, amount float64) walk.Color {
	amount = max(0, min(1, amount))
	mix := func(x, y byte) byte { return byte(float64(x)*(1-amount) + float64(y)*amount + .5) }
	return walk.RGB(mix(a.R(), b.R()), mix(a.G(), b.G()), mix(a.B(), b.B()))
}
func (t *desktopTheme) surface() walk.Color   { return walk.RGB(224, 229, 236) }
func (t *desktopTheme) face() walk.Color      { return t.surface() }
func (t *desktopTheme) ink() walk.Color       { return walk.RGB(45, 54, 68) }
func (t *desktopTheme) accent() walk.Color    { return walk.RGB(109, 93, 252) }
func (t *desktopTheme) accentInk() walk.Color { return blend(t.accent(), t.ink(), .34) }

// Walk requests ClearType explicitly. Use the system smoothing preference
// for text while preserving the face and pixel size Walk used for layout.
func (t *desktopTheme) textFont(lf win.LOGFONT) win.HFONT {
	lf.LfQuality = win.DEFAULT_QUALITY
	if font := t.textFonts[lf]; font != 0 {
		return font
	}
	font := win.CreateFontIndirect(&lf)
	if font == 0 {
		return 0
	}
	if t.textFonts == nil {
		t.textFonts = make(map[win.LOGFONT]win.HFONT)
	}
	t.textFonts[lf] = font
	return font
}

func (t *desktopTheme) applyTextFonts(root win.HWND) {
	visitNativeWindows(root, func(h win.HWND) error {
		var lf win.LOGFONT
		source := win.HGDIOBJ(win.SendMessage(h, win.WM_GETFONT, 0, 0))
		if source != 0 && win.GetObject(source, unsafe.Sizeof(lf), unsafe.Pointer(&lf)) != 0 && lf.LfQuality == win.CLEARTYPE_QUALITY {
			if font := t.textFont(lf); font != 0 {
				win.SendMessage(h, win.WM_SETFONT, uintptr(font), 0)
			}
		}
		if p := paintParents[h]; p != nil && p.table {
			// Walk skips WM_SETFONT for tables with a custom row height.
			spec := t.font()
			lf = win.LOGFONT{LfHeight: -win.MulDiv(int32(spec.PointSize), int32(win.GetDpiForWindow(h)), 72),
				LfWeight: win.FW_NORMAL, LfCharSet: win.DEFAULT_CHARSET, LfOutPrecision: win.OUT_TT_PRECIS}
			copy(lf.LfFaceName[:], syscall.StringToUTF16(t.monoFamily))
			p.tableFont = t.textFont(lf)
		}
		return nil
	})
	win.RedrawWindow(root, nil, 0, win.RDW_INVALIDATE|win.RDW_ALLCHILDREN)
}

func (t *desktopTheme) apply(a *desktopApp) {
	t.releasePaint()
	t.paintWindow(a.window)
}
func (t *desktopTheme) paintWindow(root walk.Window) {
	spec := t.font()
	base, _ := spec.Create()
	dataFont, _ := walk.NewFont(t.monoFamily, spec.PointSize, 0)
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
			delta = 1
		case "pageTitle":
			delta = 11
		case "cardTitle":
			delta = 2
		case "sectionIcon":
			family, delta, ink = "Segoe MDL2 Assets", 2, t.accentInk()
		case "metricIcon":
			family, delta, ink = "Segoe MDL2 Assets", 6, t.accentInk()
		case "emptyTitle":
			delta = 4
		case "metricValue":
			delta = 8
		case "metricLabel", "subtitle":
			delta = -1
			ink = muted
		case "primary":
			ink = t.accentInk()
		}
		switch v := w.(type) {
		case *walk.TableView:
			v.SetFont(dataFont)
			v.SetCellStyler(walkCellColors{t, v})
			t.styleList(v)
			return
		case *walk.Label:
			v.SetTextColor(ink)
			v.SetBackground(brush(bg))
		case *walk.Composite, *walk.CustomWidget, *walk.MainWindow, *walk.Dialog, *walk.CheckBox:
			w.SetBackground(brush(bg))
		case *walk.PushButton:
			v.SetBackground(brush(bg))
		case *walk.TextEdit:
			v.SetFont(dataFont)
			v.SetTextColor(t.ink())
			v.SetBackground(brush(bg))
			removeEditEdge(v.Handle())
		case *walk.LineEdit:
			v.SetFont(dataFont)
			v.SetTextColor(t.ink())
			v.SetBackground(brush(bg))
			removeEditEdge(v.Handle())
		case *walk.NumberEdit:
			v.SetFont(dataFont)
			v.SetTextColor(t.ink())
			v.SetBackground(brush(bg))
			removeEditEdge(win.GetWindow(v.Handle(), win.GW_CHILD))
		case *desktopChoice:
			v.setItemHeights(v.DPI())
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
	t.applyTextFonts(root.Handle())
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
		dc := canvas.HDC()
		saved := win.SaveDC(dc)
		defer win.RestoreDC(dc, saved)
		win.SetBkMode(dc, win.TRANSPARENT)
		win.SetTextColor(dc, win.COLORREF(s.t.accentInk()))
		if font := paintParents[s.view.Handle()].tableFont; font != 0 {
			win.SelectObject(dc, win.HGDIOBJ(font))
		}
		rc := win.RECT{Left: int32(b.X), Top: int32(b.Y), Right: int32(b.X + b.Width), Bottom: int32(b.Y + b.Height)}
		win.DrawTextEx(dc, syscall.StringToUTF16Ptr(s.view.Columns().At(style.Col()).Title()), -1, &rc, win.DT_SINGLELINE|win.DT_VCENTER|win.DT_END_ELLIPSIS|win.DT_NOPREFIX, nil)
		return
	}
	if style.Row() == s.view.CurrentIndex() {
		return
	}
	style.BackgroundColor = s.t.surface()
	style.TextColor = s.t.ink()
	if style.Row()%2 == 0 {
		style.BackgroundColor = blend(s.t.surface(), walk.RGB(255, 255, 255), .26)
	}
	if checks := s.view.ItemChecker(); checks != nil && checks.Checked(style.Row()) && style.Col() == 0 {
		style.TextColor = s.t.accentInk()
	}
}

// Ask GDI for the realized face so an OS font substitution is visible.
func displayedTextFace(h win.HWND, font win.HGDIOBJ) string {
	dc := win.GetDC(h)
	if dc == 0 {
		return "无法读取"
	}
	defer win.ReleaseDC(h, dc)
	previous := win.SelectObject(dc, font)
	if previous == 0 {
		return "无法读取"
	}
	defer win.SelectObject(dc, previous)
	var face [win.LF_FACESIZE]uint16
	if n, _, _ := getTextFace.Call(uintptr(dc), uintptr(len(face)), uintptr(unsafe.Pointer(&face[0]))); n == 0 {
		return "无法读取"
	}
	return syscall.UTF16ToString(face[:])
}

func (a *desktopApp) editAppearance() {
	cfg := a.theme.cfg
	var dlg *walk.Dialog
	var depth, size *desktopChoice
	var monospace *walk.CheckBox
	var ok, cancel *walk.PushButton
	menu := a.menu.Handle()
	face := displayedTextFace(menu, win.HGDIOBJ(win.SendMessage(menu, win.WM_GETFONT, 0, 0)))
	form := d.Dialog{AssignTo: &dlg, Title: "拟物外观", MinSize: d.Size{Width: 330}, Layout: d.VBox{}, DefaultButton: &ok, CancelButton: &cancel, Children: []d.Widget{
		d.Label{Text: "当前字体　" + face},
		d.CheckBox{AssignTo: &monospace, Text: "全界面使用等宽字体", Checked: cfg.DesktopMonospace},
		field("阴影", choiceField{AssignTo: &depth, Model: []string{"轻柔", "标准", "立体"}, CurrentIndex: cfg.Neu.Depth}),
		field("字号", choiceField{AssignTo: &size, Model: []string{"小", "标准", "大"}, CurrentIndex: cfg.FontSizeDelta + 1}),
		buttonRow(d.HSpacer{}, button(&ok, "保存", func() {
			cfg.DesktopMonospace = monospace.Checked()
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
