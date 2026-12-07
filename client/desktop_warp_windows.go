package main

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/lxn/walk"
	d "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

type warpDesktop struct {
	desktopJob
	app                                                   *desktopApp
	proto, device, family, order                          *desktopChoice
	ports                                                 *walk.LineEdit
	input                                                 *walk.TextEdit
	rounds, timeout                                       int
	speed                                                 bool
	params                                                *walk.Label
	amount                                                [2]*walk.NumberEdit
	currentView                                           int
	candidatesDirty                                       bool
	passed                                                int
	switches                                              [3]*walk.PushButton
	resultTools                                           [3]*walk.Composite
	resultActions                                         *walk.Composite
	resultView                                            *walk.TableView
	rankView                                              [2]*walk.TableView
	empty                                                 desktopEmpty
	metrics                                               [3]*walk.Label
	model                                                 desktopTable
	rankModel                                             [2]desktopTable
	rows                                                  []webResult
	groups                                                [2][]libraryEntry
	chosen, candidateIPs                                  map[string]bool
	families                                              libraryState
	names                                                 nameTemplate
	devices                                               []webDevice
	fileName                                              string
	filePort                                              uint16
	slotUpdating, ready                                   bool
	manage, verificationSettings                          *walk.PushButton
	deviceAction, verify, original                        *walk.PushButton
	removeAction, importAction, previewAction, testAction *walk.Action
	selectAll, copyBtn, exportBtn, retest                 *walk.PushButton
	rankTest, appendBtn                                   [2]*walk.PushButton
}

func (w *warpDesktop) page() d.Composite {
	w.chosen = map[string]bool{}
	w.families.families = bothFamilies
	w.rounds, w.timeout, w.speed = 3, 8, true
	t := &w.app.theme
	margin := d.Margins{Left: 30, Right: 30, Top: 20, Bottom: 20}
	more := styledButton(&w.manage, "link", "设备管理 ▾", 94, 32, func() { openButtonMenu(w.manage) })
	more.ContextMenuItems = []d.MenuItem{
		d.Action{Text: "新增设备", OnTriggered: w.addDevice},
		d.Action{AssignTo: &w.removeAction, Text: "注销并删除…", OnTriggered: w.removeDevice},
		d.Separator{}, d.Action{AssignTo: &w.importAction, Text: "导入 WG 配置…", OnTriggered: w.chooseConfig},
		d.Action{AssignTo: &w.previewAction, Text: "预览原始节点", OnTriggered: func() { w.yaml(true) }},
		d.Action{AssignTo: &w.testAction, Text: "仅测原始入口", OnTriggered: func() { w.test("", false, true) }},
	}
	left := d.ScrollView{HorizontalFixed: true, MinSize: d.Size{Width: optionsWidth}, MaxSize: d.Size{Width: optionsWidth},
		Layout: d.VBox{Margins: d.Margins{Left: 4, Right: 4, Top: 4, Bottom: 4}, SpacingZero: true, Alignment: d.AlignHNearVNear},
		Children: []d.Widget{
			t.panel("sheet", margin, 7,
				buttonRow(textLabel("cardTitle", "连接设置"), d.HSpacer{}, more),
				settingField("隧道协议", choiceField{AssignTo: &w.proto, Model: []string{"WireGuard · UDP", "MASQUE H3 · QUIC", "MASQUE H2 · TCP"}, CurrentIndex: 0, StretchFactor: 1, Accessibility: d.Accessibility{Name: "隧道协议"}}),
				settingField("当前设备", choiceField{AssignTo: &w.device, StretchFactor: 1, Accessibility: d.Accessibility{Name: "设备或配置"}}),
				styledButton(&w.deviceAction, "soft", "注册设备…", 0, 44, w.devicePrimary),
			), d.VSpacer{Size: 2},
			t.panel("sheet", margin, 7,
				textLabel("cardTitle", "候选入口"),
				settingField("地址族", choiceField{AssignTo: &w.family, Model: familyLabels, CurrentIndex: 0, StretchFactor: 1, Accessibility: d.Accessibility{Name: "WARP 地址族"}}),
				settingField("端口", d.LineEdit{AssignTo: &w.ports, Text: "2408,500,1701,4500", StretchFactor: 1, Accessibility: d.Accessibility{Name: "WARP 端口"}}),
				w.buttons("测全库延迟", w.library),
				buttonRow(textLabel("subtitle", "候选 IP"), d.HSpacer{}, styledButton(&w.original, "link", "载入签发入口", 100, 28, w.getOriginal)),
				recessed(candidateEdit{AssignTo: &w.input, ToolTipText: "每行一个 IP、IP:端口或 [IPv6]:端口。留空时验证原始入口。", Accessibility: d.Accessibility{Name: "WARP 候选 IP"}}, 152),
				buttonRow(d.Label{AssignTo: &w.params, Name: "subtitle", Text: "3 轮 · 8 秒 · 测下载"}, d.HSpacer{}, styledButton(&w.verificationSettings, "link", "验证设置…", 84, 28, w.editVerification)),
				styledButton(&w.verify, "soft", "验证候选入口", 0, 44, func() { w.test("", false, false) }),
			), d.VSpacer{},
		}}
	tabs := []d.Widget{}
	for i, label := range []string{"隧道验证", "IPv4 排行榜", "IPv6 排行榜"} {
		b := styledButton(&w.switches[i], "segment", label, 95, 36, func() { w.showView(i) })
		b.Accessibility = d.Accessibility{Name: label, Role: d.AccRolePagetab}
		b.OnKeyDown = func(k walk.Key) {
			j := i
			if k == walk.KeyLeft {
				j = (i + 2) % 3
			}
			if k == walk.KeyRight {
				j = (i + 1) % 3
			}
			if j != i {
				w.showView(j)
				w.switches[j].SetFocus()
			}
		}
		tabs = append(tabs, b)
	}
	selector := buttonRow(tabs...)
	selector.Layout = desktopRow{columns: []int{95, 100, 100}, height: 40, gap: 5}
	selector.Alignment = d.AlignHNearVCenter
	contents := []d.Widget{selector}
	resultsToolbar := buttonRow(textLabel("subtitle", "排序"), choiceField{AssignTo: &w.order, Model: sortLabels, CurrentIndex: 0, Accessibility: d.Accessibility{Name: "结果排序"}}, d.HSpacer{}, styledButton(&w.retest, "link", "重测此项", 80, 28, w.retestSelected))
	resultsToolbar.AssignTo = &w.resultTools[0]
	contents = append(contents, resultsToolbar, desktopList(&w.resultView, "隧道验证结果", &w.model, true, w.retestSelected,
		tableColumn("导出", 53), tableColumn("入口 IP:端口", 162), tableColumn("延迟 ms", 74), tableColumn("下载 Mbps", 92), tableColumn("成功轮次", 75), tableColumn("验证状态", 125)))
	for g, label := range []string{"IPv4 排行榜", "IPv6 排行榜"} {
		bar := buttonRow(textLabel("subtitle", "追加数量"), d.NumberEdit{AssignTo: &w.amount[g], Value: 10.0, MinValue: 1, MaxValue: 65535, Decimals: 0, MaxSize: d.Size{Width: 68}}, styledButton(&w.appendBtn[g], "soft", "追加候选", 76, 34, func() { w.appendRank(g) }), d.HSpacer{}, styledButton(&w.rankTest[g], "link", "单测所选 IP", 88, 28, func() { w.testRank(g) }))
		bar.AssignTo = &w.resultTools[g+1]
		contents = append(contents, bar, desktopList(&w.rankView[g], label, &w.rankModel[g], true, func() { w.testRank(g) }, tableColumn("候选 / 排名", 92), tableColumn("IP 地址", 243), tableColumn("ICMP 延迟", 110)))
	}
	actions := buttonRow(styledButton(&w.selectAll, "link", "全选通过", 72, 32, w.toggleAll), styledButton(&w.copyBtn, "link", "复制 IP:端口", 88, 32, w.copySelected), d.HSpacer{}, styledButton(nil, "link", "节点命名…", 75, 32, w.editName), styledButton(&w.exportBtn, "soft", "导出所选 YAML…", 118, 36, func() { w.yaml(false) }))
	actions.AssignTo = &w.resultActions
	contents = append(contents, w.empty.build(t), actions)
	result := t.panel("sheet", d.Margins{Left: 28, Right: 28, Top: 16, Bottom: 24}, 9, contents...)
	result.StretchFactor = 1
	right := d.Composite{StretchFactor: 1, Layout: d.VBox{Margins: d.Margins{Left: 4, Right: 4, Top: 4, Bottom: 4}, Spacing: 6}, Children: []d.Widget{
		t.readouts([3]string{"候选 IP", "验证通过", "最快下载 · Mbps"}, &w.metrics), result}}
	return w.app.modulePage(0, &w.desktopJob, left, right)
}

func (w *warpDesktop) devicePrimary() {
	if w.profileReady() {
		w.yaml(true)
	} else if w.selected() == nil {
		w.addDevice()
	} else {
		w.registerDevice()
	}
}

func (w *warpDesktop) showView(i int) {
	w.currentView = i
	for j, btn := range w.switches {
		state := walk.AccStateFocusable | walk.AccStateSelectable
		if j == i {
			state |= walk.AccStateSelected
		}
		btn.Accessibility().SetState(state)
		btn.Invalidate()
	}
	w.updateView()
}
func (w *warpDesktop) updateView() {
	i := w.currentView
	eCount := len(w.rows)
	if i > 0 {
		eCount = len(w.groups[i-1])
	}
	for j, bar := range w.resultTools {
		setVisible(bar, i == j && eCount > 0)
	}
	setVisible(w.resultView, i == 0 && eCount > 0)
	for g, v := range w.rankView {
		setVisible(v, i == g+1 && eCount > 0)
	}
	setVisible(w.resultActions, i == 0 && eCount > 0)
	title, hint := "等待隧道验证", "先测全库延迟，再验证候选入口。"
	if !w.profileReady() {
		hint = "先测全库延迟，注册设备后即可验证候选入口。"
	}
	if i > 0 {
		title = []string{"", "等待 IPv4 延迟结果", "等待 IPv6 延迟结果"}[i]
		hint = "点击「测全库延迟」，按响应时间排列入口。"
	}
	if w.cancel != nil && w.jobCaption != "" {
		title = w.jobCaption
		hint = "进度显示在窗口底部，可随时停止。"
	}
	w.empty.update(eCount == 0, title, hint)
}

func (w *warpDesktop) editVerification() {
	var dlg *walk.Dialog
	var rounds *desktopChoice
	var timeout *walk.NumberEdit
	var speed *walk.CheckBox
	var ok, cancel *walk.PushButton
	form := d.Dialog{AssignTo: &dlg, Title: "验证设置", MinSize: d.Size{Width: 320}, Layout: d.VBox{}, DefaultButton: &ok, CancelButton: &cancel, Children: []d.Widget{
		field("验证轮次", choiceField{AssignTo: &rounds, Model: []string{"1 轮", "3 轮", "5 轮"}, CurrentIndex: (w.rounds - 1) / 2}),
		field("超时（秒）", d.NumberEdit{AssignTo: &timeout, Decimals: 0, MinValue: 1, MaxValue: 60, Value: float64(w.timeout)}),
		d.CheckBox{AssignTo: &speed, Text: "连通后测下载速度", Checked: w.speed}, buttonRow(d.HSpacer{}, button(&ok, "保存", func() {
			w.rounds, w.timeout, w.speed = rounds.CurrentIndex()*2+1, int(timeout.Value()), speed.Checked()
			s := fmt.Sprintf("%d 轮 · %d 秒", w.rounds, w.timeout)
			if w.speed {
				s += " · 测下载"
			}
			w.params.SetText(s)
			dlg.Accept()
		}), button(&cancel, "取消", func() { dlg.Cancel() }))}}
	if err := w.app.runDialog(form, nil); err != nil {
		w.say(err.Error())
	}
}

func (w *warpDesktop) bind() {
	w.ready = true
	w.model.checked = func(i int) bool { return w.chosen[w.rows[i].Endpoint] }
	w.model.check = func(i int, b bool) {
		if w.cancel != nil || !w.rows[i].OK {
			return
		}
		if b {
			w.chosen[w.rows[i].Endpoint] = true
		} else {
			delete(w.chosen, w.rows[i].Endpoint)
		}
		w.selectionControls()
	}
	for group := range w.rankModel {
		w.rankModel[group].checked = func(i int) bool { return w.candidateIPs[w.groups[group][i].IP] }
		w.rankModel[group].check = func(i int, b bool) { w.pick(group, i, b) }
		w.rankView[group].CurrentIndexChanged().Attach(w.retestControls)
	}
	w.proto.CurrentIndexChanged().Attach(func() { w.reset(); w.reload(0, false); w.defaultPorts(); w.say("已切换隧道协议。") })
	w.family.CurrentIndexChanged().Attach(w.changeFamily)
	w.device.CurrentIndexChanged().Attach(w.changeDevice)
	w.input.TextChanged().Attach(func() {
		w.candidatesDirty = true
		win.SetTimer(w.app.window.Handle(), candidateTimer, 100, 0)
	})
	w.resultView.CurrentIndexChanged().Attach(w.retestControls)
	w.order.CurrentIndexChanged().Attach(w.drawResults)
	w.showView(0)
}

func (w *warpDesktop) fileSelected() bool {
	return w.fileName != "" && w.proto.CurrentIndex() == 0 && w.device.CurrentIndex() == len(w.devices)
}
func (w *warpDesktop) selected() *webDevice {
	i := w.device.CurrentIndex()
	if i < 0 || i >= len(w.devices) {
		return nil
	}
	return &w.devices[i]
}
func (w *warpDesktop) profileReady() bool {
	d := w.selected()
	return w.fileSelected() || d != nil && d.Ready
}

func (w *warpDesktop) request() webRequest {
	q := webRequest{Protocol: tunnelProtocol(w.proto.CurrentIndex()), Family: familyName(w.family.CurrentIndex()), Ports: w.ports.Text(), Candidates: w.input.Text(), Speed: w.speed,
		Rounds: w.rounds, Timeout: w.timeout}
	if w.fileSelected() {
		q.Launch = true
	} else if d := w.selected(); d != nil {
		q.Slot = d.ID
		q.Revision = d.Revision
	}
	return q
}
func (w *warpDesktop) defaultPorts() {
	if w.fileSelected() {
		w.ports.SetText(strconv.Itoa(int(w.filePort)))
		return
	}
	p := portPresets[w.proto.CurrentIndex()]
	var parts []string
	for _, port := range p.ports[:p.checked] {
		parts = append(parts, strconv.Itoa(int(port)))
	}
	w.ports.SetText(strings.Join(parts, ","))
}
func (w *warpDesktop) reload(preferred int, file bool) {
	v, err := w.app.api.dispatch(context.Background(), "devices", webRequest{Protocol: tunnelProtocol(w.proto.CurrentIndex())})
	if err != nil {
		w.say(err.Error())
		return
	}
	list := v.(map[string]any)
	w.devices = list["items"].([]webDevice)
	if preferred == 0 {
		preferred = list["selected"].(int)
	}
	items := make([]string, 0, len(w.devices)+1)
	index := -1
	for i, d := range w.devices {
		state := "未注册"
		if d.Ready {
			state = "已就绪"
		} else if d.Registered {
			state = "待完成"
		}
		items = append(items, fmt.Sprintf("设备 %d · %s", d.ID, state))
		if d.ID == preferred {
			index = i
		}
	}
	if w.fileName != "" && w.proto.CurrentIndex() == 0 {
		if file || index < 0 {
			index = len(items)
		}
		items = append(items, "配置 · "+w.fileName)
	}
	if len(items) == 0 {
		items = append(items, "暂无设备")
		index = 0
	}
	w.slotUpdating = true
	w.device.SetModel(items)
	w.device.SetCurrentIndex(index)
	w.slotUpdating = false
	w.controls()
}
func (w *warpDesktop) changeDevice() {
	if w.slotUpdating || w.cancel != nil {
		return
	}
	if w.selected() != nil {
		if _, err := w.app.api.dispatch(context.Background(), "select", w.request()); err != nil {
			w.say(err.Error())
			w.reload(0, false)
			return
		}
	}
	w.reset()
	w.defaultPorts()
	w.say("已切换设备或配置。")
	w.controls()
}
func (w *warpDesktop) reset() {
	w.rows = nil
	w.passed = 0
	metricTexts(w.metrics, [3]string{"0", "—", "—"})
	w.chosen = map[string]bool{}
	w.model.reset(nil)
	w.groups = [2][]libraryEntry{}
	for i := range w.rankModel {
		w.rankModel[i].reset(nil)
	}
	w.families = libraryState{families: w.addressFamilies()}
	w.setCandidates("")
	w.showView(0)
}
func (w *warpDesktop) addressFamilies() addressFamilies {
	switch w.family.CurrentIndex() {
	case 1:
		return wantIPv4
	case 2:
		return wantIPv6
	default:
		return bothFamilies
	}
}
func (w *warpDesktop) changeFamily() {
	next := w.addressFamilies()
	if next == w.families.families {
		return
	}
	rows, err := parseCandidates(w.input.Text())
	if err != nil {
		w.family.SetCurrentIndex(slices.Index([]addressFamilies{bothFamilies, wantIPv4, wantIPv6}, w.families.families))
		w.say(err.Error())
		return
	}
	w.setCandidates(endpointText(w.families.switchFamilies(next, rows)))
	w.controls()
}

const candidateTimer = 0x4e47

func (w *warpDesktop) setCandidates(text string) {
	w.input.SetText(text)
	w.indexCandidates()
}

func (w *warpDesktop) indexCandidates() {
	if !w.candidatesDirty {
		return
	}
	w.candidatesDirty = false
	win.KillTimer(w.app.window.Handle(), candidateTimer)
	next := make(map[string]bool)
	for i, line := range strings.Split(w.input.Text(), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			if ep, err := parseCandidateLine(line, i+1); err == nil {
				next[ep.Addr().String()] = true
			}
		}
	}
	if maps.Equal(w.candidateIPs, next) {
		return
	}
	w.candidateIPs = next
	if label := strconv.Itoa(len(next)); w.metrics[0].Text() != label {
		w.metrics[0].SetText(label)
	}
	for i := range w.rankModel {
		if len(w.groups[i]) > 0 {
			w.rankModel[i].PublishRowsChanged(0, len(w.groups[i])-1)
		}
	}
}
func (w *warpDesktop) controls() {
	if !w.ready {
		return
	}
	idle := w.cancel == nil
	w.updateActions()
	for _, control := range []walk.Widget{w.proto, w.device, w.family, w.ports, w.input, w.manage, w.verificationSettings, w.deviceAction} {
		setEnabled(control, idle)
	}
	dev := w.selected()
	ready := w.profileReady()
	primary := "注册设备…"
	if ready {
		primary = "预览原始节点"
	} else if dev == nil {
		primary = "新增设备"
	}
	if w.deviceAction.Text() != primary {
		w.deviceAction.SetText(primary)
	}
	caption := "注销并删除…"
	if w.fileSelected() {
		caption = "移除配置"
	}
	w.removeAction.SetText(caption)
	w.removeAction.SetEnabled(idle && (dev != nil || w.fileSelected()))
	w.importAction.SetEnabled(idle && w.proto.CurrentIndex() == 0)
	w.previewAction.SetEnabled(idle && ready)
	w.testAction.SetEnabled(idle && ready)
	setEnabled(w.original, idle && ready)
	setEnabled(w.verify, idle && ready)
	w.selectionControls()
	w.retestControls()
	for i := range w.rankModel {
		available := idle && w.addressFamilies().includes(i)
		setEnabled(w.appendBtn[i], available && len(w.groups[i]) > 0)
	}
	w.updateView()
}
func (w *warpDesktop) selectionControls() {
	idle := w.cancel == nil
	setEnabled(w.selectAll, idle && w.passed > 0)
	caption := "全选通过"
	if w.passed > 0 && len(w.chosen) == w.passed {
		caption = "清除勾选"
	}
	if w.selectAll.Text() != caption {
		w.selectAll.SetText(caption)
	}
	setEnabled(w.copyBtn, idle && len(w.chosen) > 0)
	setEnabled(w.exportBtn, idle && len(w.chosen) > 0)
}

func (w *warpDesktop) retestControls() {
	ready := w.cancel == nil && w.profileReady()
	setEnabled(w.retest, ready && w.resultView.CurrentIndex() >= 0)
	for i, view := range w.rankView {
		setEnabled(w.rankTest[i], ready && w.addressFamilies().includes(i) && view.CurrentIndex() >= 0)
	}
}
func (w *warpDesktop) task(action, msg string, q webRequest, done func(any, error)) {
	progress := action == "library" || action == "verify" || action == "retest"
	w.app.runJob(&w.desktopJob, msg, progress, func(ctx context.Context) (any, error) { return w.app.api.dispatch(ctx, action, q) }, done)
}
func (w *warpDesktop) addDevice() {
	v, err := w.app.api.dispatch(context.Background(), "add", webRequest{Protocol: tunnelProtocol(w.proto.CurrentIndex())})
	if err != nil {
		w.say(err.Error())
		return
	}
	w.reset()
	w.reload(v.(int), false)
	w.defaultPorts()
	w.say(fmt.Sprintf("已新增设备 %d，可手动注册。", v))
}
func (w *warpDesktop) registerDevice() {
	q := w.request()
	msg := fmt.Sprintf("是否接受 Cloudflare 应用服务条款并注册设备 %d？\n\n%s", q.Slot, termsURL)
	if walk.MsgBox(w.app.window, "注册 WARP 设备", msg, walk.MsgBoxYesNo|walk.MsgBoxIconQuestion) != walk.DlgCmdYes {
		return
	}
	q.Accepted = true
	w.task("register", "正在注册设备…", q, func(_ any, err error) {
		w.reload(q.Slot, false)
		if err == nil {
			w.say("设备已注册。")
		}
	})
}
func (w *warpDesktop) removeDevice() {
	q := w.request()
	if w.fileSelected() {
		if _, err := w.app.api.dispatch(context.Background(), "forget-config", q); err != nil {
			w.say(err.Error())
			return
		}
		w.fileName = ""
		w.filePort = 0
		w.reset()
		w.reload(0, false)
		w.defaultPorts()
		w.say("已移除本次导入的配置。")
		return
	}
	d := w.selected()
	if d == nil {
		return
	}
	msg := fmt.Sprintf("删除空设备 %d？", d.ID)
	if d.Registered {
		msg = fmt.Sprintf("向 Cloudflare 注销设备 %d 并删除本机凭据？该设备导出的节点将失去连接权限。", d.ID)
	}
	if walk.MsgBox(w.app.window, "注销并删除", msg, walk.MsgBoxYesNo|walk.MsgBoxIconQuestion) != walk.DlgCmdYes {
		return
	}
	w.task("delete", "正在处理设备…", q, func(_ any, err error) {
		if err == nil {
			w.reset()
			w.say("设备已删除。")
		}
		w.reload(0, false)
	})
}
func (w *warpDesktop) chooseConfig() {
	if w.cancel == nil {
		w.app.choose("导入 WireGuard 配置", "WireGuard 配置 (*.conf;*.ini)|*.conf;*.ini|所有文件 (*.*)|*.*", w.loadFile)
	}
}
func (w *warpDesktop) loadFile(path string) {
	if w.cancel != nil {
		return
	}
	w.app.showModule(0)
	p, err := readProfile(path)
	if err != nil {
		w.say(err.Error())
		return
	}
	if w.fileName != "" {
		_, err = w.app.api.dispatch(context.Background(), "forget-config", webRequest{Launch: true})
		if err != nil {
			w.say(err.Error())
			return
		}
	}
	w.app.api.opened.Store(&openedConfig{name: filepath.Base(path), profile: p})
	w.fileName = filepath.Base(path)
	w.filePort = p.endpointPort
	w.proto.SetCurrentIndex(0)
	w.reset()
	w.reload(0, true)
	w.defaultPorts()
	w.say("已导入 " + w.fileName)
}
func (w *warpDesktop) getOriginal() {
	w.task("original", "正在载入签发入口…", w.request(), func(v any, err error) {
		if err == nil {
			w.setCandidates(winLines(v.(string)))
			w.say("已载入签发入口。")
		}
	})
}
func (w *warpDesktop) library() {
	q := w.request()
	group := 0
	if q.Family == "6" {
		group = 1
	}
	w.showView(group + 1)
	w.task("library", "正在测全库延迟…", q, func(v any, err error) {
		if err != nil {
			return
		}
		r := v.(libraryResponse)
		for i, entries := range r.Groups {
			if !w.addressFamilies().includes(i) {
				continue
			}
			w.groups[i] = entries
			rows := make([][]string, 0, len(entries))
			for n, e := range entries {
				rows = append(rows, []string{strconv.Itoa(n + 1), e.IP, e.Delay})
			}
			w.rankModel[i].reset(rows)
		}
		w.setCandidates(winLines(r.Selected))
		w.say(fmt.Sprintf("已按延迟选入 %d 个候选 IP，每个地址族最多 10 个。", len(w.candidateIPs)))
	})
}
func (w *warpDesktop) pick(group, index int, on bool) {
	if w.cancel != nil || !w.addressFamilies().includes(group) {
		return
	}
	ip := netip.MustParseAddr(w.groups[group][index].IP)
	w.indexCandidates()
	rows, err := parseCandidates(w.input.Text())
	if err != nil {
		w.say(err.Error())
		return
	}
	if !on {
		rows = slices.DeleteFunc(rows, func(ep netip.AddrPort) bool { return ep.Addr() == ip })
	} else if !w.candidateIPs[ip.String()] {
		rows = append(rows, netip.AddrPortFrom(ip, 0))
	}
	w.setCandidates(endpointText(rows))
}
func (w *warpDesktop) appendRank(group int) {
	w.indexCandidates()
	rows, err := parseCandidates(w.input.Text())
	if err != nil {
		w.say(err.Error())
		return
	}
	n := 0
	for _, e := range w.groups[group] {
		if n >= int(w.amount[group].Value()) {
			break
		}
		if e.OK && !w.candidateIPs[e.IP] {
			rows = append(rows, netip.AddrPortFrom(netip.MustParseAddr(e.IP), 0))
			n++
		}
	}
	w.setCandidates(endpointText(rows))
	w.say(fmt.Sprintf("本榜已追加 %d 个 IP。", n))
}
func (w *warpDesktop) testRank(group int) {
	i := w.rankView[group].CurrentIndex()
	if i >= 0 && i < len(w.groups[group]) && w.addressFamilies().includes(group) {
		w.test(w.groups[group][i].IP, false, false)
	}
}
func (w *warpDesktop) retestSelected() {
	i := w.resultView.CurrentIndex()
	if i >= 0 && i < len(w.rows) {
		w.test(w.rows[i].Endpoint, true, false)
	}
}
func (w *warpDesktop) test(endpoint string, retest, original bool) {
	if !w.profileReady() || w.cancel != nil {
		return
	}
	q := w.request()
	action := "verify"
	if retest {
		action = "retest"
	}
	if original {
		q.Candidates = ""
	}
	if endpoint != "" {
		q.Candidates = endpoint
		q.Family = "both"
	}
	if w.currentView != 0 {
		w.showView(0)
	}
	w.task(action, "正在验证 WARP 隧道…", q, func(v any, err error) {
		if err != nil {
			return
		}
		in := v.([]webResult)
		if endpoint == "" {
			w.rows = nil
			w.chosen = map[string]bool{}
		}
		indices := make(map[string]int, len(w.rows)+len(in))
		for i, r := range w.rows {
			indices[r.Endpoint] = i
		}
		for _, r := range in {
			i, exists := indices[r.Endpoint]
			if !r.OK {
				delete(w.chosen, r.Endpoint)
			} else if !exists || !w.rows[i].OK {
				w.chosen[r.Endpoint] = true
			}
			if !exists {
				indices[r.Endpoint] = len(w.rows)
				w.rows = append(w.rows, r)
			} else {
				w.rows[i] = r
			}
		}
		w.drawResults()
		w.say(fmt.Sprintf("通过 %d / %d 个入口。", w.passed, len(w.rows)))
	})
}
func (w *warpDesktop) selectedEndpoints() []string {
	var eps []string
	for _, r := range w.rows {
		if w.chosen[r.Endpoint] {
			eps = append(eps, r.Endpoint)
		}
	}
	return eps
}
func (w *warpDesktop) toggleAll() {
	clearOnly := len(w.chosen) == w.passed
	clear(w.chosen)
	if !clearOnly {
		for _, r := range w.rows {
			if r.OK {
				w.chosen[r.Endpoint] = true
			}
		}
	}
	if len(w.rows) > 0 {
		w.model.PublishRowsChanged(0, len(w.rows)-1)
	}
	w.selectionControls()
}
func (w *warpDesktop) copySelected() {
	if err := walk.Clipboard().SetText(strings.Join(w.selectedEndpoints(), "\r\n")); err != nil {
		w.say(err.Error())
	} else {
		w.say(fmt.Sprintf("已复制 %d 个入口。", len(w.chosen)))
	}
}
func (w *warpDesktop) yaml(original bool) {
	q := w.request()
	names := w.names
	q.Name = &names
	action, title := "preview", "原始节点 · 未验证"
	if !original {
		action = "export"
		title = "已验证节点 · OpenClash YAML"
		q.Family = "both"
		q.Candidates = strings.Join(w.selectedEndpoints(), "\n")
	}
	w.task(action, "正在生成 YAML…", q, func(v any, err error) {
		if err == nil {
			w.say(title)
			w.app.textDialog(title, v.(string), "warp-nodes.yaml", "YAML (*.yaml)|*.yaml")
		}
	})
}

func (w *warpDesktop) drawResults() {
	fastest, lowest := 0., math.Inf(1)
	w.passed = 0
	fastestPassed := 0.
	for _, r := range w.rows {
		if r.OK {
			w.passed++
			fastestPassed = max(fastestPassed, r.Mbps)
		}
		fastest = max(fastest, r.Mbps)
		if r.Latency > 0 {
			lowest = min(lowest, r.Latency)
		}
	}
	score := func(r webResult) float64 {
		s := 0.
		if fastest > 0 {
			s += 0.6 * r.Mbps / fastest
		}
		if r.Latency > 0 {
			s += 0.4 * lowest / r.Latency
		}
		return s
	}
	delay := func(r webResult) float64 {
		if r.Latency <= 0 {
			return math.Inf(1)
		}
		return r.Latency
	}
	mode := sortMode(w.order.CurrentIndex())
	slices.SortStableFunc(w.rows, func(a, b webResult) int {
		if a.OK != b.OK {
			if a.OK {
				return -1
			}
			return 1
		}
		result := 0
		switch mode {
		case sortDownload:
			result = cmp.Compare(b.Mbps, a.Mbps)
		case sortLatency:
			result = cmp.Compare(delay(a), delay(b))
		case sortCombined:
			if (a.Mbps > 0) != (b.Mbps > 0) {
				return cmp.Compare(b.Mbps, a.Mbps)
			}
			result = cmp.Compare(score(b), score(a))
		}
		if result != 0 {
			return result
		}
		if d := cmp.Compare(b.Passes*a.Attempts, a.Passes*b.Attempts); d != 0 {
			return d
		}
		return cmp.Compare(delay(a), delay(b))
	})
	cells := make([][]string, 0, len(w.rows))
	for i, r := range w.rows {
		cells = append(cells, []string{strconv.Itoa(i + 1), r.Endpoint, metric(r.Latency, 0), metric(r.Mbps, 2), fmt.Sprintf("%d / %d", r.Passes, r.Attempts), r.Status})
	}
	w.model.reset(cells)
	passes := "—"
	if len(w.rows) > 0 {
		passes = fmt.Sprintf("%d / %d", w.passed, len(w.rows))
	}
	metricTexts(w.metrics, [3]string{strconv.Itoa(len(w.candidateIPs)), passes, metric(fastestPassed, 1)})
	w.controls()
}
