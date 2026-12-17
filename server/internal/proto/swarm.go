package proto

import (
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/wireids"
)

// MethodSessionSwarm is the node RPC method that reads an Antigravity session's read-only Swarm Board state.
const MethodSessionSwarm = "session.swarm"

// SwarmMaxLimit caps the maximum number of board messages returned in one Swarm Board read.
const SwarmMaxLimit = 500

// Named contract ID types for Swarm Board wire schemas (serialized as JSON strings).
type (
	SwarmID        string
	SwarmThreadID  string
	SwarmRequestID string
)

// SwarmMemberState is the normalized member state on the wire. Unknown values keep their raw string on JSON round-trips.
type SwarmMemberState string

const (
	SwarmMemberStateWorking SwarmMemberState = "working"
	SwarmMemberStateWaiting SwarmMemberState = "waiting"
	SwarmMemberStateStopped SwarmMemberState = "stopped"
	SwarmMemberStateUnknown SwarmMemberState = "unknown"
)

// Valid reports whether s is a known SwarmMemberState.
func (s SwarmMemberState) Valid() bool {
	switch s {
	case SwarmMemberStateWorking, SwarmMemberStateWaiting, SwarmMemberStateStopped, SwarmMemberStateUnknown:
		return true
	default:
		return false
	}
}

// SwarmMemberRole identifies a member's role in a Swarm roster.
type SwarmMemberRole string

const (
	SwarmMemberRoleCoordinator SwarmMemberRole = "coordinator"
	SwarmMemberRoleWorker      SwarmMemberRole = "worker"
)

// Valid reports whether r is a known SwarmMemberRole.
func (r SwarmMemberRole) Valid() bool {
	switch r {
	case SwarmMemberRoleCoordinator, SwarmMemberRoleWorker:
		return true
	default:
		return false
	}
}

// SwarmMemberPhase is the upstream lifecycle phase reported in members.json. Unknown values preserve their raw string.
type SwarmMemberPhase string

const (
	SwarmMemberPhaseRunning  SwarmMemberPhase = "RUNNING"
	SwarmMemberPhaseStarting SwarmMemberPhase = "STARTING"
	SwarmMemberPhaseStopped  SwarmMemberPhase = "STOPPED"
	SwarmMemberPhaseKilled   SwarmMemberPhase = "KILLED"
	SwarmMemberPhaseFailed   SwarmMemberPhase = "FAILED"
	SwarmMemberPhaseDone     SwarmMemberPhase = "DONE"
	SwarmMemberPhaseIdle     SwarmMemberPhase = "IDLE"
	SwarmMemberPhaseWaiting  SwarmMemberPhase = "WAITING"
)

// Valid reports whether p is a known SwarmMemberPhase.
func (p SwarmMemberPhase) Valid() bool {
	switch p {
	case SwarmMemberPhaseRunning, SwarmMemberPhaseStarting, SwarmMemberPhaseStopped,
		SwarmMemberPhaseKilled, SwarmMemberPhaseFailed, SwarmMemberPhaseDone,
		SwarmMemberPhaseIdle, SwarmMemberPhaseWaiting:
		return true
	default:
		return false
	}
}

// SwarmDesiredState is the upstream target lifecycle state reported in members.json.
type SwarmDesiredState string

const (
	SwarmDesiredStateRunning SwarmDesiredState = "RUNNING"
	SwarmDesiredStateStopped SwarmDesiredState = "STOPPED"
	SwarmDesiredStateKilled  SwarmDesiredState = "KILLED"
	SwarmDesiredStatePaused  SwarmDesiredState = "PAUSED"
	SwarmDesiredStateIdle    SwarmDesiredState = "IDLE"
)

// Valid reports whether s is a known SwarmDesiredState.
func (s SwarmDesiredState) Valid() bool {
	switch s {
	case SwarmDesiredStateRunning, SwarmDesiredStateStopped, SwarmDesiredStateKilled,
		SwarmDesiredStatePaused, SwarmDesiredStateIdle:
		return true
	default:
		return false
	}
}

// SwarmMessageKind classifies a board.jsonl message entry. Unknown values preserve their raw string on JSON round-trips.
type SwarmMessageKind string

const (
	SwarmMessageKindBrief   SwarmMessageKind = "brief"
	SwarmMessageKindMessage SwarmMessageKind = "message"
	SwarmMessageKindStatus  SwarmMessageKind = "status"
	SwarmMessageKindSystem  SwarmMessageKind = "system"
	SwarmMessageKindDone    SwarmMessageKind = "done"
	SwarmMessageKindBlocked SwarmMessageKind = "blocked"
	SwarmMessageKindError   SwarmMessageKind = "error"
)

// Valid reports whether k is a known SwarmMessageKind.
func (k SwarmMessageKind) Valid() bool {
	switch k {
	case SwarmMessageKindBrief, SwarmMessageKindMessage, SwarmMessageKindStatus,
		SwarmMessageKindSystem, SwarmMessageKindDone, SwarmMessageKindBlocked,
		SwarmMessageKindError:
		return true
	default:
		return false
	}
}

// SwarmWorker is one compact worker entry in session.info's backward-compatible swarm_workers list.
type SwarmWorker struct {
	Name  string           `json:"name"`
	State SwarmMemberState `json:"state"`
}

// SwarmSummary is the lightweight Swarm summary attached to session.info when a session has Swarm state.
type SwarmSummary struct {
	Present      bool    `json:"present"`
	SwarmID      SwarmID `json:"swarm_id,omitempty"`
	Title        string  `json:"title,omitempty"`
	Active       bool    `json:"active"`
	WorkerCount  int     `json:"worker_count"`
	WorkingCount int     `json:"working_count"`
	WaitingCount int     `json:"waiting_count"`
	StoppedCount int     `json:"stopped_count"`
	MemberCount  int     `json:"member_count"`
}

// SwarmQuery holds read-only pagination and lightweight-probe options for Swarm Board reads.
type SwarmQuery struct {
	SinceSeq int  `json:"since_seq,omitempty"`
	Limit    *int `json:"limit,omitempty"`
	Summary  bool `json:"summary,omitempty"`
}

// SwarmRequest is the parameter payload for the session.swarm node RPC.
type SwarmRequest struct {
	SessionID wireids.SessionID `json:"session_id"`
	SwarmQuery
}

// SwarmBoard is the unified read-only response schema for both Coding Agent sessions and Persona assistant conversations.
type SwarmBoard struct {
	Present   bool              `json:"present"`
	Active    bool              `json:"active"`
	MachineID wireids.MachineID `json:"machine_id,omitempty"`
	SessionID wireids.SessionID `json:"session_id,omitempty"`
	LatestSeq int               `json:"latest_seq"`
	HasMore   bool              `json:"has_more"`
	Truncated bool              `json:"truncated"`
	Swarm     *SwarmMeta        `json:"swarm,omitempty"`
	Plan      *SwarmPlan        `json:"plan,omitempty"`
	Members   []SwarmMember     `json:"members"`
	Messages  []SwarmMessage    `json:"messages"`
}

// SwarmMeta holds top-level metadata merged from swarm.json and members.json.
type SwarmMeta struct {
	SwarmID   SwarmID `json:"swarm_id,omitempty"`
	Title     string  `json:"title,omitempty"`
	Backend   string  `json:"backend,omitempty"`
	Version   int     `json:"version,omitempty"`
	CreatedAt string  `json:"created_at,omitempty"`
}

// SwarmPlan holds the parsed goal, per-member task blurbs, and grouped threads from plan.json.
type SwarmPlan struct {
	Goal    *SwarmGoal        `json:"goal,omitempty"`
	Tasks   map[string]string `json:"tasks,omitempty"`
	Threads []SwarmThread     `json:"threads,omitempty"`
}

// SwarmGoal describes the Swarm's overall title and one-line objective.
type SwarmGoal struct {
	Title string `json:"title,omitempty"`
	Line  string `json:"line,omitempty"`
}

// SwarmThread groups related member tasks under one thread of work.
type SwarmThread struct {
	ID    SwarmThreadID `json:"id,omitempty"`
	Title string        `json:"title,omitempty"`
	Goal  string        `json:"goal,omitempty"`
	Tasks []string      `json:"tasks,omitempty"`
}

// SwarmMember describes one Swarm roster member (coordinator or worker) with normalized state and progress.
type SwarmMember struct {
	Name           string                 `json:"name"`
	Role           SwarmMemberRole        `json:"role,omitempty"`
	State          SwarmMemberState       `json:"state"`
	Phase          SwarmMemberPhase       `json:"phase,omitempty"`
	WakeMode       string                 `json:"wake_mode,omitempty"`
	DesiredState   SwarmDesiredState      `json:"desired_state,omitempty"`
	WorkspaceMode  string                 `json:"workspace_mode,omitempty"`
	Killed         bool                   `json:"killed"`
	Model          string                 `json:"model,omitempty"`
	AppliedModel   string                 `json:"applied_model,omitempty"`
	DesiredModel   string                 `json:"desired_model,omitempty"`
	ConversationID wireids.ConversationID `json:"conversation_id,omitempty"`
	SessionID      wireids.SessionID      `json:"session_id,omitempty"`
	MachineID      wireids.MachineID      `json:"machine_id,omitempty"`
	WaitSince      int                    `json:"wait_since,omitempty"`
	LastReadSeq    int                    `json:"last_read_seq"`
	LastPostSeq    int                    `json:"last_post_seq"`
}

// SwarmMessage is one board.jsonl entry. Time is passed through verbatim without speculative timezone conversion.
type SwarmMessage struct {
	Seq       int              `json:"seq"`
	Agent     string           `json:"agent"`
	Text      string           `json:"text"`
	Time      string           `json:"time,omitempty"`
	Kind      SwarmMessageKind `json:"kind,omitempty"`
	RequestID SwarmRequestID   `json:"request_id,omitempty"`
}

// EmptySwarmBoard returns a well-formed non-present SwarmBoard with non-nil Members and Messages slices.
func EmptySwarmBoard(sessionID string) SwarmBoard {
	return SwarmBoard{
		SessionID: wireids.SessionID(sessionID),
		Members:   []SwarmMember{},
		Messages:  []SwarmMessage{},
	}
}

// ParseSwarmQuery validates and parses HTTP query parameters (since_seq, limit, summary) for Swarm Board endpoints.
func ParseSwarmQuery(q url.Values) (SwarmQuery, error) {
	var out SwarmQuery
	if raw := strings.TrimSpace(q.Get("since_seq")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			return SwarmQuery{}, errors.New("invalid since_seq")
		}
		out.SinceSeq = v
	}
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			return SwarmQuery{}, errors.New("invalid limit")
		}
		if v > SwarmMaxLimit {
			v = SwarmMaxLimit
		}
		out.Limit = &v
	}
	if raw := strings.TrimSpace(q.Get("summary")); raw != "" {
		switch raw {
		case "1", "true":
			out.Summary = true
		case "0", "false":
			out.Summary = false
		default:
			return SwarmQuery{}, errors.New("invalid summary")
		}
	}
	return out, nil
}

// StampMachine normalizes non-nil slices and populates machine_id / session_id on the board and resolvable members.
func (b *SwarmBoard) StampMachine(machineID, fallbackSessionID string) {
	if b == nil {
		return
	}
	if b.MachineID == "" {
		b.MachineID = wireids.MachineID(machineID)
	}
	if b.SessionID == "" {
		b.SessionID = wireids.SessionID(fallbackSessionID)
	}
	if b.Members == nil {
		b.Members = []SwarmMember{}
	}
	if b.Messages == nil {
		b.Messages = []SwarmMessage{}
	}
	if b.MachineID != "" {
		for i := range b.Members {
			if b.Members[i].SessionID != "" && b.Members[i].MachineID == "" {
				b.Members[i].MachineID = b.MachineID
			}
		}
	}
}
