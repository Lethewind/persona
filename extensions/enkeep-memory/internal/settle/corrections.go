package settle

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// CorrectionType is the correction-log event type.
type CorrectionType string

const (
	// CorrectionCorrect is a direct user correction: it implies a tombstone
	// for ValueFP (the old value) and carries NewValue as a C1-grade claim.
	CorrectionCorrect CorrectionType = "correct"
	// CorrectionTombstone is an explicit tombstone for one slot value.
	CorrectionTombstone CorrectionType = "tombstone"
	// CorrectionUntombstone revokes an earlier tombstone/correct tombstone.
	CorrectionUntombstone CorrectionType = "untombstone"
)

// CorrectionBy records who produced the event.
type CorrectionBy string

const (
	CorrectionByUser CorrectionBy = "user"
	CorrectionByTool CorrectionBy = "tool"
)

// CorrectionRef is the evidence coordinate carried by a correction event
// (the corrected line or the correction line's unit pointer).
type CorrectionRef struct {
	Source string `json:"source,omitempty"`
	Ref    string `json:"ref"`
	Day    string `json:"day"`
	N      int    `json:"n,omitempty"`
}

// CorrectionEvent is one append-only line of corrections.jsonl. It is
// the authoritative event log, not a projection: rebuilding state replays it.
type CorrectionEvent struct {
	ID       string         `json:"id"`
	At       string         `json:"at"` // RFC3339 or YYYY-MM-DD; ordering is append order in the file
	Type     CorrectionType `json:"type"`
	Slot     string         `json:"slot"`
	ValueFP  string         `json:"value_fp,omitempty"`  // Fingerprint(Slot, oldValue)
	NewValue string         `json:"new_value,omitempty"` // for correct
	Quote    string         `json:"quote,omitempty"`     // ≤120 runes short quote
	Ref      CorrectionRef  `json:"ref"`
	By       CorrectionBy   `json:"by"`
}

// MaxCorrectionQuoteRunes is the locked short-quote limit.
const MaxCorrectionQuoteRunes = 120

// DecodeIssue reports one unreadable or invalid JSONL line. The decoder is
// tolerant: blank lines are skipped, a bad line is reported with its 1-based
// line number and skipped, and decoding never panics.
type DecodeIssue struct {
	Line   int    `json:"line"`
	Reason string `json:"reason"`
}

// Error implements error.
func (e DecodeIssue) Error() string {
	return fmt.Sprintf("corrections.jsonl line %d: %s", e.Line, e.Reason)
}

// EncodeCorrection writes one event as a single compact JSON line followed by
// '\n'. Struct field order is fixed by declaration, so encoding the same event
// twice yields identical bytes.
func EncodeCorrection(w io.Writer, ev CorrectionEvent) error {
	b, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("encode correction %q: %w", ev.ID, err)
	}
	b = append(b, '\n')
	if _, err := w.Write(b); err != nil {
		return fmt.Errorf("write correction %q: %w", ev.ID, err)
	}
	return nil
}

// EncodeCorrections appends all events in order.
func EncodeCorrections(w io.Writer, events []CorrectionEvent) error {
	for _, ev := range events {
		if err := EncodeCorrection(w, ev); err != nil {
			return err
		}
	}
	return nil
}

// ValidateCorrection checks the locked required fields and the quote length
// limit. It returns a human-readable reason (empty string when valid).
func ValidateCorrection(ev CorrectionEvent) string {
	if strings.TrimSpace(ev.ID) == "" {
		return "missing required field: id"
	}
	if strings.TrimSpace(ev.At) == "" {
		return "missing required field: at"
	}
	if strings.TrimSpace(ev.Slot) == "" {
		return "missing required field: slot"
	}
	switch ev.Type {
	case CorrectionCorrect, CorrectionTombstone, CorrectionUntombstone:
	default:
		return fmt.Sprintf("invalid type %q", ev.Type)
	}
	switch ev.By {
	case CorrectionByUser, CorrectionByTool:
	default:
		return fmt.Sprintf("invalid by %q", ev.By)
	}
	if n := utf8.RuneCountInString(ev.Quote); n > MaxCorrectionQuoteRunes {
		return fmt.Sprintf("quote exceeds %d runes (got %d)", MaxCorrectionQuoteRunes, n)
	}
	if strings.TrimSpace(ev.Ref.Ref) == "" || strings.TrimSpace(ev.Ref.Day) == "" {
		return "missing required ref.ref or ref.day"
	}
	if ev.Type == CorrectionCorrect && strings.TrimSpace(ev.NewValue) == "" {
		return "correct event requires new_value"
	}
	return ""
}

// DecodeCorrections parses a corrections.jsonl stream. It returns the valid
// events in file order and one DecodeIssue per blank-adjacent malformed or
// invalid line. Blank lines are silently skipped. The scanner buffer is sized
// for the 1 MiB safety ceiling; lines longer than that are reported rather
// than panicking.
func DecodeCorrections(r io.Reader) ([]CorrectionEvent, []DecodeIssue) {
	events := make([]CorrectionEvent, 0)
	issues := make([]DecodeIssue, 0)
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		var ev CorrectionEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			issues = append(issues, DecodeIssue{Line: lineNo, Reason: "invalid JSON: " + err.Error()})
			continue
		}
		if reason := ValidateCorrection(ev); reason != "" {
			issues = append(issues, DecodeIssue{Line: lineNo, Reason: reason})
			continue
		}
		events = append(events, ev)
	}
	if err := scanner.Err(); err != nil {
		issues = append(issues, DecodeIssue{Line: lineNo + 1, Reason: "scanner error: " + err.Error()})
	}
	return events, issues
}
