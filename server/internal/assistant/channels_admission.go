package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"maps"
)

type channelAdmissionStore interface {
	Store
	HasChannelAdmission(context.Context, string, string) (bool, error)
	InsertChannelAdmission(context.Context, db.ChannelAdmission, map[string]any) (int64, error)
	PendingChannelAdmissions(context.Context) ([]db.ChannelAdmissionRef, error)
	ChannelAdmission(context.Context, int64) (db.ChannelAdmission, error)
	UpdateChannelAdmission(context.Context, db.ChannelAdmission, map[string]any, map[string]int64) (bool, error)
	CancelChannelAdmissions(context.Context, string, map[string]any) error
	ChannelAdmissionNotices(context.Context) ([]db.ChannelAdmissionNotice, error)
	ClearChannelAdmissionNotice(context.Context, int64) error
}

var errChannelAdmissionChanged = errors.New("the channel admission changed")

type channelAdmissionPayload struct {
	Message channel.Message
	Action  string
}
type channelAdmission struct {
	store       channelAdmissionStore
	seq         int64
	reservation threadBindingReservation
}

var _ channelpace.AdmissionBook = channelPorts{}
var _ channelpace.AdmitHost = (*admissionHost)(nil)
var _ channelpace.PendingHost = (*admissionHost)(nil)
var _ channelpace.NoticeHost = (*admissionHost)(nil)
var _ channelpace.RecoveryHost = (*admissionHost)(nil)

// admissionHost is the root adapter for the channelpace admission orchestration.
// It owns the store assertion, db row mapping, the JSON payload and the
// map[string]any state/prefs settings; channelpace owns the decisions and order.
// The per-call prefs/state fields carry the build phase across Insert and Commit
// while the book lock is held for the whole admission.
type admissionHost struct {
	channelPorts
	st    channelAdmissionStore
	prefs map[string]*channelPrefs
	state channelsState
}

// admitChannelMessage commits the receipt, queue payload and any changed aliases
// together. The orchestration lives in channelpace.Admit; this shell only maps the
// accepted ticket back to the root admission shape the white-box tests and run use.
func (s *Service) admitChannelMessage(ctx context.Context, id string, m channel.Message, action string) (*channelAdmission, error) {
	st, ok := s.store().(channelAdmissionStore)
	if !ok {
		return nil, errChannelsUnread
	}
	ticket, err := channelpace.Admit(ctx, &admissionHost{channelPorts: channelPorts{s: s}, st: st}, id, m, action)
	if err != nil || !ticket.Accepted() {
		return nil, err
	}
	r := ticket.Reservation()
	return &channelAdmission{
		store: st,
		seq:   ticket.Seq(),
		reservation: threadBindingReservation{
			key:  threadBindingQueueKey{channel: r.Channel(), topic: channelTopicID(r.Topic()), channelGeneration: r.ChannelGeneration()},
			prev: r.Prev(),
			done: r.Done(),
		},
	}, nil
}
func (h *admissionHost) Prepare(ctx context.Context, id string) (channel.View, error) {
	if err := h.s.ensureSettingsReadable(ctx); err != nil {
		return channel.View{}, err
	}
	v, _, err := h.s.pluginChannelNow(ctx, id)
	return v, err
}
func (h *admissionHost) EnsureStateLoaded(ctx context.Context) error {
	h.s.loadChannelStateLocked(ctx)
	if !h.s.chans.stLoaded {
		return errChannelsUnread
	}
	return nil
}
func (h *admissionHost) SeenIDs(id string) []string { return h.s.chans.st.Seen[id] }
func (h *admissionHost) HasAdmission(ctx context.Context, id, messageID string) (bool, error) {
	return h.st.HasChannelAdmission(ctx, id, messageID)
}
func (h *admissionHost) ResolveBinding(ctx context.Context, id string, m channel.Message, v channel.View) (channelpace.Binding, error) {
	c := &h.s.chans
	var prefs map[string]*channelPrefs
	binding, err := h.s.resolveThreadBindingLocked(ctx, id, m, v, func(id string, next channelPrefs) error {
		prefs = c.prefsWith(id, next)
		return nil
	})
	if err != nil {
		return channelpace.Binding{}, err
	}
	if binding.isThread() && prefs == nil {
		// The generated identity must survive even when no new alias was added.
		if p := c.prefsForUpdate(id); p.legacyTopics {
			prefs = c.prefsWith(id, p)
		}
	}
	h.prefs = prefs
	return channelpace.NewBinding(binding.channel, string(binding.topic), binding.channelGeneration, binding.generation, binding.idleTTL), nil
}
func (h *admissionHost) Insert(ctx context.Context, id string, m channel.Message, action string, nextSeen []string, b channelpace.Binding) (int64, channelpace.ReservationHandle, error) {
	c := &h.s.chans
	payload, err := json.Marshal(channelAdmissionPayload{Message: m, Action: action})
	if err != nil {
		return 0, channelpace.ReservationHandle{}, err
	}
	state := c.st
	state.Seen = maps.Clone(state.Seen)
	state.Seen[id] = nextSeen
	h.state = state
	settings := map[string]any{channelsStateKey: state}
	if h.prefs != nil {
		settings[channelsKey] = h.prefs
	}
	ref := threadBindingRef{
		channel:           id,
		topic:             channelTopicID(b.Topic()),
		channelGeneration: b.ChannelGeneration(),
		generation:        b.Generation(),
		idleTTL:           b.IdleTTL(),
	}
	reservation := c.bindings.reserve(ref)
	seq, err := h.st.InsertChannelAdmission(ctx, db.ChannelAdmission{
		ChannelAdmissionRef: db.ChannelAdmissionRef{Channel: id, Topic: b.Topic()},
		MessageID:           m.ID, Generation: b.Generation(), IdleTTL: b.IdleTTL(), Payload: payload,
	}, settings)
	return seq, channelpace.NewReservationHandle(id, b.Topic(), b.ChannelGeneration(), reservation.prev, reservation.done), err
}
func (h *admissionHost) Reread(ctx context.Context, seq int64) (channelpace.RereadRow, error) {
	row, err := h.st.ChannelAdmission(ctx, seq)
	return channelpace.NewRereadRow(row.Channel, row.MessageID), err
}
func (h *admissionHost) Abort(r channelpace.ReservationHandle) {
	// A marshal failure returns before reserve, so the handle has no done channel.
	if r.Done() == nil {
		return
	}
	c := &h.s.chans
	c.bindings.rollback(threadBindingReservation{
		key:  threadBindingQueueKey{channel: r.Channel(), topic: channelTopicID(r.Topic()), channelGeneration: r.ChannelGeneration()},
		prev: r.Prev(),
		done: r.Done(),
	})
	// The connection can drop after COMMIT. Re-read the queue and preferences
	// before another admission can overtake a receipt whose reply was lost.
	c.admissionsLoaded = false
	c.loaded = false
}
func (h *admissionHost) Commit(seq int64) {
	c := &h.s.chans
	if h.prefs != nil {
		c.prefs = h.prefs
	}
	c.st = h.state
	c.admissions[seq] = struct{}{}
}
func (h *admissionHost) AdmissionsLoaded() bool { return h.s.chans.admissionsLoaded }
func (h *admissionHost) PendingRows(ctx context.Context) ([]channelpace.PendingRow, error) {
	c := &h.s.chans
	rows, err := h.st.PendingChannelAdmissions(ctx)
	if err != nil {
		return nil, err
	}
	if c.admissions == nil {
		c.admissions = make(map[int64]struct{})
	}
	out := make([]channelpace.PendingRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, channelpace.NewPendingRow(row.Seq, row.Channel, row.Topic, c.bindings.generation(row.Channel)))
	}
	return out, nil
}
func (h *admissionHost) AdmissionActive(seq int64) bool {
	_, active := h.s.chans.admissions[seq]
	return active
}
func (h *admissionHost) LaunchPending(row channelpace.PendingRow) {
	c := &h.s.chans
	ref := threadBindingRef{channel: row.Channel(), topic: channelTopicID(row.Topic()), channelGeneration: row.ChannelGeneration()}
	a := channelAdmission{store: h.st, seq: row.Seq(), reservation: c.bindings.reserve(ref)}
	c.admissions[row.Seq()] = struct{}{}
	go a.run(h.s)
}
func (h *admissionHost) MarkAdmissionsLoaded() { h.s.chans.admissionsLoaded = true }
func (s *Service) recoverChannelAdmissions(ctx context.Context) {
	st, ok := s.store().(channelAdmissionStore)
	if !ok {
		return
	}
	channelpace.Recover(ctx, &admissionHost{channelPorts: channelPorts{s: s}, st: st})
}
func (a channelAdmission) run(s *Service) {
	ctx := s.runCtx()
	c := &s.chans
	defer func() {
		c.mu.Lock()
		delete(c.admissions, a.seq)
		c.bindings.release(a.reservation)
		c.mu.Unlock()
	}()
	delivery := channelDelivery{store: a.store, sequence: a.seq, key: a.reservation.key}
	loop := channelpace.NewDeliveryLoop()
	loop.Run(ctx, a.reservation.prev,
		func(ctx context.Context) error { return s.deliverChannelAdmission(ctx, &delivery) },
		func(err error) bool { return errors.Is(err, errChannelAdmissionChanged) },
		func(err error) { s.logf("channels: deliver admission %d: %v", a.seq, err) },
	)
}
func (s *Service) sweepChannelAdmissionNotices(ctx context.Context, st channelAdmissionStore) {
	channelpace.SweepNotices(ctx, &admissionHost{channelPorts: channelPorts{s: s}, st: st})
}
func (h *admissionHost) SweepTryLock() bool { return h.s.chans.noticeSweep.TryLock() }
func (h *admissionHost) SweepUnlock()       { h.s.chans.noticeSweep.Unlock() }
func (h *admissionHost) NoticeRows(ctx context.Context) ([]channelpace.Notice, error) {
	rows, err := h.st.ChannelAdmissionNotices(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]channelpace.Notice, 0, len(rows))
	for _, n := range rows {
		out = append(out, channelpace.NewNotice(n.Seq, n.Channel, n.ReplyTo, n.Text))
	}
	return out, nil
}
func (h *admissionHost) SendNotice(ctx context.Context, n channelpace.Notice) error {
	return h.s.sendChannelAdmissionNotice(ctx, h.st, db.ChannelAdmissionNotice{
		Seq: n.Seq(), Channel: n.Channel(), ReplyTo: n.ReplyTo(), Text: n.Text(),
	})
}
func (s *Service) sendChannelAdmissionNotice(ctx context.Context, st channelAdmissionStore, notice db.ChannelAdmissionNotice) error {
	if err := s.channelSend(ctx, notice.Channel, fmt.Sprintf("admission:%d", notice.Seq), notice.Text, channel.OutNote, notice.ReplyTo); err != nil {
		return err
	}
	return st.ClearChannelAdmissionNotice(ctx, notice.Seq)
}
func channelFailureNotice(lang i18n.Lang, err error) string {
	return i18n.T(lang, "assistant-channels_plugin.not_sent", i18n.Args{"error": clip(oneLine(err.Error()), 200)})
}

// threadBindingIndex owns in-memory queue tails and account generations. The channels book lock protects both.
type threadBindingIndex struct {
	generations map[string]uint64
	pending     map[threadBindingQueueKey]chan struct{}
}

func (i *threadBindingIndex) generation(id string) uint64 { return i.generations[id] }
func (i *threadBindingIndex) invalidate(id string) {
	if i.generations == nil {
		i.generations = make(map[string]uint64)
	}
	i.generations[id]++
}

type threadBindingQueueKey struct {
	channel           string
	topic             channelTopicID
	channelGeneration uint64
}

func (c *channelsBook) topicQueued(channel string, topic channelTopicID) bool {
	key := threadBindingQueueKey{channel: channel, topic: topic, channelGeneration: c.bindings.generation(channel)}
	return c.bindings.pending[key] != nil
}

type threadBindingReservation struct {
	key        threadBindingQueueKey
	prev, done chan struct{}
}

func (i *threadBindingIndex) reserve(r threadBindingRef) threadBindingReservation {
	if i.pending == nil {
		i.pending = make(map[threadBindingQueueKey]chan struct{})
	}
	key := threadBindingQueueKey{channel: r.channel, topic: r.topic, channelGeneration: r.channelGeneration}
	q := threadBindingReservation{key: key, prev: i.pending[key], done: make(chan struct{})}
	i.pending[key] = q.done
	return q
}

// rollback runs under the book lock before a later reservation can join this one.
func (i *threadBindingIndex) rollback(q threadBindingReservation) {
	if q.prev == nil {
		delete(i.pending, q.key)
	} else {
		i.pending[q.key] = q.prev
	}
}
func (i *threadBindingIndex) release(q threadBindingReservation) {
	if i.pending[q.key] == q.done {
		delete(i.pending, q.key)
	}
	close(q.done)
}
