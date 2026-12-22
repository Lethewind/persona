package nodekit

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// SwitchAdmission orders a planned handover against new work. A read does
// not inhibit work. Only after every node has answered does the Hub redeem
// each single-use proof, briefly deferring new turns on that connection.
type SwitchAdmission struct {
	mu                    sync.Mutex
	probe                 sync.Mutex
	generation            uint64
	active                int
	proof                 string
	validUntil, heldUntil time.Time
}

func (a *SwitchAdmission) Enter() (func(), error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if time.Now().Before(a.heldUntil) {
		return nil, &rpc.Error{Code: nodeproto.CodeRestarting, Message: nodeproto.CodeRestarting}
	}
	a.proof = ""
	a.generation++
	a.active++
	return func() { a.mu.Lock(); a.active--; a.mu.Unlock() }, nil
}

func (a *SwitchAdmission) inspect(ctx context.Context, check func(context.Context) bool) string {
	if !a.probe.TryLock() {
		return ""
	}
	defer a.probe.Unlock()
	a.mu.Lock()
	gen := a.generation
	a.proof = ""
	ok := a.active == 0 && !time.Now().Before(a.heldUntil)
	a.mu.Unlock()
	if !ok || ctx.Err() != nil || !check(ctx) {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil || gen != a.generation || a.active != 0 || time.Now().Before(a.heldUntil) {
		return ""
	}
	a.proof = rand.Text()
	a.validUntil = time.Now().Add(4 * time.Second)
	return a.proof
}

// confirm seals admission before the second native read. Work started
// outside Persona can bypass enter, so the first reading alone never suffices.
func (a *SwitchAdmission) confirm(ctx context.Context, proof string, check func(context.Context) bool) bool {
	if !a.probe.TryLock() {
		return false
	}
	defer a.probe.Unlock()
	a.mu.Lock()
	now := time.Now()
	if ctx.Err() != nil || proof == "" || a.proof != proof || !now.Before(a.validUntil) || now.Before(a.heldUntil) || a.active != 0 {
		a.mu.Unlock()
		return false
	}
	a.proof = ""
	// Longer than Edge's five-second decision budget. Expiry is local, so
	// neither a lost caller nor a failed peer can leave admission disabled.
	a.heldUntil = now.Add(6 * time.Second)
	a.mu.Unlock()
	quiet := check(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	if !quiet || ctx.Err() != nil || !time.Now().Before(a.heldUntil) {
		a.heldUntil = time.Time{}
		return false
	}
	return true
}

func (a *SwitchAdmission) Check(ctx context.Context, params json.RawMessage, uid string, verify func(context.Context) bool) (any, error) {
	var p struct {
		Machine string `json:"machine_uid"`
		Confirm string `json:"confirm"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.Machine == "" || p.Machine != uid {
		return nil, errors.New("idle check: node identity unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if p.Confirm != "" {
		ok := a.confirm(ctx, p.Confirm, verify)
		return map[string]bool{"held": ok}, nil
	}
	return map[string]string{"proof": a.inspect(ctx, verify)}, nil
}

// TerminalBlocksSwitch checks the host observation before the display merge.
// A new pane can already be working while it waits for a session binding.
func TerminalBlocksSwitch(a host.Agent) bool {
	quiet := func(status string) bool {
		return status == proto.StatusIdle || status == proto.StatusDone || status == proto.StatusOffline
	}
	if a.Agent == "" || a.PaneID == "" || a.RestoreFailed || a.Attention != "" || !quiet(a.AgentStatus) ||
		(a.TurnStatus != "" && !quiet(a.TurnStatus)) {
		return true
	}
	p := a.OSC7501
	return p != nil && p.State != dialogwire.OSC7501Idle && p.State != dialogwire.OSC7501Done
}
