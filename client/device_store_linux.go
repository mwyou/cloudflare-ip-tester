package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

const connResetError = unix.ECONNRESET
const connRefusedError = unix.ECONNREFUSED

// The Android app sandbox and the Docker data volume use owner-only files.
// Return a copy because callers clear the serialization buffer after use.
func deviceData(data []byte, _ bool) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("设备记录为空")
	}
	return append([]byte(nil), data...), nil
}

func (s *deviceStore) lock(ctx context.Context) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(s.path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for ctx.Err() == nil {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	f.Close()
	return nil, ctx.Err()
}
