package kbdocadapt

import (
	"context"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
	"github.com/nwverse/persona/server/internal/kb"
)

// Compile-time guarantee that Adapter fulfils the extension-side store port.
var _ kbport.Store = (*Adapter)(nil)

// Adapter forwards kbport.Store calls to one Core *kb.KBDoc use-case surface.
// It adds no behaviour of its own beyond the nil-engine guard.
type Adapter struct {
	docs *kb.KBDoc
}

// New binds the adapter to an engine's KBDoc surface. A nil engine yields a
// fail-closed adapter: every call returns a kbdoc unavailable error instead
// of dereferencing a missing store.
func New(e *kb.Engine) *Adapter {
	a := &Adapter{}
	if e != nil {
		a.docs = e.KBDoc()
	}
	return a
}

func (a *Adapter) Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	if a.docs == nil {
		return kbdoc.CommitReceipt{}, unavailable()
	}
	return a.docs.CommitDomain(ctx, c)
}

func (a *Adapter) UpdateBook(ctx context.Context, id kbdoc.DomainID, p kbdoc.BookPatch) (int64, error) {
	if a.docs == nil {
		return 0, unavailable()
	}
	return a.docs.UpdateBook(ctx, id, p)
}

func (a *Adapter) PutAsset(ctx context.Context, id kbdoc.DomainID, asset kbdoc.AssetPut) (kbdoc.AssetRef, error) {
	if a.docs == nil {
		return kbdoc.AssetRef{}, unavailable()
	}
	return a.docs.PutAsset(ctx, id, asset)
}

func (a *Adapter) GetAsset(ctx context.Context, id kbdoc.DomainID, assetID kbdoc.AssetID, offset, max int64) (kbdoc.AssetChunk, error) {
	if a.docs == nil {
		return kbdoc.AssetChunk{}, unavailable()
	}
	return a.docs.GetAsset(ctx, id, assetID, offset, max)
}

func (a *Adapter) ReadSnapshot(ctx context.Context, id kbdoc.DomainID, parts ...kbdoc.DocKind) (kbdoc.Snapshot, error) {
	if a.docs == nil {
		return kbdoc.Snapshot{}, unavailable()
	}
	return a.docs.ReadSnapshot(ctx, id, parts...)
}

func (a *Adapter) List(ctx context.Context, q kbdoc.ListQuery) (kbdoc.ListPage, error) {
	if a.docs == nil {
		return kbdoc.ListPage{}, unavailable()
	}
	return a.docs.List(ctx, q)
}

func unavailable() error {
	return &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "knowledge base engine is not configured"}
}
