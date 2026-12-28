package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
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
	d.machines[id].sessions = slices.Clone(list)
	for i := range d.machines[id].sessions {
		d.machines[id].sessions[i].MachineID = id
	}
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
	return capability == nodeproto.ParkWatch || capability == nodeproto.StartSessionID || capability == nodeproto.VisitorIsolation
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

// The event worker exits on idle. Wait for the bubble's remaining activity.
func endFleetQueue(t *testing.T, _ *Service) { t.Cleanup(synctest.Wait) }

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
