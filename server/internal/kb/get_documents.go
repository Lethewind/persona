package kb

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	documentBatchBytes = 1 << 20
	documentFileBytes  = 4 << 20
)

// GetDocuments reads only the requested files. Reserve space for every status
// before filling rows so even an oversized first document cannot hide later IDs.
func (s *Store) GetDocuments(ctx context.Context, p assistantwire.KBGetParams, hidden func(bool, string) bool) (*assistantwire.KBGetResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.IDs == nil || p.Validate() != "" || hidden == nil {
		return nil, errors.New("invalid document batch")
	}
	out := &assistantwire.KBGetResult{Detail: &Detail{Kind: KindDoc, Meta: json.RawMessage("{}")}}
	for _, id := range p.IDs {
		out.Documents = append(out.Documents, assistantwire.KBGetDocument{ID: id, Status: "not_found"})
	}
	base, _ := json.Marshal(out)
	remaining := documentBatchBytes - len(base)
	for i, row := range out.Documents {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		it := s.batchDocument(ctx, string(row.ID), p.IncludeBody, hidden)
		if it == nil {
			continue
		}
		prior, _ := json.Marshal(row)
		row.Status, row.Title, row.Revision, row.Body = "ok", it.Title, it.Revision, it.Content
		if len(row.Body)+len(row.Title) <= remaining {
			raw, _ := json.Marshal(row)
			if delta := len(raw) - len(prior); delta <= remaining {
				out.Documents[i] = row
				remaining -= delta
				continue
			}
		}
		out.Documents[i].Status = "too_large"
	}
	return out, ctx.Err()
}

func (s *Store) batchDocument(ctx context.Context, id string, body bool, hidden func(bool, string) bool) *Item {
	path := filepath.Join(s.Dir, KindDoc, SafeID(id)+".json")
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil || !dir.IsDir() {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > documentFileBytes {
		return nil
	}
	visible := func(it *Item) bool {
		return it.Kind == KindDoc && it.ID == id && !hidden(SensitivityOfItem(it))
	}
	it, ok, err := s.itemMetadataAt(ctx, path, info)
	if err != nil || !ok || !visible(it) || ctx.Err() != nil {
		return nil
	}
	if !body {
		return it
	}
	// Check the exact snapshot being returned, even if the file changed after the cache lookup.
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	snapshot, err := f.Stat()
	if err != nil || !os.SameFile(info, snapshot) {
		return nil
	}
	s.itemFullReads.Add(1)
	raw, err := io.ReadAll(io.LimitReader(ctxReader{ctx: ctx, r: f}, documentFileBytes+1))
	var full Item
	if err != nil || len(raw) > documentFileBytes || ctx.Err() != nil || json.Unmarshal(raw, &full) != nil || !visible(&full) {
		return nil
	}
	return &full
}
