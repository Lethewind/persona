// Persona: layer application

package approvaldurable

import (
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/fleetview"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// terminalNotice is the durable-neutral description of a terminal receipt the
// root renders as its typed answeredJustNow error (structured HTTP 410 code,
// channel reason and localized copy). The concrete struct stays unexported and is
// reached through the exported TerminalNotice alias (the A3 record pattern).
type terminalNotice struct {
	ID     string
	Status string
	Code   string
	Reason string
	Msg    error
	Kept   proto.Resolution
}

// TerminalNotice is the exported name for the neutral terminal receipt.
type TerminalNotice = terminalNotice

// TerminalNoticeFor maps a terminal status plus the synthetic dismiss resolution
// to its structured metadata, exactly as the root fleetview.EndedReasonMeta rule
// does. applyErr is the execution error for stale/not-applied outcomes so the
// localized message carries an i18n message when the operation supplied one; pass
// nil for lifecycle endings that only need the fixed copy. It returns nil when
// the outcome has no structured ended-reason metadata.
func TerminalNoticeFor(ix proto.Interaction, status string, r proto.Resolution, applyErr error) *TerminalNotice {
	code, reason, msgKey := fleetview.EndedReasonMeta(status, &r)
	if code == "" {
		return nil
	}
	var msg error
	if applyErr != nil {
		msg = fleetview.EndedError(applyErr, msgKey)
	} else {
		msg = i18n.Err(msgKey)
	}
	return &TerminalNotice{
		ID:     ix.ID,
		Status: status,
		Code:   code,
		Reason: reason,
		Msg:    msg,
		Kept:   cardanswer.Redacted(ix, r),
	}
}
