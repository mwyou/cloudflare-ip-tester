package main

import (
	"cmp"
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

type addressFamilies uint8

const (
	wantIPv4 addressFamilies = 1 << iota
	wantIPv6
	bothFamilies = wantIPv4 | wantIPv6
)

func addressGroup(ip netip.Addr) int {
	if ip.Is4() {
		return 0
	}
	return 1
}

func (f addressFamilies) includes(group int) bool { return f&(1<<group) != 0 }

type latencyRow struct {
	endpoint netip.AddrPort
	rtt      time.Duration
	failure  string // An empty failure includes successful replies under one millisecond.
}

type latencyRanking [2][]latencyRow

func (r latencyRow) delayText() string {
	if r.failure != "" {
		return r.failure
	}
	if r.rtt == 0 {
		return "<1 ms"
	}
	return fmt.Sprintf("%d ms", r.rtt.Milliseconds())
}

func (r latencyRanking) find(ip netip.Addr) *latencyRow {
	rows := r[addressGroup(ip)]
	for i := range rows {
		if rows[i].endpoint.Addr() == ip {
			return &rows[i]
		}
	}
	return nil
}

type libraryState struct {
	families addressFamilies
	measured addressFamilies
	ranking  latencyRanking
	hidden   [2][]netip.AddrPort // Preserve selection when a family is switched off.
}

func endpointText(eps []netip.AddrPort) string {
	lines := make([]string, len(eps))
	for i, ep := range eps {
		if ep.Port() == 0 {
			lines[i] = ep.Addr().String()
		} else {
			lines[i] = ep.String()
		}
	}
	return strings.Join(lines, "\r\n")
}

// The built-in list is finite: host bytes 1..254 in each template, including
// the forms of the consumer WG and MASQUE ingress addresses. Every entry is
// a candidate. Only the later in-tunnel HTTPS check establishes WARP access.
// ICMP ranks IPs only. Tunnel tests expand the selected ports later.
func libraryEndpoints(protocol tunnelProtocol, families addressFamilies, manual []netip.AddrPort, issued []candidate, previous latencyRanking) []netip.AddrPort {
	seen := make(map[netip.Addr]bool)
	var out []netip.AddrPort
	add := func(addr netip.Addr) {
		addr = addr.Unmap()
		if addr.IsValid() && !seen[addr] && families.includes(addressGroup(addr)) {
			seen[addr] = true
			out = append(out, netip.AddrPortFrom(addr, 0))
		}
	}
	for _, ep := range manual {
		add(ep.Addr())
	}
	for _, item := range issued {
		add(item.endpoint.Addr())
	}
	for _, group := range previous {
		for _, row := range group {
			add(row.endpoint.Addr())
		}
	}
	bases := []string{"162.159.192.0", "2606:4700:d0::a29f:c000"}
	if protocol != wireGuard {
		bases = []string{"162.159.198.0", "162.159.199.0", "2606:4700:103::", "2606:4700:104::"}
	}
	for _, base := range bases {
		ip := netip.MustParseAddr(base)
		if families.includes(addressGroup(ip)) {
			for range 254 {
				ip = ip.Next()
				add(ip)
			}
		}
	}
	return out
}

type pingFunc func(context.Context, netip.Addr) (time.Duration, error)

func measureLibrary(ctx context.Context, entries []netip.AddrPort, ping pingFunc, progress func(int, int)) (latencyRanking, error) {
	const workers = 24
	jobs := make(chan netip.AddrPort)
	replies := make(chan latencyRow, workers)
	var wg sync.WaitGroup
	for range min(workers, len(entries)) {
		wg.Go(func() {
			for ep := range jobs {
				if ctx.Err() != nil {
					return
				}
				rtt, err := ping(ctx, ep.Addr())
				row := latencyRow{endpoint: ep, rtt: rtt}
				if err != nil {
					row.failure = err.Error()
				}
				replies <- row
			}
		})
	}
	go func() {
		defer close(jobs)
		for _, ep := range entries {
			select {
			case <-ctx.Done():
				return
			case jobs <- ep:
			}
		}
	}()
	go func() { wg.Wait(); close(replies) }()
	var ranking latencyRanking
	progress(0, len(entries))
	done, lastReport := 0, time.Now()
	for row := range replies {
		group := addressGroup(row.endpoint.Addr())
		ranking[group] = append(ranking[group], row)
		done++
		if done == len(entries) || time.Since(lastReport) >= 140*time.Millisecond {
			progress(done, len(entries))
			lastReport = time.Now()
		}
	}
	if err := ctx.Err(); err != nil {
		return latencyRanking{}, err
	}
	for _, rows := range ranking {
		slices.SortFunc(rows, func(a, b latencyRow) int {
			if (a.failure == "") != (b.failure == "") {
				if a.failure == "" {
					return -1
				}
				return 1
			}
			if delta := cmp.Compare(a.rtt, b.rtt); delta != 0 {
				return delta
			}
			return a.endpoint.Compare(b.endpoint)
		})
	}
	return ranking, nil
}

// Take the next N responding IPs independently in each selected family.
func (r latencyRanking) next(families addressFamilies, n int, existing []netip.AddrPort) []netip.AddrPort {
	seen := make(map[netip.Addr]bool, len(existing))
	for _, ep := range existing {
		seen[ep.Addr()] = true
	}
	var add []netip.AddrPort
	for group, rows := range r {
		if !families.includes(group) {
			continue
		}
		taken := 0
		for _, row := range rows {
			if row.failure != "" || taken >= n {
				break
			}
			if !seen[row.endpoint.Addr()] {
				add = append(add, row.endpoint)
				taken++
			}
		}
	}
	return add
}

// When a manually entered IP makes the top ten, keep its port overrides.
func (r latencyRanking) top(families addressFamilies, n int, current []netip.AddrPort) []netip.AddrPort {
	byIP := make(map[netip.Addr][]netip.AddrPort)
	for _, ep := range current {
		byIP[ep.Addr()] = append(byIP[ep.Addr()], ep)
	}
	var entries []netip.AddrPort
	for _, ep := range r.next(families, n, nil) {
		if overrides := byIP[ep.Addr()]; ep.Port() == 0 && len(overrides) > 0 {
			entries = append(entries, overrides...)
		} else {
			entries = append(entries, ep)
		}
	}
	return entries
}

func (s *libraryState) switchFamilies(next addressFamilies, current []netip.AddrPort) []netip.AddrPort {
	var visible []netip.AddrPort
	seen := make(map[netip.AddrPort]bool, len(current))
	for group := range s.hidden {
		if s.families.includes(group) {
			s.hidden[group] = nil
		}
		for _, ep := range s.hidden[group] {
			seen[ep] = true
		}
	}
	for _, ep := range current {
		group := addressGroup(ep.Addr())
		if !seen[ep] {
			s.hidden[group] = append(s.hidden[group], ep)
			seen[ep] = true
		}
	}
	for group, groupEntries := range s.hidden {
		if next.includes(group) {
			visible = append(visible, groupEntries...)
			s.hidden[group] = nil
		}
	}
	s.families = next
	return visible
}

// Validate exactly the displayed shortlist. Device-provided entries participate
// in the library ranking and retain their source label when selected.
func shortlist(p *profile, entries []netip.AddrPort, families addressFamilies) []candidate {
	original := make(map[netip.AddrPort]bool)
	for _, ep := range p.issuedEndpoints {
		original[ep] = true
	}
	if ip, err := netip.ParseAddr(p.endpointHost); err == nil {
		original[netip.AddrPortFrom(ip.Unmap(), p.endpointPort)] = true
	}
	var out []candidate
	for _, ep := range entries {
		if families.includes(addressGroup(ep.Addr())) {
			out = append(out, candidate{ep, original[ep]})
		}
	}
	return out
}
