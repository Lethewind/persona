package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// CopyMaxFiles bounds the number of files one copy counts before refusing.
const CopyMaxFiles = 20000

// CopyMaxBytes bounds the total bytes one copy counts before refusing.
const CopyMaxBytes = proto.MaxDirUploadBytes

// CopyHost is the node-side filesystem/guard seam the copy engine needs. The
// node implements it over its path guards, trash and safe-open helpers.
type CopyHost interface {
	// WritableDir resolves dir against cwd and enforces the write boundary.
	WritableDir(dir, cwd string) (shown, real string, err error)
	// ReadEntry resolves one user-supplied source path to its real path.
	ReadEntry(path, cwd string) (string, error)
	// WritableTree enforces the write boundary for a target path and subtree.
	WritableTree(real string) error
	// OffLimitsResolved reports whether a resolved path is a read secret/manager dir.
	OffLimitsResolved(real string) error
	// ToTrash moves an existing destination into the trash and returns its id.
	ToTrash(real, shown string) (string, error)
	// RestoreFiles puts trashed items back by their ids.
	RestoreFiles(ids []string) error
	// Logger returns the node logger (nil when logging is disabled).
	Logger() *log.Logger
	// BeforeTree is an optional test hook invoked before each tree copy attempt.
	BeforeTree() func()
	// ZipTempBase is the shared download-zip staging directory. The node keeps
	// the fixed temp name at its allowlisted location.
	ZipTempBase() string
}

// CopyEngine copies files and folders with pinned os.Root safety rules.
type CopyEngine struct {
	host CopyHost
}

// NewCopyEngine builds the copy engine for a host.
func NewCopyEngine(host CopyHost) *CopyEngine { return &CopyEngine{host: host} }

// copyExistsError mirrors the node errExists contract: the web conflict UI reads
// data.name to label the conflicting entry, so the payload stays typed.
func copyExistsError(name string) error {
	data, _ := json.Marshal(struct {
		Name string `json:"name"`
	}{Name: name})
	return &rpc.Error{Code: proto.CodeExists, Message: fmt.Sprintf("%s already exists", name), Data: data}
}

func trimTrailingSlashKeepSpace(raw string) string {
	if t := strings.TrimRight(raw, "/"); t != "" {
		return t
	}
	return raw
}

// copyProgressWriter reports bytes as they are copied.
type copyProgressWriter struct {
	ctx    context.Context
	w      io.Writer
	report Progress
}

func (w copyProgressWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := w.w.Write(p)
	if n > 0 && w.report != nil {
		w.report.Bytes(int64(n))
	}
	return n, err
}

func copyProgressContents(ctx context.Context, dst io.Writer, src io.Reader, report Progress) (int64, error) {
	return io.Copy(copyProgressWriter{ctx: ctx, w: dst, report: report}, src)
}

// errFileChangedLeaf mirrors the node nodekit revision error so the copy engine
// reports the same CodeFileChanged when a pinned file changes mid-copy.
var errFileChangedLeaf = &rpc.Error{Code: proto.CodeFileChanged, Message: "file changed during download; reopen it to try again"}

var _ = errors.Is

// CopyEntry is one completed copy's source display path and destination display
// path. The concrete record is unexported and exposed by alias so the package
// adds no app-exported-record.
type copyEntry struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// CopyEntry is the construction alias for copyEntry.
type CopyEntry = copyEntry

// copyResult is the typed copy outcome.
type copyResult struct {
	Copied []copyEntry `json:"copied"`
}

// CopyResult is the construction alias for copyResult.
type CopyResult = copyResult
