import { PhoneChatForward } from './PhoneChatForward';
import { AgentLaunchChoices, builtinLauncherTitle, providerStartModes, LaunchChoice, RecentAgentSetup, rememberAgentSetup, loadAgentSetups, recentLaunchDirectories } from './AgentLaunchChoices';
import { WorktreeActions } from './WorktreeActions';
import { ProjectCatalog, ProjectWorktree } from './ProjectCatalog';
import { ClientModel, client } from './ClientModel';
import { ResourceRow, Wire } from './Wire';
import { tr } from '../design/Strings';
import type { AgentLaunchDiscardSnapshot, AgentStartBlocker, NewAgentLauncherMeta, NewAgentPermissionChoice, RecentSessionFolderCandidate } from '../core/NewAgentStart';
import { AgentReconnectRetryCoordinator, canDiscardFailedAgentLaunch, classifyAgentLaunchFailure, hasUnsentFailedLaunchContent, matchesDiscardSnapshot, newAgentPermissionDetailKey, normalizeDirectoryInput, normalizeSubmittedDirectory, resolveAgentStartBlocker, resolveDefaultAgentFolder, resolveNewAgentPermissionModes, sentNewAgentPermissionMode, supportsFirstMessageAttachments, usableProjectFolder, validAbsoluteFolder } from '../core/NewAgentStart';
import { NewAgentAttachments } from './NewAgentAttachments';
import { agentWorktreeNameHint, worktreeErrorKey } from '../core/AgentWorktree';

interface ShellAgentLaunchHost {
  model: () => ClientModel;
  projectCatalog: () => ProjectCatalog;
  chatForward: () => PhoneChatForward;
  navigationIntent: () => number;
  promptOptional: () => boolean;
  permissionTitle: (id: string) => string;
  closeReader: () => void;
  projectPlace: () => boolean;
  openLinkedResource: (row: ResourceRow) => void;
  openPickedChat: (row: ResourceRow) => void;
}

// Keep the picker, draft and in-flight launch on the same per-window owner.
// The page retains native controls, focus and dismissal confirmations.
@ObservedV2
export class ShellAgentLaunch {
  @Trace newTask: string = '';
  @Trace agentTabName: string = '';
  @Trace creatingAgent: boolean = false;
  @Trace agentModel: ClientModel = client.windowModel();
  @Trace agentTodo: ResourceRow | undefined = undefined;
  @Trace agentFormRevision: number = 0;
  @Trace launcher: string = '';
  @Trace directory: string = '';
  @Trace startInNewWorktree: boolean = false;
  @Trace startWorktreeBranch: string = '';
  @Trace agentWorktree: ProjectWorktree | undefined = undefined;
  @Trace pickedAgentTree: string = '';
  @Trace agentLauncherOptions: string[] = [];
  @Trace agentLauncherLabels: string[] = [];
  @Trace launchChoices: AgentLaunchChoices = new AgentLaunchChoices();
  @Trace agentPanel: string = '';
  @Trace agentMachineKey: string = '';
  @Trace switchingAgentMachine: boolean = false;
  @Trace agentModelId: string = '';
  @Trace agentEffort: string = '';
  @Trace defaultLauncherName: string = '';
  @Trace agentUsesModelSettings: boolean = false;
  @Trace agentConfiguredModel: string = '';
  @Trace launcherData: Record<string,Object>[] = [];
  @Trace blockedLaunchers: LaunchChoice[] = [];
  @Trace launchListReady: boolean = false;
  @Trace loadingLaunchers: boolean = false;
  @Trace recentSetups: RecentAgentSetup[] = [];
  @Trace recentAgentDirectories: LaunchChoice[] = [];
  focusedAgentField: string = '';
  @Trace agentErrorHeight: number = 0;
  @Trace startFailure: string = '';
  @Trace startFailureUncertain: boolean = false;
  @Trace startFailureDesktopSetup: boolean = false;
  @Trace startFailureDefinitive: boolean = false;
  @Trace startWorktree: WorktreeActions = new WorktreeActions();
  private startTreeSource: ProjectWorktree | undefined;
  private machineIntent: number = 0;
  @Trace agentPresets: Record<string,Object>[] = [];
  @Trace agentTierProfile: string = '';
  @Trace agentPreset: string = '';
  @Trace agentPermissionMode: string = '';
  @Trace newAgentAttachments: NewAgentAttachments = new NewAgentAttachments();
  @Trace agentWaitingForReconnect: boolean = false;
  agentReconnectRetry: AgentReconnectRetryCoordinator = new AgentReconnectRetryCoordinator();
  @Trace machineDefaultLabel: string = '';
  private launcherRevision: number = 0;
  @Trace sheetKind: string = '';
  @Trace showSheet: boolean = false;

  private readonly host: ShellAgentLaunchHost;

  constructor(host: ShellAgentLaunchHost) {
    this.host = host;
  }

  private get model(): ClientModel { return this.host.model(); }
  private get projectCatalog(): ProjectCatalog { return this.host.projectCatalog(); }
  private get chatForward(): PhoneChatForward { return this.host.chatForward(); }

  formDisappeared(revision: number): void {
    if (revision !== this.agentFormRevision || this.sheetKind !== 'newagent') return;
    this.clearFormTransientState();
  }

  clearFormTransientState(): void {
    this.newAgentAttachments.cancelUploads();
    this.newAgentAttachments.reset();
    this.agentWaitingForReconnect = false;
    this.agentReconnectRetry.disarm();
  }

  createAgentKey(): string {
    if (this.creatingAgent) return 'sending';
    return this.agentModel.operationBlocked('/api/v1/sessions') ? 'result_unknown' : 'create';
  }

  agentPickerTitle(): string {
    const keys: Record<string,string> = {'workspace':'flow_pick_tree','folder':'directory','launcher':'launcher',
      'model':'flow_model','effort':'flow_effort','permission':'permission_mode','preset':'phone_preset'};
    return tr(keys[this.agentPanel] || 'new_agent');
  }
  effectiveLauncher(): string { return this.launcher || this.defaultLauncherName; }
  chosenLauncher(): Record<string,Object> {
    return (this.launcherData || []).find((v:Record<string,Object>): boolean => Wire.text(v,'name') === this.effectiveLauncher()) || {};
  }
  newAgentLauncherMeta(): NewAgentLauncherMeta | undefined {
    const chosen = this.chosenLauncher();
    const name = Wire.text(chosen, 'name') || this.effectiveLauncher();
    if (!name && !Object.keys(chosen).length) return undefined;
    return {
      name: name,
      agent: Wire.text(chosen, 'agent'),
      agentType: Wire.text(chosen, 'agent_type'),
      source: Wire.text(chosen, 'source'),
      permissionModes: Wire.strings(chosen, 'permission_modes'),
      // omitempty bool: an absent key is false, so Wire.bool already carries the wire truth.
      promptOptional: Wire.bool(chosen, 'prompt_optional'),
      driver: Object.keys(Wire.object(chosen, 'driver')).length > 0 ? Wire.object(chosen, 'driver') : undefined
    };
  }
  private updateAgentEfforts(): void {
    const configured = this.agentUsesModelSettings && this.effectiveLauncher() === this.defaultLauncherName ? this.agentConfiguredModel : '';
    this.launchChoices.updateEfforts(this.agentModelId || configured);
  }
  private startAgentEffort(): string {
    return this.launchChoices.startEfforts(this.chosenLauncher()).includes(this.agentEffort) ? this.agentEffort : '';
  }
  agentModelHelp(): string {
    const about = tr(this.agentUsesModelSettings ? 'flow_start_model_settings_hint' : 'flow_start_machine_launchers_hint');
    const choices = !this.launchChoices.locked && (this.launchChoices.acceptsTypedModel ||
      this.launchChoices.models.length > 0 || !!this.launchChoices.defaultModelName());
    return choices && !providerStartModes(this.chosenLauncher()) ? tr('flow_start_model_terminal_hint').replace('{about}',about) : about;
  }
  newAgentBlocker(): AgentStartBlocker | undefined {
    const machine = this.chosenAgentMachine(), tree = this.selectedAgentTree();
    const meta = this.newAgentLauncherMeta();
    const attachmentsHold = this.newAgentAttachments?.holdReasonKey(meta) || '';
    const treeRequired = !!(this.agentWorktree || this.pickedAgentTree);
    const hasOnline = this.agentMachines().some((m: ResourceRow): boolean => this.agentMachineOnline(m));
    const launcherBlocked = this.blockedLaunchers.some((v: LaunchChoice): boolean => v.id === this.effectiveLauncher()) ||
      (this.launchListReady && !!this.launcher && !this.agentLauncherOptions.includes(this.launcher));
    return resolveAgentStartBlocker({
      hubConnected: this.agentModel.connected,
      hasMachine: !!machine && this.agentOwnsMachine(machine),
      machineOnline: !!machine && this.agentMachineOnline(machine),
      hasPreset: !!this.agentWorktree,
      hasMachinesShown: this.agentMachines().length > 0,
      hasOnlineMachine: hasOnline,
      defaultsLoaded: (!this.loadingLaunchers && !this.launchChoices.loading) || this.launchListReady || !machine || !this.agentModel.connected,
      loading: this.creatingAgent || this.switchingAgentMachine,
      starting: this.creatingAgent,
      presetNeedsModels: !!this.agentPreset && this.launchChoices.loading,
      cwd: this.directory,
      desktopScratch: false,
      treeRequired: treeRequired,
      treeValid: !treeRequired || (!!tree && tree.canStart && tree.cwd === this.directory),
      launcher: this.effectiveLauncher(),
      unifiedModels: this.agentUsesModelSettings || !this.launchListReady,
      hasLaunchers: this.agentLauncherOptions.length > 0 || !this.launchListReady,
      launcherBlocked: launcherBlocked,
      codexNeedsMessage: !this.host.promptOptional() && !this.newTask.trim() && !this.chatForward.newFor(this.agentModel) && !(this.newAgentAttachments?.hasItems),
      attachmentsHold: attachmentsHold
    });
  }
  canStartAgent(): boolean {
    const machine = this.chosenAgentMachine(), tree = this.selectedAgentTree();
    const meta = this.newAgentLauncherMeta();
    const attachmentReady = !this.newAgentAttachments?.uploading &&
      (!this.newAgentAttachments?.hasItems || supportsFirstMessageAttachments(meta)) &&
      !(this.newAgentAttachments?.holdReasonKey(meta));
    return !!machine && this.agentOwnsMachine(machine) && this.agentMachineOnline(machine) && !this.creatingAgent && !this.switchingAgentMachine &&
      this.agentModel.connected && !this.agentModel.operationBlocked('/api/v1/sessions') &&
      !!validAbsoluteFolder(this.directory) && attachmentReady &&
      (!!this.newTask.trim() || this.host.promptOptional() || !!this.chatForward.newFor(this.agentModel) || !!this.newAgentAttachments?.hasItems) && this.chatForward.newAllows(this.agentModel,this.chosenLauncher()) && (!(this.agentWorktree || this.pickedAgentTree) || !!tree && tree.canStart && tree.cwd === this.directory) &&
      !this.blockedLaunchers.some((v:LaunchChoice): boolean => v.id === this.effectiveLauncher()) &&
      (!this.launchListReady || !this.launcher || this.agentLauncherOptions.includes(this.launcher));
  }
  private permissionChoiceTitle(id: string): string { return this.host.permissionTitle(id); }
  pickerOptions(): LaunchChoice[] {
    if (this.agentPanel === 'workspace') return [new LaunchChoice('',tr('flow_choose_folder'))].concat(
      this.availableAgentTrees().filter((t:ProjectWorktree): boolean => t.pickerWorkspace).map((t:ProjectWorktree): LaunchChoice => new LaunchChoice(t.key,t.title,[t.branch,t.cwd].filter((v:string): boolean => !!v).join(' · '))));
    if (this.agentPanel === 'launcher') return [new LaunchChoice('',tr('phone_launcher_default'),this.machineDefaultLabel)].concat(
      this.agentLauncherOptions.map((value: string, i: number): LaunchChoice => new LaunchChoice(value,this.agentLauncherLabels[i] || value,
        Wire.text(this.launcherData.find((v:Record<string,Object>): boolean => Wire.text(v,'name') === value) || {},'agent_type')))).concat(this.blockedLaunchers);
    if (this.agentPanel === 'preset') return [new LaunchChoice('',tr('phone_default_preset'))].concat(
      this.agentPresets.map((v:Record<string,Object>): LaunchChoice => new LaunchChoice(Wire.text(v,'name'),Wire.text(v,'name'),
        [Wire.text(v,'launcher'),Wire.text(v,'model'),Wire.text(v,'effort')].filter((label:string): boolean => !!label).join(' · '))));
    if (this.agentPanel === 'model') {
      const hint = this.startModelRow('').detail;
      const detail = [this.effectiveLauncher(),hint === tr('flow_use_default') ? '' : hint].filter((v:string): boolean => !!v).join(' · ');
      return [new LaunchChoice('',tr('admin_default'),detail)].concat(this.launchChoices.locked ? [] : this.launchChoices.models);
    }
    if (this.agentPanel === 'effort') return [new LaunchChoice('',tr('flow_use_default'))].concat(
      this.launchChoices.startEfforts(this.chosenLauncher()).map((v:string): LaunchChoice => new LaunchChoice(v,v)));
    if (this.agentPanel === 'permission') {
      const modes = resolveNewAgentPermissionModes(this.newAgentLauncherMeta());
      return [new LaunchChoice('', tr('phone_launcher_default'))].concat(
        modes.map((m: NewAgentPermissionChoice): LaunchChoice => new LaunchChoice(m.id, m.customLabel || this.permissionChoiceTitle(m.id),
          newAgentPermissionDetailKey(m.id) ? tr(newAgentPermissionDetailKey(m.id)) : '')));
    }
    return [];
  }
  selectedPickerId(): string {
    if (this.agentPanel === 'workspace') return this.selectedAgentTree()?.key || '';
    if (this.agentPanel === 'launcher') return this.launcher;
    if (this.agentPanel === 'preset') return this.agentPreset;
    if (this.agentPanel === 'permission') return this.agentPermissionMode;
    return this.agentPanel === 'model' ? this.agentModelId : this.agentEffort;
  }
  openAgentPicker(kind:string): void {
    if (this.switchingAgentMachine || this.creatingAgent || !this.agentOwnsMachine(this.chosenAgentMachine()) ||
      kind === 'model' && !!this.launchChoices.locked ||
      kind === 'effort' && this.launchChoices.startEfforts(this.chosenLauncher()).length === 0 ||
      kind === 'permission' && resolveNewAgentPermissionModes(this.newAgentLauncherMeta()).length === 0) return;
    this.startFailure = ''; this.startFailureUncertain = false; this.startFailureDesktopSetup = false; this.startFailureDefinitive = false; this.agentPanel = kind;
    if (kind === 'workspace' && !this.projectCatalog.loading) this.projectCatalog.refresh(this.model);
    else if (kind === 'folder') this.browseAgentFolder(this.directory);
    else if (kind === 'model') this.loadAgentModels();
  }
  private loadAgentModels(): void {
    const machine = this.chosenAgentMachine(), launcher = this.effectiveLauncher(), form = this.agentFormRevision, owner = this.agentModel;
    if (!launcher || !machine || !this.agentOwnsMachine(machine)) return;
    this.launchChoices.loadModels(owner,machine.id,launcher,Wire.text(this.chosenLauncher(),'agent_type',Wire.text(this.chosenLauncher(),'agent')) === 'codex').then((): void => {
      if (form === this.agentFormRevision && owner === this.agentModel && this.chosenAgentMachine()?.key() === machine.key() &&
          this.effectiveLauncher() === launcher) this.updateAgentEfforts();
    });
  }
  browseAgentFolder(path:string): void {
    const machine = this.chosenAgentMachine();
    if (machine && this.agentOwnsMachine(machine) && this.agentPanel === 'folder') this.launchChoices.folder(this.agentModel,machine.id,path);
  }
  chooseAgentOption(value:string): void {
    const refreshModels = this.agentPanel === 'launcher' || this.agentPanel === 'preset';
    if (this.agentPanel === 'workspace') {
      const tree = this.availableAgentTrees().find((t:ProjectWorktree): boolean => t.key === value);
      if (value && (!tree || !tree.pickerWorkspace)) return;
      this.pickedAgentTree = value;
      if (tree) this.directory = normalizeDirectoryInput(tree.cwd);
    } else if (this.agentPanel === 'folder') {
      if (value !== this.launchChoices.path || this.launchChoices.loading) return;
      this.pickedAgentTree = ''; this.directory = normalizeDirectoryInput(value);
    } else if (this.agentPanel === 'launcher') {
      this.launcher = value; this.agentPreset = ''; this.agentModelId = ''; this.agentEffort = ''; this.agentPermissionMode = ''; this.launchChoices.clear();
    } else if (this.agentPanel === 'preset') {
      const preset = this.agentPresets.find((v:Record<string,Object>): boolean => Wire.text(v,'name') === value);
      this.agentPreset = value;
      if (preset) this.launcher = Wire.text(preset,'launcher');
      this.agentModelId = preset ? Wire.text(preset,'model') : ''; this.agentEffort = preset ? Wire.text(preset,'effort') : '';
      this.agentPermissionMode = preset ? Wire.text(preset, 'permission_mode') : '';
      this.launchChoices.clear();
    } else if (this.agentPanel === 'model') {
      if (this.launchChoices.locked && value) return;
      this.agentPreset = ''; this.agentModelId = this.launchChoices.selectedModelId(value); this.updateAgentEfforts();
      this.agentEffort = this.startAgentEffort();
    } else if (this.agentPanel === 'effort') {
      const options = this.launchChoices.startEfforts(this.chosenLauncher());
      if (!options.length || value && !options.includes(value)) return;
      this.agentPreset = ''; this.agentEffort = value;
    } else if (this.agentPanel === 'permission') {
      const options = resolveNewAgentPermissionModes(this.newAgentLauncherMeta());
      if (!options.length || value && !options.some((opt: NewAgentPermissionChoice): boolean => opt.id === value)) return;
      this.agentPreset = '';
      this.agentPermissionMode = value;
    }
    this.agentWaitingForReconnect = false;
    this.agentReconnectRetry?.disarm();
    this.closeAgentPanel(); this.saveAgentDraft();
    if (refreshModels) this.loadAgentModels();
  }
  closeAgentPanel(): void {
    if (this.startWorktree.busy) return;
    this.launchChoices.cancelRead(); this.startWorktree.close(); this.startTreeSource = undefined; this.agentPanel = '';
  }
  makeChildFromAgent(): void {
    const tree = this.selectedAgentTree();
    if (!tree || !tree.permits('create')) return;
    this.startTreeSource = tree; this.agentPanel = 'worktree'; this.startWorktree.open(this.model,tree,'create');
  }
  async selectNewAgentTree(check:boolean = false, replay:boolean = false): Promise<void> {
    const source = this.startTreeSource, owner = this.agentModel, form = this.agentFormRevision, root = this.model;
    if (!source) return;
    const change = check ? await this.startWorktree.reconcile(replay) : await this.startWorktree.submit();
    if (!change || form !== this.agentFormRevision || this.agentPanel !== 'worktree' || this.startTreeSource !== source) return;
    await this.projectCatalog.saveParent(owner,source,change.id,change.path,change.parent).catch((): void => {});
    await this.projectCatalog.refresh(root);
    if (form !== this.agentFormRevision || this.agentPanel !== 'worktree' || this.startTreeSource !== source) return;
    const key = JSON.stringify([source.group,source.manager,source.machine,source.source,change.id]);
    this.pickedAgentTree = key; this.directory = normalizeDirectoryInput(change.path); this.closeAgentPanel(); this.saveAgentDraft();
    if (!this.projectCatalog.tree(key)) this.startFailure = 'project_gone';
  }
  private startModelRow(picked: string): LaunchChoice {
    const inherited = this.agentUsesModelSettings && this.effectiveLauncher() === this.defaultLauncherName ? this.agentConfiguredModel : '';
    return this.launchChoices.modelPresentation(picked,inherited,this.chosenLauncher(),!!this.launcher,tr);
  }
  launchRowTitle(key:string): string {
    if (key === 'workspace') return tr('workspace');
    if (key === 'folder') return this.directory ? this.directory.split('/').filter((part:string): boolean => !!part).pop() || '/' : tr('directory');
    if (key === 'preset') return this.agentPreset ? tr('phone_start_named_preset').replace('{preset}',this.agentPreset) : tr('phone_start_preset');
    if (key === 'launcher') return this.launcher || (this.machineDefaultLabel ? tr('admin_default')+' · '+this.machineDefaultLabel : tr('launcher'));
    if (key === 'model') return this.startModelRow(this.agentModelId).title;
    if (key === 'permission') return tr('permission_mode');
    return tr('flow_effort');
  }
  launchRowDetail(key:string): string {
    if (key === 'workspace') return this.selectedAgentTree()?.title || tr('flow_choose_folder');
    if (key === 'folder') return this.agentPathLabel(this.directory || Wire.text(this.chosenAgentMachine()?.data() || {},'home') || '~');
    if (key === 'preset') return this.agentTierProfile;
    if (key === 'launcher') return this.launcher ? Wire.text(this.chosenLauncher(),'model') : '';
    if (key === 'model') return this.startModelRow(this.agentModelId).detail;
    if (key === 'permission') return this.permissionChoiceTitle(sentNewAgentPermissionMode(this.agentPermissionMode, this.newAgentLauncherMeta()));
    return this.agentEffort || tr('flow_use_default');
  }
  selectedTreeKind(tree: ProjectWorktree): string {
    const kind = tr(tree.workspaceKind === 'folder' ? 'phone_session_folder' : tree.main ? 'project_primary' : 'project_worktree');
    return kind+(tree.workspaceKind !== 'folder' && tree.branch && tree.branch !== tree.title ? ' · '+tree.branch : '');
  }
  agentPathLabel(path:string): string {
    const machine = this.chosenAgentMachine(), home = machine ? Wire.text(machine.data(),'home').replace(/\/+$/,'') : '';
    return home && (path === home || path.startsWith(home + '/')) ? '~' + path.slice(home.length) : path;
  }
  machineChoiceDetail(row:ResourceRow):string {
    if (!this.agentMachineOnline(row)) return tr('offline');
    const group = this.model.profiles.length > 1 ? this.model.groupName(row) : '';
    return group || Wire.text(row.data(),'hostname') || tr('online');
  }
  blockerActionLabel(blocker: AgentStartBlocker): string {
    if (blocker.recovery === 'waitReconnect') {
      return tr(this.agentWaitingForReconnect ? 'cancel' : 'start_blocker_wait_reconnect');
    }
    if (blocker.recovery === 'pickOnlineMachine') return tr('start_blocker_pick_online_machine');
    if (blocker.recovery === 'pickFolder') return tr('start_blocker_choose_folder_btn');
    if (blocker.recovery === 'pickLauncher') return tr('start_blocker_choose_launcher_btn');
    if (blocker.recovery === 'focusPrompt') return tr('start_blocker_write_message_btn');
    return '';
  }
  async autoStartAfterReconnect(): Promise<void> {
    const retry = this.agentReconnectRetry, token = retry.token, revision = this.agentFormRevision;
    const owner = this.agentModel, generation = owner.connectionGeneration(), scope = owner.scope();
    const intent = this.machineIntent, machine = this.chosenAgentMachine();
    const current = (): boolean => this.showSheet && this.sheetKind === 'newagent' && revision === this.agentFormRevision &&
      retry === this.agentReconnectRetry && retry.token === token && owner === this.agentModel && owner.connected &&
      owner.owns(generation, scope) && intent === this.machineIntent && !!machine && this.sameMachine(machine, this.chosenAgentMachine());
    if (!current()) return;
    if (!this.launchListReady) {
      await this.loadAgentLaunchers();
      if (!current()) return;
    }
    if (!this.directory && !this.pickedAgentTree) {
      await this.loadInitialAgentDirectory();
      if (!current()) return;
    }
    if (this.canStartAgent() && current()) await this.createAgent();
  }
  currentDiscardSnapshot(): AgentLaunchDiscardSnapshot { return { ownerScope: this.agentModel.scope(), generation: this.agentModel.connectionGeneration(), formRevision: this.agentFormRevision, draftKey: this.agentDraftKey(), fingerprint: this.agentFingerprint() }; }
  canDiscardCurrentAgentLaunch(): boolean { return canDiscardFailedAgentLaunch({ hasFailure: !!this.startFailure, creating: this.creatingAgent, uncertain: this.startFailureUncertain, desktopSetupIncomplete: this.startFailureDesktopSetup, definitive: this.startFailureDefinitive, operationBlocked: this.agentModel.operationBlocked('/api/v1/sessions') }); }
  hasUnsentAgentLaunchContent(): boolean { return hasUnsentFailedLaunchContent({ prompt: this.newTask, stagedAttachmentCount: (this.newAgentAttachments?.hasItems || this.newAgentAttachments?.uploading || this.newAgentAttachments?.needsPostStartDelivery()) ? 1 : 0, hasForwardedContent: !!this.chatForward.newFor(this.agentModel) }); }
  closeNewAgentSheet(snapshot?: AgentLaunchDiscardSnapshot): void { if (snapshot && (!this.showSheet || this.sheetKind !== 'newagent' || !matchesDiscardSnapshot(snapshot, this.currentDiscardSnapshot()))) return; this.agentWaitingForReconnect = false; this.agentReconnectRetry?.disarm(); this.showSheet = false; }
  cancelFreshNewAgentSheet(): void { this.newAgentAttachments?.cancelUploads(); this.newAgentAttachments?.reset(); this.chatForward.clearNew(); this.closeNewAgentSheet(); }
  discardFailedAgentLaunch(snapshot?: AgentLaunchDiscardSnapshot): void {
    if ((snapshot && !matchesDiscardSnapshot(snapshot, this.currentDiscardSnapshot())) || !this.canDiscardCurrentAgentLaunch()) return;
    const owner = this.agentModel, draftKey = this.agentDraftKey();
    this.newAgentAttachments?.cancelUploads(); this.newAgentAttachments?.reset(); this.chatForward.clearNew();
    this.newTask = ''; this.agentPermissionMode = ''; this.startInNewWorktree = false; this.startWorktreeBranch = '';
    this.startFailure = ''; this.startFailureUncertain = false; this.startFailureDesktopSetup = false; this.startFailureDefinitive = false; this.agentErrorHeight = 0;
    if (draftKey && owner) owner.saveView(draftKey, '').catch((): void => {}); this.closeNewAgentSheet();
  }
  async loadAgentLaunchers(): Promise<void> {
    const rev = ++this.launcherRevision, form = this.agentFormRevision, owner = this.agentModel, machine = this.chosenAgentMachine()?.id;
    this.agentLauncherOptions = []; this.agentLauncherLabels = []; this.agentPresets = []; this.agentTierProfile = ''; this.machineDefaultLabel = ''; this.launchListReady = false; this.loadingLaunchers = false; this.launcherData = []; this.blockedLaunchers = []; this.defaultLauncherName = ''; this.agentUsesModelSettings = false; this.agentConfiguredModel = '';
    if (!machine || !owner.connected) return;
    const scope = owner.scope(), epoch = owner.connectionGeneration();
    this.loadingLaunchers = true;
    try {
      const replies = await Promise.all([
        owner.repo().call('/api/v1/machines/' + encodeURIComponent(machine) + '/launchers?purpose=agent.new'),
        owner.repo().call('/api/v1/model-config/purposes/agent.new').catch((): Record<string,Object> => Wire.payload([],[]))
      ]);
      const reply = replies[0];
      if (rev !== this.launcherRevision || form !== this.agentFormRevision || !owner.owns(epoch,scope) || this.chosenAgentMachine()?.id !== machine) return;
      const standard = Wire.object(reply,'default');
      const purpose = Wire.object(replies[1],'purpose'), configured = Wire.object(purpose,'effective');
      this.agentUsesModelSettings = Wire.text(purpose,'id') === 'agent.new';
      const configuredProvider = this.agentUsesModelSettings ? Wire.text(configured,'provider') : '';
      this.agentConfiguredModel = configuredProvider ? Wire.text(configured,'model') : '';
      this.defaultLauncherName = (configuredProvider || Wire.text(standard,'provider')).replace(/^launcher\./,'');
      const machineProvider = Wire.text(standard,'provider').replace(/^launcher\./,''), machineModel = Wire.text(standard,'model');
      const label = machineProvider || machineModel ? [machineProvider,machineModel] : [this.defaultLauncherName,this.agentConfiguredModel];
      this.machineDefaultLabel = label.filter((v:string): boolean => !!v).join(' · ');
      const allowed = Wire.rows(reply, 'launchers').filter((item: Record<string,Object>): boolean => !!Wire.text(item,'name') && !Object.keys(Wire.object(item,'block')).length);
      this.launcherData = allowed; this.launchListReady = Array.isArray(reply['launchers']);
      const blocked = Wire.rows(reply,'launchers').filter((v:Record<string,Object>): boolean => !!Object.keys(Wire.object(v,'block')).length)
        .concat(Wire.rows(reply,'unavailable'));
      this.blockedLaunchers = blocked.filter((v:Record<string,Object>): boolean => !!Wire.text(v,'name')).map((v:Record<string,Object>): LaunchChoice => {
        const reason = Wire.text(Wire.object(v,'block'),'reason') || Wire.text(v,'reason') || tr('offline');
        return new LaunchChoice(Wire.text(v,'name'),builtinLauncherTitle(Wire.text(v,'name'),Wire.text(v,'display_name'),Wire.object(v,'driver')),reason,true);
      });
      this.agentLauncherOptions = allowed.map((item: Record<string,Object>): string => Wire.text(item,'name'));
      this.agentTierProfile = Wire.text(Wire.object(reply,'tiers_profile'),'name');
      this.agentPresets = Wire.rows(reply,'tiers').filter((v:Record<string,Object>): boolean => !!Wire.text(v,'name') && this.agentLauncherOptions.includes(Wire.text(v,'launcher')));
      this.agentLauncherLabels = allowed.map((item: Record<string,Object>): string => builtinLauncherTitle(Wire.text(item,'name'),Wire.text(item,'display_name'),Wire.object(item,'driver')));
      if (!this.agentPanel) this.loadAgentModels();
    } catch (_) { /* Older nodes support entering the existing launcher name directly. */ }
    finally {
      if (rev === this.launcherRevision && form === this.agentFormRevision) {
        this.loadingLaunchers = false;
      }
    }
  }
  private agentDraftKey(): string { return 'new-agent:' + (this.agentWorktree?.key || this.agentTodo?.id || 'standalone'); }
  async prepareAgent(todo?: ResourceRow, tree?: ProjectWorktree, keepForward: boolean = false, atDestination?: () => boolean, computer?: ResourceRow): Promise<void> {
    if (!keepForward) this.chatForward.clearNew();
    if (this.sheetKind === 'newagent') this.showSheet = false;
    this.clearFormTransientState();
    const revision = ++this.agentFormRevision, generation = this.model.connectionGeneration(), scope = this.model.scope();
    const navigation = this.host.navigationIntent();
    const current = (): boolean => revision === this.agentFormRevision && navigation === this.host.navigationIntent() &&
      this.model.owns(generation,scope) && (!atDestination || atDestination());
    this.focusedAgentField = ''; this.agentTabName = '';
    this.startTreeSource = undefined; this.startWorktree.close(); this.startFailure = ''; this.startFailureUncertain = false; this.startFailureDesktopSetup = false; this.startFailureDefinitive = false; this.agentPanel = '';
    this.launchChoices.clear(); this.recentSetups = []; this.recentAgentDirectories = []; this.agentModelId = ''; this.agentEffort = ''; this.agentPermissionMode = ''; this.loadingLaunchers = false;
    this.startInNewWorktree = false; this.startWorktreeBranch = '';
    this.machineIntent++; this.switchingAgentMachine = false; this.agentMachineKey = ''; this.agentPreset = ''; this.projectCatalog.startError = false; this.host.closeReader(); this.creatingAgent = false; this.newTask = ''; this.directory = ''; this.launcher = ''; this.agentTodo = todo; this.agentWorktree = undefined; this.pickedAgentTree = '';
    try {
      let owner = computer ? await this.model.viewFor(computer) : todo ? await this.model.viewFor(todo) : this.model;
      if (tree) {
        const machine = this.model.directoryMachines.find((row: ResourceRow): boolean => row.group === tree.group && row.manager === tree.manager && row.id === tree.machine);
        if (!tree.canStart || !machine || !this.agentMachineOnline(machine)) throw new Error('request_updated');
        owner = await this.model.viewFor(machine);
      }
      if (!current()) return;
      this.agentModel = owner; this.agentWorktree = tree;
      if (tree) {
        const index = this.agentMachines().findIndex((row: ResourceRow): boolean => row.id === tree.machine);
        if (index < 0 || !owner.connected) throw new Error('request_updated');
        this.agentMachineKey = this.machineKey(this.agentMachines()[index]);
      }
      if (!tree && !this.projectCatalog.projects.length && !this.projectCatalog.loading) this.projectCatalog.refresh(this.model);
      const raw = await owner.loadView(this.agentDraftKey());
      if (!current()) return;
      const saved = Wire.parse(raw); this.newTask = Wire.text(saved, 'task', todo ? todo.title + (Wire.text(todo.data(), 'notes') ? '\n\n' + Wire.text(todo.data(), 'notes') : '') : '');
      const savedMachine = Wire.text(saved, 'machine');
      if (computer) {
        const target = this.agentMachines().find((candidate: ResourceRow): boolean => this.sameMachine(candidate, computer));
        if (!target || !this.agentOwnsMachine(target)) throw new Error('request_updated');
        this.agentMachineKey = this.machineKey(target);
      } else if (!tree) {
        const local = this.agentMachines().filter((row: ResourceRow): boolean => this.agentOwnsMachine(row) && this.agentMachineOnline(row));
        const target = local.find((row: ResourceRow): boolean => row.id === savedMachine) || local[0];
        if (target) this.agentMachineKey = this.machineKey(target);
      }
      // Only the prompt follows a fallback or an explicit switch to another computer.
      if (savedMachine && savedMachine === this.chosenAgentMachine()?.id) {
        if (!tree) {
          this.pickedAgentTree = Wire.text(saved, 'tree');
          this.directory = usableProjectFolder(Wire.text(saved, 'directory')) || '';
        }
        this.launcher = Wire.text(saved, 'launcher'); this.agentPreset = Wire.text(saved,'preset');
        this.agentModelId = Wire.text(saved,'model'); this.agentEffort = Wire.text(saved,'effort');
      }
      if (tree) this.directory = normalizeDirectoryInput(tree.cwd);
      this.sheetKind = 'newagent'; this.showSheet = true;
      const first = this.chosenAgentMachine();
      if (first && first.group && (first.group !== owner.profile.id || first.manager !== owner.profile.manager)) this.pickAgentMachine(first,true);
      else { this.loadAgentLaunchers(); this.loadRecentSetups(); }
    } catch (error) { if (current()) {
        if (tree) this.projectCatalog.startError = true;
        this.model.reportError(error as Error);
      } }
  }
  saveAgentDraft(): void {
    if (this.sheetKind !== 'newagent' || !this.showSheet) return;
    const owner = this.agentModel, generation = owner.connectionGeneration(), scope = owner.scope();
    owner.saveView(this.agentDraftKey(), JSON.stringify(Wire.payload(['task', 'directory', 'launcher', 'machine', 'tree', 'preset','model','effort'], [this.newTask, this.directory, this.launcher, this.chosenAgentMachine()?.id || '', this.pickedAgentTree,this.agentPreset,this.agentModelId,this.agentEffort])))
      .catch((): void => { if (owner.owns(generation, scope)) owner.error = 'cache_unavailable'; });
  }
  machineKey(row:ResourceRow): string {
    return JSON.stringify([row.group || this.agentModel.profile.id,row.manager || this.agentModel.profile.manager,row.id]);
  }
  sameMachine(a:ResourceRow,b:ResourceRow|undefined):boolean { return !!b && this.machineKey(a) === this.machineKey(b); }
  private agentOwnsMachine(row:ResourceRow|undefined):boolean {
    return !!row && (!row.group || row.group === this.agentModel.profile.id) && (!row.manager || row.manager === this.agentModel.profile.manager);
  }
  agentMachineOnline(row:ResourceRow):boolean {
    const data = row.data();
    return row.state !== 'offline' && Wire.bool(data,'online',true) && Wire.text(data,'trust') !== 'pending' && !Wire.bool(data,'pending_confirm') && !Wire.bool(data,'pending');
  }
  agentMachines():ResourceRow[] {
    const owner = this.agentModel;
    if (this.agentWorktree || this.agentTodo) return owner.machines.filter((v:ResourceRow): boolean => !v.manager || v.manager === owner.profile.manager);
    return this.model.directoryMachines.length ? this.model.directoryMachines : owner.machines;
  }
  async pickAgentMachine(row:ResourceRow,force:boolean = false):Promise<void> {
    if (!this.agentMachineOnline(row) || !force && this.sameMachine(row,this.chosenAgentMachine()) && this.agentOwnsMachine(row) && this.agentModel.connected || this.agentWorktree && row.id !== this.agentWorktree.machine) return;
    const intent = ++this.machineIntent, form = this.agentFormRevision, root = this.model, epoch = root.connectionGeneration(), scope = root.scope();
    this.agentWaitingForReconnect = false; this.agentReconnectRetry?.disarm();
    this.newAgentAttachments?.syncMachine(this.machineKey(row), row.title || row.id);
    this.agentMachineKey = this.machineKey(row); this.switchingAgentMachine = true; this.startFailure = ''; this.startFailureUncertain = false; this.startFailureDesktopSetup = false; this.startFailureDefinitive = false; this.launcherRevision++;
    this.launchChoices.clear(); this.recentSetups = []; this.recentAgentDirectories = []; this.pickedAgentTree = ''; this.directory = ''; this.launcher = ''; this.agentPreset = ''; this.agentModelId = ''; this.agentEffort = ''; this.agentPermissionMode = ''; this.loadingLaunchers = false;
    try {
      const owner = await root.viewFor(row);
      if (intent !== this.machineIntent || form !== this.agentFormRevision || !root.owns(epoch,scope)) return;
      if (!owner.connected) throw new Error('offline');
      this.agentModel = owner; this.saveAgentDraft(); this.loadAgentLaunchers(); this.loadRecentSetups();
    } catch (error) { if (intent === this.machineIntent && form === this.agentFormRevision) this.startFailure = (error as Error).message || 'offline'; }
    finally { if (intent === this.machineIntent && form === this.agentFormRevision) this.switchingAgentMachine = false; }
  }
  async loadInitialAgentDirectory(): Promise<void> {
    const machine = this.chosenAgentMachine(), owner = this.agentModel, revision = this.agentFormRevision, intent = this.machineIntent;
    if (!machine || this.agentWorktree || !this.agentOwnsMachine(machine)) return;
    const epoch = owner.connectionGeneration(), scope = owner.scope();
    const current = (): boolean => owner === this.agentModel && owner.owns(epoch, scope) && this.agentFormRevision === revision &&
      this.machineIntent === intent && this.showSheet && this.sheetKind === 'newagent' && this.sameMachine(machine, this.chosenAgentMachine());
    try {
      const result = await owner.repo().call('/api/v1/machines/'+encodeURIComponent(machine.id)+'/dirs?path=');
      if (!current()) return;
      this.recentAgentDirectories = recentLaunchDirectories(result);
      if (!this.pickedAgentTree && !this.agentPanel && !usableProjectFolder(this.directory)) {
        const history = (owner.sessions || []).map((row: ResourceRow): RecentSessionFolderCandidate => ({
          machineId: row.machine,
          manager: row.manager,
          group: row.group,
          assistant: Wire.bool(row.data(), 'assistant'),
          archived: Wire.bool(row.data(), 'archived'),
          cwd: row.path || Wire.text(row.data(), 'cwd'),
          updatedAt: Wire.text(row.data(), 'updated_at', Wire.text(row.data(), 'last_at'))
        }));
        this.directory = resolveDefaultAgentFolder({
          saved: this.directory,
          recentDirs: this.recentAgentDirectories.map((item: LaunchChoice): string => item.id),
          sessions: history,
          machineId: machine.id,
          machineManager: owner.profile.manager,
          machineGroup: owner.profile.id,
          machineHome: Wire.text(machine.data(), 'home'),
          dirsPath: Wire.text(result, 'path')
        });
      }
    } catch (_) {
      if (current() && !this.pickedAgentTree && !this.agentPanel && !usableProjectFolder(this.directory)) {
        const home = Wire.text(machine.data(), 'home');
        this.directory = resolveDefaultAgentFolder({
          saved: this.directory,
          machineId: machine.id,
          machineManager: owner.profile.manager,
          machineGroup: owner.profile.id,
          machineHome: home
        });
      }
    }
  }
  private async loadRecentSetups():Promise<void> {
    this.loadInitialAgentDirectory();
    const owner = this.agentModel, form = this.agentFormRevision, epoch = owner.connectionGeneration(), scope = owner.scope();
    try {
      const list = loadAgentSetups(await owner.loadView('recent-agent-setups'));
      if (form === this.agentFormRevision && owner === this.agentModel && owner.owns(epoch,scope)) this.recentSetups = list;
    } catch (_) { /* Recent entries are optional. */ }
  }
  recentFolderTitle(setup:RecentAgentSetup):string {
    const machine = this.agentMachines().find((row:ResourceRow): boolean => this.machineKey(row) === setup.machine);
    const cwd = setup.cwd.replace(/\/+$/,'') || setup.cwd;
    if (machine && cwd === Wire.text(machine.data(),'home') && cwd) return '~';
    return cwd.split('/').filter((part:string): boolean => !!part).pop() || cwd || tr('project_temporary_session');
  }
  recentMachineTitle(setup:RecentAgentSetup):string {
    return this.agentMachines().find((m:ResourceRow): boolean => this.machineKey(m) === setup.machine)?.title || tr('machines');
  }
  async reuseSetup(setup:RecentAgentSetup):Promise<void> {
    const row = this.agentMachines().find((m:ResourceRow): boolean => this.machineKey(m) === setup.machine);
    if (!row || !this.agentMachineOnline(row)) { this.startFailure = 'offline'; return; }
    await this.pickAgentMachine(row);
    if (!this.sameMachine(row,this.chosenAgentMachine()) || this.startFailure || !this.showSheet) return;
    this.pickedAgentTree = setup.tree; this.directory = setup.cwd; this.launcher = setup.launcher;
    this.agentModelId = setup.model; this.agentEffort = setup.effort; this.agentPreset = setup.preset; this.saveAgentDraft();
  }
  availableAgentTrees(): ProjectWorktree[] {
    const machine = this.chosenAgentMachine(), owner = this.agentModel, rows: ProjectWorktree[] = [];
    if (!machine || !this.agentOwnsMachine(machine)) return rows;
    for (const project of this.projectCatalog.projects) {
      for (const tree of project.trees) {
        if (tree.canStart && tree.machine === machine.id && tree.group === owner.profile.id && tree.manager === owner.profile.manager) rows.push(tree);
      }
    }
    return rows;
  }
  selectedAgentTree():ProjectWorktree|undefined {
    if (this.pickedAgentTree) return this.availableAgentTrees().find((tree:ProjectWorktree): boolean => tree.key === this.pickedAgentTree);
    if (!this.agentWorktree) return undefined;
    const preset = this.agentWorktree;
    if (preset.receiptCurrent && !preset.receiptCurrent()) return undefined;
    const current = preset.receiptCurrent ? this.projectCatalog.selectedWorktree(preset.key) : this.projectCatalog.tree(preset.key);
    return current && current.cwd === preset.cwd && (!preset.receiptCurrent || current.matchesCreated(preset)) ? current : undefined;
  }
  chosenAgentMachine():ResourceRow|undefined {
    const machines = this.agentMachines();
    if (this.agentMachineKey) return machines.find((row:ResourceRow): boolean => this.machineKey(row) === this.agentMachineKey);
    if (this.agentWorktree) return machines.find((row:ResourceRow): boolean => row.id === this.agentWorktree?.machine);
    return machines.find((row:ResourceRow): boolean => this.agentMachineOnline(row));
  }
  agentFingerprint(): string { return JSON.stringify([this.agentModel.scope(), this.agentTodo?.id || '', this.chosenAgentMachine()?.id || '', this.newTask, this.agentTabName, this.directory, this.launcher, this.agentModelId, this.agentEffort, this.agentPermissionMode, this.agentWorktree?.key || this.pickedAgentTree, this.selectedAgentTree()?.key || '', this.selectedAgentTree()?.cwd || '', this.startInNewWorktree, this.startWorktreeBranch]); }
  async createAgent(): Promise<void> {
    const machine = this.chosenAgentMachine(), tree = this.selectedAgentTree(); if (!machine || !this.canStartAgent()) return;
    const owner = this.agentModel, ownerGeneration = owner.connectionGeneration(), ownerScope = owner.scope();
    const root = this.model, rootGeneration = root.connectionGeneration(), rootScope = root.scope();
    const revision = this.agentFormRevision, fingerprint = this.agentFingerprint(), draftKey = this.agentDraftKey();
    const navigation = this.host.navigationIntent();
    const ownsConnection = (): boolean => owner.owns(ownerGeneration, ownerScope) && root === this.model && root.owns(rootGeneration, rootScope);
    const currentForm = (): boolean => ownsConnection() && owner === this.agentModel && revision === this.agentFormRevision;
    const canNavigate = (): boolean => currentForm() && navigation === this.host.navigationIntent();
    const valid = (): boolean => currentForm() && this.showSheet && this.sheetKind === 'newagent' && fingerprint === this.agentFingerprint() &&
      (!this.agentWorktree?.receiptCurrent || this.selectedAgentTree()?.canStart === true && !!this.chosenAgentMachine() && this.agentMachineOnline(this.chosenAgentMachine()!));
    let createdWorktreePath = '', createdWorktreeHost = '';
    const rollback = async (): Promise<void> => {
      if (!createdWorktreePath || !owner.connected || !ownsConnection()) return;
      await WorktreeActions.removeAgentWorktree(owner, machine.id, createdWorktreePath, createdWorktreeHost, true, false).catch((): void => {});
    };
    let awaitingCreation = false, refusedDispatch = false;
    const admit = (): boolean => {
      const allowed = valid();
      if (!allowed) refusedDispatch = true;
      return allowed;
    };
    this.creatingAgent = true; this.startFailure = ''; this.startFailureUncertain = false; this.startFailureDesktopSetup = false; this.startFailureDefinitive = false;
    try {
      const effort = this.startAgentEffort();
      const permissionMode = sentNewAgentPermissionMode(this.agentPermissionMode, this.newAgentLauncherMeta());
      let submittedDir = normalizeSubmittedDirectory(this.directory, tree?.cwd);
      let boundWorkspaceId = tree?.boundStart ? tree.sourceId : '';
      let boundHost = tree?.boundStart ? tree.source : '';
      if (this.startInNewWorktree && submittedDir && !tree) {
        const added = await WorktreeActions.createAgentWorktree(
          owner,
          machine.id,
          submittedDir,
          this.startWorktreeBranch.trim(),
          agentWorktreeNameHint(this.newTask, submittedDir),
          '',
          this.model.language === 'default' ? '' : this.model.language
        );
        if (added.path) {
          submittedDir = added.path;
          createdWorktreePath = added.path;
        }
        if (added.workspace_id) {
          boundWorkspaceId = added.workspace_id;
          if (!boundHost) boundHost = 'herdr';
          createdWorktreeHost = boundHost;
        }
        if (!valid()) {
          void rollback();
          return;
        }
      }
      const batch = this.newAgentAttachments?.needsPostStartDelivery() ? this.newAgentAttachments.deliveryBatch() : undefined;
      const forwarded = this.chatForward.newFor(owner);
      const hasForwardImages = !!forwarded?.images.length;
      const note = this.newTask, prompt = this.chatForward.newPrompt(owner, note);
      awaitingCreation = true;
      const row = await owner.createAgent(batch ? '' : prompt, machine, submittedDir, this.launcher, this.agentTodo?.id || '',
        admit, boundWorkspaceId, boundHost, this.agentModelId, effort, this.agentTabName, '', permissionMode);
      awaitingCreation = false;
      if (!ownsConnection()) return;
      row.group = owner.profile.id; row.manager = owner.profile.manager;

      // Once the Hub has created the session, record setup and dismiss the Start sheet before post-create
      // delivery so a failed attachment upload never causes a duplicate createAgent() on retry.
      if (currentForm()) {
        const setup = new RecentAgentSetup(); setup.machine = this.machineKey(machine); setup.cwd = submittedDir; setup.tree = tree?.key || '';
        setup.launcher = this.launcher; setup.model = this.agentModelId; setup.effort = effort; setup.preset = this.agentPreset;
        const updated = rememberAgentSetup(this.recentSetups,setup);
        owner.saveView('recent-agent-setups',JSON.stringify(Wire.payload(['entries'],[updated]))).catch((): void => {});
        this.clearFormTransientState();
        this.showSheet = false; this.newTask = ''; this.agentPermissionMode = ''; this.startInNewWorktree = false; this.startWorktreeBranch = '';
        this.startFailure = ''; this.startFailureUncertain = false; this.startFailureDesktopSetup = false; this.startFailureDefinitive = false;
        owner.saveView(draftKey, '').catch((): void => {});
      }
      // A replacement form owns its own UI, not the accepted session's first message.
      try {
        if (batch) await batch.deliverAfterCreate(owner, row, hasForwardImages ? '' : prompt, ownsConnection);
        if (forwarded) await this.chatForward.afterNew(owner, row, forwarded, note, ownsConnection, canNavigate);
      } catch (deliveryError) {
        if (ownsConnection()) owner.reportError(deliveryError as Error);
      }
      if (!canNavigate()) return;
      if (this.host.projectPlace() || this.agentTodo) this.host.openLinkedResource(row); else this.host.openPickedChat(row);
    } catch (error) {
      if (!ownsConnection()) return;
      const fields = Wire.record(error as Object);
      const message = Wire.text(fields, 'message') || 'failed';
      const code = Wire.text(fields, 'code'), status = Wire.number(fields, 'status');
      const pending = Wire.bool(fields, 'resultPending'), uncertain = Wire.bool(fields, 'resultUnknown');
      const blocked = owner.operationBlocked('/api/v1/sessions');
      const failure = classifyAgentLaunchFailure({ message: message, code: code, status: status,
        resultUnknown: uncertain, resultPending: pending, operationBlocked: blocked });
      // Only our own pre-dispatch veto proves a request_updated failure never reached the Hub.
      const notSent = refusedDispatch && (code || message) === 'request_updated' && status === 0 && !pending && !uncertain && !blocked;
      if (awaitingCreation && (notSent || failure.definitive)) await rollback();
      if (!valid()) return;
      this.startFailureUncertain = failure.uncertain; this.startFailureDesktopSetup = failure.desktopSetupIncomplete;
      this.startFailureDefinitive = failure.definitive; this.startFailure = worktreeErrorKey(message);
    } finally {
      // Release only this revision's busy lock, even if its connection was lost.
      if (revision === this.agentFormRevision) this.creatingAgent = false;
    }
  }
}
