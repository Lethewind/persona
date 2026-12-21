package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A component of the assistant (#22547) may keep test hooks: entry points that only the old package's integration
// tests use, because those tests still run the component through the whole Service. They are a debt of the move, not
// part of the component's surface, so each one has to go as the tests that use it move into the component. Two rules
// hold that: production code never calls one, and a PR may only remove them.
//
// The hooks of one component live in one file of their own, hooks.go, so the rules read them from the source; the few
// whose names production code also uses for other things are listed by name instead (componentTestEntries).

// componentHooks are the components whose hooks.go a PR may only shrink: the file, and how many declarations it has
// now (top-level functions and methods, each counted once). Lower the count in the PR that removes one; never raise
// it. A new component with hooks adds a row.
var componentHooks = []struct {
	file  string
	decls int
}{
	{"internal/assistant/knowledge/hooks.go", 3},      // the root's iMessage, recording- and knowledge-history-module tests (#22547, #22701)
	{"internal/assistant/models/hooks.go", 8},         // the root's integration tests that seed the models' state, and TestMain's rediscovery waits (#23574)
	{"internal/assistant/views/hooks.go", 10},         // the root's integration tests on the views' state and retry waits (#23800), and the view errors' bounds (#7891)
	{"internal/assistant/schedule/hooks.go", 7},       // the root's integration tests that seed the schedule's state, set its two clocks and its turn poll (#23799)
	{"internal/assistant/availability/hooks.go", 2},   // the root's integration tests that read the owner's waits through the Service (#24055)
	{"internal/assistant/inboxtranslate/hooks.go", 2}, // the root's mail translation test that empties the translation cache, and the stream tests' two waits (#7891)
	{"internal/assistant/durablehistory/hooks.go", 7}, // the root's history tests: the book's clock, probes, retries, read bound and stores in flight (#7891)
	{"internal/assistant/urgentcall/hooks.go", 3},     // the root's urgent-call and review-call tests: the loop's due steps, the default settings and the day's count (#7891)
	{"internal/assistant/agentnaming/hooks.go", 10},   // the root's naming tests that seed and read the ledger and wait on the passes (#7891)
	{"internal/assistant/ownerstyle/hooks.go", 11},    // the root's tone and style sample tests: the tone model they fake, the lookup's timeout, two lookups, the samples' six bounds and the tone's purpose (#7891)
	{"internal/assistant/topics/hooks.go", 9},         // the root's topic integration tests: the worker book, the model, the organization's steps and the material budget (#7891)
	{"internal/assistant/logicalhistory/hooks.go", 4}, // the root's branch tests: the rewind switch, a branch's snapshot and commit, a send's edit group (#7891)
	{"internal/assistant/rulebooks/hooks.go", 9},      // the root's view tests: a push, a change, the pending views, the push, the debounce and the reasons; the factbooks settings test's read (#7891)
	{"internal/assistant/convswitch/hooks.go", 6},     // the root's switch tests that run a batch or an item and seed or read the saved state (#7891)
	{"internal/assistant/searchindex/hooks.go", 18},   // the root's search tests: the index's fakes, its sweep, reads and answers, its cursors (made and read), retries and lock (#7891)
	{"internal/assistant/readiness/hooks.go", 8},      // the root's readiness tests: the record's key and the steps' words, the probe's waits, a probe and its target, a reply's evidence (#7891)
	{"internal/assistant/northstar/hooks.go", 20},     // the root's north-star tests: the records' words, the readout's query and reads, the command's day, and the two flags (#7891)
	{"internal/assistant/undelivered/hooks.go", 11},   // the root's kept-message tests: a pass, a send, a change under the held lock and one that takes it, the count, a drop, a delivery, the signed-out error, the compaction wait, a revocation and a look's outcome (#7891)
	{"internal/assistant/notifylog/hooks.go", 2},      // the root's notification tests: the log's setting key and a restart's forgetting (#7891)
	{"internal/assistant/fleetlive/hooks.go", 12},     // the root's fleet tests: the snapshot, the inputs a round reads, the telling, the Live Activity's and the summary's builds, and a round of their own and its type (#7891)
	{"internal/assistant/memorydream/hooks.go", 7},    // the root's memory dreaming tests: the two passes, a tick, the recovery, a change's preparation, the style's checkpoint key and its entity cap (#7891)
	{"internal/assistant/convattention/hooks.go", 2},  // the root's attention tests that run the scan through the session lists: a revision's cached verdict and its type (#7891)
	{"internal/assistant/sessionreview/hooks.go", 16}, // the root's session review tests: the book's key and stored form, a review's id prefix, the send answer, the delivery mark, two answered states, a lost write's error, a restart's forgetting, the runs a turn end holds, a review written, failed, finished or answered, and two lookups (#7891)
	{"internal/assistant/healthtell/hooks.go", 6},     // the root's Tell Health tests: a round and a delivery on their own store, the store's interface, the training chat's setting and pointer, and the retry interval (#7891)
	{"internal/assistant/task/recovery/hooks.go", 1},  // the root's restart recovery test: the delivery's session check (#7891)
	{"internal/assistant/notifygate/hooks.go", 2},     // the root's live-round test: the owner-subscribed task the gate finds for a conversation; the root's quiet tests: the low-distraction switch's override (#7891)
	{"internal/assistant/infotag/hooks.go", 2},        // the root's tagging tests: the turn's budget, and a conversation tagged by the model, an agent or the user (#7891)
	{"internal/assistant/suggestnext/hooks.go", 2},    // the root's suggestion tests: the call-end knob and the reported step (#7891)
	// the root's category tests: the model's pick they fake, the idle queue they wait for and a model call of their
	// own (#7891)
	{"internal/assistant/todo/categories/hooks.go", 3},
	{"internal/assistant/exttranscribe/hooks.go", 4}, // the root's transcription tests: a job's times and most audio, the jobs held, and an end to them all (#7891)
	{"internal/assistant/workouts/hooks.go", 1},      // the root's workout tests: an upload's write without the route (#7891)
	// the root's password card and 1Password store tests: the outcome's shape and its five statuses, the output's
	// bound and the store's arguments (#7891)
	{"internal/assistant/secrets/hooks.go", 8},
	{"internal/assistant/owndb/hooks.go", 1}, // the root's second database name test, kept in its registered path (#7891)
	// the root's review call test: how long a review call is listed at the longest, when the next call is over, and
	// the sweep's stop (#7891)
	{"internal/assistant/livecalls/hooks.go", 3},
	// the root's place tests: the bound on the places the limit test fills up to, and the book a use takes (#7891)
	{"internal/assistant/savedplaces/hooks.go", 2},
	// the root's busy Lark /agent conversation test: the one switch it queues (#7891)
	{"internal/assistant/larkagentmodel/hooks.go", 1},
	// the root's scheduled work queue test: the settings of the shared resources' definitions and of a resource's
	// mirror it seeds (#7891)
	{"internal/assistant/sharedresources/hooks.go", 2},
	// the root's BotMux owner suggestions test: the suggestion it decodes and the fan-out's bound (#7891)
	{"internal/assistant/botmuxowner/hooks.go", 2},
	// the root's question read marks test: the bounds of one POST it goes one past (#7891)
	{"internal/assistant/questionreads/hooks.go", 2},
	// the root's missing reply test after a restart: the recheck of one conversation, run at once (#7891)
	{"internal/assistant/missingreply/hooks.go", 1},
	// the root's dictation stop test: the stop's wait it shortens (#7891)
	{"internal/assistant/dictationsocket/hooks.go", 1},
	// the root's MCP wait tests: a push on a call's reporter, whether a context has one and whether a call is still
	// live (#7891)
	{"internal/assistant/mcpwaitreport/hooks.go", 3},
	// the root's side chat tests: the question and the answer, the opening, a refusal's status and code, and the
	// nodes' announcement (#7891)
	{"internal/assistant/aside/hooks.go", 5},
	// the root's member hub computer test: the kind it gives that computer (#7891)
	{"internal/assistant/authrelay/hooks.go", 1},
	// the root's attachment copy test: the most one attachment may weigh, which it goes one past (#7891)
	{"internal/assistant/attachments/hooks.go", 1},
	// the root's adapter inventory test: an inventory's expiry, so the next listing asks the computer again (#7891)
	{"internal/assistant/nodeadapters/hooks.go", 1},
	// the root's skill import tool tests: the tool's arguments they send and its answer they read (#7891)
	{"internal/assistant/skillimport/hooks.go", 2},
	// the root's storage checks test: the kinds and statuses a capture may have (#7891). The sort-round/batch hooks
	// moved with the write engine to internal/modules/captures behind internal/captureshost in PR-C3 (#35361); the
	// last root integration tests migrate onto the module in PR-C5.
	{"internal/assistant/captures/hooks.go", 2},
	// the root's attention mode tests: the mode's clock, a stored write, the stored mode and one turn of the loop
	// (#7891)
	{"internal/assistant/attentionmode/hooks.go", 4},
	// the root's machine handoff tests: a request queued, a pass of the loop and a step saved (#7891)
	{"internal/assistant/machinehandoff/hooks.go", 3},
	// the root's agents switch tests: a queued switch and its generation, the queue's setting key and a switch's key,
	// the queue's state read, seeded, put and changed, its load and save, a switch queued, a pass of the queue and an
	// agent's plan (#7891)
	{"internal/assistant/agentswitch/hooks.go", 13},
	// the root's native archive tests: the records' setting key, the records' read after a restart, a book read with
	// one pending archive, and one call of the worker (#7891)
	{"internal/assistant/nativearchive/hooks.go", 4},
	// the root's reversible settings test: which cards an extension's token is not shown (#7891)
	{"internal/assistant/feed/hooks.go", 1},
	// the root's ledger tests: the node's answer to the same-machine proof (#7891)
	{"internal/assistant/entries/hooks.go", 1},
	// the root's meeting room test: the recordings at a calendar item (#7891)
	{"internal/assistant/kbtools/hooks.go", 1},
	// the root's Agents display, list view, naming, highlights and Lark card tests: the six settings keys they seed
	// and read; its Agent-introduced Unread tests: the quiet mode's cache they read and set (#7891)
	{"internal/assistant/agentprefs/hooks.go", 8},
	// the root's card decision tests: a card's scope, tags and expiry, and how long a decision is kept (#7891)
	{"internal/assistant/entrysources/hooks.go", 2},
	// the root's finished-push tests: a followed turn's generation and start (#33595)
	{"internal/assistant/donealert/hooks.go", 2},
}

const componentHooksHint = "move the test that needs it into the component's own package and delete the hook " +
	"(docs/server/architecture.md \"The assistant root package\")"

// TestComponentTestHooksOnlyShrink fails when a component's hooks.go declares more than its row allows, and reports
// a row whose count is too high so it is lowered as the hooks go.
func TestComponentTestHooksOnlyShrink(t *testing.T) {
	for _, c := range componentHooks {
		names := componentHookNames(t, c.file)
		switch {
		case len(names) > c.decls:
			t.Errorf("RULE component-test-hooks %s declares %d test hooks, limit %d (%s) WHY a hook is only there "+
				"until the test that needs it moves into the component FIX %s", c.file, len(names), c.decls,
				strings.Join(names, ", "), componentHooksHint)
		case len(names) < c.decls:
			t.Errorf("%s is down to %d test hooks: lower its row in componentHooks from %d, so it cannot grow back",
				c.file, len(names), c.decls)
		}
	}
}

// TestComponentTestHooksAreNotCalledInProduction fails when a non-test file outside the component's own package
// names one of its test hooks: a hook production code calls can never be deleted.
//
// Every production file is parsed once for all the rows (productionHookSelectors), not once per row: a walk per row
// parsed the tree 37 times, about two minutes (#30098). The reports, their number and their order are the ones a walk
// per row gave: row by row, then file by file in walk order, then selector by selector, and the test still stops at
// the first row whose hooks.go cannot be read and at the first file a row would read that does not parse.
func TestComponentTestHooksAreNotCalledInProduction(t *testing.T) {
	// The hook names of the rows up to the first whose hooks.go cannot be read; componentHookNames stops the test there
	// below, after the rows before it have reported, as a walk per row did.
	var hooks []string
	for _, c := range componentHooks {
		names, ok := readableHookNames(c.file)
		if !ok {
			break
		}
		hooks = append(hooks, names...)
	}
	files := productionHookSelectors(hooks)
	for _, c := range componentHooks {
		names := componentHookNames(t, c.file)
		pkgDir := filepath.Join(serverDir, filepath.Dir(c.file))
		for _, f := range files {
			if !f.walkErr && f.dir == pkgDir {
				continue
			}
			if f.err != nil {
				t.Fatal(f.err)
			}
			for _, name := range f.names {
				if slices.Contains(names, name) {
					t.Errorf("RULE component-test-hooks %s names %s, a test hook of %s WHY production code that calls a "+
						"hook keeps it alive forever FIX %s", f.rel, name, c.file, componentHooksHint)
				}
			}
		}
	}
}

// hookSelectors is what productionHookSelectors keeps of one production file: its path relative to the server
// module, its directory, and the names of its selectors that name a hook, in the order ast.Inspect meets them; or the
// error that reading it gave. A walk error (walkErr) stops every row, a parse error every row but the file's own.
type hookSelectors struct {
	rel, dir string
	names    []string
	err      error
	walkErr  bool
}

// productionHookSelectors walks the non-test Go files under internal/ once, testdata skipped, as
// productionFilesOutside does, and keeps of each the selectors that name one of hooks. A file that names none is
// dropped, so only one file's syntax tree is held at a time. The walk stops at its first walk error, which every row
// would meet; it goes on past a file that does not parse, which the rows of that file's own package skip.
func productionHookSelectors(hooks []string) []hookSelectors {
	want := map[string]bool{}
	for _, h := range hooks {
		want[h] = true
	}
	var out []hookSelectors
	err := filepath.WalkDir(filepath.Join(serverDir, "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			out = append(out, hookSelectors{dir: filepath.Dir(path), err: err})
			return nil
		}
		var names []string
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && want[sel.Sel.Name] {
				names = append(names, sel.Sel.Name)
			}
			return true
		})
		if len(names) > 0 {
			rel, _ := filepath.Rel(serverDir, path)
			out = append(out, hookSelectors{rel: rel, dir: filepath.Dir(path), names: names})
		}
		return nil
	})
	if err != nil {
		out = append(out, hookSelectors{err: err, walkErr: true})
	}
	return out
}

// productionFilesOutside hands fn each non-test Go file under internal/ outside pkg (relative to the server module),
// parsed, with its path relative to the server module; testdata is skipped.
func productionFilesOutside(t *testing.T, pkg string, fn func(rel string, f *ast.File)) {
	t.Helper()
	pkgDir := filepath.Join(serverDir, pkg)
	err := filepath.WalkDir(filepath.Join(serverDir, "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || filepath.Dir(path) == pkgDir {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(serverDir, path)
		fn(rel, f)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// componentHookNames are the names hooks.go declares: its top-level functions and its methods, each once.
func componentHookNames(t *testing.T, file string) []string {
	t.Helper()
	path := filepath.Join(serverDir, file)
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v (a component that has no hooks left takes its row off componentHooks)", file, err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	return hookFileNames(f)
}

// readableHookNames is componentHookNames without a test: ok is false where componentHookNames would stop the test.
func readableHookNames(file string) (names []string, ok bool) {
	path := filepath.Join(serverDir, file)
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, false
	}
	return hookFileNames(f), true
}

// hookFileNames are the names f declares at top level (functions and methods but init, types, variables and
// constants), sorted, each once.
func hookFileNames(f *ast.File) []string {
	var out []string
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Name.Name != "init" {
				out = append(out, d.Name.Name)
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					out = append(out, s.Name.Name)
				case *ast.ValueSpec:
					for _, id := range s.Names {
						out = append(out, id.Name)
					}
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Some test hooks cannot live in hooks.go: entry points production code called until the kernel took their calls
// over (#22702), so their callers outside the component are now only the root's integration tests, and whose names
// production code also uses for other things (http.Request, Registry.Event, a span's End), where the name check above
// would report them all. They are listed here by name instead, and the same two rules hold: a PR may only take one
// off, and production code outside the component never calls one on the field the root package keeps it in.

// componentTestEntries are the components' test hooks outside hooks.go: the component's package, the root Service's
// field that holds it, and exactly the names. Take a name off in the PR that deletes or unexports it; never add one.
var componentTestEntries = []struct {
	pkg   string
	field string
	names []string
}{
	// The root's kb tests and knowledge_ui_test.go ask Request, Event and RPCRequest what the kernel answers since
	// #22702, and its tests that build a Service end the knowledge base with End, which the kernel runs as BusHub.Serve
	// returns: they go once those tests ask the kernel (Registry.Answer, Event, Stopped) or move into the component.
	{"internal/assistant/knowledge", "knowledge", []string{"End", "Event", "RPCRequest", "Request"}},
}

const componentTestEntriesHint = "call the kernel's slot instead (seam.Registry.Answer, Event, Stopped; " +
	"docs/server/architecture.md \"The assistant root package\")"

// TestComponentTestEntriesOnlyShrink fails when the component's package no longer declares a listed name as a
// function or method, so the list is lowered as the entries go.
func TestComponentTestEntriesOnlyShrink(t *testing.T) {
	for _, c := range componentTestEntries {
		declared := packageFuncNames(t, c.pkg)
		for _, name := range c.names {
			if !slices.Contains(declared, name) {
				t.Errorf("%s no longer declares %s: take it off componentTestEntries, so it cannot come back", c.pkg, name)
			}
		}
	}
}

// TestComponentTestEntriesAreNotCalledInProduction fails when a non-test file outside the component's package names
// one of its listed entries on the root's field for it (s.knowledge.Request): an entry production code calls can never
// be deleted. The guard finds a planted call, and not the same names on anything else.
func TestComponentTestEntriesAreNotCalledInProduction(t *testing.T) {
	for _, c := range componentTestEntries {
		productionFilesOutside(t, c.pkg, func(rel string, f *ast.File) {
			for _, sel := range testEntryCalls(f, c.field, c.names) {
				t.Errorf("RULE component-test-hooks %s names %s.%s, a test hook of %s WHY production code that calls "+
					"a hook keeps it alive forever FIX %s", rel, c.field, sel.Sel.Name, c.pkg, componentTestEntriesHint)
			}
		})
	}
	f, err := parser.ParseFile(token.NewFileSet(), "planted.go", "package assistant\n\n"+
		"func (b *BusHub) Serve(r *http.Request) {\n\tdefer b.svc.knowledge.End()\n"+
		"\tb.svc.kernel.Event(r.Context(), \"x\", nil)\n\tspan.End()\n}\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	got := testEntryCalls(f, "knowledge", []string{"End", "Event", "Request"})
	if len(got) != 1 || got[0].Sel.Name != "End" {
		t.Errorf("the guard finds %d calls in a planted b.svc.knowledge.End, want that one alone", len(got))
	}
}

// testEntryCalls are the selectors under f that name one of names on a field called field (x.field.Name).
func testEntryCalls(f *ast.File, field string, names []string) []*ast.SelectorExpr {
	var out []*ast.SelectorExpr
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || !slices.Contains(names, sel.Sel.Name) {
			return true
		}
		if x, ok := sel.X.(*ast.SelectorExpr); ok && x.Sel.Name == field {
			out = append(out, sel)
		}
		return true
	})
	return out
}

// packageFuncNames are the functions and methods the non-test files of pkg (relative to the server module) declare.
func packageFuncNames(t *testing.T, pkg string) []string {
	t.Helper()
	dir := filepath.Join(serverDir, pkg)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("%s: %v (a component that has no test entries left takes its row off componentTestEntries)", pkg, err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, e.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok {
				out = append(out, fn.Name.Name)
			}
		}
	}
	return out
}

// The names the root package still re-exports from a component's package, in the one file that holds them: the file
// only shrinks (docs/server/architecture.md "The assistant root package"), so the names are listed here and a PR may
// only take one off. A type that moves down later is named from the package it moved to, where it is used; the root
// ratchet counts files and fields, not alias specs, so without this list a PR could grow the file and pass.

// componentAliases are the alias files and exactly the names each declares now.
var componentAliases = []struct {
	file  string
	names []string
}{
	{"internal/assistant/aliases_platform.go", []string{"Store"}}, // the platform base (#22547)
}

// TestComponentAliasesOnlyShrink fails when an alias file declares a name its row does not, and reports a row with a
// name the file no longer declares so it is taken off.
func TestComponentAliasesOnlyShrink(t *testing.T) {
	for _, a := range componentAliases {
		got := componentHookNames(t, a.file)
		want := slices.Sorted(slices.Values(a.names))
		for _, name := range got {
			if !slices.Contains(want, name) {
				t.Errorf("RULE component-aliases %s declares %s WHY the file only shrinks: an alias of a moved type "+
					"keeps the root package naming it FIX name %s from the package it moved to, where it is used "+
					"(docs/server/architecture.md \"The assistant root package\")", a.file, name, name)
			}
		}
		for _, name := range want {
			if !slices.Contains(got, name) {
				t.Errorf("%s no longer declares %s: take it off componentAliases, so it cannot come back", a.file, name)
			}
		}
	}
}
