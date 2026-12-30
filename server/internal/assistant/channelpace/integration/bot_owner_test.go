//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// These tests run the assistant on a real database, with the bot's channel served by its extension. What a program says
// carries the owner generation that program was started under.

// botHub is buttonHub with the bot's channel beside the ordinary one.
type botHub struct {
	buttonHub
	asks channel.Asks // how the bot's channel asks
}

func (h *botHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceDevicesList {
		return json.Marshal(map[string]any{"complete": true, "devices": []assistantwire.Device{{ID: machine, Name: "Worker", Online: true, Reachable: true}}})
	}
	return h.buttonHub.DeviceCall(ctx, call)
}

func (h *botHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsList {
		view := func(id string, asks channel.Asks) channel.View {
			return channel.View{ID: id, Name: id, Kind: channel.KindIM, Source: channel.SourcePlugin, Installed: true, State: channel.StateConnected,
				Capabilities: channel.Capabilities{MaxText: 4000, Asks: asks}, Features: []channel.Feature{{ID: channel.FeatureAsks, On: true}}}
		}
		return json.Marshal(map[string]any{"channels": []channel.View{view(channel.Feishu, h.asks), view("examplechat", channel.AsksText)}})
	}
	if call.AppID == assistant.AppFeishu && call.Method == assistantwire.FeishuStatusGet { // the built-in does not have it
		return json.Marshal(assistantwire.FeishuStatus{Enabled: true})
	}
	return h.buttonHub.AppCall(ctx, call)
}

type botWorld struct {
	t     *testing.T
	store *db.DB
	url   string
	to    assistant.Store // what the assistant gets, when it is not store
}

func newBotWorld(t *testing.T, opts ...db.OpenOption) *botWorld {
	t.Helper()
	if !botport.InBuild() {
		t.Skip("the lark module is not in this build")
	}
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	url, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	store, err := db.Open(t.Context(), url, db.ManagerSet, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	return &botWorld{t: t, store: store, url: url, to: store}
}

// hand gives the bot to each of owners in turn, and answers the generation it ends at.
func (w *botWorld) hand(owners ...capabilitywire.Owner) int64 {
	w.t.Helper()
	held, err := w.store.CapabilityTenure(w.t.Context(), "lark.bot")
	if err != nil {
		w.t.Fatal(err)
	}
	for _, to := range owners {
		id := map[capabilitywire.Owner]capabilitywire.SuccessorID{capabilitywire.OwnerExtension: "lark"}[to]
		if held, err = w.store.ChangeCapabilityOwner(w.t.Context(), "lark.bot", held, to, id, func(pgx.Tx) error { return nil }); err != nil {
			w.t.Fatal(err)
		}
	}
	return held.Generation
}

// rows is how many receipts and settings have words in them.
func (w *botWorld) rows(words string) (receipts, settings int) {
	w.t.Helper()
	conn, err := pgx.Connect(w.t.Context(), w.url)
	if err != nil {
		w.t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if err := conn.QueryRow(w.t.Context(), `SELECT (SELECT count(*) FROM plugin_channel_admissions r WHERE strpos(r::text, $1) > 0),
		(SELECT count(*) FROM settings s WHERE strpos(s::text, $1) > 0)`, words).Scan(&receipts, &settings); err != nil {
		w.t.Fatal(err)
	}
	return receipts, settings
}

// service is an assistant with one card up, asked in the bot's channel in the way asks says.
func (w *botWorld) service(asks channel.Asks) (*assistant.Service, *botHub) {
	w.t.Helper()
	h := &botHub{asks: asks, buttonHub: buttonHub{conversationHub: conversationHub{sent: map[string][]string{}}, calls: make(chan assistant.AppCall, 64),
		card: proto.Interaction{ID: "ix_1", MachineID: machine, SessionID: session, Kind: proto.IxPermission, ToolName: "example_tool", Summary: "make deploy", CreatedAt: time.Now().Round(0)}}}
	if err := w.store.PutSetting(w.t.Context(), "channels.state", map[string]any{"runs": []*channel.Run{{ID: "feishu_a1", Channel: channel.Feishu, MachineID: machine, SessionID: session,
		ReplyTo: "a1", MsgIDs: []string{"feishu-a1"}, Started: time.Now(), Seen: true}}}); err != nil {
		w.t.Fatal(err)
	}
	if err := w.store.PutSetting(w.t.Context(), "assistant", assistant.Settings{MachineID: machine, Main: session}); err != nil {
		w.t.Fatal(err)
	}
	return w.again(h), h
}

func (w *botWorld) again(h *botHub) *assistant.Service {
	s := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return w.to }, Logf: w.t.Logf})
	w.t.Cleanup(func() {
		if !eventually(w.t, 10*time.Second, func() bool { // what was taken is delivered in the background
			pending, err := w.store.PendingChannelAdmissions(context.Background())
			return err == nil && len(pending) == 0
		}) {
			w.t.Error("a message is still being delivered")
		}
		s.Close()
	})
	return s
}

func said(id, text string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"id": id, "text": text, "owner": true})
	return raw
}

func refusal(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// The bot goes to the built-in and back to the same extension. A message that the program from before still brings is kept
// nowhere, one without a generation neither; the one of the program that is there now is kept and answered. The other
// channels have no owner and are asked for none.
func TestAMessageOfAnEarlierOwnerIsKeptNowherePostgres(t *testing.T) {
	w := newBotWorld(t)
	old := w.hand(capabilitywire.OwnerExtension)
	now := w.hand(capabilitywire.OwnerBuiltin, capabilitywire.OwnerExtension)
	s, h := w.service(channel.AsksText)
	receive := func(ch, id string, from int64) error {
		return s.ChannelReceive(t.Context(), assistant.ChannelReceive{Channel: ch, Message: said(id, "words of "+id), OwnerGeneration: from})
	}
	for id, from := range map[string]int64{"om_old": old, "om_none": 0, "om_later": now + 1} {
		if err := receive(channel.Feishu, id, from); refusal(err) != assistantwire.CodeNotChannelOwner {
			t.Fatalf("%s: %v", id, err)
		}
		if receipts, settings := w.rows(id); receipts != 0 || settings != 0 {
			t.Fatalf("%s is in %d receipts and %d settings", id, receipts, settings)
		}
	}
	for ch, m := range map[string]struct {
		id   string
		from int64
	}{channel.Feishu: {"om_now", now}, "examplechat": {"m_1", 0}} {
		for range 2 { // delivered twice, taken once
			if err := receive(ch, m.id, m.from); err != nil {
				t.Fatalf("%s: %v", ch, err)
			}
		}
		if receipts, _ := w.rows(m.id); receipts != 1 {
			t.Fatalf("%s: %d receipts", ch, receipts)
		}
		if !eventually(t, 10*time.Second, func() bool {
			asks, _ := h.seen()
			n := 0
			for _, a := range asks {
				if text, _ := a["text"].(string); strings.Contains(text, "words of "+m.id) {
					n++
				}
			}
			return n == 1
		}) {
			t.Fatalf("%s: not given to the conversation once", ch)
		}
	}
	w.hand(capabilitywire.OwnerBuiltin)
	if err := receive(channel.Feishu, "om_after", now); refusal(err) != assistantwire.CodeNotChannelOwner {
		t.Fatalf("while the built-in has it: %v", err)
	}
	if receipts, settings := w.rows("om_after"); receipts != 0 || settings != 0 {
		t.Fatal("kept under the built-in")
	}
}

// asked is the question as the bot's channel got it; the ordinary channel, which has the same conversation, is asked too.
func (h *botHub) asked(t *testing.T) map[string]any {
	t.Helper()
	for end := time.After(10 * time.Second); ; {
		select {
		case call := <-h.calls: // an earlier question's message may change first
			var sent map[string]any
			if call.Method == assistant.ChannelsSend && json.Unmarshal(call.Params, &sent) == nil && sent["channel"] == channel.Feishu {
				return sent
			}
		case <-end:
			t.Fatal("nothing was asked")
		}
	}
}

// resolved are the answers that reached the card within d.
func (h *botHub) resolved(d time.Duration) (n int) {
	end := time.After(d)
	for {
		select {
		case call := <-h.calls:
			if call.Method == assistant.InteractionsResolve {
				return n + 1
			}
		case <-end:
			return n
		}
	}
}

// A button that the program from before still brings answers nothing. The same press from the program that is there now
// does.
func TestAPressOfAnEarlierOwnerAnswersNothingPostgres(t *testing.T) {
	w := newBotWorld(t)
	old := w.hand(capabilitywire.OwnerExtension)
	now := w.hand(capabilitywire.OwnerBuiltin, capabilitywire.OwnerExtension)
	s, h := w.service(channel.AsksButtons)
	s.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: h.card})
	ask, _ := h.asked(t)["ask"].(map[string]any)
	press := func(from int64) (wire.ChannelPressResult, error) {
		out, err := s.ChannelPress(t.Context(), func(v any) error {
			*v.(*assistantwire.ChannelPress) = assistantwire.ChannelPress{Channel: channel.Feishu, MessageID: "501", Token: ask["token"].(string), Button: "allow",
				Action: "oa_1", OwnerGeneration: from}
			return nil
		})
		r, _ := out.(wire.ChannelPressResult)
		return r, err
	}
	for _, from := range []int64{old, 0, now + 1} {
		if r, err := press(from); refusal(err) != assistantwire.CodeNotChannelOwner {
			t.Fatalf("generation %d: %+v %v", from, r, err)
		}
	}
	if n := h.resolved(300 * time.Millisecond); n != 0 {
		t.Fatal("an earlier owner's press answered the card")
	}
	if r, err := press(now); err != nil || r.Status != wire.ChannelPressStatusAnswered {
		t.Fatalf("now: %+v %v", r, err)
	}
	if n := h.resolved(10 * time.Second); n != 1 {
		t.Fatal("the card was not answered")
	}
}

// A typed answer was kept while its owner had the bot, and the bot changed hands before it was looked at. It answers
// nothing: not the question then, and not once the same extension is back. Under the owner it came from it does.
func TestATypedAnswerCountsOnlyFromItsOwnerPostgres(t *testing.T) {
	for name, away := range map[string][]capabilitywire.Owner{"still the owner": nil, "away": {capabilitywire.OwnerBuiltin},
		"away and back": {capabilitywire.OwnerBuiltin, capabilitywire.OwnerExtension}} {
		t.Run(name, func(t *testing.T) {
			w := newBotWorld(t)
			from := w.hand(capabilitywire.OwnerExtension)
			s, h := w.service(channel.AsksText)
			s.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: h.card})
			if text, _ := h.asked(t)["text"].(string); !strings.Contains(text, "make deploy") {
				t.Fatalf("asked %q", text)
			}
			if !eventually(t, 10*time.Second, func() bool { _, settings := w.rows("ix_1"); return settings > 0 }) {
				t.Fatal("the question is not saved")
			}
			s.Close()
			payload, _ := json.Marshal(map[string]any{"accepted_at": time.Now().UTC(), "Message": said("om_answer", "allow"), "Action": "oa_1", "owner_generation": from})
			seq, err := w.store.InsertChannelAdmission(t.Context(), db.ChannelAdmission{ChannelAdmissionRef: db.ChannelAdmissionRef{Channel: channel.Feishu}, MessageID: "om_answer", Payload: payload}, nil)
			if err != nil {
				t.Fatal(err)
			}
			w.hand(away...)
			s = w.again(h)
			run, stop := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { s.Run(run); close(done) }()
			t.Cleanup(func() { stop(); <-done })
			want := assistantwire.ChannelDelivered
			if away != nil {
				want = assistantwire.ChannelFailed
			}
			var row db.ChannelAdmission
			if !eventually(t, 20*time.Second, func() bool {
				row, err = w.store.ChannelAdmission(t.Context(), seq)
				return err == nil && row.State != assistantwire.ChannelAccepted
			}) || row.State != want {
				t.Fatalf("the message ended %q, %v, want %q", row.State, err, want)
			}
			if n := h.resolved(300 * time.Millisecond); (n == 1) != (away == nil) {
				t.Fatalf("%d answers reached the card", n)
			}
		})
	}
}

// turning is the database, which can do something else right after the assistant asked it who the owner is, and can fail to
// keep an answer.
type turning struct {
	*db.DB
	asked atomic.Pointer[func()]
	taken atomic.Pointer[func()] // the same once a message's answer was kept
	fail  atomic.Int32           // so many answers are not kept
}

// once does what is waiting in then, the first time.
func once(then *atomic.Pointer[func()]) {
	if do := then.Swap(nil); do != nil {
		(*do)()
	}
}

func (s *turning) PutSettingsAsOwner(ctx context.Context, hold capabilitywire.Hold, values map[string]any) error {
	if len(values) > 0 && s.fail.Add(-1) >= 0 {
		return errors.New("synthetic outage")
	}
	err := s.DB.PutSettingsAsOwner(ctx, hold, values)
	if len(values) == 0 {
		once(&s.asked)
	}
	return err
}

func (s *turning) UpdateChannelAdmission(ctx context.Context, r db.ChannelAdmission, values map[string]any, expected map[string]int64) (bool, error) {
	if r.Hold != nil && s.fail.Add(-1) >= 0 {
		return false, errors.New("synthetic outage")
	}
	saved, err := s.DB.UpdateChannelAdmission(ctx, r, values, expected)
	if r.Hold != nil {
		once(&s.taken)
	}
	return saved, err
}

func (h *botHub) severalQuestions() {
	h.card.Kind, h.card.ToolName, h.card.Summary = proto.IxQuestion, "", ""
	for _, q := range []string{"Color?", "Size?"} {
		h.card.Questions = append(h.card.Questions, proto.Question{Question: q, Options: []proto.QuestionOption{{Label: q + " one"}, {Label: q + " two"}}})
	}
}

// kept is the bot's question as the database has it.
func (w *botWorld) kept() channel.Ask {
	w.t.Helper()
	var state struct {
		Asks []channel.Ask `json:"asks"`
	}
	if _, err := w.store.Setting(w.t.Context(), "channels.state", &state); err != nil {
		w.t.Fatal(err)
	}
	for _, a := range state.Asks {
		if a.Channel == channel.Feishu {
			return a
		}
	}
	return channel.Ask{Step: -1}
}

func (w *botWorld) atStep(step, answers int) {
	w.t.Helper()
	var a channel.Ask
	if !eventually(w.t, 10*time.Second, func() bool { a = w.kept(); return a.Step == step && len(a.Answers) == answers }) {
		w.t.Fatalf("kept at step %d with %v, want step %d with %d answers", a.Step, a.Answers, step, answers)
	}
}

func pressing(t *testing.T, s *assistant.Service, sent map[string]any, button string, from int64) (wire.ChannelPressResult, error) {
	t.Helper()
	ask, _ := sent["ask"].(map[string]any)
	token, _ := ask["token"].(string)
	out, err := s.ChannelPress(t.Context(), func(v any) error {
		*v.(*assistantwire.ChannelPress) = assistantwire.ChannelPress{Channel: channel.Feishu, MessageID: "501", Token: token, Button: button, Action: "oa_1", OwnerGeneration: from}
		return nil
	})
	r, _ := out.(wire.ChannelPressResult)
	return r, err
}

// One of several questions is answered with a button. The answer is kept from the owner alone, also when the bot goes away
// and comes back after the press was let in; an answer that is not kept is not taken, and nothing more is asked.
func TestAPressedStepIsKeptFromItsOwnerAlonePostgres(t *testing.T) {
	w := newBotWorld(t)
	store := &turning{DB: w.store}
	w.to = store
	old := w.hand(capabilitywire.OwnerExtension)
	now := w.hand(capabilitywire.OwnerBuiltin, capabilitywire.OwnerExtension)
	s, h := w.service(channel.AsksButtons)
	h.severalQuestions()
	s.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: h.card})
	sent := h.asked(t)
	if !eventually(t, 10*time.Second, func() bool { return w.kept().MessageID != "" }) {
		t.Fatal("the question is not saved")
	}
	if r, err := pressing(t, s, sent, "o0", old); refusal(err) != assistantwire.CodeNotChannelOwner {
		t.Fatalf("from before: %+v %v", r, err)
	}
	store.asked.Store(new(func() { now = w.hand(capabilitywire.OwnerBuiltin, capabilitywire.OwnerExtension) }))
	if r, err := pressing(t, s, sent, "o0", now); err != nil || r.Status != wire.ChannelPressStatusRefused {
		t.Fatalf("while the bot changed hands: %+v %v", r, err)
	}
	if r, err := pressing(t, s, sent, "o0", now); err != nil || r.Status != wire.ChannelPressStatusOver {
		t.Fatalf("old card revived: %+v %v", r, err)
	}
	s.Close()
	s = w.again(h)
	s.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: h.card})
	sent = h.asked(t)
	if !eventually(t, 10*time.Second, func() bool { return w.kept().OwnerGeneration == now }) {
		t.Fatal("no replacement card")
	}
	store.fail.Store(1)
	if r, err := pressing(t, s, sent, "o0", now); err != nil || r.Status != wire.ChannelPressStatusRefused {
		t.Fatalf("not kept: %+v %v", r, err)
	}
	if a := w.kept(); a.Step != 0 || len(a.Answers) != 0 {
		t.Fatalf("kept %+v", a)
	}
	if r, err := pressing(t, s, sent, "o1", now); err != nil || r.Status != wire.ChannelPressStatusAnswered {
		t.Fatalf("now: %+v %v", r, err)
	}
	w.atStep(1, 1)
	if a := w.kept(); a.Answers["Color?"] != "Color? two" {
		t.Fatalf("kept %v", a.Answers)
	}
	if text, _ := h.asked(t)["text"].(string); !strings.Contains(text, "Size?") {
		t.Fatalf("asked %q next", text)
	}
}

// The bot goes away after a press was let in and before its answer is given: the card is not answered.
func TestTheLastAnswerAsksForItsOwnerAgainPostgres(t *testing.T) {
	w := newBotWorld(t)
	store := &turning{DB: w.store}
	w.to = store
	from := w.hand(capabilitywire.OwnerExtension)
	s, h := w.service(channel.AsksButtons)
	s.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: h.card})
	sent := h.asked(t)
	store.asked.Store(new(func() { w.hand(capabilitywire.OwnerBuiltin) }))
	if r, err := pressing(t, s, sent, "allow", from); err != nil || r.Status != wire.ChannelPressStatusRefused {
		t.Fatalf("while the bot went away: %+v %v", r, err)
	}
	if n := h.resolved(300 * time.Millisecond); n != 0 {
		t.Fatal("the card was answered")
	}
}

// The same with the last of several questions: the refused choice is not kept with the answers before it, also not when an
// ordinary channel's message saves the channels' state next.
func TestARefusedLastChoiceIsKeptNowherePostgres(t *testing.T) {
	w := newBotWorld(t)
	store := &turning{DB: w.store}
	w.to = store
	from := w.hand(capabilitywire.OwnerExtension)
	s, h := w.service(channel.AsksButtons)
	h.severalQuestions()
	s.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: h.card})
	sent := h.asked(t)
	if !eventually(t, 10*time.Second, func() bool { return w.kept().MessageID != "" }) {
		t.Fatal("the question is not saved")
	}
	if r, err := pressing(t, s, sent, "o0", from); err != nil || r.Status != wire.ChannelPressStatusAnswered {
		t.Fatalf("first: %+v %v", r, err)
	}
	last := h.asked(t)
	store.asked.Store(new(func() { w.hand(capabilitywire.OwnerBuiltin) }))
	if r, err := pressing(t, s, last, "q1_o1", from); err != nil || r.Status != wire.ChannelPressStatusRefused {
		t.Fatalf("while the bot went away: %+v %v", r, err)
	}
	if err := s.ChannelReceive(t.Context(), assistant.ChannelReceive{Channel: "examplechat", Message: said("m_next", "hello")}); err != nil {
		t.Fatal(err)
	}
	if _, settings := w.rows("m_next"); settings == 0 {
		t.Fatal("the ordinary message saved no state")
	}
	if a := w.kept(); a.Step != 1 || len(a.Answers) != 1 || a.Answers["Color?"] != "Color? one" {
		t.Fatalf("kept at step %d: %v", a.Step, a.Answers)
	}
}

// The same with words: the answer and the receipt of its message are kept together, or neither. One that could not be kept
// is tried again and taken once.
func TestATypedStepIsKeptWithItsReceiptPostgres(t *testing.T) {
	for name, c := range map[string]struct {
		away  []capabilitywire.Owner
		fails int32
		after bool
	}{"still the owner": {}, "not kept at first": {fails: 1}, "away once it is kept": {after: true},
		"away and back": {away: []capabilitywire.Owner{capabilitywire.OwnerBuiltin, capabilitywire.OwnerExtension}}} {
		t.Run(name, func(t *testing.T) {
			w := newBotWorld(t)
			store := &turning{DB: w.store}
			w.to = store
			from := w.hand(capabilitywire.OwnerExtension)
			s, h := w.service(channel.AsksText)
			h.severalQuestions()
			s.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: h.card})
			h.asked(t)
			w.atStep(0, 0)
			s.Close()
			payload, _ := json.Marshal(map[string]any{"accepted_at": time.Now().UTC(), "Message": said("om_answer", "2"), "Action": "oa_1", "owner_generation": from})
			seq, err := w.store.InsertChannelAdmission(t.Context(), db.ChannelAdmission{ChannelAdmissionRef: db.ChannelAdmissionRef{Channel: channel.Feishu}, MessageID: "om_answer", Payload: payload}, nil)
			if err != nil {
				t.Fatal(err)
			}
			w.hand(c.away...)
			store.fail.Store(c.fails)
			if c.after {
				store.taken.Store(new(func() { w.hand(capabilitywire.OwnerBuiltin) }))
			}
			s = w.again(h)
			run, stop := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { s.Run(run); close(done) }()
			t.Cleanup(func() { stop(); <-done })
			want, step := assistantwire.ChannelDelivered, 1
			if c.away != nil {
				want, step = assistantwire.ChannelFailed, 0
			}
			var row db.ChannelAdmission
			if !eventually(t, 30*time.Second, func() bool {
				row, err = w.store.ChannelAdmission(t.Context(), seq)
				return err == nil && row.State != assistantwire.ChannelAccepted
			}) || row.State != want {
				t.Fatalf("the message ended %q, %v, want %q", row.State, err, want)
			}
			w.atStep(step, step)
			if n := h.resolved(300 * time.Millisecond); n != 0 {
				t.Fatal("the card was answered after one of its questions")
			}
		})
	}
}

// With one connection to the database a press and an answer of the bot's channel go through: nothing keeps it while it
// asks for another.
func TestTheBotsAnswersNeedOneConnectionPostgres(t *testing.T) {
	w := newBotWorld(t, db.WithMaxConns(1))
	from := w.hand(capabilitywire.OwnerExtension)
	s, h := w.service(channel.AsksButtons)
	h.severalQuestions()
	s.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: h.card})
	sent := h.asked(t)
	if !eventually(t, 10*time.Second, func() bool { return w.kept().MessageID != "" }) {
		t.Fatal("the question is not saved")
	}
	began := time.Now()
	if r, err := pressing(t, s, sent, "o0", from); err != nil || r.Status != wire.ChannelPressStatusAnswered {
		t.Fatalf("first: %+v %v after %v", r, err, time.Since(began))
	}
	if r, err := pressing(t, s, h.asked(t), "q1_o1", from); err != nil || r.Status != wire.ChannelPressStatusAnswered {
		t.Fatalf("last: %+v %v after %v", r, err, time.Since(began))
	}
	if n := h.resolved(5 * time.Second); n != 1 || time.Since(began) > 5*time.Second {
		t.Fatalf("%d answers after %v", n, time.Since(began))
	}

	w = newBotWorld(t, db.WithMaxConns(1))
	from = w.hand(capabilitywire.OwnerExtension)
	s, h = w.service(channel.AsksText)
	s.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: h.card})
	h.asked(t)
	w.atStep(0, 0)
	if err := s.ChannelReceive(t.Context(), assistant.ChannelReceive{Channel: channel.Feishu, Message: said("om_typed", "allow"), Action: "oa_2", OwnerGeneration: from}); err != nil {
		t.Fatal(err)
	}
	if n := h.resolved(5 * time.Second); n != 1 {
		t.Fatal("the typed answer did not reach the card")
	}
}

func TestCurrentProgramCannotPressOldCardPostgres(t *testing.T) {
	w := newBotWorld(t)
	from := w.hand(capabilitywire.OwnerExtension)
	s, h := w.service(channel.AsksButtons)
	s.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: h.card})
	sent := h.asked(t)
	if !eventually(t, 10*time.Second, func() bool { return w.kept().MessageID != "" }) {
		t.Fatal("no saved card")
	}
	ask := sent["ask"].(map[string]any)
	_, err := s.ChannelPress(t.Context(), func(v any) error {
		*v.(*assistantwire.ChannelPress) = assistantwire.ChannelPress{Channel: channel.Feishu, MessageID: "different", Token: ask["token"].(string), Button: "allow", Action: "oa_1", OwnerGeneration: from}
		return nil
	})
	if err != nil || h.resolved(100*time.Millisecond) != 0 {
		t.Fatal("wrong message counted", err)
	}
	now := w.hand(capabilitywire.OwnerBuiltin, capabilitywire.OwnerExtension)
	if r, err := pressing(t, s, sent, "allow", now); err != nil || r.Status != wire.ChannelPressStatusOver || h.resolved(100*time.Millisecond) != 0 {
		t.Fatalf("previous card counted: %+v %v", r, err)
	}
}
