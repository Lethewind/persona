package syncsucc_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/syncsucc"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// The owner record may name a sync successor even when the build omits that provider.

const (
	keepsRecords = `"permissions": {"storage": {"records": ["notes"]}}, "contributes": {"ui": [{"id": "page", "title": "Example", "placement": "extension_page"}]}`
	keepsNothing = `"contributes": {"ui": [{"id": "page", "title": "Example", "placement": "extension_page"}]}`
)

// ignores takes what the sync's tables hold and keeps none of it.
type ignores struct{}

func (ignores) Cursor(string, string, string, time.Time) error { return nil }
func (ignores) Index(larksyncwire.IndexRecord) error           { return nil }
func (ignores) Row(larksyncwire.OutboxRow) error               { return nil }
func (ignores) Seq(int64) error                                { return nil }

func handOver(t *testing.T, store *db.DB, to string) capabilitywire.Tenure {
	t.Helper()
	held, err := store.LarkSyncTenure(t.Context())
	if err == nil {
		held, err = store.HandOverLarkSync(t.Context(), held, capabilitywire.SuccessorID(to), ignores{})
	}
	if err != nil {
		t.Fatal(err)
	}
	return held
}

func takeBack(t *testing.T, store *db.DB, held capabilitywire.Tenure) {
	t.Helper()
	if _, err := store.TakeBackLarkSync(t.Context(), held, func(larksyncwire.Saved) error { return nil }, ignores{}); err != nil {
		t.Fatal(err)
	}
}

func installed(t *testing.T, store *db.DB, id string) (extension.Record, bool) {
	t.Helper()
	rows, err := store.Extensions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(rows, func(r extension.Record) bool { return r.ID == id })
	if i < 0 {
		return extension.Record{}, false
	}
	return rows[i], true
}

var uninstalls = []struct {
	path string
	body any
}{
	{"/api/v1/extensions/%/-/?keep_data=1", nil},
	{"/api/v1/extensions/%/-/?keep_data=0", nil},
	{"/api/v1/admin/extensions/%", map[string]any{"keep_data": true}},
	{"/api/v1/admin/extensions/%", map[string]any{"keep_data": false}},
}

func TestTheOwnerCannotBeUninstalled(t *testing.T) {
	store, url := openStoreAt(t)
	m := startManaged(t, store)
	uninstall := func(id string, way int) int {
		t.Helper()
		code, _ := m.send("DELETE", strings.Replace(uninstalls[way].path, "%", id, 1), uninstalls[way].body)
		return code
	}
	goes := func(when, id string) {
		t.Helper()
		for way := range uninstalls {
			if _, there := installed(t, store, id); !there {
				if m.install(id, keepsRecords) {
					rec, _ := installed(t, store, id)
					h, err := syncsucc.BindHostRun(t.Context(), store, rec)
					if err != nil {
						t.Fatal(err)
					}
					if !hasNote(t, h) {
						t.Fatal("the saved note was lost on reinstall")
					}
				}
			}
			if code := uninstall(id, way); code != http.StatusOK {
				t.Fatalf("%s: uninstalling %s by %s: %d", when, id, uninstalls[way].path, code)
			}
		}
	}
	stays := func(when, id string) {
		t.Helper()
		was, _ := installed(t, store, id)
		for way := range uninstalls {
			code := uninstall(id, way)
			if now, there := installed(t, store, id); code < 400 || !there || !now.UpdatedAt.Equal(was.UpdatedAt) || now.Enabled != was.Enabled {
				t.Fatalf("%s: uninstalling %s by %s: %d, still there %v", when, id, uninstalls[way].path, code, there)
			}
		}
	}

	goes("nobody ever switched", "successor")
	m.install("successor", keepsRecords)
	rec, _ := installed(t, store, "successor")
	h, err := syncsucc.BindHostRun(t.Context(), store, rec)
	if err != nil {
		t.Fatal(err)
	}
	putNote(t, h)
	held := handOver(t, store, rec.ID)
	stays("it has the sync", "successor")
	goes("it has the sync", "bystander")
	if !hasNote(t, h) {
		t.Fatal("a refusal took its data")
	}

	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	exec := func(sql string) {
		t.Helper()
		if _, err := conn.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	m.install("quiet", keepsNothing)
	exec(`ALTER TABLE capability_owners RENAME TO hidden`)
	stays("the owner cannot be read", "successor")
	stays("the owner cannot be read", "quiet") // an earlier version of it may have kept records
	exec(`ALTER TABLE hidden RENAME TO capability_owners`)

	takeBack(t, store, held)
	exec(`UPDATE capability_owners SET extension_id = 'successor'`) // as an older release leaves it
	goes("the sync is back", "successor")
}

type plain struct{}

func (plain) Seal(s string) (string, error) { return s, nil }
func (plain) Open(s string) (string, error) { return s, nil }

// The rule is asked with the public id, which is what the record keeps. After a rename that is not the storage key.
func TestTheOwnerKeepsItsID(t *testing.T) {
	store, ctx := openStore(t), t.Context()
	reg := extension.NewRegistry(t.TempDir(), store, plain{}, 202612280000)
	reg.MayRemove = syncsucc.MayRemove(func(ctx context.Context) ([]capabilitywire.Tenure, error) {
		held, err := store.LarkSyncTenure(ctx)
		return []capabilitywire.Tenure{{
			Owner:     held.Owner,
			Extension: held.Extension,
		}}, err
	})
	preview := func(id, version, replaces, upgrade string) *extension.Preview {
		t.Helper()
		files := packageFiles(t, id, version, keepsRecords)
		archive := tarGz(t, files)
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) }))
		t.Cleanup(srv.Close)
		spec, err := extension.ParseMarket(srv.URL + "/index.json")
		if err != nil {
			t.Fatal(err)
		}
		m, err := extension.Parse([]byte(files[extension.ManifestFile]))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(archive)
		pv, err := reg.PreviewMarket(ctx, &extension.Market{Spec: spec, Client: srv.Client()}, "example-market", &extension.MarketEntry{
			Manifest: []byte(files[extension.ManifestFile]), Parsed: m, Replaces: replaces,
			Packages: []extension.MarketPackage{{URL: srv.URL + "/pkg.tar.gz", SHA256: hex.EncodeToString(sum[:])}}}, upgrade)
		if err != nil {
			t.Fatal(err)
		}
		return pv
	}
	rename := func() error {
		t.Helper()
		pv := preview("new-name", "2.0.0", "old-name", "old-name")
		_, err := reg.UpgradePlan(ctx, "old-name", pv.ID, pv.Digest, nil, "test")
		return err
	}
	refused := func(err error) bool {
		var m *i18n.Message
		return errors.As(err, &m) && m.Key == "hub-extension_uninstall.hand_back_first"
	}
	pv := preview("old-name", "1.0.0", "", "")
	if _, err := reg.InstallPlan(ctx, pv.ID, pv.Digest, nil, "test"); err != nil {
		t.Fatal(err)
	}

	held := handOver(t, store, "old-name")
	if err := rename(); !refused(err) {
		t.Fatalf("an upgrade to another id: %v", err)
	}
	if _, there := installed(t, store, "old-name"); !there {
		t.Fatal("the refused upgrade changed the id")
	}
	takeBack(t, store, held)
	if err := rename(); err != nil {
		t.Fatalf("while the built-in has the sync: %v", err)
	}
	rec, _ := installed(t, store, "new-name")
	if rec.StorageKey() != "old-name" {
		t.Fatalf("the storage key is %q; the test needs it to differ from the id", rec.StorageKey())
	}

	held = handOver(t, store, rec.ID)
	if _, err := reg.Rollback(ctx, "new-name", "test"); !refused(err) {
		t.Fatalf("a rollback to the earlier id: %v", err)
	}
	if err := reg.Uninstall(ctx, "old-name", false, "test"); !refused(err) { // by its alias
		t.Fatalf("an uninstall by the earlier id: %v", err)
	}
	if _, there := installed(t, store, "new-name"); !there {
		t.Fatal("a refusal changed the id")
	}
	takeBack(t, store, held)
	if _, err := reg.Rollback(ctx, "new-name", "test"); err != nil {
		t.Fatalf("while the built-in has the sync: %v", err)
	}
}

func tarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	zip := gzip.NewWriter(&out)
	tw := tar.NewWriter(zip)
	for name, body := range files {
		err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body))})
		if err == nil {
			_, err = tw.Write([]byte(body))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), zip.Close()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
