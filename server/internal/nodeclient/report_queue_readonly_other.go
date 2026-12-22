//go:build !linux && !darwin && !windows

package nodeclient

func reportStorageReadOnly(error) bool { return false }
