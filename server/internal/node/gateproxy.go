package node

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/actionbatch"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/actionbatchgate"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionexec"
)

// The command gates' credentials stay in the node (#1317). An assistant process gets, for a gate with Auth, its
// BaseEnv pointing at this proxy (http://127.0.0.1:<port>/<key>, a key of its own that goes when the process ends)
// and none of the credentials. The proxy adds them and holds every request to the gate's rules, however it was sent
// (the gated command, curl, a script): allow goes, deny is refused, and a call to confirm goes only once, after
// larkCheck let that very call through (the phone confirmed it, or "Always allow in this session" covers it). Printing the
// environment so yields an address that works on this machine only and skips nothing.
//
// In a conversation in a space (docs/assistant/health.md "Outbound") every write goes that way, whatever the rules say: the address of
// a process started in a space is marked so when it is opened, and a write there goes only with the grant larkCheck
// gave it after the phone confirmed, as larkCheck itself holds it. Reads go as everywhere.
//
// The proxy also sees what the API answered. A write it forwarded that came back 2xx is told to the manager
// (proto.MethodLarkSent), which keeps it in the sent-as-user ledger with how the gate let it through (docs/extensions/connectors.md
// "Sent as the user", #5278): the gate decides before the command runs and cannot know whether it sent. What does not
// pass here is not in the ledger: lark-cli carries its own credentials, and a gate without Auth puts them in the
// command's environment.
//
// The report also carries the id the API's answer gave for the message the write made (LarkSent.MessageRef), so that a
// row can name it (docs/extensions/connectors.md "Sent as the user"). The proxy only watches the answer on its way to the
// command: it keeps a copy of its first gateReplyMax bytes and reads the id from the copy once the answer has been
// passed on. What the command gets is what the API sent, as it came and when it came.

const (
	// gateBodyMax: the most of a JSON body read to match it to the rules and to what was confirmed.
	gateBodyMax = 4 << 20
	// gateTextMost: the most of a write's words (characters) told to the manager for the ledger.
	gateTextMost = 4000
	// gateReplyMax: the most of an answer's body copied to read the message id from; an answer longer than that (or,
	// compressed, longer once read) is not read and the write is told with no id.
	gateReplyMax = 256 << 10
	// gateReportsMax: reports to the manager in flight at once. A flood of allowed writes does not pile up goroutines
	// behind a slow manager: one over the limit waits up to gateReportWait for a place, then is logged and not told.
	gateReportsMax = 32
	gateReportWait = time.Second
	// gateReportFor: how long a report may take.
	gateReportFor = 15 * time.Second
)

type gateEndpoint interface {
	serveLarkCLIApproval(http.ResponseWriter, *http.Request, gateKey, string)
	gatePolicy(context.Context, string) execpolicy.Snapshot
	gateStore() *execpolicy.PolicyStore
	matchBatch(context.Context, uint64, string, proto.CommandGate, larkCall, bool) (proto.LarkLetThrough, bool)
	observeAssistantLarkTransport()
	isRemoteRuntimeSession(string) bool
	runtimePeer() *rpc.Peer
	logf(string, ...any)
}

func (n *Node) gateStore() *execpolicy.PolicyStore { return &n.policy }

type gateProxy struct {
	// cur is the Node whose config (credentials, rules) requests go by: the last to use the proxy, the one serving
	// the hub now.
	cur sessionexec.ConnectionRef[gateEndpoint]

	mu            sync.Mutex
	ln            net.Listener
	keys          map[string]gateKey        // key → the gate's command and the conversation its process was started for
	sessionLeases map[gateSessionKey]string // (session, command) → active key in keys for runtime assistant sessions
	grants        execpolicy.GrantStore
	// spaces: the conversations known to be in a space (markSpace). A conversation does not change space, so one
	// stays in it, and only the ones in a space are kept.
	spaces map[string]struct{}
	// remotes latches conversations known to carry remote-runtime confirm-writes posture (markRemote).
	remotes map[string]struct{}

	// reporting holds a slot for each report to the manager in flight (gateReportsMax).
	reporting chan struct{}
}

// gateSessionKey identifies one idempotent session-scoped proxy lease.
type gateSessionKey struct {
	session string
	command string
}

// gateKey is what an address at the proxy stands for.
type gateKey struct {
	command string
	// session is the conversation the process was started for ("" when none is known). The assistant's process serves
	// one, so a write a rule allowed belongs to it.
	session string
	// space: the process was started in a space. Decided once, from the directory the node started it in,
	// when its address is opened: the address stays with that one process, so it never serves another space.
	space bool
	// remote: the conversation carries the remote-runtime confirm-writes posture.
	remote bool
}

func newGateProxy() *gateProxy {
	return &gateProxy{
		keys:          map[string]gateKey{},
		sessionLeases: map[gateSessionKey]string{},
		reporting:     make(chan struct{}, gateReportsMax),
	}
}

// existingGates returns the node's gate proxy if one has already been created, without creating one or changing cur.
func (n *Node) existingGates() *gateProxy {
	if n == nil {
		return nil
	}
	if k := n.keeper(); k != nil {
		k.mu.Lock()
		p := k.gp
		k.mu.Unlock()
		return p
	}
	n.mu.Lock()
	p := n.gp
	n.mu.Unlock()
	return p
}

// gates is the gate proxy, made at its first use (it listens once a process needs it, open). A resident node has one
// for the process (assistantKeeper): the conversations it keeps from one connection to the next keep their
// addresses, and a call the next connection's Node lets through is the one they send. Otherwise it is the Node's.
func (n *Node) gates() *gateProxy {
	var p *gateProxy
	if k := n.keeper(); k != nil {
		k.mu.Lock()
		if k.gp == nil {
			k.gp = newGateProxy()
		}
		p = k.gp
		k.mu.Unlock()
	} else {
		n.mu.Lock()
		if n.gp == nil {
			n.gp = newGateProxy()
		}
		p = n.gp
		n.mu.Unlock()
	}
	// Direct callers without Serve have no logical connection to bind the proxy.
	if n.logical == nil && p.cur.Load() != n {
		p.cur.Bind(n)
	}
	return p
}

// gateProxyIfInit returns the active gateProxy without lazily initializing one.
func (n *Node) gateProxyIfInit() *gateProxy {
	if n == nil {
		return nil
	}
	if k := n.keeper(); k != nil {
		k.mu.Lock()
		gp := k.gp
		k.mu.Unlock()
		return gp
	}
	n.mu.Lock()
	gp := n.gp
	n.mu.Unlock()
	return gp
}

// isSpaceSession reports whether the gate proxy already latched session as belonging to a space,
// without lazily initializing a gate proxy listener when none exists yet.
func (n *Node) isSpaceSession(session string) bool {
	if session == "" {
		return false
	}
	gp := n.gateProxyIfInit()
	return gp != nil && gp.spaceSession(session)
}

// isRemoteSession reports whether session carries the remote-assistant confirm-writes posture,
// mirroring isRemoteRuntimeSession without lazily initializing a gate proxy listener.
func (n *Node) isRemoteSession(session string) bool {
	if n == nil || session == "" {
		return false
	}
	id := session
	if parent, _, ok := splitRuntimeChild(session); ok {
		id = parent
	}
	if gp := n.gateProxyIfInit(); gp != nil && (gp.remoteSession(id) || (id != session && gp.remoteSession(session))) {
		return true
	}
	if n.state != nil {
		for _, candidate := range []string{id, session} {
			if st, ok := n.state.get(candidate); ok {
				if st.RemoteAgent {
					return true
				}
				if st.Launcher != "" {
					if h := n.assistantRuntime(st.Launcher); h != nil && h.remoteAgent() {
						return true
					}
				}
			}
			if candidate == session {
				break
			}
		}
	}
	if n.runtimes != nil && n.runtimes.isRemoteSession(session) {
		return true
	}
	if n.state != nil && n.state.isLoading() && runtimeSessionID(id) {
		return true
	}
	return false
}

func (p *gateProxy) ensureListenerLocked() error {
	if p.ln != nil {
		return nil
	}
	ln, err := osproc.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		if ln, err = osproc.Listen("tcp", "[::1]:0"); err != nil {
			return err
		}
	}
	p.ln = ln
	srv := &http.Server{Handler: p, ReadHeaderTimeout: 30 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	go func() { _ = srv.Serve(ln) }()
	return nil
}

func (p *gateProxy) allocKeyLocked(gk gateKey) (key, base string, err error) {
	if err := p.ensureListenerLocked(); err != nil {
		return "", "", err
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	key = hex.EncodeToString(b)
	p.keys[key] = gk
	return key, "http://" + p.ln.Addr().String() + "/" + key, nil
}

// openIn gives one process of the assistant, the one started for session ("" when that is not known yet: nameAddr gives
// it later), its own address for command's gate: the base to put in its BaseEnv, and release, which takes the address
// back when the process ends. space says whether the process is in a space; remote says whether the session has
// remote-runtime confirm-writes posture.
func (p *gateProxy) openIn(command, session string, space, remote bool) (base string, release func(), err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key, base, err := p.allocKeyLocked(gateKey{command: command, session: session, space: space, remote: remote})
	if err != nil {
		return "", nil, err
	}
	return base, func() {
		p.mu.Lock()
		if gk, ok := p.keys[key]; ok {
			delete(p.keys, key)
			if gk.session != "" {
				lk := gateSessionKey{session: gk.session, command: gk.command}
				if p.sessionLeases[lk] == key {
					delete(p.sessionLeases, lk)
				}
			}
		}
		p.mu.Unlock()
	}, nil
}

// openSession returns an idempotent session-scoped proxy address for (session, command), creating one on first use
// and reusing it across subsequent runtime RPCs until releaseSession/releaseSessions revokes it. space and remote
// latch monotonically (never downgraded).
func (p *gateProxy) openSession(command, session string, space, remote bool) (base string, err error) {
	if session == "" {
		return "", errors.New("gate proxy session lease requires a session id")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ensureListenerLocked(); err != nil {
		return "", err
	}
	if _, ok := p.spaces[session]; ok {
		space = true
	}
	if _, ok := p.remotes[session]; ok {
		remote = true
	}
	lk := gateSessionKey{session: session, command: command}
	if key, ok := p.sessionLeases[lk]; ok {
		if gk, live := p.keys[key]; live {
			if space {
				gk.space = true
			}
			if remote {
				gk.remote = true
			}
			p.keys[key] = gk
			return "http://" + p.ln.Addr().String() + "/" + key, nil
		}
		delete(p.sessionLeases, lk)
	}
	key, base, err := p.allocKeyLocked(gateKey{command: command, session: session, space: space, remote: remote})
	if err != nil {
		return "", err
	}
	if p.sessionLeases == nil {
		p.sessionLeases = map[gateSessionKey]string{}
	}
	p.sessionLeases[lk] = key
	return base, nil
}

// bindSessionAddr promotes an unnamed address opened before session.start returned its session id into the
// session-scoped lease for (session, command). space and remote latch monotonically.
func (p *gateProxy) bindSessionAddr(base, session string, space, remote bool) {
	if base == "" || session == "" {
		return
	}
	key := base[strings.LastIndex(base, "/")+1:]
	p.mu.Lock()
	defer p.mu.Unlock()
	gk, ok := p.keys[key]
	if !ok {
		return
	}
	if gk.session == "" {
		gk.session = session
	}
	if _, ok := p.spaces[gk.session]; ok {
		space = true
	}
	if _, ok := p.remotes[gk.session]; ok {
		remote = true
	}
	if space {
		gk.space = true
	}
	if remote {
		gk.remote = true
	}
	p.keys[key] = gk
	if p.sessionLeases == nil {
		p.sessionLeases = map[gateSessionKey]string{}
	}
	lk := gateSessionKey{session: gk.session, command: gk.command}
	if prev, exists := p.sessionLeases[lk]; exists && prev != key {
		delete(p.keys, prev)
	}
	p.sessionLeases[lk] = key
}

// releaseSession revokes all session-scoped proxy addresses leased to session.
func (p *gateProxy) releaseSession(session string) {
	if session != "" {
		p.releaseSessions([]string{session})
	}
}

// releaseSessions revokes all session-scoped proxy addresses leased to any id in sessions.
// Space and remote latches are kept so confirm-writes boundaries cannot be downgraded.
func (p *gateProxy) releaseSessions(sessions []string) {
	if p == nil || len(sessions) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.sessionLeases) == 0 {
		return
	}
	var drop map[string]struct{}
	if len(sessions) > 1 {
		drop = make(map[string]struct{}, len(sessions))
		for _, s := range sessions {
			if s != "" {
				drop[s] = struct{}{}
			}
		}
	}
	for lk, key := range p.sessionLeases {
		match := false
		if drop != nil {
			_, match = drop[lk.session]
		} else {
			match = sessions[0] != "" && lk.session == sessions[0]
		}
		if match {
			delete(p.keys, key)
			delete(p.sessionLeases, lk)
		}
	}
}

// nameAddr says which conversation the address base stands for, when it was opened for a process that did not know its
// conversation yet (a new Codex conversation has an id only once its thread starts). An address that has one keeps it;
// remote only latches true.
func (p *gateProxy) nameAddr(base, session string, remote bool) {
	if session == "" && !remote {
		return
	}
	key := base[strings.LastIndex(base, "/")+1:]
	p.mu.Lock()
	defer p.mu.Unlock()
	if gk, ok := p.keys[key]; ok {
		if gk.session == "" && session != "" {
			gk.session = session
		}
		if remote {
			gk.remote = true
		}
		p.keys[key] = gk
	}
}

// markSpace notes that session is a conversation in a space (larkCheck asks spaceSession).
func (p *gateProxy) markSpace(session string) {
	if session == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.spaces == nil {
		p.spaces = map[string]struct{}{}
	}
	p.spaces[session] = struct{}{}
}

// spaceSession says whether session was noted as a conversation in a space: the space its process was started in.
func (p *gateProxy) spaceSession(session string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.spaces[session]
	return ok && session != ""
}

// markRemote latches that session carries remote-runtime confirm-writes posture.
func (p *gateProxy) markRemote(session string) {
	if session == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.remotes == nil {
		p.remotes = map[string]struct{}{}
	}
	p.remotes[session] = struct{}{}
}

// remoteSession reports whether session was latched with remote-runtime confirm-writes posture.
func (p *gateProxy) remoteSession(session string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.remotes[session]
	return ok && session != ""
}

// close stops listening (tests; the node's proxy lives as long as the node).
func (p *gateProxy) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ln != nil {
		_ = p.ln.Close()
		p.ln = nil
	}
	clear(p.keys)
	clear(p.sessionLeases)
	p.grants.Clear()
}

func gateAgentToken(g proto.CommandGate) (string, bool) {
	return nodekit.GateAgentToken(g, execpolicy.GatePathPrefix(g.PathPrefix))
}
func normalizeAgentAccount(account string) string       { return nodekit.NormalizeAgentAccount(account) }
func gateAgentQueryAccount(raw string) string           { return nodekit.GateAgentQueryAccount(raw) }
func gateAgentAccountHeader(g proto.CommandGate) string { return nodekit.GateAgentAccountHeader(g) }
func gateAgentAccountEnv(g proto.CommandGate) string    { return nodekit.GateAgentAccountEnv(g) }
func gateAgentRequestAccount(g proto.CommandGate, r *http.Request) string {
	return nodekit.GateAgentRequestAccount(g, execpolicy.GatePathPrefix(g.PathPrefix), r)
}

// The adapter knows which shell bodies are literal. Pin every inspectable
// JSON value and never downgrade ambiguous JSON to a wildcard.
func (p *gateProxy) issue(snapshot execpolicy.Snapshot, gate proto.CommandGate, session string, c larkCall, through proto.LarkLetThrough, now time.Time) {
	var match func([]byte) bool
	if c.BodyLiteral || !strings.Contains(c.Body, "$") {
		if c.FileBodyAmbiguous {
			return
		}
		if v, ok := decodeGateJSON([]byte(c.Body)); ok {
			match = matchGateBody(v)
		} else if !c.FileBodyTruncated && nodekit.IsAmbiguousJSONPayload([]byte(c.Body)) {
			return
		}
	}
	p.grants.Issue(snapshot, approvedTarget(gate, session, c), match, nil, through, now)
}

// Rules use the path relative to a gate. The one-use grant covers the
// complete route that the script is expected to send to the proxy.
func approvedTarget(gate proto.CommandGate, session string, c larkCall) execpolicy.Target {
	path := execpolicy.GatePathPrefix(gate.PathPrefix) + c.Path
	return execpolicy.NewTarget(gate.Command, session, c.Method, path, c.Query, c.Account)
}

func matchGateBody(confirmed any) func([]byte) bool {
	return func(body []byte) bool {
		sent, ok := decodeGateJSON(body)
		return ok && gateJSONEqual(confirmed, sent)
	}
}

func (p *gateProxy) take(store *execpolicy.PolicyStore, snapshot execpolicy.Snapshot, k gateKey, c larkCall, body []byte, isJSON bool, requireSession ...bool) (string, proto.LarkLetThrough, []byte, bool) {
	if !isJSON {
		body = nil
	}
	bound := k.space || k.remote || (len(requireSession) > 0 && requireSession[0])
	return p.grants.Consume(store, snapshot, execpolicy.NewTarget(k.command, k.session, c.Method, c.Path, c.Query, c.Account), bound, body, time.Now())
}

const gateJSONDepthMax = actionbatch.DepthMax

func decodeGateJSON(data []byte) (any, bool) { return actionbatch.DecodeJSON(data) }

// hasNonIdentityContentEncoding keeps the root entry point; the rule lives in secgate.
func hasNonIdentityContentEncoding(vals []string) bool {
	return secgate.HasNonIdentityContentEncoding(vals)
}

func gateJSONEqual(a, b any) bool { return actionbatch.EqualJSON(a, b) }

// ServeHTTP is a request of a gated command's (or anything else the assistant runs) to its API.
func (p *gateProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	p.mu.Lock()
	gk, ok := p.keys[key]
	p.mu.Unlock()
	command := gk.command
	binding := p.cur.Snapshot()
	n := binding.Value()
	if !ok || n == nil {
		http.NotFound(w, r)
		return
	}
	if command == "lark-cli" {
		n.serveLarkCLIApproval(w, r, gk, rest)
		return
	}
	snapshot := n.gatePolicy(r.Context(), command)
	cfg := snapshot.Config()
	if !snapshot.Verified() {
		gateRefuse(w, http.StatusServiceUnavailable, i18n.T(i18n.From(r.Context()), "node-larkgate.refresh_unavailable"))
		return
	}
	gi := slices.IndexFunc(cfg.Gates, func(g proto.CommandGate) bool { return g.Command == command && g.Auth != nil })
	if gi < 0 {
		gateRefuse(w, http.StatusServiceUnavailable, command+" 现在用不了：提供它的扩展停用了，或者 hub 没给它凭据。")
		return
	}
	g := cfg.Gates[gi]
	var up *url.URL
	if !g.Relay { // a relayed gate's API is the extension's socket at the manager (gate.relay, #12904)
		var err error
		up, err = url.Parse(g.Env[g.BaseEnv])
		if err != nil || up.Host == "" || up.Scheme != "http" && up.Scheme != "https" {
			gateRefuse(w, http.StatusServiceUnavailable, command+" 没有可用的接口地址（扩展没给，或者给的不对）。")
			return
		}
		// A sandboxed extension names this machine's loopback as host.persona.internal (#13540): the node dials
		// 127.0.0.1 itself.
		if strings.EqualFold(up.Hostname(), "host.persona.internal") {
			if p := up.Port(); p != "" {
				up.Host = net.JoinHostPort("127.0.0.1", p)
			} else {
				up.Host = "127.0.0.1"
			}
		}
	}
	restPath, err := validateGateProxyPath(rest)
	if err != nil {
		gateRefuse(w, http.StatusBadRequest, "路径不对："+err.Error())
		return
	}
	// The call as larkCheck reads `<command> METHOD PATH`: the path past the base, without the gate's prefix.
	c := larkCall{Gate: gi, Method: strings.ToUpper(r.Method), Path: execpolicy.GateRelativePath(restPath, g.PathPrefix), Query: r.URL.RawQuery,
		Account: gateAgentRequestAccount(g, r)}
	var body []byte
	isJSON := false
	if nodekit.IsInspectableJSONContentType(r.Header.Values("Content-Encoding"), r.Header.Values("Content-Type"), hasNonIdentityContentEncoding) {
		if body, err = io.ReadAll(io.LimitReader(r.Body, gateBodyMax+1)); err != nil {
			gateRefuse(w, http.StatusBadRequest, "读不完请求："+err.Error())
			return
		}
		isJSON = len(body) <= gateBodyMax // longer: no rule's body matches it, nor does a body confirmed
		if isJSON {
			if len(bytes.TrimSpace(body)) == 0 {
				c.Body = ""
			} else if actionbatchgate.InspectableJSONObject(body) {
				c.Body = string(body)
			} else {
				c.OpaqueBody = true
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		} else {
			c.OpaqueBody = true
			r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), nodekit.GateRest(r, len(body))))
		}
	} else {
		if r.ContentLength > 0 {
			c.OpaqueBody = true
		} else if r.Body != nil && r.Body != http.NoBody {
			var peek [1]byte
			n, perr := io.ReadFull(r.Body, peek[:])
			if n > 0 {
				c.OpaqueBody = true
				r.Body = nodekit.NewGateBody(io.MultiReader(bytes.NewReader(peek[:n]), r.Body), r.Body)
			} else if perr != nil && perr != io.EOF {
				gateRefuse(w, http.StatusBadRequest, "读不完请求："+perr.Error())
				return
			} else {
				r.Body = http.NoBody
				r.ContentLength = 0
				r.TransferEncoding = nil
			}
		}
		if r.ContentLength > 0 {
			r.Body = nodekit.NewGateBody(nodekit.GateRest(r, 0), r.Body)
		}
	}
	// Reading a request body can outlive a lease, transport or policy.
	n.observeAssistantLarkTransport()
	p.mu.Lock()
	live, leased := p.keys[key]
	p.mu.Unlock()
	if !leased || live != gk || !binding.Current() || n.gateStore().Snapshot().Generation() != snapshot.Generation() {
		gateRefuse(w, http.StatusServiceUnavailable, i18n.T(i18n.From(r.Context()), "node-larkgate.refresh_unavailable"))
		return
	}
	// How the call was let through, for the ledger once the API has taken it.
	actual := c
	actual.Path = restPath
	session, through := gk.session, proto.LarkLetThrough{}
	taintEnf := false
	if te, ok := n.(interface{ taintEnforcesSession(string) bool }); ok {
		taintEnf = te.taintEnforcesSession(session)
	}
	var rewriteBody []byte
	switch larkDecision(cfg, c) {
	case "allow":
		// A call larkCheck confirmed and a rule allows too (a space, remote runtime, or tainted enforcing conversation confirms what a rule allows)
		// was let through by the card: it uses up its grant, as a confirmed call does. In those conversations
		// a write goes only so: a rule's allow is not the phone's yes.
		if owner, proof, rewrite, ok := p.take(n.gateStore(), snapshot, gk, actual, body, isJSON, taintEnf); ok {
			session, through, rewriteBody = firstNonEmpty(owner, session), proof, rewrite
		} else if (gk.space || gk.remote || taintEnf || n.isRemoteRuntimeSession(session)) && !larkGateRead(g, c) {
			gateNeedsPhone(w, command, c)
			return
		} else if rule, ok := firstLarkForGate(g, c); ok {
			through = proto.LarkLetThrough{Kind: proto.LarkThroughRule, Rule: &rule}
		}
	case "deny":
		gateRefuse(w, http.StatusForbidden, "这个操作按配置不允许（"+c.Method+" "+c.Path+"）。")
		return
	default:
		if isJSON && !c.OpaqueBody && !gk.space && !gk.remote && !taintEnf && actionbatchgate.ExactHTTP(r, g, rest, c.Path, gateAgentAccountHeader(g)) {
			if proof, ok := n.matchBatch(r.Context(), snapshot.Generation(), session, g, c, true); ok {
				through = proof
				break
			}
		}
		owner, proof, rewrite, ok := p.take(n.gateStore(), snapshot, gk, actual, body, isJSON, taintEnf)
		if !ok {
			gateNeedsPhone(w, command, c)
			return
		}
		session, through, rewriteBody = firstNonEmpty(owner, session), proof, rewrite
	}
	if len(rewriteBody) > 0 {
		body = rewriteBody
		isJSON = true
		c.Body = ""
		c.OpaqueBody = false
		if len(bytes.TrimSpace(body)) > 0 {
			if actionbatchgate.InspectableJSONObject(body) {
				c.Body = string(body)
			} else {
				c.OpaqueBody = true
			}
		}
		if larkDecision(cfg, c) == "deny" {
			gateRefuse(w, http.StatusForbidden, "这个操作按配置不允许（"+c.Method+" "+c.Path+"）。")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.Header.Del("Content-Length")
		r.Header.Del("Content-Encoding")
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
		r.TransferEncoding = nil
	}
	var replyBuf *nodekit.GateReplyCopy
	if !larkGateRead(g, c) {
		replyBuf = nodekit.NewGateReplyCopy(gateReplyMax, gunzipCapped)
	}
	sw := nodekit.NewGateStatusWriter(w, replyBuf, gateJSON)
	// Told once the answer has been passed on, also when ReverseProxy gives up on its body halfway (it panics with
	// http.ErrAbortHandler then): the API had taken the write by the time it answered 2xx. A client that went away
	// before the API answered leaves no 2xx, and whether the API executed the call is not known: nothing is told.
	defer func() {
		if sw.Code()/100 == 2 && !larkGateRead(g, c) {
			p.reportSent(n, proto.LarkSent{Command: command, Method: c.Method, Path: c.Path, SessionID: session, Account: c.Account, LetThrough: through}, body, isJSON && !c.OpaqueBody, sw.Reply())
		}
	}()
	if g.Relay {
		p.relay(r.Context(), n, sw, r, command, restPath, g.Headers)
		return
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			out := pr.Out
			out.URL.Scheme, out.URL.Host, out.Host = up.Scheme, up.Host, up.Host
			out.URL.Path = strings.TrimSuffix(up.Path, "/") + restPath
			out.URL.RawPath = strings.TrimSuffix(up.EscapedPath(), "/") + "/" + rest
			out.URL.RawQuery = r.URL.RawQuery
			for name := range out.Header {
				if !gatePassHeader(name, g.Headers) {
					out.Header.Del(name)
				}
			}
			if out.Header.Get("Origin") != "" { // the script names its base as the origin: the API knows its own
				out.Header.Set("Origin", up.Scheme+"://"+up.Host)
			}
			out.Header.Set(g.Auth.Header, gateAuthValue(g.Auth.Value, g.Env))
		},
		FlushInterval: -1, // streams (events, long polls) go as they come
		ErrorLog:      log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			gateRefuse(w, http.StatusBadGateway, command+" 的接口连不上："+err.Error())
		},
	}
	rp.ServeHTTP(sw, r)
}

// validateGateProxyPath keeps the lowercase root entry point; the rule lives in secgate.
func validateGateProxyPath(rawRest string) (string, error) { return secgate.ValidateProxyPath(rawRest) }

// gateJSON keeps the root entry point; the rule lives in secgate.
func gateJSON(contentType string) bool { return secgate.GateJSONContentType(contentType) }

// gunzipCapped keeps the root entry point for reply decompression; the rule lives in secgate.
func gunzipCapped(b []byte, most int) ([]byte, bool) { return secgate.GunzipCapped(b, most) }

// reportSent tells the manager of a write the API took. It runs once the API's answer has gone to the command and does
// not wait for the manager's: the words it said come from the body when it was JSON (proto.WrittenText), the id of the
// message from the copy of the answer's start (replyCopy), and a report that fails is only logged, the write is done all
// the same. At most gateReportsMax are in flight, the one over waiting up to gateReportWait for a place; a node without
// a hub has nobody to tell.
func (p *gateProxy) reportSent(n gateEndpoint, s proto.LarkSent, body []byte, isJSON bool, reply *nodekit.GateReplyCopy) {
	peer := n.runtimePeer()
	if peer == nil {
		return
	}
	wait := time.NewTimer(gateReportWait)
	defer wait.Stop()
	select {
	case p.reporting <- struct{}{}:
	case <-wait.C:
		n.logf("assistant: gate proxy: %s %s: too many reports in flight, not told of it", s.Method, s.Path)
		return
	}
	go func() {
		defer func() { <-p.reporting }()
		var reqJSON []byte
		if isJSON {
			reqJSON, s.Text = body, proto.WrittenText(body, gateTextMost)
		}
		respBody := reply.TakeBytes()
		s.MessageRef = larkgateport.ExtractGateMessageRef(respBody)
		if s.DocRef == "" && (s.Method == http.MethodPost || s.Method == http.MethodPut || s.Method == http.MethodPatch) {
			s.DocRef = larkgateport.ExtractGateDocRef(s.Path, reqJSON, respBody)
		}
		body, reqJSON, respBody = nil, nil, nil // release request and response copies before the RPC
		ctx, cancel := context.WithTimeout(context.Background(), gateReportFor)
		defer cancel()
		if err := peer.Call(ctx, proto.MethodLarkSent, s, nil); err != nil { // never the words it said
			n.logf("assistant: gate proxy: telling the manager of %s %s: %v", s.Method, s.Path, err)
		}
	}()
}

// gatePassHeader keeps the root entry point for gaterelay.go and the proxy; the rule lives in secgate.
func gatePassHeader(name string, allowed []string) bool { return secgate.PassHeader(name, allowed) }

func gateAuthValue(tmpl string, env map[string]string) string {
	return nodekit.GateAuthValue(tmpl, env)
}

// gateNeedsPhone refuses a call that goes only after the user confirmed it on the phone, and says how to ask.
func gateNeedsPhone(w http.ResponseWriter, command string, c larkCall) {
	gateRefuse(w, http.StatusForbidden, "这个操作要用户先在手机上确认（"+c.Method+" "+c.Path+"）：单独一条 `"+command+
		" METHOD PATH [BODY]` 发，不放进脚本、循环或 $(…) 里，确认卡片会发到用户手机上，确认过的才发得出去。")
}

// gateRefuse answers for the proxy, in JSON as the APIs do: the gated command prints it, so the model reads why.
func gateRefuse(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg, "from": "persona gate"})
}

// runnerGateSocket serves the existing credential-owning policy proxy over a
// private local socket. Runner retries dialing it, never a dispatched API call.
func (n *Node) runnerGateSocket(id string) (string, func(), error) {
	// The path goes through noderunner's AF_UNIX length resolution, so an over-long data directory maps to the
	// same deterministic short root the runner and cleanup use.
	socket, err := noderunner.GatePath(n.dir, id)
	if err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		return "", nil, err
	}
	ln, err := osproc.Listen("unix", socket)
	if err != nil {
		return "", nil, err
	}
	if err = os.Chmod(socket, 0600); err != nil {
		ln.Close()
		return "", nil, err
	}
	server := &http.Server{Handler: n.gates(), ReadHeaderTimeout: 30 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	go func() { _ = server.Serve(ln) }()
	return socket, func() { _ = server.Close(); _ = os.Remove(socket) }, nil
}

// runnerGateLease is one address a runner-hosted conversation's CLI reaches the gate proxy by (the key in its base),
// carried from one node process to the next with the runner (runner_handover.go): the CLI keeps its environment.
type runnerGateLease struct {
	Key     string `json:"key"`
	Command string `json:"command"`
	Space   bool   `json:"space,omitempty"`
	Remote  bool   `json:"remote,omitempty"`
}

// leasesOf is every address opened for session's process.
func (p *gateProxy) leasesOf(session string) []runnerGateLease {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []runnerGateLease
	for key, gk := range p.keys {
		if gk.session == session {
			out = append(out, runnerGateLease{Key: key, Command: gk.command, Space: gk.space, Remote: gk.remote})
		}
	}
	slices.SortFunc(out, func(a, b runnerGateLease) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// restoreLeases opens again, under the same keys, the addresses an earlier node process gave session's process, and
// returns what takes them back when that process ends. A key already in use is never taken over.
func (p *gateProxy) restoreLeases(session string, leases []runnerGateLease) (func(), error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ensureListenerLocked(); err != nil {
		return func() {}, err
	}
	var keys []string
	for _, l := range leases {
		if l.Key == "" || l.Command == "" {
			continue
		}
		if _, taken := p.keys[l.Key]; taken {
			continue
		}
		p.keys[l.Key] = gateKey{command: l.Command, session: session, space: l.Space, remote: l.Remote}
		if l.Space {
			if p.spaces == nil {
				p.spaces = map[string]struct{}{}
			}
			p.spaces[session] = struct{}{}
		}
		if l.Remote {
			if p.remotes == nil {
				p.remotes = map[string]struct{}{}
			}
			p.remotes[session] = struct{}{}
		}
		keys = append(keys, l.Key)
	}
	return func() {
		p.mu.Lock()
		for _, k := range keys {
			if gk, ok := p.keys[k]; ok && gk.session == session {
				delete(p.keys, k)
			}
		}
		p.mu.Unlock()
	}, nil
}
