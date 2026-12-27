//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCarriedMainStartIgnoresUnnamedServiceTier(t *testing.T) {
	ctx := context.Background()
	s, f := pickFixture(t)
	if r := putPick(t, s, "main", `{"launcher":"cx","model":"gpt-5","effort":"low"}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	if _, err := s.mainConversation().Clear(ctx, ""); err != nil {
		t.Fatal(err)
	}
	code, _ := startConv(t, s, `{"prompt":"hi","main":true,"service_tier":"priority"}`)
	p := f.lastSend(t)
	// The tier belonged to a setup the client did not name. The carried pick still runs, but never inherits that tier.
	if code != 200 || p["launcher"] != "cx" || p["model"] != "gpt-5" || p["effort"] != "low" || p["service_tier"] != nil {
		t.Fatalf("under-specified Fast reached the carried pick: %d %v", code, p)
	}
}

func TestBusHelloNamesAssistantStartServiceTier(t *testing.T) {
	b := NewBusHub(BusOptions{Hub: "http://[fd00::20]:18660", Token: "t"})
	p, _ := b.client.HelloParams().(map[string]any)
	caps, _ := p["capabilities"].([]string)
	if !slices.Contains(caps, assistantwire.CapabilityAssistantStartServiceTier) {
		t.Fatalf("manager does not advertise first-message Fast: %v", caps)
	}
}

// A pick is kept with the conversation: the route answers it, the snapshot carries it to every device as model_pick,
// and DELETE goes back to following the default (twice is no error).
func TestModelPickIsKeptAndCleared(t *testing.T) {
	s, f := pickFixture(t)
	r := putPick(t, s, "main", `{"launcher":" cx ","model":"gpt-5","effort":"high"}`)
	if r.Code != 200 {
		t.Fatalf("PUT: %d %s", r.Code, r.Body.String())
	}
	var out struct {
		OK        bool             `json:"ok"`
		ModelPick *proto.ModelPick `json:"model_pick"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil || !out.OK || out.ModelPick == nil ||
		*out.ModelPick != (proto.ModelPick{Launcher: "cx", Model: "gpt-5", Effort: "high"}) {
		t.Fatalf("PUT answer: %s %v", r.Body.String(), err)
	}
	view := func() *proto.ModelPick {
		for _, v := range f.lastSnapshot().Sessions {
			if v.SessionID == "main" {
				return v.ModelPick
			}
		}
		return nil
	}
	if p := view(); p == nil || p.Launcher != "cx" || p.Model != "gpt-5" || p.Effort != "high" || f.lastSnapshot().Partial {
		t.Fatalf("snapshot: %+v", p)
	}
	if raw, _ := json.Marshal(proto.Session{SessionID: "main", ModelPick: view()}); !strings.Contains(string(raw), `"model_pick":{"launcher":"cx","model":"gpt-5","effort":"high"}`) {
		t.Fatalf("conversation JSON: %s", raw)
	}
	// The book is in the store: a restarted manager has it.
	again := newServiceOn(t, f, s.store())
	if p, ok := again.models().ModelPickOf(context.Background(), "server", "main"); !ok || p.Launcher != "cx" {
		t.Fatalf("after a restart: %+v %v", p, ok)
	}
	for range 2 {
		if r := request(s, "DELETE", "/api/v1/assistant/conversations/main/model", ""); r.Code != 200 {
			t.Fatalf("DELETE: %d %s", r.Code, r.Body.String())
		}
	}
	if p := view(); p != nil {
		t.Fatalf("still picked: %+v", p)
	}
	// Any assistant conversation keeps its own pick (#9248), side by side with the main one's; an Agent's PUT is refused.
	if r := putPick(t, s, "side", `{"launcher":"claude","model":"opus"}`); r.Code != 200 {
		t.Fatalf("side pick: %d %s", r.Code, r.Body.String())
	}
	if picks, _ := s.models().ModelPicksSet(); len(picks) != 1 || picks["side"].Model != "opus" {
		t.Fatalf("the side pick: %v", picks)
	}
	if r := putPick(t, s, "agent", `{"launcher":"claude"}`); r.Code != 400 {
		t.Fatalf("an Agent's pick: %d %s", r.Code, r.Body.String())
	}
}

// Every kind of assistant conversation — a leader, the background supervisor, a scheduled task's, a one-off one — runs
// its next message on its own pick and the snapshot publishes the same pick, so what the apps show is what runs
// (#9248, #6911's concern). Clearing it goes back to following the default / what it started with; another
// conversation is untouched either way.
func TestEveryAssistantConversationRunsOnItsOwnPick(t *testing.T) {
	s, f := pickFixture(t)
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead"} })
	f.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Launcher: "gw"},
		proto.Session{SessionID: "side", Assistant: true, Launcher: "cx", Model: "gpt-5"},
		proto.Session{SessionID: "lead", Assistant: true, Launcher: "gw"})
	shown := func(sid string) *proto.ModelPick {
		for _, v := range f.lastSnapshot().Sessions {
			if v.SessionID == sid {
				return v.ModelPick
			}
		}
		return nil
	}
	if p, err := send(t, s, "lead", map[string]any{}); err != nil || p["launcher"] != "gw" {
		t.Fatalf("a leader follows the default before it picks: %v %v", p, err)
	}
	// Native claude cannot resume a transcript in gw's managed profile: that pick takes a switch with a handoff (#33900).
	if r := putPick(t, s, "lead", `{"launcher":"claude"}`); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), `"reason":"explicit_switch_required"`) || shown("lead") != nil {
		t.Fatalf("PUT lead out of gw's profile: %d %s", r.Code, r.Body.String())
	}
	f.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Launcher: "gw"},
		proto.Session{SessionID: "side", Assistant: true, Launcher: "cx", Model: "gpt-5"},
		proto.Session{SessionID: "lead", Assistant: true, Launcher: "claude"}) // lead's session now runs on native claude
	for _, sid := range []string{"lead", "side"} {
		if r := putPick(t, s, sid, `{"launcher":"claude","model":"opus","effort":"high"}`); r.Code != 200 {
			t.Fatalf("PUT %s: %d %s", sid, r.Code, r.Body.String())
		}
		p, err := send(t, s, sid, map[string]any{})
		if err != nil || p["launcher"] != "claude" || p["model"] != "opus" || p["effort"] != "high" || p["model_fingerprint"] == nil {
			t.Fatalf("%s runs on its pick: %v %v", sid, p, err)
		}
		if pick := shown(sid); pick == nil || pick.Launcher != "claude" || pick.Model != "opus" {
			t.Fatalf("%s shows %+v, not what runs", sid, pick)
		}
	}
	if p, err := send(t, s, "main", map[string]any{}); err != nil || p["launcher"] != "gw" || shown("main") != nil {
		t.Fatalf("main has no pick of its own: %v %v %+v", p, err, shown("main"))
	}
	if r := request(s, "DELETE", "/api/v1/assistant/conversations/lead/model", ""); r.Code != 200 {
		t.Fatalf("DELETE lead: %d %s", r.Code, r.Body.String())
	}
	if p, err := send(t, s, "lead", map[string]any{}); err != nil || p["launcher"] != "gw" || p["model"] != nil || shown("lead") != nil {
		t.Fatalf("a leader back on the default: %v %v %+v", p, err, shown("lead"))
	}
	if p, err := send(t, s, "side", map[string]any{}); err != nil || p["launcher"] != "claude" || p["model"] != "opus" {
		t.Fatalf("side kept its pick: %v %v", p, err)
	}
}

// A message that picks nothing runs on the main conversation's pick; one that picks a launcher or a model (an older
// app) runs on that; an effort sent with the message wins over the pick's. Another assistant conversation runs on its
// own pick the same way (#9248), and on what it started with until it has one.
func TestSendRunsOnThePick(t *testing.T) {
	s, _ := pickFixture(t)
	if r := putPick(t, s, "main", `{"launcher":"cx","model":"gpt-5","effort":"high"}`); r.Code != 200 {
		t.Fatalf("PUT main: %d %s", r.Code, r.Body.String())
	}
	p, err := send(t, s, "main", map[string]any{})
	if err != nil || p["launcher"] != "cx" || p["model"] != "gpt-5" || p["effort"] != "high" || p["model_fingerprint"] == nil {
		t.Fatalf("main on its pick: %v %v", p, err)
	}
	if p, err := send(t, s, "side", map[string]any{}); err != nil || p["launcher"] != "cx" {
		t.Fatalf("side runs on what it started with until it picks: %v %v", p, err)
	}
	if r := putPick(t, s, "side", `{"launcher":"claude","model":"opus"}`); r.Code != 200 {
		t.Fatalf("PUT side: %d %s", r.Code, r.Body.String())
	}
	if p, err := send(t, s, "side", map[string]any{}); err != nil || p["launcher"] != "claude" || p["model"] != "opus" {
		t.Fatalf("side on its own pick: %v %v", p, err)
	}
	if p, err := send(t, s, "main", map[string]any{"effort": "low"}); err != nil || p["launcher"] != "cx" || p["effort"] != "low" {
		t.Fatalf("the message's effort: %v %v", p, err)
	}
	if p, err := send(t, s, "main", map[string]any{"launcher": "claude"}); err != nil || p["launcher"] != "claude" || p["model"] != nil {
		t.Fatalf("a message's own launcher: %v %v", p, err)
	}
	if p, err := send(t, s, "main", map[string]any{"model": "sonnet"}); err != nil || p["launcher"] != "gw" || p["model"] != "sonnet" {
		t.Fatalf("a message's own model (the default launcher, as before): %v %v", p, err)
	}
	if r := request(s, "DELETE", "/api/v1/assistant/conversations/main/model", ""); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	if p, err := send(t, s, "main", map[string]any{}); err != nil || p["launcher"] != "gw" || p["model"] != nil {
		t.Fatalf("back on the default: %v %v", p, err)
	}
}

// The route refuses what could never run: a launcher out of the computer's device scope or missing there (with the
// codes the apps act on), one that can't run the assistant, a model that is no id or a launcher that takes none, an
// effort no agent knows, a read-only device. A conversation that is no assistant conversation — an Agent, an unknown
// id — gets the not-an-assistant-conversation refusal before any launcher check; an unknown machine still 404s first.
func TestModelPickRefusals(t *testing.T) {
	s, f := pickFixture(t)
	f.modelsLocked = map[string]string{"cx": "it passes --model itself"}
	f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, params json.RawMessage) (any, error) {
		var p struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(params, &p)
		res := proto.LauncherModels{Agent: launcherAgent(p.Name), Models: []proto.AgentModel{}, Locked: f.modelsLocked[p.Name]}
		if p.Name == "agy-rt" {
			res.Agent = "agy" // an agent the node starts with no model
		}
		return res, nil
	})
	notAssistant := "Only an assistant conversation"
	for _, c := range []struct {
		name, sid, body string
		status          int
		code, words     string
	}{
		{"out of scope", "main", `{"launcher":"far"}`, 409, proto.CodeLauncherOutOfScope, "far stays with the Persona server"},
		{"own sign-in", "main", `{"launcher":"own"}`, 409, proto.CodeLauncherOwnService, "own"},
		{"missing", "main", `{"launcher":"gone"}`, 409, proto.CodeLauncherMissing, "“gone”"},
		{"can't run the assistant", "main", `{"launcher":"cc-relay"}`, 400, "", "can’t run assistant chats"},
		{"no launcher", "main", `{"model":"opus"}`, 400, "", "Choose a model provider"},
		{"no model id", "main", `{"launcher":"claude","model":"-rf"}`, 400, "", "-rf"},
		{"locked", "main", `{"launcher":"cx","model":"gpt-5"}`, 400, "", "sets its own model"},
		{"takes no model", "main", `{"launcher":"agy-rt","model":"m"}`, 400, "", "doesn’t take a model choice"},
		{"effort", "main", `{"launcher":"claude","effort":"turbo"}`, 400, "", "turbo"},
		{"an Agent conversation", "agent", `{"launcher":"claude"}`, 400, "", notAssistant},
		{"an unknown conversation", "nope", `{"launcher":"claude"}`, 400, "", notAssistant},
		{"unknown machine", "side", `{"launcher":"claude","machine_id":"elsewhere"}`, 404, "", "unknown machine"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := putPick(t, s, c.sid, c.body)
			code, words := errorBody(t, r)
			if r.Code != c.status || c.code != "" && code != c.code || !strings.Contains(words, c.words) {
				t.Fatalf("%d %s", r.Code, r.Body.String())
			}
		})
	}
	if _, ok := s.models().ModelPicksSet(); !ok {
		t.Fatal("book unreadable")
	}
	if picks, _ := s.models().ModelPicksSet(); len(picks) != 0 {
		t.Fatalf("a refused pick was kept: %v", picks)
	}
	// Without the launcher list nothing is refused on a guess, and a typed model the list lacks is kept (#1644).
	f.modelsLocked = nil
	if r := putPick(t, s, "main", `{"launcher":"cx","model":"vendor/typed-1"}`); r.Code != 200 {
		t.Fatalf("typed model: %d %s", r.Code, r.Body.String())
	}

	// A guest conversation is an assistant conversation like the others, and being a guest changes nothing.
	if err := s.guestSet(context.Background(), "server", "side", []string{"x"}); err != nil {
		t.Fatal(err)
	}
	if r := putPick(t, s, "side", `{"launcher":"claude"}`); r.Code != 200 {
		t.Fatalf("guest: %d %s", r.Code, r.Body.String())
	}
	if picks, _ := s.models().ModelPicksSet(); len(picks) != 2 { // the typed-model pick on "main" above and the guest's
		t.Fatalf("picks: %v", picks)
	}

	for _, method := range []string{"PUT", "DELETE"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/api/v1/assistant/conversations/main/model", strings.NewReader(`{"launcher":"claude"}`))
		req.Header.Set(RoleHeader, "read")
		s.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("read-only %s: %d %s", method, w.Code, w.Body.String())
		}
	}
}

// A pick that can't run any more refuses the message with why (the codes the hub words and the apps act on) and is
// never swapped for another launcher; the default's own fallback stays as it was.
func TestSendRefusesAPickThatCantRun(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		launcher, code, words string
	}{
		{"far", proto.CodeLauncherOutOfScope, "far stays with the Persona server"},
		{"own", proto.CodeLauncherOwnService, "own"},
		{"gone", proto.CodeLauncherMissing, "gone"},
		{"cc-relay", CodeBadRequest, "can’t run assistant chats, so this message wasn’t sent"},
	} {
		t.Run(c.launcher, func(t *testing.T) {
			s, f := pickFixture(t)
			// Picked while it could run: kept as it was.
			if err := s.models().SetModelPick(ctx, "main", &models.ModelPick{MachineID: "server", Launcher: c.launcher, Model: "m", At: time.Now()}); err != nil {
				t.Fatal(err)
			}
			p, err := send(t, s, "main", map[string]any{})
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != c.code || !strings.Contains(re.Message+string(re.Data), c.words) {
				t.Fatalf("sent anyway or the wrong refusal: %v %v", p, err)
			}
			if len(f.sends) != 0 {
				t.Fatalf("reached the node: %v", f.sends)
			}
			if _, ok := s.models().ModelPickOf(ctx, "server", "main"); !ok {
				t.Fatal("the refused pick was dropped")
			}
		})
	}
	// The default's launcher that can't run it still gives way to one that can (finishMainChatModel), as before.
	s, _ := pickFixture(t)
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.cx"})
	if p, err := send(t, s, "main", map[string]any{}); err != nil || p["launcher"] == "codex-gw" || p["launcher"] == nil {
		t.Fatalf("default fallback: %v %v", p, err)
	}
}

// A pick kept for another computer is never applied: the conversation runs on what it started with.
func TestModelPickIsTheConversationsMachines(t *testing.T) {
	s, _ := pickFixture(t)
	if err := s.models().SetModelPick(context.Background(), "side", &models.ModelPick{MachineID: "other", Launcher: "claude", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if p, err := send(t, s, "side", map[string]any{}); err != nil || p["launcher"] != "cx" {
		t.Fatalf("a stored side pick was applied: %v %v", p, err)
	}
}

// With the fleet on, the main conversation's pick reaches the apps (the snapshot names the machine as changed);
// so does another assistant conversation's (#9248), and an Agent's session never gets one.
func TestFleetConversationCarriesItsPick(t *testing.T) {
	ft := newFleetTest(t)
	machine, _ := ft.s.fleetMachine("mac")
	setSettings(t, ft.s, func(v *Settings) { v.Main, v.MainMachineID = "conv", machine.ID })
	conv := proto.Session{SessionID: "conv", Agent: "claude", Cwd: machine.assistantCwd(), Status: proto.StatusIdle}
	agent := proto.Session{SessionID: "agent", Agent: "claude", Cwd: "/home/u/src", PaneID: "p1", Status: proto.StatusIdle}
	ft.d.setSessions("mac", []proto.Session{conv, agent})
	ctx := context.Background()
	for _, id := range []string{"conv", "agent"} {
		if err := ft.s.models().SetModelPick(ctx, id, &models.ModelPick{MachineID: "mac", Launcher: "claude", Model: "opus", At: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	picks := map[string]*proto.ModelPick{}
	rows, _ := ft.s.decoratedUnarchived("mac", true)
	for _, sess := range rows {
		picks[sess.SessionID] = sess.ModelPick
	}
	if p := picks["conv"]; p == nil || p.Launcher != "claude" || p.Model != "opus" {
		t.Fatalf("main conversation: %+v", p)
	}
	if picks["agent"] != nil {
		t.Fatalf("an Agent got a pick: %+v", picks["agent"])
	}
	if err := ft.s.models().SetModelPick(ctx, "conv2", &models.ModelPick{MachineID: "mac", Launcher: "claude", Model: "sonnet", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	ft.d.setSessions("mac", []proto.Session{conv, agent, {SessionID: "conv2", Agent: "claude", Cwd: machine.assistantCwd(), Status: proto.StatusIdle}})
	rows, _ = ft.s.decoratedUnarchived("mac", true)
	for _, sess := range rows {
		if sess.SessionID == "conv2" && (sess.ModelPick == nil || sess.ModelPick.Model != "sonnet") {
			t.Fatalf("another assistant conversation's pick: %+v", sess.ModelPick)
		}
	}
}

// Warming with no launcher gets the main conversation's pick ready, not the default's.
func TestWarmTakesTheMainConversationsPick(t *testing.T) {
	s, f := pickFixture(t)
	warmed := func() map[string]any {
		f.mu.Lock()
		defer f.mu.Unlock()
		for i := len(f.calls) - 1; i >= 0; i-- {
			if f.calls[i].Method == DeviceAssistantWarm {
				var p map[string]any
				_ = json.Unmarshal(f.calls[i].Params, &p)
				return p
			}
		}
		return nil
	}
	s.warm("")
	if p := warmed(); p == nil || p["launcher"] != "gw" {
		t.Fatalf("default: %v", p)
	}
	if r := putPick(t, s, "main", `{"launcher":"cx","model":"gpt-5"}`); r.Code != 200 {
		t.Fatalf("PUT: %d %s", r.Code, r.Body.String())
	}
	s.warm("")
	if p := warmed(); p == nil || p["launcher"] != "cx" || p["model"] != "gpt-5" || p["effort"] != nil {
		t.Fatalf("pick: %v", p)
	}
	s.warm("claude") // a launcher named: that one, as before
	if p := warmed(); p == nil || p["launcher"] != "claude" {
		t.Fatalf("named: %v", p)
	}
}

// A new main conversation takes a model with its first message, as a message does, and keeps what it was started with
// as its pick: its later messages run on it. Only a main start keeps one (#6911); another conversation's start runs on
// what it named and keeps nothing, as the conversation then runs on what it started with. Nothing named, nothing kept;
// a launcher that is gone is refused without a send or an implicit substitute, and no pick is kept.
func TestStartTakesAModelAndKeepsThePick(t *testing.T) {
	start := func(t *testing.T, s *Service, body string) (int, map[string]any) {
		t.Helper()
		r := appRequest(t, s, "POST", "/api/v1/assistant/conversations", body, "en")
		var out struct {
			Session proto.Session `json:"session"`
		}
		_ = json.Unmarshal(r.Body.Bytes(), &out)
		got := map[string]any{"body": r.Body.String(), "sid": out.Session.SessionID}
		if out.Session.ModelPick != nil {
			got["pick"] = *out.Session.ModelPick
		}
		return r.Code, got
	}
	t.Run("launcher, model and effort", func(t *testing.T) {
		s, f := pickFixture(t)
		code, got := start(t, s, `{"prompt":"hi","main":true,"launcher":"cx","model":"vendor/typed-1","effort":"high"}`)
		want := proto.ModelPick{Launcher: "cx", Model: "vendor/typed-1", Effort: "high"}
		if code != 200 || got["pick"] != want {
			t.Fatalf("%d %v", code, got)
		}
		if p := f.lastSend(t); p["launcher"] != "cx" || p["model"] != "vendor/typed-1" || p["effort"] != "high" {
			t.Fatalf("first message: %v", p)
		}
		sid := got["sid"].(string)
		f.setSessions("server", proto.Session{SessionID: sid, Assistant: true, Launcher: "cx"})
		if p, err := send(t, s, sid, map[string]any{}); err != nil || p["launcher"] != "cx" || p["model"] != "vendor/typed-1" || p["effort"] != "high" {
			t.Fatalf("next message: %v %v", p, err)
		}
	})
	t.Run("Fast and effort stay independent", func(t *testing.T) {
		s, f := pickFixture(t)
		code, got := start(t, s, `{"prompt":"hi","main":true,"launcher":"cx","model":"vendor/typed-1","effort":"high","service_tier":"priority"}`)
		want := proto.ModelPick{Launcher: "cx", Model: "vendor/typed-1", Effort: "high"}
		if code != 200 || got["pick"] != want {
			t.Fatalf("%d %v", code, got)
		}
		if p := f.lastSend(t); p["launcher"] != "cx" || p["model"] != "vendor/typed-1" || p["effort"] != "high" || p["service_tier"] != "priority" {
			t.Fatalf("first message: %v", p)
		}
		sid := got["sid"].(string)
		f.setSessions("server", proto.Session{SessionID: sid, Assistant: true, Launcher: "cx"})
		if p, err := send(t, s, sid, map[string]any{}); err != nil || p["launcher"] != "cx" || p["model"] != "vendor/typed-1" || p["effort"] != "high" || p["service_tier"] != nil {
			t.Fatalf("next message: %v %v", p, err)
		}
	})
	t.Run("a model for the default launcher", func(t *testing.T) {
		s, f := pickFixture(t)
		code, got := start(t, s, `{"prompt":"hi","main":true,"model":"m9"}`)
		if want := (proto.ModelPick{Launcher: "gw", Model: "m9"}); code != 200 || got["pick"] != want {
			t.Fatalf("%d %v", code, got)
		}
		if p := f.lastSend(t); p["launcher"] != "gw" || p["model"] != "m9" {
			t.Fatalf("first message: %v", p)
		}
	})
	t.Run("an older app's launcher alone", func(t *testing.T) {
		s, _ := pickFixture(t)
		if code, got := start(t, s, `{"prompt":"hi","main":true,"launcher":"claude"}`); code != 200 || got["pick"] != (proto.ModelPick{Launcher: "claude"}) {
			t.Fatalf("%d %v", code, got)
		}
	})
	t.Run("the main conversation", func(t *testing.T) {
		s, _ := pickFixture(t)
		code, got := start(t, s, `{"prompt":"hi","main":true,"launcher":"cx"}`)
		if code != 200 || got["pick"] != (proto.ModelPick{Launcher: "cx"}) {
			t.Fatalf("%d %v", code, got)
		}
		if p, ok := s.models().ModelPickOf(context.Background(), "server", got["sid"].(string)); !ok || p.Launcher != "cx" || !s.isMain(context.Background(), got["sid"].(string)) {
			t.Fatalf("main pick: %+v %v", p, ok)
		}
	})
	t.Run("a side conversation keeps its explicit pick", func(t *testing.T) {
		s, _ := pickFixture(t)
		if code, got := start(t, s, `{"prompt":"hi","launcher":"cx","model":"vendor/typed-1","effort":"high"}`); code != 200 || got["pick"] != (proto.ModelPick{Launcher: "cx", Model: "vendor/typed-1", Effort: "high"}) {
			t.Fatalf("%d %v", code, got)
		} else if p, ok := s.models().ModelPickOf(context.Background(), "server", got["sid"].(string)); !ok || p.Launcher != "cx" || p.Model != "vendor/typed-1" || p.Effort != "high" {
			t.Fatalf("kept: %+v %v", p, ok)
		}
	})
	t.Run("nothing named", func(t *testing.T) {
		s, _ := pickFixture(t)
		if code, got := start(t, s, `{"prompt":"hi"}`); code != 200 || got["pick"] != nil {
			t.Fatalf("%d %v", code, got)
		}
		if picks, _ := s.models().ModelPicksSet(); len(picks) != 0 {
			t.Fatalf("kept: %v", picks)
		}
	})
	t.Run("a launcher that is gone", func(t *testing.T) {
		fastLauncherRecovery(t)
		s, f := pickFixture(t)
		setLauncherRecovery(f, 1, nil)
		code, got := start(t, s, `{"prompt":"hi","main":true,"launcher":"gone","model":"m9"}`)
		if code != http.StatusBadGateway || got["pick"] != nil || !strings.Contains(got["body"].(string), "no configured substitute") {
			t.Fatalf("%d %v", code, got)
		}
		if len(f.sends) != 0 {
			t.Fatalf("a refused launcher started a conversation: %v", f.sends)
		}
	})
	t.Run("refused before anything starts", func(t *testing.T) {
		s, f := pickFixture(t)
		f.modelsLocked = map[string]string{"cx": "it passes --model itself"}
		for body, words := range map[string]string{
			`{"prompt":"hi","main":true,"launcher":"claude","model":"-rf"}`: "-rf",
			`{"prompt":"hi","main":true,"launcher":"cx","model":"gpt-5"}`:   "sets its own model",
		} {
			code, got := start(t, s, body)
			if code != 400 || !strings.Contains(got["body"].(string), words) {
				t.Fatalf("%s: %d %v", body, code, got)
			}
		}
		if len(f.sends) != 0 {
			t.Fatalf("started: %v", f.sends)
		}
		if picks, _ := s.models().ModelPicksSet(); len(picks) != 0 {
			t.Fatalf("kept: %v", picks)
		}
	})
	t.Run("pinning the displayed default model holds across later config changes (#13567)", func(t *testing.T) {
		s, f := pickFixture(t)
		setModel(t, s, "assistant", ModelBinding{Provider: "launcher.claude", Model: "opus", Effort: "high"})
		code, got := start(t, s, `{"prompt":"hi","main":true,"launcher":"claude","model":"opus","effort":"high"}`)
		want := proto.ModelPick{Launcher: "claude", Model: "opus", Effort: "high"}
		if code != 200 || got["pick"] != want {
			t.Fatalf("%d %v", code, got)
		}
		if p := f.lastSend(t); p["launcher"] != "claude" || p["model"] != "opus" || p["effort"] != "high" {
			t.Fatalf("first message: %v", p)
		}
		// Changing global Model configuration does not override the pinned conversation pick on turn 2.
		setModel(t, s, "assistant", ModelBinding{Provider: "launcher.gw", Model: "fable"})
		sid := got["sid"].(string)
		f.setSessions("server", proto.Session{SessionID: sid, Assistant: true, Launcher: "claude"})
		if p, err := send(t, s, sid, map[string]any{}); err != nil || p["launcher"] != "claude" || p["model"] != "opus" || p["effort"] != "high" {
			t.Fatalf("turn 2: %v %v", p, err)
		}
	})
}

// An unreadable persisted model-pick book or logical-conversation store read stops delivery with the localized
// assistant-model_pick.err_unreadable error rather than falling back to the global default or leaking a raw DB error
// (#13567).
func TestSendRefusesWhenModelPickBookCannotBeRead(t *testing.T) {
	wantEn := i18n.T(i18n.En, "assistant-model_pick.err_unreadable")
	wantZh := i18n.T(i18n.ZhHans, "assistant-model_pick.err_unreadable")

	t.Run("pick book setting unreadable", func(t *testing.T) {
		s, f := pickFixture(t)
		base := s.store()
		again := newServiceOn(t, f, &storeOver{Store: base, setting: func(ctx context.Context, key string, dst any) (bool, error) {
			if key == models.ModelPicksKey {
				return false, errors.New("db unavailable")
			}
			return base.Setting(ctx, key, dst)
		}})
		f.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Launcher: "claude"})
		_, err := send(t, again, "main", map[string]any{})
		if err == nil {
			t.Fatal("expected unreadable model picks to stop delivery")
		}
		if err.Error() != wantEn || strings.Contains(err.Error(), "db unavailable") {
			t.Fatalf("err = %q, want localized %q without raw DB error", err.Error(), wantEn)
		}
		if len(f.sends) != 0 {
			t.Fatalf("reached node despite unreadable pick book: %v", f.sends)
		}
	})

	for _, tc := range []struct {
		name      string
		failAfter int
		lang      string
		want      string
	}{
		{"logicalSendModel read error (en)", 0, "en", wantEn},
		{"logicalSendModel read error (zh-Hans)", 0, "zh-Hans", wantZh},
		{"logicalPickConversation read error (en)", 1, "en", wantEn},
		{"logicalPickConversation read error (zh-Hans)", 1, "zh-Hans", wantZh},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := pickFixture(t)
			rawErr := errors.New("postgres connection reset")
			st := &unreadableLogicalPickStore{Store: s.store(), failAfter: tc.failAfter, err: rawErr}
			again := newServiceOn(t, f, st)
			f.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Launcher: "claude"})
			_, err := again.SendParams(context.Background(), SendParams{
				MachineID: "server", SessionID: "main", Lang: tc.lang, Params: map[string]any{"text": "hi"},
			})
			if err == nil {
				t.Fatal("expected logical conversation read error to stop delivery")
			}
			if err.Error() != tc.want || strings.Contains(err.Error(), rawErr.Error()) {
				t.Fatalf("err = %q, want localized %q without raw DB error", err.Error(), tc.want)
			}
			if len(f.sends) != 0 {
				t.Fatalf("reached node despite logical read error: %v", f.sends)
			}
			if got := st.callCount(); got != tc.failAfter+1 {
				t.Fatalf("LogicalConversation calls = %d, want %d", got, tc.failAfter+1)
			}
		})
	}

	t.Run("readModelPick wraps logicalPickConversation error", func(t *testing.T) {
		s, f := pickFixture(t)
		rawErr := errors.New("postgres connection reset")
		st := &unreadableLogicalPickStore{Store: s.store(), failAfter: 0, err: rawErr}
		again := newServiceOn(t, f, st)
		_, _, err := again.models().ReadModelPick(context.Background(), "server", "main")
		if err == nil {
			t.Fatal("expected readModelPick error")
		}
		if got := i18n.Localize(err, i18n.En); got != wantEn || strings.Contains(err.Error(), rawErr.Error()) {
			t.Fatalf("readModelPick err = %q (en=%q), want %q without raw DB error", err.Error(), got, wantEn)
		}
	})
}

type unreadableLogicalPickStore struct {
	Store
	logicalConversationStore
	mu        sync.Mutex
	failAfter int
	calls     int
	err       error
}

func (u *unreadableLogicalPickStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	u.mu.Lock()
	u.calls++
	n := u.calls
	u.mu.Unlock()
	if n <= u.failAfter {
		return nil, nil
	}
	return nil, u.err
}

func (u *unreadableLogicalPickStore) callCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls
}

func (u *unreadableLogicalPickStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	return nil, nil
}

// The hub's own messages to a conversation (supervision, notices, another conversation's) run on its pick like the
// ones the user types, so the model the apps show is the next one's whoever writes next; and the background
// supervisor, whoever writes to it, runs under its own purpose until it has a pick (#9248).
func TestRelayedMessagesAndTheSupervisorRunOnTheirModel(t *testing.T) {
	s, f := pickFixture(t)
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) {
		v.Leaders = []string{"lead"}
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg", "server"
	})
	setModel(t, s, models.PurposeSupervise, ModelBinding{Provider: "launcher.cx"})
	f.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Launcher: "gw"},
		proto.Session{SessionID: "lead", Assistant: true, Launcher: "gw"},
		proto.Session{SessionID: "bg", Assistant: true, Launcher: "gw"})
	f.mu.Lock()
	f.known["lead"], f.known["bg"] = true, true
	f.mu.Unlock()
	relay := func(to string) map[string]any {
		t.Helper()
		if err := s.deliverRelay(ctx, "server", to, relayMsg{Tool: noticeTool, Text: "a notice"}); err != nil {
			t.Fatal(err)
		}
		return f.lastSend(t)
	}
	if p := relay("lead"); p["launcher"] != "gw" || p["follows_setting"] != true {
		t.Fatalf("a leader without a pick follows the assistant default on relay: %v", p)
	}
	// Out of gw's managed profile a pick takes a switch with a handoff (#33900); on native claude it is a pick.
	if r := putPick(t, s, "lead", `{"launcher":"claude","model":"opus"}`); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "explicit_switch_required") {
		t.Fatalf("PUT lead out of gw's profile: %d %s", r.Code, r.Body.String())
	}
	f.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Launcher: "gw"},
		proto.Session{SessionID: "lead", Assistant: true, Launcher: "claude"}, proto.Session{SessionID: "bg", Assistant: true, Launcher: "claude"})
	if r := putPick(t, s, "lead", `{"launcher":"claude","model":"opus"}`); r.Code != 200 {
		t.Fatalf("PUT lead: %d %s", r.Code, r.Body.String())
	}
	if p := relay("lead"); p["launcher"] != "claude" || p["model"] != "opus" || p["follows_setting"] != true { // as typed, or each turn restarts it
		t.Fatalf("a relayed message runs on the leader's pick: %v", p)
	}
	// without a pick the supervisor runs under its own purpose, typed to or relayed
	if p, err := send(t, s, "bg", map[string]any{}); err != nil || p["launcher"] != "cx" {
		t.Fatalf("a message typed to the supervisor: %v %v", p, err)
	}
	if p := relay("bg"); p["launcher"] != "cx" || p["follows_setting"] != true {
		t.Fatalf("a relayed message to the supervisor: %v", p)
	}
	// with a pick, both run on it after a manager restart too; the main conversation still follows its own default
	if r := putPick(t, s, "bg", `{"launcher":"claude","model":"haiku"}`); r.Code != 200 {
		t.Fatalf("PUT bg: %d %s", r.Code, r.Body.String())
	}
	s = newServiceOn(t, f, s.store())
	if p, err := send(t, s, "main", map[string]any{}); err != nil || p["launcher"] != "gw" {
		t.Fatalf("the main conversation after the restart: %v %v", p, err)
	}
	if p, err := send(t, s, "lead", map[string]any{}); err != nil || p["launcher"] != "claude" || p["model"] != "opus" {
		t.Fatalf("the leader after the restart: %v %v", p, err)
	}
	if p, err := send(t, s, "bg", map[string]any{}); err != nil || p["launcher"] != "claude" || p["model"] != "haiku" {
		t.Fatalf("typed to the supervisor on its pick after the restart: %v %v", p, err)
	}
	if p := relay("bg"); p["launcher"] != "claude" || p["model"] != "haiku" || p["follows_setting"] != true {
		t.Fatalf("relayed to the supervisor on its pick after the restart: %v", p)
	}
	setModel(t, s, models.PurposeSupervise, ModelBinding{Effort: "high"})
	if _, _, err := s.sendRelay(ctx, "server", "bg", relayMsg{Tool: superviseTool, Text: "review"}); err != nil || f.lastSend(t)["model"] != "haiku" {
		t.Fatalf("an effort-only override displaced the supervisor's own pick: err=%v params=%v", err, f.lastSend(t))
	}
}

// A conversation a scheduled task started follows Model configuration › Main chat on every message, also once it is no
// task's current conversation (the apps draw that default for every conversation of origin task, #9248); the same
// conversation keeps running on its own pick once it has one.
func TestTaskStartedConversationFollowsMainChat(t *testing.T) {
	s, f := pickFixture(t)
	ctx := context.Background()
	f.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Launcher: "gw"},
		proto.Session{SessionID: "old-task", Assistant: true, Launcher: "cx", Model: "gpt-5"})
	s.originSet(ctx, "server", "old-task", OriginTask, "task_gone", "")
	if p, err := send(t, s, "old-task", map[string]any{}); err != nil || p["launcher"] != "gw" {
		t.Fatalf("a task's old conversation follows Main chat, not what it ran: %v %v", p, err)
	}
	if r := putPick(t, s, "old-task", `{"launcher":"claude","model":"opus"}`); r.Code != 200 {
		t.Fatalf("PUT: %d %s", r.Code, r.Body.String())
	}
	if p, err := send(t, s, "old-task", map[string]any{}); err != nil || p["launcher"] != "claude" || p["model"] != "opus" {
		t.Fatalf("on its pick: %v %v", p, err)
	}
}

// A start that names only an effort (iOS sends its last effort with every start) keeps no pick: the conversation, a
// new main one too, follows Model configuration as before.
func TestStartWithOnlyAnEffortKeepsNoPick(t *testing.T) {
	for _, body := range []string{`{"prompt":"hi","effort":"high"}`, `{"prompt":"hi","main":true,"effort":"high"}`} {
		s, _ := pickFixture(t)
		code, sess := startConv(t, s, body)
		if code != 200 || sess.ModelPick != nil {
			t.Fatalf("%s: %d %+v", body, code, sess.ModelPick)
		}
		if picks, _ := s.models().ModelPicksSet(); len(picks) != 0 {
			t.Fatalf("%s: kept %v", body, picks)
		}
	}
}

// A pick with no model runs what a start with that launcher runs: Model configuration › Main chat's model when the
// launcher is the one configured there (following later changes), the launcher's own default otherwise.
func TestAPickWithoutAModelRunsLikeTheStart(t *testing.T) {
	s, f := pickFixture(t)
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.gw", Model: "cfg-1"})
	code, sess := startConv(t, s, `{"prompt":"hi","main":true,"launcher":"gw"}`)
	if code != 200 || sess.ModelPick == nil || f.lastSend(t)["model"] != "cfg-1" {
		t.Fatalf("start: %d %+v %v", code, sess.ModelPick, f.lastSend(t))
	}
	f.setSessions("server", proto.Session{SessionID: "main", Assistant: true}, proto.Session{SessionID: sess.SessionID, Assistant: true, Launcher: "gw"})
	if p, err := send(t, s, sess.SessionID, map[string]any{}); err != nil || p["launcher"] != "gw" || p["model"] != "cfg-1" {
		t.Fatalf("turn 2: %v %v", p, err)
	}
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.gw", Model: "cfg-2"})
	if p, err := send(t, s, sess.SessionID, map[string]any{}); err != nil || p["model"] != "cfg-2" {
		t.Fatalf("after Model configuration changed: %v %v", p, err)
	}
	// Another launcher than the configured one: its own default, as its start ran. Native claude cannot resume gw's
	// managed profile in place (#33900), so the session first runs on native claude.
	if r := putPick(t, s, sess.SessionID, `{"launcher":"claude"}`); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "explicit_switch_required") {
		t.Fatalf("PUT out of gw's profile: %d %s", r.Code, r.Body.String())
	}
	f.setSessions("server", proto.Session{SessionID: "main", Assistant: true}, proto.Session{SessionID: sess.SessionID, Assistant: true, Launcher: "claude"})
	if r := putPick(t, s, sess.SessionID, `{"launcher":"claude"}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	if p, err := send(t, s, sess.SessionID, map[string]any{}); err != nil || p["launcher"] != "claude" || p["model"] != nil {
		t.Fatalf("another launcher: %v %v", p, err)
	}
}

// modesDevices answers the hub's devices.call as the devices would once the node took it.
type modesDevices struct{ fakeDevices }

func (d *modesDevices) Request(_ context.Context, method string, _ json.RawMessage) (any, bool, error) {
	if method == devicewire.MethodCall {
		return json.RawMessage(`{}`), true, nil
	}
	return nil, false, nil
}

// An effort set on a conversation with a pick through POST …/modes (the apps' effort chip) becomes the pick's, so the
// next message runs on it instead of putting the pick's back. A modes effort on one without a pick makes none.
func TestModesEffortBecomesThePicks(t *testing.T) {
	s, _ := pickFixture(t)
	if r := putPick(t, s, "main", `{"launcher":"claude","model":"opus","effort":"high"}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	b := &BusHub{svc: s, helloed: make(chan struct{}), opts: BusOptions{Devices: &modesDevices{}}}
	b.helloOnce.Do(func() { close(b.helloed) })
	call := func(sid, method string, params map[string]any) {
		t.Helper()
		params["session_id"] = sid
		raw, _ := json.Marshal(params)
		req, _ := json.Marshal(devicewire.NodeCall{MachineID: "server", Method: method, Params: raw})
		if _, err := b.request(context.Background(), devicewire.MethodCall, req); err != nil {
			t.Fatal(err)
		}
	}
	call("main", "session.modes", map[string]any{"permission_mode": "plan"}) // no effort: the pick's stays
	if p, _ := s.models().ModelPickOf(context.Background(), "server", "main"); p.Effort != "high" {
		t.Fatalf("a mode alone changed the effort: %+v", p)
	}
	call("main", "session.modes", map[string]any{"effort": "low"})
	if p, _ := s.models().ModelPickOf(context.Background(), "server", "main"); p.Effort != "low" || p.Launcher != "claude" || p.Model != "opus" {
		t.Fatalf("pick: %+v", p)
	}
	if p, err := send(t, s, "main", map[string]any{}); err != nil || p["effort"] != "low" {
		t.Fatalf("next message: %v %v", p, err)
	}
	call("side", "session.modes", map[string]any{"effort": "max"}) // no pick there: none is made, nothing changes
	if _, ok := s.models().ModelPickOf(context.Background(), "server", "side"); ok {
		t.Fatal("a side conversation got a pick through session.modes")
	}
	if p, _ := s.models().ModelPickOf(context.Background(), "server", "main"); p.Effort != "low" {
		t.Fatalf("the main pick changed: %+v", p)
	}
	if r := putPick(t, s, "side", `{"launcher":"claude","model":"opus","effort":"high"}`); r.Code != 200 { // another conversation with a pick
		t.Fatal(r.Body.String())
	}
	call("side", "session.modes", map[string]any{"effort": "max"})
	if p, _ := s.models().ModelPickOf(context.Background(), "server", "side"); p.Effort != "max" {
		t.Fatalf("the side pick's effort: %+v", p)
	}
}

// /clear starts the main conversation over with the same pick; New main chat starts fresh on the default.
func TestClearCarriesTheMainPick(t *testing.T) {
	ctx := context.Background()
	s, f := pickFixture(t)
	if r := putPick(t, s, "main", `{"launcher":"cx","model":"gpt-5","effort":"high"}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	if _, err := s.mainConversation().Clear(ctx, ""); err != nil {
		t.Fatal(err)
	}
	// An effort without a launcher or model does not change the carried pick, even on its first turn.
	code, sess := startConv(t, s, `{"prompt":"hi","main":true,"effort":"low"}`)
	if code != 200 || sess.ModelPick == nil || *sess.ModelPick != (proto.ModelPick{Launcher: "cx", Model: "gpt-5", Effort: "high"}) {
		t.Fatalf("after /clear: %d %+v", code, sess.ModelPick)
	}
	if p := f.lastSend(t); p["launcher"] != "cx" || p["model"] != "gpt-5" || p["effort"] != "high" {
		t.Fatalf("first message after /clear: %v", p)
	}
	// Carried once: the next new main conversation does not get it again.
	if _, _, err := s.mainConversation().Renew(ctx, false, ""); err != nil {
		t.Fatal(err)
	}
	code, sess = startConv(t, s, `{"prompt":"hi","main":true}`)
	if code != 200 || sess.ModelPick != nil || f.lastSend(t)["launcher"] != "gw" {
		t.Fatalf("New main chat: %d %+v %v", code, sess.ModelPick, f.lastSend(t))
	}
}

// Warming with no launcher gets the main conversation's pick ready where the main conversation runs.
func TestWarmFindsTheMainPickOnItsMachine(t *testing.T) {
	s, f := pickFixture(t)
	f.sessions["other"] = nil
	setSettings(t, s, func(v *Settings) { v.MainMachineID = "other" })
	if err := s.models().SetModelPick(context.Background(), "main", &models.ModelPick{MachineID: "other", Launcher: "cx", Model: "gpt-5", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	s.warm("")
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].Method == DeviceAssistantWarm {
			var p map[string]any
			_ = json.Unmarshal(f.calls[i].Params, &p)
			if f.calls[i].Device != "other" || p["launcher"] != "cx" || p["model"] != "gpt-5" {
				t.Fatalf("warmed %s with %v", f.calls[i].Device, p)
			}
			return
		}
	}
	t.Fatal("nothing warmed")
}

// A cleared main conversation's pick that can't run any more refuses the next main start once, saying why with the
// codes a message on it gets, and is dropped then: the start after runs on the default. Never a silent fallback.
func TestACarriedPickThatCantRunIsRefusedOnce(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		launcher, code, words string
		status                int
	}{
		{"cc-relay", "", "can’t run assistant chats", 400},
		{"far", proto.CodeLauncherOutOfScope, "far stays with the Persona server", 409},
		{"gone", proto.CodeLauncherMissing, "gone", 409},
	} {
		t.Run(c.launcher, func(t *testing.T) {
			s, f := pickFixture(t)
			if err := s.models().SetModelPick(ctx, "main", &models.ModelPick{MachineID: "server", Launcher: c.launcher, At: time.Now()}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.mainConversation().Clear(ctx, ""); err != nil {
				t.Fatal(err)
			}
			r := appRequest(t, s, "POST", "/api/v1/assistant/conversations", `{"prompt":"hi","main":true}`, "en")
			code, words := errorBody(t, r)
			if r.Code != c.status || c.code != "" && code != c.code || !strings.Contains(words+r.Body.String(), c.words) {
				t.Fatalf("start after /clear: %d %s", r.Code, r.Body.String())
			}
			if len(f.sends) != 0 {
				t.Fatalf("it ran: %v", f.sends)
			}
			code2, sess := startConv(t, s, `{"prompt":"hi","main":true}`)
			if code2 != 200 || sess.ModelPick != nil || f.lastSend(t)["launcher"] != "gw" {
				t.Fatalf("the start after: %d %+v %v", code2, sess.ModelPick, f.lastSend(t))
			}
		})
	}
}

// New main chat with no main conversation (after /clear) drops the carried pick: the next one starts on the default.
func TestNewMainChatAfterClearDropsTheCarriedPick(t *testing.T) {
	ctx := context.Background()
	s, f := pickFixture(t)
	if r := putPick(t, s, "main", `{"launcher":"cx"}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	if _, err := s.mainConversation().Clear(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.mainConversation().Renew(ctx, false, ""); err != nil {
		t.Fatal(err)
	}
	if code, sess := startConv(t, s, `{"prompt":"hi","main":true}`); code != 200 || sess.ModelPick != nil || f.lastSend(t)["launcher"] != "gw" {
		t.Fatalf("%d %+v %v", code, sess.ModelPick, f.lastSend(t))
	}
}

// /clear twice in a row (the second with no main conversation) keeps the pick waiting for the next one.
func TestClearTwiceKeepsTheCarriedPick(t *testing.T) {
	ctx := context.Background()
	s, f := pickFixture(t)
	if r := putPick(t, s, "main", `{"launcher":"cx","model":"gpt-5"}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	for range 2 {
		if _, err := s.mainConversation().Clear(ctx, ""); err != nil {
			t.Fatal(err)
		}
	}
	code, sess := startConv(t, s, `{"prompt":"hi","main":true}`)
	if code != 200 || sess.ModelPick == nil || sess.ModelPick.Launcher != "cx" || f.lastSend(t)["model"] != "gpt-5" {
		t.Fatalf("%d %+v %v", code, sess.ModelPick, f.lastSend(t))
	}
}

// Warming after /clear (no main conversation yet) gets the carried pick ready, which the next one starts on.
func TestWarmAfterClearTakesTheCarriedPick(t *testing.T) {
	ctx := context.Background()
	s, f := pickFixture(t)
	if r := putPick(t, s, "main", `{"launcher":"cx","model":"gpt-5"}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	if _, err := s.mainConversation().Clear(ctx, ""); err != nil {
		t.Fatal(err)
	}
	s.warm("")
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].Method == DeviceAssistantWarm {
			var p map[string]any
			_ = json.Unmarshal(f.calls[i].Params, &p)
			if f.calls[i].Device != "server" || p["launcher"] != "cx" || p["model"] != "gpt-5" {
				t.Fatalf("warmed %s with %v", f.calls[i].Device, p)
			}
			return
		}
	}
	t.Fatal("nothing warmed")
}

func TestSupervisionRelayWaitsForRecipientQuota(t *testing.T) {
	s, f := pickFixture(t)
	f.known["main"] = true
	if r := putPick(t, s, "main", `{"launcher":"claude","model":"opus"}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	reset := time.Now().Add(time.Hour)
	c := proto.Session{SessionID: "main", Assistant: true, Launcher: "claude", Model: "opus", TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: "Usage limit reached", TurnErrorResetsAt: &reset, UpdatedAt: time.Now()}
	f.setSessions("server", c)
	msg := relayMsg{Tool: superviseTool, Text: "new question", OnceID: "question-1"}
	if err := s.tryDirectRelay(t.Context(), "server", "main", &msg); !errors.Is(err, rpc.ErrNotSent) || f.sent() != 0 || !msg.LookAfter.Equal(reset) || !msg.TriedAt.IsZero() {
		t.Fatalf("blocked supervision must wait before the node write: err=%v sends=%d", err, f.sent())
	}
	g := superviseSignal{Kind: sigDecisionReply, Key: "decision-1", At: time.Now()}
	if s.queueDigest("main", msg, []superviseSignal{g}, g.At, time.Time{}) {
		t.Fatal("an unattempted decision needs revalidation")
	}
	s.supervise.mu.Lock()
	pending := s.supervise.pending[g.id()]
	s.supervise.mu.Unlock()
	if !signalNotBeforePending(pending, reset.Add(-time.Minute)) {
		t.Error("the pending decision lost the reset deadline")
	}
	if _, err := s.queueRelayDurable("main", msg); err != nil {
		t.Fatal(err)
	}
	head := queuedRelays(s, "main")[0]
	held, wait, err := s.tryQueuedRelay(t.Context(), "server", "main", &head)
	if err != nil || wait < 59*time.Minute || !held.LookAfter.Equal(reset) || !held.TriedAt.IsZero() || f.sent() != 0 {
		t.Fatalf("drain consumed a delivery attempt: wait=%v err=%v sends=%d", wait, err, f.sent())
	}
	// The receipt deadline cannot release a relay into a CLI still waiting to resume.
	c.TurnErrorResetsAt, c.TurnErrorResumes, c.UpdatedAt = nil, true, time.Now().Add(-6*time.Hour)
	f.setSessions("server", c)
	if _, _, err := s.sendRelay(t.Context(), "server", "main", msg); !errors.Is(err, rpc.ErrNotSent) || f.sent() != 0 {
		t.Fatalf("self-resuming CLI: err=%v sends=%d", err, f.sent())
	}
	c.TurnErrorResetsAt, c.TurnErrorResumes = new(time.Now().Add(-time.Minute)), false
	f.setSessions("server", c)
	if _, _, err := s.sendRelay(t.Context(), "server", "main", msg); err != nil || f.sent() != 1 || f.lastSend(t)["once_id"] != msg.OnceID {
		t.Fatalf("expected one original request after reset: err=%v sends=%d", err, f.sent())
	}
}

// #41500: Main chat's pick serves supervision relays too, turn after turn, even with assistant.supervise set; that
// the background supervisor runs the dedicated model is TestBackgroundSupervisorRunsTheDedicatedSupervisionModel's.
func TestSupervisionRelayKeepsMainChatsPick(t *testing.T) {
	s, f := pickFixture(t)
	f.known["main"] = true
	if r := putPick(t, s, "main", `{"launcher":"claude","model":"opus"}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	setModel(t, s, models.PurposeSupervise, ModelBinding{Provider: "launcher.claude", Model: "haiku"})
	for i, tool := range []string{superviseTool, noticeTool, superviseTool} {
		if _, _, err := s.sendRelay(t.Context(), "server", "main", relayMsg{Tool: tool, Text: "review"}); err != nil || f.sent() != i+1 || f.lastSend(t)["model"] != "opus" {
			t.Fatalf("turn %d (%s) to Main chat: err=%v sends=%d model=%v, want send %d with its own opus", i, tool, err, f.sent(), f.lastSend(t)["model"], i+1)
		}
	}
}
