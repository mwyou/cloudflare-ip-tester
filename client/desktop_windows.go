package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/lxn/walk"
	d "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

type desktopApp struct {
	api                *workspaceAPI
	window             *walk.MainWindow
	header             *walk.Composite
	menu               *walk.PushButton
	caption            [3]*walk.PushButton
	menuLabels         map[uint32]string
	maxPressed, maxHot bool
	tabPress           win.POINT
	modules            [2]*walk.Composite
	moduleBodies       [2]*walk.Composite
	bodyLayouts        [2]walk.Layout
	nav                [2]*walk.PushButton
	active             int
	resizing           bool
	pendingSize        win.WINDOWPOS
	minTrack           win.POINT
	warp               warpDesktop
	cdn                cdnDesktop
	theme              desktopTheme
	closing            bool
}

type desktopJob struct {
	cancel       context.CancelFunc
	status       *walk.Label
	jobCaption   string
	actionButton *walk.PushButton
	startCaption string
	refresh      func()
}

func (j *desktopJob) say(message string) {
	if j.status != nil {
		j.status.SetText(message)
		j.status.SetToolTipText(message)
	}
}

func (j *desktopJob) stop() {
	if j.cancel != nil {
		j.cancel()
	}
}

func (a *desktopApp) runJob(j *desktopJob, message string, progress bool, work func(context.Context) (any, error), finished func(any, error)) {
	if j.cancel != nil || a.closing {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	j.cancel = cancel
	j.jobCaption = strings.TrimRight(message, "…。")
	j.say(message)
	j.refresh()
	go func() {
		// Stop queuing progress before posting completion or destroying the HWND.
		done := make(chan struct{})
		if progress {
			go func() {
				defer close(done)
				timer := time.NewTicker(300 * time.Millisecond)
				defer timer.Stop()
				var previous string
				for {
					select {
					case <-ctx.Done():
						return
					case <-timer.C:
						p := a.api.activity.Load()
						if p != nil && *p != previous {
							message := *p
							previous = message
							a.window.Synchronize(func() {
								if !a.closing {
									j.say(message)
								}
							})
						}
					}
				}
			}()
		} else {
			close(done)
		}
		value, err := work(ctx)
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		cancel()
		<-done
		a.window.Synchronize(func() {
			j.cancel = nil
			if a.closing {
				if a.warp.cancel == nil && a.cdn.cancel == nil {
					a.window.Close()
				}
				return
			}
			if errors.Is(err, context.Canceled) {
				j.say("已停止。")
			} else if err != nil {
				j.say(err.Error())
			}
			if finished != nil {
				finished(value, err)
			}
			j.refresh()
		})
	}()
}

func runDesktop(api *workspaceAPI) error {
	a := &desktopApp{api: api}
	var body, mono win.HANDLE
	a.theme.bodyFamily, body = loadDesktopFont(desktopBodyFont, "Source Han Sans CN VF Medium", "思源黑体 CN VF Medium", "Microsoft YaHei UI")
	a.theme.monoFamily, mono = loadDesktopFont(desktopMonoFont, "Source Han Sans HW SC VF", "思源黑体 HW VF", "Consolas")
	defer func() {
		for _, font := range a.theme.textFonts {
			win.DeleteObject(win.HGDIOBJ(font))
		}
		for _, resource := range []win.HANDLE{body, mono} {
			if resource != 0 {
				win.RemoveFontMemResourceEx(resource)
			}
		}
	}()
	if err := a.create(); err != nil {
		return err
	}
	a.window.Show()
	a.window.Run()
	return nil
}

func (a *desktopApp) create() error {
	a.warp.app = a
	a.cdn.app = a
	a.warp.refresh = a.warp.controls
	a.cdn.refresh = a.cdn.controls
	a.theme.cfg = a.api.store.readAppearance()
	a.warp.names = readNameTemplate(a.api.store)
	icon, _ := walk.NewIconFromResourceId(2)
	form := d.MainWindow{AssignTo: &a.window, Title: appTitle, Icon: icon, Visible: false,
		Size: d.Size{Width: 1180, Height: 820}, MinSize: d.Size{Width: 840, Height: 530},
		Font: a.theme.font(), Layout: d.VBox{MarginsZero: true, SpacingZero: true},
		OnDropFiles: a.openDropped,
		Children: []d.Widget{a.navigation(),
			d.Composite{StretchFactor: 1, Layout: desktopRow{columns: []int{0, 0}}, Children: []d.Widget{a.warp.page(), a.cdn.page()}},
		},
	}
	if err := form.Create(); err != nil {
		return err
	}
	for i, body := range a.moduleBodies {
		a.bodyLayouts[i] = body.Layout()
	}
	if err := a.installFrame(); err != nil {
		a.window.Dispose()
		return err
	}
	if err := a.installPainting(a.window); err != nil {
		a.window.Dispose()
		return err
	}
	a.window.Disposing().Attach(a.theme.releasePaint)
	a.warp.bind()
	a.cdn.bind()
	metricTexts(a.warp.metrics, [3]string{"0", "—", "—"})
	metricTexts(a.cdn.metrics, [3]string{"0", "—", "—"})
	a.window.Closing().Attach(func(block *bool, _ walk.CloseReason) {
		if a.warp.cancel != nil || a.cdn.cancel != nil {
			*block = true
			a.closing = true
			a.warp.stop()
			a.cdn.stop()
		}
	})
	a.theme.apply(a)
	// The initial module is already visible. Set up its keyboard and accessibility state.
	a.active = -1
	a.showModule(0)
	if f := a.api.opened.Load(); f != nil {
		a.warp.fileName = f.name
		a.warp.filePort = f.profile.endpointPort
	}
	a.warp.reload(0, a.warp.fileName != "")
	if a.warp.fileSelected() {
		a.warp.ports.SetText(fmt.Sprint(a.warp.filePort))
		a.warp.say("已载入 " + a.warp.fileName)
	}
	if a.api.openError != "" {
		a.warp.say(a.api.openError)
	}
	a.warp.controls()
	a.cdn.controls()
	return nil
}

func (a *desktopApp) openDropped(paths []string) {
	if len(paths) != 1 {
		return
	}
	switch strings.ToLower(filepath.Ext(paths[0])) {
	case ".csv", ".json":
		a.cdn.loadFile(paths[0])
	case ".conf", ".ini":
		a.warp.loadFile(paths[0])
	default:
		walk.MsgBox(a.window, "打开文件", "请选择 WireGuard 配置（.conf）或 CDN 结果（.csv、.json）。", walk.MsgBoxIconInformation)
	}
}

func (a *desktopApp) save(owner walk.Form, title, name, filter string, data []byte) {
	buffer := make([]uint16, 32768)
	copy(buffer, syscall.StringToUTF16(name))
	patterns := utf16.Encode([]rune(strings.ReplaceAll(filter, "|", "\x00") + "\x00\x00"))
	dialog := win.OPENFILENAME{HwndOwner: owner.Handle(), LpstrTitle: syscall.StringToUTF16Ptr(title), LpstrFile: &buffer[0], NMaxFile: uint32(len(buffer)),
		LpstrFilter: &patterns[0], NFilterIndex: 1, LpstrDefExt: syscall.StringToUTF16Ptr(strings.TrimPrefix(filepath.Ext(name), ".")),
		Flags: win.OFN_EXPLORER | win.OFN_NOCHANGEDIR | win.OFN_OVERWRITEPROMPT | win.OFN_PATHMUSTEXIST | win.OFN_HIDEREADONLY}
	dialog.LStructSize = uint32(unsafe.Sizeof(dialog))
	if !win.GetSaveFileName(&dialog) {
		if code := win.CommDlgExtendedError(); code != 0 {
			walk.MsgBox(owner, title, fmt.Sprintf("无法打开保存对话框（%d）。", code), walk.MsgBoxIconError)
		}
		return
	}
	if err := saveFile(syscall.UTF16ToString(buffer), data); err != nil {
		walk.MsgBox(owner, title, err.Error(), walk.MsgBoxIconError)
	}
}

func (a *desktopApp) choose(title, filter string, accept func(string)) {
	picker := walk.FileDialog{Title: title, Filter: filter}
	ok, err := picker.ShowOpen(a.window)
	if err != nil {
		walk.MsgBox(a.window, title, err.Error(), walk.MsgBoxIconError)
	} else if ok {
		accept(picker.FilePath)
	}
}

func readDesktopFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(data)) > limit {
		return nil, fmt.Errorf("文件超过 %d MiB", limit>>20)
	}
	return data, err
}

func (a *desktopApp) licenses() {
	cfst, _ := workspaceAssets.ReadFile("third_party/cfst/LICENSE")
	notice, _ := workspaceAssets.ReadFile("web/windows-licenses.txt")
	a.textDialog("第三方许可", string(notice)+"\n\nCloudflareSpeedTest\n"+string(cfst)+"\n\nAdobe 思源黑体 CN 与思源黑体 HW SC\n"+desktopFontLicense, "", "")
}

func (a *desktopApp) textDialog(title, text, name, filter string) {
	var dlg *walk.Dialog
	var closeBtn *walk.PushButton
	var preview *walk.TextEdit
	buttons := []d.Widget{d.HSpacer{}}
	if name != "" {
		buttons = append(buttons, styledButton(nil, "soft", "复制 YAML", 112, 42, func() {
			if err := walk.Clipboard().SetText(winLines(text)); err != nil {
				walk.MsgBox(dlg, title, err.Error(), walk.MsgBoxIconError)
			}
		}), styledButton(nil, "soft", "保存文件…", 116, 42, func() { a.save(dlg, title, name, filter, []byte(text)) }))
	}
	buttons = append(buttons, styledButton(&closeBtn, "primary", "关闭", 88, 42, func() { dlg.Accept() }))
	width := min(720, max(420, a.window.ClientBounds().Width-96))
	height := min(420, max(210, a.window.ClientBounds().Height-170))
	editor := d.Composite{Name: "well", MinSize: d.Size{Width: width - 44, Height: height}, StretchFactor: 1, Layout: d.VBox{Margins: d.Margins{Left: 16, Top: 12, Right: 12, Bottom: 12}}, Children: []d.Widget{
		d.TextEdit{AssignTo: &preview, Text: winLines(text), ReadOnly: true, VScroll: true, HScroll: true, StretchFactor: 1, Accessibility: d.Accessibility{Name: title}},
	}}
	form := d.Dialog{AssignTo: &dlg, Title: title,
		Layout: d.VBox{Margins: d.Margins{Left: 22, Right: 22, Top: 18, Bottom: 14}, Spacing: 12}, CancelButton: &closeBtn, Children: []d.Widget{
			editor,
			buttonRow(buttons...),
		}}
	if err := a.runDialog(form, func() {
		dlg.Starting().Attach(func() { closeBtn.SetFocus(); preview.SetTextSelection(0, 0) })
	}); err != nil {
		walk.MsgBox(a.window, title, err.Error(), walk.MsgBoxIconError)
	}
}

func (a *desktopApp) runDialog(form d.Dialog, setup func()) error {
	form.Font = a.theme.font()
	if err := form.Create(a.window); err != nil {
		return err
	}
	dlg := *form.AssignTo
	if err := a.installPainting(dlg); err != nil {
		dlg.Dispose()
		return err
	}
	a.theme.paintWindow(dlg)
	if setup != nil {
		setup()
		a.theme.applyTextFonts(dlg.Handle())
	}
	dlg.Run()
	return nil
}

func winLines(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
}

func buttonRow(children ...d.Widget) d.Composite {
	return d.Composite{Layout: d.HBox{MarginsZero: true, Spacing: 6}, Children: children}
}

func field(label string, control d.Widget) d.Composite {
	return settingField(label, control)
}
func button(target **walk.PushButton, caption string, act func()) d.PushButton {
	return d.PushButton{AssignTo: target, Name: "soft", Text: caption, OnClicked: act, MinSize: d.Size{Height: 38}}
}
func familyName(i int) string {
	switch i {
	case 1:
		return "4"
	case 2:
		return "6"
	default:
		return "both"
	}
}

var familyLabels = []string{"IPv4 + IPv6", "IPv4", "IPv6"}

func tableColumn(title string, width int) d.TableViewColumn {
	return d.TableViewColumn{Title: title, Width: width}
}

type desktopTable struct {
	walk.TableModelBase
	cells   [][]string
	checked func(int) bool
	check   func(int, bool)
}

func (m *desktopTable) RowCount() int { return len(m.cells) }
func (m *desktopTable) Value(row, col int) any {
	if row >= 0 && row < len(m.cells) && col >= 0 && col < len(m.cells[row]) {
		return m.cells[row][col]
	}
	return ""
}
func (m *desktopTable) Checked(row int) bool {
	return row >= 0 && row < len(m.cells) && m.checked != nil && m.checked(row)
}
func (m *desktopTable) SetChecked(row int, state bool) error {
	if row >= 0 && row < len(m.cells) && m.check != nil {
		m.check(row, state)
		m.PublishRowChanged(row)
	}
	return nil
}
func (m *desktopTable) reset(cells [][]string) { m.cells = cells; m.PublishRowsReset() }
