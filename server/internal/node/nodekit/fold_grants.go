package nodekit

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/connectorwire"
)

// FoldGrantTable is the node "session × original tool name" grant table for
// folded MCP tool calls (#23568).
//
// When a Claude Code Agent's PermissionRequest card for the
// persona_tool_call / persona_call meta-tool is answered "Always", the grant is
// recorded here under the INNER original tool name (for example todo_list),
// never under the meta-tool name. A later meta-call wrapping the same inner
// name is allowed by the hook directly; a call wrapping a different inner name
// still reaches the phone as its own card. The hook never writes an addRules
// rule for persona_tool_call, so an "Always" answer cannot wildcard every
// folded tool.
//
// The zero value is memory-only (100% backward compatible). Calling BindFile
// enables optional node-local 0600 JSON persistence across restarts of the same
// node; sensitive, credential, unlock/disarm, and high-privilege tools are
// rejected both on Grant and on BindFile load. ClearSession drops one
// conversation's grants when that session is cleared or retired, and persists
// the removal when bound to a file.
const (
	// foldGrantMaxSessions bounds tracked sessions, mirroring hookTurns.
	foldGrantMaxSessions = 512
	// foldGrantMaxNames bounds the granted original names per session. Each
	// grant comes from an explicit "Always" card answer, so the bound is generous;
	// when it is reached a new grant is skipped and the next call asks again
	// (fail closed rather than dropping an existing grant).
	foldGrantMaxNames = 256
	// foldGrantStale is how long a session with no grant activity is retained.
	foldGrantStale = 7 * 24 * time.Hour
	// foldGrantFileVersion is the on-disk JSON schema version.
	foldGrantFileVersion = 1
)

// foldGrantBlockedTools are high-privilege, credential, and interactive tools
// that must never be recorded in FoldGrantTable or persisted across restarts.
var foldGrantBlockedTools = map[string]bool{
	"secret_run":         true,
	"secret_handoff":     true,
	"secret_store":       true,
	"command_input":      true,
	"personal_unlock":    true,
	"auth_relay":         true,
	"ask_user":           true,
	"ui_confirm":         true,
	"urgent_call":        true,
	"phone_home_control": true,
	"computer_run":       true,
	"browser_run":        true,
	"iphone_do":          true,
	"cloud_host_action":  true,
	"machine_redeploy":   true,
	"launcher_import":    true,
	"skill_import":       true,
}

func foldGrantBlocked(innerName string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(innerName))
	if trimmed == "" || foldGrantBlockedTools[trimmed] {
		return true
	}
	if connectorwire.SensitiveWriteName(trimmed) {
		return true
	}
	for _, w := range strings.FieldsFunc(trimmed, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if w == "unlock" || w == "disarm" {
			return true
		}
	}
	return false
}

type persistedFoldGrants struct {
	Version  int                                  `json:"version"`
	Sessions map[string]persistedFoldGrantSession `json:"sessions"`
}

type persistedFoldGrantSession struct {
	Touched time.Time `json:"touched"`
	Names   []string  `json:"names"`
}

// FoldGrantTable is safe for concurrent use by hook goroutines. The zero value
// is ready to use (a Node embeds it by value).
type FoldGrantTable struct {
	mu       sync.Mutex
	saveMu   sync.Mutex // serializes atomic file writes outside mu; lock order is always saveMu -> mu
	path     string
	sessions map[string]map[string]struct{}
	touched  map[string]time.Time
}

// BindFile binds g to a node-local JSON file and loads any valid, non-stale,
// non-blocked grants from it. A missing file returns nil. Corrupt or
// unsupported files fail closed (clearing g and returning an error).
func (g *FoldGrantTable) BindFile(path string) error {
	if g == nil {
		return nil
	}
	g.saveMu.Lock()
	defer g.saveMu.Unlock()

	if path == "" {
		g.mu.Lock()
		g.path = ""
		g.mu.Unlock()
		return nil
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			g.mu.Lock()
			g.path = path
			g.mu.Unlock()
			return nil
		}
		g.mu.Lock()
		g.path = path
		g.sessions = nil
		g.touched = nil
		g.mu.Unlock()
		return err
	}

	var doc persistedFoldGrants
	if err := json.Unmarshal(raw, &doc); err != nil {
		g.mu.Lock()
		g.path = path
		g.sessions = nil
		g.touched = nil
		g.mu.Unlock()
		return fmt.Errorf("parse fold grants: %w", err)
	}
	if doc.Version != foldGrantFileVersion {
		g.mu.Lock()
		g.path = path
		g.sessions = nil
		g.touched = nil
		g.mu.Unlock()
		return fmt.Errorf("unsupported fold grants version %d", doc.Version)
	}

	now := time.Now()
	type candidate struct {
		sid     string
		touched time.Time
		names   map[string]struct{}
	}
	candidates := make([]candidate, 0, len(doc.Sessions))
	for sid, entry := range doc.Sessions {
		if sid == "" || entry.Touched.IsZero() || now.Sub(entry.Touched) > foldGrantStale {
			continue
		}
		names := make(map[string]struct{}, min(len(entry.Names), foldGrantMaxNames))
		for _, name := range entry.Names {
			if name == "" || foldGrantBlocked(name) {
				continue
			}
			if _, exists := names[name]; !exists && len(names) >= foldGrantMaxNames {
				break
			}
			names[name] = struct{}{}
		}
		if len(names) == 0 {
			continue
		}
		candidates = append(candidates, candidate{sid: sid, touched: entry.Touched, names: names})
	}
	// Keep the most recently touched sessions up to foldGrantMaxSessions.
	slices.SortFunc(candidates, func(a, b candidate) int {
		if a.touched.After(b.touched) {
			return -1
		}
		if b.touched.After(a.touched) {
			return 1
		}
		return cmp.Compare(a.sid, b.sid)
	})
	if len(candidates) > foldGrantMaxSessions {
		candidates = candidates[:foldGrantMaxSessions]
	}

	sessions := make(map[string]map[string]struct{}, len(candidates))
	touched := make(map[string]time.Time, len(candidates))
	for _, c := range candidates {
		sessions[c.sid] = c.names
		touched[c.sid] = c.touched
	}

	g.mu.Lock()
	g.path = path
	g.sessions = sessions
	g.touched = touched
	g.mu.Unlock()
	return nil
}

// Grant records that sessionID may call innerName through a fold meta-tool
// without another card. High-privilege and sensitive tools are rejected.
func (g *FoldGrantTable) Grant(sessionID, innerName string) {
	if g == nil || sessionID == "" || innerName == "" || foldGrantBlocked(innerName) {
		return
	}
	now := time.Now()
	g.mu.Lock()
	if g.sessions == nil {
		g.sessions = make(map[string]map[string]struct{})
		g.touched = make(map[string]time.Time)
	}
	names := g.sessions[sessionID]
	if names == nil {
		if len(g.sessions) >= foldGrantMaxSessions {
			g.evictStaleLocked(now)
		}
		if len(g.sessions) >= foldGrantMaxSessions {
			g.evictOldestLocked()
		}
		names = make(map[string]struct{})
		g.sessions[sessionID] = names
	}
	if _, exists := names[innerName]; !exists && len(names) >= foldGrantMaxNames {
		g.mu.Unlock()
		return // fail closed: the next call for this new name asks again
	}
	names[innerName] = struct{}{}
	g.touched[sessionID] = now
	hasPath := g.path != ""
	g.mu.Unlock()
	if hasPath {
		_ = g.persist()
	}
}

// Allow reports whether sessionID has an "Always" grant for innerName.
func (g *FoldGrantTable) Allow(sessionID, innerName string) bool {
	if g == nil || sessionID == "" || innerName == "" || foldGrantBlocked(innerName) {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	names := g.sessions[sessionID]
	if names == nil {
		return false
	}
	_, ok := names[innerName]
	if ok {
		g.touched[sessionID] = time.Now()
	}
	return ok
}

// ClearSession drops every grant for one session (session clear/retire/exit).
// It is safe to call for an unknown session.
func (g *FoldGrantTable) ClearSession(sessionID string) {
	if g == nil || sessionID == "" {
		return
	}
	g.mu.Lock()
	_, existed := g.sessions[sessionID]
	delete(g.sessions, sessionID)
	delete(g.touched, sessionID)
	hasPath := g.path != ""
	g.mu.Unlock()
	if hasPath && existed {
		_ = g.persist()
	}
}

// Clear drops every grant (tests and node shutdown).
func (g *FoldGrantTable) Clear() {
	if g == nil {
		return
	}
	g.mu.Lock()
	had := len(g.sessions) > 0
	g.sessions = nil
	g.touched = nil
	hasPath := g.path != ""
	g.mu.Unlock()
	if hasPath && had {
		_ = g.persist()
	}
}

// Len reports the number of tracked sessions (tests).
func (g *FoldGrantTable) Len() int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.sessions)
}

// Names returns a copy of the granted inner names for one session (tests).
func (g *FoldGrantTable) Names(sessionID string) []string {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	names := g.sessions[sessionID]
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	return out
}

func (g *FoldGrantTable) persist() error {
	g.saveMu.Lock()
	defer g.saveMu.Unlock()

	g.mu.Lock()
	path := g.path
	if path == "" {
		g.mu.Unlock()
		return nil
	}
	now := time.Now()
	doc := persistedFoldGrants{
		Version:  foldGrantFileVersion,
		Sessions: make(map[string]persistedFoldGrantSession, len(g.sessions)),
	}
	for sid, names := range g.sessions {
		at := g.touched[sid]
		if at.IsZero() || now.Sub(at) > foldGrantStale || len(names) == 0 {
			continue
		}
		list := make([]string, 0, len(names))
		for name := range names {
			if !foldGrantBlocked(name) {
				list = append(list, name)
			}
		}
		if len(list) == 0 {
			continue
		}
		slices.Sort(list)
		doc.Sessions[sid] = persistedFoldGrantSession{
			Touched: at.UTC(),
			Names:   list,
		}
	}
	g.mu.Unlock()

	data, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return writeFoldGrantsAtomic(path, data)
}

func writeFoldGrantsAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err = f.Chmod(0o600); err == nil {
		_, err = f.Write(data)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// evictStaleLocked removes sessions quiet for longer than foldGrantStale.
func (g *FoldGrantTable) evictStaleLocked(now time.Time) {
	for id, at := range g.touched {
		if now.Sub(at) > foldGrantStale {
			delete(g.sessions, id)
			delete(g.touched, id)
		}
	}
}

// evictOldestLocked removes the least recently touched session.
func (g *FoldGrantTable) evictOldestLocked() {
	var oldestID string
	var oldestAt time.Time
	for id, at := range g.touched {
		if oldestID == "" || at.Before(oldestAt) {
			oldestID, oldestAt = id, at
		}
	}
	if oldestID != "" {
		delete(g.sessions, oldestID)
		delete(g.touched, oldestID)
	}
}
