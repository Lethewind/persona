package node

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
	cdxdesktop "github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sqlitecli"
)

// The Codex App keeps its threads in <CODEX_HOME>/state_<n>.sqlite (table threads). Since it moved their history into
// thread_history_1.sqlite (history_mode "paginated") it deletes their rollouts, so most chats in its sidebar have none and
// rollouts lists none of them (#3305: 12 of a sidebar's 21 chats were missing from Agents). codexAppThreads reads the rows of
// the chats the sidebar lists (codexAppState.sidebar): one the database has, unarchived, is listed as the sidebar lists it —
// through its rollout while the file is there, whatever its age, else from its row alone (title, directory, last update).
// An id in the sidebar's lists that the database lacks is a chat deleted in the App, which the sidebar does not show either.
//
// The database is read with the system sqlite3, read-only, as the Messages and Cindy readers are (cindybridge.go), also
// while the App has it closed (codexDBTarget). Without sqlite3, without the database, or with a schema these columns are
// not in, nothing more is listed than before.

// codexAppDBRefresh: how often the database is looked at; it is read again only when it or the sidebar's lists changed.
const codexAppDBRefresh = 5 * time.Second

// codexAppSidebarMax bounds the ids put in one query; a sidebar lists far fewer.
const codexAppSidebarMax = 2000

type codexAppThread struct {
	ID             string `json:"id"`
	RolloutPath    string `json:"rolloutPath"`
	Title          string `json:"title"`
	Cwd            string `json:"cwd"`
	Source         string `json:"source"`
	Originator     string `json:"originator"`
	UpdatedAtMs    int64  `json:"updatedAtMs"`
	AttachedParent string `json:"attachedParent"`
	ThreadSource   string `json:"threadSource"`
	Paginated      bool   `json:"-"`
	// Model and Effort are what the App runs the chat with (its model and reasoning_effort columns, #6501): its
	// history in the App's database says neither. Empty in a schema without them.
	Model  string `json:"model"`
	Effort string `json:"effort"`
	// Terminal CLIs have no app-server stream: include the stored items of their running turn too.
	includeRunning bool
	// Pre-parsed origin computed once when read from SQLite so 1s list passes avoid repeating json.Unmarshal.
	parsedOrigin codexOrigin
	originParsed bool
}

func (t codexAppThread) updated() time.Time {
	if t.UpdatedAtMs <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(t.UpdatedAtMs).UTC()
}

// origin is where the thread came from as its database row says, for a row whose rollout is gone (codexThreadOrigin):
// its source is the rollout's session_meta source, a plain string ("vscode", "exec") or a subagent's object
// (codexSourceObject), and every row read is the App's (readCodexAppThreads). It names no root and no start time.
func (t codexAppThread) origin() codexOrigin {
	if t.originParsed {
		return t.parsedOrigin
	}
	return t.computeOrigin()
}

func (t codexAppThread) computeOrigin() codexOrigin {
	ts := strings.TrimSpace(t.ThreadSource)
	source := strings.TrimSpace(t.Source)
	o := codexOrigin{
		desktop:      true,
		agentCreated: ts == "agent_created_thread",
		exec:         source == "exec" || t.Originator == "codex_exec" || strings.HasPrefix(t.Originator, "codex_sdk"),
		sub:          ts == "subagent",
	}
	if !strings.HasPrefix(source, "{") {
		o.sub = o.sub || source == "subagent"
		return o
	}
	var sub bool
	o.parent, o.guardian, sub = codexSourceObject(json.RawMessage(source))
	o.sub = o.sub || sub
	return o
}

type codexAppDB struct {
	at       time.Time // when the database was last looked at
	stamp    string    // the database's files and the sidebar's ids when last read
	realHome string    // realPath(home) when cached, so symlinked and canonical homes match
	byID     map[string]codexAppThread
	archived map[string]bool // thread ids with archived != 0 in state_*.sqlite
	gen      uint64          // incremented whenever byID is updated from SQLite
	// sqliteMissingUntil backs off database reads (and their path Globs) after the system sqlite3 CLI was found absent.
	// Unlike at, this also bounds fresh callers, which otherwise bypass the refresh TTL on every high-frequency re-entry.
	sqliteMissingUntil time.Time
}

type codexAppThreadsCursor struct {
	db  *codexAppDB
	gen uint64
}

var codexAppDBs = struct {
	sync.Mutex
	byHome map[string]*codexAppDB
}{byHome: map[string]*codexAppDB{}}

// codexAppDBGlob is what codexAppDBPath globs with (a test counts the globs).
var codexAppDBGlob = filepath.Glob

// codexAppDBPath is the newest state database in home (state_5.sqlite in 2026-11): its number goes up with its schema.
// The numeric selection rule lives in appdb.StateDBPath; the root glob seam is kept for the list-pass glob count.
func codexAppDBPath(home string) string {
	return appdb.StateDBPath(home, codexAppDBGlob)
}

// codexAppThreads: the database's unarchived rows of the chats the Codex App's sidebar lists, by thread id; nil without
// the App's state or its database. The list is rebuilt every second and asks for each row: within codexAppDBRefresh the
// last answer is given without touching a file. A read that fails keeps the last rows read.
func codexAppThreads(home string) map[string]codexAppThread {
	rows, _ := codexAppThreadsWithCursor(home)
	return rows
}

// cachedCodexAppThreads returns the last indexed App threads for home without touching the filesystem.
func cachedCodexAppThreads(home string) map[string]codexAppThread {
	codexAppDBs.Lock()
	defer codexAppDBs.Unlock()
	if c := codexAppDBs.byHome[home]; c != nil {
		return c.byID
	}
	return nil
}

func codexAppThreadsWithCursor(home string) (map[string]codexAppThread, codexAppThreadsCursor) {
	codexAppDBs.Lock()
	c := codexAppDBs.byHome[home]
	if c == nil {
		c = &codexAppDB{}
		codexAppDBs.byHome[home] = c
	}
	now := time.Now()
	if now.Sub(c.at) < codexAppDBRefresh {
		rows, cur := c.byID, codexAppThreadsCursor{db: c, gen: c.gen}
		codexAppDBs.Unlock()
		return rows, cur
	}
	c.at = now // one caller looks; the others keep the last answer meanwhile
	last, lastStamp, lastGen := c.byID, c.stamp, c.gen
	codexAppDBs.Unlock()

	app := loadCodexAppState(home)
	db := ""
	if app != nil { // the migrated App's sidebar is the database alone: read it even with no legacy ids (#6388)
		db = codexAppDBPath(home)
	}
	stamp := ""
	if db != "" {
		stamp = fileStamp(db) + fileStamp(db+"-wal") + strings.Join(app.sidebar, ",")
	}
	if stamp == lastStamp {
		return last, codexAppThreadsCursor{db: c, gen: lastGen}
	}
	var rows map[string]codexAppThread
	var archived map[string]bool
	if db != "" {
		var err error
		if rows, err = readCodexAppThreads(context.Background(), db, app.sidebar); err != nil {
			return last, codexAppThreadsCursor{db: c, gen: lastGen}
		}
		archived = readCodexArchivedIDs(context.Background(), db)
	}
	realHome := realPath(home)
	codexAppDBs.Lock()
	defer codexAppDBs.Unlock()
	c.gen++
	c.realHome, c.byID, c.archived, c.stamp = realHome, rows, archived, stamp
	return rows, codexAppThreadsCursor{db: c, gen: c.gen}
}

func readCodexArchivedIDs(ctx context.Context, db string) map[string]bool {
	return codexdesktop.ReadArchivedIDs(ctx, db, querySQLite)
}

// cachedCodexArchivedInDBMaps returns the immutable cached archived-id sets for home across both SQLite caches.
// Callers in a list pass look up the sets once per home instead of locking both global caches per thread.
func cachedCodexArchivedInDBMaps(home string) [2]map[string]bool {
	if home == "" {
		return [2]map[string]bool{}
	}
	var real string
	var realResolved bool
	lookup := func(byHome map[string]*codexAppDB) map[string]bool {
		if c := byHome[home]; c != nil {
			return c.archived
		}
		if len(byHome) == 0 {
			return nil
		}
		if !realResolved {
			real = realPath(home)
			realResolved = true
		}
		var merged map[string]bool
		for _, c := range byHome {
			if c == nil || c.realHome != real || len(c.archived) == 0 {
				continue
			}
			if merged == nil {
				merged = c.archived
				continue
			}
			cp := make(map[string]bool, len(merged)+len(c.archived))
			for k, v := range merged {
				cp[k] = v
			}
			for k, v := range c.archived {
				cp[k] = v
			}
			merged = cp
		}
		return merged
	}
	codexAppDBs.Lock()
	appArch := lookup(codexAppDBs.byHome)
	codexAppDBs.Unlock()
	codexPagedDBs.Lock()
	pagedArch := lookup(codexPagedDBs.byHome)
	codexPagedDBs.Unlock()
	return [2]map[string]bool{appArch, pagedArch}
}

// cachedCodexArchivedInDB reports whether the cached state_*.sqlite snapshot for home marks thread archived.
func cachedCodexArchivedInDB(home, thread string) bool {
	if home == "" || thread == "" {
		return false
	}
	maps := cachedCodexArchivedInDBMaps(home)
	return maps[0][thread] || maps[1][thread]
}

func codexDBTarget(db string) string { return sqlitecli.Target(db) }

func fileStamp(path string) string { return codexdesktop.FileStamp(path) }

// readCodexAppThreads reads the unarchived rows of ids (validID only: they are put in the query as they are), plus
// the migrated App's sidebar chats and their subagents, which have no legacy sidebar key (#6388). Exec runs are not
// sidebar chats; subagent rows must stay available so their origin and guardian filters still work once the rollout
// is gone (#8191). Shared app-server chats can carry the paired persona/vscode stamp (#10438).
// That second read is a separate query so a schema without the originator column keeps the explicit
// sidebar answer instead of failing it.
func readCodexAppThreads(ctx context.Context, db string, ids []string) (map[string]codexAppThread, error) {
	// The discovery filter and source classification live in
	// codexdesktop.ReadDiscoverableAppThreads (W10-1a2); the node keeps its
	// registry DTO and the injectable sqlite program seam.
	rows, err := cdxdesktop.ReadDiscoverableAppThreads(ctx, db, ids, codexSQLiteProgram)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]codexAppThread, len(rows))
	for id, r := range rows {
		o := r.Origin()
		byID[id] = codexAppThread{
			ID:             r.ID(),
			RolloutPath:    r.RolloutPath(),
			Title:          r.Title(),
			Cwd:            r.Cwd(),
			Source:         r.Source(),
			Originator:     r.Originator(),
			UpdatedAtMs:    r.UpdatedAtMs(),
			AttachedParent: r.AttachedParent(),
			ThreadSource:   r.ThreadSource(),
			Model:          r.Model(),
			Effort:         r.Effort(),
			includeRunning: r.Running(),
			parsedOrigin: codexOrigin{
				desktop:      true,
				exec:         o.Exec(),
				sub:          o.Sub(),
				guardian:     o.Guardian(),
				parent:       o.Parent(),
				agentCreated: o.AgentCreated(),
				originator:   r.Originator(),
				source:       r.Source(),
			},
			originParsed: true,
		}
	}
	return byID, nil
}

func readCodexThreads(ctx context.Context, db, where string) (map[string]codexAppThread, error) {
	rows, err := appdb.ReadThreads(ctx, db, where, codexSQLiteProgram)
	if err != nil {
		return nil, err
	}
	byID := map[string]codexAppThread{}
	for id, r := range rows {
		t := codexAppThread{
			ID:             r.ID,
			RolloutPath:    r.RolloutPath,
			Title:          r.Title,
			Cwd:            r.Cwd,
			Source:         r.Source,
			Originator:     r.Originator,
			UpdatedAtMs:    r.UpdatedAtMs,
			AttachedParent: r.AttachedParent,
			ThreadSource:   r.ThreadSource,
			Model:          r.Model,
			Effort:         r.Effort,
		}
		t.includeRunning = t.Originator == "codex-tui" || strings.TrimSpace(t.Source) == "cli"
		t.parsedOrigin = t.computeOrigin()
		t.originParsed = true
		byID[id] = t
	}
	return byID, nil
}

// linkCodexSides maps the App's explicit attachment edge into the same public session namespace as subagents.
func (n *Node) linkCodexSides(list []proto.Session) {
	n.linkCodexSidesIn(list, nil)
}

func (n *Node) linkCodexSidesIn(list []proto.Session, pass *codexListPass) {
	if n.codices == nil || len(list) == 0 {
		return
	}
	cfg := n.codexInventory()
	deadline := time.Now().Add(n.codexHomeListBudget())
	var parents map[string]string
	for _, home := range cfg.Homes {
		if pass.homeUnavailable(home) {
			continue
		}
		ok, absent, failure := n.codexListHomeStatus(home, deadline, pass)
		if !ok {
			pass.markHomeUnavailable(home, failure)
			continue
		}
		if absent {
			continue
		}
		for id, row := range cachedCodexAppThreads(home) {
			if !validID(row.AttachedParent) || row.AttachedParent == id {
				continue
			}
			if parents == nil {
				parents = make(map[string]string)
			}
			parents[codexSourceID(home, id, cfg.LegacyHome)] = codexSourceID(home, row.AttachedParent, cfg.LegacyHome)
		}
	}
	linkSideSessions(list, parents)
}

// readCodexAppProjects reads the migrated App's projects and their roots from its state database (#6388): the
// projects the App moved out of local-projects, so a chat's project is still found by its cwd (codexAppState.project).
// A database without these tables or columns answers nothing and leaves the json's projects alone.
func readCodexAppProjects(home string) map[string]codexAppProject {
	db := codexAppDBPath(home)
	if db == "" {
		return nil
	}
	var rows []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Root string `json:"root"`
	}
	if err := querySQLite(context.Background(), db,
		`SELECT p.id AS id, p.name AS name, r.root AS root FROM projects p LEFT JOIN project_roots r ON r.project_id = p.id`, &rows); err != nil {
		return nil
	}
	out := map[string]codexAppProject{}
	type builtProject struct {
		name  string
		roots []string
	}
	built := map[string]*builtProject{}
	for _, r := range rows {
		p := built[r.ID]
		if p == nil {
			p = &builtProject{}
			built[r.ID] = p
		}
		p.name = r.Name
		if root := stripWinExtendedPath(r.Root); root != "" {
			p.roots = append(p.roots, root)
		}
	}
	for id, p := range built {
		out[id] = appdb.NewCodexAppProject(p.name, p.roots)
	}
	return out
}

// querySQLite runs q against a SQLite database with the system sqlite3 and decodes the json rows into into
// (read-only, as readCodexThreads; a WAL database nobody has open is read as it is on disk, codexDBTarget): the Codex
// App's state database, opencode's (usage_opencode.go).
func querySQLite(ctx context.Context, db, q string, into any) error {
	return readSQLiteJSON(ctx, db, nil, into, q)
}

// Queries containing terminal titles can use stdin to keep user text out of the process list.
func readSQLiteJSON(ctx context.Context, db string, input io.Reader, into any, query ...string) error {
	sqlite, err := codexSQLiteProgram()
	if err != nil {
		return err
	}
	return sqlitecli.ReadJSON(ctx, sqlite, db, input, into, query...)
}

// codexAppThreadOf: src is a chat the Codex App's sidebar lists that has no rollout, and its row in the App's database.
func codexAppThreadOf(src codexSource) (codexAppThread, bool) {
	return codexAppThreadOfIn(src, nil)
}

func codexAppThreadOfIn(src codexSource, pass *codexListPass) (codexAppThread, bool) {
	if src.path != "" {
		return codexAppThread{}, false
	}
	t, ok := pass.appThreads(src.home)[src.thread]
	return t, ok
}

func sameOrCompressedRolloutPath(existingPath, rawPath, home, canonical string) bool {
	return appdb.SameOrCompressedRolloutPath(existingPath, rawPath, home, canonical)
}

// registerCodexAppThreads registers the chats the Codex App's sidebar lists, which rollouts misses when their rollout is
// older than its two weeks or gone: with the rollout the App's database names while it exists (including .jsonl.zst
// when Codex compressed a rollout whose SQLite row still points to .jsonl), else with none.
func (n *Node) registerCodexAppThreads(home string, pass *codexListPass) {
	threads, cursor := codexAppThreadsWithCursor(home)
	if len(threads) == 0 || n.codices == nil {
		return
	}
	canonical := canonicalCodexHome(home, n.home)
	if canonical == "" || (n.sessionScope != nil && !sameScopePath(canonical, n.sessionScope.codex)) {
		return
	}
	r := n.codices
	r.mu.Lock()
	if cursor.gen > 0 && len(r.threads) > 0 && r.appThreadsGen[home] == cursor {
		r.mu.Unlock()
		return
	}
	legacy := r.config.LegacyHome
	existing := make(map[string]codexSource, len(threads))
	for _, t := range threads {
		if !validID(t.ID) {
			continue
		}
		id := codexSourceID(canonical, t.ID, legacy)
		if cur, ok := r.threads[id]; ok {
			existing[t.ID] = cur
		}
	}
	r.mu.Unlock()
	for _, t := range threads {
		if !validID(t.ID) {
			continue
		}
		if cur, known := existing[t.ID]; known {
			if cur.path == stripWinExtendedPath(cur.path) &&
				(t.RolloutPath == "" || sameOrCompressedRolloutPath(cur.path, t.RolloutPath, home, canonical)) {
				continue
			}
		}
		path := ""
		if t.RolloutPath != "" {
			if resolved, err := resolveCodexRolloutPath(t.RolloutPath, pass); err == nil {
				path = resolved
				if !pathWithin(path, canonical) {
					// The App names the rollout as it reached its home, which may be through a link (macOS's /var, a
					// linked ~/.codex). The rollout scan registers the same file under the resolved home, so register
					// it resolved too, or the two spellings of one file contend for the chat's path.
					path = realPath(path)
				}
			}
		}
		n.registerCanonicalCodex(canonical, t.ID, path)
	}
	if cursor.gen > 0 {
		r.mu.Lock()
		if r.config.LegacyHome == legacy {
			if r.appThreadsGen == nil {
				r.appThreadsGen = map[string]codexAppThreadsCursor{}
			}
			r.appThreadsGen[home] = cursor
		}
		r.mu.Unlock()
	}
}
