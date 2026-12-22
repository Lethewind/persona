package larkgate

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/extensions/lark/larkgate"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// w10d2ExtGate is the test-only port adapter over the portable extension
// classifier, matching internal/modules/lark/larkgate.Gate (which is the
// composition-root wrapper the node binary registers). The engine package must
// not import internal/modules, so the relocated suites wire the same rules
// through the extension leaf directly.
type w10d2ExtGate struct{ larkgate.Classifier }

func (g w10d2ExtGate) CLIBotOutbound(path string, args []string) bool {
	return (path == "/im/+messages-send" || path == "/im/+messages-reply") && g.CLIBotActor(args)
}

func (g w10d2ExtGate) CLIBypassSafe(path, risk string, args []string) bool {
	if g.CLIRead("CLI", risk) {
		return true
	}
	if _, boundary, ok := g.ClassifyAction("CLI", path); ok && boundary != larkgate.BoundaryOrdinary {
		return boundary == larkgate.BoundaryOutbound && g.CLIBotOutbound(path, args)
	}
	return risk == "write"
}

// shellQuote is the node root package's osproc.ShellQuote alias, used by the
// relocated shell-script fixture tests.
var shellQuote = osproc.ShellQuote

// W10-1d2 engine twin of node's Full-access bypass classification harness
// (internal/node/assistant_bypass_test.go assertAssistantBypassClassification).
//
// The node helper deliberately discards the historical per-table cards hint and
// derives the live expectation from the pure engine owner-send boundary:
//
//	cards = 0
//	if bypassClassifiedOwnerMessageSend(...) { cards = 1 }
//
// It then drives the real *Node PreToolUse hook and the Codex adapter; those
// host paths remain covered by the integration tests left in package node. The
// tables relocated here pin the same engine classification with the same
// deterministic risk table and login-shell PATH the node seeds.
//
// testdata/w10d2_bypass_truth.json is a characterization golden captured from
// the pristine merge-base node test binary: one row per table/subtest name with
// the card count the reference helper computed. The twin helper asserts the
// recomputed engine boundary against that captured truth, so a rule mutation
// that changes any relocated classification goes red here.

type w10d2TruthRow struct {
	Name     string `json:"name"`
	Cards    int    `json:"cards"`
	Authored int    `json:"authored"`
}

var (
	w10d2GateOnce  sync.Once
	w10d2TruthOnce sync.Once
	w10d2Truth     map[string]int
)

func w10d2WireModuleGate() {
	w10d2GateOnce.Do(func() {
		// Same provider the composition root registers under the "lark" id. The
		// zero moduleswitch.Set has every module on, as a node without a hub
		// feature marker runs.
		larkgateport.Provide("lark", w10d2ExtGate{})
	})
}

func w10d2LoadTruth(t *testing.T) map[string]int {
	t.Helper()
	w10d2TruthOnce.Do(func() {
		raw, err := os.ReadFile("testdata/w10d2_bypass_truth.json")
		if err != nil {
			panic("w10d2 golden truth missing: " + err.Error())
		}
		var rows []w10d2TruthRow
		if err := json.Unmarshal(raw, &rows); err != nil {
			panic("w10d2 golden truth invalid: " + err.Error())
		}
		w10d2Truth = make(map[string]int, len(rows))
		for _, r := range rows {
			w10d2Truth[r.Name] = r.Cards
		}
	})
	return w10d2Truth
}

func w10d2Risk() LarkRisk {
	return LarkRisk(func(words []string) string {
		switch strings.Join(words, " ") {
		case "docs +fetch":
			return "read"
		case "docs +create":
			return "write"
		case "im messages get":
			return LarkCLIMissing
		default:
			return ""
		}
	})
}

func w10d2ExtraPATH() LarkExtraPATH {
	return func() []string { return []string{"/opt/login/bin"} }
}

func w10d2Verdict(t *testing.T, command string, gates []proto.CommandGate) LarkVerdict {
	t.Helper()
	w10d2WireModuleGate()
	cfg := olCfg()
	if len(gates) > 0 {
		cfg.Gates = gates
	}
	return ClassifyLarkRelaxedWithPolicy(command, cfg.Gates, t.TempDir(), w10d2Risk(), w10d2ExtraPATH(), true, LarkDownloadOpts{})
}

// bypassClassifiedOwnerMessageSend is the engine twin of the node helper.
func bypassClassifiedOwnerMessageSend(t *testing.T, command string, gates ...proto.CommandGate) bool {
	t.Helper()
	v := w10d2Verdict(t, command, gates)
	return LarkCallsHaveUserMessageSend(v.Calls)
}

// assertAssistantBypassClassification mirrors the node helper's effective
// assertion. The authored cards hint is intentionally ignored exactly as the
// node helper ignores it; the live expected boundary is the pure owner-send
// outcome the helper recomputes. When the call site has a captured golden row,
// the recomputed boundary must match the reference node binary's card count.
func assertAssistantBypassClassification(t *testing.T, command string, authored int, gates ...proto.CommandGate) {
	t.Helper()
	w10d2WireModuleGate()
	gotCard := 0
	if bypassClassifiedOwnerMessageSend(t, command, gates...) {
		gotCard = 1
	}
	if want, ok := w10d2LoadTruth(t)[t.Name()]; ok {
		if gotCard != want {
			t.Fatalf("bypass oracle for %s = %d card(s), golden truth %d (authored hint %d); command=%q",
				t.Name(), gotCard, want, authored, command)
		}
	}
}

// needsLarkGateForCommand is the engine twin of the node module skip helper.
func needsLarkGateForCommand(t testing.TB, command string) {
	t.Helper()
	w10d2WireModuleGate()
	if LarkGateRules() != nil {
		return
	}
	for _, needle := range []string{"lark-cli", `lark\-cli`, "lark-c?i", "lark-{cli", "lark''-cli", `lark""-cli`, `lark-c\li`} {
		if strings.Contains(command, needle) {
			t.Skip("built without the lark module (internal/node/larkgateport)")
		}
	}
}

func needsLarkGate(t testing.TB) {
	t.Helper()
	w10d2WireModuleGate()
	if LarkGateRules() == nil {
		t.Skip("built without the lark module (internal/node/larkgateport)")
	}
}
