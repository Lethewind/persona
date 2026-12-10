//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInboxHandlingVisibilitySnapshot(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.Main = "main" })
	for id, origin := range map[string]string{
		"main": OriginInbox, "inbox": OriginInbox, "user": OriginUser,
		"channel": OriginChannel, "task": OriginTask, "spawned": OriginSpawned,
		"extension": OriginExtension, "lark-agent": OriginLarkAgent,
	} {
		s.originSet(ctx, "server", id, origin, "ref", "")
	}
	for _, v := range s.snapshot(ctx).Sessions {
		if want := v.SessionID == "inbox"; v.Archived != want {
			t.Errorf("%s: archived=%v, want %v", v.SessionID, v.Archived, want)
		}
	}
	// The default is derived from saved origins, including conversations from before the upgrade.
	s.origins.mu.Lock()
	s.origins.loaded = false
	s.origins.mu.Unlock()
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "inbox"})
	for _, v := range s.snapshot(ctx).Sessions {
		if v.SessionID == "inbox" && (!v.Archived || v.OriginRef != "ref") {
			t.Fatalf("continuing a recovered handling chat exposed it: %+v", v)
		}
	}
}

func TestInboxHandlingVisibilityListsAndLookup(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub()
	f.hello.Assistant.MachineID = "box"
	f.hello.Assistant.Machines = []string{"box"}
	f.devices = []Device{{ID: "box", Home: "/home/u"}}
	d := newFleetDevs()
	d.add("box", "Computer")
	st := newFleetMem()
	s := New(Options{Hub: f, Devices: d, Store: func() Store { return st }})
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "box", "main" })
	d.setSessions("box", []proto.Session{
		{SessionID: "main", Cwd: "/home/u/.persona/assistant", Status: proto.StatusDone},
		{SessionID: "inbox", Cwd: "/home/u/.persona/assistant", Status: proto.StatusDone},
		{SessionID: "user", Cwd: "/home/u/.persona/assistant", Status: proto.StatusDone},
	})
	s.originSet(ctx, "box", "inbox", OriginInbox, "example:item", "")
	for _, list := range [][]proto.Session{
		s.view(ctx, false).Conversations,
		func() []proto.Session { list, _ := s.conversations(ctx, false, ""); return list }(),
	} {
		if len(list) != 2 {
			t.Fatalf("default list: %+v", list)
		}
		for _, c := range list {
			if c.SessionID == "inbox" {
				t.Fatal("the default list contains an Inbox handling chat")
			}
		}
	}
	if got := s.view(ctx, true).Conversations; len(got) != 3 {
		t.Fatalf("archived history lost the handling chat: %+v", got)
	}
	c, err := s.assistantConversation(ctx, "inbox")
	if err != nil || !c.Archived || c.OriginRef != "example:item" {
		t.Fatalf("the Inbox link cannot resolve its processing chat: %+v, %v", c, err)
	}
}

func TestInboxHandlingVisibilityKeepsInstructions(t *testing.T) {
	ctx := context.Background()
	h, _, it := handledHub(t)
	h.Service.originSet(ctx, "server", "s1", OriginInbox, it.ID, "")
	if _, err := suggestTool(t, h, `{"kind":"conclusion","text":"Check the schedule","outcome":"fyi"}`); err != nil {
		t.Fatal(err)
	}
	code, _ := suggestionCall(t, h, it.ID, `{"version":1,"action":"instruct","text":"Check the deadline first"}`)
	if code != 200 {
		t.Fatalf("instruction returned %d", code)
	}
	toldConv(t, h, "Check the deadline first")
	h.Service.inbox.mu.Lock()
	listed := it.listed()
	h.Service.inbox.mu.Unlock()
	if listed.Agent.SessionID != "s1" || listed.Handling.State != HandlingLooking {
		t.Fatalf("the instruction did not continue the same chat: %+v", listed)
	}
	linked := false
	for _, e := range listed.Chain {
		if e.Link != nil && e.Link.SessionID == "s1" {
			linked = true
		}
	}
	if !linked {
		t.Fatal("the Inbox chain lost the processing-chat link")
	}
	h.Service.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "s1"})
	for _, v := range h.Service.snapshot(ctx).Sessions {
		if v.SessionID == "s1" && !v.Archived {
			t.Fatal("an instruction brought the processing chat into the default list")
		}
	}
	// The item's API still carries its processing conversation and handling chain.
	code, detail := inboxCall(t, h.routes(), "GET", "/api/v1/inbox/"+it.ID, "")
	agent, ok := detail["agent"].(map[string]any)
	if code != 200 || !ok || agent["session_id"] != "s1" {
		t.Fatalf("item detail: %d %v", code, detail)
	}
}

func visibilityTestConfig() *assistantwire.InboxVisibilityConfig {
	return &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, Chats: []string{"synthetic-private"}}
}

func TestInboxVisibilityMatch(t *testing.T) {
	newItem := func(chat string, direct bool) *InboxItem {
		it := actionItem("lark:visibility", time.Now())
		it.Source = "lark"
		it.Lark = &InboxLark{FeedID: chat, IsGroup: !direct}
		return it
	}
	cfg := visibilityTestConfig()
	if inboxVisibilityMatch(newItem("synthetic-work-dm", true), cfg) {
		t.Fatal("an explicit private-chat list excluded an unlisted work DM")
	}
	if !inboxVisibilityMatch(newItem("synthetic-private", false), cfg) {
		t.Fatal("an explicitly listed group was not excluded")
	}
	cfg = &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, DirectChats: true}
	if !inboxVisibilityMatch(newItem("synthetic-work-dm", true), cfg) || inboxVisibilityMatch(newItem("synthetic-group", false), cfg) {
		t.Fatal("the direct-chat switch did not distinguish direct and group chats")
	}
	if !inboxVisibilityMatch(&InboxItem{Source: "lark", Kind: KindDM}, cfg) {
		t.Fatal("unknown Lark chat type did not fail closed with the direct-chat switch on")
	}
	var zero *assistantwire.InboxVisibilityConfig
	if inboxVisibilityMatch(newItem("synthetic-private", true), zero) {
		t.Fatal("nil visibility config changed legacy behavior")
	}
}

func TestInboxVisibilityQuarantineReleasesQueuedAndHandling(t *testing.T) {
	for _, running := range []bool{false, true} {
		name := "queued"
		if running {
			name = "handling"
		}
		t.Run(name, func(t *testing.T) {
			h := agentHub(t)
			h.enableTwin()
			it := actionItem("lark:synthetic-private:1", time.Now())
			it.Source = "lark"
			it.Lark.FeedID = "synthetic-private"
			h.Service.inbox.items[it.ID] = it
			now := time.Now()
			if got := h.Service.inbox.escalate(now.Add(-time.Hour), now); len(got) != 1 {
				t.Fatal("test item did not enter AI handling")
			}
			if running {
				it.Agent.State, it.Agent.SessionID = AgentRunning, "synthetic-session"
				h.Service.inbox.setHandling(it, HandlingLooking, "", now)
			}
			h.Service.quarantineInboxVisibility(context.Background(), visibilityTestConfig())
			if !it.VisibilityExcluded {
				t.Fatal("quarantine marker was not persisted on the item")
			}
			checkPolicyReleased(t, it, h.Service.inbox.userLang())
			if running && (it.Agent.MachineID != "" || it.Agent.SessionID != "" || it.Handling.MachineID != "" || it.Handling.SessionID != "") {
				t.Fatalf("quarantine left a live handling session attached: agent=%+v handling=%+v", it.Agent, it.Handling)
			}
			before := len(conversationStarts(h.f))
			h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
			if got := len(conversationStarts(h.f)); got != before {
				t.Fatalf("quarantined item started %d conversations", got-before)
			}
		})
	}
}

func TestInboxVisibilityQueuePassQuarantinesWithoutHandPass(t *testing.T) {
	h := agentHub(t)
	h.enableTwin()
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = visibilityTestConfig() })
	h.Service.inbox.cfgMu.Lock()
	h.Service.inbox.cfg = assistantwire.InboxConfig{}
	h.Service.inbox.cfgAt = time.Now()
	h.Service.inbox.cfgMu.Unlock()
	it := actionItem("lark:synthetic-private:direct-queue", time.Now())
	it.Source = "lark"
	it.Lark.FeedID = "synthetic-private"
	it.Agent = &InboxAgent{State: AgentQueued}
	h.Service.inbox.items[it.ID] = it
	before := len(conversationStarts(h.f))
	h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
	if !it.VisibilityExcluded {
		t.Fatal("queue pass did not persist the current visibility exclusion")
	}
	checkPolicyReleased(t, it, h.Service.inbox.userLang())
	if got := len(conversationStarts(h.f)); got != before {
		t.Fatalf("newly excluded stored chat started %d handling conversations", got-before)
	}
}

func TestInboxVisibilityQuarantineBlocksExistingSuggestion(t *testing.T) {
	h, lark, it := handledHub(t)
	it.Source = "lark"
	it.Lark.FeedID = "synthetic-private"
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"Synthetic reply before quarantine"}`); err != nil {
		t.Fatal(err)
	}
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = visibilityTestConfig() })
	h.Service.quarantineInboxVisibility(context.Background(), visibilityTestConfig())
	if currentSuggestion(it) == nil {
		t.Fatal("quarantine deleted the suggestion instead of retaining its audit")
	}
	if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true); err == nil {
		t.Fatal("quarantined suggestion was confirmed")
	}
	if len(lark.got) != 0 {
		t.Fatalf("quarantined suggestion called the sender: %+v", lark.got)
	}
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"Synthetic replacement"}`); err == nil {
		t.Fatal("quarantined item accepted a new suggestion")
	}
}

func TestInboxVisibilityFreshSuggestAndConfirm(t *testing.T) {
	h, lark, it := handledHub(t)
	it.Source = "lark"
	it.Lark.FeedID = "synthetic-private"
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"Synthetic reply before visibility changes"}`); err != nil {
		t.Fatal(err)
	}
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = visibilityTestConfig() })
	h.Service.inbox.cfgMu.Lock()
	h.Service.inbox.cfg = assistantwire.InboxConfig{}
	h.Service.inbox.cfgAt = time.Now()
	h.Service.inbox.cfgMu.Unlock()
	g := currentSuggestion(it)
	if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true); err == nil {
		t.Fatal("stale disabled cache confirmed a newly excluded reply")
	}
	if currentSuggestion(it) != g {
		t.Fatal("fresh visibility denial consumed the suggestion")
	}
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"Synthetic replacement through stale cache"}`); err == nil {
		t.Fatal("stale disabled cache published a reply for a newly excluded chat")
	}
	if len(lark.got) != 0 {
		t.Fatalf("fresh visibility denial called the sender: %+v", lark.got)
	}
}

func TestInboxVisibilityFreshNonReplySuggestion(t *testing.T) {
	t.Run("before association", func(t *testing.T) {
		h, _, it := handledHub(t)
		it.Source = "lark"
		it.Lark.FeedID = "synthetic-private"
		h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = visibilityTestConfig() })
		h.Service.inbox.cfgMu.Lock()
		h.Service.inbox.cfg = assistantwire.InboxConfig{}
		h.Service.inbox.cfgAt = time.Now()
		h.Service.inbox.cfgMu.Unlock()
		if _, err := suggestTool(t, h, `{"kind":"conclusion","text":"Synthetic private conclusion","outcome":"fyi"}`); err == nil {
			t.Fatal("stale disabled cache published a conclusion for a newly excluded chat")
		}
		if currentSuggestion(it) != nil {
			t.Fatalf("newly excluded conclusion was stored: %+v", currentSuggestion(it))
		}
	})
	t.Run("after association wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := agentHub(t)
			oldWait := inboxDraftWait
			inboxDraftWait = time.Second
			t.Cleanup(func() { inboxDraftWait = oldWait })
			h.in.mu.Lock()
			h.in.configQueue = []assistantwire.InboxConfig{{}, {Visibility: visibilityTestConfig()}}
			h.in.mu.Unlock()
			it := actionItem("lark:visibility-association-wait", time.Now())
			it.Source = "lark"
			it.Lark.FeedID = "synthetic-private"
			it.Agent = &InboxAgent{State: AgentRunning, Task: "synthetic-task"}
			h.Service.inbox.items[it.ID] = it
			h.Service.inbox.waitHook = func() {
				h.Service.inbox.mu.Lock()
				it.Agent.SessionID = "session-visibility-association"
				h.Service.inbox.mu.Unlock()
			}
			_, _, err := h.Service.suggest(context.Background(), "session-visibility-association", suggestIn{Kind: SuggestConclusion, Text: "Delayed private conclusion", Outcome: "fyi"})
			if err == nil {
				t.Fatal("conclusion used the pre-wait visibility configuration")
			}
			if currentSuggestion(it) != nil {
				t.Fatalf("newly excluded delayed conclusion was stored: %+v", currentSuggestion(it))
			}
		})
	})
}

func TestInboxVisibilityRecheckAfterReservationSave(t *testing.T) {
	h, lark, it := handledHub(t)
	it.Source = "lark"
	it.Lark.FeedID = "synthetic-private"
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"Synthetic reply before visibility changes"}`); err != nil {
		t.Fatal(err)
	}
	st := &recoveryBeforeWriteStore{inboxMemStore: h.st, before: func() {
		h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = visibilityTestConfig() })
	}}
	h.Service.setStore(func() Store { return st })
	if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true); err == nil {
		t.Fatal("reply was confirmed after its chat became excluded during persistence")
	}
	if len(lark.got) != 0 {
		t.Fatalf("pre-send visibility recheck called the sender: %+v", lark.got)
	}
}

func TestInboxVisibilityFinalSendUsesFreshConfig(t *testing.T) {
	h, lark, it := handledHub(t)
	h.Service.inbox.mu.Lock()
	it.Source = "lark"
	it.Lark.FeedID = "synthetic-private"
	h.Service.inbox.mu.Unlock()
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"Synthetic reply before the final visibility gate"}`); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.cfgMu.Lock()
	h.Service.inbox.cfg = assistantwire.InboxConfig{}
	h.Service.inbox.cfgAt = time.Now()
	h.Service.inbox.cfgMu.Unlock()
	h.in.mu.Lock()
	h.in.configQueue = []assistantwire.InboxConfig{
		{},                                   // confirmation before the edit-veto preflight
		{},                                   // confirmation after the veto
		{},                                   // reservation recheck
		{},                                   // per-item send-mutex recheck before the veto
		{Visibility: visibilityTestConfig()}, // final authorization immediately before the outward send
	}
	h.in.mu.Unlock()
	if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true); err == nil {
		t.Fatal("reply bypassed the final fresh visibility gate")
	}
	if len(lark.got) != 0 {
		t.Fatalf("final fresh visibility denial called the sender: %+v", lark.got)
	}
}

func TestInboxVisibilityQuarantineKeepsSentAuditWithoutResending(t *testing.T) {
	h, lark, it := handledHub(t)
	h.Service.inbox.mu.Lock()
	it.Source = "lark"
	it.Lark.FeedID = "synthetic-private"
	h.Service.inbox.mu.Unlock()
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"Synthetic already-sent reply"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true); err != nil {
		t.Fatal(err)
	}
	if len(lark.got) != 1 {
		t.Fatalf("test setup sent %d replies, want one", len(lark.got))
	}
	a := suggestionAttempt(it, 1)
	if a == nil || a.Status != suggestionSent {
		t.Fatalf("test setup has no sent attempt: %+v", a)
	}
	text, proposal := a.Text, a.Proposal
	h.Service.quarantineInboxVisibility(context.Background(), visibilityTestConfig())
	h.Service.quarantineInboxVisibility(context.Background(), visibilityTestConfig())
	if !it.VisibilityExcluded || len(it.SuggestionAttempts) != 1 || a.Status != suggestionSent || a.Text != text || a.Proposal != proposal {
		t.Fatalf("sent audit changed during quarantine: %+v", it.SuggestionAttempts)
	}
	if len(lark.got) != 1 {
		t.Fatalf("quarantine re-sent the historical attempt: %+v", lark.got)
	}
}

func TestInboxVisibilityHandedSuggestionUsesFreshConfig(t *testing.T) {
	h, _, it := handoffHub(t)
	handOff(t, h, it)
	h.Service.inbox.mu.Lock()
	it.Source = "lark"
	it.Lark.FeedID = "synthetic-private"
	h.Service.inbox.mu.Unlock()
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = visibilityTestConfig() })
	h.Service.inbox.cfgMu.Lock()
	h.Service.inbox.cfg = assistantwire.InboxConfig{}
	h.Service.inbox.cfgAt = time.Now()
	h.Service.inbox.cfgMu.Unlock()
	if _, err := mainSuggest(h, "m1", `{"item":"lark:f1:100","kind":"agent","text":"Inspect the synthetic private request"}`); err == nil {
		t.Fatal("handed-off suggestion used the stale disabled visibility cache")
	}
	if currentSuggestion(it) != nil {
		t.Fatalf("newly excluded handed-off suggestion was published: %+v", currentSuggestion(it))
	}
}

// An Agent for an Inbox item, handed off or started as usual, reads the visibility exclusion afresh: a newly excluded
// item starts no session.
func TestInboxVisibilityAgentUsesFreshConfig(t *testing.T) {
	for _, handed := range []bool{true, false} {
		t.Run(map[bool]string{true: "handed off", false: "normal"}[handed], func(t *testing.T) {
			h := agentHub(t)
			h.setConfig(func(c *assistantwire.InboxConfig) {
				c.Agent.Enabled = true
				c.Visibility = visibilityTestConfig()
			})
			h.Service.inbox.cfgMu.Lock()
			h.Service.inbox.cfg = assistantwire.InboxConfig{}
			h.Service.inbox.cfgAt = time.Now()
			h.Service.inbox.cfgMu.Unlock()
			it := disabledTwinItem(h, "visibility-agent", HandlingDone, AgentSkipped, "parent-session")
			it.Source = "lark"
			it.Lark = &InboxLark{FeedID: "synthetic-private", IsGroup: true}
			g := &InboxSuggestion{Version: 1, Kind: SuggestAgent, Text: "Inspect the synthetic private request", At: time.Now(), MachineID: "server"}
			var err error
			if handed {
				_, err = h.Service.confirmHandedAgent(context.Background(), it, g, g.Text, false, nil, nil, SessionRef{MachineID: "server", SessionID: "handoff-session"}, "Synthetic")
			} else {
				_, err = h.Service.confirmAgent(context.Background(), it, g, g.Text, false, nil, nil)
			}
			if err == nil {
				t.Fatal("the Agent bypassed fresh visibility")
			}
			h.f.mu.Lock()
			starts := len(h.f.starts)
			h.f.mu.Unlock()
			if starts != 0 {
				t.Fatalf("newly excluded Agent started %d sessions", starts)
			}
		})
	}
}

func TestInboxVisibilityToolVetoBeforeConnectorCall(t *testing.T) {
	h, _, it := handledHub(t)
	ext := &policyExtensions{read: map[string]bool{"lark_messages": true, "lark_search": true}}
	h.Service.SetExtensions(ext)
	h.setConfig(func(c *assistantwire.InboxConfig) {
		c.Agent.ReadProfile = "source_only"
		c.Agent.ConnectorTools = []string{"lark_messages", "lark_search"}
		c.Visibility = visibilityTestConfig()
	})
	h.Service.originSet(t.Context(), "server", "s1", OriginInbox, it.ID, "")
	for _, call := range []struct {
		name string
		args string
	}{
		{name: "lark_messages", args: `{"chat_id":"synthetic-private"}`},
		{name: "lark_messages", args: `{"thread":"synthetic-unverifiable-thread"}`},
		{name: "lark_search", args: `{"query":"synthetic"}`},
	} {
		res := h.Service.mcpCallWithOrigin(t.Context(), "server", "s1", call.name, json.RawMessage(call.args), true, OriginInbox)
		if !res.IsError {
			t.Errorf("visibility allowed %s %s: %+v", call.name, call.args, res)
		}
	}
	if len(ext.calls) != 0 {
		t.Fatalf("visibility vetoes reached the connector: %v", ext.calls)
	}
	res := h.Service.mcpCallWithOrigin(t.Context(), "server", "s1", "lark_messages", json.RawMessage(`{"chat_id":"synthetic-work-dm"}`), true, OriginInbox)
	if res.IsError || len(ext.calls) != 1 {
		t.Fatalf("unlisted work DM did not retain its read path: %+v, calls=%v", res, ext.calls)
	}
	// A valid display cache saying "disabled" is not authorization to bypass a newly enabled boundary.
	h.Service.inbox.cfgMu.Lock()
	h.Service.inbox.cfg = assistantwire.InboxConfig{}
	h.Service.inbox.cfgAt = time.Now()
	h.Service.inbox.cfgMu.Unlock()
	res = h.Service.mcpCallWithOrigin(t.Context(), "server", "s1", "lark_messages", json.RawMessage(`{"chat_id":"synthetic-private"}`), true, OriginInbox)
	if !res.IsError || len(ext.calls) != 1 {
		t.Fatalf("tool veto used the stale display cache instead of fresh visibility: %+v, calls=%v", res, ext.calls)
	}
}

func TestInboxVisibilityTriageVetoBeforeModel(t *testing.T) {
	for _, stored := range []bool{false, true} {
		name := "new admission"
		if stored {
			name = "stored retriage"
		}
		t.Run(name, func(t *testing.T) {
			h := newInboxHub(t)
			model, calls := captureModel(t, `{"tier":"fyi","summary":"should not be used","reason":"should not be used"}`)
			h.in.setModel(model)
			h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = visibilityTestConfig() })
			it := actionItem("lark:synthetic-private:triage", time.Now())
			it.Source = "lark"
			it.Lark.FeedID = "synthetic-private"
			it.Context = "SECRET-PRIVATE-TRIAGE"
			it.TriagedAt = ""
			if stored {
				h.Service.inbox.items[it.ID] = it
				if w := h.Service.triage(t.Context(), it); w != nil {
					t.Fatal("excluded stored item produced a triage write")
				}
			} else {
				batch := newInboxBatch()
				batch.from[it.ID] = "lark"
				batch.read["lark"] = "Synthetic Lark"
				h.Service.admit(t.Context(), batch, []*InboxItem{it})
			}
			if !it.VisibilityExcluded || it.Tier != TierAction {
				t.Fatalf("excluded item was not retained for the owner without AI: %+v", it)
			}
			if got := len(calls()); got != 0 {
				t.Fatalf("excluded content reached triage in %d model calls", got)
			}
		})
	}
}

func TestInboxVisibilityReplyClassifierVetoBeforeModel(t *testing.T) {
	for _, persistent := range []bool{false, true} {
		t.Run(map[bool]string{false: "current config", true: "persistent marker"}[persistent], func(t *testing.T) {
			h := newInboxHub(t)
			model, calls := captureModel(t, `{"category":"ordinary_coordination"}`)
			h.in.setModel(model)
			policy := legacyReplyPolicyTestConfig()
			h.setConfig(func(c *assistantwire.InboxConfig) {
				c.ReplyPolicy = policy
				if !persistent {
					c.Visibility = visibilityTestConfig()
				}
			})
			it := actionItem("lark:synthetic-private:classifier", time.Now())
			it.Source = "lark"
			it.Lark.FeedID = "synthetic-private"
			it.Context = "SECRET-PRIVATE-CLASSIFIER"
			it.VisibilityExcluded = persistent
			h.Service.inbox.items[it.ID] = it
			h.Service.classifyInboxReplyPolicies(t.Context(), policy)
			if !it.VisibilityExcluded || it.ReplyCategory != "" {
				t.Fatalf("excluded item was classified for owner drafting: %+v", it)
			}
			if got := len(calls()); got != 0 {
				t.Fatalf("excluded content reached reply classification in %d model calls", got)
			}
		})
	}
}

func TestInboxVisibilityFolderVetoBeforeModel(t *testing.T) {
	h := newInboxHub(t)
	model, calls := captureModel(t, `{"folders":{}}`)
	h.in.setModel(model)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = visibilityTestConfig() })
	it := actionItem("lark:synthetic-private:folder", time.Now())
	it.Source = "lark"
	it.Lark.FeedID = "synthetic-private"
	it.Preview = "SECRET-PRIVATE-FOLDER"
	it.FolderOf = ""
	h.Service.inbox.items[it.ID] = it
	if err := h.Service.fileBatch(t.Context(), []*InboxItem{it}); err != nil {
		t.Fatal(err)
	}
	if !it.VisibilityExcluded {
		t.Fatal("folder pass did not quarantine the excluded item")
	}
	if got := len(calls()); got != 0 {
		t.Fatalf("excluded preview reached folder classification in %d model calls", got)
	}
}

func TestInboxVisibilityPendingDeliveryUsesFreshConfig(t *testing.T) {
	h, _, it := handledHub(t)
	it.Source = "lark"
	it.Lark.FeedID = "synthetic-private"
	h.Service.originSet(t.Context(), "server", "s1", OriginInbox, it.ID, "")
	h.Service.inbox.mu.Lock()
	h.Service.inbox.tell(it, inboxNote{Name: prompts.NoteNewMessages, Context: "SECRET-PRIVATE-PENDING"}, true, time.Now())
	h.Service.inbox.mu.Unlock()
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = visibilityTestConfig() })
	h.Service.inbox.cfgMu.Lock()
	h.Service.inbox.cfg = assistantwire.InboxConfig{}
	h.Service.inbox.cfgAt = time.Now()
	h.Service.inbox.cfgMu.Unlock()
	h.Service.deliverNotes(t.Context(), it)
	h.f.mu.Lock()
	sent := len(h.f.agentSent)
	h.f.mu.Unlock()
	if sent != 0 {
		t.Fatalf("newly excluded pending content was delivered in %d session sends", sent)
	}
	if !it.VisibilityExcluded || it.Agent.SessionID != "" {
		t.Fatalf("fresh delivery veto did not quarantine and detach the handling session: %+v", it.Agent)
	}
}

type visibilityPreflightExtensions struct {
	*policyExtensions
	tools map[string]bool
}

func (e *visibilityPreflightExtensions) InboxVisibilityPreflight(name string) bool {
	return e.tools[name]
}

func TestInboxVisibilityMixedThreadAndAtMeVetoBeforeConnectorCall(t *testing.T) {
	h, _, it := handledHub(t)
	ext := &policyExtensions{read: map[string]bool{"lark_messages": true, "lark_chats": true}}
	h.Service.SetExtensions(ext)
	h.setConfig(func(c *assistantwire.InboxConfig) {
		c.Agent.ReadProfile = "source_only"
		c.Agent.ConnectorTools = []string{"lark_messages", "lark_chats"}
		c.Visibility = visibilityTestConfig()
	})
	h.Service.originSet(t.Context(), "server", "s1", OriginInbox, it.ID, "")
	for _, call := range []struct {
		name string
		args string
	}{
		{name: "lark_messages", args: `{"chat_id":"synthetic-allowed-group","thread":"synthetic-private-thread"}`},
		{name: "lark_chats", args: `{"filter":"at_me"}`},
		{name: "lark_chats", args: `{"filter":"recent"}`},
	} {
		res := h.Service.mcpCallWithOrigin(t.Context(), "server", "s1", call.name, json.RawMessage(call.args), true, OriginInbox)
		if !res.IsError {
			t.Errorf("visibility allowed %s %s: %+v", call.name, call.args, res)
		}
	}
	if len(ext.calls) != 0 {
		t.Fatalf("mixed-thread or at_me veto reached the connector: %v", ext.calls)
	}

	for _, call := range []struct {
		name string
		args string
	}{
		{name: "lark_messages", args: `{"chat_id":"synthetic-allowed-group"}`},
	} {
		res := h.Service.mcpCallWithOrigin(t.Context(), "server", "s1", call.name, json.RawMessage(call.args), true, OriginInbox)
		if res.IsError {
			t.Errorf("ordinary metadata read %s was refused: %+v", call.name, res)
		}
	}
	if len(ext.calls) != 1 {
		t.Fatalf("allowed read did not reach the connector exactly once: %v", ext.calls)
	}
}

func TestInboxVisibilityDirectToolsRequireProviderPreflight(t *testing.T) {
	for _, capable := range []bool{false, true} {
		t.Run(map[bool]string{false: "older provider fails closed", true: "declared preflight allows provider check"}[capable], func(t *testing.T) {
			h, _, it := handledHub(t)
			base := &policyExtensions{
				read: map[string]bool{"lark_messages": true, "lark_chats": true},
				results: map[string]proto.ToolResult{
					"lark_chats": proto.TextResult(`{"chats":[],"total":0}`, false),
				},
			}
			ext := &visibilityPreflightExtensions{policyExtensions: base, tools: map[string]bool{
				"lark_messages": capable,
				"lark_chats":    capable,
			}}
			h.Service.SetExtensions(ext)
			h.setConfig(func(c *assistantwire.InboxConfig) {
				c.Agent.ReadProfile = "source_only"
				c.Agent.ConnectorTools = []string{"lark_messages", "lark_chats"}
				c.Visibility = &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, DirectChats: true}
			})
			h.Service.originSet(t.Context(), "server", "s1", OriginInbox, it.ID, "")
			for _, call := range []struct {
				name string
				args string
			}{
				{name: "lark_messages", args: `{"chat_id":"synthetic-unlisted-chat"}`},
				{name: "lark_chats", args: `{"filter":"recent"}`},
			} {
				res := h.Service.mcpCallWithOrigin(t.Context(), "server", "s1", call.name, json.RawMessage(call.args), true, OriginInbox)
				if res.IsError == capable {
					t.Errorf("capable=%v: %s returned %+v", capable, call.name, res)
				}
			}
			wantCalls := 0
			if capable {
				wantCalls = 2
			}
			if len(base.calls) != wantCalls {
				t.Fatalf("capable=%v: connector calls = %v, want %d", capable, base.calls, wantCalls)
			}

			res := h.Service.mcpCallWithOrigin(t.Context(), "server", "s1", "lark_chats", json.RawMessage(`{"filter":"at_me"}`), true, OriginInbox)
			if capable {
				wantCalls++
				if res.IsError || len(base.calls) != wantCalls {
					t.Fatalf("capable at_me result was not filtered: %+v, calls=%v", res, base.calls)
				}
			} else if !res.IsError || len(base.calls) != wantCalls {
				t.Fatalf("older provider bypassed the at_me veto: %+v, calls=%v", res, base.calls)
			}
			h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = nil })
			res = h.Service.mcpCallWithOrigin(t.Context(), "server", "s1", "lark_chats", json.RawMessage(`{"filter":"at_me"}`), true, OriginInbox)
			if res.IsError || len(base.calls) != wantCalls+1 {
				t.Fatalf("capable=%v: empty visibility changed the legacy at_me path: %+v, calls=%v", capable, res, base.calls)
			}
		})
	}
}

func TestInboxVisibilityDraftVetoBeforeModel(t *testing.T) {
	for _, persistent := range []bool{false, true} {
		t.Run(map[bool]string{false: "current configuration", true: "persistent marker"}[persistent], func(t *testing.T) {
			h := newInboxHub(t)
			model, calls := captureModel(t, "Synthetic draft")
			h.in.setModel(model)
			h.setConfig(func(c *assistantwire.InboxConfig) {
				if !persistent {
					c.Visibility = visibilityTestConfig()
				}
			})
			it := actionItem("lark:synthetic-private:draft", time.Now())
			it.Source = "lark"
			it.Lark.FeedID = "synthetic-private"
			it.Context = "SECRET-PRIVATE-DRAFT"
			it.VisibilityExcluded = persistent
			h.Service.inbox.items[it.ID] = it
			if _, err := h.Service.draftReply(t.Context(), it.ID, ""); err == nil {
				t.Fatal("an excluded item was drafted")
			}
			if got := len(calls()); got != 0 {
				t.Fatalf("excluded draft context reached the model in %d calls", got)
			}
		})
	}

	t.Run("allowed item keeps drafting", func(t *testing.T) {
		h := newInboxHub(t)
		model, calls := captureModel(t, "Synthetic draft")
		h.in.setModel(model)
		h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = visibilityTestConfig() })
		it := actionItem("lark:synthetic-allowed:draft", time.Now())
		it.Source = "lark"
		it.Lark.FeedID = "synthetic-allowed"
		it.Context = "ORDINARY-DRAFT-CONTEXT"
		h.Service.inbox.items[it.ID] = it
		text, err := h.Service.draftReply(t.Context(), it.ID, "")
		if err != nil || text != "Synthetic draft" {
			t.Fatalf("allowed draft = %q, %v", text, err)
		}
		got := calls()
		if len(got) != 1 || !strings.Contains(got[0].User, "ORDINARY-DRAFT-CONTEXT") {
			t.Fatalf("allowed draft did not use its ordinary context: %+v", got)
		}
	})
}

func TestInboxVisibilityFolderExamplesVetoBeforeModel(t *testing.T) {
	h := newInboxHub(t)
	model, calls := captureModel(t, `{"folders":{}}`)
	h.in.setModel(model)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = visibilityTestConfig() })
	newExample := func(id, chat, title, sender string, persistent bool) *InboxItem {
		it := actionItem(id, time.Now())
		it.Source = "lark"
		it.Lark.FeedID = chat
		it.Title, it.Sender = title, sender
		it.Folder, it.FolderBy = "work", FolderByUser
		it.VisibilityExcluded = persistent
		h.Service.inbox.items[it.ID] = it
		return it
	}
	newExample("lark:synthetic-private:folder-current", "synthetic-private", "SECRET-CURRENT-TITLE", "SECRET-CURRENT-SENDER", false)
	newExample("lark:synthetic-other:folder-persistent", "synthetic-other", "SECRET-PERSISTENT-TITLE", "SECRET-PERSISTENT-SENDER", true)
	newExample("lark:synthetic-allowed:folder-example", "synthetic-allowed", "ORDINARY-EXAMPLE", "Ordinary Sender", false)
	target := actionItem("lark:synthetic-allowed:folder-target", time.Now())
	target.Source = "lark"
	target.Lark.FeedID = "synthetic-allowed"
	target.Title = "ORDINARY-TARGET"
	h.Service.inbox.items[target.ID] = target
	if err := h.Service.fileBatch(t.Context(), []*InboxItem{target}); err != nil {
		t.Fatal(err)
	}
	got := calls()
	if len(got) != 1 {
		t.Fatalf("allowed folder classification made %d model calls, want one", len(got))
	}
	prompt := got[0].System + "\n" + got[0].User
	for _, secret := range []string{"SECRET-CURRENT-TITLE", "SECRET-CURRENT-SENDER", "SECRET-PERSISTENT-TITLE", "SECRET-PERSISTENT-SENDER"} {
		if strings.Contains(prompt, secret) {
			t.Errorf("excluded manual example reached the folder model: %s", secret)
		}
	}
	if !strings.Contains(prompt, "ORDINARY-EXAMPLE") || !strings.Contains(prompt, "ORDINARY-TARGET") {
		t.Fatalf("allowed example or target was removed from folder classification: %s", prompt)
	}
}

func TestInboxVisibilityRejectedHandoffVetoBeforeModel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _, it := handoffHub(t)
		handOff(t, h, it)
		if _, err := mainSuggest(h, "m1", `{"item":"lark:f1:100","kind":"agent","text":"SECRET-HANDOFF-SUGGESTION"}`); err != nil {
			t.Fatal(err)
		}
		synctest.Wait() // its needs-you count reads the item in the background
		it.Source = "lark"
		it.Lark.FeedID = "synthetic-private"
		it.Title = "SECRET-HANDOFF-TITLE"
		cfg := assistantwire.InboxConfig{Visibility: visibilityTestConfig()}
		h.in.mu.Lock()
		h.in.cfg = cfg
		h.in.mu.Unlock()
		// The action itself may use this valid display cache; tellHandoff must still make its own fresh authorization read.
		h.Service.inbox.cfgMu.Lock()
		h.Service.inbox.cfg = cfg
		h.Service.inbox.cfgAt = time.Now()
		h.Service.inbox.cfgMu.Unlock()
		fresh := make(chan struct{})
		var once sync.Once
		h.in.mu.Lock()
		h.in.configHook = func() { once.Do(func() { close(fresh) }) }
		h.in.mu.Unlock()
		if _, err := h.Service.actOnSuggestion(t.Context(), it.ID, suggestionReq{Version: 1, Action: suggestReject}, true); err != nil {
			t.Fatal(err)
		}

		recvWithin(t, fresh, 3*time.Second, "the rejected handoff notice never re-read fresh visibility")
		// Let a broken implementation finish an asynchronous send after the configuration hook before the negative assertion.
		synctest.Wait()
		notes := strings.Join(notesOf(h.f, "m1"), "\n")
		if strings.Contains(notes, "SECRET-HANDOFF-SUGGESTION") || strings.Contains(notes, "SECRET-HANDOFF-TITLE") {
			t.Fatalf("fresh visibility did not stop the rejected handoff notice: %s", notes)
		}
	})
}

func TestInboxVisibilityRechecksEachQueuedAgentStart(t *testing.T) {
	for _, excludeSecond := range []bool{false, true} {
		t.Run(map[bool]string{false: "unchanged policy allows both", true: "changed policy vetoes the later job"}[excludeSecond], func(t *testing.T) {
			h := agentHub(t)
			h.enableTwin()
			now := time.Now()
			first := actionItem("lark:synthetic-group:first", now)
			first.Source = "lark"
			first.Lark.FeedID = "synthetic-group"
			first.Agent = &InboxAgent{State: AgentQueued, Task: "Ordinary first task"}
			second := actionItem("lark:synthetic-private:second", now.Add(-time.Minute))
			second.Source = "lark"
			second.Lark.FeedID = "synthetic-private"
			second.Context = "SECRET-QUEUED-PRIVATE"
			second.Agent = &InboxAgent{State: AgentQueued, Task: "SECRET-QUEUED-PRIVATE"}
			h.Service.inbox.items[first.ID] = first
			h.Service.inbox.items[second.ID] = second
			changed := false
			h.f.mu.Lock()
			h.f.onAssistantSend = func(_ *fakeHub, _ map[string]any) {
				if excludeSecond && !changed {
					changed = true
					h.in.mu.Lock()
					h.in.cfg.Visibility = visibilityTestConfig()
					h.in.mu.Unlock()
				}
			}
			h.f.mu.Unlock()
			h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true, Concurrency: 2})
			h.f.mu.Lock()
			h.f.onAssistantSend = nil
			h.f.mu.Unlock()

			starts := conversationStarts(h.f)
			wantStarts := 2
			if excludeSecond {
				wantStarts = 1
			}
			if len(starts) != wantStarts {
				t.Fatalf("excludeSecond=%v: started %d conversations, want %d", excludeSecond, len(starts), wantStarts)
			}
			for _, start := range starts {
				text, _ := start["text"].(string)
				if excludeSecond && strings.Contains(text, "SECRET-QUEUED-PRIVATE") {
					t.Fatalf("later queued private context reached an Agent start: %s", text)
				}
			}
			if excludeSecond && (!second.VisibilityExcluded || second.Agent.SessionID != "") {
				t.Fatalf("later job was not quarantined without a session: %+v", second.Agent)
			}
			if !excludeSecond && (second.VisibilityExcluded || second.Agent.SessionID == "") {
				t.Fatalf("unchanged policy blocked the ordinary later job: %+v", second.Agent)
			}
		})
	}
}

func visibilityStartItem(h *inboxHub, id, chat string) *InboxItem {
	it := actionItem(id, time.Now())
	it.Source = "lark"
	it.Lark = &InboxLark{FeedID: chat, IsGroup: chat == "synthetic-group"}
	it.Agent = &InboxAgent{State: AgentRunning, ProcessingTurn: "review12-turn"}
	h.Service.inbox.items[it.ID] = it
	return it
}

func TestInboxVisibilityAgentStartFreshVisibility(t *testing.T) {
	for _, mergedMember := range []bool{false, true} {
		t.Run(map[bool]string{false: "item", true: "merged member"}[mergedMember], func(t *testing.T) {
			h := agentHub(t)
			chat := "synthetic-private"
			it := visibilityStartItem(h, "lark:review12-start-direct", chat)
			if mergedMember {
				it = visibilityStartItem(h, "lark:review12-start-survivor", "synthetic-group")
				member := actionItem("lark:review12-start-member", time.Now().Add(-time.Minute))
				member.Source = "lark"
				member.Lark = &InboxLark{FeedID: "synthetic-private"}
				member.MergedInto = it.ID
				it.MergedFrom = []InboxMergeRef{{ID: member.ID, Source: member.Source}}
				h.Service.inbox.items[member.ID] = member
			}
			cfg := InboxAgentConfig{Enabled: true}
			h.in.mu.Lock()
			h.in.configQueue = []assistantwire.InboxConfig{{Agent: cfg, Visibility: visibilityTestConfig()}}
			h.in.mu.Unlock()
			before := len(conversationStarts(h.f))
			_, _, err := h.Service.startInboxAgentAuthorized(context.Background(), cfg, it, "SECRET-FINAL-START", replyPolicyContentVersion(it), "review12-turn")
			if !errors.Is(err, errInboxStartAuthorization) {
				t.Errorf("final Agent-start visibility error = %v, want errInboxStartAuthorization", err)
			}
			starts := conversationStarts(h.f)
			if len(starts) != before {
				t.Fatalf("freshly excluded item reached Start %d time(s)", len(starts)-before)
			}
			for _, start := range starts {
				if text, _ := start["text"].(string); strings.Contains(text, "SECRET-FINAL-START") {
					t.Fatalf("freshly excluded prompt reached Start: %s", text)
				}
			}
		})
	}
}

func TestInboxVisibilityAgentStartFreshReadProfile(t *testing.T) {
	h := agentHub(t)
	it := visibilityStartItem(h, "lark:review12-start-profile", "synthetic-group")
	cfg := InboxAgentConfig{Enabled: true}
	fresh := assistantwire.InboxConfig{Agent: cfg}
	fresh.Agent.ReadProfile = "source_only"
	h.in.mu.Lock()
	h.in.configQueue = []assistantwire.InboxConfig{fresh}
	h.in.mu.Unlock()
	before := len(conversationStarts(h.f))
	_, _, err := h.Service.startInboxAgentAuthorized(context.Background(), cfg, it, "SECRET-KB-CONTEXT", replyPolicyContentVersion(it), "review12-turn")
	if !errors.Is(err, errInboxStartAuthorization) {
		t.Errorf("final Agent-start read-profile error = %v, want errInboxStartAuthorization", err)
	}
	starts := conversationStarts(h.f)
	if len(starts) != before {
		t.Fatalf("prompt built under the old read profile reached Start %d time(s)", len(starts)-before)
	}
}

func TestInboxVisibilityAgentStartUnchangedControl(t *testing.T) {
	h := agentHub(t)
	it := visibilityStartItem(h, "lark:review12-start-control", "synthetic-group")
	cfg := InboxAgentConfig{Enabled: true}
	h.in.mu.Lock()
	h.in.configQueue = []assistantwire.InboxConfig{{Agent: cfg}}
	h.in.mu.Unlock()
	before := len(conversationStarts(h.f))
	_, _, err := h.Service.startInboxAgentAuthorized(context.Background(), cfg, it, "SYNTHETIC-START-CONTROL", replyPolicyContentVersion(it), "review12-turn")
	if err != nil {
		t.Fatalf("unchanged final authorization refused Start: %v", err)
	}
	starts := conversationStarts(h.f)
	if len(starts) != before+1 {
		t.Fatalf("unchanged final authorization made %d Starts, want one", len(starts)-before)
	}
	text, _ := starts[len(starts)-1]["text"].(string)
	if !strings.Contains(text, "SYNTHETIC-START-CONTROL") {
		t.Fatalf("positive control did not observe the exact prompt: %q", text)
	}
}

func TestInboxVisibilityMergeUndoRetainsContributorVisibility(t *testing.T) {
	h := muteHub(t)
	now := time.Now()
	survivor := actionItem("lark:review12-undo-survivor", now)
	survivor.Source = "lark"
	survivor.Lark = &InboxLark{FeedID: "synthetic-group", IsGroup: true}
	survivor.Context = "SYNTHETIC-GROUP-CONTEXT"
	member := actionItem("lark:review12-undo-member", now.Add(-time.Minute))
	member.Source = "lark"
	member.Lark = &InboxLark{FeedID: "synthetic-private"}
	member.Context = "SECRET-UNDO-PRIVATE-CONTEXT"
	h.Service.inbox.items[survivor.ID] = survivor
	h.Service.inbox.items[member.ID] = member

	h.Service.inbox.mu.Lock()
	merged, _ := h.Service.inbox.merge([]*InboxItem{member, survivor}, now)
	h.Service.inbox.unmerge(merged, now.Add(time.Second))
	excluded := inboxVisibilityWithMembersExcludedLocked(&h.Service.inbox, merged, visibilityTestConfig())
	h.Service.inbox.mu.Unlock()
	if !strings.Contains(merged.Context, member.Context) {
		t.Fatal("fixture did not retain the member's text after Undo")
	}
	if !excluded {
		t.Error("Undo lost the retained private member text's visibility provenance")
	}

	h.Service.inbox.mu.Lock()
	ordinaryAllowed := !inboxVisibilityWithMembersExcludedLocked(&h.Service.inbox, merged,
		&assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, Chats: []string{"another-synthetic-chat"}})
	h.Service.inbox.mu.Unlock()
	if !ordinaryAllowed {
		t.Error("an unrelated exclusion blocked the ordinary group survivor after Undo")
	}
}

func visibilityDraftAuthorization(it *InboxItem, text string, policy *assistantwire.InboxReplyPolicyConfig, applied bool) onDemandDraftAuthorization {
	it.Agent = &InboxAgent{State: AgentDrafted, Draft: text}
	if applied {
		it.ReplyCategory = "ordinary_coordination"
		it.ReplyMode = ReplyRouteOwnerDraft
		it.ReplyClassifiedOf = replyPolicyContentVersion(it)
		it.ReplyPolicyRev = policy.Revision
	}
	return onDemandDraftAuthorization{before: itemState(it), policy: policy, applied: applied}
}

func TestInboxVisibilityDraftPublicationLegacyFreshVisibility(t *testing.T) {
	for _, mergedMember := range []bool{false, true} {
		t.Run(map[bool]string{false: "item", true: "merged member"}[mergedMember], func(t *testing.T) {
			h, _, it := handledHub(t)
			it.Source = "lark"
			it.Lark = &InboxLark{FeedID: "synthetic-group", IsGroup: true}
			if mergedMember {
				member := actionItem("lark:review12-draft-member", time.Now().Add(-time.Minute))
				member.Source = "lark"
				member.Lark = &InboxLark{FeedID: "synthetic-private"}
				member.MergedInto = it.ID
				it.MergedFrom = []InboxMergeRef{{ID: member.ID, Source: member.Source}}
				h.Service.inbox.items[member.ID] = member
			} else {
				it.Lark.FeedID = "synthetic-private"
				it.Lark.IsGroup = false
			}
			const text = "SYNTHETIC-LEGACY-DRAFT"
			authorization := visibilityDraftAuthorization(it, text, nil, false)
			h.in.mu.Lock()
			h.in.configQueue = []assistantwire.InboxConfig{{Visibility: visibilityTestConfig()}}
			h.in.mu.Unlock()
			got, err := h.Service.finishOnDemandDraft(context.Background(), it.ID, text, authorization, nil)
			if !errors.Is(err, errCannotReply) {
				t.Errorf("legacy draft publication visibility error = %v, want errCannotReply (text %q)", err, got)
			}
			if currentSuggestion(it) != nil {
				t.Error("newly excluded legacy draft published a suggestion")
			}
		})
	}
}

func TestInboxVisibilityDraftPublicationPolicyFreshVisibility(t *testing.T) {
	for _, excluded := range []bool{false, true} {
		t.Run(map[bool]string{false: "unchanged visibility control", true: "newly excluded"}[excluded], func(t *testing.T) {
			h, _, it := handledHub(t)
			it.Source = "lark"
			it.Lark = &InboxLark{FeedID: "synthetic-group", IsGroup: true}
			visibility := &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, Chats: []string{"another-synthetic-chat"}}
			if excluded {
				it.Lark.FeedID = "synthetic-private"
				it.Lark.IsGroup = false
				visibility = visibilityTestConfig()
			}
			policy := legacyReplyPolicyTestConfig()
			const text = "SYNTHETIC-POLICY-DRAFT"
			authorization := visibilityDraftAuthorization(it, text, policy, true)
			authorization.card.ID, authorization.card.Version = "tc_00000000000000f7", 1 // the draft's card rides its suggestion (#28985)
			h.in.mu.Lock()
			h.in.configQueue = []assistantwire.InboxConfig{{ReplyPolicy: policy, Visibility: visibility}}
			h.in.mu.Unlock()
			got, err := h.Service.finishOnDemandDraft(context.Background(), it.ID, text, authorization, nil)
			if excluded {
				if !errors.Is(err, errCannotReply) {
					t.Errorf("policy draft publication visibility error = %v, want errCannotReply (text %q)", err, got)
				}
				if currentSuggestion(it) != nil {
					t.Error("policy draft with an unchanged item snapshot published after its chat was excluded")
				}
			} else if err != nil || got != text || currentSuggestion(it) == nil || currentSuggestion(it).ToneCard != authorization.card {
				t.Fatalf("unchanged policy draft positive control: text %q, err %v, suggestion %+v", got, err, currentSuggestion(it))
			}
		})
	}
}

func TestInboxVisibilityTodoAndConclusionConfirmationFreshConfig(t *testing.T) {
	for _, kind := range []string{SuggestTodo, SuggestConclusion} {
		for _, change := range []string{"unchanged", "new exclusion", "configuration failure"} {
			t.Run(kind+"/"+change, func(t *testing.T) {
				h, _, it := handledHub(t)
				it.Source = "lark"
				it.Lark.FeedID = "synthetic-private"
				g := &InboxSuggestion{Version: 1, Kind: kind, Text: "SYNTHETIC-NON-REPLY-ACTION", Due: "2026-11-16", At: time.Now()}
				it.Suggestion = g
				denied := change != "unchanged"
				switch change {
				case "new exclusion":
					h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = visibilityTestConfig() })
					h.Service.inbox.cfgMu.Lock()
					h.Service.inbox.cfg = assistantwire.InboxConfig{}
					h.Service.inbox.cfgAt = time.Now()
					h.Service.inbox.cfgMu.Unlock()
				case "configuration failure":
					// A known, non-excluding visibility boundary still needs its fresh read. Keep that full configuration in
					// the display cache so denial here proves the outage is fatal, not that the cached rule already excluded it.
					h.setConfig(func(c *assistantwire.InboxConfig) {
						c.Visibility = &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, Chats: []string{"another-private"}}
					})
					cached := h.Service.inboxConfig(context.Background())
					h.Service.inbox.cfgMu.Lock()
					h.Service.inbox.cfg = cached
					h.Service.inbox.cfgAt = time.Now()
					h.Service.inbox.cfgMu.Unlock()
					h.in.mu.Lock()
					h.in.configErr = errors.New("synthetic visibility configuration outage")
					h.in.mu.Unlock()
				}
				_, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true)
				if denied {
					if !errors.Is(err, errCannotReply) {
						t.Errorf("%s confirmation after %s: error = %v, want errCannotReply", kind, change, err)
					}
					if currentSuggestion(it) != g {
						t.Errorf("%s confirmation after %s consumed its suggestion", kind, change)
					}
					if it.DoneAt != nil {
						t.Errorf("%s confirmation after %s filed the item", kind, change)
					}
				} else if err != nil || currentSuggestion(it) != nil {
					t.Fatalf("%s unchanged confirmation positive control: err %v, suggestion %+v", kind, err, currentSuggestion(it))
				}
			})
		}
	}
}

func TestInboxVisibilityAmbiguousChatIdentifiersFailClosed(t *testing.T) {
	chat := func(id string) connector.Tag { return connector.Tag{Key: connector.TagChat, Value: id} }
	newItem := func(tags ...connector.Tag) *InboxItem {
		return &InboxItem{Source: "example", Kind: "group", Connector: &InboxConnector{Tags: tags}}
	}
	cfg := &assistantwire.InboxVisibilityConfig{Sources: []string{"example"}, Chats: []string{"synthetic-private"}}
	for _, tc := range []struct {
		name string
		item *InboxItem
		cfg  *assistantwire.InboxVisibilityConfig
		want bool
	}{
		{name: "allowed then excluded", item: newItem(chat("synthetic-allowed"), chat("synthetic-private")), cfg: cfg, want: true},
		{name: "allowed then empty", item: newItem(chat("synthetic-allowed"), chat(" \t ")), cfg: cfg, want: true},
		{name: "empty then allowed", item: newItem(chat(" \t "), chat("synthetic-allowed")), cfg: cfg, want: true},
		{name: "excluded then allowed", item: newItem(chat("synthetic-private"), chat("synthetic-allowed")), cfg: cfg, want: true},
		{name: "conflicting unlisted ids", item: newItem(chat("synthetic-one"), chat("synthetic-two")), cfg: cfg, want: true},
		{name: "whitespace only id", item: newItem(chat(" \t ")), cfg: cfg, want: true},
		{name: "whitespace around excluded id", item: newItem(chat(" synthetic-private ")), cfg: cfg, want: true},
		{name: "duplicate normalized allowed id", item: newItem(chat("synthetic-allowed"), chat(" synthetic-allowed ")), cfg: cfg, want: false},
		{name: "conflict with controls off", item: newItem(chat("synthetic-one"), chat("synthetic-two")), cfg: &assistantwire.InboxVisibilityConfig{Sources: []string{"example"}}, want: false},
		{name: "whitespace Lark id", item: &InboxItem{Source: "lark", Lark: &InboxLark{FeedID: " \t "}}, cfg: &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, Chats: []string{"synthetic-private"}}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := inboxVisibilityMatch(tc.item, tc.cfg); got != tc.want {
				t.Errorf("inboxVisibilityMatch() = %v, want %v", got, tc.want)
			}
		})
	}
}
