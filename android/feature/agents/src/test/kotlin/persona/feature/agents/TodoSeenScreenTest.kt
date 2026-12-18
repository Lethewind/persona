package persona.feature.agents

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.getUnclippedBoundsInRoot
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.time.Instant
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Direction
import persona.core.contracts.DirectionTask
import persona.core.contracts.DirectionTaskState
import persona.core.contracts.DirectionTree
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.Supervision
import persona.core.contracts.TODO_VIEW_FEATURE
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoSummary
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.AppStyle
import persona.core.designsystem.FeedbackAction
import persona.core.designsystem.FeedbackNotice
import persona.core.designsystem.JToastHost
import persona.core.designsystem.JToastState
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.ToastTopBarClearance
import persona.core.domain.tasks.TasksStore

/** Android's #5707 controls: synthetic to-dos only; every style, light/dark, and 200% text. */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1400dp-xhdpi")
class TodoSeenScreenTest {
    @get:Rule val rule = createComposeRule()

    private val now = Instant.parse("2026-11-05T09:30:00Z")
    private val notes = Todo("notes", title = "Write the release notes", notes = "Synthetic release summary",
        origin = "conv", createdAt = "2026-11-05T07:30:00Z", updatedAt = "2026-11-05T09:00:00Z",
        agents = listOf(TodoAgent(machineId = "m", sessionId = "notes")))
    private val noteSession = Session(machineId = "m", sessionId = "notes", state = "unread", status = "idle",
        updatedAt = "2026-11-05T09:00:00Z")
    private val open = Todo("open", title = "Back up the NAS", createdAt = "2026-11-05T08:00:00Z")

    private class Api(var rows: List<Todo>, supported: Boolean = true, todoView: Boolean = false) : TasksApi {
        override val features = MutableStateFlow(buildSet {
            if (supported) add("todo_seen")
            if (todoView) add(TODO_VIEW_FEATURE)
        })
        val sent = mutableListOf<Pair<String, Boolean>>()
        val doneWrites = mutableListOf<Pair<String, Boolean>>()
        val deleted = mutableListOf<String>()
        var gate: CompletableDeferred<Unit>? = null
        var doneGate: CompletableDeferred<Unit>? = null
        var failure: Throwable? = null
        override suspend fun todos(): List<Todo> = rows
        override suspend fun patchTodo(id: String, title: String?, notes: String?, done: Boolean?): Todo {
            checkNotNull(done)
            doneWrites += id to done
            doneGate?.await()
            val updated = rows.first { it.id == id }.copy(doneAt = if (done) "2026-11-05T09:31:00Z" else null)
            rows = rows.map { if (it.id == id) updated else it }
            return updated
        }
        override suspend fun deleteTodo(id: String) {
            deleted += id
            rows = rows.filterNot { it.id == id }
        }
        override suspend fun setTodoSeen(id: String, seen: Boolean): Todo {
            sent += id to seen
            gate?.await()
            failure?.let { throw it }
            val updated = rows.first { it.id == id }.copy(seenAt = if (seen) "2026-11-05T09:31:00Z" else null)
            rows = rows.map { if (it.id == id) updated else it }
            return updated
        }
        override suspend fun feed(conversation: String, since: String?) = FeedResponse()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }

    private class Connection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class Notes : AppFeedback {
        val failures = mutableListOf<Throwable>()
        val notices = mutableListOf<Pair<String, FeedbackAction?>>()
        val toast = JToastState()
        override fun failure(error: Throwable, operation: Boolean) = true.also { failures += error }
        override fun notice(message: String) = true.also { notices += message to null }
        override fun notice(message: String, action: FeedbackAction) = true.also {
            notices += message to action
            toast.show(FeedbackNotice(message, action))
        }
    }

    private val feedback = Notes()
    private lateinit var store: TasksStore
    private var shotStyle by mutableStateOf(AppStyle.Glass)
    private var shotDark by mutableStateOf(false)
    private var shotHeight by mutableStateOf(900)

    private fun openList(api: Api, style: AppStyle = AppStyle.Glass, dark: Boolean = false, height: Int = 900,
                         directions: DirectionTree? = null, showToast: Boolean = false, fontScale: Float? = null) {
        store = TasksStore(api, Connection(), CoroutineScope(Dispatchers.Unconfined))
        store.reloadTodos()
        shotStyle = style
        shotDark = dark
        shotHeight = height
        rule.setContent {
            val density = LocalDensity.current
            CompositionLocalProvider(LocalDensity provides (fontScale?.let { Density(density.density, it) } ?: density)) {
                PersonaTheme(darkTheme = shotDark, reduceMotion = true, style = shotStyle) {
                    CompositionLocalProvider(LocalAppFeedback provides feedback) {
                        val todos by store.todos.collectAsState()
                        Box(Modifier.testTag("shot").width(400.dp).height(shotHeight.dp).background(PersonaTheme.palette.background)) {
                            TodosScreen(todos, listOf(noteSession), store, onBack = {}, onOpenTodo = {}, now = now,
                                directions = directions)
                            if (showToast) JToastHost(feedback.toast, Modifier.align(Alignment.TopCenter).padding(top = ToastTopBarClearance))
                        }
                    }
                }
            }
        }
        rule.waitForIdle()
    }

    private fun sectionAbsent(name: String) =
        rule.onAllNodesWithText(name, substring = true).fetchSemanticsNodes().isEmpty()

    private fun assertNotesInCheckAndClose(label: String = "Check and close") {
        val heading = rule.onNodeWithText(label)
        val row = rule.onNodeWithText(notes.title)
        heading.assertIsDisplayed()
        row.assertIsDisplayed()
        heading.performClick()
        row.assertDoesNotExist()
        heading.performClick()
        row.assertIsDisplayed()
    }

    @Test fun doneSwipeUndoWaitsForTheFirstWriteAndCannotDelete() {
        val api = Api(listOf(open)).apply { doneGate = CompletableDeferred() }
        openList(api, showToast = true)
        swipeDone()
        assertTrue(store.todos.value.single().doneAt != null)
        assertEquals(listOf("open" to true), api.doneWrites)
        assertNotNull(store.todos.value.single().doneAt)
        rule.onNodeWithText("Undo").performClick()
        assertEquals(listOf("open" to true), api.doneWrites)
        api.doneGate!!.complete(Unit)
        rule.waitForIdle()
        assertEquals(listOf("open" to true, "open" to false), api.doneWrites)
        assertEquals(null, store.todos.value.single().doneAt)
        assertTrue(api.deleted.isEmpty())
    }

    @Test fun undoToastShotsInEveryStyleAndTheme() {
        val api = Api(listOf(open))
        openList(api, showToast = true)
        for (style in AppStyle.entries) for (dark in listOf(false, true)) {
            rule.runOnIdle { shotStyle = style; shotDark = dark }
            swipeDone()
            rule.onNodeWithText("Undo").assertExists()
            saveShot("todos-undo-${style.name.lowercase()}-${if (dark) "dark" else "light"}.png")
            rule.onNodeWithText("Undo").performClick()
            rule.waitForIdle()
        }
    }

    private fun swipeDone() {
        val actions = rule.onNodeWithText(open.title).fetchSemanticsNode().config.getOrNull(SemanticsActions.CustomActions).orEmpty()
        assertEquals(listOf("Done"), actions.map { it.label })
        rule.runOnIdle { actions.single().action() }
        rule.waitForIdle()
    }

    @Test fun gotItMovesToCheckAndCloseAtOnceAndUndoRestoresJustFinished() {
        val api = Api(listOf(notes, open)).apply { gate = CompletableDeferred() }
        openList(api)
        rule.onNodeWithText("Got it").performClick()
        rule.waitForIdle()
        assertTrue("row left Just finished before the hub answered", sectionAbsent("Delivered · awaiting review"))
        assertNotesInCheckAndClose()
        rule.onNodeWithText("Done").assertDoesNotExist()
        assertEquals(listOf("notes" to true), api.sent)
        val (message, undo) = feedback.notices.single()
        assertEquals("Moved to Check and close", message)
        assertEquals("Undo", undo?.label)
        api.gate!!.complete(Unit)
        rule.waitForIdle()
        undo!!.run()
        rule.waitForIdle()
        assertEquals(listOf("notes" to true, "notes" to false), api.sent)
        assertTrue("Undo restored Just finished", !sectionAbsent("Delivered · awaiting review"))
        rule.onNodeWithText("Check and close").assertDoesNotExist()
        assertTrue(feedback.failures.isEmpty())
    }

    @Test fun hubViewShowsActiveFinishedSeenInCheckAndClose() {
        val seenView = TodoSummary(TodoPhase.Todo, TodoListSection.Todo, TodoReason.FinishedSeen, seen = true)
        val seen = notes.copy(seenAt = "2026-11-04T08:00:00Z", view = seenView)
        val inactive = open.copy(id = "inactive", title = "Inactive delivery", view = seenView.copy(inactive = "2026-11-02T08:00:00Z"))
        val justFinished = open.copy(id = "fresh", title = "Fresh delivery",
            view = TodoSummary(TodoPhase.Ready, TodoListSection.JustFinished, TodoReason.FinishedUnseen))
        openList(Api(listOf(seen, open, inactive, justFinished), todoView = true))

        val justFinishedTop = rule.onNodeWithTag("todos-section-just-finished").getUnclippedBoundsInRoot().top
        val checkTop = rule.onNodeWithText("Check and close").getUnclippedBoundsInRoot().top
        assertTrue(justFinishedTop < checkTop)
        assertNotesInCheckAndClose()
        rule.onNodeWithText("Check and close").performClick()
        rule.onNodeWithText(inactive.title).assertIsDisplayed()

        rule.onNodeWithText("Got it").performClick()
        assertEquals("Marked as seen", feedback.notices.single().first)
        rule.onNodeWithText(justFinished.title).assertIsDisplayed()
    }

    @Test fun openConcernGotItMovesToOtherOpenWithMatchingFeedback() {
        val api = Api(listOf(notes.copy(kind = "concern")))
        openList(api)
        rule.onNodeWithText("Got it").performClick()
        rule.waitForIdle()
        assertEquals(listOf("notes" to true), api.sent)
        assertEquals("Moved to Other open", feedback.notices.single().first)
        assertTrue("the open concern left Just finished", sectionAbsent("Delivered · awaiting review"))
        assertTrue("and joined Other open", !sectionAbsent("Other open"))
    }

    @Test fun aRefusedWritePutsTheRowBackAndSaysWhy() {
        val api = Api(listOf(notes)).apply { failure = IllegalStateException("hub unavailable") }
        openList(api)
        rule.onNodeWithText("Got it").performClick()
        rule.waitForIdle()
        assertTrue("the refused row is back", !sectionAbsent("Delivered · awaiting review"))
        assertEquals("hub unavailable", feedback.failures.single().message)
    }

    @Test fun aHubWithoutTheCapabilityOffersNeitherAction() {
        val api = Api(listOf(notes), supported = false)
        openList(api)
        assertTrue(sectionAbsent("Got it"))
        assertTrue(api.sent.isEmpty())
    }

    @Test fun openingAnotherSectionDoesNotMarkItSeen() {
        val api = Api(listOf(open))
        openList(api)
        assertTrue(api.sent.isEmpty())
    }

    @Test fun supervisedDeliveryOffersNoFalseDoneAction() {
        val supervised = notes.copy(supervision = Supervision(supervisor = "main", state = "pending_review"))
        val api = Api(listOf(supervised))
        openList(api)
        assertTrue("Seen is not acceptance", sectionAbsent("Got it"))
        assertTrue("still awaiting review", !sectionAbsent("Delivered · awaiting review"))
    }

    @Test fun directionGroupingOffersSeenOnlyForAnOrdinaryDelivery() {
        val supervised = notes.copy(id = "supervised", title = "Supervised delivery",
            supervision = Supervision(supervisor = "main", state = "pending_review"))
        val tree = DirectionTree(listOf(Direction("main", secretary = true, tasks = listOf(
            DirectionTask(notes.id, state = DirectionTaskState.Review),
            DirectionTask(supervised.id, state = DirectionTaskState.Review),
        ))))
        openList(Api(listOf(notes, supervised)), directions = tree)
        rule.onNodeWithTag("todos-filter").performClick()
        rule.onNodeWithText("Pinned").performClick()
        rule.waitForIdle()
        rule.onAllNodesWithText("Got it").assertCountEquals(1)
    }

    @Test fun englishCopy() {
        openList(Api(listOf(notes)))
        rule.onNodeWithText("Got it").performClick()
        assertEquals("Moved to Check and close", feedback.notices.single().first)
        rule.onNodeWithText("Check and close").assertExists()
    }

    @Config(sdk = [35], qualifiers = "zh-w400dp-h1400dp-xhdpi")
    @Test fun chineseCopy() {
        openList(Api(listOf(notes)))
        rule.onNodeWithText("知道了").performClick()
        assertEquals("已移至「待你确认完成」", feedback.notices.single().first)
        rule.onNodeWithText("待你确认完成").assertExists()
    }

    @Config(sdk = [35], qualifiers = "ja-w400dp-h1400dp-xhdpi")
    @Test fun japaneseCopy() {
        openList(Api(listOf(notes)))
        rule.onNodeWithText("了解").performClick()
        assertEquals("「完了の確認待ち」に移動しました", feedback.notices.single().first)
        rule.onNodeWithText("完了の確認待ち").assertExists()
    }

    @Test fun shotsInEveryStyleAndTheme() {
        openList(Api(listOf(notes, open)))
        for (style in AppStyle.entries) for (dark in listOf(false, true)) {
            rule.runOnIdle { shotStyle = style; shotDark = dark }
            shot(style, dark, false)
        }
    }

    @Config(sdk = [35], qualifiers = "en-w400dp-h1400dp-xhdpi", fontScale = 2f)
    @Test fun shotsAtTheLargestTextSize() {
        openList(Api(listOf(notes, open)), height = 1400)
        for (style in AppStyle.entries) for (dark in listOf(false, true)) {
            rule.runOnIdle { shotStyle = style; shotDark = dark }
            shot(style, dark, true)
        }
    }

    @Test fun checkAndCloseShots() = checkAndCloseShots(large = false)

    @Config(sdk = [35], qualifiers = "en-w400dp-h1400dp-xhdpi", fontScale = 2f)
    @Test fun checkAndCloseShotsAtTheLargestTextSize() = checkAndCloseShots(large = true)

    private fun checkAndCloseShots(large: Boolean) {
        val seen = notes.copy(seenAt = now.toString())
        openList(Api(listOf(seen, open)), style = AppStyle.Glass,
            height = if (large) 1400 else 900, fontScale = if (large) 2f else null)
        val themes = listOf(false, true)
        // Save both frames before checking the new section so this test can also capture the old list.
        for (dark in themes) {
            rule.runOnIdle { shotDark = dark }
            saveShot("todos-check-${if (dark) "dark" else "light"}${if (large) "-large" else ""}.png")
        }
        for (dark in themes) {
            rule.runOnIdle { shotDark = dark }
            assertNotesInCheckAndClose()
            rule.onNodeWithText("Done").assertDoesNotExist()
        }
    }

    private fun shot(style: AppStyle, dark: Boolean, large: Boolean) {
        rule.onNodeWithText("Got it").assertExists()
        val name = "todos-seen-${style.name.lowercase()}-${if (dark) "dark" else "light"}${if (large) "-large" else ""}.png"
        saveShot(name)
    }

    private fun saveShot(name: String) {
        val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
        val out = File(System.getProperty("persona.shots") ?: "build/todo-seen-shots").also { it.mkdirs() }
        File(out, name).outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
    }
}
