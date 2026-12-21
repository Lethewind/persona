package persona.spacepro

import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import javax.xml.parsers.DocumentBuilderFactory
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.cancelChildren
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext
import org.w3c.dom.Element
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.SessionDirectory
import persona.core.contracts.api.SessionFileContent
import persona.core.contracts.api.SessionFiles
import persona.core.contracts.api.SessionGitBranch
import persona.core.contracts.api.SessionGitBranches
import persona.core.contracts.api.SessionGitCommit
import persona.core.contracts.api.SessionGitDiff
import persona.core.contracts.api.SessionGitFile
import persona.core.contracts.api.SessionGitLog
import persona.core.contracts.api.SessionGitMergeMethod
import persona.core.contracts.api.SessionGitMergeStateStatus
import persona.core.contracts.api.SessionGitMergeableState
import persona.core.contracts.api.SessionGitPrCreateRequest
import persona.core.contracts.api.SessionGitPrMergeRequest
import persona.core.contracts.api.SessionGitPull
import persona.core.contracts.api.SessionGitPullRequest
import persona.core.contracts.api.SessionGitPullRequestAnswer
import persona.core.contracts.api.SessionGitPullRequestState
import persona.core.contracts.api.SessionGitShow
import persona.core.contracts.api.SessionGitStashEntry
import persona.core.contracts.api.SessionGitStashOp
import persona.core.contracts.api.SessionGitStashRequest
import persona.core.contracts.api.SessionGitStatus
import persona.core.contracts.api.SessionGitWriteErrorCode
import persona.core.contracts.api.SessionGitWriteResult
import persona.core.demo.DemoHub
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.SpatialGitPrMergeReadiness
import persona.spacepro.state.SpatialGitStageState
import persona.spacepro.state.SpatialGitWriteModel
import persona.spacepro.state.SpatialGitWriteNoticeKind
import persona.spacepro.state.SpatialKnowledgeAndFilesCoordinator
import persona.spacepro.state.SpatialSessionFilesState
import persona.spacepro.state.SpatialSessionGitWriteCoordinator
import persona.spacepro.state.SpatialUiState

class SpaceProWave30SessionGitWritePrTest {

    private val sessionKey = SessionKey("mac-1", "agent-git-1")
    private val validOid = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"

    private fun testSession(cwd: String = "/workspace/repo"): Session = Session(
        machineId = sessionKey.machineId,
        sessionId = sessionKey.sessionId,
        title = "SpacePro Git Agent",
        agent = "codex",
        cwd = cwd,
        state = "idle",
    )

    private fun awaitCondition(timeoutMs: Long = 3_000L, predicate: () -> Boolean) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (predicate()) return
            Thread.sleep(10L)
        }
        assertTrue("Condition not met within ${timeoutMs}ms", predicate())
    }

    private class FakeGitSessionFiles(
        var supportsWrite: Boolean = true,
        var onStatus: suspend () -> SessionGitStatus = {
            SessionGitStatus(isRepo = true, branch = "feat/demo")
        },
        var onDiff: suspend (String, Boolean) -> SessionGitDiff = { path, _ ->
            SessionGitDiff(path = path)
        },
        var onStage: suspend (List<String>, Boolean) -> SessionGitWriteResult = { _, _ ->
            SessionGitWriteResult(status = SessionGitStatus(isRepo = true, branch = "feat/demo"))
        },
        var onCommit: suspend (String) -> SessionGitWriteResult = { msg ->
            SessionGitWriteResult(
                status = SessionGitStatus(isRepo = true, branch = "feat/demo", ahead = 1),
                commit = SessionGitCommit(hash = "1234567890abcdef", short = "12345678", subject = msg),
            )
        },
        var onPull: suspend () -> SessionGitPull = {
            SessionGitPull(status = SessionGitStatus(isRepo = true, branch = "feat/demo", behind = 0), updated = true)
        },
        var onPush: suspend (Boolean) -> SessionGitWriteResult = {
            SessionGitWriteResult(status = SessionGitStatus(isRepo = true, branch = "feat/demo", upstream = "origin/feat/demo", ahead = 0))
        },
        var onBranches: suspend () -> SessionGitBranches = {
            SessionGitBranches(
                defaultBranch = "main",
                branches = listOf(SessionGitBranch(name = "feat/demo", current = true), SessionGitBranch(name = "main")),
            )
        },
        var onSwitchBranch: suspend (String, Boolean, String?) -> SessionGitWriteResult = { branch, _, _ ->
            SessionGitWriteResult(status = SessionGitStatus(isRepo = true, branch = branch))
        },
        var onStash: suspend (SessionGitStashRequest) -> SessionGitWriteResult = {
            SessionGitWriteResult(status = SessionGitStatus(isRepo = true, branch = "feat/demo"), stashes = emptyList())
        },
        var onPullRequest: suspend () -> SessionGitPullRequestAnswer = {
            SessionGitPullRequestAnswer(branch = "feat/demo", pr = null)
        },
        var onCreatePullRequest: suspend (SessionGitPrCreateRequest) -> SessionGitPullRequestAnswer = { req ->
            SessionGitPullRequestAnswer(
                branch = "feat/demo",
                pr = SessionGitPullRequest(
                    number = 77,
                    title = req.title,
                    state = SessionGitPullRequestState.OPEN,
                    draft = req.draft,
                    base = req.base ?: "main",
                    head = "feat/demo",
                    mergeable = SessionGitMergeableState.MERGEABLE,
                    mergeState = SessionGitMergeStateStatus.CLEAN,
                ),
            )
        },
        var onMergePullRequest: suspend (SessionGitPrMergeRequest) -> SessionGitPullRequestAnswer = { req ->
            SessionGitPullRequestAnswer(
                branch = "feat/demo",
                pr = SessionGitPullRequest(
                    number = req.number,
                    title = "Ready PR",
                    state = if (req.auto || req.autoOff) SessionGitPullRequestState.OPEN else SessionGitPullRequestState.MERGED,
                    autoMerge = req.auto && !req.autoOff,
                ),
            )
        },
    ) : SessionFiles {
        override fun writesGit(machineId: String): Boolean = supportsWrite
        override suspend fun directory(machineId: String, cwd: String, path: String): SessionDirectory =
            SessionDirectory(path = path)
        override suspend fun file(machineId: String, cwd: String, path: String): SessionFileContent =
            SessionFileContent(path = path, name = "f")
        override suspend fun status(machineId: String, cwd: String): SessionGitStatus =
            onStatus()
        override suspend fun diff(machineId: String, cwd: String, path: String, staged: Boolean): SessionGitDiff =
            onDiff(path, staged)
        override suspend fun log(machineId: String, cwd: String, skip: Int, limit: Int): SessionGitLog =
            SessionGitLog()
        override suspend fun show(machineId: String, cwd: String, hash: String): SessionGitShow =
            throw UnsupportedOperationException("show")
        override suspend fun stage(machineId: String, cwd: String, paths: List<String>, unstage: Boolean): SessionGitWriteResult =
            onStage(paths, unstage)
        override suspend fun commit(machineId: String, cwd: String, message: String): SessionGitWriteResult =
            onCommit(message)
        override suspend fun pull(machineId: String, cwd: String): SessionGitPull =
            onPull()
        override suspend fun push(machineId: String, cwd: String, setUpstream: Boolean): SessionGitWriteResult =
            onPush(setUpstream)
        override suspend fun branches(machineId: String, cwd: String): SessionGitBranches =
            onBranches()
        override suspend fun switchBranch(machineId: String, cwd: String, branch: String, create: Boolean, from: String?): SessionGitWriteResult =
            onSwitchBranch(branch, create, from)
        override suspend fun stash(machineId: String, cwd: String, request: SessionGitStashRequest): SessionGitWriteResult =
            onStash(request)
        override suspend fun pullRequest(machineId: String, cwd: String): SessionGitPullRequestAnswer =
            onPullRequest()
        override suspend fun createPullRequest(machineId: String, cwd: String, request: SessionGitPrCreateRequest): SessionGitPullRequestAnswer =
            onCreatePullRequest(request)
        override suspend fun mergePullRequest(machineId: String, cwd: String, request: SessionGitPrMergeRequest): SessionGitPullRequestAnswer =
            onMergePullRequest(request)
    }

    @Test
    fun gitWriteModelValidatesBranchesReadinessConflictFilesRedactionAndErrors() {
        val stagedOnly = SessionGitFile(path = "a.kt", index = "M", worktree = ".")
        val partial = SessionGitFile(path = "b.kt", index = "M", worktree = "M")
        val unstaged = SessionGitFile(path = "c.kt", index = ".", worktree = "M")
        val untracked = SessionGitFile(path = "d.kt", index = "?", worktree = "?")

        assertEquals(SpatialGitStageState.All, SpatialGitWriteModel.stageState(stagedOnly))
        assertEquals(SpatialGitStageState.Partial, SpatialGitWriteModel.stageState(partial))
        assertEquals(SpatialGitStageState.None, SpatialGitWriteModel.stageState(unstaged))
        assertEquals(SpatialGitStageState.None, SpatialGitWriteModel.stageState(untracked))

        val status = SessionGitStatus(
            isRepo = true,
            branch = "feat/wave30",
            upstream = "origin/feat/wave30",
            ahead = 1,
            files = listOf(stagedOnly, partial, unstaged, untracked),
        )
        assertEquals(2, SpatialGitWriteModel.stagedFileCount(status))
        assertFalse(SpatialGitWriteModel.allFilesStaged(status))
        assertTrue(SpatialGitWriteModel.canPush(status))
        assertFalse(SpatialGitWriteModel.needsSetUpstream(status))
        assertFalse(SpatialGitWriteModel.canCreatePullRequest(status))
        assertTrue(SpatialGitWriteModel.canCreatePullRequest(status.copy(ahead = 0)))
        assertTrue(SpatialGitWriteModel.needsSetUpstream(status.copy(upstream = null)))
        assertTrue(SpatialGitWriteModel.needsSetUpstream(status.copy(gone = true)))

        assertTrue(SpatialGitWriteModel.isValidBranchName("feat/wave-30_pr.1"))
        assertFalse(SpatialGitWriteModel.isValidBranchName(""))
        assertFalse(SpatialGitWriteModel.isValidBranchName("-bad"))
        assertFalse(SpatialGitWriteModel.isValidBranchName("a..b"))
        assertFalse(SpatialGitWriteModel.isValidBranchName("a//b"))
        assertFalse(SpatialGitWriteModel.isValidBranchName("/leading"))
        assertFalse(SpatialGitWriteModel.isValidBranchName("trailing/"))
        assertFalse(SpatialGitWriteModel.isValidBranchName("foo.lock"))
        assertFalse(SpatialGitWriteModel.isValidBranchName("has space"))

        assertEquals("feature/x", SpatialGitWriteModel.switchBranchTarget("origin/feature/x", remote = true))
        assertEquals("main", SpatialGitWriteModel.switchBranchTarget("upstream/main", remote = true))
        assertEquals("feat/local", SpatialGitWriteModel.switchBranchTarget("feat/local", remote = false))

        val basePr = SessionGitPullRequest(number = 10, state = SessionGitPullRequestState.OPEN)
        assertEquals(SpatialGitPrMergeReadiness.NotReady, SpatialGitWriteModel.mergeReadiness(basePr.copy(draft = true)))
        assertEquals(SpatialGitPrMergeReadiness.NotReady, SpatialGitWriteModel.mergeReadiness(basePr.copy(state = SessionGitPullRequestState.MERGED)))
        assertEquals(
            SpatialGitPrMergeReadiness.Conflict,
            SpatialGitWriteModel.mergeReadiness(basePr.copy(mergeable = SessionGitMergeableState.CONFLICTING)),
        )
        assertEquals(
            SpatialGitPrMergeReadiness.Now,
            SpatialGitWriteModel.mergeReadiness(basePr.copy(mergeState = SessionGitMergeStateStatus.CLEAN)),
        )
        assertEquals(
            SpatialGitPrMergeReadiness.Later,
            SpatialGitWriteModel.mergeReadiness(basePr.copy(mergeState = SessionGitMergeStateStatus.BLOCKED)),
        )

        // Credential redaction & surrogate-safe output truncation.
        val secretOut = "Hook failed for https://hub.example.com/?token=super_secret_token_987654"
        val redacted = SpatialGitWriteModel.redactOutputDetail(secretOut)!!
        assertFalse(redacted.contains("super_secret_token_987654"))

        // Surrogate pair (U+1F680) straddling the 400-char truncation boundary must not split.
        val straddlingEmoji = "x".repeat(399) + "\uD83D\uDE80" + "tail"
        val truncated = SpatialGitWriteModel.redactOutputDetail(straddlingEmoji)!!
        assertTrue(truncated.endsWith("…"))
        assertEquals(400, truncated.length)
        assertFalse(Character.isHighSurrogate(truncated[truncated.length - 2]))

        // Conflict files parsing: both nested `data.files` and hub-flattened top-level `files`.
        val nestedConflictBody = """{"code":"git_conflict","data":{"files":["a.kt","b.kt"]}}"""
        assertEquals(listOf("a.kt", "b.kt"), SpatialGitWriteModel.parseConflictFiles(nestedConflictBody))
        val topLevelConflictBody = """{"code":"git_conflict","files":["top1.kt","top2.kt"]}"""
        assertEquals(listOf("top1.kt", "top2.kt"), SpatialGitWriteModel.parseConflictFiles(topLevelConflictBody))

        val readOnly = SpatialGitWriteModel.classifyFailure(HubFailure(HubError.Server, status = 403), "en")
        assertTrue(readOnly.readOnly403)
        for (unsupportedStatus in listOf(404, 405, 501)) {
            val unsupported = SpatialGitWriteModel.classifyFailure(
                HubFailure(HubError.Server, status = unsupportedStatus),
                "en",
            )
            assertTrue("Expected hubUnsupported for HTTP $unsupportedStatus", unsupported.hubUnsupported)
        }
        val outdatedByMsg = SpatialGitWriteModel.classifyFailure(
            HubFailure(HubError.Server, status = 409, message = "unknown method git.commit"),
            "en",
        )
        assertEquals(SessionGitWriteErrorCode.NODE_OUTDATED, outdatedByMsg.errorCode)
        val outdatedByCode = SpatialGitWriteModel.classifyFailure(
            HubFailure(HubError.Server, status = 409, code = "node_outdated"),
            "en",
        )
        assertEquals(SessionGitWriteErrorCode.NODE_OUTDATED, outdatedByCode.errorCode)
        val coded = SpatialGitWriteModel.classifyFailure(
            HubFailure(HubError.Server, status = 409, code = "git_conflict", body = nestedConflictBody),
            "en",
        )
        assertEquals(SessionGitWriteErrorCode.GIT_CONFLICT, coded.errorCode)
        assertEquals(listOf("a.kt", "b.kt"), coded.conflictFiles)
        val unknownCode = SpatialGitWriteModel.classifyFailure(
            HubFailure(HubError.Server, status = 422, code = "custom_git_err", message = "custom failure"),
            "en",
        )
        assertNull(unknownCode.errorCode)
        assertEquals("custom failure", unknownCode.detail)
        assertNotNull(unknownCode.errorRaw)
        val nonHub = SpatialGitWriteModel.classifyFailure(IllegalStateException("local failure"), "en")
        assertNull(nonHub.errorCode)
        assertFalse(nonHub.readOnly403)
        assertFalse(nonHub.hubUnsupported)
        assertNotNull(nonHub.errorRaw)
    }

    @Test
    fun coordinatorSerializesWritesEnforcesStashIdentityFencesGensAndCancelsOnClear() = runBlocking {
        val lock = Any()
        val state = MutableStateFlow(
            SpatialUiState(
                sessions = listOf(testSession("/workspace/repo")),
                sessionFilesBySession = mapOf(
                    sessionKey to SpatialSessionFilesState(
                        status = SessionGitStatus(
                            isRepo = true,
                            branch = "feat/demo",
                            upstream = null,
                            ahead = 1,
                            files = listOf(SessionGitFile(path = "Main.kt", index = "M", worktree = ".")),
                        ),
                        gitWriteSupported = true,
                    ),
                ),
            ),
        )
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val hubGen = AtomicLong(1L)
        val commitGate = CompletableDeferred<Unit>()
        val commitStarted = CountDownLatch(1)
        val pushCalls = AtomicInteger(0)
        val prLoadCalls = AtomicInteger(0)
        val cancelStarted = CountDownLatch(1)
        val cancelObserved = CountDownLatch(1)
        var prReturnsNoPr = true

        val fakeFiles = FakeGitSessionFiles(
            onCommit = { msg ->
                commitStarted.countDown()
                commitGate.await()
                SessionGitWriteResult(
                    status = SessionGitStatus(isRepo = true, branch = "feat/demo", ahead = 2),
                    commit = SessionGitCommit(hash = "abcdef1234567890", short = "abcdef12", subject = msg),
                )
            },
            onPush = { setUpstream ->
                pushCalls.incrementAndGet()
                assertTrue(setUpstream)
                SessionGitWriteResult(
                    status = SessionGitStatus(isRepo = true, branch = "feat/demo", upstream = "origin/feat/demo", ahead = 0),
                )
            },
            onPullRequest = {
                prLoadCalls.incrementAndGet()
                if (prReturnsNoPr) {
                    throw HubFailure(HubError.Server, status = 404, code = "git_no_pr", retryable = false)
                }
                SessionGitPullRequestAnswer(
                    branch = "feat/demo",
                    pr = SessionGitPullRequest(number = 88, title = "Wave 30 PR", state = SessionGitPullRequestState.OPEN),
                )
            },
            onPull = {
                cancelStarted.countDown()
                try {
                    CompletableDeferred<Unit>().await()
                } finally {
                    cancelObserved.countDown()
                }
                SessionGitPull(status = SessionGitStatus(isRepo = true, branch = "feat/demo"))
            },
        )

        val coordinator = SpatialSessionGitWriteCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { hubGen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            onRefreshSessionFiles = { _, _ -> },
            sessionFilesProvider = { fakeFiles },
        )

        try {
            // Stale expectedHubGen call is ignored.
            coordinator.commitChanges(sessionKey, "stale", expectedHubGen = 99L)
            assertFalse(state.value.sessionFilesBySession[sessionKey]!!.gitWriteBusy)

            // Write serialization: while commit is in flight, push is ignored.
            coordinator.commitChanges(sessionKey, "feat: wave 30", expectedHubGen = 1L)
            assertTrue(commitStarted.await(2, TimeUnit.SECONDS))
            assertTrue(state.value.sessionFilesBySession[sessionKey]!!.gitWriteBusy)
            coordinator.pushBranch(sessionKey, setUpstream = true, expectedHubGen = 1L)
            assertEquals(0, pushCalls.get())
            commitGate.complete(Unit)
            awaitCondition { !state.value.sessionFilesBySession[sessionKey]!!.gitWriteBusy }
            assertEquals(
                SpatialGitWriteNoticeKind.Committed,
                state.value.sessionFilesBySession[sessionKey]!!.gitWriteFeedback?.noticeKind,
            )

            // GIT_NO_PR sets loaded=true with null PR and no error.
            coordinator.loadPullRequest(sessionKey, expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]!!.gitPullRequestLoaded }
            assertNull(state.value.sessionFilesBySession[sessionKey]!!.gitPullRequest)
            assertNull(state.value.sessionFilesBySession[sessionKey]!!.gitPullRequestError)
            assertEquals(1, prLoadCalls.get())

            // Push refreshes PR when PR was already loaded.
            prReturnsNoPr = false
            coordinator.pushBranch(sessionKey, setUpstream = true, expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]!!.gitPullRequest?.number == 88 }
            assertEquals(1, pushCalls.get())
            assertEquals(2, prLoadCalls.get())

            // Stash identity guard refuses entry missing verified SHA without touching transport.
            coordinator.mutateStash(
                sessionKey = sessionKey,
                entry = SessionGitStashEntry(index = 0, oid = null, message = "legacy"),
                op = SessionGitStashOp.DROP,
                expectedHubGen = 1L,
            )
            assertEquals(
                SessionGitWriteErrorCode.GIT_STASH_UNSUPPORTED,
                state.value.sessionFilesBySession[sessionKey]!!.gitWriteFeedback?.errorCode,
            )

            // Merge PR updates state cleanly.
            coordinator.mergePullRequest(sessionKey, number = 88, method = SessionGitMergeMethod.SQUASH, expectedHubGen = 1L)
            awaitCondition {
                state.value.sessionFilesBySession[sessionKey]!!.gitPullRequest?.state == SessionGitPullRequestState.MERGED
            }

            // Switching branch invalidates cached PR.
            coordinator.switchOrCreateBranch(sessionKey, "main", create = false, expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]!!.status?.branch == "main" }
            assertNull(state.value.sessionFilesBySession[sessionKey]!!.gitPullRequest)
            assertFalse(state.value.sessionFilesBySession[sessionKey]!!.gitPullRequestLoaded)

            // clearLocked() cancels in-flight write job cleanly.
            coordinator.pullBranch(sessionKey, expectedHubGen = 1L)
            assertTrue(cancelStarted.await(2, TimeUnit.SECONDS))
            synchronized(lock) {
                hubGen.incrementAndGet()
                coordinator.clearLocked()
            }
            assertTrue(cancelObserved.await(2, TimeUnit.SECONDS))
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun liveCoordinatorCoversStageBranchesStashesPrErrorsSameGenCancellationAndReadWriteRace() = runBlocking {
        val lock = Any()
        val initialFile = SessionGitFile(path = "Main.kt", index = ".", worktree = "M", added = 4, deleted = 1)
        val stagedFile = SessionGitFile(path = "Main.kt", index = "M", worktree = ".", added = 4, deleted = 1)
        val state = MutableStateFlow(
            SpatialUiState(
                sessions = listOf(testSession("/workspace/repo")),
                sessionFilesBySession = mapOf(
                    sessionKey to SpatialSessionFilesState(
                        status = SessionGitStatus(
                            isRepo = true,
                            branch = "feat/demo",
                            upstream = "origin/feat/demo",
                            ahead = 1,
                            files = listOf(initialFile),
                        ),
                        selectedDiffPath = "Main.kt",
                        selectedDiffStaged = false,
                        selectedDiff = SessionGitDiff(path = "Main.kt", diff = "+hello"),
                        gitWriteSupported = true,
                    ),
                ),
            ),
        )
        val parentScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val hubGen = AtomicLong(1L)
        val statusCalls = AtomicInteger(0)
        val slowRefreshStarted = CountDownLatch(1)
        val slowRefreshGate = CompletableDeferred<Unit>()
        var blockFirstRefresh = true
        val stageCalls = AtomicInteger(0)
        val branchCalls = AtomicInteger(0)
        val stashOps = mutableListOf<SessionGitStashOp>()
        var prFailure: Throwable? = null
        val diffStarted = CountDownLatch(1)
        val diffGate = CompletableDeferred<Unit>()
        var blockPr = false
        val slowPrStarted = CountDownLatch(1)
        val slowPrGate = CompletableDeferred<Unit>()
        var failNextBranchesLoad = false
        val cancelWriteStarted = CountDownLatch(1)

        val fakeFiles = FakeGitSessionFiles(
            onDiff = { path, _ ->
                withContext(NonCancellable) {
                    diffStarted.countDown()
                    diffGate.await()
                }
                SessionGitDiff(path = path, diff = "+stale-diff")
            },
            onStatus = {
                val n = statusCalls.incrementAndGet()
                if (n == 1 && blockFirstRefresh) {
                    // Simulate a blocking HTTP read that returns AFTER the write completes despite cancellation.
                    withContext(NonCancellable) {
                        slowRefreshStarted.countDown()
                        slowRefreshGate.await()
                    }
                    // Stale pre-write status that must NEVER overwrite the newer write result.
                    SessionGitStatus(isRepo = true, branch = "stale-pre-write", ahead = 99)
                } else {
                    SessionGitStatus(isRepo = true, branch = "feat/demo", upstream = "origin/feat/demo", ahead = 0, files = listOf(stagedFile))
                }
            },
            onStage = { paths, unstage ->
                stageCalls.incrementAndGet()
                assertEquals(listOf("Main.kt"), paths)
                val updatedFile = if (unstage) initialFile else stagedFile
                SessionGitWriteResult(
                    status = SessionGitStatus(
                        isRepo = true,
                        branch = "feat/demo",
                        upstream = "origin/feat/demo",
                        ahead = 1,
                        files = listOf(updatedFile),
                    ),
                )
            },
            onBranches = {
                branchCalls.incrementAndGet()
                if (failNextBranchesLoad) {
                    failNextBranchesLoad = false
                    throw HubFailure(HubError.Server, status = 500, message = "branches list failed")
                }
                SessionGitBranches(
                    defaultBranch = "main",
                    branches = listOf(
                        SessionGitBranch(name = "feat/demo", current = true),
                        SessionGitBranch(name = "main", current = false),
                    ),
                )
            },
            onSwitchBranch = { branch, create, _ ->
                assertTrue(create)
                SessionGitWriteResult(status = SessionGitStatus(isRepo = true, branch = branch, upstream = null, ahead = 0))
            },
            onStash = { req ->
                stashOps.add(req.op)
                when (req.op) {
                    SessionGitStashOp.LIST -> SessionGitWriteResult(
                        stashes = listOf(SessionGitStashEntry(index = 0, oid = validOid, message = "saved wip")),
                    )
                    SessionGitStashOp.PUSH -> SessionGitWriteResult(
                        status = SessionGitStatus(isRepo = true, branch = "feat/demo", stashes = 1, files = emptyList()),
                        stashes = listOf(SessionGitStashEntry(index = 0, oid = validOid, message = req.message.orEmpty())),
                    )
                    SessionGitStashOp.POP -> {
                        assertEquals(validOid, req.oid)
                        SessionGitWriteResult(
                            status = SessionGitStatus(isRepo = true, branch = "feat/demo", stashes = 0, files = listOf(initialFile)),
                            stashes = emptyList(),
                        )
                    }
                    else -> SessionGitWriteResult(stashes = emptyList())
                }
            },
            onPullRequest = {
                if (blockPr) {
                    withContext(NonCancellable) {
                        slowPrStarted.countDown()
                        slowPrGate.await()
                    }
                    SessionGitPullRequestAnswer(
                        branch = "feat/demo",
                        pr = SessionGitPullRequest(number = 999, title = "Stale old-branch PR", state = SessionGitPullRequestState.OPEN),
                    )
                } else {
                    prFailure?.let { throw it }
                    SessionGitPullRequestAnswer(branch = "feat/demo", pr = null)
                }
            },
            onPull = {
                cancelWriteStarted.countDown()
                CompletableDeferred<Unit>().await()
                SessionGitPull(status = SessionGitStatus(isRepo = true, branch = "feat/demo"))
            },
        )

        val filesCoordinator = SpatialKnowledgeAndFilesCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = parentScope,
            currentGenLocked = { hubGen.get() },
            activeScopeLocked = { parentScope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeHubScopeLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            isCurrentLiveConnection = { _, _ -> false },
            sessionFilesProvider = { fakeFiles },
        )
        val gitCoordinator = SpatialSessionGitWriteCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = parentScope,
            currentGenLocked = { hubGen.get() },
            activeScopeLocked = { parentScope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            onRefreshSessionFiles = { key, gen -> filesCoordinator.refreshSessionFiles(key, gen) },
            onInvalidateFilesRefreshLocked = { key -> filesCoordinator.invalidateSessionFilesRefreshLocked(key) },
            sessionFilesProvider = { fakeFiles },
        )

        try {
            // P1-1 regression: start a slow refresh, then run stageAll; stale GET must NOT overwrite the write,
            // and the cancelled refresh is cleanly re-issued afterward.
            filesCoordinator.refreshSessionFiles(sessionKey, expectedHubGen = 1L)
            assertTrue(slowRefreshStarted.await(2, TimeUnit.SECONDS))
            gitCoordinator.stageAll(sessionKey, unstage = false, expectedHubGen = 1L)
            awaitCondition { stageCalls.get() == 1 && !state.value.sessionFilesBySession[sessionKey]!!.gitWriteBusy }
            slowRefreshGate.complete(Unit)
            awaitCondition { statusCalls.get() >= 2 && !state.value.sessionFilesBySession[sessionKey]!!.loading }
            val afterStage = state.value.sessionFilesBySession[sessionKey]!!
            assertEquals("feat/demo", afterStage.status?.branch)
            assertEquals(SpatialGitStageState.All, SpatialGitWriteModel.stageState(afterStage.status!!.files.first()))
            // P2-2 regression: staging changed Main.kt's stage state, so stale unstaged diff is cleared.
            assertNull(afterStage.selectedDiffPath)
            assertNull(afterStage.selectedDiff)
            blockFirstRefresh = false

            // Round 2 P2-1 regression: cancelling an in-flight diff GET during a write collapses the row
            // cleanly instead of stranding selectedDiffPath != null with selectedDiff == null (false empty diff).
            filesCoordinator.toggleSessionFileDiff(sessionKey, "Main.kt", staged = true, expectedHubGen = 1L)
            assertTrue(diffStarted.await(2, TimeUnit.SECONDS))
            assertTrue(state.value.sessionFilesBySession[sessionKey]!!.diffLoading)
            assertEquals("Main.kt", state.value.sessionFilesBySession[sessionKey]!!.selectedDiffPath)
            gitCoordinator.pushBranch(sessionKey, setUpstream = false, expectedHubGen = 1L)
            awaitCondition { !state.value.sessionFilesBySession[sessionKey]!!.gitWriteBusy }
            diffGate.complete(Unit)
            val afterCancelledDiff = state.value.sessionFilesBySession[sessionKey]!!
            assertFalse(afterCancelledDiff.diffLoading)
            assertNull(afterCancelledDiff.selectedDiffPath)
            assertNull(afterCancelledDiff.selectedDiff)

            // loadBranches + create branch while a stale PR GET is in flight AND post-switch branch reload fails:
            // old branch PR must NOT repopulate after switch, and CreatedBranch receipt must NOT be clobbered.
            gitCoordinator.loadBranches(sessionKey, expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]!!.gitBranchesLoaded }
            assertEquals(2, state.value.sessionFilesBySession[sessionKey]!!.gitBranches.size)
            blockPr = true
            gitCoordinator.loadPullRequest(sessionKey, expectedHubGen = 1L)
            assertTrue(slowPrStarted.await(2, TimeUnit.SECONDS))
            failNextBranchesLoad = true
            gitCoordinator.switchOrCreateBranch(sessionKey, "feat/new-live", create = true, expectedHubGen = 1L)
            awaitCondition {
                val cur = state.value.sessionFilesBySession[sessionKey]!!
                branchCalls.get() >= 2 && cur.status?.branch == "feat/new-live" && !cur.gitWriteBusy && !cur.gitBranchesLoading
            }
            slowPrGate.complete(Unit)
            blockPr = false
            val afterSwitch = state.value.sessionFilesBySession[sessionKey]!!
            assertEquals(SpatialGitWriteNoticeKind.CreatedBranch, afterSwitch.gitWriteFeedback?.noticeKind)
            assertNull(afterSwitch.gitPullRequest)
            assertFalse(afterSwitch.gitPullRequestLoaded)
            assertFalse(afterSwitch.gitPullRequestLoading)

            // loadStashes + pushStash + identified mutateStash(POP).
            gitCoordinator.loadStashes(sessionKey, expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]!!.gitStashesLoaded }
            gitCoordinator.pushStash(sessionKey, message = "wip live", expectedHubGen = 1L)
            awaitCondition { stashOps.contains(SessionGitStashOp.PUSH) && !state.value.sessionFilesBySession[sessionKey]!!.gitWriteBusy }
            val savedEntry = state.value.sessionFilesBySession[sessionKey]!!.gitStashes.first()
            gitCoordinator.mutateStash(sessionKey, savedEntry, SessionGitStashOp.POP, expectedHubGen = 1L)
            awaitCondition { stashOps.contains(SessionGitStashOp.POP) && !state.value.sessionFilesBySession[sessionKey]!!.gitWriteBusy }
            assertEquals(SpatialGitWriteNoticeKind.PoppedStash, state.value.sessionFilesBySession[sessionKey]!!.gitWriteFeedback?.noticeKind)

            // createPullRequest live path.
            gitCoordinator.createPullRequest(sessionKey, title = "Live PR", body = "desc", draft = false, expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]!!.gitPullRequest?.number == 77 }
            assertEquals(SpatialGitWriteNoticeKind.CreatedPullRequest, state.value.sessionFilesBySession[sessionKey]!!.gitWriteFeedback?.noticeKind)

            // P2-3 regression: PR read failure after a successful push stores classified gitPullRequestError
            // WITHOUT clobbering the Pushed receipt in gitWriteFeedback.
            prFailure = HubFailure(HubError.Server, status = 409, code = "no_gh", message = "gh CLI missing")
            gitCoordinator.pushBranch(sessionKey, setUpstream = false, expectedHubGen = 1L)
            awaitCondition {
                val cur = state.value.sessionFilesBySession[sessionKey]!!
                !cur.gitWriteBusy && !cur.gitPullRequestLoading && cur.gitPullRequestError != null
            }
            val afterPushPrErr = state.value.sessionFilesBySession[sessionKey]!!
            assertEquals(SpatialGitWriteNoticeKind.Pushed, afterPushPrErr.gitWriteFeedback?.noticeKind)
            assertEquals(SessionGitWriteErrorCode.NO_GH, afterPushPrErr.gitPullRequestError?.errorCode)

            // Same-generation cancellation resets gitWriteBusy = false cleanly.
            gitCoordinator.pullBranch(sessionKey, expectedHubGen = 1L)
            assertTrue(cancelWriteStarted.await(2, TimeUnit.SECONDS))
            assertTrue(state.value.sessionFilesBySession[sessionKey]!!.gitWriteBusy)
            parentScope.coroutineContext.cancelChildren()
            awaitCondition { !state.value.sessionFilesBySession[sessionKey]!!.gitWriteBusy }

            // Wave 30 post-merge polish: failed mutating stash op schedules status refresh while keeping error banner.
            val statusCountBeforeConflict = statusCalls.get()
            fakeFiles.onStash = { req ->
                if (req.op == SessionGitStashOp.APPLY) {
                    throw HubFailure(HubError.Server, status = 409, code = "git_stash_conflicted", message = "conflict")
                }
                SessionGitWriteResult(stashes = emptyList())
            }
            gitCoordinator.mutateStash(
                sessionKey = sessionKey,
                entry = SessionGitStashEntry(index = 0, oid = validOid, message = "conflicting"),
                op = SessionGitStashOp.APPLY,
                expectedHubGen = 1L,
            )
            awaitCondition {
                val cur = state.value.sessionFilesBySession[sessionKey]!!
                !cur.gitWriteBusy &&
                    statusCalls.get() > statusCountBeforeConflict &&
                    !cur.loading &&
                    cur.gitWriteFeedback?.errorCode == SessionGitWriteErrorCode.GIT_STASH_CONFLICTED
            }
        } finally {
            parentScope.cancel()
        }
    }

    @Test
    fun demoModeExercisesFullGitWriteBranchStashAndPullRequestLifecycle() {
        val lock = Any()
        val state = MutableStateFlow(SpatialUiState(sessions = listOf(testSession("/workspace/persona"))))
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val demoJson = listOf(
            File("../core/demo/src/main/assets/demo/Demo.en.json"),
            File("android/core/demo/src/main/assets/demo/Demo.en.json"),
        ).first { it.isFile }.readText()
        val demoHub = DemoHub(demoJson, scope)

        val filesCoordinator = SpatialKnowledgeAndFilesCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { demoHub },
            activeHubScopeLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            isCurrentLiveConnection = { _, _ -> false },
        )
        val gitCoordinator = SpatialSessionGitWriteCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { demoHub },
            onRefreshSessionFiles = { key, gen -> filesCoordinator.refreshSessionFiles(key, gen) },
        )

        try {
            filesCoordinator.refreshSessionFiles(sessionKey)
            val initial = state.value.sessionFilesBySession[sessionKey]!!
            assertTrue(initial.gitWriteSupported)
            assertEquals(1, SpatialGitWriteModel.stagedFileCount(initial.status))
            assertEquals(1, initial.status!!.behind)

            // Stage all -> commit -> pull -> push.
            gitCoordinator.stageAll(sessionKey, unstage = false)
            assertTrue(SpatialGitWriteModel.allFilesStaged(state.value.sessionFilesBySession[sessionKey]!!.status))

            gitCoordinator.commitChanges(sessionKey, "feat: wave 30 demo commit")
            val afterCommit = state.value.sessionFilesBySession[sessionKey]!!
            assertTrue(afterCommit.status!!.files.isEmpty())
            assertEquals("feat: wave 30 demo commit", afterCommit.commits.first().subject)
            assertEquals(SpatialGitWriteNoticeKind.Committed, afterCommit.gitWriteFeedback?.noticeKind)

            // Subsequent tab refresh in Demo mode preserves the committed state.
            filesCoordinator.refreshSessionFiles(sessionKey)
            assertTrue(state.value.sessionFilesBySession[sessionKey]!!.status!!.files.isEmpty())

            gitCoordinator.pullBranch(sessionKey)
            assertEquals(0, state.value.sessionFilesBySession[sessionKey]!!.status!!.behind)
            assertEquals(SpatialGitWriteNoticeKind.Pulled, state.value.sessionFilesBySession[sessionKey]!!.gitWriteFeedback?.noticeKind)
            gitCoordinator.pullBranch(sessionKey)
            assertEquals(SpatialGitWriteNoticeKind.PullUpToDate, state.value.sessionFilesBySession[sessionKey]!!.gitWriteFeedback?.noticeKind)

            gitCoordinator.pushBranch(sessionKey)
            assertEquals(0, state.value.sessionFilesBySession[sessionKey]!!.status!!.ahead)

            // Branches, stashes, and PR lifecycle.
            gitCoordinator.loadBranches(sessionKey)
            assertTrue(state.value.sessionFilesBySession[sessionKey]!!.gitBranches.size >= 3)
            gitCoordinator.loadStashes(sessionKey)
            val stash0 = state.value.sessionFilesBySession[sessionKey]!!.gitStashes.first()
            assertEquals(validOid, stash0.oid)
            gitCoordinator.mutateStash(sessionKey, stash0, SessionGitStashOp.DROP)
            assertTrue(state.value.sessionFilesBySession[sessionKey]!!.gitStashes.isEmpty())

            gitCoordinator.loadPullRequest(sessionKey)
            val pr = state.value.sessionFilesBySession[sessionKey]!!.gitPullRequest
            assertNotNull(pr)
            assertEquals(428, pr!!.number)
            gitCoordinator.mergePullRequest(sessionKey, pr.number, SessionGitMergeMethod.SQUASH)
            assertEquals(SessionGitPullRequestState.MERGED, state.value.sessionFilesBySession[sessionKey]!!.gitPullRequest!!.state)

            // Create new branch -> publish -> create PR.
            gitCoordinator.switchOrCreateBranch(sessionKey, "feat/wave30-new", create = true)
            assertEquals("feat/wave30-new", state.value.sessionFilesBySession[sessionKey]!!.status!!.branch)
            gitCoordinator.pushBranch(sessionKey, setUpstream = true)
            gitCoordinator.createPullRequest(sessionKey, "feat(spacepro): wave 30 PR", draft = true)
            val created = state.value.sessionFilesBySession[sessionKey]!!.gitPullRequest!!
            assertTrue(created.draft)
            assertEquals("feat(spacepro): wave 30 PR", created.title)
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun wave30StringsAndPluralsMatchAcrossAllThreeLocalesWithoutHubBrandingDrift() {
        val resRoot = listOf(
            File("src/main/res"),
            File("android/spacepro/src/main/res"),
        ).first { it.isDirectory }
        val en = File(resRoot, "values/strings.xml").readText()
        val zh = File(resRoot, "values-zh/strings.xml").readText()
        val ja = File(resRoot, "values-ja/strings.xml").readText()

        val required = listOf(
            "spacepro_files_browse_file_badge",
            "spacepro_git_stage",
            "spacepro_git_unstage",
            "spacepro_git_stage_all",
            "spacepro_git_unstage_all",
            "spacepro_git_commit_placeholder",
            "spacepro_git_commit_cta",
            "spacepro_git_pull",
            "spacepro_git_pull_behind",
            "spacepro_git_push",
            "spacepro_git_push_ahead",
            "spacepro_git_push_publish",
            "spacepro_git_push_confirm_prompt",
            "spacepro_git_push_confirm_upstream",
            "spacepro_git_push_confirm_cta",
            "spacepro_git_branches_stashes",
            "spacepro_git_branches_stashes_count",
            "spacepro_git_branches_title",
            "spacepro_git_branch_current",
            "spacepro_git_branch_remote",
            "spacepro_git_branch_switch",
            "spacepro_git_new_branch_placeholder",
            "spacepro_git_create_branch_cta",
            "spacepro_git_stashes_title",
            "spacepro_git_stash_save",
            "spacepro_git_stash_apply",
            "spacepro_git_stash_pop",
            "spacepro_git_stash_drop",
            "spacepro_git_stash_drop_confirm_prompt",
            "spacepro_git_stash_drop_confirm_cta",
            "spacepro_git_pr_tab",
            "spacepro_git_pr_number_tab",
            "spacepro_git_pr_title",
            "spacepro_git_pr_create_cta",
            "spacepro_git_pr_merge_cta",
            "spacepro_git_pr_merge_confirm_prompt",
            "spacepro_git_pr_merge_confirm_cta",
            "spacepro_git_err_read_only",
            "spacepro_git_err_unsupported",
            "spacepro_git_err_node_outdated",
            "spacepro_git_err_failed",
            "spacepro_git_pr_thread_review",
            "spacepro_git_pr_state_unknown",
            "spacepro_git_list_show_all",
            "spacepro_git_list_show_less",
        )
        for (name in required) {
            val token = "name=\"$name\""
            assertTrue("Missing $name in values/strings.xml", en.contains(token))
            assertTrue("Missing $name in values-zh/strings.xml", zh.contains(token))
            assertTrue("Missing $name in values-ja/strings.xml", ja.contains(token))
        }

        // Strict XML <plurals> parity across en / zh / ja: keys, quantity sets, and format placeholders.
        fun parsePlurals(file: File): Map<String, Map<String, String>> {
            val doc = DocumentBuilderFactory.newInstance().newDocumentBuilder().parse(file)
            val result = linkedMapOf<String, Map<String, String>>()
            val nodes = doc.getElementsByTagName("plurals")
            for (i in 0 until nodes.length) {
                val elem = nodes.item(i) as Element
                val name = elem.getAttribute("name")
                val items = linkedMapOf<String, String>()
                val itemNodes = elem.getElementsByTagName("item")
                for (j in 0 until itemNodes.length) {
                    val item = itemNodes.item(j) as Element
                    items[item.getAttribute("quantity")] = item.textContent
                }
                result[name] = items
            }
            return result
        }
        val placeholderRegex = Regex("%(?:\\d+\\$)?[-#+ 0,(]*\\d*(?:\\.\\d+)?[a-zA-Z%]")
        fun placeholders(text: String): List<String> =
            placeholderRegex.findAll(text).map { it.value }.filter { it != "%%" }.sorted().toList()

        val enPlurals = parsePlurals(File(resRoot, "values/strings.xml"))
        val zhPlurals = parsePlurals(File(resRoot, "values-zh/strings.xml"))
        val jaPlurals = parsePlurals(File(resRoot, "values-ja/strings.xml"))
        assertTrue(enPlurals.containsKey("spacepro_git_staged_count"))
        assertTrue(enPlurals.containsKey("spacepro_git_pr_threads_count"))
        assertEquals("Plural key drift between en and zh", enPlurals.keys, zhPlurals.keys)
        assertEquals("Plural key drift between en and ja", enPlurals.keys, jaPlurals.keys)
        for (key in enPlurals.keys) {
            val enItems = enPlurals.getValue(key)
            val zhItems = zhPlurals.getValue(key)
            val jaItems = jaPlurals.getValue(key)
            assertTrue("en plural '$key' must define one & other", enItems.keys.containsAll(setOf("one", "other")))
            assertTrue("zh plural '$key' must define other", zhItems.containsKey("other"))
            assertTrue("ja plural '$key' must define other", jaItems.containsKey("other"))
            val expectedPlaceholders = placeholders(enItems.getValue("other"))
            for ((qty, txt) in enItems) {
                assertTrue("Empty en plural '$key'[$qty]", txt.isNotBlank())
                assertEquals("Placeholder drift in en '$key'[$qty]", expectedPlaceholders, placeholders(txt))
            }
            for ((qty, txt) in zhItems) {
                assertTrue("Empty zh plural '$key'[$qty]", txt.isNotBlank())
                assertEquals("Placeholder drift in zh '$key'[$qty]", expectedPlaceholders, placeholders(txt))
            }
            for ((qty, txt) in jaItems) {
                assertTrue("Empty ja plural '$key'[$qty]", txt.isNotBlank())
                assertEquals("Placeholder drift in ja '$key'[$qty]", expectedPlaceholders, placeholders(txt))
            }
        }

        // Persona Server branding check on new error strings.
        assertTrue(en.contains("This Persona server does not support Git write operations yet."))
        assertTrue(zh.contains("当前 Persona 服务器暂不支持 Git 写操作。"))
        assertTrue(ja.contains("この Persona サーバーは Git 書き込み操作にまだ対応していません。"))
    }
}
