package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

func cfstExecutable(_ string) (string, error) {
	if p := os.Getenv("CFST_BIN"); p != "" {
		return filepath.Abs(p)
	}
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(p), "cfst"), nil
}
func configureChild(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
