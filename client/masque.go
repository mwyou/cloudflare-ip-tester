package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"time"

	connectip "github.com/Diniboy1123/connect-ip-go"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/yosida95/uritemplate/v3"
	"golang.org/x/net/http2"
	"github.com/mwyou/cloudflare-ip-tester/client/internal/netstack"
)

const masqueSNI = "consumer-masque.cloudflareclient.com"
const masqueURI = "https://cloudflareaccess.com"

var connectURI = uritemplate.MustNew(masqueURI)

func masqueTLS(p *profile) (*tls.Config, error) {
	priv, err := decodeMasquePrivate(p.masquePrivate)
	if err != nil {
		return nil, err
	}
	pin, err := base64.StdEncoding.DecodeString(p.masquePeer)
	if err != nil || len(pin) == 0 {
		return nil, errors.New("缺少有效的 MASQUE 入口公钥")
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, priv.Public(), priv)
	if err != nil {
		return nil, err
	}
	alpn := http3.NextProtoH3
	if p.protocol == masqueH2 {
		alpn = http2.NextProtoTLS
	}
	return &tls.Config{
		ServerName: masqueSNI, NextProtos: []string{alpn}, MinVersion: tls.VersionTLS13,
		Certificates: []tls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: priv}},
		// WARP authenticates the gateway by its registration-issued SPKI.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if cs.NegotiatedProtocol != alpn {
				return errors.New("入口未协商所选 MASQUE 协议")
			}
			if len(cs.PeerCertificates) == 0 || !bytes.Equal(cs.PeerCertificates[0].RawSubjectPublicKeyInfo, pin) {
				return errors.New("入口证书与注册取得的对端公钥不匹配")
			}
			return nil
		},
	}, nil
}

// Dial the exact IP in the candidates box. The TLS name and CONNECT authority
// are protocol parameters, not addresses to resolve or send through an OS proxy.
func openMasqueH2TLS(ctx context.Context, ep netip.AddrPort, config *tls.Config) (*tls.Conn, error) {
	socket, err := new(net.Dialer).DialContext(ctx, "tcp", ep.String())
	if err != nil {
		return nil, &h2StageError{"TCP 连接", err}
	}
	conn := tls.Client(socket, config)
	if err := conn.HandshakeContext(ctx); err != nil {
		socket.Close()
		return nil, &h2StageError{"TLS 握手", err}
	}
	return conn, nil
}

type h2StageError struct {
	stage string
	cause error
}

func (e *h2StageError) Unwrap() error { return e.cause }

func (e *h2StageError) Error() string {
	var networkErr net.Error
	var socketErr *net.OpError
	switch {
	case errors.Is(e.cause, context.Canceled):
		return e.stage + "已取消"
	case errors.Is(e.cause, context.DeadlineExceeded) || errors.As(e.cause, &networkErr) && networkErr.Timeout():
		return e.stage + "超时"
	case errors.Is(e.cause, connResetError):
		return e.stage + "期间连接被重置"
	case errors.Is(e.cause, connRefusedError):
		return e.stage + "被拒绝"
	case errors.Is(e.cause, io.EOF) || errors.Is(e.cause, io.ErrUnexpectedEOF):
		return e.stage + "期间连接已关闭（EOF）"
	case errors.As(e.cause, &socketErr):
		return e.stage + "失败 · " + socketErr.Err.Error()
	default:
		return e.stage + "失败 · " + e.cause.Error()
	}
}

func dialMasqueH2(ctx context.Context, ep netip.AddrPort, config *tls.Config) (*connectip.Conn, func(), error) {
	raw, err := openMasqueH2TLS(ctx, ep, config)
	if err != nil {
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	cc, err := new(http2.Transport).NewClientConn(raw)
	if err != nil {
		stop()
		raw.Close()
		return nil, nil, &h2StageError{"HTTP/2 初始化", err}
	}
	client := &http.Client{Transport: cc, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	headers := http.Header{"Cf-Connect-Proto": {"cf-connect-ip"}, "Pq-Enabled": {"false"}, "User-Agent": {""}}
	tunnel, _, err := connectip.DialH2(ctx, client, connectURI, headers)
	if err != nil {
		stop()
		cc.Close()
		return nil, nil, &h2StageError{"HTTP/2 CONNECT 建隧道", err}
	}
	return tunnel, func() {
		stop()
		cc.Close()
		tunnel.Close()
	}, nil
}

func dialMasqueH3(ctx context.Context, ep netip.AddrPort, config *tls.Config) (*connectip.Conn, func(), error) {
	family := "udp4"
	if ep.Addr().Is6() {
		family = "udp6"
	}
	socket, err := net.ListenUDP(family, nil)
	if err != nil {
		return nil, nil, err
	}
	qt := &quic.Transport{Conn: socket, ConnectionIDLength: 20}
	params := &quic.Config{EnableDatagrams: true}
	if deadline, ok := ctx.Deadline(); ok {
		params.HandshakeIdleTimeout = max(time.Until(deadline), time.Nanosecond)
	}
	conn, err := qt.Dial(ctx, net.UDPAddrFromAddrPort(ep), config, params)
	if err != nil {
		qt.Close()
		socket.Close()
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return nil, nil, fmt.Errorf("UDP %d 的 QUIC 握手超时：%w", ep.Port(), err)
		}
		return nil, nil, fmt.Errorf("QUIC 握手失败：%w", err)
	}
	stop := context.AfterFunc(ctx, func() { conn.CloseWithError(0, "") })
	tr := &http3.Transport{EnableDatagrams: true, DisableCompression: true, AdditionalSettings: map[uint64]uint64{0x276: 1}}
	closeTransport := func() {
		stop()
		conn.CloseWithError(0, "")
		tr.Close()
		qt.Close()
		socket.Close()
	}
	tunnel, _, err := connectip.Dial(ctx, tr.NewClientConn(conn), connectURI, "cf-connect-ip", http.Header{"User-Agent": {""}}, true)
	if err != nil {
		closeTransport()
		return nil, nil, fmt.Errorf("QUIC 握手已完成，HTTP/3 建隧道失败：%w", err)
	}
	return tunnel, func() {
		closeTransport()
		tunnel.Close()
	}, nil
}

func withMasqueTunnel(ctx context.Context, p *profile, ep netip.AddrPort, request tunnelRequest) error {
	tlsConfig, err := masqueTLS(p)
	if err != nil {
		return err
	}
	dial := dialMasqueH3
	if p.protocol == masqueH2 {
		dial = dialMasqueH2
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	link, closeLink, err := dial(ctx, ep, tlsConfig)
	if err != nil {
		return fmt.Errorf("%s：%w", protocolNames[p.protocol], err)
	}
	var addresses []netip.Addr
	for _, local := range []netip.Prefix{p.v4, p.v6} {
		if local.IsValid() {
			addresses = append(addresses, local.Addr())
		}
	}
	dev, network, err := netstack.CreateNetTUN(addresses, p.dns, p.mtu)
	if err != nil {
		closeLink()
		return err
	}
	fromGateway, toGateway := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(fromGateway)
		for {
			packet, err := link.ReadPacketZeroCopy(true)
			if err == nil {
				_, err = dev.Write([][]byte{packet}, 0)
			}
			if err != nil {
				cancel(err)
				return
			}
		}
	}()
	go func() {
		defer close(toGateway)
		buf := make([]byte, p.mtu+1)
		sizes := make([]int, 1)
		for {
			_, err := dev.Read([][]byte{buf}, sizes, 1)
			if err == nil {
				var icmp []byte
				icmp, err = link.WritePacketBuffer(buf, 1, sizes[0])
				if err == nil && len(icmp) > 0 {
					_, err = dev.Write([][]byte{icmp}, 0)
				}
			}
			if err != nil {
				cancel(err)
				return
			}
		}
	}()
	err = request(ctx, network)
	if cause := context.Cause(ctx); err != nil && cause != nil {
		if p.protocol == masqueH2 {
			err = &h2StageError{"H2 隧道内请求", cause}
		} else {
			err = fmt.Errorf("MASQUE 隧道内请求失败：%w", cause)
		}
	}
	cancel(nil)
	closeLink()
	<-fromGateway
	dev.Close()
	<-toGateway
	return err
}
