//go:build !node_shard || node_agy

package node

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyDesktopEnrichCwdAndTitle(t *testing.T) {
	n, _ := testNode(t)
	desktopRoot := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", desktopRoot)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", t.TempDir())

	rootID := "11111111-2222-4333-8444-555555555555"
	subID := "22222222-3333-4444-8555-666666666666"
	diskOnlySubID := "33333333-4444-4555-8666-777777777777"
	diskParentID := "44444444-5555-4666-8777-888888888888"
	noTranscriptID := "55555555-6666-4777-8888-999999999999"
	titledID := "66666666-7777-4888-8999-aaaaaaaaaaaa"
	manualID := "77777777-8888-4999-8aaa-bbbbbbbbbbbb"
	populatedSubID := "88881111-2222-4333-8444-555566667777"
	startedSubID := "88882222-3333-4444-8555-666677778888"
	blockedSubID := "88883333-4444-4555-8666-777788889999"

	repoDir := filepath.Join(n.home, "repos", "persona")
	otherRepoDir := filepath.Join(n.home, "repos", "other-service")

	agyTestFile(t, desktopRoot, rootID,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"<USER_REQUEST>\nContent of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: `+repoDir+`\n</persona-context>\n\nFix local desktop cwd and untitled issues\n</USER_REQUEST>"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-4-neon-xhigh","input_tokens":1200,"output_tokens":300,"content":"Working on it."}`+"\n",
	)
	agyTestFile(t, desktopRoot, subID,
		`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-30T04:37:15Z sender=`+rootID+` priority=HIGH content=Verify PR #42 unit tests\n</SYSTEM_MESSAGE>"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","content":"All tests pass."}`+"\n",
	)
	agyTestFile(t, desktopRoot, diskParentID,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Content of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: `+otherRepoDir+`\n</persona-context>\n\nParent task"}`+"\n",
	)
	agyTestFile(t, desktopRoot, diskOnlySubID,
		`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-30T04:37:15Z sender=`+diskParentID+` priority=HIGH content=Inspect remote deployment health\n</SYSTEM_MESSAGE>"}`+"\n",
	)
	agyTestFile(t, desktopRoot, titledID,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Should not replace explicit title"}`+"\n",
	)
	agyTestFile(t, desktopRoot, populatedSubID,
		`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-30T04:37:15Z sender=`+rootID+` priority=HIGH content=Audit retry loop\n</SYSTEM_MESSAGE>"}`+"\n",
	)
	agyTestFile(t, desktopRoot, startedSubID,
		`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-30T04:37:15Z sender=`+rootID+` priority=HIGH content=Persona started task\n</SYSTEM_MESSAGE>"}`+"\n",
	)
	agyTestFile(t, desktopRoot, blockedSubID,
		`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-30T04:37:15Z sender=`+rootID+` priority=HIGH content=Waiting for approval\n</SYSTEM_MESSAGE>"}`+"\n",
	)

	n.runtimes = newRuntimeRegistry()
	rt := n.runtimes.add(nil)
	rt.ready = true
	rt.hello.Runtime, rt.hello.Agent, rt.hello.Name = agyDesktopRuntimeID, agyDesktopRuntimeID, agyStandIn

	now := time.Now().UTC()
	// Place subID BEFORE rootID to verify parent cwd inheritance works regardless of list order.
	rawRows := []proto.Session{
		{SessionID: agyDesktopPrefix + subID, Agent: agyDesktopRuntimeID, AgentLabel: agyStandIn, Title: agyStandIn, Status: proto.StatusIdle, UpdatedAt: now},
		{SessionID: agyDesktopPrefix + rootID, Agent: agyDesktopRuntimeID, AgentLabel: agyStandIn, Title: agyStandIn, Model: "gemini-4-neon-xhigh", ContextTokens: 1200, Status: proto.StatusDone, UpdatedAt: now},
		{SessionID: agyDesktopPrefix + diskOnlySubID, Agent: agyDesktopRuntimeID, AgentLabel: agyDesktopStandIn, Title: agyDesktopStandIn, Status: proto.StatusIdle, UpdatedAt: now},
		{SessionID: agyDesktopPrefix + noTranscriptID, Agent: agyDesktopRuntimeID, AgentLabel: agyStandIn, Title: agyStandIn, LastText: "Created the watchdog health check service and reported back", Status: proto.StatusUnknown, UpdatedAt: now},
		{SessionID: agyDesktopPrefix + titledID, Agent: agyDesktopRuntimeID, AgentLabel: agyStandIn, Title: "Fix Local Extension Installation", Cwd: "/explicit/workspace", Status: proto.StatusIdle, UpdatedAt: now},
		{SessionID: agyDesktopPrefix + manualID, Agent: agyDesktopRuntimeID, AgentLabel: agyStandIn, Title: agyStandIn, TitleManual: true, TitleSource: proto.TitleSourceManual, Cwd: "/explicit/manual", LastText: "Should not overwrite manual title", Status: proto.StatusIdle, UpdatedAt: now},
		{SessionID: agyDesktopPrefix + populatedSubID, Agent: agyDesktopRuntimeID, AgentLabel: agyStandIn, Title: "Audit retry loop summary", Cwd: repoDir, Status: proto.StatusDone, UpdatedAt: now},
		{SessionID: agyDesktopPrefix + startedSubID, Agent: agyDesktopRuntimeID, AgentLabel: agyStandIn, Title: "Persona started summary", Cwd: repoDir, StartedByPersona: true, Status: proto.StatusDone, UpdatedAt: now},
		{SessionID: agyDesktopPrefix + blockedSubID, Agent: agyDesktopRuntimeID, AgentLabel: agyStandIn, Title: "Approval needed", Cwd: repoDir, IsSubagent: true, ParentSessionID: agyDesktopPrefix + rootID, Status: proto.StatusBlocked, UpdatedAt: now},
	}
	n.runtimes.setSessions(rt, normalizeRuntimeSessions(rt, rawRows))

	byID := map[string]proto.Session{}
	for _, row := range listSessions(t, n) {
		byID[row.SessionID] = row
	}

	// 1. Root session: cwd from workspace.txt, title from first prompt, space filled, context_window resolved.
	rootRow := byID[agyDesktopPrefix+rootID]
	if rootRow.Cwd != repoDir || rootRow.SpaceID != repoDir || rootRow.SpaceName != "persona" {
		t.Fatalf("root cwd/space = (%q, %q, %q), want %q", rootRow.Cwd, rootRow.SpaceID, rootRow.SpaceName, repoDir)
	}
	if rootRow.Title != "Fix local desktop cwd and untitled issue…" || rootRow.TitleSource != proto.TitleSourcePrompt {
		t.Fatalf("root title = %q (source %q), want clipped prompt", rootRow.Title, rootRow.TitleSource)
	}

	// 2. Subagent listed before parent: inherits parent cwd from disk/row and gets SYSTEM_MESSAGE task prompt title.
	subRow := byID[agyDesktopPrefix+subID]
	if subRow.Cwd != repoDir || subRow.Title != "Verify PR #42 unit tests" || subRow.TitleSource != proto.TitleSourcePrompt {
		t.Fatalf("subagent = (%q, %q, %q)", subRow.Cwd, subRow.Title, subRow.TitleSource)
	}

	// 3. Subagent whose parent is not in the active runtime list: inherits parent cwd from parent brain on disk.
	diskSubRow := byID[agyDesktopPrefix+diskOnlySubID]
	if diskSubRow.Cwd != otherRepoDir || diskSubRow.Title != "Inspect remote deployment health" || diskSubRow.TitleSource != proto.TitleSourcePrompt {
		t.Fatalf("disk-parent subagent = (%q, %q, %q)", diskSubRow.Cwd, diskSubRow.Title, diskSubRow.TitleSource)
	}

	// 4. Transcript-absent row: falls back to home for cwd and LastText for stand-in title.
	noTransRow := byID[agyDesktopPrefix+noTranscriptID]
	if noTransRow.Cwd != n.home || noTransRow.Title != "Created the watchdog health check servic…" || noTransRow.TitleSource != proto.TitleSourcePrompt {
		t.Fatalf("no-transcript row = (%q, %q, %q)", noTransRow.Cwd, noTransRow.Title, noTransRow.TitleSource)
	}

	// 5. Explicit non-stand-in title and explicit cwd are preserved untouched (and non-subagent stays top-level).
	titledRow := byID[agyDesktopPrefix+titledID]
	if titledRow.Title != "Fix Local Extension Installation" || titledRow.Cwd != "/explicit/workspace" || titledRow.TitleSource == proto.TitleSourcePrompt || titledRow.IsSubagent || titledRow.ParentSessionID != "" {
		t.Fatalf("titled row mutated unexpectedly: %+v", titledRow)
	}

	// 6. Manual title is never overwritten even if equal to stand-in text.
	manualRow := byID[agyDesktopPrefix+manualID]
	if manualRow.Title != agyStandIn || !manualRow.TitleManual || manualRow.TitleSource != proto.TitleSourceManual {
		t.Fatalf("manual title mutated unexpectedly: %+v", manualRow)
	}

	// 7. Subagent row that already has cwd, explicit title, and UpdatedAt still gets subagent attribution.
	popSub := byID[agyDesktopPrefix+populatedSubID]
	if !popSub.IsSubagent || !popSub.AgentIntroduced() || popSub.ParentSessionID != agyDesktopPrefix+rootID || popSub.Title != "Audit retry loop summary" {
		t.Fatalf("populated subagent missed attribution: isSub=%v intro=%v parent=%q title=%q", popSub.IsSubagent, popSub.AgentIntroduced(), popSub.ParentSessionID, popSub.Title)
	}

	// 8. StartedByPersona rows are never reclassified as subagents from transcript parent metadata.
	startedSub := byID[agyDesktopPrefix+startedSubID]
	if startedSub.IsSubagent || startedSub.ParentSessionID != "" {
		t.Fatalf("StartedByPersona row reclassified as subagent: %+v", startedSub)
	}

	// 9. Blocked subagent rows stay parent-less while waiting for approval (keeping only asking_parent_session_id).
	blockedSub := byID[agyDesktopPrefix+blockedSubID]
	if blockedSub.IsSubagent || blockedSub.ParentSessionID != "" || blockedSub.AskingParentSessionID() != agyDesktopPrefix+rootID {
		t.Fatalf("blocked subagent lost parent-less contract: isSub=%v parent=%q asking=%q", blockedSub.IsSubagent, blockedSub.ParentSessionID, blockedSub.AskingParentSessionID())
	}
}

func TestAgyDesktopScopedNodeDoesNotFallbackToHome(t *testing.T) {
	n, _ := testNode(t)
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", t.TempDir())
	scopedDir := filepath.Join(n.home, "scoped-project")
	n.sessionScope = &nodeSessionScope{dir: scopedDir}

	n.runtimes = newRuntimeRegistry()
	rt := n.runtimes.add(nil)
	rt.ready = true
	rt.hello.Runtime = agyDesktopRuntimeID
	rt.hello.Agent = agyDesktopRuntimeID
	rt.hello.Name = agyStandIn

	n.runtimes.setSessions(rt, normalizeRuntimeSessions(rt, []proto.Session{{
		SessionID:  agyDesktopPrefix + "88888888-9999-4aaa-8bbb-cccccccccccc",
		Agent:      agyDesktopRuntimeID,
		AgentLabel: agyStandIn,
		Title:      agyStandIn,
		Cwd:        "",
		Status:     proto.StatusIdle,
		UpdatedAt:  time.Now().UTC(),
	}}))

	if rows := listSessions(t, n); len(rows) != 0 {
		t.Fatalf("scoped node leaked out-of-scope empty-cwd desktop row: %+v", rows)
	}
}

func TestAgyDesktopEnrichReadsAntigravityIDERoot(t *testing.T) {
	n, _ := testNode(t)
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", t.TempDir())

	ideRoot := filepath.Join(n.home, ".gemini", "antigravity-ide")
	rootID := "99991111-2222-4333-8444-555566667777"
	diskParentID := "99992222-3333-4444-8555-666677778888"
	diskOnlySubID := "99993333-4444-4555-8666-777788889999"

	repoDir := filepath.Join(n.home, "repos", "ide-workspace")
	parentRepoDir := filepath.Join(n.home, "repos", "ide-parent")

	// An empty brain directory under ~/.gemini/antigravity must not shadow a real transcript under ~/.gemini/antigravity-ide.
	if err := os.MkdirAll(filepath.Join(n.home, ".gemini", "antigravity", "brain", rootID), 0o755); err != nil {
		t.Fatal(err)
	}

	agyTestFile(t, ideRoot, rootID,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"<USER_REQUEST>\nContent of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: `+repoDir+`\n</persona-context>\n\nDebug Antigravity IDE reconnect\n</USER_REQUEST>"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-4-neon-xhigh","input_tokens":1200,"output_tokens":300,"content":"Checking reconnect flow."}`+"\n",
	)
	agyTestFile(t, ideRoot, diskParentID,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Content of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: `+parentRepoDir+`\n</persona-context>\n\nParent IDE task"}`+"\n",
	)
	agyTestFile(t, ideRoot, diskOnlySubID,
		`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-30T04:37:15Z sender=`+diskParentID+` priority=HIGH content=Verify IDE subagent logs\n</SYSTEM_MESSAGE>"}`+"\n",
	)

	n.runtimes = newRuntimeRegistry()
	rt := n.runtimes.add(nil)
	rt.ready = true
	rt.hello.Runtime = agyDesktopRuntimeID
	rt.hello.Agent = agyDesktopRuntimeID
	rt.hello.Name = agyStandIn

	n.runtimes.setSessions(rt, normalizeRuntimeSessions(rt, []proto.Session{
		{
			SessionID:     agyDesktopPrefix + rootID,
			Agent:         agyDesktopRuntimeID,
			AgentLabel:    agyStandIn,
			Title:         agyStandIn,
			Cwd:           "",
			Model:         "gemini-4-neon-xhigh",
			ContextTokens: 1200,
			Status:        proto.StatusDone,
		},
		{
			SessionID:  agyDesktopPrefix + diskOnlySubID,
			Agent:      agyDesktopRuntimeID,
			AgentLabel: agyDesktopStandIn,
			Title:      agyDesktopStandIn,
			Cwd:        "",
			Status:     proto.StatusIdle,
			UpdatedAt:  time.Now().UTC(),
		},
	}))

	byID := map[string]proto.Session{}
	for _, row := range listSessions(t, n) {
		byID[row.SessionID] = row
	}

	rootRow := byID[agyDesktopPrefix+rootID]
	if rootRow.Cwd != repoDir {
		t.Fatalf("IDE root cwd = %q, want %q", rootRow.Cwd, repoDir)
	}
	if rootRow.SpaceID != repoDir || rootRow.SpaceName != "ide-workspace" {
		t.Fatalf("IDE root space = (%q, %q), want (%q, %q)", rootRow.SpaceID, rootRow.SpaceName, repoDir, "ide-workspace")
	}
	if rootRow.Title != "Debug Antigravity IDE reconnect" || rootRow.TitleSource != proto.TitleSourcePrompt {
		t.Fatalf("IDE root title = %q (source %q), want %q", rootRow.Title, rootRow.TitleSource, "Debug Antigravity IDE reconnect")
	}
	if rootRow.UpdatedAt.IsZero() {
		t.Fatalf("IDE root UpdatedAt was not backfilled from transcript mtime")
	}

	subRow := byID[agyDesktopPrefix+diskOnlySubID]
	if subRow.Cwd != parentRepoDir {
		t.Fatalf("IDE disk-parent subagent cwd = %q, want %q", subRow.Cwd, parentRepoDir)
	}
	if subRow.Title != "Verify IDE subagent logs" || subRow.TitleSource != proto.TitleSourcePrompt {
		t.Fatalf("IDE disk-parent subagent title = %q (source %q), want %q", subRow.Title, subRow.TitleSource, "Verify IDE subagent logs")
	}
}
