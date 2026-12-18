package persona.spacepro.state

import android.content.Context
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.api.SavedPrompt
import persona.core.contracts.api.SavedPromptsApi
import persona.core.demo.DemoHub
import persona.core.hub.HttpSavedPrompts
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.OkHttpHubConnection
import persona.spacepro.R
import java.time.Instant
import java.util.UUID

/** Pure Kotlin helpers, server-aligned validation, and localized Demo fixtures for Wave 12 Saved Prompts. */
object SpatialSavedPromptsModel {
    /** Matches server `PromptNameMax` (`server/internal/assistant/saved/prompts.go`), counted in Unicode code points. */
    const val MAX_NAME_CODE_POINTS = 32
    /** Matches server `PromptTextMax` (`server/internal/assistant/saved/prompts.go`), counted in Unicode code points. */
    const val MAX_TEXT_CODE_POINTS = 8_000
    /** Matches server `PromptsMax` (`server/internal/assistant/saved/prompts.go`). */
    const val MAX_PROMPTS = 100

    sealed interface ValidationResult {
        data class Valid(val name: String, val text: String) : ValidationResult
        data class Invalid(val errorCode: String) : ValidationResult
    }

    /**
     * Validates and normalizes saved prompt input with exact parity to `server/internal/assistant/saved/prompts.go`:
     * strips a leading `/`, normalizes line endings to `\n`, counts Unicode code points, checks character rules,
     * case-insensitive duplicate names, and the 100-prompt cap.
     */
    fun validatePromptInput(
        rawName: String,
        rawText: String,
        existingPrompts: List<SavedPrompt>,
        editingId: String? = null,
    ): ValidationResult {
        val name = rawName.trim().removePrefix("/")
        if (name.isEmpty() || name.codePointCount(0, name.length) > MAX_NAME_CODE_POINTS || !isValidName(name)) {
            return ValidationResult.Invalid("saved_prompt_err_name")
        }
        val text = rawText.replace("\r\n", "\n").replace('\r', '\n').trim()
        if (text.isEmpty() || text.codePointCount(0, text.length) > MAX_TEXT_CODE_POINTS || !isValidText(text)) {
            return ValidationResult.Invalid("saved_prompt_err_text")
        }
        if (existingPrompts.any { it.id != editingId && it.name.equals(name, ignoreCase = true) }) {
            return ValidationResult.Invalid("saved_prompt_err_name_taken")
        }
        if (editingId == null && existingPrompts.size >= MAX_PROMPTS) {
            return ValidationResult.Invalid("saved_prompt_err_too_many")
        }
        return ValidationResult.Valid(name = name, text = text)
    }

    private fun isValidName(name: String): Boolean {
        var i = 0
        while (i < name.length) {
            val cp = name.codePointAt(i)
            val ok = Character.isLetter(cp) ||
                Character.isDigit(cp) ||
                Character.getType(cp) == Character.NON_SPACING_MARK.toInt() ||
                cp == '-'.code ||
                cp == '_'.code ||
                cp == '.'.code
            if (!ok) return false
            i += Character.charCount(cp)
        }
        return true
    }

    private fun isValidText(text: String): Boolean {
        var i = 0
        while (i < text.length) {
            val cp = text.codePointAt(i)
            val ok = cp == '\n'.code || cp == '\t'.code || Character.getType(cp) != Character.CONTROL.toInt()
            if (!ok) return false
            i += Character.charCount(cp)
        }
        return true
    }

    /**
     * Inserts [promptText] into [existingDraft] without clobbering existing formatting (including trailing newlines
     * or intentional whitespace) and inserts a single space only at ASCII word boundaries.
     */
    fun insertPromptIntoDraft(existingDraft: String, promptText: String): String {
        val cleanPrompt = promptText.trim()
        if (cleanPrompt.isEmpty()) return existingDraft
        if (existingDraft.isBlank()) return cleanPrompt
        val last = existingDraft.last()
        if (last.isWhitespace()) return "$existingDraft$cleanPrompt"
        val first = cleanPrompt.first()
        val asciiBoundary = last.code < 128 && (last.isLetterOrDigit() || last in ",.;:!?")
        val needSpace = asciiBoundary && first.code < 128 && first.isLetterOrDigit()
        return if (needSpace) "$existingDraft $cleanPrompt" else "$existingDraft$cleanPrompt"
    }

    /** Moves prompt [id] by [delta] positions (`-1` up, `+1` down) within list bounds. */
    fun movePrompt(prompts: List<SavedPrompt>, id: String, delta: Int): List<SavedPrompt> {
        if (delta == 0 || prompts.size < 2) return prompts
        val idx = prompts.indexOfFirst { it.id == id }
        if (idx < 0) return prompts
        val target = (idx + delta).coerceIn(0, prompts.lastIndex)
        if (target == idx) return prompts
        val copy = prompts.toMutableList()
        val item = copy.removeAt(idx)
        copy.add(target, item)
        return copy
    }

    /** Preserves server-localized 4xx validation/conflict messages across all locales before generic hub fallback. */
    internal fun formatSavedPromptError(err: Throwable, languageTag: String): String {
        if (err is HubFailure && err.status in setOf(400, 403, 404, 409) && err.kind == HubError.Server) {
            val serverMessage = err.detail?.trim()?.takeIf { it.isNotEmpty() && !it.startsWith("HTTP ") }
                ?: err.message.trim().takeIf { it.isNotEmpty() && !it.startsWith("HTTP ") }
            if (serverMessage != null) return serverMessage
        }
        return SpatialErrorFormatting.formatUserFacingError(err, languageTag)
    }

    fun demoPrompts(context: Context? = null): List<SavedPrompt> {
        val now = Instant.now().toString()
        fun str(resId: Int, fallback: String): String =
            context?.let { runCatching { it.getString(resId) }.getOrNull() } ?: fallback
        return listOf(
            SavedPrompt(
                id = "demo-prompt-briefing",
                name = str(R.string.spacepro_demo_prompt_briefing_name, "morning-briefing"),
                text = str(
                    R.string.spacepro_demo_prompt_briefing_text,
                    "Summarize what needs my attention today across inbox, to-dos, and active agents.",
                ),
                createdAt = now,
                updatedAt = now,
            ),
            SavedPrompt(
                id = "demo-prompt-unread",
                name = str(R.string.spacepro_demo_prompt_unread_name, "summarize-unread"),
                text = str(
                    R.string.spacepro_demo_prompt_unread_text,
                    "Group my unread inbox messages by urgency and suggest concise replies.",
                ),
                createdAt = now,
                updatedAt = now,
            ),
            SavedPrompt(
                id = "demo-prompt-status",
                name = str(R.string.spacepro_demo_prompt_status_name, "status-update"),
                text = str(
                    R.string.spacepro_demo_prompt_status_text,
                    "Draft a concise status update from today's finished tasks and open blockers.",
                ),
                createdAt = now,
                updatedAt = now,
            ),
        )
    }
}

/**
 * Coordinates Hub Saved Prompts (`/api/v1/assistant/saved-prompts`) hydration, creation, deletion,
 * and reordering per active assistant manager, with serialized mutation fencing, load invalidation
 * with deferred resync across mutations, optimistic rollback, 409 resync, 404 graceful degradation,
 * and monotonic hub generation fencing.
 */
internal class SpatialSavedPromptsCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val isCurrentHubGen: (Long) -> Boolean,
) {
    internal var apiOverride: SavedPromptsApi? = null
    internal var apiFactoryOverride: ((manager: String?) -> SavedPromptsApi?)? = null

    private var loadJob: Job? = null
    private var loadSeq: Long = 0L
    private var mutationJob: Job? = null
    private var mutationSeq: Long = 0L
    private var pendingRefreshAfterMutation: Boolean = false

    /** Cancels in-flight loads and mutations on hub teardown; caller MUST hold [hubStorageLock]. */
    fun clearLocked() {
        invalidateInFlightLoadLocked(preserveAsPending = false)
        cancelInFlightMutationLocked()
        pendingRefreshAfterMutation = false
    }

    private fun invalidateInFlightLoadLocked(preserveAsPending: Boolean) {
        val hadActiveLoad = loadJob != null || state.value.savedPrompts.loading
        loadJob?.cancel()
        loadJob = null
        loadSeq += 1L
        if (preserveAsPending && hadActiveLoad) {
            pendingRefreshAfterMutation = true
        }
    }

    private fun cancelInFlightMutationLocked() {
        mutationJob?.cancel()
        mutationJob = null
        mutationSeq += 1L
    }

    /** Matches `SpatialUiState.activeAssistantSession` fallback order (selected -> main -> first). */
    private fun currentManagerLocked(ui: SpatialUiState): String? =
        SpatialServerEventProjection.normalizeManager(ui.activeAssistantSession?.manager)

    private fun isDemoModeLocked(): Boolean =
        activeDemoHubLocked() != null &&
            activeLiveConnectionLocked() == null &&
            apiOverride == null &&
            apiFactoryOverride == null

    private fun activeApiLocked(manager: String?): SavedPromptsApi? {
        apiFactoryOverride?.let { return it(manager) }
        apiOverride?.let { return it }
        val conn = activeLiveConnectionLocked() ?: return null
        return HttpSavedPrompts(conn, manager = manager)
    }

    /** Called when the active assistant session or its authoritative manager changes. */
    fun onActiveAssistantChanged() {
        val shouldRefresh = synchronized(hubStorageLock) {
            val nextManager = currentManagerLocked(state.value)
            if (nextManager == state.value.savedPrompts.activeManager) {
                false
            } else {
                invalidateInFlightLoadLocked(preserveAsPending = false)
                cancelInFlightMutationLocked()
                pendingRefreshAfterMutation = false
                state.update { current ->
                    current.copy(
                        savedPrompts = SpatialSavedPromptsState(
                            activeManager = nextManager,
                            supported = true,
                        ),
                    )
                }
                true
            }
        }
        if (shouldRefresh) {
            refreshSavedPrompts()
        }
    }

    /** Handles live `assistant_saved_prompts` server events for the currently active assistant manager. */
    fun onSavedPromptsEvent(eventManager: String?, expectedHubGen: Long) {
        val shouldRefresh = synchronized(hubStorageLock) {
            if (!isCurrentHubGen(expectedHubGen)) return
            val activeManager = currentManagerLocked(state.value)
            if (!SpatialServerEventProjection.matchesActiveManager(eventManager, activeManager)) {
                false
            } else if (state.value.savedPrompts.isMutating) {
                pendingRefreshAfterMutation = true
                false
            } else {
                true
            }
        }
        if (shouldRefresh) {
            refreshSavedPrompts()
        }
    }

    fun refreshSavedPrompts() {
        val hubGen: Long
        val manager: String?
        val api: SavedPromptsApi?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        val seq: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            manager = currentManagerLocked(state.value)
            isDemo = isDemoModeLocked()
            if (state.value.savedPrompts.isMutating && manager == state.value.savedPrompts.activeManager) {
                pendingRefreshAfterMutation = true
                return
            }
            api = activeApiLocked(manager)
            activeScope = activeScopeLocked() ?: defaultScope
            invalidateInFlightLoadLocked(preserveAsPending = false)
            seq = loadSeq
            val managerSwitched = manager != state.value.savedPrompts.activeManager
            if (managerSwitched) {
                cancelInFlightMutationLocked()
                pendingRefreshAfterMutation = false
            }
            if (!isDemo && api != null) {
                state.update { current ->
                    val base = if (managerSwitched) {
                        SpatialSavedPromptsState(activeManager = manager, supported = true)
                    } else {
                        current.savedPrompts
                    }
                    current.copy(
                        savedPrompts = base.copy(
                            activeManager = manager,
                            loading = true,
                            error = null,
                        ),
                    )
                }
            }
        }
        if (isDemo) {
            state.update { current ->
                if (current.savedPrompts.prompts.isEmpty()) {
                    current.copy(
                        savedPrompts = SpatialSavedPromptsState(
                            prompts = SpatialSavedPromptsModel.demoPrompts(),
                            activeManager = manager,
                            supported = true,
                            loading = false,
                        ),
                    )
                } else {
                    current.copy(
                        savedPrompts = current.savedPrompts.copy(
                            activeManager = manager,
                            loading = false,
                            error = null,
                        ),
                    )
                }
            }
            return
        }
        val liveApi = api ?: return
        val job = activeScope.launch {
            val result = runCatching { liveApi.list() }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen) || loadSeq != seq || currentManagerLocked(state.value) != manager) {
                    return@launch
                }
                loadJob = null
                state.update { current ->
                    if (result.isSuccess) {
                        val list = result.getOrThrow()
                        if (list == null) {
                            current.copy(
                                savedPrompts = SpatialSavedPromptsState(
                                    prompts = emptyList(),
                                    activeManager = manager,
                                    supported = false,
                                    loading = false,
                                    error = null,
                                ),
                            )
                        } else {
                            current.copy(
                                savedPrompts = current.savedPrompts.copy(
                                    prompts = list,
                                    activeManager = manager,
                                    supported = true,
                                    loading = false,
                                    error = null,
                                ),
                            )
                        }
                    } else {
                        current.copy(
                            savedPrompts = current.savedPrompts.copy(
                                activeManager = manager,
                                loading = false,
                                error = SpatialSavedPromptsModel.formatSavedPromptError(err!!, current.selectedLanguageTag),
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentHubGen(hubGen) && loadSeq == seq && currentManagerLocked(state.value) == manager) {
                loadJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun saveSavedPrompt(id: String?, rawName: String, rawText: String) {
        val hubGen: Long
        val manager: String?
        val api: SavedPromptsApi?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        val opSeq: Long
        val name: String
        val text: String
        synchronized(hubStorageLock) {
            if (state.value.savedPrompts.isMutating) return
            hubGen = currentGenLocked()
            manager = currentManagerLocked(state.value)
            isDemo = isDemoModeLocked()
            api = activeApiLocked(manager)
            activeScope = activeScopeLocked() ?: defaultScope
            if (isDemo) {
                when (val validation = SpatialSavedPromptsModel.validatePromptInput(rawName, rawText, state.value.savedPrompts.prompts, id)) {
                    is SpatialSavedPromptsModel.ValidationResult.Invalid -> {
                        state.update { it.copy(savedPrompts = it.savedPrompts.copy(saveError = validation.errorCode)) }
                        return
                    }
                    is SpatialSavedPromptsModel.ValidationResult.Valid -> {
                        invalidateInFlightLoadLocked(preserveAsPending = false)
                        val now = Instant.now().toString()
                        state.update { current ->
                            val existing = current.savedPrompts.prompts
                            val updated = if (id != null && existing.any { it.id == id }) {
                                existing.map { p ->
                                    if (p.id == id) p.copy(name = validation.name, text = validation.text, updatedAt = now) else p
                                }
                            } else {
                                existing + SavedPrompt(
                                    id = "demo-prompt-${UUID.randomUUID()}",
                                    name = validation.name,
                                    text = validation.text,
                                    createdAt = now,
                                    updatedAt = now,
                                )
                            }
                            current.copy(
                                savedPrompts = current.savedPrompts.copy(
                                    prompts = updated,
                                    activeManager = manager,
                                    loading = false,
                                    error = null,
                                    saveError = null,
                                    saveSuccessSeq = current.savedPrompts.saveSuccessSeq + 1L,
                                ),
                            )
                        }
                        return
                    }
                }
            }
            if (api == null) return
            name = rawName.trim()
            text = rawText.replace("\r\n", "\n").replace('\r', '\n').trim()
            if (name.removePrefix("/").isEmpty()) {
                state.update { it.copy(savedPrompts = it.savedPrompts.copy(saveError = "saved_prompt_err_name")) }
                return
            }
            if (text.isEmpty()) {
                state.update { it.copy(savedPrompts = it.savedPrompts.copy(saveError = "saved_prompt_err_text")) }
                return
            }
            invalidateInFlightLoadLocked(preserveAsPending = true)
            mutationSeq += 1L
            opSeq = mutationSeq
            state.update {
                it.copy(
                    savedPrompts = it.savedPrompts.copy(
                        activeManager = manager,
                        loading = false,
                        saving = true,
                        saveError = null,
                    ),
                )
            }
        }
        val liveApi = api ?: return
        val job = activeScope.launch {
            val result = runCatching { liveApi.save(id = id, name = name, text = text) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var triggerDeferredRefresh = false
            var managerDrifted = false
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen) || mutationSeq != opSeq) return@launch
                mutationJob = null
                if (currentManagerLocked(state.value) != manager) {
                    state.update { it.copy(savedPrompts = it.savedPrompts.copy(saving = false, mutatingId = null)) }
                    managerDrifted = true
                } else {
                    state.update { current ->
                        if (result.isSuccess) {
                            val saved = result.getOrThrow()
                            val existing = current.savedPrompts.prompts
                            val next = if (existing.any { it.id == saved.id }) {
                                existing.map { if (it.id == saved.id) saved else it }
                            } else {
                                existing + saved
                            }
                            current.copy(
                                savedPrompts = current.savedPrompts.copy(
                                    prompts = next,
                                    saving = false,
                                    error = null,
                                    saveError = null,
                                    saveSuccessSeq = current.savedPrompts.saveSuccessSeq + 1L,
                                ),
                            )
                        } else {
                            current.copy(
                                savedPrompts = current.savedPrompts.copy(
                                    saving = false,
                                    saveError = SpatialSavedPromptsModel.formatSavedPromptError(err!!, current.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                    if (pendingRefreshAfterMutation) {
                        pendingRefreshAfterMutation = false
                        triggerDeferredRefresh = true
                    }
                }
            }
            when {
                managerDrifted -> onActiveAssistantChanged()
                triggerDeferredRefresh -> refreshSavedPrompts()
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentHubGen(hubGen) && mutationSeq == opSeq && currentManagerLocked(state.value) == manager) {
                mutationJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun deleteSavedPrompt(
        id: String,
        expectedName: String? = null,
        expectedText: String? = null,
    ) {
        if (id.isBlank()) return
        val hubGen: Long
        val manager: String?
        val api: SavedPromptsApi?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        val previous: List<SavedPrompt>
        val opSeq: Long
        synchronized(hubStorageLock) {
            if (state.value.savedPrompts.isMutating) return
            hubGen = currentGenLocked()
            manager = currentManagerLocked(state.value)
            isDemo = isDemoModeLocked()
            api = activeApiLocked(manager)
            if (!isDemo && api == null) return
            activeScope = activeScopeLocked() ?: defaultScope
            previous = state.value.savedPrompts.prompts
            val existing = previous.firstOrNull { it.id == id } ?: return
            if ((expectedName != null && existing.name != expectedName) ||
                (expectedText != null && existing.text != expectedText)
            ) {
                return
            }
            invalidateInFlightLoadLocked(preserveAsPending = !isDemo)
            mutationSeq += 1L
            opSeq = mutationSeq
            state.update { current ->
                current.copy(
                    savedPrompts = current.savedPrompts.copy(
                        prompts = current.savedPrompts.prompts.filterNot { it.id == id },
                        activeManager = manager,
                        loading = false,
                        mutatingId = if (isDemo) null else id,
                        error = null,
                    ),
                )
            }
        }
        if (isDemo) return
        val liveApi = api ?: return
        val job = activeScope.launch {
            val result = runCatching { liveApi.delete(id) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var triggerDeferredRefresh = false
            var managerDrifted = false
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen) || mutationSeq != opSeq) return@launch
                mutationJob = null
                if (currentManagerLocked(state.value) != manager) {
                    state.update { it.copy(savedPrompts = it.savedPrompts.copy(saving = false, mutatingId = null)) }
                    managerDrifted = true
                } else {
                    state.update { current ->
                        if (result.isSuccess) {
                            current.copy(savedPrompts = current.savedPrompts.copy(mutatingId = null, error = null))
                        } else {
                            current.copy(
                                savedPrompts = current.savedPrompts.copy(
                                    prompts = previous,
                                    mutatingId = null,
                                    error = SpatialSavedPromptsModel.formatSavedPromptError(err!!, current.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                    if (pendingRefreshAfterMutation) {
                        pendingRefreshAfterMutation = false
                        triggerDeferredRefresh = true
                    }
                }
            }
            when {
                managerDrifted -> onActiveAssistantChanged()
                triggerDeferredRefresh -> refreshSavedPrompts()
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentHubGen(hubGen) && mutationSeq == opSeq && currentManagerLocked(state.value) == manager) {
                mutationJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun moveSavedPrompt(id: String, delta: Int) {
        if (id.isBlank() || delta == 0) return
        val hubGen: Long
        val manager: String?
        val api: SavedPromptsApi?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        val previous: List<SavedPrompt>
        val reordered: List<SavedPrompt>
        val opSeq: Long
        synchronized(hubStorageLock) {
            if (state.value.savedPrompts.isMutating) return
            hubGen = currentGenLocked()
            manager = currentManagerLocked(state.value)
            isDemo = isDemoModeLocked()
            api = activeApiLocked(manager)
            if (!isDemo && api == null) return
            activeScope = activeScopeLocked() ?: defaultScope
            previous = state.value.savedPrompts.prompts
            reordered = SpatialSavedPromptsModel.movePrompt(previous, id, delta)
            if (reordered == previous) return
            invalidateInFlightLoadLocked(preserveAsPending = !isDemo)
            mutationSeq += 1L
            opSeq = mutationSeq
            state.update { current ->
                current.copy(
                    savedPrompts = current.savedPrompts.copy(
                        prompts = reordered,
                        activeManager = manager,
                        loading = false,
                        mutatingId = if (isDemo) null else id,
                        error = null,
                    ),
                )
            }
        }
        if (isDemo) return
        val liveApi = api ?: return
        val job = activeScope.launch {
            val result = runCatching { liveApi.reorder(reordered.map(SavedPrompt::id)) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var triggerDeferredRefresh = false
            var managerDrifted = false
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen) || mutationSeq != opSeq) return@launch
                mutationJob = null
                if (currentManagerLocked(state.value) != manager) {
                    state.update { it.copy(savedPrompts = it.savedPrompts.copy(saving = false, mutatingId = null)) }
                    managerDrifted = true
                } else {
                    val isOrderConflict = err is HubFailure && err.status == 409
                    state.update { current ->
                        if (result.isSuccess) {
                            current.copy(
                                savedPrompts = current.savedPrompts.copy(
                                    prompts = result.getOrThrow(),
                                    mutatingId = null,
                                    error = null,
                                ),
                            )
                        } else {
                            current.copy(
                                savedPrompts = current.savedPrompts.copy(
                                    prompts = previous,
                                    mutatingId = null,
                                    error = SpatialSavedPromptsModel.formatSavedPromptError(err!!, current.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                    if (pendingRefreshAfterMutation || isOrderConflict) {
                        pendingRefreshAfterMutation = false
                        triggerDeferredRefresh = true
                    }
                }
            }
            when {
                managerDrifted -> onActiveAssistantChanged()
                triggerDeferredRefresh -> refreshSavedPrompts()
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentHubGen(hubGen) && mutationSeq == opSeq && currentManagerLocked(state.value) == manager) {
                mutationJob = job
            } else {
                job.cancel()
            }
        }
    }
}
