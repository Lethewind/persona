package decisionbrief

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/toolschema"
)

func TestDecisionSchemaPolicy(t *testing.T) {
	raw := json.RawMessage(`{"type":"object","properties":{"new_context":{"description":"What changed?","type":"string"}}}`)
	current := toolschema.Fingerprint(raw)
	if current == "" || current != toolschema.Fingerprint([]byte(`{ "properties":{"new_context":{"type":"string","description":"What changed?"}}, "type":"object"}`)) {
		t.Fatal("unstable fingerprint")
	}
	for _, name := range []string{"ask_user", "task_review", "ask_escalate"} {
		for _, tc := range []struct {
			label, hash string
			compact     bool
			want        toolschema.SchemaStatus
		}{
			{"unknown", "", false, toolschema.Unknown},
			{"current", current, false, toolschema.Current},
			{"compact", toolschema.Fingerprint(toolfold.CompactSchema(raw)), true, toolschema.Current},
			{"stale", toolschema.Fingerprint([]byte(`{"type":"object"}`)), false, toolschema.Stale},
		} {
			t.Run(name+"/"+tc.label, func(t *testing.T) {
				logs := 0
				ctx := toolschema.WithClient(t.Context(), name, tc.hash, tc.compact, func() ([]proto.Tool, error) {
					return []proto.Tool{{Name: name, InputSchema: raw}}, nil
				}, func(string, ...any) { logs++ })
				if toolschema.Status(ctx, name) != tc.want || toolschema.Status(ctx, "other") != toolschema.Unknown {
					t.Fatal("incorrect schema status")
				}
				check := func(rec string) error {
					switch name {
					case "ask_user":
						return ForAsk(ctx).CheckAskUser([]byte(`{"questions":[{"question":"Proceed?","recommend":"`+rec+`","options":[{"label":"Proceed"}]}]}`), "owner", "")
					case "task_review":
						p := ForReview(ctx, true)
						return p.Required(refuse(p.Missing("", "", rec)))
					default:
						return ForEscalation(ctx).CheckEscalation([]proto.Interaction{{ToolName: "ask_user"}}, "", "", rec)
					}
				}
				err := check("Proceed")
				stale := tc.want == toolschema.Stale
				if (err == nil) != stale || (logs > 0) != stale {
					t.Fatalf("decision error %v, logs %d", err, logs)
				}
				if !stale && (!strings.Contains(err.Error(), "prior_decision") || !strings.Contains(err.Error(), "new_context")) {
					t.Fatal(err)
				}
				err = check("")
				if err == nil || !strings.Contains(err.Error(), "recommend") {
					t.Fatalf("lost recommendation check: %v", err)
				}
				if (toolschema.Failure(err, err.Error()).ErrorKind == toolschema.Outdated) != stale {
					t.Fatalf("retry classification: %v", err)
				}
				if name == "task_review" && len(ForReview(ctx, false).Missing("", "", "Proceed")) != 2 {
					t.Fatal("rework was relaxed")
				}
				if name == "ask_user" && check("Other") == nil {
					t.Fatal("non-option recommendation was accepted")
				}
			})
		}
	}
}
