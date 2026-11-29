//go:build !windows

package winsvc

// OwnConsole is always false outside Windows, where a program started from a
// file manager has no console window that would close.
func OwnConsole() bool { return false }
