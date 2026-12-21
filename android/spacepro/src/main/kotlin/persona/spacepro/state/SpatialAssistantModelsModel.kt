package persona.spacepro.state

import persona.core.contracts.ModelPick
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentModel
import persona.core.contracts.api.AssistantLaunchers
import persona.core.contracts.api.AssistantReadiness
import persona.core.contracts.api.AssistantRefused
import persona.core.contracts.api.ConversationSwitchRequest
import persona.core.contracts.api.ConversationSwitchState
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.LauncherDefault
import persona.core.contracts.api.LauncherHealth
import persona.core.contracts.api.LauncherModels
import persona.core.contracts.api.MODEL_ROLE_LIMIT
import persona.core.contracts.api.ModelProfileTier
import persona.core.contracts.api.ModelRole
import persona.core.contracts.api.ModelRoleSaveInput
import persona.core.contracts.api.ModelRolesUnavailable
import persona.core.contracts.api.ModelRolesView
import persona.core.contracts.api.ReadinessMachine
import persona.core.contracts.api.ReadinessProbe
import persona.core.contracts.api.ReadinessStep
import persona.core.contracts.api.ResolvedBinding
import persona.core.contracts.api.SUPERVISE_ROLE
import persona.core.contracts.api.UnavailableLauncher
import persona.core.contracts.api.hubCodedFailure
import persona.core.domain.models.AgentModelPanel
import persona.core.domain.models.PersonaModelPanel
import persona.core.hub.HubError
import persona.core.hub.HubFailure

enum class SpatialAssistantModelsTab {
    ModelPicker,
    ModelRoles,
    Readiness,
}

enum class SpatialAssistantModelsNoticeKind {
    ModelPickSaved,
    ModelPickPinned,
    ModelPickUnpinned,
    ModelPickCleared,
    LastGoodRestored,
    SwitchSubmitted,
    RoleSaved,
    RoleDeleted,
    ReadinessProbed,
    ReadinessDismissed,
    ReadinessRestored,
}

enum class SpatialAssistantModelsErrorKind {
    NotSupported,
    RolesUnavailable,
    ReadinessUnavailable,
    Forbidden,
    Conflict,
    Refused,
    ExplicitSwitchRequired,
    SupervisionNotAllowed,
    SwitchUnsupported,
    InvalidRoleId,
    RoleLimitReached,
    DuplicateRoleId,
    InvalidLauncher,
    InvalidModel,
    InvalidRoleText,
    SystemRoleConstraint,
    NoActiveConversation,
    NoLastGood,
    Offline,
    Failed,
}

/**
 * Pending explicit cross-engine / runtime switch awaiting user confirmation.
 * Preserves [request] (`operationId` and `expectedEpoch`) across retries after uncertain failures.
 */
data class SpatialPendingSwitch(
    val sessionKey: SessionKey,
    val targetPick: ModelPick,
    val targetLauncherTitle: String,
    val switchState: ConversationSwitchState,
    val request: ConversationSwitchRequest,
)

/** Editable draft for creating or editing a collaboration model role (`PUT /api/v1/model-roles/{id}`). */
data class SpatialModelRoleDraft(
    val id: String = "",
    val previousId: String? = null,
    val launcher: String = "",
    val model: String = "",
    val effort: String = "",
    val displayName: String = "",
    val description: String = "",
    val inherit: Boolean = false,
    val isDefault: Boolean = false,
    val readonly: Boolean = false,
    val alwaysDelegate: Boolean = false,
)

sealed interface ModelRoleDraftValidation {
    data class Valid(
        val id: String,
        val input: ModelRoleSaveInput,
    ) : ModelRoleDraftValidation

    data class Invalid(val error: SpatialAssistantModelsErrorKind) : ModelRoleDraftValidation
}

/**
 * Wave 43 state slice hosted under Settings › Connection:
 * active conversation model picker + cross-engine switch, collaboration model roles, and readiness probe.
 */
data class SpatialAssistantModelsState(
    val hubGeneration: Long = 0L,
    val loadedManager: String? = null,
    val loadedSessionKey: SessionKey? = null,
    val loadedMachineId: String? = null,
    val loaded: Boolean = false,
    val loading: Boolean = false,
    val busy: Boolean = false,
    // Conversation Model Picker
    val launcherList: AssistantLaunchers? = null,
    val selectedLauncherName: String? = null,
    val selectedLauncherModels: LauncherModels? = null,
    val launcherModelsLoading: Boolean = false,
    val lastGood: persona.core.contracts.api.LastGoodSpec? = null,
    val pendingSwitch: SpatialPendingSwitch? = null,
    val switchSubmitting: Boolean = false,
    // Collaboration Model Roles
    val rolesView: ModelRolesView? = null,
    val rolesSupported: Boolean = true,
    val rolesForbidden: Boolean = false,
    // Readiness Probe
    val readiness: AssistantReadiness? = null,
    val readinessSupported: Boolean = true,
    val readinessForbidden: Boolean = false,
    val readinessProbing: Boolean = false,
    // Feedback
    val feedbackKind: SpatialAssistantModelsNoticeKind? = null,
    val feedbackErrorKind: SpatialAssistantModelsErrorKind? = null,
    val feedbackDetail: String? = null,
    val feedbackNonce: Long = 0L,
)

/**
 * Pure Kotlin validation, canonical [PersonaModelPanel] delegation, error classification,
 * and interactive Demo seeding for Wave 43.
 */
object SpatialAssistantModelsModel {
    const val MAX_ROLE_DISPLAY_NAME_RUNES: Int = 80
    const val MAX_ROLE_DESCRIPTION_RUNES: Int = 500
    const val MAX_PROFILE_VALUE_BYTES: Int = 200
    const val CUSTOM_ROLE_LIMIT: Int = MODEL_ROLE_LIMIT

    private const val MAX_DETAIL_CHARS: Int = 180

    // Exact match to server `settings.ValidTierName` (`^[a-z0-9_-]{1,24}$`).
    private val ROLE_ID_REGEX = Regex("^[a-z0-9_-]{1,24}$")
    private val READONLY_SAFE_MODES = setOf("", "plan", "readonly")
    private val REDACT_AUTH_REGEX = Regex(
        pattern = "(?i)(bearer\\s+[a-z0-9._~+/=-]+|token\\s*[=:]\\s*[^\\s,;]+|authorization\\s*[:=]\\s*[^\\s,;]+)",
    )

    fun normalizeManager(raw: String?): String? =
        raw?.trim()?.takeIf { it.isNotEmpty() && !it.equals("assistant", ignoreCase = true) }

    fun isValidRoleId(raw: String): Boolean = ROLE_ID_REGEX.matches(raw.trim())

    fun isValidProfileValue(raw: String): Boolean {
        if (raw.isEmpty()) return true
        if (raw.toByteArray(Charsets.UTF_8).size > MAX_PROFILE_VALUE_BYTES) return false
        return raw.none { ch -> ch == ' ' || ch.code < 0x20 || ch.code == 0x7F }
    }

    fun isExternalLauncher(name: String): Boolean = name.trim().startsWith("persona_ext_")

    fun customRoleCount(view: ModelRolesView?): Int =
        view?.roles?.keys?.count { it != SUPERVISE_ROLE } ?: 0

    /** Canonical ordered role entries: system `supervise` first, then worker roles sorted alphabetically. */
    fun orderedRoles(view: ModelRolesView?): List<Pair<String, ModelRole>> {
        val roles = view?.roles ?: return emptyList()
        return roles.entries
            .sortedWith(compareBy<Map.Entry<String, ModelRole>>({ !it.value.isSystem(it.key) }, { it.key }))
            .map { it.key to it.value }
    }

    fun draftFromRole(id: String, role: ModelRole, isDefault: Boolean): SpatialModelRoleDraft {
        val system = role.isSystem(id)
        return SpatialModelRoleDraft(
            id = id,
            previousId = id,
            launcher = role.tier.launcher,
            model = role.tier.model.orEmpty(),
            effort = role.tier.effort.orEmpty(),
            displayName = role.tier.displayName.orEmpty(),
            description = role.tier.description.orEmpty(),
            inherit = system && role.inherit,
            isDefault = !system && isDefault,
            readonly = !system && role.tier.readonly == true,
            alwaysDelegate = !system && role.tier.delegationMode == "always",
        )
    }

    /**
     * Validates a collaboration model role draft against server contracts (`model_roles.go`, `model_profiles_edit.go`,
     * `role_contract_test.go`) and builds a wire-ready [ModelRoleSaveInput] that preserves untouched preset fields.
     */
    fun validateRoleDraft(
        existingView: ModelRolesView,
        existingId: String?,
        draft: SpatialModelRoleDraft,
    ): ModelRoleDraftValidation {
        val cleanId = draft.id.trim()
        val cleanPrev = existingId?.trim()?.takeIf(String::isNotEmpty)
        if (!isValidRoleId(cleanId)) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.InvalidRoleId)
        }
        val isSupervise = cleanId == SUPERVISE_ROLE
        val wasSupervise = cleanPrev == SUPERVISE_ROLE
        if (wasSupervise && !isSupervise) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.SystemRoleConstraint)
        }
        if (isSupervise && cleanPrev != null && cleanPrev != SUPERVISE_ROLE) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.SystemRoleConstraint)
        }
        if (isSupervise && (draft.isDefault || draft.readonly || draft.alwaysDelegate)) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.SystemRoleConstraint)
        }
        if (!isSupervise && draft.inherit) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.SystemRoleConstraint)
        }

        // Duplicate ID check when creating or renaming into an existing handle.
        val isRename = cleanPrev != null && cleanPrev != cleanId
        val isCreate = cleanPrev == null
        if ((isCreate || isRename) && existingView.roles.containsKey(cleanId)) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.DuplicateRoleId)
        }
        // Server enforces MaxModelTiers (12) on custom (non-supervise) roles.
        if (isCreate && !isSupervise && customRoleCount(existingView) >= CUSTOM_ROLE_LIMIT) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.RoleLimitReached)
        }

        val cleanDisplayName = draft.displayName.trim()
        if (cleanDisplayName.codePointCount(0, cleanDisplayName.length) > MAX_ROLE_DISPLAY_NAME_RUNES ||
            cleanDisplayName.any { it == '\r' || it == '\n' || it == '\t' || it == '\u0000' }
        ) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.InvalidRoleText)
        }
        val cleanDescription = draft.description.trim()
        if (cleanDescription.codePointCount(0, cleanDescription.length) > MAX_ROLE_DESCRIPTION_RUNES ||
            cleanDescription.any { it == '\r' || it == '\n' || it == '\u0000' }
        ) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.InvalidRoleText)
        }

        val cleanLauncher = draft.launcher.trim()
        val cleanModel = draft.model.trim()
        val cleanEffort = draft.effort.trim()
        val inheritSupervise = isSupervise && draft.inherit
        if (!inheritSupervise) {
            if (cleanLauncher.isEmpty() || !isValidProfileValue(cleanLauncher) || isExternalLauncher(cleanLauncher)) {
                return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.InvalidLauncher)
            }
            if (!isValidProfileValue(cleanModel)) {
                return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.InvalidModel)
            }
        }

        val existingRole = cleanPrev?.let { existingView.roles[it] }
        val baseTier = existingRole?.tier ?: ModelProfileTier()
        val launcherChanged = existingRole != null && baseTier.launcher != cleanLauncher

        val effectivePermissionMode = sanitizePermissionMode(
            raw = baseTier.permissionMode,
            readonly = !isSupervise && draft.readonly,
        )
        // Server `ModelTier.Normalize()` overwrites flat fields from `candidates[0]` whenever `candidates` is non-empty.
        // Keep `candidates[0]` synchronized with our edited primary launcher/model/effort and sanitize permissions for readonly.
        val updatedCandidates = if (inheritSupervise) {
            emptyList()
        } else if (baseTier.candidates.isNotEmpty()) {
            baseTier.candidates.mapIndexed { idx, candidate ->
                if (idx == 0) {
                    candidate.copy(
                        launcher = cleanLauncher,
                        model = cleanModel.ifEmpty { null },
                        effort = cleanEffort.ifEmpty { null },
                        runtime = if (launcherChanged) null else candidate.runtime,
                        channel = if (launcherChanged) null else candidate.channel,
                        speed = if (launcherChanged) null else candidate.speed,
                        orchestrator = if (launcherChanged) null else candidate.orchestrator,
                        permissionMode = sanitizePermissionMode(candidate.permissionMode, !isSupervise && draft.readonly),
                    )
                } else {
                    candidate.copy(
                        permissionMode = sanitizePermissionMode(candidate.permissionMode, !isSupervise && draft.readonly),
                    )
                }
            }
        } else {
            emptyList()
        }

        val tier = baseTier.copy(
            launcher = if (inheritSupervise) "" else cleanLauncher,
            model = if (inheritSupervise) null else cleanModel.ifEmpty { null },
            effort = if (inheritSupervise) null else cleanEffort.ifEmpty { null },
            runtime = if (inheritSupervise || launcherChanged) null else baseTier.runtime,
            channel = if (inheritSupervise || launcherChanged) null else baseTier.channel,
            speed = if (inheritSupervise || launcherChanged) null else baseTier.speed,
            orchestrator = if (inheritSupervise || launcherChanged) null else baseTier.orchestrator,
            permissionMode = if (inheritSupervise) null else effectivePermissionMode,
            displayName = cleanDisplayName.ifEmpty { null },
            description = cleanDescription.ifEmpty { null },
            candidates = updatedCandidates,
            delegationMode = if (!isSupervise && draft.alwaysDelegate) "always" else "",
            readonly = !isSupervise && draft.readonly,
        )

        val wasDefault = existingView.defaultRole == (cleanPrev ?: cleanId)
        val defaultPatch: Boolean? = when {
            isSupervise -> null
            draft.isDefault -> true
            wasDefault -> false
            else -> null
        }

        return ModelRoleDraftValidation.Valid(
            id = cleanId,
            input = ModelRoleSaveInput(
                revision = existingView.revision,
                tier = tier,
                previousId = if (isRename) cleanPrev else null,
                inherit = inheritSupervise,
                default = defaultPatch,
            ),
        )
    }

    private fun sanitizePermissionMode(raw: String?, readonly: Boolean): String? {
        val trimmed = raw?.trim().orEmpty()
        if (trimmed.isEmpty()) return null
        if (readonly && trimmed !in READONLY_SAFE_MODES) return null
        return trimmed
    }

    /** True when selecting [targetLauncher] for [session] requires an explicit logical-conversation switch. */
    fun requiresExplicitSwitch(session: Session, targetLauncher: AgentLauncher): Boolean {
        val engine = AgentModelPanel.launcherEngine(targetLauncher.name, targetLauncher.agentType)
        return PersonaModelPanel.switchNeeded(session, targetLauncher, engine)
    }

    /** Resolves current effective model setup for [session] using canonical [PersonaModelPanel.setup]. */
    fun resolveCurrentSetup(
        session: Session?,
        isMain: Boolean,
        hubFeatures: Set<String>,
        demoMode: Boolean,
        launcherList: AssistantLaunchers?,
    ): PersonaModelPanel.Setup = PersonaModelPanel.setup(
        chat = PersonaModelPanel.Chat(
            session = session,
            isMain = isMain,
            kept = demoMode || PersonaModelPanel.MODEL_PICK in hubFeatures,
            followsDefault = isMain,
        ),
        info = launcherList,
    )

    fun allowsTypedModel(hubFeatures: Set<String>, launcherModels: LauncherModels?, demoMode: Boolean): Boolean =
        demoMode ||
            PersonaModelPanel.TYPED_MODELS in hubFeatures ||
            launcherModels?.modelPolicy == "passthrough"

    fun sanitizeDetail(raw: String?): String? {
        val cleaned = raw?.trim()
            ?.replace('\n', ' ')
            ?.replace('\r', ' ')
            ?.replace(Regex("\\s+"), " ")
            ?.replace(REDACT_AUTH_REGEX, "[redacted]")
            ?.take(MAX_DETAIL_CHARS)
            ?.trim()
        return cleaned?.takeIf(String::isNotEmpty)
    }

    fun isExplicitSwitchError(error: Throwable): Boolean {
        if (error is AssistantRefused && error.code == "explicit_switch_required") return true
        val coded = hubCodedFailure(error)
        if (coded?.code == "explicit_switch_required") return true
        val raw = coded?.rawBody.orEmpty()
        return coded?.status == 409 && raw.contains("explicit_switch_required")
    }

    fun isRetryableSwitchError(error: Throwable): Boolean {
        if (error is HubFailure) {
            return error.retryable ||
                error.kind in setOf(
                    HubError.NoNetwork,
                    HubError.Unreachable,
                    HubError.ConnectionRefused,
                    HubError.Timeout,
                    HubError.Transport,
                ) ||
                (error.status != null && error.status!! >= 500)
        }
        val coded = hubCodedFailure(error)
        if (coded != null) {
            return coded.status == null || coded.status!! >= 500
        }
        return error !is IllegalArgumentException && error !is UnsupportedOperationException
    }

    fun classifyError(error: Throwable): Pair<SpatialAssistantModelsErrorKind, String?> {
        if (isExplicitSwitchError(error)) {
            return SpatialAssistantModelsErrorKind.ExplicitSwitchRequired to sanitizeDetail(error.message)
        }
        return when (error) {
            is ModelRolesUnavailable -> SpatialAssistantModelsErrorKind.RolesUnavailable to null
            is AssistantRefused -> SpatialAssistantModelsErrorKind.Refused to sanitizeDetail(error.message)
            is UnsupportedOperationException -> SpatialAssistantModelsErrorKind.NotSupported to null
            is HubFailure -> classifyHubFailure(error)
            else -> {
                val coded = hubCodedFailure(error)
                if (coded != null) classifyCodedFailure(coded, error.message)
                else SpatialAssistantModelsErrorKind.Failed to sanitizeDetail(error.message)
            }
        }
    }

    private fun classifyHubFailure(failure: HubFailure): Pair<SpatialAssistantModelsErrorKind, String?> = when {
        failure.kind in setOf(
            HubError.NoNetwork,
            HubError.Unreachable,
            HubError.ConnectionRefused,
            HubError.Timeout,
            HubError.Transport,
        ) -> SpatialAssistantModelsErrorKind.Offline to sanitizeDetail(failure.detail ?: failure.message)
        failure.status == 403 ->
            SpatialAssistantModelsErrorKind.Forbidden to sanitizeDetail(failure.detail ?: failure.message)
        failure.status == 409 ->
            SpatialAssistantModelsErrorKind.Conflict to sanitizeDetail(failure.detail ?: failure.message)
        failure.status == 404 || failure.status == 405 || failure.status == 501 ->
            SpatialAssistantModelsErrorKind.NotSupported to null
        failure.status == 400 ->
            SpatialAssistantModelsErrorKind.Refused to sanitizeDetail(failure.detail ?: failure.message)
        else ->
            SpatialAssistantModelsErrorKind.Failed to sanitizeDetail(failure.detail ?: failure.message)
    }

    private fun classifyCodedFailure(coded: HubCodedFailure, message: String?): Pair<SpatialAssistantModelsErrorKind, String?> =
        when (coded.status) {
            403 -> SpatialAssistantModelsErrorKind.Forbidden to sanitizeDetail(message)
            409 -> SpatialAssistantModelsErrorKind.Conflict to sanitizeDetail(message)
            404, 405, 501 -> SpatialAssistantModelsErrorKind.NotSupported to null
            400 -> SpatialAssistantModelsErrorKind.Refused to sanitizeDetail(message)
            else -> SpatialAssistantModelsErrorKind.Failed to sanitizeDetail(message)
        }

    /** Localized demo copy supplied from Android resources (keeps source code 100% English). */
    data class DemoCopy(
        val unavailableReason: String = "Launcher not allowed for assistant chats on this computer",
        val superviseName: String = "Supervision",
        val superviseDesc: String = "Automated follow-ups and background supervision",
        val writeName: String = "Primary Builder",
        val writeDesc: String = "Architecture design and end-to-end implementation",
        val reviewName: String = "Read-only Auditor",
        val reviewDesc: String = "Independent code review and contract verification",
        val stepComputerTitle: String = "Assistant computer online",
        val stepComputerDetail: String = "Mac Studio connected cleanly (18 ms)",
        val stepLauncherTitle: String = "Launcher ready",
        val stepModelTitle: String = "Model credentials valid",
        val stepFirstChatTitle: String = "Main chat ready",
    )

    /** Realistic localized Demo fixture for Wave 43 (Model Picker, Model Roles & Readiness). */
    fun demoInitialState(
        hubGeneration: Long,
        activeSession: Session?,
        copy: DemoCopy = DemoCopy(),
    ): SpatialAssistantModelsState {
        val machineId = activeSession?.machineId?.takeIf(String::isNotBlank) ?: "studio-mac"
        val launchers = AssistantLaunchers(
            launchers = listOf(
                AgentLauncher(
                    name = "claude",
                    displayName = "Claude Code",
                    agentType = "claude",
                    model = "claude-opus-4-6",
                    assistant = true,
                    supervisionPolicy = true,
                    source = "path",
                    health = LauncherHealth(state = "working"),
                ),
                AgentLauncher(
                    name = "codex",
                    displayName = "Codex CLI",
                    agentType = "codex",
                    model = "gpt-5.4",
                    assistant = true,
                    supervisionPolicy = true,
                    source = "path",
                    health = LauncherHealth(state = "working"),
                ),
            ),
            default = LauncherDefault(
                provider = "claude",
                model = "claude-opus-4-6",
                effort = "high",
            ),
            unavailable = listOf(
                UnavailableLauncher(
                    name = "cursor-agent",
                    displayName = "Cursor Agent",
                    kind = "launcher",
                    agent = "cursor",
                    code = "launcher_out_of_scope",
                    reason = copy.unavailableReason,
                ),
            ),
        )
        val claudeModels = demoLauncherModels("claude")
        val rolesView = ModelRolesView(
            revision = 4L,
            defaultRole = "write",
            effectiveDefaultRole = "write",
            roles = mapOf(
                SUPERVISE_ROLE to ModelRole(
                    tier = ModelProfileTier(
                        launcher = "claude",
                        model = "claude-sonnet-4-6",
                        effort = "medium",
                        displayName = copy.superviseName,
                        description = copy.superviseDesc,
                    ),
                    builtIn = true,
                    inherit = true,
                    roleKind = "system",
                    resolved = ResolvedBinding(provider = "claude", model = "claude-opus-4-6", effort = "high"),
                ),
                "write" to ModelRole(
                    tier = ModelProfileTier(
                        launcher = "claude",
                        model = "claude-opus-4-6",
                        effort = "high",
                        displayName = copy.writeName,
                        description = copy.writeDesc,
                        delegationMode = "always",
                    ),
                    roleKind = "worker",
                    resolved = ResolvedBinding(provider = "claude", model = "claude-opus-4-6", effort = "high"),
                ),
                "review" to ModelRole(
                    tier = ModelProfileTier(
                        launcher = "codex",
                        model = "gpt-5.4",
                        effort = "high",
                        displayName = copy.reviewName,
                        description = copy.reviewDesc,
                        readonly = true,
                        permissionMode = "plan",
                    ),
                    roleKind = "worker",
                    resolved = ResolvedBinding(provider = "codex", model = "gpt-5.4", effort = "high"),
                ),
            ),
        )
        val readiness = AssistantReadiness(
            mode = AssistantReadiness.FULL,
            ready = true,
            machine = ReadinessMachine(id = machineId, name = "Mac Studio"),
            launcher = "claude",
            steps = listOf(
                ReadinessStep(
                    id = ReadinessStep.COMPUTER,
                    state = ReadinessStep.OK,
                    machine = "Mac Studio",
                    title = copy.stepComputerTitle,
                    detail = copy.stepComputerDetail,
                ),
                ReadinessStep(
                    id = ReadinessStep.CLAUDE,
                    state = ReadinessStep.OK,
                    launcher = "claude",
                    version = "2.1.14",
                    title = copy.stepLauncherTitle,
                    detail = "Claude Code v2.1.14",
                ),
                ReadinessStep(
                    id = ReadinessStep.MODEL,
                    state = ReadinessStep.OK,
                    title = copy.stepModelTitle,
                    detail = "claude-opus-4-6 · high",
                ),
                ReadinessStep(
                    id = ReadinessStep.FIRST_MESSAGE,
                    state = ReadinessStep.OK,
                    title = copy.stepFirstChatTitle,
                ),
            ),
            probe = ReadinessProbe(
                ok = true,
                agent = "claude",
                model = "claude-opus-4-6",
                answer = "ok",
                millis = 640L,
            ),
            dismissed = false,
            checkedAt = "2026-12-21T00:00:00Z",
        )
        val lastGood = persona.core.contracts.api.LastGoodSpec(
            spec = persona.core.contracts.api.ExecutionSpec(
                model = "claude-sonnet-4-6",
                effort = "medium",
            ),
            launcher = "claude",
            machine = machineId,
            at = "2026-12-20T22:15:00Z",
        )
        return SpatialAssistantModelsState(
            hubGeneration = hubGeneration,
            loadedManager = normalizeManager(activeSession?.manager),
            loadedSessionKey = activeSession?.key,
            loadedMachineId = machineId,
            loaded = true,
            launcherList = launchers,
            selectedLauncherName = activeSession?.modelPick?.launcher?.takeIf(String::isNotBlank)
                ?: activeSession?.launcher?.takeIf(String::isNotBlank)
                ?: "claude",
            selectedLauncherModels = claudeModels,
            lastGood = lastGood,
            rolesView = rolesView,
            rolesSupported = true,
            readiness = readiness,
            readinessSupported = true,
        )
    }

    fun demoLauncherModels(launcher: String): LauncherModels = when (launcher.lowercase()) {
        "codex" -> LauncherModels(
            agent = "codex",
            supportsStartModel = true,
            effortRule = "listed",
            modelPolicy = "passthrough",
            models = listOf(
                AgentModel(
                    id = "gpt-5.4",
                    name = "GPT-5.4",
                    isDefault = true,
                    efforts = listOf("low", "medium", "high", "xhigh"),
                    defaultEffort = "high",
                ),
                AgentModel(
                    id = "gpt-5.4-mini",
                    name = "GPT-5.4 Mini",
                    efforts = listOf("low", "medium", "high"),
                    defaultEffort = "medium",
                ),
            ),
        )
        else -> LauncherModels(
            agent = "claude",
            supportsStartModel = true,
            effortRule = "listed",
            modelPolicy = "passthrough",
            models = listOf(
                AgentModel(
                    id = "claude-opus-4-6",
                    name = "Claude Opus 4.6",
                    isDefault = true,
                    efforts = listOf("low", "medium", "high", "max"),
                    defaultEffort = "high",
                ),
                AgentModel(
                    id = "claude-sonnet-4-6",
                    name = "Claude Sonnet 4.6",
                    efforts = listOf("low", "medium", "high"),
                    defaultEffort = "medium",
                ),
                AgentModel(
                    id = "claude-haiku-4-5",
                    name = "Claude Haiku 4.5",
                    efforts = listOf("low", "medium"),
                    defaultEffort = "low",
                ),
            ),
        )
    }
}
