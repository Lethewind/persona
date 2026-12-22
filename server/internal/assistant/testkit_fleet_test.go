package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/agentnaming"
	"github.com/nwverse/persona/server/internal/assistant/cardreceipt"
	"github.com/nwverse/persona/server/internal/assistant/codexq/codexqtest"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/donealert"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/sessionreview"
	"github.com/nwverse/persona/server/internal/assistant/sharedresources"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/chatsearch/searchtext"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The fleet's tests (fleet_*_test.go): a manager with machines whose nodes a test plays (fleetDevs), on a fake hub
// that keeps what it was told (fakeHub.told, pushes) and an in-memory interactions table (fleetMem).

// fleetDevs is the manager's device layer for the fleet's tests: machines with the sessions their nodes list, and a
// node whose calls a test answers.
type fleetDevs struct {
	mu           sync.Mutex
	machines     map[string]*fleetNode
	order        []string
	usage        assistantwire.UsageSummary
	capacity     proto.CapacitySnapshot // what CapacitySnapshot answers (candidate_routing_trial_test.go)
	accounts     []proto.UsageAccount   // what UsageAccounts answers (candidate_headroom_test.go)
	gatewayRetry func(source, provider string, now time.Time) time.Time
	gateways     proto.GatewayAccounts
	gatewayURLs  map[string]string // source id → gateway base URL (UsageGatewaySourceForURL)
	// attention is every Persona Link summary handed over (SetAttention), in order.
	attention []link.Attention
	// linkDesktop: the manager has a Persona Link desktop; confirmed: the cards its app confirmed it handed to
	// Notification Center (confirm; LinkRang).
	linkDesktop bool
	confirmed   map[string]bool
	// watched: the sessions an app has open (Watched), by machine and session.
	watched map[[2]string]bool
	// held: the owner's messages held for machines' Agents while their computer is away (HeldMessages), by machine and
	// session; heldAsked and heldLang: how many times HeldMessages was called for a machine and in what language last
	// (counted, not listed: the allocation tests decorate through it); heldActs: every HeldRetry / HeldDelete
	// ("retry <session>/<message>"); heldErr: what those answer for a message they find.
	held      map[string]map[string][]proto.UndeliveredMessage
	heldAsked map[string]int
	heldLang  map[string]i18n.Lang
	heldActs  []string
	heldErr   error
	// transfers: every AgentTransfer asked for, in order; transfer answers them (nil: done, with the paths asked).
	transfers []devices.AgentTransfer
	transfer  func(devices.AgentTransfer) (devices.AgentTransferResult, error)
}

type fleetNode struct {
	name, home, trust string
	homeReal          string // home with its links followed, when the node says it is another path
	executable        string // the file its node said it runs from when its connection began ("": it did not say)
	sessions          []proto.Session
	lists             int // how many times its whole list was read (Sessions)
	connected         time.Time
	generation        *byte
	// away: its node is not connected (Summary and List say not reachable); its sessions stay as last listed.
	away bool
	// shownUntil: shown as before until then while its node is away (Shown, devices.Shown.Until); unlisted: its node
	// has given no list on this connection yet (Shown's Listed false).
	shownUntil time.Time
	unlisted   bool
	incomplete bool
	// call answers the node's methods (nil: {}); calls are the ones it got.
	call  func(method string, params json.RawMessage) (any, error)
	calls []fleetCall
}

type fleetCall struct {
	method string
	params json.RawMessage
}

func newFleetDevs() *fleetDevs { return &fleetDevs{machines: map[string]*fleetNode{}} }

// boxInventory is a service on one computer, box (home /home/u), with an in-memory fleet store.
func boxInventory() (*Service, *fakeHub, *fleetDevs) {
	f := newFakeHub()
	f.hello.Assistant.MachineID = "box"
	f.hello.Assistant.Machines = []string{"box"}
	f.devices = []Device{{ID: "box", Home: "/home/u"}}
	d := newFleetDevs()
	d.add("box", "Computer")
	st := newFleetMem()
	return New(Options{Hub: f, Devices: d, Store: func() Store { return st }}), f, d
}

// add puts a machine on the devices.
func (d *fleetDevs) add(id, name string) *fleetNode {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := &fleetNode{name: name, home: "/home/u"}
	d.machines[id] = n
	d.order = append(d.order, id)
	return n
}

// setSessions is the node's list now (as devices keeps it before the manager is told).
func (d *fleetDevs) setSessions(id string, list []proto.Session) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range list {
		list[i].MachineID = id
	}
	d.machines[id].sessions = list
}

func (d *fleetDevs) callsTo(id, method string) []json.RawMessage {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []json.RawMessage
	for _, c := range d.machines[id].calls {
		if c.method == method {
			out = append(out, c.params)
		}
	}
	return out
}

func (d *fleetDevs) Hello(json.RawMessage) {}
func (d *fleetDevs) BusUp()                {}
func (d *fleetDevs) Request(context.Context, string, json.RawMessage) (any, bool, error) {
	return nil, false, nil
}
func (d *fleetDevs) Event(string, json.RawMessage) bool     { return false }
func (d *fleetDevs) Handler(next http.Handler) http.Handler { return next }
func (d *fleetDevs) Has(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.machines[id] != nil
}

func (d *fleetDevs) NodeAnnounced(_, capability string) bool {
	return capability == nodeproto.ParkWatch || capability == nodeproto.StartSessionID // a node that takes the hub's session id
}
func (d *fleetDevs) SetKeep(map[string][]string) {}

func (d *fleetDevs) CallNode(_ context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	d.mu.Lock()
	n := d.machines[id]
	if n == nil {
		d.mu.Unlock()
		return nil, devices.ErrNoMachine
	}
	n.calls = append(n.calls, fleetCall{method, params})
	call := n.call
	d.mu.Unlock()
	if call == nil {
		switch method {
		case proto.MethodWatchCheck:
			return json.Marshal(proto.RoutineCheckResult{ExitCode: 0, OutputHash: strings.Repeat("0", 64)})
		case DeviceSessionsList:
			d.mu.Lock()
			list := append([]proto.Session(nil), n.sessions...)
			d.mu.Unlock()
			return json.Marshal(map[string]any{"sessions": list})
		case devicewire.MethodSessionsExists:
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(params, &p)
			d.mu.Lock()
			exists := false
			for _, s := range n.sessions {
				if sessionNamesID(s, p.SessionID) {
					exists = true
					break
				}
			}
			d.mu.Unlock()
			return json.Marshal(map[string]any{"exists": exists})
		}
		return json.RawMessage(`{}`), nil
	}
	out, err := call(method, params)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func (d *fleetDevs) List() []devices.Summary {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []devices.Summary
	for _, id := range d.order {
		n := d.machines[id]
		out = append(out, devices.Summary{ID: id, Name: n.name, Home: n.home, HomeReal: n.homeReal, Executable: n.executable,
			Online: !n.away, Reachable: !n.away})
	}
	return out
}

func (d *fleetDevs) ConnectedNodeIDs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var ids []string
	for _, id := range d.order {
		if !d.machines[id].away {
			ids = append(ids, id)
		}
	}
	return ids
}

func (d *fleetDevs) MachineResources(string) (*proto.Machine, *proto.MetricSample, *bool) {
	return nil, nil, nil
}

func (d *fleetDevs) Canonical(id string) string { return id }

// Summary is List's entry for id, found without the others as the devices do.
func (d *fleetDevs) Summary(id string) (devices.Summary, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.machines[id]
	if n == nil || !slices.Contains(d.order, id) {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: id, Name: n.name, Home: n.home, HomeReal: n.homeReal, Executable: n.executable,
		Online: !n.away, Reachable: !n.away}, true
}

// Shown is the node's shownUntil and unlisted, as the devices say them.
func (d *fleetDevs) Shown(id string) (devices.Shown, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.machines[id]
	if n == nil {
		return devices.Shown{}, false
	}
	return devices.Shown{Listed: !n.unlisted, Until: n.shownUntil, Generation: n.generation}, true
}

func (d *fleetDevs) AtomicSessionsSnapshot(dst []proto.Session, id string) ([]proto.Session, bool, bool) {
	return d.snapshot(dst, id, dst == nil)
}

func (d *fleetDevs) snapshot(dst []proto.Session, id string, count bool) ([]proto.Session, bool, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.machines[id]
	if n == nil {
		return dst, false, false
	}
	if count {
		n.lists++
	}
	return append(dst, n.sessions...), true, !n.away && !n.unlisted && n.shownUntil.IsZero() && !n.incomplete
}

func (d *fleetDevs) Sessions(id string) ([]proto.Session, bool) {
	list, ok, _ := d.snapshot(nil, id, true)
	return list, ok
}

// AppendSessions copies the list into dst's array, as the devices do.
func (d *fleetDevs) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	list, ok, _ := d.snapshot(dst, id, false)
	return list, ok
}

// SessionsWhere copies out only what keep accepts, as the devices do: a benchmark of a view then counts no copy of the
// whole list.
func (d *fleetDevs) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.machines[id]
	if n == nil {
		return nil, false
	}
	return keptWhere(n.sessions, keep), true
}

// keptWhere is the sessions of list keep accepts, copied (Devices.SessionsWhere).
func keptWhere(list []proto.Session, keep func(*proto.Session) bool) []proto.Session {
	var out []proto.Session
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out
}

// Session finds one session in place, as devices.Session does: copying the whole list here would make a benchmark of a
// lookup measure this fake instead.
func (d *fleetDevs) Session(id, session string) (proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := d.machines[id]; n != nil {
		for i := range n.sessions {
			if n.sessions[i].SessionID == session {
				return n.sessions[i], true
			}
		}
	}
	return proto.Session{}, false
}

func (d *fleetDevs) ConnectedAt(id string) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := d.machines[id]; n != nil {
		return n.connected
	}
	return time.Time{}
}

func (d *fleetDevs) Usage() assistantwire.UsageSummary {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.usage
}

func (d *fleetDevs) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.capacity
}

func (d *fleetDevs) UsageAccounts(context.Context) []proto.UsageAccount {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]proto.UsageAccount(nil), d.accounts...)
}

func (d *fleetDevs) UsageGatewayAccounts() proto.GatewayAccounts {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gateways
}

func (d *fleetDevs) UsageGatewaySourceForURL(baseURL string) (string, bool) {
	want := models.NormalGatewayEndpoint(baseURL)
	if want == "" {
		return "", false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	matched := ""
	for src, raw := range d.gatewayURLs {
		if models.NormalGatewayEndpoint(raw) != want {
			continue
		}
		if matched != "" && matched != src {
			return "", false
		}
		matched = src
	}
	return matched, matched != ""
}

func (d *fleetDevs) GatewayRetryAt(source, provider string, now time.Time) time.Time {
	if d.gatewayRetry != nil {
		return d.gatewayRetry(source, provider, now)
	}
	return time.Time{}
}

func (d *fleetDevs) SetAttention(a link.Attention) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.attention = append(d.attention, a)
}

// confirmCards: the Persona Link desktop's app confirms it handed these cards' notifications to Notification Center.
func confirmCards(d *fleetDevs, cards ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.confirmed == nil {
		d.confirmed = map[string]bool{}
	}
	for _, c := range cards {
		d.confirmed[c] = true
	}
}

// LinkRang is the devices' (internal/devices LinkRang): true once the desktop's app confirmed card, false at once
// without a desktop, and when the time is up or ctx ends.
func (d *fleetDevs) LinkRang(ctx context.Context, card string, within time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	for {
		d.mu.Lock()
		on, rang := d.linkDesktop, d.confirmed[card]
		d.mu.Unlock()
		if !on || rang {
			return rang
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// handedAttention is every summary handed over so far.
func handedAttention(d *fleetDevs) []link.Attention {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.attention)
}

// fleetMem is the in-memory store of the fleet's tests: the assistant's settings, the interactions table, "Always Allow in Session",
// the seen times.
type fleetMem struct {
	memStore
	fmu    sync.Mutex
	status map[string]string
	res    map[string]*proto.Resolution
	recs   []db.InteractionRecord
	// endedBy is who or what ended each interaction, as the history's ended_by keeps it (db.WithEndedBy).
	endedBy map[string]string
	always  map[string]map[string]bool // session → keys
	seen    map[[2]string]time.Time
	// insertGate, when set before the cards come, holds each interaction write until it is closed (a slow database).
	insertGate chan struct{}
	// resolvedInsert* controls the one-statement reversible-setting decision history write in failure and race tests.
	resolvedInsertErr     error
	resolvedInsertGate    chan struct{}
	resolvedInsertStarted chan struct{}
	resolvedOutcomeErr    error
	deadlineErr           error
	preparedRows          map[string]*memPreparedApproval
}

type memPreparedApproval struct {
	interactionID    string
	createdAt        time.Time
	expiresAt        time.Time
	family           string
	toolName         string
	machineID        string
	sessionID        string
	idempotencyToken string
	state            string
	envelope         []byte
}

func newFleetMem() *fleetMem {
	return &fleetMem{status: map[string]string{}, res: map[string]*proto.Resolution{}, always: map[string]map[string]bool{},
		seen: map[[2]string]time.Time{}}
}

func (m *fleetMem) InsertInteraction(ctx context.Context, ix proto.Interaction) error {
	if m.insertGate != nil {
		select {
		case <-m.insertGate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	m.fmu.Lock()
	defer m.fmu.Unlock()
	for i := range m.recs {
		if m.recs[i].Interaction.ID != ix.ID {
			continue
		}
		same := sameDurableApprovalOccurrence(ix, m.recs[i].Interaction)
		startupRelist := same && !ix.Resumable && m.recs[i].Status == "cancelled" && m.recs[i].Resolution == nil
		if ix.CreatedAt.After(m.recs[i].Interaction.CreatedAt) || startupRelist {
			m.recs[i] = db.InteractionRecord{Interaction: ix, Status: "pending"}
			m.status[ix.ID], m.res[ix.ID] = "pending", nil
			delete(m.endedBy, ix.ID)
		}
		return nil
	}
	m.status[ix.ID] = "pending"
	m.recs = append(m.recs, db.InteractionRecord{Interaction: ix, Status: "pending"})
	return nil
}

func (m *fleetMem) UpdateInteractionDeadline(_ context.Context, id string, created, expires time.Time) error {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	if m.deadlineErr != nil {
		return m.deadlineErr
	}
	if m.status[id] != "pending" {
		return errors.New("interaction deadline was not recorded")
	}
	for i := range m.recs {
		if m.recs[i].Interaction.ID == id && m.recs[i].Interaction.CreatedAt.Equal(created) {
			m.recs[i].Interaction.ExpiresAt = expires
			return nil
		}
	}
	return errors.New("interaction deadline was not recorded")
}

func (m *fleetMem) SavePreparedApproval(_ context.Context, interactionID string, createdAt, expiresAt time.Time, family, toolName, machineID, sessionID, idempotencyToken string, envelope []byte) error {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	if m.preparedRows == nil {
		m.preparedRows = map[string]*memPreparedApproval{}
	}
	if old, ok := m.preparedRows[interactionID]; ok {
		if old.state == db.PreparedApprovalPending || old.state == db.PreparedApprovalExecuting || !createdAt.After(old.createdAt) {
			return errors.New("prepared approval already active")
		}
	}
	for _, row := range m.preparedRows {
		if row.idempotencyToken == idempotencyToken && row.interactionID != interactionID {
			return errors.New("duplicate idempotency token")
		}
	}
	m.preparedRows[interactionID] = &memPreparedApproval{
		interactionID: interactionID, createdAt: createdAt.UTC(), expiresAt: expiresAt.UTC(), family: family,
		toolName: toolName, machineID: machineID, sessionID: sessionID, idempotencyToken: idempotencyToken,
		state: db.PreparedApprovalPending, envelope: append([]byte(nil), envelope...),
	}
	return nil
}

func (m *fleetMem) UpdatePreparedApprovalExpiry(_ context.Context, interactionID string, createdAt, expiresAt time.Time, envelope []byte) error {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	row := m.preparedRows[interactionID]
	if row == nil || !row.createdAt.Equal(createdAt.UTC()) || row.state != db.PreparedApprovalPending {
		return errors.New("prepared approval not pending")
	}
	row.expiresAt = expiresAt.UTC()
	if len(envelope) > 0 {
		row.envelope = append([]byte(nil), envelope...)
	}
	return nil
}

func (m *fleetMem) GetPreparedApproval(_ context.Context, interactionID string) (string, time.Time, time.Time, []byte, bool, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	row := m.preparedRows[interactionID]
	if row == nil {
		return "", time.Time{}, time.Time{}, nil, false, nil
	}
	return row.state, row.createdAt, row.expiresAt, append([]byte(nil), row.envelope...), true, nil
}

func (m *fleetMem) ClaimPreparedApprovalExecution(_ context.Context, interactionID string, createdAt, now time.Time) (bool, string, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	row := m.preparedRows[interactionID]
	if row == nil || !row.createdAt.Equal(createdAt.UTC()) {
		return false, "", nil
	}
	if row.state == db.PreparedApprovalPending && row.expiresAt.After(now.UTC()) {
		row.state = db.PreparedApprovalExecuting
		return true, row.state, nil
	}
	return false, row.state, nil
}

func (m *fleetMem) FinishPreparedApproval(_ context.Context, interactionID string, createdAt time.Time, state string) error {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	row := m.preparedRows[interactionID]
	if row == nil || !row.createdAt.Equal(createdAt.UTC()) {
		return nil
	}
	if row.state == db.PreparedApprovalPending || row.state == db.PreparedApprovalExecuting {
		row.state = state
	}
	return nil
}

func (m *fleetMem) ScanPreparedApprovalsByState(_ context.Context, state string, visit func(interactionID string, createdAt, expiresAt time.Time, envelope []byte) error) error {
	m.fmu.Lock()
	var matched []*memPreparedApproval
	for _, row := range m.preparedRows {
		if row.state == state {
			cp := *row
			cp.envelope = append([]byte(nil), row.envelope...)
			matched = append(matched, &cp)
		}
	}
	m.fmu.Unlock()
	for _, row := range matched {
		if err := visit(row.interactionID, row.createdAt, row.expiresAt, row.envelope); err != nil {
			return err
		}
	}
	return nil
}

func (m *fleetMem) InsertResolvedInteraction(ctx context.Context, ix proto.Interaction, res *proto.Resolution) error {
	m.fmu.Lock()
	started, gate, insertErr := m.resolvedInsertStarted, m.resolvedInsertGate, m.resolvedInsertErr
	m.resolvedInsertStarted = nil
	m.fmu.Unlock()
	if started != nil {
		close(started)
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if insertErr != nil {
		return insertErr
	}
	m.fmu.Lock()
	defer m.fmu.Unlock()
	if _, exists := m.status[ix.ID]; exists {
		return errors.New("duplicate interaction id")
	}
	now := time.Now().UTC()
	m.status[ix.ID], m.res[ix.ID] = "resolved", res
	if m.endedBy == nil {
		m.endedBy = map[string]string{}
	}
	m.endedBy[ix.ID] = db.EndedBy(ctx)
	m.recs = append(m.recs, db.InteractionRecord{Interaction: ix, Status: "resolved", Resolution: res, ResolvedAt: &now})
	return nil
}

func (m *fleetMem) MarkResolvedInteractionOutcome(_ context.Context, id string, created time.Time, outcome string, _ time.Time) error {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	if m.resolvedOutcomeErr != nil {
		return m.resolvedOutcomeErr
	}
	if outcome != "saved" && outcome != "not_saved" {
		return errors.New("unknown resolved-interaction outcome")
	}
	if m.status[id] != "resolved" {
		return errors.New("resolved-interaction outcome was not recorded")
	}
	for i := range m.recs {
		if m.recs[i].Interaction.ID != id || !m.recs[i].Interaction.CreatedAt.Equal(created) {
			continue
		}
		var input map[string]json.RawMessage
		if err := json.Unmarshal(m.recs[i].Interaction.ToolInput, &input); err != nil {
			return err
		}
		raw, _ := json.Marshal(outcome)
		input["outcome"] = raw
		updated, err := json.Marshal(input)
		if err != nil {
			return err
		}
		m.recs[i].Interaction.ToolInput = updated
		return nil
	}
	return errors.New("resolved-interaction outcome was not recorded")
}

func (m *fleetMem) MarkInteractionResumable(_ context.Context, id string) (bool, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	if m.status[id] != "pending" {
		return false, nil
	}
	for i := range m.recs {
		if m.recs[i].Interaction.ID == id {
			m.recs[i].Interaction.Resumable = true
		}
	}
	return true, nil
}

func (m *fleetMem) FinishInteraction(ctx context.Context, id, status string, res *proto.Resolution) error {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	if m.status[id] == "pending" {
		m.status[id], m.res[id] = status, res
		if m.endedBy == nil {
			m.endedBy = map[string]string{}
		}
		m.endedBy[id] = db.EndedBy(ctx)
		for i := range m.recs {
			if m.recs[i].Interaction.ID == id {
				m.recs[i].Status = status
			}
		}
	}
	return nil
}

func (m *fleetMem) FinishInteractionOccurrence(ctx context.Context, ix proto.Interaction, status string, res *proto.Resolution) (bool, bool, error) {
	if err := m.InsertInteraction(ctx, ix); err != nil {
		return false, false, err
	}
	m.fmu.Lock()
	defer m.fmu.Unlock()
	for i := range m.recs {
		if m.recs[i].Interaction.ID != ix.ID {
			continue
		}
		if !sameDurableApprovalOccurrence(ix, m.recs[i].Interaction) {
			return false, m.status[ix.ID] != "pending", nil
		}
		if m.status[ix.ID] == "pending" {
			m.status[ix.ID], m.res[ix.ID] = status, res
			if m.endedBy == nil {
				m.endedBy = map[string]string{}
			}
			m.endedBy[ix.ID] = db.EndedBy(ctx)
			m.recs[i].Status, m.recs[i].Resolution = status, res
		}
		if m.status[ix.ID] != status {
			return false, true, errors.New("interaction occurrence already has a different terminal status")
		}
		return true, true, nil
	}
	return false, false, errors.New("interaction occurrence is missing after its insert")
}

// endedAs is who or what ended interaction id, as the history keeps it.
func (m *fleetMem) endedAs(id string) string {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	return m.endedBy[id]
}

func (m *fleetMem) InteractionOutcome(_ context.Context, id string) (string, *proto.Resolution, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	return m.status[id], m.res[id], nil
}

func (m *fleetMem) Interactions(_ context.Context, machine, session string, _ int) ([]db.InteractionRecord, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	out := []db.InteractionRecord{}
	for _, r := range m.recs {
		if (machine == "" || r.Interaction.MachineID == machine) && (session == "" || r.Interaction.SessionID == session) {
			out = append(out, r)
		}
	}
	return out, nil
}

// InteractionsPage is db.InteractionsPage over the kept records, by their interaction's CreatedAt.
func (m *fleetMem) InteractionsPage(_ context.Context, q db.InteractionQuery) (db.InteractionPage, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	if q.Limit <= 0 || q.Limit > 500 {
		q.Limit = 100
	}
	var all []db.InteractionRecord
	for _, r := range m.recs {
		ix := r.Interaction
		if q.Machine != "" && ix.MachineID != q.Machine || q.Session != "" && ix.SessionID != q.Session || q.Kind != "" && ix.Kind != q.Kind ||
			!q.Since.IsZero() && ix.CreatedAt.Before(q.Since) {
			continue
		}
		if !q.Before.IsZero() && !(ix.CreatedAt.Before(q.Before) || q.BeforeID != "" && ix.CreatedAt.Equal(q.Before) && ix.ID < q.BeforeID) {
			continue
		}
		all = append(all, r)
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i].Interaction, all[j].Interaction
		if a.CreatedAt.Equal(b.CreatedAt) {
			return a.ID > b.ID
		}
		return a.CreatedAt.After(b.CreatedAt)
	})
	page := db.InteractionPage{Records: all[:min(len(all), q.Limit)]}
	if len(all) >= q.Limit {
		last := all[q.Limit-1].Interaction
		page.NextBefore, page.NextBeforeID = &last.CreatedAt, last.ID
	}
	return page, nil
}

func (m *fleetMem) AllowAlways(_ context.Context, session, _ string, keys []string) error {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	if m.always[session] == nil {
		m.always[session] = map[string]bool{}
	}
	for _, k := range keys {
		m.always[session][k] = true
	}
	return nil
}

func (m *fleetMem) AlwaysAllowed(_ context.Context, session string, keys []string) (bool, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	for _, k := range keys {
		if !m.always[session][k] {
			return false, nil
		}
	}
	return len(keys) > 0, nil
}

func (m *fleetMem) CopyAlways(_ context.Context, fromSession, toSession string) (int, error) {
	if fromSession == "" || toSession == "" || fromSession == toSession {
		return 0, nil
	}
	m.fmu.Lock()
	defer m.fmu.Unlock()
	src := m.always[fromSession]
	if len(src) == 0 {
		return 0, nil
	}
	if m.always[toSession] == nil {
		m.always[toSession] = map[string]bool{}
	}
	copied := 0
	for k := range src {
		if !m.always[toSession][k] {
			m.always[toSession][k] = true
			copied++
		}
	}
	return copied, nil
}

func (m *fleetMem) MarkSeen(_ context.Context, machine, session string, at time.Time) error {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	m.seen[[2]string{machine, session}] = at
	return nil
}

func (m *fleetMem) SeenTimes(context.Context) (map[[2]string]time.Time, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	out := map[[2]string]time.Time{}
	for k, v := range m.seen {
		out[k] = v
	}
	return out, nil
}

var _ fleetStore = (*fleetMem)(nil)

// fleetOver is fleetMem with some methods replaced, the shared type of the tests' slow, failing or watched fleet stores
// (each type that embeds fleetMem costs the test binary a compiled wrapper per method): a func field set runs instead
// of the method of its name, and passes through by calling the fleetMem itself; a nil one runs fleetMem's own.
type fleetOver struct {
	*fleetMem
	setting            func(ctx context.Context, key string, out any) (bool, error)
	putSetting         func(ctx context.Context, key string, v any) error
	insertInteraction  func(ctx context.Context, ix proto.Interaction) error
	finishInteraction  func(ctx context.Context, id, status string, res *proto.Resolution) error
	finishOccurrence   func(ctx context.Context, ix proto.Interaction, status string, res *proto.Resolution) (bool, bool, error)
	interactionOutcome func(ctx context.Context, id string) (string, *proto.Resolution, error)
	interactionRecord  func(ctx context.Context, id string) (*db.InteractionRecord, error)
	interactions       func(ctx context.Context, machine, session string, limit int) ([]db.InteractionRecord, error)
	interactionsPage   func(ctx context.Context, q db.InteractionQuery) (db.InteractionPage, error)
	allowAlways        func(ctx context.Context, session, tool string, keys []string) error
	alwaysAllowed      func(ctx context.Context, session string, keys []string) (bool, error)
	markSeen           func(ctx context.Context, machine, session string, at time.Time) error
	seenTimes          func(ctx context.Context) (map[[2]string]time.Time, error)
	createTaskPlan     func(ctx context.Context, p db.TaskPlanRow) error
	taskPlan           func(ctx context.Context, id string) (*db.TaskPlanRow, error)
	taskPlans          func(ctx context.Context, conversation string) ([]db.TaskPlanRow, error)
	taskPlansByID      func(ctx context.Context, ids []string) ([]db.TaskPlanRow, error)
	updateTaskPlan     func(ctx context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error)
}

func (o *fleetOver) Setting(ctx context.Context, key string, out any) (bool, error) {
	if o.setting != nil {
		return o.setting(ctx, key, out)
	}
	return o.fleetMem.Setting(ctx, key, out)
}
func (o *fleetOver) PutSetting(ctx context.Context, key string, v any) error {
	if o.putSetting != nil {
		return o.putSetting(ctx, key, v)
	}
	return o.fleetMem.PutSetting(ctx, key, v)
}
func (o *fleetOver) InsertInteraction(ctx context.Context, ix proto.Interaction) error {
	if o.insertInteraction != nil {
		return o.insertInteraction(ctx, ix)
	}
	return o.fleetMem.InsertInteraction(ctx, ix)
}
func (o *fleetOver) FinishInteraction(ctx context.Context, id, status string, res *proto.Resolution) error {
	if o.finishInteraction != nil {
		return o.finishInteraction(ctx, id, status, res)
	}
	return o.fleetMem.FinishInteraction(ctx, id, status, res)
}
func (o *fleetOver) FinishInteractionOccurrence(ctx context.Context, ix proto.Interaction, status string, res *proto.Resolution) (bool, bool, error) {
	if o.finishOccurrence != nil {
		return o.finishOccurrence(ctx, ix, status, res)
	}
	return o.fleetMem.FinishInteractionOccurrence(ctx, ix, status, res)
}
func (o *fleetOver) InteractionOutcome(ctx context.Context, id string) (string, *proto.Resolution, error) {
	if o.interactionOutcome != nil {
		return o.interactionOutcome(ctx, id)
	}
	return o.fleetMem.InteractionOutcome(ctx, id)
}
func (o *fleetOver) InteractionRecord(ctx context.Context, id string) (*db.InteractionRecord, error) {
	if o.interactionRecord != nil {
		return o.interactionRecord(ctx, id)
	}
	return o.fleetMem.InteractionRecord(ctx, id)
}
func (o *fleetOver) Interactions(ctx context.Context, machine, session string, limit int) ([]db.InteractionRecord, error) {
	if o.interactions != nil {
		return o.interactions(ctx, machine, session, limit)
	}
	return o.fleetMem.Interactions(ctx, machine, session, limit)
}
func (o *fleetOver) InteractionsPage(ctx context.Context, q db.InteractionQuery) (db.InteractionPage, error) {
	if o.interactionsPage != nil {
		return o.interactionsPage(ctx, q)
	}
	return o.fleetMem.InteractionsPage(ctx, q)
}
func (o *fleetOver) AllowAlways(ctx context.Context, session, tool string, keys []string) error {
	if o.allowAlways != nil {
		return o.allowAlways(ctx, session, tool, keys)
	}
	return o.fleetMem.AllowAlways(ctx, session, tool, keys)
}
func (o *fleetOver) AlwaysAllowed(ctx context.Context, session string, keys []string) (bool, error) {
	if o.alwaysAllowed != nil {
		return o.alwaysAllowed(ctx, session, keys)
	}
	return o.fleetMem.AlwaysAllowed(ctx, session, keys)
}
func (o *fleetOver) MarkSeen(ctx context.Context, machine, session string, at time.Time) error {
	if o.markSeen != nil {
		return o.markSeen(ctx, machine, session, at)
	}
	return o.fleetMem.MarkSeen(ctx, machine, session, at)
}
func (o *fleetOver) SeenTimes(ctx context.Context) (map[[2]string]time.Time, error) {
	if o.seenTimes != nil {
		return o.seenTimes(ctx)
	}
	return o.fleetMem.SeenTimes(ctx)
}
func (o *fleetOver) CreateTaskPlan(ctx context.Context, p db.TaskPlanRow) error {
	if o.createTaskPlan != nil {
		return o.createTaskPlan(ctx, p)
	}
	return o.fleetMem.CreateTaskPlan(ctx, p)
}
func (o *fleetOver) TaskPlan(ctx context.Context, id string) (*db.TaskPlanRow, error) {
	if o.taskPlan != nil {
		return o.taskPlan(ctx, id)
	}
	return o.fleetMem.TaskPlan(ctx, id)
}
func (o *fleetOver) TaskPlans(ctx context.Context, conversation string) ([]db.TaskPlanRow, error) {
	if o.taskPlans != nil {
		return o.taskPlans(ctx, conversation)
	}
	return o.fleetMem.TaskPlans(ctx, conversation)
}
func (o *fleetOver) TaskPlansByID(ctx context.Context, ids []string) ([]db.TaskPlanRow, error) {
	if o.taskPlansByID != nil {
		return o.taskPlansByID(ctx, ids)
	}
	return o.fleetMem.TaskPlansByID(ctx, ids)
}
func (o *fleetOver) UpdateTaskPlan(ctx context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	if o.updateTaskPlan != nil {
		return o.updateTaskPlan(ctx, id, from, to, tasks, at)
	}
	return o.fleetMem.UpdateTaskPlan(ctx, id, from, to, tasks, at)
}

type fleetTest struct {
	t      *testing.T
	s      *Service
	d      *fleetDevs
	f      *fakeHub
	st     *fleetMem
	cancel context.CancelFunc
}

func (s *Service) snapshotWithCards(ctx context.Context) Snapshot {
	s.loadWorkReport(ctx) // snapshot only reads the work: publishSnapshot loads it first
	return s.addSnapshotCards(ctx, s.snapshot(ctx))
}

func (s *Service) fleetTakeSnapshot(snap Snapshot) {
	if finish := s.fleetKeepSnapshot(snap); finish != nil {
		finish()
	}
}

// newFleetTest is a manager carrying the machine "mac" (named "Mac") with a store, on a fake hub.
func newFleetTest(t *testing.T, modulesOff ...string) *fleetTest {
	t.Helper()
	f := newFakeHub()
	d := newFleetDevs()
	d.add("mac", "Mac")
	st := newFleetMem()
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t), Devices: d, ModulesOff: modulesOff})
	return &fleetTest{t: t, s: s, d: d, f: f, st: st}
}

func newFleetTestNoStore(t *testing.T) *fleetTest {
	t.Helper()
	f := newFakeHub()
	d := newFleetDevs()
	d.add("mac", "Mac")
	s := New(Options{Hub: f, Logf: testLogf(t), Devices: d})
	return &fleetTest{t: t, s: s, d: d, f: f}
}
func (ft *fleetTest) event(machine, name string, params any) bool {
	b, _ := json.Marshal(params)
	return ft.s.NodeEvent(machine, name, b)
}

// sessions has machine's node list sessions (sessions.changed).
func (ft *fleetTest) sessions(machine string, list ...proto.Session) {
	ft.d.setSessions(machine, append([]proto.Session(nil), list...))
	ft.event(machine, "sessions.changed", map[string]any{"sessions": list})
}

// listed lists machine's sessions on its node (sessions), then in the fake hub's copy, as the fixtures set both.
func (ft *fleetTest) listed(machine string, list ...proto.Session) {
	ft.sessions(machine, list...)
	ft.f.setSessions(machine, list...)
}

// waitPending waits for n pending interactions.
func (ft *fleetTest) waitPending(n int) []proto.Interaction {
	ft.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := ft.s.pendingInteractions()
		if len(got) == n {
			return got
		}
		if time.Now().After(deadline) {
			ft.t.Fatalf("pending = %d, want %d", len(got), n)
		}
		time.Sleep(5 * time.Millisecond) // sleep-ok: poll interval of a deadline loop; moved unchanged from fleet_harness_test.go (#22546)
	}
}

// toldOf are the params of what the hub was told of kind event, in order.
func (ft *fleetTest) toldOf(event string) []json.RawMessage {
	ft.f.mu.Lock()
	defer ft.f.mu.Unlock()
	var out []json.RawMessage
	for _, t := range ft.f.told {
		if t.event == event {
			out = append(out, t.params)
		}
	}
	return out
}

// lastList is the last list the hub was told for machine (fleet.sessions).
func (ft *fleetTest) lastList(machine string) []proto.Session {
	ft.t.Helper()
	list := ft.toldOf(assistantwire.EventFleetSessions)
	for i := len(list) - 1; i >= 0; i-- {
		var p assistantwire.FleetSessions
		if json.Unmarshal(list[i], &p) == nil && string(p.MachineID) == machine {
			return p.Sessions
		}
	}
	return nil
}

// pushesOf are the pushes the hub was asked for of kind, waited for a little (they go off the caller's way).
func (ft *fleetTest) pushesOf(kind string, n int, wait time.Duration) []Notification {
	deadline := time.Now().Add(wait)
	for {
		ft.f.mu.Lock()
		var out []Notification
		for _, p := range ft.f.pushes {
			if p.Kind == kind {
				out = append(out, p)
			}
		}
		ft.f.mu.Unlock()
		if len(out) >= n || time.Now().After(deadline) {
			return out
		}
		time.Sleep(10 * time.Millisecond) // sleep-ok: poll interval of a deadline loop; moved unchanged from fleet_harness_test.go (#22546)
	}
}

// endFleetQueue ends s's fleet queue (inOrder) when a synctest bubble's test ends, once the rest has settled: it lives
// as long as the Service, and a bubble's goroutines must all end with its test.
func endFleetQueue(t *testing.T, s *Service) {
	t.Cleanup(func() {
		synctest.Wait()
		q := &s.fleet.q
		q.once.Do(func() { q.ch = make(chan func()) }) // never started: none may start now
		close(q.ch)
	})
}

// fleetBubble runs fn on a newFleetTestNoStore in a synctest bubble, where the finished push's delay and the windows
// pushesOf waits pass on the bubble's clock: a window that is to see no push ends only once nothing in the bubble can
// run before its end, so a push decided or sent late still lands in it.
func fleetBubble(t *testing.T, fn func(t *testing.T, ft *fleetTest)) {
	synctest.Test(t, func(t *testing.T) {
		ft := newFleetTestNoStore(t)
		endFleetQueue(t, ft.s)
		fn(t, ft)
	})
}

// runFleetBubble is fleetBubble as t's subtest name.
func runFleetBubble(t *testing.T, name string, fn func(t *testing.T, ft *fleetTest)) {
	t.Run(name, func(t *testing.T) { fleetBubble(t, fn) })
}

// runBubble runs fn as t's subtest name in a synctest bubble of its own.
func runBubble(t *testing.T, name string, fn func(t *testing.T)) {
	t.Run(name, func(t *testing.T) { synctest.Test(t, fn) })
}

// ids are the pending interactions' ids, sorted.
func ids(list []proto.Interaction) []string {
	out := []string{}
	for _, ix := range list {
		out = append(out, ix.ID)
	}
	sort.Strings(out)
	return out
}

var errNode = errors.New("the node refused")

func init() { _ = apierr.ErrOffline }

func (d *fleetDevs) Follow(context.Context, string, string, bool) error { return nil }

// devsOver is fleetDevs with some methods replaced, the shared type of the tests' watched or answering computers (each
// type that embeds fleetDevs costs the test binary a compiled wrapper per method): overDevs points each func field at
// fleetDevs' own method, and a test replaces the ones it answers.
type devsOver struct {
	*fleetDevs
	has              func(id string) bool
	nodeAnnounced    func(id, capability string) bool
	callNode         func(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error)
	follow           func(ctx context.Context, machine, session string, on bool) error
	list             func() []devices.Summary
	sessions         func(id string) ([]proto.Session, bool)
	appendSessions   func(dst []proto.Session, id string) ([]proto.Session, bool)
	sessionsWhere    func(id string, keep func(*proto.Session) bool) ([]proto.Session, bool)
	usageAccounts    func(ctx context.Context) []proto.UsageAccount
	capacitySnapshot func(ctx context.Context) proto.CapacitySnapshot
}

func overDevs(d *fleetDevs) *devsOver {
	return &devsOver{fleetDevs: d, has: d.Has, nodeAnnounced: d.NodeAnnounced, callNode: d.CallNode, follow: d.Follow, list: d.List,
		sessions: d.Sessions, appendSessions: d.AppendSessions, sessionsWhere: d.SessionsWhere, usageAccounts: d.UsageAccounts,
		capacitySnapshot: d.CapacitySnapshot}
}
func (o *devsOver) Has(id string) bool                       { return o.has(id) }
func (o *devsOver) NodeAnnounced(id, capability string) bool { return o.nodeAnnounced(id, capability) }
func (o *devsOver) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	return o.callNode(ctx, id, method, params)
}
func (o *devsOver) Follow(ctx context.Context, machine, session string, on bool) error {
	return o.follow(ctx, machine, session, on)
}
func (o *devsOver) List() []devices.Summary                    { return o.list() }
func (o *devsOver) Sessions(id string) ([]proto.Session, bool) { return o.sessions(id) }
func (o *devsOver) AtomicSessionsSnapshot(dst []proto.Session, id string) ([]proto.Session, bool, bool) {
	_, _, complete := o.fleetDevs.snapshot(nil, id, false)
	if dst == nil {
		list, ok := o.sessions(id)
		return list, ok, ok && complete
	}
	list, ok := o.appendSessions(dst, id)
	return list, ok, ok && complete
}
func (o *devsOver) UsageAccounts(ctx context.Context) []proto.UsageAccount {
	return o.usageAccounts(ctx)
}
func (o *devsOver) CapacitySnapshot(ctx context.Context) proto.CapacitySnapshot {
	return o.capacitySnapshot(ctx)
}
func (o *devsOver) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	return o.appendSessions(dst, id)
}
func (o *devsOver) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	return o.sessionsWhere(id, keep)
}

func (d *fleetDevs) Watched(id, session string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.watched[[2]string{id, session}]
}

// watchSession has an app open machine id's session (on) or close it.
func watchSession(d *fleetDevs, id, session string, on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.watched == nil {
		d.watched = map[[2]string]bool{}
	}
	d.watched[[2]string{id, session}] = on
}

// HeldMessages are the messages the test holds for machine's Agents (held), as the devices' index answers them; the
// calls are counted (heldAsked, heldLang).
func (d *fleetDevs) HeldMessages(machine string, lang i18n.Lang) map[string][]proto.UndeliveredMessage {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.heldAsked == nil {
		d.heldAsked, d.heldLang = map[string]int{}, map[string]i18n.Lang{}
	}
	d.heldAsked[machine]++
	d.heldLang[machine] = lang
	var out map[string][]proto.UndeliveredMessage
	for sid, list := range d.held[machine] {
		if out == nil {
			out = map[string][]proto.UndeliveredMessage{}
		}
		out[sid] = slices.Clone(list)
	}
	return out
}

func (d *fleetDevs) HeldRetry(_ context.Context, sid, msg string) (bool, error) {
	return devsHeldAct(d, "retry", sid, msg)
}

func (d *fleetDevs) HeldDelete(_ context.Context, sid, msg string) (bool, error) {
	return devsHeldAct(d, "delete", sid, msg)
}

// AgentTransfer notes t and answers it with transfer (a done file at the path asked when that is nil).
func (d *fleetDevs) AgentTransfer(_ context.Context, t devices.AgentTransfer) (devices.AgentTransferResult, error) {
	d.mu.Lock()
	d.transfers = append(d.transfers, t)
	answer := d.transfer
	d.mu.Unlock()
	if answer != nil {
		return answer(t)
	}
	return devices.AgentTransferResult{ID: "t1", Kind: proto.FilePackFile, Name: "report.pdf", Source: t.Path,
		ResultPath: "/home/me/Downloads/Persona/report.pdf", Size: 2048, SHA256: "abababababababababababababababababababababababababababababababab"}, nil
}

// devsHeldAct notes Retry or Delete (what) on d's held message msg of session sid, found on any machine or not; one
// found is answered heldErr, and a Delete that succeeds takes it away.
func devsHeldAct(d *fleetDevs, what, sid, msg string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.heldActs = append(d.heldActs, what+" "+sid+"/"+msg)
	for _, bySession := range d.held {
		if i := slices.IndexFunc(bySession[sid], func(m proto.UndeliveredMessage) bool { return m.ID == msg }); i >= 0 {
			if what == "delete" && d.heldErr == nil {
				bySession[sid] = slices.Delete(slices.Clone(bySession[sid]), i, i+1)
			}
			return true, d.heldErr
		}
	}
	return false, nil
}

// memA2AStore embeds memStore and adds an in-memory a2aStore implementation so A2A
// subagent launch, visibility decoupling, and restart-persistence tests always execute
// under `go test -race` even when PERSONA_TEST_DATABASE_URL is not configured.
type memA2AStore struct {
	memStore
	mu            sync.Mutex
	rows          map[string]db.A2ARow
	launchQueries int
	onReady       func(ctx context.Context) // runs first in each A2AReady (nil: none)
}

func newMemA2AStore() *memA2AStore {
	return &memA2AStore{rows: map[string]db.A2ARow{}}
}

func (m *memA2AStore) A2ACreate(_ context.Context, r db.A2ARow) (*db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, old := range m.rows {
		if old.Owner == r.Owner && old.Request == r.Request {
			cp := old
			return &cp, nil
		}
	}
	if r.Created.IsZero() {
		r.Created = time.Now().UTC()
	}
	if r.State == a2aSubmitted {
		for _, old := range m.rows {
			if old.TargetMachine == r.TargetMachine && old.TargetSession == r.TargetSession && !relaypriority.A2ATerminal(old.State) {
				r.State = a2aQueued
				break
			}
		}
	}
	r.Revision = 1
	m.rows[r.ID] = r
	cp := r
	return &cp, nil
}

func (m *memA2AStore) A2ARequest(_ context.Context, owner, request string) (*db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rows {
		if r.Owner == owner && r.Request == request {
			cp := r
			return &cp, nil
		}
	}
	return nil, nil
}

func (m *memA2AStore) A2AGet(_ context.Context, id string) (*db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[id]
	if !ok {
		return nil, nil
	}
	cp := r
	return &cp, nil
}

func (m *memA2AStore) A2AList(_ context.Context, owner, machine, session, contextID, state, _ string, participant bool, _ *time.Time, limit int) ([]db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.A2ARow
	for _, r := range m.rows {
		ownerMatch := r.Owner == owner && (participant || machine == "" || (r.TargetMachine == machine && r.TargetSession == session))
		targetMatch := participant && r.TargetMachine == machine && r.TargetSession == session
		if !ownerMatch && !targetMatch {
			continue
		}
		if contextID != "" && r.Context != contextID {
			continue
		}
		if state != "" && r.State != state && !(state == a2aSubmitted && r.State == a2aQueued) {
			continue
		}
		out = append(out, r)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (m *memA2AStore) A2ACount(ctx context.Context, owner, machine, session, contextID, state string, after *time.Time) (int, error) {
	rows, err := m.A2AList(ctx, owner, machine, session, contextID, state, "", false, after, 0)
	return len(rows), err
}

func (m *memA2AStore) A2AUpdate(_ context.Context, r *db.A2ARow, _ time.Time, _ *time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	old, ok := m.rows[r.ID]
	if !ok || old.Revision != r.Revision {
		return false, nil
	}
	r.Revision++
	m.rows[r.ID] = *r
	return true, nil
}

func (m *memA2AStore) A2AClaim(_ context.Context, limit int) ([]db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.A2ARow
	for _, r := range m.rows {
		if !relaypriority.A2ATerminal(r.State) && r.State != a2aQueued {
			out = append(out, r)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (m *memA2AStore) A2AReady(ctx context.Context, _, _ string) error {
	if m.onReady != nil {
		m.onReady(ctx)
	}
	return nil
}

func (m *memA2AStore) A2ADispatches(_ context.Context, owner, machine, session string, since time.Time) ([]db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.A2ARow
	for _, r := range m.rows {
		var body a2aBody
		if json.Unmarshal(r.Body, &body) != nil || body.Launch == nil {
			continue
		}
		isTarget := r.TargetMachine == machine && r.TargetSession == session
		if r.Owner != owner && !isTarget {
			continue
		}
		if isTarget || !r.Created.Before(since) || !relaypriority.A2ATerminal(r.State) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memA2AStore) A2ALaunchesForTargets(_ context.Context, machine string, sessions []string) ([]db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.launchQueries++
	want := make(map[string]bool, len(sessions))
	for _, sid := range sessions {
		want[sid] = true
	}
	var out []db.A2ARow
	for _, r := range m.rows {
		if r.TargetMachine != machine || !want[r.TargetSession] || r.SourceSession == "" {
			continue
		}
		var body a2aBody
		if json.Unmarshal(r.Body, &body) != nil || body.Launch == nil {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func memA2AFixture(t *testing.T) (*Service, *a2aTestHub, *memA2AStore, a2aCaller, a2aRef) {
	t.Helper()
	st := newMemA2AStore()
	f := newFakeHub()
	h := &a2aTestHub{fakeHub: f}
	f.hello.Agents.A2A = assistantwire.A2AConfig{} // default scope: Machines == nil, Launch == nil
	f.hello.Agents.Dispatch.Enabled = nil          // dispatch switch off by default
	from, peer := a2aRef{"mac", "caller-0001"}, a2aRef{"box", "runtime.peer-0001"}
	f.sessions[from.Machine] = []proto.Session{{SessionID: from.Session, Status: proto.StatusWorking, Agent: "claude", PermissionMode: "acceptEdits"}}
	f.sessions[peer.Machine] = []proto.Session{{SessionID: peer.Session, Status: proto.StatusIdle, Agent: "pi",
		SourceKind: "runtime", Capabilities: &proto.SessionCapabilities{Send: true, Read: true}}}
	s := New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)})
	s.models().AllowAllDiscovered(true)
	return s, h, st, a2aSessionCaller(from), peer
}

// a2aTestHub notes each session.a2a.send in sends and answers it sendResp (nil: {}) and sendErr; the first blockOn
// sends close entered and wait for release (or their call's end) first. With info set it answers node.info from it,
// noting the device in infoCalls: infoErr fails the call, and infoWait holds it until the call ends.
type a2aTestHub struct {
	*fakeHub
	sends            []DeviceCall
	sendResp         json.RawMessage
	sendErr          error
	wakes            chan DeviceCall
	blockOn          int
	entered, release chan struct{}
	releaseOnce      sync.Once
	info             map[string]proto.NodeInfo
	infoErr          error
	infoWait         bool
	infoCalls        []string
}

// unblock releases a send blockOn holds, once.
func (h *a2aTestHub) unblock() {
	if h.release != nil {
		h.releaseOnce.Do(func() { close(h.release) })
	}
}

func (h *a2aTestHub) DeviceCall(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
	if call.Method == "node.info" && h.info != nil {
		h.mu.Lock()
		h.infoCalls = append(h.infoCalls, call.Device)
		wait, err, info := h.infoWait, h.infoErr, h.info[call.Device]
		h.mu.Unlock()
		if wait {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, err
		}
		return json.Marshal(info)
	}
	if call.Method == "session.a2a.send" {
		h.mu.Lock()
		block := h.blockOn > 0
		if block {
			h.blockOn--
		}
		entered, release := h.entered, h.release
		h.mu.Unlock()
		if block {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		h.mu.Lock()
		h.sends = append(h.sends, call)
		resp, sendErr := h.sendResp, h.sendErr
		h.mu.Unlock()
		if resp == nil {
			resp = json.RawMessage(`{}`)
		}
		return resp, sendErr
	}
	if call.Method == "session.a2a.wake" && h.wakes != nil {
		h.wakes <- call
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &p)
		return json.Marshal(map[string]any{"session": proto.Session{SessionID: p.SessionID}})
	}
	return h.fakeHub.DeviceCall(ctx, call)
}

func (h *a2aTestHub) sentCalls() []DeviceCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]DeviceCall, len(h.sends))
	copy(out, h.sends)
	return out
}

func (h *a2aTestHub) nodeInfoCalls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.infoCalls))
	copy(out, h.infoCalls)
	return out
}

// closeTestService has one idle Claude agent open in a pane on "mac" (the node's list) whose node takes session.retire.
func closeTestService(t *testing.T, edit func(*proto.Session)) (*fleetTest, proto.Session) {
	t.Helper()
	ft := newFleetTest(t)
	ft.f.mu.Lock()
	ft.f.sessions["mac"] = nil // the fake hub reaches mac's node
	ft.f.mu.Unlock()
	row := proto.Session{MachineID: "mac", SessionID: "open-claude", Agent: "claude", Title: "open", PaneID: "w1:p1",
		Status: proto.StatusIdle, State: proto.StateIdle, StartedByPersona: true, UpdatedAt: time.Now().Add(-time.Hour).UTC()}
	if edit != nil {
		edit(&row)
	}
	ft.d.setSessions("mac", []proto.Session{row})
	return ft, row
}

func retiredOf(ft *fleetTest) []string {
	ft.f.mu.Lock()
	defer ft.f.mu.Unlock()
	return append([]string(nil), ft.f.retired...)
}

func archivedIDs(t *testing.T, s *Service) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, row := range archiveRows(t, s) {
		out[row.SessionID] = true
	}
	return out
}

// answerArchiveCard answers the next card on the phone (allow or decline) and returns it; fails when none comes.
func answerArchiveCard(t *testing.T, s *Service, allow bool, shown chan<- proto.Interaction) {
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) { // sleep-ok: poll interval of a deadline loop; moved unchanged from agent_archive_tools_test.go (#22546)
		if qs := s.pendingQuestions(); len(qs) == 1 {
			raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
			if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: qs[0].ID, Answer: raw}); err != nil {
				t.Error(err)
			}
			shown <- qs[0]
			return
		}
	}
	t.Error("no card on the phone")
	close(shown)
}

func archiveRequest(s *Service, mid, sid, role string, archived bool) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.SetPathValue("sid", sid)
	r.Header.Set(RoleHeader, role)
	s.setAgentSessionArchive(w, r, mid, archived)
	return w
}

func archiveRows(t *testing.T, s *Service) []proto.Session {
	t.Helper()
	w := httptest.NewRecorder()
	s.listArchivedSessions(w, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/archived", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("archives: %d %s", w.Code, w.Body)
	}
	var body struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Sessions
}

func setAgentLanguage(f *fakeHub, locale string) {
	f.mu.Lock()
	f.hello.Locale = locale
	f.mu.Unlock()
}

// leadTakeEnv is a quiet service whose conversation lead0001 is a direction's lead beside the main conversation conv1.
func leadTakeEnv(t *testing.T, box ...proto.Session) (*Service, *fakeHub) {
	t.Helper()
	s, f := newQuietService(t)
	f.known["lead0001"] = true
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "lead0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead0001"} })
	f.setSessions("box", box...)
	return s, f
}

var _ = devicewire.AssistantModeActor

func namingReply(w http.ResponseWriter, text string) {
	_ = json.NewEncoder(w).Encode(map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "stop_reason": "end_turn", "usage": map[string]int{"input_tokens": 100, "output_tokens": 10}})
}

func stoppedWithCause(sid string, cause proto.StopCause) proto.Session {
	c := stoppedBoxAgent(sid)
	c.Capabilities.StopCause = cause
	return c
}

// stoppedBoxAgent is agent sid of box as a node after #4754 lists it once it stopped: read-only, its terminal kept.
func stoppedBoxAgent(sid string) proto.Session {
	c := boxAgent(sid)
	c.Status, c.State = proto.StatusOffline, ""
	c.Capabilities, c.ReadOnlyReason = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}, "stopped"
	return c
}

// resumingNode has box's node answer session.start as a resume does: the same session, running again.
func resumingNode(f *fakeHub) {
	f.answerNode(DeviceSessionStart, func(_ string, params json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		id, _ := p["resume_session_id"].(string)
		return map[string]any{"session": proto.Session{SessionID: id, Agent: "claude", Status: proto.StatusIdle}}, nil
	})
}

// startCalls are the session.start params the nodes were asked for. A resume's or a task's own route id and source
// (#26538) are left out unless routes is set.
func startCalls(f *fakeHub, routes ...bool) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, c := range f.calls {
		if c.Method != DeviceSessionStart {
			continue
		}
		var p map[string]any
		_ = json.Unmarshal(c.Params, &p)
		if id, _ := p["client_msg_id"].(string); len(routes) == 0 && (strings.HasPrefix(id, "agent-resume:") || strings.HasPrefix(id, "task-start:") || strings.HasPrefix(id, "asend_")) {
			// Routing ids (agent-resume:/task-start:) and the random per-call agent_send fallback
			// (#26924) are not part of the exact start-param contract under assertion.
			delete(p, "client_msg_id")
		}
		if src, ok := p["message_source"].(map[string]any); len(routes) == 0 && (p["message_source"] == nil || ok && src["title"] == nil) {
			delete(p, "message_source")
		}
		out = append(out, p)
	}
	return out
}

// releaseBoxLink marks sid's link on todo released and drops it from the active index, the in-memory effect of
// releaseStoppedAgents after the agent stopped.
func releaseBoxLink(t *testing.T, s *Service, todoID, sid string) {
	t.Helper()
	at := time.Now().UTC()
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	todo, ok := s.todos.todos[todoID]
	if !ok {
		t.Fatalf("no todo %s", todoID)
	}
	found := false
	for i := range todo.Agents {
		if todo.Agents[i].MachineID == "box" && todo.Agents[i].SessionID == sid {
			todo.Agents[i].ReleasedAt = &at
			found = true
		}
	}
	if !found {
		t.Fatalf("todo %s has no agent box/%s", todoID, sid)
	}
	delete(s.todos.activeBySession, [2]string{"box", sid})
}

// planMemStore is memStore with the task plans and the feed, in memory.
type planMemStore struct {
	*memStore
	pmu   sync.Mutex
	plans map[string]db.TaskPlanRow
	feed  []db.FeedRow
	onPut func(key string, v any) // sees each PutSetting before memStore writes it (nil: none)
	// onTaskPlan runs first in each TaskPlan, and onTaskPlansByID in each TaskPlansByID, which fails with its error
	// (nil: none).
	onTaskPlan      func(ctx context.Context)
	onTaskPlansByID func(ctx context.Context, ids []string) error
}

func (m *planMemStore) PutSetting(ctx context.Context, key string, v any) error {
	if m.onPut != nil {
		m.onPut(key, v)
	}
	return m.memStore.PutSetting(ctx, key, v)
}

func (m *planMemStore) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	m.plans[p.ID] = p
	return nil
}

func (m *planMemStore) TaskPlan(ctx context.Context, id string) (*db.TaskPlanRow, error) {
	if m.onTaskPlan != nil {
		m.onTaskPlan(ctx)
	}
	m.pmu.Lock()
	defer m.pmu.Unlock()
	p, ok := m.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	return &p, nil
}

func (m *planMemStore) TaskPlans(_ context.Context, conversation string) ([]db.TaskPlanRow, error) {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range m.plans {
		if p.Conversation == conversation {
			out = append(out, p)
		}
	}
	return out, nil
}

func (m *planMemStore) TaskPlansByID(ctx context.Context, ids []string) ([]db.TaskPlanRow, error) {
	if m.onTaskPlansByID != nil {
		if err := m.onTaskPlansByID(ctx, ids); err != nil {
			return nil, err
		}
	}
	m.pmu.Lock()
	defer m.pmu.Unlock()
	var out []db.TaskPlanRow
	for _, id := range ids {
		if p, ok := m.plans[id]; ok {
			out = append(out, p)
		}
	}
	return out, nil
}

func (m *planMemStore) StartedTaskPlansForTodo(_ context.Context, todoID string) (out []db.TaskPlanRow, err error) {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	for _, row := range m.plans {
		if plan := planFromRow(row); plan.State == planStarted && slices.ContainsFunc(plan.Tasks, func(task PlanTask) bool { return task.TodoID == todoID }) {
			out = append(out, row)
		}
	}
	return
}

func (m *planMemStore) TaskPlansMadeSince(_ context.Context, since time.Time) ([]db.TaskPlanRow, error) {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range m.plans {
		if p.CreatedAt.Before(since) || p.State != planStarted && p.State != planDismissed {
			continue
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b db.TaskPlanRow) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (m *planMemStore) AppendFeed(_ context.Context, r db.FeedRow) error {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	m.feed = append(m.feed, r)
	return nil
}

func (m *planMemStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	for i := len(m.feed) - 1; i >= 0; i-- {
		if m.feed[i].ID == id {
			r := m.feed[i]
			return &r, nil
		}
	}
	return nil, nil
}

func (m *planMemStore) Feed(_ context.Context, conversation string, since time.Time, limit int) ([]db.FeedRow, error) {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	var out []db.FeedRow
	for _, r := range m.feed {
		if r.Conversation == conversation && r.At.After(since) && (limit <= 0 || len(out) < limit) {
			out = append(out, r)
		}
	}
	return out, nil
}

// secretary is an agent the main conversation did not hand out (a long-lived one the user opened), working on no todo.
func secretary(f *fakeHub) {
	f.setSessions("box", proto.Session{SessionID: "sec00001", MachineID: "box", Cwd: "/code/desk", Agent: "claude", Title: "秘书",
		Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now()})
}

// taskCardWake is the wake on task todoID's card in conversation conv ("" without one, or without a body).
func taskCardWake(s *Service, conv, todoID string) string {
	items, _, _ := s.feed(context.Background(), conv, time.Time{})
	for _, it := range items {
		if it.Kind != feedTask || it.Ref != todoID {
			continue
		}
		var body taskCardBody
		if len(it.Body) > 0 && json.Unmarshal(it.Body, &body) != nil {
			return "unreadable"
		}
		return body.Wake
	}
	return ""
}

// sendArgs are agent_send's arguments to agent sid of box, with task as raw JSON ("": left out).
func sendArgs(sid, text, task string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"machine": "box", "session_id": sid, "text": text})
	if task == "" {
		return b
	}
	return json.RawMessage(strings.TrimSuffix(string(b), "}") + `,"task":` + task + `}`)
}

// boxAgent is an idle agent sid on box, its title its id.
func boxAgent(sid string) proto.Session {
	return proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/" + sid, Agent: "claude", Title: sid, Status: proto.StatusIdle,
		State: proto.StateIdle, UpdatedAt: time.Now()}
}

// onBoxTask puts agent sid of box on a new todo of origin ("": the user's own), supervised by origin when doneWhen is
// given, closed when closed.
func onBoxTask(t *testing.T, s *Service, sid, origin string, closed bool, doneWhen ...string) Todo {
	t.Helper()
	ctx := t.Context()
	todo, err := s.createTodo(ctx, "Task of "+sid, "notes of "+sid, origin, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(doneWhen) > 0 {
		s.superviseTodo(ctx, todo.ID, origin, doneWhen, 30)
	}
	if err := s.linkTodoAgent(ctx, todo.ID, "box", sid, todo.Title, "/code/"+sid, "claude"); err != nil {
		t.Fatal(err)
	}
	if closed {
		if err := s.failTodo(ctx, todo.ID, "test"); err != nil {
			t.Fatal(err)
		}
	}
	return todo
}

// speedTier11141 adds speed through JSON, as the settings and MCP callers do. Keeping the construction on the wire
// shape lets the acceptance test compile on a hub whose ModelTier does not have the field yet.
func speedTier11141(t *testing.T, tier models.ModelTier, speed string) models.ModelTier {
	t.Helper()
	raw, err := json.Marshal(tier)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if speed != "" {
		fields["speed"] = speed
	}
	raw, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &tier); err != nil {
		t.Fatal(err)
	}
	return tier
}

func speedTask11141(t *testing.T, task PlanTask, speed string) PlanTask {
	t.Helper()
	raw, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if speed != "" {
		fields["speed"] = speed
	}
	raw, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &task); err != nil {
		t.Fatal(err)
	}
	return task
}

func speedField11141(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	speed, _ := fields["speed"].(string)
	return speed
}

func newSpeedAgentService11141(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := healthHub()
	f.launcherList = []proto.Launcher{{Name: "codex", Agent: "codex"}, {Name: "claude", Agent: "claude"}, {Name: "agy", Agent: "agy"}}
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main-0000-0000" })
	return s, f
}

type speedToolOutcome11141 struct {
	result             proto.ToolResult
	card               *proto.Interaction
	startsBeforeAnswer int
}

// runSpeedTool11141 answers a card if the call makes one, but also returns a call refused before a card. It never
// leaves a watcher behind waiting for a card that a correct refusal did not create.
func runSpeedTool11141(t *testing.T, s *Service, f *fakeHub, call ToolCall, allow bool) speedToolOutcome11141 {
	t.Helper()
	call.Arguments = json.RawMessage(strings.TrimSpace(string(call.Arguments)))
	result := make(chan proto.ToolResult, 1)
	go func() { result <- s.Tool(context.Background(), call) }()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for {
		if questions := s.pendingQuestions(); len(questions) == 1 {
			q := questions[0]
			out := speedToolOutcome11141{card: &q, startsBeforeAnswer: len(startsOf(f))}
			raw, err := json.Marshal(proto.Resolution{Allow: &allow})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: q.ID, Answer: raw}); err != nil {
				t.Fatal(err)
			}
			select {
			case out.result = <-result:
				return out
			case <-timeout.C:
				t.Fatal("tool did not return after its card was answered")
			}
		}
		select {
		case res := <-result:
			return speedToolOutcome11141{result: res}
		case <-tick.C:
		case <-timeout.C:
			t.Fatal("tool neither returned nor showed its approval card")
		}
	}
}

// startedHostFixture is memA2AFixture (an Agent on mac, A2A on its default scope) with Agent dispatch on, answers in
// English and the starts answered with the session id the launch reserved. Every computer lists launchers.
func startedHostFixture(t *testing.T, launchers []proto.Launcher) (*Service, *a2aTestHub, *memA2AStore, a2aCaller) {
	t.Helper()
	s, h, st, parent, _ := memA2AFixture(t)
	h.fakeModel(t)
	on := true
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hello.Locale = string(i18n.En)
	h.hello.Agents.Dispatch.Enabled = &on
	h.launcherList = launchers
	h.startReply = func(args map[string]any, row *proto.Session) *proto.StartInstead {
		if id, _ := args["session_id"].(string); id != "" {
			row.SessionID = id
		}
		return nil
	}
	return s, h, st, parent
}

// startedCall is the Agent's call of one of its tools.
func startedCall(ctx context.Context, s *Service, parent a2aCaller, tool, args string) proto.ToolResult {
	return s.mcpCall(ctx, parent.Ref.Machine, parent.Ref.Session, tool, json.RawMessage(args), false)
}

// switchDevs says whether the manager's computers are old: unless they are, their nodes announced
// launcher_switch_now.
type switchDevs struct{ old bool }

// switchRig is a manager with the computer "mac" whose agents s1… a test lists; the node's session.modes and
// session.send go to the fake hub (f.calls), answered by f.nodes.
func switchRig(t *testing.T) (*fleetTest, *switchDevs) {
	t.Helper()
	return switchRigOn(t, nil)
}

// switchRigOn is switchRig with st as its database (nil: none).
func switchRigOn(t *testing.T, st Store) (*fleetTest, *switchDevs) {
	t.Helper()
	f := newFakeHub()
	f.sessions["mac"] = nil
	sw, d := &switchDevs{}, overDevs(newFleetDevs())
	d.nodeAnnounced = func(id, capability string) bool {
		return !sw.old && (capability == nodeproto.LauncherSwitchNow || capability == nodeproto.LauncherSwitchIdle) && d.Has(id)
	}
	d.add("mac", "Mac")
	opts := Options{Hub: f, Logf: testLogf(t), Devices: d}
	if st != nil {
		opts.Store = func() Store { return st }
	}
	s := New(opts)
	return &fleetTest{t: t, s: s, d: d.fleetDevs, f: f}, sw
}

// nodeCalls are the session.modes and session.send calls the node got, in order.
func nodeCalls(f *fakeHub) []DeviceCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []DeviceCall
	for _, c := range f.calls {
		if c.Method == DeviceSessionModes || c.Method == DeviceSessionSend || c.Method == DeviceSessionSwitch {
			out = append(out, c)
		}
	}
	return out
}

func switchTool(ft *fleetTest, args map[string]any) (string, error) {
	raw, _ := json.Marshal(args)
	return ft.s.runTool(context.Background(), "server", "conv1", "agent_switch", raw)
}

// cardAwaited: card id's waiter is done announcing it (its route, the relay and lists that publishes) and waits on it.
func cardAwaited(s *Service, id string) bool {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[id] // await makes resolved once the announcement is done (awaitOnce)
	return p != nil && p.resolved != nil
}

func waitAgentTabNaming(t *testing.T, s *Service) {
	t.Helper()
	done := make(chan struct{})
	go func() { s.agentNaming().NamingPasses().Wait(); close(done) }()
	recvWithin(t, done, 5*time.Second, "background tab naming did not finish")
}

// agentTasksOn turns assistant.agent_tasks on.
func agentTasksOn(t *testing.T, s *Service) {
	t.Helper()
	setSettings(t, s, func(v *Settings) { v.AgentTasks = ptr(true) })
}

func closeOnEnd(t *testing.T, s *Service, on bool) {
	t.Helper()
	setSettings(t, s, func(v *Settings) { v.CloseEndedTerminals = &on })
}

// retireCalls are the node calls that stop or close an agent, each with what it asked.
func retireCalls(f *fakeHub) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if c.Method != deviceSessionStop && c.Method != nodeproto.StopIfIdle && c.Method != deviceSessionRetire && c.Method != "session.close" {
			continue
		}
		var a map[string]any
		_ = json.Unmarshal(c.Params, &a)
		out = append(out, c.Method+" "+closeArgs(a))
	}
	return out
}

func closeArgs(a map[string]any) string {
	var parts []string
	for _, k := range []string{"retire", "close_terminal", "after_exit", "stop_cause"} {
		if v, ok := a[k]; ok {
			parts = append(parts, k+"="+strings.Trim(strings.ReplaceAll(closeArgString(v), `"`, ""), " "))
		}
	}
	return strings.Join(parts, ",")
}

func closeArgString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func transferEnv(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	s, f := newQuietService(t)
	f.known["lead0001"] = true
	f.known["lead0002"] = true
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true},
		proto.Session{SessionID: "lead0001", MachineID: "server", Assistant: true},
		proto.Session{SessionID: "lead0002", MachineID: "server", Assistant: true},
		proto.Session{SessionID: "side0001", MachineID: "server", Assistant: true})
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead0001", "lead0002"} })
	working := boxAgent("work0001")
	working.Status, working.State = proto.StatusWorking, proto.StateWorking
	leadWork := boxAgent("leadw001")
	leadWork.Status, leadWork.State = proto.StatusWorking, proto.StateWorking
	otherLead := boxAgent("lead2001")
	otherLead.Status, otherLead.State = proto.StatusWorking, proto.StateWorking
	sideWork := boxAgent("sidew001")
	sideWork.Status, sideWork.State = proto.StatusWorking, proto.StateWorking
	taskLeaderWork := boxAgent("tldr0001")
	taskLeaderWork.Status, taskLeaderWork.State = proto.StatusWorking, proto.StateWorking
	f.setSessions("box", working, leadWork, otherLead, sideWork, taskLeaderWork,
		boxAgent("free0001"), boxAgent("ownr0001"), boxAgent("closed01"))
	return s, f
}

func transferArgs(machine, sid, supervisor string) json.RawMessage {
	raw, _ := json.Marshal(map[string]string{"machine": machine, "session_id": sid, "supervisor": supervisor})
	return raw
}

func assertNoAgentControlCalls(t *testing.T, f *fakeHub, callsBefore int) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls[callsBefore:] {
		if slices.Contains([]string{"session.send", "session.start", "session.interrupt", "session.close", "session.resume"}, c.Method) {
			t.Fatalf("transfer controlled the Agent: %s", c.Method)
		}
	}
}

// unpinEnv is main conv1 with directions lead1 and lead2 on a database, and lead1 supervising: a task it planned, with
// a question card delivered to it and unanswered; a task main planned and moved to it, with a report waiting in its
// queue while it works; a start that failed and still waits; and a task it cancelled. Not lead1's: lead2's plan, main's
// own and a task leader's worker.
type unpinEnv struct {
	t                                 *testing.T
	s                                 *Service
	f                                 *fakeHub
	database                          Store
	planned, transferred, failed      Todo // lead1's open tasks
	cancelled, other, mainOwn, worker Todo // not lead1's open tasks
	leadNotices                       int  // what lead1 was sent before its direction ended
}

const (
	unpinCard   = "unpin-card"
	unpinReport = "A question queued for the lead"
)

// planTitled has conversation plan one read-only task titled title (at most 20 characters: a plan clips a longer one), in
// a directory of its own, and waits for its Agent.
func planTitled(t *testing.T, s *Service, conversation, title string) Todo {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"title": title, "prompt": title + ": fix it and add a test", "machine": "box", "cwd": "/code/" + strings.ToLower(strings.ReplaceAll(title, " ", "-")), "readonly": true,
		"why": "the repository is on box", "done_when": []string{"PR merged to main"}, "expect_minutes": 30,
	}}})
	out, err := s.toolTaskPlan(t.Context(), conversation, raw)
	if err != nil {
		t.Fatalf("%s plans %q: %s %v", conversation, title, out, err)
	}
	var todo Todo
	waitFor(t, title+"'s Agent", func() bool {
		var ok bool
		todo, ok = todoByTitle(s, title)
		return ok && len(todo.Agents) == 1
	})
	return todoNow(s, todo.ID)
}

func newUnpinEnv(t *testing.T) *unpinEnv {
	t.Helper()
	database := todoTestDB(t) // ending and making a direction need a database
	s, f := newQuietServiceOn(t, database)
	f.agents = 999999 // agent_transfer needs eight characters of a session id
	f.judge = `{"verdict":"done","reason":"PR merged"}`
	f.known["lead1"], f.known["lead2"] = true, true
	e := &unpinEnv{t: t, s: s, f: f, database: database}
	e.conversations(proto.StatusIdle)
	// A lead holds its Agents' cards only when card supervision reaches past the main conversation's tasks: main_only,
	// the default since #22356, sends them straight to the owner, and there is then no held card to hand to main.
	setSettings(t, s, func(v *Settings) {
		v.Leaders = []string{"lead1", "lead2"}
		v.AgentCardSupervision = agentCardSupervisionSupervised
	})
	ctx := t.Context()

	e.planned = planTitled(t, s, "lead1", "Planned by the lead")
	e.transferred = planTitled(t, s, "conv1", "Moved to the lead")
	e.cancelled = planTitled(t, s, "lead1", "Cancelled by lead")
	e.other = planTitled(t, s, "lead2", "The other lead's")
	e.mainOwn = planTitled(t, s, "conv1", "Main's own")
	var agents []proto.Session
	for _, task := range []Todo{e.planned, e.transferred, e.cancelled, e.other, e.mainOwn} {
		a := task.Agents[0]
		agents = append(agents, proto.Session{SessionID: a.SessionID, MachineID: a.MachineID, Status: proto.StatusWorking})
	}
	f.setSessions("box", agents...)
	a := e.transferred.Agents[0]
	if _, err := s.toolAgentTransfer(ctx, "conv1", transferArgs(a.MachineID, a.SessionID, "lead1")); err != nil {
		t.Fatal(err)
	}
	if _, err := runJSON(t, s, "lead1", "task_review", map[string]any{"todo_id": e.cancelled.ID, "verdict": "cancelled", "note": "Not needed"}); err != nil {
		t.Fatal(err)
	}
	failed, err := s.createTodo(ctx, "A start that failed", "", "lead1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, failed.ID, "lead1", []string{"PR merged to main"}, 0, "plan"); err != nil {
		t.Fatal(err)
	}
	if err := s.failTodo(ctx, failed.ID, "the shell waits for an answer"); err != nil {
		t.Fatal(err)
	}
	leader := e.planned.Agents[0]
	worker, err := s.createTodo(ctx, "A task leader worker", "", leaderRef(leader.MachineID, leader.SessionID), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, worker.ID, leaderRef(leader.MachineID, leader.SessionID), []string{"Tests pass"}, 0); err != nil {
		t.Fatal(err)
	}
	settleService(t, s)

	// The planned task's question reaches lead1, which has not answered it.
	ix := askQuestion(unpinCard, e.planned.Agents[0].SessionID)
	ix.MachineID = e.planned.Agents[0].MachineID
	waitCtx, cancel := context.WithCancel(context.Background())
	waited := make(chan struct{})
	go func() { _, _ = s.waitInteraction(waitCtx, ix); close(waited) }()
	t.Cleanup(func() { cancel(); <-waited })
	waitFor(t, "lead1's card", func() bool {
		return strings.Contains(strings.Join(f.noticesTo("lead1"), "\n"), "interaction_id="+unpinCard)
	})
	settleService(t, s)
	// lead1 is at work: the moved task's report waits in its queue.
	e.conversations(proto.StatusWorking)
	s.signal(superviseSignal{Todo: e.transferred.ID, Kind: sigReport, Report: upReportQuestion, Key: "unpin-report", Detail: unpinReport})
	waitFor(t, "lead1's queued report", func() bool { return s.queuedFor("lead1") == 1 })
	settleService(t, s)

	e.failed, e.cancelled, e.worker = todoNow(s, failed.ID), todoNow(s, e.cancelled.ID), todoNow(s, worker.ID)
	e.planned, e.transferred = todoNow(s, e.planned.ID), todoNow(s, e.transferred.ID)
	for _, task := range []Todo{e.planned, e.transferred, e.failed, e.cancelled} {
		if task.Supervision.Supervisor != "lead1" {
			t.Fatalf("%q is not lead1's to begin with: %+v", task.Title, task.Supervision)
		}
	}
	if !e.failed.failedStart() || !e.cancelled.closedForGood() {
		t.Fatal("the failed start and the cancelled task are not what they should be")
	}
	e.leadNotices = len(f.noticesTo("lead1"))
	return e
}

// conversations lists conv1 and lead2 idle and lead1 as lead1Status.
func (e *unpinEnv) conversations(lead1Status string) {
	e.f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: lead1Status},
		proto.Session{SessionID: "lead2", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
}

// handedBack checks, on s (the manager or the same one restarted), that lead1's open tasks are main's explicit
// assignments that route to main, and that everything else kept its supervisor.
func (e *unpinEnv) handedBack(s *Service) {
	e.t.Helper()
	cfg := s.settings(e.t.Context())
	for _, task := range []Todo{e.planned, e.transferred, e.failed} {
		v := todoNow(s, task.ID).Supervision
		if v == nil || v.Supervisor != "conv1" || v.SupervisorSource != "explicit" {
			e.t.Errorf("%q was not handed to main: %+v", task.Title, v)
		}
		for _, kind := range []string{sigReport, sigIdle, sigReview, sigFailed, sigStarted, sigAllStopped} {
			if got := s.digestTo(e.t.Context(), cfg, superviseSignal{Todo: task.ID, Kind: kind}); got != "conv1" {
				e.t.Errorf("%q's %s goes to %s", task.Title, kind, got)
			}
		}
	}
	for _, task := range []Todo{e.cancelled, e.other, e.mainOwn, e.worker} {
		got, want := todoNow(s, task.ID).Supervision, task.Supervision
		if got == nil || got.Supervisor != want.Supervisor || got.SupervisorSource != want.SupervisorSource {
			e.t.Errorf("%q changed supervisor: %+v, was %+v", task.Title, got, want)
		}
	}
	if got := s.digestTo(e.t.Context(), cfg, superviseSignal{Todo: e.other.ID, Kind: sigIdle}); got != "lead2" {
		e.t.Errorf("the other lead's task goes to %s", got)
	}
	if s.queuedFor("lead1") != 0 {
		e.t.Error("lead1's queue kept the moved task's report")
	}
}

// delivered checks that the card and the queued report reached main once each, and lead1 nothing more.
func (e *unpinEnv) delivered() {
	e.t.Helper()
	waitFor(e.t, "main's card and report", func() bool {
		all := strings.Join(e.f.noticesTo("conv1"), "\n")
		return strings.Contains(all, "interaction_id="+unpinCard) && strings.Contains(all, unpinReport)
	})
	settleService(e.t, e.s)
	if _, ok := e.s.routedTo(unpinCard, "conv1", false); !ok {
		e.t.Error("the card kept its route to lead1")
	}
	all := strings.Join(e.f.noticesTo("conv1"), "\n")
	if strings.Count(all, "interaction_id="+unpinCard) != 1 || strings.Count(all, unpinReport) != 1 {
		e.t.Errorf("main was told the card or the report more than once: %s", all)
	}
	if n := len(e.f.noticesTo("lead1")); n != e.leadNotices {
		e.t.Errorf("lead1 was sent %d more messages after its direction ended: %q", n-e.leadNotices, e.f.noticesTo("lead1")[e.leadNotices:])
	}
	for _, p := range e.f.pushed() {
		if p.Interaction != nil && p.Interaction.ID == unpinCard {
			e.t.Error("the hand-back pushed the card to the owner")
		}
	}
}

// restartAndRepin checks the hand-back after a manager restart, then that pinning lead1 again does not take its old
// tasks back.
func (e *unpinEnv) restartAndRepin() {
	e.t.Helper()
	again := newRestartedService(e.t, Options{Hub: e.f, Store: func() Store { return e.database }, Logf: e.t.Logf})
	shortSupervise(e.t, again)
	noDirectionsTimers(again)
	if err := again.ensureTodosLoaded(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
	e.handedBack(again)
	if _, err := again.makeDirection(e.t.Context(), "lead1", "", "", ""); err != nil {
		e.t.Fatal(err)
	}
	if !again.isLeader(e.t.Context(), "lead1") {
		e.t.Fatal("lead1 was not pinned again")
	}
	e.handedBack(again)
	settleService(e.t, again)
}

const askReply = "改了重试的逻辑，先到这。"

// askService has the triage and the status question on, and a turn on box that edited a file and ended with reply.
func askService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	s, f := workService(t)
	s.work.switches = &TriageSwitches{Enabled: true, CloseoutAsk: true}
	f.triage = `{"phase":"","line":""}` // unsure
	workedTurn(f, askReply)
	return s, f
}

// workedTurn makes the fake's latest turn one that edited a file and ended with reply.
func workedTurn(f *fakeHub, reply string) {
	f.setItems(proto.Item{Kind: proto.KindText, Role: "user", Text: "把重试改成退避"},
		proto.Item{Kind: proto.KindToolUse, Role: "assistant", ToolName: "Edit"},
		proto.Item{Kind: proto.KindText, Role: "assistant", Text: reply})
}

// justStopped is stopped with a turn that ended ago before now (a status question is not sent for an old turn).
func justStopped(id, last string, ago time.Duration) proto.Session {
	c := stopped(id, last)
	c.UpdatedAt = time.Now().Add(-ago).UTC().Truncate(time.Second)
	c.StartedByPersona = true // only an agent Persona started is asked
	return c
}

func askTick(s *Service) { s.workTick(context.Background(), time.Now().Add(time.Second)) }

// closeoutOn turns the triage and its closeout switch on.
func closeoutOn(t *testing.T, s *Service) {
	t.Helper()
	if err := s.putTriageSwitches(context.Background(), TriageSwitches{Enabled: true, Closeout: true}); err != nil {
		t.Fatal(err)
	}
}

// An explicit review belongs to an existing source Agent. The fake node already
// knows how to provide its real diff, a disposable snapshot and reviewer replies.
const (
	sessionReviewMachine  = "mac"
	sessionReviewSource   = "source"
	sessionReviewSourceWD = "/code/app"
	sessionReviewPrefix   = sessionreview.ReviewIDPrefix // the review cards' ids start with it
)

type sessionReviewFixture struct {
	ft      *fleetTest
	node    *reviewNode
	handler http.Handler
}

func sessionReviewSourceSession(agent string) proto.Session {
	return proto.Session{SessionID: sessionReviewSource, MachineID: sessionReviewMachine, Cwd: sessionReviewSourceWD,
		Agent: agent, Launcher: agent, Status: proto.StatusIdle, Title: "Fix login"}
}

func newSessionReviewFixture(t *testing.T) *sessionReviewFixture {
	t.Helper()
	return newSessionReviewFixtureOn(t, newFleetMem())
}

func newSessionReviewFixtureOn(t *testing.T, st Store) *sessionReviewFixture {
	t.Helper()
	ft := newFleetTestOn(t, st)
	switch mem := st.(type) {
	case *fleetMem:
		ft.st = mem
	case *restoreMem:
		ft.st = mem.fleetMem
	}
	ft.f.mu.Lock()
	ft.f.hello.Locale = "en"
	ft.f.mu.Unlock()
	n := &reviewNode{change: reviewChangeOf()}
	withReviewNode(ft.f, n)
	ft.f.nodes[DeviceSessionSendOnce] = func(_ string, raw json.RawMessage) (any, error) {
		if ft.f.failSend != nil {
			return nil, ft.f.failSend
		}
		var params map[string]any
		_ = json.Unmarshal(raw, &params)
		ft.f.agentSent = append(ft.f.agentSent, params)
		return map[string]any{}, nil
	}
	fx := &sessionReviewFixture{ft: ft, node: n, handler: ft.s.fleetHandler(ft.s)}
	fx.setSource(sessionReviewSourceSession("claude"))
	ft.f.setItems(
		proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "ask-1",
			Text: "Fix the login crash without changing the session API."},
		proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "SOURCE_AGENT_REASONING: I anchored on the layout cache."},
		proto.Item{Seq: 3, Role: "user", Kind: proto.KindText, ClientMsgID: "ask-2",
			Text: "Also add a regression test for landscape."},
		proto.Item{Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "SOURCE_AGENT_FINAL: everything is fixed and all tests pass."},
		proto.Item{Seq: 5, Role: "user", Kind: proto.KindText, Text: "INJECTED_NOT_A_USER_ASK",
			Injected: &proto.Injected{Kind: proto.InjectedFollowup}},
		proto.Item{Seq: 6, Role: "user", Kind: proto.KindText, From: "other-agent", Text: "OTHER_AGENT_MESSAGE"},
	)
	return fx
}

func (fx *sessionReviewFixture) setSource(sess proto.Session) {
	fx.ft.d.setSessions(sessionReviewMachine, []proto.Session{sess})
	fx.ft.f.setSessions(sessionReviewMachine, sess)
}

func (fx *sessionReviewFixture) post(t *testing.T, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var encoded bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&encoded).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(http.MethodPost, path, &encoded)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	fx.handler.ServeHTTP(w, req)
	return w
}

func (fx *sessionReviewFixture) requestReview(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return fx.post(t, "/api/v1/sessions/"+sessionReviewMachine+"/"+sessionReviewSource+"/review", nil)
}

// start chooses the review explicitly and waits for its fresh reviewer. The
// source session was already present; every session.start here is a reviewer.
func (fx *sessionReviewFixture) start(t *testing.T) (map[string]any, string) {
	t.Helper()
	before := len(startsOf(fx.ft.f))
	w := fx.requestReview(t)
	if w.Code < 200 || w.Code >= 300 {
		t.Fatalf("start review: status %d: %s", w.Code, w.Body)
	}
	waitFor(t, "the explicit session reviewer", func() bool { return len(startsOf(fx.ft.f)) == before+1 })
	starts := startsOf(fx.ft.f)
	reviewer := fmt.Sprintf("s%d", fx.ft.f.agentCount())
	return starts[len(starts)-1], reviewer
}

func sessionReviewCards(s *Service) []proto.Interaction {
	var out []proto.Interaction
	for _, ix := range s.pendingInteractions() {
		if ix.MachineID == sessionReviewMachine && ix.SessionID == sessionReviewSource {
			out = append(out, ix)
		}
	}
	return out
}

func sessionReviewOneCard(t *testing.T, s *Service) proto.Interaction {
	t.Helper()
	cards := sessionReviewCards(s)
	if len(cards) != 1 {
		t.Fatalf("source review cards = %+v, want exactly one", cards)
	}
	return cards[0]
}

// finish delivers the reviewer turn end through the same manager entry point as a node turn end, then waits for this
// result (not an older pending result) and for that turn end to finish: it stops the reviewer after the card is up.
func (fx *sessionReviewFixture) finish(t *testing.T, reviewer, raw, displayed string) proto.Interaction {
	t.Helper()
	fx.node.answer(fx.ft.f, reviewer, raw)
	fx.ft.s.TurnEnded(context.Background(), assistantwire.SessionRef{MachineID: sessionReviewMachine, SessionID: reviewer})
	waitFor(t, "the finished session-review card", func() bool {
		for _, ix := range sessionReviewCards(fx.ft.s) {
			if strings.Contains(ix.ReviewReport, displayed) {
				return fx.ft.s.sessionReviewComp().TakingCountForTest() == 0 // sessionReviewTurnEnded took this run before its card
			}
		}
		return false
	})
	return sessionReviewOneCard(t, fx.ft.s)
}

func (fx *sessionReviewFixture) resolve(t *testing.T, ix proto.Interaction, resolution proto.Resolution) *httptest.ResponseRecorder {
	t.Helper()
	return fx.post(t, "/api/v1/interactions/"+url.PathEscape(ix.ID)+"/resolve", resolution)
}

func batchSwitch(ft *fleetTest, args map[string]any) (string, error) {
	raw, _ := json.Marshal(args)
	return ft.s.runTool(context.Background(), "server", "conv1", "agents_switch", raw)
}

// agentRow is a running Claude Code agent s on mac, on launcher, in status.
func agentRow(id, launcher, status string) proto.Session {
	state := proto.StateIdle
	if status == proto.StatusWorking {
		state = proto.StateWorking
	}
	return proto.Session{SessionID: id, MachineID: "mac", Cwd: "/code/" + id, Agent: "claude", Launcher: launcher, Status: status,
		State: state, UpdatedAt: time.Now()}
}

func waitFleetOrder(t *testing.T, s *Service) {
	t.Helper()
	done := make(chan struct{})
	s.inOrder(func() { close(done) })
	recvWithin(t, done, 5*time.Second, "fleet event queue did not drain")
}

func autoContinueTextForTest(text string) string {
	return prompts.MessageSourceText(text, &proto.MessageSource{Kind: "auto-continue"})
}

func requireAutoContinueSource(t *testing.T, params map[string]any) {
	t.Helper()
	source, _ := params["message_source"].(map[string]any)
	if source["kind"] != "auto-continue" {
		t.Fatalf("message_source = %v, want kind auto-continue", params["message_source"])
	}
}

// restoredTodoCIStore keeps the completed todo and its agent separately from
// work-state writes, as the production database does across a restart.
type restoredTodoCIStore struct {
	failingDeferredWorkStore
	todoStore
	doneAt     time.Time
	reopenedAt *time.Time
	failTodo   bool
}

func (s *restoredTodoCIStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	if s.failTodo {
		return nil, errors.New("todo database unavailable")
	}
	if s.doneAt.IsZero() {
		return nil, nil
	}
	row := db.TodoRow{ID: "done", DoneAt: &s.doneAt, ReopenedAt: s.reopenedAt}
	if s.reopenedAt != nil {
		row.DoneAt = nil
	}
	return []db.TodoRow{row}, nil
}

func (*restoredTodoCIStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}

func (*restoredTodoCIStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return []db.TodoAgentRow{{TodoID: "done", MachineID: "box", SessionID: "ci"}}, nil
}

func (*restoredTodoCIStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return nil, nil
}

func (*restoredTodoCIStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return nil, nil
}

type failingDeferredWorkStore struct {
	workMemStore
	fail bool
	held func() // runs first in each PutSessionWork (nil: none)
}

func (s *failingDeferredWorkStore) PutSessionWork(ctx context.Context, w db.SessionWork) error {
	if s.held != nil {
		s.held()
	}
	if s.fail {
		return errors.New("database unavailable")
	}
	return s.workMemStore.PutSessionWork(ctx, w)
}

func workEventsOf(s *Service, kind string) []map[string]any { return availEvents(s, kind) }

const (
	recoveryFirstError = "API Error: 529 Overloaded"
	recoveryNewError   = "API Error: 503 Service Unavailable"
)

// retryDecisionFixture reaches the real exhausted-retry decision after one automatic continuation. The work tick uses
// a due timestamp; no test waits for backoff.
func retryDecisionFixture(t *testing.T, st *workMemStore) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub()
	f.sessions["box"] = nil
	f.hello.Agents.Triage.MaxRetries = 1
	s := newServiceOn(t, f, st)
	if err := s.putTriageSwitches(context.Background(), TriageSwitches{Enabled: true, Decide: true, Wake: true, AutoContinue: true}); err != nil {
		t.Fatal(err)
	}
	failed := apiErrorTurn("s1", recoveryFirstError)
	failed.UpdatedAt = time.Now().UTC().Add(-2 * time.Minute)
	f.setSessions("box", failed)
	triage(t, s, "s1")
	s.workTick(context.Background(), time.Now().Add(16*time.Second))
	retryFailureAt(t, s, f, recoveryFirstError, time.Now().UTC().Add(-time.Minute))
	// Simulate a retry-decision card persisted by a previous version. New
	// transient failures never create one, but its recovery lifecycle remains supported.
	e := entryOf(t, s, "s1")
	e.WakeAt, e.Work.WakeAt = nil, time.Time{}
	e.Work.On = proto.WaitUser
	e.Work.Questions = []proto.Question{{Question: recoveryFirstError, Options: []proto.QuestionOption{{Label: answerRetry}, {Label: answerSkip}}}}
	e.InteractionID = s.openCard("box", failed, e.Work)
	e.Work.InteractionID = wireids.InteractionID(e.InteractionID)
	s.putWork(context.Background(), e)
	cards := s.workCards()
	if len(cards) != 1 || cards[0].ToolName != workCardTool || !strings.Contains(cards[0].Questions[0].Question, recoveryFirstError) {
		t.Fatalf("setup: retry decision %+v", cards)
	}
	return s, f
}

func retryFailureAt(t *testing.T, s *Service, f *fakeHub, text string, at time.Time) {
	t.Helper()
	s.workStarted(context.Background(), "box", "s1", time.Now())
	failed := apiErrorTurn("s1", text)
	failed.UpdatedAt = at
	f.setSessions("box", failed)
	triage(t, s, "s1")
}

// workStarted is workStartedObserved for a turn that just began.
func (s *Service) workStarted(ctx context.Context, machine, sid string, now time.Time) {
	s.workStartedObserved(ctx, machine, sid, now, true)
}

// The unit tests read the snapshot right after a change.
func init() { workPublishDelay = 0 }

func workService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub()
	f.sessions["box"] = nil
	s := newTestService(t, f)
	s.work.switches = &TriageSwitches{Enabled: true, AutoContinue: true, Wake: true, Decide: true}
	return s, f
}

var turnEnd = time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)

// stopped is a session as the hub lists it once its turn ended unseen.
func stopped(id, last string) proto.Session {
	return proto.Session{SessionID: id, Title: "修登录", Cwd: "/code/app", Status: proto.StatusDone, State: proto.StateUnread,
		UpdatedAt: turnEnd, LastText: last}
}

// apiErrorTurn is stopped with the model API error its turn ended in (the hub's turn_error).
func apiErrorTurn(id, errText string) proto.Session {
	c := stopped(id, errText)
	c.TurnError = errText
	return c
}

func entryOf(t *testing.T, s *Service, sid string) db.SessionWork {
	t.Helper()
	e, ok := s.workEntry([2]string{"box", sid})
	if !ok {
		t.Fatalf("no work entry for %s", sid)
	}
	return e
}

// triage triages sid's turn on box as the hub lists it now.
func triage(t *testing.T, s *Service, sid string) {
	t.Helper()
	ctx := context.Background()
	v := s.newWorkView(ctx)
	c, ok := v.session("box", sid)
	if !ok {
		t.Fatalf("no session %s", sid)
	}
	s.triageTurn(ctx, v, "box", c)
}

// sentToAgents are the session.send the manager made, as "session: text".
func (f *fakeHub) sentToAgents() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, p := range f.agentSent {
		out = append(out, p["session_id"].(string)+": "+agentWords(p))
	}
	return out
}

// answerCard is the user's answer to card id (manager.action).
func answerCard(t *testing.T, s *Service, id string, r proto.Resolution) {
	t.Helper()
	raw, _ := json.Marshal(r)
	if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: id, Answer: raw}); err != nil {
		t.Fatal(err)
	}
}

// serveAs is an app's request as the hub relays it, from a device with role ("" a full one).
func serveAs(s *Service, role, method, path, body string) *httptest.ResponseRecorder {
	r := asApp(httptest.NewRequest(method, path, strings.NewReader(body)))
	if role != "" {
		r.Header.Set(RoleHeader, role)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func serve(s *Service, method, path, body string) *httptest.ResponseRecorder {
	return serveAs(s, "", method, path, body)
}

func reportOf(t *testing.T, s *Service, sid string) (proto.WorkState, bool) {
	t.Helper()
	r := s.workReport(context.Background())
	if r == nil {
		t.Fatal("no report")
	}
	for _, w := range r.Sessions {
		if w.SessionID == sid {
			return w.Work, true
		}
	}
	return proto.WorkState{}, false
}

// workMemStore is a store with session_work and its events in memory, as Postgres keeps them.
type workMemStore struct {
	memStore
	wmu    sync.Mutex
	rows   map[[2]string]db.SessionWork
	events []db.WorkEvent
	// eventLag makes each event insert take this long, as a database round trip does (the service writes them
	// in the background, #4179).
	eventLag time.Duration
	// putSetting runs first in each PutSetting, failing it with its error (nil: none); failBatch fails each PutSettings.
	putSetting func(ctx context.Context, key string) error
	failBatch  atomic.Bool
}

func (m *workMemStore) PutSetting(ctx context.Context, key string, value any) error {
	if m.putSetting != nil {
		if err := m.putSetting(ctx, key); err != nil {
			return err
		}
	}
	return m.memStore.PutSetting(ctx, key, value)
}

func (m *workMemStore) PutSettings(ctx context.Context, values map[string]any) error {
	if m.failBatch.Load() {
		return errors.New("atomic settings write failed")
	}
	return m.memStore.PutSettings(ctx, values)
}

func (m *workMemStore) PutSessionWork(_ context.Context, w db.SessionWork) error {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	if m.rows == nil {
		m.rows = map[[2]string]db.SessionWork{}
	}
	m.rows[[2]string{w.MachineID, w.SessionID}] = w
	return nil
}

func (m *workMemStore) SessionWorks(_ context.Context, since time.Time) ([]db.SessionWork, error) {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	var out []db.SessionWork
	for _, w := range m.rows {
		if w.TurnAt.After(since) || w.WakeAt != nil || !w.Work.RetiredAt.IsZero() && w.UpdatedAt.After(since) {
			out = append(out, w)
		}
	}
	return out, nil
}

func (m *workMemStore) PruneSessionWork(context.Context, time.Time) error { return nil }

func (m *workMemStore) AddWorkEvent(_ context.Context, e db.WorkEvent) error {
	time.Sleep(m.eventLag) // sleep-ok: the fake store's configured write lag; moved unchanged from agents_work_test.go (#22546)
	m.wmu.Lock()
	defer m.wmu.Unlock()
	m.events = append(m.events, e)
	return nil
}

func (m *workMemStore) WorkEvents(context.Context, time.Time) ([]db.WorkEvent, error) {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	return append([]db.WorkEvent(nil), m.events...), nil
}

// transientService is a manager whose user never turned the triage on: only transient_retry's default is in force.
func transientService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	s, f := workService(t)
	s.work.switches = &TriageSwitches{}
	// Any model call would settle the turn as the model read it: none may happen with the triage off.
	f.triage = `{"phase":"blocked","on":"user","line":"选哪个"}`
	return s, f
}

func modelRetryService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub()
	f.sessions["box"] = nil
	st := &memStore{}
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	return s, f
}

// failAgain: s1 went on (the manager's "Continue", or the user) and its next turn, the i-th, ended on errText.
func failAgain(t *testing.T, s *Service, f *fakeHub, i int, errText string) {
	t.Helper()
	s.workStarted(context.Background(), "box", "s1", time.Now())
	c := apiErrorTurn("s1", errText)
	c.UpdatedAt = turnEnd.Add(time.Duration(i) * time.Minute)
	f.setSessions("box", c)
	triage(t, s, "s1")
}

func setGatewayHealth(s *Service, machine, launcher string) {
	s.models().HealthState().Mu.Lock()
	defer s.models().HealthState().Mu.Unlock()
	s.models().HealthLoadLocked(context.Background())
	s.models().HealthState().Recs[models.HealthKey(machine, launcher)] = &models.LauncherHealth{Machine: machine, Launcher: launcher,
		State: models.HealthFailing, Kind: models.ErrKindTimeout, CheckedAt: time.Now()}
}

const limitText = "You've hit your session limit · resets 4:20pm (UTC)"

// limitTurn is stopped on a subscription's usage limit, as the lists have it once decorated: its reset known, and
// whether the CLI said it goes on by itself.
func limitTurn(id string, reset time.Time, resumes bool) proto.Session {
	c := apiErrorTurn(id, limitText)
	c.TurnErrorKind, c.TurnErrorResetsAt, c.TurnErrorResumes = proto.TurnErrorUsageLimit, &reset, resumes
	return c
}

func workEvents(s *Service, kind string) int {
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	n := 0
	for _, e := range s.work.testEvents {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

func testEvents(s *Service) []db.WorkEvent {
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	return append([]db.WorkEvent(nil), s.work.testEvents...)
}

func saturated(provider string, recovery time.Time, stale bool) proto.CapacitySnapshot {
	return proto.CapacitySnapshot{CheckedAt: time.Now(), Providers: []proto.ProviderCapacity{{
		Provider: provider, Accounts: 2, Available: 0, EarliestRecovery: &recovery, Stale: stale,
	}}}
}

// fakeDevices is the manager's own device layer: it records the node calls it got.
type fakeDevices struct{ calls []string }

func (f *fakeDevices) Hello(json.RawMessage) {}

func (f *fakeDevices) BusUp() {}

func (f *fakeDevices) Request(context.Context, string, json.RawMessage) (any, bool, error) {
	return nil, false, nil
}

func (f *fakeDevices) Event(string, json.RawMessage) bool { return false }

func (f *fakeDevices) Handler(next http.Handler) http.Handler { return next }

func (f *fakeDevices) Has(id string) bool { return id == "box" }

func (f *fakeDevices) SetKeep(map[string][]string) {}

func (f *fakeDevices) CallNode(_ context.Context, id, method string, _ json.RawMessage) (json.RawMessage, error) {
	f.calls = append(f.calls, id+" "+method)
	return json.RawMessage(`{"ok":true}`), nil
}

func (f *fakeDevices) MachineResources(string) (*proto.Machine, *proto.MetricSample, *bool) {
	return nil, nil, nil
}

func (f *fakeDevices) List() []devices.Summary { return nil }

func (f *fakeDevices) Summary(string) (devices.Summary, bool) { return devices.Summary{}, false }

func (f *fakeDevices) ConnectedNodeIDs() []string { return nil }

func (f *fakeDevices) Canonical(id string) string { return id }

func (f *fakeDevices) Sessions(string) ([]proto.Session, bool) { return nil, false }

func (f *fakeDevices) AppendSessions(dst []proto.Session, _ string) ([]proto.Session, bool) {
	return dst, false
}

func (f *fakeDevices) Shown(string) (devices.Shown, bool) { return devices.Shown{}, false }

func (f *fakeDevices) SessionsWhere(string, func(*proto.Session) bool) ([]proto.Session, bool) {
	return nil, false
}

func (f *fakeDevices) Session(string, string) (proto.Session, bool) { return proto.Session{}, false }

func (f *fakeDevices) Watched(string, string) bool { return false }

func (f *fakeDevices) ConnectedAt(string) time.Time { return time.Time{} }

func (f *fakeDevices) Usage() assistantwire.UsageSummary { return assistantwire.UsageSummary{} }

func (f *fakeDevices) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	return proto.CapacitySnapshot{}
}

func (f *fakeDevices) UsageAccounts(context.Context) []proto.UsageAccount { return nil }

func (f *fakeDevices) GatewayRetryAt(string, string, time.Time) time.Time { return time.Time{} }

func (f *fakeDevices) UsageGatewayAccounts() proto.GatewayAccounts { return proto.GatewayAccounts{} }

func (f *fakeDevices) UsageGatewaySourceForURL(string) (string, bool) { return "", false }

func (f *fakeDevices) Follow(context.Context, string, string, bool) error { return nil }

func (f *fakeDevices) SetAttention(link.Attention) {}

func (f *fakeDevices) LinkRang(context.Context, string, time.Duration) bool { return false }

func (f *fakeDevices) HeldMessages(string, i18n.Lang) map[string][]proto.UndeliveredMessage {
	return nil
}

func (f *fakeDevices) HeldRetry(context.Context, string, string) (bool, error) { return false, nil }

func (f *fakeDevices) HeldDelete(context.Context, string, string) (bool, error) { return false, nil }

func (f *fakeDevices) AgentTransfer(context.Context, devices.AgentTransfer) (devices.AgentTransferResult, error) {
	return devices.AgentTransferResult{}, errors.New("no transfers here")
}

// These fixtures exercise the owner's standing authorization and revocation.
func alwaysIx(id, session string, keys ...string) proto.Interaction {
	return proto.Interaction{ID: id, MachineID: "mac", SessionID: session, Kind: proto.IxPermission, OutwardWrite: true, ToolName: "Bash",
		ExpiresAt: time.Now().Add(time.Hour), Resumable: true, AlwaysKeys: keys}
}

// answerFleet is a manager with one agent session whose question waits for an answer; done is what its hook hears.
func answerFleet(t *testing.T) (*fleetTest, proto.Interaction, chan proto.Resolution) {
	t.Helper()
	ft := newFleetTest(t)
	ft.d.setSessions("mac", []proto.Session{{SessionID: "abcdef12-agent", Title: "修登录", Cwd: "/code/app", Status: proto.StatusWorking,
		UpdatedAt: time.Now().UTC()}})
	ix := proto.Interaction{
		ID: "ix_ask1", MachineID: "mac", SessionID: "abcdef12-agent", Kind: proto.IxQuestion,
		Questions: []proto.Question{{Question: "发吗？", Options: []proto.QuestionOption{{Label: "发"}, {Label: "不发"}}}},
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC(),
	}
	done := make(chan proto.Resolution, 1)
	ft.s.fleet.mu.Lock()
	ft.s.ixMapLocked()[ix.ID] = &pending{ix: ix, done: done}
	ft.s.fleet.mu.Unlock()
	if err := ft.st.InsertInteraction(context.Background(), ix); err != nil {
		t.Fatal(err)
	}
	return ft, ix, done
}

// startAttention runs s's live loop until the test ends: its devices keep every summary it hands over.
func startAttention(t *testing.T, s *Service) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go s.fleetLive().Loop(ctx)
}

// Screens with a dialog the manager can read (screen.ParseDialog). Raw node UI
// questions run before Assistant setup; permission fixtures explicitly require the owner.
const (
	pickModel    = "  Pick a model\n\n› 1. gpt-6\n  2. gpt-6-mini\n\n  Press enter to confirm or esc to go back\n"
	pickEffort   = "  Pick a reasoning level\n\n› 1. low\n  2. high\n\n  Press enter to confirm or esc to go back\n"
	dialogScreen = "────────────────────\n Do you want to proceed?\n ❯ 1. Yes\n   2. Type something.\n   3. No\n"
)

// cardNode is a node that shows a screen (session.screen) and takes Codex answers (codex.answer). Like a current
// node it says the revision of the dialog on a card's read ("dialog": dialog_rev), unless dialogRev says otherwise: ""
// is a node from before #5538 that says none, anything else the revision a node of another build parses.
type cardNode struct {
	mu        sync.Mutex
	answers   []map[string]any
	err       error
	screen    string
	dialogRev *string
	owned     bool           // the node says the captured Codex approval belongs to its app-server
	keysErr   error          // what session.keys answers
	held      map[string]any // what session.screen says of a message the session holds (#25941)
}

func (c *cardNode) setScreen(s string) {
	c.mu.Lock()
	c.screen = s
	c.mu.Unlock()
}

// newCardFleet is a manager whose machine "mac" has a cardNode.
func newCardFleet(t *testing.T, store bool) (*fleetTest, *cardNode) {
	t.Helper()
	ft := newFleetTestNoStore(t)
	if store {
		ft = newFleetTest(t)
	}
	setSettings(t, ft.s, func(v *Settings) { v.Main = "" }) // raw node UI protocol, before Assistant setup
	c := &cardNode{}
	ft.d.mu.Lock()
	ft.d.machines["mac"].call = func(method string, params json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		c.mu.Lock()
		defer c.mu.Unlock()
		switch method {
		case "session.screen":
			if c.screen == "node-error" {
				return nil, errNode
			}
			res := map[string]any{"text": c.screen, "codex_approval_owned": c.owned, "held": c.held}
			if c.dialogRev != nil {
				if *c.dialogRev != "" {
					res["dialog_rev"] = *c.dialogRev
				}
			} else if d := screen.ParseDialog(c.screen); d != nil && p["lines"] == float64(screen.DialogLines) && p["dialog"] == true {
				res["dialog_rev"] = d.Rev
			}
			return res, nil
		case "session.keys":
			if c.keysErr != nil {
				return nil, c.keysErr
			}
		case "codex.answer":
			c.answers = append(c.answers, p)
			if c.err != nil {
				return nil, c.err
			}
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{}, nil
	}
	ft.d.mu.Unlock()
	return ft, c
}

func pendingIDs(s *Service) map[string]string {
	out := map[string]string{}
	for _, ix := range s.pendingInteractions() {
		out[ix.ID] = ix.Kind
	}
	return out
}

// waitCards waits up to d for n interactions and says how long it took.
func waitCards(s *Service, n int, d time.Duration) (map[string]string, time.Duration) {
	start := time.Now()
	for len(pendingIDs(s)) < n && time.Since(start) < d {
		time.Sleep(10 * time.Millisecond) // sleep-ok: poll interval of a deadline loop; moved unchanged from fleet_cards_test.go (#22546)
	}
	return pendingIDs(s), time.Since(start)
}

func blockSession(ft *fleetTest, sess proto.Session) {
	sess.Status = proto.StatusBlocked
	ft.d.setSessions("mac", []proto.Session{sess})
	ft.s.syncScreenInteractions("mac", []proto.Session{sess})
}

func listCodex(s *Service, ixs ...proto.Interaction) {
	b, _ := json.Marshal(map[string]any{"interactions": ixs})
	s.syncCodexInteractions("mac", b)
}

// planFleet is a manager whose machine's node reads its transcript pages with read.
func planFleet(t *testing.T, store bool, read func(int) ([]proto.Item, bool, error)) *fleetTest {
	t.Helper()
	ft := newFleetTestNoStore(t)
	if store {
		ft = newFleetTest(t)
	}
	ft.d.mu.Lock()
	ft.d.machines["mac"].call = func(method string, params json.RawMessage) (any, error) {
		if method != "session.items" {
			return nil, fmt.Errorf("unexpected %s", method)
		}
		var p struct {
			Before int `json:"before_seq"`
		}
		_ = json.Unmarshal(params, &p)
		items, more, err := read(p.Before)
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": items, "has_more": more}, nil
	}
	ft.d.mu.Unlock()
	return ft
}

func putPending(s *Service, p *pending) {
	s.fleet.mu.Lock()
	s.ixMapLocked()[p.ix.ID] = p
	s.fleet.mu.Unlock()
}

// shortScreenUpgrade has s's screen cards made without a dialog look again every 50 ms for a second
// (upgradeScreenCard). Call it before s gets a session list: each loop reads it as it starts.
func shortScreenUpgrade(s *Service) {
	s.fleet.upgradeEvery, s.fleet.upgradeFor = 50*time.Millisecond, time.Second
}

// InteractionRecord is fleetMem's interaction with its outcome (the "Change answer" route reads it).
func (m *fleetMem) InteractionRecord(_ context.Context, id string) (*db.InteractionRecord, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	for _, r := range m.recs {
		if r.Interaction.ID == id {
			r.Status, r.Resolution = m.status[id], m.res[id]
			return &r, nil
		}
	}
	return nil, nil
}

func (m *fleetMem) SkippedCodexQuestion(ctx context.Context, ix proto.Interaction) (bool, error) {
	rows, err := m.Interactions(ctx, ix.MachineID, ix.SessionID, 0)
	return codexqtest.SkippedCall(ix, rows), err
}

// delegateFleet is a manager with agents.delegate on and one agent session on "mac", whose assistant.delegate decides
// with decide; calls counts how often it was asked.
type delegateFleet struct {
	*fleetTest
	mu    sync.Mutex
	calls int
}

func newDelegateFleet(t *testing.T, decide func(DelegateParams) (DelegateResult, error)) *delegateFleet {
	t.Helper()
	ft := newFleetTest(t)
	setSettings(t, ft.s, func(v *Settings) { v.Main = "" }) // exercise the manual node-question fallback
	on := true
	ft.f.setHello(func(h *Hello) { h.Agents.Delegate.Enabled = &on }) // off by default
	list := []proto.Session{{SessionID: "s1", Title: "修登录", Cwd: "/code/app", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()}}
	ft.d.setSessions("mac", list)
	ft.f.setSessions("mac", list...) // where messages to agents go (session.send through the hub)
	df := &delegateFleet{fleetTest: ft}
	ft.s.delegateHook = func(_ context.Context, p DelegateParams) (DelegateResult, error) {
		df.mu.Lock()
		df.calls++
		df.mu.Unlock()
		return decide(p)
	}
	return df
}

func (df *delegateFleet) delegateCalls() int {
	df.mu.Lock()
	defer df.mu.Unlock()
	return df.calls
}

func delegateQuestion(id string) proto.Interaction {
	return proto.Interaction{ID: id, MachineID: "mac", SessionID: "s1", Kind: proto.IxQuestion,
		Questions: []proto.Question{{Question: "用哪个分支？", Options: []proto.QuestionOption{{Label: "main"}, {Label: "feat/x"}}}},
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC()}
}

// ask raises ix as a hook would; the channel has its answer once it has one.
func (df *delegateFleet) ask(ix proto.Interaction) <-chan proto.Resolution {
	out := make(chan proto.Resolution, 1)
	go func() {
		res, _ := df.s.waitInteraction(context.Background(), ix)
		out <- res
	}()
	return out
}

// askWorkCard raises ix, one of the manager's own cards about an agent's turn, as ask does, with the card in the
// manager's card table where openCard puts every such card: since #18157 an answer to it that sends the agent text is
// delivered from there, inside the resolve.
func (df *delegateFleet) askWorkCard(ix proto.Interaction) <-chan proto.Resolution {
	df.s.work.mu.Lock()
	df.s.work.init()
	df.s.work.cards[ix.ID] = ix
	df.s.work.mu.Unlock()
	return df.ask(ix)
}

func answerOf(t *testing.T, ch <-chan proto.Resolution) proto.Resolution {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(10 * time.Second):
		t.Fatal("the hook got no answer")
	}
	return proto.Resolution{}
}

// pushedFor is the push for interaction id; nil when there was none.
func (df *delegateFleet) pushedFor(id string) *proto.Interaction {
	for _, n := range df.f.pushed() {
		if n.Interaction != nil && n.Interaction.ID == id {
			return n.Interaction
		}
	}
	return nil
}

// shownAs is each time the hub was told of interaction id (fleet.interaction), in order.
func (df *delegateFleet) shownAs(id string) []proto.Interaction {
	var out []proto.Interaction
	for _, raw := range df.toldOf(assistantwire.EventFleetInteraction) {
		var p assistantwire.FleetInteraction
		if json.Unmarshal(raw, &p) == nil && p.Interaction.ID == id {
			out = append(out, p.Interaction)
		}
	}
	return out
}

func (df *delegateFleet) resolvedAs(id string) *assistantwire.FleetResolved {
	for _, raw := range df.toldOf(assistantwire.EventFleetResolved) {
		var p assistantwire.FleetResolved
		if json.Unmarshal(raw, &p) == nil && p.ID == assistantwire.FleetResolvedID(id) {
			return &p
		}
	}
	return nil
}

func resumable(id string) proto.Interaction {
	return proto.Interaction{ID: id, MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, OutwardWrite: true,
		ExpiresAt: time.Now().Add(time.Hour), Resumable: true}
}

// restoreMem is the interactions table as the next manager reads it: the resumable ones still pending, the others
// cancelled (db ExpireStaleInteractions).
type restoreMem struct{ *fleetMem }

func (r *restoreMem) ExpireStaleInteractions(context.Context) ([]proto.Interaction, []proto.Interaction, error) {
	r.fmu.Lock()
	defer r.fmu.Unlock()
	var out []proto.Interaction
	var cancelled []proto.Interaction
	for _, rec := range r.recs {
		switch id := rec.Interaction.ID; {
		case r.status[id] != "pending":
		case rec.Interaction.Resumable:
			out = append(out, rec.Interaction)
		default:
			r.status[id] = "cancelled"
			cancelled = append(cancelled, rec.Interaction)
		}
	}
	return out, cancelled, nil
}

// ResumableInteractions is the read-only startup retry: unlike
// ExpireStaleInteractions it never cancels cards created by the current process.
func (r *restoreMem) ResumableInteractions(context.Context) ([]proto.Interaction, error) {
	r.fmu.Lock()
	defer r.fmu.Unlock()
	var out []proto.Interaction
	for _, rec := range r.recs {
		if r.status[rec.Interaction.ID] == "pending" && rec.Interaction.Resumable && rec.Interaction.ExpiresAt.After(time.Now()) {
			out = append(out, rec.Interaction)
		}
	}
	return out, nil
}

// restoreOver is restoreMem with some methods replaced, as fleetOver is fleetMem: a func field set runs instead of the
// method of its name, a nil one runs restoreMem's own.
type restoreOver struct {
	*restoreMem
	expireStale       func(ctx context.Context) ([]proto.Interaction, []proto.Interaction, error)
	setting           func(ctx context.Context, key string, out any) (bool, error)
	finishInteraction func(ctx context.Context, id, status string, res *proto.Resolution) error
	finishOccurrence  func(ctx context.Context, ix proto.Interaction, status string, res *proto.Resolution) (bool, bool, error)
	interactionRecord func(ctx context.Context, id string) (*db.InteractionRecord, error)
}

func (o *restoreOver) ExpireStaleInteractions(ctx context.Context) ([]proto.Interaction, []proto.Interaction, error) {
	if o.expireStale != nil {
		return o.expireStale(ctx)
	}
	return o.restoreMem.ExpireStaleInteractions(ctx)
}
func (o *restoreOver) Setting(ctx context.Context, key string, out any) (bool, error) {
	if o.setting != nil {
		return o.setting(ctx, key, out)
	}
	return o.restoreMem.Setting(ctx, key, out)
}
func (o *restoreOver) FinishInteraction(ctx context.Context, id, status string, res *proto.Resolution) error {
	if o.finishInteraction != nil {
		return o.finishInteraction(ctx, id, status, res)
	}
	return o.restoreMem.FinishInteraction(ctx, id, status, res)
}
func (o *restoreOver) FinishInteractionOccurrence(ctx context.Context, ix proto.Interaction, status string, res *proto.Resolution) (bool, bool, error) {
	if o.finishOccurrence != nil {
		return o.finishOccurrence(ctx, ix, status, res)
	}
	return o.restoreMem.FinishInteractionOccurrence(ctx, ix, status, res)
}
func (o *restoreOver) InteractionRecord(ctx context.Context, id string) (*db.InteractionRecord, error) {
	if o.interactionRecord != nil {
		return o.interactionRecord(ctx, id)
	}
	return o.restoreMem.InteractionRecord(ctx, id)
}

// slowEndMem holds the first interaction outcome write until release is closed, so a test can act inside it.
type slowEndMem struct {
	*fleetMem
	entered, release chan struct{}
	once             sync.Once
	mu               sync.Mutex
	ends             []string // the statuses written, in order
}

func (m *slowEndMem) FinishInteraction(ctx context.Context, id, status string, res *proto.Resolution) error {
	m.mu.Lock()
	m.ends = append(m.ends, status)
	m.mu.Unlock()
	m.once.Do(func() {
		close(m.entered)
		<-m.release
	})
	return m.fleetMem.FinishInteraction(ctx, id, status, res)
}

func (m *slowEndMem) written() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.ends)
}

// hold registers card ix as pending, not told yet (as a card the assistant or a supervisor holds).
func (ft *fleetTest) hold(ix proto.Interaction) {
	ft.s.fleet.mu.Lock()
	ft.s.ixMapLocked()[ix.ID] = &pending{ix: ix, done: make(chan proto.Resolution, 1)}
	ft.s.fleet.mu.Unlock()
}

// summaryIn is the entry of list with the id canon: how a fake's Summary answers from its List.
func summaryIn(list []devices.Summary, canon string) (devices.Summary, bool) {
	for _, s := range list {
		if s.ID == canon {
			return s, true
		}
	}
	return devices.Summary{}, false
}

// aliasDevs are devices where an id another machine absorbed names that machine, as the real ones have it.
type aliasDevs struct {
	*fleetDevs
	alias map[string]string
}

func (d *aliasDevs) Canonical(id string) string {
	if to, ok := d.alias[id]; ok {
		return to
	}
	return id
}

func (d *aliasDevs) Summary(id string) (devices.Summary, bool) {
	return summaryIn(d.List(), d.Canonical(id))
}

// runSupervisedBubble is runFleetBubble on newSupervisedEnv(t, background). finishNow's wait for a push or card the
// decision started passes on the bubble's clock, and ends only once every such push and card has landed.
func runSupervisedBubble(t *testing.T, name string, background bool, fn func(t *testing.T, e *supervisedEnv)) {
	runBubble(t, name, func(t *testing.T) {
		e := newSupervisedEnv(t, background)
		endFleetQueue(t, e.s)
		fn(t, e)
	})
}

// finishOnce drives one finished turn of sess (supAgent on mac) and decides it at once.
func (e *supervisedEnv) finishOnce(sess proto.Session) {
	e.t.Helper()
	e.holdDone()
	driveAgentDone(e.fleetTest, sess)
	e.finishNow()
}

// supAgent is the Agent the tests drive: its id is long enough for agent_supervise to name it.
const supAgent = "s1agent0"

// supAgentSession is agentSession (feishu_agent_done_test.go) as supAgent.
func supAgentSession() proto.Session {
	sess := agentSession()
	sess.SessionID = supAgent
	return sess
}

// supervisedEnv is a manager whose assistant runs on "server" with the main conversation conv1, the leader conversation
// lead1, the side conversation side1 and the background supervisor bg1 (on unless background is false: then the main
// conversation follows its own tasks up). Tasks are not quiet (main_tasks_quiet off), so nothing but supervision keeps
// a finished turn from the pushes. The Lark bot is paired with its pushes switch on, and the Agent supAgent is listed on mac.
// logs keeps what the assistant logged.
type supervisedEnv struct {
	*fleetTest
	mu   sync.Mutex
	logs []string
}

func newSupervisedEnv(t *testing.T, background bool) *supervisedEnv {
	t.Helper()
	return newSupervisedEnvWith(t, background, nil)
}

// newSupervisedEnvWith is newSupervisedEnv with optional AgentDirs wired through Options before any session or task
// background goroutine starts.
func newSupervisedEnvWith(t *testing.T, background bool, agentDirs *memAgentDirs) *supervisedEnv {
	t.Helper()
	f := newFakeHub()
	d := newFleetDevs()
	d.add("mac", "Mac")
	d.add("server", "Server")
	st := newFleetMem()
	e := &supervisedEnv{}
	inner := testLogf(t)
	logf := func(format string, args ...any) {
		e.mu.Lock()
		e.logs = append(e.logs, fmt.Sprintf(format, args...))
		e.mu.Unlock()
		inner(format, args...)
	}
	opts := Options{Hub: f, Store: func() Store { return st }, Logf: logf, Devices: d}
	if agentDirs != nil {
		opts.AgentDirs = agentDirs
	}
	s := New(opts)
	if agentDirs != nil {
		agentDirs.bind(s)
	}
	e.fleetTest = &fleetTest{t: t, s: s, d: d, f: f, st: st}
	shortSupervise(t, s)
	noDirectionsTimers(s)
	fastDone(e.fleetTest)
	answerAgentDoneBot(e.fleetTest, true)
	f.hello.Assistant.MachineID = "server"
	var convs []proto.Session
	for _, id := range []string{"conv1", "lead1", "side1", "bg1"} {
		f.known[id] = true
		convs = append(convs, proto.Session{SessionID: id, MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle})
	}
	e.listed("server", convs...)
	idle := supAgentSession()
	idle.MachineID, idle.Status = "mac", proto.StatusIdle
	e.listed("mac", idle)
	setSettings(t, s, func(v *Settings) {
		v.Main, v.MachineID, v.Leaders = "conv1", "server", []string{"lead1"}
		off := false
		v.MainTasksQuiet = &off
		if background {
			v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server"
		} else {
			on := true
			v.MainSupervisesOwnTasks = &on
		}
	})
	return e
}

// task is a to-do opened from conversation origin with the Agent supAgent on it, its ledger naming supervisor ("": none), as
// the start of a planned task writes it (tasks_start.go: superviseTodo, then the Agent linked).
func (e *supervisedEnv) task(origin, supervisor string) Todo {
	e.t.Helper()
	ctx := context.Background()
	todo, err := e.s.createTodo(ctx, "修登录崩溃", "iPad 横屏时登录页崩溃", origin, "")
	if err != nil {
		e.t.Fatal(err)
	}
	if supervisor != "" {
		e.s.superviseTodo(ctx, todo.ID, supervisor, []string{"PR 合并到 main"}, 30)
	}
	if err := e.s.linkTodoAgent(ctx, todo.ID, "mac", supAgent, "修登录", "/code/app", "claude"); err != nil {
		e.t.Fatal(err)
	}
	return todoNow(e.s, todo.ID)
}

// agentDoneCards are the Lark cards posted for an Agent's finished turn (they carry the reply hint, #5438).
func (e *supervisedEnv) agentDoneCards() []map[string]any {
	hint := i18n.T("", "assistant-feishu_cards.agent_done_reply_hint")
	var out []map[string]any
	for _, p := range e.f.appParams(AppFeishu, FeishuPost) {
		if card, _ := p["card"].(string); strings.Contains(card, hint) {
			out = append(out, p)
		}
	}
	return out
}

// holdDone puts the finished turn's delay out of the test's reach (an hour), so finishNow decides it instead.
func (e *supervisedEnv) holdDone() {
	e.f.mu.Lock()
	e.f.hello.Notify.DoneDelayMS = 3_600_000
	e.f.mu.Unlock()
}

// finishNow runs the delayed decision on supAgent's latest turn end now (notifyFinishedNow), as its timer would, so the
// check that follows does not depend on the delay's timer firing in time.
func (e *supervisedEnv) finishNow() {
	e.t.Helper()
	gen := 0
	waitFor(e.t, "the turn's end tracked", func() bool {
		var ok bool
		gen, ok = donealert.TurnGen(e.s.turnsBook(), "mac/"+supAgent)
		return ok
	})
	e.s.notifyFinishedNow("mac", supAgent, gen, e.s.notifyTimings(), supervisionEnd{})
	// A push and a Feishu card the decision made go out on goroutines of their own (deliver, feishuAgentDone), and
	// nothing marks one that was never started: give them a moment to land before a check that none did.
	time.Sleep(100 * time.Millisecond) // sleep-ok: a negative check, no event marks a push or card that was not sent
}

// donePushes are the phone's "finished" pushes for the Agent supAgent.
func (e *supervisedEnv) donePushes() []Notification {
	var out []Notification
	for _, p := range e.pushesOf(assistantwire.NotifyDone, 0, 0) {
		if p.SessionID == supAgent {
			out = append(out, p)
		}
	}
	return out
}

// oneDonePush checks that supAgent's finished turn was pushed to the phone once. deliver sends the push on a goroutine
// of its own, apart from the Lark card's (feishuAgentDone), so a card that has landed says nothing of the push: wait
// for the push as for the card, then count (#8684).
func (e *supervisedEnv) oneDonePush(t *testing.T) {
	t.Helper()
	waitFor(t, "the finished push", func() bool { return len(e.donePushes()) >= 1 })
	if got := e.donePushes(); len(got) != 1 {
		t.Fatalf("pushed %d finished pushes, want 1: %+v", len(got), got)
	}
}

// logged are the lines logged so far that contain all of want.
func (e *supervisedEnv) logged(want ...string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
next:
	for _, l := range e.logs {
		for _, w := range want {
			if !strings.Contains(l, w) {
				continue next
			}
		}
		out = append(out, l)
	}
	return out
}

// fastDone shortens the finished push's delay for a test.
func fastDone(ft *fleetTest) { doneDelay(ft, 50) }

// doneDelay sets the finished push's delay to ms, with a minute for a long turn.
func doneDelay(ft *fleetTest, ms int64) {
	ft.f.mu.Lock()
	ft.f.hello.Notify = assistantwire.NotifyTimings{DoneDelayMS: ms, LongTurnMS: 60_000}
	ft.f.mu.Unlock()
}

// fleetOf300 is a manager whose one machine lists 300 finished sessions.
func fleetOf300(logf func(string, ...any)) *Service {
	f := newFakeHub()
	d := newFleetDevs()
	d.add("mac", "Mac")
	s := New(Options{Hub: f, Logf: logf, Devices: d})
	list := make([]proto.Session, 300)
	for i := range list {
		list[i] = proto.Session{SessionID: fmt.Sprintf("s%03d", i), Cwd: "/code/app", Agent: "claude",
			Status: proto.StatusDone, PaneID: fmt.Sprintf("p%d", i), SpaceName: "app", Title: "a session", LastText: "done"}
	}
	d.setSessions("mac", list)
	return s
}

// clearReadStateTimes lets two independent reads be compared when an unpublished row gets each read's own time.
func clearReadStateTimes(rows []proto.Session) {
	for i := range rows {
		rows[i].StateSince = time.Time{}
	}
}

func listed(t *testing.T, s *Service, machine, sid string) proto.Session {
	t.Helper()
	sess, ok := s.decoratedSession(machine, sid)
	if !ok {
		t.Fatalf("no session %s", sid)
	}
	return sess
}

// setMutes is the user's mutes as the hub told them (GET /api/v1/mutes).
func setMutes(s *Service, p Pins) {
	s.fleet.mutesMu.Lock()
	s.fleet.mutes = &p
	s.fleet.mutesMu.Unlock()
}

// memAgentDirs keeps hidden Agent folders like the devices do (internal/devices agentdirs.go): per machine, one edit at
// a time, the assistant told after each change.
type memAgentDirs struct {
	mu      sync.Mutex
	rules   map[string][]proto.HiddenAgentDir
	err     error
	changed func(machine string)
}

func (f *memAgentDirs) HiddenAgentDirs(_ context.Context, id string) ([]proto.HiddenAgentDir, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, "", f.err
	}
	return slices.Clone(f.rules[id]), "", nil
}

func (f *memAgentDirs) EditHiddenAgentDirs(_ context.Context, id string, edit func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error)) ([]proto.HiddenAgentDir, error) {
	f.mu.Lock()
	next, err := edit(slices.Clone(f.rules[id]))
	if err != nil {
		f.mu.Unlock()
		return nil, err
	}
	for i := range next { // as the devices store them: a rule without an action hides
		if next[i].Action == "" {
			next[i].Action = proto.AgentDirHide
		}
	}
	f.rules[id] = slices.Clone(next)
	changed := f.changed
	f.mu.Unlock()
	if changed != nil {
		changed(id)
	}
	return next, nil
}

func newMemAgentDirs() *memAgentDirs {
	return &memAgentDirs{rules: map[string][]proto.HiddenAgentDir{}}
}

func (f *memAgentDirs) bind(s *Service) {
	f.mu.Lock()
	f.changed = s.HiddenAgentDirsChanged
	f.mu.Unlock()
}

// set replaces machine's rules, as a PUT from the settings page does.
func (f *memAgentDirs) set(t *testing.T, machine string, rules ...proto.HiddenAgentDir) {
	t.Helper()
	if _, err := f.EditHiddenAgentDirs(context.Background(), machine, func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error) { return rules, nil }); err != nil {
		t.Fatal(err)
	}
}

func useAgentDirs(s *Service) *memAgentDirs {
	f := newMemAgentDirs()
	f.changed = s.HiddenAgentDirsChanged
	s.agentDirs = f
	return f
}

func settingsTool(s *Service, args string) proto.ToolResult {
	return s.Tool(context.Background(), ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "c1", Arguments: json.RawMessage(args)})
}

type historyRow struct {
	Interaction  proto.Interaction `json:"interaction"`
	Status       string            `json:"status"`
	Resolution   *proto.Resolution `json:"resolution"`
	Reanswerable bool              `json:"reanswerable"`
}

type historyAnswer struct {
	Interactions []historyRow `json:"interactions"`
	NextBefore   string       `json:"next_before"`
	NextBeforeID string       `json:"next_before_id"`
}

func (a historyAnswer) ids() string {
	var out []string
	for _, r := range a.Interactions {
		out = append(out, r.Interaction.ID)
	}
	return strings.Join(out, ",")
}

// changeTodo changes todo id in memory, as cancelling, closing or linking it does, and tells the apps.
func changeTodo(s *Service, id string, change func(*Todo)) {
	s.todos.mu.Lock()
	change(s.todos.todos[id])
	s.todos.mu.Unlock()
	s.todosChanged(context.Background())
}

type memClearSwitchStore struct {
	*memLogicalStore
	switches map[string]*db.ConversationSwitch
	begun    int
}

func (m *memClearSwitchStore) BeginConversationSwitch(_ context.Context, _, _ string, op db.ConversationSwitch) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.begun++
	if m.switches == nil {
		m.switches = map[string]*db.ConversationSwitch{}
	}
	accepted := op
	accepted.Phase = "accepted"
	m.switches[op.OperationID] = &accepted
	return nil
}

func (m *memClearSwitchStore) ConversationSwitch(_ context.Context, _, _, opID string) (*db.ConversationSwitch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	op := m.switches[opID]
	if op == nil {
		return nil, nil
	}
	cp := *op
	return &cp, nil
}

func (m *memClearSwitchStore) ResolveConversationDelivery(context.Context, string, string, string, int64, string, string) error {
	return nil
}

func (m *memClearSwitchStore) RequeueConversationInput(context.Context, string, string, string, int64, string) error {
	return nil
}

func (m *memClearSwitchStore) RecordConversationPreparedCandidate(context.Context, db.ConversationPreparedCandidate) error {
	return nil
}

func (m *memClearSwitchStore) ConversationPreparedCandidates(context.Context) ([]db.ConversationPreparedCandidate, error) {
	return nil, nil
}

func (m *memClearSwitchStore) ConversationPreparedCandidateDone(context.Context, string, string) error {
	return nil
}

func (m *memClearSwitchStore) PutConversationHandoff(context.Context, string, string, string, json.RawMessage) error {
	return nil
}

func (m *memClearSwitchStore) ConversationPreparation(context.Context, string, string, string) (json.RawMessage, bool, error) {
	return nil, false, nil
}

func (m *memClearSwitchStore) ConversationPendingHandoff(context.Context, string, string, string) (json.RawMessage, error) {
	return nil, nil
}

func (m *memClearSwitchStore) ClearConversationPreparedSupervision(context.Context, string, string, string) error {
	return nil
}

func (m *memClearSwitchStore) ClaimConversationPreparation(context.Context, string, string, string, string) (bool, error) {
	return false, nil
}

func (m *memClearSwitchStore) ConversationPreparedSession(context.Context, string, string, string, string, int64) (string, error) {
	return "", nil
}

func (m *memClearSwitchStore) ResolveConversationPreparation(context.Context, string, string, string, string, string) error {
	return nil
}

func (m *memClearSwitchStore) ConversationUnresolvedInput(context.Context, string, string) (*db.ConversationInput, error) {
	return nil, nil
}

func (m *memClearSwitchStore) ConversationInputPending(context.Context, string, string) (bool, error) {
	return false, nil
}

func (m *memClearSwitchStore) ConversationsWithPendingInput(context.Context) (map[[2]string]bool, error) {
	return nil, nil
}

func (m *memClearSwitchStore) AcceptIdleConversationSwitch(context.Context, string, string, string, int64) (bool, error) {
	return true, nil
}

func (m *memClearSwitchStore) CancelConversationSwitch(context.Context, string, string, string, int64, string) (bool, error) {
	return true, nil
}

func (m *memClearSwitchStore) NoteConversationSwitchError(context.Context, string, string, string, string) error {
	return nil
}

func (m *memClearSwitchStore) ConversationClosures(context.Context) ([][2]string, error) {
	return nil, nil
}

func (m *memClearSwitchStore) ConversationClosureDone(context.Context, string, string) error {
	return nil
}

var _ logicalSwitchStore = (*memClearSwitchStore)(nil)

type trackingLogicalStore struct {
	*memLogicalStore
	mu       sync.Mutex
	observed []string
}

func (m *trackingLogicalStore) ObserveConversationSource(_ context.Context, _, _, history string) error {
	m.mu.Lock()
	m.observed = append(m.observed, history)
	m.mu.Unlock()
	return nil
}

type logicalRouteRecord struct {
	route   db.ConversationInteractionRoute
	pending bool
}

type logicalRouteMemStore struct {
	*fleetMem
	logical *logicalHistoryMemStore

	rmu        sync.Mutex
	routes     map[string]*logicalRouteRecord
	staleKept  []proto.Interaction
	staleEnded []proto.Interaction
}

var (
	_ logicalConversationStore = (*logicalRouteMemStore)(nil)
	_ logicalInteractionStore  = (*logicalRouteMemStore)(nil)
	_ staleInteractionStore    = (*logicalRouteMemStore)(nil)
)

func (s *logicalRouteMemStore) LogicalConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
	return s.logical.LogicalConversation(ctx, machine, session)
}

func (s *logicalRouteMemStore) LogicalConversations(ctx context.Context) ([]db.LogicalConversation, error) {
	return s.logical.LogicalConversations(ctx)
}

func (s *logicalRouteMemStore) AdoptConversationAliases(ctx context.Context, m, id, seg, eng, hist string, aliases []string) error {
	return s.logical.AdoptConversationAliases(ctx, m, id, seg, eng, hist, aliases)
}

func (s *logicalRouteMemStore) AcquireConversationLease(ctx context.Context, req db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	return s.logical.AcquireConversationLease(ctx, req)
}

func (s *logicalRouteMemStore) RenewConversationLease(ctx context.Context, l *db.ConversationLease, ttl time.Duration) (time.Time, error) {
	return s.logical.RenewConversationLease(ctx, l, ttl)
}

func (s *logicalRouteMemStore) ReleaseConversationLease(ctx context.Context, l *db.ConversationLease) error {
	return s.logical.ReleaseConversationLease(ctx, l)
}

func (s *logicalRouteMemStore) CheckConversationEpoch(ctx context.Context, machine, session string, epoch int64) (*db.LogicalConversation, error) {
	return s.logical.CheckConversationEpoch(ctx, machine, session, epoch)
}

func (s *logicalRouteMemStore) BeginConversationSwitch(ctx context.Context, m, id string, sw db.ConversationSwitch) error {
	return s.logical.BeginConversationSwitch(ctx, m, id, sw)
}

func (s *logicalRouteMemStore) PrepareConversationSegment(ctx context.Context, m, id, op string, seg logwire.Segment, route db.SegmentRoute, frozen int) error {
	return s.logical.PrepareConversationSegment(ctx, m, id, op, seg, route, frozen)
}

func (s *logicalRouteMemStore) ActivateConversationSegment(ctx context.Context, m, id, op string, expected int64) error {
	return s.logical.ActivateConversationSegment(ctx, m, id, op, expected)
}

func (s *logicalRouteMemStore) ConversationSwitch(ctx context.Context, m, id, op string) (*db.ConversationSwitch, error) {
	return s.logical.ConversationSwitch(ctx, m, id, op)
}

func (s *logicalRouteMemStore) ObserveConversationSource(ctx context.Context, m, id, hist string) error {
	return s.logical.ObserveConversationSource(ctx, m, id, hist)
}

func (s *logicalRouteMemStore) ObserveConversationRevision(ctx context.Context, m, id string, rev int64) error {
	return s.logical.ObserveConversationRevision(ctx, m, id, rev)
}

func (s *logicalRouteMemStore) ConversationSegmentClosed(ctx context.Context, id string) error {
	return s.logical.ConversationSegmentClosed(ctx, id)
}

func (s *logicalRouteMemStore) EnqueueConversationInput(ctx context.Context, m, id, msgID string, epoch int64, raw json.RawMessage) error {
	return s.logical.EnqueueConversationInput(ctx, m, id, msgID, epoch, raw)
}

func (s *logicalRouteMemStore) ConversationInputReceipt(ctx context.Context, m, id, msgID string, raw json.RawMessage) (string, error) {
	return s.logical.ConversationInputReceipt(ctx, m, id, msgID, raw)
}

func (s *logicalRouteMemStore) ClaimConversationInput(ctx context.Context, m, id string, epoch int64) (*db.ConversationInput, error) {
	return s.logical.ClaimConversationInput(ctx, m, id, epoch)
}

func (s *logicalRouteMemStore) ResolveConversationInput(ctx context.Context, m, id, msgID, state string) error {
	return s.logical.ResolveConversationInput(ctx, m, id, msgID, state)
}

func (s *logicalRouteMemStore) InsertInteractionOccurrence(ctx context.Context, ix proto.Interaction) error {
	return s.fleetMem.InsertInteraction(ctx, ix)
}

func (s *logicalRouteMemStore) ReserveConversationInteraction(_ context.Context, ix proto.Interaction, machine, session, physicalMachine, physicalSession string, epoch int64) error {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	if old, ok := s.routes[ix.ID]; ok {
		if old.route.MachineID != machine || old.route.SessionID != session ||
			old.route.PhysicalMachine != physicalMachine || old.route.PhysicalSession != physicalSession ||
			old.route.Epoch != epoch {
			return db.ErrConversationEpoch
		}
		old.pending = true
		return nil
	}
	s.routes[ix.ID] = &logicalRouteRecord{
		route: db.ConversationInteractionRoute{
			MachineID: machine, SessionID: session, PhysicalMachine: physicalMachine, PhysicalSession: physicalSession,
			Epoch: epoch,
		},
		pending: true,
	}
	return nil
}

func (s *logicalRouteMemStore) ConversationInteraction(_ context.Context, id string) (*db.ConversationInteractionRoute, error) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	rec, ok := s.routes[id]
	if !ok {
		return nil, nil
	}
	cp := rec.route
	return &cp, nil
}

func (s *logicalRouteMemStore) FinishConversationInteraction(_ context.Context, id string) error {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	if rec, ok := s.routes[id]; ok {
		rec.pending = false
	}
	return nil
}

func (s *logicalRouteMemStore) ExpireStaleInteractions(context.Context) ([]proto.Interaction, []proto.Interaction, error) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	return append([]proto.Interaction(nil), s.staleKept...), append([]proto.Interaction(nil), s.staleEnded...), nil
}

func (s *logicalRouteMemStore) routePending(id string) (bool, bool) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	rec, ok := s.routes[id]
	if !ok {
		return false, false
	}
	return rec.pending, true
}

// openObservedTestDB opens a copy of the migrated template (newMigratedDatabase) with opts, strict about re-entrant
// use, and an observer connection to it.
func openObservedTestDB(t *testing.T, opts ...db.OpenOption) (*db.DB, *pgx.Conn, string) {
	t.Helper()
	return pooltest.OpenObserved(t, newMigratedDatabase(t, db.ManagerSet), opts...)
}

func countIdleInTx(t *testing.T, ctx context.Context, obs *pgx.Conn, pids []int32) int {
	t.Helper()
	var n int
	err := obs.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
		WHERE datname = current_database()
		  AND pid = ANY($1::int4[])
		  AND state IN ('idle in transaction', 'idle in transaction (aborted)')`, pids).Scan(&n)
	if err != nil {
		t.Fatalf("observer pg_stat_activity: %v", err)
	}
	return n
}

// logicalSpaceMemStore is an in-memory Store implementing logicalConversationStore,
// conversationSpaceStore, and track lookup so logicalDevices offline-placeholder space
// isolation tests always run (including under go test -race without Postgres).
type logicalSpaceMemStore struct {
	*fleetMem
	mu         sync.Mutex
	logical    []db.LogicalConversation
	spaces     map[string]string
	tracks     []db.Track
	trackKinds []db.TrackKind
	spaceErr   error
}

var (
	_ logicalConversationStore = (*logicalSpaceMemStore)(nil)
	_ conversationSpaceStore   = (*logicalSpaceMemStore)(nil)
	_ trackStore               = (*logicalSpaceMemStore)(nil)
	_ trackKindStore           = (*logicalSpaceMemStore)(nil)
)

func (st *logicalSpaceMemStore) Tracks(context.Context) ([]db.Track, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return slices.Clone(st.tracks), nil
}

func (st *logicalSpaceMemStore) TrackKinds(context.Context) ([]db.TrackKind, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return slices.Clone(st.trackKinds), nil
}

func (st *logicalSpaceMemStore) NoteConversationSpaces(_ context.Context, rows []db.ConversationSpace) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.spaces == nil {
		st.spaces = map[string]string{}
	}
	for _, r := range rows {
		if existing, ok := st.spaces[r.SessionID]; !ok || existing == "" {
			st.spaces[r.SessionID] = r.Space
		}
	}
	return nil
}

func (st *logicalSpaceMemStore) ConversationSpaces(_ context.Context, sessions []string) (map[string]string, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.spaceErr != nil {
		return nil, st.spaceErr
	}
	out := map[string]string{}
	for _, id := range sessions {
		if sp, ok := st.spaces[id]; ok {
			out[id] = sp
		}
	}
	return out, nil
}

func (st *logicalSpaceMemStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]db.LogicalConversation, len(st.logical))
	for i, c := range st.logical {
		c.Segments = slices.Clone(c.Segments)
		out[i] = c
	}
	return out, nil
}

func (st *logicalSpaceMemStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := range st.logical {
		c := st.logical[i]
		if c.MachineID == machine && c.SessionID == session {
			cp := c
			cp.Segments = slices.Clone(c.Segments)
			return &cp, nil
		}
		for _, seg := range c.Segments {
			if seg.MachineID == machine && seg.SessionID == session {
				cp := c
				cp.Segments = slices.Clone(c.Segments)
				return &cp, nil
			}
		}
	}
	return nil, nil
}

func (st *logicalSpaceMemStore) AdoptConversationAliases(context.Context, string, string, string, string, string, []string) error {
	return nil
}

func (st *logicalSpaceMemStore) CheckConversationEpoch(context.Context, string, string, int64) (*db.LogicalConversation, error) {
	return nil, db.ErrConversationEpoch
}

func (st *logicalSpaceMemStore) AcquireConversationLease(context.Context, db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	return nil, nil, db.ErrConversationEpoch
}

func (st *logicalSpaceMemStore) RenewConversationLease(context.Context, *db.ConversationLease, time.Duration) (time.Time, error) {
	return time.Time{}, db.ErrConversationLeaseLost
}

func (st *logicalSpaceMemStore) ReleaseConversationLease(context.Context, *db.ConversationLease) error {
	return nil
}

func (st *logicalSpaceMemStore) BeginConversationSwitch(context.Context, string, string, db.ConversationSwitch) error {
	return nil
}

func (st *logicalSpaceMemStore) PrepareConversationSegment(context.Context, string, string, string, logwire.Segment, db.SegmentRoute, int) error {
	return nil
}

func (st *logicalSpaceMemStore) ActivateConversationSegment(context.Context, string, string, string, int64) error {
	return nil
}

func (st *logicalSpaceMemStore) ResolveConversationSwitch(context.Context, string, string, string, string, string) error {
	return nil
}

func (st *logicalSpaceMemStore) ConversationSwitch(context.Context, string, string, string) (*db.ConversationSwitch, error) {
	return nil, nil
}

func (st *logicalSpaceMemStore) ObserveConversationSource(context.Context, string, string, string) error {
	return nil
}

func (st *logicalSpaceMemStore) ObserveConversationRevision(context.Context, string, string, int64) error {
	return nil
}

func (st *logicalSpaceMemStore) ConversationSegmentClosed(context.Context, string) error { return nil }

func (st *logicalSpaceMemStore) EnqueueConversationInput(context.Context, string, string, string, int64, json.RawMessage) error {
	return nil
}

func (st *logicalSpaceMemStore) ConversationInputReceipt(context.Context, string, string, string, json.RawMessage) (string, error) {
	return "", nil
}

func (st *logicalSpaceMemStore) ClaimConversationInput(context.Context, string, string, int64) (*db.ConversationInput, error) {
	return nil, nil
}

func (st *logicalSpaceMemStore) ResolveConversationInput(context.Context, string, string, string, string) error {
	return nil
}

// placeholderSegment is one segment of switchedLogical.
func placeholderSegment(id string, ordinal int, machine, session, engine, state string) logwire.Segment {
	return logwire.Segment{ID: id, Ordinal: ordinal, MachineID: machine, SessionID: session, Engine: engine, State: state}
}

// agyTurn is a conversation switched from Claude Code (segment one, frozen at line 6) to agy (segment two, from
// offset 6), whose Antigravity companion pages its transcript as the runtime SDK does (historyRuntime.sdkEnd).
// While a turn runs the companion numbers the turn's live steps itself; when the turn ends agy's export replaces
// them with fewer steps under a new history (renumber), so a cursor taken during the turn lies past the new end.
type agyTurn struct {
	s   *Service
	f   *fakeHub
	d   *db.DB
	agy *historyRuntime
}

var (
	// agyLiveSteps is the turn as the companion streams it: one step per thought, tool call, tool result and message.
	agyLiveSteps = []proto.Item{
		{ID: "step1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "When does the ferry leave?"},
		{ID: "step2", Seq: 2, Role: "assistant", Kind: proto.KindThinking, Text: "Look up the timetable."},
		{ID: "step3", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolName: "WebSearch", ToolUseID: "call1"},
		{ID: "step4", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call1", Text: "09:00, 13:00"},
		{ID: "step5", Seq: 5, Role: "assistant", Kind: proto.KindThinking, Text: "Check the way back."},
		{ID: "step6", Seq: 6, Role: "assistant", Kind: proto.KindToolUse, ToolName: "WebSearch", ToolUseID: "call2"},
		{ID: "step7", Seq: 7, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call2", Text: "17:00"},
		{ID: "step8", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "LiveDraftWord: the ferry leaves at nine"},
	}
	// agyExportedSteps is the same turn in agy's export, in fewer steps.
	agyExportedSteps = []proto.Item{
		{ID: "step1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "When does the ferry leave?"},
		{ID: "step2", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "WebSearch", ToolUseID: "call1"},
		{ID: "step3", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call1", Text: "09:00, 13:00"},
		{ID: "step4", Seq: 4, Role: "assistant", Kind: proto.KindThinking, Text: "Look up the timetable and the way back."},
		{ID: "step5", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "ExportWord: the ferry leaves at nine"},
	}
)

func agyTurnFixture(t *testing.T) *agyTurn {
	t.Helper()
	s, f, d, _ := logicalPair(t, "agy")
	claude := &historyRuntime{history: "h1", items: []proto.Item{
		{ID: "c1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Plan the island trip"},
		{ID: "c6", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Here is the plan"},
	}}
	agy := &historyRuntime{history: "h2", sdkEnd: true, items: agyLiveSteps}
	f.answerNode(DeviceSessionItems, func(machine string, raw json.RawMessage) (any, error) {
		var p historyParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.SessionID == "target-chat" {
			return agy.page(machine, raw)
		}
		return claude.page(machine, raw)
	})
	f.answerNode("session.watch", func(string, json.RawMessage) (any, error) { return map[string]bool{"ok": true}, nil })
	activatePair(t, d)
	return &agyTurn{s: s, f: f, d: d, agy: agy}
}

// read is a reader's next page after its cursor, on the path the apps and the search index take.
func (x *agyTurn) read(t *testing.T, after int) historyPage {
	t.Helper()
	var page historyPage
	params := map[string]any{"session_id": "side-chat", "after_seq": after, "lazy_images": true}
	if err := x.s.call(t.Context(), "server", DeviceSessionItems, params, &page); err != nil {
		t.Fatalf("read after %d: %v", after, err)
	}
	return page
}

// renumber ends the turn: agy's export replaces the live steps under a new history, and the node lists the
// rewritten transcript with a new rev.
func (x *agyTurn) renumber() {
	x.agy.mu.Lock()
	x.agy.history, x.agy.items = "h2:export", agyExportedSteps
	x.agy.mu.Unlock()
	x.f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Agent: "claude", Rev: 100},
		proto.Session{SessionID: "target-chat", Assistant: true, Agent: "agy", Rev: 101})
}

func (x *agyTurn) searchHits(t *testing.T, word string) int {
	t.Helper()
	rows, err := x.d.SearchAssistantItems(t.Context(), []string{"server"}, []string{"side-chat"}, searchtext.Words(word), 10)
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

// lastWatch is the params of the last session.watch the node got.
func (x *agyTurn) lastWatch(t *testing.T) map[string]any {
	t.Helper()
	x.f.mu.Lock()
	defer x.f.mu.Unlock()
	for i := len(x.f.calls) - 1; i >= 0; i-- {
		if x.f.calls[i].Method == "session.watch" {
			var p map[string]any
			if err := json.Unmarshal(x.f.calls[i].Params, &p); err != nil {
				t.Fatal(err)
			}
			return p
		}
	}
	t.Fatal("the node got no session.watch")
	return nil
}

// event hands the node's session.items event to the manager and returns what reached the apps, if anything.
func (x *agyTurn) event(t *testing.T, raw string) (historyPage, bool) {
	t.Helper()
	x.f.mu.Lock()
	x.f.told = nil
	x.f.mu.Unlock()
	x.s.NodeEvent("server", "session.items", json.RawMessage(raw))
	x.f.mu.Lock()
	defer x.f.mu.Unlock()
	for _, sent := range x.f.told {
		var e devicewire.NodeEvent
		if sent.event != devicewire.EventNode || json.Unmarshal(sent.params, &e) != nil || e.Event != "session.items" {
			continue
		}
		var page struct {
			SessionID string `json:"session_id"`
			historyPage
		}
		if err := json.Unmarshal(e.Params, &page); err != nil {
			t.Fatal(err)
		}
		if e.MachineID == "server" && page.SessionID == "side-chat" {
			return page.historyPage, true
		}
	}
	return historyPage{}, false
}

func logicalPair(t *testing.T, engine string, source ...string) (*Service, *fakeHub, *db.DB, *db.LogicalConversation) {
	t.Helper()
	s, f, d, _ := historyFixture(t, func(string, ...any) {})
	src := "claude"
	if len(source) > 0 {
		src = source[0]
	}
	ctx := t.Context()
	for _, method := range []string{"assistant.segment.restore", "assistant.segment.retire"} {
		f.answerNode(method, func(string, json.RawMessage) (any, error) { return map[string]bool{"ok": true}, nil })
	}
	f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Agent: src, Rev: 100}, proto.Session{SessionID: "target-chat", Assistant: true, Agent: engine, Rev: 100})
	if err := d.AdoptConversation(ctx, "server", "side-chat", "one", src, "h1"); err != nil {
		t.Fatal(err)
	}
	p, _ := json.Marshal(logicalSwitchRequest{OperationID: "operation", ExpectedEpoch: 1, MachineID: "server", Launcher: engine, Model: "target-model", Effort: "medium"})
	if err := d.BeginConversationSwitch(ctx, "server", "side-chat", db.ConversationSwitch{OperationID: "operation", ExpectedEpoch: 1, SourceSegment: "one", Request: p}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutConversationHandoff(ctx, "server", "side-chat", "operation", json.RawMessage(`{"summary":"fake source summary","recent":[{"role":"user","text":"same conversation"}]}`)); err != nil {
		t.Fatal(err)
	}
	if err := d.PrepareConversationSegment(ctx, "server", "side-chat", "operation", logicalFixtureTarget(engine), db.SegmentRoute{}, 6); err != nil {
		t.Fatal(err)
	}
	c, err := d.LogicalConversation(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	return s, f, d, c
}

func logicalFixtureTarget(engine string) logwire.Segment {
	return logwire.Segment{ID: "two", MachineID: "server", SessionID: "target-chat", Engine: engine, SourceHistory: "h2", Launcher: engine, Model: "target-model", Effort: "medium"}
}

func activatePair(t *testing.T, d *db.DB) *db.LogicalConversation {
	t.Helper()
	ctx := t.Context()
	if err := d.ActivateConversationSegment(ctx, "server", "side-chat", "operation", 1); err != nil {
		t.Fatal(err)
	}
	c, err := d.LogicalConversation(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func logicalSummaryTestTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := logicalSummaryTimeout
	logicalSummaryTimeout = d
	t.Cleanup(func() { logicalSummaryTimeout = old })
}

func logicalSummaryTestHandoff() mainHandoff {
	h := mainHandoff{}
	h.Recent = append(h.Recent, struct {
		Role string `json:"role"`
		Text string `json:"text"`
	}{Role: "user", Text: "fake recent turn"})
	return h
}

// machineFallbackTestRig sets up a multi-machine conversation-switch fixture backed by real Postgres,
// with configurable per-machine online status, work-machine flags, SupervisionPolicy support, and
// persisted Postgres ConversationHistory.
type machineFallbackTestRig struct {
	*conversationSwitchTestRig
	mu               sync.Mutex
	online           map[string]bool
	workMachines     map[string]bool
	supervisionOK    map[string]bool
	sends            []DeviceCall
	closed           []string
	preparedByTarget map[string]string
}

func newMachineFallbackRig(t *testing.T) *machineFallbackTestRig {
	t.Helper()
	base := newConversationSwitchTestRig(t)
	r := &machineFallbackTestRig{
		conversationSwitchTestRig: base,
		online:                    map[string]bool{"server": true, "backup-a": true, "backup-b": true, "work-pc": true},
		workMachines:              map[string]bool{"work-pc": true},
		supervisionOK:             map[string]bool{"server": true, "backup-a": true, "backup-b": true, "work-pc": true},
		preparedByTarget:          map[string]string{},
	}

	base.f.mu.Lock()
	base.f.hello.Assistant.Machines = []string{"server", "backup-a", "backup-b", "work-pc"}
	base.f.hello.Assistant.WorkMachines = []string{"work-pc"}
	for _, id := range []string{"server", "backup-a", "backup-b", "work-pc"} {
		if _, ok := base.f.sessions[id]; !ok {
			base.f.sessions[id] = []proto.Session{}
		}
	}
	base.f.mu.Unlock()
	r.syncDevices()

	// Offline machines reject direct node RPCs with apierr.ErrOffline.
	checkOnline := func(machine string) error {
		r.mu.Lock()
		on := r.online[machine]
		r.mu.Unlock()
		if !on {
			return apierr.ErrOffline
		}
		return nil
	}

	base.f.answerNode("assistant.segment.check", func(machine string, raw json.RawMessage) (any, error) {
		if err := checkOnline(machine); err != nil {
			return nil, err
		}
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		engine := "codex"
		if p["launcher"] == "sub" || p["launcher"] == "claude" {
			engine = "claude"
		}
		r.mu.Lock()
		sup := r.supervisionOK[machine]
		r.mu.Unlock()
		return segmentTarget{Registered: true, Engine: engine, SupervisionPolicy: sup, Prepare: true}, nil
	})

	base.f.answerNode("assistant.segment.prepare", func(machine string, raw json.RawMessage) (any, error) {
		if err := checkOnline(machine); err != nil {
			return nil, err
		}
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		r.conversationSwitchTestRig.mu.Lock()
		r.preparations = append(r.preparations, p)
		id := fmt.Sprintf("prepared-%s-%d", machine, len(r.preparations))
		r.conversationSwitchTestRig.mu.Unlock()

		r.mu.Lock()
		r.preparedByTarget[id] = machine
		r.mu.Unlock()

		launcher := fmt.Sprint(p["launcher"])
		agent := "claude"
		if launcher != "sub" && launcher != "claude" {
			agent = "codex"
		}
		r.f.known[id] = true
		r.f.sessions[machine] = append(r.f.sessions[machine], proto.Session{
			SessionID: id, MachineID: machine, Assistant: true, Agent: agent, Launcher: launcher,
			PermissionMode: fmt.Sprint(p["permission_mode"]), Status: proto.StatusIdle, State: proto.StateIdle,
			Rev: 100,
		})
		return map[string]any{"session_id": id, "prepared": true}, nil
	})

	base.f.answerNode("assistant.segment.retire", func(machine string, raw json.RawMessage) (any, error) {
		if err := checkOnline(machine); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	})

	base.f.answerNode("assistant.segment.restore", func(machine string, raw json.RawMessage) (any, error) {
		if err := checkOnline(machine); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	})

	base.f.answerNode("session.close", func(machine string, raw json.RawMessage) (any, error) {
		if err := checkOnline(machine); err != nil {
			return nil, err
		}
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		r.mu.Lock()
		r.closed = append(r.closed, machine+"/"+fmt.Sprint(p["session_id"]))
		r.mu.Unlock()
		return map[string]bool{"ok": true}, nil
	})

	base.f.answerNode(DeviceSessionItems, func(machine string, raw json.RawMessage) (any, error) {
		if err := checkOnline(machine); err != nil {
			return nil, err
		}
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		toSeq := 2
		return historyPage{
			History: "gen-" + fmt.Sprint(p["session_id"]),
			ToSeq:   &toSeq,
			Items: []proto.Item{
				{ID: "i1", Seq: 1, Kind: proto.KindText, Role: "user", Text: "hello"},
				{ID: "i2", Seq: 2, Kind: proto.KindText, Role: "assistant", Text: "world"},
			},
		}, nil
	})

	base.f.answerNode(DeviceAssistantHandoff, func(machine string, raw json.RawMessage) (any, error) {
		if err := checkOnline(machine); err != nil {
			return nil, err
		}
		return mainHandoff{Summary: "live summary"}, nil
	})

	for _, method := range []string{DeviceSessionSend, DeviceAssistantSend} {
		m := method
		base.f.answerNode(m, func(machine string, raw json.RawMessage) (any, error) {
			if err := checkOnline(machine); err != nil {
				return nil, err
			}
			r.mu.Lock()
			r.sends = append(r.sends, DeviceCall{Device: machine, Method: m, Params: append(json.RawMessage(nil), raw...)})
			r.mu.Unlock()
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			return map[string]any{"ok": true, "session_id": p["session_id"]}, nil
		})
	}

	return r
}

func (r *machineFallbackTestRig) syncDevices() {
	r.mu.Lock()
	devs := make([]Device, 0, 4)
	for _, id := range []string{"server", "backup-a", "backup-b", "work-pc"} {
		on := r.online[id]
		devs = append(devs, Device{
			ID: id, Name: id, Online: on, Reachable: on,
		})
	}
	r.mu.Unlock()
	r.f.mu.Lock()
	r.f.devices = devs
	r.f.mu.Unlock()
}

func (r *machineFallbackTestRig) setOnline(machine string, on bool) {
	r.mu.Lock()
	r.online[machine] = on
	r.mu.Unlock()
	r.syncDevices()
}

func (r *machineFallbackTestRig) seedHistory(t *testing.T, machine, sid, summary string) {
	t.Helper()
	ctx := context.Background()
	err := r.d.PutConversationPage(ctx, db.ConversationPage{
		MachineID: machine, SessionID: sid, History: "pg-gen-" + sid, Revision: 100, FromSeq: 0, ThroughSeq: 2,
		Tail: true,
		Items: []proto.Item{
			{ID: "u1", Seq: 1, Kind: proto.KindText, Role: "user", Text: "remember project alpha"},
			{ID: "a1", Seq: 2, Kind: proto.KindText, Role: "assistant", Text: "noted project alpha"},
		},
	})
	if err != nil {
		t.Fatalf("seed conversation page: %v", err)
	}
	if summary != "" {
		if err := r.d.PutConversationSummary(ctx, machine, sid, "pg-gen-"+sid, 100, summary); err != nil {
			t.Fatalf("seed conversation summary: %v", err)
		}
	}
}

func (r *machineFallbackTestRig) sendsOn(machine string) []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []map[string]any
	for _, call := range r.sends {
		if call.Device == machine {
			var p map[string]any
			_ = json.Unmarshal(call.Params, &p)
			out = append(out, p)
		}
	}
	return out
}

func (r *machineFallbackTestRig) closedSessions() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.closed))
	copy(out, r.closed)
	return out
}

// Keep unused error import check satisfied if errors is used in future assertions.
var _ = errors.Is

type privacyHub struct {
	*fakeHub
	phoneCalls int
}

func (f *privacyHub) AppCall(ctx context.Context, p AppCall) (json.RawMessage, error) {
	if p.AppID == assistantwire.AppPhone {
		f.phoneCalls++
		if p.Method == assistantwire.PhoneTools {
			return json.Marshal(map[string]any{"tools": []proto.Tool{{Name: "phone_contacts"}}})
		}
		return json.Marshal(proto.TextResult("phone result", false))
	}
	return f.fakeHub.AppCall(ctx, p)
}

type privacyExt struct {
	guestExt
	lark proto.AssistantLark
}

func (e *privacyExt) AgentTools(_ context.Context, assistant bool) ([]proto.Tool, []proto.Tool) {
	agents := []proto.Tool{{Name: "mail_search"}}
	if assistant {
		return agents, []proto.Tool{{Name: "lark_chats"}, {Name: "computer_run"}}
	}
	return agents, nil
}

func (e *privacyExt) CallTool(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool) (proto.ToolResult, bool) {
	if name == "mail_search" {
		e.Called = append(e.Called, name)
		return proto.TextResult("mail result", false), true
	}
	if !assistant {
		return proto.ToolResult{}, false
	}
	return e.guestExt.CallTool(ctx, machine, session, name, args, assistant)
}

func (e *privacyExt) AssistantLark(context.Context) (proto.AssistantLark, error) {
	e.Called = append(e.Called, "assistant.lark")
	return e.lark, nil
}

func privacyService(t *testing.T) (*Service, *fleetDevs, *privacyHub, *privacyExt) {
	t.Helper()
	f := &privacyHub{fakeHub: newFakeHub().withMachine()}
	f.hello.Assistant.Machines = []string{"server", "twin", "other", "work"}
	f.hello.Models.InboxAgentMachine = "twin"
	d := newFleetDevs()
	for _, id := range f.hello.Assistant.Machines {
		d.add(id, id)
	}
	d.machines["work"].trust = "work"
	s := New(Options{Hub: f, Devices: d, Logf: testLogf(t)})
	e := &privacyExt{}
	s.SetExtensions(e)
	return s, d, f, e
}

func privacyRequest(t *testing.T, s *Service, machine, method string, p any) any {
	t.Helper()
	raw, _ := json.Marshal(p)
	out, handled, err := s.NodeRequest(context.Background(), machine, method, raw)
	if err != nil || !handled {
		t.Fatalf("%s: %v handled=%v", method, err, handled)
	}
	return out
}

func privacyTools(t *testing.T, s *Service, machine, session string, assistant bool) []string {
	t.Helper()
	out := privacyRequest(t, s, machine, "mcp.tools", map[string]any{"session_id": session, "assistant": assistant})
	var names []string
	for _, tool := range out.(map[string]any)["tools"].([]proto.Tool) {
		names = append(names, tool.Name)
	}
	return names
}

func privacyCall(t *testing.T, s *Service, machine, session, name string, assistant bool) proto.ToolResult {
	t.Helper()
	return privacyRequest(t, s, machine, "mcp.call", map[string]any{"session_id": session, "name": name, "assistant": assistant, "args": map[string]any{}}).(proto.ToolResult)
}

// trustStore is memStore with what the devices say of the hub's pending computers: the computers in pending, or err
// for every read (the hub has not handed them over).
type trustStore struct {
	*memStore
	mu      sync.Mutex
	pending []string
	err     error
	reads   int
}

func (s *trustStore) PendingMachineIDs(context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.err != nil {
		return nil, s.err
	}
	return slices.Clone(s.pending), nil
}

// newServiceTrust is newServiceOn with st as what says which computers are pending (nil: nothing does).
func newServiceTrust(t *testing.T, f *fakeHub, st Store, trust MachineTrust) *Service {
	t.Helper()
	return withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Trust: trust, Logf: testLogf(t)}))
}

func (s *trustStore) set(pending []string, err error) {
	s.mu.Lock()
	s.pending, s.err = pending, err
	s.mu.Unlock()
}

type resourceDevs struct {
	*fleetDevs
	machines map[string]*proto.Machine
	samples  map[string]*proto.MetricSample
	versions map[string]*bool
}

func (d *resourceDevs) MachineResources(id string) (*proto.Machine, *proto.MetricSample, *bool) {
	return d.machines[id], d.samples[id], d.versions[id]
}

func automaticCloseout(waiting, artifact string, evidence map[string]any) string {
	body := "<closeout status=\"blocked\" merged=\"no\" deployed=\"no\">\nwaiting: " + waiting + "\n"
	if artifact != "" {
		body += "artifact: " + artifact + "\n"
	}
	if evidence != nil {
		raw, _ := json.Marshal(evidence)
		body += "park: " + string(raw) + "\n"
	}
	return body + "</closeout>"
}

func automaticFixture(t *testing.T, reply string) (*Service, *fakeHub, Todo, proto.Session, time.Time) {
	t.Helper()
	s, f, task, c, _ := mechanicalFixture(t)
	holdDigest(s)
	now := time.Now().UTC().Truncate(time.Second)
	c.UpdatedAt, c.LastText = now.Add(-time.Hour), reply
	f.setSessions("box", c)
	task.Delivery = nil
	task.Origin, task.PRURL = "conv1", ""
	task.Supervision.UpdatedAt = now.Add(-2 * time.Hour)
	s.todos.mu.Lock()
	copy := copyTodoLocked(&task)
	s.todos.todos[task.ID] = &copy
	s.todos.mu.Unlock()
	return s, f, task, c, now
}

func automaticMetadata(t *testing.T, v *Supervision) map[string]any {
	t.Helper()
	if v == nil || len(v.Reviews) == 0 {
		t.Fatal("automatic parking did not persist a review")
	}
	raw, err := json.Marshal(v.Reviews[len(v.Reviews)-1])
	if err != nil {
		t.Fatal(err)
	}
	var r map[string]any
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	a, ok := r["automatic"].(map[string]any)
	if !ok {
		t.Fatalf("no durable automatic metadata: %s", raw)
	}
	return a
}

const externalPRSource = "https://github.com/example/app/pull/12"

func externalPRParkArgs(source string) map[string]any {
	evidence := testParkEvidence("external_event", "the upstream change", source, "The PR becomes terminal")
	evidence["pr_event"] = "terminal"
	return map[string]any{"verdict": "parked", "reason": "Waiting for the recorded external object",
		"waiting_on": parkExternalEvent, "until": "2d",
		"evidence": evidence}
}

type externalPRForge struct {
	fakeForge
	terminal string
	calls    []string
	before   func()
}

func (f *externalPRForge) PRStatus(_ context.Context, repo string, number int) (TodoPRStatus, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s#%d", repo, number))
	if f.before != nil {
		before := f.before
		f.before = nil
		before()
	}
	if repo == "example/app" && number == 12 {
		return TodoPRStatus{State: f.terminal}, nil
	}
	return TodoPRStatus{State: "open", HeadOID: "other-head"}, nil
}

func externalPRReceipt(t *testing.T, task Todo) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(task.Supervision.Reviews)
	var reviews []map[string]any
	if err := json.Unmarshal(raw, &reviews); err != nil || len(reviews) == 0 {
		t.Fatalf("reviews: %s %v", raw, err)
	}
	receipt, _ := reviews[len(reviews)-1]["external_pr"].(map[string]any)
	return receipt
}

// #10527: an external-event park may name the worker's existing pending owner prompt by its interaction id.
// The tests read the JSON contract rather than production struct fields so they compile against the pre-fix hub.
const parkOwnerInteractionID = "ix_read_only_permission"

func parkOwnerPrompt() proto.Interaction {
	now := time.Now().UTC()
	deadline := now.Add(6 * time.Hour)
	return proto.Interaction{
		ID: parkOwnerInteractionID, MachineID: "box", SessionID: "s1", Kind: proto.IxQuestion,
		ToolName: "AskUserQuestion", CreatedAt: now.Add(-5 * time.Minute), ExpiresAt: now.Add(2 * time.Hour),
		Questions: []proto.Question{{
			Question: "Allow read-only access to the connector?",
			Options:  []proto.QuestionOption{{Label: "Allow read-only"}, {Label: "Later", Action: proto.QuestionOptionDefer}},
		}},
		Delegate: &proto.Delegate{What: "Read-only connector preflight", Deadline: &deadline},
	}
}

const personReplyContactURL = "https://applink.feishu.cn/client/thread/open?open_chat_id=oc_example&open_thread_id=omt_example&thread_position=1"

func personReplyParkAt(now time.Time) time.Time {
	return now.UTC().Truncate(time.Second).Add(-5 * time.Minute)
}

// These raw JSON fixtures are shared with the PostgreSQL entrypoint tests. Keep provider observations as maps so
// removing the production wire types still leaves this test compiling and failing at its behavior assertions.
func personReplyParkArgs(now time.Time) map[string]any {
	sent := now.UTC().Truncate(time.Second).Add(-10 * time.Minute)
	return map[string]any{
		"verdict": "parked", "reason": "Waiting for the named reviewer to reply", "waiting_on": "someone_else", "until": "3d",
		"evidence": map[string]any{
			"kind": "person_reply", "next_actor": "external", "target": "ou_peer", "wake": "The named reviewer replies in the topic",
			"contact": map[string]any{"channel": "Feishu topic", "url": personReplyContactURL, "sender": "task supervisor",
				"sent_at": sent.Format(time.RFC3339), "request": "Please reply with the requested decision.", "status": "sent"},
			"reply": map[string]any{"source": "larkcli", "brand": "feishu", "app_id": "cli_example", "account_open_id": "ou_owner",
				"person_open_id": "ou_peer", "chat_id": "oc_example", "thread_id": "omt_example", "request_message_id": "om_request"},
		},
	}
}

func personReplyObservation(now time.Time) map[string]any {
	base := now.UTC().Truncate(time.Second)
	watch := map[string]any{"source": "larkcli", "brand": "feishu", "app_id": "cli_example", "account_open_id": "ou_owner",
		"person_open_id": "ou_peer", "chat_id": "oc_example", "thread_id": "omt_example", "request_message_id": "om_request"}
	return map[string]any{
		"watch": watch,
		"request": map[string]any{"id": "om_request", "sender_id": "ou_owner", "sender_type": "user", "id_type": "open_id",
			"chat_id": "oc_example", "thread_id": "omt_example", "url": "https://applink.feishu.cn/client/thread/open?thread_position=1&open_thread_id=omt_example&open_chat_id=oc_example",
			"at": base.Add(-10 * time.Minute).Format(time.RFC3339), "before": base.Add(-10*time.Minute + time.Second).Format(time.RFC3339)},
		"reply": map[string]any{"id": "om_reply", "sender_id": "ou_peer", "sender_type": "user", "id_type": "open_id",
			"chat_id": "oc_example", "thread_id": "omt_example", "at": base.Add(-2 * time.Minute).Format(time.RFC3339),
			"before": base.Add(-2*time.Minute + time.Second).Format(time.RFC3339)},
		"checked_at": base.Format(time.RFC3339),
	}
}

func parkPersonReply(t *testing.T, s *Service, todo Todo, now time.Time) {
	t.Helper()
	if _, err := reviewErr(s, todo.ID, personReplyParkArgs(now)); err != nil {
		t.Fatalf("park person reply task: %v", err)
	}
	if _, _, err := s.updateSupervision(context.Background(), todo.ID, func(v *Supervision) bool {
		p := v.parking()
		if p == nil || len(v.Reviews) == 0 {
			return false
		}
		v.Reviews[len(v.Reviews)-1].At = personReplyParkAt(now)
		return true
	}); err != nil {
		t.Fatalf("set deterministic park time: %v", err)
	}
}

// parkFor parks the supervised task of newSupervisedService for what, waiting on on, until until.
func parkFor(t *testing.T, s *Service, id, what, on, until string) {
	t.Helper()
	if on == parkOwnerPriority {
		seedLegacyPark(t, s, id, what, on, until)
	} else {
		kind, target, sourceURL, wake := "person_reply", "the design team", "", "The design team replies with the requested decision"
		switch on {
		case parkExternalEvent:
			kind, target, sourceURL, wake = "external_event", "the upstream release", "https://example.com/releases/next", "The upstream release is published"
		case parkDate:
			kind, target, sourceURL, wake = "date", "the agreed date", "https://example.com/events/agreed-window", "The recorded date arrives"
			at, err := parseParkUntil(until, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			until = at.UTC().Format(time.RFC3339)
		}
		args := map[string]any{"verdict": "parked", "reason": what, "waiting_on": on, "until": until,
			"evidence": testParkEvidence(kind, target, sourceURL, wake)}
		if _, err := reviewErr(s, id, args); err != nil {
			t.Fatal(err)
		}
	}
	if cur := todoNow(s, id); cur.Supervision.state(cur) != reviewParked {
		t.Fatalf("not parked: %+v", cur.Supervision)
	}
}

// holdDigest keeps the next supervision message back, as after any message that just went: a notice raised waits.
func holdDigest(s *Service) {
	s.supervise.mu.Lock()
	s.supervise.init()
	s.supervise.last = time.Now().Add(time.Hour)
	s.supervise.mu.Unlock()
}

// releaseDigest lets the supervision message holdDigest kept back go now.
func releaseDigest(s *Service) {
	b := &s.supervise
	b.mu.Lock()
	b.init()
	b.last = time.Time{}
	s.scheduleDigestLocked(time.Now())
	b.mu.Unlock()
}

// ledgerDown is a database whose supervision ledger cannot be written while down is set.
type ledgerDown struct {
	DB   *db.DB
	down atomic.Bool
}

func (d *ledgerDown) PutTodoSupervision(ctx context.Context, r db.TodoSupervisionRow) error {
	if d.down.Load() {
		return errors.New("the database did not answer")
	}
	return d.DB.PutTodoSupervision(ctx, r)
}

// requireParkEnded checks the one change besides its receipt that ending a park makes to review history (#10798):
// the park that ended records park_ended_at, no earlier than the park and no later than the wake. It returns after
// with that field reset, so the caller still compares every other field with before.
func requireParkEnded(t *testing.T, before *Supervision, after []TaskReview, wokeBy time.Time) []TaskReview {
	t.Helper()
	park := before.parking()
	if park == nil {
		t.Fatal("no current park to end")
	}
	if len(after) != len(before.Reviews) {
		t.Fatalf("review history length=%d, want unchanged %d", len(after), len(before.Reviews))
	}
	out := slices.Clone(after)
	ended := 0
	for i := range out {
		r, was := &out[i], before.Reviews[i]
		if r.ParkEndedAt.Equal(was.ParkEndedAt) {
			continue
		}
		ended++
		if r.Verdict != reviewParked || !r.At.Equal(park.At) || !was.ParkEndedAt.IsZero() {
			t.Fatalf("park_ended_at changed on review %d (%s at %v, was %v), not on the park that ended (at %v)",
				i, r.Verdict, r.At, was.ParkEndedAt, park.At)
		}
		if r.ParkEndedAt.Before(park.At) || r.ParkEndedAt.After(wokeBy) {
			t.Fatalf("park_ended_at %v is outside the park: from %v to the wake by %v", r.ParkEndedAt, park.At, wokeBy)
		}
		r.ParkEndedAt = was.ParkEndedAt
	}
	if ended != 1 {
		t.Fatalf("park_ended_at was recorded on %d reviews, want exactly the park that ended", ended)
	}
	return out
}

// wakeBound is the latest time a wake run at pass time now can have recorded: the pass time, or for a write that
// takes the wall clock, the moment the wake returned.
func wakeBound(now time.Time) time.Time {
	if wall := time.Now(); wall.After(now) {
		return wall
	}
	return now
}

// testParkEvidence is a source-backed park fixture for admission tests. Its receipt was sent before the test starts.
func testParkEvidence(kind, target, sourceURL, wake string) map[string]any {
	evidence := map[string]any{"kind": kind, "next_actor": "external", "target": target, "wake": wake}
	switch kind {
	case "person_reply":
		evidence["contact"] = map[string]any{"channel": "GitHub discussion", "url": "https://example.com/messages/42", "sender": "task supervisor",
			"sent_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), "request": "Please reply with the agreed decision.", "status": "sent"}
	case "merge_review":
		evidence["url"], evidence["ready"] = sourceURL, true
		evidence["contact"] = map[string]any{"channel": "GitHub review request", "url": "https://example.com/messages/43", "sender": "task supervisor",
			"sent_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), "request": "Please review and merge this ready change.", "status": "sent"}
	case "external_event", "date":
		evidence["url"] = sourceURL
	}
	return evidence
}

// waitingPark is a complete parked review: the task waits for someone else, for three days.
func waitingPark() map[string]any {
	return map[string]any{"verdict": "parked", "reason": "The design team has to pick the icon set first", "waiting_on": "someone_else", "until": "3d",
		"evidence": testParkEvidence("person_reply", "design team", "", "The design team replies with its icon choice")}
}

// seedLegacyPark records an old park directly in the persisted supervision ledger. Legacy owner_priority rows remain
// readable, but new task_review admissions must use needs_user for an owner decision.
func seedLegacyPark(t *testing.T, s *Service, id, reason, waitingOn, until string) {
	t.Helper()
	at := time.Now().UTC()
	deadline, err := parseParkUntil(until, at)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.updateSupervision(context.Background(), id, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: at, Verdict: reviewParked, Reason: reason, Until: deadline, WaitingOn: waitingOn, Parks: 1})
		return true
	}); err != nil {
		t.Fatal(err)
	}
}

// noSessions is a lookup that finds no session: the to-do's agents are closed.
func noSessions(string, string) (proto.Session, bool) { return proto.Session{}, false }

// listCountingDevs counts the copies of a machine's whole list (Sessions): a reader of one row makes none.
type listCountingDevs struct{ n atomic.Int64 }

// countingLists is d counting its copies into the listCountingDevs it returns.
func countingLists(d *fleetDevs) (*devsOver, *listCountingDevs) {
	o, c := overDevs(d), &listCountingDevs{}
	o.sessions = func(id string) ([]proto.Session, bool) { c.n.Add(1); return d.Sessions(id) }
	return o, c
}

func (d *listCountingDevs) lists() int { return int(d.n.Load()) }

// settle waits until no background pass has copied a machine's whole list for a quiet window (longer than the live
// loop's 100 ms coalescing): a pass the fixture started counts too, so the count after it belongs to the call under
// test alone, not to whenever the background work happened to land.
func (d *listCountingDevs) settle() {
	poll := time.NewTicker(200 * time.Millisecond)
	defer poll.Stop()
	for {
		n := d.lists()
		<-poll.C
		if d.lists() == n {
			return
		}
	}
}

type spaceA2AStore struct {
	*memA2AStore
	rows []db.Track
}

func (st *spaceA2AStore) Tracks(context.Context) ([]db.Track, error) { return st.rows, nil }

func spaceA2AFixture(t *testing.T) (s *Service, h *a2aTestHub, st *spaceA2AStore, space, other, main, peer a2aRef) {
	t.Helper()
	st = &spaceA2AStore{memA2AStore: newMemA2AStore(), rows: []db.Track{
		{Slug: "qa-notes", Kind: trackKindSpace, Title: "QA notes", Template: trackTemplateSpace, Revision: 1},
		{Slug: "qa-other", Kind: trackKindSpace, Title: "QA other", Template: trackTemplateSpace, Revision: 1},
		{Slug: "qa-money", Kind: trackKindSpace, Title: "QA money", Template: trackTemplateSpace, DefaultCategories: []string{categoryFinance}, Revision: 1},
	}}
	f := newFakeHub()
	h = &a2aTestHub{fakeHub: f}
	f.hello.Agents.A2A = assistantwire.A2AConfig{}
	f.hello.Assistant.MachineID, f.hello.Assistant.Machines = "mac", []string{"mac"}
	space, other, main = a2aRef{"mac", "space-0001"}, a2aRef{"mac", "space-0002"}, a2aRef{"mac", "main-0001"}
	peer = a2aRef{"box", "runtime.peer-0001"}
	f.sessions["mac"] = []proto.Session{
		{SessionID: space.Session, Assistant: true, Space: "qa-notes", Status: proto.StatusIdle, Agent: "claude", PermissionMode: "acceptEdits"},
		{SessionID: other.Session, Assistant: true, Space: "qa-other", Status: proto.StatusIdle, Agent: "claude"},
		{SessionID: main.Session, Assistant: true, Status: proto.StatusIdle, Agent: "claude"},
		{SessionID: "space-money-0001", Assistant: true, Space: "qa-money", Status: proto.StatusIdle, Agent: "claude"},
	}
	f.sessions["box"] = []proto.Session{{SessionID: peer.Session, Status: proto.StatusIdle, Agent: "pi",
		SourceKind: "runtime", Capabilities: &proto.SessionCapabilities{Send: true, Read: true}}}
	s = New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)})
	s.models().AllowAllDiscovered(true)
	installTestTrackKinds(s)
	setSettings(t, s, func(v *Settings) { v.MachineID = "mac" })
	return s, h, st, space, other, main, peer
}

func spaceA2ACall(t *testing.T, s *Service, from a2aRef, tool string, args map[string]any) proto.ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return s.mcpCall(t.Context(), from.Machine, from.Session, tool, raw, false)
}

func processMemA2A(t *testing.T, s *Service, st *memA2AStore, cfg assistantwire.A2AConfig, id string) *a2aTask {
	t.Helper()
	return a2aProcessOne(t, s, st, cfg, id)
}

func a2aProcessOne(t *testing.T, s *Service, st a2aStore, cfg assistantwire.A2AConfig, id string) *a2aTask {
	t.Helper()
	ctx := t.Context()
	task, err := decodeA2A(st.A2AGet(ctx, id))
	if err != nil || task == nil {
		t.Fatalf("get task %s: %v %v", id, task, err)
	}
	if err := s.a2aProcess(ctx, st, cfg, task); err != nil {
		t.Fatal(err)
	}
	task, err = decodeA2A(st.A2AGet(ctx, id))
	if err != nil || task == nil {
		t.Fatalf("get processed task %s: %v %v", id, task, err)
	}
	return task
}

func a2aAssistantWakeFixture(t *testing.T) (*Service, *a2aTestHub, *memA2AStore, assistantwire.A2AConfig, a2aCaller, a2aRef) {
	t.Helper()
	st := newMemA2AStore()
	f := newFakeHub()
	h := &a2aTestHub{fakeHub: f}
	cfg := assistantwire.A2AConfig{Machines: []string{"mac", "box"}, PublicURL: "https://persona.example.com"}
	f.hello.Agents.A2A = cfg
	f.hello.Assistant.MachineID, f.hello.Assistant.Machines = "mac", []string{"mac"}
	caller := a2aRef{"box", "agent-0001"}
	target := a2aRef{"mac", "main-0001"}
	f.sessions[caller.Machine] = []proto.Session{
		{SessionID: caller.Session, Status: proto.StatusWorking, Agent: "codex"},
	}
	f.sessions[target.Machine] = []proto.Session{
		// Idle-released headless assistant conversation: offline, no Capabilities (node markStopped skips assistants).
		{SessionID: target.Session, Assistant: true, Status: proto.StatusOffline, Agent: "claude"},
	}
	s := New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)})
	setSettings(t, s, func(v *Settings) {
		v.MachineID = target.Machine
		v.Main = target.Session
	})
	return s, h, st, cfg, a2aSessionCaller(caller), target
}

func agentNameRecordOf(s *Service, machine, sid string) agentnaming.Record {
	return s.agentNaming().LedgerRecord(agentnaming.Key(machine, sid))
}

func namingFixture(t *testing.T, answer func(http.ResponseWriter, *http.Request)) (*Service, *fakeHub, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" { // a node's port probe (node/ports.go), not a naming call
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		answer(w, r)
	}))
	t.Cleanup(model.Close)
	f := newFakeHub().withMachine()
	f.ownModels = true
	// Different configured defaults prove that the sorting purpose is used, not title processing.
	f.hello.Models.AI = ai.Config{BaseURL: model.URL, APIKey: "fixture", Model: "processing"}
	f.hello.Models.TriageAI = &ai.Config{BaseURL: model.URL, APIKey: "fixture", Model: "sorting", ReasoningEffort: "off"}
	f.sessions["server"] = []proto.Session{func() proto.Session {
		c := proto.Session{SessionID: "s1", Title: "◐ Claude Code", TitleSource: proto.TitleSourcePrompt, Status: proto.StatusWorking, UpdatedAt: time.Now()}
		c.SetOutputTokens(123)
		return c
	}()}
	f.items = []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText, Text: "用中文工作，最后用中文汇报。修复 PDF 导出时丢失图片的问题。"}, {Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "正在检查导出图片的路径。"}, {Seq: 3, Role: "user", Kind: proto.KindText, Text: "先保证导出文件里能看到图片。"}}
	return newTestService(t, f), f, calls
}

const (
	adapterID       = "acme-code"
	adapterProvider = "node:" + adapterID
	adapterHost     = "code.example.com"
	adapterRepo     = "https://" + adapterHost + "/team/app"
	adapterTaskLink = adapterRepo + "/reviews/12"
)

type repositoryAdapterNode struct {
	online, advertised bool
	connected          time.Time
	inventory          []repositorywire.AdapterInfo
	reply              func(repositorywire.AdapterCallRequest) (repositorywire.AdapterCallResponse, error)
}

func adapterRegistration(hosts ...string) repositorywire.AdapterInfo {
	return repositorywire.AdapterInfo{ID: adapterID, Name: "Acme Code", Hosts: hosts, State: repositorywire.AdapterAvailable,
		LinkKinds: []repository.LinkLabel{{Kind: "pull_request", Label: "Review"}}}
}

func exampleAdapterNode(hosts ...string) repositoryAdapterNode {
	return repositoryAdapterNode{online: true, advertised: true, connected: time.Unix(100, 0),
		inventory: []repositorywire.AdapterInfo{adapterRegistration(hosts...)}, reply: exampleAdapterReply}
}

type repositoryAdapterRPC struct {
	machine string
	method  string
	request repositorywire.AdapterCallRequest
}

type repositoryAdapterDevices struct {
	fakeDevices
	mu    sync.Mutex
	nodes map[string]repositoryAdapterNode
	calls []repositoryAdapterRPC
}

func (d *repositoryAdapterDevices) List() []devices.Summary {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []devices.Summary
	for id, n := range d.nodes {
		out = append(out, devices.Summary{ID: id, Online: n.online, RepoAdapters: n.advertised})
	}
	return out
}

func (d *repositoryAdapterDevices) ConnectedNodeIDs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var ids []string
	for id, n := range d.nodes {
		if n.online && !n.connected.IsZero() {
			ids = append(ids, id)
		}
	}
	return ids
}

func (d *repositoryAdapterDevices) ConnectedAt(id string) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.nodes[id].connected
}

func (d *repositoryAdapterDevices) CallNode(_ context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	call := repositoryAdapterRPC{machine: id, method: method}
	if method == repositorywire.MethodRepoAdapterCall {
		if err := json.Unmarshal(params, &call.request); err != nil {
			return nil, err
		}
	}
	d.mu.Lock()
	n := d.nodes[id]
	d.calls = append(d.calls, call)
	d.mu.Unlock()
	if !n.online || !n.advertised {
		return nil, apierr.ErrOffline
	}
	switch method {
	case repositorywire.MethodRepoAdapterInventory:
		return json.Marshal(repositorywire.AdapterInventoryResponse{Adapters: n.inventory})
	case repositorywire.MethodRepoAdapterCall:
		reply, err := n.reply(call.request)
		if err != nil {
			return nil, err
		}
		return json.Marshal(reply)
	default:
		return nil, fmt.Errorf("unexpected method %s", method)
	}
}

func (d *repositoryAdapterDevices) set(id string, node repositoryAdapterNode) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.nodes[id] = node
}

func (d *repositoryAdapterDevices) takeCalls() []repositoryAdapterRPC {
	d.mu.Lock()
	defer d.mu.Unlock()
	calls := d.calls
	d.calls = nil
	return calls
}

func adapterSuccess(data any) (repositorywire.AdapterCallResponse, error) {
	raw, err := json.Marshal(data)
	return repositorywire.AdapterCallResponse{OK: true, Data: raw}, err
}

func exampleAdapterReply(req repositorywire.AdapterCallRequest) (repositorywire.AdapterCallResponse, error) {
	switch req.Op {
	case repositorywire.AdapterOpRepoGet:
		return adapterSuccess(repositorywire.AdapterRepoGetResult{InstanceURL: "https://" + adapterHost, Path: "team/app",
			CanonicalURL: adapterRepo, CloneURL: "git@" + adapterHost + ":team/app.git", DisplayName: "Team App"})
	case repositorywire.AdapterOpLinkResolve:
		return adapterSuccess(repositorywire.AdapterLinkResolveResult{Kind: repositorywire.AdapterLinkPullRequest, Number: "12",
			CanonicalURL: adapterTaskLink, Title: "Review the app", State: repositorywire.AdapterLinkOpen})
	default:
		return repositorywire.AdapterCallResponse{}, fmt.Errorf("unexpected operation %s", req.Op)
	}
}

func reviewAdapterDevices(s *Service, link, detail repositorywire.AdapterLinkState) *repositoryAdapterDevices {
	node := exampleAdapterNode(adapterHost)
	if detail != "" {
		node.inventory[0].Capabilities = []repositorywire.AdapterCapability{repositorywire.AdapterCapabilityPRStatus}
	}
	node.reply = func(req repositorywire.AdapterCallRequest) (repositorywire.AdapterCallResponse, error) {
		switch req.Op {
		case repositorywire.AdapterOpLinkResolve:
			return adapterSuccess(repositorywire.AdapterLinkResolveResult{
				Kind: repositorywire.AdapterLinkPullRequest, Number: "12", CanonicalURL: adapterTaskLink, State: link,
			})
		case repositorywire.AdapterOpPRGet:
			var p repositorywire.AdapterPRGetParams
			if err := json.Unmarshal(req.Params, &p); err != nil || p.Repo.Provider != adapterProvider ||
				p.Repo.Path != "team/app" || p.URL != adapterTaskLink || p.Number != "12" {
				return repositorywire.AdapterCallResponse{}, fmt.Errorf("invalid pr.get selector: %+v", p)
			}
			out := repositorywire.AdapterPRGetResult{
				Number: "12", CanonicalURL: adapterTaskLink, State: detail, Title: "Check the app",
				Draft: true, Author: "alice", ViewerIsAuthor: true, HeadRef: "fix/check-app", BaseRef: "main",
				HeadSHA: "0123456789abcdef0123456789abcdef01234567", Mergeable: "conflicting",
				ReviewState: repositorywire.AdapterReviewChangesRequested, CIState: repositorywire.AdapterCIFailure,
				UpdatedAt: "2026-12-04T14:30:00+08:00",
			}
			if detail == repositorywire.AdapterLinkMerged {
				out.MergeCommit = "fedcba9876543210fedcba9876543210fedcba98"
				out.MergedAt = "2026-12-04T06:29:00Z"
			}
			return adapterSuccess(out)
		default:
			return exampleAdapterReply(req)
		}
	}
	d := &repositoryAdapterDevices{nodes: map[string]repositoryAdapterNode{"computer-a": node}}
	s.devs = d
	return d
}

func checkReviewAdapterCalls(t *testing.T, calls []repositoryAdapterRPC, want ...repositorywire.AdapterOp) {
	t.Helper()
	var got []repositorywire.AdapterOp
	for _, c := range calls {
		if c.method == repositorywire.MethodRepoAdapterCall {
			got = append(got, c.request.Op)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("adapter calls = %v, want %v", got, want)
	}
}

// createdCard is ix as the manager registers it when its agent asks (waitRegisteredInteraction, the Codex sync):
// stamped, and bound to the to-do its agent works on at that moment (#23886). Its answer counts for that to-do only,
// whatever the agent works on by the time the owner answers; a card never bound (one an older manager made) counts
// for none.
func createdCard(s *Service, ix proto.Interaction) proto.Interaction {
	if ix.CreatedAt.IsZero() {
		ix.CreatedAt = time.Now().UTC()
	}
	return s.bindInteractionTodo(context.Background(), ix)
}

// Agent-send wake helpers shared with the untagged supervisor_follow_up_test.go and the fleet cluster tests.
// They live in this untagged testkit file so every shard build can resolve them (TestAssistantShardRefs).
func pendingAgentSendWakes(s *Service) []superviseSignal {
	s.supervise.mu.Lock()
	defer s.supervise.mu.Unlock()
	var wakes []superviseSignal
	for _, g := range s.supervise.pending {
		if g.Kind == sigAgentSendReplies {
			wakes = append(wakes, g)
		}
	}
	return wakes
}

func expectAgentSendWake(t *testing.T, s *Service, self, todo string, details ...string) superviseSignal {
	t.Helper()
	wakes := pendingAgentSendWakes(s)
	if len(wakes) != 1 || wakes[0].To != self || wakes[0].Todo != todo {
		t.Fatalf("reply wakes = %+v, want one for %q on to-do %q", wakes, self, todo)
	}
	for _, detail := range details {
		if !strings.Contains(wakes[0].Detail, detail) {
			t.Errorf("wake detail %q does not contain %q", wakes[0].Detail, detail)
		}
	}
	return wakes[0]
}

func agentSendWakeSession(id, title string) proto.Session {
	return proto.Session{SessionID: id, Title: title, Cwd: "/code/app", Status: proto.StatusIdle, Rev: 1}
}

func itemReads(f *fakeHub) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.itemReads
}

// taskLedger is every todo as stored (the user's own included: todosOf leaves them out) and every item of these
// conversations' feeds, for a before and after that a send must leave alone.
func taskLedger(t *testing.T, s *Service, convs ...string) string {
	t.Helper()
	s.todos.mu.RLock()
	todos := make([]Todo, 0, len(s.todos.todos))
	for _, td := range s.todos.todos {
		copy := copyTodoLocked(td)
		if copy.Supervision != nil {
			// These snapshots guard ownership and lifecycle; task_followup_test.go checks send receipts separately.
			copy.Supervision.FollowedUpAt = nil
		}
		todos = append(todos, copy)
	}
	s.todos.mu.RUnlock()
	slices.SortFunc(todos, func(a, b Todo) int { return strings.Compare(a.ID, b.ID) })
	feeds := map[string][]FeedItem{}
	for _, c := range convs {
		items, _, err := s.feed(t.Context(), c, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		feeds[c] = items
	}
	b, err := json.Marshal(map[string]any{"todos": todos, "feeds": feeds})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// failTodoLoadStore: its todo book (to-dos and their agents, #22980) cannot be read; the rest delegates to memory.
type failTodoLoadStore struct {
	*profileTaskStore
	todoStore
	block <-chan struct{}
}

func newFailTodoLoadStore() *failTodoLoadStore {
	return &failTodoLoadStore{profileTaskStore: &profileTaskStore{
		memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
}
func (st *failTodoLoadStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return nil, errors.New("the todo book is unavailable")
}
func (st *failTodoLoadStore) ListTodos(ctx context.Context) ([]db.TodoRow, error) {
	if st.block != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-st.block:
		}
	}
	return nil, errors.New("the todo book is unavailable")
}

// parkEvidenceArgs uses the public tool's JSON contract so these tests still
// compile against the pre-change production code. It lives in the untagged
// fleet testkit because both fleet- and channels_ext-shard tests reference it.
func parkEvidenceArgs(kind string) map[string]any {
	e := map[string]any{"kind": kind, "next_actor": "external", "target": "reviewer-a", "wake": "The named reviewer replies in the linked thread"}
	a := map[string]any{"verdict": "parked", "reason": "The requested review is outside the Agent's control",
		"waiting_on": "someone_else", "until": "3d", "evidence": e}
	switch kind {
	case "person_reply", "merge_review":
		e["contact"] = map[string]any{"channel": "project discussion", "url": "https://example.org/messages/request-1",
			"sender": "requester-a", "sent_at": time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano),
			"request": "Please review the ready change and reply in this thread", "status": "sent"}
		if kind == "merge_review" {
			e["ready"], e["url"] = true, "https://github.com/example/project/pull/42"
		}
	case "external_event":
		a["waiting_on"] = "external_event"
		e["target"], e["url"], e["wake"] = "upstream check run 42", "https://example.org/checks/42", "The bound check run completes"
	case "date":
		a["waiting_on"], a["until"] = "date", time.Now().UTC().Add(72*time.Hour).Format(time.RFC3339Nano)
		e["target"], e["url"], e["wake"] = "the announced application window", "https://example.org/announcements/applications", "The recorded opening date arrives"
	}
	return a
}

// resourceDefinitionsKey and resourceMirrorKey are the shared resources' settings of the definitions and of a
// resource's mirror, which orchestration_policy_test.go seeds (internal/assistant/sharedresources' test hooks).
const resourceDefinitionsKey = sharedresources.DefinitionsSettingKey

func resourceMirrorKey(id string) string { return sharedresources.MirrorSettingKey(id) }

func stringOf(v any) string { s, _ := v.(string); return s }

func (ft *fleetTest) watchAttribution(id string, first error, want int) {
	ft.s.fleet.mu.Lock()
	p := ft.s.fleet.interactions[id]
	ft.s.fleet.mu.Unlock()
	attempts := 0
	ft.f.answerNode(DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		if m["steer"] != true || !cardreceipt.IsAttribution(proto.Item{Role: "user", Kind: proto.KindText, Text: stringOf(m["text"])}) {
			return nil, nil
		}
		attempts++
		if p.codex {
			if _, ok := ft.s.pendingIx(id); ok {
				ft.t.Error("attributed before settlement")
			}
		} else {
			released := false
			select {
			case <-p.resolved:
				released = true
			default:
			}
			if released != (attempts > 1) {
				ft.t.Errorf("attempt %d, released=%v", attempts, released)
			}
		}
		if attempts == 1 {
			return nil, first
		}
		return map[string]any{}, nil
	})
	ft.t.Cleanup(func() {
		if attempts != want {
			ft.t.Errorf("attribution attempts=%d want %d", attempts, want)
		}
	})
}
