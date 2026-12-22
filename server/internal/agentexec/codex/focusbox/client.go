// Package focusbox implements a bound Windows Desktop private outbox.
// The node supplies session policy and the trusted Desktop transport.
//
//persona:layer library
package focusbox

import (
	"context"
	"io"
)

type Call func(context.Context, string, any, any) error
type Client struct {
	verifiedCLI           func() string
	paused                func(context.Context) bool
	session, home, thread string
	known                 bool
	eligible              func() bool
	tainted               func() bool
	open                  func(context.Context, string) (Call, func(), error)
	historyDB             func(string) string
	read                  func(context.Context, string, io.Reader, any, ...string) error
}

// NewClient binds policy to the resolved session. Evaluate permission and taint
// lazily, after checking whether a chat actually belongs to a private outbox.
func NewClient(session, home, thread string, known bool, eligible, tainted func() bool) Client {
	return Client{session: session, home: home, thread: thread, known: known, eligible: eligible, tainted: tainted}
}

func (c Client) WithHistory(path func(string) string, read func(context.Context, string, io.Reader, any, ...string) error) Client {
	c.historyDB, c.read = path, read
	return c
}

func (c Client) WithQueue(cli func() string, paused func(context.Context) bool, open func(context.Context, string) (Call, func(), error)) Client {
	c.verifiedCLI, c.paused, c.open = cli, paused, open
	return c
}
