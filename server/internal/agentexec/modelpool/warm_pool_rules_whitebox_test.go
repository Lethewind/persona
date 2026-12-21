package modelpool

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// White-box pool/rule tests migrated verbatim from the node root
// modelrun_agy_pool_test.go and modelrun_agy_pool_procs_test.go (#33387,
// W10-1b1). They exercise only the modelpool scheduling and formatting cores;
// the Node-coupled fake-worker/process contracts stay in the node package.

// warmRulesCheckOutput is the modelpool-side equivalent of the node test
// checkOutput policy: terminal escapes stripped, summarized to one error line.
// The node wrapper additionally runs redactSecrets/redactCheck; the migrated
// fixtures carry no keys, URLs or IPs, so the textfmt pipeline alone yields
// the identical strings (verified case by case).
func warmRulesCheckOutput(text string) string {
	return textfmt.LauncherErrorSummary(textfmt.StripTerminalEscapes(text), 400)
}

// warmRulesErrorCode mirrors the node runCode helper: the structured code of
// an rpc.Error, "" for any other error.
func warmRulesErrorCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func TestModelRunAgyWarmLRUNeverEvictsBusy(t *testing.T) {
	pool := NewPool()
	pool.SetMaxWorkers(1)
	busyKey := NewWarmKey(NewProcKey("managed:busy", [32]byte{}), "", [32]byte{}, "", "")
	if _, _, ok := pool.Acquire(busyKey, "hello"); !ok {
		t.Fatal("first acquire failed")
	}
	otherKey := NewWarmKey(NewProcKey("managed:other", [32]byte{}), "", [32]byte{}, "", "")
	if _, victim, ok := pool.Acquire(otherKey, "hello"); ok || victim != nil {
		t.Fatalf("a full pool of busy workers must send the request cold, got ok=%v victim=%v", ok, victim != nil)
	}
	pool.Release(busyKey.Proc(), nil, false, false)
	if _, _, ok := pool.Acquire(otherKey, "hello"); !ok {
		t.Fatal("acquire after the busy slot was freed failed")
	}
}

func TestPromptMatchesSlashCommandBoundaries(t *testing.T) {
	cmds := map[string]struct{}{
		"plan":     {},
		"grill-me": {},
		"learn":    {},
		"custom":   {},
	}
	shouldMatch := []string{
		"/plan",
		"/PLAN",
		"please check /plan now",
		"try (/grill-me) before coding",
		"run /learn.",
		"line1\n/custom\nline2",
		"帮我 /plan 一下",
	}
	for _, s := range shouldMatch {
		if !PromptMatchesSlashCommand(s, cmds) {
			t.Errorf("expected slash command match for %q", s)
		}
	}
	shouldNotMatch := []string{
		"/plan/file.txt",
		"/etc/plan/file.txt",
		"./plan",
		"foo/plan",
		"https://example.com/plan",
		"/plan.md",
		"/planning",
		"/plan-v2",
		"/plan_1",
		"plain prompt without slash",
	}
	for _, s := range shouldNotMatch {
		if PromptMatchesSlashCommand(s, cmds) {
			t.Errorf("unexpected slash command match for path/text %q", s)
		}
	}
}

func TestAgyACPRPCErrorPreservesDataDetail(t *testing.T) {
	sanitize := warmRulesCheckOutput
	t.Run("replaces generic internal error with string data", func(t *testing.T) {
		err := ACPRPCError("agy", NewRPCError(
			-32603,
			"Internal error",
			json.RawMessage(`"RESOURCE_EXHAUSTED (code 429): Individual quota reached"`),
		), sanitize)
		if err == nil || !strings.Contains(err.Error(), "RESOURCE_EXHAUSTED (code 429): Individual quota reached") {
			t.Fatalf("err = %v, want quota detail from error.data", err)
		}
		if strings.Contains(err.Error(), "Internal error") {
			t.Fatalf("err = %v, should replace generic Internal error", err)
		}
	})

	t.Run("appends structured details field", func(t *testing.T) {
		err := ACPRPCError("agy", NewRPCError(
			-32603,
			"Request failed",
			json.RawMessage(`{"details":"model gemini-foo unavailable"}`),
		), sanitize)
		if err == nil || !strings.Contains(err.Error(), "Request failed: model gemini-foo unavailable") {
			t.Fatalf("err = %v, want structured details appended", err)
		}
	})

	t.Run("extracts nested error.message", func(t *testing.T) {
		err := ACPRPCError("agy", NewRPCError(
			-32603,
			"Internal error",
			json.RawMessage(`{"error":{"message":"upstream overloaded"}}`),
		), sanitize)
		if err == nil || !strings.Contains(err.Error(), "upstream overloaded") {
			t.Fatalf("err = %v, want nested error.message", err)
		}
	})

	t.Run("avoids duplicating identical detail", func(t *testing.T) {
		err := ACPRPCError("agy", NewRPCError(
			-32602,
			"invalid model",
			json.RawMessage(`"invalid model"`),
		), sanitize)
		if err == nil || err.Error() != "model.run: invalid model" {
			t.Fatalf("err = %v, want %q", err, "model.run: invalid model")
		}
	})

	t.Run("keeps auth errors mapped to CodeModelRunLoggedOut", func(t *testing.T) {
		err := ACPRPCError("agy", NewRPCError(
			-32000,
			"Internal error",
			json.RawMessage(`{"details":"Authentication required"}`),
		), sanitize)
		if warmRulesErrorCode(err) != proto.CodeModelRunLoggedOut {
			t.Fatalf("err = %v, want CodeModelRunLoggedOut", err)
		}
	})
}
