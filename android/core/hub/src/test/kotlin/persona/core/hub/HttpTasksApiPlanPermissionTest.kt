package persona.core.hub

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.mockwebserver.MockResponse
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.PlanTask
import persona.core.contracts.generated.TaskPermissionPreview
import persona.core.contracts.api.AskAnswer
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer

class HttpTasksApiPlanPermissionTest {
    private fun api(server: MockWebServer): HttpTasksApi {
        val http = OkHttpClient.Builder().retryOnConnectionFailure(false).build()
        return HttpTasksApi(
            requestWithOptions = { path, method, body, options ->
                val rb = body?.toString()?.toRequestBody("application/json".toMediaType())
                val builder = Request.Builder().url(server.url(path)).method(method, rb)
                options.headers.forEach { (name, value) -> builder.header(name, value) }
                http.newCall(builder.build()).execute()
            },
            features = MutableStateFlow(setOf("permissions.task-plan-preview")),
        )
    }

    @Test fun sendsPermissionPreviewAndPartialStartRequests() = runBlocking {
        MockWebServer().use { server ->
            server.enqueue(MockResponse().setResponseCode(200).setBody("""
                {"permissions":[{"requested":"auto","effective":"auto","source":"agent","revision":"r1","allowed_modes":["default","auto"],"machine":"m1","workspace":"/app","launcher":"claude","agent":"claude"}],"ready_count":1,"blocked_count":0}
            """.trimIndent()))
            server.enqueue(MockResponse().setResponseCode(200).setBody("""
                {"plan":{"id":"plan-1","conversation":"c1","state":"started","tasks":[{"title":"T1","permission_deferred":true}]}}
            """.trimIndent()))
            val client = api(server)
            val review = client.previewPlanPermissions("plan-1", listOf(PlanTask(title = "T1", prompt = "Do it", machine = "m1", cwd = "/app", permission = "auto")))
            assertEquals(1, review.readyCount)
            assertEquals("r1", review.permissions.single().revision)
            val req1 = server.takeRequest()
            assertEquals("/api/v1/task-plans/plan-1/permission-preview", req1.path)

            val started = client.startPlanWithPermissions(
                id = "plan-1",
                remember = false,
                tasks = null,
                permissions = listOf(TaskPermissionPreview(effective = "auto", revision = "r1", allowedModes = listOf("default", "auto"))),
                startReadyOnly = true,
            )
            assertEquals("started", started.state)
            assertTrue(started.hasDeferredTasks)
            val req2 = server.takeRequest()
            assertEquals("/api/v1/task-plans/plan-1/permission-start", req2.path)
            val body2 = req2.body.readUtf8()
            assertTrue(body2.contains(""""start_ready_only":true"""))
            assertTrue(body2.contains(""""revision":"r1""""))
        }
    }

    @Test fun forwardsExecutionPermissionFieldsOnOptionAnswer() = runBlocking {
        MockWebServer().use { server ->
            server.enqueue(MockResponse().setResponseCode(200).setBody("""{"ok":true}"""))
            val client = api(server)
            client.answerTaskWithOutcome(
                todoId = "todo-1",
                askedAt = "2026-12-19T12:00:00Z",
                answer = AskAnswer.Option("Start fixes", executionMode = "default", executionRevision = "rev-9"),
            )
            val req = server.takeRequest()
            val body = req.body.readUtf8()
            assertTrue(body.contains(""""option":"Start fixes""""))
            assertTrue(body.contains(""""execution_mode":"default""""))
            assertTrue(body.contains(""""execution_revision":"rev-9""""))
        }
    }
}
