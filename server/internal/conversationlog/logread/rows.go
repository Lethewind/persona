package logread

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// StoredItems owns its payloads so callers can release a database snapshot before decoding.
type StoredItems []storedItem

type storedItem struct {
	Payload     []byte
	Complete    bool
	SourceBytes int
}

func Collect(rows pgx.Rows) (StoredItems, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedItem, error) { return scanStored(row) })
}

func scanStored(row pgx.Row) (storedItem, error) {
	var item storedItem
	err := row.Scan(&item.Payload, &item.Complete, &item.SourceBytes)
	return item, err
}

func (s storedItem) decode() (logwire.Item, error) {
	row := logwire.Item{Complete: s.Complete, SourceBytes: s.SourceBytes}
	err := json.Unmarshal(s.Payload, &row.Item)
	return row, err
}

// ScanItem decodes the stored payload alongside its original size and completeness.
func ScanItem(rows pgx.Row) (logwire.Item, error) {
	item, err := scanStored(rows)
	if err != nil {
		return logwire.Item{}, err
	}
	return item.decode()
}

func (items StoredItems) Decode(ctx context.Context) ([]logwire.Item, error) {
	var out []logwire.Item
	for i, s := range items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row, err := s.decode()
		if err != nil {
			return nil, err
		}
		items[i].Payload = nil
		out = append(out, row)
	}
	return out, ctx.Err()
}

// UserInputRowSafe reports whether a stored row retains the fields needed for input positions. Plain
// metadata can omit answer text, while highlights also inspect legacy supervision.
func UserInputRowSafe(row logwire.Item, plainMetadata bool) bool {
	return transcript.NavigationRowSafe(row, plainMetadata)
}

// AddHighlights consumes one page in source order after releasing the read snapshot.
func (items StoredItems) AddHighlights(ctx context.Context, index *transcript.CompactHighlightIndex, tools []string, relevant map[string]struct{}) error {
	for _, s := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		row, err := s.decode()
		if err != nil {
			return err
		}
		if !UserInputRowSafe(row, false) {
			return errors.New("incomplete highlight data")
		}
		// Match the same namespaced tool suffixes as the database prefilter.
		// Starred or pending calls alone must not pull in unrelated results.
		if it := row.Item; it.Kind == proto.KindToolUse && it.ToolUseID != "" {
			for _, tool := range tools {
				if strings.HasSuffix(it.ToolName, tool) {
					relevant[it.ToolUseID] = struct{}{}
					break
				}
			}
		}
		index.Add([]proto.Item{row.Item})
	}
	return ctx.Err()
}
