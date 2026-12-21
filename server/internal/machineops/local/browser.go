package local

// BrowserHost is the node-side filesystem/guard seam the machine file browser
// engine needs. The engine owns path expansion, canonical resolution,
// symlink-boundary checks, atomic edit transactions, CAS decisions and RPC
// response assembly; the Node owns the one-component-at-a-time security guard
// kernel (realPath/offLimits/protected descendants), the explanatory denied
// errors and the platform exclusive-rename/trash primitives. Keeping those
// behind this port lets the leaf run the exact same orchestration without
// importing the node package (the execution-domain guard forbids it).

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// BrowserHost ports the Node state and guards the browser engine reads.
type BrowserHost interface {
	// Home is the node home the operator paths expand against.
	Home() string
	// RealPath resolves every symlink component while enforcing off-limits,
	// iCloud and symlink-loop guards.
	RealPath(path string) (string, error)
	// IsPathGuardError reports whether err is one of the off-limits, iCloud
	// or symlink-loop guard sentinels RealPath can return (wrapped matches too).
	IsPathGuardError(err error) bool
	// IsLinkLoopError reports whether err is the symlink-loop bound sentinel.
	IsLinkLoopError(err error) bool
	// OffLimitsResolved reports whether a canonically resolved path is a
	// secret/manager/protected location.
	OffLimitsResolved(real string) error
	// ExplainDenied turns a permission error into the node's platform-specific
	// Full Disk Access guidance; other errors pass through unchanged.
	ExplainDenied(path string, err error) error
	// ExplainRename words a cross-device rename failure the node way.
	ExplainRename(shown string, err error) error
	// StatSafe stats a path through RealPath and returns the resolved path.
	StatSafe(path string) (string, os.FileInfo, error)
	// IsHome reports whether p (already folded) is the home directory.
	IsHome(p string) bool
	// IsManagerDir reports whether dir holds a manager.json marker.
	IsManagerDir(dir string) bool
	// HasProtectedDescendant reports whether real contains a protected state
	// or manager descendant.
	HasProtectedDescendant(real string) bool
	// InDataDirs returns the Persona data directories containing a folded p.
	InDataDirs(p string) []string
	// SecretBehind reports whether a symlink at next stands in a secret path.
	SecretBehind(next string) bool
	// RenameExclusive renames without replacing an existing destination.
	RenameExclusive(from, to string) error
	// PastRevision nudges mtime when a save keeps the same revision fingerprint.
	PastRevision(real string, old os.FileInfo)
	// LogicalDriveRoots returns the enumerated drive roots (tests substitute it).
	LogicalDriveRoots() []string
	// ListWorkspaces returns the terminal/runtime workspace shortcuts.
	ListWorkspaces(ctx context.Context) (proto.WorkspacesResponse, error)
	// RecentDirs returns the recently used agent directories.
	RecentDirs() []proto.RecentDir
	// PreviewAfterRead is the optional white-box hook fired after a preview
	// read and before the post-read consistency verification.
	PreviewAfterRead() func()
	// WriteBeforeVerify is the optional white-box hook fired before the
	// pre-rename re-verification of an atomic edit.
	WriteBeforeVerify() func()
}

// BrowserEngine runs the machine file browser read/write orchestration against a
// BrowserHost. It is safe for concurrent use; each operation resolves and
// validates independently. Streaming upload sessions live in a caller-owned
// UploadRegistry so the node can keep its long-lived Node field and shutdown
// hook without the leaf importing the node package.
type BrowserEngine struct {
	host BrowserHost
}

// NewBrowserEngine builds the browser engine for a host.
func NewBrowserEngine(host BrowserHost) *BrowserEngine { return &BrowserEngine{host: host} }

// BrowserPathOptions is the construction alias for browserPathOptions.
type BrowserPathOptions = browserPathOptions

// BrowserPathResolution is the construction alias for browserPathResolution.
type BrowserPathResolution = browserPathResolution

// BrowserLeafResolution is the construction alias for browserLeafResolution.
type BrowserLeafResolution = browserLeafResolution

// BrowserFileChangedMarker is the exported drift marker the node shell maps to
// its root sentinel.
var BrowserFileChangedMarker = browserFileChangedMarker

// ResolvePath exposes the canonical path/boundary resolver to the node shell.
func (e *BrowserEngine) ResolvePath(asked, boundaryRoot string, opts BrowserPathOptions) (*BrowserPathResolution, error) {
	return e.resolvePath(asked, boundaryRoot, opts)
}

// ResolveEntryNoFollow exposes the no-follow leaf resolver to the node shell.
func (e *BrowserEngine) ResolveEntryNoFollow(asked, boundaryRoot string) (*BrowserLeafResolution, error) {
	return e.resolveEntryNoFollow(asked, boundaryRoot)
}

// BuildEntry exposes the wire-entry projection to the node shell.
func (e *BrowserEngine) BuildEntry(displayPath, canonicalPath, rootPath string, info os.FileInfo) proto.MachineFileEntry {
	return e.buildEntry(displayPath, canonicalPath, rootPath, info)
}

// ProtectedEntry exposes the protected-path classifier to the node shells/tests.
func (e *BrowserEngine) ProtectedEntry(canonical string) bool {
	return e.machineProtectedEntry(canonical)
}

// UploadRegistry is the zero-record alias for the open-upload session registry.
// The concrete registry has only unexported fields, so the alias adds no
// app-exported-record.
type UploadRegistry = browserUploadsRegistry

// browserAbsPath makes a path absolute against the process working directory
// and spells Windows short/extended names out. It mirrors the node absPath
// helper so every engine path goes through the same canonicalization.
func browserAbsPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return localpath.LongPath(a)
	}
	return p
}

// browserLongPath applies the platform extended-length prefix.
func browserLongPath(p string) string { return localpath.LongPath(p) }

// sameFileRead compares two stat snapshots the way the node safe-open guard
// does: identity plus mode, size and modification time.
func sameFileRead(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// fileRevision fingerprints a stat the same way the node revision token does.
func fileRevision(st os.FileInfo) string {
	return fmt.Sprintf("%x-%x", st.Size(), st.ModTime().UnixNano())
}
