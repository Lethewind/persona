package persona.core.designsystem

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * The compact history row's activity mark follows Scheme A (#51729):
 * foreground reply spins amber; background-only work / child work uses the neutral breathing waveform;
 * background-only wait uses the clock icon; Needs You / Unread keep their still dot.
 */
class SidebarHistoryRowTest {
    @Test fun ownForegroundWorkingConversationSpins() {
        assertEquals(SidebarRowMarkKind.ForegroundWorking, resolveSidebarRowMarkKind(Status.Working, working = false))
        assertEquals(SidebarRowMarkKind.ForegroundWorking, resolveSidebarRowMarkKind(Status.Working, working = true))
        assertTrue(sidebarHistoryRowSpins(Status.Working, working = false))
        assertTrue(sidebarHistoryRowSpins(Status.Working, working = true))
    }

    @Test fun ownBackgroundWorkingUsesBackgroundRunningMark() {
        assertEquals(
            SidebarRowMarkKind.BackgroundRunning,
            resolveSidebarRowMarkKind(Status.Working, working = false, backgroundOnly = true, backgroundWaiting = false),
        )
        assertFalse(sidebarHistoryRowSpins(Status.Working, working = false, backgroundOnly = true, backgroundWaiting = false))
    }

    @Test fun idleLeadWithAgentsWorkingUsesBackgroundRunningMark() {
        assertEquals(SidebarRowMarkKind.BackgroundRunning, resolveSidebarRowMarkKind(Status.Idle, working = true))
        assertEquals(SidebarRowMarkKind.BackgroundRunning, resolveSidebarRowMarkKind(Status.Offline, working = true))
        assertEquals(
            SidebarRowMarkKind.BackgroundRunning,
            resolveSidebarRowMarkKind(Status.Working, working = true, backgroundOnly = true, backgroundWaiting = true),
        )
        assertFalse(sidebarHistoryRowSpins(Status.Idle, working = true))
        assertFalse(sidebarHistoryRowSpins(Status.Offline, working = true))
    }

    @Test fun backgroundWaitingWithoutActiveChildrenUsesBackgroundWaitingMark() {
        assertEquals(
            SidebarRowMarkKind.BackgroundWaiting,
            resolveSidebarRowMarkKind(Status.Working, working = false, backgroundOnly = true, backgroundWaiting = true),
        )
        // Stale backgroundWaiting on an Idle session must stay a quiet Idle dot.
        assertEquals(
            SidebarRowMarkKind.StatusDot,
            resolveSidebarRowMarkKind(Status.Idle, working = false, backgroundOnly = false, backgroundWaiting = true),
        )
        assertFalse(sidebarHistoryRowSpins(Status.Working, working = false, backgroundOnly = true, backgroundWaiting = true))
    }

    @Test fun needsYouKeepsItsDotOverWorkingAndBackgroundFlags() {
        assertEquals(
            SidebarRowMarkKind.StatusDot,
            resolveSidebarRowMarkKind(Status.NeedsYou, working = true, backgroundOnly = true, backgroundWaiting = true),
        )
        assertFalse(sidebarHistoryRowSpins(Status.NeedsYou, working = true))
    }

    @Test fun unreadKeepsItsDotOverWorkingAndBackgroundFlags() {
        assertEquals(
            SidebarRowMarkKind.StatusDot,
            resolveSidebarRowMarkKind(Status.Unread, working = true, backgroundOnly = true, backgroundWaiting = true),
        )
        assertFalse(sidebarHistoryRowSpins(Status.Unread, working = true))
    }

    @Test fun errorAndIdleWithoutWorkStayStatusDot() {
        assertEquals(SidebarRowMarkKind.StatusDot, resolveSidebarRowMarkKind(Status.Error, working = false))
        assertEquals(SidebarRowMarkKind.StatusDot, resolveSidebarRowMarkKind(Status.Idle, working = false))
        assertFalse(sidebarHistoryRowSpins(Status.Idle, working = false))
    }
}
