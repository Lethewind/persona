package channelcall

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/guestdm"
	"github.com/nwverse/persona/server/internal/extmgr/syncsucc"
	"github.com/nwverse/persona/server/internal/rpc"
)

func Contribution(items []channel.Item, id string) (channel.Item, error) {
	if id == "" && len(items) == 1 {
		return items[0], nil
	}
	i := slices.IndexFunc(items, func(it channel.Item) bool { return it.ID == id })
	if i < 0 {
		return channel.Item{}, &rpc.Error{Code: extension.CodeNoContribution, Message: "no channel " + id}
	}
	return items[i], nil
}

// Incoming keeps a visitor out of the owner decoder. A malformed visitor
// descriptor never falls back to the owner default.
func Incoming(params json.RawMessage) (channel.Message, json.RawMessage, error) {
	var envelope struct {
		Message json.RawMessage `json:"message"`
	}
	var m channel.Message
	if err := json.Unmarshal(params, &envelope); err != nil {
		return m, nil, err
	}
	identity, err := guestdm.ClassifyMessage(envelope.Message)
	if err != nil {
		return m, nil, err
	}
	switch identity {
	case guestdm.IdentityGuest:
		return m, envelope.Message, nil
	case guestdm.IdentityInvalid:
		return m, nil, &rpc.Error{Code: assistantwire.CodeGuestIgnored, Message: "invalid visitor identity"}
	}
	if err := json.Unmarshal(envelope.Message, &m); err != nil {
		return m, nil, err
	}
	if strings.TrimSpace(m.ID) == "" {
		return m, nil, errors.New("a message without an id")
	}
	m.ChatKind = m.ChatKind.Known()
	return m, nil, nil
}

// Refusal distinguishes a stale owner from an unavailable owner store.
func Refusal(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, capabilitywire.ErrNotOwner) {
		return syncsucc.ErrNotOwner
	}
	return &rpc.Error{Code: assistantwire.CodeTryAgain, Message: err.Error()}
}
