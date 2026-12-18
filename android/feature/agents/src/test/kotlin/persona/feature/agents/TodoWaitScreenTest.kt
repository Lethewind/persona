package persona.feature.agents

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.time.Instant
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Todo
import persona.core.contracts.generated.TodoWait
import persona.core.contracts.generated.TodoWaitKind
import persona.core.contracts.generated.TodoWaitPRBlocker
import persona.core.contracts.generated.TodoWaitWatch
import persona.core.contracts.generated.TodoWaitWatchRisk
import persona.core.contracts.generated.TodoWaitWatchTrigger
import persona.core.designsystem.PersonaTheme

/** Android renders the hub's typed `wait` directly on To-dos rows (#16170). */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1600dp")
class TodoWaitScreenTest {
    @get:Rule val rule = createComposeRule()

    private val now = Instant.parse("2026-11-18T10:00:00Z")

    private fun todo(wait: TodoWait?) = Todo(
        id = "t1",
        title = "Confirm venue booking",
        createdAt = "2026-11-17T08:00:00Z",
        updatedAt = "2026-11-18T09:00:00Z",
        wait = wait,
    )

    private fun showRow(todo: Todo) {
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                TodosScreen(listOf(todo), emptyList(), null, onBack = {}, onOpenTodo = {}, now = now)
            }
        }
        rule.waitForIdle()
    }

    @Test
    fun rowShowsServerSummaryAndPRBlockers() {
        val wait = TodoWait(
            kind = TodoWaitKind.PrMerge,
            waitingOn = "PR #88",
            reason = "Fix CSV escaping",
            prBlockers = listOf(TodoWaitPRBlocker.ReviewRequired, TodoWaitPRBlocker.ChecksPending),
        )
        showRow(todo(wait))

        rule.onNodeWithTag("todo-wait-line", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("PR #88 · Needs review · Checks running", useUnmergedTree = true).assertExists()
    }

    @Test
    fun rowShowsUsageLimitAndScheduledReset() {
        val wait = TodoWait(
            kind = TodoWaitKind.UsageLimit,
            waitingOn = "Feedback Worker",
            wakeAt = "2026-11-18T12:00:00Z",
            since = "2026-11-18T09:30:00Z",
        )
        showRow(todo(wait))

        rule.onNodeWithText("Feedback Worker reached its usage limit", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Back", substring = true, useUnmergedTree = true).assertExists()
    }

    @Test
    fun rowShowsExternalEventSummary() {
        val wait = TodoWait(
            kind = TodoWaitKind.ExternalEvent,
            waitingOn = "App Store Review",
            reason = "Waiting for App Store review to finish",
            until = "2026-11-21T09:00:00Z",
        )
        showRow(todo(wait))

        rule.onNodeWithText("Waiting for App Store review to finish", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Until", substring = true, useUnmergedTree = true).assertExists()
    }

    @Test
    fun rowShowsDateSummary() {
        val wait = TodoWait(
            kind = TodoWaitKind.Date,
            waitingOn = "Launch day",
            reason = "Wait until launch day morning",
            wakeAt = "2026-11-25T09:00:00Z",
        )
        showRow(todo(wait))

        rule.onNodeWithText("Wait until launch day morning", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Wakes", substring = true, useUnmergedTree = true).assertExists()
    }

    @Test
    fun rowShowsParkedSummary() {
        val wait = TodoWait(
            kind = TodoWaitKind.Parked,
            reason = "Deferred until after quarterly review",
            until = "2026-11-22T09:00:00Z",
        )
        showRow(todo(wait))

        rule.onNodeWithText("Deferred until after quarterly review", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Until", substring = true, useUnmergedTree = true).assertExists()
    }

    @Test
    fun noWaitDrawsNoRowLine() {
        showRow(todo(null))
        rule.onNodeWithTag("todo-wait-line", useUnmergedTree = true).assertDoesNotExist()
    }

    @Test
    fun rowRendersNaturalDatePersonPrAndWatchSummariesWithoutMechanicalPrefixes() {
        var current by mutableStateOf<TodoWait?>(TodoWait(kind = TodoWaitKind.Date, waitingOn = "2026-12-08 00:06"))
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                TodosScreen(listOf(todo(current)), emptyList(), null, onBack = {}, onOpenTodo = {}, now = now)
            }
        }
        rule.waitForIdle()
        rule.onNodeWithText("Auto-recheck Dec 8, 00:06", useUnmergedTree = true).assertExists()

        current = TodoWait(kind = TodoWaitKind.PersonReply, waitingOn = "Alex")
        rule.waitForIdle()
        rule.onNodeWithText("Waiting on Alex to reply", useUnmergedTree = true).assertExists()

        current = TodoWait(kind = TodoWaitKind.PrMerge, waitingOn = "PR #123")
        rule.waitForIdle()
        rule.onNodeWithText("Waiting for PR #123 to merge", useUnmergedTree = true).assertExists()

        current = TodoWait(kind = TodoWaitKind.ExternalEvent, waitingOn = "Waiting for CI")
        rule.waitForIdle()
        rule.onNodeWithText("Waiting for CI", useUnmergedTree = true).assertExists()

        val watch = TodoWaitWatch(
            parkAt = "2026-11-18T09:00:00Z",
            machine = "box-1",
            command = "gh pr view 123",
            intervalS = 60,
            timeoutS = 10,
            trigger = TodoWaitWatchTrigger.ExitCode,
            exitCode = 0,
            risk = TodoWaitWatchRisk.Low,
        )
        current = TodoWait(kind = TodoWaitKind.ExternalEvent, watch = watch)
        rule.waitForIdle()
        rule.onNodeWithText("Watching for a change", useUnmergedTree = true).assertExists()
    }
}
