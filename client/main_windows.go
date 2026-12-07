package main

//go:generate go run github.com/akavel/rsrc@v0.10.2 -arch amd64 -manifest app.manifest -ico app.ico -o resource_windows_amd64.syso

import (
	"context"
	"errors"
	"fmt"
	"golang.org/x/sys/windows"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const appTitle = "cloudflare-ip-tester"

func main() {
	err := openWorkspace(os.Args[1:])
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "--serve" {
		fmt.Fprintln(os.Stderr, err)
	} else {
		message, _ := windows.UTF16PtrFromString(err.Error())
		title, _ := windows.UTF16PtrFromString(appTitle)
		windows.MessageBox(0, message, title, windows.MB_ICONERROR)
	}
	os.Exit(1)
}

func openWorkspace(args []string) error {
	store, err := defaultStore()
	if err != nil {
		return err
	}
	app := &workspaceAPI{store: store}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.startDNS(ctx)
	headless := len(args) == 1 && args[0] == "--serve"
	address := "127.0.0.1:0"
	if headless && os.Getenv("WARP_LISTEN") != "" {
		address = os.Getenv("WARP_LISTEN")
	}
	// Existing desktop shortcuts and dropped .conf files open the same window.
	if !headless && len(args) != 0 {
		switch {
		case len(args) == 1 && args[0] == "--native":
		case len(args) == 1 && !strings.HasPrefix(args[0], "--"):
			p, err := readProfile(args[0])
			if err != nil {
				app.openError = fmt.Sprintf("无法载入 %s。%s", filepath.Base(args[0]), err)
			} else {
				app.opened.Store(&openedConfig{name: filepath.Base(args[0]), profile: p})
			}
		default:
			return errors.New("请直接打开 cloudflare-ip-tester，或拖入一个 WireGuard .conf 文件")
		}
	}
	if !headless {
		return runDesktop(app)
	}
	ln, srv, key, err := app.listen(address, os.Getenv("WARP_ACCESS_TOKEN"))
	if err != nil {
		return err
	}
	defer ln.Close()
	link := "http://" + ln.Addr().String() + "/#key=" + url.QueryEscape(key)
	fmt.Fprintln(os.Stdout, link)
	return srv.Serve(ln)
}
