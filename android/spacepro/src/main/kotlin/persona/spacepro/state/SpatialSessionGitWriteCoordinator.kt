package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionKey
import persona.core.contracts.api.SessionFiles
import persona.core.contracts.api.SessionGitBranch
import persona.core.contracts.api.SessionGitBranches
import persona.core.contracts.api.SessionGitCheck
import persona.core.contracts.api.SessionGitCheckState
import persona.core.contracts.api.SessionGitChecksRollupState
import persona.core.contracts.api.SessionGitCommit
import persona.core.contracts.api.SessionGitFile
import persona.core.contracts.api.SessionGitMergeMethod
import persona.core.contracts.api.SessionGitMergeStateStatus
import persona.core.contracts.api.SessionGitMergeableState
import persona.core.contracts.api.SessionGitPrCreateRequest
import persona.core.contracts.api.SessionGitPrMergeRequest
import persona.core.contracts.api.SessionGitPullRequest
import persona.core.contracts.api.SessionGitPullRequestComment
import persona.core.contracts.api.SessionGitPullRequestState
import persona.core.contracts.api.SessionGitPullRequestThread
import persona.core.contracts.api.SessionGitReviewDecision
import persona.core.contracts.api.SessionGitStashEntry
import persona.core.contracts.api.SessionGitStashOp
import persona.core.contracts.api.SessionGitStashRequest
import persona.core.contracts.api.SessionGitStatus
import persona.core.contracts.api.SessionGitWriteErrorCode
import persona.core.contracts.api.SessionGitWriteResult
import persona.core.demo.DemoHub
import persona.core.domain.ShareRedact
import persona.core.hub.HubFailure
import persona.core.hub.HubSessionFiles
import persona.core.hub.OkHttpHubConnection

/** How much of a working-tree file's changes are currently staged in the Git index. */
enum class SpatialGitStageState { None, Partial, All }

/** Whether a branch PR can merge immediately, schedule auto-merge, is conflicted, or is not ready. */
enum class SpatialGitPrMergeReadiness { Now, Later, Conflict, NotReady }

/**
 * Pure Kotlin helpers, validation guards, error classifiers, and Demo fixtures for Wave 30
 * native Session Git write operations and branch Pull Request inspection.
 */
object SpatialGitWriteModel {
    private val VALID_BRANCH_REGEX = Regex("^[A-Za-z0-9._/-]+$")
    private const val MAX_BRANCH_NAME_LEN = 128
    private const val MAX_COMMIT_MSG_LEN = 4_000
    private const val MAX_PR_TITLE_LEN = 256
    private const val MAX_PR_BODY_LEN = 8_000
    private const val MAX_OUTPUT_DETAIL_LEN = 400

    fun stageState(file: SessionGitFile): SpatialGitStageState = when {
        file.staged && !file.unstaged -> SpatialGitStageState.All
        file.staged -> SpatialGitStageState.Partial
        else -> SpatialGitStageState.None
    }

    fun stagedFileCount(status: SessionGitStatus?): Int =
        status?.files.orEmpty().count { stageState(it) != SpatialGitStageState.None }

    fun allFilesStaged(status: SessionGitStatus?): Boolean {
        val files = status?.files.orEmpty()
        return files.isNotEmpty() && files.all { stageState(it) == SpatialGitStageState.All }
    }

    fun canPush(status: SessionGitStatus?): Boolean =
        status != null &&
            status.isRepo &&
            !status.branch.isNullOrBlank() &&
            (status.upstream.isNullOrBlank() || status.gone || status.ahead > 0)

    fun needsSetUpstream(status: SessionGitStatus?): Boolean =
        status != null && (status.upstream.isNullOrBlank() || status.gone)

    fun canCreatePullRequest(status: SessionGitStatus?): Boolean =
        status != null &&
            status.isRepo &&
            !status.branch.isNullOrBlank() &&
            !status.upstream.isNullOrBlank() &&
            !status.gone &&
            status.ahead == 0

    /** Matches node's branch-name validation (`server/internal/node/gitwrite.go`). */
    fun isValidBranchName(raw: String): Boolean {
        val name = raw.trim()
        return name.isNotEmpty() &&
            name.length <= MAX_BRANCH_NAME_LEN &&
            name != "." &&
            !name.startsWith("-") &&
            !name.startsWith("/") &&
            !name.endsWith("/") &&
            !name.endsWith(".") &&
            !name.endsWith(".lock") &&
            !name.contains("..") &&
            !name.contains("//") &&
            VALID_BRANCH_REGEX.matches(name)
    }

    /** Strips `<remote>/` prefix for remote-only branches so the node creates/switches the tracking local branch. */
    fun switchBranchTarget(branchName: String, remote: Boolean): String {
        val trimmed = branchName.trim()
        if (!remote) return trimmed
        val stripped = trimmed.substringAfter('/', trimmed).trim()
        return stripped.ifEmpty { trimmed }
    }

    fun mergeReadiness(pr: SessionGitPullRequest): SpatialGitPrMergeReadiness = when {
        pr.state != SessionGitPullRequestState.OPEN || pr.draft -> SpatialGitPrMergeReadiness.NotReady
        pr.mergeable == SessionGitMergeableState.CONFLICTING || pr.mergeState == SessionGitMergeStateStatus.DIRTY ->
            SpatialGitPrMergeReadiness.Conflict
        pr.mergeState == SessionGitMergeStateStatus.CLEAN ||
            pr.mergeState == SessionGitMergeStateStatus.UNSTABLE ||
            pr.mergeState == SessionGitMergeStateStatus.HAS_HOOKS -> SpatialGitPrMergeReadiness.Now
        else -> SpatialGitPrMergeReadiness.Later
    }

    /** Redacts credentials and bounds single-line command/hook output for calm UI banners. */
    fun redactOutputDetail(raw: String?): String? {
        val cleaned = raw?.let(ShareRedact::stripHubCredentialsInText)?.trim().orEmpty()
        if (cleaned.isEmpty()) return null
        if (cleaned.length <= MAX_OUTPUT_DETAIL_LEN) return cleaned
        var end = MAX_OUTPUT_DETAIL_LEN
        if (end > 0 && Character.isHighSurrogate(cleaned[end - 1])) end--
        return cleaned.substring(0, end).trimEnd() + "…"
    }

    /** Extracts optional conflicting file paths from a 409 Git refusal JSON error body. */
    fun parseConflictFiles(body: String?): List<String> {
        if (body.isNullOrBlank()) return emptyList()
        val root = runCatching { JsonCodec.parseToJsonElement(body).jsonObject }.getOrNull() ?: return emptyList()
        val direct = (root["files"] as? JsonArray)?.mapNotNull {
            it.jsonPrimitive.contentOrNull?.trim()?.takeIf(String::isNotEmpty)
        }
        if (!direct.isNullOrEmpty()) return direct
        val nested = ((root["data"] as? JsonObject)?.get("files") as? JsonArray)?.mapNotNull {
            it.jsonPrimitive.contentOrNull?.trim()?.takeIf(String::isNotEmpty)
        }
        return nested.orEmpty()
    }

    /** Classifies a Git write or PR error into typed [SpatialGitWriteFeedback] with credential redaction. */
    fun classifyFailure(error: Throwable, languageTag: String): SpatialGitWriteFeedback {
        val failure = (error as? HubFailure)
            ?: generateSequence(error) { it.cause }.take(8).filterIsInstance<HubFailure>().firstOrNull()
        if (failure == null) {
            return SpatialGitWriteFeedback(
                errorRaw = redactOutputDetail(
                    SpatialErrorFormatting.formatUserFacingError(error, languageTag),
                ),
            )
        }
        val status = failure.status ?: 0
        val files = parseConflictFiles(failure.body)
        val parsedCode = SessionGitWriteErrorCode.fromWire(failure.code)
        val message = failure.message
        val detail = redactOutputDetail(
            failure.userMessage?.takeIf(String::isNotBlank)
                ?: message.takeIf { it.isNotBlank() && !it.startsWith("HTTP ") && it != failure.kind.name },
        )
        return when {
            status == 403 -> SpatialGitWriteFeedback(
                errorCode = parsedCode.takeIf { it != SessionGitWriteErrorCode.UNKNOWN },
                detail = detail,
                conflictFiles = files,
                readOnly403 = true,
            )
            status == 404 || status == 405 || status == 501 -> SpatialGitWriteFeedback(
                errorCode = parsedCode.takeIf { it != SessionGitWriteErrorCode.UNKNOWN },
                detail = detail,
                conflictFiles = files,
                hubUnsupported = true,
            )
            parsedCode == SessionGitWriteErrorCode.NODE_OUTDATED ||
                message.contains("unknown method git.", ignoreCase = true) -> SpatialGitWriteFeedback(
                errorCode = SessionGitWriteErrorCode.NODE_OUTDATED,
                detail = detail,
                conflictFiles = files,
            )
            parsedCode != SessionGitWriteErrorCode.UNKNOWN -> SpatialGitWriteFeedback(
                errorCode = parsedCode,
                detail = detail,
                conflictFiles = files,
            )
            else -> SpatialGitWriteFeedback(
                detail = detail,
                errorRaw = redactOutputDetail(
                    SpatialErrorFormatting.formatUserFacingError(failure, languageTag),
                ),
                conflictFiles = files,
            )
        }
    }

    fun sanitizeCommitMessage(raw: String): String =
        raw.trim().take(MAX_COMMIT_MSG_LEN)

    fun sanitizePrTitle(raw: String): String =
        raw.trim().take(MAX_PR_TITLE_LEN)

    fun sanitizePrBody(raw: String): String =
        raw.trim().take(MAX_PR_BODY_LEN)

    // ---- Demo fixtures & deterministic local state transitions ----

    fun demoBranches(currentBranch: String): SessionGitBranches = SessionGitBranches(
        defaultBranch = "main",
        branches = listOf(
            SessionGitBranch(
                name = currentBranch,
                remote = false,
                current = true,
                upstream = "origin/$currentBranch",
                hash = "d5906761",
                subject = "feat(spacepro): native session file browser",
                date = "2026-12-20",
            ),
            SessionGitBranch(
                name = "main",
                remote = false,
                current = currentBranch == "main",
                upstream = "origin/main",
                hash = "eede0e6a",
                subject = "feat(spacepro): coordinator & security invariants",
                date = "2026-12-19",
            ),
            SessionGitBranch(
                name = "feat/spatial-terminal-v2",
                remote = false,
                current = false,
                hash = "93930627",
                subject = "feat(spacepro): terminal scrollback search",
                date = "2026-12-18",
            ),
            SessionGitBranch(
                name = "origin/main",
                remote = true,
                current = false,
                hash = "eede0e6a",
                subject = "feat(spacepro): coordinator & security invariants",
                date = "2026-12-19",
            ),
        ),
    )

    fun demoStashes(): List<SessionGitStashEntry> = listOf(
        SessionGitStashEntry(
            index = 0,
            oid = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
            message = "WIP on feat/spacepro: experimental gaze focus ring",
            date = "2026-12-19",
        ),
    )

    fun demoPullRequest(branch: String): SessionGitPullRequest = SessionGitPullRequest(
        number = 428,
        url = "https://github.com/nwverse/persona/pull/428",
        title = "feat(spacepro): native session file browser and git controls",
        state = SessionGitPullRequestState.OPEN,
        draft = false,
        base = "main",
        head = branch,
        headOid = "d5906761b92a44bcfe402724cf2861fa806f41c3",
        mergeable = SessionGitMergeableState.MERGEABLE,
        mergeState = SessionGitMergeStateStatus.CLEAN,
        review = SessionGitReviewDecision.APPROVED,
        reviewsComplete = true,
        autoMerge = false,
        checksState = SessionGitChecksRollupState.PASSING,
        checksComplete = true,
        checks = listOf(
            SessionGitCheck(name = "Android release Kotlin compile", state = SessionGitCheckState.PASS),
            SessionGitCheck(name = "Core UI Governance", state = SessionGitCheckState.PASS),
            SessionGitCheck(name = "Python Static Delta Guards", state = SessionGitCheckState.PASS),
        ),
        threads = listOf(
            SessionGitPullRequestThread(
                path = "android/spacepro/src/main/kotlin/persona/spacepro/ui/SpatialSessionFilesPane.kt",
                line = 120,
                outdated = false,
                comments = listOf(
                    SessionGitPullRequestComment(
                        author = "reviewer",
                        body = "Confirm breadcrumb chips satisfy the 56 dp compact eye-gaze hit target.",
                        at = "2026-12-20T01:15:00Z",
                    ),
                ),
            ),
        ),
        threadsComplete = true,
    )

    /** Applies a deterministic local Stage/Unstage transition to a Demo [SessionGitStatus]. */
    fun demoApplyStage(status: SessionGitStatus, paths: List<String>, unstage: Boolean): SessionGitStatus {
        val pathSet = paths.toSet()
        val updated = status.files.map { file ->
            if (file.path !in pathSet) {
                file
            } else if (!unstage) {
                val nextIndex = if (file.untracked) "A" else if (file.staged) file.index else file.worktree
                file.copy(index = nextIndex, worktree = ".")
            } else {
                val nextWorktree = if (file.index == "A") "?" else file.index
                val nextIndex = if (file.index == "A") "?" else "."
                file.copy(index = nextIndex, worktree = nextWorktree)
            }
        }
        return status.copy(files = updated)
    }

    /** Applies a deterministic local Commit transition to a Demo [SessionGitStatus]. */
    fun demoApplyCommit(status: SessionGitStatus, message: String, commitIndex: Int): Pair<SessionGitStatus, SessionGitCommit> {
        val remaining = status.files.mapNotNull { file ->
            when (stageState(file)) {
                SpatialGitStageState.All -> null
                SpatialGitStageState.Partial -> file.copy(index = ".")
                SpatialGitStageState.None -> file
            }
        }
        val shortHash = String.format(java.util.Locale.ROOT, "c0de%04x", commitIndex and 0xFFFF)
        val commit = SessionGitCommit(
            hash = "${shortHash}a9f8e7d6c5b4a39281706f5e4d3c2b1a",
            short = shortHash,
            subject = message.lineSequence().firstOrNull().orEmpty().ifBlank { message },
            author = "Demo",
            date = "2026-12-20",
        )
        val updatedStatus = status.copy(
            head = commit,
            ahead = status.ahead + 1,
            files = remaining,
            commits = listOf(commit) + status.commits,
        )
        return updatedStatus to commit
    }

    data class ReconciledDiff(
        val selectedDiffPath: String?,
        val selectedDiffStaged: Boolean,
        val selectedDiff: persona.core.contracts.api.SessionGitDiff?,
    )

    /**
     * Clears any expanded file diff whose file disappeared, changed stage/worktree state,
     * changed line counts, or moved across commits so stale pre-write diffs never stay on screen.
     */
    fun reconcileSelectedDiff(
        cur: SpatialSessionFilesState,
        nextStatus: SessionGitStatus?,
    ): ReconciledDiff {
        val selectedPath = cur.selectedDiffPath ?: return ReconciledDiff(null, false, null)
        if (nextStatus == null) return ReconciledDiff(null, false, null)
        val oldFile = cur.status?.files?.firstOrNull { it.path == selectedPath }
        val newFile = nextStatus.files.firstOrNull { it.path == selectedPath }
            ?: return ReconciledDiff(null, false, null)
        val headChanged = cur.status?.head?.hash != nextStatus.head?.hash
        val fileChanged = oldFile == null ||
            oldFile.index != newFile.index ||
            oldFile.worktree != newFile.worktree ||
            oldFile.added != newFile.added ||
            oldFile.deleted != newFile.deleted ||
            oldFile.binary != newFile.binary ||
            oldFile.conflicted != newFile.conflicted
        return if (headChanged || fileChanged) {
            ReconciledDiff(null, false, null)
        } else {
            ReconciledDiff(selectedPath, cur.selectedDiffStaged, cur.selectedDiff)
        }
    }
}

/**
 * Coordinates Wave 30 native Session Git write mutations (`stage`, `commit`, `pull`, `push`,
 * `switchBranch`, `stash`) and branch Pull Request inspection/create/merge (`pullRequest`,
 * `createPullRequest`, `mergePullRequest`), strictly serialized per session and fenced by
 * [hubStorageLock], monotonic hub lifecycle generations, and per-session read sequence tokens.
 */
internal class SpatialSessionGitWriteCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val onRefreshSessionFiles: (SessionKey, Long?) -> Unit,
    private val onInvalidateFilesRefreshLocked: (SessionKey) -> Boolean = { false },
    private val sessionFilesProvider: (OkHttpHubConnection?) -> SessionFiles? = { conn -> conn?.let(::HubSessionFiles) },
) {
    private val gitWriteJobs = mutableMapOf<SessionKey, Job>()
    private val gitWriteSeq = mutableMapOf<SessionKey, Long>()
    private val gitBranchesJobs = mutableMapOf<SessionKey, Job>()
    private val gitBranchesSeq = mutableMapOf<SessionKey, Long>()
    private val gitStashesJobs = mutableMapOf<SessionKey, Job>()
    private val gitStashesSeq = mutableMapOf<SessionKey, Long>()
    private val gitPrJobs = mutableMapOf<SessionKey, Job>()
    private val gitPrSeq = mutableMapOf<SessionKey, Long>()
    private var demoCommitCounter = 1
    private var demoPrCounter = 429

    /** Cancels all in-flight Git write and inspection jobs on hub teardown; caller MUST hold [hubStorageLock]. */
    fun clearLocked() {
        gitWriteJobs.values.forEach { it.cancel() }
        gitWriteJobs.clear()
        gitWriteSeq.clear()
        gitBranchesJobs.values.forEach { it.cancel() }
        gitBranchesJobs.clear()
        gitBranchesSeq.clear()
        gitStashesJobs.values.forEach { it.cancel() }
        gitStashesJobs.clear()
        gitStashesSeq.clear()
        gitPrJobs.values.forEach { it.cancel() }
        gitPrJobs.clear()
        gitPrSeq.clear()
    }

    fun dismissFeedback(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            updateSessionFiles(sessionKey) { it.copy(gitWriteFeedback = null) }
        }
    }

    fun stageFiles(
        sessionKey: SessionKey,
        paths: List<String>,
        unstage: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val cleanPaths = paths.map(String::trim).filter(String::isNotEmpty).distinct()
        if (cleanPaths.isEmpty()) return
        runSerializedWrite(
            sessionKey = sessionKey,
            expectedHubGen = expectedHubGen,
            demoMutation = { cur ->
                val status = cur.status ?: return@runSerializedWrite cur
                val nextStatus = SpatialGitWriteModel.demoApplyStage(status, cleanPaths, unstage)
                val diff = SpatialGitWriteModel.reconcileSelectedDiff(cur, nextStatus)
                cur.copy(
                    status = nextStatus,
                    selectedDiffPath = diff.selectedDiffPath,
                    selectedDiffStaged = diff.selectedDiffStaged,
                    selectedDiff = diff.selectedDiff,
                    gitWriteBusy = false,
                    gitWriteFeedback = null,
                )
            },
            liveCall = { filesApi, cwd ->
                filesApi.stage(sessionKey.machineId, cwd, cleanPaths, unstage)
            },
            onLiveSuccess = { cur, result, _ ->
                applyWriteResult(cur, result, noticeKind = null)
            },
            afterLiveSuccess = { result, _, scheduleRefresh ->
                if (result.status == null) scheduleRefresh()
            },
        )
    }

    fun stageAll(sessionKey: SessionKey, unstage: Boolean, expectedHubGen: Long? = null) {
        val targetPaths = synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val files = state.value.sessionFilesBySession[sessionKey]?.status?.files.orEmpty()
            if (unstage) {
                files.filter { SpatialGitWriteModel.stageState(it) != SpatialGitStageState.None }.map { it.path }
            } else {
                files.filter { SpatialGitWriteModel.stageState(it) != SpatialGitStageState.All }.map { it.path }
            }
        }
        stageFiles(sessionKey, targetPaths, unstage = unstage, expectedHubGen = expectedHubGen)
    }

    fun commitChanges(sessionKey: SessionKey, message: String, expectedHubGen: Long? = null) {
        val clean = SpatialGitWriteModel.sanitizeCommitMessage(message)
        if (clean.isEmpty()) return
        runSerializedWrite(
            sessionKey = sessionKey,
            expectedHubGen = expectedHubGen,
            demoMutation = { cur ->
                val status = cur.status ?: return@runSerializedWrite cur
                if (SpatialGitWriteModel.stagedFileCount(status) == 0) {
                    return@runSerializedWrite cur.copy(
                        gitWriteBusy = false,
                        gitWriteFeedback = SpatialGitWriteFeedback(errorCode = SessionGitWriteErrorCode.GIT_NOTHING_STAGED),
                    )
                }
                val (nextStatus, commit) = SpatialGitWriteModel.demoApplyCommit(status, clean, demoCommitCounter++)
                val diff = SpatialGitWriteModel.reconcileSelectedDiff(cur, nextStatus)
                cur.copy(
                    status = nextStatus,
                    commits = nextStatus.commits,
                    selectedDiffPath = diff.selectedDiffPath,
                    selectedDiffStaged = diff.selectedDiffStaged,
                    selectedDiff = diff.selectedDiff,
                    gitWriteBusy = false,
                    gitWriteFeedback = SpatialGitWriteFeedback(
                        noticeKind = SpatialGitWriteNoticeKind.Committed,
                        detail = commit.short,
                    ),
                )
            },
            liveCall = { filesApi, cwd ->
                filesApi.commit(sessionKey.machineId, cwd, clean)
            },
            onLiveSuccess = { cur, result, _ ->
                applyWriteResult(
                    cur = cur,
                    result = result,
                    noticeKind = SpatialGitWriteNoticeKind.Committed,
                    detailOverride = result.commit?.short?.takeIf(String::isNotBlank),
                )
            },
            afterLiveSuccess = { result, _, scheduleRefresh ->
                if (result.status == null) scheduleRefresh()
            },
        )
    }

    fun pullBranch(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        runSerializedWrite(
            sessionKey = sessionKey,
            expectedHubGen = expectedHubGen,
            refreshStatusOnFailure = true,
            demoMutation = { cur ->
                val status = cur.status ?: return@runSerializedWrite cur
                val updated = status.behind > 0
                val nextStatus = status.copy(behind = 0)
                cur.copy(
                    status = nextStatus,
                    selectedDiffPath = if (updated) null else cur.selectedDiffPath,
                    selectedDiffStaged = if (updated) false else cur.selectedDiffStaged,
                    selectedDiff = if (updated) null else cur.selectedDiff,
                    gitWriteBusy = false,
                    gitWriteFeedback = SpatialGitWriteFeedback(
                        noticeKind = if (updated) SpatialGitWriteNoticeKind.Pulled else SpatialGitWriteNoticeKind.PullUpToDate,
                    ),
                )
            },
            liveCall = { filesApi, cwd ->
                filesApi.pull(sessionKey.machineId, cwd)
            },
            onLiveSuccess = { cur, pulled, _ ->
                val status = pulled.status
                val diff = if (pulled.updated) {
                    SpatialGitWriteModel.ReconciledDiff(null, false, null)
                } else {
                    SpatialGitWriteModel.reconcileSelectedDiff(cur, status)
                }
                cur.copy(
                    status = status,
                    commits = status.commits.takeIf { it.isNotEmpty() } ?: cur.commits,
                    selectedDiffPath = diff.selectedDiffPath,
                    selectedDiffStaged = diff.selectedDiffStaged,
                    selectedDiff = diff.selectedDiff,
                    gitWriteBusy = false,
                    gitWriteFeedback = SpatialGitWriteFeedback(
                        noticeKind = if (pulled.updated) SpatialGitWriteNoticeKind.Pulled else SpatialGitWriteNoticeKind.PullUpToDate,
                    ),
                )
            },
        )
    }

    fun pushBranch(sessionKey: SessionKey, setUpstream: Boolean = false, expectedHubGen: Long? = null) {
        var shouldRefreshPrAfter = false
        runSerializedWrite(
            sessionKey = sessionKey,
            expectedHubGen = expectedHubGen,
            demoMutation = { cur ->
                val status = cur.status ?: return@runSerializedWrite cur
                val branch = status.branch.orEmpty().ifBlank { "main" }
                val nextUpstream = if (setUpstream || status.upstream.isNullOrBlank() || status.gone) {
                    "origin/$branch"
                } else {
                    status.upstream
                }
                cur.copy(
                    status = status.copy(upstream = nextUpstream, ahead = 0, gone = false),
                    gitWriteBusy = false,
                    gitWriteFeedback = SpatialGitWriteFeedback(noticeKind = SpatialGitWriteNoticeKind.Pushed),
                )
            },
            liveCall = { filesApi, cwd ->
                filesApi.push(sessionKey.machineId, cwd, setUpstream = setUpstream)
            },
            onLiveSuccess = { cur, result, _ ->
                shouldRefreshPrAfter = cur.gitPullRequestLoaded
                applyWriteResult(
                    cur = cur,
                    result = result,
                    noticeKind = SpatialGitWriteNoticeKind.Pushed,
                )
            },
            afterLiveSuccess = { result, hubGen, scheduleRefresh ->
                if (result.status == null) scheduleRefresh()
                if (shouldRefreshPrAfter) {
                    loadPullRequest(sessionKey, expectedHubGen = hubGen)
                }
            },
        )
    }

    fun loadBranches(
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
        preserveWriteFeedback: Boolean = false,
    ) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val filesApi: SessionFiles?
        val demo: DemoHub?
        val scope: CoroutineScope
        val cwd: String
        val seq: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            filesApi = if (demo != null && connection == null) null else sessionFilesProvider(connection)
            scope = activeScopeLocked() ?: defaultScope
            cwd = state.value.sessions.firstOrNull { it.key == sessionKey }?.cwd.orEmpty().trim()
            gitBranchesJobs.remove(sessionKey)?.cancel()
            seq = (gitBranchesSeq[sessionKey] ?: 0L) + 1L
            gitBranchesSeq[sessionKey] = seq
            updateSessionFiles(sessionKey) { it.copy(gitBranchesLoading = true) }
        }

        if (demo != null && connection == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || gitBranchesSeq[sessionKey] != seq) return
                updateSessionFiles(sessionKey) { cur ->
                    val branch = cur.status?.branch?.takeIf(String::isNotBlank) ?: "main"
                    val existing = cur.gitBranches
                    val demoSet = SpatialGitWriteModel.demoBranches(branch)
                    cur.copy(
                        gitBranches = if (existing.isNotEmpty()) existing else demoSet.branches,
                        gitDefaultBranch = cur.gitDefaultBranch ?: demoSet.defaultBranch,
                        gitBranchesLoading = false,
                        gitBranchesLoaded = true,
                    )
                }
            }
            return
        }

        if (filesApi == null || cwd.isBlank()) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || gitBranchesSeq[sessionKey] != seq) return
                updateSessionFiles(sessionKey) { it.copy(gitBranchesLoading = false) }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching { filesApi.branches(sessionKey.machineId, cwd) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                if (gitBranchesSeq[sessionKey] != seq) return@launch
                result.onSuccess { answer ->
                    updateSessionFiles(sessionKey) { cur ->
                        cur.copy(
                            gitBranches = answer.branches,
                            gitDefaultBranch = answer.defaultBranch,
                            gitBranchesLoading = false,
                            gitBranchesLoaded = true,
                        )
                    }
                }.onFailure { failure ->
                    updateSessionFiles(sessionKey) { cur ->
                        cur.copy(
                            gitBranchesLoading = false,
                            gitWriteFeedback = if (preserveWriteFeedback && cur.gitWriteFeedback != null) {
                                cur.gitWriteFeedback
                            } else {
                                SpatialGitWriteModel.classifyFailure(
                                    failure,
                                    state.value.selectedLanguageTag,
                                )
                            },
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && gitBranchesSeq[sessionKey] == seq) {
                gitBranchesJobs[sessionKey] = job
            } else {
                job.cancel()
            }
        }
    }

    fun switchOrCreateBranch(
        sessionKey: SessionKey,
        branch: String,
        create: Boolean = false,
        from: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanBranch = branch.trim()
        if (create && !SpatialGitWriteModel.isValidBranchName(cleanBranch)) return
        if (!create && cleanBranch.isEmpty()) return
        runSerializedWrite(
            sessionKey = sessionKey,
            expectedHubGen = expectedHubGen,
            refreshStatusOnFailure = true,
            demoMutation = { cur ->
                val status = cur.status ?: return@runSerializedWrite cur
                gitPrJobs.remove(sessionKey)?.cancel()
                gitPrSeq[sessionKey] = (gitPrSeq[sessionKey] ?: 0L) + 1L
                val baseBranches = cur.gitBranches.ifEmpty {
                    SpatialGitWriteModel.demoBranches(status.branch.orEmpty().ifBlank { "main" }).branches
                }
                val alreadyExists = baseBranches.any { !it.remote && it.name == cleanBranch }
                val updatedBranches = baseBranches.map { it.copy(current = !it.remote && it.name == cleanBranch) } +
                    if (create && !alreadyExists) {
                        listOf(
                            SessionGitBranch(
                                name = cleanBranch,
                                remote = false,
                                current = true,
                                hash = status.head?.short.orEmpty().ifBlank { "d5906761" },
                                subject = status.head?.subject.orEmpty(),
                                date = "2026-12-20",
                            ),
                        )
                    } else {
                        emptyList()
                    }
                cur.copy(
                    status = status.copy(
                        branch = cleanBranch,
                        upstream = if (create) null else "origin/$cleanBranch",
                        ahead = if (create) 0 else status.ahead,
                        behind = 0,
                        gone = false,
                    ),
                    selectedDiffPath = null,
                    selectedDiffStaged = false,
                    selectedDiff = null,
                    gitBranches = updatedBranches,
                    gitBranchesLoaded = true,
                    gitPullRequest = null,
                    gitPullRequestLoading = false,
                    gitPullRequestLoaded = false,
                    gitPullRequestError = null,
                    gitWriteBusy = false,
                    gitWriteFeedback = SpatialGitWriteFeedback(
                        noticeKind = if (create) SpatialGitWriteNoticeKind.CreatedBranch else SpatialGitWriteNoticeKind.SwitchedBranch,
                        detail = cleanBranch,
                    ),
                )
            },
            liveCall = { filesApi, cwd ->
                filesApi.switchBranch(sessionKey.machineId, cwd, cleanBranch, create = create, from = from)
            },
            onLiveSuccess = { cur, result, _ ->
                gitPrJobs.remove(sessionKey)?.cancel()
                gitPrSeq[sessionKey] = (gitPrSeq[sessionKey] ?: 0L) + 1L
                applyWriteResult(
                    cur = cur.copy(
                        selectedDiffPath = null,
                        selectedDiffStaged = false,
                        selectedDiff = null,
                        gitPullRequest = null,
                        gitPullRequestLoading = false,
                        gitPullRequestLoaded = false,
                        gitPullRequestError = null,
                    ),
                    result = result,
                    noticeKind = if (create) SpatialGitWriteNoticeKind.CreatedBranch else SpatialGitWriteNoticeKind.SwitchedBranch,
                    detailOverride = cleanBranch,
                )
            },
            afterLiveSuccess = { result, hubGen, scheduleRefresh ->
                if (result.status == null) scheduleRefresh()
                loadBranches(sessionKey, expectedHubGen = hubGen, preserveWriteFeedback = true)
            },
        )
    }

    fun loadStashes(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val filesApi: SessionFiles?
        val demo: DemoHub?
        val scope: CoroutineScope
        val cwd: String
        val seq: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            filesApi = if (demo != null && connection == null) null else sessionFilesProvider(connection)
            scope = activeScopeLocked() ?: defaultScope
            cwd = state.value.sessions.firstOrNull { it.key == sessionKey }?.cwd.orEmpty().trim()
            gitStashesJobs.remove(sessionKey)?.cancel()
            seq = (gitStashesSeq[sessionKey] ?: 0L) + 1L
            gitStashesSeq[sessionKey] = seq
            updateSessionFiles(sessionKey) { it.copy(gitStashesLoading = true) }
        }

        if (demo != null && connection == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || gitStashesSeq[sessionKey] != seq) return
                updateSessionFiles(sessionKey) { cur ->
                    cur.copy(
                        gitStashes = if (cur.gitStashesLoaded) cur.gitStashes else SpatialGitWriteModel.demoStashes(),
                        gitStashesLoading = false,
                        gitStashesLoaded = true,
                    )
                }
            }
            return
        }

        if (filesApi == null || cwd.isBlank()) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || gitStashesSeq[sessionKey] != seq) return
                updateSessionFiles(sessionKey) { it.copy(gitStashesLoading = false) }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                filesApi.stash(sessionKey.machineId, cwd, SessionGitStashRequest(op = SessionGitStashOp.LIST))
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                if (gitStashesSeq[sessionKey] != seq) return@launch
                result.onSuccess { answer ->
                    updateSessionFiles(sessionKey) { cur ->
                        cur.copy(
                            gitStashes = answer.stashes,
                            gitStashesLoading = false,
                            gitStashesLoaded = true,
                        )
                    }
                }.onFailure { failure ->
                    updateSessionFiles(sessionKey) { cur ->
                        cur.copy(
                            gitStashesLoading = false,
                            gitWriteFeedback = SpatialGitWriteModel.classifyFailure(
                                failure,
                                state.value.selectedLanguageTag,
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && gitStashesSeq[sessionKey] == seq) {
                gitStashesJobs[sessionKey] = job
            } else {
                job.cancel()
            }
        }
    }

    fun pushStash(
        sessionKey: SessionKey,
        message: String? = null,
        includeUntracked: Boolean = true,
        expectedHubGen: Long? = null,
    ) {
        val cleanMsg = message?.trim()?.take(200)?.takeIf(String::isNotEmpty)
        runSerializedWrite(
            sessionKey = sessionKey,
            expectedHubGen = expectedHubGen,
            refreshStatusOnFailure = true,
            demoMutation = { cur ->
                val status = cur.status ?: return@runSerializedWrite cur
                gitStashesJobs.remove(sessionKey)?.cancel()
                gitStashesSeq[sessionKey] = (gitStashesSeq[sessionKey] ?: 0L) + 1L
                val existing = if (cur.gitStashesLoaded) cur.gitStashes else SpatialGitWriteModel.demoStashes()
                val newEntry = SessionGitStashEntry(
                    index = 0,
                    oid = String.format(java.util.Locale.ROOT, "f00d%036x", existing.size + 1),
                    message = cleanMsg ?: "WIP on ${status.branch.orEmpty().ifBlank { "HEAD" }}",
                    date = "2026-12-20",
                )
                val reindexed = listOf(newEntry) + existing.mapIndexed { idx, e -> e.copy(index = idx + 1) }
                cur.copy(
                    status = status.copy(files = emptyList(), stashes = reindexed.size),
                    gitStashes = reindexed,
                    gitStashesLoading = false,
                    gitStashesLoaded = true,
                    selectedDiffPath = null,
                    selectedDiffStaged = false,
                    selectedDiff = null,
                    gitWriteBusy = false,
                    gitWriteFeedback = SpatialGitWriteFeedback(noticeKind = SpatialGitWriteNoticeKind.Stashed),
                )
            },
            liveCall = { filesApi, cwd ->
                filesApi.stash(
                    sessionKey.machineId,
                    cwd,
                    SessionGitStashRequest(
                        op = SessionGitStashOp.PUSH,
                        message = cleanMsg,
                        untracked = includeUntracked,
                    ),
                )
            },
            onLiveSuccess = { cur, result, _ ->
                gitStashesJobs.remove(sessionKey)?.cancel()
                gitStashesSeq[sessionKey] = (gitStashesSeq[sessionKey] ?: 0L) + 1L
                applyWriteResult(
                    cur = cur.copy(
                        gitStashes = result.stashes,
                        gitStashesLoading = false,
                        gitStashesLoaded = true,
                    ),
                    result = result,
                    noticeKind = SpatialGitWriteNoticeKind.Stashed,
                )
            },
            afterLiveSuccess = { result, _, scheduleRefresh ->
                if (result.status == null) scheduleRefresh()
            },
        )
    }

    fun mutateStash(
        sessionKey: SessionKey,
        entry: SessionGitStashEntry,
        op: SessionGitStashOp,
        expectedHubGen: Long? = null,
    ) {
        if (op !in setOf(SessionGitStashOp.APPLY, SessionGitStashOp.POP, SessionGitStashOp.DROP)) return
        if (!entry.hasIdentity || entry.index < 0) {
            synchronized(hubStorageLock) {
                if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
                updateSessionFiles(sessionKey) {
                    it.copy(
                        gitWriteFeedback = SpatialGitWriteFeedback(
                            errorCode = SessionGitWriteErrorCode.GIT_STASH_UNSUPPORTED,
                        ),
                    )
                }
            }
            return
        }
        val noticeKind = when (op) {
            SessionGitStashOp.APPLY -> SpatialGitWriteNoticeKind.AppliedStash
            SessionGitStashOp.POP -> SpatialGitWriteNoticeKind.PoppedStash
            SessionGitStashOp.DROP -> SpatialGitWriteNoticeKind.DroppedStash
            else -> SpatialGitWriteNoticeKind.AppliedStash
        }
        runSerializedWrite(
            sessionKey = sessionKey,
            expectedHubGen = expectedHubGen,
            refreshStatusOnFailure = true,
            demoMutation = { cur ->
                gitStashesJobs.remove(sessionKey)?.cancel()
                gitStashesSeq[sessionKey] = (gitStashesSeq[sessionKey] ?: 0L) + 1L
                val existing = if (cur.gitStashesLoaded) cur.gitStashes else SpatialGitWriteModel.demoStashes()
                val nextStashes = if (op == SessionGitStashOp.APPLY) {
                    existing
                } else {
                    existing.filterNot { it.oid == entry.oid && it.index == entry.index }
                        .mapIndexed { idx, item -> item.copy(index = idx) }
                }
                cur.copy(
                    status = cur.status?.copy(stashes = nextStashes.size),
                    selectedDiffPath = if (op != SessionGitStashOp.DROP) null else cur.selectedDiffPath,
                    selectedDiffStaged = if (op != SessionGitStashOp.DROP) false else cur.selectedDiffStaged,
                    selectedDiff = if (op != SessionGitStashOp.DROP) null else cur.selectedDiff,
                    gitStashes = nextStashes,
                    gitStashesLoading = false,
                    gitStashesLoaded = true,
                    gitWriteBusy = false,
                    gitWriteFeedback = SpatialGitWriteFeedback(noticeKind = noticeKind),
                )
            },
            liveCall = { filesApi, cwd ->
                filesApi.stash(
                    sessionKey.machineId,
                    cwd,
                    SessionGitStashRequest(op = op, index = entry.index, oid = entry.oid),
                )
            },
            onLiveSuccess = { cur, result, _ ->
                gitStashesJobs.remove(sessionKey)?.cancel()
                gitStashesSeq[sessionKey] = (gitStashesSeq[sessionKey] ?: 0L) + 1L
                applyWriteResult(
                    cur = cur.copy(
                        selectedDiffPath = if (op != SessionGitStashOp.DROP) null else cur.selectedDiffPath,
                        selectedDiffStaged = if (op != SessionGitStashOp.DROP) false else cur.selectedDiffStaged,
                        selectedDiff = if (op != SessionGitStashOp.DROP) null else cur.selectedDiff,
                        gitStashes = result.stashes,
                        gitStashesLoading = false,
                        gitStashesLoaded = true,
                    ),
                    result = result,
                    noticeKind = noticeKind,
                )
            },
            afterLiveSuccess = { result, _, scheduleRefresh ->
                if (result.status == null) scheduleRefresh()
            },
        )
    }

    fun loadPullRequest(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val filesApi: SessionFiles?
        val demo: DemoHub?
        val scope: CoroutineScope
        val cwd: String
        val seq: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            filesApi = if (demo != null && connection == null) null else sessionFilesProvider(connection)
            scope = activeScopeLocked() ?: defaultScope
            cwd = state.value.sessions.firstOrNull { it.key == sessionKey }?.cwd.orEmpty().trim()
            gitPrJobs.remove(sessionKey)?.cancel()
            seq = (gitPrSeq[sessionKey] ?: 0L) + 1L
            gitPrSeq[sessionKey] = seq
            updateSessionFiles(sessionKey) { it.copy(gitPullRequestLoading = true, gitPullRequestError = null) }
        }

        if (demo != null && connection == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || gitPrSeq[sessionKey] != seq) return
                updateSessionFiles(sessionKey) { cur ->
                    val branch = cur.status?.branch?.takeIf(String::isNotBlank) ?: "main"
                    val pr = if (cur.gitPullRequestLoaded) {
                        cur.gitPullRequest
                    } else if (branch == "main") {
                        null
                    } else {
                        SpatialGitWriteModel.demoPullRequest(branch)
                    }
                    cur.copy(
                        gitPullRequest = pr,
                        gitPullRequestLoading = false,
                        gitPullRequestLoaded = true,
                        gitPullRequestError = null,
                    )
                }
            }
            return
        }

        if (filesApi == null || cwd.isBlank()) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || gitPrSeq[sessionKey] != seq) return
                updateSessionFiles(sessionKey) { it.copy(gitPullRequestLoading = false) }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching { filesApi.pullRequest(sessionKey.machineId, cwd) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                if (gitPrSeq[sessionKey] != seq) return@launch
                result.onSuccess { answer ->
                    updateSessionFiles(sessionKey) { cur ->
                        cur.copy(
                            gitPullRequest = answer.pr,
                            gitPullRequestLoading = false,
                            gitPullRequestLoaded = true,
                            gitPullRequestError = null,
                        )
                    }
                }.onFailure { failure ->
                    val classified = SpatialGitWriteModel.classifyFailure(failure, state.value.selectedLanguageTag)
                    if (classified.errorCode == SessionGitWriteErrorCode.GIT_NO_PR) {
                        updateSessionFiles(sessionKey) { cur ->
                            cur.copy(
                                gitPullRequest = null,
                                gitPullRequestLoading = false,
                                gitPullRequestLoaded = true,
                                gitPullRequestError = null,
                            )
                        }
                    } else {
                        updateSessionFiles(sessionKey) { cur ->
                            cur.copy(
                                gitPullRequestLoading = false,
                                gitPullRequestError = classified,
                            )
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && gitPrSeq[sessionKey] == seq) {
                gitPrJobs[sessionKey] = job
            } else {
                job.cancel()
            }
        }
    }

    fun createPullRequest(
        sessionKey: SessionKey,
        title: String,
        body: String = "",
        base: String? = null,
        draft: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val cleanTitle = SpatialGitWriteModel.sanitizePrTitle(title)
        if (cleanTitle.isEmpty()) return
        val cleanBody = SpatialGitWriteModel.sanitizePrBody(body)
        runSerializedWrite(
            sessionKey = sessionKey,
            expectedHubGen = expectedHubGen,
            demoMutation = { cur ->
                gitPrJobs.remove(sessionKey)?.cancel()
                gitPrSeq[sessionKey] = (gitPrSeq[sessionKey] ?: 0L) + 1L
                val branch = cur.status?.branch?.takeIf(String::isNotBlank) ?: "feat/demo"
                val created = SessionGitPullRequest(
                    number = demoPrCounter++,
                    url = "https://github.com/nwverse/persona/pull/${demoPrCounter - 1}",
                    title = cleanTitle,
                    state = SessionGitPullRequestState.OPEN,
                    draft = draft,
                    base = base?.takeIf(String::isNotBlank) ?: cur.gitDefaultBranch ?: "main",
                    head = branch,
                    mergeable = SessionGitMergeableState.MERGEABLE,
                    mergeState = if (draft) SessionGitMergeStateStatus.DRAFT else SessionGitMergeStateStatus.CLEAN,
                    checksState = SessionGitChecksRollupState.PASSING,
                    checksComplete = true,
                )
                cur.copy(
                    gitPullRequest = created,
                    gitPullRequestLoading = false,
                    gitPullRequestLoaded = true,
                    gitPullRequestError = null,
                    gitWriteBusy = false,
                    gitWriteFeedback = SpatialGitWriteFeedback(
                        noticeKind = SpatialGitWriteNoticeKind.CreatedPullRequest,
                        detail = "#${created.number}",
                    ),
                )
            },
            liveCall = { filesApi, cwd ->
                filesApi.createPullRequest(
                    sessionKey.machineId,
                    cwd,
                    SessionGitPrCreateRequest(
                        title = cleanTitle,
                        body = cleanBody,
                        base = base?.trim()?.takeIf(String::isNotEmpty),
                        draft = draft,
                    ),
                )
            },
            onLiveSuccess = { cur, answer, _ ->
                gitPrJobs.remove(sessionKey)?.cancel()
                gitPrSeq[sessionKey] = (gitPrSeq[sessionKey] ?: 0L) + 1L
                cur.copy(
                    gitPullRequest = answer.pr,
                    gitPullRequestLoading = false,
                    gitPullRequestLoaded = true,
                    gitPullRequestError = null,
                    gitWriteBusy = false,
                    gitWriteFeedback = SpatialGitWriteFeedback(
                        noticeKind = SpatialGitWriteNoticeKind.CreatedPullRequest,
                        detail = answer.pr?.let { "#${it.number}" },
                    ),
                )
            },
        )
    }

    fun mergePullRequest(
        sessionKey: SessionKey,
        number: Int,
        method: SessionGitMergeMethod?,
        auto: Boolean = false,
        autoOff: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        if (number <= 0) return
        if (!autoOff && (method == null || method == SessionGitMergeMethod.UNKNOWN)) return
        val noticeKind = when {
            autoOff -> SpatialGitWriteNoticeKind.AutoMergeDisabled
            auto -> SpatialGitWriteNoticeKind.AutoMergeEnabled
            else -> SpatialGitWriteNoticeKind.MergedPullRequest
        }
        runSerializedWrite(
            sessionKey = sessionKey,
            expectedHubGen = expectedHubGen,
            demoMutation = { cur ->
                gitPrJobs.remove(sessionKey)?.cancel()
                gitPrSeq[sessionKey] = (gitPrSeq[sessionKey] ?: 0L) + 1L
                val existing = cur.gitPullRequest ?: return@runSerializedWrite cur.copy(gitWriteBusy = false)
                val updated = when {
                    autoOff -> existing.copy(autoMerge = false)
                    auto -> existing.copy(autoMerge = true)
                    else -> existing.copy(state = SessionGitPullRequestState.MERGED, autoMerge = false)
                }
                cur.copy(
                    gitPullRequest = updated,
                    gitPullRequestLoading = false,
                    gitPullRequestLoaded = true,
                    gitPullRequestError = null,
                    gitWriteBusy = false,
                    gitWriteFeedback = SpatialGitWriteFeedback(
                        noticeKind = noticeKind,
                        detail = "#$number",
                    ),
                )
            },
            liveCall = { filesApi, cwd ->
                filesApi.mergePullRequest(
                    sessionKey.machineId,
                    cwd,
                    SessionGitPrMergeRequest(
                        number = number,
                        method = if (autoOff) null else method,
                        auto = if (autoOff) false else auto,
                        autoOff = autoOff,
                    ),
                )
            },
            onLiveSuccess = { cur, answer, _ ->
                gitPrJobs.remove(sessionKey)?.cancel()
                gitPrSeq[sessionKey] = (gitPrSeq[sessionKey] ?: 0L) + 1L
                cur.copy(
                    gitPullRequest = answer.pr ?: cur.gitPullRequest,
                    gitPullRequestLoading = false,
                    gitPullRequestLoaded = true,
                    gitPullRequestError = null,
                    gitWriteBusy = false,
                    gitWriteFeedback = SpatialGitWriteFeedback(
                        noticeKind = noticeKind,
                        detail = "#$number",
                    ),
                )
            },
        )
    }

    private fun <T> runSerializedWrite(
        sessionKey: SessionKey,
        expectedHubGen: Long?,
        refreshStatusOnFailure: Boolean = false,
        demoMutation: (SpatialSessionFilesState) -> SpatialSessionFilesState,
        liveCall: suspend (SessionFiles, String) -> T,
        onLiveSuccess: (SpatialSessionFilesState, T, Long) -> SpatialSessionFilesState,
        afterLiveSuccess: ((T, Long, () -> Unit) -> Unit)? = null,
    ) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val filesApi: SessionFiles
        val demo: DemoHub?
        val scope: CoroutineScope
        val cwd: String
        val writeSeq: Long
        val cancelledRefresh: Boolean
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (gitWriteJobs[sessionKey]?.isActive == true) return
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            scope = activeScopeLocked() ?: defaultScope
            cwd = state.value.sessions.firstOrNull { it.key == sessionKey }?.cwd.orEmpty().trim()
            if (demo != null && connection == null) {
                if (onInvalidateFilesRefreshLocked(sessionKey)) Unit
                updateSessionFiles(sessionKey, demoMutation)
                return
            }
            filesApi = sessionFilesProvider(connection) ?: return
            if (cwd.isBlank()) return
            cancelledRefresh = onInvalidateFilesRefreshLocked(sessionKey)
            writeSeq = (gitWriteSeq[sessionKey] ?: 0L) + 1L
            gitWriteSeq[sessionKey] = writeSeq
            updateSessionFiles(sessionKey) {
                it.copy(gitWriteBusy = true, gitWriteFeedback = null)
            }
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching { liveCall(filesApi, cwd) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && gitWriteSeq[sessionKey] == writeSeq) {
                        gitWriteJobs.remove(sessionKey)
                        updateSessionFiles(sessionKey) { it.copy(gitWriteBusy = false) }
                    }
                }
                throw err
            }
            var successValue: T? = null
            var succeeded = false
            var cancelledDuringWrite = false
            var shouldRefreshAfterFailure = false
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                if (gitWriteSeq[sessionKey] != writeSeq) return@launch
                gitWriteJobs.remove(sessionKey)
                cancelledDuringWrite = onInvalidateFilesRefreshLocked(sessionKey)
                result.onSuccess { value ->
                    succeeded = true
                    successValue = value
                    updateSessionFiles(sessionKey) { cur -> onLiveSuccess(cur, value, hubGen) }
                }.onFailure { failure ->
                    val classified = SpatialGitWriteModel.classifyFailure(failure, state.value.selectedLanguageTag)
                    shouldRefreshAfterFailure = refreshStatusOnFailure &&
                        !classified.readOnly403 &&
                        !classified.hubUnsupported &&
                        classified.errorCode != SessionGitWriteErrorCode.NODE_OUTDATED
                    updateSessionFiles(sessionKey) { cur ->
                        cur.copy(
                            gitWriteBusy = false,
                            gitWriteFeedback = classified,
                        )
                    }
                }
            }
            var refreshScheduled = false
            val scheduleRefresh: () -> Unit = {
                if (!refreshScheduled) {
                    refreshScheduled = true
                    onRefreshSessionFiles(sessionKey, hubGen)
                }
            }
            if (succeeded && afterLiveSuccess != null) {
                @Suppress("UNCHECKED_CAST")
                afterLiveSuccess.invoke(successValue as T, hubGen, scheduleRefresh)
            }
            if ((cancelledRefresh || cancelledDuringWrite || shouldRefreshAfterFailure) && !refreshScheduled) {
                scheduleRefresh()
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && gitWriteSeq[sessionKey] == writeSeq) {
                if (job.isActive) {
                    gitWriteJobs[sessionKey] = job
                }
            } else {
                job.cancel()
            }
        }
    }

    private fun applyWriteResult(
        cur: SpatialSessionFilesState,
        result: SessionGitWriteResult,
        noticeKind: SpatialGitWriteNoticeKind?,
        detailOverride: String? = null,
    ): SpatialSessionFilesState {
        val nextStatus = result.status ?: cur.status
        val nextCommits = when {
            result.status != null && result.status!!.commits.isNotEmpty() -> result.status!!.commits
            result.commit != null && cur.commits.none { it.hash == result.commit!!.hash } ->
                listOf(result.commit!!) + cur.commits
            else -> cur.commits
        }
        val reconciled = SpatialGitWriteModel.reconcileSelectedDiff(cur, result.status)
        val detail = detailOverride ?: SpatialGitWriteModel.redactOutputDetail(result.output)
        val feedback = if (noticeKind != null || detail != null) {
            SpatialGitWriteFeedback(noticeKind = noticeKind, detail = detail)
        } else {
            null
        }
        return cur.copy(
            status = nextStatus,
            commits = nextCommits,
            selectedDiffPath = reconciled.selectedDiffPath,
            selectedDiffStaged = reconciled.selectedDiffStaged,
            selectedDiff = reconciled.selectedDiff,
            gitStashes = if (result.stashes.isNotEmpty()) result.stashes else cur.gitStashes,
            gitWriteBusy = false,
            gitWriteFeedback = feedback,
        )
    }

    private fun updateSessionFiles(
        sessionKey: SessionKey,
        transform: (SpatialSessionFilesState) -> SpatialSessionFilesState,
    ) {
        state.update { current ->
            val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
            current.copy(
                sessionFilesBySession = current.sessionFilesBySession + (sessionKey to transform(prev)),
            )
        }
    }
}
