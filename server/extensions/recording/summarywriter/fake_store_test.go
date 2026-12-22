package summarywriter_test

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
)

// fakeDomain is one in-memory record.
type fakeDomain struct {
	rev   int64
	parts map[kbdoc.DocKind][]byte
	books map[kbdoc.BookName][]byte
}

// fakeStore is a deterministic, race-safe kbport.Store covering the subset the
// summarywriter exercises. It reproduces BaseRevision CAS and DeleteDocs.
type fakeStore struct {
	mu        sync.Mutex
	domains   map[kbdoc.DomainID]*fakeDomain
	listOrder []kbdoc.DomainID
	// commitCount counts Commit calls.
	commitCount int
}

func newFakeStore() *fakeStore {
	return &fakeStore{domains: map[kbdoc.DomainID]*fakeDomain{}}
}

var _ kbport.Store = (*fakeStore)(nil)

func (s *fakeStore) Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	if err := kbdoc.ValidateCommit(c); err != nil {
		return kbdoc.CommitReceipt{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commitCount++
	d, exists := s.domains[c.DomainID]
	if !exists {
		if c.BaseRevision != 0 {
			return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "base_revision", Message: "missing"}
		}
		d = &fakeDomain{parts: map[kbdoc.DocKind][]byte{}, books: map[kbdoc.BookName][]byte{}}
		s.domains[c.DomainID] = d
		s.listOrder = append(s.listOrder, c.DomainID)
	} else if c.BaseRevision > 0 && d.rev != c.BaseRevision {
		return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "base_revision", Message: "stale"}
	}
	coreChanged := false
	for _, p := range c.Docs {
		if p.Kind == kbdoc.DocMeta || p.Kind == kbdoc.DocSegments {
			coreChanged = true
		}
		d.parts[p.Kind] = append([]byte(nil), p.Content...)
	}
	for _, k := range c.DeleteDocs {
		delete(d.parts, k)
	}
	for _, b := range c.ReplaceBooks {
		if d.books == nil {
			d.books = map[kbdoc.BookName][]byte{}
		}
		d.books[b.Book] = append([]byte(nil), b.Data...)
	}
	if coreChanged || !exists {
		d.rev++
	}
	return kbdoc.CommitReceipt{DomainID: c.DomainID, Revision: d.rev, Created: !exists}, nil
}

func (s *fakeStore) UpdateBook(ctx context.Context, id kbdoc.DomainID, p kbdoc.BookPatch) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.domains[id]
	if !ok {
		return 0, &kbdoc.Error{Code: kbdoc.CodeNotFound}
	}
	d.books[p.Book] = append([]byte(nil), p.Data...)
	return 1, nil
}

func (s *fakeStore) PutAsset(ctx context.Context, id kbdoc.DomainID, a kbdoc.AssetPut) (kbdoc.AssetRef, error) {
	return kbdoc.AssetRef{ID: a.ID}, nil
}

func (s *fakeStore) GetAsset(ctx context.Context, id kbdoc.DomainID, assetID kbdoc.AssetID, offset, max int64) (kbdoc.AssetChunk, error) {
	return kbdoc.AssetChunk{}, &kbdoc.Error{Code: kbdoc.CodeNotFound}
}

func (s *fakeStore) ReadSnapshot(ctx context.Context, id kbdoc.DomainID, parts ...kbdoc.DocKind) (kbdoc.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.domains[id]
	if !ok {
		return kbdoc.Snapshot{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "domain_id"}
	}
	snap := kbdoc.Snapshot{DomainID: id, Revision: d.rev}
	want := map[kbdoc.DocKind]bool{}
	for _, k := range parts {
		want[k] = true
	}
	for k, v := range d.parts {
		if len(want) > 0 && !want[k] {
			continue
		}
		snap.Parts = append(snap.Parts, kbdoc.DocPart{Kind: k, Content: append([]byte(nil), v...)})
	}
	return snap, nil
}

func (s *fakeStore) ReadPart(ctx context.Context, id kbdoc.DomainID, kind kbdoc.DocKind) (kbdoc.DocPart, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.domains[id]
	if !ok {
		return kbdoc.DocPart{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "domain_id"}
	}
	v, ok := d.parts[kind]
	if !ok {
		return kbdoc.DocPart{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "kind"}
	}
	return kbdoc.DocPart{Kind: kind, Content: append([]byte(nil), v...)}, nil
}

func (s *fakeStore) ReadBook(ctx context.Context, id kbdoc.DomainID, book kbdoc.BookName) (kbdoc.BookPatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.domains[id]
	if !ok {
		return kbdoc.BookPatch{}, &kbdoc.Error{Code: kbdoc.CodeNotFound}
	}
	v, ok := d.books[book]
	if !ok {
		return kbdoc.BookPatch{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "book"}
	}
	return kbdoc.BookPatch{Book: book, Revision: 1, Data: append([]byte(nil), v...)}, nil
}

func (s *fakeStore) List(ctx context.Context, q kbdoc.ListQuery) (kbdoc.ListPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := append([]kbdoc.DomainID(nil), s.listOrder...)
	// Deterministic newest-first by record revision desc.
	for i := 0; i < len(ids); i++ {
		for j := i + 1; j < len(ids); j++ {
			if s.domains[ids[j]].rev > s.domains[ids[i]].rev {
				ids[i], ids[j] = ids[j], ids[i]
			}
		}
	}
	limit := q.Limit
	if limit <= 0 {
		limit = kbdoc.DefaultListLimit
	}
	page := kbdoc.ListPage{}
	for _, id := range ids {
		page.Items = append(page.Items, kbdoc.Snapshot{DomainID: id, Revision: s.domains[id].rev})
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		page.More = true
	}
	return page, nil
}

// --- inspection helpers ---

func (s *fakeStore) partBytes(id kbdoc.DomainID, kind kbdoc.DocKind) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.domains[id]
	if d == nil {
		return nil
	}
	return append([]byte(nil), d.parts[kind]...)
}

func (s *fakeStore) meta(id kbdoc.DomainID) map[string]any {
	raw := s.partBytes(id, kbdoc.DocMeta)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}

func (s *fakeStore) revision(id kbdoc.DomainID) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.domains[id]; ok {
		return d.rev
	}
	return 0
}
