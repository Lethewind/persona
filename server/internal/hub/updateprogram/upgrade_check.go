package updateprogram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/proto"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// UpgradeCheckLimit bounds the candidate `upgrade check` and the standalone inspection.
const UpgradeCheckLimit = 15 * time.Second

// verdict is the one-line machine verdict of an upgrade readiness inspection. It is unexported; Verdict is its
// exported alias so the root and tests keep the same name without a new exported-field record.
type verdict struct{ Code string }

// Upgrade verdict codes.
var (
	DirectStart       = Verdict{"direct_start"}
	ControlledUpdate  = Verdict{"requires_controlled_update"}
	IncompatibleStart = Verdict{"incompatible"}
	BlockedRecovery   = Verdict{"recovery_blocked"}
	UnknownStart      = Verdict{"unknown"}
	// ClientCompatWarning is the advisory gate for registered apps older than this build's floors: it blocks a default
	// direct start but the operator can override with --allow-client-incompat.
	ClientCompatWarning = Verdict{"client_compat_warning"}
)

// upgradeInspection is the full readiness result: the machine verdict, the localized blocking reason and the
// incompatible-client inventory when the database gates pass.
type upgradeInspection struct {
	Verdict Verdict
	Reason  error
	Clients *installupgrade.ClientPreflight
}

// CheckUpgrade reports whether this executable can start against the installation's current databases. It reads the
// journal, configuration and ledgers without using any startup or installer entry point. allowClientIncompat is the
// explicit operator override for the client-version warning; the device list is still printed. checkConfig decodes
// hub.json as the hub's own start does (the package sees only the fields it needs): a hub.json that start refuses is
// unknown.
func CheckUpgrade(ctx context.Context, out io.Writer, allowClientIncompat bool, checkConfig func([]byte) error) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, UpgradeCheckLimit)
	defer cancel()
	inspection := inspectUpgradeDetail(ctx, identity.HomeDir(), installupgrade.PublishedHubPolicy, db.CurrentCompatibility, checkConfig)
	lang := i18n.Terminal()
	if inspection.Clients.Blocking() {
		if allowClientIncompat {
			fmt.Fprintln(out, DirectStart.Code)
			fmt.Fprint(out, inspection.Clients.Render(lang))
			return true, nil
		}
		fmt.Fprintln(out, ClientCompatWarning.Code)
		fmt.Fprint(out, inspection.Clients.Render(lang))
		return false, nil
	}
	line := inspection.Verdict.Code
	if inspection.Reason != nil {
		line += ": " + i18n.Localize(inspection.Reason, lang)
	}
	_, err := fmt.Fprintln(out, line)
	return inspection.Verdict == DirectStart, err
}

// InspectUpgrade runs the readiness inspection with the published policy declaration and compatibility window.
func InspectUpgrade(ctx context.Context, home string, declaration func() (json.RawMessage, error),
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy, checkConfig func([]byte) error) (Verdict, error) {
	result := inspectUpgradeDetail(ctx, home, declaration, compatibility, checkConfig)
	return result.Verdict, result.Reason
}

// InspectUpgradeWithContract runs the readiness inspection with an injected migration-contract check.
func InspectUpgradeWithContract(ctx context.Context, home string, declaration func() (json.RawMessage, error),
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy,
	contractCheck func(db.Sets) ([]db.MigrationContractViolation, error), checkConfig func([]byte) error) (Verdict, error) {
	result := inspectUpgradeWithContractDetail(ctx, home, declaration, compatibility, contractCheck, checkConfig)
	return result.Verdict, result.Reason
}

// inspectUpgradeDetail runs the readiness inspection and retains the client inventory for the CLI renderer.
func inspectUpgradeDetail(ctx context.Context, home string, declaration func() (json.RawMessage, error),
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy, checkConfig func([]byte) error) upgradeInspection {
	return inspectUpgradeWithContractDetail(ctx, home, declaration, compatibility, db.CheckEmbeddedMigrations, checkConfig)
}

func inspectUpgradeWithContractDetail(ctx context.Context, home string, declaration func() (json.RawMessage, error),
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy,
	contractCheck func(db.Sets) ([]db.MigrationContractViolation, error), checkConfig func([]byte) error) upgradeInspection {
	fail := func(v Verdict, err error) upgradeInspection { return upgradeInspection{Verdict: v, Reason: err} }
	if path := UnfinishedInstall(filepath.Join(home, "update")); path != "" {
		return fail(BlockedRecovery, i18n.Err("upgrade-recovery.check_journal", i18n.Args{"path": path}))
	}
	if contractCheck == nil {
		contractCheck = db.CheckEmbeddedMigrations
	}
	violations, err := contractCheck(db.AllSets)
	if err != nil {
		return fail(UnknownStart, i18n.Err("upgrade-recovery.check_declaration"))
	}
	if len(violations) != 0 {
		v := violations[0]
		return fail(IncompatibleStart, i18n.Err("upgrade-recovery.check_contract_ddl", i18n.Args{
			"migration": v.Part + "/" + v.Migration, "rule": v.Rule,
		}))
	}
	var cfg ConfigFile
	raw, err := managerconf.ReadFile(filepath.Join(home, "hub.json"))
	if err != nil || raw != nil && (json.Unmarshal(raw, &cfg) != nil || checkConfig != nil && checkConfig(raw) != nil) {
		return fail(UnknownStart, i18n.Err("upgrade-recovery.check_config"))
	}
	cfg.dir = home
	cfg.ApplyEnv()
	if cfg.DatabaseURL == "" {
		if cfg.Token != "" {
			return fail(UnknownStart, i18n.Err("upgrade-recovery.check_database_address"))
		}
		// A first install has no database to inspect. Provisioning remains the caller's responsibility.
		return fail(DirectStart, nil)
	}
	rules, err := declaration()
	if err != nil {
		return fail(UnknownStart, i18n.Err("upgrade-recovery.check_declaration"))
	}
	policy, err := installupgrade.ParseHubPolicy(rules)
	if err != nil {
		return fail(UnknownStart, i18n.Err("upgrade-recovery.check_declaration"))
	}
	// The candidate is this binary: apply its built-in floors on top of the published declaration, matching the
	// online preflight's WithClientFloors(protocol manifest) projection.
	policy = policy.WithClientFloors(proto.MinAppBuild, proto.MinClientProtocol)
	hub, err := db.Attach(ctx, cfg.DatabaseURL, db.HubSet)
	if err != nil {
		return fail(UnknownStart, i18n.Err("upgrade-recovery.check_hub_database"))
	}
	defer hub.Close()
	databases, err := InspectHubDatabases(ctx, cfg.DatabaseConfig(), hub, policy)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrMigrationPrerequisite):
			return fail(IncompatibleStart, i18n.Err("upgrade-recovery.check_predecessor"))
		case errors.Is(err, ErrReadManagerDatabase):
			return fail(UnknownStart, i18n.Err("upgrade-recovery.check_manager_database"))
		default:
			return fail(UnknownStart, i18n.Err("upgrade-recovery.check_hub_database"))
		}
	}
	for _, active := range databases.StartupTracks() {
		err := installupgrade.HubMigrationRegistry().CheckStartup(compatibility(active.Track()), policy, active.Generation(), active.Ledger())
		switch {
		case errors.Is(err, db.ErrMigrationPrerequisite):
			return fail(IncompatibleStart, i18n.Err("upgrade-recovery.check_predecessor"))
		case errors.Is(err, db.ErrUnsupportedGeneration):
			return fail(IncompatibleStart, i18n.Err("upgrade-recovery.check_write_window", i18n.Args{
				"track": active.Track().String(), "generation": active.Generation(),
			}))
		case err != nil:
			return fail(UnknownStart, i18n.Err("upgrade-recovery.check_declaration"))
		}
	}
	if !databases.Plan().Empty() {
		return fail(ControlledUpdate, i18n.Err("upgrade-recovery.check_controlled"))
	}
	// All database and migration gates pass. Read the persisted client inventory from the same open read-only handle
	// before declaring a direct start; a corrupt inventory fails closed rather than silently allowing an old client.
	clients, err := installupgrade.CollectClientPreflight(ctx, hub, policy, proto.Protocol, time.Now())
	if err != nil {
		return fail(UnknownStart, i18n.Err("upgrade-recovery.check_client_inventory"))
	}
	return upgradeInspection{Verdict: DirectStart, Clients: clients}
}

// ConfigFile is the hub.json subset the standalone upgrade inspection reads. Its fields stay unexported except the
// JSON-driven ones mirroring the root Config tags the inspection needs; the inspection only reads token, database
// URL and the assistant profile plus applies environment overrides.
type configFile struct {
	Token       string          `json:"token"`
	DatabaseURL string          `json:"database_url"`
	Assistant   AssistantConfig `json:"assistant"`
	dir         string
}

// AssistantConfig mirrors the assistant profile fields the database attachment decision reads.
type assistantConfig struct {
	External bool   `json:"external,omitempty"`
	Mode     string `json:"mode,omitempty"`
}

// StartsBuiltin reports whether the Hub starts the built-in manager itself.
func (a assistantConfig) StartsBuiltin() bool {
	return !a.External && (a.Mode == "" || a.Mode == "child")
}

// ServiceBound reports whether the built-in manager is a service bound with a one-time code.
func (a assistantConfig) ServiceBound() bool {
	return !a.External && a.Mode == "service"
}

// ApplyEnv applies the database/public/listen/node-package environment overrides.
func (c *configFile) ApplyEnv() {
	if v := identity.Getenv("PERSONA_DATABASE_URL"); v != "" {
		c.DatabaseURL = v
	}
}

// DatabaseConfig projects the file config into the database-inspection port.
func (c *configFile) DatabaseConfig() *DatabaseConfig {
	return &DatabaseConfig{
		Dir:                    c.dir,
		DatabaseURL:            c.DatabaseURL,
		AssistantExternal:      c.Assistant.External,
		AssistantStartsBuiltin: c.Assistant.StartsBuiltin(),
		AssistantServiceBound:  c.Assistant.ServiceBound(),
	}
}

// Exported aliases for the verdict and the hub.json subset the standalone check reads.
type (
	Verdict         = verdict
	ConfigFile      = configFile
	AssistantConfig = assistantConfig
)
