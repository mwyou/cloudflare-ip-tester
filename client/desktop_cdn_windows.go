package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/lxn/walk"
	d "github.com/lxn/walk/declarative"
)

type cdnDesktop struct {
	dnsSource string
	desktopJob
	app                                               *desktopApp
	family                                            *desktopChoice
	count                                             *walk.NumberEdit
	input                                             *walk.TextEdit
	selectAll, retest, copyBtn, exportBtn             *walk.PushButton
	chosen                                            map[string]bool
	selectCount                                       *walk.Label
	dnsSetup, dnsSteps, dnsRun, importBtn, serviceBtn *walk.PushButton
	actions                                           *walk.Composite
	metrics                                           [3]*walk.Label
	empty                                             desktopEmpty
	model                                             desktopTable
	view                                              *walk.TableView
	rows                                              []cdnRow
	ready                                             bool
}

func (c *cdnDesktop) page() d.Composite {
	t := &c.app.theme
	margin := d.Margins{Left: 30, Right: 30, Top: 21, Bottom: 21}
	svc := styledButton(&c.serviceBtn, "link", "读取测速服务", 0, 32, c.service)
	svc.Visible = os.Getenv("CDN_SERVICE_URL") != ""
	left := d.ScrollView{HorizontalFixed: true, MinSize: d.Size{Width: optionsWidth}, MaxSize: d.Size{Width: optionsWidth},
		Layout: d.VBox{Margins: d.Margins{Left: 4, Right: 4, Top: 4, Bottom: 4}, SpacingZero: true, Alignment: d.AlignHNearVNear}, Children: []d.Widget{
			t.panel("sheet", margin, 8, textLabel("cardTitle", "测速设置"),
				settingField("地址族", choiceField{AssignTo: &c.family, Model: familyLabels, CurrentIndex: 0, StretchFactor: 1, Accessibility: d.Accessibility{Name: "CDN 地址族"}}),
				settingField("下载数量", d.NumberEdit{AssignTo: &c.count, MinValue: 1, MaxValue: 50, Value: 10.0, Decimals: 0, StretchFactor: 1, Accessibility: d.Accessibility{Name: "下载测速数量"}}),
				textLabel("subtitle", "指定 IP"), recessed(candidateEdit{AssignTo: &c.input, Accessibility: d.Accessibility{Name: "CDN 候选 IP"}}, 132),
				textLabel("subtitle", "留空时使用 Cloudflare 网段。"), c.buttons("开始 CDN 测速", func() { c.test("") }),
				styledButton(&c.importBtn, "link", "导入 CSV 或 JSON…", 0, 34, c.chooseResult), svc),
			d.VSpacer{Size: 2}, t.panel("sheet", margin, 8, textLabel("cardTitle", "Cloudflare DNS"),
				buttonRow(styledButton(&c.dnsSetup, "soft", "DNS 设置…", 106, 38, c.editDNS), styledButton(&c.dnsSteps, "soft", "记录与步骤…", 118, 38, c.dnsDetails)),
				styledButton(&c.dnsRun, "primary", "立即检查并更新", 0, 42, func() { c.dnsStep("run") })),
			d.VSpacer{},
		}}
	actions := buttonRow(styledButton(&c.selectAll, "link", "全选", 80, 36, c.toggleAll), d.Label{AssignTo: &c.selectCount, Name: "subtitle", Text: "已选 0"}, d.HSpacer{}, styledButton(&c.copyBtn, "soft", "复制所选 IP", 100, 40, c.copyIPs), styledButton(&c.exportBtn, "soft", "导出所选 CSV…", 124, 40, c.export))
	actions.AssignTo = &c.actions
	results := t.panel("sheet", d.Margins{Left: 28, Right: 28, Top: 16, Bottom: 24}, 12,
		buttonRow(textLabel("cardTitle", "速度排行榜"), d.HSpacer{}, styledButton(&c.retest, "link", "重测当前行", 94, 32, c.testSelected)),
		desktopList(&c.view, "CDN 排行榜", &c.model, true, c.testSelected, tableColumn("排名", 65), tableColumn("IP 地址", 190), tableColumn("TCP 延迟 ms", 101), tableColumn("下载 Mbps", 104), tableColumn("机房", 70)),
		c.empty.build(t), actions)
	results.StretchFactor = 1
	right := d.Composite{StretchFactor: 1, Layout: d.VBox{Margins: d.Margins{Left: 4, Right: 4, Top: 4, Bottom: 4}, Spacing: 6}, Children: []d.Widget{
		t.readouts([3]string{"已测 IP", "最快下载 · Mbps", "最低延迟 · ms"}, &c.metrics), results}}
	return c.app.modulePage(1, &c.desktopJob, left, right)
}
func (c *cdnDesktop) bind() {
	c.chosen = make(map[string]bool)
	c.model.checked = func(i int) bool { return c.chosen[c.rows[i].IP] }
	c.model.check = func(i int, b bool) {
		if b {
			c.chosen[c.rows[i].IP] = true
		} else {
			delete(c.chosen, c.rows[i].IP)
		}
		c.selectionControls()
	}
	c.ready = true
	c.view.CurrentIndexChanged().Attach(c.retestControl)
}
func (c *cdnDesktop) retestControl() {
	setEnabled(c.retest, c.cancel == nil && c.view.CurrentIndex() >= 0)
}
func (c *cdnDesktop) selectionControls() {
	n := len(c.chosen)
	if count := fmt.Sprintf("已选 %d", n); c.selectCount.Text() != count {
		c.selectCount.SetText(count)
	}
	label := "全选"
	if n > 0 && n == len(c.rows) {
		label = "清除勾选"
	}
	if c.selectAll.Text() != label {
		c.selectAll.SetText(label)
	}
	setEnabled(c.copyBtn, n > 0)
	setEnabled(c.exportBtn, n > 0)
}
func (c *cdnDesktop) toggleAll() {
	all := len(c.chosen) == len(c.rows)
	clear(c.chosen)
	if !all {
		for _, r := range c.rows {
			c.chosen[r.IP] = true
		}
	}
	if len(c.rows) > 0 {
		c.model.PublishRowsChanged(0, len(c.rows)-1)
	}
	c.selectionControls()
}
func (c *cdnDesktop) selectedRows() []cdnRow {
	var rows []cdnRow
	for _, r := range c.rows {
		if c.chosen[r.IP] {
			rows = append(rows, r)
		}
	}
	return rows
}
func (c *cdnDesktop) controls() {
	if !c.ready {
		return
	}
	idle := c.cancel == nil
	has := len(c.rows) > 0
	c.updateActions()
	for _, ctrl := range []walk.Widget{c.family, c.input, c.count, c.importBtn, c.serviceBtn, c.dnsSetup, c.dnsRun, c.dnsSteps} {
		setEnabled(ctrl, idle)
	}
	c.selectionControls()
	setVisible(c.retest, has)
	c.retestControl()
	setVisible(c.view, has)
	setVisible(c.actions, has)
	title, hint := "等待 CDN 测速", "点击「开始 CDN 测速」，或导入已有结果。"
	if !idle {
		title = c.jobCaption
		hint = "进度显示在窗口底部，可随时停止。"
	}
	c.empty.update(!has, title, hint)
}
func (c *cdnDesktop) show(rows []cdnRow, message string) {
	c.dnsSource = ""
	checked := make(map[string]bool, len(c.chosen))
	for _, r := range rows {
		if c.chosen[r.IP] {
			checked[r.IP] = true
		}
	}
	c.chosen = checked
	c.rows = rows
	var fastest, lowest float64
	values := make([][]string, 0, len(rows))
	for i, r := range rows {
		fastest = max(fastest, r.Mbps)
		if r.Latency > 0 && (lowest == 0 || lowest > r.Latency) {
			lowest = r.Latency
		}
		values = append(values, []string{strconv.Itoa(i + 1), r.IP, fmt.Sprintf("%.1f", r.Latency), metric(r.Mbps, 2), r.Colo})
	}
	metricTexts(c.metrics, [3]string{strconv.Itoa(len(rows)), metric(fastest, 1), metric(lowest, 1)})
	c.model.reset(values)
	c.say(message)
	c.controls()
}
func (c *cdnDesktop) testSelected() {
	i := c.view.CurrentIndex()
	if i >= 0 && i < len(c.rows) {
		if c.dnsSource != "" {
			c.dnsStep("retest")
		} else {
			c.test(c.rows[i].IP)
		}
	}
}
func (c *cdnDesktop) test(ip string) {
	q := webRequest{Candidates: c.input.Text(), Family: familyName(c.family.CurrentIndex()), Count: int(c.count.Value())}
	if ip != "" {
		q.Candidates = ip
		q.Family = "both"
		q.Count = 1
	}
	c.app.runJob(&c.desktopJob, "正在测试 TCP 延迟和下载速度…", false, func(ctx context.Context) (any, error) { return c.app.api.dispatch(ctx, "cdn", q) }, func(v any, err error) {
		if err != nil {
			return
		}
		rows := v.([]cdnRow)
		if ip != "" {
			rows = append(slices.DeleteFunc(c.rows, func(r cdnRow) bool { return r.IP == ip }), rows...)
			rankCDN(rows)
		}
		c.show(rows, fmt.Sprintf("测速完成，共 %d 个结果。", len(rows)))
	})
}
func (c *cdnDesktop) chooseResult() {
	if c.cancel == nil {
		c.app.choose("导入 CDN 测速结果", "测速结果 (*.csv;*.json)|*.csv;*.json|所有文件 (*.*)|*.*", c.loadFile)
	}
}
func (c *cdnDesktop) loadFile(path string) {
	if c.cancel != nil {
		return
	}
	c.app.showModule(1)
	c.app.runJob(&c.desktopJob, "正在导入测速结果…", false, func(context.Context) (any, error) {
		data, err := readDesktopFile(path, 8<<20)
		if err != nil {
			return nil, err
		}
		return importCDN(data)
	}, func(v any, err error) {
		if err == nil {
			rows := v.([]cdnRow)
			c.show(rows, fmt.Sprintf("已导入 %d 个结果。", len(rows)))
		}
	})
}
func (c *cdnDesktop) service() {
	c.app.runJob(&c.desktopJob, "正在读取测速服务…", false, func(ctx context.Context) (any, error) { return c.app.api.dispatch(ctx, "cdn-service", webRequest{}) }, func(v any, err error) {
		if err == nil {
			rows := v.([]cdnRow)
			c.show(rows, fmt.Sprintf("已读取 %d 个结果。", len(rows)))
		}
	})
}
func (c *cdnDesktop) copyIPs() {
	var ips []string
	for _, r := range c.selectedRows() {
		ips = append(ips, r.IP)
	}
	if len(ips) == 0 {
		return
	}
	if err := walk.Clipboard().SetText(strings.Join(ips, "\r\n")); err != nil {
		c.say(err.Error())
	} else {
		c.say(fmt.Sprintf("已复制 %d 个 IP。", len(ips)))
	}
}
func (c *cdnDesktop) export() {
	rows := c.selectedRows()
	if len(rows) == 0 {
		return
	}
	var data bytes.Buffer
	data.WriteString("\ufeff")
	csvWriter := csv.NewWriter(&data)
	csvWriter.UseCRLF = true
	records := [][]string{{"IP 地址", "平均延迟(ms)", "下载速度(Mbps)", "地区码"}}
	for _, r := range rows {
		records = append(records, []string{r.IP, strconv.FormatFloat(r.Latency, 'f', -1, 64), strconv.FormatFloat(r.Mbps, 'f', -1, 64), r.Colo})
	}
	if err := csvWriter.WriteAll(records); err != nil {
		c.say(err.Error())
		return
	}
	c.app.save(c.app.window, "保存 CDN 排行榜", "cdn-ranking.csv", "CSV (*.csv)|*.csv", data.Bytes())
}
func metric(value float64, precision int) string {
	if value <= 0 {
		return "—"
	}
	return strconv.FormatFloat(value, 'f', precision, 64)
}
