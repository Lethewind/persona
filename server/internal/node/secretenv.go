package node

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	secretscrub "github.com/nwverse/persona/server/internal/secretref/scrub"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// The hand-off to one Agent run (docs/extensions/secret-providers.md "The hand-off to one Agent run", #3962): after
// the user approved the card, the manager that connects this computer asks this node for a one-time key
// (secret.stage {check}), seals the values to it and stages them here (secret.stage {key_id, sealed}), for a one-time
// ticket. Whatever relays the manager's connection (the hub, for a Persona Link or a mesh computer) sees no value. The
// Agent's start carries only the ticket (session.start's secret_ticket); its start command runs `personad launch
// --ticket <ticket> …`, which fetches them from node.sock with this machine's launch key and execs the Agent with them
// in its environment. They are never on a command line, typed into a pane, or written to disk by Persona.
//
// A key and a ticket each work once and for at most proto.SecretStageKeep; the first start that names a ticket takes
// it, and an engine's resume after a restart, a later turn or another Agent starts without the values. The process
// (every connection's Node in it: attach makes one per manager connection) keeps the values it was handed, the last
// secretscrub.SecretScrubMost, to hide them in everything it sends: a best-effort guard, since the Agent may still write
// a value into its own files on this computer.

// secretStageMost bounds the keys and the tickets waiting at once. The number of handed-over values the process
// keeps hiding is secretscrub.SecretScrubMost.
const secretStageMost = 32

type stagedSecrets struct {
	env      []proto.SecretEnvVar
	expires  time.Time
	reserved bool // a start named it: no other start may (secretStage.reserve)
	// fill: a browser call's values (secret.stage with fill, browser_fill.go), in its items' order: only browser.call
	// takes them (takeFill), never a start, and they are not hidden in everything the process sends (they may be short).
	fill   bool
	values [][]byte
}

type stageKey struct {
	priv    *ecdh.PrivateKey
	expires time.Time
}

// secretStage is the process's stage keys, staged hand-offs and the values it hides.
type secretStage struct {
	mu     sync.Mutex
	keys   map[string]stageKey      // by key id
	staged map[string]stagedSecrets // by ticket
	scrub  *secretscrub.SecretScrubber
}

func newSecretStage() *secretStage {
	return &secretStage{keys: map[string]stageKey{}, staged: map[string]stagedSecrets{}, scrub: secretscrub.NewSecretScrubber()}
}

var (
	processStageOnce sync.Once
	processStage     *secretStage
)

// handoffs is the process's hand-offs, shared by every connection's Node: a value staged under one connection is
// still hidden, and its ticket still good, after the manager reconnects. A test may give its Node its own.
func (n *Node) handoffs() *secretStage {
	if n.secrets != nil {
		return n.secrets
	}
	processStageOnce.Do(func() { processStage = newSecretStage() })
	return processStage
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// A hand-off's values, kept for its start's ticket; the handler zeroes the params it is handed, as secret.run does.
func init() {
	nodeRPC(proto.MethodSecretStage, func(n *Node, _ context.Context, params json.RawMessage) (any, error) {
		return n.secretStageCall(params)
	})
}

// secretStageCall answers secret.stage: to a check, a one-time key; to a hand-off sealed to one, a one-time ticket.
func (n *Node) secretStageCall(params json.RawMessage) (any, error) {
	var p proto.SecretStageParams
	err := json.Unmarshal(params, &p)
	clear(params)
	if err != nil {
		return nil, err
	}
	if n.handsOn == nil { // capabilities: only a resident node keeps hiding them after a reconnect
		return nil, errors.New("secret.stage: only a resident node (Persona Link, personad node --attach) takes hand-offs")
	}
	if runtime.GOOS == "windows" {
		// personad launch stays alive as claude's parent there (osproc.Exec), holding the values for the run.
		return nil, errors.New("secret.stage: secrets are not handed to Agents on Windows yet")
	}
	s := n.handoffs()
	now := time.Now()
	if p.Fill && !p.Check {
		return s.stageFill(p, now)
	}
	if p.Check {
		s.mu.Lock()
		s.dropExpired(now)
		busy := len(s.keys) >= secretStageMost
		s.mu.Unlock()
		if busy {
			return nil, errors.New("secret.stage: too many hand-offs at once")
		}
		priv, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		id, err := randomHex(16)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		s.dropExpired(now)
		s.keys[id] = stageKey{priv: priv, expires: now.Add(proto.SecretStageKeep)}
		s.mu.Unlock()
		return proto.SecretStageResult{Key: base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()), KeyID: id}, nil
	}
	s.mu.Lock()
	k, ok := s.keys[p.KeyID]
	delete(s.keys, p.KeyID) // one use, opened or not
	s.mu.Unlock()
	if !ok || now.After(k.expires) {
		return nil, errors.New("secret.stage: the key is unknown, used or expired: ask for a new one")
	}
	env, err := proto.OpenSecretEnv(k.priv, p.KeyID, p.Sealed)
	clear(p.Sealed)
	if err != nil {
		return nil, errors.New("secret.stage: " + err.Error())
	}
	if err := checkSecretEnv(env); err != nil {
		clearEnv(env)
		return nil, err
	}
	ticket, err := randomHex(32)
	if err != nil {
		clearEnv(env)
		return nil, err
	}
	expires := now.Add(proto.SecretStageKeep)
	s.mu.Lock()
	s.dropExpired(now)
	if len(s.staged) >= secretStageMost {
		s.mu.Unlock()
		clearEnv(env)
		return nil, errors.New("secret.stage: too many hand-offs at once")
	}
	s.staged[ticket] = stagedSecrets{env: env, expires: expires}
	s.mu.Unlock()
	for _, v := range env { // staged: hidden from now on, the start's own output included
		s.scrub.Add(v.Value)
	}
	time.AfterFunc(proto.SecretStageKeep, func() { s.take(ticket, false) }) // not used in time: gone
	return proto.SecretStageResult{Ticket: ticket, ExpiresAt: expires.UTC()}, nil
}

func checkSecretEnv(env []proto.SecretEnvVar) error {
	if len(env) == 0 || len(env) > proto.SecretEnvMost {
		return errors.New("secret.stage: 1 to 8 variables")
	}
	seen := map[string]bool{}
	for i, v := range env {
		label := "variable " + strconv.Itoa(i+1) // never the name: a value swapped into its place could read as one
		if why := compat.SecretEnvNameProblem(v.Name); why != "" {
			return errors.New("secret.stage: " + label + ": " + why)
		}
		if seen[v.Name] {
			return errors.New("secret.stage: " + label + " twice")
		}
		seen[v.Name] = true
		if len(v.Value) < proto.SecretEnvValueLeast || len(v.Value) > proto.SecretEnvValueMost || bytes.IndexByte(v.Value, 0) >= 0 {
			return errors.New("secret.stage: " + label + ": a value of 16 bytes to 16 KB without NUL")
		}
	}
	return nil
}

func clearEnv(env []proto.SecretEnvVar) {
	for _, v := range env {
		clear(v.Value)
	}
}

func (s *secretStage) dropExpired(now time.Time) {
	for t, st := range s.staged {
		if now.After(st.expires) {
			clearEnv(st.env)
			clearValues(st.values)
			delete(s.staged, t)
		}
	}
	for id, k := range s.keys {
		if now.After(k.expires) {
			delete(s.keys, id)
		}
	}
}

// take removes ticket's values and returns them (use: the caller zeroes them after use); nil when it is unknown,
// used, expired or no start's yet (a ticket fetched before its start named it was not fetched by that start). Without
// use, or with nothing returned, they are zeroed here.
func (s *secretStage) take(ticket string, use bool) []proto.SecretEnvVar {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.staged[ticket]
	delete(s.staged, ticket)
	if !ok {
		return nil
	}
	if !use || !st.reserved || st.fill || time.Now().After(st.expires) { // only for the start that named it
		clearEnv(st.env)
		clearValues(st.values)
		return nil
	}
	return st.env
}

// has: ticket is staged, good now and no start's yet (session.start checks before it starts; the start reserves it).
func (s *secretStage) has(ticket string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.staged[ticket]
	return ok && !st.reserved && !st.fill && time.Now().Before(st.expires)
}

// reserve gives ticket to the start that names it first: false when it is unknown, expired or another start has it.
func (s *secretStage) reserve(ticket string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.staged[ticket]
	if !ok || st.reserved || st.fill || time.Now().After(st.expires) {
		return false
	}
	st.reserved = true
	s.staged[ticket] = st
	return true
}

// errSecretTicket is a start's ticket that is not staged here (unknown, used, expired, or another start's).
var errSecretTicket = errors.New("the values approved for this start are no longer here (the card was answered more than two minutes ago, or they were used): approve it again")

// secretEnvFor answers node.sock's secret.env: ticket's variables for a request that carries the machine's launch
// key, the ticket used up. A request without the key gets the same error whatever it names, and leaves the ticket.
func (n *Node) secretEnvFor(req sockRequest) map[string]any {
	key, err := ensureLaunchKey(nodeclient.LaunchKeyPath())
	if err != nil {
		return map[string]any{"error": "the node cannot read its launch key: " + err.Error()}
	}
	if subtle.ConstantTimeCompare([]byte(req.LaunchKey), []byte(key)) != 1 {
		n.logf("secret.env refused: the request did not carry this machine's launch key")
		return map[string]any{"error": "refused: the values go only to a personad launch that can read this machine's launch key"}
	}
	env := n.handoffs().take(req.Ticket, true)
	if env == nil {
		return map[string]any{"error": errSecretTicket.Error()}
	}
	out := make([]string, 0, len(env))
	for _, v := range env {
		out = append(out, v.Name+"="+string(v.Value))
	}
	clearEnv(env)
	n.logf("secret.env: %d variable(s) handed to a start", len(out))
	return map[string]any{"env": out}
}

// secretEnvRequest is what `personad launch --ticket` asks the node for.
func secretEnvRequest(ticket string) sockRequest {
	key, _ := readLaunchKey(nodeclient.LaunchKeyPath())
	return sockRequest{Kind: "secret.env", Ticket: ticket, LaunchKey: key}
}

// fetchSecretEnv is ticket's variables (NAME=value) from the local node, for the process about to exec the Agent.
// The names are checked again here: the process that execs is the last to see them.
func fetchSecretEnv(ctx context.Context, ticket string) ([]string, error) {
	line, err := nodeclient.Dial(ctx, secretEnvRequest(ticket))
	if err != nil {
		return nil, err
	}
	var resp struct {
		Env   []string `json:"env"`
		Error string   `json:"error"`
	}
	err = json.Unmarshal(line, &resp)
	clear(line)
	if err != nil {
		return nil, err
	}
	if resp.Error != "" {
		return nil, errors.New(resp.Error)
	}
	for _, kv := range resp.Env {
		name, _, _ := strings.Cut(kv, "=")
		if why := compat.SecretEnvNameProblem(name); why != "" {
			return nil, errors.New("a variable the node gave: " + why) // never the name (checkSecretEnv)
		}
	}
	return resp.Env, nil
}

// ---- hiding them ----
//
// The redaction engine (the rolling-hash form index, JSON-string awareness and base64 folding) lives in
// internal/secretref/scrub as secretscrub.SecretScrubber. The stage owns the process-wide instance; the Node entry point
// below is the root wiring the send paths call.

// scrubBytes is b, raw bytes the node sends as base64 (the full herdr client's), with the handed-over values hidden.
// A value split between two pieces is not found.
func (n *Node) scrubBytes(b []byte) []byte {
	s := n.handoffs().scrub
	if !s.Active() {
		return b
	}
	return s.Bytes(bytes.Clone(b))
}

// ---- the start ----

const (
	secretEnvAgentCode = "secret_env_agent"
	secretEnvGoneCode  = proto.CodeSecretEnvGone
	secretEnvAgentText = "secrets can be handed only to a new Claude Code start in a terminal, with a provider added in Persona, plain claude, " +
		"a launcher script on PATH or a function or alias of the login shell"
)

// secretLaunch is how a start with a hand-off's values runs its launcher (withSecretTicket): through the managed
// provider, plain claude, the wrapper script at script (exec'd by personad, no shell between), or, shell, a function
// or alias of the login shell (personad execs that shell to run it, #20563).
type secretLaunch struct {
	managed, plain, shell bool
	script                string
}

// secretLaunchOf is how launcher takes a hand-off, false when it cannot: a Claude Code launcher this computer lists
// (owner decision 2026-12-02: any launcher script, and shell functions and aliases), never another agent or a runtime.
func (n *Node) secretLaunchOf(launcher string) (secretLaunch, bool) {
	if l, managed := n.managed.Launcher(launcher); managed {
		return secretLaunch{managed: true}, l.AgentType() == "claude"
	}
	if launcher == "claude" {
		return secretLaunch{plain: true}, true
	}
	if !shellcmd.NameRe.MatchString(launcher) {
		return secretLaunch{}, false
	}
	if source, p, found := mprobe.DefaultDiscovery.SecretLaunch(launcher); found {
		switch source {
		case "path":
			if filepath.IsAbs(p) {
				return secretLaunch{script: p}, true
			}
		case "", "zshrc":
			return secretLaunch{shell: true}, true
		}
	}
	return secretLaunch{}, false
}

// secretStartProblem is why a start cannot take ticket: only a new Claude Code start in a terminal through a launcher
// that takes one (secretLaunchOf), with the ticket staged; the start that passes takes the ticket, so no other start
// may name it.
func (n *Node) secretStartProblem(kind, launcher, resume, ticket string) error {
	if kind != "claude" || resume != "" {
		return refusal(secretEnvAgentCode, secretEnvAgentText, nil)
	}
	if _, ok := n.secretLaunchOf(launcher); !ok {
		return refusal(secretEnvAgentCode, secretEnvAgentText, nil)
	}
	if !n.handoffs().reserve(ticket) {
		return refusal(secretEnvGoneCode, errSecretTicket.Error(), nil)
	}
	return nil
}

// withSecretTicket is line, a Claude command line from claudeCommandLine, started through `personad launch --ticket`:
// the launcher's own word replaced, the rest as it was.
func (n *Node) withSecretTicket(line, launcher, ticket string, q func(string) string) string {
	rest := strings.TrimPrefix(line, n.launcherCommandQ(launcher, q))
	wrap := q(n.bin) + " launch --ticket " + q(ticket) + " "
	if runtime.GOOS == "windows" {
		wrap = "& " + powerShellQuote(n.bin) + " launch --ticket " + powerShellQuote(ticket) + " "
	}
	sl, _ := n.secretLaunchOf(launcher)
	switch {
	case sl.managed:
		return wrap + launcher + rest
	case sl.script != "":
		return wrap + "-- " + q(sl.script) + rest
	case sl.shell:
		return wrap + "--shell -- " + launcher + rest
	}
	word := "claude" // plain claude, with the start directory it may carry in front (launcherCommandQ)
	if d := n.claudeStartDir.Load(); d != nil && *d != "" {
		if runtime.GOOS == "windows" {
			return localEnvironment("CLAUDE_CONFIG_DIR", *d, wrap+"-- "+word+rest)
		}
		return "CLAUDE_CONFIG_DIR=" + shellDirQ(*d, q) + " " + wrap + "-- " + word + rest
	}
	return wrap + "-- " + word + rest
}

// capabilities is what this node announces: secret_env only from a resident node (attach, Persona Link), whose
// process outlives a connection, so the values it hides stay hidden when its manager reconnects. A node that serves
// one connection (--stdio) would forget them while its Agents still run.
func (n *Node) capabilities() []string {
	capabilities := slices.Clone(nodeproto.Announced)
	if n.handsOn == nil {
		capabilities = slices.DeleteFunc(capabilities, func(c string) bool {
			return c == nodeproto.SecretEnv || c == nodeproto.BrowserSecretFill || c == nodeproto.SecretEnvLaunchers ||
				c == nodeproto.ComputerSecretFill
		})
	}
	if n.external != nil {
		capabilities = append(capabilities, nodeproto.ExternalLauncherInventory)
	}
	if n.repoAdapters.Available() {
		capabilities = append(capabilities, nodeproto.RepoAdapters)
	}
	if n.resumeWindow > 0 { // a resident node's only (attach_resume.go)
		capabilities = append(capabilities, nodeproto.NodeResume)
	}
	if n.residentPending() { // serving itself where a resident node is installed: it moves there (attach_watch.go)
		capabilities = append(capabilities, nodeproto.ResidentPending)
	}
	if n.updateManagedBy() == proto.UpdateManagedByPersonaLinkApp {
		capabilities = append(capabilities, nodeproto.MacBundleUpdate)
	}
	// A resident node that hands its sessions over at an update's exit announces session_host_v1, and reports
	// node.info.handover for the hub's verified deployment (devices/deploy_rpc.go). The legacy node_runner_v1 and
	// node_hot_update_v1 names are no longer announced by the current node; they remain reserved wire identifiers for
	// older nodes and the hub's retained legacy deployment path.
	if n.announcesHotUpdate() {
		capabilities = append(capabilities, nodeproto.SessionHost)
	}
	return capabilities
}
