import type { UIPlacementLayout, UIPlacementOwnerRef, UIPlacementProtectedUndo, UIPlacementRecommendation } from '../models/UIPlacementsWire';

export const UI_PLACEMENTS_FEATURE: string = 'ui_placements_v1';
const ENTRY_PRESENTATION_FEATURE: string = 'ui_placements_entry_presentation_v1';

export interface UIPlacementRead {
  layout: UIPlacementLayout;
  recommendation: UIPlacementRecommendation;
  // Present only while the server marker is bound to the current layout revision. A stale or
  // malformed marker is dropped, which is the fail-closed availability rule for protected undo.
  protectedUndo?: UIPlacementProtectedUndo;
  entryPresentation?: boolean;
}

export interface UIPlacementAccess {
  owner: UIPlacementOwnerRef;
  available: boolean;
  view?: string;
}

export function placementOwner(raw: Object | undefined): UIPlacementOwnerRef | undefined {
  const owner = raw as UIPlacementOwnerRef | undefined;
  return (owner?.kind === 'hub_public' || owner?.kind === 'assistant_private') &&
    typeof owner.hub_scope === 'string' && !!owner.hub_scope &&
    typeof owner.manager_id === 'string' && !!owner.manager_id ? owner : undefined;
}

export function samePlacementOwner(left: UIPlacementOwnerRef, right: UIPlacementOwnerRef): boolean {
  return left.kind === right.kind && left.hub_scope === right.hub_scope && left.manager_id === right.manager_id;
}

// An older Hub has no owner identity. A current Hub names its owner even when reads are offline.
export function publicPlacementAccess(hello: Record<string, Object>, hubScope: string): UIPlacementAccess | undefined {
  const owner = placementOwner(hello['ui_placements_owner']);
  if (owner?.kind !== 'hub_public' || owner.hub_scope !== hubScope || hello['hub_id'] !== hubScope) return undefined;
  const features = hello['features'];
  if (!Array.isArray(features) || !features.includes(UI_PLACEMENTS_FEATURE)) return { owner, available: false };
  return { owner, available: true, view: features.includes(ENTRY_PRESENTATION_FEATURE) ? ENTRY_PRESENTATION_FEATURE : '' };
}

export function decodePlacementLayout(raw: Record<string, Object> | undefined, expected: UIPlacementOwnerRef): UIPlacementLayout | undefined {
  const layout = raw?.['layout'] as UIPlacementLayout | undefined;
  const owner = placementOwner(layout?.owner);
  if (!layout || !owner || !samePlacementOwner(owner, expected) ||
    typeof layout.revision !== 'string' || !layout.revision || !Array.isArray(layout.baseline) ||
    !Array.isArray(layout.overrides)) return undefined;
  return layout;
}

// Decode the single protected-undo marker. It is usable only when its committed revision equals the
// current layout revision; an older Hub omits the member entirely and a concurrent edit leaves a stale
// marker that must not be exposed. The large previous image stays server-side and is never projected.
export function decodePlacementProtectedUndo(raw: Object | undefined, layoutRevision: string): UIPlacementProtectedUndo | undefined {
  const marker = raw as UIPlacementProtectedUndo | undefined;
  if (!marker || typeof marker.revision !== 'string' || marker.revision.length === 0 ||
    marker.revision !== layoutRevision) return undefined;
  const decoded: UIPlacementProtectedUndo = { revision: marker.revision };
  if (Array.isArray(marker.scopes)) {
    const scopes: string[] = [];
    for (const scope of marker.scopes as Object[]) {
      if (typeof scope === 'string' && scope.length > 0) scopes.push(scope);
    }
    if (scopes.length > 0) decoded.scopes = scopes;
  }
  if (typeof marker.preset_id === 'string' && marker.preset_id.length > 0) decoded.preset_id = marker.preset_id;
  return decoded;
}

export function decodePlacementRead(raw: Record<string, Object> | undefined, expected: UIPlacementOwnerRef): UIPlacementRead | undefined {
  const layout = decodePlacementLayout(raw, expected);
  const recommendation = raw?.['recommendation'] as UIPlacementRecommendation | undefined;
  if (!layout || !recommendation || !Array.isArray(recommendation.baseline)) return undefined;
  const read: UIPlacementRead = { layout, recommendation };
  const protectedUndo = decodePlacementProtectedUndo(raw?.['protected_undo'] as Object | undefined, layout.revision);
  if (protectedUndo) read.protectedUndo = protectedUndo;
  return read;
}
