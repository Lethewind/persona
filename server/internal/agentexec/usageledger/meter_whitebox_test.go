package usageledger

// White-box tests migrated verbatim from internal/node/usage_test.go (#33387,
// W10-1b1). They drive the real meter core with test-local Source fakes and a
// test-local ZstEngine fake whose StartOffsetFrom/FirstTime/FirstCwd logic is
// copied from the frozen node/usagezst tail-scan helpers so the tests exercise
// the real core entry points (StartOffset/FirstTime/FirstCwd/Meter.Scan).

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/tokenuse"
	"github.com/nwverse/persona/server/internal/tokenuse/usageparse"
)

// ledgerClaudeReply is the node root's claudeReply fixture, copied so the
// migrated tests are self-contained.
func ledgerClaudeReply(ts time.Time, id, model string, in, write1h, read, out int) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":%q,"model":%q,"content":[],"usage":{"input_tokens":%d,`+
		`"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":%d,"cache_creation":{"ephemeral_1h_input_tokens":%d}}}}`+"\n",
		ts.Format(time.RFC3339Nano), id, model, in, write1h, read, out, write1h)
}

// ledgerSource is a test-local Source with a real tokenuse parser.
type ledgerSource struct {
	agent   string
	session func(string) string
	parser  tokenuse.Parser
}

func (s ledgerSource) Agent() string              { return s.agent }
func (s ledgerSource) Paths(_ time.Time) []string { return nil }
func (s ledgerSource) Session(path string) string {
	if s.session != nil {
		return s.session(path)
	}
	return ""
}
func (s ledgerSource) Parser() tokenuse.Parser                     { return s.parser }
func (s ledgerSource) StartDir(string, func(string) string) string { return "" }

func ledgerClaudeSession(path string) string {
	if dir := filepath.Dir(path); filepath.Base(dir) == "subagents" {
		return filepath.Base(filepath.Dir(dir))
	}
	if runs := filepath.Dir(filepath.Dir(path)); filepath.Base(runs) == "workflows" &&
		filepath.Base(filepath.Dir(runs)) == "subagents" {
		return filepath.Base(filepath.Dir(filepath.Dir(runs)))
	}
	return strings.TrimSuffix(filepath.Base(path), ".jsonl")
}

func ledgerCodexSession(path string) string {
	if id := codexrewrite.RolloutID(path); id != "" {
		return id
	}
	return strings.TrimSuffix(strings.TrimSuffix(filepath.Base(path), ".zst"), ".jsonl")
}

// ledgerAdapterFor mirrors the node test's testUsageAdapter selection: a
// rollout-* file is Codex, anything else a Claude Code transcript.
func ledgerAdapterFor(path string) Source {
	if strings.HasPrefix(filepath.Base(path), "rollout-") {
		return ledgerSource{agent: tokenuse.Codex, session: ledgerCodexSession, parser: usageparse.CodexParser(tokenuse.Codex)}
	}
	return ledgerSource{agent: tokenuse.Claude, session: ledgerClaudeSession, parser: usageparse.ClaudeParser()}
}

// ledgerScan scans path the way the node test's scanFile does, with the stat
// and adapter the real usageFiles listing would carry.
func ledgerScan(t *testing.T, m *Meter, path string, cutoff time.Time) {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	m.Scan(Path{Path: path, Stat: st, Source: ledgerAdapterFor(path)}, cutoff)
}

func ledgerMkdir(t *testing.T, parts ...string) string {
	t.Helper()
	p := filepath.Join(parts...)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// ledgerReportMap replicates the node root's usageReportMap exactly, so the
// wire-shape assertions stay identical.
func ledgerReportMap(m *Meter, now time.Time) (map[string]any, bool) {
	rep, ok := m.Report(now)
	if !ok {
		return nil, false
	}
	params := map[string]any{
		"buckets":   rep.Buckets,
		"full":      rep.Full,
		"launchers": rep.Launchers,
	}
	if len(rep.Dirs) > 0 {
		params["dirs"] = rep.Dirs
	}
	return params, true
}

// ledgerFirstTime is usagezst.FirstTime copied for the standalone package
// test's ZstEngine fake.
func ledgerFirstTime(b []byte) time.Time {
	bestIdx := -1
	var bestRest []byte
	for _, key := range [][]byte{[]byte(`"timestamp":"`), []byte(`"created_at":"`)} {
		if i := bytes.Index(b, key); i >= 0 && (bestIdx < 0 || i < bestIdx) {
			bestIdx = i
			bestRest = b[i+len(key):]
		}
	}
	if bestIdx < 0 {
		return time.Time{}
	}
	j := bytes.IndexByte(bestRest, '"')
	if j < 0 {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339Nano, string(bestRest[:j]))
	return t
}

// ledgerFirstCwd is usagezst.FirstCwd copied for the standalone test fake.
func ledgerFirstCwd(b []byte) string {
	key := []byte(`"cwd":"`)
	i := bytes.Index(b, key)
	if i < 0 {
		return ""
	}
	start := i + len(key) - 1
	for j := start + 1; j < len(b); j++ {
		switch b[j] {
		case '\\':
			j++
		case '"':
			var s string
			if err := json.Unmarshal(b[start:j+1], &s); err != nil {
				return ""
			}
			return s
		case '\n':
			return ""
		}
	}
	return ""
}

// ledgerStartOffsetFrom is usagezst.StartOffsetFrom copied for the test fake.
func ledgerStartOffsetFrom(path string, size int64, cutoff time.Time, small int64) (off, probed int64) {
	if size <= small || strings.HasSuffix(path, ".zst") {
		return 0, 0
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	buf := make([]byte, 256<<10)
	const maxLongLineSkip = 16 << 20
	for step := small; ; step *= 2 {
		pos := size - step
		if pos <= 0 {
			return 0, probed
		}
		lineStart := int64(-1)
		var sample []byte
		for scan, skipped := pos, int64(0); scan < size && skipped < maxLongLineSkip; {
			nr, _ := f.ReadAt(buf, scan)
			if nr <= 0 {
				break
			}
			probed += int64(nr)
			chunk := buf[:nr]
			if nl := bytes.IndexByte(chunk, '\n'); nl >= 0 {
				lineStart = scan + int64(nl) + 1
				sample = chunk[nl+1:]
				if len(sample) < 256 && lineStart < size {
					nr2, _ := f.ReadAt(buf, lineStart)
					probed += int64(nr2)
					sample = buf[:nr2]
				}
				break
			}
			scan += int64(nr)
			skipped += int64(nr)
		}
		if lineStart < 0 || lineStart >= size {
			continue
		}
		if ts := ledgerFirstTime(sample); !ts.IsZero() && ts.Before(cutoff) {
			return lineStart, probed
		}
	}
}

// ledgerZst is a minimal ZstEngine: the plaintext tail-scan/head helpers carry
// their real logic; compressed streaming is not exercised by these tests.
type ledgerZst struct{}

func (ledgerZst) IsZst(path string) bool { return strings.HasSuffix(path, ".zst") }
func (ledgerZst) DefaultCacheLimit() int { return 100_000 }
func (ledgerZst) NewBackfillBudget(int) Budget {
	return nil
}
func (ledgerZst) NewBackfillState(Budget) BackfillState {
	panic("ledgerZst.NewBackfillState not used by these tests")
}
func (z ledgerZst) StartOffsetFrom(path string, size int64, cutoff time.Time, small int64) (int64, int64) {
	return ledgerStartOffsetFrom(path, size, cutoff, small)
}
func (ledgerZst) StreamLive(string, int64, OpenFunc, func(io.Reader, func([]byte)) int64, func([]byte)) (int64, bool) {
	panic("ledgerZst.StreamLive not used by these tests")
}
func (ledgerZst) FirstTime(b []byte) time.Time { return ledgerFirstTime(b) }
func (ledgerZst) FirstCwd(b []byte) string     { return ledgerFirstCwd(b) }
func (ledgerZst) HeadCwd(string, OpenFunc, int) string {
	panic("ledgerZst.HeadCwd not used by these tests")
}
func (ledgerZst) ReadHead(context.Context, string, OpenFunc, []byte, func(io.Reader) io.Reader, func(int)) (time.Time, string) {
	panic("ledgerZst.ReadHead not used by these tests")
}

func ledgerRealPath(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

func ledgerCanonicalHome(home string) string {
	return codexhome.CanonicalHome(home, "", ledgerRealPath)
}

// ledgerRolloutThreadID mirrors node.rolloutThreadID: the session_meta header
// is authoritative, the filename UUID a fallback.
func ledgerRolloutThreadID(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	line, _ := bufio.NewReader(f).ReadBytes('\n')
	var header struct {
		Type    string `json:"type"`
		Payload struct {
			ID string `json:"id"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &header) == nil && header.Type == "session_meta" && codexrewrite.IsUUID(header.Payload.ID) {
		return header.Payload.ID
	}
	if id := codexrewrite.RolloutID(path); id != "" && strings.HasSuffix(strings.TrimSuffix(path, ".zst"), id+".jsonl") {
		return id
	}
	return ""
}

// ledgerCodexSource binds Host.CodexSource with the same home walk as the
// node's codexUsageSource, using node-free codexhome/codexrewrite cores.
func ledgerCodexSource(path, legacy string) string {
	for dir := filepath.Dir(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if base := filepath.Base(dir); base == "sessions" || base == "archived_sessions" {
			home := ledgerCanonicalHome(filepath.Dir(dir))
			if id := ledgerRolloutThreadID(path); id != "" && home != "" {
				return codexhome.SourceID(home, id, legacy)
			}
			break
		}
	}
	return ""
}

// ledgerGitTimed runs git the way the node's GitTimed port does for the
// directory resolver's root-commit / remote-get-url calls.
func ledgerGitTimed(ctx context.Context, dir string, timeout time.Duration, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// bindLedgerHost installs the test-local host ports and restores the process
// globals when the test ends.
func bindLedgerHost(t *testing.T) {
	t.Helper()
	old := Host
	Host = hostPorts{
		Open:        os.Open,
		Zst:         ledgerZst{},
		RealPath:    ledgerRealPath,
		GitTimed:    ledgerGitTimed,
		CodexSource: ledgerCodexSource,
	}
	t.Cleanup(func() { Host = old })
}

// ledgerTempRoots overrides the package temp-root list exactly like the node
// test's usageTempRootsAre helper, including physical spellings.
func ledgerTempRoots(t *testing.T, roots ...string) {
	t.Helper()
	old := TempRoots
	var all []string
	for _, r := range roots {
		all = append(all, r, ledgerRealPath(r))
	}
	TempRoots = func() []string { return all }
	t.Cleanup(func() { TempRoots = old })
}

func TestUsageMeterClaude(t *testing.T) {
	bindLedgerHost(t)
	now := time.Date(2026, 10, 29, 12, 0, 30, 0, time.UTC)
	cutoff := now.Add(-Window)
	p := filepath.Join(t.TempDir(), "s.jsonl")
	body := ledgerClaudeReply(now.Add(-30*time.Hour), "old", "claude-opus-5-5", 1, 1, 1, 1) + // before the window
		ledgerClaudeReply(now, "m1", "claude-opus-5-5", 2, 100, 1000, 50) +
		ledgerClaudeReply(now, "m1", "claude-opus-5-5", 2, 100, 1000, 50) + // the same reply's next content block
		`{"type":"user","timestamp":"` + now.Format(time.RFC3339) + `","message":{"content":"usage"}}` + "\n" +
		ledgerClaudeReply(now, "m2", "<synthetic>", 0, 0, 0, 0) +
		ledgerClaudeReply(now.Add(time.Minute), "m3", "claude-sonnet-5-5", 5, 0, 10, 7) +
		`{"type":"assistant","timestamp":"` // unfinished line: left for the next scan
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	m := NewMeter()
	ledgerScan(t, m, p, cutoff)
	if len(m.Buckets) != 2 {
		t.Fatalf("buckets = %d, want 2: %+v", len(m.Buckets), m.Buckets)
	}
	b := m.Buckets[Key{Minute: now.Unix() / 60 * 60, Model: "claude-opus-5-5", Launcher: "", Agent: tokenuse.Claude, Dir: ""}]
	if b == nil || b.Input != 2 || b.CacheWrite != 100 || b.CacheRead != 1000 || b.Output != 50 || b.Requests != 1 {
		t.Fatalf("opus bucket = %+v", b)
	}
	if want := int64(len(body) - len(`{"type":"assistant","timestamp":"`)); m.Files[p].Off != want {
		t.Fatalf("offset = %d, want %d (before the unfinished line)", m.Files[p].Off, want)
	}
	// The line is finished later: only it is read.
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(now.Add(time.Minute).Format(time.RFC3339Nano) + `","message":{"id":"m4","model":"claude-sonnet-5-5","usage":{"output_tokens":3}}}` + "\n")
	f.Close()
	m.Dirty = map[Key]bool{}
	ledgerScan(t, m, p, cutoff)
	s := m.Buckets[Key{Minute: now.Unix()/60*60 + 60, Model: "claude-sonnet-5-5", Launcher: "", Agent: tokenuse.Claude, Dir: ""}]
	if s == nil || s.Output != 10 || s.Requests != 2 || len(m.Dirty) != 1 {
		t.Fatalf("sonnet bucket = %+v, dirty %v", s, m.Dirty)
	}
	// Reports: everything first, then only what changed, then nothing.
	params, ok := ledgerReportMap(m, now)
	if !ok || !params["full"].(bool) {
		t.Fatalf("first report = %v", params)
	}
	if _, ok := ledgerReportMap(m, now.Add(time.Second)); ok {
		t.Fatal("a report without changes")
	}
}

func TestUsageMeterCodex(t *testing.T) {
	bindLedgerHost(t)
	now := time.Now().UTC()
	line := func(kind, payload string) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":%q,"payload":%s}`+"\n", now.Format(time.RFC3339Nano), kind, payload)
	}
	count := func(total, in, cached, out int) string {
		return line("event_msg", fmt.Sprintf(`{"type":"token_count","info":{"total_token_usage":{"total_tokens":%d},`+
			`"last_token_usage":{"input_tokens":%d,"cached_input_tokens":%d,"output_tokens":%d}}}`, total, in, cached, out))
	}
	body := line("session_meta", `{"id":"0199a213-81c0-7800-8aa1-bbab2a035a54"}`) +
		line("turn_context", `{"model":"gpt-6-codex"}`) + count(1000, 900, 800, 100) +
		count(1000, 900, 800, 100) + // repeated with a rate limit update
		line("event_msg", `{"type":"token_count","info":null}`) + count(1500, 450, 400, 50)
	dir := ledgerMkdir(t, t.TempDir(), "sessions")
	p := filepath.Join(dir, "rollout-2026-10-29T10-00-00-0199a213-81c0-7800-8aa1-bbab2a035a53.jsonl")
	os.WriteFile(p, []byte(body), 0o600)
	m := NewMeter()
	m.Sessions, m.LegacyCodex = true, t.TempDir()
	ledgerScan(t, m, p, now.Add(-time.Hour))
	id := codexhome.SourceID(ledgerCanonicalHome(filepath.Dir(dir)), "0199a213-81c0-7800-8aa1-bbab2a035a54", m.LegacyCodex)
	b := m.Buckets[Key{Minute: now.Unix() / 60 * 60, Model: "gpt-6-codex", Launcher: "", Agent: tokenuse.Codex, Dir: ""}]
	if b == nil || b.Requests != 2 || b.Input != 150 || b.CacheRead != 1200 || b.Output != 150 || b.Sessions[id].Requests != 2 {
		t.Fatalf("codex bucket = %+v", b)
	}
}

func TestUsageStartOffset(t *testing.T) {
	bindLedgerHost(t)
	now := time.Now().UTC()
	cutoff := now.Add(-time.Hour)
	var sb strings.Builder
	pad := strings.Repeat("x", 4000)
	for i := 0; sb.Len() < 12<<20; i++ {
		fmt.Fprintf(&sb, `{"type":"user","timestamp":%q,"pad":%q}`+"\n", now.Add(-5*time.Hour).Format(time.RFC3339Nano), pad)
	}
	old := sb.Len()
	sb.WriteString(ledgerClaudeReply(now, "m1", "claude-opus-5-5", 1, 0, 0, 9))
	p := filepath.Join(t.TempDir(), "big.jsonl")
	os.WriteFile(p, []byte(sb.String()), 0o600)
	off := StartOffset(p, int64(sb.Len()), cutoff)
	if off == 0 || off > int64(old) {
		t.Fatalf("start offset = %d, want inside the old part (%d bytes)", off, old)
	}
	m := NewMeter()
	ledgerScan(t, m, p, cutoff)
	if b := m.Buckets[Key{Minute: now.Unix() / 60 * 60, Model: "claude-opus-5-5", Launcher: "", Agent: tokenuse.Claude, Dir: ""}]; b == nil || b.Output != 9 {
		t.Fatalf("bucket = %+v", b)
	}
}

func TestEachLineSkipsHugeLines(t *testing.T) {
	huge := strings.Repeat("y", MaxLine+10)
	var got []string
	n := EachLine(strings.NewReader("a\n"+huge+"\nb\npartial"), func(l []byte) { got = append(got, string(l)) })
	if strings.Join(got, ",") != "a,b" || n != int64(len("a\n"+huge+"\nb\n")) {
		t.Fatalf("lines = %v, consumed %d", got, n)
	}
}

// A fork copies the replies it starts from into the new file (Claude Code's --fork-session, Codex's fork): they are
// counted once; the fork's own replies are counted, under the fork's launcher.
func TestUsageMeterCountsAForkOnce(t *testing.T) {
	bindLedgerHost(t)
	now := time.Now().UTC().Truncate(time.Minute).Add(30 * time.Second)
	dir := t.TempDir()
	orig := filepath.Join(dir, "proj", "s-orig.jsonl")
	fork := filepath.Join(dir, "proj", "s-fork.jsonl")
	sub := filepath.Join(dir, "proj", "s-orig", "subagents", "agent-a1.jsonl")
	for _, p := range []string{orig, sub} {
		os.MkdirAll(filepath.Dir(p), 0o700)
	}
	shared := ledgerClaudeReply(now, "m1", "claude-opus-5-5", 10, 0, 100, 5) + ledgerClaudeReply(now, "m2", "claude-opus-5-5", 10, 0, 100, 5)
	os.WriteFile(orig, []byte(shared), 0o600)
	os.WriteFile(fork, []byte(shared+ledgerClaudeReply(now, "m3", "claude-opus-5-5", 10, 0, 100, 5)), 0o600)
	os.WriteFile(sub, []byte(ledgerClaudeReply(now, "a1", "claude-haiku-5-5", 1, 0, 0, 1)), 0o600)
	m := NewMeter()
	m.LauncherOf = func(s string) string { return map[string]string{"s-orig": "claude", "s-fork": "sonnetcc"}[s] }
	for _, p := range []string{orig, fork, sub} {
		ledgerScan(t, m, p, now.Add(-time.Hour))
	}
	minute := now.Unix() / 60 * 60
	if b := m.Buckets[Key{Minute: minute, Model: "claude-opus-5-5", Launcher: "claude", Agent: tokenuse.Claude, Dir: ""}]; b == nil || b.Requests != 2 || b.Output != 10 {
		t.Fatalf("the original's bucket = %+v", b)
	}
	if b := m.Buckets[Key{Minute: minute, Model: "claude-opus-5-5", Launcher: "sonnetcc", Agent: tokenuse.Claude, Dir: ""}]; b == nil || b.Requests != 1 || b.Output != 5 {
		t.Fatalf("the fork's bucket = %+v (its copies of m1, m2 are not counted again)", b)
	}
	if b := m.Buckets[Key{Minute: minute, Model: "claude-haiku-5-5", Launcher: "claude", Agent: tokenuse.Claude, Dir: ""}]; b == nil || b.Requests != 1 {
		t.Fatalf("the subagent's bucket = %+v (its session's launcher)", b)
	}
	// Rewritten from the start (the file shrank): read again, nothing counted twice.
	os.WriteFile(orig, []byte(ledgerClaudeReply(now, "m1", "claude-opus-5-5", 10, 0, 100, 5)), 0o600)
	ledgerScan(t, m, orig, now.Add(-time.Hour))
	if b := m.Buckets[Key{Minute: minute, Model: "claude-opus-5-5", Launcher: "claude", Agent: tokenuse.Claude, Dir: ""}]; b.Requests != 2 {
		t.Fatalf("after the rewrite = %+v", b)
	}
	// The counted replies leave with the window.
	m.Prune(now.Add(time.Hour))
	if len(m.Counted) != 0 {
		t.Fatalf("counted after the window = %v", m.Counted)
	}
	params, _ := ledgerReportMap(m, now)
	if params["launchers"] != true {
		t.Fatalf("report = %v: it says its buckets name their launcher", params)
	}
}

func TestUsageMeterCountsACodexForkOnce(t *testing.T) {
	bindLedgerHost(t)
	now := time.Now().UTC()
	line := func(kind, payload string) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":%q,"payload":%s}`+"\n", now.Format(time.RFC3339Nano), kind, payload)
	}
	count := func(total, in, cached, out int) string {
		return line("event_msg", fmt.Sprintf(`{"type":"token_count","info":{"total_token_usage":{"total_tokens":%d},`+
			`"last_token_usage":{"input_tokens":%d,"cached_input_tokens":%d,"output_tokens":%d}}}`, total, in, cached, out))
	}
	dir := t.TempDir()
	a := filepath.Join(dir, "rollout-2026-10-29T10-00-00-0199a213-81c0-7800-8aa1-bbab2a035a53.jsonl")
	b := filepath.Join(dir, "rollout-2026-10-29T11-00-00-0199a213-81c0-7800-8aa1-ccccccccccccc.jsonl")
	history := line("turn_context", `{"model":"gpt-6-codex"}`) + count(1000, 900, 800, 100)
	os.WriteFile(a, []byte(history), 0o600)
	os.WriteFile(b, []byte(history+count(1600, 500, 400, 100)), 0o600)
	m := NewMeter()
	sessions := map[string]bool{}
	m.LauncherOf = func(s string) string { sessions[s] = true; return "codex" }
	ledgerScan(t, m, a, now.Add(-time.Hour))
	ledgerScan(t, m, b, now.Add(-time.Hour))
	got := m.Buckets[Key{Minute: now.Unix() / 60 * 60, Model: "gpt-6-codex", Launcher: "codex", Agent: tokenuse.Codex, Dir: ""}]
	if got == nil || got.Requests != 2 || got.Output != 200 {
		t.Fatalf("bucket = %+v, want the shared request once and the fork's own", got)
	}
	if !sessions["0199a213-81c0-7800-8aa1-bbab2a035a53"] {
		t.Fatalf("sessions asked = %v, want the rollout's thread id", sessions)
	}
}

func TestUsageSession(t *testing.T) {
	bindLedgerHost(t)
	for path, want := range map[string]string{
		"/h/.claude/projects/-p/0f1e.jsonl":                                                                    "0f1e",
		"/h/.claude/projects/-p/0f1e/subagents/agent-a1.jsonl":                                                 "0f1e",
		"/h/.claude/projects/-p/0f1e/subagents/workflows/wf_9c/agent-a2.jsonl":                                 "0f1e",
		"/h/.codex/sessions/2026/10/29/rollout-2026-10-29T10-00-00-0199a213-81c0-7800-8aa1-bbab2a035a53.jsonl": "0199a213-81c0-7800-8aa1-bbab2a035a53",
	} {
		if got := ledgerAdapterFor(path).Session(path); got != want {
			t.Errorf("session(%s) = %q, want %q", path, got, want)
		}
	}
}

// A request's later lines that say more (Claude Code up to 2.1.306 wrote the output so far on each content block) add
// what grew to the request's bucket, not another reply; a copy of the request in another file adds nothing, its later
// lines included; Claude Code's own error replies count none.
func TestUsageMeterCountsARequestAtItsMost(t *testing.T) {
	bindLedgerHost(t)
	now := time.Now().UTC().Truncate(time.Minute).Add(30 * time.Second)
	dir := t.TempDir()
	grow := ledgerClaudeReply(now, "m1", "claude-opus-5-5", 2, 0, 100, 5) + ledgerClaudeReply(now.Add(31*time.Second), "m1", "claude-opus-5-5", 2, 0, 100, 9)
	orig, fork := filepath.Join(dir, "s1.jsonl"), filepath.Join(dir, "s2.jsonl")
	apiError := strings.Replace(ledgerClaudeReply(now, "m2", "claude-opus-5-5", 7, 0, 0, 7), `"type":"assistant"`, `"type":"assistant","isApiErrorMessage":true`, 1)
	os.WriteFile(orig, []byte(grow+apiError), 0o600)
	os.WriteFile(fork, []byte(grow), 0o600)
	m := NewMeter()
	m.Sessions = true
	ledgerScan(t, m, orig, now.Add(-time.Hour))
	ledgerScan(t, m, fork, now.Add(-time.Hour))
	if len(m.Buckets) != 1 {
		t.Fatalf("buckets %+v, want the request's minute only", m.Buckets)
	}
	if b := m.Buckets[Key{Minute: now.Unix() / 60 * 60, Model: "claude-opus-5-5", Launcher: "", Agent: tokenuse.Claude, Dir: ""}]; b == nil || b.Requests != 1 || b.Output != 9 || b.Input != 2 || b.CacheRead != 100 || len(b.Sessions) != 1 || b.Sessions["s1"].Output != 9 {
		t.Fatalf("bucket = %+v, want one request at its most", b)
	}
}
