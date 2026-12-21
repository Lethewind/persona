import { memo, useEffect, useId, useRef, useState } from "react";
import { itemRoute, itemKey, sameItem, uncertainReplyKey, useInbox, type InboxItem } from "../../lib/inbox";
import { handOffToMain, getInbox, loadRoutedItem, suggestionAct } from "../../lib/inbox-more";
import { chainTime, suggestionButtons } from "../../lib/inbox-events";
import { handoffCardBody, handoffCardState, wrapUpWait, type HandoffCardBody, type HandoffCardState } from "../../lib/handoff-card";
import { later, useFeed, type FeedItem } from "../../lib/feed";
import { navigate } from "../../lib/router";
import { errorText } from "../../lib/api";
import { uuid } from "../../lib/format";
import { Button, cx, IconButton, Menu, toast, useMenu } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { CardBlock, CardHead, CardQuestion } from "../../ui/CardHead";
import { ReplyDraftEditor } from "../../ui/ReplyDraftEditor";
import { Disclosure } from "../../ui/Disclosure";
import { TaskRowFrame, TaskRowLine } from "./TaskRowFrame";
import { t } from "../../i18n";
import { useScope } from "../../lib/current-assistant";
import { sameManager } from "../../lib/manager-choice";
import { OutboundSenderPicker, useOutboundSenderSelection, useOutboundToneAdapt } from "../chat/outbound-sender";
import { invalidateInboxSenders, isEligibleInboxSenderItem, isSenderInvalidationCode, useInboxSenders } from "../inbox/outbound-senders";
import { BoundMentions, ReplyRichText } from "../inbox/ReplyBody";

// A hand-off conversation's write-back as a card in the chat (#5932, docs/assistant/inbox.md "Item actions"): the
// item's summary, the reply or conclusion, and Send / OK, which confirm the item's suggestion. The item is the one home
// of the request: the card reads it for whether it can still be sent and how it ended, and is not counted in Needs you.

/** The item the card is about: the list's, else the history's, asked for once when neither has it. */
function useCardItem(id: string): { item?: InboxItem; asking: boolean } {
  const scope = useScope("installed");
  const item = useInbox((s) => s.items.find((x) => x.id === id && scope.has(x.manager)) ?? s.history.find((x) => x.id === id && scope.has(x.manager)));
  const loaded = useInbox((s) => s.loaded);
  const asking = useInbox((s) => s.routing.some((k) => k.endsWith(`\u0000${id}`)));
  useEffect(() => {
    if (id && !item && loaded) void loadRoutedItem(id, scope.several ? scope.id : undefined);
  }, [id, item, loaded, scope.several, scope.id]);
  return { item, asking: !item && (asking || !loaded) };
}

/** Reuse the card already in this page, or its existing Inbox home when it is outside the rendered history. */
function revealCurrentSuggestion(item: InboxItem) {
  const suggestion = item.suggestion;
  const card = suggestion && [...document.querySelectorAll<HTMLElement>('[data-testid="handoff-card"]')].find((el) =>
    el.dataset.inboxRef === item.id && el.dataset.suggestionVersion === String(suggestion.version) &&
    el.dataset.conversation === suggestion.conversation?.session_id && sameManager(el.dataset.manager || undefined, item.manager) &&
    el.dataset.state !== "later");
  if (card) {
    card.scrollIntoView?.({ block: "nearest" });
    card.focus({ preventScroll: true });
  } else navigate(itemRoute(item));
}

function sourceName(card: HandoffCardBody): string {
  if (card.source === "mail") return card.account || t("lib-inbox.kind_mail");
  if (card.source === "lark") return card.account || t("lib-inbox.lark");
  return card.account || card.source;
}

export const HandoffCard = memo(function HandoffCard({ item: feed }: { item: FeedItem }) {
  const menu = useMenu();
  const card = handoffCardBody(feed);
  const id = feed.ref ?? "";
  const { item } = useCardItem(id);
  // only the newest card about the item in this conversation says how the item ended; older ones were replaced
  const newest = useFeed((s) => {
    const mine = (s.feeds[feed.conversation] ?? []).filter((x) => x.kind === "inbox_suggestion" && x.ref === feed.ref);
    return mine.length === 0 || mine[mine.length - 1].id === feed.id;
  });
  const sending = useInbox((s) => !!item && s.sending.includes(itemKey(item)));
  const deferred = useFeed((s) => !!s.later[feed.id]);
  const [text, setText] = useState<string | null>(null);
  const headingId = useId();
  const uncertain = useInbox((s) => card && item ? s.uncertainReplies?.[uncertainReplyKey(item, card.version, feed.conversation)] : undefined);
  const st: HandoffCardState | undefined = card && id
    ? (uncertain ? { state: "uncertain", attempt: uncertain } : handoffCardState(card, feed.conversation, item, newest))
    : undefined;
  const live = st?.state === "live" && !!item;
  const reply = card?.kind === "reply";
  const targetStale = Boolean((live || st?.state === "failed") && reply && item?.suggestion?.target_stale &&
    item.suggestion.version === card?.version && item.suggestion.conversation?.session_id === feed.conversation);
  const retryable = Boolean(!targetStale && st?.state === "failed" && st.retryable && reply && item);
  const lockedAttempt = Boolean((st?.state === "sending" || st?.state === "uncertain") && reply && item);
  const showSenderPicker = Boolean(
    card && id && reply && item && !deferred && !targetStale
    && isEligibleInboxSenderItem(item)
    && !(item.suggestion?.changes?.length)
    && (live || retryable || lockedAttempt),
  );
  const senders = useInboxSenders({
    itemId: item?.id,
    manager: item?.manager,
    version: card?.version,
    enabled: showSenderPicker,
  });
  const { refresh: refreshSenders } = senders;
  const prevRetryableRef = useRef(retryable);
  useEffect(() => {
    const was = prevRetryableRef.current;
    prevRetryableRef.current = retryable;
    if (!was && retryable && showSenderPicker) {
      refreshSenders();
    }
  }, [retryable, showSenderPicker, refreshSenders]);
  const senderScope = `${item ? itemKey(item) : id}\0${card?.version ?? ""}\0${feed.conversation}`;
  const sender = useOutboundSenderSelection({
    scopeKey: senderScope,
    options: senders.options,
    defaultSender: senders.defaultSender,
    busy: sending || lockedAttempt,
    loading: showSenderPicker && senders.loading,
  });
  const toneAdapt = useOutboundToneAdapt(sender, {
    scopeKey: senderScope,
    enabled: Boolean(showSenderPicker && live && reply && !targetStale),
    text: text ?? card?.text ?? "",
    onApplyText: setText,
    manager: item?.manager,
    disabled: sending || lockedAttempt,
  });
  if (!card || !id || !st) return null;
  const attempt = "attempt" in st ? st.attempt : undefined;
  const draft = text ?? card.text;
  const bodyText = st.state === "sent" ? st.text : attempt?.text ?? card.text;
  const mentions = attempt?.mentions ?? (live ? item?.suggestion?.mentions : undefined) ?? card.mentions;
  const onSendError = (code?: string) => {
    if (item && isSenderInvalidationCode(code)) invalidateInboxSenders(item.id, item.manager);
  };
  const confirm = async () => {
    if (!item || (reply && (!sender.canSend || toneAdapt.converting))) return;
    const body = reply && draft !== card.text ? draft : undefined;
    const sel = reply ? sender.effectiveSelected : undefined;
    if (sel || showSenderPicker) await suggestionAct(item, "confirm", body, undefined, card.version, sel, onSendError);
    else await suggestionAct(item, "confirm", body);
  };
  const retry = async () => {
    if (!item || !sender.canSend) return;
    const sel = sender.effectiveSelected;
    if (sel || showSenderPicker) await suggestionAct(item, "confirm", undefined, undefined, card.version, sel, onSendError);
    else await suggestionAct(item, "confirm", undefined, undefined, card.version);
  };
  const heading = (() => {
    switch (st.state) {
      case "sent":
        return t("assistant-handoffcard.sent");
      case "self":
        return t("assistant-handoffcard.self_replied");
      case "filed":
        return reply ? t("assistant-handoffcard.filed_not_sent") : t("assistant-handoffcard.conclusion_filed");
      case "replaced":
        return t("assistant-handoffcard.replaced");
      case "failed": return t("assistant-handoffcard.failed");
      case "sending": return t("assistant-handoffcard.sending");
      case "uncertain": return t("assistant-handoffcard.uncertain");
      default:
        return reply ? t("assistant-handoffcard.reply_as_you", { title: card.title }) : t("assistant-handoffcard.conclusion");
    }
  })();
  const resolved = st.state !== "live" && st.state !== "unknown";
  if (live && deferred) {
    // Later: one line until it is opened again; the item waits in the Inbox meanwhile
    return (
      <button type="button" onClick={() => later(feed.id, false)} data-testid="handoff-card" data-state="later" className="flex min-w-0 items-center gap-1.5 self-start rounded-full bg-field px-3 py-1.5 text-xs text-ink-2 hover:bg-hover">
        <Icon name="inbox" size={12} className="shrink-0" />
        <span className="min-w-0 truncate">{t("assistant-handoffcard.later_line", { title: card.title })}</span>
      </button>
    );
  }
  // colour only for what happened to the words (card audit P1, Q2): sent green, failed red; waiting or settled, plain ink
  const ink = st.state === "sent" ? "text-green" : st.state === "failed" ? "text-red" : "text-ink-2";
  const icon = st.state === "sent" || st.state === "self" ? "check" : st.state === "failed" || st.state === "uncertain" ? "alertCircle" : st.state === "sending" ? "clock" : resolved ? "archive" : reply ? "pencil" : "flag";
  const hasNewer = !!item?.suggestion && (item.suggestion.version !== card.version || item.suggestion.conversation?.session_id !== feed.conversation);
  // Later where the suggestion's actions list it, once the hub declares the card (`body.card`, #24104): a manager
  // between #19151 and then lists the buttons without Later, which every live card offered
  const declared = Boolean(feed.body?.card && typeof feed.body.card === "object");
  const offersLater = !declared || Boolean(item?.suggestion?.actions?.includes("later"));
  return (
    <div className="flex flex-col gap-2.5 rounded-card bg-surface p-4 shadow-card focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
      tabIndex={-1} role="group" aria-labelledby={headingId} data-testid="handoff-card" data-state={st.state}
      data-inbox-ref={id} data-suggestion-version={card.version} data-conversation={feed.conversation} data-manager={item?.manager ?? ""}>
      {/* the shell every waiting card has (card audit P1): what it waits on you for, the item it is about on a line of its
          own, the one question, the words that go out in a neutral block; colour only for what happened to them */}
      <div className="flex flex-col gap-1.5">
        <CardHead
          word={st.state === "live" ? t(reply ? "assistant-handoffcard.head_reply" : "assistant-handoffcard.head_other") : heading}
          name={[card.title, sourceName(card)].filter(Boolean).join(" · ")}
          nameLine
          settled={resolved && st.state !== "failed"}
          right={item && !targetStale && (
            <button type="button" onClick={() => navigate(itemRoute(item))} className="touch-hit rounded-control px-1.5 py-0.5 hover:bg-hover hover:text-ink">
              {t("assistant-handoffcard.open_in_inbox")}
            </button>
          )}
        />
        {st.state === "live" && reply && <CardQuestion>{t("assistant-handoffcard.question_send_back")}</CardQuestion>}
      </div>
      <CardBlock tone={st.state === "sent" ? "sent" : resolved && st.state !== "failed" ? "settled" : "neutral"} labelId={headingId}
        label={<><Icon name={icon} size={12} className={cx("shrink-0", ink)} /><span className={cx("min-w-0 truncate", ink)}>{st.state === "live" ? t(reply ? "assistant-handoffcard.reply_as_you" : "assistant-handoffcard.conclusion", { title: card.title }) : heading}</span></>}>
        {live && reply ? (
          <>
            <ReplyDraftEditor
              value={draft}
              onChange={(e) => setText(e.target.value)}
              readOnly={targetStale}
              aria-labelledby={headingId}
              editHint={t("assistant-task-actions.draft_editable")}
              className="text-sm"
            />
            <BoundMentions text={draft} mentions={mentions} className="pt-1" />
          </>
        ) : (
          <>
            <ReplyRichText text={bodyText} />
            <BoundMentions text={bodyText} mentions={mentions} sent={st.state === "sent"} className="pt-1" />
          </>
        )}
      </CardBlock>
      {/* the item's summary, what led here: one press away under the words that go out */}
      {card.recap && (
        <Disclosure kind="details" testId="handoff-card-recap" panelClassName="pt-1">
          <div className="flex flex-col gap-0.5">
            <span className="text-label font-semibold text-ink-2">{t("assistant-handoffcard.summary")}</span>
            <span className="whitespace-pre-line text-meta [overflow-wrap:anywhere]">{card.recap}</span>
          </div>
        </Disclosure>
      )}
      {attempt && Number.isFinite(Date.parse(attempt.at)) && <time dateTime={attempt.at} className="text-xs text-ink-3" data-testid="handoff-attempt-time">{chainTime(attempt.at)}</time>}
      {st.state === "uncertain" && <div className="text-sm text-ink-2" role="status">{t("assistant-handoffcard.uncertain_hint")}</div>}
      {st.state === "sending" && <div className="text-sm text-ink-2" role="status">{t("assistant-handoffcard.sending_hint")}</div>}
      {st.state === "failed" && !targetStale && <div className="text-sm text-ink-2" role="status">
        {t(st.retryable ? "assistant-handoffcard.retry_hint" : "assistant-handoffcard.failed_hint")}
        {st.retryable && attempt?.retry_after ? " " + t("assistant-handoffcard.retry_after", { seconds: Math.ceil(attempt.retry_after) }) : ""}
      </div>}
      {showSenderPicker && <OutboundSenderPicker selection={sender} tone={toneAdapt} className="mt-0" />}
      {(retryable || hasNewer) && <div className="flex flex-col gap-2 sm:flex-row">
        {retryable && <Button tone="accent" className="min-h-11" busy={sending} disabled={sending || !sender.canSend} onClick={() => void retry()} testId="handoff-card-retry">{t("assistant-handoffcard.retry")}</Button>}
        {hasNewer && item && <Button className="min-h-11" onClick={() => revealCurrentSuggestion(item)} testId="handoff-card-current">{t("assistant-handoffcard.current_suggestion")}</Button>}
      </div>}
      {card.note && !resolved && <div className="text-xs text-ink-2 [overflow-wrap:anywhere]">{card.note}</div>}
      {targetStale && item && (
        <>
          <p role="status" className="text-sm text-ink-2">{t("inbox-inboxevent.reply_target_changed")}</p>
          <Button className="min-h-11 self-start" onClick={() => navigate(itemRoute(item))} testId="handoff-card-review">{t("assistant-handoffcard.open_in_inbox")}</Button>
        </>
      )}
      {live && !targetStale && (
        <div className="flex items-center gap-2">
          <Button tone="accent" busy={sending} disabled={reply && (!draft.trim() || !sender.canSend || toneAdapt.converting)} onClick={() => void confirm()} className="min-h-11 max-sm:flex-1 sm:ml-auto" testId="handoff-card-confirm">
            {suggestionButtons({ version: card.version, kind: card.kind, text: card.text }).confirm}
          </Button>
          {/* Later is in ⋯, as on a decision and a draft (#23314), where the hub offers it (#24222) */}
          {offersLater && <IconButton icon="more" label={t("assistant-task-actions.more_actions")} onClick={menu.open} active={Boolean(menu.anchor)} disabled={sending} size={44} />}
          {offersLater && menu.anchor && (
            <Menu anchor={menu.anchor} onClose={menu.close} side="top" align="right" width={264} items={[
              { key: "later", label: t("assistant-task-actions.later"), detail: t("assistant-task-actions.later_detail"), onSelect: () => later(feed.id) },
            ]} />
          )}
        </div>
      )}
    </div>
  );
});

/** The Wrap up tray's rows (#24989): one per Inbox item handed to this conversation that is still open, which asks the
 *  conversation for the final summary and reply through the same hand-off (the item's id goes with it). A row whose
 *  item has a suggestion waiting for the owner says so in its state column ("To send" / "To confirm"); one handled with
 *  nothing waiting is gone (wrapUpItems). These were a second row of blue chips over the composer until the capsule
 *  row took them in; the list itself is read in views/assistant/Tasks.tsx, so the entry can count without this chunk. */
export const WrapUpRows = memo(function WrapUpRows({ items }: { items: readonly InboxItem[] }) {
  const [busy, setBusy] = useState<string | null>(null);
  if (!items.length) return null;
  const wrapUp = async (it: InboxItem) => {
    if (it.suggestion) {
      revealCurrentSuggestion(it);
      return;
    }
    setBusy(it.id);
    try {
      await handOffToMain(it, t("assistant-handoffcard.wrap_up_ask"), uuid(), true);
      const { items, history } = getInbox();
      const current = items.find((row) => sameItem(row, it)) ?? history.find((row) => sameItem(row, it));
      if (current?.suggestion) revealCurrentSuggestion(current);
    } catch (e) {
      toast(t("assistant-handoffcard.wrap_up_failed", { error: errorText(e) }), "error");
    } finally {
      setBusy(null);
    }
  };
  return (
    <>
      {items.map((it) => {
        const matches = items.filter((other) => other.title === it.title);
        const source = [it.where, it.sender, it.account_name].find((label) => label && label !== it.title);
        // what tells two items with one title apart, under the title as every tray row's line
        const line = [matches.length > 1 ? `#${matches.indexOf(it) + 1}` : undefined, source].filter(Boolean).join(" · ");
        const wait = wrapUpWait(it);
        return (
          <TaskRowFrame
            key={itemKey(it)}
            data-testid="wrap-up-row"
            data-wrap-up-item={it.id}
            disabled={busy !== null}
            onClick={() => void wrapUp(it)}
            mark={<Icon name={busy === it.id ? "clock" : "inbox"} size={13} className="text-ink-3" />}
            title={it.title}
            titleTooltip={it.title}
            line={line ? <TaskRowLine title={line}>{line}</TaskRowLine> : undefined}
            // the note the chip drew white-on-accent (under AA) is a word in the row's state column instead
            state={wait ? t(wait === "send" ? "assistant-handoffcard.wrap_up_to_send" : "assistant-handoffcard.wrap_up_to_confirm") : undefined}
            stateClass="text-ink-2"
            stateAttrs={{ "data-testid": wait ? "wrap-up-wait" : undefined, "data-wrap-up-wait": wait }}
          />
        );
      })}
    </>
  );
});

