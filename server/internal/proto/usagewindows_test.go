package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAntigravityModelScopePartner(t *testing.T) {
	for name, want := range map[string]string{"partner": "claude/gpt", "partner models": "claude/gpt", " Partner Models ": "claude/gpt", "gemini": "gemini", "Gemini models": "gemini"} {
		if got := AntigravityModelScope(name); got != want {
			t.Errorf("scope of %q = %q, want %q", name, got, want)
		}
	}
}

func TestUsageAccountCreditsAvailableWireCompat(t *testing.T) {
	plain, err := json.Marshal(UsageAccount{Provider: "codex", Name: "Codex Pro", Windows: []UsageWindow{}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "credits_available") {
		t.Fatalf("CreditsAvailable=false must be omitted on the wire, got %s", plain)
	}
	var legacy UsageNodeAccount
	if err := json.Unmarshal(plain, &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.CreditsAvailable {
		t.Fatalf("legacy payload without credits_available must default to false, got %+v", legacy)
	}

	withCredits, err := json.Marshal(UsageNodeAccount{
		UsageAccount: UsageAccount{Provider: "codex", Name: "Codex Pro", CreditsAvailable: true, Windows: []UsageWindow{}},
		AccountKey:   "acct",
		SourceKey:    "src",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(withCredits), `"credits_available":true`) {
		t.Fatalf("expected credits_available:true on wire, got %s", withCredits)
	}
	var decoded UsageNodeAccount
	if err := json.Unmarshal(withCredits, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.CreditsAvailable || decoded.AccountKey != "acct" || decoded.SourceKey != "src" {
		t.Fatalf("round-trip decoded = %+v", decoded)
	}
}
