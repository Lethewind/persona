package httpauth

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// MachineDeps are the machine-page operations the deeply Hub-coupled machine cluster needs. The root adapter binds
// each to the existing *Hub method. The exported alias keeps the application package at zero app-exported-record.
type MachineDeps = machineDeps

type machineDeps struct {
	// Raw lists and lookups. DiskMachines returns the on-disk machine entries and whether hub.json was read (an
	// empty-but-present machines list still means "every live machine is pending_remove").
	DiskMachines func() (entries []MachineEntry, present bool)
	MachineList  func() []proto.Machine
	LocalMachine func(string) *MachineDetail
	KnownEntries func() []MachineEntry
	KnownEntry   func(string) *MachineEntry
	MachineByID  func(string) *MachineDetail
	KeptBy       func(string) string

	// Page projections.
	LinkPairable   func() bool
	PendingRestart func(i18n.Lang) RestartView
	RequestLang    func(*http.Request) i18n.Lang

	// Mutations / actions.
	AddOwnedLocalMachine func(context.Context, *MachineConfigView, string, json.RawMessage) error
	AddSSHMachine        func(context.Context, *MachineConfigView, string) (string, error)
	AddMachine           func(context.Context, *MachineConfigView, string) error
	RenameMachine        func(context.Context, string, string, string, string) (string, error)
	ServeRemove          func(http.ResponseWriter, *http.Request, string, string)
	TestSSH              func(http.ResponseWriter, *http.Request, string)
	PairConnector        func(context.Context, string, string, string, string) (string, string, error)
	NewPairCode          func(context.Context, string) (PairInfo, error)
	EditKept             func(context.Context, string, map[string]any) (bool, error)
	KeeperErr            func(error) (int, string)
	RefuseAdd            func(status int, code string, err error) error
	WriteAddErr          func(http.ResponseWriter, error)
	MachineAudit         func(context.Context, string, string, string, json.RawMessage)
	Reconnect            func(id string)
	IsMachineRevoked     func(wireids.MachineID, devicewire.NodeUID) bool

	// Member hub refusal (devices page).
	MemberRefuses func(http.ResponseWriter) bool
	IsMember      func() bool
	CenterID      func() string
	HubNameOf     func(string) string
	ShortID       func(string) string

	// Device revocation fan-out.
	Revoked         func(string)
	SendRevocations func([]string)
	NewlyReachable  func(old, v any) []string
	MeshView        func() any
}

// MachineDetail is the live *Machine projection the machine page needs (the root converts its unexported fields).
type MachineDetail = machineDetail

type machineDetail struct {
	Address string
	Proxy   string
	Derived bool
	Paths   []devicewire.PathInfo
}
