package history

import (
	"strings"
	"testing"
)

// Model answers may arrive wrapped in a markdown code fence or with surrounding
// prose; parseContractObservations must extract the outermost balanced JSON
// object.

func TestExtractContractJSONFencesAndProse(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "plain",
			raw:  `{"observations":[]}`,
			want: `{"observations":[]}`,
		},
		{
			name: "json fence",
			raw:  "Here is the answer:\n```json\n" + `{"observations":[{"facet":"world"}]}` + "\n```\nThanks.",
			want: `{"observations":[{"facet":"world"}]}`,
		},
		{
			name: "bare fence",
			raw:  "```\n" + `{"observations":[]}` + "\n```",
			want: `{"observations":[]}`,
		},
		{
			name: "braces inside strings",
			raw:  `prefix {"observations":[{"text":"a } b { c"}]} suffix`,
			want: `{"observations":[{"text":"a } b { c"}]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := extractContractJSON(tc.raw)
			if got != tc.want {
				t.Fatalf("extractContractJSON = %q, want %q", got, tc.want)
			}
			obs, _, perr := parseContractObservations(tc.raw)
			if perr != nil {
				t.Fatalf("parseContractObservations: %v", perr)
			}
			if tc.name == "json fence" && len(obs) != 1 {
				t.Fatalf("fenced answer parsed %d observations, want 1", len(obs))
			}
		})
	}
}

func TestParseContractObservationsFencedEndToEnd(t *testing.T) {
	raw := "```json\n" + synthEduAnswer + "\n```"
	p, err := ProjectUnit(QueueItem{Chat: "c", Day: "2012-09-01", Fingerprint: "f"}, raw, "2026-12-05T00:00:00Z")
	if err != nil {
		t.Fatalf("ProjectUnit with fenced answer: %v", err)
	}
	if len(p.Entries) != 1 || p.Entries[0].Evidence[0].Era != "history" {
		t.Fatalf("fenced projection wrong: %+v", p.Entries)
	}
	if !strings.Contains(p.RawAnswer, "```") {
		t.Fatal("RawAnswer retains the original verbatim text including fence")
	}
}
