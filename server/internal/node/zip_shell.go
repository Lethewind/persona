package node

import (
	"context"

	filelocal "github.com/nwverse/persona/server/internal/machineops/local"
)

// zipPaths delegates archive construction to machineops/local ZipEngine; the
// node keeps the fileZipped wire shape and the operation reporter adapter.
func (n *Node) zipPaths(ctx context.Context, paths []string, cwd, dir, name string, report *fileOperationReporter) (*fileZipped, error) {
	z, err := n.zipEngine().ZipPaths(ctx, paths, cwd, dir, name, copyProgressReporter{r: report})
	if err != nil {
		return nil, err
	}
	return &fileZipped{Path: z.Path, Name: z.Name, Size: z.Size, Files: z.Files}, nil
}

func cleanOldZips(base string) { filelocal.CleanOldZips(base) }
