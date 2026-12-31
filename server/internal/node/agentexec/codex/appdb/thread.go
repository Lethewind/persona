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

	// Runtime projection flags (not database columns): paginated history and
	// trailing running items. RebuildOnChange keeps full-revision rebuilds.
	Paginated       bool `json:"-"`
	IncludeRunning  bool `json:"-"`
	RebuildOnChange bool `json:"-"`
	discoverable    bool
}

// MarkDiscoverable records that the row came from the sidebar/migrated-row
// reader, whose origin parsing historically included the desktop stamp.
func (t *threadRow) MarkDiscoverable() { t.discoverable = true }

// Discoverable reports the reader path that produced this row.
func (t threadRow) Discoverable() bool { return t.discoverable }

// Updated returns the row update time in UTC; the zero value when absent.
func (t threadRow) Updated() time.Time {
	if t.UpdatedAtMs <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(t.UpdatedAtMs).UTC()
}

// SidebarMax bounds the ids put in one query; a sidebar lists far fewer.
const SidebarMax = 2000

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

func hasJSONLSuffix(s string) bool {
	if runtime.GOOS == "windows" {
		return len(s) >= len(".jsonl") && strings.EqualFold(s[len(s)-len(".jsonl"):], ".jsonl")
	}
	return strings.HasSuffix(s, ".jsonl")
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
		a, b = filepath.Clean(a), filepath.Clean(b)
		if runtime.GOOS == "windows" {
			return strings.EqualFold(a, b)
		}
		return a == b
	}
	matches := func(existing, candidate string) bool {
		return samePath(existing, candidate) || (hasJSONLSuffix(candidate) && samePath(existing, candidate+".zst"))
	}
	cleanExisting := filepath.Clean(existingPath)
	cleanRaw := filepath.Clean(rawPath)
	if matches(cleanExisting, cleanRaw) {
		return true
	}
	if home == "" || canonical == "" {
		return false
	}
	cleanHome := filepath.Clean(home)
	cleanCanon := filepath.Clean(canonical)
	if samePath(cleanHome, cleanCanon) {
		return false
	}
	rewrite := func(p string) string {
		if !localpath.Within(p, cleanHome) {
			return p
		}
		rel, err := filepath.Rel(cleanHome, p)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return p
		}
		if rel == "." {
			return cleanCanon
		}
		return filepath.Join(cleanCanon, rel)
	}
	return matches(rewrite(cleanExisting), rewrite(cleanRaw))
}
