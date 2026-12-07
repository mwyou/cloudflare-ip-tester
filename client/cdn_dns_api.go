package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type dnsRecord struct {
	ID      string `json:"id,omitempty"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
	Proxied bool   `json:"proxied"`
}

type cfDNS struct {
	base, token string
	client      *http.Client
}

type cfDNSFailure struct{ status, code int }

func (e cfDNSFailure) Error() string {
	return fmt.Sprintf("Cloudflare DNS 返回 HTTP %d（API %d）", e.status, e.code)
}

func (a cfDNS) request(ctx context.Context, method, path string, payload, out any) (int, error) {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	var envelope struct {
		Success bool                 `json:"success"`
		Result  json.RawMessage      `json:"result"`
		Errors  []struct{ Code int } `json:"errors"`
		Page    struct {
			Total int `json:"total_pages"`
		} `json:"result_info"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&envelope)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !envelope.Success {
		code := 0
		if len(envelope.Errors) > 0 {
			code = envelope.Errors[0].Code
		}
		return 0, cfDNSFailure{resp.StatusCode, code}
	}
	if err != nil {
		return 0, err
	}
	if out != nil {
		if len(envelope.Result) == 0 || string(envelope.Result) == "null" {
			return 0, errors.New("Cloudflare 没有返回记录列表")
		}
		err = json.Unmarshal(envelope.Result, out)
	}
	return envelope.Page.Total, err
}

func (a cfDNS) zone(ctx context.Context, c dnsConfig) (string, error) {
	if c.Zone != "" {
		return c.Zone, nil
	}
	for suffix := c.Domain; strings.Contains(suffix, "."); _, suffix, _ = strings.Cut(suffix, ".") {
		var zones []struct{ ID, Name string }
		_, err := a.request(ctx, http.MethodGet, "/zones?name="+url.QueryEscape(suffix), nil, &zones)
		if err != nil {
			return "", err
		}
		for _, z := range zones {
			if strings.EqualFold(z.Name, suffix) && validZone(z.ID) {
				return z.ID, nil
			}
		}
	}
	return "", errors.New("未找到所属 Zone，请填写 Zone ID 或检查 Zone Read 权限")
}

func (a cfDNS) records(ctx context.Context, c dnsConfig, zone string) ([]dnsRecord, error) {
	var records []dnsRecord
	for page := 1; ; page++ {
		query := url.Values{"name.exact": {c.Domain}, "type": {c.Type}, "per_page": {"100"}, "page": {strconv.Itoa(page)}}
		var batch []dnsRecord
		pages, err := a.request(ctx, http.MethodGet, "/zones/"+zone+"/dns_records?"+query.Encode(), nil, &batch)
		if err != nil {
			return nil, err
		}
		for _, r := range batch {
			if !strings.EqualFold(r.Name, c.Domain) || r.Type != c.Type {
				continue
			}
			ip, err := netip.ParseAddr(r.Content)
			if err != nil || r.ID == "" || (c.Type == "A") != ip.Is4() || ip.Zone() != "" {
				return nil, errors.New("Cloudflare 返回了无效记录")
			}
			r.Content = ip.String()
			records = append(records, r)
		}
		if page >= pages {
			break
		}
	}
	slices.SortFunc(records, func(a, b dnsRecord) int { return strings.Compare(a.ID, b.ID) })
	return records, nil
}

type dnsID struct {
	ID string `json:"id"`
}
type dnsBatch struct {
	Deletes []dnsID     `json:"deletes,omitempty"`
	Patches []dnsRecord `json:"patches,omitempty"`
	Posts   []dnsRecord `json:"posts,omitempty"`
}

// Keep matching record IDs, then reuse surplus IDs so comments and tags survive PATCH.
func planDNS(c dnsConfig, current []dnsRecord, want []string) dnsBatch {
	left := slices.Clone(want)
	var extras []dnsRecord
	var batch dnsBatch
	for _, r := range current {
		i := slices.Index(left, r.Content)
		if i < 0 {
			extras = append(extras, r)
			continue
		}
		left = slices.Delete(left, i, i+1)
		if r.Proxied || r.TTL != 60 {
			r.Proxied = false
			r.TTL = 60
			batch.Patches = append(batch.Patches, r)
		}
	}
	for _, ip := range left {
		r := dnsRecord{Name: c.Domain, Type: c.Type, Content: ip, TTL: 60}
		if len(extras) == 0 {
			batch.Posts = append(batch.Posts, r)
			continue
		}
		r.ID = extras[0].ID
		extras = extras[1:]
		batch.Patches = append(batch.Patches, r)
	}
	for _, r := range extras {
		batch.Deletes = append(batch.Deletes, dnsID{r.ID})
	}
	return batch
}

func (b dnsBatch) empty() bool { return len(b.Deletes)+len(b.Patches)+len(b.Posts) == 0 }

func (a cfDNS) sync(ctx context.Context, c dnsConfig, zone string, before []dnsRecord, want []string) ([]dnsRecord, error) {
	if len(want) == 0 {
		return nil, errors.New("没有可写入的优选 IP")
	}
	batch := planDNS(c, before, want)
	if batch.empty() {
		return before, nil
	}
	fresh, err := a.records(ctx, c, zone)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(fresh, before) {
		return nil, errors.New("测速期间 DNS 记录已改变，请重新检查")
	}
	_, writeErr := a.request(ctx, http.MethodPost, "/zones/"+zone+"/dns_records/batch", batch, nil)
	var rejection cfDNSFailure
	if errors.As(writeErr, &rejection) && rejection.status >= 400 && rejection.status < 500 && rejection.status != http.StatusRequestTimeout {
		return nil, writeErr
	}
	// A timeout can occur after Cloudflare commits the batch. A fresh read is
	// the only basis for reporting success; a later retry builds a new plan.
	verify, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
	defer cancel()
	after, err := a.records(verify, c, zone)
	if err == nil && planDNS(c, after, want).empty() {
		return after, nil
	}
	if writeErr != nil {
		return nil, fmt.Errorf("DNS 写入未确认：%w", writeErr)
	}
	if err != nil {
		return nil, fmt.Errorf("DNS 写后核对失败：%w", err)
	}
	return nil, errors.New("Cloudflare 实际记录与目标不符，请重新读取 DNS")
}
