package proto

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// checkWireText compares both string encoders with encoding/json; appendWireBytes takes valid UTF-8 only.
func checkWireText(t *testing.T, s string) {
	t.Helper()
	want, _ := json.Marshal(s)
	if got := appendWireString(nil, s); !bytes.Equal(got, want) {
		t.Fatalf("appendWireString(%q) = %s, want %s", s, got, want)
	}
	if !utf8.ValidString(s) {
		return
	}
	if got := appendWireBytes(nil, []byte(s)); !bytes.Equal(got, want) {
		t.Fatalf("appendWireBytes(%q) = %s, want %s", s, got, want)
	}
}

const plainRun = "The quick brown fox jumps over 13 lazy dogs"

// Every byte is written as encoding/json writes it before, between and after plain runs of each length, and so is every
// pair of bytes.
func TestWireTextBytesAroundPlainRuns(t *testing.T) {
	for c := range 256 {
		for n := range len(plainRun) {
			run, b := plainRun[:n], string([]byte{byte(c)})
			checkWireText(t, b+run)
			checkWireText(t, run+b)
			checkWireText(t, run+b+run)
		}
		for d := range 256 {
			for _, n := range []int{0, 1, 7, 16} {
				checkWireText(t, plainRun[:n]+string([]byte{byte(c), byte(d)}))
			}
		}
	}
}

// Plain runs, escapes, HTML, line separators, other scripts and bytes that are not UTF-8, joined at random.
func TestWireTextRandom(t *testing.T) {
	pieces := []string{"a", " ", "plain text", plainRun, "\"", "\\", "/", "<b>", "&amp;", "\x00", "\x1f", "\x7f", "\b\f\n\r\t",
		"\u2027", "\u2028", "\u2029", "\u202a", "\u00e9", "\u4f60\u597d", "\U0001f600", "\ufffd", "\ufeff",
		"\x80", "\xff", "\xc3", "\xe2\x80", "\xe4\xbd", "\xed\xa0\x80", "\xf0\x9f\x98", "\xc0\xaf"}
	rng := rand.New(rand.NewPCG(20, 26))
	for range 50000 {
		var s strings.Builder
		for range rng.IntN(12) {
			s.WriteString(pieces[rng.IntN(len(pieces))])
		}
		checkWireText(t, s.String())
	}
}

// fullRow is a session with every field set, those of its hierarchy too.
func fullRow(t *testing.T) Session {
	return wireFilled(t, reflect.TypeFor[Session]()).Interface().(Session)
}

func rowJSON(t *testing.T, s Session) string {
	t.Helper()
	b, err := json.Marshal(&s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// rowSetters are calls of every exported setter of Session, each with zero arguments and with three samples.
func rowSetters(t *testing.T) map[string][]func(*Session) {
	setters := map[string][]func(*Session){}
	ty := reflect.TypeFor[*Session]()
	for i := range ty.NumMethod() {
		m := ty.Method(i)
		if !strings.HasPrefix(m.Name, "Set") && !strings.HasPrefix(m.Name, "Project") {
			continue
		}
		for n := range 4 {
			args := make([]reflect.Value, m.Type.NumIn())
			for a := 1; a < len(args); a++ {
				samples := append([]reflect.Value{reflect.Zero(m.Type.In(a))}, wireSamples(t, m.Type.In(a))...)
				args[a] = samples[min(n, len(samples)-1)]
			}
			call := m.Func.Call
			if m.Type.IsVariadic() {
				call = m.Func.CallSlice
			}
			setters[m.Name] = append(setters[m.Name], func(s *Session) {
				call(append([]reflect.Value{reflect.ValueOf(s)}, args[1:]...))
			})
		}
	}
	return setters
}

// hierarchyKeys change, one each, the members of fullRow's hierarchy that a decoder would write into in place.
var hierarchyKeys = []string{
	`"children":{"total":9}`,
	`"engine_history":[{"session_id":"other"}]`,
	`"aliases":["other"]`,
	`"queued_unconfirmed":[9]`,
	`"withdrawn_queued_ids":["other"]`,
	`"background_ended":[{"id":"other"}]`,
	`"context_breakdown":{"source":"other","free":9,"mcp_servers":[{"name":"other"}],"rule_sources":[{"label":"other"}]}`,
	`"routes":[{"id":"other"}]`,
	`"route_lease":{"epoch":"other","pinned":{"id":"other"}}`,
	`"archive_source":{"kind":"other"}`,
	`"topic_summary":{"total":9}`,
	`"bot":{"id":"other"}`,
}

// A setter on a copy of a row, then a list decoded into that copy, leave the row as it was: the copy still shares what
// the setter did not replace.
func TestSessionSettersThenDecodeKeepSharedRow(t *testing.T) {
	row := fullRow(t)
	want := rowJSON(t, row)
	update := []byte("{" + strings.Join(hierarchyKeys, ",") + "}")
	var other Session
	if err := json.Unmarshal(update, &other); err != nil {
		t.Fatal(err)
	}
	setters := rowSetters(t)
	setters["another row's members"] = []func(*Session){
		func(s *Session) { s.SetEngineHistory(other.EngineHistory()) },
		func(s *Session) { s.SetBackgroundEnded(other.BackgroundEnded()) },
		func(s *Session) { s.SetRoutes(other.Routes()) },
		func(s *Session) { s.SetBot(other.Bot()) },
		func(s *Session) { s.SetArchiveSource(other.ArchiveSource()) },
	}
	for name, calls := range setters {
		changed := false
		for n, call := range calls {
			cp := row
			call(&cp)
			changed = changed || rowJSON(t, cp) != want
			if got := rowJSON(t, row); got != want {
				t.Fatalf("%s, call %d, changed the row it was copied from:\n got %s\nwant %s", name, n, got, want)
			}
			if err := json.Unmarshal(update, &cp); err != nil {
				t.Fatal(err)
			}
			if got := rowJSON(t, row); got != want {
				t.Fatalf("decoding after %s, call %d, changed the row it was copied from:\n got %s\nwant %s", name, n, got, want)
			}
		}
		if !changed {
			t.Errorf("no call of %s changed its row", name)
		}
	}
}

// An empty archive source, which only another sender writes, is gone after the next setter.
func TestSessionSetterDropsEmptyArchiveSource(t *testing.T) {
	var s Session
	if err := json.Unmarshal([]byte(`{"archive_source":{},"goal_turn":true}`), &s); err != nil {
		t.Fatal(err)
	}
	s.SetGoalTurn(false)
	if s.Hierarchy != nil {
		t.Errorf("the row keeps %+v", s.Hierarchy)
	}
}

// Copies of a row converted for a manager without queued_internal do not append into the array they share.
func TestLegacyQueueOfCopiesDoesNotShareAppends(t *testing.T) {
	row := Session{Queued: []string{"a", "b", "c"}, Hierarchy: &SessionHierarchy{
		QueuedUnconfirmed: append(make([]int, 0, 4), 0, 1, 2), QueuedInternal: 1, QueuedInternalUnconfirmed: 1}}
	long, short := row, row
	short.Queued = short.Queued[:1]
	long.ApplyLegacyQueuedInternal()
	short.ApplyLegacyQueuedInternal()
	if got, want := long.Hierarchy.QueuedUnconfirmed, []int{0, 1, 2, 3}; !reflect.DeepEqual(got, want) {
		t.Errorf("positions %v after another copy was converted, want %v", got, want)
	}
}

// Readers encode a row while others set members of its copies and decode into them (for -race).
func TestSessionRowReadWhileCopiesChange(t *testing.T) {
	row := fullRow(t)
	want := rowJSON(t, row)
	update := []byte("{" + strings.Join(hierarchyKeys, ",") + "}")
	setters := rowSetters(t)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 100 {
				if got, err := json.Marshal(&row); err != nil || string(got) != want {
					t.Errorf("the row reads %s (%v), want %s", got, err, want)
				}
			}
		})
		wg.Go(func() {
			for _, calls := range setters {
				for _, call := range calls {
					cp := row
					call(&cp)
					if err := json.Unmarshal(update, &cp); err != nil {
						t.Error(err)
					}
				}
			}
		})
	}
	wg.Wait()
}

type rowText struct{ name, title, activity, last string }

// rowTexts are what a row's title, activity and last words are written in, the last words cut at 200 runes as a node does.
var rowTexts = []rowText{
	{"english", "Fix the flaky upload test", "Running the integration tests",
		"All 42 tests pass now. The retry loop slept for a fixed second, so a slow runner missed the deadline; it waits for the " +
			"server's ready line instead. Next I'll update the docs and open the pull request"},
	{"chinese", "\u4fee\u590d\u4e0d\u7a33\u5b9a\u7684\u4e0a\u4f20\u6d4b\u8bd5", "\u6b63\u5728\u8fd0\u884c\u96c6\u6210\u6d4b\u8bd5",
		strings.Repeat("\u6d4b\u8bd5\u5df2\u7ecf\u5168\u90e8\u901a\u8fc7\uff0c\u63a5\u4e0b\u6765\u66f4\u65b0\u6587\u6863\u5e76\u63d0\u4ea4\u3002", 10)},
	{"code", "refactor: decode<T>(raw []byte) (T, error)", "grep -rn \"json.Unmarshal(\" --include='*.go' . | head",
		"```go\nif err := json.Unmarshal(raw, &p); err != nil {\n\treturn fmt.Errorf(\"decode <%s>: %w\", name, err)\n}\n" +
			"for i := 0; i < len(p.Rows) && !done; i++ {\n\tout = append(out, p.Rows[i])\n}\n```"},
}

// nodeMembers are what a node knows of a Claude Code session beyond Session's own fields.
type nodeMembers struct {
	at        time.Time
	breakdown *ContextBreakdown // from the transcript
	inventory *ContextBreakdown // the same with the MCP servers and rules it adds
	ended     []BackgroundTask
}

func benchNodeMembers() nodeMembers {
	at := time.Date(2026, 11, 12, 8, 30, 0, 0, time.UTC)
	m := nodeMembers{at: at, breakdown: &ContextBreakdown{Source: ContextBreakdownEstimated, SystemAndRules: Int(21000), ToolsAndMCP: Int(9000),
		Conversation: Int(64000), ToolOutputs: Int(48000), Free: Int(58000)},
		ended: []BackgroundTask{{ID: "b85polnoj", Kind: BackgroundTaskKindShell, Description: "npm test", StartedAt: at, EndedAt: &at, ExitCode: Int(0)}}}
	m.inventory = m.breakdown.Clone()
	m.inventory.MCPServers = []ContextMCPServer{{Name: "persona", EagerTools: 12, EstimatedTokens: 4000}, {Name: "docs", LazyTools: 8}}
	m.inventory.RuleSources = []ContextRuleSource{{Label: "CLAUDE.md", EstimatedTokens: 1800}}
	return m
}

// set runs the setters a node runs on such a row each time it lists it, in its order (node/sessions.go livePaneRow).
func (m *nodeMembers) set(s *Session, words string) {
	s.SetCurrentGitPlace("/src/app-fix", "/src/app-fix", "fix-upload")
	s.SetActivityParts("", words)
	s.SetOutputTokens(18000)
	s.SetContextSampleTime(m.at)
	s.SetPromptCache(NewPromptCache(m.at, PromptCacheTTLUnreported, 142000))
	s.SetContextBreakdown(m.breakdown)
	s.SetGoalTurn(false)
	s.SetBackgroundEnded(m.ended)
	s.SetCreationID("start-1")
	s.SetEngineHistory(nil)
	s.SetPendingChanges(nil, nil)
	s.SetContextBreakdown(m.inventory)
	s.SetAgentIntroduced(true)
}

// nodeRows is a busy machine's list, its rows written in texts by turns.
func nodeRows(texts ...rowText) []Session {
	m := benchNodeMembers()
	rows := make([]Session, 150)
	for i := range rows {
		text := texts[i%len(texts)]
		rows[i] = Session{MachineID: "box", SessionID: fmt.Sprintf("0f9d2c1e-7a4b-4c55-9e1d-%012d", i), Title: text.title,
			Cwd: "/src/app", RepoRoot: "/src/app", Branch: "main", PaneID: fmt.Sprintf("w1:p%d", i), SpaceKind: "herdr", SpaceID: "w1",
			Host: "herdr", Agent: "claude", Model: "claude-test", PermissionMode: "default", Status: StatusWorking, State: StateWorking,
			Activity: text.activity, ActivityAt: &m.at, UpdatedAt: m.at, LastText: text.last, ContextTokens: 142000, ContextWindow: 200000}
		m.set(&rows[i], text.activity)
	}
	return rows
}

// BenchmarkAppendSessionRowTexts writes 150 rows into one buffer, as a node and the hub do for a list, by the text they
// carry.
func BenchmarkAppendSessionRowTexts(b *testing.B) {
	write := func(rows []Session) func(*testing.B) {
		return func(b *testing.B) {
			var buf []byte
			for b.Loop() {
				buf = buf[:0]
				for i := range rows {
					buf, _ = AppendSession(buf, &rows[i])
				}
			}
		}
	}
	b.Run("mixed", write(nodeRows(rowTexts...)))
	for _, text := range rowTexts {
		b.Run(text.name, write(nodeRows(text)))
	}
}

// BenchmarkSessionRowNodeSetters runs the setters a node runs on each of 150 new rows.
func BenchmarkSessionRowNodeSetters(b *testing.B) {
	m := benchNodeMembers()
	rows := make([]Session, 150)
	for b.Loop() {
		clear(rows)
		for i := range rows {
			m.set(&rows[i], rowTexts[0].activity)
		}
	}
}

// BenchmarkSessionRowFoldSetters folds a node's 150 rows, four under each fifth, as the manager does (fleetinventory
// Fold.Apply).
func BenchmarkSessionRowFoldSetters(b *testing.B) {
	list := nodeRows(rowTexts...)
	rows := make([]Session, len(list))
	children := &SessionChildren{Total: 4, Working: 4}
	for b.Loop() {
		copy(rows, list)
		for i := range rows {
			if i%5 == 0 {
				rows[i].SetFoldWithMachine("", "", "", "", children)
			} else {
				rows[i].SetFoldWithMachine("", rows[i-i%5].SessionID, "", "", nil)
			}
		}
	}
}
