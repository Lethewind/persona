import { nativeMeetingServices, NativeMeetingServices } from '../platform/NativeMeetingServices';
import { SessionSpace, SessionSpaceTab, sessionSpace, worktreeForSessionSpace } from './SessionSpace';
import { phoneSettingsLink, pushPhoneSetting } from '../core/PhoneSettingsNavigation';
import { InboxSourcesNavigation } from './InboxSources';
import { WorktreeChange } from './WorktreeActions';
import { ProjectCatalog, ProjectWorktree, PersonaProject } from './ProjectCatalog';
import { util } from '@kit.ArkTS';
import { ExtensionNavigation, ExtensionNavigationEntry } from './ExtensionNavigation';
import { resolveInChatScreenMode } from '../core/SupervisionFleet';
import { DemoRepository } from './DemoRepository';
import { NavigationContext } from './NavigationContext';
import { readerLink, readerHost } from '../platform/ReaderLink';
import { ClientModel, client, SideLandingTarget } from './ClientModel';
import { parseMemoryDreamSource } from '../core/MemoryDreaming';
import { ResourceRow, Wire } from './Wire';
import { Tokens } from '../design/Tokens';
import type { RelatedReadingPosition } from '../core/ConversationReading';
import { AgentWorkspace } from './AgentWorkspace';
import { mainConversationData } from '../core/DefaultConversation';
import { tr } from '../design/Strings';
import { isAdminSettingsPage, resolvePeerIndex, resolveSettingsLabelKey } from '../core/ShellRouteState';
import { resolveSettingsRouteTarget } from '../core/LabsSettings';
import type { InboxWorkspaceTab } from '../core/InboxHistoryTab';
import { parseInboxHistoryRoute } from '../core/InboxHistoryTab';
import { isHubPageHidden, parseHiddenHubPages } from '../core/HubModules';
import { harmonySpaceForPageKey, isCanonicalPageHidden } from '../core/SidebarNavigation';
import { isPhoneConnectorSettingsLink } from '../core/ExtensionLinks';
import { sessionDisplayTitle } from '../core/SessionNaming';
import { parseXiaoYiUri } from '../core/XiaoYiRoutes';
import { assistantCardResource } from './AssistantCardLinks';

const sectionSpaces: readonly string[] = ['persona', 'agents', 'inbox', 'settings', 'projects', 'todo', 'knowledge', 'health', 'devices', 'schedules', 'recordings', 'applications', 'overview', 'resources'];

interface ShellRoutesHost {
  model: () => ClientModel;
  wide: () => boolean;
  showSheet: () => boolean;
  fullscreenComputer: () => string;
  consumeContinuation: () => void;
  consumeShareHandoff: () => void;
  consumeXiaoYiRoute: () => void;
  dismissChatActions: () => void;
  openSheet: (kind: string, mode?: string, address?: string) => void;
  openTerminalsFor: (row: ResourceRow) => void;
  prepareAgent: (todo?: ResourceRow, tree?: ProjectWorktree, keepForward?: boolean, current?: () => boolean) => void;
  agentMachineOnline: (row: ResourceRow) => boolean;
  collapseRail: () => void;
  closeMore: () => void;
  closeChatPickers: () => void;
  releaseTerminalMachine: (id: string) => void;
  openStorage: (row: ResourceRow) => void;
  showToast: (message: string) => void;
  openNavigationOrder: () => void;
  openStandingAuth: () => void;
  openPushIntercepts: () => void;
  openOwnerApproval: () => void;
  openTokenUsage: () => void;
  openWeeklyReview: () => void;
}

// A window owns its navigation stacks, detail model, and modal destinations together.
// Read platform state through the host so a delayed route never uses the previous layout.
@ObservedV2
export class ShellRoutes {
  @Trace detailModel: ClientModel = client.windowModel();
  @Trace chatReady: boolean = true;
  @Trace detailRoute: string = '';
  @Trace detailSelection: string = '';
  private detailOwner: ClientModel | undefined;
  @Trace extensionTitle: string = '';
  @Trace todoTitle: string = '';
  @Trace applications: ExtensionNavigation = new ExtensionNavigation();
  @Trace shownName: string = '';
  @Trace phonePath: string[] = [];
  @Trace phoneParam: string = '';
  @Trace shownParam: string = '';
  routeRevision: number = 0;
  @Trace stack: NavPathStack = new NavPathStack();
  @Trace screenGeneration: number = 0;
  @Trace screenPhonePresentationToken: number = 0;
  private extensionInstanceSequence: number = 0;
  @Trace inChatScreenRow: ResourceRow | undefined = undefined;
  @Trace inChatScreenSession: ResourceRow | undefined = undefined;
  @Trace inChatScreenOpen: boolean = false;
  @Trace drawerSearching: boolean = false;
  @Trace chatSearchShown: boolean = false;
  @Trace startSearchInAgents: boolean = false;
  @Trace pendingSearchHit: string = '';
  pendingSearchTarget: string = '';
  rowVisibility: Map<string, number> = new Map();
  @Trace readerAddress: string = '';
  @Trace readerTitle: string = '';
  @Trace readerShown: boolean = false;
  @Trace settingsPage: string = '';
  @Trace inboxSourcesNav:InboxSourcesNavigation=new InboxSourcesNavigation();
  @Trace inboxTabRequest: InboxWorkspaceTab = 'inbox';
  @Trace inboxTabRequestSeq: number = 0;
  @Trace inboxHistoryFocusId: string = '';
  @Trace inboxActiveTab: InboxWorkspaceTab = 'inbox';
  @Trace computerAutoUnlock: boolean = false;
  @Trace computerFromSession: ResourceRow | undefined = undefined;
  @Trace activeChild: string = '';
  @Trace projectRootRevision: number = 0;
  @Trace projectCatalog: ProjectCatalog = new ProjectCatalog();
  @Trace agentWorkspace: AgentWorkspace = new AgentWorkspace(undefined,'repo');
  @Trace spacesShown: boolean = false;
  @Trace phoneSettingsShown: boolean = false;
  @Trace phoneSettingsTrail: string[] = [];
  @Computed get phoneSettingsPage(): string { return this.phoneSettingsTrail[this.phoneSettingsTrail.length - 1] || ''; }
  @Trace phoneSettingsQuery: string = '';
  phoneSettingsDepth: number = -1;
  private phoneSettingsOwner: string = '';
  private phoneSettingsReturnRoute: string = 'settings';
  @Trace phoneSettingsMachine: ResourceRow | undefined = undefined;
  private defaultMainAttempt: string = '';
  navigationRestoredScope: string = '';
  navigationIntent: number = 0;
  private mainReadWaiters: (() => void)[] = [];
  private defaultMainPending: boolean = false;
  private creatingConversations: Set<string> = new Set();
  paths: Map<string, NavPathStack> = new Map();
  private previousPrimary: number = 0;
  activeScope: string = '';
  private restoring: number = 0;
  @Trace pendingInboxHandoff: string = '';
  @Trace meetingServices:NativeMeetingServices=nativeMeetingServices;
  @Trace activityRow: ResourceRow | undefined = undefined;
  @Trace activityVisible: boolean = false;
  @Trace quickPaletteOpen: boolean = false;
  @Trace directionPermissionsVisible:boolean=false;
  directionPermissionsTarget:string='';

  private readonly host: ShellRoutesHost;

  constructor(host: ShellRoutesHost) {
    this.host = host;
  }

  private get model(): ClientModel { return this.host.model(); }
  private get fullscreenComputer(): string { return this.host.fullscreenComputer(); }
  private get showSheet(): boolean { return this.host.showSheet(); }
  private wide(): boolean { return this.host.wide(); }
  private peer(): number { return resolvePeerIndex(this.model.section); }

  mainDestination(name: string, param: Object): boolean {
    if (name !== 'conversation') return false;
    const row = this.routeRow(param);
    return name === 'conversation' && Wire.bool(row.data(), 'navigation_root') && row.id === this.model.mainId && (!row.group || row.group === this.model.profile.id) &&
      (!row.manager || row.manager === this.model.profile.manager) && (!this.model.mainMachineId || row.machine === this.model.mainMachineId);
  }
  projectPlace(): boolean {
    return this.model.section === 4;
  }
  consumeMeetingReminder():void {
    if (!this.meetingServices.pendingOpen || !this.model.ready || !this.model.profile.id || this.navigationRestoredScope!==this.model.scope()) return;
    this.meetingServices.pendingOpen=false; this.spacesShown=false;
    if (this.stack.getAllPathName().slice(-1)[0]!=='recordings') this.pushPlace('recordings','');
  }
  consumeProjectLaunch(): void {
    if (!this.model.projectsRequested || !this.model.ready || !this.model.profile.id || this.navigationRestoredScope !== this.model.scope()) return;
    this.model.projectsRequested = false; this.projectRootRevision++;
    this.navigationIntent++; this.spacesShown = false;
    if (this.model.section !== 4) this.changeSection(4);
    this.stack.clear(); this.savePath(); this.projectCatalog.refresh(this.model);
  }
  openProjects(): void {
    this.navigationIntent++; this.spacesShown = false;
    if (!this.projectPlace()) this.changeSection(4);
    else { this.stack.clear(); this.savePath(); }
    this.projectCatalog.refresh(this.model);
  }
  pushPlace(name: string, key: string): void {
    this.stack.pushPath({ name: name, param: key }); this.savePath();
  }
  browsePeer(index: number): void {
    if (index !== 0 && index !== 1) return;
    this.spacesShown = false; this.host.closeMore();
    if (this.model.section !== index) this.changeSection(index);
    if (index === 1) this.ensureAgentWorkspace();
    else if (!this.stack.size()) this.openMain();
  }
  private syncPhonePath():void {
    this.phonePath = this.stack.getAllPathName().slice();
    const param: Object = this.phonePath.length ? this.stack.getParamByIndex(this.phonePath.length-1) as Object : '';
    this.phoneParam = typeof param === 'string' ? param : '';
  }
  @Computed get phoneTop():string { return this.phonePath[this.phonePath.length-1] || ''; }
  showAllChats(agents:boolean): void {
    this.startSearchInAgents = agents; this.drawerSearching = false;
    if (agents) this.spacesShown = false;
    this.chatSearchShown = true;
  }
  private hitIdentity(row:ResourceRow):string {
    return JSON.stringify([this.model.scope(),row.group || this.model.profile.id,row.manager || this.model.profile.manager,row.kind,row.machine,row.id]);
  }
  searchHitFor(param:Object):string {
    return this.pendingSearchHit && this.pendingSearchTarget === this.hitIdentity(this.routeRow(param)) ? this.pendingSearchHit : '';
  }
  decisionToolFor(param: Object): string | undefined {
    const data = this.routeRow(param).data();
    return typeof data['navigation_decision_tool'] === 'string' ? Wire.text(data,'navigation_decision_tool') : undefined;
  }
  openPickedChat(row:ResourceRow,hit:string = ''): void {
    this.pendingSearchHit = hit; this.pendingSearchTarget = hit ? this.hitIdentity(row) : '';

    this.host.closeMore(); this.spacesShown = false; this.drawerSearching = false; this.chatSearchShown = false;
    this.host.closeChatPickers();
    const section = row.kind === 'session' ? 1 : 0;
    if (this.model.section !== section) this.changeSection(section);
    this.stack.clear();
    this.openRow(row, true);
  }
  @Computed get phoneToolParent(): string {
    const parent = this.phonePath.length - 2;
    if (this.phoneTop !== 'tools' || parent < 0 || this.phonePath[parent] !== 'session') return '';
    const value: Object = this.stack.getParamByIndex(parent) as Object;
    if (typeof value !== 'string') return '';
    return this.routeRow(value).key() === this.routeRow(this.phoneParam).key() ? value : '';
  }
  phonePageName():string {
    if (this.phoneToolParent) return this.chatTitle(this.phoneToolParent);
    if (this.phoneTop) return this.destinationTitleText(this.phoneTop,this.phoneParam);
    return tr(this.model.section === 4 ? 'projects' : this.model.section === 1 ? 'agents' : 'persona');
  }
  @Computed get phoneSessionSpace():SessionSpace {
    const name = this.phoneTop;
    if ((name !== 'session' && !this.phoneToolParent) || this.activeChild !== this.childKey(name,this.phoneParam) ||
      !this.targetReady(name,this.phoneParam) || !this.detailModel.connected) return new SessionSpace();
    const owner = this.detailModel;
    return sessionSpace(owner.selected,owner.sessions,this.projectCatalog.projects,owner.profile.id,owner.profile.manager);
  }
  switchSessionTab(key:string,from:string,id:string):void {
    const space = this.phoneSessionSpace;
    if (!key || key !== space.key || from !== space.current || id === from || !this.stack.size()) return;
    const tab = space.tabs.find((item:SessionSpaceTab): boolean => item.id === id);
    if (!tab) return;
    const top = this.stack.size()-1;
    const parent = this.phoneToolParent, name = parent ? 'tools' : 'session';
    if (this.stack.getAllPathName()[top] !== name || this.stack.getParamByIndex(top) !== this.phoneParam) return;
    const old = this.routeRow(parent || this.phoneParam), target = this.routeTarget(tab.row,Wire.bool(old.data(),'navigation_root'));
    target.group = this.detailModel.profile.id; target.manager = this.detailModel.profile.manager;
    if (this.model.section === 4) this.projectCatalog.browser.selectedSession = target.key();
    this.pendingSearchTarget = ''; this.pendingSearchHit = ''; this.chatReady = false; this.detailRoute = '';
    if (parent) this.stack.pop(false);
    this.stack.replacePath({name:'session',param:JSON.stringify(target)},false);
    this.savePath();
  }
  async openSessionSpace(key: string): Promise<void> {
    if (!key || key !== this.phoneSessionSpace.key) return;
    const origin = this.childKey(this.phoneTop, this.phoneParam);
    const selected = this.phoneSessionSpace.current;
    const owner = this.model, scope = owner.scope(), generation = owner.connectionGeneration();
    if (!worktreeForSessionSpace(this.phoneSessionSpace, this.projectCatalog.projects)) await this.projectCatalog.refresh(owner);
    const live = this.phoneSessionSpace;
    if (!owner.owns(generation, scope) || this.activeChild !== origin || key !== live.key || live.current !== selected) return;
    const tree = worktreeForSessionSpace(live, this.projectCatalog.projects);
    if (tree) this.pushPlace('project_tree', tree.key);
  }
  returnToPhoneSettings(): boolean {
    if (this.phoneSettingsDepth < 0 || this.stack.size() !== this.phoneSettingsDepth + 1 || this.stack.getAllPathName()[this.stack.size() - 1] !== this.phoneSettingsReturnRoute ||
      this.phoneSettingsOwner !== this.model.scope() || this.wide()) return false;
    this.phoneSettingsDepth = -1; this.stack.pop(); this.savePath();
    this.spacesShown = true; this.phoneSettingsShown = true; return true;
  }
  phoneBack(): void {
    if (!this.stack.size() || this.returnToPhoneSettings()) return;
    this.detailModel.releaseTerminal();
    if (this.model.section >= 2 && this.model.section !== 4 && this.stack.size() === 1) this.changeSection(this.previousPrimary);
    else { this.stack.pop(); this.savePath(); }
  }
  startFromPlace(): void {
    if (this.projectPlace()) {
      const list = this.stack.getAllPathName(), pos = list.lastIndexOf('project_tree');
      const tree = pos >= 0 ? this.projectCatalog.tree(this.stack.getParamByIndex(pos) as string) : undefined;
      this.host.prepareAgent(undefined, tree?.canStart ? tree : undefined);
    } else if (this.peer() === 1) this.host.openSheet('newagent');
    else this.newConversation();
  }
  parentIndexes():number[] {
    const levels:number[] = [];
    for (let i=this.stack.size()-2; i>=0; i--) levels.push(i);
    return levels;
  }
  selectPeer(index: number): void {
    if (index === this.model.section) return;
    this.spacesShown = false; this.changeSection(index);
    if (index === 0) this.ensureMainDestination();
  }
  ensureAgentWorkspace(): void {
    if (!this.agentWorkspace.isBoundTo(this.model)) this.agentWorkspace.open(this.model, this.peer() === 1).catch((): void => {});
  }
  ensureMainDestination(): void {
    if (!this.model.ready || !this.model.connected || this.model.section !== 0 || this.navigationRestoredScope !== this.model.scope() || this.showSheet || this.spacesShown || this.stack.size() || this.defaultMainPending || this.creatingConversations.has(JSON.stringify([this.model.scope(), this.model.connectionGeneration()]))) return;
    const attempt = JSON.stringify([this.model.scope(), this.model.connectionGeneration(), this.model.mainId, this.model.mainMachineId]);
    if (attempt === this.defaultMainAttempt) return;
    this.defaultMainAttempt = attempt; this.resolveMainDestination();
  }
  private async resolveMainDestination(): Promise<void> {
    if (this.defaultMainPending || !this.model.connected) return;
    const owner = this.model, repo = owner.repo(), generation = owner.connectionGeneration(), scope = owner.scope();
    const stack = this.stack, revision = this.routeRevision, selected = owner.selected.key(), section = owner.section, intent = this.navigationIntent;
    const names = stack.getAllPathName(), pathStamp = JSON.stringify(names.map((name: string, index: number): Object[] => [name, stack.getParamByIndex(index) as Object]));
    const valid = (): boolean => this.model === owner && owner.connected && owner.owns(generation, scope) && owner.repo() === repo && this.stack === stack &&
      this.routeRevision === revision && this.navigationIntent === intent && !this.showSheet && !this.spacesShown && owner.section === section && owner.selected.key() === selected &&
      JSON.stringify(stack.getAllPathName().map((name: string, index: number): Object[] => [name, stack.getParamByIndex(index) as Object])) === pathStamp;
    this.defaultMainPending = true;
    try {
      const response = await repo.call('/api/v1/assistant');
      if (!valid()) return;
      const data = mainConversationData(response);
      if (!data) return;
      const row = ResourceRow.from(data as Object as Record<string, Object>, 'conversation');
      row.group = owner.profile.id; row.manager = owner.profile.manager;
      if (!valid()) return;
      owner.mainId = row.id; owner.mainMachineId = row.machine;
      this.pushChat(row);
      this.defaultMainAttempt = JSON.stringify([owner.scope(), generation, owner.mainId, owner.mainMachineId]);
    } catch (error) { if (valid()) owner.reportError(error as Error); }
    finally { this.defaultMainPending = false; const waiting = this.mainReadWaiters; this.mainReadWaiters = []; waiting.forEach((resolve: () => void): void => resolve()); if (scope !== this.model.scope() || generation !== this.model.connectionGeneration()) this.ensureMainDestination(); }
  }
  openAssistantCard(itemId: string, kind: string): void {
    const source = this.detailModel.selected;
    if (!itemId || !this.activeChild || !['conversation', 'session'].includes(source.kind)) return;
    const row = NavigationContext.rowFrom(JSON.stringify(source));
    const data = row.data(); data['assistant_item_id'] = itemId; data['assistant_item_kind'] = kind; row.raw = JSON.stringify(data);
    this.stack.pushPath({ name: 'assistant', param: JSON.stringify(row) }); this.savePath();
  }
  openXiaoYiQuick(): void {
    if (this.wide() && this.model.profile.id) {
      this.openSettings('phone_xiaoyi');
    } else {
      this.phoneSettingsQuery = '';
      this.phoneSettingsTrail = pushPhoneSetting([], 'phone_xiaoyi');
      if (this.model.profile.id && !this.wide()) this.spacesShown = true;
      this.phoneSettingsShown = true;
    }
  }
  openPhoneConnectorSettings(): void {
    this.spacesShown = false;
    this.phoneSettingsShown = false;
    this.phoneSettingsDepth = -1;
    this.openSettings('phone');
  }
  onConversationDeleted(deletedId: string): void {
    if ((this.detailModel.selected.session || this.detailModel.selected.id) === deletedId) void this.openMain();
  }
  onMachineRemoved(removedId: string): void {
    if (this.phoneSettingsMachine?.id === removedId) this.phoneSettingsMachine = undefined;
    this.host.releaseTerminalMachine(removedId);
    if (this.detailModel.selected.machine === removedId) { this.detailModel.hideConversation(); this.detailModel.selected = new ResourceRow(); }
    if (this.shownName === 'machine_agents' && this.routeRow(this.shownParam).id === removedId) { this.stack.pop(); this.savePath(); }
    if ((this.shownName === 'session' || this.shownName === 'tools') && this.routeRow(this.shownParam).machine === removedId) void this.openMain();
    this.model.refresh().catch((): void => {});
  }
  openReader(address: string, manager: string = ''): void {
    if (isPhoneConnectorSettingsLink(address)) { this.openPhoneConnectorSettings(); return; }
    const historyRoute = parseInboxHistoryRoute(address);
    if (historyRoute) {
      if (historyRoute.tab === 'history') this.openInboxHistory(historyRoute.focus || ''); else this.openSpace('inbox');
      return;
    }
    const xiaoYiRoute = parseXiaoYiUri(address);
    if (xiaoYiRoute) {
      if (xiaoYiRoute.dest === 'inbox_history') { this.openInboxHistory(xiaoYiRoute.focus || ''); return; }
      if (xiaoYiRoute.dest === 'inbox') { this.openSpace('inbox'); return; }
      if (!xiaoYiRoute.manager && manager) xiaoYiRoute.manager = manager;
      this.model.pendingXiaoYiRoute = JSON.stringify(xiaoYiRoute); this.host.consumeXiaoYiRoute(); return;
    }
    const cardRow = assistantCardResource(address, this.model.profile.id,
      manager || this.model.selected.manager || this.model.profile.manager, this.model.sessions.concat(this.model.conversations));
    if (cardRow) {
      if (!cardRow.title) cardRow.title = tr(cardRow.kind === 'todo' ? 'todos' : cardRow.kind === 'knowledge' ? 'knowledge' : cardRow.kind === 'conversation' ? 'main_chat' : 'agents');
      void this.openLinkedResource(cardRow); return;
    }
    const safe = readerLink(address);
    if (safe) { this.readerAddress = safe; this.readerTitle = readerHost(safe); this.readerShown = true; }
  }
  async restoreScope(): Promise<void> {
    const scope = this.model.scope(); if (scope === this.activeScope) return;
    this.activeScope = scope; this.stack = this.paths.get(scope + ':' + this.model.section) || new NavPathStack(); this.navigationRestoredScope = ''; this.rowVisibility.clear(); const epoch = ++this.restoring, intent = this.navigationIntent; this.syncPhonePath();
    let view: Record<string, Object>;
    try { view = Wire.parse(await this.model.loadView('navigation')); }
    catch (_) { if (epoch === this.restoring && scope === this.model.scope()) { this.activeScope = ''; this.model.error = 'cache_unavailable'; } return; }
    if (epoch !== this.restoring || scope !== this.model.scope()) return;
    if (intent === this.navigationIntent) this.model.section = Math.max(0, Math.min(sectionSpaces.length - 1, Wire.number(view, 'section')));
    Wire.rows(view, 'tabs').forEach((tab: Record<string, Object>): void => {
      const key = scope + ':' + Wire.number(tab, 'index');
      if (!this.paths.has(key)) { const stack = new NavPathStack();
        Wire.rows(tab, 'routes').forEach((route: Record<string, Object>, index: number): void => {
          const name = Wire.text(route, 'name'); let param = Wire.text(route, 'param');
          if (index === 0 && ['session', 'conversation'].includes(name)) { const row = this.routeRow(param), data = row.data(); data['navigation_root'] = true; row.raw = JSON.stringify(data); param = JSON.stringify(row); }
          stack.pushPath({ name: name, param: param }, false);
        });
        this.paths.set(key, stack);
      }
    });
    this.stack = this.paths.get(scope + ':' + this.model.section) || new NavPathStack();
    this.paths.set(scope + ':' + this.model.section, this.stack); this.syncPhonePath();
    this.navigationRestoredScope = scope;
    if (this.meetingServices.pendingOpen && this.model.ready) { this.consumeMeetingReminder(); return; }
    if (this.model.projectsRequested && this.model.ready) { this.consumeProjectLaunch(); return; }
    if (this.model.pendingXiaoYiRoute && this.model.ready) { this.host.consumeXiaoYiRoute(); return; }
    if (this.model.ready && typeof this.model.hasPendingShareHandoff === 'function' && this.model.hasPendingShareHandoff()) { this.host.consumeShareHandoff(); return; }
    if (this.model.pendingContinuation && this.model.ready) { this.host.consumeContinuation(); return; }
    if (intent !== this.navigationIntent) this.savePath();
    if (this.model.section === 2 && !this.model.inboxPageVisible() || this.model.section === 5 && !this.model.todosPageVisible() || this.model.section === 6 && !this.model.knowledgePageVisible()) {
      this.openSpace('persona');
      return;
    }
    if (!this.stack.size() && this.model.section === 0 && this.model.startPageKey && this.model.startPageKey !== 'persona') {
      if (this.model.startPageKey.startsWith('p:')) {
        const rest = this.model.startPageKey.slice(2);
        const slash = rest.indexOf('/');
        const extId = slash > 0 ? rest.slice(0, slash) : '';
        const uiId = slash > 0 && slash < rest.length - 1 ? rest.slice(slash + 1) : '';
        if (extId && uiId && !isHubPageHidden(this.model.startPageKey, this.model.sidebarConfig, this.model.demo) &&
          this.applications.allows(this.model.profile.id, this.model.profile.manager, extId, uiId)) {
          this.ensureMainDestination();
          this.openExtension(this.model, extId, uiId, uiId, '', Wire.payload([], []), extId, uiId);
          return;
        }
      }
      const startSpace = harmonySpaceForPageKey(this.model.startPageKey);
      if (startSpace && startSpace !== 'persona' &&
        !isCanonicalPageHidden(this.model.startPageKey, this.model.sidebarPagesConfig(), parseHiddenHubPages(this.model.sidebarConfig), this.model.demo)) {
        if (startSpace === 'notifications') {
          this.openInboxHistory();
          return;
        }
        if (startSpace === 'token_usage') {
          this.openSpace('resources');
          return;
        }
        if (['agents', 'inbox', 'projects', 'todo', 'knowledge', 'health', 'devices', 'schedules', 'recordings', 'applications', 'overview', 'resources'].includes(startSpace)) {
          this.openSpace(startSpace);
          return;
        }
      }
    }
    if (this.model.section === 2 && !this.stack.size()) this.openResources('inbox');
    else if (this.model.section === 3 && !this.stack.size()) this.openSettingsRoot();
    else if (this.model.section === 4) this.projectCatalog.refresh(this.model);
    else if (this.model.section >= 5 && !this.stack.size()) this.showPlaceRoot(this.model.section);
    else this.ensureMainDestination();
  }
  consumeNotification(): void {
    if (!this.model.notificationTarget) return;
    const row = this.routeRow(this.model.notificationTarget); this.model.notificationTarget = '';
    if (!Wire.bool(row.data(), 'archived') && !this.model.sessions.concat(this.model.conversations).some((item: ResourceRow): boolean => item.key() === row.key())) return;
    this.spacesShown = false; this.phoneSettingsShown = false; this.chatSearchShown = false;
    this.changeSection(row.kind === 'conversation' ? 0 : 1); this.openRow(row, false);
  }
  consumePairingLink(): void {
    const link = this.model.pairingLink;
    if (!link) return;
    this.model.pairingLink = '';
    this.host.openSheet('connect', 'manual', link);
  }
  savePath(): void {
    if (this.activeScope !== this.model.scope()) this.restoreScope();
    this.syncPhonePath(); this.navigationIntent++;
    const child = this.projectCatalog.createdSelection;
    if (child && !this.phonePath.some((name: string, i: number): boolean => name === 'project_tree' && this.stack.getParamByIndex(i) === child.key)) {
      this.projectCatalog.createdSelection = undefined;
    }
    const key = this.model.scope() + ':' + this.model.section;
    if (this.navigationRestoredScope === this.model.scope() || this.stack.size() || this.paths.has(key)) this.paths.set(key, this.stack);
    const tabs: Record<string, Object>[] = [];
    for (let index = 0; index < sectionSpaces.length; index++) { const stack = this.paths.get(this.model.scope() + ':' + index);
      const routes: Record<string, Object>[] = [];
      stack?.getAllPathName().forEach((name: string, position: number): number => routes.push(Wire.payload(['name', 'param'], [name, stack.getParamByIndex(position) as string || ''])));
      tabs.push(Wire.payload(['index', 'routes'], [index, routes]));
    }
    if (this.navigationRestoredScope !== this.model.scope()) return;
    this.model.saveView('navigation', JSON.stringify(Wire.payload(['section', 'tabs'], [this.model.section, tabs]))).catch((): void => { this.model.error = 'failed'; });
  }
  changeSection(index: number): void {
    this.pendingInboxHandoff = ''; this.savePath(); this.routeRevision++; this.activeChild = ''; this.shownName = ''; this.chatReady = false; this.detailRoute = ''; this.detailModel.hideConversation(); this.model.releaseTerminal(); this.model.section = index; this.stack = this.paths.get(this.model.scope() + ':' + index) || new NavPathStack();
    if (index === 1 && this.wide() && !this.stack.size() && this.model.sessions.length) this.openRow(this.model.sessions[0]);
    if (index === 2) this.model.listResources('inbox'); this.savePath();
  }
  private routeTarget(row: ResourceRow, root: boolean): ResourceRow {
    const copy = NavigationContext.rowFrom(JSON.stringify(row));
    if (copy.kind === 'session' || copy.kind === 'conversation') { const data = copy.data(); data['navigation_root'] = root; copy.raw = JSON.stringify(data); }
    return copy;
  }
  openRow(row: ResourceRow, root: boolean = true): void {
    const resolved = row.kind === 'session' && typeof this.model.resolveEngineSwitchHome === 'function'
      ? this.model.resolveEngineSwitchHome(row)
      : row;
    const name = NavigationContext.destination(resolved);
    this.chatReady = false; this.detailRoute = '';
    if (resolved.kind === 'session') { this.relatedAnchors.clear(); this.stack.clear(); }
    const target = this.routeTarget(resolved, root || !this.stack.size()), data = target.data();
    const handoff = target.kind === 'inbox' && Wire.bool(data, 'open_handoff');
    if (Wire.has(data, 'open_handoff')) { data['open_handoff'] = false; target.raw = JSON.stringify(data); }
    const param = JSON.stringify(target);
    if (handoff) this.pendingInboxHandoff = this.childKey(name, param);
    this.stack.pushPath({ name: name, param: param }); this.savePath();
  }
  openUnreadSideSession(parentRow: ResourceRow, sideKey: string): void {
    const owner = this.model, generation = owner.connectionGeneration(), scope = owner.scope();
    const stack = this.stack, intent = ++this.navigationIntent;
    const current = (): boolean => this.model === owner && owner.owns(generation, scope) &&
      this.navigationIntent === intent && this.stack === stack;
    const resolvedParent = parentRow.kind === 'session' && typeof owner.resolveEngineSwitchHome === 'function'
      ? owner.resolveEngineSwitchHome(parentRow)
      : parentRow;
    const targetName = NavigationContext.destination(resolvedParent);
    const top = stack.size() - 1;
    const topMatches = top >= 0 &&
      stack.getAllPathName()[top] === targetName &&
      this.routeRow(stack.getParamByIndex(top) as string).key() === resolvedParent.key();
    const applyLanding = (target: ClientModel): void => {
      const side = target.sessions.find((item: ResourceRow): boolean => item.key() === sideKey) ||
        owner.sessions.find((item: ResourceRow): boolean => item.key() === sideKey) ||
        this.agentWorkspace.sideRowsFor(resolvedParent).find((item: ResourceRow): boolean => item.key() === sideKey);
      if (side) {
        target.sideLanding = new SideLandingTarget(resolvedParent.key(), side);
      }
    };
    const sameActiveOwner = topMatches && this.detailModel.selected.key() === resolvedParent.key() &&
      (!resolvedParent.group || this.detailModel.profile.id === resolvedParent.group) &&
      (!resolvedParent.manager || this.detailModel.profile.manager === resolvedParent.manager);
    if (sameActiveOwner) {
      applyLanding(this.detailModel);
      return;
    }
    void this.model.viewFor(resolvedParent).then((view: ClientModel): void => {
      if (!current()) return;
      applyLanding(view);
      if (topMatches && this.detailModel === view && view.selected.key() === resolvedParent.key()) return;
      this.openRow(resolvedParent);
    }).catch((): void => {
      if (!current()) return;
      applyLanding(owner);
      this.openRow(resolvedParent);
    });
  }
  async openMachineChat(param: Object, agent: ResourceRow, name: string = 'settings'): Promise<void> {
    const source = this.childKey(name, param), machine = name === 'machine_settings' || name === 'machine_agents' ? this.routeRow(param) : NavigationContext.from(name, param as string).row;
    const stack = this.stack, top = stack.size() - 1;
    if (this.activeChild !== source || top < 0 || stack.getParamByIndex(top) !== param ||
      agent.kind !== 'session' || agent.machine !== machine.id || (agent.group && machine.group && agent.group !== machine.group) ||
      (agent.manager && machine.manager && agent.manager !== machine.manager)) return;
    const root = this.model, generation = root.connectionGeneration(), scope = root.scope(), intent = ++this.navigationIntent;
    const current = (): boolean => this.activeChild === source && this.stack === stack && stack.size() === top + 1 &&
      stack.getParamByIndex(top) === param && this.navigationIntent === intent && root.owns(generation, scope);
    try {
      const view = await root.viewFor(machine);
      const viewGeneration = view.connectionGeneration(), viewScope = view.scope(), pairing = view.pairingRevision();
      const admitted = (): boolean => current() && view.owns(viewGeneration, viewScope) && view.pairingRevision() === pairing;
      if (!admitted() || (agent.group && agent.group !== view.profile.id) || (agent.manager && agent.manager !== view.profile.manager)) return;
      const session = view.sessions.find((row: ResourceRow): boolean => row.kind === 'session' && row.machine === machine.id &&
        row.id === agent.id && (row.session || row.id) === (agent.session || agent.id) &&
        (!row.group || row.group === view.profile.id) && (!row.manager || row.manager === view.profile.manager));
      if (!session) { this.host.showToast(tr('request_updated')); return; }
      const target = this.routeTarget(session, false);
      target.group = view.profile.id; target.manager = view.profile.manager;
      if (view.selected.key() !== target.key() || view.draftLoading) await view.select(target, false, admitted);
      if (!admitted() || view.selected.key() !== target.key() || view.draftLoading) return;
      const next = JSON.stringify(target);
      if (this.detailModel !== view) this.detailModel.hideConversation();
      this.detailModel = view;
      this.markDetailReady(this.childKey('session', next));
      stack.pushPath({ name: 'session', param: next }); this.savePath();
    } catch (error) { if (current()) root.reportError(error as Error); }
  }
  async openLinkedResource(row: ResourceRow, beforePush?: (destination:string) => boolean, hit: string = ''): Promise<void> {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), source = this.activeChild;
    try {
      if (!['inbox', 'todo', 'knowledge', 'file', 'todo_source', 'todo_thread'].includes(row.kind)) await this.model.viewFor(row, row.kind === 'session');
      if (!this.model.owns(generation, scope) || this.activeChild !== source) return;
      const target = this.routeTarget(row, false), name = NavigationContext.destination(target), data = target.data();
      if (beforePush && !beforePush(name)) return;
      this.chatReady = false; this.detailRoute = '';
      const handoff = target.kind === 'inbox' && Wire.bool(data, 'open_handoff');
      if (Wire.has(data, 'open_handoff')) data['open_handoff'] = false; target.raw = JSON.stringify(data);
      const param = JSON.stringify(target);
      if (handoff) this.pendingInboxHandoff = this.childKey(name, param);
      if (hit) {
        this.pendingSearchHit = hit;
        this.pendingSearchTarget = this.hitIdentity(target);
      }
      this.stack.pushPath({ name: name, param: param }); this.savePath();
    } catch (error) { if (this.model.owns(generation, scope) && this.activeChild === source) this.model.reportError(error as Error); }
  }

  openMemoryDreamSource(name: string, param: Object, href: string): void {
    if (this.activeChild !== this.childKey(name, param)) return;
    const source = parseMemoryDreamSource(href);
    if (!source) return;
    const owner = this.settingsModel(param);
    if (source.manager && owner.profile.manager && source.manager !== owner.profile.manager) return;
    const manager = source.manager || owner.profile.manager;
    const existing = owner.conversations.concat(owner.sessions).find((row: ResourceRow): boolean =>
      row.machine === source.machine && (row.session || row.id) === source.session && (!row.manager || row.manager === manager));
    const row = existing || ResourceRow.from(Wire.payload(['id', 'session_id', 'machine_id', 'manager', 'title'],
      [source.session, source.session, source.machine, manager, tr('conversation')]), 'conversation');
    if (!existing) row.group = owner.profile.id;
    void this.openLinkedResource(row, undefined, source.item);
  }
  private relatedAnchors: Map<string, RelatedReadingPosition> = new Map<string,RelatedReadingPosition>();
  takeRelatedAnchor(name: string, param: Object): RelatedReadingPosition | undefined {
    const key = this.childKey(name,param), anchor = this.relatedAnchors.get(key);
    this.relatedAnchors.delete(key); return anchor;
  }
  openRelated(name: string, param: Object, row: ResourceRow, anchor?: RelatedReadingPosition): void {
    const key = this.childKey(name,param);
    if (this.activeChild !== key || !this.targetReady(name,param)) return;
    const current = this.detailModel.selected;
    if (row.machine !== current.machine || row.manager !== this.detailModel.profile.manager || row.group !== this.detailModel.profile.id) return;
    const routes = this.stack.getAllPathName();
    for (let i=routes.length-2;i>=0;i--) {
      if (routes[i] === 'session' && this.routeRow(this.stack.getParamByIndex(i) as string).key() === row.key()) {
        this.stack.popToIndex(i); this.savePath(); return;
      }
    }
    if (anchor) this.relatedAnchors.set(key,anchor);
    this.openLinkedResource(row);
  }
  openFrom(name: string, param: Object, row: ResourceRow): void {
    if (this.activeChild === this.childKey(name, param)) { if (!row.group) row.group = NavigationContext.from(name, param as string).row.group || this.model.profile.id; this.openLinkedResource(row); }
  }
  openComputer(row: ResourceRow, autoUnlock: boolean = false, fromSession?: ResourceRow): void {
    if (row.kind !== 'machine' || !row.id) return;
    const param = JSON.stringify(row), names = this.stack.getAllPathName(), top = names.length - 1;
    let originSession = fromSession;
    if (!originSession && top >= 0 && (names[top] === 'session' || names[top] === 'conversation')) {
      originSession = this.routeRow(this.stack.getParamByIndex(top) as string);
    }
    this.computerAutoUnlock = autoUnlock;
    this.computerFromSession = originSession;
    if (top >= 0 && names[top] === 'computer' && this.stack.getParamByIndex(top) === param) return;
    this.stack.pushPath({ name: 'computer', param: param }); this.savePath();
  }
  async handBackComputerSession(session: ResourceRow): Promise<void> {
    if (!session.id) return;
    try {
      const owner = this.model.directoryOwnerFor(session) || await this.model.viewFor(session);
      if (!owner.connected && !owner.demo) return;
      const text = tr('screen_handback_message');
      const repo = owner.repo();
      if (owner.demo && repo instanceof DemoRepository) {
        repo.sendLocal(session, text);
        return;
      }
      await repo.send(session, text, util.generateRandomUUID(), '', []);
    } catch (_) { /* ignore handback failure if session or hub closed */ }
  }
  selectedComputer(): ResourceRow | undefined {
    return this.detailModel.selectedScreenMachine();
  }
  openInChatScreen(row: ResourceRow, fromSession?: ResourceRow): void {
    if (row.kind !== 'machine' || !row.id) return;
    const mode = resolveInChatScreenMode(this.wide());
    if (mode === 'split' && this.inChatScreenOpen && this.inChatScreenRow?.key() === row.key()) {
      this.closeInChatScreen();
      return;
    }
    const origin = fromSession || (this.detailModel.isChat() ? this.detailModel.selected : undefined);
    this.screenGeneration++;
    if (mode === 'sheet') this.screenPhonePresentationToken++;
    this.inChatScreenRow = row;
    this.inChatScreenSession = origin;
    this.inChatScreenOpen = true;
  }
  // Closing hides the panel first. On a phone it is a sheet whose content is drawn from `inChatScreenRow`;
  // clearing that row while the sheet is still sliding down empties it mid-dismissal, and the sheet never
  // finishes closing (#30924). The sheet releases the row in onDisappear; the wide split pane has no sheet.
  closeInChatScreen(): void {
    this.inChatScreenOpen = false;
    if (this.wide()) this.releaseInChatScreen();
  }
  screenDisappeared(generation: number, presentationToken: number): void {
    if (generation !== this.screenGeneration || presentationToken !== this.screenPhonePresentationToken ||
      (this.wide() && this.inChatScreenOpen)) return;
    this.inChatScreenOpen = false;
    this.releaseInChatScreen();
  }
  private releaseInChatScreen(): void {
    if (this.inChatScreenOpen) return;
    this.inChatScreenRow = undefined;
    this.inChatScreenSession = undefined;
  }
  showInChatSplitScreen(): boolean {
    return this.wide() &&
      resolveInChatScreenMode(this.wide()) === 'split' &&
      (this.shownName === 'session' || this.shownName === 'conversation') &&
      this.inChatScreenOpen &&
      !!this.inChatScreenRow &&
      this.detailModel.connected &&
      !this.fullscreenComputer;
  }
  async handoffResource(row: ResourceRow): Promise<void> {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), source = this.activeChild;
    try {
      const target = await this.model.handoff(row);
      if (this.model.owns(generation, scope) && this.activeChild === source) await this.openLinkedResource(target);
    } catch (error) { if (this.model.owns(generation, scope) && this.activeChild === source) this.model.reportError(error as Error); }
  }
  childKey(name: string, param: Object): string { return name + ':' + (param as string); }
  pushChat(row: ResourceRow): void {
    const names = this.stack.getAllPathName();
    const index = names.findIndex((name: string, position: number): boolean => name === 'conversation' && this.routeRow(this.stack.getParamByIndex(position) as string).key() === row.key());
    if (index >= 0) this.stack.popToIndex(index);
    else this.stack.pushPath({ name: 'conversation', param: JSON.stringify(this.routeTarget(row, !this.stack.size())) });
    this.savePath();
  }
  private askingInboxSources: string = '';
  async askFromInboxSources(text:string):Promise<void> {
    const owner=this.model,scope=owner.scope(),generation=owner.connectionGeneration();
    if (!text.trim() || Array.from(text).length>8000 || this.askingInboxSources===scope || !owner.connected || !owner.features.includes('inbox_sources')) return;
    this.askingInboxSources=scope;
    const active=():boolean=>this.model===owner && owner.connected && owner.owns(generation,scope) && owner.features.includes('inbox_sources');
    try {
      const target=owner.mainActivityRow() || await owner.openMain();
      if (!active() || !target.machine || !target.id || target.group && target.group!==owner.profile.id || target.manager && target.manager!==owner.profile.manager) return;
      const path='/api/v1/sessions/'+encodeURIComponent(target.machine)+'/'+encodeURIComponent(target.session || target.id)+'/messages';
      if (owner.operationBlocked(path)) { owner.error='pending_action'; return; }
      await owner.repo().send(target,text,util.generateRandomUUID(),'',[],active);
      if (active()) {
        this.phoneSettingsShown=false; this.spacesShown=false;
        if (owner.section!==0) this.changeSection(0);
        this.stack.clear(); this.defaultMainAttempt=''; await this.openMain();
      }
    } catch (failure) { if (active()) owner.reportError(failure as Error); }
    finally { if (this.askingInboxSources===scope) this.askingInboxSources=''; }
  }
  async openMain(): Promise<void> {
    this.navigationIntent++; if (this.model.section !== 0) this.changeSection(0);
    const owner = this.model, scope = owner.scope(), generation = owner.connectionGeneration(), intent = this.navigationIntent, revision = this.routeRevision, stack = this.stack;
    const current = (): boolean => this.model === owner && owner.owns(generation, scope) && owner.section === 0 && intent === this.navigationIntent && revision === this.routeRevision && stack === this.stack;
    while (this.defaultMainPending && current()) await new Promise<void>((resolve: () => void): void => { this.mainReadWaiters.push(resolve); });
    if (current()) await this.resolveMainDestination();
  }
  async newConversation(machineId: string = '', draftText: string = ''): Promise<void> {
    const owner = this.model, scope = owner.scope(), generation = owner.connectionGeneration(), ownerKey = JSON.stringify([scope, generation]);
    if (this.creatingConversations.has(ownerKey)) return;
    const intent = ++this.navigationIntent, stack = this.stack;
    const current = (): boolean => this.model === owner && owner.owns(generation, scope) &&
      this.navigationIntent === intent && this.stack === stack;
    this.creatingConversations.add(ownerKey);
    try {
      const row = await owner.newConversation(machineId, current);
      if (!current()) return;
      if (draftText) {
        if (owner.selected.key() !== row.key() || row.id === owner.mainId) return;
        owner.updateDraft(draftText);
        stack.clear();
      }
      this.pushChat(row);
    } catch (error) {
      if (current()) owner.reportError(error as Error);
    } finally {
      this.creatingConversations.delete(ownerKey);
    }
  }
  private openResources(kind: string): void { this.model.listResources(kind); this.stack.pushPath({ name: 'resources', param: kind }); this.savePath(); }
  private normalizeSettingsPage(page: string): string { return resolveSettingsRouteTarget(page); }
  openSettings(page: string, contextual: boolean = false): void { page = this.normalizeSettingsPage?.(page) ?? page; if (page === 'navigation_order') { this.spacesShown = false; this.phoneSettingsShown = false; this.host.openNavigationOrder(); return; } if (page === 'standing_authorizations') { this.spacesShown = false; this.phoneSettingsShown = false; this.host.openStandingAuth(); return; } if (page === 'assistant_notifications') { this.spacesShown = false; this.phoneSettingsShown = false; this.openInboxHistory(); return; } if (page === 'weekly_review') { this.spacesShown = false; this.phoneSettingsShown = false; this.host.openWeeklyReview(); return; } if (page === 'push_intercepts') { this.spacesShown = false; this.phoneSettingsShown = false; this.host.openPushIntercepts(); return; } if (page === 'owner_approval') { this.spacesShown = false; this.phoneSettingsShown = false; this.host.openOwnerApproval(); return; } const topIndex = this.stack.size() - 1; if (!contextual && topIndex >= 0 && this.stack.getAllPathName()[topIndex] === 'settings' && this.settingsKind(this.stack.getParamByIndex(topIndex) as Object) === page) { this.spacesShown = false; this.phoneSettingsShown = false; this.settingsPage = page; return; } if (page === 'appearance' || page === 'phone_agent_layout' || page === 'phone_look_layout') this.ensureAgentWorkspace(); this.settingsPage = page; this.stack.pushPath({ name: 'settings', param: NavigationContext.settings(page, contextual ? this.detailModel.selected : undefined) }); this.savePath(); }
  isAdminPage(page: string): boolean { return isAdminSettingsPage(page); }
  settingsLabel(page: string): string { return resolveSettingsLabelKey(page); }
  private settingsTitle(param: Object): string { const descriptor = NavigationContext.from('settings', param as string); return descriptor.scoped && ['extension_detail', 'connector_detail', 'channel_detail', 'extension_catalog','model_purpose'].includes(descriptor.page) ? descriptor.row.title : tr(this.settingsLabel(descriptor.page)); }
  openSettingsDetail(page: string, row: ResourceRow): void { this.stack.pushPath({ name: 'settings', param: NavigationContext.settings(page, row) }); this.savePath(); }
  private openApplications(): void {
    const param = JSON.stringify([this.model.profile.id, this.model.profile.manager]);
    const found = this.stack.getAllPathName().findIndex((name: string): boolean => name === 'applications');
    if (found >= 0) this.stack.popToIndex(found);
    else this.stack.pushPath({ name: 'applications', param: param });
    this.savePath(); this.applications.refresh();
  }
  openApplication(entry: ExtensionNavigationEntry): void {
    if (!this.applications.accepts(entry)) return;
    const found = this.stack.getAllPathName().findIndex((name: string): boolean => name === 'applications');
    if (found < 0) return;
    this.stack.popToIndex(found);
    this.openExtension(this.model, entry.extensionId, entry.uiId, entry.title, '', {}, entry.extensionId, entry.uiId);
  }
  applicationAllowed(param: Object): boolean {
    const row = this.routeRow(param), data = row.data(), root = Wire.text(data, 'navigation_extension');
    return !root || this.applications.allows(row.group, row.manager, root, Wire.text(data, 'navigation_ui'));
  }
  openExtension(owner: ClientModel, extensionId: string, uiId: string, title: string, state: string = '', context: Record<string, Object> = Wire.payload([], []), navigationExtension: string = '', navigationUI: string = ''): void {
    if (!extensionId || !uiId || !owner.profile.id) return;
    if (this.stack.getAllPathName().filter((name: string): boolean => name === 'extension').length >= 8) { this.host.showToast(tr('extension_ui_stack_limit')); return; }
    const row = new ResourceRow(extensionId, title || extensionId, 'extension'); row.group = owner.profile.id; row.manager = owner.profile.manager;
    let instance: string;
    try { instance = util.generateRandomUUID(); }
    catch (_) {
      const used = new Set<string>();
      const collect = (stack: NavPathStack): void => {
        stack.getAllPathName().forEach((name: string, index: number): void => {
          if (name !== 'extension') return;
          try { used.add(Wire.text(this.routeRow(stack.getParamByIndex(index) as string).data(), 'instance')); }
          catch (_) { /* A malformed route has no usable identity. */ }
        });
      };
      collect(this.stack);
      this.paths.forEach((stack: NavPathStack): void => { if (stack !== this.stack) collect(stack); });
      do { instance = 'local-' + String(++this.extensionInstanceSequence); } while (used.has(instance));
    }
    let param: string;
    try {
      row.raw = JSON.stringify(Wire.payload(['ui', 'state', 'context', 'instance', 'navigation_extension', 'navigation_ui'],
        [uiId, state, context, instance, navigationExtension, navigationUI]));
      param = JSON.stringify(row);
    } catch (error) { owner.reportError(error as Error); return; }
    this.stack.pushPath({ name: 'extension', param: param }); this.savePath();
  }
  async handoffComposeToAssistant(owner: ClientModel, draftText: string): Promise<void> {
    if (!draftText.trim() || Array.from(draftText).length > 8000) return;
    if (owner.profile.id && owner.scope() !== this.model.scope()) {
      await this.model.selectListedManager(owner.profile.manager, this.model.scope());
      if (owner.scope() !== this.model.scope()) return;
    }
    this.spacesShown = false;
    this.phoneSettingsShown = false;
    if (this.model.section !== 0) this.changeSection(0);
    if (this.shownName === 'conversation' && this.detailModel === this.model && this.model.isNewConversation()) {
      this.model.updateDraft(draftText);
      return;
    }
    await this.newConversation('', draftText);
  }
  settingsKind(param: Object): string { return NavigationContext.from('settings', param as string).page; }
  targetReady(name: string, param: Object): boolean {
    if (!this.chatReady || this.detailRoute !== this.childKey(name, param)) return false;
    if (name !== 'session' && name !== 'conversation') return true;
    return this.detailOwner === this.detailModel &&
      this.detailSelection === JSON.stringify([this.detailModel.scope(), this.detailModel.selected.key()]);
  }
  private markDetailReady(key: string): void {
    this.detailOwner = this.detailModel;
    this.detailSelection = JSON.stringify([this.detailModel.scope(), this.detailModel.selected.key()]);
    this.detailRoute = key; this.chatReady = true;
  }
  settingsModel(param: Object): ClientModel { return NavigationContext.from('settings', param as string).scoped ? this.detailModel : this.model; }
  private openSettingsRoot(): void { this.stack.pushPath({ name: 'settings_root', param: '' }); this.savePath(); }
  resetInboxTabToInbox(): void {
    this.inboxTabRequest = 'inbox';
    this.inboxHistoryFocusId = '';
    this.inboxTabRequestSeq++;
    this.inboxActiveTab = 'inbox';
  }
  openInboxHistory(focus: string = ''): void {
    this.spacesShown = false;
    this.phoneSettingsShown = false;
    if (!this.model.inboxPageVisible()) {
      this.openSpace('persona');
      return;
    }
    this.inboxTabRequest = 'history';
    this.inboxHistoryFocusId = focus.trim();
    this.inboxTabRequestSeq++;
    this.inboxActiveTab = 'history';
    this.openInboxSectionInternal(false);
  }
  private openInboxSectionInternal(resetTab: boolean): void {
    if (resetTab) this.resetInboxTabToInbox();
    const index = 2;
    const before = this.model.section;
    if (before === 0 || before === 1 || before === 4) this.previousPrimary = before;
    if (before !== index) this.changeSection(index);
    else { this.stack.clear(); this.savePath(); }
    if (!this.stack.size()) this.showPlaceRoot(index);
  }
  routeOverview(kind: string, primary: string = '', secondary: string = ''): void {
    if (kind === 'resources') { const before = this.model.section; if (before === 0 || before === 1 || before === 4) this.previousPrimary = before; this.spacesShown = false; if (before !== 13) this.changeSection(13); else { this.stack.clear(); this.savePath(); } this.pushPlace('resources_hub', primary || 'usage'); }
    else if (kind === 'todos') { const found = primary ? this.model.todos.find((r: ResourceRow): boolean => r.id === primary) : undefined; if (found) this.openLinkedResource(found); else this.openSpace(this.model.todosPageVisible() ? 'todo' : 'persona'); }
    else if (kind === 'knowledge') this.openSpace(this.model.knowledgePageVisible() ? 'knowledge' : 'persona');
    else if (kind === 'schedules') this.openSpace('schedules');
    else if (kind === 'notifications') this.openInboxHistory();
    else if (kind === 'session') { const pool = this.model.directoryReady && this.model.directorySessions.length ? this.model.directorySessions : this.model.sessions; const hit = pool.find((r: ResourceRow): boolean => (!primary || r.machine === primary) && (r.session === secondary || r.id === secondary)); if (hit) this.openPickedChat(hit); else this.openSpace('agents'); }
    else this.openSpace('persona');
  }
  routeResourcesMachine(name: string, param: Object, action: string, row?: ResourceRow): void {
    const active = this.activeChild === this.childKey(name, param);
    if (action === 'machine' && row) this.pushPlace('machine_agents', JSON.stringify(row));
    else if (action === 'details' && row) this.pushPlace('machine_settings', JSON.stringify(row));
    else if (action === 'computer' && row && active) this.openComputer(row);
    else if (action === 'computer_unlock' && row && active) this.openComputer(row, true);
    else if (action === 'manage') this.pushPlace('machine_settings', '');
    else if (action === 'session' && row) this.openFrom(name, param, row);
    else if (action === 'storage_map' && row) { this.host.openStorage(row); }
    else if (action === 'terminals' && row) this.host.openTerminalsFor(row);
  }
  openSpace(kind: string): void {
    this.phoneSettingsDepth = -1;
    if (kind === 'inbox' && !this.model.inboxPageVisible() || kind === 'todo' && !this.model.todosPageVisible() || kind === 'knowledge' && !this.model.knowledgePageVisible()) {
      kind = 'persona';
    }
    if (kind === 'settings' && !this.wide() && this.spacesShown) {
      this.phoneSettingsMachine = undefined;
      this.phoneSettingsQuery = '';
      this.phoneSettingsTrail = [];
      this.phoneSettingsShown = true; return;
    }
    this.spacesShown = false;
    if (kind === 'projects') this.openProjects();
    else if (kind === 'chats') this.showAllChats(false);
    else if (kind === 'agents') {
      if (this.model.section === 1) { this.stack.clear(); this.savePath(); }
      this.browsePeer(1);
    }
    else if (kind === 'persona') { this.selectPeer(0); this.stack.clear(); this.openMain(); }
    else if (kind === 'health' && !this.wide()) {
      if (this.phoneTop !== 'resources' || this.phoneParam !== 'health') this.openResources('health');
    }
    else if (kind === 'hub') this.host.openSheet('hub');
    else if (kind === 'notification_settings') { this.openSettings('notifications'); }
    else if (kind === 'notifications') { this.openInboxHistory(); }
    else if (kind === 'inbox') { this.openInboxSectionInternal(true); }
    else if (kind === 'token_usage') { this.host.openTokenUsage(); }
    else if (kind === 'collapse') this.host.collapseRail();
    else {
      const normalized = kind === 'machines' ? 'resources' : kind;
      const index = sectionSpaces.indexOf(normalized);
      if (index < 2) return;
      const before = this.model.section;
      if (before === 0 || before === 1 || before === 4) this.previousPrimary = before;
      if (before !== index) this.changeSection(index);
      else { this.stack.clear(); this.savePath(); }
      if (!this.stack.size()) this.showPlaceRoot(index);
    }
  }
  private showPlaceRoot(index: number): void {
    if (index === 2) this.openResources('inbox');
    else if (index === 3) this.openSettingsRoot();
    else if (index === 5) this.openResources('todo');
    else if (index === 6) this.openResources('knowledge');
    else if (index === 7) this.openResources('health');
    else if (index === 8) this.pushPlace('resources_hub', 'computers');
    else if (index === 9) this.openSettings('schedules');
    else if (index === 10) this.pushPlace('recordings', '');
    else if (index === 11) this.openApplications();
    else if (index === 12) this.pushPlace('overview', '');
    else if (index === 13) this.pushPlace('resources_hub', 'usage');
  }
  drawerPlaceSelected(kind: string): boolean {
    if (kind === 'persona' && !this.wide()) {
      return this.peer() === 0 && !!this.model.mainId && this.mainDestination(this.phoneTop, this.phoneParam);
    }
    return this.activeModule() === kind;
  }
  openHistory(): void { this.stack.pushPath({ name: 'history', param: JSON.stringify(this.detailModel.selected) }); this.savePath(); }
  openTools(path: string = '', tab: number = 0): void {
    let param: string;
    try {
      const data = Wire.record(JSON.parse(JSON.stringify(this.detailModel.selected)) as Object);
      if (path) data['open_file'] = path;
      if (tab) data['entry_tab'] = tab;
      param = JSON.stringify(data);
    } catch (error) { this.detailModel.reportError(error as Error); return; }
    this.stack.pushPath({ name: 'tools', param: param }); this.savePath();
  }
  retryRoot(): void {
    if (this.navigationRestoredScope !== this.model.scope()) { this.activeScope = ''; this.model.error = ''; this.restoreScope(); }
    else if (this.model.connected) { this.model.error = ''; this.defaultMainAttempt = ''; this.model.refresh().then((): void => this.ensureMainDestination()); }
    else this.model.foregrounded();
  }
  isMainChatSelected(): boolean {
    return this.chatSelectionShown('conversation') && this.detailModel === this.model &&
      this.detailModel.selected.id === this.model.mainId && this.detailModel.selected.kind === 'conversation' &&
      (!this.model.mainMachineId || this.detailModel.selected.machine === this.model.mainMachineId);
  }
  private activeModule(): string {
    if (!this.activeChild) return '';
    const names = this.stack.getAllPathName();
    for (let index = names.length - 1; index >= 0; index--) {
      const name = names[index];
      const value: Object | undefined = this.stack.getParamByIndex(index) as Object | undefined;
      const param = typeof value === 'string' ? value : '';
      if (name === 'overview') return 'overview';
      if (name === 'resources_hub') return 'resources';
      if (name === 'resources') return param;
      if (['todo', 'knowledge', 'inbox'].includes(name)) return name;
      if (name === 'settings_root') return 'settings';
      if (name === 'settings') return this.settingsKind(param) === 'machines' ? 'resources' : 'settings';
      if (name === 'applications' || name === 'extension' && !!Wire.text(this.routeRow(param).data(), 'navigation_extension')) return 'applications';
      if (['conversation', 'session', 'assistant', 'tools', 'history'].includes(name)) return 'chat';
    }
    return '';
  }
  chatSelectionShown(kind: string): boolean {
    return this.activeModule() === 'chat' && this.stack.getAllPathName().includes(kind);
  }
  readingAgentDetail(): boolean {
    return this.model.section === 1 && this.detailModel.selected.kind === 'session' &&
      (!!this.activeChild || this.stack.getAllPathName().includes('session'));
  }
  openAgentRepositoryRoute(kind: string, key: string): void {
    if (this.model.section !== 1) return;
    const tree = this.projectCatalog.tree(key);
    if (kind === 'start') {
      if (tree?.canStart) this.host.prepareAgent(undefined,tree);
    } else if (kind === 'project_tree' && tree ||
      kind === 'project' && this.projectCatalog.projects.some((project:PersonaProject): boolean => project.key === key) ||
      kind === 'machine_projects' && this.projectCatalog.projects.some((project:PersonaProject): boolean => project.hostKey === key)) {
      this.pushPlace(kind,key);
    }
  }
  openFromPhoneSettings(page: string): void {
    page = this.normalizeSettingsPage?.(page) ?? page;
    if (page === 'navigation_order') {
      this.phoneSettingsShown = false;
      this.spacesShown = false;
      this.host.openNavigationOrder();
      return;
    }
    if (page === 'standing_authorizations') {
      this.phoneSettingsShown = false;
      this.spacesShown = false;
      this.host.openStandingAuth();
      return;
    }
    if (page === 'assistant_notifications') {
      this.phoneSettingsShown = false;
      this.spacesShown = false;
      this.openInboxHistory();
      return;
    }
    if (page === 'weekly_review') { this.phoneSettingsShown = false; this.spacesShown = false; this.host.openWeeklyReview(); return; }
    if (page === 'push_intercepts') {
      this.phoneSettingsShown = false;
      this.spacesShown = false;
      this.host.openPushIntercepts();
      return;
    }
    if (page === 'owner_approval') {
      this.phoneSettingsShown = false;
      this.spacesShown = false;
      this.host.openOwnerApproval();
      return;
    }
    if (phoneSettingsLink(page)) {
      if (page === 'appearance' || page === 'phone_agent_layout' || page === 'phone_look_layout') this.ensureAgentWorkspace();
      this.phoneSettingsTrail = pushPhoneSetting(this.phoneSettingsTrail, page);
      return;
    }
    if (!this.model.profile.id && ['notifications', 'translation', 'diagnostics'].includes(page)) { if (this.phoneSettingsTrail[this.phoneSettingsTrail.length - 1] !== page) this.phoneSettingsTrail = this.phoneSettingsTrail.concat([page]); return; }
    this.suspendPhoneSettings('settings');
    this.openSettings(page);
  }
  suspendPhoneSettings(destination:string):void {
    this.phoneSettingsDepth = this.stack.size();
    this.phoneSettingsOwner = this.model.scope();
    this.phoneSettingsReturnRoute = destination;
    this.phoneSettingsShown = false;
    this.spacesShown = false;
  }
  enterPhoneSettingsMachine(row:ResourceRow):void {
    const profile = this.model.profile;
    if (this.phoneSettingsShown && this.phoneSettingsPage === 'machines' && !this.phoneSettingsMachine &&
        row.id && row.group === profile.id && (!profile.manager || row.manager === profile.manager)) {
      // A new visit must have its own identity even if the directory reuses the same row.
      this.phoneSettingsMachine = NavigationContext.rowFrom(JSON.stringify(row));
    }
  }
  @Computed get phoneSettingsMachineTitle():string {
    const selected = this.phoneSettingsMachine;
    if (!selected) return '';
    return this.model.directoryMachines.find((row:ResourceRow): boolean => row.key() === selected.key())?.title || selected.id;
  }
  leavePhoneSettingsMachine(destination:string, origin:ResourceRow | undefined):boolean {
    if (!this.phoneSettingsShown || this.phoneSettingsPage !== 'machines' || this.phoneSettingsMachine !== origin) return false;
    this.suspendPhoneSettings(destination);
    return true;
  }
  backPhoneSetting():void {
    if (this.phoneSettingsPage === 'machines' && this.phoneSettingsMachine) { this.phoneSettingsMachine = undefined; return; }
    if (this.phoneSettingsPage==='phone_inbox_sources' && this.inboxSourcesNav.back()) return;
    this.phoneSettingsTrail=this.phoneSettingsTrail.slice(0,-1);
  }
  async worktreeChanged(tree: ProjectWorktree, change: WorktreeChange, origin: string, atOrigin: () => boolean): Promise<void> {
    const root = this.model, scope = root.scope(), epoch = root.connectionGeneration(), stack = this.stack;
    const names = stack.getAllPathName(), intent = this.navigationIntent, section = this.model.section;
    const source = new ResourceRow(); source.group = tree.group; source.manager = tree.manager;
    const owner = root.directoryOwnerFor(source), ownerEpoch = owner?.connectionGeneration(), ownerScope = owner?.scope();
    const live = (): boolean => root.owns(epoch, scope) && this.model === root;
    const stay = (): boolean => live() && this.stack === stack && this.navigationIntent === intent && this.model.section === section && atOrigin();
    const fromDetail = origin === 'project_tree', browser = origin === 'agent_repositories' ? this.projectCatalog.agentBrowser : this.projectCatalog.browser;
    const created = change.created;
    if (created) {
      if (!created.receiptCurrent?.()) return;
      const available = (): boolean => {
        const machine = root.directoryMachines.find((row:ResourceRow): boolean => row.group === created.group &&
          row.manager === created.manager && row.id === created.machine);
        const known = this.projectCatalog.tree(created.key);
        return !!machine && this.host.agentMachineOnline(machine) && (!known || known.canStart && known.matchesCreated(created));
      };
      if (owner && available() && stay() && !this.showSheet) {
        this.projectCatalog.selectCreated(created);
        browser.selectedTree = created.key; browser.selectedSession = '';
        if (fromDetail) this.pushPlace('project_tree',created.key);
        const childIntent = this.navigationIntent;
        const stillSelected = (): boolean => live() && created.receiptCurrent?.() === true && available() && !!this.projectCatalog.selectedWorktree(created.key) && this.stack === stack &&
          this.navigationIntent === childIntent && this.model.section === section &&
          (fromDetail ? this.stack.getAllPathName().slice(-1)[0] === 'project_tree' && this.stack.getParamByIndex(this.stack.size()-1) === created.key :
            atOrigin() && browser.selectedTree === created.key);
        void this.host.prepareAgent(undefined,created,false,stillSelected);
      }
    }
    if (owner && (change.action === 'create' || change.action === 'clean')) {
      try { await this.projectCatalog.saveParent(owner, tree, change.id, change.action === 'create' ? change.path : '', change.parent); }
      catch (_) { /* The host mutation succeeded; its inventory remains authoritative. */ }
    }
    if (!live()) return;
    if (change.action === 'clean' && this.projectCatalog.createdSelection?.key === tree.key) this.projectCatalog.createdSelection = undefined;
    if (change.action === 'clean' && stay()) {
      const index = names.findIndex((name: string, i: number): boolean => name === 'project_tree' && stack.getParamByIndex(i) === tree.key);
      if (index === 0) stack.clear(); else if (index > 0) stack.popToIndex(index - 1);
      this.savePath();
    }
    this.projectCatalog.notice = tr(change.action === 'create' ? 'tree_created' : change.action === 'rename' ? 'tree_renamed' : change.branchRetained ? 'tree_cleaned_branch' : 'tree_cleaned');
    await this.projectCatalog.refresh(root);
    if (change.action === 'create' && !created && change.id !== tree.sourceId && change.parent === tree.sourceId && owner?.connected && ownerEpoch !== undefined && ownerScope !== undefined && owner.owns(ownerEpoch,ownerScope) && stay()) {
      const key = JSON.stringify([tree.group, tree.manager, tree.machine, tree.source, change.id]), actual = this.projectCatalog.tree(key);
      if (actual && actual.cwd === change.path && actual.branch === change.branch) {
        browser.selectedTree = actual.key; browser.selectedSession = '';
        if (fromDetail) this.pushPlace('project_tree',key);
      }
    }
  }
  routeRow(param: Object): ResourceRow { return NavigationContext.rowFrom(param as string); }
  private chatTitle(param: Object): string {
    const row = this.routeRow(param);
    const current = this.detailModel.sessions.concat(this.detailModel.conversations).find((item: ResourceRow): boolean => item.key() === row.key());
    const target = current || row;
    if (this.detailModel.isAutoRenamingRow(target)) {
      return tr('agent_renaming');
    }
    return sessionDisplayTitle(target.title, target.data(), this.detailModel.useHerdrTabName) || tr(row.kind === 'conversation' ? 'main_chat' : 'agents');
  }
  async restoreTarget(name: string, param: Object): Promise<void> {
    const descriptor = NavigationContext.from(name, param as string);
    if (!descriptor.scoped) return;
    const key = this.childKey(name, param), revision = ++this.routeRevision, generation = this.model.connectionGeneration(), scope = this.model.scope();
    const keepContent = this.targetReady(name, param);
    if (!keepContent) { this.chatReady = false; this.detailRoute = ''; }
    try {
      let row = descriptor.row; const view = await this.model.viewFor(row, name === 'session');
      if (['session', 'conversation'].includes(row.kind) && !row.machine) {
        let resolved = view.conversations.concat(view.sessions).find((item: ResourceRow): boolean => item.id === row.id || item.session === row.session && !!row.session);
        if (!resolved && view.connected) { await view.refresh(); resolved = view.conversations.concat(view.sessions).find((item: ResourceRow): boolean => item.id === row.id || item.session === row.session && !!row.session); }
        if (!resolved) throw new Error('request_updated'); row = resolved;
      } else if (name === 'session' && row.machine && (row.session || row.id) &&
        typeof view.resolveSessionByIds === 'function' && view.connected &&
        !(view.sessions || []).some((item: ResourceRow): boolean => item.machine === row.machine && (item.session || item.id) === (row.session || row.id))) {
        const resolved = await view.resolveSessionByIds(row.machine, row.session || row.id, true);
        if (resolved) row = resolved;
      }
      if (revision !== this.routeRevision || this.activeChild !== key || !this.model.owns(generation, scope)) return;
      if (this.detailModel !== view) this.detailModel.hideConversation();
      this.detailModel = view;
      const ownsRoute = (): boolean => revision === this.routeRevision && this.activeChild === key && this.model.owns(generation, scope);
      const ready = (): void => {
        if (ownsRoute() && view.selected.key() === row.key() && !this.targetReady(name,param)) this.markDetailReady(key);
      };
      if (row.key() !== view.selected.key()) {
        await view.select(row, true, ownsRoute, name === 'session' ? ready : undefined);
      } else if (name === 'session' || name === 'conversation') { if (view.connected) view.showConversation(row); }
      if (!ownsRoute() || view.selected.key() !== row.key()) return;
      ready();
      if (name === 'assistant' || name === 'settings' && descriptor.page === 'voice') view.watchDecisions(true);
    } catch (error) { if (revision === this.routeRevision && this.activeChild === key && this.model.owns(generation, scope)) this.model.reportError(error as Error); }
  }
  routeShown(name: string, param: Object): void {
    const last = this.stack.size()-1;
    if (last < 0 || this.stack.getAllPathName()[last] !== name || this.stack.getParamByIndex(last) !== param) return;
    this.syncPhonePath();
    if (this.activeChild !== this.childKey(name, param)) this.host.dismissChatActions();
    this.activeChild = this.childKey(name, param); if (name === 'extension') this.extensionTitle = this.routeRow(param).title; if (name === 'todo') this.todoTitle = this.routeRow(param).title; this.shownName = name; this.shownParam = param as string;
    this.detailModel.watchDecisions(false);
    if (!['session', 'conversation'].includes(name)) this.detailModel.hideConversation(name !== 'tools');
    if (name === 'applications') this.applications.refresh();
    if (['projects','project','project_tree','machine_projects'].includes(name) && !this.projectCatalog.projects.length && !this.projectCatalog.loading) this.projectCatalog.refresh(this.model);
    if (name === 'settings' && this.settingsKind(param) === 'appearance') this.ensureAgentWorkspace();
    const descriptor = NavigationContext.from(name, param as string);
    if (descriptor.scoped) this.restoreTarget(name, param);
    else { this.routeRevision++; this.markDetailReady(this.activeChild); if (name === 'resources') this.model.listResources(param as string); }
  }
  deviceTitleGap(name: string, param: Object): number {
    if (name !== 'settings' || this.destinationBackHidden(name, param)) return 0;
    const page = this.settingsKind(param);
    return page === 'devices' || page === 'machines' ? Tokens.inset : 0;
  }
  destinationBackHidden(name: string, param: Object): boolean {
    if (this.mainDestination(name, param) || name === 'session' && Wire.bool(this.routeRow(param).data(), 'navigation_root') && this.wide() && this.model.section === 1) return true;
    return this.wide() && this.stack.size() === 1 && this.stack.getAllPathName()[0] === name && this.stack.getParamByIndex(0) === param;
  }
  destinationTitleText(name: string, param: Object): string {
    if (name === 'computer') return tr('computer_screen_open');
    if (name === 'overview') return tr('overview');
    if (name === 'resources_hub') return tr('resources');
    if (name === 'resources' && param === 'health' && !this.wide()) return tr('phone_drawer_health');
    if (name === 'machine_agents') return this.routeRow(param).title || tr('phone_machines');
    if (name === 'machine_settings') return tr('phone_machine_detail');
    if (name === 'settings' && this.settingsKind(param) === 'machines') return tr('phone_machines');
    if (name === 'recordings') return tr('knowledge_kind_meetings');
    if (name === 'knowledge_meetings') return tr('knowledge');
    if (name === 'knowledge_map') return tr('ks_map_title');
    if (name === 'knowledge' && this.routeRow(param).path === 'recordings') return this.routeRow(param).title || tr('knowledge_kind_recordings');
    if (name === 'projects') return tr('projects');
    if (name === 'machine_projects') return this.projectCatalog.projects.find((row: PersonaProject): boolean => row.hostKey === param)?.machine || tr('phone_machines');
    if (name === 'project') return this.projectCatalog.projects.find((row: PersonaProject): boolean => row.key === param)?.title || tr('projects');
    if (name === 'project_tree') return this.projectCatalog.tree(param as string)?.title || tr('project_worktree');
    if (name === 'settings_root') return tr('settings');
    if (name === 'assistant') return tr(Wire.text(this.routeRow(param).data(), 'assistant_item_kind') === 'plan' ? 'assistant_feed_plan' : 'assistant_feed_receipt');
    return name === 'session' || name === 'conversation' ? this.chatTitle(param) : name === 'resources' ? tr(param === 'todo' ? 'todos' : param === 'inbox' ? 'inbox' : param === 'health' ? 'health_home_title' : 'knowledge') : name === 'applications' ? tr('applications') : name === 'extension' ? this.extensionTitle : name === 'todo' ? this.todoTitle || this.routeRow(param).title || this.routeRow(param).id : name === 'settings' ? this.settingsTitle(param) : name === 'tools' ? tr('workspace') : name === 'history' ? tr('interaction_history') : this.routeRow(param).title || this.routeRow(param).id;
  }
}
