package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"unicode"
)

type candidate struct {
	endpoint netip.AddrPort
	original bool
}

var portPresets = [...]struct {
	transport string
	ports     []uint16
	checked   int
}{
	wireGuard: {"UDP", []uint16{2408, 500, 1701, 4500}, 4},
	masqueH3:  {"UDP", []uint16{443, 4443, 8443, 8095, 500, 1701, 4500}, 4},
	masqueH2:  {"TCP", []uint16{443}, 1},
}

var errSelectPorts = errors.New("请至少选择一个端口，或在候选 IP 后填写端口")

func mergeCustomPorts(checked []uint16, input string) ([]uint16, error) {
	fields := strings.FieldsFunc(input, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(",，、;；", r)
	})
	seen := make(map[uint16]bool, len(checked))
	for _, port := range checked {
		seen[port] = true
	}
	for _, field := range fields {
		n, err := strconv.ParseUint(field, 10, 16)
		if err != nil || n == 0 {
			return nil, fmt.Errorf("端口 %q 无效。请输入 1 到 65535 的整数，多个端口用逗号或空格分隔", field)
		}
		port := uint16(n)
		if !seen[port] {
			seen[port] = true
			checked = append(checked, port)
		}
	}
	return checked, nil
}

// Port zero in the editor represents a bare IP that follows the protocol's port selection.
// An explicitly typed port of zero is invalid on every protocol.
func parseCandidateLine(line string, number int) (netip.AddrPort, error) {
	ep, err := netip.ParseAddrPort(line)
	if err != nil {
		ip, err := netip.ParseAddr(line)
		if err != nil {
			return netip.AddrPort{}, fmt.Errorf("候选入口第 %d 行请填写 IP、IP:端口或 [IPv6]:端口", number)
		}
		ep = netip.AddrPortFrom(ip, 0)
	} else if ep.Port() == 0 {
		return netip.AddrPort{}, fmt.Errorf("候选入口第 %d 行的端口应为 1 到 65535", number)
	}
	ip := ep.Addr().Unmap()
	if ip.IsUnspecified() || ip.IsMulticast() || ep.Addr().Zone() != "" {
		return netip.AddrPort{}, fmt.Errorf("候选入口第 %d 行需要单播 IP 地址", number)
	}
	return netip.AddrPortFrom(ip, ep.Port()), nil
}

func parseCandidates(input string) ([]netip.AddrPort, error) {
	var values []netip.AddrPort
	seen := make(map[netip.AddrPort]bool)
	for i, line := range strings.Split(input, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		ep, err := parseCandidateLine(line, i+1)
		if err != nil {
			return nil, err
		}
		if !seen[ep] {
			seen[ep] = true
			values = append(values, ep)
		}
	}
	return values, nil
}

func expandCandidatePorts(inputs []netip.AddrPort, families addressFamilies, ports []uint16) ([]netip.AddrPort, error) {
	var endpoints []netip.AddrPort
	seen := make(map[netip.AddrPort]bool)
	add := func(ep netip.AddrPort) {
		if !seen[ep] {
			seen[ep] = true
			endpoints = append(endpoints, ep)
		}
	}
	for _, input := range inputs {
		if !families.includes(addressGroup(input.Addr())) {
			continue
		}
		if input.Port() != 0 {
			add(input)
			continue
		}
		if len(ports) == 0 {
			return nil, errSelectPorts
		}
		for _, port := range ports {
			add(netip.AddrPortFrom(input.Addr(), port))
		}
	}
	return endpoints, nil
}

func resolveCandidates(ctx context.Context, p *profile, manual []netip.AddrPort) ([]candidate, error) {
	var lookupErr error
	var candidates []candidate
	seen := make(map[netip.AddrPort]bool)
	add := func(ep netip.AddrPort, original bool) {
		if !seen[ep] {
			seen[ep] = true
			candidates = append(candidates, candidate{ep, original})
		}
	}
	// Registration supplies the real outer addresses. Reuse these even when
	// a system proxy resolves engage.cloudflareclient.com to a synthetic IP.
	for _, ep := range p.issuedEndpoints {
		add(ep, true)
	}
	if ip, err := netip.ParseAddr(p.endpointHost); err == nil {
		add(netip.AddrPortFrom(ip.Unmap(), p.endpointPort), true)
	} else if len(candidates) == 0 {
		var addresses []netip.Addr
		addresses, lookupErr = net.DefaultResolver.LookupNetIP(ctx, "ip", p.endpointHost)
		benchmarkRange := netip.MustParsePrefix("198.18.0.0/15")
		for _, ip := range addresses {
			ip = ip.Unmap()
			if !ip.IsUnspecified() && !ip.IsMulticast() && !benchmarkRange.Contains(ip) {
				add(netip.AddrPortFrom(ip, p.endpointPort), true)
			}
		}
		if len(addresses) > 0 && len(candidates) == 0 && lookupErr == nil {
			lookupErr = fmt.Errorf("%s 只解析到虚拟或不可用地址", p.endpointHost)
		}
	}
	if len(candidates) == 0 && lookupErr == nil {
		lookupErr = fmt.Errorf("%s 没有可用的 A 或 AAAA 记录", p.endpointHost)
	}
	for _, ep := range manual {
		add(ep, false)
	}
	return candidates, lookupErr
}

// Prioritize the configured port across both families when it was selected.
func originalCandidates(ctx context.Context, p *profile, families addressFamilies, ports []uint16) ([]candidate, error) {
	if len(ports) == 0 {
		return nil, errSelectPorts
	}
	issued, err := resolveCandidates(ctx, p, nil)
	if err != nil {
		return nil, err
	}
	var inputs []netip.AddrPort
	advertised := make(map[netip.AddrPort]bool, len(issued))
	for _, c := range issued {
		advertised[c.endpoint] = true
		inputs = append(inputs, netip.AddrPortFrom(c.endpoint.Addr(), 0))
	}
	entries, err := expandCandidatePorts(inputs, families, ports)
	if err != nil {
		return nil, err
	}
	var primary, fallback []candidate
	for _, ep := range entries {
		item := candidate{ep, advertised[ep]}
		if ep.Port() == p.endpointPort {
			primary = append(primary, item)
		} else {
			fallback = append(fallback, item)
		}
	}
	if len(primary)+len(fallback) == 0 {
		return nil, fmt.Errorf("配置中没有所选地址族的原始入口")
	}
	return append(primary, fallback...), nil
}
