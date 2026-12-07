package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type dnsConfig struct {
	Domain     string  `json:"domain"`
	Zone       string  `json:"zone"`
	Type       string  `json:"type"`
	Token      string  `json:"token,omitempty"`
	Enabled    bool    `json:"enabled"`
	Interval   int     `json:"interval"`
	JitterMin  int     `json:"jitterMin"`
	JitterMax  int     `json:"jitterMax"`
	Count      int     `json:"count"`
	MaxLatency float64 `json:"maxLatency"`
	MinSpeed   float64 `json:"minSpeed"`
	Keep       int     `json:"keep"`
}

type dnsChange struct {
	Time   time.Time `json:"time"`
	Before []string  `json:"before"`
	After  []string  `json:"after"`
}

type dnsState struct {
	Config  dnsConfig   `json:"config"`
	Current []string    `json:"current"`
	Checked []cdnRow    `json:"checked"`
	Fresh   []cdnRow    `json:"fresh"`
	Ranked  []cdnRow    `json:"ranked"`
	History []dnsChange `json:"history"`
	Next    time.Time   `json:"next"`
	Last    time.Time   `json:"last"`
	Message string      `json:"message"`
}

type dnsMonitor struct {
	path string
	cf   cfDNS
	test func(context.Context, string, int) ([]cdnRow, error)
	wake chan struct{}
}

func newDNSMonitor(store *deviceStore) *dnsMonitor {
	return &dnsMonitor{path: filepath.Join(filepath.Dir(store.path), "cdn-monitor.bin"),
		cf:   cfDNS{base: "https://api.cloudflare.com/client/v4", client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}},
		test: runCFST, wake: make(chan struct{}, 1)}
}

func (m *dnsMonitor) load() (dnsState, error) {
	v := dnsState{Config: dnsConfig{Type: "A", Interval: 60, MaxLatency: 100, MinSpeed: 30, Keep: 2, Domain: os.Getenv("CF_DOMAIN"), Zone: os.Getenv("CF_ZONE_ID")}}
	if os.Getenv("RECORD_TYPE") == "AAAA" {
		v.Config.Type = "AAAA"
	}
	data, err := os.ReadFile(m.path)
	if errors.Is(err, os.ErrNotExist) {
		for _, entry := range []struct {
			key string
			dst *float64
		}{{"MAX_LATENCY_MS", &v.Config.MaxLatency}, {"MIN_BANDWIDTH_MBPS", &v.Config.MinSpeed}} {
			if raw := os.Getenv(entry.key); raw != "" {
				n, e := strconv.ParseFloat(raw, 64)
				if e != nil || !finiteNonnegative(n) {
					return v, fmt.Errorf("%s 数值无效", entry.key)
				}
				*entry.dst = n
			}
		}
		return v, nil
	}
	if err != nil {
		return v, err
	}
	raw, err := deviceData(data, false)
	if err != nil {
		return v, err
	}
	defer clear(raw)
	err = json.Unmarshal(raw, &v)
	return v, err
}

func (m *dnsMonitor) save(v *dnsState) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	defer clear(raw)
	data, err := deviceData(raw, true)
	if err != nil {
		return err
	}
	defer clear(data)
	return saveFile(m.path, data)
}

func (c dnsConfig) credential() string {
	if c.Token != "" {
		return c.Token
	}
	return os.Getenv("CF_API_TOKEN")
}

func (v dnsState) view() dnsView {
	has := v.Config.credential() != ""
	v.Config.Token = ""
	return dnsView{dnsState: v, HasToken: has}
}

type dnsView struct {
	dnsState
	HasToken bool   `json:"hasToken"`
	Revision string `json:"revision,omitempty"`
}

var domainLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func validZone(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == 32 && err == nil
}

func (c dnsConfig) validate() error {
	if c.Domain != "" || c.Enabled {
		labels := strings.Split(c.Domain, ".")
		if len(labels) < 2 || len(c.Domain) > 253 {
			return errors.New("请填写完整域名")
		}
		if _, err := netip.ParseAddr(c.Domain); err == nil {
			return errors.New("请填写域名")
		}
		for _, label := range labels {
			if !domainLabel.MatchString(label) {
				return errors.New("域名格式无效，国际化域名请使用 Punycode")
			}
		}
	}
	if c.Zone != "" && !validZone(c.Zone) {
		return errors.New("Zone ID 应为 32 位十六进制字符")
	}
	if c.Type != "A" && c.Type != "AAAA" {
		return errors.New("记录类型请选择 A 或 AAAA")
	}
	if c.Enabled && c.credential() == "" {
		return errors.New("启用定时更新需要 Cloudflare API Token")
	}
	if c.Interval < 1 || c.Interval > 1440 || c.JitterMin < 0 || c.JitterMax < c.JitterMin || c.JitterMax > 10000 {
		return errors.New("间隔应为 1–1440 分钟，波动范围应在 0–10000 秒内，起点不能大于终点")
	}
	if c.Count < 0 || c.Count > 10 || c.Keep < 0 || c.Keep > 10 {
		return errors.New("记录数和历史份数应在 0–10 之间")
	}
	if !finiteNonnegative(c.MaxLatency) || c.MaxLatency < 1 || c.MaxLatency > 2000 || !finiteNonnegative(c.MinSpeed) || c.MinSpeed < 0.1 || c.MinSpeed > 10000 {
		return errors.New("延迟应为 1–2000 ms，带宽应为 0.1–10000 Mbps")
	}
	return nil
}

func (c dnsConfig) next(now time.Time) time.Time {
	return now.Add(time.Duration(c.Interval)*time.Minute + time.Duration(c.JitterMin+rand.IntN(1+c.JitterMax-c.JitterMin))*time.Second)
}

func (v *dnsState) configure(c dnsConfig, now time.Time) error {
	c.Domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(c.Domain), "."))
	c.Zone = strings.ToLower(strings.TrimSpace(c.Zone))
	c.Token = strings.TrimSpace(c.Token)
	if c.Token == "" {
		c.Token = v.Config.Token
	}
	if err := c.validate(); err != nil {
		return err
	}
	old := v.Config
	if old.Domain != c.Domain || old.Zone != c.Zone || old.Type != c.Type {
		*v = dnsState{}
	}
	if !c.Enabled {
		v.Next = time.Time{}
	} else if v.Next.IsZero() || c.Interval != old.Interval || c.JitterMin != old.JitterMin || c.JitterMax != old.JitterMax {
		v.Next = c.next(now)
	}
	v.Config = c
	v.History = v.History[:min(c.Keep, len(v.History))]
	return nil
}

func (v *dnsState) targetCount() (int, error) {
	if v.Config.Count > 0 {
		return v.Config.Count, nil
	}
	if len(v.Current) > 10 {
		return 0, errors.New("现有记录超过 10 条，请明确指定目标记录数")
	}
	if len(v.Current) == 0 {
		return 3, nil
	}
	return len(v.Current), nil
}

var cfRanges = func() []netip.Prefix {
	var prefixes []netip.Prefix
	for _, s := range append(strings.Fields(cdnV4), cdnV6...) {
		prefixes = append(prefixes, netip.MustParsePrefix(s))
	}
	return prefixes
}()

func (c dnsConfig) qualifies(r cdnRow) bool {
	ip, err := netip.ParseAddr(r.IP)
	if err != nil || (c.Type == "A") != ip.Is4() || r.Latency <= 0 || r.Latency > c.MaxLatency || r.Mbps <= c.MinSpeed {
		return false
	}
	return slices.ContainsFunc(cfRanges, func(p netip.Prefix) bool { return p.Contains(ip) })
}
func (v *dnsState) rank() {
	rows := make([]cdnRow, 0, len(v.Checked)+len(v.Fresh))
	seen := map[string]bool{}
	for _, list := range [][]cdnRow{v.Checked, v.Fresh} {
		for _, r := range list {
			if !seen[r.IP] {
				rows = append(rows, r)
				seen[r.IP] = true
			}
		}
	}
	rankCDN(rows)
	v.Ranked = rows
}
func recordIPs(rs []dnsRecord) []string {
	ips := make([]string, 0, len(rs))
	for _, r := range rs {
		ips = append(ips, r.Content)
	}
	slices.Sort(ips)
	return ips
}
func (v *dnsState) desired(count int) ([]string, error) {
	var want []string
	for _, r := range v.Ranked {
		if v.Config.qualifies(r) {
			want = append(want, r.IP)
			if len(want) == count {
				return want, nil
			}
		}
	}
	return nil, fmt.Errorf("达标 IP 只有 %d 个，需要 %d 个，已保留原 DNS 记录", len(want), count)
}

func (m *dnsMonitor) execute(ctx context.Context, v *dnsState, action, ip string) error {
	c := v.Config
	if err := c.validate(); err != nil {
		return err
	}
	if c.Domain == "" || c.credential() == "" {
		return errors.New("请先在 DNS 设置中填写目标域名和 API Token")
	}
	api := m.cf
	api.token = c.credential()
	if action == "retest" {
		match := func(r cdnRow) bool { return r.IP == ip }
		if !slices.ContainsFunc(v.Checked, match) && !slices.ContainsFunc(v.Fresh, match) {
			return errors.New("请选择测速结果中的一个 IP")
		}
		rows, err := m.test(ctx, ip, 1)
		if err != nil {
			return err
		}
		if len(rows) != 1 || rows[0].IP != ip {
			return errors.New("单 IP 测速没有返回该地址")
		}
		for _, list := range [][]cdnRow{v.Checked, v.Fresh} {
			if index := slices.IndexFunc(list, match); index >= 0 {
				list[index] = rows[0]
				rankCDN(list)
			}
		}
		if v.Ranked != nil {
			v.rank()
		}
		v.Message = "已重测 " + ip
		return nil
	}
	if action == "rank" {
		if len(v.Checked)+len(v.Fresh) == 0 {
			return errors.New("请先检测当前 IP 或优选新 IP")
		}
		v.rank()
		v.Message = fmt.Sprintf("已合并排序 %d 个 IP", len(v.Ranked))
		return nil
	}
	var zone string
	var current []dnsRecord
	if action != "discover" {
		var err error
		zone, err = api.zone(ctx, c)
		if err != nil {
			return err
		}
		current, err = api.records(ctx, c, zone)
		if err != nil {
			return err
		}
		v.Current = recordIPs(current)
	}
	if action == "read" {
		v.Message = fmt.Sprintf("已读取 %d 条 %s 记录", len(current), c.Type)
		return nil
	}
	count, err := v.targetCount()
	if err != nil {
		return err
	}
	if action == "check" || action == "run" {
		var rows []cdnRow
		if len(current) > 0 {
			rows, err = m.test(ctx, strings.Join(v.Current, "\n"), len(current))
			if err != nil && !errors.Is(err, errNoCDNResponse) {
				return err
			}
		}
		v.Checked = rows
		if v.Ranked != nil {
			v.rank()
		}
		if action == "check" {
			v.Message = fmt.Sprintf("当前 DNS 共 %d 个 IP，%d 个有测速结果", len(current), len(rows))
			return nil
		}
		if len(current) == count && len(rows) == count && !slices.ContainsFunc(rows, func(r cdnRow) bool { return !c.qualifies(r) }) {
			if planDNS(c, current, v.Current).empty() {
				v.Ranked = slices.Clone(rows)
				rankCDN(v.Ranked)
				v.Message = "当前记录全部达标，已保留"
				return nil
			}
		}
	}
	if action == "discover" || action == "run" {
		family := "4"
		if c.Type == "AAAA" {
			family = "6"
		}
		input, err := cdnInput(family, "")
		if err != nil {
			return err
		}
		downloadCount, err := cdnEnvInt("DOWNLOAD_COUNT", 10, 1, 50)
		if err != nil {
			return err
		}
		fresh, err := m.test(ctx, input, max(downloadCount, count))
		if err != nil {
			return err
		}
		v.Fresh = fresh
		if action == "discover" {
			if v.Ranked != nil {
				v.rank()
			}
			v.Message = fmt.Sprintf("已优选 %d 个 IP", len(fresh))
			return nil
		}
		v.rank()
	}
	want, err := v.desired(count)
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	after, err := api.sync(ctx, c, zone, current, want)
	if err != nil {
		return err
	}
	next := recordIPs(after)
	if !slices.Equal(v.Current, next) && c.Keep > 0 {
		v.History = append([]dnsChange{{time.Now().UTC(), v.Current, next}}, v.History...)
		v.History = v.History[:min(c.Keep, len(v.History))]
	}
	v.Current = next
	v.Message = fmt.Sprintf("已核对 %s 的 %d 条 %s 记录", c.Domain, len(next), c.Type)
	return nil
}

// All writers, including a second desktop process using the same data folder,
// load their input after taking the file lock. Readers see an atomic snapshot.
func (s *workspaceAPI) dnsAction(ctx context.Context, action string, q webRequest) (dnsView, error) {
	m := s.dns
	if m == nil {
		return dnsView{}, errors.New("DNS 服务尚未初始化")
	}
	if action == "status" {
		v, err := m.load()
		return v.view(), err
	}
	switch action {
	case "save", "read", "check", "discover", "rank", "write", "run", "scheduled", "retest":
	default:
		return dnsView{}, errors.New("未知 DNS 操作")
	}
	if !s.cdnLock.TryLock() {
		return dnsView{}, errors.New("CDN 任务进行中")
	}
	defer s.cdnLock.Unlock()
	wait, cancel := context.WithTimeout(ctx, 350*time.Millisecond)
	lock, err := (&deviceStore{path: m.path}).lock(wait)
	cancel()
	if err != nil {
		return dnsView{}, fmt.Errorf("无法取得 DNS 任务锁：%w", err)
	}
	defer lock.Close()
	v, err := m.load()
	if err != nil {
		return dnsView{}, err
	}
	now := time.Now().UTC()
	if action == "save" {
		if q.DNS == nil {
			return dnsView{}, errors.New("缺少 DNS 设置")
		}
		if err = v.configure(*q.DNS, now); err != nil {
			return dnsView{}, err
		}
	} else {
		if action == "scheduled" {
			if !v.Config.Enabled || v.Next.After(now) {
				return v.view(), nil
			}
			if err = v.Config.validate(); err != nil {
				return dnsView{}, err
			}
			v.Next = v.Config.next(now)
			if err = m.save(&v); err != nil {
				return dnsView{}, err
			}
			action = "run"
		}
		v.Last = now
		err = m.execute(ctx, &v, action, q.Candidates)
		if err != nil {
			v.Message = err.Error()
		}
	}
	if saveErr := m.save(&v); saveErr != nil {
		return v.view(), saveErr
	}
	if action == "save" {
		select {
		case m.wake <- struct{}{}:
		default:
		}
	}
	return v.view(), err
}

func (s *workspaceAPI) startDNS(ctx context.Context) {
	s.dns = newDNSMonitor(s.store)
	go func() {
		for ctx.Err() == nil {
			duration := time.Minute
			v, err := s.dns.load()
			if err == nil && v.Config.Enabled {
				duration = min(duration, time.Until(v.Next))
				if duration <= 0 {
					_, _ = s.dnsAction(ctx, "scheduled", webRequest{})
					duration = 3 * time.Second
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-s.dns.wake:
			case <-time.After(duration):
			}
		}
	}()
}
