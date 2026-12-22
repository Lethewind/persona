package kb

// The bounded logical-asset use case (sdk/go/kbdoc, S1.2/S1.3). A kbdoc asset is a
// single URL-safe logical id the caller names; this Core stores its bytes inside the
// owning recording domain's directory and never returns a host path. Bytes are kept in a
// content-addressed blob and the id -> metadata map in one small manifest. Both live
// under the existing recording directory, so the whole domain is backed up, deleted and
// recovered with it; the only lock is the store's recFilesMu and the only durable write
// primitive is the one the recording commits use (writeRecordingFile). There is no
// second lock, transaction or path namespace.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

const (
	// kbdocAssetManifestName is the id -> asset metadata map inside a domain dir.
	kbdocAssetManifestName = "kbdoc-assets.json"
	// kbdocAssetBlobDir holds content-addressed blobs named by their sha256 hex.
	kbdocAssetBlobDir = "kbdoc-assets"
	// kbdocMaxChunkBytes caps one GetAsset slice (the contract's 4 MiB bound).
	kbdocMaxChunkBytes = int64(4 << 20)
)

// kbdocAssetRecord is one manifest entry. Blob is the sha256-hex file name inside
// kbdocAssetBlobDir; the digest is both the content address and the returned checksum.
type kbdocAssetRecord struct {
	Kind     string `json:"kind"`
	MIME     string `json:"mime"`
	Bytes    int64  `json:"bytes"`
	SHA256   string `json:"sha256"`
	Revision int64  `json:"revision"`
	Blob     string `json:"blob"`
}

type kbdocAssetManifest struct {
	Assets map[string]kbdocAssetRecord `json:"assets"`
}

func kbdocManifestPath(st *Store, id string) string {
	return st.path(KindRecording, id, kbdocAssetManifestName)
}

func kbdocBlobPath(st *Store, id, digest string) string {
	return st.path(KindRecording, id, kbdocAssetBlobDir, digest)
}

// readAssetManifestDiskLocked loads the on-disk manifest without commit-group
// undo overlays so in-progress writes within one CommitDomain accumulate. The
// caller holds recFilesMu (read or write).
func readAssetManifestDiskLocked(st *Store, id string) (kbdocAssetManifest, error) {
	m := kbdocAssetManifest{Assets: map[string]kbdocAssetRecord{}}
	raw, err := os.ReadFile(kbdocManifestPath(st, id))
	if err != nil {
		if os.IsNotExist(err) {
			return m, nil
		}
		return m, err
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return kbdocAssetManifest{}, err
	}
	if m.Assets == nil {
		m.Assets = map[string]kbdocAssetRecord{}
	}
	return m, nil
}

// readAssetManifestLocked loads the reader view of the manifest, honoring any
// pending KBDoc commit-group undo overlay; a missing manifest is an empty map.
// The caller holds recFilesMu (read or write).
func readAssetManifestLocked(st *Store, id string) (kbdocAssetManifest, error) {
	m := kbdocAssetManifest{Assets: map[string]kbdocAssetRecord{}}
	raw, err := st.recordingReadLocked(id, kbdocAssetManifestName)
	if err != nil {
		return m, err
	}
	if raw == nil {
		return m, nil
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return kbdocAssetManifest{}, err
	}
	if m.Assets == nil {
		m.Assets = map[string]kbdocAssetRecord{}
	}
	return m, nil
}

// writeAssetManifestLocked persists the manifest durably. The caller holds recFilesMu.
func writeAssetManifestLocked(st *Store, id string, m kbdocAssetManifest) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writeRecordingFile(kbdocManifestPath(st, id), append(raw, '\n'))
}

func assetRef(id kbdoc.AssetID, r kbdocAssetRecord) kbdoc.AssetRef {
	return kbdoc.AssetRef{
		ID:       id,
		Kind:     kbdoc.AssetKind(r.Kind),
		MIME:     r.MIME,
		Bytes:    r.Bytes,
		SHA256:   r.SHA256,
		Revision: r.Revision,
	}
}

// validateAssetPutShape is the single pure validation path for one asset put:
// the shared SDK bounds (id token, kind, MIME, non-empty and max size, digest
// format), the reserved legacy media namespace and the digest consistency with
// the supplied bytes. It performs no store access and returns the content
// digest. PutAsset and CommitDomain's pre-commit validation share it so the
// two paths cannot drift.
func validateAssetPutShape(a kbdoc.AssetPut) (string, error) {
	if err := kbdoc.ValidateAssetPut(a); err != nil {
		return "", err
	}
	if isReservedLegacyAssetID(a.ID) {
		return "", kbdocInvalid("id", "is reserved for legacy meeting media")
	}
	digest, err := kbdocDigest(a.Data)
	if err != nil {
		return "", err
	}
	if a.SHA256 != "" && a.SHA256 != digest {
		return "", kbdocConflict("sha256", "supplied digest does not match the data")
	}
	return digest, nil
}

// putAsset stores one bounded asset for domain rid. It is the lock-taking entry used by
// PutAsset; the commit path calls putAsset after the domain commit. The caller must
// have verified the domain exists.
func (k *KBDoc) putAsset(ctx context.Context, rid string, a kbdoc.AssetPut) (kbdoc.AssetRef, error) {
	if err := ctx.Err(); err != nil {
		return kbdoc.AssetRef{}, err
	}
	st := k.e.Store
	if st.ReadOnly() {
		return kbdoc.AssetRef{}, kbdocUnavailable("knowledge base is read-only")
	}
	digest, err := validateAssetPutShape(a)
	if err != nil {
		return kbdoc.AssetRef{}, err
	}
	key := string(a.ID)

	st.recFilesMu.Lock()
	defer st.recFilesMu.Unlock()

	manifest, err := readAssetManifestDiskLocked(st, rid)
	if err != nil {
		return kbdoc.AssetRef{}, kbdocStoreError(err)
	}
	if existing, ok := manifest.Assets[key]; ok {
		if existing.SHA256 != digest {
			return kbdoc.AssetRef{}, kbdocConflict("id", "asset id already holds different content")
		}
		// Same logical id and bytes: an idempotent replay returns the same reference.
		return assetRef(a.ID, existing), nil
	}

	blob := kbdocBlobPath(st, rid, digest)
	if _, err := os.Stat(blob); err != nil {
		if !os.IsNotExist(err) {
			return kbdoc.AssetRef{}, kbdocStoreError(err)
		}
		if err := os.MkdirAll(filepath.Dir(blob), 0o700); err != nil {
			return kbdoc.AssetRef{}, kbdocStoreError(err)
		}
		if err := writeRecordingFile(blob, a.Data); err != nil {
			return kbdoc.AssetRef{}, kbdocStoreError(err)
		}
	}
	rec := kbdocAssetRecord{
		Kind:     string(a.Kind),
		MIME:     a.MIME,
		Bytes:    int64(len(a.Data)),
		SHA256:   digest,
		Revision: 1,
		Blob:     digest,
	}
	manifest.Assets[key] = rec
	if err := writeAssetManifestLocked(st, rid, manifest); err != nil {
		return kbdoc.AssetRef{}, kbdocStoreError(err)
	}
	return assetRef(a.ID, rec), nil
}

// getAsset reads one bounded slice of asset id for domain rid. offset and max follow the
// kbdoc chunk contract: 1 <= max <= 4 MiB and 0 <= offset <= size.
func (k *KBDoc) getAsset(ctx context.Context, rid string, id kbdoc.AssetID, offset, max int64) (kbdoc.AssetChunk, error) {
	if err := ctx.Err(); err != nil {
		return kbdoc.AssetChunk{}, err
	}
	if err := kbdoc.ValidateAssetID(id); err != nil {
		return kbdoc.AssetChunk{}, err
	}
	if offset < 0 {
		return kbdoc.AssetChunk{}, kbdocInvalid("offset", "must not be negative")
	}
	if max <= 0 {
		return kbdoc.AssetChunk{}, kbdocInvalid("max", "must be positive")
	}
	if max > kbdocMaxChunkBytes {
		return kbdoc.AssetChunk{}, kbdocInvalid("max", "exceeds the 4 MiB chunk limit")
	}
	st := k.e.Store

	st.recFilesMu.RLock()
	manifest, err := readAssetManifestLocked(st, rid)
	if err != nil {
		st.recFilesMu.RUnlock()
		return kbdoc.AssetChunk{}, kbdocStoreError(err)
	}
	rec, ok := manifest.Assets[string(id)]
	if !ok {
		st.recFilesMu.RUnlock()
		return kbdoc.AssetChunk{}, kbdocNotFound("id", "asset not found")
	}
	blob := kbdocBlobPath(st, rid, rec.Blob)
	data, err := os.ReadFile(blob)
	st.recFilesMu.RUnlock()
	if err != nil {
		if os.IsNotExist(err) {
			return kbdoc.AssetChunk{}, kbdocNotFound("id", "asset bytes are missing")
		}
		return kbdoc.AssetChunk{}, kbdocStoreError(err)
	}
	if offset > int64(len(data)) {
		return kbdoc.AssetChunk{}, kbdocInvalid("offset", "is beyond the end of the asset")
	}
	end := offset + max
	if end > int64(len(data)) {
		end = int64(len(data))
	}
	chunk := data[offset:end]
	out := kbdoc.AssetChunk{Ref: assetRef(id, rec), Data: chunk}
	if end < int64(len(data)) {
		out.Next = end
		out.HasMore = true
	}
	return out, nil
}

// listAssetRefsLocked returns every asset reference for a snapshot, in manifest
// order is not guaranteed; callers only need the set. The caller holds
// recFilesMu (read or write). A missing manifest is an empty set; any other read
// or decode failure is returned so ReadSnapshot fails closed rather than
// presenting an empty asset set.
func (k *KBDoc) listAssetRefsLocked(rid string) ([]kbdoc.AssetRef, error) {
	st := k.e.Store
	manifest, err := readAssetManifestLocked(st, rid)
	if err != nil {
		return nil, kbdocStoreError(err)
	}
	if len(manifest.Assets) == 0 {
		return nil, nil
	}
	out := make([]kbdoc.AssetRef, 0, len(manifest.Assets))
	for id, rec := range manifest.Assets {
		out = append(out, assetRef(kbdoc.AssetID(id), rec))
	}
	return out, nil
}

func kbdocDigest(data []byte) (string, error) {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}
