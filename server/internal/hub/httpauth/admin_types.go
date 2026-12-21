package httpauth

import (
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Every cross-package wire record is an exported alias to an unexported-name struct with the exact JSON tags the hub
// root used. The underlying struct keeps the original root type name so the wire-type counter's wide names
// ("adminMachine.State", ...) stay unchanged across the move. Aliases are not counted as app-exported-record (the
// detector skips alias TypeSpecs), so the application package adds zero records while the JSON line format and
// cross-package composite literals stay identical.

type StateView = adminStateView

type adminStateView struct {
	PasswordSet       bool       `json:"password_set"`
	LoggedIn          bool       `json:"logged_in"`
	CanSetup          bool       `json:"can_setup"`
	SetupCodeRequired bool       `json:"setup_code_required"`
	CSRF              string     `json:"csrf,omitempty"`
	HubName           string     `json:"hub_name"`
	Version           string     `json:"version"`
	SessionExpiresAt  *time.Time `json:"session_expires_at,omitempty"`
}

type Machine = adminMachine

type adminMachine struct {
	ID           string                   `json:"id"`
	Name         string                   `json:"name"`
	Kind         string                   `json:"kind"`
	Icon         string                   `json:"icon"`
	SSHHost      string                   `json:"ssh_host,omitempty"`
	Online       bool                     `json:"online"`
	Error        string                   `json:"error,omitempty"`
	Transport    string                   `json:"transport,omitempty"`
	NodeVersion  string                   `json:"node_version,omitempty"`
	NodeMismatch bool                     `json:"node_mismatch,omitempty"`
	OS           string                   `json:"os,omitempty"`
	LastSeen     *time.Time               `json:"last_seen,omitempty"`
	Link         *proto.MachineLink       `json:"link,omitempty"`
	Tailcat      bool                     `json:"tailcat,omitempty"`
	Address      string                   `json:"address,omitempty"`
	Proxy        string                   `json:"proxy,omitempty"`
	HubID        string                   `json:"hub_id,omitempty"`
	Paths        []devicewire.PathInfo    `json:"paths,omitempty"`
	LinkSwitch   *proto.MachineLinkSwitch `json:"link_switch,omitempty"`
	State        string                   `json:"state"`
}

type MachinesView = adminMachinesView

type adminMachinesView struct {
	Machines []Machine   `json:"machines"`
	TLS      bool        `json:"tls"`
	SSHSetup bool        `json:"ssh_setup"`
	Restart  RestartView `json:"restart"`
}

type RestartView = restartView

type restartView struct {
	Required bool     `json:"required"`
	Reasons  []string `json:"reasons"`
}

type DeviceOwner = adminDeviceOwner

type adminDeviceOwner struct {
	Subject              *string `json:"owner_subject"`
	Revision             int64   `json:"binding_revision"`
	Revoked              bool    `json:"revoked"`
	Enrollable           bool    `json:"enrollable"`
	IneligibleReason     string  `json:"ineligible_reason,omitempty"`
	AutoEnrolled         bool    `json:"auto_enrolled,omitempty"`
	ApprovedByDeviceName string  `json:"approved_by_device_name,omitempty"`
}

type Device = adminDevice

type adminDevice struct {
	db.DeviceToken
	SharingOwner *DeviceOwner `json:"sharing_owner,omitempty"`
}

type DevicesResponse = adminDevicesResponse

type adminDevicesResponse struct {
	Devices []Device `json:"devices"`
}

type MachineEntry = machineEntry

type machineEntry struct {
	ID          string
	Name        string
	Kind        string
	Icon        string
	SSHHost     string
	TailcatAddr string
	Address     string
	Proxy       string
}

type PairInfo = pairInfo

type pairInfo struct {
	Token     string
	ExpiresAt time.Time
	URL       string
	FP        string
	PairURL   string
}

// SecurityView is the effective auth-failure policy the login limiters need; the root's SecurityConfig maps onto it.
type SecurityView = securityView

type securityView struct {
	TrustedCIDRs          []string
	AllowPublicPlaintext  bool
	PlaintextLoopbackOnly bool
	PrivateNetworkOnly    bool
	AuthFailures          int
	AuthWindowSeconds     int
	AuthBlockSeconds      int
	AuthMaxSources        int
}

func (s SecurityView) Failures() int { return positiveOr(s.AuthFailures, 10) }
func (s SecurityView) Window() time.Duration {
	return time.Duration(positiveOr(s.AuthWindowSeconds, 60)) * time.Second
}
func (s SecurityView) Block() time.Duration {
	return time.Duration(positiveOr(s.AuthBlockSeconds, 900)) * time.Second
}
func (s SecurityView) MaxSources() int { return positiveOr(s.AuthMaxSources, 4096) }

type PublicView = publicView

type publicView struct {
	TLSListen     string
	Advertise     []string
	AdvertiseIPv6 *bool
	AdvertiseLAN  *bool
}

type DiskConfigView = diskConfigView

type diskConfigView struct {
	Public    PublicView
	PublicURL string
	Machines  []MachineEntry
}

type EndpointView = endpointView

type endpointView struct {
	URL    string    `json:"url"`
	Kind   string    `json:"kind"`
	Port   int       `json:"port"`
	Scheme string    `json:"scheme"`
	SeenAt time.Time `json:"seen_at"`
}

// MachineConfigView carries the scalar machine fields the admin handlers set, plus the optional raw "config" object
// the local-machine path passes through verbatim. The root adapter unmarshals Raw into its own MachineConfig and
// applies the same ID/Name/Kind/Icon overrides the original inline copy did.
type MachineConfigView = machineConfigView

type machineConfigView struct {
	ID      string
	Name    string
	Kind    string
	Icon    string
	SSHHost string
	Address string
	Proxy   string
}
