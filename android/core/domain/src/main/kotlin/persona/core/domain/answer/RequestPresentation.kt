package persona.core.domain.answer

import persona.core.contracts.CoreText.Key
import persona.core.contracts.CoreText
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.mcpServerLabel
import persona.core.contracts.toolDisplayName
import persona.core.domain.sort.fromSide
import kotlinx.serialization.json.*

/** Only metadata supplied by the hook is a source; tool names are not proof. A side session's own card says it is one (#7944). */
fun Interaction.requestSourceLabel(): CoreText? = listOfNotNull(
    (if (!foldedUnder.isNullOrBlank()) sessionTitle else agentType)?.trim()?.takeIf(String::isNotEmpty)
        ?.let { CoreText.of(if (fromSide) Key.RequestFromSide else Key.RequestFromSubagent, persona.core.domain.lines.Subagents.compact(it, 48)) },
    mcpServerName?.trim()?.takeIf(String::isNotEmpty)?.let { server ->
        val name = mcpServerLabel(server)
        mcpConfigSource?.trim()?.takeIf(String::isNotEmpty)?.let { CoreText.of(Key.RequestFromMcpConfigured, name, it) }
            ?: CoreText.of(Key.RequestFromMcp, name)
    },
    if (kind == "screen") CoreText.of(Key.RequestFromTerminal) else null,
).takeIf { it.isNotEmpty() }?.let { CoreText.joined("\n", it) }

/**
 * "Always allow" for this card: never offered when the card carries selectable outbound senders ([hasSenderOptions])
 * or blocking voice-lint findings ([hasVoiceLintHardBlocks]); else as the manager says where it does
 * ([Interaction.alwaysHonored], #3590); else Claude's offers it ("Always allow this session"), and another agent's
 * card (Codex, a compatible CLI, a runtime's) only when its TUI names what it would allow ([Interaction.alwaysLabel]),
 * as on iOS and the web.
 */
val Interaction.offersAlways: Boolean
    get() = when {
        isTerminalOnly || hasSenderOptions || hasVoiceLintHardBlocks -> false
        isSecretHandoff -> !alwaysLabel.isNullOrBlank() && secretHandoff?.variables?.isNotEmpty() == true
        else -> alwaysHonored ?: (!fromOtherAgent || !alwaysLabel.isNullOrBlank())
    }

/** Permission card offering outbound sending identities (`sender_options`); never allows Always or blind quick allow. */
val Interaction.hasSenderOptions: Boolean
    get() = kind == "permission" && !senderOptions.isNullOrEmpty()

/** Permission card carrying non-blank editable outbound text (`editable_text`); edited text may be sent on plain Allow only. */
val Interaction.hasEditableText: Boolean
    get() = kind == "permission" && !editableText.isNullOrBlank()

/** Permission card with blocking voice-lint findings requiring explicit review and acknowledgement or edit. */
val Interaction.hasVoiceLintHardBlocks: Boolean
    get() = kind == "permission" && !lintReport?.hardBlocks.isNullOrEmpty()

/** Permission card carrying any voice-lint diagnostics (hard blocks, soft hints, or pre-card auto-fixes). */
val Interaction.hasVoiceLintDiagnostics: Boolean
    get() = kind == "permission" && lintReport?.let {
        !it.hardBlocks.isNullOrEmpty() || !it.softHints.isNullOrEmpty() || !it.autoFixes.isNullOrEmpty()
    } == true

/** Permission card carrying voice-gate metadata (`draft_sha256` or `lint_report`) requiring hash verification on Allow. */
val Interaction.hasVoiceGateMetadata: Boolean
    get() = kind == "permission" && (!draftSha256.isNullOrBlank() || lintReport != null)

/**
 * A permission card that needs its fields filled in (a password) before it can be allowed, so no quick answer
 * (notification, ongoing status, list row, shortcut) offers allow; deny still is (#4987). They are filled in on the
 * card in its conversation: a password card's ([Interaction.isSecretRun], #1137) own Run (#1581), any other card's
 * fields form ([hasFieldsForm], #4641).
 */
val Interaction.needsFieldValues: Boolean
    get() = kind == "permission" && (isSecretRun || isSecretHandoff || fields.orEmpty().any { !it.optional })

/**
 * Any permission card that must be reviewed in its full form instead of blindly 1-tap allowed. `requires_review`
 * manager cards (tone proposals, #28614) are the newest case: notifications, the ongoing status, tray and list rows
 * may only open the complete card; Allow stays on that full card. Outward cards ([isOutboundCard]: `outward_write`,
 * non-blank `editable_text`, `message_preview`, outward `decision_class`, or one of the eight outward channels) are
 * the same: no one-tap Allow without full body review (U1-V2).
 */
val Interaction.blocksQuickAllow: Boolean
    get() = isTerminalOnly || needsFieldValues || hasSenderOptions || hasVoiceLintHardBlocks || requiresReview ||
        isOutboundCard

/**
 * A permission card that declares fields, other than a password card: in its conversation it is a form, one field per
 * declared field (secret ones masked), answered with Deny or Fill In & Allow and never Always (#4641, as iOS
 * `PermissionInputForm`; docs/protocol/protocol.md "Permission cards that need filling in").
 */
val Interaction.hasFieldsForm: Boolean
    get() = kind == "permission" && !isSecretRun && !isSecretHandoff && !fields.isNullOrEmpty()

/** The button for it: Claude's "Always allow this session", another agent's "Always allow" (what it allows is shown beside it). */
val Interaction.alwaysActionLabel: CoreText
    get() = CoreText.of(if (!fromOtherAgent && !isSecretHandoff) Key.AlwaysAllowSession else Key.AlwaysAgree)

/** Describe the remembered rule, retaining the scope supplied by other agents. */
val Interaction.alwaysScopeDetail: CoreText?
    get() {
        alwaysLabel?.takeIf(String::isNotBlank)?.let { return CoreText.plain(it) }
        val keys = alwaysKeys.orEmpty()
        if (fromOtherAgent && keys.isEmpty()) return null
        val key = when {
            keys.isNotEmpty() && keys.all { it.startsWith("tool:Read(") && it.endsWith("/**)") } -> Key.AlwaysScopeReadDirectory
            keys.isNotEmpty() && keys.all { it.startsWith("tool:Edit(") && it.endsWith("/**)") } -> Key.AlwaysScopeEditDirectory
            keys.isEmpty() || keys.all { it == "tool:${toolName.orEmpty()}" } ->
                if (toolName == "Bash") Key.AlwaysScopeCommands else Key.AlwaysScopeTool
            else -> Key.AlwaysScopeApproved
        }
        return if (key == Key.AlwaysScopeTool) {
            val tool: Any = toolNameTitle?.takeIf(String::isNotBlank) ?: toolTitle?.takeIf(String::isNotBlank)
                ?: toolDisplayName(toolName) ?: CoreText.of(Key.ToolGeneric)
            CoreText.of(key, tool)
        } else {
            CoreText.of(key)
        }
    }

data class RequestCommand(val requestId: String, val toolUseId: String, val command: String)

/** Match the exact tool use ID within this request's session, never a nearby command. */
fun Interaction.requestCommand(items: List<Item> = emptyList()): RequestCommand? {
    if (kind != "screen" || secret == true) return null
    val useId = toolUseId?.takeIf(String::isNotBlank) ?: return null
    val input = (toolInput as? JsonObject) ?: items.firstOrNull {
        it.kind == "tool_use" && it.toolUseId == useId
    }?.toolInput as? JsonObject ?: return null
    val command = (input["command"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.takeIf(String::isNotBlank) ?: return null
    return RequestCommand(id, useId, command)
}
