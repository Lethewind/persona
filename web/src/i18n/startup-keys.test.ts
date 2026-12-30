import { describe, expect, it } from "vitest";
import { startupMatcher } from "./startup-keys";
import startup from "./startup-namespaces.json";
import early from "./early-namespaces.json";
import modelIdMessages from "./locales/en/lib-model-id.json";
import emptyResponseMessages from "./locales/en/chat-empty-response.json";
import hubSettingsMessages from "./locales/en/settings-hubsettings.json";
import overviewMorningEn from "./locales/en/overview-morning.json";
import overviewMorningJa from "./locales/ja/overview-morning.json";
import overviewMorningZh from "./locales/zh-Hans/overview-morning.json";
import notifyMessages from "./locales/en/notify.json";
import assistantViewMessages from "./locales/en/lib-assistant-view.json";
import assistantCardMessages from "./locales/en/ui-assistantcard.json";
import extensionThemePickerMessages from "./locales/en/ui-extensionthemepicker.json";
import extensionThemePickerJa from "./locales/ja/ui-extensionthemepicker.json";
import extensionThemePickerZh from "./locales/zh-Hans/ui-extensionthemepicker.json";
import chatSearchEn from "./locales/en/chat-chatsearch.json";
import chatSearchJa from "./locales/ja/chat-chatsearch.json";
import chatSearchZh from "./locales/zh-Hans/chat-chatsearch.json";
import engineMessages from "./locales/en/lib-engines.json";
import loopMessages from "./locales/en/lib-loop-command.json";
import readinessMessages from "./locales/en/lib-readiness.json";
import workflowMessages from "./locales/en/lib-workflows.json";
import attachedPhotoMessages from "./locales/en/chat-attachedphotos.json";
import sidepanelMessages from "./locales/en/sidepanel.json";
import closeoutMessages from "./locales/en/chat-closeout.json";
import backgroundMessages from "./locales/en/chat-background.json";
import agentStatusMessages from "./locales/en/chat-agent-status.json";
import landMessageMessages from "./locales/en/chat-land-message.json";
import workgroupDetailMessages from "./locales/en/chat-workgroup-details.json";
import apiErrorDetailMessages from "./locales/en/chat-api-error-details.json";
import agentQuotaMessages from "./locales/en/lib-agent-quota.json";
import newAgentMessages from "./locales/en/lib-new-agent.json";
import shortcutMessages from "./locales/en/lib-shortcuts.json";
import nodeActionMessages from "./locales/en/lib-node-actions.json";
import dictationMessages from "./locales/en/chat-dictation.json";
import launcherHealthMessages from "./locales/en/lib-launcher-health.json";
import rewindEditMessages from "./locales/en/chat-rewind-edit.json";
import toneLabelsEn from "./locales/en/ui-look.json";
import toneLabelsJa from "./locales/ja/ui-look.json";
import toneLabelsZh from "./locales/zh-Hans/ui-look.json";
import workgroupLibMessages from "./locales/en/lib-work-groups.json";
import settingsLabsMessages from "./locales/en/settings-labs.json";
import inboxDetailEn from "./locales/en/inbox-inboxdetail.json";
import inboxDetailJa from "./locales/ja/inbox-inboxdetail.json";
import inboxDetailZh from "./locales/zh-Hans/inbox-inboxdetail.json";
import inboxEventEn from "./locales/en/inbox-inboxevent.json";
import inboxEventJa from "./locales/ja/inbox-inboxevent.json";
import inboxEventZh from "./locales/zh-Hans/inbox-inboxevent.json";
import inboxLineEn from "./locales/en/inbox-inboxline.json";
import inboxLineJa from "./locales/ja/inbox-inboxline.json";
import inboxLineZh from "./locales/zh-Hans/inbox-inboxline.json";
import inboxTaskLinkEn from "./locales/en/inbox-task-link.json";
import inboxTaskLinkJa from "./locales/ja/inbox-task-link.json";
import inboxTaskLinkZh from "./locales/zh-Hans/inbox-task-link.json";
import secondOpinionEn from "./locales/en/assistant-second-opinion.json";
import secondOpinionJa from "./locales/ja/assistant-second-opinion.json";
import secondOpinionZh from "./locales/zh-Hans/assistant-second-opinion.json";

describe("startupMatcher", () => {
  const inStartup = startupMatcher(["common", "settings.avatar", "todos.stage_"]);

  it("takes a whole namespace", () => {
    expect(inStartup("common.ok")).toBe(true);
    expect(inStartup("commons.ok")).toBe(false);
  });

  it("takes every key that begins with a listed one: its plural forms and suffixes too", () => {
    for (const key of ["settings.avatar", "settings.avatar_one", "settings.avatar_hint", "todos.stage_plan", "todos.stage_pr"]) expect(inStartup(key), key).toBe(true);
    for (const key of ["settings.theme", "settings.avata", "todos.stage", "todos.kicker_plan", "other.avatar"]) expect(inStartup(key), key).toBe(false);
  });

  it("leaves out one key of a listed namespace, and no other that begins like it", () => {
    const matcher = startupMatcher(["!common.back", "common", "settings.avatar", "!settings.avatar_hint"]);
    for (const key of ["common.ok", "common.back_to_chat", "settings.avatar", "settings.avatar_one"]) expect(matcher(key), key).toBe(true);
    for (const key of ["common.back", "common.back_one", "common.back_other", "settings.avatar_hint"]) expect(matcher(key), key).toBe(false);
  });

  it("takes nothing from an empty list", () => {
    expect(startupMatcher([])("common.ok")).toBe(false);
  });

  it("keeps retry available at startup and loads deferred controls' words with their readers", () => {
    const configured = startupMatcher(startup);
    expect(configured("chat-chatview.retry")).toBe(true);
    for (const key of [
      "lib-palette.switch_machine", "lib-palette.machine_keywords",
      "app.split_drop_bottom", "app.split_drop_right", "assistant-assistantchat.fresh_section_notice", "composer.busy",
      "chat-chatview.items_auto_retrying", "chat-chatview.items_load_failed", "chat-chatview.items_load_hint",
      "chat-chatview.items_load_hint_compose", "chat-chatview.items_load_timeout", "chat-chatview.items_load_unavailable",
      "chat-chatview.items_retrying", "chat-chatview.server_slow_retrying", "chat-chatview.sign_in_expired_action",
    ]) expect(configured(key), key).toBe(false);
  });

  it("ships all Tone labels with Appearance in every locale", () => {
    const configured = startupMatcher(startup);
    for (const key of ["tone", "tone_hint", "tone_light", "tone_dark", "tone_light_label", "tone_dark_label", "tone_in_use", "tone_option", "tone_default", "tone_graphite", "tone_dimmed", "tone_warm", "tone_midnight", "tone_oled", "tone_forest", "tone_lavender", "tone_paper", "nav_rail_side", "nav_rail_side_hint", "nav_rail_side_right", "nav_rail_side_left"] as const) {
      expect(configured(`ui-look.${key}`), key).toBe(false);
      for (const messages of [toneLabelsEn, toneLabelsJa, toneLabelsZh]) {
        expect(messages[key], key).toMatch(/\S/);
      }
    }
  });

  it("loads model ID hints and validation messages with the model editors", () => {
    const configured = startupMatcher(startup);
    for (const key of Object.keys(modelIdMessages)) expect(configured(`lib-model-id.${key}`), key).toBe(false);
  });

  it("keeps empty-response copy out of the first-screen catalogs", () => {
    const configured = startupMatcher(startup);
    for (const key of Object.keys(emptyResponseMessages)) expect(configured(`chat-empty-response.${key}`), key).toBe(false);
  });

  it("keeps the Hub error details out of the startup catalogs in all three languages", () => {
    const configured = startupMatcher(startup);
    for (const catalog of [overviewMorningEn, overviewMorningJa, overviewMorningZh]) {
      expect(catalog.hub_error_title).toMatch(/\S/);
      for (const [key, value] of Object.entries(catalog)) {
        if (!key.startsWith("hub_error_")) continue;
        expect(configured(`overview-morning.${key}`), key).toBe(false);
        expect(value, key).toMatch(/\S/);
      }
    }
  });

  it("keeps the Inbox's task and personal to-do copy in the lazy catalog for all three languages", () => {
    const configured = startupMatcher(startup);
    for (const key of [
      "linked_task", "suggested_task", "legacy_linked_task", "linked_personal_todo", "following_task",
      "confirm_task_link", "dismiss_task_link", "rebind_task_link", "unlink_task", "stop_following",
      "confirmed_task_toast", "confirm_task_failed", "dismiss_task_failed", "unlink_task_failed", "refresh_links_failed",
      "leader_session", "open_leader_session", "open_leader_session_unnamed",
    ] as const) {
      expect(configured(`inbox-inboxdetail.${key}`), key).toBe(false);
      for (const catalog of [inboxDetailEn, inboxDetailJa, inboxDetailZh]) expect(catalog[key], key).toMatch(/\S/);
    }
    for (const key of [
      "waiting_task", "waiting_external", "waiting_fallback_check",
      "thread_state_merged", "thread_state_closed",
      "agent_mode_continue", "agent_mode_new", "agent_readonly",
      "agent_tier", "agent_model", "agent_switch_new", "agent_readonly_toggle",
    ] as const) {
      expect(configured(`inbox-inboxevent.${key}`), key).toBe(false);
      for (const catalog of [inboxEventEn, inboxEventJa, inboxEventZh]) expect(catalog[key], key).toMatch(/\S/);
    }
    for (const key of ["kind_task", "kind_personal_todo"] as const) {
      expect(configured(`inbox-inboxline.${key}`), key).toBe(false);
      for (const catalog of [inboxLineEn, inboxLineJa, inboxLineZh]) expect(catalog[key], key).toMatch(/\S/);
    }
    expect(inboxDetailZh.linked_task).toBe("关联任务");
    expect(inboxDetailZh.suggested_task).toBe("可能相关");
    expect(inboxDetailZh.linked_personal_todo).toBe("已加入待办");
    for (const key of Object.keys(inboxTaskLinkEn)) {
      expect(configured(`inbox-task-link.${key}`), key).toBe(false);
    }
    for (const key of [
      "action_short", "menu_link_existing", "menu_create_task", "route_agent_if_live", "route_supervisor_first",
      "rebind_title", "rebind_from_notice", "rebind_current", "submit_rebind", "rebound_toast", "rebind_failed", "no_other_active_tasks",
      "mail_thread_grouping_hint",
    ] as const) {
      for (const catalog of [inboxTaskLinkEn, inboxTaskLinkJa, inboxTaskLinkZh]) expect(catalog[key], key).toMatch(/\S/);
    }
  });

  it("loads update pipeline copy with Hub settings", () => {
    const configured = startupMatcher(startup);
    const pipelineKeys = Object.keys(hubSettingsMessages).filter(key => /^(pipeline|progress)_/.test(key));
    expect(pipelineKeys).toContain("pipeline_title");
    for (const key of pipelineKeys) expect(configured(`settings-hubsettings.${key}`), key).toBe(false);
  });

  it("keeps reply translation feedback eager and menu-only words in the intent-loaded catalog", () => {
    const configured = startupMatcher(startup);
    for (const key of [
      "chat-messageactions.translate", "chat-messageactions.translating", "chat-messageactions.show_original",
      "chat-messageactions.copy", "chat-messageactions.edit_in_place", "rewind.edit_last",
    ]) expect(configured(key), key).toBe(true);
    for (const key of [
      "chat-messageactions.translation_failed", "chat-messageactions.done", "chat-messageactions.save_as_prompt",
      "chat-messageactions.fork", "chat-messageactions.fork_chat",
      "chat-messageactions.select_text", "chat-messageactions.pick",
      "rewind.menu", "rewind.conversation", "rewind.code_and_conversation", "rewind.confirm_code",
      "rewind.unsupported", "rewind.done_conversation", "rewind.hub_unsupported", "rewind.needs_full_device",
      "rewind.no_text", "rewind.input_kept",
    ]) expect(configured(key), key).toBe(false);
    for (const key of Object.keys(rewindEditMessages)) {
      expect(configured(`chat-rewind-edit.${key}`), key).toBe(false);
    }
  });

  it("keeps main-chat header feedback eager and defers clear and new-main action copy", () => {
    const configured = startupMatcher(startup);
    for (const key of [
      "back_to_main", "clear", "clear_failed", "close", "compact", "compacting", "compacted",
      "compact_failed", "compact_start_failed", "copy_info", "details", "knowledge", "new_main_ellipsis",
    ]) expect(configured(`assistant-assistantchat.${key}`), key).toBe(true);
    for (const key of [
      "new_main_done_carried", "new_main_done", "new_main_failed", "new_main_title", "new_main", "new_main_body",
      "carry_summary", "carry_summary_hint", "new_main_elsewhere", "open_archived",
    ]) expect(configured(`assistant-assistantchat.${key}`), key).toBe(false);
  });

  it("keeps notification copy out of the first-screen startup catalog", () => {
    const configured = startupMatcher(startup);
    expect(startup).not.toContain("notify");
    for (const key of Object.keys(notifyMessages)) expect(configured(`notify.${key}`), key).toBe(false);
  });

  it("keeps Inbox History's states and card titles out of startup", () => {
    const configured = startupMatcher(startup);
    for (const key of ["load_failed", "empty_all_title", "empty_all_body", "empty_filtered", "plan_title", "form_title", "link_title"]) {
      expect(configured(`notifications.${key}`), key).toBe(false);
    }
  });

  it("defers assistant-view and body-only assistantcard strings while keeping shell and bubble keys eager", () => {
    const configured = startupMatcher(startup);
    for (const key of Object.keys(assistantViewMessages)) expect(configured(`lib-assistant-view.${key}`), key).toBe(false);
    const eagerCardKeys = new Set(["cannot_open", "from_card", "unavailable"]);
    for (const key of Object.keys(assistantCardMessages)) {
      expect(configured(`ui-assistantcard.${key}`), key).toBe(eagerCardKeys.has(key));
    }
  });

  it("loads the words of the after-paint lines, a model error's fix and a /loop draft with their readers", () => {
    const configured = startupMatcher(startup);
    // the engine switch line (views/chat/EngineSwitchDivider.tsx)
    for (const key of ["engine_switched", "engine_continued", "engine_resumed", "engine_handoff_view", "compact_handoff"]) expect(configured(`chat-lines.${key}`), key).toBe(false);
    // lib/loop-hint.ts
    for (const key of Object.keys(loopMessages)) expect(configured(`lib-loop-command.${key}`), key).toBe(false);
    // lib/turn-error-help.ts; the notice about a chat's new Agent (views/assistant/MainChatAgentNotice.tsx) shares one
    const shared = "turn_upstream_invalid_argument_switch";
    const turn = Object.keys(readinessMessages).filter((key) => key.startsWith("turn_"));
    expect(turn).toContain(shared);
    for (const key of turn) expect(configured(`lib-readiness.${key}`), key).toBe(key === shared);
    // the setup card's buttons stay
    for (const key of Object.keys(readinessMessages).filter((k) => /^(action|send)_/.test(k))) expect(configured(`lib-readiness.${key}`), key).toBe(true);
  });

  it("keeps only the cold engine, workflow and side-panel words in startup", () => {
    const configured = startupMatcher(startup);
    const catalogs: Record<string, Record<string, string>> = {
      "lib-engines": engineMessages,
      "lib-workflows": workflowMessages,
      "chat-attachedphotos": attachedPhotoMessages,
      sidepanel: sidepanelMessages,
    };
    // Prefix entries deliberately retain conversation_tasks_empty too.
    const eager: Record<string, Set<string>> = {
      "lib-engines": new Set(),
      // A workflow agent's words load with the strip and the run detail, which load after the first screen (#44953).
      "lib-workflows": new Set(["untitled", "running_in_background", "line_name", "line_more"]),
      // the photo blocks draw from a chunk of their own (views/chat/LazyPhotos.tsx), which waits for the rest of the
      // catalog like every lazy import, so their words load with it (#23435)
      "chat-attachedphotos": new Set(),
      // The panel's header and its Back, Close and expand controls load with the panel; the background tab label also
      // names the first-screen top bar (#44103), and ExtensionSlots reads sidepanel.back for extension subpages (#50303).
      sidepanel: new Set(["back", "background", "conversation_tasks", "conversation_tasks_empty"]),
    };
    for (const [namespace, messages] of Object.entries(catalogs)) {
      for (const name of Object.keys(messages)) {
        const key = `${namespace}.${name}`;
        expect(configured(key), key).toBe(eager[namespace].has(name));
      }
    }
  });

  it("loads closeout and secondary detail words after the first screen", () => {
    const configured = startupMatcher(startup);
    const deferredCatalogs: Record<string, Record<string, string>> = {
      "chat-closeout": closeoutMessages,
      "chat-background": backgroundMessages,
      "chat-agent-status": agentStatusMessages,
      "chat-land-message": landMessageMessages,
      "chat-workgroup-details": workgroupDetailMessages,
      "chat-api-error-details": apiErrorDetailMessages,
      "lib-agent-quota": agentQuotaMessages,
      "lib-shortcuts": shortcutMessages,
      "lib-node-actions": nodeActionMessages,
      "chat-dictation": dictationMessages,
      "lib-launcher-health": launcherHealthMessages,
    };
    for (const [namespace, messages] of Object.entries(deferredCatalogs)) {
      for (const name of Object.keys(messages)) {
        const key = `${namespace}.${name}`;
        expect(configured(key), key).toBe(false);
      }
    }
    for (const key of Object.keys(workgroupLibMessages)) {
      expect(configured(`lib-work-groups.${key}`), `lib-work-groups.${key}`).toBe(!key.startsWith("live_"));
    }
    expect(configured("chat-composer.dictate")).toBe(true);
    for (const key of [
      "assistant-tasks.tray_finished",
      "lib-state-labels.needs_you",
      "assistant-tasks.tray_review",
      "assistant-tasks.tray_running",
      "assistant-tasks.tray_verify",
    ]) {
      expect(configured(key), key).toBe(true);
    }
    expect(typeof newAgentMessages.start_refused).toBe("string");
    expect(configured("lib-new-agent.start_refused")).toBe(false);
    expect(configured("terminal-full.cmd_terminal_mode")).toBe(false);
    for (const key of [
      "chat-interactions.reason_deny_submit",
      "chat-interactions.reason_blocks_allow",
      "chat-interactions.clear_deny_note",
      "chat-interactions.outbound_sender_label",
      "chat-interactions.outbound_sender_choose",
      "chat-interactions.outbound_sender_unavailable",
      "inbox-larkcomposer.attachments_native_only",
      "chat-interactions.outbound_sender_pick_required",
      "chat-interactions.outbound_sender_pick_available",
      "chat-interactions.outbound_sender_none_available",
      "chat-interactions.outbound_sender_pick_send",
      "chat-interactions.outbound_sender_pick_available_send",
      "chat-interactions.outbound_sender_none_available_send",
      "chat-interactions.outbound_scope_owner_dm",
      "chat-interactions.outbound_scope_bot_dm",
      "chat-interactions.outbound_tone_drafted_bot",
      "chat-interactions.outbound_tone_drafted_user",
      "chat-interactions.outbound_tone_to_user",
      "chat-interactions.outbound_tone_to_bot",
      "chat-interactions.outbound_tone_converting",
      "chat-interactions.outbound_tone_converted_user",
      "chat-interactions.outbound_tone_converted_bot",
      "chat-interactions.outbound_tone_restore",
      "chat-interactions.outbound_tone_retry",
      "chat-interactions.outbound_tone_failed",
      "chat-interactions.outbound_tone_unchanged",
      "agents-agentsview.cannot_send",
      "assistant-tasks.summary_collapse",
      "assistant-tasks.tray_empty_parked",
      "assistant-tasks.tray_empty_pending",
      "assistant-tasks.tray_empty_progress",
      "assistant-tasks.tray_empty_review",
      "assistant-tasks.tray_empty_verify",
      "assistant-tasks.tray_shelved_hint",
      "assistant-tasks.tray_shelved_one",
      "assistant-tasks.tray_shelved_other",
      "chat-comments.edit",
      "chat-comments.list_label",
      "chat-comments.remove",
      "lib-lark-pins.hub_upgrade",
      "lib-todos.context_title",
      "lib-todos.same_chat",
      "lib-todos.spawned",
      "lib-todos.with_project",
      "settings.avatar",
      "todos.ask_held",
      "worktree.menu_new",
    ]) {
      expect(configured(key), key).toBe(false);
    }
  });

  it("defers settings theme picker, full conversation menu, and lazy assistant-tasks copy while keeping eager startup keys", () => {
    const configured = startupMatcher(startup);
    expect(startup).not.toContain("ui-extensionthemepicker");
    for (const key of Object.keys(extensionThemePickerMessages)) {
      expect(configured(`ui-extensionthemepicker.${key}`), key).toBe(false);
    }
    expect(configured("chat-chatsearch.category_text")).toBe(false);
    expect(configured("ui-look.accent")).toBe(false);
    for (const copy of [
      [extensionThemePickerMessages, chatSearchEn, toneLabelsEn],
      [extensionThemePickerJa, chatSearchJa, toneLabelsJa],
      [extensionThemePickerZh, chatSearchZh, toneLabelsZh],
    ] as const) {
      const [picker, search, look] = copy;
      for (const label of [picker.label, picker.default, search.category_text, look.accent]) expect(label).toMatch(/\S/);
    }

    for (const key of ["actions", "archive", "archived", "unarchived", "undo"]) {
      expect(configured(`conversation-menu.${key}`), key).toBe(true);
    }
    for (const key of ["rename", "delete", "end", "make_leader", "copy_id"]) {
      expect(configured(`conversation-menu.${key}`), key).toBe(false);
    }

    // a hand-off's card and why a task did not start (#50622): with the card, ahead of the rest of the words
    const withCard = startupMatcher(early);
    for (const key of ["handoff_wake_active", "handoff_gone", "handoff_closed", "start_cause_offline", "start_failed", "start_failed_short", "start_failed_details"]) {
      expect(configured(`assistant-tasks.${key}`), key).toBe(false);
      expect(withCard(`assistant-tasks.${key}`), key).toBe(true);
    }
    for (const key of ["plan_start", "plan_waiting", "today_title", "workspace", "perm_inherited", "dispatch_reason_first", "review_title", "calendar_added", "reminder_added", "on_iphone"]) {
      expect(configured(`assistant-tasks.${key}`), key).toBe(false);
    }
  });

  it("keeps aggregated background review copy out of the first-screen catalog", () => {
    const configured = startupMatcher(startup);
    expect(startup).not.toContain("chat-delegate.review_group_");
    expect(configured("chat-delegate.review_group_same")).toBe(false);
    expect(configured("chat-delegate.review_group_mixed")).toBe(false);
  });

  it("keeps immediate Escape feedback ready and leaves settings and popover copy to their chunks", () => {
    const configured = startupMatcher(startup);
    expect(configured("chat-chatview.escape_again")).toBe(true);
    for (const key of ["settings-shortcutsettings.escape", "settings-shortcutsettings.escape_hint",
      "sidebar.nav_history_hint_back_to", "sidebar.nav_history_hint_forward_to",
      "lib-connection.detail_online", "lib-connection.detail_no_network", "lib-connection.detail_restarting"]) {
      expect(configured(key), key).toBe(false);
    }
  });

  it("keeps settings-labs copy off the first screen", () => {
    const configured = startupMatcher(startup);
    expect(startup.filter((entry) => entry === "settings-labs" || entry.startsWith("settings-labs."))).toEqual([]);
    for (const key of Object.keys(settingsLabsMessages)) {
      expect(configured(`settings-labs.${key}`), key).toBe(false);
    }
  });

  it("keeps assistant-second-opinion copy off the first screen in all three languages", () => {
    const configured = startupMatcher(startup);
    expect(startup.filter((entry) => entry === "assistant-second-opinion" || entry.startsWith("assistant-second-opinion."))).toEqual([]);
    for (const key of Object.keys(secondOpinionEn)) {
      expect(configured(`assistant-second-opinion.${key}`), key).toBe(false);
      for (const catalog of [secondOpinionEn, secondOpinionJa, secondOpinionZh]) {
        expect(catalog[key as keyof typeof secondOpinionEn], key).toMatch(/\S/);
      }
    }
  });
});
