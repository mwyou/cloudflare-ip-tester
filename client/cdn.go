package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type cdnRow struct {
	IP      string  `json:"ip"`
	Latency float64 `json:"latency_ms"`
	Mbps    float64 `json:"bandwidth_mbps"`
	Colo    string  `json:"colo"`
}

var errNoCDNResponse = errors.New("没有收到响应的 CDN IP")

func rankCDN(rows []cdnRow) {
	slices.SortStableFunc(rows, func(a, b cdnRow) int {
		if c := cmp.Compare(b.Mbps, a.Mbps); c != 0 {
			return c
		}
		return cmp.Compare(a.Latency, b.Latency)
	})
}

// Published ingress prefixes from https://www.cloudflare.com/ips/ .
const cdnV4 = "173.245.48.0/20\n103.21.244.0/22\n103.22.200.0/22\n103.31.4.0/22\n141.101.64.0/18\n108.162.192.0/18\n190.93.240.0/20\n188.114.96.0/20\n197.234.240.0/22\n198.41.128.0/17\n162.158.0.0/15\n104.16.0.0/13\n104.24.0.0/14\n172.64.0.0/13\n131.0.72.0/22"

var cdnV6 = []string{"2606:4700::/32", "2400:cb00::/32", "2803:f800::/32", "2405:b500::/32", "2405:8100::/32", "2a06:98c0::/29", "2c0f:f248::/32"}

func cdnInput(family, manual string) (string, error) {
	if strings.TrimSpace(manual) != "" {
		var ips []string
		for _, s := range strings.Fields(manual) {
			ip, err := netip.ParseAddr(s)
			if err != nil || !ip.IsGlobalUnicast() || ip.Zone() != "" {
				return "", fmt.Errorf("无效的 CDN IP %q", s)
			}
			ip = ip.Unmap()
			if family == "4" && !ip.Is4() || family == "6" && !ip.Is6() {
				continue
			}
			ips = append(ips, ip.String())
		}
		if len(ips) == 0 {
			return "", errors.New("候选 IP 与选择的地址族不符")
		}
		return strings.Join(ips, "\n"), nil
	}
	if path := os.Getenv("CANDIDATE_FILE"); path != "" {
		return cdnFileInput(path, family)
	}
	var lines []string
	if family != "6" {
		lines = append(lines, cdnV4)
	}
	if family != "4" {
		count, err := cdnEnvInt("CANDIDATE_COUNT", 128, 1, 65536)
		if err != nil {
			return "", err
		}
		for i := 0; i < count; i++ {
			prefix := netip.MustParsePrefix(cdnV6[i%len(cdnV6)])
			b := prefix.Addr().As16()
			// CFST's IPv6 input is a bounded list of individual addresses.
			for j := 4; j < 16; j++ {
				b[j] = byte(rand.IntN(256))
			}
			lines = append(lines, netip.AddrFrom16(b).String())
		}
	}
	return strings.Join(lines, "\n"), nil
}

func cdnEnvInt(key string, def, lo, hi int) (int, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return def, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < lo || value > hi {
		return 0, fmt.Errorf("%s 须在 %d 到 %d 之间", key, lo, hi)
	}
	return value, nil
}

func cdnFileInput(path, family string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("读取 CDN 候选文件：%w", err)
	}
	defer f.Close()
	var lines []string
	seen := make(map[string]bool)
	scanner := bufio.NewScanner(f)
	total := 0
	for scanner.Scan() {
		line, _, _ := strings.Cut(scanner.Text(), "#")
		line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
		if line == "" {
			continue
		}
		total++
		if total > 512 {
			return "", errors.New("候选文件最多支持 512 条 IP 或网段")
		}
		prefix, err := netip.ParsePrefix(line)
		if err != nil {
			ip, err := netip.ParseAddr(line)
			if err != nil || ip.Zone() != "" {
				return "", fmt.Errorf("候选文件中无效的 IP 或网段 %q", line)
			}
			ip = ip.Unmap()
			prefix = netip.PrefixFrom(ip, ip.BitLen())
		}
		prefix = prefix.Masked()
		ip := prefix.Addr()
		if !slices.ContainsFunc(cfRanges, func(cf netip.Prefix) bool { return cf.Contains(ip) && cf.Bits() <= prefix.Bits() }) {
			return "", fmt.Errorf("%s 超出 Cloudflare CDN 网段", prefix)
		}
		if ip.Is6() && prefix.Bits() < 112 {
			return "", errors.New("IPv6 候选网段需要 /112 至 /128")
		}
		if family == "4" && ip.Is6() || family == "6" && ip.Is4() {
			continue
		}
		entry := prefix.String()
		if ip.Is6() && prefix.Bits() < 128 {
			// CFST v2.3.5 randomizes all final 16 bits for IPv6 prefixes.
			// Select the host bits here to keep its probe inside the supplied CIDR.
			b := ip.As16()
			host := rand.IntN(1 << (128 - prefix.Bits()))
			b[14] |= byte(host >> 8)
			b[15] |= byte(host)
			entry = netip.AddrFrom16(b).String()
		} else if prefix.Bits() == ip.BitLen() {
			entry = ip.String()
		}
		if !seen[entry] {
			lines = append(lines, entry)
			seen[entry] = true
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "", errors.New("候选文件没有所选地址族的 IP")
	}
	return strings.Join(lines, "\n"), nil
}
func parseCFST(r io.Reader) ([]cdnRow, error) {
	cr := csv.NewReader(r)
	header, err := cr.Read()
	if err != nil {
		return nil, err
	}
	header[0] = strings.TrimPrefix(strings.TrimSpace(header[0]), "\ufeff")
	upstream := []string{"IP 地址", "已发送", "已接收", "丢包率", "平均延迟", "下载速度(MB/s)"}
	latencyCol, speedCol, coloCol := 1, 2, 3
	scale := 1.0
	switch {
	case slices.Equal(header, []string{"IP 地址", "平均延迟(ms)", "下载速度(Mbps)", "地区码"}):
	case (len(header) == 6 || len(header) == 7) && slices.Equal(header[:6], upstream):
		latencyCol, speedCol, coloCol = 4, 5, 6
		scale = 8.388608 // CFST reports MiB/s despite its MB/s column label.
	default:
		return nil, errors.New("无法识别 CSV 表头，请使用 CFST 结果或本软件导出的排行榜")
	}
	var rows []cdnRow
	for {
		cells, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if latencyCol == 4 {
			sent, e1 := strconv.Atoi(cells[1])
			received, e2 := strconv.Atoi(cells[2])
			if e1 != nil || e2 != nil || received < 0 || received > sent {
				return nil, errors.New("CFST 收发包数无效")
			}
			if received == 0 {
				continue
			}
		}
		ip, e1 := netip.ParseAddr(cells[0])
		latency, e2 := strconv.ParseFloat(cells[latencyCol], 64)
		speed, e3 := strconv.ParseFloat(cells[speedCol], 64)
		if e1 != nil || e2 != nil || e3 != nil || !finiteNonnegative(latency) || !finiteNonnegative(speed*scale) {
			return nil, errors.New("CFST 返回了无效的 IP 或测量值")
		}
		row := cdnRow{IP: ip.Unmap().String(), Latency: latency, Mbps: speed * scale}
		if len(cells) > coloCol && cells[coloCol] != "N/A" {
			row.Colo = cells[coloCol]
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, errNoCDNResponse
	}
	rankCDN(rows)
	seen := make(map[string]bool, len(rows))
	rows = slices.DeleteFunc(rows, func(r cdnRow) bool {
		duplicate := seen[r.IP]
		seen[r.IP] = true
		return duplicate
	})
	return rows, nil
}
func finiteNonnegative(n float64) bool { return n >= 0 && !math.IsNaN(n) && !math.IsInf(n, 0) }
func importCDN(data []byte) ([]cdnRow, error) {
	text := strings.TrimSpace(strings.TrimPrefix(string(data), "\ufeff"))
	if !strings.HasPrefix(text, "{") {
		return parseCFST(strings.NewReader(text))
	}
	type serviceRow struct {
		cdnRow
		Received *int  `json:"received"`
		Measured *bool `json:"measured"`
	}
	var snapshot struct {
		Ranked    []serviceRow `json:"ranked_results"`
		Selection []serviceRow `json:"selection_results"`
		Check     []serviceRow `json:"check_results"`
	}
	if err := json.Unmarshal([]byte(text), &snapshot); err != nil {
		return nil, err
	}
	rows := snapshot.Ranked
	if len(rows) == 0 {
		rows = append(snapshot.Check, snapshot.Selection...)
	}
	seen := map[string]bool{}
	clean := make([]cdnRow, 0, len(rows))
	for _, v := range rows {
		if (v.Received != nil && *v.Received <= 0) || (v.Measured != nil && !*v.Measured) {
			continue
		}
		ip, err := netip.ParseAddr(v.IP)
		if err != nil || !finiteNonnegative(v.Latency) || !finiteNonnegative(v.Mbps) {
			return nil, errors.New("测速服务返回了无效数据")
		}
		v.IP = ip.Unmap().String()
		if !seen[v.IP] {
			clean = append(clean, v.cdnRow)
			seen[v.IP] = true
		}
	}
	if len(clean) == 0 {
		return nil, errors.New("测速服务尚无结果")
	}
	rankCDN(clean)
	return clean, nil
}
func runCFST(ctx context.Context, input string, count int) ([]cdnRow, error) {
	seconds, err := cdnEnvInt("DOWNLOAD_SECONDS", 5, 1, 300)
	if err != nil {
		return nil, err
	}
	target := os.Getenv("CFST_URL")
	if target == "" {
		target = "https://speed.cloudflare.com/__down?bytes=25000000"
	}
	u, err := url.ParseRequestURI(target)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("CFST_URL 需要完整的 HTTP 或 HTTPS 下载地址")
	}
	dir, err := os.MkdirTemp("", "warp-cdn-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	bin, err := cfstExecutable(dir)
	if err != nil {
		return nil, err
	}
	if err = os.WriteFile(filepath.Join(dir, "ip.txt"), []byte(input+"\n"), 0600); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, "-f", "ip.txt", "-o", "result.csv", "-p", "0", "-n", "64", "-t", "3", "-tp", "443", "-dn", strconv.Itoa(count), "-dt", strconv.Itoa(seconds), "-url", target)
	cmd.Dir = dir
	configureChild(cmd)
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("CFST 执行失败：%w", err)
	}
	f, err := os.Open(filepath.Join(dir, "result.csv"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, errNoCDNResponse
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseCFST(f)
}
