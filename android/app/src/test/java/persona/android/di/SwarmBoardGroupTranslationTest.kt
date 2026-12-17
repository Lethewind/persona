package persona.android.di

import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.GroupKeys
import persona.core.contracts.SessionKey
import persona.core.contracts.SwarmBoardResponse
import persona.core.contracts.SwarmMember
import persona.core.contracts.api.SwarmBoardApi
import persona.core.contracts.api.SwarmBoardReadResult

class SwarmBoardGroupTranslationTest {
    @Test fun swarmBoardApiInGroupStripsRequestMachineIdAndNamespacesResponseMachineIds() = runBlocking {
        val seenSessionKeys = mutableListOf<SessionKey>()
        val seenAssistantMachines = mutableListOf<String?>()

        val rawApi = object : SwarmBoardApi {
            override suspend fun sessionSwarm(
                session: SessionKey,
                sinceSeq: Long,
                limit: Int?,
                summary: Boolean,
            ): SwarmBoardReadResult {
                seenSessionKeys += session
                return SwarmBoardReadResult.Loaded(
                    SwarmBoardResponse(
                        present = true,
                        active = true,
                        machineId = "dev-box",
                        sessionId = session.sessionId,
                        members = listOf(
                            SwarmMember(name = "worker-1", role = "worker", state = "working", sessionId = "agy2-w1", machineId = "dev-box"),
                        ),
                    ),
                )
            }

            override suspend fun assistantSwarm(
                conversationId: String,
                machineId: String?,
                manager: String?,
                sinceSeq: Long,
                limit: Int?,
                summary: Boolean,
            ): SwarmBoardReadResult {
                seenAssistantMachines += machineId
                return SwarmBoardReadResult.Loaded(
                    SwarmBoardResponse(
                        present = true,
                        active = false,
                        machineId = "dev-box",
                        sessionId = conversationId,
                        members = listOf(
                            SwarmMember(name = "worker-2", role = "worker", state = "stopped", sessionId = "agy2-w2", machineId = "dev-box"),
                        ),
                    ),
                )
            }
        }

        val names = GroupNames("g9a8b7c6d")
        val grouped = rawApi.inGroup(names)
        val mergedMachine = GroupKeys.machine("dev-box", "g9a8b7c6d")

        val sessionRes = grouped.sessionSwarm(SessionKey(mergedMachine, "agy2-main"), sinceSeq = 4L, limit = 50)
        assertTrue(sessionRes is SwarmBoardReadResult.Loaded)
        val sessionBoard = (sessionRes as SwarmBoardReadResult.Loaded).board
        assertEquals(listOf(SessionKey("dev-box", "agy2-main")), seenSessionKeys)
        assertEquals(mergedMachine, sessionBoard.machineId)
        assertEquals(mergedMachine, sessionBoard.members.single().machineId)

        val assistantRes = grouped.assistantSwarm("conv-1", machineId = mergedMachine, manager = "mgr-1", summary = true)
        assertTrue(assistantRes is SwarmBoardReadResult.Loaded)
        val assistantBoard = (assistantRes as SwarmBoardReadResult.Loaded).board
        assertEquals(listOf("dev-box"), seenAssistantMachines)
        assertEquals(mergedMachine, assistantBoard.machineId)
        assertEquals(mergedMachine, assistantBoard.members.single().machineId)
    }
}
