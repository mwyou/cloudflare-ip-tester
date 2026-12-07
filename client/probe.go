package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"github.com/mwyou/cloudflare-ip-tester/client/internal/netstack"
)

type traceTarget struct {
	address netip.AddrPort
	host    string
	roots   *x509.CertPool // nil in production: verify against the Windows trust store.
}

func cloudflareTarget(p *profile) (traceTarget, error) {
	// A fixed destination keeps DNS out of the measurement. The outer endpoint
	// can use either address family, independently of the inner HTTPS request.
	for _, ip := range []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("2606:4700:4700::1111")} {
		if (ip.Is4() && !p.v4.IsValid()) || (ip.Is6() && !p.v6.IsValid()) {
			continue
		}
		for _, route := range p.routes {
			if route.Contains(ip) {
				return traceTarget{address: netip.AddrPortFrom(ip, 443), host: "one.one.one.one"}, nil
			}
		}
	}
	return traceTarget{}, errors.New("配置的 Address 和 AllowedIPs 需能将 1.1.1.1 或 2606:4700:4700::1111 送入隧道")
}

type sample struct {
	elapsed time.Duration
	rtt     time.Duration
	mode    string
	colo    string
}

func openTunnel(p *profile, endpoint netip.AddrPort) (*device.Device, *netstack.Net, error) {
	var addresses []netip.Addr
	for _, a := range []netip.Prefix{p.v4, p.v6} {
		if a.IsValid() {
			addresses = append(addresses, a.Addr())
		}
	}
	tun, network, err := netstack.CreateNetTUN(addresses, p.dns, p.mtu)
	if err != nil {
		return nil, nil, fmt.Errorf("创建应用内隧道失败：%w", err)
	}
	var bind conn.Bind = conn.NewStdNetBind()
	if p.reserved != ([3]byte{}) {
		bind = &reservedBind{Bind: bind, value: p.reserved}
	}
	dev := device.NewDevice(tun, bind, device.NewLogger(device.LogLevelSilent, ""))
	var cfg strings.Builder
	fmt.Fprintf(&cfg, "private_key=%x\npublic_key=%x\nendpoint=%s\n", p.privateKey, p.publicKey, endpoint)
	if p.presharedKey != (key{}) {
		fmt.Fprintf(&cfg, "preshared_key=%x\n", p.presharedKey)
	}
	fmt.Fprintf(&cfg, "persistent_keepalive_interval=%d\n", p.keepalive)
	for _, route := range p.routes {
		fmt.Fprintf(&cfg, "allowed_ip=%s\n", route)
	}
	if err := dev.IpcSet(cfg.String()); err != nil {
		dev.Close()
		return nil, nil, errors.New("WireGuard 未能加载配置，请核对密钥、地址和端口")
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		return nil, nil, fmt.Errorf("打开 UDP 套接字失败：%w", err)
	}
	return dev, network, nil
}

// Some WARP profiles specify a client ID in the three reserved header bytes.
// Keep that transport detail outside the WireGuard state machine.
type reservedBind struct {
	conn.Bind
	value [3]byte
}

func (b *reservedBind) Send(packets [][]byte, ep conn.Endpoint) error {
	for _, packet := range packets {
		if len(packet) >= 4 {
			copy(packet[1:4], b.value[:])
		}
	}
	err := b.Bind.Send(packets, ep)
	for _, packet := range packets {
		if len(packet) >= 4 {
			clear(packet[1:4])
		}
	}
	return err
}

func (b *reservedBind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	readers, port, err := b.Bind.Open(port)
	for i, read := range readers {
		readers[i] = func(packets [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
			n, err := read(packets, sizes, eps)
			for j := 0; j < n; j++ {
				if sizes[j] >= 4 {
					clear(packets[j][1:4])
				}
			}
			return n, err
		}
	}
	return readers, port, err
}

func probe(ctx context.Context, p *profile, endpoint netip.AddrPort, target traceTarget) (s sample, err error) {
	start := time.Now()
	err = withTunnel(ctx, p, endpoint, func(ctx context.Context, network *netstack.Net) error {
		var traceErr error
		s, traceErr = requestTrace(ctx, network, target)
		s.elapsed = time.Since(start)
		return traceErr
	})
	return s, err
}

type tunnelRequest func(context.Context, *netstack.Net) error

func withTunnel(ctx context.Context, p *profile, endpoint netip.AddrPort, request tunnelRequest) error {
	if p.protocol != wireGuard {
		return withMasqueTunnel(ctx, p, endpoint, request)
	}
	dev, network, err := openTunnel(p, endpoint)
	if err != nil {
		return err
	}
	defer dev.Close()
	err = request(ctx, network)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return ctx.Err()
		}
		if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
			state, _ := dev.IpcGet()
			for line := range strings.SplitSeq(state, "\n") {
				if stamp, ok := strings.CutPrefix(line, "last_handshake_time_sec="); ok && stamp != "0" {
					return errors.New("已握手，隧道内 HTTPS 请求超时")
				}
			}
			return errors.New("超时，未收到有效握手")
		}
		return err
	}
	return nil
}

func requestTrace(ctx context.Context, network *netstack.Net, target traceTarget) (sample, error) {
	raw, err := network.DialContextTCPAddrPort(ctx, target.address)
	if err != nil {
		return sample{}, fmt.Errorf("隧道内 TCP 连接失败：%w", err)
	}
	defer raw.Close()
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	if deadline, ok := ctx.Deadline(); ok {
		raw.SetDeadline(deadline)
	}
	secure := tls.Client(raw, &tls.Config{
		ServerName: target.host, RootCAs: target.roots, MinVersion: tls.VersionTLS12,
	})
	if err := secure.HandshakeContext(ctx); err != nil {
		return sample{}, fmt.Errorf("TLS 验证失败：%w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+target.host+"/cdn-cgi/trace", nil)
	if err != nil {
		return sample{}, err
	}
	req.Close = true
	req.Header.Set("User-Agent", "WarpEndpoint/1.0")
	reqStart := time.Now()
	if err := req.Write(secure); err != nil {
		return sample{}, fmt.Errorf("发送 HTTPS 请求失败：%w", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(secure), req)
	if err != nil {
		return sample{}, fmt.Errorf("接收 HTTPS 响应失败：%w", err)
	}
	rtt := time.Since(reqStart)
	// Close the socket first so an oversized response cannot cause Body.Close
	// to drain data beyond the trace read limit.
	defer func() { raw.Close(); resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return sample{}, fmt.Errorf("验证页面返回 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8193))
	if err != nil {
		return sample{}, fmt.Errorf("读取验证结果失败：%w", err)
	}
	if len(body) > 8192 {
		return sample{}, errors.New("验证页面超出预期大小")
	}
	var s sample
	for line := range strings.SplitSeq(string(body), "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch k {
		case "warp":
			s.mode = v
		case "colo":
			s.colo = v
		}
	}
	s.rtt = rtt
	switch s.mode {
	case "on", "plus":
		return s, nil
	case "off":
		return sample{}, errors.New("Cloudflare 返回 warp=off")
	default:
		return sample{}, errors.New("验证页面缺少有效的 WARP 状态")
	}
}
