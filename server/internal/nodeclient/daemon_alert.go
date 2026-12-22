package nodeclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// DaemonAlertNode makes one conversation.daemon_alert request over node.sock. It never retries automatically and
// never reads hub credentials. An old node's unknown-kind answer becomes unavailable so the CLI can exit 4.
func DaemonAlertNode(ctx context.Context, dial Dialer, req assistantwire.DaemonAlertRequest) (assistantwire.DaemonAlertReply, error) {
	in, _ := json.Marshal(req)
	line, err := dial(ctx, Request{Kind: assistantwire.MethodConversationDaemonAlert, Input: in})
	if err != nil {
		return assistantwire.DaemonAlertReply{}, err
	}
	var rep assistantwire.DaemonAlertReply
	if err := json.Unmarshal(line, &rep); err != nil {
		return assistantwire.DaemonAlertReply{}, fmt.Errorf("bad answer from the Persona node: %w", err)
	}
	if rep.Status == "" && rep.Reason != "" {
		// An old node or manager answers an unknown kind with only an error string.
		rep.Status = assistantwire.DaemonAlertUnavailable
	}
	if !rep.Status.Valid() {
		return assistantwire.DaemonAlertReply{}, fmt.Errorf("bad answer from the Persona node: unknown status %q", rep.Status)
	}
	return rep, nil
}

// IsUnavailable reports whether the node reported an unsupported or unreachable delivery path.
func IsUnavailable(err error) bool { return errors.Is(err, ErrNoNode) }
