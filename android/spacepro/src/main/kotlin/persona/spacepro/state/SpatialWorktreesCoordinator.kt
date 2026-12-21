package persona.spacepro.state

import java.util.Locale
import java.util.UUID
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.Machine
import persona.core.contracts.api.AgentCreationService
import persona.core.contracts.api.AgentWorkspace
import persona.core.contracts.api.AgentWorkspaceCatalog
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.SparsePreset
import persona.core.contracts.api.WorktreeComposerOptions
import persona.core.contracts.api.WorktreeCreateOutcome
import persona.core.contracts.api.WorktreeCreateRequest
import persona.core.contracts.api.WorktreeCreated
import persona.core.contracts.api.WorktreeDeletion
import persona.core.contracts.api.WorktreeDeletionPreview
import persona.core.contracts.api.WorktreeDeletionResult
import persona.core.contracts.api.WorktreeManagement
import persona.core.contracts.api.WorktreePrepare
import persona.core.contracts.api.WorktreeSource
import persona.core.contracts.api.hubCodedFailure
import persona.core.demo.DemoHub
import persona.core.domain.ShareRedact
import persona.core.domain.engines.HostAbilities
import persona.core.hub.HttpAgentCreationService
import persona.core.hub.OkHttpHubConnection

/** Why a worktree action is unavailable or protected from deletion. */
enum class SpatialWorktreeBlockReason {
    Unavailable,
    CheckingAccess,
    ReadOnly,
    ProtectedMain,
    HasChildren,
}

/** Git ref-format validation error kinds (`git check-ref-format --branch`). */
enum class SpatialWorktreeBranchProblem {
    Required,
    LeadingDash,
    InvalidChars,
    InvalidPattern,
    InvalidEdges,
    InvalidPart,
}

/** Validation outcome for building a `worktree/create` request from a draft. */
sealed interface SpatialWorktreeBuildResult {
    data class Ready(val request: WorktreeCreateRequest) : SpatialWorktreeBuildResult
    data class BranchInvalid(val problem: SpatialWorktreeBranchProblem) : SpatialWorktreeBuildResult
    data object PathRequired : SpatialWorktreeBuildResult
    data object BaseRefMissing : SpatialWorktreeBuildResult
    data object Unsupported : SpatialWorktreeBuildResult
}

/** Resolved permissions and protection state for a single Orca worktree. */
data class SpatialWorktreeGate(
    val workspace: AgentWorkspace?,
    val machine: Machine?,
    val blockReason: SpatialWorktreeBlockReason?,
    val hasChildren: Boolean,
    val canCreate: Boolean,
    val canRename: Boolean,
    val canDelete: Boolean,
    val canReconcile: Boolean,
    val deleteProtection: SpatialWorktreeBlockReason?,
)

/**
 * Pure Kotlin worktree gating, validation, path-suggestion, deletion-preview verification,
 * error redaction, and Demo fixtures for Wave 31 Native Worktree Manager.
 */
object SpatialWorktreeModel {
    const val ORCA_KIND = "orca"
    private const val MAX_ERROR_LEN = 320

    fun workspaceLabel(row: AgentWorkspace): String =
        row.title.trim().ifEmpty {
            row.branch?.trim()?.takeIf(String::isNotEmpty)
                ?: row.cwd.trimEnd('/', '\\').substringAfterLast('/').substringAfterLast('\\')
                    .ifBlank { row.sourceId.ifBlank { row.id } }
        }

    fun targetOf(row: AgentWorkspace): SpatialWorktreeTarget = SpatialWorktreeTarget(
        machineId = row.machineId,
        workspaceId = row.sourceId,
        kind = row.source,
        cwd = row.cwd,
        label = workspaceLabel(row),
    )

    fun hostsOf(machine: Machine): List<String> = machine.engineHosts ?: when (machine.engine) {
        "herdr-both" -> listOf("herdr", "herdr-core")
        "" -> listOf("herdr")
        else -> listOf(machine.engine)
    }

    fun orcaUsable(machine: Machine): Boolean =
        ORCA_KIND in hostsOf(machine) && machine.engines.none { it.id == ORCA_KIND && !it.available }

    fun resolveGate(
        target: SpatialWorktreeTarget,
        rows: List<AgentWorkspace>,
        machines: List<Machine>,
        access: SpatialWorktreeAccess,
        abilities: HostAbilities = HostAbilities.fallback(ORCA_KIND),
        demoMode: Boolean = false,
    ): SpatialWorktreeGate {
        if (target.kind != ORCA_KIND) {
            return SpatialWorktreeGate(
                workspace = rows.singleOrNull { it.machineId == target.machineId && it.source == target.kind && it.sourceId == target.workspaceId },
                machine = machines.singleOrNull { it.id == target.machineId },
                blockReason = SpatialWorktreeBlockReason.Unavailable,
                hasChildren = false,
                canCreate = false,
                canRename = false,
                canDelete = false,
                canReconcile = false,
                deleteProtection = null,
            )
        }
        val local = rows.filter { it.machineId == target.machineId && it.source == ORCA_KIND }
        val matches = local.filter { it.sourceId == target.workspaceId }
        val workspace = matches.singleOrNull()?.takeIf { it.cwd == target.cwd }
        val machine = machines.singleOrNull { it.id == target.machineId }
        val engineReady = machine != null && machine.online && (demoMode || orcaUsable(machine))
        val available = workspace != null && engineReady && workspace.online != false && workspace.available != false
        val writable = access == SpatialWorktreeAccess.Full
        val blockReason = when {
            !available -> SpatialWorktreeBlockReason.Unavailable
            access == SpatialWorktreeAccess.Checking -> SpatialWorktreeBlockReason.CheckingAccess
            !writable -> SpatialWorktreeBlockReason.ReadOnly
            else -> null
        }
        val hasChildren = workspace != null && local.any {
            it.parentSourceId == workspace.sourceId && it.sourceId != workspace.sourceId
        }
        val protection = when {
            hasChildren -> SpatialWorktreeBlockReason.HasChildren
            workspace?.isMain == true -> SpatialWorktreeBlockReason.ProtectedMain
            else -> null
        }
        return SpatialWorktreeGate(
            workspace = workspace,
            machine = machine,
            blockReason = blockReason,
            hasChildren = hasChildren,
            canCreate = blockReason == null,
            canRename = blockReason == null && abilities.rename,
            canDelete = blockReason == null && protection == null,
            canReconcile = writable && engineReady && (matches.isEmpty() || available),
            deleteProtection = protection,
        )
    }

    /** Matches `git check-ref-format --branch` rules used by Orca & Persona server. */
    fun branchProblem(raw: String): SpatialWorktreeBranchProblem? {
        val b = raw.trim()
        return when {
            b.isEmpty() -> SpatialWorktreeBranchProblem.Required
            b.startsWith("-") -> SpatialWorktreeBranchProblem.LeadingDash
            b == "@" || b.any { it.isWhitespace() || it in "~^:?*[\\" || it.code < 0x20 || it.code == 0x7f } ->
                SpatialWorktreeBranchProblem.InvalidChars
            ".." in b || "@{" in b || "//" in b -> SpatialWorktreeBranchProblem.InvalidPattern
            b.startsWith("/") || b.endsWith("/") || b.endsWith(".") || b.endsWith(".lock") ->
                SpatialWorktreeBranchProblem.InvalidEdges
            b.split('/').any { it.startsWith(".") || it.endsWith(".lock") } ->
                SpatialWorktreeBranchProblem.InvalidPart
            else -> null
        }
    }

    /**
     * Slugifies a branch name into a clean checkout folder leaf matching node `WorktreeSlug`
     * (`server/internal/herdr/worktrees.go`) and web (`web/src/lib/worktree.ts`): every run of
     * non-ASCII-alphanumeric characters collapses to one `-`, trimmed at both ends, preserving
     * full slug uniqueness without arbitrary truncation.
     */
    fun slugifyBranch(branch: String): String = branch.trim()
        .lowercase(java.util.Locale.ROOT)
        .replace(NON_ASCII_ALNUM_REGEX, "-")
        .trim('-')

    private val NON_ASCII_ALNUM_REGEX = Regex("[^a-z0-9]+")

    /**
     * Returns dispatched deletion sessions for [machineId] whose worktree row has already vanished
     * from [workspaces] before confirmation completed, keeping the reconcile/dismiss surface reachable.
     */
    fun orphanedDispatchedDeletes(
        machineId: String,
        workspaces: List<AgentWorkspace>,
        mutations: Map<String, SpatialWorktreeMutationSession>,
    ): List<SpatialWorktreeMutationSession> {
        if (mutations.isEmpty()) return emptyList()
        val liveKeys = workspaces.mapTo(HashSet(workspaces.size)) { targetOf(it).key }
        return mutations.values
            .filter {
                it.target.machineId == machineId &&
                    it.dispatched &&
                    it.phase != SpatialWorktreeMutationPhase.Removed &&
                    it.target.key !in liveKeys
            }
            .sortedBy { it.target.label.lowercase(java.util.Locale.ROOT) }
    }

    fun suggestedPath(base: String, branch: String): String {
        val slug = slugifyBranch(branch)
        if (base.isBlank() || slug.isEmpty()) return ""
        val sep = if ('\\' in base && '/' !in base) "\\" else "/"
        return base.trimEnd('/', '\\') + sep + slug
    }

    fun buildCreateRequest(
        target: SpatialWorktreeTarget,
        draft: SpatialWorktreeDraft,
        prepare: WorktreePrepare,
    ): SpatialWorktreeBuildResult {
        val composer = prepare.composer?.takeIf { !draft.basicMode }
        if (composer != null) {
            val branch = draft.branch.trim()
            if (!composer.has("create")) return SpatialWorktreeBuildResult.Unsupported
            if (branch.isNotEmpty() && !composer.has("branch_override")) return SpatialWorktreeBuildResult.Unsupported
            if (draft.source != null && !composer.has("source.github")) return SpatialWorktreeBuildResult.Unsupported
            if (draft.presetId.isNotEmpty() &&
                (!composer.has("sparse_presets") || composer.presets.none { it.id == draft.presetId })
            ) {
                return SpatialWorktreeBuildResult.Unsupported
            }
            if (draft.baseRef.isNotEmpty() && draft.baseRef != composer.baseRef && draft.baseRef !in composer.refs) {
                return SpatialWorktreeBuildResult.BaseRefMissing
            }
            if (branch.isNotEmpty()) {
                branchProblem(branch)?.let { return SpatialWorktreeBuildResult.BranchInvalid(it) }
            }
            return SpatialWorktreeBuildResult.Ready(
                WorktreeCreateRequest(
                    workspaceId = target.workspaceId,
                    kind = target.kind,
                    composer = true,
                    name = draft.name.trim().ifEmpty { null },
                    branchOverride = branch.ifEmpty { null },
                    baseRef = draft.baseRef.ifEmpty { composer.baseRef }.ifEmpty { null },
                    note = draft.note.trim().ifEmpty { null },
                    sparsePresetId = draft.presetId.ifEmpty { null },
                    sourceId = draft.source?.sourceId,
                    sourceUrl = draft.source?.url?.takeIf(String::isNotBlank),
                ),
            )
        }
        // Basic form must never silently downgrade advanced composer fields.
        if (draft.hasAdvancedComposerFields) return SpatialWorktreeBuildResult.Unsupported
        if (draft.automaticName && !prepare.automaticName) return SpatialWorktreeBuildResult.Unsupported
        val resolvedPath = (if (draft.pathEdited) draft.path else suggestedPath(prepare.path, draft.branch)).trim()
        if (!draft.automaticName) {
            branchProblem(draft.branch)?.let { return SpatialWorktreeBuildResult.BranchInvalid(it) }
            if (resolvedPath.isEmpty()) return SpatialWorktreeBuildResult.PathRequired
        }
        return SpatialWorktreeBuildResult.Ready(
            WorktreeCreateRequest(
                workspaceId = target.workspaceId,
                kind = target.kind,
                composer = false,
                autoName = draft.automaticName,
                branch = draft.branch.trim().takeUnless { draft.automaticName },
                path = resolvedPath.takeUnless { draft.automaticName },
            ),
        )
    }

    /** Verifies a deletion preview matches the exact target worktree and carries a complete token. */
    fun previewMatchesTarget(target: SpatialWorktreeTarget, preview: WorktreeDeletionPreview): Boolean =
        preview.workspaceId == target.workspaceId &&
            preview.kind == target.kind &&
            preview.hostId == "local" &&
            preview.instanceId.isNotBlank() &&
            !preview.closeOnly &&
            preview.previewToken.isNotBlank() &&
            preview.path == target.cwd &&
            preview.branch != null &&
            preview.folder != null &&
            (preview.dirty ?: -1) >= 0

    fun isOutdatedFailure(failure: HubCodedFailure?): Boolean {
        if (failure == null) return false
        return failure.status == 404 || failure.status == 405 || failure.status == 501 || failure.code == "unknown_method"
    }

    fun redactText(raw: String): String {
        val cleaned = ShareRedact.stripHubCredentialsInText(raw).trim()
        if (cleaned.length <= MAX_ERROR_LEN) return cleaned
        var end = MAX_ERROR_LEN
        if (end > 0 && Character.isHighSurrogate(cleaned[end - 1])) end--
        return cleaned.substring(0, end).trimEnd() + "…"
    }

    fun redactErrorText(error: Throwable, languageTag: String): String =
        redactText(SpatialErrorFormatting.formatUserFacingError(error, languageTag))

    fun presetLabel(preset: SparsePreset): String =
        preset.name?.takeIf(String::isNotBlank) ?: preset.directories.joinToString(", ")

    // ---- Deterministic Demo fixtures ----

    fun demoWorkspaces(machineId: String): List<AgentWorkspace> = listOf(
        AgentWorkspace(
            id = "$machineId:orca:ws-persona-main",
            machineId = machineId,
            source = ORCA_KIND,
            sourceId = "ws-persona-main",
            title = "persona",
            cwd = "/Users/demo/Projects/persona",
            branch = "main",
            projectId = "proj-persona",
            projectName = "persona",
            projectPath = "/Users/demo/Projects/persona",
            isMain = true,
            workspaceKind = "git",
            online = true,
            available = true,
        ),
        AgentWorkspace(
            id = "$machineId:orca:ws-persona-wave31",
            machineId = machineId,
            source = ORCA_KIND,
            sourceId = "ws-persona-wave31",
            title = "SpacePro Worktrees",
            cwd = "/Users/demo/Projects/worktrees/persona/feat-wave31",
            branch = "feat/spacepro-wave31",
            parentSourceId = "ws-persona-main",
            projectId = "proj-persona",
            projectName = "persona",
            projectPath = "/Users/demo/Projects/persona",
            isMain = false,
            workspaceKind = "git",
            online = true,
            available = true,
        ),
        AgentWorkspace(
            id = "$machineId:orca:ws-astro-blog",
            machineId = machineId,
            source = ORCA_KIND,
            sourceId = "ws-astro-blog",
            title = "astro-blog",
            cwd = "/Users/demo/Projects/astro-blog",
            branch = "feat/astro-content-v5",
            projectId = "proj-astro",
            projectName = "astro-blog",
            projectPath = "/Users/demo/Projects/astro-blog",
            isMain = true,
            workspaceKind = "git",
            online = true,
            available = true,
        ),
    )

    fun demoPrepare(target: SpatialWorktreeTarget, composer: Boolean): WorktreePrepare = WorktreePrepare(
        root = target.cwd,
        repoName = target.label,
        branch = "main",
        path = "/Users/demo/Projects/worktrees/${target.label.lowercase(Locale.ROOT)}",
        chooseParent = true,
        automaticName = true,
        composer = if (composer) {
            WorktreeComposerOptions(
                project = target.label,
                baseRef = "origin/main",
                refs = listOf("origin/main", "origin/release"),
                presets = listOf(
                    SparsePreset(id = "spacepro-only", name = "SpacePro UI", directories = listOf("android/spacepro")),
                    SparsePreset(id = "android-all", name = "Android", directories = listOf("android")),
                ),
                capabilities = listOf("create", "branch_override", "source.github", "sparse_presets"),
            )
        } else {
            null
        },
    )

    fun demoSources(query: String): List<WorktreeSource> {
        val all = listOf(
            WorktreeSource(
                type = "issue",
                number = 36059,
                title = "Native worktree manager in Machines workbench",
                url = "https://github.com/nwverse/persona/issues/36059",
            ),
            WorktreeSource(
                type = "pr",
                number = 428,
                title = "Astro content collections v5 migration",
                url = "https://github.com/nwverse/persona/pull/428",
                branchName = "feat/astro-content-v5",
                baseRefName = "main",
            ),
        )
        val q = query.trim()
        if (q.isEmpty()) return all
        return all.filter {
            it.title.contains(q, ignoreCase = true) ||
                it.number.toString().contains(q) ||
                it.branchName?.contains(q, ignoreCase = true) == true
        }
    }

    fun demoDeletionPreview(target: SpatialWorktreeTarget, workspace: AgentWorkspace?): WorktreeDeletionPreview =
        WorktreeDeletionPreview(
            workspaceId = target.workspaceId,
            kind = target.kind,
            hostId = "local",
            instanceId = "demo-orca-1",
            path = target.cwd,
            branch = workspace?.branch ?: "feat/spacepro-wave31",
            dirty = if (target.workspaceId.contains("wave31")) 2 else 0,
            folder = workspace?.workspaceKind == "folder",
            previewToken = "demo-preview-${target.workspaceId}",
            closeOnly = false,
        )
}

/**
 * Coordinates Wave 31 Native Worktree Manager inventory, access checks, idempotent worktree creation
 * (`operationId` + receipt replay), sparse presets, GitHub source search, rename, and previewed
 * deletion with `reconcile` safety — fenced by [hubStorageLock] and monotonic hub generations.
 */
internal class SpatialWorktreesCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val activeHubScopeLocked: () -> String?,
    private val activeTokenLocked: () -> String?,
    private val activeHubUrlLocked: () -> String?,
    private val creationServiceProvider: ((OkHttpHubConnection?) -> AgentCreationService?)? = null,
    private val newOperationId: () -> String = { UUID.randomUUID().toString() },
) {
    private val catalogJobs = mutableMapOf<String, Job>()
    private val catalogSeq = mutableMapOf<String, Long>()
    private val accessJobs = mutableMapOf<String, Job>()
    private val prepareJobs = mutableMapOf<String, Job>()
    private val prepareSeq = mutableMapOf<String, Long>()
    private val createJobs = mutableMapOf<String, Job>()
    private val searchJobs = mutableMapOf<String, Job>()
    private val searchSeq = mutableMapOf<String, Long>()
    private val presetJobs = mutableMapOf<String, Job>()
    private val mutationJobs = mutableMapOf<String, Job>()
    private var cachedCreationService: AgentCreationService? = null
    private var cachedCreationGen: Long = -1L
    private var demoWorktreeCounter = 1

    /** Cancels all in-flight worktree jobs on hub teardown; caller MUST hold [hubStorageLock]. */
    fun clearLocked() {
        catalogJobs.values.forEach { it.cancel() }
        catalogJobs.clear()
        catalogSeq.clear()
        accessJobs.values.forEach { it.cancel() }
        accessJobs.clear()
        prepareJobs.values.forEach { it.cancel() }
        prepareJobs.clear()
        prepareSeq.clear()
        createJobs.values.forEach { it.cancel() }
        createJobs.clear()
        searchJobs.values.forEach { it.cancel() }
        searchJobs.clear()
        searchSeq.clear()
        presetJobs.values.forEach { it.cancel() }
        presetJobs.clear()
        mutationJobs.values.forEach { it.cancel() }
        mutationJobs.clear()
        cachedCreationService = null
        cachedCreationGen = -1L
    }

    private fun activeCreationServiceLocked(hubGen: Long): AgentCreationService? {
        val conn = activeLiveConnectionLocked()
        creationServiceProvider?.let { return it(conn) }
        if (conn == null) return null
        if (cachedCreationService != null && cachedCreationGen == hubGen) return cachedCreationService
        val hubScope = activeHubScopeLocked()?.takeIf(String::isNotBlank) ?: return null
        val token = activeTokenLocked()?.takeIf(String::isNotBlank) ?: return null
        val baseUrl = (conn.route.value?.endpoint?.url ?: activeHubUrlLocked())?.takeIf(String::isNotBlank) ?: return null
        val created = HttpAgentCreationService(
            scope = hubScope,
            baseUrl = baseUrl,
            token = token,
            client = conn.http.client,
            isCurrent = { synchronized(hubStorageLock) { currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn } },
        )
        cachedCreationService = created
        cachedCreationGen = hubGen
        return created
    }

    fun dismissMachineFeedback(machineId: String, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            updateMachine(machineId) { it.copy(feedback = null, error = null) }
        }
    }

    fun refreshMachineWorktrees(machineId: String, expectedHubGen: Long? = null) {
        if (machineId.isBlank()) return
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val demo: DemoHub?
        val scope: CoroutineScope
        val service: AgentCreationService?
        val seq: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            scope = activeScopeLocked() ?: defaultScope
            service = if (demo != null && connection == null) null else activeCreationServiceLocked(hubGen)
            catalogJobs.remove(machineId)?.cancel()
            seq = (catalogSeq[machineId] ?: 0L) + 1L
            catalogSeq[machineId] = seq
            updateMachine(machineId) { it.copy(loading = true, error = null) }
        }

        if (demo != null && connection == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || catalogSeq[machineId] != seq) return
                updateMachine(machineId) { cur ->
                    cur.copy(
                        loading = false,
                        loaded = true,
                        complete = true,
                        failedSources = emptySet(),
                        workspaces = if (cur.loaded) cur.workspaces else SpatialWorktreeModel.demoWorkspaces(machineId),
                        access = SpatialWorktreeAccess.Full,
                        error = null,
                    )
                }
            }
            return
        }

        if (service == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || catalogSeq[machineId] != seq) return
                updateMachine(machineId) { it.copy(loading = false) }
            }
            return
        }

        // Kick off one-shot per-machine fullAccess probe alongside catalog load.
        ensureAccess(machineId, hubGen, connection, service, scope)

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching { service.workspaceCatalog(machineId) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                if (catalogSeq[machineId] != seq) return@launch
                catalogJobs.remove(machineId)
                result.onSuccess { catalog ->
                    applyCatalogLocked(machineId, catalog)
                }.onFailure { failure ->
                    val detail = SpatialWorktreeModel.redactErrorText(failure, state.value.selectedLanguageTag)
                    updateMachine(machineId) { cur ->
                        cur.copy(loading = false, error = detail)
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && catalogSeq[machineId] == seq) {
                if (job.isActive) catalogJobs[machineId] = job
            } else {
                job.cancel()
            }
        }
    }

    private fun applyCatalogLocked(machineId: String, catalog: AgentWorkspaceCatalog) {
        updateMachine(machineId) { cur ->
            val merged = if (catalog.complete) {
                catalog.workspaces
            } else {
                // Partial refresh updates returned rows without dropping missing rows from failed sources.
                val incomingByKey = catalog.workspaces.associateBy { "${it.source}:${it.sourceId}" }
                val retained = cur.workspaces.filterNot { "${it.source}:${it.sourceId}" in incomingByKey }
                retained + catalog.workspaces
            }
            cur.copy(
                loading = false,
                loaded = true,
                complete = catalog.complete && !catalog.unscopedFailure,
                failedSources = catalog.failedSources,
                workspaces = merged,
                error = null,
            )
        }
        if (catalog.complete) {
            val liveKeys = catalog.workspaces.mapTo(HashSet(catalog.workspaces.size)) {
                SpatialWorktreeModel.targetOf(it).key
            }
            state.update { ui ->
                val pruned = ui.worktrees.mutationByTargetKey.filterValues { session ->
                    !(session.target.machineId == machineId &&
                        session.phase == SpatialWorktreeMutationPhase.Removed &&
                        session.target.key !in liveKeys)
                }
                if (pruned.size == ui.worktrees.mutationByTargetKey.size) {
                    ui
                } else {
                    ui.copy(worktrees = ui.worktrees.copy(mutationByTargetKey = pruned))
                }
            }
        }
    }

    private fun ensureAccess(
        machineId: String,
        hubGen: Long,
        connection: OkHttpHubConnection?,
        service: AgentCreationService,
        scope: CoroutineScope,
    ) {
        val worktreesApi = service.worktrees
        synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return
            val machineState = state.value.worktrees.machine(machineId)
            if (worktreesApi == null) {
                updateMachine(machineId) {
                    it.copy(access = SpatialWorktreeAccess.ReadOnly, accessProbeFailed = false)
                }
                return
            }
            // Production HttpWorktreeManagement.fullAccess collapses transport failures to false,
            // so re-probe on explicit refresh whenever access is not yet Full.
            val shouldProbe = machineState.access != SpatialWorktreeAccess.Full || machineState.accessProbeFailed
            if (!shouldProbe || accessJobs[machineId]?.isActive == true) return
        }
        val job = scope.launch(Dispatchers.IO) {
            var probeFailed = false
            val full = try {
                worktreesApi?.fullAccess(machineId) == true
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Exception) {
                probeFailed = true
                false
            }
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                accessJobs.remove(machineId)
                updateMachine(machineId) {
                    it.copy(
                        access = if (full) SpatialWorktreeAccess.Full else SpatialWorktreeAccess.ReadOnly,
                        accessProbeFailed = probeFailed,
                    )
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                if (job.isActive) accessJobs[machineId] = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Worktree creation (composer + basic fallback + receipt idempotency) ----

    fun openCreateWorktree(target: SpatialWorktreeTarget, expectedHubGen: Long? = null) {
        val shouldPrepare: Boolean
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val existing = state.value.worktrees.createBySourceKey[target.key]
            val session = existing ?: SpatialWorktreeCreateSession(target = target)
            shouldPrepare = existing == null || existing.phase == SpatialWorktreeCreatePhase.PrepareFailed
            state.update { ui ->
                ui.copy(
                    worktrees = ui.worktrees.copy(
                        createBySourceKey = ui.worktrees.createBySourceKey + (target.key to session),
                        activeCreateSourceKey = target.key,
                        activeRenameTargetKey = null,
                        activeDeleteTargetKey = null,
                    ),
                )
            }
        }
        if (shouldPrepare) {
            prepareCreateWorktree(target.key, force = false, expectedHubGen = expectedHubGen)
        }
    }

    fun closeCreateWorktree(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { ui ->
                ui.copy(worktrees = ui.worktrees.copy(activeCreateSourceKey = null))
            }
        }
    }

    fun updateCreateDraft(
        sourceKey: String,
        expectedHubGen: Long? = null,
        transform: (SpatialWorktreeDraft, WorktreePrepare?) -> SpatialWorktreeDraft,
    ) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val session = state.value.worktrees.createBySourceKey[sourceKey] ?: return
            if (session.locked) return
            val nextDraft = transform(session.draft, session.prepare)
            updateCreateSession(sourceKey) { it.copy(draft = nextDraft, errorKind = null, error = null) }
        }
    }

    fun switchToBasicCreate(sourceKey: String, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val session = state.value.worktrees.createBySourceKey[sourceKey] ?: return
            if (session.locked) return
            updateCreateSession(sourceKey) {
                it.copy(
                    draft = it.draft.copy(
                        basicMode = true,
                        name = "",
                        note = "",
                        baseRef = "",
                        presetId = "",
                        source = null,
                    ),
                    errorKind = null,
                    error = null,
                )
            }
        }
        prepareCreateWorktree(sourceKey, force = true, expectedHubGen = expectedHubGen)
    }

    fun resetCreatedWorktree(sourceKey: String, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val session = state.value.worktrees.createBySourceKey[sourceKey] ?: return
            if (session.phase != SpatialWorktreeCreatePhase.Created) return
            updateCreateSession(sourceKey) {
                it.copy(
                    phase = if (it.prepare != null) SpatialWorktreeCreatePhase.Ready else SpatialWorktreeCreatePhase.Preparing,
                    draft = SpatialWorktreeDraft(basicMode = it.draft.basicMode),
                    operationId = null,
                    lockedRequest = null,
                    created = null,
                    errorKind = null,
                    error = null,
                )
            }
        }
    }

    fun prepareCreateWorktree(sourceKey: String, force: Boolean = true, expectedHubGen: Long? = null) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val demo: DemoHub?
        val scope: CoroutineScope
        val api: WorktreeManagement?
        val target: SpatialWorktreeTarget
        val basicMode: Boolean
        val seq: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val session = state.value.worktrees.createBySourceKey[sourceKey] ?: return
            if (!force && session.prepare != null && session.phase == SpatialWorktreeCreatePhase.Ready) return
            if (session.locked) return
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (demo != null && connection == null) null else activeCreationServiceLocked(hubGen)?.worktrees
            target = session.target
            basicMode = session.draft.basicMode
            prepareJobs.remove(sourceKey)?.cancel()
            seq = (prepareSeq[sourceKey] ?: 0L) + 1L
            prepareSeq[sourceKey] = seq
            updateCreateSession(sourceKey) {
                it.copy(
                    phase = SpatialWorktreeCreatePhase.Preparing,
                    prepareError = null,
                    prepareOutdated = false,
                    basicFallbackAvailable = false,
                )
            }
        }

        if (demo != null && connection == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || prepareSeq[sourceKey] != seq) return
                val prepared = SpatialWorktreeModel.demoPrepare(target, composer = !basicMode)
                updateCreateSession(sourceKey) {
                    it.copy(
                        phase = SpatialWorktreeCreatePhase.Ready,
                        prepare = prepared,
                        prepareError = null,
                        draft = if (it.draft.baseRef.isEmpty() && prepared.composer != null) {
                            it.draft.copy(baseRef = prepared.composer!!.baseRef)
                        } else {
                            it.draft
                        },
                    )
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || prepareSeq[sourceKey] != seq) return
                updateCreateSession(sourceKey) {
                    it.copy(
                        phase = SpatialWorktreeCreatePhase.PrepareFailed,
                        prepareOutdated = true,
                    )
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                api.prepareWorktree(target.machineId, target.workspaceId, target.kind, composer = !basicMode)
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                if (prepareSeq[sourceKey] != seq) return@launch
                prepareJobs.remove(sourceKey)
                val currentSession = state.value.worktrees.createBySourceKey[sourceKey] ?: return@launch
                if (currentSession.draft.basicMode != basicMode || currentSession.locked) return@launch
                result.onSuccess { info ->
                    updateCreateSession(sourceKey) { cur ->
                        cur.copy(
                            phase = SpatialWorktreeCreatePhase.Ready,
                            prepare = info,
                            prepareError = null,
                            prepareOutdated = false,
                            basicFallbackAvailable = false,
                            draft = if (cur.draft.baseRef.isEmpty() && info.composer != null) {
                                cur.draft.copy(baseRef = info.composer!!.baseRef)
                            } else {
                                cur.draft
                            },
                        )
                    }
                }.onFailure { failure ->
                    val coded = hubCodedFailure(failure)
                    val status = coded?.status
                    updateCreateSession(sourceKey) { cur ->
                        cur.copy(
                            phase = SpatialWorktreeCreatePhase.PrepareFailed,
                            prepareOutdated = SpatialWorktreeModel.isOutdatedFailure(coded),
                            prepareError = SpatialWorktreeModel.redactErrorText(failure, state.value.selectedLanguageTag),
                            basicFallbackAvailable = !basicMode && status != null && status != 401 && status != 403,
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && prepareSeq[sourceKey] == seq) {
                if (job.isActive) prepareJobs[sourceKey] = job
            } else {
                job.cancel()
            }
        }
    }

    fun searchWorktreeSources(sourceKey: String, query: String, expectedHubGen: Long? = null) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val demo: DemoHub?
        val scope: CoroutineScope
        val api: WorktreeManagement?
        val target: SpatialWorktreeTarget
        val seq: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val session = state.value.worktrees.createBySourceKey[sourceKey] ?: return
            if (session.locked || session.prepare?.composer?.has("source.github") != true) return
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (demo != null && connection == null) null else activeCreationServiceLocked(hubGen)?.worktrees
            target = session.target
            searchJobs.remove(sourceKey)?.cancel()
            seq = (searchSeq[sourceKey] ?: 0L) + 1L
            searchSeq[sourceKey] = seq
            updateCreateSession(sourceKey) {
                it.copy(searchQuery = query, searchingSources = true, sourcesMessage = null)
            }
        }

        if (demo != null && connection == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || searchSeq[sourceKey] != seq) return
                updateCreateSession(sourceKey) {
                    it.copy(
                        searchingSources = false,
                        sources = SpatialWorktreeModel.demoSources(query),
                        sourcesMessage = null,
                    )
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || searchSeq[sourceKey] != seq) return
                updateCreateSession(sourceKey) { it.copy(searchingSources = false) }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                api.worktreeSources(target.machineId, target.workspaceId, target.kind, query)
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                if (searchSeq[sourceKey] != seq) return@launch
                searchJobs.remove(sourceKey)
                result.onSuccess { found ->
                    updateCreateSession(sourceKey) { cur ->
                        cur.copy(
                            searchingSources = false,
                            sources = found.items,
                            sourcesMessage = found.message,
                        )
                    }
                }.onFailure { failure ->
                    updateCreateSession(sourceKey) { cur ->
                        cur.copy(
                            searchingSources = false,
                            sourcesMessage = SpatialWorktreeModel.redactErrorText(failure, state.value.selectedLanguageTag),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && searchSeq[sourceKey] == seq) {
                if (job.isActive) searchJobs[sourceKey] = job
            } else {
                job.cancel()
            }
        }
    }

    fun saveWorktreePreset(
        sourceKey: String,
        name: String,
        directories: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanName = name.trim()
        val cleanDirs = directories.trim()
        if (cleanName.isEmpty() || cleanDirs.isEmpty()) return
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val demo: DemoHub?
        val scope: CoroutineScope
        val api: WorktreeManagement?
        val target: SpatialWorktreeTarget
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val session = state.value.worktrees.createBySourceKey[sourceKey] ?: return
            if (session.locked || session.savingPreset || session.prepare?.composer?.has("sparse_presets") != true) return
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (demo != null && connection == null) null else activeCreationServiceLocked(hubGen)?.worktrees
            target = session.target
            updateCreateSession(sourceKey) { it.copy(savingPreset = true, error = null) }
        }

        if (demo != null && connection == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen) return
                val dirs = cleanDirs.lines().map(String::trim).filter(String::isNotEmpty)
                val preset = SparsePreset(
                    id = "preset-${SpatialWorktreeModel.slugifyBranch(cleanName).ifEmpty { "custom" }}",
                    name = cleanName,
                    directories = dirs,
                )
                applySavedPresetLocked(sourceKey, target.machineId, preset)
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen) return
                updateCreateSession(sourceKey) { it.copy(savingPreset = false) }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                api.saveWorktreePreset(target.machineId, target.workspaceId, target.kind, cleanName, cleanDirs)
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                presetJobs.remove(sourceKey)
                result.onSuccess { preset ->
                    applySavedPresetLocked(sourceKey, target.machineId, preset)
                }.onFailure { failure ->
                    updateCreateSession(sourceKey) { cur ->
                        cur.copy(
                            savingPreset = false,
                            error = SpatialWorktreeModel.redactErrorText(failure, state.value.selectedLanguageTag),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                if (job.isActive) presetJobs[sourceKey] = job
            } else {
                job.cancel()
            }
        }
    }

    private fun applySavedPresetLocked(sourceKey: String, machineId: String, preset: SparsePreset) {
        updateCreateSession(sourceKey) { cur ->
            val prep = cur.prepare
            val comp = prep?.composer
            val nextPrepare = if (prep != null && comp != null) {
                prep.copy(composer = comp.copy(presets = comp.presets.filter { it.id != preset.id } + preset))
            } else {
                prep
            }
            cur.copy(
                prepare = nextPrepare,
                savingPreset = false,
                presetSaveEpoch = cur.presetSaveEpoch + 1L,
                draft = if (cur.locked) cur.draft else cur.draft.copy(presetId = preset.id),
            )
        }
        updateMachine(machineId) {
            it.copy(
                feedback = SpatialWorktreeFeedback(
                    noticeKind = SpatialWorktreeNoticeKind.PresetSaved,
                    detail = SpatialWorktreeModel.presetLabel(preset),
                ),
            )
        }
    }

    fun submitCreateWorktree(sourceKey: String, expectedHubGen: Long? = null) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val demo: DemoHub?
        val scope: CoroutineScope
        val api: WorktreeManagement?
        val target: SpatialWorktreeTarget
        val opId: String
        val request: WorktreeCreateRequest
        val retry: Boolean
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (createJobs[sourceKey]?.isActive == true) return
            val session = state.value.worktrees.createBySourceKey[sourceKey] ?: return
            if (session.phase == SpatialWorktreeCreatePhase.Created) return
            target = session.target
            val machineState = state.value.worktrees.machine(target.machineId)
            val gate = SpatialWorktreeModel.resolveGate(
                target = target,
                rows = machineState.workspaces,
                machines = state.value.deduplicatedMachines,
                access = machineState.access,
                demoMode = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null,
            )
            val isRetry = session.operationId != null &&
                session.lockedRequest != null &&
                session.phase in setOf(SpatialWorktreeCreatePhase.Pending, SpatialWorktreeCreatePhase.Unknown)
            if (!gate.canCreate) {
                updateCreateSession(sourceKey) { cur ->
                    if (isRetry) {
                        // Never unlock a locked create intent on gate refusal without a failed/unreached receipt.
                        cur.copy(
                            phase = SpatialWorktreeCreatePhase.Unknown,
                            errorKind = SpatialWorktreeErrorKind.Unavailable,
                            error = null,
                        )
                    } else {
                        cur.copy(
                            phase = SpatialWorktreeCreatePhase.Refused,
                            errorKind = SpatialWorktreeErrorKind.Unavailable,
                            error = null,
                        )
                    }
                }
                return
            }
            if (isRetry) {
                opId = session.operationId
                request = session.lockedRequest
                retry = true
            } else {
                if (session.phase !in setOf(SpatialWorktreeCreatePhase.Ready, SpatialWorktreeCreatePhase.Refused)) {
                    return
                }
                val prepare = session.prepare ?: return
                when (val built = SpatialWorktreeModel.buildCreateRequest(target, session.draft, prepare)) {
                    is SpatialWorktreeBuildResult.Ready -> {
                        opId = newOperationId()
                        request = built.request
                        retry = false
                    }
                    is SpatialWorktreeBuildResult.BranchInvalid -> {
                        val kind = when (built.problem) {
                            SpatialWorktreeBranchProblem.Required -> SpatialWorktreeErrorKind.BranchRequired
                            SpatialWorktreeBranchProblem.LeadingDash -> SpatialWorktreeErrorKind.BranchLeadingDash
                            SpatialWorktreeBranchProblem.InvalidChars -> SpatialWorktreeErrorKind.BranchInvalidChars
                            SpatialWorktreeBranchProblem.InvalidPattern -> SpatialWorktreeErrorKind.BranchInvalidPattern
                            SpatialWorktreeBranchProblem.InvalidEdges -> SpatialWorktreeErrorKind.BranchInvalidEdges
                            SpatialWorktreeBranchProblem.InvalidPart -> SpatialWorktreeErrorKind.BranchInvalidPart
                        }
                        updateCreateSession(sourceKey) { it.copy(errorKind = kind, error = null) }
                        return
                    }
                    SpatialWorktreeBuildResult.PathRequired -> {
                        updateCreateSession(sourceKey) { it.copy(errorKind = SpatialWorktreeErrorKind.PathRequired, error = null) }
                        return
                    }
                    SpatialWorktreeBuildResult.BaseRefMissing -> {
                        updateCreateSession(sourceKey) { it.copy(errorKind = SpatialWorktreeErrorKind.BaseRefMissing, error = null) }
                        return
                    }
                    SpatialWorktreeBuildResult.Unsupported -> {
                        updateCreateSession(sourceKey) { it.copy(errorKind = SpatialWorktreeErrorKind.Unsupported, error = null) }
                        return
                    }
                }
            }
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (demo != null && connection == null) null else activeCreationServiceLocked(hubGen)?.worktrees
            updateCreateSession(sourceKey) {
                it.copy(
                    phase = SpatialWorktreeCreatePhase.Sending,
                    operationId = opId,
                    lockedRequest = request,
                    errorKind = null,
                    error = null,
                )
            }
        }

        if (demo != null && connection == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen) return
                val index = demoWorktreeCounter++
                val branch = request.branchOverride
                    ?: request.branch
                    ?: request.sourceId?.let { "feat/${it.replace(':', '-')}" }
                    ?: "feat/worktree-$index"
                val title = request.name?.takeIf(String::isNotBlank) ?: branch
                val slug = SpatialWorktreeModel.slugifyBranch(branch).ifEmpty { "wt-$index" }
                val newId = "ws-demo-$index"
                val newPath = request.path?.takeIf(String::isNotBlank)
                    ?: "/Users/demo/Projects/worktrees/$slug"
                val created = WorktreeCreated(
                    workspaceId = newId,
                    parentWorkspaceId = target.workspaceId,
                    path = newPath,
                    branch = branch,
                )
                val newWorkspace = AgentWorkspace(
                    id = "${target.machineId}:${target.kind}:$newId",
                    machineId = target.machineId,
                    source = target.kind,
                    sourceId = newId,
                    title = title,
                    cwd = newPath,
                    branch = branch,
                    parentSourceId = target.workspaceId,
                    projectName = target.label,
                    isMain = false,
                    workspaceKind = "git",
                    online = true,
                    available = true,
                )
                updateCreateSession(sourceKey) {
                    it.copy(phase = SpatialWorktreeCreatePhase.Created, created = created, error = null)
                }
                updateMachine(target.machineId) { cur ->
                    cur.copy(
                        workspaces = cur.workspaces + newWorkspace,
                        feedback = SpatialWorktreeFeedback(
                            noticeKind = SpatialWorktreeNoticeKind.Created,
                            detail = branch,
                        ),
                    )
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen) return
                updateCreateSession(sourceKey) { cur ->
                    if (retry) {
                        // Preserve locked operationId & request across transient API unavailability.
                        cur.copy(
                            phase = SpatialWorktreeCreatePhase.Unknown,
                            errorKind = SpatialWorktreeErrorKind.Unavailable,
                            error = null,
                        )
                    } else {
                        cur.copy(
                            phase = SpatialWorktreeCreatePhase.Refused,
                            operationId = null,
                            lockedRequest = null,
                            errorKind = SpatialWorktreeErrorKind.Unavailable,
                            error = null,
                        )
                    }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            var createdWorktree: WorktreeCreated? = null
            var nextPhase: SpatialWorktreeCreatePhase
            var nextError: String? = null
            try {
                if (retry) {
                    val receipt = readReceiptQuietly(api, target.machineId, opId)
                    if (receipt == "failed" || receipt == "unknown") {
                        nextPhase = if (receipt == "failed") {
                            SpatialWorktreeCreatePhase.Refused
                        } else {
                            SpatialWorktreeCreatePhase.Unknown
                        }
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                            createJobs.remove(sourceKey)
                            updateCreateSession(sourceKey) { cur ->
                                cur.copy(
                                    phase = nextPhase,
                                    operationId = if (nextPhase == SpatialWorktreeCreatePhase.Refused) null else cur.operationId,
                                    lockedRequest = if (nextPhase == SpatialWorktreeCreatePhase.Refused) null else cur.lockedRequest,
                                )
                            }
                        }
                        return@launch
                    }
                }
                when (val outcome = api.createWorktree(target.machineId, request, opId)) {
                    is WorktreeCreateOutcome.Created -> {
                        nextPhase = SpatialWorktreeCreatePhase.Created
                        createdWorktree = outcome.worktree
                    }
                    WorktreeCreateOutcome.Pending -> nextPhase = SpatialWorktreeCreatePhase.Pending
                    WorktreeCreateOutcome.Unknown -> nextPhase = SpatialWorktreeCreatePhase.Unknown
                }
            } catch (cancelled: CancellationException) {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                        createJobs.remove(sourceKey)
                        updateCreateSession(sourceKey) { it.copy(phase = SpatialWorktreeCreatePhase.Unknown) }
                    }
                }
                throw cancelled
            } catch (failure: Exception) {
                val receipt = readReceiptQuietly(api, target.machineId, opId)
                // Only a failed receipt, or no receipt plus delivered=="none", proves nothing was created.
                val refused = receipt == "failed" || (receipt.isEmpty() && hubCodedFailure(failure)?.delivered == "none")
                nextPhase = when {
                    refused -> SpatialWorktreeCreatePhase.Refused
                    receipt == "pending" -> SpatialWorktreeCreatePhase.Pending
                    else -> SpatialWorktreeCreatePhase.Unknown
                }
                nextError = SpatialWorktreeModel.redactErrorText(failure, state.value.selectedLanguageTag)
            }

            var shouldRefreshCatalog = false
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                createJobs.remove(sourceKey)
                updateCreateSession(sourceKey) { cur ->
                    cur.copy(
                        phase = nextPhase,
                        created = createdWorktree ?: cur.created,
                        operationId = if (nextPhase == SpatialWorktreeCreatePhase.Refused) null else cur.operationId,
                        lockedRequest = if (nextPhase == SpatialWorktreeCreatePhase.Refused) null else cur.lockedRequest,
                        error = nextError,
                    )
                }
                if (createdWorktree != null) {
                    shouldRefreshCatalog = true
                    updateMachine(target.machineId) { cur ->
                        cur.copy(
                            feedback = SpatialWorktreeFeedback(
                                noticeKind = SpatialWorktreeNoticeKind.Created,
                                detail = createdWorktree.branch.ifBlank { createdWorktree.path },
                            ),
                        )
                    }
                }
            }
            if (shouldRefreshCatalog) {
                refreshMachineWorktrees(target.machineId, expectedHubGen = hubGen)
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                if (job.isActive) createJobs[sourceKey] = job
            } else {
                job.cancel()
            }
        }
    }

    private suspend fun readReceiptQuietly(
        api: WorktreeManagement,
        machineId: String,
        operationId: String,
    ): String = try {
        api.worktreeReceipt(machineId, operationId)
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (_: Exception) {
        ""
    }

    // ---- Rename & Previewed 2-Step Delete / Reconcile ----

    fun openRenameWorktree(target: SpatialWorktreeTarget, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val existing = state.value.worktrees.mutationByTargetKey[target.key]
            if (existing?.dispatched == true) return
            state.update { ui ->
                ui.copy(
                    worktrees = ui.worktrees.copy(
                        mutationByTargetKey = ui.worktrees.mutationByTargetKey +
                            (target.key to (existing ?: SpatialWorktreeMutationSession(target = target)).copy(error = null)),
                        activeRenameTargetKey = target.key,
                        activeCreateSourceKey = null,
                        activeDeleteTargetKey = null,
                    ),
                )
            }
        }
    }

    fun closeRenameWorktree(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { ui ->
                ui.copy(worktrees = ui.worktrees.copy(activeRenameTargetKey = null))
            }
        }
    }

    fun renameWorktree(target: SpatialWorktreeTarget, newName: String, expectedHubGen: Long? = null) {
        val cleanName = newName.trim()
        if (cleanName.isEmpty()) return
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val demo: DemoHub?
        val scope: CoroutineScope
        val api: WorktreeManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (mutationJobs[target.key]?.isActive == true) return
            val existing = state.value.worktrees.mutationByTargetKey[target.key]
            if (existing?.dispatched == true || existing?.phase == SpatialWorktreeMutationPhase.Removed) return
            val machineState = state.value.worktrees.machine(target.machineId)
            val gate = SpatialWorktreeModel.resolveGate(
                target = target,
                rows = machineState.workspaces,
                machines = state.value.deduplicatedMachines,
                access = machineState.access,
                demoMode = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null,
            )
            if (!gate.canRename) {
                updateMutationSession(target) {
                    it.copy(
                        phase = SpatialWorktreeMutationPhase.Idle,
                        errorKind = SpatialWorktreeErrorKind.Unavailable,
                        error = null,
                    )
                }
                return
            }
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (demo != null && connection == null) null else activeCreationServiceLocked(hubGen)?.worktrees
            updateMutationSession(target) {
                it.copy(phase = SpatialWorktreeMutationPhase.Renaming, errorKind = null, error = null)
            }
        }

        if (demo != null && connection == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen) return
                updateMutationSession(target) { it.copy(phase = SpatialWorktreeMutationPhase.Idle, error = null) }
                updateMachine(target.machineId) { cur ->
                    cur.copy(
                        workspaces = cur.workspaces.map { ws ->
                            if (ws.source == target.kind && ws.sourceId == target.workspaceId) {
                                ws.copy(title = cleanName)
                            } else {
                                ws
                            }
                        },
                        feedback = SpatialWorktreeFeedback(
                            noticeKind = SpatialWorktreeNoticeKind.Renamed,
                            detail = cleanName,
                        ),
                    )
                }
                state.update { ui ->
                    ui.copy(worktrees = ui.worktrees.copy(activeRenameTargetKey = null))
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen) return
                updateMutationSession(target) {
                    it.copy(
                        phase = SpatialWorktreeMutationPhase.Idle,
                        errorKind = SpatialWorktreeErrorKind.Unavailable,
                        error = null,
                    )
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                api.renameWorktree(target.machineId, target.workspaceId, target.kind, cleanName)
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var renamed = false
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                mutationJobs.remove(target.key)
                result.onSuccess { answer ->
                    if (answer == "pending" || answer == "unknown") {
                        updateMutationSession(target) {
                            it.copy(
                                phase = SpatialWorktreeMutationPhase.Idle,
                                errorKind = SpatialWorktreeErrorKind.RenameUncertain,
                                error = null,
                            )
                        }
                    } else {
                        renamed = true
                        updateMutationSession(target) {
                            it.copy(phase = SpatialWorktreeMutationPhase.Idle, errorKind = null, error = null)
                        }
                        updateMachine(target.machineId) { cur ->
                            cur.copy(
                                feedback = SpatialWorktreeFeedback(
                                    noticeKind = SpatialWorktreeNoticeKind.Renamed,
                                    detail = cleanName,
                                ),
                            )
                        }
                        state.update { ui ->
                            ui.copy(worktrees = ui.worktrees.copy(activeRenameTargetKey = null))
                        }
                    }
                }.onFailure { failure ->
                    updateMutationSession(target) {
                        it.copy(
                            phase = SpatialWorktreeMutationPhase.Idle,
                            error = SpatialWorktreeModel.redactErrorText(failure, state.value.selectedLanguageTag),
                        )
                    }
                }
            }
            if (renamed) {
                refreshMachineWorktrees(target.machineId, expectedHubGen = hubGen)
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                if (job.isActive) mutationJobs[target.key] = job
            } else {
                job.cancel()
            }
        }
    }

    fun openAndPreviewDeleteWorktree(target: SpatialWorktreeTarget, expectedHubGen: Long? = null) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val demo: DemoHub?
        val scope: CoroutineScope
        val api: WorktreeManagement?
        val existingWorkspace: AgentWorkspace?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val existing = state.value.worktrees.mutationByTargetKey[target.key]
            // If deletion was already dispatched, open the sheet in its existing Uncertain/Checking state — NEVER re-preview.
            if (existing?.dispatched == true) {
                state.update { ui ->
                    ui.copy(
                        worktrees = ui.worktrees.copy(
                            activeDeleteTargetKey = target.key,
                            activeCreateSourceKey = null,
                            activeRenameTargetKey = null,
                        ),
                    )
                }
                return
            }
            if (mutationJobs[target.key]?.isActive == true) return
            val machineState = state.value.worktrees.machine(target.machineId)
            val gate = SpatialWorktreeModel.resolveGate(
                target = target,
                rows = machineState.workspaces,
                machines = state.value.deduplicatedMachines,
                access = machineState.access,
                demoMode = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null,
            )
            if (!gate.canDelete) {
                state.update { ui ->
                    ui.copy(
                        worktrees = ui.worktrees.copy(
                            mutationByTargetKey = ui.worktrees.mutationByTargetKey + (
                                target.key to SpatialWorktreeMutationSession(
                                    target = target,
                                    phase = SpatialWorktreeMutationPhase.Idle,
                                    errorKind = SpatialWorktreeErrorKind.Unavailable,
                                )
                            ),
                            activeDeleteTargetKey = target.key,
                            activeCreateSourceKey = null,
                            activeRenameTargetKey = null,
                        ),
                    )
                }
                return
            }
            existingWorkspace = gate.workspace
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (demo != null && connection == null) null else activeCreationServiceLocked(hubGen)?.worktrees
            state.update { ui ->
                ui.copy(
                    worktrees = ui.worktrees.copy(
                        mutationByTargetKey = ui.worktrees.mutationByTargetKey + (
                            target.key to SpatialWorktreeMutationSession(
                                target = target,
                                phase = SpatialWorktreeMutationPhase.Previewing,
                            )
                        ),
                        activeDeleteTargetKey = target.key,
                        activeCreateSourceKey = null,
                        activeRenameTargetKey = null,
                    ),
                )
            }
        }

        if (demo != null && connection == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen) return
                val preview = SpatialWorktreeModel.demoDeletionPreview(target, existingWorkspace)
                updateMutationSession(target) {
                    it.copy(phase = SpatialWorktreeMutationPhase.Ready, preview = preview, error = null)
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen) return
                updateMutationSession(target) {
                    it.copy(
                        phase = SpatialWorktreeMutationPhase.Idle,
                        errorKind = SpatialWorktreeErrorKind.Unavailable,
                        error = null,
                    )
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                api.previewWorktreeDeletion(target.machineId, target.workspaceId, target.kind)
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                mutationJobs.remove(target.key)
                result.onSuccess { preview ->
                    if (!SpatialWorktreeModel.previewMatchesTarget(target, preview)) {
                        updateMutationSession(target) {
                            it.copy(
                                phase = SpatialWorktreeMutationPhase.Idle,
                                preview = null,
                                errorKind = SpatialWorktreeErrorKind.PreviewMismatch,
                                error = null,
                            )
                        }
                    } else {
                        updateMutationSession(target) {
                            it.copy(
                                phase = SpatialWorktreeMutationPhase.Ready,
                                preview = preview,
                                errorKind = null,
                                error = null,
                            )
                        }
                    }
                }.onFailure { failure ->
                    updateMutationSession(target) {
                        it.copy(
                            phase = SpatialWorktreeMutationPhase.Idle,
                            preview = null,
                            error = SpatialWorktreeModel.redactErrorText(failure, state.value.selectedLanguageTag),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                if (job.isActive) mutationJobs[target.key] = job
            } else {
                job.cancel()
            }
        }
    }

    fun closeDeleteWorktree(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val activeKey = state.value.worktrees.activeDeleteTargetKey
            val kept = activeKey?.let { state.value.worktrees.mutationByTargetKey[it] }
            val canPrune = kept != null &&
                !kept.busy &&
                (!kept.dispatched || kept.phase == SpatialWorktreeMutationPhase.Removed)
            val nextMap = if (activeKey != null && canPrune) {
                state.value.worktrees.mutationByTargetKey - activeKey
            } else {
                state.value.worktrees.mutationByTargetKey
            }
            state.update { ui ->
                ui.copy(
                    worktrees = ui.worktrees.copy(
                        mutationByTargetKey = nextMap,
                        activeDeleteTargetKey = null,
                    ),
                )
            }
        }
    }

    fun confirmDeleteWorktree(
        target: SpatialWorktreeTarget,
        discardChanges: Boolean,
        deleteBranch: Boolean,
        expectedHubGen: Long? = null,
    ) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val demo: DemoHub?
        val scope: CoroutineScope
        val api: WorktreeManagement?
        val deletion: WorktreeDeletion
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (mutationJobs[target.key]?.isActive == true) return
            val session = state.value.worktrees.mutationByTargetKey[target.key] ?: return
            val preview = session.preview ?: return
            if (session.phase != SpatialWorktreeMutationPhase.Ready || session.dispatched) return
            val machineState = state.value.worktrees.machine(target.machineId)
            val gate = SpatialWorktreeModel.resolveGate(
                target = target,
                rows = machineState.workspaces,
                machines = state.value.deduplicatedMachines,
                access = machineState.access,
                demoMode = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null,
            )
            if (!gate.canDelete) {
                updateMutationSession(target) {
                    it.copy(
                        errorKind = SpatialWorktreeErrorKind.Unavailable,
                        error = null,
                    )
                }
                return
            }
            val isFolder = preview.folder == true
            val dirtyCount = preview.dirty ?: 0
            if (!isFolder && dirtyCount > 0 && !discardChanges) return
            deletion = WorktreeDeletion(
                workspaceId = target.workspaceId,
                kind = target.kind,
                previewToken = preview.previewToken,
                force = !isFolder && dirtyCount > 0 && discardChanges,
                deleteBranch = !isFolder && deleteBranch,
                reconcile = false,
            )
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (demo != null && connection == null) null else activeCreationServiceLocked(hubGen)?.worktrees
            // Spend the deletion confirmation immediately before dispatch so duplicates are impossible.
            updateMutationSession(target) {
                it.copy(phase = SpatialWorktreeMutationPhase.Deleting, error = null, dispatched = true)
            }
        }

        if (demo != null && connection == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen) return
                val res = WorktreeDeletionResult(
                    workspaceId = target.workspaceId,
                    removed = true,
                    state = "removed",
                    branchDeleted = deletion.deleteBranch,
                )
                updateMutationSession(target) {
                    it.copy(phase = SpatialWorktreeMutationPhase.Removed, result = res, error = null)
                }
                updateMachine(target.machineId) { cur ->
                    cur.copy(
                        workspaces = cur.workspaces.filterNot {
                            it.source == target.kind && it.sourceId == target.workspaceId
                        },
                        feedback = SpatialWorktreeFeedback(
                            noticeKind = SpatialWorktreeNoticeKind.Removed,
                            detail = target.label,
                        ),
                    )
                }
                state.update { ui ->
                    ui.copy(worktrees = ui.worktrees.copy(activeDeleteTargetKey = null))
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen) return
                updateMutationSession(target) {
                    it.copy(
                        phase = SpatialWorktreeMutationPhase.Uncertain,
                        errorKind = SpatialWorktreeErrorKind.Unavailable,
                        error = null,
                    )
                }
            }
            return
        }

        executeDeleteOrReconcile(target, deletion, hubGen, connection, api, scope)
    }

    fun reconcileDeleteWorktree(target: SpatialWorktreeTarget, expectedHubGen: Long? = null) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val scope: CoroutineScope
        val api: WorktreeManagement?
        val deletion: WorktreeDeletion
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (mutationJobs[target.key]?.isActive == true) return
            val session = state.value.worktrees.mutationByTargetKey[target.key] ?: return
            val preview = session.preview ?: return
            if (!session.dispatched || session.phase != SpatialWorktreeMutationPhase.Uncertain) return
            val machineState = state.value.worktrees.machine(target.machineId)
            val gate = SpatialWorktreeModel.resolveGate(
                target = target,
                rows = machineState.workspaces,
                machines = state.value.deduplicatedMachines,
                access = machineState.access,
                demoMode = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null,
            )
            if (!gate.canReconcile) {
                updateMutationSession(target) {
                    it.copy(
                        phase = SpatialWorktreeMutationPhase.Uncertain,
                        errorKind = SpatialWorktreeErrorKind.Unavailable,
                        error = null,
                    )
                }
                return
            }
            deletion = WorktreeDeletion(
                workspaceId = target.workspaceId,
                kind = target.kind,
                previewToken = preview.previewToken,
                reconcile = true,
            )
            connection = activeLiveConnectionLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = activeCreationServiceLocked(hubGen)?.worktrees
            updateMutationSession(target) {
                it.copy(phase = SpatialWorktreeMutationPhase.Checking, errorKind = null, error = null)
            }
        }
        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen) return
                updateMutationSession(target) {
                    it.copy(
                        phase = SpatialWorktreeMutationPhase.Uncertain,
                        errorKind = SpatialWorktreeErrorKind.Unavailable,
                        error = null,
                    )
                }
            }
            return
        }
        executeDeleteOrReconcile(target, deletion, hubGen, connection, api, scope)
    }

    private fun executeDeleteOrReconcile(
        target: SpatialWorktreeTarget,
        deletion: WorktreeDeletion,
        hubGen: Long,
        connection: OkHttpHubConnection?,
        api: WorktreeManagement,
        scope: CoroutineScope,
    ) {
        val job = scope.launch(Dispatchers.IO) {
            var removedConfirmed = false
            try {
                val res = api.deleteWorktree(target.machineId, deletion)
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                    mutationJobs.remove(target.key)
                    if (res.workspaceId == target.workspaceId && res.removed && res.state == "removed") {
                        removedConfirmed = true
                        updateMutationSession(target) {
                            it.copy(
                                phase = SpatialWorktreeMutationPhase.Removed,
                                result = res,
                                errorKind = null,
                                error = null,
                            )
                        }
                        updateMachine(target.machineId) { cur ->
                            cur.copy(
                                feedback = SpatialWorktreeFeedback(
                                    noticeKind = SpatialWorktreeNoticeKind.Removed,
                                    detail = target.label,
                                ),
                            )
                        }
                        state.update { ui ->
                            ui.copy(
                                worktrees = ui.worktrees.copy(
                                    activeDeleteTargetKey = if (ui.worktrees.activeDeleteTargetKey == target.key) {
                                        null
                                    } else {
                                        ui.worktrees.activeDeleteTargetKey
                                    },
                                ),
                            )
                        }
                    } else {
                        updateMutationSession(target) {
                            it.copy(
                                phase = SpatialWorktreeMutationPhase.Uncertain,
                                result = res,
                                errorKind = SpatialWorktreeErrorKind.DeleteUncertain,
                                error = null,
                            )
                        }
                    }
                }
            } catch (cancelled: CancellationException) {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                        mutationJobs.remove(target.key)
                        updateMutationSession(target) {
                            it.copy(
                                phase = SpatialWorktreeMutationPhase.Uncertain,
                                errorKind = SpatialWorktreeErrorKind.DeleteUncertain,
                                error = null,
                            )
                        }
                    }
                }
                throw cancelled
            } catch (failure: Exception) {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                    mutationJobs.remove(target.key)
                    updateMutationSession(target) {
                        it.copy(
                            phase = SpatialWorktreeMutationPhase.Uncertain,
                            errorKind = SpatialWorktreeErrorKind.DeleteUncertain,
                            error = SpatialWorktreeModel.redactErrorText(failure, state.value.selectedLanguageTag),
                        )
                    }
                }
            }
            if (removedConfirmed) {
                refreshMachineWorktrees(target.machineId, expectedHubGen = hubGen)
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                if (job.isActive) mutationJobs[target.key] = job
            } else {
                job.cancel()
            }
        }
    }

    private fun updateMachine(
        machineId: String,
        transform: (SpatialWorktreeMachineState) -> SpatialWorktreeMachineState,
    ) {
        state.update { ui ->
            val prev = ui.worktrees.machine(machineId)
            ui.copy(
                worktrees = ui.worktrees.copy(
                    byMachine = ui.worktrees.byMachine + (machineId to transform(prev)),
                ),
            )
        }
    }

    private fun updateCreateSession(
        sourceKey: String,
        transform: (SpatialWorktreeCreateSession) -> SpatialWorktreeCreateSession,
    ) {
        state.update { ui ->
            val prev = ui.worktrees.createBySourceKey[sourceKey] ?: return@update ui
            ui.copy(
                worktrees = ui.worktrees.copy(
                    createBySourceKey = ui.worktrees.createBySourceKey + (sourceKey to transform(prev)),
                ),
            )
        }
    }

    private fun updateMutationSession(
        target: SpatialWorktreeTarget,
        transform: (SpatialWorktreeMutationSession) -> SpatialWorktreeMutationSession,
    ) {
        state.update { ui ->
            val prev = ui.worktrees.mutationByTargetKey[target.key]
                ?: SpatialWorktreeMutationSession(target = target)
            ui.copy(
                worktrees = ui.worktrees.copy(
                    mutationByTargetKey = ui.worktrees.mutationByTargetKey + (target.key to transform(prev)),
                ),
            )
        }
    }
}
