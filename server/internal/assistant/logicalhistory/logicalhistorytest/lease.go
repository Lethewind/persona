// Package logicalhistorytest is logicalhistory's values for tests in other packages: a held execution lease taken
// through AcquireLogicalLease against a store that grants it, so no production code can build one.
//
//persona:layer testkit
package logicalhistorytest

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/db"
	"testing"
	"time"
)

// HeldLease is a live lease at epoch, as the store grants one, released when the test ends.
func HeldLease(t testing.TB, ctx context.Context, epoch int64) *logicalhistory.HeldLease {
	t.Helper()
	h, _, err := logicalhistory.New(nil, logicalhistory.WithDeviceServices(port{})).AcquireLogicalLease(ctx, grant{}, "server", "test-lease", epoch, db.LeaseSend, "test", "", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Release)
	return h
}

// port names the manager the lease is held by; nothing else of the device port is reached.
type port struct{ logicalhistory.DeviceServices }

func (port) Epoch() string { return "" }

// grant grants, renews and releases every lease; nothing else of the store is reached.
type grant struct {
	logicalhistory.LogicalConversationStore
}

func (grant) AcquireConversationLease(_ context.Context, r db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	return &db.ConversationLease{Epoch: r.Epoch}, &db.LogicalConversation{MachineID: r.Machine, SessionID: r.Session}, nil
}

func (grant) RenewConversationLease(context.Context, *db.ConversationLease, time.Duration) (time.Time, error) {
	return time.Now(), nil
}

func (grant) ReleaseConversationLease(context.Context, *db.ConversationLease) error { return nil }
