package assistant

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/node/sessionexec/transcripttail"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestFallbackFitValuesReadsConversationAndCatalog(t *testing.T) {
	list := proto.LauncherModels{Agent: "codex", Models: []proto.AgentModel{
		{ID: "native-default", Default: true},
		{ID: "earlier-1m"},
		{ID: "earlier-272k"},
		{ID: "big-1m"},
		{ID: "small-131k"},
		{ID: "small-131k-fast"},
		{ID: "wide-2m"},
		{ID: "wide-2m-reasoning"},
	}}
	windows := map[string]int{
		"native-default": 1000000, "earlier-1m": 1000000, "earlier-272k": 272000, "big-1m": 1000000,
		"small-131k": 124518, "small-131k-fast": 124518, "wide-2m": 2000000, "wide-2m-reasoning": 2000000,
	}
	for _, c := range []struct {
		configured, current string
		prefer              int
	}{
		{"earlier-272k", "big-1m", 272000},   // the configured model's window, not the failed fallback's
		{"", "small-131k", 1000000},          // the launcher default it stands for
		{"custom-id", "big-1m", 1000000},     // a model the catalog does not know: the one that failed
		{"custom-id", "custom-too", 1000000}, // neither known: the window the transcript recorded
	} {
		need, prefer := FallbackFitValues(list, windows, 193884, 1000000, c.configured, c.current)
		if need != 242355 || prefer != c.prefer {
			t.Errorf("%s/%s: need %d prefer %d, want 242355 and %d", c.configured, c.current, need, prefer, c.prefer)
		}
	}
}

func TestWindowCatalogCachingAndExpiry(t *testing.T) {
	cat := W122NewWindowCatalog()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	calls := 0
	load := func() ([]byte, error) {
		calls++
		return []byte(`{"models":[{"slug":"big-1m","context_window":1000000},{"slug":"small","context_window":131072,"effective_context_window_percent":95}]}`), nil
	}

	got, err := cat.Windows("k1", base, CodexWindowsTTL, load)
	if err != nil || got["big-1m"] != 1000000 || got["small"] != 124518 || calls != 1 {
		t.Fatalf("first load got=%v err=%v calls=%d", got, err, calls)
	}
	// Still fresh 1ns before TTL: must not invoke load again.
	got2, err := cat.Windows("k1", base.Add(CodexWindowsTTL-time.Nanosecond), CodexWindowsTTL, load)
	if err != nil || got2["big-1m"] != 1000000 || calls != 1 {
		t.Fatalf("cached load got=%v err=%v calls=%d", got2, err, calls)
	}
	// Expired at exact TTL boundary: reloads.
	_, err = cat.Windows("k1", base.Add(CodexWindowsTTL), CodexWindowsTTL, load)
	if err != nil || calls != 2 {
		t.Fatalf("expired load err=%v calls=%d, want 2", err, calls)
	}

	// Failed reads are cached for TTL too so a Codex without `debug models` is not re-probed every step.
	failCalls := 0
	failLoad := func() ([]byte, error) {
		failCalls++
		return nil, errors.New("subcommand missing")
	}
	if w, err := cat.Windows("fail-key", base, CodexWindowsTTL, failLoad); err == nil || w != nil || failCalls != 1 {
		t.Fatalf("first failed load: w=%v err=%v calls=%d", w, err, failCalls)
	}
	if w, err := cat.Windows("fail-key", base.Add(CodexWindowsTTL-time.Second), CodexWindowsTTL, failLoad); err != nil || w != nil || failCalls != 1 {
		t.Fatalf("cached failed load should short-circuit: w=%v err=%v calls=%d", w, err, failCalls)
	}
	if _, err := cat.Windows("fail-key", base.Add(CodexWindowsTTL), CodexWindowsTTL, failLoad); err == nil || failCalls != 2 {
		t.Fatalf("expired failed load should retry: err=%v calls=%d", err, failCalls)
	}

	// Inserting more than 64 keys bounds cache size cleanly without panicking.
	for i := range 70 {
		if _, err := cat.Windows(fmt.Sprintf("evict-%d", i), base, CodexWindowsTTL, load); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCodexDebugModelsScriptPure(t *testing.T) {
	if sh := CodexDebugModelsScript("codex", false); !strings.Contains(sh, `codex "$@" debug models "${__persona_args[@]}"`) || !strings.HasSuffix(sh, "\ncodex") {
		t.Errorf("shell launcher script: %s", sh)
	}
	if sh := CodexDebugModelsScript("/bin/personad launch gw", true); !strings.HasSuffix(sh, " launch gw debug models") {
		t.Errorf("managed launcher script: %s", sh)
	}
}

func recordedFallbackList() (proto.LauncherModels, []byte) {
	list := proto.LauncherModels{Agent: "codex", Models: []proto.AgentModel{
		{ID: "native-default", Default: true},
		{ID: "earlier-1m"},
		{ID: "earlier-272k"},
		{ID: "big-1m"},
		{ID: "small-131k"},
		{ID: "small-131k-fast"},
		{ID: "wide-2m"},
		{ID: "wide-2m-reasoning"},
	}}
	type catalogEntry struct {
		Slug   string `json:"slug"`
		Window int    `json:"context_window"`
	}
	raw, _ := json.Marshal(map[string]any{
		"models": []catalogEntry{
			{Slug: "native-default", Window: 1000000},
			{Slug: "earlier-1m", Window: 1000000},
			{Slug: "earlier-272k", Window: 272000},
			{Slug: "big-1m", Window: 1000000},
			{Slug: "small-131k", Window: 124518},
			{Slug: "small-131k-fast", Window: 124518},
			{Slug: "wide-2m", Window: 2000000},
			{Slug: "wide-2m-reasoning", Window: 2000000},
		},
	})
	return list, raw
}

// The recorded failure end to end: the chain reads the rollout context and Codex catalog and goes to a model that holds
// the conversation.
func TestAssistantRecoveryChoosesAFallbackThatHoldsTheConversation(t *testing.T) {
	list, catalog := recordedFallbackList()
	const id = "11111111-2222-3333-4444-555555555555"
	rollout := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(rollout, []byte(
		`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"`+id+`","cwd":"/example"}}`+"\n"+
			`{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":193884},"last_token_usage":{"input_tokens":193884},"model_context_window":1000000}}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(rollout)
	if err != nil {
		t.Fatal(err)
	}
	meta := transcripttail.ReadQuickMeta(rollout, info)
	var owner Owner
	rs := NewRecoveries()
	p := NewProcess(agentexec.ProcessStart{ID: id, Agent: "codex", Launcher: "codex"}, agentexec.ProcessRun{}, modelswitch.Execution{Model: "big-1m"}, nil)
	owner.Register(id, "", p)
	retry := nextFailure(&owner, rs, p)
	retry.Sent()
	retry.Ended()
	attempt := nextFailure(&owner, rs, p)
	fit, err := attempt.FallbackFit(t.TempDir(), list, meta.ContextTokens, meta.ContextWindow, func() ([]byte, error) { return catalog, nil })
	if err != nil || fit.Need() != 242355 || fit.Prefer() != 1000000 {
		t.Fatalf("fit %d/%d: %v", fit.Need(), fit.Prefer(), err)
	}
	if _, ok := attempt.Switch(&owner, list, fit); !ok || attempt.Execution().Model != "wide-2m" {
		t.Fatalf("selected %q, want wide-2m", attempt.Execution().Model)
	}
}

// The launcher's codex runs `debug models` as it runs app-server: a shell launcher through the wrapper that keeps a
// user's codex() function, a managed one through personad launch with the subcommand after its words.
func TestCodexDebugModelsScript(t *testing.T) {
	if sh := CodexDebugModelsScript("codex", false); !strings.Contains(sh, `codex "$@" debug models "${__persona_args[@]}"`) ||
		!strings.HasSuffix(sh, "\ncodex") {
		t.Errorf("shell launcher: %s", sh)
	}
	if sh := CodexDebugModelsScript("/bin/personad launch gw", true); !strings.HasSuffix(sh, " launch gw debug models") {
		t.Errorf("managed launcher: %s", sh)
	}

	if runtime.GOOS != "windows" {
		// A managed launcher is several command words. Execute them to check the
		// subcommand is delivered exactly once and after the launcher name.
		script := CodexDebugModelsScript("printf '%s\\n' launch gw", true)
		out, err := exec.CommandContext(t.Context(), "bash", "-c", script).CombinedOutput()
		if err != nil || string(out) != "launch\ngw\ndebug\nmodels\n" {
			t.Fatalf("managed command output %q: %v", out, err)
		}
	}
}

func nextFailure(owner *Owner, rs *Recoveries, p *Process) *Attempt {
	failure := "API Error: 503 no eligible upstream account is currently available"
	verdict := assistantrecovery.ClassifyFailure(true, true, false, false, true, false, "", failure, "", time.Time{}, time.Now(), 0, nil)
	attempt, _ := rs.Next(owner, p, nil, NewFailure(failure, nil), verdict)
	return attempt
}
