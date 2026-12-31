package node

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhierarchy"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type codexRemoteDiag string

const (
	codexDiagNone            codexRemoteDiag = ""
	codexDiagSocketGone      codexRemoteDiag = "socket_gone"
	codexDiagEndpointInvalid codexRemoteDiag = "endpoint_invalid"
	codexDiagUnreachable     codexRemoteDiag = "unreachable"
	codexDiagHomeMismatch    codexRemoteDiag = "home_mismatch"
	codexDiagHandshakeFailed codexRemoteDiag = "handshake_failed"
)

type codexRegistry struct {
	mu              sync.Mutex
	index           *codexhome.HomeIndex
	assistantMisses *codexhome.AssistantMisses
	paneReads       codexPaneReads

	lastRows           map[string]proto.Session // immutable last observations, reused when their home is inaccessible
	lastPaneRows       map[string]proto.Session // enriched last live pane rows, reused during grace-period rollout refreshes
	listedHomes        map[string]int           // threads per home when a list last read it (codexhome.ListCoverage)
	listSeq, savedSeq  uint64
	config             proto.CodexConfig
	blockedDirs        []string        // from the hub: patterns of CODEX_HOME directories kept out (codexdirs.go)
	configuredHomes    map[string]bool // explicit hub, default, legacy, CODEX_HOME and configured-server homes
	autoHomes          map[string]bool // homes first added by live-process discovery, eligible for stale retirement
	foundHomes         []string        // non-default homes observed in live codex processes, including blocked ones
	liveHomeProcs      map[string]int  // canonical home → running codex process count from latest scan
	claudeIDs          map[string]bool
	writerScan         uint64
	writers            codexhome.WriterSnapshot
	liveRollouts       map[string]string          // rollout id → what holds it open (codexHolder)
	liveEndpoints      map[string]string          // rollout id → resolved shared endpoint when held by a --listen app-server
	liveCanQuit        map[string]bool            // rollout id → standalone CLI in a safe-quit terminal
	stdioHomes         map[string]bool            // canonical home → a stdio app-server currently runs there
	desktopHomes       map[string]bool            // canonical Codex home → desktop App process running
	remoteDiags        map[string]codexRemoteDiag // resolved endpoint → last connection failure kind
	byPane             map[string]string
	byPanePID          map[string]int
	byPanePIDStart     map[string]string
	threads            map[string]codexSource
	appThreadsGen      map[string]appdb.Cursor     // home → last codexAppDB snapshot registered into threads
	rolloutSnaps       map[string]*rolloutSnapshot // home → last rolloutSnapshot registered into threads
	archiveWatch       *codexask.ArchiveWatch
	archivedQuestions  []proto.CodexSessionID
	archivedThrough    map[proto.CodexSessionID]time.Time
	desktopAsks        map[string]codexSource
	unknownDesktopAsks map[string]bool
	remotes            map[string]*codexRemote
	retryBook          *codexdaemon.RetryBook // server id -> attempts that did not connect (codex_backoff.go)
	rejectLog          *codexdaemon.RejectLog // endpoint -> refused handshakes not yet logged (codex_windows_send.go)
	exits              *codexdaemon.ExitBook  // pane-exited daemon threads awaiting background unsubscribe
	daemonRestarts     map[string]time.Time   // canonical home -> last idle restart attempt, under mu
	reportMu           sync.Mutex             // serializes codex.inventory reports to hub
	report             func(proto.CodexConfig)
	// kept: answers of owners that Codex has not confirmed yet (codex_remote_asks_shim.go); a resident's outlast this Node.
	kept *codexask.KeptAnswers
	// handed: the hub handed this connection the inventory it keeps for the computer (node.configure's codex, every
	// connection: devices.connected). Until then the registry is a new Node's, without the threads the user joined, the
	// homes and the app-servers the hub kept, and the hub would store it over what it kept: reports wait for it
	// (rememberCodex), and held says one did.
	handed, held bool
	kick         chan struct{}
	reconnect    chan struct{} // idle daemon recovery wakes the connection loop, independent of publication
	scan         func() []codexProcess
	// checked lists the processes as scan does, and says whether it could (scanCodexProcessesChecked); nil: scan's
	// list, taken as complete.
	checked       func() ([]codexProcess, bool)
	lastHomePrune time.Time
	// claimed: server id -> the runtime that claims the instance, which the node keeps no connection to
	// (codex_instance_claims.go); kept per Node, so a new hub connection logs each claim once more. attach serializes
	// checking the claims with attaching, so an instance a runtime claims meanwhile is not dialled after the claim
	// took it.
	claimed map[string]string
	attach  sync.Mutex
}

type codexSource struct{ home, thread, path string }

func newCodexRegistry() *codexRegistry {
	return &codexRegistry{
		assistantMisses: codexhome.NewAssistantMisses(),
		index:           codexhome.NewHomeIndex(0, 0, 0),
		threads:         map[string]codexSource{},
		configuredHomes: map[string]bool{},
		autoHomes:       map[string]bool{},
		remoteDiags:     map[string]codexRemoteDiag{},
		remotes:         map[string]*codexRemote{},
		retryBook:       codexdaemon.NewRetryBook(),
		rejectLog:       codexdaemon.NewRejectLog(),
		exits:           codexdaemon.NewExitBook(),
		kept:            &codexask.KeptAnswers{},
		archiveWatch:    &codexask.ArchiveWatch{},
		scan:            scanCodexProcesses,
		checked:         scanCodexProcessesChecked,
		kick:            make(chan struct{}, 1),
		reconnect:       make(chan struct{}, 1),
	}
}

func (r *codexRegistry) setRemoteDiag(endpoint string, diag codexRemoteDiag) {
	if r == nil || endpoint == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.remoteDiags == nil {
		r.remoteDiags = map[string]codexRemoteDiag{}
	}
	codexhome.SetDiag(r.remoteDiags, endpoint, diag, codexDiagNone)
}

// canonicalCodexHome is home absolute, with its links resolved as far as it exists: a home that does not exist yet
// (Codex not used yet when the node starts) canonicalizes the same as it will once it does, so LegacyHome, fixed on
// the first configure, still equals that home in Homes later under a linked ancestor (macOS's /var, a linked /home).
func canonicalCodexHome(home, base string) string { return canonicalCodexHomeIn(home, base, nil) }

func canonicalCodexHomeIn(home, base string, pass *listFS) string {
	return codexhome.CanonicalHome(home, base, pass.realPath)
}

func (n *Node) codexTemporaryHome(home string) bool {
	return n.sessionScope == nil && !n.allowTempCodexHomes && codexhome.InSystemTemp(home)
}

func codexSourceID(home, raw, legacy string) string { return codexhome.SourceID(home, raw, legacy) }

// matchesSourceID reports whether id is the source's registry key: the raw thread ID in the legacy home or an opaque key in other homes.
func (r *codexRegistry) matchesSourceID(id string, src codexSource) bool {
	if r == nil || src.thread == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return codexSourceID(src.home, src.thread, r.config.LegacyHome) == id
}

func (n *Node) configureCodex(c proto.CodexConfig) {
	if n.sessionScope != nil {
		discovery := false
		c = proto.CodexConfig{Homes: []string{n.sessionScope.codex}, LegacyHome: n.sessionScope.codex, Discovery: &discovery}
	}
	r := n.codices
	if r == nil {
		return
	}
	servers := codexhome.CanonicalServers(c.Servers, n.home, realPath)
	r.mu.Lock()
	for _, id := range c.BlockedIDs {
		if validID(id) && !slices.Contains(r.config.BlockedIDs, id) {
			r.config.BlockedIDs = append(r.config.BlockedIDs, id)
		}
	}
	if r.writers.ConfigureDiscovery(&r.writerScan, &r.config, c.Discovery, r.liveEndpoints, r.liveCanQuit) {
		r.byPane, r.byPanePID, r.byPanePIDStart = nil, nil, nil
	}
	if c.LegacyHome != "" && len(r.threads) == 0 {
		r.config.LegacyHome = canonicalCodexHome(c.LegacyHome, n.home)
		r.appThreadsGen = nil
	}
	if r.config.LegacyHome == "" {
		r.config.LegacyHome = canonicalCodexHome(firstNonEmpty(c.LegacyHome, n.codexHome()), n.home)
		r.appThreadsGen = nil
	}
	homes := append(slices.Clone(c.Homes), n.codexHome(), c.LegacyHome)
	explicitHomes := len(c.Homes)
	echo := codexhome.RestoreDiscovered(r.configuredHomes, r.autoHomes, r.handed, c.AutoHomes, func(h string) string { return canonicalCodexHome(h, n.home) })
	if n.sessionScope == nil {
		homes = append(homes, os.Getenv("CODEX_HOME"))
	}
	for i, home := range homes {
		p := canonicalCodexHome(home, n.home)
		if p == "" || n.codexDirBlockedLocked(p) || n.codexTemporaryHome(p) {
			continue
		}
		if i >= explicitHomes || !echo(home, p) {
			codexhome.ProtectHome(r.configuredHomes, r.autoHomes, p)
		}
		if !slices.Contains(r.config.Homes, p) {
			r.config.Homes = append(r.config.Homes, p)
		}
	}
	r.config.Homes = slices.DeleteFunc(r.config.Homes, func(h string) bool {
		return n.codexDirBlockedLocked(h) || n.codexTemporaryHome(h)
	})
	for idx, s := range servers {
		if s.ID == "" || s.Home == "" || s.Endpoint == "" || n.codexDirBlockedLocked(s.Home) || n.codexTemporaryHome(s.Home) {
			continue
		}
		if !strings.HasPrefix(s.ID, "discovered-") || !echo(c.Servers[idx].Home, s.Home) {
			codexhome.ProtectHome(r.configuredHomes, r.autoHomes, s.Home)
		}
		codexhome.RegisterServer(&r.config, s)
	}
	r.config.Servers = slices.DeleteFunc(r.config.Servers, func(s proto.CodexServer) bool {
		return n.codexDirBlockedLocked(s.Home) || n.codexTemporaryHome(s.Home)
	})
	if r.config.Joined == nil {
		r.config.Joined = map[string]string{}
	}
	for id, instance := range c.Joined {
		if validID(id) && (r.exits == nil || !r.exits.IsExited(id)) {
			r.config.Joined[id] = instance
		}
	}
	var retired []*codexRemote
	for _, id := range codexhome.MergeControlServers(&r.config) {
		r.retryBook.Forget(id)
		if remote := r.remotes[id]; remote != nil {
			remote.queues.Retire()
			delete(r.remotes, id)
			retired = append(retired, remote)
		}
	}
	r.mu.Unlock()
	for _, remote := range retired {
		remote.close()
	}
}

func (n *Node) codexInventory() proto.CodexConfig {
	if n.codices == nil {
		return proto.CodexConfig{}
	}
	n.codices.mu.Lock()
	defer n.codices.mu.Unlock()
	return codexhome.CloneConfig(n.codices.config)
}

// rememberCodex reports the inventory for the hub to keep, once the hub handed this connection what it kept
// (codexHanded); before that it only notes that a report waits.
func (n *Node) rememberCodex() {
	r := n.codices
	if r == nil {
		return
	}
	r.reportMu.Lock()
	defer r.reportMu.Unlock()
	r.mu.Lock()
	if !r.handed {
		r.held = true
		r.mu.Unlock()
		return
	}
	cfg, report := codexhome.CloneConfig(r.config), r.report
	cfg.AutoHomes = codexhome.DiscoveredIn(cfg.Homes, r.autoHomes)
	r.mu.Unlock()
	if report != nil {
		report(cfg)
	}
}

// codexHanded: node.configure handed the inventory the hub keeps (configureCodex merged it). A report that waited for
// it goes now, with what the node found meanwhile added to the hub's.
func (n *Node) codexHanded() {
	r := n.codices
	if r == nil {
		return
	}
	r.mu.Lock()
	held := r.held && !r.handed
	r.handed, r.held = true, false
	r.mu.Unlock()
	if held {
		n.rememberCodex()
	}
}

func (n *Node) registerCodex(home, thread, path string) string {
	if n.codices == nil || !validID(thread) {
		return ""
	}
	return n.registerCanonicalCodex(canonicalCodexHome(home, n.home), thread, path)
}

func (n *Node) registerCodexAssistant(home, thread, path string) string {
	home = stripWinExtendedPath(home)
	path = stripWinExtendedPath(path)
	if !rolloutUUID(thread) || path != "" && !codexhome.AssistantRolloutIn(home, path) {
		return ""
	}
	return n.registerCodexPath(home, thread, path, true, os.Stat)
}

// registerCanonicalCodex is registerCodex for a home canonicalCodexHome already resolved: the loops that register every
// rollout of a home resolve it once, not once per rollout (each resolution walks the home's path with a stat per part).
func (n *Node) registerCanonicalCodex(home, thread, path string) string {
	return n.registerCodexPath(home, thread, path, false, os.Stat)
}

func (n *Node) registerCodexPath(home, thread, path string, assistant bool, stat func(string) (os.FileInfo, error)) string {
	r := n.codices
	if r == nil || !validID(thread) {
		return ""
	}
	home, path = stripWinExtendedPath(home), stripWinExtendedPath(path)
	if home == "" || n.sessionScope != nil && !nodeassistant.SameScopePath(home, n.sessionScope.codex) {
		return ""
	}
	if path != "" && !n.scopedTranscript(path) {
		return ""
	}
	// A stale rollout can live on a slow mount. Never make a different
	// conversation wait for path resolution or Stat under the registry lock.
	for {
		r.mu.Lock()
		legacy, patterns := r.config.LegacyHome, slices.Clone(r.blockedDirs)
		id := codexSourceID(home, thread, legacy)
		old, known := r.threads[id]
		r.mu.Unlock()
		if n.codexDirBlockedWith(home, legacy, patterns, nil) || n.codexTemporaryHome(home) {
			return ""
		}
		chosen := codexhome.ResolveRolloutPath(stripWinExtendedPath(old.path), path, stat)
		r.mu.Lock()
		current, found := r.threads[id]
		if known && !found { // The home was pruned during the lookup.
			r.mu.Unlock()
			return ""
		}
		if current != old || known != found || legacy != r.config.LegacyHome || !slices.Equal(patterns, r.blockedDirs) {
			r.mu.Unlock()
			continue
		}
		// Publish an assistant's discovered home in the same critical section.
		// A concurrent directory update can then prune both or neither.
		r.threads[id] = codexSource{home, thread, chosen}
		discovered := assistant && !slices.Contains(r.config.Homes, home)
		if discovered {
			r.config.Homes = append(r.config.Homes, home)
			r.autoHomes[home] = r.autoHomes[home] || !r.configuredHomes[home]
		}
		r.mu.Unlock()
		if discovered {
			n.rememberCodex()
		}
		return id
	}
}

// cacheCodexSourcePath updates a thread's cached rollout path when it still matches oldPath, so resolved
// .jsonl.zst paths (or moved/deleted rollouts) are reused directly on subsequent 1s list passes without
// clobbering concurrent updates from discoverCodex or registerCodex.
func (n *Node) cacheCodexSourcePath(id, oldPath, newPath string) {
	newPath = stripWinExtendedPath(newPath)
	r := n.codices
	if r == nil || oldPath == newPath {
		return
	}
	if newPath != "" && !n.scopedTranscript(newPath) {
		return
	}
	r.mu.Lock()
	if cur, ok := r.threads[id]; ok && cur.path == oldPath {
		cur.path = newPath
		r.threads[id] = cur
	}
	r.mu.Unlock()
}

func (n *Node) codexSource(id string) (codexSource, bool) {
	r := n.codices
	if r == nil {
		return codexSource{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.threads[id]
	return s, ok
}

func (n *Node) externalCodex(id string) bool {
	if n.codexBlocked(id) {
		return true
	}
	if n.isAssistantSession(id) {
		return false
	}
	if a, live := n.agent(id); live && a.Agent == "codex" {
		return false
	}
	if _, ok := n.codexSource(id); ok {
		return true
	}
	// An old opaque key must never fall through to Claude, even before inventory finishes loading.
	return strings.HasPrefix(id, "c0de-")
}

func (n *Node) discoverCodex() {
	if n.sessionScope != nil {
		return
	}
	r := n.codices
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.config.Discovery != nil && !*r.config.Discovery {
		r.mu.Unlock()
		return
	}
	r.writerScan++
	writerScan := r.writerScan
	writers := codexhome.NewWriterScan(writerScan)
	scan, checked := r.scan, r.checked
	r.mu.Unlock()
	// The TUI's environment identifies the pane's home before any rollout or
	// unrelated transcript directory is opened. An inherited pane variable on
	// an app-server subprocess must not override its terminal client.
	found, complete := []codexProcess{}, true
	if checked != nil {
		found, complete = checked()
	} else {
		found = scan()
	}
	found = slices.DeleteFunc(slices.Clone(found), func(process codexProcess) bool {
		return isLauncherCheckDir(filepath.ToSlash(process.home))
	})
	byPane := map[string]string{}
	byPanePID := map[string]int{}
	byPanePIDStart := map[string]string{}
	for _, p := range found {
		if n.herdrSessionBlocked(p.herdrSession) {
			continue
		}
		home := canonicalCodexHome(firstNonEmpty(p.home, n.codexHome()), n.home)
		if home == "" || n.codexTemporaryHome(home) {
			continue
		}
		blocked := n.codexDirBlockedIn(home, nil)
		writers.Observe(home, blocked, p.desktop, p.endpoint)
		if blocked {
			continue
		}
		var pane string
		switch {
		case p.pane != "":
			if n.hosts != nil {
				pane = n.herdrPaneIn(p.pane, p.herdrSession)
			} else {
				pane = p.pane
			}
		case p.herdrCore != "":
			pane = host.PaneRef{Kind: host.HerdrCore, ID: p.herdrCore}.String()
		case p.ternPane != "":
			pane = host.PaneRef{Kind: host.Tern, ID: p.ternPane}.String()
		}
		if pane != "" && (p.endpoint == "" || byPane[pane] == "") {
			byPane[pane] = home
		}
		if p.endpoint == "" && p.pid > 0 {
			pidPane := pane
			if pidPane == "" && p.orcaPane != "" {
				pidPane = host.PaneRef{Kind: host.Orca, ID: p.orcaPane}.String()
			}
			if pidPane != "" {
				byPanePID[pidPane] = p.pid
				if start := procStartMarkOf(p.pid); start != "" {
					byPanePIDStart[pidPane] = start
				}
			}
		}
	}
	claudeIDs := map[string]bool{}
	for _, path := range n.globProjects("*", "*.jsonl") {
		claudeIDs[strings.TrimSuffix(filepath.Base(path), ".jsonl")] = true
	}
	r.mu.Lock()
	if writerScan != r.writerScan {
		r.mu.Unlock()
		return
	}
	r.claudeIDs = claudeIDs
	r.mu.Unlock()
	changed := false
	rollouts, filesComplete := scanOpenRollouts(found)
	complete = complete && filesComplete
	for pid, paths := range rollouts {
		for _, p := range found {
			if p.pid != pid {
				continue
			}
			home := canonicalCodexHome(firstNonEmpty(p.home, n.codexHome()), n.home)
			if n.codexDirBlockedIn(home, nil) || n.codexTemporaryHome(home) {
				continue
			}
			for _, path := range paths {
				if !codexdesktop.PathWithin(path, home) { // Windows paths do not tell case apart (codex_desktop.go)
					continue
				}
				if thread := rolloutThreadID(home, path); thread != "" {
					if n.herdrSessionBlocked(p.herdrSession) {
						id := n.codexPublicID(home, thread)
						if !n.isAssistantSession(id) && !n.listPolicy.KeepHas(id) {
							n.noteHerdrSessionID(id, p.herdrSession)
							continue
						}
					}
					id := n.registerCodex(home, thread, path)
					writers.Hold(id, home, p.endpoint, p.hasTakeoverTerminal())
				}
			}
		}
	}
	r.mu.Lock()
	snapshot, ok := writers.Finish(r.writerScan, complete, r.liveRollouts, r.stdioHomes, r.desktopHomes, r.liveHomeProcs)
	if !ok {
		r.mu.Unlock()
		return
	}
	r.writers = snapshot
	r.liveRollouts, r.liveEndpoints, r.liveCanQuit = writers.Holders, writers.Endpoints, writers.CanQuit
	r.byPane = byPane
	r.byPanePID = byPanePID
	r.byPanePIDStart = byPanePIDStart
	r.liveHomeProcs = writers.Procs
	for _, h := range writers.Homes {
		if !slices.Contains(r.foundHomes, h) {
			r.foundHomes = append(r.foundHomes, h)
		}
	}
	r.stdioHomes = writers.Stdio
	r.desktopHomes = writers.Desktop
	r.mu.Unlock()
	for _, p := range found {
		if n.herdrSessionBlocked(p.herdrSession) {
			continue
		}
		home := canonicalCodexHome(firstNonEmpty(p.home, n.codexHome()), n.home)
		if home == "" || n.codexDirBlockedIn(home, nil) || n.codexTemporaryHome(home) {
			continue
		}
		endpoint := codexhome.RegistryEndpoint(home, codexhome.ResolvedEndpoint(home, p.endpoint, codexhome.ControlEndpoint(home)))
		r.mu.Lock()
		if !n.codexDirBlockedLocked(home) {
			if !slices.Contains(r.config.Homes, home) {
				r.config.Homes = append(r.config.Homes, home)
				changed = true
				r.autoHomes[home] = r.autoHomes[home] || !r.configuredHomes[home]
			}
			changed = codexhome.DiscoverServer(&r.config, home, endpoint) || changed
		}
		r.mu.Unlock()
	}
	if n.pruneStaleCodexHomes(time.Now(), complete) {
		changed = true
	}
	cfg := n.codexInventory()
	// Existing official control sockets are discoverable without starting a daemon.
	deadline := time.Now().Add(n.codexHomeListBudget())
	for _, home := range cfg.Homes {
		if n.codexDirBlockedIn(home, nil) || n.codexTemporaryHome(home) || !n.codexHomeReadable(home, deadline) {
			continue
		}
		if codexdaemon.SocketGone(home, nil) != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := n.healCodexDaemonSocket(ctx, home)
			cancel()
			if err != nil {
				continue
			}
		}
		socket := filepath.Join(home, "app-server-control", "app-server-control.sock")
		// 0.163's socket is an alias to one in a shared private directory (codexdaemon.SocketPath).
		if p, err := codexdaemon.SocketPath(socket); err != nil {
			continue
		} else if st, err := os.Lstat(p); err == nil && st.Mode()&os.ModeSocket != 0 {
			r.mu.Lock()
			changed = codexhome.DiscoverServer(&r.config, home, "unix://"+socket) || changed
			r.mu.Unlock()
		}
	}
	if changed {
		n.rememberCodex()
	}
}

// pruneStaleCodexHomes forgets automatically discovered homes that vanished or stayed idle for a day, at most once
// an hour. The process scan must be complete and the hub inventory must have been handed over; disk checks run
// outside r.mu, and every candidate is checked again under r.mu before any remote or cached state is removed.
func (n *Node) pruneStaleCodexHomes(now time.Time, complete bool) bool {
	r := n.codices
	if r == nil || !complete {
		return false
	}
	r.mu.Lock()
	if !r.handed || now.Sub(r.lastHomePrune) < time.Hour {
		r.mu.Unlock()
		return false
	}
	r.lastHomePrune = now
	discovered, live, configured := slices.Collect(maps.Keys(r.autoHomes)), maps.Clone(r.liveHomeProcs), maps.Clone(r.configuredHomes)
	legacy := r.config.LegacyHome
	r.mu.Unlock()
	def := canonicalCodexHome(n.codexHome(), n.home)
	envHome := ""
	if n.sessionScope == nil {
		envHome = canonicalCodexHome(os.Getenv("CODEX_HOME"), n.home)
	}
	stale := codexhome.StaleDiscoveredHomes(discovered, live, configured, def, legacy, now)
	if len(stale) == 0 {
		return false
	}
	if hook := n.pruneBeforeRelock; hook != nil {
		hook()
	}
	r.mu.Lock()
	stale = slices.DeleteFunc(stale, func(h string) bool {
		return r.liveHomeProcs[h] > 0 || r.configuredHomes[h] || !r.autoHomes[h] || h == envHome ||
			codexhome.IsDefaultHome(h, def, r.config.LegacyHome)
	})
	if len(stale) == 0 {
		r.mu.Unlock()
		return false
	}
	homes, closed := n.removeCodexHomesLocked(func(h string) bool { return slices.Contains(stale, h) })
	for _, h := range stale {
		delete(r.autoHomes, h)
	}
	r.foundHomes = slices.DeleteFunc(r.foundHomes, func(h string) bool { return slices.Contains(stale, h) })
	r.mu.Unlock()
	n.finishCodexHomeRemoval(homes, closed, true, false)
	return true
}

func (n *Node) runCodex(ctx context.Context) {
	select {
	case <-n.readyCh():
	case <-time.After(configWait):
	case <-ctx.Done():
		return
	}
	n.configureCodex(proto.CodexConfig{})
	go n.publishCodex(ctx)
	n.rememberCodex()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	scanAt := time.Time{}
	var hookHomes []string
	for {
		// Also scan right after the Claude scan took a newer process snapshot, so both share one walk of /proc.
		if time.Since(scanAt) >= 30*time.Second || hostproc.ProcSnapshotAfter(scanAt) {
			n.discoverCodex()
			scanAt = time.Now()
			n.pruneCodexHooks(scanAt)
		}
		cfg := n.codexInventory()
		activeHomes := slices.DeleteFunc(slices.Clone(cfg.Homes), func(h string) bool {
			return n.codexDirBlockedIn(h, nil) || n.codexTemporaryHome(h)
		})
		if !slices.Equal(hookHomes, activeHomes) {
			n.ensureCodexHooks(activeHomes)
			hookHomes = activeHomes
		}
		deadline := time.Now().Add(n.codexHomeListBudget())
		for _, home := range activeHomes {
			n.indexCodexHome(home, deadline)
		}
		activeServers := slices.DeleteFunc(slices.Clone(cfg.Servers), func(s proto.CodexServer) bool {
			return n.codexDirBlockedIn(s.Home, nil) || n.codexTemporaryHome(s.Home)
		})
		n.attachCodexServers(ctx, activeServers) // but not to the ones a runtime claims (codex_instance_claims.go)
		select {
		case <-ctx.Done():
			n.codices.mu.Lock()
			remotes := slices.Collect(maps.Values(n.codices.remotes))
			n.codices.mu.Unlock()
			for _, c := range remotes {
				c.close()
			}
			return
		case <-tick.C:
		case <-n.codices.reconnect:
			scanAt = time.Time{}
		}
	}
}

// registerRollouts registers the home index run's rollouts, with home resolved once for all of them.
func (n *Node) registerRollouts(home string, run *codexhome.ScanRun) {
	snap, ok := scanRolloutsSnapshot(home, nil, run)
	if !ok || snap == nil || len(snap.rollouts) == 0 {
		return
	}
	if r := n.codices; r != nil {
		r.mu.Lock()
		if len(r.threads) > 0 && r.rolloutSnaps[home] == snap {
			r.mu.Unlock()
			return
		}
		r.mu.Unlock()
	}
	canonical := canonicalCodexHome(home, n.home)
	// A rescan replaces the snapshot even when only the tail of one file
	// changed. The registry holds paths, not activity or metadata. Avoid
	// resolving the same directory policy for every unchanged mapping.
	pending := snap.rollouts
	if r := n.codices; r != nil {
		pending = nil
		r.mu.Lock()
		for _, f := range snap.rollouts {
			id := codexSourceID(canonical, f.id, r.config.LegacyHome)
			src, found := r.threads[id]
			if !found || src.home != canonical || src.thread != f.id || src.path != f.path {
				pending = append(pending, f)
			}
		}
		r.mu.Unlock()
	}
	for _, f := range pending {
		n.registerCanonicalCodex(canonical, f.id, f.path)
	}
	if r := n.codices; r != nil {
		r.mu.Lock()
		if r.rolloutSnaps == nil {
			r.rolloutSnaps = map[string]*rolloutSnapshot{}
		}
		r.rolloutSnaps[home] = snap
		r.mu.Unlock()
	}
}

// What holds a rollout open, as the read-only reason names it.
const (
	codexHolderAppServer = "app-server"
	codexHolderCLI       = "Codex"
)

// codexHeldIdle: a rollout held open by a process node cannot join, untouched this long, is history (#2425). A bridge
// that keeps stdio app-servers for months holds the threads they once loaded: they showed "Unread" all along.
const codexHeldIdle = 24 * time.Hour

// codexHeldWorkingStale: a held rollout with an open turn that has seen no new write or activity this long stops
// reporting StatusWorking so runaway timers do not climb for hours when an external CLI waits on a prompt or stalls.
const codexHeldWorkingStale = 20 * time.Minute

// heldRecently: the rollout at path was written within codexHeldIdle (its last line's time or its mtime, the later).
func heldRecently(m quickMeta, path string, pass *listFS) bool {
	st, err := pass.stat(path)
	return err == nil && codexhome.HeldRecently(st.ModTime(), m.activity, time.Now(), codexHeldIdle)
}

// heldTurnStalled reports whether a held rollout's open turn has gone without new writes or activity for at least
// codexHeldWorkingStale.
func heldTurnStalled(m quickMeta, path string, pass *listFS) bool {
	var at time.Time
	if st, err := pass.stat(path); err == nil {
		at = st.ModTime()
	}
	return codexhome.TurnStalled(at, m.turnActivityAt, m.contentAt, time.Now(), codexHeldWorkingStale)
}

// codexSharedReadOnlyReason explains why a rollout held by a shared --listen app-server could not be joined live.
func (n *Node) codexSharedReadOnlyReason(home, endpoint string) string {
	if endpoint == codexhome.ControlEndpoint(home) && codexdaemon.SocketGone(home, nil) != nil {
		return i18n.T(i18n.Default, "codex-history.shared_socket_gone")
	}
	diag := codexDiagNone
	var matched *codexRemote
	if n.codices != nil {
		n.codices.mu.Lock()
		diag = n.codices.remoteDiags[endpoint]
		for _, c := range n.codices.remotes {
			if c.spec.Endpoint == endpoint {
				matched = c
				break
			}
		}
		n.codices.mu.Unlock()
	}
	ready := false
	if matched != nil {
		matched.mu.Lock()
		ready = matched.ready
		matched.mu.Unlock()
	}
	switch diag {
	case codexDiagSocketGone:
		return i18n.T(i18n.Default, "codex-history.shared_socket_gone")
	case codexDiagHomeMismatch:
		return i18n.T(i18n.Default, "codex-history.shared_home_mismatch")
	case codexDiagEndpointInvalid:
		return i18n.T(i18n.Default, "codex-history.shared_endpoint_invalid")
	case codexDiagUnreachable, codexDiagHandshakeFailed:
		return i18n.T(i18n.Default, "codex-history.shared_unreachable")
	}
	if ready {
		return i18n.T(i18n.Default, "codex-history.shared_not_loaded")
	}
	if _, _, err := codexdaemon.ValidateEndpoint(endpoint); err != nil {
		return i18n.T(i18n.Default, "codex-history.shared_endpoint_invalid")
	}
	return i18n.T(i18n.Default, "codex-history.shared_unreachable")
}

// rolloutRound is what one list rebuild looked up of the homes that keep threads as Codex does, and the ones it could
// not read. Codex and TRAE share it.
type rolloutRound struct {
	fs    *listFS
	index *codexhome.HomeIndex
	logf  func(string, ...any)
	// unavailableHomes is the home whose index or filesystem reads were unavailable, and why.
	unavailableHomes map[string]string
	// refreshingHomes are homes where a rollout lookup may have used a completed snapshot.
	refreshingHomes map[string]bool
	// rolloutSnapshots are completed rollouts pinned during a home index scan or cache contention.
	rolloutSnapshots map[string]*rolloutSnapshot
	// paginated is codexPaginatedThreads by home; each call globs and stats the home's App databases (#5970).
	paginated map[string]map[string]appdb.Thread
	// looks is the missLook by home that rolloutPathIn checks each thread with no rollout against.
	looks map[string]*missLook
	// titles pins the published title snapshot for each home used by this rebuild.
	titles map[string]*codexhistory.TitleSnapshot
}

// codexRound is what one list rebuild knows of Codex alone: its App, history and writer locks, the archives, and the
// rows it could not read.
type codexRound struct {
	rollouts *rolloutRound
	writers  *codexhome.WriterSnapshot
	// unavailable marks rows whose Codex filesystem was unavailable on this rebuild.
	unavailable map[string]bool
	// coverage tells which homes the list still covers.
	coverage *codexhome.ListCoverage
	// liveRows are healthy live Codex pane rows observed this rebuild, for stall fallback.
	liveRows     map[string]proto.Session
	desktop      map[string]bool   // Codex home → codexDesktopBusAvailable
	desktopQueue map[string]string // Codex home → queue CLI, including a missing route
	desktopRun   map[string]bool   // Codex home → desktop App process or bus running
	// apps is loadCodexAppState by Codex home: an ask per row globbed the home 1,100 times a second with 550 rows.
	apps map[string]*codexAppState
	// checkedRolloutPaths records homes checked before following an already known rollout path.
	checkedRolloutPaths map[string]bool
	writerLockDirs      map[string]writerLockDirEntry
	historyTurns        map[string]map[string]string
	// writerLocks memoizes codexWriterLockHeldIn per (home, thread) so lock files are probed at most once.
	writerLocks map[codexWriterLockKey]bool
	// archivedDB caches archived-id maps per home, avoiding per-row global DB locks.
	archivedDB       map[string][2]map[string]bool
	questionArchives codexask.ArchiveCheck
	// codexBlocked memoizes codexBlockedIn(id, round) within one rebuild.
	codexBlocked map[string]bool
}

func (p *codexRound) rolloutFacts() *rolloutRound {
	if p == nil {
		return nil
	}
	return p.rollouts
}

func (p *rolloutRound) files() *listFS {
	if p == nil {
		return nil
	}
	return p.fs
}

// readHomesOf has the rebuild read homes through n's index, when n keeps one.
func (p *rolloutRound) readHomesOf(n *Node) {
	if p != nil && n.codices != nil {
		p.index = n.codices.index
		p.logf = n.logf
	}
}

// markRowUnavailable notes that row id is what the node last knew of it: its home could not be read in this rebuild.
func (p *codexRound) markRowUnavailable(id string) {
	if p == nil {
		return
	}
	p.unavailable[id] = true
}

func (p *codexRound) rowUnavailable(id string) bool { return p != nil && p.unavailable[id] }

// keepLiveRow keeps a pane's row for a later rebuild that cannot read its home.
func (p *codexRound) keepLiveRow(row proto.Session) {
	if p == nil || p.unavailable[row.SessionID] {
		return
	}
	// A pane's app-server overlay belongs to the current connection only.
	if caps := row.Capabilities; caps != nil && caps.QueueSendNow != nil && *caps.QueueSendNow {
		row.Queued = nil
	}
	p.liveRows[row.SessionID] = row
}

// missingHomes counts the homes whose threads the list lacks.
func (p *codexRound) missingHomes() int { return p.coverage.Missing(p.rollouts.unavailableHomes) }

// unsettled says something of Codex in the rebuild came from an earlier reading, or from none.
func (p *codexRound) unsettled() bool {
	return len(p.rollouts.refreshingHomes)+len(p.unavailable)+len(p.rollouts.unavailableHomes) > 0
}

type codexWriterLockKey struct {
	home   string
	thread string
}

type writerLockDirEntry struct {
	names map[string]bool
	ok    bool
}

func (p *codexRound) writerLockNames(home string) (map[string]bool, bool) {
	if p == nil || home == "" {
		return nil, false
	}
	if entry, seen := p.writerLockDirs[home]; seen {
		return entry.names, entry.ok
	}
	lockDir := filepath.Join(home, "thread-writer-locks")
	names, err := p.rolloutFacts().files().dirNames(lockDir)
	switch {
	case err == nil:
		set := make(map[string]bool, len(names))
		for _, name := range names {
			set[name] = true
		}
		p.writerLockDirs[home] = writerLockDirEntry{names: set, ok: true}
		return set, true
	case errors.Is(err, os.ErrNotExist):
		// A missing lock directory means no lock files exist in this pass.
		p.writerLockDirs[home] = writerLockDirEntry{ok: true}
		return nil, true
	default:
		// Permission or I/O error: fall back to direct os.Open probes (which fail closed as held).
		p.writerLockDirs[home] = writerLockDirEntry{ok: false}
		return nil, false
	}
}

func (p *codexRound) archivedInDB(home, thread string) bool {
	if home == "" || thread == "" {
		return false
	}
	if p == nil {
		return cachedCodexArchivedInDB(home, thread)
	}
	maps, seen := p.archivedDB[home]
	if !seen {
		maps = cachedCodexArchivedInDBMaps(home)
		if p.archivedDB == nil {
			p.archivedDB = make(map[string][2]map[string]bool)
		}
		p.archivedDB[home] = maps
	}
	return maps[0][thread] || maps[1][thread]
}

func (p *rolloutRound) markHomeUnavailable(home string, failure codexhome.HomeFailure) {
	if p == nil || home == "" || p.homeUnavailable(home) {
		return
	}
	p.unavailableHomes[home] = failure.Reason()
	logCodexHomeUnavailable(p.logf, p.index, home, failure)
}

func (p *rolloutRound) homeUnavailable(home string) bool {
	if p == nil || home == "" {
		return false
	}
	_, unavailable := p.unavailableHomes[home]
	return unavailable
}

func (p *rolloutRound) useRolloutRefresh(home string, refresh *rolloutRefresh) codexhome.HomeFailure {
	if p == nil || refresh == nil {
		return codexhome.NewHomeFailure(codexhome.ReasonCacheBusy)
	}
	previousRows := -1
	if refresh.previous != nil {
		previousRows = len(refresh.previous.rollouts)
	}
	if failure := p.index.RolloutSnapshotFailure(home, refresh.started, previousRows, refresh.indexRun); failure.Reason() != "" {
		return failure
	}
	p.markRefreshingRollouts(home, refresh.titles)
	return codexhome.HomeFailure{}
}

func (p *rolloutRound) pinRolloutSnapshot(home string, snapshot *rolloutSnapshot, titles *codexhistory.TitleSnapshot) {
	p.rolloutSnapshots[home] = snapshot
	p.markRefreshingRollouts(home, titles)
}

func (p *rolloutRound) markRefreshingRollouts(home string, titles *codexhistory.TitleSnapshot) {
	p.refreshingHomes[home] = true
	if _, ok := p.titles[home]; !ok {
		p.titles[home] = titles
	}
}

func (p *rolloutRound) refreshingRollouts(home string) bool {
	return p != nil && p.refreshingHomes[home]
}

// rolloutReadReady checks list readers that already have a rollout path and can skip the index lookup.
func (p *codexRound) rolloutReadReady(home string) bool {
	if p == nil {
		return true
	}
	if p.rolloutFacts().homeUnavailable(home) {
		return false
	}
	if p.checkedRolloutPaths[home] {
		return true
	}
	locked, snapshot := rolloutCacheFor(home).tryLockRolloutCache(home, p.rolloutFacts(), "rolloutReadReady")
	if locked != nil {
		locked.unlock()
	} else if snapshot == nil {
		return false
	}
	p.checkedRolloutPaths[home] = true
	return true
}

func (p *codexRound) desktopBusAvailable(home string) bool {
	if p == nil {
		return codexdesktop.CodexDesktopBusAvailable(home)
	}
	up, ok := p.desktop[home]
	if !ok {
		up = codexdesktop.CodexDesktopBusAvailable(home)
		p.desktop[home] = up
	}
	return up
}

func (p *codexRound) desktopQueueCLI(home string) string {
	if p == nil {
		return codexdesktop.CodexDesktopQueueCLI(home)
	}
	if cli, ok := p.desktopQueue[home]; ok {
		return cli
	}
	cli := codexdesktop.CodexDesktopQueueCLI(home)
	p.desktopQueue[home] = cli
	return cli
}

func (p *codexRound) desktopQueueAvailable(src codexSource) bool {
	cli := p.desktopQueueCLI(src.home)
	if runtime.GOOS == "windows" {
		// The pass already checked the profile and GUI once for this home.
		return cli != "" && rolloutUUID(src.thread)
	}
	canonical := func(home, user string) string { return canonicalCodexHomeIn(home, user, p.rolloutFacts().files()) }
	return cli != "" && (codexdesktop.QueueCanOpen(cli, src.home, canonical) || codexdesktop.CodexQueueDesktopWriter(context.Background(), "", toCdxSource(src)))
}

func (p *codexRound) desktopAvailable(home string) bool {
	if p.desktopBusAvailable(home) {
		return true
	}
	return p.desktopQueueCLI(home) != ""
}

// desktopRunning reports whether the Codex App bus is live or discoverCodex saw a desktop App process for home.
func (p *codexRound) desktopRunning(n *Node, home string) bool {
	if p.desktopAvailable(home) {
		return true
	}
	if n == nil || n.codices == nil {
		return false
	}
	if p != nil {
		if run, ok := p.desktopRun[home]; ok {
			return run
		}
	}
	canon := canonicalCodexHomeIn(home, n.home, p.rolloutFacts().files())
	n.codices.mu.Lock()
	run := n.codices.desktopHomes[canon]
	n.codices.mu.Unlock()
	if p != nil {
		p.desktopRun[home] = run
	}
	return run
}

func (p *codexRound) historyLastTurns(home string) map[string]string {
	if p == nil {
		return codexHistoryLastTurnsIn(home, nil)
	}
	if p.rolloutFacts().homeUnavailable(home) {
		return nil
	}
	if p.historyTurns == nil {
		p.historyTurns = map[string]map[string]string{}
	}
	if m, ok := p.historyTurns[home]; ok {
		return m
	}
	var m map[string]string
	if p.rolloutFacts().refreshingRollouts(home) {
		m = codexHistoryLastTurnsCache.Cached(home)
	} else {
		m = codexHistoryLastTurnsIn(home, p.rolloutFacts().files())
	}
	p.historyTurns[home] = m
	return m
}

// appState is loadCodexAppState with each home's state looked up once per pass.
func (p *codexRound) appState(home string) *codexAppState {
	if p == nil {
		return loadCodexAppState(home)
	}
	if p.rolloutFacts().homeUnavailable(home) {
		return nil
	}
	app, ok := p.apps[home]
	if !ok {
		if p.rolloutFacts().refreshingRollouts(home) {
			if cached, ok := codexAppStates.Load(home); ok {
				app = cached.(codexAppStateCache).state
			}
		} else {
			app = loadCodexAppState(home)
		}
		p.apps[home] = app
	}
	return app
}

func (p *rolloutRound) appThreads(home string) map[string]appdb.Thread {
	if p.refreshingRollouts(home) {
		return appdb.StateRows.Snapshot(home)
	}
	return codexAppThreads(home)
}

// missLook is newMissLookIn with each home's look taken once per pass, and again once it is a second old or a listing of
// every directory began after it (keepMiss keeps nothing for such a look): a long pass, the first after the node
// starts, still keeps the misses it finds.
func (p *rolloutRound) missLook(home string) *missLook {
	if p == nil {
		return newMissLookIn(home, nil, false)
	}
	if p.homeUnavailable(home) {
		return nil
	}
	look := p.looks[home]
	relisted := false
	if look != nil && time.Since(look.at) <= time.Second {
		var ok bool
		relisted, ok = relistedSinceIn(home, look.at, p)
		if !ok {
			return nil
		}
	}
	if look == nil || time.Since(look.at) > time.Second || relisted {
		look = newMissLookIn(home, p, look != nil)
		p.looks[home] = look
	}
	return look
}

// paginatedThreadOf is codexPaginatedThreadOf with each home's paginated threads looked up once per pass.
func (p *rolloutRound) paginatedThreadOf(src codexSource) (appdb.Thread, bool) {
	if p == nil {
		return codexPaginatedThreadOf(src)
	}
	threads, ok := p.paginated[src.home]
	if !ok {
		if p.refreshingRollouts(src.home) {
			threads = cachedCodexPaginatedThreads(src.home)
		} else {
			threads = codexPaginatedThreads(src.home)
		}
		p.paginated[src.home] = threads
	}
	t, ok := threads[src.thread]
	return t, ok
}

func (n *Node) lastCodexRow(id string) (proto.Session, bool) {
	if n.codices == nil {
		return proto.Session{}, false
	}
	n.codices.mu.Lock()
	row, ok := n.codices.lastRows[id]
	n.codices.mu.Unlock()
	return row, ok
}

func (n *Node) lastCodexPaneRow(id string) (proto.Session, bool) {
	if n.codices == nil {
		return proto.Session{}, false
	}
	n.codices.mu.Lock()
	row, ok := n.codices.lastPaneRows[id]
	n.codices.mu.Unlock()
	return row, ok
}

func (n *Node) saveLiveCodexPaneRows(rows []proto.Session, agents map[string]host.Agent, pass *listRound) {
	if n.codices == nil {
		return
	}
	var next map[string]proto.Session
	n.codices.mu.Lock()
	prev := n.codices.lastPaneRows
	for i := range rows {
		s := &rows[i]
		a, live := agents[s.SessionID]
		if !live || s.Agent != "codex" || s.PaneID == "" || s.PaneID != a.PaneID {
			continue
		}
		if pass.codexFacts().rowUnavailable(s.SessionID) {
			if p, ok := prev[s.SessionID]; ok && p.PaneID == a.PaneID {
				if next == nil {
					next = make(map[string]proto.Session, len(prev))
				}
				next[s.SessionID] = p
			}
			continue
		}
		if next == nil {
			next = make(map[string]proto.Session, max(len(prev), 1))
		}
		next[s.SessionID] = *s
	}
	n.codices.lastPaneRows = next
	n.codices.mu.Unlock()
}

func (n *Node) codexSessions(seen map[string]bool) []proto.Session {
	pass := newListRound()
	out := n.codexSessionsIn(seen, pass)
	n.linkCodexSidesIn(out, pass.rolloutFacts())
	return out
}

// codexSessionsIn lists the Codex threads as offline rows, looking up through pass (nil: each time).
func (n *Node) codexSessionsIn(seen map[string]bool, pass *listRound) []proto.Session {
	if n.codices == nil {
		return nil
	}
	if pass == nil {
		pass = newListRound()
	}
	cdx := pass.codex
	cdx.rolloutFacts().readHomesOf(n)
	n.codices.mu.Lock()
	n.codices.listSeq++
	seq := n.codices.listSeq
	n.codices.mu.Unlock()
	cfg := n.codexInventory()
	cdx.questionArchives = n.codices.archiveWatch.Begin(time.Now(), n.pendingIxSessions.Load())
	deadline := time.Now().Add(n.codexHomeListBudget())
	for _, home := range cfg.Homes {
		if n.codexDirBlockedIn(home, pass.files()) {
			continue
		}
		if ok, absent, failure := n.codexListHomeStatus(home, deadline, cdx.rolloutFacts()); !ok {
			cdx.rolloutFacts().markHomeUnavailable(home, failure)
		} else if !absent && cdx.questionArchives.Watching() && !cdx.rolloutFacts().refreshingRollouts(home) {
			cdx.questionArchives.Database(seen, func() map[string]time.Time {
				if a, ok := appdb.StateRows.Extra(home).(*codexdesktop.QuestionArchives); ok && a != nil {
					return a.Current(home == cfg.LegacyHome)
				}
				return nil
			}())
		}
	}
	n.codices.mu.Lock()
	previous := n.codices.lastRows
	sources := make(map[string]codexSource, len(n.codices.threads))
	writers := n.codices.writers
	cdx.coverage = codexhome.NewListCoverage(cfg.Homes, n.codices.listedHomes, n.codices.liveHomeProcs,
		writers.Observed() && (cfg.Discovery == nil || *cfg.Discovery))
	for k, v := range n.codices.threads {
		sources[k] = v
		cdx.coverage.Thread(v.home)
	}
	for _, c := range n.codices.remotes {
		cdx.coverage.Activate(c.spec.Home)
	}
	cdx.writers = &writers
	liveRollouts := maps.Clone(n.codices.liveRollouts)
	liveEndpoints := maps.Clone(n.codices.liveEndpoints)
	n.codices.mu.Unlock()
	out := make([]proto.Session, 0, len(previous)+4)
	projects := map[string]string{}
	// Threads a runtime's session names (runtimecodex.go). own: those listed as their own row all the same, because
	// another program has them now. adopted: subagent rows whose parent or root thread a session names, by their
	// place in out: they hang off that session unless the thread's own row is listed.
	own := map[string]bool{}
	type adoption struct {
		row          int
		parent, root string
	}
	var adopted []adoption
	desktopAsks := map[string]codexSource{}
	nativeQueues := map[string]map[string][]string{}
	nativeQueueIDs := map[string]map[string][]string{}
	nativeQueueHasDB := map[string]bool{}
	nativeQueueRead := map[string]bool{}
	emitUnavailable := func(id string, src codexSource) {
		last, ok := previous[id]
		if _, t, err := n.codexOwner(id); err == nil {
			// A live app-server owns the thread, and what it says holds while the home cannot be read in this pass
			// (#26964): an archived thread does not come back from the last listing, and one with no rollout yet,
			// which needs nothing from disk, is listed from its owner (unavailableCodexRow) even with no last row.
			if t.archived {
				cdx.questionArchives.Confirm(id, t.archivedAt)
				return
			}
			if !ok && src.path == "" && !n.isAssistantSessionIn(id, pass) && !n.ownedAssistantSource(src.thread) {
				last, ok = proto.Session{SessionID: id, Agent: "codex", AgentName: filepath.Base(src.home), SourceThreadID: src.thread}, true
			}
		}
		if ok && !seen[id] && !pass.runtimeOf(src.thread).live &&
			(!n.listPolicy.Filtered(n.home, "codex", src.path) || n.listPolicy.KeepHas(id)) {
			seen[id] = true
			if last.Status == proto.StatusOffline && cdx.coverage.Carries(src.home, cdx.rollouts.unavailableHomes[src.home]) {
				out = append(out, last) // nothing runs in the home: its last row still holds
				return
			}
			cdx.coverage.Activate(src.home)
			row := n.unavailableCodexRow(last)
			row.Title = codexhome.RowTitle(row.Title, row.Cwd) // empty only on a row from the owner alone
			out = append(out, row)
			cdx.markRowUnavailable(id)
		}
	}
	suppressed := map[string]bool{}
	type runtimePlanSource struct {
		id  string
		src codexSource
	}
	runtimePlans := map[string]runtimePlanSource{}
	noteRuntimePlan := func(session, id string, src codexSource) {
		if pass.runtimeRows[session] == nil {
			return
		}
		if _, duplicate := runtimePlans[session]; duplicate {
			id = ""
		}
		runtimePlans[session] = runtimePlanSource{id, src}
	}
	for id, src := range sources {
		if n.codexDirBlockedIn(src.home, pass.files()) {
			continue
		}
		if cdx.rolloutFacts().homeUnavailable(src.home) {
			emitUnavailable(id, src)
			continue // decorating it from the filesystem would wait on the same home
		}
		if seen[id] {
			suppressed[id] = true
			continue
		}
		// Guardian approval-review threads are never listed as agents (#5486, #8191).
		// codexThreadOriginIn always uses the App DB row when present, so skipping known DB guardians
		// before listedCodexSource/isAssistantSessionIn avoids per-row filesystem and assistant checks.
		claim := pass.runtimeOf(src.thread)
		if !claim.live {
			if t, ok := codexAppThreadOfIn(src, cdx.rolloutFacts()); ok && codexdesktop.AppRowOrigin(t).Guardian() {
				continue
			}
		}
		observation := n.codexHook(id)
		src, visible := n.listedCodexSource(id, src, cdx)
		if cdx.rolloutFacts().homeUnavailable(src.home) {
			emitUnavailable(id, src)
			continue
		}
		observed := src.path == "" && observation.fresh() && observation.status != "" && !n.codexSourceArchived(id, src, cdx)
		if !visible && !observed || n.isAssistantSessionIn(id, pass) || n.ownedAssistantSource(src.thread) {
			continue
		}
		// A runtime's session is this thread: the conversation is listed once, as that session. While the session
		// runs, always; once it does not, unless another program has the thread (elsewhere, below).
		if claim.live {
			noteRuntimePlan(claim.session, id, src)
			suppressed[id] = true
			continue
		}
		elsewhere := false
		desktopViewOnly := false
		ownerAmbiguous := false
		if n.programRun(id, src, cdx) {
			continue
		}
		origin := codexThreadOriginIn(src, cdx)
		if origin.Guardian() { // an approval review of a tool call, not an Agent (#5486), its rollout gone too (#8191)
			continue
		}
		// A thread_spawn child of an assistant conversation works in its parent's Space directory. Allow that
		// verified child through the assistant-dir exclusion so the manager can fold it under the conversation and
		// count its work; unrelated assistant-directory threads stay hidden (#29846).
		allowAssistantChild := origin.Sub() && (n.assistantCodexParent(src.home, origin.Parent(), pass) ||
			origin.Root() != "" && origin.Root() != origin.Parent() && n.assistantCodexParent(src.home, origin.Root(), pass))
		if n.listPolicy.Filtered(n.home, "codex", src.path) && !n.listPolicy.KeepHas(id) { // another platform's runs (agentfilters.go)
			continue
		}
		s := proto.Session{SessionID: id, Agent: "codex", SourceKind: "codex_history", SourceThreadID: src.thread, Status: proto.StatusOffline,
			Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "仅查看：未发现可共享的 app-server 入口，请在电脑上打开会话"}
		var m quickMeta
		readPath := src.path
		if p := n.codexAppHistoryPath(src, cdx.rolloutFacts()); p != "" {
			readPath = p
		}
		if readPath != "" {
			var st os.FileInfo
			var err error
			if readPath == src.path && liveRollouts[id] == "" {
				st, err = pass.files().archiveStat(readPath)
			} else {
				st, err = pass.files().stat(readPath)
			}
			if err == nil {
				m = n.meta(readPath, st)
				if !n.codexAgentEligible(id, src.path, m.cwd, n.listPolicy.KeepSnapshot(), allowAssistantChild) {
					continue
				}
				s.Cwd, s.Model, s.LastText, s.UpdatedAt, s.Rev = m.cwd, m.model, snippet(m.lastText), lastUsed(m, st), st.Size()
				if m.codex && m.lastText != "" {
					s.Asks, s.AsksRead = m.asks, true
				}
				s.AgentSurface = m.surface
				s.Effort = m.effort
				m.turnErr.set(&s)
				setContext(&s, m)
				s.Goal, s.Plan = m.goal, m.plan
				title, ok := threadTitleIn(src.home, src.thread, cdx.rolloutFacts())
				if !ok {
					emitUnavailable(id, src)
					continue
				}
				s.Title = title
				untitled(&s, m)
			}
			if readPath != src.path && !s.UpdatedAt.IsZero() {
				// Persona's copy of an App chat's history is written when its transcript is read, never by the list: the
				// App's database says when the chat last changed, or a chat in use there reads quiet here (#25286).
				t, ok := cdx.rolloutFacts().paginatedThreadOf(src)
				if !ok {
					t, ok = codexAppThreadOfIn(withoutGoneRollout(src, pass.files()), cdx.rolloutFacts())
				}
				if ok && t.Updated().After(s.UpdatedAt) {
					s.UpdatedAt = t.Updated()
				}
			}
		} else if t, ok := codexAppThreadOfIn(src, cdx.rolloutFacts()); ok {
			// A Codex App chat whose rollout is gone: its row in the App's database (codex_appdb.go).
			if !n.codexAgentEligible(id, src.path, t.Cwd, n.listPolicy.KeepSnapshot(), allowAssistantChild) {
				continue
			}
			s.Cwd, s.Title, s.UpdatedAt, s.Rev = t.Cwd, t.Title, t.Updated(), t.UpdatedAtMs
		}
		s.AgentName = filepath.Base(src.home)
		if holder := liveRollouts[id]; holder != "" && heldRecently(m, src.path, pass.files()) {
			// A stdio app-server (the Codex desktop App's own) has no way in, but the rollout it holds open says
			// whether a turn runs; unknown put a desktop task at work under the app's quiet spaces.
			// Bound open-turn Working by inactivity so a stalled or prompt-blocked external CLI does not climb forever.
			s.Status = proto.StatusUnknown
			stalled := false
			if m.turnOpen {
				if heldTurnStalled(m, src.path, pass.files()) {
					stalled = true
				} else {
					s.Status = proto.StatusWorking
				}
			} else if m.turnClosed {
				s.Status = proto.StatusDone // as a loaded idle thread on an app-server (codex_remote.go)
			}
			if ep := liveEndpoints[id]; ep != "" {
				s.ReadOnlyReason = n.codexSharedReadOnlyReason(src.home, ep)
			} else if stalled {
				s.ReadOnlyReason = i18n.T(i18n.Default, "codex-history.stalled_turn", i18n.Args{"holder": holder})
			} else {
				s.ReadOnlyReason = holder + " 正在运行，但未提供共享入口；只能同步本地历史"
			}
		} else if m.turnOpen && !m.turnClosed && !m.turnActivityAt.IsZero() && time.Since(m.turnActivityAt) < codexFreshWorking && time.Since(m.turnActivityAt) >= -5*time.Minute {
			// liveRollouts refreshes every 30s; when a rollout is actively writing an open turn between scans or on
			// hosts where lsof misses it, keep StatusWorking instead of misreporting it as stopped (#12389).
			s.Status = proto.StatusWorking
		}
		observation.apply(&s, m)
		if c, t, err := n.codexOwner(id); err == nil {
			t.checklist.Apply(&s, m.codexPlanAt)
			elsewhere = true
			exitedIdle := n.codexExitedIdle(id, t)
			status := t.status
			if exitedIdle {
				status = proto.StatusOffline
			}
			s.SourceKind, s.SourceInstanceID, s.Status, s.Attached = "codex_app_server", c.spec.ID, status, t.joined
			s.Capabilities.QueueEdit, s.Capabilities.QueueSendNow = ownerQueueControls(c, t)
			if !*s.Capabilities.QueueSendNow && c.wire != nil && t.parent == "" && t.turn == "" && t.ended == "" && t.status != proto.StatusWorking && t.status != proto.StatusBlocked && n.codexDesktopQueuePausedIn(src, cdx) {
				s.Capabilities.QueueSendNow = proto.Bool(true)
			}
			if t.failure != "" { // turn/completed said it failed: before the rollout read has it
				reported(t.failure, t.failureKind, m.turnErr).set(&s)
			}
			if c.spec.Name != "" {
				s.AgentName = c.spec.Name
			}
			s.IsSubagent = t.parent != ""
			if rolloutUUID(t.parent) {
				s.ParentThreadID = t.parent
			} else {
				s.ParentThreadID = readCodexOriginIn(src.path, cdx).Parent()
			}
			if t.title != "" {
				s.Title = t.title
			}
			if t.cwd != "" {
				s.Cwd = t.cwd
			}
			if t.model != "" {
				s.Model = t.model
			}
			if cOwner, tOwner, driven := n.codexEffortThread(id); driven {
				s.Model = n.codexModelNow(id, cOwner, tOwner, s.Model)
				s.Capabilities.Model = proto.Bool(true)
			}
			s.Capabilities.Send, s.Capabilities.Attach = t.parent == "", t.parent == ""
			s.Capabilities.Approve, s.Capabilities.Interrupt = t.joined, t.turn != "" && t.parent == ""
			if (t.status == proto.StatusWorking || t.status == proto.StatusBlocked) && t.externalTurn {
				s.SetExternalTurn(true)
			}
			s.ReadOnlyReason = ""
			if t.parent != "" {
				s.ReadOnlyReason = "仅查看：这个子 Agent 由父 Agent 驱动"
			}
			if src.path == "" {
				s.ReadOnlyReason = "此会话尚未生成本地历史，实时接入后可查看新输出"
			}
			n.codexEffortRow(id, &s.Efforts, &s.Effort, m) // codex_effort.go
			n.codexSpeedRow(&s)
			n.codexRewindRow(id, &s)
			if !exitedIdle && s.Suggestion == "" && (s.Status == proto.StatusDone || s.Status == proto.StatusIdle) && t.failure == "" && !t.interrupted && t.parent == "" {
				s.Suggestion = n.listPolicy.Suggestions().Text(id)
				if s.Suggestion == "" && n.listPolicy.Suggestions().Pending(id) {
					s.SetNativeSuggestionPending(true)
				}
			}
		} else if err != errCodexNoOwner {
			ownerAmbiguous = true
			if err == errCodexMultipleOwners {
				if summary, ok := n.codexLoadedSummary(id); ok {
					if summary.status != "" && summary.status != proto.StatusOffline {
						s.Status = summary.status
					}
					if summary.title != "" {
						s.Title = summary.title
					}
					if summary.cwd != "" {
						s.Cwd = summary.cwd
					}
					if summary.model != "" {
						s.Model = summary.model
					}
					s.IsSubagent = summary.parent != ""
					if rolloutUUID(summary.parent) && s.ParentThreadID == "" {
						s.ParentThreadID = summary.parent
					}
					if (summary.status == proto.StatusWorking || summary.status == proto.StatusBlocked) && summary.externalTurn {
						s.SetExternalTurn(true)
					}
				}
			}
			s.ReadOnlyReason = err.Error()
		} else if codexDesktopChatIn(src, cdx) {
			// Retain App identity and grouping when an update removes its bus, including database-only chats.
			s.AgentName, s.AgentSurface = "Codex App", transcript.SurfaceDesktop
			s.Capabilities.QueueEdit, s.Capabilities.QueueSendNow = proto.Bool(false), proto.Bool(false)
			busUp := cdx.desktopBusAvailable(src.home)
			queueUp := !busUp && cdx.desktopQueueAvailable(src)
			paused := queueUp && n.codexDesktopQueuePausedIn(src, cdx)
			s.Capabilities.Send = busUp || (queueUp && !paused)
			elsewhere, desktopViewOnly = s.Capabilities.Send, !s.Capabilities.Send
			if paused {
				s.ReadOnlyReason = i18n.T(i18n.Default, codexDesktopQueuePausedKey)
			} else {
				s.ReadOnlyReason = i18n.T(i18n.Default, codexDesktopUnavailableKey)
			}
			n.placeCodexDesktopIn(&s, src, src.thread, false, cdx)
			if !busUp {
				// Interrupting a running turn requires the legacy follower bus; native queue delivery only enqueues messages.
				s.Capabilities.Interrupt = false
			}
			if s.Capabilities.Send {
				s.Capabilities.AnswerQuestions = true
				s.ReadOnlyReason = ""
				if busUp {
					n.codexDesktopEffortRowIn(&s, src, m, cdx)
				} else if s.Model == "" {
					if app := cdx.rolloutFacts().appThreads(src.home)[src.thread]; app.Model != "" {
						s.Model = app.Model
						if s.Effort == "" {
							s.Effort = app.Effort
						}
					}
				}

			}
		} else if origin.Desktop() { // a subagent whose rollout is gone too: its database row (#8191)
			if origin.Parent() != "" {
				s.AgentName, s.ParentThreadID, s.AgentSurface = "Codex App", origin.Parent(), transcript.SurfaceDesktop
				s.ReadOnlyReason = "仅查看：这个子 Agent 由父 Agent 驱动"
				n.placeCodexDesktopIn(&s, src, origin.Parent(), true, cdx)
			}
		} else if origin.CLI() {
			s.AgentName, s.AgentSurface = "Codex CLI", transcript.SurfaceCLI
		} else if transcript.CodexSurface(origin.Originator()) == transcript.SurfaceT3Code {
			s.AgentName, s.AgentSurface = "T3 Code", transcript.SurfaceT3Code
		}
		if !nativeQueueRead[src.home] {
			if !cdx.rolloutFacts().refreshingRollouts(src.home) {
				if texts, cids, hasDB, err := codexNativeQueueItemsIn(src.home, pass.files()); err == nil {
					nativeQueues[src.home] = texts
					nativeQueueIDs[src.home] = cids
					nativeQueueHasDB[src.home] = hasDB
				}
			}
			nativeQueueRead[src.home] = true
		}
		if queues := nativeQueues[src.home]; queues != nil {
			s.Queued = queues[src.thread]
			if nativeQueueHasDB[src.home] {
				n.observeCodexQueueSnapshot(id, src.home, src.thread, nativeQueueIDs[src.home][src.thread], codexqueue.SourceSQLite, true)
			}
		} else if last, ok := previous[id]; ok {
			// A transient database failure is not evidence that Codex consumed input.
			s.Queued = last.Queued
		}
		if withdrawn := n.withdrawnQueuedIDs(id); len(withdrawn) > 0 {
			s.SetWithdrawnQueuedIDs(withdrawn)
		}
		if claim.session != "" {
			if !elsewhere {
				noteRuntimePlan(claim.session, id, src)
				suppressed[id] = true
				continue // nothing else has the thread: the runtime's session, though not running, is the conversation
			}
			own[src.thread] = true
		}
		n.decorateCodexSessionIn(&s, src, cfg.LegacyHome, projects, cdx)
		if s.IsSubagent && len(pass.runtimes) > 0 {
			if root := origin.Root(); pass.runtimeOf(s.ParentThreadID).session != "" || pass.runtimeOf(root).session != "" {
				adopted = append(adopted, adoption{len(out), s.ParentThreadID, root})
			}
		}
		if s.SourceKind == "codex_history" && !s.Capabilities.Send && !s.IsSubagent && !n.codexBlockedIn(id, cdx) && !ownerAmbiguous {
			// A shared stamp corroborated by the App sidebar uses the same takeover safeguards.
			if origin.OfApp() || desktopViewOnly && origin.SharedStamp() && cdx.appState(src.home).listed(src.thread) {
				liveWriter := liveRollouts[id] != "" || s.Status == proto.StatusWorking || n.codexRemoteConnecting(src.home)
				if !liveWriter && !cdx.desktopAvailable(src.home) {
					resumable := n.codexResumableIn(context.Background(), id, pass)
					if resumable {
						s.Capabilities.Terminal = true
						s.Capabilities.StopCause = n.codexHistoryStopCause(id, src, m, true)
					}
					if takeover := n.codexTakeoverRowIn(id, src, m, false, cdx); takeover != nil {
						s.Capabilities.Takeover = takeover
						if takeover.CanResume || resumable {
							s.ReadOnlyReason = i18n.T(i18n.Default, codexDesktopRecoverableKey)
						} else {
							s.ReadOnlyReason = i18n.T(i18n.Default, codexDesktopContinueOnlyKey)
						}
					} else if resumable {
						s.ReadOnlyReason = i18n.T(i18n.Default, codexDesktopRecoverableKey)
					}
				}
			} else if !desktopViewOnly {
				if s.Status == proto.StatusOffline && n.codexResumableIn(context.Background(), id, pass) {
					// Nothing has it open: a stopped agent, read-only like any (stopped.go, #4754); its terminal page's Resume
					// brings it back in a new tab (session.start, codex_resume.go).
					s.Capabilities.Terminal = true
					s.ReadOnlyReason = stoppedReason
					s.Capabilities.StopCause = n.stopCause(id)
				}
				if !cdx.rolloutFacts().homeUnavailable(src.home) {
					s.Capabilities.Takeover = n.codexTakeoverRowIn(id, src, m, liveRollouts[id] != "" || s.Status == proto.StatusWorking, cdx)
				}
			}
		}
		if cdx.rolloutFacts().homeUnavailable(src.home) {
			emitUnavailable(id, src)
			continue
		}
		if n.codexBlockedIn(id, cdx) {
			markCodexConflict(&s)
		}
		s.Title = codexhome.RowTitle(s.Title, s.Cwd)
		// The rollout belongs to the thread across writer transitions. Approval
		// authority still belongs to the joined runtime and is independent.
		exitedOffline := n.codices != nil && n.codices.exits.IsExited(id) && s.Status == proto.StatusOffline
		if !ownerAmbiguous && !exitedOffline && !s.IsSubagent && s.ParentThreadID == "" && s.SourceKind != "identity_conflict" &&
			time.Since(s.UpdatedAt) < codexask.AskMaxAge && (s.SourceKind == "codex_app_server" && s.Capabilities.Send || codexDesktopChatIn(src, cdx)) {
			desktopAsks[id] = src
			s.Capabilities.AnswerQuestions = s.Capabilities.Send
		}
		seen[id] = true
		out = append(out, s)
	}
	for session, source := range runtimePlans {
		if source.id != "" {
			n.runtimeCodexChecklist(pass.runtimeRows[session], source.id, source.src, cdx.rolloutFacts())
		}
	}
	// A subagent of a thread a runtime's session is (codex_thread): that session is its parent and its root, in place
	// of the thread's own row, which is not listed.
	for _, a := range adopted {
		if c := pass.runtimeOf(a.parent); c.session != "" && !own[a.parent] {
			out[a.row].ParentSessionID = c.session
		}
		if c := pass.runtimeOf(a.root); c.session != "" && !own[a.root] {
			out[a.row].RootSessionID = c.session
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SessionID < out[j].SessionID })
	codexhierarchy.ResolveSessions(out)
	codexdesktop.SlotSessions(out)
	codexhierarchy.ClearSpacesFor(out, n.codices.exits.IsExited)
	saved := make(map[string]proto.Session, len(out)+len(suppressed))
	for id, last := range previous {
		if cdx.rolloutFacts().homeUnavailable(sources[id].home) || cdx.rowUnavailable(id) || suppressed[id] {
			saved[id] = last // keep observed metadata across stalls and live/runtime ownership
		}
	}
	for id, row := range cdx.liveRows {
		if !cdx.rowUnavailable(id) && !cdx.rolloutFacts().homeUnavailable(sources[id].home) {
			if src, known := sources[id]; known {
				saved[id] = codexhome.LiveRow(row, previous[id], src.thread)
			}
		}
	}
	for i := range out {
		id := out[i].SessionID
		if _, candidate := desktopAsks[id]; candidate && (out[i].IsSubagent || out[i].ParentThreadID != "" ||
			!n.nativeQuestionVisible(out[i], func() ownPersona { return pass.ownPersona(n) })) {
			delete(desktopAsks, id)
			if out[i].Capabilities != nil {
				out[i].Capabilities.AnswerQuestions = false
			}
		}
		if !cdx.rowUnavailable(id) {
			saved[id] = out[i]
		}
		// Keep only native observations in lastRows. Read the current owner's
		// projection even on passes which could not access the home.
		if out[i].SourceKind == "codex_app_server" {
			if owner, t, err := n.codexOwner(id); err == nil && owner.spec.ID == out[i].SourceInstanceID {
				owner.projectQueue(&out[i], t)
			}
		}
	}
	n.codices.publishQuestionSources(seq, cdx, saved, desktopAsks)
	return out
}

// Overlapping session list requests may finish out of order. Only the newest completed
// inventory may change the set of question sources or mark a home unreadable.
func (r *codexRegistry) publishQuestionSources(seq uint64, pass *codexRound, rows map[string]proto.Session, sources map[string]codexSource) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if seq <= r.savedSeq {
		return
	}
	unknown := make(map[string]bool)
	for id, src := range r.desktopAsks {
		if r.exits != nil && r.exits.IsExited(id) {
			continue
		}
		if pass.rolloutFacts().homeUnavailable(src.home) || pass.rowUnavailable(id) {
			sources[id], unknown[id] = src, true
		}
	}
	if pass.coverage != nil {
		r.listedHomes = pass.coverage.Published(func(h string) bool {
			return pass.rolloutFacts().homeUnavailable(h) || pass.rolloutFacts().refreshingRollouts(h)
		})
	}
	r.archivedQuestions, r.archivedThrough = pass.questionArchives.Confirmed()
	r.lastRows, r.desktopAsks, r.unknownDesktopAsks, r.savedSeq = rows, sources, unknown, seq
}
