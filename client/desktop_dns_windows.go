package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/lxn/walk"
	d "github.com/lxn/walk/declarative"
)

func (c *cdnDesktop) editDNS() {
	v, err := c.app.api.dnsAction(context.Background(), "status", webRequest{})
	if err != nil {
		c.say(err.Error())
		return
	}
	cfg := v.Config
	var dlg *walk.Dialog
	var domain, zone, token *walk.LineEdit
	var typ *desktopChoice
	var enabled *walk.CheckBox
	var count, interval, jmin, jmax, latency, speed, keep *walk.NumberEdit
	var ok, cancel *walk.PushButton
	typeIndex := 0
	if cfg.Type == "AAAA" {
		typeIndex = 1
	}
	tokenHint := "Cloudflare API Token"
	if v.HasToken {
		tokenHint = "已配置，留空沿用"
	}
	number := func(dst **walk.NumberEdit, n, lo, hi float64, decimals int) d.NumberEdit {
		return d.NumberEdit{AssignTo: dst, Value: n, MinValue: lo, MaxValue: hi, Decimals: decimals}
	}
	row := func(label string, control d.Widget) d.Composite {
		return d.Composite{Layout: desktopRow{columns: []int{112, 0}, height: 38, gap: 8}, Children: []d.Widget{textLabel("", label), recessed(control, 38)}}
	}
	pair := func(a, b d.Widget) d.Composite {
		return d.Composite{Layout: desktopRow{columns: []int{0, 0}, height: 40, gap: 18}, Children: []d.Widget{a, b}}
	}
	form := d.Dialog{AssignTo: &dlg, Title: "Cloudflare DNS 设置", MinSize: d.Size{Width: 600}, Layout: d.VBox{Margins: d.Margins{Left: 24, Right: 24, Top: 18, Bottom: 16}, Spacing: 8}, DefaultButton: &ok, CancelButton: &cancel, Children: []d.Widget{
		row("目标域名", d.LineEdit{AssignTo: &domain, Text: cfg.Domain, CueBanner: "edge.example.com"}),
		row("Zone ID", d.LineEdit{AssignTo: &zone, Text: cfg.Zone, CueBanner: "可留空，自动查找需要 Zone Read 权限"}),
		row("API Token", d.LineEdit{AssignTo: &token, PasswordMode: true, CueBanner: tokenHint}),
		pair(row("记录类型", choiceField{AssignTo: &typ, Model: []string{"A · IPv4", "AAAA · IPv6"}, CurrentIndex: typeIndex}), row("记录数", number(&count, float64(cfg.Count), 0, 10, 0))),
		textLabel("subtitle", "0 表示沿用当前数量，无记录时建 3 条。同步使用仅 DNS（灰云），TTL 60 秒。"),
		pair(row("延迟上限 ms", number(&latency, cfg.MaxLatency, 1, 2000, 1)), row("带宽下限 Mbps", number(&speed, cfg.MinSpeed, .1, 10000, 1))),
		pair(row("检查间隔 分钟", number(&interval, float64(cfg.Interval), 1, 1440, 0)), row("历史份数", number(&keep, float64(cfg.Keep), 0, 10, 0))),
		pair(row("波动起点 秒", number(&jmin, float64(cfg.JitterMin), 0, 10000, 0)), row("波动终点 秒", number(&jmax, float64(cfg.JitterMax), 0, 10000, 0))),
		d.CheckBox{AssignTo: &enabled, Text: "程序运行期间定时检查并更新 DNS", Checked: cfg.Enabled},
		buttonRow(d.HSpacer{}, styledButton(&cancel, "soft", "取消", 88, 42, func() { dlg.Cancel() }), styledButton(&ok, "primary", "保存设置", 112, 42, func() {
			cfg.Domain, cfg.Zone, cfg.Token = domain.Text(), zone.Text(), token.Text()
			cfg.Type = []string{"A", "AAAA"}[typ.CurrentIndex()]
			cfg.Interval, cfg.Count, cfg.Keep = int(interval.Value()), int(count.Value()), int(keep.Value())
			cfg.JitterMin, cfg.JitterMax = int(jmin.Value()), int(jmax.Value())
			cfg.MaxLatency, cfg.MinSpeed, cfg.Enabled = latency.Value(), speed.Value(), enabled.Checked()
			if _, err := c.app.api.dnsAction(context.Background(), "save", webRequest{DNS: &cfg}); err != nil {
				walk.MsgBox(dlg, "DNS 设置", err.Error(), walk.MsgBoxIconError)
				return
			}
			c.say("已保存 DNS 设置。")
			dlg.Accept()
		})),
	}}
	if err := c.app.runDialog(form, nil); err != nil {
		c.say(err.Error())
	}
}

func (c *cdnDesktop) dnsStep(step string) {
	var q webRequest
	view := step
	if step == "retest" {
		i := c.view.CurrentIndex()
		if i < 0 || i >= len(c.rows) {
			return
		}
		q.Candidates = c.rows[i].IP
		view = c.dnsSource
	}
	c.app.runJob(&c.desktopJob, "正在处理 Cloudflare DNS…", false, func(ctx context.Context) (any, error) { return c.app.api.dnsAction(ctx, step, q) }, func(value any, err error) {
		if err != nil {
			return
		}
		v := value.(dnsView)
		rows := v.Ranked
		switch view {
		case "check":
			rows = v.Checked
		case "discover":
			rows = v.Fresh
		}
		if len(rows) > 0 && step != "read" {
			c.show(rows, v.Message)
			c.dnsSource = view
		} else {
			c.say(v.Message)
		}
	})
}

func dnsTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Local().Format("2006-01-02 15:04:05")
}
func (c *cdnDesktop) dnsDetails() {
	v, err := c.app.api.dnsAction(context.Background(), "status", webRequest{})
	if err != nil {
		c.say(err.Error())
		return
	}
	target := v.Config.Domain
	if target == "" {
		target = "尚未设置域名"
	}
	var report strings.Builder
	fmt.Fprintf(&report, "%s  ·  %s\n下次定时检查  %s\n上次操作  %s  %s\n\n当前 DNS\n", target, v.Config.Type, dnsTime(v.Next), dnsTime(v.Last), v.Message)
	if len(v.Current) == 0 {
		report.WriteString("尚无记录\n")
	} else {
		report.WriteString(strings.Join(v.Current, "\n") + "\n")
	}
	report.WriteString("\n变更历史\n")
	if len(v.History) == 0 {
		report.WriteString("尚无变更")
	}
	for _, h := range v.History {
		fmt.Fprintf(&report, "%s\n  %s → %s\n", dnsTime(h.Time), strings.Join(h.Before, ", "), strings.Join(h.After, ", "))
	}
	var dlg *walk.Dialog
	var closeBtn *walk.PushButton
	step := ""
	buttons := []d.Widget{}
	for _, a := range [][2]string{{"read", "读取 DNS"}, {"check", "检测当前 IP"}, {"discover", "优选新 IP"}, {"rank", "综合排序"}, {"write", "写入 DNS"}} {
		buttons = append(buttons, styledButton(nil, "soft", a[1], 101, 42, func() { step = a[0]; dlg.Accept() }))
	}
	viewRows := []d.Widget{}
	for _, a := range []struct {
		name, source string
		rows         []cdnRow
	}{{"当前检测", "check", v.Checked}, {"新 IP", "discover", v.Fresh}, {"综合排序", "rank", v.Ranked}} {
		b := styledButton(nil, "link", fmt.Sprintf("%s (%d)", a.name, len(a.rows)), 124, 34, func() { c.show(a.rows, a.name); c.dnsSource = a.source; dlg.Accept() })
		b.Enabled = len(a.rows) > 0
		viewRows = append(viewRows, b)
	}
	form := d.Dialog{AssignTo: &dlg, Title: "DNS 记录与步骤", MinSize: d.Size{Width: 590}, Layout: d.VBox{Margins: d.Margins{Left: 20, Right: 20, Top: 14, Bottom: 12}, Spacing: 10}, CancelButton: &closeBtn, Children: []d.Widget{
		recessed(d.TextEdit{Text: winLines(report.String()), ReadOnly: true, VScroll: true}, 208),
		buttonRow(viewRows...), buttonRow(buttons...), buttonRow(d.HSpacer{}, styledButton(&closeBtn, "soft", "关闭", 90, 40, func() { dlg.Cancel() })),
	}}
	if err := c.app.runDialog(form, nil); err != nil {
		c.say(err.Error())
		return
	}
	if step != "" {
		c.dnsStep(step)
	}
}
