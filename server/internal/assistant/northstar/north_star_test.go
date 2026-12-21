package northstar

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/db"
)

func TestLogicalInputRefusalSendReason(t *testing.T) {
	for want, err := range map[string]error{
		"message_identity_reused": logicalhistory.InputReceiptError("", db.ErrMessageIdentityReused),
		"input_dismissed":         logicalhistory.InputReceiptError(db.ConversationInputDismissed, nil),
	} {
		code := ErrCode(fmt.Errorf("send: %w", err))
		if got := sendReason(code, err.Error()); code != want || got != want {
			t.Errorf("code %q, reason %q, want %q", code, got, want)
		}
	}
}
