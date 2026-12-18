package remotedriver

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/wireids"
)

// RPC method names. The session.* names are the established runtime.sock
// protocol; the driver.* names are the optional W7 SPI namespace (design
// §3.3). A peer that lacks a driver.* method answers unsupported.
const (
	methodStart      = "session.start"
	methodSend       = "session.send"
	methodInterrupt  = "session.interrupt"
	methodStop       = "session.close"
	methodInvoke     = "driver.invoke"
	methodUsage      = "driver.usage"
	methodCheckpoint = "driver.checkpoint"
	methodRestore    = "driver.restore"

	// eventSessions is the runtime→node snapshot event name. It is never sent
	// as a request; Discover serves the cache fed from this event.
	eventSessions = "runtime.sessions"
)

// Driver implements the agentexec capability interfaces by translating each
// call to one typed JSON-RPC request over a single Conn. One Driver is bound to
// one hello'd connection; the W7-2c registry owns its lifetime.
type Driver struct {
	conn Conn
	caps Capabilities

	// sessions is the last runtime.sessions snapshot the node fed in. That
	// name is a runtime→node event, never a request, so Discover reads this
	// cache instead of sending an RPC.
	mu       sync.RWMutex
	sessions []proto.Session
}

// New builds a Driver for conn with the capabilities advertised by hello.
func New(conn Conn, caps Capabilities) *Driver {
	return &Driver{conn: conn, caps: caps}
}

// Capabilities returns the gated capability set this Driver advertises.
func (d *Driver) Capabilities() Capabilities { return d.caps }

// Info returns the underlying connection metadata.
func (d *Driver) Info() Info { return d.conn.Info() }

// ObserveSessions applies one runtime.sessions event snapshot. The node's
// event path calls this for the connection so Discover serves the same cached
// inventory the host registry holds.
func (d *Driver) ObserveSessions(sessions []proto.Session) {
	d.mu.Lock()
	d.sessions = slices.Clone(sessions)
	d.mu.Unlock()
}

// Compile-time proof that Driver is the full isomorphic capability set.
var (
	_ agentexec.Starter      = (*Driver)(nil)
	_ agentexec.Sender       = (*Driver)(nil)
	_ agentexec.Interrupter  = (*Driver)(nil)
	_ agentexec.Stopper      = (*Driver)(nil)
	_ agentexec.ModelInvoker = (*Driver)(nil)
	_ agentexec.Discoverer   = (*Driver)(nil)
	_ agentexec.UsageReader  = (*Driver)(nil)
	_ agentexec.Checkpointer = (*Driver)(nil)
	_ agentexec.Restorer     = (*Driver)(nil)
)

// bindingFromSession projects a session.start reply row onto the Binding the
// capability contract carries. The adapter key comes from the plan that opened
// the session; the wire row supplies the id and launcher.
func bindingFromSession(s proto.Session, plan agentexec.LaunchPlan) agentexec.Binding {
	launcher := s.Launcher
	if launcher == "" {
		launcher = plan.Launcher.Name
	}
	return agentexec.Binding{
		SessionID: wireids.SessionID(s.SessionID),
		Launcher:  launcher,
		Adapter:   plan.Adapter,
	}
}

// Start implements agentexec.Starter.
func (d *Driver) Start(ctx context.Context, plan agentexec.LaunchPlan, p agentexec.StartParams) (agentexec.Binding, error) {
	var out sessionStartResultWire
	wire := startWire{
		CWD:         p.Dir,
		Prompt:      p.Initial.Text,
		Launcher:    plan.Launcher.Name,
		Model:       firstNonEmpty(p.Execution.Model, plan.Launcher.Model),
		Effort:      p.Execution.Effort,
		SessionID:   string(p.SessionID),
		AgentType:   plan.Launcher.Agent,
		ClientMsgID: string(p.Initial.ClientMsgID),
		Images:      p.Initial.Images,
		Resume:      string(plan.Previous.SessionID),
	}
	if err := d.call(ctx, CapStart, methodStart, wire, &out); err != nil {
		return agentexec.Binding{}, err
	}
	return bindingFromSession(out.Session, plan), nil
}

// Send implements agentexec.Sender.
func (d *Driver) Send(ctx context.Context, b agentexec.Binding, delivery agentexec.Delivery) (proto.MessageSendStatus, error) {
	var out sendResultWire
	wire := sendWire{
		SessionID:   string(b.SessionID),
		Text:        delivery.Text,
		Images:      delivery.Images,
		ClientMsgID: string(delivery.ClientMsgID),
	}
	if err := d.call(ctx, CapSend, methodSend, wire, &out); err != nil {
		return "", err
	}
	// A missing ok is a successful answer (older/simpler runtimes reply
	// {queued:true} or another ok-less success object); only an explicit
	// ok:false rejects the send.
	if out.OK != nil && !*out.OK {
		return proto.MessageSendFailed, newCallError(methodSend, fmt.Errorf("runtime rejected session.send"))
	}
	if out.Queued {
		return proto.MessageSendProcessing, nil
	}
	return proto.MessageSendDelivered, nil
}

// Interrupt implements agentexec.Interrupter.
func (d *Driver) Interrupt(ctx context.Context, b agentexec.Binding) error {
	return d.call(ctx, CapInterrupt, methodInterrupt, sessionIDWire{SessionID: string(b.SessionID)}, &struct{}{})
}

// Stop implements agentexec.Stopper.
func (d *Driver) Stop(ctx context.Context, b agentexec.Binding) error {
	return d.call(ctx, CapStop, methodStop, sessionIDWire{SessionID: string(b.SessionID)}, &struct{}{})
}

// Invoke implements agentexec.ModelInvoker. The node-side ModelRunHost and
// timeout are local execution concerns and are not sent: the remote runtime
// performs the isolated invocation under its own deadline.
func (d *Driver) Invoke(ctx context.Context, req agentexec.ModelInvokeRequest) (proto.ModelRunAnswer, error) {
	var out invokeResultWire
	wire := invokeWire{
		Model:     req.Params.Model,
		Prompt:    req.Params.Prompt,
		System:    req.Params.System,
		Effort:    req.Params.Effort,
		TimeoutMS: req.Params.TimeoutMS,
	}
	if err := d.call(ctx, CapModelInvoke, methodInvoke, wire, &out); err != nil {
		return proto.ModelRunAnswer{}, err
	}
	if !out.OK {
		return proto.ModelRunAnswer{}, newCallError(methodInvoke, fmt.Errorf("driver.invoke failed (%s): %s", out.Code, out.Error))
	}
	return proto.ModelRunAnswer{Text: out.Text, Model: out.Model}, nil
}

// Discover implements agentexec.Discoverer from the event-fed session cache.
// runtime.sessions is a runtime→node event, not a request, so no RPC is sent.
func (d *Driver) Discover(ctx context.Context) ([]proto.Session, error) {
	if !d.caps.Has(CapDiscover) {
		return nil, newUnsupported(CapDiscover, eventSessions)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return slices.Clone(d.sessions), nil
}

// ReadUsage implements agentexec.UsageReader.
func (d *Driver) ReadUsage(ctx context.Context, launcher proto.Launcher) ([]proto.UsageNodeAccount, error) {
	var out usageResultWire
	if err := d.call(ctx, CapUsage, methodUsage, usageWire{Launcher: launcher}, &out); err != nil {
		return nil, err
	}
	return out.Accounts, nil
}

// Checkpoint implements agentexec.Checkpointer.
func (d *Driver) Checkpoint(ctx context.Context, b agentexec.Binding) (sessionhost.Hosted, error) {
	var out checkpointResultWire
	if err := d.call(ctx, CapCheckpoint, methodCheckpoint, sessionIDWire{SessionID: string(b.SessionID)}, &out); err != nil {
		return sessionhost.Hosted{}, err
	}
	return out.Hosted, nil
}

// Restore implements agentexec.Restorer.
func (d *Driver) Restore(ctx context.Context, hosted sessionhost.Hosted) (agentexec.Binding, error) {
	var out sessionStartResultWire
	if err := d.call(ctx, CapRestore, methodRestore, restoreWire{Hosted: hosted}, &out); err != nil {
		return agentexec.Binding{}, err
	}
	return bindingFromSession(out.Session, agentexec.LaunchPlan{}), nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// call enforces the capability gate, races the transport against conn close
// and ctx cancellation so a dead peer can never hang the Driver, and classifies
// the resulting error into the typed family.
func (d *Driver) call(ctx context.Context, capName, method string, params, out any) error {
	if !d.caps.Has(capName) {
		return newUnsupported(capName, method)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ch := make(chan error, 1)
	go func() { ch <- d.conn.Call(ctx, method, params, out) }()
	select {
	case err := <-ch:
		return classify(method, err)
	case <-d.conn.Done():
		return newAway(method, nil)
	case <-ctx.Done():
		return ctx.Err()
	}
}
