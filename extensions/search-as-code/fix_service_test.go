package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// A machine filter naming the hub's own computer by the name the hub lists it under keeps the hub's sessions in
// the vector stage, as it does in the keyword search (they carry no machine id).
func TestVectorStageKeepsHubComputerNamedByAlias(t *testing.T) {
	tf := newTestFleet(t)
	ctx := context.Background()
	tf.f.host = "studio-host"
	tf.f.lister = &fakeLister{machines: []hubMachine{
		{ID: "studio", Name: "Studio", Online: true, Kind: "local", Hostname: "studio-host"},
		{ID: "m-1a2b", Name: "Laptop 2", Online: true, Kind: "link", Hostname: "laptop-host"},
	}}
	tf.f.knownAt = time.Time{}
	tf.f.setSelected([]string{"studio", "m-1a2b"})
	st := &State{SessionDirs: []string{tf.hubDir}}

	a := newApp(t.TempDir())
	a.fleet = tf.f
	a.vec.configure(a.store.dir, semanticHash, "", "")
	if err := a.vec.refresh(ctx, st, tf.f); err != nil {
		t.Fatal(err)
	}
	for _, filter := range []string{"Studio", "studio", "hub"} {
		prog, err := CompileProgram(CompileInput{Query: "quota machine:" + filter})
		if err != nil {
			t.Fatal(err)
		}
		targets := filterTargets(tf.f.targets(ctx), programMachine(prog))
		if len(targets) != 1 || !targets[0].Local {
			t.Fatalf("%q: targets %+v", filter, targets)
		}
		sem := a.vec.hints(ctx, st, tf.f, prog, t0, targets)
		if _, ok := sem.hints[""]["sess-hub-1"]; !ok {
			t.Fatalf("%q: the hub's sessions are dropped from the vector stage: %v", filter, sem.hints)
		}
	}
}

// A read-only vector service (the MCP server) loads the index again once the owning process has saved it.
func TestReadOnlyVectorIndexReloadsWhenSaved(t *testing.T) {
	sessions := t.TempDir()
	writeSession(t, sessions, "sess-ws", "/w/chat", "the websocket keeps reconnecting after deploys", "added jittered backoff", t0.Add(-time.Hour))
	st := &State{SessionDirs: []string{sessions}}
	data := t.TempDir()

	reader := newVecService()
	reader.readOnly = true
	reader.configure(data, semanticHash, "", "")
	prog, _ := CompileProgram(CompileInput{Query: "websockets reconnects"})
	if sem := reader.hints(context.Background(), st, nil, prog, t0, nil); len(sem.hints[""]) != 0 {
		t.Fatalf("no index yet: %v", sem.hints)
	}

	owner := newVecService()
	owner.configure(data, semanticHash, "", "")
	if err := owner.refresh(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	if sem := reader.hints(context.Background(), st, nil, prog, t0, nil); sem.hints[""]["sess-ws"].SessionID != "sess-ws" {
		t.Fatalf("the saved index is loaded: %v", sem.hints)
	}

	// A later save with another session is picked up too.
	writeSession(t, sessions, "sess-ws2", "/w/chat2", "websocket reconnecting storms again", "capped retries", t0.Add(-time.Hour))
	if err := owner.refresh(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	if sem := reader.hints(context.Background(), st, nil, prog, t0, nil); sem.hints[""]["sess-ws2"].SessionID != "sess-ws2" {
		t.Fatalf("the second save is loaded: %v", sem.hints)
	}
}

// The MCP server embeds the query before it takes the store's exclusive cross-process lock.
func TestMCPSearchEmbedsOutsideTheStoreLock(t *testing.T) {
	data := t.TempDir()
	var calls, lockedDuringEmbed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if f, err := os.OpenFile(filepath.Join(data, ".search_as_code.lock"), os.O_CREATE|os.O_RDWR, 0o600); err == nil {
			if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
				lockedDuringEmbed.Add(1)
			} else {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			}
			f.Close()
		}
		var in struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		var out []item
		for i, s := range in.Input {
			v := []float32{0, 0, 1}
			if strings.Contains(s, "timeout") || strings.Contains(s, "超时") {
				v = []float32{1, 0, 0}
			}
			out = append(out, item{Index: i, Embedding: v})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
	}))
	defer srv.Close()

	sessions := t.TempDir()
	writeSession(t, sessions, "sess-en", "/w/en", "the request hits a timeout under load", "raise the pool size", t0)
	writeSession(t, sessions, "sess-x", "/w/x", "unrelated", "nothing", t0)
	a := newApp(data)
	if err := a.db().update(func(s *State, _ time.Time) error {
		s.SessionDirs = []string{sessions}
		s.Semantic, s.EmbedURL, s.EmbedModel = semanticEndpoint, srv.URL+"/v1/", "bge-m3"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a.vec.configure(data, semanticEndpoint, srv.URL+"/v1/", "bge-m3")
	if err := a.vec.refresh(context.Background(), &State{SessionDirs: []string{sessions}}, nil); err != nil {
		t.Fatal(err)
	}
	before := calls.Load()

	m := &mcpServer{store: a.db()}
	out, err := m.call("sac_session_search", map[string]any{"query": "请求超时"})
	if err != nil {
		t.Fatal(err)
	}
	res := out.(*ExecutionResult)
	if len(res.Hits) != 1 || res.Hits[0].SessionID != "sess-en" || !res.Semantic {
		t.Fatalf("the MCP search fuses the hub's vectors: %+v", res.Hits)
	}
	if calls.Load() != before+1 {
		t.Fatalf("one query embedding per search, got %d", calls.Load()-before)
	}
	if lockedDuringEmbed.Load() != 0 {
		t.Fatal("the query was embedded while the store's exclusive lock was held")
	}
	var recorded int
	_ = a.db().read(func(s *State) { recorded = len(s.History) })
	if recorded != 1 {
		t.Fatalf("the run is recorded: %d", recorded)
	}
}
