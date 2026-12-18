// Package kbport is the extension-side port for the domain-neutral KB document
// and bounded-asset use cases (Wave B2-3a, Tracking #34719).
//
// The port lives in the standalone recording extension module so the extension
// depends only on the public SDK and the standard library. The Core side
// (server/internal/kb/kbdocadapt) implements it over the coarse kbdoc use cases.
// It is an in-process structural contract, not a public RPC: it introduces no
// schema ID, scope or contribution. Every identifier is a strong kbdoc type and
// every handle is a logical segment; host paths never cross the boundary.
//
//persona:layer library
package kbport

import (
	"context"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// Store is the narrow KB surface the recording extension needs. The Core owns
// the locks, the undo journal, recovery and all durable writes; the caller
// holds no lock and never sees a path. The six methods map one-to-one onto the
// coarse kbdoc use cases of *kb.KBDoc.
type Store interface {
	// Commit is the single atomic multi-part write entry point. The Core takes
	// the internal locks, writes its undo journal and makes the commit
	// recoverable.
	Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error)

	// UpdateBook replaces one structured book (photos, artifacts or meeting)
	// as a whole under CAS and returns the new book revision.
	UpdateBook(ctx context.Context, id kbdoc.DomainID, p kbdoc.BookPatch) (int64, error)

	// PutAsset stores one bounded logical asset for a domain record and returns
	// its metadata handle.
	PutAsset(ctx context.Context, id kbdoc.DomainID, a kbdoc.AssetPut) (kbdoc.AssetRef, error)

	// GetAsset reads one bounded slice of an asset. offset is the byte offset
	// and max bounds the slice; the chunk's Next advances a paged read.
	GetAsset(ctx context.Context, id kbdoc.DomainID, assetID kbdoc.AssetID, offset, max int64) (kbdoc.AssetChunk, error)

	// ReadSnapshot aggregates one domain record's requested document parts.
	// With no kinds the Core returns the metadata-only snapshot.
	ReadSnapshot(ctx context.Context, id kbdoc.DomainID, parts ...kbdoc.DocKind) (kbdoc.Snapshot, error)

	// List pages through domain records newest-first.
	List(ctx context.Context, q kbdoc.ListQuery) (kbdoc.ListPage, error)
}
