package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	filelocal "github.com/nwverse/persona/server/internal/machineops/local"
	"github.com/nwverse/persona/server/internal/machineops/local/filescan"
)

// fs.find: every file under a directory, as paths relative to it, for the web client's ⌘K file search (docs/web/web.md
// "Command palette"). The client matches them itself; this only lists. In a git repository the list is what git tracks plus
// what it does not ignore, so node_modules and build output are not in it; elsewhere it is a bounded breadth-first
// walk. Both go through the path guard of fs.list: the directory is resolved with realPath, no name that is off limits
// is listed, and the walk never follows a link.
//
// The listing engine lives in machineops/local/filescan; this file keeps the node path resolution, guard, result cache
// and RPC shape.

const (
	// maxFindFiles caps one listing; a bigger tree comes back truncated (walk: the shallowest files first).
	maxFindFiles = filescan.MaxFiles
	// findWalkBudget bounds the walk of a directory that is not a repository.
	findWalkBudget = filescan.WalkBudget
	// findGitBudget bounds git ls-files.
	findGitBudget = filescan.GitBudget
	// findCacheMax is how many directories' lists are kept.
	findCacheMax = 16
)

// findTTL is the cache TTL; the canonical value lives in machineops/local.
var findTTL = filelocal.FindDefaultTTL

// FindResult is the list fs.find returns on the wire. The listing engine lives in
// machineops/local/filescan and returns an encapsulated result; this is the JSON shape.
type FindResult struct {
	Cwd       string   `json:"cwd"`
	Files     []string `json:"files"`
	Truncated bool     `json:"truncated"`
	Source    string   `json:"source"` // "git" or "walk"
}

var finds = filelocal.NewFindCache()

func (n *Node) findScanner() *filescan.Scanner {
	return filescan.NewScanner(n.home, n.offLimitsResolved)
}

func (n *Node) findFiles(ctx context.Context, dir string, limit int) (*FindResult, error) {
	if limit <= 0 || limit > maxFindFiles {
		limit = maxFindFiles
	}
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("empty path")
	}
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		dir = filepath.Join(n.home, strings.TrimPrefix(dir, "~"))
	}
	asked := filepath.Clean(dir)
	real, err := n.realPath(absPath(asked))
	if err != nil {
		return nil, readMissing(explainDenied(asked, n.home, err))
	}
	st, err := os.Stat(real)
	if err != nil {
		return nil, readMissing(explainDenied(asked, n.home, err))
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("not a directory: %s", asked)
	}

	finds.TTL = findTTL
	key := filelocal.FindKey(real, limit)
	e, owner := finds.Get(key, time.Now())
	if owner {
		go func() {
			// Not tied to the first caller's request: others may be waiting on this list.
			lctx, cancel := context.WithTimeout(context.Background(), findGitBudget+findWalkBudget)
			defer cancel()
			res, err := n.listFiles(lctx, real, limit)
			finds.Finish(key, e, res, err, time.Now())
		}()
	}
	if err := e.Wait(ctx); err != nil {
		return nil, err
	}
	if e.Err != nil {
		return nil, e.Err
	}
	cached := e.Res.(*FindResult)
	out := *cached
	out.Cwd = asked
	out.Files = slices.Clone(cached.Files) // the list is shared with later callers
	return &out, nil
}

func (n *Node) listFiles(ctx context.Context, real string, limit int) (*FindResult, error) {
	r := n.findScanner().List(ctx, real, limit)
	return &FindResult{Files: r.Files(), Truncated: r.Truncated(), Source: r.Source()}, nil
}
