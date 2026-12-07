package main

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

//go:embed third_party/cfst/windows-amd64.zip
var windowsCFST []byte

func cfstExecutable(dir string) (string, error) {
	z, err := zip.NewReader(bytes.NewReader(windowsCFST), int64(len(windowsCFST)))
	if err != nil {
		return "", err
	}
	r, err := z.Open("cfst.exe")
	if err != nil {
		return "", err
	}
	defer r.Close()
	path := filepath.Join(dir, "cfst.exe")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, r)
	ce := f.Close()
	if err == nil {
		err = ce
	}
	return path, err
}
func configureChild(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true} }
