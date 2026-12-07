package main

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"github.com/mwyou/cloudflare-ip-tester/client/internal/netstack"
)

func newTestKey(t *testing.T) *ecdh.PrivateKey {
	t.Helper()
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestProfileAndNode(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString
	priv, pub := b64(newTestKey(t).Bytes()), b64(newTestKey(t).PublicKey().Bytes())
	psk := b64(newTestKey(t).Bytes())
	input := "[Interface]\nPrivateKey = " + priv + "\nAddress = 172.16.0.2/32, 2001:db8::2/128\nDNS = 1.1.1.1, 2606:4700:4700::1111\nMTU = 1280\n[Peer]\nPublicKey = " + pub + "\nPresharedKey = " + psk + "\nEndpoint = engage.cloudflareclient.com:2408\nAllowedIPs = 0.0.0.0/0\nAllowedIPs = ::/0\nPersistentKeepalive = 25\nReserved = 1, 2, 3\n"
	dir := t.TempDir()
	path := filepath.Join(dir, "wgcf-profile.conf")
	if err := os.WriteFile(path, []byte("\ufeff"+strings.ReplaceAll(input, "\n", "\r\n")), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := readProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.reserved != [3]byte{1, 2, 3} || p.keepalive != 25 || len(p.dns) != 2 || len(p.routes) != 2 {
		t.Fatal("lost a configured field")
	}
	ep := netip.MustParseAddrPort("[2001:db8::1]:4500")
	r := result{candidate: candidate{endpoint: ep}}
	if _, err := exportNode(p, r, defaultName); err == nil {
		t.Fatal("unverified endpoint is exportable")
	}
	r.times, r.attempts = []time.Duration{time.Second}, 1
	yaml, err := exportNode(p, r, defaultName)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{priv, pub, psk, "2001:db8::2/128", "172.16.0.2/32", "server: \"2001:db8::1\"", "port: 4500", "2606:4700:4700::1111", "reserved: [1, 2, 3]", "persistent-keepalive: 25"} {
		if !strings.Contains(string(yaml), expected) {
			t.Fatal("missing exported value")
		}
	}
	if strings.Count(string(yaml), "remote-dns-resolve") != 1 {
		t.Fatal("incorrect number of DNS settings")
	}
	if err := saveFile(filepath.Join(dir, "node.yaml"), yaml); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		strings.Replace(input, priv, priv[:16], 1),
		strings.Replace(input, "2001:db8::2/128", "2606:4700:57f/128", 1),
		input + "[Peer]\n", strings.Replace(input, ":2408", ":0", 1),
	} {
		if _, err := parseProfile(strings.NewReader(invalid)); err == nil {
			t.Fatal("accepted invalid profile")
		} else if strings.Contains(err.Error(), priv[:16]) {
			t.Fatal("error discloses key material")
		}
	}
	for _, tc := range []struct {
		name string
		v4   bool
		v6   bool
	}{
		{"dual", true, true}, {"v4", true, false}, {"v6", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := *p
			if !tc.v4 {
				cfg.v4 = netip.Prefix{}
			}
			if !tc.v6 {
				cfg.v6 = netip.Prefix{}
			}
			target, err := cloudflareTarget(&cfg)
			if err != nil || target.address.Addr().Is4() != tc.v4 {
				t.Fatal("wrong trace address family")
			}
			if mihomo := os.Getenv("TEST_MIHOMO"); mihomo != "" {
				data, err := exportNode(&cfg, r, defaultName)
				if err != nil {
					t.Fatal(err)
				}
				node := filepath.Join(dir, "node.yaml")
				if err := saveFile(node, data); err != nil {
					t.Fatal(err)
				}
				if output, err := exec.Command(mihomo, "-t", "-d", dir, "-f", node).CombinedOutput(); err != nil {
					msg := strings.NewReplacer(priv, "[private]", psk, "[psk]").Replace(string(output))
					t.Fatalf("Mihomo config check: %v: %s", err, msg)
				}
			}
		})
	}
}

func TestCandidatesRankingAndStop(t *testing.T) {
	const a = "162.159.192.1:2408"
	const b = "[2606:4700:100::1]:500"
	entries, err := parseCandidates(a + "\r\n" + b + "\n" + a)
	if err != nil || len(entries) != 2 {
		t.Fatal("candidate parsing or deduplication")
	}
	if _, err := parseCandidates("0.0.0.0:0"); err == nil {
		t.Fatal("bad candidate accepted")
	}
	cs, err := resolveCandidates(context.Background(), &profile{endpointHost: "162.159.192.1", endpointPort: 2408}, entries)
	if err != nil || len(cs) != 2 || !cs[0].original || cs[1].original {
		t.Fatal("original endpoint lost or duplicated")
	}
	var order []netip.AddrPort
	var completed []result
	measure(context.Background(), cs, 3, time.Second, func(ctx context.Context, ep netip.AddrPort) (sample, error) {
		order = append(order, ep)
		if len(order) == 2 {
			return sample{}, errors.New("timeout")
		}
		d := time.Millisecond
		if ep == cs[0].endpoint {
			d = time.Duration(len(order)) * time.Second
		}
		return sample{mode: "on", elapsed: d}, nil
	}, nil, func(s progress) {
		if s.result != nil && s.round == 3 {
			completed = append(completed, *s.result)
		}
	})
	rank(completed, sortReliability)
	if len(order) != 6 || !slices.Equal(order[:2], order[2:4]) || !slices.Equal(order[:2], order[4:]) ||
		completed[0].endpoint.String() != a || completed[0].median() != 3*time.Second || len(completed[1].times) != 2 {
		t.Fatal("ranking or trial order is incorrect")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	count := 0
	measure(ctx, cs, 3, time.Second, func(context.Context, netip.AddrPort) (sample, error) {
		cancel()
		return sample{}, context.Canceled
	}, nil, func(s progress) {
		if s.result != nil {
			count++
		}
	})
	if count != 0 {
		t.Fatal("canceled trial counted")
	}
}

func TestAppendPoolExhaustion(t *testing.T) {
	for _, protocol := range []tunnelProtocol{wireGuard, masqueH3, masqueH2} {
		all := libraryEndpoints(protocol, wantIPv4, nil, nil, latencyRanking{})
		var ranked latencyRanking
		for i, ep := range all {
			ranked[0] = append(ranked[0], latencyRow{endpoint: ep, rtt: time.Duration(i) * time.Millisecond})
		}
		for _, missing := range []int{7, 2, 0} {
			available := all[len(all)-missing:]
			added := ranked.next(wantIPv4, 4, all[:len(all)-missing])
			seen := make(map[netip.AddrPort]bool)
			for _, ep := range added {
				if seen[ep] || !slices.Contains(available, ep) {
					t.Fatal("duplicate or out-of-pool candidate")
				}
				seen[ep] = true
			}
			if len(added) != min(4, missing) {
				t.Fatalf("wrong append count: %d", len(added))
			}
		}
	}
}

// A real UDP WireGuard peer and an HTTPS server inside its private network.
// No host listener can serve the inner test address.
func TestWireGuardHTTPS(t *testing.T) {
	for _, mode := range []string{"on", "plus", "off", "missing", "untrusted"} {
		t.Run(mode, func(t *testing.T) {
			client, server := newTestKey(t), newTestKey(t)
			clientIP, serverIP := netip.MustParseAddr("10.73.0.2"), netip.MustParseAddr("10.73.0.1")
			outerIP := netip.MustParseAddr("127.0.0.1")
			if mode == "plus" {
				clientIP, serverIP = netip.MustParseAddr("fd73::2"), netip.MustParseAddr("fd73::1")
				outerIP = netip.IPv6Loopback()
			}
			tun, network, err := netstack.CreateNetTUN([]netip.Addr{serverIP}, nil, 1280)
			if err != nil {
				t.Fatal(err)
			}
			p := &profile{privateKey: key(client.Bytes()), publicKey: key(server.PublicKey().Bytes()), mtu: 1280,
				presharedKey: key(newTestKey(t).Bytes()), routes: []netip.Prefix{netip.PrefixFrom(serverIP, serverIP.BitLen())}}
			var bind conn.Bind = conn.NewStdNetBind()
			if mode == "plus" {
				p.v6 = netip.PrefixFrom(clientIP, 128)
				p.reserved = [3]byte{178, 5, 9}
				bind = &reservedBind{Bind: bind, value: p.reserved}
			} else {
				p.v4 = netip.PrefixFrom(clientIP, 32)
			}
			dev := device.NewDevice(tun, bind, device.NewLogger(device.LogLevelSilent, ""))
			defer dev.Close()
			cfg := fmt.Sprintf("private_key=%x\nlisten_port=0\npublic_key=%x\npreshared_key=%x\nallowed_ip=%s/%d\n",
				server.Bytes(), client.PublicKey().Bytes(), p.presharedKey, clientIP, clientIP.BitLen())
			if err := dev.IpcSet(cfg); err != nil {
				t.Fatal("could not configure test peer")
			}
			if err := dev.Up(); err != nil {
				t.Fatal(err)
			}
			state, err := dev.IpcGet()
			if err != nil {
				t.Fatal(err)
			}
			var udpPort uint16
			for line := range strings.SplitSeq(state, "\n") {
				if v, ok := strings.CutPrefix(line, "listen_port="); ok {
					fmt.Sscan(v, &udpPort)
				}
			}
			if udpPort == 0 {
				t.Fatal("test UDP listener has no port")
			}
			addr := netip.AddrPortFrom(serverIP, 443)
			listener, err := network.ListenTCPAddrPort(addr)
			if err != nil {
				t.Fatal(err)
			}
			cert, roots := testCertificate(t)
			serverTLS := tls.NewListener(listener, &tls.Config{Certificates: []tls.Certificate{cert}})
			web := &http.Server{
				ErrorLog: log.New(io.Discard, "", 0),
				Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if req.URL.Path != "/cdn-cgi/trace" || req.Host != "trace.test" {
						http.NotFound(w, req)
						return
					}
					if mode == "missing" {
						fmt.Fprintln(w, "colo=TST")
					} else {
						fmt.Fprintf(w, "warp=%s\ncolo=TST\n", mode)
					}
				}),
			}
			done := make(chan struct{})
			go func() { web.Serve(serverTLS); close(done) }()
			defer func() { web.Close(); <-done }()
			if mode == "untrusted" {
				roots = x509.NewCertPool()
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			s, err := probe(ctx, p, netip.AddrPortFrom(outerIP, udpPort), traceTarget{addr, "trace.test", roots})
			if mode == "on" || mode == "plus" {
				if err != nil || s.mode != mode || s.colo != "TST" || s.elapsed <= 0 {
					t.Fatalf("authenticated tunnel HTTPS failed: %v", err)
				}
			} else if err == nil {
				t.Fatal("unverified trace accepted")
			} else if mode == "untrusted" && !strings.Contains(err.Error(), "TLS") {
				t.Fatalf("expected a certificate error, got %v", err)
			} else if mode == "off" && !strings.Contains(err.Error(), "warp=off") {
				t.Fatalf("expected negative trace, got %v", err)
			}
		})
	}
}

func testCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"trace.test"},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:   time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, k.Public(), k)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, roots
}

func TestDownloadRequiresFullPayload(t *testing.T) {
	address := netip.MustParseAddrPort("127.0.0.1:443")
	tun, network, err := netstack.CreateNetTUN([]netip.Addr{address.Addr()}, nil, 1280)
	if err != nil {
		t.Fatal(err)
	}
	defer tun.Close()
	listener, err := network.ListenTCPAddrPort(address)
	if err != nil {
		t.Fatal(err)
	}
	cert, roots := testCertificate(t)
	body := make([]byte, speedPayloadBytes+1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/full":
			w.Write(body[:speedPayloadBytes])
		case "/short":
			w.Write(body[:speedPayloadBytes-1])
		case "/oversized":
			w.Write(body)
		case "/redirect":
			http.Redirect(w, r, "/full", http.StatusFound)
		default:
			http.Error(w, "rate limited", http.StatusTooManyRequests)
		}
	})}
	go server.Serve(tls.NewListener(listener, &tls.Config{Certificates: []tls.Certificate{cert}}))
	defer server.Close()
	for _, path := range []string{"/full", "/short", "/oversized", "/redirect", "/error"} {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		rate, err := downloadRate(ctx, network, "https://"+address.String()+path, roots)
		cancel()
		if path == "/full" {
			if err != nil || rate <= 0 {
				t.Fatalf("full sample: %v, rate %g", err, rate)
			}
		} else if err == nil || rate != 0 {
			t.Fatalf("accepted %s as a complete download", path)
		}
	}
}

func TestBlackholeTimeoutAndCancel(t *testing.T) {
	sink, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	ep := sink.LocalAddr().(*net.UDPAddr).AddrPort()
	p := &profile{privateKey: key(newTestKey(t).Bytes()), publicKey: key(newTestKey(t).PublicKey().Bytes()),
		v4: netip.MustParsePrefix("172.16.0.2/32"), routes: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}, mtu: 1280}
	target, err := cloudflareTarget(p)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 220*time.Millisecond)
	defer cancel()
	if _, err := probe(ctx, p, ep, target); err == nil || !strings.Contains(err.Error(), "未收到有效握手") {
		t.Fatalf("timeout diagnostic: %v", err)
	}
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	timer := time.AfterFunc(120*time.Millisecond, stop)
	defer timer.Stop()
	start := time.Now()
	if _, err := probe(ctx, p, ep, target); !errors.Is(err, context.Canceled) || time.Since(start) >= 2*time.Second {
		t.Fatalf("cancellation did not interrupt the blocked tunnel: %v", err)
	}
}
