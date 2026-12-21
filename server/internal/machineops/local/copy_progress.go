package local

// Progress is the copy/zip progress surface the file engines report through.
// The node's operation reporter satisfies it (and tolerates a nil receiver for
// direct calls without an operation id).
type Progress interface {
	Totals(files int, bytes int64)
	FileDone()
	Bytes(n int64)
}
