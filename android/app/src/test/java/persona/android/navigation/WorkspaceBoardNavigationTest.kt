package persona.android.navigation

import android.app.Application
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.RuleChain
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.android.ui.ComponentActivityHostRule
import persona.android.ui.ShellSidebarPage
import persona.android.ui.ShellTopNavigationPages
import persona.core.designsystem.JHue
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.SidebarIconColors
import persona.core.navigation.AppTab
import persona.core.navigation.AssistantRoute
import persona.core.navigation.TaskReportRoute
import persona.core.navigation.TodoDetailRoute
import persona.core.navigation.WorkspaceBoardRoute

@RunWith(AndroidJUnit4::class)
@Config(application = Application::class, sdk = [35])
class WorkspaceBoardNavigationTest {
    private val rule = createComposeRule()
    @get:Rule val host = RuleChain.outerRule(ComponentActivityHostRule()).around(rule)

    @Test fun workspaceBoardRouteBehavesAsRetainedSidebarPlaceRoot() {
        assertTrue(retainsSidebarComposition(WorkspaceBoardRoute))
        assertTrue(isSidebarPlaceRoot(WorkspaceBoardRoute))
        assertEquals(WorkspaceBoardRoute, placeRootFor(WorkspaceBoardRoute))
        assertEquals("workspace-board", sidebarHostId(WorkspaceBoardRoute))
        assertEquals("workspace-board", sidebarShadeKey(WorkspaceBoardRoute))

        val pageRoots = SidebarPageRoots()
        val hosts = SidebarRootHosts(mutableListOf(AssistantRoute))
        val step = pageRoots.select(WorkspaceBoardRoute, emptyList())
        pageRoots.markOpenedAsRoot(WorkspaceBoardRoute)
        hosts.activate(step.root, step.stack)
        assertEquals("workspace-board", hosts.currentId())
        assertEquals(listOf<NavKey>(WorkspaceBoardRoute), hosts.current.toList())

        val drilled = pageRoots.drill(TodoDetailRoute("t-9"), hosts.current.drop(1))
        hosts.activate(drilled.root, drilled.stack)
        assertEquals(listOf<NavKey>(WorkspaceBoardRoute, TodoDetailRoute("t-9")), hosts.current.toList())

        hosts.foldOntoConversation()
        assertEquals(listOf<NavKey>(AssistantRoute, WorkspaceBoardRoute, TodoDetailRoute("t-9")), hosts.current.toList())
    }

    @Test fun taskReportKeepsTheAssistantSecondaryPaneContract() {
        val route = TaskReportRoute("t1", "r1")
        val policy = assistantPanePolicy(AppTab.Persona, listOf(AssistantRoute, route), regular = true, widePhone = false)
        assertTrue(policy.keepSharedSidebar)
        assertTrue(policy.singleRightStack)
        assertTrue(isSidebarPlaceRoot(route))
        assertFalse(retainsSidebarComposition(route))
        assertEquals("task-report:0::2:t1:r1", sidebarHostId(route))
        assertTrue(sidebarHostId(route) != sidebarHostId(route.copy(manager = "work")))
        val evidence = assistantStackEvidence(route)
        assertEquals("todos/report", evidence.route)
        assertEquals("r1", evidence.selectedKey)
    }

    @Test fun shellTopNavigationPagesEmitsWorkspaceBoardEntryWithCanonicalYellowHue() {
        var pages: List<ShellSidebarPage> = emptyList()
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                pages = ShellTopNavigationPages(
                    starredState = null,
                    showLarkMessages = false,
                    merged = false,
                    hasMetrics = true,
                    extensionPages = emptyList(),
                    showWorkspaceBoard = true,
                )
            }
        }
        rule.waitForIdle()
        val page = pages.single { it.item.key == "workspace-board" }
        assertEquals(WorkspaceBoardRoute, page.destination)
        val entry = page.item
        assertEquals(JHue.Yellow, SidebarIconColors.resolveHue(entry.key, entry.iconHue))
    }
}
