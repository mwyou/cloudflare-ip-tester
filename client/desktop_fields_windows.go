package main

import (
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
	d "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

// Keep native caret scrolling and wrapping without reserving a scrollbar gutter.
type candidateEdit struct {
	AssignTo      **walk.TextEdit
	Accessibility d.Accessibility
	ToolTipText   string
}

func (spec candidateEdit) Create(b *d.Builder) error {
	e, err := walk.NewTextEditWithStyle(b.Parent(), win.ES_AUTOVSCROLL)
	if err != nil {
		return err
	}
	*spec.AssignTo = e
	return b.InitWidget(d.TextEdit{Accessibility: spec.Accessibility, ToolTipText: spec.ToolTipText}, e, func() error {
		e.SetMaxLength(0) // Allow pasting lists longer than the default 32K typing limit.
		if candidateProc == 0 {
			candidateProc = syscall.NewCallback(candidateEditNotify)
		}
		if ok, _, err := setSubclass.Call(uintptr(e.Handle()), candidateProc, 1, 0); ok == 0 {
			return err
		}
		// An EDIT without WS_VSCROLL ignores wheel input. Keep partial turns
		// from touchpads and respect the user's Windows wheel setting.
		var pending int
		e.MouseWheel().Attach(func(_, _ int, button walk.MouseButton) {
			const wheelDelta = 120
			const spiGetWheelScrollLines = 0x0068
			pending += walk.MouseWheelEventDelta(button)
			turns := pending / wheelDelta
			pending %= wheelDelta
			if turns == 0 {
				return
			}
			lines := uint32(3)
			win.SystemParametersInfo(spiGetWheelScrollLines, 0, unsafe.Pointer(&lines), 0)
			if lines == ^uint32(0) {
				direction := uintptr(win.SB_PAGEUP)
				if turns < 0 {
					direction, turns = win.SB_PAGEDOWN, -turns
				}
				for range turns {
					e.SendMessage(win.EM_SCROLL, direction, 0)
				}
			} else {
				e.SendMessage(win.EM_LINESCROLL, 0, uintptr(-turns*int(lines)))
			}
		})
		return nil
	})
}

var candidateProc uintptr

func candidateEditNotify(h win.HWND, msg uint32, wp, lp, id, ref uintptr) uintptr {
	if msg == win.WM_NCDESTROY {
		removeSubclass.Call(uintptr(h), candidateProc, id)
	}
	result, _, _ := defSubclass.Call(uintptr(h), uintptr(msg), wp, lp)
	// EDIT resets its formatting rectangle on resize and font changes.
	if msg == win.WM_SIZE || msg == win.WM_SETFONT {
		fitCandidateLines(h)
	}
	return result
}

func fitCandidateLines(h win.HWND) {
	dc := win.GetDC(h)
	if dc == 0 {
		return
	}
	defer win.ReleaseDC(h, dc)
	old := win.SelectObject(dc, win.HGDIOBJ(win.SendMessage(h, win.WM_GETFONT, 0, 0)))
	defer win.SelectObject(dc, old)
	var tm win.TEXTMETRIC
	var rect win.RECT
	win.GetClientRect(h, &rect)
	height := rect.Bottom
	if !win.GetTextMetrics(dc, &tm) || tm.TmHeight <= 0 || height < tm.TmHeight {
		return
	}
	// EM_SETRECTNP applies a one-pixel inset to the borderless EDIT.
	rows := max(1, (height-2)/tm.TmHeight)
	rect.Top = max(0, (height-rows*tm.TmHeight)/2-1)
	rect.Bottom = min(height, rect.Top+rows*tm.TmHeight+2)
	win.SendMessage(h, win.EM_SETRECTNP, 0, uintptr(unsafe.Pointer(&rect)))
	win.InvalidateRect(h, nil, true)
}

// The edit sits inside the visible recess so Windows can still handle text
// selection, IME, the caret and the drop-down list.
func recessed(control d.Widget, height int) d.Composite {
	return d.Composite{Name: "well", MinSize: d.Size{Height: height}, MaxSize: d.Size{Height: height},
		Layout: desktopRow{columns: []int{0}, height: height, padX: 14, padY: 6}, Children: []d.Widget{control}}
}
func settingField(label string, control d.Widget) d.Composite {
	return d.Composite{Layout: desktopRow{columns: []int{max(67, len([]rune(label))*16), 0}, gap: 12, height: 40, flexMin: 106}, Children: []d.Widget{d.Label{Text: label}, recessed(control, 40)}}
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
	if msg == win.WM_COMMAND && lp != 0 && win.HIWORD(uint32(wp)) == win.EN_VSCROLL {
		// Native scrolling moves the background pixels along with the text.
		win.InvalidateRect(win.HWND(lp), nil, true)
	}
	if msg == win.WM_CTLCOLORLISTBOX {
		return p.theme.listColors(win.HDC(wp))
	}
	if h == p.well && msg == win.WM_WINDOWPOSCHANGED && lp != 0 && messageStruct[win.WINDOWPOS](lp).Flags&win.SWP_NOSIZE == 0 {
		// Repaint the matching child background patterns at the new size.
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
	win.SelectObject(dc, win.HGDIOBJ(p.theme.symbolFontSize(c.DPI(), 10)))
	win.DrawTextEx(dc, syscall.StringToUTF16Ptr("\uE70D"), -1, &r, flags|win.DT_CENTER, nil)
}
