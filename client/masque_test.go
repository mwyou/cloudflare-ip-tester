package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	connectip "github.com/Diniboy1123/connect-ip-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/quic-go/quic-go/quicvarint"
	"golang.org/x/sys/windows"
	"github.com/mwyou/cloudflare-ip-tester/client/internal/netstack"
)

// Both gateway transports terminate on loopback. The HTTPS origin exists only
// inside the peer's IP stack, so a direct request cannot produce a passing row.
func TestMasqueTunnelHTTPS(t *testing.T) {
	for _, protocol := range []tunnelProtocol{masqueH2, masqueH3} {
		t.Run(protocolNames[protocol], func(t *testing.T) {
			priv, err := newMasqueKey()
			if err != nil {
				t.Fatal(err)
			}
			clientPub, _ := masquePublic(priv)
			gateway, _ := testCertificate(t)
			leaf, _ := x509.ParseCertificate(gateway.Certificate[0])
			p := &profile{protocol: protocol, masquePrivate: priv, masquePeer: base64.StdEncoding.EncodeToString(leaf.RawSubjectPublicKeyInfo), v4: netip.MustParsePrefix("10.72.0.2/32"), mtu: 1280}
			serverIP := netip.MustParseAddr("10.72.0.1")
			dev, network, err := netstack.CreateNetTUN([]netip.Addr{serverIP}, nil, p.mtu)
			if err != nil {
				t.Fatal(err)
			}
			addr := netip.AddrPortFrom(serverIP, 443)
			listener, err := network.ListenTCPAddrPort(addr)
			if err != nil {
				t.Fatal(err)
			}
			cert, roots := testCertificate(t)
			web := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/cdn-cgi/trace" || r.Host != "trace.test" {
					http.NotFound(w, r)
					return
				}
				io.WriteString(w, "warp=on\ncolo=TST\n")
			})}
			go web.Serve(tls.NewListener(listener, &tls.Config{Certificates: []tls.Certificate{cert}}))
			defer web.Close()
			inboundDone := make(chan struct{})
			handlerDone := make(chan struct{})
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.TLS == nil || r.TLS.ServerName != masqueSNI || len(r.TLS.PeerCertificates) != 1 || base64.StdEncoding.EncodeToString(r.TLS.PeerCertificates[0].RawSubjectPublicKeyInfo) != clientPub {
					t.Error("client did not authenticate with the selected MASQUE identity")
					http.Error(w, "bad identity", 403)
					return
				}
				defer close(handlerDone)
				var read func() ([]byte, error)
				var write func([]byte) error
				if protocol == masqueH3 {
					req, err := connectip.ParseRequest(r, connectURI, "cf-connect-ip")
					if err != nil {
						t.Error(err)
						return
					}
					link, err := new(connectip.Proxy).Proxy(w, req)
					if err != nil {
						t.Error(err)
						return
					}
					defer link.Close()
					read = func() ([]byte, error) { return link.ReadPacketZeroCopy(true) }
					write = func(b []byte) error { _, err := link.WritePacket(b); return err }
				} else {
					if r.ProtoMajor != 2 || r.Method != http.MethodConnect || r.Host != "cloudflareaccess.com:443" || r.Header.Get("Cf-Connect-Proto") != "cf-connect-ip" {
						t.Error("incorrect HTTP/2 CONNECT request")
					}
					w.WriteHeader(200)
					w.(http.Flusher).Flush()
					reader := bufio.NewReader(r.Body)
					read = func() ([]byte, error) {
						kind, err := quicvarint.Read(reader)
						if err != nil {
							return nil, err
						}
						length, err := quicvarint.Read(reader)
						if err != nil {
							return nil, err
						}
						if kind != 0 || length > 65535 {
							return nil, fmt.Errorf("unexpected capsule")
						}
						b := make([]byte, length)
						_, err = io.ReadFull(reader, b)
						return b, err
					}
					write = func(b []byte) error {
						frame := append(quicvarint.Append([]byte{0}, uint64(len(b))), b...)
						_, err := w.Write(frame)
						if err == nil {
							w.(http.Flusher).Flush()
						}
						return err
					}
				}
				go func() {
					defer close(inboundDone)
					for {
						b, err := read()
						if err != nil {
							return
						}
						if _, err := dev.Write([][]byte{b}, 0); err != nil {
							return
						}
					}
				}()
				buf := make([]byte, p.mtu)
				size := make([]int, 1)
				for {
					if _, err := dev.Read([][]byte{buf}, size, 0); err != nil {
						return
					}
					if err := write(bytes.Clone(buf[:size[0]])); err != nil {
						return
					}
				}
			})
			gatewayTLS := &tls.Config{Certificates: []tls.Certificate{gateway}, ClientAuth: tls.RequireAnyClientCert}
			var ep netip.AddrPort
			if protocol == masqueH2 {
				srv := httptest.NewUnstartedServer(handler)
				srv.EnableHTTP2 = true
				srv.TLS = gatewayTLS
				srv.StartTLS()
				ep = srv.Listener.Addr().(*net.TCPAddr).AddrPort()
				defer srv.Close()
			} else {
				sock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
				if err != nil {
					t.Fatal(err)
				}
				ep = sock.LocalAddr().(*net.UDPAddr).AddrPort()
				srv := &http3.Server{TLSConfig: http3.ConfigureTLSConfig(gatewayTLS), Handler: handler, EnableDatagrams: true}
				go srv.Serve(sock)
				defer srv.Close()
				defer sock.Close()
			}
			target := traceTarget{address: addr, host: "trace.test", roots: roots}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			s, err := probe(ctx, p, ep, target)
			cancel()
			web.Close()
			select {
			case <-inboundDone:
			case <-time.After(time.Second):
				t.Error("gateway did not finish reading the tunnel")
			}
			dev.Close()
			if err != nil || s.mode != "on" || s.colo != "TST" || s.elapsed <= 0 {
				t.Fatalf("in-tunnel check failed: %v", err)
			}
			<-handlerDone
			p.masquePeer = clientPub
			ctx, cancel = context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if _, err := probe(ctx, p, ep, target); err == nil || !strings.Contains(err.Error(), "公钥不匹配") {
				t.Fatalf("wrong peer pin result: %v", err)
			} else if protocol == masqueH2 && !strings.Contains(err.Error(), "TLS 握手") {
				t.Fatalf("peer pin failure lost its H2 stage: %v", err)
			}
		})
	}
}

func TestH2FailureStage(t *testing.T) {
	for _, tc := range []struct {
		stage string
		cause error
		want  string
	}{
		{"TCP 连接", context.DeadlineExceeded, "TCP 连接超时"},
		{"TLS 握手", &net.OpError{Op: "read", Net: "tcp", Err: windows.WSAECONNRESET}, "TLS 握手期间连接被重置"},
		{"HTTP/2 CONNECT 建隧道", io.EOF, "HTTP/2 CONNECT 建隧道期间连接已关闭（EOF）"},
		{"H2 隧道内请求", context.DeadlineExceeded, "H2 隧道内请求超时"},
	} {
		err := &h2StageError{tc.stage, tc.cause}
		if err.Error() != tc.want || !errors.Is(err, tc.cause) {
			t.Fatalf("stage = %v, want %s with the original cause", err, tc.want)
		}
	}
}
