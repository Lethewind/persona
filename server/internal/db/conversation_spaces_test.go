package db

import (
	"context"
	"encoding/json"
	"maps"
	"testing"
	"time"
)

// The conversations' spaces (#10941): each noted once a computer, the health space's for good; read by session id on
// whichever computer noted it, the health space's when any did; and the records of deleted conversations read many
// at once.
func TestConversationSpaces(t *testing.T) {
	d, ctx := open(t), context.Background()
	note := func(rows ...ConversationSpace) {
		t.Helper()
		if err := d.NoteConversationSpaces(ctx, rows); err != nil {
			t.Fatal(err)
		}
	}
	note(ConversationSpace{"server", "chat", ""}, ConversationSpace{"server", "h0", "health"},
		ConversationSpace{"server", "twice", ""}, ConversationSpace{"server", "twice", "health"},
		ConversationSpace{"laptop", "moved", ""}, ConversationSpace{"server", "moved", "health"})
	// Noted again: what is noted stays, and only a move into the health space is taken.
	note(ConversationSpace{"server", "chat", "health"}, ConversationSpace{"server", "h0", ""})
	note(ConversationSpace{"server", "chat", ""})
	got, err := d.ConversationSpaces(ctx, []string{"chat", "h0", "twice", "moved", "never"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"chat": "health", "h0": "health", "twice": "health", "moved": "health"}
	if !maps.Equal(got, want) {
		t.Fatalf("spaces = %v, want %v", got, want)
	}
	note(ConversationSpace{"server", "plain", ""})
	if got, err := d.ConversationSpaces(ctx, []string{"plain"}); err != nil || !maps.Equal(got, map[string]string{"plain": ""}) {
		t.Fatalf("plain = %v, %v", got, err)
	}
	// Any space other than the assistant's own stays once noted, and one noted in the assistant's own moves to it; in
	// one call the first such space named wins (the manager puts the strictest first).
	note(ConversationSpace{"server", "spaced", ""}, ConversationSpace{"server", "two", "qa-private"}, ConversationSpace{"server", "two", "qa-open"},
		ConversationSpace{"server", "two", ""})
	note(ConversationSpace{"server", "spaced", "qa-open"})
	note(ConversationSpace{"server", "spaced", "health"}, ConversationSpace{"server", "two", ""})
	if got, err := d.ConversationSpaces(ctx, []string{"spaced", "two"}); err != nil ||
		!maps.Equal(got, map[string]string{"spaced": "qa-open", "two": "qa-private"}) {
		t.Fatalf("other spaces = %v, %v", got, err)
	}
	if got, err := d.ConversationSpaces(ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("none asked = %v, %v", got, err)
	}

	if got, err := d.ConversationDeletions(ctx, "server", []string{"a"}); err != nil || len(got) != 0 {
		t.Fatalf("no ledger yet: %v, %v", got, err)
	}
	for _, id := range []string{"a", "b"} {
		raw, _ := json.Marshal(map[string]string{"machine_id": "server", "session_id": id, "space": "health"})
		if err := d.PutConversationDeletion(ctx, "server", id, raw); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := json.Marshal(map[string]string{"machine_id": "laptop", "session_id": "c"})
	if err := d.PutConversationDeletion(ctx, "laptop", "c", raw); err != nil {
		t.Fatal(err)
	}
	dels, err := d.ConversationDeletions(ctx, "server", []string{"a", "b", "c", "none"})
	if err != nil {
		t.Fatal(err)
	}
	if len(dels) != 2 || dels["a"] == nil || dels["b"] == nil {
		t.Fatalf("deletions = %v", dels)
	}
	for id, raw := range dels {
		one, found, err := d.ConversationDeletion(ctx, "server", id)
		if err != nil || !found || string(one) != string(raw) {
			t.Errorf("%s: batch %s, one by one %s (%v, %v)", id, raw, one, found, err)
		}
	}
}

// The exact (machine, session) read keeps two computers' same-named sessions apart: a hidden note on one machine must
// not answer for the visible note on the other, and an empty (assistant's own) note is still a present row.
func TestConversationSpacesByRefs(t *testing.T) {
	d, ctx := open(t), context.Background()
	if err := d.NoteConversationSpaces(ctx, []ConversationSpace{
		{MachineID: "server", SessionID: "shared", Space: ""},
		{MachineID: "box", SessionID: "shared", Space: "health"},
		{MachineID: "server", SessionID: "hidden", Space: "health"},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := d.ConversationSpacesByRefs(ctx, [][2]string{
		{"server", "shared"},
		{"box", "shared"},
		{"server", "hidden"},
		{"server", "missing"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[[2]string]string{
		{"server", "shared"}: "",
		{"box", "shared"}:    "health",
		{"server", "hidden"}: "health",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("spaces by refs = %v, want %v", got, want)
	}
	if got, err := d.ConversationSpacesByRefs(ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("no refs = %v, %v", got, err)
	}
}

// The retention catalog carries the newest durable activity and generation for each registered Space chat, and a
// lookup by id or prefix also finds a history row whose space note is missing.
func TestSpaceConversationCatalogAndRegistrationLookup(t *testing.T) {
	d, ctx := open(t), context.Background()
	if err := d.NoteConversationSpaces(ctx, []ConversationSpace{
		{MachineID: "server", SessionID: "space-new", Space: "qa"},
		{MachineID: "server", SessionID: "space-old", Space: "qa"},
		{MachineID: "server", SessionID: "space-main", Space: ""},
		{MachineID: "laptop", SessionID: "space-other", Space: "other"},
	}); err != nil {
		t.Fatal(err)
	}
	newAt := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	oldAt := newAt.Add(-48 * time.Hour)
	for _, row := range []struct {
		machine, id, history string
		revision             int64
		at                   time.Time
	}{
		{"server", "space-new", "generation-new", 11, newAt},
		{"server", "space-old", "generation-old", 22, oldAt},
		{"server", "history-only", "generation-history", 33, oldAt},
	} {
		if _, err := d.pool.Exec(ctx, `INSERT INTO conversation_histories
			(machine_id, session_id, history, revision, updated_at) VALUES ($1,$2,$3,$4,$5)`,
			row.machine, row.id, row.history, row.revision, row.at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.pool.Exec(ctx, `UPDATE assistant_conversation_spaces SET noted_at=$1
		WHERE session_id IN ('space-new','space-old','space-main','space-other')`, oldAt.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	rows, err := d.SpaceConversations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("space catalog has %d rows, want 3: %+v", len(rows), rows)
	}
	byID := map[string]SpaceConversation{}
	for _, row := range rows {
		byID[row.SessionID] = row
	}
	if _, ok := byID["space-main"]; ok {
		t.Fatal("the assistant's own conversation is not a Space retention row")
	}
	if got := byID["space-new"]; !got.HasHistory || got.History != "generation-new" || got.Revision != 11 || !got.Activity.Equal(newAt) {
		t.Fatalf("new row = %+v", got)
	}
	if got := byID["space-old"]; got.Space != "qa" || !got.Activity.Equal(oldAt) {
		t.Fatalf("old row = %+v", got)
	}

	found, err := d.ConversationRegistrations(ctx, "space-ne")
	if err != nil || len(found) != 1 || found[0].SessionID != "space-new" {
		t.Fatalf("prefix lookup = %+v, %v", found, err)
	}
	found, err = d.ConversationRegistrations(ctx, "space-main")
	if err != nil || len(found) != 1 || found[0].Space != "" {
		t.Fatalf("explicit main-space registration = %+v, %v", found, err)
	}
	found, err = d.ConversationRegistrations(ctx, "history-only")
	if err != nil || len(found) != 0 {
		t.Fatalf("history without a space note must fail closed: %+v, %v", found, err)
	}
	found, err = d.ConversationRegistrations(ctx, "missing")
	if err != nil || len(found) != 0 {
		t.Fatalf("missing lookup = %+v, %v", found, err)
	}
}

func TestConversationRegistrationsAggregateSpaceAcrossMachines(t *testing.T) {
	d, ctx := open(t), context.Background()
	if err := d.NoteConversationSpaces(ctx, []ConversationSpace{
		{MachineID: "server", SessionID: "shared-chat", Space: ""},
		{MachineID: "laptop", SessionID: "shared-chat", Space: "health"},
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := d.ConversationRegistrations(ctx, "shared-chat")
	if err != nil || len(rows) != 2 {
		t.Fatalf("registrations = %+v, %v", rows, err)
	}
	for _, row := range rows {
		if row.Space != "health" {
			t.Fatalf("%s row space = %q, want the session-wide health space: %+v", row.MachineID, row.Space, row)
		}
	}
	raw, _ := json.Marshal(map[string]string{"machine_id": "laptop", "session_id": "shared-chat"})
	if err := d.PutConversationDeletion(ctx, "laptop", "shared-chat", raw); err != nil {
		t.Fatal(err)
	}
	catalog, err := d.SpaceConversations(ctx)
	if err != nil || len(catalog) != 1 || !catalog[0].Deleted {
		t.Fatalf("alias deletion/dedupe: %+v, %v", catalog, err)
	}
}

// The registry (#13104): empty on a new database (the manager supplies the built-in health space), and a row reads
// back with its kind and default categories; kinds, templates and categories are the manager's to check.
func TestTracksRegistry(t *testing.T) {
	d, ctx := open(t), context.Background()
	if list, err := d.Tracks(ctx); err != nil || len(list) != 0 {
		t.Fatalf("a new registry = %+v, %v; want empty", list, err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO assistant_tracks (slug, title, default_categories) VALUES ('qa-finance', 'QA', '{finance}'),
		('qa-later', '', '{someday}')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.pool.Exec(context.Background(), `DELETE FROM assistant_tracks`) })
	list, err := d.Tracks(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("tracks = %+v, %v", list, err)
	}
	if s := list[0]; s.Slug != "qa-finance" || s.Kind != "space" || s.Title != "QA" || s.Template != "space" || s.DirName != "" ||
		s.Builtin || s.ArchivedAt != nil || len(s.DefaultCategories) != 1 || s.DefaultCategories[0] != "finance" {
		t.Fatalf("qa-finance = %+v", s)
	}
}
