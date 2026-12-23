package persona.android.ui

import android.app.Application
import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.UriHandler
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.RuleChain
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.ServerEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.AssistantViewAnswer
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoReportContent
import persona.core.contracts.generated.ExtensionAssistantHTMLActionInput
import persona.core.contracts.generated.ExtensionViewActionInput
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.TasksStore
import persona.core.navigation.AppTab
import persona.core.navigation.HubFileRoute
import persona.core.navigation.Navigator
import persona.core.navigation.TaskReportRoute
import persona.core.navigation.TodoDetailRoute
import persona.feature.chat.LocalChatHubLinks

@RunWith(AndroidJUnit4::class)
@Config(application = Application::class, sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class TaskReportPageTest {
    private val rule = createAndroidComposeRule<ComponentActivity>()
    @get:Rule val host = RuleChain.outerRule(ComponentActivityHostRule()).around(rule)

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)

    @After fun tearDown() {
        scope.cancel()
    }

    private class ReportTasksApi(
        private val markdown: String,
    ) : TasksApi {
        override val features = MutableStateFlow(emptySet<String>())
        override suspend fun todos() = emptyList<Todo>()
        override suspend fun feed(conversation: String, since: String?) = FeedResponse()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
        override suspend fun viewAction(conversation: String, key: String, input: ExtensionViewActionInput): AssistantViewAnswer = error("unused")
        override suspend fun viewHtmlAction(conversation: String, key: String, input: ExtensionAssistantHTMLActionInput): AssistantViewAnswer = error("unused")
        override suspend fun todoReport(todoId: String, reportId: String, manager: String?): TodoReportContent =
            TodoReportContent(markdown.toByteArray(), "text/markdown")
    }

    private class StubConnection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 16)
        override fun send(message: JsonObject) = true
        override fun reconnect() = Unit
    }

    @Test fun shellWiringRoutesInternalReportLinksThroughHubNavigationAndBack() {
        val opened = mutableListOf<NavKey>()
        val fallbackUris = mutableListOf<String>()
        var backed = 0
        val navigator = object : Navigator {
            override fun navigate(key: NavKey) { opened += key }
            override fun back() { backed += 1 }
            override fun selectTab(tab: AppTab) = Unit
        }
        val tasks = TasksStore(
            ReportTasksApi(
                """
                [related task](/todos/t1)

                [open file](/file?machine=m1&path=README.md&cwd=%2Frepo)

                [bad path](/todos/../settings)
                """.trimIndent(),
            ),
            StubConnection(),
            scope,
        )
        val hubLinks: (String) -> Boolean = { link ->
            openHubPage(link, listOf("https://hub.example.com"), null, emptyList(), AssistantSnapshot(), navigator)
        }

        rule.setContent {
            CompositionLocalProvider(
                LocalChatHubLinks provides hubLinks,
                LocalUriHandler provides object : UriHandler {
                    override fun openUri(uri: String) { fallbackUris += uri }
                },
            ) {
                PersonaTheme(reduceMotion = true) {
                    TaskReportPage(TaskReportRoute("t1", "r1"), tasks, navigator)
                }
            }
        }

        rule.waitUntil(5_000) { rule.onAllNodesWithText("related task").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithText("related task").performClick()
        rule.onNodeWithText("open file").performClick()
        rule.onNodeWithText("bad path").performClick()
        rule.onNodeWithContentDescription("Back").performClick()
        rule.waitForIdle()

        assertEquals(
            listOf<NavKey>(
                TodoDetailRoute("t1"),
                HubFileRoute(machineId = "m1", path = "README.md", cwd = "/repo"),
            ),
            opened,
        )
        assertTrue(fallbackUris.isEmpty())
        assertEquals(1, backed)
    }

    @Test fun unavailableStoreShowsGenericFailureWithoutRetry() {
        val navigator = object : Navigator {
            override fun navigate(key: NavKey) = Unit
            override fun back() = Unit
            override fun selectTab(tab: AppTab) = Unit
        }
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                TaskReportPage(TaskReportRoute("t1", "r1"), tasks = null, navigator = navigator)
            }
        }

        rule.waitUntil(5_000) {
            rule.onAllNodesWithText("The report couldn't be loaded. Check your connection and try again.").fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithTag("task-report-error").assertIsDisplayed()
        rule.onNodeWithText("Retry").assertDoesNotExist()
    }
}
