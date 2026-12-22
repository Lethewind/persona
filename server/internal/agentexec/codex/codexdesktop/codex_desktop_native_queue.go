package codexdesktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// queueSourceSQLite is the provenance marker for a queue item read from the
// Codex SQLite queue. It mirrors node/codexqueue.SourceSQLite without importing
// the node subtree.
const queueSourceSQLite = 1

func missingCodexDesktopBus(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

const codexQueueProbeTimeout = 3 * time.Second
const codexQueueFailedProbeTTL = 15 * time.Second

// A successful probe lasts for the installed build. Failed probes are retried after a short interval.
var queueBuild struct {
	sync.Mutex
	byHome map[string]codexQueueProbe
}

type codexQueueProbe struct {
	info    os.FileInfo
	help    string
	err     error
	retryAt time.Time
}

func unixCodexDesktopQueueCLI(home string) string {
	if home == "" {
		return ""
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	defaultHome := canonicalCodexHome(filepath.Join(userHome, ".codex"), userHome)
	// A bundle can open the default profile. A different profile needs a live desktop route of its own.
	live := false
	if canonicalCodexHome(home, userHome) != defaultHome {
		live = codexDesktopQueueProfileLive(home, defaultHome, userHome)
		if !live {
			return ""
		}
	}
	ctx := context.Background()
	for _, cli := range BundledCodexCLIs() {
		if _, err := codexQueueHelp(ctx, cli, home); err == nil {
			return cli
		}
	}
	if !live && !codexDesktopQueueProfileLive(home, defaultHome, userHome) {
		return ""
	}
	// A PATH CLI cannot open the desktop app. Use it only with a live route for this home.
	if cli := AgentExecutableOnDisk("codex"); cli != "" {
		if _, err := codexQueueHelp(ctx, cli, home); err == nil {
			return cli
		}
	}
	return ""
}

func codexDesktopQueueProfileLive(home, defaultHome, userHome string) bool {
	if CodexDesktopBusAvailable(home) {
		return true
	}
	target := canonicalCodexHome(home, userHome)
	for _, p := range ScanCodexProcesses() {
		if p.desktop && canonicalCodexHome(firstNonEmpty(p.home, defaultHome), userHome) == target && codexQueueDesktopProcess(p.pid, "") {
			return true
		}
	}
	return false
}

func codexQueueHelp(ctx context.Context, cli, home string) (string, error) {
	info, err := os.Stat(cli)
	if err != nil {
		return "", err
	}
	queueBuild.Lock()
	defer queueBuild.Unlock()
	key := cli + "\x00" + home
	if last := queueBuild.byHome[key]; last.info != nil && os.SameFile(last.info, info) && last.info.ModTime() == info.ModTime() && last.info.Size() == info.Size() {
		if last.err == nil || time.Now().Before(last.retryAt) {
			return last.help, last.err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if queueBuild.byHome == nil {
		queueBuild.byHome = map[string]codexQueueProbe{}
	}
	probeCtx, cancel := context.WithTimeout(ctx, codexQueueProbeTimeout)
	defer cancel()
	cmd, err := codexQueueCommand(probeCtx, cli, home, "queue", "--help")
	var out []byte
	if err == nil {
		out, err = cmd.CombinedOutput()
	}
	help := string(out)
	if err != nil {
		err = fmt.Errorf("codex queue --help failed: %w: %s", err, strings.TrimSpace(help))
	} else if !HasFlag(help, "--resume") && !(HasFlag(help, "--thread") && HasFlag(help, "--message")) {
		err = errors.New("this Codex CLI does not support queue delivery; update Codex or reopen the desktop app")
	}
	if ctx.Err() == nil { // A canceled send does not establish a CLI capability.
		queueBuild.byHome[key] = codexQueueProbe{info: info, help: help, err: err, retryAt: time.Now().Add(codexQueueFailedProbeTTL)}
	}
	return help, err
}

func codexQueueCommand(ctx context.Context, cli, home string, args ...string) (*exec.Cmd, error) {
	base := withoutEnv(DesktopSeedEnv(os.Environ()), []string{"CODEX_HOME"})
	program, env, err := CodexStartProgram(cli, true, append(base, "CODEX_HOME="+home))
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.Env = os.TempDir(), env
	if bin := codexAppNodeBin(cli); bin != "" {
		path := withDirsAfter(envValue(env, "PATH"), []string{bin})
		cmd.Env = append(withoutEnv(env, []string{"PATH"}), "PATH="+path)
	}
	KillGroupOnCancel(cmd)
	PrepareDesktopChild(cmd)
	return cmd, nil
}

// A bundled app-server launched by Persona is not a desktop owner. Verify the GUI process or its ancestry.
func codexQueueDesktopProcess(pid int, app string) bool {
	for pid > 1 && pid != os.Getpid() {
		path, err := ProcessExecPath(pid)
		if err != nil {
			return false
		}
		if runtime.GOOS == "darwin" {
			bundle := AppBundle(path)
			if (app == "" || app == bundle) && (filepath.Base(bundle) == "Codex.app" || filepath.Base(bundle) == "ChatGPT.app") &&
				(path == filepath.Join(bundle, "Contents/MacOS/ChatGPT") || path == filepath.Join(bundle, "Contents/MacOS/Codex")) {
				return true
			}
		} else if codexDesktopAppGUI(path) {
			return true
		}
		parent, err := parentPID(pid)
		if err != nil || parent == pid {
			return false
		}
		pid = parent
	}
	return false
}

var CodexQueueDesktopWriter = func(ctx context.Context, app string, src Source) bool {
	if !rolloutUUID(src.thread) || !codexWriterLockHeldOS(src) {
		return false
	}
	lock := filepath.Join(src.home, "thread-writer-locks", src.thread+".lock")
	lsof := "lsof"
	if runtime.GOOS == "darwin" {
		lsof = "/usr/sbin/lsof"
	}
	probe, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	out, _ := exec.CommandContext(probe, lsof, "-nP", "-t", "--", lock).Output()
	for _, field := range strings.Fields(string(out)) {
		pid, _ := strconv.Atoi(field)
		if codexQueueDesktopProcess(pid, app) {
			return true
		}
	}
	return false
}

func codexQueueThreadCLI(ctx context.Context, cli string, src Source) string {
	for _, candidate := range BundledCodexCLIs() {
		if app := AppBundle(candidate); app != "" && app != AppBundle(cli) && CodexQueueDesktopWriter(ctx, app, src) {
			if _, err := codexQueueHelp(ctx, candidate, src.home); err == nil {
				return candidate
			}
		}
	}
	return cli
}

// A codex:// link carries only a thread ID, so it cannot select a different profile.
func codexQueueDefaultHome(home, user string) bool {
	target := canonicalCodexHome(home, user)
	return target != "" && strings.EqualFold(target, canonicalCodexHome(filepath.Join(user, ".codex"), user))
}

func codexQueueCanOpen(cli, home string) bool {
	return codexQueueCanOpenIn(cli, home, nil)
}

func codexQueueCanOpenIn(cli, home string, pass *CodexListPass) bool {
	userHome, err := os.UserHomeDir()
	if runtime.GOOS == "windows" {
		return err == nil && cli != "" && codexQueueDefaultHome(home, userHome)
	}
	return runtime.GOOS == "darwin" && AppBundle(cli) != "" && err == nil &&
		canonicalCodexHomeIn(home, userHome, pass) == canonicalCodexHomeIn(filepath.Join(userHome, ".codex"), userHome, pass)
}

func (p *CodexListPass) DesktopQueueAvailable(src Source) bool {
	cli := p.DesktopQueueCLI(src.home)
	if runtime.GOOS == "windows" {
		// The pass already checked the profile and GUI once for this home.
		return cli != "" && rolloutUUID(src.thread)
	}
	return cli != "" && (codexQueueCanOpenIn(cli, src.home, p) || CodexQueueDesktopWriter(context.Background(), "", src))
}

// Target the same bundle as the sender CLI even when a second app handles codex:// links.
var OpenCodexQueueThread = func(ctx context.Context, cli string, src Source) error {
	if runtime.GOOS == "windows" {
		if !rolloutUUID(src.thread) || !codexQueueCanOpen(cli, src.home) || !strings.EqualFold(cli, CodexDesktopQueueCLI(src.home)) {
			return errors.New("invalid Windows desktop queue target")
		}
		return OpenCodexThread(src.thread)
	}
	// A loaded thread already has an owner to drain the queue. Only open a window
	// when necessary, so a phone send to another loaded chat leaves the Mac's focus alone.
	if codexQueueLegacyOwner(ctx, "", src) {
		return nil
	}
	if !codexQueueCanOpen(cli, src.home) {
		return errors.New("no desktop owner for this Codex thread")
	}
	return exec.CommandContext(ctx, "/usr/bin/open", "-a", AppBundle(cli), "codex://threads/"+src.thread).Run()
}

func (n *Driver) EnqueueCodexDesktop(ctx context.Context, cli string, src Source, input []TurnInput) (deliveryErr error) {
	defer func() {
		if deliveryErr != nil {
			n.logf("codex app %s: native queue delivery failed: %v", src.thread, deliveryErr)
			deliveryErr = codexDesktopDeliveryError(ctx, deliveryErr)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, codexDesktopTimeout)
	defer cancel()
	if src.home == "" || !filepath.IsAbs(src.home) {
		return refusal("codex_read_only", "The Codex thread's home is unavailable; reopen the thread before sending", nil)
	}
	if !rolloutUUID(src.thread) {
		return refusal("codex_read_only", "Invalid Codex desktop thread ID", nil)
	}
	if n.codexDesktopQueuePaused(ctx, src) {
		return errCodexDesktopQueuePaused
	}
	id := n.sendTrace(ctx)
	if id == "" {
		id = newUUID()
		ctx = n.withSendTrace(ctx, id)
	}
	cli = codexQueueThreadCLI(ctx, cli, src)
	s, err := StartCodexStdio(ctx, cli, src.home, os.TempDir())
	if err != nil {
		return n.fallbackCodexDesktopQueue(ctx, cli, src, input, err, false)
	}
	defer s.close()

	// list verifies queue support before opening a window. A retry during a restart may
	// refer to a submission that Codex already persisted but has not yet consumed.
	pending, err := SubmissionPending(ctx, s.call, src.thread, id)
	if err != nil {
		s.close()
		if errors.Is(err, ErrQueuePaginationIncomplete) {
			// Incomplete pagination cannot rule out an existing submission; never fall back to blind CLI enqueue.
			return uncertain(err)
		}
		// Listing is read-only: no message was submitted even if its response was lost.
		return n.fallbackCodexDesktopQueue(ctx, cli, src, input, err, false)
	}
	if err := OpenCodexQueueThread(ctx, cli, src); err != nil && !pending {
		return refusal("codex_read_only", fmt.Sprintf("Could not open the conversation in the Codex app: %v", err), nil)
	}
	if pending {
		MarkSendQueued(ctx)
		n.NoteCodexQueued(n.CodexSessionIDFor(src.home, src.thread), src.home, src.thread, id, queueSourceSQLite)
		return nil
	}
	params := codexQueueAddParams{ThreadID: src.thread, ClientUserMessageID: id, Input: input}
	var ack struct {
		QueuedSubmission struct {
			ID                  string `json:"id"`
			ClientUserMessageID string `json:"clientUserMessageId"`
		} `json:"queuedSubmission"`
	}
	if err := s.call(ctx, "thread/queue/add", params, &ack); err != nil {
		var rejected *codexError
		if errors.As(err, &rejected) {
			if rejected.Code == -32601 { // Method missing is a confirmed non-delivery, safe to fall back.
				s.close()
				return n.fallbackCodexDesktopQueue(ctx, cli, src, input, err, true)
			}
			return refusal("codex_read_only", err.Error(), nil)
		}
		return uncertain(err)
	}
	if ack.QueuedSubmission.ID == "" || ack.QueuedSubmission.ClientUserMessageID != id {
		return uncertain(errors.New("Codex returned no matching message receipt"))
	}
	MarkSendQueued(ctx)
	n.NoteCodexQueued(n.CodexSessionIDFor(src.home, src.thread), src.home, src.thread, id, queueSourceSQLite)
	n.notifyCodex()
	return nil
}

func (n *Driver) fallbackCodexDesktopQueue(ctx context.Context, cli string, src Source, input []TurnInput, nativeErr error, opened bool) error {
	if !opened {
		if err := OpenCodexQueueThread(ctx, cli, src); err != nil {
			return refusal("codex_read_only", err.Error(), nil)
		}
	}
	err := n.enqueueCodexDesktopCLI(ctx, cli, src, input)
	if err == nil {
		return nil
	}
	message := fmt.Sprintf("Native Codex queue failed: %v; CLI queue fallback failed: %v", nativeErr, err)
	if maybeDelivered(err) {
		return uncertain(errors.New(message))
	}
	return refusal("codex_read_only", message, nil)
}

func (n *Driver) enqueueCodexDesktopCLI(ctx context.Context, cli string, src Source, input []TurnInput) error {
	help, err := codexQueueHelp(ctx, cli, src.home)
	if err != nil {
		return refusal("codex_read_only", err.Error(), nil)
	}
	id := n.sendTrace(ctx)
	var texts, images []string
	for _, item := range input {
		switch v := item.(type) {
		case turnTextInput:
			texts = append(texts, v.Text)
		case turnImageInput:
			images = append(images, v.Path)
		default:
			return refusal("codex_read_only", "This Codex queue CLI cannot deliver this input type", nil)
		}
	}
	args, err := Args(help, src.thread, id, texts, images, func() bool { return codexQueueLegacyOwner(ctx, cli, src) })
	if err != nil {
		return refusal("codex_read_only", err.Error(), nil)
	}
	cmd, err := codexQueueCommand(ctx, cli, src.home, args...)
	if err != nil {
		return refusal("codex_read_only", err.Error(), nil)
	}
	if rejected, err := Run(cmd, src.thread, id); err != nil {
		if rejected {
			return refusal("codex_read_only", err.Error(), nil)
		}
		return uncertain(err)
	}
	MarkSendQueued(ctx)
	n.NoteCodexQueued(n.CodexSessionIDFor(src.home, src.thread), src.home, src.thread, id, queueSourceSQLite)
	n.notifyCodex()
	return nil
}

func codexQueueLegacyOwner(ctx context.Context, cli string, src Source) bool {
	if CodexQueueDesktopWriter(ctx, AppBundle(cli), src) {
		return true
	}
	probe, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	c, err := dialCodexDesktop(probe, src.home)
	if err != nil {
		return false
	}
	defer c.close()
	_, err = c.owner(src.thread)
	return err == nil
}

// queueSourceWire mirrors the node codexqueue source discriminator for items
// observed over the app-server wire.
const queueSourceWire = 2

// withdrawnKeep is how long a withdrawn candidate is retained for merge.
const withdrawnKeep = 20 * time.Minute

var codexNativeQueueCache = &NativeQueueCache{}

// CodexNativeQueueQuery is indirected so tests can verify cache hits without spawning sqlite3.
// It resolves QuerySQLite at call time rather than copying the nil package default at init.
var CodexNativeQueueQuery = func(ctx context.Context, db, q string, into any) error {
	if QuerySQLite == nil {
		return errSeamNotWired
	}
	return QuerySQLite(ctx, db, q, into)
}

// CodexQueueWithdrawLooks controls transcript re-checks after a tracked queued item disappears
// from Codex's native queue before declaring it withdrawn (#32509). Tests may shorten this.
var CodexQueueWithdrawLooks = []time.Duration{400 * time.Millisecond, 1200 * time.Millisecond}

// codexNativeQueueItems reads per-thread queued display texts from queue_*.sqlite,
// cached by DB+WAL stamp, returning texts, client message ids and whether a DB existed.
func codexNativeQueueItems(home string) (texts map[string][]string, clientIDs map[string][]string, hasDB bool, err error) {
	return CodexNativeQueueItemsIn(home, nil)
}

func CodexNativeQueueItemsIn(home string, pass *CodexListPass) (texts map[string][]string, clientIDs map[string][]string, hasDB bool, err error) {
	var db string
	if pass != nil {
		if names, err := pass.DirNames(home); err == nil {
			db = PickLatestQueueDB(home, names)
		}
	} else {
		db = LatestQueueDB(home)
	}
	return codexNativeQueueCache.ReadDB(home, db, codexAppDBRefresh, func(db string) string {
		return db + ";" + FileStamp(db) + FileStamp(db+"-wal") + CodexSQLiteStamp()
	}, CodexNativeQueueQuery)
}

func (n *Driver) CodexSessionIDFor(home, threadID string) string {
	if n == nil || threadID == "" {
		return ""
	}
	if r := n.codices; r != nil {
		r.Lock()
		defer r.Unlock()
		for id, src := range r.Threads() {
			if src.thread == threadID && (home == "" || src.home == home) {
				return id
			}
		}
		if home != "" {
			return codexSourceID(home, threadID, r.LegacyHome())
		}
	}
	return threadID
}

func (n *Driver) NoteCodexQueued(sessionID, home, threadID, clientID string, source int) {
	if n == nil {
		return
	}
	n.codexWithdrawals.NoteQueued(sessionID, home, threadID, clientID, source, time.Now())
}

func (n *Driver) MarkCodexQueuedConsumed(sessionID, clientID string) {
	if n == nil {
		return
	}
	n.codexWithdrawals.MarkConsumed(sessionID, clientID, time.Now())
}

func (n *Driver) MarkCodexQueuedWithdrawn(sessionID, clientID string) bool {
	if n == nil || sessionID == "" || clientID == "" {
		return false
	}
	now := time.Now()
	rec, marked, matchedLine := n.echoes.markQueuedWithdrawn(sessionID, clientID, now)
	if matchedLine {
		n.codexWithdrawals.DropTracking(sessionID, clientID)
		return false
	}
	if marked {
		n.notifyEcho(sessionID, clientID, rec)
	}
	changed := n.codexWithdrawals.MarkWithdrawn(sessionID, clientID, now) || marked
	if changed {
		n.notifySessionsSoon()
	}
	return changed
}

func (n *Driver) ObserveCodexQueueSnapshot(sessionID, home, threadID string, clientIDs []string, source int, authoritative bool) {
	if n == nil || sessionID == "" {
		return
	}
	cands := n.codexWithdrawals.ObserveSnapshot(sessionID, home, threadID, clientIDs, source, authoritative, time.Now(), echoWithin, n.echoes.hasExpected)
	for _, cand := range cands {
		go n.codexWithdrawals.VerifyDeparture(
			cand,
			CodexQueueWithdrawLooks,
			n.codexQueuedItemInTranscript,
			n.codexQueuedItemStillQueued,
			n.echoMatchedLine,
			func(sid, cid string) { n.MarkCodexQueuedWithdrawn(sid, cid) },
		)
	}
}

func (n *Driver) echoMatchedLine(sessionID, clientID string) bool {
	rec, ok := n.echoes.record(sessionID, clientID)
	return ok && rec.line != ""
}

func (n *Driver) codexQueuedItemInTranscript(sessionID, clientID string) (inTranscript, alreadyWithdrawn, readable bool) {
	fromEcho := func() (inT, withdrawn, decided bool) {
		if rec, ok := n.echoes.record(sessionID, clientID); ok {
			if rec.line != "" {
				return true, false, true
			}
			if !rec.withdrawn.IsZero() {
				return false, true, true
			}
		}
		return false, false, false
	}
	if inT, w, ok := fromEcho(); ok {
		return inT, w, true
	}
	f, err := n.file(sessionID)
	if err != nil || f == nil || n.refresh(sessionID, f) != nil {
		return false, false, false
	}
	n.echoed(sessionID, f, nil)
	if inT, w, ok := fromEcho(); ok {
		return inT, w, true
	}
	loaded, _ := f.LoadedItems()
	for _, it := range loaded {
		if it.ClientMsgID != "" && strings.EqualFold(it.ClientMsgID, clientID) {
			return true, false, true
		}
	}
	return false, false, true
}

func (n *Driver) codexQueuedItemStillQueued(cand Candidate) (inQueue, readable bool) {
	if cand.Source() == queueSourceWire {
		if c, t, err := n.codexOwner(cand.SessionID()); err == nil && c != nil && c.HasWire() && t.id != "" {
			_, clientIDs, err := listCodexQueueSnapshot(c, t.id)
			if err != nil {
				return false, false
			}
			return ContainsClientID(clientIDs, cand.ClientMsgID()), true
		}
	}
	if cand.Home() != "" && cand.ThreadID() != "" {
		_, clientIDs, hasDB, err := codexNativeQueueItems(cand.Home())
		if err != nil || !hasDB {
			return false, false
		}
		return ContainsClientID(clientIDs[cand.ThreadID()], cand.ClientMsgID()), true
	}
	return false, false
}

func (n *Driver) WithdrawnQueuedIDs(sessionID string) []wireids.ClientMsgID {
	if n == nil || sessionID == "" {
		return nil
	}
	now := time.Now()
	return n.codexWithdrawals.MergeWithdrawn(
		sessionID,
		n.echoes.withdrawnQueuedMap(sessionID, now, withdrawnKeep),
		n.echoMatchedLine,
		now,
	)
}
