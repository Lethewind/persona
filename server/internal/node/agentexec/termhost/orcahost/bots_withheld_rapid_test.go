package orcahost

// Property test for whom a node tells of a bot whose Home Chat an endpoint in manager.json binds by its session, while folders
// are blocked and lifted, the bot gets another Home Chat, the node starts again, and managers of either kind follow each other,
// each with endpoints of its own: of a new version or an older one, after an update or a way back, with the database put back or
// not, and with calls of the last one that come after it:
//   - the bot is never found beside its endpoint, not even for one read;
//   - a bot that nothing binds is found, at the latest once an older manager had its time;
//   - no Home Chat is named in a blocked folder but one that this manager binds;
//   - a call whose connection is over changes nothing.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRapidAHandBoundBotIsFoundOnce(t *testing.T) {
	entry := func(id, machine, session string) agents.BotRegistration {
		return agents.BotRegistration{ID: id, MachineID: machine, SessionID: session}
	}
	files := [][]agents.BotRegistration{{entry("mine", "studio", "orca-1"), entry("there", "laptop", "orca-2")}, {entry("mine", "studio", "orca-1"), entry("more", "studio", "orca-2")}, {entry("mine", "studio", "orca-3")}, {}}
	over, end := context.WithCancel(t.Context())
	end()
	type call struct {
		epoch  int64
		method string
		raw    json.RawMessage
	}
	rapid.Check(t, func(rt *rapid.T) {
		node, now := new(managerBinds), time.Unix(1000, 0)
		older, epoch, file := rapid.Bool().Draw(rt, "older"), rapid.Int64Range(0, 3).Draw(rt, "epoch"), rapid.SampledFrom(files).Draw(rt, "manager.json")
		reads := time.Duration(rapid.IntRange(0, 59).Draw(rt, "phase")) * time.Second // how long until an older manager reads the chats it binds
		home, blocked, named := proto.OrcaRef("orca-1"), rapid.Bool().Draw(rt, "blocked"), false
		var started time.Time // when this manager first asked; zero: it has not
		var calls []call
		say := func(method string, params any) boundChats {
			if started.IsZero() {
				started = now
			}
			raw, _ := json.Marshal(params)
			calls = append(calls, call{epoch, method, raw})
			return node.asked(rt.Context(), epoch, method, raw, now)
		}
		read := func() {
			for _, e := range file {
				if e.MachineID == "studio" {
					say("agentbot.describe", agents.BotHistoryRequest{SessionID: e.SessionID, Limit: 1})
				}
			}
			named = !node.says // before its first roster, one with the epoch of the last one that says what it binds is not told from that
		}
		for range rapid.IntRange(1, 40).Draw(rt, "turns") {
			switch rapid.SampledFrom([]string{"", "", "", "", "", "node", "manager", "manager", "home", "rule", "late"}).Draw(rt, "what happens") {
			case "node":
				node, started, named, calls = new(managerBinds), time.Time{}, false, nil
			case "manager":
				wasOlder, was, wasFile := older, epoch, file
				older, epoch, file = rapid.Bool().Draw(rt, "older"), rapid.SampledFrom([]int64{0, max(0, epoch-1), epoch, epoch + 1}).Draw(rt, "epoch"), rapid.SampledFrom(files).Draw(rt, "manager.json")
				if wasOlder && older && was == epoch { // these two are one to the node: the next has to bind the same, and to come once the last has read it
					if file = wasFile; !named {
						break
					}
				}
				now = now.Add(time.Duration(rapid.IntRange(0, 600).Draw(rt, "seconds without one")) * time.Second)
				reads, started, named = time.Minute, time.Time{}, false
				if rapid.Bool().Draw(rt, "it reads them at once") {
					read()
				}
			case "home":
				home = rapid.SampledFrom([]proto.OrcaRef{"orca-1", "orca-2", "orca-3"}).Draw(rt, "Home Chat")
			case "rule":
				blocked = !blocked
			case "late":
				if len(calls) > 0 {
					c := rapid.SampledFrom(calls).Draw(rt, "a call that comes late")
					epoch, says, since, names := node.epoch, node.says, node.since, slices.Clone(node.named)
					if got := node.asked(over, c.epoch, c.method, c.raw, now); got.said || got.late || got.chats != nil || node.epoch != epoch || node.says != says || node.since != since || !slices.Equal(node.named, names) {
						rt.Fatalf("a call whose connection is over is answered %+v and leaves %+v", got, node)
					}
				}
			}
			say("agentbot.items", map[string]string{"bot_id": "b"}) // somebody looks at the other bot, before this manager's first roster or after it
			var c boundChats
			if older {
				c = say("agentbot.roster", struct{}{})
			} else {
				c = say("agentbot.roster", proto.OrcaBotRosterRequest{Bound: agents.BoundChats(file, "studio")})
			}
			say("agentbot.describe", agents.BotHistoryRequest{BotID: "b", SessionID: "orca-b"})
			at := fmt.Sprintf("older %t, epoch %d, %v, blocked %t, Home Chat %s, %s after its first call", older, epoch, file, blocked, home, now.Sub(started))
			found := map[proto.OrcaRef]bool{}
			for _, b := range []proto.OrcaBot{{BotID: "a", HomeSessionID: home}, {BotID: "b", HomeSessionID: "orca-b"}} {
				without := b
				if blocked {
					without.HomeSessionID = proto.OrcaHomeWithheld
				}
				told, ok := c.tell(b, without)
				if ok && blocked && told.HomeSessionID != proto.OrcaHomeWithheld && agents.BoundByHand(file, "studio", told) == "" {
					rt.Fatalf("named %q of a blocked folder: %s", told.HomeSessionID, at)
				}
				found[b.BotID] = ok && agents.BoundByHand(file, "studio", told) == ""
			}
			bound := agents.BoundByHand(file, "studio", proto.OrcaBot{BotID: "a", HomeSessionID: home}) != ""
			if bound && found["a"] {
				rt.Fatalf("listed twice: %s", at)
			}
			if settled := !older || !blocked || now.Sub(started) >= olderManagerNames; settled && (!found["b"] || !bound && !found["a"]) {
				rt.Fatalf("not listed: %s", at)
			}
			for now, reads = now.Add(30*time.Second), reads-30*time.Second; reads <= 0; reads += time.Minute {
				read()
			}
		}
	})
}

// An older manager that comes after another one, as when a version is taken back, is a manager that starts, whatever it says of
// itself: what the last one bound or had read, and the time it had, are not its own. Before v0.25.0 a manager says no epoch. A
// database put back has it say one that the node has seen, be it the last one's.
func TestAnOlderManagerAfterAnotherOne(t *testing.T) {
	type call struct{ method, params string }
	roster, says := call{"agentbot.roster", `{}`}, call{"agentbot.roster", `{"bound":["orca-1"]}`}
	reads, other := call{"agentbot.describe", `{"session_id":"orca-1"}`}, call{"agentbot.items", `{"bot_id":"b"}`}
	for _, tc := range []struct {
		name  string
		last  int64
		calls []call
		next  int64
	}{
		{"one that says what it binds, then none with an epoch", 7, []call{says, reads, other}, 0},
		{"the same with its last read of a chat long ago", 7, []call{reads, says, other}, 0},
		{"the database put back to before the update", 7, []call{says, reads, other}, 7},
		{"put back to before that", 7, []call{says, reads}, 5},
		{"no database put back", 7, []call{says, reads}, 8},
		{"an older one with an epoch, then none with one", 7, []call{roster, reads, other}, 0},
		{"an older one, then a lower epoch", 7, []call{roster, reads}, 5},
		{"one before v0.25.0, then a later one", 0, []call{roster, reads}, 5},
	} {
		node, now := new(managerBinds), time.Unix(1000, 0)
		ask := func(epoch int64, c call) boundChats {
			return node.asked(t.Context(), epoch, c.method, json.RawMessage(c.params), now)
		}
		for _, c := range tc.calls {
			ask(tc.last, c)
			now = now.Add(olderManagerNames)
		}
		if c := ask(tc.next, roster); c.said || c.late || len(c.chats) != 0 {
			t.Errorf("%s: the next one starts with %+v", tc.name, c)
		}
		ask(tc.next, call{"agentbot.describe", `{"session_id":"orca-2"}`})
		if c := ask(tc.next, roster); c.said || c.late || !slices.Equal(c.chats, []proto.OrcaRef{"orca-2"}) {
			t.Errorf("%s: once it has read its own chat: %+v", tc.name, c)
		}
		if now = now.Add(olderManagerNames); !ask(tc.next, roster).late {
			t.Errorf("%s: it never had its time", tc.name)
		}
	}
}
