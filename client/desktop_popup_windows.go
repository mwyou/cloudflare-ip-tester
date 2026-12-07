package main

import (
	"fmt"
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

type comboBoxInfo struct {
	size              uint32
	item, button      win.RECT
	buttonState       uint32
	combo, edit, list win.HWND
}

type desktopPopup struct {
	combo *desktopChoice
	theme *desktopTheme
}

var listPainters = map[win.HWND]desktopPopup{}
var listProc uintptr

func hookComboList(c *desktopChoice, t *desktopTheme) error {
	var info comboBoxInfo
	info.size = uint32(unsafe.Sizeof(info))
	if win.SendMessage(c.Handle(), win.CB_GETCOMBOBOXINFO, 0, uintptr(unsafe.Pointer(&info))) == 0 || info.list == 0 {
		return fmt.Errorf("无法取得下拉列表")
	}
	if listProc == 0 {
		listProc = syscall.NewCallback(desktopListNotify)
	}
	ok, _, err := setSubclass.Call(uintptr(info.list), listProc, 1, 0)
	if ok == 0 {
		return err
	}
	listPainters[info.list] = desktopPopup{c, t}
	return nil
}

func fillDesktopRect(dc win.HDC, rc *win.RECT, c walk.Color) {
	win.SetBkColor(dc, win.COLORREF(c))
	const opaque = 2
	extTextOut.Call(uintptr(dc), 0, 0, opaque, uintptr(unsafe.Pointer(rc)), 0, 0, 0)
}

func (t *desktopTheme) popupFace() walk.Color {
	return blend(t.surface(), walk.RGB(255, 255, 255), .48)
}

func (t *desktopTheme) popupBrush() win.HBRUSH {
	if t.menuBrush == 0 {
		t.menuBrush = win.CreateBrushIndirect(&win.LOGBRUSH{LbStyle: win.BS_SOLID, LbColor: win.COLORREF(t.popupFace())})
	}
	return t.menuBrush
}

func (t *desktopTheme) listColors(dc win.HDC) uintptr {
	win.SetTextColor(dc, win.COLORREF(t.ink()))
	win.SetBkColor(dc, win.COLORREF(t.popupFace()))
	return uintptr(t.popupBrush())
}

// Keep the system menu loop, including arrow keys, Escape and screen-reader names.
// Walk supplies the item IDs and routes WM_COMMAND to the original actions.
func (a *desktopApp) stylePopupMenu(menu win.HMENU) {
	if a.menuLabels == nil {
		a.menuLabels = map[uint32]string{}
	}
	mi := win.MENUINFO{FMask: win.MIM_BACKGROUND, HbrBack: a.theme.popupBrush()}
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	win.SetMenuInfo(menu, &mi)
	for i, n := int32(0), win.GetMenuItemCount(menu); i < n; i++ {
		var label [128]uint16
		item := win.MENUITEMINFO{FMask: win.MIIM_FTYPE | win.MIIM_ID | win.MIIM_STRING, DwTypeData: &label[0], Cch: uint32(len(label))}
		item.CbSize = uint32(unsafe.Sizeof(item))
		if !win.GetMenuItemInfo(menu, uint32(i), 1, &item) || item.FType&win.MFT_OWNERDRAW != 0 {
			continue
		}
		if item.FType&win.MFT_SEPARATOR != 0 {
			item.FMask, item.FType, item.DwItemData = win.MIIM_FTYPE|win.MIIM_DATA, win.MFT_SEPARATOR|win.MFT_OWNERDRAW, menuGap
			win.SetMenuItemInfo(menu, uint32(i), true, &item)
			continue
		}
		if label[0] == 0 {
			continue
		}
		a.menuLabels[item.WID] = syscall.UTF16ToString(label[:])
		item.FMask, item.FType = win.MIIM_FTYPE, item.FType|win.MFT_OWNERDRAW
		win.SetMenuItemInfo(menu, uint32(i), true, &item)
	}
}

const menuGap = 0x4750

var menuFrameProc uintptr
var menuFrames = map[win.HWND]*desktopTheme{}

func (a *desktopApp) roundPopupMenu(h win.HWND) {
	if _, ok := menuFrames[h]; ok {
		return
	}
	var class [32]uint16
	if _, e := win.GetClassName(h, &class[0], len(class)); e != nil || syscall.UTF16ToString(class[:]) != "#32768" {
		return
	}
	if menuFrameProc == 0 {
		menuFrameProc = syscall.NewCallback(menuFrameNotify)
	}
	ok, _, _ := setSubclass.Call(uintptr(h), menuFrameProc, 1, 0)
	if ok == 0 {
		return
	}
	menuFrames[h] = &a.theme
	roundPopup(h)
	win.RedrawWindow(h, nil, 0, win.RDW_FRAME|win.RDW_INVALIDATE)
}

const popupCorner = 8

func roundPopup(h win.HWND) {
	var r win.RECT
	win.GetWindowRect(h, &r)
	if r.Right <= r.Left || r.Bottom <= r.Top {
		return
	}
	corner := uintptr(walk.IntFrom96DPI(2*popupCorner, int(win.GetDpiForWindow(h))))
	region, _, _ := createRoundedRegion.Call(0, 0, uintptr(r.Right-r.Left+1), uintptr(r.Bottom-r.Top+1), corner, corner)
	if region != 0 {
		if ok, _, _ := setWindowRegion.Call(uintptr(h), region, 0); ok == 0 {
			win.DeleteObject(win.HGDIOBJ(region))
		}
	}
}

func menuFrameNotify(h win.HWND, msg uint32, wp, lp, id, ref uintptr) uintptr {
	if msg == win.WM_NCDESTROY {
		delete(menuFrames, h)
		removeSubclass.Call(uintptr(h), menuFrameProc, id)
	}
	v, _, _ := defSubclass.Call(uintptr(h), uintptr(msg), wp, lp)
	if theme := menuFrames[h]; theme != nil {
		theme.paintPopupFrame(h, msg, wp, lp)
	}
	return v
}

func (t *desktopTheme) paintPopupFrame(h win.HWND, msg uint32, wp, lp uintptr) {
	var dc win.HDC
	switch {
	case msg == win.WM_NCPAINT:
		handle, _, _ := getPopupWindowDC.Call(uintptr(h))
		dc = win.HDC(handle)
		defer win.ReleaseDC(h, dc)
	case msg == win.WM_PRINT && lp&win.PRF_NONCLIENT != 0:
		dc = win.HDC(wp)
	default:
		return
	}
	if dc == 0 {
		return
	}
	saved := win.SaveDC(dc)
	defer win.RestoreDC(dc, saved)
	var r, c win.RECT
	win.GetWindowRect(h, &r)
	win.GetClientRect(h, &c)
	var origin win.POINT
	win.ClientToScreen(h, &origin)
	x, y := origin.X-r.Left, origin.Y-r.Top
	right := x + c.Right
	if win.GetWindowLong(h, win.GWL_STYLE)&win.WS_VSCROLL != 0 {
		bar := win.GetSystemMetricsForDpi(win.SM_CXVSCROLL, win.GetDpiForWindow(h))
		if win.GetWindowLong(h, win.GWL_EXSTYLE)&win.WS_EX_LEFTSCROLLBAR != 0 {
			x -= bar
		} else {
			right += bar
		}
	}
	win.ExcludeClipRect(dc, x, y, right, y+c.Bottom)
	edge := blend(t.ink(), t.surface(), .60)
	pen := win.ExtCreatePen(win.PS_COSMETIC|win.PS_SOLID, 1, &win.LOGBRUSH{LbColor: win.COLORREF(edge)}, 0, nil)
	if pen == 0 {
		return
	}
	old := win.SelectObject(dc, win.HGDIOBJ(pen))
	win.SelectObject(dc, win.HGDIOBJ(t.popupBrush()))
	arc := int32(walk.IntFrom96DPI(2*popupCorner, int(win.GetDpiForWindow(h))))
	win.RoundRect(dc, 0, 0, r.Right-r.Left, r.Bottom-r.Top, arc, arc)
	win.SelectObject(dc, old)
	win.DeleteObject(win.HGDIOBJ(pen))
}

func (a *desktopApp) measureMenuItem(m *win.MEASUREITEMSTRUCT) bool {
	const odtMenu = 1
	if m.CtlType == odtMenu && m.ItemData == menuGap {
		m.ItemWidth, m.ItemHeight = 1, uint32(walk.IntFrom96DPI(9, a.window.DPI()))
		return true
	}
	if m.CtlType != odtMenu || a.menuLabels[uint32(m.ItemID)] == "" {
		return false
	}
	dpi := a.window.DPI()
	m.ItemWidth, m.ItemHeight = uint32(walk.IntFrom96DPI(192, dpi)), uint32(walk.IntFrom96DPI(36, dpi))
	return true
}

func (a *desktopApp) drawMenuItem(d *win.DRAWITEMSTRUCT) bool {
	if d.CtlType == 1 && d.ItemData == menuGap {
		fillDesktopRect(d.HDC, &d.RcItem, a.theme.popupFace())
		line := d.RcItem
		pad := int32(walk.IntFrom96DPI(12, a.window.DPI()))
		line.Left, line.Right = line.Left+pad, line.Right-pad
		line.Top = (line.Top + line.Bottom) / 2
		line.Bottom = line.Top + 1
		fillDesktopRect(d.HDC, &line, blend(a.theme.popupFace(), a.theme.ink(), .20))
		return true
	}
	label := a.menuLabels[uint32(d.ItemID)]
	if d.CtlType != 1 || label == "" {
		return false
	}
	dc := d.HDC
	saved := win.SaveDC(dc)
	defer win.RestoreDC(dc, saved)
	fillDesktopRect(dc, &d.RcItem, a.theme.popupFace())
	win.SelectObject(dc, win.HGDIOBJ(win.SendMessage(a.menu.Handle(), win.WM_GETFONT, 0, 0)))
	// WinUser.h ODS_SELECTED, ODS_GRAYED and ODS_DISABLED.
	a.theme.popupRow(dc, d.RcItem, a.window.DPI(), syscall.StringToUTF16Ptr(label), d.ItemState&1 != 0, d.ItemState&6 != 0, false)
	return true
}

var setDCBrushColor = windows.NewLazySystemDLL("gdi32.dll").NewProc("SetDCBrushColor")

func (t *desktopTheme) popupRow(dc win.HDC, row win.RECT, dpi int, label *uint16, selected, disabled, checked bool) {
	pad := int32(walk.IntFrom96DPI(12, dpi))
	ink := t.ink()
	if selected {
		highlight := row
		highlight.Left, highlight.Right = row.Left+pad/3, row.Right-pad/3
		highlight.Top, highlight.Bottom = row.Top+2, row.Bottom-2
		win.SelectObject(dc, win.GetStockObject(win.NULL_PEN))
		win.SelectObject(dc, win.GetStockObject(win.DC_BRUSH))
		setDCBrushColor.Call(uintptr(dc), uintptr(blend(t.popupFace(), t.accent(), .13)))
		win.RoundRect(dc, highlight.Left, highlight.Top, highlight.Right, highlight.Bottom, pad, pad)
		ink = t.accentInk()
	}
	if disabled {
		ink = blend(ink, t.surface(), .45)
	}
	win.SetTextColor(dc, win.COLORREF(ink))
	win.SetBkMode(dc, win.TRANSPARENT)
	row.Left += pad
	row.Right -= pad
	flags := uint32(win.DT_SINGLELINE | win.DT_VCENTER | win.DT_NOPREFIX | win.DT_END_ELLIPSIS)
	if checked {
		mark := row
		win.DrawTextEx(dc, syscall.StringToUTF16Ptr("✓"), -1, &mark, flags|win.DT_RIGHT, nil)
		row.Right -= pad * 3 / 2
	}
	win.DrawTextEx(dc, label, -1, &row, flags, nil)
}

func desktopListNotify(h win.HWND, msg uint32, wp, lp, id, ref uintptr) uintptr {
	p := listPainters[h]
	switch msg {
	case win.WM_MOUSEMOVE:
		if wp == 0 {
			current := win.SendMessage(h, win.LB_GETCURSEL, 0, 0)
			var row win.RECT
			x, y := win.GET_X_LPARAM(lp), win.GET_Y_LPARAM(lp)
			if int32(current) >= 0 && int32(win.SendMessage(h, win.LB_GETITEMRECT, current, uintptr(unsafe.Pointer(&row)))) >= 0 &&
				x >= row.Left && x < row.Right && y >= row.Top && y < row.Bottom {
				return 0
			}
		}
	case win.WM_WINDOWPOSCHANGING:
		if lp != 0 && p.combo.dropped {
			pos := messageStruct[win.WINDOWPOS](lp)
			// Show the native list as it receives its final bounds. The combo
			// retains capture and handles selection without a blocking slide.
			if pos.Flags&(win.SWP_NOMOVE|win.SWP_NOSIZE|win.SWP_HIDEWINDOW) == 0 && !win.IsWindowVisible(h) {
				pos.Flags |= win.SWP_SHOWWINDOW | win.SWP_NOACTIVATE
			}
			if p.combo.Parent().Name() != "well" {
				break
			}
			var combo, well win.RECT
			win.GetWindowRect(p.combo.Handle(), &combo)
			win.GetWindowRect(p.combo.Parent().Handle(), &well)
			if pos.Flags&win.SWP_NOMOVE == 0 && pos.X == combo.Left {
				pos.X = well.Left
				if pos.Y >= combo.Bottom-1 {
					pos.Y += well.Bottom - combo.Bottom + 2
				} else {
					pos.Y -= combo.Top - well.Top + 2
				}
			}
			if pos.Flags&win.SWP_NOSIZE == 0 {
				pos.Cx = max(pos.Cx, well.Right-well.Left)
			}
			if pos.Flags&(win.SWP_NOMOVE|win.SWP_NOSIZE) == 0 {
				var m win.MONITORINFO
				m.CbSize = uint32(unsafe.Sizeof(m))
				if win.GetMonitorInfo(win.MonitorFromWindow(p.combo.Handle(), win.MONITOR_DEFAULTTONEAREST), &m) {
					pos.X = max(m.RcWork.Left, min(pos.X, m.RcWork.Right-pos.Cx))
					pos.Y = max(m.RcWork.Top, min(pos.Y, m.RcWork.Bottom-pos.Cy))
				}
			}
		}
	case win.WM_NCDESTROY:
		delete(listPainters, h)
		removeSubclass.Call(uintptr(h), listProc, id)
	}
	v, _, _ := defSubclass.Call(uintptr(h), uintptr(msg), wp, lp)
	if msg == win.WM_SIZE {
		roundPopup(h)
	} else if msg == win.WM_NCPAINT || msg == win.WM_PRINT {
		p.theme.paintPopupFrame(h, msg, wp, lp)
	}
	return v
}
