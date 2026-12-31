package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Every way a session comes to be under a new id is guarded (#33523). A private-DM visitor's start answered under an id
// its computer picked is kept as theirs only when no start of the owner's there could have made that session: so each
// start the owner makes under an id its computer picks is one the manager knows of from before it is sent until it
// answers, and none carrying a visitor's conversation into a new session is made. The tests below find the sessions'
// ids where they are made: every node method the hub sends that makes a session, and every id the node makes.

// hubSessionGuards are how the hub asks the manager before it sends a node method making a session
// (nodeStartMethods): agents.start_params for an app's start (agentStartParams), agents.forks for one carrying a
// session's conversation or none (forks; carrying asks it and reports the start's end, carry around a node call).
var hubSessionGuards = []string{"agentStartParams", "forks", "carry", "carrying"}

// hubSessionTables are the hub's tables naming such a method (a route's node method), with the function that sends
// their methods, which must ask the manager as the hub's other senders do.
var hubSessionTables = map[string]string{"nodeActions": "nodeAction"}

// TestHubAsksTheManagerBeforeAnyNewSession: a function of the hub that sends a node method making a session asks the
// manager first (hubSessionGuards); a table naming one is sent by such a function. A new route sending session.start,
// session.fork, session.clear, session.modes (a launcher switch's pick), panes.agent or a message with apply_switch
// (which carries the switch out) without asking fails here, as does a table no function is said to send.
func TestHubAsksTheManagerBeforeAnyNewSession(t *testing.T) {
	t.Parallel()
	funcs := parsePackageFuncs(t, filepath.Join("..", "hub"))
	sends, tables := hubSessionSends(t, filepath.Join("..", "hub"))
	if t.Logf("sent by %v; tables %v", sends, tables); len(sends) == 0 {
		t.Fatal("no function of the hub sends a node method making a session: the scan is broken")
	}
	for _, name := range sends {
		if !funcs[name].callsAny(hubSessionGuards) {
			t.Errorf("hub.%s sends a node method making a session (%v) without asking the manager first: call agentStartParams "+
				"(agents.start_params), or forks or carry (agents.forks, which notes the owner's start under way)", name, nodeStartMethods)
		}
	}
	for _, table := range tables {
		sender, ok := hubSessionTables[table]
		if !ok {
			t.Errorf("hub's %s names a node method making a session: add it to hubSessionTables with the function sending its methods", table)
		} else if !funcs[sender].callsAny(hubSessionGuards) {
			t.Errorf("hub.%s sends %s's methods, among them one making a session, without asking the manager first", sender, table)
		}
	}
	for table := range hubSessionTables {
		if !slices.Contains(tables, table) {
			t.Errorf("hubSessionTables lists %s, which names no node method making a session any more: take it off", table)
		}
	}
}

// waitingRowSenders are the functions sending a message that may be a waiting row's first message (a Codex opened with
// no first message, proto.Session.AwaitingFirstMessage, whose first message begins its thread under an id its node
// picks), with what each names to note that message as the owner's start under way until its answer names the thread
// (the visitor's start answered under that thread meanwhile is then someone else's): the hub's send route reads the
// row and asks carrying (agents.forks naming the start, then its start_ended), the manager's own node call passes
// through larkxdm's FirstMessage.
var waitingRowSenders = map[string][]string{
	"hub.sendMessageOnce": {"AwaitingFirstMessage", "carrying"},
	"assistant.call":      {"FirstMessage"},
}

// TestAWaitingRowsFirstMessageIsAnOwnersStart: see waitingRowSenders.
func TestAWaitingRowsFirstMessageIsAnOwnersStart(t *testing.T) {
	t.Parallel()
	for _, name := range slices.Sorted(maps.Keys(waitingRowSenders)) {
		dir, fn, _ := strings.Cut(name, ".")
		f, ok := parsePackageFuncs(t, filepath.Join("..", dir))[fn]
		if ok && !slices.ContainsFunc(waitingRowSenders[name], func(n string) bool { return !f.mentions(n) }) {
			continue
		}
		t.Errorf("%s no longer notes a waiting row's first message as the owner's start: it must name %v (larkxdm/visitor_starts.go "+
			"FirstMessage; hub/send.go)", name, waitingRowSenders[name])
	}
}

// firstMessageMarks are the only hub functions that may tell agents.forks a start is a waiting row's first message
// (AgentForksParams.FirstMessage), each with what it passes: the send route's plain message to a waiting row (not one
// carrying out a switch), and carrying handing that on. The manager marks a row begun by such a start's end and notes no
// start for a begun row's next message (larkxdm/visitor_starts.go OwnerForks), so every other start from a session (a
// clear, a branch or side chat, a pane's Agent, a switch's message: each makes a session of its own) passes false. One
// passed as a first message would go unnoted while a visitor's start answered under its session.
var firstMessageMarks = map[string]string{"sendMessageOnce": "!apply", "carrying": "first"}

// TestOnlyAWaitingRowsMessageIsAFirstMessage: see firstMessageMarks.
func TestOnlyAWaitingRowsMessageIsAFirstMessage(t *testing.T) {
	fset, marked := token.NewFileSet(), map[string]bool{}
	for _, path := range nonTestGoFiles(t, filepath.Join("..", "hub")) {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "carrying" && sel.Sel.Name != "forks" {
					return true
				}
				last := call.Args[len(call.Args)-1]
				passed := string(src[fset.Position(last.Pos()).Offset:fset.Position(last.End()).Offset])
				if passed != "false" && passed != firstMessageMarks[fn.Name.Name] {
					t.Errorf("%s: %s passes %s as whether its start is a waiting row's first message; only %v may say so, every other "+
						"start passes false (a session of its own: noted as the owner's start, marking no row begun)", fset.Position(call.Pos()),
						fn.Name.Name, passed, firstMessageMarks)
				}
				marked[fn.Name.Name] = marked[fn.Name.Name] || passed == firstMessageMarks[fn.Name.Name]
				return true
			})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(firstMessageMarks)) {
		if !marked[name] {
			t.Errorf("%s no longer passes %s as a waiting row's first message (hub/send.go, hub/session_routes.go)", name, firstMessageMarks[name])
		}
	}
}

// hubSessionSends are the functions of the hub package in dir that name a node method making a session as one they
// send (a string or a constant of nodeStartMethods' value, outside a comparison or a case), and the package-level
// tables naming one.
func hubSessionSends(t *testing.T, dir string) (sends, tables []string) {
	t.Helper()
	consts, err := wireConstantsOnce()
	if err != nil {
		t.Fatal(err)
	}
	makes := func(e ast.Expr) bool {
		switch x := e.(type) {
		case *ast.BasicLit:
			return slices.Contains(nodeStartMethods, x.Value)
		case *ast.SelectorExpr:
			return slices.Contains(nodeStartMethods, consts[x.Sel.Name])
		}
		return false
	}
	for _, path := range nonTestGoFiles(t, dir) {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				found := false
				if d.Body != nil {
					ast.PreorderStack(d.Body, nil, func(n ast.Node, parents []ast.Node) bool {
						e, ok := n.(ast.Expr)
						if !ok || !makes(e) {
							return true
						}
						_, inCase := parents[len(parents)-1].(*ast.CaseClause)
						cmp, inCmp := parents[len(parents)-1].(*ast.BinaryExpr)
						found = found || !inCase && (!inCmp || cmp.Op != token.EQL && cmp.Op != token.NEQ)
						return true
					})
				}
				if found && !slices.Contains(sends, d.Name.Name) {
					sends = append(sends, d.Name.Name)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if v, ok := spec.(*ast.ValueSpec); ok && d.Tok == token.VAR {
						ast.Inspect(v, func(n ast.Node) bool {
							if e, ok := n.(ast.Expr); ok && makes(e) && !slices.Contains(tables, v.Names[0].Name) {
								tables = append(tables, v.Names[0].Name)
							}
							return true
						})
					}
				}
			}
		}
	}
	slices.Sort(sends)
	return sends, tables
}

// wireConstantsOnce is wireConstants, read once.
var wireConstantsOnce = sync.OnceValues(wireConstants)

// wireConstants are the string constants of the packages naming the node's methods, by name, as quoted literals.
func wireConstants() (map[string]string, error) {
	out := map[string]string{}
	for _, pkg := range []string{"nodeproto", "devicewire", "proto", "assistantwire"} {
		paths, err := nonTestGoFilesIn(filepath.Join("..", pkg))
		if err != nil {
			return nil, err
		}
		for _, path := range paths {
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return nil, err
			}
			for _, d := range file.Decls {
				if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.CONST {
					for _, spec := range g.Specs {
						v := spec.(*ast.ValueSpec)
						for i, name := range v.Names {
							if i < len(v.Values) {
								if lit, ok := v.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
									out[name.Name] = lit.Value
								}
							}
						}
					}
				}
			}
		}
	}
	return out, nil
}

// nonTestGoFiles are dir's Go files, tests left out.
func nonTestGoFiles(t *testing.T, dir string) []string {
	t.Helper()
	paths, err := nonTestGoFilesIn(dir)
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func nonTestGoFilesIn(dir string) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	return slices.DeleteFunc(paths, func(p string) bool { return strings.HasSuffix(p, "_test.go") }), err
}

// nodeIDMints are the node's functions that make an id (newUUID, or a Codex thread its app-server starts:
// "thread/start"), each with what it names. A session's says which methods make it and how the manager knows of that
// start (the hub's guard, hubSessionGuards; the manager's own: KeepStart and Starting, larkxdm/visitor_starts.go). An id
// made anywhere else fails until it is listed; one listed that makes none any more fails too.
var nodeIDMints = map[string]string{
	"claudeCLI.openEmpty": "a cleared session's fresh Claude Code session: session.clear (the hub: carry)",
	// A session's id.
	"claudeStart.Start": "a terminal agent's session started under the node's id when none is given: session.start and session.start.work " +
		"(the hub asks agents.start_params; the manager's own: KeepStart), panes.agent (the hub: carry), a side chat's start (session.fork: " +
		"carry); start.continue starts again under the id its failed start listed",
	"Node.startAsyncIn":   "a background start's session when none is given: session.start with async (agents.start_params; KeepStart)",
	"Node.runtimeStartOn": "a runtime's new session when none is given: session.start on a runtime (agents.start_params; KeepStart; a visitor's start runs on none)",
	"Node.prepareCodexEffort": "a Codex thread the node starts for a new Codex Agent: session.start (agents.start_params; KeepStart), panes.agent and " +
		"session.clear (carry), and an engine switch to Codex (codexCLI.startLeg's)",
	"seedCodexAppWithSettings": "a thread Codex's app starts for a new Agent in it: session.start with its launcher (agents.start_params; a visitor's start runs on none)",
	"Node.newDesktopSession":   "a session Claude's desktop app starts: session.start with its launcher (agents.start_params; a visitor's start runs on none)",
	"orcaLocal.NewID":          "a session the Orca engine starts: session.start in it (agents.start_params; KeepStart; a visitor's start runs in no runtime engine)",
	"orcaBridgeLocal.StartID":  "an Orca chat's session for a start that names no usable id: session.start in that engine (agents.start_params; KeepStart)",
	"Node.forkWith": "a branch or side chat of a Claude Code session: session.fork (the hub: carry, which asks agents.forks and reports the " +
		"start's end), assistant.aside when the manager gave no id (the manager's own: KeepStart)",
	"Node.forkRuntime": "a branch of a runtime's Claude conversation: session.fork (carry)",
	"claudeCLI.StartLeg": "the other engine's session a switch to it starts: the message carrying out a switch that waits (session.send " +
		"with apply_switch: the hub's carrying, an owner's start under way until it is refused or for ownerStartingFor; the manager's " +
		"agent_switch sends switch_now, which the node refuses for the other engine). The session it makes names the one it came from " +
		"(EngineHistory, which requestrole.CameFrom reads), the pick is asked of first (session.modes: forks), and a switch listed as waiting, under " +
		"way or looked for late (switchflow.Flow.Late) on that computer, before a visitor's start or at its answer, is a start under way (Carries)",
	"Node.admitAssistant": "a new assistant conversation's session when the manager gave no id: assistant.send of a new conversation " +
		"(KeepStart), which assistant.channel_start and assistant.segment.prepare run (a segment: Starting)",
	"Node.openAssistantCodex": "an assistant conversation's Codex thread: assistant.send of a new conversation (KeepStart), a segment's (Starting)",
	"Node.spawnAssistantWith": "an assistant conversation's process when none is given: assistant.send (KeepStart), a warm spare (assistant.warm), listed only once an assistant.send takes it, which answers under its id (KeepStart)",
	// Another id, no session's.
	"Node.ccPluginInterrupt":       "a message to Claude Code's channel plugin",
	"Node.ccPluginSend":            "a message to Claude Code's channel plugin",
	"Node.ccPluginSetSettings":     "a message to Claude Code's channel plugin",
	"Node.ensureCodexRemote":       "a remote Codex connection's generation",
	"Node.prepareClaudeTakeover":   "a takeover's token (the takeover resumes the session's own id)",
	"Node.prepareCodexTakeover":    "a takeover's token (the takeover resumes the session's own id)",
	"Node.runtimeAsk":              "a runtime's question's key",
	"Node.sendCodexDesktop":        "a message's client id",
	"Node.sourceClaudeSettingsFor": "a settings file's name",
	"Node.startClaude":             "an interactive bridge launch that owns stdin inputs, not a session",
	"RuntimeHost.runOrcaBridge":    "an Orca bridge connection's instance",
	"channelStartBook.call":        "a channel start's lease",
	"Node.sendCodexInput":          "a queued message's client id",
	"scriptInteractionID":          "an interaction's id",
	"standby.keep":                 "a spooled hook entry's id",
	"var processIdentity":          "this node process's instance",
}

// TestEveryIDTheNodeMakesIsListed: see nodeIDMints.
func TestEveryIDTheNodeMakesIsListed(t *testing.T) {
	t.Parallel()
	found := nodeIDMakers(t, filepath.Join("..", "node"))
	for _, name := range found {
		if nodeIDMints[name] == "" {
			t.Errorf("node's %s makes an id (newUUID, or a Codex thread): list it in nodeIDMints with what it names; a session's "+
				"with the methods making it and how its start is guarded (the hub asks agents.start_params or agents.forks first; "+
				"the manager's own starts go through KeepStart or Starting)", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(nodeIDMints)) {
		if !slices.Contains(found, name) {
			t.Errorf("nodeIDMints lists %s, which makes no id any more: take it off", name)
		}
	}
}

// nodeIDMakers are the functions (a method as Type.name; a package-level variable as var name) of the package in dir that
// call newUUID or name "thread/start".
func nodeIDMakers(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	mints := func(n ast.Node) (found bool) {
		ast.Inspect(n, func(x ast.Node) bool {
			switch c := x.(type) {
			case *ast.CallExpr:
				id, ok := c.Fun.(*ast.Ident)
				found = found || ok && id.Name == "newUUID"
			case *ast.BasicLit:
				s, _ := strconv.Unquote(c.Value)
				found = found || s == "thread/start"
			}
			return !found
		})
		return found
	}
	for _, path := range nonTestGoFiles(t, dir) {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Body == nil || d.Name.Name == "newUUID" || !mints(d.Body) {
					continue
				}
				name := d.Name.Name
				if d.Recv != nil && len(d.Recv.List) == 1 {
					typ := d.Recv.List[0].Type
					if star, ok := typ.(*ast.StarExpr); ok {
						typ = star.X
					}
					if id, ok := typ.(*ast.Ident); ok {
						name = id.Name + "." + name
					}
				}
				out = append(out, name)
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if v, ok := spec.(*ast.ValueSpec); ok && d.Tok == token.VAR && mints(v) {
						out = append(out, "var "+v.Names[0].Name)
					}
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

const switchflowDir = "node/sessionexec/switchflow"

// switchClocks are the clocks on the way of an owner's message carrying out a switch to the other engine, from the hub's
// send (sendMessageOnce, which notes the owner's start) to the end of the node's look for a late Codex thread, that start
// afresh rather than within the one before: a context.WithTimeout or WithDeadline of context.WithoutCancel, Background
// or TODO, a time.After, a time.NewTimer or a time.Now().Add, in sendMessageOnce, node/sessionexec/switchflow/move.go and
// node/codex_switch.go. Each by its
// package, function and wait as spelled there, and the duration it adds after the one before (dir:expr; none: it runs
// within another, or once the node has answered).
var switchClocks = []struct{ dir, fn, wait, adds string }{
	{"hub", "sendMessageOnce", "clientop.SendWait(p, row)", "hub/clientop:switchSendWait"}, // the hub's wait for the node's answer
	{"hub", "sendMessageOnce", "5*time.Second", ""},                                        // a share's turn revoked after the call
	{switchflowDir, "Move", "acrossBudget", switchflowDir + ":acrossBudget"},               // from the first Ctrl+C, however late
	{"node", "codexMessageMayHaveGone", "5*time.Second", "node:5*time.Second"},             // once a start's wait has run out
	{"node", "codexMessageMayHaveGone", "codexFailWait", "node:codexFailWait"},
	{switchflowDir, "Late", "wait", "node:lateCodexWait"},
	{switchflowDir, "Late", "time.Second", ""}, // within the look
}

// An owner's start whose answer names no session (the message carrying out a switch to the other engine) is under way
// for ownerStartingFor (larkxdm/visitor_starts.go), longer than such a message's session may take to show: the
// switchClocks one after another, with two minutes for the list to catch up. A node lists the switch all that while, but
// an older one not while it looks for a late thread (#33523). The node's own waits before the switch's checks (its turn,
// a checkpoint, a switch under way) run on the call's context, which has no clock (the hub does not cancel a
// session.send): the hub's wait covers them as long as the node takes the message up within it, and a node lists the
// switch as picked meanwhile however long. A clock added to those functions, or changed, fails here until named.
func TestAnOwnersSwitchIsUnderWayWhileItsSessionMayCome(t *testing.T) {
	t.Parallel()
	all := func(string) bool { return true }
	found := slices.Concat(freshClocks(t, "hub", "send.go", func(fn string) bool { return fn == "sendMessageOnce" }),
		freshClocks(t, switchflowDir, "move.go", all), freshClocks(t, "node", "codex_switch.go", all))
	var named []string
	var longest time.Duration
	for _, c := range switchClocks {
		named = append(named, c.dir+" "+c.fn+" "+c.wait)
		if dir, expr, ok := strings.Cut(c.adds, ":"); ok {
			longest += duration(t, dir, expr)
		}
	}
	if slices.Sort(found); !slices.Equal(found, slices.Sorted(slices.Values(named))) {
		t.Errorf("the clocks on a switch's way are %q, switchClocks names %q", found, named)
	}
	under := duration(t, "assistant/larkxdm", "ownerStartingFor")
	if t.Logf("ownerStartingFor %v; a switch's session may show up to %v after its message is sent", under, longest); under < longest+2*time.Minute {
		t.Errorf("ownerStartingFor is %v, but a switch's session may show up to %v after its message is sent", under, longest)
	}
}

// freshClocks are the clocks that start afresh (switchClocks) in the functions of the file of the package in dir that in
// says, as "dir function wait".
func freshClocks(t *testing.T, dir, name string, in func(fn string) bool) []string {
	t.Helper()
	var out []string
	for _, path := range []string{filepath.Join("..", dir, name)} {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		call := func(e ast.Expr, pkg string, names ...string) (*ast.CallExpr, bool) { // pkg.name(...), one of names
			c, _ := e.(*ast.CallExpr)
			if c == nil {
				return nil, false
			}
			sel, _ := c.Fun.(*ast.SelectorExpr)
			if sel == nil {
				return c, false
			}
			id, _ := sel.X.(*ast.Ident)
			return c, id != nil && id.Name == pkg && slices.Contains(names, sel.Sel.Name)
		}
		for _, d := range file.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil || !in(fd.Name.Name) {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				var wait ast.Expr
				if c, ok := call(asExpr(n), "context", "WithTimeout", "WithDeadline"); ok && len(c.Args) == 2 {
					if _, detached := call(c.Args[0], "context", "WithoutCancel", "Background", "TODO"); detached {
						wait = c.Args[1]
					}
				} else if c, ok := call(asExpr(n), "time", "After", "NewTimer"); ok && len(c.Args) == 1 {
					wait = c.Args[0]
				} else if c, ok := n.(*ast.CallExpr); ok && len(c.Args) == 1 {
					if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Add" {
						if _, now := call(sel.X, "time", "Now"); now {
							wait = c.Args[0]
						}
					}
				}
				if wait != nil {
					out = append(out, dir+" "+fd.Name.Name+" "+string(src[fset.Position(wait.Pos()).Offset:fset.Position(wait.End()).Offset]))
				}
				return true
			})
		}
	}
	return out
}

func asExpr(n ast.Node) ast.Expr {
	e, _ := n.(ast.Expr)
	return e
}

// duration is expr, a time.Duration of the package in dir (under server/internal), as its declarations spell it:
// numbers, time's units and the package's constants and variables, added, subtracted and multiplied.
func duration(t *testing.T, dir, expr string) time.Duration {
	t.Helper()
	decls := map[string]ast.Expr{}
	for _, path := range nonTestGoFiles(t, filepath.Join("..", dir)) {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			if g, ok := d.(*ast.GenDecl); ok && (g.Tok == token.CONST || g.Tok == token.VAR) {
				for _, spec := range g.Specs {
					v := spec.(*ast.ValueSpec)
					for i, n := range v.Names {
						if i < len(v.Values) {
							decls[n.Name] = v.Values[i]
						}
					}
				}
			}
		}
	}
	units := map[string]time.Duration{"Nanosecond": time.Nanosecond, "Microsecond": time.Microsecond, "Millisecond": time.Millisecond,
		"Second": time.Second, "Minute": time.Minute, "Hour": time.Hour}
	var eval func(ast.Expr) (time.Duration, bool)
	eval = func(e ast.Expr) (time.Duration, bool) {
		switch e := e.(type) {
		case *ast.BasicLit:
			n, err := strconv.ParseInt(e.Value, 0, 64)
			return time.Duration(n), e.Kind == token.INT && err == nil
		case *ast.ParenExpr:
			return eval(e.X)
		case *ast.SelectorExpr:
			unit, ok := units[e.Sel.Name]
			x, isIdent := e.X.(*ast.Ident)
			return unit, ok && isIdent && x.Name == "time"
		case *ast.Ident:
			if d, ok := decls[e.Name]; ok {
				return eval(d)
			}
		case *ast.BinaryExpr:
			x, okX := eval(e.X)
			y, okY := eval(e.Y)
			got, ok := map[token.Token]time.Duration{token.ADD: x + y, token.SUB: x - y, token.MUL: x * y}[e.Op]
			return got, ok && okX && okY
		}
		return 0, false
	}
	e, err := parser.ParseExpr(expr)
	d, ok := eval(e)
	if err != nil || !ok {
		t.Fatalf("internal/%s declares no duration %s that reads plainly", dir, expr)
	}
	return d
}
