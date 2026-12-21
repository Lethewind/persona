package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// sessionPresence distinguishes a cached live row from an authoritatively confirmed
// absence and an uncertain state (stale/unlisted connection, node probe failure, or
// live node contradicting a lagging hub cache), as the facts it learned rather than a
// numbered state. Neither fact, the zero value, is unknown.
type sessionPresence struct {
	listed bool // a live row for the session
	absent bool // the session is confirmed gone
}

var (
	sessionPresencePresent = sessionPresence{listed: true}
	sessionPresenceMissing = sessionPresence{absent: true}
	sessionPresenceUnknown = sessionPresence{}
)

// errAgentStateUnknown marks lookup and continuation errors where a session's presence
// could not be confirmed absent. Callers must never restart, replace, close, or declare
// an Agent gone when errors.Is(err, errAgentStateUnknown) is true.
var errAgentStateUnknown = errors.New("agent state unknown")

type agentStateUnknownError struct {
	msg   *i18n.Message
	cause error
}

func (e agentStateUnknownError) Error() string           { return e.msg.Error() }
func (e agentStateUnknownError) Text(l i18n.Lang) string { return e.msg.Text(l) }
func (e agentStateUnknownError) Unwrap() []error {
	if e.cause != nil {
		return []error{errAgentStateUnknown, e.cause}
	}
	return []error{errAgentStateUnknown}
}

func agentStateUnknownErr(machine, id string) error {
	return agentStateUnknownError{
		msg: i18n.ErrEnglish("assistant-tools.agent_state_unknown", i18n.Args{
			"machine": machine,
			"id":      id,
		}).(*i18n.Message),
	}
}

func agentListUnavailableErr(machine, id string, cause error) error {
	return agentStateUnknownError{
		msg: i18n.ErrEnglish("assistant-tools.agent_list_unavailable", i18n.Args{
			"machine": machine,
			"id":      id,
			"error":   cause.Error(),
		}).(*i18n.Message),
		cause: cause,
	}
}

func continuesAgentStateUnknownErr(key, todoID, machine, id string, cause error) error {
	wrapped := agentStateUnknownError{
		msg: i18n.ErrEnglish(key, i18n.Args{
			"todo":    todoID,
			"machine": machine,
			"id":      id,
		}).(*i18n.Message),
		cause: cause,
	}
	return handoffBlockerError{
		code: "agent_state_unknown",
		msg:  wrapped.Error(),
		err:  wrapped,
	}
}

// currentConnectionListed reports whether machine's active node connection has
// reported a session list outside reconnect/reload/warm grace. When no local
// Devices registry is attached (remote hub / fake tests), it returns true so
// callers proceed to the live node probe.
func (s *Service) currentConnectionListed(machine string) bool {
	physical := s.logicalHistory().PhysicalDevices()
	if physical == nil {
		return true
	}
	if live, ok := physical.(logicalhistory.CurrentConnectionListState); ok {
		return live.CurrentConnectionListed(machine)
	}
	sum, known := physical.Summary(machine)
	if !known || !sum.Online {
		return false
	}
	shown, ok := physical.Shown(machine)
	return ok && shown.Listed && shown.Until.IsZero()
}

// probeUnlistedSession verifies whether a session absent from the hub's cached
// list is genuinely absent on machine. It returns sessionConfirmedMissing only
// when the current connection has reported a session list AND the live node
// explicitly confirms absence (via sessions.exists, or sessions.list fallback on
// older nodes). Any live hit, unlisted connection, offline node, timeout, or RPC
// failure returns sessionStateUnknown.
func (s *Service) probeUnlistedSession(ctx context.Context, machine, id string, matchPrefix bool) sessionPresence {
	id = strings.TrimSpace(id)
	if machine == "" || id == "" {
		return sessionPresenceUnknown
	}
	physical := s.logicalHistory().PhysicalDevices()
	if physical != nil && !logicalhistory.PhysicalSessionUnlisted(physical, machine, id) {
		return sessionPresenceUnknown
	}
	// Never decide absence from the display cache alone: Shown.Listed can hold a
	// retained pre-reconnect snapshot or lag behind a slow list push. Probe the
	// live node authoritatively within physicalSessionProbeBudget (8s).
	probeCtx, cancel := context.WithTimeout(ctx, logicalhistory.PhysicalSessionProbeBudget)
	defer cancel()
	if probeCtx.Err() != nil {
		return sessionPresenceUnknown
	}
	// Prefer the non-blocking sessions.exists probe. When physical Devices is
	// attached, check node capability announcement (matching physicalSessionMissing);
	// otherwise (remote hub / fake hub) attempt sessions.exists first and fall back
	// to sessions.list on unknown method.
	tryExists := physical == nil
	if physical != nil {
		if nodes, ok := physical.(nodeAnnouncer); ok && nodes.NodeAnnounced(machine, nodeproto.SessionExists) {
			tryExists = true
		}
	}
	if tryExists {
		params, _ := json.Marshal(map[string]string{"session_id": id})
		var raw json.RawMessage
		var err error
		if physical != nil {
			raw, err = physical.CallNode(probeCtx, machine, devicewire.MethodSessionsExists, params)
		} else {
			err = s.call(context.WithValue(probeCtx, logicalSourceKey{}, true), machine, devicewire.MethodSessionsExists, map[string]any{"session_id": id}, &raw)
		}
		if err == nil {
			var answer struct {
				Exists *bool `json:"exists"`
			}
			if probeCtx.Err() != nil || json.Unmarshal(raw, &answer) != nil || answer.Exists == nil {
				return sessionPresenceUnknown
			}
			if *answer.Exists {
				return sessionPresenceUnknown
			}
			return sessionPresenceMissing
		}
		if !archiveread.IsUnknownNodeMethod(err, devicewire.MethodSessionsExists) {
			return sessionPresenceUnknown
		}
	}
	if probeCtx.Err() != nil {
		return sessionPresenceUnknown
	}
	// A node without session_exists_v1 (or one answering unknown method despite its
	// announcement) keeps the full sessions.list fallback.
	var raw json.RawMessage
	var err error
	if physical != nil {
		raw, err = physical.CallNode(probeCtx, machine, DeviceSessionsList, json.RawMessage(`{}`))
	} else {
		err = s.call(context.WithValue(probeCtx, logicalSourceKey{}, true), machine, DeviceSessionsList, map[string]any{}, &raw)
	}
	if err != nil || probeCtx.Err() != nil {
		return sessionPresenceUnknown
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return sessionPresenceUnknown
	}
	rawSessions, ok := fields["sessions"]
	if !ok {
		return sessionPresenceUnknown
	}
	var sessions []proto.Session
	if len(rawSessions) > 0 && string(rawSessions) != "null" {
		if err := json.Unmarshal(rawSessions, &sessions); err != nil {
			return sessionPresenceUnknown
		}
	}
	for _, row := range sessions {
		if sessionNamesID(row, id) || (matchPrefix && strings.HasPrefix(row.SessionID, id)) {
			return sessionPresenceUnknown
		}
	}
	return sessionPresenceMissing
}
