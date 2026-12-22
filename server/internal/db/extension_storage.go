package db

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/extension"
)

const (
	extensionStorageDocumentMost  = 12 << 20
	extensionStorageAggregateMost = 128 << 20
	extensionStorageSpacesMost    = 512
	// extensionLockTimeoutSQL bounds lock waits inside extension storage and managed secrets
	// transactions below extmgr's 5s Go RPC context deadline so Postgres returns 55P03 and
	// keeps the pooled connection reusable instead of triggering pgconn.asyncClose().
	extensionLockTimeoutSQL = `SET LOCAL lock_timeout = '2000ms'`
)

// One fixed transaction lock protects aggregate quotas across manager processes.
// Live callers first hold their installation's plugins row. A purge of a
// detached space takes only this lock and never locks a live installation. ExtensionStorage then
// locks its own active space and takes this lock only right before its first
// write, so read-only calls never wait for it. Restore and uninstall take it
// before their space rows, but those are retained rows or the same installation's
// active row, which another installation's ExtensionStorage never locks.
func storageBudget(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1187, 1)`)
	return err
}

// storageBudgetSQL sums the stored state_bytes column (0452), the encoded size Postgres keeps per write, so the check
// under the global lock never turns the stored documents back into text.
const storageBudgetSQL = `SELECT coalesce(sum(state_bytes),0),count(*) FROM extension_storage_spaces`

func checkStorageBudget(ctx context.Context, tx pgx.Tx) error {
	var bytes, count int64
	if err := tx.QueryRow(ctx, storageBudgetSQL).Scan(&bytes, &count); err != nil {
		return err
	}
	if bytes > extensionStorageAggregateMost || count > extensionStorageSpacesMost {
		return extension.ErrStorageQuota
	}
	return nil
}

func (database *DB) BootstrapBuiltin(ctx context.Context, row extension.Record, marker string, build func(pgx.Tx) (bool, json.RawMessage, error), retire func(context.Context, pgx.Tx) error) error {
	return database.bootstrapBuiltin(ctx, row, marker, build, retire, nil)
}

func (database *DB) bootstrapBuiltin(ctx context.Context, row extension.Record, marker string, build func(pgx.Tx) (bool, json.RawMessage, error), retire func(context.Context, pgx.Tx) error, adopt func(pgx.Tx) error) error {
	lease := database.WriterLease()
	if lease == nil || database.sets == HubSet {
		return ErrWriterLeaseLost
	}
	if !row.TrustedBuiltin() || row.Source != extension.SourceBuiltin || !row.NewInstallation || marker == "" {
		return extension.ErrIdentity
	}
	nameTaken := errors.New("built-in name held by another installation")
	finish := func(tx pgx.Tx) error {
		if err := retire(ctx, tx); err != nil {
			return err
		}
		return database.checkWriterLeaseTx(ctx, tx, lease)
	}
	err := database.Transaction(ctx, func(tx pgx.Tx) error {
		if err := database.checkWriterLeaseTx(ctx, tx, lease); err != nil {
			return err
		}
		first, err := tx.Exec(ctx, claimBuiltinSQL, marker, BuiltinPriorManagerKey, defaultOnMarker)
		if err != nil {
			return err
		}
		owner := row
		err = tx.QueryRow(ctx, `SELECT id, COALESCE(NULLIF(public_id,''),id), source, installed_at, origin, market_key, builtin_predecessor
			FROM plugins WHERE id=$1 OR public_id=$1 OR id=(SELECT plugin FROM plugin_identities WHERE name=$1) FOR UPDATE`, row.ID).
			Scan(&owner.StorageID, &owner.ID, &owner.Source, &owner.InstalledAt, &owner.Origin, &owner.MarketKey, &owner.BuiltinPredecessor)
		if err == nil {
			if owner.ID != row.ID || !owner.TrustedBuiltin() {
				return nameTaken
			}
			if first.RowsAffected() != 0 && owner.Source == extension.SourceBuiltin && adopt != nil {
				if err := adopt(tx); err != nil {
					return err
				}
			}
			return finish(tx)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var data json.RawMessage
		row.Enabled = false
		if first.RowsAffected() != 0 {
			row.Enabled, data, err = build(tx)
			if err != nil {
				return err
			}
		}
		if err := putExtension(ctx, tx, row); err != nil {
			return err
		}
		if data != nil {
			if err := storageBudget(ctx, tx); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO extension_storage_spaces(id,plugin,extension_key,installed_at,state)
				VALUES($1,$2,$2,$3,$4)`, rand.Text(), row.ID, row.InstalledAt, []byte(data)); err != nil {
				return err
			}
			if err := checkStorageBudget(ctx, tx); err != nil {
				return err
			}
		}
		return finish(tx)
	})
	if errors.Is(err, nameTaken) {
		return nil
	}
	return err
}

// VisitExtensionArchives is for host-owned read routes only. Never attach
// a retired space to a runtime or infer its origin from the public ID.
func (d *DB) VisitExtensionArchives(ctx context.Context, id, key string, generation *time.Time, visit func(json.RawMessage, *extension.StoragePermission) error) error {
	// The retained fingerprint covers the exact market origin and signing
	// key. Include earlier official keys so rotation preserves old links.
	markets, err := d.pool.Query(ctx, `SELECT id,spec FROM plugin_markets WHERE EXISTS
		(SELECT FROM extension_storage_spaces WHERE retained AND extension_key=$1)`, id)
	if err != nil {
		return err
	}
	var providers []string
	var market, spec string
	_, err = pgx.ForEachRow(markets, []any{&market, &spec}, func() error {
		if extension.IsOfficialMarket(spec) {
			for _, signer := range append([]string{extension.Official.SigningKey}, extension.Official.PreviousSigningKeys...) {
				if signer != "" {
					record := extension.Record{Origin: extension.MarketOrigin(market, id), MarketKey: signer}
					providers = append(providers, record.DataProvider())
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	rows, err := d.pool.Query(ctx, `SELECT state, granted FROM (
		SELECT s.state, p.granted, NULL::timestamptz AS retired_at FROM plugins p JOIN extension_storage_spaces s
		ON s.plugin=p.id AND s.installed_at=p.installed_at AND NOT s.retained
		WHERE p.id=$1 AND COALESCE(NULLIF(p.public_id,''),p.id)=$1
		AND ((p.source=$3 AND $4::timestamptz IS NULL) OR (NOT p.enabled AND p.installed_at=$4))
		UNION ALL
		SELECT state, NULL, retired_at FROM extension_storage_spaces
		WHERE retained AND plugin IS NULL AND extension_key=$1 AND retained_provider=ANY($5)
		) archives WHERE state->'entries' ? $2 ORDER BY retired_at DESC NULLS FIRST`, id, key, extension.SourceBuiltin, generation, providers)
	if err != nil {
		return err
	}
	var data, grants json.RawMessage
	_, err = pgx.ForEachRow(rows, []any{&data, &grants}, func() error {
		if grants == nil {
			return visit(data, &extension.StoragePermission{Keys: []string{key}, Blobs: true})
		}
		var permissions extension.Permissions
		if err := json.Unmarshal(grants, &permissions); err != nil {
			return err
		}
		return visit(data, permissions.Storage)
	})
	return err
}

func (database *DB) DormantBuiltinStorage(ctx context.Context, row extension.Record) (json.RawMessage, error) {
	if !row.TrustedBuiltin() || row.Enabled {
		return nil, extension.ErrStorageDenied
	}
	var raw json.RawMessage
	err := database.QueryRow(ctx, `SELECT s.state FROM plugins p LEFT JOIN extension_storage_spaces s
		ON s.plugin=p.id AND s.installed_at=p.installed_at AND NOT s.retained
		WHERE p.id=$1 AND COALESCE(NULLIF(p.public_id,''),p.id)=$1 AND p.installed_at=$2 AND p.updated_at=$3
		AND NOT p.enabled AND p.source=$4 AND p.granted_digest=$5`, row.ID, row.InstalledAt, row.UpdatedAt, row.Source, row.GrantedDigest).Scan(&raw)
	return raw, err
}

// StorageUpdate is a detached business-data transformation supplied only by the
// manager. The DB layer does not depend on manager implementations or accept SQL
// from an extension. The plugin row lock fences disable/uninstall and changes in
// grants, public identity, installation epoch or configuration revision.
type StorageUpdate func(data json.RawMessage, previousRun string) (next json.RawMessage, result any, changed bool, err error)

func storageRollback(tx pgx.Tx) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = tx.Rollback(ctx)
}

func storageOwner(ctx context.Context, tx pgx.Tx, scope extension.StorageScope, forUpdate bool) error {
	var publicID string
	var installed, updated time.Time
	var enabled bool
	var granted json.RawMessage
	lockClause := `FOR SHARE`
	if forUpdate {
		lockClause = `FOR UPDATE`
	}
	if err := tx.QueryRow(ctx, `SELECT COALESCE(NULLIF(public_id,''),id), installed_at, updated_at, enabled, granted FROM plugins WHERE id=$1 `+lockClause, scope.Plugin).Scan(&publicID, &installed, &updated, &enabled, &granted); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return extension.ErrStorageScope
		}
		return err
	}
	// pgx/Postgres persist timestamptz at microsecond precision. Registry records
	// can still carry time.Now's nanoseconds before a reload; compare the actual
	// persisted precision, without dropping a representable epoch/revision change.
	if publicID != scope.PublicID || installed.UnixMicro() != scope.InstalledAt.UnixMicro() || updated.UnixMicro() != scope.UpdatedAt.UnixMicro() || !enabled && !scope.Owner {
		return extension.ErrStorageScope
	}
	var permission extension.Permissions
	if json.Unmarshal(granted, &permission) != nil || scope.Granted == nil && scope.Secrets == nil {
		return extension.ErrStorageDenied
	}
	if scope.Secrets != nil && (permission.Secrets == nil || !slices.Equal(permission.Secrets.Keys, scope.Secrets.Keys)) {
		return extension.ErrStorageScope
	}
	if scope.Granted == nil {
		return nil
	}
	want, _ := json.Marshal(scope.Granted)
	have, _ := json.Marshal(permission.Storage)
	if string(want) != string(have) {
		return extension.ErrStorageScope
	}
	return nil
}

// ExtensionStorage commits a logical mutation and its replay receipt together.
// New installations create empty private spaces; retained same-ID spaces are not
// discovered or rebound by this method. It never falls back to in-memory state.
func (d *DB) ExtensionStorage(ctx context.Context, scope extension.StorageScope, initial json.RawMessage, update StorageUpdate) (any, error) {
	if scope.Plugin == "" || scope.PublicID == "" || scope.Run == "" || scope.InstalledAt.IsZero() || scope.Granted == nil && !scope.Start || !json.Valid(initial) {
		return nil, extension.ErrStorageDenied
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer storageRollback(tx)
	if _, err := tx.Exec(ctx, extensionLockTimeoutSQL); err != nil {
		return nil, err
	}
	// Start (initial space creation and run-epoch replacement) takes FOR UPDATE on
	// plugins so concurrent initialization cannot collide on unique space creation
	// or race against OpenManagedSecrets of an old run; steady-state calls take FOR SHARE.
	if err := storageOwner(ctx, tx, scope, scope.Start); err != nil {
		return nil, err
	}
	var id, previousRun string
	var data json.RawMessage
	wrote := false
	err = tx.QueryRow(ctx, `SELECT id, runtime, state FROM extension_storage_spaces WHERE plugin=$1 AND installed_at=$2 AND NOT retained FOR UPDATE`, scope.Plugin, scope.InstalledAt).Scan(&id, &previousRun, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		id, data, wrote = rand.Text(), initial, true
		if err = storageBudget(ctx, tx); err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO extension_storage_spaces(id,plugin,extension_key,installed_at,state) VALUES($1,$2,$3,$4,$5)`, id, scope.Plugin, scope.PublicID, scope.InstalledAt, []byte(data))
		}
	}
	if err != nil {
		return nil, err
	}
	if !scope.Start && previousRun != scope.Run {
		return nil, extension.ErrStorageScope
	}
	next, result, changed, err := update(data, previousRun)
	if err != nil {
		return nil, err
	}
	if changed || previousRun != scope.Run {
		if len(next) > extensionStorageDocumentMost || !json.Valid(next) {
			return nil, extension.ErrStorageQuota
		}
		if !wrote {
			if err := storageBudget(ctx, tx); err != nil {
				return nil, err
			}
			wrote = true
		}
		if _, err := tx.Exec(ctx, `UPDATE extension_storage_spaces SET state=$1,runtime=$2,revision=revision+1 WHERE id=$3`, []byte(next), scope.Run, id); err != nil {
			return nil, err
		}
	}
	// A read-only call changed nothing, so it cannot have moved the totals.
	if wrote {
		if err := checkStorageBudget(ctx, tx); err != nil {
			return nil, err
		}
	}
	if err := extensionCommitResult(tx.Commit(ctx)); err != nil {
		return nil, err
	}
	return result, nil
}

// ExtensionStorageRead executes a read-only storage operation under FOR SHARE locks on
// both plugins and extension_storage_spaces so concurrent reads of the same installation
// do not block each other while still fencing against writes, disable, uninstall and
// grant/revision updates.
func (d *DB) ExtensionStorageRead(ctx context.Context, scope extension.StorageScope, read StorageUpdate) (any, error) {
	if scope.Plugin == "" || scope.PublicID == "" || scope.Run == "" || scope.InstalledAt.IsZero() || scope.Granted == nil || scope.Start {
		return nil, extension.ErrStorageDenied
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer storageRollback(tx)
	if _, err := tx.Exec(ctx, extensionLockTimeoutSQL); err != nil {
		return nil, err
	}
	if err := storageOwner(ctx, tx, scope, false); err != nil {
		return nil, err
	}
	var previousRun string
	var data json.RawMessage
	err = tx.QueryRow(ctx, `SELECT runtime, state FROM extension_storage_spaces WHERE plugin=$1 AND installed_at=$2 AND NOT retained FOR SHARE`, scope.Plugin, scope.InstalledAt).Scan(&previousRun, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, extension.ErrStorageScope
	}
	if err != nil {
		return nil, err
	}
	if previousRun != scope.Run {
		return nil, extension.ErrStorageScope
	}
	_, result, changed, err := read(data, previousRun)
	if err != nil {
		return nil, err
	}
	if changed {
		return nil, extension.ErrStorageDenied
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return result, nil
}

// ExtensionStorageCheckScope verifies the active installation, grants and bound runtime
// under FOR SHARE locks without reading or detoasting the stored JSONB state document.
func (d *DB) ExtensionStorageCheckScope(ctx context.Context, scope extension.StorageScope) error {
	if scope.Plugin == "" || scope.PublicID == "" || scope.Run == "" || scope.InstalledAt.IsZero() || scope.Granted == nil || scope.Start {
		return extension.ErrStorageDenied
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer storageRollback(tx)
	if _, err := tx.Exec(ctx, extensionLockTimeoutSQL); err != nil {
		return err
	}
	if err := storageOwner(ctx, tx, scope, false); err != nil {
		return err
	}
	var previousRun string
	err = tx.QueryRow(ctx, `SELECT runtime FROM extension_storage_spaces WHERE plugin=$1 AND installed_at=$2 AND NOT retained FOR SHARE`, scope.Plugin, scope.InstalledAt).Scan(&previousRun)
	if errors.Is(err, pgx.ErrNoRows) {
		return extension.ErrStorageScope
	}
	if err != nil {
		return err
	}
	if previousRun != scope.Run {
		return extension.ErrStorageScope
	}
	return tx.Commit(ctx)
}

type ExtensionStorageRetained struct {
	ID         string    `json:"id"`
	RetiredAt  time.Time `json:"retired_at,omitzero"`
	Generation time.Time `json:"generation"`
	Bytes      int       `json:"bytes"`
}

// RetainedExtensionStorage is owner-only metadata. A retained opaque ID is not a
// source capability; data remains inaccessible until an explicit owner restore.
func (d *DB) RetainedExtensionStorage(ctx context.Context, scope extension.StorageScope) ([]ExtensionStorageRetained, error) {
	if !scope.Owner || !extension.ValidID(scope.PublicID) {
		return nil, extension.ErrStorageDenied
	}
	// Metadata belongs to the owner even when there is no running or installed
	// provider. A detached space from an older manager has only its retirement
	// timestamp. Never guess which installation owned it from the public ID.
	rows, err := d.pool.Query(ctx, `SELECT id,retired_at,state_bytes,coalesce(retained_installed_at,retired_at)
		FROM extension_storage_spaces WHERE retained AND plugin IS NULL AND retired_at IS NOT NULL AND extension_key=$1
		UNION ALL
		SELECT 'settings',NULL,0,installed_at FROM extension_retained_settings r WHERE extension_key=$1
			AND NOT EXISTS (SELECT FROM extension_storage_spaces WHERE retained AND extension_key=$1 AND retained_installed_at=r.installed_at)
		ORDER BY retired_at DESC,id LIMIT 32`, scope.PublicID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExtensionStorageRetained{}
	for rows.Next() {
		var row ExtensionStorageRetained
		var retired *time.Time
		if err := rows.Scan(&row.ID, &retired, &row.Bytes, &row.Generation); err != nil {
			return nil, err
		}
		if retired != nil {
			row.RetiredAt = *retired
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// RestoreExtensionStorage rebinding is explicit, authenticated and transactional.
// An occupied target is refused instead of overwriting newly created business
// data. The original source ID plus request fingerprint makes a lost reply
// replayable, while a changed request or another installation is refused.
func (d *DB) RestoreExtensionStorage(ctx context.Context, scope extension.StorageScope, source, requestID, fingerprint string, initial json.RawMessage, update StorageUpdate) error {
	if !scope.Owner || source == "" || len(source) > 80 || requestID == "" || len(requestID) > 80 || fingerprint == "" || len(fingerprint) > 128 {
		return extension.ErrStorageDenied
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer storageRollback(tx)
	// Restore takes FOR UPDATE on plugins before storageBudget so it stays strictly
	// ordered with ExtensionStorage/OpenManagedSecrets and fences concurrent secret
	// writes before the pristine check and empty-space replacement.
	if err = storageOwner(ctx, tx, scope, true); err != nil {
		return err
	}
	if err = storageBudget(ctx, tx); err != nil {
		return err
	}
	var plugin, run, previousRequest, previousFingerprint string
	var installed *time.Time
	var retained, legacyRetention bool
	var provider, version string
	var data json.RawMessage
	// Only a retained row or this installation's own (replayed) row is locked, never
	// another installation's active space: see the lock order at storageBudget.
	err = tx.QueryRow(ctx, `SELECT coalesce(plugin,''),installed_at,retained,runtime,state,restore_request,restore_fingerprint,
		coalesce(retained_provider,''),retained_version,retained_provider IS NULL AND retained_version=''
		FROM extension_storage_spaces WHERE id=$1 AND extension_key=$2 AND (retained OR plugin=$3) FOR UPDATE`,
		source, scope.PublicID, scope.Plugin).Scan(&plugin, &installed, &retained, &run, &data, &previousRequest, &previousFingerprint, &provider, &version, &legacyRetention)
	if errors.Is(err, pgx.ErrNoRows) {
		return extension.ErrStorageScope
	}
	if err != nil {
		return err
	}
	if !retained {
		if plugin == scope.Plugin && installed != nil && installed.UnixMicro() == scope.InstalledAt.UnixMicro() && previousRequest == requestID && previousFingerprint == fingerprint {
			return extensionCommitResult(tx.Commit(ctx))
		}
		return extension.ErrStorageScope
	}
	var current extension.Record
	if err = tx.QueryRow(ctx, `SELECT origin,market_key,package_digest,version FROM plugins WHERE id=$1`, scope.Plugin).
		Scan(&current.Origin, &current.MarketKey, &current.PackageDigest, &current.Version); err != nil {
		return err
	}
	if !legacyRetention && !current.AcceptsData(provider, version) {
		return extension.ErrStorageScope
	}
	var occupied, pristine bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM extension_storage_spaces WHERE plugin=$1),
		NOT EXISTS(SELECT 1 FROM extension_storage_spaces WHERE plugin=$1 AND state <> $2::jsonb)
		AND NOT EXISTS(SELECT 1 FROM extension_secrets WHERE plugin=$1)
		AND NOT EXISTS(SELECT 1 FROM extension_retained_secrets WHERE space_id=$3 AND plugin<>$1)`, scope.Plugin, []byte(initial), source).Scan(&occupied, &pristine); err != nil {
		return err
	}
	if !pristine {
		return extension.ErrStorageScope
	}
	if occupied {
		if _, err = tx.Exec(ctx, `DELETE FROM extension_storage_spaces WHERE plugin=$1 AND state=$2::jsonb`, scope.Plugin, []byte(initial)); err != nil {
			return err
		}
	}
	next, _, _, err := update(data, run)
	if err != nil {
		return err
	}
	if len(next) > extensionStorageDocumentMost || !json.Valid(next) {
		return extension.ErrStorageQuota
	}
	if _, err = tx.Exec(ctx, `UPDATE extension_import_sources SET retained_installed_at=NULL WHERE extension_key=$1
		AND retained_installed_at=(SELECT retained_installed_at FROM extension_storage_spaces WHERE id=$2)`, scope.PublicID, source); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE extension_storage_spaces SET plugin=$1,installed_at=$2,retained_installed_at=NULL,retained=false,retired_at=NULL,runtime=$3,state=$4,restore_request=$5,restore_fingerprint=$6,revision=revision+1 WHERE id=$7`, scope.Plugin, scope.InstalledAt, "", []byte(next), requestID, fingerprint, source)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `WITH restored AS (
		DELETE FROM extension_retained_secrets WHERE space_id=$1 RETURNING plugin,key_name,space_id,sealed,updated_at
	) INSERT INTO extension_secrets(plugin,key_name,space_id,sealed,updated_at) SELECT * FROM restored`, source); err != nil {
		return err
	}
	if err = checkStorageBudget(ctx, tx); err != nil {
		return err
	}
	return extensionCommitResult(tx.Commit(ctx))
}

// PurgeRetainedSpace shares the restore/uninstall lock. It never locks a live
// space or deletes a plugin. Only the retained settings row owns the on-disk
// slot, and a compatible reinstall consumes that row in putExtension.
func (d *DB) PurgeRetainedSpace(ctx context.Context, scope extension.StorageScope, source string, move func(string) error) (bool, error) {
	id, generation := scope.PublicID, scope.InstalledAt
	if !scope.Owner || !extension.ValidID(id) || generation.IsZero() || source == "" || len(source) > 80 {
		return false, extension.ErrStorageDenied
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer storageRollback(tx)
	if err := storageBudget(ctx, tx); err != nil {
		return false, err
	}

	// "settings" is outside the storage ID domain (at least 20 bytes). It
	// addresses an installation that has no associated business space.
	if source != "settings" {
		var installed *time.Time
		err = tx.QueryRow(ctx, `DELETE FROM extension_storage_spaces WHERE id=$1 AND extension_key=$2
			AND retained AND plugin IS NULL AND installed_at IS NULL AND coalesce(retained_installed_at,retired_at)=$3
			RETURNING retained_installed_at`, source, id, generation).Scan(&installed)
		if errors.Is(err, pgx.ErrNoRows) {
			var exists bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM extension_storage_spaces WHERE id=$1)`, source).Scan(&exists); err != nil {
				return false, err
			}
			if exists {
				return false, extension.ErrStorageScope
			}
			return false, nil // Already purged.
		}
		if err != nil {
			return false, err
		}
		if installed == nil {
			// An older writer recorded no installation. Its settings are
			// independently addressable, never inferred from the public ID.
			return true, extensionCommitResult(tx.Commit(ctx))
		}
	}

	var slot string
	err = tx.QueryRow(ctx, `DELETE FROM extension_retained_settings WHERE extension_key=$1 AND installed_at=$2
		AND NOT EXISTS(SELECT FROM extension_storage_spaces WHERE extension_key=$1 AND retained AND retained_installed_at=$2)
		RETURNING storage_id`, id, generation).Scan(&slot)
	if errors.Is(err, pgx.ErrNoRows) {
		if source == "settings" {
			return false, nil
		}
	} else if err != nil {
		return false, err
	} else {
		var occupied bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM plugins WHERE id=$1
			AND NOT (source=$3 AND NOT enabled AND updated_at=installed_at
				AND coalesce(nullif(public_id,''),id)=$2 AND installed_at<>$4
				AND NOT EXISTS(SELECT FROM extension_storage_spaces WHERE plugin=$1)))`,
			slot, id, extension.SourceBuiltin, generation).Scan(&occupied); err != nil {
			return false, err
		}
		if !occupied {
			if err := move(slot); err != nil {
				return false, err
			}
		}
	}
	if _, err = tx.Exec(ctx, `DELETE FROM extension_import_sources WHERE extension_key=$1 AND retained_installed_at=$2`, id, generation); err != nil {
		return false, err
	}
	return true, extensionCommitResult(tx.Commit(ctx))
}

// HasRetainedSettings resolves an interrupted filesystem move against the same
// generation as the purge, even when a built-in now occupies the slot.
func (d *DB) HasRetainedSettings(ctx context.Context, slot string, generation time.Time) (bool, error) {
	var found bool
	err := d.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM extension_retained_settings WHERE storage_id=$1 AND installed_at=$2)`, slot, generation).Scan(&found)
	return found, err
}

func (d *DB) PurgeExtensionRetention(ctx context.Context, id string, install []extension.Record, move func(string) error) (bool, error) {
	if !extension.ValidID(id) {
		return false, extension.ErrIdentity
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer storageRollback(tx)
	var slot string
	err = tx.QueryRow(ctx, `DELETE FROM extension_retained_settings WHERE extension_key=$1 RETURNING storage_id`, id).Scan(&slot)
	found := err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		slot = id
	} else if err != nil {
		return false, err
	}
	var occupied bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM plugins WHERE id IN ($1,$2) OR public_id=$1)
		OR EXISTS(SELECT 1 FROM plugin_identities WHERE name IN ($1,$2))
		OR EXISTS(SELECT 1 FROM extension_retained_settings WHERE storage_id=$1)`, id, slot).Scan(&occupied); err != nil {
		return false, err
	}
	if occupied {
		return false, extension.ErrIdentity
	}
	removed, err := tx.Exec(ctx, `DELETE FROM extension_storage_spaces WHERE retained AND extension_key=$1`, id)
	if err != nil {
		return false, err
	}
	sources, err := tx.Exec(ctx, `DELETE FROM extension_import_sources WHERE extension_key=$1`, id)
	if err != nil {
		return false, err
	}
	if err := move(slot); err != nil {
		return false, err
	}
	ordered := slices.Clone(install)
	slices.SortFunc(ordered, func(left, right extension.Record) int { return strings.Compare(left.StorageKey(), right.StorageKey()) })
	for _, row := range ordered {
		if err := putExtension(ctx, tx, row); err != nil {
			return false, err
		}
	}
	return found || removed.RowsAffected() != 0 || sources.RowsAffected() != 0, extensionCommitResult(tx.Commit(ctx))
}

// RetainedSlotExists reports whether extension_retained_settings still holds an
// uninstalled generation for storage slot id.
func (d *DB) RetainedSlotExists(ctx context.Context, id string) (bool, error) {
	var exists bool
	err := d.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM extension_retained_settings WHERE storage_id=$1 OR extension_key=$1)`, id).Scan(&exists)
	return exists, err
}

func (d *DB) PrepareExtensionReinstall(ctx context.Context, candidate *extension.Record) error {
	var slot, id, provider, version string
	var installed time.Time
	var config json.RawMessage
	err := d.pool.QueryRow(ctx, `SELECT storage_id,extension_key,installed_at,provider,version,config
		FROM extension_retained_settings WHERE storage_id=$1 OR extension_key=$1`, candidate.ID).
		Scan(&slot, &id, &installed, &provider, &version, &config)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if id != candidate.ID || !candidate.AcceptsData(provider, version) {
		return extension.ErrIdentity
	}
	if slot != id {
		candidate.StorageID = slot
	}
	candidate.ExpectedRetention, candidate.Config = installed, config
	return nil
}

// DeleteExtensionRecordRetainingData is the registry's atomic uninstall hook.
// Business data may be detached before deleting the plugin/credential rows, but
// a fresh installation cannot get it without authenticated explicit restore.
func (d *DB) DeleteExtensionRecordRetainingData(ctx context.Context, row extension.Record, keepData bool) error {
	return d.uninstallExtension(ctx, row, keepData, nil)
}

func (d *DB) ReplaceExtensionWithBuiltin(ctx context.Context, row extension.Record, keepData bool, shell extension.Record) error {
	if shell.ID != row.ID || shell.StorageKey() != row.StorageKey() || shell.Source != extension.SourceBuiltin || shell.Enabled || shell.InstalledAt.IsZero() {
		return extension.ErrIdentity
	}
	shell.NewInstallation = true
	return d.uninstallExtension(ctx, row, keepData, &shell)
}

func (d *DB) uninstallExtension(ctx context.Context, row extension.Record, keepData bool, shell *extension.Record) error {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer storageRollback(tx)
	var matched int
	err = tx.QueryRow(ctx, `SELECT 1 FROM plugins WHERE `+extensionRecordMatch+` FOR UPDATE`,
		row.StorageKey(), row.ID, row.Version, row.InstalledAt, row.Source, row.BuiltinPredecessor).Scan(&matched)
	if errors.Is(err, pgx.ErrNoRows) {
		return extension.ErrIdentity
	}
	if err != nil {
		return err
	}
	if err = storageBudget(ctx, tx); err != nil {
		return err
	}
	if keepData {
		// At most eight retained namespaces per logical extension identity. A full
		// retention set fails uninstall before any data/credential deletion.
		var count int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM extension_storage_spaces WHERE retained AND extension_key=$1`, row.ID).Scan(&count); err != nil {
			return err
		}
		var hasData bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM extension_storage_spaces WHERE plugin=$1)`, row.StorageKey()).Scan(&hasData); err != nil {
			return err
		}
		if hasData && count >= 8 {
			return extension.ErrStorageQuota
		}
		provider := row.DataProvider()
		if _, err = tx.Exec(ctx, `INSERT INTO extension_retained_settings(storage_id,extension_key,installed_at,provider,version,config)
			VALUES($1,$2,$3,$4,$5,coalesce($6::jsonb,'{}'::jsonb))`, row.StorageKey(), row.ID, row.InstalledAt, provider, row.Version, []byte(row.Config)); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE extension_import_sources SET retained_installed_at=$2
			WHERE extension_key=$1 AND retained_installed_at IS NULL`, row.ID, row.InstalledAt); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE extension_storage_spaces SET plugin=NULL,retained_installed_at=installed_at,installed_at=NULL,retained=true,retired_at=now(),runtime='',extension_key=$3,retained_provider=$4,retained_version=$5 WHERE plugin=$1 AND installed_at=$2`, row.StorageKey(), row.InstalledAt, row.ID, provider, row.Version); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO extension_retained_secrets(plugin,key_name,space_id,sealed,updated_at)
			SELECT plugin,key_name,space_id,sealed,updated_at FROM extension_secrets WHERE plugin=$1`, row.StorageKey()); err != nil {
			return err
		}
	} else {
		if _, err = tx.Exec(ctx, `DELETE FROM extension_retained_settings WHERE storage_id=$1 AND extension_key=$2`, row.StorageKey(), row.ID); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM extension_storage_spaces WHERE plugin=$1 OR retained AND extension_key=$2`, row.StorageKey(), row.ID); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM extension_import_sources WHERE extension_key=$1`, row.ID); err != nil {
			return err
		}
	}
	if err = forgetExtensionTrust(ctx, tx, row.ID); err != nil {
		return err
	}
	if err = deleteExtension(ctx, tx, row.StorageKey(), &row); err != nil {
		return err
	}
	if shell != nil {
		if err = putExtension(ctx, tx, *shell); err != nil {
			return err
		}
	}
	return extensionCommitResult(tx.Commit(ctx))
}
