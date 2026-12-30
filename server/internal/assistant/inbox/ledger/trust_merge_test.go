package ledger

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func trustMergeItem(id, source string, trusted *bool, body string) *record.InboxItem {
	return &record.InboxItem{
		ID: id, Source: source, Kind: "bot_handoff", Tier: record.TierAction,
		Context: body, StartedAt: time.Now(), SourceTrusted: trusted,
		Connector: &assistantwire.InboxConnector{Thread: "chat:1"},
	}
}

// A same-source explicitly-untrusted member downgrades a trusted survivor when its body is merged; Undo does not
// restore trust because the merged text remains, and the marker survives a save/reload.
func TestMergeSameSourceUntrustedMemberDowngrades(t *testing.T) {
	now := time.Now()
	st := newRowStore()
	b, _ := newBook(t, st)
	sv := trustMergeItem("feishu", "larkcli", ptr(true), "trusted thread")
	mem := trustMergeItem("plugin", "larkcli", ptr(false), "plugin body")
	b.mu.Lock()
	b.items[sv.ID] = sv
	b.items[mem.ID] = mem
	if _, took := b.MergeKeeping([]*record.InboxItem{sv, mem}, now, sv); len(took) != 1 {
		b.mu.Unlock()
		t.Fatalf("took=%d, want 1", len(took))
	}
	b.mu.Unlock()

	if sv.SourceTrusted == nil || *sv.SourceTrusted {
		t.Fatalf("survivor marker = %v, want false after same-source untrusted merge", sv.SourceTrusted)
	}

	b.mu.Lock()
	b.Unmerge(sv, now)
	b.mu.Unlock()
	if sv.SourceTrusted == nil || *sv.SourceTrusted {
		t.Fatalf("marker must stay false after Undo: %v", sv.SourceTrusted)
	}
	if sv.Context == "" || !strings.Contains(sv.Context, "plugin body") {
		t.Fatalf("Undo kept the merged body on the survivor: %q", sv.Context)
	}

	raw, err := json.Marshal(sv)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutInboxItem(context.Background(), sv.ID, raw, now, nil); err != nil {
		t.Fatal(err)
	}
	loaded, _ := newBook(t, st)
	if err := loaded.Ready(context.Background()); err != nil {
		t.Fatal(err)
	}
	loaded.mu.Lock()
	defer loaded.mu.Unlock()
	got := loaded.items[sv.ID]
	if got == nil || got.SourceTrusted == nil || *got.SourceTrusted {
		t.Fatalf("reloaded marker = %v, want false", got)
	}
}

// A member merged while trusted but later written back untrusted downgrades the survivor on FollowMerged.
func TestFollowMergedDowngradesAfterMemberWriteBack(t *testing.T) {
	now := time.Now()
	b, _ := newBook(t, newRowStore())
	sv := trustMergeItem("feishu", "larkcli", ptr(true), "main")
	mem := trustMergeItem("plugin", "larkcli", ptr(false), "follow body")
	mem.MergedInto = sv.ID
	mem.UpdatedAt = now.Add(time.Minute)
	b.mu.Lock()
	b.items[sv.ID] = sv
	b.items[mem.ID] = mem
	changed := b.FollowMerged([]*record.InboxItem{mem}, now)
	b.mu.Unlock()

	if sv.SourceTrusted == nil || *sv.SourceTrusted {
		t.Fatalf("FollowMerged marker = %v, want false", sv.SourceTrusted)
	}
	if !containsItem(b.originalRows(changed), sv) {
		t.Fatalf("FollowMerged changed=%+v, want survivor included", changed)
	}
}

// Other source names keep a trusted survivor's marker even when the member is untrusted.
func TestMergeOtherSourceMemberDoesNotDowngrade(t *testing.T) {
	now := time.Now()
	b, _ := newBook(t, newRowStore())
	sv := trustMergeItem("feishu", "larkcli", ptr(true), "main")
	mem := trustMergeItem("github-pr", "github", ptr(false), "github body")
	b.mu.Lock()
	b.items[sv.ID] = sv
	b.items[mem.ID] = mem
	b.MergeKeeping([]*record.InboxItem{sv, mem}, now, sv)
	b.mu.Unlock()
	if sv.SourceTrusted == nil || !*sv.SourceTrusted {
		t.Fatalf("other-source merge must not downgrade: %v", sv.SourceTrusted)
	}
}

// A legacy row that Stored backfills to trusted (the built-in Lark connector with its block) does not downgrade.
func TestMergeBackfilledLegacyMemberDoesNotDowngrade(t *testing.T) {
	now := time.Now()
	b, _ := newBook(t, newRowStore())
	sv := trustMergeItem("feishu", "larkcli", ptr(true), "main")
	mem := trustMergeItem("legacy", "larkcli", nil, "legacy body")
	b.mu.Lock()
	b.Stored(mem) // the single legacy load path
	b.items[sv.ID] = sv
	b.items[mem.ID] = mem
	b.MergeKeeping([]*record.InboxItem{sv, mem}, now, sv)
	b.mu.Unlock()
	if mem.SourceTrusted == nil || !*mem.SourceTrusted {
		t.Fatalf("backfill must mark the legacy Lark connector row trusted: %v", mem.SourceTrusted)
	}
	if sv.SourceTrusted == nil || !*sv.SourceTrusted {
		t.Fatalf("backfilled legacy member must not downgrade: %v", sv.SourceTrusted)
	}
}

// A same-source row that no backfill recognizes (plugin grouping without a connector block) stays nil and is treated
// as untrusted once its body merges into a trusted survivor.
func TestMergeUnbackfillableNilMemberDowngrades(t *testing.T) {
	now := time.Now()
	b, _ := newBook(t, newRowStore())
	sv := trustMergeItem("feishu", "larkcli", ptr(true), "main")
	mem := trustMergeItem("plugin", "larkcli", nil, "plugin body")
	mem.Connector = nil
	b.mu.Lock()
	b.Stored(mem) // must leave the marker nil: there is no connector block to recognize
	b.items[sv.ID] = sv
	b.items[mem.ID] = mem
	if mem.SourceTrusted != nil {
		b.mu.Unlock()
		t.Fatalf("an unrecognized legacy row must not be backfilled: %v", mem.SourceTrusted)
	}
	b.MergeKeeping([]*record.InboxItem{sv, mem}, now, sv)
	b.mu.Unlock()
	if sv.SourceTrusted == nil || *sv.SourceTrusted {
		t.Fatalf("unbackfillable same-source member must downgrade: %v", sv.SourceTrusted)
	}
}

// Equal bodies still merge the member's trust decision. A later survivor-only context refresh re-appends the member
// body via ReplaceContextKeepingMergedMembers, so the survivor must already be untrusted.
func TestMergeSameBodyUntrustedMemberDowngradesBeforeContextRefresh(t *testing.T) {
	now := time.Now()
	b, _ := newBook(t, newRowStore())
	sv := trustMergeItem("feishu", "larkcli", ptr(true), "same body")
	mem := trustMergeItem("plugin", "larkcli", ptr(false), "same body")
	b.mu.Lock()
	b.items[sv.ID] = sv
	b.items[mem.ID] = mem
	b.MergeKeeping([]*record.InboxItem{sv, mem}, now, sv)
	b.ReplaceContextKeepingMergedMembers(sv, "refreshed main text")
	b.mu.Unlock()
	if sv.FromTrustedSource() {
		t.Fatalf("survivor stayed trusted after equal-body untrusted merge: %q", sv.Context)
	}
	if !strings.Contains(sv.Context, "same body") || !strings.Contains(sv.Context, "refreshed main text") {
		t.Fatalf("refresh must keep the merged member body: %q", sv.Context)
	}
}

// FollowMerged applies the same trust decision when the member body equals the survivor's current body.
func TestFollowMergedSameBodyUntrustedMemberDowngrades(t *testing.T) {
	now := time.Now()
	b, _ := newBook(t, newRowStore())
	sv := trustMergeItem("feishu", "larkcli", ptr(true), "same body")
	mem := trustMergeItem("plugin", "larkcli", ptr(false), "same body")
	mem.MergedInto = sv.ID
	mem.UpdatedAt = now.Add(time.Minute)
	b.mu.Lock()
	b.items[sv.ID] = sv
	b.items[mem.ID] = mem
	b.FollowMerged([]*record.InboxItem{mem}, now)
	b.mu.Unlock()
	if sv.FromTrustedSource() {
		t.Fatalf("FollowMerged stayed trusted on equal body: %q", sv.Context)
	}
}
