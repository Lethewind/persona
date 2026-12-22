package codexapptest

import (
	"cmp"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// Bus models the window behind the Desktop IPC protocol. The fixture owns mutable settings.
type Bus struct {
	Owned                  string
	Holds                  func(map[string]any) bool
	Turns, Stops, Settings chan map[string]any
	Asked                  chan bool
	Update                 func(map[string]any) (string, bool)
	Read                   func() (string, *string)
}

func ServeBus(t *testing.T, home string, l net.Listener, bus Bus) {
	t.Helper()
	// The home of an App: its sidebar state is there (on Windows the bus is found only next to one). A test that
	// wants another writes its own.

	if err := os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go bus.serve(conn)
		}
	}()
}

func busWrite(conn net.Conn, v any) {
	b, _ := json.Marshal(v)
	head := make([]byte, 4)
	binary.LittleEndian.PutUint32(head, uint32(len(b)))
	conn.Write(append(head, b...))
}

func busRead(conn net.Conn) (map[string]any, error) {
	head := make([]byte, 4)
	if _, err := io.ReadFull(conn, head); err != nil {
		return nil, err
	}
	b := make([]byte, binary.LittleEndian.Uint32(head))
	if _, err := io.ReadFull(conn, b); err != nil {
		return nil, err
	}
	var m map[string]any
	return m, json.Unmarshal(b, &m)
}

func (b Bus) serve(conn net.Conn) {
	defer conn.Close()
	for {
		m, err := busRead(conn)
		if err != nil {
			return
		}
		id, _ := m["requestId"].(string)
		method, _ := m["method"].(string)
		version, _ := m["version"].(float64)
		params, _ := m["params"].(map[string]any)
		ok := func(result any) {
			busWrite(conn, map[string]any{"type": "response", "requestId": id, "resultType": "success", "method": method, "handledByClientId": "window", "result": result})
		}
		fail := func() {
			busWrite(conn, map[string]any{"type": "response", "requestId": id, "resultType": "error", "error": "no-client-found"})
		}
		switch {
		case m["type"] == "client-discovery-response":
			select { // one is enough to tell; a later connection's must not hold the bus
			case b.Asked <- true:
			default:
			}
		case method == "initialize":
			ok(map[string]any{"clientId": "persona"})
			busWrite(conn, map[string]any{"type": "client-discovery-request", "requestId": "q1", "request": map[string]any{"method": "ide-context"}})
		case method == "thread-owner-discovery" && version == 1 && b.Holds(params):
			ok(map[string]any{"supportsUntrustedAppInput": true})
		case method == "thread-follower-start-turn" && version == 2 && m["targetClientId"] == "window" && b.Holds(params):
			b.Turns <- params
			ok(map[string]any{"result": map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}}})
		case method == "thread-follower-interrupt-turn" && version == 4 && m["targetClientId"] == "window" && params["conversationId"] == b.Owned:
			b.Stops <- params
			ok(map[string]any{"interruptedTurnId": "turn-1", "ok": true})
		case method == "thread-follower-update-thread-settings" && version == 2 && m["targetClientId"] == "window" && b.Holds(params):
			b.Settings <- params
			refuse, applied := b.Update(params)
			if refuse != "" {
				busWrite(conn, map[string]any{"type": "response", "requestId": id, "resultType": "error", "error": refuse})
				continue
			}
			ok(map[string]any{"applied": applied})
		case method == "thread-follower-read-model-settings" && version == 1 && m["targetClientId"] == "window" && b.Holds(params):
			mod, e := b.Read()
			mod = cmp.Or(mod, "gpt-x")
			ok(map[string]any{"settings": map[string]any{"model": mod, "reasoningEffort": e, "modelProvider": "openai"}})
		default:
			fail()
		}
	}
}
