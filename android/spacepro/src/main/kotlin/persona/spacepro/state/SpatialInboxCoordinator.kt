package persona.spacepro.state

import java.time.Instant
import java.util.UUID
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import persona.core.contracts.InboxFolder
import persona.core.contracts.InboxFolderBy
import persona.core.contracts.InboxFolderMove
import persona.core.contracts.InboxFolders
import persona.core.contracts.api.InboxActionsTransport
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InboxBulkAction
import persona.core.contracts.api.InboxCreateTaskRequest
import persona.core.contracts.api.InboxDoneTarget
import persona.core.contracts.api.InboxPersonalTodoRequest
import persona.core.contracts.api.InboxSuggestionStale
import persona.core.contracts.api.RequestManager
import persona.core.demo.DemoHub
import persona.core.domain.ShareRedact
import persona.core.hub.HubFailure
import persona.core.hub.OkHttpHubConnection

/**
 * Structured outcome of `POST /api/v1/inbox/bulk` or fallback `POST /api/v1/inbox/done`,
 * preserving `unchanged` IDs (for reconciliation refresh) and retryable `failed` IDs (for Undo retry).
 */
data class SpatialInboxBulkOutcome(
    val changedIds: List<String> = emptyList(),
    val unchangedIds: List<String> = emptyList(),
    val failedIds: List<String> = emptyList(),
    val skippedCount: Int = 0,
) {
    val totalNotChanged: Int get() = skippedCount + failedIds.size
}

/**
 * Pure Kotlin helpers, wire parsers, and Demo fixtures for Wave 36 Deep Inbox Workbench
 * (collect now, AI draft reply, suggestion confirm/reject/instruct, bulk triage + undo,
 * folders filter & move, mute/unmute management, create task / personal to-do, and handoff).
 */
object SpatialInboxModel {
    private val BEARER_TOKEN_REGEX = Regex("""(?i)\bBearer\s+\S+""")

    /** Normalizes a folder filter: `""` (all), `"/"` (unfiled), or normalized folder path. */
    fun normalizeFolderFilter(raw: String): String {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return ""
        if (trimmed == InboxFolders.UNFILED_FILTER) return InboxFolders.UNFILED_FILTER
        return InboxFolders.normalizeFolder(trimmed)
    }

    /** Filters Inbox items by [folderFilter] using canonical `InboxFolders.inFolderFilter` semantics. */
    fun filterByFolder(items: List<InboxItemSummary>, folderFilter: String): List<InboxItemSummary> {
        val clean = normalizeFolderFilter(folderFilter)
        if (clean.isEmpty()) return items
        return items.filter { InboxFolders.inFolderFilter(it.folder, clean) }
    }

    /**
     * Merges server-reported [serverFolders] with folder paths observed on [items], keeping
     * non-empty normalized paths sorted with open-count rollups so folder chips stay accurate
     * even on hubs without `GET /api/v1/inbox/folders`.
     */
    fun mergedFolders(serverFolders: List<InboxFolder>, items: List<InboxItemSummary>): List<InboxFolder> {
        val byPath = LinkedHashMap<String, InboxFolder>()
        for (folder in serverFolders) {
            val norm = InboxFolders.normalizeFolder(folder.path)
            if (norm.isEmpty()) continue
            val prev = byPath[norm]
            byPath[norm] = if (prev == null) {
                InboxFolder(path = norm, count = folder.count.coerceAtLeast(0), open = folder.open.coerceAtLeast(0))
            } else {
                prev.copy(
                    count = maxOf(prev.count, folder.count.coerceAtLeast(0)),
                    open = maxOf(prev.open, folder.open.coerceAtLeast(0)),
                )
            }
        }
        val itemCounts = HashMap<String, Pair<Int, Int>>()
        for (item in items) {
            val norm = item.folder?.let(InboxFolders::normalizeFolder)?.takeIf(String::isNotEmpty) ?: continue
            val (tot, open) = itemCounts[norm] ?: (0 to 0)
            itemCounts[norm] = (tot + 1) to (open + if (!item.done) 1 else 0)
        }
        for ((path, counts) in itemCounts) {
            val prev = byPath[path]
            byPath[path] = if (prev == null) {
                InboxFolder(path = path, count = counts.first, open = counts.second)
            } else {
                prev.copy(
                    count = maxOf(prev.count, counts.first),
                    open = maxOf(prev.open, counts.second),
                )
            }
        }
        return byPath.values.sortedWith(
            compareByDescending<InboxFolder> { it.open }
                .thenBy { it.path.lowercase() },
        )
    }

    fun parseFoldersResponse(root: JsonObject): Pair<Boolean, List<InboxFolder>> {
        val enabled = (root["enabled"] as? JsonPrimitive)?.booleanOrNull == true
        val rawFolders = (root["folders"] as? JsonArray).orEmpty().mapNotNull { elem ->
            val obj = elem as? JsonObject ?: return@mapNotNull null
            val path = (obj["path"] as? JsonPrimitive)?.contentOrNull
                ?.let(InboxFolders::normalizeFolder)
                ?.takeIf(String::isNotEmpty)
                ?: return@mapNotNull null
            val count = (obj["count"] as? JsonPrimitive)?.intOrNull ?: 0
            val open = (obj["open"] as? JsonPrimitive)?.intOrNull ?: 0
            InboxFolder(path = path, count = count.coerceAtLeast(0), open = open.coerceAtLeast(0))
        }
        return enabled to rawFolders
    }

    fun parseMutesResponse(root: JsonObject, manager: String? = null): List<SpatialInboxMuteEntry> {
        val raw = (root["mutes"] as? JsonArray).orEmpty().mapNotNull { elem ->
            val obj = elem as? JsonObject ?: return@mapNotNull null
            parseSingleMute(obj, manager)
        }
        return raw.sortedByDescending { it.createdAt.orEmpty() }
    }

    fun parseSingleMute(obj: JsonObject, manager: String? = null): SpatialInboxMuteEntry? {
        val id = (obj["id"] as? JsonPrimitive)?.contentOrNull?.trim().orEmpty()
        if (id.isEmpty()) return null
        val source = (obj["source"] as? JsonPrimitive)?.contentOrNull?.trim().orEmpty()
        val sourceName = (obj["source_name"] as? JsonPrimitive)?.contentOrNull?.trim()?.takeIf(String::isNotEmpty)
        val tag = (obj["tag"] as? JsonPrimitive)?.contentOrNull?.trim().orEmpty()
        val value = (obj["value"] as? JsonPrimitive)?.contentOrNull?.trim().orEmpty()
        val name = (obj["name"] as? JsonPrimitive)?.contentOrNull?.trim().orEmpty().ifEmpty { value }
        val createdAt = (obj["created_at"] as? JsonPrimitive)?.contentOrNull?.trim()?.takeIf(String::isNotEmpty)
        return SpatialInboxMuteEntry(
            id = id,
            source = source,
            sourceName = sourceName,
            tag = tag,
            value = value,
            name = name,
            createdAt = createdAt,
            manager = manager?.trim()?.takeIf(String::isNotEmpty),
        )
    }

    /** Stable lookup key mapping a wire `(manager, hubId)` pair back to its local `InboxItemSummary.id`. */
    fun undoTargetKey(hubId: String, manager: String?): String {
        val normMgr = manager?.trim()
            ?.takeIf { it.isNotEmpty() && it != persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER }
            .orEmpty()
        return "$normMgr\u001F$hubId"
    }

    /**
     * Extracts changed, unchanged, and retryable failed hub item IDs plus skipped count from
     * `POST /api/v1/inbox/bulk` or fallback `POST /api/v1/inbox/done`.
     * - Falls back to legacy `ids` ONLY when `changed` is absent (never when `changed: []`).
     * - Recognizes `id`, `item_id`, and `hub_id` object keys.
     * - Deduplicates overlaps across `changed`, `failed`, and `skipped` to prevent double-counting.
     */
    fun parseBulkOutcome(root: JsonObject): SpatialInboxBulkOutcome {
        fun extractIdFromElement(elem: kotlinx.serialization.json.JsonElement): String? {
            (elem as? JsonPrimitive)?.contentOrNull?.trim()?.takeIf(String::isNotEmpty)?.let { return it }
            val obj = elem as? JsonObject ?: return null
            for (field in arrayOf("id", "item_id", "hub_id")) {
                (obj[field] as? JsonPrimitive)?.contentOrNull?.trim()?.takeIf(String::isNotEmpty)?.let { return it }
            }
            return null
        }
        fun extractIdsWithMissingCount(key: String): Pair<List<String>, Int> {
            val arr = (root[key] as? JsonArray).orEmpty()
            val ids = ArrayList<String>(arr.size)
            var missing = 0
            for (elem in arr) {
                val id = extractIdFromElement(elem)
                if (id != null) ids += id else missing++
            }
            return ids.distinct() to missing
        }
        val changedIds = if (root.containsKey("changed")) {
            extractIdsWithMissingCount("changed").first
        } else {
            extractIdsWithMissingCount("ids").first
        }
        val changedSet = changedIds.toHashSet()
        val unchangedIds = extractIdsWithMissingCount("unchanged").first.filter { it !in changedSet }
        val (rawFailedIds, failedWithoutId) = extractIdsWithMissingCount("failed")
        val failedIds = rawFailedIds.filter { it !in changedSet }
        val failedSet = failedIds.toHashSet()
        val (rawSkippedIds, skippedWithoutId) = extractIdsWithMissingCount("skipped")
        val uniqueSkippedIds = rawSkippedIds.filter { it !in changedSet && it !in failedSet }
        val skippedCount = uniqueSkippedIds.size + skippedWithoutId + failedWithoutId
        return SpatialInboxBulkOutcome(
            changedIds = changedIds,
            unchangedIds = unchangedIds,
            failedIds = failedIds,
            skippedCount = skippedCount,
        )
    }

    /** App-level item IDs settled locally when muting [target] by [option] (matching `InboxMutes.mutedBy`). */
    fun mutedItemAppIds(
        items: List<InboxItemSummary>,
        target: InboxItemSummary,
        option: SpatialInboxMuteOption?,
    ): Set<String> {
        if (option == null) return setOf(target.id)
        return items.asSequence()
            .filter { item ->
                !item.done &&
                    item.manager == target.manager &&
                    item.source == target.source &&
                    item.muteOptions.any { it.tag == option.tag && it.value == option.value }
            }
            .map { it.id }
            .toSet() + target.id
    }

    /**
     * Reconciles newly generated AI drafts from [draftsByItemId] into hoisted per-item [replyDrafts]
     * tracked by [appliedEpochs]. Applying at the workbench level ensures drafts arriving while an item
     * is collapsed, switched, or scrolled out of `LazyColumn` are preserved without overwriting manual
     * edits on already-applied epochs.
     */
    fun reconcileGeneratedDrafts(
        draftsByItemId: Map<String, SpatialInboxItemDraftState>,
        appliedEpochs: MutableMap<String, Long>,
        replyDrafts: MutableMap<String, String>,
    ) {
        if (draftsByItemId.isEmpty()) {
            appliedEpochs.clear()
            return
        }
        draftsByItemId.forEach { (itemId, draftState) ->
            val generated = draftState.generatedDraft
            val applied = appliedEpochs[itemId] ?: 0L
            if (draftState.draftEpoch > applied && !generated.isNullOrBlank()) {
                appliedEpochs[itemId] = draftState.draftEpoch
                replyDrafts[itemId] = generated
            }
        }
    }

    fun redactError(err: Throwable, languageTag: String): String {
        val raw = SpatialErrorFormatting.formatUserFacingError(err, languageTag)
        val withoutBearer = BEARER_TOKEN_REGEX.replace(raw, "Bearer [redacted]")
        val redacted = ShareRedact.stripHubCredentialsInText(withoutBearer).trim()
        return SpatialKnowledgeWriteModel.truncateSurrogateSafe(redacted, 320)
    }

    fun redactText(raw: String?): String? =
        raw?.trim()?.takeIf(String::isNotEmpty)?.let {
            val withoutBearer = BEARER_TOKEN_REGEX.replace(it, "Bearer [redacted]")
            SpatialKnowledgeWriteModel.truncateSurrogateSafe(
                ShareRedact.stripHubCredentialsInText(withoutBearer).trim(),
                240,
            )
        }

    /** Seeded Demo active mutes so the Muted Sources panel is immediately inspectable in Demo mode. */
    fun demoInitialMutes(now: Instant = Instant.now()): List<SpatialInboxMuteEntry> = listOf(
        SpatialInboxMuteEntry(
            id = "demo-mute-1",
            source = "github",
            sourceName = "GitHub",
            tag = "repo",
            value = "example/demo-repo",
            name = "example/demo-repo",
            createdAt = now.minusSeconds(14_400L).toString(),
        ),
    )

    /** Seeded Demo personal to-do sections for the Create Personal To-do form. */
    val demoPersonalTodoSections: List<String> = listOf("Today", "Follow-ups", "Reading")
}

/**
 * Coordinates Wave 36 Deep Inbox Workbench actions on top of [InboxAssistantTransport] and
 * [InboxActionsTransport], with strict `hubStorageLock` / `hubGen` / connection / keyed-seq
 * fencing, multi-manager `RequestManager` scoping, and full stateful Demo mode parity.
 */
internal class SpatialInboxCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val activeInboxTransportLocked: () -> InboxAssistantTransport?,
    private val activeInboxActionsLocked: () -> InboxActionsTransport?,
    private val onInboxChanged: (hubGen: Long) -> Unit = {},
    private val onInboxAndTodosChanged: (hubGen: Long) -> Unit = {},
    private val transportProvider: ((hubGen: Long) -> InboxAssistantTransport?)? = null,
    private val actionsProvider: ((hubGen: Long) -> InboxActionsTransport?)? = null,
    private val nowProvider: () -> Instant = { Instant.now() },
) {
    private var collectSeq: Long = 0L
    private var collectJob: Job? = null
    private var foldersSeq: Long = 0L
    private var foldersJob: Job? = null
    private var mutesSeq: Long = 0L
    private var mutesJob: Job? = null
    private var bulkSeq: Long = 0L
    private var bulkJob: Job? = null
    private val sectionsSeqs = HashMap<String, Long>()
    private val sectionsJobs = HashMap<String, Job>()
    private var keyedOpSeq: Long = 0L
    private val itemActionSeqs = HashMap<String, Long>()
    private val itemActionJobs = HashMap<String, Job>()
    private val draftSeqs = HashMap<String, Long>()
    private val draftJobs = HashMap<String, Job>()
    private var demoMutes: MutableList<SpatialInboxMuteEntry>? = null
    private var demoMuteSeq: Int = 2
    private var demoTaskSeq: Int = 1

    /** Caller MUST hold [hubStorageLock]. */
    fun clearLocked() {
        collectJob?.cancel(); collectJob = null; collectSeq++
        foldersJob?.cancel(); foldersJob = null; foldersSeq++
        mutesJob?.cancel(); mutesJob = null; mutesSeq++
        bulkJob?.cancel(); bulkJob = null; bulkSeq++
        sectionsJobs.values.forEach { it.cancel() }; sectionsJobs.clear(); sectionsSeqs.clear()
        keyedOpSeq++
        itemActionJobs.values.forEach { it.cancel() }; itemActionJobs.clear(); itemActionSeqs.clear()
        draftJobs.values.forEach { it.cancel() }; draftJobs.clear(); draftSeqs.clear()
        demoMutes = null
        demoMuteSeq = 2
        demoTaskSeq = 1
    }

    private fun activeTransportLocked(hubGen: Long): InboxAssistantTransport? {
        transportProvider?.let { return it(hubGen) }
        return activeInboxTransportLocked()
    }

    private fun activeActionsLocked(hubGen: Long): InboxActionsTransport? {
        actionsProvider?.let { return it(hubGen) }
        return activeInboxActionsLocked()
    }

    private fun isDemoLocked(): Boolean =
        activeDemoHubLocked() != null &&
            activeLiveConnectionLocked() == null &&
            transportProvider == null &&
            actionsProvider == null

    private fun isItemBusyLocked(itemId: String): Boolean =
        itemId in state.value.mutatingInboxIds ||
            itemId in state.value.inboxWorkbench.actingItemIds ||
            state.value.inboxWorkbench.bulkRunning

    private fun findItemLocked(itemId: String): InboxItemSummary? =
        state.value.hubParity.inboxItems.firstOrNull { it.id == itemId }
            ?: state.value.inboxDoneHistory.firstOrNull { it.id == itemId }

    private fun activeManagersLocked(): List<String?> {
        val extras = state.value.hubParity.inboxItems
            .asSequence()
            .mapNotNull { it.manager?.trim()?.takeIf(String::isNotEmpty) }
            .distinct()
            .toList()
        return listOf<String?>(null) + extras
    }

    private data class ResolvedInboxManagers(
        val managers: List<String?>,
        val discoveryError: Throwable? = null,
    )

    private suspend fun resolveInboxManagers(
        transport: InboxAssistantTransport?,
        baseline: List<String?>,
    ): ResolvedInboxManagers {
        var discoveryError: Throwable? = null
        val fromHub = if (transport != null) {
            val res = runCatching { transport.inboxManagers() }
            val err = res.exceptionOrNull()
            if (err is CancellationException) throw err
            if (err != null && !isRouteUnsupported(err)) {
                discoveryError = err
            }
            res.getOrNull().orEmpty()
        } else {
            emptyList()
        }
        val seen = LinkedHashSet<String>()
        val merged = ArrayList<String?>()
        fun addMgr(raw: String?) {
            val clean = raw?.trim()?.takeIf {
                it.isNotEmpty() && it != persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER
            }
            if (seen.add(clean.orEmpty())) merged += clean
        }
        addMgr(null)
        fromHub.forEach(::addMgr)
        baseline.forEach(::addMgr)
        return ResolvedInboxManagers(managers = merged, discoveryError = discoveryError)
    }

    /** Caller MUST hold [hubStorageLock]. Invalidates cached personal-to-do sections for [mgrKey] (or all when null). */
    private fun invalidatePersonalTodoSectionsLocked(mgrKey: String? = null) {
        if (mgrKey == null) {
            sectionsJobs.values.forEach { it.cancel() }
            sectionsJobs.clear()
            for (k in sectionsSeqs.keys.toList()) {
                sectionsSeqs[k] = (sectionsSeqs[k] ?: 0L) + 1L
            }
        } else {
            sectionsJobs.remove(mgrKey)?.cancel()
            sectionsSeqs[mgrKey] = (sectionsSeqs[mgrKey] ?: 0L) + 1L
        }
    }

    private fun ensureDemoMutesLocked(): MutableList<SpatialInboxMuteEntry> =
        demoMutes ?: SpatialInboxModel.demoInitialMutes(nowProvider()).toMutableList().also { demoMutes = it }

    fun dismissFeedback(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        feedback = null,
                        pendingBulkUndo = null,
                    ),
                )
            }
        }
    }

    /** Clears only the cached generated draft text after the user sends it, preserving in-flight drafting & epoch. */
    fun clearGeneratedDraft(itemId: String, expectedHubGen: Long? = null) {
        val cleanId = itemId.trim()
        if (cleanId.isEmpty()) return
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val prev = state.value.inboxWorkbench.draftsByItemId[cleanId] ?: return
            if (prev.generatedDraft == null) return
            state.update { current ->
                val cur = current.inboxWorkbench.draftsByItemId[cleanId] ?: return@update current
                current.copy(
                    inboxWorkbench = current.inboxWorkbench.copy(
                        draftsByItemId = current.inboxWorkbench.draftsByItemId + (cleanId to cur.copy(generatedDraft = null)),
                    ),
                )
            }
        }
    }

    fun setFolderFilter(rawFilter: String, expectedHubGen: Long? = null) {
        val clean = SpatialInboxModel.normalizeFolderFilter(rawFilter)
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(folderFilter = clean)) }
        }
    }

    fun setMutesPanelOpen(open: Boolean, expectedHubGen: Long? = null) {
        var shouldLoad = false
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val wb = state.value.inboxWorkbench
            shouldLoad = open && wb.mutes.isEmpty() && !wb.mutesLoading && wb.mutesSupported
            state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(mutesPanelOpen = open)) }
        }
        if (shouldLoad) loadMutes(force = false, expectedHubGen = expectedHubGen)
    }

    // ---- 1. Explicit Collection (`POST /api/v1/inbox/refresh`) ----

    fun collectNow(expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val actions: InboxActionsTransport?
        val transport: InboxAssistantTransport?
        val baselineManagers: List<String?>
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.inboxWorkbench.collecting || collectJob?.isActive == true) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            actions = if (isDemo) null else activeActionsLocked(hubGen)
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            baselineManagers = activeManagersLocked()
            collectJob?.cancel()
            seq = ++collectSeq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        collecting = true,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || collectSeq != seq) return
                state.update {
                    it.copy(
                        inboxWorkbench = it.inboxWorkbench.copy(
                            collecting = false,
                            feedback = SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.Collected),
                        ),
                    )
                }
            }
            return
        }

        if (actions == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && collectSeq == seq) {
                    state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(collecting = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            var succeededAny = false
            var firstFailure: Throwable? = null
            try {
                val resolved = resolveInboxManagers(transport, baselineManagers)
                for (mgr in resolved.managers) {
                    val res = runCatching {
                        withContext(RequestManager(mgr.orEmpty())) { actions.collectNow() }
                    }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    if (res.isSuccess) {
                        succeededAny = true
                    } else if (firstFailure == null) {
                        firstFailure = err
                    }
                }
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || collectSeq != seq) {
                        return@launch
                    }
                    collectJob = null
                    if (succeededAny) {
                        invalidatePersonalTodoSectionsLocked(null)
                        val rosterFailure = resolved.discoveryError
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    collecting = false,
                                    personalTodoSectionsLoaded = false,
                                    personalTodoSectionsLoadedManagers = emptySet(),
                                    personalTodoSectionsErrorsByManager = emptyMap(),
                                    feedback = if (rosterFailure != null) {
                                        SpatialInboxFeedback(
                                            detail = SpatialInboxModel.redactError(rosterFailure, current.selectedLanguageTag),
                                            isError = true,
                                        )
                                    } else {
                                        SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.Collected)
                                    },
                                ),
                            )
                        }
                    } else {
                        val failure = firstFailure ?: IllegalStateException("Collect failed")
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    collecting = false,
                                    feedback = SpatialInboxFeedback(
                                        noticeKind = if (unsupported) SpatialInboxNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialInboxModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
                if (succeededAny) {
                    onInboxChanged(hubGen)
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && collectSeq == seq) {
                        collectJob = null
                        if (state.value.inboxWorkbench.collecting) {
                            state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(collecting = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && collectSeq == seq) {
                if (job.isActive) collectJob = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- 2. Folders Load & Move (`GET /api/v1/inbox/folders`, `PUT /api/v1/inbox/{id}/folder`) ----

    fun loadFolders(force: Boolean = false, expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val wb = state.value.inboxWorkbench
            if (wb.foldersLoading || foldersJob?.isActive == true) return
            if (!force && (!wb.foldersSupported || wb.folders.isNotEmpty())) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            foldersJob?.cancel()
            seq = ++foldersSeq
            state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(foldersLoading = true)) }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || foldersSeq != seq) return
                val derived = SpatialInboxModel.mergedFolders(emptyList(), state.value.hubParity.inboxItems)
                state.update {
                    it.copy(
                        inboxWorkbench = it.inboxWorkbench.copy(
                            foldersEnabled = true,
                            folders = derived,
                            foldersLoading = false,
                            foldersSupported = true,
                        ),
                    )
                }
            }
            return
        }

        if (transport == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && foldersSeq == seq) {
                    state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(foldersLoading = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val res = runCatching { withContext(RequestManager("")) { transport.inboxFolders(sources = "all") } }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || foldersSeq != seq) {
                        return@launch
                    }
                    foldersJob = null
                    res.onSuccess { body ->
                        val (enabled, folders) = SpatialInboxModel.parseFoldersResponse(body)
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    foldersEnabled = enabled,
                                    folders = folders,
                                    foldersLoading = false,
                                    foldersSupported = true,
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    foldersLoading = false,
                                    foldersSupported = if (unsupported) false else current.inboxWorkbench.foldersSupported,
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && foldersSeq == seq) {
                        foldersJob = null
                        if (state.value.inboxWorkbench.foldersLoading) {
                            state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(foldersLoading = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && foldersSeq == seq) {
                if (job.isActive) foldersJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun moveItemFolder(itemId: String, move: InboxFolderMove, expectedHubGen: Long? = null) {
        val cleanId = itemId.trim()
        if (cleanId.isEmpty()) return
        val normalizedMove = when (move) {
            is InboxFolderMove.Set -> {
                val norm = InboxFolders.normalizeFolder(move.path)
                if (norm.isEmpty()) return
                InboxFolderMove.Set(norm)
            }
            InboxFolderMove.Unfiled -> InboxFolderMove.Unfiled
            InboxFolderMove.LetAiDecide -> InboxFolderMove.LetAiDecide
        }
        val hubGen: Long
        val seq: Long
        val target: InboxItemSummary
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isItemBusyLocked(cleanId)) return
            target = findItemLocked(cleanId) ?: return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            // Cancel stale folders read so an earlier GET cannot overwrite post-move counts.
            foldersJob?.cancel(); foldersJob = null; foldersSeq++
            itemActionJobs.remove(cleanId)?.cancel()
            seq = ++keyedOpSeq
            itemActionSeqs[cleanId] = seq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        foldersLoading = false,
                        actingItemIds = it.inboxWorkbench.actingItemIds + cleanId,
                        feedback = null,
                    ),
                )
            }
        }

        fun applyLocalFolder(item: InboxItemSummary): InboxItemSummary = when (normalizedMove) {
            is InboxFolderMove.Set -> item.copy(folder = normalizedMove.path, folderBy = InboxFolderBy.USER)
            InboxFolderMove.Unfiled -> item.copy(folder = null, folderBy = InboxFolderBy.USER)
            InboxFolderMove.LetAiDecide -> item.copy(folder = null, folderBy = InboxFolderBy.MODEL)
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || itemActionSeqs[cleanId] != seq) return
                itemActionSeqs.remove(cleanId)
                val updated = applyLocalFolder(target)
                applyUpdatedItemLocked(
                    itemId = cleanId,
                    updated = updated,
                    notice = SpatialInboxNoticeKind.FolderMoved,
                    bumpActionEpoch = true,
                    refreshDemoFolders = true,
                )
            }
            return
        }

        if (transport == null) {
            clearItemActionLocked(hubGen, cleanId, seq)
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            var refreshFolders = false
            try {
                val res = runCatching {
                    withContext(RequestManager(target.manager.orEmpty())) {
                        transport.moveInboxItemFolder(target.hubId, normalizedMove)
                    }
                }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || itemActionSeqs[cleanId] != seq) {
                        return@launch
                    }
                    itemActionJobs.remove(cleanId)
                    itemActionSeqs.remove(cleanId)
                    res.onSuccess { body ->
                        refreshFolders = true
                        val parsed = SpatialParityCodecs.parseSingleInboxItem(body, fallbackManager = target.manager)
                        val updated = if (parsed != null && parsed.id == cleanId) {
                            target.copy(
                                folder = parsed.folder,
                                folderBy = parsed.folderBy ?: applyLocalFolder(target).folderBy,
                                version = parsed.version ?: target.version,
                            )
                        } else {
                            applyLocalFolder(target)
                        }
                        applyUpdatedItemLocked(
                            itemId = cleanId,
                            updated = updated,
                            notice = SpatialInboxNoticeKind.FolderMoved,
                            bumpActionEpoch = true,
                        )
                    }.onFailure { failure ->
                        applyItemActionFailureLocked(cleanId, failure)
                    }
                }
                if (refreshFolders) {
                    loadFolders(force = true, expectedHubGen = hubGen)
                }
            } finally {
                clearItemActionOnFinallyLocked(hubGen, connection, cleanId, seq)
            }
        }
        registerItemActionJobLocked(hubGen, connection, cleanId, seq, job)
    }

    // ---- 3. AI Draft Reply (`POST /api/v1/inbox/{id}/draft` — NEVER auto-sends) ----

    fun draftReply(itemId: String, instruction: String = "", expectedHubGen: Long? = null) {
        val cleanId = itemId.trim()
        if (cleanId.isEmpty()) return
        val cleanInstruction = instruction.trim()
        val hubGen: Long
        val seq: Long
        val target: InboxItemSummary
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val actions: InboxActionsTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.inboxWorkbench.bulkRunning) return
            target = findItemLocked(cleanId) ?: return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            actions = if (isDemo) null else activeActionsLocked(hubGen)
            draftJobs.remove(cleanId)?.cancel()
            seq = ++keyedOpSeq
            draftSeqs[cleanId] = seq
            state.update { current ->
                val prev = current.inboxWorkbench.draftsByItemId[cleanId] ?: SpatialInboxItemDraftState()
                current.copy(
                    inboxWorkbench = current.inboxWorkbench.copy(
                        draftsByItemId = current.inboxWorkbench.draftsByItemId + (
                            cleanId to prev.copy(drafting = true, error = null)
                            ),
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || draftSeqs[cleanId] != seq) return
                draftSeqs.remove(cleanId)
                val demoDraft = if (cleanInstruction.isNotEmpty()) {
                    "Thanks for the update on \"${target.title}\" — $cleanInstruction"
                } else {
                    "Thanks for flagging \"${target.title}\" — reviewing now and will confirm shortly."
                }
                applyDraftReadyLocked(cleanId, demoDraft)
            }
            return
        }

        if (actions == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && draftSeqs[cleanId] == seq) {
                    draftSeqs.remove(cleanId)
                    clearDraftLoadingLocked(cleanId)
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val res = runCatching {
                    withContext(RequestManager(target.manager.orEmpty())) {
                        actions.draft(target.hubId, cleanInstruction)
                    }
                }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || draftSeqs[cleanId] != seq) {
                        return@launch
                    }
                    draftJobs.remove(cleanId)
                    draftSeqs.remove(cleanId)
                    res.onSuccess { text ->
                        applyDraftReadyLocked(cleanId, text.trim())
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            val prev = current.inboxWorkbench.draftsByItemId[cleanId] ?: SpatialInboxItemDraftState()
                            val errText = if (unsupported) null else SpatialInboxModel.redactError(failure, current.selectedLanguageTag)
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    draftsByItemId = current.inboxWorkbench.draftsByItemId + (
                                        cleanId to prev.copy(drafting = false, error = errText)
                                        ),
                                    feedback = SpatialInboxFeedback(
                                        noticeKind = if (unsupported) SpatialInboxNoticeKind.Unsupported else null,
                                        detail = errText,
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && draftSeqs[cleanId] == seq) {
                        draftJobs.remove(cleanId)
                        draftSeqs.remove(cleanId)
                        clearDraftLoadingLocked(cleanId)
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && draftSeqs[cleanId] == seq) {
                if (job.isActive) draftJobs[cleanId] = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- 4. Suggestion Governance (`POST /api/v1/inbox/{id}/suggestion`) ----

    fun actOnSuggestion(
        itemId: String,
        version: Long,
        action: String,
        text: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = itemId.trim()
        val cleanAction = action.trim().lowercase()
        val cleanText = text?.trim()?.takeIf(String::isNotEmpty)
        if (cleanId.isEmpty() || cleanAction !in setOf("confirm", "reject", "instruct")) return
        if (cleanAction == "instruct" && cleanText == null) return
        val hubGen: Long
        val seq: Long
        val target: InboxItemSummary
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isItemBusyLocked(cleanId)) return
            target = findItemLocked(cleanId) ?: return
            if (target.suggestion == null || target.suggestion.version != version) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            itemActionJobs.remove(cleanId)?.cancel()
            seq = ++keyedOpSeq
            itemActionSeqs[cleanId] = seq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        actingItemIds = it.inboxWorkbench.actingItemIds + cleanId,
                        feedback = null,
                    ),
                )
            }
        }

        val noticeKind = when (cleanAction) {
            "confirm" -> SpatialInboxNoticeKind.SuggestionConfirmed
            "reject" -> SpatialInboxNoticeKind.SuggestionRejected
            else -> SpatialInboxNoticeKind.SuggestionInstructed
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || itemActionSeqs[cleanId] != seq) return
                itemActionSeqs.remove(cleanId)
                val updated = when (cleanAction) {
                    "instruct" -> target.copy(
                        suggestion = target.suggestion?.copy(
                            version = version + 1L,
                            text = cleanText ?: target.suggestion.text,
                        ),
                    )
                    "confirm" -> target.copy(suggestion = null, unread = false)
                    else -> target.copy(suggestion = null)
                }
                applyUpdatedItemLocked(cleanId, updated, noticeKind, bumpActionEpoch = true)
            }
            return
        }

        if (transport == null) {
            clearItemActionLocked(hubGen, cleanId, seq)
            return
        }

        val clientId = "sp-sug-${UUID.randomUUID()}"
        val payloadText = when (cleanAction) {
            "reject" -> null
            else -> cleanText
        }
        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val res = runCatching {
                    withContext(RequestManager(target.manager.orEmpty())) {
                        transport.suggestion(
                            itemId = target.hubId,
                            version = version,
                            action = cleanAction,
                            text = payloadText,
                            clientId = clientId,
                        )
                    }
                }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || itemActionSeqs[cleanId] != seq) {
                        return@launch
                    }
                    itemActionJobs.remove(cleanId)
                    itemActionSeqs.remove(cleanId)
                    res.onSuccess { body ->
                        shouldRefresh = true
                        val parsed = SpatialParityCodecs.parseSingleInboxItem(body, fallbackManager = target.manager)
                        val updated = if (parsed != null && parsed.id == cleanId) {
                            parsed.copy(
                                folder = parsed.folder ?: target.folder,
                                folderBy = parsed.folderBy ?: target.folderBy,
                                muteOptions = parsed.muteOptions.ifEmpty { target.muteOptions },
                            )
                        } else {
                            target.copy(suggestion = if (cleanAction == "instruct") target.suggestion else null)
                        }
                        applyUpdatedItemLocked(cleanId, updated, noticeKind, bumpActionEpoch = true)
                    }.onFailure { failure ->
                        if (failure is InboxSuggestionStale) {
                            shouldRefresh = true
                            val fresh = failure.item?.let {
                                SpatialParityCodecs.parseSingleInboxItem(it, fallbackManager = target.manager)
                            }
                            if (fresh != null && fresh.id == cleanId) {
                                applyUpdatedItemLocked(
                                    itemId = cleanId,
                                    updated = fresh.copy(
                                        folder = fresh.folder ?: target.folder,
                                        folderBy = fresh.folderBy ?: target.folderBy,
                                        muteOptions = fresh.muteOptions.ifEmpty { target.muteOptions },
                                    ),
                                    notice = SpatialInboxNoticeKind.SuggestionStale,
                                    bumpActionEpoch = false,
                                )
                            } else {
                                state.update { current ->
                                    current.copy(
                                        inboxWorkbench = current.inboxWorkbench.copy(
                                            actingItemIds = current.inboxWorkbench.actingItemIds - cleanId,
                                            feedback = SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.SuggestionStale),
                                        ),
                                    )
                                }
                            }
                        } else {
                            applyItemActionFailureLocked(cleanId, failure)
                        }
                    }
                }
                if (shouldRefresh) {
                    onInboxChanged(hubGen)
                }
            } finally {
                clearItemActionOnFinallyLocked(hubGen, connection, cleanId, seq)
            }
        }
        registerItemActionJobLocked(hubGen, connection, cleanId, seq, job)
    }

    // ---- 5. Bulk Triage & Undo (`POST /api/v1/inbox/bulk`) ----

    fun bulkActOnItems(itemIds: List<String>, action: InboxBulkAction, expectedHubGen: Long? = null) {
        if (itemIds.isEmpty() || action == InboxBulkAction.Reopen) return
        val hubGen: Long
        val seq: Long
        val selectedItems: List<InboxItemSummary>
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.inboxWorkbench.bulkRunning || bulkJob?.isActive == true) return
            val wanted = itemIds.toSet()
            selectedItems = state.value.hubParity.inboxItems.filter { item ->
                item.id in wanted &&
                    !item.done &&
                    item.id !in state.value.mutatingInboxIds &&
                    item.id !in state.value.inboxWorkbench.actingItemIds
            }
            if (selectedItems.isEmpty()) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            bulkJob?.cancel()
            seq = ++bulkSeq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        bulkRunning = true,
                        feedback = null,
                    ),
                )
            }
        }

        val noticeKind = if (action == InboxBulkAction.Dismiss) {
            SpatialInboxNoticeKind.BulkDismissed
        } else {
            SpatialInboxNoticeKind.BulkDone
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || bulkSeq != seq) return
                val changedAppIds = selectedItems.mapTo(HashSet()) { it.id }
                val undoTargets = selectedItems.map { InboxDoneTarget(id = it.hubId, version = null, manager = it.manager) }
                applyBulkMutationLocked(
                    changedAppIds = changedAppIds,
                    action = action,
                    noticeKind = noticeKind,
                    skippedCount = 0,
                    undoToken = SpatialInboxUndoToken(action = action, targets = undoTargets, appIds = changedAppIds),
                    refreshDemoFolders = true,
                )
            }
            return
        }

        if (transport == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && bulkSeq == seq) {
                    state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(bulkRunning = false)) }
                }
            }
            return
        }

        val grouped = LinkedHashMap<String?, MutableList<InboxItemSummary>>()
        for (item in selectedItems) {
            grouped.getOrPut(item.manager) { mutableListOf() }.add(item)
        }
        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val changedAppIds = HashSet<String>()
                val undoTargets = ArrayList<InboxDoneTarget>()
                val undoAppIdByTargetKey = LinkedHashMap<String, String>()
                var totalSkipped = 0
                var totalUnchanged = 0
                var succeededAny = false
                var firstFailure: Throwable? = null
                for ((mgr, groupItems) in grouped) {
                    val appIdByHubId = groupItems.associate { it.hubId to it.id }
                    val wireTargets = groupItems.map { InboxDoneTarget(id = it.hubId, version = it.version, manager = mgr) }
                    val res = runCatching {
                        withContext(RequestManager(mgr.orEmpty())) { transport.bulk(wireTargets, action) }
                    }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    res.onSuccess { body ->
                        succeededAny = true
                        val outcome = SpatialInboxModel.parseBulkOutcome(body)
                        totalSkipped += outcome.totalNotChanged
                        totalUnchanged += outcome.unchangedIds.size
                        for (hid in outcome.changedIds) {
                            val appId = appIdByHubId[hid] ?: SpatialParityCodecs.inboxAppId(hid, mgr)
                            if (changedAppIds.add(appId)) {
                                undoTargets += InboxDoneTarget(id = hid, version = null, manager = mgr)
                                undoAppIdByTargetKey[SpatialInboxModel.undoTargetKey(hid, mgr)] = appId
                            }
                        }
                    }.onFailure { failure ->
                        if (firstFailure == null) firstFailure = failure
                        totalSkipped += groupItems.size
                    }
                }
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || bulkSeq != seq) {
                        return@launch
                    }
                    bulkJob = null
                    if (!succeededAny && firstFailure != null) {
                        val failure = firstFailure
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    bulkRunning = false,
                                    feedback = SpatialInboxFeedback(
                                        noticeKind = if (unsupported) SpatialInboxNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialInboxModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    } else {
                        shouldRefresh = changedAppIds.isNotEmpty() || totalSkipped > 0 || totalUnchanged > 0
                        val token = if (undoTargets.isNotEmpty()) {
                            SpatialInboxUndoToken(
                                action = action,
                                targets = undoTargets,
                                appIds = changedAppIds.toSet(),
                                appIdByTargetKey = undoAppIdByTargetKey,
                            )
                        } else {
                            null
                        }
                        applyBulkMutationLocked(
                            changedAppIds = changedAppIds,
                            action = action,
                            noticeKind = noticeKind,
                            skippedCount = totalSkipped,
                            undoToken = token,
                        )
                    }
                }
                if (shouldRefresh) {
                    onInboxChanged(hubGen)
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && bulkSeq == seq) {
                        bulkJob = null
                        if (state.value.inboxWorkbench.bulkRunning) {
                            state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(bulkRunning = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && bulkSeq == seq) {
                if (job.isActive) bulkJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun undoLastBulk(expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val token: SpatialInboxUndoToken
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        val appIdLookup = LinkedHashMap<String, String>()
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.inboxWorkbench.bulkRunning || bulkJob?.isActive == true) return
            token = state.value.inboxWorkbench.pendingBulkUndo ?: return
            if (token.targets.isEmpty()) return
            for (item in state.value.hubParity.inboxItems) {
                appIdLookup[SpatialInboxModel.undoTargetKey(item.hubId, item.manager)] = item.id
            }
            for (item in state.value.inboxDoneHistory) {
                appIdLookup.putIfAbsent(SpatialInboxModel.undoTargetKey(item.hubId, item.manager), item.id)
            }
            appIdLookup.putAll(token.appIdByTargetKey)
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            bulkJob?.cancel()
            seq = ++bulkSeq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        bulkRunning = true,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || bulkSeq != seq) return
                applyBulkMutationLocked(
                    changedAppIds = token.appIds,
                    action = InboxBulkAction.Reopen,
                    noticeKind = SpatialInboxNoticeKind.BulkUndone,
                    skippedCount = 0,
                    undoToken = null,
                    refreshDemoFolders = true,
                )
            }
            return
        }

        if (transport == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && bulkSeq == seq) {
                    state.update {
                        it.copy(
                            inboxWorkbench = it.inboxWorkbench.copy(
                                bulkRunning = false,
                                pendingBulkUndo = token,
                            ),
                        )
                    }
                }
            }
            return
        }

        val grouped = LinkedHashMap<String?, MutableList<InboxDoneTarget>>()
        for (target in token.targets) {
            grouped.getOrPut(target.manager) { mutableListOf() }.add(target)
        }
        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val reopenedAppIds = HashSet<String>()
                val failedTargets = ArrayList<InboxDoneTarget>()
                val failedAppIds = HashSet<String>()
                val failedAppIdByTargetKey = LinkedHashMap<String, String>()
                var totalSkipped = 0
                var totalUnchanged = 0
                var succeededAny = false
                var firstFailure: Throwable? = null
                fun resolveLocalAppId(hubId: String, mgr: String?): String =
                    appIdLookup[SpatialInboxModel.undoTargetKey(hubId, mgr)] ?: SpatialParityCodecs.inboxAppId(hubId, mgr)
                for ((mgr, groupTargets) in grouped) {
                    val targetById = groupTargets.associateBy { it.id }
                    val res = runCatching {
                        withContext(RequestManager(mgr.orEmpty())) {
                            transport.bulk(groupTargets, InboxBulkAction.Reopen)
                        }
                    }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    res.onSuccess { body ->
                        succeededAny = true
                        val outcome = SpatialInboxModel.parseBulkOutcome(body)
                        totalSkipped += outcome.totalNotChanged
                        totalUnchanged += outcome.unchangedIds.size
                        for (hid in outcome.changedIds) {
                            reopenedAppIds += resolveLocalAppId(hid, mgr)
                        }
                        for (fid in outcome.failedIds) {
                            val appId = resolveLocalAppId(fid, mgr)
                            if (failedAppIds.add(appId)) {
                                failedTargets += targetById[fid] ?: InboxDoneTarget(id = fid, version = null, manager = mgr)
                                failedAppIdByTargetKey[SpatialInboxModel.undoTargetKey(fid, mgr)] = appId
                            }
                        }
                    }.onFailure { failure ->
                        if (firstFailure == null) firstFailure = failure
                        totalSkipped += groupTargets.size
                        for (target in groupTargets) {
                            val appId = resolveLocalAppId(target.id, mgr)
                            if (failedAppIds.add(appId)) {
                                failedTargets += target
                                failedAppIdByTargetKey[SpatialInboxModel.undoTargetKey(target.id, mgr)] = appId
                            }
                        }
                    }
                }
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || bulkSeq != seq) {
                        return@launch
                    }
                    bulkJob = null
                    if (!succeededAny && firstFailure != null) {
                        val failure = firstFailure
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    bulkRunning = false,
                                    pendingBulkUndo = token,
                                    feedback = SpatialInboxFeedback(
                                        noticeKind = if (unsupported) SpatialInboxNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialInboxModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    } else {
                        shouldRefresh = reopenedAppIds.isNotEmpty() || totalSkipped > 0 || totalUnchanged > 0
                        val remainingUndo = if (failedTargets.isNotEmpty()) {
                            SpatialInboxUndoToken(
                                action = token.action,
                                targets = failedTargets,
                                appIds = failedAppIds,
                                appIdByTargetKey = failedAppIdByTargetKey,
                            )
                        } else {
                            null
                        }
                        applyBulkMutationLocked(
                            changedAppIds = reopenedAppIds,
                            action = InboxBulkAction.Reopen,
                            noticeKind = SpatialInboxNoticeKind.BulkUndone,
                            skippedCount = totalSkipped,
                            undoToken = remainingUndo,
                        )
                    }
                }
                if (shouldRefresh) {
                    onInboxChanged(hubGen)
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && bulkSeq == seq) {
                        bulkJob = null
                        if (state.value.inboxWorkbench.bulkRunning) {
                            state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(bulkRunning = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && bulkSeq == seq) {
                if (job.isActive) bulkJob = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- 6. Mutes Management (`GET/POST/DELETE /api/v1/inbox/mutes`) ----

    fun loadMutes(force: Boolean = false, expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        val baselineManagers: List<String?>
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val wb = state.value.inboxWorkbench
            if (wb.mutesLoading || mutesJob?.isActive == true) return
            if (!force && !wb.mutesSupported) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            baselineManagers = activeManagersLocked()
            mutesJob?.cancel()
            seq = ++mutesSeq
            state.update {
                it.copy(inboxWorkbench = it.inboxWorkbench.copy(mutesLoading = true, mutesError = null))
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || mutesSeq != seq) return
                val list = ensureDemoMutesLocked().toList()
                state.update {
                    it.copy(
                        inboxWorkbench = it.inboxWorkbench.copy(
                            mutes = list,
                            mutesLoading = false,
                            mutesError = null,
                            mutesSupported = true,
                        ),
                    )
                }
            }
            return
        }

        if (transport == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && mutesSeq == seq) {
                    state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(mutesLoading = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val combined = ArrayList<SpatialInboxMuteEntry>()
                val seenKeys = HashSet<Pair<String?, String>>()
                var anySucceeded = false
                var firstFailure: Throwable? = null
                val resolved = resolveInboxManagers(transport, baselineManagers)
                for (mgr in resolved.managers) {
                    val res = runCatching {
                        withContext(RequestManager(mgr.orEmpty())) { transport.inboxMutes() }
                    }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    res.onSuccess { body ->
                        anySucceeded = true
                        for (entry in SpatialInboxModel.parseMutesResponse(body, manager = mgr)) {
                            if (seenKeys.add(entry.manager to entry.id)) {
                                combined += entry
                            }
                        }
                    }.onFailure { failure ->
                        if (firstFailure == null) firstFailure = failure
                    }
                }
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || mutesSeq != seq) {
                        return@launch
                    }
                    mutesJob = null
                    if (anySucceeded) {
                        val sorted = combined.sortedByDescending { it.createdAt.orEmpty() }
                        val rosterErr = resolved.discoveryError
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    mutes = sorted,
                                    mutesLoading = false,
                                    mutesError = rosterErr?.let {
                                        SpatialInboxModel.redactError(it, current.selectedLanguageTag)
                                    },
                                    mutesSupported = true,
                                ),
                            )
                        }
                    } else {
                        val failure = firstFailure ?: IllegalStateException("Mutes failed")
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    mutesLoading = false,
                                    mutesSupported = if (unsupported) false else current.inboxWorkbench.mutesSupported,
                                    mutesError = if (unsupported) null else SpatialInboxModel.redactError(failure, current.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && mutesSeq == seq) {
                        mutesJob = null
                        if (state.value.inboxWorkbench.mutesLoading) {
                            state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(mutesLoading = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && mutesSeq == seq) {
                if (job.isActive) mutesJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun muteItem(itemId: String, tag: String, expectedHubGen: Long? = null) {
        val cleanId = itemId.trim()
        val cleanTag = tag.trim()
        if (cleanId.isEmpty() || cleanTag.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val target: InboxItemSummary
        val option: SpatialInboxMuteOption?
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isItemBusyLocked(cleanId)) return
            target = findItemLocked(cleanId) ?: return
            option = target.muteOptions.firstOrNull { it.tag == cleanTag }
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            // Cancel stale mutes read so an older GET cannot drop the newly created mute.
            mutesJob?.cancel(); mutesJob = null; mutesSeq++
            itemActionJobs.remove(cleanId)?.cancel()
            seq = ++keyedOpSeq
            itemActionSeqs[cleanId] = seq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        mutesLoading = false,
                        actingItemIds = it.inboxWorkbench.actingItemIds + cleanId,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || itemActionSeqs[cleanId] != seq) return
                itemActionSeqs.remove(cleanId)
                val created = SpatialInboxMuteEntry(
                    id = "demo-mute-${demoMuteSeq++}",
                    source = target.source,
                    sourceName = target.source,
                    tag = cleanTag,
                    value = option?.value ?: target.sender.orEmpty().ifBlank { target.title },
                    name = option?.name ?: target.sender.orEmpty().ifBlank { target.title },
                    createdAt = nowProvider().toString(),
                    manager = target.manager,
                )
                val list = ensureDemoMutesLocked()
                list.add(0, created)
                val settledIds = SpatialInboxModel.mutedItemAppIds(state.value.hubParity.inboxItems, target, option)
                applyMutedItemLocked(cleanId, created, settledIds, refreshDemoFolders = true)
            }
            return
        }

        if (transport == null) {
            clearItemActionLocked(hubGen, cleanId, seq)
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val res = runCatching {
                    withContext(RequestManager(target.manager.orEmpty())) {
                        transport.muteInbox(target.hubId, cleanTag)
                    }
                }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || itemActionSeqs[cleanId] != seq) {
                        return@launch
                    }
                    itemActionJobs.remove(cleanId)
                    itemActionSeqs.remove(cleanId)
                    res.onSuccess { body ->
                        shouldRefresh = true
                        val created = (body["mute"] as? JsonObject)?.let {
                            SpatialInboxModel.parseSingleMute(it, manager = target.manager)
                        }
                        val settledIds = SpatialInboxModel.mutedItemAppIds(state.value.hubParity.inboxItems, target, option)
                        applyMutedItemLocked(cleanId, created, settledIds)
                    }.onFailure { failure ->
                        applyItemActionFailureLocked(cleanId, failure)
                    }
                }
                if (shouldRefresh) {
                    onInboxChanged(hubGen)
                }
            } finally {
                clearItemActionOnFinallyLocked(hubGen, connection, cleanId, seq)
            }
        }
        registerItemActionJobLocked(hubGen, connection, cleanId, seq, job)
    }

    fun unmute(muteId: String, manager: String? = null, expectedHubGen: Long? = null) {
        val cleanId = muteId.trim()
        if (cleanId.isEmpty()) return
        val cleanMgr = manager?.trim()?.takeIf(String::isNotEmpty)
        val opKey = "unmute:${cleanMgr.orEmpty()}:$cleanId"
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (opKey in state.value.inboxWorkbench.actingItemIds) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            // Cancel stale mutes read so an older GET cannot resurrect the removed mute.
            mutesJob?.cancel(); mutesJob = null; mutesSeq++
            itemActionJobs.remove(opKey)?.cancel()
            seq = ++keyedOpSeq
            itemActionSeqs[opKey] = seq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        mutesLoading = false,
                        actingItemIds = it.inboxWorkbench.actingItemIds + opKey,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || itemActionSeqs[opKey] != seq) return
                itemActionSeqs.remove(opKey)
                ensureDemoMutesLocked().removeAll { it.id == cleanId && it.manager == cleanMgr }
                state.update { current ->
                    current.copy(
                        inboxWorkbench = current.inboxWorkbench.copy(
                            actingItemIds = current.inboxWorkbench.actingItemIds - opKey,
                            mutes = current.inboxWorkbench.mutes.filterNot { it.id == cleanId && it.manager == cleanMgr },
                            feedback = SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.Unmuted),
                        ),
                    )
                }
            }
            return
        }

        if (transport == null) {
            clearItemActionLocked(hubGen, opKey, seq)
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val res = runCatching {
                    withContext(RequestManager(cleanMgr.orEmpty())) {
                        transport.unmuteInbox(cleanId)
                    }
                }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || itemActionSeqs[opKey] != seq) {
                        return@launch
                    }
                    itemActionJobs.remove(opKey)
                    itemActionSeqs.remove(opKey)
                    res.onSuccess {
                        shouldRefresh = true
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    actingItemIds = current.inboxWorkbench.actingItemIds - opKey,
                                    mutes = current.inboxWorkbench.mutes.filterNot { it.id == cleanId && it.manager == cleanMgr },
                                    feedback = SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.Unmuted),
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        applyItemActionFailureLocked(opKey, failure)
                    }
                }
                if (shouldRefresh) {
                    onInboxChanged(hubGen)
                }
            } finally {
                clearItemActionOnFinallyLocked(hubGen, connection, opKey, seq)
            }
        }
        registerItemActionJobLocked(hubGen, connection, opKey, seq, job)
    }

    // ---- 7. Create Task & Personal To-do from Inbox (`from-inbox`, `inbox/todo`) ----

    fun createTaskFromItem(
        itemId: String,
        title: String,
        notes: String = "",
        markDone: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = itemId.trim()
        val cleanTitle = title.trim()
        val cleanNotes = notes.trim().takeIf(String::isNotEmpty)
        if (cleanId.isEmpty() || cleanTitle.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val target: InboxItemSummary
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val actions: InboxActionsTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isItemBusyLocked(cleanId)) return
            target = findItemLocked(cleanId) ?: return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            actions = if (isDemo) null else activeActionsLocked(hubGen)
            itemActionJobs.remove(cleanId)?.cancel()
            seq = ++keyedOpSeq
            itemActionSeqs[cleanId] = seq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        actingItemIds = it.inboxWorkbench.actingItemIds + cleanId,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || itemActionSeqs[cleanId] != seq) return
                itemActionSeqs.remove(cleanId)
                val nowIso = nowProvider().toString()
                val newTodo = persona.core.contracts.Todo(
                    id = "demo-todo-inbox-${demoTaskSeq++}",
                    title = cleanTitle,
                    notes = cleanNotes.orEmpty(),
                    createdAt = nowIso,
                    updatedAt = nowIso,
                )
                state.update { current ->
                    val nextInbox = if (markDone) {
                        current.hubParity.inboxItems.map { item ->
                            if (item.id == cleanId) item.copy(done = true, unread = false, linkedStatusLine = cleanTitle)
                            else item
                        }
                    } else {
                        current.hubParity.inboxItems.map { item ->
                            if (item.id == cleanId) item.copy(linkedStatusLine = cleanTitle) else item
                        }
                    }
                    current.copy(
                        hubParity = current.hubParity.copy(
                            inboxItems = nextInbox,
                            todos = listOf(newTodo) + current.hubParity.todos,
                        ),
                        inboxWorkbench = current.inboxWorkbench.copy(
                            actingItemIds = current.inboxWorkbench.actingItemIds - cleanId,
                            actionEpoch = current.inboxWorkbench.actionEpoch + 1L,
                            feedback = SpatialInboxFeedback(
                                noticeKind = SpatialInboxNoticeKind.TaskCreated,
                                detail = cleanTitle,
                            ),
                        ),
                    )
                }
            }
            return
        }

        if (actions == null) {
            clearItemActionLocked(hubGen, cleanId, seq)
            return
        }

        val request = InboxCreateTaskRequest(
            itemId = target.hubId,
            version = target.version,
            title = cleanTitle,
            notes = cleanNotes,
            markDone = markDone,
        )
        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val res = runCatching { actions.createTaskFromInbox(request, manager = target.manager) }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || itemActionSeqs[cleanId] != seq) {
                        return@launch
                    }
                    itemActionJobs.remove(cleanId)
                    itemActionSeqs.remove(cleanId)
                    res.onSuccess { created ->
                        shouldRefresh = true
                        val updated = if (markDone) {
                            target.copy(done = true, unread = false, linkedStatusLine = created.title)
                        } else {
                            target.copy(linkedStatusLine = created.title)
                        }
                        applyUpdatedItemLocked(
                            itemId = cleanId,
                            updated = updated,
                            notice = SpatialInboxNoticeKind.TaskCreated,
                            detail = created.title,
                            bumpActionEpoch = true,
                        )
                    }.onFailure { failure ->
                        applyItemActionFailureLocked(cleanId, failure)
                    }
                }
                if (shouldRefresh) {
                    onInboxAndTodosChanged(hubGen)
                }
            } finally {
                clearItemActionOnFinallyLocked(hubGen, connection, cleanId, seq)
            }
        }
        registerItemActionJobLocked(hubGen, connection, cleanId, seq, job)
    }

    fun loadPersonalTodoSections(
        manager: String? = null,
        force: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val cleanMgr = manager?.trim()?.takeIf {
            it.isNotEmpty() && it != persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER
        }
        val mgrKey = cleanMgr.orEmpty()
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val actions: InboxActionsTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val wb = state.value.inboxWorkbench
            if (!force && (mgrKey in wb.personalTodoSectionsLoadedManagers || sectionsJobs[mgrKey]?.isActive == true)) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            actions = if (isDemo) null else activeActionsLocked(hubGen)
            if (force) {
                sectionsJobs.remove(mgrKey)?.cancel()
            }
            seq = (sectionsSeqs[mgrKey] ?: 0L) + 1L
            sectionsSeqs[mgrKey] = seq
            if (mgrKey in wb.personalTodoSectionsErrorsByManager) {
                state.update { cur ->
                    cur.copy(
                        inboxWorkbench = cur.inboxWorkbench.copy(
                            personalTodoSectionsErrorsByManager = cur.inboxWorkbench.personalTodoSectionsErrorsByManager - mgrKey,
                        ),
                    )
                }
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || sectionsSeqs[mgrKey] != seq) return
                val demoSections = SpatialInboxModel.demoPersonalTodoSections
                state.update {
                    val prev = it.inboxWorkbench
                    it.copy(
                        inboxWorkbench = prev.copy(
                            personalTodoSections = if (mgrKey.isEmpty()) demoSections else prev.personalTodoSections,
                            personalTodoSectionsLoaded = if (mgrKey.isEmpty()) true else prev.personalTodoSectionsLoaded,
                            personalTodoSectionsByManager = prev.personalTodoSectionsByManager + (mgrKey to demoSections),
                            personalTodoSectionsLoadedManagers = prev.personalTodoSectionsLoadedManagers + mgrKey,
                            personalTodoSectionsErrorsByManager = prev.personalTodoSectionsErrorsByManager - mgrKey,
                        ),
                    )
                }
            }
            return
        }

        if (actions == null) return

        val job = scope.launch(Dispatchers.IO) {
            try {
                val res = runCatching { actions.listPersonalTodoSections(manager = cleanMgr) }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || sectionsSeqs[mgrKey] != seq) {
                        return@launch
                    }
                    sectionsJobs.remove(mgrKey)
                    res.onSuccess { raw ->
                        val sections = raw.map(String::trim).filter(String::isNotEmpty).distinct()
                        state.update {
                            val prev = it.inboxWorkbench
                            it.copy(
                                inboxWorkbench = prev.copy(
                                    personalTodoSections = if (mgrKey.isEmpty()) sections else prev.personalTodoSections,
                                    personalTodoSectionsLoaded = if (mgrKey.isEmpty()) true else prev.personalTodoSectionsLoaded,
                                    personalTodoSectionsByManager = prev.personalTodoSectionsByManager + (mgrKey to sections),
                                    personalTodoSectionsLoadedManagers = prev.personalTodoSectionsLoadedManagers + mgrKey,
                                    personalTodoSectionsErrorsByManager = prev.personalTodoSectionsErrorsByManager - mgrKey,
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        if (isRouteUnsupported(failure)) {
                            state.update {
                                val prev = it.inboxWorkbench
                                it.copy(
                                    inboxWorkbench = prev.copy(
                                        personalTodoSections = if (mgrKey.isEmpty()) emptyList() else prev.personalTodoSections,
                                        personalTodoSectionsLoaded = if (mgrKey.isEmpty()) true else prev.personalTodoSectionsLoaded,
                                        personalTodoSectionsByManager = prev.personalTodoSectionsByManager + (mgrKey to emptyList()),
                                        personalTodoSectionsLoadedManagers = prev.personalTodoSectionsLoadedManagers + mgrKey,
                                        personalTodoSectionsErrorsByManager = prev.personalTodoSectionsErrorsByManager - mgrKey,
                                    ),
                                )
                            }
                        } else {
                            state.update { current ->
                                val prev = current.inboxWorkbench
                                val msg = SpatialInboxModel.redactError(failure, current.selectedLanguageTag)
                                current.copy(
                                    inboxWorkbench = prev.copy(
                                        personalTodoSectionsErrorsByManager = prev.personalTodoSectionsErrorsByManager + (mgrKey to msg),
                                    ),
                                )
                            }
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && sectionsSeqs[mgrKey] == seq) {
                        sectionsJobs.remove(mgrKey)
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && sectionsSeqs[mgrKey] == seq) {
                if (job.isActive) sectionsJobs[mgrKey] = job
            } else {
                job.cancel()
            }
        }
    }

    fun createPersonalTodoFromItem(
        itemId: String,
        title: String,
        dueDate: String? = null,
        section: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = itemId.trim()
        val cleanTitle = title.trim()
        val cleanDue = dueDate?.trim()?.takeIf(String::isNotEmpty)
        if (cleanDue != null && SpatialTodosModel.parseIsoDateStrict(cleanDue) == null) return
        val cleanSection = section?.trim()?.takeIf(String::isNotEmpty)
        if (cleanId.isEmpty() || cleanTitle.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val target: InboxItemSummary
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val actions: InboxActionsTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isItemBusyLocked(cleanId)) return
            target = findItemLocked(cleanId) ?: return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            actions = if (isDemo) null else activeActionsLocked(hubGen)
            itemActionJobs.remove(cleanId)?.cancel()
            seq = ++keyedOpSeq
            itemActionSeqs[cleanId] = seq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        actingItemIds = it.inboxWorkbench.actingItemIds + cleanId,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || itemActionSeqs[cleanId] != seq) return
                itemActionSeqs.remove(cleanId)
                state.update { current ->
                    current.copy(
                        inboxWorkbench = current.inboxWorkbench.copy(
                            actingItemIds = current.inboxWorkbench.actingItemIds - cleanId,
                            actionEpoch = current.inboxWorkbench.actionEpoch + 1L,
                            feedback = SpatialInboxFeedback(
                                noticeKind = SpatialInboxNoticeKind.PersonalTodoCreated,
                                detail = cleanTitle,
                            ),
                        ),
                    )
                }
            }
            return
        }

        if (actions == null) {
            clearItemActionLocked(hubGen, cleanId, seq)
            return
        }

        val request = InboxPersonalTodoRequest(
            itemId = target.hubId,
            version = target.version,
            title = cleanTitle,
            dueDate = cleanDue,
            section = cleanSection,
        )
        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val res = runCatching { actions.createPersonalTodoFromInbox(request, manager = target.manager) }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || itemActionSeqs[cleanId] != seq) {
                        return@launch
                    }
                    itemActionJobs.remove(cleanId)
                    itemActionSeqs.remove(cleanId)
                    res.onSuccess { created ->
                        shouldRefresh = created != null
                        val mgrKey = target.manager?.trim()
                            ?.takeIf { it.isNotEmpty() && it != persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER }
                            .orEmpty()
                        if (created != null) {
                            invalidatePersonalTodoSectionsLocked(mgrKey)
                        }
                        state.update { current ->
                            val prevWb = current.inboxWorkbench
                            current.copy(
                                inboxWorkbench = prevWb.copy(
                                    actingItemIds = prevWb.actingItemIds - cleanId,
                                    actionEpoch = prevWb.actionEpoch + 1L,
                                    personalTodoSectionsLoaded = if (created != null && mgrKey.isEmpty()) false else prevWb.personalTodoSectionsLoaded,
                                    personalTodoSectionsLoadedManagers = if (created != null) {
                                        prevWb.personalTodoSectionsLoadedManagers - mgrKey
                                    } else {
                                        prevWb.personalTodoSectionsLoadedManagers
                                    },
                                    personalTodoSectionsErrorsByManager = if (created != null) {
                                        prevWb.personalTodoSectionsErrorsByManager - mgrKey
                                    } else {
                                        prevWb.personalTodoSectionsErrorsByManager
                                    },
                                    feedback = if (created != null) {
                                        SpatialInboxFeedback(
                                            noticeKind = SpatialInboxNoticeKind.PersonalTodoCreated,
                                            detail = created.title,
                                        )
                                    } else {
                                        SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.PersonalTodoSkipped)
                                    },
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        applyItemActionFailureLocked(cleanId, failure)
                    }
                }
                if (shouldRefresh) {
                    onInboxAndTodosChanged(hubGen)
                }
            } finally {
                clearItemActionOnFinallyLocked(hubGen, connection, cleanId, seq)
            }
        }
        registerItemActionJobLocked(hubGen, connection, cleanId, seq, job)
    }

    // ---- 8. Hand Off to Assistant (`POST /api/v1/inbox/{id}/handoff`) ----

    fun handOffItem(itemId: String, text: String, expectedHubGen: Long? = null) {
        val cleanId = itemId.trim()
        val cleanText = text.trim()
        if (cleanId.isEmpty() || cleanText.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val target: InboxItemSummary
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isItemBusyLocked(cleanId)) return
            target = findItemLocked(cleanId) ?: return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            itemActionJobs.remove(cleanId)?.cancel()
            seq = ++keyedOpSeq
            itemActionSeqs[cleanId] = seq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        actingItemIds = it.inboxWorkbench.actingItemIds + cleanId,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || itemActionSeqs[cleanId] != seq) return
                itemActionSeqs.remove(cleanId)
                val updated = target.copy(unread = false)
                applyUpdatedItemLocked(cleanId, updated, SpatialInboxNoticeKind.HandedOff, bumpActionEpoch = true)
            }
            return
        }

        if (transport == null) {
            clearItemActionLocked(hubGen, cleanId, seq)
            return
        }

        val clientId = "sp-ho-${UUID.randomUUID()}"
        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val res = runCatching {
                    withContext(RequestManager(target.manager.orEmpty())) {
                        transport.handOff(target.hubId, cleanText, clientId)
                    }
                }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || itemActionSeqs[cleanId] != seq) {
                        return@launch
                    }
                    itemActionJobs.remove(cleanId)
                    itemActionSeqs.remove(cleanId)
                    res.onSuccess { body ->
                        shouldRefresh = true
                        val parsed = SpatialParityCodecs.parseSingleInboxItem(body, fallbackManager = target.manager)
                        val updated = if (parsed != null && parsed.id == cleanId) {
                            parsed.copy(
                                folder = parsed.folder ?: target.folder,
                                folderBy = parsed.folderBy ?: target.folderBy,
                                suggestion = parsed.suggestion ?: target.suggestion,
                                muteOptions = parsed.muteOptions.ifEmpty { target.muteOptions },
                            )
                        } else {
                            target
                        }
                        applyUpdatedItemLocked(cleanId, updated, SpatialInboxNoticeKind.HandedOff, bumpActionEpoch = true)
                    }.onFailure { failure ->
                        applyItemActionFailureLocked(cleanId, failure)
                    }
                }
                if (shouldRefresh) {
                    onInboxChanged(hubGen)
                }
            } finally {
                clearItemActionOnFinallyLocked(hubGen, connection, cleanId, seq)
            }
        }
        registerItemActionJobLocked(hubGen, connection, cleanId, seq, job)
    }

    // ---- Internal Atomic State Helpers (caller MUST hold hubStorageLock) ----

    private fun applyUpdatedItemLocked(
        itemId: String,
        updated: InboxItemSummary,
        notice: SpatialInboxNoticeKind,
        detail: String? = null,
        bumpActionEpoch: Boolean = false,
        refreshDemoFolders: Boolean = false,
    ) {
        state.update { current ->
            val nextMain = current.hubParity.inboxItems.map { if (it.id == itemId) updated else it }
            val nextHistory = current.inboxDoneHistory.map { if (it.id == itemId) updated else it }
            val nextFolders = if (refreshDemoFolders) {
                SpatialInboxModel.mergedFolders(emptyList(), nextMain)
            } else {
                current.inboxWorkbench.folders
            }
            current.copy(
                hubParity = current.hubParity.copy(inboxItems = nextMain),
                inboxDoneHistory = nextHistory,
                inboxWorkbench = current.inboxWorkbench.copy(
                    actingItemIds = current.inboxWorkbench.actingItemIds - itemId,
                    folders = nextFolders,
                    actionEpoch = if (bumpActionEpoch) current.inboxWorkbench.actionEpoch + 1L else current.inboxWorkbench.actionEpoch,
                    feedback = SpatialInboxFeedback(noticeKind = notice, detail = detail),
                ),
            )
        }
    }

    private fun applyBulkMutationLocked(
        changedAppIds: Set<String>,
        action: InboxBulkAction,
        noticeKind: SpatialInboxNoticeKind,
        skippedCount: Int,
        undoToken: SpatialInboxUndoToken?,
        refreshDemoFolders: Boolean = false,
    ) {
        val markDone = action != InboxBulkAction.Reopen
        state.update { current ->
            val nextMain: List<InboxItemSummary>
            val nextHistory: List<InboxItemSummary>
            if (markDone) {
                nextMain = current.hubParity.inboxItems.map { item ->
                    if (item.id in changedAppIds) {
                        item.copy(
                            done = true,
                            unread = false,
                            doneBy = if (action == InboxBulkAction.Dismiss) "dismissed" else item.doneBy,
                        )
                    } else {
                        item
                    }
                }
                nextHistory = current.inboxDoneHistory
            } else {
                val historyRestored = current.inboxDoneHistory
                    .filter { it.id in changedAppIds }
                    .map { it.copy(done = false, doneBy = null) }
                val mainIds = current.hubParity.inboxItems.mapTo(HashSet()) { it.id }
                val updatedMain = current.hubParity.inboxItems.map { item ->
                    if (item.id in changedAppIds) item.copy(done = false, doneBy = null) else item
                }
                nextMain = historyRestored.filter { it.id !in mainIds } + updatedMain
                nextHistory = current.inboxDoneHistory.filterNot { it.id in changedAppIds }
            }
            val nextFolders = if (refreshDemoFolders) {
                SpatialInboxModel.mergedFolders(emptyList(), nextMain)
            } else {
                current.inboxWorkbench.folders
            }
            current.copy(
                hubParity = current.hubParity.copy(inboxItems = nextMain),
                inboxDoneHistory = nextHistory,
                inboxWorkbench = current.inboxWorkbench.copy(
                    bulkRunning = false,
                    pendingBulkUndo = undoToken,
                    folders = nextFolders,
                    feedback = SpatialInboxFeedback(
                        noticeKind = noticeKind,
                        count = changedAppIds.size,
                        skippedCount = skippedCount,
                    ),
                ),
            )
        }
    }

    private fun applyMutedItemLocked(
        itemId: String,
        created: SpatialInboxMuteEntry?,
        settledAppIds: Set<String>,
        refreshDemoFolders: Boolean = false,
    ) {
        state.update { current ->
            val nextMain = current.hubParity.inboxItems.map { item ->
                if (item.id in settledAppIds) item.copy(done = true, unread = false, doneBy = "muted") else item
            }
            val nextMutes = if (created != null) {
                listOf(created) + current.inboxWorkbench.mutes.filterNot {
                    it.id == created.id && it.manager == created.manager
                }
            } else {
                current.inboxWorkbench.mutes
            }
            val nextFolders = if (refreshDemoFolders) {
                SpatialInboxModel.mergedFolders(emptyList(), nextMain)
            } else {
                current.inboxWorkbench.folders
            }
            current.copy(
                hubParity = current.hubParity.copy(inboxItems = nextMain),
                inboxWorkbench = current.inboxWorkbench.copy(
                    actingItemIds = current.inboxWorkbench.actingItemIds - itemId,
                    mutes = nextMutes,
                    folders = nextFolders,
                    actionEpoch = current.inboxWorkbench.actionEpoch + 1L,
                    feedback = SpatialInboxFeedback(
                        noticeKind = SpatialInboxNoticeKind.Muted,
                        count = settledAppIds.size,
                    ),
                ),
            )
        }
    }

    private fun applyDraftReadyLocked(itemId: String, text: String) {
        state.update { current ->
            val prev = current.inboxWorkbench.draftsByItemId[itemId] ?: SpatialInboxItemDraftState()
            current.copy(
                inboxWorkbench = current.inboxWorkbench.copy(
                    draftsByItemId = current.inboxWorkbench.draftsByItemId + (
                        itemId to prev.copy(
                            drafting = false,
                            generatedDraft = text,
                            draftEpoch = prev.draftEpoch + 1L,
                            error = null,
                        )
                        ),
                    feedback = SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.DraftReady),
                ),
            )
        }
    }

    private fun clearDraftLoadingLocked(itemId: String) {
        val prev = state.value.inboxWorkbench.draftsByItemId[itemId] ?: return
        if (!prev.drafting) return
        state.update { current ->
            val cur = current.inboxWorkbench.draftsByItemId[itemId] ?: return@update current
            current.copy(
                inboxWorkbench = current.inboxWorkbench.copy(
                    draftsByItemId = current.inboxWorkbench.draftsByItemId + (itemId to cur.copy(drafting = false)),
                ),
            )
        }
    }

    private fun applyItemActionFailureLocked(opKey: String, failure: Throwable) {
        val unsupported = isRouteUnsupported(failure)
        state.update { current ->
            current.copy(
                inboxWorkbench = current.inboxWorkbench.copy(
                    actingItemIds = current.inboxWorkbench.actingItemIds - opKey,
                    feedback = SpatialInboxFeedback(
                        noticeKind = if (unsupported) SpatialInboxNoticeKind.Unsupported else null,
                        detail = if (unsupported) null else SpatialInboxModel.redactError(failure, current.selectedLanguageTag),
                        isError = true,
                    ),
                ),
            )
        }
    }

    private fun clearItemActionLocked(hubGen: Long, opKey: String, seq: Long) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && itemActionSeqs[opKey] == seq) {
                itemActionSeqs.remove(opKey)
                state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(actingItemIds = it.inboxWorkbench.actingItemIds - opKey)) }
            }
        }
    }

    private fun clearItemActionOnFinallyLocked(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        opKey: String,
        seq: Long,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && itemActionSeqs[opKey] == seq) {
                itemActionJobs.remove(opKey)
                itemActionSeqs.remove(opKey)
                if (opKey in state.value.inboxWorkbench.actingItemIds) {
                    state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(actingItemIds = it.inboxWorkbench.actingItemIds - opKey)) }
                }
            }
        }
    }

    private fun registerItemActionJobLocked(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        opKey: String,
        seq: Long,
        job: Job,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && itemActionSeqs[opKey] == seq) {
                if (job.isActive) itemActionJobs[opKey] = job
            } else {
                job.cancel()
            }
        }
    }

    private fun isRouteUnsupported(err: Throwable): Boolean {
        if (err is UnsupportedOperationException) return true
        val hf = err as? HubFailure ?: return false
        return hf.status == 404 || hf.status == 405 || hf.status == 501
    }
}
