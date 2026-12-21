package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// Every way Persona starts an Agent or opens a conversation is supervised by default (#4669): it either gives the
// work a supervision ledger (a task the main conversation or a leader watches, or a spawned conversation the hub
// follows until it reports back), or it is on the opt-out list below with the reason. The test finds the start paths
// in the source itself: every function that calls a start primitive (session.start on a node, or one of the
// functions that open an assistant conversation) must be listed, so a new entry point cannot skip supervision
// silently. A wrapper (a function that only passes a start on) is followed to its own callers instead.

// startPrimitives open an assistant conversation; a call with DeviceSessionStart starts an Agent on a node.
var startPrimitives = []string{"startOn", "start", "startConversationOn", "startConversation", "Start", "startMain", "startMainLocked", "startSignedIn"}

// startWrappers pass a start on: their callers are the entry points.
var startWrappers = map[string]string{
	"startTaskAgent": "a planned task's agent start (tasks_placement.go), called by runPlanTaskStart",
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
	// A scheduled task's run opens its conversation through the root (schedule_wire.go, #23799), which the schedule
	// component reaches as Host.StartTaskConversation: its caller, runTaskOnce, is the entry.
	"startTaskConversation": "a scheduled task's conversation start (schedule_wire.go), called by the schedule's runTaskOnce",
	// runTaskOnce opens its conversation through these two since #29249 (scheduled briefing pushes): its own start, and
	// a briefing's start in the node's native session that it then resumes with the prompt.
	"startScheduledConversation":   "a scheduled task's run start (schedule/schedule_execution_dispatch.go), called by runTaskOnce",
	"startBriefingInNativeSession": "a scheduled briefing's start in a native session (schedule/schedule_execution_dispatch.go), called by startScheduledConversation",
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
}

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
	"handoffMain":               "the machine handoff reserves the user's own main conversation on a fresh installation, without a turn: the main conversation is the supervisor",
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
	"deliverExternalWatchWake":  "an external watch rule's own wake conversation: hits are claimed by the watch store (OriginTask / watch ID) and its turns report through notify_user (inbox_external_watch.go)",
}

// supervisionCalls make or keep a ledger.
var supervisionCalls = []string{"superviseTodo", "supervisePlanTask", "updateSupervision", "adoptAgent", "adoptAgentAs", "quietAgentTask", "ensureSupervisor"}

func TestEveryStartPathIsSupervisedOrOptedOut(t *testing.T) {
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

// startPaths are the functions of the root and of the components that start on their own: the models (internal/
// assistant/models, which starts the launcher repair Agent on a node itself, #23574), the schedule (internal/
// assistant/schedule, whose task runs open their conversations through its Host, #23799), the session review
// (internal/assistant/sessionreview, whose reviewer starts through its Host and whose Send resumes a stopped source
// session on its node, #7891), the side chats (internal/assistant/aside, whose openAside starts a conversation
// through its Host when the node makes no copy, #7891), and the A2A engine
// (internal/assistant/a2ahop, whose A2ALaunch starts the persisted A2A task's Agent through its Host). The start
// entries among them must have a name the root has not, so each list names one function.
func startPaths(t *testing.T) (map[string]pkgFunc, []string) {
	t.Helper()
	funcs := parsePackageFuncs(t, filepath.Join("..", "assistant"))
	entries := startEntries(funcs)
	for _, dir := range []string{"models", "schedule", "sessionreview", "aside", "a2ahop"} {
		component := parsePackageFuncs(t, filepath.Join("..", "assistant", dir))
		for _, name := range startEntries(component) {
			if f, ok := funcs[name]; ok {
				t.Fatalf("%s starts an Agent in %s and the root has a function of that name (%s): rename one", name,
					component[name].file, f.file)
			}
			funcs[name] = component[name]
			entries = append(entries, name)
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
	idents                 map[string]bool
	hasCall                bool
	startOutsideComparison bool
}

func (f pkgFunc) callsAny(names []string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return f.calls[n] })
}

func (f pkgFunc) mentions(ident string) bool { return f.idents[ident] }

// parsePackageFuncs reads the package's own files (no tests); a method and a function of one name are merged.
func parsePackageFuncs(t *testing.T, dir string) map[string]pkgFunc {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	out := map[string]pkgFunc{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			f, ok := out[fd.Name.Name]
			if !ok {
				f = pkgFunc{file: path, calls: map[string]bool{}, idents: map[string]bool{}}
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
						if recv, ok := fn.X.(*ast.Ident); ok && (recv.Name == "s" || recv.Name == self) {
							f.calls[fn.Sel.Name] = true
						}
						// A component starts through its Host (c.host.StartResolvedFrom): the Host method only
						// forwards to the root function of that name, so the call counts as that one (#23574).
						if sel, ok := fn.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "host" {
							f.calls[fn.Sel.Name] = true
							f.calls[strings.ToLower(fn.Sel.Name[:1])+fn.Sel.Name[1:]] = true
						}
					}
				case *ast.Ident:
					f.idents[x.Name] = true
					if x.Name == "DeviceSessionStart" {
						expr, comparison := parents[len(parents)-1].(*ast.BinaryExpr)
						if !comparison || (expr.Op != token.EQL && expr.Op != token.NEQ) {
							f.startOutsideComparison = true
						}
					}
				}
				return true
			})
			out[fd.Name.Name] = f
		}
	}
	return out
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
		if slices.Contains(startPrimitives, name) || startWrappers[name] != "" {
			continue // a primitive or a wrapper is no entry of its own: its callers are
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

// A method-name classifier is not a start. Passing, forwarding, or checking a
// method before invoking it must still expose that entry to the supervision guard.
func TestStartPathsDistinguishMethodChecksFromWrites(t *testing.T) {
	dir := t.TempDir()
	const src = `package example
func classifies(m string) bool { return m == DeviceSessionStart || m != DeviceSessionSend }
func direct() { call(DeviceSessionStart) }
func forwarded() string { return DeviceSessionStart }
func checked(m string) { if m == DeviceSessionStart { call(m) } }
func countsAsAResume(s *Service) { s.start() }
`
	if err := os.WriteFile(filepath.Join(dir, "starts.go"), []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	got := startEntries(parsePackageFuncs(t, dir))
	if want := []string{"checked", "countsAsAResume", "direct", "forwarded"}; !slices.Equal(got, want) {
		t.Errorf("start entries = %v, want %v", got, want)
	}
}

func TestRetiredLeaderReworkUsesSupervisedResume(t *testing.T) {
	funcs := parsePackageFuncs(t, filepath.Join("..", "assistant"))
	if !funcs["sendTaskInput"].calls["resumeStoppedTaskAgent"] ||
		!funcs["resumeStoppedTaskAgent"].calls["resumeAndSend"] || supervisedStarts["resumeAndSend"] != "resumeAndSend" {
		t.Fatal("rework must resume the retired leader through the supervised agent resume")
	}
}
