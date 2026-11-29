//go:build windows

package winsvc

import (
	"errors"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// StartDetached starts a program that keeps running after the service has
// stopped: outside any job object, without a console, in its own process
// group. Used to run the update helper (spec 11.5).
func StartDetached(exe string, args []string) error {
	start := func(flags uint32) error {
		cmd := exec.Command(exe, args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: flags}
		if err := cmd.Start(); err != nil {
			return err
		}
		return cmd.Process.Release()
	}
	base := uint32(windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP)
	// Breaking away matters only when this process is in a job; when the
	// job forbids it, start without.
	if err := start(base | windows.CREATE_BREAKAWAY_FROM_JOB); err == nil {
		return nil
	}
	return start(base)
}

// CanInstallUpdates reports why this process cannot run the installer, or
// nil. The installer needs administrator rights, and it replaces the
// service: only the service itself may start it.
func CanInstallUpdates() error {
	if !IsWindowsService() {
		return errors.New("updates are installed by the ButterCams service; this copy runs in a console. Run the installer by hand")
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("the service's account is not an administrator, so it cannot run the installer. Run the installer by hand on the server")
	}
	return nil
}
