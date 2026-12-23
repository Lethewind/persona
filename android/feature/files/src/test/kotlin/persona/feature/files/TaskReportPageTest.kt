package persona.feature.files

import android.app.Application
import android.graphics.Bitmap
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.UriHandler
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.awaitCancellation
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.api.TodoReportContent
import persona.core.contracts.api.TodoReportTooLargeException
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.navigation.TaskReportRoute

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class TaskReportPageTest {
    @get:Rule val rule = createComposeRule()

    @Test fun markdownPlainBinaryAndInvalidUtf8FallBackSafely() {
        val markdown = decodeTaskReport(TodoReportContent("# Title".toByteArray(), "text/markdown; charset=utf-8"))
        assertTrue(markdown.markdown)
        assertEquals("# Title", markdown.text)

        val plain = decodeTaskReport(TodoReportContent("plain".toByteArray(), "text/plain"))
        assertFalse(plain.markdown)

        val binary = decodeTaskReport(TodoReportContent(byteArrayOf(65, 0, 66), "application/octet-stream"))
        assertFalse(binary.markdown)
        assertEquals("A\uFFFDB", binary.text)

        val invalidUtf8 = decodeTaskReport(TodoReportContent(byteArrayOf(0xC3.toByte(), 0x28), "text/plain"))
        assertFalse(invalidUtf8.markdown)
        assertEquals("\uFFFD(", invalidUtf8.text)

        assertEquals(TaskReportFailure.NotFound, taskReportFailure(HubFailure(HubError.Server, status = 404)))
        assertEquals(TaskReportFailure.Forbidden, taskReportFailure(HubFailure(HubError.Server, status = 403)))
        assertEquals(TaskReportFailure.Generic, taskReportFailure(HubFailure(HubError.PairingExpired, status = 401)))
        assertEquals(TaskReportFailure.TooLarge, taskReportFailure(TodoReportTooLargeException()))
        assertEquals(TaskReportFailure.Generic, taskReportFailure(HubFailure(HubError.NoNetwork)))
    }

    @Test fun internalLinkResolverAcceptsValidRoutesAndRejectsAbnormalPaths() {
        assertEquals("persona://open/todos/t1", taskReportInternalLink("/todos/t1"))
        assertEquals("persona://open/todos?id=t1", taskReportInternalLink("/todos?id=t1"))
        assertEquals("persona://open/report/t1/r2?manager=work", taskReportInternalLink("/report/t1/r2?manager=work"))
        assertEquals("persona://open/kb/docs/notes%2Fplan.md", taskReportInternalLink("/kb/docs/notes%2Fplan.md"))
        assertEquals(
            "persona://open/file?machine=m1&path=README.md&cwd=%2Frepo",
            taskReportInternalLink("/file?machine=m1&path=README.md&cwd=%2Frepo"),
        )
        assertEquals(
            "persona://open/file?target=%2Fapi%2Fv1%2Fsessions%2Fs1%2Fimage%3Fname%3Da.png",
            taskReportInternalLink("/file?target=%2Fapi%2Fv1%2Fsessions%2Fs1%2Fimage%3Fname%3Da.png"),
        )
        assertEquals("persona://open/s/m1/sess-1?at=item-1", taskReportInternalLink("/s/m1/sess-1?at=item-1"))
        assertEquals("persona://open/todos/t1#details", taskReportInternalLink("/todos/t1#details"))
        assertEquals("persona://open/todos/t1", taskReportInternalLink(" </todos/t1> "))

        val abnormal = listOf(
            "",
            "   ",
            "/",
            "#summary",
            "todos/t1",
            "./todos/t1",
            "../todos/t1",
            "/todos/../settings",
            "/todos/%2e%2e/settings",
            "//evil.example/todos/t1",
            "/unknown/page",
            "/todos/t1?hub=other-hub",
            "/todos/a\\b",
            "/todos/a\nb",
            "/todos/a b",
            "https://example.com/todos/t1",
            "javascript:alert(1)",
        )
        for (path in abnormal) {
            assertNull("Expected abnormal path to be rejected: $path", taskReportInternalLink(path))
        }
    }

    @Test fun openTaskReportPathPrefersHubLinksAndDegradesSafelyOnErrors() {
        val hubCalls = mutableListOf<String>()
        val uriCalls = mutableListOf<String>()

        assertTrue(openTaskReportPath("/todos/t1", openHubLink = { hubCalls += it; true }, openUri = { uriCalls += it }))
        assertEquals(listOf("persona://open/todos/t1"), hubCalls)
        assertTrue(uriCalls.isEmpty())

        assertFalse(openTaskReportPath("/todos/../settings", openHubLink = { hubCalls += it; true }, openUri = { uriCalls += it }))
        assertEquals(1, hubCalls.size)
        assertTrue(uriCalls.isEmpty())

        assertTrue(openTaskReportPath("/report/t1/r2?manager=work", openHubLink = null, openUri = { uriCalls += it }))
        assertEquals(listOf("persona://open/report/t1/r2?manager=work"), uriCalls)

        assertFalse(openTaskReportPath("/todos/t1", openHubLink = null, openUri = { throw IllegalStateException("no activity") }))
    }

    @Test fun clickingInternalAndExternalMarkdownLinksRoutesOrDegradesSafely() {
        val openedUris = mutableListOf<String>()
        val loader = TaskReportLoader { _, _, _ ->
            TodoReportContent(
                """
                [related task](/todos/t1)

                [next report](/report/t1/r2?manager=work)

                [repo file](/file?machine=m1&path=README.md&cwd=%2Frepo)

                [bad traversal](/todos/../settings)

                [unknown path](/does-not-exist)

                [section anchor](#summary)

                [external docs](https://example.com/docs)
                """.trimIndent().toByteArray(),
                "text/markdown",
            )
        }
        rule.setContent {
            CompositionLocalProvider(LocalUriHandler provides object : UriHandler {
                override fun openUri(uri: String) { openedUris += uri }
            }) {
                PersonaTheme(reduceMotion = true) {
                    TaskReportContent(TaskReportRoute("t1", "r1"), loader, onBack = {})
                }
            }
        }

        rule.waitUntil(5_000) { rule.onAllNodesWithText("related task").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithText("related task").performClick()
        rule.onNodeWithText("next report").performClick()
        rule.onNodeWithText("repo file").performClick()
        rule.onNodeWithText("bad traversal").performClick()
        rule.onNodeWithText("unknown path").performClick()
        rule.onNodeWithText("section anchor").performClick()
        rule.onNodeWithText("external docs").performClick()
        rule.waitForIdle()

        assertEquals(
            listOf(
                "persona://open/todos/t1",
                "persona://open/report/t1/r2?manager=work",
                "persona://open/file?machine=m1&path=README.md&cwd=%2Frepo",
                "https://example.com/docs",
            ),
            openedUris,
        )
    }

    @Test fun notFoundRetriesWithTheSameExplicitManager() {
        var attempts = 0
        val loader = TaskReportLoader { todoId, reportId, manager ->
            attempts += 1
            assertEquals("t1", todoId)
            assertEquals("r1", reportId)
            assertEquals("mgr-work", manager)
            if (attempts == 1) throw HubFailure(HubError.Server, status = 404)
            TodoReportContent("# Release checklist".toByteArray(), "text/markdown")
        }
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                TaskReportContent(TaskReportRoute("t1", "r1", "mgr-work"), loader, onBack = {})
            }
        }

        rule.waitUntil(5_000) { rule.onAllNodesWithText("This report couldn't be found.").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithTag("task-report-error").assertIsDisplayed()
        rule.onNodeWithText("Retry").performClick()
        rule.waitUntil(5_000) { rule.onAllNodesWithText("Release checklist").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithTag("task-report-markdown").assertIsDisplayed()
        assertEquals(2, attempts)
    }

    @Test fun forbiddenAndTooLargeDoNotOfferRetry() {
        var route by mutableStateOf(TaskReportRoute("t1", "forbidden"))
        val loader = TaskReportLoader { _, reportId, _ ->
            if (reportId == "forbidden") throw HubFailure(HubError.Server, status = 403)
            throw TodoReportTooLargeException()
        }
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                TaskReportContent(route, loader, onBack = {})
            }
        }

        rule.waitUntil(5_000) {
            rule.onAllNodesWithText("You don't have access to this report.").fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithText("Retry").assertDoesNotExist()
        rule.runOnIdle { route = TaskReportRoute("t1", "large") }
        rule.waitUntil(5_000) {
            rule.onAllNodesWithText("This report is too large to open here.").fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithText("Retry").assertDoesNotExist()
    }

    @Test fun emptyAndPlainContentHaveDedicatedReaderStates() {
        var route by mutableStateOf(TaskReportRoute("t1", "empty"))
        val loader = TaskReportLoader { _, reportId, _ ->
            if (reportId == "empty") TodoReportContent(ByteArray(0), "text/markdown")
            else TodoReportContent("plain text".toByteArray(), "text/plain")
        }
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                TaskReportContent(route, loader, onBack = {})
            }
        }

        rule.waitUntil(5_000) { rule.onAllNodesWithText("Report is empty").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithTag("task-report-empty").assertIsDisplayed()
        rule.runOnIdle { route = TaskReportRoute("t1", "plain") }
        rule.waitUntil(5_000) { rule.onAllNodesWithText("plain text").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithTag("task-report-plain").assertIsDisplayed()
    }

    @Test fun changingReportCancelsTheSlowLoadAndNeverShowsItsLateContent() {
        val oldStarted = CompletableDeferred<Unit>()
        val oldCancelled = CompletableDeferred<Unit>()
        val releaseOld = CompletableDeferred<Unit>()
        var route by mutableStateOf(TaskReportRoute("old", "r1"))
        val loader = TaskReportLoader { todoId, _, _ ->
            if (todoId == "old") {
                oldStarted.complete(Unit)
                try {
                    releaseOld.await()
                    TodoReportContent("# Old report".toByteArray(), "text/markdown")
                } finally {
                    oldCancelled.complete(Unit)
                }
            } else {
                TodoReportContent("# New report".toByteArray(), "text/markdown")
            }
        }
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                TaskReportContent(route, loader, onBack = {})
            }
        }

        rule.waitUntil(5_000) { oldStarted.isCompleted }
        rule.runOnIdle { route = TaskReportRoute("new", "r2") }
        rule.waitUntil(5_000) {
            rule.onAllNodesWithText("New report").fetchSemanticsNodes().isNotEmpty() && oldCancelled.isCompleted
        }
        releaseOld.complete(Unit)
        rule.onNodeWithText("New report").assertIsDisplayed()
        rule.onNodeWithText("Old report").assertDoesNotExist()
    }

    @Test fun changingLoaderClearsThePreviousGroupContentImmediately() {
        val old = TaskReportLoader { _, _, _ ->
            TodoReportContent("# Old group".toByteArray(), "text/markdown")
        }
        var loader by mutableStateOf(old)
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                TaskReportContent(TaskReportRoute("t1", "r1"), loader, onBack = {})
            }
        }
        rule.waitUntil(5_000) { rule.onAllNodesWithText("Old group").fetchSemanticsNodes().isNotEmpty() }

        rule.runOnIdle {
            loader = TaskReportLoader { _, _, _ -> awaitCancellation() }
        }

        rule.onNodeWithTag("task-report-loading").assertIsDisplayed()
        rule.onNodeWithText("Old group").assertDoesNotExist()
    }

    @Test fun captureMarkdownReaderInEveryStyleLightAndDark() = captureMarkdownReader()

    @Test @Config(fontScale = 2f)
    fun captureMarkdownReaderAtLargestText() = captureMarkdownReader()

    private fun captureMarkdownReader() {
        val out = File(System.getProperty("persona.shots") ?: "build/task-report-shots").also { it.mkdirs() }
        val textScale = ApplicationProvider.getApplicationContext<Application>().resources.configuration.fontScale.toInt()
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        val loader = TaskReportLoader { _, _, _ ->
            TodoReportContent(
                "# Release checklist\n\n- Verify navigation\n- Read the report\n\n**Ready to review.**".toByteArray(),
                "text/markdown",
            )
        }
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                TaskReportContent(TaskReportRoute("t1", "r1"), loader, onBack = {})
            }
        }
        rule.waitUntil(5_000) { rule.onAllNodesWithText("Release checklist").fetchSemanticsNodes().isNotEmpty() }

        for (currentStyle in AppStyle.entries) for (currentDark in listOf(false, true)) {
            rule.runOnIdle { style = currentStyle; dark = currentDark }
            rule.waitForIdle()
            val bitmap = rule.onNodeWithTag("task-report-page").captureToImage().asAndroidBitmap()
            val name = "task-report-${currentStyle.name.lowercase()}-${if (currentDark) "dark" else "light"}-text-$textScale.png"
            File(out, name).outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
        }
    }
}
