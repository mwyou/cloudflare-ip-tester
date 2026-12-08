package main

import (
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
	d "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

// Create the multiline EDIT with keyboard autoscrolling independent of its
// optional scrollbar. The edit itself counts display lines, including wraps.
type candidateEdit struct {
	AssignTo      **walk.TextEdit
	Accessibility d.Accessibility
	ToolTipText   string
}

var showScrollBar = windows.NewLazySystemDLL("user32.dll").NewProc("ShowScrollBar")

func (spec candidateEdit) Create(b *d.Builder) error {
	e, err := walk.NewTextEditWithStyle(b.Parent(), win.ES_AUTOVSCROLL|win.WS_VSCROLL)
	if err != nil {
		return err
	}
	*spec.AssignTo = e
	return b.InitWidget(d.TextEdit{Accessibility: spec.Accessibility, ToolTipText: spec.ToolTipText}, e, func() error {
		e.SetMaxLength(0) // Allow pasting lists longer than the default 32K typing limit.
		updating := false
		refresh := func() {
			if updating {
				return
			}
			var r win.RECT
			h := e.Handle()
			win.SendMessage(h, win.EM_GETRECT, 0, uintptr(unsafe.Pointer(&r)))
			dc := win.GetDC(h)
			if dc == 0 {
				return
			}
			old := win.SelectObject(dc, win.HGDIOBJ(win.SendMessage(h, win.WM_GETFONT, 0, 0)))
			var tm win.TEXTMETRIC
			win.GetTextMetrics(dc, &tm)
			win.SelectObject(dc, old)
			win.ReleaseDC(h, dc)
			if tm.TmHeight <= 0 || r.Bottom <= r.Top {
				return
			}
			lines := int32(win.SendMessage(h, win.EM_GETLINECOUNT, 0, 0))
			overflow := lines > max(1, (r.Bottom-r.Top)/tm.TmHeight)
			if shown := win.GetWindowLong(h, win.GWL_STYLE)&win.WS_VSCROLL != 0; overflow != shown {
				updating = true
				var show uintptr
				if overflow {
					show = 1
				}
				showScrollBar.Call(uintptr(h), win.SB_VERT, show)
				updating = false
			}
		}
		e.TextChanged().Attach(refresh)
		e.SizeChanged().Attach(refresh)
		refresh()
		return nil
	})
}

// The edit sits inside the visible recess so Windows can still handle text
// selection, IME, the caret and the drop-down list.
func recessed(control d.Widget, height int) d.Composite {
	return d.Composite{Name: "well", MinSize: d.Size{Height: height}, MaxSize: d.Size{Height: height},
		Layout: desktopRow{columns: []int{0}, height: height, padX: 14, padY: 6}, Children: []d.Widget{control}}
}
func settingField(label string, control d.Widget) d.Composite {
	return d.Composite{Layout: desktopRow{columns: []int{max(67, len([]rune(label))*16), 0}, gap: 5, height: 36, flexMin: 106}, Children: []d.Widget{d.Label{Text: label}, recessed(control, 36)}}
}
func removeEditEdge(h win.HWND) {
	if h == 0 {
		return
	}
	ex := win.GetWindowLong(h, win.GWL_EXSTYLE)
	style := win.GetWindowLong(h, win.GWL_STYLE)
	if ex&win.WS_EX_CLIENTEDGE == 0 && style&win.WS_BORDER == 0 {
		return
	}
	win.SetWindowLong(h, win.GWL_EXSTYLE, ex&^win.WS_EX_CLIENTEDGE)
	win.SetWindowLong(h, win.GWL_STYLE, style&^win.WS_BORDER)
	win.SetWindowPos(h, 0, 0, 0, 0, 0, win.SWP_FRAMECHANGED|win.SWP_NOSIZE|win.SWP_NOMOVE|win.SWP_NOZORDER|win.SWP_NOACTIVATE)
}

func (t *desktopTheme) styleList(tv *walk.TableView) {
	removeEditEdge(tv.Handle())
	tv.SetGridlines(false)
	for child := win.GetWindow(tv.Handle(), win.GW_CHILD); child != 0; child = win.GetWindow(child, win.GW_HWNDNEXT) {
		var name [64]uint16
		if _, err := win.GetClassName(child, &name[0], len(name)); err != nil || syscall.UTF16ToString(name[:]) != "SysListView32" {
			continue
		}
		win.SendMessage(child, win.LVM_SETBKCOLOR, 0, uintptr(t.surface()))
		win.SendMessage(child, win.LVM_SETTEXTBKCOLOR, 0, uintptr(t.surface()))
		win.InvalidateRect(child, nil, true)
	}
}

type desktopFieldPaint struct {
	theme       *desktopTheme
	combo       *desktopChoice
	pattern     win.HBRUSH
	patternSize walk.Size
	patternKey  surfaceKey
	well        win.HWND
	depth       int
}

var fieldPainters = map[win.HWND]*desktopFieldPaint{}
var fieldProc uintptr

func hookField(w walk.Window, t *desktopTheme, combo *desktopChoice) error {
	if fieldProc == 0 {
		fieldProc = syscall.NewCallback(desktopFieldNotify)
	}
	h := w.Handle()
	ok, _, err := setSubclass.Call(uintptr(h), fieldProc, 1, 0)
	if ok == 0 {
		return err
	}
	well := h
	if w.Name() != "well" {
		well = win.GetParent(h)
	}
	fieldPainters[h] = &desktopFieldPaint{theme: t, combo: combo, well: well}
	return nil
}
func (p *desktopFieldPaint) editBrush(edit win.HWND, dc win.HDC) win.HBRUSH {
	well := p.well
	var client, field win.RECT
	win.GetClientRect(well, &client)
	width, height := int(client.Right), int(client.Bottom)
	if width <= 0 || height <= 0 {
		return 0
	}
	key := fieldSurface(well)
	size := walk.Size{Width: width, Height: height}
	if key != p.patternKey || size != p.patternSize || p.depth != p.theme.cfg.Neu.Depth || p.pattern == 0 {
		mem := win.CreateCompatibleDC(dc)
		if mem == 0 {
			return 0
		}
		bmp := win.CreateCompatibleBitmap(dc, int32(width), int32(height))
		if bmp == 0 {
			win.DeleteDC(mem)
			return 0
		}
		old := win.SelectObject(mem, win.HGDIOBJ(bmp))
		p.theme.drawSurface(mem, walk.Rectangle{Width: width, Height: height}, key)
		win.SelectObject(mem, old)
		brush := win.CreatePatternBrush(bmp)
		win.DeleteDC(mem)
		win.DeleteObject(win.HGDIOBJ(bmp))
		if brush == 0 {
			return 0
		}
		if p.pattern != 0 {
			win.DeleteObject(win.HGDIOBJ(p.pattern))
		}
		p.pattern, p.patternKey, p.patternSize = brush, key, size
		p.depth = p.theme.cfg.Neu.Depth
	}
	win.GetWindowRect(well, &client)
	win.GetWindowRect(edit, &field)
	win.SetBrushOrgEx(dc, client.Left-field.Left, client.Top-field.Top, nil)
	win.SetTextColor(dc, win.COLORREF(p.theme.ink()))
	win.SetBkMode(dc, win.TRANSPARENT)
	return p.pattern
}

func fieldSurface(well win.HWND) surfaceKey {
	key := surfaceKey{dpi: int(win.GetDpiForWindow(well)), radius: 12, inset: true, focused: win.IsChild(well, win.GetFocus())}
	for child := win.GetWindow(well, win.GW_CHILD); child != 0; child = win.GetWindow(child, win.GW_HWNDNEXT) {
		if p := fieldPainters[child]; p != nil && p.combo != nil {
			key.inset = false
			key.margin = 4
			break
		}
	}
	return key
}
func desktopFieldNotify(h win.HWND, msg uint32, wp, lp, id, ref uintptr) uintptr {
	p := fieldPainters[h]
	if msg == win.WM_CTLCOLORLISTBOX {
		return p.theme.listColors(win.HDC(wp))
	}
	if h == p.well && msg == win.WM_WINDOWPOSCHANGED && lp != 0 && messageStruct[win.WINDOWPOS](lp).Flags&win.SWP_NOSIZE == 0 {
		// A sidebar scrollbar changes the well's width and its children's
		// background pattern. Invalidate both at the new bounds.
		win.RedrawWindow(h, nil, 0, win.RDW_INVALIDATE|win.RDW_ERASE|win.RDW_ALLCHILDREN)
	}
	if msg == win.WM_NCDESTROY {
		if p.pattern != 0 {
			win.DeleteObject(win.HGDIOBJ(p.pattern))
		}
		delete(fieldPainters, h)
		removeSubclass.Call(uintptr(h), fieldProc, id)
	}
	if (p.combo == nil || p.combo.editable) && (msg == win.WM_CTLCOLOREDIT || msg == win.WM_CTLCOLORSTATIC) && lp != 0 {
		if brush := p.editBrush(win.HWND(lp), win.HDC(wp)); brush != 0 {
			return uintptr(brush)
		}
	}
	if p.combo != nil && (msg == win.WM_PAINT || msg == win.WM_PRINTCLIENT) {
		var ps win.PAINTSTRUCT
		dc := win.HDC(wp)
		if dc == 0 {
			dc = win.BeginPaint(h, &ps)
			defer win.EndPaint(h, &ps)
		}
		if dc != 0 {
			p.drawCombo(dc)
		}
		return 0
	}
	if p.combo == nil && h == p.well && (msg == win.WM_ERASEBKGND || msg == win.WM_PRINTCLIENT) && wp != 0 {
		var r win.RECT
		win.GetClientRect(h, &r)
		p.theme.drawSurface(win.HDC(wp), walk.Rectangle{Width: int(r.Right), Height: int(r.Bottom)}, fieldSurface(h))
		return 1
	}
	ret, _, _ := defSubclass.Call(uintptr(h), uintptr(msg), wp, lp)
	return ret
}
func (p desktopFieldPaint) drawCombo(dc win.HDC) {
	c := p.combo
	r := win.RECT{}
	win.GetClientRect(c.Handle(), &r)
	saved := win.SaveDC(dc)
	defer win.RestoreDC(dc, saved)
	well := win.GetParent(c.Handle())
	if parent, ok := fieldPainters[well]; ok && parent.combo == nil {
		var a, b win.RECT
		win.GetWindowRect(well, &a)
		win.GetWindowRect(c.Handle(), &b)
		p.theme.drawSurface(dc, walk.Rectangle{X: int(a.Left - b.Left), Y: int(a.Top - b.Top), Width: int(a.Right - a.Left), Height: int(a.Bottom - a.Top)}, fieldSurface(well))
	} else {
		fit := walk.Rectangle{Width: int(r.Right), Height: int(r.Bottom)}
		p.theme.drawSurface(dc, fit, surfaceKey{dpi: c.DPI(), radius: 10, margin: 3})
	}
	win.SetBkMode(dc, win.TRANSPARENT)
	win.SetTextColor(dc, win.COLORREF(p.theme.ink()))
	win.SelectObject(dc, win.HGDIOBJ(win.SendMessage(c.Handle(), win.WM_GETFONT, 0, 0)))
	flags := uint32(win.DT_SINGLELINE | win.DT_VCENTER | win.DT_NOPREFIX | win.DT_END_ELLIPSIS)
	label := r
	label.Right -= int32(walk.IntFrom96DPI(16, c.DPI()))
	if !c.editable {
		win.DrawTextEx(dc, syscall.StringToUTF16Ptr(c.Text()), -1, &label, flags, nil)
	}
	r.Left = label.Right
	win.SetTextColor(dc, win.COLORREF(p.theme.accentInk()))
	win.DrawTextEx(dc, syscall.StringToUTF16Ptr("⌄"), -1, &r, flags|win.DT_CENTER, nil)
}
