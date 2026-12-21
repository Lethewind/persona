package codexdesktop

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/codex/appdb"
)

// AppThreadRow is the node-free view of one Codex App threads-table row plus
// its pre-parsed source origin. Fields stay unexported (the library package
// keeps its exported-record count at zero); the node adapter reads them through
// accessors and maps them onto its registry DTO.
type AppThreadRow struct {
	id             string
	rolloutPath    string
	title          string
	cwd            string
	source         string
	originator     string
	updatedAtMs    int64
	attachedParent string
	threadSource   string
	model          string
	effort         string

	// running reports whether the row is a terminal CLI whose stored running
	// turn items must be projected even without an app-server stream.
	running bool

	origin OriginClass
}

// OriginClass is the parsed source classification for a database row.
type OriginClass struct {
	exec         bool
	sub          bool
	guardian     bool
	parent       string
	agentCreated bool
}

// Exec reports a one-shot exec/SDK background run.
func (o OriginClass) Exec() bool { return o.exec }

// Sub reports a subagent row.
func (o OriginClass) Sub() bool { return o.sub }

// Guardian reports a Codex internal guardian approval review.
func (o OriginClass) Guardian() bool { return o.guardian }

// Parent returns the spawn-parent thread id for a subagent source.
func (o OriginClass) Parent() string { return o.parent }

// AgentCreated reports an agent_created_thread row.
func (o OriginClass) AgentCreated() bool { return o.agentCreated }

// ID returns the thread id.
func (t AppThreadRow) ID() string { return t.id }

// RolloutPath returns the row's rollout path.
func (t AppThreadRow) RolloutPath() string { return t.rolloutPath }

// Title returns the row title.
func (t AppThreadRow) Title() string { return t.title }

// Cwd returns the row working directory.
func (t AppThreadRow) Cwd() string { return t.cwd }

// Source returns the raw source field.
func (t AppThreadRow) Source() string { return t.source }

// Originator returns the raw originator field.
func (t AppThreadRow) Originator() string { return t.originator }

// UpdatedAtMs returns the update timestamp in epoch milliseconds.
func (t AppThreadRow) UpdatedAtMs() int64 { return t.updatedAtMs }

// AttachedParent returns the attached-thread parent id.
func (t AppThreadRow) AttachedParent() string { return t.attachedParent }

// ThreadSource returns the raw threadSource field.
func (t AppThreadRow) ThreadSource() string { return t.threadSource }

// Model returns the App-database model.
func (t AppThreadRow) Model() string { return t.model }

// Effort returns the App-database reasoning effort.
func (t AppThreadRow) Effort() string { return t.effort }

// Running reports a terminal CLI row whose running turn items are projected.
func (t AppThreadRow) Running() bool { return t.running }

// Origin returns the parsed source classification.
func (t AppThreadRow) Origin() OriginClass { return t.origin }

// Program resolves the sqlite3 executable for appdb reads.
type Program = appdb.Program

// ReadDiscoverableAppThreads mirrors the node readCodexAppThreads rule:
// explicit sidebar ids stay authoritative; the migrated query adds only rows
// whose origin is a desktop/work/CLI conversation or a subagent/guardian
// record the hierarchy needs. The sqlite program is injected.
func ReadDiscoverableAppThreads(ctx context.Context, db string, explicitIDs []string, resolve Program) (map[string]AppThreadRow, error) {
	byID := map[string]AppThreadRow{}
	if len(explicitIDs) > 0 {
		where := `archived = 0 AND id IN ('` + strings.Join(explicitIDs, "', '") + `')`
		rows, err := appdb.ReadThreads(ctx, db, where, resolve)
		if err != nil {
			return nil, err
		}
		for id, r := range rows {
			byID[id] = NewAppThreadRow(r)
		}
	}
	migratedWhere := `archived = 0 AND (
		(originator IN ('Codex Desktop', 'codex_work_desktop', 'codex-tui') AND source != '' AND source != 'exec')
		OR (originator = 'persona' AND source = 'vscode')
	)`
	migrated, err := appdb.ReadThreads(ctx, db, migratedWhere, resolve)
	if err == nil {
		for id, r := range migrated {
			t := NewAppThreadRow(r)
			// Subagent metadata is needed for parent folding and guardian
			// suppression. Other inferred sources are not desktop or terminal
			// conversations; explicit sidebar IDs remain authoritative.
			if !DiscoverMigratedThread(t.Originator(), t.Source(), t.origin) {
				continue
			}
			if _, ok := byID[id]; !ok {
				byID[id] = t
			}
		}
	}
	return byID, nil
}

// DiscoverMigratedThread is the Go acceptance rule for a row returned by the
// broad migrated SQL query.
func DiscoverMigratedThread(originator, source string, o OriginClass) bool {
	return originator == "codex-tui" || strings.TrimSpace(source) == "cli" ||
		strings.TrimSpace(source) == "vscode" || o.sub
}

// InMigratedQuery mirrors the broad migrated query's WHERE gate: the SQL only
// returns desktop/work/CLI origins with a non-exec source, plus Persona-started
// vscode rows. The Go filter then applies DiscoverMigratedThread.
func InMigratedQuery(originator, source string) bool {
	return (originator == "Codex Desktop" || originator == "codex_work_desktop" || originator == "codex-tui") &&
		source != "" && source != "exec" ||
		originator == "persona" && source == "vscode"
}

// NewAppThreadRow maps an appdb thread row onto the core DTO and pre-parses
// its source origin. appdb.ReadThreads returns its unexported row type whose
// fields are exported, so the mapping stays type-safe without exporting a new
// record from appdb.
func NewAppThreadRow(r appdb.ThreadRow) AppThreadRow {
	o := ParseAppRowOrigin(r.ThreadSource, r.Source, r.Originator)
	return AppThreadRow{
		id:             r.ID,
		rolloutPath:    r.RolloutPath,
		title:          r.Title,
		cwd:            r.Cwd,
		source:         r.Source,
		originator:     r.Originator,
		updatedAtMs:    r.UpdatedAtMs,
		attachedParent: r.AttachedParent,
		threadSource:   r.ThreadSource,
		model:          r.Model,
		effort:         r.Effort,
		running:        r.Originator == "codex-tui" || strings.TrimSpace(r.Source) == "cli",
		origin:         o,
	}
}

// ParseAppRowOrigin classifies a threads-table row's source exactly as the node
// codexAppThread.computeOrigin did: desktop-origin rows, exec/SDK background
// runs, plain/subagent sources and JSON source objects (guardian reviews).
func ParseAppRowOrigin(threadSource, source, originator string) OriginClass {
	ts := strings.TrimSpace(threadSource)
	src := strings.TrimSpace(source)
	o := OriginClass{
		exec:         source == "exec" || originator == "codex_exec" || strings.HasPrefix(originator, "codex_sdk"),
		sub:          ts == "subagent",
		agentCreated: ts == "agent_created_thread",
	}
	if !strings.HasPrefix(src, "{") {
		o.sub = o.sub || src == "subagent"
		return o
	}
	parent, guardian, sub := ParseCodexSourceObject([]byte(src))
	o.parent, o.guardian, o.sub = parent, guardian, o.sub || sub
	return o
}
