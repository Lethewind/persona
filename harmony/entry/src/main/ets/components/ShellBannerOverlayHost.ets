import type { UIContext } from '@kit.ArkUI';
import { computeToastBottomOffsetVp } from '../core/ShellRouteState';
import { Colors } from '../design/Colors';
import { ActiveRecordingsStore } from '../models/ActiveRecordingsStore';
import type { ActiveHubRecording } from '../core/SupervisionFleet';
import { Haptics } from '../platform/Haptics';
import { tr } from '../design/Strings';
import { ClientModel } from '../models/ClientModel';
import { DeviceFeatures } from '../models/DeviceFeatures';
import { ShellWorkstation } from '../models/ShellWorkstation';
import { toastCenter } from '../models/ToastCenter';
import { ResourceRow, Wire } from '../models/Wire';
import { NativeClipboardOfferWatcher } from '../platform/NativeClipboardOffer';
import { NativeEnvironment } from '../platform/NativeEnvironment';

// These strips consume space above Navigation. Floating layers stay in the
// root Stack, where ShellOverlayHost owns z-order and call banner metrics.
@ComponentV2
export struct ShellBannerOverlayHost {
  @Require @Param workstation: ShellWorkstation;
  @BuilderParam demo: () => void;
  @BuilderParam activeRecording: () => void;

  build() {
    Column({ space: 0 }) {
      if (this.workstation.wide() && this.workstation.paneFocusRingVisible && (this.workstation.focusedPane === 'master' || this.workstation.focusedPane === 'chat')) {
        Row({ space: 0 }) {
          Row()
            .width(this.workstation.effectiveMasterWidthVp())
            .height(2)
            .backgroundColor(this.workstation.focusedPane === 'master' ? Colors.link : Color.Transparent)
          Row()
            .layoutWeight(1)
            .height(2)
            .backgroundColor(this.workstation.focusedPane === 'chat' ? Colors.link : Color.Transparent)
        }
        .width('100%')
        .accessibilityText(tr(this.workstation.focusedPane === 'master' ? 'workstation_pane_master' : 'workstation_pane_chat'))
        .id('workstation.pane.focus_ring')
      }
      this.demo()
      this.activeRecording()
    }.width('100%')
  }
}

export function toastBottomOffset(ui: UIContext, environment: NativeEnvironment, bottomRoom: number): number {
  const keyboardVp = environment.keyboardHeightPx > 0 ? ui.px2vp(environment.keyboardHeightPx) : 0;
  const safeBottomVp = environment.safeBottomPx > 0 && environment.windowHeightPx > 0
    ? Math.max(0, ui.px2vp(environment.windowHeightPx - environment.safeBottomPx))
    : 0;
  return computeToastBottomOffsetVp(keyboardVp, safeBottomVp, bottomRoom);
}

export function isViewingActiveVoiceChat(deviceState: DeviceFeatures, detailModel: ClientModel,
  phoneTop: string, wide: boolean): boolean {
  if (!deviceState.voiceActive) return false;
  if (phoneTop !== 'session' && phoneTop !== 'conversation' && !wide) return false;
  const row = detailModel.selected;
  if (!row) return false;
  const machine = row.machine || (detailModel.demo ? 'demo-mac' : '');
  const session = row.session || row.id;
  return deviceState.isVoiceBoundTo(machine, session);
}

export function activeVoiceTarget(deviceState: DeviceFeatures, model: ClientModel): ResourceRow | undefined {
  const machine = deviceState.voiceBoundMachine;
  const session = deviceState.voiceBoundSession;
  if (!session) return;
  const pool = model.conversations.concat(model.sessions).concat(model.directorySessions);
  const existing = pool.find((r: ResourceRow) =>
    (r.session || r.id) === session && (!machine || !r.machine || r.machine === machine)
  );
  if (existing) return existing;
  const kind = deviceState.voiceBoundKind === 'conversation' ? 'conversation' : 'session';
  const fallback = ResourceRow.from(
    Wire.payload(['id', 'session_id', 'machine_id', 'title'], [session, session, machine, deviceState.voiceBoundTitle || session]),
    kind
  );
  fallback.machine = machine;
  fallback.session = session;
  return fallback;
}

export async function sendClipboardOffer(clipboardOffer: NativeClipboardOfferWatcher, model: ClientModel): Promise<void> {
  const machineName = clipboardOffer.activeOffer?.machineName || '';
  const sent = await clipboardOffer.sendOfferToMachine(model);
  if (sent) {
    toastCenter.success(tr('clipboard_offer_sent_toast').replace('{machine}', machineName));
  } else {
    toastCenter.error(tr('clipboard_offer_send_failed'));
  }
}

export async function insertClipboardOffer(clipboardOffer: NativeClipboardOfferWatcher, detail: () => ClientModel): Promise<void> {
  const text = await clipboardOffer.insertOfferIntoChat();
  if (text) {
    detail().insertDraftText(text);
    toastCenter.success(tr('clipboard_offer_inserted_toast'));
  }
}

export function confirmStopWorkspaceRecording(ui: UIContext, owner: ClientModel,
  recordings: ActiveRecordingsStore, item: ActiveHubRecording): void {
  const scope = owner.scope(), generation = owner.connectionGeneration();
  ui.showAlertDialog({
    title: tr('supervision_meeting_stop_title'),
    message: tr('supervision_meeting_stop_body'),
    primaryButton: { value: tr('supervision_meeting_keep_recording'), action: () => {} },
    secondaryButton: {
      value: tr('supervision_meeting_stop'),
      fontColor: Colors.danger,
      action: () => {
        if (!owner.owns(generation, scope)) return;
        Haptics.attention();
        void recordings.stopRecording(owner, item.id).then((state: 'stopping' | 'ended' | ''): void => {
          if (!owner.owns(generation, scope)) return;
          if (!state && recordings.lastError) {
            toastCenter.error(tr(recordings.lastError));
          }
        });
      }
    }
  });
}
