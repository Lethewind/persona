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

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInboxHandlingVisibilitySnapshot(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.Main = "main" })
	for id, origin := range map[string]string{
		"main": conversationhistory.OriginInbox, "inbox": conversationhistory.OriginInbox, "user": conversationhistory.OriginUser, "channel": conversationhistory.OriginChannel,
		"task": conversationhistory.OriginTask, "spawned": conversationhistory.OriginSpawned, "extension": conversationhistory.OriginExtension, "lark-agent": conversationhistory.OriginLarkAgent,
	} {
		s.originSet(ctx, "server", id, origin, "ref", "")
	}
	for _, v := range s.snapshotWithCards(ctx).Sessions {
		if want := v.SessionID == "inbox"; v.Archived != want {
			t.Errorf("%s: archived=%v, want %v", v.SessionID, v.Archived, want)
		}
	}
	s.originsBook.Store(nil)
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "inbox"})
	for _, v := range s.snapshotWithCards(ctx).Sessions {
		if v.SessionID == "inbox" && (!v.Archived || v.OriginRef != "ref") {
			t.Fatalf("continuing a recovered handling chat exposed it: %+v", v)
		}
	}
}

func TestInboxHandlingVisibilityListsAndLookup(t *testing.T) {
	ctx := context.Background()
	s, _, d := boxInventory()
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "box", "main" })
	d.setSessions("box", []proto.Session{{SessionID: "main", Cwd: "/home/u/.persona/assistant", Status: proto.StatusDone}, {SessionID: "inbox", Cwd: "/home/u/.persona/assistant", Status: proto.StatusDone}, {SessionID: "user", Cwd: "/home/u/.persona/assistant", Status: proto.StatusDone}})
	s.originSet(ctx, "box", "inbox", conversationhistory.OriginInbox, "example:item", "")
	convs, _ := s.conversations(ctx, false, "")
	for _, list := range [][]proto.Session{s.view(ctx, false).Conversations, convs} {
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
	if c, err := s.assistantConversation(ctx, "inbox"); err != nil || !c.Archived || c.OriginRef != "example:item" {
		t.Fatalf("the Inbox link cannot resolve its processing chat: %+v, %v", c, err)
	}
}

func TestInboxHandlingVisibilityKeepsInstructions(t *testing.T) {
	ctx := context.Background()
	h, _, it := handledHub(t)
	h.Service.originSet(ctx, "server", "s1", conversationhistory.OriginInbox, it.ID, "")
	if _, err := suggestTool(t, h, `{"kind":"conclusion","text":"Check the schedule","outcome":"fyi"}`); err != nil {
		t.Fatal(err)
	}
	if code, _ := suggestionCall(t, h, it.ID, `{"version":1,"action":"instruct","text":"Check the deadline first"}`); code != 200 {
		t.Fatalf("instruction returned %d", code)
	}
	toldConv(t, h, "Check the deadline first")
	h.Service.inbox.Hold()
	listed := it.Listed()
	h.Service.inbox.Release()
	if listed.Agent.SessionID != "s1" || listed.Handling.State != record.HandlingLooking {
		t.Fatalf("the instruction did not continue the same chat: %+v", listed)
	}
	linked := false
	for _, e := range listed.Chain {
		linked = linked || (e.Link != nil && e.Link.SessionID == "s1")
	}
	if !linked {
		t.Fatal("the Inbox chain lost the processing-chat link")
	}
	h.Service.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "s1"})
	for _, v := range h.Service.snapshotWithCards(ctx).Sessions {
		if v.SessionID == "s1" && !v.Archived {
			t.Fatal("an instruction brought the processing chat into the default list")
		}
	}
	code, detail := inboxCall(t, h.routes(), "GET", "/api/v1/inbox/"+it.ID, "")
	if agent, _ := detail["agent"].(map[string]any); code != 200 || agent["session_id"] != "s1" {
		t.Fatalf("item detail: %d %v", code, detail)
	}
}
func setInboxConfigQueue(h *inboxHub, cfgs ...assistantwire.InboxConfig) {
	h.in.mu.Lock()
	h.in.configQueue = cfgs
	h.in.mu.Unlock()
}
func putLarkVisibilityItem(h *inboxHub, id, feed string, at time.Time) *record.InboxItem {
	it := actionItem(id, at)
	it.Source, it.Lark = "lark", &InboxLark{FeedID: feed}
	h.Service.inbox.look().Items()[it.ID] = it
	return it
}
func TestInboxVisibilityQuarantineReleasesQueuedAndHandling(t *testing.T) {
	for _, running := range []bool{false, true} {
		t.Run(map[bool]string{false: "queued", true: "handling"}[running], func(t *testing.T) {
			h, now := agentHub(t), time.Now()
			h.enableTwin()
			it := putLarkVisibilityItem(h, "lark:synthetic-private:1", "synthetic-private", now)
			if got := h.Service.inbox.escalate(now.Add(-time.Hour), now); len(got) != 1 {
				t.Fatal("test item did not enter AI handling")
			}
			if running {
				it.Agent.State, it.Agent.SessionID = record.AgentRunning, "synthetic-session"
				it.SetHandling(record.HandlingLooking, "", now)
			}
			h.Service.quarantineInboxVisibility(context.Background(), visibilityTestConfig())
			if !it.VisibilityExcluded {
				t.Fatal("quarantine marker was not persisted on the item")
			}
			checkPolicyReleased(t, it, h.Service.inbox.UserLang())
			if running && (it.Agent.MachineID != "" || it.Agent.SessionID != "" || it.Handling.MachineID != "" || it.Handling.SessionID != "") {
				t.Fatalf("quarantine left live handling session: agent=%+v handling=%+v", it.Agent, it.Handling)
			}
			before := len(conversationStarts(h.f))
			h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
			if got := len(conversationStarts(h.f)); got != before {
				t.Fatalf("quarantined item started %d conversations", got-before)
			}
		})
	}
	t.Run("queue pass", func(t *testing.T) {
		h := agentHub(t)
		h.enableTwin()
		setPrivateStale(h)
		it := putLarkVisibilityItem(h, "lark:synthetic-private:direct-queue", "synthetic-private", time.Now())
		it.Agent = &record.InboxAgent{State: record.AgentQueued}
		before := len(conversationStarts(h.f))
		h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
		if !it.VisibilityExcluded || len(conversationStarts(h.f)) != before {
			t.Fatalf("queue pass: excluded=%v starts=%d", it.VisibilityExcluded, len(conversationStarts(h.f))-before)
		}
		checkPolicyReleased(t, it, h.Service.inbox.UserLang())
	})
}

func setPrivateVisibility(h *inboxHub) {
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = visibilityTestConfig() })
}
func setPrivateStale(h *inboxHub) {
	setPrivateVisibility(h)
	h.cacheConfig(assistantwire.InboxConfig{})
}

func handledPrivateLarkHub(t *testing.T, reply string) (*inboxHub, *extensionLark, *record.InboxItem) {
	t.Helper()
	h, lark, it := handledHub(t)
	h.Service.inbox.Hold()
	it.Source, it.Lark.FeedID = "lark", "synthetic-private"
	h.Service.inbox.Release()
	if reply != "" {
		if _, err := suggestTool(t, h, `{"kind":"reply","text":"`+reply+`"}`); err != nil {
			t.Fatal(err)
		}
	}
	return h, lark, it
}

func assertConfirmBlockedNoSend(t *testing.T, h *inboxHub, lark *extensionLark, it *record.InboxItem, msg string) {
	t.Helper()
	if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true); err == nil || len(lark.got) != 0 {
		t.Fatalf("%s: err=%v got=%+v", msg, err, lark.got)
	}
}

func TestInboxVisibilityQuarantineAndFreshConfigBlocksSuggestions(t *testing.T) {
	t.Run("quarantine", func(t *testing.T) {
		h, lark, it := handledPrivateLarkHub(t, "Synthetic reply before quarantine")
		setPrivateVisibility(h)
		h.Service.quarantineInboxVisibility(context.Background(), visibilityTestConfig())
		if record.CurrentSuggestion(it) == nil {
			t.Fatal("quarantine deleted the suggestion instead of retaining its audit")
		}
		assertConfirmBlockedNoSend(t, h, lark, it, "quarantined suggestion was confirmed")
		if _, err := suggestTool(t, h, `{"kind":"reply","text":"Synthetic replacement"}`); err == nil {
			t.Fatal("quarantined item accepted a new suggestion")
		}
	})
	t.Run("fresh suggest and confirm", func(t *testing.T) {
		h, lark, it := handledPrivateLarkHub(t, "Synthetic reply before visibility changes")
		setPrivateStale(h)
		g := record.CurrentSuggestion(it)
		assertConfirmBlockedNoSend(t, h, lark, it, "stale disabled cache confirmed a newly excluded reply")
		if record.CurrentSuggestion(it) != g {
			t.Fatal("fresh visibility denial consumed the suggestion")
		}
		if _, err := suggestTool(t, h, `{"kind":"reply","text":"Synthetic replacement through stale cache"}`); err == nil || len(lark.got) != 0 {
			t.Fatalf("stale disabled cache published reply or called sender: err=%v got=%+v", err, lark.got)
		}
	})
	t.Run("recheck after reservation save", func(t *testing.T) {
		h, lark, it := handledPrivateLarkHub(t, "Synthetic reply before visibility changes")
		h.Service.setStore(func() Store { return recoveryBeforeWrite(h.st, func() { setPrivateVisibility(h) }) })
		assertConfirmBlockedNoSend(t, h, lark, it, "reply was confirmed after its chat became excluded during persistence")
	})
	t.Run("final send fresh config", func(t *testing.T) {
		h, lark, it := handledPrivateLarkHub(t, "Synthetic reply before the final visibility gate")
		h.cacheConfig(assistantwire.InboxConfig{})
		setInboxConfigQueue(h, assistantwire.InboxConfig{}, assistantwire.InboxConfig{}, assistantwire.InboxConfig{}, assistantwire.InboxConfig{}, assistantwire.InboxConfig{Visibility: visibilityTestConfig()})
		assertConfirmBlockedNoSend(t, h, lark, it, "reply bypassed the final fresh visibility gate")
	})
	t.Run("quarantine keeps sent audit", func(t *testing.T) {
		h, lark, it := handledPrivateLarkHub(t, "Synthetic already-sent reply")
		if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true); err != nil {
			t.Fatal(err)
		}
		a := record.SuggestionAttempt(it, 1)
		if len(lark.got) != 1 || a == nil || a.Status != suggestionSent {
			t.Fatalf("test setup: sent=%d attempt=%+v", len(lark.got), a)
		}
		text, proposal := a.Text, a.Proposal
		h.Service.quarantineInboxVisibility(context.Background(), visibilityTestConfig())
		h.Service.quarantineInboxVisibility(context.Background(), visibilityTestConfig())
		if !it.VisibilityExcluded || len(it.SuggestionAttempts) != 1 || a.Status != suggestionSent || a.Text != text || a.Proposal != proposal || len(lark.got) != 1 {
			t.Fatalf("sent audit or resend changed during quarantine: attempts=%+v sent=%+v", it.SuggestionAttempts, lark.got)
		}
	})
	t.Run("handed suggestion fresh config", func(t *testing.T) {
		h, _, it := handoffHub(t)
		handOff(t, h, it)
		h.Service.inbox.Hold()
		it.Source, it.Lark.FeedID = "lark", "synthetic-private"
		h.Service.inbox.Release()
		setPrivateStale(h)
		if _, err := mainSuggest(h, "m1", `{"item":"lark:f1:100","kind":"agent","text":"Inspect the synthetic private request"}`); err == nil || record.CurrentSuggestion(it) != nil {
			t.Fatalf("handed-off suggestion bypassed fresh visibility: err=%v sug=%+v", err, record.CurrentSuggestion(it))
		}
	})
}

func TestInboxVisibilityFreshNonReplySuggestion(t *testing.T) {
	t.Run("before association", func(t *testing.T) {
		h, _, it := handledPrivateLarkHub(t, "")
		setPrivateStale(h)
		if _, err := suggestTool(t, h, `{"kind":"conclusion","text":"Synthetic private conclusion","outcome":"fyi"}`); err == nil || record.CurrentSuggestion(it) != nil {
			t.Fatalf("stale disabled cache published conclusion: err=%v sug=%+v", err, record.CurrentSuggestion(it))
		}
	})
	t.Run("after association wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h, oldWait := agentHub(t), inboxDraftWait
			inboxDraftWait = time.Second
			t.Cleanup(func() { inboxDraftWait = oldWait })
			setInboxConfigQueue(h, assistantwire.InboxConfig{}, assistantwire.InboxConfig{Visibility: visibilityTestConfig()})
			it := putLarkVisibilityItem(h, "lark:visibility-association-wait", "synthetic-private", time.Now())
			it.Agent = &record.InboxAgent{State: record.AgentRunning, Task: "synthetic-task"}
			h.Service.inbox.waitHook = func() {
				h.Service.inbox.Hold()
				it.Agent.SessionID = "session-visibility-association"
				h.Service.inbox.Release()
			}
			if _, _, err := h.Service.suggest(context.Background(), "session-visibility-association", assist.SuggestIn{Kind: SuggestConclusion, Text: "Delayed private conclusion", Outcome: "fyi"}); err == nil || record.CurrentSuggestion(it) != nil {
				t.Fatalf("conclusion used pre-wait visibility: err=%v sug=%+v", err, record.CurrentSuggestion(it))
			}
		})
	})
}

func TestInboxVisibilityAgentUsesFreshConfig(t *testing.T) {
	for _, handed := range []bool{true, false} {
		t.Run(map[bool]string{true: "handed off", false: "normal"}[handed], func(t *testing.T) {
			h := agentHub(t)
			h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled, c.Visibility = true, visibilityTestConfig() })
			h.cacheConfig(assistantwire.InboxConfig{})
			it := disabledTwinItem(h, "visibility-agent", record.HandlingDone, record.AgentSkipped, "parent-session")
			it.Source, it.Lark = "lark", &InboxLark{FeedID: "synthetic-private", IsGroup: true}
			g := &record.InboxSuggestion{Version: 1, Kind: SuggestAgent, Text: "Inspect the synthetic private request", At: time.Now(), MachineID: "server"}
			var err error
			if handed {
				_, err = h.Service.confirmHandedAgent(context.Background(), h.Service.inbox.inboxRef(it), g, g.Text, false, nil, nil, SessionRef{MachineID: "server", SessionID: "handoff-session"}, "Synthetic")
			} else {
				_, err = startConfirmedInboxAgent(context.Background(), h.Service, h.Service.inbox.inboxRef(it), g, g.Text, false, false, nil, nil)
			}
			h.f.mu.Lock()
			starts := len(h.f.starts)
			h.f.mu.Unlock()
			if err == nil || starts != 0 {
				t.Fatalf("fresh visibility agent: err=%v starts=%d", err, starts)
			}
		})
	}
}

func setupVisibilityConnectorTools(t *testing.T, h *inboxHub, it *record.InboxItem, ext ExtensionTools, vis *assistantwire.InboxVisibilityConfig, tools ...string) {
	t.Helper()
	h.Service.SetExtensions(ext)
	h.setConfig(func(c *assistantwire.InboxConfig) {
		c.Agent.ReadProfile, c.Agent.ConnectorTools, c.Visibility = "source_only", tools, vis
	})
	h.Service.originSet(t.Context(), "server", "s1", conversationhistory.OriginInbox, it.ID, "")
}

func callVisibilityTool(t *testing.T, h *inboxHub, name, args string) proto.ToolResult {
	return h.Service.mcpCallWithOrigin(t.Context(), "server", "s1", name, json.RawMessage(args), true, conversationhistory.OriginInbox)
}

func TestInboxVisibilityToolVetoBeforeConnectorCall(t *testing.T) {
	h, _, it := handledHub(t)
	ext := &policyExtensions{read: map[string]bool{"lark_messages": true, "lark_search": true}}
	setupVisibilityConnectorTools(t, h, it, ext, visibilityTestConfig(), "lark_messages", "lark_search")
	for _, call := range [][2]string{
		{"lark_messages", `{"chat_id":"synthetic-private"}`},
		{"lark_messages", `{"thread":"synthetic-unverifiable-thread"}`},
		{"lark_search", `{"query":"synthetic"}`},
	} {
		if res := callVisibilityTool(t, h, call[0], call[1]); !res.IsError {
			t.Errorf("visibility allowed %s %s: %+v", call[0], call[1], res)
		}
	}
	if len(ext.calls) != 0 {
		t.Fatalf("visibility vetoes reached the connector: %v", ext.calls)
	}
	if res := callVisibilityTool(t, h, "lark_messages", `{"chat_id":"synthetic-work-dm"}`); res.IsError || len(ext.calls) != 1 {
		t.Fatalf("unlisted work DM did not retain its read path: %+v, calls=%v", res, ext.calls)
	}
	h.cacheConfig(assistantwire.InboxConfig{})
	if res := callVisibilityTool(t, h, "lark_messages", `{"chat_id":"synthetic-private"}`); !res.IsError || len(ext.calls) != 1 {
		t.Fatalf("tool veto used stale display cache: %+v, calls=%v", res, ext.calls)
	}
}

func inboxHubWithModel(t *testing.T, reply string) (*inboxHub, func() []capturedCall) {
	t.Helper()
	h := newInboxHub(t)
	model, calls := captureModel(t, reply)
	h.in.setModel(model)
	return h, calls
}

func TestInboxVisibilityTriageAndReplyVetoBeforeModel(t *testing.T) {
	for _, stored := range []bool{false, true} {
		t.Run("triage/"+map[bool]string{false: "new", true: "stored"}[stored], func(t *testing.T) {
			h, calls := inboxHubWithModel(t, `{"tier":"fyi","summary":"should not be used","reason":"should not be used"}`)
			setPrivateVisibility(h)
			it := putLarkVisibilityItem(h, "lark:synthetic-private:triage", "synthetic-private", time.Now())
			it.Context, it.TriagedAt = "SECRET-PRIVATE-TRIAGE", ""
			if stored {
				if w := h.Service.triage(t.Context(), h.Service.inbox.inboxRef(it)); w != nil {
					t.Fatal("excluded stored item produced a triage write")
				}
			} else {
				delete(h.Service.inbox.look().Items(), it.ID)
				batch := h.Service.inbox.BeginRound(false)
				batch.Stage(it, "lark")
				h.Service.inbox.ReadSource("lark", "Synthetic Lark")
				h.Service.inbox.EndRound()
				h.Service.admit(t.Context(), batch, h.Service.inbox.inboxRefs([]*record.InboxItem{it}))
			}
			if !it.VisibilityExcluded || it.Tier != record.TierAction || len(calls()) != 0 {
				t.Fatalf("excluded triage: excluded=%v tier=%q calls=%d", it.VisibilityExcluded, it.Tier, len(calls()))
			}
		})
	}
	for _, persistent := range []bool{false, true} {
		t.Run("classifier/"+map[bool]string{false: "config", true: "marker"}[persistent], func(t *testing.T) {
			h, calls := inboxHubWithModel(t, `{"category":"ordinary_coordination"}`)
			policy := legacyReplyPolicyTestConfig()
			h.setConfig(func(c *assistantwire.InboxConfig) {
				c.ReplyPolicy = policy
				if !persistent {
					c.Visibility = visibilityTestConfig()
				}
			})
			it := putLarkVisibilityItem(h, "lark:synthetic-private:classifier", "synthetic-private", time.Now())
			it.Context, it.VisibilityExcluded = "SECRET-PRIVATE-CLASSIFIER", persistent
			h.Service.classifyInboxReplyPolicies(t.Context(), policy)
			if !it.VisibilityExcluded || it.ReplyCategory != "" || len(calls()) != 0 {
				t.Fatalf("excluded classifier: excluded=%v cat=%q calls=%d", it.VisibilityExcluded, it.ReplyCategory, len(calls()))
			}
		})
	}
	t.Run("folder", func(t *testing.T) {
		h, calls := inboxHubWithModel(t, `{"folders":{}}`)
		setPrivateVisibility(h)
		it := putLarkVisibilityItem(h, "lark:synthetic-private:folder", "synthetic-private", time.Now())
		it.Preview, it.FolderOf = "SECRET-PRIVATE-FOLDER", ""
		if err := h.Service.fileBatch(t.Context(), []string{it.ID}); err != nil || !it.VisibilityExcluded || len(calls()) != 0 {
			t.Fatalf("folder pass: err=%v excluded=%v calls=%d", err, it.VisibilityExcluded, len(calls()))
		}
	})
	t.Run("pending delivery", func(t *testing.T) {
		h, _, it := handledPrivateLarkHub(t, "")
		h.Service.originSet(t.Context(), "server", "s1", conversationhistory.OriginInbox, it.ID, "")
		h.Service.inbox.Hold()
		it.Tell(record.InboxNote{Name: prompts.NoteNewMessages, Context: "SECRET-PRIVATE-PENDING"}, true, time.Now())
		h.Service.inbox.Release()
		setPrivateStale(h)
		h.Service.deliverNotes(t.Context(), h.Service.inbox.inboxRef(it))
		h.f.mu.Lock()
		sent := len(h.f.agentSent)
		h.f.mu.Unlock()
		if sent != 0 || !it.VisibilityExcluded || it.Agent.SessionID != "" {
			t.Fatalf("fresh delivery veto: sent=%d excluded=%v agent=%+v", sent, it.VisibilityExcluded, it.Agent)
		}
	})
}

func TestInboxVisibilityDraftVetoBeforeModel(t *testing.T) {
	for _, persistent := range []bool{false, true} {
		t.Run(map[bool]string{false: "current configuration", true: "persistent marker"}[persistent], func(t *testing.T) {
			h, calls := inboxHubWithModel(t, "Synthetic draft")
			if !persistent {
				setPrivateVisibility(h)
			}
			it := putLarkVisibilityItem(h, "lark:synthetic-private:draft", "synthetic-private", time.Now())
			it.Context, it.VisibilityExcluded = "SECRET-PRIVATE-DRAFT", persistent
			if _, err := h.Service.draftReply(t.Context(), it.ID, ""); err == nil || len(calls()) != 0 {
				t.Fatalf("excluded draft: err=%v calls=%d", err, len(calls()))
			}
		})
	}
	t.Run("allowed item keeps drafting", func(t *testing.T) {
		h, calls := inboxHubWithModel(t, "Synthetic draft")
		setPrivateVisibility(h)
		it := putLarkVisibilityItem(h, "lark:synthetic-allowed:draft", "synthetic-allowed", time.Now())
		it.Context = "ORDINARY-DRAFT-CONTEXT"
		text, err := h.Service.draftReply(t.Context(), it.ID, "")
		if got := calls(); err != nil || text != "Synthetic draft" || len(got) != 1 || !strings.Contains(got[0].User, "ORDINARY-DRAFT-CONTEXT") {
			t.Fatalf("allowed draft: text=%q err=%v calls=%+v", text, err, got)
		}
	})
}

func TestInboxVisibilityFolderExamplesVetoBeforeModel(t *testing.T) {
	h, calls := inboxHubWithModel(t, `{"folders":{}}`)
	setPrivateVisibility(h)
	addEx := func(id, chat, title, sender string, persistent bool) {
		it := putLarkVisibilityItem(h, id, chat, time.Now())
		it.Title, it.Sender, it.Folder, it.FolderBy, it.VisibilityExcluded = title, sender, "work", FolderByUser, persistent
	}
	addEx("lark:synthetic-private:folder-current", "synthetic-private", "SECRET-CURRENT-TITLE", "SECRET-CURRENT-SENDER", false)
	addEx("lark:synthetic-other:folder-persistent", "synthetic-other", "SECRET-PERSISTENT-TITLE", "SECRET-PERSISTENT-SENDER", true)
	addEx("lark:synthetic-allowed:folder-example", "synthetic-allowed", "ORDINARY-EXAMPLE", "Ordinary Sender", false)
	target := putLarkVisibilityItem(h, "lark:synthetic-allowed:folder-target", "synthetic-allowed", time.Now())
	target.Title = "ORDINARY-TARGET"
	if err := h.Service.fileBatch(t.Context(), []string{target.ID}); err != nil || len(calls()) != 1 {
		t.Fatalf("folder classification: err=%v calls=%d", err, len(calls()))
	}
	prompt := calls()[0].System + "\n" + calls()[0].User
	for _, secret := range []string{"SECRET-CURRENT-TITLE", "SECRET-CURRENT-SENDER", "SECRET-PERSISTENT-TITLE", "SECRET-PERSISTENT-SENDER"} {
		if strings.Contains(prompt, secret) {
			t.Errorf("excluded manual example reached folder model: %s", secret)
		}
	}
	if !strings.Contains(prompt, "ORDINARY-EXAMPLE") || !strings.Contains(prompt, "ORDINARY-TARGET") {
		t.Fatalf("allowed example or target missing from folder classification: %s", prompt)
	}
}

func TestInboxVisibilityRejectedHandoffVetoBeforeModel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _, it := handoffHub(t)
		handOff(t, h, it)
		if _, err := mainSuggest(h, "m1", `{"item":"lark:f1:100","kind":"agent","text":"SECRET-HANDOFF-SUGGESTION"}`); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		it.Source, it.Lark.FeedID, it.Title = "lark", "synthetic-private", "SECRET-HANDOFF-TITLE"
		cfg := assistantwire.InboxConfig{Visibility: visibilityTestConfig()}
		fresh := make(chan struct{})
		var once sync.Once
		h.in.mu.Lock()
		h.in.cfg, h.in.configHook = cfg, func() { once.Do(func() { close(fresh) }) }
		h.in.mu.Unlock()
		h.cacheConfig(cfg)
		if _, err := h.Service.actOnSuggestion(t.Context(), it.ID, suggestionReq{Version: 1, Action: suggestReject}, true); err != nil {
			t.Fatal(err)
		}
		recvWithin(t, fresh, 3*time.Second, "the rejected handoff notice never re-read fresh visibility")
		synctest.Wait()
		if notes := strings.Join(notesOf(h.f, "m1"), "\n"); strings.Contains(notes, "SECRET-HANDOFF-SUGGESTION") || strings.Contains(notes, "SECRET-HANDOFF-TITLE") {
			t.Fatalf("fresh visibility did not stop rejected handoff notice: %s", notes)
		}
	})
}

func TestInboxVisibilityRechecksEachQueuedAgentStart(t *testing.T) {
	for _, excludeSecond := range []bool{false, true} {
		t.Run(map[bool]string{false: "unchanged policy allows both", true: "changed policy vetoes the later job"}[excludeSecond], func(t *testing.T) {
			h := agentHub(t)
			h.enableTwin()
			now := time.Now()
			first := putLarkVisibilityItem(h, "lark:synthetic-group:first", "synthetic-group", now)
			first.Agent = &record.InboxAgent{State: record.AgentQueued, Task: "Ordinary first task"}
			second := putLarkVisibilityItem(h, "lark:synthetic-private:second", "synthetic-private", now.Add(-time.Minute))
			second.Context, second.Agent = "SECRET-QUEUED-PRIVATE", &record.InboxAgent{State: record.AgentQueued, Task: "SECRET-QUEUED-PRIVATE"}
			changed := false
			h.f.mu.Lock()
			h.f.onAssistantSend = func(_ *fakeHub, _ map[string]any) {
				if excludeSecond && !changed {
					changed = true
					setPrivateVisibility(h)
				}
			}
			h.f.mu.Unlock()
			h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true, Concurrency: 2})
			h.f.mu.Lock()
			h.f.onAssistantSend = nil
			h.f.mu.Unlock()
			starts, wantStarts := conversationStarts(h.f), map[bool]int{false: 2, true: 1}[excludeSecond]
			badState := (excludeSecond && (!second.VisibilityExcluded || second.Agent.SessionID != "")) ||
				(!excludeSecond && (second.VisibilityExcluded || second.Agent.SessionID == ""))
			if len(starts) != wantStarts || badState {
				t.Fatalf("excludeSecond=%v: starts=%d want=%d excluded=%v agent=%+v", excludeSecond, len(starts), wantStarts, second.VisibilityExcluded, second.Agent)
			}
			for _, start := range starts {
				if text, _ := start["text"].(string); excludeSecond && strings.Contains(text, "SECRET-QUEUED-PRIVATE") {
					t.Fatalf("later queued private context reached Agent start: %s", text)
				}
			}
		})
	}
}

func visibilityStartItem(h *inboxHub, id, chat string) *record.InboxItem {
	it := putLarkVisibilityItem(h, id, chat, time.Now())
	it.Lark.IsGroup, it.Agent = chat == "synthetic-group", &record.InboxAgent{State: record.AgentRunning, ProcessingTurn: "review12-turn"}
	return it
}

func attachPrivateMember(h *inboxHub, survivor *record.InboxItem, id string) {
	member := putLarkVisibilityItem(h, id, "synthetic-private", time.Now().Add(-time.Minute))
	member.MergedInto = survivor.ID
	survivor.MergedFrom = []InboxMergeRef{{ID: member.ID, Source: member.Source}}
}

func TestInboxVisibilityAgentStartFreshVisibility(t *testing.T) {
	for _, tc := range []struct {
		name, id, chat, readProfile, prompt string
		merged, allow                       bool
		vis                                 *assistantwire.InboxVisibilityConfig
	}{
		{"item", "lark:review12-start-direct", "synthetic-private", "", "SECRET-FINAL-START", false, false, visibilityTestConfig()},
		{"merged member", "lark:review12-start-survivor", "synthetic-group", "", "SECRET-FINAL-START", true, false, visibilityTestConfig()},
		{"read profile", "lark:review12-start-profile", "synthetic-group", "source_only", "SECRET-KB-CONTEXT", false, false, nil},
		{"unchanged control", "lark:review12-start-control", "synthetic-group", "", "SYNTHETIC-START-CONTROL", false, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, cfg := agentHub(t), InboxAgentConfig{Enabled: true}
			it := visibilityStartItem(h, tc.id, tc.chat)
			if tc.merged {
				attachPrivateMember(h, it, "lark:review12-start-member")
			}
			fresh := assistantwire.InboxConfig{Agent: cfg, Visibility: tc.vis}
			fresh.Agent.ReadProfile = tc.readProfile
			setInboxConfigQueue(h, fresh)
			before := len(conversationStarts(h.f))
			_, _, err := h.Service.startInboxAgentAuthorized(context.Background(), cfg, h.Service.inbox.look().Reservation(it), tc.prompt, h.Service.settings(t.Context()).MachineID)
			if tc.allow {
				if starts := conversationStarts(h.f); err != nil || len(starts) != before+1 || !strings.Contains(starts[len(starts)-1]["text"].(string), tc.prompt) {
					t.Fatalf("positive control: err=%v starts=%+v", err, starts)
				}
			} else if !errors.Is(err, errInboxStartAuthorization) || len(conversationStarts(h.f)) != before {
				t.Fatalf("%s: err=%v starts=%d", tc.name, err, len(conversationStarts(h.f))-before)
			}
		})
	}
}

func TestInboxVisibilityMergeUndoRetainsContributorVisibility(t *testing.T) {
	h := muteHub(t)
	now := time.Now()
	survivor := putLarkVisibilityItem(h, "lark:review12-undo-survivor", "synthetic-group", now)
	survivor.Lark.IsGroup, survivor.Context = true, "SYNTHETIC-GROUP-CONTEXT"
	member := putLarkVisibilityItem(h, "lark:review12-undo-member", "synthetic-private", now.Add(-time.Minute))
	member.Context = "SECRET-UNDO-PRIVATE-CONTEXT"
	h.Service.inbox.Hold()
	merged, _ := h.Service.inbox.Merge([]*record.InboxItem{member, survivor}, now)
	mergedIt := h.Service.inbox.liveItem(merged)
	h.Service.inbox.Unmerge(mergedIt, now.Add(time.Second))
	excluded := h.Service.inbox.VisibilityWithMembersExcludedLocked(mergedIt, visibilityTestConfig())
	ordinaryAllowed := !h.Service.inbox.VisibilityWithMembersExcludedLocked(mergedIt, &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, Chats: []string{"another-synthetic-chat"}})
	h.Service.inbox.Release()
	if !strings.Contains(mergedIt.Context, member.Context) || !excluded || !ordinaryAllowed {
		t.Fatalf("undo visibility: hasMember=%v excluded=%v ordinaryAllowed=%v", strings.Contains(mergedIt.Context, member.Context), excluded, ordinaryAllowed)
	}
}

func visibilityDraftAuthorization(it *record.InboxItem, text string, policy *assistantwire.InboxReplyPolicyConfig, applied bool) onDemandDraftAuthorization {
	it.Agent = &record.InboxAgent{State: record.AgentDrafted, Draft: text}
	if applied {
		it.ReplyCategory, it.ReplyMode, it.ReplyClassifiedOf, it.ReplyPolicyRev = "ordinary_coordination", record.ReplyRouteOwnerDraft, record.ReplyPolicyContentVersion(it), policy.Revision
	}
	return onDemandDraftAuthorization{before: record.StateOf(it), policy: policy, applied: applied}
}

func TestInboxVisibilityDraftPublicationLegacyFreshVisibility(t *testing.T) {
	for _, mergedMember := range []bool{false, true} {
		t.Run(map[bool]string{false: "item", true: "merged member"}[mergedMember], func(t *testing.T) {
			h, _, it := handledHub(t)
			it.Source, it.Lark = "lark", &InboxLark{FeedID: "synthetic-private", IsGroup: false}
			if mergedMember {
				it.Lark = &InboxLark{FeedID: "synthetic-group", IsGroup: true}
				attachPrivateMember(h, it, "lark:review12-draft-member")
			}
			authorization := visibilityDraftAuthorization(it, "SYNTHETIC-LEGACY-DRAFT", nil, false)
			setInboxConfigQueue(h, assistantwire.InboxConfig{Visibility: visibilityTestConfig()})
			if got, err := h.Service.finishOnDemandDraft(context.Background(), it.ID, "SYNTHETIC-LEGACY-DRAFT", authorization, nil); !errors.Is(err, record.ErrCannotReply) || record.CurrentSuggestion(it) != nil {
				t.Fatalf("legacy draft publication visibility: err=%v text=%q sug=%+v", err, got, record.CurrentSuggestion(it))
			}
		})
	}
}

func TestInboxVisibilityDraftPublicationPolicyFreshVisibility(t *testing.T) {
	for _, excluded := range []bool{false, true} {
		t.Run(map[bool]string{false: "unchanged visibility control", true: "newly excluded"}[excluded], func(t *testing.T) {
			h, _, it := handledHub(t)
			it.Source, it.Lark = "lark", &InboxLark{FeedID: "synthetic-group", IsGroup: true}
			visibility := &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, Chats: []string{"another-synthetic-chat"}}
			if excluded {
				it.Lark.FeedID, it.Lark.IsGroup, visibility = "synthetic-private", false, visibilityTestConfig()
			}
			policy := legacyReplyPolicyTestConfig()
			authorization := visibilityDraftAuthorization(it, "SYNTHETIC-POLICY-DRAFT", policy, true)
			authorization.card.ID, authorization.card.Version = "tc_00000000000000f7", 1
			setInboxConfigQueue(h, assistantwire.InboxConfig{ReplyPolicy: policy, Visibility: visibility})
			if got, err := h.Service.finishOnDemandDraft(context.Background(), it.ID, "SYNTHETIC-POLICY-DRAFT", authorization, nil); excluded && (!errors.Is(err, record.ErrCannotReply) || record.CurrentSuggestion(it) != nil) {
				t.Errorf("policy draft visibility: err=%v text=%q sug=%+v", err, got, record.CurrentSuggestion(it))
			} else if !excluded && (err != nil || got != "SYNTHETIC-POLICY-DRAFT" || record.CurrentSuggestion(it) == nil || record.CurrentSuggestion(it).ToneCard != authorization.card) {
				t.Fatalf("unchanged policy draft control: text %q, err %v, sug %+v", got, err, record.CurrentSuggestion(it))
			}
		})
	}
}

func TestInboxVisibilityTodoAndConclusionConfirmationFreshConfig(t *testing.T) {
	for _, kind := range []string{SuggestTodo, SuggestConclusion} {
		for _, change := range []string{"unchanged", "new exclusion", "configuration failure"} {
			t.Run(kind+"/"+change, func(t *testing.T) {
				h, _, it := handledPrivateLarkHub(t, "")
				g := &record.InboxSuggestion{Version: 1, Kind: kind, Text: "SYNTHETIC-NON-REPLY-ACTION", Due: "2026-11-16", At: time.Now()}
				it.Suggestion = g
				switch change {
				case "new exclusion":
					setPrivateStale(h)
				case "configuration failure":
					h.setConfig(func(c *assistantwire.InboxConfig) {
						c.Visibility = &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, Chats: []string{"another-private"}}
					})
					h.cacheConfig(h.Service.inboxConfig(context.Background()))
					h.in.mu.Lock()
					h.in.configErr = errors.New("synthetic visibility configuration outage")
					h.in.mu.Unlock()
				}
				_, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true)
				if change != "unchanged" && (!errors.Is(err, record.ErrCannotReply) || record.CurrentSuggestion(it) != g || it.DoneAt != nil) {
					t.Errorf("%s/%s: err=%v sug=%v done=%v", kind, change, err, record.CurrentSuggestion(it) == g, it.DoneAt)
				} else if change == "unchanged" && (err != nil || record.CurrentSuggestion(it) != nil) {
					t.Fatalf("%s unchanged control: err=%v sug=%+v", kind, err, record.CurrentSuggestion(it))
				}
			})
		}
	}
}
