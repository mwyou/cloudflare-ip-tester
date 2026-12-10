package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed web/* third_party/cfst/NOTICE.txt third_party/cfst/LICENSE third_party/cfst/source.zip
var workspaceAssets embed.FS

type openedConfig struct {
	name    string
	profile *profile
}

type workspaceAPI struct {
	opened    atomic.Pointer[openedConfig]
	openError string
	store     *deviceStore
	secret    string
	warpLock  sync.Mutex
	cdnLock   sync.Mutex
	dns       *dnsMonitor
	verified  map[webDeviceKey]verifiedEntries
	activity  atomic.Pointer[string]
}
type webDeviceKey struct {
	protocol tunnelProtocol
	slot     int
	importID deviceRevision
}
type verifiedEntries struct {
	revision  deviceRevision
	endpoints map[netip.AddrPort]bool
}
type webRequest struct {
	Protocol   tunnelProtocol    `json:"protocol"`
	Slot       int               `json:"slot"`
	Revision   string            `json:"revision"`
	Accepted   bool              `json:"accepted"`
	Family     string            `json:"family"`
	Candidates string            `json:"candidates"`
	Ports      string            `json:"ports"`
	Count      int               `json:"count"`
	Speed      bool              `json:"speed"`
	Name       *nameTemplate     `json:"name"`
	Config     string            `json:"config"`
	Launch     bool              `json:"launch"`
	Rounds     int               `json:"rounds"`
	Timeout    int               `json:"timeout"`
	Appearance *appearanceConfig `json:"appearance"`
	DNS        *dnsConfig        `json:"dns"`
}
type webDevice struct {
	ID         int    `json:"id"`
	Ready      bool   `json:"ready"`
	Revision   string `json:"revision"`
	Registered bool   `json:"registered"`
}
type webResult struct {
	Endpoint string  `json:"endpoint"`
	OK       bool    `json:"ok"`
	Latency  float64 `json:"latency"`
	Mbps     float64 `json:"mbps"`
	Status   string  `json:"status"`
	Passes   int     `json:"passes"`
	Attempts int     `json:"attempts"`
}
type libraryEntry struct {
	IP    string `json:"ip"`
	Delay string `json:"delay"`
	OK    bool   `json:"ok"`
}
type libraryResponse struct {
	Groups   [2][]libraryEntry `json:"groups"`
	Selected string            `json:"selected"`
}

func (s *workspaceAPI) handler() http.Handler {
	mux := http.NewServeMux()
	assets, _ := fs.Sub(workspaceAssets, "web")
	mux.Handle("GET /", http.FileServer(http.FS(assets)))
	thirdParty, _ := fs.Sub(workspaceAssets, "third_party/cfst")
	mux.Handle("GET /licenses/", http.StripPrefix("/licenses/", http.FileServer(http.FS(thirdParty))))
	mux.HandleFunc("POST /api/{action}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.secret)) != 1 {
			http.Error(w, "请输入访问口令", 401)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, e := url.Parse(origin)
			if e != nil || !strings.EqualFold(u.Host, r.Host) {
				http.Error(w, "请求来源不匹配", 403)
				return
			}
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
		act := r.PathValue("action")
		var value any
		var err error
		if act == "cdn-import" {
			var data []byte
			data, err = io.ReadAll(r.Body)
			if err == nil {
				value, err = importCDN(data)
			}
		} else {
			var q webRequest
			if err = json.NewDecoder(r.Body).Decode(&q); err == nil {
				value, err = s.dispatch(r.Context(), act, q)
			}
		}
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		json.NewEncoder(w).Encode(value)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'")
		mux.ServeHTTP(w, r)
	})
}
func (s *workspaceAPI) dispatch(ctx context.Context, action string, q webRequest) (any, error) {
	if step, ok := strings.CutPrefix(action, "dns-"); ok && step != "scheduled" {
		if step == "status" && s.dns != nil {
			rev := "new"
			if f, err := os.Stat(s.dns.path); err == nil {
				rev = fmt.Sprintf("%x-%x", f.ModTime().UnixNano(), f.Size())
			} else if !os.IsNotExist(err) {
				return nil, err
			}
			if rev == q.Revision {
				return map[string]bool{"unchanged": true}, nil
			}
			v, err := s.dnsAction(ctx, step, q)
			v.Revision = rev
			return v, err
		}
		return s.dnsAction(ctx, step, q)
	}
	if action == "info" {
		name := ""
		if f := s.opened.Load(); f != nil {
			name = f.name
		}
		return map[string]any{"launchName": name, "openError": s.openError, "remote": os.Getenv("CDN_SERVICE_URL") != "", "name": readNameTemplate(s.store), "appearance": s.store.readAppearance()}, nil
	}
	if action == "appearance" {
		if q.Appearance != nil {
			q.Appearance.DesktopMonospace = s.store.readAppearance().DesktopMonospace
		}
		return nil, s.store.saveAppearance(q.Appearance)
	}
	if action == "progress" {
		return s.activity.Load(), nil
	}
	if action == "cdn-service" {
		base := strings.TrimRight(os.Getenv("CDN_SERVICE_URL"), "/")
		if base == "" {
			return nil, errors.New("请在服务端设置 CDN_SERVICE_URL")
		}
		req, err := http.NewRequestWithContext(ctx, "GET", base+"/api/status", nil)
		if err != nil {
			return nil, err
		}
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("测速服务返回 HTTP %d", resp.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
		if err != nil {
			return nil, err
		}
		if len(data) > 8<<20 {
			return nil, errors.New("测速服务结果超过 8 MiB")
		}
		return importCDN(data)
	}
	if action == "cdn" {
		if q.Count < 1 || q.Count > 50 {
			return nil, errors.New("下载测速数量应在 1 至 50 之间")
		}
		if q.Family != "4" && q.Family != "6" && q.Family != "both" {
			return nil, errors.New("请选择地址族")
		}
		if !s.cdnLock.TryLock() {
			return nil, errors.New("CDN 测速正在运行")
		}
		defer s.cdnLock.Unlock()
		ips, err := cdnInput(q.Family, q.Candidates)
		if err != nil {
			return nil, err
		}
		return runCFST(ctx, ips, q.Count)
	}
	if q.Protocol < wireGuard || q.Protocol > masqueH2 {
		return nil, errors.New("未知 WARP 协议")
	}
	if !s.warpLock.TryLock() {
		return nil, errors.New("WARP 操作进行中")
	}
	defer s.warpLock.Unlock()
	defer s.activity.Store(nil)
	ids, err := s.store.slots(q.Protocol)
	if err != nil {
		return nil, err
	}
	if action == "devices" {
		items := []webDevice{}
		for _, id := range ids {
			state, rev, err := s.store.forSlot(q.Protocol, id).loadRecord()
			if err != nil {
				return nil, err
			}
			items = append(items, webDevice{id, state != nil && state.Config != nil && !state.NeedsEnable && !state.NeedsEnroll, hex.EncodeToString(rev[:]), state.hasRegistration()})
		}
		return map[string]any{"items": items, "selected": s.store.selectedSlot(q.Protocol, ids)}, nil
	}
	if action == "add" {
		id, err := s.store.newSlot(q.Protocol)
		if err == nil {
			err = s.store.saveSlot(q.Protocol, id)
		}
		return id, err
	}
	family := bothFamilies
	switch q.Family {
	case "4":
		family = wantIPv4
	case "6":
		family = wantIPv6
	}
	switch action {
	case "select", "delete", "register", "library", "original", "preview", "verify", "retest", "export", "check-config", "forget-config":
	default:
		return nil, errors.New("未知操作")
	}
	var p *profile
	var rev deviceRevision
	deviceKey := webDeviceKey{protocol: q.Protocol, slot: q.Slot}
	if q.Config != "" || q.Launch {
		if q.Protocol != wireGuard || q.Slot != 0 || q.Launch && q.Config != "" {
			return nil, errors.New("请选择 WireGuard 配置来源")
		}
		if action == "select" || action == "register" || action == "delete" {
			return nil, errors.New("此操作需要选择本机设备")
		}
		if q.Launch {
			f := s.opened.Load()
			if f == nil {
				return nil, errors.New("没有随程序打开的配置")
			}
			p = f.profile
			rev = sha256.Sum256(p.privateKey[:])
		} else {
			if len(q.Config) > 1<<20 {
				return nil, errors.New("WireGuard 配置超过 1 MiB")
			}
			p, err = parseProfile(strings.NewReader(strings.TrimPrefix(q.Config, "\ufeff")))
			if err != nil {
				return nil, err
			}
			rev = sha256.Sum256([]byte(q.Config))
		}
		deviceKey.importID = rev
		if action == "forget-config" {
			delete(s.verified, deviceKey)
			if q.Launch {
				s.opened.Store(nil)
			}
			return nil, nil
		}
		if action == "check-config" {
			return p.endpointPort, nil
		}
	} else {
		if action == "check-config" || action == "forget-config" {
			return nil, errors.New("请选择 WireGuard .conf 配置")
		}
		if !slices.Contains(ids, q.Slot) {
			if action == "library" && q.Slot == 0 {
				return s.scanLibrary(ctx, q, family, nil)
			}
			return nil, errDeviceChanged
		}
		st := s.store.forSlot(q.Protocol, q.Slot)
		state, current, err := st.loadRecord()
		if err != nil {
			return nil, err
		}
		rev = current
		if hex.EncodeToString(rev[:]) != q.Revision {
			return nil, errDeviceChanged
		}
		switch action {
		case "select":
			return nil, s.store.saveSlot(q.Protocol, q.Slot)
		case "register":
			if !q.Accepted {
				return nil, errors.New("注册设备需要接受 Cloudflare 应用服务条款")
			}
			_, err := st.ensure(ctx, time.Now(), &rev)
			return nil, err
		case "delete":
			if err := st.removeDevice(ctx, rev); err != nil {
				return nil, err
			}
			for k := range s.verified {
				if k.slot == q.Slot && deviceGroup(k.protocol) == deviceGroup(q.Protocol) {
					delete(s.verified, k)
				}
			}
			return nil, nil
		}
		if state != nil && state.Config != nil && !state.NeedsEnable && !state.NeedsEnroll {
			p, err = state.profile(q.Protocol)
			if err != nil {
				return nil, err
			}
		}
	}
	if action == "library" {
		return s.scanLibrary(ctx, q, family, p)
	}
	if p == nil {
		return nil, errors.New("请先注册设备")
	}
	ports, err := mergeCustomPorts(nil, q.Ports)
	if err != nil {
		return nil, err
	}
	if len(ports) == 0 {
		preset := portPresets[q.Protocol]
		ports = preset.ports[:preset.checked]
	}
	if action == "preview" && len(p.issuedEndpoints) == 0 && family == bothFamilies && p.protocol != masqueH3 {
		if _, e := netip.ParseAddr(p.endpointHost); e != nil {
			entries := make([]nodeEndpoint, 0, len(ports))
			for _, port := range ports {
				entries = append(entries, nodeEndpoint{p.endpointHost, port})
			}
			return s.renderNodes(p, q.Name, entries)
		}
	}
	if action == "original" || action == "preview" {
		entries, err := originalCandidates(ctx, p, family, ports)
		if err != nil {
			return nil, err
		}
		if action == "preview" {
			nodes := make([]nodeEndpoint, 0, len(entries))
			for _, c := range entries {
				nodes = append(nodes, nodeEndpoint{c.endpoint.Addr().String(), c.endpoint.Port()})
			}
			return s.renderNodes(p, q.Name, nodes)
		}
		lines := []string{}
		for _, c := range entries {
			lines = append(lines, c.endpoint.String())
		}
		return strings.Join(lines, "\n"), nil
	}
	inputs, err := parseCandidates(q.Candidates)
	if err != nil {
		return nil, err
	}
	expanded, err := expandCandidatePorts(inputs, family, ports)
	if err != nil {
		return nil, err
	}
	checked := s.verified[deviceKey]
	if action == "export" {
		if checked.endpoints == nil || checked.revision != rev {
			return nil, errors.New("请先用这台设备验证入口")
		}
		entries := []nodeEndpoint{}
		for _, ep := range expanded {
			if !checked.endpoints[ep] {
				return nil, errors.New("请仅选择已通过验证的入口")
			}
			entries = append(entries, nodeEndpoint{ep.Addr().String(), ep.Port()})
		}
		if len(entries) == 0 {
			return nil, errors.New("请选择要导出的入口")
		}
		return s.renderNodes(p, q.Name, entries)
	}
	if action != "verify" && action != "retest" {
		return nil, errors.New("未知操作")
	}
	if action == "retest" && (len(expanded) != 1 || len(inputs) != 1 || inputs[0].Port() == 0) {
		return nil, errors.New("请选择一个带端口的入口重测")
	}
	var candidates []candidate
	if len(inputs) == 0 {
		candidates, err = originalCandidates(ctx, p, family, ports)
	} else {
		candidates = shortlist(p, expanded, family)
	}
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, errors.New("当前地址族没有候选入口")
	}
	target, err := cloudflareTarget(p)
	if err != nil {
		return nil, err
	}
	var download downloadFunc
	if q.Speed {
		download = func(c context.Context, ep netip.AddrPort) (float64, error) { return measureDownload(c, p, ep) }
	}
	rows := map[netip.AddrPort]result{}
	if q.Rounds == 0 {
		q.Rounds = 1
	}
	if q.Timeout == 0 {
		q.Timeout = 6
	}
	if q.Rounds != 1 && q.Rounds != 3 && q.Rounds != 5 || q.Timeout < 1 || q.Timeout > 60 {
		return nil, errors.New("请选择 1、3 或 5 轮，单次超时应为 1 到 60 秒")
	}
	measure(ctx, candidates, q.Rounds, time.Duration(q.Timeout)*time.Second, func(c context.Context, ep netip.AddrPort) (sample, error) { return probe(c, p, ep, target) }, download, func(step progress) {
		phase := "验证隧道"
		if step.downloading {
			phase = "测下载速度"
		}
		message := fmt.Sprintf("%s · %d / %d · %s", phase, step.done, step.total, step.candidate.endpoint)
		s.activity.Store(&message)
		if step.result != nil {
			rows[step.result.endpoint] = *step.result
		}
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	ordered := make([]result, 0, len(rows))
	for _, c := range candidates {
		if v, ok := rows[c.endpoint]; ok {
			ordered = append(ordered, v)
		}
	}
	rank(ordered, sortCombined)
	out := []webResult{}
	if s.verified == nil {
		s.verified = make(map[webDeviceKey]verifiedEntries)
	}
	if checked.endpoints == nil || checked.revision != rev {
		checked = verifiedEntries{rev, make(map[netip.AddrPort]bool)}
		s.verified[deviceKey] = checked
	}
	for _, r := range ordered {
		ok := len(r.times) > 0
		status := r.lastErr
		if ok {
			checked.endpoints[r.endpoint] = true
			status = "warp=" + r.mode + " " + r.colo
			if r.downloadErr != "" {
				status += " · 下载测速失败"
			}
		} else {
			delete(checked.endpoints, r.endpoint)
		}
		out = append(out, webResult{r.endpoint.String(), ok, float64(r.medianRTT()) / float64(time.Millisecond), r.downloadMbps, status, len(r.times), r.attempts})
	}
	return out, nil
}

func (s *workspaceAPI) renderNodes(p *profile, requested *nameTemplate, entries []nodeEndpoint) (string, error) {
	n := readNameTemplate(s.store)
	if requested != nil && *requested != n {
		n = *requested
		if err := saveNameTemplate(s.store, n); err != nil {
			return "", err
		}
	}
	data, _ := nodesYAML(p, entries, n)
	return string(data), nil
}

func (s *workspaceAPI) scanLibrary(ctx context.Context, q webRequest, families addressFamilies, p *profile) (any, error) {
	current, err := parseCandidates(q.Candidates)
	if err != nil {
		return nil, err
	}
	var issued []candidate
	if p != nil {
		lookup, cancel := context.WithTimeout(ctx, 3*time.Second)
		issued, _ = resolveCandidates(lookup, p, nil)
		cancel()
	}
	entries := libraryEndpoints(q.Protocol, families, current, issued, latencyRanking{})
	ranking, err := measureLibrary(ctx, entries, pingIP, func(done, total int) {
		message := fmt.Sprintf("全库 ICMP 延迟 · %d / %d", done, total)
		s.activity.Store(&message)
	})
	if err != nil {
		return nil, err
	}
	groups := [2][]libraryEntry{{}, {}}
	for group, rows := range ranking {
		for _, row := range rows {
			groups[group] = append(groups[group], libraryEntry{row.endpoint.Addr().String(), row.delayText(), row.failure == ""})
		}
	}
	return libraryResponse{groups, endpointText(ranking.top(families, 10, current))}, nil
}
func (s *workspaceAPI) listen(address, token string) (net.Listener, *http.Server, string, error) {
	if token == "" {
		token = rand.Text()
	}
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return nil, nil, "", err
	}
	s.secret = token
	server := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 90 * time.Second}
	return ln, server, token, nil
}
func workspaceStore(dir string) *deviceStore {
	return &deviceStore{path: filepath.Join(dir, "device.bin"), api: registrationAPI{url: registrationURL, osVersion: runtime.GOOS, client: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}}
}
