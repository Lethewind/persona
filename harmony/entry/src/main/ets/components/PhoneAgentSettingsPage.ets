import { LengthMetrics } from '@kit.ArkUI';
import {
  autonomyAuditErrorKey,
  buildAutopullIdleDirectionsPayload,
  classifyAutonomyAuditError,
  isAutopullIdleDirectionsSupported,
  resolveAutopullIdleDirections
} from '../core/AutonomyAudit';
import {
  isAssistantProfileOwnerEditable,
  isGovernanceGuardField
} from '../core/AutomationGovernanceGuards';
import {
  assistantProfilePathForManager,
  buildOrchestrationPolicyPayload,
  buildPromptSlimPayload,
  buildReadSettingsUpdatePayload,
  displayedOrchestrationPolicy,
  hasModelLedRetiredNotice,
  isAutonomousConfirmationRequiredError,
  isKnownOrchestrationPolicy,
  managerHeader,
  ORCHESTRATION_POLICY_TIERS,
  type OrchestrationPolicyTier,
  orchestrationPolicyDescKey,
  orchestrationPolicyTitleKey,
  orchestrationTierChangeNeeded,
  parseReadSettingsResponse,
  type PromptSlimRow,
  promptSlimHintKey,
  promptSlimLabelKey,
  promptSlimRows,
  type ReadSettingsState,
  requiresAutonomousConfirmation
} from '../core/LabsSettings';
import { Tokens } from '../design/Tokens';
import { Symbols } from '../design/Symbols';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { Colors } from '../design/Colors';
import { ButtonStyles, SelectStyles } from '../design/Controls';
import { PersonaSheetHeader, PersonaStatusPill } from '../design/NormalizedPrimitives';
import { PhoneSectionTitle, PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { ClientModel } from '../models/ClientModel';
import { HubRepository } from '../models/HubRepository';
import {
  PhoneAgentSettings,
  AgentSettingTextDraft,
  agentSettingValue,
  cleanAgentFolder,
  FOLLOW_FIELD_HINTS,
  FOLLOW_FIELDS
} from '../models/PhoneAgentSettings';
import { settingsV2StateStore } from '../models/SettingsV2State';
import { toastCenter } from '../models/ToastCenter';
import { ResourceRow, Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { orchestrationNoticePreference, OrchestrationNoticePreference } from '../platform/OrchestrationNoticePreference';
import { HttpFailure } from '../platform/HubTransport';
import {
  buildDeliveryGatePayload,
  DELIVERY_GATE_MODES,
  deliveryGateLabelKey,
  GITHUB_CONNECTOR_AUTH_PATH,
  githubAuthStatusFromConnector,
  normalizeDeliveryGate,
  resolveEffectiveGitHubAuthStatus,
  type NormalizedGitHubAuthStatus
} from '../core/TasksKernel';
import { AgentCommunicationScopesCard } from './AgentCommunicationScopesCard';
import { CollabGroupsStatusCard } from './CollabGroupsStatusCard';
import { DeliveryGateAuthStatusNotice } from './DeliveryGateAuthNotice';
import { DiscoveredLaunchersSection } from './SettingsV2Subpages';
import { AutonomyAuditSheet } from './AutonomyAuditSheet';
import {
  ModelSwitchSource,
  ModelSwitchSourceModel,
  ModelSwitchSkippedEntry
} from '../core/ModelSwitchAll';
import {
  ModelSwitchBalancedPick,
  ModelSwitchDirectionLeadRow,
  ModelSwitchAllModel
} from '../models/ModelSwitchAllModel';
import { AgentWorkspace } from '../models/AgentWorkspace';
import {
  toggleUnreadQuietOrigin,
  UNREAD_QUIET_ORIGINS,
  UNREAD_SETTLE_PRESETS,
  validateUnreadQuietPrefix
} from '../core/UnreadQuietRules';
import {
  MAX_DONE_CLOSE_MINUTES,
  parseDoneCloseMinutes,
  validateDoneCloseMinutesInput
} from '../core/IdleCloseSettings';
import {
  computeInboxAutomationDiffs,
  INBOX_AUTOMATION_DEFAULT_INTERVAL_SECONDS,
  INBOX_AUTOMATION_DEFAULT_TIMEOUT_SECONDS,
  INBOX_AUTOMATION_RULE_SOURCES,
  INBOX_AUTOMATION_TAG_KEYS,
  inboxAutomationCardSummary,
  slugifyAutomationId,
  validateAbsPath
} from '../core/InboxAutomation';
import type {
  InboxAutomationAuditEntry,
  InboxAutomationRule,
  InboxAutomationValidationProblem,
  InboxCommandSource,
  InboxWhitelistedScript
} from '../core/InboxAutomation';
import { InboxAutomationModel } from '../models/InboxAutomationModel';

@ComponentV2
export struct PhoneAgentSettingsPage {
  @Require @Param model:ClientModel;
  @Require @Param page:string;
  @Local private environment:NativeEnvironment = nativeEnvironment;
  @Local form:PhoneAgentSettings = new PhoneAgentSettings();
  @Local textDraft:AgentSettingTextDraft = new AgentSettingTextDraft();
  private ownerContext:string = '';
  private govMounted:boolean = false;
  @Local draft:string = '';
  @Local folderAction:string = 'block';
  @Local private policySaving:boolean = false;
  @Local private policyError:string = '';
  @Local private autonomousConfirmOpen:boolean = false;
  @Local private promptSlimSaving:string = '';
  @Local private promptSlimError:string = '';
  @Local private notice:OrchestrationNoticePreference = orchestrationNoticePreference;
  @Local private readSettingsLoading:boolean = false;
  @Local private readSettingsSaving:boolean = false;
  @Local private readSettingsUnsupported:boolean = false;
  @Local private readSettingsError:string = '';
  @Local private readSettings:ReadSettingsState = { manual: false, can_write: true };
  @Local private autopullSaving:boolean = false;
  @Local private autopullError:string = '';
  @Local private autonomyAuditOpen:boolean = false;
  @Local private deliveryGateSaving:boolean = false;
  @Local private deliveryGateError:string = '';
  @Local private githubAuthFallback:NormalizedGitHubAuthStatus | null = null;
  @Local private switchAllModel: ModelSwitchAllModel = new ModelSwitchAllModel();
  @Local private switchAllExpanded: boolean = false;
  @Local private quietPrefixDraft: string = '';
  @Local private quietPrefixError: string = '';
  @Local private doneCloseDraft: string = '';
  @Local private doneCloseError: string = '';
  @Local private doneCloseSeeded: string = '';
  @Local private inboxAutomation: InboxAutomationModel = new InboxAutomationModel();
  @Local private inboxAutoExpanded: boolean = false;
  @Local private autoSourceName: string = '';
  @Local private autoSourceCmd: string = '';
  @Local private autoScriptName: string = '';
  @Local private autoScriptPath: string = '';
  @Local private autoRuleValue: string = '';
  @Local private autoRuleScriptId: string = '';
  @Local private autoRuleSource: string = 'command';
  @Local private autoRuleTag: string = 'repo';
  @Local private autoInlineError: string = '';
  @Local private quietToggleEpoch: number = 0;
  @Local private promoteWorkspace: AgentWorkspace = new AgentWorkspace(undefined, 'state', false);
  @Local private promoteExpanded: boolean = false;
  @Local private promoteBusyKey: string = '';
  @Local private promoteError: string = '';
  @Local private doneCloseSaving: boolean = false;
  private promoteSeq: number = 0;
  private doneCloseSaveSeq: number = 0;
  private quietPrefixSaveSeq: number = 0;
  private githubAuthSeq:number = 0;
  private lastGithubAuthKey:string = '';

  private resetWave63LocalDrafts(): void {
    this.doneCloseSaveSeq++;
    this.quietPrefixSaveSeq++;
    this.promoteSeq++;
    this.promoteWorkspace.hide();
    this.promoteExpanded = false;
    this.promoteBusyKey = '';
    this.promoteError = '';
    this.doneCloseSaving = false;
    this.quietPrefixDraft = '';
    this.quietPrefixError = '';
    this.doneCloseDraft = '';
    this.doneCloseError = '';
    this.doneCloseSeeded = '';
    this.autoSourceName = '';
    this.autoSourceCmd = '';
    this.autoScriptName = '';
    this.autoScriptPath = '';
    this.autoRuleValue = '';
    this.autoRuleScriptId = '';
    this.autoRuleSource = 'command';
    this.autoRuleTag = 'repo';
    this.autoInlineError = '';
  }

  aboutToAppear():void {
    this.govMounted = true;
    this.notice.load(this.getUIContext().getHostContext());
    this.switchAllModel.syncOwner(this.model);
    this.open();
  }
  aboutToDisappear():void { this.govMounted = false; this.githubAuthSeq++; this.resetWave63LocalDrafts(); this.textDraft.close(); this.form.close(); this.switchAllModel.close(); this.inboxAutomation.close(); this.promoteWorkspace.hide(); }
  @Monitor('page','model.profile','model.connected','model.rosterDefaultId') reset():void { this.open(); }
  @Monitor('model.directorySessions', 'model.directoryReady', 'model.sessionsReady', 'model.sessions', 'model.machines', 'model.hideAgentIntroducedUnread', 'model.broadHideAgentIntroducedUnread', 'model.hideBackgroundUnread', 'model.hideRoutineTaskUnread', 'model.unreadQuietOrigins', 'model.unreadQuietPrefixes', 'model.unreadSettleHours')
  onPromoteSourceChanged(): void {
    if (!this.govMounted) return;
    if (this.page !== 'phone_agent_followup' || !this.model.connected || this.model.demo) {
      this.promoteWorkspace.hide();
      return;
    }
    if (this.promoteWorkspace.isBoundTo(this.model)) {
      this.promoteWorkspace.update(this.model);
    } else if (!this.promoteWorkspace.loading) {
      void this.promoteWorkspace.open(this.model);
    }
  }
  @Monitor('model', 'model.connected', 'model.profile', 'model.rosterDefaultId')
  onSwitchAllOwnerChanged(): void {
    if (!this.govMounted) return;
    this.switchAllModel.syncOwner(this.model);
    if (this.page === 'phone_agent_followup' && this.model.connected && !this.model.demo) {
      void this.switchAllModel.loadCatalogMeta(this.model);
      if (this.switchAllExpanded) {
        void this.switchAllModel.loadAll(this.model, false);
      }
    }
  }
  @Monitor('form.data')
  onFormDataChanged():void {
    if (!this.govMounted || this.page !== 'phone_agent_followup') return;
    void this.maybeLoadGitHubAuthFallback();
    const parsedDone = parseDoneCloseMinutes(this.form.data);
    if (parsedDone !== undefined && !this.form.loading && this.model.connected && !this.model.demo) {
      const seedKey = this.model.scope() + '|' + this.activeManager() + ':' + String(parsedDone);
      if (this.doneCloseSeeded !== seedKey) {
        this.doneCloseSeeded = seedKey;
        this.doneCloseDraft = String(parsedDone);
        this.doneCloseError = '';
      }
    }
  }
  @Monitor('model.assistantSettingsRevision')
  onAssistantSettingsRevisionChanged():void {
    if (!this.govMounted || !this.model.connected || this.model.demo) return;
    if (this.page === 'phone_agent_followup') {
      void this.loadReadSettings();
      this.form.open(this.model, this.page, this.form.machine).catch(() => undefined);
    }
  }
  private textTarget():string { return JSON.stringify([this.model.scope(),this.page,this.form.machine]); }
  private open(machine:string=''):void {
    const current=JSON.stringify([this.model.scope(),this.activeManager(),this.page]), sameOwner=this.ownerContext===current;
    if (!sameOwner || (machine && machine!==this.form.machine)) this.textDraft.close();
    if (!sameOwner) this.resetWave63LocalDrafts();
    this.ownerContext=current; this.draft=''; this.folderAction='block';
    this.policyError = ''; this.promptSlimError = ''; this.readSettingsError = '';
    this.deliveryGateError = ''; this.githubAuthFallback = null; this.lastGithubAuthKey = ''; this.githubAuthSeq++;
    this.switchAllModel.syncOwner(this.model);
    if (this.page !== 'phone_agent_followup') {
      this.switchAllExpanded = false;
      this.switchAllModel.close();
      this.inboxAutoExpanded = false;
      this.inboxAutomation.close();
      this.promoteWorkspace.hide();
      this.resetWave63LocalDrafts();
    } else if (this.model.connected && !this.model.demo) {
      void this.switchAllModel.loadCatalogMeta(this.model);
      if (this.switchAllExpanded) {
        void this.switchAllModel.loadAll(this.model, false);
      }
      void this.inboxAutomation.load(this.model);
      if (this.promoteWorkspace.isBoundTo(this.model)) {
        this.promoteWorkspace.update(this.model);
      } else {
        void this.promoteWorkspace.open(this.model);
      }
    } else {
      this.inboxAutoExpanded = false;
      this.inboxAutomation.close();
      this.promoteWorkspace.hide();
      this.resetWave63LocalDrafts();
    }
    if (!this.model.connected) { this.form.close(); this.inboxAutomation.close(); this.promoteWorkspace.hide(); this.resetWave63LocalDrafts(); this.form.error='offline'; return; }
    this.form.open(this.model,this.page,machine || (sameOwner ? this.form.machine : '')).catch(() => undefined);
    if (this.page === 'phone_agent_followup' && !this.model.demo) {
      void this.loadReadSettings();
    }
  }
  private activeManager():string { return (this.model.profile.manager || this.model.rosterDefaultId || '').trim(); }
  private quietOriginLabelKey(origin: string): string {
    if (origin === 'lark_agent') return 'unread_quiet_origin_lark_agent';
    if (origin === 'extension') return 'unread_quiet_origin_extension';
    return 'unread_quiet_origin_channel';
  }

  private quietSettleLabel(hours: number): string {
    if (hours === 0) return tr('unread_settle_off');
    if (hours === 24) return tr('unread_settle_24h');
    if (hours === 48) return tr('unread_settle_48h');
    if (hours === 72) return tr('unread_settle_72h');
    if (hours === 168) return tr('unread_settle_168h');
    return tr('unread_settle_custom').replace('{hours}', String(hours));
  }

  private async addQuietPrefix(): Promise<void> {
    if (!this.model.connected || this.model.demo ||
        this.model.unreadQuietSaving || this.model.agentsDisplaySaving || this.model.hideAgentIntroducedUnreadSaving) return;
    const submitted = this.quietPrefixDraft;
    const check = validateUnreadQuietPrefix(submitted, this.model.unreadQuietPrefixes);
    if (!check.ok) {
      this.quietPrefixError = 'unread_quiet_prefix_' + check.error;
      return;
    }
    this.quietPrefixError = '';
    const generation = this.model.connectionGeneration();
    const scope = this.model.scope();
    const seq = ++this.quietPrefixSaveSeq;
    const next = this.model.unreadQuietPrefixes.concat([check.normalized]);
    const ok = await this.model.setUnreadQuietPrefixes(next);
    if (!this.govMounted || this.page !== 'phone_agent_followup' ||
        this.quietPrefixSaveSeq !== seq || !this.model.owns(generation, scope)) return;
    if (ok && this.quietPrefixDraft === submitted) {
      this.quietPrefixDraft = '';
    }
  }

  private async saveDoneClose(): Promise<void> {
    if (this.doneCloseSaving || !this.model.connected || this.model.demo) return;
    const check = validateDoneCloseMinutesInput(this.doneCloseDraft);
    if (!check.ok) {
      this.doneCloseError = check.errorKey;
      return;
    }
    this.doneCloseError = '';
    const generation = this.model.connectionGeneration();
    const scope = this.model.scope();
    const manager = this.activeManager();
    const seq = ++this.doneCloseSaveSeq;
    this.doneCloseSaving = true;
    try {
      const ok = await this.form.setDoneCloseMinutes(check.value);
      if (!this.govMounted || this.page !== 'phone_agent_followup' ||
          this.doneCloseSaveSeq !== seq || !this.model.owns(generation, scope) ||
          this.activeManager() !== manager) return;
      if (ok) {
        this.doneCloseDraft = String(check.value);
        this.doneCloseSeeded = scope + '|' + manager + ':' + String(check.value);
        toastCenter.info(tr('saved'));
      } else {
        this.doneCloseError = this.form.notice || 'done_close_save_failed';
      }
    } finally {
      if (this.doneCloseSaveSeq === seq) this.doneCloseSaving = false;
    }
  }

  private resolveRowOwner(row: ResourceRow): ClientModel | undefined {
    const resolved = this.model.directoryOwnerFor(row);
    if (resolved) return resolved;
    if (!row.group || row.group === this.model.profile.id) {
      if (!row.manager || row.manager === this.model.profile.manager) return this.model;
    }
    return undefined;
  }

  private quietPromoteCandidates(): ResourceRow[] {
    if (!this.model.connected || this.model.demo) return [];
    if (!this.promoteWorkspace.isBoundTo(this.model)) return [];
    return this.promoteWorkspace.unreadPromoteCandidates();
  }

  private visibleQuietPromoteCandidates(): ResourceRow[] {
    const all = this.quietPromoteCandidates();
    return this.promoteExpanded || all.length <= 12 ? all : all.slice(0, 12);
  }

  private async toggleRowUnreadPromote(row: ResourceRow, promote: boolean): Promise<void> {
    if (this.promoteBusyKey !== '' || !this.model.connected || this.model.demo || this.promoteWorkspace.busy) return;
    if (!this.promoteWorkspace.isBoundTo(this.model)) return;
    const owner = this.resolveRowOwner(row);
    if (!owner || !owner.connected || owner.demo) return;
    const fresh = this.promoteWorkspace.findPromoteCandidate(row);
    if (!fresh) return;
    const eligible = promote
      ? this.promoteWorkspace.canPromoteUnread(fresh)
      : this.promoteWorkspace.canUnpromoteUnread(fresh);
    if (!eligible) return;
    const generation = this.model.connectionGeneration();
    const scope = this.model.scope();
    const seq = ++this.promoteSeq;
    const current = (): boolean => this.govMounted && this.page === 'phone_agent_followup' &&
      this.promoteSeq === seq && this.model.owns(generation, scope);
    this.promoteBusyKey = fresh.key();
    this.promoteError = '';
    try {
      const ok = await this.promoteWorkspace.promoteUnread(fresh, promote);
      if (!current()) return;
      if (ok) {
        Haptics.success();
        toastCenter.info(tr(promote ? 'unread_promoted_toast' : 'unread_unpromoted_toast'));
      } else {
        this.promoteError = 'failed';
      }
    } catch (_) {
      if (current()) this.promoteError = 'failed';
    } finally {
      if (this.promoteSeq === seq) this.promoteBusyKey = '';
    }
  }

  private quietControlsEnabled(): boolean {
    return !this.model.unreadQuietSaving && !this.model.agentsDisplaySaving &&
      !this.model.hideAgentIntroducedUnreadSaving && this.model.connected && !this.model.demo;
  }

  private automationControlsEnabled(): boolean {
    return this.inboxAutomation.canMutateDraft() && this.model.connected && !this.model.demo;
  }

  private resolvedRuleScriptId(): string {
    const scripts = this.inboxAutomation.draft.scripts;
    if (this.autoRuleScriptId && scripts.some((s: InboxWhitelistedScript) => s.id === this.autoRuleScriptId)) {
      return this.autoRuleScriptId;
    }
    return scripts.length > 0 ? scripts[0].id : '';
  }

  private approvalPillTone(status: string): 'teal' | 'neutral' | 'danger' {
    if (status === 'approved' || status === 'applied') return 'teal';
    if (status === 'pending') return 'neutral';
    if (status === 'declined' || status === 'failed') return 'danger';
    return 'neutral';
  }

  private approvalPillLabel(status: string): string {
    if (status === 'approved' || status === 'applied' || status === 'pending' ||
        status === 'declined' || status === 'failed') {
      return tr('inbox_automation_status_' + status);
    }
    return tr('inbox_automation_status_unknown');
  }

  private formatValidationProblem(problem: InboxAutomationValidationProblem): string {
    const base = tr('inbox_automation_err_' + problem.key);
    if (problem.entity !== 'config' && problem.id) {
      return base + ' (' + problem.id + ')';
    }
    return base;
  }

  @Builder unreadQuietRulesCard() {
    Column({ space: Tokens.spaceS }) {
      Column({ space: 2 }) {
        Text(tr('unread_quiet_section_title'))
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
        Text(tr('unread_quiet_section_hint'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
      }.width('100%').alignItems(HorizontalAlign.Start)

      if (this.model.hideBackgroundUnreadSupported) {
        Row({ space: 8 }) {
          Column({ space: 2 }) {
            Text(tr('hide_background_unread'))
              .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.ink)
            Text(tr('hide_background_unread_hint'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
          }.layoutWeight(1).alignItems(HorizontalAlign.Start)
          ForEach([String(this.model.hideBackgroundUnread) + ':' + String(this.quietToggleEpoch)], (_k: string) => {
            Toggle({ type: ToggleType.Switch, isOn: this.model.hideBackgroundUnread })
              .enabled(this.quietControlsEnabled())
              .selectedColor(Colors.action)
              .accessibilityText(tr('hide_background_unread'))
              .onChange((v: boolean) => {
                if (v !== this.model.hideBackgroundUnread) {
                  Haptics.selection();
                  this.model.setHideBackgroundUnread(v).then((ok: boolean) => {
                    if (!ok && this.govMounted) this.quietToggleEpoch++;
                  }).catch(() => {
                    if (this.govMounted) this.quietToggleEpoch++;
                  });
                }
              })
              .id('settings.agent.quiet.background')
          }, (k: string) => 'quiet_bg:' + k)
        }.width('100%').constraintSize({ minHeight: 44 })
      }

      if (this.model.hideRoutineTaskUnreadSupported) {
        Row({ space: 8 }) {
          Column({ space: 2 }) {
            Text(tr('hide_routine_task_unread'))
              .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.ink)
            Text(tr('hide_routine_task_unread_hint'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
          }.layoutWeight(1).alignItems(HorizontalAlign.Start)
          ForEach([String(this.model.hideRoutineTaskUnread) + ':' + String(this.quietToggleEpoch)], (_k: string) => {
            Toggle({ type: ToggleType.Switch, isOn: this.model.hideRoutineTaskUnread })
              .enabled(this.quietControlsEnabled())
              .selectedColor(Colors.action)
              .accessibilityText(tr('hide_routine_task_unread'))
              .onChange((v: boolean) => {
                if (v !== this.model.hideRoutineTaskUnread) {
                  Haptics.selection();
                  this.model.setHideRoutineTaskUnread(v).then((ok: boolean) => {
                    if (!ok && this.govMounted) this.quietToggleEpoch++;
                  }).catch(() => {
                    if (this.govMounted) this.quietToggleEpoch++;
                  });
                }
              })
              .id('settings.agent.quiet.routine')
          }, (k: string) => 'quiet_routine:' + k)
        }.width('100%').constraintSize({ minHeight: 44 })
      }

      if (this.model.unreadQuietOriginsSupported) {
        Column({ space: Tokens.spaceXs }) {
          Text(tr('unread_quiet_origins'))
            .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontColor(Colors.ink)
          Text(tr('unread_quiet_origins_hint'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
          Flex({ wrap: FlexWrap.Wrap, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
            ForEach(UNREAD_QUIET_ORIGINS.slice(), (origin: string) => {
              Button(tr(this.quietOriginLabelKey(origin)), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .backgroundColor(this.model.unreadQuietOrigins.includes(origin) ? Colors.selectedFilterFill : Colors.control)
                .fontColor(this.model.unreadQuietOrigins.includes(origin) ? Colors.selectedFilterInk : Colors.ink)
                .enabled(this.quietControlsEnabled())
                .accessibilitySelected(this.model.unreadQuietOrigins.includes(origin))
                .onClick(() => {
                  Haptics.selection();
                  void this.model.setUnreadQuietOrigins(toggleUnreadQuietOrigin(this.model.unreadQuietOrigins, origin)).catch(() => {});
                })
                .id('settings.agent.quiet.origin.' + origin)
            }, (origin: string) => 'quiet_origin:' + origin + ':' + String(this.model.unreadQuietOrigins.includes(origin)))
          }.width('100%')
        }.width('100%').alignItems(HorizontalAlign.Start)
      }

      if (this.model.unreadQuietPrefixesSupported) {
        Column({ space: Tokens.spaceXs }) {
          Text(tr('unread_quiet_prefixes'))
            .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontColor(Colors.ink)
          Text(tr('unread_quiet_prefixes_hint'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
          if (this.model.unreadQuietPrefixes.length > 0) {
            Flex({ wrap: FlexWrap.Wrap, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
              ForEach(this.model.unreadQuietPrefixes.slice(), (prefix: string, idx: number) => {
                Button(prefix + ' ×', { type: ButtonType.Capsule })
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .backgroundColor(Colors.control)
                  .fontColor(Colors.ink)
                  .enabled(this.quietControlsEnabled())
                  .accessibilityText(tr('unread_quiet_prefixes_remove').replace('{prefix}', () => prefix))
                  .onClick(() => {
                    Haptics.tap();
                    void this.model.setUnreadQuietPrefixes(
                      this.model.unreadQuietPrefixes.filter((item: string) => item !== prefix)
                    ).catch(() => {});
                  })
                  .id('settings.agent.quiet.prefix.remove.' + String(idx))
              }, (prefix: string, idx: number) => 'quiet_prefix:' + String(idx) + ':' + prefix)
            }.width('100%')
          } else {
            Text(tr('unread_quiet_prefixes_empty'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.tertiary)
          }
          Row({ space: Tokens.spaceXs }) {
            TextInput({ text: this.quietPrefixDraft, placeholder: tr('unread_quiet_prefixes_placeholder') })
              .layoutWeight(1)
              .constraintSize({ minHeight: Tokens.controlTouch })
              .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusControl)
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .enabled(this.quietControlsEnabled())
              .onChange((val: string) => {
                this.quietPrefixDraft = val;
                this.quietPrefixError = '';
              })
              .onSubmit(() => {
                void this.addQuietPrefix();
              })
              .id('settings.agent.quiet.prefix.input')
            Button(tr('unread_quiet_prefixes_add'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .backgroundColor(Colors.action)
              .fontColor(Colors.onAction)
              .enabled(this.quietControlsEnabled() && this.quietPrefixDraft.trim().length > 0)
              .onClick(() => {
                Haptics.tap();
                void this.addQuietPrefix();
              })
              .id('settings.agent.quiet.prefix.add')
          }.width('100%')
          if (this.quietPrefixError) {
            Text(tr(this.quietPrefixError))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
          }
        }.width('100%').alignItems(HorizontalAlign.Start)
      }

      if (this.model.unreadSettleHoursSupported) {
        Column({ space: Tokens.spaceXs }) {
          Text(tr('unread_settle_hours'))
            .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontColor(Colors.ink)
          Text(tr('unread_settle_hours_hint'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
          Flex({ wrap: FlexWrap.Wrap, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
            ForEach(UNREAD_SETTLE_PRESETS.slice(), (hours: number) => {
              Button(this.quietSettleLabel(hours), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .backgroundColor(this.model.unreadSettleHours === hours ? Colors.selectedFilterFill : Colors.control)
                .fontColor(this.model.unreadSettleHours === hours ? Colors.selectedFilterInk : Colors.ink)
                .enabled(this.quietControlsEnabled())
                .accessibilitySelected(this.model.unreadSettleHours === hours)
                .onClick(() => {
                  Haptics.selection();
                  void this.model.setUnreadSettleHours(hours).catch(() => {});
                })
                .id('settings.agent.quiet.settle.' + String(hours))
            }, (hours: number) => 'quiet_settle:' + String(hours) + ':' + String(this.model.unreadSettleHours === hours))
            if (!UNREAD_SETTLE_PRESETS.includes(this.model.unreadSettleHours)) {
              PersonaStatusPill({ tone: 'neutral', label: this.quietSettleLabel(this.model.unreadSettleHours) })
            }
          }.width('100%')
        }.width('100%').alignItems(HorizontalAlign.Start)
      }

      if (this.quietPromoteCandidates().length > 0) {
        Divider().strokeWidth(0.5).color(Colors.divider)
        Column({ space: Tokens.spaceXs }) {
          Text(tr('unread_promote_section'))
            .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontColor(Colors.ink)
          ForEach(this.visibleQuietPromoteCandidates(), (row: ResourceRow) => {
            Row({ space: Tokens.spaceXs }) {
              Text(row.title || row.session || row.id)
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.ink)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .layoutWeight(1)
              Button(
                tr(this.promoteWorkspace.canPromoteUnread(row)
                  ? 'unread_promote_action'
                  : 'unread_unpromote_action'),
                { type: ButtonType.Capsule }
              )
                .constraintSize({ minHeight: Tokens.controlBar })
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .backgroundColor(Colors.control)
                .fontColor(Colors.ink)
                .enabled(this.promoteBusyKey === '' && this.model.connected && !this.model.demo && !this.promoteWorkspace.busy)
                .accessibilityText(
                  tr(this.promoteWorkspace.canPromoteUnread(row)
                    ? 'unread_promote_action'
                    : 'unread_unpromote_action') + ' ' + (row.title || row.session || row.id)
                )
                .onClick(() => {
                  const promote = this.promoteWorkspace.canPromoteUnread(row);
                  Haptics.tap();
                  void this.toggleRowUnreadPromote(row, promote);
                })
            }.width('100%')
          }, (row: ResourceRow) => 'quiet_promote:' + row.key() + ':' + (row.title || '') + ':' + String(this.promoteWorkspace.canPromoteUnread(row)))
          if (this.quietPromoteCandidates().length > 12) {
            Button(
              this.promoteExpanded
                ? tr('collapse')
                : tr('unread_promote_show_all').replace('{count}', String(this.quietPromoteCandidates().length)),
              { type: ButtonType.Capsule }
            )
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .backgroundColor(Colors.control)
              .fontColor(Colors.ink)
              .onClick(() => {
                Haptics.tap();
                this.promoteExpanded = !this.promoteExpanded;
              })
              .id('settings.agent.quiet.promote.expand')
          }
          if (this.promoteError) {
            Text(tr(this.promoteError))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
          }
        }.width('100%').alignItems(HorizontalAlign.Start)
      }
    }
    .width('100%')
    .padding(Tokens.inset)
    .backgroundColor(Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
    .alignItems(HorizontalAlign.Start)
    .id('settings.agent.quiet.card')
  }

  @Builder doneCloseMinutesCard() {
    Column({ space: Tokens.spaceXs }) {
      Text(tr('done_close_title'))
        .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.ink)
      Text(tr('done_close_hint').replace('{max}', String(MAX_DONE_CLOSE_MINUTES)))
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontColor(Colors.secondary)
      Row({ space: Tokens.spaceXs }) {
        TextInput({ text: this.doneCloseDraft, placeholder: '0' })
          .type(InputType.Number)
          .layoutWeight(1)
          .constraintSize({ minHeight: Tokens.controlTouch })
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontFeature(Tokens.tabularNumerals)
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusControl)
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .enabled(this.form.canEditDoneCloseMinutes())
          .onChange((val: string) => {
            this.doneCloseDraft = val;
            this.doneCloseError = '';
          })
          .id('settings.agent.done_close.input')
        Text(tr('done_close_unit'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
        Button(tr('save'), { type: ButtonType.Capsule })
          .constraintSize({ minHeight: Tokens.controlBar })
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .backgroundColor(Colors.action)
          .fontColor(Colors.onAction)
          .enabled(this.form.canEditDoneCloseMinutes() && !this.doneCloseSaving)
          .onClick(() => {
            Haptics.tap();
            void this.saveDoneClose();
          })
          .id('settings.agent.done_close.save')
      }.width('100%')
      if (this.doneCloseError) {
        Text(tr(this.doneCloseError))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.danger)
      }
    }
    .width('100%')
    .padding(Tokens.inset)
    .backgroundColor(Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
    .alignItems(HorizontalAlign.Start)
    .id('settings.agent.done_close.card')
  }

  @Builder inboxAutomationCard() {
    Column({ space: Tokens.spaceS }) {
      Row({ space: Tokens.spaceS }) {
        Column({ space: Tokens.spaceXs }) {
          Text(tr('inbox_automation_title'))
            .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
          if (this.inboxAutomation.available) {
            Text(tr('inbox_automation_summary').replace('{summary}', inboxAutomationCardSummary(this.inboxAutomation.draft)))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
          }
        }.layoutWeight(1).alignItems(HorizontalAlign.Start)
        if (this.inboxAutomation.available) {
          Toggle({ type: ToggleType.Switch, isOn: this.inboxAutomation.draft.enabled })
            .selectedColor(Colors.action)
            .enabled(this.automationControlsEnabled())
            .accessibilityText(tr('inbox_automation_title'))
            .onChange((v: boolean) => {
              if (v !== this.inboxAutomation.draft.enabled) {
                Haptics.selection();
                this.inboxAutomation.setEnabled(v);
              }
            })
            .id('settings.agent.inbox_automation.enabled')
          Button(tr(this.inboxAutoExpanded ? 'collapse' : 'expand'), { type: ButtonType.Capsule })
            .constraintSize({ minHeight: Tokens.controlBar })
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .backgroundColor(Colors.control)
            .fontColor(Colors.ink)
            .onClick(() => {
              Haptics.tap();
              this.inboxAutoExpanded = !this.inboxAutoExpanded;
            })
            .id('settings.agent.inbox_automation.toggle_expand')
        }
      }.width('100%')

      if (this.inboxAutomation.loading && !this.inboxAutomation.available) {
        Text(tr('loading'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
      }

      if (this.inboxAutomation.error) {
        Row({ space: Tokens.spaceS }) {
          Text(tr(this.inboxAutomation.error))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .layoutWeight(1)
          Button(tr('inbox_automation_retry'), { type: ButtonType.Capsule })
            .constraintSize({ minHeight: Tokens.controlBar })
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .backgroundColor(Colors.control)
            .fontColor(Colors.ink)
            .enabled(!this.inboxAutomation.loading && !this.inboxAutomation.submitting && !this.inboxAutomation.reconciling && this.model.connected && !this.model.demo)
            .onClick(() => {
              Haptics.tap();
              void this.inboxAutomation.load(this.model);
            })
            .id('settings.agent.inbox_automation.retry')
        }.width('100%')
      }

      if (this.inboxAutomation.available && this.inboxAutomation.approvalStatus) {
        PersonaStatusPill({
          tone: this.approvalPillTone(this.inboxAutomation.approvalStatus),
          label: this.approvalPillLabel(this.inboxAutomation.approvalStatus)
        })
      }

      if (this.inboxAutomation.available && this.inboxAutoExpanded) {
        Column({ space: Tokens.spaceXs }) {
          Text(tr('inbox_automation_sources_title') + ' (' + String(this.inboxAutomation.draft.sources.length) + ')')
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
          ForEach(this.inboxAutomation.draft.sources, (src: InboxCommandSource) => {
            Row({ space: Tokens.spaceXs }) {
              Text((src.name || src.id) + ' · ' + src.command)
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.ink)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .layoutWeight(1)
              Button(tr('delete'), { type: ButtonType.Normal })
                .buttonStyle(ButtonStyleMode.TEXTUAL)
                .constraintSize({ minHeight: Tokens.controlBar })
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger)
                .enabled(this.automationControlsEnabled())
                .accessibilityText(tr('delete') + ' ' + (src.name || src.id))
                .onClick(() => {
                  Haptics.tap();
                  this.inboxAutomation.removeSource(src.id);
                })
            }.width('100%')
          }, (src: InboxCommandSource) => 'auto_src:' + src.id + ':' + src.name + ':' + src.command + ':' + String(src.enabled))
          Row({ space: Tokens.spaceXs }) {
            TextInput({ text: this.autoSourceName, placeholder: tr('inbox_automation_source_name') })
              .layoutWeight(1)
              .constraintSize({ minHeight: Tokens.controlTouch })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusControl)
              .enabled(this.automationControlsEnabled())
              .onChange((val: string) => {
                this.autoSourceName = val;
                this.autoInlineError = '';
              })
            TextInput({ text: this.autoSourceCmd, placeholder: '/usr/local/bin/...' })
              .layoutWeight(1)
              .constraintSize({ minHeight: Tokens.controlTouch })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusControl)
              .enabled(this.automationControlsEnabled())
              .onChange((val: string) => {
                this.autoSourceCmd = val;
                this.autoInlineError = '';
              })
            Button(tr('inbox_automation_add'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .backgroundColor(Colors.control)
              .fontColor(Colors.ink)
              .enabled(this.automationControlsEnabled() && this.autoSourceCmd.trim().length > 0)
              .onClick(() => {
                const name = this.autoSourceName.trim();
                const command = this.autoSourceCmd;
                const pathErr = validateAbsPath(command);
                if (pathErr) {
                  this.autoInlineError = 'inbox_automation_err_' + pathErr;
                  return;
                }
                const existing = new Set<string>(this.inboxAutomation.draft.sources.map((s: InboxCommandSource) => s.id));
                const id = slugifyAutomationId(name || command, 'src', existing);
                const added = this.inboxAutomation.addSource({
                  id,
                  name: name || command,
                  enabled: true,
                  command,
                  args: [],
                  interval_seconds: INBOX_AUTOMATION_DEFAULT_INTERVAL_SECONDS,
                  timeout_seconds: INBOX_AUTOMATION_DEFAULT_TIMEOUT_SECONDS,
                  format: 'jsonl',
                  tier: 'fyi',
                  tags: []
                });
                if (added) {
                  this.autoSourceName = '';
                  this.autoSourceCmd = '';
                  this.autoInlineError = '';
                }
              })
          }.width('100%')

          Divider().strokeWidth(0.5).color(Colors.divider)

          Text(tr('inbox_automation_scripts_title') + ' (' + String(this.inboxAutomation.draft.scripts.length) + ')')
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
          ForEach(this.inboxAutomation.draft.scripts, (sc: InboxWhitelistedScript) => {
            Row({ space: Tokens.spaceXs }) {
              Text((sc.name || sc.id) + ' · ' + sc.path)
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.ink)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .layoutWeight(1)
              Button(tr('delete'), { type: ButtonType.Normal })
                .buttonStyle(ButtonStyleMode.TEXTUAL)
                .constraintSize({ minHeight: Tokens.controlBar })
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger)
                .enabled(this.automationControlsEnabled())
                .accessibilityText(tr('delete') + ' ' + (sc.name || sc.id))
                .onClick(() => {
                  Haptics.tap();
                  const ok = this.inboxAutomation.removeScript(sc.id);
                  if (!ok) {
                    toastCenter.error(tr('inbox_automation_script_in_use'));
                  } else if (this.autoRuleScriptId === sc.id) {
                    this.autoRuleScriptId = this.resolvedRuleScriptId();
                  }
                })
            }.width('100%')
          }, (sc: InboxWhitelistedScript) => 'auto_sc:' + sc.id + ':' + sc.name + ':' + sc.path)
          Row({ space: Tokens.spaceXs }) {
            TextInput({ text: this.autoScriptName, placeholder: tr('inbox_automation_script_name') })
              .layoutWeight(1)
              .constraintSize({ minHeight: Tokens.controlTouch })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusControl)
              .enabled(this.automationControlsEnabled())
              .onChange((val: string) => {
                this.autoScriptName = val;
                this.autoInlineError = '';
              })
            TextInput({ text: this.autoScriptPath, placeholder: '/usr/local/bin/...' })
              .layoutWeight(1)
              .constraintSize({ minHeight: Tokens.controlTouch })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusControl)
              .enabled(this.automationControlsEnabled())
              .onChange((val: string) => {
                this.autoScriptPath = val;
                this.autoInlineError = '';
              })
            Button(tr('inbox_automation_add'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .backgroundColor(Colors.control)
              .fontColor(Colors.ink)
              .enabled(this.automationControlsEnabled() && this.autoScriptPath.trim().length > 0)
              .onClick(() => {
                const name = this.autoScriptName.trim();
                const path = this.autoScriptPath;
                const pathErr = validateAbsPath(path);
                if (pathErr) {
                  this.autoInlineError = 'inbox_automation_err_' + pathErr;
                  return;
                }
                const existing = new Set<string>(this.inboxAutomation.draft.scripts.map((s: InboxWhitelistedScript) => s.id));
                const id = slugifyAutomationId(name || path, 'script', existing);
                const added = this.inboxAutomation.addScript({
                  id,
                  name: name || path,
                  enabled: true,
                  path,
                  args: [],
                  timeout_seconds: INBOX_AUTOMATION_DEFAULT_TIMEOUT_SECONDS
                });
                if (added) {
                  if (!this.resolvedRuleScriptId() || !this.autoRuleScriptId) this.autoRuleScriptId = id;
                  this.autoScriptName = '';
                  this.autoScriptPath = '';
                  this.autoInlineError = '';
                }
              })
          }.width('100%')

          Divider().strokeWidth(0.5).color(Colors.divider)

          Text(tr('inbox_automation_rules_title') + ' (' + String(this.inboxAutomation.draft.rules.length) + ')')
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
          ForEach(this.inboxAutomation.draft.rules, (r: InboxAutomationRule) => {
            Row({ space: Tokens.spaceXs }) {
              Text(r.source + ' · ' + r.tag + '=' + r.value + ' → ' + r.script_id)
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.ink)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .layoutWeight(1)
              Button(tr('delete'), { type: ButtonType.Normal })
                .buttonStyle(ButtonStyleMode.TEXTUAL)
                .constraintSize({ minHeight: Tokens.controlBar })
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger)
                .enabled(this.automationControlsEnabled())
                .accessibilityText(tr('delete') + ' ' + (r.name || r.id))
                .onClick(() => {
                  Haptics.tap();
                  this.inboxAutomation.removeRule(r.id);
                })
            }.width('100%')
          }, (r: InboxAutomationRule) => 'auto_rule:' + r.id + ':' + r.source + ':' + r.tag + ':' + r.value + ':' + r.script_id)

          if (this.inboxAutomation.draft.scripts.length > 0) {
            Text(tr('inbox_automation_rule_source'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
            Flex({ wrap: FlexWrap.Wrap, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
              ForEach(INBOX_AUTOMATION_RULE_SOURCES.slice(), (srcKey: string) => {
                Button(srcKey, { type: ButtonType.Capsule })
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .backgroundColor(this.autoRuleSource === srcKey ? Colors.selectedFilterFill : Colors.control)
                  .fontColor(this.autoRuleSource === srcKey ? Colors.selectedFilterInk : Colors.ink)
                  .enabled(this.automationControlsEnabled())
                  .onClick(() => {
                    Haptics.selection();
                    this.autoRuleSource = srcKey;
                  })
              }, (srcKey: string) => 'auto_rsrc:' + srcKey + ':' + String(this.autoRuleSource === srcKey))
            }.width('100%')

            Text(tr('inbox_automation_rule_tag'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
            Flex({ wrap: FlexWrap.Wrap, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
              ForEach(INBOX_AUTOMATION_TAG_KEYS.slice(), (tagKey: string) => {
                Button(tagKey, { type: ButtonType.Capsule })
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .backgroundColor(this.autoRuleTag === tagKey ? Colors.selectedFilterFill : Colors.control)
                  .fontColor(this.autoRuleTag === tagKey ? Colors.selectedFilterInk : Colors.ink)
                  .enabled(this.automationControlsEnabled())
                  .onClick(() => {
                    Haptics.selection();
                    this.autoRuleTag = tagKey;
                  })
              }, (tagKey: string) => 'auto_rtag:' + tagKey + ':' + String(this.autoRuleTag === tagKey))
            }.width('100%')

            Text(tr('inbox_automation_rule_script'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
            Flex({ wrap: FlexWrap.Wrap, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
              ForEach(this.inboxAutomation.draft.scripts, (sc: InboxWhitelistedScript) => {
                Button(sc.name || sc.id, { type: ButtonType.Capsule })
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .backgroundColor(this.resolvedRuleScriptId() === sc.id ? Colors.selectedFilterFill : Colors.control)
                  .fontColor(this.resolvedRuleScriptId() === sc.id ? Colors.selectedFilterInk : Colors.ink)
                  .enabled(this.automationControlsEnabled())
                  .onClick(() => {
                    Haptics.selection();
                    this.autoRuleScriptId = sc.id;
                  })
              }, (sc: InboxWhitelistedScript) => 'auto_rpick:' + sc.id + ':' + sc.name + ':' + String(this.resolvedRuleScriptId() === sc.id))
            }.width('100%')
          }

          Row({ space: Tokens.spaceXs }) {
            TextInput({ text: this.autoRuleValue, placeholder: tr('inbox_automation_rule_value') })
              .layoutWeight(1)
              .constraintSize({ minHeight: Tokens.controlTouch })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusControl)
              .enabled(this.automationControlsEnabled())
              .onChange((val: string) => {
                this.autoRuleValue = val;
                this.autoInlineError = '';
              })
            Button(tr('inbox_automation_add'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .backgroundColor(Colors.control)
              .fontColor(Colors.ink)
              .enabled(this.automationControlsEnabled() && this.resolvedRuleScriptId().length > 0 && this.autoRuleValue.trim().length > 0)
              .onClick(() => {
                const value = this.autoRuleValue.trim();
                const scriptId = this.resolvedRuleScriptId();
                if (!value || !scriptId) return;
                const existing = new Set<string>(this.inboxAutomation.draft.rules.map((r: InboxAutomationRule) => r.id));
                const added = this.inboxAutomation.addRule({
                  id: slugifyAutomationId(value, 'rule', existing),
                  name: value,
                  source: this.autoRuleSource,
                  tag: this.autoRuleTag,
                  value,
                  script_id: scriptId
                });
                if (added) {
                  this.autoRuleValue = '';
                  this.autoInlineError = '';
                }
              })
          }.width('100%')

          if (this.autoInlineError) {
            Text(tr(this.autoInlineError))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
          } else if (this.inboxAutomation.validationProblem) {
            Text(this.formatValidationProblem(this.inboxAutomation.validationProblem))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
          }

          Row({ space: Tokens.spaceS }) {
            Text(tr('inbox_automation_pending_changes').replace('{count}', String(computeInboxAutomationDiffs(this.inboxAutomation.committed, this.inboxAutomation.draft).length)))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .layoutWeight(1)
            Button(tr('inbox_automation_reset'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .backgroundColor(Colors.control)
              .fontColor(Colors.ink)
              .enabled(this.automationControlsEnabled())
              .onClick(() => {
                if (this.inboxAutomation.resetDraft()) {
                  this.autoRuleScriptId = this.resolvedRuleScriptId();
                  this.autoInlineError = '';
                }
              })
            Button(tr('inbox_automation_submit'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .backgroundColor(Colors.action)
              .fontColor(Colors.onAction)
              .enabled(this.inboxAutomation.canSubmitDraft() && this.model.connected && !this.model.demo)
              .onClick(() => {
                Haptics.tap();
                void this.inboxAutomation.submit(this.model);
              })
              .id('settings.agent.inbox_automation.submit')
          }.width('100%')

          if (this.inboxAutomation.audit.length > 0) {
            Divider().strokeWidth(0.5).color(Colors.divider)
            Text(tr('inbox_automation_audit_title'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
            ForEach(this.inboxAutomation.audit.slice(0, 5), (entry: InboxAutomationAuditEntry) => {
              Text((entry.ok ? '✓ ' : '✗ ') + (entry.ref_name || entry.ref_id) + (entry.verdict ? ' · ' + entry.verdict : '') + (entry.at ? ' · ' + entry.at : ''))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(entry.ok ? Colors.secondary : Colors.danger)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .width('100%')
            }, (entry: InboxAutomationAuditEntry) => 'auto_audit:' + entry.id)
          }
        }.width('100%').alignItems(HorizontalAlign.Start)
      }
    }
    .width('100%')
    .padding(Tokens.inset)
    .backgroundColor(Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
    .alignItems(HorizontalAlign.Start)
    .id('settings.agent.inbox_automation.card')
  }

  private currentOrchestrationPolicy():string { return Wire.text(this.form.data, 'orchestration_policy'); }

  private currentDeliveryGate():string {
    return normalizeDeliveryGate(Wire.text(this.form.data, 'delivery_gate')) || 'merged';
  }

  private effectiveGitHubAuthStatus():NormalizedGitHubAuthStatus | null {
    return resolveEffectiveGitHubAuthStatus(this.form.data, this.githubAuthFallback);
  }

  private async maybeLoadGitHubAuthFallback():Promise<void> {
    if (!this.govMounted || (!this.model.connected && !this.model.demo) || this.page !== 'phone_agent_followup') return;
    if (typeof this.form.data['delivery_gate'] !== 'string' || Wire.has(this.form.data, 'github_auth_status')) {
      return;
    }
    const manager = this.activeManager();
    const requestKey = JSON.stringify([this.model.scope(), manager, this.form.data['delivery_gate']]);
    if (requestKey === this.lastGithubAuthKey) return;
    this.lastGithubAuthKey = requestKey;
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const seq = ++this.githubAuthSeq;
    try {
      const res = await owner.repo().call(
        GITHUB_CONNECTOR_AUTH_PATH,
        'GET',
        {},
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        managerHeader(manager)
      );
      if (!this.govMounted || seq !== this.githubAuthSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      this.githubAuthFallback = githubAuthStatusFromConnector(res);
    } catch (_) {
      if (!this.govMounted || seq !== this.githubAuthSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      this.githubAuthFallback = null;
    }
  }

  private deliveryGateSelectItems():SelectOption[] {
    return DELIVERY_GATE_MODES.map((mode:string):SelectOption => ({
      value: tr(deliveryGateLabelKey(mode))
    } as SelectOption));
  }

  private async saveDeliveryGate(nextGate:string):Promise<void> {
    if (this.deliveryGateSaving || (!this.model.connected && !this.model.demo)) return;
    if (nextGate === this.currentDeliveryGate()) return;
    const manager = this.activeManager();
    this.deliveryGateSaving = true;
    this.deliveryGateError = '';
    try {
      const res = await this.model.repo().call(
        assistantProfilePathForManager(manager),
        'PUT',
        buildDeliveryGatePayload(nextGate),
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        managerHeader(manager)
      );
      if (!this.govMounted) return;
      const echoed = normalizeDeliveryGate(Wire.text(res, 'delivery_gate'));
      if (echoed !== nextGate) {
        this.deliveryGateError = tr('delivery_gate_unconfirmed');
        return;
      }
      this.form.data = res;
      settingsV2StateStore.ingestAssistantRecord(this.model, res);
      this.model.refreshAssistantSettings().catch(() => undefined);
      toastCenter.success(tr('saved'));
    } catch (err) {
      if (!this.govMounted) return;
      this.deliveryGateError = trError(err instanceof Error ? err.message : String(err));
    } finally {
      if (this.govMounted) this.deliveryGateSaving = false;
    }
  }

  private async saveAutopullIdleDirections(nextValue:boolean):Promise<void> {
    if (this.autopullSaving || !this.model.connected || this.model.demo) return;
    const manager = this.activeManager();
    this.autopullSaving = true;
    this.autopullError = '';
    try {
      const res = await this.model.repo().call(
        assistantProfilePathForManager(manager),
        'PUT',
        buildAutopullIdleDirectionsPayload(nextValue),
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        managerHeader(manager)
      );
      if (!this.govMounted) return;
      this.form.data = res;
      settingsV2StateStore.ingestAssistantRecord(this.model, res);
      this.model.refreshAssistantSettings().catch(() => undefined);
      toastCenter.success(tr('saved'));
    } catch (err) {
      if (!this.govMounted) return;
      if (err instanceof HttpFailure) {
        const kind = classifyAutonomyAuditError(err.status, err.code || '', err.rawBody || '');
        const key = autonomyAuditErrorKey(kind);
        if (kind !== 'failed' && key) {
          this.autopullError = tr(key);
        } else if (err.userMessage) {
          this.autopullError = err.userMessage;
        } else {
          const translated = err.code ? trError(err.code) : '';
          this.autopullError = translated && translated !== tr('failed') ? translated : tr('autonomy_error_failed');
        }
      } else {
        this.autopullError = trError(err instanceof Error ? err.message : String(err));
      }
    } finally {
      if (this.govMounted) this.autopullSaving = false;
    }
  }

  @Builder autonomyAuditSheetBuilder() {
    AutonomyAuditSheet({
      model: this.model,
      managerOverride: this.activeManager(),
      onClose: () => { this.autonomyAuditOpen = false; }
    })
  }

  private async loadReadSettings():Promise<void> {
    if (!this.govMounted || !this.model.connected || this.model.demo) return;
    let repo: HubRepository;
    try { repo = this.model.repo(); } catch (_) { return; }
    this.readSettingsLoading = true;
    this.readSettingsUnsupported = false;
    this.readSettingsError = '';
    try {
      const res = await repo.call('/api/v1/read-settings', 'GET');
      if (!this.govMounted) return;
      this.readSettings = parseReadSettingsResponse(res);
    } catch (err) {
      if (!this.govMounted) return;
      if (err instanceof HttpFailure && err.status === 404) {
        this.readSettingsUnsupported = true;
      } else {
        this.readSettingsError = trError(err instanceof Error ? err.message : String(err));
      }
    } finally {
      if (this.govMounted) this.readSettingsLoading = false;
    }
  }

  private async saveManualMarkRead(nextManual:boolean):Promise<void> {
    if (this.readSettingsSaving || this.readSettingsUnsupported || !this.readSettings.can_write || !this.model.connected || this.model.demo) return;
    const prev = this.readSettings.manual;
    this.readSettingsSaving = true;
    this.readSettingsError = '';
    this.readSettings = { manual: nextManual, can_write: this.readSettings.can_write };
    try {
      const res = await this.model.repo().call(
        '/api/v1/read-settings',
        'PUT',
        buildReadSettingsUpdatePayload(nextManual)
      );
      if (!this.govMounted) return;
      this.readSettings = parseReadSettingsResponse(res);
      toastCenter.success(tr('saved'));
    } catch (err) {
      if (!this.govMounted) return;
      this.readSettings = { manual: prev, can_write: this.readSettings.can_write };
      this.readSettingsError = trError(err instanceof Error ? err.message : String(err));
    } finally {
      if (this.govMounted) this.readSettingsSaving = false;
    }
  }

  private async applyOrchestrationPolicy(target:OrchestrationPolicyTier, confirmAutonomous:boolean = false):Promise<void> {
    if (this.policySaving || !this.model.connected || this.model.demo) return;
    const manager = this.activeManager();
    this.policySaving = true;
    this.policyError = '';
    try {
      const res = await this.model.repo().call(
        assistantProfilePathForManager(manager),
        'PUT',
        buildOrchestrationPolicyPayload(target, confirmAutonomous),
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        managerHeader(manager)
      );
      if (!this.govMounted) return;
      this.form.data = res;
      this.autonomousConfirmOpen = false;
      settingsV2StateStore.ingestAssistantRecord(this.model, res);
      this.model.refreshAssistantSettings().catch(() => undefined);
      toastCenter.success(tr('saved'));
    } catch (err) {
      if (!this.govMounted) return;
      if (err instanceof HttpFailure && isAutonomousConfirmationRequiredError(err.status, err.code)) {
        this.policyError = tr('orchestration_autonomous_unconfirmed');
        this.autonomousConfirmOpen = true;
      } else {
        this.policyError = trError(err instanceof Error ? err.message : String(err));
      }
    } finally {
      if (this.govMounted) this.policySaving = false;
    }
  }

  private async savePromptSlim(field:string, on:boolean):Promise<void> {
    if (this.promptSlimSaving || this.policySaving || !this.model.connected || this.model.demo) return;
    const manager = this.activeManager();
    this.promptSlimSaving = field;
    this.promptSlimError = '';
    try {
      const res = await this.model.repo().call(
        assistantProfilePathForManager(manager),
        'PUT',
        buildPromptSlimPayload(field, on),
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        managerHeader(manager)
      );
      if (!this.govMounted) return;
      this.form.data = res;
      settingsV2StateStore.ingestAssistantRecord(this.model, res);
      this.model.refreshAssistantSettings().catch(() => undefined);
      toastCenter.success(tr('saved'));
    } catch (err) {
      if (!this.govMounted) return;
      this.promptSlimError = trError(err instanceof Error ? err.message : String(err));
    } finally {
      if (this.govMounted) this.promptSlimSaving = '';
    }
  }

  private onSelectOrchestrationTier(tier:OrchestrationPolicyTier):void {
    if (!orchestrationTierChangeNeeded(this.currentOrchestrationPolicy(), tier) || this.policySaving) return;
    Haptics.tap();
    if (requiresAutonomousConfirmation(tier)) {
      this.policyError = '';
      this.autonomousConfirmOpen = true;
      return;
    }
    void this.applyOrchestrationPolicy(tier, false);
  }

  @Builder private autonomousConfirmSheetBuilder() {
    Column({ space: Tokens.spaceM }) {
      PersonaSheetHeader({
        title: tr('orchestration_autonomous_confirm_title'),
        closeIdentity: 'settings.agent.orchestration.autonomous.close',
        onClose: () => { this.autonomousConfirmOpen = false; }
      })

      Column({ space: Tokens.spaceM }) {
        if (this.policyError) {
          Text(this.policyError)
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .padding(Tokens.spaceM)
            .width('100%')
            .backgroundColor(Colors.dangerWash)
            .borderRadius(Tokens.radiusCard)
        }

        Text(tr('orchestration_autonomous_confirm_intro'))
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink)
          .width('100%')

        Column({ space: Tokens.spaceS }) {
          Text('• ' + tr('orchestration_autonomous_boundary_physical'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')
          Text('• ' + tr('orchestration_autonomous_boundary_owner_only'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')
          Text('• ' + tr('orchestration_autonomous_boundary_downgrade'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')
        }
        .width('100%')
        .padding(Tokens.spaceM)
        .backgroundColor(Colors.card(true))
        .borderRadius(Tokens.radiusCard)

        Row({ space: Tokens.spaceS }) {
          Button(tr('cancel'), { type: ButtonType.Capsule })
            .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
            .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .layoutWeight(1)
            .constraintSize({ minHeight: Tokens.controlBar })
            .onClick(() => {
              Haptics.tap();
              this.autonomousConfirmOpen = false;
            })
          Button(this.policySaving ? tr('saving') : tr('orchestration_autonomous_confirm_action'), { type: ButtonType.Capsule })
            .attributeModifier(ButtonStyles.primaryFor(this.environment.isCompactSlab))
            .fontSize(Tokens.typeSize('buttonPrimary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonPrimary'))
            .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .layoutWeight(1)
            .constraintSize({ minHeight: Tokens.controlBar })
            .enabled(!this.policySaving)
            .accessibilityText(tr('orchestration_autonomous_confirm_action'))
            .onClick(() => {
              Haptics.tap();
              void this.applyOrchestrationPolicy('autonomous', true);
            })
            .id('settings.agent.orchestration.autonomous.confirm')
        }
        .width('100%')
      }
      .width('100%')
      .padding({ left: PhoneStyle.page, right: PhoneStyle.page, bottom: Tokens.spaceXl })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
  }

  @Computed get machines():ResourceRow[] { return this.form.machines(this.model); }
  @Computed get options():Record<string,Object>[] { return Wire.rows(this.form.data,'settings'); }
  @Computed get rules():Record<string,Object>[] { return Wire.rows(this.form.data,'rules'); }
  @Computed get follow():string[] { return Object.keys(FOLLOW_FIELDS).filter((key:string) => typeof this.form.data[key] === 'boolean' && (!this.model.demo || !isGovernanceGuardField(key)) && (!this.model.demo || key !== 'main_background_to_notifications')); }
  private canEdit():boolean { return this.model.connected && !this.form.saving && !this.form.loading && !this.form.error && (this.page!=='phone_agent_folders' || Wire.bool(this.form.data,'supports_expected_rules')); }
  private canEditFollowKey(key:string):boolean {
    return this.canEdit() && ((!isGovernanceGuardField(key) && key !== 'main_background_to_notifications') || (!this.model.demo && isAssistantProfileOwnerEditable(this.form.data, this.activeManager())));
  }
  private save(key:string,value:Object):void {
    void this.form.setOption(key,value).then((ok:boolean) => {
      if (!ok || !this.govMounted || this.page !== 'phone_agent_followup') return;
      if (isGovernanceGuardField(key) || key === 'main_background_to_notifications') {
        settingsV2StateStore.ingestAssistantRecord(this.model, this.form.data);
        toastCenter.success(tr('saved'));
      }
    }).catch(() => undefined);
  }

  @Builder separator() { Divider().strokeWidth(0.5).color(Colors.divider).margin({left:15}) }
  private inputHeight():number { return Math.max(40,Math.ceil(24*Math.min(this.environment.fontScale,Tokens.interfaceScaleFor(17)))+10); }
  @Builder machinePicker() {
    Select(this.machines.map((r:ResourceRow) => ({value:r.title || r.id} as SelectOption)))
      .attributeModifier(SelectStyles.inline)
      .value(this.machines.find((r:ResourceRow) => r.id===this.form.machine)?.title || this.form.machine)
      .constraintSize({maxWidth:'100%',minHeight:this.inputHeight()}).enabled(!this.form.saving && this.machines.length>0)
      .onSelect((index:number) => { if(this.machines[index]) this.open(this.machines[index].id); }).id('settings.agent.machine')
  }
  @Builder machineSelector() {
    if (this.environment.fontScale >= 1.35) Column({space:5}) {
      Text(tr('machines'))
        .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.ink)
      this.machinePicker()
    }.width('100%').alignItems(HorizontalAlign.Start).padding({left:15,right:12,top:8,bottom:8}).backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
    else Row({space:10}) {
      Text(tr('machines'))
        .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.ink).layoutWeight(1)
      this.machinePicker()
    }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:5,bottom:5})
      .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
  }
  @Builder optionAction(row:Record<string,Object>) {
    if (Wire.text(row,'type')==='bool') Toggle({type:ToggleType.Switch,isOn:agentSettingValue(row)===true})
      .selectedColor(Colors.action).enabled(this.canEdit())
      .onChange((v:boolean) => this.save(Wire.text(row,'key'),v)).id('settings.agent.option.'+Wire.text(row,'key'))
    else if (Wire.text(row,'type')==='enum') Select(Wire.strings(row,'options').map((v:string) => ({value:v} as SelectOption)))
      .attributeModifier(SelectStyles.inline)
      .constraintSize({maxWidth:'100%',minHeight:this.inputHeight()}).value(String(agentSettingValue(row)??'')).enabled(this.canEdit())
      .onSelect((_index:number,v:string) => this.save(Wire.text(row,'key'),v)).id('settings.agent.option.'+Wire.text(row,'key'))
    else if (Wire.text(row,'type')==='string' && !this.textDraft.isEditing(this.textTarget(),Wire.text(row,'key')))
      Button(String(agentSettingValue(row)??'') || tr('edit'),{buttonStyle:ButtonStyleMode.TEXTUAL})
        .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('buttonSecondary'))
        .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
        .constraintSize({maxWidth:'100%',minHeight:this.inputHeight()})
        .fontColor(Colors.link).enabled(this.canEdit()).onClick(() => { this.textDraft.begin(this.textTarget(),Wire.text(row,'key'),String(agentSettingValue(row)??'')); })
        .id('settings.agent.option.'+Wire.text(row,'key'))
  }
  @Builder option(row:Record<string,Object>) {
    Column({space:5}) {
      if (this.environment.fontScale >= 1.35 && Wire.text(row,'type')!=='bool') Column({space:5}) {
        Text(Wire.text(row,'title') || Wire.text(row,'key'))
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink)
        this.optionAction(row)
      }.width('100%').alignItems(HorizontalAlign.Start)
      else Row({space:8}) {
        Text(Wire.text(row,'title') || Wire.text(row,'key'))
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink).layoutWeight(1)
        this.optionAction(row)
      }.width('100%')
      if (this.textDraft.isEditing(this.textTarget(),Wire.text(row,'key'))) Row({space:6}) {
        TextInput({text:this.textDraft.text})
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .placeholderFont({size:Tokens.cappedFontVp('bodyUi', this.environment.fontScale, this.environment.isCompactSlab)})
          .constraintSize({minHeight:this.inputHeight()}).layoutWeight(1).onChange((value:string) => this.textDraft.edit(value))
          .id('settings.agent.option.editor')
        Button(tr('save'),{buttonStyle:ButtonStyleMode.TEXTUAL})
          .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .constraintSize({minHeight:this.inputHeight()}).enabled(this.canEdit())
          .onClick(() => this.textDraft.save(this.form,this.textTarget())).id('settings.agent.option.save')
      }.width('100%')
      if (Wire.text(row,'detail')) Text(Wire.text(row,'detail'))
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontColor(Colors.secondary).width('100%')
    }.width('100%').alignItems(HorizontalAlign.Start).padding({left:15,right:12,top:8,bottom:8})
  }

  private toggleSwitchAllExpanded(): void {
    Haptics.tap();
    const next = !this.switchAllExpanded;
    this.switchAllExpanded = next;
    if (next) {
      void this.switchAllModel.loadAll(this.model, false);
    } else {
      this.switchAllModel.close();
    }
  }

  private switchAllPinnedBadgeText(): string {
    const dirs = this.switchAllModel.pinnedDirectionsCount;
    const convs = this.switchAllModel.pinnedConversationsCount;
    if (dirs <= 0 && convs <= 0) return '';
    if (dirs > 0 && convs > 0) {
      return tr('wave61_switch_all_pinned_both')
        .replace('{dirs}', String(dirs))
        .replace('{convs}', String(convs));
    }
    if (dirs > 0) {
      return tr('wave61_switch_all_pinned_dirs').replace('{dirs}', String(dirs));
    }
    return tr('wave61_switch_all_pinned_convs').replace('{convs}', String(convs));
  }

  private switchAllSourceStatusText(src: ModelSwitchSource): string {
    const parts: string[] = [];
    if (src.health !== 'ok') {
      if (src.healthNote) {
        parts.push(src.healthNote);
      } else if (src.health === 'limited') {
        parts.push(tr('wave61_health_limited'));
      } else if (src.health === 'down') {
        parts.push(tr('wave61_health_down'));
      } else {
        parts.push(tr('wave61_health_unknown'));
      }
    }
    if (src.quotaLeftPercent !== undefined) {
      parts.push(tr('wave61_quota_left').replace('{pct}', String(src.quotaLeftPercent)));
    }
    return parts.join(' · ');
  }

  private isSwitchAllBalancedPicked(provider: string): boolean {
    return this.switchAllModel.balancedPicks.some((p: ModelSwitchBalancedPick) => p.provider === provider);
  }

  private resolveSwitchAllMessage(code: string): string {
    if (!code) return '';
    if (code === 'request_failed' || code.startsWith('wave61_')) return tr(code);
    return code;
  }

  private async refreshSwitchAllCatalog(): Promise<void> {
    await this.switchAllModel.loadCatalogMeta(this.model);
    this.model.refreshAssistantSettings().catch(() => undefined);
  }

  private runSwitchAllPreview(): void {
    Haptics.tap();
    void this.switchAllModel.runPreview(
      this.model,
      this.switchAllModel.inheritanceRevision,
      async (): Promise<void> => { await this.refreshSwitchAllCatalog(); }
    );
  }

  private runSwitchAllApply(): void {
    Haptics.tap();
    void this.switchAllModel.runApply(
      this.model,
      this.switchAllModel.previewRevision,
      async (): Promise<void> => { await this.refreshSwitchAllCatalog(); }
    ).then((ok: boolean) => {
      if (ok) {
        toastCenter.success(tr('wave61_switch_all_applied'));
      } else if (this.switchAllModel.applyError) {
        toastCenter.error(this.resolveSwitchAllMessage(this.switchAllModel.applyError));
      }
    });
  }

  private runSwitchAllUndo(): void {
    Haptics.tap();
    void this.switchAllModel.runUndo(
      this.model,
      async (): Promise<void> => { await this.refreshSwitchAllCatalog(); }
    ).then((ok: boolean) => {
      if (ok) {
        toastCenter.success(tr('wave61_switch_all_undone'));
      } else if (this.switchAllModel.undoError) {
        toastCenter.error(this.resolveSwitchAllMessage(this.switchAllModel.undoError));
      }
    });
  }

  private toggleSwitchAllPinForLead(row: ModelSwitchDirectionLeadRow): void {
    Haptics.tap();
    if (row.pin !== null) {
      void this.switchAllModel.clearDirectionPin(this.model, row.directionId, row.ownerGeneration);
      return;
    }
    const target = this.switchAllModel.eligibleSelectedPinTarget();
    if (!target) return;
    void this.switchAllModel.saveDirectionPin(
      this.model,
      row.directionId,
      target.provider,
      this.switchAllModel.model,
      this.switchAllModel.effort,
      row.ownerGeneration
    );
  }

  @Builder
  private modelSwitchAllCard() {
    Column({ space: Tokens.spaceM }) {
      Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
        Row({ space: Tokens.gap }) {
          Column({ space: 2 }) {
            Text(tr('wave61_switch_all_title'))
              .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
            Text(this.switchAllPinnedBadgeText() || tr('wave61_switch_all_summary'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
          }
          .alignItems(HorizontalAlign.Start)
          .layoutWeight(1)

          SymbolGlyph(this.switchAllExpanded ? Symbols.down : Symbols.expand)
            .fontSize('14vp')
            .fontColor([Colors.secondary])
            .accessibilityLevel('no')
        }
        .width('100%')
      }
      .padding(0)
      .backgroundColor(Color.Transparent)
      .constraintSize({ minHeight: Tokens.touch })
      .width('100%')
      .onClick(() => this.toggleSwitchAllExpanded())
      .id('settings.model_switch_all.toggle')

      if (!this.switchAllExpanded && (this.switchAllModel.applied !== null || this.switchAllModel.undone || this.switchAllModel.undoError !== '' || this.switchAllModel.applyError !== '')) {
        Column({ space: Tokens.spaceXs }) {
          if (this.switchAllModel.applied !== null || this.switchAllModel.undone) {
            Row({ space: Tokens.gap }) {
              Text(tr(this.switchAllModel.undone ? 'wave61_switch_all_undone' : 'wave61_switch_all_applied'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.positive)
                .layoutWeight(1)
              if (this.switchAllModel.canUndo()) {
                Button(tr('wave61_switch_all_undo'), { type: ButtonType.Capsule })
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .backgroundColor(Colors.control)
                  .fontColor(Colors.ink)
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .onClick(() => this.runSwitchAllUndo())
                  .id('settings.model_switch_all.undo_collapsed')
              }
            }
            .width('100%')
          }
          if (this.switchAllModel.applyError) {
            Text(this.resolveSwitchAllMessage(this.switchAllModel.applyError))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
              .width('100%')
              .id('settings.model_switch_all.apply_error_collapsed')
          }
          if (this.switchAllModel.undoError) {
            Text(this.resolveSwitchAllMessage(this.switchAllModel.undoError))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
              .width('100%')
              .id('settings.model_switch_all.undo_error_collapsed')
          }
        }.width('100%').alignItems(HorizontalAlign.Start)
      }

      if (this.switchAllExpanded) {
        if (this.switchAllModel.loadingSources && !this.switchAllModel.sourcesLoaded) {
          Row({ space: Tokens.gap }) {
            LoadingProgress().width(16).height(16).color(Colors.secondary)
            Text(tr('loading'))
              .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary)
          }.width('100%')
        } else if (!this.switchAllModel.sourcesLoaded) {
          Column({ space: Tokens.spaceS }) {
            Text(this.resolveSwitchAllMessage(this.switchAllModel.error || 'request_failed'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
              .width('100%')
            Button(tr('retry'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .backgroundColor(Colors.control)
              .fontColor(Colors.ink)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .onClick(() => {
                void this.switchAllModel.loadCatalogMeta(this.model);
                void this.switchAllModel.loadAll(this.model, true);
              })
              .id('settings.model_switch_all.retry_sources')
          }.width('100%').alignItems(HorizontalAlign.Start)
        } else {
          if (this.switchAllModel.balancedSupported) {
            Row({ space: Tokens.gap }) {
              Button(tr('wave61_switch_all_mode_single'), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(this.switchAllModel.mode === 'single' ? Colors.action : Colors.control)
                .fontColor(this.switchAllModel.mode === 'single' ? Colors.onAction : Colors.ink)
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .enabled(!this.switchAllModel.choicesLocked())
                .onClick(() => this.switchAllModel.setMode('single'))
                .id('settings.model_switch_all.mode.single')
              Button(tr('wave61_switch_all_mode_balanced'), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(this.switchAllModel.mode === 'balanced' ? Colors.action : Colors.control)
                .fontColor(this.switchAllModel.mode === 'balanced' ? Colors.onAction : Colors.ink)
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .enabled(!this.switchAllModel.choicesLocked())
                .onClick(() => this.switchAllModel.setMode('balanced'))
                .id('settings.model_switch_all.mode.balanced')
            }.width('100%')
          }

          Column({ space: Tokens.spaceXs }) {
            Text(tr(this.switchAllModel.isBalanced() ? 'wave61_switch_all_balanced_hint' : 'wave61_switch_all_source_label'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
            Flex({
              wrap: FlexWrap.Wrap,
              alignItems: ItemAlign.Center,
              alignContent: FlexAlign.Center,
              space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) }
            }) {
              ForEach(this.switchAllModel.sources, (src: ModelSwitchSource) => {
                Button(
                  this.switchAllSourceStatusText(src) ? src.name + ' · ' + this.switchAllSourceStatusText(src) : src.name,
                  { type: ButtonType.Capsule }
                )
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                  .backgroundColor((this.switchAllModel.isBalanced() ? this.isSwitchAllBalancedPicked(src.provider) : this.switchAllModel.provider === src.provider) ? Colors.action : Colors.control)
                  .fontColor((this.switchAllModel.isBalanced() ? this.isSwitchAllBalancedPicked(src.provider) : this.switchAllModel.provider === src.provider) ? Colors.onAction : Colors.ink)
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .enabled(!this.switchAllModel.choicesLocked())
                  .onClick(() => {
                    Haptics.selection();
                    if (this.switchAllModel.isBalanced()) {
                      this.switchAllModel.toggleBalancedSource(src.provider);
                    } else {
                      this.switchAllModel.pickSource(src.provider);
                    }
                  })
                  .id('settings.model_switch_all.source.' + src.provider)
              }, (src: ModelSwitchSource) => src.provider + ':' + src.health + ':' + (this.switchAllModel.isBalanced() ? (this.isSwitchAllBalancedPicked(src.provider) ? 'b1' : 'b0') : (this.switchAllModel.provider === src.provider ? 's1' : 's0')))
            }.width('100%')
          }.alignItems(HorizontalAlign.Start).width('100%')

          if (!this.switchAllModel.isBalanced() && this.switchAllModel.availableModels().length > 0) {
            Column({ space: Tokens.spaceXs }) {
              Text(tr('model'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
              Flex({
                wrap: FlexWrap.Wrap,
                alignItems: ItemAlign.Center,
                alignContent: FlexAlign.Center,
                space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) }
              }) {
                Button(tr('rm_default_row'), { type: ButtonType.Capsule })
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                  .backgroundColor(this.switchAllModel.model === '' ? Colors.action : Colors.control)
                  .fontColor(this.switchAllModel.model === '' ? Colors.onAction : Colors.ink)
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .enabled(!this.switchAllModel.choicesLocked())
                  .onClick(() => this.switchAllModel.pickModel(''))
                ForEach(this.switchAllModel.availableModels(), (m: ModelSwitchSourceModel) => {
                  Button(m.name || m.id, { type: ButtonType.Capsule })
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                    .backgroundColor(this.switchAllModel.model === m.id ? Colors.action : Colors.control)
                    .fontColor(this.switchAllModel.model === m.id ? Colors.onAction : Colors.ink)
                    .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .enabled(!this.switchAllModel.choicesLocked())
                    .onClick(() => this.switchAllModel.pickModel(m.id))
                }, (m: ModelSwitchSourceModel) => m.id + ':' + (this.switchAllModel.model === m.id ? '1' : '0'))
              }.width('100%')
            }.alignItems(HorizontalAlign.Start).width('100%')
          }

          if (!this.switchAllModel.isBalanced() && this.switchAllModel.availableEfforts().length > 0) {
            Row({ space: Tokens.spaceXs }) {
              Button(tr('rm_effort_default'), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .backgroundColor(this.switchAllModel.effort === '' ? Colors.action : Colors.control)
                .fontColor(this.switchAllModel.effort === '' ? Colors.onAction : Colors.ink)
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .enabled(!this.switchAllModel.choicesLocked())
                .onClick(() => this.switchAllModel.pickEffort(''))
              ForEach(this.switchAllModel.availableEfforts(), (ef: string) => {
                Button(ef, { type: ButtonType.Capsule })
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .backgroundColor(this.switchAllModel.effort === ef ? Colors.action : Colors.control)
                  .fontColor(this.switchAllModel.effort === ef ? Colors.onAction : Colors.ink)
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .enabled(!this.switchAllModel.choicesLocked())
                  .onClick(() => this.switchAllModel.pickEffort(ef))
              }, (ef: string) => ef + ':' + (this.switchAllModel.effort === ef ? '1' : '0'))
            }.width('100%')
          }

          if (this.switchAllModel.backgroundOptInSupported) {
            Row({ space: Tokens.gap }) {
              Text(tr('wave61_switch_all_include_background'))
                .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.ink)
                .layoutWeight(1)
              Toggle({ type: ToggleType.Switch, isOn: this.switchAllModel.includeBackground })
                .enabled(!this.switchAllModel.choicesLocked())
                .onChange((isOn: boolean) => this.switchAllModel.setIncludeBackground(isOn))
                .id('settings.model_switch_all.include_background')
            }.width('100%').constraintSize({ minHeight: Tokens.touch })
          }

          if (this.switchAllModel.needsLegacyBackgroundConfirmation()) {
            Row({ space: Tokens.gap }) {
              Text(tr('wave61_switch_all_legacy_bg_confirm'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.needs)
                .layoutWeight(1)
              Toggle({ type: ToggleType.Switch, isOn: this.switchAllModel.legacyBackgroundConfirmed })
                .enabled(!this.switchAllModel.choicesLocked())
                .onChange((isOn: boolean) => this.switchAllModel.confirmLegacyBackgroundSwitch(isOn))
                .id('settings.model_switch_all.legacy_bg_confirm')
            }
            .width('100%')
            .padding(Tokens.spaceSm)
            .backgroundColor(Colors.needsWash)
            .borderRadius(Tokens.radiusControl)
          }

          Row({ space: Tokens.gap }) {
            Text(tr('wave61_switch_all_include_overrides'))
              .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.ink)
              .layoutWeight(1)
            Toggle({ type: ToggleType.Switch, isOn: this.switchAllModel.includeOverrides })
              .enabled(!this.switchAllModel.choicesLocked())
              .onChange((isOn: boolean) => this.switchAllModel.setIncludeOverrides(isOn))
              .id('settings.model_switch_all.include_overrides')
          }.width('100%').constraintSize({ minHeight: Tokens.touch })

          if (this.switchAllModel.isBalanced()) {
            Row({ space: Tokens.gap }) {
              Column({ space: 2 }) {
                Text(tr('wave61_switch_all_include_tiers'))
                  .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.ink)
                Text(tr('wave61_switch_all_balanced_tiers_included'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }.alignItems(HorizontalAlign.Start).layoutWeight(1)
              Toggle({ type: ToggleType.Switch, isOn: true })
                .enabled(false)
                .id('settings.model_switch_all.include_tiers_balanced')
            }.width('100%').constraintSize({ minHeight: Tokens.touch })
          } else {
            Row({ space: Tokens.gap }) {
              Text(tr('wave61_switch_all_include_tiers'))
                .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.ink)
                .layoutWeight(1)
              Toggle({ type: ToggleType.Switch, isOn: this.switchAllModel.includeTiers })
                .enabled(!this.switchAllModel.choicesLocked())
                .onChange((isOn: boolean) => this.switchAllModel.setIncludeTiers(isOn))
                .id('settings.model_switch_all.include_tiers')
            }.width('100%').constraintSize({ minHeight: Tokens.touch })
          }

          Row({ space: Tokens.gap }) {
            Text(tr('wave61_switch_all_follow_defaults'))
              .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.ink)
              .layoutWeight(1)
            Toggle({ type: ToggleType.Switch, isOn: this.switchAllModel.followDefaults })
              .enabled(!this.switchAllModel.choicesLocked())
              .onChange((isOn: boolean) => this.switchAllModel.setFollowDefaults(isOn))
              .id('settings.model_switch_all.follow_defaults')
          }.width('100%').constraintSize({ minHeight: Tokens.touch })

          Row({ space: Tokens.gap }) {
            Button(this.switchAllModel.busy === 'preview' ? tr('loading') : tr('wave61_switch_all_preview'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.touch })
              .backgroundColor(Colors.control)
              .fontColor(Colors.ink)
              .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .layoutWeight(1)
              .enabled(this.switchAllModel.busy === '' && this.switchAllModel.canPreview())
              .onClick(() => this.runSwitchAllPreview())
              .id('settings.model_switch_all.preview')
            Button(this.switchAllModel.busy === 'apply' ? tr('loading') : tr('wave61_switch_all_apply'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.touch })
              .backgroundColor(Colors.action)
              .fontColor(Colors.onAction)
              .fontSize(Tokens.typeSize('buttonPrimary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonPrimary'))
              .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
              .layoutWeight(1)
              .enabled(this.switchAllModel.canApply())
              .onClick(() => this.runSwitchAllApply())
              .id('settings.model_switch_all.apply')
          }.width('100%')

          if (this.switchAllModel.error) {
            Text(this.resolveSwitchAllMessage(this.switchAllModel.error))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
              .width('100%')
          }

          if (this.switchAllModel.preview !== null) {
            Column({ space: Tokens.spaceXs }) {
              Text(tr('wave61_switch_all_preview_summary')
                .replace('{changes}', String(this.switchAllModel.preview.changesCount))
                .replace('{convs}', String(this.switchAllModel.preview.conversations ? this.switchAllModel.preview.conversations.length : 0)))
                .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
              if (this.switchAllModel.preview.willCreateProfile) {
                Text(tr('wave61_switch_all_will_create_profile')
                  .replace('{name}', this.switchAllModel.preview.activeProfileName || tr('default')))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }
              if (this.switchAllModel.previewBackgroundSkips.length > 0) {
                Text(tr('wave61_switch_all_bg_kept_count').replace('{count}', String(this.switchAllModel.previewBackgroundSkips.length)))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }
              if (this.switchAllModel.previewPinnedSkips.length > 0) {
                Text(tr('wave61_switch_all_pinned_kept_count').replace('{count}', String(this.switchAllModel.previewPinnedSkips.length)))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }
              ForEach(this.switchAllModel.previewOtherSkips.slice(0, 5), (sk: ModelSwitchSkippedEntry) => {
                Text((sk.name || sk.id) + (sk.reason ? ' · ' + sk.reason : ''))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .maxLines(1)
              }, (sk: ModelSwitchSkippedEntry) => sk.kind + ':' + sk.id + ':' + sk.code)
            }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
            .padding(Tokens.spaceSm)
            .backgroundColor(Colors.control)
            .borderRadius(Tokens.radiusControl)
          }

          if (this.switchAllModel.applied !== null || this.switchAllModel.undone) {
            Row({ space: Tokens.gap }) {
              Text(tr(this.switchAllModel.undone ? 'wave61_switch_all_undone' : 'wave61_switch_all_applied'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.positive)
                .layoutWeight(1)
              if (this.switchAllModel.canUndo()) {
                Button(tr('wave61_switch_all_undo'), { type: ButtonType.Capsule })
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .backgroundColor(Colors.control)
                  .fontColor(Colors.ink)
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .onClick(() => this.runSwitchAllUndo())
                  .id('settings.model_switch_all.undo')
              }
            }.width('100%')
          }

          if (this.switchAllModel.undoError) {
            Text(this.resolveSwitchAllMessage(this.switchAllModel.undoError))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
              .width('100%')
          }

          if (this.switchAllModel.pinLoadError) {
            Column({ space: Tokens.spaceXs }) {
              Text(this.resolveSwitchAllMessage(this.switchAllModel.pinLoadError))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger)
                .width('100%')
              Button(tr('retry'), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .backgroundColor(Colors.control)
                .fontColor(Colors.ink)
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .onClick(() => {
                  void this.switchAllModel.loadPinCounts(this.model);
                })
                .id('settings.model_switch_all.retry_pins')
            }.alignItems(HorizontalAlign.Start).width('100%')
          }

          if (this.switchAllModel.directionLeadRows.length > 0) {
            Column({ space: Tokens.spaceXs }) {
              Text(tr('wave61_direction_pins_title'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.secondary)
              ForEach(this.switchAllModel.directionLeadRows, (row: ModelSwitchDirectionLeadRow) => {
                Row({ space: Tokens.gap }) {
                  Column({ space: 2 }) {
                    Text(row.title)
                      .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('secondary'))
                      .maxFontScale(Tokens.typeMaxScale('secondary'))
                      .fontColor(Colors.ink)
                      .maxLines(1)
                    Text(row.pin !== null
                      ? [row.pin.provider, row.pin.model].filter((v: string) => !!v).join(' · ')
                      : tr('wave61_direction_pin_follows_default'))
                      .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.secondary)
                      .maxLines(1)
                  }.alignItems(HorizontalAlign.Start).layoutWeight(1)
                  Button(tr(row.pin !== null ? 'wave61_direction_pin_clear' : 'wave61_direction_pin_set'), { type: ButtonType.Capsule })
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .backgroundColor(Colors.control)
                    .fontColor(Colors.ink)
                    .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .enabled(row.pin !== null ? this.switchAllModel.canMutatePins() : this.switchAllModel.canCreateDirectionPin())
                    .onClick(() => this.toggleSwitchAllPinForLead(row))
                    .id('settings.model_switch_all.pin.' + row.directionId)
                }.width('100%')
              }, (row: ModelSwitchDirectionLeadRow) => row.ownerGeneration + ':' + row.directionId + ':' + (row.pin ? row.pin.provider + ':' + row.pin.model : 'none'))
              if (!this.switchAllModel.canCreateDirectionPin() &&
                this.switchAllModel.directionLeadRows.some((r: ModelSwitchDirectionLeadRow) => r.pin === null)) {
                Text(tr('wave61_direction_pin_select_launcher_hint'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }
              if (this.switchAllModel.pinError) {
                Text(this.resolveSwitchAllMessage(this.switchAllModel.pinError))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.danger)
              }
            }.alignItems(HorizontalAlign.Start).width('100%')
          }
        }
      }
    }
    .width('100%')
    .padding({ left: 16, right: 14, top: 11, bottom: 11 })
    .backgroundColor(Colors.card(false))
    .borderRadius(PhoneStyle.cardRadius)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
    .shadow(PhoneStyle.cardElevation(this.environment.dark))
    .id('settings.model_switch_all.card')
  }

  private folderChange(rule:Record<string,Object>,enabled:boolean,action:string):void {
    const next=Wire.parse(JSON.stringify(rule));next['enabled']=enabled;next['action']=action;
    this.form.changeFolder(Wire.text(rule,'pattern'),next).catch(() => undefined);
  }
  @Builder actionPicker(value:string,action:(s:string)=>void) {
    Select([{value:tr('phone_folder_block')},{value:tr('phone_folder_hide')}]).attributeModifier(SelectStyles.inline)
      .value(tr(value==='block'?'phone_folder_block':'phone_folder_hide'))
      .enabled(this.canEdit()).onSelect((i:number) => action(i===0?'block':'hide'))
  }
  @Builder folderRules() {
    Column() {
      ForEach(this.rules,(rule:Record<string,Object>) => {
        Column() {
          Row({space:8}) {
            Text(Wire.text(rule,'pattern')).fontFamily('monospace')
              .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .layoutWeight(1).fontColor(Colors.ink)
            Toggle({type:ToggleType.Switch,isOn:Wire.bool(rule,'enabled')}).selectedColor(Colors.action).enabled(this.canEdit())
              .onChange((v:boolean) => this.folderChange(rule,v,Wire.text(rule,'action','hide')))
          }.width('100%')
          Row() {
            this.actionPicker(Wire.text(rule,'action','hide'),(s:string) => this.folderChange(rule,Wire.bool(rule,'enabled'),s))
            Blank()
            Button(tr('delete'),{buttonStyle:ButtonStyleMode.TEXTUAL})
              .constraintSize({minHeight:Tokens.controlBar})
              .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .fontColor(Colors.danger).enabled(this.canEdit())
              .onClick(() => this.form.changeFolder(Wire.text(rule,'pattern'),undefined))
          }.width('100%')
        }.padding({left:15,right:12,top:7,bottom:7}).width('100%')
        this.separator()
      },(r:Record<string,Object>) => JSON.stringify(r))
      TextInput({text:this.draft,placeholder:tr('phone_folder_pattern')})
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .placeholderFont({size:Tokens.cappedFontVp('secondary', this.environment.fontScale, this.environment.isCompactSlab)})
        .constraintSize({minHeight:this.inputHeight()}).fontFamily('monospace').onChange((s:string) => this.draft=s)
        .enabled(this.canEdit()).id('settings.agent.folder.pattern')
      Row() {
        this.actionPicker(this.folderAction,(s:string) => this.folderAction=s)
        Blank()
        Button(tr('add'),{buttonStyle:ButtonStyleMode.TEXTUAL})
          .constraintSize({minHeight:Tokens.controlBar})
          .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .enabled(this.canEdit() && !!cleanAgentFolder(this.draft) &&
          !this.rules.some((r:Record<string,Object>) => Wire.text(r,'pattern')===cleanAgentFolder(this.draft)))
          .onClick(() => {
            const pattern=cleanAgentFolder(this.draft);
            this.form.changeFolder(pattern,Wire.payload(['pattern','action','enabled'],[pattern,this.folderAction,true]),true)
              .then((saved:boolean) => { if (saved && cleanAgentFolder(this.draft)===pattern) this.draft=''; });
          }).id('settings.agent.folder.add')
      }.width('100%').padding({left:15,right:12,top:4,bottom:6})
    }.width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius).clip(true)
  }

  build() {
    Stack() {
      Scroll() {
        Column({space:12}) {
        if (this.page!=='phone_agent_followup') this.machineSelector()
        if (this.form.loading || this.form.saving) LoadingProgress().height(23).width(23)
        if (this.page==='phone_agent_folders' && !this.form.loading && Array.isArray(this.form.data['rules']) && !Wire.bool(this.form.data,'supports_expected_rules'))
          Text(tr('phone_conditional_read_only'))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary).width('100%').id('settings.agent.folder.read_only')
        if (this.form.notice) Text(tr(this.form.notice))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.needs).width('100%').id('settings.agent.folder.notice')
        if (this.form.error) Row({space:8}) {
          Text(tr(this.form.error))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .layoutWeight(1).fontColor(Colors.secondary)
          Button(tr('retry'),{buttonStyle:ButtonStyleMode.TEXTUAL})
            .constraintSize({minHeight:Tokens.controlBar})
            .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .onClick(() => this.form.read()).id('settings.agent.retry')
        }.width('100%')
        if (this.page==='phone_agent_folders' && Array.isArray(this.form.data['rules'])) this.folderRules()
        else if (this.page==='phone_agent_followup') Column() {
          ForEach(this.follow,(key:string,index:number) => {
            Row({space:8}) {
              Column({space:2}) {
                Text(tr(FOLLOW_FIELDS[key]))
                  .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.ink)
                if (FOLLOW_FIELD_HINTS[key]) {
                  Text(tr(FOLLOW_FIELD_HINTS[key]))
                    .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                }
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              Toggle({type:ToggleType.Switch,isOn:Wire.bool(this.form.data,key)}).enabled(this.canEditFollowKey(key)).selectedColor(Colors.action)
                .accessibilityText(tr(FOLLOW_FIELDS[key]))
                .onChange((v:boolean) => this.save(key,v)).id('settings.agent.option.'+key)
            }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:5,bottom:5})
            if (index<this.follow.length-1) this.separator()
          },(key:string) => key + ':' + String(this.form.data[key]))
        }.width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
        else if (this.options.length) Column() {
          ForEach(this.options,(row:Record<string,Object>,index:number) => {
            this.option(row)
            if(index<this.options.length-1) this.separator()
          },(row:Record<string,Object>) => Wire.text(row,'key') + ':' + Wire.text(row,'title') + ':' + Wire.text(row,'type') + ':' + String(row['value']))
        }.width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
        if (this.page==='phone_agent_followup' && this.model.keepSeenUnreadSupported) Row({space:8}) {
          Column({space:2}) {
            Text(tr('agents_keep_seen_unread'))
              .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.ink)
            Text(tr('agents_keep_seen_unread_hint'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
          }.layoutWeight(1).alignItems(HorizontalAlign.Start)
          Toggle({type:ToggleType.Switch,isOn:this.model.keepSeenUnread})
            .enabled(!this.model.agentsDisplaySaving && (this.model.connected || this.model.demo))
            .selectedColor(Colors.action)
            .onChange((v:boolean) => {
              if (v !== this.model.keepSeenUnread) {
                this.model.setKeepSeenUnread(v).catch(() => undefined);
              }
            }).id('settings.agent.option.keep_seen_unread')
        }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:8,bottom:8})
          .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
        if (this.page==='phone_agent_followup' && !this.model.demo &&
            (this.model.connected || this.model.turnChangesShown !== null || this.model.turnChangesUnsupported)) Column({space:6}) {
          Row({space:8}) {
            Column({space:2}) {
              Text(tr('agents_turn_changes_card'))
                .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink)
              Text(tr(this.model.turnChangesUnsupported ? 'agents_turn_changes_unsupported' : 'agents_turn_changes_hint'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            Toggle({type:ToggleType.Switch,isOn:this.model.turnChangesShown === true})
              .enabled(!this.model.turnChangesUnsupported && !this.model.turnChangesSaving && this.model.connected &&
                this.model.turnChangesCanWrite)
              .selectedColor(Colors.action)
              .accessibilityText(tr('agents_turn_changes_card'))
              .onChange((v:boolean) => {
                if (this.model.turnChangesShown === null && !v) return;
                if (v !== (this.model.turnChangesShown === true)) {
                  this.form.setTurnChangesShown(this.model, v).catch(() => undefined);
                }
              }).id('settings.agent.option.turn_changes')
          }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:8,bottom:8})
            .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
          if (this.model.turnChangesSaving) {
            Row({space:6}) {
              LoadingProgress().width(14).height(14)
              Text(tr('agents_turn_changes_saving'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }.padding({left:6}).id('settings.agent.option.turn_changes.saving')
          }
          if (this.model.turnChangesError) {
            Row({space:8}) {
              Text(trError(this.model.turnChangesError))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger).layoutWeight(1)
              Button(tr('retry'), {type:ButtonType.Normal})
                .buttonStyle(ButtonStyleMode.TEXTUAL)
                .constraintSize({minHeight:Tokens.controlBar})
                .padding({left:Tokens.spaceM,right:Tokens.spaceM})
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.link)
                .enabled(!this.model.turnChangesSaving)
                .onClick(() => { this.form.retryTurnChanges(this.model).catch(() => undefined); })
                .id('settings.agent.option.turn_changes.retry')
            }.width('100%').padding({left:6,right:6})
          }
        }.width('100%').alignItems(HorizontalAlign.Start)
        if (this.page==='phone_agent_followup' && this.model.showBotmuxSupported && !this.model.demo) Column() {
          Row({space:8}) {
            Column({space:2}) {
              Text(tr('agents_show_botmux'))
                .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink)
              Text(tr('agents_show_botmux_hint'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            Toggle({type:ToggleType.Switch,isOn:this.model.showBotmux})
              .enabled(!this.model.agentsDisplaySaving && this.model.connected)
              .selectedColor(Colors.action)
              .accessibilityText(tr('agents_show_botmux'))
              .onChange((v:boolean) => {
                if (v !== this.model.showBotmux) {
                  this.form.setShowBotmux(this.model, v).catch(() => undefined);
                }
              }).id('settings.agent.option.show_botmux')
          }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:8,bottom:8})
          if (this.model.showBotmux) {
            this.separator()
            Row({space:8}) {
              Column({space:2}) {
                Text(tr('agents_show_raw_botmux'))
                  .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.ink)
                Text(tr('agents_show_raw_botmux_hint'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              Toggle({type:ToggleType.Switch,isOn:this.model.botmuxDisplayMode === 'all'})
                .selectedColor(Colors.action)
                .accessibilityText(tr('agents_show_raw_botmux'))
                .onChange((v:boolean) => {
                  const next = v ? 'all' : 'decode';
                  if (next !== this.model.botmuxDisplayMode) {
                    this.form.setBotmuxDisplayMode(this.model, next).catch(() => undefined);
                  }
                }).id('settings.agent.option.botmux_mode')
            }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:8,bottom:8})
          }
        }.width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
        if (this.page==='phone_agent_followup' && isKnownOrchestrationPolicy(this.currentOrchestrationPolicy())) Column({space:Tokens.spaceS}) {
          Column({space:Tokens.spaceXs}) {
            Text(tr('orchestration_policy_title'))
              .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
            Text(tr('orchestration_policy_hint'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
          }.width('100%').alignItems(HorizontalAlign.Start)

          Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
            ForEach(ORCHESTRATION_POLICY_TIERS.slice(), (tier:OrchestrationPolicyTier) => {
              Button(tr(orchestrationPolicyTitleKey(tier)), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .backgroundColor(displayedOrchestrationPolicy(this.currentOrchestrationPolicy()) === tier ? Colors.selectedFilterFill : Colors.control)
                .fontColor(displayedOrchestrationPolicy(this.currentOrchestrationPolicy()) === tier ? Colors.selectedFilterInk : Colors.ink)
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .enabled(!this.policySaving && this.model.connected && !this.model.demo)
                .accessibilityText(tr(orchestrationPolicyTitleKey(tier)))
                .onClick(() => this.onSelectOrchestrationTier(tier))
                .id('settings.agent.orchestration.' + tier)
            }, (tier:OrchestrationPolicyTier) => 'orch.tier:' + tier)
          }.width('100%')

          Text(tr(orchestrationPolicyDescKey(displayedOrchestrationPolicy(this.currentOrchestrationPolicy()))))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')

          if (this.policyError) {
            Text(this.policyError)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
              .width('100%')
          }

          if (hasModelLedRetiredNotice(this.form.data) && !this.notice.modelLedRetiredSeen) {
            Column({space:Tokens.spaceS}) {
              Text(tr('orchestration_policy_model_led_retired'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.ink)
                .width('100%')
              Button(tr('orchestration_policy_notice_dismiss'), { type: ButtonType.Capsule })
                .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
                .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .constraintSize({ minHeight: Tokens.controlBar })
                .onClick(() => {
                  Haptics.tap();
                  this.notice.dismissModelLedRetired();
                })
                .id('settings.agent.orchestration.notice.dismiss')
            }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.card(true))
            .borderRadius(Tokens.radiusCard)
            .id('settings.agent.orchestration.notice')
          }

          if (promptSlimRows(this.form.data).length > 0) {
            Divider().strokeWidth(0.5).color(Colors.divider)
            ForEach(promptSlimRows(this.form.data), (row:PromptSlimRow) => {
              Row({space:8}) {
                Column({space:2}) {
                  Text(tr(promptSlimLabelKey(row.field)))
                    .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('bodyUi'))
                    .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontColor(Colors.ink)
                  if (row.locked) {
                    PersonaStatusPill({ tone: 'neutral', label: tr('orchestration_prompt_slim_with_autonomous') })
                  }
                  Text(tr(promptSlimHintKey(row.field)))
                    .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                }.layoutWeight(1).alignItems(HorizontalAlign.Start)
                Toggle({ type: ToggleType.Switch, isOn: row.on })
                  .selectedColor(Colors.action)
                  .enabled(!row.locked && !this.promptSlimSaving && !this.policySaving && this.model.connected && !this.model.demo)
                  .accessibilityText(tr(promptSlimLabelKey(row.field)))
                  .onChange((v:boolean) => {
                    if (!row.locked && v !== row.on) {
                      void this.savePromptSlim(row.field, v);
                    }
                  })
                  .id('settings.agent.orchestration.' + row.field)
              }.width('100%').constraintSize({minHeight:Tokens.controlBar})
            }, (row:PromptSlimRow) => 'orch.slim:' + row.field + ':' + String(row.on) + ':' + String(row.locked))
          }
          if (this.promptSlimError) {
            Text(this.promptSlimError)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
              .width('100%')
          }
        }.width('100%').padding({left:15,right:12,top:10,bottom:10}).backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)

        if (this.page==='phone_agent_followup' && !this.model.demo) Column({space:Tokens.spaceXs}) {
          Row({space:8}) {
            Column({space:2}) {
              Text(tr('read_settings_manual_title'))
                .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink)
              Text(
                this.readSettingsUnsupported
                  ? tr('read_settings_manual_unsupported')
                  : (!this.readSettings.can_write ? tr('read_settings_manual_readonly') : tr('read_settings_manual_hint'))
              )
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            if (this.readSettingsLoading) {
              LoadingProgress().width(20).height(20)
            } else if (!this.readSettingsUnsupported) {
              Toggle({ type: ToggleType.Switch, isOn: this.readSettings.manual })
                .selectedColor(Colors.action)
                .enabled(this.readSettings.can_write && !this.readSettingsSaving && this.model.connected)
                .accessibilityText(tr('read_settings_manual_title'))
                .onChange((v:boolean) => {
                  if (v !== this.readSettings.manual) {
                    void this.saveManualMarkRead(v);
                  }
                })
                .id('settings.agent.manual_mark_read')
            }
          }.width('100%').constraintSize({minHeight:Tokens.controlBar})
          if (this.readSettingsError) {
            Text(this.readSettingsError)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
              .width('100%')
          }
        }.width('100%').padding({left:15,right:12,top:8,bottom:8}).backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)

        if (this.page==='phone_agent_followup' && !this.model.demo) Column({space:Tokens.spaceXs}) {
          if (isAutopullIdleDirectionsSupported(this.form.data)) {
            Row({space:8}) {
              Column({space:2}) {
                Text(tr('model_led_setting_autopull_idle_directions'))
                  .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.ink)
                Text(tr('autonomy_autopull_hint'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              Toggle({ type: ToggleType.Switch, isOn: resolveAutopullIdleDirections(this.form.data) })
                .selectedColor(Colors.action)
                .enabled(!this.autopullSaving && this.canEdit() && this.model.connected)
                .accessibilityText(tr('model_led_setting_autopull_idle_directions'))
                .onChange((v:boolean) => {
                  if (v !== resolveAutopullIdleDirections(this.form.data)) {
                    void this.saveAutopullIdleDirections(v);
                  }
                })
                .id('settings.agent.autopull_idle_directions')
            }.width('100%').constraintSize({minHeight:Tokens.controlBar})
            this.separator()
          }
          Row({space:8}) {
            Column({space:2}) {
              Text(tr('autonomy_audit_title'))
                .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink)
              Text(tr('autonomy_audit_entry_hint'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            Button(tr('disclosure_details'), { type: ButtonType.Capsule })
              .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .accessibilityText(tr('autonomy_audit_title'))
              .enabled(this.model.connected && !this.model.demo)
              .onClick(() => {
                Haptics.selection();
                this.autonomyAuditOpen = true;
              })
              .id('settings.agent.autonomy.audit')
          }.width('100%').constraintSize({minHeight:Tokens.controlBar})
          if (this.autopullError) {
            Text(this.autopullError)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
              .width('100%')
          }
        }.width('100%').padding({left:15,right:12,top:8,bottom:8}).backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)

        if (this.page === 'phone_agent_followup' && typeof this.form.data['delivery_gate'] === 'string') {
          Column({ space: Tokens.spaceS }) {
            Row({ space: 8 }) {
              Column({ space: 2 }) {
                Text(tr('delivery_gate'))
                  .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.ink)
                Text(tr('delivery_gate_hint'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }
              .layoutWeight(1)
              .alignItems(HorizontalAlign.Start)

              Select(this.deliveryGateSelectItems())
                .attributeModifier(SelectStyles.inline)
                .selected(Math.max(0, DELIVERY_GATE_MODES.indexOf(this.currentDeliveryGate())))
                .value(tr(deliveryGateLabelKey(this.currentDeliveryGate())))
                .enabled(!this.deliveryGateSaving && (this.model.connected || this.model.demo))
                .onSelect((index: number) => {
                  const chosen = DELIVERY_GATE_MODES[index];
                  if (chosen) void this.saveDeliveryGate(chosen);
                })
                .id('settings.agent.delivery_gate')
            }
            .width('100%')
            .constraintSize({ minHeight: Tokens.controlBar })

            if (this.deliveryGateError) {
              Text(this.deliveryGateError)
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger)
                .width('100%')
                .id('settings.agent.delivery_gate.error')
            }

            DeliveryGateAuthStatusNotice({
              deliveryGate: this.currentDeliveryGate(),
              authStatus: this.effectiveGitHubAuthStatus(),
              compact: this.environment.isCompactSlab
            })
          }
          .width('100%')
          .padding({ left: 15, right: 12, top: 8, bottom: 8 })
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .id('settings.agent.delivery_gate.card')
        }

        if (this.page === 'phone_agent_followup' && (this.model.connected || this.model.demo)) {
          CollabGroupsStatusCard({
            model: this.model,
            compact: this.environment.isCompactSlab
          })
        }

        if (this.page==='phone_agent_followup' && this.model.connected && !this.model.demo &&
            (this.model.hasAnyUnreadQuietSettingsSupported() || this.quietPromoteCandidates().length > 0)) {
          this.unreadQuietRulesCard()
        }
        if (this.page==='phone_agent_followup' && this.model.connected && !this.model.demo && typeof this.form.data['done_close_minutes'] === 'number') {
          this.doneCloseMinutesCard()
        }
        if (this.page==='phone_agent_followup' && this.model.connected && !this.model.demo &&
            (this.inboxAutomation.available || this.inboxAutomation.loading || !!this.inboxAutomation.error)) {
          this.inboxAutomationCard()
        }
        if (this.page === 'phone_agent_followup' && this.model.connected && !this.model.demo) {
          DiscoveredLaunchersSection({ model: this.model })
        }

        if (this.page === 'phone_agent_followup' && this.model.connected && !this.model.demo &&
            ((this.switchAllModel.switchAllSupported && !this.switchAllModel.unavailable) ||
              this.switchAllModel.applied !== null ||
              this.switchAllModel.undone ||
              this.switchAllModel.applyError !== '' ||
              this.switchAllModel.undoError !== '')) {
          this.modelSwitchAllCard()
        }

        if (this.page==='phone_default_permissions' && this.model.connected && !this.model.demo) {
          AgentCommunicationScopesCard({
            model: this.model,
            elevated: false,
            managerOverride: this.activeManager()
          })
        }

        if (this.canEdit() && !this.options.length && !this.follow.length && this.page!=='phone_agent_folders' &&
            this.page!=='phone_agent_followup')
          Text(tr('empty'))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary).width('100%')
      }.width('100%').alignItems(HorizontalAlign.Start).padding(PhoneStyle.page)
      }.width('100%').height('100%').align(Alignment.TopStart).backgroundColor(Colors.grouped).id('settings.agent.configuration')
      Column().width(0).height(0).bindSheet($$this.autonomousConfirmOpen, this.autonomousConfirmSheetBuilder(), {
        height: SheetSize.MEDIUM,
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground
      })
      Column().width(0).height(0).bindSheet($$this.autonomyAuditOpen, this.autonomyAuditSheetBuilder(), {
        height: SheetSize.LARGE,
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground
      })
    }.width('100%').height('100%')
  }
}
