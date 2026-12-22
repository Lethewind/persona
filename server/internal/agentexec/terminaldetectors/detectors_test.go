package terminaldetectors_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/agentexec/terminaldetectors"
)

const (
	claudeSession = "1a2b3c4d-5e6f-7a8b-9c0d-1e2f3a4b5c6d"
	agyConv       = "01234567-89ab-cdef-0123-456789abcdef"
	traexSession  = "abcdef1234567890"
)

func snap(id string) agentexec.TerminalSnapshot {
	return agentexec.TerminalSnapshot{Ref: agentexec.PaneRef{Kind: "herdr", ID: id}}
}

func detectOne(t *testing.T, d agentexec.TerminalDetector, s agentexec.TerminalSnapshot) agentexec.PaneClaim {
	t.Helper()
	claims, err := d.Detect(context.Background(), []agentexec.TerminalSnapshot{s})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if len(claims) != 1 {
		t.Fatalf("claims = %d, want 1: %+v", len(claims), claims)
	}
	return claims[0]
}

func detectNone(t *testing.T, d agentexec.TerminalDetector, s agentexec.TerminalSnapshot) {
	t.Helper()
	claims, err := d.Detect(context.Background(), []agentexec.TerminalSnapshot{s})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if len(claims) != 0 {
		t.Fatalf("claims = %+v, want none", claims)
	}
}

func hasEvidence(c agentexec.PaneClaim, kind agentexec.ClaimEvidenceKind) bool {
	for _, e := range c.Evidence {
		if e.Kind == kind {
			return true
		}
	}
	return false
}

// nthErrContext reports canceled on the nth Err call, making cancellation
// between panes deterministic without timing or goroutines.
type nthErrContext struct {
	context.Context
	calls    int
	cancelAt int
}

func (c *nthErrContext) Err() error {
	c.calls++
	if c.calls >= c.cancelAt {
		return context.Canceled
	}
	return nil
}

// TestBuiltinDetectorContract pins the shared Detect contract for all four real
// implementations: cancellation before and during a scan returns no partial
// claims, the input snapshots stay unchanged, and each typical argv sample is
// claimed only by its own family.
func TestBuiltinDetectorContract(t *testing.T) {
	t.Parallel()

	claudeSample := snap("contract-claude")
	claudeSample.ForegroundArgv = []string{"claude", "--resume", claudeSession}
	codexSample := snap("contract-codex")
	codexSample.ForegroundArgv = []string{"codex", "resume", agyConv}
	agySample := snap("contract-agy")
	agySample.ForegroundArgv = []string{"agy", "--conversation", agyConv}
	traexSample := snap("contract-traex")
	traexSample.ForegroundArgv = []string{"traex", "resume", traexSession}

	drivers := []struct {
		name     string
		family   agentexec.Family
		detector agentexec.TerminalDetector
		sample   agentexec.TerminalSnapshot
	}{
		{"claude", agentexec.FamilyClaude, terminaldetectors.ClaudeTerminalDetector{}, claudeSample},
		{"codex", agentexec.FamilyCodex, terminaldetectors.CodexTerminalDetector{}, codexSample},
		{"agy", agentexec.FamilyAgy, terminaldetectors.AgyTerminalDetector{}, agySample},
		{"traex", agentexec.FamilyTraex, terminaldetectors.TraexTerminalDetector{}, traexSample},
	}

	for _, tc := range drivers {
		t.Run(tc.name, func(t *testing.T) {
			for _, wantErr := range []error{context.Canceled, context.DeadlineExceeded} {
				var ctx context.Context
				var cancel context.CancelFunc
				if wantErr == context.DeadlineExceeded {
					ctx, cancel = context.WithDeadline(context.Background(), time.Unix(0, 0))
				} else {
					ctx, cancel = context.WithCancel(context.Background())
					cancel()
				}
				claims, err := tc.detector.Detect(ctx, []agentexec.TerminalSnapshot{tc.sample})
				cancel()
				if !errors.Is(err, wantErr) {
					t.Errorf("pre-canceled Detect error = %v, want %v", err, wantErr)
				}
				if claims != nil {
					t.Errorf("pre-canceled Detect claims = %+v, want nil", claims)
				}
			}

			// Entry check plus the check before each of the two panes: cancel
			// before the second pane and expect no partial result.
			ctx := &nthErrContext{Context: context.Background(), cancelAt: 3}
			claims, err := tc.detector.Detect(ctx, []agentexec.TerminalSnapshot{tc.sample, tc.sample})
			if !errors.Is(err, context.Canceled) {
				t.Errorf("mid-scan Detect error = %v, want context.Canceled", err)
			}
			if claims != nil {
				t.Errorf("mid-scan Detect claims = %+v, want nil", claims)
			}
		})
	}

	t.Run("input unchanged and cross-driver samples stay unclaimed", func(t *testing.T) {
		for _, sample := range drivers {
			for _, detector := range drivers {
				t.Run(sample.name+"/"+detector.name, func(t *testing.T) {
					panes := []agentexec.TerminalSnapshot{sample.sample}
					before := []agentexec.TerminalSnapshot{panes[0].Clone()}
					claims, err := detector.detector.Detect(context.Background(), panes)
					if err != nil {
						t.Fatalf("Detect: %v", err)
					}
					if !reflect.DeepEqual(panes, before) {
						t.Fatalf("Detect mutated its input:\ngot  %+v\nwant %+v", panes, before)
					}
					wantClaims := 0
					if sample.family == detector.family {
						wantClaims = 1
					}
					if len(claims) != wantClaims {
						t.Fatalf("claims = %+v, want %d for sample %q", claims, wantClaims, sample.name)
					}
					for _, c := range claims {
						if c.Adapter.Family != sample.family {
							t.Errorf("claim family = %q, want %q", c.Adapter.Family, sample.family)
						}
					}
				})
			}
		}
	})
}

// ---- registration ----

func TestRegisterBuiltinTerminalDetectors(t *testing.T) {
	reg := &agentexec.Registry{}
	if err := terminaldetectors.RegisterBuiltinTerminalDetectors(reg); err != nil {
		t.Fatalf("register: %v", err)
	}
	want := []agentexec.AdapterKey{
		{Family: agentexec.FamilyClaude, Protocol: agentexec.ProtocolCLI},
		{Family: agentexec.FamilyCodex, Protocol: agentexec.ProtocolAppServer},
		{Family: agentexec.FamilyAgy, Protocol: agentexec.ProtocolACP},
		{Family: agentexec.FamilyTraex, Protocol: agentexec.ProtocolCLI},
	}
	for _, key := range want {
		if _, ok := reg.Detectors.Lookup(key); !ok {
			t.Errorf("missing detector for %+v", key)
		}
	}
	// Registration is idempotent only in the sense that a second registration is
	// a programming error; the table rejects the duplicate.
	if err := terminaldetectors.RegisterBuiltinTerminalDetectors(reg); err == nil {
		t.Fatal("second registration unexpectedly succeeded")
	}
	var nilReg *agentexec.Registry
	if err := terminaldetectors.RegisterBuiltinTerminalDetectors(nilReg); err == nil {
		t.Fatal("nil registry registration unexpectedly succeeded")
	}
}

// ---- Claude ----

func TestClaudeDetectorArgvResume(t *testing.T) {
	d := terminaldetectors.ClaudeTerminalDetector{}
	s := snap("c1")
	s.ForegroundArgv = []string{"claude", "--resume", claudeSession}
	c := detectOne(t, d, s)
	if c.Adapter.Family != agentexec.FamilyClaude || c.Adapter.Protocol != agentexec.ProtocolCLI {
		t.Errorf("adapter = %+v", c.Adapter)
	}
	if c.SessionID != agentexec.SessionID(claudeSession) {
		t.Errorf("session = %q, want %q", c.SessionID, claudeSession)
	}
	if c.Confidence != agentexec.ConfidenceHigh || !hasEvidence(c, agentexec.EvidenceArgv) {
		t.Errorf("claim = %+v, want high argv evidence", c)
	}
}

func TestClaudeDetectorNodeWrapperAndSessionFlag(t *testing.T) {
	d := terminaldetectors.ClaudeTerminalDetector{}
	s := snap("c2")
	s.ForegroundArgv = []string{"node", "/usr/local/lib/node_modules/@anthropic-ai/claude-code/cli.js", "--session-id", claudeSession}
	c := detectOne(t, d, s)
	if c.SessionID != agentexec.SessionID(claudeSession) {
		t.Errorf("session = %q, want %q", c.SessionID, claudeSession)
	}

	// Equals form and -r short form.
	s.ForegroundArgv = []string{"/usr/bin/claude", "--resume=" + claudeSession}
	if c := detectOne(t, d, s); c.SessionID != agentexec.SessionID(claudeSession) {
		t.Errorf("equals resume session = %q", c.SessionID)
	}
	s.ForegroundArgv = []string{"claude", "-r", "abc12345"}
	if c := detectOne(t, d, s); c.SessionID != "abc12345" {
		t.Errorf("-r session = %q", c.SessionID)
	}
}

func TestClaudeDetectorForkSessionInvalidates(t *testing.T) {
	d := terminaldetectors.ClaudeTerminalDetector{}
	s := snap("c3")
	s.ForegroundArgv = []string{"claude", "--resume", "abc12345", "--fork-session"}
	c := detectOne(t, d, s)
	if c.SessionID != "" {
		t.Errorf("fork-session must invalidate extraction, got %q", c.SessionID)
	}

	// Flags after "--" are not parsed.
	s.ForegroundArgv = []string{"claude", "--", "--resume", "abc12345"}
	if c := detectOne(t, d, s); c.SessionID != "" {
		t.Errorf("post-dashdash resume must be ignored, got %q", c.SessionID)
	}
}

func TestClaudeDetectorEnvAndHost(t *testing.T) {
	d := terminaldetectors.ClaudeTerminalDetector{}

	s := snap("c4")
	s.ForegroundArgv = []string{"bash"}
	s.Env = map[string]string{"CLAUDECODE": "1", "CLAUDE_CODE_SESSION_ID": claudeSession}
	c := detectOne(t, d, s)
	if c.SessionID != agentexec.SessionID(claudeSession) || !hasEvidence(c, agentexec.EvidenceEnv) {
		t.Errorf("env claim = %+v", c)
	}
	if c.Confidence != agentexec.ConfidenceMedium {
		t.Errorf("confidence = %s, want medium", c.Confidence)
	}

	s = snap("c5")
	s.HostApp = "claude-code"
	s.HostStatus = agentexec.TerminalStateWorking
	c = detectOne(t, d, s)
	if !hasEvidence(c, agentexec.EvidenceHostStatus) || c.Confidence != agentexec.ConfidenceMedium {
		t.Errorf("host claim = %+v", c)
	}
}

func TestClaudeDetectorTitleFallbackGatedByShell(t *testing.T) {
	d := terminaldetectors.ClaudeTerminalDetector{}

	// A stale Claude Code title while a shell is foreground must not claim.
	s := snap("c6")
	s.ForegroundArgv = []string{"zsh"}
	s.Title = "Claude Code"
	detectNone(t, d, s)

	// Non-shell foreground carrying the branded title is a low-confidence fallback.
	s.ForegroundArgv = []string{"/usr/bin/vim"}
	c := detectOne(t, d, s)
	if c.Confidence != agentexec.ConfidenceLow || !hasEvidence(c, agentexec.EvidenceTitle) {
		t.Errorf("title fallback = %+v, want low title claim", c)
	}
}

func TestClaudeDetectorUnknownFailClosed(t *testing.T) {
	d := terminaldetectors.ClaudeTerminalDetector{}
	s := snap("c7")
	s.ForegroundArgv = []string{"vim", "README.md"}
	s.Title = "vim"
	detectNone(t, d, s)
}

// TestClaudeDetectorArgvOnlyInspectsLaunchPositions pins the P1 fix: a "claude"
// token in an arbitrary argument position must not identify Claude Code.
func TestClaudeDetectorArgvOnlyInspectsLaunchPositions(t *testing.T) {
	d := terminaldetectors.ClaudeTerminalDetector{}

	negatives := [][]string{
		{"vim", "claude"},
		{"vim", "README.md", "claude"},
		{"codex", "exec", "claude"},
		{"codex", "exec", "claude", "--resume", claudeSession},
		{"vim", "/usr/local/lib/node_modules/@anthropic-ai/claude-code/cli.js"},
		{"node", "/some/other/script.js", "claude"},
		{"env", "vim", "claude"},
	}
	for _, argv := range negatives {
		s := snap("neg")
		s.ForegroundArgv = argv
		s.Title = "some unrelated title"
		detectNone(t, d, s)
	}

	// Flag-wrapped node entry script is still recognized at the script position.
	s := snap("pos1")
	s.ForegroundArgv = []string{"node", "--max-old-space-size=4096", "/usr/local/lib/node_modules/@anthropic-ai/claude-code/cli.js"}
	if c := detectOne(t, d, s); c.Adapter.Family != agentexec.FamilyClaude || c.Confidence != agentexec.ConfidenceHigh {
		t.Fatalf("flag-wrapped cli.js should be a high argv claim: %+v", c)
	}

	// `env` wrappers resolve the real command / interpreter script.
	for _, argv := range [][]string{
		{"env", "claude"},
		{"/usr/bin/env", "NODE_OPTIONS=--max-old-space-size=4096", "node", "/usr/local/lib/node_modules/@anthropic-ai/claude-code/cli.js"},
		{"env", "-u", "FOO", "claude", "--resume", claudeSession},
	} {
		s := snap("pos2")
		s.ForegroundArgv = argv
		c := detectOne(t, d, s)
		if c.Adapter.Family != agentexec.FamilyClaude || !hasEvidence(c, agentexec.EvidenceArgv) {
			t.Errorf("%v: want claude argv claim, got %+v", argv, c)
		}
	}
}

// TestClaudeDetectorTitleFallbackRequiresNonShellForeground extends the shell
// gate to login-shell argv[0] dashes, the full host.ShellProgram set and an
// empty/unknown foreground.
func TestClaudeDetectorTitleFallbackRequiresNonShellForeground(t *testing.T) {
	d := terminaldetectors.ClaudeTerminalDetector{}

	shellArgv := [][]string{
		{"zsh"}, {"-zsh"}, {"/bin/zsh"}, {"-bash"}, {"bash"}, {"sh"}, {"-sh"},
		{"tcsh"}, {"-tcsh"}, {"/bin/tcsh"}, {"csh"}, {"nu"}, {"elvish"},
		{"xonsh"}, {"ksh"}, {"dash"}, {"fish"}, {"pwsh"}, {"powershell"},
		{"ash"}, {"cmd"}, {`C:\Windows\System32\cmd.exe`},
		{`C:\Program Files\PowerShell\7\pwsh.EXE`}, {`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.EXE`},
	}
	for _, argv := range shellArgv {
		s := snap("shell")
		s.ForegroundArgv = argv
		s.Title = "Claude Code"
		detectNone(t, d, s)
	}

	// No foreground evidence at all must not fall back to the title.
	for _, argv := range [][]string{nil, {}, {""}} {
		s := snap("empty")
		s.ForegroundArgv = argv
		s.Title = "Claude Code"
		detectNone(t, d, s)
	}

	// A positive non-shell foreground still gets the low-confidence title claim.
	s := snap("editor")
	s.ForegroundArgv = []string{"/usr/bin/vim"}
	s.Title = "Claude Code"
	c := detectOne(t, d, s)
	if c.Confidence != agentexec.ConfidenceLow || !hasEvidence(c, agentexec.EvidenceTitle) {
		t.Fatalf("non-shell title fallback = %+v, want low title claim", c)
	}
}

// ---- Codex ----

func TestCodexDetectorResumeForms(t *testing.T) {
	d := terminaldetectors.CodexTerminalDetector{}

	s := snap("x1")
	s.ForegroundArgv = []string{"codex", "resume", agyConv}
	c := detectOne(t, d, s)
	if c.Adapter.Family != agentexec.FamilyCodex {
		t.Fatalf("family = %q", c.Adapter.Family)
	}
	if c.SessionID != agentexec.SessionID(agyConv) || c.Confidence != agentexec.ConfidenceHigh {
		t.Errorf("resume claim = %+v", c)
	}

	// Leading remote endpoint flags before the resume subcommand.
	s.ForegroundArgv = []string{"codex", "--remote", "https://hub.example", "--no-alt-screen", "resume", traexSession}
	if c := detectOne(t, d, s); c.SessionID != agentexec.SessionID(traexSession) {
		t.Errorf("remote resume session = %q", c.SessionID)
	}

	// node + codex script lookup.
	s.ForegroundArgv = []string{"node", "/opt/codex/bin/codex.js", "resume", traexSession}
	if c := detectOne(t, d, s); c.SessionID != agentexec.SessionID(traexSession) {
		t.Errorf("node codex session = %q", c.SessionID)
	}
}

func TestCodexDetectorEnvHostAndTitleCorroboration(t *testing.T) {
	d := terminaldetectors.CodexTerminalDetector{}

	s := snap("x2")
	s.Env = map[string]string{"CODEX_THREAD_ID": traexSession}
	c := detectOne(t, d, s)
	if c.SessionID != agentexec.SessionID(traexSession) || !hasEvidence(c, agentexec.EvidenceEnv) {
		t.Errorf("env claim = %+v", c)
	}

	s = snap("x3")
	s.HostApp = "codex"
	c = detectOne(t, d, s)
	if !hasEvidence(c, agentexec.EvidenceHostStatus) {
		t.Errorf("host claim = %+v", c)
	}

	// Title shape alone must never identify Codex.
	s = snap("x4")
	s.Title = "Fix flaky test | /home/u/proj"
	detectNone(t, d, s)

	// Title corroborates an argv claim.
	s.ForegroundArgv = []string{"codex"}
	s.Title = "Fix flaky test | /home/u/proj"
	c = detectOne(t, d, s)
	if !hasEvidence(c, agentexec.EvidenceTitle) {
		t.Errorf("want title corroboration, got %+v", c.Evidence)
	}
}

func TestCodexDetectorRejectsShellWrapper(t *testing.T) {
	d := terminaldetectors.CodexTerminalDetector{}
	s := snap("x5")
	s.ForegroundArgv = []string{"sh", "-c", "codex resume abcdef1234567890"}
	detectNone(t, d, s)
}

// ---- Agy ----

func TestAgyDetectorConversation(t *testing.T) {
	d := terminaldetectors.AgyTerminalDetector{}

	s := snap("a1")
	s.ForegroundArgv = []string{"agy", "--conversation", agyConv}
	c := detectOne(t, d, s)
	if c.Adapter.Family != agentexec.FamilyAgy {
		t.Fatalf("family = %q", c.Adapter.Family)
	}
	if c.SessionID != agentexec.SessionID(agyConv) || c.Confidence != agentexec.ConfidenceHigh {
		t.Errorf("conversation claim = %+v", c)
	}

	s.ForegroundArgv = []string{"agy", "-r=" + agyConv}
	if c := detectOne(t, d, s); c.SessionID != agentexec.SessionID(agyConv) {
		t.Errorf("-r= session = %q", c.SessionID)
	}

	// Malformed UUID is not accepted as a conversation id but the family is still
	// claimed from argv with no session.
	s.ForegroundArgv = []string{"agy", "--conversation", "not-a-uuid"}
	c = detectOne(t, d, s)
	if c.SessionID != "" {
		t.Errorf("invalid uuid session = %q, want empty", c.SessionID)
	}
}

func TestAgyDetectorACPIsSharedWriter(t *testing.T) {
	d := terminaldetectors.AgyTerminalDetector{}

	for _, argv := range [][]string{
		{"agy", "acp"},
		{"agy", "--settings", "/tmp/s.json", "acp"},
		{"agy", "--model", "gemini", "acp"},
	} {
		s := snap("a2")
		s.ForegroundArgv = argv
		c := detectOne(t, d, s)
		if !c.SharedWriter {
			t.Errorf("%v: want SharedWriter claim", argv)
		}
		if hasEvidence(c, agentexec.EvidenceArgv) {
			t.Errorf("%v: shared acp claim must not carry argv evidence, got %+v", argv, c.Evidence)
		}
		if !hasEvidence(c, agentexec.EvidenceWriterLock) {
			t.Errorf("%v: want writer_lock evidence", argv)
		}
	}

	// The token after a value-taking flag is consumed as its value, so this is
	// NOT an acp subcommand (fail closed to a plain agy claim).
	s := snap("a3")
	s.ForegroundArgv = []string{"agy", "--settings", "acp"}
	c := detectOne(t, d, s)
	if c.SharedWriter {
		t.Errorf("value-consumed acp must not be treated as the subcommand: %+v", c)
	}

	// Unknown flag before acp fails closed: it is a plain agy invocation.
	s.ForegroundArgv = []string{"agy", "--totally-unknown", "acp"}
	c = detectOne(t, d, s)
	if c.SharedWriter {
		t.Errorf("unknown flag must fail closed, got shared claim %+v", c)
	}
}

// TestAgyDetectorACPRequiresAgyProgram pins the P3 gate: agyArgvIsACP scans
// argument positions, so the ACP subcommand must only be recognized when the
// executable itself is agy.
func TestAgyDetectorACPRequiresAgyProgram(t *testing.T) {
	d := terminaldetectors.AgyTerminalDetector{}
	for _, argv := range [][]string{
		{"vim", "acp"},
		{"/usr/bin/vim", "acp"},
		{"codex", "exec", "acp"},
		{"node", "/some/agy-like/script.js", "acp"},
	} {
		s := snap("not-agy")
		s.ForegroundArgv = argv
		detectNone(t, d, s)
	}

	// The genuine agy ACP companion is still a shared writer.
	s := snap("agy-acp")
	s.ForegroundArgv = []string{"agy", "acp"}
	c := detectOne(t, d, s)
	if !c.SharedWriter {
		t.Fatalf("agy acp must remain a shared writer claim: %+v", c)
	}
}

func TestAgyDetectorEnvAndHost(t *testing.T) {
	d := terminaldetectors.AgyTerminalDetector{}

	s := snap("a4")
	s.Env = map[string]string{"ANTIGRAVITY_CONVERSATION_ID": agyConv}
	c := detectOne(t, d, s)
	if c.SessionID != agentexec.SessionID(agyConv) || !hasEvidence(c, agentexec.EvidenceEnv) {
		t.Errorf("env claim = %+v", c)
	}

	s = snap("a5")
	s.HostApp = "antigravity"
	c = detectOne(t, d, s)
	if !hasEvidence(c, agentexec.EvidenceHostStatus) {
		t.Errorf("host claim = %+v", c)
	}
}

// ---- Traex ----

func TestTraexDetectorResumeAndWriters(t *testing.T) {
	d := terminaldetectors.TraexTerminalDetector{}

	s := snap("t1")
	s.ForegroundArgv = []string{"traex", "resume", traexSession}
	c := detectOne(t, d, s)
	if c.Adapter.Family != agentexec.FamilyTraex {
		t.Fatalf("family = %q", c.Adapter.Family)
	}
	if c.SessionID != agentexec.SessionID(traexSession) || !hasEvidence(c, agentexec.EvidenceArgv) {
		t.Errorf("resume claim = %+v", c)
	}

	// Runner unwrap + resume flag.
	s.ForegroundArgv = []string{"node", "/usr/local/bin/traex.js", "--resume", traexSession}
	if c := detectOne(t, d, s); c.SessionID != agentexec.SessionID(traexSession) {
		t.Errorf("node unwrap resume = %q", c.SessionID)
	}

	// A dedicated per-pane writer lock binds the session and corroborates argv.
	s = snap("t2")
	s.ForegroundArgv = []string{"traex"}
	s.Writers = []agentexec.WriterBinding{{PID: 4242, SessionIDs: []agentexec.SessionID{agentexec.SessionID(traexSession)}}}
	c = detectOne(t, d, s)
	if c.SessionID != agentexec.SessionID(traexSession) || !hasEvidence(c, agentexec.EvidenceWriterLock) {
		t.Errorf("direct writer claim = %+v", c)
	}
	if !hasEvidence(c, agentexec.EvidenceArgv) {
		t.Errorf("argv should corroborate direct writer, evidence=%+v", c.Evidence)
	}
}

func TestTraexDetectorSharedWriterFailClosed(t *testing.T) {
	d := terminaldetectors.TraexTerminalDetector{}

	s := snap("t3")
	s.ForegroundArgv = []string{"traex", "app-server"}
	c := detectOne(t, d, s)
	if !c.SharedWriter || !hasEvidence(c, agentexec.EvidenceWriterLock) {
		t.Errorf("app-server claim = %+v, want shared writer", c)
	}

	s = snap("t4")
	s.Writers = []agentexec.WriterBinding{{
		PID: 7, Shared: true, SessionIDs: []agentexec.SessionID{agentexec.SessionID(traexSession)},
	}}
	c = detectOne(t, d, s)
	if !c.SharedWriter {
		t.Errorf("shared binding claim = %+v, want SharedWriter", c)
	}
}

func TestTraexDetectorHostFallback(t *testing.T) {
	d := terminaldetectors.TraexTerminalDetector{}
	s := snap("t5")
	s.HostApp = "trae-cli"
	c := detectOne(t, d, s)
	if !hasEvidence(c, agentexec.EvidenceHostStatus) || c.Confidence != agentexec.ConfidenceMedium {
		t.Errorf("host fallback = %+v", c)
	}
}

// ---- state classification ----

func TestClassifySnapshotState(t *testing.T) {
	cases := []struct {
		name string
		snap agentexec.TerminalSnapshot
		want agentexec.TerminalState
	}{
		{"empty unknown", agentexec.TerminalSnapshot{}, agentexec.TerminalStateUnknown},
		{"host working wins", agentexec.TerminalSnapshot{HostStatus: agentexec.TerminalStateWorking, ScreenHint: agentexec.ScreenHint{NumberedChoice: true}}, agentexec.TerminalStateWorking},
		{"numbered choice blocked", agentexec.TerminalSnapshot{ScreenHint: agentexec.ScreenHint{NumberedChoice: true}}, agentexec.TerminalStateBlocked},
		{"spinner working", agentexec.TerminalSnapshot{ScreenHint: agentexec.ScreenHint{Spinner: true}}, agentexec.TerminalStateWorking},
		{"interrupt hint working", agentexec.TerminalSnapshot{ScreenHint: agentexec.ScreenHint{InterruptHint: true}}, agentexec.TerminalStateWorking},
		{"action required blocked", agentexec.TerminalSnapshot{RawTitle: "Claude Code - Action Required"}, agentexec.TerminalStateBlocked},
		{"braille title spinner working", agentexec.TerminalSnapshot{RawTitle: "⠹ Claude Code"}, agentexec.TerminalStateWorking},
		{"quarter circle title spinner working", agentexec.TerminalSnapshot{RawTitle: "◐ Claude Code"}, agentexec.TerminalStateWorking},
		{"waiting star raw title blocked", agentexec.TerminalSnapshot{RawTitle: "✳ Claude Code"}, agentexec.TerminalStateBlocked},
		{"waiting star title blocked", agentexec.TerminalSnapshot{Title: "✳ Claude Code"}, agentexec.TerminalStateBlocked},
		{"waiting star with host status still host", agentexec.TerminalSnapshot{RawTitle: "✳ Claude Code", HostStatus: agentexec.TerminalStateWorking}, agentexec.TerminalStateWorking},
		{"plain title unknown", agentexec.TerminalSnapshot{Title: "Claude Code"}, agentexec.TerminalStateUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := terminaldetectors.ClassifySnapshotState(tc.snap); got != tc.want {
				t.Fatalf("ClassifySnapshotState = %q, want %q", got, tc.want)
			}
			if tc.want != agentexec.TerminalStateUnknown && tc.want.ProtoStatus() == "" {
				t.Fatal("ProtoStatus empty")
			}
		})
	}
}

// ---- end-to-end arbitration with the registered builtins ----

func TestBuiltinDetectorsThroughArbitrator(t *testing.T) {
	reg := &agentexec.Registry{}
	if err := terminaldetectors.RegisterBuiltinTerminalDetectors(reg); err != nil {
		t.Fatal(err)
	}
	arb := agentexec.NewArbitrator(reg)

	panes := []agentexec.TerminalSnapshot{
		{Ref: agentexec.PaneRef{ID: "claude-pane"}, ForegroundArgv: []string{"claude", "--resume", claudeSession}},
		{Ref: agentexec.PaneRef{ID: "codex-pane"}, ForegroundArgv: []string{"codex", "resume", agyConv}},
		{Ref: agentexec.PaneRef{ID: "agy-acp"}, ForegroundArgv: []string{"agy", "acp"}},
		{Ref: agentexec.PaneRef{ID: "traex-pane"}, ForegroundArgv: []string{"traex", "resume", traexSession}},
		{Ref: agentexec.PaneRef{ID: "shell-pane"}, ForegroundArgv: []string{"bash"}},
	}
	res := arb.Scan(context.Background(), panes)

	byPane := map[string]agentexec.PaneClaim{}
	for _, c := range res.Claims {
		byPane[c.Pane.ID] = c
	}
	if got := byPane["claude-pane"]; got.Adapter.Family != agentexec.FamilyClaude || got.SessionID != agentexec.SessionID(claudeSession) {
		t.Errorf("claude winner = %+v", got)
	}
	if got := byPane["codex-pane"]; got.Adapter.Family != agentexec.FamilyCodex {
		t.Errorf("codex winner = %+v", got)
	}
	if got := byPane["traex-pane"]; got.Adapter.Family != agentexec.FamilyTraex {
		t.Errorf("traex winner = %+v", got)
	}
	if _, ok := byPane["agy-acp"]; ok {
		t.Errorf("shared agy acp must not win a pane claim: %+v", byPane["agy-acp"])
	}
	if len(res.Rejections) != 1 || res.Rejections[0].Pane.ID != "agy-acp" {
		t.Errorf("rejections = %+v, want one agy-acp shared-writer rejection", res.Rejections)
	}
	if res.Rejections[0].Reason != agentexec.RejectSharedWriter {
		t.Errorf("rejection reason = %q", res.Rejections[0].Reason)
	}
	if len(res.Diagnostics) != 0 {
		t.Errorf("diagnostics = %+v, want none", res.Diagnostics)
	}
	if _, ok := byPane["shell-pane"]; ok {
		t.Error("shell pane must not be claimed")
	}
}

// TestBuiltinArbitratorDoesNotMisreadArgumentsAsClaude exercises the P1/P2
// false-positive shapes through every registered built-in detector at once.
func TestBuiltinArbitratorDoesNotMisreadArgumentsAsClaude(t *testing.T) {
	reg := &agentexec.Registry{}
	if err := terminaldetectors.RegisterBuiltinTerminalDetectors(reg); err != nil {
		t.Fatal(err)
	}
	arb := agentexec.NewArbitrator(reg)

	// `codex exec claude` is a Codex invocation whose prompt names claude; the
	// Codex argv rule must own the pane and the Claude detector must stay silent.
	codexPane := agentexec.PaneRef{Kind: "herdr", ID: "codex-exec-claude"}
	res := arb.Scan(context.Background(), []agentexec.TerminalSnapshot{{
		Ref: codexPane, ForegroundArgv: []string{"codex", "exec", "claude"},
	}})
	if len(res.Claims) != 1 {
		t.Fatalf("want one winner for codex exec claude, got %+v rejections=%+v", res.Claims, res.Rejections)
	}
	if res.Claims[0].Adapter.Family != agentexec.FamilyCodex {
		t.Fatalf("winner = %s, want codex (argument 'claude' must not flip the family)", res.Claims[0].Adapter.Family)
	}

	// `vim claude` with no branded title is not claimed at all.
	vimPane := agentexec.PaneRef{Kind: "herdr", ID: "vim-claude"}
	res = arb.Scan(context.Background(), []agentexec.TerminalSnapshot{{
		Ref: vimPane, ForegroundArgv: []string{"vim", "claude"},
	}})
	if len(res.Claims) != 0 {
		t.Fatalf("vim claude must not be claimed, got %+v", res.Claims)
	}
}

func TestSnapshotCloneIsDeep(t *testing.T) {
	s := snap("clone")
	s.ForegroundArgv = []string{"claude", "--resume", claudeSession}
	s.Env = map[string]string{"K": "V"}
	s.Writers = []agentexec.WriterBinding{{SessionIDs: []agentexec.SessionID{"s1"}}}
	cp := s.Clone()

	cp.ForegroundArgv[0] = "mutated"
	cp.Env["K"] = "changed"
	cp.Writers[0].SessionIDs[0] = "s2"
	if s.ForegroundArgv[0] != "claude" || s.Env["K"] != "V" || s.Writers[0].SessionIDs[0] != "s1" {
		t.Fatalf("Clone aliases backing data: %+v", s)
	}
}
