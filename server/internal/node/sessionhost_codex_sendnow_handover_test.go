//go:build !windows && (!node_shard || node_session)

package node

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// TestCodexRunnerHandoverCarriesSendNowDoubt drives the real serialized
// runner handoff and restore path with a synthetic persistent queue: A steers
// the first entry but its delete fails (uncertain delivery), hands the runner
// over, and B must only finish the removal on retry — never steer twice — while
// the next queued entry survives.
func TestCodexRunnerHandoverCarriesSendNowDoubt(t *testing.T) {
	fakeCodexHome(t, codexHandoverTestThread)
	wire := t.TempDir()
	t.Setenv("PERSONA_FAKE_CODEX_HANDOVER", wire)
	t.Setenv("PERSONA_FAKE_CODEX_HANDOVER_THREAD", codexHandoverTestThread)
	t.Setenv("PERSONA_FAKE_CODEX_QUEUE", `[
{"id":"qa","clientUserMessageId":"client-qa","input":[{"type":"text","text":"first"}]},
{"id":"qb","clientUserMessageId":"client-qb","input":[{"type":"text","text":"second"}]}
]`)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec " + shellQuote(exe) + " -test.run='^TestFakeCodexHandoverAppServer$'\n"
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), "bin", "codex"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := shortTempDir(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	logs := &syncBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("node log:\n%s\napp-server read:\n%s", logs.String(), readFileOrEmpty(filepath.Join(wire, "in.jsonl")))
		}
	})

	a := codexTestNode(t)
	a.dir = dir
	a.logger = log.New(logs, "A ", 0)
	fhA := withFakeHub(t, a)
	fhA.setCatalog("launch", nil)
	t.Cleanup(func() { a.gates().Close() })

	execution := modelExecution{StartupContext: ctx, Strict: true}
	execution.Source.Role, execution.Source.Routine = "routine", "job"
	p, err := a.spawnAssistantAppServer("codex", "", t.TempDir(), "codex", false, false, "readonly", execution)
	if err != nil {
		t.Fatal(err)
	}
	if p.RunnerProc() == nil || p.RunnerProc().Runtime() != runnerRuntimeCodex {
		t.Fatalf("not runner-hosted: %+v", p.RunnerProc())
	}
	c := p.Codex()
	key := c.StartedWith().Key
	t.Cleanup(func() { _, _ = noderunner.Reclaim(context.Background(), dir, key) })
	waitWithin(t, 20*time.Second, "A thread started", func() bool {
		thread, _ := c.Thread()
		return thread == codexHandoverTestThread
	})
	a.codexNotified(c, "turn/started", json.RawMessage(`{"threadId":"`+codexHandoverTestThread+`","turn":{"id":"turn-1"}}`))
	c.RememberQueue(ctx, codexHandoverTestThread)
	_, revision, _ := c.ProjectCodexQueue(codexHandoverTestThread, codexHandoverTestThread, codexQueueCacheTTL, func() {})
	ctx = context.WithValue(ctx, queueRevisionKey{}, revision)

	// First Send now steers qa; the scripted first delete fails, so delivery is uncertain.
	err = a.assistantSendNow(ctx, codexHandoverTestThread)
	if refusalCode(err) != "send_now_in_doubt" {
		t.Fatalf("A send now = %v, want send_now_in_doubt", err)
	}

	// Real runner handoff: applied cursor, then the serialized adapter blob.
	cursor, ok := p.RunnerProc().HandOff(runnerHandoverWithin)
	if !ok {
		t.Fatal("the runner was not handed over")
	}
	blob, err := codexRunner{agent: runnerRuntimeCodex}.handOff(dir, p, cursor)
	if err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.processes.Forget(p.ID(), "", a.processes.Session(p.ID()))
	a.processes.Forget(key, "", a.processes.Session(key))
	a.mu.Unlock()
	p.Gone()

	b := codexTestNode(t)
	b.dir = dir
	b.logger = log.New(logs, "B ", 0)
	fhB := withFakeHub(t, b)
	fhB.setCatalog("launch", nil)
	t.Cleanup(func() { b.gates().Close() })

	listed, err := runnerSessionHost{dataDir: dir}.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var entry sessionhost.Hosted
	for _, e := range listed {
		if string(e.Conv) == key {
			entry = e
		}
	}
	if entry.Conv == "" || entry.Runtime != runnerRuntimeCodex {
		t.Fatalf("runner of %s not listed: %+v", key, listed)
	}
	entry.AdapterBlob, entry.OutSeq, entry.InSeq = blob, cursor, nodeassistant.InputsWritten(entry.Conv)
	stream, err := runnerSessionHost{dataDir: dir}.Attach(ctx, entry.Ref(), entry.Cursor())
	if err != nil {
		t.Fatal(err)
	}
	// Production adoption enters through restoreRunner, which publishes the
	// rebuilt process; calling the runtime restore directly skips that registry.
	if !b.restoreRunner(ctx, runnerSessionHost{dataDir: dir}, entry, stream) {
		t.Fatal("restoreRunner failed")
	}
	q, err := b.assistantQueueProc(codexHandoverTestThread)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		q.Stop()
		select {
		case <-q.Exited():
		case <-time.After(15 * time.Second):
		}
	})

	submission, message, steerUnknown := q.Codex().DoubtedSend(codexHandoverTestThread)
	if steerUnknown || submission != "qa" || message != "client-qa" {
		t.Fatalf("B did not receive the pending removal identity: %v %q %q", steerUnknown, submission, message)
	}

	// Retry on B reconciles the already-steered qa; it must not steer again.
	if err := b.assistantSendNow(ctx, codexHandoverTestThread); err != nil {
		t.Fatalf("B reconciliation = %v", err)
	}

	var page struct {
		Data []map[string]any `json:"data"`
	}
	if err := q.Codex().Call(ctx, "thread/queue/list", map[string]any{"threadId": codexHandoverTestThread}, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Data) != 1 || page.Data[0]["id"] != "qb" {
		t.Fatalf("next queued item lost or wrong: %#v", page.Data)
	}

	var steers, deletes int
	for _, w := range codexHandoverWires(wire) {
		switch w.Method {
		case "turn/steer":
			steers++
		case "thread/queue/delete":
			deletes++
		}
	}
	if steers != 1 {
		t.Fatalf("turn/steer count across handover = %d, want 1", steers)
	}
	if deletes != 2 {
		t.Fatalf("queue delete count = %d, want 2 (one failed on A, one completed on B)", deletes)
	}
}

// Old adapter snapshots (no Send-now doubt field) decode without a version
// bump and restore with no pending identity.
func TestCodexHandoverOldSnapshotWithoutDoubt(t *testing.T) {
	old := []byte(`{"v":1,"agent":"codex","proc":{"conv":"0195aaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"},
"key":"proc-0123456789abcdef","thread_id":"thread-1"}`)
	var h codexHandover
	if err := json.Unmarshal(old, &h); err != nil {
		t.Fatal(err)
	}
	if h.SendNowDoubt != nil {
		t.Fatalf("old snapshot decoded doubt state: %+v", h.SendNowDoubt)
	}
	var raw map[string]any
	if err := json.Unmarshal(old, &raw); err != nil {
		t.Fatal(err)
	}
	if _, present := raw["send_now_doubt"]; present {
		t.Fatalf("old snapshot unexpectedly carries doubt state: %v", raw["send_now_doubt"])
	}
}

// The legacy removal field is a delete authorization. A missing steer
// receipt must survive a round trip without granting it to older readers.
func TestCodexHandoverUnacknowledgedSteer(t *testing.T) {
	pending := agentexec.CodexLink{SendNowSubmission: "qa", SendNowMessage: "ca", SendNowUnknown: true}
	raw, err := json.Marshal(newSendNowDoubt(pending))
	if err != nil {
		t.Fatal(err)
	}
	var wire codexHandoverSendNowDoubt
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	var got agentexec.CodexLink
	if wire.restore(&got); wire.SubmissionID != "" || !reflect.DeepEqual(got, pending) {
		t.Fatalf("handover=%s restored=%+v", raw, got)
	}
}
