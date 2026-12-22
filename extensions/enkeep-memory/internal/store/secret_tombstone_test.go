package store

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/redact"
)

func tombstoneFileSHA256(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestV07SecretRedactionTombstoneAndPreIngest(t *testing.T) {
	dir := t.TempDir()
	suspicious86 := "aB9kLm2Pq7Rs4Tu8Vw1Xy3Za6Bc0De5Fg9Hi2Jk4Mn7Op1Qr6St8Uv2Wx5Yz0Ab3Cd7Ef9Gh1Ij4Kl6Mn8OpQr"
	legacyQuote := "webhook endpoint https://example.invalid/hooks/v2/" + suspicious86 + " configured"
	benignQuote := "merged commit 0123456789abcdef0123456789abcdef01234567 for session 550e8400-e29b-41d4-a716-446655440000"

	legacyRef := entry.QuoteRefFor(legacyQuote)
	benignRef := entry.QuoteRefFor(benignQuote)

	// Seed a legacy quotes-v3.jsonl containing an unredacted 86-char secret and a benign commit/UUID quote.
	quotesPath := filepath.Join(dir, "quotes-v3.jsonl")
	rawSidecar := `{"k":"` + legacyRef + `","q":"` + legacyQuote + `"}` + "\n" +
		`{"k":"` + benignRef + `","q":"` + benignQuote + `"}` + "\n"
	if err := os.WriteFile(quotesPath, []byte(rawSidecar), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.Entries["e-legacy"] = &entry.Entry{
		ID: "e-legacy", Facet: entry.Tools, Status: entry.Stable, Text: "Use vault for webhook URL",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/c1", Day: "2026-12-01", QuoteRef: legacyRef},
			{Source: entry.SrcChat, Ref: "chats/c1", Day: "2026-12-01", QuoteRef: benignRef},
		},
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	quotesHashBefore := tombstoneFileSHA256(t, quotesPath)
	stateHashBefore := tombstoneFileSHA256(t, filepath.Join(dir, "state.json"))

	// Dry run detects the 86-char secret without creating any tombstone file.
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	dryRep, err := st.RedactExistingSecrets(now, true)
	if err != nil {
		t.Fatal(err)
	}
	if dryRep.SidecarQuotesScanned != 2 || dryRep.QuotesMatched != 1 || dryRep.NewTombstones != 1 || dryRep.ByReason[redact.ReasonEntropy] != 1 {
		t.Fatalf("unexpected dry scan report: %+v", dryRep)
	}
	if _, err := os.Stat(filepath.Join(dir, "quote-redactions.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("dry run should not create quote-redactions.jsonl")
	}

	// Apply writes ONLY quote-redactions.jsonl (never modifies quotes-v3.jsonl or state.json in place).
	appRep, err := st.RedactExistingSecrets(now, false)
	if err != nil {
		t.Fatal(err)
	}
	if appRep.NewTombstones != 1 || appRep.TotalTombstoned != 1 {
		t.Fatalf("unexpected apply report: %+v", appRep)
	}
	if got := tombstoneFileSHA256(t, quotesPath); got != quotesHashBefore {
		t.Fatalf("quotes-v3.jsonl was modified in place: before=%s after=%s", quotesHashBefore, got)
	}
	if got := tombstoneFileSHA256(t, filepath.Join(dir, "state.json")); got != stateHashBefore {
		t.Fatalf("state.json was modified in place: before=%s after=%s", stateHashBefore, got)
	}

	// Tombstone file must NOT contain any raw secret bytes.
	tombRaw, err := os.ReadFile(filepath.Join(dir, "quote-redactions.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(tombRaw), suspicious86) {
		t.Fatalf("quote-redactions.jsonl leaked raw secret")
	}

	// QuoteOf suppresses the tombstoned quote (Forget semantics) while benign quote remains readable.
	if got := st.S.QuoteOf(entry.Evidence{QuoteRef: legacyRef}); got != "" {
		t.Fatalf("tombstoned quote must return empty string, got %q", got)
	}
	if got := st.S.QuoteOf(entry.Evidence{QuoteRef: benignRef}); got != benignQuote {
		t.Fatalf("benign quote altered: got %q, want %q", got, benignQuote)
	}

	// Reopening the store persists tombstone suppression and makes a second apply idempotent.
	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := st2.S.QuoteOf(entry.Evidence{QuoteRef: legacyRef}); got != "" {
		t.Fatalf("reopened store leaked tombstoned quote: %q", got)
	}
	rep2, err := st2.RedactExistingSecrets(now, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.NewTombstones != 0 || rep2.AlreadyTombstoned != 1 {
		t.Fatalf("second apply not idempotent: %+v", rep2)
	}

	// Pre-ingest redaction: appending a new quote with a secret redacts it before writing to quotes-v3.jsonl.
	newSecret := "token " + "sk-proj-" + "AbCdEfGhIjKlMnOpQrStUvWx012345"
	redactedExpected := redact.Redact(newSecret)
	newRef := entry.QuoteRefFor(redactedExpected)
	st2.S.Entries["e-new"] = &entry.Entry{
		ID: "e-new", Facet: entry.Tools, Status: entry.Stable, Text: "Store API keys in vault",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/c2", Day: "2026-12-02", Quote: newSecret}},
	}
	if err := st2.Save(); err != nil {
		t.Fatal(err)
	}
	if st2.S.Entries["e-new"].Evidence[0].QuoteRef != newRef {
		t.Fatalf("expected pre-ingest redacted QuoteRef %q, got %q", newRef, st2.S.Entries["e-new"].Evidence[0].QuoteRef)
	}
	gotNew := st2.S.QuoteOf(st2.S.Entries["e-new"].Evidence[0])
	if gotNew != redactedExpected || redact.Secret(gotNew) {
		t.Fatalf("new quote was not redacted before sidecar write: %q", gotNew)
	}
}
