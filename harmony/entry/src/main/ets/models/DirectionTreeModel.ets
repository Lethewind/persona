import type { DirectionHome, DirectionNode, DirectionTreeData, DirectionTreeStatus } from '../core/Directions';
import {
  directionHasChildren,
  directionNodeForHome,
  directionTreePath,
  emptyDirectionTree,
  isDirectionsRouteMissing,
  parseDirectionTreeResponse
} from '../core/Directions';
import { HttpFailure } from '../platform/HubTransport';
import type { ClientModel } from './ClientModel';
import { deviceLook } from './DeviceLook';

/** One Hub projection shared by the sidebar and Directions sheet. */
@ObservedV2
export class DirectionTreeModel {
  @Trace directionTree: DirectionTreeData = emptyDirectionTree();
  @Trace directionTreeConversationHomes: boolean = false;
  @Trace directionTreeStatus: DirectionTreeStatus = 'idle';
  @Trace directionTreeError: string = '';
  @Trace expanded: string[] = [];

  private owner: ClientModel | undefined = undefined;
  private scope: string = '';
  private stopEvents: (() => void) | undefined = undefined;
  private pending: Promise<void> | undefined = undefined;
  private pendingGeneration: number = -1;
  private pendingTransport: Object | undefined = undefined;
  private sequence: number = 0;
  private requestedConversationHomes: boolean = false;
  private connected: boolean = false;

  sidebarConversationTreesEnabled(): boolean { return deviceLook.sidebarConversationTreeEnabled; }

  node(home: DirectionHome, id: string): DirectionNode | undefined {
    if (home !== 'pinned' && (!this.sidebarConversationTreesEnabled() || !this.directionTreeConversationHomes)) return undefined;
    return directionNodeForHome(this.directionTree, home, id);
  }

  runningConversationIds(): Set<string> | undefined {
    if (!this.sidebarConversationTreesEnabled()) return undefined;
    const ids = new Set<string>();
    if (this.directionTreeConversationHomes) {
      for (const node of this.directionTree.conversations) if (node.running) ids.add(node.id);
    }
    return ids;
  }

  isExpanded(home: DirectionHome, id: string): boolean {
    return this.expanded.includes(home + ':' + id);
  }

  toggle(home: DirectionHome, id: string): void {
    if (!directionHasChildren(this.node(home, id))) return;
    const key = home + ':' + id;
    this.expanded = this.expanded.includes(key) ? this.expanded.filter((item: string) => item !== key) : this.expanded.concat([key]);
  }

  preferenceChanged(): void {
    this.expanded = this.expanded.filter((key: string) => key.startsWith('pinned:'));
    void this.refreshDirectionTree(true);
  }

  bind(owner: ClientModel): void {
    const scope = owner.scope();
    if (this.owner !== owner || this.scope !== scope) {
      this.close();
      this.owner = owner;
      this.scope = scope;
      this.stopEvents = owner.observeEvents((_payload: string, type: string): void => {
        if (type === 'hello') {
          Promise.resolve().then((): void => {
            if (this.owner === owner && this.scope === scope) {
              void this.refreshDirectionTree(true);
            }
          });
          return;
        }
        if (type === 'directions') void this.refreshDirectionTree(true);
      });
    }
    const reconnected = owner.connected && !this.connected;
    this.connected = owner.connected;
    if (this.connected) void this.refreshDirectionTree(reconnected);
  }

  close(): void {
    this.stopEvents?.();
    this.stopEvents = undefined;
    this.owner = undefined;
    this.scope = '';
    this.connected = false;
    this.sequence++;
    this.pending = undefined;
    this.pendingGeneration = -1;
    this.pendingTransport = undefined;
    this.directionTree = emptyDirectionTree();
    this.directionTreeConversationHomes = false;
    this.directionTreeStatus = 'idle';
    this.directionTreeError = '';
    this.expanded = [];
  }

  refreshDirectionTree(invalidate: boolean = false): Promise<void> {
    const owner = this.owner;
    if (!owner || !owner.connected || this.scope !== owner.scope()) return Promise.resolve();
    const repo = owner.repo();
    if (!repo.isDefaultManager()) {
      this.directionTreeStatus = 'unsupported';
      return Promise.resolve();
    }
    const conversationHomes = this.sidebarConversationTreesEnabled();
    const generation = owner.connectionGeneration(), scope = this.scope, transport = repo.transport;
    if (
      !invalidate &&
      this.pending &&
      this.requestedConversationHomes === conversationHomes &&
      this.pendingGeneration === generation &&
      this.pendingTransport === transport
    ) {
      return this.pending;
    }

    this.requestedConversationHomes = conversationHomes;
    this.pendingGeneration = generation;
    this.pendingTransport = transport;
    const sequence = ++this.sequence;
    const current = (): boolean => this.owner === owner && owner.owns(generation, scope) && owner.connected &&
      owner.repo() === repo && repo.transport === transport && sequence === this.sequence &&
      conversationHomes === this.sidebarConversationTreesEnabled();

    this.directionTreeStatus = 'loading';
    this.directionTreeError = '';
    const read = repo.call(directionTreePath(conversationHomes)).then((result: Record<string, Object>): void => {
      if (!current()) return;
      if (!Array.isArray(result['directions'])) {
        this.markUnsupported();
        return;
      }
      const tree = parseDirectionTreeResponse(result);
      this.directionTree = conversationHomes ? tree : { directions: tree.directions, conversations: [] };
      this.directionTreeConversationHomes = conversationHomes;
      this.directionTreeStatus = 'ready';
    }).catch((error: Error): void => {
      if (!current()) return;
      if (error instanceof HttpFailure && isDirectionsRouteMissing(error.status, error.code)) {
        this.markUnsupported();
        return;
      }
      this.directionTreeError = error.message || 'failed';
      this.directionTreeStatus = 'error';
    }).finally((): void => {
      if (sequence === this.sequence) {
        this.pending = undefined;
        this.pendingGeneration = -1;
        this.pendingTransport = undefined;
      }
    });
    this.pending = read;
    return read;
  }

  private markUnsupported(): void {
    this.directionTree = emptyDirectionTree();
    this.directionTreeConversationHomes = false;
    this.directionTreeStatus = 'unsupported';
  }
}
