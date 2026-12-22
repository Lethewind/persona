package memoryapp

import (
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"strconv"
	"strings"
	"testing"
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

var standingMain = NewAssembly(Scene{}, RoleStanding, "").WithSource("", true, nil, false)

func knownGeneral(proto.AssistantEntry) sceneuse.InfoUse { return sceneuse.InfoUse{Known: true} }
func testUsage(info sceneuse.InfoUse, sc sceneuse.Scene) sceneuse.UsageRule {
	return sceneuse.BaseUsage(info, sc, nil)
}

type selectionTestResult struct {
	Entries   []proto.AssistantEntry
	Sensitive []string
}

func selectTestEntries(entries []proto.AssistantEntry, f Assembly, info func(proto.AssistantEntry) sceneuse.InfoUse) selectionTestResult {
	entries, sensitive := SelectEntries(entries, f, info, testUsage)
	return selectionTestResult{entries, sensitive}
}
func TestMemoryStandingBudgetsApart(t *testing.T) {
	ext := budgetEntries(ExtensionEntryIDPrefix+"qa-", 8, 500) // 4000 bytes: all fit the extension's 4096
	ledger := budgetEntries("entry-qa-", 3, 600)               // 1800 bytes: the newest two fit the ledger's 1536
	// The assembler's order (memorySources): the extension's, then the ledger's, so the ledger's are spent first.
	a := selectTestEntries(append(slices.Clone(ext), ledger...), standingMain, knownGeneral)
	want := append(budgetIDs(ExtensionEntryIDPrefix+"qa-", 0, 8), budgetIDs("entry-qa-", 1, 3)...)
	if got := EntryIDs(a.Entries); !slices.Equal(got, want) {
		t.Errorf("standing = %v, want %v", got, want)
	}
	// The other way round: the extension's spent first leave the ledger's budget whole.
	a = selectTestEntries(append(slices.Clone(ledger), ext...), standingMain, knownGeneral)
	want = append(budgetIDs("entry-qa-", 1, 3), budgetIDs(ExtensionEntryIDPrefix+"qa-", 0, 8)...)
	if got := EntryIDs(a.Entries); !slices.Equal(got, want) {
		t.Errorf("standing, the ledger's oldest = %v, want %v", got, want)
	}
	// An extension entry from elsewhere (personal, general) spends the same extension budget, not the ledger's personal one.
	elsewhere := func(e proto.AssistantEntry) sceneuse.InfoUse {
		if strings.HasPrefix(string(e.ID), ExtensionEntryIDPrefix) {
			return sceneuse.InfoUse{Known: true, SourceTrack: "qa-plain"}
		}
		return sceneuse.InfoUse{Known: true}
	}
	extElsewhere := budgetEntries(ExtensionEntryIDPrefix+"qa-", 8, 500)
	for i := range extElsewhere {
		extElsewhere[i].Scope.Personal = true
	}
	a = selectTestEntries(append(extElsewhere, ledger...), standingMain, elsewhere)
	want = append(budgetIDs(ExtensionEntryIDPrefix+"qa-", 0, 8), budgetIDs("entry-qa-", 1, 3)...)
	if got := EntryIDs(a.Entries); !slices.Equal(got, want) {
		t.Errorf("standing, the extension's from elsewhere = %v, want %v", got, want)
	}
}

// Past the budget, newest/most important first; an entry that does not fit leaves room for a smaller older one.
func TestMemoryExtensionStandingOverBudget(t *testing.T) {
	small := proto.AssistantEntry{ID: proto.AssistantEntryID(ExtensionEntryIDPrefix + "qa-small"), Text: strings.Repeat("s", 90)}
	entries := append([]proto.AssistantEntry{small}, budgetEntries(ExtensionEntryIDPrefix+"qa-", 10, 500)...)
	a := selectTestEntries(entries, standingMain, knownGeneral)
	// Newest first: qa-9 … qa-2 take 4000 bytes, qa-1 and qa-0 do not fit the 96 left, qa-small does.
	want := append([]string{string(small.ID)}, budgetIDs(ExtensionEntryIDPrefix+"qa-", 2, 10)...)
	if got := EntryIDs(a.Entries); !slices.Equal(got, want) {
		t.Errorf("over the default budget = %v, want %v", got, want)
	}
}

// A stated budget holds up to 4096; none or 0 uses the owner default (4096).
