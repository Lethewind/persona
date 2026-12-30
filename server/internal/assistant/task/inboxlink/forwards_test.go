package inboxlink

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

// Forwards only picks items another person wrote: the owner's name, mail account and self tag, and an explicit sender
// (preferred over an author tag) all mark it as the user's own writing. These rows replace the self-author cases that
// used to run through the root Service tests TestInboxTodoForwardSkipsClosedTodosAndSelfAuthor and
// TestInboxTodoForwardMultiHostMRAndSelfAuthorSemantics.
func TestForwardsSkipsWhatTheOwnerWrote(t *testing.T) {
	items := []*record.InboxItem{
		{ // owner name in the sender
			ID: "github:pr77-self", Source: "github", Kind: "author", Sender: "@alice", Last: "c2",
			Connector: &assistantwire.InboxConnector{URL: "https://github.com/example/repo/pull/77"},
		},
		{ // the owner's own mail account
			ID: "mail:pr77-self", Source: "mail", Kind: record.KindMail, AccountName: "alice@example.com",
			Title: "Re: PR #77", Sender: "Alice <alice@example.com>", Last: "101",
			Mail: &record.InboxMail{AccountID: "m1", From: assistantwire.MailAddress{Name: "Alice", Email: "alice@example.com"}},
		},
		{ // a self connector tag
			ID: "github:pr77-tag", Source: "github", Kind: "author", Sender: "bot-alias", Last: "c3",
			Connector: &assistantwire.InboxConnector{URL: "https://github.com/example/repo/pull/77",
				Tags: []connector.Tag{{Key: "self", Value: "true"}}},
		},
		{ // explicit CI sender wins over an author tag naming the owner: not the owner's writing
			ID: "ext:mr881-ci", Source: "forge", Kind: "mr_ci", Sender: "Forge CI", Last: "ci:881:2",
			Connector: &assistantwire.InboxConnector{
				URL: "https://git.example.com/team/app/merge_requests/881?tab=pipelines#job-9",
				Tags: []connector.Tag{
					{Key: "sender", Value: "Forge CI"},
					{Key: "author", Value: "alice"},
					{Key: "mr_url", Value: "https://git.example.com/team/app/merge_requests/881"},
				}},
		},
		{ // an explicit sender equal to the owner is self-authored even with an author tag
			ID: "ext:mr881-self", Source: "forge", Kind: "mr_comment", Sender: "alice", Last: "comment:881:self",
			Connector: &assistantwire.InboxConnector{
				URL: "https://git.example.com/team/app/merge_requests/881",
				Tags: []connector.Tag{
					{Key: "sender", Value: "alice"},
					{Key: "author", Value: "alice"},
				}},
		},
	}
	b := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
	for _, it := range items {
		b.Publish(it.ID, it)
	}
	got := map[string]bool{}
	for _, f := range ruledLinker(b).Forwards("Alice", func(Subject) bool { return true }) {
		got[f.Item().ID] = true
	}
	if len(got) != 1 || !got["ext:mr881-ci"] {
		t.Fatalf("Forwards = %v, want only ext:mr881-ci", got)
	}
}

// A CI failure filed from a pull request's status is delivered by the claim on that status. Forwarding it as well would
// tell the Agent twice; a connector's own notification still goes.
func TestForwardsLeaveClaimedCIFailures(t *testing.T) {
	book := ledger.New(nil, nil, nil, nil, nil, nil, nil)
	for _, it := range []*record.InboxItem{
		{ID: "claimed", Kind: "ci_failed", Last: "pr-ci:1"},
		{ID: "notified", Kind: "ci_failed", Last: "2026-01-02T03:04:05Z"},
	} {
		book.Publish(it.ID, it)
	}
	got := ruledLinker(book).Forwards("", func(Subject) bool { return true })
	if len(got) != 1 || got[0].Item().ID != "notified" {
		t.Fatalf("%d items go to the task, want the connector's notification alone", len(got))
	}
}

// Forwards runs while the items are held, so it reads the text of those that may go only.
func TestForwardsReadsOnlyWhatMayGo(t *testing.T) {
	done := time.Unix(1800000000, 0).UTC()
	book := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
	for _, it := range []*record.InboxItem{
		{ID: "excluded", Source: "excluded", VisibilityExcluded: true},
		{ID: "filed", Source: "filed", DoneAt: &done, DoneBy: "read"},
		{ID: "own", Source: "own", Sender: "Alice"},
		{ID: "open", Source: "open", Sender: "Bob"},
	} {
		book.Publish(it.ID, it)
	}
	var read []string
	l := NewLinker(book, func(source string) (connectorwire.InboxSourceRules, bool) {
		read = append(read, source)
		return nil, false
	})
	if got := l.Forwards("Alice", func(Subject) bool { return true }); len(got) != 1 || !slices.Equal(read, []string{"open"}) {
		t.Fatalf("%d items go, having read %v, want the open one alone", len(got), read)
	}
}

const forwardPR = "https://github.com/example/repo/pull/321"

// forwardMentionPair is one mention as larkcli and its companion connector report it.
func forwardMentionPair() (cli, other *record.InboxItem) {
	at := time.Unix(1800000000, 0).UTC()
	const body = "Please review the latest report before release."
	row := func(source string) *record.InboxItem {
		return &record.InboxItem{
			ID: source, Source: source, Kind: record.KindMention, Title: "Group", Sender: "Sender",
			Last: source + "-cursor", Preview: body, Context: body, Body: forwardPR, UpdatedAt: at,
			Connector: &assistantwire.InboxConnector{CanReply: true, Tags: []connector.Tag{
				{Key: connector.TagChat, Value: "chat-id", Name: "Group"},
				{Key: connector.TagSender, Value: "sender-id", Name: "Sender"},
			}},
		}
	}
	cli, other = row("larkcli"), row("larkx")
	cli.Context = inboxread.LarkCurrentMessages + "[" + at.Format(time.RFC3339) + "] Sender（@了我）: " + body // i18n-ignore: source marker
	return cli, other
}

// forwardedOnce are the rows a pass sends, each with its task. tried holds item, task and version of earlier sends.
func forwardedOnce(tried map[[3]string]bool, denied string, rows ...*record.InboxItem) map[string]string {
	idx := NewForwardIndex()
	idx.Add(ForwardTask{id: "task", prURL: forwardPR}, nil, nil)
	idx.Add(ForwardTask{id: "second", prURL: forwardPR + "0"}, nil, nil)
	b := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
	for _, it := range rows {
		b.Publish(it.ID, it)
	}
	l, to, got := ruledLinker(b), map[string]string{}, map[string]string{}
	picked := l.Forwards("", func(s Subject) bool {
		m, ok := idx.MatchForward(s, nil)
		to[s.ID()] = m.TaskID()
		return ok
	})
	for _, f := range l.OncePerMention(picked, denied != "unread receipts", func(id string) string { return to[id] }, func(item, task, last string) bool {
		return tried[[3]string{item, task, last}]
	}, func(id string) bool { return id != denied }) {
		got[f.Item().ID] = to[f.Item().ID]
	}
	return got
}

// One mention goes to one task once, whichever row went first and whatever became of that row since.
func TestForwardMentionOncePerTask(t *testing.T) {
	file := func(it *record.InboxItem) { folder := "Filed"; it.ApplyUserPath(&folder) }
	const cliOnly, otherOnly = "larkcli", "larkx"
	for _, tc := range []struct {
		name   string
		change func(cli, other *record.InboxItem)
		tried  string // the row an earlier pass sent to the task
		denied string
		want   []string
	}{
		{name: "both new", want: []string{otherOnly}},
		{name: "cli sent", tried: cliOnly, want: []string{cliOnly}},
		{name: "cli sent then filed", tried: cliOnly, change: func(cli, _ *record.InboxItem) { file(cli) }, want: []string{cliOnly}},
		{name: "companion sent and cli filed", tried: otherOnly, change: func(cli, _ *record.InboxItem) { file(cli) }, want: []string{otherOnly}},
		{name: "cli filed first", change: func(cli, _ *record.InboxItem) { file(cli) }, want: []string{otherOnly}},
		{name: "cli sent then renamed", tried: cliOnly, change: func(cli, _ *record.InboxItem) {
			cli.Title, cli.TitleBy = "My name", record.TitleByUser
		}, want: []string{cliOnly}},
		{name: "failed attempt", change: func(cli, _ *record.InboxItem) {
			cli.Agent, cli.TodoForward = &record.InboxAgent{}, &record.InboxTodoForward{TodoID: "task", Last: cli.Last, Status: "failed"}
		}, want: []string{cliOnly}},
		{name: "companion sent then hidden", tried: otherOnly, change: func(_, other *record.InboxItem) { other.VisibilityExcluded = true }},
		{name: "cli sent and no longer matching", tried: cliOnly, change: func(cli, _ *record.InboxItem) { cli.Body = "" }},
		{name: "companion done", change: func(_, other *record.InboxItem) { other.DoneAt, other.DoneBy = &other.UpdatedAt, "user" }, want: []string{cliOnly}},
		{name: "companion hidden", change: func(_, other *record.InboxItem) { other.VisibilityExcluded = true }, want: []string{cliOnly}},
		{name: "companion routed", change: func(_, other *record.InboxItem) { other.ExternalRouteOf = other.Last }, want: []string{cliOnly}},
		{name: "companion self", change: func(_, other *record.InboxItem) {
			other.Connector.Tags = append(other.Connector.Tags, connector.Tag{Key: "self", Value: "true"})
		}, want: []string{cliOnly}},
		{name: "only cli matches", change: func(_, other *record.InboxItem) { other.Body = "" }, want: []string{cliOnly}},
		{name: "only companion matches", change: func(cli, _ *record.InboxItem) { cli.Body = "" }, want: []string{otherOnly}},
		{name: "companion denied", denied: otherOnly, want: []string{cliOnly, otherOnly}}, // its own check stops it later
		{name: "receipts unread", denied: "unread receipts"},
		{name: "another minute", change: func(_, other *record.InboxItem) { other.UpdatedAt = other.UpdatedAt.Add(time.Minute) }, want: []string{cliOnly, otherOnly}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli, other := forwardMentionPair()
			if tc.change != nil {
				tc.change(cli, other)
			}
			tried := map[[3]string]bool{}
			if tc.tried != "" {
				tried[[3]string{tc.tried, "task", tc.tried + "-cursor"}] = true
			}
			if got := slices.Sorted(maps.Keys(forwardedOnce(tried, tc.denied, cli, other))); !slices.Equal(got, tc.want) {
				t.Fatalf("sent %v, want %v", got, tc.want)
			}
		})
	}
}

// Two rows of one mention that match different tasks each go to their own.
func TestForwardMentionEachTask(t *testing.T) {
	for _, tried := range []map[[3]string]bool{nil, {{"larkcli", "task", "larkcli-cursor"}: true}} {
		cli, other := forwardMentionPair()
		other.Body = forwardPR + "0"
		want := map[string]string{"larkcli": "task", "larkx": "second"}
		if got := forwardedOnce(tried, "", cli, other); !maps.Equal(got, want) {
			t.Fatalf("sent %v, want %v", got, want)
		}
	}
}

// The companion connector's context does not mark where the newest message begins. Text that looks like a mark must not
// cost the item its link.
func TestForwardMentionWholeContext(t *testing.T) {
	x := strings.Repeat("x", 200)
	line := func(sender, at, text string) string { return sender + "（" + at + "）：" + text } // i18n-ignore: connector line
	for name, tc := range map[string][2]string{                                             // preview, context
		"quote repeats the preview":  {x, line("Sender", "05-12 12:00", x+"\n"+forwardPR+"\n"+line("Other", "05-12 09:00", x))},
		"quote in the message above": {"Please review", line("Sender", "05-12 11:58", forwardPR+"\n"+line("Other", "10:00", "quoted")+"\n"+line("Sender", "05-12 12:00", "Please review"))},
	} {
		t.Run(name, func(t *testing.T) {
			_, it := forwardMentionPair()
			it.Body, it.Preview, it.Context = "", tc[0], tc[1]
			if got := forwardedOnce(nil, "", it); len(got) != 1 {
				t.Fatalf("sent %v, want the item", got)
			}
		})
	}
}

func TestMentionCopiesPerRecipient(t *testing.T) {
	const a = "https://github.com/example/repo/issues/291"
	const b = "https://github.com/example/repo/issues/292"
	idx := NewForwardIndex()
	idx.Add(NewForwardTask("a").WithDelivery(a, nil), nil, nil)
	idx.Add(NewForwardTask("b").WithDelivery(b, nil), nil, nil)
	for _, mode := range []string{"together", "late copy", "unread", "blocked companion", "refused then blocked", "stored refusal", "in flight", "uncertain"} {
		t.Run(mode, func(t *testing.T) {
			cli, other := forwardMentionPair()
			for _, it := range []*record.InboxItem{cli, other} {
				it.Body, it.Connector.URL, it.Connector.OpenURL = "", a, b
			}
			if mode == "refused then blocked" {
				other.TodoForward = &record.InboxTodoForward{TodoID: "a", Last: other.Last, Status: "failed"}
			}
			book := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
			book.Publish(cli.ID, cli)
			if mode != "late copy" {
				book.Publish(other.ID, other)
			}
			ctx, store := t.Context(), &intentStore{failGet: mode == "unread"}
			var receipts ForwardLedger
			if mode == "stored refusal" {
				key := ForwardKey(other.ID, "a")
				if err := store.PutSetting(ctx, ReceiptsKey, map[string]ForwardRecord{
					key: {InboxItemID: "larkx", TodoID: "a", Last: other.Last, Status: "failed"},
				}); err != nil {
					t.Fatal(err)
				}
			}
			blocked := mode == "blocked companion" || mode == "refused then blocked" || mode == "stored refusal"
			if mode == "in flight" || mode == "uncertain" {
				if ok, _, err := receipts.Claim(ctx, store, cli.ID, "a", cli.Last); !ok || err != nil {
					t.Fatal("claim", err)
				}
				if mode == "uncertain" {
					if err := receipts.Finish(ctx, store, ForwardRecord{InboxItemID: "larkcli", TodoID: "a", Last: cli.Last, Status: "uncertain", MachineID: "node", SessionID: "one", ClientMsgID: "original"}, true); err != nil {
						t.Fatal(err)
					}
					receipts = ForwardLedger{}
				}
			}
			var sent []string
			scan := func() {
				err := receipts.Load(ctx, store)
				if (err != nil) != store.failGet {
					t.Fatal("unexpected read", err)
				}
				ForwardPerTask(ruledLinker(book), "", &receipts, err == nil, func(s Subject) []ForwardMatch {
					return idx.Recipients(s, nil)
				}, ForwardMatch.TaskID, func(f Forward, m ForwardMatch) bool {
					return !blocked || m.TaskID() != "a" || f.Item().ID != other.ID
				}, func(f Forward, m ForwardMatch) {
					it, task := f.Item(), m.TaskID()
					ok, retry, err := receipts.Claim(ctx, store, it.ID, task, it.Last, "a", "b")
					if err != nil {
						t.Fatal(err)
					}
					if !ok {
						return
					}
					if mode == "uncertain" && task == "a" && (retry == nil || retry.ClientMsgID != "original") {
						t.Fatal("retry lost original message ID")
					}
					sent = append(sent, task+":"+it.ID)
					r := ForwardRecord{InboxItemID: wireids.InboxItemID(it.ID), TodoID: wireids.TodoID(task), Last: it.Last, Status: "forwarded"}
					if err := receipts.Finish(ctx, store, r, true); err != nil {
						t.Fatal(err)
					}
				})
			}
			check := func(want ...string) {
				t.Helper()
				t.Logf("deliveries %v", sent)
				if !slices.Equal(sent, want) {
					t.Fatalf("want %v", want)
				}
			}
			scan()
			switch mode {
			case "unread":
				check()
				store.failGet = false
				scan()
			case "in flight":
				check("b:larkx")
				key := ForwardKey(cli.ID, "a")
				if !receipts.Tried(key, cli.Last) || receipts.Tried(key, "next") || receipts.Tried(ForwardKey(cli.ID, "b"), cli.Last) {
					t.Fatal("claim must match item, task and version")
				}
				receipts.Release(key)
				return
			case "late copy":
				check("a:larkcli", "b:larkcli")
				book.Publish(other.ID, other)
			}
			receipts = ForwardLedger{}
			scan()
			switch mode {
			case "late copy":
				check("a:larkcli", "b:larkcli")
			case "blocked companion", "refused then blocked", "stored refusal", "uncertain":
				check("a:larkcli", "b:larkx")
			default:
				check("a:larkx", "b:larkx")
			}
		})
	}
}

var mentionTitleAuthors = []string{"model", record.TitleByAssistant, record.TitleByMerged, "rules", record.TitleByUser}

func TestMentionTitleChanges(t *testing.T) {
	for _, by := range append(slices.Clone(mentionTitleAuthors), "both") {
		for _, phase := range []string{"before", "after"} {
			t.Run(by+"/"+phase, func(t *testing.T) {
				cli, other := forwardMentionPair()
				scan := mentionDeliveryCounts(t, cli, other)
				if phase == "after" {
					// The companion delivered first. Retitle the unsent copy.
					if got := scan(); got != [2]int{1, 1} {
						t.Fatalf("initial deliveries %v", got)
					}
				}
				cli.Title, cli.TitleBy = "Review the report", by
				if by == "both" {
					cli.TitleBy = "model"
					other.Title, other.TitleBy = "Release review", record.TitleByAssistant
				}
				got := scan()
				t.Logf("cumulative deliveries %v", got)
				if got != [2]int{1, 1} {
					t.Fatalf("want one delivery per task, got %v", got)
				}
			})
		}
	}
}

func TestMentionDistinctEvidence(t *testing.T) {
	for _, change := range []string{"chat", "sender", "body"} {
		t.Run(change, func(t *testing.T) {
			cli, other := forwardMentionPair()
			cli.Title, other.Title = "Release review", "Release review"
			cli.TitleBy, other.TitleBy = "model", record.TitleByAssistant
			switch change {
			case "chat":
				other.Connector.Tags[0].Name = "Another group"
			case "sender":
				other.Sender, other.Connector.Tags[1].Name = "Another sender", "Another sender"
			case "body":
				other.Preview += " A different report."
				other.Context = other.Preview
			}
			scan := mentionDeliveryCounts(t, cli, other)
			if got := scan(); got != [2]int{2, 2} {
				t.Fatalf("distinct mentions should both reach each task, got %v", got)
			}
		})
	}
}

// Count accepted sends for two independent tasks across successive scans.
func mentionDeliveryCounts(t *testing.T, rows ...*record.InboxItem) func() [2]int {
	book := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
	for _, it := range rows {
		book.Publish(it.ID, it)
	}
	var receipts ForwardLedger
	var counts [2]int
	tasks := []string{"a", "b"}
	return func() [2]int {
		ForwardPerTask(ruledLinker(book), "", &receipts, true, func(Subject) []int { return []int{0, 1} },
			func(i int) string { return tasks[i] }, func(Forward, int) bool { return true }, func(f Forward, i int) {
				it, task := f.Item(), tasks[i]
				ok, _, err := receipts.Claim(t.Context(), nil, it.ID, task, it.Last, tasks...)
				if err != nil {
					t.Fatal(err)
				}
				if ok {
					counts[i]++
					r := ForwardRecord{InboxItemID: wireids.InboxItemID(it.ID), TodoID: wireids.TodoID(task), Last: it.Last, Status: "forwarded"}
					if err := receipts.Finish(t.Context(), nil, r, true); err != nil {
						t.Fatal(err)
					}
				}
			})
		return counts
	}
}

// The model counts logical deliveries, without selecting a connector or
// consulting receipts. Only the simulated receiver knows if a lost reply
// followed acceptance. All transient faults clear before the last scans.
func TestMentionDeliveryProperty(t *testing.T) {
	ctx := t.Context()
	rapid.Check(t, func(t *rapid.T) {
		tasks := []string{"a", "b", "c"}[:rapid.IntRange(1, 3).Draw(t, "tasks")]
		store := &intentStore{}
		var receipts ForwardLedger
		versions := rapid.IntRange(1, 3).Draw(t, "versions")
		for version := range versions {
			cli, other := forwardMentionPair()
			rows := []*record.InboxItem{cli, other}
			if rapid.Bool().Draw(t, "companion first") {
				slices.Reverse(rows)
			}
			rows = rows[:rapid.IntRange(1, 2).Draw(t, "rows")]
			book := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
			// Each bit names a task. Matching and permission are independent.
			mask := rapid.IntRange(0, 1<<len(tasks)-1)
			matches, permitted := map[string]int{}, map[string]int{}
			for _, it := range rows {
				it.Last += strconv.Itoa(version)
				if rapid.Bool().Draw(t, "muted") {
					it.Done(it.UpdatedAt, "read")
					it.Chain = []record.InboxChainEntry{{Kind: record.ChainDone, At: it.UpdatedAt, By: ledger.DoneByMuted}}
				}
				matches[it.ID] = mask.Draw(t, "matched")
				permitted[it.ID] = mask.Draw(t, "permitted")
			}
			outcomes := make([]string, len(tasks))
			for i := range tasks {
				outcomes[i] = rapid.SampledFrom([]string{"accepted", "refused", "lost reply", "timeout"}).Draw(t, "first result")
			}
			var tried, attempted [3]bool
			var want, got [3]int
			var pending [3]wireids.ClientMsgID
			accepted := map[wireids.ClientMsgID]bool{}
			visible := 0
			scan := func(unread, restart bool) {
				// Titles may change independently before delivery or on a later scan.
				for _, it := range rows {
					if rapid.Bool().Draw(t, "rewrite title") {
						it.TitleBy = rapid.SampledFrom(mentionTitleAuthors).Draw(t, "title author")
						it.Title = "Summary from " + it.ID + " by " + it.TitleBy
					}
				}
				if restart || unread {
					receipts = ForwardLedger{}
				}
				store.failGet = unread
				if err := receipts.Load(ctx, store); (err != nil) != unread {
					t.Fatal("unexpected ledger read", err)
				}
				for i := range tasks {
					if unread || visible&(1<<i) == 0 || want[i] != 0 {
						continue
					}
					if tried[i] || outcomes[i] == "accepted" || outcomes[i] == "lost reply" {
						want[i] = 1
					}
					tried[i] = true
				}
				ForwardPerTask(ruledLinker(book), "", &receipts, !unread, func(s Subject) []int {
					var ids []int
					for i := range tasks {
						if matches[s.ID()]&(1<<i) != 0 {
							ids = append(ids, i)
						}
					}
					return ids
				}, func(i int) string { return tasks[i] }, func(f Forward, i int) bool {
					return permitted[f.Item().ID]&(1<<i) != 0
				}, func(f Forward, i int) {
					if unread {
						t.Fatal("attempted a mention before reading receipts")
					}
					it, task := f.Item(), tasks[i]
					if permitted[it.ID]&(1<<i) == 0 {
						return // the dispatch check rejects an ineligible row
					}
					ok, retry, err := receipts.Claim(ctx, store, it.ID, task, it.Last, tasks...)
					if err != nil {
						t.Fatal(err)
					}
					if !ok {
						return
					}
					id := wireids.ClientMsgID(it.ID + "/" + task + "/" + it.Last)
					if pending[i] != "" && (retry == nil || retry.ClientMsgID != pending[i] || id != pending[i]) {
						t.Fatal("uncertain send changed identity")
					}
					r := ForwardRecord{InboxItemID: wireids.InboxItemID(it.ID), TodoID: wireids.TodoID(task), Last: it.Last, Status: "forwarded", ClientMsgID: id, MachineID: "node", SessionID: "worker"}
					result := "accepted"
					if !attempted[i] {
						result, attempted[i] = outcomes[i], true
					}
					if result == "refused" {
						receipts.Release(ForwardKey(it.ID, task))
						ledgertest.Look(book).Step().Of(f.ref).TodoForward = &record.InboxTodoForward{TodoID: task, Last: it.Last, Status: "failed"}
						return
					}
					if result != "timeout" && !accepted[id] {
						accepted[id] = true
						got[i]++
					}
					pending[i] = ""
					if result == "timeout" || result == "lost reply" {
						r.Status, pending[i] = "uncertain", id
					}
					if err := receipts.Finish(ctx, store, r, true); err != nil {
						t.Fatal(err)
					}
				})
				if attempted != tried {
					t.Fatalf("version %d: attempted %v, want %v", version, attempted, tried)
				}
				if got != want {
					t.Fatalf("version %d: received %v, want %v", version, got, want)
				}
			}
			for j, it := range rows {
				// A refused row may lose permission before its copy arrives.
				if j == 1 && rapid.Bool().Draw(t, "withdraw after refusal") {
					for i := range tasks {
						if tried[i] && outcomes[i] == "refused" {
							permitted[rows[0].ID] &^= 1 << i
							visible &^= 1 << i
						}
					}
				}
				book.Publish(it.ID, it)
				visible |= matches[it.ID] & permitted[it.ID]
				if j == 0 && len(rows) == 2 && rapid.Bool().Draw(t, "arrive together") {
					continue
				}
				if rapid.Bool().Draw(t, "read outage") {
					scan(true, true)
				}
				scan(false, rapid.Bool().Draw(t, "restart"))
			}
			scan(false, true)
			scan(false, false)
			for i := range tasks {
				if pending[i] != "" {
					t.Fatalf("task %s never resolved its retry", tasks[i])
				}
			}
		}
	})
}
