package node

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/clipshare"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

// Bind decodes a call's params into the method's own type once: a field the type does not have (a newer
// manager's) is ignored, empty params leave it zero, and params that do not decode are refused in the handlers' words,
// "bad <method> params", with the decoder's error as the cause.
func TestNodeRPCDecodesParamsIntoTheMethodsType(t *testing.T) {
	t.Parallel()
	type params struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}
	var got []params
	var table Methods
	Bind(&table, "planted.decode", func(_ context.Context, p params) (string, error) {
		got = append(got, p)
		return "ok:" + p.Name, nil
	})
	for _, raw := range []string{`{"name":"a","count":2,"added_by_a_newer_manager":{"x":[1]}}`, ``, `null`} {
		if out, err, _ := table.Dispatch(t.Context(), "planted.decode", json.RawMessage(raw)); err != nil || out == nil {
			t.Fatalf("%q: %v, %v", raw, out, err)
		}
	}
	if want := []params{{"a", 2}, {}, {}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("decoded %+v, want %+v", got, want)
	}
	var cause *json.UnmarshalTypeError
	var refused paramsError
	if out, err, _ := table.Dispatch(t.Context(), "planted.decode", json.RawMessage(`{"count":"two"}`)); out != nil || !errors.As(err, &refused) ||
		refused.method != "planted.decode" || !errors.As(err, &cause) || strings.Contains(err.Error(), cause.Error()) {
		t.Fatalf("undecodable params: %v, %v (want bad planted.decode params, caused by the decoder's error)", out, err)
	}
	if len(got) != 3 {
		t.Fatalf("the handler ran on params that did not decode: %+v", got)
	}
}

// A method that takes json.RawMessage is handed the params themselves, the same bytes: secret.run and model.run clear
// them after reading, and a copy would leave the original uncleared.
func TestNodeRPCHandsRawParamsOverAsTheyCame(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage(` {"password":"aHVudGVyMg=="} `)
	var table Methods
	Bind(&table, "planted.raw", func(_ context.Context, p json.RawMessage) (any, error) {
		if &p[0] != &raw[0] || len(p) != len(raw) {
			t.Errorf("handed %q, a copy of the params", p)
		}
		clear(p)
		return nil, nil
	})
	if _, err, _ := table.Dispatch(t.Context(), "planted.raw", raw); err != nil {
		t.Fatal(err)
	}
	if strings.Trim(string(raw), "\x00") != "" {
		t.Fatalf("the params were not cleared in place: %q", raw)
	}
}

// The ordinary table rejects protected and reserved names for distinct reasons.
func TestMethodTableAdmitsOnlyNamesItCanAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name methodName
		want error // nil: admitted
	}{
		{"machine.planted", nil},
		{"sessions.planted", nil}, // sessions., not session.
		{"", errUnnamedMethod},
		{"assistant.segment.planted", errReservedPrefix},
		{methodGitBackendPrefix + "status", errReservedPrefix},
		{"node.update.planted", errReservedPrefix},
		{"task.workspace.capabilities", errReservedPrefix},
		{"plugin.node.planted", errReservedPrefix},
		{nodeproto.SourceSend, errDeliveryAlias},
		{nodeproto.OwnerInterrupt, errDeliveryAlias},
		{nodeproto.OwnerCardAnswer, errDeliveryAlias},
		{"session.planted", errSessionBound},
		{"terminal.planted", errSessionBound},
		{"assistant.send", errSessionBound},
		{assistantwire.DeviceAssistantAnswerAgain, errSessionBound},
		{"assistant.permissions.reset", errSessionBound},
		{"codex.answer", errSessionBound},
	} {
		err := tc.name.tableRefusal(false)
		if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("admit(%q): %v, want %v", tc.name, err, tc.want)
		}
	}
}

// A domain that registers a session-bound method panics when the node starts, at the init() that does it, and the
// table never holds it: the shared decode and the session middleware a table entry would skip stay in front of it.
func TestNodeRPCPanicsOnARefusedName(t *testing.T) {
	const planted methodName = "session.planted"
	func() {
		defer func() {
			msg, _ := recover().(string)
			if !strings.Contains(msg, `"session.planted"`) || !strings.Contains(msg, errSessionBound.Error()) ||
				!strings.Contains(msg, `docs/server/architecture.md "The node's method table"`) {
				t.Fatalf("nodeRPC(%q) panicked with %q, want the refusal and the doc", planted, msg)
			}
		}()
		nodeRPC(planted, func(*Node, context.Context, json.RawMessage) (any, error) { return nil, nil })
	}()
	if _, ok := nodeBindings[planted]; ok {
		t.Fatalf("the table holds %s", planted)
	}
}

// The methods that moved from handleMethod's switch into the table answer through Node.handle as the switch had them
// answer: the same result and error, for params they take and refuse; before is the switch's case as it was. Calls
// with effects use params refused before anything runs. clipboard.get is only looked up: answering it reads the clipboard.
func TestMethodsMovedToTheTableAnswerAsBefore(t *testing.T) {
	moved := []methodName{"sessions.history", "workspace.naming.resolve", "node.doctor", "node.doctor.fix", proto.MethodRoutineCheck,
		proto.MethodSecretRun, proto.MethodSecretStage, "screen.helper_install", proto.MethodModelHTTP, proto.MethodModelRun,
		methodClipboardGet, methodClipboardSet, proto.MethodMachineProcessKill, proto.MethodMachineServiceAction}
	for _, m := range moved {
		if nodeBindings[m] == nil {
			t.Errorf("%s is not in the method table", m)
		}
	}

	type handler = func(*Node, context.Context, json.RawMessage) (any, error)
	plain := func() *Node { return &Node{} }

	for _, tc := range []struct {
		method methodName
		params string
		node   func() *Node
		before handler
		want   string // the error both answer ("": none)
	}{
		{"sessions.history", `{"since":"2026-01-01T00:00:00Z","source":"runtime","limit":1}`, plain,
			func(n *Node, ctx context.Context, p json.RawMessage) (any, error) { return n.sessionsHistory(ctx, p) }, ""},
		{"sessions.history", `{"since":`, plain,
			func(n *Node, ctx context.Context, p json.RawMessage) (any, error) { return n.sessionsHistory(ctx, p) }, "sessions.history: malformed params"},
		{"workspace.naming.resolve", `{`, plain, localRPC((*localws.Service).ResolveWorkspaceNaming), "unexpected end of JSON input"},
		{"node.doctor", `{"fix":"yes"}`, plain,
			func(n *Node, ctx context.Context, p json.RawMessage) (any, error) { return n.doctor(ctx, p, false) }, "bad node.doctor params"},
		{"node.doctor.fix", `{"fix":"yes"}`, plain,
			func(n *Node, ctx context.Context, p json.RawMessage) (any, error) { return n.doctor(ctx, p, true) }, "bad node.doctor params"},
		{proto.MethodRoutineCheck, `{"command":"","timeout":1}`, plain,
			func(_ *Node, ctx context.Context, p json.RawMessage) (any, error) { return routineCheck(ctx, p) }, "invalid routine check command or timeout"},
		{proto.MethodSecretRun, `{"password":`, plain, (*Node).secretRun, "secret.run: bad params"},
		{proto.MethodSecretStage, `{"env":`, plain,
			func(n *Node, _ context.Context, p json.RawMessage) (any, error) { return n.secretStageCall(p) }, "unexpected end of JSON input"},
		{proto.MethodModelHTTP, `{"url":1}`, plain, func(_ *Node, ctx context.Context, p json.RawMessage) (any, error) { return modelHTTP(ctx, p) }, ""},
		{proto.MethodModelRun, `{"launcher":`, plain, (*Node).modelRun, "model.run: bad params"},
		{methodClipboardSet, `{"mime":`, plain, func(_ *Node, ctx context.Context, p json.RawMessage) (any, error) { return clipshare.Set(ctx, p) }, ""},
		{proto.MethodMachineProcessKill, ``, plain, (*Node).machineProcessKill, "bad machine.process.kill params"},
		{proto.MethodMachineProcessKill, `{"pid":1,"signal":"SIGTERM"}`, plain, (*Node).machineProcessKill, "refusing to signal system or invalid PID"},
		{proto.MethodMachineServiceAction, `{"kind":"systemd"}`, plain, (*Node).machineServiceAction, ""},
		{"screen.helper_install", `{}`, plain, func(n *Node, ctx context.Context, p json.RawMessage) (any, error) {
			return n.screenMethod(ctx, "screen.helper_install", p)
		}, "no live-screen video helper on this node"},
	} {
		t.Run(string(tc.method)+" "+tc.params, func(t *testing.T) {
			// Each call has its own params: secret.run and model.run clear the ones they are handed.
			got, gotErr := tc.node().handle(t.Context(), string(tc.method), json.RawMessage(tc.params))
			want, wantErr := tc.before(tc.node(), t.Context(), json.RawMessage(tc.params))
			if !reflect.DeepEqual(got, want) || wireError(gotErr) != wireError(wantErr) {
				t.Errorf("answered %#v, %q; before %#v, %q", got, wireError(gotErr), want, wireError(wantErr))
			}
			if tc.want != "" && (gotErr == nil || gotErr.Error() != tc.want) {
				t.Errorf("error %v, want %q", gotErr, tc.want)
			}
		})
	}
}

// wireError is how an error reaches the manager: an *rpc.Error as it is, any other by its text (rpc's reply).
func wireError(err error) string {
	var coded *rpc.Error
	switch {
	case err == nil:
		return ""
	case errors.As(err, &coded):
		b, _ := json.Marshal(coded)
		return string(b)
	}
	return err.Error()
}

func TestBindSessionAdmission(t *testing.T) {
	n, _, _, _ := setNode(t)
	n.idAlias = map[string]paneAlias{"old": {id: "current"}}
	n.execution().Routes().NotePrefix("manager")
	n.execution().Routes().Advance("current", proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: "pane"}, "manager:5")
	type input struct {
		Value int64 `json:"value"`
	}
	calls := 0
	BindSession(n.methods(), "session.planted", func(ctx context.Context, a Admission, p input) (int64, error) {
		calls++
		if a.SessionID() != "current" {
			t.Errorf("admitted %q", a.SessionID())
		}
		if route, ok := sessionRouteFrom(ctx); !ok || route.ID != "pane" {
			t.Errorf("missing route: %+v", route)
		}
		return p.Value, nil
	})
	raw := json.RawMessage(`{"session_id":"old","route":{"kind":"terminal","id":"pane"},"route_epoch":"manager:5","value":9007199254740993,"future":true}`)
	if _, _, ok := n.methods().Dispatch(t.Context(), "session.planted", raw); ok {
		t.Fatal("ordinary dispatch reached a protected handler")
	}
	for _, epoch := range []string{"manager:4", "previous:99"} {
		_, err := n.handle(t.Context(), "session.planted", json.RawMessage(strings.Replace(string(raw), "manager:5", epoch, 1)))
		assertStaleRouteNone(t, err)
	}
	n.codices = newCodexRegistry()
	n.codices.config.BlockedIDs = []string{"current"}
	if _, err := n.handle(t.Context(), "session.planted", raw); rpcCode(err) != "identity_conflict" {
		t.Fatalf("blocked alias: %v", err)
	}
	n.codices.config.BlockedIDs = nil
	got, err := n.handle(t.Context(), "session.planted", raw)
	if err != nil || got != int64(9007199254740993) || calls != 1 {
		t.Fatalf("got %v, %v after %d calls", got, err, calls)
	}
}

func TestBindRejectsDuplicatesAndAliases(t *testing.T) {
	var methods Methods
	plain := func(context.Context, struct{}) (int, error) { return 1, nil }
	protected := func(context.Context, Admission, struct{}) (int, error) { return 2, nil }
	Bind(&methods, "planted", plain)
	BindSession(&methods, "session.planted", protected)
	reject := func(name string, bind func()) {
		t.Helper()
		defer func() {
			if msg, _ := recover().(string); !strings.Contains(msg, name) {
				t.Errorf("binding %q: want registration panic, got %q", name, msg)
			}
		}()
		bind()
	}
	reject("nil.handler", func() { Bind[struct{}, int](&methods, "nil.handler", nil) })
	reject("session.nil", func() { BindSession[struct{}, int](&methods, "session.nil", nil) })
	for _, name := range []string{"planted", "session.planted", nodeproto.SourceSend, nodeproto.OwnerInterrupt, nodeproto.OwnerCardAnswer, "plugin.node.x"} {
		reject(name, func() { Bind(&methods, name, plain) })
		reject(name, func() { BindSession(&methods, name, protected) })
	}
}

func TestBindDrainsAfterReplyWrite(t *testing.T) {
	n := &Node{reload: &ResidentReload{}}
	Bind(n.methods(), "planted.reply", func(context.Context, struct{}) (string, error) { return "finished", nil })
	if _, err := n.handle(t.Context(), "planted.reply", nil); err != nil || n.reload.admitted() != 0 {
		t.Fatalf("direct call did not drain: %v", err)
	}
	reader, writer := net.Pipe()
	defer writer.Close()
	defer reader.Close()
	peer := rpc.New("n", writer)
	peer.TrackReplies = true
	peer.OnRequest = n.handle
	send, end := servePeer(t, peer, false)
	defer end()
	send(`{"id":"h1","method":"planted.reply"}`)
	// Consume one byte. The synchronous pipe holds the rest of the reply in Write.
	reader.SetReadDeadline(time.Now().Add(5 * time.Second))
	var first [1]byte
	if _, err := reader.Read(first[:]); err != nil {
		t.Fatal(err)
	}
	if got := n.reload.admitted(); got != 1 {
		t.Fatalf("during reply: admitted %d, want 1", got)
	}
	line, err := bufio.NewReader(reader).ReadString('\n')
	if err != nil || !strings.Contains(line, `"result":"finished"`) {
		t.Fatalf("reply %q: %v", line, err)
	}
	waitFor(t, "reply to release admission", func() bool { return n.reload.admitted() == 0 })
}

// InstallHelper lets fakeLinkMedia (screenlink_test.go) answer screen.helper_install, driven from this file.
func (m *fakeLinkMedia) InstallHelper(context.Context, json.RawMessage) (any, error) {
	return "installed", nil
}

func TestScreenHelperInstallReachesTheInstaller(t *testing.T) {
	needsScreenLinkModule(t)
	if out, err := (&Node{media: &fakeLinkMedia{}}).handle(t.Context(), "screen.helper_install", json.RawMessage(`{}`)); err != nil || out != "installed" {
		t.Fatalf("answered %v, %v, want installed", out, err)
	}
}
