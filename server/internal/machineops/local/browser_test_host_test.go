package local

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// browserTestHost is a real-filesystem BrowserHost for the leaf white-box
// suite. It implements the guard port with the same canonicalization semantics
// the node adapter uses for the cases under test (symlink resolution, home
// containment and exclusive rename). Security guards that the node kernel owns
// are injectable so protected-path behavior can be pinned too.
type browserTestHost struct {
	home string

	offLimits        func(real string) error
	protected        func(real string) bool
	hasProtectedDesc func(real string) bool
	inDataDirs       func(p string) []string
	secretBehind     func(next string) bool

	previewAfterRead  func()
	writeBeforeVerify func()
}

func newBrowserTestHost(home string) *browserTestHost {
	return &browserTestHost{home: home}
}

func (h *browserTestHost) Home() string { return h.home }

func (h *browserTestHost) RealPath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("path is not absolute: " + path)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		// EvalSymlinks already returns an *PathError wrapping fs.ErrNotExist;
		// normalize the long-path prefix the node would add on Windows.
		return localpath.LongPath(path), err
	}
	return filepath.Clean(localpath.LongPath(real)), nil
}

func (h *browserTestHost) IsPathGuardError(error) bool { return false }
func (h *browserTestHost) IsLinkLoopError(error) bool  { return false }

func (h *browserTestHost) OffLimitsResolved(real string) error {
	if h.offLimits != nil {
		return h.offLimits(real)
	}
	return nil
}

func (h *browserTestHost) ExplainDenied(path string, err error) error { return err }
func (h *browserTestHost) ExplainRename(_ string, err error) error    { return err }

func (h *browserTestHost) StatSafe(path string) (string, os.FileInfo, error) {
	real, err := h.RealPath(path)
	if err != nil {
		return "", nil, err
	}
	st, err := os.Stat(real)
	return real, st, err
}

func (h *browserTestHost) IsHome(p string) bool {
	if h.home == "" {
		return false
	}
	return strings.EqualFold(p, filepath.ToSlash(filepath.Clean(h.home)))
}

func (h *browserTestHost) IsManagerDir(dir string) bool {
	st, err := os.Lstat(filepath.Join(dir, "manager.json"))
	if err != nil || st.Mode()&fs.ModeSymlink != 0 {
		return err == nil && st.Mode()&fs.ModeSymlink != 0
	}
	return false
}

func (h *browserTestHost) HasProtectedDescendant(real string) bool {
	if h.hasProtectedDesc != nil {
		return h.hasProtectedDesc(real)
	}
	return false
}

func (h *browserTestHost) InDataDirs(p string) []string {
	if h.inDataDirs != nil {
		return h.inDataDirs(p)
	}
	return nil
}

func (h *browserTestHost) SecretBehind(next string) bool {
	if h.secretBehind != nil {
		return h.secretBehind(next)
	}
	return false
}

func (h *browserTestHost) LongPath(p string) string { return localpath.LongPath(p) }

func (h *browserTestHost) RenameExclusive(from, to string) error {
	if _, err := os.Lstat(to); err == nil {
		return fs.ErrExist
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Rename(from, to)
}

func (h *browserTestHost) PastRevision(string, os.FileInfo) {}

func (h *browserTestHost) LogicalDriveRoots() []string { return nil }

func (h *browserTestHost) ListWorkspaces(context.Context) (proto.WorkspacesResponse, error) {
	return proto.WorkspacesResponse{}, nil
}

func (h *browserTestHost) RecentDirs() []proto.RecentDir { return nil }

func (h *browserTestHost) PreviewAfterRead() func()  { return h.previewAfterRead }
func (h *browserTestHost) WriteBeforeVerify() func() { return h.writeBeforeVerify }
