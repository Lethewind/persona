package archguard

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A private-DM visitor's tree (their full session, what it opened and started, however deep) starts nothing the hub
// has not decided is theirs before the computer is asked (#33523): the assistant's call keeps such a start as theirs
// under the session id the hub gives it, or refuses it (larkxdm.Service.KeepStart). It reads whose tree the start is
// in from the call's mark (requestrole.WithVisitor; a conversation's DMVisitor), the to-do the start is for
// (placementTaskKey, or the call's todo_creation_id), or what started it (startResolved's startFromKey). The test finds
// the start paths as TestEveryStartPathIsSupervisedOrOptedOut does, in every package of the assistant and the modules
// and in the hub's own routes:
// each start entry says the function that decides whose tree it is, the function that refuses a start from a visitor's
// tree (or from one whose tree cannot be told), or why no visitor's tree makes a new session through it, so a new start
// path cannot skip the decision silently.

// visitorStarts are the start entries a visitor's tree reaches, and the function that decides whose tree the start is
// in: it must mention one of visitorDecisions.
var visitorStarts = map[string]string{
	"runTool":                  "tool",                     // agent_start: the tool call's mark (and the to-do it is for, todo_creation_id)
	"toolConversationNew":      "toolConversationNew",      // the new conversation's DMVisitor, from the call's mark
	"dispatchStart":            "startResolved",            // started from the calling Agent
	"taskSpawn":                "startTaskAgent",           // the spawned task's to-do
	"runPlanTaskStart":         "startTaskAgent",           // a planned task's to-do, whoever presses Start
	"executeOwnerTodoHandoff":  "startTaskAgent",           // the owner's handoff of a visitor's to-do
	"startTaskSuccessor":       "startTaskSuccessor",       // the to-do its stopped Agents were on
	"tryWorkTurn1Failover":     "startResolved",            // Turn-1 zero-progress 503/529 replacement bound to the same to-do (startTaskAgent/startResolved)
	"startRoleWorker":          "startResolved",            // a role stage's or verification seat's to-do
	"runAutoReview":            "runAutoReview",            // the reviewed to-do
	"startSessionReview":       "startResolved",            // started from the reviewed session
	"A2ALaunch":                "startResolved",            // started from the session that sent the task (a2ahop, its Host's StartResolved)
	"runTaskOnce":              "taskStartParams",          // a scheduled run: its task's DMVisitor
	"StartGuest":               "StartGuest",               // the visitor's own full session: its DMVisitor
	"deliverExternalWatchWake": "deliverExternalWatchWake", // the rule's stored creator mark (Visitor/DMVisitor); tool-created rules reach non-owner outward conversations, while a private-DM visitor root is only stored directly because DM visitors cannot call watch_source
}

// visitorOutOfReach are the start entries through which no visitor's tree makes a new session, with why.
var visitorOutOfReach = map[string]string{
	"resumeAndSend":             "a resume makes no new session: the resumed one is whose it was",
	"continueTimedOut":          "a resume makes no new session: the resumed one is whose it was",
	"deliverSessionReview":      "a message to, or a resume of, the reviewed session: no new session",
	"startBotRun":               "a Lark message or the owner's /read in a group: Lark /agent's conversation, not a DM visitor's",
	"startChannelConversation":  "a plugin channel's message opens the owner's own conversation",
	"request":                   "the hub bus's assistant.start: an app opening a conversation for the owner",
	"startRoutes":               "the apps' new conversation: the owner started it by hand",
	"executeInteractiveTurn":    "the same app start run from the turn queue: the owner started it by hand",
	"deliverQueuedInboxHandoff": "the owner's confirmed Inbox handoff to a new conversation",
	"startChatAgent":            "the Lark bot's start card: the owner started the Agent by hand",
	"ReserveMain":               "the owner's own main conversation on a fresh installation",
	"startInboxAgentAuthorized": "an Inbox event's Agent: the Inbox's, not a DM visitor's",
	"draftReplyWithAgent":       "an Inbox event's drafting Agent: the Inbox's, not a DM visitor's",
	"StartRepairAgent":          "a launcher repair Agent the launcher health checks start",
	"StartHandoffGuest":         "a proxy reply's one-tool guest: a guest's start is held by the guest's own record",
	"StartGroupGuest":           "a group teammate's isolated guest: a guest's start is held by the guest's own record",
	"startBackground":           "the background supervisor's own conversation",
	"startReviewConversation":   "the weekly review meeting's call conversation the owner booked",
	"StartReplacement":          "the owner's direction handoff in the app: a direction's replacement conversation",
	"startSession":              "the apps' POST /api/v1/sessions (the hub's): an app starting an Agent for the owner",
	"busReplayHeldStart":        "the owner's own start from the app, held while its computer was away and played again",
	// Only the main conversation or an app asks for a progress run (Progress.mainCaller); else the owner coming back.
	"begin": "the owner's progress run's own conversation",
}

// visitorRefusals are the start entries of the owner's own features that start from a session the app names, the
// function (package.function, under internal/assistant) that refuses one in a visitor's tree, or whose tree cannot be
// told, and the Host method it asks that of: it must call it. A hub route's (hub.function) asks the session's manager
// over the bus (the method it names): the entry must call it.
var visitorRefusals = map[string][2]string{
	"openAside":         {"aside.asideEligible", "GuestOrVisitor"}, // a side chat of the conversation (and its promotion, aside_promote.go)
	"Fork":              {"checkpointfork.Fork", "Forks"},          // a checkpoint fork's candidate of the session
	"forkSession":       {"hub.carry", "carrying"},                 // the hub's branch or side chat of a session, or its promotion
	"clearSession":      {"hub.carry", "carrying"},                 // the hub's Clear of a session: a fresh one in its place
	"continueInNewChat": {"hub.forks", "AgentForksMethod"},         // the hub's Continue in new chat of a session
	"sessionModes":      {"hub.forks", "AgentForksMethod"},         // the hub's launcher switch of a session (the next message carries it out)
	"sendMessageOnce":   {"hub.carrying", "forks"},                 // the hub's message carrying out a launcher switch (apply_switch); a waiting Codex's first message is named, never refused
}

// visitorDecisions are what a deciding function names.
var visitorDecisions = []string{"WithVisitor", "DMVisitor", "placementTaskKey", "startFromKey"}

func TestEveryStartPathSaysWhoseTreeItIsIn(t *testing.T) {
	t.Parallel()
	funcs, entries := startPaths(t)
	var missing []string
	for _, name := range entries {
		_, decided := visitorStarts[name]
		_, refused := visitorRefusals[name]
		if _, out := visitorOutOfReach[name]; !decided && !refused && !out {
			missing = append(missing, name+" ("+funcs[name].file+")")
		}
	}
	if len(missing) > 0 {
		t.Errorf("these functions start an Agent or open a conversation but say neither how whose tree it is in is decided, "+
			"nor where a visitor's tree is refused, nor why no visitor's tree makes a new session through them: %s. Add each "+
			"to visitorStarts with the function that decides it, to visitorRefusals with the one that refuses it, or to "+
			"visitorOutOfReach with the reason", strings.Join(missing, ", "))
	}
	for name, via := range visitorStarts {
		if !slices.Contains(entries, name) {
			t.Errorf("visitorStarts lists %s, which starts nothing any more: take it off", name)
		}
		if f, ok := funcs[via]; !ok {
			t.Errorf("%s's visitor is said to be decided in %s, which does not exist", name, via)
		} else if !slices.ContainsFunc(visitorDecisions, f.mentions) {
			t.Errorf("%s's visitor is said to be decided in %s, which names none of %v", name, via, visitorDecisions)
		}
	}
	for name, via := range visitorRefusals {
		dir, fn, _ := strings.Cut(via[0], ".")
		if !slices.Contains(entries, name) {
			t.Errorf("visitorRefusals lists %s, which starts nothing any more: take it off", name)
		}
		path, asks := filepath.Join("..", "assistant", dir), func(f pkgFunc) bool { return f.hostCalls[via[1]] }
		if dir == "hub" { // the hub's route asks the session's manager over the bus
			path, asks = filepath.Join("..", "hub"), func(f pkgFunc) bool { return f.mentions(via[1]) && funcs[name].calls[fn] }
		}
		if f, ok := parsePackageFuncs(t, path)[fn]; !ok || !asks(f) {
			t.Errorf("%s is said to refuse a visitor's tree in %s, which does not ask its Host's %s", name, via[0], via[1])
		}
	}
	for name, why := range visitorOutOfReach {
		if !slices.Contains(entries, name) || why == "" {
			t.Errorf("visitorOutOfReach lists %s, which starts nothing any more or has no reason: take it off", name)
		}
	}
}
