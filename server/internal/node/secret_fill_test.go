package node

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// Synthetic values shared by the Cua driver fill tests (computer_fill_test.go) and the core secret-stage tests. The
// browser fill orchestration tests live with the computer-use module and keep their own copies.
const (
	fillTestPassword = "synthetic-password-7c41e2a9"
	// RFC 6238's SHA-1 secret ("12345678901234567890"), as 1Password keeps a one-time password field.
	fillTestOTP = "otpauth://totp/Example:me@example.com?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&issuer=Example"
)

// stageFillForTest stages values for a fill call as the manager does: a key, then the values sealed to it.
func stageFillForTest(t *testing.T, n *Node, values ...string) (proto.SecretStageResult, error) {
	t.Helper()
	out, err := n.secretStageCall(json.RawMessage(`{"check":true,"fill":true}`))
	if err != nil {
		skipWhereStagingIsRefused(t, err)
		t.Fatalf("check: %v", err)
	}
	k := out.(proto.SecretStageResult)
	raw := make([][]byte, 0, len(values))
	for _, v := range values {
		raw = append(raw, []byte(v))
	}
	sealed, err := proto.SealSecretFill(k.Key, k.KeyID, raw)
	if err != nil {
		t.Fatal(err)
	}
	params, _ := json.Marshal(proto.SecretStageParams{KeyID: k.KeyID, Sealed: sealed, Fill: true})
	res, err := n.secretStageCall(params)
	if err != nil {
		return proto.SecretStageResult{}, err
	}
	return res.(proto.SecretStageResult), nil
}

func TestFillTicketsAndStartTicketsDoNotMix(t *testing.T) {
	n := handoffTestNode()
	fill, err := stageFillForTest(t, n, "short", fillTestPassword)
	if err != nil || fill.Ticket == "" {
		t.Fatalf("stage fill = %+v, %v", fill, err)
	}
	if n.handoffs().has(fill.Ticket) || n.handoffs().reserve(fill.Ticket) || n.handoffs().take(fill.Ticket, true) != nil {
		t.Fatal("an Agent start could take a fill's values")
	}
	// take above dropped it, as a start that names a ticket it may not use does: stage again.
	fill, _ = stageFillForTest(t, n, "short", fillTestPassword)
	env, err := stageForTest(t, n, envVar("GITHUB_TOKEN", handoffTestValue))
	if err != nil {
		t.Fatal(err)
	}
	if n.handoffs().takeFill(env.Ticket) != nil || !n.handoffs().has(env.Ticket) {
		t.Fatal("a browser call could take an Agent's values, or dropped them")
	}
	values := n.handoffs().takeFill(fill.Ticket)
	if len(values) != 2 || string(values[0]) != "short" || string(values[1]) != fillTestPassword {
		t.Fatalf("takeFill = %q", values)
	}
	if n.handoffs().takeFill(fill.Ticket) != nil {
		t.Fatal("a fill ticket worked twice")
	}
	if strings.Contains(string(n.handoffs().scrub.Line([]byte(`{"a":"short"}`))), "***") {
		t.Fatal("a fill value went into the process-wide scrubber (short ones would garble every output)")
	}
	// A sealed Agent hand-off does not open as fills, nor the other way round.
	out, _ := n.secretStageCall(json.RawMessage(`{"check":true}`))
	k := out.(proto.SecretStageResult)
	sealed, _ := proto.SealSecretEnv(k.Key, k.KeyID, []proto.SecretEnvVar{envVar("GITHUB_TOKEN", handoffTestValue)})
	params, _ := json.Marshal(proto.SecretStageParams{KeyID: k.KeyID, Sealed: sealed, Fill: true})
	if _, err := n.secretStageCall(params); err == nil {
		t.Fatal("an Agent hand-off was staged as fills")
	}
	for _, bad := range [][]string{{}, {"a\x00b"}, {strings.Repeat("x", proto.SecretFillValueMost+1)}, slices.Repeat([]string{"x"}, proto.SecretFillMost+1)} {
		if _, err := stageFillForTest(t, n, bad...); err == nil {
			t.Errorf("staged %d bad value(s)", len(bad))
		}
	}
}

func TestOnlyAResidentNodeAnnouncesSecretFills(t *testing.T) {
	if caps := (&Node{keeperState: newAssistantKeeper()}).capabilities(); !slices.Contains(caps, nodeproto.BrowserSecretFill) {
		t.Fatal("a resident node does not announce secret fills")
	}
	if caps := (&Node{}).capabilities(); slices.Contains(caps, nodeproto.BrowserSecretFill) {
		t.Fatal("a node that serves one connection announces secret fills")
	}
}
