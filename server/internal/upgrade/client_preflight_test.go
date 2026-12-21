package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type fakeClientStore struct {
	settings map[string]any
	tokens   []db.DeviceToken
	setErr   error
	tokErr   error
}

// Setting mirrors db.DB.Setting: the stored value round-trips through JSON into out, so a wrong shape fails decode.
func (f *fakeClientStore) Setting(_ context.Context, key string, out any) (bool, error) {
	if f.setErr != nil {
		return false, f.setErr
	}
	v, ok := f.settings[key]
	if !ok {
		return false, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return true, err
	}
	return true, nil
}

func (f *fakeClientStore) DeviceTokens(context.Context) ([]db.DeviceToken, error) {
	return f.tokens, f.tokErr
}

func policyForTest(t *testing.T) HubPolicy {
	t.Helper()
	p, err := ParseHubPolicy([]byte(`{"format":1,"client":{"min_client_protocol":2}}`))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCollectClientPreflightFiltersAndSorts(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	expired := now.Add(-time.Hour)
	store := &fakeClientStore{
		tokens: []db.DeviceToken{
			{ID: "dev-new", Name: "New Phone"},
			{ID: "dev-old", Name: "Old Phone"},
			{ID: "dev-revoked", Name: "Revoked", RevokedAt: &now},
			{ID: "dev-expired", Name: "Expired", ExpiresAt: &expired},
		},
		settings: map[string]any{ClientAppsSetting: map[string]assistantwire.ClientApp{
			// Too-old protocol: incompatible.
			"dev-old": {Platform: "ios", Version: "1.0.0", Build: "100", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now.Add(-2 * time.Hour)},
			// Current protocol: compatible, absent from findings.
			"dev-new": {Platform: "ios", Version: "2.0.0", Build: "200", ClientProtocol: 2, MinHubProtocol: 1, SeenAt: now.Add(-time.Minute)},
			// Revoked credential is excluded even though its report is old.
			"dev-revoked": {Platform: "android", Version: "0.9", Build: "1", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now},
			// Expired token excluded.
			"dev-expired": {Platform: "android", Version: "0.9", Build: "1", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now},
			// Report older than 180 days pruned in memory.
			"dev-stale": {Platform: "macos", Version: "0.9", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now.Add(-ClientAppsMaxAge - time.Hour)},
			// Unregistered non-pair credential excluded.
			"ghost": {Platform: "ios", Version: "0.9", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now},
			// Pair credential is kept (not yet traded for a device token).
			"pair_abc": {Platform: "ios", Version: "0.9", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now.Add(-30 * time.Minute)},
		}},
	}
	got, err := CollectClientPreflight(context.Background(), store, policyForTest(t), 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.findings) != 2 {
		t.Fatalf("findings = %+v, want dev-old and pair_abc only", got.findings)
	}
	// Most recent first: pair_abc (30m) before dev-old (2h).
	if got.findings[0].platform != "ios" || got.findings[0].name != "" {
		t.Errorf("first finding = %+v, want unnamed pair ios row", got.findings[0])
	}
	if got.findings[1].name != "Old Phone" {
		t.Errorf("second finding = %+v, want Old Phone", got.findings[1])
	}
	if got.findings[1].reason != ClientTooOld() {
		t.Errorf("reason = %+v, want app_too_old", got.findings[1].reason)
	}
	if !got.Blocking() {
		t.Error("Blocking() = false for findings")
	}
}

func TestCollectClientPreflightEmptyInventoryIsNotBlocking(t *testing.T) {
	for _, store := range []ClientStore{
		&fakeClientStore{tokens: []db.DeviceToken{{ID: "a", Name: "A"}}},
		&fakeClientStore{settings: map[string]any{ClientAppsSetting: map[string]assistantwire.ClientApp{}}},
	} {
		got, err := CollectClientPreflight(context.Background(), store, policyForTest(t), 1, time.Now())
		if err != nil || got.Blocking() || len(got.findings) != 0 {
			t.Fatalf("store %+v: got %+v err %v, want empty non-blocking", store, got, err)
		}
	}
}

func TestCollectClientPreflightCorruptJSONFailsClosed(t *testing.T) {
	store := &fakeClientStore{settings: map[string]any{ClientAppsSetting: "not-an-object"}}
	got, err := CollectClientPreflight(context.Background(), store, policyForTest(t), 1, time.Now())
	if err == nil {
		t.Fatalf("corrupt inventory: got %+v, want error", got)
	}
}

func TestCollectClientPreflightMissingTablesSkip(t *testing.T) {
	pgErr := &pgconn.PgError{Code: "42P01"}
	got, err := CollectClientPreflight(context.Background(), &fakeClientStore{tokErr: pgErr}, policyForTest(t), 1, time.Now())
	if err != nil || got.Blocking() {
		t.Fatalf("missing device table: got %+v err %v, want empty skip", got, err)
	}
	got, err = CollectClientPreflight(context.Background(), &fakeClientStore{setErr: pgErr}, policyForTest(t), 1, time.Now())
	if err != nil || got.Blocking() {
		t.Fatalf("missing setting table: got %+v err %v, want empty skip", got, err)
	}
}

func TestCollectClientPreflightOtherErrorsPropagate(t *testing.T) {
	want := errors.New("connection refused")
	if _, err := CollectClientPreflight(context.Background(), &fakeClientStore{tokErr: want}, policyForTest(t), 1, time.Now()); !errors.Is(err, want) {
		t.Fatalf("tokErr = %v, want %v", err, want)
	}
	if _, err := CollectClientPreflight(context.Background(), &fakeClientStore{setErr: want}, policyForTest(t), 1, time.Now()); !errors.Is(err, want) {
		t.Fatalf("setErr = %v, want %v", err, want)
	}
}

func TestRenderClientPreflightEscapesUnsafeDeviceFields(t *testing.T) {
	// A malicious device name and app-reported fields carry ESC/CR/LF injection; rendering must neutralize every
	// control sequence so it cannot rewrite the terminal or break the one-line-per-device layout.
	p := &ClientPreflight{findings: []clientFinding{{
		name:           "evil\x1b[2JPhone\nnext-line",
		platform:       "ios\x1b[31m",
		version:        "1.0\r\nFAKE",
		build:          "10\x07",
		clientProtocol: 1,
		lastSeen:       time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC),
		reason:         ClientTooOld(),
	}}}
	out := p.Render(i18n.En)
	if strings.Contains(out, "\x1b") {
		t.Errorf("render contains raw ESC:\n%q", out)
	}
	if strings.Contains(out, "\x07") {
		t.Errorf("render contains raw BEL:\n%q", out)
	}
	if strings.Contains(out, "evil\x1b[2JPhone") || !strings.Contains(out, "evil<ESC>[2JPhone") {
		t.Errorf("device name ESC sequence not inert-escaped:\n%s", out)
	}
	if !strings.Contains(out, "next-line") || !strings.Contains(out, "<U+000A>next-line") {
		t.Errorf("embedded newline not escaped as a visible marker:\n%s", out)
	}
	if !strings.Contains(out, "ios<ESC>[31m") {
		t.Errorf("platform ESC sequence not escaped:\n%s", out)
	}
	if !strings.Contains(out, "1.0<U+000D><U+000A>FAKE") {
		t.Errorf("version CR/LF not escaped:\n%s", out)
	}
	if !strings.Contains(out, "10<U+0007>") {
		t.Errorf("build BEL not escaped:\n%s", out)
	}
	// The malicious payload cannot add a second device bullet line.
	if strings.Count(out, "  - ") != 1 {
		t.Errorf("render has %d device bullets, want exactly 1 (embedded newline must not inject a row):\n%s", strings.Count(out, "  - "), out)
	}
}

func TestRenderClientPreflightLocalized(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	p := &ClientPreflight{findings: []clientFinding{{
		name: "Phone", platform: "ios", version: "1.0", build: "10", clientProtocol: 1,
		lastSeen: now, reason: ClientTooOld(),
	}}}
	out := p.Render(i18n.En)
	for _, want := range []string{"One registered device", "Phone", "ios", "1.0", "10", "Update the Persona app", "--allow-client-incompat"} {
		if !strings.Contains(out, want) {
			t.Errorf("render missing %q:\n%s", want, out)
		}
	}
	zh := p.Render(i18n.ZhHans)
	if zh == out || !strings.Contains(zh, "已注册设备") {
		t.Error("zh-Hans render not localized")
	}
	if (&ClientPreflight{}).Render(i18n.En) != "" {
		t.Error("empty preflight should render nothing")
	}
}
