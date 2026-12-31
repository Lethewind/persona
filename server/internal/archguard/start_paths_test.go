package archguard

import (
	"go/ast"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
)

// Every way Persona starts an Agent or opens a conversation is supervised by default (#4669): it either gives the
// work a supervision ledger (a task the main conversation or a leader watches, or a spawned conversation the hub
// follows until it reports back), or it is on the opt-out list below with the reason. The test finds the start paths
// in the source itself: every function that calls a start primitive (session.start on a node, or one of the
// functions that open an assistant conversation) must be listed, so a new entry point cannot skip supervision
// silently. A wrapper (a function that only passes a start on) is followed to its own callers instead.

// startPrimitives open an assistant conversation; a call with DeviceSessionStart starts an Agent on a node.
var startPrimitives = []string{"startOn", "start", "startConversationOn", "startConversation", "Start", "startSignedIn"}

// startWrappers pass a start on: their callers are the entry points.
var startWrappers = map[string]string{
	// The main conversation's start under its lock (conversation/mainchat/start.go): Start and Held.Start are the root's
	// start and the inbox's hand-off; ReserveMain is an entry of its own.
	"startMainLocked": "the main conversation's start (conversation/mainchat/start.go), called by Start and ReserveMain",
	"startTaskAgent":  "a planned task's agent start (tasks_placement.go), called by runPlanTaskStart",
	// The same supervised start into a prepared backend workspace (#11687), called only by startTaskAgent.
	"startBackendTask": "a planned task's prepared-backend agent start (tasks_backend_launch.go), called by startTaskAgent",
	// The owner's handoff launch moved into its own wrapper in #18554.
	"launchOwnerContinuation": "the owner's handoff launch (todo_continuation.go), called only by executeOwnerTodoHandoff after its ensureSupervisor",
	// The hub's automatic retry of a planned task's start after a passing failure (start_auto_retry.go), called only by
	// runPlanTaskStart.
	"autoRetryStart": "a planned task's automatic start retry (start_auto_retry.go), called by runPlanTaskStart",
	// Captures the legacy authorization tuple before forwarding to the policy-authorized start below.
	"startInboxAgent": "an inbox event's authorization-capturing wrapper, forwarding to startInboxAgentAuthorized",
	// The app's first turn of a new conversation (#22192): the POST route runs it at once, the queued turn later, and a
	// queued inbox handoff to a new conversation reuses it. Each caller says whose start it is.
	"launchAppConversation": "an app's new conversation start (start.go), called by startRoutes, executeInteractiveTurn and deliverQueuedInboxHandoff",
	// The single unified resolved launch executor (launch_catalog.go): every dispatch entry resolves via launch.Resolve and executes through it.
	"startResolved": "unified resolved launch executor (launch_catalog.go), called by dispatch entry points",
	// startResolved with only the custody's origin (start_host.go, #23574), which the models component reaches as
	// Host.StartResolvedFrom: its caller, the launcher repair, is the entry.
	"startResolvedFrom": "the resolved launch executor named by its origin (start_host.go), called by the models' launcher repair",
	// The A2A ports constructor carries the Host's StartResolved forward to startResolved; it only builds function
	// values. The engine's A2ALaunch is the start entry and already says whose session starts it.
	"newA2AHopPorts": "the A2A engine's StartResolved port forward (a2ahop_delegators.go), called by A2ALaunch",
	// A scheduled task's run opens its conversation through the root (schedule_wire.go, #23799), which the schedule
	// component reaches as Host.StartTaskConversation: its caller, runTaskOnce, is the entry.
	"startTaskConversation": "a scheduled task's conversation start (schedule_wire.go), called by the schedule's runTaskOnce",
	// runTaskOnce opens its conversation through these two since #29249 (scheduled briefing pushes): its own start, and
	// a briefing's start in the node's native session that it then resumes with the prompt.
	"startScheduledConversation":     "a scheduled task's run start (schedule/schedule_execution_dispatch.go), called by runTaskOnce",
	"startBriefingInNativeSession":   "a scheduled briefing's start in a native session (schedule/schedule_execution_dispatch.go), called by startScheduledConversation",
	"launchWorkTurn1PlanReplacement": "a planned task's Turn-1 zero-progress 503/529 failover replacement start (agents_work_turns.go), called only by tryWorkTurn1Failover",
}

// supervisedStarts are the entry points that give their work a ledger, and the function that does it: it must call
// one of supervisionCalls (or follow a spawned conversation: the relay's Spawned).
var supervisedStarts = map[string]string{
	// task_plan: every task's ledger is made as its plan starts, before its agent (startPlanWithReleaseOptions): the planner when it
	// supervises (the main conversation, a leader), a task leader's agent for its workers, else the conversation that planned it.
	"runPlanTaskStart":    "startPlanWithReleaseOptions",
	"toolConversationNew": "toolConversationNew", // conversation_new: followed until it reports back (spawned.go, #4669)
	"runTool":             "prepareAgentTask",    // agent_start: pre-create its task and main supervision (#5732)
	"dispatchStart":       "superviseDispatched", // dispatch_start: adopted as the main conversation's task (#3442)
	"taskSpawn":           "taskSpawn",           // joins the caller's verified task and keeps its existing ledger
	// a task whose agents all stopped goes on with a new agent on the same task, its ledger kept (#4754)
	"startTaskSuccessor": "startTaskSuccessor",
	// agent_send's resume of a stopped agent: on an open task of the caller's, or the task the send made (#8099)
	"resumeAndSend": "resumeAndSend",
	// a timed-out task's original session: the user's Resume keeps its existing supervision ledger
	"continueTimedOut": "clearTimedOut",
	// the owner's cross-provider handoff keeps the to-do's ledger, or adopts its ordinary owner first
	"executeOwnerTodoHandoff": "executeOwnerTodoHandoff",
	// Stage handoffs and read-only verification seats share the task ledger created by
	// runPlanTaskStart or prepareAgentTask. Neither replaces or closes its supervision.
	"startRoleWorker": "startPlanWithReleaseOptions",
	// Turn-1 zero-progress 503/529 auto-failover replaces the failed worker on the same existing to-do and keeps its ledger.
	"tryWorkTurn1Failover": "tryWorkTurn1Failover",
}

// hubStartWrappers are the hub's own starts on a node (a node start method named as a string) that pass a start on:
// their callers are the entry points.
var hubStartWrappers = map[string]string{
	"startSessionWith": "the hub's start of a session for an app (http.go), called by startSession, continueInNewChat and busReplayHeldStart",
}

// nodeStartMethods are the node's methods that make a session, as the hub names them (its own routes call the node):
// a start, a branch or side chat (or its promotion), a cleared session, an agent run in a terminal pane, a launcher
// switch's pick (session.modes) and the message that carries it out (session.send with apply_switch, which starts the
// other engine's session). session_ids_test.go holds every one the hub sends to asking the manager first.
var nodeStartMethods = []string{`"session.start"`, `"session.start.work"`, `"session.fork"`, `"session.side_promote"`, `"session.clear"`,
	`"panes.agent"`, `"session.modes"`, `"apply_switch"`}

// startOptOuts are the start paths that stay unsupervised on purpose, with why. Each is the user's own conversation or
// Agent, the supervisor itself, or work some other part of the hub already follows.
var startOptOuts = map[string]string{
	"openAside":                 "the owner's side chat has independent history; explicitly dispatched work uses the source conversation's supervision (aside_policy.go)",
	"startBotRun":               "a Lark message (or the owner's /read in a group) opening a conversation: the user's own conversation",
	"startChannelConversation":  "a plugin channel's message opens the user's own conversation",
	"request":                   "the hub bus's assistant.start: an app opening a conversation for the user",
	"startRoutes":               "the apps' POST /api/v1/assistant/conversations: the user started it by hand (assistant.agent_tasks makes it a task when on)",
	"executeInteractiveTurn":    "the same app start admitted with defer_start and run from the turn queue (interactive_turn.go): the user started it by hand",
	"deliverQueuedInboxHandoff": "the owner's confirmed inbox handoff to a new conversation, queued (inbox_handoff_queue.go): before #22192 the app opened it with POST /api/v1/assistant/conversations",
	"startChatAgent":            "the Lark bot's start card: the user started the Agent by hand in the chat",
	"ReserveMain":               "the machine handoff reserves the user's own main conversation on a fresh installation, without a turn: the main conversation is the supervisor",
	"startInboxAgentAuthorized": "an inbox event's policy-authorized agent: its result is the draft in the inbox, which the user reviews",
	"draftReplyWithAgent":       "an inbox event's on-demand drafting agent: its result is the draft in the inbox, which the user reviews",
	"runTaskOnce":               "a scheduled task's own conversation: its runs report through notify_user, and the schedule follows them (schedule/schedule.go)",
	"runAutoReview":             "an independent reviewer of a supervised task: the review is part of that task's supervision",
	"startSessionReview":        "an explicit independent reviewer: its source session's owner asked for it and answers its result card",
	"deliverSessionReview":      "the owner chose Send on a finished review card: an explicit message or resume of the source session",
	"StartRepairAgent":          "a launcher repair Agent: the launcher health checks follow it (models/launcher_repair.go)",
	"A2ALaunch":                 "the persisted A2A task follows its Agent and returns questions, failures and results to the session that started it (assistant/a2ahop/delivery.go)",
	"StartHandoffGuest":         "a proxy reply's one-tool guest: the lark module's handoff book follows it and ends it on post, decline or expiry (modules/lark/handoff.go)",
	"StartGroupGuest":           "a group teammate's isolated guest: the lark module's guest book follows it, ends an unanswered turn and starts the next question in a fresh session (modules/lark/guest.go)",
	"StartGuest":                "an allowlisted private-chat visitor's conversation (isolated guest, bounded read-only research session, or opt-in full Persona session): the larkxdm component book tracks each request, budgets and revocation, and the reply tool handles review and owner confirmation (assistant/larkxdm)",
	"startBackground":           "the background supervisor's own conversation: it is the supervisor of the tasks no leader supervises (supervise_background.go)",
	"startReviewConversation":   "the weekly review meeting's call conversation: the owner talks to it on the call they booked, and the call and the review's meeting record follow it (extensions.go)",
	"deliverExternalWatchWake":  "an external watch rule's own wake conversation: hits are claimed by the watch store (OriginTask / watch ID) and its turns report through notify_user; the rule's stored creator mark carries non-owner provenance for tool-created rules (and a private-DM visitor root when stored directly) (inbox_external_watch.go)",
	// Found once the start paths were scanned for in every package rather than four named ones.
	"Fork":             "a checkpoint fork's candidate: the owner forks a turn from the app or with workspace_fork in a Main or Direction conversation, and adopts or discards it (checkpointfork)",
	"StartReplacement": "the owner's direction handoff in the app opens the direction's replacement conversation, which leads the direction from then on (convpins/handoff.go)",
	"begin":            "the owner's progress run's own conversation: the run serves its tools and ends it, and its card shows what it found (ownerwords/progress)",
	// The hub's own routes, which call the node themselves (internal/hub).
	"startSession":       "the apps' POST /api/v1/sessions: the user started the Agent by hand (an extension's or a scoped token's start has its origin recorded by the manager)",
	"busReplayHeldStart": "a start the owner made in the app while its computer was away, played again once it is back: the user's own Agent",
	"continueInNewChat":  "the owner's Continue in new chat in the app: their own new Agent or conversation, carrying one the manager says may be carried (forks)",
	"forkSession":        "the owner's branch or side chat of a session in the app, or its promotion: their own, carrying one the manager says may be carried (forks)",
	"clearSession":       "the owner's Clear of their own Agent in the app: a fresh session in its place, carrying none of its conversation, once the manager says it may (forks)",
	"sessionModes":       "the owner's launcher switch of their own Agent in the app: its conversation goes on, in the other engine's session once a message carries it out",
	"sendMessageOnce":    "the owner's message carrying out the launcher switch they picked for their own Agent: its conversation goes on, in the other engine's session; or the owner's first message to the Codex they opened without one: its thread is that Agent",
}

// supervisionCalls make or keep a ledger.
var supervisionCalls = []string{"superviseTodo", "supervisePlanTask", "updateSupervision", "adoptAgent", "adoptAgentAs", "quietAgentTask", "ensureSupervisor"}

func TestEveryStartPathIsSupervisedOrOptedOut(t *testing.T) {
	t.Parallel()
	funcs, entries := startPaths(t)
	var missing []string
	for _, name := range entries {
		if _, ok := supervisedStarts[name]; ok {
			continue
		}
		if _, ok := startOptOuts[name]; ok {
			continue
		}
		missing = append(missing, name+" ("+funcs[name].file+")")
	}
	if len(missing) > 0 {
		t.Errorf("these functions start an Agent or open a conversation but are neither supervised nor opted out: %s. "+
			"Give the work a supervision ledger (superviseTodo / adoptAgent / adoptAgentAs, or follow it like "+
			"conversation_new) and add it to supervisedStarts, or add it to startOptOuts with the reason", strings.Join(missing, ", "))
	}
	for name, via := range supervisedStarts {
		if !slices.Contains(entries, name) {
			t.Errorf("supervisedStarts lists %s, which starts nothing any more: take it off", name)
		}
		f, ok := funcs[via]
		if !ok {
			t.Errorf("%s's supervision is said to be in %s, which does not exist", name, via)
			continue
		}
		if !f.callsAny(supervisionCalls) && !f.mentions("Spawned") {
			t.Errorf("%s's supervision is said to be in %s, which makes no ledger (%v) and follows no spawned conversation", name, via, supervisionCalls)
		}
	}
	for name := range startOptOuts {
		if !slices.Contains(entries, name) {
			t.Errorf("startOptOuts lists %s, which starts nothing any more: take it off", name)
		}
	}
}

// startPaths are the functions of the root and of every package under internal/assistant and internal/modules that
// starts on its own (a component that calls session.start on a node itself, as the models' launcher repair Agent,
// #23574, and the checkpoint fork's candidate do, or that starts through its Host, as the schedule's runs, #23799, the
// session review's reviewer, the side chats, #7891, and the A2A engine's A2ALaunch do), and the start entries among
// them; and those of the hub's own routes that call a node method making a session (nodeStartMethods: the apps' start,
// a branch or side chat of a session, Continue in new chat). The packages are found by walking the tree, not named, so
// a start a new package adds is an entry too. A component's entry whose name the root (or another component) has too
// is named with its package's path (assistant/ownerwords/progress.begin; hub.name for the hub's).
func startPaths(t *testing.T) (map[string]pkgFunc, []string) {
	t.Helper()
	root := filepath.Join("..", "assistant")
	funcs := maps.Clone(parsePackageFuncs(t, root))
	entries := startEntries(funcs)
	for _, tree := range []string{root, filepath.Join("..", "modules")} {
		err := filepath.WalkDir(tree, func(dir string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() || dir == root {
				return err
			} else if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			component := maps.Clone(parsePackageFuncs(t, dir))
			for name, f := range component { // its own start (k.start) is none: a component starts through its Host
				f.calls = maps.Clone(f.hostCalls)
				for c := range f.ownCalls {
					f.calls[c] = f.calls[c] || startWrappers[c] != ""
				}
				component[name] = f
			}
			for _, name := range startEntries(component) {
				key := name
				if _, ok := funcs[name]; ok { // the root's, or another component's: named with its package's path
					key = filepath.ToSlash(strings.TrimPrefix(dir, filepath.Join("..")+string(filepath.Separator))) + "." + name
				}
				funcs[key] = component[name]
				entries = append(entries, key)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	hub := parsePackageFuncs(t, filepath.Join("..", "hub"))
	for name, f := range hub {
		if hubStartWrappers[name] == "" && (f.startLiteral || slices.ContainsFunc(slices.Collect(maps.Keys(hubStartWrappers)), func(w string) bool { return f.calls[w] })) {
			key := name
			if _, ok := funcs[name]; ok {
				key = "hub." + name
			}
			funcs[key] = f
			entries = append(entries, key)
		}
	}
	sort.Strings(entries)
	return funcs, entries
}

// pkgFunc is a function of the package as parsed: its file, the names it calls (the Service's methods, s.x; a local
// function value called start is no start), and every identifier in it.
type pkgFunc struct {
	file                   string
	calls                  map[string]bool
	ownCalls, hostCalls    map[string]bool // calls of the receiver's own methods, and of its Host's
	idents                 map[string]bool
	hasCall                bool
	startOutsideComparison bool
	startLiteral           bool // a node method making a session named as a string, outside a comparison or a case (nodeStartMethods)
}

func (f pkgFunc) callsAny(names []string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return f.calls[n] })
}

func (f pkgFunc) mentions(ident string) bool { return f.idents[ident] }

// parsePackageFuncs are the functions of the package in dir. Several guards read the same packages (the assistant's root
// and the hub's above all), so each is read once per test binary: a caller that changes the map changes a copy.
func parsePackageFuncs(t *testing.T, dir string) map[string]pkgFunc {
	t.Helper()
	once, _ := packageFuncsOnce.LoadOrStore(filepath.Clean(dir), sync.OnceValues(func() (map[string]pkgFunc, error) {
		return readPackageFuncs(dir)
	}))
	funcs, err := once.(func() (map[string]pkgFunc, error))()
	if err != nil {
		t.Fatal(err)
	}
	return funcs
}

var packageFuncsOnce sync.Map // a directory -> its func() (map[string]pkgFunc, error)

// readPackageFuncs reads the package's own files (no tests); a method and a function of one name are merged.
func readPackageFuncs(dir string) (map[string]pkgFunc, error) {
	constants, err := wireConstantsOnce()
	if err != nil {
		return nil, err
	}
	out := map[string]pkgFunc{}
	err = sourceScan{root: dir, skip: func(path string, _ fs.DirEntry) bool { return path != dir }}.each(func(scanned scannedFile) error {
		for _, d := range scanned.ast.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			f, ok := out[fd.Name.Name]
			if !ok {
				f = pkgFunc{file: scanned.path, calls: map[string]bool{}, ownCalls: map[string]bool{}, hostCalls: map[string]bool{}, idents: map[string]bool{}}
			}
			// A component's methods call each other on their own receiver (c.startScheduledConversation), not on s.
			self := "s"
			if fd.Recv != nil && len(fd.Recv.List) == 1 && len(fd.Recv.List[0].Names) == 1 {
				self = fd.Recv.List[0].Names[0].Name
			}
			ast.PreorderStack(fd.Body, nil, func(n ast.Node, parents []ast.Node) bool {
				switch x := n.(type) {
				case *ast.CallExpr:
					f.hasCall = true
					switch fn := x.Fun.(type) {
					case *ast.SelectorExpr: // the receiver's own methods only (s.start, not a timer's or a process's)
						// The root's adapter of a component's Host calls the Service's method on its own (h.s.start).
						if sel, ok := fn.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "s" {
							if _, ok := sel.X.(*ast.Ident); ok {
								f.calls[fn.Sel.Name], f.ownCalls[fn.Sel.Name] = true, true
							}
						}
						if recv, ok := fn.X.(*ast.Ident); ok && (recv.Name == "s" || recv.Name == self) {
							f.calls[fn.Sel.Name], f.ownCalls[fn.Sel.Name] = true, true
						}
						// A component starts through its Host (c.host.StartResolvedFrom, s.h.StartSignedIn, host.X): the
						// Host method only forwards to the root function of that name, so the call counts as that one
						// (#23574).
						if hostCall(fn.X) {
							f.calls[fn.Sel.Name] = true
							f.calls[strings.ToLower(fn.Sel.Name[:1])+fn.Sel.Name[1:]] = true
							f.hostCalls[fn.Sel.Name] = true
							f.hostCalls[strings.ToLower(fn.Sel.Name[:1])+fn.Sel.Name[1:]] = true
						}
					}
				case *ast.BasicLit, *ast.SelectorExpr: // a method named as a string, or a constant of the wire packages (nodeproto.MethodSessionClear)
					value := ""
					if lit, ok := x.(*ast.BasicLit); ok {
						value = lit.Value
					} else if sel := x.(*ast.SelectorExpr); sel.X != nil {
						value = constants[sel.Sel.Name]
					}
					_, inCase := parents[len(parents)-1].(*ast.CaseClause)
					cmp, inCmp := parents[len(parents)-1].(*ast.BinaryExpr)
					f.startLiteral = f.startLiteral || slices.Contains(nodeStartMethods, value) && !inCase && (!inCmp || cmp.Op != token.EQL && cmp.Op != token.NEQ)
				case *ast.Ident:
					f.idents[x.Name] = true
					if x.Name == "DeviceSessionStart" {
						up := parents[len(parents)-1]
						if sel, ok := up.(*ast.SelectorExpr); ok && sel.Sel == x && len(parents) > 1 { // assistantwire.DeviceSessionStart
							up = parents[len(parents)-2]
						}
						expr, comparison := up.(*ast.BinaryExpr)
						if !comparison || (expr.Op != token.EQL && expr.Op != token.NEQ) {
							f.startOutsideComparison = true
						}
					}
				}
				return true
			})
			out[fd.Name.Name] = f
		}
		return nil
	})
	return out, err
}

// hostCall says whether x is a component's Host, as a field or a variable (host, h), or its Starter port (starter).
func hostCall(x ast.Expr) bool {
	if sel, ok := x.(*ast.SelectorExpr); ok {
		x = sel.Sel
	}
	id, ok := x.(*ast.Ident)
	return ok && (id.Name == "host" || id.Name == "h" || id.Name == "starter")
}

// startEntries are the functions that start an Agent (a call with DeviceSessionStart) or call a start primitive, the
// wrappers followed to their callers; the primitives themselves, and the wrappers, are not entries.
func startEntries(funcs map[string]pkgFunc) []string {
	starts := slices.Clone(startPrimitives)
	for w := range startWrappers {
		starts = append(starts, w)
	}
	seen := map[string]bool{}
	for name, f := range funcs {
		// A primitive or a wrapper is no entry of its own: its callers are; nor is the root's adapter of a component's
		// Host that only forwards to one (StartSignedIn: startSignedIn), whose component's callers are.
		lower := strings.ToLower(name[:1]) + name[1:]
		if slices.Contains(startPrimitives, name) || startWrappers[name] != "" || slices.Contains(startPrimitives, lower) || startWrappers[lower] != "" {
			continue
		}
		// A pure method-name comparison (tracksNodeWrite) sends nothing. Keep a
		// comparison followed by a dynamic call and every other use of the method.
		if (f.mentions("DeviceSessionStart") && (f.hasCall || f.startOutsideComparison)) || f.callsAny(starts) {
			seen[name] = true
		}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// A method-name classifier is not a start, a package's name for the method included (wire.DeviceSessionStart). Passing,
// forwarding, or checking a method before invoking it must still expose that entry to the supervision guard, as must
// the root's adapter of a component's Host that starts under a name of its own; one that only forwards to a start of its
// name (StartSignedIn: startSignedIn) is no entry, its component's callers are.
func TestStartPathsDistinguishMethodChecksFromWrites(t *testing.T) {
	dir := t.TempDir()
	const src = `package example
func classifies(m string) bool { return m == DeviceSessionStart || m != DeviceSessionSend }
func classifiesQualified(m string) bool { return m == wire.DeviceSessionStart }
func callsQualified() { call(wire.DeviceSessionStart) }
func direct() { call(DeviceSessionStart) }
func forwarded() string { return DeviceSessionStart }
func checked(m string) { if m == DeviceSessionStart { call(m) } }
func countsAsAResume(s *Service) { s.start() }
func (h fooHost) OpensSide() { h.s.startConversation() }
func (h fooHost) StartSignedIn() { h.s.startSignedIn() }
`
	if err := os.WriteFile(filepath.Join(dir, "starts.go"), []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	got := startEntries(parsePackageFuncs(t, dir))
	if want := []string{"OpensSide", "callsQualified", "checked", "countsAsAResume", "direct", "forwarded"}; !slices.Equal(got, want) {
		t.Errorf("start entries = %v, want %v", got, want)
	}
}

func TestRetiredLeaderReworkUsesSupervisedResume(t *testing.T) {
	t.Parallel()
	funcs := parsePackageFuncs(t, filepath.Join("..", "assistant"))
	if !funcs["sendTaskInput"].calls["resumeStoppedTaskAgent"] ||
		!funcs["resumeStoppedTaskAgent"].calls["resumeAndSend"] || supervisedStarts["resumeAndSend"] != "resumeAndSend" {
		t.Fatal("rework must resume the retired leader through the supervised agent resume")
	}
}
