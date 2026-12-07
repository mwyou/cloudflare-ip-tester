package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func exampleConfig(t *testing.T, host string) *issuedConfig {
	t.Helper()
	pub := base64.StdEncoding.EncodeToString(newTestKey(t).PublicKey().Bytes())
	var cfg issuedConfig
	wire := fmt.Sprintf(`{"client_id":"AQID","interface":{"addresses":{"v4":"172.16.0.2","v6":"2001:db8::27"}},"peers":[{"public_key":%q,"endpoint":{"host":%q,"v4":"192.0.2.7:0","ports":[4500,2408]}}]}`, pub, host)
	if err := json.Unmarshal([]byte(wire), &cfg); err != nil {
		t.Fatal(err)
	}
	return &cfg
}

func testDeviceStore(t *testing.T, handler http.HandlerFunc) *deviceStore {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	return &deviceStore{
		path: filepath.Join(t.TempDir(), "WarpEndpoint", "device.bin"),
		api:  registrationAPI{url: srv.URL + "/reg", osVersion: "10.0.0", client: srv.Client()},
	}
}

func TestUnregisterRequiresServerConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		body        string
		readStatus  int
		readBody    string
		wantRemoved bool
	}{
		{"no content", 204, "", 0, "", true},
		{"confirmed", 200, `{"success":true}`, 0, "", true},
		{"denied", 403, "", 0, "", false},
		{"rate limited", 429, "", 0, "", false},
		{"reported failure", 200, `{"success":false}`, 0, "", false},
		{"unexpected content", 200, "<html></html>", 0, "", false},
		{"unexpected object", 200, `{"error":"failed"}`, 0, "", false},
		{"pending", 202, "", 0, "", false},
		{"retry after lost response", 404, "", 404, `{"errors":[{"message":"not found"}]}`, true},
		{"deletion route missing", 404, "", 200, `{"id":"selected"}`, false},
		{"unknown response on retry", 404, "", 404, "<html></html>", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var deletes, reads atomic.Int32
			store := testDeviceStore(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/reg/selected" || r.Header.Get("Authorization") != "Bearer test-token" {
					t.Error("request did not use the selected registration's URL and token")
				}
				switch r.Method {
				case http.MethodDelete:
					deletes.Add(1)
					w.WriteHeader(tc.status)
					io.WriteString(w, tc.body)
				case http.MethodGet:
					reads.Add(1)
					if tc.readStatus == 0 {
						t.Error("unexpected state lookup")
						return
					}
					w.WriteHeader(tc.readStatus)
					io.WriteString(w, tc.readBody)
				default:
					t.Error("unexpected registration request")
				}
			})
			state, err := newDeviceState()
			if err != nil {
				t.Fatal(err)
			}
			state.ID, state.Token = "selected", "test-token"
			if err := os.MkdirAll(filepath.Dir(store.path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := store.save(state); err != nil {
				t.Fatal(err)
			}
			if err := store.removeDevice(context.Background(), deviceRevision{}); !errors.Is(err, errDeviceChanged) || deletes.Load() != 0 {
				t.Fatal("a stale window could unregister a replaced device")
			}
			_, revision, err := store.loadRecord()
			if err != nil {
				t.Fatal(err)
			}
			err = store.removeDevice(context.Background(), revision)
			local, readErr := store.load()
			ids, listErr := store.slots(wireGuard)
			if listErr != nil || slices.Contains(ids, 1) == tc.wantRemoved {
				t.Fatalf("selector after cloud response: ids=%v, err=%v", ids, listErr)
			}
			if (err == nil) != tc.wantRemoved || readErr != nil || (local == nil) != tc.wantRemoved ||
				deletes.Load() != 1 || (reads.Load() == 1) != (tc.readStatus != 0) {
				t.Fatalf("unexpected deletion state: removed=%t, err=%v, readErr=%v", local == nil, err, readErr)
			}
		})
	}
}

func TestLocalRemovalOfLegacySlots(t *testing.T) {
	store := testDeviceStore(t, func(http.ResponseWriter, *http.Request) { t.Error("local deletion contacted the service") })
	ctx := context.Background()
	lockOnly := store.forSlot(masqueH3, 2)
	lock, err := lockOnly.lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lock.Close()
	empty := store.forSlot(masqueH2, 3)
	if err := os.MkdirAll(filepath.Dir(empty.path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, slot := range []*deviceStore{empty, lockOnly} {
		if err := slot.removeDevice(ctx, deviceRevision{}); err != nil {
			t.Fatal(err)
		}
		if _, err := slot.ensure(ctx, time.Now(), nil); !errors.Is(err, errDeviceChanged) {
			t.Fatal("a stale register action recreated a removed slot", err)
		}
	}
	for _, proto := range []tunnelProtocol{masqueH2, masqueH3, wireGuard} {
		if ids, err := store.slots(proto); err != nil || !slices.Equal(ids, []int{1}) {
			t.Fatalf("unexpected remaining slots for protocol %d: %v, %v", proto, ids, err)
		}
	}
}

func TestRemovalChecksDisplayedRecord(t *testing.T) {
	store := testDeviceStore(t, func(http.ResponseWriter, *http.Request) { t.Error("local deletion contacted the service") })
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Dir(store.path), 0700); err != nil {
		t.Fatal(err)
	}
	state, err := newDeviceState()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.save(state); err != nil {
		t.Fatal(err)
	}
	if err := store.removeDevice(ctx, deviceRevision{}); !errors.Is(err, errDeviceChanged) {
		t.Fatal("a stale empty selection could remove newly issued credentials", err)
	}
	_, oldRevision, err := store.loadRecord()
	if err != nil {
		t.Fatal(err)
	}
	// An interrupted registration, followed by a changed, unreadable record.
	if err := os.WriteFile(store.path, []byte("damaged record"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.removeDevice(ctx, oldRevision); !errors.Is(err, errDeviceChanged) {
		t.Fatal("a stale confirmation could remove a different record", err)
	}
	_, current, err := store.loadRecord()
	if err == nil || current == (deviceRevision{}) {
		t.Fatal("unreadable credentials should still have a revision")
	}
	// A marker left after interrupted cleanup must never hide existing data.
	if err := os.WriteFile(store.path+".removed", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if ids, err := store.slots(wireGuard); err != nil || !slices.Equal(ids, []int{1}) {
		t.Fatalf("surviving credentials disappeared from the selector: %v, %v", ids, err)
	}
	export := filepath.Join(filepath.Dir(store.path), "nodes.yaml")
	if err := os.WriteFile(export, []byte("user export"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.removeDevice(ctx, current); err == nil {
		t.Fatal("unreadable registration was treated as an empty number")
	}
	state.ID = "known-device"
	if err := store.save(state); err != nil {
		t.Fatal(err)
	}
	_, current, err = store.loadRecord()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.removeDevice(ctx, current); err == nil {
		t.Fatal("registered device without its token was removed locally")
	}
	local, err := store.load()
	if err != nil || local == nil || local.ID != state.ID {
		t.Fatal("lost device information after an unconfirmed deletion")
	}
	state.ID = "" // This fixture now holds only a never-registered local key.
	if err := store.save(state); err != nil {
		t.Fatal(err)
	}
	_, current, err = store.loadRecord()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.removeDevice(ctx, current); err != nil {
		t.Fatal(err)
	}
	if ids, err := store.slots(wireGuard); err != nil || len(ids) != 0 || store.forSlot(wireGuard, 0) != nil {
		t.Fatalf("empty selection still resolves to a device: %v, %v", ids, err)
	}
	if data, err := os.ReadFile(export); err != nil || string(data) != "user export" {
		t.Fatal("unrelated export changed", err)
	}
}

func TestGenerateAndReuseDevice(t *testing.T) {
	const token = "test-device-access-token"
	cfg := exampleConfig(t, "engage.cloudflareclient.com:2408")
	var requests atomic.Int32
	pub := make(chan string, 3)
	store := testDeviceStore(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "POST" || r.URL.Path != "/reg" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected registration request")
		}
		var payload map[string]string
		json.NewDecoder(r.Body).Decode(&payload)
		if _, err := parseKey(payload["key"]); err != nil || payload["tunnel_type"] != "wireguard" || payload["key_type"] != "curve25519" || payload["private_key"] != "" {
			t.Error("incorrect registration fields")
		}
		if _, err := time.Parse(time.RFC3339Nano, payload["tos"]); err != nil {
			t.Error("missing user-initiated registration time")
		}
		pub <- payload["key"]
		json.NewEncoder(w).Encode(map[string]any{"success": true, "result": map[string]any{"id": "device-1", "token": token, "key": payload["key"], "config": cfg}})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	type outcome struct {
		p   *profile
		err error
	}
	out := make(chan outcome, 2)
	for i := 0; i < 2; i++ {
		go func() { p, err := store.ensure(ctx, time.Now(), nil); out <- outcome{p, err} }()
	}
	first, second := <-out, <-out
	if first.err != nil || second.err != nil {
		t.Fatalf("generation or reuse failed: %v / %v", first.err, second.err)
	}
	if requests.Load() != 1 || first.p.privateKey != second.p.privateKey || first.p.reserved != [3]byte{1, 2, 3} {
		t.Fatal("duplicate registration or lost peer configuration")
	}
	// The service supplies a host with separate numeric addresses and ports.
	// Even with an unresolvable hostname, the issued ports must be tested.
	fakeDNS := *first.p
	fakeDNS.endpointHost = "this-host-is-not-resolved.invalid"
	candidates, err := resolveCandidates(ctx, &fakeDNS, nil)
	if err != nil || len(candidates) != 2 || candidates[0].endpoint.String() != "192.0.2.7:2408" || candidates[1].endpoint.String() != "192.0.2.7:4500" {
		t.Fatal("did not use numeric ingress addresses from the registration")
	}
	state, err := store.load()
	if err != nil {
		t.Fatal(err)
	}
	public, err := state.publicKey()
	if err != nil || public != <-pub {
		t.Fatal("the registered public key does not match the stored private key")
	}
	onDisk, err := os.ReadFile(store.path)
	if err != nil || bytes.Contains(onDisk, []byte(state.PrivateKey)) || bytes.Contains(onDisk, []byte(token)) {
		t.Fatal("private registration data is not protected on disk")
	}
	yaml := nodeYAML(first.p, "WARP 原始入口", first.p.endpointHost, first.p.endpointPort)
	if !bytes.Contains(yaml, []byte("engage.cloudflareclient.com")) || !bytes.Contains(yaml, []byte("2001:db8::27/128")) {
		t.Fatal("original node should use the issued endpoint and addresses")
	}
	if bin := os.Getenv("TEST_MIHOMO"); bin != "" {
		node := filepath.Join(t.TempDir(), "generated.yaml")
		if err := saveFile(node, yaml); err != nil {
			t.Fatal(err)
		}
		if err := exec.Command(bin, "-t", "-d", filepath.Dir(node), "-f", node).Run(); err != nil {
			t.Fatal("Mihomo rejected the generated original node")
		}
	}
}

func TestResumeDeviceConfigFetch(t *testing.T) {
	var posts, reads atomic.Int32
	cfg := exampleConfig(t, "")
	store := testDeviceStore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			posts.Add(1)
			io.WriteString(w, `{"id":"known-device","token":"fetch-token"}`)
			return
		}
		if r.URL.Path != "/reg/known-device" || r.Header.Get("Authorization") != "Bearer fetch-token" {
			t.Error("invalid credentialed fetch")
		}
		if reads.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"id": "known-device", "config": cfg})
	})
	if _, err := store.ensure(context.Background(), time.Now(), nil); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("transient failure not surfaced: %v", err)
	}
	p, err := store.ensure(context.Background(), time.Now(), nil)
	if err != nil || posts.Load() != 1 || reads.Load() != 2 || p.endpointPort != 4500 || p.endpointHost != "192.0.2.7" {
		t.Fatalf("resume failed: %v", err)
	}
}

func TestEnableIssuedDeviceAfterRetry(t *testing.T) {
	var posts, activations atomic.Int32
	cfg := exampleConfig(t, "127.0.0.1:2408")
	store := testDeviceStore(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			posts.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"id": "device", "token": "token", "warp_enabled": false, "config": cfg})
		case http.MethodPatch:
			var fields map[string]bool
			json.NewDecoder(r.Body).Decode(&fields)
			if !fields["warp_enabled"] || r.URL.Path != "/reg/device" || r.Header.Get("Authorization") != "Bearer token" {
				t.Error("wrong device activation request")
			}
			if activations.Add(1) == 1 {
				w.WriteHeader(503)
				return
			}
			io.WriteString(w, `{"id":"device","warp_enabled":true}`)
		default:
			t.Error("unexpected device request")
			w.WriteHeader(405)
		}
	})
	if p, err := store.ensure(context.Background(), time.Now(), nil); err == nil || p != nil {
		t.Fatal("prematurely considered the device ready")
	}
	state, err := store.load()
	if err != nil || !state.NeedsEnable {
		t.Fatal("lost pending activation")
	}
	for i := 0; i < 2; i++ {
		p, err := store.ensure(context.Background(), time.Now(), nil)
		if err != nil || p == nil {
			t.Fatalf("cannot resume the device: %v", err)
		}
	}
	if posts.Load() != 1 || activations.Load() != 2 {
		t.Fatal("unexpected duplicate registration or activation")
	}
}

func TestRegistrationFailuresAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		status         int
	}{
		{"denied", "", 403}, {"limited", "", 429}, {"false", `{"success":false,"result":null}`, 200},
		{"wrong-key", `{"id":"one","key":"mismatch"}`, 200}, {"different-tunnel", `{"id":"two","tunnel_type":"masque"}`, 200},
		{"bad-config", `{"id":"three","config":{"peers":[]}}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := testDeviceStore(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); io.WriteString(w, tc.response) })
			p, err := store.ensure(context.Background(), time.Now(), nil)
			if err == nil || p != nil {
				t.Fatal("unissued configuration presented as ready")
			}
			state, err := store.load()
			if err != nil || state.Config != nil || state.ID != "" {
				t.Fatal("stored fabricated or partial configuration")
			}
		})
	}
	started := make(chan struct{})
	release := make(chan struct{})
	store := testDeviceStore(t, func(w http.ResponseWriter, r *http.Request) { close(started); <-release })
	defer close(release)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := store.ensure(ctx, time.Now(), nil); done <- err }()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("unexpected cancellation result")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation did not interrupt the registration")
	}
}

func TestMasqueRegistrationResumeShareAndExport(t *testing.T) {
	peerPrivate, err := newMasqueKey()
	if err != nil {
		t.Fatal(err)
	}
	peer, _ := masquePublic(peerPrivate)
	der, _ := base64.StdEncoding.DecodeString(peer)
	cfg := exampleConfig(t, "")
	cfg.Peers[0].PublicKey = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	var posts, enrolls, enables atomic.Int32
	store := testDeviceStore(t, func(w http.ResponseWriter, r *http.Request) {
		var fields map[string]any
		json.NewDecoder(r.Body).Decode(&fields)
		if r.Method == http.MethodPost {
			posts.Add(1)
			io.WriteString(w, `{"id":"separate-masque-device","token":"test-credential","warp_enabled":false}`)
			return
		}
		if r.Method != http.MethodPatch || r.Header.Get("Authorization") != "Bearer test-credential" || r.URL.Path != "/reg/separate-masque-device" {
			t.Error("unexpected device request")
		}
		if fields["tunnel_type"] == "masque" {
			key, ok := fields["key"].(string)
			if _, err := masquePeerKey(key); !ok || err != nil || fields["key_type"] != "secp256r1" {
				t.Error("invalid enrollment")
			}
			if enrolls.Add(1) == 1 {
				w.WriteHeader(503)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"id": "separate-masque-device", "key": key, "tunnel_type": "masque", "key_type": "secp256r1", "config": cfg})
			return
		}
		if fields["warp_enabled"] != true {
			t.Error("invalid activation")
		}
		enables.Add(1)
		io.WriteString(w, `{"id":"separate-masque-device","warp_enabled":true}`)
	})
	ctx := context.Background()
	oldState, _ := newDeviceState()
	oldState.Config = exampleConfig(t, "127.0.0.1:2408")
	os.MkdirAll(filepath.Dir(store.path), 0700)
	if err := store.save(oldState); err != nil {
		t.Fatal(err)
	}
	old, _ := os.ReadFile(store.path)
	if _, err := store.forProtocol(masqueH3).ensure(ctx, time.Now(), nil); err == nil {
		t.Fatal("expected enrollment failure")
	}
	var private string
	for _, protocol := range []tunnelProtocol{masqueH2, masqueH3} {
		p, err := store.forProtocol(protocol).ensure(ctx, time.Now(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if p.protocol != protocol || p.masquePeer != peer || p.endpointPort != 443 || (private != "" && p.masquePrivate != private) {
			t.Fatal("wrong MASQUE profile or credentials")
		}
		if protocol == masqueH2 {
			for _, ep := range p.issuedEndpoints {
				if ep.Port() != 443 {
					t.Fatal("TCP profile inherited UDP fallback ports")
				}
			}
		}
		private = p.masquePrivate
		yaml := nodeYAML(p, "WARP", p.endpointHost, p.endpointPort)
		network := map[tunnelProtocol]string{masqueH2: "h2", masqueH3: "h3"}[protocol]
		if !bytes.Contains(yaml, []byte("type: masque")) || !bytes.Contains(yaml, []byte("network: "+network)) || bytes.Contains(yaml, []byte("allowed-ips")) || !bytes.Contains(yaml, []byte(private)) {
			t.Fatal("incorrect MASQUE YAML")
		}
		if bin := os.Getenv("TEST_MIHOMO"); bin != "" {
			path := filepath.Join(t.TempDir(), "masque.yaml")
			if err := saveFile(path, yaml); err != nil {
				t.Fatal(err)
			}
			if err := exec.Command(bin, "-t", "-d", filepath.Dir(path), "-f", path).Run(); err != nil {
				t.Fatalf("Mihomo rejected %s: %v", network, err)
			}
		}
	}
	current, _ := os.ReadFile(store.path)
	if !bytes.Equal(current, old) || posts.Load() != 1 || enrolls.Load() != 2 || enables.Load() != 1 {
		t.Fatal("lost original WireGuard device or repeated registration")
	}
}
