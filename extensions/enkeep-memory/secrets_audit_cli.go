package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
)

type auditSecretsOutput struct {
	Scan                     store.SecretScanReport `json:"scan"`
	NegativeCanariesTested   int                    `json:"negative_canaries_tested"`
	NegativeCanariesFalsePos int                    `json:"negative_canaries_false_positives"`
	QuotesFileSHA256Before   string                 `json:"quotes_file_sha256_before,omitempty"`
	QuotesFileSHA256After    string                 `json:"quotes_file_sha256_after,omitempty"`
	QuotesFileUnchanged      bool                   `json:"quotes_file_unchanged"`
	StateFileSHA256Before    string                 `json:"state_file_sha256_before,omitempty"`
	StateFileSHA256After     string                 `json:"state_file_sha256_after,omitempty"`
	StateFileUnchanged       bool                   `json:"state_file_unchanged"`
	TombstonedQuoteLeakCount int                    `json:"tombstoned_quote_leak_count"`
}

func sha256FileIfExists(path string) (string, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// auditSecretsCmd runs a 0-model credential scan and optional append-only redaction-tombstone pass on a state directory
// (never mutating quotes-v3.jsonl or state.json in place, and never printing raw quote text).
func auditSecretsCmd(args []string) error {
	fs := flag.NewFlagSet("audit-secrets", flag.ContinueOnError)
	stateDir := fs.String("state", "", "state directory (use a copy when passing -apply)")
	apply := fs.Bool("apply", false, "write append-only quote-redactions.jsonl tombstones without mutating quotes-v3.jsonl")
	outPath := fs.String("out", "", "optional JSON report output path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		return fmt.Errorf("-state is required")
	}

	quotesPath := filepath.Join(*stateDir, "quotes-v3.jsonl")
	statePath := filepath.Join(*stateDir, "state.json")
	quotesBefore, err := sha256FileIfExists(quotesPath)
	if err != nil {
		return err
	}
	stateBefore, err := sha256FileIfExists(statePath)
	if err != nil {
		return err
	}

	st, err := store.Open(*stateDir)
	if err != nil {
		return err
	}
	// The audit scans every entry: a cold tier is read in (read only; this tool never saves the state).
	if _, err := holdColdCorpus(st); err != nil {
		return err
	}
	scanRep, err := st.RedactExistingSecrets(time.Now().UTC(), !*apply)
	if err != nil {
		return err
	}

	quotesAfter, err := sha256FileIfExists(quotesPath)
	if err != nil {
		return err
	}
	stateAfter, err := sha256FileIfExists(statePath)
	if err != nil {
		return err
	}

	// Verify 0 false positives on standard synthetic benign canaries (32/40/64 hex, UUID, SHA, short base64).
	canaries := []string{
		"d41d8cd98f00b204e9800998ecf8427e",
		"75c6434ace31ba956b629d793ad978d4c1ee9301",
		"b82156855ff18cbe779e573493b11cf786b26e5b786d515179e669c5336a6735",
		"550e8400-e29b-41d4-a716-446655440000",
		"6BA7B810-9DAD-11D1-80B4-00C04FD430C8",
		"aGVsbG8gd29ybGQ=",
		"dGVzdC1wYXlsb2FkLTEyMzQ=",
		"VGhpcyBpcyBhIHBsYWluIHNlbnRlbmNlIGluIGJhc2U2NA==",
		"persona-extensions-185a109103a444399d6471c7369300bbe942864d-20261203T014728Z-dnbu3uga",
	}
	fp := 0
	for _, c := range canaries {
		if verify.Secret(c) {
			fp++
		}
	}

	// Verify every tombstoned QuoteRef returns empty string through State.QuoteOf.
	leaks := 0
	if *apply {
		st2, err := store.Open(*stateDir)
		if err != nil {
			return err
		}
		if _, err := holdColdCorpus(st2); err != nil {
			return err
		}
		for _, e := range st2.S.Entries {
			if e == nil {
				continue
			}
			for _, ev := range st2.S.EntryEvidence(e) {
				ref := ev.QuoteRef
				if ref == "" && ev.Quote != "" {
					ref = entry.QuoteRefFor(ev.Quote)
				}
				if ref != "" && st2.S.IsQuoteRedacted(ref) {
					if st2.S.QuoteOf(ev) != "" {
						leaks++
					}
				}
			}
		}
	}

	out := auditSecretsOutput{
		Scan:                     scanRep,
		NegativeCanariesTested:   len(canaries),
		NegativeCanariesFalsePos: fp,
		QuotesFileSHA256Before:   quotesBefore,
		QuotesFileSHA256After:    quotesAfter,
		QuotesFileUnchanged:      quotesBefore == quotesAfter,
		StateFileSHA256Before:    stateBefore,
		StateFileSHA256After:     stateAfter,
		StateFileUnchanged:       stateBefore == stateAfter,
		TombstonedQuoteLeakCount: leaks,
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	if *outPath != "" {
		if err := os.WriteFile(*outPath, append(b, '\n'), 0o600); err != nil {
			return err
		}
	}
	fmt.Println(string(b))
	return nil
}
