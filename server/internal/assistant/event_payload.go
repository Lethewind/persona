package assistant

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	eventFYIBytes         = 2 << 10
	eventExternalBytes    = 3 << 10
	eventRelayBytes       = 4 << 10
	eventA2ABytes         = 4 << 10
	eventSupervisionBytes = 8 << 10
	eventActionBytes      = 16 << 10
	eventPageBytes        = 4 << 10
	eventExcerptBytes     = textfmt.EventExcerptBytes
	expandEventTool       = assistantwire.ExpandEventTool
	eventIDPrefix         = textfmt.EventIDPrefix
	eventIDLen            = len(eventIDPrefix) + 32
)

type systemEventStore interface {
	PutSystemEventPayload(ctx context.Context, machine, session, id string, payload []byte) error
	SystemEventPayloadPage(ctx context.Context, machine, session, id string, offset, limit int) ([]byte, error)
}

type systemEventLaunchStore interface {
	ReserveSystemEventLaunch(ctx context.Context, machine, id string, payload []byte) error
	BindSystemEventLaunch(ctx context.Context, machine, session, id string) error
}

type systemEventLaunchWait struct {
	machine string
	done    chan struct{}
}

type systemEvent struct {
	budget                           int
	key, title, source, status, link string
	payload, excerpt                 string
	excerptBytes                     int // the excerpt's JSON-encoded size limit; 0 is eventExcerptBytes
}

type expandEventInput = assistantwire.ExpandEventInput

type verifiedEventCallerKey struct{}

// budgetSystemEvent retains Manager payloads without transport markers; a failed write leaves the original delivery retryable.
func (s *Service) budgetSystemEvent(ctx context.Context, machine, session string, event systemEvent) (string, error) {
	if len(event.payload) <= event.budget {
		return event.payload, nil
	}
	machine = s.canonical(machine)
	st, ok := s.store().(systemEventStore)
	if !ok || machine == "" || session == "" {
		return "", errors.New("cannot retain system event for this conversation")
	}
	id, summary := textfmt.SummarizeSystemEvent(machine, session, textfmt.NewSystemEvent(event.key, event.title, event.source, event.status, event.link, event.payload, event.excerpt, event.excerptBytes))
	if err := st.PutSystemEventPayload(ctx, machine, session, id, []byte(event.payload)); err != nil {
		s.logf("store system event %s: %v", id, err)
		return "", errors.New("system event could not be retained")
	}
	return summary, nil
}

// startSystemEvent seals a launch spill until a trusted start reply identifies its recipient.
func (s *Service) startSystemEvent(ctx context.Context, machine string, event systemEvent, start func(machine, body string) (proto.Session, error)) (proto.Session, error) {
	if len(event.payload) <= event.budget {
		return start(machine, event.payload)
	}
	if machine == "" {
		machine = s.settings(ctx).MachineID
	}
	machine = s.canonical(machine)
	store, ok := s.store().(systemEventLaunchStore)
	if !ok || machine == "" {
		return proto.Session{}, errors.New("cannot retain system event for the new conversation")
	}
	event.key += "\x00" + randomHex(16)
	id, summary := textfmt.SummarizeSystemEvent(machine, "", textfmt.NewSystemEvent(event.key, event.title, event.source, event.status, event.link, event.payload, event.excerpt, event.excerptBytes))
	if err := store.ReserveSystemEventLaunch(ctx, machine, id, []byte(event.payload)); err != nil {
		s.logf("reserve system event launch %s: %v", id, err)
		return proto.Session{}, errors.New("system event could not be retained")
	}
	wait := systemEventLaunchWait{machine: machine, done: make(chan struct{})}
	s.eventLaunches.Store(id, wait)
	defer func() {
		close(wait.done)
		s.eventLaunches.Delete(id)
	}()

	session, err := start(machine, summary)
	if session.SessionID == "" {
		if err != nil {
			return session, err
		}
		return session, errors.New("the node did not identify the system event recipient")
	}
	if s.canonical(session.MachineID) != machine {
		return session, errors.Join(err, errors.New("system event launch returned a different computer"))
	}
	bindCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if bindErr := store.BindSystemEventLaunch(bindCtx, machine, session.SessionID, id); bindErr != nil {
		s.logf("bind system event launch %s: %v", id, bindErr)
		return session, errors.Join(err, fmt.Errorf("conversation %s started, but its system event is unavailable", session.SessionID))
	}
	return session, err
}

func (s *Service) toolExpandEvent(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	var in expandEventInput
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF || in.Offset < 0 {
		return "", errors.New("expand_event requires an event id and an optional non-negative byte offset")
	}
	id, prefixed := strings.CutPrefix(string(in.ID), eventIDPrefix)
	if !prefixed || len(id) != 32 {
		return "", errors.New("expand_event requires a complete event id")
	}
	if _, err := hex.DecodeString(id); err != nil {
		return "", errors.New("expand_event requires a complete event id")
	}
	unavailable := errors.New("system event is unavailable in this conversation or has expired")
	machine = s.canonical(machine)
	st, ok := s.store().(systemEventStore)
	if !ok || machine == "" || session == "" {
		return "", unavailable
	}
	starting, _ := s.eventLaunches.Load(string(in.ID))
	body, err := st.SystemEventPayloadPage(ctx, machine, session, string(in.ID), in.Offset, eventPageBytes+1)
	if launch, ok := starting.(systemEventLaunchWait); ok && launch.machine == machine && len(body) == 0 && err == nil {
		// A runtime can ask for its first turn's event before assistant.send
		// replies. Wait for its receipt, then repeat the same scoped read.
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
		case <-launch.done:
			body, err = st.SystemEventPayloadPage(ctx, machine, session, string(in.ID), in.Offset, eventPageBytes+1)
		}
	}
	if err != nil {
		s.logf("read system event %s: %v", in.ID, err)
		return "", errors.New("system event could not be read")
	}
	if len(body) == 0 {
		return "", unavailable
	}
	if !utf8.RuneStart(body[0]) {
		return "", errors.New("use the next_offset returned by expand_event")
	}
	text := textfmt.CutBytes(string(body), eventPageBytes)
	var next int
	if len(text) < len(body) {
		next = in.Offset + len(text)
	}
	raw, _ := json.Marshal(struct {
		EventID    string `json:"event_id"`
		Text       string `json:"text"`
		NextOffset int    `json:"next_offset,omitempty"`
	}{string(in.ID), text, next})
	return string(raw), nil
}

func (s *Service) pruneSystemEventPayloads(ctx context.Context) {
	store, ok := s.store().(interface{ PruneSystemEventPayloads(context.Context) error })
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := store.PruneSystemEventPayloads(ctx); err != nil && ctx.Err() == nil {
		s.logf("prune system events: %v", err)
	}
}
