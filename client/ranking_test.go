package main

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"
	"time"
)

func TestDownloadAfterVerification(t *testing.T) {
	endpoints := []candidate{
		{endpoint: netip.MustParseAddrPort("192.0.2.1:443")},
		{endpoint: netip.MustParseAddrPort("192.0.2.2:443")},
		{endpoint: netip.MustParseAddrPort("[2001:db8::3]:443")},
	}
	fast, offline, slow := endpoints[0].endpoint, endpoints[1].endpoint, endpoints[2].endpoint
	var probes, downloads []netip.AddrPort
	rows := make(map[netip.AddrPort]result)
	check := func(_ context.Context, ep netip.AddrPort) (sample, error) {
		probes = append(probes, ep)
		if ep == offline || ep == slow && len(probes) <= len(endpoints) {
			return sample{}, errors.New("test connection failed")
		}
		return sample{mode: "on", elapsed: time.Second, rtt: 50 * time.Millisecond}, nil
	}
	download := func(_ context.Context, ep netip.AddrPort) (float64, error) {
		if len(probes) != 2*len(endpoints) {
			t.Fatal("download started before all connectivity rounds finished")
		}
		downloads = append(downloads, ep)
		if ep == slow {
			return 0, errors.New("short download")
		}
		return 18, nil
	}
	measure(context.Background(), endpoints, 2, time.Second, check, download, func(step progress) {
		if step.downloading && step.total != 2 {
			t.Errorf("download progress total = %d", step.total)
		}
		if step.result != nil {
			rows[step.candidate.endpoint] = *step.result
		}
	})
	if !slices.Equal(downloads, []netip.AddrPort{fast, slow}) || rows[fast].downloadMbps != 18 ||
		len(rows[offline].times) != 0 || len(rows[slow].times) != 1 || rows[slow].downloadErr == "" || rows[slow].downloadMbps != 0 {
		t.Fatal("expected one download per passing endpoint with independent connectivity and speed outcomes")
	}
}

func TestRankByDownloadAndTunnelLatency(t *testing.T) {
	entry := func(host byte, mbps float64, rtt time.Duration) result {
		ep := netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 0, 2, host}), 443)
		return result{candidate: candidate{endpoint: ep}, downloadMbps: mbps, rtts: []time.Duration{rtt}, times: []time.Duration{time.Second}, attempts: 1}
	}
	fast, balanced, missing := entry(1, 10, 100*time.Millisecond), entry(2, 9, 30*time.Millisecond), entry(3, 0, 20*time.Millisecond)
	balanced.attempts = 2
	off := result{candidate: candidate{endpoint: netip.MustParseAddrPort("192.0.2.4:443")}, attempts: 1}
	for _, tc := range []struct {
		mode sortMode
		want []result
	}{
		{sortDownload, []result{fast, balanced, missing, off}},
		{sortLatency, []result{missing, balanced, fast, off}},
		{sortCombined, []result{balanced, fast, missing, off}},
		{sortReliability, []result{fast, missing, balanced, off}},
	} {
		rows := []result{off, missing, fast, balanced}
		rank(rows, tc.mode)
		for i := range rows {
			if rows[i].endpoint != tc.want[i].endpoint {
				t.Errorf("%s rank %d = %s, want %s", sortLabels[tc.mode], i+1, rows[i].endpoint, tc.want[i].endpoint)
			}
		}
	}
}
