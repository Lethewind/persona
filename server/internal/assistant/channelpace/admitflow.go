package channelpace

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
)

// Admission timing bounds. The lost-commit re-read uses a detached context so a
// cancelled request still lets the hub resolve whether the insert committed;
// recovery bounds the whole restore/sweep pass.
const (
	LostCommitRereadTimeout = 2 * time.Second
	RecoverTimeout          = 15 * time.Second
)

// ReservationHandle is the port-safe view of a root thread-binding reservation.
// It carries the queue key plus the same predecessor/completion channels the
// root reservation chains on. Fields are unexported; the root adapter builds the
// handle through NewReservationHandle and reads it back through accessors when
// it reconstructs the root reservation.
type ReservationHandle struct {
	channel           string
	topic             string
	channelGeneration uint64
	prev              chan struct{}
	done              chan struct{}
}

// NewReservationHandle builds a reservation handle.
func NewReservationHandle(channelName, topic string, channelGeneration uint64, prev, done chan struct{}) ReservationHandle {
	return ReservationHandle{
		channel: channelName, topic: topic, channelGeneration: channelGeneration, prev: prev, done: done,
	}
}

// Channel is the channel id.
func (h ReservationHandle) Channel() string { return h.channel }

// Topic is the thread topic id ("" for the main thread).
func (h ReservationHandle) Topic() string { return h.topic }

// ChannelGeneration is the channel generation the queue key belongs to.
func (h ReservationHandle) ChannelGeneration() uint64 { return h.channelGeneration }

// Prev is the predecessor completion signal, or nil for the queue head.
func (h ReservationHandle) Prev() chan struct{} { return h.prev }

// Done is this reservation's completion signal.
func (h ReservationHandle) Done() chan struct{} { return h.done }

// PendingRow is one recovered admission queue row.
type PendingRow struct {
	seq               int64
	channel, topic    string
	channelGeneration uint64
}

// NewPendingRow builds a pending admission row.
func NewPendingRow(seq int64, channelName, topic string, channelGeneration uint64) PendingRow {
	return PendingRow{seq: seq, channel: channelName, topic: topic, channelGeneration: channelGeneration}
}

// Seq is the admission sequence.
func (r PendingRow) Seq() int64 { return r.seq }

// Channel is the channel id.
func (r PendingRow) Channel() string { return r.channel }

// Topic is the thread topic id.
func (r PendingRow) Topic() string { return r.topic }

// ChannelGeneration is the binding channel generation at insert time.
func (r PendingRow) ChannelGeneration() uint64 { return r.channelGeneration }

// Notice is one undelivered admission notice row.
type Notice struct {
	seq              int64
	channel, replyTo string
	text             string
}

// NewNotice builds a notice.
func NewNotice(seq int64, channelName, replyTo, text string) Notice {
	return Notice{seq: seq, channel: channelName, replyTo: replyTo, text: text}
}

// Seq is the notice sequence.
func (n Notice) Seq() int64 { return n.seq }

// Channel is the channel id.
func (n Notice) Channel() string { return n.channel }

// ReplyTo is the provider reply reference.
func (n Notice) ReplyTo() string { return n.replyTo }

// Text is the notice text.
func (n Notice) Text() string { return n.text }

// RereadRow is the channel/message identity read back after a possibly-committed insert.
type RereadRow struct {
	channel, messageID string
}

// NewRereadRow builds a re-read row.
func NewRereadRow(channelName, messageID string) RereadRow {
	return RereadRow{channel: channelName, messageID: messageID}
}

// Channel is the row's channel id.
func (r RereadRow) Channel() string { return r.channel }

// MessageID is the row's message id.
func (r RereadRow) MessageID() string { return r.messageID }

// Ticket is the outcome of Admit. Accepted is false for a duplicate seen receipt
// (the root returns nil, nil). Otherwise Seq and Reservation identify the queued
// admission the root wraps in its unexported channelAdmission.
type Ticket struct {
	seq         int64
	reservation ReservationHandle
	accepted    bool
}

// NewTicket builds an accepted admission ticket.
func NewTicket(seq int64, reservation ReservationHandle) Ticket {
	return Ticket{seq: seq, reservation: reservation, accepted: true}
}

// Accepted reports whether a new admission was queued.
func (t Ticket) Accepted() bool { return t.accepted }

// Seq is the inserted admission sequence.
func (t Ticket) Seq() int64 { return t.seq }

// Reservation is the queue reservation to deliver under.
func (t Ticket) Reservation() ReservationHandle { return t.reservation }

// AdmitHost is the root surface Admit orchestrates against. Every method is
// implemented by the root channels_admission adapter, which owns the lock, the
// store assertion, db row mapping, JSON payload and the map[string]any state
// settings; this package never names those types.
type AdmitHost interface {
	// Admit loads recovered pending rows under the same book lock before inserting.
	PendingHost
	// Prepare runs the pre-lock readability check and resolves the channel view.
	Prepare(ctx context.Context, id string) (channel.View, error)
	// Lock/Unlock bracket the whole locked admission phase.
	Lock()
	Unlock()
	// EnsureStateLoaded loads channel state under the book lock and reports the
	// root "channels unread" failure when it is unavailable.
	EnsureStateLoaded(ctx context.Context) error
	// SeenIDs returns the per-channel seen receipt window.
	SeenIDs(id string) []string
	// HasAdmission reports a durable row for the channel/message pair.
	HasAdmission(ctx context.Context, id, messageID string) (bool, error)
	// ResolveBinding selects the thread route and applies any legacy topic prefs,
	// retaining the resulting prefs for the insert settings and commit.
	ResolveBinding(ctx context.Context, id string, m channel.Message, v channel.View) (Binding, error)
	// Insert marshals the root payload, builds the state/prefs settings, reserves
	// the route and inserts the admission. It returns the sequence and reservation
	// handle; the adapter retains the built state/prefs until Commit.
	Insert(ctx context.Context, id string, m channel.Message, action string, nextSeen []string, b Binding) (seq int64, reservation ReservationHandle, err error)
	// Reread reads the inserted row after a lost-response insert.
	Reread(ctx context.Context, seq int64) (RereadRow, error)
	// Abort rolls the reservation back and clears the load flags after a failed insert.
	Abort(reservation ReservationHandle)
	// Commit publishes the retained state/prefs and records the active sequence.
	Commit(seq int64)
}

// PendingHost is the root surface LoadPending iterates.
type PendingHost interface {
	AdmissionsLoaded() bool
	PendingRows(ctx context.Context) ([]PendingRow, error)
	AdmissionActive(seq int64) bool
	LaunchPending(row PendingRow)
	MarkAdmissionsLoaded()
}

// NoticeHost is the root surface SweepNotices iterates.
type NoticeHost interface {
	SweepTryLock() bool
	SweepUnlock()
	NoticeRows(ctx context.Context) ([]Notice, error)
	SendNotice(ctx context.Context, n Notice) error
	Logf(format string, args ...any)
}

// RecoveryHost combines the locked pending load with notice sweeping for Recover.
type RecoveryHost interface {
	Lock()
	Unlock()
	PendingHost
	NoticeHost
}

// Admit runs the admitChannelMessage sequence in its original order. The root host
// owns every lock/DB/JSON/map concern; this function owns the decisions and the
// lost-commit re-read. A duplicate seen receipt yields a zero Ticket with
// Accepted()==false and no error.
func Admit(ctx context.Context, h AdmitHost, id string, m channel.Message, action string) (Ticket, error) {
	v, err := h.Prepare(ctx, id)
	if err != nil {
		return Ticket{}, err
	}
	h.Lock()
	defer h.Unlock()
	if err := LoadPending(ctx, h); err != nil {
		return Ticket{}, err
	}
	if err := h.EnsureStateLoaded(ctx); err != nil {
		return Ticket{}, err
	}
	next, duplicate := RememberSeen(h.SeenIDs(id), m.ID, SeenKeep)
	if duplicate {
		return Ticket{}, nil
	}
	if exists, err := h.HasAdmission(ctx, id, m.ID); err != nil || exists {
		return Ticket{}, err
	}
	binding, err := h.ResolveBinding(ctx, id, m, v)
	if err != nil {
		return Ticket{}, err
	}
	seq, reservation, err := h.Insert(ctx, id, m, action, next, binding)
	if InsertMayHaveCommitted(err, seq) {
		// A disconnected writer may have committed before losing the response.
		check, cancel := context.WithTimeout(context.WithoutCancel(ctx), LostCommitRereadTimeout)
		row, readErr := h.Reread(check, seq)
		cancel()
		if LostCommitRereadAcceptable(readErr, row.Channel(), row.MessageID(), id, m.ID) {
			err = nil
		}
	}
	if err != nil || seq == 0 {
		h.Abort(reservation)
		return Ticket{}, err
	}
	h.Commit(seq)
	return NewTicket(seq, reservation), nil
}

// LoadPending loads recovered admissions once per book, launching each row that is
// not already active. It runs with the book lock held.
func LoadPending(ctx context.Context, h PendingHost) error {
	if h.AdmissionsLoaded() {
		return nil
	}
	rows, err := h.PendingRows(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if h.AdmissionActive(row.Seq()) {
			continue
		}
		h.LaunchPending(row)
	}
	h.MarkAdmissionsLoaded()
	return nil
}

// Recover restores pending admissions and then sweeps undelivered notices. It
// bounds the whole pass and mirrors the root recoverChannelAdmissions ordering.
func Recover(ctx context.Context, h RecoveryHost) {
	ctx, cancel := context.WithTimeout(ctx, RecoverTimeout)
	defer cancel()
	h.Lock()
	err := LoadPending(ctx, h)
	h.Unlock()
	if err != nil {
		h.Logf("channels: restore admissions: %v", err)
	}
	SweepNotices(ctx, h)
}

// SweepNotices sends every pending admission notice once, logging per-notice
// failures. The root supplies the non-blocking sweep lock so concurrent sweeps do
// not overlap.
func SweepNotices(ctx context.Context, h NoticeHost) {
	if !h.SweepTryLock() {
		return
	}
	defer h.SweepUnlock()
	notices, err := h.NoticeRows(ctx)
	if err != nil {
		h.Logf("channels: load admission notices: %v", err)
		return
	}
	for _, notice := range notices {
		if err := h.SendNotice(ctx, notice); err != nil {
			h.Logf("channels: send admission notice %d: %v", notice.Seq(), err)
		}
	}
}
