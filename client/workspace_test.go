package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestWorkspaceFileProfile(t *testing.T) {
	s := &workspaceAPI{store: workspaceStore(t.TempDir())}
	priv := base64.StdEncoding.EncodeToString(newTestKey(t).Bytes())
	pub := base64.StdEncoding.EncodeToString(newTestKey(t).PublicKey().Bytes())
	config := "[Interface]\nPrivateKey=" + priv + "\nAddress=172.16.0.2/32\n[Peer]\nPublicKey=" + pub + "\nAllowedIPs=0.0.0.0/0\nEndpoint=example.invalid:500\n"
	q := webRequest{Config: config, Ports: "500", Family: "both", Candidates: "192.0.2.1:500\n[2001:db8::1]:500"}
	call := func(action string, r webRequest) (any, error) { return s.dispatch(context.Background(), action, r) }
	if port, err := call("check-config", q); err != nil || port != uint16(500) {
		t.Fatalf("file port %v: %v", port, err)
	}
	if yaml, err := call("preview", q); err != nil || !strings.Contains(yaml.(string), "example.invalid") {
		t.Fatal("original hostname preview", err)
	}
	for _, action := range []string{"export", "register", "delete", "select"} {
		if _, err := call(action, q); err == nil {
			t.Fatalf("unexpected file action %s", action)
		}
	}
	rev := sha256.Sum256([]byte(config))
	s.verified = map[webDeviceKey]verifiedEntries{{importID: rev}: {revision: rev, endpoints: map[netip.AddrPort]bool{netip.MustParseAddrPort("192.0.2.1:500"): true, netip.MustParseAddrPort("[2001:db8::1]:500"): true}}}
	yaml, err := call("export", q)
	if err != nil || strings.Count(yaml.(string), "type: wireguard") != 2 {
		t.Fatal("verified multi-export", err)
	}
	other := q
	other.Config = strings.Replace(config, priv, base64.StdEncoding.EncodeToString(newTestKey(t).Bytes()), 1)
	if _, err := call("export", other); err == nil {
		t.Fatal("verification used for another file")
	}
	if _, err := call("forget-config", q); err != nil || len(s.verified) != 0 {
		t.Fatal("removed file retained verification", err)
	}
	p, err := parseProfile(strings.NewReader(config))
	if err != nil {
		t.Fatal(err)
	}
	s.opened.Store(&openedConfig{name: "test.conf", profile: p})
	launch := webRequest{Launch: true}
	if _, err := call("check-config", launch); err != nil {
		t.Fatal(err)
	}
	if _, err := call("forget-config", launch); err != nil {
		t.Fatal(err)
	}
	if _, err := call("check-config", launch); err == nil {
		t.Fatal("removed startup file accessible after reload")
	}
	list, err := call("devices", webRequest{})
	if err != nil {
		t.Fatal(err)
	}
	devices := list.(map[string]any)["items"].([]webDevice)
	if len(devices) != 1 || devices[0].ID != 1 || devices[0].Registered {
		t.Fatal("file changed managed device slots")
	}
}

func TestCDNInterop(t *testing.T) {
	upstream := "IP 地址,已发送,已接收,丢包率,平均延迟,下载速度(MB/s),地区码\n192.0.2.1,4,0,1,0,0,N/A\n192.0.2.2,4,4,0,12.5,2,HKG\n"
	exported := "\ufeffIP 地址,平均延迟(ms),下载速度(Mbps),地区码\r\n\"192.0.2.2\",\"12.5\",\"16.777216\",\"HKG\""
	status := `{"ranked_results":[{"ip":"192.0.2.1","received":0},{"ip":"192.0.2.3","measured":false},{"ip":"192.0.2.2","received":4,"latency_ms":12.5,"bandwidth_mbps":16.777216,"colo":"HKG"}]}`
	for _, input := range []string{upstream, exported, status} {
		rows, err := importCDN([]byte(input))
		if err != nil || len(rows) != 1 || rows[0].IP != "192.0.2.2" || rows[0].Latency != 12.5 || math.Abs(rows[0].Mbps-16.777216) > 0.000001 || rows[0].Colo != "HKG" {
			t.Fatalf("import: %#v, %v", rows, err)
		}
	}
	if _, err := importCDN([]byte(strings.Replace(exported, "(Mbps)", "(GB/s)", 1))); err == nil {
		t.Fatal("unknown units were accepted")
	}
}

func TestPortableDevicesRejectRecycledRevision(t *testing.T) {
	s := &workspaceAPI{store: workspaceStore(t.TempDir()), secret: "local-test"}
	call := func(action string, q webRequest) (any, error) { return s.dispatch(context.Background(), action, q) }
	list := func() []webDevice {
		v, err := call("devices", webRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return v.(map[string]any)["items"].([]webDevice)
	}
	first := list()[0]
	stale := webRequest{Slot: first.ID, Revision: first.Revision, Accepted: true}
	if _, err := call("delete", stale); err != nil {
		t.Fatal(err)
	}
	if len(list()) != 0 {
		t.Fatal("deleted slot still visible")
	}
	n, err := call("add", webRequest{})
	if err != nil || n != 1 {
		t.Fatalf("reallocated %v: %v", n, err)
	}
	fresh := list()[0]
	if fresh.Revision == stale.Revision {
		t.Fatal("recycled slot kept old revision")
	}
	for _, action := range []string{"register", "delete", "select"} {
		if _, err := call(action, stale); !errors.Is(err, errDeviceChanged) {
			t.Fatalf("stale %s: %v", action, err)
		}
	}
	if fresh != list()[0] {
		t.Fatal("stale request mutated recycled device")
	}
}

func TestWorkspaceServiceAndAuthorization(t *testing.T) {
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/status" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"selection_results":[{"ip":"192.0.2.7","latency_ms":14,"bandwidth_mbps":9}]}`))
	}))
	defer service.Close()
	t.Setenv("CDN_SERVICE_URL", service.URL)
	s := &workspaceAPI{store: workspaceStore(t.TempDir()), secret: "test-only"}
	for _, tc := range []struct {
		token, origin string
		status        int
	}{
		{"", "", 401}, {"test-only", "https://other.test", 403}, {"test-only", "http://example.com", 200},
	} {
		req := httptest.NewRequest("POST", "http://example.com/api/cdn-service", bytes.NewBufferString("{}"))
		req.Header.Set("Authorization", "Bearer "+tc.token)
		req.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		s.handler().ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatalf("status %d, want %d", w.Code, tc.status)
		}
		if w.Code == 200 {
			var rows []cdnRow
			if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil || len(rows) != 1 || rows[0].IP != "192.0.2.7" {
				t.Fatalf("%v: %v", rows, err)
			}
		}
	}
}
