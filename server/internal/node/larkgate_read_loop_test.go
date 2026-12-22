//go:build !node_shard || node_larkgate

package node

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLarkGateATSReadLoops(t *testing.T) {
	gate := proxiedGate("http://api.example.test")
	gate.Command, gate.Title = "ats", "ATS"
	cfg := proto.AssistantLark{Gates: []proto.CommandGate{gate}}
	for _, tc := range []struct {
		name, command string
		paths         []string
	}{
		{
			name:    "pipefail evidence loop and trailing read",
			command: `set -o pipefail; for n in 94 95 96 97 98 99; do timeout 20 ats GET "/tasks/task_$n/evidence" | jq -ce '.data' || exit $?; done; timeout 20 ats GET /tasks/task_99 | jq -ce '.data'`,
			paths: []string{"/tasks/task_94/evidence", "/tasks/task_95/evidence", "/tasks/task_96/evidence", "/tasks/task_97/evidence",
				"/tasks/task_98/evidence", "/tasks/task_99/evidence", "/tasks/task_99"},
		},
		{
			name:    "pipefail task loop",
			command: `set -o pipefail; for n in 94 95 96 97 98; do timeout 20 ats GET "/tasks/task_$n" | jq -ce '.data' || exit $?; done`,
			paths:   []string{"/tasks/task_94", "/tasks/task_95", "/tasks/task_96", "/tasks/task_97", "/tasks/task_98"},
		},
		{
			name:    "timeout and zsh pipefail",
			command: `timeout 20 zsh -o pipefail -c 'for id in task_97 task_99; do ats GET "/tasks/$id/evidence" | jq -c .data || exit; done'`,
			paths:   []string{"/tasks/task_97/evidence", "/tasks/task_99/evidence"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd := t.TempDir()
			v := classifyLark(tc.command, cfg.Gates, cwd, nil)
			_, write, _ := larkgate.GateWriteDepth(cfg.Gates, tc.command, 0)
			if v.Deny != "" || v.Unknown || v.Unparsed || v.Unsure || !larkgate.WholeCommandReads(cfg.Gates, v, write) {
				t.Errorf("verdict = %+v, write fallback = %t; want a classified read", v, write)
			}
			var paths []string
			for _, c := range v.Calls {
				if c.Method != http.MethodGet || larkDecision(cfg, c) != "allow" {
					t.Errorf("call = %+v; want an allowed GET", c)
				}
				paths = append(paths, c.Path)
			}
			if !slices.Equal(paths, tc.paths) {
				t.Errorf("read paths = %v, want %v", paths, tc.paths)
			}

			n, fh := readCardBypassNode(t, cfg)
			decision, reason, err := n.larkCheck(t.Context(), testThread, cwd, tc.command,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if cards := fh.interactions(); err != nil || decision != "allow" || len(cards) != 0 {
				t.Errorf("bypass decision = %q (%s), err = %v, cards = %+v; want allow without a card", decision, reason, err, cards)
			}
		})
	}
}

func TestLarkGateATSCompoundProxyWritesStillRequireStandaloneCalls(t *testing.T) {
	gate := proxiedGate("http://api.example.test")
	gate.Command, gate.Title = "ats", "ATS"
	cfg := proto.AssistantLark{Gates: []proto.CommandGate{gate}}
	for _, tc := range []struct{ name, args string }{
		{"POST", `POST /tasks/task_97`},
		{"PUT", `PUT /tasks/task_97`},
		{"PATCH", `PATCH /tasks/task_97`},
		{"DELETE", `DELETE /tasks/task_97`},
		{"method override", `GET "/tasks/$id" --request POST`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, fh := readCardBypassNode(t, cfg)
			command := `timeout 20 zsh -o pipefail -c 'for id in task_97 task_99; do ats GET "/tasks/$id" | jq -c .data || exit; ` +
				`timeout 20 ats ` + tc.args + `; done'`
			decision, reason, err := n.larkCheck(t.Context(), testThread, t.TempDir(), command,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil || decision != "deny" || !strings.Contains(reason, "standalone") || len(fh.interactions()) != 0 {
				t.Fatalf("proxy write decision = %q (%s), err = %v, cards = %d; want standalone refusal", decision, reason, err, len(fh.interactions()))
			}
		})
	}
}

func TestLarkGateATSCompoundCommandsKeepApprovalBoundaries(t *testing.T) {
	cfg := proto.AssistantLark{Gates: []proto.CommandGate{{Command: "ats", Title: "ATS"}}}
	for _, tc := range []struct {
		name, command string
		write         bool
	}{
		{"variable method", `set -o pipefail; for n in 94 95; do timeout 20 ats "$M" "/tasks/task_$n" | jq -ce '.data' || exit $?; done`, false},
		{"loop variable method", `for M in GET HEAD; do timeout 20 ats "$M" /tasks/task_97 | jq -ce '.data' || exit $?; done`, false},
		{"variable command", `timeout 20 zsh -o pipefail -c 'for id in task_97 task_99; do "$CMD" GET "/tasks/$id" | jq -c .data || exit; done'`, false},
		{"unknown gate command", `for n in 94 95; do timeout 20 ats tasks show "task_$n" | jq -ce '.data' || exit $?; done`, false},
		{"opaque pipeline stage", `set -o pipefail; for n in 94 95; do timeout 20 ats GET "/tasks/task_$n" | python3 format.py || exit $?; done`, false},
		{"non-formatting shell test", `for n in 94 95; do [ "$n" -eq 94 ] && timeout 20 ats GET "/tasks/task_$n" | jq -ce '.data' || exit; done`, false},
		{"unrecognized shell control", `set -- changed; for n in 94 95; do timeout 20 ats GET "/tasks/task_$n" | jq -ce '.data' || exit $?; done`, false},
		{"unconfigured outbound write", `for n in 94 95; do timeout 20 ats POST /conversations/example/messages | jq -ce '.data' || exit $?; done`, true},
		{"unconfigured delete", `for n in 94 95; do timeout 20 ats DELETE "/tasks/task_$n" | jq -ce '.data' || exit $?; done`, true},
		{"GET deletion route", `for n in 94 95; do timeout 20 ats GET "/messages/example_$n/recall" | jq -ce '.data' || exit $?; done`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, fh := readCardBypassNode(t, cfg)
			n.persistModes(testThread, proto.ModeDefault, "") // the card is the point: Full access lets it through (#25228)
			decision, reason, err := n.larkCheck(t.Context(), testThread, t.TempDir(), tc.command,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			cards := fh.interactions()
			if err != nil || decision != "deny" || len(cards) != 1 || cards[0].WriteOperation != tc.write {
				t.Fatalf("decision = %q (%s), err = %v, cards = %+v; want a declined approval, write = %t", decision, reason, err, cards, tc.write)
			}
		})
	}
}

func TestLarkGateATSReadLoopChecksEveryRoute(t *testing.T) {
	gate := proxiedGate("http://api.example.test", proto.LarkRule{Method: "GET", Path: "/tasks/task_95", Action: "deny"})
	gate.Command, gate.Title = "ats", "ATS"
	n, fh := readCardBypassNode(t, proto.AssistantLark{Gates: []proto.CommandGate{gate}})
	command := `set -o pipefail; for n in 94 95; do timeout 20 ats GET "/tasks/task_$n" | jq -ce '.data' || exit $?; done`
	decision, reason, err := n.larkCheck(t.Context(), testThread, t.TempDir(), command,
		proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil || decision != "deny" || !strings.Contains(reason, "GET /tasks/task_95") || len(fh.interactions()) != 0 {
		t.Fatalf("read rule decision = %q (%s), err = %v, cards = %d; want denial for the second route", decision, reason, err, len(fh.interactions()))
	}
}
