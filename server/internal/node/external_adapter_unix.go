//go:build !windows

package node

import (
	"os"

	"golang.org/x/sys/unix"

	"github.com/nwverse/persona/server/internal/node/localext"
)

func externalAdapterPlatformSupported() bool { return true }

// Production always checks from the OS root. A test may substitute its own owned
// fixture root when the host's root or non-sticky temporary directory is untrusted.
// The variable stays in the root because repo_adapter tests replace it; the trust
// rule itself lives in localext.
var externalAdapterTrustRoot = "/"

// The final registry file must not be a symlink. Ancestors (including macOS's
// /var and /tmp aliases), fixed programs and fixed script paths may be links,
// but every link and every directory traversed must still be locally trusted.
func externalAdapterTrustedPath(name string, executable, finalLink bool) (string, error) {
	return localext.TrustedPath(name, externalAdapterTrustRoot, executable, finalLink)
}

func externalAdapterTrustedInfo(info os.FileInfo, directory, executable bool) bool {
	return localext.TrustedInfo(info, directory, executable)
}

func externalAdapterOpenConfig(name string) (*os.File, string, error) {
	canonical, err := externalAdapterTrustedPath(name, false, false)
	if err != nil {
		return nil, "", err
	}
	fd, err := unix.Open(canonical, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, "", externalAdapterFailure("adapter_config_conflict")
	}
	f := os.NewFile(uintptr(fd), canonical)
	info, err := f.Stat()
	pathInfo, pathErr := os.Lstat(canonical)
	if err != nil || pathErr != nil || !externalAdapterTrustedInfo(info, false, false) || !os.SameFile(info, pathInfo) {
		f.Close()
		return nil, "", externalAdapterFailure("adapter_config_conflict")
	}
	return f, canonical, nil
}
