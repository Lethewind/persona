//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"net/http"
	"strings"
	"testing"
)

func TestOrdinaryModelPickCannotCrossRuntimeConnectionsOfTheSameKind(t *testing.T) {
	for _, tc := range []struct {
		name, source, instance, current, target, identity string
		want                                              int
	}{
		{"native to runtime", "", "", "claude", "hosted-two", "claude|runtime:runtime-two", http.StatusConflict},
		{"runtime to native", proto.SourceRuntime, "runtime-one", "hosted-one", "claude", "claude", http.StatusConflict},
		{"runtime to another runtime", proto.SourceRuntime, "runtime-one", "hosted-one", "hosted-two", "claude|runtime:runtime-two", http.StatusConflict},
		{"native to unidentified runtime", "", "", "claude", "hosted-unknown", "unknown|runtime:runtime-two", http.StatusConflict},
		{"runtime to unidentified runtime", proto.SourceRuntime, "runtime-one", "hosted-one", "hosted-unknown", "unknown|runtime:runtime-two", http.StatusConflict},
		{"same runtime alias", proto.SourceRuntime, "runtime-one", "hosted-one", "hosted-alias", "claude|runtime:runtime-one", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := pickFixture(t)
			f.mu.Lock()
			f.launcherList = append(f.launcherList,
				proto.Launcher{Name: "hosted-one", Source: "runtime-one", Agent: "claude", Assistant: true},
				proto.Launcher{Name: "hosted-alias", Source: "runtime-one", Agent: "claude", Assistant: true},
				proto.Launcher{Name: "hosted-two", Source: "runtime-two", Agent: "claude", Assistant: true},
				proto.Launcher{Name: "hosted-unknown", Source: "runtime-two", Agent: "unknown", Assistant: true})
			f.mu.Unlock()
			f.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Agent: "claude", Launcher: tc.current, SourceKind: tc.source, SourceInstanceID: tc.instance})
			checks := 0
			f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
				checks++
				return devicewire.SegmentTarget{Registered: true, Prepare: true, Engine: tc.identity}, nil
			})
			r := putPick(t, s, "main", `{"launcher":"`+tc.target+`"}`)
			if r.Code != tc.want {
				t.Fatalf("pick: %d %s", r.Code, r.Body.String())
			}
			_, kept := s.models().ModelPickOf(t.Context(), "server", "main")
			if kept != (tc.want == http.StatusOK) {
				t.Fatalf("rejected pick changed persisted choice: %s", r.Body.String())
			}
			if tc.want != http.StatusOK && (!strings.Contains(r.Body.String(), `"delivered":"none"`) || strings.Contains(r.Body.String(), "launcher_other_kind")) {
				t.Fatalf("wrong explicit-switch refusal: %s", r.Body.String())
			}
			if checks != 1 {
				t.Fatalf("connection identity was not attested once: %d", checks)
			}
			_, err := send(t, s, "main", map[string]any{"launcher": tc.target})
			if tc.want == http.StatusOK {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				var refusal *rpc.Error
				if !errors.As(err, &refusal) || !strings.Contains(string(refusal.Data), `"delivered":"none"`) {
					t.Fatalf("send lost non-delivery receipt: %v", err)
				}
			}
			if checks != 2 {
				t.Fatalf("send did not attest connection: %d", checks)
			}

		})
	}
}

func TestUnknownRuntimeSourceCannotChangeLauncher(t *testing.T) {
	s, f := pickFixture(t)
	f.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Agent: "unknown", Launcher: "hosted-one", SourceKind: proto.SourceRuntime, SourceInstanceID: "runtime-one"})
	_, err := send(t, s, "main", map[string]any{"launcher": "claude"})
	var refusal *rpc.Error
	if !errors.As(err, &refusal) || !strings.Contains(string(refusal.Data), `"delivered":"none"`) {
		t.Fatalf("unidentified runtime source changed execution: %v", err)
	}
}

func TestAgyLauncherPickRequiresResumeReceipt(t *testing.T) {
	for _, receipt := range []string{"main", "", "wrong"} {
		t.Run("receipt="+receipt, func(t *testing.T) {
			s, f := pickFixture(t)
			f.mu.Lock()
			f.launcherList = append(f.launcherList, proto.Launcher{Name: "agy-work", Source: "path", Agent: "agy", Assistant: true})
			f.mu.Unlock()
			f.setSessions("server", proto.Session{SessionID: "main", MachineID: "server", Assistant: true, Agent: "agy", Launcher: "agy", SourceKind: proto.SourceRuntime, SourceInstanceID: "agy"})
			f.answerNode("assistant.segment.check", func(_ string, raw json.RawMessage) (any, error) {
				var params map[string]any
				if json.Unmarshal(raw, &params) != nil || params["resume_session"] != "main" || params["launcher"] != "agy-work" {
					return nil, errors.New("wrong resume request")
				}
				return devicewire.SegmentTarget{Registered: true, Prepare: true, Engine: "agy|runtime:agy", ResumeSession: receipt}, nil
			})
			r := putPick(t, s, "main", `{"launcher":"agy-work"}`)
			_, kept := s.models().ModelPickOf(t.Context(), "server", "main")
			if receipt == "main" {
				if r.Code != http.StatusOK || !kept {
					t.Fatalf("resume: %d %s", r.Code, r.Body.String())
				}
			} else if kept || !strings.Contains(r.Body.String(), `"reason":"explicit_switch_required"`) {
				t.Fatalf("handoff: %d %s", r.Code, r.Body.String())
			}
		})
	}
}

// A model picked for a conversation switched to another agent goes through LogicalUpdatePick, which writes the
// segment and never reaches the pick book. It still clears the cached and persisted follow-defaults mark (#30087).
func TestLogicalPickDropsTheFollowMark(t *testing.T) {
	s, f, d := acceptedPair(t, "codex")
	ctx := t.Context()
	f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
		return devicewire.SegmentTarget{Registered: true, Engine: "codex", SupervisionPolicy: true, Prepare: true}, nil
	})
	if err := d.PutSetting(ctx, models.FollowDefaultsKey, map[string]map[string]string{
		"side-chat": {"machine_id": "server", "at": "2026-12-01T00:00:00Z"},
		"other":     {"machine_id": "server", "at": "2026-12-01T00:00:00Z"},
	}); err != nil {
		t.Fatal(err)
	}
	// Warm the models follow-defaults cache before updating the segment pick.
	if !s.models().FollowsDefaults(ctx, "server", "side-chat") {
		t.Fatal("fixture mark not read into FollowsDefaults cache")
	}
	pick := func(old models.ModelPick, _ bool) (*models.ModelPick, bool) {
		old.Model = "new-model"
		return &old, true
	}
	if handled, err := s.logicalHistory().LogicalUpdatePick(ctx, "side-chat", pick); err != nil || !handled {
		t.Fatalf("pick: handled=%v err=%v", handled, err)
	}
	if s.models().FollowsDefaults(ctx, "server", "side-chat") {
		t.Fatal("still marked in FollowsDefaults cache after a model was picked on the segment")
	}
	if !s.models().FollowsDefaults(ctx, "server", "other") {
		t.Fatal("another conversation's mark went too")
	}
}
