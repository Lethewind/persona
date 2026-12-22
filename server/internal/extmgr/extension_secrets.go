package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretkey"
)

type managedSecretStore interface {
	Transaction(context.Context, func(pgx.Tx) error) error
}

func secretsUnavailable(ctx context.Context) error {
	return &rpc.Error{Code: "secrets_unavailable", Message: i18n.T(i18n.From(ctx), "extension-storage.secrets_unavailable")}
}

func (ps *extensions) secretsCall(ctx context.Context, program *extension.Extension, method string, params json.RawMessage) (any, error) {
	scope, err := ps.storageScope(program, host.InvocationRun(ctx))
	if err != nil || scope.Secrets == nil || program.Record.Remote != nil || !program.Record.Enabled || program.Problem != "" {
		return nil, storeError(ctx, storage.ErrDenied)
	}
	if wire.ValidateJSON(wire.Calls[method].Params, params) != nil {
		return nil, storeError(ctx, storage.ErrInvalid)
	}
	var input wire.SecretsPutParams
	if json.Unmarshal(params, &input) != nil || len(input.Value) > extension.SecretMost {
		return nil, storeError(ctx, storage.ErrInvalid)
	}
	if method != "secrets.list" && !scope.Secrets.Allows(input.Key) {
		return nil, storeError(ctx, storage.ErrDenied)
	}
	if ps.h == nil || ps.h.secret == nil {
		return nil, secretsUnavailable(ctx)
	}
	backend, ok := ps.h.opts.Store.(managedSecretStore)
	if !ok {
		return nil, secretsUnavailable(ctx)
	}
	key, err := ps.h.secret.ExistingKey()
	if err != nil {
		return nil, secretsUnavailable(ctx)
	}
	release, err := ps.storageGate.Acquire(ctx, scope.Plugin+"\x00secrets", storage.IsSecretWriteMethod(method))
	if err != nil {
		return nil, storeError(ctx, err)
	}
	defer release()
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var result any
	err = backend.Transaction(call, func(tx pgx.Tx) error {
		store, err := db.OpenManagedSecrets(call, tx, scope)
		if err != nil {
			return err
		}
		switch method {
		case "secrets.get":
			sealed, updated, err := store.Get(call, input.Key)
			if errors.Is(err, pgx.ErrNoRows) {
				result = wire.SecretsGetResult{}
				return nil
			}
			if err != nil {
				return err
			}
			plain, err := ps.h.secret.OpenWithAAD(sealed, store.AAD(input.Key))
			if err != nil {
				return err
			}
			result = wire.SecretsGetResult{Exists: true, UpdatedAt: updated, Value: plain}
		case "secrets.put":
			sealed, sealErr := secretkey.SealWithAAD(key, input.Value, store.AAD(input.Key))
			if sealErr != nil {
				return sealErr
			}
			result, err = store.Put(call, input.Key, sealed, input.IfAbsent)
		case "secrets.delete":
			result, err = store.Delete(call, input.Key)
		case "secrets.list":
			result, err = store.List(call)
		}
		return err
	})
	if errors.Is(err, storage.ErrDenied) || errors.Is(err, storage.ErrStale) {
		return nil, storeError(ctx, err)
	}
	if err != nil {
		return nil, secretsUnavailable(ctx)
	}
	return result, nil
}
