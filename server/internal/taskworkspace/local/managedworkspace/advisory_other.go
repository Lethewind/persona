//go:build !linux && !darwin

package managedworkspace

// Keep the conservative behavior where safe automatic reclaim is unavailable.
func advisoryIdle(string) bool { return false }
