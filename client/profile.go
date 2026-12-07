package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type key [32]byte

type tunnelProtocol int

const (
	wireGuard tunnelProtocol = iota
	masqueH3
	masqueH2
)

var protocolNames = []string{"WireGuard / UDP", "MASQUE H3 / QUIC", "MASQUE H2 / TCP"}

type profile struct {
	protocol                            tunnelProtocol
	masquePrivate, masquePeer           string // Base64 SEC1 and SPKI respectively
	privateKey, publicKey, presharedKey key
	v4, v6                              netip.Prefix
	routes                              []netip.Prefix
	dns                                 []netip.Addr
	endpointHost                        string
	endpointPort                        uint16
	issuedEndpoints                     []netip.AddrPort
	mtu, keepalive                      int
	reserved                            [3]byte
}

func readProfile(path string) (*profile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const maxSize = 1024 * 1024
	b, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxSize {
		return nil, errors.New("文件超过 1 MiB，请选择 WireGuard 的 .conf 配置")
	}
	return parseProfile(bytes.NewReader(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf})))
}

func parseProfile(r io.Reader) (*profile, error) {
	p := &profile{mtu: 1280}
	sections := make(map[string]bool)
	var section string
	s := bufio.NewScanner(r)
	for n := 1; s.Scan(); n++ {
		line, _, _ := strings.Cut(s.Text(), "#")
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			section = strings.ToLower(line)
			if section != "[interface]" && section != "[peer]" {
				return nil, fmt.Errorf("第 %d 行不是 WireGuard 的配置段", n)
			}
			if sections[section] {
				return nil, errors.New("请选择只含一个 [Interface] 和一个 [Peer] 的 WARP 配置")
			}
			sections[section] = true
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok || section == "" {
			return nil, fmt.Errorf("第 %d 行格式有误，请选择含 [Interface] 和 [Peer] 的 .conf 文件", n)
		}
		if err := p.setField(section+strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(value)); err != nil {
			return nil, fmt.Errorf("第 %d 行：%w", n, err)
		}
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	switch {
	case p.privateKey == (key{}) || p.publicKey == (key{}):
		return nil, errors.New("请检查 [Interface] PrivateKey 和 [Peer] PublicKey，两个字段都需要完整密钥")
	case !p.v4.IsValid() && !p.v6.IsValid():
		return nil, errors.New("[Interface] 缺少隧道 Address")
	case len(p.routes) == 0:
		return nil, errors.New("[Peer] 缺少 AllowedIPs")
	case p.endpointHost == "":
		return nil, errors.New("[Peer] 缺少 Endpoint")
	}
	return p, nil
}

func (p *profile) setField(field, value string) error {
	var err error
	switch field {
	case "[interface]privatekey":
		p.privateKey, err = parseKey(value)
	case "[peer]publickey":
		p.publicKey, err = parseKey(value)
	case "[peer]presharedkey":
		p.presharedKey, err = parseKey(value)
	case "[interface]address":
		for _, part := range strings.Split(value, ",") {
			addr, e := parseAddress(strings.TrimSpace(part))
			if e != nil {
				return errors.New("Address 需要完整的 IPv4 或 IPv6 隧道地址")
			}
			slot := &p.v4
			if addr.Addr().Is6() {
				slot = &p.v6
			}
			if slot.IsValid() && *slot != addr {
				return errors.New("一个 OpenClash 节点每种地址族只能导出一个隧道地址")
			}
			*slot = addr
		}
	case "[peer]allowedips":
		for _, part := range strings.Split(value, ",") {
			route, e := netip.ParsePrefix(strings.TrimSpace(part))
			if e != nil {
				return errors.New("AllowedIPs 需要 CIDR 格式，例如 0.0.0.0/0 或 ::/0")
			}
			route = route.Masked()
			if !slices.Contains(p.routes, route) {
				p.routes = append(p.routes, route)
			}
		}
	case "[interface]dns":
		for _, part := range strings.Split(value, ",") {
			part = strings.TrimSpace(part)
			addr, e := netip.ParseAddr(part)
			if e != nil {
				if validHost(part) { // wg-quick also accepts DNS search suffixes.
					continue
				}
				return errors.New("DNS 地址格式有误")
			}
			if !slices.Contains(p.dns, addr) {
				p.dns = append(p.dns, addr)
			}
		}
	case "[peer]endpoint":
		port := ""
		p.endpointHost, port, err = net.SplitHostPort(value)
		if err != nil || !validHost(p.endpointHost) {
			return errors.New("Endpoint 需要 主机:端口，IPv6 写作 [地址]:端口")
		}
		n, e := number(port, 1, 65535, "Endpoint 端口")
		p.endpointPort, err = uint16(n), e
	case "[interface]mtu":
		p.mtu, err = number(value, 576, 65535, "MTU")
	case "[peer]persistentkeepalive":
		if strings.EqualFold(value, "off") {
			value = "0"
		}
		p.keepalive, err = number(value, 0, 65535, "PersistentKeepalive")
	case "[interface]reserved", "[peer]reserved":
		p.reserved, err = parseReserved(value)
	}
	return err
}

func parseKey(s string) (key, error) {
	b, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil || len(b) != len(key{}) {
		return key{}, errors.New("WireGuard 密钥需要完整的 32 字节 Base64 编码")
	}
	return key(b), nil
}

func parseAddress(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		return netip.ParsePrefix(s)
	}
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return netip.Prefix{}, errors.New("无效的隧道地址")
	}
	return netip.PrefixFrom(a, a.BitLen()), nil
}

func number(value string, min, max int, field string) (int, error) {
	n, err := strconv.Atoi(value)
	if err != nil || n < min || n > max {
		return 0, fmt.Errorf("%s 应为 %d 至 %d 的整数", field, min, max)
	}
	return n, nil
}

var dnsLabel = regexp.MustCompile(`(?i)^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func validHost(host string) bool {
	if addr, err := netip.ParseAddr(host); err == nil {
		return !addr.IsUnspecified() && !addr.IsMulticast() && addr.Zone() == ""
	}
	host = strings.TrimSuffix(host, ".")
	if len(host) > 253 || strings.Trim(host, "0123456789.") == "" {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func parseReserved(value string) ([3]byte, error) {
	if b, err := base64.StdEncoding.DecodeString(value); err == nil && len(b) == 3 {
		return [3]byte(b), nil
	}
	var b [3]byte
	parts := strings.Split(strings.Trim(value, "[] "), ",")
	if len(parts) != len(b) {
		return b, errors.New("Reserved 需要三个字节，如 12,34,56，或对应的 Base64")
	}
	for i, part := range parts {
		n, err := number(strings.TrimSpace(part), 0, 255, "Reserved 字节")
		if err != nil {
			return b, err
		}
		b[i] = byte(n)
	}
	return b, nil
}
