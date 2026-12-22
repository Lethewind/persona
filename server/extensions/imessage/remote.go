package imessage

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/imessage/reader"
)

const ID = reader.ID

// Remote reads one computer through the caller the host bound to it. Only
// contact-scoped reads are available through the Manager protocol.
type Remote struct {
	machineID string
	name      func() string
	call      func(context.Context, string, any, any) error

	mu       sync.Mutex
	status   wire.ConnectorStatus
	via      string
	poke     chan struct{}
	watchNow chan struct{}

	// location is the user's time zone, for the times the models read (the hub's userLocation).
	location func() *time.Location

	ai          atomic.Bool // "Hand to Persona" (persona.go)
	revocations atomic.Uint64
	inboxMu     sync.Mutex
	things      []wire.ConnectorInboxThing
	contexts    map[string]string // conversation + newest message → its last messages as text
	newest      time.Time         // the newest conversation Watch saw
}

func NewRemote(id, machine string, call func(context.Context, string, any, any) error) *Remote {
	c := &Remote{machineID: id, name: func() string { return machine }, call: call, poke: make(chan struct{}, 1),
		watchNow: make(chan struct{}, 1), contexts: map[string]string{},
		status: wire.ConnectorStatus{State: wire.ConnectorStateError, Error: "正在问 " + machine + "…"}}
	c.ai.Store(true)
	return c
}

func (c *Remote) SetZone(z func() *time.Location) { c.location = z }
func (c *Remote) ID() string                      { return ID }
func (c *Remote) Name() string                    { return contribution.Name }

func (c *Remote) Status(context.Context) wire.ConnectorStatus {
	st, _ := c.ReaderStatus()
	st.Via = st.Account + " 上的「信息」"
	return st
}

// ReaderStatus preserves the node launch method for the owner's settings page.
func (c *Remote) ReaderStatus() (wire.ConnectorStatus, string) {
	name := c.name()
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.status
	st.Account = name
	st.Guide = slices.Clone(c.status.Guide)
	return st, c.via
}

// Machine is the Mac it reads, as it was configured (an id, or hub.json's name).
func (c *Remote) Machine() string { return c.machineID }

// MachineOnline: the Mac just connected, so look again.
func (c *Remote) MachineOnline(id string) {
	if id == c.machineID {
		c.Refresh()
		c.wakeWatch()
	}
}

// Refresh checks again soon (a read just failed for want of permission, or it may have been granted).
func (c *Remote) Refresh() {
	select {
	case c.poke <- struct{}{}:
	default:
	}
}

// How often Run checks: when all is well, and when it is not.
const (
	checkOK    = 5 * time.Minute
	checkRetry = time.Minute
)

// Run checks the Mac now and then until ctx ends.
func (c *Remote) Run(ctx context.Context) {
	for {
		c.Check(ctx)
		wait := checkOK
		if c.Status(ctx).State != wire.ConnectorStateOk {
			wait = checkRetry
		}
		select {
		case <-ctx.Done():
			return
		case <-c.poke:
		case <-time.After(wait):
		}
	}
}

// Check asks the Mac whether its Messages can be read, and keeps the answer for Status and Detail.
func (c *Remote) Check(ctx context.Context) {
	var list struct {
		Connectors []struct {
			ID string `json:"id"`
			reader.Status
		} `json:"connectors"`
	}
	err := c.call(ctx, "connector.list", map[string]any{}, &list)
	// Resolve the display name outside the lock. In a package it comes from the host.
	name := c.name()
	c.mu.Lock()
	defer c.mu.Unlock()
	wasOK := c.status.State == wire.ConnectorStateOk
	c.status.Guide, c.via = nil, ""
	if err != nil {
		c.status.State, c.status.Error = wire.ConnectorStateError, c.Explain(err)
		return
	}
	for _, l := range list.Connectors {
		if l.ID == ID {
			c.status = wire.ConnectorStatus{State: string(l.State), Error: string(l.Error), LastSync: c.status.LastSync}
			if l.State == wire.ConnectorStateOk {
				c.status.LastSync = time.Now().UTC()
			}
			c.status.Guide, c.via = l.Guide, l.Via
			if l.State == wire.ConnectorStateOk && !wasOK {
				c.wakeWatch()
			}
			return
		}
	}
	c.status = wire.ConnectorStatus{State: wire.ConnectorStateNotConfigured, Error: name + " 不是 Mac，或者上面没有「信息」的数据"}
}

func (c *Remote) Explain(err error) string {
	var failure *ext.Error
	if errors.As(err, &failure) {
		switch failure.Code {
		case "offline":
			return c.name() + " 不在线"
		case "node_too_old":
			return c.name() + " 上的 Persona 太旧，更新后才能读「信息」"
		case "no_permission":
			return "macOS 不让 Persona 读 " + c.name() + " 上的「信息」：要给它「完全磁盘访问权限」"
		case "no_chat":
			return "没有这个会话"
		}
	}
	return "读不了 " + c.name() + " 上的「信息」：" + err.Error()
}

func (c *Remote) readForPersona(ctx context.Context, method string, params map[string]any, out any) error {
	generation := c.revocations.Load()
	if !c.AI() {
		return ErrNotHanded
	}
	params["id"], params["keep"] = ID, reader.KeepContacts
	err := c.call(ctx, method, params, out)
	var failure *ext.Error
	if errors.As(err, &failure) {
		switch failure.Code {
		case "not_handed":
			return ErrNotHanded
		case "no_permission", "node_too_old", "offline":
			c.Refresh()
		}
	}
	if !c.handedSince(generation) {
		return ErrNotHanded
	}
	return err
}
