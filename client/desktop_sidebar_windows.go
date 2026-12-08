package main

import (
	"github.com/lxn/walk"
	d "github.com/lxn/walk/declarative"
)

// Each card and the sidebar that contains it use the same vertical layout.
// Below the preferred height, the editor, gaps and padding give space back
// to the controls. No scrolling window is needed around the two cards.
type sidebarColumn struct{ padX, padY, gap int }

func sidebar(cards ...d.Widget) d.Composite {
	return d.Composite{Layout: sidebarColumn{padX: 4, padY: 4, gap: 2}, Children: cards}
}

func sidebarCard(children ...d.Widget) d.Composite {
	return d.Composite{Name: "sheet", Layout: sidebarColumn{padX: 30, padY: 20, gap: 7}, Children: children}
}

func sidebarRow(height int, widths []int, children ...d.Widget) d.Composite {
	return d.Composite{MinSize: d.Size{Height: height}, MaxSize: d.Size{Height: height},
		Layout: desktopRow{columns: widths, gap: 6}, Children: children}
}

func candidateField(control candidateEdit, preferred int) d.Composite {
	return d.Composite{Name: "well", MinSize: d.Size{Height: 52}, MaxSize: d.Size{Height: preferred},
		Layout: desktopRow{columns: []int{0}, padX: 14, padY: 6}, Children: []d.Widget{control}}
}

func (s sidebarColumn) Create() (walk.Layout, error) { return &sidebarLayout{column: s}, nil }

type sidebarLayout struct {
	walk.LayoutBase
	parent walk.Container
	column sidebarColumn
}

func (s *sidebarLayout) Container() walk.Container     { return s.parent }
func (s *sidebarLayout) SetContainer(c walk.Container) { s.parent = c }
func (s *sidebarLayout) CreateLayoutItem(ctx *walk.LayoutContext) walk.ContainerLayoutItem {
	return &sidebarItem{column: s.column, dpi: ctx.DPI()}
}

type sidebarItem struct {
	walk.ContainerLayoutItemBase
	column sidebarColumn
	dpi    int
}

func (s *sidebarItem) LayoutFlags() walk.LayoutFlags {
	return walk.GrowableHorz | walk.GrowableVert | walk.ShrinkableVert
}
func (s *sidebarItem) px(n int) int { return walk.IntFrom96DPI(n, s.dpi) }

// Coordinates at the smallest and preferred sizes. Interpolating the shared
// edges, instead of rounding each child's height, also fits fractional DPI.
type sidebarHeight struct{ compact, preferred int }

func (s *sidebarItem) measure(place func(walk.LayoutItem, sidebarHeight, sidebarHeight)) sidebarHeight {
	padding := sidebarHeight{s.px(min(8, s.column.padY)), s.px(s.column.padY)}
	cursor := padding
	first := true
	for _, child := range s.Children() {
		if !child.Visible() {
			continue
		}
		if !first {
			cursor.preferred += s.px(s.column.gap)
		}
		first = false
		start := cursor
		var height sidebarHeight
		if card, ok := child.(*sidebarItem); ok {
			height = card.measure(nil)
		} else {
			natural := s.MinSizeEffectiveForChild(child).Height
			height = sidebarHeight{min(natural, s.px(30)), natural}
			if limit := child.Geometry().MaxSize.Height; limit > natural {
				height = sidebarHeight{natural, limit}
			}
		}
		cursor.compact += height.compact
		cursor.preferred += height.preferred
		if place != nil {
			place(child, start, cursor)
		}
	}
	return sidebarHeight{cursor.compact + padding.compact, cursor.preferred + padding.preferred}
}

func (s *sidebarItem) MinSize() walk.Size                 { return walk.Size{Height: s.measure(nil).compact} }
func (s *sidebarItem) IdealSize() walk.Size               { return walk.Size{Height: s.measure(nil).preferred} }
func (s *sidebarItem) HasHeightForWidth() bool            { return false }
func (s *sidebarItem) HeightForWidth(int) int             { return s.MinSize().Height }
func (s *sidebarItem) MinSizeForSize(walk.Size) walk.Size { return s.MinSize() }

func (s *sidebarItem) PerformLayout() []walk.LayoutResultItem {
	size := s.Geometry().ClientSize
	total := s.measure(nil)
	span := max(1, total.preferred-total.compact)
	extra := min(span, max(0, size.Height-total.compact))
	at := func(edge sidebarHeight) int {
		return edge.compact + ((edge.preferred-edge.compact)*extra+span/2)/span
	}
	left := s.px(s.column.padX)
	rows := make([]walk.LayoutResultItem, 0, len(s.Children()))
	s.measure(func(child walk.LayoutItem, start, end sidebarHeight) {
		y := at(start)
		rows = append(rows, walk.LayoutResultItem{Item: child, Bounds: walk.Rectangle{
			X: left, Y: y, Width: max(0, size.Width-2*left), Height: at(end) - y,
		}})
	})
	return rows
}
