package main

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestLibraryRankingAndFamilies(t *testing.T) {
	custom := netip.MustParseAddrPort("162.159.192.1:4500")
	issued := []candidate{{netip.MustParseAddrPort("162.159.192.1:2408"), true}, {netip.MustParseAddrPort("[2001:db8::1]:2408"), true}}
	entries := libraryEndpoints(wireGuard, bothFamilies, []netip.AddrPort{custom}, issued, latencyRanking{})
	if entries[0] != netip.AddrPortFrom(custom.Addr(), 0) || len(entries) != 509 {
		t.Fatal("ICMP library retained a port, duplicated an IP or omitted the signed entry")
	}
	for _, f := range []addressFamilies{wantIPv4, wantIPv6} {
		g := libraryEndpoints(masqueH2, f, nil, nil, latencyRanking{})
		if len(g) != 508 {
			t.Fatal("wrong MASQUE pool size")
		}
		for _, ep := range g {
			if !f.includes(addressGroup(ep.Addr())) || ep.Port() != 0 {
				t.Fatal("wrong family or port")
			}
		}
	}
	var probes atomic.Int32
	r, err := measureLibrary(context.Background(), entries, func(_ context.Context, ip netip.Addr) (time.Duration, error) {
		probes.Add(1)
		b := ip.As16()
		if b[15] == 1 {
			return 0, errors.New("timeout")
		}
		return time.Duration(255-int(b[15])) * time.Millisecond, nil
	}, func(int, int) {})
	if err != nil || int(probes.Load()) != len(entries) {
		t.Fatal("each unique IP must be measured exactly once")
	}
	ten := r.next(bothFamilies, 10, nil)
	if len(ten) != 20 || ten[0].Addr().String() != "162.159.192.254" || ten[10].Addr().String() != "2606:4700:d0::a29f:c0fe" {
		t.Fatal("incorrect top ten per family")
	}
	for _, rows := range r {
		if rows[len(rows)-1].failure == "" {
			t.Fatal("failed IP must be last")
		}
	}
	three := r.next(bothFamilies, 3, ten)
	if len(three) != 6 || three[0].Addr().String() != "162.159.192.244" || three[3].Addr().String() != "2606:4700:d0::a29f:c0f4" {
		t.Fatal("append must continue both rankings")
	}
	s := libraryState{families: bothFamilies}
	v6 := s.switchFamilies(wantIPv6, ten)
	none := s.switchFamilies(0, v6)
	if len(v6) != 10 || len(none) != 0 || !slices.Equal(s.switchFamilies(bothFamilies, none), ten) {
		t.Fatal("family toggles lost the shortlist")
	}
	expanded, err := expandCandidatePorts(ten, wantIPv4, []uint16{2408})
	if err != nil {
		t.Fatal(err)
	}
	if cs := shortlist(&profile{issuedEndpoints: []netip.AddrPort{custom}}, expanded, wantIPv4); len(cs) != 10 || cs[0].original {
		t.Fatal("unselected original slipped into validation")
	}
	ctx, cancel := context.WithCancel(context.Background())
	_, err = measureLibrary(ctx, entries, func(context.Context, netip.Addr) (time.Duration, error) { cancel(); return 0, nil }, func(int, int) {})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("canceled rank was committed")
	}
}

func TestWindowsEcho(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "::1"} {
		d, err := pingIP(context.Background(), netip.MustParseAddr(ip))
		if err != nil || d < 0 {
			t.Fatalf("native echo to %s: %v, %v", ip, d, err)
		}
	}
}

func TestOriginalCandidatesKeepPortFallbacks(t *testing.T) {
	v4 := netip.MustParseAddr("192.0.2.9")
	v6 := netip.MustParseAddr("2001:db8::9")
	var issued []netip.AddrPort
	for _, ip := range []netip.Addr{v4, v6} {
		for _, port := range []uint16{2408, 500, 1701, 4500} {
			issued = append(issued, netip.AddrPortFrom(ip, port))
		}
	}
	p := &profile{endpointHost: "test.invalid", endpointPort: 2408, issuedEndpoints: issued}
	ports := []uint16{2408, 500, 1701, 4500}
	rows, err := originalCandidates(context.Background(), p, bothFamilies, ports)
	if err != nil || len(rows) != 8 || rows[0].endpoint != issued[0] || rows[1].endpoint != issued[4] {
		t.Fatalf("original check must prioritize both default endpoints and retain the alternate ports: %v %v", rows, err)
	}
	rows, err = originalCandidates(context.Background(), p, wantIPv6, ports)
	if err != nil || len(rows) != 4 {
		t.Fatal("wrong number of IPv6 endpoints")
	}
	for i, row := range rows {
		if row.endpoint != issued[i+4] || !row.original {
			t.Fatal("lost original endpoint or selected a disabled family")
		}
	}
	p.issuedEndpoints = issued[:4]
	if _, err := originalCandidates(context.Background(), p, wantIPv6, ports); err == nil {
		t.Fatal("a profile without IPv6 ingress needs an actionable result")
	}
}

func TestH3CandidatePorts(t *testing.T) {
	ports := []uint16{443, 4443, 8443, 8095}
	const input = "192.0.2.1\n2001:db8::1\n[2001:db8::1]:4443\n::ffff:192.0.2.1\n192.0.2.1:443"
	raw, err := parseCandidates(input)
	if err != nil || len(raw) != 4 {
		t.Fatalf("mixed candidates: %v, %v", raw, err)
	}
	roundTrip, err := parseCandidates(endpointText(raw))
	if err != nil || !slices.Equal(raw, roundTrip) {
		t.Fatal("editing a bare IPv6 address added a port")
	}
	expanded, err := expandCandidatePorts(raw, bothFamilies, ports)
	if err != nil || len(expanded) != 8 {
		t.Fatalf("two IPs × four ports: %v, %v", expanded, err)
	}
	for i, ep := range expanded {
		if ep.Port() != ports[i%4] || ep.Addr() != raw[i/4].Addr() {
			t.Fatalf("unexpected endpoint %d: %v", i, ep)
		}
	}
	if _, err := expandCandidatePorts(raw, bothFamilies, nil); !errors.Is(err, errSelectPorts) {
		t.Fatal("a visible bare address needs a port selection")
	}
	explicit, err := expandCandidatePorts([]netip.AddrPort{raw[0], raw[2]}, wantIPv6, nil)
	if err != nil || !slices.Equal(explicit, []netip.AddrPort{raw[2]}) {
		t.Fatal("explicit IPv6 override was expanded or blocked by a hidden IPv4 address")
	}
	for _, bad := range []string{"192.0.2.1:0", "[2001:db8::1]:0", "0.0.0.0", "ff02::1", "fe80::1%eth0", "host:443"} {
		if _, err := parseCandidates(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	p := &profile{protocol: masqueH3, endpointHost: "192.0.2.1", endpointPort: 443,
		issuedEndpoints: []netip.AddrPort{raw[3], raw[2], expanded[1]}}
	original, err := originalCandidates(context.Background(), p, bothFamilies, ports)
	if err != nil || len(original) != 8 {
		t.Fatal("original IPs did not follow the port selection")
	}
	for _, row := range original {
		if !slices.Contains(expanded, row.endpoint) || row.original != slices.Contains(p.issuedEndpoints, row.endpoint) {
			t.Fatalf("unexpected original endpoint or source label: %v", row)
		}
	}
	if _, err := originalCandidates(context.Background(), p, wantIPv4, nil); !errors.Is(err, errSelectPorts) {
		t.Fatal("empty original selection should not silently use a fallback port")
	}
	g := libraryEndpoints(masqueH3, bothFamilies, raw, original, latencyRanking{})
	if len(g) != 1018 || g[0] != raw[0] || g[1] != raw[1] {
		t.Fatal("H3 ICMP library did not deduplicate just by IP")
	}
	ranking := latencyRanking{{{endpoint: raw[0]}}, {{endpoint: raw[1]}}}
	if top := ranking.top(bothFamilies, 10, []netip.AddrPort{raw[2]}); !slices.Equal(top, []netip.AddrPort{raw[0], raw[2]}) {
		t.Fatal("selecting the top IPs discarded an explicit override")
	}
}

// Optional end-to-end timing pass over the actual consumer pool on this host.
func TestLiveIPLibrary(t *testing.T) {
	if os.Getenv("TEST_WARP_IP_LIBRARY") != "1" {
		t.Skip("live network check")
	}
	entries := libraryEndpoints(wireGuard, bothFamilies, nil, nil, latencyRanking{})
	r, err := measureLibrary(context.Background(), entries, pingIP, func(int, int) {})
	if err != nil {
		t.Fatal(err)
	}
	for group, rows := range r {
		if len(rows) != 254 {
			t.Fatalf("group %d tested %d", group, len(rows))
		}
		success := 0
		for _, row := range rows {
			if row.failure == "" {
				success++
			}
		}
		t.Logf("IPv%d measured %d, replies %d, auto-selected %d", []int{4, 6}[group], len(rows), success, min(success, 10))
	}
}
