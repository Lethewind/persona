package clientop

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

type channelStore interface {
	SendClaimer
	SettleSend(context.Context, string, string) error
}

type channelClaimStore interface {
	SendReader
	ClaimChannelSend(context.Context, string, string, string) (*db.ChannelSend, error)
}

func claimChannel(ctx context.Context, store channelStore, id, machine, session string) (func(context.Context, string) error, string, error) {
	durable, ok := store.(channelClaimStore)
	if !ok {
		// In-memory stores lack the PostgreSQL claim token.
		state, err := SendReceipt(ctx, store, id, machine, session, true)
		return func(ctx context.Context, state string) error { return store.SettleSend(ctx, id, state) }, state, err
	}
	for {
		claim, err := durable.ClaimChannelSend(ctx, id, machine, session)
		if err != nil {
			return nil, "", err
		}
		if claim != nil {
			return claim.Settle, "", nil
		}
		state, err := SendReceipt(ctx, store, id, machine, session, false)
		if state != "" || err != nil {
			return nil, state, err
		}
		// The previous owner removed its refused claim between statements.
		// A read can never grant dispatch. Compete for a new token.
	}
}

// BeginChannelSend yields a single settlement callback only to the winner.
// Previously accepted and uncertain sends do not enter node dispatch.
func BeginChannelSend(ctx context.Context, store channelStore, id, machine, session string) (func(error) error, json.RawMessage, error) {
	settle, state, err := claimChannel(ctx, store, id, machine, session)
	switch {
	case errors.Is(err, ErrSendTarget):
		return nil, nil, &rpc.Error{Code: "client_msg_id_reused", Message: err.Error(), Data: json.RawMessage(`{"delivered":"none"}`)}
	case err != nil:
		return nil, nil, rpc.NotSent(err)
	case state == db.SendStateDelivered:
		return nil, json.RawMessage(`{"sent_before":true}`), nil
	case state != "":
		return nil, nil, &rpc.Error{Code: assistantwire.CodeChannelSendInDoubt, Message: i18n.T(i18n.From(ctx), "hub-assistant_channels.send_in_doubt"),
			Data: json.RawMessage(`{"delivered":"unknown"}`)}
	}
	return func(err error) error {
		return settle(context.WithoutCancel(ctx), channelOutcome(err))
	}, nil, nil
}

func channelOutcome(err error) string {
	if err == nil {
		return db.SendStateDelivered
	}
	if apierr.ChannelSendUncertain(err) {
		return db.SendStateUnknown
	}
	return ""
}

// RetireChannelSend competes for the same unique key as dispatch. A
// non-routable target (empty machine, encoded original address) is a
// durable tombstone. A repeated retirement can recognize its own win
// even if the original reply was lost. Never take over a live claim.
func RetireChannelSend(ctx context.Context, store SendClaimer, id, machine, session string) (json.RawMessage, error) {
	durable, ok := store.(interface {
		channelClaimStore
		FenceChannelSend(context.Context, string, string, string, string) error
	})
	if !ok || machine == "" || session == "" || id == "" {
		return nil, rpc.NotSent(errors.New("retirement requires a durable send and its target"))
	}
	address, _ := json.Marshal([2]string{machine, session})
	for {
		if err := durable.FenceChannelSend(ctx, id, machine, session, string(address)); err != nil {
			return nil, err
		}
		state, err := SendReceipt(ctx, store, id, "", string(address), false)
		if err == nil && state != "" {
			return json.RawMessage(`{"retired":true}`), nil
		}
		if err != nil && !errors.Is(err, ErrSendTarget) {
			return nil, err
		}
		state, err = SendReceipt(ctx, store, id, machine, session, false)
		switch {
		case err != nil:
			return nil, err
		case state == db.SendStateDelivered:
			return json.RawMessage(`{"sent_before":true}`), nil
		case state == "":
			continue // A known refusal released the competing claim.
		default:
			return json.RawMessage(`{"retired":false}`), nil
		}
	}
}

// ParseChannelSend accepts either a dispatch or a retirement. An old hub
// rejects the latter before any node call because it lacks client_msg_id.
func ParseChannelSend(p assistantwire.DeviceCall) (string, map[string]any, error) {
	var args map[string]any
	if err := json.Unmarshal(p.Params, &args); err != nil {
		return "", nil, rpc.NotSent(err)
	}
	id, _ := args["client_msg_id"].(string)
	if _, ok := args["retire_client_msg_id"]; ok {
		key, _ := args["retire_client_msg_id"].(string)
		if p.Method != assistantwire.DeviceSessionSendOnce || key == "" || args["client_msg_id"] != nil || args["text"] != nil {
			return "", nil, rpc.NotSent(errors.New("invalid send retirement"))
		}
		return "session.send", args, nil
	}
	if id == "" {
		return "", nil, rpc.NotSent(errors.New("session.send_once needs client_msg_id"))
	}
	if p.Method == assistantwire.DeviceAssistantAnswerAgain {
		if after, _ := args["answer_again_after"].(string); after == "" {
			return "", nil, rpc.NotSent(errors.New("assistant.answer_again needs the transcript tail"))
		}
		return p.Method, args, nil
	}
	return "session.send", args, nil
}
