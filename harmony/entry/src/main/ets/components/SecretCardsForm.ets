import type { ToolInspectionStep, TranscriptItem } from '../core/Domain';
import type {
  SecretHandoffRequest,
  SecretHandoffVariable,
  SecretRunField,
  SecretRunRequest,
  SecretRunResult,
  SecretRunResultRow
} from '../core/SecretCards';
import {
  parseSecretHandoffRequest,
  parseSecretRunFields,
  parseSecretRunRequest,
  parseSecretRunResult,
  secretHandoffCanApproveFromCard,
  secretRunResultRows,
  stripToolResultTimestampHeaders
} from '../core/SecretCards';
import { Decision, Wire } from '../models/Wire';
import { Colors } from '../design/Colors';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

function rawEnvelope(request: Decision): Record<string, Object> {
  const top = Wire.parse(request.raw);
  const inner = Wire.object(top, 'interaction');
  return Object.keys(inner).length > 0 ? inner : top;
}

@ComponentV2
export struct SecretHandoffForm {
  @Require @Param request: Decision;
  @Param readOnly: boolean = false;
  @Param interactive: boolean = true;
  @Param maxBodyHeight: number = 0;
  @Param errorText: string = '';
  @Event onApprove: () => void = () => {};
  @Event onApproveAlways: () => void = () => {};
  @Event onDeny: () => void = () => {};
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private bodyContentHeight: number = 0;

  @Computed get handoff(): SecretHandoffRequest {
    const raw = rawEnvelope(this.request);
    return parseSecretHandoffRequest(Wire.object(raw, 'tool_input'));
  }

  @Computed get alwaysLabel(): string {
    return Wire.text(rawEnvelope(this.request), 'always_label').trim();
  }

  private canApprove(): boolean {
    return this.interactive && secretHandoffCanApproveFromCard(true, this.handoff.variables.length) &&
      (!this.handoff.isStore || this.handoff.storeTargetReady);
  }

  private titleText(): string {
    if (this.handoff.isStore) return tr('wave44b_store_title');
    if (this.handoff.site) return tr('secret_handoff_fill_site_title');
    if (this.handoff.isAppFill) return tr('secret_handoff_fill_app_title');
    return tr('secret_handoff_title');
  }

  private leadText(): string {
    const h = this.handoff;
    if (h.isStore) return this.request.prompt || h.prompt || tr('wave44b_store_check_target');
    if (h.site) {
      if (h.machineName) {
        return tr('secret_handoff_fill_site_lead').replace('{machine}', h.machineName).replace('{site}', h.site);
      }
      return tr('secret_handoff_fill_site_lead_bare').replace('{site}', h.site);
    }
    if (h.isAppFill) {
      if (h.machineName) {
        return tr('secret_handoff_fill_app_lead').replace('{machine}', h.machineName).replace('{app}', h.app);
      }
      return tr('secret_handoff_fill_app_lead_bare').replace('{app}', h.app);
    }
    if (h.agent && h.machineName) {
      return tr('secret_handoff_lead_agent_machine').replace('{agent}', h.agent).replace('{machine}', h.machineName);
    }
    if (h.machineName) {
      return tr('secret_handoff_lead_machine').replace('{machine}', h.machineName);
    }
    return tr('secret_handoff_lead_bare');
  }

  private launcherText(): string {
    const h = this.handoff;
    if (!h.launcher) return '';
    if (h.launcherKind === 'claude') return tr('secret_handoff_starts_claude');
    if (h.launcherKind === 'function') return tr('secret_handoff_starts_function').replace('{launcher}', h.launcher);
    if (h.launcherKind === 'alias') return tr('secret_handoff_starts_alias').replace('{launcher}', h.launcher);
    if (h.launcherKind === 'shell') return tr('secret_handoff_starts_shell').replace('{launcher}', h.launcher);
    if (h.launcherKind === 'provider') return tr('secret_handoff_starts_provider').replace('{launcher}', h.launcher);
    return tr('secret_handoff_starts_script').replace('{launcher}', h.launcher);
  }

  build() {
    Column({ space: 12 }) {
      Row({ space: 8 }) {
        SymbolGlyph($r('sys.symbol.lock_shield'))
          .fontSize(Tokens.cappedFontVp('cardTitle', this.env.fontScale, this.env.isCompactSlab))
          .fontColor([Colors.working])
          .accessibilityLevel('no')
        Text(this.titleText())
          .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .layoutWeight(1)
      }.width('100%').alignItems(VerticalAlign.Center)

      Scroll() {
        Column({ space: 10 }) {
          Text(this.leadText())
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary)
            .width('100%')

          if (this.handoff.isAppFill && this.handoff.appId) {
            Text(this.handoff.appId)
              .fontFamily('monospace')
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .wordBreak(WordBreak.BREAK_ALL)
              .width('100%')
              .id('interaction.secret_handoff.app_id')
          }

          if (this.handoff.isStore && !this.handoff.storeTargetReady) {
            Text(tr('wave44b_store_missing_target'))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger).width('100%')
          }
          if (this.handoff.variables.length > 0) {
            Column({ space: 8 }) {
              ForEach(this.handoff.variables.slice(), (variable: SecretHandoffVariable, index: number) => {
                Column({ space: 2 }) {
                  Text(variable.name)
                    .fontFamily('monospace')
                    .fontSize(Tokens.typeSize('codeBlock', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('codeBlock'))
                    .maxFontScale(Tokens.typeMaxScale('codeBlock'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.ink)
                    .width('100%')
                  if (variable.item) {
                    Text(variable.item)
                      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.secondary)
                      .width('100%')
                  }
                }
                .width('100%')
                .alignItems(HorizontalAlign.Start)
                if (index + 1 < this.handoff.variables.length) {
                  Divider().strokeWidth(0.5).color(Colors.divider)
                }
              }, (variable: SecretHandoffVariable, index: number) => String(index) + ':' + String(this.handoff.variables.length) + ':' + variable.name + ':' + variable.item)
            }
            .width('100%')
            .padding(12)
            .backgroundColor(Colors.subtle)
            .borderRadius(12)
          }

          if (!this.handoff.isFill) {
            if (this.launcherText()) {
              Text(this.launcherText())
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .width('100%')
            }
            if (this.handoff.cwd) {
              Text(this.handoff.cwd)
                .fontFamily('monospace')
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .wordBreak(WordBreak.BREAK_ALL)
                .width('100%')
            }
            if (this.handoff.prompt && !this.handoff.isStore) {
              Text(this.handoff.prompt)
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.ink)
                .width('100%')
            }
          }

          Row({ space: 6 }) {
            SymbolGlyph($r('sys.symbol.info_circle'))
              .fontSize(Tokens.cappedFontVp('caption', this.env.fontScale, this.env.isCompactSlab))
              .fontColor([Colors.secondary])
              .accessibilityLevel('no')
            Text(tr(this.handoff.isStore ? 'wave44b_store_check_target' : 'secret_handoff_note'))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .layoutWeight(1)
          }.width('100%').alignItems(VerticalAlign.Top)
        }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .onAreaChange((_before: Area, area: Area) => {
            const h = Number(area.height);
            if (Number.isFinite(h) && h > 0 && Math.abs(h - this.bodyContentHeight) > 0.5) {
              this.bodyContentHeight = h;
            }
          })
      }
        .width('100%')
        .height(this.maxBodyHeight > 0
          ? Math.min(this.bodyContentHeight > 0 ? this.bodyContentHeight : this.maxBodyHeight, this.maxBodyHeight)
          : undefined)
        .constraintSize(this.maxBodyHeight > 0 ? { maxHeight: this.maxBodyHeight } : {})
        .scrollBar(BarState.Auto)
        .align(Alignment.TopStart)
        .id('interaction.secret_handoff.body')

      if (this.errorText) {
        Text(this.handoff.isStore && this.errorText === 'authorization_required' ? tr('wave44b_store_authorize') : trError(this.errorText))
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.danger)
          .width('100%')
          .id('interaction.secret_handoff.error')
      }

      if (!this.readOnly) {
        Column({ space: 8 }) {
          if (this.env.fontScale >= 1.35) {
            Column({ space: 8 }) {
              Button(tr('deny'), { type: ButtonType.Capsule })
                .width('100%')
                .constraintSize({ minHeight: Tokens.controlBar })
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
                .backgroundColor(Colors.control)
                .fontColor(Colors.ink)
                .accessibilityText(tr('deny'))
                .enabled(this.interactive)
                .onClick(() => { Haptics.tap(); this.onDeny(); })
                .id('interaction.secret_handoff.deny')

              Button(tr('allow'), { type: ButtonType.Capsule })
                .width('100%')
                .constraintSize({ minHeight: Tokens.controlBar })
                .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonPrimary'))
                .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
                .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
                .backgroundColor(Colors.action)
                .fontColor(Colors.onAction)
                .accessibilityText(tr('allow'))
                .enabled(this.canApprove())
                .onClick(() => { if (this.canApprove()) { Haptics.impactMedium(); this.onApprove(); } })
                .id('interaction.secret_handoff.allow')
            }.width('100%')
          } else {
            Row({ space: 8 }) {
              Button(tr('deny'), { type: ButtonType.Capsule })
                .layoutWeight(1)
                .constraintSize({ minHeight: Tokens.controlBar })
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
                .backgroundColor(Colors.control)
                .fontColor(Colors.ink)
                .accessibilityText(tr('deny'))
                .enabled(this.interactive)
                .onClick(() => { Haptics.tap(); this.onDeny(); })
                .id('interaction.secret_handoff.deny')

              Button(tr('allow'), { type: ButtonType.Capsule })
                .layoutWeight(1)
                .constraintSize({ minHeight: Tokens.controlBar })
                .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonPrimary'))
                .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
                .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
                .backgroundColor(Colors.action)
                .fontColor(Colors.onAction)
                .accessibilityText(tr('allow'))
                .enabled(this.canApprove())
                .onClick(() => { if (this.canApprove()) { Haptics.impactMedium(); this.onApprove(); } })
                .id('interaction.secret_handoff.allow')
            }.width('100%')
          }

          if (this.alwaysLabel && !this.handoff.isStore) {
            Column({ space: 2 }) {
              Button(tr('secret_handoff_always_allow'), { type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL })
                .width('100%')
                .constraintSize({ minHeight: Tokens.touch })
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
                .fontColor(Colors.link)
                .backgroundColor(Color.Transparent)
                .accessibilityText(this.alwaysLabel)
                .enabled(this.canApprove())
                .onClick(() => { if (!this.handoff.isStore && this.canApprove()) { Haptics.impactMedium(); this.onApproveAlways(); } })
                .id('interaction.secret_handoff.always')
              Text(tr('secret_handoff_always_scope').replace('{scope}', this.alwaysLabel))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .textAlign(TextAlign.Center)
                .width('100%')
                .id('interaction.secret_handoff.always_scope')
            }.width('100%')
          }
        }.width('100%')
      }
    }.width('100%').alignItems(HorizontalAlign.Start).id('interaction.secret_handoff')
  }
}

@ComponentV2
export struct SecretRunForm {
  @Require @Param request: Decision;
  @Param requestKey: string = '';
  @Param readOnly: boolean = false;
  @Param interactive: boolean = true;
  @Param errorText: string = '';
  @Event onSubmitRun: (password: string) => void = (_password: string) => {};
  @Event onDecline: () => void = () => {};
  @Local private password: string = '';
  @Local private env: NativeEnvironment = nativeEnvironment;

  aboutToDisappear(): void {
    this.password = '';
  }

  @Monitor('request', 'requestKey')
  resetSecretInput(): void {
    this.password = '';
  }

  @Computed get runRequest(): SecretRunRequest | undefined {
    const raw = rawEnvelope(this.request);
    return parseSecretRunRequest(Wire.object(raw, 'tool_input'));
  }

  @Computed get fields(): SecretRunField[] {
    return parseSecretRunFields(rawEnvelope(this.request));
  }

  private titleText(): string {
    const req = this.runRequest;
    const machine = req?.machine || '';
    if (machine) return tr('secret_run_title_machine').replace('{machine}', machine);
    return tr('secret_run_title_generic');
  }

  private placeholderText(): string {
    const first = this.fields[0];
    if (first && first.placeholder) return first.placeholder;
    return tr('secret_run_password_placeholder');
  }

  private canRun(): boolean {
    return !this.readOnly && this.interactive && this.password.trim().length > 0;
  }

  build() {
    Column({ space: 12 }) {
      Row({ space: 8 }) {
        SymbolGlyph($r('sys.symbol.key'))
          .fontSize(Tokens.cappedFontVp('cardTitle', this.env.fontScale, this.env.isCompactSlab))
          .fontColor([Colors.working])
          .accessibilityLevel('no')
        Text(this.titleText())
          .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .layoutWeight(1)
      }.width('100%').alignItems(VerticalAlign.Center)

      if (this.runRequest?.purpose) {
        Text(this.runRequest.purpose)
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.ink)
          .width('100%')
      }

      if (this.runRequest && this.runRequest.commands.length > 0) {
        Column({ space: 4 }) {
          Text(tr('secret_run_commands_label'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')
          Column({ space: 4 }) {
            ForEach(this.runRequest.commands.slice(), (command: string, index: number) => {
              Text('$ ' + command)
                .fontFamily('monospace')
                .fontSize(Tokens.typeSize('codeBlock', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('codeBlock'))
                .maxFontScale(Tokens.typeMaxScale('codeBlock'))
                .lineHeight(Tokens.typeLineHeightVp('codeBlock', this.env.fontScale, this.env.isCompactSlab))
                .fontColor(Colors.ink)
                .wordBreak(WordBreak.BREAK_ALL)
                .width('100%')
            }, (command: string, index: number) => String(index) + ':' + command)
          }
          .width('100%')
          .padding(10)
          .backgroundColor(Colors.codeCanvas)
          .borderRadius(10)
        }.width('100%').alignItems(HorizontalAlign.Start)
      } else if (this.request.prompt) {
        Text(this.request.prompt)
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
          .width('100%')
      }

      if (this.runRequest?.delivery === 'env') {
        Row({ space: 8 }) {
          SymbolGlyph($r('sys.symbol.exclamationmark_triangle_fill'))
            .fontSize(Tokens.cappedFontVp('caption', this.env.fontScale, this.env.isCompactSlab))
            .fontColor([Colors.working])
            .accessibilityLevel('no')
          Text(tr('secret_run_env_warning'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.working)
            .layoutWeight(1)
        }
        .width('100%')
        .padding(10)
        .alignItems(VerticalAlign.Top)
        .backgroundColor(Colors.workingWash)
        .borderRadius(10)
        .id('interaction.secret_run.env_warning')
      }

      if (!this.readOnly) {
        // Masked password input: Enter never submits, cleared on disappear & submit.
        TextInput({ text: this.password, placeholder: this.placeholderText() })
          .type(InputType.Password)
          .showPasswordIcon(false)
          .width('100%')
          .constraintSize({ minHeight: Tokens.touch })
          .fontColor(Colors.ink)
          .placeholderColor(Colors.secondary)
          .caretColor(Colors.action)
          .fontSize(Tokens.typeSize('bodyReading', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
          .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
          .enabled(this.interactive)
          .onChange((value: string) => { this.password = value; })
          .id('interaction.secret_run.password')

        Row({ space: 6 }) {
          SymbolGlyph($r('sys.symbol.info_circle'))
            .fontSize(Tokens.cappedFontVp('caption', this.env.fontScale, this.env.isCompactSlab))
            .fontColor([Colors.secondary])
            .accessibilityLevel('no')
          Text(tr('secret_run_note'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .layoutWeight(1)
        }.width('100%').alignItems(VerticalAlign.Top)

        if (this.errorText) {
          Text(trError(this.errorText))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .width('100%')
            .id('interaction.secret_run.error')
        }

        if (this.env.fontScale >= 1.35) {
          Column({ space: 8 }) {
            Button(tr('secret_run_decline'), { type: ButtonType.Capsule })
              .width('100%')
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
              .backgroundColor(Colors.control)
              .fontColor(Colors.ink)
              .enabled(this.interactive)
              .onClick(() => {
                Haptics.tap();
                this.password = '';
                this.onDecline();
              })
              .id('interaction.secret_run.decline')

            Button(tr('secret_run_run'), { type: ButtonType.Capsule })
              .width('100%')
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonPrimary'))
              .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
              .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
              .backgroundColor(Colors.action)
              .fontColor(Colors.onAction)
              .enabled(this.canRun())
              .onClick(() => {
                const secretValue = this.password;
                this.password = '';
                Haptics.impactMedium();
                this.onSubmitRun(secretValue);
              })
              .id('interaction.secret_run.submit')
          }.width('100%')
        } else {
          Row({ space: 8 }) {
            Button(tr('secret_run_decline'), { type: ButtonType.Capsule })
              .layoutWeight(1)
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
              .backgroundColor(Colors.control)
              .fontColor(Colors.ink)
              .enabled(this.interactive)
              .onClick(() => {
                Haptics.tap();
                this.password = '';
                this.onDecline();
              })
              .id('interaction.secret_run.decline')

            Button(tr('secret_run_run'), { type: ButtonType.Capsule })
              .layoutWeight(1)
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonPrimary'))
              .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
              .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
              .backgroundColor(Colors.action)
              .fontColor(Colors.onAction)
              .enabled(this.canRun())
              .onClick(() => {
                const secretValue = this.password;
                this.password = '';
                Haptics.impactMedium();
                this.onSubmitRun(secretValue);
              })
              .id('interaction.secret_run.submit')
          }.width('100%')
        }
      }
    }.width('100%').alignItems(HorizontalAlign.Start).id('interaction.secret_run')
  }
}

@ComponentV2
export struct SecretRunToolDetail {
  @Require @Param step: ToolInspectionStep;
  @Param wrap: boolean = true;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private rawResultText(): string {
    return this.step.results
      .map((item: TranscriptItem): string => item.text || '')
      .filter((text: string): boolean => text.length > 0)
      .join('\n');
  }

  @Computed get parsedRun(): SecretRunRequest | undefined {
    const input = Wire.object(Wire.parse(JSON.stringify(this.step.use.input || {})), '');
    return parseSecretRunRequest(this.step.use.input ? this.step.use.input as Record<string, Object> : input);
  }

  @Computed get parsedResult(): SecretRunResult | undefined {
    return parseSecretRunResult(this.rawResultText());
  }

  private statusLabel(status: string): string {
    if (status === 'ran') return tr('secret_run_status_ran');
    if (status === 'failed') return tr('secret_run_status_failed');
    if (status === 'declined') return tr('secret_run_status_declined');
    if (status === 'expired') return tr('secret_run_status_expired');
    if (status === 'refused') return tr('secret_run_status_refused');
    return status;
  }

  private statusTint(status: string): ResourceColor {
    if (status === 'ran') return Colors.positive;
    if (status === 'failed' || status === 'refused') return Colors.danger;
    return Colors.secondary;
  }

  private statusNote(result: SecretRunResult): string {
    if (result.message) return result.message;
    if (result.status === 'failed') {
      return result.machine
        ? tr('secret_run_failed_machine').replace('{machine}', result.machine)
        : tr('secret_run_failed_generic');
    }
    if (result.status === 'expired') return tr('secret_run_expired_note');
    if (result.status === 'refused') return tr('secret_run_refused_note');
    return '';
  }

  private outcomeText(row: SecretRunResultRow): string {
    if (row.outcome === 'timed_out') return tr('secret_run_timed_out');
    if (row.outcome === 'not_run') return tr('secret_run_not_run');
    return tr('secret_run_exit_code').replace('{code}', String(row.exitCode ?? 0));
  }

  build() {
    Column({ space: 12 }) {
      if (this.parsedResult) {
        Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
          Row({ space: 6 }) {
            SymbolGlyph($r('sys.symbol.key'))
              .fontSize(Tokens.cappedFontVp('caption', this.env.fontScale, this.env.isCompactSlab))
              .fontColor([this.statusTint(this.parsedResult.status)])
            Text(this.statusLabel(this.parsedResult.status))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontWeight(FontWeight.Medium)
              .fontColor(this.statusTint(this.parsedResult.status))
          }
          if (this.parsedResult.machine) {
            Text(this.parsedResult.machine)
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
          }
        }.width('100%')

        if (this.statusNote(this.parsedResult)) {
          Text(this.statusNote(this.parsedResult))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary)
            .width('100%')
        }

        ForEach(
          secretRunResultRows(this.parsedResult, this.parsedRun?.commands || []),
          (row: SecretRunResultRow, index: number) => {
            Column({ space: 6 }) {
              Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
                Text('$ ' + row.command)
                  .fontFamily('monospace')
                  .fontSize(Tokens.typeSize('codeBlock', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('codeBlock'))
                  .maxFontScale(Tokens.typeMaxScale('codeBlock'))
                  .fontColor(Colors.ink)
                  .wordBreak(WordBreak.BREAK_ALL)
                Text(this.outcomeText(row))
                  .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('label'))
                  .maxFontScale(Tokens.typeMaxScale('label'))
                  .fontFeature(Tokens.tabularNumerals)
                  .fontColor(row.outcome === 'exited' && row.exitCode === 0 ? Colors.positive : Colors.secondary)
              }.width('100%')

              if (row.withheld) {
                Row({ space: 6 }) {
                  SymbolGlyph($r('sys.symbol.lock_shield'))
                    .fontSize(Tokens.cappedFontVp('caption', this.env.fontScale, this.env.isCompactSlab))
                    .fontColor([Colors.working])
                  Text(tr('secret_run_withheld'))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.working)
                    .layoutWeight(1)
                }
                .width('100%')
                .padding(8)
                .backgroundColor(Colors.workingWash)
                .borderRadius(8)
              } else if (row.output) {
                Text(row.output)
                  .fontFamily('monospace')
                  .fontSize(Tokens.typeSize('codeBlock', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('codeBlock'))
                  .maxFontScale(Tokens.typeMaxScale('codeBlock'))
                  .lineHeight(Tokens.typeLineHeightVp('codeBlock', this.env.fontScale, this.env.isCompactSlab))
                  .fontColor(Colors.ink)
                  .wordBreak(this.wrap ? WordBreak.BREAK_WORD : WordBreak.NORMAL)
                  .width('100%')
                  .padding(10)
                  .backgroundColor(Colors.codeCanvas)
                  .borderRadius(8)
                  .copyOption(CopyOptions.LocalDevice)
                if (row.truncated) {
                  Text(tr('secret_run_truncated'))
                    .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontColor(Colors.secondary)
                    .width('100%')
                }
              }
            }
            .width('100%')
            .padding(10)
            .alignItems(HorizontalAlign.Start)
            .backgroundColor(Colors.subtle)
            .borderRadius(10)
          },
          (row: SecretRunResultRow, index: number) =>
            String(index) + ':' + row.command + ':' + row.outcome + ':' + String(row.exitCode ?? '') + ':' + String(row.withheld) + ':' + String(row.truncated) + ':' + row.output
        )
      } else if (stripToolResultTimestampHeaders(this.rawResultText())) {
        Text(stripToolResultTimestampHeaders(this.rawResultText()))
          .fontFamily('monospace')
          .fontSize(Tokens.typeSize('codeBlock', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('codeBlock'))
          .maxFontScale(Tokens.typeMaxScale('codeBlock'))
          .fontColor(Colors.ink)
          .width('100%')
          .padding(10)
          .backgroundColor(Colors.codeCanvas)
          .borderRadius(8)
          .copyOption(CopyOptions.LocalDevice)
      }
    }.width('100%').alignItems(HorizontalAlign.Start).id('chat.tool.secret_run')
  }
}

@ComponentV2
export struct SecretProviderSections {
  @Require @Param secretUsers: Record<string, Object>[];
  @Require @Param handoffRules: Record<string, Object>[];
  @Param saving: boolean = false;
  @Param readOnly: boolean = false;
  @Param resolveMachineName: (id: string) => string = (id: string): string => id;
  @Event onRemoveRule: (ruleId: string) => void = (_ruleId: string) => {};
  @Local private env: NativeEnvironment = nativeEnvironment;

  private userTitle(item: Record<string, Object>): string {
    const kind = Wire.text(item, 'kind');
    if (kind === 'launcher') {
      const name = Wire.text(item, 'launcher_name', Wire.text(item, 'launcher'));
      const rawMachine = Wire.text(item, 'machine');
      const machine = rawMachine ? (this.resolveMachineName(rawMachine) || rawMachine) : '';
      if (machine) {
        return tr('secret_provider_user_launcher_machine').replace('{name}', name).replace('{machine}', machine);
      }
      return tr('secret_provider_user_launcher').replace('{name}', name);
    }
    const ext = Wire.text(item, 'extension_name', Wire.text(item, 'extension'));
    const secret = Wire.text(item, 'secret_title', Wire.text(item, 'secret'));
    const base = tr('secret_provider_user_extension').replace('{name}', ext).replace('{secret}', secret);
    const entry = Wire.text(item, 'entry_title');
    return entry ? base + ' (' + entry + ')' : base;
  }

  private ruleTitle(rule: Record<string, Object>): string {
    const launcher = Wire.text(rule, 'launcher');
    const rawMachine = Wire.text(rule, 'machine');
    const machine = rawMachine ? (this.resolveMachineName(rawMachine) || rawMachine) : '';
    if (launcher && machine) {
      return tr('secret_provider_rule_line').replace('{launcher}', launcher).replace('{machine}', machine);
    }
    return launcher || machine || Wire.text(rule, 'id');
  }

  private confirmRemove(rule: Record<string, Object>): void {
    const id = Wire.text(rule, 'id');
    if (!id || this.saving || this.readOnly) return;
    this.getUIContext().showAlertDialog({
      title: tr('secret_provider_rule_remove_title'),
      message: tr('secret_provider_rule_remove_message'),
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('remove'), action: () => { this.onRemoveRule(id); } }
    });
  }

  build() {
    Column({ space: 12 }) {
      if (this.secretUsers.length > 0) {
        Column({ space: 6 }) {
          Text(tr('secret_provider_used_by'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .width('100%')
          ForEach(this.secretUsers, (item: Record<string, Object>, index: number) => {
            Column({ space: 2 }) {
              Text(this.userTitle(item))
                .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink)
                .width('100%')
              if (Wire.text(item, 'reference')) {
                Text(Wire.text(item, 'reference'))
                  .fontFamily('monospace')
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .wordBreak(WordBreak.BREAK_ALL)
                  .width('100%')
              }
            }
            .width('100%')
            .padding(10)
            .alignItems(HorizontalAlign.Start)
            .backgroundColor(Colors.surface)
            .borderRadius(PhoneStyle.cardRadius)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          }, (item: Record<string, Object>, index: number) =>
            String(index) + ':' + Wire.text(item, 'kind') + ':' + Wire.text(item, 'extension') + ':' +
            Wire.text(item, 'extension_name') + ':' + Wire.text(item, 'secret') + ':' + Wire.text(item, 'secret_title') + ':' +
            Wire.text(item, 'entry_title') + ':' + Wire.text(item, 'launcher') + ':' + Wire.text(item, 'launcher_name') + ':' +
            Wire.text(item, 'machine') + ':' + Wire.text(item, 'reference'))
          Text(tr('secret_provider_used_by_footer'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')
        }.width('100%').alignItems(HorizontalAlign.Start).id('extension.secret_users')
      }

      if (this.handoffRules.length > 0) {
        Column({ space: 6 }) {
          Text(tr('secret_provider_rules_title'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .width('100%')
          ForEach(this.handoffRules, (rule: Record<string, Object>, index: number) => {
            Row({ space: 8 }) {
              Column({ space: 2 }) {
                Text(this.ruleTitle(rule))
                  .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.ink)
                  .width('100%')
                if (Wire.text(rule, 'reference')) {
                  Text(Wire.text(rule, 'reference'))
                    .fontFamily('monospace')
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                    .wordBreak(WordBreak.BREAK_ALL)
                    .width('100%')
                }
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)

              if (!this.readOnly) {
                Button(tr('remove'), { type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL })
                  .constraintSize({ minHeight: Tokens.touch })
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.danger)
                  .backgroundColor(Color.Transparent)
                  .enabled(!this.saving)
                  .onClick(() => this.confirmRemove(rule))
                  .id('extension.handoff_rule.remove.' + Wire.text(rule, 'id'))
              }
            }
            .width('100%')
            .padding(10)
            .alignItems(VerticalAlign.Center)
            .backgroundColor(Colors.surface)
            .borderRadius(PhoneStyle.cardRadius)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          }, (rule: Record<string, Object>, index: number) =>
            (Wire.text(rule, 'id') || String(index)) + ':' + Wire.text(rule, 'launcher') + ':' +
            Wire.text(rule, 'machine') + ':' + Wire.text(rule, 'reference'))
          Text(tr('secret_provider_rules_footer'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')
        }.width('100%').alignItems(HorizontalAlign.Start).id('extension.handoff_rules')
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }
}
