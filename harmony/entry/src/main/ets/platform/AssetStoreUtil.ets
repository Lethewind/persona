import { asset } from '@kit.AssetStoreKit';
import { util } from '@kit.ArkTS';

export function validateAssetScopeId(id: string): void {
  if (!id || id.length > 128 || /[\u0000-\u0020\u007f]/.test(id)) {
    throw new Error('invalid_hub_id');
  }
}

export function encodeScopedAssetKey(prefix: string, id: string): Uint8Array {
  validateAssetScopeId(id);
  return new util.TextEncoder().encodeInto(prefix + id);
}

export function buildScopedAssetAlias(prefix: string, id: string): asset.AssetMap {
  const query: asset.AssetMap = new Map();
  query.set(asset.Tag.ALIAS, encodeScopedAssetKey(prefix, id));
  return query;
}

export function assetErrorCode(error: Error): number {
  const fields = error as Object as Record<string, Object>;
  const code = fields['code'];
  return typeof code === 'number' ? code as number : 0;
}

export function isAssetStoreCapabilityAvailable(): boolean {
  try {
    return typeof canIUse === 'function' ? canIUse('SystemCapability.Security.Asset') : true;
  } catch (_) {
    return true;
  }
}

export async function readScopedAssetSecret(prefix: string, id: string): Promise<Uint8Array | null> {
  let values: Array<asset.AssetMap>;
  const query = buildScopedAssetAlias(prefix, id);
  query.set(asset.Tag.RETURN_TYPE, asset.ReturnType.ALL);
  try {
    values = await asset.query(query);
  } catch (error) {
    if (assetErrorCode(error as Error) === 24000002) return null;
    throw new Error('storage_unavailable');
  }
  if (values.length === 0) return null;
  const secret = values[0].get(asset.Tag.SECRET);
  if (!(secret instanceof Uint8Array) || secret.length === 0) return null;
  return secret;
}

export async function upsertScopedAssetSecret(prefix: string, id: string, secretBytes: Uint8Array): Promise<void> {
  const alias = encodeScopedAssetKey(prefix, id);
  const query: asset.AssetMap = new Map();
  query.set(asset.Tag.ALIAS, alias);
  const values: asset.AssetMap = new Map();
  values.set(asset.Tag.SECRET, secretBytes);
  try {
    await asset.update(query, values);
  } catch (error) {
    if (assetErrorCode(error as Error) !== 24000002) {
      throw new Error('storage_unavailable');
    }
    const entry: asset.AssetMap = new Map(values);
    entry.set(asset.Tag.ALIAS, alias);
    entry.set(asset.Tag.ACCESSIBILITY, asset.Accessibility.DEVICE_FIRST_UNLOCKED);
    entry.set(asset.Tag.AUTH_TYPE, asset.AuthType.NONE);
    entry.set(asset.Tag.SYNC_TYPE, asset.SyncType.NEVER);
    try {
      await asset.add(entry);
    } catch (addError) {
      if (assetErrorCode(addError as Error) === 24000003) {
        try {
          await asset.update(query, values);
          return;
        } catch (_) {
          throw new Error('storage_unavailable');
        }
      }
      throw new Error('storage_unavailable');
    }
  }
}

export async function removeScopedAssetSecret(prefix: string, id: string): Promise<void> {
  try {
    await asset.remove(buildScopedAssetAlias(prefix, id));
  } catch (error) {
    if (assetErrorCode(error as Error) !== 24000002) {
      throw new Error('storage_unavailable');
    }
  }
}
