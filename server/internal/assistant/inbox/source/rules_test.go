package source

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"pgregory.net/rapid"
)

func rulesDesk(rules SourceRulesFunc, items ...*record.InboxItem) *Desk {
	d, _ := trustDesk(items...)
	d.SetRulesFunc(rules)
	return d
}

// Source, thread, trust and registration combine freely (#13404): a source without rules gets nothing from an item that
// looks like Lark's in every other way, and one with rules gets it only for its own trusted items.
func TestInboxSourcePolicyRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		from := rapid.SampledFrom([]string{"larkcli", "lark", "other", "larkcli2"}).Draw(rt, "source")
		registered := rapid.Bool().Draw(rt, "registered")
		trusted := rapid.Bool().Draw(rt, "trusted")
		thread := rapid.SampledFrom([]string{"larkcli:chat:oc_a", "larkcli:chat:oc_a:thread:omt_1", "larkcli:chat:oc_a:handoff:om_1",
			"larkcli:chat:oc_ab", "larkcli:chat:oc_bad-id", "larkcli:chat:oc_a:threadish:omt_1", "lark:chat:feed_1", "not-a-lark-thread"}).Draw(rt, "thread")
		it := &record.InboxItem{ID: "it", Source: from, Kind: "bot_handoff", Last: "om_1", Context: "mention", SourceTrusted: marker(trusted),
			Connector: &assistantwire.InboxConnector{Thread: thread, CanReply: true}}
		d := rulesDesk(func(id string) (connectorwire.InboxSourceRules, bool) {
			rules, _ := ledgertest.SourceRules("larkcli")
			return rules, registered && id == from
		}, it)

		wellFormed := strings.HasPrefix(thread, "larkcli:chat:oc_a") && !strings.Contains(thread, ":threadish:")
		if target, ok := d.MessageTarget(from, thread); ok != (registered && wellFormed) || !ok && target != "" {
			rt.Fatalf("target %q ok=%v", target, ok)
		}
		if d.RequiresChosenSender(from) != registered || d.LimitsToolArgs(from) != registered {
			rt.Fatal("a source without rules was held to them, or one with rules was not")
		}
		request, ok := d.PromiseRequestItems(from, &connectorwire.OwnerPromise{ChatID: "oc_a", TopicID: "omt_1", RequestID: "om_1"})
		if ok != registered || request["it"] != (registered && thread == "larkcli:chat:oc_a:thread:omt_1") {
			rt.Fatalf("request items %v ok=%v", request, ok)
		}
		if got := len(d.ReplayedListed("oc_a", []string{"om_1"})); (got == 1) != (registered && trusted && wellFormed && strings.HasPrefix(thread+":", "larkcli:chat:oc_a:")) {
			rt.Fatalf("replayed %d", got)
		}
		sent := 0
		d.HandOverBotMentions(nil, strings.ToUpper, func(string, string, string) bool { sent++; return true })
		if (sent == 1) != (registered && trusted) {
			rt.Fatalf("handed over %d", sent)
		}
	})
}

// The receipt of an exact recovery names the retained items of that chat's messages and no neighbor's, by id, with
// their full context.
func TestReplayedListedFindsTheExactRetainedItems(t *testing.T) {
	base := "larkcli:chat:oc_example_chat"
	item := func(id, from, thread, last string) *record.InboxItem {
		return &record.InboxItem{ID: id, Source: from, Last: last, Context: id + " om_real", SourceTrusted: marker(from == "larkcli"),
			Connector: &assistantwire.InboxConnector{Thread: thread}}
	}
	d := rulesDesk(ledgertest.SourceRules,
		item("root", "larkcli", base, "om_target"),
		item("topic", "larkcli", base+":thread:omt_topic", "om_target"),
		item("handoff", "larkcli", base+":handoff:om_target", "om_target"),
		item("release", "larkcli", base+":release:abc", "om_target:release:"+strings.Repeat("a", 64)),
		item("prefix-collision", "larkcli", base+"_other", "om_target"),
		item("wrong-last", "larkcli", base, "om_other"),
		item("wrong-source", "lark", base, "om_target"),
		item("bad-thread-prefix", "larkcli", base+":threadish:omt_topic", "om_target"))
	var ids []string
	for _, it := range d.ReplayedListed("oc_example_chat", []string{"om_target"}) {
		ids = append(ids, it.ID)
		if it.Context != it.ID+" om_real" {
			t.Errorf("item %s lost its context: %q", it.ID, it.Context)
		}
	}
	if want := []string{"handoff", "release", "root", "topic"}; !slices.Equal(ids, want) {
		t.Fatalf("items = %v, want %v", ids, want)
	}
	if none := d.ReplayedListed("oc_nobody", []string{"om_target"}); none == nil || len(none) != 0 {
		t.Fatalf("no match = %#v, want an empty list", none)
	}
}

// The operation id is stored with each hand-off, so its seed never changes, and one handed over is not sent again.
func TestHandOverBotMentionsKeepsItsOperationSeed(t *testing.T) {
	first, done, last := botMentionItem("a"), botMentionItem("b"), botMentionItem("c")
	first.Last, done.Last, last.Last = "om_1", "om_2", "om_3"
	done.Handoffs = []assistantwire.InboxHandoff{{Op: "lark bot handoff\nb\nom_2"}}
	d := rulesDesk(ledgertest.SourceRules, first, done, last)
	hand := func(most int) (ops []string) {
		d.HandOverBotMentions(nil, func(seed string) string { return seed }, func(id, text, op string) bool {
			if !strings.Contains(text, "mention") {
				t.Errorf("%s: text %q", id, text)
			}
			ops = append(ops, op)
			return len(ops) < most
		})
		return ops
	}
	if got := hand(9); !slices.Equal(got, []string{"lark bot handoff\na\nom_1", "lark bot handoff\nc\nom_3"}) {
		t.Fatalf("operations = %q", got)
	}
	if got := hand(1); len(got) != 1 {
		t.Fatalf("went on after stop: %q", got)
	}
}
