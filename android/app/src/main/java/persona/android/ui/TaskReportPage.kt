package persona.android.ui

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import persona.android.R
import persona.core.contracts.api.TodoReportContent
import persona.core.contracts.api.TodoReportTooLargeException
import persona.core.designsystem.JEmptyState
import persona.core.designsystem.JLoading
import persona.core.designsystem.JNotice
import persona.core.designsystem.JPage
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.ReadingContent
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.pagePadding
import persona.core.domain.tasks.TasksStore
import persona.core.hub.HubFailure
import persona.core.navigation.Navigator
import persona.core.navigation.TaskReportRoute
import persona.feature.files.FileMarkdown

internal fun interface TaskReportLoader {
    suspend fun load(todoId: String, reportId: String, manager: String?): TodoReportContent
}

internal data class TaskReportDocument(val text: String, val markdown: Boolean)

internal enum class TaskReportFailure { NotFound, Forbidden, TooLarge, Generic }

internal sealed interface TaskReportUiState {
    data object Loading : TaskReportUiState
    data class Ready(val document: TaskReportDocument) : TaskReportUiState
    data class Failed(val failure: TaskReportFailure) : TaskReportUiState
}

@Composable
internal fun TaskReportPage(route: TaskReportRoute, tasks: TasksStore?, navigator: Navigator) {
    val loader = remember(tasks) {
        tasks?.let { store -> TaskReportLoader(store::todoReport) }
    }
    TaskReportContent(route, loader, navigator::back)
}

@Composable
internal fun TaskReportContent(route: TaskReportRoute, loader: TaskReportLoader?, onBack: () -> Unit) {
    var attempt by remember(route) { mutableIntStateOf(0) }
    var state by remember(route, loader, attempt) { mutableStateOf<TaskReportUiState>(TaskReportUiState.Loading) }
    LaunchedEffect(route, loader, attempt) {
        state = TaskReportUiState.Loading
        state = try {
            val source = loader ?: throw UnsupportedOperationException("Task reports unavailable")
            val report = source.load(route.todoId, route.reportId, route.manager)
            TaskReportUiState.Ready(withContext(Dispatchers.Default) { decodeTaskReport(report) })
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            TaskReportUiState.Failed(taskReportFailure(error))
        }
    }
    JPage(
        title = stringResource(R.string.task_report_title),
        onBack = onBack,
        modifier = Modifier.fillMaxSize().testTag("task-report-page"),
    ) { padding ->
        val contentPadding = PaddingValues(
            start = pagePadding,
            end = pagePadding,
            top = padding.calculateTopPadding(),
            bottom = padding.calculateBottomPadding() + Tokens.Space.xl,
        )
        when (val current = state) {
            TaskReportUiState.Loading -> LazyColumn(Modifier.fillMaxSize(), contentPadding = contentPadding) {
                item { JLoading(Modifier.testTag("task-report-loading"), text = stringResource(R.string.task_report_loading)) }
            }
            is TaskReportUiState.Failed -> {
                val message = when (current.failure) {
                    TaskReportFailure.NotFound -> stringResource(R.string.task_report_not_found)
                    TaskReportFailure.Forbidden -> stringResource(R.string.task_report_forbidden)
                    TaskReportFailure.TooLarge -> stringResource(R.string.task_report_too_large)
                    TaskReportFailure.Generic -> stringResource(R.string.task_report_failed)
                }
                val canRetry = loader != null &&
                    (current.failure == TaskReportFailure.Generic || current.failure == TaskReportFailure.NotFound)
                LazyColumn(Modifier.fillMaxSize(), contentPadding = contentPadding) {
                    item {
                        JNotice(
                            message,
                            Modifier.padding(top = Tokens.Space.m).testTag("task-report-error"),
                            status = Status.Error,
                            actionLabel = if (canRetry) stringResource(R.string.app_retry) else null,
                            onAction = if (canRetry) ({ attempt += 1 }) else null,
                        )
                    }
                }
            }
            is TaskReportUiState.Ready -> when {
                current.document.text.isEmpty() -> LazyColumn(Modifier.fillMaxSize(), contentPadding = contentPadding) {
                    item {
                        JEmptyState(
                            title = stringResource(R.string.task_report_empty_title),
                            description = stringResource(R.string.task_report_empty_description),
                            modifier = Modifier.testTag("task-report-empty"),
                        )
                    }
                }
                current.document.markdown -> Box(Modifier.fillMaxSize().testTag("task-report-markdown")) {
                    FileMarkdown(
                        text = current.document.text,
                        base = "",
                        contentPadding = padding,
                        onOpenPath = {},
                        loadImage = { null },
                    )
                }
                else -> LazyColumn(Modifier.fillMaxSize(), contentPadding = contentPadding) {
                    item {
                        ReadingContent {
                            SelectionContainer {
                                Text(
                                    current.document.text,
                                    Modifier.fillMaxWidth().testTag("task-report-plain"),
                                    style = PersonaTheme.type.code,
                                    color = PersonaTheme.palette.ink,
                                )
                            }
                        }
                    }
                }
            }
        }
    }
}

internal fun decodeTaskReport(report: TodoReportContent): TaskReportDocument {
    val mime = report.mime.substringBefore(';').trim().lowercase()
    val binary = report.bytes.take(8192).any { it == 0.toByte() }
    val markdown = !binary && !mime.contains("plain") &&
        (mime.isEmpty() || mime.startsWith("text/") || mime.contains("markdown"))
    val decoded = String(report.bytes, Charsets.UTF_8)
    val text = buildString(decoded.length) {
        decoded.forEach { char ->
            append(if (char == '\u0000' || char.isISOControl() && char !in "\n\r\t") '�' else char)
        }
    }
    return TaskReportDocument(text, markdown)
}

internal fun taskReportFailure(error: Exception): TaskReportFailure = when {
    error is TodoReportTooLargeException -> TaskReportFailure.TooLarge
    error is HubFailure && error.status == 404 -> TaskReportFailure.NotFound
    error is HubFailure && error.status == 403 -> TaskReportFailure.Forbidden
    else -> TaskReportFailure.Generic
}
