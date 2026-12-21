//go:build !assistant_shard || assistant_tools_prompts

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// rulebookCall is an extension's managed call as the extension manager relays it.
func rulebookCall(t *testing.T, s *Service, ctx context.Context, method string, params any, out any) error {
	t.Helper()
	raw, _ := json.Marshal(params)
	res, ok, err := s.rulebooks().Request(ctx, method, raw)
	if !ok {
		t.Fatalf("%s not answered", method)
	}
	if err != nil {
		return err
	}
	b, err := rpc.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return json.Unmarshal(b, out)
}

func TestRulebookWriteWithdrawAndRead(t *testing.T) {
	database := todoTestDB(t)
	e := newTodoEnv(t, database)
	ctx := context.Background()
	e.f.setSessions("box", proto.Session{SessionID: "main-example", Assistant: true}, proto.Session{SessionID: "side-example", Assistant: true})
	if _, err := e.s.updateSettings(ctx, func(v *Settings) error {
		v.Main = "main-example"
		v.Rulebooks = []assistantwire.RulebookConfig{exampleRulebook()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h := &entriesHub{Hub: e.f}
	e.s.hub = h
	agent := assistantwire.WithEntriesWriter(ctx, "example-extension", false)
	owner := assistantwire.WithEntriesWriter(ctx, "example-extension", true)
	rule := func(key, text string) proto.AssistantEntry {
		// The extension claims the owner's trust; the hub decides it.
		return proto.AssistantEntry{Type: "rule", Text: text, By: "user", Trust: "user_verbatim",
			Rule: &proto.AssistantEntryRule{Rulebook: "example-book", Key: key, Group: "style"}}
	}

	var list assistantwire.RulebooksListResult
	if err := rulebookCall(t, e.s, ctx, assistantwire.MethodAssistantRulebooksList, map[string]any{}, &list); err != nil || len(list.Rulebooks) != 1 || list.Rulebooks[0].Slug != "example-book" {
		t.Fatalf("list: %+v %v", list, err)
	}

	// Only rules of a rulebook the owner set up.
	var w assistantwire.EntriesWriteResult
	fact := rule("fact.key", "A fact.")
	fact.Type = "fact"
	for name, entry := range map[string]proto.AssistantEntry{"fact": fact, "unknown rulebook": func() proto.AssistantEntry {
		r := rule("x.key", "x")
		r.Rule.Rulebook = "not-set-up"
		return r
	}()} {
		if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: entry, CallerSession: "box/main-example"}, &w); rpcCode(err) != "permission_denied" {
			t.Errorf("%s: %v", name, err)
		}
	}
	// No writer role and no owner token: refused. No extension at all: refused.
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: rule("reply.tone", "Be brief."), CallerSession: "side-example"}, &w); rpcCode(err) != "permission_denied" {
		t.Fatalf("side chat: %v", err)
	}
	if err := rulebookCall(t, e.s, ctx, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: rule("reply.tone", "Be brief."), CallerSession: "main-example"}, &w); rpcCode(err) != "permission_denied" {
		t.Fatalf("no extension: %v", err)
	}

	// The main conversation's write is the extension's, never the owner's.
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: rule("reply.tone", "Be brief."), CallerSession: "box/main-example", IdempotencyKey: "k1"}, &w); err != nil {
		t.Fatal(err)
	}
	if w.Entry.Source.Session != "box/main-example" { // the conversation whose writer role the hub checked
		t.Fatalf("writer conversation not kept: %+v", w.Entry.Source)
	}
	if w.Entry.By != "enkeep" || w.Entry.Trust != "agent" || string(w.ID) != string(w.Entry.ID) || w.HeadID != w.ID || !slices.Contains(w.Entry.Tag, "rulebook:example-book") {
		t.Fatalf("agent write: %+v", w)
	}
	first := w
	var dup assistantwire.EntriesWriteResult
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: rule("reply.tone", "Be brief."), CallerSession: "main-example", IdempotencyKey: "k1"}, &dup); err != nil || !dup.Deduplicated || dup.ID != first.ID {
		t.Fatalf("idempotent replay: %+v %v", dup, err)
	}
	// A second active entry for the key: conflict naming it.
	err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: rule("reply.tone", "Be very brief."), CallerSession: "main-example"}, &w)
	var re *rpc.Error
	var conflict assistantwire.EntriesConflict
	if !errors.As(err, &re) || re.Code != "conflict" || json.Unmarshal(re.Data, &conflict) != nil || conflict.ExistingID != first.ID || conflict.CurrentHeadID != first.ID {
		t.Fatalf("key conflict: %v", err)
	}

	// The owner's write on the app screen supersedes it and is the owner's own.
	next := rule("reply.tone", "Be brief and kind.")
	next.Supersedes = string(first.ID)
	if err := rulebookCall(t, e.s, owner, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: next, ExpectedHeadID: first.ID}, &w); err != nil {
		t.Fatal(err)
	}
	if w.Entry.By != "user" || w.Entry.Trust != "user_verbatim" || w.Entry.Source.UI != "example-extension" || w.Entry.Quote != "Be brief and kind." {
		t.Fatalf("owner write: %+v", w.Entry)
	}
	head := w.ID
	// A writer that read the old head gets the new one.
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: rule("reply.length", "x"), CallerSession: "main-example", ExpectedHeadID: first.ID}, &w); rpcCode(err) != "conflict" {
		t.Fatalf("stale head: %v", err)
	}

	// Withdraw: only a managed rule, with its writer; the event names the rulebook.
	var wd assistantwire.EntriesWithdrawResult
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWithdraw, assistantwire.EntriesWithdrawParams{ID: head, Status: "superseded", Reason: "No longer needed.", CallerSession: "main-example", ExpectedHeadID: head}, &wd); err != nil {
		t.Fatal(err)
	}
	if wd.Entry.Supersedes != string(head) || wd.Entry.Status != "superseded" || wd.Entry.Rule.SupersedeNote != "No longer needed." || wd.Entry.By != "enkeep" {
		t.Fatalf("withdraw: %+v", wd.Entry)
	}
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWithdraw, assistantwire.EntriesWithdrawParams{ID: head, Status: "wrong", Reason: "again", CallerSession: "main-example"}, &wd); rpcCode(err) != "conflict" {
		t.Fatalf("withdrawing twice: %v", err)
	}
	other := proto.AssistantEntry{ID: "entry-plain-rule", Type: "rule", Text: "An unmanaged rule.", Scope: proto.AssistantEntryScope{Executor: "system"}, By: "agent", Trust: "agent", Status: "active"}
	if _, err := database.AppendAssistantEntry(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWithdraw, assistantwire.EntriesWithdrawParams{ID: assistantwire.LedgerEntryID(other.ID), Status: "wrong", Reason: "x", CallerSession: "main-example"}, &wd); rpcCode(err) != "permission_denied" {
		t.Fatalf("unmanaged rule withdrawn: %v", err)
	}
	var statuses []string
	for _, ev := range h.events {
		if ev.Rulebook != "example-book" {
			t.Fatalf("event without its rulebook: %+v", ev)
		}
		statuses = append(statuses, ev.Status)
	}
	if !slices.Equal(statuses, []string{"active", "active", "superseded"}) {
		t.Fatalf("events: %v", statuses)
	}

	// rulebook_read: the main conversation reads the active rules and, on request, the history.
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: rule("reply.length", "Keep replies short."), CallerSession: "main-example"}, &w); err != nil {
		t.Fatal(err)
	}
	read := func(args string) string {
		t.Helper()
		out, err := e.s.rulebooks().ToolRead(ctx, "box", "main-example", json.RawMessage(args), time.Now())
		if err != nil {
			t.Fatalf("%s: %v", args, err)
		}
		return out
	}
	if out := read(`{}`); !strings.Contains(out, "- Keep replies short.") || strings.Contains(out, "Be brief") {
		t.Fatalf("markdown:\n%s", out)
	}
	if out := read(`{"rulebook":"example-book","include_history":true}`); !strings.Contains(out, "[superseded] Be brief and kind.") {
		t.Fatalf("history:\n%s", out)
	}
	var asEntries struct {
		Entries []proto.AssistantEntry `json:"entries"`
	}
	if err := json.Unmarshal([]byte(read(`{"format":"entries","query":"SHORT"}`)), &asEntries); err != nil || len(asEntries.Entries) != 1 || string(asEntries.Entries[0].ID) != string(w.ID) {
		t.Fatalf("entries: %+v %v", asEntries, err)
	}
	if out := read(`{"entry_id":"` + string(w.ID) + `"}`); !strings.Contains(out, `"key":"reply.length"`) {
		t.Fatalf("entry: %s", out)
	}
	if _, err := e.s.rulebooks().ToolRead(ctx, "box", "main-example", json.RawMessage(`{"entry_id":"entry-plain-rule"}`), time.Now()); err == nil {
		t.Fatal("rulebook_read returned an unmanaged entry")
	}
	if _, err := e.s.rulebooks().ToolRead(ctx, "box", "main-example", json.RawMessage(`{"rulebook":"not-set-up"}`), time.Now()); err == nil {
		t.Fatal("an unknown rulebook was read")
	}
}

func TestRulebookWriteStrictUnknownFields(t *testing.T) {
	database := todoTestDB(t)
	e := newTodoEnv(t, database)
	ctx := context.Background()
	e.f.setSessions("box", proto.Session{SessionID: "main-example", Assistant: true})
	if _, err := e.s.updateSettings(ctx, func(v *Settings) error {
		v.Main = "main-example"
		v.Rulebooks = []assistantwire.RulebookConfig{exampleRulebook()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.s.hub = &entriesHub{Hub: e.f}
	agent := assistantwire.WithEntriesWriter(ctx, "example-extension", false)
	const method = assistantwire.MethodAssistantEntriesWrite

	// The envelope and the entry each keep their strict write boundary. These
	// calls fail during decoding, before permission checks or ledger writes.
	for name, raw := range map[string]string{
		"envelope":    `{"entry":{"type":"rule","text":"Be brief.","rule":{"rulebook":"example-book","key":"reply.tone","group":"style"}},"caller_session":"main-example","bogus":true}`,
		"entry":       `{"entry":{"type":"rule","text":"Be brief.","rule":{"rulebook":"example-book","key":"reply.tone","group":"style"},"bogus":true},"caller_session":"main-example"}`,
		"nested rule": `{"entry":{"type":"rule","text":"Be brief.","rule":{"rulebook":"example-book","key":"reply.tone","group":"style","bogus":true}},"caller_session":"main-example"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, ok, err := e.s.rulebooks().Request(agent, method, json.RawMessage(raw)); !ok || rpcCode(err) != bus.CodeInvalidParams {
				t.Fatalf("handled=%v code=%q err=%v", ok, rpcCode(err), err)
			}
		})
	}

	// A well-formed raw entry still crosses the same strict decoder and lands.
	valid := `{"entry":{"type":"rule","text":"Be brief.","by":"user","trust":"user_verbatim","expires_at":null,"rule":{"rulebook":"example-book","key":"reply.tone","group":"style"}},"caller_session":"main-example","idempotency_key":"strict-valid"}`
	if _, ok, err := e.s.rulebooks().Request(agent, method, json.RawMessage(valid)); !ok || err != nil {
		t.Fatalf("valid entry rejected: handled=%v err=%v", ok, err)
	}
	page, err := database.ListAssistantEntries(ctx, proto.AssistantEntriesParams{Limit: 50}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 1 {
		t.Fatalf("the rejected calls wrote entries: got %d entries, want 1", len(page.Entries))
	}
}

// TestFactbookRPCWiring is the root-package seam test for the factbooks component: the dispatch in
// rulebooks/rulebooks_rpc.go, the factbookHost adapter and the real db transaction must work end to end through
// the same rulebookCall boundary the extension manager uses. The full authorization matrix is unit-tested in
// internal/assistant/factbooks with a fake Host, and the transaction semantics in internal/db.
func TestFactbookRPCWiring(t *testing.T) {
	database := todoTestDB(t)
	e := newTodoEnv(t, database)
	ctx := context.Background()
	e.f.setSessions("box", proto.Session{SessionID: "main-example", Assistant: true})
	if _, err := e.s.updateSettings(ctx, func(v *Settings) error {
		v.Main = "main-example"
		v.Factbooks = []assistantwire.FactbookConfig{
			{Slug: "example-facts", Title: "Example facts", ExtensionSelfWrite: true},
			{Slug: "closed-facts", Title: "Closed facts"},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h := &entriesHub{Hub: e.f}
	e.s.hub = h
	agent := assistantwire.WithEntriesWriter(ctx, "example-extension", false)

	var list assistantwire.RulebooksListResult
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantRulebooksList, map[string]any{}, &list); err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list.Factbooks) != 2 || list.Factbooks[0].Slug != "example-facts" || !list.Factbooks[0].ExtensionSelfWrite {
		t.Fatalf("factbooks list: %+v", list.Factbooks)
	}

	fact := proto.AssistantEntry{
		Type: "fact", Text: "Career level is synth-level-a.", By: "user", Trust: "user_verbatim",
		Fact: &proto.AssistantFactEntry{Book: "example-facts", Slot: "career.level", Kind: "state", Value: "synth-level-a"},
	}
	var w assistantwire.EntriesWriteResult
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWrite,
		assistantwire.EntriesWriteParams{Entry: fact, CallerSession: "box/main-example", IdempotencyKey: "root-wire-k1"}, &w); err != nil {
		t.Fatalf("fact write through root wiring: %v", err)
	}
	if w.Entry.By != "example-extension" || w.Entry.Trust != "agent" || w.Entry.Source.Session != "box/main-example" {
		t.Fatalf("stamp/session wrong: %+v", w.Entry)
	}
	if !slices.Contains(w.Entry.Tag, "factbook:example-facts") || w.Entry.Fact == nil || w.Entry.Fact.Book != "example-facts" {
		t.Fatalf("stored fact wrong: %+v tag=%v", w.Entry.Fact, w.Entry.Tag)
	}
	last := h.events[len(h.events)-1]
	if last.Factbook != "example-facts" || last.Rulebook != "" || last.Status != "active" {
		t.Fatalf("change event: %+v", last)
	}

	// The policy denials are enforced by the component through the root adapter.
	for name, book := range map[string]string{"closed book": "closed-facts", "unknown book": "not-set-up"} {
		bad := proto.AssistantEntry{Type: "fact", Text: "x", Fact: &proto.AssistantFactEntry{Book: book, Slot: "s"}}
		err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWrite,
			assistantwire.EntriesWriteParams{Entry: bad, IdempotencyKey: "deny-" + name}, &w)
		if rpcCode(err) != "permission_denied" {
			t.Errorf("%s: want permission_denied, got %v", name, err)
		}
	}

	// Withdraw through the same wiring; the real transaction appends the retirement record.
	var wd assistantwire.EntriesWithdrawResult
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWithdraw,
		assistantwire.EntriesWithdrawParams{ID: w.ID, Status: assistantwire.EntryWithdrawSuperseded, Reason: "corrected", IdempotencyKey: "root-wd1"}, &wd); err != nil {
		t.Fatalf("fact withdraw through root wiring: %v", err)
	}
	if wd.Entry.Supersedes != string(w.ID) || wd.Entry.Text != "corrected" || wd.Entry.By != "example-extension" {
		t.Fatalf("withdrawal record: %+v", wd.Entry)
	}
	page, err := e.s.entries().List(ctx, proto.AssistantEntriesParams{Type: "fact", Tag: "factbook:example-facts", Limit: 50}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 2 { // the active write and its withdrawal successor
		t.Fatalf("example-facts entries = %d, want 2", len(page.Entries))
	}
}

// TestFactbookSettingsWiring checks the root persona_settings get/set thin methods delegate to the factbooks
// component while keeping the approval change and the Settings write in the root Service.
func TestFactbookSettingsWiring(t *testing.T) {
	database := todoTestDB(t)
	e := newTodoEnv(t, database)
	ctx := context.Background()
	before, err := e.s.rulebooks().GetFactbooks(ctx)
	if err != nil || !strings.Contains(before, "[]") {
		t.Fatalf("get empty: %q %v", before, err)
	}
	change, err := e.s.setFactbooks(ctx, json.RawMessage(`[{"slug":"book-a","title":"Book A","extension_self_write":true,"allowed_extensions":["ext-a"]}]`))
	if err != nil || change == nil || change.apply == nil {
		t.Fatalf("set change: %+v %v", change, err)
	}
	if _, err := change.apply(ctx); err != nil {
		t.Fatalf("apply: %v", err)
	}
	got := e.s.rulebooks().FactbookConfigs(ctx)
	if len(got) != 1 || got[0].Slug != "book-a" || !got[0].ExtensionSelfWrite || !slices.Equal(got[0].AllowedExtensions, []string{"ext-a"}) {
		t.Fatalf("saved factbooks: %+v", got)
	}
	raw, err := e.s.rulebooks().GetFactbooks(ctx)
	if err != nil || !strings.Contains(raw, `"book-a"`) {
		t.Fatalf("get after set: %q %v", raw, err)
	}
	if _, err := e.s.setFactbooks(ctx, json.RawMessage(`[{"slug":"book-b","bogus":true}]`)); err == nil {
		t.Error("unknown setting field accepted through root wiring")
	}
	unchanged, err := e.s.setFactbooks(ctx, json.RawMessage(`[{"slug":"book-a","title":"Book A","extension_self_write":true,"allowed_extensions":["ext-a"]}]`))
	if err != nil || unchanged == nil || unchanged.apply != nil {
		t.Fatalf("unchanged should be summary-only: %+v %v", unchanged, err)
	}
}
