package keptwatch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// DeliverHandler accepts only the owner's explicit request; apps never send relay text back.
func DeliverHandler(deliver func(context.Context, string) (int, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) || r.Header.Get(assistantwire.ExtensionHeader) != "" {
			apierr.WriteCode(w, http.StatusForbidden, "full_access_required", errors.New("full access is required to deliver kept relays"))
			return
		}
		count, err := deliver(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Call(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(assistantwire.RelaysDeliverReply{QueuedCount: count})
	}
}

// PromotionStore moves kept rows and the relay queue in the same revision-checked transaction.
type PromotionStore interface {
	PromoteRelayLater(context.Context, string, []int64, int64, json.RawMessage) (int64, bool, error)
}

// PromoteRelayLater marshals persisted and commits the atomic relay-later promotion through store.
func PromoteRelayLater(ctx context.Context, store any, convID string, ids []int64, rev int64, persisted any) (int64, error) {
	ps, ok := store.(PromotionStore)
	if !ok {
		return 0, errors.New("atomic relay promotion unavailable")
	}
	raw, err := json.Marshal(persisted)
	if err != nil {
		return 0, err
	}
	nextRev, saved, err := ps.PromoteRelayLater(ctx, convID, ids, rev, raw)
	if err != nil {
		return 0, err
	}
	if !saved {
		return 0, &rpc.Error{Code: "conflict", Message: "relay queue changed; retry delivery"}
	}
	return nextRev, nil
}
