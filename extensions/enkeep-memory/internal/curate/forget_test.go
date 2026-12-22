package curate

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestForgetEntries: an action whose only source is forgotten goes, out of its class too; an action with another
// source keeps only that one; the class is counted again; no event in the log keeps the forgotten line, and the log
// still replays to the entries.
func TestForgetEntries(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	gone := c.Observe(act(entry.Judgement, "choice-gone", "chats/lark-g1", "2026-11-03", "forgotten line"), "r")
	kept := c.Observe(act(entry.Judgement, "choice-kept", "chats/wechat-g1", "2026-11-04", "kept line"), "r")
	both := act(entry.Judgement, "choice-both", "chats/wechat-g2", "2026-11-04", "kept line two")
	both.Evidence = append(both.Evidence, entry.Evidence{Source: entry.SrcChat, Ref: "chats/lark-g2", Day: "2026-11-05", Quote: "forgotten line two"})
	bothID := c.Observe(both, "r")
	k := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Text: "class-x"}, "r")
	for _, id := range []string{gone, kept, bothID} {
		if err := c.File(id, k.ID, "r"); err != nil {
			t.Fatal(err)
		}
	}
	if k.Count != 4 {
		t.Fatalf("setup count %d", k.Count)
	}
	if err := c.St.Save(); err != nil {
		t.Fatal(err)
	}
	c.St.Unlock()
	if _, err := c.Forget("lark"); err != nil {
		t.Fatal(err)
	}
	s := c.St.S
	if s.Entries[gone] != nil || slices.Contains(s.Entries[k.ID].Members, gone) || len(s.Entries[bothID].Evidence) != 1 || s.Entries[k.ID].Count != 2 {
		t.Fatalf("after forget: %v %v %v count %d", s.Entries[gone], s.Entries[k.ID].Members, s.Entries[bothID].Evidence, s.Entries[k.ID].Count)
	}
	raw, _ := os.ReadFile(filepath.Join(c.St.Dir, "events.jsonl"))
	evs, err := c.St.Events()
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if strings.Contains(string(ev.Data), "forgotten line") || strings.Contains(string(raw), "forgotten line") {
			t.Fatal("the event log keeps a forgotten line")
		}
	}
	replayed, err := ReplayEntries(evs)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(replayed, s.Entries) {
		t.Errorf("the log does not replay to the entries after forgetting")
	}
	_ = kept
}

func TestForgetScrubsRawBackupsWithoutNormalization(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	affectedPath := filepath.Join(c.St.Dir, "state.json.bak-20260101T000000Z")
	unrelatedPath := filepath.Join(c.St.Dir, "state.json.bak-20260102T000000Z")
	affected := []byte(`{
  "version": 1,
  "future_top": { "keep": [1, 2] },
  "memory": {
    "future_book": {"keep":"book"},
    "entries": {
      "m-mixed": {
        "id": "m-mixed",
        "text": "mixed memory",
        "layer": "fact",
        "future_memory": {"keep":"memory"},
        "status":{"as_of":"2026-01-01","weeks":["2026-W01","2026-W02"],"future_status":{"keep":"status"}},
        "evidence": [
          {"day":"2026-11-06","source":"chats/lark-forget","anchor":"chats/lark-forget#3","quote":"forgotten memory quote","speaker":"user"},
          {"day":"2026-11-06","source":"chats/wechat-keep","anchor":"chats/wechat-keep#3","quote":"kept memory quote","speaker":"user","future_memory_evidence":{"keep":"memory evidence"}}
        ]
      }
    }
  },
  "items": {
    "i-gone": {
      "id":"i-gone","claim":"forgotten report","class":"fact","status":"candidate",
      "evidence":[{"chat":"chats/lark-forget","day":"2026-11-06","n":3,"quote":"forgotten item quote"}]
    },
    "i-mixed": {
      "id":"i-mixed","claim":"mixed claim","class":"fact","status":"candidate","future_item":{"keep":"item"},
      "evidence":[
        {"chat":"chats/lark-forget","day":"2026-11-06","n":3,"quote":"forgotten item quote"},
        {"chat":"chats/wechat-keep","day":"2026-11-06","n":3,"quote":"kept item quote","future_item_evidence":{"keep":"item evidence"}}
      ]
    }
  },
  "proposals": [{
    "id":"K-LARK","kind":"pin_fact","status":"pending","target":"chats/lark-forget","future_proposal":{"keep":"proposal"},
    "evidence":[
      {"chat":"chats/lark-forget","day":"2026-11-06","n":3,"quote":"forgotten proposal quote"},
      {"chat":"chats/wechat-keep","day":"2026-11-06","n":3,"quote":"kept proposal quote","future_proposal_evidence":{"keep":"proposal evidence"}}
    ]
  }],
  "runs": [{
    "id":"run","kind":"weekly","report":"forgotten report\nkept report","future_run":{"keep":"run"},
    "refusals":[
      {"unit":"chats/lark-forget","reason":"forgotten refusal"},
      {"unit":"chats/wechat-keep","reason":"kept refusal","future_refusal":{"keep":"refusal"}}
    ]
  }],
  "graph": {"nodes": {}, "assertions": {}}
}`)
	unrelated := []byte(`{
  "version": 1,
  "future_top": { "keep": [1, 2] },
  "memory": {"entries": {"m-other": {"id":"m-other","text":"kept memory","layer":"fact","evidence":[{"day":"2026-11-06","source":"chats/wechat-keep","anchor":"chats/wechat-keep#3","quote":"kept memory quote","speaker":"user"}]}}},
  "items": {"i-other": {"id":"i-other","claim":"kept claim","class":"fact","status":"candidate","evidence":[{"chat":"chats/wechat-keep","day":"2026-11-06","n":3,"quote":"kept item quote","future_item_evidence":{"keep":"item evidence"}}]}},
  "proposals": [{"id":"K-OTHER","kind":"pin_fact","status":"pending","target":"chats/wechat-keep","future_proposal":{"keep":"proposal"}}],
  "runs": [{"id":"other-run","kind":"weekly","report":"kept report","refusals":[{"unit":"chats/wechat-keep","reason":"kept refusal"}]}],
  "graph": {"nodes": {}, "assertions": {}}
}`)
	if err := os.WriteFile(affectedPath, affected, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unrelatedPath, unrelated, 0o600); err != nil {
		t.Fatal(err)
	}
	mtime := time.Unix(1700000000, 0)
	if err := os.Chtimes(unrelatedPath, mtime, mtime); err != nil {
		t.Fatal(err)
	}

	if _, err := c.Forget("lark"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(affectedPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"future_top":{ "keep": [1, 2] }`,
		`"future_book":{"keep":"book"}`,
		`"future_memory":{"keep":"memory"}`,
		`"future_status":{"keep":"status"}`,
		`"future_memory_evidence":{"keep":"memory evidence"}`,
		`"future_item":{"keep":"item"}`,
		`"future_item_evidence":{"keep":"item evidence"}`,
		`"future_proposal":{"keep":"proposal"}`,
		`"future_proposal_evidence":{"keep":"proposal evidence"}`,
		`"future_run":{"keep":"run"}`,
		`"future_refusal":{"keep":"refusal"}`,
		"kept memory quote", "kept item quote", "kept proposal quote", "kept report", "kept refusal",
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("affected backup lost %s", want)
		}
	}
	for _, unwanted := range []string{
		"forgotten memory quote", "forgotten item quote", "forgotten proposal quote", "forgotten report", "forgotten refusal",
		`"installed"`, `"done"`, `"digests"`, `"triage"`,
	} {
		if strings.Contains(string(got), unwanted) {
			t.Errorf("affected backup gained or retained %s", unwanted)
		}
	}
	gotUnrelated, err := os.ReadFile(unrelatedPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotUnrelated, unrelated) {
		t.Error("unrelated backup bytes changed")
	}
	info, err := os.Stat(unrelatedPath)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(mtime) {
		t.Errorf("unrelated backup mtime changed: %v", info.ModTime())
	}
}

// TestForgetClearsRejectionsAndReports is the review's probe: a rejection holding a claim read from a lark chat and an
// entry resting on a lark line. After Forget("lark") neither text is anywhere in the state on disk; what came from
// other sources stays.
func TestForgetClearsRejectionsAndReports(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	ctx := context.Background()
	if _, err := c.RunDaily(ctx, "2026-11-04", false); err != nil {
		t.Fatal(err)
	}
	c.St.Lock()
	const fromLark = "entry-from-lark-only"
	c.Observe(act(entry.Persona, fromLark, "chats/lark-dm-1", "2026-11-04", "lark quote"), "r")
	c.Observe(act(entry.Persona, "entry-from-wechat", "chats/wechat-x", "2026-11-04", "wechat quote"), "r")
	c.St.Unlock()
	if _, err := c.RunWeekly(ctx, "2026-W45", false); err != nil {
		t.Fatal(err)
	}
	var larkCall, otherCall *store.Done
	for _, d := range c.St.S.Done {
		switch {
		case strings.HasPrefix(d.Chat, "chats/lark-") && larkCall == nil:
			larkCall = d
		case d.Chat != "" && !strings.HasPrefix(d.Chat, "chats/lark-") && otherCall == nil:
			otherCall = d
		}
	}
	if larkCall == nil || otherCall == nil {
		t.Fatal("setup: calls for a lark chat and another chat")
	}
	const larkClaim, otherClaim = "飞书群里说下周三上线新版本", "微信里说周五聚餐"
	c.reject(larkCall, "daily", verify.QuoteNotFound, larkClaim, "2026-11-04")
	c.reject(otherCall, "daily", verify.QuoteNotFound, otherClaim, "2026-11-04")
	if err := c.St.Save(); err != nil {
		t.Fatal(err)
	}

	if _, err := c.Forget("lark"); err != nil {
		t.Fatal(err)
	}
	disk, err := os.ReadFile(filepath.Join(c.St.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{fromLark, larkClaim} {
		if strings.Contains(string(disk), text) {
			t.Fatalf("%q is still in state.json after Forget(\"lark\")", text)
		}
	}
	for _, r := range c.St.S.Rejections {
		if r.Claim == larkClaim {
			t.Fatal("the lark rejection is kept")
		}
	}
	if !strings.Contains(string(disk), otherClaim) || !strings.Contains(string(disk), "entry-from-wechat") {
		t.Fatal("what came from other sources goes too")
	}
}

func TestForgetSourcesZeroHitNoWrite(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Live = &Live{}
	var publishCalls atomic.Int32
	c.OnPublish = func(*store.State) { publishCalls.Add(1) }

	c.St.Lock()
	c.St.S.ActiveDays = []string{"2026-11-30"}
	c.Observe(act(entry.World, "kept synthetic entry", "chats/team-alpha", "2026-11-28", "alpha quote"), "r1")
	c.St.S.Done["d-1"] = &store.Done{Key: "d-1", Step: "daily", Chat: "chats/team-alpha", Day: "2026-11-28"}
	c.St.S.Items["it-1"] = &store.Item{
		ID: "it-1", Class: store.Fact, Claim: "kept item", Status: "active", LastSeen: "2026-11-28",
		Evidence: []store.Evidence{{Chat: "chats/team-alpha", Day: "2026-11-28", N: 1, Quote: "alpha quote"}},
	}
	if err := c.St.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.St.CompactState("2026-11-30", false); err != nil {
		t.Fatal(err)
	}
	c.St.Unlock()

	files := []string{
		filepath.Join(c.St.Dir, "state.json"),
		filepath.Join(c.St.Dir, "events.jsonl"),
		filepath.Join(c.St.Dir, "done-index.jsonl"),
		filepath.Join(c.St.Dir, "items-v3.json"),
		filepath.Join(c.St.Dir, store.QuotesSidecarFile),
	}
	fixedMtime := time.Unix(1700000300, 0)
	origBytes := make([][]byte, len(files))
	for i, p := range files {
		if err := os.Chtimes(p, fixedMtime, fixedMtime); err != nil {
			t.Fatalf("chtimes %s: %v", p, err)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		origBytes[i] = b
	}

	removed, err := c.ForgetSources([]string{"absent-connector"})
	if err != nil {
		t.Fatalf("ForgetSources zero-hit: %v", err)
	}
	if removed != 0 {
		t.Fatalf("expected 0 removed, got %d", removed)
	}
	if publishCalls.Load() != 0 {
		t.Fatalf("zero-hit ForgetSources unexpectedly called Publish %d times", publishCalls.Load())
	}
	for i, p := range files {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		if !fi.ModTime().Equal(fixedMtime) {
			t.Fatalf("zero-hit ForgetSources modified mtime of %s: %v", filepath.Base(p), fi.ModTime())
		}
		after, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(origBytes[i], after) {
			t.Fatalf("zero-hit ForgetSources changed bytes of %s", filepath.Base(p))
		}
	}
}

func TestForgetSourcesScrubsQuoteSidecar(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	c.St.S.ActiveDays = []string{"2026-11-30"}
	const (
		larkOnlyQuote   = "synthetic-lark-exclusive-quote"
		wechatOnlyQuote = "synthetic-wechat-exclusive-quote"
		sharedQuote     = "synthetic-shared-quote-both-sources"
	)
	dropID := c.Observe(act(entry.Judgement, "drop-entry", "chats/lark-drop", "2026-11-28", larkOnlyQuote), "r1")
	keepID := c.Observe(act(entry.Judgement, "keep-entry", "chats/wechat-keep", "2026-11-28", wechatOnlyQuote), "r1")
	shared := act(entry.Judgement, "shared-entry", "chats/wechat-keep", "2026-11-28", sharedQuote)
	shared.Evidence = append(shared.Evidence, entry.Evidence{
		Source: entry.SrcChat, Ref: "chats/lark-drop", Day: "2026-11-29", N: 2, Who: entry.WhoSelf, Quote: sharedQuote,
	})
	sharedID := c.Observe(shared, "r1")
	if err := c.St.Save(); err != nil {
		t.Fatal(err)
	}
	rep, err := c.St.CompactState("2026-11-30", false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.QuotesExternalized != 4 {
		t.Fatalf("expected 4 externalized quotes, got %+v", rep)
	}
	c.St.Unlock()

	removed, err := c.ForgetSources([]string{"lark"})
	if err != nil {
		t.Fatalf("ForgetSources lark: %v", err)
	}
	if removed == 0 {
		t.Fatal("expected positive removal count")
	}
	if c.St.S.Entries[dropID] != nil {
		t.Fatalf("expected lark-only entry %s to be deleted", dropID)
	}
	qRaw, err := os.ReadFile(filepath.Join(c.St.Dir, store.QuotesSidecarFile))
	if err != nil {
		t.Fatalf("read quotes-v3.jsonl: %v", err)
	}
	if strings.Contains(string(qRaw), larkOnlyQuote) {
		t.Fatalf("forgotten quote survived in quotes-v3.jsonl: %s", string(qRaw))
	}
	if !strings.Contains(string(qRaw), wechatOnlyQuote) || !strings.Contains(string(qRaw), sharedQuote) {
		t.Fatalf("kept/shared quotes missing from quotes-v3.jsonl: %s", string(qRaw))
	}

	re, err := store.Open(c.St.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := re.S.QuoteOf(re.S.Entries[keepID].Evidence[0]); got != wechatOnlyQuote {
		t.Fatalf("reopened keep quote mismatch: %q", got)
	}
	if got := re.S.QuoteOf(re.S.Entries[sharedID].Evidence[0]); got != sharedQuote {
		t.Fatalf("reopened shared quote mismatch: %q", got)
	}

	// Forgetting remaining source clears all quotes while retaining quotes-v3.jsonl sidecar activation.
	if _, err := c.ForgetSources([]string{"wechat"}); err != nil {
		t.Fatalf("ForgetSources wechat: %v", err)
	}
	if !c.St.HasQuoteSidecar() {
		t.Fatal("expected HasQuoteSidecar() to stay true even after all quotes are scrubbed")
	}
	qEmpty, err := os.ReadFile(filepath.Join(c.St.Dir, store.QuotesSidecarFile))
	if err != nil {
		t.Fatalf("read emptied quotes-v3.jsonl: %v", err)
	}
	if len(bytes.TrimSpace(qEmpty)) != 0 {
		t.Fatalf("expected empty quotes-v3.jsonl after forgetting all sources, got %q", string(qEmpty))
	}
}

func TestHealthMemberBloatMergesArchivedDigests(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	c.St.S.ActiveDays = []string{"2026-11-30"}
	// Seed 4 recent digests (<=14d, stay hot) + 4 older digests (18-24d ago, archived beyond HotDigestsDays=14).
	// Total = 8 days in last 30d (>= 7 required by memberBloatWithPeople).
	// user-b only spoke 22 days ago (archived digest!) so archiving must NOT wrongly propose removing user-b.
	hotDays := []string{"2026-11-28", "2026-11-26", "2026-11-24", "2026-11-22"}
	for _, day := range hotDays {
		k := "chats/proj-alpha@" + day
		c.St.S.Digests[k] = &store.Digest{
			Key: k, Chat: "chats/proj-alpha", Day: day,
			Points: []store.Point{{Text: "update", Evidence: []store.Evidence{{Chat: "chats/proj-alpha", Day: day, N: 1, Speaker: "user-a", Quote: "status ok"}}}},
		}
	}
	coldDays := []string{"2026-11-12", "2026-11-10", "2026-11-08", "2026-11-06"}
	for i, day := range coldDays {
		spk := "user-a"
		if i == 2 {
			spk = "user-b"
		}
		k := "chats/proj-alpha@" + day
		c.St.S.Digests[k] = &store.Digest{
			Key: k, Chat: "chats/proj-alpha", Day: day,
			Points: []store.Point{{Text: "earlier update", Evidence: []store.Evidence{{Chat: "chats/proj-alpha", Day: day, N: 1, Speaker: spk, Quote: "earlier note"}}}},
		}
	}
	if err := c.St.Save(); err != nil {
		t.Fatal(err)
	}
	rep, err := c.St.CompactState("2026-11-30", false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.DigestsArchived != 4 {
		t.Fatalf("expected 4 digests archived beyond 14d cutoff, got %+v", rep)
	}

	meta := kbsrc.Meta{
		Name:   "project-alpha",
		Chats:  []string{"proj-alpha"},
		People: []string{"p-a", "p-b", "p-silent"},
	}
	kbPeople := []wire.KBEntry{
		{ID: "p-a", Name: "user-a"},
		{ID: "p-b", Name: "user-b"},
		{ID: "p-silent", Name: "user-c"},
	}
	run := &store.Run{ID: "health-test", Counts: map[string]int{}}
	var findings []Finding
	c.memberBloatWithPeople("alpha", meta, "2026-11-30", kbPeople, run, &findings)
	c.St.Unlock()

	if len(findings) != 0 {
		t.Fatalf("expected >=7 merged digest days without insufficient-week finding, got %+v", findings)
	}
	if run.Counts["proposal_remove_members"] != 1 || len(c.St.S.Proposals) != 1 {
		t.Fatalf("expected 1 remove_members proposal, got count=%d props=%d", run.Counts["proposal_remove_members"], len(c.St.S.Proposals))
	}
	changeStr := string(c.St.S.Proposals[0].Change)
	if !strings.Contains(changeStr, "p-silent") || strings.Contains(changeStr, "p-b") || strings.Contains(changeStr, "p-a") {
		t.Fatalf("expected proposal to drop only p-silent (preserving archived speaker p-b), got %s", fmt.Sprintf("%s", changeStr))
	}
}
