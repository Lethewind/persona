package node

import (
	"context"
	"log"

	filelocal "github.com/nwverse/persona/server/internal/machineops/local"
)

// copyHost adapts the Node to the machineops/local CopyHost seam. The copy
// engine owns the pinned os.Root tree walk and rollback; the node keeps the
// path guards, trash, restore and logger wiring.
type copyHost struct{ n *Node }

func (h copyHost) WritableDir(dir, cwd string) (string, string, error) {
	return h.n.writableDir(dir, cwd)
}
func (h copyHost) ReadEntry(path, cwd string) (string, error) { return h.n.readEntry(path, cwd) }
func (h copyHost) WritableTree(real string) error             { return h.n.writableTree(real) }
func (h copyHost) OffLimitsResolved(real string) error        { return h.n.offLimitsResolved(real) }
func (h copyHost) ToTrash(real, shown string) (string, error) { return h.n.toTrash(real, shown) }
func (h copyHost) RestoreFiles(ids []string) error {
	_, err := h.n.restoreFiles(ids)
	return err
}
func (h copyHost) Logger() *log.Logger { return h.n.logger }
func (h copyHost) BeforeTree() func()  { return h.n.copyBeforeTreeHook }

// ZipTempBase returns the download-zip staging directory. The fixed-name
// literal stays in filemake.go (zipTempBase) to match the archguard
// temp-name allowlist; this host seam forwards to it.
func (h copyHost) ZipTempBase() string { return zipTempBase() }

func (n *Node) copyEngine() *filelocal.CopyEngine {
	if n.copyEng == nil {
		n.copyEng = filelocal.NewCopyEngine(copyHost{n: n})
	}
	return n.copyEng
}

// copyProgressReporter adapts the node operation reporter to the local
// Progress interface; nil reporters are safe no-ops.
type copyProgressReporter struct{ r *fileOperationReporter }

func (p copyProgressReporter) Totals(files int, bytes int64) {
	if p.r != nil {
		p.r.totals(files, bytes)
	}
}
func (p copyProgressReporter) FileDone() {
	if p.r != nil {
		p.r.fileDone()
	}
}
func (p copyProgressReporter) Bytes(n int64) {
	if p.r != nil {
		p.r.bytes(n)
	}
	// The cancellation tests hold a write via this hook; the leaf owns the
	// progress writer, so the node adapter fires the same hook on each chunk.
	if n > 0 && fileOperationAfterWrite != nil {
		fileOperationAfterWrite()
	}
}

var _ filelocal.Progress = copyProgressReporter{}

// copyFiles keeps the node entry point and renders the typed leaf result as the
// historical wire map {"copied": [...]}.
func (n *Node) copyFiles(ctx context.Context, paths []string, cwd, dir, conflict string, report *fileOperationReporter) (map[string]any, error) {
	res, err := n.copyEngine().CopyFiles(ctx, paths, cwd, dir, conflict, copyProgressReporter{r: report})
	if err != nil {
		return nil, err
	}
	copied := make([]map[string]string, 0, len(res.Copied))
	for _, e := range res.Copied {
		copied = append(copied, map[string]string{"from": e.From, "to": e.To})
	}
	return map[string]any{"copied": copied}, nil
}

func (n *Node) zipEngine() *filelocal.ZipEngine {
	if n.zipEng == nil {
		n.zipEng = filelocal.NewZipEngine(copyHost{n: n})
	}
	return n.zipEng
}
