import { DeviceMark } from '../design/DeviceMark';
import type { MachinePlatform } from '../models/DeviceIdentity';
import { machinePlatform } from '../models/DeviceIdentity';
import { bindingPermission } from '../core/PhoneSettingsPermissions';
import { modelProviderInfos, modelProviderOptionLabels } from '../core/ModelProviderLabels';
import { PhoneSectionTitle, PhoneSettingsRow, PhoneStyle } from '../design/PhoneStyle';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { Symbols } from '../design/Symbols';
import { IconActions } from '../design/IconActions';
import { ButtonStyles } from '../design/Controls';
import { SelectStyles } from '../design/Controls';
import { ComposeListItemV2, ContentItemV2, LengthMetrics } from '@kit.ArkUI';
import { ClientModel } from '../models/ClientModel';
import { ManagementModel, ManagementRow, ManagementInput } from '../models/ManagementModel';
import { ResourceRow, Wire } from '../models/Wire';
import { BoundRow, reconcileBoundRows } from '../models/RowBinding';
import { Tokens } from '../design/Tokens';
import { tr, trError } from '../design/Strings';
import { nativeNotifications, NativeNotifications } from '../platform/NativeNotifications';
import { listScheduleTemplates } from '../core/ScheduleTemplates';
import type { ScheduleTemplate } from '../core/ScheduleTemplates';
import { DeviceLook, deviceLook } from '../models/DeviceLook';
import { evaluateDefaultLauncherHealth } from '../core/LauncherFleetHealth';
import type { DefaultLauncherHealthReport } from '../core/LauncherFleetHealth';
import {
  formatExtensionTurnOffWarningMessage,
  parseExtensionTurnOffWarnings
} from '../core/LarkBotTokenSource';
import { SpeedOption, speedOptionsForSession } from '../core/ModelSpeed';
import {
  applyTriageSwitch,
  canToggleTriageSwitch,
  parseTriageSwitches,
  replyReminderMinutesOf,
  serializeTriageSwitches
} from '../core/TriageSettings';
import type { TriageSwitchKey } from '../core/TriageSettings';
import { AgentWorkspace } from '../models/AgentWorkspace';
import { Colors } from '../design/Colors';
import { PhoneAppearanceSettings } from './PhoneAppearanceSettings';
import { ConversationLayoutSettings } from './ConversationLayoutSettings';
import type { UIPlacementFormFactor } from '../core/UIPlacementProjection';
import { DeviceLookPicker } from './DeviceLookPicker';
import { LicenseNotices } from './LicenseNotices';
import { LiveViewSettingsCard } from './LiveViewSettingsCard';
import { TriageExampleCard } from './TriageExampleCard';
import type { TriageExampleKind } from './TriageExampleCard';
import { UrgentCallSettingsPage } from './UrgentCallSettingsPage';
import { LabsSettingsPage } from './LabsSettingsPage';
import { AssistantWatchesPage } from './AssistantWatchesPage';
import { IntegrationsV2Page } from './IntegrationsV2Page';
import { SettingsV2View } from './SettingsV2View';
import { RepositoriesSettingsPage, SkillsSettingsPage } from './SettingsV2Subpages';
import { SavedPromptsSheet } from './SavedPromptsSheet';
import { isSettingsV2CategoryPage, parseSettingsV2CategoryPage } from '../core/SettingsV2Registry';
import type { HarmonySettingsConflict } from '../core/IntegrationsV2';
import { INTEGRATIONS_MANAGER_HEADER, parseSettingsMovedConflict } from '../core/IntegrationsV2';
import { extractCodeIntelContributionsFromExtension } from '../core/CodeIntelligence';
import { ScheduleTagBadges, ScheduleTagEditor, ScheduleTagFilter } from './ScheduleTags';
import {
  decodeScheduledRunPhase,
  parseScheduledRunRecord,
  resolveScheduleExecutionSummary,
  resolveScheduledRunChatTarget,
  resolveTaskLastOutcome,
  scheduledRunPhaseLabelKey,
  scheduledRunPhaseTone
} from '../core/ScheduledRunOutcomes';
import type { ScheduledRunPhase } from '../core/ScheduledRunOutcomes';
import { CronScheduleEditor } from './CronScheduleEditor';
import { PostPairingNetworkSheet } from './PostPairingNetworkSheet';
import { MeetingTapesPage } from './MeetingTapesPage';
import { PersonaEmptyState } from './PersonaEmptyState';
import { NotificationSettingsPanel } from './NotificationSettingsSheet';
import { TranslationSettingsSheet } from './TranslationSettingsSheet';
import { ModelProfilesSection } from './ModelProfilesSection';
import { CollaborationRolesSection } from './CollaborationRolesSection';
import { SecretProviderSections } from './SecretCardsForm';
import { Haptics } from '../platform/Haptics';
import { toastCenter } from '../models/ToastCenter';
import { HttpFailure } from '../platform/HubTransport';
import { PersonaSectionLabel, PersonaSheetHeader } from '../design/NormalizedPrimitives';
import type { ExtensionGrantAction, ExtensionTrust, ExtensionTrustLevel } from '../core/SpacesWorkspace';
import {
  INFO_CATEGORIES,
  buildExtensionTrustPatchPayload,
  buildExtensionTrustPutPayload,
  extensionTrustListPath,
  extensionTrustPath,
  infoCategoryLabelKey,
  isExtensionTrustEditable,
  isExtensionTrustMovedConflict,
  parseExtensionTrust,
  parseExtensionTrustList,
  trustForExtension
} from '../core/SpacesWorkspace';
import type {
  FeishuGroupAccessMode,
  FeishuGroupAccessPolicy,
  FeishuGroupAccessState,
  FeishuSyncBinding,
  FeishuSyncView,
  MailAccountSummary,
  MailOAuthConfig
} from '../core/MailFeishuSettings';
import {
  buildAddPasswordMailAccountBody,
  buildFeishuGroupAccessPutBody,
  extractFeishuDocPlainText,
  feishuDocReadPath,
  feishuGroupAccessPath,
  feishuSyncBindingRunPath,
  feishuSyncPath,
  formatFeishuSyncScheduleHour,
  isFeishuDocUrl,
  mailAccountPath,
  mailAccountsPath,
  mailGoogleOAuthConfigPath,
  mailGoogleOAuthFinishPath,
  mailGoogleOAuthStartPath,
  mailMicrosoftOAuthConfigPath,
  mailMicrosoftOAuthFinishPath,
  mailMicrosoftOAuthStartPath,
  parseFeishuGroupAccess,
  parseFeishuSyncView,
  parseMailAccounts,
  parseMailOAuthConfig,
  parseMailOAuthStart,
  parseOAuthCallbackUrl
} from '../core/MailFeishuSettings';
import { common } from '@kit.AbilityKit';
import { pasteboard } from '@kit.BasicServicesKit';
import { i18n } from '@kit.LocalizationKit';
import type { PushKitDiagnosticsSnapshot } from '../core/PushKitDiagnostics';
import type { ExtensionClientSupportPresentation, HarmonyExtensionScheduleItem } from '../models/ExtensionUI';
import {
  DEFAULT_HARMONY_EXTENSION_PLATFORM,
  formatExtensionScheduleHint,
  parseExtensionSchedules,
  presentExtensionClientSupport,
  readExtensionClientsField
} from '../models/ExtensionUI';
import {
  buildApprovalPlainExplainPayload,
  parseApprovalPlainExplainConfig,
  verifyApprovalPlainExplainResponse
} from '../core/ApprovalExplanation';

@ComponentV2
export struct SettingsPage {
  @Require @Param model: ClientModel;
  @Param page: string = '';
  @Param active: boolean = true;
  @Param agentWorkspace: AgentWorkspace = new AgentWorkspace();
  @Local machineOwner: ClientModel | undefined;
  @Param agentLayoutOnly: boolean = false;
  @Param phoneAppearanceRoute: string = '';
  @Param placementFormFactor: UIPlacementFormFactor = 'compact';
  @Param initialMachine: ResourceRow | undefined = undefined;
  @Local machineDirectoryKey: string = '';
  @Local namingMachine: string = '';
  @Local nameDraft: string = '';
  private namingOwner: ClientModel | undefined;
  private namingGeneration: number = -1;
  private loadedMachineRoute: string = '';
  private machineChoice: ResourceRow | undefined = undefined;
  private machineRevision: number = 0;
  private pairingOwnerScope: string = '';
  private mounted: boolean = false;
  private connectorStartTimer: number = -1;
  private connectorStartTicks: number = 0;
  private connectorStartTarget: string = '';
  @Local appearanceRevision: number = 0;
  @Event onOpen: (page: string) => void = () => {};
  @Event onDetail: (page: string, row: ResourceRow) => void = () => {};
  @Event onExtension: (extensionId: string, uiId: string, title: string) => void = () => {};
  @Event onBack: () => void = () => {};
  @Event onNewSession: (row: ResourceRow) => void = () => {};
  @Event onComputer: (row: ResourceRow) => void = () => {};
  @Event onChat: (row: ResourceRow) => void = () => {};
  @Event onStartFirstChat: () => void = () => {};
  @Event onPair: () => void = () => {};
  @Event onDemo: () => void = () => {};
  @Event onExitDemo: () => void = () => {};
  @Local management: ManagementModel = new ManagementModel();
  @Local extensionConfigFieldsBindings: BoundRow<ManagementInput>[] = [];
  @Local extensionSecretFieldsBindings: BoundRow<ManagementInput>[] = [];
  @Local authFieldsBindings: BoundRow<ManagementInput>[] = [];
  @Local connectorFieldsBindings: BoundRow<ManagementInput>[] = [];
  @Local channelFieldsBindings: BoundRow<ManagementInput>[] = [];
  private inputBindingScope: string = '';
  private inputBindingOwner: Object | undefined;
  @Local channelFeatureBindings: BoundRow<Record<string, Object>>[] = [];
  private channelFeatureScope: string = '';
  @Local managementRowBindings: BoundRow<ManagementRow>[] = [];
  @Local scheduleRunBindings: BoundRow<ManagementRow>[] = [];
  private managementBindingOwner: Object | undefined;
  private managementBindingScope: string = '';
  @Local catalogRowBindings: BoundRow<ManagementRow>[] = [];
  private catalogBindingOwner: Object | undefined;
  private catalogBindingScope: string = '';
  @Local notifications: NativeNotifications = nativeNotifications;
  @Local addComputerOpen: boolean = false;
  @Local computerName: string = '';
  @Local computerOs: string = 'mac';
  @Local purposeIndex: number = 0;
  @Local modelScopeExpanded:boolean=false;
  @Local permissionMode: string = '';
  @Local effortMode: string = '';
  @Local sessionModel: string = '';
  @Local serviceTier: string = '';
  @Local scheduleEditOpen: boolean = false;
  @Local extensionPreviewOpen: boolean = false;
  @Local licenseNoticesOpen: boolean = false;
  @Local savedPromptsOpen: boolean = false;
  @Local channelTargetDraft: string = '';
  @Local look: DeviceLook = deviceLook;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private extensionTrust: ExtensionTrust | null = null;
  @Local private extensionTrustSupportsPatch: boolean = false;
  @Local private extensionTrustBusy: boolean = false;
  @Local private extensionTrustNotice: string = '';
  @Local private extensionTrustConflict: HarmonySettingsConflict | null = null;
  @Local private extensionTrustDraftTrust: ExtensionTrustLevel | '' = '';
  @Local private extensionTrustDraftCategories: string[] = [];
  @Local private mailAccounts: MailAccountSummary[] = [];
  @Local private googleOAuthConfig: MailOAuthConfig | null = null;
  @Local private msOAuthConfig: MailOAuthConfig | null = null;
  @Local private mailAddOpen: boolean = false;
  @Local private mailAddProvider: 'gmail' | 'feishu' | 'imap' | 'google_oauth' | 'microsoft_oauth' = 'imap';
  @Local private mailEmailDraft: string = '';
  @Local private mailPasswordDraft: string = '';
  @Local private mailImapDraft: string = '';
  @Local private mailSmtpDraft: string = '';
  @Local private mailOAuthAuthUrl: string = '';
  @Local private mailOAuthState: string = '';
  @Local private mailOAuthCallback: string = '';
  @Local private mailMsClientIdDraft: string = '';
  @Local private mailBusy: boolean = false;
  @Local private mailError: string = '';
  @Local private feishuAccess: FeishuGroupAccessState | null = null;
  @Local private feishuSync: FeishuSyncView | null = null;
  @Local private feishuSyncRunningKey: string = '';
  @Local private feishuDocReaderOpen: boolean = false;
  @Local private feishuDocUrlDraft: string = '';
  @Local private feishuDocTitle: string = '';
  @Local private feishuDocBody: string = '';
  @Local private feishuDocRestricted: boolean = false;
  @Local private feishuBusy: boolean = false;
  @Local private feishuError: string = '';
  @Local private postPairingNetworkOpen: boolean = false;
  @Local private meetingTapesOpen: boolean = false;
  @Local private pushKitInspectBusy: boolean = false;
  @Local private approvalPlainExplain: boolean | undefined = undefined;
  @Local private approvalExplainSaving: boolean = false;
  private approvalExplainManager: string = '';
  private approvalExplainSeq: number = 0;
  private approvalExplainWriteSeq: number = 0;
  private extensionTrustSeq: number = 0;
  private mailSettingsSeq: number = 0;
  private feishuSettingsSeq: number = 0;

  private appearanceCurrent(owner: ClientModel, revision: number, scope: string, generation: number): boolean {
    return this.mounted && this.active && this.page === 'appearance' && this.appearanceRevision === revision &&
      this.model === owner && owner.owns(generation, scope);
  }

  private applyAgentGrouping(index: number, owner: ClientModel, workspace: AgentWorkspace, revision: number,
    scope: string, generation: number): void {
    if (!this.appearanceCurrent(owner, revision, scope, generation) || this.agentWorkspace !== workspace ||
      !workspace.isBoundTo(owner) || workspace.loading) return;
    workspace.setGroupingMode(['state', 'machine', 'space'][index] || 'state');
  }

  private applyDensity(index: number, owner: ClientModel, revision: number, scope: string, generation: number): void {
    if (!this.appearanceCurrent(owner, revision, scope, generation) || !this.look.ready) return;
    this.look.setDensity(index === 1 ? 'compact' : 'standard');
  }

  private applyLanguage(index: number, owner: ClientModel, revision: number, scope: string, generation: number): void {
    if (!this.appearanceCurrent(owner, revision, scope, generation)) return;
    this.model.setLanguage(['default', 'en-US', 'zh-CN', 'ja-JP'][index]).then(() => {
      if (this.appearanceCurrent(owner, revision, scope, generation) && index === 0 && this.model.language === 'default')
        toastCenter.info(tr('language_after_restart'));
    });
  }

  private applyColorMode(index: number, owner: ClientModel, revision: number, scope: string, generation: number): void {
    if (this.appearanceCurrent(owner, revision, scope, generation)) this.model.setAppearance(index);
  }

  private applyStyle(index: number, owner: ClientModel, revision: number, scope: string, generation: number): void {
    if (this.appearanceCurrent(owner, revision, scope, generation)) this.model.setStyle(['system', 'glass', 'brief', 'board'][index] || 'system');
  }

  private agentGroupingIndex(workspace: AgentWorkspace): number {
    const index = ['state', 'machine', 'space'].indexOf(workspace.groupingMode);
    return index < 0 ? 0 : index;
  }

  aboutToAppear(): void { this.mounted = true; this.appearanceRevision++; this.syncCatalogRows(); this.syncManagementRows(); this.syncInputRows(); this.loadSettingsPage(); this.loadLook(); }
  private async loadLook(): Promise<void> {
    if (!this.mounted || !this.active || this.page !== 'appearance') return;
    const owner = this.model, scope = owner.scope(), generation = owner.connectionGeneration(), pairing = owner.pairingRevision();
    const revision = this.appearanceRevision;
    const current = (): boolean => this.mounted && this.active && this.page === 'appearance' && this.appearanceRevision === revision &&
      this.model === owner && owner.owns(generation, scope) && pairing === owner.pairingRevision();
    const context = this.getUIContext().getHostContext(); if (!context) return;
    this.model.loadNextSuggestions().catch(() => undefined);
    try { await this.look.initialize(context as common.UIAbilityContext); }
    catch (_) { if (current()) this.look.error = 'device_look_storage_failed'; return; }
    if (!current()) return;
    await this.look.bind(owner);
  }
  private basePage(): string { return this.page==='models' ? 'models_catalog' : this.page === 'extension_detail' || this.page === 'extension_catalog' ? 'extensions' : this.page === 'connector_detail' ? 'connectors' : this.page === 'channel_detail' ? 'channels' : this.page; }
  private async loadSettingsPage(): Promise<void> {
    if (!this.mounted || !this.active) return;
    if (this.page === '' || this.page === 'integrations' || this.page === 'assistant_watches' || this.page === 'settings_v2' ||
      this.page === 'repositories' || this.page === 'skills' ||
      isSettingsV2CategoryPage(this.page)) return;
    if (this.page === 'machines') { await this.loadMachineDirectory(); return; }
    const page = this.page, owner = this.model, generation = owner.connectionGeneration(), scope = owner.scope(), revision = ++this.machineRevision, target = owner.selected;
    const sessionTarget = owner.target(target);
    const current = (): boolean => this.mounted && this.active && this.page === page && this.model === owner && revision === this.machineRevision && owner.owns(generation, scope);
    this.management.setAdmission(current);
    const row = new ManagementRow(target.id, target.title, target.detail, target.data());
    if (page === 'channel_detail' && !this.channelAllowed(row.id) ||
        page === 'connector_detail' && !this.connectorAllowed(row.id)) {
      this.management.selectedId = row.id;
      this.management.channelDetail = {};
      this.management.error = '';
      this.management.loading = false;
      return;
    }
    await this.management.load(this.basePage(), owner, page==='model_purpose' ? target.id : ''); if (!current()) return;
    if (page === 'models' || page === 'privacy') {
      void this.loadApprovalPlainExplain(owner);
    }
    if (page === 'extension_detail') {
      await this.management.openExtension(owner, row);
      if (current()) {
        void this.loadExtensionTrust(owner, row.id);
      }
    }
    else if (page === 'connector_detail') {
      this.management.openConnector(row);
      const norm = row.id.trim().toLowerCase();
      if (norm === 'mail' || norm.startsWith('mail:')) {
        void this.loadMailSettings(owner);
      } else if (['feishu', 'feishu_bot', 'feishu-bot', 'lark_bot', 'larksync'].includes(norm)) {
        void this.loadFeishuConnectorSettings(owner);
      }
    }
    else if (page === 'channel_detail') await this.management.openChannel(owner, row);
    else if (page === 'extension_catalog') await this.management.loadExtensionCatalog(owner);
    if (!current()) return;
    this.purposeIndex = Math.max(0, this.management.catalogPurposes.findIndex((item: Record<string, Object>) => Wire.text(item, 'id') === this.management.selectedId));
    if (['session_permissions', 'session_effort', 'session_model', 'session_speed'].includes(page) && owner.target() !== sessionTarget) return;
    this.permissionMode = Wire.text(owner.selected.data(), 'permission_mode'); this.effortMode = Wire.text(owner.selected.data(), 'effort');
    this.sessionModel = Wire.text(owner.selected.data(), 'model');
    this.serviceTier = Wire.text(owner.selected.data(), 'service_tier');
    this.syncConnectorStartPoll();
  }
  private openDetail(page: string, item?: ManagementRow, managerOverride: string = ''): void {
    if (!this.mounted || !this.active) return;
    const row = new ResourceRow(item?.id || 'catalog', item?.title || tr('extension_market'), 'settings_detail');
    row.group = this.model.profile.id; row.manager = managerOverride || this.model.profile.manager; row.detail = item?.detail || ''; row.raw = JSON.stringify(item?.raw || Wire.payload([], [])); this.onDetail(page, row);
  }

  aboutToDisappear(): void { this.mounted = false; this.appearanceRevision++; this.machineRevision++; this.approvalExplainSeq++; this.approvalExplainWriteSeq++; this.stopConnectorStartPoll(); if (this.page === 'appearance') this.look.bind(undefined); }
  @Monitor('management.extensionDetailMissing') extensionRemoved(): void { if (this.mounted && this.active && this.page === 'extension_detail' && this.management.extensionDetailMissing) this.onBack(); }
  @Monitor('active') machineVisibilityChanged(): void { this.appearanceRevision++; if (!this.active) { this.machineRevision++; this.stopConnectorStartPoll(); if (this.page === 'appearance') this.look.bind(undefined); } else if (this.mounted) { this.loadSettingsPage(); this.loadLook(); this.syncConnectorStartPoll(); } }
  @Monitor('model.connected') settingsConnectionChanged(): void { if (this.mounted && this.active) { if (this.model.connected) this.loadSettingsPage(); this.loadLook(); } this.syncConnectorStartPoll(); }
  @Monitor('model.profile', 'model.forgottenEpoch', 'model.connected') scheduleOwnerChanged(): void { this.appearanceRevision++; this.approvalPlainExplain = undefined; this.approvalExplainManager = ''; this.approvalExplainSeq++; this.approvalExplainWriteSeq++; this.syncCatalogRows(); this.syncManagementRows(); this.management.scheduleReceiptChat(this.model); this.loadLook(); this.syncConnectorStartPoll(); }
  @Monitor('page') settingsPageChanged(): void { this.appearanceRevision++; if (this.mounted && this.active && ['session_model', 'session_effort', 'session_permissions', 'session_speed'].includes(this.page)) this.loadSettingsPage(); else if (this.mounted && this.active && ['models', 'privacy'].includes(this.page)) void this.loadApprovalPlainExplain(this.model); this.syncConnectorStartPoll(); }
  @Monitor('management.catalogRows') catalogRowsChanged(): void { this.syncCatalogRows(); }

  @Monitor('management.rows', 'management.scheduleRuns', 'management.channelDetail', 'management.selectedId', 'page', 'model.profile', 'machineOwner')
  managementRowsChanged(): void { this.syncManagementRows(); this.syncConnectorStartPoll(); }

  @Monitor('management.extensionConfigFields', 'management.extensionSecretFields', 'management.authFields', 'management.connectorFields', 'management.channelFields', 'management.selectedId', 'page', 'model.profile')
  inputRowsChanged(): void { this.syncInputRows(); }

  private syncInputRows(): void {
    const scope = JSON.stringify([this.model.scope(), this.model.profile.id, this.model.profile.manager, this.page, this.management.selectedId]);
    this.extensionConfigFieldsBindings = reconcileBoundRows(this.extensionConfigFieldsBindings, this.management.extensionConfigFields,
      (field: ManagementInput) => field.key, this.inputBindingOwner, this.model, this.inputBindingScope, scope);
    this.extensionSecretFieldsBindings = reconcileBoundRows(this.extensionSecretFieldsBindings, this.management.extensionSecretFields,
      (field: ManagementInput) => field.key, this.inputBindingOwner, this.model, this.inputBindingScope, scope);
    this.authFieldsBindings = reconcileBoundRows(this.authFieldsBindings, this.management.authFields,
      (field: ManagementInput) => field.key, this.inputBindingOwner, this.model, this.inputBindingScope, scope);
    this.connectorFieldsBindings = reconcileBoundRows(this.connectorFieldsBindings, this.management.connectorFields,
      (field: ManagementInput) => field.key, this.inputBindingOwner, this.model, this.inputBindingScope, scope);
    this.channelFieldsBindings = reconcileBoundRows(this.channelFieldsBindings, this.management.channelFields,
      (field: ManagementInput) => field.key, this.inputBindingOwner, this.model, this.inputBindingScope, scope);
    this.inputBindingOwner = this.model; this.inputBindingScope = scope;
  }

  private syncManagementRows(): void {
    const owner = this.page === 'machines' ? this.machineOwner || this.model : this.model;
    const scope = JSON.stringify([owner.scope(), owner.profile.id, owner.profile.manager, this.page]);
    this.managementRowBindings = reconcileBoundRows(this.managementRowBindings, this.management.rows,
      (row: ManagementRow) => row.id, this.managementBindingOwner, owner, this.managementBindingScope, scope);
    this.scheduleRunBindings = reconcileBoundRows(this.scheduleRunBindings, this.management.scheduleRuns,
      (row: ManagementRow) => row.id, this.managementBindingOwner, owner, this.managementBindingScope, scope);
    const featureScope = JSON.stringify([scope, this.management.selectedId]);
    this.channelFeatureBindings = reconcileBoundRows(this.channelFeatureBindings, Wire.rows(this.management.channelData(), 'features'),
      (feature: Record<string, Object>) => Wire.text(feature, 'id'), this.managementBindingOwner, owner,
      this.channelFeatureScope, featureScope);
    this.channelFeatureScope = featureScope;
    this.managementBindingOwner = owner; this.managementBindingScope = scope;
  }

  private syncCatalogRows(): void {
    const scope = JSON.stringify([this.model.scope(), this.model.profile.id, this.model.profile.manager, 'extension_catalog']);
    this.catalogRowBindings = reconcileBoundRows(this.catalogRowBindings, this.management.catalogRows,
      (row: ManagementRow) => Wire.text(row.raw, 'market') + '.' + row.id, this.catalogBindingOwner, this.model,
      this.catalogBindingScope, scope);
    this.catalogBindingOwner = this.model; this.catalogBindingScope = scope;
  }
  @Monitor('initialMachine') routedMachineChanged():void {
    if (this.mounted && this.active && this.page==='machines' && (this.initialMachine?.key() || '')!==this.loadedMachineRoute)
      this.loadMachineDirectory();
  }

  private sameRoutedMachine(candidate:ResourceRow,target:ResourceRow):boolean {
    const owner=this.model.profile;
    const group=candidate.group || owner.id, targetGroup=target.group || owner.id;
    const manager=candidate.manager || (group===owner.id ? owner.manager : '');
    const targetManager=target.manager || (targetGroup===owner.id ? owner.manager : '');
    return candidate.id===target.id && group===targetGroup && manager===targetManager;
  }

  private clearMachineChoice():void {
    this.machineChoice=undefined; this.machineOwner=undefined; this.machineDirectoryKey='';
    this.management.rows=[]; this.management.selectedId=''; this.management.pairing={}; this.management.error='';
    this.management.setAdmission(():boolean => false);
    this.pairingOwnerScope=''; this.computerName=''; this.computerOs='mac'; this.addComputerOpen=false;
  }

  private machineOptions(): ResourceRow[] { return this.model.directoryReady ? this.model.directoryMachines : this.model.machines; }
  private machineLabel(row: ResourceRow): string { return [this.model.groupName(row), row.manager, row.title || row.id].filter((value: string) => !!value).join(' · '); }
  private async loadMachineDirectory(): Promise<void> {
    const owner=this.model, generation=owner.connectionGeneration(), scope=owner.scope(), revision=++this.machineRevision;
    const route=this.initialMachine, routeKey=route?.key() || '';
    if (this.loadedMachineRoute!==routeKey) {
      this.clearMachineChoice();
      this.loadedMachineRoute=routeKey;
    }
    const current=():boolean => this.mounted && this.active && revision===this.machineRevision &&
      owner===this.model && owner.owns(generation,scope) && routeKey===(this.initialMachine?.key() || '');
    this.management.loading = true;
    let refreshFailed=false;
    try { await owner.refreshDirectory(); } catch (_) { refreshFailed=true; }
    if (!current()) return;
    const list=this.machineOptions();
    let selected=list.find((row:ResourceRow) => row.key()===this.machineDirectoryKey);
    if (!selected && route?.id) selected=list.find((row:ResourceRow) => this.sameRoutedMachine(row,route));
    if (!selected && !route?.id) selected=list.find((row:ResourceRow) => row.key()===this.model.selected.key()) || list[0];
    if (selected) { await this.chooseMachine(selected); return; }
    this.clearMachineChoice(); this.management.loading=false;
    if (route?.id || refreshFailed) { this.management.error=refreshFailed ? 'offline' : 'admin_machine_unavailable'; return; }
    this.machineOwner=owner;
    this.management.setAdmission(():boolean => current() && this.machineOwner===owner);
    await this.management.load('machines',owner);
  }
  private async chooseMachine(row: ResourceRow): Promise<void> {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), revision = ++this.machineRevision;
    if (this.machineDirectoryKey !== row.key()) { this.management.pairing = {}; this.pairingOwnerScope = ''; this.computerName = ''; this.computerOs = 'mac'; this.addComputerOpen = false; }
    this.machineChoice = row; this.machineDirectoryKey = row.key(); this.machineOwner = undefined; this.management.rows = []; this.management.selectedId = ''; this.management.error = ''; this.management.loading = true;
    this.management.setAdmission((): boolean => false);
    try {
      const owner = await this.model.viewFor(row);
      if (!this.mounted || !this.active || revision !== this.machineRevision || !this.model.owns(generation, scope)) return;
      this.machineOwner = owner;
      this.management.setAdmission((): boolean => this.mounted && this.active && revision === this.machineRevision && this.machineOwner === owner && this.machineDirectoryKey === row.key() && this.model.owns(generation, scope));
      await this.management.load('machines', owner);
      if (!this.mounted || !this.active || revision !== this.machineRevision || !this.model.owns(generation, scope)) return;
      this.management.selectedId = row.id;
      if (!this.machineRow() && !this.management.error) this.management.error = 'admin_machine_unavailable';
    } catch (_) { if (this.mounted && this.active && revision === this.machineRevision && this.model.owns(generation, scope)) this.management.error = 'offline'; }
    finally { if (revision === this.machineRevision) this.management.loading = false; }
  }

  private purposeLabel(item: Record<string, Object>): string { return Wire.text(item, 'name', Wire.text(item, 'id')); }
  private selectOptions(values: string[]): SelectOption[] {
    return values.map((value: string): SelectOption => {
      const option: SelectOption = { value: value };
      return option;
    });
  }
  private providerOptions(): SelectOption[] {
    return this.selectOptions([tr('automatic')].concat(this.purposeProviders.map((provider: Record<string, Object>): string =>
      this.purposeProviderLabel(Wire.text(provider, 'id')))));
  }
  private modeOptionsFor(field: string): string[] {
    if (field === 'service_tier') return speedOptionsForSession(this.model.selected.data()).map((opt: SpeedOption) => opt.id);
    if (field === 'model') return this.management.providerModels.map((item: Record<string, Object>) => Wire.text(item, 'id'));
    return field === 'permission_mode' ? this.modeOptions() : Wire.strings(this.model.selected.data(), 'efforts');
  }
  private modeName(field: string, value: string): string {
    if (field === 'service_tier') {
      if (value === 'default') return tr('session_speed_standard');
      if (value === 'priority') return tr('session_speed_fast');
      return value;
    }
    if (field === 'permission_mode') {
      return ['default', 'acceptEdits', 'plan', 'auto', 'bypassPermissions'].includes(value)
        ? tr('assistant_feed_permission_' + value) : value;
    }
    if (field === 'model') {
      const item = this.management.providerModels.find((option: Record<string, Object>) => Wire.text(option, 'id') === value);
      return item ? Wire.text(item, 'name', value) || value : value;
    }
    if (['none', 'minimal', 'ultra'].includes(value)) return tr('session_effort_' + value);
    return tr(value);
  }
  private modeLabel(field: string): string {
    if (field === 'service_tier') return tr('session_speed');
    return tr(field === 'model' ? 'model' : field === 'effort' ? 'reasoning_effort' : 'permission_mode');
  }
  private modeDraft(field: string): string {
    if (field === 'service_tier') return this.serviceTier;
    return field === 'model' ? this.sessionModel : field === 'effort' ? this.effortMode : this.permissionMode;
  }
  private currentModeName(field: string): string {
    const value = Wire.text(this.model.selected.data(), field);
    if (!value && field === 'model') return tr('unknown');
    return value ? this.modeName(field, value) : tr('automatic');
  }
  @Computed get purposeProviders(): Record<string, Object>[] {
    const purpose = this.management.purpose, kind = Wire.text(purpose, 'kind', 'launcher');
    const ids = Wire.strings(purpose, 'provider_ids');
    const currentId = this.management.purposeDraft.provider;
    const effectiveId = Wire.text(Wire.object(purpose, 'effective'), 'provider');
    return this.management.providers.filter((item: Record<string, Object>): boolean => {
      const id = Wire.text(item, 'id');
      const listed = ids.length ? ids.includes(id) : Wire.text(item, 'kind', 'launcher') === kind;
      return listed && (!Wire.bool(item, 'hidden') || id === currentId || id === effectiveId);
    });
  }
  @Computed get purposeProviderLabels(): Map<string, string> {
    return modelProviderOptionLabels(modelProviderInfos(this.purposeProviders), tr('model_provider_hidden'));
  }
  private purposeProviderLabel(id: string): string {
    if (!id) return tr('automatic');
    const provider = this.management.providers.find((item: Record<string, Object>): boolean => Wire.text(item, 'id') === id);
    return this.purposeProviderLabels.get(id) || Wire.text(provider || {}, 'name', id);
  }
  private providerIndex(): number {
    const id = this.management.purposeDraft.provider;
    return id ? this.purposeProviders.findIndex((item: Record<string, Object>): boolean => Wire.text(item, 'id') === id) + 1 : 0;
  }
  private modelIndex(): number {
    const index = this.management.providerModels.findIndex((item: Record<string, Object>) =>
      Wire.text(item, 'id') === this.management.purposeDraft.model);
    return Math.max(0, index);
  }
  private effortOptions(): string[] {
    const model = this.management.providerModels.find((item: Record<string, Object>) =>
      Wire.text(item, 'id') === this.management.purposeDraft.model);
    return Wire.strings(model || {}, 'efforts');
  }
  private modelProvider(): Record<string, Object> {
    const id = this.management.purposeDraft.provider || Wire.text(Wire.object(this.management.purpose, 'effective'), 'provider');
    return this.management.providers.find((item: Record<string, Object>) => Wire.text(item, 'id') === id) || {};
  }
  private fieldSupported(key: string): boolean {
    const fields = this.management.purpose['fields'];
    return Array.isArray(fields) ? (fields as Object[]).includes(key) : key === 'provider' || key === 'model';
  }
  private purposeChanged(): boolean {
    return this.management.purposeChanged();
  }
  private purposePermissionOptions():string[] {
    const options=this.management.permissionChoices(),value=this.management.purposeDraft.permissionMode;
    if (!options.length) return [];
    return [''].concat(options,value && !options.includes(value) ? [value] : []);
  }
  private purposePermissionName(value:string):string {
    return value ? this.modeName('permission_mode',value) : tr(this.management.selectedId==='inbox.agent' ? 'phone_default_permissions' : 'default');
  }
  private modeOptions(): string[] {
    const values = ['default', 'acceptEdits', 'plan', 'auto'];
    if (Wire.bool(this.model.selected.data(), 'bypass_available')) values.push('bypassPermissions');
    return values;
  }
  private namingCurrent(): boolean {
    const owner = this.machineOwner;
    return !!owner && this.namingMachine !== '' && this.namingMachine === this.machineDirectoryKey && this.namingOwner === owner &&
      this.namingGeneration === owner.connectionGeneration();
  }
  private async saveMachineName(): Promise<void> {
    const owner = this.machineOwner, row = this.machineRow();
    if (!owner || !row || !this.namingCurrent() || !this.mounted || !this.active) return;
    if (await this.management.renameMachine(owner, row, this.nameDraft) && this.namingCurrent()) {
      this.namingMachine = ''; await this.loadMachineDirectory();
    }
  }
  private machineRow(): ManagementRow | undefined {
    const id = this.machineChoice?.id || this.initialMachine?.id || this.management.selectedId;
    return this.management.rows.find((item: ManagementRow) => item.id === id && item.id === this.management.selectedId);
  }
  // While the management API resolves, the route already identifies the computer. Only
  // the verified management row can enable actions, even if two hubs reuse the same ID.
  @Computed get machineIdentity(): Record<string, Object> {
    return this.machineRow()?.raw || this.initialMachine?.data() || {};
  }
  @Computed get selectedPlatform(): MachinePlatform { return machinePlatform(this.machineIdentity); }
  @Computed get machinePending(): boolean {
    return Wire.text(this.machineIdentity, 'trust') === 'pending' || Wire.bool(this.machineIdentity, 'pending_confirm') ||
      Wire.bool(this.machineIdentity, 'pending');
  }
  private screenMachine(): ResourceRow | undefined {
    const selected = this.machineRow();
    if (!selected || !this.machineOwner) return undefined;
    const local=this.machineOwner.machines.find((row:ResourceRow) => row.id===selected.id && row.key()===this.machineDirectoryKey);
    if (local?.group) return local;
    // The per-manager list omits its group. The aggregate directory always supplies it.
    const choice=this.machineChoice, profile=this.machineOwner.profile;
    if (!choice || !profile || choice.id!==selected.id || choice.group && choice.group!==profile.id ||
      choice.manager && choice.manager!==profile.manager) return undefined;
    const row=this.machineOwner.machines.find((r:ResourceRow) => r.id===selected.id && !r.group && (!r.manager || r.manager===profile.manager));
    if (!row) return undefined;
    const scoped=ResourceRow.from(row.data(),'machine');
    scoped.group=profile.id; scoped.manager=profile.manager; return scoped;
  }
  private canOpenScreen(): boolean {
    const row = this.screenMachine(); if (!this.mounted || !this.active || !row || !this.machineOwner?.connected || this.model.demo || this.management.loading) return false;
    return row.supportsScreen();
  }
  private async openMachineAdmin(): Promise<void> {
    const owner = this.machineOwner, row = this.screenMachine(), context = this.getUIContext().getHostContext() as common.UIAbilityContext;
    if (!context || !this.mounted || !this.active || !owner || owner.demo || !row || this.machinePending || this.management.loading) return;
    const base = owner.profile.baseUrl;
    if (!/^https?:\/\/[^/?#@\s]+\/?$/i.test(base)) { this.management.error = 'machine_admin_root'; return; }
    const revision = this.machineRevision;
    try { await context.openLink(base.replace(/\/$/, '') + '/admin/machines'); }
    catch (_) {
      if (this.mounted && this.active && this.machineOwner === owner && revision === this.machineRevision)
        this.management.error = 'machine_admin_unavailable';
    }
  }
  private rowEnabled(row: ManagementRow): boolean { return Wire.bool(row.raw, 'enabled'); }
  private canPairComputer(): boolean { return this.mounted && this.active && !!this.machineOwner?.connected && !this.management.loading && (!this.machineDirectoryKey || !!this.screenMachine()); }
  private async createComputerPairing(): Promise<void> {
    const owner = this.machineOwner; if (!owner || !this.canPairComputer()) return;
    const generation = owner.connectionGeneration(), scope = owner.scope(), revision = this.machineRevision;
    const ok = await this.management.createPairing(owner, this.computerName, this.computerOs);
    if (ok && this.mounted && this.active && this.machineOwner === owner && revision === this.machineRevision && owner.owns(generation, scope)) { const selected = owner.machines.find((row: ResourceRow) => row.key() === this.machineDirectoryKey); if (selected) this.management.selectedId = selected.id; this.pairingOwnerScope = scope; this.computerName = ''; this.addComputerOpen = false; }
  }
  private canRenew(): boolean {
    return this.canPairComputer() && this.pairingOwnerScope === this.machineOwner?.scope() && this.management.canRenewPairing();
  }
  private async saveTriage(key: TriageSwitchKey, value: boolean): Promise<void> {
    if (Object.keys(this.management.data).length === 0 || this.management.triageUnsupported) return;
    const sw = parseTriageSwitches(this.management.data);
    if (!canToggleTriageSwitch(sw, key, this.management.saving) || sw[key] === value) return;
    await this.management.setTriage(this.model, serializeTriageSwitches(applyTriageSwitch(sw, key, value)));
  }

  private openTriageModel(): void {
    const row = this.management.modelCatalogRows().find((entry: Record<string, Object>) => Wire.text(entry, 'id') === 'agent.triage');
    if (row) {
      this.openDetail('model_purpose', new ManagementRow('agent.triage', this.purposeLabel(row), Wire.text(row, 'description'), row));
      return;
    }
    this.onOpen('models');
  }
  private confirmMachine(row: ManagementRow, trust: boolean): void {
    if (!this.machineOwner || !this.screenMachine() || this.screenMachine()?.id !== row.id || this.management.loading) return;
    const owner = this.machineOwner, scope = owner.scope(), generation = owner.connectionGeneration(), selected = this.machineDirectoryKey;
    this.getUIContext().showAlertDialog({ title: tr(trust ? 'confirm_trust' : 'reject'),
      message: row.title + '\n' + row.id,
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr(trust ? 'confirm_computer' : 'reject'), action: () => {
        if (this.mounted && this.active && selected === this.machineDirectoryKey && owner.owns(generation, scope)) this.management.trustMachine(owner, row, trust);
      } } });
  }
  private confirmForget(): void {
    const id = this.model.profile.id, scope = this.model.scope();
    this.getUIContext().showAlertDialog({ title: tr('forget_hub'), message: this.model.profile.name + '\n' + this.model.profile.baseUrl + '\n\n' + tr('forget_hub_notice'),
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('forget_hub'), action: () => {
        if (this.model.scope() === scope) this.model.forgetProfile(id).catch(() => this.management.error = 'failed');
      } } });
  }
  private saveMode(field: string): void {
    const owner = this.model, row = owner.selected, scope = owner.scope(), generation = owner.connectionGeneration(),
      target = owner.target(row), revision = this.machineRevision, value = this.modeDraft(field);
    if (!this.management.canEditSessionMode(owner, field) || !this.modeOptionsFor(field).includes(value)) return;
    this.getUIContext().showAlertDialog({ title: tr('confirm'),
      message: row.title + '\n' + this.modeLabel(field) + ': ' + this.modeName(field, value),
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('save'), action: () => {
        if (this.mounted && this.active && this.model === owner && this.machineRevision === revision &&
          owner.owns(generation, scope) && owner.target() === target) this.management.saveMode(owner, field, value);
      } } });
  }
  private showError(): boolean { return this.management.error.length > 0; }

  private selectedSchedule(): ManagementRow | undefined {
    return this.management.rows.find((row: ManagementRow) => row.id === this.management.scheduleDraft.id);
  }
  private selectedConnector(): ManagementRow | undefined {
    return this.management.rows.find((row: ManagementRow) => row.id === this.management.selectedId);
  }
  private selectedChannel(): ManagementRow | undefined {
    return this.management.rows.find((row: ManagementRow) => row.id === this.management.selectedId);
  }
  private catalogMarketName(): string {
    const market = this.management.catalogMarkets.find((item: Record<string, Object>) => Wire.text(item, 'id') === this.management.catalogMarket);
    return Wire.text(market || {}, 'name', this.management.catalogMarket || tr('all'));
  }
  private catalogMarketOptions(): string[] {
    return [tr('all')].concat(this.management.catalogMarkets.map((market: Record<string, Object>) => Wire.text(market, 'name', Wire.text(market, 'id'))));
  }
  private channelTargetIndex(): number {
    return ['main', 'new', 'conversation'].indexOf(this.channelTargetDraft || Wire.text(Wire.object(this.management.channelData(), 'target'), 'kind', 'main'));
  }
  private channelTargetLabel(kind: string): string {
    if (kind === 'main') return tr('main_chat');
    if (kind === 'new') return tr('new_chat');
    if (kind === 'agent') return tr('agent');
    return tr('conversation');
  }
  private channelBound(): boolean {
    const account = Wire.object(this.management.channelData(), 'account');
    return Object.keys(account).length > 0 || Wire.text(this.management.channelData(), 'state') === 'connected';
  }
  private channelWaitingText(): string {
    const waiting = Wire.object(this.management.channelDetail, 'waiting');
    if (!Object.keys(waiting).length) return '';
    return String(Wire.number(waiting, 'answers')) + ' · ' + String(Wire.number(waiting, 'asks'));
  }
  private channelConversationIndex(): number {
    const target = Wire.object(this.management.channelData(), 'target');
    const index = this.model.conversations.findIndex((row: ResourceRow) => row.machine === Wire.text(target, 'machine_id') &&
      (row.session || row.id) === Wire.text(target, 'session_id'));
    return Math.max(0, index);
  }
  private selectChannelTarget(index: number): void {
    const id = this.management.selectedId, kind = ['main', 'new', 'conversation'][index];
    this.channelTargetDraft = kind === 'conversation' ? kind : '';
    if (kind && kind !== 'conversation') this.management.setChannelTarget(this.model, id, kind);
  }
  private selectChannelConversation(index: number): void {
    const row = this.model.conversations[index];
    const id = this.management.selectedId;
    if (row) this.management.setChannelTarget(this.model, id, 'conversation', row.machine, row.session || row.id).then((ok: boolean) => {
      if (ok && this.management.selectedId === id) this.channelTargetDraft = '';
    });
  }
  private async openCatalog(): Promise<void> {
    this.openDetail('extension_catalog');
  }
  private previewCatalogRow(row: ManagementRow): void {
    this.management.previewExtension(this.model, row).then((ok: boolean) => {
      if (ok && Object.keys(this.management.preview).length > 0) this.extensionPreviewOpen = true;
    });
  }
  private refreshOperation(): void {
    this.management.refreshExtensionOperation(this.model).then((ok: boolean) => {
      if (ok && Object.keys(this.management.preview).length > 0) this.extensionPreviewOpen = true;
    });
  }
  private confirmScheduleSave(): void {
    const scope = this.model.scope(), owner = this.model.profile.manager, id = this.management.scheduleDraft.id;
    const target = JSON.stringify([scope, owner, id]);
    this.getUIContext().showAlertDialog({ title: tr('confirm'), message: this.management.scheduleDraft.title,
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('save'), action: () => {
        if (this.model.scope() !== scope || this.model.profile.manager !== owner || JSON.stringify([this.model.scope(), this.model.profile.manager, this.management.scheduleDraft.id]) !== target) return;
        this.management.saveSchedule(this.model).then((ok: boolean) => { if (ok) this.scheduleEditOpen = false; });
      } } });
  }
  private confirmScheduleDelete(row: ManagementRow): void {
    const scope = this.model.scope(), owner = this.model.profile.manager, id = row.id;
    this.getUIContext().showAlertDialog({ title: tr('delete'), message: row.title,
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('delete'), action: () => {
        if (this.model.scope() === scope && this.model.profile.manager === owner && this.management.rows.some((item: ManagementRow) => item.id === id))
          this.management.deleteSchedule(this.model, row);
      } } });
  }
  private confirmScheduleRun(row: ManagementRow): void {
    const scope = this.model.scope(), owner = this.model.profile.manager, id = row.id;
    this.getUIContext().showAlertDialog({ title: tr('run_now'), message: row.title,
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('run_now'), action: () => {
        if (this.model.scope() === scope && this.model.profile.manager === owner && this.management.rows.some((item: ManagementRow) => item.id === id))
          this.management.runSchedule(this.model, row).then((): void => {
            if (!this.mounted || !this.active || this.model.scope() !== scope || this.model.profile.manager !== owner) return;
            const target = this.management.scheduleReceiptChat(this.model); if (target) this.onChat(target);
          });
      } } });
  }
  private confirmExtensionSave(): void {
    const revision = this.machineRevision, connection = this.model.connectionGeneration(), boundModel = this.model;
    const scope = this.model.scope(), owner = this.model.profile.manager, id = this.management.selectedId;
    this.getUIContext().showAlertDialog({ title: tr('save'), message: Wire.text(this.management.extensionDetail, 'name', id),
      primaryButton: { value: tr('cancel'), action: () => {} }, secondaryButton: { value: tr('save'), action: () => {
        if (this.mounted && this.active && this.machineRevision === revision && this.model === boundModel && this.model.connectionGeneration() === connection && this.model.scope() === scope && this.model.profile.manager === owner && this.management.selectedId === id)
          this.management.saveExtensionConfig(this.model);
      } } });
  }
  private confirmExtensionRemove(): void {
    const revision = this.machineRevision, connection = this.model.connectionGeneration(), boundModel = this.model;
    const scope = this.model.scope(), owner = this.model.profile.manager, id = this.management.selectedId;
    const warnings = parseExtensionTurnOffWarnings(this.management.extensionDetail);
    const message = formatExtensionTurnOffWarningMessage(Wire.text(this.management.extensionDetail, 'name', id), warnings);
    this.getUIContext().showAlertDialog({ title: tr('remove'), message: message,
      primaryButton: { value: tr('cancel'), action: () => {} }, secondaryButton: { value: tr('remove'), action: () => {
        if (this.mounted && this.active && this.machineRevision === revision && this.model === boundModel && this.model.connectionGeneration() === connection && this.model.scope() === scope && this.model.profile.manager === owner && this.management.selectedId === id)
          this.management.removeExtension(this.model).then((done: boolean) => {
            if (done && this.mounted && this.active && this.machineRevision === revision && this.model === boundModel && this.model.connectionGeneration() === connection && this.model.scope() === scope && this.model.profile.manager === owner && !Object.keys(this.management.operation).length) this.onBack();
          });
      } } });
  }
  private handleExtensionToggle(row: ManagementRow, value: boolean): void {
    if (!value) {
      const warnings = parseExtensionTurnOffWarnings(row.raw);
      if (warnings.length > 0) {
        const revision = this.machineRevision, connection = this.model.connectionGeneration(), boundModel = this.model;
        const scope = this.model.scope(), owner = this.model.profile.manager;
        this.getUIContext().showAlertDialog({
          title: row.title,
          message: formatExtensionTurnOffWarningMessage(row.title, warnings),
          primaryButton: { value: tr('cancel'), action: () => {} },
          secondaryButton: {
            value: tr('confirm'),
            action: () => {
              if (this.mounted && this.active && this.machineRevision === revision && this.model === boundModel &&
                this.model.connectionGeneration() === connection && this.model.scope() === scope &&
                this.model.profile.manager === owner) {
                void this.management.setExtensionEnabled(this.model, row, false);
              }
            }
          }
        });
        return;
      }
    }
    void this.management.setExtensionEnabled(this.model, row, value);
  }
  private confirmConnectorLogout(): void {
    const revision = this.machineRevision, connection = this.model.connectionGeneration(), boundModel = this.model;
    const row = this.selectedConnector(); if (!row) return;
    const scope = this.model.scope(), owner = this.model.profile.manager, id = row.id;
    this.getUIContext().showAlertDialog({ title: tr('sign_out'), message: row.title,
      primaryButton: { value: tr('cancel'), action: () => {} }, secondaryButton: { value: tr('sign_out'), action: () => {
        if (this.mounted && this.active && this.machineRevision === revision && this.model === boundModel && this.model.connectionGeneration() === connection && this.model.scope() === scope && this.model.profile.manager === owner && this.management.selectedId === id)
          this.management.connectorLogout(this.model, row);
      } } });
  }
  private confirmChannelUnbind(): void {
    const revision = this.machineRevision, connection = this.model.connectionGeneration(), boundModel = this.model;
    const channel = this.management.channelData(), id = this.management.selectedId, scope = this.model.scope(), owner = this.model.profile.manager;
    this.getUIContext().showAlertDialog({ title: tr('unbind'), message: Wire.text(channel, 'name', id),
      primaryButton: { value: tr('cancel'), action: () => {} }, secondaryButton: { value: tr('unbind'), action: () => {
        if (this.mounted && this.active && this.machineRevision === revision && this.model === boundModel && this.model.connectionGeneration() === connection && this.model.scope() === scope && this.model.profile.manager === owner && this.management.selectedId === id)
          this.management.channelUnbind(this.model, id);
      } } });
  }

  @Builder status() {
    if (this.management.loading) LoadingProgress().height(Tokens.touch).width(Tokens.touch)
    if (this.showError()) ListItem() {
      Text(trError(this.management.error))
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
    }
  }

  private purposeSummary(row:Record<string,Object>):string {
    const effective=Wire.object(row,'effective'),mode=Wire.text(row,'kind')==='launcher' ?
      (Wire.text(row,'id')==='inbox.agent' ? bindingPermission('inbox.agent',Wire.text(Wire.object(row,'override'),'permission_mode')) || 'default' :
        Wire.text(effective,'permission_mode')) : '';
    const effort=Wire.text(effective,'effort');
    return [Wire.text(effective,'model'),effort ? tr(effort) : '',mode ? this.purposePermissionName(mode) : '']
      .filter((value:string)=>!!value).join(' · ') || tr(Wire.text(effective,'provider') ? 'automatic' : 'phone_model_unset');
  }
  private purposeInheritance(row:Record<string,Object>):string {
    const parent=Wire.text(row,'parent');
    if (!Wire.strings(row,'fields').length || (parent!=='agent.new' && Wire.text(row,'id')!=='assistant.supervise')) return '';
    const binding=Wire.object(row,'override');
    return tr(Object.keys(binding).some((key:string)=>!!Wire.text(binding,key)) ? 'phone_model_configured' :
      parent==='agent.new' ? 'phone_follow_agents' : 'phone_model_follow_main');
  }
  private openPurpose(row:Record<string,Object>):void {
    const id=Wire.text(row,'id');
    if (!id || !this.management.modelCatalogRows().some((entry:Record<string,Object>)=>Wire.text(entry,'id')===id)) return;
    this.openDetail('model_purpose',new ManagementRow(id,this.purposeLabel(row),Wire.text(row,'description'),row));
  }
  private openTranslationModel(purposeId: string, defaultTitle: string, rowData: Record<string, Object>, managerId: string = ''): void {
    const id = Wire.text(rowData, 'id');
    const resolvedManager = managerId || (this.model.rosterDefaultId && !this.model.demo ? this.model.rosterDefaultId : this.model.profile.manager);
    if (!id) {
      this.openDetail('models', new ManagementRow('models', tr('phone_settings_models'), '', Wire.payload([], [])), resolvedManager);
      return;
    }
    this.openDetail('model_purpose', new ManagementRow(purposeId, Wire.text(rowData, 'name', defaultTitle), Wire.text(rowData, 'description'), rowData), resolvedManager);
  }
  @Computed get dailyModelRows(): Record<string, Object>[] {
    const rows = this.management.modelCatalogRows();
    return this.model.collaborationRoleDispatchSupported()
      ? rows.filter((row: Record<string, Object>): boolean => Wire.text(row, 'id') !== 'agent.new') : rows;
  }

  @Computed get manualAgentPurpose(): Record<string, Object> | undefined {
    if (!this.model.collaborationRoleDispatchSupported()) return undefined;
    return this.management.modelCatalogRows().find((row: Record<string, Object>): boolean => Wire.text(row, 'id') === 'agent.new');
  }

  private defaultLauncherHealth(): DefaultLauncherHealthReport {
    return evaluateDefaultLauncherHealth(
      this.management.catalogPurposes,
      this.management.providers,
      this.management.data
    );
  }

  @Builder modelCatalogPage() {
    List({space:8}) {
      if (this.management.loading) ListItem() { LoadingProgress().height(30).width(30) }
      if (this.management.error) ListItem() { Column({space:6}) {
        Text(trError(this.management.error))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.danger)
        Button(tr('retry'),{buttonStyle:ButtonStyleMode.TEXTUAL})
          .constraintSize({minHeight:Tokens.controlBar})
          .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .onClick(()=>{this.loadSettingsPage();})
      } }
      if (this.defaultLauncherHealth().state !== 'healthy') {
        ListItem() {
          Column({ space: Tokens.spaceXs }) {
            Row({ space: Tokens.spaceS }) {
              SymbolGlyph($r('sys.symbol.exclamationmark_triangle'))
                .fontSize('18vp')
                .fontColor([this.defaultLauncherHealth().state === 'all_blocked' ? Colors.danger : Colors.needs])
                .accessibilityLevel('no')
              Text(tr(this.defaultLauncherHealth().state === 'all_blocked'
                ? 'launcher_health_all_blocked_title'
                : 'launcher_health_partial_blocked_title').replace('{launcher}', this.defaultLauncherHealth().launcher))
                .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Medium)
                .fontColor(this.defaultLauncherHealth().state === 'all_blocked' ? Colors.danger : Colors.needs)
                .layoutWeight(1)
            }.width('100%')
            if (this.defaultLauncherHealth().affectedPurposes.length > 0) {
              Text(tr('launcher_health_affected_purposes').replace('{purposes}', this.defaultLauncherHealth().affectedPurposes.join(', ')))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .width('100%')
            }
            if (this.defaultLauncherHealth().blockedSummary?.error) {
              Text(this.defaultLauncherHealth().blockedSummary?.error || '')
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .maxLines(2)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .width('100%')
            }
            if (this.defaultLauncherHealth().recommendedFallback) {
              Text(tr('launcher_health_recommended_fallback').replace('{fallback}', this.defaultLauncherHealth().recommendedFallback))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.ink)
                .width('100%')
            }
          }
          .width('100%')
          .padding(Tokens.spaceM)
          .backgroundColor(this.defaultLauncherHealth().state === 'all_blocked' ? Colors.dangerWash : Colors.needsWash)
          .borderRadius(PhoneStyle.cardRadius)
        }.id('models.launcher_health_banner')
      }
      if (this.dailyModelRows.length) {
        ListItem() { PhoneSectionTitle({text:tr('collaboration_daily_models')}) }
        ForEach(this.dailyModelRows,(row:Record<string,Object>)=>{
          ListItem() {
            Button({type:ButtonType.Normal}) {
              Row({space:10}) {
                Column({space:4}) {
                  Text(this.purposeLabel(row))
                    .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('cardTitle'))
                    .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                    .fontWeight(FontWeight.Medium).fontColor(Colors.ink).maxLines(1)
                  if (Wire.text(row,'description').trim()) Text(Wire.text(row,'description').trim())
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                  Text(this.purposeSummary(row))
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontFeature(Tokens.tabularNumerals)
                    .maxLines(1).fontColor(Colors.link)
                  if (this.purposeInheritance(row)) Text(this.purposeInheritance(row))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                  if (Wire.text(row,'status')) Text(Wire.text(row,'status'))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                }.alignItems(HorizontalAlign.Start).layoutWeight(1)
                SymbolGlyph(Symbols.expand).fontSize('14vp').fontColor([Colors.secondary]).accessibilityLevel('no')
              }.width('100%')
            }.width('100%').padding({left:16,right:14,top:11,bottom:11}).backgroundColor(Colors.card(false))
              .borderRadius(PhoneStyle.cardRadius)
              .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.env.dark),radius:PhoneStyle.cardRadius})
              .shadow(PhoneStyle.cardElevation(this.env.dark))
              .onClick(()=>{ Haptics.tap(); this.openPurpose(row); }).id('model-purpose-'+Wire.text(row,'id'))
          }
        },(row:Record<string,Object>)=>Wire.text(row,'id'))
        if (this.management.modelCategories().length) {
          ListItem() {
            Button(tr('phone_model_scope'),{buttonStyle:ButtonStyleMode.TEXTUAL})
              .constraintSize({minHeight:Tokens.controlBar})
              .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .onClick(()=>{this.modelScopeExpanded=!this.modelScopeExpanded;}).id('model-config-scope')
          }
          if (this.modelScopeExpanded) ForEach(this.management.modelCategories(),(row:Record<string,Object>)=>{
            ListItem() { Column({space:4}) {
              Text(this.purposeLabel(row))
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontWeight(FontWeight.Medium).fontColor(Colors.ink)
              Text(Wire.rows(row,'uses').map((use:Record<string,Object>)=>Wire.text(use,'name')).filter((name:string)=>!!name).join('、'))
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.secondary)
            }.alignItems(HorizontalAlign.Start).padding(12) }
          },(row:Record<string,Object>)=>Wire.text(row,'id'))
          ListItem() {
            Text(tr('phone_model_scope_hint'))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary).padding(8)
          }
        }
      } else if (!this.management.loading && !this.management.error) { ListItem() {
        Text(tr('phone_model_none'))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).padding(16)
      } }
      if (this.model.collaborationRolesEnabledFor('')) {
        ListItem() {
          CollaborationRolesSection({
            model: this.model,
            active: this.active,
            providers: this.management.providers,
            onChanged: () => { void this.loadSettingsPage(); }
          })
        }
      }
      ListItem() {
        ModelProfilesSection({
          model: this.model,
          purposes: this.management.catalogPurposes,
          providers: this.management.providers,
          onCatalogChanged: () => {
            void this.loadSettingsPage();
            if (this.model.collaborationRolesEnabledFor('')) void this.model.loadCollaborationRoles(true);
          }
        })
      }
      if (this.management.modelSwitchAllSupported && this.management.modelInheritanceRevision) {
        ListItem() {
          Column({ space: 2 }) {
            Text(tr('wave61_switch_all_title'))
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
            Text(tr('wave61_switch_all_models_page_hint'))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
          }
          .alignItems(HorizontalAlign.Start)
          .width('100%')
          .padding({ left: 16, right: 14, top: 11, bottom: 11 })
          .backgroundColor(Colors.card(false))
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          .shadow(PhoneStyle.cardElevation(this.env.dark))
          .id('settings.model_switch_all.status_card')
        }
      }
      this.safetyApprovalSection()
      ListItem() { PhoneSectionTitle({text:tr('phone_settings_advanced')}) }
      if (this.manualAgentPurpose) {
        ListItem() {
          Button(tr('phone_model_manual_agent_defaults'), { buttonStyle: ButtonStyleMode.TEXTUAL })
            .constraintSize({ minHeight: Tokens.controlTouch })
            .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .onClick((): void => {
              const purpose = this.manualAgentPurpose;
              if (purpose) this.openPurpose(purpose);
            }).id('model-purpose-manual-agent-defaults')
        }
      }
      ListItem() {
        Button(tr('phone_model_provider_keys'),{buttonStyle:ButtonStyleMode.TEXTUAL})
          .constraintSize({minHeight:Tokens.controlBar})
          .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .onClick(()=>this.onOpen('launchers')).id('settings-model-providers')
      }
    }.id('settings.model.catalog').width('100%').height('100%').padding({left:16,right:16,top:12,bottom:16}).backgroundColor(Colors.grouped)
  }

  @Builder modelsPage() {
    Column() {
      if (this.page!=='model_purpose' && this.management.catalogPurposes.length > 0) {
        Select(this.selectOptions(this.management.catalogPurposes.map((item: Record<string, Object>) => this.purposeLabel(item)))).attributeModifier(SelectStyles.inline)
          .selected(this.purposeIndex).value(this.purposeLabel(this.management.catalogPurposes[this.purposeIndex] || {}))
          .onSelect((index: number) => {
            this.purposeIndex = index;
            const item = this.management.catalogPurposes[index];
            this.management.selectPurpose(this.model, Wire.text(item, 'id'));
          }).margin(Tokens.inset)
      }
      List() {
        if (Object.keys(this.management.purpose).length > 0) {
          ListItem() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('purpose'),
            secondaryText: Wire.text(this.management.purpose, 'name', Wire.text(this.management.purpose, 'id')) }) }) }
          ListItem() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('model_provider'),
            secondaryText: this.purposeProviderLabel(Wire.text(this.modelProvider(), 'id')) }) }) }
            .enabled(this.fieldSupported('provider'))
          if (this.fieldSupported('provider')) ListItem() {
            Select(this.providerOptions()).attributeModifier(SelectStyles.inline)
              .width('100%')
              .constraintSize({ minHeight: Tokens.controlTouch })
              .responseRegion({ width: '100%', height: '100%' })
              .optionWidth(OptionWidthMode.FIT_TRIGGER)
              .accessibilityText(tr('model_provider') + ' · ' + this.purposeProviderLabel(this.management.purposeDraft.provider))
              .selected(this.providerIndex()).value(this.purposeProviderLabel(this.management.purposeDraft.provider))
              .onSelect((index: number) => {
                const provider = index === 0 ? '' : Wire.text(this.purposeProviders[index - 1], 'id');
                this.management.changePurposeDraft('provider', provider);
                this.management.loadPurposeModels(this.model);
              }).id('model-purpose-provider')
          }
          ListItem() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('model_id'),
            secondaryText: this.management.purposeDraft.model || Wire.text(Wire.object(this.management.purpose, 'effective'), 'model', tr('automatic')) }) }) }
          if (this.fieldSupported('model') && (Wire.text(this.modelProvider(), 'kind', 'launcher') !== 'launcher' || this.management.providerModels.length === 0)) {
            ListItem() { TextInput({ text: this.management.purposeDraft.model, placeholder: tr('model_id') })
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
              .constraintSize({ minHeight: Tokens.controlTouch })
              .onChange((value: string) => this.management.changePurposeDraft('model', value)) }
          } else if (this.fieldSupported('model') && this.management.providerModels.length > 0) {
            ListItem() {
              Select(this.selectOptions(this.management.providerModels.map((item: Record<string, Object>) => Wire.text(item, 'name', Wire.text(item, 'id'))))).attributeModifier(SelectStyles.inline)
                .selected(this.modelIndex()).value(Wire.text(this.management.providerModels[this.modelIndex()] || {}, 'name', this.management.purposeDraft.model))
                .onSelect((index: number) => this.management.changePurposeDraft('model', Wire.text(this.management.providerModels[index], 'id')))
                .id('model-purpose-model')
            }
          }
          if (this.fieldSupported('effort') && this.effortOptions().length > 0) ListItem() {
            Select(this.selectOptions(this.effortOptions().map((item: string) => tr(item)))).attributeModifier(SelectStyles.inline)
              .value(this.management.purposeDraft.effort || tr('automatic'))
              .onSelect((index: number) => this.management.changePurposeDraft('effort', this.effortOptions()[index]))
          }
          if (Wire.text(this.management.purpose, 'status')) ListItem() {
            ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('status'), secondaryText: Wire.text(this.management.purpose, 'status') }) })
          }
          if (this.management.purposePermissionInEffect()) ListItem() {
            ComposeListItemV2({contentItemV2:new ContentItemV2({primaryText:tr('permissions'),
              secondaryText:this.purposePermissionName(this.management.purposePermissionInEffect())})})
          }.id('settings.model.permission_effective')
          if (this.purposePermissionOptions().length) ListItem() {
            Column({space:6}) {
              Text(tr(this.management.selectedId==='inbox.agent' ? 'phone_inbox_permissions':'permissions'))
                .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink)
              Select(this.selectOptions(this.purposePermissionOptions().map((v:string)=>this.purposePermissionName(v)))).attributeModifier(SelectStyles.inline)
                .value(this.purposePermissionName(this.management.purposeDraft.permissionMode)).enabled(!this.management.saving && !this.management.purposeConflict)
                .onSelect((index:number)=>{const values=this.purposePermissionOptions();if(index>=0 && index<values.length)this.management.changePurposeDraft('permission_mode',values[index]);})
                .id('settings.model.permission')
              if (this.management.selectedId==='inbox.agent') {
                Text(tr('phone_inbox_permission_hint'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(this.management.purposeDraft.permissionMode==='bypassPermissions' ? Colors.danger:Colors.secondary)
                Button(tr('phone_follow_agents'),{buttonStyle:ButtonStyleMode.TEXTUAL})
                  .constraintSize({minHeight:Tokens.controlBar})
                  .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .enabled(!this.management.saving && !this.management.purposeConflict)
                  .onClick(()=>{this.management.restoreInboxInheritance();this.management.loadPurposeModels(this.model);}).id('settings.model.follow_agents')
              }
            }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.inset)
          }
          if (this.management.purposeConflict) ListItem() {
            Button(tr('retry'),{buttonStyle:ButtonStyleMode.TEXTUAL})
              .constraintSize({minHeight:Tokens.controlBar})
              .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .onClick(()=>{this.management.selectPurpose(this.model,this.management.selectedId);}).id('settings.model.reload')
          }
          ListItem() { Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('save')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('save', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('save')).bindTips(tr('save'))
            .enabled(this.purposeChanged() && !this.management.saving && !this.management.purposeConflict).onClick(() => this.management.savePurpose(this.model)).id('settings.model.save') }
        }
        if (this.management.error) ListItem() {
          Text(trError(this.management.error))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
        }
      }.id('settings.model.editor').width('100%').layoutWeight(1)
    }.width('100%').height('100%').enabled(!this.management.saving)
  }

  @Builder sessionModePage(field: string) {
    Column() {
      if (!this.management.canEditSessionMode(this.model, field)) {
        Text(tr('no_capability'))
          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .padding(Tokens.page)
      } else {
        List() {
          ListItem() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: this.modeLabel(field),
            secondaryText: this.currentModeName(field) }) }) }
          if (field === 'model' && this.modeOptionsFor(field).length === 0 && !this.management.loading && !this.management.error) {
            ListItem() {
              Text(tr('session_models_empty'))
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .padding(Tokens.inset)
            }
          }
          if (this.modeOptionsFor(field).length > 0) { ListItem() {
            Select(this.selectOptions(this.modeOptionsFor(field).map((item: string) => this.modeName(field, item)))).attributeModifier(SelectStyles.inline)
              .selected(this.modeOptionsFor(field).indexOf(this.modeDraft(field)))
              .value(this.modeDraft(field) ? this.modeName(field, this.modeDraft(field)) : this.currentModeName(field))
              .onSelect((index: number) => {
                const value = this.modeOptionsFor(field)[index];
                if (!value) return;
                if (field === 'permission_mode') this.permissionMode = value;
                else if (field === 'effort') this.effortMode = value;
                else if (field === 'service_tier') this.serviceTier = value;
                else this.sessionModel = value;
              })
          } }
          if (field === 'service_tier') {
            ForEach(speedOptionsForSession(this.model.selected.data()), (opt: SpeedOption) => {
              ListItem() {
                ComposeListItemV2({
                  contentItemV2: new ContentItemV2({
                    primaryText: tr(opt.titleKey),
                    secondaryText: tr(opt.detailKey)
                  })
                })
              }
            }, (opt: SpeedOption) => opt.id)
            ListItem() {
              Text(tr('session_speed_applies_next_turn'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
            }
          }
          ListItem() { Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('save')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('save', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('save')).bindTips(tr('save')).enabled(!this.management.saving &&
            !this.management.loading && this.modeOptionsFor(field).includes(this.modeDraft(field)) && this.modeDraft(field) !== Wire.text(this.model.selected.data(), field))
            .onClick(() => this.saveMode(field)) }
        }.width('100%')
      }
      if (this.management.error) Text(trError(this.management.error))
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
      if (field === 'model' && this.management.error && !this.management.loading && this.model.connected) {
        Button(tr('retry'))
          .constraintSize({ minHeight: Tokens.controlBar })
          .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .onClick(() => this.loadSettingsPage())
      }
    }.width('100%').height('100%')
  }

  @Builder computerForm() {
    Column({ space: Tokens.page }) {
      TextInput({ text: this.computerName, placeholder: tr('name') })
        .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
        .constraintSize({ minHeight: Tokens.controlTouch })
        .onChange((value: string) => this.computerName = value)
      Select(this.selectOptions(['Mac', 'Linux', 'Windows'])).attributeModifier(SelectStyles.inline).selected(this.computerOs === 'mac' ? 0 : this.computerOs === 'linux' ? 1 : 2).value(this.computerOs === 'mac' ? 'Mac' : this.computerOs === 'linux' ? 'Linux' : 'Windows')
        .onSelect((index: number) => this.computerOs = ['mac', 'linux', 'windows'][index])
      Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('generate_code')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('generate_code', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('generate_code')).bindTips(tr('generate_code')).enabled(this.canPairComputer() && this.computerName.trim().length > 0 && !this.management.saving)
        .onClick(() => this.createComputerPairing())
      if (this.management.error) Text(trError(this.management.error))
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('app.color.persona_danger'))
    }.padding(Tokens.page).width('100%')
  }

  @Builder machineIdentityCard() {
    Row({ space: Tokens.inset }) {
      DeviceMark({ family: this.selectedPlatform.family, fallback: Symbols.machine })
        .id('machines.os.' + (this.selectedPlatform.family || 'unknown'))
      Column({ space: Tokens.fine }) {
        Text(this.machineRow()?.title || this.initialMachine?.title || this.initialMachine?.id || tr('machine'))
          .fontSize(Tokens.title).minFontScale(Tokens.typeMinScaleFor(Tokens.title)).maxFontScale(Tokens.interfaceScaleFor(Tokens.title)).fontWeight(FontWeight.Bold).fontColor(Colors.ink)
          .maxLines(2).textOverflow({ overflow: TextOverflow.Ellipsis })
        if (this.selectedPlatform.detail) Text(this.selectedPlatform.detail).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontColor(Colors.secondary)
        Text(tr(this.machinePending ? 'machine_pending' : Wire.bool(this.machineIdentity, 'online') ? 'machine_status_online' : 'offline'))
          .fontSize(Tokens.meta).minFontScale(Tokens.typeMinScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontWeight(FontWeight.Medium)
          .fontColor(this.machinePending ? Colors.working : Wire.bool(this.machineIdentity, 'online') ? Colors.positive : Colors.secondary)
        if (Wire.text(this.machineIdentity, 'error') || !Wire.bool(this.machineIdentity, 'online') && Wire.text(this.machineIdentity, 'state'))
          Text(Wire.text(this.machineIdentity, 'error') || Wire.text(this.machineIdentity, 'state')).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontColor(Colors.secondary)
      }.layoutWeight(1).alignItems(HorizontalAlign.Start)
    }.width('100%').padding(Tokens.page).alignItems(VerticalAlign.Center)
      .backgroundColor(Colors.card(true)).borderRadius(PhoneStyle.cardRadius)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(nativeEnvironment.dark), radius: PhoneStyle.cardRadius })
      .accessibilityGroup(true).id('machines.identity')
  }

  @Builder machinesPage() {
    Column() {
      List({ space: Tokens.inset }) {
        if (!this.initialMachine?.id) {
          if ((this.machineOwner || this.model).features.includes('machines_add')) ListItem() {
            Button(tr('add_computer')).attributeModifier(ButtonStyles.secondary).width('100%')
              .enabled(this.canPairComputer()).onClick(() => this.addComputerOpen = true).id('machines.add')
          }
          if (this.machineOptions().length > 0) ListItem() {
            Select(this.selectOptions(this.machineOptions().map((row: ResourceRow) => this.machineLabel(row)))).attributeModifier(SelectStyles.inline)
              .selected(Math.max(0, this.machineOptions().findIndex((row: ResourceRow) => row.key() === this.machineDirectoryKey)))
              .value(this.machineChoice ? this.machineLabel(this.machineChoice) : tr('machine'))
              .onSelect((index: number) => { const row = this.machineOptions()[index]; if (row) this.chooseMachine(row); })
              .enabled(!this.management.loading && !this.addComputerOpen).width('100%').id('machines.picker')
          }
        }
        if (this.machineRow() || this.initialMachine?.id && !this.management.error) ListItem() { this.machineIdentityCard() }
        if (this.machineRow()) {
          if (this.machinePending) {
            ListItem() {
              Row({ space: Tokens.gap }) {
                Button(tr('reject')).attributeModifier(ButtonStyles.secondary).fontColor(Colors.danger).layoutWeight(1)
                  .enabled(Wire.text(this.machineIdentity, 'trust') === 'pending' && !!this.screenMachine() && !this.management.loading && !this.management.saving)
                  .onClick(() => { const row = this.machineRow(); if (row) this.confirmMachine(row, false); })
                Button(tr('confirm_computer')).attributeModifier(ButtonStyles.primary).layoutWeight(1)
                  .enabled(Wire.text(this.machineIdentity, 'trust') === 'pending' && !!this.screenMachine() && !this.management.loading && !this.management.saving)
                  .onClick(() => { const row = this.machineRow(); if (row) this.confirmMachine(row, true); }).id('machines.confirm')
              }.width('100%')
            }
          } else {
            if (this.screenMachine() && Wire.bool(this.screenMachine()!.data(), 'online')) ListItem() {
              Button(tr('agent_new_session')).attributeModifier(ButtonStyles.secondary).width('100%')
                .enabled(!!this.machineOwner?.connected && !this.management.loading).id('machines.new.session')
                .onClick(() => { const row = this.screenMachine(); if (this.active && row) this.onNewSession(row); })
            }
            if (this.canOpenScreen()) ListItem() {
              Button(tr('computer_screen_open')).attributeModifier(ButtonStyles.secondary).width('100%')
                .onClick(() => {
                  const row = this.screenMachine();
                  if (row && this.canOpenScreen()) this.onComputer(row);
                }).id('machines.screen')
            }
          }
          if (this.machineOwner && this.management.canRenameMachine(this.machineOwner, this.machineRow()!)) {
            if (this.namingCurrent()) {
              ListItem() {
                Column({ space: Tokens.gap }) {
                  TextInput({ text: this.nameDraft, placeholder: this.machineRow()?.id || '' }).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).accessibilityText(tr('machine_rename'))
                    .onChange((value: string) => this.nameDraft = value).onSubmit(() => this.saveMachineName()).enabled(!this.management.saving).id('machines.rename.input')
                  Text(tr('machine_rename_hint')).fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary)
                  Row({ space: Tokens.gap }) {
                    Button(tr('cancel')).attributeModifier(ButtonStyles.secondary).enabled(!this.management.saving).onClick(() => this.namingMachine = '')
                    Button(tr('save')).attributeModifier(ButtonStyles.primary).enabled(!this.management.saving).onClick(() => this.saveMachineName()).id('machines.rename.save')
                  }
                }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.page).backgroundColor(Colors.card(true)).borderRadius(PhoneStyle.cardRadius)
              }
            } else {
              ListItem() {
                Button(tr('machine_rename')).attributeModifier(ButtonStyles.secondary)
                  .width('100%').id('machines.rename').onClick(() => {
                    this.nameDraft = this.machineRow()?.title || this.machineRow()?.id || '';
                    this.namingOwner = this.machineOwner; this.namingGeneration = this.machineOwner?.connectionGeneration() ?? -1;
                    this.namingMachine = this.machineDirectoryKey; this.management.error = '';
                  })
              }
            }
          }
          if (this.machineOwner && !this.machineOwner.demo && !this.machinePending && Wire.text(this.machineIdentity, 'kind') !== 'hub') ListItem() {
            Button(tr('machine_admin_remove')).attributeModifier(ButtonStyles.quiet).fontColor(Colors.danger)
              .width('100%').onClick(() => this.openMachineAdmin()).id('machines.remove.admin')
          }
        }
        if (this.machineOwner && this.pairingOwnerScope === this.machineOwner.scope() && this.management.pairing['pair_url']) {
          ListItem() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: Wire.text(this.management.pairing, 'name'),
            secondaryText: Wire.text(this.management.pairing, 'machine') }) }) }
          ListItem() {
            Text(Wire.text(this.management.pairing, 'pair_url'))
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontFeature(Tokens.tabularNumerals)
              .copyOption(CopyOptions.LocalDevice).padding(Tokens.page)
          }
          ListItem() {
            Text(tr('expires_at') + ': ' + Wire.text(this.management.pairing, 'expires_at'))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontFeature(Tokens.tabularNumerals)
              .padding(Tokens.page)
          }
          if (this.canRenew()) ListItem() { Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('new_pairing_code')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('new_pairing_code', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('new_pairing_code')).bindTips(tr('new_pairing_code')).onClick(() => this.management.renewPairing(this.machineOwner || this.model)) }
          if (Wire.text(this.management.pairing, 'command')) ListItem() {
            Text(Wire.text(this.management.pairing, 'command'))
              .fontSize(Tokens.typeSize('codeBlock', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('codeBlock'))
              .maxFontScale(Tokens.typeMaxScale('codeBlock'))
              .copyOption(CopyOptions.LocalDevice).padding(Tokens.page)
          }
        }
        if (!this.machineRow() && !this.management.error) {
          if (this.management.loading) {
            ListItem() {
              Row({ space: Tokens.gap }) {
                LoadingProgress().width(20).height(20)
                Text(tr('loading')).fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.secondary)
              }.width('100%').justifyContent(FlexAlign.Center).padding(Tokens.page).id('machines.detail.loading')
            }
          } else if (!this.management.rows.length || this.initialMachine?.id) {
            ListItem() { Text(tr(this.initialMachine?.id ? 'admin_machine_unavailable' : 'no_computer')).fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).padding(Tokens.page) }
          }
        }
        if (this.management.error) ListItem() { Text(trError(this.management.error)).fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.danger).padding(Tokens.inset) }
      }.width('100%').layoutWeight(1).padding({ left: Tokens.page, right: Tokens.page, top: Tokens.inset, bottom: Tokens.section })
    }.width('100%').height('100%').backgroundColor(Colors.listGroup(true))
      .bindSheet($$this.addComputerOpen, this.computerForm(), { title: { title: tr('add_computer') }, height: SheetSize.MEDIUM, showClose: true })
  }

  @Builder scheduleForm() {
    Scroll() {
      Column({ space: Tokens.page }) {
        TextInput({ text: this.management.scheduleDraft.title, placeholder: tr('title') })
          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
          .constraintSize({ minHeight: Tokens.controlTouch })
          .onChange((value: string) => this.management.changeSchedule('title', value)).id('schedule.edit.title')
        TextArea({ text: this.management.scheduleDraft.prompt, placeholder: tr('task') })
          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
          .onChange((value: string) => this.management.changeSchedule('prompt', value)).height(Tokens.inputExpanded).id('schedule.edit.prompt')
        ScheduleTagEditor({ management: this.management })
        Select(this.selectOptions(['once', 'daily', 'interval', 'cron'].map((value: string) => tr(value === 'cron' ? 'cron_repeat_label' : value)))).attributeModifier(SelectStyles.inline)
          .selected(Math.max(0, ['once', 'daily', 'interval', 'cron'].indexOf(this.management.scheduleDraft.repeat)))
          .value(tr(this.management.scheduleDraft.repeat === 'cron' ? 'cron_repeat_label' : this.management.scheduleDraft.repeat))
          .onSelect((index: number) => this.management.changeSchedule('repeat', ['once', 'daily', 'interval', 'cron'][index]))
          .id('schedule.form.repeat')
        if (this.management.scheduleDraft.repeat === 'once') TextInput({ text: this.management.scheduleDraft.at, placeholder: tr('run_at') })
          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
          .fontFeature(Tokens.tabularNumerals)
          .constraintSize({ minHeight: Tokens.controlTouch })
          .onChange((value: string) => this.management.changeSchedule('at', value))
        if (this.management.scheduleDraft.repeat === 'daily') {
          TextInput({ text: this.management.scheduleDraft.time, placeholder: tr('time') })
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
            .fontFeature(Tokens.tabularNumerals)
            .constraintSize({ minHeight: Tokens.controlTouch })
            .onChange((value: string) => this.management.changeSchedule('time', value))
          TextInput({ text: this.management.scheduleDraft.weekdays, placeholder: tr('weekdays') })
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
            .fontFeature(Tokens.tabularNumerals)
            .constraintSize({ minHeight: Tokens.controlTouch })
            .onChange((value: string) => this.management.changeSchedule('weekdays', value))
        }
        if (this.management.scheduleDraft.repeat === 'interval') TextInput({ text: this.management.scheduleDraft.everyMinutes, placeholder: tr('every_minutes') })
          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
          .fontFeature(Tokens.tabularNumerals)
          .constraintSize({ minHeight: Tokens.controlTouch })
          .type(InputType.Number).onChange((value: string) => this.management.changeSchedule('every_minutes', value))
        if (this.management.scheduleDraft.repeat === 'cron') {
          CronScheduleEditor({
            model: this.model,
            cron: this.management.scheduleDraft.cron,
            onCronChange: (nextCron: string): void => this.management.changeSchedule('cron', nextCron)
          })
        }
        if (this.management.schedulePushVisible(this.model)) {
          Column({ space: Tokens.spaceXs }) {
            Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
              Text(tr('schedule_push'))
                .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink).flexShrink(0).constraintSize({ maxWidth: '100%' })
              Select(this.selectOptions([tr('schedule_push_every'), tr('schedule_push_asked')])).attributeModifier(SelectStyles.inline)
                .selected(this.management.scheduleDraft.push === 'asked' ? 1 : 0)
                .value(tr(this.management.scheduleDraft.push === 'asked' ? 'schedule_push_asked' : 'schedule_push_every'))
                .flexShrink(0).constraintSize({ maxWidth: '100%' })
                .onSelect((index: number) => this.management.changeSchedule('push', index === 1 ? 'asked' : ''))
                .id('schedule.form.push')
            }.width('100%')
            Text(tr(this.management.scheduleDraft.push === 'asked' ? 'schedule_push_asked_note' : 'schedule_push_every_note'))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary).width('100%')
          }.width('100%').alignItems(HorizontalAlign.Start)
        }
        if (this.management.selectedScheduleRaw() && resolveScheduleExecutionSummary(this.management.selectedScheduleRaw(), tr).continuing) {
          Column({ space: Tokens.spaceXs }) {
            Text(resolveScheduleExecutionSummary(this.management.selectedScheduleRaw(), tr).summaryLine)
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .width('100%')
          }
          .width('100%')
          .padding(Tokens.spaceM)
          .backgroundColor(Colors.sheetCard)
          .borderRadius(Tokens.radiusCard)
          .id('schedule.form.execution_summary')
        }
        Row() {
          ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('enabled') }) }).layoutWeight(1)
          Toggle({ type: ToggleType.Switch, isOn: this.management.scheduleDraft.enabled })
            .selectedColor(Colors.positive)
            .onChange((value: boolean) => this.management.changeSchedule('enabled', value)).accessibilityText(tr('enabled'))
        }
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('save')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('save', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('save')).bindTips(tr('save')).enabled(this.management.scheduleValid() && !this.management.saving).onClick(() => this.confirmScheduleSave()).id('schedule.edit.save')
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('cancel')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('cancel', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('cancel')).bindTips(tr('cancel')).onClick(() => { if (this.management.cancelSchedule()) this.scheduleEditOpen = false; }).id('schedule.edit.cancel')
        if (this.management.error) Text(trError(this.management.error))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('app.color.persona_danger'))
      }.padding(Tokens.page).width('100%')
    }.width('100%').height('100%')
  }

  @Builder scheduleCreateMenu() {
    Menu() {
      MenuItem({ content: tr('create') }).onClick(() => { this.management.beginSchedule(); this.scheduleEditOpen = true; })
      ForEach(listScheduleTemplates(), (template: ScheduleTemplate) => {
        MenuItem({ content: tr(template.titleKey) }).onClick(() => {
          if (!this.management.saving) {
            this.management.beginSchedule();
            if (this.management.applyScheduleTemplate(template.id, tr(template.titleKey), tr(template.promptKey))) this.scheduleEditOpen = true;
          }
        })
      }, (template: ScheduleTemplate) => template.id)
    }
  }

  private scheduleOutcomeColor(phase: ScheduledRunPhase): ResourceColor {
    const tone = scheduledRunPhaseTone(phase);
    if (tone === 'positive') return Colors.positive;
    if (tone === 'danger') return Colors.danger;
    if (tone === 'warning') return Colors.needs;
    if (tone === 'progress') return Colors.link;
    return Colors.secondary;
  }

  private scheduleTaskOutcomeLabel(raw: Record<string, Object>): string {
    const outcome = resolveTaskLastOutcome(raw);
    return outcome ? tr(outcome.labelKey) : '';
  }

  private scheduleRunPhaseOf(raw: Record<string, Object>): ScheduledRunPhase {
    const parsed = parseScheduledRunRecord(raw);
    if (parsed) return parsed.phase;
    return decodeScheduledRunPhase(Wire.text(raw, 'phase'), Wire.text(raw, 'status') || Wire.text(raw, 'run_status'), {
      deliveryUnknown: Wire.bool(raw, 'delivery_unknown'),
      quiet: Wire.bool(raw, 'quiet'),
      ownerSkipped: Wire.bool(raw, 'owner_skipped'),
      conditionSkipped: Wire.bool(raw, 'condition_skipped'),
      ended: Wire.bool(raw, 'ended')
    });
  }

  private scheduleRunMetaText(raw: Record<string, Object>): string {
    const parsed = parseScheduledRunRecord(raw);
    const phase = parsed ? parsed.phase : this.scheduleRunPhaseOf(raw);
    const at = parsed?.at || Wire.text(raw, 'last_phase_at') || Wire.text(raw, 'at') || Wire.text(raw, 'due');
    const target = resolveScheduledRunChatTarget({
      machineId: Wire.text(raw, 'machine_id'),
      sessionId: Wire.text(raw, 'session_id'),
      originMachineId: Wire.text(raw, 'origin_machine_id'),
      originSessionId: Wire.text(raw, 'origin_session_id')
    });
    const parts: string[] = [tr(scheduledRunPhaseLabelKey(phase))];
    if (at) parts.push(this.scheduleTime(at));
    if (target?.kind === 'source') parts.push(tr(target.labelKey));
    return parts.filter((v: string) => !!v).join(' · ');
  }

  private scheduleTime(value:string): string {
    if (!value) return '';
    const date = new Date(value);
    if (!Number.isFinite(date.getTime())) return value;
    return date.toLocaleDateString() + ' · ' + String(date.getHours()).padStart(2,'0') + ':' + String(date.getMinutes()).padStart(2,'0');
  }
  @Builder scheduleMenu(row:ManagementRow) {
    Menu() {
      MenuItem({content:tr('edit')}).onClick(() => { this.management.beginSchedule(row); this.scheduleEditOpen = true; })
      MenuItem({content:tr('run_now')}).onClick(() => this.confirmScheduleRun(row))
      MenuItem({content:tr('delete')}).contentFontColor(Colors.danger).onClick(() => this.confirmScheduleDelete(row))
    }
  }
  @Computed get visibleSchedules(): BoundRow<ManagementRow>[] {
    if (!this.management.scheduleTag) return this.managementRowBindings;
    return this.managementRowBindings.filter((binding: BoundRow<ManagementRow>) =>
      this.management.matchesScheduleTag(binding.value));
  }

  @Builder schedulesPage() {
    List({space:6}) {
      ListItem() {
        Row({space:10}) {
          Button({type:ButtonType.Normal}) {
            Row({space:7}) {
              SymbolGlyph(Symbols.plus).fontSize('16vp').fontColor([Colors.link])
              Text(tr('create'))
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .fontWeight(FontWeight.Medium).fontColor(Colors.link)
            }
          }.constraintSize({minHeight:38}).padding({left:13,right:13,top:Tokens.spaceXs,bottom:Tokens.spaceXs}).borderRadius(Tokens.radiusCapsule).backgroundColor(Colors.surface)
            .responseRegion({ x: 0, y: -3, width: '100%', height: Tokens.controlBar }).bindMenu(this.scheduleCreateMenu).id('schedules.create')
          Blank().layoutWeight(1)
          Button({type:ButtonType.Circle}) { SymbolGlyph(Symbols.refresh).fontSize('16vp').fontColor([Colors.ink]) }
            .width(38).height(38).padding(0).backgroundColor(Colors.surface).accessibilityText(tr('refresh'))
            .responseRegion(ButtonStyles.touchRegion(38))
            .onClick(() => this.management.load('schedules',this.model)).id('schedules.refresh')
        }.width('100%')
      }
      if (this.management.scheduleTagOptions.length) {
        ListItem() { ScheduleTagFilter({ management: this.management }) }
      }
      ListItem() { PhoneSectionTitle({text:tr('phone_scheduled'),trailing:String(this.visibleSchedules.length)}) }
      ForEach(this.visibleSchedules, (binding: BoundRow<ManagementRow>) => {
        ListItem() {
          Column() {
            Row({space:10}) {
              Stack() { SymbolGlyph(Symbols.calendar).fontSize('18vp').fontColor([Colors.teal]) }.width(32).height(32).backgroundColor(Colors.control).borderRadius(Tokens.radiusControl)
              Column({space:4}) {
                Text(binding.value.title)
                  .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontWeight(FontWeight.Medium).fontColor(Colors.ink).maxLines(2)
                if (Wire.text(binding.value.raw, 'cron_text') || Wire.text(binding.value.raw, 'cron') || binding.value.detail || this.scheduleTaskOutcomeLabel(binding.value.raw))
                  Text(
                    [
                      Wire.text(binding.value.raw, 'cron_text') || Wire.text(binding.value.raw, 'cron'),
                      this.scheduleTime(binding.value.detail) || this.scheduleTaskOutcomeLabel(binding.value.raw)
                    ].filter((v: string) => !!v).join(' · ')
                  )
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontFeature(Tokens.tabularNumerals)
                    .fontColor(Colors.secondary).maxLines(2)
                if (resolveScheduleExecutionSummary(binding.value.raw, tr).continuing) {
                  Text(resolveScheduleExecutionSummary(binding.value.raw, tr).summaryLine)
                    .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontColor(Colors.secondary)
                    .maxLines(2)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                    .id('schedule.execution.' + binding.value.id)
                }
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              Toggle({type:ToggleType.Switch,isOn:Wire.bool(binding.value.raw,'enabled')}).selectedColor(Colors.positive)
                .onChange((enabled:boolean) => { Haptics.tap(); this.management.setScheduleEnabled(this.model,binding.value,enabled); }).accessibilityText(binding.value.title)
              Button({type:ButtonType.Circle}) { Image(Symbols.more).width(18).height(18).fillColor(Colors.secondary) }
                .width(31).height(31).padding(0).backgroundColor(Colors.control).accessibilityText(tr('more'))
                .responseRegion(ButtonStyles.touchRegion(31)).bindMenu(this.scheduleMenu(binding.value))
                .id('schedule.menu.' + binding.value.id)
            }.width('100%')
            if (binding.value.scheduleTags.length) {
              ScheduleTagBadges({ tags: binding.value.scheduleTags }).margin({ top: Tokens.spaceS })
            }
          }.width('100%').padding(12).backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
            .shadow(PhoneStyle.cardElevation(this.env.dark))
        }.id('schedule.' + binding.value.id)
      }, (binding: BoundRow<ManagementRow>) => binding.key)
      if (this.management.lastRunReceipt['session_id']) ListItem() {
        ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('run_started') }) })
      }.onClick(() => { const target = this.management.scheduleReceiptChat(this.model); if (target) this.onChat(target); }).id('schedule.receipt')
      if (!this.management.rows.length && !this.management.loading && !this.management.error)
        ListItem() {
          Text(tr('phone_no_schedules'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary).padding(16).width('100%').backgroundColor(Colors.surface).borderRadius(Tokens.radiusCard)
        }
      ListItem() {
        Button({ type: ButtonType.Normal }) {
          Row({ space: Tokens.inset }) {
            Stack({ alignContent: Alignment.Center }) {
              SymbolGlyph($r('sys.symbol.eye')).fontSize('17vp').fontColor([Colors.ai]).accessibilityLevel('no')
            }.width(32).height(32).backgroundColor(Colors.aiWash).borderRadius(Tokens.radiusControl)
            Column({ space: 2 }) {
              Text(tr('assistant_watches_title'))
                .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .width('100%')
              Text(tr('assistant_watches_settings_hint'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor(Colors.secondary)
                .maxLines(2)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .width('100%')
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            SymbolGlyph(Symbols.expand).fontSize('14vp').fontColor([Colors.secondary]).accessibilityLevel('no')
          }
          .width('100%')
          .constraintSize({ minHeight: Tokens.touch })
          .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
        }
        .buttonStyle(ButtonStyleMode.TEXTUAL)
        .width('100%')
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
        .onClick(() => {
          Haptics.tap();
          this.onOpen('assistant_watches');
        })
        .id('schedules.watches')
      }
      ListItem() {
        Button({ type: ButtonType.Normal }) {
          Row({ space: Tokens.inset }) {
            Stack({ alignContent: Alignment.Center }) {
              SymbolGlyph($r('sys.symbol.bell')).fontSize('17vp').fontColor([Colors.link]).accessibilityLevel('no')
            }.width(32).height(32).backgroundColor(Colors.control).borderRadius(Tokens.radiusControl)
            Column({ space: 2 }) {
              Text(tr('inbox_history_link_label'))
                .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .width('100%')
              Text(tr('inbox_history_palette_title'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor(Colors.secondary)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .width('100%')
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            SymbolGlyph(Symbols.expand).fontSize('14vp').fontColor([Colors.secondary]).accessibilityLevel('no')
          }
          .width('100%')
          .constraintSize({ minHeight: Tokens.touch })
          .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
        }
        .buttonStyle(ButtonStyleMode.TEXTUAL)
        .width('100%')
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
        .onClick(() => {
          Haptics.tap();
          this.onOpen('assistant_notifications');
        })
        .id('schedules.notifications_history')
      }
      if (this.scheduleRunBindings.length) ListItem() { PhoneSectionTitle({text:tr('phone_history')}) }
      ForEach(this.scheduleRunBindings, (binding: BoundRow<ManagementRow>) => {
        ListItem() {
          Row({space:10}) {
            Column({space:4}) {
              Text(binding.value.title)
                .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink).maxLines(2)
              Text(this.scheduleRunMetaText(binding.value.raw))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(this.scheduleOutcomeColor(this.scheduleRunPhaseOf(binding.value.raw)))
            }.alignItems(HorizontalAlign.Start).layoutWeight(1)
            SymbolGlyph(Symbols.expand).fontSize('13vp').fontColor([Colors.secondary])
          }.padding(13).width('100%').backgroundColor(Colors.surface).borderRadius(Tokens.radiusCard)
        }.id('schedule.run.' + binding.value.id)
          .onClick(() => { const target = this.management.scheduleRunChat(this.model, binding.value); if (target) this.onChat(target); })
      }, (binding: BoundRow<ManagementRow>) => binding.key)
      if (this.management.loading) ListItem() { LoadingProgress().width(28).height(28) }
      if (this.management.error) ListItem() {
        Text(trError(this.management.error))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.danger).padding(Tokens.inset)
      }
    }.width('100%').height('100%').padding({left:16,right:16,top:6,bottom:12}).backgroundColor(Colors.grouped)
      .bindSheet($$this.scheduleEditOpen, this.scheduleForm(), { title: { title: tr(this.management.scheduleDraft.id ? 'edit' : 'create') }, height: SheetSize.LARGE, showClose: true,
        onDisappear: (): void => { this.management.cancelSchedule(); } })
  }

  @Builder
  private triageSwitchItem(
    key: TriageSwitchKey,
    title: string,
    hint: string,
    checked: boolean,
    enabled: boolean,
    exampleKind: TriageExampleKind,
    replyMinutes: number
  ) {
    Column({ space: Tokens.spaceS }) {
      Row({ space: Tokens.inset }) {
        Column({ space: 2 }) {
          Text(title)
            .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontColor(Colors.ink)
            .width('100%')
          Text(hint)
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
            .fontColor(Colors.secondary)
            .width('100%')
        }.layoutWeight(1).alignItems(HorizontalAlign.Start)

        Toggle({ type: ToggleType.Switch, isOn: checked })
          .selectedColor(Colors.positive)
          .enabled(enabled)
          .accessibilityText(title)
          .onChange((value: boolean) => {
            if (value !== checked) {
              Haptics.tap();
              this.saveTriage(key, value);
            }
          })
      }.width('100%').constraintSize({ minHeight: 54 })

      TriageExampleCard({ kind: exampleKind, replyMinutes: replyMinutes })
    }
    .width('100%')
    .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceM, bottom: Tokens.spaceM })
    .id('triage.' + key)
  }

  @Builder triagePage() {
    List({ space: Tokens.section }) {
      if (this.management.triageUnsupported) {
        ListItem() {
          Text(tr('triage_unsupported'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.env.isCompactSlab))
            .fontColor(Colors.secondary)
            .width('100%')
            .padding(Tokens.spaceL)
            .backgroundColor(Colors.surface)
            .borderRadius(PhoneStyle.cardRadius)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
            .shadow(PhoneStyle.cardElevation(this.env.dark))
            .id('triage.unsupported')
        }
      } else if (Object.keys(this.management.data).length > 0) {
        // Section 1: Session Triage + Triage Model
        ListItem() {
          Column({ space: Tokens.gap }) {
            PhoneSectionTitle({ text: tr('triage_section_triage') })
            Column() {
              this.triageSwitchItem(
                'enabled',
                tr('triage_enabled_title'),
                tr('triage_enabled_hint'),
                parseTriageSwitches(this.management.data).enabled,
                canToggleTriageSwitch(parseTriageSwitches(this.management.data), 'enabled', this.management.saving),
                'enabled',
                replyReminderMinutesOf(parseTriageSwitches(this.management.data))
              )
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
              Button({ type: ButtonType.Normal }) {
                Row({ space: Tokens.inset }) {
                  Text(tr('triage_model_title'))
                    .layoutWeight(1)
                    .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('cardTitle'))
                    .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                    .fontColor(Colors.ink)
                  SymbolGlyph($r('sys.symbol.chevron_right')).fontSize('14vp').fontColor([Colors.secondary]).accessibilityLevel('no')
                }.width('100%').constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.page, right: Tokens.page })
              }
              .buttonStyle(ButtonStyleMode.TEXTUAL)
              .backgroundColor(Color.Transparent)
              .width('100%')
              .onClick(() => { Haptics.tap(); this.openTriageModel(); })
              .id('triage.model')
            }
            .width('100%')
            .backgroundColor(Colors.surface)
            .borderRadius(PhoneStyle.cardRadius)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
            .shadow(PhoneStyle.cardElevation(this.env.dark))

            Text(tr('triage_section_footer'))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
              .fontColor(Colors.secondary)
              .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
              .width('100%')
          }.width('100%').alignItems(HorizontalAlign.Start)
        }

        // Section 2: After Triage
        ListItem() {
          Column({ space: Tokens.gap }) {
            PhoneSectionTitle({ text: tr('triage_section_after') })
            Column() {
              this.triageSwitchItem(
                'decide',
                tr('triage_decide_title'),
                tr('triage_decide_hint'),
                parseTriageSwitches(this.management.data).decide,
                canToggleTriageSwitch(parseTriageSwitches(this.management.data), 'decide', this.management.saving),
                'decide',
                replyReminderMinutesOf(parseTriageSwitches(this.management.data))
              )
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
              this.triageSwitchItem(
                'auto_continue',
                tr('triage_auto_continue_title'),
                tr('triage_auto_continue_hint'),
                parseTriageSwitches(this.management.data).auto_continue,
                canToggleTriageSwitch(parseTriageSwitches(this.management.data), 'auto_continue', this.management.saving),
                'auto_continue',
                replyReminderMinutesOf(parseTriageSwitches(this.management.data))
              )
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
              this.triageSwitchItem(
                'wake',
                tr('triage_wake_title'),
                tr('triage_wake_hint'),
                parseTriageSwitches(this.management.data).wake,
                canToggleTriageSwitch(parseTriageSwitches(this.management.data), 'wake', this.management.saving),
                'wake',
                replyReminderMinutesOf(parseTriageSwitches(this.management.data))
              )
              if (parseTriageSwitches(this.management.data).closeout !== undefined) {
                Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
                this.triageSwitchItem(
                  'closeout',
                  tr('triage_closeout_title'),
                  tr('triage_closeout_hint'),
                  parseTriageSwitches(this.management.data).closeout === true,
                  canToggleTriageSwitch(parseTriageSwitches(this.management.data), 'closeout', this.management.saving),
                  'closeout',
                  replyReminderMinutesOf(parseTriageSwitches(this.management.data))
                )
              }
              if (parseTriageSwitches(this.management.data).closeout_ask !== undefined) {
                Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
                this.triageSwitchItem(
                  'closeout_ask',
                  tr('triage_closeout_ask_title'),
                  tr('triage_closeout_ask_hint'),
                  parseTriageSwitches(this.management.data).closeout_ask === true,
                  canToggleTriageSwitch(parseTriageSwitches(this.management.data), 'closeout_ask', this.management.saving),
                  'closeout_ask',
                  replyReminderMinutesOf(parseTriageSwitches(this.management.data))
                )
              }
            }
            .width('100%')
            .backgroundColor(Colors.surface)
            .borderRadius(PhoneStyle.cardRadius)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
            .shadow(PhoneStyle.cardElevation(this.env.dark))

            Text(tr('triage_after_footer'))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
              .fontColor(Colors.secondary)
              .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
              .width('100%')
          }.width('100%').alignItems(HorizontalAlign.Start)
        }

        // Section 3: Reply Reminder (always independent of Session Triage)
        ListItem() {
          Column({ space: Tokens.gap }) {
            PhoneSectionTitle({ text: tr('triage_section_reminder') })
            Column() {
              this.triageSwitchItem(
                'reply_reminder',
                tr('triage_reply_reminder_title'),
                tr('triage_reply_reminder_hint').replace('{minutes}', String(replyReminderMinutesOf(parseTriageSwitches(this.management.data)))),
                parseTriageSwitches(this.management.data).reply_reminder,
                canToggleTriageSwitch(parseTriageSwitches(this.management.data), 'reply_reminder', this.management.saving),
                'reply_reminder',
                replyReminderMinutesOf(parseTriageSwitches(this.management.data))
              )
            }
            .width('100%')
            .backgroundColor(Colors.surface)
            .borderRadius(PhoneStyle.cardRadius)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
            .shadow(PhoneStyle.cardElevation(this.env.dark))
          }.width('100%').alignItems(HorizontalAlign.Start)
        }
      }

      if (this.management.error) ListItem() {
        Column({ space: Tokens.gap }) {
          Text(trError(this.management.error))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor($r('app.color.persona_danger'))
            .width('100%')
          if (Object.keys(this.management.data).length === 0) {
            Button(tr('retry'), { buttonStyle: ButtonStyleMode.TEXTUAL })
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .onClick(() => { Haptics.tap(); this.loadSettingsPage(); })
              .id('triage.retry')
          }
        }
        .width('100%')
        .alignItems(HorizontalAlign.Start)
        .padding(Tokens.inset)
      }
    }.width('100%').height('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.inset, bottom: 24 }).backgroundColor(Colors.grouped)
  }

  private secretSet(name: string): boolean {
    return Wire.rows(this.management.extensionDetail, 'secrets').some((item: Record<string, Object>) =>
      Wire.text(item, 'name') === name && Wire.bool(item, 'set'));
  }
  private qrPayload(prompt: Record<string, Object>): string {
    const value = Wire.text(prompt, 'qr_text', Wire.text(prompt, 'url', Wire.text(prompt, 'verification_uri_complete')));
    return value.length <= 4096 && /^https:\/\//.test(value) ? value : '';
  }

  @Builder extensionOperationPanel() {
    if (Object.keys(this.management.operation).length > 0) ListItem() {
      Column({ space: Tokens.inset }) {
        ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('operation'),
          secondaryText: tr(Wire.text(this.management.operation, 'state')) + ' · ' + Wire.text(this.management.operation, 'step') }) })
        if (Wire.text(this.management.operation, 'error')) Text(Wire.text(this.management.operation, 'error'))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('app.color.persona_danger'))
        ForEach(Wire.rows(this.management.operation, 'steps'), (step: Record<string, Object>) => {
          Text(Wire.text(step, 'id') + ' · ' + Wire.text(step, 'state') + (Wire.bool(step, 'cached') ? ' · ' + tr('cached') : ''))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .padding(Tokens.inset)
        }, (step: Record<string, Object>, index: number) => String(index) + ':' + Wire.text(step, 'id') + ':' + Wire.text(step, 'state') + ':' + String(Wire.bool(step, 'cached')))
        Row() {
          if (['running', 'needs_consent'].includes(Wire.text(this.management.operation, 'state')))
            Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('refresh')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('refresh', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('refresh')).bindTips(tr('refresh')).onClick(() => this.refreshOperation())
          if (['running', 'needs_consent'].includes(Wire.text(this.management.operation, 'state')))
            Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('cancel')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('cancel', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('cancel')).bindTips(tr('cancel')).onClick(() => this.management.cancelExtensionOperation(this.model))
          if (Wire.text(this.management.operation, 'state') === 'failed' && Wire.bool(this.management.operation, 'retryable'))
            Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick(() => this.management.retryExtensionOperation(this.model))
          if (Wire.text(this.management.operation, 'state') === 'needs_consent' && Object.keys(this.management.preview).length > 0)
            Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('review')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('review', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('review')).bindTips(tr('review')).onClick(() => this.extensionPreviewOpen = true)
        }
      }.padding(Tokens.inset).width('100%').alignItems(HorizontalAlign.Start)
    }.id('extension.operation')
  }

  @Builder bundleHeader(member: Record<string, Object>) {
    Text(Wire.text(Wire.object(member, 'manifest'), 'name', Wire.text(Wire.object(member, 'manifest'), 'id')))
      .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('secondary'))
      .maxFontScale(Tokens.typeMaxScale('secondary'))
      .fontWeight(FontWeight.Medium).padding(Tokens.inset)
  }
  @Builder extensionPreviewForm() {
    Column() {
      List() {
        ListItem() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: Wire.text(Wire.object(this.management.preview, 'manifest'), 'name', this.management.catalogSelectedId),
          secondaryText: Wire.text(Wire.object(this.management.preview, 'manifest'), 'version') }) }) }
        if (this.previewClientSupport().hasContent) ListItem() {
          this.extensionClientSupportView(this.previewClientSupport(), 'extension.preview.clients', false)
        }
        ForEach(Wire.rows(this.management.preview, 'permissions'), (permission: Record<string, Object>) => {
          ListItem() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: Wire.text(permission, 'title', Wire.text(permission, 'key')),
            secondaryText: Wire.text(permission, 'detail') }) }) }.id('permission.' + Wire.text(permission, 'key'))
        }, (permission: Record<string, Object>) => Wire.text(permission, 'key'))
        ForEach(Wire.rows(this.management.preview, 'added_permissions'), (permission: Record<string, Object>) => {
          ListItem() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: Wire.text(permission, 'title', Wire.text(permission, 'key')),
            secondaryText: Wire.text(permission, 'detail') }) }) }.id('added.permission.' + Wire.text(permission, 'key'))
        }, (permission: Record<string, Object>) => Wire.text(permission, 'key'))
        ForEach(Wire.strings(this.management.preview, 'warnings'), (warning: string) => {
          ListItem() {
            Text(warning)
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
          }
        }, (warning: string) => warning)
        ForEach(Wire.rows(this.management.preview, 'bundle'), (member: Record<string, Object>) => {
          ListItemGroup({ header: () => this.bundleHeader(member) }) {
            ForEach(Wire.rows(member, 'permissions'), (permission: Record<string, Object>) => {
              ListItem() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: Wire.text(permission, 'title', Wire.text(permission, 'key')),
                secondaryText: Wire.text(permission, 'detail') }) }) }
            }, (permission: Record<string, Object>) => Wire.text(permission, 'key'))
            ForEach(Wire.strings(member, 'warnings'), (warning: string) => {
              ListItem() {
                Text(warning)
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
              }
            }, (warning: string) => warning)
          }
        }, (member: Record<string, Object>) => Wire.text(member, 'preview_id'))
        if (Wire.strings(this.management.preview, 'unresolved').length > 0 || !this.management.previewReady())
          ListItem() {
            Text(tr('dependencies_unresolved'))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
          }
      }.width('100%').layoutWeight(1)
      Row() {
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('cancel')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('cancel', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('cancel')).bindTips(tr('cancel')).onClick(() => {
          this.extensionPreviewOpen = false;
          if (Wire.text(this.management.operation, 'state') === 'needs_consent') this.management.cancelExtensionOperation(this.model);
          else this.management.preview = {};
        })
        Button({ type: ButtonType.Circle }) { if (IconActions.busy(Wire.bool(this.management.preview, 'upgrade') ? 'upgrade' : 'install')) LoadingProgress().width(Tokens.symbol).height(Tokens.symbol).color(Colors.link); else SymbolGlyph(IconActions.symbol(Wire.bool(this.management.preview, 'upgrade') ? 'upgrade' : 'install')).fontSize(Tokens.symbolFont).fontColor([IconActions.color(Wire.bool(this.management.preview, 'upgrade') ? 'upgrade' : 'install', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr(Wire.bool(this.management.preview, 'upgrade') ? 'upgrade' : 'install')).bindTips(tr(Wire.bool(this.management.preview, 'upgrade') ? 'upgrade' : 'install'))
          .enabled(this.management.previewReady() && !this.management.saving)
          .onClick(() => this.management.confirmExtensionPreview(this.model).then((ok: boolean) => { if (ok) this.extensionPreviewOpen = false; }))
      }.justifyContent(FlexAlign.SpaceBetween).width('100%').padding(Tokens.inset)
      if (this.management.error) Text(trError(this.management.error))
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
    }.width('100%').height('100%')
  }

  @Builder extensionCatalogPage() {
    List() {
      ListItem() {
        Row() {
          TextInput({ text: this.management.catalogQuery, placeholder: tr('search') })
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
            .constraintSize({ minHeight: Tokens.controlTouch })
            .onChange((value: string) => this.management.catalogQuery = value).layoutWeight(1)
          Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('search')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('search', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('search')).bindTips(tr('search')).onClick(() => this.management.loadExtensionCatalog(this.model))
        }
      }
      if (this.management.catalogMarkets.length > 0) ListItem() {
        Select(this.selectOptions(this.catalogMarketOptions())).attributeModifier(SelectStyles.inline)
          .selected(this.management.catalogMarket ? Math.max(0, this.management.catalogMarkets.findIndex((market: Record<string, Object>) => Wire.text(market, 'id') === this.management.catalogMarket) + 1) : 0)
          .value(this.catalogMarketName())
          .onSelect((index: number) => this.management.loadExtensionCatalog(this.model, this.management.catalogQuery,
            index === 0 ? '' : Wire.text(this.management.catalogMarkets[index - 1], 'id')))
      }
      this.extensionOperationPanel()
      ForEach(this.catalogRowBindings, (binding: BoundRow<ManagementRow>) => {
        ListItem() {
          Column() {
            ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: binding.value.title,
              secondaryText: Wire.text(binding.value.raw, 'problem', Wire.text(binding.value.raw, 'description', Wire.text(binding.value.raw, 'version'))) }) })
            if (this.rowClientSupport(binding.value.raw).badgeText) {
              this.extensionClientSupportView(
                this.rowClientSupport(binding.value.raw),
                'catalog.' + Wire.text(binding.value.raw, 'market') + '.' + binding.value.id + '.clients',
                true
              )
            }
            Button({ type: ButtonType.Circle }) { if (IconActions.busy(Wire.bool(binding.value.raw, 'upgradable') ? 'upgrade' : 'preview')) LoadingProgress().width(Tokens.symbol).height(Tokens.symbol).color(Colors.link); else SymbolGlyph(IconActions.symbol(Wire.bool(binding.value.raw, 'upgradable') ? 'upgrade' : 'preview')).fontSize(Tokens.symbolFont).fontColor([IconActions.color(Wire.bool(binding.value.raw, 'upgradable') ? 'upgrade' : 'preview', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr(Wire.bool(binding.value.raw, 'upgradable') ? 'upgrade' : 'preview')).bindTips(tr(Wire.bool(binding.value.raw, 'upgradable') ? 'upgrade' : 'preview'))
              .enabled(Wire.bool(this.management.data, 'can_install') && !Wire.text(binding.value.raw, 'problem') && !this.management.saving)
              .onClick(() => this.previewCatalogRow(binding.value))
          }.padding(Tokens.inset).width('100%').alignItems(HorizontalAlign.Start)
        }.id('catalog.' + Wire.text(binding.value.raw, 'market') + '.' + binding.value.id)
      }, (binding: BoundRow<ManagementRow>) => binding.key)
      if (!this.management.catalogRows.length && !this.management.loading) ListItem() {
        PersonaEmptyState({
          symbol: Symbols.apps,
          title: tr('craft_empty_settings_catalog_title'),
          message: tr('craft_empty_settings_catalog_hint'),
          actionLabel: tr('refresh'),
          compact: true,
          identity: 'settings.catalog.empty',
          onAction: () => { void this.management.loadExtensionCatalog(this.model); }
        })
      }
      if (this.management.error) ListItem() {
        Text(trError(this.management.error))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
      }
    }.width('100%').height('100%')
  }

  @Builder settingsConflictBanner(
    identityPrefix: string,
    busy: boolean,
    onReload: () => void,
    onOverwrite: () => void
  ) {
    Column({ space: Tokens.spaceS }) {
      Row({ space: Tokens.spaceS }) {
        SymbolGlyph($r('sys.symbol.exclamationmark_triangle_fill'))
          .fontSize('18vp')
          .fontColor([Colors.working])
          .accessibilityLevel('no')
        Column({ space: 2 }) {
          Text(tr('settings_conflict_title'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(600)
            .fontColor(Colors.ink)
          Text(tr('settings_conflict_message'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
        }
        .layoutWeight(1)
        .alignItems(HorizontalAlign.Start)
      }
      .width('100%')

      Flex({ wrap: FlexWrap.Wrap, space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) } }) {
        Button(tr('settings_conflict_reload'), { type: ButtonType.Capsule })
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .backgroundColor(Colors.control)
          .fontColor(Colors.ink)
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .enabled(!busy)
          .onClick(() => { Haptics.selection(); onReload(); })
          .id(identityPrefix + '.reload')

        Button(tr('settings_conflict_overwrite'), { type: ButtonType.Capsule })
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .backgroundColor(Colors.action)
          .fontColor(Colors.onAction)
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .enabled(!busy)
          .onClick(() => { Haptics.tap(); onOverwrite(); })
          .id(identityPrefix + '.overwrite')
      }
    }
    .width('100%')
    .padding(Tokens.spaceM)
    .backgroundColor($r('app.color.todo_review_caution_fill'))
    .borderRadius(Tokens.radiusControl)
    .id(identityPrefix)
  }

  @Builder extensionDetailPage() {
    List() {
      if (Wire.text(this.management.extensionDetail, 'version', Wire.text(this.management.extensionDetail, 'source'))) ListItem() {
        Text(Wire.text(this.management.extensionDetail, 'version', Wire.text(this.management.extensionDetail, 'source')))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor($r('sys.color.font_secondary')).padding(Tokens.inset)
      }
      if (this.detailClientSupport().hasContent) ListItem() {
        this.extensionClientSupportView(this.detailClientSupport(), 'extension.detail.clients', false)
      }
      if (extractCodeIntelContributionsFromExtension(this.management.extensionDetail).length > 0) ListItem() {
        Row({ space: Tokens.spaceS }) {
          Text(tr('code_intel_badge'))
            .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('badge'))
            .maxFontScale(Tokens.typeMaxScale('badge'))
            .fontColor(Colors.ai)
            .padding({ left: Tokens.spaceSm, right: Tokens.spaceSm, top: 3, bottom: 3 })
            .backgroundColor(Colors.aiWash)
            .borderRadius(Tokens.radiusCapsule)
          Text(extractCodeIntelContributionsFromExtension(this.management.extensionDetail).join(', '))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
        }
        .padding({ left: Tokens.inset, right: Tokens.inset, bottom: Tokens.spaceXs })
        .id('extension.code_intelligence.badge')
      }
      if (this.management.extensionConfigConflict) ListItem() {
        Column() {
          this.settingsConflictBanner(
            'extension.config.conflict',
            this.management.saving,
            () => { void this.management.reloadExtensionAfterConflict(this.model); },
            () => { void this.management.overwriteExtensionAfterConflict(this.model); }
          )
        }
        .padding(Tokens.inset)
      }
      if (Wire.bool(this.management.extensionDetail, 'read_only')) ListItem() {
        Text(tr('read_only'))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .padding(Tokens.inset)
      }
      if (parseExtensionTurnOffWarnings(this.management.extensionDetail).length > 0) ListItem() {
        Column({ space: Tokens.spaceXs }) {
          Text(tr('extension_turn_off_warning_title'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.needs)
            .width('100%')
          ForEach(parseExtensionTurnOffWarnings(this.management.extensionDetail), (warningText: string) => {
            Text(warningText)
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .width('100%')
          }, (warningText: string) => warningText)
        }
        .width('100%')
        .padding(Tokens.spaceM)
        .backgroundColor(Colors.needsWash)
        .borderRadius(PhoneStyle.cardRadius)
        .id('extension.turn_off_warnings')
      }
      this.extensionOperationPanel()
      if (this.management.extensionConfigFields.length > 0 && this.management.extensionSchemaSupported) {
        ForEach(this.extensionConfigFieldsBindings, (binding: BoundRow<ManagementInput>) => {
          ListItem() {
            Column() {
              Text(binding.value.label)
                .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              if (binding.value.kind === 'boolean') Toggle({ type: ToggleType.Switch, isOn: binding.value.value === 'true' })
                .selectedColor(Colors.positive)
                .onChange((value: boolean) => this.management.changeInput(this.management.extensionConfigFields, binding.value.key, String(value)))
              else if (binding.value.kind === 'enum') Select(this.selectOptions(binding.value.options)).attributeModifier(SelectStyles.inline)
                .selected(Math.max(0, binding.value.options.indexOf(binding.value.value))).value(binding.value.value)
                .onSelect((index: number) => this.management.changeInput(this.management.extensionConfigFields, binding.value.key, binding.value.options[index]))
              else TextInput({ text: binding.value.value, placeholder: binding.value.label })
                .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
                .fontFeature(binding.value.kind === 'integer' || binding.value.kind === 'number' ? Tokens.tabularNumerals : Tokens.proportionalNumerals)
                .constraintSize({ minHeight: Tokens.controlTouch })
                .type(binding.value.kind === 'integer' || binding.value.kind === 'number' ? InputType.Number : InputType.Normal)
                .onChange((value: string) => this.management.changeInput(this.management.extensionConfigFields, binding.value.key, value))
            }.padding(Tokens.inset).width('100%').alignItems(HorizontalAlign.Start)
          }.id('extension.config.' + binding.value.key)
        }, (binding: BoundRow<ManagementInput>) => binding.key)
        ListItem() { Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('save')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('save', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('save')).bindTips(tr('save')).enabled(this.management.extensionConfigChanged() && !this.management.saving && !Wire.bool(this.management.extensionDetail, 'read_only'))
          .onClick(() => this.confirmExtensionSave()) }
      } else if (!this.management.extensionSchemaSupported) ListItem() {
        Text(tr('unknown_field'))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .padding(Tokens.inset)
      }
      ForEach(this.extensionSecretFieldsBindings, (binding: BoundRow<ManagementInput>) => {
        ListItem() {
          Column({ space: 6 }) {
            Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
              Text(binding.value.label)
                .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
              Text(
                (binding.value.referenceProviderName || binding.value.referenceProvider)
                  ? tr('secret_ref_from_provider').replace('{provider}', binding.value.referenceProviderName || binding.value.referenceProvider)
                  : binding.value.set || this.secretSet(binding.value.key)
                    ? tr('secret_ref_state_set')
                    : binding.value.required
                      ? tr('secret_ref_state_required')
                      : tr('secret_ref_state_not_set')
              )
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor((binding.value.referenceProviderName || binding.value.referenceProvider) ? Colors.link : Colors.secondary)
            }.width('100%')
            if (binding.value.description) {
              Text(binding.value.description)
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .width('100%')
            }
            if (binding.value.referenceTitle) {
              Text(binding.value.referenceTitle)
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .width('100%')
            }
            if (this.management.supportsExtensionSecretReferences(this.model) && !Wire.bool(this.management.extensionDetail, 'read_only')) {
              Row() {
                Text(tr('secret_ref_use_toggle'))
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.ink)
                  .layoutWeight(1)
                Toggle({ type: ToggleType.Switch, isOn: binding.value.useReference })
                  .selectedColor(Colors.action)
                  .onChange((checked: boolean) => this.management.setSecretUseReference(binding.value.key, checked))
                  .id('extension.secret.ref_toggle.' + binding.value.key)
              }.width('100%').constraintSize({ minHeight: Tokens.touch })
            }
            if (binding.value.useReference && this.management.supportsExtensionSecretReferences(this.model)) {
              TextInput({ text: binding.value.value, placeholder: tr('secret_ref_placeholder') })
                .type(InputType.Normal)
                .fontFamily('monospace')
                .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
                .constraintSize({ minHeight: Tokens.controlTouch })
                .onChange((value: string) => this.management.changeInput(this.management.extensionSecretFields, binding.value.key, value))
                .id('extension.secret.ref.' + binding.value.key)
              Text(tr('secret_ref_hint'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .width('100%')
            } else {
              TextInput({ text: binding.value.value, placeholder: binding.value.set || this.secretSet(binding.value.key) ? tr('secret_ref_enter_new') : binding.value.label })
                .type(InputType.Password).showPasswordIcon(false)
                .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
                .constraintSize({ minHeight: Tokens.controlTouch })
                .onChange((value: string) => this.management.changeInput(this.management.extensionSecretFields, binding.value.key, value))
              Text(tr('secret_ref_value_hint'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .width('100%')
            }
            Row() {
              Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('save')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('save', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('save')).bindTips(tr('save')).enabled(!!binding.value.value.trim() && !this.management.saving && !Wire.bool(this.management.extensionDetail, 'read_only')).onClick(() => this.management.saveExtensionSecret(this.model, binding.value))
              if (this.secretSet(binding.value.key) || !!binding.value.referenceUri) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('clear')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('clear', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('clear')).bindTips(tr('clear')).enabled(!this.management.saving && !Wire.bool(this.management.extensionDetail, 'read_only')).onClick(() => this.management.clearExtensionSecret(this.model, binding.value))
            }
          }.padding(Tokens.inset).width('100%').alignItems(HorizontalAlign.Start)
        }.id('extension.secret.' + binding.value.key)
      }, (binding: BoundRow<ManagementInput>) => binding.key)
      if (this.management.extensionSecretUsers.length > 0 || this.management.extensionHandoffRules.length > 0) {
        ListItem() {
          SecretProviderSections({
            secretUsers: this.management.extensionSecretUsers,
            handoffRules: this.management.extensionHandoffRules,
            saving: this.management.saving,
            readOnly: Wire.bool(this.management.extensionDetail, 'read_only'),
            resolveMachineName: (id: string): string => this.model.machineName(id),
            onRemoveRule: (ruleId: string) => { void this.management.removeExtensionHandoffRule(this.model, ruleId); }
          }).padding(Tokens.inset)
        }.id('extension.secret_provider')
      }
      if (this.model.features.includes('extension_auth') && Object.keys(this.management.auth).length > 0) {
        ListItem() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('sign_in'),
          secondaryText: Wire.text(this.management.auth, 'account', Wire.text(this.management.auth, 'state')) }) }) }
        if (['signed_out', 'expired'].includes(Wire.text(this.management.auth, 'state')))
          ListItem() { Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('sign_in')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('sign_in', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('sign_in')).bindTips(tr('sign_in')).enabled(!this.management.saving).onClick(() => this.management.extensionAuthStep(this.model, this.management.selectedId, true)) }
        if (Wire.text(this.management.auth, 'state') === 'signed_in')
          ListItem() { Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('sign_out')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('sign_out', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('sign_out')).bindTips(tr('sign_out')).onClick(() => this.management.extensionLogout(this.model, this.management.selectedId)) }
        if (Object.keys(this.management.authPrompt).length > 0) {
          if (Wire.text(this.management.authPrompt, 'url')) ListItem() {
            Text(Wire.text(this.management.authPrompt, 'url'))
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontFeature(Tokens.tabularNumerals)
              .copyOption(CopyOptions.LocalDevice).padding(Tokens.inset)
          }
          if (Wire.text(this.management.authPrompt, 'user_code')) ListItem() {
            Text(Wire.text(this.management.authPrompt, 'user_code'))
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontFeature(Tokens.tabularNumerals)
              .copyOption(CopyOptions.LocalDevice).padding(Tokens.inset)
          }
          if (Wire.text(this.management.authPrompt, 'hint')) ListItem() {
            Text(Wire.text(this.management.authPrompt, 'hint'))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .padding(Tokens.inset)
          }
          if (this.qrPayload(this.management.authPrompt)) ListItem() { QRCode(this.qrPayload(this.management.authPrompt)).width(Tokens.qr).height(Tokens.qr).margin(Tokens.page) }
          ForEach(this.authFieldsBindings, (binding: BoundRow<ManagementInput>) => ListItem() {
            TextInput({ text: binding.value.value, placeholder: binding.value.label }).type(binding.value.secret ? InputType.Password : InputType.Normal)
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
              .constraintSize({ minHeight: Tokens.controlTouch })
              .onChange((value: string) => this.management.changeInput(this.management.authFields, binding.value.key, value))
          }.id('extension.auth.' + binding.value.key), (binding: BoundRow<ManagementInput>) => binding.key)
          if (Wire.text(this.management.authPrompt, 'error')) ListItem() {
            Text(Wire.text(this.management.authPrompt, 'error'))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
          }
          ListItem() { Button({ type: ButtonType.Circle }) { if (IconActions.busy(Wire.text(this.management.authPrompt, 'kind') ? 'check_status' : 'continue')) LoadingProgress().width(Tokens.symbol).height(Tokens.symbol).color(Colors.link); else SymbolGlyph(IconActions.symbol(Wire.text(this.management.authPrompt, 'kind') ? 'check_status' : 'continue')).fontSize(Tokens.symbolFont).fontColor([IconActions.color(Wire.text(this.management.authPrompt, 'kind') ? 'check_status' : 'continue', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr(Wire.text(this.management.authPrompt, 'kind') ? 'check_status' : 'continue')).bindTips(tr(Wire.text(this.management.authPrompt, 'kind') ? 'check_status' : 'continue'))
            .onClick(() => this.management.extensionAuthStep(this.model, this.management.selectedId, false)) }
        }
      }
      ForEach(Wire.rows(this.management.extensionDetail, 'ui'), (page: Record<string, Object>) => {
        if (Wire.text(page, 'id')) ListItem() { Button({ type: ButtonType.Normal }) { Row({ space: Tokens.inset }) { Text(Wire.text(page, 'title', Wire.text(page, 'id'))).fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).layoutWeight(1); SymbolGlyph($r('sys.symbol.chevron_right')).fontSize('14vp').fontColor([Colors.secondary]) }.width('100%').constraintSize({ minHeight: Tokens.touch }) }.buttonStyle(ButtonStyleMode.TEXTUAL).backgroundColor(Color.Transparent).padding({ left: Tokens.page, right: Tokens.page }).onClick(() => this.onExtension(this.management.selectedId, Wire.text(page, 'id'), Wire.text(page, 'title', Wire.text(page, 'id')))) }
      }, (page: Record<string, Object>) => Wire.text(page, 'id'))
      if (Wire.text(this.management.extensionDetail, 'origin').startsWith('market:') && !Wire.bool(this.management.extensionDetail, 'read_only'))
        ListItem() { Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('remove')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('remove', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('remove')).bindTips(tr('remove')).onClick(() => this.confirmExtensionRemove()) }
      this.extensionSchedulesSection()
      this.extensionTrustSection()
      if (this.management.error) ListItem() {
        Text(trError(this.management.error))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
      }
    }.width('100%').height('100%')
  }

  private currentUiLocaleTag(): string {
    if (this.model.language && this.model.language !== 'default') return this.model.language;
    try {
      return i18n.System.getSystemLanguage() || 'en';
    } catch (_) {
      return 'en';
    }
  }

  private rowClientSupport(raw: Record<string, Object>): ExtensionClientSupportPresentation {
    return presentExtensionClientSupport(
      readExtensionClientsField(raw),
      tr,
      DEFAULT_HARMONY_EXTENSION_PLATFORM,
      this.currentUiLocaleTag()
    );
  }

  private previewClientSupport(): ExtensionClientSupportPresentation {
    return this.rowClientSupport(this.management.preview);
  }

  private detailClientSupport(): ExtensionClientSupportPresentation {
    return this.rowClientSupport(this.management.extensionDetail);
  }

  private detailSchedules(): HarmonyExtensionScheduleItem[] {
    return parseExtensionSchedules(this.management.extensionDetail);
  }

  @Builder extensionClientSupportView(
    support: ExtensionClientSupportPresentation,
    idPrefix: string,
    compact: boolean = false
  ) {
    Column({ space: Tokens.spaceXs }) {
      if (support.badgeText) {
        Text(support.badgeText)
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.secondary)
          .padding({ left: Tokens.spaceSm, right: Tokens.spaceSm, top: 3, bottom: 3 })
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusCapsule)
          .id(idPrefix + '.badge')
      }
      if (!compact && support.unsupportedNotice) {
        Text(support.unsupportedNotice)
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
          .fontColor(Colors.secondary)
          .width('100%')
          .id(idPrefix + '.notice')
      }
    }
    .width('100%')
    .padding(compact ? { top: 2, bottom: 2 } : { left: Tokens.inset, right: Tokens.inset, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
    .alignItems(HorizontalAlign.Start)
  }

  @Builder extensionSchedulesSection() {
    if (this.detailSchedules().length > 0) {
      ListItem() {
        Column({ space: Tokens.spaceXs }) {
          PersonaSectionLabel({ text: tr('extension_schedules_title') })
          Column() {
            ForEach(this.detailSchedules(), (sched: HarmonyExtensionScheduleItem, idx: number) => {
              Column() {
                if (idx > 0) {
                  Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
                }
                Column({ space: Tokens.spaceXxs }) {
                  Text(sched.title)
                    .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('cardTitle'))
                    .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.ink)
                    .width('100%')
                  if (formatExtensionScheduleHint(sched, tr, this.currentUiLocaleTag())) {
                    Text(formatExtensionScheduleHint(sched, tr, this.currentUiLocaleTag()))
                      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                      .fontColor(Colors.secondary)
                      .width('100%')
                  }
                }
                .width('100%')
                .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceSm, bottom: Tokens.spaceSm })
                .alignItems(HorizontalAlign.Start)
                .id('extension.schedule.' + sched.id)
              }
            }, (sched: HarmonyExtensionScheduleItem) => sched.id)
          }
          .width('100%')
          .clip(true)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          .shadow(PhoneStyle.cardElevation(this.env.dark))

          Text(tr('extension_schedules_footer'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
            .fontColor(Colors.secondary)
            .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
            .width('100%')
        }
        .width('100%')
        .padding(Tokens.inset)
        .alignItems(HorizontalAlign.Start)
        .id('extension.schedules.section')
      }
    }
  }

  private async loadApprovalPlainExplain(owner: ClientModel): Promise<void> {
    if (!owner.connected || owner.demo) {
      this.approvalPlainExplain = undefined;
      this.approvalExplainManager = '';
      return;
    }
    const seq = ++this.approvalExplainSeq;
    const gen = owner.connectionGeneration(), scope = owner.scope(), page = this.page;
    const manager = (owner.profile.manager || owner.rosterDefaultId || '').trim();
    const fresh = (): boolean =>
      this.mounted && this.active && this.page === page && this.model === owner &&
      owner.owns(gen, scope) && seq === this.approvalExplainSeq;
    try {
      const data = await owner.repo().call(
        '/api/v1/assistant',
        'GET',
        {},
        '',
        fresh,
        false,
        undefined,
        false,
        undefined,
        this.extensionTrustHeaders(owner)
      );
      if (!fresh()) return;
      const serverMgr = typeof data['manager'] === 'string' ? (data['manager'] as string).trim() : '';
      const effectiveMgr = manager || serverMgr;
      this.approvalExplainManager = effectiveMgr;
      this.approvalPlainExplain = parseApprovalPlainExplainConfig(data, effectiveMgr);
    } catch (_) {
      if (fresh()) {
        this.approvalPlainExplain = undefined;
        this.approvalExplainManager = '';
      }
    }
  }

  private async saveApprovalPlainExplain(nextValue: boolean): Promise<void> {
    const owner = this.model;
    const previous = this.approvalPlainExplain;
    if (this.approvalExplainSaving || previous === undefined || nextValue === previous) {
      return;
    }
    if (!owner.connected || owner.demo || owner.viewerRole === 'answer_only' || owner.viewerRole === 'read_only') return;
    const seq = ++this.approvalExplainWriteSeq;
    const gen = owner.connectionGeneration(), scope = owner.scope();
    const manager = (this.approvalExplainManager || owner.profile.manager || owner.rosterDefaultId || 'assistant').trim();
    const headers: Record<string, string> = { 'X-Persona-Manager': manager };
    const admit = (): boolean =>
      this.mounted && seq === this.approvalExplainWriteSeq && this.model === owner && owner.owns(gen, scope);
    this.approvalExplainSaving = true;
    this.approvalPlainExplain = nextValue;
    try {
      const result = await owner.repo().call(
        '/api/v1/assistant',
        'PUT',
        buildApprovalPlainExplainPayload(nextValue),
        '',
        admit,
        false,
        undefined,
        false,
        undefined,
        headers
      );
      if (!admit()) return;
      if (!verifyApprovalPlainExplainResponse(result, manager, nextValue)) {
        throw new Error('request_updated');
      }
      this.approvalPlainExplain = nextValue;
      Haptics.success();
    } catch (error) {
      if (admit()) {
        this.approvalPlainExplain = previous;
        Haptics.error();
        const message = error instanceof HttpFailure && error.userMessage
          ? error.userMessage
          : trError((error as Error).message || 'failed');
        toastCenter.error(message);
      }
    } finally {
      if (this.mounted && seq === this.approvalExplainWriteSeq) {
        this.approvalExplainSaving = false;
      }
    }
  }

  @Builder safetyApprovalSection() {
    if (this.approvalPlainExplain !== undefined) {
      ListItem() {
        Column({ space: Tokens.spaceXs }) {
          PhoneSectionTitle({ text: tr('approval_safety_section_title') })
          Row({ space: Tokens.spaceM }) {
            Column({ space: Tokens.spaceXxs }) {
              Text(tr('approval_explain_setting_title'))
                .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontColor(Colors.ink)
                .width('100%')
              Text(tr('approval_explain_setting_hint'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor(Colors.secondary)
                .width('100%')
            }
            .layoutWeight(1)
            .alignItems(HorizontalAlign.Start)

            Toggle({ type: ToggleType.Switch, isOn: this.approvalPlainExplain === true })
              .selectedColor(Colors.positive)
              .enabled(!this.approvalExplainSaving && this.model.connected && !this.model.demo &&
                this.model.viewerRole !== 'answer_only' && this.model.viewerRole !== 'read_only')
              .accessibilityText(tr('approval_explain_setting_title'))
              .onChange((val: boolean) => {
                if (this.approvalPlainExplain === undefined || val === this.approvalPlainExplain) return;
                Haptics.selection();
                void this.saveApprovalPlainExplain(val);
              })
              .id('settings.safety.approval_plain_explain')
          }
          .width('100%')
          .constraintSize({ minHeight: Tokens.controlTouch })
          .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceSm, bottom: Tokens.spaceSm })
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          .shadow(PhoneStyle.cardElevation(this.env.dark))
        }
        .width('100%')
        .alignItems(HorizontalAlign.Start)
        .id('settings.safety.section')
      }
    }
  }

  private extensionTrustHeaders(owner: ClientModel): Record<string, string> | undefined {
    const manager = (owner.profile.manager || owner.rosterDefaultId || '').trim();
    if (!manager) return undefined;
    const headers: Record<string, string> = {};
    headers[INTEGRATIONS_MANAGER_HEADER] = manager;
    return headers;
  }

  private async loadExtensionTrust(owner: ClientModel, extensionId: string, preserveNotice: boolean = false): Promise<void> {
    if (!extensionId) return;
    const seq = ++this.extensionTrustSeq;
    const gen = owner.connectionGeneration(), scope = owner.scope(), page = this.page;
    const fresh = (): boolean => this.mounted && this.active && this.page === page && this.model === owner &&
      owner.owns(gen, scope) && seq === this.extensionTrustSeq && this.management.selectedId === extensionId;
    if (!preserveNotice) {
      this.extensionTrustNotice = '';
      this.extensionTrustConflict = null;
      this.extensionTrustDraftTrust = '';
      this.extensionTrustDraftCategories = [];
    }
    try {
      const raw = await owner.repo().call(
        extensionTrustListPath(),
        'GET',
        {},
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.extensionTrustHeaders(owner)
      );
      if (!fresh()) return;
      const parsed = parseExtensionTrustList(raw);
      this.extensionTrustSupportsPatch = parsed.supports_grant_patch;
      this.extensionTrust = trustForExtension(parsed.items, extensionId, parsed.default_revision);
      if (!preserveNotice) this.extensionTrustNotice = '';
    } catch (err) {
      if (!fresh()) return;
      this.extensionTrust = null;
      this.extensionTrustNotice = trError(err instanceof Error ? err.message : 'failed');
    }
  }

  private async reloadExtensionTrustAfterConflict(): Promise<void> {
    const extId = this.management.selectedId;
    if (!extId) return;
    this.extensionTrustConflict = null;
    this.extensionTrustDraftTrust = '';
    this.extensionTrustDraftCategories = [];
    await this.loadExtensionTrust(this.model, extId, false);
  }

  private async overwriteExtensionTrustAfterConflict(): Promise<void> {
    const conflict = this.extensionTrustConflict;
    const draftTrust = this.extensionTrustDraftTrust;
    if (!conflict || !draftTrust) return;
    await this.saveExtensionTrust(draftTrust, this.extensionTrustDraftCategories, conflict.currentRevision);
  }

  private async patchExtensionTrustCategory(cat: string, action: ExtensionGrantAction): Promise<void> {
    const extId = this.management.selectedId;
    const owner = this.model;
    if (!extId || this.extensionTrustBusy) return;
    const readOnly = Wire.bool(this.management.extensionDetail, 'read_only');
    const source = Wire.text(this.management.extensionDetail, 'source');
    if (!isExtensionTrustEditable(readOnly, source)) return;
    const gen = owner.connectionGeneration(), scope = owner.scope(), page = this.page;
    const fresh = (): boolean => this.mounted && this.active && this.page === page && this.model === owner &&
      owner.owns(gen, scope) && this.management.selectedId === extId;
    const prevCats = this.extensionTrust ? this.extensionTrust.categories.slice() : [];
    const nextCats = action === 'grant'
      ? (prevCats.includes(cat) ? prevCats : prevCats.concat([cat]))
      : prevCats.filter((c: string) => c !== cat);
    this.extensionTrustBusy = true;
    this.extensionTrustNotice = '';
    try {
      const raw = await owner.repo().call(
        extensionTrustPath(extId),
        'PATCH',
        buildExtensionTrustPatchPayload(cat, action),
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.extensionTrustHeaders(owner)
      );
      if (!fresh()) return;
      this.extensionTrust = parseExtensionTrust(raw);
      this.extensionTrustConflict = null;
      this.extensionTrustDraftTrust = '';
      this.extensionTrustDraftCategories = [];
      Haptics.success();
    } catch (error) {
      if (!fresh()) return;
      const failure = error as HttpFailure;
      const status = failure instanceof HttpFailure ? failure.status : 0;
      const code = failure instanceof HttpFailure ? failure.code : '';
      const rawBody = failure instanceof HttpFailure ? failure.rawBody : '';
      if (isExtensionTrustMovedConflict(status, code)) {
        const parsedConflict = parseSettingsMovedConflict('extension_trust', extId, status, code, rawBody);
        this.extensionTrustConflict = parsedConflict;
        this.extensionTrustDraftTrust = this.extensionTrust?.trust || 'third_party';
        this.extensionTrustDraftCategories = nextCats;
        this.extensionTrustNotice = tr('extension_trust_moved');
      } else {
        this.extensionTrustNotice = trError(code || (error as Error).message || 'failed');
      }
    } finally {
      this.extensionTrustBusy = false;
    }
  }

  private async saveExtensionTrust(
    trust: ExtensionTrustLevel,
    categories: string[],
    expectedRevisionOverride: string = ''
  ): Promise<void> {
    const current = this.extensionTrust;
    const extId = this.management.selectedId;
    const owner = this.model;
    if (!current || !extId || this.extensionTrustBusy) return;
    const readOnly = Wire.bool(this.management.extensionDetail, 'read_only');
    const source = Wire.text(this.management.extensionDetail, 'source');
    if (!isExtensionTrustEditable(readOnly, source)) return;
    const gen = owner.connectionGeneration(), scope = owner.scope(), page = this.page;
    const fresh = (): boolean => this.mounted && this.active && this.page === page && this.model === owner &&
      owner.owns(gen, scope) && this.management.selectedId === extId;
    this.extensionTrustBusy = true;
    this.extensionTrustNotice = '';
    try {
      const raw = await owner.repo().call(
        extensionTrustPath(extId),
        'PUT',
        buildExtensionTrustPutPayload(trust, categories, expectedRevisionOverride || current.revision),
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.extensionTrustHeaders(owner)
      );
      if (!fresh()) return;
      this.extensionTrust = parseExtensionTrust(raw);
      this.extensionTrustConflict = null;
      this.extensionTrustDraftTrust = '';
      this.extensionTrustDraftCategories = [];
      Haptics.success();
    } catch (error) {
      if (!fresh()) return;
      const failure = error as HttpFailure;
      const status = failure instanceof HttpFailure ? failure.status : 0;
      const code = failure instanceof HttpFailure ? failure.code : '';
      const rawBody = failure instanceof HttpFailure ? failure.rawBody : '';
      if (isExtensionTrustMovedConflict(status, code)) {
        const parsedConflict = parseSettingsMovedConflict('extension_trust', extId, status, code, rawBody);
        this.extensionTrustConflict = parsedConflict;
        this.extensionTrustDraftTrust = trust;
        this.extensionTrustDraftCategories = categories.slice();
        this.extensionTrustNotice = tr('extension_trust_moved');
      } else {
        this.extensionTrustNotice = trError(code || (error as Error).message || 'failed');
      }
    } finally {
      this.extensionTrustBusy = false;
    }
  }

  @Builder extensionTrustSection() {
    if (this.extensionTrust !== null || !!this.extensionTrustNotice || this.extensionTrustConflict !== null) {
      ListItem() {
        Column({ space: Tokens.spaceS }) {
          PersonaSectionLabel({ text: tr('extension_trust_section') })
          if (this.extensionTrustConflict !== null) {
            this.settingsConflictBanner(
              'extension.trust.conflict',
              this.extensionTrustBusy,
              () => { void this.reloadExtensionTrustAfterConflict(); },
              () => { void this.overwriteExtensionTrustAfterConflict(); }
            )
          }
          if (this.extensionTrust !== null) {
            Row({ space: Tokens.spaceS }) {
              Column({ space: Tokens.spaceXxs }) {
                Text(tr('extension_trust_owner_title'))
                  .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.ink)
                Text(tr('extension_trust_owner_detail'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              Toggle({ type: ToggleType.Switch, isOn: this.extensionTrust.trust === 'owner' })
                .selectedColor(Colors.positive)
                .enabled(!this.extensionTrustBusy && isExtensionTrustEditable(Wire.bool(this.management.extensionDetail, 'read_only'), Wire.text(this.management.extensionDetail, 'source')))
                .onChange((isOwner: boolean) => {
                  const currentOwner = this.extensionTrust?.trust === 'owner';
                  if (isOwner === currentOwner) return;
                  const cats = this.extensionTrust ? this.extensionTrust.categories : [];
                  void this.saveExtensionTrust(isOwner ? 'owner' : 'third_party', cats);
                })
                .id('extension.trust.owner')
            }.width('100%')

            if (this.extensionTrust.trust !== 'owner') {
              Column({ space: Tokens.spaceXs }) {
                ForEach(INFO_CATEGORIES.slice(), (cat: string) => {
                  Row({ space: Tokens.spaceS }) {
                    Text(tr(infoCategoryLabelKey(cat) || cat) || cat)
                      .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('secondary'))
                      .maxFontScale(Tokens.typeMaxScale('secondary'))
                      .fontColor(Colors.ink)
                      .layoutWeight(1)
                    Toggle({ type: ToggleType.Switch, isOn: this.extensionTrust?.categories.includes(cat) === true })
                      .selectedColor(Colors.positive)
                      .enabled(!this.extensionTrustBusy && isExtensionTrustEditable(Wire.bool(this.management.extensionDetail, 'read_only'), Wire.text(this.management.extensionDetail, 'source')))
                      .onChange((enabled: boolean) => {
                        const currentEnabled = this.extensionTrust?.categories.includes(cat) === true;
                        if (enabled === currentEnabled) return;
                        if (this.extensionTrustSupportsPatch) {
                          void this.patchExtensionTrustCategory(cat, enabled ? 'grant' : 'revoke');
                          return;
                        }
                        const prev = this.extensionTrust ? this.extensionTrust.categories : [];
                        const next = enabled ? (prev.includes(cat) ? prev : prev.concat([cat])) : prev.filter((c: string) => c !== cat);
                        void this.saveExtensionTrust('third_party', next);
                      })
                      .id('extension.trust.cat.' + cat)
                  }.width('100%')
                }, (cat: string) => cat)
              }.width('100%').padding({ top: Tokens.spaceXs })
            }

            Text(tr(this.extensionTrust.trust === 'owner' ? 'extension_trust_owner_footer' : 'extension_trust_third_party_footer'))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .width('100%')
          }

          if (this.extensionTrustNotice) {
            Text(this.extensionTrustNotice)
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.needs)
              .width('100%')
              .id('extension.trust.notice')
          }
        }
        .width('100%')
        .padding(Tokens.spaceM)
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .alignItems(HorizontalAlign.Start)
        .id('extension.trust.card')
      }
    }
  }

  private connectorAllowed(id: string): boolean {
    const normalized = id.trim().toLowerCase();
    if (!this.model.mailModuleAllowed() && (normalized === 'mail' || normalized.startsWith('mail:'))) return false;
    if (!this.model.larkModuleAllowed() && ['larksync', 'feishu_bot', 'feishu-bot', 'lark_bot'].includes(normalized)) return false;
    return true;
  }
  private channelAllowed(id: string): boolean {
    const normalized = id.trim().toLowerCase();
    if (!this.model.larkModuleAllowed() && ['feishu', 'feishu_bot', 'feishu-bot', 'lark_bot'].includes(normalized)) return false;
    return true;
  }
  private connectorStarting(raw: Record<string, Object>): boolean {
    return Wire.text(raw, 'status') === 'starting';
  }
  private connectorStatusText(status: string): string {
    return status === 'starting' ? tr('connector_status_starting') : status;
  }
  private stopConnectorStartPoll(): void {
    if (this.connectorStartTimer !== -1) {
      clearInterval(this.connectorStartTimer);
      this.connectorStartTimer = -1;
    }
    this.connectorStartTicks = 0;
    this.connectorStartTarget = '';
  }
  private syncConnectorStartPoll(): void {
    const raw = this.selectedConnector()?.raw;
    const shouldPoll = this.mounted && this.active && this.page === 'connector_detail' && this.model.connected &&
      this.connectorAllowed(this.management.selectedId) && !!raw && this.connectorStarting(raw) &&
      Wire.bool(raw, 'enabled', true);
    if (!shouldPoll) {
      this.stopConnectorStartPoll();
      return;
    }
    const target = this.model.scope() + '|' + this.model.profile.manager + '|' + this.management.selectedId;
    if (this.connectorStartTimer !== -1 && this.connectorStartTarget === target) return;
    this.stopConnectorStartPoll();
    this.connectorStartTarget = target;
    this.connectorStartTimer = setInterval(() => {
      if (!this.mounted || !this.active || this.page !== 'connector_detail' || !this.model.connected ||
        !this.model.isAppInForeground()) return;
      if (this.management.loading || this.management.saving) return;
      if (++this.connectorStartTicks > 60) {
        this.stopConnectorStartPoll();
        return;
      }
      void this.management.refreshConnectorDetail(this.model);
    }, 3000);
  }
  @Builder connectorDetailPage() {
    List() {
      if (!this.connectorAllowed(this.management.selectedId)) {
        ListItem() {
          Text(tr('read_only'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor($r('sys.color.font_secondary')).padding(Tokens.inset)
        }
      } else {
      if (Wire.text(this.selectedConnector()?.raw || {}, 'status')) ListItem() {
        Text(this.connectorStatusText(Wire.text(this.selectedConnector()?.raw || {}, 'status')))
          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .padding(Tokens.inset)
      }
      if (this.selectedConnector() && Wire.text(this.selectedConnector()?.raw || {}, 'account'))
        ListItem() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('account'), secondaryText: Wire.text(this.selectedConnector()?.raw || {}, 'account') }) }) }
      if (this.selectedConnector() && Wire.text(this.selectedConnector()?.raw || {}, 'via'))
        ListItem() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('via'), secondaryText: Wire.text(this.selectedConnector()?.raw || {}, 'via') }) }) }
      if (this.selectedConnector() && Wire.text(this.selectedConnector()?.raw || {}, 'error'))
        ListItem() {
          Text(Wire.text(this.selectedConnector()?.raw || {}, 'error'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(['starting', 'rate_limited'].includes(Wire.text(this.selectedConnector()?.raw || {}, 'status'))
              ? $r('sys.color.font_secondary') : $r('app.color.persona_danger'))
            .padding(Tokens.inset)
        }
      if (this.selectedConnector() && Wire.has(this.selectedConnector()?.raw || {}, 'enabled')) ListItem() {
        Row() {
          ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('enabled') }) }).layoutWeight(1)
          Toggle({ type: ToggleType.Switch, isOn: Wire.bool(this.selectedConnector()?.raw || {}, 'enabled') })
            .selectedColor(Colors.positive)
            .onChange((value: boolean) => this.management.setConnectorSetting(this.model, this.selectedConnector() as ManagementRow, 'enabled', value))
        }
      }
      if (this.selectedConnector() && Wire.has(this.selectedConnector()?.raw || {}, 'inbox')) ListItem() {
        Row() {
          ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('inbox') }) }).layoutWeight(1)
          Toggle({ type: ToggleType.Switch, isOn: Wire.bool(this.selectedConnector()?.raw || {}, 'inbox') })
            .selectedColor(Colors.positive)
            .onChange((value: boolean) => this.management.setConnectorSetting(this.model, this.selectedConnector() as ManagementRow, 'inbox', value))
        }
      }
      if (this.selectedConnector() && Wire.has(this.selectedConnector()?.raw || {}, 'archive')) ListItem() {
        Row() {
          ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('archive') }) }).layoutWeight(1)
          Toggle({ type: ToggleType.Switch, isOn: Wire.bool(this.selectedConnector()?.raw || {}, 'archive') })
            .selectedColor(Colors.positive)
            .onChange((value: boolean) => this.management.setConnectorSetting(this.model, this.selectedConnector() as ManagementRow, 'archive', value))
        }
      }
      if (this.selectedConnector() && !['ok', 'starting'].includes(Wire.text(this.selectedConnector()?.raw || {}, 'status')) && Wire.strings(this.selectedConnector()?.raw || {}, 'guide').length > 0) {
        ForEach(Wire.strings(this.selectedConnector()?.raw || {}, 'guide'), (line: string) => {
          ListItem() {
            Text(line)
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .padding(Tokens.inset)
          }
        }, (line: string) => line)
      }
      if (this.selectedConnector() && !this.connectorStarting(this.selectedConnector()?.raw || {}) && Wire.strings(this.selectedConnector()?.raw || {}, 'capabilities').includes('login')) {
        if (Wire.text(this.management.connectorPrompt, 'url')) ListItem() {
          Text(Wire.text(this.management.connectorPrompt, 'url'))
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontFeature(Tokens.tabularNumerals)
            .copyOption(CopyOptions.LocalDevice).padding(Tokens.inset)
        }
        if (Wire.text(this.management.connectorPrompt, 'user_code')) ListItem() {
          Text(Wire.text(this.management.connectorPrompt, 'user_code'))
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontFeature(Tokens.tabularNumerals)
            .copyOption(CopyOptions.LocalDevice).padding(Tokens.inset)
        }
        if (Wire.text(this.management.connectorPrompt, 'hint')) ListItem() {
          Text(Wire.text(this.management.connectorPrompt, 'hint'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .padding(Tokens.inset)
        }
        if (this.qrPayload(this.management.connectorPrompt)) ListItem() { QRCode(this.qrPayload(this.management.connectorPrompt)).width(Tokens.qr).height(Tokens.qr).margin(Tokens.page) }
        ForEach(this.connectorFieldsBindings, (binding: BoundRow<ManagementInput>) => {
          ListItem() { TextInput({ text: binding.value.value, placeholder: binding.value.label }).type(binding.value.secret ? InputType.Password : InputType.Normal)
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
            .constraintSize({ minHeight: Tokens.controlTouch })
            .onChange((value: string) => this.management.changeInput(this.management.connectorFields, binding.value.key, value)) }
            .id('connector.login.' + binding.value.key)
        }, (binding: BoundRow<ManagementInput>) => binding.key)
        if (Wire.text(this.management.connectorPrompt, 'error')) ListItem() {
          Text(Wire.text(this.management.connectorPrompt, 'error'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
        }
        if (!Wire.text(this.selectedConnector()?.raw || {}, 'account')) ListItem() {
          Button({ type: ButtonType.Circle }) { if (IconActions.busy(Object.keys(this.management.connectorPrompt).length === 0 ? 'sign_in' : Wire.text(this.management.connectorPrompt, 'kind') ? 'check_status' : 'continue')) LoadingProgress().width(Tokens.symbol).height(Tokens.symbol).color(Colors.link); else SymbolGlyph(IconActions.symbol(Object.keys(this.management.connectorPrompt).length === 0 ? 'sign_in' : Wire.text(this.management.connectorPrompt, 'kind') ? 'check_status' : 'continue')).fontSize(Tokens.symbolFont).fontColor([IconActions.color(Object.keys(this.management.connectorPrompt).length === 0 ? 'sign_in' : Wire.text(this.management.connectorPrompt, 'kind') ? 'check_status' : 'continue', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr(Object.keys(this.management.connectorPrompt).length === 0 ? 'sign_in' : Wire.text(this.management.connectorPrompt, 'kind') ? 'check_status' : 'continue')).bindTips(tr(Object.keys(this.management.connectorPrompt).length === 0 ? 'sign_in' : Wire.text(this.management.connectorPrompt, 'kind') ? 'check_status' : 'continue'))
            .enabled(!this.management.saving)
            .onClick(() => this.management.connectorLogin(this.model, this.selectedConnector() as ManagementRow, Object.keys(this.management.connectorPrompt).length === 0))
        }
        if (Wire.text(this.selectedConnector()?.raw || {}, 'account'))
          ListItem() { Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('sign_out')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('sign_out', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('sign_out')).bindTips(tr('sign_out')).onClick(() => this.confirmConnectorLogout()) }
      }
      if (this.isMailConnectorId(this.management.selectedId)) {
        this.mailConnectorSection()
      }
      if (this.isFeishuConnectorId(this.management.selectedId)) {
        this.feishuConnectorSection()
      }
      if (this.management.error) ListItem() {
        Text(trError(this.management.error))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
      }
      }
    }.width('100%').height('100%')
  }

  private isMailConnectorId(id: string): boolean {
    const norm = id.trim().toLowerCase();
    return norm === 'mail' || norm.startsWith('mail:');
  }

  private isFeishuConnectorId(id: string): boolean {
    return ['feishu', 'feishu_bot', 'feishu-bot', 'lark_bot', 'larksync'].includes(id.trim().toLowerCase());
  }

  private async loadMailSettings(owner: ClientModel, preserveError: boolean = false): Promise<void> {
    if (!owner.mailModuleAllowed()) return;
    const seq = ++this.mailSettingsSeq;
    const gen = owner.connectionGeneration(), scope = owner.scope(), manager = owner.profile.manager;
    const page = this.page, selectedId = this.management.selectedId;
    const fresh = (): boolean => this.mounted && this.active && this.page === page && this.model === owner &&
      owner.owns(gen, scope) && owner.profile.manager === manager && seq === this.mailSettingsSeq &&
      this.management.selectedId === selectedId;
    if (!preserveError) this.mailError = '';
    const errors: string[] = [];
    try {
      const accountsRaw = await owner.repo().call(mailAccountsPath(manager));
      if (!fresh()) return;
      this.mailAccounts = parseMailAccounts(accountsRaw);
    } catch (err) {
      if (!fresh()) return;
      errors.push(trError(err instanceof Error ? err.message : 'failed'));
    }
    try {
      const gRaw = await owner.repo().call(mailGoogleOAuthConfigPath(manager));
      if (!fresh()) return;
      this.googleOAuthConfig = parseMailOAuthConfig(gRaw);
    } catch (err) {
      if (!fresh()) return;
      errors.push(trError(err instanceof Error ? err.message : 'failed'));
    }
    try {
      const mRaw = await owner.repo().call(mailMicrosoftOAuthConfigPath(manager));
      if (!fresh()) return;
      this.msOAuthConfig = parseMailOAuthConfig(mRaw);
      if (this.msOAuthConfig.client_id) this.mailMsClientIdDraft = this.msOAuthConfig.client_id;
    } catch (err) {
      if (!fresh()) return;
      errors.push(trError(err instanceof Error ? err.message : 'failed'));
    }
    if (fresh() && errors.length > 0 && !preserveError) {
      this.mailError = errors[0];
    }
  }

  private async removeMailAccount(accountId: string): Promise<void> {
    if (!accountId || this.mailBusy) return;
    this.mailBusy = true; this.mailError = '';
    try {
      await this.model.repo().call(mailAccountPath(accountId, this.model.profile.manager), 'DELETE');
      Haptics.success();
      await this.loadMailSettings(this.model);
    } catch (err) {
      this.mailError = trError(err instanceof Error ? err.message : 'failed');
    } finally {
      this.mailBusy = false;
    }
  }

  private async submitMailPasswordAccount(): Promise<void> {
    if (!this.mailEmailDraft.trim() || !this.mailPasswordDraft || this.mailBusy) return;
    const provider: 'gmail' | 'feishu' | 'imap' =
      this.mailAddProvider === 'gmail' || this.mailAddProvider === 'feishu' ? this.mailAddProvider : 'imap';
    this.mailBusy = true; this.mailError = '';
    try {
      const body = buildAddPasswordMailAccountBody(provider, this.mailEmailDraft, this.mailPasswordDraft, this.mailImapDraft, 993, this.mailSmtpDraft, 465);
      await this.model.repo().call(mailAccountsPath(this.model.profile.manager), 'POST', body);
      this.mailAddOpen = false;
      this.mailEmailDraft = ''; this.mailPasswordDraft = '';
      Haptics.success();
      await this.loadMailSettings(this.model);
    } catch (err) {
      this.mailError = trError(err instanceof Error ? err.message : 'failed');
    } finally {
      this.mailBusy = false;
    }
  }

  private async saveMicrosoftOAuthClient(): Promise<void> {
    const cid = this.mailMsClientIdDraft.trim();
    if (!cid || this.mailBusy) return;
    this.mailBusy = true; this.mailError = '';
    try {
      await this.model.repo().call(mailMicrosoftOAuthConfigPath(this.model.profile.manager), 'PUT', Wire.payload(['client_id'], [cid]));
      Haptics.success();
      await this.loadMailSettings(this.model);
    } catch (err) {
      this.mailError = trError(err instanceof Error ? err.message : 'failed');
    } finally {
      this.mailBusy = false;
    }
  }

  private async startMailOAuth(kind: 'google' | 'microsoft'): Promise<void> {
    if (this.mailBusy) return;
    this.mailBusy = true; this.mailError = '';
    try {
      const path = kind === 'google'
        ? mailGoogleOAuthStartPath(this.model.profile.manager)
        : mailMicrosoftOAuthStartPath(this.model.profile.manager);
      const raw = await this.model.repo().call(path, 'POST', {});
      const started = parseMailOAuthStart(raw);
      this.mailOAuthAuthUrl = started.auth_url;
      this.mailOAuthState = started.state;
      Haptics.tap();
    } catch (err) {
      this.mailError = trError(err instanceof Error ? err.message : 'failed');
    } finally {
      this.mailBusy = false;
    }
  }

  private async finishMailOAuth(kind: 'google' | 'microsoft'): Promise<void> {
    if (this.mailBusy || !this.mailOAuthCallback.trim()) return;
    this.mailBusy = true; this.mailError = '';
    try {
      const cbParams = parseOAuthCallbackUrl(this.mailOAuthCallback.trim());
      const code = cbParams['code'] || this.mailOAuthCallback.trim();
      const state = cbParams['state'] || this.mailOAuthState;
      const path = kind === 'google'
        ? mailGoogleOAuthFinishPath(this.model.profile.manager)
        : mailMicrosoftOAuthFinishPath(this.model.profile.manager);
      await this.model.repo().call(path, 'POST', Wire.payload(['code', 'state'], [code, state]));
      this.mailAddOpen = false;
      this.mailOAuthAuthUrl = ''; this.mailOAuthCallback = ''; this.mailOAuthState = '';
      Haptics.success();
      await this.loadMailSettings(this.model);
    } catch (err) {
      this.mailError = trError(err instanceof Error ? err.message : 'failed');
    } finally {
      this.mailBusy = false;
    }
  }

  @Builder mailConnectorSection() {
    ListItem() {
      Column({ space: Tokens.spaceS }) {
        PersonaSectionLabel({ text: tr('mail_accounts_section'), trailing: String(this.mailAccounts.length) })
        ForEach(this.mailAccounts, (acc: MailAccountSummary) => {
          Row({ space: Tokens.spaceS }) {
            Column({ space: Tokens.spaceXxs }) {
              Text(acc.email || acc.name || acc.id)
                .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
              Text([acc.provider, acc.auth, acc.error].filter((v: string) => !!v).join(' · '))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(acc.error ? Colors.danger : Colors.secondary)
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            Button(tr('mail_remove_account')).attributeModifier(ButtonStyles.quiet)
              .fontColor(Colors.danger)
              .enabled(!this.mailBusy)
              .onClick(() => { void this.removeMailAccount(acc.id); })
              .id('mail.account.remove.' + acc.id)
          }.width('100%').padding(Tokens.spaceM).backgroundColor(Colors.sheetCard).borderRadius(Tokens.radiusCard)
            .id('mail.account.' + acc.id)
        }, (acc: MailAccountSummary) => acc.id)

        Button(tr('mail_add_account')).attributeModifier(ButtonStyles.secondary).width('100%')
          .onClick(() => {
            Haptics.tap();
            this.mailError = '';
            this.mailAddProvider = 'imap';
            this.mailAddOpen = true;
          })
          .id('mail.add_account')
        if (this.mailError) {
          Text(this.mailError)
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger).width('100%')
            .id('mail.accounts.error')
        }
      }
      .width('100%')
      .padding(Tokens.spaceM)
      .backgroundColor(Colors.surface)
      .borderRadius(PhoneStyle.cardRadius)
      .alignItems(HorizontalAlign.Start)
      .id('mail.accounts.section')
    }
  }

  @Builder mailAddSheetBuilder() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr('mail_add_account'),
        closeIdentity: 'mail.add.close',
        showDivider: true,
        onClose: () => { if (!this.mailBusy) this.mailAddOpen = false; }
      })
      Scroll() {
        Column({ space: Tokens.spaceM }) {
          Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) } }) {
            Button('IMAP').attributeModifier(this.mailAddProvider === 'imap' ? ButtonStyles.primary : ButtonStyles.secondary)
              .onClick(() => { this.mailAddProvider = 'imap'; })
              .id('mail.add.provider.imap')
            Button(tr('mail_sign_in_google')).attributeModifier(this.mailAddProvider === 'google_oauth' ? ButtonStyles.primary : ButtonStyles.secondary)
              .onClick(() => { this.mailAddProvider = 'google_oauth'; })
              .id('mail.add.provider.google_oauth')
            Button(tr('mail_sign_in_microsoft')).attributeModifier(this.mailAddProvider === 'microsoft_oauth' ? ButtonStyles.primary : ButtonStyles.secondary)
              .onClick(() => { this.mailAddProvider = 'microsoft_oauth'; })
              .id('mail.add.provider.microsoft_oauth')
          }.width('100%')

          if (this.mailAddProvider === 'google_oauth' || this.mailAddProvider === 'microsoft_oauth') {
            if (this.mailAddProvider === 'microsoft_oauth') {
              TextInput({ text: this.mailMsClientIdDraft, placeholder: tr('mail_microsoft_client_id') })
                .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink).backgroundColor(Colors.sheetCard).borderRadius(Tokens.radiusControl)
                .constraintSize({ minHeight: Tokens.controlTouch }).padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .onChange((v: string) => { this.mailMsClientIdDraft = v; })
                .id('mail.ms.client_id')
              Button(tr('mail_microsoft_save_client')).attributeModifier(ButtonStyles.secondary).width('100%')
                .enabled(!this.mailBusy && !!this.mailMsClientIdDraft.trim())
                .onClick(() => { void this.saveMicrosoftOAuthClient(); })
                .id('mail.ms.save_client')
            }
            Button(tr(this.mailAddProvider === 'google_oauth' ? 'mail_sign_in_google' : 'mail_sign_in_microsoft'))
              .attributeModifier(ButtonStyles.primary).width('100%')
              .enabled(!this.mailBusy)
              .onClick(() => { void this.startMailOAuth(this.mailAddProvider === 'google_oauth' ? 'google' : 'microsoft'); })
              .id('mail.oauth.start')
            if (this.mailOAuthAuthUrl) {
              Text(this.mailOAuthAuthUrl)
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.link).copyOption(CopyOptions.LocalDevice).width('100%')
                .id('mail.oauth.url')
            }
            TextInput({ text: this.mailOAuthCallback, placeholder: tr('mail_oauth_callback_hint') })
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.ink).backgroundColor(Colors.sheetCard).borderRadius(Tokens.radiusControl)
              .constraintSize({ minHeight: Tokens.controlTouch }).padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .onChange((v: string) => { this.mailOAuthCallback = v; })
              .id('mail.oauth.callback')
            Button(tr('mail_oauth_finish')).attributeModifier(ButtonStyles.secondary).width('100%')
              .enabled(!this.mailBusy && !!this.mailOAuthCallback.trim())
              .onClick(() => { void this.finishMailOAuth(this.mailAddProvider === 'google_oauth' ? 'google' : 'microsoft'); })
              .id('mail.oauth.finish')
          } else {
            TextInput({ text: this.mailEmailDraft, placeholder: tr('email') })
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.ink).backgroundColor(Colors.sheetCard).borderRadius(Tokens.radiusControl)
              .constraintSize({ minHeight: Tokens.controlTouch }).padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .onChange((v: string) => { this.mailEmailDraft = v; })
              .id('mail.add.email')
            TextInput({ text: this.mailPasswordDraft, placeholder: tr('password') })
              .type(InputType.Password)
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.ink).backgroundColor(Colors.sheetCard).borderRadius(Tokens.radiusControl)
              .constraintSize({ minHeight: Tokens.controlTouch }).padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .onChange((v: string) => { this.mailPasswordDraft = v; })
              .id('mail.add.password')
            TextInput({ text: this.mailImapDraft, placeholder: tr('mail_imap_host') })
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.ink).backgroundColor(Colors.sheetCard).borderRadius(Tokens.radiusControl)
              .constraintSize({ minHeight: Tokens.controlTouch }).padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .onChange((v: string) => { this.mailImapDraft = v; })
              .id('mail.add.imap')
            TextInput({ text: this.mailSmtpDraft, placeholder: tr('mail_smtp_host') })
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.ink).backgroundColor(Colors.sheetCard).borderRadius(Tokens.radiusControl)
              .constraintSize({ minHeight: Tokens.controlTouch }).padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .onChange((v: string) => { this.mailSmtpDraft = v; })
              .id('mail.add.smtp')
            Button(tr('save')).attributeModifier(ButtonStyles.primary).width('100%')
              .enabled(!this.mailBusy && !!this.mailEmailDraft.trim() && !!this.mailPasswordDraft)
              .onClick(() => { void this.submitMailPasswordAccount(); })
              .id('mail.add.submit')
          }

          if (this.mailError) {
            Text(this.mailError)
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.danger).width('100%')
              .id('mail.add.error')
          }
        }.width('100%').padding(Tokens.spaceL).alignItems(HorizontalAlign.Start)
      }.layoutWeight(1).width('100%')
    }.width('100%').height('100%').backgroundColor(Colors.sheetBackground)
  }

  private async loadFeishuConnectorSettings(owner: ClientModel, preserveError: boolean = false): Promise<void> {
    if (!owner.larkModuleAllowed()) return;
    const seq = ++this.feishuSettingsSeq;
    const gen = owner.connectionGeneration(), scope = owner.scope(), manager = owner.profile.manager;
    const page = this.page, selectedId = this.management.selectedId;
    const fresh = (): boolean => this.mounted && this.active && this.page === page && this.model === owner &&
      owner.owns(gen, scope) && owner.profile.manager === manager && seq === this.feishuSettingsSeq &&
      this.management.selectedId === selectedId;
    if (!preserveError) this.feishuError = '';
    const errors: string[] = [];
    try {
      const accessRaw = await owner.repo().call(feishuGroupAccessPath(manager));
      if (!fresh()) return;
      this.feishuAccess = parseFeishuGroupAccess(accessRaw);
    } catch (err) {
      if (!fresh()) return;
      errors.push(trError(err instanceof Error ? err.message : 'failed'));
    }
    try {
      const syncRaw = await owner.repo().call(feishuSyncPath(manager));
      if (!fresh()) return;
      this.feishuSync = parseFeishuSyncView(syncRaw);
    } catch (err) {
      if (!fresh()) return;
      errors.push(trError(err instanceof Error ? err.message : 'failed'));
    }
    if (fresh() && errors.length > 0 && !preserveError) {
      this.feishuError = errors[0];
    }
  }

  private async setFeishuAccessMode(mode: FeishuGroupAccessMode): Promise<void> {
    const current = this.feishuAccess;
    const owner = this.model;
    if (!current || this.feishuBusy) return;
    const gen = owner.connectionGeneration(), scope = owner.scope(), page = this.page;
    const fresh = (): boolean => this.mounted && this.active && this.page === page && this.model === owner && owner.owns(gen, scope);
    this.feishuBusy = true; this.feishuError = '';
    try {
      const nextPolicy: FeishuGroupAccessPolicy = {
        mode,
        allowed_users: current.policy.allowed_users,
        allowed_chats: current.policy.allowed_chats,
        blocked_users: current.policy.blocked_users,
        blocked_chats: current.policy.blocked_chats,
        guest_tools: current.policy.guest_tools,
        per_chat_hourly: current.policy.per_chat_hourly
      };
      const raw = await owner.repo().call(
        feishuGroupAccessPath(owner.profile.manager),
        'PUT',
        buildFeishuGroupAccessPutBody(current.revision, nextPolicy)
      );
      if (!fresh()) return;
      this.feishuAccess = parseFeishuGroupAccess(raw);
      Haptics.success();
    } catch (err) {
      if (!fresh()) return;
      const failure = err as HttpFailure;
      this.feishuError = trError(err instanceof Error ? err.message : 'failed');
      if (failure instanceof HttpFailure && failure.status === 409) {
        await this.loadFeishuConnectorSettings(owner, true);
      }
    } finally {
      this.feishuBusy = false;
    }
  }

  private async runFeishuSyncBinding(bindingKey: string): Promise<void> {
    const key = bindingKey.trim();
    const owner = this.model;
    if (!key || this.feishuSyncRunningKey) return;
    const gen = owner.connectionGeneration(), scope = owner.scope(), page = this.page;
    const fresh = (): boolean => this.mounted && this.active && this.page === page && this.model === owner && owner.owns(gen, scope);
    this.feishuSyncRunningKey = key; this.feishuError = '';
    try {
      const raw = await owner.repo().call(feishuSyncBindingRunPath(key, owner.profile.manager), 'POST', {});
      if (!fresh()) return;
      this.feishuSync = parseFeishuSyncView(raw);
      Haptics.success();
    } catch (err) {
      if (!fresh()) return;
      this.feishuError = trError(err instanceof Error ? err.message : 'failed');
    } finally {
      this.feishuSyncRunningKey = '';
    }
  }

  private async readFeishuDoc(): Promise<void> {
    const url = this.feishuDocUrlDraft.trim();
    if (!url || this.feishuBusy) return;
    this.feishuBusy = true; this.feishuError = ''; this.feishuDocRestricted = false;
    try {
      const raw = await this.model.repo().call(feishuDocReadPath(url, 'markdown', this.model.profile.manager));
      this.feishuDocTitle = Wire.text(raw, 'title', url);
      this.feishuDocBody = Wire.text(raw, 'markdown') || extractFeishuDocPlainText(raw['blocks']);
      Haptics.success();
    } catch (err) {
      const failure = err as HttpFailure;
      if (failure instanceof HttpFailure && (failure.status === 422 || failure.code === 'DOCUMENT_EXPORT_FORBIDDEN')) {
        try {
          const jsonRaw = await this.model.repo().call(feishuDocReadPath(url, 'json', this.model.profile.manager));
          this.feishuDocTitle = Wire.text(jsonRaw, 'title', url);
          this.feishuDocBody = extractFeishuDocPlainText(jsonRaw['blocks'] || jsonRaw);
          this.feishuDocRestricted = true;
          Haptics.tap();
          return;
        } catch (fallbackErr) {
          this.feishuError = trError(fallbackErr instanceof Error ? fallbackErr.message : 'failed');
          return;
        }
      }
      this.feishuError = trError(err instanceof Error ? err.message : 'failed');
    } finally {
      this.feishuBusy = false;
    }
  }

  @Builder feishuConnectorSection() {
    ListItem() {
      Column({ space: Tokens.spaceM }) {
        if (this.feishuAccess) {
          Column({ space: Tokens.spaceS }) {
            PersonaSectionLabel({ text: tr('feishu_group_access_title') })
            Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) } }) {
              Button(tr('feishu_group_mode_owner_only'))
                .attributeModifier(this.feishuAccess.policy.mode === 'owner_only' ? ButtonStyles.primary : ButtonStyles.secondary)
                .enabled(!this.feishuBusy)
                .onClick(() => { void this.setFeishuAccessMode('owner_only'); })
                .id('feishu.access.owner_only')
              Button(tr('feishu_group_mode_allowlist'))
                .attributeModifier(this.feishuAccess.policy.mode === 'allowlist' ? ButtonStyles.primary : ButtonStyles.secondary)
                .enabled(!this.feishuBusy)
                .onClick(() => { void this.setFeishuAccessMode('allowlist'); })
                .id('feishu.access.allowlist')
              Button(tr('feishu_group_mode_everyone'))
                .attributeModifier(this.feishuAccess.policy.mode === 'everyone_in_allowed_chats' ? ButtonStyles.primary : ButtonStyles.secondary)
                .enabled(!this.feishuBusy)
                .onClick(() => { void this.setFeishuAccessMode('everyone_in_allowed_chats'); })
                .id('feishu.access.everyone')
            }.width('100%')
          }.width('100%').alignItems(HorizontalAlign.Start)
        }

        Column({ space: Tokens.spaceS }) {
          PersonaSectionLabel({
            text: tr('feishu_sync_title'),
            trailing: this.feishuSync ? formatFeishuSyncScheduleHour(this.feishuSync.schedule_hour) : ''
          })
          if (this.feishuSync && this.feishuSync.bindings.length > 0) {
            ForEach(this.feishuSync.bindings, (binding: FeishuSyncBinding) => {
              Row({ space: Tokens.spaceS }) {
                Column({ space: Tokens.spaceXxs }) {
                  Text(binding.label || binding.key)
                    .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.ink)
                  Text([binding.tier, binding.health, binding.error].filter((v: string) => !!v).join(' · '))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(binding.error ? Colors.danger : Colors.secondary)
                }.layoutWeight(1).alignItems(HorizontalAlign.Start)
                Button(tr('feishu_sync_now')).attributeModifier(ButtonStyles.secondary)
                  .enabled(this.feishuSync?.available === true && !binding.running && !this.feishuSyncRunningKey)
                  .onClick(() => { void this.runFeishuSyncBinding(binding.key); })
                  .id('feishu.sync.binding.run.' + binding.key)
              }
              .width('100%')
              .padding(Tokens.spaceM)
              .backgroundColor(Colors.sheetCard)
              .borderRadius(Tokens.radiusCard)
              .id('feishu.sync.binding.' + binding.key)
            }, (binding: FeishuSyncBinding) => binding.key + ':' + binding.label + ':' + binding.health + ':' + (binding.running ? '1' : '0') + ':' + binding.error + ':' + binding.tier)
          }
          Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) } }) {
            Button(tr('feishu_doc_open')).attributeModifier(ButtonStyles.secondary)
              .onClick(() => { Haptics.tap(); this.feishuError = ''; this.feishuDocReaderOpen = true; })
              .id('feishu.doc_reader.open')
          }.width('100%')
        }.width('100%').alignItems(HorizontalAlign.Start)

        if (this.feishuError) {
          Text(this.feishuError)
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger).width('100%')
        }
      }
      .width('100%')
      .padding(Tokens.spaceM)
      .backgroundColor(Colors.surface)
      .borderRadius(PhoneStyle.cardRadius)
      .alignItems(HorizontalAlign.Start)
      .id('feishu.connector.section')
    }
  }

  @Builder feishuDocReaderSheetBuilder() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: this.feishuDocTitle || tr('feishu_doc_reader_title'),
        closeIdentity: 'feishu.doc_reader.close',
        showDivider: true,
        onClose: () => { if (!this.feishuBusy) this.feishuDocReaderOpen = false; }
      })
      Column({ space: Tokens.spaceM }) {
        Row({ space: Tokens.spaceS }) {
          TextInput({ text: this.feishuDocUrlDraft, placeholder: 'https://feishu.cn/docx/...' })
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontColor(Colors.ink).backgroundColor(Colors.sheetCard).borderRadius(Tokens.radiusControl)
            .constraintSize({ minHeight: Tokens.controlTouch }).layoutWeight(1)
            .onChange((v: string) => { this.feishuDocUrlDraft = v; })
            .id('feishu.doc_reader.url')
          Button(tr('open')).attributeModifier(ButtonStyles.primary)
            .enabled(!this.feishuBusy && isFeishuDocUrl(this.feishuDocUrlDraft))
            .onClick(() => { void this.readFeishuDoc(); })
            .id('feishu.doc_reader.fetch')
        }.width('100%')

        if (this.feishuDocRestricted) {
          Text(tr('feishu_doc_export_restricted'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.working).width('100%')
            .id('feishu.doc_reader.restricted')
        }
        if (this.feishuError) {
          Text(this.feishuError)
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.danger).width('100%')
        }
        if (this.feishuDocBody) {
          Scroll() {
            Text(this.feishuDocBody)
              .fontSize(Tokens.typeSize('bodyReading', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyReading')).maxFontScale(Tokens.typeMaxScale('bodyReading'))
              .fontColor(Colors.ink).copyOption(CopyOptions.LocalDevice).width('100%')
              .id('feishu.doc_reader.body')
          }.layoutWeight(1).width('100%')
        }
      }.width('100%').layoutWeight(1).padding(Tokens.spaceL).alignItems(HorizontalAlign.Start)
    }.width('100%').height('100%').backgroundColor(Colors.sheetBackground)
  }

  @Builder extensionConnectorPage(page: string) {
    List() {
      if (page === 'extensions' && Wire.bool(this.management.data, 'markets')) ListItem() {
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('extension_market')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('extension_market', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('extension_market')).bindTips(tr('extension_market')).onClick(() => this.openCatalog())
      }
      this.extensionOperationPanel()
      ForEach(this.managementRowBindings, (binding: BoundRow<ManagementRow>) => {
        if (page !== 'connectors' || this.connectorAllowed(binding.value.id)) ListItem() {
          Column() {
            Row() {
              Button({ type: ButtonType.Normal }) {
                Row({ space: Tokens.gap }) {
                  Column({ space: 2 }) {
                    ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: binding.value.title,
                      secondaryText: [
                        Wire.text(binding.value.raw, 'error', binding.value.detail || Wire.text(binding.value.raw, 'via', Wire.text(binding.value.raw, 'status'))),
                        page === 'extensions' && extractCodeIntelContributionsFromExtension(binding.value.raw).length > 0 ? tr('code_intel_badge') : ''
                      ].filter((v: string) => !!v).join(' · ') }) })
                    if (page === 'extensions' && this.rowClientSupport(binding.value.raw).hasContent) {
                      this.extensionClientSupportView(this.rowClientSupport(binding.value.raw), 'extensions.item.' + binding.value.id, true)
                    }
                  }.layoutWeight(1).alignItems(HorizontalAlign.Start)
                  SymbolGlyph(Symbols.expand).fontSize(Tokens.symbolFont).fontColor([Colors.secondary])
                }.width('100%').constraintSize({ minHeight: Tokens.touch })
              }.buttonStyle(ButtonStyleMode.TEXTUAL).backgroundColor(Color.Transparent).layoutWeight(1)
                .onClick(() => this.openDetail(page === 'extensions' ? 'extension_detail' : 'connector_detail', binding.value))
              Toggle({ type: ToggleType.Switch, isOn: this.rowEnabled(binding.value) })
                .selectedColor(Colors.positive)
                .onChange((value: boolean) => page === 'extensions' ? this.handleExtensionToggle(binding.value, value) : this.management.setConnectorSetting(this.model, binding.value, 'enabled', value))
                .accessibilityText(binding.value.title)
            }

          }
        }.id(page + '.' + binding.value.id)
      }, (binding: BoundRow<ManagementRow>) => binding.key)
      if (!this.management.rows.length && !this.management.loading) ListItem() {
        PersonaEmptyState({
          symbol: page === 'extensions' ? Symbols.apps : $r('sys.symbol.link'),
          title: tr('craft_empty_settings_list_title'),
          message: tr('craft_empty_settings_list_hint'),
          actionLabel: tr('refresh'),
          compact: true,
          identity: 'settings.' + page + '.empty',
          onAction: () => { void this.management.load(page, this.model); }
        })
      }
      if (this.management.error) ListItem() {
        Text(trError(this.management.error))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
      }
    }.width('100%').height('100%')
  }

  @Builder channelDetailPage() {
    List() {
      if (!this.channelAllowed(this.management.selectedId)) {
        ListItem() {
          Text(tr('read_only'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor($r('sys.color.font_secondary')).padding(Tokens.inset)
        }
      } else if (Object.keys(this.management.channelDetail).length > 0) {
        if (this.management.channelConflict) ListItem() {
          Column() {
            this.settingsConflictBanner(
              'channel.config.conflict',
              this.management.saving,
              () => { void this.management.reloadChannelAfterConflict(this.model); },
              () => { void this.management.overwriteChannelAfterConflict(this.model); }
            )
          }
          .padding(Tokens.inset)
        }
        ListItem() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: Wire.text(this.management.channelData(), 'name', this.management.selectedId),
          secondaryText: Wire.text(this.management.channelData(), 'state') }) }) }
        if (Wire.bool(this.management.channelData(), 'read_only')) ListItem() {
          Text(tr('read_only'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .padding(Tokens.inset)
        }
        if (!Wire.bool(this.management.channelData(), 'read_only')) {
          ListItem() {
            Row() {
              ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('enabled') }) }).layoutWeight(1)
              Toggle({ type: ToggleType.Switch, isOn: Wire.bool(this.management.channelData(), 'enabled') })
                .selectedColor(Colors.positive)
                .onChange((value: boolean) => this.management.setChannelEnabled(this.model, this.selectedChannel() as ManagementRow, value))
            }
          }
          if (Wire.text(Wire.object(this.management.channelData(), 'target'), 'kind')) ListItem() {
            Select(this.selectOptions(['main', 'new', 'conversation'].map((kind: string) => this.channelTargetLabel(kind)))).attributeModifier(SelectStyles.inline)
              .selected(this.channelTargetIndex()).value(this.channelTargetLabel(this.channelTargetDraft || Wire.text(Wire.object(this.management.channelData(), 'target'), 'kind', 'main')))
              .enabled(!this.management.saving)
              .onSelect((index: number) => this.selectChannelTarget(index))
          }
          if ((this.channelTargetDraft === 'conversation' || Wire.text(Wire.object(this.management.channelData(), 'target'), 'kind') === 'conversation') && this.model.conversations.length > 0) ListItem() {
            Select(this.selectOptions(this.model.conversations.map((row: ResourceRow) => row.title))).attributeModifier(SelectStyles.inline)
              .selected(this.channelTargetDraft ? -1 : this.channelConversationIndex()).value(this.channelTargetDraft ? tr('conversation') : this.model.conversations[this.channelConversationIndex()]?.title || '')
              .enabled(!this.management.saving)
              .onSelect((index: number) => this.selectChannelConversation(index))
          }
          ForEach(this.channelFeatureBindings, (binding: BoundRow<Record<string, Object>>) => {
            ListItem() {
              Row() {
                ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: Wire.text(binding.value, 'title', Wire.text(binding.value, 'id')) }) }).layoutWeight(1)
                Toggle({ type: ToggleType.Switch, isOn: Wire.bool(binding.value, 'on') })
                  .selectedColor(Colors.positive)
                  .onChange((value: boolean) => this.management.setChannelFeature(this.model, this.management.selectedId, Wire.text(binding.value, 'id'), value))
                  .accessibilityText(Wire.text(binding.value, 'title', Wire.text(binding.value, 'id')))
              }
            }.id('channel.feature.' + Wire.text(binding.value, 'id'))
          }, (binding: BoundRow<Record<string, Object>>) => binding.key)
        }
        if (Wire.text(this.management.channelData(), 'bind', 'none') !== 'none' && !Wire.bool(this.management.channelData(), 'read_only')) {
          if (this.channelBound())
            ListItem() { Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('unbind')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('unbind', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('unbind')).bindTips(tr('unbind')).onClick(() => this.confirmChannelUnbind()) }
          else if (Object.keys(this.management.channelPrompt).length === 0)
            ListItem() { Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('sign_in')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('sign_in', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('sign_in')).bindTips(tr('sign_in')).onClick(() => this.management.channelBind(this.model, this.management.selectedId, true)) }
          if (Wire.text(this.management.channelPrompt, 'url')) ListItem() {
            Text(Wire.text(this.management.channelPrompt, 'url'))
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontFeature(Tokens.tabularNumerals)
              .copyOption(CopyOptions.LocalDevice).padding(Tokens.inset)
          }
          if (Wire.text(this.management.channelPrompt, 'user_code')) ListItem() {
            Text(Wire.text(this.management.channelPrompt, 'user_code'))
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontFeature(Tokens.tabularNumerals)
              .copyOption(CopyOptions.LocalDevice).padding(Tokens.inset)
          }
          if (Wire.text(this.management.channelPrompt, 'hint')) ListItem() {
            Text(Wire.text(this.management.channelPrompt, 'hint'))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .padding(Tokens.inset)
          }
          if (this.qrPayload(this.management.channelPrompt)) ListItem() { QRCode(this.qrPayload(this.management.channelPrompt)).width(Tokens.qr).height(Tokens.qr).margin(Tokens.page) }
          ForEach(this.channelFieldsBindings, (binding: BoundRow<ManagementInput>) => {
            ListItem() { TextInput({ text: binding.value.value, placeholder: binding.value.label }).type(binding.value.secret ? InputType.Password : InputType.Normal)
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
              .constraintSize({ minHeight: Tokens.controlTouch })
              .onChange((value: string) => this.management.changeInput(this.management.channelFields, binding.value.key, value)) }
              .id('channel.bind.' + binding.value.key)
          }, (binding: BoundRow<ManagementInput>) => binding.key)
          if (Wire.text(this.management.channelPrompt, 'error')) ListItem() {
            Text(Wire.text(this.management.channelPrompt, 'error'))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
          }
          if (Object.keys(this.management.channelPrompt).length > 0) ListItem() {
            Button({ type: ButtonType.Circle }) { if (IconActions.busy(Wire.text(this.management.channelPrompt, 'kind') ? 'check_status' : 'continue')) LoadingProgress().width(Tokens.symbol).height(Tokens.symbol).color(Colors.link); else SymbolGlyph(IconActions.symbol(Wire.text(this.management.channelPrompt, 'kind') ? 'check_status' : 'continue')).fontSize(Tokens.symbolFont).fontColor([IconActions.color(Wire.text(this.management.channelPrompt, 'kind') ? 'check_status' : 'continue', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr(Wire.text(this.management.channelPrompt, 'kind') ? 'check_status' : 'continue')).bindTips(tr(Wire.text(this.management.channelPrompt, 'kind') ? 'check_status' : 'continue'))
              .enabled(!this.management.saving).onClick(() => this.management.channelBind(this.model, this.management.selectedId, false))
          }
        }
        if (Wire.text(this.management.channelData(), 'state') === 'connected' && !Wire.bool(this.management.channelData(), 'read_only'))
          ListItem() { Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('test')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('test', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('test')).bindTips(tr('test')).onClick(() => this.management.channelTest(this.model, this.management.selectedId)) }
        if (this.channelWaitingText()) ListItem() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('waiting'),
          secondaryText: this.channelWaitingText() }) }) }
      }
      if (this.management.error) ListItem() {
        Text(trError(this.management.error))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
      }
    }.width('100%').height('100%')
  }

  @Builder channelsPage() {
    List() {
      ForEach(this.managementRowBindings, (binding: BoundRow<ManagementRow>) => {
        if (this.channelAllowed(binding.value.id)) ListItem() {
          Column() {
            Row() {
              Button({ type: ButtonType.Normal }) {
                Row({ space: Tokens.gap }) {
                  ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: binding.value.title,
                    secondaryText: Wire.text(binding.value.raw, 'status', binding.value.detail) }) }).layoutWeight(1)
                  SymbolGlyph(Symbols.expand).fontSize(Tokens.symbolFont).fontColor([Colors.secondary])
                }.width('100%').constraintSize({ minHeight: Tokens.touch })
              }.buttonStyle(ButtonStyleMode.TEXTUAL).backgroundColor(Color.Transparent).layoutWeight(1)
                .enabled(Wire.bool(binding.value.raw, 'installed', true)).onClick(() => this.openDetail('channel_detail', binding.value))
              Toggle({ type: ToggleType.Switch, isOn: this.rowEnabled(binding.value) })
                .selectedColor(Colors.positive)
                .enabled(Wire.bool(binding.value.raw, 'installed', true) && !Wire.bool(binding.value.raw, 'read_only'))
                .onChange((value: boolean) => this.management.setChannelEnabled(this.model, binding.value, value)).accessibilityText(binding.value.title)
            }

          }
        }.id('channel.' + binding.value.id)
      }, (binding: BoundRow<ManagementRow>) => binding.key)
      if (!this.management.rows.length && !this.management.loading) ListItem() {
        PersonaEmptyState({
          symbol: $r('sys.symbol.ellipsis_bubble'),
          title: tr('craft_empty_settings_list_title'),
          message: tr('craft_empty_settings_list_hint'),
          actionLabel: tr('refresh'),
          compact: true,
          identity: 'settings.channels.empty',
          onAction: () => { void this.management.load('channels', this.model); }
        })
      }
      if (this.management.error) ListItem() {
        Text(trError(this.management.error))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
      }
    }.width('100%').height('100%')
  }

  @Builder ledgerPage() {
    List() {
      ForEach(this.managementRowBindings, (binding: BoundRow<ManagementRow>) => {
        ListItem() {
          Column() {
            ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: binding.value.title,
              secondaryText: binding.value.detail || Wire.text(binding.value.raw, 'action') }) })
            Text(Wire.text(binding.value.raw, 'text'))
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .copyOption(CopyOptions.LocalDevice).width('100%')
            Text(Wire.text(binding.value.raw, 'at'))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontFeature(Tokens.tabularNumerals)
              .width('100%')
            Text(Wire.text(Wire.object(binding.value.raw, 'origin'), 'session_id'))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontFeature(Tokens.tabularNumerals)
              .width('100%')
          }.padding(Tokens.inset).width('100%').alignItems(HorizontalAlign.Start)
        }.id('sent.' + binding.value.id)
      }, (binding: BoundRow<ManagementRow>) => binding.key)
      if (!this.management.rows.length && !this.management.loading) ListItem() {
        PersonaEmptyState({
          symbol: Symbols.document,
          title: tr('craft_empty_settings_ledger_title'),
          message: tr('craft_empty_settings_ledger_hint'),
          actionLabel: tr('refresh'),
          compact: true,
          identity: 'settings.ledger.empty',
          onAction: () => { void this.management.load('ledger', this.model); }
        })
      }
      if (Wire.identifier(this.management.data, 'next')) ListItem() { Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('load_more')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('load_more', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('load_more')).bindTips(tr('load_more')).enabled(!this.management.loading).onClick(() => this.management.loadMoreLedger(this.model)) }
      if (this.management.error) ListItem() {
        Text(trError(this.management.error))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
      }
    }.width('100%').height('100%')
  }

  private appearanceSelector(kind: string, revision: number): (index: number) => void {
    const owner = this.model, workspace = this.agentWorkspace, scope = owner.scope(), generation = owner.connectionGeneration();
    return (index: number): void => {
      if (kind === 'language') this.applyLanguage(index, owner, revision, scope, generation);
      else if (kind === 'color') this.applyColorMode(index, owner, revision, scope, generation);
      else if (kind === 'style') this.applyStyle(index, owner, revision, scope, generation);
      else if (kind === 'phoneNavigation' && this.appearanceCurrent(owner,revision,scope,generation)) this.look.setPhoneNavigation(index === 1 ? 'merged' : 'separate');
      else if (kind === 'density') this.applyDensity(index, owner, revision, scope, generation);
      else if (kind === 'group') this.applyAgentGrouping(index, owner, workspace, revision, scope, generation);
    };
  }
  private appearanceAvatarAction(revision: number, accent: boolean): (key: string) => void {
    const owner = this.model, scope = owner.scope(), generation = owner.connectionGeneration();
    return (key: string): void => { if (this.appearanceCurrent(owner, revision, scope, generation)) { if (accent) this.look.setAccent(key); else this.look.setAvatar(key); } };
  }
  private appearanceRefreshAction(revision: number): () => void {
    const owner = this.model, scope = owner.scope(), generation = owner.connectionGeneration();
    return (): void => { if (this.appearanceCurrent(owner, revision, scope, generation)) this.loadLook(); };
  }
  @Builder phoneLookPage() {
    if (this.phoneAppearanceRoute === 'phone_look_conversation_layout') {
      ConversationLayoutSettings({ model: this.model, formFactor: this.placementFormFactor, active: this.active })
    } else if (this.phoneAppearanceRoute === 'phone_look_avatar') {
      List() {
        DeviceLookPicker({model:this.look,showAccent:false,active:this.appearanceCurrent(this.model,this.appearanceRevision,this.model.scope(),this.model.connectionGeneration()),
          onAvatarSelected:this.appearanceAvatarAction(this.appearanceRevision,false),onRefresh:this.appearanceRefreshAction(this.appearanceRevision)})
      }.width('100%').height('100%').backgroundColor(Colors.sheetBackground)
    } else {
      ForEach([this.appearanceRevision], (revision: number) => {
        PhoneAppearanceSettings({model:this.model,look:this.look,route:this.phoneAppearanceRoute,
          active:this.appearanceCurrent(this.model,revision,this.model.scope(),this.model.connectionGeneration()),
          onOpen:(key:string) => this.onOpen(key)})
      }, (revision:number) => String(revision))
    }
  }
  @Builder appearanceGeneral() {
    ForEach([this.appearanceRevision], (revision: number) => {
      DeviceLookPicker({ model: this.look, active: this.appearanceCurrent(this.model, revision, this.model.scope(), this.model.connectionGeneration()),
        onAvatarSelected: this.appearanceAvatarAction(revision, false),
        onAccentSelected: this.appearanceAvatarAction(revision, true),
        onRefresh: this.appearanceRefreshAction(revision) })
    }, (revision: number) => String(revision))
    ListItem() { PhoneSectionTitle({ text: tr('phone_look_section') }) }
    ListItem() {
      Column() {
        Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.gap) } }) {
          Text(tr('language'))
            .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontColor(Colors.ink).flexShrink(0).constraintSize({ maxWidth: '100%' })
          Select([{ value: tr('system') }, { value: 'English' }, { value: '简体中文' }, { value: '日本語' }]).attributeModifier(SelectStyles.inline)
            .selected(['default', 'en-US', 'zh-CN', 'ja-JP'].indexOf(this.model.language))
            .value(this.model.language === 'default' ? tr('system') : this.model.language === 'en-US' ? 'English' : this.model.language === 'zh-CN' ? '简体中文' : '日本語')
            .flexShrink(0).constraintSize({ maxWidth: '100%' }).enabled(!this.model.languageChanging && this.appearanceCurrent(this.model, this.appearanceRevision, this.model.scope(), this.model.connectionGeneration()))
            .onSelect(this.appearanceSelector('language', this.appearanceRevision)).id('appearance.language')
        }.constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.page, right: Tokens.page, top: Tokens.fine, bottom: Tokens.fine }).width('100%')
        Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
        Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.gap) } }) {
          Text(tr('color_mode'))
            .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontColor(Colors.ink).flexShrink(0).constraintSize({ maxWidth: '100%' })
          Select([{ value: tr('system') }, { value: tr('light') }, { value: tr('dark') }]).attributeModifier(SelectStyles.inline).selected(this.model.appearance)
            .value(tr(['system', 'light', 'dark'][this.model.appearance] || 'system'))
            .flexShrink(0).constraintSize({ maxWidth: '100%' }).enabled(this.appearanceCurrent(this.model, this.appearanceRevision, this.model.scope(), this.model.connectionGeneration()))
            .onSelect(this.appearanceSelector('color', this.appearanceRevision)).id('appearance.color-mode')
        }.constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.page, right: Tokens.page, top: Tokens.fine, bottom: Tokens.fine }).width('100%')
        Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
        Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.gap) } }) {
          Text(tr('style'))
            .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontColor(Colors.ink).flexShrink(0).constraintSize({ maxWidth: '100%' })
          Select([{ value: tr('app_style_system') }, { value: tr('app_style_glass') }, { value: tr('app_style_brief') }, { value: tr('app_style_board') }]).attributeModifier(SelectStyles.inline)
            .selected(['system', 'glass', 'brief', 'board'].indexOf(this.model.style) < 0 ? 0 : ['system', 'glass', 'brief', 'board'].indexOf(this.model.style))
            .value(tr(['system', 'glass', 'brief', 'board'].includes(this.model.style) ? 'app_style_' + this.model.style : 'app_style_system'))
            .flexShrink(0).constraintSize({ maxWidth: '100%' }).enabled(this.appearanceCurrent(this.model, this.appearanceRevision, this.model.scope(), this.model.connectionGeneration()))
            .onSelect(this.appearanceSelector('style', this.appearanceRevision)).id('appearance.style')
        }.constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.page, right: Tokens.page, top: Tokens.fine, bottom: Tokens.fine }).width('100%')
        Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
        Row({space:12}) {
          Text(tr('flow_navigation'))
            .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontColor(Colors.ink).layoutWeight(1)
          Select([{value:tr('flow_separate')},{value:tr('flow_merged')}]).attributeModifier(SelectStyles.inline)
            .selected(this.look.phoneNavigation === 'merged' ? 1 : 0).value(tr(this.look.phoneNavigation === 'merged' ? 'flow_merged' : 'flow_separate'))
            .enabled(this.look.ready && this.appearanceCurrent(this.model,this.appearanceRevision,this.model.scope(),this.model.connectionGeneration()))
            .onSelect(this.appearanceSelector('phoneNavigation',this.appearanceRevision)).id('appearance.phone-navigation')
        }.width('100%').constraintSize({minHeight:Tokens.touch}).padding({left:Tokens.page,right:Tokens.page})
        Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
        Button({ type: ButtonType.Normal }) {
          Row({ space: Tokens.gap }) {
            Column({ space: Tokens.fine }) {
              Text(tr('navigation_order_title'))
                .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontColor(Colors.ink).width('100%')
              Text(tr('navigation_order_footer'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor(Colors.secondary).width('100%')
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
          }.width('100%').constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.page, right: Tokens.page, top: Tokens.fine, bottom: Tokens.fine })
        }.buttonStyle(ButtonStyleMode.TEXTUAL).backgroundColor(Color.Transparent)
          .onClick(() => { Haptics.selection(); this.onOpen('navigation_order'); }).id('appearance.navigation-order')
        Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
        PhoneSettingsRow({
          label: tr('phone_look_conversation_layout'),
          symbol: Symbols.spaces,
          tint: Colors.teal,
          last: true,
          identity: 'settings.appearance.conversation-layout',
          action: () => {
            if (this.appearanceCurrent(this.model, this.appearanceRevision, this.model.scope(), this.model.connectionGeneration())) {
              this.onOpen('phone_look_conversation_layout');
            }
          }
        }).accessibilityRole(AccessibilityRoleType.BUTTON)
      }
      .width('100%')
      .clip(true)
      .backgroundColor(Colors.surface)
      .borderRadius(PhoneStyle.cardRadius)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
      .shadow(PhoneStyle.cardElevation(this.env.dark))
    }
  }
  @Builder agentsDisplayToggle(titleKey: string, hintKey: string, isOn: boolean, saving: boolean, isHerdr: boolean, onChange: (v: boolean) => void) {
    Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
    Row({ space: Tokens.inset }) {
      Column({ space: Tokens.fine }) {
        Text(tr(titleKey))
          .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontColor(Colors.ink).width('100%')
        Text(tr(hintKey))
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
          .fontColor(Colors.secondary).width('100%')
      }.layoutWeight(1).alignItems(HorizontalAlign.Start)
      if (isHerdr) { Toggle({ type: ToggleType.Switch, isOn }).selectedColor(Colors.positive).enabled(!saving && this.model.connected && !this.model.demo).onChange((v: boolean) => { if (v !== isOn) { Haptics.selection(); onChange(v); } }).accessibilityText(tr(titleKey)).id('appearance.use-herdr-tab-name') }
      else { Toggle({ type: ToggleType.Switch, isOn }).selectedColor(Colors.positive).enabled(!saving && this.model.connected && !this.model.demo).onChange((v: boolean) => { if (v !== isOn) { Haptics.selection(); onChange(v); } }).accessibilityText(tr(titleKey)).id('appearance.hide-agent-introduced-unread') }
    }.width('100%').constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.page, right: Tokens.page, top: Tokens.inset, bottom: Tokens.inset })
  }

  @Builder appearancePage() {
    List() {
      if (!this.agentLayoutOnly) this.appearanceGeneral()
      ListItem() { PhoneSectionTitle({ text: tr('agents') }) }
      ListItem() {
        Column() {
          Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.gap) } }) {
            Text(tr('agent_density'))
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontColor(Colors.ink).flexShrink(0).constraintSize({ maxWidth: '100%' })
            Select([{ value: tr('agent_density_standard') }, { value: tr('agent_density_compact') }]).attributeModifier(SelectStyles.inline)
              .selected(this.look.density === 'compact' ? 1 : 0)
              .value(tr(this.look.density === 'compact' ? 'agent_density_compact' : 'agent_density_standard'))
              .flexShrink(0).constraintSize({ maxWidth: '100%' }).enabled(this.look.ready && this.appearanceCurrent(this.model, this.appearanceRevision, this.model.scope(), this.model.connectionGeneration()))
              .onSelect(this.appearanceSelector('density', this.appearanceRevision)).id('appearance.agent-density')
          }.constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.page, right: Tokens.page, top: Tokens.fine, bottom: Tokens.fine }).width('100%')
          Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
          Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.gap) } }) {
            Text(tr('grouping'))
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontColor(Colors.ink).flexShrink(0).constraintSize({ maxWidth: '100%' })
            if (this.agentWorkspace.isBoundTo(this.model) && !this.agentWorkspace.loading) {
              Select([{ value: tr('agent_group_state') }, { value: tr('agent_filter_machine') }, { value: tr('agent_group_space') }]).attributeModifier(SelectStyles.inline)
                .selected(this.agentGroupingIndex(this.agentWorkspace))
                .value(tr(['agent_group_state', 'agent_filter_machine', 'agent_group_space'][this.agentGroupingIndex(this.agentWorkspace)]))
                .flexShrink(0).constraintSize({ maxWidth: '100%' }).enabled(this.appearanceCurrent(this.model, this.appearanceRevision, this.model.scope(), this.model.connectionGeneration()))
                .onSelect(this.appearanceSelector('group', this.appearanceRevision)).id('appearance.agent-grouping')
            } else LoadingProgress().width(Tokens.touch).height(Tokens.touch).accessibilityText(tr('loading'))
          }.constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.page, right: Tokens.page, top: Tokens.fine, bottom: Tokens.fine }).width('100%')
          if (this.model.nextSuggestionsValue !== null) {
            Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
            Row({ space: Tokens.inset }) {
              Column({ space: Tokens.fine }) {
                Text(tr('next_suggestions_title'))
                  .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontColor(Colors.ink)
                  .width('100%')
                Text(tr('next_suggestions_note'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                  .fontColor(Colors.secondary)
                  .width('100%')
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              Toggle({ type: ToggleType.Switch, isOn: this.model.nextSuggestionsValue === true })
                .selectedColor(Colors.positive)
                .enabled(!this.model.nextSuggestionsSaving && (this.model.connected || this.model.demo))
                .onChange((value: boolean) => {
                  if (this.model.nextSuggestionsValue !== null && value !== this.model.nextSuggestionsValue) {
                    Haptics.selection();
                    this.model.setNextSuggestions(value).catch(() => undefined);
                  }
                })
                .accessibilityText(tr('next_suggestions_title'))
                .id('appearance.next-suggestions')
            }.width('100%').constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.page, right: Tokens.page, top: Tokens.inset, bottom: Tokens.inset })
          }
          if (this.model.interjectBackgroundSupported) {
            Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
            Row({ space: Tokens.inset }) {
              Column({ space: Tokens.fine }) {
                Text(tr('follow_up_behavior_title'))
                  .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontColor(Colors.ink)
                  .width('100%')
                Text(tr('follow_up_behavior_note'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                  .fontColor(Colors.secondary)
                  .width('100%')
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              Select([{ value: tr('follow_up_behavior_queue') }, { value: tr('follow_up_behavior_steer') }])
                .attributeModifier(SelectStyles.inline)
                .selected(this.model.interjectBackground ? 1 : 0)
                .value(tr(this.model.interjectBackground ? 'follow_up_behavior_steer' : 'follow_up_behavior_queue'))
                .flexShrink(0)
                .enabled(!this.model.interjectBackgroundSaving && (this.model.connected || this.model.demo))
                .onSelect((index: number) => {
                  const next = index === 1;
                  if (next !== this.model.interjectBackground) {
                    Haptics.selection();
                    this.model.setInterjectBackground(next).then((ok: boolean) => {
                      if (!ok && this.model.interjectBackgroundError) {
                        toastCenter.error(this.model.interjectBackgroundError === 'follow_up_toggle_unconfirmed'
                          ? tr('follow_up_toggle_unconfirmed')
                          : tr('follow_up_toggle_failed').replace('{error}', this.model.interjectBackgroundError));
                      }
                    }).catch(() => undefined);
                  }
                })
                .accessibilityText(tr('follow_up_behavior_title'))
                .id('appearance.follow-up-behavior')
            }.width('100%').constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.page, right: Tokens.page, top: Tokens.inset, bottom: Tokens.inset })
          }
          if (this.model.agentsDisplaySupported) {
            this.agentsDisplayToggle('agents_use_herdr_tab_name', 'agents_use_herdr_tab_name_hint', this.model.useHerdrTabName, this.model.agentsDisplaySaving, true, (v: boolean) => { this.model.setUseHerdrTabName(v); })
          }
          if (this.model.hideAgentIntroducedUnreadSupported) {
            this.agentsDisplayToggle('agents_hide_agent_introduced_unread', 'agents_hide_agent_introduced_unread_hint', this.model.broadHideAgentIntroducedUnread, this.model.hideAgentIntroducedUnreadSaving, false, (v: boolean) => { this.model.setHideAgentIntroducedUnread(v); })
          }
          if (this.model.keepSeenUnreadSupported) {
            Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
            Row({ space: Tokens.inset }) {
              Column({ space: Tokens.fine }) {
                Text(tr('agents_keep_seen_unread'))
                  .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontColor(Colors.ink)
                  .width('100%')
                Text(tr('agents_keep_seen_unread_hint'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                  .fontColor(Colors.secondary)
                  .width('100%')
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              Toggle({ type: ToggleType.Switch, isOn: this.model.keepSeenUnread })
                .selectedColor(Colors.positive)
                .enabled(!this.model.agentsDisplaySaving && (this.model.connected || this.model.demo))
                .onChange((value: boolean) => {
                  if (value !== this.model.keepSeenUnread) {
                    Haptics.selection();
                    this.model.setKeepSeenUnread(value).catch(() => undefined);
                  }
                })
                .accessibilityText(tr('agents_keep_seen_unread'))
                .id('appearance.keep-seen-unread')
            }.width('100%').constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.page, right: Tokens.page, top: Tokens.inset, bottom: Tokens.inset })
          }
        }
        .width('100%')
        .clip(true)
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
      }
    }.width('100%').height('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.gap, bottom: 40 }).backgroundColor(Colors.grouped)
  }

  @Builder notificationsPage() {
    List() {
      ListItem() {
        Column() {
          Row({ space: Tokens.inset }) {
            Text(tr('message_alerts'))
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontColor(Colors.ink)
              .layoutWeight(1)
            Toggle({ type: ToggleType.Switch, isOn: this.model.alerts && this.notifications.granted })
              .selectedColor(Colors.positive)
              .enabled(!this.notifications.changing && !this.model.demo)
              .onChange((value: boolean) => { Haptics.tap(); this.notifications.setEnabled(this.model, value); })
              .accessibilityText(tr('message_alerts'))
              .id('settings.notifications.alerts')
          }
          .width('100%')
          .constraintSize({ minHeight: 54 })
          .padding({ left: Tokens.page, right: Tokens.page, top: 6, bottom: 6 })
        }
        .width('100%')
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
      }.padding({ left: Tokens.page, right: Tokens.page, top: Tokens.inset, bottom: Tokens.gap })
      if (this.notifications.error) ListItem() {
        Text(trError(this.notifications.error))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('app.color.persona_danger')).padding(Tokens.page)
      }
      ListItem() { LiveViewSettingsCard() }
      ListItem() {
        Button({ type: ButtonType.Normal }) {
          Row({ space: Tokens.inset }) {
            SymbolGlyph($r('sys.symbol.bell')).fontSize('18vp').fontColor([Colors.link]).accessibilityLevel('no')
            Column({ space: 2 }) {
              Text(tr('inbox_history_link_label'))
                .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontColor(Colors.ink)
                .width('100%')
              Text(tr('inbox_history_palette_title'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor(Colors.secondary)
                .maxLines(2)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .width('100%')
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            SymbolGlyph($r('sys.symbol.chevron_right')).fontSize('14vp').fontColor([Colors.secondary])
          }
          .width('100%')
          .constraintSize({ minHeight: Tokens.touch })
          .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceS })
        }
        .buttonStyle(ButtonStyleMode.TEXTUAL)
        .width('100%')
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
        .onClick(() => { Haptics.tap(); this.onOpen('assistant_notifications'); })
        .id('settings.notifications.center')
      }.padding({ left: Tokens.page, right: Tokens.page, top: Tokens.gap, bottom: 0 })
      ListItem() {
        NotificationSettingsPanel({ model: this.model, active: this.active && this.page === 'notifications' })
      }.padding({ left: Tokens.page, right: Tokens.page, top: Tokens.gap, bottom: 0 })
      ListItem() {
        Button({ type: ButtonType.Normal }) {
          Row({ space: Tokens.inset }) {
            SymbolGlyph($r('sys.symbol.waveform_circle')).fontSize('18vp').fontColor([Colors.danger]).accessibilityLevel('no')
            Column({ space: 2 }) {
              Text(tr('urgent_calls_title'))
                .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontColor(Colors.ink)
                .width('100%')
              Text(tr('urgent_calls_subtitle'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .maxLines(2)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .width('100%')
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            SymbolGlyph($r('sys.symbol.chevron_right')).fontSize('14vp').fontColor([Colors.secondary])
          }
          .width('100%')
          .constraintSize({ minHeight: Tokens.touch })
          .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceS })
        }
        .buttonStyle(ButtonStyleMode.TEXTUAL)
        .width('100%')
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
        .onClick(() => { Haptics.tap(); this.onOpen('urgent_calls'); })
        .id('settings.notifications.urgent_calls')
      }.padding({ left: Tokens.page, right: Tokens.page, top: Tokens.gap, bottom: 0 })
      ListItem() {
        Button({ type: ButtonType.Normal }) {
          Row({ space: Tokens.inset }) {
            Text(tr('push_intercepts_title'))
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontColor(Colors.ink)
              .layoutWeight(1)
            SymbolGlyph($r('sys.symbol.chevron_right')).fontSize('14vp').fontColor([Colors.secondary])
          }
          .width('100%')
          .constraintSize({ minHeight: Tokens.touch })
          .padding({ left: Tokens.page, right: Tokens.page })
        }
        .buttonStyle(ButtonStyleMode.TEXTUAL)
        .width('100%')
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
        .onClick(() => { Haptics.tap(); this.onOpen('push_intercepts'); })
        .id('settings.notifications.push_intercepts')
      }.padding({ left: Tokens.page, right: Tokens.page, top: Tokens.gap, bottom: Tokens.spaceXl })
    }.width('100%').height('100%').backgroundColor(Colors.grouped)
  }

  @Builder privacyPage() {
    List({ space: 12 }) {
      ListItem() {
        Column() {
          Row({ space: Tokens.inset }) {
            Text(tr('hub'))
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontColor(Colors.ink).layoutWeight(1)
            Text(this.model.profile.name)
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
          }.width('100%').constraintSize({ minHeight: 52 }).padding({ left: Tokens.page, right: Tokens.page })
          Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
          Row({ space: Tokens.inset }) {
            Text(tr('manager'))
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontColor(Colors.ink).layoutWeight(1)
            Text(this.model.profile.manager)
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
          }.width('100%').constraintSize({ minHeight: 52 }).padding({ left: Tokens.page, right: Tokens.page })
          Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
          Button({ type: ButtonType.Normal }) {
            Row({ space: Tokens.inset }) {
              Text(tr('open_source_licenses'))
                .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontColor(Colors.ink).layoutWeight(1)
              SymbolGlyph($r('sys.symbol.chevron_right')).fontSize('14vp').fontColor([Colors.secondary])
            }.width('100%').constraintSize({ minHeight: 52 })
          }.buttonStyle(ButtonStyleMode.TEXTUAL).backgroundColor(Color.Transparent).width('100%').padding({ left: Tokens.page, right: Tokens.page }).onClick(() => { Haptics.tap(); this.licenseNoticesOpen = true; })
        }
        .width('100%')
        .clip(true)
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
      }
      ListItem() {
        Row({ space: 12 }) {
          Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('forget_hub')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('forget_hub', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('forget_hub')).bindTips(tr('forget_hub')).onClick(() => { Haptics.attention(); this.confirmForget(); })
          if (this.model.pendingCleanupCount > 0) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry_cleanup')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry_cleanup', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry_cleanup')).bindTips(tr('retry_cleanup')).onClick(() => { Haptics.tap(); this.model.retryCleanup(); })
        }.width('100%').padding({ left: 4, top: 4 })
      }
      this.safetyApprovalSection()
    }.width('100%').height('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.inset, bottom: 24 }).backgroundColor(Colors.grouped)
  }

  @Builder licenseNoticesForm() { LicenseNotices() }

  @Builder candidateAddressesHeader() { PhoneSectionTitle({ text: tr('candidate_addresses') }) }
  private pushKitSnapshotView(): PushKitDiagnosticsSnapshot {
    return this.model.pushKitDiagnosticsSnapshot();
  }
  private pushKitStatusLabelKey(status: string): string {
    if (status === 'registered') return 'pushkit_diag_status_registered';
    if (status === 'token_ready') return 'pushkit_diag_status_token_ready';
    if (status === 'unavailable') return 'pushkit_diag_status_unavailable';
    return 'pushkit_diag_status_idle';
  }
  private pushKitStatusColor(status: string): ResourceColor {
    if (status === 'registered') return Colors.positive;
    if (status === 'token_ready') return Colors.link;
    return Colors.secondary;
  }
  private async inspectPushKitDiagnostics(): Promise<void> {
    if (this.pushKitInspectBusy) return;
    Haptics.selection();
    this.pushKitInspectBusy = true;
    try {
      await this.model.inspectPushKitToken();
    } finally {
      if (this.mounted) {
        this.pushKitInspectBusy = false;
      }
    }
  }
  private copyPushKitDiagnosticsToken(): void {
    const token = this.model.getPushKitTokenForCopy();
    if (!token) {
      Haptics.error();
      toastCenter.info(tr('pushkit_diag_no_token_toast'));
      return;
    }
    try {
      pasteboard.getSystemPasteboard().setDataSync(
        pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, token)
      );
      Haptics.success();
      toastCenter.success(tr('pushkit_diag_copied_toast'));
    } catch (_) {
      Haptics.error();
      toastCenter.error(tr('pushkit_diag_copy_failed_toast'));
    }
  }
  @Builder diagnosticsPage() {
    List({ space: 12 }) {
      ListItem() {
        Column() {
          Row({ space: Tokens.inset }) {
            Text(tr('status'))
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontColor(Colors.ink).layoutWeight(1)
            Row({ space: 6 }) {
              Circle().width(8).height(8).fill(this.model.connected ? Colors.positive : Colors.secondary)
              Text(tr(this.model.connected ? 'online' : 'offline'))
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontWeight(FontWeight.Medium).fontColor(this.model.connected ? Colors.positive : Colors.secondary)
            }
          }.width('100%').constraintSize({ minHeight: 52 }).padding({ left: Tokens.page, right: Tokens.page })
          Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
          Row({ space: Tokens.inset }) {
            Text(tr('hub'))
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontColor(Colors.ink).layoutWeight(1)
            Text(this.model.profile.hubId)
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.secondary).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
          }.width('100%').constraintSize({ minHeight: 52 }).padding({ left: Tokens.page, right: Tokens.page })
          Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
          Column({ space: 4 }) {
            Text(this.model.profile.baseUrl)
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.link).copyOption(CopyOptions.LocalDevice).width('100%')
            if (this.model.features.length > 0) {
              Text(tr('features') + ': ' + this.model.features.join(', '))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary).width('100%')
            }
            Text(this.model.bootstrapDiagnosticsSummary())
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.secondary)
              .width('100%')
              .id('settings.diagnostics.bootstrap')
          }.width('100%').padding({ left: Tokens.page, right: Tokens.page, top: 12, bottom: 12 }).alignItems(HorizontalAlign.Start)
          Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
          Column({ space: Tokens.spaceXs }) {
            Text(tr('local_ai_diagnostics_title'))
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontColor(Colors.ink)
              .width('100%')
            Text(this.model.localAiDiagnosticsSummary())
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.secondary)
              .width('100%')
              .id('settings.diagnostics.local_ai')
          }.width('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceM, bottom: Tokens.spaceM }).alignItems(HorizontalAlign.Start)
          Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
          Column({ space: Tokens.spaceS }) {
            Flex({
              wrap: FlexWrap.Wrap,
              justifyContent: FlexAlign.SpaceBetween,
              alignItems: ItemAlign.Center,
              alignContent: FlexAlign.Center,
              space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
            }) {
              Text(tr('pushkit_diag_title'))
                .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontColor(Colors.ink)
              Row({ space: 6 }) {
                Circle()
                  .width(8)
                  .height(8)
                  .fill(this.pushKitStatusColor(this.pushKitSnapshotView().status))
                Text(tr(this.pushKitStatusLabelKey(this.pushKitSnapshotView().status)))
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(this.pushKitStatusColor(this.pushKitSnapshotView().status))
              }
            }.width('100%')
            if (this.pushKitSnapshotView().hasToken) {
              Text(
                tr('pushkit_diag_token_preview')
                  .replace('{masked}', this.pushKitSnapshotView().maskedToken)
                  .replace('{length}', String(this.pushKitSnapshotView().tokenLength))
                  .replace('{messages}', String(this.pushKitSnapshotView().messageCount))
              )
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.secondary)
                .width('100%')
            } else {
              Text(tr('pushkit_diag_no_token'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .width('100%')
            }
            Text(tr('pushkit_diag_privacy_note'))
              .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.tertiary)
              .width('100%')
            Flex({
              wrap: FlexWrap.Wrap,
              alignItems: ItemAlign.Center,
              alignContent: FlexAlign.Center,
              space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
            }) {
              Button(tr(this.pushKitInspectBusy ? 'pushkit_diag_inspecting_button' : 'pushkit_diag_inspect_button'))
                .attributeModifier(ButtonStyles.secondaryFor(this.env.isCompactSlab))
                .constraintSize({ minHeight: Tokens.controlBar })
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .enabled(!this.pushKitInspectBusy)
                .accessibilityText(this.pushKitInspectBusy ? tr('pushkit_diag_inspecting_button') : tr('pushkit_diag_inspect_button'))
                .onClick(() => { void this.inspectPushKitDiagnostics(); })
                .id('settings.diagnostics.pushkit.inspect')
              Button(tr('pushkit_diag_copy_button'))
                .attributeModifier(ButtonStyles.secondaryFor(this.env.isCompactSlab))
                .constraintSize({ minHeight: Tokens.controlBar })
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .enabled(this.pushKitSnapshotView().hasToken && !this.pushKitInspectBusy)
                .accessibilityText(tr('pushkit_diag_copy_button'))
                .onClick(() => { this.copyPushKitDiagnosticsToken(); })
                .id('settings.diagnostics.pushkit.copy')
            }.width('100%')
          }
          .width('100%')
          .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceM, bottom: Tokens.spaceM })
          .alignItems(HorizontalAlign.Start)
          .id('settings.diagnostics.pushkit')
        }
        .width('100%')
        .clip(true)
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
      }
      if (this.model.profile.addresses.length > 0) ListItemGroup({ header: this.candidateAddressesHeader }) {
        ListItem() {
          Column() {
            ForEach(this.model.profile.addresses, (address: string, idx: number) => {
              Column() {
                Text(address)
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontFeature(Tokens.tabularNumerals)
                  .fontColor(Colors.ink).copyOption(CopyOptions.LocalDevice).width('100%').padding({ left: Tokens.page, right: Tokens.page, top: 12, bottom: 12 })
                if (idx < this.model.profile.addresses.length - 1) Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
              }
            }, (address: string) => address)
          }
          .width('100%')
          .clip(true)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          .shadow(PhoneStyle.cardElevation(this.env.dark))
        }
      }
      if (this.model.error) ListItem() {
        Text(trError(this.model.error))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
      }
      ListItem() {
        Column() {
          Button({ type: ButtonType.Normal }) {
            Row({ space: Tokens.inset }) {
              SymbolGlyph($r('sys.symbol.qrcode')).fontSize('18vp').fontColor([Colors.link])
              Column({ space: 2 }) {
                Text(tr('net_pair_title'))
                  .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontColor(Colors.ink)
                Text(tr('net_pair_entry_subtitle'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              SymbolGlyph(Symbols.expand).fontSize('13vp').fontColor([Colors.tertiary])
            }
            .width('100%')
            .constraintSize({ minHeight: Tokens.controlTouch })
            .padding({ left: Tokens.page, right: Tokens.page, top: 10, bottom: 10 })
          }
          .width('100%')
          .padding(0)
          .backgroundColor(Color.Transparent)
          .onClick(() => { Haptics.selection(); this.postPairingNetworkOpen = true; })
          .id('settings.diagnostics.post_pairing_network')

          Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })

          Button({ type: ButtonType.Normal }) {
            Row({ space: Tokens.inset }) {
              SymbolGlyph($r('sys.symbol.waveform_circle')).fontSize('18vp').fontColor([Colors.ai])
              Column({ space: 2 }) {
                Text(tr('tapes_roll_title'))
                  .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontColor(Colors.ink)
                Text(tr('tapes_roll_dev_subtitle'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              SymbolGlyph(Symbols.expand).fontSize('13vp').fontColor([Colors.tertiary])
            }
            .width('100%')
            .constraintSize({ minHeight: Tokens.controlTouch })
            .padding({ left: Tokens.page, right: Tokens.page, top: 10, bottom: 10 })
          }
          .width('100%')
          .padding(0)
          .backgroundColor(Color.Transparent)
          .onClick(() => { Haptics.selection(); this.meetingTapesOpen = true; })
          .id('settings.diagnostics.meeting_tapes')
        }
        .width('100%')
        .clip(true)
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
      }
      ListItem() { Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('refresh')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('refresh', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('refresh')).bindTips(tr('refresh')).onClick(() => { Haptics.tap(); if (this.model.connected) this.model.refresh(); else this.model.foregrounded(); this.management.load(this.page, this.model); }) }
    }.width('100%').height('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.inset, bottom: 24 }).backgroundColor(Colors.grouped)
  }

  @Builder postPairingNetworkSheetBuilder() {
    PostPairingNetworkSheet({
      model: this.model,
      onClose: () => { this.postPairingNetworkOpen = false; }
    })
  }

  @Builder meetingTapesSheetBuilder() {
    MeetingTapesPage({
      model: this.model,
      onClose: () => { this.meetingTapesOpen = false; }
    })
  }

  @Builder delegatedPage() {
    List() {
      ListItem() { Button({ type: ButtonType.Normal }) { Row({ space: Tokens.inset }) { Text(tr(this.page)).fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).layoutWeight(1); SymbolGlyph($r('sys.symbol.chevron_right')).fontSize('14vp').fontColor([Colors.secondary]) }.width('100%').constraintSize({ minHeight: Tokens.touch }) }.buttonStyle(ButtonStyleMode.TEXTUAL).backgroundColor(Color.Transparent).padding({ left: Tokens.page, right: Tokens.page }).onClick(() => this.onOpen(this.page)) }
    }.width('100%').height('100%')
  }

  build() {
    Column() {
      if (this.management.loading) LoadingProgress().height(Tokens.touch).width(Tokens.touch)
      if (this.page === 'models') this.modelCatalogPage()
      else if (this.page === 'model_purpose') this.modelsPage()
      else if (this.page === 'translation') TranslationSettingsSheet({
        model: this.model,
        active: this.active,
        onOpenModel: (purposeId: string, defaultTitle: string, rowData: Record<string, Object>, managerId: string): void => {
          this.openTranslationModel(purposeId, defaultTitle, rowData, managerId);
        }
      })
      else if (this.page === 'session_permissions') this.sessionModePage('permission_mode')
      else if (this.page === 'session_effort') this.sessionModePage('effort')
      else if (this.page === 'session_model') this.sessionModePage('model')
      else if (this.page === 'session_speed') this.sessionModePage('service_tier')
      else if (this.page === 'machines') this.machinesPage()
      else if (this.page === 'schedules') this.schedulesPage()
      else if (this.page === 'triage') this.triagePage()
      else if (this.page === 'extension_detail') this.extensionDetailPage()
      else if (this.page === 'connector_detail') this.connectorDetailPage()
      else if (this.page === 'channel_detail') this.channelDetailPage()
      else if (this.page === 'extension_catalog') this.extensionCatalogPage()
      else if (this.page === 'extensions' || this.page === 'connectors') this.extensionConnectorPage(this.page)
      else if (this.page === 'channels') this.channelsPage()
      else if (this.page === 'ledger') this.ledgerPage()
      else if (this.page === 'appearance' && this.phoneAppearanceRoute) this.phoneLookPage()
      else if (this.page === 'appearance') this.appearancePage()
      else if (this.page === 'notifications') this.notificationsPage()
      else if (this.page === 'labs') LabsSettingsPage({ model: this.model, active: this.active })
      else if (this.page === 'assistant_watches') AssistantWatchesPage({ model: this.model, active: this.active })
      else if (this.page === 'integrations') IntegrationsV2Page({
        model: this.model,
        active: this.active,
        onOpenLegacyTarget: (targetPage: string, targetId: string, targetTitle: string) => {
          if (targetPage) {
            this.openDetail(targetPage, new ManagementRow(targetId, targetTitle));
          }
        }
      })
      else if (this.page === 'urgent_calls') UrgentCallSettingsPage({ model: this.model, active: this.active })
      else if (this.page === 'privacy') this.privacyPage()
      else if (this.page === 'diagnostics') this.diagnosticsPage()
      else if (this.page === 'repositories') RepositoriesSettingsPage({ model: this.model })
      else if (this.page === 'skills') SkillsSettingsPage({
        model: this.model,
        onOpenSavedPrompts: () => { this.savedPromptsOpen = true; }
      })
      else if (this.page === '' || this.page === 'settings_v2' || isSettingsV2CategoryPage(this.page)) {
        SettingsV2View({
          model: this.model,
          category: parseSettingsV2CategoryPage(this.page),
          onOpen: (targetPage: string) => this.onOpen(targetPage),
          onPair: () => this.onPair(),
          onDemo: () => this.onDemo(),
          onExitDemo: () => this.onExitDemo(),
          onStartFirstChat: () => this.onStartFirstChat()
        })
      }
      else this.delegatedPage()
      if (this.management.error && !['', 'models', 'translation', 'session_permissions', 'session_effort', 'session_model', 'session_speed', 'machines', 'schedules', 'triage', 'labs', 'assistant_watches', 'integrations', 'urgent_calls', 'extensions', 'connectors', 'channels', 'ledger', 'extension_detail', 'connector_detail', 'channel_detail', 'extension_catalog', 'repositories', 'skills'].includes(this.page) && this.page !== 'settings_v2' && !isSettingsV2CategoryPage(this.page))
        Text(trError(this.management.error))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('app.color.persona_danger')).padding(Tokens.inset)
      Column() {}.width(0).height(0)
        .bindSheet($$this.extensionPreviewOpen, this.extensionPreviewForm(), { title: { title: tr(Wire.bool(this.management.preview, 'upgrade') ? 'upgrade' : 'install') + ' · ' + tr('permissions') }, height: SheetSize.LARGE, showClose: true })
      Column() {}.width(0).height(0)
        .bindSheet($$this.licenseNoticesOpen, this.licenseNoticesForm(), { title: { title: tr('open_source_licenses') }, height: SheetSize.LARGE, showClose: true })
      Column() {}.width(0).height(0)
        .bindSheet($$this.mailAddOpen, this.mailAddSheetBuilder(), { height: SheetSize.LARGE, showClose: false, backgroundColor: Colors.sheetBackground })
      Column() {}.width(0).height(0)
        .bindSheet($$this.feishuDocReaderOpen, this.feishuDocReaderSheetBuilder(), { height: SheetSize.LARGE, showClose: false, backgroundColor: Colors.sheetBackground })
      Column() {}.width(0).height(0)
        .bindSheet($$this.postPairingNetworkOpen, this.postPairingNetworkSheetBuilder(), { height: SheetSize.LARGE, showClose: false, backgroundColor: Colors.sheetBackground })
      Column() {}.width(0).height(0)
        .bindSheet($$this.meetingTapesOpen, this.meetingTapesSheetBuilder(), { height: SheetSize.LARGE, showClose: false, backgroundColor: Colors.sheetBackground })
      Column() {}.width(0).height(0)
        .bindSheet($$this.savedPromptsOpen, this.savedPromptsSheetBuilder(), {
          height: SheetSize.LARGE,
          showClose: false,
          dragBar: true,
          backgroundColor: Colors.sheetBackground,
          onDisappear: () => { this.savedPromptsOpen = false; }
        })
    }.width('100%').height('100%')
  }

  @Builder savedPromptsSheetBuilder() {
    SavedPromptsSheet({
      model: this.model,
      leadingMark: 'navigationClose',
      canInsertToChat: this.model.isChat(),
      onInsertPrompt: () => {
        if (this.model.isChat()) {
          this.savedPromptsOpen = false;
        }
      },
      onClose: () => {
        this.savedPromptsOpen = false;
      }
    })
  }
}
