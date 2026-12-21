// Persona: layer application

package approvaldurable

import (
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/proto"
)

// Terminal-resolution sentinels. The HTTP/answer rules now have their canonical
// home in cardanswer (#35410); these aliases keep the durable package's callers
// and the root's historical names identical in errors.Is/As identity.
var (
	ErrNotPending              = errors.New("no longer pending")
	ErrInvalidEditedAnswer     = cardanswer.ErrInvalidEditedAnswer
	ErrMissingInteractionField = errors.New("a required interaction field is missing")
	ErrCardHandedToOwner       = errors.New("this interaction was handed to the user")
	ErrInvalidSenderSelection  = cardanswer.ErrInvalidSenderSelection
)

// EditedAnswerAllowed is the durable entry point for the canonical cardanswer
// envelope rule, pinned to the hub's message byte cap. The node still has to
// prove that the rewritten command has the same tool, gate, method, path and
// query; this checks only the answer envelope.
func EditedAnswerAllowed(ix proto.Interaction, r proto.Resolution) bool {
	return cardanswer.EditedAnswerAllowed(ix, r, outboundtext.MaxMessageBytes)
}

// ValidateSenderSelection enforces the strict SenderOptions whitelist before a
// card or channel owner action is consumed. Invalid or disabled selections
// return ErrInvalidSenderSelection (HTTP 400) while leaving the card pending.
func ValidateSenderSelection(ix proto.Interaction, r proto.Resolution) error {
	return cardanswer.ValidateSenderSelection(ix, r)
}

// DeclaredValues are the values of the fields ix declares; any other key is dropped as the answer comes in: nothing
// reads one, and the history and everyone told of the answer would get it as typed.
func DeclaredValues(ix proto.Interaction, values map[string]string) map[string]string {
	if len(values) == 0 {
		return values
	}
	var out map[string]string
	for _, f := range ix.Fields {
		if v, ok := values[f.Key]; ok {
			if out == nil {
				out = map[string]string{}
			}
			out[f.Key] = v
		}
	}
	return out
}

// SourceFacts returns the outbound voice source facts carried by a prepared
// card's durable row or its retained operation.
func SourceFacts(a *Prepared) string {
	if a == nil {
		return ""
	}
	if a.Durable != nil {
		return outboundvoice.DurableSourceFacts(a.Durable.Meta())
	}
	if a.Op.Durable != nil {
		return outboundvoice.DurableSourceFacts(a.Op.Durable.Meta())
	}
	return ""
}
