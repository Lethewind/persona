package node

import (
	"context"
	"io"

	filelocal "github.com/nwverse/persona/server/internal/machineops/local"
	"github.com/nwverse/persona/server/internal/proto"
)

// The copy/zip operation registry and progress bookkeeping live in
// machineops/local (fileoperation.go). This shell keeps the Node field name and
// the lowercase reporter methods the file engines and white-box tests use. A
// nil reporter is a valid "no operation tracking" argument (direct copy/zip
// calls without an operation id), matching the original methods.

// fileOperations wraps the standalone registry with the node's lowercase surface.
type fileOperations struct {
	reg filelocal.OperationRegistry
}

type fileOperationReporter struct {
	*filelocal.OperationReporter
}

func (o *fileOperations) start(id, kind string) (*fileOperationReporter, error) {
	r, err := o.reg.Start(id, kind)
	if err != nil {
		return nil, err
	}
	return &fileOperationReporter{OperationReporter: r}, nil
}

func (o *fileOperations) get(id string) (proto.FileOperation, bool) {
	return o.reg.Get(id)
}

func (r *fileOperationReporter) update(fn func(*proto.FileOperation)) {
	if r == nil || r.OperationReporter == nil {
		return
	}
	r.Update(fn)
}
func (r *fileOperationReporter) totals(files int, bytes int64) {
	if r == nil || r.OperationReporter == nil {
		return
	}
	r.Totals(files, bytes)
}
func (r *fileOperationReporter) bytes(n int64) {
	if r == nil || r.OperationReporter == nil {
		return
	}
	r.Bytes(n)
}
func (r *fileOperationReporter) fileDone() {
	if r == nil || r.OperationReporter == nil {
		return
	}
	r.FileDone()
}
func (r *fileOperationReporter) finish(err error) {
	if r == nil || r.OperationReporter == nil {
		return
	}
	r.Finish(err)
}

func (n *Node) runFileOperation(id, kind string, run func(*fileOperationReporter) (any, error)) (out any, err error) {
	reporter, err := n.fileOps.start(id, kind)
	if err != nil {
		return nil, err
	}
	defer func() { reporter.finish(err) }()
	return run(reporter)
}

// fileOperationAfterWrite lets a test hold a real file write while it cancels the calling RPC.
var fileOperationAfterWrite func()

type fileProgressWriter struct {
	ctx    context.Context
	w      io.Writer
	report *fileOperationReporter
}

func (w fileProgressWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := w.w.Write(p)
	if n > 0 {
		w.report.bytes(int64(n))
		if fileOperationAfterWrite != nil {
			fileOperationAfterWrite()
		}
	}
	return n, err
}

func copyFileContents(ctx context.Context, dst io.Writer, src io.Reader, report *fileOperationReporter) (int64, error) {
	return io.Copy(fileProgressWriter{ctx: ctx, w: dst, report: report}, src)
}
