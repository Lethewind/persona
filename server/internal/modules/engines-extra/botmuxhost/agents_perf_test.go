package botmuxhost

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// The listing as it was before it stopped copying replies and scanning the observe output again: what the tests below
// compare Agents, Snapshot and observe with.

var cardBefore = regexp.MustCompile("^\\[\u5361\u7247: ([^\\]\\n]*)\\]")

func replyBefore(s string) string { return cardBefore.ReplaceAllString(s, "$1") }

func observeBefore(parent context.Context, h *Host) ([]row, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.at.IsZero() && time.Since(h.at) < reuse {
		return h.rows, h.err
	}
	st := stamp(h.bin)
	if !h.at.IsZero() && h.tooOld != "" && h.tooOld == st && time.Since(h.at) < tooOldReuse {
		return h.rows, h.err
	}
	h.tooOld = ""
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	h.rows, h.err, h.down = nil, nil, nil
	out, err := h.run(ctx, "observe", "--include-raw")
	var doc snapshot
	parsed := json.Valid(out) && json.Unmarshal(out, &doc) == nil && doc.SchemaVersion == 1
	switch {
	case errors.Is(err, exec.ErrNotFound):
		h.err = host.Mark(fmt.Errorf("botmux observe: %w", err), host.ErrNotRunning)
	case err != nil && (!parsed || len(doc.Daemons) == 0):
		h.err = fmt.Errorf("botmux observe: %w%s", err, stderr(err))
	case !json.Valid(out):
		h.err = host.Mark(errors.New("botmux is too old to list its sessions (no `botmux observe`): run `botmux upgrade`"),
			host.ErrNotRunning)
		h.tooOld = st
	case !parsed:
		h.err = fmt.Errorf("botmux observe: unexpected output (schema %d)", doc.SchemaVersion)
	default:
		h.daemons(doc.Daemons, err)
	}
	h.at = time.Now()
	if parent.Err() != nil {
		h.at = time.Time{}
	}
	if h.err != nil && !h.logged && h.logf != nil {
		h.logf("botmux: %v", h.err)
	}
	h.logged = h.err != nil
	return h.rows, h.err
}

func agentsBefore(ctx context.Context, h *Host) ([]host.Agent, error) {
	rows, err := observeBefore(ctx, h)
	if err != nil {
		return nil, err
	}
	dispatched := dispatched(h.dataDir)
	var out []host.Agent
	for _, r := range rows {
		a, ok := r.agent()
		if a.AgentStatus != proto.StatusWorking && a.AgentStatus != proto.StatusBlocked && r.Raw.PreviewBotState == "replied" {
			a.LastText = replyBefore(cmp.Or(r.Raw.PreviewBotFullText, r.Raw.PreviewBotText))
		}
		if ok && (a.AgentStatus != proto.StatusOffline || time.Since(time.UnixMilli(r.LastActivityAt)) <= offlineWindow) {
			a.Dispatched = dispatched[r.Identity.SessionID]
			out = append(out, a)
		}
	}
	return out, nil
}

// perfReplies are replies at the edges of the card label: whole, cut short, broken by a line, not at the start, twice.
var perfReplies = []string{
	"", "Example result.", "[\u5361\u7247: Build report]", "[\u5361\u7247: Build report]\nAll checks passed.", "[\u5361\u7247: ]", "[\u5361\u7247: ]body",
	"[\u5361\u7247: ", "[\u5361\u7247: no end", "[\u5361\u7247: a\nb]", "[\u5361\u7247:no space]", "[\u5361\u7247", "[", "]", " [\u5361\u7247: indented]", "\n[\u5361\u7247: second line]",
	"see [\u5361\u7247: in the text] here", "[\u5361\u7247: one][\u5361\u7247: two]", "[\u5361\u7247: [\u5361\u7247: inner]]", "[\u5361\u7247: $1 ${1} $0]$1", "[\u5361\u7247: \xff\xfe]\xff",
	"\xe5[\u5361\u7247: x]", "[\xe5\x8d]", "[\u5361\u7247: a\r\tb] c", "[card: English]", "[docs](https://example.com) and [more](https://example.com/2)",
	"[\u5361\u7247: " + strings.Repeat("long ", 500) + "]\n" + strings.Repeat("body ", 500),
}

// randomReply joins pieces that build, break and move the card label.
func randomReply(rnd *rand.Rand) string {
	pieces := []string{"[\u5361\u7247: ", "[\u5361\u7247:", "[", "]", "\n", " ", "\u5361\u7247", "title", "\u6b63\u6587", "$1", "\xff", "\xe5", "[link](https://example.com)"}
	var b strings.Builder
	for range rnd.IntN(8) {
		b.WriteString(pieces[rnd.IntN(len(pieces))])
	}
	return b.String()
}

func TestReplyIsWhatTheCardPatternGives(t *testing.T) {
	rnd := rand.New(rand.NewPCG(5, 1))
	texts := slices.Clone(perfReplies)
	for range 20000 {
		texts = append(texts, randomReply(rnd))
	}
	for _, s := range texts {
		if got, want := reply(s), replyBefore(s); got != want {
			t.Fatalf("reply(%q) = %q, want %q", s, got, want)
		}
	}
}

// perfDoc is an observe's output with these sessions, all of one daemon.
func perfDoc(rows []map[string]any) []byte {
	return bmxMustJSON(map[string]any{"schemaVersion": 1, "daemons": []any{
		map[string]any{"larkAppId": bmxApp, "probe": map[string]any{"status": "ok"}, "sessions": rows},
	}})
}

// observed is everything an observe leaves behind.
type observed struct {
	rows              []row
	err, tooOld       string
	notRunning, again bool // again: the answer is not reused
	logged            bool
	down              map[string]string
	downLogged        string
	byApp             map[string][]row
	logs              []string
}

// observeSide is a host fed one output and error at a time, and what it logged.
type observeSide struct {
	h       *Host
	observe func(context.Context, *Host) ([]row, error)
	out     []byte
	err     error
	logs    []string
}

func newObserveSide(bin string, observe func(context.Context, *Host) ([]row, error)) *observeSide {
	s := &observeSide{observe: observe}
	s.h = &Host{
		bin:  bin,
		run:  func(context.Context, ...string) ([]byte, error) { return s.out, s.err },
		logf: func(format string, args ...any) { s.logs = append(s.logs, fmt.Sprintf(format, args...)) },
	}
	return s
}

func (s *observeSide) step(ctx context.Context, out []byte, err error) observed {
	s.out, s.err = out, err
	s.h.at = time.Time{}
	rows, got := s.observe(ctx, s.h)
	o := observed{rows: rows, tooOld: s.h.tooOld, notRunning: errors.Is(got, host.ErrNotRunning), again: s.h.at.IsZero(),
		logged: s.h.logged, down: maps.Clone(s.h.down), downLogged: s.h.downLogged, byApp: maps.Clone(s.h.byApp), logs: slices.Clone(s.logs)}
	if got != nil {
		o.err = got.Error()
	}
	return o
}

// Every output with every way botmux can exit leaves the same rows, error text, "too old" mark, kept sessions and log
// lines, one observe after another on the same host.
func TestObserveOutcomesAreUnchanged(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "botmux")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	good := perfDoc([]map[string]any{
		bmxRow(bmxSIDa, "claude-code", "alive", "idle", false, "first"),
		bmxRow(bmxSIDb, "codex", "alive", "working", true, "second"),
	})
	outs := [][]byte{
		nil, {}, []byte(" \n"), []byte(bmxUsage), good, append([]byte("\n "), append(slices.Clone(good), "\n\n"...)...),
		append(slices.Clone(good), "trailing"...), append(slices.Clone(good), good...), good[:len(good)-1],
		[]byte("null"), []byte("{}"), []byte("[]"), []byte(`"usage"`), []byte("1"),
		[]byte(`{"schemaVersion":2}`), []byte(`{"schemaVersion":2,"daemons":[{"probe":{"status":"ok"}}]}`),
		[]byte(`{"schemaVersion":"1","daemons":[]}`), []byte(`{"schemaVersion":1.5}`),
		[]byte(`{"schemaVersion":1}`), []byte(`{"schemaVersion":1,"daemons":null}`), []byte(`{"schemaVersion":1,"daemons":[]}`),
		[]byte(`{"schemaVersion":1,"daemons":{}}`),                                                           // valid JSON of another shape
		[]byte(`{"schemaVersion":1,"daemons":[{"sessions":[{"lastActivityAt":"soon"}]}]}`),                   // the same, deeper
		[]byte(`{"schemaVersion":1,"daemons":[{"sessions":[{"lastActivityAt":"soon"}]}]`),                    // and cut short
		[]byte(`{"schemaVersion":1,"schemaVersion":3}`),                                                      // the last one counts
		[]byte("{\"schemaVersion\":1,\"note\":\"\xff\",\"daemons\":[{\"probe\":{\"status\":\"ok\"}}]}"),      // invalid UTF-8 is let through
		[]byte(`{"schemaVersion":1,"note":` + strings.Repeat("[", 10001) + strings.Repeat("]", 10001) + `}`), // nested too deep
		[]byte(`{"schemaVersion":1,"daemons":[{"larkAppId":"` + bmxApp + `","probe":{"status":"unreachable","error":"timeout"}}]}`),
		[]byte(`{"schemaVersion":1,"daemons":[{"larkAppId":"` + bmxApp + `","probe":{"status":"unreachable","error":"timeout"}},` +
			`{"larkAppId":"cli_other_app","probe":{"status":"ok"},"sessions":[]}]}`),
		[]byte(`{"schemaVersion":1,"daemons":[{"probe":{"status":"unauthorized"}},{"larkAppId":"cli_other_app","probe":{"status":"ok"}}]}`),
	}
	exits := []error{
		nil, &exec.ExitError{Stderr: []byte("probe\n failed")}, errors.New("signal: killed"),
		&exec.Error{Name: "botmux", Err: exec.ErrNotFound},
	}
	before := newObserveSide(bin, observeBefore)
	now := newObserveSide(bin, func(ctx context.Context, h *Host) ([]row, error) { return h.observe(ctx) })
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	same := func(ctx context.Context, out []byte, exit error) {
		t.Helper()
		if want, got := before.step(ctx, out, exit), now.step(ctx, out, exit); !reflect.DeepEqual(got, want) {
			t.Fatalf("output %.200q, exit %v:\n got %+v\nwant %+v", out, exit, got, want)
		}
	}
	for _, out := range outs {
		for _, exit := range exits {
			same(context.Background(), out, exit)
			same(gone, out, exit)
		}
	}
	rnd := rand.New(rand.NewPCG(5, 2))
	for range 1000 {
		out := outs[rnd.IntN(len(outs))]
		if rnd.IntN(2) == 0 { // a good answer with one byte changed: often still JSON, often not
			out = slices.Clone(good)
			out[rnd.IntN(len(out))] = `{}[]",:0a `[rnd.IntN(10)]
		}
		same(context.Background(), out, exits[rnd.IntN(len(exits))])
	}
}

// perfRandomRow is a session in any of the states Agents tells apart; its last activity is a day off the offline window.
func perfRandomRow(rnd *rand.Rand, i int) map[string]any {
	pick := func(of ...string) string { return of[rnd.IntN(len(of))] }
	r := bmxRow(perfSID(i), pick("claude-code", "codex", "traex", "cursor", "another"), pick("alive", "alive", "not_running", "closed", "odd"),
		pick("idle", "working", "limited", "unknown"), rnd.IntN(6) == 0, pick("fix  the\nlogin page", "", "write docs"))
	r["workingDirectory"] = pick("", "/work/app/", "/work/docs")
	r["lastActivityAt"] = time.Now().Add(-time.Duration(6+2*rnd.IntN(2)) * 24 * time.Hour).UnixMilli()
	raw := r["raw"].(map[string]any)
	raw["previewBotState"] = pick("replied", "replied", "waiting", "")
	raw["previewBotAt"] = int64(rnd.IntN(3)) * 1_700_000_000_000
	raw["previewBotText"] = randomReply(rnd)
	if rnd.IntN(3) > 0 {
		raw["previewBotFullText"] = cmp.Or(randomReply(rnd), pick(perfReplies...))
	}
	if rnd.IntN(4) == 0 {
		raw["agentAttention"] = map[string]any{"kind": pick("", "ask"), "reason": pick("which branch?", "\u26a0 \u81ea\u52a8\u7eed\u8dd1 stopped"), "at": 1_700_000_000_000}
	}
	raw["cliSessionId"], raw["feishuThreadLink"] = pick("", bmxCursorConv), pick("", "https://example.com/thread")
	raw["chatId"], raw["rootMessageId"] = pick("", "oc_example"), pick("", "om_example")
	return r
}

func perfSID(i int) string { return fmt.Sprintf("0d000000-0000-4000-8000-%012x", i) }

// perfHost lists out from every observe.
func perfHost(out []byte) *Host {
	return &Host{run: func(context.Context, ...string) ([]byte, error) { return out, nil }}
}

// Agents and Snapshot list the same sessions with the same values in the same order; none is nil, not an empty list.
func TestAgentsAreUnchanged(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "orchestrate-dispatch.json"),
		bmxMustJSON(map[string]any{"om_b": map[string]any{"orchSessionId": perfSID(1)}, "om_a": map[string]any{"orchSessionId": perfSID(1)}}), 0o600); err != nil {
		t.Fatal(err)
	}
	long := bmxRow(perfSID(0), "codex", "not_running", "unknown", false, "parked for longer")
	long["lastActivityAt"] = time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
	listed := bmxRow(perfSID(1), "codex", "alive", "idle", false, "listed")
	docs := [][]map[string]any{nil, {}, {long}, {long, long}, {listed}, {long, listed}, {listed, long}, {listed, long, listed}}
	rnd := rand.New(rand.NewPCG(5, 3))
	for range 400 {
		rows := make([]map[string]any, rnd.IntN(12))
		for i := range rows {
			rows[i] = perfRandomRow(rnd, i)
		}
		docs = append(docs, rows)
	}
	empty := 0
	var out []byte
	now := &Host{dataDir: dir, run: func(context.Context, ...string) ([]byte, error) { return out, nil }}
	for _, rows := range docs { // on one host: each list follows one of another length
		out = perfDoc(rows)
		now.at = time.Time{}
		before := perfHost(out)
		before.dataDir = dir
		want, err := agentsBefore(context.Background(), before)
		if err != nil {
			t.Fatal(err)
		}
		if want == nil {
			empty++
		}
		for range 2 { // just observed, then reused
			got, err := now.Agents(context.Background())
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("Agents of %s:\n got %#v, %v\nwant %#v", out, got, err, want)
			}
			l, err := now.Snapshot(context.Background())
			if err != nil || !reflect.DeepEqual(l.Agents, want) || !reflect.DeepEqual(l.Panes, want) {
				t.Fatalf("Snapshot of %s:\n got %#v, %v\nwant %#v", out, l, err, want)
			}
		}
	}
	if empty < 4 || empty == len(docs) {
		t.Fatalf("%d of %d outputs list nothing", empty, len(docs))
	}
}

// The node's refresh lists the sessions, and appends to and edits its list, while other goroutines list them too, look
// a session up to message it, and have the next refresh observe again: each has a list of its own.
func TestAgentsConcurrentPolls(t *testing.T) {
	rnd := rand.New(rand.NewPCG(5, 4))
	rows := []map[string]any{bmxRow(perfSID(0), "claude-code", "alive", "idle", false, "asked for")}
	for i := 1; i < 40; i++ {
		rows = append(rows, perfRandomRow(rnd, i))
	}
	rows[0]["raw"].(map[string]any)["previewBotState"] = "replied"
	rows[0]["raw"].(map[string]any)["previewBotFullText"] = "[\u5361\u7247: Build report]\nAll checks passed."
	out := perfDoc(rows)
	want, err := agentsBefore(context.Background(), perfHost(out))
	if err != nil {
		t.Fatal(err)
	}
	h := perfHost(out)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 40 {
				var got []host.Agent
				var err error
				if g%2 == 0 {
					got, err = h.Agents(context.Background())
				} else if l, e := h.Snapshot(context.Background()); e == nil {
					got = l.Agents
				} else {
					err = e
				}
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("poll %d of %d: %d agents, %v", i, g, len(got), err)
					return
				}
				got = append(got, host.Agent{Name: "the node's own"})
				for j := range got {
					got[j].LastText = ""
				}
				a, err := h.Agent(context.Background(), host.PaneRef{Kind: host.Botmux, ID: perfSID(0)})
				if err != nil || a.LastText != "Build report\nAll checks passed." {
					t.Errorf("lookup %d of %d: %+v, %v", i, g, a, err)
					return
				}
				if i%8 == g {
					h.mu.Lock()
					h.at = time.Time{} // as Prompt does once a message is delivered
					h.mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
}

// perfSessions is an observe of n sessions, of which listed are alive and the rest parked for longer than offlineWindow.
// About 500 sessions is what one observe was measured with (reuse), 50 a machine used less. A reply is 2,000 bytes, a
// screen or two of text; one in five is a card.
func perfSessions(n, listed int) []byte {
	body := strings.Repeat("The tests pass and the change is ready for review. ", 40)[:2000]
	rows := make([]map[string]any, n)
	for i := range rows {
		liveness, active := "alive", time.Hour
		if i*listed/n == (i+1)*listed/n { // spread the listed ones over the output
			liveness, active = "not_running", 30*24*time.Hour
		}
		r := bmxRow(perfSID(i), "claude-code", liveness, "idle", false, "fix the login page and add tests")
		r["lastActivityAt"] = time.Now().Add(-active).UnixMilli()
		r["workingDirectory"] = fmt.Sprintf("/work/project-%d", i%20)
		raw := r["raw"].(map[string]any)
		raw["previewBotState"], raw["previewBotAt"], raw["previewBotFullText"] = "replied", time.Now().UnixMilli(), body
		if i%5 == 0 {
			raw["previewBotFullText"] = "[\u5361\u7247: Build report]\n" + body
		}
		raw["feishuThreadLink"], raw["chatId"], raw["rootMessageId"] = "https://example.com/thread", "oc_example", "om_example"
		rows[i] = r
	}
	return perfDoc(rows)
}

// BenchmarkAgentsPoll is a poll that reuses the last observe, as four of five one-second polls do.
func BenchmarkAgentsPoll(b *testing.B) {
	for _, c := range []struct{ sessions, listed int }{{50, 50}, {500, 500}, {500, 150}, {500, 50}} {
		b.Run(fmt.Sprintf("sessions=%d/listed=%d", c.sessions, c.listed), func(b *testing.B) {
			h := perfHost(perfSessions(c.sessions, c.listed))
			if _, err := h.observe(context.Background()); err != nil {
				b.Fatal(err)
			}
			h.at = time.Now().Add(24 * time.Hour) // reused for the whole run
			b.ReportAllocs()
			for b.Loop() {
				if a, err := h.Agents(context.Background()); err != nil || len(a) != c.listed {
					b.Fatal(len(a), err)
				}
			}
		})
	}
}

// BenchmarkObserve is reading one botmux answer, without the time botmux itself takes.
func BenchmarkObserve(b *testing.B) {
	for _, n := range []int{50, 500} {
		b.Run(fmt.Sprintf("sessions=%d", n), func(b *testing.B) {
			out := perfSessions(n, n)
			h := perfHost(out)
			b.SetBytes(int64(len(out)))
			b.ReportAllocs()
			for b.Loop() {
				h.at = time.Time{}
				if rows, err := h.observe(context.Background()); err != nil || len(rows) != n {
					b.Fatal(len(rows), err)
				}
			}
		})
	}
}
