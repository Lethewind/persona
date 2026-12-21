package upgrade

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ClientAppsSetting is the Hub setting that holds the last client_hello inventory (hub.client_apps). It is the same
// key the running Hub writes; the source-deploy read-only check reads it without loading the Hub.
const ClientAppsSetting = "hub.client_apps"

// ClientAppsMaxAge is how long a stored client report stays relevant. It mirrors the Hub's 180-day pruning
// (hub.clientAppsMaxAge); the read-only check applies the same cutoff in memory and never rewrites the setting.
const ClientAppsMaxAge = 180 * 24 * time.Hour

// ClientStore is the read surface ClientPreflight needs from the open Hub database handle. *db.DB satisfies it.
type ClientStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	DeviceTokens(ctx context.Context) ([]db.DeviceToken, error)
}

// clientFinding is one registered client whose last report this candidate build refuses. It stays package-private:
// callers read the verdict through Blocking and Render rather than the per-device fields.
type clientFinding struct {
	name           string
	platform       string
	version        string
	build          string
	clientProtocol int
	lastSeen       time.Time
	reason         ClientCompatibility
}

// ClientPreflight is the incompatible-client inventory for a source-deploy upgrade check.
type ClientPreflight struct {
	findings []clientFinding
}

// Blocking reports whether at least one client must be updated before the candidate can start.
func (p *ClientPreflight) Blocking() bool { return p != nil && len(p.findings) > 0 }

// CollectClientPreflight reads the persisted client inventory and registered device names from the open Hub database,
// applies the same expiry/revocation/registration filter as the online preflight, and evaluates every client against
// policy. A missing client inventory (fresh install or the setting never written) yields an empty result. A missing
// settings/device table (an unprovisioned database) is likewise empty; a corrupt inventory is returned as an error so
// the caller fails closed instead of silently allowing a start.
func CollectClientPreflight(ctx context.Context, store ClientStore, policy HubPolicy, hubProtocol int, now time.Time) (*ClientPreflight, error) {
	if now.IsZero() {
		now = time.Now()
	}
	tokens, err := store.DeviceTokens(ctx)
	if err != nil {
		if missingTable(err) {
			return &ClientPreflight{}, nil
		}
		return nil, err
	}
	names := make(map[string]string, len(tokens))
	for _, token := range tokens {
		if token.RevokedAt != nil {
			continue
		}
		if token.ExpiresAt != nil && !token.ExpiresAt.After(now) {
			continue
		}
		names[token.ID] = token.Name
	}
	var apps map[string]assistantwire.ClientApp
	ok, err := store.Setting(ctx, ClientAppsSetting, &apps)
	if err != nil {
		if missingTable(err) {
			return &ClientPreflight{}, nil
		}
		return nil, err
	}
	if !ok || len(apps) == 0 {
		return &ClientPreflight{}, nil
	}
	preflight := &ClientPreflight{}
	for id, app := range apps {
		if now.Sub(app.SeenAt) > ClientAppsMaxAge {
			continue
		}
		name, registered := names[id]
		// Match collectUpgradeClients: an unregistered credential is not a device, except a not-yet-traded pair token.
		if !registered && id != "" && !strings.HasPrefix(id, "pair_") {
			continue
		}
		build, _ := strconv.Atoi(app.Build)
		// The inventory only stores native platforms (the Hub filters web/cli before persisting), but use the shared
		// platform predicate so the floor decision stays identical to the online preflight if that filter changes.
		reason := policy.CheckClient(hubProtocol, build, app.ClientProtocol, app.MinHubProtocol, ApplyAppBuildFloor(app.Platform))
		if reason == ClientCompatible() {
			continue
		}
		preflight.findings = append(preflight.findings, clientFinding{
			name:           name,
			platform:       app.Platform,
			version:        app.Version,
			build:          app.Build,
			clientProtocol: app.ClientProtocol,
			lastSeen:       app.SeenAt,
			reason:         reason,
		})
	}
	// Recent activity first, then a stable name, so the operator sees the devices that matter most.
	sort.SliceStable(preflight.findings, func(i, j int) bool {
		if !preflight.findings[i].lastSeen.Equal(preflight.findings[j].lastSeen) {
			return preflight.findings[i].lastSeen.After(preflight.findings[j].lastSeen)
		}
		return preflight.findings[i].name < preflight.findings[j].name
	})
	return preflight, nil
}

// missingTable reports an undefined-table error (42P01): a database that has not provisioned the Hub schema yet.
func missingTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}

// Render prints the human-readable device summary and the explicit override guidance. It returns "" for an empty
// inventory. The caller prints it after the verdict line; every label is localized for the terminal language.
func (p *ClientPreflight) Render(lang i18n.Lang) string {
	if !p.Blocking() {
		return ""
	}
	var b strings.Builder
	// i18n.T resolves client_compat_title_one/_other from the numeric count.
	b.WriteString(i18n.T(lang, "upgrade-recovery.client_compat_title", i18n.Args{"count": len(p.findings)}))
	b.WriteByte('\n')
	for _, f := range p.findings {
		b.WriteString("  - ")
		b.WriteString(renderFinding(lang, f))
		b.WriteByte('\n')
	}
	b.WriteString(i18n.T(lang, "upgrade-recovery.client_compat_next_step"))
	b.WriteByte('\n')
	return b.String()
}

func renderFinding(lang i18n.Lang, f clientFinding) string {
	// Device names and app-reported platform/version/build are untrusted terminal text: escape control sequences
	// (ESC, CR/LF, tabs) before they reach the operator's terminal. Inert keeps CJK/emoji and readable layout.
	name := clitext.Inert(strings.TrimSpace(f.name))
	if name == "" {
		name = i18n.T(lang, "upgrade-recovery.client_compat_unnamed")
	}
	seen := i18n.T(lang, "upgrade-recovery.client_compat_never")
	if !f.lastSeen.IsZero() {
		seen = f.lastSeen.UTC().Format("2006-01-02 15:04 MST")
	}
	build := clitext.Inert(strings.TrimSpace(f.build))
	if build == "" {
		build = "-"
	}
	reason := i18n.T(lang, "upgrade-recovery.client_compat_reason_app")
	if f.reason == HubTooOld() {
		reason = i18n.T(lang, "upgrade-recovery.client_compat_reason_hub")
	}
	fields := []string{
		i18n.T(lang, "upgrade-recovery.client_compat_field_name") + ": " + name,
		i18n.T(lang, "upgrade-recovery.client_compat_field_platform") + ": " + inertOrDash(f.platform),
		i18n.T(lang, "upgrade-recovery.client_compat_field_version") + ": " + inertOrDash(f.version),
		i18n.T(lang, "upgrade-recovery.client_compat_field_build") + ": " + build,
		i18n.T(lang, "upgrade-recovery.client_compat_field_protocol") + ": " + strconv.Itoa(f.clientProtocol),
		i18n.T(lang, "upgrade-recovery.client_compat_field_seen") + ": " + seen,
		i18n.T(lang, "upgrade-recovery.client_compat_field_reason") + ": " + reason,
	}
	return strings.Join(fields, "; ")
}

func inertOrDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "-"
	}
	return clitext.Inert(v)
}
