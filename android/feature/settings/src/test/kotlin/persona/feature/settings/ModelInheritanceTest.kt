package persona.feature.settings

import android.content.Context
import android.content.res.Resources
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.BackgroundSupervisor
import persona.core.contracts.api.ModelBinding
import persona.core.contracts.api.ModelCatalog
import persona.core.contracts.api.ModelConfiguration
import persona.core.contracts.api.ModelConfigurationDraft
import persona.core.contracts.api.ModelOverrideResetOutcome
import persona.core.contracts.api.ModelPurpose
import persona.core.contracts.api.ModelPurposeDetail
import persona.core.contracts.api.ModelPurposeSave
import persona.core.contracts.api.ModelRestoreOutcome
import persona.core.contracts.api.ProviderModels
import persona.core.contracts.api.RequestManager
import persona.core.contracts.generated.ModelInheritanceCounts
import persona.core.contracts.generated.ModelInheritanceKind
import persona.core.contracts.generated.ModelInheritanceReset
import persona.core.contracts.generated.ModelInheritanceRoot
import persona.core.contracts.generated.ModelInheritanceState
import persona.core.contracts.generated.ModelOverrideApplied
import persona.core.contracts.generated.ModelOverrideField
import persona.core.contracts.generated.ModelOverrideResetRequest
import persona.core.contracts.generated.ModelOverrideResetResult
import persona.core.contracts.generated.ModelOverrideScopeKind
import persona.core.contracts.generated.ModelOverrideSkipped
import persona.core.contracts.generated.ModelOverrideUndoReceipt
import persona.core.contracts.generated.ModelPurposeID
import persona.core.contracts.generated.ModelPurposeInheritance
import persona.core.contracts.generated.ModelResetReason
import persona.core.contracts.generated.ModelResetResolved
import persona.core.contracts.generated.ModelResetTargetKind
import persona.core.hub.HubError
import persona.core.hub.HubFailure

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en")
class ModelInheritanceTest {
    private val res: Resources get() = ApplicationProvider.getApplicationContext<Context>().resources

    private val catalogsFixture = Json.parseToJsonElement(
        File(System.getProperty("persona.repo.root"), "spec/fixtures/model-inheritance/catalogs.json").readText(),
    ).jsonObject

    private fun inheritanceCatalog(overrideWrites: Boolean = true): ModelCatalog =
        JsonCodec.decodeFromJsonElement<ModelCatalog>(catalogsFixture.getValue("inheritance"))
            .copy(overrideWrites = overrideWrites)

    private fun legacyCatalog(): ModelCatalog =
        JsonCodec.decodeFromJsonElement(catalogsFixture.getValue("legacy"))

    @Test fun zeroCountWhenAllRootsConfiguredAndChildrenInherit() {
        val base = inheritanceCatalog()
        val clean = base.copy(
            counts = ModelInheritanceCounts(total = 0, byRoot = mapOf("assistant" to 0, "agent.new" to 0, "kb" to 0), plugins = 0),
            purposes = base.purposes.map { p ->
                val inh = p.inheritance ?: return@map p
                if (inh.kind == ModelInheritanceKind.Root) p
                else p.copy(
                    override = ModelBinding(),
                    inheritance = inh.copy(
                        modelState = when {
                            inh.kind == ModelInheritanceKind.Child -> ModelInheritanceState.Inherited
                            inh.modelState == ModelInheritanceState.Disabled -> ModelInheritanceState.Disabled
                            else -> ModelInheritanceState.Default
                        },
                        overriddenFields = emptyList(),
                        reset = null,
                    ),
                )
            },
        )
        val view = requireNotNull(buildInheritanceView(res, clean, ""))
        assertEquals(0, view.totalOverrides)
        assertEquals(0, view.pluginOverrides)
        assertEquals(listOf(0, 0, 0), view.roots.map { it.overrideCount })
        assertEquals(0, view.allImpact.total)
    }

    @Test fun buildsRootGroupsSortingNestedChildrenAndStableServerCountsAcrossSearch() {
        val catalog = inheritanceCatalog()
        val view = requireNotNull(buildInheritanceView(res, catalog, ""))
        assertEquals(11, view.totalOverrides)
        assertEquals(1, view.pluginOverrides)
        assertEquals(listOf("assistant", "agent.new", "kb"), view.roots.map { it.rootId.raw })

        val assistantGroup = view.roots[0]
        val agentGroup = view.roots[1]
        val kbGroup = view.roots[2]

        assertEquals(5, assistantGroup.overrideCount)
        assertEquals(
            listOf("assistant.main", "assistant.supervise", "meeting.room", "lark.agent", "larkx.guest", "owner_words.progress", "task.morning"),
            assistantGroup.children.map { it.id },
        )
        assertEquals(listOf("schedule"), assistantGroup.readOnlyUses.map { it.id })

        assertEquals(1, agentGroup.overrideCount)
        assertEquals(listOf("inbox.agent"), agentGroup.children.map { it.id })

        assertEquals(5, kbGroup.overrideCount)
        assertEquals(
            listOf(
                "meeting.minutes", "inbox.triage", "agent.delegate", "translate", "owner_words.triage",
                "inbox.triage.item", "inbox.triage.group", "inbox.triage.recheck", "inbox.triage.promise",
                "inbox.triage.title", "inbox.triage.route", "agent.naming",
                "outbound.compose",
                "extension.stored-example",
            ),
            kbGroup.children.map { it.id },
        )
        assertTrue(kbGroup.readOnlyUses.any { it.id == "inbox.judge" })

        assertEquals(listOf("plugin.fixture-voice", "plugin.other-voice"), view.plugins.map { it.id })
        assertEquals(listOf("review.code", "review.plan"), view.independent.map { it.id })

        // Explicit same-value override on inbox.triage reports single status.
        val triage = catalog.purposes.first { it.id == "inbox.triage" }
        assertEquals("Custom provider", primaryInheritanceStatus(res, triage, catalog.purposes).text)

        // Search filters visible rows without changing server counts.
        val filtered = requireNotNull(buildInheritanceView(res, catalog, "translation"))
        assertEquals(11, filtered.totalOverrides)
        assertEquals(listOf("translate"), filtered.roots[2].children.map { it.id })
        assertTrue(filtered.roots[0].children.isEmpty())
    }

    @Test fun partialOverrideOnBackgroundSupervisorProducesSinglePrimaryStatus() {
        val supervise = ModelPurpose(
            id = "assistant.supervise",
            name = "Background supervisor",
            parent = "assistant",
            override = ModelBinding(model = "claude-opus-5-5", effort = "high"),
            inheritance = ModelPurposeInheritance(
                kind = ModelInheritanceKind.Child,
                rootId = ModelInheritanceRoot.Assistant,
                parentId = ModelPurposeID("assistant"),
                modelState = ModelInheritanceState.Overridden,
                overriddenFields = listOf(ModelOverrideField.Model, ModelOverrideField.Effort),
                reset = ModelInheritanceReset(
                    targetKind = ModelResetTargetKind.Purpose,
                    targetId = ModelPurposeID("assistant"),
                    effectiveResolved = ModelResetResolved(provider = "launcher.shared", providerName = "shared", model = "gemini-pro"),
                    compatible = true,
                    reasonCode = ModelResetReason.SupervisionDefaults,
                    reason = "Speed and fallbacks will also reset.",
                ),
            ),
        )
        val status = primaryInheritanceStatus(res, supervise, listOf(supervise))
        assertEquals("Custom model and reasoning effort", status.text)
        assertEquals(InheritanceStatusTone.Accent, status.tone)
        val impact = summarizeResetImpact(res, listOf(supervise))
        assertEquals(1, impact.restorable)
        assertEquals(0, impact.kept)
        assertEquals("Speed and fallbacks will also reset.", impact.notes.single().reason)
    }

    @Test fun resetAllGroupSinglePluginPartialSkipUndo409ConflictAnd410Expired() = runBlocking {
        var currentCatalog = inheritanceCatalog(overrideWrites = true)
        val resetRequests = mutableListOf<Pair<ModelOverrideResetRequest, String?>>()
        val restoreReceipts = mutableListOf<Pair<String, String?>>()
        var nextResetOutcome: () -> ModelOverrideResetOutcome = {
            currentCatalog = currentCatalog.copy(
                overridesRevision = "rev-2",
                counts = ModelInheritanceCounts(total = 5, byRoot = mapOf("assistant" to 5, "agent.new" to 0, "kb" to 0), plugins = 1),
            )
            ModelOverrideResetOutcome.Done(
                ModelOverrideResetResult(
                    revision = "rev-2",
                    planned = emptyList(),
                    applied = listOf(
                        ModelOverrideApplied(ModelPurposeID("meeting.minutes"), 4),
                        ModelOverrideApplied(ModelPurposeID("translate"), 4),
                    ),
                    skipped = listOf(
                        ModelOverrideSkipped(
                            id = ModelPurposeID("meeting.room"),
                            code = ModelResetReason.MeetingGuestIsolationRequired,
                            reason = "The default cannot keep meeting guests isolated.",
                        ),
                    ),
                    unchanged = emptyList(),
                    counts = requireNotNull(currentCatalog.counts),
                    undoReceipt = ModelOverrideUndoReceipt("signed-receipt-1"),
                ),
            )
        }
        var nextRestoreOutcome: () -> ModelRestoreOutcome = {
            currentCatalog = inheritanceCatalog(overrideWrites = true).copy(overridesRevision = "rev-3")
            ModelRestoreOutcome.Restored
        }
        var catalogLoads = 0

        val baseApi = object : ModelConfiguration {
            override suspend fun catalog() = inheritanceCatalog()
            override suspend fun inheritanceCatalog(): ModelCatalog {
                catalogLoads++
                return currentCatalog
            }
            override suspend fun purpose(id: String) = throw UnsupportedOperationException()
            override suspend fun save(purpose: ModelPurpose, draft: ModelConfigurationDraft) = throw UnsupportedOperationException()
            override suspend fun providerModels(provider: String, refresh: Boolean, machine: String?): ProviderModels? = null
            override suspend fun resetOverrides(request: ModelOverrideResetRequest): ModelOverrideResetOutcome {
                resetRequests += request to currentCoroutineContext()[RequestManager]?.id
                return nextResetOutcome()
            }
            override suspend fun restoreOverrides(receipt: ModelOverrideUndoReceipt): ModelRestoreOutcome {
                restoreReceipts += receipt.raw to currentCoroutineContext()[RequestManager]?.id
                return nextRestoreOutcome()
            }
        }

        val model = ModelCatalogModel(api = baseApi, writeApi = baseApi.forManager("assistant"))
        model.load()
        assertEquals("fixture-revision", model.state.value.catalog?.overridesRevision)
        assertEquals(1, catalogLoads)

        // 1. Reset All with partial incompatible skip + signed receipt
        val resetNotice = model.resetOverrides(res, allResetScope(), "all")
        assertEquals("Reset 2, kept 1", resetNotice?.resolve(res))
        assertEquals(ModelOverrideScopeKind.All, resetRequests.last().first.scope.kind)
        assertEquals("fixture-revision", resetRequests.last().first.expectedRevision)
        assertEquals("assistant", resetRequests.last().second)
        assertEquals("rev-2", model.state.value.catalog?.overridesRevision)
        assertEquals("signed-receipt-1", model.state.value.resetFeedback?.undoReceipt?.raw)
        assertEquals(1, model.state.value.resetFeedback?.result?.skipped?.size)

        // 2. One-click Undo restores and reloads
        val undoNotice = model.undoOverrideReset()
        assertEquals("Previous overrides restored", undoNotice?.resolve(res))
        assertEquals("signed-receipt-1" to "assistant", restoreReceipts.last())
        assertNull(model.state.value.resetFeedback)
        assertEquals("rev-3", model.state.value.catalog?.overridesRevision)

        // 3. Group reset with 409 Conflict auto-refreshes to the latest revision
        val loadsBeforeConflict = catalogLoads
        currentCatalog = currentCatalog.copy(overridesRevision = "rev-4")
        nextResetOutcome = { ModelOverrideResetOutcome.Conflict }
        assertNull(model.resetOverrides(res, rootResetScope(ModelInheritanceRoot.Kb), "root:kb"))
        assertTrue(model.state.value.resetConflict)
        assertNotNull(model.state.value.resetError)
        assertEquals(loadsBeforeConflict + 1, catalogLoads)
        assertEquals("rev-4", model.state.value.catalog?.overridesRevision)

        // 4. 422 validation error surfaces server message directly without double prefix
        nextResetOutcome = { throw HubFailure(HubError.Server, "Screening is required by an enabled plugin.", 422) }
        assertNull(model.resetOverrides(res, purposeResetScope("inbox.triage"), "purpose:inbox.triage"))
        assertFalse(model.state.value.resetConflict)
        assertEquals("Screening is required by an enabled plugin.", model.state.value.resetError?.resolve(res))

        // 5. Plugin reset succeeds and then Undo hits 410 Expired
        val plugin = currentCatalog.purposes.first { it.id == "plugin.fixture-voice" }
        nextResetOutcome = {
            ModelOverrideResetOutcome.Done(
                ModelOverrideResetResult(
                    revision = "rev-5",
                    planned = emptyList(),
                    applied = listOf(ModelOverrideApplied(ModelPurposeID("plugin.fixture-voice"), 4)),
                    skipped = emptyList(),
                    unchanged = emptyList(),
                    counts = ModelInheritanceCounts(total = 11, byRoot = mapOf("assistant" to 5, "agent.new" to 1, "kb" to 5), plugins = 0),
                    undoReceipt = ModelOverrideUndoReceipt("expired-receipt"),
                ),
            )
        }
        val pluginNotice = model.resetOverrides(res, purposeResetScope(plugin.id), "purpose:${plugin.id}", plugin)
        assertEquals("Fixture voice now uses its plugin default", pluginNotice?.resolve(res))
        nextRestoreOutcome = { ModelRestoreOutcome.Expired }
        assertNull(model.undoOverrideReset())
        assertNull(model.state.value.resetFeedback?.undoReceipt)
        assertEquals(res.getString(R.string.settings_model_inh_undo_expired), model.state.value.resetError?.resolve(res))
    }

    @Test fun olderHubFallbackUsesLegacyCatalogAndBlocksBatchResetWithoutPatchLoops() = runBlocking {
        val legacy = legacyCatalog()
        var patchCalls = 0
        var resetCalls = 0
        val api = object : ModelConfiguration {
            override suspend fun catalog() = legacy
            override suspend fun inheritanceCatalog() = legacy
            override suspend fun purpose(id: String) = ModelPurposeDetail(
                ModelPurpose(BackgroundSupervisor.PURPOSE, "Background supervisor", "Main chat"),
            )
            override suspend fun save(purpose: ModelPurpose, draft: ModelConfigurationDraft): ModelPurposeSave {
                patchCalls++
                return ModelPurposeSave.Saved(ModelPurposeDetail(purpose))
            }
            override suspend fun providerModels(provider: String, refresh: Boolean, machine: String?): ProviderModels? = null
            override suspend fun resetOverrides(request: ModelOverrideResetRequest): ModelOverrideResetOutcome {
                resetCalls++
                error("Older hubs must not be sent batch reset")
            }
        }
        val model = ModelCatalogModel(api)
        model.load()
        val loaded = requireNotNull(model.state.value.catalog)
        assertFalse(loaded.hasInheritanceLayout)
        assertFalse(loaded.canWriteInheritanceOverrides)
        assertNull(buildInheritanceView(res, loaded, ""))
        assertNull(model.resetOverrides(res, allResetScope(), "all"))
        assertEquals(0, resetCalls)
        assertEquals(0, patchCalls)
    }

    @Test fun unchangedPinnedOverridesExcludesSlotsResetByTargetProfile() {
        val catalog = inheritanceCatalog()
        val unchanged = unchangedPinnedOverrides(
            purposes = catalog.purposes,
            targetPurposes = mapOf(
                "translate" to ModelBinding(),
                "meeting.minutes" to ModelBinding(model = "sonnet"),
            ),
        )
        val ids = unchanged.map { it.id }.toSet()
        assertFalse("translate" in ids)
        assertFalse("meeting.minutes" in ids)
        assertTrue("meeting.room" in ids)
    }
}
