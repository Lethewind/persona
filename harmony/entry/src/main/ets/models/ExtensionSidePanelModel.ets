import type { ClientModel } from './ClientModel';
import {
  ExtensionSidePanelCoordinator,
  parseSidePanelPlaces,
  sidePanelForExtension,
  sidePanelSubtitle
} from '../core/ExtensionSidePanel';
import type { ExtensionSidePanelPlace } from '../core/ExtensionSidePanel';
import { extensionCatalogueEvent, extensionSidePanelSlotsPath, hasExtensionSlots } from './Compatibility';
import type { ExtensionUINavigationEffect } from './ExtensionUI';
import { Wire } from './Wire';

/** Reactive HarmonyOS state holder wrapping `ExtensionSidePanelCoordinator` (#29519). */
@ObservedV2
export class ExtensionSidePanelModel {
  @Trace open: boolean = false;
  @Trace places: ExtensionSidePanelPlace[] = [];
  @Trace activePlace: ExtensionSidePanelPlace | undefined = undefined;
  @Trace stackDepth: number = 0;
  @Trace currentTitle: string = '';
  @Trace currentSubtitle: string = '';
  @Trace currentUiId: string = '';
  @Trace currentState: string = '';
  @Trace reloadRevision: number = 0;
  @Trace error: string = '';

  private coordinator: ExtensionSidePanelCoordinator = new ExtensionSidePanelCoordinator();
  private client: ClientModel | undefined;
  private owner: string = '';
  private refreshSeq: number = 0;
  private eventsOff: (() => void) | undefined;

  private sync(): void {
    const snap = this.coordinator.snapshot();
    this.open = snap.open;
    this.activePlace = snap.place;
    this.stackDepth = snap.stack.length;
    if (snap.place && snap.stack.length > 0) {
      const top = snap.stack[snap.stack.length - 1];
      this.currentUiId = top.uiId;
      this.currentState = top.state;
      this.currentTitle = top.title || snap.place.title;
      this.currentSubtitle = sidePanelSubtitle(snap.place.extensionName, this.currentTitle);
    } else {
      this.currentUiId = '';
      this.currentState = '';
      this.currentTitle = '';
      this.currentSubtitle = '';
    }
    this.error = this.coordinator.lastError;
  }

  bind(client: ClientModel): void {
    const nextOwner = JSON.stringify([client.profile.id, client.profile.manager, client.scope()]);
    if (this.client === client && this.owner === nextOwner) return;
    this.dispose();
    this.client = client;
    this.owner = nextOwner;
    this.coordinator.setOwner(nextOwner);
    this.places = [];
    this.sync();
    this.eventsOff = client.observeEvents((_payload: string, kind: string): void => {
      if (kind === 'hello') {
        Promise.resolve().then((): void => {
          if (this.client === client && this.owner === nextOwner) {
            this.refresh().catch(() => {});
          }
        });
        return;
      }
      if (extensionCatalogueEvent(kind)) {
        this.refresh().catch(() => {});
      }
    });
  }

  async refresh(): Promise<void> {
    const client = this.client;
    if (!client || !client.connected) return;
    const seq = ++this.refreshSeq;
    const generation = client.connectionGeneration();
    const scope = client.scope();
    const owner = this.owner;
    if (!hasExtensionSlots(client.features)) {
      this.places = [];
      this.coordinator.reconcilePlaces([], owner);
      this.sync();
      return;
    }
    try {
      const res = await client.repo().call(extensionSidePanelSlotsPath(client.features));
      if (seq !== this.refreshSeq || client !== this.client || owner !== this.owner || !client.owns(generation, scope)) return;
      const parsed = parseSidePanelPlaces(Wire.rows(res, 'ui'), owner);
      this.places = parsed;
      this.coordinator.reconcilePlaces(parsed, owner);
      this.sync();
    } catch (_) {
      if (seq === this.refreshSeq && client === this.client && owner === this.owner && client.owns(generation, scope)) {
        this.places = [];
        this.coordinator.reconcilePlaces([], owner);
        this.sync();
      }
    }
  }

  openPlace(place: ExtensionSidePanelPlace): boolean {
    const ok = this.coordinator.openPlace(place);
    this.sync();
    return ok;
  }

  close(): void {
    this.coordinator.close();
    this.sync();
  }

  retry(): void {
    if (!this.open) return;
    this.reloadRevision++;
  }

  toggleForExtension(extensionId: string, currentUiId: string = ''): boolean {
    const ok = this.coordinator.toggleForExtension(extensionId, currentUiId);
    this.sync();
    return ok;
  }

  updateState(state: string): void {
    this.coordinator.updateCurrentState(state);
    this.sync();
  }

  handleNavigation(effect: ExtensionUINavigationEffect): boolean {
    if (effect.kind === 'pop') {
      return this.pop();
    }
    if (effect.kind === 'extension') {
      const ok = this.coordinator.pushFrame(effect.uiId, effect.state, effect.title);
      this.sync();
      return ok;
    }
    return false;
  }

  pop(): boolean {
    const ok = this.coordinator.popFrame();
    this.sync();
    return ok;
  }

  sidePanelFor(extensionId: string, currentUiId: string = ''): ExtensionSidePanelPlace | undefined {
    return sidePanelForExtension(this.places, extensionId, currentUiId);
  }

  dispose(): void {
    this.refreshSeq++;
    this.eventsOff?.();
    this.eventsOff = undefined;
    this.client = undefined;
    this.owner = '';
    this.places = [];
    this.coordinator.setOwner('');
    this.sync();
  }
}
