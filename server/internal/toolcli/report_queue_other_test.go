//go:build !windows

package toolcli

import (
	"os"
	"runtime"
	"testing"
)

func makeReadOnlyOutbox(t *testing.T, path string) {
	t.Helper()
	if os.Geteuid() == 0 || (runtime.GOOS != "linux" && runtime.GOOS != "darwin") {
		t.Skip("requires non-root Unix directory permissions")
	}
	if err := os.Mkdir(path, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
}
