package authrelay

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The link an agent stops at in these tests, as the triage gives it and its command printed it (placeholders).
const relayLink = "https://accounts.example.com/oauth/device/verify?flow_id=F&user_code=ABCD-EFGH"

// printedBy is a last turn whose command printed the link.
func printedBy(tool, text string) []proto.Item {
	return []proto.Item{
		{ID: "u1", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: tool},
		{ID: "r1", Kind: proto.KindToolResult, ToolUseID: "t1", Text: text},
	}
}

func TestCommandPrinted(t *testing.T) {
	cut := []proto.Item{
		{ID: "u1", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "BashOutput"},
		{ID: "r1", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "…", FullSize: 9000},
	}
	full := func(id string) (string, bool) { return "Open " + relayLink + ". It expires in 10 minutes", id == "r1" }
	if !commandPrinted(cut, relayLink, full) {
		t.Error("a long output a page cut: its whole text is read")
	}
	for text, want := range map[string]bool{
		relayLink:                           true,
		"(" + relayLink + ")":               true,
		relayLink + ", then":                true,
		relayLink + ".":                     true,
		relayLink + "X":                     false,
		relayLink + ".evil":                 false,
		strings.TrimSuffix(relayLink, "GH"): false,
		"\x1b[4m" + relayLink + "\x1b[0m":   true,
		"Open \x1b[36m" + relayLink + "\x1b[0m to authorize":        true,
		"\x1b[36m" + relayLink + "\x1b[0m.":                         true,
		"\x1b[36m" + relayLink + ".\x1b[0m":                         true,
		"\x1b]8;;" + relayLink + "\x1b\\Authorize\x1b]8;;\x1b\\":    true,
		"\x1b]8;;" + relayLink + "\x07Authorize\x1b]8;;\x07":        true,
		"\x1b[4m" + relayLink + "X\x1b[0m":                          false,
		"\x1b[4m" + relayLink + ".evil\x1b[0m":                      false,
		"\x1b[4m" + relayLink + "\x1b[0m/extra":                     false,
		"\x1b]8;;" + relayLink + "X\x1b\\Authorize\x1b]8;;\x1b\\":   false,
		"\x1b[4m" + strings.TrimSuffix(relayLink, "GH") + "\x1b[0m": false,
	} {
		if got := commandPrinted(printedBy("Bash", text), relayLink, nil); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
	// Go's encoding/json writes & as \u0026: the whole link is printed, its start before an & is not.
	b, _ := json.Marshal(map[string]string{"url": relayLink})
	if !commandPrinted(printedBy("Bash", string(b)), relayLink, nil) {
		t.Errorf("%s: the link a JSON printer escaped is not found", b)
	}
	if head := strings.Split(relayLink, "&")[0]; commandPrinted(printedBy("Bash", string(b)), head, nil) {
		t.Errorf("%s: %q, the start of a longer link, is taken as printed", b, head)
	}
}

// turnEnd is when the stopped turn in these tests ended.
var turnEnd = time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)

// fakeRelayer is the extensions, with one that completes relayLink's kind and answers res.
type fakeRelayer struct {
	res   wire.AuthRelayResult
	mu    sync.Mutex
	asked []string
}

func (r *fakeRelayer) AuthRelays(link string) bool {
	return strings.HasPrefix(link, "https://accounts.example.com/")
}

func (r *fakeRelayer) CompleteAuth(_ context.Context, link string) (wire.AuthRelayResult, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, link)
	return r.res, r.res.Status != ""
}

func (r *fakeRelayer) tries() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.asked...)
}

// fakeDevices is the manager's own connections as the relay reads them: an id as the devices know it, and every
// computer. The relay reads nothing else of them.
type fakeDevices struct {
	ports.Devices
	absorbed map[string]string
	list     []devices.Summary
}

func (d fakeDevices) Canonical(id string) string {
	if to, ok := d.absorbed[id]; ok {
		return to
	}
	return id
}

func (d fakeDevices) List() []devices.Summary { return d.list }

// workEvent is one work event the relay recorded, with its whole detail.
type workEvent struct {
	at, kind string
	detail   map[string]any
}

// fakeHost is the relay's Host on a platformtest.FakeBase: the extensions, the devices (nil: no fleet), what it sent
// and the work events it recorded. Its turn rule takes a session as still on the turn when it changed at turnAt.
type fakeHost struct {
	*platformtest.FakeBase
	relayer Relayer
	devs    ports.Devices
	sendErr error
	mu      sync.Mutex
	sent    []string
	events  []workEvent
}

var _ Host = (*fakeHost)(nil)

func (h *fakeHost) AuthRelayer() Relayer { return h.relayer }

func (h *fakeHost) Devs() ports.Devices { return h.devs }

func (h *fakeHost) SendToSession(_ context.Context, machine, sid, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sendErr != nil {
		return h.sendErr
	}
	h.sent = append(h.sent, machine+"/"+sid+": "+text)
	return nil
}

func (h *fakeHost) WorkEvent(machine, session, kind string, detail map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, workEvent{at: machine + "/" + session, kind: kind, detail: maps.Clone(detail)})
}

func (h *fakeHost) SameTurn(c proto.Session, turnAt time.Time) bool { return c.UpdatedAt.Equal(turnAt) }

func (h *fakeHost) record() (sent []string, events []workEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.sent...), append([]workEvent(nil), h.events...)
}

// wantEvent fails t unless events is one auth_relay event for box/s1 whose detail is status and reason and nothing
// else: the link is never in it (docs/operations/auth-relay.md).
func wantEvent(t *testing.T, events []workEvent, status, reason string) {
	t.Helper()
	want := map[string]any{"status": status, "reason": reason}
	if len(events) != 1 || events[0].at != "box/s1" || events[0].kind != "auth_relay" || !maps.Equal(events[0].detail, want) {
		t.Fatalf("events %+v, want one auth_relay event at box/s1 with only %v", events, want)
	}
}

// newRelay is the relay on a fake Host in English: computer box (a Mac the hub lists, no fleet) with session s1
// stopped at turnEnd, whose last turn is items, and extensions that answer res.
func newRelay(t *testing.T, res wire.AuthRelayResult, items []proto.Item) (*Component, *fakeHost, *fakeRelayer) {
	t.Helper()
	b := platformtest.NewBase(t)
	b.SetHello(assistantwire.Hello{Locale: "en"})
	b.SetDevices(assistantwire.Device{ID: "box", Name: "box", Kind: "mac", Online: true, Reachable: true})
	b.SetSessions("box", proto.Session{SessionID: "s1", Status: proto.StatusDone, UpdatedAt: turnEnd})
	b.HandleCalls(func(_ context.Context, device, method string, _ any) (any, error) {
		if device == "box" && method == assistantwire.DeviceSessionItems {
			return map[string]any{"items": items}, nil
		}
		return nil, errors.New("no such call")
	})
	r := &fakeRelayer{res: res}
	h := &fakeHost{FakeBase: b, relayer: r}
	return New(h), h, r
}

// linkWork is the work state of a turn that stopped at relayLink.
func linkWork() *proto.WorkState {
	return &proto.WorkState{On: proto.WaitUser, Line: "Open the link", Link: &proto.WorkLink{URL: relayLink}}
}

var stoppedS1 = proto.Session{SessionID: "s1", Status: proto.StatusDone, UpdatedAt: turnEnd}

// Done: the agent is told in the user's language, the work state waits on the app, and the work event holds the
// status and reason, never the link.
func TestRelayDone(t *testing.T) {
	c, h, r := newRelay(t, wire.AuthRelayResult{Status: wire.AuthRelayStatusDone, App: "Example CLI"},
		printedBy("Bash", "Open "+relayLink))
	w := linkWork()
	done, why := c.Relay(t.Context(), "box", stoppedS1, w)
	if !done || why != "" {
		t.Fatalf("done %v why %q", done, why)
	}
	if tries := r.tries(); len(tries) != 1 || tries[0] != relayLink {
		t.Fatalf("tries %v", tries)
	}
	want := prompts.RenderAgentAuthRelayed(prompts.AgentAuthRelayed{Language: answerlang.Of("en"), App: "Example CLI"})
	sent, events := h.record()
	if len(sent) != 1 || sent[0] != "box/s1: "+want {
		t.Fatalf("sent %q, want the relayed notice %q", sent, want)
	}
	if w.On != proto.WaitExternal || w.Link != nil || w.Questions != nil || w.Wait != w.Line ||
		w.Line != workT(i18n.En, "relayed_line", i18n.Args{"app": "Example CLI"}) {
		t.Fatalf("work %+v", w)
	}
	wantEvent(t, events, wire.AuthRelayStatusDone, "")
}

// The link's source decides whether it is handed on at all: the devices' list when the manager runs a fleet (an id
// another one absorbed reads as that one), the hub's computer otherwise; a known session; a command that printed it
// (a last turn that cannot be read has none). Only the last adds a line to the card (docs/operations/auth-relay.md).
func TestRelayChecksTheSource(t *testing.T) {
	member := []devices.Summary{{ID: "box", Kind: memberKind}}
	for _, tc := range []struct {
		name   string
		set    func(*fakeHost)
		items  []proto.Item
		reason string
		why    string
	}{
		{name: "own computer, no fleet", items: printedBy("Bash", relayLink)},
		{name: "own computer in the fleet", items: printedBy("Bash", relayLink), set: func(h *fakeHost) {
			h.devs = fakeDevices{list: []devices.Summary{{ID: "box", Kind: "mac"}}}
		}},
		{name: "absorbed id in the fleet", items: printedBy("Bash", relayLink), set: func(h *fakeHost) {
			h.devs = fakeDevices{absorbed: map[string]string{"box": "box-2"}, list: []devices.Summary{{ID: "box-2", Kind: "mac"}}}
		}},
		{name: "a member hub's, in the fleet", items: printedBy("Bash", relayLink), reason: relayNotOwnMachine, set: func(h *fakeHost) {
			h.devs = fakeDevices{list: member}
		}},
		{name: "not in the fleet", items: printedBy("Bash", relayLink), reason: relayNotOwnMachine, set: func(h *fakeHost) {
			h.devs = fakeDevices{list: []devices.Summary{{ID: "other", Kind: "mac"}}}
		}},
		{name: "a member hub's, no fleet", items: printedBy("Bash", relayLink), reason: relayNotOwnMachine, set: func(h *fakeHost) {
			h.SetDevices(assistantwire.Device{ID: "box", Kind: memberKind})
		}},
		{name: "unknown session", items: printedBy("Bash", relayLink), reason: relayUnknownSession, set: func(h *fakeHost) {
			h.SetSessions("box")
		}},
		{name: "written, not printed", items: []proto.Item{{ID: "a1", Kind: proto.KindText, Role: "assistant", Text: relayLink}},
			reason: relayNotInSession, why: workT(i18n.En, "relay_why_not_in_session")},
		{name: "last turn not read", items: printedBy("Bash", relayLink), reason: relayNotInSession,
			why: workT(i18n.En, "relay_why_not_in_session"), set: func(h *fakeHost) {
				h.HandleCalls(func(context.Context, string, string, any) (any, error) { return nil, errors.New("offline") })
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h, r := newRelay(t, wire.AuthRelayResult{Status: wire.AuthRelayStatusDone}, tc.items)
			if tc.set != nil {
				tc.set(h)
			}
			done, why := c.Relay(t.Context(), "box", stoppedS1, linkWork())
			_, events := h.record()
			if tc.reason == "" {
				if !done || len(r.tries()) != 1 {
					t.Fatalf("done %v why %q tries %v events %+v", done, why, r.tries(), events)
				}
				wantEvent(t, events, wire.AuthRelayStatusDone, "")
				return
			}
			if done || len(r.tries()) != 0 {
				t.Fatalf("done %v tries %v, want %s", done, r.tries(), tc.reason)
			}
			wantEvent(t, events, wire.AuthRelayStatusManual, tc.reason)
			if why != tc.why {
				t.Fatalf("why %q, want %q", why, tc.why)
			}
		})
	}
}

// What the card says when the link stays the user's, and when nothing was tried at all.
func TestRelayLeavesItToTheCard(t *testing.T) {
	printed := printedBy("Bash", relayLink)
	for _, tc := range []struct {
		name  string
		res   wire.AuthRelayResult
		none  bool
		tries int
		why   string
	}{
		{name: "no extensions", none: true},
		{name: "none takes it", tries: 1},
		{name: "new permissions", res: wire.AuthRelayResult{Status: wire.AuthRelayStatusManual,
			Reason: wire.AuthRelayReasonNewPermissions}, tries: 1, why: workT(i18n.En, "relay_why_new_permissions")},
		{name: "failed", res: wire.AuthRelayResult{Status: wire.AuthRelayStatusFailed}, tries: 1,
			why: workT(i18n.En, "relay_why_failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h, r := newRelay(t, tc.res, printed)
			if tc.none {
				h.relayer = nil
			}
			w := linkWork()
			done, why := c.Relay(t.Context(), "box", stoppedS1, w)
			sent, events := h.record()
			if done || why != tc.why || len(r.tries()) != tc.tries || len(sent) != 0 || w.Link == nil {
				t.Fatalf("done %v why %q tries %v sent %v work %+v", done, why, r.tries(), sent, w)
			}
			if tc.res.Status == "" {
				if len(events) != 0 {
					t.Fatalf("nothing tried or taken, yet events %+v", events)
				}
				return
			}
			wantEvent(t, events, tc.res.Status, tc.res.Reason)
		})
	}
}

// Authorized after the agent went on (another turn, or working again): nothing is sent; authorized but not told: the
// card's line says so and the work state keeps its link.
func TestRelayTellsOnlyTheSameTurn(t *testing.T) {
	for _, now := range []proto.Session{
		{SessionID: "s1", Status: proto.StatusDone, UpdatedAt: turnEnd.Add(time.Minute)},
		{SessionID: "s1", Status: proto.StatusWorking, UpdatedAt: turnEnd},
	} {
		c, h, _ := newRelay(t, wire.AuthRelayResult{Status: wire.AuthRelayStatusDone}, printedBy("Bash", relayLink))
		h.SetSessions("box", now)
		w := linkWork()
		done, why := c.Relay(t.Context(), "box", stoppedS1, w)
		sent, _ := h.record()
		if !done || why != "" || len(sent) != 0 || w.Link != nil || !strings.Contains(w.Line, workT(i18n.En, "relay_app_unknown")) {
			t.Fatalf("%s at %s: done %v why %q sent %v work %+v", now.Status, now.UpdatedAt, done, why, sent, w)
		}
	}
	c, h, _ := newRelay(t, wire.AuthRelayResult{Status: wire.AuthRelayStatusDone}, printedBy("Bash", relayLink))
	h.sendErr = errors.New("offline")
	w := linkWork()
	done, why := c.Relay(t.Context(), "box", stoppedS1, w)
	if done || why != workT(i18n.En, "relay_why_done") || w.Link == nil || w.On != proto.WaitUser {
		t.Fatalf("not told: done %v why %q work %+v", done, why, w)
	}
	if logs := h.Logs(); len(logs) != 1 || strings.Contains(logs[0], relayLink) {
		t.Fatalf("logs %q: one line, never the link", logs)
	}
}
