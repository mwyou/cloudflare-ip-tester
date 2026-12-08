package main

import (
	"fmt"
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
	d "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

// A Win32 COMBOBOX must request owner-drawn rows at creation. Windows still
// owns the popup, strings, accessibility, keyboard navigation and edit field.
type choiceField struct {
	AssignTo      **desktopChoice
	Model         []string
	CurrentIndex  int
	Value         string
	Editable      bool
	Accessibility d.Accessibility
	StretchFactor int
}

type desktopChoice struct {
	walk.WidgetBase
	theme             *desktopTheme
	editable, dropped bool
	committed         int
	changed           walk.EventPublisher
}

func (f choiceField) Create(b *d.Builder) error {
	c := &desktopChoice{editable: f.Editable, committed: -1}
	style := uint32(win.CBS_DROPDOWNLIST)
	if f.Editable {
		style = win.CBS_DROPDOWN | win.CBS_AUTOHSCROLL | win.WS_CLIPCHILDREN
	}
	if err := walk.InitWidget(c, b.Parent(), "COMBOBOX", style|win.WS_VISIBLE|win.WS_TABSTOP|win.WS_VSCROLL|win.CBS_OWNERDRAWFIXED|win.CBS_HASSTRINGS, 0); err != nil {
		return err
	}
	*f.AssignTo = c
	return b.InitWidget(d.ComboBox{Accessibility: f.Accessibility, StretchFactor: f.StretchFactor}, c, func() error {
		if err := c.SetModel(f.Model); err != nil {
			return err
		}
		if f.Editable {
			c.SetText(f.Value)
		} else if len(f.Model) > 0 {
			c.SetCurrentIndex(f.CurrentIndex)
		}
		return nil
	})
}

func (c *desktopChoice) SetModel(items []string) error {
	c.SendMessage(win.CB_RESETCONTENT, 0, 0)
	c.committed = -1
	for _, item := range items {
		if int32(c.SendMessage(win.CB_ADDSTRING, 0, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(item))))) < 0 {
			return fmt.Errorf("无法添加下拉选项 %q", item)
		}
	}
	return nil
}

func (c *desktopChoice) CurrentIndex() int                { return int(int32(c.SendMessage(win.CB_GETCURSEL, 0, 0))) }
func (c *desktopChoice) CurrentIndexChanged() *walk.Event { return c.changed.Event() }
func (c *desktopChoice) SetCurrentIndex(i int) {
	c.SendMessage(win.CB_SETCURSEL, uintptr(i), 0)
	c.commit()
}
func (c *desktopChoice) commit() {
	if i := c.CurrentIndex(); i != c.committed {
		c.committed = i
		c.changed.Publish()
	}
}
func (c *desktopChoice) Text() string {
	n := c.SendMessage(win.WM_GETTEXTLENGTH, 0, 0)
	buffer := make([]uint16, n+1)
	c.SendMessage(win.WM_GETTEXT, n+1, uintptr(unsafe.Pointer(&buffer[0])))
	return syscall.UTF16ToString(buffer)
}
func (c *desktopChoice) SetText(text string) {
	c.SendMessage(win.WM_SETTEXT, 0, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(text))))
}

func (c *desktopChoice) NeedsWmSize() bool { return true }

func (c *desktopChoice) setItemHeights(dpi int) {
	c.SendMessage(win.CB_SETITEMHEIGHT, 0, uintptr(walk.IntFrom96DPI(32, dpi)))
	c.SendMessage(win.CB_SETITEMHEIGHT, ^uintptr(0), uintptr(walk.IntFrom96DPI(20, dpi)))
}

func (c *desktopChoice) ApplyDPI(dpi int) {
	c.WidgetBase.ApplyDPI(dpi)
	c.setItemHeights(dpi)
}

type choiceLayoutItem struct {
	walk.LayoutItemBase
	size walk.Size
}

func (c *desktopChoice) CreateLayoutItem(ctx *walk.LayoutContext) walk.LayoutItem {
	return &choiceLayoutItem{size: walk.SizeFrom96DPI(walk.Size{Width: 120, Height: 24}, ctx.DPI())}
}
func (li *choiceLayoutItem) LayoutFlags() walk.LayoutFlags { return walk.GrowableHorz }
func (li *choiceLayoutItem) MinSize() walk.Size            { return li.size }
func (li *choiceLayoutItem) IdealSize() walk.Size          { return li.size }

func (c *desktopChoice) WndProc(h win.HWND, msg uint32, wp, lp uintptr) uintptr {
	switch msg {
	case win.WM_COMMAND:
		if win.HWND(lp) != c.Handle() {
			break // The combo still needs notifications from its own list and edit.
		}
		switch win.HIWORD(uint32(wp)) {
		case win.CBN_DROPDOWN:
			c.dropped = true
		case win.CBN_SELENDOK:
			c.commit()
		case win.CBN_SELENDCANCEL:
			if !c.editable {
				c.SendMessage(win.CB_SETCURSEL, uintptr(c.committed), 0)
			}
		case win.CBN_CLOSEUP:
			c.dropped = false
		case win.CBN_SELCHANGE:
			if !c.dropped {
				c.commit()
			}
		}
		return 0
	case win.WM_DRAWITEM:
		if c.theme != nil && lp != 0 && h != c.Handle() {
			item := messageStruct[win.DRAWITEMSTRUCT](lp)
			// ODS_COMBOBOXEDIT is 0x1000 in WinUser.h. The closed field
			// handles its own face and the list only requests changed rows.
			if item.ItemState&0x1000 != 0 {
				if p := fieldPainters[c.Handle()]; p != nil {
					p.drawCombo(item.HDC)
				}
				return 1
			}
			dc := item.HDC
			saved := win.SaveDC(dc)
			defer win.RestoreDC(dc, saved)
			fillDesktopRect(dc, &item.RcItem, c.theme.surface())
			if item.ItemID >= 0 {
				index := uintptr(item.ItemID)
				if n := int32(c.SendMessage(win.CB_GETLBTEXTLEN, index, 0)); n >= 0 {
					label := make([]uint16, int(n)+1)
					c.SendMessage(win.CB_GETLBTEXT, index, uintptr(unsafe.Pointer(&label[0])))
					win.SelectObject(dc, win.HGDIOBJ(c.SendMessage(win.WM_GETFONT, 0, 0)))
					c.theme.popupRow(dc, item.RcItem, c.DPI(), &label[0], item.ItemState&1 != 0, item.ItemState&6 != 0, int(item.ItemID) == c.committed)
				}
			}
			return 1
		}
	}
	return c.WidgetBase.WndProc(h, msg, wp, lp)
}
