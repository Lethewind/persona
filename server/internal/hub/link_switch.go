package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The hub journals SSH-to-Link changes so a manager can complete or undo its last switch after restart.

var linkSwitchFor = 30 * time.Minute

// A switch's steps in the audit; the last three end it.
const (
	switchBegin       = "begin"
	switchBegun       = "begun"
	switchSucceeded   = "succeeded"
	switchRolledBack  = "rolled_back"
	switchBeginFailed = "begin_failed"
)

func switchEnded(step string) bool {
	return step == switchSucceeded || step == switchRolledBack || step == switchBeginFailed
}

// linkSwitches serializes changes per machine and retains the latest outcome for retries.
type linkSwitches struct {
	mu       sync.Mutex
	run      map[string]*linkSwitchRun
	ended    map[string]linkSwitchEnded
	changing map[string]chan struct{} // per-machine begin/end or outstanding move reservations
	reserved map[string]int           // moves and removals under way
	now      func() time.Time         // nil uses the real clock
}

func (s *linkSwitches) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// linkSwitchRun identifies the active operation and the pairing code it owns.
type linkSwitchRun struct {
	operation, by, manager, pairHash string
	until                            time.Time
}

// linkSwitchEnded is how a computer's last switch ended (step), with the manager that began it and its code's hash.
type linkSwitchEnded struct{ operation, step, manager, pairHash string }

// errLinkSwitchHeld: a move or a removal of the computer, or another switch of it, is under way.
var errLinkSwitchHeld = errors.New("the computer is being moved, removed or switched")

// serialize waits behind this machine's begin or end but refuses a conflicting move immediately.
func (s *linkSwitches) serialize(ctx context.Context, mid string, begin bool) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.mu.Lock()
		if begin && s.reserved[mid] > 0 {
			s.mu.Unlock()
			return nil, errLinkSwitchHeld
		}
		wait := s.changing[mid]
		if wait == nil {
			if s.changing == nil {
				s.changing = make(map[string]chan struct{})
			}
			s.changing[mid] = make(chan struct{})
			s.mu.Unlock()
			return func() { s.mu.Lock(); s.releaseChange(mid); s.mu.Unlock() }, nil
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-wait:
		}
	}
}

func (s *linkSwitches) releaseChange(mid string) {
	close(s.changing[mid])
	delete(s.changing, mid)
}

// claim makes r computer mid's switch under way, unless a move or a removal holds it or another switch does.
func (s *linkSwitches) claim(mid string, r *linkSwitchRun, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reserved[mid] > 0 {
		return errLinkSwitchHeld
	}
	if old := s.run[mid]; old != nil && now.Before(old.until) {
		return errLinkSwitchHeld
	}
	putEntry(&s.run, mid, r)
	return nil
}

// begun records the code of switch op of computer mid.
func (s *linkSwitches) begun(mid, op, pairHash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.run[mid]; r != nil && r.operation == op {
		r.pairHash = pairHash
	}
}

// finish records that switch e.operation of computer mid ended (e.step).
func (s *linkSwitches) finish(mid string, e linkSwitchEnded) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.run[mid]; r != nil && r.operation == e.operation {
		delete(s.run, mid)
	}
	putEntry(&s.ended, mid, e)
}

// drop forgets switch op of computer mid, which never got as far as the audit.
func (s *linkSwitches) drop(mid, op string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.run[mid]; r != nil && r.operation == op {
		delete(s.run, mid)
	}
}

// live: a switch of computer mid is under way here and its time has not run out.
func (s *linkSwitches) live(mid string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.run[mid]
	return r != nil && now.Before(r.until)
}

// hold keeps the computers from a begin until release; errLinkSwitchInProgress when one of them switches here now.
func (s *linkSwitches) hold(mids []string, now time.Time) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, mid := range mids {
		if r := s.run[mid]; (r != nil && now.Before(r.until)) || (s.changing[mid] != nil && s.reserved[mid] == 0) {
			return nil, errLinkSwitchInProgress
		}
	}
	if s.reserved == nil {
		s.reserved = map[string]int{}
	}
	if s.changing == nil {
		s.changing = make(map[string]chan struct{})
	}
	for _, mid := range mids {
		if s.changing[mid] == nil {
			s.changing[mid] = make(chan struct{})
		}
		s.reserved[mid]++
	}
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, mid := range mids {
			if s.reserved[mid]--; s.reserved[mid] == 0 {
				delete(s.reserved, mid)
				s.releaseChange(mid)
			}
		}
	}), nil
}

// linkSwitchAudit recovers switches when their in-memory record is gone.
type linkSwitchAudit interface {
	LinkSwitchLatest(ctx context.Context, machine string) (*db.LinkSwitchRow, error)
	LinkSwitchHistory(ctx context.Context, machine, operation string) ([]db.LinkSwitchRow, error)
}

func (h *Hub) switchAudit() linkSwitchAudit {
	a, _ := h.store.(linkSwitchAudit)
	return a
}

type linkSwitchOp struct {
	known, latest, begun     bool
	manager, pairHash, ended string
}

// linkSwitchOpOf reads the latest matching in-memory operation before consulting the audit.
func (h *Hub) linkSwitchOpOf(ctx context.Context, mid, op string) (linkSwitchOp, error) {
	s := &h.linkSwitch
	s.mu.Lock()
	run, ended := s.run[mid], s.ended[mid]
	var st linkSwitchOp
	switch {
	case run != nil && run.operation == op:
		st = linkSwitchOp{known: true, latest: true, begun: run.pairHash != "", manager: run.manager, pairHash: run.pairHash}
	case run == nil && ended.operation == op:
		st = linkSwitchOp{known: true, latest: true, begun: ended.pairHash != "", manager: ended.manager, pairHash: ended.pairHash,
			ended: ended.step}
	}
	newer := run != nil && run.operation != op // a switch begun after it
	s.mu.Unlock()
	audit := h.switchAudit()
	if st.known || audit == nil {
		return st, nil
	}
	history, err := audit.LinkSwitchHistory(ctx, mid, op)
	if err != nil {
		return st, err
	}
	for _, r := range history {
		if st.manager == "" {
			st.manager = strings.TrimPrefix(r.Actor, "manager:")
		}
		switch {
		case r.Step == switchBegin:
			st.known = true
		case r.Step == switchBegun:
			st.known, st.begun, st.pairHash = true, true, r.PairHash
		case switchEnded(r.Step) && st.ended == "":
			st.ended = r.Step
		}
	}
	if st.known && !newer {
		latest, err := audit.LinkSwitchLatest(ctx, mid)
		if err != nil {
			return st, err
		}
		st.latest = latest != nil && latest.Operation == op
	}
	return st, nil
}

// linkSwitchAudited recovers a live hold from the most recent unfinished operation.
func (h *Hub) linkSwitchAudited(ctx context.Context, mid string) (bool, error) {
	audit := h.switchAudit()
	if audit == nil {
		return false, nil
	}
	latest, err := audit.LinkSwitchLatest(ctx, mid)
	if err != nil || latest == nil || switchEnded(latest.Step) {
		return false, err
	}
	began := latest.At
	history, err := audit.LinkSwitchHistory(ctx, mid, latest.Operation)
	if err != nil {
		return false, err
	}
	if len(history) > 0 {
		began = history[0].At
	}
	return h.linkSwitch.clock().Sub(began) < linkSwitchFor, nil
}

// linkSwitchUnderWay: a switch holds computer mid now (this hub's, or one from before its restart).
func (h *Hub) linkSwitchUnderWay(ctx context.Context, mid string) (bool, error) {
	if h.linkSwitch.live(mid, h.linkSwitch.clock()) {
		return true, nil
	}
	return h.linkSwitchAudited(ctx, mid)
}

// holdLinkSwitch reserves machines for a move or removal until release.
func (h *Hub) holdLinkSwitch(ctx context.Context, mids ...string) (func(), error) {
	for _, mid := range mids {
		busy, err := h.linkSwitchAudited(ctx, mid)
		if err != nil {
			return nil, err
		}
		if busy {
			return nil, errLinkSwitchInProgress
		}
	}
	// A begin since is in memory: hold sees it, or it sees the hold.
	return h.linkSwitch.hold(mids, h.linkSwitch.clock())
}

func (h *Hub) holdManagerLinkSwitch(ctx context.Context, id string) (func(), error) {
	var mids []string
	for _, mc := range h.knownEntries() {
		if h.entryOwner(mc.ID) == id {
			mids = append(mids, mc.ID)
		}
	}
	return h.holdLinkSwitch(ctx, mids...)
}

func linkSwitchRefusal(code, msg string) *rpc.Error { return &rpc.Error{Code: code, Message: msg} }

// linkSwitchNoMachine: the computer is none of this manager's (gone, or another manager's now).
func linkSwitchNoMachine() *rpc.Error {
	return linkSwitchRefusal(devicewire.LinkSwitchCodeNoMachine, "no such computer of this manager")
}

// linkSwitchEntryGone detects removal from the keeper list or on-disk configuration.
func (h *Hub) linkSwitchEntryGone(mid string) bool {
	if h.knownEntry(mid) == nil {
		return true
	}
	if h.cfgEntry(mid) == nil {
		return false // its manager keeps it
	}
	entry, _, err := hubJSONEntry(h.cfg.dir, mid)
	return err == nil && entry == nil
}

// linkSwitchGone acknowledges rollback after the computer left its original manager.
func linkSwitchGone() *rpc.Error {
	return linkSwitchRefusal(devicewire.LinkSwitchCodeRolledBackGone, "the switch is undone; the computer is no longer this manager's")
}

func linkSwitchInvalid(msg string) *rpc.Error {
	return &rpc.Error{Code: bus.CodeInvalidParams, Message: msg}
}

// What an entry's compare-and-swap finds instead of what it expected (swapMachineKind).
var (
	errSwapKind = errors.New("the computer's entry is not of the kind expected")
	errSwapHost = errors.New("the computer's ssh_host is not the one expected")
	// errSwapDone: the entry already is what the swap would make it; nothing is written.
	errSwapDone = errors.New("the computer's entry already has that kind")
)

func init() {
	handleTypedBus(devicewire.LinkSwitchBeginMethod, devicewire.MethodLinkSwitchBegin+": ", (*Hub).beginLinkSwitch)
	handleTypedBus(devicewire.LinkSwitchEndMethod, devicewire.MethodLinkSwitchEnd+": ", func(h *Hub, ctx context.Context, c *busConn, p devicewire.LinkSwitchEnd) (buswire.None, error) {
		return buswire.None{}, h.endLinkSwitch(ctx, c, p)
	})
}

// beginLinkSwitch is devices.link_switch.begin from manager c.
func (h *Hub) beginLinkSwitch(ctx context.Context, c *busConn, p devicewire.LinkSwitchBegin) (devicewire.LinkSwitchBegun, error) {
	mid := p.MachineID
	run := &linkSwitchRun{operation: clip(p.Operation, 64), by: clip(p.By, 16), manager: c.managerID()}
	if run.operation == "" {
		return devicewire.LinkSwitchBegun{}, linkSwitchInvalid(devicewire.MethodLinkSwitchBegin + ": operation is required")
	}
	release, gateErr := h.linkSwitch.serialize(ctx, mid, true)
	if gateErr != nil {
		if errors.Is(gateErr, errLinkSwitchHeld) {
			if err := h.linkSwitchReady(ctx, c, p, run.operation); err != nil {
				return devicewire.LinkSwitchBegun{}, err
			}
			return devicewire.LinkSwitchBegun{}, linkSwitchRefusal(devicewire.LinkSwitchCodeChanged, gateErr.Error())
		}
		return devicewire.LinkSwitchBegun{}, gateErr
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return devicewire.LinkSwitchBegun{}, err // the manager stopped waiting while this waited for its turn: nothing begins
	}
	if err := h.linkSwitchReady(ctx, c, p, run.operation); err != nil {
		return devicewire.LinkSwitchBegun{}, err
	}
	// Ordinary pairing checks the entry under this lock. Keep its temporary
	// Link kind private until the audit commits or undo restores SSH.
	h.machineAdd.Lock()
	defer h.machineAdd.Unlock()
	if err := ctx.Err(); err != nil {
		return devicewire.LinkSwitchBegun{}, err
	}
	now := h.linkSwitch.clock()
	run.until = now.Add(linkSwitchFor)
	if err := h.linkSwitch.claim(mid, run, now); err != nil {
		return devicewire.LinkSwitchBegun{}, linkSwitchRefusal(devicewire.LinkSwitchCodeChanged, errLinkSwitchHeld.Error())
	}
	// Asked, before anything changes: a hub that stops from here on finds the switch in the audit.
	if err := h.linkSwitchRecord(ctx, c, mid, run.operation, run.by, switchBegin, nil); err != nil {
		h.linkSwitch.drop(mid, run.operation)
		return devicewire.LinkSwitchBegun{}, fmt.Errorf("the switch's audit: %w", err)
	}
	err := h.swapMachineKind(ctx, mid, kindLink, func(mc MachineConfig) error {
		switch {
		case kindOf(mc) != "ssh":
			return errSwapKind
		case mc.SSHHost != p.SSHHost:
			return errSwapHost
		}
		return nil
	})
	if err != nil {
		h.beginFailed(ctx, c, mid, run)
		return devicewire.LinkSwitchBegun{}, linkSwitchSwapErr(err)
	}
	code, err := h.newPairCode(ctx, mid)
	if err != nil {
		h.undoBegin(ctx, c, mid, run, "")
		return devicewire.LinkSwitchBegun{}, fmt.Errorf("the computer's pairing code: %w", err)
	}
	hash := hashToken(code.Token)
	if err := h.linkSwitchRecord(ctx, c, mid, run.operation, run.by, switchBegun, map[string]any{"pair_hash": hash}); err != nil {
		h.undoBegin(ctx, c, mid, run, hash)
		return devicewire.LinkSwitchBegun{}, fmt.Errorf("the switch's audit: %w", err)
	}
	h.linkSwitch.begun(mid, run.operation, hash)
	h.logf("[%s] link switch %s begun (asked by %s, through %s)", mid, run.operation, run.by, run.manager)
	return devicewire.LinkSwitchBegun{Link: code.PairURL, PairHash: hash}, nil
}

// undoBegin leaves a failed cleanup recoverable by the manager's rollback.
func (h *Hub) undoBegin(ctx context.Context, c *busConn, mid string, run *linkSwitchRun, hash string) {
	ctx = context.WithoutCancel(ctx)
	if hash != "" {
		h.linkSwitch.begun(mid, run.operation, hash)
		if _, err := h.revokeLinkSwitch(ctx, mid, hash); err != nil {
			h.logf("[%s] link switch %s: its begin failed, and its code could not be revoked: %v", mid, run.operation, err)
			return
		}
	}
	if err := h.swapMachineKind(ctx, mid, "ssh", linkSwitchBack); err != nil && !errors.Is(err, errSwapDone) {
		h.logf("[%s] link switch %s: its begin failed, and its kind could not be put back to ssh: %v", mid, run.operation, err)
		return
	}
	h.beginFailed(ctx, c, mid, run)
}

// beginFailed ends a begin that changed nothing in the end (begin_failed). The machine's switch is held.
func (h *Hub) beginFailed(ctx context.Context, c *busConn, mid string, run *linkSwitchRun) {
	if err := h.linkSwitchRecord(context.WithoutCancel(ctx), c, mid, run.operation, run.by, switchBeginFailed, nil); err != nil {
		h.logf("[%s] link switch %s: its begin changed nothing, which the audit could not record: %v", mid, run.operation, err)
	}
	h.linkSwitch.finish(mid, linkSwitchEnded{run.operation, switchBeginFailed, run.manager, run.pairHash})
}

// linkSwitchReady refuses a begin the hub cannot do now (devicewire's LinkSwitchCode*). The machine's switch is held.
func (h *Hub) linkSwitchReady(ctx context.Context, c *busConn, p devicewire.LinkSwitchBegin, op string) error {
	mid := p.MachineID
	if mid == "" || h.ownsMachine(c, mid) != nil {
		return linkSwitchNoMachine()
	}
	mc := h.knownEntry(mid)
	switch {
	case mc == nil:
		return linkSwitchNoMachine()
	case kindOf(*mc) != "ssh":
		return linkSwitchRefusal(devicewire.LinkSwitchCodeNotSSH, "the computer is not reached over ssh")
	case mc.SSHHost != p.SSHHost:
		return linkSwitchRefusal(devicewire.LinkSwitchCodeChanged, "the computer's entry changed")
	case h.isMachineRevoked(wireids.MachineID(mid), ""):
		return linkSwitchRefusal("machine_revoked", "machine is revoked")
	case h.machineUntrusted(mid):
		return linkSwitchRefusal(devicewire.LinkSwitchCodePending, i18n.T(h.userLang(), "hub-machine_trust.pending"))
	case !h.linkPairable():
		return linkSwitchRefusal(devicewire.LinkSwitchCodeUnavailable, i18n.T(h.userLang(), "hub-pairing.tls_required"))
	case h.store == nil:
		return errors.New("no database")
	}
	inUse, err := h.store.MachineLinkInUse(ctx, mid)
	if err != nil {
		return err
	}
	if inUse {
		return linkSwitchRefusal(devicewire.LinkSwitchCodeExistingLink, "the computer has a Persona Link credential or pairing code already")
	}
	if audit := h.switchAudit(); audit != nil {
		if used, err := audit.LinkSwitchHistory(ctx, mid, op); err != nil {
			return err
		} else if len(used) > 0 {
			return linkSwitchInvalid("this operation id was used before")
		}
	}
	if busy, err := h.linkSwitchAudited(ctx, mid); err != nil {
		return err
	} else if busy {
		return linkSwitchRefusal(devicewire.LinkSwitchCodeChanged, "another switch of the computer is under way")
	}
	return nil
}

// linkSwitchBack is end's compare-and-swap: kind link goes back to ssh; ssh is so already.
func linkSwitchBack(mc MachineConfig) error {
	switch kindOf(mc) {
	case kindLink:
		return nil
	case "ssh":
		return errSwapDone
	}
	return errSwapKind
}

func missingSwitchMachine(err error) bool {
	return errors.Is(err, errNoMachine) || rpcCodeOf(err) == devicewire.CodeNoDevice
}

// linkSwitchSwapErr is what a refused compare-and-swap answers the manager.
func linkSwitchSwapErr(err error) error {
	switch {
	case missingSwitchMachine(err):
		return linkSwitchNoMachine()
	case errors.Is(err, errSwapKind):
		return linkSwitchRefusal(devicewire.LinkSwitchCodeNotSSH, "the computer's entry is not of the kind expected")
	case errors.Is(err, errSwapHost):
		return linkSwitchRefusal(devicewire.LinkSwitchCodeChanged, "the computer's entry changed")
	}
	return err
}

// endLinkSwitch verifies the operation and its pairing hash before finalizing or undoing the switch.
func (h *Hub) endLinkSwitch(ctx context.Context, c *busConn, p devicewire.LinkSwitchEnd) error {
	mid, op := p.MachineID, clip(p.Operation, 64)
	rollBack := p.Outcome == devicewire.LinkSwitchRolledBack
	switch {
	case p.Outcome != devicewire.LinkSwitchSucceeded && !rollBack:
		return linkSwitchInvalid(devicewire.MethodLinkSwitchEnd + ": unknown outcome")
	case mid == "" || op == "":
		return linkSwitchInvalid(devicewire.MethodLinkSwitchEnd + ": machine_id and operation are required")
	}
	release, gateErr := h.linkSwitch.serialize(ctx, mid, false)
	if gateErr != nil {
		return gateErr
	}
	defer release()
	st, err := h.linkSwitchOpOf(ctx, mid, op)
	if err != nil {
		return err
	}
	moved := h.ownsMachine(c, mid) != nil
	if moved {
		// A former owner may revoke only its own latest, explicitly identified pairing credential.
		if !rollBack || !st.known || !st.latest || st.manager != c.managerID() || p.PairHash != "" && p.PairHash != st.pairHash {
			return linkSwitchNoMachine()
		}
		switch st.ended {
		case switchRolledBack, switchBeginFailed:
			return linkSwitchGone()
		case "":
			if p.PairHash == "" {
				return linkSwitchNoMachine()
			}
		default:
			return linkSwitchNoMachine()
		}
	}
	switch st.ended {
	case switchSucceeded:
		if rollBack {
			return linkSwitchRefusal(devicewire.LinkSwitchCodeSucceeded, "this switch succeeded; nothing is undone")
		}
		return nil
	case switchRolledBack, switchBeginFailed:
		switch {
		case !rollBack:
			return linkSwitchInvalid("this switch did not succeed: it was undone")
		case h.linkSwitchEntryGone(mid):
			return linkSwitchGone() // as the first answer said: the computer is gone since
		}
		return nil
	}
	if !st.known || !st.latest {
		if rollBack {
			h.logf("[%s] link switch %s rolled back, which is no switch under way here: nothing to undo", mid, op)
			return nil
		}
		return linkSwitchInvalid("no such switch under way")
	}
	if p.PairHash != "" && p.PairHash != st.pairHash {
		return linkSwitchInvalid("pair_hash is not this switch's code")
	}
	step := switchSucceeded
	var detail map[string]any
	var refused error
	if !rollBack {
		if !st.begun {
			return linkSwitchInvalid("this switch made no pairing code")
		}
	} else {
		step = switchRolledBack
		h.machineAdd.Lock()
		defer h.machineAdd.Unlock()
		revoked, err := h.revokeLinkSwitch(ctx, mid, st.pairHash)
		if err != nil {
			return err
		}
		detail = map[string]any{"credentials_revoked": revoked}
		if moved {
			detail["moved"] = true
			refused = linkSwitchGone()
		} else {
			switch err := h.swapMachineKind(ctx, mid, "ssh", linkSwitchBack); {
			case err == nil, errors.Is(err, errSwapDone):
			case missingSwitchMachine(err):
				refused = linkSwitchGone()
			case errors.Is(err, errSwapKind):
				refused = linkSwitchSwapErr(err)
			default:
				return err
			}
		}
	}
	if err := h.linkSwitchRecord(ctx, c, mid, op, "", step, detail); err != nil {
		return fmt.Errorf("the switch's audit: %w", err)
	}
	h.linkSwitch.finish(mid, linkSwitchEnded{op, step, st.manager, st.pairHash})
	if rollBack {
		where := ""
		if moved {
			where = " after the computer left its manager"
		}
		h.logf("[%s] link switch %s rolled back%s: %d credentials revoked", mid, op, where, detail["credentials_revoked"])
	}
	return refused
}

// revokeLinkSwitch revokes a specific pair or recovers an unrecorded hash while the entry is still a Link.
func (h *Hub) revokeLinkSwitch(ctx context.Context, mid, pairHash string) (int, error) {
	if h.store == nil {
		return 0, errors.New("no database")
	}
	if pairHash != "" {
		id, _, err := h.store.RevokeLinkPair(ctx, pairHash, mid)
		if err != nil || id == "" {
			return 0, err
		}
		h.revoked(id)
		return 1, nil
	}
	if mc := h.knownEntry(mid); mc == nil || mc.Kind != kindLink {
		return 0, nil // not on Persona Link: what it has of one is not this switch's
	}
	cr, _ := h.store.(credentialRevoker)
	if cr == nil {
		return 0, errors.New("this store cannot revoke a computer's credentials")
	}
	ids, err := cr.RevokeMachineCredentials(ctx, mid)
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		h.revoked(id)
	}
	return len(ids), nil
}

// linkSwitchRecord persists an audit step independently of the caller's lifetime.
func (h *Hub) linkSwitchRecord(ctx context.Context, c *busConn, mid, op, by, step string, more map[string]any) error {
	ts := h.trustStore()
	if ts == nil {
		return nil
	}
	detail := map[string]any{"operation": op, "step": step}
	if by != "" {
		detail["by"] = by
	}
	maps.Copy(detail, more)
	b, _ := json.Marshal(detail)
	return ts.AddMachineAudit(context.WithoutCancel(ctx), mid, "link_switch", "manager:"+c.managerID(), b)
}

// linkSwitchRoute is the apps' start of a switch (devicewire.Routes): a signed-in full device's only (deviceRoutesRelayed).
const linkSwitchRoute = "POST /api/v1/machines/{mid}/link-switch"

var errLinkSwitchInProgress = refuseAdd(http.StatusConflict, "link_switch_in_progress", i18n.Err("hub-link_switch.in_progress"))

// swapMachineKind compares and updates the keeper or disk entry before publishing the new kind.
func (h *Hub) swapMachineKind(ctx context.Context, mid, kind string, check func(MachineConfig) error) error {
	decoded := func(raw json.RawMessage) error {
		var mc MachineConfig
		if err := json.Unmarshal(raw, &mc); err != nil {
			return err
		}
		return check(mc)
	}
	if kept, err := h.editKeptMachineIf(ctx, mid, decoded, map[string]any{"kind": kind}); kept {
		if err == nil {
			h.broadcastMachines() // its manager replaces the machine; its next report shows it so
		}
		return err
	}
	// Serialize the disk edit with adds and renames.
	err := editHubJSON(h.cfg.dir, func(o *jsonObject) error {
		list, err := machineEntries(o)
		if err != nil {
			return err
		}
		for _, raw := range list {
			if machineEntryID(raw) == mid {
				if err := decoded(raw); err != nil {
					return err
				}
				return setMachineField(o, mid, "kind", kind)
			}
		}
		return errNoMachine
	})
	if err != nil {
		return err
	}
	h.kindLive(mid, kind)
	return nil
}

func (h *Hub) kindLive(mid, kind string) {
	h.editEntryLive(mid, func(mc *MachineConfig) { mc.Kind = kind })
	h.devicesConfigChanged()
	h.broadcastMachines() // and the mesh record
}

// adminLinkSwitchRoutes forwards the authenticated admin request to the machine's manager.
func (h *Hub) adminLinkSwitchRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/admin/machines/{mid}/link-switch", func(w http.ResponseWriter, r *http.Request) {
		mid := r.PathValue("mid")
		owner := h.machineOwner(mid)
		_ = h.waitDevicesFor(r.Context(), owner) // the hub just started: the manager is on its way (bounded), and its machines
		if h.localMachine(mid) == nil {
			writeErr(w, http.StatusNotFound, i18n.Err("devices-api.unknown_machine"))
			return
		}
		r = r.Clone(r.Context())
		r.URL.Path = "/api/v1/machines/" + mid + "/link-switch"
		r.URL.RawPath = "/api/v1/machines/" + url.PathEscape(mid) + "/link-switch"
		r.Header.Del("X-Persona-CSRF") // the admin session's own, not the manager's business
		h.forwardAdminHTTP(w, r, owner)
	})
}
