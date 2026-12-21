package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/netshape"
	"github.com/nwverse/persona/server/internal/proto"
)

// goFiles parses the Go files of dirs, tests left out.
func goFiles(t *testing.T, dirs ...string) map[string]*ast.File {
	t.Helper()
	fset, out := token.NewFileSet(), map[string]*ast.File{}
	for _, dir := range dirs {
		names, err := filepath.Glob(filepath.Join(dir, "*.go"))
		requireNoError(t, err)
		for _, n := range names {
			if !strings.HasSuffix(n, "_test.go") {
				f, err := parser.ParseFile(fset, n, nil, 0)
				requireNoError(t, err)
				out[n] = f
			}
		}
	}
	return out
}

// stringLit is e's value when it is a string literal.
func stringLit(e ast.Expr) (string, bool) {
	if b, ok := e.(*ast.BasicLit); ok && b.Kind == token.STRING {
		s, err := strconv.Unquote(b.Value)
		return s, err == nil
	}
	return "", false
}

// hubSentTypes inventories event names in typed events, Go literals and serialized frames.
func hubSentTypes(t *testing.T) []string {
	t.Helper()
	var out []string
	add := func(s string) { // a message type: lower case, digits, _ and . (not a PEM block's "PRIVATE KEY")
		if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789_.") == "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, typ := range proto.HubEventTypes { // the typed events the hub sends (proto/hub_events.go, #15397 P7)
		add(string(typ))
	}
	for _, typ := range proto.SendStateEventTypes {
		add(string(typ))
	}
	for _, f := range goFiles(t, ".", "../sessionlist") {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.KeyValueExpr:
				k, isKey := stringLit(n.Key)
				id, isIdent := n.Key.(*ast.Ident)
				if v, ok := stringLit(n.Value); ok && (isKey && k == "type" || isIdent && id.Name == "Type") {
					add(v)
				}
			case *ast.AssignStmt:
				if len(n.Lhs) != len(n.Rhs) {
					break
				}
				for i, l := range n.Lhs {
					v, ok := stringLit(n.Rhs[i])
					if !ok {
						continue
					}
					switch l := l.(type) {
					case *ast.IndexExpr:
						if k, _ := stringLit(l.Index); k == "type" {
							add(v)
						}
					case *ast.SelectorExpr:
						if l.Sel.Name == "Type" {
							add(v)
						}
					}
				}
			case *ast.BasicLit:
				if s, ok := stringLit(n); ok {
					for _, part := range strings.Split(s, `"type":"`)[1:] {
						if end := strings.IndexByte(part, '"'); end > 0 {
							add(part[:end])
						}
					}
				}
			}
			return true
		})
	}
	return out
}

func wireStringConstants(t *testing.T, dir string) map[string]string {
	t.Helper()
	constants := map[string]string{}
	for _, file := range goFiles(t, dir) {
		for _, decl := range file.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.CONST {
				continue
			}
			for _, spec := range group.Specs {
				value := spec.(*ast.ValueSpec)
				for i, expr := range value.Values {
					if literal, ok := stringLit(expr); ok {
						constants[value.Names[i].Name] = literal
					}
				}
			}
		}
	}
	return constants
}

// managerSentTypes inventories built-in events at the manager's broadcast call sites.
func managerSentTypes(t *testing.T) []string {
	t.Helper()
	wireConstants := map[string]map[string]string{
		"assistantwire": wireStringConstants(t, "../assistantwire"),
		"extwire":       wireStringConstants(t, "../extwire"),
	}
	eventType := func(expr ast.Expr) (string, bool) {
		if sel, ok := expr.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok {
				s, ok := wireConstants[pkg.Name][sel.Sel.Name]
				return s, ok
			}
		}
		return stringLit(expr)
	}
	var out []string
	add := func(s string) {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	typeOf := func(e ast.Expr, body *ast.BlockStmt) (string, bool) {
		lit, _ := e.(*ast.CompositeLit)
		if id, ok := e.(*ast.Ident); ok && body != nil {
			ast.Inspect(body, func(n ast.Node) bool {
				a, ok := n.(*ast.AssignStmt)
				if !ok || len(a.Lhs) != len(a.Rhs) {
					return true
				}
				for i, l := range a.Lhs {
					if li, ok := l.(*ast.Ident); ok && li.Name == id.Name {
						if c, ok := a.Rhs[i].(*ast.CompositeLit); ok {
							lit = c
						}
					}
				}
				return true
			})
		}
		if lit == nil {
			return "", false
		}
		for _, el := range lit.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				if k, _ := stringLit(kv.Key); k == "type" {
					return eventType(kv.Value)
				}
				if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Type" {
					return eventType(kv.Value)
				}
			}
		}
		return "", false
	}
	for _, pkg := range []string{"assistant", "assistant/saved", "assistant/knowledge", "assistant/settings", "assistant/models", "assistant/views", "assistant/schedule", "assistant/urgentcall", "assistant/topics", "assistant/sharedresources", "modules/recording", "modules/health", "extmgr", "devices"} {
		for name, f := range goFiles(t, filepath.Join("..", pkg)) {
			for _, d := range f.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || len(call.Args) == 0 {
						return true
					}
					recv, _ := sel.X.(*ast.Ident)
					switch {
					case sel.Sel.Name == "broadcastExtension":
						if kind, ok := stringLit(call.Args[0]); ok {
							add("extension_" + kind)
							add("plugin_" + kind)
						} else {
							t.Errorf("%s %s: broadcastExtension of a kind the test cannot read", name, fn.Name.Name)
						}
					// The settings package owns the Labs receipt producer (#23344): it calls the narrow
					// labsHost.BroadcastLabsSeen with the typed event composite literal at the call site.
					case pkg == "assistant/settings" && sel.Sel.Name == "BroadcastLabsSeen":
						if typ, ok := typeOf(call.Args[len(call.Args)-1], fn.Body); ok {
							add(typ)
						} else {
							t.Errorf("%s %s: BroadcastLabsSeen of a type the test cannot read: use the typed event literal", name, fn.Name.Name)
						}
					case pkg == "assistant" && recv != nil && recv.Name == "s" && len(call.Args) == 2 &&
						(sel.Sel.Name == "event" || (sel.Sel.Name == "broadcastEvent" && fn.Name.Name != "event" && fn.Name.Name != "conversationEvent")),
						// a typed event with a conversation's content: (ctx, conversation, event)
						pkg == "assistant" && recv != nil && recv.Name == "s" && sel.Sel.Name == "conversationEvent" && len(call.Args) == 3,
						// the root's own exported forwarder of platform.Base's Event (platform_host.go): root code
						// that sends through it is read here too, with the same two arguments
						pkg == "assistant" && recv != nil && recv.Name == "s" && sel.Sel.Name == "Event" && len(call.Args) == 2,
						// a package moved out of assistant sends through the Host's Event, with the same two arguments
						(pkg == "assistant/saved" || pkg == "assistant/knowledge" || pkg == "assistant/models" || pkg == "assistant/views" ||
							pkg == "assistant/schedule" || pkg == "assistant/urgentcall" || pkg == "assistant/sharedresources") &&
							sel.Sel.Name == "Event" && len(call.Args) == 2,
						// the views and topics components send a conversation's events through their Host's
						// ConversationEvent (#23800, #28116)
						(pkg == "assistant/views" || pkg == "assistant/topics") && sel.Sel.Name == "ConversationEvent" && len(call.Args) == 3,
						// The settings component sends its Labs receipts through its Host (assistant/settings/labs_seen.go).
						pkg == "assistant/settings" && sel.Sel.Name == "BroadcastLabsSeen" && len(call.Args) == 2,
						// These modules send through their Host the same way (their event, as the assistant's).
						(pkg == "modules/recording" || pkg == "modules/health") && sel.Sel.Name == "event" && len(call.Args) == 2,
						(pkg == "extmgr" || pkg == "devices") && sel.Sel.Name == "broadcast" && len(call.Args) == 1:
						if typ, ok := typeOf(call.Args[len(call.Args)-1], fn.Body); ok {
							add(typ)
						} else if fn.Name.Name != "apiBroadcast" && fn.Name.Name != "broadcastExtension" &&
							// platform.Base's forwarders pass on the event they were handed; the types their
							// callers send are read at those call sites instead.
							!(pkg == "assistant" && filepath.Base(name) == "platform_host.go") {
							t.Errorf("%s %s: a message whose type the test cannot read: use a literal with its event type", name, fn.Name.Name)
						}
					}
					return true
				})
			}
		}
	}
	return out
}

// Manager and hub registries must match their producers and remain disjoint.
func TestBroadcastTypes(t *testing.T) {
	if !hubMessageTypes[string(extwire.EventWebBundleGrantRevoked)] {
		t.Error("Web bundle revocation must be reserved to the hub")
	}
	sent := managerSentTypes(t)
	for _, typ := range sent {
		if !managerMessageTypes[typ] {
			t.Errorf("a manager sends %q: add it to managerMessageTypes (bus_broadcast.go)", typ)
		}
	}
	for typ := range managerMessageTypes {
		if !slices.Contains(sent, typ) {
			t.Errorf("managerMessageTypes has %q, which no manager sends", typ)
		}
	}
	hub := hubSentTypes(t)
	t.Logf("the managers send %v; the hub %v", sent, hub)
	for _, want := range []string{"interaction", "sessions", "error", "sessions_delta", "terminal"} {
		if !slices.Contains(hub, want) {
			t.Fatalf("the scan of the hub's code missed %q: %v", want, hub)
		}
	}
	for _, typ := range hub {
		if managerMessageTypes[typ] {
			t.Errorf("%q is the hub's own message and a manager's", typ)
		}
		if !hubMessageTypes[typ] {
			t.Errorf("the hub sends the apps %q: add it to hubMessageTypes (bus_broadcast.go)", typ)
		}
	}
}

func TestAssistantSettingsBroadcastIdentifiesEachManager(t *testing.T) {
	h, _, a, b, _, _ := todoViewHub(t)
	app := wsApp(t, h)
	for _, manager := range []*guardManager{a, b} {
		h.keepExtReport(manager.id, &extwire.Report{EventsDeclared: true}) // enforce the current event allowlist
		requireNoError(t, manager.peer.Notify(assistantwire.EventBroadcast, assistantwire.Broadcast{
			Message: json.RawMessage(`{"type":"assistant_settings","manager":"elsewhere"}`),
		}))
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case raw := <-app.out:
				var event struct {
					Type    string `json:"type"`
					Manager string `json:"manager"`
				}
				if json.Unmarshal(raw, &event) != nil || event.Type != "assistant_settings" {
					continue
				}
				if event.Manager != manager.id {
					t.Errorf("broadcast = %s, want manager %q", raw, manager.id)
				}
			case <-timer.C:
				t.Fatalf("settings broadcast from %s did not reach the app", manager.id)
			}
			break
		}
	}
}

// broadcastsTo preserves raw key spelling and duplicates, then collects frames from the app.
func broadcastsTo(t *testing.T, c *client, f *guardManager, raws ...string) []map[string]json.RawMessage {
	t.Helper()
	for _, raw := range raws {
		requireThat(t, json.Valid([]byte(raw)), "not JSON: %s", raw)
		requireNoError(t, f.peer.Notify(assistantwire.EventBroadcast, map[string]any{"message": json.RawMessage(raw)}))
	}
	var out []map[string]json.RawMessage
	for _, s := range strings.Split(appGot(c, 500*time.Millisecond), "\n") {
		var m map[string]json.RawMessage
		if json.Unmarshal([]byte(s), &m) == nil && m != nil {
			out = append(out, m)
		}
	}
	return out
}

// marked: one of got carries mark.
func marked(got []map[string]json.RawMessage, mark string) bool {
	for _, m := range got {
		b, _ := json.Marshal(m)
		if bytes.Contains(b, []byte(mark)) {
			return true
		}
	}
	return false
}

// Each manager may publish only its own events and references.
func TestABroadcastCannotSpeakForTheHub(t *testing.T) {
	h, a, b := pathsHub(t, quiet, quiet)
	requireNoError(t, b.peer.Notify(assistantwire.EventFleetInteraction, assistantwire.FleetInteraction{Interaction: proto.Interaction{ID: "ix_b", Kind: proto.IxPermission}}))
	requireNoError(t, a.peer.Notify(assistantwire.EventFleetInteraction, assistantwire.FleetInteraction{Interaction: proto.Interaction{ID: "ix_a", MachineID: "ma", SessionID: "s3", Kind: proto.IxPermission}}))
	eventually(t, 5*time.Second, "both cards", func() bool {
		return h.interactionOwner("ix_b") == "m-0b0b0b" && h.interactionOwner("ix_a") == assistantwire.AssistantID
	})
	app := wsApp(t, h)
	got := broadcastsTo(t, app, b,
		`{"type":"interaction","interaction":{"id":"ix_b","machine_id":"ma","session_id":"s3","kind":"permission","summary":"FORGED 1"}}`,
		`{"type":"sessions","machine_id":"ma","sessions":[{"session_id":"fake","title":"FORGED 2"}]}`,
		`{"type":"interaction_resolved","id":"ix_a","note":"FORGED 3"}`,
		`{"type":"error","machine_id":"ma","session_id":"s3","error":"FORGED 4"}`,
		`{"type":"error","error":"FORGED 5"}`,
		`{"type":"b_thing","note":"FORGED 6"}`,
		`{"type":"inbox","machine_id":"ma","note":"FORGED 7"}`,
		`{"type":"inbox","session_id":"s3","note":"FORGED 8"}`,
		`{"type":"assistant_feed","conversation":"s3","note":"FORGED 9"}`,
		`{"type":"inbox","machine_id":"mb","note":"B ABOUT ITS OWN"}`)
	got = append(got, broadcastsTo(t, app, a, `{"type":"assistant_feed","conversation":"s3","note":"A ABOUT ITS OWN"}`)...)
	requireThat(t, !marked(got, "FORGED"), "the apps got a forged message: %v", got)
	requireThat(t, marked(got, "B ABOUT ITS OWN") && marked(got, "A ABOUT ITS OWN"), "a manager's own messages did not reach the apps: %v", got)
	if _, ok := h.pendingInteraction("ix_a"); !ok {
		t.Fatal("A's card went")
	}
}

func TestMessageSendStateCapabilityRequiresHubOwnership(t *testing.T) {
	count := 0
	for _, feature := range proto.Features {
		if feature == proto.FeatureMessageSendState {
			count++
		}
	}
	requireThat(t, count == 1 && hubMessageTypes[proto.FeatureMessageSendState] && !managerMessageTypes[proto.FeatureMessageSendState], "receipt capability must be declared once and reserved to the hub: count=%d", count)
}

// Only the hub version establishes receipt authority, even when a legacy extension claims the feature.
func TestReceiptHelloVersionIsHubAuthored(t *testing.T) {
	legacy := os.Getenv("PERSONA_TEST_LEGACY_RECEIPT_HELLO") == "1"
	if legacy {
		before := proto.Features
		proto.Features = slices.DeleteFunc(slices.Clone(before), func(feature string) bool { return feature == proto.FeatureMessageSendState })
		t.Cleanup(func() { proto.Features = before })
	}
	for _, declared := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy feature report", true: "declared extension feature"}[declared], func(t *testing.T) {
			h, _, _ := pathsHub(t, quiet, quiet)
			h.keepExtReport("m-0b0b0b", &extwire.Report{EventsDeclared: declared,
				Features: []string{proto.FeatureMessageSendState},
				APIs:     []extwire.APIPrefix{{Prefix: "fixture", Events: []string{proto.FeatureMessageSendState}}}})
			raw, err := json.Marshal(h.hello())
			requireNoError(t, err)
			var hello map[string]json.RawMessage
			requireNoError(t, json.Unmarshal(raw, &hello))
			var features []string
			requireNoError(t, json.Unmarshal(hello["features"], &features))
			requireThat(t, slices.Contains(features, proto.FeatureMessageSendState), "fixture did not inject the informational feature")
			version, present := hello[proto.FeatureMessageSendState]
			trusted := bytes.Equal(version, []byte("1"))
			if legacy {
				requireThat(t, !present && !trusted, "legacy feature claim acquired receipt authority: %s", raw)
			} else {
				requireThat(t, present && trusted, "hub-authored receipt version must be the integer 1: %s", raw)
			}
			t.Logf("legacy=%t feature_present=true receipt_version_present=%t receipt_trusted=%t", legacy, present, trusted)
		})
	}
}

// A manager cannot publish a hub receipt or hello, even with a declared extension event.
func TestMessageSendStateBroadcastIsHubOnly(t *testing.T) {
	for _, declared := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy report", true: "declared extension event"}[declared], func(t *testing.T) {
			h, _, manager := pathsHub(t, quiet, quiet)
			h.keepExtReport("m-0b0b0b", &extwire.Report{EventsDeclared: declared,
				APIs: []extwire.APIPrefix{{Prefix: "fixture", Events: []string{"message_send_state", "hello"}}}})
			requireThat(t, h.ownsRef("m-0b0b0b", "mb", "b1"), "fixture does not own the forged receipt's target")
			app := wsApp(t, h)
			got := broadcastsTo(t, app, manager,
				`{"type":"message_send_state","machine_id":"mb","session_id":"b1","client_msg_id":"fixture-message","state":"processing","at":"2026-01-01T00:00:00Z","note":"FORGED_RECEIPT"}`,
				`{"type":"hello","features":["message_send_state"],"message_send_state":1,"note":"FORGED_HELLO"}`,
				`{"type":"inbox","machine_id":"mb","note":"LEGITIMATE_EVENT"}`)
			requireThat(t, !marked(got, "FORGED_RECEIPT") && !marked(got, "FORGED_HELLO") && marked(got, "LEGITIMATE_EVENT"), "receipt trust boundary: %v", got)
		})
	}
}

// Validate duplicate and case-variant keys at every depth before forwarding.
func TestABroadcastReadsExactKeys(t *testing.T) {
	h, _, b := pathsHub(t, quiet, quiet)
	app := wsApp(t, h)
	got := broadcastsTo(t, app, b,
		`{"type":"interaction","Type":"inbox","interaction":{"id":"ix_b","machine_id":"ma","summary":"FORGED 1"}}`,
		`{"type":"inbox","machine_id":"ma","Machine_id":"","note":"FORGED 2"}`,
		`{"type":"inbox","session_id":"s3","SESSION_ID":"","note":"FORGED 3"}`,
		`{"type":"inbox","machine_id":"ma","machine_id":"mb","note":"FORGED 4"}`,
		`{"type":"inbox","machine_id":"mb","machine_id":"ma","note":"FORGED 5"}`,
		`{"type":"inbox","item":{"machine_id":"ma","Machine_ID":"mb"},"note":"FORGED 6"}`,
		`{"type":"inbox","note":"FORGED 7","note":"twice"}`,
		`{"type":"inbox","Conversation":"s3","note":"FORGED 8"}`,
		`{ "type" : "inbox",  "machine_id":"mb", "note":"B's <own>" }`)
	requireThat(t, !marked(got, "FORGED"), "the apps got a message the hub read otherwise: %v", got)
	var own map[string]json.RawMessage
	for _, m := range got {
		if string(m["machine_id"]) == `"mb"` {
			own = m
		}
	}
	requireThat(t, own != nil && string(own["note"]) == `"B's <own>"` && string(own["type"]) == `"inbox"`, "B's own message: %v (all: %v)", own, got)
}

// Ownership applies to nested objects, including array elements.
func TestABroadcastChecksNestedRefs(t *testing.T) {
	h, a, b := pathsHub(t, quiet, quiet)
	var res assistantwire.SnapshotResult
	requireNoError(t, a.call(t, assistantwire.MethodSnapshot, assistantwire.Snapshot{Epoch: "a", Seq: 1,
		Sessions: []assistantwire.SessionView{{MachineID: "ma", SessionID: "conv-a"}}, Profile: &assistantwire.Profile{MachineID: "ma", Main: "conv-a"}}, &res))
	app := wsApp(t, h)
	got := broadcastsTo(t, app, b,
		`{"type":"assistant_feed","item":{"id":"f2","conversation":"conv-a","body":{"text":"FORGED 1"}}}`,
		`{"type":"task_plan","plan":{"id":"p","steps":[{"machine_id":"mb"},{"machine_id":"ma","title":"FORGED 2"}]}}`,
		`{"type":"inbox","items":[{"session":{"session_id":"s3","title":"FORGED 3"}}]}`,
		`{"type":"inbox","machine_id":7,"note":"FORGED 4"}`,
		`{"type":"inbox","item":{"machine_id":{"id":"ma"}},"note":"FORGED 5"}`,
		`{"type":"task_plan","plan":{"id":"p","steps":[{"machine_id":"mb","session_id":"b1","title":"B's plan"}],"conversation":null}}`)
	got = append(got, broadcastsTo(t, app, a, `{"type":"assistant_feed","item":{"id":"f3","conversation":"conv-a","body":{"text":"A's feed"}}}`)...)
	requireThat(t, !marked(got, "FORGED"), "the apps got a nested reference to A's: %v", got)
	requireThat(t, marked(got, "B's plan") && marked(got, "A's feed"), "a manager's own nested references were dropped: %v", got)
}

// The manager's notification-settings update must reach connected apps.
func TestAssistantNotificationsReachTheApps(t *testing.T) {
	h, a, _ := pathsHub(t, quiet, quiet)
	h.keepExtReport(assistantwire.AssistantID, &extwire.Report{EventsDeclared: true})
	app := wsApp(t, h)
	msg, err := json.Marshal(assistantwire.NotificationsChangedEvent{Type: assistantwire.EventNotificationsChanged})
	requireNoError(t, err)
	if got := broadcastsTo(t, app, a, string(msg)); !slices.ContainsFunc(got, func(m map[string]json.RawMessage) bool {
		return string(m["type"]) == `"`+string(assistantwire.EventNotificationsChanged)+`"`
	}) {
		t.Fatalf("assistant_notifications did not reach the app: %v", got)
	}
}

// Only events declared by the reporting manager's own extensions pass.
func TestAnExtensionsDeclaredTypes(t *testing.T) {
	h, a, b := pathsHub(t, quiet, quiet)
	h.keepExtReport("m-0b0b0b", &extwire.Report{EventsDeclared: true, APIs: []extwire.APIPrefix{{Prefix: "bx", Events: []string{"bx_changed", "interaction"}}}})
	app := wsApp(t, h)
	got := broadcastsTo(t, app, b,
		`{"type":"bx_changed","note":"B's declared"}`,
		`{"type":"interaction","interaction":{"id":"ix_b","summary":"FORGED 1"}}`)
	got = append(got, broadcastsTo(t, app, a, `{"type":"bx_changed","note":"FORGED 2"}`)...)
	requireThat(t, !marked(got, "FORGED") && marked(got, "B's declared"), "declared types: %v", got)
}

// Old reports without an event inventory retain the pre-declaration behavior.
func TestALegacyReportPassesItsExtensionsTypes(t *testing.T) {
	h, a, b := pathsHub(t, quiet, quiet)
	h.keepExtReport("m-0b0b0b", &extwire.Report{APIs: []extwire.APIPrefix{{Prefix: "lark"}}}) // an older manager's
	h.keepExtReport(assistantwire.AssistantID, nil)
	app := wsApp(t, h)
	got := broadcastsTo(t, app, b,
		`{"type":"lark","machine_id":"mb","note":"B's legacy"}`,
		`{"type":"interaction","interaction":{"id":"ix_b","summary":"FORGED 1"}}`,
		`{"type":"lark","Type":"x","note":"FORGED 2"}`,
		`{"type":"lark","note":"FORGED 3","note":"twice"}`,
		`{"type":"lark","machine_id":"ma","note":"FORGED 4"}`,
		`{"type":"lark","items":[{"session_id":"s3","note":"FORGED 5"}]}`)
	got = append(got, broadcastsTo(t, app, a, `{"type":"lark","note":"FORGED 6"}`)...) // no report: not its type
	requireThat(t, !marked(got, "FORGED") && marked(got, "B's legacy"), "a legacy report's types: %v", got)
}

// Card ownership is rechecked after a machine move.
func TestACardShownAfterAMoveIsTakenBack(t *testing.T) {
	h := newTestHub(t)
	app := wsApp(t, h)
	h.dropCard("m-0b0b0b", "ix_gone") // withdrawn by the move already, then shown: taken back
	h.reported.mu.Lock()
	h.reported.interactions = map[string]proto.Interaction{"ix_a": {ID: "ix_a", Manager: assistantwire.AssistantID}}
	h.reported.mu.Unlock()
	h.dropCard("m-0b0b0b", "ix_a") // A's: stays
	got := appGot(app, 300*time.Millisecond)
	requireThat(t, strings.Contains(got, `"ix_gone"`) && !strings.Contains(got, `"ix_a"`), "the apps were told: %s", got)
	if _, ok := h.pendingInteraction("ix_a"); !ok {
		t.Fatal("A's card went")
	}
}

// The decoder must reject ambiguous keys and trailing values.
func TestExactJSON(t *testing.T) {
	for raw, ok := range map[string]bool{
		`{"type":"inbox","a":{"b":[1,{"c":2}]},"d":[]}`: true,
		`{"type":"inbox","machine_ids":"x","Note":"x"}`: true,
		`{"type":"inbox"} {"type":"inbox"}`:             false,
		`{"type":"inbox","a":1,"a":2}`:                  false,
		`{"type":"inbox","a":[{"b":1,"b":1}]}`:          false,
		`{"type":"inbox","TYPE":"x"}`:                   false,
		`{"type":"inbox","a":{"Session_Id":"x"}}`:       false,
		`{"type":"inbox","a":[[{"CONVERSATION":1}]]}`:   false,
		`{"type":"inbox","Manager":"x"}`:                false,
		`{"type":"inbox","a":{"Manager":"x"}}`:          true, // the sender's own field, below the stamp
		`{"type":`:                                      false,
		``:                                              false,
	} {
		if err := exactJSON([]byte(raw)); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

// Top-level manager provenance follows the sender; nested application data remains intact.
func TestABroadcastSaysWhoseItIs(t *testing.T) {
	h, a, b := pathsHub(t, quiet, quiet)
	app := wsApp(t, h)
	got := broadcastsTo(t, app, b,
		`{"type":"inbox","machine_id":"mb","note":"b-own"}`,
		`{"type":"assistant_schedule","manager":"assistant","note":"b-claims-a"}`)
	id := "o1_" + randomHex(6) // the hand-over record stays in the database for two hours: a test run again needs its own
	requireNoError(t, b.call(t, assistantwire.MethodOutbox, assistantwire.Outbox{Items: []assistantwire.OutboxItem{
		{ID: id, At: time.Now(), Message: json.RawMessage(`{"type":"todos","note":"b-outbox"}`)}}}, nil))
	got = append(got, broadcastsTo(t, app, a,
		`{"type":"assistant_feed","conversation":"s3","note":"a-own"}`,
		`{"type":"inbox","manager":"m-0b0b0b","note":"a-claims-b"}`)...)
	whose := map[string]string{}
	for _, m := range got {
		var note, manager string
		_ = json.Unmarshal(m["note"], &note)
		if raw, ok := m["manager"]; ok {
			_ = json.Unmarshal(raw, &manager)
			if manager == "" {
				manager = "(" + string(raw) + ")"
			}
		}
		whose[note] = manager
	}
	want := map[string]string{"b-own": "m-0b0b0b", "b-claims-a": "m-0b0b0b", "b-outbox": "m-0b0b0b", "a-own": "", "a-claims-b": ""}
	requireThat(t, reflect.DeepEqual(whose, want), "whose each message is: %v, want %v", whose, want)
	// A case variant of the stamp beside it, from either: dropped, as for the keys the hub reads.
	got = broadcastsTo(t, app, b, `{"type":"inbox","Manager":"assistant","note":"FORGED 1"}`, `{"type":"inbox","MANAGER":"x","note":"FORGED 2"}`)
	got = append(got, broadcastsTo(t, app, a, `{"type":"inbox","Manager":"m-0b0b0b","note":"FORGED 3"}`)...)
	requireThat(t, !marked(got, "FORGED"), "a case variant of manager reached the apps: %v", got)
	// Nested manager fields belong to the extension.
	var nested map[string]json.RawMessage
	for _, m := range broadcastsTo(t, app, b, `{"type":"inbox","item":{"name":"Ann","Manager":"Bo"},"note":"nested"}`) {
		if string(m["note"]) == `"nested"` {
			nested = m
		}
	}
	requireThat(t, nested != nil, "a nested Manager field dropped the message")
	var stamp string
	var item map[string]string
	_ = json.Unmarshal(nested["manager"], &stamp)
	_ = json.Unmarshal(nested["item"], &item)
	requireThat(t, stamp == "m-0b0b0b" && item["Manager"] == "Bo", "stamp %q, item %v", stamp, item)
}

type broadcastOwnerStore struct {
	*profileManagerStore
	calls atomic.Int32
	gate  chan struct{}
	fail  atomic.Bool
}

func (s *broadcastOwnerStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if key == managerDefaultKey {
		s.calls.Add(1)
		if s.gate != nil {
			select {
			case <-s.gate:
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
		if s.fail.Load() {
			return false, errStoreDown
		}
	}
	return s.profileManagerStore.Setting(ctx, key, out)
}

func TestBusBroadcastBackpressureAndAdmissionOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestHub(t)
		ctx, cancel := context.WithCancel(t.Context())
		h.bus.idents = &broadcastOwnerStore{profileManagerStore: &profileManagerStore{settings: settingsStore{vals: map[string][]byte{}}}}
		c := &busConn{ctx: ctx, ident: db.BusIdentity{ID: busAssistant}, broadcasts: bus.NewBroadcastQueue(1, int64(h.busMaxMessage()))}
		h.bus.current = map[string]*busConn{busAssistant: c}
		app, scoped := wsApp(t, h), &client{role: roleScoped, out: make(chan []byte, 4)}
		h.mu.Lock()
		h.events, h.clients[scoped] = newEventLog(), struct{}{}
		streamBefore := h.events.stream
		h.mu.Unlock()
		declared := &extwire.Report{EventsDeclared: true, APIs: []extwire.APIPrefix{{Events: []string{"final_update"}}}}
		h.keepExtReport(busAssistant, declared)
		h.busBroadcast(c, json.RawMessage(`{"message":{"type":"final_update","i":1}}`))
		h.keepExtReport(busAssistant, &extwire.Report{EventsDeclared: true})
		h.busBroadcast(c, json.RawMessage(`{"message":{"type":"final_update","i":2}}`))
		h.keepExtReport(busAssistant, declared)
		h.busBroadcast(c, json.RawMessage(`{"message":{"type":"health_items","i":3}}`))
		h.bus.current[busAssistant] = &busConn{ident: c.ident}
		h.busEvent(c, string(assistantwire.EventBroadcast), json.RawMessage(`{"message":{"type":"inbox","i":4}}`))
		cancel()
		c.broadcasts.Close()
		h.drainBroadcasts(c)
		var first struct{ I int }
		var resync proto.BroadcastResyncEvent
		requireNoError(t, json.Unmarshal(receiveWithin(t, app.out, time.Second, "first"), &first))
		requireNoError(t, json.Unmarshal(receiveWithin(t, app.out, time.Second, "gap"), &resync))
		requireThat(t, h.live.widgets.intake.Load() == 1 && h.live.shownIntake == 0 && first.I == 1 && resync.Type == proto.BroadcastResyncEventType && resync.Dropped == 1 && h.events.stream != streamBefore && len(app.out) == 0 && len(scoped.out) == 0 && !scoped.dropped.Load(), "intake=%d shown=%d first=%d resync=%+v", h.live.widgets.intake.Load(), h.live.shownIntake, first.I, resync)
	})
	h := newTestHub(t)
	srv := newHubServer(t, h)
	dial := func(q string) (ws *websocket.Conn, hello map[string]any) {
		ws, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/v1/ws?token="+h.cfg.Token+q, &websocket.DialOptions{HTTPHeader: http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
		requireNoError(t, err)
		t.Cleanup(func() { _ = ws.CloseNow() })
		_, raw, err := ws.Read(t.Context())
		requireNoError(t, err)
		requireNoError(t, json.Unmarshal(raw, &hello))
		return ws, hello
	}
	ws1, h1 := dial("")
	oldStream, _ := h1["event_stream"].(string)
	h.deliverBroadcastGap(t.Context(), busAssistant, 5, false, false)
	var err error
	for _, _, err = ws1.Read(t.Context()); err == nil; _, _, err = ws1.Read(t.Context()) {
	}
	_, h2 := dial("&event_stream=" + oldStream + "&event_seq=0")
	requireThat(t, oldStream != "" && websocket.CloseStatus(err) == websocket.StatusGoingAway && h2["resumed"] == false && h2["event_stream"] != oldStream, "close=%v h2=%v", websocket.CloseStatus(err), h2)
}

func TestBusBroadcastDecoupledFaultInjection30s(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestHub(t)
		app := wsApp(t, h)
		app.out = make(chan []byte, 256)
		blockDeliver, entered, cancelSeen := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
		var enteredOnce sync.Once
		h.bus.onBroadcastDeliver = func() { enteredOnce.Do(func() { close(entered) }); <-blockDeliver }
		client, _ := startBusLaneManager(t, h, netshape.Config{}, true, func(ctx context.Context, m string, _ json.RawMessage) (any, error) {
			if m == extwire.MethodHubCall {
				<-ctx.Done()
				cancelSeen <- struct{}{}
				return nil, ctx.Err()
			}
			return map[string]any{"got": m}, nil
		})
		const id = "lane-manager"
		h.keepExtReport(id, &extwire.Report{EventsDeclared: true, APIs: []extwire.APIPrefix{{Events: []string{"ext_burst"}}}})
		h.events = newEventLog()
		conn, streamBefore, baseG := h.busConnOf(id), h.events.stream, runtime.NumGoroutine()
		send := func(raw string) {
			requireNoError(t, client.Notify(assistantwire.EventBroadcast, assistantwire.Broadcast{Message: json.RawMessage(raw)}))
		}
		send(`{"type":"todos","v":0}`)
		<-entered
		send(`{"type":"assistant_settings","sidebar":{"unarchived":9}}`)
		send(`{"type":"assistant_settings","general":true}`)
		for i := range 250 {
			s := strconv.Itoa(i + 1)
			send(`{"type":"todos","v":` + s + `}`)
			send(`{"type":"file_transfer","transfer":{"id":"ft-1","pct":` + s + `}}`)
			send(`{"type":"assistant_feed","i":` + s + `}`)
			send(`{"type":"ext_burst","i":` + s + `}`)
		}
		send(`{"type":"inbox"}`)
		var echo struct{ Got string }
		requireNoError(t, client.Call(t.Context(), bus.MethodPing, nil, nil))
		requireNoError(t, h.callBus(t.Context(), id, "echo", nil, &echo))
		cctx, ccancel := context.WithCancel(t.Context())
		cancelDone := make(chan error, 1)
		go func() { cancelDone <- h.callBus(cctx, id, extwire.MethodHubCall, extwire.HubCall{Method: "slow"}, nil) }()
		synctest.Wait()
		ccancel()
		<-cancelSeen
		<-cancelDone
		synctest.Sleep(30 * time.Second)
		synctest.Wait()
		requireNoError(t, client.Call(t.Context(), bus.MethodPing, nil, nil))
		q, qb, coal, drop, _ := conn.broadcasts.Stats()
		requireThat(t, echo.Got == "echo" && q <= 64 && qb <= 8<<20 && coal >= 498 && drop > 0 && runtime.NumGoroutine()-baseG < 32, "bounds: echo=%q q=%d b=%d c=%d d=%d dG=%d", echo.Got, q, qb, coal, drop, runtime.NumGoroutine()-baseG)
		close(blockDeliver)
		synctest.Wait()
		var gotTodos250, gotSidebar, gotGeneral, gotResync bool
		for len(app.out) > 0 {
			raw := <-app.out
			gotTodos250 = gotTodos250 || (bytes.Contains(raw, []byte(`"type":"todos"`)) && bytes.Contains(raw, []byte(`"v":250`)))
			gotSidebar = gotSidebar || (bytes.Contains(raw, []byte(`"type":"assistant_settings"`)) && bytes.Contains(raw, []byte(`"sidebar":`)))
			gotGeneral = gotGeneral || (bytes.Contains(raw, []byte(`"type":"assistant_settings"`)) && bytes.Contains(raw, []byte(`"general":true`)))
			gotResync = gotResync || bytes.Contains(raw, []byte(`"type":"broadcast_resync"`))
		}
		h.mu.Lock()
		rotated := h.events.stream != streamBefore
		h.mu.Unlock()
		requireThat(t, gotTodos250 && gotSidebar && gotGeneral && gotResync && rotated, "post-unblock: %t %t %t %t %t", gotTodos250, gotSidebar, gotGeneral, gotResync, rotated)
		h2 := newTestHub(t)
		st := &broadcastOwnerStore{profileManagerStore: &profileManagerStore{settings: settingsStore{vals: map[string][]byte{}}, ids: map[string]bool{"m-0b0b0b": true}}}
		h2.bus.idents = st
		requireNoError(t, st.PutSetting(t.Context(), managerDefaultKey, "m-0b0b0b"))
		o1, ok1 := h2.defaultOwnerForBroadcast(t.Context())
		o2, ok2 := h2.defaultOwnerForBroadcast(t.Context())
		requireThat(t, ok1 && ok2 && o1 == "m-0b0b0b" && o2 == "m-0b0b0b" && st.calls.Load() == 1, "cold/warm: %q %q %d", o1, o2, st.calls.Load())
		st.gate = make(chan struct{})
		synctest.Sleep(defaultOwnerTTL + time.Millisecond)
		for range 5 {
			o, ok := h2.defaultOwnerForBroadcast(t.Context())
			requireThat(t, ok && o == "m-0b0b0b", "swr: %q %t", o, ok)
		}
		synctest.Wait()
		meshEqual(t, "coalesced refresh", st.calls.Load(), int32(2))
		h2.ownersChanged()
		close(st.gate)
		synctest.Wait()
		st.gate = nil
		st.fail.Store(true)
		_, f1 := h2.defaultOwnerForBroadcast(t.Context())
		_, f2 := h2.defaultOwnerForBroadcast(t.Context())
		requireThat(t, !f1 && !f2 && st.calls.Load() == 3, "outage backoff: %t %t %d", f1, f2, st.calls.Load())
	})
}

func TestBroadcastBoundedDiagnostics(t *testing.T) {
	h := &Hub{}
	key := strings.Repeat("k", 64) + "private-suffix"
	for _, tc := range []struct{ raw, want string }{
		{`{"type":"inbox","x":{"` + key + `":1,"` + key + `":2}}`, `key "` + clip(key, 64) + `" twice in an object`},
		{`{"machine_id":42,"type":"hello"}`, `"hello" is not a manager's message: dropped`},
		{`{"type":"inbox","session_id":42}`, `"inbox": session_id is not a string: dropped`},
		{`{"type":{}}`, "a message is a JSON object with a type"},
	} {
		err := h.relayBroadcastFrom(busAssistant, []byte(tc.raw))
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private-suffix") {
			t.Fatalf("broadcast diagnostic %v, want %q", err, tc.want)
		}
	}
}
