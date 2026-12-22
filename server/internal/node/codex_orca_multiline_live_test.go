//go:build orcacodexlive && (!node_shard || node_codex)

package node

// A live check of #19710 against the user's running Orca and a real Codex CLI. The issue was seen on Windows; this
// runs wherever Orca does. It opens one terminal the way a node's start does (CreateSpace, then Run's one line in its
// shell), starts Codex in a scratch directory, waits for its input box, then sends a message of several lines through
// the node's own session.send, the request the hub makes for agent_send. It logs what session.send returned, what the
// pane showed, and whether Codex took the message (its rollout holds it as the user's message, so a turn began). The
// terminal is closed at the end; nothing else in Orca is touched.
//
//	ORCA_LIVE_META       the running Orca's orca-runtime.json (default: the desktop app's on this system)
//	PERSONA_CODEX_BIN    the codex under test
//	PERSONA_CODEX_ARGS   extra arguments, space-separated
//	PERSONA_CODEX_HOME   the CODEX_HOME the Codex runs with (default: the terminal's), e.g. a scratch one whose model
//	                     provider is a local stand-in, which leaves the user's own Codex home alone
//	PERSONA_CODEX_WORK   a scratch directory: the Codex runs there
//	PERSONA_LIVE_LINES   how many lines the message has (default 4)
//	PERSONA_LIVE_SHORT_LINES  "1": its lines after the first are short ("line 7"), so many lines stay under the size
//	                     Codex folds into a [Pasted Content N chars] chip
//	PERSONA_LIVE_MODE    "send" (default): session.send; "steps": the Orca host's paste and enter written one at a
//	                     time, the screen logged after each (what Codex makes of each write)
//	PERSONA_LIVE_WANT    "taken": fail unless Codex took the message; "uncertain": fail unless session.send reported
//	                     it as not confirmed; empty: only report
//	PERSONA_LIVE_TIMED_ENTER  "1": send as before #19710 (the host's paste and timed Enter) instead of this system's
//	                     way (codexWaitsForPaste), to see the difference on one machine
//	PERSONA_LIVE_SHOW_WAIT  a duration: how long the box may take to show the paste before the send gives up without
//	                     pressing Enter (codexPasteShowWait), to see that outcome on a real terminal
//
// go test -tags orcacodexlive -run TestOrcaCodexLiveMultilineSend ./internal/node/ -v -timeout 10m
//
// Answering Codex's folder trust dialog for the scratch directory adds it to the config.toml of the Codex home it
// runs with: give it a scratch one (PERSONA_CODEX_HOME), or back the user's up first and put it back after.

import (
	"bufio"
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func orcaLiveMeta() string {
	if m := os.Getenv("ORCA_LIVE_META"); m != "" {
		return m
	}
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		return filepath.Join(os.Getenv("APPDATA"), "orca", "orca-runtime.json")
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "orca", "orca-runtime.json")
	}
	return filepath.Join(home, ".config", "orca", "orca-runtime.json")
}

func TestOrcaCodexLiveMultilineSend(t *testing.T) {
	bin, work := os.Getenv("PERSONA_CODEX_BIN"), os.Getenv("PERSONA_CODEX_WORK")
	if bin == "" || work == "" {
		t.Skip("PERSONA_CODEX_BIN / PERSONA_CODEX_WORK not set")
	}
	meta := orcaLiveMeta()
	if _, err := os.Stat(meta); err != nil {
		t.Skipf("Orca not running: %v", err)
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	lines, _ := strconv.Atoi(os.Getenv("PERSONA_LIVE_LINES"))
	if lines < 1 {
		lines = 4
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	old := codexWaitsForPaste
	codexWaitsForPaste = keysPaste // TestMain turns it off for the fakes; this is the real terminal
	t.Cleanup(func() { codexWaitsForPaste = old })
	if os.Getenv("PERSONA_LIVE_TIMED_ENTER") == "1" {
		codexWaitsForPaste = func() bool { return false } // the hosts' paste and timed Enter, as before #19710
	}
	if d, err := time.ParseDuration(os.Getenv("PERSONA_LIVE_SHOW_WAIT")); err == nil {
		oldBase, oldPer := codexPasteShowBase, codexPastePerRune
		codexPasteShowBase, codexPastePerRune = d, 0 // a box that shows the paste later than this gets no Enter
		t.Cleanup(func() { codexPasteShowBase, codexPastePerRune = oldBase, oldPer })
	}
	n, _, _ := herdrNode(t)
	oc := &orcart.Client{MetaPath: meta}
	st, err := oc.Probe(ctx)
	if err != nil {
		t.Fatalf("status.get: %v", err)
	}
	h := newOrcaHost(oc)
	n.hosts = host.NewRegistry(h)
	n.eng.name = proto.EngineOrca
	t.Logf("Orca %s (%s), codex %s", st.AppVersion, runtime.GOOS, filepath.Base(filepath.Dir(bin)))

	created, err := h.CreateSpace(ctx, work, "persona-19710-live")
	if err != nil {
		t.Fatalf("opening a terminal: %v", err)
	}
	pane := created.Pane.String()
	term, err := h.Terminal(ctx, created.Pane.ID, true)
	if err != nil {
		t.Fatalf("the new terminal: %v", err)
	}
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer ccancel()
		if err := oc.CloseVerified(cctx, term.Target()); err != nil {
			t.Errorf("closing the test terminal %s: %v", pane, err)
			return
		}
		t.Logf("closed the test terminal %s", pane)
	})
	t.Logf("terminal %s (shell %q)", pane, created.Shell)
	n.shellSettled = false // a real shell: wait for it as a start does (shellsettle.go)
	if err := n.settleShell(ctx, pane); err != nil {
		t.Fatalf("the shell did not come to rest: %v", err)
	}
	cmd := shellQuote(filepath.ToSlash(bin))
	if home := os.Getenv("PERSONA_CODEX_HOME"); home != "" {
		if err := os.MkdirAll(home, 0o700); err != nil {
			t.Fatal(err)
		}
		cmd = "CODEX_HOME=" + shellQuote(home) + " " + cmd
	}
	for _, a := range strings.Fields(os.Getenv("PERSONA_CODEX_ARGS")) {
		cmd += " " + shellQuote(a)
	}
	if err := h.Run(ctx, created.Pane, cmd); err != nil {
		t.Fatalf("starting codex: %v", err)
	}
	if err := liveCodexComposer(ctx, t, n, pane); err != nil {
		t.Logf("screen:\n%s", liveScreen(ctx, n, pane))
		t.Fatal(err)
	}
	t.Logf("Codex's box is up and empty")

	marker := "persona-19710-" + newUUID()[:8]
	msg := liveMessage(marker, lines)
	began := time.Now()
	var sendErr error
	switch os.Getenv("PERSONA_LIVE_MODE") {
	case "steps":
		sendErr = liveSteps(ctx, t, n, h, created.Pane, msg)
	default:
		id := newUUID()
		n.mu.Lock()
		n.agents[id] = host.Agent{Agent: "codex", PaneID: pane, AgentStatus: proto.StatusIdle, Cwd: work}
		n.mu.Unlock()
		_, sendErr = requestCtx(t, ctx, n, "session.send", map[string]any{
			"session_id": id, "text": msg, "client_msg_id": marker,
		})
		t.Logf("session.send returned after %s: err=%v (delivered unknown: %v)", time.Since(began).Round(time.Millisecond),
			sendErr, maybeDelivered(sendErr))
	}

	taken := false
	_ = waitLive(ctx, 60*time.Second, func() bool {
		taken = liveRolloutHas(marker, began)
		return taken
	})
	s, _ := n.codexScreen(ctx, pane)
	t.Logf("after: Codex took the message (its rollout has it): %v; screen view %q, draft %q", taken, s.View, s.Draft)
	t.Logf("screen:\n%s", liveScreen(ctx, n, pane))
	switch os.Getenv("PERSONA_LIVE_WANT") {
	case "taken":
		if !taken {
			t.Errorf("Codex did not take the %d-line message", lines)
		}
		if sendErr != nil {
			t.Errorf("session.send failed although the message went in: %v", sendErr)
		}
	case "uncertain":
		if !maybeDelivered(sendErr) {
			t.Errorf("session.send = %v, want a delivered-unknown error", sendErr)
		}
	}
	if !taken && sendErr == nil && os.Getenv("PERSONA_LIVE_MODE") != "steps" {
		t.Logf("SILENT SUCCESS: session.send reported success but Codex did not take the message")
	}
}

// liveMessage is a harmless message of lines lines; the first carries marker, which finds it in the rollout.
func liveMessage(marker string, lines int) string {
	all := []string{"Delivery check " + marker + ": reply with the single word OK."}
	for i := 2; i <= lines; i++ {
		if os.Getenv("PERSONA_LIVE_SHORT_LINES") == "1" { // many lines, few characters: Codex shows them all, no chip
			all = append(all, fmt.Sprintf("line %d", i))
			continue
		}
		all = append(all, fmt.Sprintf("Line %d of %d: do not run commands or change files.", i, lines))
	}
	return strings.Join(all, "\n")
}

// liveSteps writes what orcaHost.Prompt writes (the bracketed paste, then after orcaPasteGap a carriage return), one
// at a time, and logs the screen after each.
func liveSteps(ctx context.Context, t *testing.T, n *Node, h *orcaHost, pane host.PaneRef, msg string) error {
	term, err := h.Terminal(ctx, pane.ID, true)
	if err != nil {
		return err
	}
	paste := pasteStart + strings.ReplaceAll(msg, "\x1b", inertEscape) + pasteEnd
	if err := h.c.Send(ctx, term.Target(), paste); err != nil {
		return err
	}
	sleepCtx(ctx, orcaPasteGap(msg)) // as orcaHost.Prompt waits before its enter
	s, _ := n.codexScreen(ctx, pane.String())
	t.Logf("after the paste and %s: view %q, draft %q\n%s", orcaPasteGap(msg), s.View, s.Draft, liveScreen(ctx, n, pane.String()))
	if err := h.c.Send(ctx, term.Target(), "\r"); err != nil {
		return err
	}
	for _, d := range []time.Duration{codexStep, time.Second, 3 * time.Second} {
		sleepCtx(ctx, d)
		s, _ = n.codexScreen(ctx, pane.String())
		t.Logf("%s after the enter: view %q, draft %q\n%s", d, s.View, s.Draft, liveScreen(ctx, n, pane.String()))
	}
	if raw, err := h.c.Read(ctx, term.Target()); err == nil {
		var b strings.Builder
		for i, l := range raw.Lines[max(0, len(raw.Lines)-24):] {
			fmt.Fprintf(&b, "%3d %q\n", i, l)
		}
		t.Logf("Orca's own read: draft %q, last rows:\n%s", raw.Draft, b.String())
	}
	return nil
}

// liveCodexComposer waits for Codex's empty input box, answering its folder trust dialog and skipping an update offer
// as a node's start does (codex_start.go).
func liveCodexComposer(ctx context.Context, t *testing.T, n *Node, pane string) error {
	return waitLive(ctx, 2*time.Minute, func() bool {
		if text, err := n.readPane(ctx, pane, "visible", screen.DialogLines); err == nil {
			if keys := codexTrustKeys(text); keys != nil {
				t.Logf("trusting the scratch directory: %v", keys)
				_ = n.sendKeys(ctx, pane, keys...)
				sleepCtx(ctx, time.Second) // the dialog goes before the next look, as in codex_start.go
				return false
			}
			if keys := codexSkipUpdateKeys(text); keys != nil {
				t.Logf("skipping Codex's update offer")
				_ = n.sendKeys(ctx, pane, keys...)
				sleepCtx(ctx, time.Second)
				return false
			}
		}
		s, err := n.codexScreen(ctx, pane)
		return err == nil && s.View == screen.CodexComposer && s.Draft == ""
	})
}

func liveScreen(ctx context.Context, n *Node, pane string) string {
	text, err := n.readPane(ctx, pane, "visible", 40)
	if err != nil {
		return "(unreadable: " + err.Error() + ")"
	}
	return screen.Plain(text)
}

func waitLive(ctx context.Context, d time.Duration, ok func() bool) error {
	deadline := time.Now().Add(d)
	for {
		if ok() {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("not within %s", d)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// liveRolloutHas: a Codex rollout written since began has marker in a user message (Codex took the message: a turn
// began with it).
func liveRolloutHas(marker string, began time.Time) bool {
	codexHome := cmp.Or(os.Getenv("PERSONA_CODEX_HOME"), os.Getenv("CODEX_HOME"))
	if codexHome == "" {
		home, _ := os.UserHomeDir()
		codexHome = filepath.Join(home, ".codex")
	}
	found := false
	_ = filepath.WalkDir(filepath.Join(codexHome, "sessions"), func(path string, d os.DirEntry, err error) error {
		if err != nil || found || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		if info, err := d.Info(); err != nil || info.ModTime().Before(began.Add(-time.Minute)) {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
		for sc.Scan() {
			l := sc.Text()
			if strings.Contains(l, marker) && (strings.Contains(l, `"user_message"`) || strings.Contains(l, `"UserMessage"`) ||
				strings.Contains(l, `"role":"user"`)) {
				found = true
				return filepath.SkipAll
			}
		}
		return nil
	})
	return found
}
