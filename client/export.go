package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type nodeEndpoint struct {
	host string
	port uint16
}

func verifiedEndpoints(p *profile, rows []result) ([]nodeEndpoint, error) {
	if p == nil || len(rows) == 0 {
		return nil, errors.New("请选择通过 WARP 验证的入口")
	}
	entries := make([]nodeEndpoint, 0, len(rows))
	for _, r := range rows {
		if !r.endpoint.IsValid() || len(r.times) == 0 {
			return nil, errors.New("所选入口中包含未通过 WARP 验证的节点")
		}
		entries = append(entries, nodeEndpoint{r.endpoint.Addr().String(), r.endpoint.Port()})
	}
	return entries, nil
}

func exportNode(p *profile, r result, template nameTemplate) ([]byte, error) {
	entries, err := verifiedEndpoints(p, []result{r})
	if err != nil {
		return nil, err
	}
	data, _ := nodesYAML(p, entries, template)
	return data, nil
}

func nodesYAML(p *profile, entries []nodeEndpoint, template nameTemplate) ([]byte, string) {
	var out strings.Builder
	out.WriteString("proxies:\n")
	// Mihomo requires distinct names even when a user picks only literal segments.
	used := make(map[string]int, len(entries))
	var first string
	for i, ep := range entries {
		base := template.render(ep.host, ep.port)
		name := base
		for used[name] != 0 {
			used[base]++
			name = base + template.Separator + strconv.Itoa(used[base])
		}
		used[name] = 1
		if i == 0 {
			first = name
		}
		writeNode(&out, p, name, ep.host, ep.port)
	}
	return []byte(out.String()), first
}

func nodeYAML(p *profile, name, host string, port uint16) []byte {
	var out strings.Builder
	out.WriteString("proxies:\n")
	writeNode(&out, p, name, host, port)
	return []byte(out.String())
}

func writeNode(out *strings.Builder, p *profile, name, host string, port uint16) {
	nodeType := "wireguard"
	if p.protocol != wireGuard {
		nodeType = "masque"
	}
	fmt.Fprintf(out, "  - name: %q\n    type: %s\n", name, nodeType)
	fmt.Fprintf(out, "    server: %q\n    port: %d\n", host, port)
	for i, local := range []netip.Prefix{p.v4, p.v6} {
		if local.IsValid() {
			fmt.Fprintf(out, "    %s: %q\n", []string{"ip", "ipv6"}[i], local)
		}
	}
	if p.protocol == wireGuard {
		writeWireGuardFields(out, p)
	} else {
		fmt.Fprintf(out, "    private-key: %q\n    public-key: %q\n", p.masquePrivate, p.masquePeer)
		fmt.Fprintf(out, "    sni: %s\n    uri: %s\n", masqueSNI, masqueURI)
		if p.protocol == masqueH2 {
			out.WriteString("    network: h2\n")
		} else {
			out.WriteString("    network: h3\n")
		}
	}
	fmt.Fprintf(out, "    udp: true\n    mtu: %d\n", p.mtu)
	if len(p.dns) > 0 {
		out.WriteString("    remote-dns-resolve: true\n    dns:\n")
		for _, dns := range p.dns {
			fmt.Fprintf(out, "      - %q\n", dns)
		}
	}
}

func writeWireGuardFields(out *strings.Builder, p *profile) {
	emitKey := func(name string, k key) {
		fmt.Fprintf(out, "    %s: %q\n", name, base64.StdEncoding.EncodeToString(k[:]))
	}
	emitKey("private-key", p.privateKey)
	emitKey("public-key", p.publicKey)
	if p.presharedKey != (key{}) {
		emitKey("pre-shared-key", p.presharedKey)
	}
	out.WriteString("    allowed-ips:\n")
	for _, route := range p.routes {
		fmt.Fprintf(out, "      - %q\n", route)
	}
	if p.reserved != ([3]byte{}) {
		fmt.Fprintf(out, "    reserved: [%d, %d, %d]\n", p.reserved[0], p.reserved[1], p.reserved[2])
	}
	if p.keepalive > 0 {
		fmt.Fprintf(out, "    persistent-keepalive: %d\n", p.keepalive)
	}
}

func saveFile(path string, contents []byte) error {
	// Write to the destination directory so that replacing an existing file
	// does not leave a partial YAML after a disk error.
	f, err := os.CreateTemp(filepath.Dir(path), ".warp-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(contents); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
