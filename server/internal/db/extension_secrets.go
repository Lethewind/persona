package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
)

type ManagedSecrets struct {
	tx    pgx.Tx
	scope extension.StorageScope
	space string
}

func OpenManagedSecrets(ctx context.Context, tx pgx.Tx, scope extension.StorageScope) (*ManagedSecrets, error) {
	if scope.Owner || scope.Start || scope.Secrets == nil || scope.Run == "" {
		return nil, extension.ErrStorageDenied
	}
	if _, err := tx.Exec(ctx, extensionLockTimeoutSQL); err != nil {
		return nil, err
	}
	if err := storageOwner(ctx, tx, scope, false); err != nil {
		return nil, err
	}
	store := ManagedSecrets{tx: tx, scope: scope}
	err := tx.QueryRow(ctx, `SELECT id FROM extension_storage_spaces
		WHERE plugin=$1 AND installed_at=$2 AND runtime=$3 AND NOT retained`, scope.Plugin, scope.InstalledAt, scope.Run).Scan(&store.space)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, extension.ErrStorageScope
	}
	if err != nil {
		return nil, err
	}
	return &store, nil
}

func managedSecretAAD(plugin, key, space string) []byte {
	return []byte("persona.extension.secrets.v1\x00" + plugin + "\x00" + key + "\x00" + space)
}

func (store *ManagedSecrets) AAD(key string) []byte {
	return managedSecretAAD(store.scope.Plugin, key, store.space)
}

func (store *ManagedSecrets) Get(ctx context.Context, key string) (string, time.Time, error) {
	if !store.scope.Secrets.Allows(key) {
		return "", time.Time{}, extension.ErrStorageDenied
	}
	var sealed string
	var updated time.Time
	err := store.tx.QueryRow(ctx, `SELECT sealed,updated_at FROM extension_secrets WHERE plugin=$1 AND key_name=$2 AND space_id=$3`,
		store.scope.Plugin, key, store.space).Scan(&sealed, &updated)
	return sealed, updated, err
}

func (store *ManagedSecrets) Put(ctx context.Context, key, sealed string, ifAbsent bool) (wire.SecretsPutResult, error) {
	var result wire.SecretsPutResult
	if !store.scope.Secrets.Allows(key) {
		return result, extension.ErrStorageDenied
	}
	err := store.tx.QueryRow(ctx, `INSERT INTO extension_secrets(plugin,key_name,space_id,sealed)
		VALUES($1,$2,$3,$4) ON CONFLICT (plugin,key_name) DO NOTHING RETURNING updated_at`,
		store.scope.Plugin, key, store.space, sealed).Scan(&result.UpdatedAt)
	if !errors.Is(err, pgx.ErrNoRows) {
		result.Created = err == nil
		return result, err
	}
	if ifAbsent {
		err = store.tx.QueryRow(ctx, `SELECT updated_at FROM extension_secrets WHERE plugin=$1 AND key_name=$2 AND space_id=$3`,
			store.scope.Plugin, key, store.space).Scan(&result.UpdatedAt)
	} else {
		err = store.tx.QueryRow(ctx, `UPDATE extension_secrets SET sealed=$4,updated_at=clock_timestamp()
			WHERE plugin=$1 AND key_name=$2 AND space_id=$3 RETURNING updated_at`, store.scope.Plugin, key, store.space, sealed).Scan(&result.UpdatedAt)
	}
	return result, err
}

func (store *ManagedSecrets) Delete(ctx context.Context, key string) (wire.SecretsDeleteResult, error) {
	if !store.scope.Secrets.Allows(key) {
		return wire.SecretsDeleteResult{}, extension.ErrStorageDenied
	}
	tag, err := store.tx.Exec(ctx, `DELETE FROM extension_secrets WHERE plugin=$1 AND key_name=$2 AND space_id=$3`, store.scope.Plugin, key, store.space)
	return wire.SecretsDeleteResult{Deleted: tag.RowsAffected() != 0}, err
}

func (store *ManagedSecrets) List(ctx context.Context) (wire.SecretsListResult, error) {
	rows, err := store.tx.Query(ctx, `SELECT key_name,updated_at FROM extension_secrets
		WHERE plugin=$1 AND space_id=$2 AND key_name=ANY($3) ORDER BY key_name`, store.scope.Plugin, store.space, store.scope.Secrets.Keys)
	if err != nil {
		return wire.SecretsListResult{}, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[wire.SecretsKeyInfo])
	return wire.SecretsListResult{Keys: keys}, err
}
