package persona.android.di

import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Test
import persona.core.contracts.GroupKeys
import persona.core.contracts.Session
import persona.core.contracts.api.*

class PrivateOutboxRoutingTest {
    @Test fun forwardsOnlyToOwningHubWithOriginalMachineId() = runBlocking {
        val calls = mutableListOf<Pair<Session, OutboxCommand>>()
        val delegate = object : ChatActions {
            override suspend fun isMuted(session: Session) = false
            override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun privateOutbox(session: Session, command: OutboxCommand): OutboxView {
                calls.add(session to command)
                return OutboxView(session.sessionId, "3", true, emptyList())
            }
        }
        val session = Session("pc", "thread")
        val cmd = OutboxCommand("hold", "2", "stable", "text")
        val group = "g9a8b7c6d"
        val machine = GroupKeys.machine("pc", group)
        val grouped = delegate.inGroup(GroupNames(group))
        val routed = routedChatActions(lookup = { if (it == machine) grouped else null })
        assertEquals("3", routed.privateOutbox(session.copy(machineId = machine), cmd).revision)
        val missing = session.copy(machineId = GroupKeys.machine("other", group))
        org.junit.Assert.assertTrue(runCatching { routed.privateOutbox(missing, cmd) }.isFailure)
        assertEquals(listOf(session to cmd), calls)
    }
}
