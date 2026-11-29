package winsvc

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var procGetConsoleProcessList = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleProcessList")

// OwnConsole reports whether this process is the only one attached to its
// console: it was started from Explorer (a double-click) rather than from a
// Command Prompt, so the window closes the moment it exits. Services and
// children started with PrepareChild have no console and report false.
func OwnConsole() bool {
	var pids [2]uint32
	n, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	return n == 1
}
