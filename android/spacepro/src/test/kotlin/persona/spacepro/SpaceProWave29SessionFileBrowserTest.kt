package persona.spacepro

import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.InlineFileBudget
import persona.core.contracts.api.InlineFileTooLarge
import persona.core.contracts.api.SessionDirectory
import persona.core.contracts.api.SessionFileContent
import persona.core.contracts.api.SessionFileEntry
import persona.core.contracts.api.SessionFileFindResult
import persona.core.contracts.api.SessionFiles
import persona.core.contracts.api.SessionGitDiff
import persona.core.contracts.api.SessionGitLog
import persona.core.contracts.api.SessionGitShow
import persona.core.contracts.api.SessionGitStatus
import persona.core.demo.DemoHub
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.SpatialKnowledgeAndFilesCoordinator
import persona.spacepro.state.SpatialKnowledgeFilesModel
import persona.spacepro.state.SpatialSessionFilesTab
import persona.spacepro.state.SpatialUiState

class SpaceProWave29SessionFileBrowserTest {

    private val sessionKey = SessionKey("mac-1", "agent-browser-1")

    private fun testSession(cwd: String = "/workspace/repo"): Session = Session(
        machineId = sessionKey.machineId,
        sessionId = sessionKey.sessionId,
        title = "SpacePro Agent",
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

    private class FakeSessionFiles(
        var onDirectory: suspend (machineId: String, cwd: String, path: String) -> SessionDirectory = { _, _, path ->
            SessionDirectory(path = path, entries = emptyList())
        },
        var onBoundedFile: suspend (machineId: String, cwd: String, path: String, budget: InlineFileBudget, preview: Boolean) -> SessionFileContent =
            { _, _, path, _, _ ->
                SessionFileContent(path = path, name = SpatialKnowledgeFilesModel.pathBasename(path), text = "ok")
            },
        var onFindFiles: suspend (machineId: String, directory: String, limit: Int?) -> SessionFileFindResult =
            { _, directory, _ -> SessionFileFindResult(cwd = directory, files = emptyList()) },
    ) : SessionFiles {
        override suspend fun directory(machineId: String, cwd: String, path: String): SessionDirectory =
            onDirectory(machineId, cwd, path)

        override suspend fun file(machineId: String, cwd: String, path: String): SessionFileContent =
            onBoundedFile(machineId, cwd, path, InlineFileBudget(SpatialKnowledgeFilesModel.MAX_INLINE_PREVIEW_BYTES), false)

        override suspend fun boundedFile(
            machineId: String,
            cwd: String,
            path: String,
            budget: InlineFileBudget,
            preview: Boolean,
        ): SessionFileContent = onBoundedFile(machineId, cwd, path, budget, preview)

        override suspend fun findFiles(machineId: String, directory: String, limit: Int?): SessionFileFindResult =
            onFindFiles(machineId, directory, limit)

        override suspend fun status(machineId: String, cwd: String): SessionGitStatus =
            SessionGitStatus(isRepo = true, branch = "main")

        override suspend fun diff(machineId: String, cwd: String, path: String, staged: Boolean): SessionGitDiff =
            SessionGitDiff(path = path, diff = "")

        override suspend fun log(machineId: String, cwd: String, skip: Int, limit: Int): SessionGitLog =
            SessionGitLog()

        override suspend fun show(machineId: String, cwd: String, hash: String): SessionGitShow =
            throw UnsupportedOperationException("show")
    }

    @Test
    fun remotePathNormalizationParentWithinBreadcrumbsAndTraversalGuards() {
        assertEquals("/a/c", SpatialKnowledgeFilesModel.normalizeRemotePath("/a/./b/../c/"))
        assertEquals("/b", SpatialKnowledgeFilesModel.normalizeRemotePath("/a/../../b"))
        assertEquals("~", SpatialKnowledgeFilesModel.normalizeRemotePath("~/x/.."))
        assertEquals("~/repo/src", SpatialKnowledgeFilesModel.normalizeRemotePath("~/repo/./a/../src/"))
        assertEquals("C:\\Users\\dev\\src", SpatialKnowledgeFilesModel.normalizeRemotePath("C:/Users/dev/repo/../src/"))
        assertEquals("C:\\b", SpatialKnowledgeFilesModel.normalizeRemotePath("C:\\a\\..\\..\\b"))
        assertEquals("\\\\files\\share\\docs", SpatialKnowledgeFilesModel.normalizeRemotePath("\\\\files\\share\\a\\..\\docs\\"))
        assertEquals("\\\\files\\share", SpatialKnowledgeFilesModel.normalizeRemotePath("\\\\files\\share\\..\\..\\.."))
        assertEquals("", SpatialKnowledgeFilesModel.normalizeRemotePath("bad\u0000path"))

        assertNull(SpatialKnowledgeFilesModel.parentRemotePath("/"))
        assertNull(SpatialKnowledgeFilesModel.parentRemotePath("~"))
        assertNull(SpatialKnowledgeFilesModel.parentRemotePath("C:\\"))
        assertNull(SpatialKnowledgeFilesModel.parentRemotePath("\\\\files\\share"))
        assertEquals("/", SpatialKnowledgeFilesModel.parentRemotePath("/workspace"))
        assertEquals("~", SpatialKnowledgeFilesModel.parentRemotePath("~/repo"))
        assertEquals("C:\\", SpatialKnowledgeFilesModel.parentRemotePath("C:\\Users"))
        assertEquals("C:\\Users", SpatialKnowledgeFilesModel.parentRemotePath("C:\\Users\\dev"))
        assertEquals("\\\\files\\share", SpatialKnowledgeFilesModel.parentRemotePath("\\\\files\\share\\docs"))

        assertTrue(SpatialKnowledgeFilesModel.isWithinRemotePath("/workspace/repo/src", "/workspace/repo"))
        assertFalse(SpatialKnowledgeFilesModel.isWithinRemotePath("/workspace/repo2", "/workspace/repo"))
        assertTrue(SpatialKnowledgeFilesModel.isWithinRemotePath("c:\\users\\dev\\src", "C:\\Users\\Dev"))
        assertFalse(SpatialKnowledgeFilesModel.isWithinRemotePath("D:\\Users\\Dev", "C:\\Users\\Dev"))

        // Single directory entry resolution rejects separators, traversal, and NUL bytes.
        assertEquals("/workspace/repo/README.md", SpatialKnowledgeFilesModel.resolveEntryPath("/workspace/repo", "README.md"))
        assertEquals("C:\\repo\\Main.kt", SpatialKnowledgeFilesModel.resolveEntryPath("C:\\repo", "Main.kt"))
        assertNull(SpatialKnowledgeFilesModel.resolveEntryPath("/workspace/repo", ".."))
        assertNull(SpatialKnowledgeFilesModel.resolveEntryPath("/workspace/repo", "."))
        assertNull(SpatialKnowledgeFilesModel.resolveEntryPath("/workspace/repo", "sub/file.kt"))
        assertNull(SpatialKnowledgeFilesModel.resolveEntryPath("/workspace/repo", "sub\\file.kt"))
        assertNull(SpatialKnowledgeFilesModel.resolveEntryPath("/workspace/repo", "evil\u0000.kt"))

        // Relative find path resolution rejects absolute paths, Windows drives, and .. traversal.
        assertEquals(
            "/workspace/repo/android/spacepro/Main.kt",
            SpatialKnowledgeFilesModel.resolveRelativeFindPath("/workspace/repo", "./android/spacepro/Main.kt"),
        )
        assertEquals(
            "C:\\repo\\src\\App.kt",
            SpatialKnowledgeFilesModel.resolveRelativeFindPath("C:\\repo", "src/App.kt"),
        )
        assertNull(SpatialKnowledgeFilesModel.resolveRelativeFindPath("/workspace/repo", "../etc/passwd"))
        assertNull(SpatialKnowledgeFilesModel.resolveRelativeFindPath("/workspace/repo", "a/../../secret"))
        assertNull(SpatialKnowledgeFilesModel.resolveRelativeFindPath("/workspace/repo", "/etc/passwd"))
        assertNull(SpatialKnowledgeFilesModel.resolveRelativeFindPath("/workspace/repo", "~/secret"))
        assertNull(SpatialKnowledgeFilesModel.resolveRelativeFindPath("C:\\repo", "D:\\secret.txt"))
        assertNull(SpatialKnowledgeFilesModel.resolveRelativeFindPath("/workspace/repo", "a\u0000b"))

        // Breadcrumbs inside and outside session root.
        assertEquals(
            listOf(
                "repo" to "/workspace/repo",
                "android" to "/workspace/repo/android",
                "spacepro" to "/workspace/repo/android/spacepro",
            ),
            SpatialKnowledgeFilesModel.breadcrumbSegments("/workspace/repo", "/workspace/repo/android/spacepro"),
        )
        assertEquals(
            listOf(
                "/" to "/",
                "etc" to "/etc",
                "hosts" to "/etc/hosts",
            ),
            SpatialKnowledgeFilesModel.breadcrumbSegments("/workspace/repo", "/etc/hosts"),
        )
        assertEquals(
            listOf(
                "repo" to "C:\\Users\\dev\\repo",
                "src" to "C:\\Users\\dev\\repo\\src",
            ),
            SpatialKnowledgeFilesModel.breadcrumbSegments("C:\\Users\\dev\\repo", "C:\\Users\\dev\\repo\\src"),
        )
    }

    @Test
    fun sortingSizingLanguageBinaryDetectionDynamicFenceRedactionAndSurrogateClipping() {
        val sorted = SpatialKnowledgeFilesModel.sortDirectoryEntries(
            listOf(
                SessionFileEntry(name = "zebra.kt", dir = false),
                SessionFileEntry(name = "docs", dir = true),
                SessionFileEntry(name = "Alpha.md", dir = false),
                SessionFileEntry(name = "Android", dir = true),
            ),
        )
        assertEquals(listOf("Android", "docs", "Alpha.md", "zebra.kt"), sorted.map { it.name })

        assertEquals("0 B", SpatialKnowledgeFilesModel.formatFileSize(-12L))
        assertEquals("0 B", SpatialKnowledgeFilesModel.formatFileSize(0L))
        assertEquals("940 B", SpatialKnowledgeFilesModel.formatFileSize(940L))
        assertEquals("1.5 KB", SpatialKnowledgeFilesModel.formatFileSize(1536L))
        assertEquals("12 KB", SpatialKnowledgeFilesModel.formatFileSize(12 * 1024L + 900L))
        assertEquals("2.0 MB", SpatialKnowledgeFilesModel.formatFileSize(2L * 1024L * 1024L))

        assertEquals("kotlin", SpatialKnowledgeFilesModel.detectCodeFenceLanguage("/repo/Main.kt"))
        assertEquals("kotlin", SpatialKnowledgeFilesModel.detectCodeFenceLanguage("/repo/build.gradle.kts"))
        assertEquals("typescript", SpatialKnowledgeFilesModel.detectCodeFenceLanguage("/repo/App.tsx"))
        assertEquals("dockerfile", SpatialKnowledgeFilesModel.detectCodeFenceLanguage("/repo/Dockerfile"))
        assertEquals("cmake", SpatialKnowledgeFilesModel.detectCodeFenceLanguage("/repo/CMakeLists.txt"))
        assertEquals("text", SpatialKnowledgeFilesModel.detectCodeFenceLanguage("/repo/unknown.customext"))

        // Binary preview detection.
        assertTrue(SpatialKnowledgeFilesModel.isBinaryPreview(SessionFileContent(path = "/a.png", name = "a.png", stream = true)))
        assertTrue(SpatialKnowledgeFilesModel.isBinaryPreview(SessionFileContent(path = "/a.bin", name = "a.bin", data = "AQID")))
        assertTrue(SpatialKnowledgeFilesModel.isBinaryPreview(SessionFileContent(path = "/a.pdf", name = "a.pdf", mime = "application/pdf")))
        assertTrue(SpatialKnowledgeFilesModel.isBinaryPreview(SessionFileContent(path = "/a.txt", name = "a.txt", text = "hi\u0000bin")))
        assertFalse(SpatialKnowledgeFilesModel.isBinaryPreview(SessionFileContent(path = "/a.json", name = "a.json", mime = "application/json", text = "{}")))

        // Dynamic backtick fence + hub credential redaction.
        val rawCode = "val fence = \"````\"\r\nval url = \"https://hub.example.com/?token=top_secret_tok_99999\"\r\n"
        val (wrappedCode, codeClipped) = SpatialKnowledgeFilesModel.wrapFilePreviewAsMarkdown("/repo/App.kt", rawCode)
        assertFalse(codeClipped)
        assertTrue("Fence must exceed embedded 4-backtick run", wrappedCode.startsWith("`````kotlin\n"))
        assertTrue(wrappedCode.endsWith("\n`````"))
        assertFalse(wrappedCode.contains("\r"))
        assertFalse("Preview must redact hub token", wrappedCode.contains("top_secret_tok_99999"))
        assertFalse(
            "Clipboard copy text must redact hub token",
            SpatialKnowledgeFilesModel.formatPreviewCopyText(rawCode).contains("top_secret_tok_99999"),
        )

        // Markdown documents render directly without outer code fence while still redacting credentials.
        val (renderedMd, mdClipped) = SpatialKnowledgeFilesModel.wrapFilePreviewAsMarkdown(
            "/repo/README.md",
            "# Title\nVisit https://hub.example.com/?token=md_secret_token_88888",
        )
        assertFalse(mdClipped)
        assertTrue(renderedMd.startsWith("# Title"))
        assertFalse(renderedMd.contains("md_secret_token_88888"))

        // Surrogate-safe clipping at MAX_PREVIEW_RENDER_CHARS.
        val prefix = "a".repeat(SpatialKnowledgeFilesModel.MAX_PREVIEW_RENDER_CHARS - 1)
        val emoji = "\uD83D\uDE80" // UTF-16 surrogate pair
        val oversized = prefix + emoji + "tail"
        val (clippedMd, wasClipped) = SpatialKnowledgeFilesModel.wrapFilePreviewAsMarkdown("/repo/notes.md", oversized)
        assertTrue(wasClipped)
        assertEquals(SpatialKnowledgeFilesModel.MAX_PREVIEW_RENDER_CHARS - 1, clippedMd.length)
        assertFalse("Clipped preview must not end on a dangling high surrogate", Character.isHighSurrogate(clippedMd.last()))

        // Multi-token search ranking prefers basename prefix/contains over directory-only matches.
        val ranked = SpatialKnowledgeFilesModel.filterFindCandidates(
            paths = listOf(
                "markdown/notes/other.txt",
                "android/spacepro/SpatialMarkdown.kt",
                "docs/markdown.md",
                "README.md",
            ),
            query = "markdown",
            maxResults = 10,
        )
        assertEquals(
            listOf("docs/markdown.md", "android/spacepro/SpatialMarkdown.kt", "markdown/notes/other.txt"),
            ranked,
        )
    }

    @Test
    fun coordinatorHandlesBrowseNavigationPreviewEdgeCasesFallbackCacheAndCancellation() = runBlocking {
        val lock = Any()
        val state = MutableStateFlow(SpatialUiState(sessions = listOf(testSession("/workspace/repo"))))
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val hubGen = AtomicLong(1L)
        val clockMs = AtomicLong(1_000L)
        val findCallCount = AtomicInteger(0)

        val slowDirGate = CompletableDeferred<Unit>()
        val cancelStarted = CountDownLatch(1)
        val cancelObserved = CountDownLatch(1)

        var findMode = "ok"
        val fakeFiles = FakeSessionFiles(
            onDirectory = { _, _, path ->
                when (path) {
                    "/workspace/repo/slow" -> {
                        slowDirGate.await()
                        SessionDirectory(path = path, entries = listOf(SessionFileEntry(name = "stale.txt")))
                    }
                    "/workspace/repo/cancel-me" -> {
                        cancelStarted.countDown()
                        try {
                            CompletableDeferred<Unit>().await()
                        } finally {
                            cancelObserved.countDown()
                        }
                        SessionDirectory(path = path, entries = emptyList())
                    }
                    else -> SessionDirectory(
                        path = path,
                        entries = listOf(
                            SessionFileEntry(name = "src", dir = true),
                            SessionFileEntry(name = "README.md", size = 42L),
                        ),
                    )
                }
            },
            onBoundedFile = { _, _, path, budget, preview ->
                assertEquals(SpatialKnowledgeFilesModel.MAX_INLINE_PREVIEW_BYTES, budget.maxBytes)
                assertTrue(preview)
                when {
                    path.endsWith("huge.bin") -> throw InlineFileTooLarge()
                    path.endsWith("photo.png") -> SessionFileContent(path = path, name = "photo.png", size = 1024L, mime = "image/png", stream = true)
                    path.endsWith("dir-link") -> SessionFileContent(path = "/workspace/repo/src", name = "src", isDir = true)
                    else -> SessionFileContent(path = path, name = "README.md", size = 12L, mime = "text/markdown", text = "# Hello")
                }
            },
            onFindFiles = { _, directory, _ ->
                val n = findCallCount.incrementAndGet()
                when (findMode) {
                    "unsupported" -> throw HubFailure(HubError.Server, status = 404, retryable = false)
                    else -> SessionFileFindResult(
                        cwd = directory,
                        files = listOf("README.md", "src/Main.kt", "src/Extra$n.kt"),
                        truncated = false,
                    )
                }
            },
        )

        val coordinator = SpatialKnowledgeAndFilesCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { hubGen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeHubScopeLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            isCurrentLiveConnection = { _, _ -> true },
            sessionFilesProvider = { fakeFiles },
            nowMs = { clockMs.get() },
            searchDebounceMs = 0L,
        )

        try {
            // Stale expectedHubGen click is ignored.
            coordinator.selectSessionFilesTab(sessionKey, SpatialSessionFilesTab.Browse, expectedHubGen = 99L)
            assertNull(state.value.sessionFilesBySession[sessionKey])

            // Selecting Browse auto-loads the session root directory.
            coordinator.selectSessionFilesTab(sessionKey, SpatialSessionFilesTab.Browse, expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]?.directory?.path == "/workspace/repo" }
            assertEquals(SpatialSessionFilesTab.Browse, state.value.sessionFilesBySession[sessionKey]?.activeTab)
            assertEquals("/workspace/repo", state.value.sessionFilesBySession[sessionKey]?.browseRootPath)

            // Sequence fencing: slow directory response arriving after a newer navigation is discarded.
            coordinator.browseSessionDirectory(sessionKey, "/workspace/repo/slow", expectedHubGen = 1L)
            coordinator.browseSessionDirectory(sessionKey, "/workspace/repo/src", expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]?.directory?.path == "/workspace/repo/src" }
            slowDirGate.complete(Unit)
            Thread.sleep(40L)
            assertEquals("/workspace/repo/src", state.value.sessionFilesBySession[sessionKey]?.directory?.path)

            // Navigate up returns to /workspace/repo.
            coordinator.navigateSessionDirectoryUp(sessionKey, expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]?.directory?.path == "/workspace/repo" }

            // Preview: text file, InlineFileTooLarge, binary stream, and symlink-to-dir redirect.
            coordinator.openSessionFilePreview(sessionKey, "/workspace/repo/README.md", expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]?.previewContent?.text == "# Hello" }
            assertFalse(state.value.sessionFilesBySession[sessionKey]!!.previewBinary)
            assertFalse(state.value.sessionFilesBySession[sessionKey]!!.previewTooLarge)

            coordinator.openSessionFilePreview(sessionKey, "/workspace/repo/huge.bin", expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]?.previewTooLarge == true }
            assertNull(state.value.sessionFilesBySession[sessionKey]?.previewError)

            coordinator.openSessionFilePreview(sessionKey, "/workspace/repo/photo.png", expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]?.previewBinary == true }

            coordinator.openSessionFilePreview(sessionKey, "/workspace/repo/dir-link", expectedHubGen = 1L)
            awaitCondition {
                val s = state.value.sessionFilesBySession[sessionKey]
                s?.previewPath == null && s?.directory?.path == "/workspace/repo/src"
            }

            // Search uses cache within TTL and invalidates after forceRefresh / TTL expiry.
            coordinator.updateSessionFileSearch(sessionKey, "main", expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]?.findResults == listOf("src/Main.kt") }
            assertEquals(1, findCallCount.get())

            // Second query within TTL reuses cached index without another RPC.
            coordinator.updateSessionFileSearch(sessionKey, "readme", expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]?.findResults == listOf("README.md") }
            assertEquals(1, findCallCount.get())

            // Advance clock past TTL -> refreshes index.
            clockMs.addAndGet(SpatialKnowledgeFilesModel.FIND_CACHE_TTL_MS + 1L)
            coordinator.updateSessionFileSearch(sessionKey, "extra", expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]?.findResults == listOf("src/Extra2.kt") }
            assertEquals(2, findCallCount.get())

            // Cache LRU bound (MAX_FIND_CACHE_ENTRIES = 8): indexing 9 distinct folders evicts the oldest entry.
            for (idx in 0 until SpatialKnowledgeFilesModel.MAX_FIND_CACHE_ENTRIES + 1) {
                val folder = "/workspace/repo/dir-$idx"
                coordinator.browseSessionDirectory(sessionKey, folder, expectedHubGen = 1L)
                awaitCondition { state.value.sessionFilesBySession[sessionKey]?.directory?.path == folder }
                coordinator.updateSessionFileSearch(sessionKey, "main", expectedHubGen = 1L)
                awaitCondition {
                    val s = state.value.sessionFilesBySession[sessionKey]
                    s?.findRootPath == folder && !s.findLoading && s.findResults == listOf("src/Main.kt")
                }
            }
            val callsAfterNineDirs = findCallCount.get()
            assertEquals(2 + SpatialKnowledgeFilesModel.MAX_FIND_CACHE_ENTRIES + 1, callsAfterNineDirs)
            // Re-searching the newest folder hits cache (no RPC).
            coordinator.updateSessionFileSearch(sessionKey, "readme", expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]?.findResults == listOf("README.md") }
            assertEquals(callsAfterNineDirs, findCallCount.get())
            // Returning to evicted dir-0 triggers a fresh RPC.
            coordinator.browseSessionDirectory(sessionKey, "/workspace/repo/dir-0", expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]?.directory?.path == "/workspace/repo/dir-0" }
            coordinator.updateSessionFileSearch(sessionKey, "main", expectedHubGen = 1L)
            awaitCondition { findCallCount.get() == callsAfterNineDirs + 1 }

            // Fallback to local folder filter when hub answers 404 unsupported.
            findMode = "unsupported"
            coordinator.browseSessionDirectory(sessionKey, "/workspace/repo", forceRefresh = true, expectedHubGen = 1L)
            awaitCondition { state.value.sessionFilesBySession[sessionKey]?.directory?.path == "/workspace/repo" }
            coordinator.updateSessionFileSearch(sessionKey, "readme", expectedHubGen = 1L)
            awaitCondition {
                val s = state.value.sessionFilesBySession[sessionKey]
                s?.findFallbackLocalOnly == true && s.findResults == listOf("README.md")
            }
            assertNull(state.value.sessionFilesBySession[sessionKey]?.findError)

            // Teardown clearLocked() cancels in-flight browse job.
            coordinator.browseSessionDirectory(sessionKey, "/workspace/repo/cancel-me", expectedHubGen = 1L)
            assertTrue("In-flight browse should start", cancelStarted.await(2, TimeUnit.SECONDS))
            synchronized(lock) {
                hubGen.incrementAndGet()
                coordinator.clearLocked()
            }
            assertTrue("clearLocked must cancel in-flight browse job", cancelObserved.await(2, TimeUnit.SECONDS))
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun demoModePreservesBrowseStateAcrossChangesRefreshAndCoversAllPreviewKinds() {
        val lock = Any()
        val state = MutableStateFlow(SpatialUiState(sessions = listOf(testSession("/workspace/persona"))))
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val demoJson = listOf(
            File("../core/demo/src/main/assets/demo/Demo.en.json"),
            File("android/core/demo/src/main/assets/demo/Demo.en.json"),
        ).first { it.isFile }.readText()
        val demoHub = DemoHub(demoJson, scope)
        val coordinator = SpatialKnowledgeAndFilesCoordinator(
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

        try {
            coordinator.selectSessionFilesTab(sessionKey, SpatialSessionFilesTab.Browse)
            val rootState = state.value.sessionFilesBySession[sessionKey]
            assertNotNull(rootState?.directory)
            assertEquals("/workspace/persona", rootState?.browsePath)
            assertTrue(rootState!!.directory!!.entries.any { it.name == "README.md" })

            // Refreshing git changes must NOT wipe the user's active Browse tab or folder.
            coordinator.refreshSessionFiles(sessionKey)
            val afterRefresh = state.value.sessionFilesBySession[sessionKey]!!
            assertEquals(SpatialSessionFilesTab.Browse, afterRefresh.activeTab)
            assertEquals("/workspace/persona", afterRefresh.browsePath)
            assertNotNull(afterRefresh.status)

            // Search in demo mode finds nested Kotlin files.
            coordinator.updateSessionFileSearch(sessionKey, "Markdown")
            assertTrue(
                state.value.sessionFilesBySession[sessionKey]!!.findResults.any { it.endsWith("SpatialMarkdown.kt") },
            )

            // Open Markdown, binary image, and oversized file previews in Demo mode.
            coordinator.openSessionFilePreview(sessionKey, "/workspace/persona/README.md")
            assertTrue(state.value.sessionFilesBySession[sessionKey]!!.previewContent!!.text!!.contains("Cloud Crystal"))

            coordinator.openSessionFilePreview(sessionKey, "/workspace/persona/spatial-logo.png")
            assertTrue(state.value.sessionFilesBySession[sessionKey]!!.previewBinary)

            coordinator.openSessionFilePreview(sessionKey, "/workspace/persona/capture-dump.bin")
            assertTrue(state.value.sessionFilesBySession[sessionKey]!!.previewTooLarge)

            coordinator.closeSessionFilePreview(sessionKey)
            assertNull(state.value.sessionFilesBySession[sessionKey]!!.previewPath)

            // Navigating Up above session root walks real ancestor segments in Demo mode too.
            coordinator.navigateSessionDirectoryUp(sessionKey)
            val parentDir = state.value.sessionFilesBySession[sessionKey]!!.directory!!
            assertEquals("/workspace", parentDir.path)
            assertEquals(listOf("persona"), parentDir.entries.map { it.name })
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun wave29StringsAndPluralsExistInAllThreeLocalesWithMatchingFormatSpecifiers() {
        val resRoot = listOf(
            File("src/main/res"),
            File("android/spacepro/src/main/res"),
        ).first { it.isDirectory }
        val en = File(resRoot, "values/strings.xml").readText()
        val zh = File(resRoot, "values-zh/strings.xml").readText()
        val ja = File(resRoot, "values-ja/strings.xml").readText()

        val requiredStrings = listOf(
            "spacepro_subwindow_changes_tab",
            "spacepro_files_tab_changes",
            "spacepro_files_tab_browse",
            "spacepro_files_browse_up",
            "spacepro_files_browse_root",
            "spacepro_files_browse_search_placeholder",
            "spacepro_files_browse_search_clear",
            "spacepro_files_browse_searching",
            "spacepro_files_browse_search_empty",
            "spacepro_files_browse_search_local_only",
            "spacepro_files_browse_search_truncated",
            "spacepro_files_browse_loading",
            "spacepro_files_browse_unavailable",
            "spacepro_files_browse_empty",
            "spacepro_files_browse_truncated",
            "spacepro_files_browse_dir_badge",
            "spacepro_files_browse_link_badge",
            "spacepro_files_browse_broken_link",
            "spacepro_files_preview_loading",
            "spacepro_files_preview_too_large",
            "spacepro_files_preview_binary",
            "spacepro_files_preview_empty",
            "spacepro_files_preview_truncated",
        )
        for (name in requiredStrings) {
            val token = "name=\"$name\""
            assertTrue("Missing $name in values/strings.xml", en.contains(token))
            assertTrue("Missing $name in values-zh/strings.xml", zh.contains(token))
            assertTrue("Missing $name in values-ja/strings.xml", ja.contains(token))
        }

        val pluralToken = "<plurals name=\"spacepro_files_browse_search_matches\">"
        assertTrue(en.contains(pluralToken))
        assertTrue(zh.contains(pluralToken))
        assertTrue(ja.contains(pluralToken))
        assertTrue(en.contains("<item quantity=\"one\">%1\$d match</item>"))
        assertTrue(en.contains("<item quantity=\"other\">%1\$d matches</item>"))
        assertTrue(zh.contains("<item quantity=\"other\">%1\$d 个匹配</item>"))
        assertTrue(ja.contains("<item quantity=\"other\">%1\$d 件一致</item>"))
    }
}
