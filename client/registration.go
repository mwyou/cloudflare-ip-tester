package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const registrationURL = "https://api.cloudflareclient.com/v0a5641/reg"
const termsURL = "https://www.cloudflare.com/application/terms/"

type registrationAPI struct {
	url       string
	client    *http.Client
	osVersion string
}

type warpEndpoint struct {
	Host  string
	V4    string
	V6    string
	Ports []int
}

type issuedConfig struct {
	ClientID  string `json:"client_id"`
	Interface struct {
		Addresses struct{ V4, V6 string }
	}
	Peers []struct {
		PublicKey string `json:"public_key"`
		Endpoint  warpEndpoint
	}
}

type deviceReply struct {
	ID          string
	Token       string
	Key         string
	TunnelType  string `json:"tunnel_type"`
	KeyType     string `json:"key_type"`
	WarpEnabled *bool  `json:"warp_enabled"`
	Config      *issuedConfig
}

type deviceState struct {
	PrivateKey    string        `json:"private_key"`
	MasquePrivate string        `json:"masque_private,omitempty"`
	NeedsEnroll   bool          `json:"needs_enroll,omitempty"`
	ID            string        `json:"id,omitempty"`
	Token         string        `json:"token,omitempty"`
	Config        *issuedConfig `json:"config,omitempty"`
	NeedsEnable   bool          `json:"needs_enable,omitempty"`
}

func (s *deviceState) hasRegistration() bool {
	return s != nil && (s.ID != "" || s.Token != "" || s.Config != nil)
}

func newMasqueKey() (string, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	der, err := x509.MarshalECPrivateKey(priv)
	return base64.StdEncoding.EncodeToString(der), err
}

func decodeMasquePrivate(value string) (*ecdsa.PrivateKey, error) {
	der, err := base64.StdEncoding.DecodeString(value)
	if err == nil {
		if k, err := x509.ParseECPrivateKey(der); err == nil && k.Curve == elliptic.P256() {
			return k, nil
		}
	}
	return nil, errors.New("本机 MASQUE 私钥无效")
}

func masquePublic(value string) (string, error) {
	priv, err := decodeMasquePrivate(value)
	if err != nil {
		return "", err
	}
	der, err := x509.MarshalPKIXPublicKey(priv.Public())
	return base64.StdEncoding.EncodeToString(der), err
}

func masquePeerKey(value string) (string, error) {
	value = strings.TrimSpace(value)
	if block, _ := pem.Decode([]byte(value)); block != nil && block.Type == "PUBLIC KEY" {
		value = base64.StdEncoding.EncodeToString(block.Bytes)
	}
	der, err := base64.StdEncoding.DecodeString(value)
	if err == nil {
		k, _ := x509.ParsePKIXPublicKey(der)
		if pub, ok := k.(*ecdsa.PublicKey); ok && pub.Curve == elliptic.P256() {
			return base64.StdEncoding.EncodeToString(der), nil
		}
	}
	return "", errors.New("Cloudflare 返回的 MASQUE 对端公钥无效")
}

func newDeviceState() (*deviceState, error) {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("生成 WireGuard 密钥失败：%w", err)
	}
	// Save the canonical WireGuard representation of the X25519 scalar.
	raw := k.Bytes()
	raw[0] &= 248
	raw[31] &= 127
	raw[31] |= 64
	return &deviceState{PrivateKey: base64.StdEncoding.EncodeToString(raw)}, nil
}

func (s *deviceState) publicKey() (string, error) {
	raw, err := parseKey(s.PrivateKey)
	if err != nil || raw == (key{}) {
		return "", errors.New("本地设备私钥无效")
	}
	k, err := ecdh.X25519().NewPrivateKey(raw[:])
	if err != nil {
		return "", errors.New("本地设备私钥无效")
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

func (api registrationAPI) register(ctx context.Context, public string, accepted time.Time) (*deviceReply, error) {
	payload := map[string]string{
		"key": public, "key_type": "curve25519", "tunnel_type": "wireguard",
		"tos": accepted.UTC().Format(time.RFC3339Nano), "locale": "zh_CN",
		"type": "Windows", "model": "PC", "os_version": api.osVersion,
		"fcm_token": "", "install_id": "", "serial_number": "",
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return api.request(ctx, http.MethodPost, api.url, bytes.NewReader(encoded), "", public, wireGuard)
}

func (api registrationAPI) deviceRequest(ctx context.Context, s *deviceState, public, method string, body io.Reader, protocol tunnelProtocol) (*deviceReply, error) {
	target, err := api.deviceURL(s)
	if err != nil {
		return nil, err
	}
	reply, err := api.request(ctx, method, target, body, s.Token, public, protocol)
	if err == nil && reply.ID != s.ID {
		return nil, errors.New("Cloudflare 返回的设备 ID 与已注册设备不一致")
	}
	return reply, err
}

func (api registrationAPI) deviceURL(s *deviceState) (string, error) {
	if s.Token == "" || s.ID == "" || s.ID == "." || s.ID == ".." || strings.ContainsAny(s.ID, "/\\") {
		return "", errors.New("本机记录缺少可用的设备管理凭据")
	}
	return api.url + "/" + url.PathEscape(s.ID), nil
}

func (api registrationAPI) send(ctx context.Context, method, target string, body io.Reader, token string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "WarpEndpoint/1.1 (Windows)")
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := api.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("连接 Cloudflare 设备服务失败：%w", err)
	}
	return resp, nil
}

func (api registrationAPI) request(ctx context.Context, method, target string, body io.Reader, token, public string, protocol tunnelProtocol) (*deviceReply, error) {
	resp, err := api.send(ctx, method, target, body, token)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		if delay, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && delay > 0 {
			return nil, fmt.Errorf("Cloudflare 限制注册频率（HTTP 429），请在 %d 秒后再试", delay)
		}
		return nil, errors.New("Cloudflare 限制注册频率（HTTP 429），请稍后再试")
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return nil, fmt.Errorf("Cloudflare 未接受设备请求（HTTP %d）", resp.StatusCode)
	}
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("读取签发结果失败：%w", err)
	}
	var envelope struct {
		Success *bool
		Result  json.RawMessage
	}
	if len(data) > limit || json.Unmarshal(data, &envelope) != nil {
		return nil, errors.New("Cloudflare 返回了无法读取的签发结果")
	}
	if envelope.Success != nil && !*envelope.Success {
		return nil, errors.New("Cloudflare 未批准这次设备请求")
	}
	if len(envelope.Result) > 0 {
		data = envelope.Result
	}
	var reply deviceReply
	if err := json.Unmarshal(data, &reply); err != nil || reply.ID == "" {
		return nil, errors.New("Cloudflare 响应缺少有效的设备记录")
	}
	if reply.Key != "" && reply.Key != public {
		return nil, errors.New("Cloudflare 返回的设备公钥与本机不一致")
	}
	tunnel, keyType := "wireguard", "curve25519"
	if protocol != wireGuard {
		tunnel, keyType = "masque", "secp256r1"
	}
	if (reply.TunnelType != "" && !strings.EqualFold(reply.TunnelType, tunnel)) ||
		(reply.KeyType != "" && !strings.EqualFold(reply.KeyType, keyType)) {
		return nil, fmt.Errorf("Cloudflare 返回的协议或密钥类型与请求的 %s 不一致", tunnel)
	}
	return &reply, nil
}

func (api registrationAPI) deleteRegistration(ctx context.Context, s *deviceState) error {
	target, err := api.deviceURL(s)
	if err != nil {
		return err
	}
	resp, err := api.send(ctx, http.MethodDelete, target, nil, s.Token)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNoContent:
		return nil
	case http.StatusOK:
		const limit = 1 << 20
		body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil || len(body) > limit {
			return errors.New("无法读取 Cloudflare 的注销结果")
		}
		raw := bytes.TrimSpace(body)
		if len(raw) == 0 || bytes.Equal(raw, []byte("true")) {
			return nil
		}
		var result struct {
			Success *bool
			Errors  []json.RawMessage
		}
		if json.Unmarshal(raw, &result) == nil && len(result.Errors) == 0 && result.Success != nil && *result.Success {
			return nil
		}
		if !bytes.Equal(raw, []byte("{}")) && !bytes.Equal(raw, []byte("null")) {
			return errors.New("Cloudflare 未确认注销这台设备")
		}
		fallthrough
	case http.StatusNotFound, http.StatusGone:
		// Confirm an ambiguous response, or a retry after a lost DELETE response.
		check, err := api.send(ctx, http.MethodGet, target, nil, s.Token)
		if err != nil {
			return err
		}
		defer check.Body.Close()
		var missing struct{ Errors []json.RawMessage }
		if (check.StatusCode == http.StatusNotFound || check.StatusCode == http.StatusGone) &&
			json.NewDecoder(io.LimitReader(check.Body, 1<<20)).Decode(&missing) == nil && len(missing.Errors) > 0 {
			return nil
		}
	}
	return fmt.Errorf("Cloudflare 未确认注销（HTTP %d）", resp.StatusCode)
}

func (ep warpEndpoint) address(port int) (string, uint16, error) {
	if len(ep.Ports) > 0 {
		port = ep.Ports[0]
	}
	for _, entry := range []string{ep.Host, ep.V4, ep.V6} {
		if entry == "" {
			continue
		}
		host, chosenPort := entry, port
		if h, p, err := net.SplitHostPort(entry); err == nil {
			host = h
			if p != "0" { // Some responses use :0 with a separate ports list.
				chosenPort, err = strconv.Atoi(p)
				if err != nil {
					continue
				}
			}
		} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
			host = host[1 : len(host)-1]
		}
		if validHost(host) && chosenPort > 0 && chosenPort <= 65535 {
			return host, uint16(chosenPort), nil
		}
	}
	return "", 0, errors.New("Cloudflare 未返回有效的入口地址")
}

func (ep warpEndpoint) ipEndpoints(defaultPort uint16) []netip.AddrPort {
	var out []netip.AddrPort
	for _, value := range []string{ep.V4, ep.V6} {
		host, port := value, int(defaultPort)
		if address, err := netip.ParseAddrPort(value); err == nil {
			host = address.Addr().String()
			if address.Port() != 0 {
				port = int(address.Port())
			}
		}
		ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
		if err != nil || !ip.IsGlobalUnicast() || ip.Zone() != "" {
			continue
		}
		for _, n := range append([]int{port}, ep.Ports...) {
			if n > 0 && n <= 65535 {
				addr := netip.AddrPortFrom(ip.Unmap(), uint16(n))
				if !slices.Contains(out, addr) {
					out = append(out, addr)
				}
			}
		}
	}
	return out
}

func (s *deviceState) profile(protocol tunnelProtocol) (*profile, error) {
	cfg := s.Config
	if cfg == nil || len(cfg.Peers) == 0 {
		return nil, errors.New("Cloudflare 尚未返回对端配置")
	}
	p := &profile{protocol: protocol, mtu: 1280}
	peer := cfg.Peers[0]
	ep := peer.Endpoint
	defaultPort := 2408
	var err error
	if protocol == wireGuard {
		p.keepalive = 25
		if p.privateKey, err = parseKey(s.PrivateKey); err != nil || p.privateKey == (key{}) {
			return nil, errors.New("本地 WireGuard 私钥无效")
		}
		if p.publicKey, err = parseKey(peer.PublicKey); err != nil || p.publicKey == (key{}) {
			return nil, errors.New("Cloudflare 返回的 WireGuard 对端公钥无效")
		}
	} else {
		if _, err := decodeMasquePrivate(s.MasquePrivate); err != nil {
			return nil, err
		}
		p.masquePrivate = s.MasquePrivate
		if p.masquePeer, err = masquePeerKey(peer.PublicKey); err != nil {
			return nil, err
		}
		// MASQUE peers may also list UDP fallback ports. TCP uses port 443.
		defaultPort = 443
		if protocol == masqueH2 {
			ep.Ports = []int{443}
		} else {
			ep.Ports = append([]int{443}, ep.Ports...)
		}
		if ep.V4 != "" || ep.V6 != "" {
			ep.Host = ""
		}
	}
	p.endpointHost, p.endpointPort, err = ep.address(defaultPort)
	if err != nil {
		return nil, err
	}
	p.issuedEndpoints = ep.ipEndpoints(p.endpointPort)
	if protocol == masqueH2 {
		p.endpointPort = 443
		p.issuedEndpoints = slices.DeleteFunc(p.issuedEndpoints, func(a netip.AddrPort) bool { return a.Port() != 443 })
	}
	if protocol == wireGuard && cfg.ClientID != "" {
		p.reserved, err = parseReserved(cfg.ClientID)
		if err != nil {
			return nil, errors.New("Cloudflare 返回的 WireGuard client_id 无效")
		}
	}
	for i, address := range []string{cfg.Interface.Addresses.V4, cfg.Interface.Addresses.V6} {
		if address == "" {
			continue
		}
		local, err := parseAddress(address)
		if err != nil || local.Addr().Is4() != (i == 0) || !local.Addr().IsGlobalUnicast() {
			return nil, errors.New("Cloudflare 返回的隧道地址无效")
		}
		if i == 0 {
			p.v4 = local
			p.routes = append(p.routes, netip.MustParsePrefix("0.0.0.0/0"))
			p.dns = append(p.dns, netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("1.0.0.1"))
		} else {
			p.v6 = local
			p.routes = append(p.routes, netip.MustParsePrefix("::/0"))
			p.dns = append(p.dns, netip.MustParseAddr("2606:4700:4700::1111"), netip.MustParseAddr("2606:4700:4700::1001"))
		}
	}
	if !p.v4.IsValid() && !p.v6.IsValid() {
		return nil, errors.New("Cloudflare 未签发隧道地址")
	}
	return p, nil
}
