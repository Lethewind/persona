package inboxreconcile_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// handoffFakeDevices is the narrow slice of ports.Devices HandoffView reads. The embedded nil
// interface keeps the large port satisfying the interface; only List/Summary/Session are called.
type handoffFakeDevices struct {
	ports.Devices
	summaries []devices.Summary
	// current is the node's current unified row per machine/session, as Session returns it.
	current map[string]map[string]proto.Session
}

func (f *handoffFakeDevices) List() []devices.Summary { return f.summaries }

func (f *handoffFakeDevices) Summary(id string) (devices.Summary, bool) {
	for _, s := range f.summaries {
		if s.ID == id {
			return s, true
		}
	}
	return devices.Summary{}, false
}

func (f *handoffFakeDevices) Session(machine, session string) (proto.Session, bool) {
	if m := f.current[machine]; m != nil {
		if r, ok := m[session]; ok {
			return r, true
		}
	}
	return proto.Session{}, false
}

// handoffRecordingSink records the two port writes Targets makes. It is the test double for the
// composition root's inboxofferadapt.Handoff, proving reconcile depends only on the narrow port.
type handoffRecordingSink struct {
	resume    bool
	computers []handoffComputer
}

type handoffComputer struct {
	name     string
	online   bool
	sessions []proto.Session
}

func (s *handoffRecordingSink) AllowResumableConversations() { s.resume = true }

func (s *handoffRecordingSink) Computer(name string, online bool, sessions []proto.Session) {
	s.computers = append(s.computers, handoffComputer{name: name, online: online, sessions: slices.Clone(sessions)})
}

func (s *handoffRecordingSink) ids() []string {
	var out []string
	for _, c := range s.computers {
		for _, row := range c.sessions {
			out = append(out, row.SessionID)
		}
	}
	return out
}

type handoffEnv struct {
	devs         *handoffFakeDevices
	archived     map[string]string
	archiveKnown bool
	guests       map[string]bool
	guestErr     error
	excluded     func(*proto.Session) bool
	hidden       func(string, proto.Session) bool
}

func newHandoffEnv() *handoffEnv {
	return &handoffEnv{
		devs:         &handoffFakeDevices{current: map[string]map[string]proto.Session{}},
		archived:     map[string]string{},
		archiveKnown: true,
		guests:       map[string]bool{},
		excluded:     func(*proto.Session) bool { return false },
		hidden:       func(string, proto.Session) bool { return false },
	}
}

func (e *handoffEnv) view() inboxreconcile.HandoffView {
	return inboxreconcile.NewHandoffView(e.devs, func() (map[string]string, bool) {
		return e.archived, e.archiveKnown
	}, func(_ context.Context, machine, session string) ([]string, bool, error) {
		return nil, e.guests[machine+"/"+session], e.guestErr
	}, func(string) func(*proto.Session) bool { return e.excluded })
}

func (e *handoffEnv) isGuest(_ context.Context, machine, session string) bool {
	return e.guests[machine+"/"+session]
}

func (e *handoffEnv) sameMachine(a, b string) bool { return a == b }

// addRow installs a row both as the listed row and as the node's current unified row.
func (e *handoffEnv) addRow(machine string, row proto.Session) proto.Session {
	row.MachineID = machine
	if e.devs.current[machine] == nil {
		e.devs.current[machine] = map[string]proto.Session{}
	}
	e.devs.current[machine][row.SessionID] = row
	return row
}

func handoffAssistantRow(id string, mutate func(*proto.Session)) proto.Session {
	r := proto.Session{MachineID: "m1", SessionID: id, Title: "Title " + id, Assistant: true, Status: proto.StatusIdle}
	if mutate != nil {
		mutate(&r)
	}
	return r
}

// TestTargetsPickerVsLegacyContrast runs one rich fleet through both selector modes and checks the
// visibility contrast, the picker-only unavailable reasons, the resume flag and the computer write.
func TestTargetsPickerVsLegacyContrast(t *testing.T) {
	e := newHandoffEnv()
	e.devs.summaries = []devices.Summary{{ID: "m1", Name: "Studio", Online: true, Reachable: true}}

	rows := []proto.Session{
		e.addRow("m1", handoffAssistantRow("healthy", nil)),
		e.addRow("m1", handoffAssistantRow("archived", nil)),
		e.addRow("m1", handoffAssistantRow("guest", nil)),
		e.addRow("m1", handoffAssistantRow("stopped", func(r *proto.Session) { r.TurnErrorKind = proto.TurnErrorStopped })),
		e.addRow("m1", handoffAssistantRow("readonly", func(r *proto.Session) { r.ReadOnlyReason = "agent_read_only" })),
		e.addRow("m1", handoffAssistantRow("current", nil)),
		e.addRow("m1", proto.Session{MachineID: "m1", SessionID: "hidden-agent", Title: "Hidden", Status: proto.StatusIdle}),
		e.addRow("m1", proto.Session{MachineID: "m1", SessionID: "plain-agent", Title: "Agent", Status: proto.StatusIdle}),
		e.addRow("m1", proto.Session{MachineID: "m1", SessionID: "placeholder-agent", Title: "Placeholder", LogicalPlaceholder: true}),
	}
	e.archived["archived"] = "1"
	e.guests["m1/guest"] = true
	e.hidden = func(_ string, row proto.Session) bool { return row.SessionID == "hidden-agent" }

	exclude := &assistantwire.SessionRef{MachineID: "m1", SessionID: "current"}
	run := func(picker bool) (*handoffRecordingSink, inboxreconcile.UnavailableChats) {
		sink := &handoffRecordingSink{}
		// A fresh slice per run: DeleteFunc compacts the backing array in place.
		listed := func(string) []proto.Session { return slices.Clone(rows) }
		unavailable := e.view().Targets(context.Background(), sink, exclude, picker, e.sameMachine, e.hidden, e.isGuest, listed)
		return sink, unavailable
	}

	legacySink, legacyUnavailable := run(false)
	if legacySink.resume {
		t.Fatal("legacy selector must not enable resumable conversations")
	}
	if got, want := legacySink.ids(), []string{
		"healthy", "stopped", "readonly", "hidden-agent", "plain-agent", "placeholder-agent",
	}; !slices.Equal(got, want) {
		t.Fatalf("legacy visible ids=%v, want %v", got, want)
	}
	if len(legacyUnavailable) != 0 {
		t.Fatalf("legacy selector must not report unavailable reasons, got %+v", legacyUnavailable)
	}
	if len(legacySink.computers) != 1 {
		t.Fatalf("legacy computers=%d, want 1", len(legacySink.computers))
	}
	if c := legacySink.computers[0]; c.name != "Studio" || !c.online {
		t.Fatalf("legacy computer write=%+v, want Studio/online", c)
	}

	pickerSink, pickerUnavailable := run(true)
	if !pickerSink.resume {
		t.Fatal("picker selector must enable resumable conversations")
	}
	if got, want := pickerSink.ids(), []string{"healthy", "plain-agent"}; !slices.Equal(got, want) {
		t.Fatalf("picker visible ids=%v, want %v", got, want)
	}
	wantReasons := []struct{ id, reason string }{
		{"archived", "archived"},
		{"stopped", "stopped"},
		{"readonly", "read_only"},
	}
	if len(pickerUnavailable) != len(wantReasons) {
		t.Fatalf("picker unavailable=%+v, want %+v", pickerUnavailable, wantReasons)
	}
	for i, want := range wantReasons {
		got := pickerUnavailable[i]
		if got.SessionID != want.id || got.Reason != want.reason || got.MachineID != "m1" {
			t.Fatalf("unavailable[%d]=%+v, want id=%s reason=%s machine=m1", i, got, want.id, want.reason)
		}
	}
	// Guest and the current processing session are hidden without an unavailable reason.
	for _, u := range pickerUnavailable {
		if u.SessionID == "guest" || u.SessionID == "current" {
			t.Fatalf("guest/current must not carry an unavailable reason: %+v", u)
		}
	}
}

// TestTargetsDeviceAndArchiveGates covers offline skip, unreachable refusal, the unknown-archive
// fail closed gate and the nil-devices short circuit in both selector modes.
func TestTargetsDeviceAndArchiveGates(t *testing.T) {
	t.Run("offline device is skipped entirely", func(t *testing.T) {
		e := newHandoffEnv()
		e.devs.summaries = []devices.Summary{{ID: "off", Name: "Off", Online: false, Reachable: true}}
		e.addRow("off", handoffAssistantRow("healthy", nil))
		sink := &handoffRecordingSink{}
		unavailable := e.view().Targets(context.Background(), sink, nil, true, e.sameMachine, e.hidden, e.isGuest,
			func(string) []proto.Session { return []proto.Session{e.devs.current["off"]["healthy"]} })
		if !sink.resume {
			t.Fatal("picker still marks resume before the device loop")
		}
		if len(sink.computers) != 0 {
			t.Fatalf("offline device must not be written, got %+v", sink.computers)
		}
		if len(unavailable) != 0 {
			t.Fatalf("offline device unavailable=%+v", unavailable)
		}
	})

	t.Run("unreachable device drops assistant conversations", func(t *testing.T) {
		e := newHandoffEnv()
		e.devs.summaries = []devices.Summary{{ID: "m2", Online: true, Reachable: false}}
		row := e.addRow("m2", handoffAssistantRow("healthy", nil))
		for _, picker := range []bool{false, true} {
			sink := &handoffRecordingSink{}
			unavailable := e.view().Targets(context.Background(), sink, nil, picker, e.sameMachine, e.hidden, e.isGuest,
				func(string) []proto.Session { return []proto.Session{row} })
			if len(sink.computers) != 1 || len(sink.computers[0].sessions) != 0 {
				t.Fatalf("picker=%v computers=%+v, want one empty computer", picker, sink.computers)
			}
			if len(unavailable) != 0 {
				t.Fatalf("picker=%v unreachable must not synthesize reasons: %+v", picker, unavailable)
			}
		}
	})

	t.Run("archive set unknown fails closed", func(t *testing.T) {
		e := newHandoffEnv()
		e.archiveKnown = false
		e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
		row := e.addRow("m1", handoffAssistantRow("healthy", nil))
		sink := &handoffRecordingSink{}
		unavailable := e.view().Targets(context.Background(), sink, nil, true, e.sameMachine, e.hidden, e.isGuest,
			func(string) []proto.Session { return []proto.Session{row} })
		if got := sink.ids(); len(got) != 0 {
			t.Fatalf("unknown archive must drop assistant rows, got %v", got)
		}
		if len(unavailable) != 0 {
			t.Fatalf("unknown archive must not produce reasons, got %+v", unavailable)
		}
	})

	t.Run("nil devices returns before touching sink", func(t *testing.T) {
		e := newHandoffEnv()
		v := inboxreconcile.NewHandoffView(nil, func() (map[string]string, bool) { return nil, true },
			func(context.Context, string, string) ([]string, bool, error) { return nil, false, nil },
			func(string) func(*proto.Session) bool { return func(*proto.Session) bool { return false } })
		sink := &handoffRecordingSink{}
		unavailable := v.Targets(context.Background(), sink, nil, true, e.sameMachine, e.hidden, e.isGuest,
			func(string) []proto.Session { return nil })
		if sink.resume || len(sink.computers) != 0 || unavailable != nil {
			t.Fatalf("nil devices must be a quiet empty result: resume=%v computers=%d unavailable=%v",
				sink.resume, len(sink.computers), unavailable)
		}
	})
}

// TestTargetsExcludedCallbackRemovesRow verifies the per-machine exclusion matcher (main session,
// background supervisor, spaces, model calls) removes a row in both selector modes.
func TestTargetsExcludedCallbackRemovesRow(t *testing.T) {
	for _, picker := range []bool{false, true} {
		e := newHandoffEnv()
		e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
		kept := e.addRow("m1", handoffAssistantRow("kept", nil))
		banned := e.addRow("m1", handoffAssistantRow("banned", nil))
		e.excluded = func(r *proto.Session) bool { return r.SessionID == "banned" }
		sink := &handoffRecordingSink{}
		rows := []proto.Session{kept, banned}
		e.view().Targets(context.Background(), sink, nil, picker, e.sameMachine, e.hidden, e.isGuest,
			func(string) []proto.Session { return slices.Clone(rows) })
		if got, want := sink.ids(), []string{"kept"}; !slices.Equal(got, want) {
			t.Fatalf("picker=%v excluded ids=%v, want %v", picker, got, want)
		}
	}
}

func assertHandoffKey(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected i18n key %q, got nil", want)
	}
	var msg *i18n.Message
	if !errors.As(err, &msg) {
		t.Fatalf("error %T (%v) is not *i18n.Message", err, err)
	}
	if msg.Key != want {
		t.Fatalf("i18n key=%q, want %q", msg.Key, want)
	}
}

// TestDestinationRecheckBeforeDelivery covers the pre-delivery re-verification: device reachability,
// the fresh decorated row, assistant/archive/exclusion gates and the mapped unavailable reason.
func TestDestinationRecheckBeforeDelivery(t *testing.T) {
	const missing = "http-status.not_found"

	t.Run("delivers the fresh decorated row", func(t *testing.T) {
		e := newHandoffEnv()
		e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
		fresh := e.addRow("m1", handoffAssistantRow("ok", nil))
		v := e.view()
		// The stale argument must be replaced by the decorated current row.
		stale := handoffAssistantRow("ok", func(r *proto.Session) { r.Status = proto.StatusOffline })
		got, err := v.Destination(context.Background(), assistantwire.SessionRef{MachineID: "m1", SessionID: "ok"}, stale,
			func(string, string) (proto.Session, bool) { return fresh, true }, func(proto.Session) bool { return true })
		if err != nil {
			t.Fatalf("Destination: %v", err)
		}
		if got.SessionID != "ok" || got.Status != proto.StatusIdle {
			t.Fatalf("Destination returned stale row %+v, want fresh idle row", got)
		}
	})

	cases := []struct {
		name           string
		ref            assistantwire.SessionRef
		device         *devices.Summary
		archiveUnknown bool
		archived       map[string]string
		guests         map[string]bool
		excluded       func(*proto.Session) bool
		decorated      func(string, string) (proto.Session, bool)
		wantKey        string
	}{
		{
			name:    "machine unknown",
			ref:     assistantwire.SessionRef{MachineID: "ghost", SessionID: "x"},
			device:  nil,
			wantKey: missing,
		},
		{
			name:    "machine offline",
			ref:     assistantwire.SessionRef{MachineID: "m1", SessionID: "x"},
			device:  &devices.Summary{ID: "m1", Online: false, Reachable: true},
			wantKey: missing,
		},
		{
			name:    "machine unreachable",
			ref:     assistantwire.SessionRef{MachineID: "m1", SessionID: "x"},
			device:  &devices.Summary{ID: "m1", Online: true, Reachable: false},
			wantKey: missing,
		},
		{
			name:   "decorated row vanished",
			ref:    assistantwire.SessionRef{MachineID: "m1", SessionID: "gone"},
			device: &devices.Summary{ID: "m1", Online: true, Reachable: true},
			decorated: func(string, string) (proto.Session, bool) {
				return proto.Session{}, false
			},
			wantKey: missing,
		},
		{
			name:   "decorated row is not an assistant conversation",
			ref:    assistantwire.SessionRef{MachineID: "m1", SessionID: "agent"},
			device: &devices.Summary{ID: "m1", Online: true, Reachable: true},
			decorated: func(_ string, sid string) (proto.Session, bool) {
				return proto.Session{MachineID: "m1", SessionID: sid}, true
			},
			wantKey: missing,
		},
		{
			name:           "archive set unknown",
			ref:            assistantwire.SessionRef{MachineID: "m1", SessionID: "x"},
			device:         &devices.Summary{ID: "m1", Online: true, Reachable: true},
			archiveUnknown: true,
			decorated: func(_ string, sid string) (proto.Session, bool) {
				return handoffAssistantRow(sid, nil), true
			},
			wantKey: missing,
		},
		{
			name:     "excluded by matcher",
			ref:      assistantwire.SessionRef{MachineID: "m1", SessionID: "banned"},
			device:   &devices.Summary{ID: "m1", Online: true, Reachable: true},
			excluded: func(r *proto.Session) bool { return r.SessionID == "banned" },
			decorated: func(_ string, sid string) (proto.Session, bool) {
				return handoffAssistantRow(sid, nil), true
			},
			wantKey: missing,
		},
		{
			name:     "freshly archived",
			ref:      assistantwire.SessionRef{MachineID: "m1", SessionID: "arc"},
			device:   &devices.Summary{ID: "m1", Online: true, Reachable: true},
			archived: map[string]string{"arc": "1"},
			decorated: func(_ string, sid string) (proto.Session, bool) {
				return handoffAssistantRow(sid, nil), true
			},
			wantKey: "assistant-inbox_handoff.archived",
		},
		{
			name:   "freshly stopped",
			ref:    assistantwire.SessionRef{MachineID: "m1", SessionID: "stopped"},
			device: &devices.Summary{ID: "m1", Online: true, Reachable: true},
			decorated: func(_ string, sid string) (proto.Session, bool) {
				return handoffAssistantRow(sid, func(r *proto.Session) { r.TurnErrorKind = proto.TurnErrorStopped }), true
			},
			wantKey: "assistant-inbox_handoff.stopped",
		},
		{
			name:   "freshly read only",
			ref:    assistantwire.SessionRef{MachineID: "m1", SessionID: "ro"},
			device: &devices.Summary{ID: "m1", Online: true, Reachable: true},
			decorated: func(_ string, sid string) (proto.Session, bool) {
				return handoffAssistantRow(sid, func(r *proto.Session) { r.ReadOnlyReason = "agent_read_only" }), true
			},
			wantKey: "assistant-inbox_handoff.read_only",
		},
		{
			name:   "guest maps to generic missing",
			ref:    assistantwire.SessionRef{MachineID: "m1", SessionID: "guest"},
			device: &devices.Summary{ID: "m1", Online: true, Reachable: true},
			guests: map[string]bool{"m1/guest": true},
			decorated: func(_ string, sid string) (proto.Session, bool) {
				return handoffAssistantRow(sid, nil), true
			},
			wantKey: missing,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newHandoffEnv()
			if tc.device != nil {
				e.devs.summaries = []devices.Summary{*tc.device}
			}
			if tc.archived != nil {
				e.archived = tc.archived
			}
			if tc.guests != nil {
				e.guests = tc.guests
			}
			if tc.excluded != nil {
				e.excluded = tc.excluded
			}
			if tc.archiveUnknown {
				e.archiveKnown = false
			}
			decorated := tc.decorated
			if decorated == nil {
				decorated = func(string, string) (proto.Session, bool) { return proto.Session{}, false }
			}
			// Mirror the decorated row into the node's current rows so status can re-read it.
			if row, ok := decorated("m1", tc.ref.SessionID); ok {
				e.addRow("m1", row)
			}
			v := e.view()
			_, err := v.Destination(context.Background(), tc.ref, handoffAssistantRow(tc.ref.SessionID, nil), decorated,
				func(proto.Session) bool { return true })
			assertHandoffKey(t, err, tc.wantKey)
		})
	}
}

// TestDestinationNilDevicesUsesAssistantFlag covers the devs==nil branch, where the passed row's
// Assistant flag is supplied by the caller rather than refreshed from a device.
func TestDestinationNilDevicesUsesAssistantFlag(t *testing.T) {
	archivedSet := func() (map[string]string, bool) { return map[string]string{}, true }
	guestOf := func(context.Context, string, string) ([]string, bool, error) { return nil, false, nil }
	excluded := func(string) func(*proto.Session) bool { return func(*proto.Session) bool { return false } }

	t.Run("caller marks assistant and it is deliverable", func(t *testing.T) {
		v := inboxreconcile.NewHandoffView(nil, archivedSet, guestOf, excluded)
		row := handoffAssistantRow("local", func(r *proto.Session) { r.Assistant = false })
		got, err := v.Destination(context.Background(), assistantwire.SessionRef{MachineID: "local", SessionID: "local"}, row,
			nil, func(proto.Session) bool { return true })
		if err != nil {
			t.Fatalf("Destination: %v", err)
		}
		if !got.Assistant {
			t.Fatal("isAssistant did not promote the row")
		}
	})

	t.Run("caller says not assistant", func(t *testing.T) {
		v := inboxreconcile.NewHandoffView(nil, archivedSet, guestOf, excluded)
		row := handoffAssistantRow("local", func(r *proto.Session) { r.Assistant = false })
		_, err := v.Destination(context.Background(), assistantwire.SessionRef{MachineID: "local", SessionID: "local"}, row,
			nil, func(proto.Session) bool { return false })
		assertHandoffKey(t, err, "http-status.not_found")
	})
}
