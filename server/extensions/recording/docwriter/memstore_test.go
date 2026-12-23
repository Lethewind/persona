package docwriter_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
)

// memDomainMissingError mirrors the real Core adapter: a tombstone keeps the
// kbdoc CodeNotFound compatibility classification and also unwraps to the
// typed deletion sentinel, while a domain that never existed is only missing.
func memDomainMissingError(d *memDomain, ok bool) error {
	ke := &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "domain_id", Message: "domain does not exist"}
	if ok && d.tombstone {
		return errors.Join(ke, docwriter.ErrRecordingDeleted)
	}
	return ke
}

// memBook is one CAS whole-book state.
type memBook struct {
	rev  int64
	data []byte
}

// memAsset is one stored bounded asset.
type memAsset struct {
	ref  kbdoc.AssetRef
	data []byte
}

// memIdem is one persisted idempotency record.
type memIdem struct {
	digest  string
	receipt kbdoc.CommitReceipt
}

// memDomain is one logical record.
type memDomain struct {
	rev       int64
	parts     map[kbdoc.DocKind][]byte
	books     map[kbdoc.BookName]*memBook
	assets    map[kbdoc.AssetID]*memAsset
	aux       map[string][]byte
	idem      map[string]memIdem
	tombstone bool
}

// memKBStore is a strict, race-safe in-memory kbport.Store that reproduces the
// kb.KBDoc core contract the docwriter relies on:
//
//   - BaseRevision CAS (0 create-only), with a monotonic record revision;
//   - IdempotencyKey replay of the identical Commit and CodeConflict for the
//     same key with a different request;
//   - the whole Commit group applies atomically (a pre-apply fault leaves zero
//     state);
//   - DeleteDocs removal;
//   - UpdateBook book CAS with monotonic book revisions;
//   - PutAsset/GetAsset with SHA-256 and paged reads;
//   - ReadSnapshot/ReadPart/ReadBook/List semantics and kbdoc error codes.
//
// Fault hooks let the equivalence suite inject transient failures and lost
// responses without real waiting.
type memKBStore struct {
	mu      sync.Mutex
	domains map[kbdoc.DomainID]*memDomain
	now     func() time.Time

	// Fault injection (all consumed at most once).
	commitFailBeforeApply error
	commitLoseResponse    bool
	putAssetFail          error
	updateBookFail        error
	// commitCalls counts Commit invocations.
	commitCalls int
}

// NewMemStore builds an empty semantic store.
func NewMemStore() *memKBStore {
	return &memKBStore{domains: map[kbdoc.DomainID]*memDomain{}, now: time.Now}
}

var _ kbport.Store = (*memKBStore)(nil)

func memKeyHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func memDigest(c kbdoc.Commit) string {
	raw, _ := json.Marshal(c)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (s *memKBStore) domainLocked(id kbdoc.DomainID) (*memDomain, bool) {
	d, ok := s.domains[id]
	return d, ok
}

func (s *memKBStore) Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	return s.commitWithAuxInternal(ctx, c, nil)
}

func (s *memKBStore) CommitWithAux(ctx context.Context, c kbdoc.Commit, aux []kbport.AuxChange) (kbdoc.CommitReceipt, error) {
	return s.commitWithAuxInternal(ctx, c, aux)
}

func (s *memKBStore) commitWithAuxInternal(ctx context.Context, c kbdoc.Commit, aux []kbport.AuxChange) (kbdoc.CommitReceipt, error) {
	if err := ctx.Err(); err != nil {
		return kbdoc.CommitReceipt{}, err
	}
	if err := kbdoc.ValidateCommit(c); err != nil {
		return kbdoc.CommitReceipt{}, err
	}
	if err := kbdoc.ValidateDomainID(c.DomainID); err != nil {
		return kbdoc.CommitReceipt{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.commitCalls++

	d, exists := s.domains[c.DomainID]
	if exists && d.tombstone {
		return kbdoc.CommitReceipt{}, memDomainMissingError(d, exists)
	}

	keyHash := ""
	digest := ""
	if c.IdempotencyKey != "" {
		keyHash = memKeyHash(c.IdempotencyKey)
		digest = memDigest(c)
		if exists {
			if rec, ok := d.idem[keyHash]; ok {
				if rec.digest != digest {
					return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "idempotency_key", Message: "idempotency key was already used with a different commit"}
				}
				return rec.receipt, nil
			}
		}
	}

	// BaseRevision CAS. Matches the Core: 0 is create-only; >0 must equal the
	// stored record revision (a missing domain is a conflict).
	switch {
	case c.BaseRevision == 0 && exists && d.rev > 0:
		return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "base_revision", Message: "base revision 0 requires a new domain"}
	case c.BaseRevision > 0 && (!exists || d.rev != c.BaseRevision):
		return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "base_revision", Message: "domain revision does not match the base"}
	}

	// Preflight every book CAS and asset before mutating, so a failure leaves
	// the group untouched.
	for _, b := range c.ReplaceBooks {
		curRev := int64(0)
		if exists {
			if cur, ok := d.books[b.Book]; ok {
				curRev = cur.rev
			}
		}
		if b.Revision != curRev {
			return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "revision", Message: fmt.Sprintf("%s book is at revision %d", b.Book, curRev)}
		}
	}
	for _, a := range c.Assets {
		if err := kbdoc.ValidateAssetPut(a); err != nil {
			return kbdoc.CommitReceipt{}, err
		}
	}
	// DocMeeting carries the meeting scalar CAS token: the sum of meeting
	// revs (matching Core's meetingBookRevision). A missing meeting is token 0.
	for _, p := range c.Docs {
		if p.Kind != kbdoc.DocMeeting {
			continue
		}
		curTok := int64(0)
		if exists {
			if raw, ok := d.parts[kbdoc.DocMeeting]; ok {
				curTok = meetingTokenLocked(raw)
			}
		}
		if p.Revision != curTok {
			return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "revision", Message: fmt.Sprintf("meeting book is at revision %d", curTok)}
		}
	}

	// Auxiliary document CAS checks happen before any mutation.
	for i, ch := range aux {
		if ch.Kind != kbport.AuxKindSpeakerTurns {
			return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: fmt.Sprintf("aux[%d].kind", i), Message: "unsupported aux kind"}
		}
		switch ch.Mode {
		case kbport.AuxModeReplace:
			if len(ch.Bytes) > 2<<20 {
				return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: fmt.Sprintf("aux[%d].bytes", i), Message: "exceeds 2 MiB"}
			}
		case kbport.AuxModeRemove:
			if len(ch.Bytes) != 0 {
				return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: fmt.Sprintf("aux[%d].bytes", i), Message: "must be empty for remove"}
			}
		default:
			return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: fmt.Sprintf("aux[%d].mode", i), Message: "must be replace or remove"}
		}
		var cur []byte
		if exists {
			cur = d.aux[ch.Kind]
		}
		actual := ""
		if cur != nil {
			actual = sha256Hex(cur)
		}
		if actual != ch.ExpectedDigest {
			return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: fmt.Sprintf("aux[%d].expected_digest", i), Message: "auxiliary document changed since its expected digest"}
		}
	}

	if s.commitFailBeforeApply != nil {
		err := s.commitFailBeforeApply
		s.commitFailBeforeApply = nil
		return kbdoc.CommitReceipt{}, err
	}

	create := !exists
	if create {
		d = &memDomain{
			parts:  map[kbdoc.DocKind][]byte{},
			books:  map[kbdoc.BookName]*memBook{},
			assets: map[kbdoc.AssetID]*memAsset{},
			aux:    map[string][]byte{},
			idem:   map[string]memIdem{},
		}
		s.domains[c.DomainID] = d
	}
	for _, ch := range aux {
		switch ch.Mode {
		case kbport.AuxModeReplace:
			d.aux[ch.Kind] = append([]byte(nil), ch.Bytes...)
		case kbport.AuxModeRemove:
			delete(d.aux, ch.Kind)
		}
	}

	coreChanged := false
	for _, p := range c.Docs {
		if p.Kind == kbdoc.DocMeta || p.Kind == kbdoc.DocSegments {
			coreChanged = true
		}
	}
	if create {
		coreChanged = true
	}

	// Apply parts. DocMeeting is normalized like Core's planMeetingReplacement:
	// the stored revs vector is carried forward and the touched part is bumped.
	for _, p := range c.Docs {
		content := append([]byte(nil), p.Content...)
		if p.Kind == kbdoc.DocMeeting {
			var before []byte
			if d.parts[kbdoc.DocMeeting] != nil {
				before = d.parts[kbdoc.DocMeeting]
			}
			content = normalizeMeetingForTest(before, content)
		}
		d.parts[p.Kind] = content
	}
	for _, kind := range c.DeleteDocs {
		delete(d.parts, kind)
	}
	for _, b := range c.ReplaceBooks {
		cur := d.books[b.Book]
		if cur == nil {
			cur = &memBook{}
			d.books[b.Book] = cur
		}
		cur.rev = b.Revision + 1
		cur.data = append([]byte(nil), b.Data...)
	}
	assetRefs := []kbdoc.AssetRef{}
	for _, a := range c.Assets {
		ref := s.storeAssetLocked(c.DomainID, a)
		assetRefs = append(assetRefs, ref)
	}

	changed := coreChanged || len(c.Docs) > 0 || len(c.DeleteDocs) > 0 || len(c.ReplaceBooks) > 0 || len(c.Assets) > 0 || len(aux) > 0
	newRev := d.rev
	if coreChanged {
		if d.rev == 0 {
			newRev = 1
		} else {
			newRev = d.rev + 1
		}
		d.rev = newRev
	}

	receipt := kbdoc.CommitReceipt{
		DomainID:    c.DomainID,
		Revision:    d.rev,
		Created:     create,
		Unchanged:   !changed,
		Assets:      assetRefs,
		CommittedAt: s.now().UTC(),
	}
	if keyHash != "" {
		d.idem[keyHash] = memIdem{digest: digest, receipt: receipt}
	}

	if s.commitLoseResponse {
		s.commitLoseResponse = false
		// The commit is durable and the idempotency record kept; report a
		// transport-level unavailable so the caller resends the same commit and
		// receives the replay receipt.
		return receipt, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Field: "", Message: "response lost after commit"}
	}
	return receipt, nil
}

// storeAssetLocked validates and stores one asset, computing SHA-256 when not
// supplied. Caller holds s.mu.
func (s *memKBStore) storeAssetLocked(id kbdoc.DomainID, a kbdoc.AssetPut) kbdoc.AssetRef {
	d := s.domains[id]
	sum := a.SHA256
	if sum == "" {
		sum = sha256Hex(a.Data)
	}
	ref := kbdoc.AssetRef{ID: a.ID, Kind: a.Kind, MIME: a.MIME, Bytes: int64(len(a.Data)), SHA256: sum, Revision: 1}
	d.assets[a.ID] = &memAsset{ref: ref, data: append([]byte(nil), a.Data...)}
	return ref
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// meetingTokenLocked reproduces Core's meetingBookRevision: the scalar CAS
// token is the sum of the meeting revs vector.
func meetingTokenLocked(raw []byte) int64 {
	var m struct {
		Revs map[string]int64 `json:"revs"`
	}
	_ = json.Unmarshal(raw, &m)
	var total int64
	for _, v := range m.Revs {
		total += v
	}
	return total
}

// normalizeMeetingForTest emulates Core planMeetingReplacement's durable
// effect for the cases the docwriter produces: the stored revs vector is
// carried forward from before and the part that changed is bumped by one.
// Unknown top-level fields survive because the edit is map-based.
func normalizeMeetingForTest(beforeRaw, incomingRaw []byte) []byte {
	var in map[string]json.RawMessage
	if err := json.Unmarshal(incomingRaw, &in); err != nil {
		return append([]byte(nil), incomingRaw...)
	}
	var before map[string]json.RawMessage
	_ = json.Unmarshal(beforeRaw, &before)

	revs := map[string]int64{}
	if br, ok := before["revs"]; ok {
		_ = json.Unmarshal(br, &revs)
	}
	var parts []string
	if !jsonSemanticEqual(before["room"], in["room"]) {
		parts = append(parts, "room")
	}
	if !jsonSemanticEqual(before["private"], in["private"]) {
		parts = append(parts, "private")
	}
	if !jsonSemanticEqual(before["followup"], in["followup"]) {
		parts = append(parts, "followup")
	}
	if transcriptionShownForTest(before["transcription"]) != transcriptionShownForTest(in["transcription"]) {
		parts = append(parts, "transcription")
	}
	if !jsonSemanticEqual(before["speakers"], in["speakers"]) {
		parts = append(parts, "speakers")
	}
	if len(parts) == 0 {
		parts = []string{"other"}
	}
	for _, part := range parts {
		revs[part]++
	}
	rv, err := json.Marshal(revs)
	if err != nil {
		return append([]byte(nil), incomingRaw...)
	}
	in["revs"] = rv
	out, err := json.MarshalIndent(in, "", "  ")
	if err != nil {
		return append([]byte(nil), incomingRaw...)
	}
	return append(out, '\n')
}

// jsonSemanticEqual compares two JSON values independent of key order and
// whitespace. Empty/nil raw messages are equal.
func jsonSemanticEqual(a, b json.RawMessage) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		return false
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}

func (s *memKBStore) AuxRead(ctx context.Context, id, file string) (bool, []byte, string, error) {
	if err := ctx.Err(); err != nil {
		return false, nil, "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.domainLocked(kbdoc.DomainID(id))
	if !ok || d.tombstone {
		return false, nil, "", memDomainMissingError(d, ok)
	}
	raw := d.aux[strings.TrimSuffix(file, ".json")]
	if raw == nil {
		return false, nil, "", nil
	}
	cp := append([]byte(nil), raw...)
	return true, cp, sha256Hex(cp), nil
}

func (s *memKBStore) AuxWrite(ctx context.Context, id, file string, data []byte, expectedSHA string, createOnly bool) (string, int, error) {
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.domainLocked(kbdoc.DomainID(id))
	if !ok || d.tombstone {
		return "", 0, memDomainMissingError(d, ok)
	}
	key := strings.TrimSuffix(file, ".json")
	cur := d.aux[key]
	if createOnly && cur != nil {
		return "", 0, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "create_only", Message: "recording file already exists"}
	}
	if expectedSHA != "" {
		if cur == nil || strings.ToLower(expectedSHA) != sha256Hex(cur) {
			return "", 0, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "expected_sha256", Message: "recording file changed since the caller read it"}
		}
	}
	cp := append([]byte(nil), data...)
	d.aux[key] = cp
	return sha256Hex(cp), len(cp), nil
}

func (s *memKBStore) UpdateBook(ctx context.Context, id kbdoc.DomainID, p kbdoc.BookPatch) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := kbdoc.ValidateBookPatch(p); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.updateBookFail != nil {
		err := s.updateBookFail
		s.updateBookFail = nil
		return 0, err
	}
	d, ok := s.domainLocked(id)
	if !ok || d.tombstone {
		return 0, memDomainMissingError(d, ok)
	}
	cur := d.books[p.Book]
	curRev := int64(0)
	if cur != nil {
		curRev = cur.rev
	}
	if p.Revision != curRev {
		return 0, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "revision", Message: fmt.Sprintf("%s book is at revision %d", p.Book, curRev)}
	}
	if cur == nil {
		cur = &memBook{}
		d.books[p.Book] = cur
	}
	cur.rev = p.Revision + 1
	cur.data = append([]byte(nil), p.Data...)
	return cur.rev, nil
}

func (s *memKBStore) PutAsset(ctx context.Context, id kbdoc.DomainID, a kbdoc.AssetPut) (kbdoc.AssetRef, error) {
	if err := ctx.Err(); err != nil {
		return kbdoc.AssetRef{}, err
	}
	if err := kbdoc.ValidateAssetPut(a); err != nil {
		return kbdoc.AssetRef{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.putAssetFail != nil {
		err := s.putAssetFail
		s.putAssetFail = nil
		return kbdoc.AssetRef{}, err
	}
	d, ok := s.domainLocked(id)
	if !ok || d.tombstone {
		return kbdoc.AssetRef{}, memDomainMissingError(d, ok)
	}
	// Mirror Core putAsset: a logical asset id already holding different
	// content is a conflict and the stored bytes are never overwritten.
	sum := a.SHA256
	if sum == "" {
		sum = sha256Hex(a.Data)
	}
	if existing, ok := d.assets[a.ID]; ok && existing.ref.SHA256 != sum {
		return kbdoc.AssetRef{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "id", Message: "asset id already holds different content"}
	}
	return s.storeAssetLocked(id, a), nil
}

func (s *memKBStore) GetAsset(ctx context.Context, id kbdoc.DomainID, assetID kbdoc.AssetID, offset, max int64) (kbdoc.AssetChunk, error) {
	if err := ctx.Err(); err != nil {
		return kbdoc.AssetChunk{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.domainLocked(id)
	if !ok {
		return kbdoc.AssetChunk{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "domain_id", Message: "domain does not exist"}
	}
	a, ok := d.assets[assetID]
	if !ok {
		return kbdoc.AssetChunk{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "asset_id", Message: "asset not found"}
	}
	if offset < 0 || offset > int64(len(a.data)) {
		return kbdoc.AssetChunk{}, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "offset", Message: "out of range"}
	}
	end := int64(len(a.data))
	if max > 0 && offset+max < end {
		end = offset + max
	}
	chunk := kbdoc.AssetChunk{Ref: a.ref, Data: append([]byte(nil), a.data[offset:end]...)}
	if end < int64(len(a.data)) {
		chunk.Next = end
		chunk.HasMore = true
	}
	return chunk, nil
}

func (s *memKBStore) ReadSnapshot(ctx context.Context, id kbdoc.DomainID, parts ...kbdoc.DocKind) (kbdoc.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return kbdoc.Snapshot{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.domainLocked(id)
	if !ok || d.tombstone {
		return kbdoc.Snapshot{}, memDomainMissingError(d, ok)
	}
	snap := kbdoc.Snapshot{DomainID: id, Revision: d.rev}
	want := map[kbdoc.DocKind]bool{}
	for _, k := range parts {
		want[k] = true
	}
	for kind, data := range d.parts {
		if len(want) > 0 && !want[kind] {
			continue
		}
		part := kbdoc.DocPart{Kind: kind, Content: append([]byte(nil), data...)}
		if kind == kbdoc.DocMeeting {
			part.Revision = meetingTokenLocked(data)
		}
		snap.Parts = append(snap.Parts, part)
	}
	for name, b := range d.books {
		snap.Books = append(snap.Books, kbdoc.BookPatch{Book: name, Revision: b.rev, Data: append([]byte(nil), b.data...)})
	}
	for _, a := range d.assets {
		snap.Assets = append(snap.Assets, a.ref)
	}
	return snap, nil
}

func (s *memKBStore) ReadPart(ctx context.Context, id kbdoc.DomainID, kind kbdoc.DocKind) (kbdoc.DocPart, error) {
	if err := ctx.Err(); err != nil {
		return kbdoc.DocPart{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.domainLocked(id)
	if !ok || d.tombstone {
		return kbdoc.DocPart{}, memDomainMissingError(d, ok)
	}
	data, ok := d.parts[kind]
	if !ok {
		return kbdoc.DocPart{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "kind", Message: string(kind) + " part does not exist"}
	}
	part := kbdoc.DocPart{Kind: kind, Content: append([]byte(nil), data...)}
	if kind == kbdoc.DocMeeting {
		part.Revision = meetingTokenLocked(data)
	}
	return part, nil
}

func (s *memKBStore) ReadBook(ctx context.Context, id kbdoc.DomainID, book kbdoc.BookName) (kbdoc.BookPatch, error) {
	if err := ctx.Err(); err != nil {
		return kbdoc.BookPatch{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.domainLocked(id)
	if !ok || d.tombstone {
		return kbdoc.BookPatch{}, memDomainMissingError(d, ok)
	}
	b, ok := d.books[book]
	if !ok {
		return kbdoc.BookPatch{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "book", Message: string(book) + " book does not exist"}
	}
	return kbdoc.BookPatch{Book: book, Revision: b.rev, Data: append([]byte(nil), b.data...)}, nil
}

func (s *memKBStore) List(ctx context.Context, q kbdoc.ListQuery) (kbdoc.ListPage, error) {
	if err := ctx.Err(); err != nil {
		return kbdoc.ListPage{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]kbdoc.DomainID, 0, len(s.domains))
	for id, d := range s.domains {
		if !d.tombstone {
			ids = append(ids, id)
		}
	}
	// Newest-first by revision is not a real ordering key; tests only need a
	// stable page, so sort ids for determinism.
	for i := 0; i < len(ids); i++ {
		for j := i + 1; j < len(ids); j++ {
			if ids[j] > ids[i] {
				ids[i], ids[j] = ids[j], ids[i]
			}
		}
	}
	limit := q.Limit
	if limit <= 0 {
		limit = kbdoc.DefaultListLimit
	}
	if limit > kbdoc.MaxListLimit {
		limit = kbdoc.MaxListLimit
	}
	page := kbdoc.ListPage{}
	for _, id := range ids {
		d := s.domains[id]
		page.Items = append(page.Items, kbdoc.Snapshot{DomainID: id, Revision: d.rev})
	}
	if len(page.Items) > int(limit) {
		page.Items = page.Items[:limit]
		page.More = true
	}
	return page, nil
}

// --- test-only inspection helpers ---

// metaBytes returns the stored meta part raw bytes.
func (s *memKBStore) metaBytes(id kbdoc.DomainID) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.domains[id]; ok {
		return append([]byte(nil), d.parts[kbdoc.DocMeta]...)
	}
	return nil
}

// segmentsBytes returns the stored segments part raw bytes.
func (s *memKBStore) segmentsBytes(id kbdoc.DomainID) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.domains[id]; ok {
		return append([]byte(nil), d.parts[kbdoc.DocSegments]...)
	}
	return nil
}

// transcriptBytes returns the stored transcript part raw bytes.
func (s *memKBStore) transcriptBytes(id kbdoc.DomainID) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.domains[id]; ok {
		return append([]byte(nil), d.parts[kbdoc.DocTranscript]...)
	}
	return nil
}

// meetingBytes returns the stored meeting part raw bytes.
func (s *memKBStore) meetingBytes(id kbdoc.DomainID) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.domains[id]; ok {
		return append([]byte(nil), d.parts[kbdoc.DocMeeting]...)
	}
	return nil
}

// bookBytes returns the stored book raw bytes.
func (s *memKBStore) bookBytes(id kbdoc.DomainID, book kbdoc.BookName) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.domains[id]; ok {
		if b, ok := d.books[book]; ok {
			return append([]byte(nil), b.data...)
		}
	}
	return nil
}

// assetData returns the stored asset bytes for assertions.
func (s *memKBStore) assetData(id kbdoc.DomainID, assetID kbdoc.AssetID) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.domains[id]; ok {
		if a, ok := d.assets[assetID]; ok {
			return append([]byte(nil), a.data...)
		}
	}
	return nil
}

// revision returns the store CAS revision for a domain.
func (s *memKBStore) revision(id kbdoc.DomainID) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.domains[id]; ok {
		return d.rev
	}
	return 0
}

// transcriptionShownForTest projects only the transcription fields Core's
// meetingParts compares (timeline and bookkeeping do not bump the part).
func transcriptionShownForTest(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return "null"
	}
	var t struct {
		Mode      string       `json:"mode"`
		State     string       `json:"state"`
		Problem   string       `json:"problem"`
		Fallback  bool         `json:"fallback"`
		End       float64      `json:"end"`
		FinalFrom time.Time    `json:"final_from"`
		FinalDone float64      `json:"final_done"`
		Gaps      [][2]float64 `json:"gaps"`
	}
	if json.Unmarshal(raw, &t) != nil {
		return string(raw)
	}
	if t.Mode != "hub" {
		return `{"mode"` + `:` + `"` + t.Mode + `"}`
	}
	shown := struct {
		Mode, State, Problem string
		Gaps                 [][2]float64
		Fallback             bool
		FinalDone, End       float64
	}{t.Mode, t.State, t.Problem, nil, t.Fallback, 0, 0}
	if len(t.Gaps) > 0 {
		shown.Gaps = t.Gaps
	}
	if t.State == "finishing" && !t.FinalFrom.IsZero() && t.End > 0 {
		shown.FinalDone = min(max(t.FinalDone, 0), t.End)
		shown.End = t.End
	}
	out, _ := json.Marshal(shown)
	return string(out)
}
