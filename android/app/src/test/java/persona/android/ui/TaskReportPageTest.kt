package persona.android.ui

import android.app.Application
import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.assertDoesNotExist
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createAndroidComposeRule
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
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.RuleChain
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
@Config(application = Application::class, sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class TaskReportPageTest {
    private val rule = createAndroidComposeRule<ComponentActivity>()
    @get:Rule val host = RuleChain.outerRule(ComponentActivityHostRule()).around(rule)

    @Test fun markdownPlainBinaryAndInvalidUtf8FallBackSafely() {
        val markdown = decodeTaskReport(TodoReportContent("# Title".toByteArray(), "text/markdown; charset=utf-8"))
        assertTrue(markdown.markdown)
        assertEquals("# Title", markdown.text)

        val plain = decodeTaskReport(TodoReportContent("plain".toByteArray(), "text/plain"))
        assertFalse(plain.markdown)

        val binary = decodeTaskReport(TodoReportContent(byteArrayOf(65, 0, 66), "application/octet-stream"))
        assertFalse(binary.markdown)
        assertEquals("A�B", binary.text)

        val invalidUtf8 = decodeTaskReport(TodoReportContent(byteArrayOf(0xC3.toByte(), 0x28), "text/plain"))
        assertFalse(invalidUtf8.markdown)
        assertEquals("�(", invalidUtf8.text)

        assertEquals(TaskReportFailure.NotFound, taskReportFailure(HubFailure(HubError.Server, status = 404)))
        assertEquals(TaskReportFailure.Forbidden, taskReportFailure(HubFailure(HubError.Server, status = 403)))
        assertEquals(TaskReportFailure.Generic, taskReportFailure(HubFailure(HubError.PairingExpired, status = 401)))
        assertEquals(TaskReportFailure.TooLarge, taskReportFailure(TodoReportTooLargeException()))
        assertEquals(TaskReportFailure.Generic, taskReportFailure(HubFailure(HubError.NoNetwork)))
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
                TaskReportContent(TaskReportRoute("t1", "r1", "mgr-work"), loader) {}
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
                TaskReportContent(route, loader) {}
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
                TaskReportContent(route, loader) {}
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
                TaskReportContent(route, loader) {}
            }
        }

        rule.waitUntil(5_000) { oldStarted.isCompleted }
        rule.runOnIdle { route = TaskReportRoute("new", "r2") }
        rule.waitUntil(5_000) {
            oldCancelled.isCompleted && rule.onAllNodesWithText("New report").fetchSemanticsNodes().isNotEmpty()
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
                TaskReportContent(TaskReportRoute("t1", "r1"), loader) {}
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
                TaskReportContent(TaskReportRoute("t1", "r1"), loader) {}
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
