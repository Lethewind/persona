package lark

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type agyStartHost struct {
	*Service
	substitute bool
	starts     int
	machine    string
	params     map[string]any
}

func (h *agyStartHost) ApplyModel(_ context.Context, _ string, params map[string]any) error {
	if h.substitute {
		params["launcher"] = "claude"
	}
	return nil
}

func (h *agyStartHost) StartAgent(_ context.Context, machine string, params map[string]any) (proto.Session, error) {
	h.starts++
	h.machine, h.params = machine, params
	return proto.Session{MachineID: machine, SessionID: "fresh", Cwd: "/work"}, nil
}

func TestOwnerDMStartsAgyOnce(t *testing.T) {
	hub, posts := setupInboundFeishuHub("owner", nil)
	h := &agyStartHost{Service: newTestService(t, hub)}
	h.layer = New(h, given(h))
	h.ch().devices = []assistantwire.Device{{ID: "other", Online: true}, {ID: "box", Name: "Box", Online: true}}
	h.ch().resolve = func(assistantwire.ChatTarget) (assistantwire.ChatResolved, error) {
		return assistantwire.ChatResolved{Machine: "box", Session: proto.Session{SessionID: "current", Cwd: "/work"}}, nil
	}
	spec := proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy"), Model: "gemini"}
	var queries []assistantwire.ChatModelQuery
	h.ch().catalog = func(q assistantwire.ChatModelQuery) (assistantwire.ChatModelCatalog, error) {
		queries = append(queries, q)
		return assistantwire.ChatModelCatalog{
			Choices: []proto.CombinationVerdict{{Spec: spec, Level: proto.CombinationAllowed}},
			Aliases: []assistantwire.ChatModelAlias{{Name: "agy", Spec: spec}},
		}, nil
	}
	switches := 0
	h.ch().switchModel = func(assistantwire.ChatModelSwitchReq) (assistantwire.ChatModelSwitchResult, error) {
		switches++
		return assistantwire.ChatModelSwitchResult{Outcome: assistantwire.ChatSwitched}, nil
	}
	const task = "fix the flaky test\n  keep the assertions"
	msg := FeishuMessage{Event: makeTextMessageRaw("p2p", "dm", "", "one", "owner", " /AGY\t"+task)}
	for range 2 {
		if err := h.layer.Message(t.Context(), msg); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.layer.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if h.starts != 1 || switches != 0 || len(h.ch().started) != 0 {
		t.Fatalf("agent starts=%d, model switches=%d, chat turns=%d", h.starts, switches, len(h.ch().started))
	}
	if len(queries) != 1 || queries[0].Target.MachineID != "box" || queries[0].Target.SessionID != "" || queries[0].IncludeListed {
		t.Fatalf("expected a machine-only catalog lookup, got %+v", queries)
	}
	if h.machine != "box" || h.params["host"] != "agy" || h.params["launcher"] != "agy" || h.params["runtime"] != "agy" || h.params["cwd"] != "/work" ||
		h.params["prompt"] != task || h.params["permission_mode"] != nil || h.params["session_id"] != nil {
		t.Fatalf("start on %q with %+v", h.machine, h.params)
	}
	if len(*posts) != 1 || len(h.chans.st.Runs) != 1 || h.chans.st.Runs[0].ReplyTo != "om_card" || h.chans.st.Runs[0].SessionID != "fresh" {
		t.Fatalf("posts=%v runs=%+v", *posts, h.chans.st.Runs)
	}
}

func TestOwnerDMAgyRefusals(t *testing.T) {
	spec := proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy")}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		unavailable := i18n.T(lang, "assistant-models.err_run_unavailable", i18n.Args{"launcher": "Antigravity"})
		for _, tc := range []struct {
			name, want string
			lookup     bool
		}{
			{"usage", "/agy <" + i18n.T(lang, "assistant-feishu_cards.what_to_do") + ">", false},
			{"not owner", "", false},
			{"agents disabled", i18n.T(lang, "assistant-feishu_cards.agents_off"), false},
			{"offline", i18n.T(lang, "assistant-tasks.route_offline"), false},
			{"missing", unavailable, true},
			{"blocked", unavailable, true},
			{"catalog error", unavailable, true},
			{"substitution", unavailable, true},
		} {
			t.Run(string(lang)+"/"+tc.name, func(t *testing.T) {
				hub, posts := setupInboundFeishuHub("owner", nil)
				h := &agyStartHost{Service: newTestService(t, hub), substitute: tc.name == "substitution"}
				h.layer = New(h, given(h))
				h.lang = string(lang)
				h.ch().devices = []assistantwire.Device{{ID: "server", Online: tc.name != "offline"}}
				lookedUp := false
				h.ch().catalog = func(assistantwire.ChatModelQuery) (assistantwire.ChatModelCatalog, error) {
					lookedUp = true
					cat := sampleCatalog()
					switch tc.name {
					case "catalog error":
						return cat, errors.New("unreachable")
					case "blocked":
						cat.Choices = append(cat.Choices, proto.CombinationVerdict{Spec: spec, Level: proto.CombinationBlocked})
					case "substitution":
						cat.Choices = append(cat.Choices, proto.CombinationVerdict{Spec: spec, Level: proto.CombinationNotice})
					}
					return cat, nil
				}
				text := "/agy fix it"
				if tc.name == "usage" {
					text = "/agy  \n"
				}
				var ev botcard.MessageEvent
				if err := json.Unmarshal(makeTextMessageRaw("p2p", "dm", "", "one", "owner", text), &ev); err != nil {
					t.Fatal(err)
				}
				if tc.name == "not owner" {
					ev.Sender.SenderID.OpenID = "visitor"
				}
				h.chat().feishuMessage(ev, FeishuStatus{Owner: "owner", Enabled: true, Features: FeishuFeatures{Main: true, Agents: tc.name != "agents disabled"}}, "")
				if lookedUp != tc.lookup || h.starts != 0 || len(h.ch().started) != 0 {
					t.Fatalf("catalog=%t starts=%d chat turns=%d", lookedUp, h.starts, len(h.ch().started))
				}
				if tc.want == "" && len(*posts) == 0 {
					return
				}
				if len(*posts) != 1 || (*posts)[0]["text"] != tc.want || tc.want == "" {
					t.Fatalf("posts=%v, want %q", *posts, tc.want)
				}
			})
		}
	}
}

func TestAgyTopicAliasStillSelectsModel(t *testing.T) {
	m := newModelChat(t)
	spec := proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy"), Model: "gemini"}
	m.s.ch().catalog = func(assistantwire.ChatModelQuery) (assistantwire.ChatModelCatalog, error) {
		return assistantwire.ChatModelCatalog{Aliases: []assistantwire.ChatModelAlias{{Name: "agy", Spec: spec}},
			Choices: []proto.CombinationVerdict{{Spec: spec, Level: proto.CombinationAllowed}}}, nil
	}
	m.send("/agy fix it", false)
	runs := m.s.ch().started
	if len(runs) != 1 || runs[0].start == nil || runs[0].start.Runtime != "agy" || stripContext(runs[0].text) != "fix it" {
		t.Fatalf("topic runs=%+v", runs)
	}
}
