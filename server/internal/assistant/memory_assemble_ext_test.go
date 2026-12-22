package assistant

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/proto"
)

// memExtensionSource is the memory extension's entries in memory (memoryExtensionSource).
type memExtensionSource struct {
	batch memoryExtensionBatch
	asked []bool
}

func (m *memExtensionSource) MemoryExtensionEntries(_ context.Context, personal bool) (memoryExtensionBatch, error) {
	m.asked = append(m.asked, personal)
	return m.batch, nil
}

// Fake extension entries, oldest first: finance in qa-finance (one untagged), general qa-plain and main, and an unknown track; all are standing.
var (
	extQAFinance = wire.MemoryEntry{ID: "ext-qa-finance", Text: "qa: quarterly budget envelope totals",
		OriginSpace: "qa-finance", Categories: []string{categoryFinance}, Standing: true}
	extQAFinanceUntagged = wire.MemoryEntry{ID: "ext-qa-finance-untagged", Text: "qa: invoices are filed by quarter",
		OriginSpace: "qa-finance", Standing: true}
	extQAPlain   = wire.MemoryEntry{ID: "ext-qa-plain", Text: "qa: notes are written in short lines", OriginSpace: "qa-plain", Standing: true}
	extQAMain    = wire.MemoryEntry{Layer: "interaction_rule", ID: "ext-qa-main", Text: "qa: the weekly report uses bullet points", Standing: true}
	extQAUnknown = wire.MemoryEntry{ID: "ext-qa-unknown", Text: "qa: a placeholder from nowhere", OriginSpace: "qa-unknown", Standing: true}
)

func extQAEntries() []memoryExtensionEntry {
	return qaSourceEntries(extQAFinance, extQAFinanceUntagged, extQAPlain, extQAMain, extQAUnknown)
}

// Keep fixture order while exercising the production entry boundary.
func qaSourceEntries(rows ...wire.MemoryEntry) []memoryExtensionEntry {
	out := make([]memoryExtensionEntry, len(rows))
	for i, row := range rows {
		row.Status = "active"
		e, ok, _ := memoryapp.FromWire(row)
		if !ok {
			panic("invalid memory fixture: " + row.ID)
		}
		out[i] = e
	}
	return out
}

func extID(e wire.MemoryEntry) string { return memoryExtensionIDPrefix + e.ID }

// memoryExtensionService is memoryAssembleService with an empty ledger and the memory extension's fake entries.
func memoryExtensionService(t *testing.T, tagged bool) (*Service, *memExtensionSource) {
	t.Helper()
	s, _, _, _ := memoryAssembleService(t)
	s.memoryEntries = &memEntrySource{}
	src := &memExtensionSource{batch: memoryExtensionBatch{Entries: extQAEntries(), Tagged: tagged}}
	s.memoryExtension = src
	return s, src
}

// Extension uses follow the tagged space/categories and the space's defaults; an untagged source is unknown track and not known.
func TestMemoryExtensionEntryUses(t *testing.T) {
	ctx := context.Background()
	s, _ := memoryExtensionService(t, true)
	info := s.memoryExtensionUses(ctx, true)
	for _, c := range []struct {
		e     wire.MemoryEntry
		cats  string
		known bool
	}{
		{extQAFinance, "finance", true},
		{extQAFinanceUntagged, "finance", true},
		{extQAPlain, "", true},
		{extQAMain, "", true},
		{extQAUnknown, "", false},
		{wire.MemoryEntry{ID: "ext-qa-odd", Text: "unrecognized category", Categories: []string{"qa-not-a-category"}}, "", false},
	} {
		u := info(memoryExtensionBatch{Entries: qaSourceEntries(c.e)}.assistantEntries()[0])
		if strings.Join(u.Categories, ",") != c.cats || u.Known != c.known || u.SourceTrack != c.e.OriginSpace {
			t.Errorf("%s: %+v, want categories %q known %v track %q", c.e.ID, u, c.cats, c.known, c.e.OriginSpace)
		}
	}
	old := s.memoryExtensionUses(ctx, false)
	for _, e := range (memoryExtensionBatch{Entries: extQAEntries()}).assistantEntries() {
		if u := old(e); u.Known || u.SourceTrack != entryTrackUnknown || !u.Sensitive() {
			t.Errorf("an older extension's %s = %+v, want no track, not known", e.ID, u)
		}
	}
}

// Standing takes the main/general entries in main and its own track's in qa-finance; ledger and extension budgets stay apart.
func TestMemoryExtensionStanding(t *testing.T) {
	ctx := context.Background()
	s, src := memoryExtensionService(t, true)
	a, err := s.standingMemory(ctx, "qa-main")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := entryIDList(a.Entries), extID(extQAPlain)+","+extID(extQAMain); !slices.Equal(got, []string{extID(extQAPlain), extID(extQAMain)}) || len(a.Sensitive) != 0 {
		t.Errorf("main standing = %s (sensitive %v), want %s", got, a.Sensitive, want)
	}
	a, _ = s.standingMemory(ctx, "qa-finance-1")
	// A shared interaction rule follows the user. Unscoped legacy preferences stay in their own space.
	if got, want := entryIDList(a.Entries), extID(extQAFinance)+","+extID(extQAFinanceUntagged)+","+extID(extQAMain); !slices.Equal(got, []string{extID(extQAFinance), extID(extQAFinanceUntagged), extID(extQAMain)}) ||
		!slices.Equal(a.Sensitive, []string{extID(extQAFinance), extID(extQAFinanceUntagged)}) {
		t.Errorf("qa-finance standing = %s (sensitive %v), want %s", got, a.Sensitive, want)
	}
	if !slices.Equal(src.asked, []bool{true, true}) {
		t.Errorf("asked the source %v", src.asked)
	}
	// With the ledger: its entries come after the extension's.
	s.memoryEntries = &memEntrySource{entries: []proto.AssistantEntry{entryQAPlain, entryQAMain}}
	a, _ = s.standingMemory(ctx, "qa-main")
	if got, want := entryIDList(a.Entries), extID(extQAPlain)+","+extID(extQAMain)+",entry-qa-plain,entry-qa-main"; !slices.Equal(got, []string{extID(extQAPlain), extID(extQAMain), "entry-qa-plain", "entry-qa-main"}) {
		t.Errorf("main standing with the ledger = %s, want %s", got, want)
	}
}

// Recall returns finance entries only once the conversation carries finance, never the unknown track's.
func TestMemoryExtensionRecall(t *testing.T) {
	ctx := context.Background()
	s, _ := memoryExtensionService(t, true)
	p := proto.AssistantEntriesParams{Scope: &proto.AssistantEntryScopeFilter{Executor: "assistant"}}
	recall := func() assembled {
		a, err := s.assembleMemory(ctx, s.assembleForConversation(ctx, "qa-main", memoryapp.RoleRecall), p, true)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	if got, want := entryIDList(recall().Entries), extID(extQAPlain)+","+extID(extQAMain); !slices.Equal(got, []string{extID(extQAPlain), extID(extQAMain)}) {
		t.Errorf("recall without finance = %s, want %s", got, want)
	}
	if err := s.tagConversation(ctx, "qa-main", []string{categoryFinance}, infoTaggedByModel, ""); err != nil {
		t.Fatal(err)
	}
	a := recall()
	if got := strings.Join(entryIDList(a.Entries), ","); !strings.Contains(got, extID(extQAFinance)) || !strings.Contains(got, extID(extQAFinanceUntagged)) ||
		strings.Contains(got, extID(extQAUnknown)) {
		t.Errorf("recall with finance = %s", got)
	}
}

// Handoff confirms sensitive finance only after OwnerStarted for its topic; other computers and the Inbox get none sensitive.
func TestMemoryExtensionHandOffAndInbox(t *testing.T) {
	ctx := context.Background()
	s, src := memoryExtensionService(t, true)
	task := PlanTask{TodoID: "todo-qa-ext", Title: "qa: quarterly report", Prompt: "qa: prepare the quarterly budget envelope totals",
		OwnerStarted: true, MemoryTopic: []string{categoryFinance}}
	// Both finance entries match the confirmed topic; the general ones share too few words.
	finance := []string{extID(extQAFinance), extID(extQAFinanceUntagged)}
	if a := s.handOffMemory(ctx, task, "qa-machine"); !slices.Equal(entryIDList(a.Entries), finance) || !slices.Equal(a.Sensitive, finance) {
		t.Errorf("confirmed hand-off = %s (sensitive %v)", entryIDList(a.Entries), a.Sensitive)
	}
	unconfirmed := task
	unconfirmed.OwnerStarted = false
	if a := s.handOffMemory(ctx, unconfirmed, "qa-machine"); len(a.Entries) != 0 {
		t.Errorf("unconfirmed hand-off = %s", entryIDList(a.Entries))
	}
	src.asked = nil
	if a := s.handOffMemory(ctx, task, "qa-other"); len(a.Entries) != 0 || len(src.asked) != 0 {
		t.Errorf("hand-off to another computer = %s (source asked %v)", entryIDList(a.Entries), src.asked)
	}
	a, err := s.inboxMemory(ctx, "qa: can you send the quarterly budget envelope totals, and the weekly report bullet points")
	if err != nil {
		t.Fatal(err)
	}
	if got := entryIDList(a.Entries); !slices.Equal(got, []string{extID(extQAMain)}) || len(a.Sensitive) != 0 {
		t.Errorf("Inbox = %s (sensitive %v), want only the general entry the message bears on", got, a.Sensitive)
	}
}

// Standing dispatch rules carry general worker rules whole, exclude main/leader-only rules, keep fact relevance and OwnerStarted gating, and fall back unless both switches are on.
func TestMemoryHandoffStandingWhole(t *testing.T) {
	ctx := context.Background()
	s, src := memoryExtensionService(t, true)
	task := PlanTask{TodoID: "todo-qa-standing", Project: "qa-project", Cwd: "/code/qa", Title: "qa: quarterly report",
		Prompt: "qa: prepare the quarterly budget envelope totals", OwnerStarted: true, MemoryTopic: []string{categoryFinance}}
	src.batch.Entries = append(src.batch.Entries, qaSourceEntries(
		wire.MemoryEntry{ID: "ext-main-leader", Text: "qa: only main and leaders", Standing: true,
			Who: &wire.MemoryWho{Mode: "limited", Executors: []string{"main", "leader"}}},
		wire.MemoryEntry{ID: "ext-fact-relevant", Text: "qa fact: quarterly budget envelope totals"},
		wire.MemoryEntry{ID: "ext-fact-big", Text: "qa quarterly budget envelope totals " + strings.Repeat("x", 1600)})...)
	same := func(a assembled, want ...string) {
		t.Helper()
		if got := entryIDList(a.Entries); !slices.Equal(got, want) {
			t.Fatalf("hand-off = %v, want %v", got, want)
		}
	}
	on := true
	setSettings(t, s, func(v *Settings) { v.MemoryApplicability, v.MemoryHandoffStanding = &on, &on })
	_, a := s.handOffMemoryContext(ctx, task, "qa-machine")
	same(a, extID(extQAFinance), extID(extQAFinanceUntagged), extID(extQAPlain), extID(extQAMain), memoryExtensionIDPrefix+"ext-fact-relevant")
	if !slices.Equal(a.Sensitive, []string{extID(extQAFinance), extID(extQAFinanceUntagged)}) || a.project != "qa-project" {
		t.Errorf("sensitive = %v, project = %q", a.Sensitive, a.project)
	}
	unconfirmed := task
	unconfirmed.OwnerStarted = false
	if a := s.handOffMemory(ctx, unconfirmed, "qa-machine"); len(a.Sensitive) != 0 || slices.Contains(entryIDList(a.Entries), extID(extQAFinance)) {
		t.Errorf("unconfirmed standing hand-off carried finance: %v", entryIDList(a.Entries))
	}
	oldPath := []string{extID(extQAFinance), extID(extQAFinanceUntagged), memoryExtensionIDPrefix + "ext-fact-relevant"}
	for _, c := range []struct{ h2, h3 bool }{{true, false}, {false, true}} {
		h2, h3 := c.h2, c.h3
		setSettings(t, s, func(v *Settings) { v.MemoryApplicability, v.MemoryHandoffStanding = &h2, &h3 })
		same(s.handOffMemory(ctx, task, "qa-machine"), oldPath...)
	}
}

// An older extension sets neither origin_space nor categories: its entries are unknown and no assembly carries them.
func TestMemoryExtensionOlderCarriesNothing(t *testing.T) {
	ctx := context.Background()
	s, _ := memoryExtensionService(t, false)
	if err := s.tagConversation(ctx, "qa-main", []string{categoryFinance}, infoTaggedByModel, ""); err != nil {
		t.Fatal(err)
	}
	p := proto.AssistantEntriesParams{Scope: &proto.AssistantEntryScopeFilter{Executor: "assistant"}}
	for _, sid := range []string{"qa-main", "qa-plain-1", "qa-finance-1"} {
		for _, r := range []int{memoryapp.RoleStanding, memoryapp.RoleRecall} {
			if a, _ := s.assembleMemory(ctx, s.assembleForConversation(ctx, sid, r), p, true); len(a.Entries) != 0 {
				t.Errorf("%s role %d carries %s", sid, r, entryIDList(a.Entries))
			}
		}
	}
	task := PlanTask{Title: "qa: quarterly report", Prompt: "qa: prepare the quarterly budget envelope totals, weekly report bullet points",
		OwnerStarted: true, MemoryTopic: []string{categoryFinance}}
	if a := s.handOffMemory(ctx, task, "qa-machine"); len(a.Entries) != 0 {
		t.Errorf("hand-off carries %s", entryIDList(a.Entries))
	}
	if a, _ := s.inboxMemory(ctx, task.Prompt); len(a.Entries) != 0 {
		t.Errorf("Inbox carries %s", entryIDList(a.Entries))
	}
}
