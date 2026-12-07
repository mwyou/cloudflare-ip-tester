package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ipHelper  = windows.NewLazySystemDLL("iphlpapi.dll")
	openEcho4 = ipHelper.NewProc("IcmpCreateFile")
	openEcho6 = ipHelper.NewProc("Icmp6CreateFile")
	closeEcho = ipHelper.NewProc("IcmpCloseHandle")
	sendEcho4 = ipHelper.NewProc("IcmpSendEcho")
	sendEcho6 = ipHelper.NewProc("Icmp6SendEcho2")
)

// Windows' ICMP API supplies the RTT in milliseconds for the echo itself.
// Each outstanding synchronous call owns its handle and buffers and finishes
// within the one-second echo timeout, including when a scan is stopped.
func pingIP(ctx context.Context, ip netip.Addr) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	open := openEcho4
	if ip.Is6() {
		open = openEcho6
	}
	handle, _, err := open.Call()
	if handle == uintptr(windows.InvalidHandle) || handle == 0 {
		return 0, err
	}
	defer closeEcho.Call(handle)
	payload := [16]byte{'W', 'A', 'R', 'P'}
	var reply [256]byte
	const timeout = 1000
	var n uintptr
	var status, rtt uint32
	var matched bool
	if ip.Is4() {
		raw := ip.As4()
		n, _, err = sendEcho4.Call(handle, uintptr(binary.LittleEndian.Uint32(raw[:])),
			uintptr(unsafe.Pointer(&payload[0])), uintptr(len(payload)), 0,
			uintptr(unsafe.Pointer(&reply[0])), uintptr(len(reply)), timeout)
		status = binary.LittleEndian.Uint32(reply[4:])
		rtt = binary.LittleEndian.Uint32(reply[8:])
		matched = bytes.Equal(reply[:4], raw[:])
	} else {
		src := windows.RawSockaddrInet6{Family: windows.AF_INET6}
		dst := windows.RawSockaddrInet6{Family: windows.AF_INET6, Addr: ip.As16()}
		n, _, err = sendEcho6.Call(handle, 0, 0, 0, uintptr(unsafe.Pointer(&src)), uintptr(unsafe.Pointer(&dst)),
			uintptr(unsafe.Pointer(&payload[0])), uintptr(len(payload)), 0,
			uintptr(unsafe.Pointer(&reply[0])), uintptr(len(reply)), timeout)
		// IPV6_ADDRESS_EX packs the port (2 bytes) and flowinfo (4 bytes)
		// before the address. The following Status and RTT are DWORD-aligned.
		status = binary.LittleEndian.Uint32(reply[28:])
		rtt = binary.LittleEndian.Uint32(reply[32:])
		matched = bytes.Equal(reply[6:22], dst.Addr[:])
	}
	if n == 0 {
		if errors.Is(err, windows.Errno(11010)) || errors.Is(err, windows.ERROR_TIMEOUT) {
			return 0, errors.New("超时")
		}
		return 0, err
	}
	if status != 0 {
		return 0, fmt.Errorf("不可达（ICMP %d）", status)
	}
	if !matched {
		return 0, errors.New("回包地址与目标不符")
	}
	return time.Duration(rtt) * time.Millisecond, nil
}
