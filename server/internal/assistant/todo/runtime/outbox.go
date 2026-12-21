// Package runtime persists to-do delivery intent and transport receipts.
//
//persona:layer application
package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// Purpose distinguishes deliveries that can share a fact round.
type Purpose struct{ name string }

func BlockerWake() Purpose         { return Purpose{"blockers_unblocked"} }
func UpstreamWake() Purpose        { return Purpose{"todo_ready"} }
func ParentWake() Purpose          { return Purpose{"parent_closeout"} }
func PRMergeWake() Purpose         { return Purpose{"pr_merged"} }
func PREvent() Purpose             { return Purpose{"pr_event"} }
func PRStatusWake() Purpose        { return Purpose{"pr_status_wake"} }
func InboxForwardWake() Purpose    { return Purpose{"inbox_forward_wake"} }
func RestartRecovery() Purpose     { return Purpose{"restart_recovery"} }
func ExternalRunFollowUp() Purpose { return Purpose{"external_run_follow_up"} }

type Key struct {
	todoID  string
	round   string
	purpose Purpose
}

func NewKey(todoID, round string, purpose Purpose) Key {
	return Key{todoID: todoID, round: round, purpose: purpose}
}

func (k Key) TodoID() string   { return k.todoID }
func (k Key) Round() string    { return k.round }
func (k Key) Purpose() Purpose { return k.purpose }

func (k Key) slot() string { return k.purpose.name + "\n" + k.round }

func (k Key) MarshalJSON() ([]byte, error) {
	return json.Marshal([3]string{k.todoID, k.round, k.purpose.name})
}

func (k *Key) UnmarshalJSON(data []byte) error {
	var parts []string
	if err := json.Unmarshal(data, &parts); err != nil {
		return err
	}
	if len(parts) != 3 {
		return fmt.Errorf("to-do delivery key requires a to-do, round and purpose")
	}
	*k = NewKey(parts[0], parts[1], Purpose{parts[2]})
	return nil
}

type State struct{ name string }

func Queued() State     { return State{"queued"} }
func Dispatched() State { return State{"dispatched"} }
func Acked() State      { return State{"acked"} }

type TransportKind struct{ name string }

func Relay() TransportKind  { return TransportKind{"relay"} }
func Worker() TransportKind { return TransportKind{"worker"} }
func Leader() TransportKind { return TransportKind{"leader"} }

type Transport struct{ record transportRecord }

type transportRecord struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Machine string `json:"machine,omitempty"`
	Session string `json:"session,omitempty"`
}

func NewTransport(kind TransportKind, id, machine, session string) Transport {
	return Transport{transportRecord{Kind: kind.name, ID: id, Machine: machine, Session: session}}
}

func (t Transport) Kind() TransportKind { return TransportKind{t.record.Kind} }
func (t Transport) ID() string          { return t.record.ID }
func (t Transport) Machine() string     { return t.record.Machine }
func (t Transport) Session() string     { return t.record.Session }

type Envelope struct{ record envelopeRecord }

type envelopeRecord struct {
	Key       Key             `json:"key"`
	State     string          `json:"state"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Covers    []Key           `json:"covers,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	Attempt   int             `json:"attempt,omitempty"`
	Transport transportRecord `json:"transport,omitzero"`
}

func (r envelopeRecord) sameAttempt(e Envelope) bool {
	return r.Attempt == e.record.Attempt && r.CreatedAt.Equal(e.record.CreatedAt)
}

// Predates reports whether a wait was recorded after this delivery was created.
func (e Envelope) Predates(wait time.Time) bool { return e.record.CreatedAt.Before(wait) }
func (e Envelope) Key() Key                     { return e.record.Key }
func (e Envelope) State() State                 { return State{e.record.State} }
func (e Envelope) Attempt() int                 { return e.record.Attempt }
func (e Envelope) Transport() Transport         { return Transport{e.record.Transport} }
func (e Envelope) Decode(out any) error         { return json.Unmarshal(e.record.Payload, out) }

// Settings is the manager's PostgreSQL settings store. UpdateSetting serializes edits to a row,
// including insertions of a previously missing row.
type Settings interface {
	Setting(context.Context, string, any) (bool, error)
	SettingsPrefix(context.Context, string) (map[string]json.RawMessage, error)
	UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

// Outbox keeps one row per to-do so a concern can atomically reserve the exact PRs and child set
// included in a wake. The envelope's key and coverage survive acknowledgment to deduplicate scans.
type Outbox struct{ settings Settings }

const prefix = "assistant.todo_outbox/"

func NewOutbox(settings Settings) Outbox { return Outbox{settings: settings} }

type deliveries map[string]envelopeRecord

func (d deliveries) find(key Key) (envelopeRecord, bool) {
	if e, ok := d[key.slot()]; ok {
		return e, true
	}
	for _, e := range d {
		if slices.Contains(e.Covers, key) {
			return e, true
		}
	}
	return envelopeRecord{}, false
}

func (o Outbox) Lookup(ctx context.Context, key Key) (Envelope, bool, error) {
	var d deliveries
	if _, err := o.settings.Setting(ctx, prefix+key.todoID, &d); err != nil {
		return Envelope{}, false, err
	}
	e, ok := d.find(key)
	return Envelope{e}, ok, nil
}

func (o Outbox) Enqueue(ctx context.Context, key Key, payload any, covers ...Key) (Envelope, bool, error) {
	entry, err := newDelivery(key, payload, covers)
	if err != nil {
		return Envelope{}, false, err
	}
	var e envelopeRecord
	var inserted bool
	err = o.edit(ctx, key, func(d deliveries) bool {
		e, inserted = d.insert(entry)
		return inserted
	})
	return Envelope{e}, inserted && err == nil, err
}

// PrepareEnqueue makes the outbox setting edit available to a transaction that owns the source transition.
func PrepareEnqueue(key Key, payload any) (string, func(json.RawMessage) (json.RawMessage, error), error) {
	entry, err := newDelivery(key, payload, nil)
	if err != nil {
		return "", nil, err
	}
	return prefix + key.todoID, func(raw json.RawMessage) (json.RawMessage, error) {
		return editDeliveries(raw, func(d deliveries) bool {
			_, inserted := d.insert(entry)
			return inserted
		})
	}, nil
}

func newDelivery(key Key, payload any, covers []Key) (envelopeRecord, error) {
	if key.todoID == "" || key.round == "" || key.purpose.name == "" {
		return envelopeRecord{}, fmt.Errorf("to-do delivery requires a to-do, round and purpose")
	}
	for _, k := range covers {
		if k.todoID != key.todoID || k.round == "" || k.purpose.name == "" {
			return envelopeRecord{}, fmt.Errorf("to-do delivery coverage requires a round and purpose on the same to-do")
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return envelopeRecord{}, err
	}
	return envelopeRecord{Key: key, State: Queued().name, Payload: raw, Covers: covers}, nil
}

func (d deliveries) insert(entry envelopeRecord) (envelopeRecord, bool) {
	if existing, found := d.find(entry.Key); found {
		return existing, false
	}
	entry.CreatedAt = time.Now().UTC()
	d[entry.Key.slot()] = entry
	return entry, true
}

// Dispatch records the attempt before a node RPC or after durable relay admission. The compare on the
// observed attempt fences a stale dispatcher; repeated observations of the same relay are idempotent.
func (o Outbox) Dispatch(ctx context.Context, e Envelope, to Transport) (Envelope, bool, error) {
	if to.ID() == "" || to.Kind().name == "" {
		return Envelope{}, false, fmt.Errorf("to-do delivery requires a transport and identifier")
	}
	var next envelopeRecord
	accepted := false
	err := o.edit(ctx, e.record.Key, func(d deliveries) bool {
		cur, ok := d[e.record.Key.slot()]
		if !ok || cur.State == Acked().name || !cur.sameAttempt(e) {
			return false
		}
		accepted = true
		if cur.State == Dispatched().name && to.record == cur.Transport && to.Kind() == Relay() {
			next = cur
			return false
		}
		cur.State, cur.Transport = Dispatched().name, to.record
		cur.Attempt++
		d[e.record.Key.slot()] = cur
		next = cur
		return true
	})
	return Envelope{next}, accepted && err == nil, err
}

// ReplacePayload records routing progress for the same attempt.
func (o Outbox) ReplacePayload(ctx context.Context, e Envelope, payload any, covers ...Key) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return o.edit(ctx, e.record.Key, func(d deliveries) bool {
		cur, ok := d[e.record.Key.slot()]
		if !ok || cur.State == Acked().name || !cur.sameAttempt(e) {
			return false
		}
		cur.Payload = raw
		for _, key := range covers {
			if key.todoID == cur.Key.todoID && !slices.Contains(cur.Covers, key) {
				cur.Covers = append(cur.Covers, key)
			}
		}
		d[e.record.Key.slot()] = cur
		return true
	})
}

// Ack confirms a specific attempt. A transport receipt observed more than once has the same effect as one.
func (o Outbox) Ack(ctx context.Context, e Envelope) error {
	return o.edit(ctx, e.record.Key, func(d deliveries) bool {
		cur := d[e.record.Key.slot()]
		if cur.State != Dispatched().name || !cur.sameAttempt(e) || cur.Transport != e.record.Transport {
			return false
		}
		cur.State, cur.Payload = Acked().name, nil
		d[e.record.Key.slot()] = cur
		return true
	})
}

// Discard removes an obsolete intent. Only a real delivery leaves an acknowledged receipt behind.
func (o Outbox) Discard(ctx context.Context, e Envelope) error {
	return o.edit(ctx, e.record.Key, func(d deliveries) bool {
		cur, ok := d[e.record.Key.slot()]
		if !ok || cur.State == Acked().name || !cur.sameAttempt(e) {
			return false
		}
		delete(d, e.record.Key.slot())
		return true
	})
}

func (o Outbox) Pending(ctx context.Context) ([]Envelope, error) {
	rows, err := o.settings.SettingsPrefix(ctx, prefix)
	if err != nil {
		return nil, err
	}
	var out []Envelope
	for _, raw := range rows {
		var d deliveries
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		for _, e := range d {
			if e.State != Acked().name {
				out = append(out, Envelope{e})
			}
		}
	}
	slices.SortFunc(out, func(a, b Envelope) int { return a.record.CreatedAt.Compare(b.record.CreatedAt) })
	return out, nil
}

func (o Outbox) edit(ctx context.Context, key Key, change func(deliveries) bool) error {
	_, err := o.settings.UpdateSetting(ctx, prefix+key.todoID, func(raw json.RawMessage) (json.RawMessage, error) {
		return editDeliveries(raw, change)
	})
	return err
}

func editDeliveries(raw json.RawMessage, change func(deliveries) bool) (json.RawMessage, error) {
	var d deliveries
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
	}
	if d == nil {
		d = make(deliveries)
	}
	if !change(d) {
		return nil, nil
	}
	return json.Marshal(d)
}
