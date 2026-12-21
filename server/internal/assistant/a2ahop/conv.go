package a2ahop

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/relayfold"
	"github.com/nwverse/persona/server/internal/proto"
)

// relayMsg is the engine's projection of the root relay message. It is an
// unexported defined type (so the application record ratchet does not count
// it); Conv is the exported alias the root adapter names. Raw carries the
// original root value for identity-preserving queue/deliver/restore calls.
type relayMsg struct {
	Raw any

	OnceID               string
	TodoDeliveryID       string
	Signals              string
	From                 string
	FromTitle            string
	Tool                 string
	Text                 string
	Hop                  int
	At                   time.Time
	Withdrawn            bool
	DoubtedAt            time.Time
	State                string
	ReportKind           string
	Key                  string
	Title                string
	Card                 string
	CardCreatedAt        time.Time
	CardRouted           bool
	CardRetried          bool
	CardQuestion         string
	CardAnswer           string
	Internal             bool
	Urgent               bool
	Interject            bool
	InterruptAttempted   bool
	QueuedAt             time.Time
	Depth                int
	DecisionAt           time.Time
	Owner                bool
	Private              bool
	Continuation         bool
	ContinuationDigest   string
	ApprovalResultMarker string
	Answer               bool
	Due                  time.Time
	TriedAt              time.Time
	Looks                int
	LookAfter            time.Time
	ConfirmFails         int
	DeliveryQueued       bool
	Quote                any
	Chat                 any
	Handover             string
	Answers              string
	DeferredWake         bool
	NoWake               bool
	WakeAt               time.Time
	LookBy               time.Time
	LookByTold           bool
	Priority             string
	QueueAlerted         bool
	FoldCount            int
	ContentTaint         *proto.ContentTaint
}

// Conv is the exported name of relayMsg for the root wiring package.
type Conv = relayMsg

// relayHop is the engine's projection of one relay hop record.
type relayHop struct {
	Hop            int
	At             time.Time
	LastDeliveryID string
	From           string
}

// Hop is the exported alias of relayHop.
type Hop = relayHop

// msgID is the pure delivery identity rule over a projected conversation
// message, identical to the root relayMsgID projection.
func msgID(to string, m relayMsg) string {
	return relayfold.MessageID(to, relayfold.NewIdentity(m.OnceID, m.From, m.Tool, m.State, m.At, m.Text,
		m.Continuation, m.ContinuationDigest))
}

// MsgID is the exported form of msgID for root-side callers and tests.
func MsgID(to string, m Conv) string { return msgID(to, m) }

// relayMsgID is the original name used by the moved copies.
func relayMsgID(to string, m relayMsg) string { return msgID(to, m) }
