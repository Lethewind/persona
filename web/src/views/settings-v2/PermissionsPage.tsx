// Settings v2 polished Permissions page (#23508):
// Organizes default permissions & per-purpose overrides (SafetyApprovalsSettings), read-only protection
// & approval routing, device-local outward action confirmations (LocalApprovalSettings), exact approval
// replies, outbound message policy (lazy OutboundMessages), and standing authorizations (lazy
// StandingAuthorizations) — preserving every safety confirmation, warning, and lazy chunk boundary.
import { Suspense, useCallback, useEffect, useId, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { lazyPage } from "../../lib/lazy-page";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { Button, cx, Loading, toast } from "../../ui/atoms";
import { textareaClass } from "../assistant/parts";
import { PageBoundary } from "../PageBoundary";
import { LocalApprovalSettings } from "../settings/LocalApprovalSettings";
import { ConfigurationManager } from "../settings/ConfigurationManager";
import { SafetyApprovalsSettings } from "../settings/SafetyApprovalsSettings";
import { Group, Row, settingsFieldClass, Switch } from "../settings/SettingsParts";
import { AgentApprovalRouting, type AgentRoutingProfile } from "./AgentApprovalRouting";

const OutboundMessages = lazyPage(() => import("../settings/OutboundMessages").then((m) => m.OutboundMessages));
const StandingAuthorizations = lazyPage(() => import("../settings/StandingAuthorizations").then((m) => m.StandingAuthorizations));

interface PermissionsProfile extends AgentRoutingProfile {
  manager?: string;
  readonly_mode?: "sandbox" | "prompt";
  approval_mirror_main?: boolean;
  approval_inline_preview?: boolean;
  approval_inline_preview_max_chars?: number;
  owner_reply_approval?: boolean;
  persistent_owner_action_cards?: boolean;
  owner_reply_approval_phrases?: string[];
}

export interface PermissionsPageProps {
  manager?: string;
}

export function PermissionsPage({ manager }: PermissionsPageProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner);
  return (
    <ConfigurationManager manager={manager}>
      {(target) => (
        <PermissionsPageInner key={JSON.stringify([target, owner])} manager={target} />
      )}
    </ConfigurationManager>
  );
}

function PermissionsPageInner({ manager }: { manager: string }) {
  const [info, setInfo] = useState<PermissionsProfile | null>(null);
  const [error, setError] = useState("");
  const [reload, setReload] = useState(0);
  const [readonlyBusy, setReadonlyBusy] = useState(false);
  const [mirrorBusy, setMirrorBusy] = useState(false);
  const [inlinePreviewBusy, setInlinePreviewBusy] = useState(false);
  const [inlinePreviewMaxCharsDraft, setInlinePreviewMaxCharsDraft] = useState("");
  const [inlinePreviewMaxCharsError, setInlinePreviewMaxCharsError] = useState("");
  const [ownerApprovalBusy, setOwnerApprovalBusy] = useState(false);
  const [outboundRevision, setOutboundRevision] = useState(0);
  const readonlyHintId = useId();
  const changed = useCallback(() => setOutboundRevision((n) => n + 1), []);

  const scopedApi: typeof api = useCallback(
    (path, init) => api(path, { ...init, headers: { ...Object.fromEntries(new Headers(init?.headers)), [MANAGER_HEADER]: manager } }),
    [manager],
  );

  useEffect(() => {
    const controller = new AbortController();
    setError("");
    scopedApi<PermissionsProfile>("/assistant", { signal: controller.signal }).then(
      (r) => { if (!controller.signal.aborted) setInfo(r); },
      (e) => { if (!controller.signal.aborted) setError(errorText(e)); },
    );
    return () => controller.abort();
  }, [scopedApi, reload]);

  useEffect(() => {
    if (typeof info?.approval_inline_preview_max_chars === "number") {
      setInlinePreviewMaxCharsDraft(String(info.approval_inline_preview_max_chars));
      setInlinePreviewMaxCharsError("");
    }
  }, [info?.approval_inline_preview_max_chars]);

  const setReadonlyMode = async (mode: "sandbox" | "prompt") => {
    if (readonlyBusy) return;
    setReadonlyBusy(true);
    try {
      const r = await scopedApi<PermissionsProfile>("/assistant", { method: "PUT", json: { readonly_mode: mode } });
      if (r.manager !== manager || r.readonly_mode !== mode) {
        throw new Error(t("settings-assistantsettings.readonly_mode_unconfirmed"));
      }
      setInfo((cur) => (cur ? { ...cur, readonly_mode: r.readonly_mode } : cur));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setReadonlyBusy(false);
    }
  };

  const setApprovalMirror = async (on: boolean) => {
    if (mirrorBusy) return;
    setMirrorBusy(true);
    setInfo((cur) => (cur ? { ...cur, approval_mirror_main: on } : cur));
    try {
      const r = await scopedApi<PermissionsProfile>("/assistant", { method: "PUT", json: { approval_mirror_main: on } });
      setInfo((cur) => (cur ? { ...cur, approval_mirror_main: r.approval_mirror_main ?? on } : cur));
    } catch (e) {
      setInfo((cur) => (cur ? { ...cur, approval_mirror_main: !on } : cur));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setMirrorBusy(false);
    }
  };

  const setApprovalInlinePreview = async (on: boolean) => {
    if (inlinePreviewBusy) return;
    setInlinePreviewBusy(true);
    setInfo((cur) => (cur ? { ...cur, approval_inline_preview: on } : cur));
    try {
      const r = await scopedApi<PermissionsProfile>("/assistant", { method: "PUT", json: { approval_inline_preview: on } });
      setInfo((cur) => (cur ? { ...cur, approval_inline_preview: r.approval_inline_preview ?? on } : cur));
    } catch (e) {
      setInfo((cur) => (cur ? { ...cur, approval_inline_preview: !on } : cur));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setInlinePreviewBusy(false);
    }
  };

  const saveApprovalInlinePreviewMaxChars = async () => {
    if (inlinePreviewBusy || !info) return;
    const raw = inlinePreviewMaxCharsDraft.trim();
    const parsed = Number(raw);
    if (!/^\d+$/.test(raw) || !Number.isInteger(parsed) || parsed < 200 || parsed > 16000) {
      setInlinePreviewMaxCharsError(t("settings-assistantsettings.approval_inline_preview_max_chars_invalid"));
      return;
    }
    setInlinePreviewMaxCharsError("");
    if (parsed === info.approval_inline_preview_max_chars) return;
    setInlinePreviewBusy(true);
    try {
      const r = await scopedApi<PermissionsProfile>("/assistant", {
        method: "PUT",
        json: { approval_inline_preview_max_chars: parsed },
      });
      const next = r.approval_inline_preview_max_chars ?? parsed;
      setInfo((cur) => (cur ? { ...cur, approval_inline_preview_max_chars: next } : cur));
      setInlinePreviewMaxCharsDraft(String(next));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setInlinePreviewBusy(false);
    }
  };

  const setOwnerApproval = async (field: "owner_reply_approval" | "persistent_owner_action_cards", on: boolean) => {
    if (ownerApprovalBusy) return;
    const before = info;
    setOwnerApprovalBusy(true);
    setInfo((cur) => (cur ? { ...cur, [field]: on } : cur));
    try {
      const r = await scopedApi<PermissionsProfile>("/assistant", { method: "PUT", json: { [field]: on } });
      if (r.manager !== manager || r[field] !== on) {
        throw new Error(t("settings-assistantsettings.owner_approval_unconfirmed"));
      }
      setInfo((cur) => (cur ? { ...cur, [field]: r[field] } : cur));
    } catch (e) {
      setInfo((cur) => (cur && before ? { ...cur, [field]: before[field] } : cur));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setOwnerApprovalBusy(false);
    }
  };

  const setOwnerApprovalPhrases = async (phrases: string[]) => {
    setOwnerApprovalBusy(true);
    try {
      const r = await scopedApi<PermissionsProfile>("/assistant", {
        method: "PUT",
        json: { owner_reply_approval_phrases: phrases },
      });
      if (r.manager !== manager || JSON.stringify(r.owner_reply_approval_phrases) !== JSON.stringify(phrases)) {
        throw new Error(t("settings-assistantsettings.owner_approval_unconfirmed"));
      }
      setInfo((cur) => (cur ? { ...cur, owner_reply_approval_phrases: r.owner_reply_approval_phrases } : cur));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
      throw e;
    } finally {
      setOwnerApprovalBusy(false);
    }
  };

  const readOnly = !info || info.manager !== manager;

  return (
    <>
      {/* 1. Default permissions, plain-language explanations & per-purpose overrides */}
      <div id="default-permissions">
        <SafetyApprovalsSettings manager={manager} approvalRouting={info && (
          <AgentApprovalRouting
            info={info}
            manager={manager}
            scopedApi={scopedApi}
            onSaved={(patch) => setInfo((cur) => cur && { ...cur, ...patch })}
          />
        )} />
      </div>

      {/* 2. Read-only protection & approval routing */}
      <Group anchor="protection-routing" title={t("settings-v2.section_protection_routing")}>
        <Row
          anchor="assistant-write-boundary"
          label={t("settings-v2.cli_write_boundary_title")}
          hint={t("settings-v2.cli_write_boundary_owner")}
          wrapHint
          wrapLabel
        />
        {!info && !error ? (
          <div className="px-4 py-3"><Loading /></div>
        ) : error ? (
          <div className="flex items-center gap-3 px-4 py-3">
            <p role="alert" className="min-w-0 flex-1 break-words text-label text-red">{error}</p>
            <Button tone="secondary" size="sm" icon="retry" onClick={() => setReload((n) => n + 1)}>
              {t("settings-assistantsettings.retry")}
            </Button>
          </div>
        ) : info && (
          <>
            <Row
              anchor="readonly-mode"
              label={t("settings-assistantsettings.readonly_mode")}
              hint={t("settings-assistantsettings.readonly_mode_hint")}
              hintId={readonlyHintId}
              wrapHint
              stackOnNarrow
            >
              <select
                aria-label={t("settings-assistantsettings.readonly_mode")}
                aria-describedby={readonlyHintId}
                value={info.readonly_mode ?? "sandbox"}
                disabled={readOnly || readonlyBusy}
                className={settingsFieldClass}
                onChange={(e) => void setReadonlyMode(e.target.value as "sandbox" | "prompt")}
              >
                <option value="sandbox">{t("settings-assistantsettings.readonly_mode_sandbox")}</option>
                <option value="prompt">{t("settings-assistantsettings.readonly_mode_prompt")}</option>
              </select>
            </Row>
            {typeof info.approval_mirror_main === "boolean" && (
              <Row
                anchor="approval-mirror-main"
                label={t("settings-assistantsettings.approval_mirror_main")}
                hint={t("settings-assistantsettings.approval_mirror_main_hint")}
                wrapHint
              >
                <Switch
                  on={info.approval_mirror_main}
                  disabled={mirrorBusy || readOnly}
                  onChange={(on) => void setApprovalMirror(on)}
                  label={t("settings-assistantsettings.approval_mirror_main")}
                />
              </Row>
            )}
            {typeof info.approval_inline_preview === "boolean" && (
              <>
                <Row
                  anchor="approval-inline-preview"
                  label={t("settings-assistantsettings.approval_inline_preview")}
                  hint={t("settings-assistantsettings.approval_inline_preview_hint")}
                  wrapHint
                >
                  <Switch
                    on={info.approval_inline_preview}
                    disabled={inlinePreviewBusy || readOnly}
                    onChange={(on) => void setApprovalInlinePreview(on)}
                    label={t("settings-assistantsettings.approval_inline_preview")}
                  />
                </Row>
                {info.approval_inline_preview && (
                  <Row
                    anchor="approval-inline-preview-max-chars"
                    label={t("settings-assistantsettings.approval_inline_preview_max_chars")}
                    hint={t("settings-assistantsettings.approval_inline_preview_max_chars_hint")}
                    wrapHint
                    stackOnNarrow
                  >
                    <div className="flex flex-col items-end gap-1">
                      <input
                        type="number"
                        min={200}
                        max={16000}
                        step={100}
                        aria-label={t("settings-assistantsettings.approval_inline_preview_max_chars")}
                        value={inlinePreviewMaxCharsDraft}
                        disabled={inlinePreviewBusy || readOnly}
                        className={cx(settingsFieldClass, "w-28 text-right")}
                        onChange={(e) => {
                          setInlinePreviewMaxCharsDraft(e.target.value);
                          if (inlinePreviewMaxCharsError) setInlinePreviewMaxCharsError("");
                        }}
                        onBlur={() => void saveApprovalInlinePreviewMaxChars()}
                        onKeyDown={(e) => {
                          if (e.key === "Enter") {
                            e.preventDefault();
                            void saveApprovalInlinePreviewMaxChars();
                          }
                        }}
                      />
                      {inlinePreviewMaxCharsError && (
                        <p role="alert" className="text-micro text-red">{inlinePreviewMaxCharsError}</p>
                      )}
                    </div>
                  </Row>
                )}
              </>
            )}
          </>
        )}
      </Group>

      {/* 3. Device-local outward action confirmation */}
      <LocalApprovalSettings />

      {/* 4. Exact approval replies (shown when supported by the hub; keeps full security disclosure) */}
      {typeof info?.owner_reply_approval === "boolean"
        && typeof info.persistent_owner_action_cards === "boolean"
        && Array.isArray(info.owner_reply_approval_phrases) && (
          <Group
            anchor="owner-reply-approval"
            title={t("settings-assistantsettings.owner_approval_title")}
            footer={t("settings-assistantsettings.owner_approval_footer")}
          >
            <Row
              label={t("settings-assistantsettings.owner_approval_switch")}
              hint={t("settings-assistantsettings.owner_approval_switch_hint")}
              wrapHint
            >
              <Switch
                on={info.owner_reply_approval}
                disabled={ownerApprovalBusy}
                onChange={(on) => void setOwnerApproval("owner_reply_approval", on)}
                label={t("settings-assistantsettings.owner_approval_switch")}
              />
            </Row>
            <Row
              label={t("settings-assistantsettings.owner_approval_persistent")}
              hint={t("settings-assistantsettings.owner_approval_persistent_hint")}
              wrapHint
            >
              <Switch
                on={info.persistent_owner_action_cards}
                disabled={ownerApprovalBusy}
                onChange={(on) => void setOwnerApproval("persistent_owner_action_cards", on)}
                label={t("settings-assistantsettings.owner_approval_persistent")}
              />
            </Row>
            <OwnerApprovalPhrasesField
              value={info.owner_reply_approval_phrases}
              disabled={ownerApprovalBusy}
              muted={!info.owner_reply_approval}
              onSave={setOwnerApprovalPhrases}
            />
          </Group>
        )}

      {/* The loaded panels own their anchors so a deep link highlights the control when it arrives. */}
      <PageBoundary page="outbound-messages">
        <Suspense
          fallback={
            <Group title={t("settings-outbound.title")}>
              <div className="p-4"><Loading /></div>
            </Group>
          }
        >
          <OutboundMessages manager={manager} changed={changed} />
        </Suspense>
      </PageBoundary>

      {/* 6. Standing authorizations (lazy chunk preserved) */}
      <PageBoundary page="standing-authorizations">
        <Suspense
          fallback={
            <Group title={t("settings-standing.title")}>
              <div className="p-4"><Loading /></div>
            </Group>
          }
        >
          <StandingAuthorizations key={`${manager}:${outboundRevision}`} manager={manager} />
        </Suspense>
      </PageBoundary>
    </>
  );
}

function OwnerApprovalPhrasesField({
  value,
  disabled,
  muted,
  onSave,
}: {
  value: string[];
  disabled: boolean;
  muted: boolean;
  onSave: (phrases: string[]) => Promise<void>;
}) {
  const hintId = useId();
  const [draft, setDraft] = useState(value.join("\n"));
  const [saving, setSaving] = useState(false);
  useEffect(() => {
    if (!saving) setDraft(value.join("\n"));
  }, [value, saving]);

  const phrases = draft.split("\n").map((phrase) => phrase.trim()).filter(Boolean);
  const changed = JSON.stringify(phrases) !== JSON.stringify(value);

  const save = async () => {
    setSaving(true);
    try {
      await onSave(phrases);
    } catch {
      // Parent displays the confirmed state and error toast.
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="px-4 py-3">
      <label className={cx("mb-2 block text-meta font-medium", muted ? "text-ink-2" : "text-ink")} htmlFor="v2-owner-approval-phrases">
        {t("settings-assistantsettings.owner_approval_phrases")}
      </label>
      <textarea
        id="v2-owner-approval-phrases"
        aria-label={t("settings-assistantsettings.owner_approval_phrases")}
        aria-describedby={hintId}
        className={cx(textareaClass, "min-h-24 font-mono", muted && "opacity-60")}
        value={draft}
        disabled={disabled || saving}
        onChange={(e) => setDraft(e.target.value)}
      />
      <div className="mt-2 flex items-center gap-3">
        <p id={hintId} className="min-w-0 flex-1 text-label leading-relaxed text-ink-3">
          {muted && <span className="block text-ink-2">{t("settings-assistantsettings.owner_approval_phrases_inactive_hint")}</span>}
          {t("settings-assistantsettings.owner_approval_phrases_hint")}
        </p>
        <Button className={muted ? "opacity-60" : undefined} disabled={disabled || saving || !changed || phrases.length === 0} onClick={() => void save()}>
          {t("settings-assistantsettings.owner_approval_save_phrases")}
        </Button>
      </div>
    </div>
  );
}
