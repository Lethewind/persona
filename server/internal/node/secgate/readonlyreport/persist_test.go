package readonlyreport

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestOpenSharedHotRestartAndUpgrade(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "run", "readonly-report-grants.json")
	v1Bin := filepath.Join(dir, "v1", "personad")
	v2Bin := filepath.Join(dir, "v2", "personad")
	for _, p := range []string{v1Bin, v2Bin} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("binary:"+p), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	presence := readyPresence(map[string]string{testPane: testSess1}, map[string]host.Agent{testSess1: codexAgent(testPane, testSess1)})

	// Process 1 issues, verifies, and binds a grant, then exits (RevokeAll).
	reg1 := openSharedWithClock(storePath, nil, clock, defaultGrantTTL)
	tok, err := reg1.Issue(v1Bin)
	if err != nil {
		t.Fatal(err)
	}
	if !reg1.bind(tok, testPane, testSess1, false, 0) {
		t.Fatal("bind failed")
	}
	reg1.Save()
	reg1.MarkVerified(tok)
	// Unbound grant must never be persisted across restarts.
	unbound, err := reg1.Issue(v1Bin)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(storePath); err != nil {
		t.Fatalf("persisted grant store missing: %v", err)
	} else if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("store mode = %#o, want 0600", fi.Mode().Perm())
	}
	reg1.RevokeAll()

	// Process 2 starts on v2 after an in-place upgrade where v1 moved to v1.prev.
	if err := os.Rename(v1Bin, v1Bin+".prev"); err != nil {
		t.Fatal(err)
	}
	reg2 := openSharedWithClock(storePath, nil, clock, defaultGrantTTL)
	if !reg2.Has(tok) || reg2.Has(unbound) {
		t.Fatalf("reloaded grants: hasBound=%v hasUnbound=%v", reg2.Has(tok), reg2.Has(unbound))
	}
	if !reg2.Verified(tok) {
		t.Fatal("reloaded grant lost verified status")
	}
	// Pending host snapshot keeps grant alive without revoking.
	pending := BuildPresence(map[string]string{testPane: testSess1}, nil, nil, nil, false)
	if _, status := reg2.Check(tok, pending); status != StatusPending || !reg2.Has(tok) {
		t.Fatalf("pending check = %s has=%v", status, reg2.Has(tok))
	}
	// Live host snapshot validates the grant.
	if view, status := reg2.Check(tok, presence); status != StatusLive || view.Session() != testSess1 || view.Pane() != testPane {
		t.Fatalf("live check = %+v status=%s", view, status)
	}
	// PeerTrusted trusts v1.prev (matched by SHA-256) and current v2, and rejects spoofed binaries.
	checkPathPeer := func(execPath string, argv []string) bool {
		return reg2.PeerTrusted(tok, 4242, v2Bin, Peer{
			execPath: func(int) (string, error) { return execPath, nil },
			argv:     func(int) ([]string, error) { return argv, nil },
		})
	}
	if !checkPathPeer(v1Bin+".prev", []string{v1Bin + ".prev", "mcp"}) {
		t.Fatal("v1.prev helper refused after upgrade restart")
	}
	if !checkPathPeer(v2Bin, []string{v2Bin, "mcp"}) {
		t.Fatal("v2 current helper refused after upgrade restart")
	}
	if checkPathPeer("/bin/sh", []string{"/bin/sh", "mcp"}) {
		t.Fatal("unrelated binary trusted after restart")
	}
	// Placing a different file at the old v1 path must be rejected fail-closed.
	if err := os.WriteFile(v1Bin, []byte("spoofed binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if checkPathPeer(v1Bin, []string{v1Bin, "mcp"}) {
		t.Fatal("spoofed file at old v1 path trusted after restart")
	}

	// Simulated Linux unlinked-image check after restart: requires BOTH (dev, ino) AND SHA-256.
	if err := os.Remove(v1Bin); err != nil {
		t.Fatal(err)
	}
	v1PrevInfo, err := os.Stat(v1Bin + ".prev")
	if err != nil {
		t.Fatal(err)
	}
	v1Digest, err := hashFileSHA256(v1Bin + ".prev")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(v1Bin + ".prev"); err != nil {
		t.Fatal(err)
	}
	reg3 := openSharedWithClock(storePath, nil, clock, defaultGrantTTL)
	linuxPeer := func(img os.FileInfo, digest string) bool {
		return reg3.PeerTrusted(tok, 4242, v2Bin, Peer{
			image:       func(int) (os.FileInfo, error) { return img, nil },
			imageDigest: func(int) (string, error) { return digest, nil },
			argv:        func(int) ([]string, error) { return []string{v1Bin, "mcp"}, nil },
		})
	}
	if linuxPeer(v1PrevInfo, strings.Repeat("0", 64)) {
		t.Fatal("wrong SHA-256 on recycled inode trusted")
	}
	v2Info, err := os.Stat(v2Bin)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && !linuxPeer(v1PrevInfo, v1Digest) {
		t.Fatal("verified unlinked v1 image (matching dev/ino and SHA-256) refused")
	}
	if !linuxPeer(v2Info, "") {
		t.Fatal("current v2 image refused")
	}

	// Once the session exits, Prune revokes and removes it from the persisted store.
	dead := readyPresence(map[string]string{}, map[string]host.Agent{})
	reg3.Prune(dead, nil)
	reg3.Save()
	if reg3.Has(tok) {
		t.Fatal("dead grant survived Prune")
	}
	reg4 := openSharedWithClock(storePath, nil, clock, defaultGrantTTL)
	if reg4.Has(tok) {
		t.Fatal("pruned grant resurrected after restart")
	}
}

func TestOpenSharedRejectsUnsafeFilesAndExpiredGrants(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	presence := readyPresence(map[string]string{testPane: testSess1}, map[string]host.Agent{testSess1: codexAgent(testPane, testSess1)})

	writeValidStore := func(t *testing.T, dir string) (string, string) {
		t.Helper()
		bin := filepath.Join(dir, "personad")
		if err := os.WriteFile(bin, []byte("bin-content"), 0o755); err != nil {
			t.Fatal(err)
		}
		storePath := filepath.Join(dir, "run", "readonly-report-grants.json")
		reg := openSharedWithClock(storePath, nil, clock, time.Hour)
		tok, err := reg.Issue(bin)
		if err != nil {
			t.Fatal(err)
		}
		if !reg.bind(tok, testPane, testSess1, false, 0) {
			t.Fatal("bind failed")
		}
		reg.Save()
		return storePath, tok
	}

	t.Run("expired grant rejected on load and on check", func(t *testing.T) {
		dir := t.TempDir()
		storePath, tok := writeValidStore(t, dir)
		later := func() time.Time { return now.Add(2 * time.Hour) }
		reloaded := openSharedWithClock(storePath, nil, later, time.Hour)
		if reloaded.Has(tok) {
			t.Fatal("expired persisted grant loaded")
		}
		// Active grant expires in memory on Check.
		reg := openSharedWithClock(storePath, nil, clock, time.Hour)
		if !reg.Has(tok) {
			t.Fatal("valid grant not loaded")
		}
		reg.now = later
		if _, status := reg.Check(tok, presence); status != StatusDead || reg.Has(tok) {
			t.Fatalf("expired grant check = %s has=%v", status, reg.Has(tok))
		}
	})

	if runtime.GOOS != "windows" {
		t.Run("world or group readable grant file rejected", func(t *testing.T) {
			for _, mode := range []os.FileMode{0o644, 0o640, 0o620, 0o604, 0o666} {
				dir := t.TempDir()
				storePath, tok := writeValidStore(t, dir)
				if err := os.Chmod(storePath, mode); err != nil {
					t.Fatal(err)
				}
				reloaded := openSharedWithClock(storePath, nil, clock, time.Hour)
				if reloaded.Has(tok) {
					t.Fatalf("unsafe file mode %#o accepted", mode)
				}
			}
		})

		t.Run("group or world writable parent directory rejected", func(t *testing.T) {
			dir := t.TempDir()
			storePath, tok := writeValidStore(t, dir)
			if err := os.Chmod(filepath.Dir(storePath), 0o775); err != nil {
				t.Fatal(err)
			}
			reloaded := openSharedWithClock(storePath, nil, clock, time.Hour)
			if reloaded.Has(tok) {
				t.Fatal("group-writable grant directory accepted")
			}
		})

		t.Run("symlink grant file rejected", func(t *testing.T) {
			dir := t.TempDir()
			storePath, tok := writeValidStore(t, dir)
			realPath := storePath + ".real"
			if err := os.Rename(storePath, realPath); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(realPath, storePath); err != nil {
				t.Fatal(err)
			}
			reloaded := openSharedWithClock(storePath, nil, clock, time.Hour)
			if reloaded.Has(tok) {
				t.Fatal("symlink grant file accepted")
			}
		})

		t.Run("symlink parent directory rejected", func(t *testing.T) {
			dir := t.TempDir()
			storePath, tok := writeValidStore(t, dir)
			realDir := filepath.Join(dir, "real-run")
			if err := os.Rename(filepath.Dir(storePath), realDir); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(realDir, filepath.Dir(storePath)); err != nil {
				t.Fatal(err)
			}
			reloaded := openSharedWithClock(storePath, nil, clock, time.Hour)
			if reloaded.Has(tok) {
				t.Fatal("symlink grant directory accepted")
			}
		})
	}

	t.Run("corrupt JSON, wrong version, oversized, wait placeholder and future skew rejected", func(t *testing.T) {
		dir := t.TempDir()
		runDir := filepath.Join(dir, "run")
		if err := os.MkdirAll(runDir, 0o700); err != nil {
			t.Fatal(err)
		}
		storePath := filepath.Join(runDir, "readonly-report-grants.json")
		tok := strings.Repeat("a", 64)
		for _, tc := range []struct {
			name string
			body []byte
		}{
			{"corrupt json", []byte("{broken")},
			{"wrong version", []byte(`{"version":99,"grants":[]}`)},
			{"oversized", []byte(strings.Repeat(" ", maxPersistBytes+16))},
			{"wait placeholder session", mustMarshal(t, persistedState{Version: persistVersion, Grants: []persistedGrant{{
				Token: tok, Pane: testPane, Session: waitIDVal, BinaryPaths: []string{"/bin/p"},
				IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Hour).Unix(),
			}}})},
			{"future skewed issued_at", mustMarshal(t, persistedState{Version: persistVersion, Grants: []persistedGrant{{
				Token: tok, Pane: testPane, Session: testSess1, BinaryPaths: []string{"/bin/p"},
				IssuedAt: now.Add(time.Hour).Unix(), ExpiresAt: now.Add(2 * time.Hour).Unix(),
			}}})},
			{"excessive ttl", mustMarshal(t, persistedState{Version: persistVersion, Grants: []persistedGrant{{
				Token: tok, Pane: testPane, Session: testSess1, BinaryPaths: []string{"/bin/p"},
				IssuedAt: now.Unix(), ExpiresAt: now.Add(maxGrantTTL + time.Hour).Unix(),
			}}})},
			{"missing binary identity", mustMarshal(t, persistedState{Version: persistVersion, Grants: []persistedGrant{{
				Token: tok, Pane: testPane, Session: testSess1,
				IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Hour).Unix(),
			}}})},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if err := os.WriteFile(storePath, tc.body, 0o600); err != nil {
					t.Fatal(err)
				}
				reloaded := openSharedWithClock(storePath, nil, clock, time.Hour)
				if reloaded.Len() != 0 {
					t.Fatalf("%s: loaded %d grants, want 0", tc.name, reloaded.Len())
				}
			})
		}
	})
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type verifyingReportHost struct {
	*reportHost
	discoverErr error
}

func (h *verifyingReportHost) MarkVerified(token string) {
	h.reg.MarkVerified(token)
}

func (h *verifyingReportHost) Discover(ctx context.Context, input json.RawMessage, session string, guest bool) (assistantwire.MCPToolsReply, error) {
	if h.discoverErr != nil {
		return assistantwire.MCPToolsReply{}, h.discoverErr
	}
	return h.reportHost.Discover(ctx, input, session, guest)
}

func TestHandleRPCVerificationAndStartReceipt(t *testing.T) {
	reg := New()
	presence := readyPresence(map[string]string{testPane: testSess1}, map[string]host.Agent{testSess1: codexAgent(testPane, testSess1)})
	tok, err := reg.Issue(peerBinary)
	if err != nil {
		t.Fatal(err)
	}
	reg.bind(tok, testPane, testSess1, false, 0)
	reg.Save()
	if reg.Verified(tok) {
		t.Fatal("fresh grant marked verified before discovery")
	}

	h := &verifyingReportHost{reportHost: &reportHost{
		reg: reg, presence: presence,
		tools: []proto.Tool{{Name: "report_to_supervisor"}, {Name: "todo_decisions"}}, // missing todo_repositories_get
	}}
	_ = HandleRPC(t.Context(), NewRPCRequest("mcp.tools", "", tok, nil, nil, false, ""), h)
	if reg.Verified(tok) {
		t.Fatal("incomplete tool catalog marked verified")
	}

	h.discoverErr = errors.New("hub unavailable")
	h.tools = []proto.Tool{{Name: "report_to_supervisor"}, {Name: "todo_decisions"}, {Name: "todo_repositories_get"}}
	_ = HandleRPC(t.Context(), NewRPCRequest("mcp.tools", "", tok, nil, nil, false, ""), h)
	if reg.Verified(tok) {
		t.Fatal("failed discovery marked verified")
	}

	h.discoverErr = nil
	_ = HandleRPC(t.Context(), NewRPCRequest("mcp.tools", "", tok, nil, nil, false, ""), h)
	if !reg.Verified(tok) {
		t.Fatal("clean discovery with all required tools did not mark verified")
	}

	ctx, receipt := WithStartReceipt(t.Context())
	if v, ok := receipt.Result(); v || ok {
		t.Fatalf("empty receipt = (%v, %v), want (false, false)", v, ok)
	}
	RecordStartChannel(ctx, false)
	if v, ok := receipt.Result(); v || !ok {
		t.Fatalf("unverified receipt = (%v, %v), want (false, true)", v, ok)
	}
	RecordStartChannel(ctx, true)
	if v, ok := receipt.Result(); !v || !ok {
		t.Fatalf("verified receipt = (%v, %v), want (true, true)", v, ok)
	}
}

func TestHerdrRestoreHelpersAndGrace(t *testing.T) {
	ro, rest := ParseHerdrRestoreFlags([]string{HerdrRestoreFlag, "--launcher", "cx", "resume", testSess1})
	if !ro || !slices.Equal(rest, []string{"--launcher", "cx", "resume", testSess1}) {
		t.Fatalf("ParseHerdrRestoreFlags = (%v, %q)", ro, rest)
	}
	ro, rest = ParseHerdrRestoreFlags([]string{"codex", "resume", testSess1})
	if ro || !slices.Equal(rest, []string{"codex", "resume", testSess1}) {
		t.Fatalf("ParseHerdrRestoreFlags without flag = (%v, %q)", ro, rest)
	}

	if got := HerdrRestoreResumeSession([]string{"codex", "-c", "a=1", "resume", testSess1}); got != testSess1 {
		t.Fatalf("HerdrRestoreResumeSession = %q, want %q", got, testSess1)
	}
	if got := HerdrRestoreResumeSession([]string{"codex", "--", "resume", testSess1}); got != "" {
		t.Fatalf("session after -- = %q, want empty", got)
	}

	tok := strings.Repeat("b", 64)
	base := []string{"codex", "-c", "developer_instructions=\"hi\"", "resume", testSess1}
	gotArgv, gotTok := ApplyHerdrRestore(base, true, NewRestorePorts(
		"darwin", false, func([]string) bool { return false }, testPane,
		func(session, pane string) (string, string, error) {
			if session != testSess1 || pane != testPane {
				t.Fatalf("reissue got (%q, %q)", session, pane)
			}
			return tok, peerBinary, nil
		}, nil, nil,
	))
	if gotTok != tok {
		t.Fatalf("token = %q, want %q", gotTok, tok)
	}
	resumeIdx := slices.Index(gotArgv, "resume")
	if resumeIdx < 0 || !strings.Contains(strings.Join(gotArgv[:resumeIdx], " "), "mcp_servers.persona_reports.command=") {
		t.Fatalf("readonlyreport.Args not injected before resume: %q", gotArgv)
	}

	// Fail closed when disabled, Windows, hook active, remote, or reissue error.
	for _, tc := range []struct {
		name            string
		readonlyReports bool
		goos            string
		hookActive      bool
		remote          bool
		reissueErr      error
	}{
		{"not readonly", false, "darwin", false, false, nil},
		{"windows", true, "windows", false, false, nil},
		{"launch hook active", true, "linux", true, false, nil},
		{"remote launcher", true, "darwin", false, true, nil},
		{"reissue refused", true, "darwin", false, false, errors.New("refused")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			argv, token := ApplyHerdrRestore(base, tc.readonlyReports, NewRestorePorts(
				tc.goos, tc.hookActive, func([]string) bool { return tc.remote }, testPane,
				func(string, string) (string, string, error) {
					if tc.reissueErr != nil {
						return "", "", tc.reissueErr
					}
					return tok, peerBinary, nil
				}, nil, nil,
			))
			if token != "" || !slices.Equal(argv, base) {
				t.Fatalf("%s: got argv=%q tok=%q", tc.name, argv, token)
			}
		})
	}

	// HandleHerdrReissue validates session, visitor, reason, and pane.
	var boundPane, boundSess string
	reply := HandleHerdrReissue(testSess1, "", true, NewReissueTarget(testPane, false, "", peerBinary),
		func() (string, error) { return tok, nil },
		func(token, pane, session string, grace time.Duration) bool {
			boundPane, boundSess = pane, session
			if grace != ReissueGrace {
				t.Fatalf("grace = %v, want %v", grace, ReissueGrace)
			}
			return true
		},
		func(token string) { t.Fatalf("successful reissue revoked token %q", token) })
	if reply["token"] != tok || reply["bin"] != peerBinary || boundPane != testPane || boundSess != testSess1 {
		t.Fatalf("HandleHerdrReissue = %v (%q, %q)", reply, boundPane, boundSess)
	}
	if bad := HandleHerdrReissue(testSess1, testPane, true, NewReissueTarget(testPane, true, "", peerBinary), nil, nil, nil); bad["error"] == nil {
		t.Fatal("visitor session allowed reissue")
	}
	if bad := HandleHerdrReissue(testSess1, testPane, true, NewReissueTarget(testPane, false, "not_read_only", peerBinary), nil, nil, nil); bad["error"] == nil {
		t.Fatal("non-readonly session allowed reissue")
	}

	// BindWithGrace keeps a freshly restored pane alive during startup grace,
	// still revokes immediately if a DIFFERENT session owns the pane, and expires after grace.
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	reg := openSharedWithClock("", nil, func() time.Time { return now }, time.Hour)
	gTok, err := reg.Issue(peerBinary)
	if err != nil {
		t.Fatal(err)
	}
	reg.bind(gTok, testPane, testSess1, false, 30*time.Second)
	boundOnly := BuildPresence(map[string]string{testPane: testSess1}, nil, map[string]host.Agent{}, nil, true)
	if _, st := reg.Check(gTok, boundOnly); st != StatusLive {
		t.Fatalf("within grace status = %s, want live", st)
	}
	// A different identified session in the same pane still revokes immediately during grace.
	hijacked := BuildPresence(map[string]string{testPane: testSess1}, nil, map[string]host.Agent{testSess2: codexAgent(testPane, testSess2)}, nil, true)
	if _, st := reg.Check(gTok, hijacked); st != StatusDead {
		t.Fatalf("hijacked pane during grace status = %s, want dead", st)
	}
	gTok2, _ := reg.Issue(peerBinary)
	reg.bind(gTok2, testPane, testSess1, false, 30*time.Second)
	now = now.Add(31 * time.Second)
	if _, st := reg.Check(gTok2, boundOnly); st != StatusDead {
		t.Fatalf("after grace status = %s, want dead", st)
	}
}

// When the pane book refuses the bind (another session owns the pane), the handler must not hand the
// fresh unbound token to the Herdr restore: it revokes it and answers with an error and no token.
func TestHandleHerdrReissueRejectedBindRevokesToken(t *testing.T) {
	const issued = "issued-token"
	var boundToken, revokedToken string
	reply := HandleHerdrReissue(testSess1, testPane, true, NewReissueTarget(testPane, false, "", peerBinary),
		func() (string, error) { return issued, nil },
		func(token, _, _ string, _ time.Duration) bool {
			boundToken = token
			return false
		},
		func(token string) { revokedToken = token })
	if reply["error"] == "" {
		t.Fatalf("rejected bind returned success: %v", reply)
	}
	if _, hasToken := reply["token"]; hasToken {
		t.Fatalf("error response leaked the unbound token: %v", reply)
	}
	if boundToken != issued || revokedToken != issued {
		t.Fatalf("bind=%q revoke=%q, want both %q", boundToken, revokedToken, issued)
	}
}

func TestRapidPersistedGrantLifecycle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		bin := filepath.Join(dir, "personad")
		if err := os.WriteFile(bin, []byte("rapid-bin"), 0o755); err != nil {
			rt.Fatal(err)
		}
		storePath := filepath.Join(dir, "run", "readonly-report-grants.json")
		now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
		clock := func() time.Time { return now }
		reg := openSharedWithClock(storePath, nil, clock, time.Hour)

		panes := []string{"w1:p1", "w1:p2", "w1:p3"}
		sessions := []string{
			"50000000-0000-4000-8000-000000000001",
			"50000000-0000-4000-8000-000000000002",
			"50000000-0000-4000-8000-000000000003",
		}
		type modelGrant struct {
			pane, session string
			verified      bool
			expiresAt     time.Time
		}
		model := map[string]modelGrant{}

		modelPresence := func() Presence {
			pMap := map[string]string{}
			aMap := map[string]host.Agent{}
			for _, mg := range model {
				pMap[mg.pane] = mg.session
				aMap[mg.session] = codexAgent(mg.pane, mg.session)
			}
			return readyPresence(pMap, aMap)
		}

		steps := rapid.IntRange(5, 25).Draw(rt, "steps")
		for range steps {
			op := rapid.IntRange(0, 6).Draw(rt, "op")
			switch op {
			case 0: // issue + bind
				p := panes[rapid.IntRange(0, len(panes)-1).Draw(rt, "pane")]
				s := sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "sess")]
				tok, err := reg.Issue(bin)
				if err != nil {
					rt.Fatal(err)
				}
				if !reg.bind(tok, p, s, false, 0) {
					rt.Fatal("bind failed")
				}
				reg.Save()
				for k, v := range model {
					if !now.Before(v.expiresAt) || v.pane == p || v.session == s {
						delete(model, k)
					}
				}
				model[tok] = modelGrant{pane: p, session: s, expiresAt: now.Add(time.Hour)}
			case 1: // mark verified
				for tok, mg := range model {
					if !now.Before(mg.expiresAt) {
						continue
					}
					reg.MarkVerified(tok)
					mg.verified = true
					model[tok] = mg
					break
				}
			case 2: // revoke pane
				p := panes[rapid.IntRange(0, len(panes)-1).Draw(rt, "revPane")]
				reg.RevokePane(p, nil)
				reg.Save()
				for k, v := range model {
					if v.pane == p {
						delete(model, k)
					}
				}
			case 3: // advance clock
				mins := rapid.IntRange(5, 45).Draw(rt, "mins")
				now = now.Add(time.Duration(mins) * time.Minute)
			case 4: // hot restart
				reg.RevokeAll()
				reg = openSharedWithClock(storePath, nil, clock, time.Hour)
				for k, v := range model {
					if !now.Before(v.expiresAt) {
						delete(model, k)
					}
				}
			case 5: // verify persisted mode
				if runtime.GOOS != "windows" {
					if fi, err := os.Stat(storePath); err == nil && fi.Mode().Perm() != 0o600 {
						rt.Fatalf("persisted file mode = %#o, want 0600", fi.Mode().Perm())
					}
				}
			case 6: // prune dead pane
				deadPane := panes[rapid.IntRange(0, len(panes)-1).Draw(rt, "deadPane")]
				for k, v := range model {
					if v.pane == deadPane || !now.Before(v.expiresAt) {
						delete(model, k)
					}
				}
				reg.Prune(modelPresence(), nil)
				reg.Save()
			}
		}

		// Final restart check: model and reloaded registry must agree exactly on live non-expired grants.
		reg.RevokeAll()
		reloaded := openSharedWithClock(storePath, nil, clock, time.Hour)
		for k, v := range model {
			if !now.Before(v.expiresAt) {
				delete(model, k)
			}
		}
		if reloaded.Len() != len(model) {
			rt.Fatalf("reloaded len = %d, want %d", reloaded.Len(), len(model))
		}
		for tok, mg := range model {
			view, ok := reloaded.Grant(tok)
			if !ok || view.Pane() != mg.pane || view.Session() != mg.session || view.Verified() != mg.verified {
				rt.Fatalf("reloaded grant %q = (%+v, %v), want %+v", tok, view, ok, mg)
			}
		}
	})
}
