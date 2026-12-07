package main

import (
	"context"
	"errors"
	"fmt"
	"golang.org/x/sys/windows"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"
	"unsafe"
)

func defaultStore() (*deviceStore, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	version := windows.RtlGetVersion()
	return &deviceStore{
		path: filepath.Join(dir, "WarpEndpoint", "device.bin"),
		api: registrationAPI{
			url: registrationURL, osVersion: fmt.Sprintf("%d.%d.%d", version.MajorVersion, version.MinorVersion, version.BuildNumber),
			client: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		},
	}, nil
}

// DPAPI binds the stored private key and device access token to this Windows user.
func deviceData(data []byte, encrypt bool) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("设备数据为空")
	}
	input := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	var err error
	if encrypt {
		err = windows.CryptProtectData(&input, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&input, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	runtime.KeepAlive(data)
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	block := unsafe.Slice(out.Data, int(out.Size))
	defer clear(block)
	return append([]byte(nil), block...), nil
}

func (store *deviceStore) lock(ctx context.Context) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(store.path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(store.path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for ctx.Err() == nil {
		err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
		if err == nil {
			return f, nil // Closing the file releases the lock, including on process exit.
		}
		if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
		case <-time.After(150 * time.Millisecond):
		}
	}
	f.Close()
	return nil, ctx.Err()
}

const connResetError = windows.WSAECONNRESET
const connRefusedError = windows.WSAECONNREFUSED
