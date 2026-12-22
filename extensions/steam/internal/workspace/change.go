package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"
	"unicode/utf8"
)

const (
	maxReceipts   = 32
	receiptWindow = 24 * time.Hour
)

var ErrIdempotencyConflict = errors.New("workspace request ID reused with different content")

type Edit[Op any] struct {
	ExpectedRevision Revision `json:"expected_revision"`
	RequestID        string   `json:"request_id"`
	Operation        Op       `json:"operation"`
}

func (edit Edit[Op]) hash() (string, error) {
	if !idPattern.MatchString(edit.RequestID) {
		return "", errors.New("invalid workspace request ID")
	}
	raw, err := json.Marshal(edit)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

type ChangeSummary struct {
	Revision   Revision   `json:"revision"`
	ChangedIDs []ObjectID `json:"changed_ids"`
	Summary    string     `json:"summary,omitempty"`
}

type RecordEnvelope[T any] struct {
	Revision Revision   `json:"revision"`
	Receipts ReceiptLog `json:"receipts"`
	Value    T          `json:"value"`
}

type ReceiptLog []receipt

type receipt struct {
	RequestID string        `json:"request_id"`
	Hash      string        `json:"hash"`
	At        time.Time     `json:"at"`
	Result    ChangeSummary `json:"result"`
}

func (log ReceiptLog) lookup(id, hash string, now time.Time) (ChangeSummary, bool, error) {
	for _, entry := range log {
		if entry.RequestID != id || now.Sub(entry.At) >= receiptWindow {
			continue
		}
		if entry.Hash != hash {
			return ChangeSummary{}, false, ErrIdempotencyConflict
		}
		result := entry.Result
		result.ChangedIDs = slices.Clone(result.ChangedIDs)
		return result, true, nil
	}
	return ChangeSummary{}, false, nil
}

func (log *ReceiptLog) record(id, hash string, result ChangeSummary, now time.Time) error {
	if len(result.ChangedIDs) > 128 || len(result.Summary) > 1024 || !utf8.ValidString(result.Summary) {
		return errors.New("invalid workspace change summary")
	}
	for _, changed := range result.ChangedIDs {
		if !changed.Valid() {
			return errors.New("invalid workspace changed ID")
		}
	}
	kept := slices.DeleteFunc(*log, func(entry receipt) bool { return now.Sub(entry.At) >= receiptWindow })
	if len(kept) >= maxReceipts {
		kept = kept[len(kept)-maxReceipts+1:]
	}
	result.ChangedIDs = slices.Clone(result.ChangedIDs)
	*log = append(kept, receipt{RequestID: id, Hash: hash, At: now, Result: result})
	return nil
}
