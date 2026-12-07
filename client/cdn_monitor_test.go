package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDNSMonitorUpdateAndRestart(t *testing.T) {
	for _, family := range []string{"A", "AAAA"} {
		t.Run(family, func(t *testing.T) {
			store := workspaceStore(t.TempDir())
			s := &workspaceAPI{store: store, dns: newDNSMonitor(store)}
			ctx := context.Background()
			v, err := s.dnsAction(ctx, "status", webRequest{})
			if err != nil {
				t.Fatal(err)
			}
			ips := []string{"104.16.0.1", "104.16.0.2", "104.16.0.3"}
			other := "AAAA"
			if family == "AAAA" {
				ips = []string{"2606:4700::1", "2606:4700::2", "2606:4700::3"}
				other = "A"
			}
			c := v.Config
			c.Domain, c.Token, c.Type, c.Count, c.Enabled = "edge.example.com", "test-only", family, 2, true
			if _, err = s.dnsAction(ctx, "save", webRequest{DNS: &c}); err != nil {
				t.Fatal(err)
			}
			const zone = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			var mu sync.Mutex
			current := []dnsRecord{{ID: "id1", Name: c.Domain, Type: family, Content: ips[0], TTL: 60}}
			hits, writes := 0, 0
			changeBeforeWrite, ambiguous := false, true
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.Header.Get("Authorization") != "Bearer test-only" {
					t.Error("missing token")
				}
				var result any
				switch r.URL.Path {
				case "/zones":
					result = []any{}
					if r.URL.Query().Get("name") == "example.com" {
						result = []map[string]string{{"id": zone, "name": "example.com"}}
					}
				case "/zones/" + zone + "/dns_records":
					if r.URL.Query().Get("name.exact") != c.Domain || r.URL.Query().Get("type") != family {
						t.Error("missing exact record filter")
					}
					hits++
					if changeBeforeWrite && hits == 2 {
						current[0].TTL = 120
					}
					result = append(slices.Clone(current), dnsRecord{ID: "other-name", Name: "other.example.com", Type: family}, dnsRecord{ID: "other-type", Name: c.Domain, Type: other})
				case "/zones/" + zone + "/dns_records/batch":
					writes++
					var b dnsBatch
					if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
						t.Error(err)
					}
					if len(b.Deletes) != 0 || len(b.Posts) != 1 || len(b.Patches) != 1 || b.Patches[0].ID != "id1" {
						t.Errorf("wrong batch: %+v", b)
					}
					for _, row := range append(slices.Clone(b.Patches), b.Posts...) {
						if row.Type != family || row.Name != c.Domain || row.Proxied || row.TTL != 60 {
							t.Errorf("wrong write scope: %+v", row)
						}
					}
					current = []dnsRecord{b.Patches[0], b.Posts[0]}
					current[1].ID = "id2"
					if ambiguous {
						w.WriteHeader(http.StatusGatewayTimeout)
						return
					}
				default:
					t.Errorf("unexpected endpoint %s", r.URL.Path)
				}
				json.NewEncoder(w).Encode(map[string]any{"success": true, "result": result})
			}))
			defer srv.Close()
			s.dns.cf = cfDNS{base: srv.URL, client: srv.Client()}
			good := []cdnRow{{ips[1], 12, 80, "HKG"}, {ips[2], 14, 65, "NRT"}}
			s.dns.test = func(_ context.Context, input string, count int) ([]cdnRow, error) {
				if input == ips[0] {
					return []cdnRow{{ips[0], 55, 5, ""}}, nil
				}
				return slices.Clone(good), nil
			}
			if _, err = s.dnsAction(ctx, "scheduled", webRequest{}); err != nil || hits != 0 {
				t.Fatal("early timer ran", err)
			}
			changeBeforeWrite = true
			if _, err = s.dnsAction(ctx, "run", webRequest{}); err == nil || writes != 0 {
				t.Fatalf("concurrent change wrote %d: %v", writes, err)
			}
			changeBeforeWrite = false
			v, err = s.dnsAction(ctx, "run", webRequest{})
			if err != nil || writes != 1 || len(v.History) != 1 || !slices.Equal(v.Current, ips[1:]) || v.Config.Token != "" || !v.HasToken {
				t.Fatalf("update: %v, writes %d, state %+v", err, writes, v)
			}
			if _, err = s.dnsAction(ctx, "write", webRequest{}); err != nil || writes != 1 {
				t.Fatal("ambiguous request duplicated", err)
			}
			healthyCalls := 0
			s.dns.test = func(_ context.Context, input string, count int) ([]cdnRow, error) {
				healthyCalls++
				return slices.Clone(good), nil
			}
			v, err = s.dnsAction(ctx, "run", webRequest{})
			if err != nil || healthyCalls != 1 || writes != 1 || len(v.History) != 1 {
				t.Fatal("healthy DNS rescanned or wrote", err)
			}
			before := hits
			s.dns.test = func(context.Context, string, int) ([]cdnRow, error) { return []cdnRow{{ips[2], 6, 90, "NRT"}}, nil }
			v, err = s.dnsAction(ctx, "retest", webRequest{Candidates: ips[2]})
			if err != nil || hits != before || writes != 1 || v.Ranked[0].IP != ips[2] {
				t.Fatal("retest had DNS side effects or failed to rerank", err)
			}
			s.dns.test = func(context.Context, string, int) ([]cdnRow, error) { return nil, errors.New("CFST failed") }
			if _, err = s.dnsAction(ctx, "run", webRequest{}); err == nil || writes != 1 {
				t.Fatal("failed measurement wrote", err)
			}
			c.Token = ""
			c.Count = 3
			if _, err = s.dnsAction(ctx, "save", webRequest{DNS: &c}); err != nil {
				t.Fatal(err)
			}
			if _, err = s.dnsAction(ctx, "write", webRequest{}); err == nil || writes != 1 {
				t.Fatal("insufficient results wrote", err)
			}
			reopened := &workspaceAPI{store: store, dns: newDNSMonitor(store)}
			v, err = reopened.dnsAction(ctx, "status", webRequest{})
			raw, _ := json.Marshal(v)
			if err != nil || !v.HasToken || !v.Config.Enabled || len(v.Ranked) < 2 || len(v.History) != 1 || strings.Contains(string(raw), "test-only") {
				t.Fatalf("persisted state or token visibility: %v", err)
			}
			st, _ := s.dns.load()
			st.Next = time.Now().Add(-time.Minute)
			if err := s.dns.save(&st); err != nil {
				t.Fatal(err)
			}
			_, _ = s.dnsAction(ctx, "scheduled", webRequest{})
			st, _ = s.dns.load()
			if !st.Next.After(time.Now()) || !strings.Contains(st.Message, "CFST failed") {
				t.Fatal("overdue schedule or failed status not persisted")
			}
		})
	}
}

func TestDNSPlanKeepsMatchingRecordsAndDeletesOnlySurplus(t *testing.T) {
	c := dnsConfig{Domain: "edge.example.com", Type: "A"}
	before := []dnsRecord{{"1", c.Domain, "A", "104.16.0.1", 120, true}, {"2", c.Domain, "A", "104.16.0.2", 60, false}, {"3", c.Domain, "A", "104.16.0.3", 60, false}}
	b := planDNS(c, before, []string{"104.16.0.1", "104.16.0.2"})
	if len(b.Posts) != 0 || len(b.Patches) != 1 || b.Patches[0].ID != "1" || b.Patches[0].TTL != 60 || b.Patches[0].Proxied || !slices.Equal(b.Deletes, []dnsID{{"3"}}) {
		t.Fatalf("wrong plan: %+v", b)
	}
}

func TestMonitorCandidateFileStaysWithinSuppliedPrefix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "candidates.txt")
	t.Setenv("CANDIDATE_FILE", path)
	if err := os.WriteFile(path, []byte("104.16.0.0/24\n2606:4700::ab80/121  # narrow range\n"), 0600); err != nil {
		t.Fatal(err)
	}
	input, err := cdnInput("4", "")
	if err != nil || input != "104.16.0.0/24" {
		t.Fatal(input, err)
	}
	for range 20 {
		input, err = cdnInput("6", "")
		ip, parseErr := netip.ParseAddr(input)
		if err != nil || parseErr != nil || !netip.MustParsePrefix("2606:4700::ab80/121").Contains(ip) {
			t.Fatal(input, err, parseErr)
		}
	}
	for _, invalid := range []string{"104.0.0.0/8", "2606:4700::/48", "example.org"} {
		if err := os.WriteFile(path, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := cdnInput("both", ""); err == nil {
			t.Fatalf("accepted invalid candidate %q", invalid)
		}
	}
}
