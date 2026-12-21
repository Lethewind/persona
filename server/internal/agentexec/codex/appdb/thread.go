package appdb

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/sqlitecli"
)

// ThreadRow is the exported alias of the decoded threads-table row. The row
// type stays unexported so the library package's exported-record count stays
// zero; adapters in sibling packages map its exported fields through the alias.
type ThreadRow = threadRow

// threadRow is one row of the Codex App threads table as the reader decodes it. The
// JSON tags are the exact camelCase column aliases the historical query produced.
type threadRow struct {
	ID             string `json:"id"`
	RolloutPath    string `json:"rolloutPath"`
	Title          string `json:"title"`
	Cwd            string `json:"cwd"`
	Source         string `json:"source"`
	Originator     string `json:"originator"`
	UpdatedAtMs    int64  `json:"updatedAtMs"`
	AttachedParent string `json:"attachedParent"`
	ThreadSource   string `json:"threadSource"`
	Model          string `json:"model"`
	Effort         string `json:"effort"`
}

// dbColsCache remembers the SELECT column variant that worked for a database path.
var dbColsCache sync.Map // db path -> working SELECT variant index

// ReadThreads runs the threads-table query for the given WHERE clause, probing the
// column-set variants older/newer Codex schemas need and remembering the winner per
// database. Paths are Windows-extended-prefix stripped before return.
func ReadThreads(ctx context.Context, db, where string, resolve Program) (map[string]threadRow, error) {
	sqlite, err := resolve()
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	q := func(settings string) string {
		// Native threads can store the whole opening prompt in title. Project unnamed titles before caching or sending them.
		return `SELECT id, rollout_path AS rolloutPath, COALESCE(NULLIF(name, ''), substr(title, 1, 256)) AS title, cwd, source, ` +
			`COALESCE(NULLIF(updated_at_ms, 0), updated_at * 1000) AS updatedAtMs` + settings + ` FROM threads WHERE ` + where
	}
	target := sqlitecli.Target(db)
	const settings = ", COALESCE(model, '') AS model, COALESCE(reasoning_effort, '') AS effort"
	const attached = ", attached_thread_parent_id AS attachedParent"
	query := func(columns string) ([]byte, error) {
		cmd := exec.CommandContext(cctx, sqlite, "-readonly", "-bail", "-json", "-cmd", ".timeout 2000", target, q(columns))
		sqlitecli.HideWindow(cmd)
		return cmd.Output()
	}
	const origin = ", COALESCE(originator, '') AS originator"
	const threadSource = ", COALESCE(thread_source, '') AS threadSource"
	// Desktop builds added settings, origin, thread source and side-chat ownership in different schema versions.
	// Try the richest column set first and remember which one this database accepted.
	variants := [...]string{
		settings + origin + threadSource + attached, settings + origin + attached, settings + origin + threadSource, settings + origin,
		settings + attached, origin + attached, origin, settings, attached, "",
	}
	start, _ := dbColsCache.Load(db)
	s0, _ := start.(int)
	var out []byte
	for i := range variants {
		idx := (s0 + i) % len(variants)
		out, err = query(variants[idx])
		if err == nil {
			if idx != s0 {
				dbColsCache.Store(db, idx)
			}
			break
		}
		if cctx.Err() != nil { // a timeout fails every variant; do not try the rest
			break
		}
	}
	if err != nil {
		return nil, err
	}
	byID := map[string]threadRow{}
	if len(bytes.TrimSpace(out)) == 0 { // no row: none of the sidebar's chats is in the database
		return byID, nil
	}
	var rows []threadRow
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, err
	}
	for _, r := range rows {
		r.RolloutPath = localpath.StripWinExtendedPath(r.RolloutPath)
		r.Cwd = localpath.StripWinExtendedPath(r.Cwd)
		byID[r.ID] = r
	}
	return byID, nil
}

// SameOrCompressedRolloutPath reports whether an existing rollout path names the same
// file as rawPath (or its .zst-compressed form), including a home-relative rewrite to
// the canonical home.
func SameOrCompressedRolloutPath(existingPath, rawPath, home, canonical string) bool {
	existingPath = localpath.StripWinExtendedPath(existingPath)
	rawPath = localpath.StripWinExtendedPath(rawPath)
	home = localpath.StripWinExtendedPath(home)
	canonical = localpath.StripWinExtendedPath(canonical)
	if existingPath == "" || rawPath == "" {
		return false
	}
	samePath := func(a, b string) bool {
		if runtime.GOOS == "windows" {
			return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
		}
		return a == b
	}
	if samePath(existingPath, rawPath) || (strings.HasSuffix(rawPath, ".jsonl") && samePath(existingPath, rawPath+".zst")) {
		return true
	}
	cleanHome := filepath.Clean(home)
	cleanRaw := filepath.Clean(rawPath)
	if home != "" && canonical != "" && !samePath(cleanHome, canonical) && localpath.Within(cleanRaw, cleanHome) && len(cleanRaw) >= len(cleanHome) {
		canon := canonical + cleanRaw[len(cleanHome):]
		if samePath(existingPath, canon) || (strings.HasSuffix(canon, ".jsonl") && samePath(existingPath, canon+".zst")) {
			return true
		}
	}
	return false
}
