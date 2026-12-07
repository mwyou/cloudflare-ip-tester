package main

import (
	"github.com/lxn/walk"
)

// Desktop rows give named controls a fixed logical width and split the remaining
// width between zero-width columns. Walk's stock button and combo layout hints
// otherwise center the entire form and shrink buttons to a single line of text.
type desktopRow struct {
	columns    []int
	height     int // zero fills the available height
	gap        int
	padX, padY int
	flexMin    int
}

func (s desktopRow) Create() (walk.Layout, error) { return &desktopRowLayout{spec: s}, nil }

type desktopRowLayout struct {
	walk.LayoutBase
	spec   desktopRow
	parent walk.Container
}

func (l *desktopRowLayout) Container() walk.Container     { return l.parent }
func (l *desktopRowLayout) SetContainer(c walk.Container) { l.parent = c }
func (l *desktopRowLayout) CreateLayoutItem(ctx *walk.LayoutContext) walk.ContainerLayoutItem {
	return &desktopRowItem{spec: l.spec, dpi: ctx.DPI()}
}

type desktopRowItem struct {
	walk.ContainerLayoutItemBase
	spec desktopRow
	dpi  int
}

func (r *desktopRowItem) px(v int) int { return walk.IntFrom96DPI(v, r.dpi) }
func (r *desktopRowItem) LayoutFlags() walk.LayoutFlags {
	flags := walk.GrowableHorz | walk.ShrinkableHorz | walk.GreedyHorz
	if r.spec.height == 0 {
		flags |= walk.GrowableVert | walk.ShrinkableVert | walk.GreedyVert
	}
	return flags
}
func (r *desktopRowItem) HasHeightForWidth() bool            { return false }
func (r *desktopRowItem) HeightForWidth(int) int             { return r.MinSize().Height }
func (r *desktopRowItem) MinSizeForSize(walk.Size) walk.Size { return r.MinSize() }
func (r *desktopRowItem) IdealSize() walk.Size               { return r.MinSize() }
func (r *desktopRowItem) MinSize() walk.Size {
	s := walk.Size{}
	count := 0
	for i, item := range r.Children() {
		if !item.Visible() {
			continue
		}
		m := r.MinSizeEffectiveForChild(item)
		if i < len(r.spec.columns) && r.spec.columns[i] > 0 {
			m.Width = r.px(r.spec.columns[i])
		} else if r.spec.flexMin > 0 {
			m.Width = min(m.Width, r.px(r.spec.flexMin))
		}
		s.Width += m.Width
		s.Height = max(s.Height, m.Height)
		count++
	}
	s.Width += max(0, count-1)*r.px(r.spec.gap) + 2*r.px(r.spec.padX)
	if r.spec.height > 0 {
		s.Height = max(s.Height, r.px(r.spec.height))
	}
	return s
}
func (r *desktopRowItem) PerformLayout() []walk.LayoutResultItem {
	s := r.Geometry().ClientSize
	gap := r.px(r.spec.gap)
	remaining := s.Width - 2*r.px(r.spec.padX)
	shares, count := 0, 0
	for i, item := range r.Children() {
		if !item.Visible() {
			continue
		}
		if i < len(r.spec.columns) && r.spec.columns[i] > 0 {
			remaining -= r.px(r.spec.columns[i])
		} else {
			shares++
		}
		count++
	}
	remaining = max(0, remaining-max(0, count-1)*gap)
	var result []walk.LayoutResultItem
	x := r.px(r.spec.padX)
	for i, item := range r.Children() {
		if !item.Visible() {
			continue
		}
		var width int
		if i < len(r.spec.columns) && r.spec.columns[i] > 0 {
			width = r.px(r.spec.columns[i])
		} else {
			width = remaining / shares
			remaining -= width
			shares--
		}
		height := s.Height
		if r.spec.height > 0 {
			height = min(height, r.MinSizeEffectiveForChild(item).Height)
		}
		if r.spec.padY > 0 {
			height = max(1, s.Height-2*r.px(r.spec.padY))
		}
		result = append(result, walk.LayoutResultItem{Item: item, Bounds: walk.Rectangle{X: x, Y: (s.Height - height) / 2, Width: width, Height: height}})
		x += width + gap
	}
	return result
}
