//go:build windows

package startupdiag

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	modKernel32              = syscall.NewLazyDLL("kernel32.dll")
	procProcessIdToSessionId = modKernel32.NewProc("ProcessIdToSessionId")
)

// ProcessSessionID returns the Windows Terminal Services session ID for the current process.
// Session 0 indicates a non-interactive Windows Service context where DPAPI user keys and
// desktop-cua interactive GUI are unavailable.
func ProcessSessionID() (uint32, bool) {
	var sessionID uint32
	r1, _, _ := procProcessIdToSessionId.Call(
		uintptr(uint32(os.Getpid())),
		uintptr(unsafe.Pointer(&sessionID)),
	)
	if r1 == 0 {
		return 0, false
	}
	return sessionID, true
}

// IsNonInteractiveSession reports whether the process is running inside Windows Session 0.
func IsNonInteractiveSession() bool {
	sessionID, ok := ProcessSessionID()
	return ok && sessionID == 0
}
