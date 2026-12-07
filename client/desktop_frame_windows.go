package main

import (
	"fmt"
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
)

var frameWindows = map[win.HWND]*desktopApp{}
var frameProc uintptr

const resizeTimer = 0x4e48

// Walk measures and lays out every child synchronously in Windows' sizing
// loop. Keep at most one pending layout and commit the final bounds on release.
func (a *desktopApp) layoutPendingSize(h win.HWND) {
	if a.pendingSize.Hwnd == 0 {
		return
	}
	pos := a.pendingSize
	a.pendingSize = win.WINDOWPOS{}
	win.KillTimer(h, resizeTimer)
	defSubclass.Call(uintptr(h), win.WM_WINDOWPOSCHANGED, 0, uintptr(unsafe.Pointer(&pos)))
}

// LPARAM also carries small integers. Only decode it for messages whose
// Win32 contract supplies a structure address for the duration of the call.
func messageStruct[T any](param uintptr) *T {
	return *(**T)(unsafe.Pointer(&param))
}

func (a *desktopApp) windowCommand(i int) {
	h := a.window.Handle()
	command := uintptr(win.SC_MINIMIZE)
	switch i {
	case 1:
		command = win.SC_MAXIMIZE
		if win.IsZoomed(h) {
			command = win.SC_RESTORE
		}
	case 2:
		command = win.SC_CLOSE
	}
	win.PostMessage(h, win.WM_SYSCOMMAND, command, 0)
}

func (a *desktopApp) installFrame() error {
	if frameProc == 0 {
		frameProc = syscall.NewCallback(desktopFrameNotify)
	}
	root := a.window.Handle()
	if !win.SetMenu(root, 0) {
		return fmt.Errorf("无法隐藏原生菜单栏")
	}
	a.window.Menu().Dispose()
	hook := func(h win.HWND) error {
		ok, _, err := setSubclass.Call(uintptr(h), frameProc, 1, 0)
		if ok == 0 {
			return fmt.Errorf("无法初始化窗口顶栏：%w", err)
		}
		frameWindows[h] = a
		return nil
	}
	if err := hook(root); err != nil {
		return err
	}
	// Walk's form has a private client container between the frame and the bar.
	if err := hook(win.GetParent(a.header.Handle())); err != nil {
		return err
	}
	var visit func(walk.Window) error
	visit = func(w walk.Window) error {
		if err := hook(w.Handle()); err != nil {
			return err
		}
		if c, ok := w.(walk.Container); ok {
			for i := 0; i < c.Children().Len(); i++ {
				if err := visit(c.Children().At(i)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := visit(a.header); err != nil {
		return err
	}
	win.SetWindowPos(root, 0, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_NOACTIVATE|win.SWP_FRAMECHANGED)
	openMenu := walk.NewAction()
	if err := openMenu.SetShortcut(walk.Shortcut{Key: walk.KeyF10}); err != nil {
		return err
	}
	openMenu.Triggered().Attach(a.openHeaderMenu)
	return a.window.ShortcutActions().Add(openMenu)
}

func (a *desktopApp) openHeaderMenu() {
	a.menu.SetFocus()
	win.PostMessage(a.menu.Handle(), win.BM_CLICK, 0, 0)
}

func pointInWindow(h win.HWND, x, y int32) bool {
	var r win.RECT
	return win.GetWindowRect(h, &r) && x >= r.Left && x < r.Right && y >= r.Top && y < r.Bottom
}

func (a *desktopApp) maxHover(hot bool) {
	if a.maxHot != hot {
		a.maxHot = hot
		a.caption[1].Invalidate()
	}
}

func (a *desktopApp) headerHit(pos uintptr) uintptr {
	x, y := win.GET_X_LPARAM(pos), win.GET_Y_LPARAM(pos)
	h := a.window.Handle()
	var r win.RECT
	win.GetWindowRect(h, &r)
	if !win.IsZoomed(h) {
		dpi := win.GetDpiForWindow(h)
		const paddedBorder = 92 // SM_CXPADDEDBORDER
		top := win.GetSystemMetricsForDpi(win.SM_CYSIZEFRAME, dpi) + win.GetSystemMetricsForDpi(paddedBorder, dpi)
		if y >= r.Top && y < r.Top+top {
			switch {
			case x < r.Left+top:
				return win.HTTOPLEFT
			case x >= r.Right-top:
				return win.HTTOPRIGHT
			}
			return win.HTTOP
		}
	}
	if !pointInWindow(a.header.Handle(), x, y) {
		return 0
	}
	if pointInWindow(a.caption[1].Handle(), x, y) {
		return win.HTMAXBUTTON
	}
	for _, btn := range []*walk.PushButton{a.nav[0], a.nav[1], a.menu, a.caption[0], a.caption[2]} {
		if pointInWindow(btn.Handle(), x, y) {
			return win.HTCLIENT
		}
	}
	return win.HTCAPTION
}

func desktopFrameNotify(h win.HWND, msg uint32, wp, lp, id, ref uintptr) uintptr {
	a := frameWindows[h]
	root := a.window.Handle()
	if msg == win.WM_NCHITTEST {
		if hit := a.headerHit(lp); hit != 0 {
			if h == root || hit == win.HTCLIENT {
				return hit
			}
			return ^uintptr(0) // HTTRANSPARENT passes caption drags to the frame.
		}
	}
	if msg == win.WM_GETDLGCODE && (h == a.nav[0].Handle() || h == a.nav[1].Handle()) {
		v, _, _ := defSubclass.Call(uintptr(h), uintptr(msg), wp, lp)
		return v | win.DLGC_WANTARROWS
	}
	if h == root {
		switch msg {
		case win.WM_ENTERSIZEMOVE:
			a.resizing = true
			a.minTrack = win.POINT{}
		case win.WM_GETMINMAXINFO:
			if a.resizing && lp != 0 {
				info := messageStruct[win.MINMAXINFO](lp)
				if a.minTrack.X == 0 {
					defSubclass.Call(uintptr(h), uintptr(msg), wp, lp)
					a.minTrack = info.PtMinTrackSize
				} else {
					info.PtMinTrackSize = a.minTrack
				}
				return 0
			}
		case win.WM_DPICHANGED:
			a.layoutPendingSize(h)
			a.minTrack = win.POINT{}
		case win.WM_EXITSIZEMOVE:
			a.layoutPendingSize(h)
			a.resizing = false
			win.RedrawWindow(a.modules[a.active].Handle(), nil, 0, win.RDW_ERASE|win.RDW_INVALIDATE|win.RDW_ALLCHILDREN)
		case win.WM_TIMER:
			if wp == resizeTimer {
				a.layoutPendingSize(h)
				return 0
			}
			if wp == candidateTimer {
				a.warp.indexCandidates()
				return 0
			}
		case win.WM_NCLBUTTONDOWN, win.WM_NCLBUTTONDBLCLK:
			if wp == win.HTMAXBUTTON {
				a.maxPressed = true
				a.maxHover(true)
				win.SetCapture(h)
				a.caption[1].Invalidate()
				return 0
			}
		case win.WM_NCMOUSEMOVE:
			if wp == win.HTMAXBUTTON && !a.maxHot {
				a.maxHover(true)
				tme := win.TRACKMOUSEEVENT{DwFlags: win.TME_LEAVE | win.TME_NONCLIENT, HwndTrack: h}
				tme.CbSize = uint32(unsafe.Sizeof(tme))
				win.TrackMouseEvent(&tme)
			} else if wp != win.HTMAXBUTTON {
				a.maxHover(false)
			}
		case win.WM_NCMOUSELEAVE:
			a.maxHover(false)
		case win.WM_MOUSEMOVE, win.WM_LBUTTONUP:
			if a.maxPressed {
				pt := win.POINT{X: win.GET_X_LPARAM(lp), Y: win.GET_Y_LPARAM(lp)}
				win.ClientToScreen(h, &pt)
				inside := pointInWindow(a.caption[1].Handle(), pt.X, pt.Y)
				a.maxHover(inside)
				if msg == win.WM_LBUTTONUP {
					a.maxPressed = false
					win.ReleaseCapture()
					a.caption[1].Invalidate()
					if inside {
						a.windowCommand(1)
					}
				}
				return 0
			}
		case win.WM_CAPTURECHANGED, win.WM_CANCELMODE:
			if a.maxPressed {
				a.maxPressed = false
				a.maxHover(false)
				a.caption[1].Invalidate()
			}
		case win.WM_INITMENUPOPUP:
			if lp>>16 == 0 && win.HMENU(wp) != win.GetSystemMenu(h, false) {
				a.stylePopupMenu(win.HMENU(wp))
			}
		case win.WM_ENTERIDLE:
			if wp == 2 && lp != 0 {
				a.roundPopupMenu(win.HWND(lp))
			}
		case win.WM_MEASUREITEM:
			if lp != 0 && a.measureMenuItem(messageStruct[win.MEASUREITEMSTRUCT](lp)) {
				return 1
			}
		case win.WM_DRAWITEM:
			if lp != 0 && a.drawMenuItem(messageStruct[win.DRAWITEMSTRUCT](lp)) {
				return 1
			}
		case win.WM_NCCALCSIZE:
			if lp != 0 {
				// A RECT is first in NCCALCSIZE_PARAMS and is also used for wParam=0.
				r := messageStruct[win.RECT](lp)
				top := r.Top
				defSubclass.Call(uintptr(h), uintptr(msg), wp, lp)
				r.Top = top
				if win.IsZoomed(h) {
					var m win.MONITORINFO
					m.CbSize = uint32(unsafe.Sizeof(m))
					if win.GetMonitorInfo(win.MonitorFromWindow(h, win.MONITOR_DEFAULTTONEAREST), &m) {
						r.Top = max(top, m.RcWork.Top)
					}
				}
				return 0
			}
		case win.WM_WINDOWPOSCHANGED, win.WM_SIZE:
			if a.resizing && msg == win.WM_WINDOWPOSCHANGED && lp != 0 {
				pos := messageStruct[win.WINDOWPOS](lp)
				if pos.Flags&(win.SWP_NOSIZE|win.SWP_SHOWWINDOW|win.SWP_HIDEWINDOW|win.SWP_FRAMECHANGED) == 0 {
					if a.pendingSize.Hwnd != 0 || win.SetTimer(h, resizeTimer, 16, 0) != 0 {
						a.pendingSize = *pos
						return 0
					}
				}
			}
			label := "最大化"
			if win.IsZoomed(h) {
				label = "还原"
			}
			if b := a.caption[1]; b.Text() != label {
				b.SetText(label)
				b.SetToolTipText(label)
				b.Invalidate()
			}
		case win.WM_SYSCOMMAND:
			if wp&0xfff0 == win.SC_KEYMENU {
				switch lp {
				case 0, 'f', 's', 'h', 'm':
					a.openHeaderMenu()
					return 0
				}
			}
		case win.WM_NCDESTROY:
			if a.theme.menuBrush != 0 {
				win.DeleteObject(win.HGDIOBJ(a.theme.menuBrush))
				a.theme.menuBrush = 0
			}
		}
	}
	if msg == win.WM_NCDESTROY {
		delete(frameWindows, h)
		removeSubclass.Call(uintptr(h), frameProc, id)
	}
	v, _, _ := defSubclass.Call(uintptr(h), uintptr(msg), wp, lp)
	return v
}
