//go:build !windows

package winsvc

import (
	"errors"
	"os/exec"
	"syscall"
)

// StartDetached starts a program in its own session, so it outlives this
// process.
func StartDetached(exe string, args []string) error {
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// CanInstallUpdates: the installer is for Windows.
func CanInstallUpdates() error {
	return errors.New("this server is not running Windows, where the installer runs")
}
