package assistant

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/proto"
)

func budgetEntries(prefix string, n, size int) []proto.AssistantEntry {
	var out []proto.AssistantEntry
	for i := range n {
		out = append(out, proto.AssistantEntry{ID: proto.AssistantEntryID(prefix + strconv.Itoa(i)), Text: "qa alpha beta " + strings.Repeat("q", size-len("qa alpha beta "))})
	}
	return out
}

func budgetIDs(prefix string, from, to int) []string {
	var out []string
	for i := from; i < to; i++ {
		out = append(out, prefix+strconv.Itoa(i))
	}
	return out
}

func knownGeneral(proto.AssistantEntry) infoUse { return infoUse{Known: true} }

var standingMain = assembleFor{Role: memoryapp.RoleStanding, SpaceKnown: true}

// With applicability off, entries without a triple keep the old "any" scope; on filters a known role mismatch and replaces "any" with the actual role only on triple-carrying entries.
func TestMemoryApplicabilityAssembly(t *testing.T) {
	who := func(role string) *proto.AssistantEntryWho {
		return &proto.AssistantEntryWho{Mode: proto.AssistantEntryApplicabilityLimited, Executors: []string{role}}
	}
	entry := func(id string, w *proto.AssistantEntryWho) proto.AssistantEntry {
		return proto.AssistantEntry{ID: proto.AssistantEntryID("memory-extension:" + id), Text: "qa " + id,
			Scope: proto.AssistantEntryScope{Executor: "any", Personal: true}, Who: w}
	}
	entries := []proto.AssistantEntry{entry("qa-leader", who("leader")), entry("qa-plain", nil), entry("qa-worker", who("worker"))}
	off := assembleEntries(entries, standingMain, knownGeneral)
	if got := strings.Join(memoryapp.EntryIDs(off.Entries), ","); got != "memory-extension:qa-leader,memory-extension:qa-plain,memory-extension:qa-worker" {
		t.Fatalf("off ids = %s", got)
	}
	if off.Entries[0].Scope.Executor != "any" {
		t.Fatalf("off executor = %q", off.Entries[0].Scope.Executor)
	}
	f := standingMain
	f.MemoryCheck, f.MemoryRole = true, "worker"
	on := assembleEntries(entries, f, knownGeneral)
	if got := strings.Join(memoryapp.EntryIDs(on.Entries), ","); got != "memory-extension:qa-plain,memory-extension:qa-worker" {
		t.Fatalf("on ids = %s", got)
	}
	for _, e := range on.Entries {
		want := "any"
		if strings.HasSuffix(string(e.ID), "qa-worker") {
			want = "worker"
		}
		if e.Scope.Executor != want {
			t.Errorf("%s executor = %q, want %q", e.ID, e.Scope.Executor, want)
		}
	}
}

// The extension's standing budget and the ledger's 1536-byte track/personal budgets are independent.
func TestMemoryExtensionStandingBudgetStated(t *testing.T) {
	ext := budgetEntries(memoryExtensionIDPrefix+"qa-", 20, 500) // 10000 bytes
	for _, c := range []struct {
		stated, kept int
	}{
		{0, 8},    // 4096: 8 of 500
		{1000, 2}, // 1000: 2
		{6144, 8},
		{8192, 8},
		{20000, 8},
	} {
		b := memoryExtensionBatch{StandingBytes: c.stated}
		f := standingMain
		f.ExtensionStanding = b.standingBudget(memoryapp.StandingDefault)
		a := assembleEntries(ext, f, knownGeneral)
		if got, want := entryIDList(a.Entries), budgetIDs(memoryExtensionIDPrefix+"qa-", 20-c.kept, 20); !slices.Equal(got, want) {
			t.Errorf("stated %d: %v, want %v", c.stated, got, want)
		}
	}
}

func TestMemoryHandOffBudgetsApart(t *testing.T) {
	ext := budgetEntries(memoryExtensionIDPrefix+"qa-", 3, 600)
	ledger := budgetEntries("entry-qa-", 3, 600)
	f := assembleFor{Role: memoryapp.RoleHandOff, Query: "qa alpha beta"}
	a := assembleEntries(append(ext, ledger...), f, knownGeneral)
	want := append(budgetIDs(memoryExtensionIDPrefix+"qa-", 1, 3), budgetIDs("entry-qa-", 1, 3)...)
	if got := entryIDList(a.Entries); !slices.Equal(got, want) {
		t.Errorf("hand-off = %v, want %v", got, want)
	}
}

// The largest stated budget reaches the assembler through merged sources and standingOnly.
func TestMemoryExtensionStandingBytesCarried(t *testing.T) {
	page := func(n int) wire.MemoryEntriesResult {
		return wire.MemoryEntriesResult{Tagged: true, StandingBytes: n,
			Entries: []wire.MemoryEntry{{ID: "qa-" + strconv.Itoa(n), Text: "qa: entry", Status: "active", Standing: true}}}
	}
	if got := memoryExtensionBatchOf([]wire.MemoryEntriesResult{page(2048), page(0), page(6144)}).StandingBytes; got != 6144 {
		t.Errorf("pages' standing_bytes = %d, want 6144", got)
	}
	b, failed := memoryExtensionMerge([]extmgr.MemorySourceRead{
		{Name: "qa-one", Pages: []wire.MemoryEntriesResult{page(1000)}},
		{Name: "qa-two", Pages: []wire.MemoryEntriesResult{page(5000)}},
	})
	if failed || b.StandingBytes != 5000 {
		t.Errorf("merged standing_bytes = %d (failed %v), want 5000", b.StandingBytes, failed)
	}
	if got := b.standingOnly().StandingBytes; got != 5000 {
		t.Errorf("standingOnly kept %d", got)
	}
}

// The unstated-place tail is part of the line for budgeting: a whole entry that no longer fits is skipped, never cut.
func TestMemoryProvenanceTailSpendsBudget(t *testing.T) {
	where := &proto.AssistantEntryWhere{Mode: proto.AssistantEntryApplicabilityUnstated,
		Places: []proto.AssistantEntryPlace{{Kind: proto.AssistantEntryPlaceProject, ID: "qa-a", Name: "QA Origin"}}}
	entries := []proto.AssistantEntry{{ID: "memory-extension:qa-tail", Text: "qa body", Where: where,
		Scope: proto.AssistantEntryScope{Executor: "any", Personal: true}}}
	f := standingMain
	f.MemoryCheck, f.MemoryMain, f.MemoryRole, f.MemoryLang = true, true, "main", "en"
	f.MemoryPlace = memoryapp.CurrentPlace(memoryapp.SystemPersona, "", "", "qa-main")
	f.ExtensionStanding = 20
	if got := assembleEntries(entries, f, knownGeneral); len(got.Entries) != 0 {
		t.Fatalf("entry over budget was carried: %+v", got.Entries)
	}
	f.ExtensionStanding = 4096
	got := assembleEntries(entries, f, knownGeneral)
	if len(got.Entries) != 1 || !strings.HasSuffix(got.Entries[0].Text, " (from: QA Origin)") {
		t.Fatalf("tail output = %+v", got.Entries)
	}
}
func TestMemoryExtensionStandingDefaultEndToEnd(t *testing.T) {
	ctx := context.Background()
	s, src := memoryExtensionService(t, true)
	var ext []wire.MemoryEntry
	for i := range 9 { // 9 × 450 = 4050 bytes
		ext = append(ext, wire.MemoryEntry{ID: "qa-standing-" + strconv.Itoa(i), Text: "qa: " + strings.Repeat("r", 446), Standing: true})
	}
	src.batch = memoryExtensionBatch{Entries: qaSourceEntries(ext...), Tagged: true}
	s.memoryEntries = &memEntrySource{entries: []proto.AssistantEntry{entryQAPlain, entryQAMain}}
	a, err := s.standingMemory(ctx, "qa-main")
	if err != nil {
		t.Fatal(err)
	}
	got := entryIDList(a.Entries)
	for _, e := range ext {
		if !slices.Contains(got, memoryExtensionIDPrefix+e.ID) {
			t.Errorf("standing = %v, missing %s", got, e.ID)
		}
	}
	if !slices.Contains(got, string(entryQAPlain.ID)) || !slices.Contains(got, string(entryQAMain.ID)) {
		t.Errorf("standing = %v, missing the ledger's entries", got)
	}
	// The snapshot's section carries them all as well (assembleExtension).
	b := src.batch.standingOnly()
	if n := len(s.assembleExtension(ctx, s.assembleForConversation(ctx, "qa-main", memoryapp.RoleStanding), b).Entries); n != len(ext) {
		t.Errorf("standing section carries %d of %d", n, len(ext))
	}
}
