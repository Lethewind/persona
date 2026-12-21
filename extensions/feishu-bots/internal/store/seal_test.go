package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testHexKey      = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testOtherHexKey = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

type raceSecretProvider struct {
	getCalls int
	winner   string
}

func (p *raceSecretProvider) Get(_ context.Context, _ string) (bool, string, error) {
	p.getCalls++
	if p.getCalls == 1 {
		return false, "", nil // initial miss before concurrent peer wins
	}
	return true, p.winner, nil // re-read returns hub's stored winner
}

func (p *raceSecretProvider) PutIfAbsent(_ context.Context, _, _ string) (bool, error) {
	return false, nil // lost the race: hub kept p.winner
}

func TestEnsureKeyRingUsesWinnerAfterPutIfAbsentRace(t *testing.T) {
	provider := &raceSecretProvider{winner: testHexKey}
	kr, err := EnsureKeyRing(context.Background(), provider, "")
	if err != nil || kr == nil {
		t.Fatalf("EnsureKeyRing failed: %v", err)
	}
	if provider.getCalls != 2 {
		t.Fatalf("expected second Get after losing PutIfAbsent race, got %d calls", provider.getCalls)
	}
	sealed, err := kr.Seal("hello")
	if err != nil {
		t.Fatal(err)
	}
	// Verify ciphertext decrypts with the hub's winning key, not a discarded local candidate.
	winnerKR, err := NewKeyRing(testHexKey)
	if err != nil {
		t.Fatal(err)
	}
	pt, err := winnerKR.Open(sealed)
	if err != nil || pt != "hello" {
		t.Fatalf("winner key could not decrypt sealed value: pt=%q err=%v", pt, err)
	}
}

func TestSealedCredentialsPreservedWhenLockedAndQuarantinedOnWrongKey(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Refuses persisting new plaintext secret without a KeyRing.
	if _, err := st.UpsertBot(BotConfig{
		ID:        "b1",
		AppID:     "cli_1",
		AppSecret: "plaintext_secret_must_never_be_written",
	}); err == nil {
		t.Fatal("expected refusal when saving plaintext secret without KeyRing")
	}

	kr, err := NewKeyRing(testHexKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}

	if _, err := st.UpsertBot(BotConfig{
		ID:        "b1",
		Name:      "Bot One",
		Enabled:   true,
		AppID:     "cli_1",
		AppSecret: "my_super_secret_app_secret",
		Meeting: MeetingConfig{
			CalendarUserToken: "my_super_secret_user_token",
		},
	}); err != nil {
		t.Fatalf("UpsertBot with KeyRing failed: %v", err)
	}

	// Inspect raw state.json on disk: neither secret may appear in plaintext.
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "my_super_secret_app_secret") || strings.Contains(string(raw), "my_super_secret_user_token") {
		t.Fatalf("plaintext secret leaked to disk: %s", raw)
	}
	if !strings.Contains(string(raw), sealedPrefix) {
		t.Fatalf("expected sealed:v1: ciphertext in state.json: %s", raw)
	}

	// Reopen WITHOUT a KeyRing: unrelated writes (rules, permits, another bot) must succeed
	// while preserving b1's sealed ciphertext verbatim.
	lockedStore, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := lockedStore.GrantPermit("b1", "oc_123", ""); err != nil {
		t.Fatalf("locked store must allow unrelated permit save preserving ciphertext: %v", err)
	}
	if _, err := lockedStore.UpsertBot(BotConfig{ID: "b2", Name: "No Secret Bot"}); err != nil {
		t.Fatalf("locked store must allow adding non-secret bot: %v", err)
	}
	if deleted, err := lockedStore.DeleteBot("b2"); err != nil || !deleted {
		t.Fatalf("locked store must allow deleting unrelated bot: deleted=%v err=%v", deleted, err)
	}

	// Reopen with a WRONG key: SetKeyRing must return an error and quarantine b1 (never silently ignore).
	wrongStore, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	wrongKR, _ := NewKeyRing(testOtherHexKey)
	if err := wrongStore.SetKeyRing(wrongKR); err == nil {
		t.Fatal("expected SetKeyRing to surface decryption failure on wrong key")
	}
	if wrongStore.BotSecretError("b1") == "" {
		t.Fatal("expected BotSecretError to quarantine b1 on wrong key")
	}
	b1Wrong, _ := wrongStore.GetBot("b1")
	if !IsSealed(b1Wrong.AppSecret) {
		t.Fatalf("expected ciphertext retained on failed unlock, got %q", b1Wrong.AppSecret)
	}

	// Reopen with the CORRECT key: original values restored cleanly and quarantine cleared.
	goodStore, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := goodStore.SetKeyRing(kr); err != nil {
		t.Fatalf("SetKeyRing with correct key failed: %v", err)
	}
	if goodStore.BotSecretError("b1") != "" {
		t.Fatalf("unexpected secret error after valid unlock: %s", goodStore.BotSecretError("b1"))
	}
	got, ok := goodStore.GetBot("b1")
	if !ok {
		t.Fatal("bot b1 not found after reload")
	}
	if got.AppSecret != "my_super_secret_app_secret" || got.Meeting.CalendarUserToken != "my_super_secret_user_token" {
		t.Fatalf("decrypted secrets mismatch: %+v", got)
	}
}
