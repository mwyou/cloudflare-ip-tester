package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"sync/atomic"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

var echoSequence atomic.Uint32

// Android and Linux permit ICMP echo via datagram sockets for allowed groups.
// Some Docker hosts grant NET_RAW instead, so try a raw socket as a fallback.
func pingIP(ctx context.Context, ip netip.Addr) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	network, raw, bind, proto := "udp4", "ip4:icmp", "0.0.0.0", 1
	var request, reply icmp.Type = ipv4.ICMPTypeEcho, ipv4.ICMPTypeEchoReply
	if ip.Is6() {
		network, raw, bind, proto = "udp6", "ip6:ipv6-icmp", "::", 58
		request, reply = ipv6.ICMPTypeEchoRequest, ipv6.ICMPTypeEchoReply
	}
	targetIP := net.IP(ip.AsSlice())
	var target net.Addr = &net.UDPAddr{IP: targetIP}
	c, err := icmp.ListenPacket(network, bind)
	if err != nil {
		c, err = icmp.ListenPacket(raw, bind)
		if err != nil {
			return 0, err
		}
		target = &net.IPAddr{IP: targetIP}
	}
	defer c.Close()
	seq := int(echoSequence.Add(1) & 0xffff)
	msg := icmp.Message{Type: request, Body: &icmp.Echo{ID: os.Getpid() & 0xffff, Seq: seq, Data: []byte("WARP")}}
	packet, err := msg.Marshal(nil)
	if err != nil {
		return 0, err
	}
	start := time.Now()
	if err = c.SetDeadline(start.Add(time.Second)); err != nil {
		return 0, err
	}
	if _, err = c.WriteTo(packet, target); err != nil {
		return 0, err
	}
	var buf [1536]byte
	for ctx.Err() == nil {
		n, peer, err := c.ReadFrom(buf[:])
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				return 0, errors.New("超时")
			}
			return 0, err
		}
		var source net.IP
		switch addr := peer.(type) {
		case *net.UDPAddr:
			source = addr.IP
		case *net.IPAddr:
			source = addr.IP
		}
		if !source.Equal(targetIP) {
			continue
		}
		m, err := icmp.ParseMessage(proto, buf[:n])
		if err == nil && m.Type == reply {
			if echo, ok := m.Body.(*icmp.Echo); ok && echo.Seq == seq && string(echo.Data) == "WARP" {
				return time.Since(start), nil
			}
		}
	}
	return 0, ctx.Err()
}
