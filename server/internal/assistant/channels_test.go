//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	channelbook "github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/pushrefuse"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The channels' pipeline end to end (the hub's transport, the bus, the assistant) is the hub's channels_test.go and
// bots_test.go; these are the assistant's own parts.

// Commands run before the normal message's feature gate, so /stop and /status must check botAllowed against the
// target they resolve: a feature that is off can neither be interrupted nor shown in a status (#3903).
func TestBotCommandFeatureGate(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	f := newFakeHub().withMachine()
	f.setSessions("box", proto.Session{SessionID: "agent01", MachineID: "box", Agent: "claude"})
	var notes []string
	var posts []map[string]any
	f.answerApp(AppFeishu, FeishuText, func(p json.RawMessage) (any, error) {
		var m struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(p, &m)
		notes = append(notes, m.Text)
		return map[string]any{}, nil
	})
	f.answerApp(AppFeishu, FeishuPost, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		posts = append(posts, m)
		return map[string]any{"message_id": "om_card"}, nil
	})
	s := newTestService(t, f)
	s.larkModule().SetTarget(botTarget{Kind: targetAgent, MachineID: "box", SessionID: "agent01"})
	s.larkModule().RememberThread("om_agent", botTarget{Kind: targetAgent, MachineID: "box", SessionID: "agent01"}, "agent")

	// Agents feature off: /stop as a bare command and in the agent's thread interrupts nothing, and the note says why.
	for _, c := range []struct{ name, root, parent string }{
		{"agents off, current target", "", ""},
		{"agents off, agent thread", "", "om_agent"},
	} {
		before := len(f.interrupted())
		notes = nil
		botSay(t, s, f, FeishuFeatures{}, "om_stop_"+c.name, "/stop", c.root, c.parent)
		if got := f.interrupted()[before:]; len(got) != 0 {
			t.Fatalf("%s: interrupted %v, want none", c.name, got)
		}
		want := i18n.T("", "assistant-feishu.agents_off")
		if len(notes) != 1 || notes[0] != want {
			t.Fatalf("%s: notes %v, want %q", c.name, notes, want)
		}
	}
	// Main off with Agents on and a real main conversation: /stop must reach the gate, not the main session.
	f.setSessions("server", proto.Session{SessionID: "main001", MachineID: "server", Assistant: true})
	setSettings(t, s, func(v *Settings) { v.MachineID = "server"; v.Main = "main001" })
	s.larkModule().SetTarget(botTarget{Kind: targetMain})
	before := len(f.interrupted())
	notes = nil
	mainOff := i18n.T("", "assistant-feishu.main_off_agents_on")
	botSay(t, s, f, FeishuFeatures{Agents: true}, "om_stop_main_off", "/stop", "", "")
	if got := f.interrupted()[before:]; len(got) != 0 || len(notes) != 1 || notes[0] != mainOff {
		t.Fatalf("main off: interrupted %v notes %v, want none + %q", got, notes, mainOff)
	}
	// /status must not reveal a target the features do not allow, and must not post a card.
	notes, posts = nil, nil
	s.larkModule().SetTarget(botTarget{Kind: targetAgent, MachineID: "box", SessionID: "agent01"})
	botSay(t, s, f, FeishuFeatures{}, "om_status_off", "/status", "", "om_agent")
	if len(notes) != 1 || notes[0] != i18n.T("", "assistant-feishu.agents_off") || len(posts) != 0 {
		t.Fatalf("agents off /status: notes %v posts %d, want one agents_off note and no card", notes, len(posts))
	}
	// With Agents on, /stop interrupts as before.
	s.larkModule().SetTarget(botTarget{Kind: targetAgent, MachineID: "box", SessionID: "agent01"})
	before = len(f.interrupted())
	botSay(t, s, f, FeishuFeatures{Agents: true}, "om_stop_agents_on", "/stop", "", "")
	if got := f.interrupted()[before:]; len(got) != 1 || got[0] != "box/agent01" {
		t.Fatalf("agents on: interrupted %v, want [box/agent01]", got)
	}
}

// "/stop" in an agent's thread (or replying to one of its cards) stops that agent, not the chat's current target;
// without a bound thread it stops the current target, as before (#3844).
func TestBotStopFollowsTheRepliedThread(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	f := newFakeHub().withMachine()
	f.setSessions("box", proto.Session{SessionID: "cur0001", MachineID: "box", Agent: "claude"},
		proto.Session{SessionID: "agent01", MachineID: "box", Agent: "claude"})
	s := newTestService(t, f)
	s.larkModule().SetTarget(botTarget{Kind: targetAgent, MachineID: "box", SessionID: "cur0001"})
	s.larkModule().RememberThread("om_agent", botTarget{Kind: targetAgent, MachineID: "box", SessionID: "agent01"}, "agent")
	for _, c := range []struct {
		name         string
		root, parent string
		want         string
	}{
		{"no reply stops the current target", "", "", "box/cur0001"},
		{"the card it replies to binds the agent", "", "om_agent", "box/agent01"},
		{"the thread root binds the agent too", "om_agent", "om_reply", "box/agent01"},
		{"an unbound thread falls back to current", "om_other", "om_reply", "box/cur0001"},
	} {
		before := len(f.interrupted())
		botSay(t, s, f, FeishuFeatures{Agents: true}, "om_cmd_"+c.name, "/stop", c.root, c.parent)
		got := f.interrupted()[before:]
		if len(got) != 1 || got[0] != c.want {
			t.Fatalf("%s: interrupted %v, want [%s]", c.name, got, c.want)
		}
	}
}

// The turns an older hub kept in the Feishu bot's state come over to the channels' runs once.
func TestFeishuLegacyRunsMove(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	st := &memStore{}
	ctx := context.Background()
	_ = st.PutSetting(ctx, botStateKey, map[string]any{"current": map[string]any{"kind": "main"}, "seen": []string{"om_1"},
		"runs": []map[string]any{{"id": "fb_om_2", "message_id": "om_2", "target": map[string]any{"kind": "persona", "machine_id": "server", "session_id": "c1"},
			"base": 7, "card": "om_card", "reaction": "rx"}}})
	s := newServiceOn(t, newFakeHub().withMachine(), st)
	runs := s.channels().Runs(channel.Feishu)
	if len(runs) != 1 || runs[0].SessionID != "c1" || runs[0].Base != 7 || runs[0].Ext["card"] != "om_card" || runs[0].MsgIDs[0] != "feishu-om_2" {
		t.Fatalf("runs %+v", runs)
	}
	var left botState
	_, _ = st.Setting(ctx, botStateKey, &left)
	if len(left.Runs) != 0 || len(left.Seen) != 1 {
		t.Fatalf("the chat's state keeps %+v", left)
	}
	again := newServiceOn(t, newFakeHub().withMachine(), st)
	if n := len(again.channels().Runs(channel.Feishu)); n != 1 {
		t.Fatalf("%d runs after a second start", n)
	}
}

// A channel with nowhere to send to yet (the hub's cannot_send) is told apart from a failed send; an answer is cut to
// what the channel's messages hold.
func TestChannelSendSplitsAndKnowsCannotSend(t *testing.T) {
	f := newFakeHub().withMachine()
	f.answerApp(AppChannels, ChannelsList, func(json.RawMessage) (any, error) {
		return map[string]any{"channels": []channel.View{{ID: "examplechat", Name: "Example Chat", Kind: channel.KindIM, Source: channel.SourcePlugin,
			Installed: true, State: channel.StateConnected, Capabilities: channel.Capabilities{MaxText: 200}}}}, nil
	})
	refused := false
	var sent []map[string]any
	f.answerApp(AppChannels, ChannelsSend, func(p json.RawMessage) (any, error) {
		if refused {
			return nil, &rpc.Error{Code: CodeCannotSend, Message: "nowhere yet"}
		}
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		sent = append(sent, m)
		return map[string]any{}, nil
	})
	s := newTestService(t, f)
	ctx := context.Background()
	long := ""
	for len([]rune(long)) < 500 {
		long += "会议安排在上午十点。"
	}
	if err := s.channelSend(ctx, "examplechat", "ref", long, channel.OutAnswer, "m1"); err != nil {
		t.Fatal(err)
	}
	if len(sent) < 3 || sent[0]["ref"] != "ref#0" || sent[0]["reply_to"] != "m1" || len([]rune(sent[0]["text"].(string))) > 200 {
		t.Fatalf("sent %v", sent)
	}
	refused = true
	if err := s.channelSend(ctx, "examplechat", "ref2", "短", channel.OutAsk, ""); !errors.Is(err, pushrefuse.ErrCannotSend) {
		t.Fatalf("cannot_send: %v", err)
	}
}

// Paired with someone else, paired again or unpaired while the assistant was away (the hub's feishu.owner missed):
// the next look at the bot starts the chat afresh — the main conversation, no threads, nothing waiting. A state from
// before pairings were recorded keeps what it has.
func TestFeishuChatStartsAfreshWithANewPairing(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	st := &memStore{}
	ctx := context.Background()
	old := "ou_a@100"
	_ = st.PutSetting(ctx, botStateKey, botState{Current: botTarget{Kind: targetAgent, MachineID: "server", SessionID: "a1"},
		Threads: map[string]*botThread{"om_t": {Target: botTarget{Kind: targetAgent, MachineID: "server", SessionID: "a1"}}}, Pairing: &old})
	_ = st.PutSetting(ctx, channelbook.StateKey, storedChannels{Runs: []*channel.Run{{ID: "fb_1", Channel: channel.Feishu, MachineID: "server", SessionID: "a1"}}})
	f, _ := feishuHub("ou_b", time.Unix(200, 0))
	s := newServiceOn(t, f, st)
	if _, err := s.chat().Status(ctx); err != nil {
		t.Fatal(err)
	}
	if cur := s.larkModule().Route("", ""); cur.Kind != targetMain {
		t.Fatalf("current %+v", cur)
	}
	if got := s.larkModule().Route("om_t", ""); got.Kind != targetMain || len(s.channels().Runs(channel.Feishu)) != 0 {
		t.Fatalf("threads %+v, runs %v", got, s.channels().Runs(channel.Feishu))
	}
	// A state from before: the pairing now is recorded, nothing reset.
	st2 := &memStore{}
	_ = st2.PutSetting(ctx, botStateKey, botState{Current: botTarget{Kind: targetPersona, MachineID: "server", SessionID: "c1"}})
	f2, _ := feishuHub("ou_b", time.Unix(200, 0))
	s2 := newServiceOn(t, f2, st2)
	_, _ = s2.chat().Status(ctx)
	if cur := s2.larkModule().Route("", ""); cur.SessionID != "c1" {
		t.Fatalf("an older state was reset: %+v", cur)
	}
	var saved botState
	_, _ = st2.Setting(ctx, botStateKey, &saved)
	if saved.Pairing == nil || *saved.Pairing != "ou_b@200" {
		t.Fatalf("pairing %v", saved.Pairing)
	}
}

// A card posted before the assistant restarted is still closed when it is answered elsewhere afterwards: where it is
// was kept in the chat's state (ids and routing only, nothing it says).
func TestFeishuCardIsClosedAfterARestart(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	st := &memStore{}
	f, posts := feishuHub("ou_a", time.Unix(100, 0))
	f.settings = &Settings{MachineID: "server", Main: "m1"}
	ix := proto.Interaction{ID: "ix_q", MachineID: "server", SessionID: "m1", Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "用哪个分支？"}}}
	before := newServiceOn(t, f, st)
	before.feishuInteraction(ix)
	if len(*posts) != 1 {
		t.Fatalf("posts %v", *posts)
	}
	var kept botState
	_, _ = st.Setting(context.Background(), botStateKey, &kept)
	ref := kept.Cards["ix_q"]
	if ref == nil || ref.MessageID != "om_card" || ref.SessionID != "m1" {
		t.Fatalf("kept %+v", kept.Cards)
	}
	if b, _ := json.Marshal(kept); strings.Contains(string(b), "用哪个分支") {
		t.Fatalf("the card's text is kept: %s", b)
	}
	after := newServiceOn(t, f, st) // the assistant restarted
	after.InteractionEnded(context.Background(), InteractionEnded{Interaction: ix, Resolution: &proto.Resolution{Answers: map[string]string{"用哪个分支？": "main"}}})
	waitUntil(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(*posts) == 2 && (*posts)[1]["update"] == true && (*posts)[1]["message_id"] == "om_card"
	})
	card, _ := (*posts)[1]["card"].(string)
	if !strings.Contains(card, "✓") || strings.Contains(card, `"callback"`) {
		t.Fatalf("closed card %s", card)
	}
	kept = botState{}
	_, _ = st.Setting(context.Background(), botStateKey, &kept)
	if len(kept.Cards) != 0 {
		t.Fatalf("still kept %+v", kept.Cards)
	}
}

// A card closed some other way than feishuInteractionDone (here its node went away) forgets its record too: kept, a
// restart would close it again and write "Ended" over what it said.
func TestFeishuDetachedCardIsNotKept(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	st := &memStore{}
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	f.settings = &Settings{MachineID: "server", Main: "m1"}
	s := newServiceOn(t, f, st)
	s.feishuInteraction(proto.Interaction{ID: "ix_q", MachineID: "server", SessionID: "m1", Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "q"}}})
	var kept botState
	if _, _ = st.Setting(context.Background(), botStateKey, &kept); kept.Cards["ix_q"] == nil {
		t.Fatalf("not kept: %+v", kept.Cards)
	}
	s.feishuDetach([]string{"ix_q"})
	kept = botState{}
	if _, _ = st.Setting(context.Background(), botStateKey, &kept); len(kept.Cards) != 0 {
		t.Fatalf("still kept after detach: %+v", kept.Cards)
	}
}

// A press on a card whose interaction is over (answered elsewhere, maybe while the assistant was away) closes that
// card the way an ended one looks, with no buttons left.
func TestFeishuStalePressClosesTheCard(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	st := &memStore{}
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	status := "pending" // in the history, not restored yet; then "" (no record, or the history could not be read)
	f.answerApp(AppInteractions, InteractionsGet, func(json.RawMessage) (any, error) { return map[string]any{"ok": false, "status": status}, nil })
	_ = st.PutSetting(context.Background(), botStateKey, botState{Current: botTarget{Kind: targetMain},
		Cards: map[string]*botCardRef{"ix_old": {MessageID: "om_old", Kind: proto.IxPermission, MachineID: "server", SessionID: "a1", At: time.Now()}}})
	s := newServiceOn(t, f, st)
	var a botcard.CardAction
	a.Action.Value = map[string]any{"a": "ix", "id": "ix_old", "allow": "1"}
	// Not known to be over: the toast only; the card stays live, its record kept.
	for _, st2 := range []string{"pending", ""} {
		status = st2
		if res := s.larkModule().Action(context.Background(), &a, ""); res == nil || res.Card != nil || res.Toast == nil {
			t.Fatalf("%q: %+v", st2, res)
		}
		var kept botState
		_, _ = st.Setting(context.Background(), botStateKey, &kept)
		if kept.Cards["ix_old"] == nil {
			t.Fatalf("%q: record dropped", st2)
		}
	}
	status = "resolved" // over for good
	res := s.larkModule().Action(context.Background(), &a, "")
	if res == nil || res.Card == nil || res.Toast == nil {
		t.Fatalf("response %+v", res)
	}
	b, _ := json.Marshal(res.Card)
	if !strings.Contains(string(b), "已结束") || strings.Contains(string(b), `"callback"`) {
		t.Fatalf("card %s", b)
	}
	var kept botState
	_, _ = st.Setting(context.Background(), botStateKey, &kept)
	if len(kept.Cards) != 0 {
		t.Fatalf("still kept %+v", kept.Cards)
	}
}

// Right after a restart the manager may not have its interactions back yet: the catch-up closes a kept card only once
// the history says it ended for good, never because it is missing from the cards up now.
func TestFeishuCatchUpClosesOnlyCardsThatEnded(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	st := &memStore{}
	f, posts := feishuHub("ou_a", time.Unix(100, 0))
	statuses := map[string]string{"ix_live": "pending", "ix_lost": "", "ix_done": "resolved", "ix_gone": "expired"}
	f.answerApp(AppInteractions, InteractionsGet, func(p json.RawMessage) (any, error) {
		var a struct {
			ID string `json:"interaction_id"`
		}
		_ = json.Unmarshal(p, &a)
		return map[string]any{"ok": false, "status": statuses[a.ID]}, nil
	})
	cards := map[string]*botCardRef{}
	for id := range statuses {
		cards[id] = &botCardRef{MessageID: "om_" + id, Kind: proto.IxPermission, MachineID: "server", SessionID: "a1", At: time.Now()}
	}
	_ = st.PutSetting(context.Background(), botStateKey, botState{Current: botTarget{Kind: targetMain}, Cards: cards})
	s := newServiceOn(t, f, st)
	s.setLarkTiming("card_recheck", time.Hour) // not again within the test
	s.channelsCatchUp(context.Background())    // the hub lists no card up (the manager has not restored them)
	waitUntil(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(*posts) >= 2
	})
	time.Sleep(50 * time.Millisecond)
	f.mu.Lock()
	closed := map[string]bool{}
	for _, p := range *posts {
		if p["update"] == true {
			closed[p["message_id"].(string)] = true
		}
	}
	f.mu.Unlock()
	if !closed["om_ix_done"] || !closed["om_ix_gone"] || closed["om_ix_live"] || closed["om_ix_lost"] {
		t.Fatalf("closed %v", closed)
	}
	var kept botState
	_, _ = st.Setting(context.Background(), botStateKey, &kept)
	if kept.Cards["ix_live"] == nil || kept.Cards["ix_lost"] == nil || kept.Cards["ix_done"] != nil {
		t.Fatalf("kept %v", kept.Cards)
	}
}

// botCardsKeep is how many cards the chat's state keeps at most (the lark module's chat_state.go).
const botCardsKeep = 100

// Records are kept small when read too: none older than a week, at most the newest hundred.
func TestFeishuCardRecordsAreTrimmedOnLoad(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	st := &memStore{}
	cards := map[string]*botCardRef{"old": {MessageID: "om_old", At: time.Now().Add(-8 * 24 * time.Hour)}}
	for i := 0; i < botCardsKeep+5; i++ {
		cards[fmt.Sprintf("ix_%03d", i)] = &botCardRef{MessageID: "om", At: time.Now().Add(time.Duration(i) * time.Second)}
	}
	_ = st.PutSetting(context.Background(), botStateKey, botState{Current: botTarget{Kind: targetMain}, Cards: cards})
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	s := newServiceOn(t, f, st)
	kept := chatCards(s)
	n, first, old := len(kept), kept["ix_000"], kept["old"]
	if n != botCardsKeep || first.MessageID != "" || old.MessageID != "" {
		t.Fatalf("%d cards, the oldest of the newest %+v, old %+v", n, first, old)
	}
}

// A card that ends before (or while) it is sent to Feishu does not stay there with live buttons.
func TestFeishuCardOfAnEndedQuestionIsNotLeftOpen(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	f, posts := feishuHub("ou_a", time.Unix(100, 0))
	f.settings = &Settings{MachineID: "server", Main: "m1"}
	s := newTestService(t, f)
	ix := proto.Interaction{ID: "ix_q", MachineID: "server", SessionID: "m1", Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "好吗？"}}}
	s.InteractionEnded(context.Background(), InteractionEnded{Interaction: ix})
	s.feishuInteraction(ix)
	if len(*posts) != 0 {
		t.Fatalf("an ended question was asked in Feishu: %v", *posts)
	}
	ix.ID = "ix_q2"
	s.feishuInteraction(ix)
	if len(*posts) != 1 {
		t.Fatalf("posts %v", *posts)
	}
	s.InteractionEnded(context.Background(), InteractionEnded{Interaction: ix})
	waitUntil(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(*posts) == 2 && (*posts)[1]["update"] == true
	})
}

// A run keeps its answer until the hub takes it: the hub not answering where the channel is, the channel not listed for
// now (its extension between two starts) or the send failing is tried again with the same ref. A channel that stays
// away is given up on after channelAnswerTries, and the log says the answer was not sent: never dropped unsaid (#31323).
func TestChannelAnswerWaitsForTheHub(t *testing.T) {
	// away: the hub's error for the list, nil for a list without the channel; the last one never comes back.
	for i, away := range []error{errors.New("the hub is restarting"), nil, nil} {
		back := i < 2
		f := newFakeHub().withMachine()
		sent := exampleChannelSink(f, 0)
		f.answerApp(AppChannels, ChannelsList, func(json.RawMessage) (any, error) { return map[string]any{}, away })
		s := newTestService(t, f)
		logged, now := logCounter(s), time.Now()
		driveChannels(s, func() time.Time { return now })
		r := &channel.Run{ID: "examplechat_m1", Channel: "examplechat", MachineID: "server", SessionID: "c1", ReplyTo: "m1", Base: 3, Started: now}
		s.channels().Start(r, nil)
		finishRun(s, r, &channel.Result{Answer: "answer"})
		if n := len(s.channels().Runs("examplechat")); n != 1 || len(*sent) != 0 || logged("where to answer") != 1 || logged("trying again") != 1 {
			t.Fatalf("%d (%v), away: %d runs, sent %v, %d lines", i, away, n, *sent, logged("where to answer"))
		}
		if back {
			sent = exampleChannelSink(f, 0)
			s.channels().ForgetList()
		}
		now = now.Add(channelAnswerTries)
		finishRun(s, r, &channel.Result{Answer: "answer"})
		delivered := len(*sent) == 1 && (*sent)[0]["ref"] == "examplechat_m1:3" && (*sent)[0]["text"] == "answer"
		gaveUp := logged("where to answer: no channel; giving up on it: its answer (6 bytes) is not sent") == 1
		if n := len(s.channels().Runs("examplechat")); n != 0 || delivered != back || gaveUp == back {
			t.Fatalf("%d (%v), after: %d runs, sent %v, gave up %v", i, away, n, *sent, gaveUp)
		}
	}
}

// The text a followed conversation writes comes many times a second: one per conversation waits in line, with the
// newest text, and the important events are never crowded out.
func TestBusDeltasAreTakenTogether(t *testing.T) {
	b := NewBusHub(BusOptions{Logf: testLogf(t)})
	delta := func(sid, text string) json.RawMessage {
		raw, _ := json.Marshal(SessionDelta{MachineID: "server", SessionID: sid, Text: text})
		return raw
	}
	for i := 0; i < 5000; i++ {
		b.queueEvent(assistantwire.EventSessionDelta, delta("c1", fmt.Sprint("第", i, "个字")))
	}
	b.queueEvent(assistantwire.EventSessionDelta, delta("c2", "另一段"))
	b.queueEvent(assistantwire.EventTurnEnded, json.RawMessage(`{"machine_id":"server","session_id":"c1"}`))
	if n := b.events.len(); n != 3 {
		t.Fatalf("%d events waiting, want 3", n)
	}
	first, _ := b.events.take()
	var p SessionDelta
	_ = json.Unmarshal(b.takeDelta(first.params), &p)
	if p.SessionID != "c1" || p.Text != "第4999个字" {
		t.Fatalf("delta %+v", p)
	}
}

// The assistant reads a run's answer over the bus (channel.ReadTurn): every page after the run's base, its message
// found, the answer's cut item read whole.
func TestReadTurnOverTheBus(t *testing.T) {
	f := newFakeHub().withMachine()
	h := &pagedHub{Hub: f, page: 2, full: map[string]string{"a4": "the whole answer"}, items: []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "earlier"},
		{ID: "u2", Seq: 2, Role: "user", Kind: proto.KindText, Text: "ours", ClientMsgID: "wechat-1"},
		{ID: "t3", Seq: 3, Role: "assistant", Kind: proto.KindToolUse},
		{ID: "a4", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "the whole…", FullSize: 16},
	}}
	s := withSettings(t, f, New(Options{Hub: h, Store: func() Store { return &memStore{} }, Logf: testLogf(t)}))
	run := &channel.Run{MachineID: "server", SessionID: "s1", MsgIDs: []string{"wechat-1"}}
	rd, err := s.transcript(run).ReadTurn(context.Background(), run)
	if err != nil || !rd.Found || rd.Answer != "the whole answer" || rd.Last != 4 {
		t.Fatalf("%+v %v", rd, err)
	}
	if !slices.Equal(h.after, []int{0, 2}) {
		t.Fatalf("pages asked after %v", h.after)
	}
}

// A failed read of the channels' settings, their runs or the Feishu chat's state used to leave an empty copy in
// memory that the next change wrote over the stored one (every other channel's settings, the runs waiting, the chat's
// target, threads and pairing), and the first message after it wrote into a nil map: a panic that took the assistant
// down. Now nothing is written until a read succeeds, and a message is handed back to the hub to try again.
func TestChannelsReadFailureNeverOverwrites(t *testing.T) {
	ctx := context.Background()
	store := &memStore{}
	_ = store.PutSetting(ctx, channelbook.Key, map[string]any{"telegram": map[string]any{"features": map[string]bool{"asks": false}}})
	_ = store.PutSetting(ctx, channelbook.StateKey, storedChannels{Runs: []*channel.Run{{ID: "wechat_x_m0", Channel: "wechat_x"}},
		Seen: map[string][]string{"wechat_x": {"m0"}}})
	pairing := "ou_example@100" // the hub's pairing below: its owner and when it paired
	_ = store.PutSetting(ctx, botStateKey, botState{Current: botTarget{Kind: targetMain}, Pairing: &pairing,
		Threads: map[string]*botThread{"om_old": {Target: botTarget{Kind: targetMain}}}})
	stored := func() map[string]string {
		vals := store.RawPrefix("")
		result := make(map[string]string, len(vals))
		for key, raw := range vals {
			result[key] = string(raw)
		}
		return result
	}
	before, writes := stored(), store.Puts()
	store.FailSettings(errors.New("database unavailable"))
	// The runs' machine is known: otherwise their watchers drop them (the machine left the configuration) while the
	// test is still looking.
	f := newFakeHub().withMachine()
	f.answerApp(AppChannels, ChannelsList, func(json.RawMessage) (any, error) {
		return map[string]any{"channels": []channel.View{{
			ID: "wechat_x", Kind: channel.KindIM, Source: channel.SourcePlugin,
			Installed: true, Enabled: true, State: channel.StateConnected,
		}}}, nil
	})
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_example", PairedAt: time.Unix(100, 0)}, nil
	})
	h := newServiceOn(t, f, store)
	lark := larkhost.InBuild(moduleswitch.Set{}) // the chat's parts need the lark module

	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("panicked while the state could not be read: %v", r)
			}
		}()
		err := h.ChannelReceive(ctx, ChannelReceive{Channel: "wechat_x", Message: []byte(`{"id":"m1","text":"示例"}`)})
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != CodeTryAgain {
			t.Fatalf("channels.receive while unreadable: %v, want %s", err, CodeTryAgain)
		}
		// A Feishu message is handed back to the hub to try again (it is not taken: nothing is written).
		if err := h.FeishuMessage(ctx, feishuEvent("om_new", "示例")); lark && (!errors.As(err, &re) || re.Code != CodeTryAgain) {
			t.Fatalf("a Feishu message while unreadable: %v, want %s", err, CodeTryAgain)
		}
		h.larkModule().RememberThread("om_bot", botTarget{Kind: targetMain}, "示例")
		h.larkModule().SetTarget(botTarget{Kind: targetAgent, MachineID: "server", SessionID: "s2"})
		h.channels().NoteConversation("wechat_x", "server", "s1")
		h.channels().Start(&channel.Run{ID: "wechat_x_m2", Channel: "wechat_x", MachineID: "server", SessionID: "s1"}, nil)
	}()
	if n := store.Puts() - writes; n != 0 {
		t.Fatalf("%d writes while the state could not be read", n)
	}
	for k, v := range stored() {
		if before[k] != v {
			t.Fatalf("%s changed while unreadable:\n before %s\n after  %s", k, before[k], v)
		}
	}

	// Readable again: what was stored is what is read, and a message is taken once.
	store.FailSettings(nil)
	if err := h.ChannelReceive(ctx, ChannelReceive{Channel: "wechat_x", Message: []byte(`{"id":"m0","text":"示例"}`)}); err != nil {
		t.Fatalf("a message seen before: %v", err)
	}
	if first, err := h.claimChannelMessage("wechat_x", "m3"); !first || err != nil {
		t.Fatalf("a new message: first %v, err %v", first, err)
	}
	// The run started while unreadable is kept next to the stored one, each with its own fields (the load used to
	// decode into the live run, under its watcher), and both are written back.
	runs := map[string]channel.Run{}
	for _, r := range h.channels().Runs("wechat_x") {
		runs[r.ID] = r
	}
	if r := runs["wechat_x_m0"]; r.Channel != "wechat_x" || r.MachineID != "" || r.SessionID != "" {
		t.Fatalf("the stored run: %+v (runs %+v)", r, runs)
	}
	if r := runs["wechat_x_m2"]; r.Channel != "wechat_x" || r.MachineID != "server" || r.SessionID != "s1" {
		t.Fatalf("the run started while unreadable: %+v (runs %+v)", r, runs)
	}
	var saved storedChannels
	_, _ = store.Setting(ctx, channelbook.StateKey, &saved)
	if len(saved.Runs) != 2 || !slices.Contains(saved.Seen["wechat_x"], "m0") {
		t.Fatalf("the stored state: %s", stored()[channelbook.StateKey])
	}
	var prefs map[string]*storedChannelPrefs
	_, _ = store.Setting(ctx, channelbook.Key, &prefs)
	if prefs["telegram"] == nil {
		t.Fatalf("the channels' settings: %s", stored()[channelbook.Key])
	}
	if !lark {
		return // the chat's state is the lark module's
	}
	if err := h.FeishuMessage(ctx, feishuEvent("om_new", "示例")); err != nil {
		t.Fatalf("a Feishu message once readable: %v", err)
	}
	if err := h.larkModule().Wait(ctx); err != nil {
		t.Fatal(err)
	}
	var bot botState
	_, _ = store.Setting(ctx, botStateKey, &bot)
	if !slices.Contains(bot.Seen, "om_new") || bot.Pairing == nil || *bot.Pairing != pairing || bot.Threads["om_old"] == nil {
		t.Fatalf("the chat's state: %s", stored()[botStateKey])
	}
}

// A permission card with no summary shows the call's input with every credential's value masked, as the summaries
// and the channels' approval text do (#4734, #4762): the card goes to a Feishu chat.
func TestFeishuPermissionCardWithoutSummaryMasksCredentials(t *testing.T) {
	needsLarkLayer(t) // the cards are the lark module's
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	s := newTestService(t, f)
	ix := proto.Interaction{ID: "p1", MachineID: "server", SessionID: "a1", Kind: proto.IxPermission, ToolName: "mcp__x__call",
		ToolInput: json.RawMessage(`{"api_key":"sk-live-123","repo":"demo","auth":{"password":"hunter2"}}`)}
	b, _ := json.Marshal(s.interactionCard(context.Background(), ix))
	if got := string(b); strings.Contains(got, "sk-live-123") || strings.Contains(got, "hunter2") || !strings.Contains(got, "demo") {
		t.Fatalf("card %s", got)
	}
}

// An MCP server asking to authorize or to fill in a form says on the card what it asks: its message, the link as a
// button; a form's fields by name only (filled in the app), no inputs in Feishu.
func TestFeishuElicitationCardSaysWhatItAsks(t *testing.T) {
	needsLarkLayer(t) // the cards are the lark module's
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	s := newTestService(t, f)
	ctx := context.Background()
	link := proto.Interaction{ID: "e1", MachineID: "server", SessionID: "a1", Kind: proto.IxElicitation,
		Elicitation: &proto.Elicitation{Mode: "url", Message: "登录 GitHub 授权这个 MCP 服务", URL: "https://github.com/login/device"}}
	b, _ := json.Marshal(s.interactionCard(ctx, link))
	got := string(b)
	if !strings.Contains(got, "登录 GitHub 授权这个 MCP 服务") || !strings.Contains(got, `"default_url":"https://github.com/login/device"`) ||
		!strings.Contains(got, "去授权") || !strings.Contains(got, "要你授权：") || strings.Contains(got, `"template":"grey"`) {
		t.Fatalf("link card %s", got)
	}
	if !strings.Contains(got, "将打开：") || !strings.Contains(got, "github.com") || !strings.Contains(got, "回到 Persona App 点确认") {
		t.Fatalf("link card host / confirm note %s", got)
	}
	// A link with a user in it reads as one site and opens another: refused, as the apps refuse it.
	for _, bad := range []string{"https://github.com@evil.example/login", "https://user:pw@example.com/", "https:///example.com", "https:example.com"} {
		ix := link
		ix.Elicitation = &proto.Elicitation{Mode: "url", Message: "登录 GitHub 授权", URL: bad}
		b, _ := json.Marshal(s.interactionCard(ctx, ix))
		if c := string(b); strings.Contains(c, "evil.example") || strings.Contains(c, "去授权") || strings.Contains(c, "将打开") {
			t.Fatalf("%q: %s", bad, c)
		}
	}
	// The button opens the link exactly as given.
	exact := link
	exact.Elicitation = &proto.Elicitation{Mode: "url", Message: "登录 GitHub 授权", URL: " https://example.com/a?b=c%20d "}
	b, _ = json.Marshal(s.interactionCard(ctx, exact))
	if c := string(b); !strings.Contains(c, `"https://example.com/a?b=c%20d"`) || !strings.Contains(c, "`example.com`") {
		t.Fatalf("target: %s", c)
	}
	form := proto.Interaction{ID: "e2", MachineID: "server", SessionID: "a1", Kind: proto.IxElicitation,
		Elicitation: &proto.Elicitation{Mode: "form", Message: "填写连接信息", URL: "javascript:alert(1)",
			RequestedSchema: json.RawMessage(`{"properties":{"token":{"title":"访问令牌","writeOnly":true},"host":{}}}`)}}
	b, _ = json.Marshal(s.interactionCard(ctx, form))
	got = string(b)
	if !strings.Contains(got, "填写连接信息") || !strings.Contains(got, "访问令牌") || !strings.Contains(got, "host") ||
		!strings.Contains(got, "到 Persona App 里填写") || strings.Contains(got, "javascript:") || strings.Contains(got, `"tag":"input"`) ||
		strings.Contains(got, "去授权") {
		t.Fatalf("form card %s", got)
	}
}

// A synced turn goes to Feishu whole, laid out like the bot's answers (more cards when long), where it came from and
// the open button under the last card only; a reply to any card goes back to that conversation.
func TestFeishuMirrorSendsTheWholeAnswer(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	f, posts := feishuHub("ou_a", time.Unix(100, 0))
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0), PublicURL: "https://hub.example.com", Features: FeishuFeatures{Main: true, Sync: true}}, nil
	})
	f.settings = &Settings{MachineID: "server", Main: "m1"}
	f.setSessions("server", proto.Session{SessionID: "m1", Assistant: true})
	long := "# 晚报\n\n" + strings.Repeat("今天做完了很多事情。\n\n", 700) + "| 项 | 状态 |\n| --- | --- |\n| a | 完成 |\n\n结尾这句在最后"
	f.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: "写晚报"}, proto.Item{Role: "assistant", Kind: proto.KindText, Text: long})
	s := newTestService(t, f)
	s.feishuMirror(context.Background(), "server", "m1")
	if len(*posts) < 2 {
		t.Fatalf("one card for a long answer: %d", len(*posts))
	}
	first, _ := (*posts)[0]["card"].(string)
	last, _ := (*posts)[len(*posts)-1]["card"].(string)
	if strings.Contains(first, `"button"`) || !strings.Contains(last, `"button"`) || !strings.Contains(last, "主对话") || !strings.Contains(last, "写晚报") {
		t.Fatalf("first %s\nlast %s", first, last)
	}
	if !strings.Contains(last, "结尾这句在最后") || !strings.Contains(last, `"tag":"table"`) || strings.Contains(last, "只发了开头") {
		t.Fatalf("not the whole answer: %s", last)
	}
	if !strings.Contains(first, "晚报") || !strings.Contains(first, `"header"`) {
		t.Fatalf("no header: %s", first)
	}
	if got := s.larkModule().Route("om_card", ""); got.Kind != targetPersona || got.SessionID != "m1" {
		t.Fatalf("thread %+v", got)
	}
}

// Without the hub's web address (no public_url) a card carries no "Open web version" button with an empty link, which does
// nothing and may get the whole card refused; a question card keeps its answer buttons. With one, the button is there.
func TestFeishuOpenButtonNeedsAWebAddress(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	for _, web := range []string{"", "persona://x", "https://hub.example.com/"} {
		f, posts := feishuHub("ou_a", time.Unix(100, 0))
		f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
			return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0), PublicURL: web, Features: FeishuFeatures{Main: true, Cards: true}}, nil
		})
		f.settings = &Settings{MachineID: "server", Main: "a1"} // the main conversation: Feishu drives it
		f.setSessions("server", proto.Session{SessionID: "a1", Assistant: true})
		s := newTestService(t, f)
		ix := proto.Interaction{ID: "ix_q", MachineID: "server", SessionID: "a1", Kind: proto.IxQuestion,
			Questions: []proto.Question{{Question: "用哪个？", Options: []proto.QuestionOption{{Label: "甲"}, {Label: "乙"}}}}}
		s.feishuInteraction(ix)
		if len(*posts) != 1 {
			t.Fatalf("%q: posts %v", web, *posts)
		}
		card, _ := (*posts)[0]["card"].(string)
		if !strings.Contains(card, `"甲"`) || !strings.Contains(card, `"乙"`) {
			t.Fatalf("%q: answer buttons gone: %s", web, card)
		}
		// The conversation's page is a real open_url button (never a dead multi_url entry inside a callback overflow).
		if err := botcard.ValidateOverflowActions(card); err != nil {
			t.Fatalf("%q: overflow invariant violated: %v\n%s", web, err, card)
		}
		if strings.Contains(card, `"multi_url"`) || strings.Contains(card, `"_open"`) {
			t.Fatalf("%q: dead overflow link in %s", web, card)
		}
		hasLink := strings.Contains(card, `"type":"open_url"`)
		if strings.Contains(card, `"default_url":""`) || strings.Contains(card, `"url":""`) || hasLink != strings.HasPrefix(web, "https://") {
			t.Fatalf("%q: link %v in %s", web, hasLink, card)
		}
		if hasLink && !strings.Contains(card, `"default_url":"https://hub.example.com/persona/a1"`) {
			t.Fatalf("link %s", card)
		}
	}
}

// A notify_user push goes to Feishu laid out like the bot's answers and whole: its title heads the first card, the
// open button is under the last only, and a long body is more cards instead of one Feishu refuses.
func TestFeishuPushIsLaidOutAndWhole(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	f, posts := feishuHub("ou_a", time.Unix(100, 0))
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0), PublicURL: "https://hub.example.com", Features: FeishuFeatures{Main: true, Pushes: true}}, nil
	})
	f.setSessions("server", proto.Session{SessionID: "m1", Assistant: true})
	s := newTestService(t, f)
	body := strings.Repeat("巡检一切正常。\n\n", 900) + "| 机器 | 状态 |\n| --- | --- |\n| a | 好 |\n\n最后一句"
	s.feishuPush("server", "m1", "巡检结果", body)
	if len(*posts) < 2 {
		t.Fatalf("one card for a long push: %d", len(*posts))
	}
	first, _ := (*posts)[0]["card"].(string)
	last, _ := (*posts)[len(*posts)-1]["card"].(string)
	if !strings.Contains(first, `"content":"巡检结果"`) || strings.Contains(first, "🔔") || !strings.Contains(first, `"content":"通知"`) ||
		strings.Contains(first, `"button"`) {
		t.Fatalf("first %s", first)
	}
	if !strings.Contains(last, `"button"`) || !strings.Contains(last, `"tag":"table"`) || !strings.Contains(last, "最后一句") {
		t.Fatalf("last %s", last)
	}
	for _, p := range *posts {
		if c, _ := p["card"].(string); len(c) > 30000 {
			t.Fatalf("card of %d bytes", len(c))
		}
	}
	if got := s.larkModule().Route("om_card", ""); got.Kind != targetPersona || got.SessionID != "m1" {
		t.Fatalf("thread %+v", got)
	}
}

// A held run's next turn starts from nothing: not the first turn's open calls, counters or subtasks.
func TestHeldRunsNextTurnStartsItsCountsAgain(t *testing.T) {
	s, _, _ := cotHub(t, false)
	r := bareCotRun(s)
	s.channels().Arrived("", r.MachineID, r.SessionID, []proto.Item{
		{Seq: 2, Kind: proto.KindToolUse, ToolUseID: "a", ToolName: "Read", ToolInput: json.RawMessage(`{"file_path":"/a.go"}`)},
		{Seq: 3, Kind: proto.KindToolUse, ToolUseID: "b", ToolName: "Task", ToolInput: json.RawMessage(`{"description":"查"}`)},
	})
	if v := s.runProgress(r); v.Calls != 2 || v.Read != 1 || len(v.Open) != 2 || len(v.Subs) != 1 {
		t.Fatalf("first turn: %+v", v)
	}
	finishRun(s, r, &channel.Result{Answer: "先答一部分", Held: true})
	if v := s.runProgress(r); v.Calls != 0 || v.Read != 0 || v.Edited != 0 || len(v.Open) != 0 || len(v.Subs) != 0 || v.SubsMore != 0 {
		t.Fatalf("second turn starts with %+v", v)
	}
}

// Messages sent to the bot one right after another go into the conversation in the order they came, and the one
// answer covering them replies to the last. Each used to be handled on its own: one slower to pass on (its reaction,
// a picture to download, a quote to read) was overtaken by the next, the conversation read them the wrong way round,
// and the answer for all of them went under the first message, the others folded into it.
func TestFeishuMessagesGoInInTheOrderTheyCame(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	f.settings = &Settings{MachineID: "server", Main: "m1"}
	f.answerApp(AppFeishu, FeishuReact, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		return map[string]any{"reaction_id": fmt.Sprint("rx_", m["message_id"])}, nil
	})
	f.answerApp(AppFeishu, FeishuUnreact, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	st := &memStore{}
	// Putting the "OnIt" reaction on om_1 blocks until om_2 and om_3 have arrived (Feishu slow to answer).
	react1Started := make(chan struct{}, 1)
	releaseReact1 := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(releaseReact1) })
	defer unblock()
	hub := &hubOver{Hub: f, appCall: func(ctx context.Context, p AppCall) (json.RawMessage, error) {
		if p.AppID == AppFeishu && p.Method == FeishuReact {
			var m map[string]any
			_ = json.Unmarshal(p.Params, &m)
			if m["message_id"] == "om_1" && m["emoji"] == "OnIt" {
				select {
				case react1Started <- struct{}{}:
				default:
				}
				<-releaseReact1
			}
		}
		return f.AppCall(ctx, p)
	}}
	s := withSettings(t, f, New(Options{Hub: hub, Store: func() Store { return st }, Logf: testLogf(t)}))
	ctx := context.Background()
	for _, m := range []struct{ id, text string }{{"om_1", "一"}, {"om_2", "二"}, {"om_3", "三"}} {
		raw, _ := json.Marshal(map[string]any{"message": map[string]any{"message_id": m.id, "chat_id": "oc_1", "chat_type": "p2p",
			"message_type": "text", "content": fmt.Sprintf(`{"text":%q}`, m.text)}})
		if err := s.FeishuMessage(ctx, FeishuMessage{Event: raw}); err != nil {
			t.Fatal(err)
		}
		if m.id == "om_1" {
			recvWithin(t, react1Started, 5*time.Second, "om_1 OnIt reaction to begin")
		}
	}
	unblock()
	// The fake records a send before its turn finishes folding the previous run.
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := s.larkModule().Wait(wait); err != nil {
		t.Fatalf("waiting for all three messages to finish: %v", err)
	}
	sent := func() []string {
		f.mu.Lock()
		defer f.mu.Unlock()
		var ids []string
		for _, c := range f.calls {
			if c.Method == DeviceSessionSendOnce {
				var p map[string]any
				_ = json.Unmarshal(c.Params, &p)
				ids = append(ids, fmt.Sprint(p["client_msg_id"]))
			}
		}
		return ids
	}
	waitUntil(t, func() bool { return len(sent()) == 3 })
	if got := strings.Join(sent(), " "); got != "feishu-om_1 feishu-om_2 feishu-om_3" {
		t.Fatalf("went in as %s", got)
	}
	waitUntil(t, func() bool { return len(s.channels().Runs(channel.Feishu)) == 1 })
	r := s.channels().Runs(channel.Feishu)[0]
	if r.ReplyTo != "om_3" || len(r.Folded) != 2 || r.Folded[0].ReplyTo != "om_1" || r.Folded[1].ReplyTo != "om_2" {
		t.Fatalf("the answer replies to %s, folded %+v", r.ReplyTo, r.Folded)
	}
	if got := strings.Join(r.MsgIDs, " "); got != "feishu-om_1 feishu-om_2 feishu-om_3" {
		t.Fatalf("msg ids %s", got)
	}
}

// A message that comes while the previous run's answer waits for a progress update to let go of it is not folded
// into that run: the answer goes out under the earlier message, and the later message's answer would carry it again.
func TestFeishuRunBeingAnsweredIsNotFolded(t *testing.T) {
	needsLarkLayer(t)
	s, posts, _ := cotHub(t, true)
	r := cotRun(s, func(r *channel.Run) { r.MsgIDs = []string{"feishu-m1"} })
	release, _ := liveTurn(s, r).HoldProgress() // a progress update is on it
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		finishRun(s, r, &channel.Result{Answer: "答一"})
	}()
	time.Sleep(50 * time.Millisecond) // the answer waits for the update
	next := &channel.Run{ID: "fb_m2", Channel: channel.Feishu, MachineID: "server", SessionID: "c1", ReplyTo: "om_m2", Label: "Persona",
		Started: time.Now(), MsgIDs: []string{"feishu-m2"}}
	started := make(chan struct{})
	go func() {
		defer close(started)
		s.channels().Start(next, nil)
	}()
	time.Sleep(50 * time.Millisecond)
	release()
	for _, ch := range []chan struct{}{finished, started} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out")
		}
	}
	kept, _ := s.channels().Run(next.ID)
	folded, ids := len(kept.Folded), kept.MsgIDs
	if folded != 0 || len(ids) != 1 {
		t.Fatalf("the next run took in the one being answered: %d folded, msg ids %v", folded, ids)
	}
	if len(*posts) != 1 || !strings.Contains((*posts)[0]["card"].(string), "答一") || (*posts)[0]["reply_to"] != "om_m1" {
		t.Fatalf("posts %v", *posts)
	}
}

// feishuEvent is the owner's text message id in the bot's chat, as feishu.message hands it over.
func feishuEvent(id, text string) FeishuMessage {
	raw, _ := json.Marshal(map[string]any{"message": map[string]any{"message_id": id, "chat_id": "oc_1", "chat_type": "p2p",
		"message_type": "text", "content": fmt.Sprintf(`{"text":%q}`, text)}})
	return FeishuMessage{Event: raw}
}

// A message that is not handled still passes the turn on: one redelivered, one taken when the bot's status could not
// be read (the hub hands it again), a command, one the chat may not send. The message after each goes in.
func TestFeishuMessageNotHandledPassesTheTurnOn(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	f.settings = &Settings{MachineID: "server", Main: "m1"}
	f.answerApp(AppFeishu, FeishuReact, func(json.RawMessage) (any, error) { return map[string]any{"reaction_id": "rx"}, nil })
	f.answerApp(AppFeishu, FeishuUnreact, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	f.answerApp(AppFeishu, FeishuText, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	st := &memStore{}
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	s.setLarkTiming("turn_wait", time.Hour) // a turn not passed on would hang the test, not wait it out
	ctx := context.Background()
	if err := s.FeishuMessage(ctx, feishuEvent("om_1", "一")); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return len(sentOnce(f)) == 1 })
	steps := []struct {
		what   string
		before func()
		ev     FeishuMessage
		failed bool
	}{
		{what: "redelivered", ev: feishuEvent("om_1", "一")},
		{what: "a command", ev: feishuEvent("om_help", "/help")},
		{what: "the bot's status unread", failed: true, ev: feishuEvent("om_x", "状态读不到"), before: func() {
			f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) { return nil, errors.New("hub away") })
		}},
		{what: "the chat may not send", ev: feishuEvent("om_off", "关着"), before: func() {
			f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
				return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0)}, nil
			})
		}},
	}
	for _, st := range steps {
		if st.before != nil {
			st.before()
		}
		if err := s.FeishuMessage(ctx, st.ev); (err != nil) != st.failed {
			t.Fatalf("%s: %v", st.what, err)
		}
	}
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0), Features: FeishuFeatures{Main: true}}, nil
	})
	if err := s.FeishuMessage(ctx, feishuEvent("om_2", "二")); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return len(sentOnce(f)) == 2 })
	if got := strings.Join(sentOnce(f), " "); got != "feishu-om_1 feishu-om_2" {
		t.Fatalf("went in as %s", got)
	}
}

// stuckHub is a fake hub's app calls (appCall): downloading message stuck's picture does not answer until let go.
type stuckHub struct {
	Hub     Hub
	stuck   string
	letGo   chan struct{}
	pending chan struct{}
}

func (h stuckHub) appCall(ctx context.Context, p AppCall) (json.RawMessage, error) {
	if p.AppID == AppFeishu && p.Method == FeishuResource {
		var m map[string]any
		_ = json.Unmarshal(p.Params, &m)
		if m["message_id"] == h.stuck {
			close(h.pending)
			select {
			case <-h.letGo:
			case <-ctx.Done():
			}
			return nil, errors.New("too slow")
		}
	}
	return h.Hub.AppCall(ctx, p)
}

// A message stuck before it goes into the conversation (a picture slow to download) holds the next one up only so
// long: the next goes in without it.
func TestFeishuStuckMessageHoldsTheNextOnlySoLong(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	f.settings = &Settings{MachineID: "server", Main: "m1"}
	f.answerApp(AppFeishu, FeishuReact, func(json.RawMessage) (any, error) { return map[string]any{"reaction_id": "rx"}, nil })
	f.answerApp(AppFeishu, FeishuUnreact, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	f.answerApp(AppFeishu, FeishuText, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	h := stuckHub{Hub: f, stuck: "om_pic", letGo: make(chan struct{}), pending: make(chan struct{})}
	defer close(h.letGo)
	st := &memStore{}
	s := withSettings(t, f, New(Options{Hub: &hubOver{Hub: f, appCall: h.appCall}, Store: func() Store { return st }, Logf: testLogf(t)}))
	s.setLarkTiming("turn_wait", 200*time.Millisecond)
	ctx := context.Background()
	pic, _ := json.Marshal(map[string]any{"message": map[string]any{"message_id": "om_pic", "chat_id": "oc_1", "chat_type": "p2p",
		"message_type": "image", "content": `{"image_key":"img_1"}`}})
	if err := s.FeishuMessage(ctx, FeishuMessage{Event: pic}); err != nil {
		t.Fatal(err)
	}
	<-h.pending
	if err := s.FeishuMessage(ctx, feishuEvent("om_2", "二")); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return len(sentOnce(f)) == 1 })
	if got := sentOnce(f)[0]; got != "feishu-om_2" {
		t.Fatalf("went in %s", got)
	}
}

// The Feishu bot's first message to a new conversation (/new, or no main conversation yet) goes in with
// assistant.send: no client message id. A second one sent before it is answered is folded in by startChannelRun; the
// one answer still holds the first message's answer (#4746).
func TestNewConversationsFirstMessageFoldedIsAnswered(t *testing.T) {
	f := newFakeHub().withMachine()
	h := &pagedHub{Hub: f, page: 3, items: []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "first"},
		{ID: "t2", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash"},
		{ID: "a3", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "first answer"},
		{ID: "u4", Seq: 4, Role: "user", Kind: proto.KindText, Text: "second", ClientMsgID: "feishu-om2"},
		{ID: "a5", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "second answer"},
		{ID: "d6", Seq: 6, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 5}},
	}}
	s := withSettings(t, f, New(Options{Hub: h, Store: func() Store { return &memStore{} }, Logf: testLogf(t)}))
	// As the lark module's message.go leaves it on its rt.isNew path, then as its session.send path does.
	s.channels().Start(&channel.Run{ID: "fb_om1", Channel: channel.Feishu, ReplyTo: "om1", MachineID: "server", SessionID: "s1",
		TargetKind: targetPersona, Started: time.Now().UTC(), Ext: map[string]string{}}, nil)
	s.channels().Start(&channel.Run{ID: "fb_om2", Channel: channel.Feishu, ReplyTo: "om2", MachineID: "server", SessionID: "s1",
		TargetKind: targetPersona, Base: 3, MsgIDs: []string{"feishu-om2"}, Probe: "second", Started: time.Now().UTC(),
		Ext: map[string]string{}}, nil)
	runs := s.channels().Runs(channel.Feishu)
	if len(runs) != 1 || runs[0].ID != "fb_om2" || len(runs[0].Folded) != 1 {
		t.Fatalf("runs %+v", runs)
	}
	rd, err := s.transcript(&runs[0]).ReadTurn(context.Background(), &runs[0])
	if err != nil || !rd.Found || rd.Answer != "first answer\n\nsecond answer" {
		t.Fatalf("%+v %v", rd, err)
	}
}
