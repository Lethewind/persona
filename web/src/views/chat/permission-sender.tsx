import { t } from "../../i18n";
import type { Interaction } from "../../lib/types";
import { OutboundSenderPicker, useOutboundSenderSelection, type OutboundToneAdaptState } from "./outbound-sender";

export interface PermissionSenderOptions {
  busy?: boolean;
}

/** In-card single-select sender switcher for manager-prepared outbound approval cards.
 *  Wraps the shared lazy `useOutboundSenderSelection` / `OutboundSenderPicker` primitive while keeping
 *  PermissionCard's exact approval-card semantics (`actionTone="allow"`, always-expanded radio list,
 *  and `data-permission-sender` marker). Without sender choices, a preview sender label or identity is
 *  shown read-only so the card still says who sends it. */
export function usePermissionSender(ix: Interaction, options: PermissionSenderOptions = {}) {
  const { busy = false } = options;
  const scopeKey = `${ix.id}\0${ix.created_at ?? ""}`;
  const selection = useOutboundSenderSelection({
    scopeKey,
    options: ix.sender_options,
    defaultSender: ix.default_sender,
    busy,
  });
  const preview = ix.message_preview;
  const senderLabel = preview?.sender_label?.trim() || "";
  const senderIdentity = preview?.sender_identity?.trim() || "";
  const senderKey = preview?.sender_key?.trim() || "";
  const readonlySender = senderLabel || senderIdentity || senderKey;

  const renderPicker = (tone?: OutboundToneAdaptState) => {
    if (selection.hasOptions) {
      return (
        <OutboundSenderPicker
          selection={selection}
          variant="cards"
          actionTone="allow"
          compactSingle={false}
          permissionMarker
          tone={tone}
        />
      );
    }
    if (!readonlySender) return null;
    return (
      <p
        data-permission-sender-readonly=""
        data-sender-label={senderLabel || undefined}
        data-sender-identity={senderIdentity || undefined}
        data-sender-key={senderKey || undefined}
        className="mt-2 flex min-w-0 flex-wrap items-baseline gap-1.5 text-xs text-ink-3"
      >
        <span className="shrink-0">{t("chat-interactions.outbound_sender_label")}</span>
        <span className="min-w-0 break-words font-medium text-ink-2">{readonlySender}</span>
      </p>
    );
  };

  return {
    scopeKey,
    selection,
    picker: renderPicker(),
    renderPicker,
    hasOptions: selection.hasOptions,
    selectedKey: selection.selectedKey,
    selected: selection.selected,
    canAllow: selection.canSend,
    payload: selection.payload,
    reviewToken: selection.reviewToken,
  };
}
