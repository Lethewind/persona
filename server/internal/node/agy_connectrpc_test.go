//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyTerminalConnectRPC(t *testing.T) {
	n := newAgyInputFixture(t, agyTestSignIn).n
	n.runtimes = newRuntimeRegistry()
	cascade := `"cascadeId":"` + agyTestID + `"`
	interaction := json.RawMessage(`{"stepIndex":2,"trajectoryId":"example"}`)
	calls := []struct {
		method, body string
		call         func(context.Context) error
	}{
		{"SendUserCascadeMessage", `{` + cascade + `,"items":[{"text":"Hello"}]}`, func(ctx context.Context) error { return n.agyTerminalDirectSend(ctx, agyTestRow, "Hello") }},
		{"CancelCascadeInvocation", `{` + cascade + `}`, func(ctx context.Context) error { return n.agyTerminalDirectCancel(ctx, agyTestRow) }},
		{"HandleCascadeUserInteraction", `{"conversationId":"` + agyTestID + `","interaction":` + string(interaction) + `}`, func(ctx context.Context) error { return n.agyTerminalDirectInteraction(ctx, agyTestRow, interaction) }},
	}
	requests := make(chan string, len(calls))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" ||
			r.Header.Get("Connect-Protocol-Version") != "1" || r.Header.Get("X-Codeium-Csrf-Token") != "fixture" ||
			r.Header.Get("X-Antigravity-Csrf-Token") != "fixture" {
			t.Error("wrong ConnectRPC request headers")
		}
		body, _ := io.ReadAll(r.Body)
		requests <- r.URL.Path + " " + string(body)
	}))
	t.Cleanup(srv.Close)
	withAgyEnv(t, strings.TrimPrefix(srv.URL, "http://"), "fixture")
	for _, c := range calls {
		if err := c.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := <-requests; got != "/exa.language_server_pb.LanguageServerService/"+c.method+" "+c.body {
			t.Errorf("%s received %s", c.method, got)
		}
	}
	rtID := agyAgent + "-" + agyTestID
	n.runtimes.owner[rtID] = &runtimeConn{ready: true, builtinAgy: true, hello: runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
		sessions: []proto.Session{{SessionID: rtID, Status: proto.StatusWorking}}}
	for _, c := range calls {
		if err := c.call(t.Context()); refusalCode(err) != notDelivered || len(requests) != 0 {
			t.Fatalf("%s reached the language server or returned the wrong refusal: %v", c.method, err)
		}
	}
}

func TestAgyTerminalPermissionModeAdvertising(t *testing.T) {
	n := &Node{}
	caps := &proto.SessionCapabilities{Send: true}
	n.agyPaneControls(&proto.Session{Capabilities: caps}, agyTestRow)
	if caps.Modes == nil || !*caps.Modes || caps.PermissionModes != proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan) {
		t.Fatalf("wrong terminal permission capabilities: %+v", caps)
	}
}
