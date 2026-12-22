import type { UIPlacementFormFactor } from '../core/UIPlacementProjection';
import { AgentWorkspace } from '../models/AgentWorkspace';
import { ClientModel } from '../models/ClientModel';
import { WorkingPeerOrder } from '../core/WorkingPeerOrder';
import { PersonaProject, ProjectCatalog, ProjectWorktree } from '../models/ProjectCatalog';
import { ResourceRow, Wire } from '../models/Wire';
import { WorktreeActions, WorktreeChange } from '../models/WorktreeActions';
import { ProjectsPage } from './ProjectsPage';
import { Colors } from '../design/Colors';
import { tr, trError } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { nativeEnvironment } from '../platform/NativeEnvironment';
import { HttpFailure } from '../platform/HubTransport';
import type { WorkspaceStorageItem } from '../core/AgentWorktree';
import { reclaimBlockerKey } from '../core/AgentWorktree';
import { PersonaStatusPill } from '../design/NormalizedPrimitives';

@ComponentV2
export struct AgentRepositoryRows {
  @Require @Param model: ClientModel;
  @Param placementFormFactor: UIPlacementFormFactor = 'compact';
  @BuilderParam pinnedRowActions?:(row:ResourceRow)=>void;
  @Require @Param workspace: AgentWorkspace;
  @Require @Param catalog: ProjectCatalog;
  @Require @Param rows: ResourceRow[];
  @BuilderParam rowActions:(row:ResourceRow,spaceName:string)=>void;
  @Event onOpen: (row: ResourceRow) => void = () => {};
  @Event onRoute: (kind: string, key: string) => void = () => {};
  @Event onChanged: (tree: ProjectWorktree, change: WorktreeChange) => void = () => {};

  aboutToAppear(): void {
    if (!this.catalog.loading) this.catalog.refresh(this.model).catch(() => {});
    this.updateSearch();
  }

  @Monitor('workspace.search', 'workspace.quickFilter', 'workspace.machineFilter', 'workspace.currentHubOnly')
  updateSearch(): void {
    this.catalog.agentBrowser.setSearch(this.workspace.search,JSON.stringify([this.workspace.quickFilter,this.workspace.machineFilter,this.workspace.currentHubOnly]));
  }

  private admits(group: string, manager: string, machine: string): boolean {
    if (!this.workspace.includesHub(group)) return false;
    const selected = this.workspace.machineFilter;
    return !selected || selected === JSON.stringify([group,manager,machine]) || selected === machine ||
      selected === [group,manager,machine].join('|') || selected === [manager,machine].join('|') || selected === [group,machine].join('|');
  }

  private workingOrder: WorkingPeerOrder | undefined;

  @Computed get visible(): PersonaProject[] {
    if (!this.workspace.isBoundTo(this.model)) return [];
    const next = new WorkingPeerOrder(JSON.stringify([this.model.scope(), this.filterIdentity]), this.workingOrder);
    const projects = this.catalog.agentDirectory(this.model,this.rows,this.workspace.quickFilter === 'all',this.workspace.search,
      (group:string,manager:string,machine:string):boolean => this.admits(group,manager,machine),
      next, (row: ResourceRow): number | undefined => this.workspace.workingPriority(row));
    this.workingOrder = next;
    return projects;
  }

  // ArkUI keeps a virtual ListItemGroup's children when their scoped keys overlap across filters.
  // Replace that group when the user's search scope changes; the controls and saved folds live above it.
  @Computed get filterIdentity(): string {
    return JSON.stringify([this.workspace.search,this.workspace.quickFilter,this.workspace.machineFilter,this.workspace.currentHubOnly]);
  }

  private admitsSession(row: ResourceRow): boolean {
    const parent = this.workspace.relations.root(row);
    return this.rows.some(candidate => candidate.key() === row.key()) ||
      !!parent && this.rows.some(candidate => candidate.key() === parent.key()) &&
      this.workspace.expandedChildren(parent).some(child => child.key() === row.key());
  }

  @Builder repositoryList() {
    ProjectsPage({ model:this.model, placementFormFactor:this.placementFormFactor, catalog:this.catalog, page:'agent_repositories', agentRepositories:this.visible, familyWorkspace:this.workspace,
      agentFilterActive:this.workspace.quickFilter !== 'all' || !!this.workspace.search.trim(),
      pinnedAgentActions:(row:ResourceRow)=>{if(this.admitsSession(row) && this.pinnedRowActions)this.pinnedRowActions(row);},
      agentActions:(row:ResourceRow,spaceName:string)=>{if(this.admitsSession(row))this.rowActions(row,spaceName);},
      isMuted:(row:ResourceRow):boolean => this.workspace.isMuted(row),
      onSession:(row:ResourceRow) => {
        if (this.admitsSession(row)) this.onOpen(row);
      },
      onProject:(key:string) => this.onRoute('project',key), onTree:(key:string) => this.onRoute('project_tree',key),
      onMachine:(tree:ProjectWorktree) => this.onRoute('machine_projects',JSON.stringify([tree.group,tree.manager,tree.machine])),
      onStart:(tree:ProjectWorktree) => this.onRoute('start',tree.key),
      onChanged:(tree:ProjectWorktree,change:WorktreeChange) => this.onChanged(tree,change),
      onRefresh:() => this.catalog.refresh(this.model) })
  }
  build() {
    ForEach([this.filterIdentity],(identity:string) => {
      this.repositoryList()
    },(identity:string):string => identity)
  }
}

@ComponentV2
export struct AgentRepositoryReclaimRows {
  @Require @Param model: ClientModel;
  @Require @Param workspace: AgentWorkspace;
  @Require @Param catalog: ProjectCatalog;

  private admits(group: string, manager: string, machine: string): boolean {
    if (!this.workspace.includesHub(group)) return false;
    const selected = this.workspace.machineFilter;
    return !selected || selected === JSON.stringify([group,manager,machine]) || selected === machine ||
      selected === [group,manager,machine].join('|') || selected === [manager,machine].join('|') || selected === [group,machine].join('|');
  }

  @Computed get reclaimMachines(): ResourceRow[] {
    if (!this.workspace.isBoundTo(this.model) || this.workspace.search.trim() || this.workspace.quickFilter !== 'all') return [];
    return this.model.directoryMachines.filter((row: ResourceRow) => {
      const owner = this.model.directoryOwnerFor(row);
      return !!owner && owner.connected && !owner.demo && owner.viewerRole === 'full' && row.state !== 'offline' && this.admits(row.group, row.manager, row.id);
    });
  }

  build() {
    // Emit a single ListItemGroup root so ArkUI List lays out reclaim controls reliably beneath ProjectsPage.
    ListItemGroup() {
      ForEach(this.reclaimMachines, (machine: ResourceRow) => {
        ListItem() {
          MachineWorkspaceReclaim({ owner: this.model.directoryOwnerFor(machine)!, machine: machine,
            onReclaimed: this.catalog.reclaimReceiver(this.model) })
        }
      }, (machine: ResourceRow): string => machine.key() + ':' + machine.title)
    }.width('100%').id('agents.reclaim.machines')
  }
}

@ComponentV2
struct MachineWorkspaceReclaim {
  @Require @Param owner: ClientModel;
  @Require @Param machine: ResourceRow;
  @Event onReclaimed: (owner: ClientModel, machine: string, path: string) => Promise<void> = async () => {};
  @Local private expanded: boolean = false;
  @Local private busy: boolean = false;
  @Local private items: WorkspaceStorageItem[] = [];
  @Local private partial: boolean = false;
  @Local private preview: WorkspaceStorageItem | undefined = undefined;
  @Local private retention: string = '';
  @Local private error: string = '';
  @Local private receipt: string = '';
  private ownsPreview?: () => boolean;
  private retentionRead?: () => boolean;
  private alive: boolean = false;
  private sequence: number = 0;

  aboutToAppear(): void { this.alive = true; }
  aboutToDisappear(): void { this.alive = false; this.reset(); }

  @Monitor('owner', 'owner.profile', 'owner.connected', 'owner.viewerRole', 'machine')
  reset(): void {
    this.sequence++; this.ownsPreview = undefined; this.retentionRead = undefined;
    this.expanded = false; this.busy = false; this.items = []; this.preview = undefined;
    this.retention = ''; this.error = ''; this.partial = false; this.receipt = '';
  }

  private ticket(): () => boolean {
    const seq = ++this.sequence, model = this.owner, scope = model.scope(), generation = model.connectionGeneration();
    const target = this.machine.key();
    return (): boolean => this.alive && this.expanded && seq === this.sequence && this.owner === model &&
      model.connected && model.owns(generation, scope) && this.machine.key() === target;
  }

  private async loadRetention(owner: ClientModel): Promise<void> {
    if (this.retentionRead) return;
    const scope = owner.scope(), epoch = owner.connectionGeneration(), target = this.machine.key();
    const current = (): boolean => this.retentionRead === current && this.alive && this.expanded && this.owner === owner &&
      owner.connected && owner.owns(epoch, scope) && this.machine.key() === target;
    this.retentionRead = current;
    try {
      const settings = await owner.repo().call('/api/v1/assistant', 'GET', {}, '', current);
      if (current()) this.retention = Wire.text(settings, 'manager') === owner.profile.manager ? Wire.text(settings, 'workspace_cleanup_retention') : '';
    } catch (_) { if (current()) this.retention = ''; }
    finally { if (this.retentionRead === current) this.retentionRead = undefined; }
  }

  private async load(): Promise<void> {
    this.busy = true; this.error = ''; this.preview = undefined;
    const current = this.ticket(), owner = this.owner, machine = this.machine.id;
    void this.loadRetention(owner);
    try {
      const inventory = await WorktreeActions.workspaceInventory(owner, machine, false);
      if (!current()) return;
      this.items = inventory.items; this.partial = inventory.partial;
    } catch (e) {
      if (current()) this.error = (e as Error).message;
    } finally { if (current()) this.busy = false; }
  }

  private async prepare(item: WorkspaceStorageItem): Promise<void> {
    if (this.busy || !this.expanded || !this.items.some((row: WorkspaceStorageItem) => row.id === item.id && row.path === item.path && row.eligible) || !item.eligible) return;
    this.busy = true; this.error = ''; this.preview = undefined;
    const current = this.ticket();
    try {
      const fresh = await WorktreeActions.workspaceInventory(this.owner, this.machine.id, true);
      if (!current()) return;
      this.items = fresh.items; this.partial = fresh.partial;
      const target = fresh.items.find((row: WorkspaceStorageItem) => row.id === item.id);
      if (!target || !target.eligible || !target.previewToken || target.path !== item.path || target.kind !== item.kind) {
        this.error = 'tree_preview_changed'; return;
      }
      this.ownsPreview = current; this.preview = target;
    } catch (e) { if (current()) this.error = (e as Error).message; }
    finally { if (current()) this.busy = false; }
  }

  private async confirm(item: WorkspaceStorageItem): Promise<void> {
    if (!this.alive || this.busy || !this.expanded || !this.preview || !this.ownsPreview?.() ||
        this.preview.id !== item.id || this.preview.previewToken !== item.previewToken) return;
    const target = this.preview, owner = this.owner, machine = this.machine.id;
    const notify = this.onReclaimed, scope = owner.scope(), epoch = owner.connectionGeneration();
    this.preview = undefined; this.busy = true; this.error = ''; this.receipt = '';
    const current = this.ticket();
    try {
      const result = await WorktreeActions.confirmWorkspaceReclaim(owner, machine, target);
      // Replacing a filtered list retires its panel, not the operation admitted by the owning catalog.
      if ((result.state === 'removed' || result.state === 'removed_unrecorded') && owner.connected && owner.owns(epoch, scope)) {
        void notify(owner, machine, target.path);
      }
      if (!current()) return;
      if (result.state === 'skipped') {
        this.receipt = this.blockerText(result.blocker) + ' · ' + target.path;
      } else {
        this.items = this.items.filter((row: WorkspaceStorageItem) => row.id !== target.id);
        this.receipt = this.workspaceText(result.state === 'removed_unrecorded' ? 'w44c_reclaimed_unrecorded' : 'w44c_reclaimed', target.path);
      }
      await this.load();
    } catch (e) {
      if (current()) {
        this.items = [];
        const message = (e as Error).message;
        this.error = message === 'result_unknown' || (e instanceof HttpFailure && e.resultUnknown)
          ? 'w44c_reclaim_unknown' : message;
      }
    } finally { if (current()) this.busy = false; }
  }

  private workspaceText(key: string, path: string): string {
    return tr(key).replace('{path}', (): string => path);
  }

  private blockerText(code: string): string {
    return tr(reclaimBlockerKey(code));
  }

  private retentionText(): string {
    if (this.retention === 'off') return tr('w44c_retention_off');
    if (this.retention === 'immediate') return tr('w44c_retention_immediate');
    return tr('w44c_retention').replace('{duration}', this.retention);
  }

  @Builder note(value: string) {
    Text(value).fontSize(Tokens.typeSize('secondary', nativeEnvironment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
      .fontColor(Colors.secondary).width('100%')
  }

  @Builder action(label: string, run: () => void) {
    Button(label, { type: ButtonType.Capsule })
      .fontSize(Tokens.typeSize('buttonSecondary', nativeEnvironment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
      .constraintSize({ minHeight: Tokens.touch }).accessibilityText(label).enabled(!this.busy).onClick(run)
  }

  build() {
    Column({ space: Tokens.gap }) {
      this.action(tr('w44c_workspace_cleanup').replace('{machine}', this.machine.title || this.machine.id), () => {
        if (this.expanded) this.reset();
        else { this.expanded = true; void this.load(); }
      })
      if (this.expanded) {
        if (this.retention) this.note(this.retentionText())
        if (this.receipt) this.note(this.receipt)
        if (this.busy) LoadingProgress().width(Tokens.symbol).height(Tokens.symbol)
        if (this.error) {
          this.note(trError(this.error))
          this.action(tr(this.error === 'w44c_reclaim_unknown' ? 'refresh' : 'retry'), () => { void this.load(); })
        }
        if (this.partial) this.note(tr('project_catalog_partial'))
        if (!this.busy && !this.error && !this.partial && !this.items.length) this.note(tr('w44c_no_workspaces'))
        ForEach(this.items, (item: WorkspaceStorageItem) => {
          Column({ space: Tokens.spaceXs }) {
            this.note(item.title || item.path)
            if (item.path !== item.title) this.note(item.path)
            PersonaStatusPill({ label: item.eligible ? tr('w44c_eligible') : this.blockerText(item.blocker),
              tone: item.eligible ? 'teal' : 'neutral' })
            if (item.eligible) {
              if (this.preview?.id === item.id) {
                this.note(this.workspaceText('w44c_confirm_reclaim', item.path))
                this.action(tr('cancel'), () => { this.preview = undefined; })
                this.action(tr('w44c_reclaim'), () => { void this.confirm(item); })
              } else {
                this.action(tr('w44c_preview'), () => { void this.prepare(item); })
              }
            }
          }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.inset)
            .backgroundColor(Colors.surface).borderRadius(Tokens.radiusCard)
        }, (item: WorkspaceStorageItem): string => [item.id, item.title, item.path, item.blocker,
          String(item.eligible), String(this.sequence)].map((part: string) => part.length + ':' + part).join(''))
      }
    }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.inset)
  }
}
