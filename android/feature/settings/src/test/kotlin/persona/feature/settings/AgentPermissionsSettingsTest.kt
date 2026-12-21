package persona.feature.settings

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantPermissionDefaults
import persona.core.contracts.api.ModelBinding
import persona.core.contracts.api.ModelCatalog
import persona.core.contracts.api.ModelConfiguration
import persona.core.contracts.api.ModelConfigurationDraft
import persona.core.contracts.api.ModelProfileTier
import persona.core.contracts.api.ModelPurpose
import persona.core.contracts.api.ModelPurposeDetail
import persona.core.contracts.api.ModelPurposeSave
import persona.core.contracts.api.ModelRole
import persona.core.contracts.api.ModelRoleSave
import persona.core.contracts.api.ModelRoleSaveInput
import persona.core.contracts.api.ModelRolesView
import persona.core.contracts.api.ProviderModels
import persona.core.contracts.api.ResolvedPermission
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
class AgentPermissionsSettingsTest {
    @get:Rule val rule = createComposeRule()

    @Test fun modelSavesDefaultSupervisionAndResetsRolePermission() = runBlocking {
        var savedMode: String? = null
        var savedUpdate: AssistantConfigUpdate? = null
        var savedRoleMode: String? = "keep"
        val purpose = ModelPurpose(
            id = "agent.new",
            name = "New Agent",
            kind = "launcher",
            fields = listOf("permission_mode"),
            effective = ModelBinding(permissionMode = "auto"),
            effectivePermission = ResolvedPermission(mode = "auto", sourceKind = "global_default", sourceLabel = "Default"),
        )
        val models = object : ModelConfiguration {
            override suspend fun catalog() = ModelCatalog(purposes = listOf(purpose))
            override suspend fun purpose(id: String) = ModelPurposeDetail(purpose)
            override suspend fun save(purpose: ModelPurpose, draft: ModelConfigurationDraft): ModelPurposeSave {
                savedMode = draft.permissionMode
                return ModelPurposeSave.Saved(ModelPurposeDetail(purpose.copy(effective = ModelBinding(permissionMode = draft.permissionMode))))
            }
            override suspend fun providerModels(provider: String, refresh: Boolean, machine: String?): ProviderModels? = null
        }
        val assistant = object : AssistantManagement {
            override suspend fun warm() = Unit
            override suspend fun endConversation(session: persona.core.contracts.SessionKey) = Unit
            override suspend fun tasks(): List<persona.core.contracts.api.ScheduledTask> = emptyList()
            override suspend fun saveTask(task: persona.core.contracts.api.ScheduledTask) = task
            override suspend fun deleteTask(id: String) = Unit
            override suspend fun runTask(id: String): persona.core.contracts.SessionKey = error("unused")
            override suspend fun freshTask(id: String): persona.core.contracts.api.ScheduledTask = error("unused")
            override suspend fun runs(): List<persona.core.contracts.api.Run> = emptyList()
            override suspend fun notes(): persona.core.contracts.api.AssistantNotes = error("unused")
            override suspend fun setNotes(text: String) = Unit
            override suspend fun memory(): List<persona.core.contracts.api.MemoryFile> = emptyList()
            override suspend fun saveMemory(name: String, content: String) = Unit
            override suspend fun config() = AssistantConfig(
                agentCardSupervision = "main_only",
                permissionDefaults = AssistantPermissionDefaults(version = 1, manager = "assistant", modes = AssistantPermissionDefaults.MODES),
            )
            override suspend fun updateConfig(update: AssistantConfigUpdate): AssistantConfig {
                savedUpdate = update
                return AssistantConfig(
                    agentCardSupervision = update.agentCardSupervision ?: "main_only",
                    defaultPermissionMode = update.defaultPermissionMode,
                    permissionDefaults = AssistantPermissionDefaults(version = 1, manager = "assistant", modes = AssistantPermissionDefaults.MODES),
                )
            }
            override suspend fun modelRoles() = ModelRolesView(
                revision = 3,
                roles = linkedMapOf(
                    "builder" to ModelRole(ModelProfileTier(launcher = "claude", displayName = "Builder", permissionMode = "default")),
                ),
            )
            override suspend fun saveModelRole(id: String, input: ModelRoleSaveInput): ModelRoleSave {
                savedRoleMode = input.tier.permissionMode
                return ModelRoleSave.Saved(ModelRolesView(revision = 4, roles = linkedMapOf(id to ModelRole(input.tier))))
            }
            override suspend fun memoryCards() = error("unused")
            override suspend fun deleteMemory(name: String) = error("unused")
        }
        val model = AgentPermissionsModel(models, assistant)
        model.load()
        assertTrue(model.state.value.personaPermissionUnset)
        model.saveAgentDefaultMode("default")
        assertEquals("default", savedMode)
        model.saveSupervisionScope("off")
        assertEquals("off", savedUpdate?.agentCardSupervision)
        model.saveRolePermission("builder", null)
        assertEquals(null, savedRoleMode)
    }

    @Test fun rendersUnifiedPermissionsSectionsAndAutoExpandsUnsetPersonaPermission() {
        val state = AgentPermissionsUiState(
            agentDefaultPurpose = ModelPurpose(
                id = "agent.new",
                name = "New Agent",
                kind = "launcher",
                fields = listOf("permission_mode"),
                effective = ModelBinding(permissionMode = "auto"),
                effectivePermission = ResolvedPermission(mode = "auto", sourceKind = "global_default", sourceLabel = "Default"),
            ),
            config = AssistantConfig(
                agentCardSupervision = "main_only",
                permissionDefaults = AssistantPermissionDefaults(version = 1, manager = "assistant", modes = AssistantPermissionDefaults.MODES),
            ),
            rolesView = ModelRolesView(
                revision = 1,
                roles = linkedMapOf(
                    "builder" to ModelRole(ModelProfileTier(launcher = "claude", displayName = "Builder")),
                    "writer" to ModelRole(ModelProfileTier(launcher = "claude", displayName = "Writer", permissionMode = "default")),
                ),
            ),
        )
        val dark = mutableStateOf(false)
        rule.setContent {
            PersonaTheme(darkTheme = dark.value, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background).testTag("perm-settings-shot")) {
                    LazyColumn(Modifier.fillMaxSize()) {
                        agentPermissionsSections(
                            state = state,
                            personaExpanded = false,
                            onTogglePersonaExpanded = {},
                            onPickAgentDefault = {},
                            onPickSupervision = {},
                            onPickRole = {},
                            onResetRole = {},
                            onPickPersonaDefault = {},
                        )
                    }
                }
            }
        }
        rule.onNodeWithText("Agent default permission").assertIsDisplayed()
        rule.onNodeWithText("Who handles requests for confirmation?").assertIsDisplayed()
        rule.onNodeWithText("Stricter than the default").assertIsDisplayed()
        rule.onNodeWithTag("agent-perm-persona-warning").assertIsDisplayed()
        capture("perm-settings-shot", "android-permissions-settings-light")
        rule.runOnIdle { dark.value = true }
        capture("perm-settings-shot", "android-permissions-settings-dark")
    }

    private fun capture(tag: String, filename: String) {
        val directory = File(System.getProperty("persona.shots") ?: "build/agent-permissions-shots").also { it.mkdirs() }
        val image = rule.onNodeWithTag(tag).captureToImage().asAndroidBitmap()
        File(directory, "$filename.png").outputStream().use { assertTrue(image.compress(Bitmap.CompressFormat.PNG, 100, it)) }
    }
}
