package transcript

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/transcript/diskindex"
)

// longSession writes a Claude transcript of about size bytes shaped like a long working session: one chain of
// records, each with Claude Code's envelope, turns of a prompt, thinking, text and ten tool calls with their results
// (every fifth one longer than a page keeps). It returns the path and the last record's uuid.
func longSession(tb testing.TB, size int) (path, last string) {
	tb.Helper()
	var sb strings.Builder
	n := 0
	for i := 0; sb.Len() < size; i++ {
		last = longSessionTurn(&sb, i, &n, last)
	}
	path = filepath.Join(tb.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		tb.Fatal(err)
	}
	return path, last
}

func longSessionUUID(n int) string {
	return fmt.Sprintf("%08x-1c2d-4e3f-8a4b-%012x", uint32(n)*2654435761, n)
}

func longSessionTurn(sb *strings.Builder, turn int, n *int, parent string) string {
	line := func(body string) {
		id := longSessionUUID(*n)
		*n++
		up := "null"
		if parent != "" {
			up = `"` + parent + `"`
		}
		fmt.Fprintf(sb, `{"parentUuid":%s,"isSidechain":false,"userType":"external","cwd":"/work/project","sessionId":"11111111-2222-4333-8444-555555555555","version":"2.1.0","gitBranch":"feature/reader","uuid":%q,"timestamp":"2026-11-05T01:00:00.000Z",%s}`+"\n", up, id, body)
		parent = id
	}
	const usage = `"usage":{"input_tokens":3,"cache_creation_input_tokens":1520,"cache_read_input_tokens":48211,"output_tokens":412,"service_tier":"standard"}`
	reply := func(msg int, content string) {
		line(fmt.Sprintf(`"type":"assistant","message":{"id":"msg_%d_%d","type":"message","role":"assistant","model":"claude-test","content":[%s],"stop_reason":null,%s},"requestId":"req_%d_%d"`, turn, msg, content, usage, turn, msg))
	}
	line(fmt.Sprintf(`"type":"user","message":{"role":"user","content":"please look at package %d and fix what fails"}`, turn))
	reply(0, fmt.Sprintf(`{"type":"thinking","thinking":%q,"signature":"c2lnbmF0dXJl"}`, strings.Repeat("Read the package first, then run its tests. ", 14)))
	reply(0, `{"type":"text","text":"Running the tests now."}`)
	for c := range 10 {
		tool := fmt.Sprintf("toolu_%d_%d", turn, c)
		reply(c+1, fmt.Sprintf(`{"type":"tool_use","id":%q,"name":"Bash","input":{"command":"go test ./internal/x%d/...","description":"Run the tests"}}`, tool, c))
		out := strings.Repeat("ok  \texample.com/project/internal/x\t0.012s\n", 12)
		if c%5 == 0 {
			out = strings.Repeat(fmt.Sprintf("--- PASS: TestReader/%d/%d (0.00s)\n", turn, c), 240)
		}
		line(fmt.Sprintf(`"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":%q,"is_error":false}]},"toolUseResult":{"stdout":%q,"stderr":"","interrupted":false}`, tool, out, out))
	}
	line(`"type":"system","subtype":"turn_duration","durationMs":1200`)
	return parent
}

func isolateLongSession(tb testing.TB) {
	tb.Helper()
	clear := func() {
		scanCache.mu.Lock()
		scanCache.entries = nil
		scanCache.mu.Unlock()
	}
	restore := diskindex.ConfigureRoot(filepath.Join(tb.TempDir(), "index"), 256<<20)
	clear()
	tb.Cleanup(func() { restore(); clear() })
}

// growingSession is an open File on a long session, and where its next line goes.
type growingSession struct {
	f    *File
	out  *os.File
	last string
	n    int
}

func newGrowingSession(b *testing.B, size int) *growingSession {
	b.Helper()
	path, last := longSession(b, size)
	f := NewFile(path)
	if _, err := f.Refresh(); err != nil {
		b.Fatal(err)
	}
	out, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = out.Close() })
	return &growingSession{f: f, out: out, last: last}
}

// step appends one line and refreshes the File, as the node's watch pump does.
func (g *growingSession) step() error {
	id := longSessionUUID(1<<24 + g.n)
	if _, err := fmt.Fprintf(g.out, `{"parentUuid":%q,"type":"assistant","uuid":%q,"timestamp":"2026-11-05T02:00:00Z","message":{"id":"m%d","role":"assistant","content":[{"type":"text","text":"step %d"}]}}`+"\n", g.last, id, g.n, g.n); err != nil {
		return err
	}
	g.last = id
	g.n++
	if items, err := g.f.Refresh(); err != nil || len(items) != 1 {
		return fmt.Errorf("%d items: %w", len(items), err)
	}
	return nil
}

// BenchmarkLongSessionAppend is a watched session at work. The small file is parsed whole, the big one from a window at
// its end; once scanned for its prompts, its index has the older lines too.
func BenchmarkLongSessionAppend(b *testing.B) {
	for _, c := range []struct {
		name    string
		mb      int
		scanned bool
	}{{"4MB", 4, false}, {"14MB", 14, false}, {"40MB", 40, false}, {"40MB_scanned", 40, true}} {
		b.Run(c.name, func(b *testing.B) {
			isolateLongSession(b)
			g := newGrowingSession(b, c.mb<<20)
			if c.scanned {
				if _, err := g.f.CompactUserInputs(b.Context(), 0); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := g.step(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkLongSessionsAppendTogether is eight watched sessions at work at once: an operation is one line of each, and
// they wait for each other to write their indexes.
func BenchmarkLongSessionsAppendTogether(b *testing.B) {
	isolateLongSession(b)
	sessions := make([]*growingSession, 8)
	for i := range sessions {
		sessions[i] = newGrowingSession(b, 4<<20)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var wg sync.WaitGroup
		for _, g := range sessions {
			wg.Go(func() {
				if err := g.step(); err != nil {
					b.Error(err)
				}
			})
		}
		wg.Wait()
	}
}
