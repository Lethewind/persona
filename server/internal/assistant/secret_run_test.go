//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/secrets"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// secret_run (secrets/secret_run.go) and the hardening of cards with secret fields that came with it (#1137). The password is a made-up value; every test checks it never shows up where it must not.
const testPassword = "hunter2-SECRET-xyz"

// secretRig is a manager with the fleet on, the assistant's computer "server" and the target "mac" (a desktop machine), a node there that answers secret.run, and everything the manager writes, logs or tells kept for a look.
type secretRig struct {
	t                *testing.T
	s                *Service
	f                *fakeHub
	mem              *fleetMem
	mu               sync.Mutex
	logs             strings.Builder
	checks, owner    int
	runs             []proto.SecretRunParams
	checkErr, runErr error
	results          func(p proto.SecretRunParams) []proto.SecretRunResult // the node's results (nil: each command exits 0, echoing the password)
	ended, resolved  []string                                              // what channels (fleetEnded) and assistant (InteractionResolved) were told, as JSON
}

// newSecretRig is a secretRig on store st (nil: its in-memory interactions table, mem).
func newSecretRig(t *testing.T, st Store) *secretRig {
	t.Helper()
	r := &secretRig{t: t, f: newFakeHub(), mem: newFleetMem()}
	r.f.sessions["server"], r.f.sessions["mac"] = nil, nil
	r.f.devices = []Device{{ID: "server", Name: "Server", Online: true, Reachable: true}, {ID: "mac", Name: "Mac mini", Online: true, Reachable: true}}
	r.f.answerNode(proto.MethodSecretRun, r.node)
	r.f.answerApp(AppInteractions, assistantwire.InteractionsOwnerAction, func(json.RawMessage) (any, error) {
		r.mu.Lock()
		r.owner++
		r.mu.Unlock()
		return map[string]any{}, nil
	})
	d := newFleetDevs()
	d.add("server", "Server")
	d.add("mac", "Mac mini")
	if st == nil {
		st = r.mem
	}
	r.s = withSettings(t, r.f, New(Options{Hub: r.f, Store: func() Store { return st }, Logf: r.logf, Devices: d}))
	setSettings(t, r.s, func(v *Settings) { off := false; v.ToolFolding = &off }) // legacy secret_run flow fixture (#23568)
	r.s.fleetEnded = func(ix proto.Interaction, res *proto.Resolution) {
		b, _ := json.Marshal(map[string]any{"ix": ix, "resolution": res})
		r.mu.Lock()
		r.ended = append(r.ended, string(b))
		r.mu.Unlock()
	}
	r.s.ixResolved = func(ir InteractionResolved) {
		b, _ := json.Marshal(ir)
		r.mu.Lock()
		r.resolved = append(r.resolved, string(b))
		r.mu.Unlock()
	}
	return r
}
func (r *secretRig) logf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fmt.Fprintf(&r.logs, format+"\n", args...)
}

// node is the node on "mac" answering secret.run (under the fake hub's lock).
func (r *secretRig) node(machine string, params json.RawMessage) (any, error) {
	if machine != "mac" {
		return nil, errors.New("not the target")
	}
	var p proto.SecretRunParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if p.Check {
		r.checks++
		return map[string]any{"ok": true}, r.checkErr
	}
	r.runs = append(r.runs, p)
	if r.runErr != nil {
		return nil, r.runErr
	}
	var results []proto.SecretRunResult
	if r.results != nil {
		results = r.results(p)
	} else {
		for _, c := range p.Commands { // a node that echoes something else and lets the password through: masked again
			results = append(results, proto.SecretRunResult{Command: "echoed " + c, Output: "got:" + string(p.Password)})
		}
	}
	return proto.SecretRunAnswer{Results: results}, nil
}
func (r *secretRig) counts() (checks, runs, owner int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checks, len(r.runs), r.owner
}

// wantNoRun fails when the node ran anything.
func (r *secretRig) wantNoRun() {
	r.t.Helper()
	if _, runs, _ := r.counts(); runs != 0 {
		r.t.Fatalf("the node ran %d times", runs)
	}
}

// call runs secret_run as the main conversation on "server" calls it; its result comes on the channel.
func (r *secretRig) call(args string) chan proto.ToolResult {
	ctx, cancel := context.WithCancel(context.Background())
	r.t.Cleanup(cancel)
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- r.s.Tool(ctx, ToolCall{Name: "secret_run", MachineID: "server", SessionID: "s1", Arguments: json.RawMessage(args)})
	}()
	return done
}

// card waits until the call's card is on the queue the apps answer and they were told of it.
func (r *secretRig) card() proto.Interaction {
	r.t.Helper()
	var ix proto.Interaction
	waitFor(r.t, "the password card on the queue", func() bool {
		qs := r.s.pendingQuestions()
		if len(qs) != 1 {
			return false
		}
		got, ok := r.s.pendingIx(qs[0].ID)
		ix = got
		return ok
	})
	waitAnnounced(r.t, r.f, ix.ID)
	return ix
}

// waitAnnounced waits until the hub was told of card id (fleet.interaction), as the apps learn of it. The card is on
// the queue a moment before: its history row is written in between, and an answer given before that row exists is
// recorded nowhere (FinishInteraction updates a pending row), so the history would keep the card pending.
func waitAnnounced(t *testing.T, f *fakeHub, id string) {
	t.Helper()
	waitFor(t, "the card told to the apps", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, e := range f.told {
			var p assistantwire.FleetInteraction
			if e.event == assistantwire.EventFleetInteraction && json.Unmarshal(e.params, &p) == nil && p.Interaction.ID == id {
				return true
			}
		}
		return false
	})
}

// post answers card id through the route the hub relays the apps' answers to.
func (r *secretRig) post(id, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.s.fleetHandler(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+id+"/resolve", strings.NewReader(body)))
	return w
}

// outcome is the call's JSON result.
func (r *secretRig) outcome(done chan proto.ToolResult) (secrets.RunOutcome, string) {
	r.t.Helper()
	select {
	case res := <-done:
		text := resultText(res)
		if res.IsError {
			r.t.Fatalf("secret_run failed: %s", text)
		}
		var out secrets.RunOutcome
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			r.t.Fatalf("result %q: %v", text, err)
		}
		return out, text
	case <-time.After(5 * time.Second):
		r.t.Fatal("secret_run did not return")
		return secrets.RunOutcome{}, ""
	}
}

// noLeak fails when any of the values shows up in what the manager kept, logged or told, or in extra.
func (r *secretRig) noLeak(extra string, values ...string) {
	r.t.Helper()
	r.mem.fmu.Lock()
	kept, _ := json.Marshal(map[string]any{"records": r.mem.recs, "resolutions": r.mem.res})
	r.mem.fmu.Unlock()
	r.f.mu.Lock()
	told, _ := json.Marshal(map[string]any{"snapshots": r.f.snaps, "pushes": r.f.pushes, "events": r.f.events, "app_calls": r.f.appCalls})
	var tells []string
	for _, t := range r.f.told {
		tells = append(tells, t.event+" "+string(t.params))
	}
	var calls []string
	for _, c := range r.f.calls {
		calls = append(calls, c.Method+" "+string(c.Params))
	}
	r.f.mu.Unlock()
	r.mu.Lock()
	sinks := map[string]string{
		"the interactions table": string(kept), "the logs": r.logs.String(), "the channels": strings.Join(r.ended, "\n"),
		"the answered cards": strings.Join(r.resolved, "\n"), "the hub's events": strings.Join(tells, "\n"), "the hub": string(told),
		"the device calls": strings.Join(calls, "\n"), "the result": extra,
	}
	r.mu.Unlock()
	for where, text := range sinks {
		for _, v := range values {
			if strings.Contains(text, v) {
				r.t.Errorf("%q is in %s: %s", v, where, text)
			}
		}
	}
}

const secretArgs = `{"machine":"Mac mini","purpose":"Install the launch daemon for the backup job",` +
	`"commands":["sudo -S -k -p '' launchctl bootstrap system /Library/LaunchDaemons/com.example.backup.plist","echo done && true"]}`

// The whole run: the card says what will run, the user's password reaches the target's node and nothing else, the
// Agent gets exit codes and masked output, and a second answer runs nothing again.
func TestSecretRunRunsWithAPasswordNothingElseSees(t *testing.T) {
	r := newSecretRig(t, nil)
	done := r.call(secretArgs)
	ix := r.card()
	if ix.Kind != proto.IxPermission || ix.ToolName != "secret_run" || ix.MachineID != "server" || ix.SessionID != "s1" {
		t.Fatalf("card = %+v", ix)
	}
	if len(ix.Fields) != 1 || ix.Fields[0].Key != "password" || !ix.Fields[0].Secret || ix.Fields[0].Label == "" || ix.Fields[0].Placeholder == "" {
		t.Fatalf("fields = %+v", ix.Fields)
	}
	if got := ix.ExpiresAt.Sub(ix.CreatedAt); got != ownerCardMaxWait {
		t.Fatalf("the unseen card lives %v, want %v", got, ownerCardMaxWait)
	}
	if ix.SeenTTLSeconds != int(secretRunCardWait.Seconds()) {
		t.Fatalf("seen_ttl_seconds = %d, want %d", ix.SeenTTLSeconds, int(secretRunCardWait.Seconds()))
	}
	var input struct {
		Machine     string   `json:"machine"`
		MachineName string   `json:"machine_name"`
		Purpose     string   `json:"purpose"`
		Delivery    string   `json:"delivery"`
		Commands    []string `json:"commands"`
	}
	_ = json.Unmarshal(ix.ToolInput, &input)
	if input.Machine != "mac" || input.MachineName != "Mac mini" || input.Delivery != "stdin" || len(input.Commands) != 2 ||
		input.Purpose != "Install the launch daemon for the backup job" {
		t.Fatalf("tool_input = %s", ix.ToolInput)
	}
	for _, want := range []string{"Mac mini", "Install the launch daemon", "\n$ sudo -S -k -p '' launchctl bootstrap system", "\n$ echo done && true"} {
		if !strings.Contains(ix.Summary, want) {
			t.Fatalf("summary %q lacks %q", ix.Summary, want)
		}
	}
	if w := r.post(ix.ID, `{"allow":true,"values":{"password":"`+testPassword+`","note":"undeclared-SECRET-abc"}}`); w.Code != http.StatusOK {
		t.Fatalf("answer: %d %s", w.Code, w.Body)
	}
	out, text := r.outcome(done)
	if out.Status != secrets.StatusRan || out.Machine != "Mac mini" || len(out.Results) != 2 || !strings.Contains(out.Message, "Ran 2 commands on Mac mini") {
		t.Fatalf("outcome = %s", text)
	}
	if r0 := out.Results[0]; r0.Command != input.Commands[0] || r0.Output != "" || !r0.OutputWithheld {
		t.Fatalf("result 0 = %+v, want the approved command and its output withheld (it held the password)", r0)
	}
	if !strings.Contains(out.Message, "output of command 1, 2 was withheld") {
		t.Fatalf("message %q does not say the output was withheld", out.Message)
	}
	if !strings.Contains(text, "echo done && true") {
		t.Fatalf("the result escapes the command: %s", text)
	}
	r.mu.Lock()
	run := r.runs[0]
	r.mu.Unlock()
	if string(run.Password) != testPassword || run.TimeoutMS != 300_000 || len(run.Commands) != 2 || run.Commands[1] != "echo done && true" {
		t.Fatalf("the node got %+v", run)
	}
	// One use: the same card answered again is the first answer again, and nothing runs a second time.
	if w := r.post(ix.ID, `{"allow":true,"values":{"password":"another-SECRET-pw"}}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"already":true`) {
		t.Fatalf("second answer: %d %s", w.Code, w.Body)
	} else if strings.Contains(w.Body.String(), testPassword) {
		t.Fatalf("the second answer's reply carries the password: %s", w.Body)
	}
	if checks, runs, _ := r.counts(); checks != 1 || runs != 1 {
		t.Fatalf("checks %d, runs %d; want 1 and 1", checks, runs)
	}
	status, kept, _ := r.mem.InteractionOutcome(context.Background(), ix.ID)
	if status != "resolved" || kept == nil || kept.Values["password"] != redactedValue || len(kept.Values) != 1 {
		t.Fatalf("history: %s %+v", status, kept)
	}
	waitFor(t, "the answer told to the assistant", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.resolved) > 0
	})
	b64 := base64.StdEncoding.EncodeToString([]byte(testPassword))
	r.noLeak(text, testPassword, "undeclared-SECRET-abc", "another-SECRET-pw")
	r.f.mu.Lock()
	for _, c := range r.f.calls {
		if strings.Contains(string(c.Params), b64) && !(c.Method == proto.MethodSecretRun && strings.Contains(string(c.Params), `"commands"`)) {
			t.Errorf("the password went in %s %s", c.Method, c.Params)
		}
	}
	r.f.mu.Unlock()
}

// The same run on a real interactions table: neither the card nor its answer keeps the password.
func TestSecretRunKeepsNoPasswordInPostgres(t *testing.T) {
	database := viewErrorsDB(t) // the test database (skipped without one)
	r := newSecretRig(t, database)
	done := r.call(secretArgs)
	ix := r.card()
	if w := r.post(ix.ID, `{"allow":true,"values":{"password":"`+testPassword+`","note":"undeclared-SECRET-abc"}}`); w.Code != http.StatusOK {
		t.Fatalf("answer: %d %s", w.Code, w.Body)
	}
	if out, text := r.outcome(done); out.Status != secrets.StatusRan {
		t.Fatalf("outcome = %s", text)
	}
	recs, err := database.Interactions(context.Background(), "server", "s1", 50)
	if err != nil {
		t.Fatal(err)
	}
	status, kept, err := database.InteractionOutcome(context.Background(), ix.ID)
	if err != nil {
		t.Fatal(err)
	}
	if status != "resolved" || kept == nil || kept.Values["password"] != redactedValue {
		t.Fatalf("history: %s %+v", status, kept)
	}
	stored, _ := json.Marshal(map[string]any{"records": recs, "resolution": kept})
	if !strings.Contains(string(stored), ix.ID) {
		t.Fatalf("the card is not in the table: %s", stored)
	}
	for _, v := range []string{testPassword, "undeclared-SECRET-abc"} {
		if strings.Contains(string(stored), v) {
			t.Fatalf("%q is in the interactions table: %s", v, stored)
		}
	}
}

// Not filled in in time after being viewed: expired, and the node never runs anything.
func TestSecretRunExpiresWithoutRunning(t *testing.T) {
	shorten(t, &secretRunCardWait, 25*time.Millisecond)
	r := newSecretRig(t, nil)
	done := r.call(secretArgs)
	ix := r.card()
	// Before the user sees the card, it must not expire after secretRunCardWait.
	select {
	case res := <-done:
		t.Fatalf("unseen card expired early: %s", resultText(res))
	case <-time.After(350 * time.Millisecond):
	}
	// Once viewed in the app, the countdown starts and expires it.
	if !r.s.markInteractionSeen(context.Background(), ix.ID) {
		t.Fatal("markInteractionSeen returned false")
	}
	out, text := r.outcome(done)
	if out.Status != secrets.StatusExpired || len(out.Results) != 0 {
		t.Fatalf("outcome = %s", text)
	}
	r.wantNoRun()
	if status, _, _ := r.mem.InteractionOutcome(context.Background(), ix.ID); status != "expired" {
		t.Fatalf("history: %s", status)
	}
}

// Declined on the phone: declined, nothing ran.
func TestSecretRunDeclined(t *testing.T) {
	r := newSecretRig(t, nil)
	done := r.call(secretArgs)
	ix := r.card()
	if w := r.post(ix.ID, `{"allow":false}`); w.Code != http.StatusOK {
		t.Fatalf("decline: %d %s", w.Code, w.Body)
	}
	if out, text := r.outcome(done); out.Status != secrets.StatusDeclined {
		t.Fatalf("outcome = %s", text)
	}
	r.wantNoRun()
}

// Closed on the phone ("hand back to computer", a client that only closes it) before the deadline: declined, nothing
// ran.
func TestSecretRunDismissedIsDeclined(t *testing.T) {
	r := newSecretRig(t, nil)
	done := r.call(secretArgs)
	ix := r.card()
	if w := r.post(ix.ID, `{"dismiss":true}`); w.Code != http.StatusOK {
		t.Fatalf("dismiss: %d %s", w.Code, w.Body)
	}
	if out, text := r.outcome(done); out.Status != secrets.StatusDeclined || !strings.Contains(out.Message, "closed the password card") {
		t.Fatalf("outcome = %s", text)
	}
	r.wantNoRun()
}

// A dismiss that comes after the deadline from something other than the manager's own timer (the hub's queue, when the
// manager does not keep the cards) is the card expiring, not the user closing it.
func TestSecretRunDismissAfterTheDeadlineIsExpired(t *testing.T) {
	old := secretRunCardWait
	oldMax := ownerCardMaxWait
	secretRunCardWait = 100 * time.Millisecond
	ownerCardMaxWait = 100 * time.Millisecond
	t.Cleanup(func() {
		secretRunCardWait = old
		ownerCardMaxWait = oldMax
	})
	f := newFakeHub()
	f.sessions["server"], f.sessions["mac"] = nil, nil
	f.devices = []Device{{ID: "server", Name: "Server", Online: true}, {ID: "mac", Name: "Mac mini", Online: true}}
	f.answerNode(proto.MethodSecretRun, func(string, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil })
	s := newTestService(t, f) // no fleet: the card waits for an answer through Action only
	setSettings(t, s, func(v *Settings) { off := false; v.ToolFolding = &off })
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- s.Tool(context.Background(), ToolCall{Name: "secret_run", MachineID: "server", SessionID: "s1", Arguments: json.RawMessage(secretArgs)})
	}()
	waitFor(t, "the password card", func() bool { return len(s.pendingQuestions()) == 1 })
	ix := s.pendingQuestions()[0]
	time.Sleep(time.Until(ix.ExpiresAt) + 50*time.Millisecond)
	if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: ix.ID, Answer: json.RawMessage(`{"dismiss":true}`)}); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-done:
		var out secrets.RunOutcome
		if err := json.Unmarshal([]byte(resultText(res)), &out); err != nil || out.Status != secrets.StatusExpired {
			t.Fatalf("result %q (%v), want expired", resultText(res), err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("secret_run did not return")
	}
}

// Run without the password is refused by the manager and the card stays as it was, still waiting.
func TestSecretRunAllowWithoutPasswordStaysPending(t *testing.T) {
	r := newSecretRig(t, nil)
	done := r.call(secretArgs)
	ix := r.card()
	for _, body := range []string{`{"allow":true}`, `{"allow":true,"values":{"password":"   "}}`, `{"allow":true,"values":{"note":"x"}}`} {
		if w := r.post(ix.ID, body); w.Code == http.StatusOK {
			t.Fatalf("%s was taken: %s", body, w.Body)
		}
		if _, pending := r.s.pendingIx(ix.ID); !pending {
			t.Fatalf("%s ended the card", body)
		}
	}
	select {
	case res := <-done:
		t.Fatalf("the call returned: %+v", res)
	default:
	}
	r.post(ix.ID, `{"allow":false}`)
	if out, text := r.outcome(done); out.Status != secrets.StatusDeclined {
		t.Fatalf("outcome = %s", text)
	}
	r.wantNoRun()
}

// Answers that are not the user's own on the card refuse the run: one the assistant wrote, an "Always allow" the
// manager replayed, and a replay of the history's answer (only the marker is in it).
func TestSecretRunRefusesAnswersNotTypedOnTheCard(t *testing.T) {
	yes := true
	for name, answer := range map[string]proto.Resolution{
		"assistant":  {Allow: &yes, Values: map[string]string{"password": testPassword}, AnsweredBy: proto.AnsweredByAssistant},
		"remembered": {Allow: &yes, Values: map[string]string{"password": testPassword}, Remembered: true},
		"replayed":   {Allow: &yes, Values: map[string]string{"password": redactedValue}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSecretRig(t, nil)
			done := r.call(secretArgs)
			ix := r.card()
			if err := r.s.resolve(ix.ID, answer); err != nil {
				t.Fatal(err)
			}
			out, text := r.outcome(done)
			if out.Status != secrets.StatusRefused {
				t.Fatalf("outcome = %s", text)
			}
			r.wantNoRun()
			r.noLeak(text, testPassword)
		})
	}
}

// A channel cannot fill the card in: its Run is refused before the press is used up and the card stays; its Decline
// counts.
func TestSecretRunChannelCanOnlyDecline(t *testing.T) {
	r := newSecretRig(t, nil)
	done := r.call(secretArgs)
	ix := r.card()
	yes, no := true, false
	ctx := context.Background()
	if _, err := r.s.channelResolve(ctx, "chat", ix.ID, proto.Resolution{Allow: &yes, Values: map[string]string{"password": testPassword}}, "press-1"); err == nil {
		t.Fatal("a channel's Run was taken")
	}
	if _, pending := r.s.pendingIx(ix.ID); !pending {
		t.Fatal("the refused Run ended the card")
	}
	if _, _, owner := r.counts(); owner != 0 {
		t.Fatalf("the refused Run used up the press (%d owner actions)", owner)
	}
	if res, err := r.s.channelResolve(ctx, "chat", ix.ID, proto.Resolution{Allow: &no, Values: map[string]string{"password": testPassword}}, "press-2"); err != nil {
		t.Fatal(err)
	} else if m, _ := res.(map[string]any); m["ok"] != true {
		t.Fatalf("decline = %v", res)
	}
	if out, text := r.outcome(done); out.Status != secrets.StatusDeclined {
		t.Fatalf("outcome = %s", text)
	}
	r.wantNoRun()
	r.noLeak("", testPassword)
}

// The node's results become the Agent's: the first failure (an exit code, a timeout) stops the run and says which
// command; a run that fails on the way says so; long output keeps its end.
func TestSecretRunFailures(t *testing.T) {
	long := strings.Repeat("a", 3000) + strings.Repeat("b", 3000)
	for name, c := range map[string]struct {
		results func(proto.SecretRunParams) []proto.SecretRunResult
		runErr  error
		want    []string
		check   func(t *testing.T, out secrets.RunOutcome)
	}{
		"exit": {results: func(p proto.SecretRunParams) []proto.SecretRunResult {
			return []proto.SecretRunResult{{Command: p.Commands[0]}, {Command: p.Commands[1], ExitCode: 3, Output: "no"}}
		}, want: []string{"Command 2 of 2 failed on Mac mini (exit code 3)"}},
		"timeout": {results: func(p proto.SecretRunParams) []proto.SecretRunResult {
			return []proto.SecretRunResult{{Command: p.Commands[0], ExitCode: -1, TimedOut: true}}
		}, want: []string{"Command 1 of 2", "may still be running", "check its state"}},
		"node error": {runErr: errors.New("connection lost"), want: []string{"failed after the user approved: connection lost"}},
		"output with the password": {results: func(p proto.SecretRunParams) []proto.SecretRunResult {
			return []proto.SecretRunResult{{Command: p.Commands[0], Output: "home: /Users/" + testPassword}, {Command: p.Commands[1], Output: "ok"}}
		}, check: func(t *testing.T, out secrets.RunOutcome) {
			if a, b := out.Results[0], out.Results[1]; a.Output != "" || !a.OutputWithheld || b.Output != "ok" || b.OutputWithheld {
				t.Fatalf("results %+v: want the first withheld, the second whole", out.Results)
			}
		}, want: []string{"output of command 1 was withheld"}},
		"long output": {results: func(p proto.SecretRunParams) []proto.SecretRunResult {
			return []proto.SecretRunResult{{Command: p.Commands[0], Output: long}, {Command: p.Commands[1]}}
		}, check: func(t *testing.T, out secrets.RunOutcome) {
			o := out.Results[0]
			if !o.Truncated || len([]rune(o.Output)) != secrets.OutputRunes || !strings.HasSuffix(o.Output, "b") {
				t.Fatalf("output %d runes, truncated %v", len([]rune(o.Output)), o.Truncated)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSecretRig(t, nil)
			r.results, r.runErr = c.results, c.runErr
			done := r.call(secretArgs)
			ix := r.card()
			r.post(ix.ID, `{"allow":true,"values":{"password":"`+testPassword+`"}}`)
			out, text := r.outcome(done)
			wantStatus := secrets.StatusFailed
			if c.check != nil {
				wantStatus = secrets.StatusRan
				c.check(t, out)
			}
			if out.Status != wantStatus {
				t.Fatalf("outcome = %s", text)
			}
			for _, w := range c.want {
				if !strings.Contains(out.Message, w) {
					t.Fatalf("message %q lacks %q", out.Message, w)
				}
			}
			r.noLeak(text, testPassword)
		})
	}
}

// ---- cards with secret fields (the mail account's too) ----
// The answer to a card with a secret field: the one waiting on it gets what was typed into the fields it declares,
// nothing else; the history, the channels and the assistant are told it with the secret masked.
func TestSecretFieldAnswerIsToldRedacted(t *testing.T) {
	ft := newFleetTest(t)
	var mu sync.Mutex
	var told []string
	ft.s.fleetEnded = func(ix proto.Interaction, r *proto.Resolution) {
		b, _ := json.Marshal(r)
		mu.Lock()
		told = append(told, "ended "+string(b))
		mu.Unlock()
	}
	ft.s.ixResolved = func(ir InteractionResolved) {
		b, _ := json.Marshal(ir.Resolution)
		mu.Lock()
		told = append(told, "resolved "+string(b))
		mu.Unlock()
	}
	ix := proto.Interaction{ID: "ix_mail", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, ToolName: "persona_settings",
		Fields:    []proto.Field{{Key: "name", Label: "Name"}, {Key: "password", Label: "Password", Secret: true}},
		ExpiresAt: time.Now().Add(time.Hour)}
	got := make(chan proto.Resolution, 1)
	go func() {
		r, _ := ft.s.askHub(context.Background(), ix)
		got <- r
	}()
	ft.waitPending(1)
	waitAnnounced(t, ft.f, ix.ID)
	yes := true
	if err := ft.s.resolve(ix.ID, proto.Resolution{Allow: &yes, Values: map[string]string{"name": "Work", "password": testPassword,
		"extra": "undeclared-SECRET-abc"}}); err != nil {
		t.Fatal(err)
	}
	r := <-got
	if r.Values["password"] != testPassword || r.Values["name"] != "Work" || len(r.Values) != 2 {
		t.Fatalf("the waiting call got %v", r.Values)
	}
	_, kept, _ := ft.st.InteractionOutcome(context.Background(), ix.ID)
	if kept == nil || kept.Values["password"] != redactedValue || kept.Values["name"] != "Work" || len(kept.Values) != 2 {
		t.Fatalf("history: %+v", kept)
	}
	waitFor(t, "the answer told to the assistant", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return strings.Contains(strings.Join(told, "\n"), "resolved ")
	})
	mu.Lock()
	all := strings.Join(told, "\n")
	mu.Unlock()
	if !strings.Contains(all, `"password":"\u003credacted\u003e"`) || strings.Contains(all, testPassword) || strings.Contains(all, "undeclared-SECRET-abc") {
		t.Fatalf("told: %s", all)
	}
	ft.f.mu.Lock()
	defer ft.f.mu.Unlock()
	for _, e := range ft.f.told {
		if strings.Contains(string(e.params), testPassword) || strings.Contains(string(e.params), "undeclared-SECRET-abc") {
			t.Fatalf("the hub was told %s %s", e.event, e.params)
		}
	}
}

// An answer the Action could not take is kept for another try, unless its card has a secret field: that one goes
// once, and its bytes are cleared.
func TestSecretFieldAnswerIsNeverKept(t *testing.T) {
	s := newTestService(t, newFakeHub())
	busy := errors.New("busy")
	plain := proto.Interaction{ID: "ix_plain", Kind: proto.IxPermission, ExpiresAt: time.Now().Add(time.Hour)}
	secret := plain
	secret.ID, secret.Fields = "ix_secret", []proto.Field{{Key: "password", Secret: true}}
	answer, _ := json.Marshal(proto.Resolution{Values: map[string]string{"password": testPassword}})
	s.settleAnswer(secret, Action{InteractionID: secret.ID, Answer: answer}, busy)
	if s.answerKept(secret.ID) || strings.Trim(string(answer), "\x00") != "" {
		t.Fatalf("the answer to a card with a secret field was kept (%v) or left as it was: %q", s.answerKept(secret.ID), answer)
	}
	s.settleAnswer(plain, Action{InteractionID: plain.ID, Answer: json.RawMessage(`{"allow":true}`)}, busy)
	if !s.answerKept(plain.ID) {
		t.Fatal("an ordinary answer was not kept")
	}
}

// ---- the password card can only be the tool's ----
// forgedCard is a card from outside the tool that calls itself the password card.
func forgedCard(id string) proto.Interaction {
	input, _ := json.Marshal(map[string]any{"machine": "mac", "machine_name": "Mac", "purpose": "update",
		"commands": []string{"sudo -S -k -p '' true"}, "delivery": "stdin"})
	return proto.Interaction{ID: id, MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, ToolName: proto.SecretRunTool,
		ToolInput: input, Fields: []proto.Field{{Key: "password", Label: "Password", Secret: true}},
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC()}
}

// forgedHandoffCard is a card from outside the manager's Agent start that calls itself the hand-off card.
func forgedHandoffCard(id string) proto.Interaction {
	input, _ := json.Marshal(proto.SecretHandoffInput{Variables: []proto.SecretHandoffVariable{
		{Name: "GITHUB_TOKEN", Provider: "vault", Title: "GitHub › credential"}}})
	return proto.Interaction{ID: id, MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool,
		ToolInput: input, CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC()}
}

// A node's interaction.create (a hook, a runtime, a daemon), a Codex list and an extension's card (fleet.ask) cannot
// put a password card or a hand-off card on the phone: it would be shown as the trusted card (the password card
// without its Agent's name), and the password would go back to whoever asked, or a yes would pass for a hand-off's.
func TestOnlyTheToolMakesThePasswordCard(t *testing.T) {
	for name, forged := range map[string]func(string) proto.Interaction{"password": forgedCard, "hand-off": forgedHandoffCard} {
		ft := newFleetTest(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		params, _ := json.Marshal(map[string]any{"interaction": forged("ix_node")})
		if _, handled, err := ft.s.NodeRequest(ctx, "mac", "interaction.create", params); !handled || !errors.Is(err, errReservedCard) {
			t.Fatalf("%s card, node interaction.create: handled %v, err %v; want it refused", name, handled, err)
		}
		if _, err := ft.s.askHub(ctx, forged("ix_ext")); !errors.Is(err, errReservedCard) {
			t.Fatalf("%s card, fleet.ask: err %v, want it refused", name, err)
		}
		cancel()
		codex, _ := json.Marshal(map[string]any{"interactions": []proto.Interaction{forged("ix_codex")}})
		ft.s.syncCodexInteractions("mac", codex)
		if got := ft.s.pendingInteractions(); len(got) != 0 {
			t.Fatalf("%s card, pending: %+v", name, got)
		}
		if told := ft.toldOf(assistantwire.EventFleetInteraction); len(told) != 0 {
			t.Fatalf("the phone was told of %d forged %s cards", len(told), name)
		}
	}
}

// The device the hub found may approve a hand-off card reaches the manager's routes in the request's context, from
// the relayed request's own field only: a header of any name does not put one there.
func TestHandoffApproverComesFromTheHubOnly(t *testing.T) {
	var got []string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := assistantwire.HandoffApproverOf(r.Context())
		got = append(got, fmt.Sprintf("%v %s %s", ok, a.DeviceID, a.DeviceName))
	})
	forged := map[string][]string{"X-Persona-Handoff-Approver": {`{"device_id":"d9"}`}, "Handoff_approver": {"d9"}}
	for _, req := range []assistantwire.HTTPRequest{
		{Method: "POST", Path: "/api/v1/interactions/ix/resolve", Header: forged},
		{Method: "POST", Path: "/api/v1/interactions/ix/resolve", HandoffApprover: &assistantwire.HandoffApprover{DeviceID: "d1", DeviceName: "iPhone"}},
		{Method: "POST", Path: "/api/v1/interactions/ix/resolve", HandoffApprover: &assistantwire.HandoffApprover{}},
	} {
		if _, err := serveHTTP(context.Background(), h, req, nil); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"false  ", "true d1 iPhone", "false  "}; !slices.Equal(got, want) {
		t.Fatalf("approvers %q, want %q", got, want)
	}
}

// A password with a control character (a line break: sudo would take only its first line, the rest left on stdin)
// is refused: nothing runs.
func TestSecretRunRefusesAPasswordWithAControlCharacter(t *testing.T) {
	r := newSecretRig(t, nil)
	done := r.call(secretArgs)
	ix := r.card()
	if w := r.post(ix.ID, `{"allow":true,"values":{"password":"hunter2-SECRET\nrm -rf x"}}`); w.Code != http.StatusOK {
		t.Fatalf("answer: %d %s", w.Code, w.Body)
	}
	out, text := r.outcome(done)
	if out.Status != secrets.StatusRefused || !strings.Contains(out.Message, "control character") {
		t.Fatalf("outcome = %s", text)
	}
	r.wantNoRun()
	r.noLeak(text, "hunter2-SECRET")
}

// A password longer than the node takes is refused before the run: the result says nothing ran, not that some may have.
func TestSecretRunRefusesAPasswordTooLong(t *testing.T) {
	r := newSecretRig(t, nil)
	done := r.call(secretArgs)
	ix := r.card()
	long := strings.Repeat("x", proto.SecretRunMaxPassword+1)
	if w := r.post(ix.ID, `{"allow":true,"values":{"password":"`+long+`"}}`); w.Code != http.StatusOK {
		t.Fatalf("answer: %d %s", w.Code, w.Body)
	}
	out, text := r.outcome(done)
	if out.Status != secrets.StatusRefused || !strings.Contains(out.Message, "nothing ran") {
		t.Fatalf("outcome = %s", text)
	}
	r.wantNoRun()
}

// Two computers of the same name, or a name another one has for its id or ssh alias: the card names this one with its id.
func TestSecretRunNamesTheComputerUnambiguously(t *testing.T) {
	for name, other := range map[string]Device{
		"same name":      {ID: "mac2", Name: "MAC MINI", Online: true},
		"its id":         {ID: "mac mini", Name: "Studio", Online: true},
		"its ssh alias":  {ID: "studio", Name: "Studio", SSHHost: "mac mini", Online: true},
		"no other match": {ID: "studio", Name: "Studio", SSHHost: "studio", Online: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSecretRig(t, nil)
			r.f.mu.Lock()
			r.f.devices = append(r.f.devices, other)
			r.f.mu.Unlock()
			args, want := secretArgs, "Mac mini (mac)"
			if name == "same name" {
				if res := <-r.call(secretArgs); !res.IsError || !strings.Contains(resultText(res), "unknown machine") {
					t.Fatalf("duplicate name = %+v, want refusal", res)
				}
				r.wantNoRun()
				args = strings.Replace(secretArgs, `"Mac mini"`, `"mac"`, 1)
			} else if name == "no other match" {
				want = "Mac mini"
			}
			r.call(args)
			ix := r.card()
			var input map[string]any
			_ = json.Unmarshal(ix.ToolInput, &input)
			if input["machine_name"] != want || !strings.Contains(ix.Summary, want) {
				t.Fatalf("machine_name %q, summary %q; want %q", input["machine_name"], ix.Summary, want)
			}
		})
	}
}

// ---- the computer the conversation runs on disconnects ----
// The computer the conversation runs on disconnects: the call came over that computer's node connection, whose end
// cancels the call's context before the node is detached. The call ends with an error, the card leaves the queue, an
// answer after that finds it over, and nothing runs.
func TestSecretRunCallEndsWithItsConnection(t *testing.T) {
	r := newSecretRig(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- r.s.Tool(ctx, ToolCall{Name: "secret_run", MachineID: "server", SessionID: "s1", Arguments: json.RawMessage(secretArgs)})
	}()
	ix := r.card()
	cancel()                   // the connection's end (devices: conn.close)
	r.s.NodeDetached("server") // then the detach
	select {
	case res := <-done:
		if !res.IsError || !strings.Contains(resultText(res), "context canceled") {
			t.Fatalf("result %+v", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call did not end with its connection")
	}
	waitFor(t, "the card off the queue", func() bool {
		_, pending := r.s.pendingIx(ix.ID)
		return !pending
	})
	if w := r.post(ix.ID, `{"allow":true,"values":{"password":"`+testPassword+`"}}`); w.Code != http.StatusGone {
		t.Fatalf("a late answer: %d %s, want 410", w.Code, w.Body)
	}
	r.wantNoRun()
}

const secretRunEnvArgs = `{"machine":"Mac mini","purpose":"Authenticate the one-off LAN CLI",` +
	`"commands":["printf 'first\\n'","printf 'second\\n'"],"delivery":"env"}`

// secretRunEnvCard accepts either a card or an early tool result. On the untouched base the early result makes the
// missing env support a prompt assertion failure instead of a timeout waiting for a card that can never appear.
func secretRunEnvCard(t *testing.T, r *secretRig, done chan proto.ToolResult) proto.Interaction {
	t.Helper()
	var ix proto.Interaction
	var early *proto.ToolResult
	waitFor(t, "the env password card or an early refusal", func() bool {
		select {
		case res := <-done:
			early = &res
			return true
		default:
		}
		questions := r.s.pendingQuestions()
		if len(questions) != 1 {
			return false
		}
		got, ok := r.s.pendingIx(questions[0].ID)
		ix = got
		return ok
	})
	if early != nil {
		t.Fatalf("env delivery returned before a fresh password card: %s", resultText(*early))
	}
	waitAnnounced(t, r.f, ix.ID)
	return ix
}

// secretRunEnvPost answers through the manager route with the vouched full-device approval by default. Passing nil
// simulates an older client that cannot prove it rendered the env card.
func secretRunEnvPost(t *testing.T, r *secretRig, id, body string, proof ...*assistantwire.HandoffApprover) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+id+"/resolve", strings.NewReader(body))
	if len(proof) == 0 {
		proof = append(proof, &assistantwire.HandoffApprover{DeviceID: "device-env", DeviceName: "Phone"})
	}
	if proof[0] != nil {
		req = req.WithContext(assistantwire.WithHandoffApprover(req.Context(), *proof[0]))
	}
	w := httptest.NewRecorder()
	r.s.fleetHandler(http.NotFoundHandler()).ServeHTTP(w, req)
	return w
}
func secretRunEnvSummaryWarns(summary string, phrases []string) bool {
	if !strings.Contains(summary, "PERSONA_SECRET") {
		return false
	}
	lower := strings.ToLower(summary)
	for _, phrase := range phrases {
		if strings.Contains(lower, strings.ToLower(phrase)) {
			return true
		}
	}
	return false
}

// A complete env run carries delivery in preflight before the password is typed, shows the risk on the server
// summary, and sends the exact approved commands and one-use password to the node. Manager-side output and history
// retain the same withholding and redaction as stdin.
func TestSecretRunEnvRunsOnlyAfterFreshWarningAndApproval(t *testing.T) {
	r := newSecretRig(t, nil)
	r.f.mu.Lock()
	r.f.hello.Locale = "en"
	r.f.mu.Unlock()
	var checkDeliveries, runDeliveries []string
	r.f.answerNode(proto.MethodSecretRun, func(machine string, params json.RawMessage) (any, error) {
		var wire struct {
			Check    bool   `json:"check"`
			Delivery string `json:"delivery"`
		}
		_ = json.Unmarshal(params, &wire)
		r.mu.Lock()
		if wire.Check {
			checkDeliveries = append(checkDeliveries, wire.Delivery)
		} else {
			runDeliveries = append(runDeliveries, wire.Delivery)
		}
		r.mu.Unlock()
		return r.node(machine, params)
	})
	done := r.call(secretRunEnvArgs)
	ix := secretRunEnvCard(t, r, done)
	r.mu.Lock()
	checks := append([]string(nil), checkDeliveries...)
	r.mu.Unlock()
	if len(checks) != 1 || checks[0] != "env" {
		secretRunEnvPost(t, r, ix.ID, `{"allow":false}`)
		t.Fatalf("preflight deliveries before typing = %v, want exactly [env]", checks)
	}
	var input struct {
		Delivery string   `json:"delivery"`
		Commands []string `json:"commands"`
	}
	if err := json.Unmarshal(ix.ToolInput, &input); err != nil {
		t.Fatal(err)
	}
	if input.Delivery != "env" || len(input.Commands) != 2 {
		t.Fatalf("env tool_input = %s", ix.ToolInput)
	}
	if !secretRunEnvSummaryWarns(ix.Summary, []string{"every command", "each command", "all commands"}) {
		t.Fatalf("env summary %q does not warn that every listed command receives PERSONA_SECRET", ix.Summary)
	}
	for _, command := range []string{"printf 'first\\n'", "printf 'second\\n'"} {
		if !strings.Contains(ix.Summary, "\n$ "+command) {
			t.Fatalf("env summary %q omits approved command %q", ix.Summary, command)
		}
	}
	if w := secretRunEnvPost(t, r, ix.ID, `{"allow":true,"values":{"password":"`+testPassword+`"}}`, nil); w.Code != http.StatusForbidden ||
		!strings.Contains(w.Body.String(), "secret_run_env_elsewhere") {
		t.Fatalf("an older client's unfeatured env approval: %d %s", w.Code, w.Body)
	}
	if _, pending := r.s.pendingIx(ix.ID); !pending {
		t.Fatal("an unfeatured env approval consumed the card")
	}
	if checks, runs, _ := r.counts(); checks != 1 || runs != 0 {
		t.Fatalf("an unfeatured env approval reached execution: checks %d, runs %d", checks, runs)
	}
	if w := secretRunEnvPost(t, r, ix.ID, `{"allow":true,"values":{"password":"`+testPassword+`"}}`); w.Code != 200 {
		t.Fatalf("answer: %d %s", w.Code, w.Body)
	}
	out, text := r.outcome(done)
	if out.Status != secrets.StatusRan || len(out.Results) != 2 {
		t.Fatalf("env outcome = %s", text)
	}
	for i, result := range out.Results {
		if result.Command != input.Commands[i] || result.Output != "" || !result.OutputWithheld {
			t.Errorf("env result %d = %+v, want approved command and withheld password-bearing output", i+1, result)
		}
	}
	r.mu.Lock()
	if len(r.runs) != 1 {
		r.mu.Unlock()
		t.Fatalf("node runs = %d, want one", len(r.runs))
	}
	run := r.runs[0]
	runs := append([]string(nil), runDeliveries...)
	r.mu.Unlock()
	if string(run.Password) != testPassword || len(run.Commands) != 2 || len(runs) != 1 || runs[0] != "env" {
		t.Fatalf("node run = %+v, delivery fields %v", run, runs)
	}
	if w := secretRunEnvPost(t, r, ix.ID, `{"allow":true,"values":{"password":"another-SECRET-pw"}}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"already":true`) {
		t.Fatalf("second env answer: %d %s", w.Code, w.Body)
	}
	if checks, runs, _ := r.counts(); checks != 1 || runs != 1 {
		t.Fatalf("after replay: checks %d, runs %d; want one each", checks, runs)
	}
	status, kept, _ := r.mem.InteractionOutcome(context.Background(), ix.ID)
	if status != "resolved" || kept == nil || kept.Values["password"] != redactedValue || len(kept.Values) != 1 {
		t.Fatalf("env history: %s %+v", status, kept)
	}
	waitFor(t, "the env answer told to the assistant", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.resolved) > 0
	})
	r.noLeak(text, testPassword, "another-SECRET-pw")
}

// Similar spellings are not silent aliases for the deliberate env opt-in.
func TestSecretRunRefusesUnknownDeliveryBeforeCardOrRun(t *testing.T) {
	for _, delivery := range []string{"environment", "ENV", "env "} {
		t.Run(delivery, func(t *testing.T) {
			r := newSecretRig(t, nil)
			args := `{"machine":"Mac mini","purpose":"One-off authentication","commands":["true"],"delivery":"` + delivery + `"}`
			res := <-r.call(args)
			text := resultText(res)
			if !res.IsError || !strings.Contains(text, "delivery") {
				t.Fatalf("unknown delivery result = %q, want a delivery refusal", text)
			}
			if len(r.s.pendingQuestions()) != 0 || len(r.s.pendingInteractions()) != 0 {
				t.Fatal("unknown delivery created a card")
			}
			if checks, runs, _ := r.counts(); checks != 0 || runs != 0 {
				t.Fatalf("unknown delivery reached the node: checks %d, runs %d", checks, runs)
			}
		})
	}
}

// Env delivery needs this run's newly typed password. Remembered and assistant answers are rejected even if they carry
// a value; quick approval surfaces have no fresh field value and cannot run either.
func TestSecretRunEnvRequiresFreshPerRunPasswordAnswer(t *testing.T) {
	yes := true
	cases := []struct {
		name       string
		resolution proto.Resolution
	}{
		{name: "remembered", resolution: proto.Resolution{Allow: &yes, Values: map[string]string{"password": testPassword}, Remembered: true}},
		{name: "assistant", resolution: proto.Resolution{Allow: &yes, Values: map[string]string{"password": testPassword}, AnsweredBy: proto.AnsweredByAssistant}},
	}
	for _, source := range []string{"quick", "notification", "Live Activity", "Siri"} {
		cases = append(cases, struct {
			name       string
			resolution proto.Resolution
		}{name: source, resolution: proto.Resolution{Allow: &yes}})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newSecretRig(t, nil)
			done := r.call(secretRunEnvArgs)
			ix := secretRunEnvCard(t, r, done)
			if err := r.s.resolveApproved(context.Background(), ix.ID, tc.resolution, &assistantwire.HandoffApprover{DeviceID: "device-env", DeviceName: "Phone"}); err != nil {
				// A fieldless approval is already invalid at the interaction boundary. It never reaches the tool;
				// decline the still-pending card so this case also leaves no work behind.
				secretRunEnvPost(t, r, ix.ID, `{"allow":false}`)
				if out, text := r.outcome(done); out.Status != secrets.StatusDeclined {
					t.Fatalf("cleanup after a fieldless env refusal = %s", text)
				}
				r.wantNoRun()
				r.noLeak(err.Error(), testPassword)
				return
			}
			out, text := r.outcome(done)
			if out.Status != secrets.StatusRefused {
				t.Fatalf("non-fresh env answer = %s, want refused", text)
			}
			r.wantNoRun()
			r.noLeak(text, testPassword)
		})
	}
}

// A channel may decline env delivery but may not supply its password or consume the card's owner action with Run.
func TestSecretRunEnvChannelCanOnlyDecline(t *testing.T) {
	r := newSecretRig(t, nil)
	done := r.call(secretRunEnvArgs)
	ix := secretRunEnvCard(t, r, done)
	yes, no := true, false
	if _, err := r.s.channelResolve(context.Background(), "chat", ix.ID,
		proto.Resolution{Allow: &yes, Values: map[string]string{"password": testPassword}}, "press-env-1"); err == nil {
		t.Fatal("a channel's env Run was accepted")
	}
	if _, pending := r.s.pendingIx(ix.ID); !pending {
		t.Fatal("the refused env Run ended the card")
	}
	if _, _, owner := r.counts(); owner != 0 {
		t.Fatalf("the refused env Run consumed %d owner actions", owner)
	}
	if _, err := r.s.channelResolve(context.Background(), "chat", ix.ID, proto.Resolution{Allow: &no}, "press-env-2"); err != nil {
		t.Fatal(err)
	}
	if out, text := r.outcome(done); out.Status != secrets.StatusDeclined {
		t.Fatalf("channel env decline = %s", text)
	}
	r.wantNoRun()
	r.noLeak("", testPassword)
}
func TestSecretRunEnvDeclined(t *testing.T) {
	r := newSecretRig(t, nil)
	done := r.call(secretRunEnvArgs)
	ix := secretRunEnvCard(t, r, done)
	secretRunEnvPost(t, r, ix.ID, `{"allow":false}`)
	if out, text := r.outcome(done); out.Status != secrets.StatusDeclined {
		t.Fatalf("env decline = %s", text)
	}
	r.wantNoRun()
}
func TestSecretRunEnvRejectsHandoffOnlyScopedApprover(t *testing.T) {
	r := newSecretRig(t, nil)
	done := r.call(secretRunEnvArgs)
	ix := secretRunEnvCard(t, r, done)
	body := fmt.Sprintf(`{"allow":true,"values":{"password":%q}}`, testPassword)
	handoffOnly := &assistantwire.HandoffApprover{DeviceID: "device-env", DeviceName: "Phone", Scoped: true, SecretHandoff: true}
	if w := secretRunEnvPost(t, r, ix.ID, body, handoffOnly); w.Code != http.StatusForbidden {
		t.Fatalf("handoff-only scoped approver on secret_run env = %d %s, want 403", w.Code, w.Body.String())
	}
	if _, pending := r.s.pendingIx(ix.ID); !pending {
		t.Fatal("refused cross-feature env approval consumed the card")
	}
	secretRunEnvPost(t, r, ix.ID, `{"allow":false}`)
	if out, text := r.outcome(done); out.Status != secrets.StatusDeclined {
		t.Fatalf("cleanup decline = %s", text)
	}
	r.wantNoRun()
}
func TestSecretRunEnvExpiresWithoutRunning(t *testing.T) {
	old := secretRunCardWait
	secretRunCardWait = 300 * time.Millisecond
	t.Cleanup(func() { secretRunCardWait = old })
	r := newSecretRig(t, nil)
	done := r.call(secretRunEnvArgs)
	ix := secretRunEnvCard(t, r, done)
	// Once viewed in the app, the countdown starts and expires it.
	if !r.s.markInteractionSeen(context.Background(), ix.ID) {
		t.Fatal("markInteractionSeen returned false")
	}
	if out, text := r.outcome(done); out.Status != secrets.StatusExpired {
		t.Fatalf("unanswered env card = %s", text)
	}
	r.wantNoRun()
	if status, _, _ := r.mem.InteractionOutcome(context.Background(), ix.ID); status != "expired" {
		t.Fatalf("env card history = %s, want expired", status)
	}
}
