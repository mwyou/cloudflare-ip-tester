package main

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func main() {
	if dns := os.Getenv("WARP_ANDROID_DNS"); dns != "" {
		net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			var last error
			d := net.Dialer{Timeout: 2 * time.Second}
			for _, ip := range strings.Fields(dns) {
				conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip, "53"))
				if err == nil {
					return conn, nil
				}
				last = err
			}
			return nil, last
		}}
	}
	dir := os.Getenv("WARP_DATA_DIR")
	if dir == "" {
		dir = "/data"
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		panic(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		panic(err)
	}
	addr := os.Getenv("WARP_LISTEN")
	if addr == "" {
		addr = "0.0.0.0:8787"
	}
	app := &workspaceAPI{store: workspaceStore(dir)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.startDNS(ctx)
	ln, srv, key, err := app.listen(addr, os.Getenv("WARP_ACCESS_TOKEN"))
	if err != nil {
		panic(err)
	}
	if os.Getenv("WARP_ACCESS_TOKEN") == "" {
		host := ln.Addr().String()
		if tcp, ok := ln.Addr().(*net.TCPAddr); ok && tcp.IP.IsUnspecified() {
			host = net.JoinHostPort("127.0.0.1", strconv.Itoa(tcp.Port))
		}
		fmt.Printf("http://%s/#key=%s\n", host, url.QueryEscape(key))
	} else {
		fmt.Printf("Listening on %s\n", ln.Addr())
	}
	if err := srv.Serve(ln); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
