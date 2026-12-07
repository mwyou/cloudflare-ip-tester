package main

import (
	"cmp"
	"context"
	"net/netip"
	"slices"
	"time"
)

type result struct {
	candidate
	attempts      int
	icmp          *latencyRow
	exportChecked bool
	times         []time.Duration
	rtts          []time.Duration
	mode          string
	colo          string
	lastErr       string
	downloadMbps  float64
	downloadErr   string
}

func medianDuration(values []time.Duration) time.Duration {
	n := len(values)
	if n == 0 {
		return 0
	}
	// Values are kept sorted as samples arrive.
	return values[(n-1)/2] + (values[n/2]-values[(n-1)/2])/2
}

func (r result) median() time.Duration    { return medianDuration(r.times) }
func (r result) medianRTT() time.Duration { return medianDuration(r.rtts) }

type sortMode int

const (
	sortCombined sortMode = iota
	sortDownload
	sortLatency
	sortReliability
)

var sortLabels = []string{"综合排序", "下载最快", "隧道延迟最低", "成功率最高"}

func rank(rows []result, mode sortMode) {
	var fastest float64
	var lowest time.Duration
	for _, r := range rows {
		fastest = max(fastest, r.downloadMbps)
		if t := r.medianRTT(); t > 0 && (lowest == 0 || t < lowest) {
			lowest = t
		}
	}
	score := func(r result) float64 {
		var value float64
		if fastest > 0 {
			value = 0.6 * r.downloadMbps / fastest
		}
		if t := r.medianRTT(); t > 0 {
			value += 0.4 * float64(lowest) / float64(t)
		}
		return value
	}
	slices.SortStableFunc(rows, func(a, b result) int {
		if (len(a.times) > 0) != (len(b.times) > 0) {
			if len(a.times) > 0 {
				return -1
			}
			return 1
		}
		var order int
		switch mode {
		case sortCombined:
			if (a.downloadMbps > 0) != (b.downloadMbps > 0) {
				return cmp.Compare(b.downloadMbps, a.downloadMbps)
			}
			order = cmp.Compare(score(b), score(a))
		case sortDownload:
			order = cmp.Compare(b.downloadMbps, a.downloadMbps)
		case sortLatency:
			ar, br := a.medianRTT(), b.medianRTT()
			if ar == 0 || br == 0 {
				order = cmp.Compare(br, ar)
			} else {
				order = cmp.Compare(ar, br)
			}
		}
		if order != 0 {
			return order
		}
		// Cross multiplication preserves fractional success rates.
		if d := cmp.Compare(len(b.times)*a.attempts, len(a.times)*b.attempts); d != 0 {
			return d
		}
		if d := cmp.Compare(a.median(), b.median()); d != 0 {
			return d
		}
		if d := cmp.Compare(len(b.times), len(a.times)); d != 0 {
			return d
		}
		return a.endpoint.Compare(b.endpoint)
	})
}

type progress struct {
	candidate   candidate
	round       int
	done        int
	total       int
	result      *result
	downloading bool
}

type probeFunc func(context.Context, netip.AddrPort) (sample, error)
type downloadFunc func(context.Context, netip.AddrPort) (float64, error)

func measure(ctx context.Context, candidates []candidate, rounds int, timeout time.Duration, check probeFunc, download downloadFunc, report func(progress)) {
	rows := make([]result, len(candidates))
	for i, c := range candidates {
		rows[i].candidate = c
	}
	done := 0
	total := len(candidates) * rounds
	// Interleave rounds to sample each endpoint over the same time window.
	// A WARP identity uses only one live WireGuard session at a time.
	for round := 1; round <= rounds; round++ {
		for i, c := range candidates {
			if ctx.Err() != nil {
				return
			}
			step := progress{candidate: c, round: round, done: done, total: total}
			report(step)
			trial, cancel := context.WithTimeout(ctx, timeout)
			s, err := check(trial, c.endpoint)
			cancel()
			if ctx.Err() != nil {
				return // An interrupted attempt is neither a pass nor a failure.
			}
			r := &rows[i]
			r.attempts++
			if err != nil {
				r.lastErr = err.Error()
			} else {
				r.times = append(r.times, s.elapsed)
				slices.Sort(r.times)
				if s.rtt > 0 {
					r.rtts = append(r.rtts, s.rtt)
					slices.Sort(r.rtts)
				}
				r.mode, r.colo = s.mode, s.colo
			}
			snapshot := *r
			snapshot.times = slices.Clone(r.times)
			snapshot.rtts = slices.Clone(r.rtts)
			done++
			step.done, step.result = done, &snapshot
			report(step)
		}
	}
	if download == nil {
		return
	}
	total, done = 0, 0
	for _, r := range rows {
		if len(r.times) > 0 {
			total++
		}
	}
	for i := range rows {
		r := &rows[i]
		if ctx.Err() != nil {
			return
		}
		if len(r.times) == 0 {
			continue
		}
		step := progress{candidate: r.candidate, done: done, total: total, downloading: true}
		report(step)
		trial, cancel := context.WithTimeout(ctx, 20*time.Second)
		rate, err := download(trial, r.endpoint)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.downloadErr = err.Error()
		} else {
			r.downloadMbps = rate
		}
		snapshot := *r
		done++
		step.done, step.result = done, &snapshot
		report(step)
	}
}
