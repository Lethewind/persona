package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// memEntrySource is a ledger in memory for the assembler (memoryEntrySource): the entries oldest first, filtered by the personal boundary, executor and machine as the manager database does, listed newest first and paged by index.
type memEntrySource struct {
	entries []proto.AssistantEntry
	listed  int
}

func entryIDList(entries []proto.AssistantEntry) []string {
	ids := make([]string, len(entries))
	for i, entry := range entries {
		ids[i] = string(entry.ID)
	}
	return ids
}
func (m *memEntrySource) NewestAssistantEntries(_ context.Context, p proto.AssistantEntriesParams, personal bool) (proto.AssistantEntriesResult, error) {
	m.listed++
	var match []proto.AssistantEntry
	for _, e := range m.entries {
		if e.Scope.Personal && !personal {
			continue
		}
		if f := p.Scope; f != nil {
			if f.Executor != "" && e.Scope.Executor != "any" && e.Scope.Executor != f.Executor {
				continue
			}
			if len(f.Machine) > 0 && len(e.Scope.Machine) > 0 && !slices.ContainsFunc(f.Machine, func(m string) bool { return slices.Contains(e.Scope.Machine, m) }) {
				continue
			}
		}
		match = append(match, e)
	}
	slices.Reverse(match)
	from, _ := strconv.Atoi(p.After)
	limit := p.Limit
	if limit == 0 {
		limit = 50
	}
	out := proto.AssistantEntriesResult{Entries: []proto.AssistantEntry{}}
	if from < len(match) {
		to := min(from+limit, len(match))
		out.Entries = append(out.Entries, match[from:to]...)
		out.HasMore = to < len(match)
		out.After = strconv.Itoa(to)
	}
	return out, nil
}

// Fake entries, oldest first: a finance rule said in qa-finance (tagged finance, personal), a general personal entry from qa-plain (its conversation tagged with none), an entry from qa-plain whose conversation was never tagged, an entry from the health space, and a general entry of the main track any executor may use.
var (
	entryQAFinance  = proto.AssistantEntry{ID: "entry-qa-finance", Type: "rule", Text: "qa: monthly budget totals, 记账按月汇总", OriginSpace: "qa-finance", Category: []string{categoryFinance}, Source: proto.AssistantEntrySource{Machine: "qa-machine", Session: "qa-finance-1"}, Scope: proto.AssistantEntryScope{Executor: "any", Personal: true}, Status: "active"}
	entryQAPlain    = proto.AssistantEntry{ID: "entry-qa-plain", Type: "preference", Text: "qa: release notes go out on Fridays", OriginSpace: "qa-plain", Source: proto.AssistantEntrySource{Machine: "qa-machine", Session: "qa-plain-1"}, Scope: proto.AssistantEntryScope{Executor: "assistant", Personal: true}, Status: "active"}
	entryQAUntagged = proto.AssistantEntry{ID: "entry-qa-untagged", Type: "fact", Text: "qa: a placeholder fact", OriginSpace: "qa-plain", Source: proto.AssistantEntrySource{Machine: "qa-machine", Session: "qa-plain-2"}, Scope: proto.AssistantEntryScope{Executor: "assistant", Personal: true}, Status: "active"}
	entryQAHealth   = proto.AssistantEntry{ID: "entry-qa-health", Type: "fact", Text: "qa: a placeholder step goal", OriginSpace: SpaceHealth, Source: proto.AssistantEntrySource{Machine: "qa-machine", Session: "qa-health-1"}, Scope: proto.AssistantEntryScope{Executor: "any", Personal: true}, Status: "active"}
	entryQAMain     = proto.AssistantEntry{ID: "entry-qa-main", Type: "rule", Text: "qa: the monthly report uses the shared template", Source: proto.AssistantEntrySource{Machine: "qa-machine", Session: "qa-main"}, Scope: proto.AssistantEntryScope{Executor: "any"}, Status: "active"}
)

// memoryAssembleService is infoUseService with the fake ledger, the owner's computer qa-machine, and the conversations qa-main and qa-plain-1 tagged with no category (qa-plain-2 never tagged).
func memoryAssembleService(t *testing.T) (*Service, *fakeHub, *infoCategoryMemStore, *memEntrySource) {
	t.Helper()
	ctx := context.Background()
	s, f, st := infoUseService(t)
	// The hello lists qa-machine as the assistant's: the effective settings keep a MachineID only when it is one of hello.Assistant.Machines, so without it the owner's computer reads as "" and no start sees personal entries.
	f.mu.Lock()
	f.hello.Assistant.MachineID = "qa-machine"
	f.hello.Assistant.Machines = []string{"qa-machine"}
	f.mu.Unlock()
	setSettings(t, s, func(v *Settings) { v.MachineID = "qa-machine" })
	waitFor(t, "the backfill's read of the to-dos", s.spaceBackfillScanIdle)
	if got := s.settings(ctx).MachineID; got != "qa-machine" {
		t.Fatalf("the owner's computer = %q, want qa-machine", got)
	}
	for _, sid := range []string{"qa-main", "qa-plain-1"} {
		if err := st.AddInfoCategories(ctx, db.InfoCategoryConversation, sid, []string{infoNoneTagged}, infoTaggedByModel, ""); err != nil {
			t.Fatal(err)
		}
	}
	src := &memEntrySource{entries: []proto.AssistantEntry{entryQAFinance, entryQAPlain, entryQAUntagged, entryQAHealth, entryQAMain}}
	s.memoryEntries = src
	return s, f, st, src
}

// With no model for info.tag a sensitive entry stays sensitive (memoryEntryUses): one from the health space carries its track's health category, and one said in a conversation tagged finance before stays finance, never general.
func TestMemoryEntryStaysSensitiveWithoutTagging(t *testing.T) {
	ctx := context.Background()
	s, _, _, src := memoryAssembleService(t)
	s.noInfoTag = true
	info := s.memoryEntryUses(ctx, src.entries)
	if u := info(entryQAHealth); !u.Known || strings.Join(u.Categories, ",") != "health" {
		t.Errorf("health, no tagging: %+v, want health", u)
	}
	// The categories a conversation was tagged with before still count with no model now: an entry said in a conversation tagged finance stays finance, never general.
	if err := s.tagConversation(ctx, "qa-plain-2", []string{categoryFinance}, infoTaggedByModel, ""); err != nil {
		t.Fatal(err)
	}
	info = s.memoryEntryUses(ctx, src.entries)
	if u := info(entryQAUntagged); strings.Join(u.Categories, ",") != "finance" || !u.Sensitive() {
		t.Errorf("said in a conversation tagged finance, no tagging: %+v, want finance", u)
	}
}

// An entry from the health space that states no track, one whose conversation cannot be told, and one that states qa-plain but was said in qa-finance: none of them reaches a recall in the main conversation, whether or not anything is tagged.
func TestMemoryEntryTrackIsItsConversations(t *testing.T) {
	ctx := context.Background()
	s, _, _, _ := memoryAssembleService(t)
	healthUnstated := proto.AssistantEntry{ID: "entry-qa-health-unstated", Category: []string{categoryHealth},
		Source: proto.AssistantEntrySource{Machine: "qa-machine", Session: "qa-health-1"}}
	lost := proto.AssistantEntry{ID: "entry-qa-lost", Category: []string{categoryFinance},
		Source: proto.AssistantEntrySource{Machine: "qa-machine", Session: "qa-gone"}}
	moved := proto.AssistantEntry{ID: "entry-qa-moved", OriginSpace: "qa-plain",
		Source: proto.AssistantEntrySource{Machine: "qa-machine", Session: "qa-finance-1"}}
	entries := []proto.AssistantEntry{healthUnstated, lost, moved}
	for _, tagging := range []bool{true, false} {
		s.noInfoTag = !tagging
		info := s.memoryEntryUses(ctx, entries)
		f := s.assembleForConversation(ctx, "qa-main", memoryapp.RoleRecall)
		if got := strings.Join(entryIDList(assembleEntries(entries, f, info).Entries), ","); got != "" {
			t.Errorf("tagging %v: recall in main = %s", tagging, got)
		}
	}
}

// Acceptance (a): a sensitive entry from another track appears 0 times in the main conversation's standing channel, which carries the main track's entries and personal general ones from elsewhere; in its own track it is carried.
func TestMemoryStandingNeverCarriesSensitiveFromElsewhere(t *testing.T) {
	ctx := context.Background()
	s, _, _, _ := memoryAssembleService(t)
	a, err := s.standingMemory(ctx, "qa-main")
	if err != nil {
		t.Fatal(err)
	}
	if got := entryIDList(a.Entries); !slices.Equal(got, []string{"entry-qa-plain", "entry-qa-main"}) {
		t.Errorf("main standing = %s, want the personal general entry and the main track's", got)
	}
	if strings.Contains(strings.Join(entryIDList(a.Entries), ","), string(entryQAFinance.ID)) || len(a.Sensitive) != 0 {
		t.Errorf("main standing carries sensitive entries: %+v", a)
	}
	// Even when the main conversation was tagged finance: a standing channel never carries elsewhere's sensitive ones.
	if err := s.tagConversation(ctx, "qa-main", []string{categoryFinance}, infoTaggedByModel, ""); err != nil {
		t.Fatal(err)
	}
	a, _ = s.standingMemory(ctx, "qa-main")
	if strings.Contains(strings.Join(entryIDList(a.Entries), ","), string(entryQAFinance.ID)) {
		t.Errorf("main standing, tagged finance, carries %s", entryQAFinance.ID)
	}
	// In its own track (scene 1) it is carried; the main track's entry, finance by now and from elsewhere, is not.
	a, _ = s.standingMemory(ctx, "qa-finance-1")
	if got := entryIDList(a.Entries); !slices.Equal(got, []string{"entry-qa-finance", "entry-qa-plain"}) || !slices.Equal(a.Sensitive, []string{string(entryQAFinance.ID)}) {
		t.Errorf("qa-finance standing = %s (sensitive %v)", got, a.Sensitive)
	}
}

// Acceptance (b): when the conversation's categories carry finance, a recall returns the finance entry; otherwise not. An entry whose categories are not known is never recalled elsewhere.
func TestMemoryRecallFollowsTheConversationsCategories(t *testing.T) {
	ctx := context.Background()
	s, _, _, src := memoryAssembleService(t)
	if got := entryIDList(s.recallMemory(ctx, "qa-main", src.entries).Entries); !slices.Equal(got, []string{"entry-qa-plain", "entry-qa-main"}) {
		t.Errorf("recall without finance = %s", got)
	}
	if err := s.tagConversation(ctx, "qa-main", []string{categoryFinance}, infoTaggedByModel, ""); err != nil {
		t.Fatal(err)
	}
	a := s.recallMemory(ctx, "qa-main", src.entries)
	// The main track's entry takes its conversation's categories (finance now): it is in its own track, so it stays.
	if got := entryIDList(a.Entries); !slices.Equal(got, []string{"entry-qa-finance", "entry-qa-plain", "entry-qa-main"}) || !slices.Equal(a.Sensitive, []string{string(entryQAFinance.ID), string(entryQAMain.ID)}) {
		t.Errorf("recall with finance = %s (sensitive %v)", got, a.Sensitive)
	}
	// While a turn of the conversation waits to be tagged its categories are not known: nothing sensitive is recalled.
	s.infoTagWaiting.Set("qa-main", true)
	if got := entryIDList(s.recallMemory(ctx, "qa-main", src.entries).Entries); strings.Contains(strings.Join(got, ","), string(entryQAFinance.ID)) {
		t.Errorf("recall while a turn waits = %s", got)
	}
	s.infoTagWaiting.Set("qa-main", false)
	// A general conversation of another track recalls its own track's entries, untagged ones included, and not the main track's entry, finance by now through its conversation.
	if got := entryIDList(s.recallMemory(ctx, "qa-plain-1", src.entries).Entries); !slices.Equal(got, []string{"entry-qa-plain", "entry-qa-untagged"}) {
		t.Errorf("recall in qa-plain = %s", got)
	}
}

// Acceptance (c): a dispatched task's first message carries sensitive entries only after the owner's Start on a plan whose words were tagged with every one of their categories (PlanTask.MemoryTopic); general entries go when the task's words bear on them, and personal ones only to the owner's computer.
func TestMemoryHandOffCarriesOnlyWhatTheTaskMatches(t *testing.T) {
	ctx := context.Background()
	s, _, _, _ := memoryAssembleService(t)
	task := PlanTask{TodoID: "todo-qa-1", Title: "qa: monthly report", Prompt: "qa: prepare the monthly budget totals report",
		OwnerStarted: true, MemoryTopic: []string{categoryFinance}}
	text, _ := s.handOffMemoryContext(ctx, task, "qa-machine")
	if !strings.Contains(text, entryQAFinance.Text) || !strings.Contains(text, entryQAMain.Text) {
		t.Errorf("hand-off confirmed for finance lacks the finance entry or the relevant general one:\n%s", text)
	}
	for _, e := range []proto.AssistantEntry{entryQAHealth, entryQAPlain, entryQAUntagged} {
		if strings.Contains(text, e.Text) {
			t.Errorf("hand-off carries %s:\n%s", e.ID, text)
		}
	}
	// No start that passed no confirmation carries a sensitive entry, whatever its text says: a plan the hub started without asking, a plan whose words were general, and a leader's worker.
	unconfirmed := task
	unconfirmed.OwnerStarted = false
	general := task
	general.MemoryTopic = nil
	worker := task
	worker.Parent = "qa-leader-task"
	for name, tk := range map[string]PlanTask{"unconfirmed": unconfirmed, "general plan": general, "leader worker": worker} {
		if a := s.handOffMemory(ctx, tk, "qa-machine"); !slices.Equal(entryIDList(a.Entries), []string{string(entryQAMain.ID)}) || len(a.Sensitive) != 0 {
			t.Errorf("%s hand-off = %s (sensitive %v), want only the general entry", name, entryIDList(a.Entries), a.Sensitive)
		}
	}
	// A plan confirmed for health carries no finance entry, and no unknown health one either.
	health := task
	health.MemoryTopic = []string{categoryHealth}
	if a := s.handOffMemory(ctx, health, "qa-machine"); !slices.Equal(entryIDList(a.Entries), []string{string(entryQAMain.ID)}) || len(a.Sensitive) != 0 {
		t.Errorf("hand-off confirmed for health = %s (sensitive %v)", entryIDList(a.Entries), a.Sensitive)
	}
	// Another computer gets no personal entry.
	if got := entryIDList(s.handOffMemory(ctx, task, "qa-other").Entries); !slices.Equal(got, []string{string(entryQAMain.ID)}) {
		t.Errorf("hand-off to another computer = %s", got)
	}
}

// Acceptance (d): the Inbox's helper context carries 0 sensitive entries, even ones the message is about.
func TestMemoryInboxCarriesNoSensitiveEntry(t *testing.T) {
	ctx := context.Background()
	s, _, _, _ := memoryAssembleService(t)
	a, err := s.inboxMemory(ctx, "qa: can you send the monthly budget totals report, 记账按月汇总")
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Sensitive) != 0 || strings.Contains(strings.Join(entryIDList(a.Entries), ","), string(entryQAFinance.ID)) {
		t.Errorf("Inbox carries sensitive entries: %+v", a)
	}
	if got := entryIDList(a.Entries); !slices.Equal(got, []string{string(entryQAMain.ID)}) {
		t.Errorf("Inbox = %s, want the general entry the message bears on", got)
	}
}

// decisions_query is a recall: the finance decision from qa-finance reaches the main conversation only once it carries finance (scene 2), through the tool itself.
func TestMemoryDecisionsQueryIsARecall(t *testing.T) {
	ctx := context.Background()
	s, _, st, _ := memoryAssembleService(t)
	finance, main := entryQAFinance, entryQAMain
	finance.Type, main.Type = "decision", "decision"
	ledger := &entriesMemStore{infoCategoryMemStore: st, entries: []proto.AssistantEntry{finance, main}}
	s.setStore(func() Store { return ledger })
	query := func() string {
		t.Helper()
		raw, err := s.toolEntries(ctx, "qa-machine", "qa-main", "decisions_query", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		var out proto.AssistantEntriesResult
		if err := json.Unmarshal([]byte(raw), &out); err != nil || out.Entries == nil {
			t.Fatalf("decisions_query = %s (%v)", raw, err)
		}
		return strings.Join(entryIDList(out.Entries), ",")
	}
	if got := query(); got != string(entryQAMain.ID) {
		t.Errorf("decisions in main = %s", got)
	}
	if err := s.tagConversation(ctx, "qa-main", []string{categoryFinance}, infoTaggedByModel, ""); err != nil {
		t.Fatal(err)
	}
	if got := query(); got != string(entryQAFinance.ID)+","+string(entryQAMain.ID) {
		t.Errorf("decisions in main tagged finance = %s", got)
	}
}

// entriesMemStore is the fake ledger as the manager database's entries (entries.Ledger) on the info categories' store, for the tools that read it.
type entriesMemStore struct {
	*infoCategoryMemStore
	entries []proto.AssistantEntry
}

func (m *entriesMemStore) ListAssistantEntries(_ context.Context, p proto.AssistantEntriesParams, personal bool) (proto.AssistantEntriesResult, error) {
	out := proto.AssistantEntriesResult{Entries: []proto.AssistantEntry{}}
	for _, e := range m.entries {
		if (p.Type == "" || e.Type == p.Type) && (personal || !e.Scope.Personal) {
			out.Entries = append(out.Entries, e)
		}
	}
	return out, nil
}
func (m *entriesMemStore) AppendAssistantEntry(_ context.Context, e proto.AssistantEntry) (proto.AssistantEntry, error) {
	m.entries = append(m.entries, e)
	return e, nil
}
func (m *entriesMemStore) AssistantEntry(_ context.Context, id string) (proto.AssistantEntry, error) {
	for _, e := range m.entries {
		if string(e.ID) == id {
			return e, nil
		}
	}
	return proto.AssistantEntry{}, db.ErrEntryNotFound
}

// The user's own extension (trust owner, such as their memory extension) reads every track's memory, qa-finance's included; a third party's does not without a finance grant (scene 6).
func TestMemoryOwnerExtensionReadsEveryTrack(t *testing.T) {
	ctx := context.Background()
	st := &trustMemStore{infoCategoryMemStore: &infoCategoryMemStore{trackRegistryStore: &trackRegistryStore{memStore: &memStore{}, rows: []db.Track{
		{Slug: "qa-finance", Kind: trackKindSpace, Template: trackTemplateSpace, DefaultCategories: []string{categoryFinance}},
	}}}}
	s := newServiceOn(t, newFakeHub(), st)
	setTestExtensionTrust(t, ctx, st, "qa-memory", assistantwire.ExtensionTrustOwner, nil)
	if !slices.Contains(s.memorySpaces(ctx), "qa-finance") {
		t.Fatalf("memory spaces %v lack qa-finance", s.memorySpaces(ctx))
	}
	if s.extensionHides(s.withExtensionReader(ctx, "qa-memory"), "qa-finance") {
		t.Error("the owner's extension does not read qa-finance's memory")
	}
	if !s.extensionHides(s.withExtensionReader(ctx, "qa-third"), "qa-finance") {
		t.Error("a third party's extension reads qa-finance's memory")
	}
}
func TestCheckMemoryApplicabilityNormalizesLogicalRoot(t *testing.T) {
	var seg logwire.Segment
	seg.MachineID, seg.SessionID = "server", "seg-b"
	lc := db.LogicalConversation{MachineID: "server", SessionID: "root-a", Segments: []logwire.Segment{seg}}
	s, f := newQuietServiceOn(t, newLogicalHistoryMemStore(lc))
	f.mu.Lock()
	f.hello.Assistant.MachineID, f.hello.Assistant.Machines = "server", []string{"server"}
	f.mu.Unlock()
	on := true
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main, v.MemoryApplicability = "server", "root-a", &on })
	var root assembleFor
	s.checkMemoryApplicability(t.Context(), &root, "seg-b", "", "")
	if !root.MemoryCheck || !root.MemoryMain || root.MemoryPlace[memoryapp.PlaceTask] != "root-a" {
		t.Fatalf("segment B place = %+v, main=%v; want task root-a and main", root.MemoryPlace, root.MemoryMain)
	}
	var ordinary assembleFor
	s.checkMemoryApplicability(t.Context(), &ordinary, "plain", "", "")
	if ordinary.MemoryPlace[memoryapp.PlaceTask] != "plain" {
		t.Fatalf("ordinary session task = %q, want plain", ordinary.MemoryPlace[memoryapp.PlaceTask])
	}
	on = false
	setSettings(t, s, func(v *Settings) { v.MemoryApplicability = &on })
	var off assembleFor
	s.checkMemoryApplicability(t.Context(), &off, "seg-b", "", "")
	if off.MemoryCheck {
		t.Fatal("applicability checks ran with assistant.memory_applicability=false")
	}
}

// The memory block a hand-off carries, in each language (#13532).
func TestGoldenMemoryHandOff(t *testing.T) {
	ctx := context.Background()
	a := assembled{Entries: []proto.AssistantEntry{{ID: "entry-1", Text: "qa: the release notes go out on Fridays"}, {ID: "entry-2", Text: "qa: 记账按月汇总"}}}
	for _, locale := range []string{"zh-Hans", "en", "ja"} {
		f := newFakeHub()
		f.hello.Locale = locale
		s := newTestService(t, f)
		golden(t, "memory_handoff."+locale, s.renderMemoryEntries(ctx, a))
	}
	if got := newTestService(t, newFakeHub()).renderMemoryEntries(ctx, assembled{}); got != "" {
		t.Errorf("no entries = %q", got)
	}
}
