//go:build !windows

package startupdiag

// ProcessSessionID is Windows-only; non-Windows platforms return (0, false).
func ProcessSessionID() (uint32, bool) {
	return 0, false
}

// IsNonInteractiveSession is Windows-only; non-Windows platforms return false.
func IsNonInteractiveSession() bool {
	return false
}
