package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"time"

	"github.com/mwyou/cloudflare-ip-tester/client/internal/netstack"
)

const speedPayloadBytes = 1 << 20
const speedURL = "https://speed.cloudflare.com/__down?bytes=1048576"

func measureDownload(ctx context.Context, p *profile, ep netip.AddrPort) (float64, error) {
	var mbps float64
	err := withTunnel(ctx, p, ep, func(ctx context.Context, network *netstack.Net) error {
		var err error
		mbps, err = downloadRate(ctx, network, speedURL, nil)
		return err
	})
	return mbps, err
}

// DNS and TCP both use the selected tunnel. Time the request and its complete
// uncompressed response after TLS setup. Redirects and partial bodies cannot pass.
func downloadRate(ctx context.Context, network *netstack.Net, url string, roots *x509.CertPool) (float64, error) {
	transport := &http.Transport{
		DialContext: network.DialContext, DisableCompression: true, DisableKeepAlives: true,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	// GotConn runs after the TLS handshake and before the HTTP request.
	connected := make(chan time.Time, 1)
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) {
		select {
		case connected <- time.Now():
		default:
		}
	}}
	res, err := client.Do(req.WithContext(httptrace.WithClientTrace(ctx, trace)))
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("下载服务返回 HTTP %d", res.StatusCode)
	}
	if enc := res.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
		return 0, fmt.Errorf("下载响应编码为 %s", enc)
	}
	start := <-connected
	n, err := io.Copy(io.Discard, io.LimitReader(res.Body, speedPayloadBytes+1))
	elapsed := time.Since(start)
	if err != nil {
		return 0, err
	}
	if n != speedPayloadBytes || elapsed <= 0 {
		return 0, fmt.Errorf("下载长度异常，收到 %d / %d 字节", n, speedPayloadBytes)
	}
	return float64(n) * 8 / elapsed.Seconds() / 1e6, nil
}
