package main

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
	d "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

type surfaceKey struct {
	dpi, radius, margin            int
	inset, hover, focused, primary bool
}

// Paint a Gaussian-blurred pair of shadows around a single-color face. The
// nine-slice keeps both the blur and the corner radius independent of width.
const tileSize = 160

func roundedDistance(x, y, r, margin float64) float64 {
	qx := math.Abs(x-tileSize/2) - (tileSize/2 - margin - r)
	qy := math.Abs(y-tileSize/2) - (tileSize/2 - margin - r)
	return math.Hypot(max(qx, 0), max(qy, 0)) + min(max(qx, qy), 0) - r
}
func surfaceBitmap(width, height int) (win.HBITMAP, []uint32) {
	header := win.BITMAPINFOHEADER{BiSize: uint32(unsafe.Sizeof(win.BITMAPINFOHEADER{})), BiWidth: int32(width), BiHeight: -int32(height), BiPlanes: 1, BiBitCount: 32, BiCompression: win.BI_RGB}
	var data unsafe.Pointer
	b := win.CreateDIBSection(0, &header, win.DIB_RGB_COLORS, &data, 0, 0)
	if b == 0 {
		return 0, nil
	}
	return b, unsafe.Slice((*uint32)(data), width*height)
}
func (t *desktopTheme) tile(key surfaceKey) win.HBITMAP {
	if b := t.tiles[key]; b != 0 {
		return b
	}
	edge := key.edge()
	size := 2*edge + 1
	b, pixels := surfaceBitmap(size, size)
	if b == 0 {
		return 0
	}
	r, m := float64(key.radius), float64(key.margin)
	offset := []float64{5, 8, 10}[t.cfg.Neu.Depth]
	if key.inset {
		offset *= .36
	}
	if !key.inset && m > 0 {
		offset = min(offset, m*.55)
	}
	if key.hover {
		offset /= 2
	}
	white, grey := walk.RGB(255, 255, 255), walk.RGB(184, 188, 194)
	if key.focused {
		grey = blend(grey, t.accent(), .30)
	}
	base := t.surface()
	coverage := func(d float64) float64 { return .5 * math.Erfc(d/(offset*math.Sqrt2)) }
	// Sample the two caps at their original resolution. The flat middle of
	// each stripe needs just one pixel for the nine-slice stretch.
	full := walk.IntFrom96DPI(tileSize, key.dpi)
	scale := float64(full) / tileSize
	axis := make([]float64, size)
	for i := range axis {
		x := i
		if i == edge {
			x = full / 2
		} else if i > edge {
			x += full - size
		}
		axis[i] = (float64(x) + .5) / scale
	}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			px, py := axis[x], axis[y]
			dist := roundedDistance(px, py, r, m)
			light := roundedDistance(px+offset, py+offset, r, m)
			dark := roundedDistance(px-offset, py-offset, r, m)
			outer, inner := base, base
			if key.inset {
				inner = blend(inner, white, coverage(-light))
				inner = blend(inner, grey, coverage(-dark))
			} else {
				outer = blend(outer, white, coverage(light))
				outer = blend(outer, grey, coverage(dark))
				// Feather along the actual rounded face so the bitmap's rectangular
				// margin stays invisible against the surrounding material.
				f := max(0, min(1, (m-dist)/max(3, m*.70)))
				outer = blend(base, outer, f*f*(3-2*f))
			}
			if key.primary {
				inner = blend(t.accent(), t.accentInk(), .30)
				if key.hover {
					inner = t.accentInk()
				}
			}
			c := blend(outer, inner, .5-dist*scale)
			pixels[y*size+x] = uint32(c.R())<<16 | uint32(c.G())<<8 | uint32(c.B())
		}
	}
	if t.tiles == nil {
		t.tiles = map[surfaceKey]win.HBITMAP{}
	}
	t.tiles[key] = b
	return b
}

func (k surfaceKey) edge() int {
	return walk.IntFrom96DPI(k.margin+k.radius+12, k.dpi)
}

func (t *desktopTheme) drawSurface(dc win.HDC, b walk.Rectangle, key surfaceKey) {
	bmp := t.tile(key)
	if bmp == 0 || b.Width < 1 || b.Height < 1 {
		return
	}
	mem := win.CreateCompatibleDC(dc)
	if mem == 0 {
		return
	}
	defer win.DeleteDC(mem)
	old := win.SelectObject(mem, win.HGDIOBJ(bmp))
	defer win.SelectObject(mem, old)
	mode := win.SetStretchBltMode(dc, win.COLORONCOLOR)
	defer win.SetStretchBltMode(dc, mode)
	edge := key.edge()
	xcap, ycap := min(edge, b.Width/2), min(edge, b.Height/2)
	cuts := [4]int{0, edge, edge + 1, 2*edge + 1}
	xs := [4]int{b.X, b.X + xcap, b.X + b.Width - xcap, b.X + b.Width}
	ys := [4]int{b.Y, b.Y + ycap, b.Y + b.Height - ycap, b.Y + b.Height}
	for y := 0; y < 3; y++ {
		for x := 0; x < 3; x++ {
			if xs[x+1] > xs[x] && ys[y+1] > ys[y] {
				left, top, w, h := int32(xs[x]), int32(ys[y]), int32(xs[x+1]-xs[x]), int32(ys[y+1]-ys[y])
				sx, sy, sw, sh := int32(cuts[x]), int32(cuts[y]), int32(cuts[x+1]-cuts[x]), int32(cuts[y+1]-cuts[y])
				win.StretchBlt(dc, left, top, w, h, mem, sx, sy, sw, sh, win.SRCCOPY)
			}
		}
	}
}

func (t *desktopTheme) releasePaint() {
	for _, b := range t.switches {
		win.DeleteObject(win.HGDIOBJ(b))
	}
	t.switches = nil
	for _, b := range t.tiles {
		win.DeleteObject(win.HGDIOBJ(b))
	}
	t.tiles = nil
	for _, b := range t.graphics {
		b.Dispose()
	}
	t.graphics = nil
	for _, f := range t.symbols {
		win.DeleteObject(win.HGDIOBJ(f))
	}
	t.symbols = nil
}

var commonControls = windows.NewLazySystemDLL("comctl32.dll")
var extTextOut = windows.NewLazySystemDLL("gdi32.dll").NewProc("ExtTextOutW")
var setSubclass = commonControls.NewProc("SetWindowSubclass")
var removeSubclass = commonControls.NewProc("RemoveWindowSubclass")
var defSubclass = commonControls.NewProc("DefSubclassProc")
var paintProc uintptr

type desktopButtonPaint struct {
	app       *desktopApp
	buttons   map[win.HWND]*walk.PushButton
	card      bool
	table     bool
	tableFont win.HFONT
}

var paintParents = map[win.HWND]*desktopButtonPaint{}

func (a *desktopApp) installPainting(root walk.Window) error {
	// Each opaque container and native button paints its own bounds.
	if paintProc == 0 {
		paintProc = syscall.NewCallback(desktopButtonNotify)
	}
	var visit func(walk.Window) error
	visit = func(w walk.Window) error {
		if c, ok := w.(walk.Container); ok {
			// The private composites used by forms and scroll views also own a
			// client area. Clip their children when erasing exposed background.
			for _, h := range []win.HWND{w.Handle(), c.AsContainerBase().Handle()} {
				if style := win.GetWindowLong(h, win.GWL_STYLE); style&win.WS_CLIPCHILDREN == 0 {
					win.SetWindowLong(h, win.GWL_STYLE, style|win.WS_CLIPCHILDREN)
				}
			}
		}
		if cb, ok := w.(*desktopChoice); ok {
			cb.theme = &a.theme
			if err := hookComboList(cb, &a.theme); err != nil {
				return err
			}
			if err := hookField(cb, &a.theme, cb); err != nil {
				return err
			}
		}
		if w.Name() == "well" {
			if err := hookField(w, &a.theme, nil); err != nil {
				return err
			}
		}
		if edit, ok := w.(*walk.NumberEdit); ok && edit.Parent().Name() == "well" {
			if err := hookField(w, &a.theme, nil); err != nil {
				return err
			}
		}
		if widget, ok := w.(walk.Widget); ok && widget.Parent() != nil && widget.Parent().Name() == "well" {
			widget.FocusedChanged().Attach(func() { win.InvalidateRect(widget.Parent().Handle(), nil, true); widget.Invalidate() })
		}
		b, isButton := w.(*walk.PushButton)
		_, isTable := w.(*walk.TableView)
		isPanel := w.Name() == "sheet" || w.Name() == "meter"
		if w == root || isPanel || isTable || isButton && b.Name() != "" {
			h := win.GetParent(w.Handle())
			if !isButton {
				h = w.Handle()
			}
			p := paintParents[h]
			if p == nil {
				ok, _, err := setSubclass.Call(uintptr(h), paintProc, 1, 0)
				if ok == 0 {
					return fmt.Errorf("无法初始化按钮外观：%w", err)
				}
				p = &desktopButtonPaint{app: a, buttons: map[win.HWND]*walk.PushButton{}}
				paintParents[h] = p
			}
			if isButton {
				p.buttons[b.Handle()] = b
			} else {
				p.card, p.table = isPanel, isTable
			}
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
	return visit(root)
}
func desktopButtonNotify(hwnd win.HWND, msg uint32, wp, lp, id, ref uintptr) uintptr {
	if msg == win.WM_DPICHANGED {
		result, _, _ := defSubclass.Call(uintptr(hwnd), uintptr(msg), wp, lp)
		paintParents[hwnd].app.theme.applyTextFonts(hwnd)
		return result
	}
	if msg == win.WM_CTLCOLORLISTBOX {
		return paintParents[hwnd].app.theme.listColors(win.HDC(wp))
	}
	if p := paintParents[hwnd]; p != nil && p.card {
		switch msg {
		case win.WM_ERASEBKGND, win.WM_PRINTCLIENT:
			if wp != 0 {
				var r win.RECT
				win.GetClientRect(hwnd, &r)
				p.app.theme.drawSurface(win.HDC(wp), walk.Rectangle{Width: int(r.Right), Height: int(r.Bottom)}, surfaceKey{dpi: int(win.GetDpiForWindow(hwnd)), radius: 16, margin: 10})
				return 1
			}
		case win.WM_WINDOWPOSCHANGED:
			if lp != 0 && messageStruct[win.WINDOWPOS](lp).Flags&win.SWP_NOSIZE == 0 {
				win.InvalidateRect(hwnd, nil, true)
			}
		}
	}
	if msg == win.WM_NOTIFY && lp != 0 {
		p := paintParents[hwnd]
		h := messageStruct[win.NMHDR](lp)
		if p != nil && h.Code == win.NM_CUSTOMDRAW {
			if p.table {
				// Walk selects its body font again for each native list subitem.
				result, _, _ := defSubclass.Call(uintptr(hwnd), uintptr(msg), wp, lp)
				draw := messageStruct[win.NMCUSTOMDRAW](lp)
				if draw.DwDrawStage == win.CDDS_ITEMPREPAINT|win.CDDS_SUBITEM && result&win.CDRF_NEWFONT != 0 && p.tableFont != 0 {
					win.SelectObject(draw.Hdc, win.HGDIOBJ(p.tableFont))
				}
				return result
			}
			if btn := p.buttons[h.HwndFrom]; btn != nil {
				draw := messageStruct[win.NMCUSTOMDRAW](lp)
				if draw.DwDrawStage == win.CDDS_PREPAINT {
					p.app.paintButton(btn, draw)
					return win.CDRF_SKIPDEFAULT
				}
			}
		}
	}
	if msg == win.WM_NCDESTROY {
		delete(paintParents, hwnd)
		removeSubclass.Call(uintptr(hwnd), paintProc, id)
	}
	v, _, _ := defSubclass.Call(uintptr(hwnd), uintptr(msg), wp, lp)
	return v
}
func (a *desktopApp) paintButton(btn *walk.PushButton, draw *win.NMCUSTOMDRAW) {
	t := &a.theme
	dpi := btn.DPI()
	bg := t.surface()
	role := btn.Name()
	active := a.active >= 0 && btn == a.nav[a.active] || role == "segment" && btn == a.warp.switches[a.warp.currentView]
	pressed := draw.UItemState&win.CDIS_SELECTED != 0
	hot := draw.UItemState&win.CDIS_HOT != 0
	if btn == a.caption[1] {
		hot = hot || a.maxHot
		pressed = pressed || a.maxPressed && a.maxHot
	}
	disabled := draw.UItemState&win.CDIS_DISABLED != 0 || !btn.Enabled()
	ink := t.ink()
	elevated := role == "soft" || role == "primary" || active || pressed || hot
	if role == "primary" || active || role == "link" {
		ink = t.accentInk()
	}
	if role == "primary" {
		ink = walk.RGB(255, 255, 255)
	}
	if disabled {
		ink = blend(t.ink(), bg, .45)
		elevated = false
	}
	rc := draw.Rc
	b := walk.Rectangle{X: int(rc.Left), Y: int(rc.Top), Width: int(rc.Right - rc.Left), Height: int(rc.Bottom - rc.Top)}
	dc := draw.Hdc
	saved := win.SaveDC(dc)
	defer win.RestoreDC(dc, saved)
	// Use the window's background brush for the flat margins around the face.
	win.SetBkColor(dc, win.COLORREF(bg))
	const etoOpaque = 2
	extTextOut.Call(uintptr(dc), 0, 0, etoOpaque, uintptr(unsafe.Pointer(&rc)), 0, 0, 0)
	if role == "module" {
		a.drawModuleSwitch(btn, dc)
	} else if role == "segment" && active {
		underline := rc
		underline.Left += int32(walk.IntFrom96DPI(12, dpi))
		underline.Right -= int32(walk.IntFrom96DPI(12, dpi))
		underline.Top = underline.Bottom - int32(walk.IntFrom96DPI(2, dpi))
		win.SetBkColor(dc, win.COLORREF(t.accent()))
		extTextOut.Call(uintptr(dc), 0, 0, etoOpaque, uintptr(unsafe.Pointer(&underline)), 0, 0, 0)
	} else if elevated {
		t.drawSurface(dc, b, surfaceKey{dpi: dpi, radius: 11, margin: 5, primary: role == "primary", inset: pressed, hover: hot || pressed})
	}
	normal := win.HGDIOBJ(win.SendMessage(btn.Handle(), win.WM_GETFONT, 0, 0))
	win.SelectObject(dc, normal)
	win.SetBkMode(dc, win.TRANSPARENT)
	win.SetTextColor(dc, win.COLORREF(ink))
	center := uint32(win.DT_CENTER | win.DT_VCENTER | win.DT_SINGLELINE | win.DT_NOPREFIX | win.DT_END_ELLIPSIS)
	caption := btn.Text()
	switch role {
	case "module", "primary":
		glyph := "\uE774"
		if btn == a.nav[0] {
			glyph = "\uE71B"
		}
		if role == "primary" {
			glyph = "\uE768"
			if caption == "停止" {
				glyph = "\uE71A"
			}
		} else if hot && !active {
			win.SetTextColor(dc, win.COLORREF(t.accentInk()))
		}
		var size win.SIZE
		win.GetTextExtentPoint32(dc, syscall.StringToUTF16Ptr(caption), int32(len(syscall.StringToUTF16(caption))-1), &size)
		iconWidth := int32(walk.IntFrom96DPI(20, dpi))
		gap := int32(walk.IntFrom96DPI(7, dpi))
		iconBounds := rc
		iconBounds.Left = (rc.Right - size.CX - iconWidth - gap) / 2
		iconBounds.Right = iconBounds.Left + iconWidth
		win.SelectObject(dc, win.HGDIOBJ(t.symbolFont(dpi)))
		win.DrawTextEx(dc, syscall.StringToUTF16Ptr(glyph), -1, &iconBounds, center, nil)
		win.SelectObject(dc, normal)
		rc.Left, rc.Right = iconBounds.Right+gap, iconBounds.Right+gap+size.CX+1
	case "caption":
		switch btn {
		case a.caption[0]:
			caption = "\uE921"
		case a.caption[1]:
			caption = "\uE922"
			if win.IsZoomed(a.window.Handle()) {
				caption = "\uE923"
			}
		case a.caption[2]:
			caption = "\uE8BB"
		}
		win.SelectObject(dc, win.HGDIOBJ(t.symbolFontSize(dpi, 12)))
	case "appMenu":
		var size win.SIZE
		win.GetTextExtentPoint32(dc, syscall.StringToUTF16Ptr(caption), 2, &size)
		icon := rc
		chevron, gap := int32(walk.IntFrom96DPI(10, dpi)), int32(walk.IntFrom96DPI(7, dpi))
		rc.Left = (rc.Right - size.CX - chevron - gap) / 2
		rc.Right = rc.Left + size.CX + 1
		icon.Left, icon.Right = rc.Right+gap, rc.Right+gap+chevron
		win.SelectObject(dc, win.HGDIOBJ(t.symbolFontSize(dpi, 9)))
		win.DrawTextEx(dc, syscall.StringToUTF16Ptr("\uE70D"), -1, &icon, center, nil)
		win.SelectObject(dc, normal)
	}
	win.DrawTextEx(dc, syscall.StringToUTF16Ptr(caption), -1, &rc, center, nil)
	if draw.UItemState&win.CDIS_FOCUS != 0 && win.SendMessage(btn.Handle(), win.WM_QUERYUISTATE, 0, 0)&win.UISF_HIDEFOCUS == 0 {
		f := draw.Rc
		v := int32(walk.IntFrom96DPI(7, dpi))
		f.Left += v
		f.Top += v
		f.Right -= v
		f.Bottom -= v
		pen := win.ExtCreatePen(win.PS_GEOMETRIC|win.PS_SOLID, uint32(max(1, walk.IntFrom96DPI(1, dpi))), &win.LOGBRUSH{LbColor: win.COLORREF(t.accent())}, 0, nil)
		if pen != 0 {
			old := win.SelectObject(dc, win.HGDIOBJ(pen))
			win.SelectObject(dc, win.GetStockObject(win.NULL_BRUSH))
			r := int32(walk.IntFrom96DPI(20, dpi))
			win.RoundRect(dc, f.Left, f.Top, f.Right, f.Bottom, r, r)
			win.SelectObject(dc, old)
			win.DeleteObject(win.HGDIOBJ(pen))
		}
	}
}

func (t *desktopTheme) symbolFont(dpi int) win.HFONT {
	return t.symbolFontSize(dpi, 17)
}

func (t *desktopTheme) symbolFontSize(dpi, size int) win.HFONT {
	if t.symbols == nil {
		t.symbols = map[int]win.HFONT{}
	}
	pixels := walk.IntFrom96DPI(size, dpi)
	if f := t.symbols[pixels]; f != 0 {
		return f
	}
	lf := win.LOGFONT{LfHeight: -int32(pixels), LfWeight: win.FW_NORMAL, LfQuality: win.ANTIALIASED_QUALITY}
	copy(lf.LfFaceName[:], syscall.StringToUTF16("Segoe MDL2 Assets"))
	f := win.CreateFontIndirect(&lf)
	t.symbols[pixels] = f
	return f
}

type moduleSwitchKey struct{ width, height, selected, dpi int }

// The two native buttons draw adjacent portions of one continuous track.
func (a *desktopApp) drawModuleSwitch(btn *walk.PushButton, dc win.HDC) {
	t := &a.theme
	var bar, child win.RECT
	win.GetWindowRect(win.GetParent(btn.Handle()), &bar)
	win.GetWindowRect(btn.Handle(), &child)
	key := moduleSwitchKey{int(bar.Right - bar.Left), int(child.Bottom - child.Top), max(0, a.active), btn.DPI()}
	if key.width < 2 || key.height < 2 {
		return
	}
	if t.switches == nil {
		t.switches = map[moduleSwitchKey]win.HBITMAP{}
	}
	bmp := t.switches[key]
	if bmp == 0 {
		bmp = t.switchImage(key)
		if bmp == 0 {
			return
		}
		t.switches[key] = bmp
	}
	if mem := win.CreateCompatibleDC(dc); mem != 0 {
		old := win.SelectObject(mem, win.HGDIOBJ(bmp))
		win.BitBlt(dc, 0, 0, child.Right-child.Left, child.Bottom-child.Top, mem, child.Left-bar.Left, 0, win.SRCCOPY)
		win.SelectObject(mem, old)
		win.DeleteDC(mem)
	}
}

func (t *desktopTheme) switchImage(k moduleSwitchKey) win.HBITMAP {
	bmp, pixels := surfaceBitmap(k.width, k.height)
	if bmp == 0 {
		return 0
	}
	scale := float64(k.dpi) / 96
	w, h := float64(k.width)/scale, float64(k.height)/scale
	base, light, shade := t.surface(), walk.RGB(255, 255, 255), walk.RGB(184, 188, 194)
	soft := []float64{1.6, 2.4, 3.0}[t.cfg.Neu.Depth]
	coverage := func(d float64) float64 { return .5 * math.Erfc(d/(soft*math.Sqrt2)) }
	pill := func(x, y, cx, width, height float64) float64 {
		return math.Hypot(max(0, math.Abs(x-cx)-(width-height)/2), y-h/2) - height/2
	}
	cx := w/4 + float64(k.selected)*w/2
	for y := 0; y < k.height; y++ {
		for x := 0; x < k.width; x++ {
			px, py := (float64(x)+.5)/scale, (float64(y)+.5)/scale
			track := func(x, y float64) float64 { return pill(x, y, w/2, w-4, h-6) }
			thumb := func(x, y float64) float64 { return pill(x, y, cx, w/2-6, h-14) }
			recess := blend(base, shade, coverage(-track(px-soft, py-soft)))
			recess = blend(recess, light, coverage(-track(px+soft, py+soft)))
			recess = blend(recess, light, .85*coverage(thumb(px+soft, py+soft)))
			recess = blend(recess, shade, .86*coverage(thumb(px-soft, py-soft)))
			recess = blend(recess, base, .5-thumb(px, py)*scale)
			c := blend(base, recess, .5-track(px, py)*scale)
			pixels[y*k.width+x] = uint32(c.R())<<16 | uint32(c.G())<<8 | uint32(c.B())
		}
	}
	return bmp
}

const statusMarkerSlot = 12

type graphicKey struct {
	name string
	dpi  int
}

func (t *desktopTheme) statusMarker() d.CustomWidget {
	return t.fixedGraphic("状态指示灯", d.Size{Width: statusMarkerSlot, Height: statusMarkerSlot}, t.drawStatusMarker)
}

func (t *desktopTheme) drawStatusMarker(dpi int) *image.RGBA {
	size := walk.IntFrom96DPI(statusMarkerSlot, dpi)
	im := image.NewRGBA(image.Rect(0, 0, size, size))
	center, radius := float64(size)/2, 5*float64(dpi)/96
	bg, ink := t.surface(), t.accentInk()
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			distance := math.Hypot(float64(x)+.5-center, float64(y)+.5-center)
			c := blend(bg, ink, radius+.5-distance)
			im.SetRGBA(x, y, color.RGBA{c.R(), c.G(), c.B(), 255})
		}
	}
	return im
}

func (t *desktopTheme) dialWidget() d.CustomWidget {
	return t.fixedGraphic("测速表盘", d.Size{Width: dialWidth, Height: dialHeight}, t.drawDial)
}

func (t *desktopTheme) fixedGraphic(name string, size d.Size, draw func(int) *image.RGBA) d.CustomWidget {
	var widget *walk.CustomWidget
	return d.CustomWidget{AssignTo: &widget, Accessibility: d.Accessibility{Role: d.AccRoleGraphic, Name: name},
		MinSize: size, MaxSize: size, Alignment: d.AlignHCenterVCenter,
		InvalidatesOnResize: true, PaintPixels: func(c *walk.Canvas, _ walk.Rectangle) error {
			dpi := widget.DPI()
			key := graphicKey{name, dpi}
			if t.graphics == nil {
				t.graphics = map[graphicKey]*walk.Bitmap{}
			}
			b := t.graphics[key]
			if b == nil {
				var err error
				b, err = walk.NewBitmapFromImageForDPI(draw(dpi), dpi)
				if err != nil {
					return err
				}
				t.graphics[key] = b
			}
			box := widget.ClientBoundsPixels()
			width, height := walk.IntFrom96DPI(size.Width, dpi), walk.IntFrom96DPI(size.Height, dpi)
			return c.DrawBitmapWithOpacityPixels(b, walk.Rectangle{X: (box.Width - width) / 2, Y: (box.Height - height) / 2, Width: width, Height: height}, 255)
		},
	}
}

const dialWidth, dialHeight = 356, 164

// Decorative signal lines flank a dial at rest. Render once per DPI.
func (t *desktopTheme) drawDial(dpi int) *image.RGBA {
	w, h := walk.IntFrom96DPI(dialWidth, dpi), walk.IntFrom96DPI(dialHeight, dpi)
	im := image.NewRGBA(image.Rect(0, 0, w, h))
	scale := float64(dpi) / 96
	base, accent := t.surface(), t.accent()
	white, shade := walk.RGB(255, 255, 255), walk.RGB(167, 178, 199)
	for x := 0; x < w; x++ {
		px := (float64(x) + .5 - float64(w)/2) / scale
		u := math.Abs(px)
		var waves [7]float64
		for i := range waves {
			phase := float64(i - 3)
			waves[i] = math.Copysign(1, px) * (math.Sin(u/23+.35*phase)*19 + phase*4.6) * min(1, (178-u)/55)
		}
		for y := 0; y < h; y++ {
			py := (float64(y) + .5 - float64(h)/2) / scale
			r := math.Hypot(px, py)
			c := base
			if u > 55 && math.Abs(py) < 40 {
				fade := min(1, (178-u)/44)
				for i, line := range waves {
					opacity := .25
					if i == 3 {
						opacity = .78
					}
					c = blend(c, accent, fade*opacity*max(0, min(1, .5+(.58-math.Abs(py-line))*scale)))
				}
				if math.Abs(u-109) < 6 {
					d := math.Hypot(u-109, py-math.Copysign(1, px)*math.Sin(109./23)*19)
					c = blend(c, base, .5+(5-d)*scale)
					c = blend(c, accent, .5+(3-d)*scale)
				}
			}
			disc := func(radius float64, fill walk.Color) { c = blend(c, fill, .5+(radius-r)*scale) }
			shadow := max(0, math.Hypot(px-6, py-7)-57)
			glow := max(0, math.Hypot(px+5, py+6)-57)
			c = blend(c, shade, .64*math.Exp(-shadow*shadow/79))
			c = blend(c, white, .94*math.Exp(-glow*glow/68))
			light := -(px + py) / 85
			disc(59, blend(blend(base, white, .26+.6*light), shade, .17-.25*light))
			disc(56, blend(base, white, .18+.22*light))
			disc(48, blend(blend(base, shade, .25+.55*light), white, -light*.65))
			disc(44, blend(base, white, .19))
			angle := math.Mod(math.Atan2(py, px)+2*math.Pi-3*math.Pi/4, 2*math.Pi)
			step := math.Pi / 20
			tick := math.Round(angle / step)
			if angle <= 1.52*math.Pi || angle > 2*math.Pi-step/2 {
				start, width := 34., .69
				ink := blend(t.ink(), base, .43)
				if int(tick)%5 == 0 {
					start, width, ink = 29, 1.12, t.accentInk()
				}
				edge := min(r-start, 38-r, width-math.Abs(angle-tick*step)*r)
				c = blend(c, ink, edge*scale+.5)
			}
			along, across := (py-px)*math.Sqrt2/2, math.Abs(px+py)*math.Sqrt2/2
			if along >= -4 && along <= 28 {
				c = blend(c, accent, (2.5-.06*along-across)*scale+.5)
			}
			disc(7, t.accentInk())
			disc(4.8, accent)
			disc(2, white)
			im.SetRGBA(x, y, color.RGBA{c.R(), c.G(), c.B(), 255})
		}
	}
	return im
}
