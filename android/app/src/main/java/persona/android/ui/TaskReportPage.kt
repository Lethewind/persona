package persona.android.ui

import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.platform.LocalUriHandler
import persona.core.domain.tasks.TasksStore
import persona.core.navigation.Navigator
import persona.core.navigation.TaskReportRoute
import persona.feature.chat.LocalChatHubLinks
import persona.feature.files.TaskReportContent
import persona.feature.files.TaskReportLoader
import persona.feature.files.openTaskReportPath

@Composable
internal fun TaskReportPage(route: TaskReportRoute, tasks: TasksStore?, navigator: Navigator) {
    val loader = remember(tasks) {
        tasks?.let { store -> TaskReportLoader(store::todoReport) }
    }
    val hubLinks = LocalChatHubLinks.current
    val uriHandler = LocalUriHandler.current
    val onOpenPath: (String) -> Unit = remember(hubLinks, uriHandler) {
        { path ->
            val _ = openTaskReportPath(path, hubLinks, uriHandler::openUri)
        }
    }
    TaskReportContent(route, loader, navigator::back, onOpenPath)
}
