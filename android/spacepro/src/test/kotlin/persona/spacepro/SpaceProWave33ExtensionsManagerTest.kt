package persona.spacepro

import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.flowOf
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.ExtensionCatalog
import persona.core.contracts.api.ExtensionConfigRejected
import persona.core.contracts.api.ExtensionDependent
import persona.core.contracts.api.ExtensionDetail
import persona.core.contracts.api.ExtensionEntrySecret
import persona.core.contracts.api.ExtensionField
import persona.core.contracts.api.ExtensionHasDependents
import persona.core.contracts.api.ExtensionItems
import persona.core.contracts.api.ExtensionManagement
import persona.core.contracts.api.ExtensionMarket
import persona.core.contracts.api.ExtensionPreview
import persona.core.contracts.api.ExtensionRemoval
import persona.core.contracts.api.ExtensionSettingsMoved
import persona.core.contracts.api.ExtensionUiContext
import persona.core.contracts.api.ExtensionUiPlace
import persona.core.contracts.api.ExtensionUiResult
import persona.core.contracts.api.ExtensionView
import persona.core.contracts.api.HubExtension
import persona.core.demo.DemoHub
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.HubParitySnapshot
import persona.spacepro.state.SpatialExtensionNoticeKind
import persona.spacepro.state.SpatialExtensionsCoordinator
import persona.spacepro.state.SpatialExtensionsModel
import persona.spacepro.state.SpatialParityCodecs
import persona.spacepro.state.SpatialUiState

class SpaceProWave33ExtensionsManagerTest {

    private fun awaitCondition(timeoutMs: Long = 3_000L, predicate: () -> Boolean) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (predicate()) return
            Thread.sleep(10L)
        }
        assertTrue("Condition not met within ${timeoutMs}ms", predicate())
    }

    private class FakeExtensionManagement(
        var onExtension: suspend (String) -> ExtensionDetail = { id -> SpatialExtensionsModel.demoDetail(id) },
        var onSetEnabled: suspend (String, Boolean, Boolean) -> ExtensionDetail = { id, enabled, _ ->
            val d = SpatialExtensionsModel.demoDetail(id)
            d.copy(extension = d.extension.copy(enabled = enabled, status = if (enabled) "running" else "disabled"))
        },
        var onSetAutoUpgrade: suspend (String, Boolean) -> ExtensionDetail = { id, auto ->
            val d = SpatialExtensionsModel.demoDetail(id)
            d.copy(extension = d.extension.copy(autoUpgrade = auto))
        },
        var onAutoUpgradesGet: suspend () -> Boolean? = { true },
        var onAutoUpgradesSet: suspend (Boolean) -> Boolean = { it },
        var onSetContribution: suspend (String, String, String, Boolean) -> ExtensionDetail = { id, pt, cid, en ->
            val d = SpatialExtensionsModel.demoDetail(id)
            d.copy(
                contributions = d.contributions?.map { c ->
                    if (c.point == pt && c.id == cid) c.copy(enabled = en) else c
                },
            )
        },
        var onSetConfig: suspend (String, JsonObject, String?) -> ExtensionDetail = { id, cfg, _ ->
            SpatialExtensionsModel.demoDetail(id).copy(config = cfg, revision = "rev-saved")
        },
        var onSetConfigPreserving: suspend (String, JsonObject, String?) -> ExtensionDetail = { id, cfg, _ ->
            SpatialExtensionsModel.demoDetail(id).copy(config = cfg, revision = "rev-saved-preserved")
        },
        var onSetSecret: suspend (String, String, String) -> ExtensionDetail = { id, name, value ->
            val d = SpatialExtensionsModel.demoDetail(id)
            d.copy(secrets = d.secrets.map { if (it.name == name) it.copy(set = true, hint = value.takeLast(4)) else it })
        },
        var onSetSecretRef: suspend (String, String, String) -> ExtensionDetail = { id, name, ref ->
            val d = SpatialExtensionsModel.demoDetail(id)
            d.copy(
                secrets = d.secrets.map {
                    if (it.name == name) it.copy(set = true, reference = persona.core.contracts.api.SecretReference(reference = ref)) else it
                },
            )
        },
        var onClearSecret: suspend (String, String) -> ExtensionDetail = { id, name ->
            val d = SpatialExtensionsModel.demoDetail(id)
            d.copy(secrets = d.secrets.map { if (it.name == name) it.copy(set = false, hint = null, reference = null) else it })
        },
        var onRemoveHandoffRule: suspend (String, String) -> ExtensionDetail = { id, rule ->
            val d = SpatialExtensionsModel.demoDetail(id)
            d.copy(handoffRules = d.handoffRules.filterNot { it.id == rule })
        },
    ) : ExtensionManagement {
        override val available: Flow<Boolean> = flowOf(true)
        override suspend fun extensions(): List<HubExtension> = SpatialParityCodecs.demoExtensions()
        override suspend fun extension(id: String): ExtensionDetail = onExtension(id)
        override suspend fun setEnabled(id: String, enabled: Boolean, cascade: Boolean): ExtensionDetail =
            onSetEnabled(id, enabled, cascade)
        override suspend fun setAutoUpgrade(id: String, auto: Boolean): ExtensionDetail =
            onSetAutoUpgrade(id, auto)
        override suspend fun autoUpgrades(): Boolean? = onAutoUpgradesGet()
        override suspend fun setAutoUpgrades(auto: Boolean): Boolean = onAutoUpgradesSet(auto)
        override suspend fun setContribution(id: String, point: String, contribution: String, enabled: Boolean): ExtensionDetail =
            onSetContribution(id, point, contribution, enabled)
        override suspend fun setConfig(id: String, config: JsonObject): ExtensionDetail = onSetConfig(id, config, null)
        override suspend fun setConfig(id: String, config: JsonObject, expectedRevision: String?): ExtensionDetail =
            onSetConfig(id, config, expectedRevision)
        override suspend fun setConfigPreservingEntries(id: String, config: JsonObject): ExtensionDetail =
            onSetConfigPreserving(id, config, null)
        override suspend fun setConfigPreservingEntries(id: String, config: JsonObject, expectedRevision: String?): ExtensionDetail =
            onSetConfigPreserving(id, config, expectedRevision)
        override suspend fun setSecret(id: String, name: String, value: String): ExtensionDetail =
            onSetSecret(id, name, value)
        override suspend fun setSecretReference(id: String, name: String, reference: String): ExtensionDetail =
            onSetSecretRef(id, name, reference)
        override suspend fun clearSecret(id: String, name: String): ExtensionDetail =
            onClearSecret(id, name)
        override suspend fun removeHandoffRule(id: String, rule: String): ExtensionDetail =
            onRemoveHandoffRule(id, rule)

        // ExtensionUi & ExtensionMarkets unused in Wave 33
        override suspend fun uiPlaces(placement: String, launcher: String?, machine: String?): List<ExtensionUiPlace> = emptyList()
        override suspend fun renderUi(extension: String, ui: String, context: ExtensionUiContext?, state: String?): ExtensionView =
            throw UnsupportedOperationException()
        override suspend fun uiAction(extension: String, ui: String, action: String, context: ExtensionUiContext?, state: String?, values: Map<String, String>?): ExtensionUiResult =
            throw UnsupportedOperationException()
        override suspend fun markets(): List<ExtensionMarket> = emptyList()
        override suspend fun addMarket(spec: String, token: String?): ExtensionMarket = throw UnsupportedOperationException()
        override suspend fun removeMarket(id: String) = throw UnsupportedOperationException()
        override suspend fun refreshMarket(id: String): ExtensionMarket = throw UnsupportedOperationException()
        override suspend fun setMarketToken(id: String, token: String): ExtensionMarket = throw UnsupportedOperationException()
        override suspend fun catalog(query: String, market: String?, refresh: Boolean): ExtensionCatalog = throw UnsupportedOperationException()
        override suspend fun previewFromMarket(market: String, extension: String): ExtensionPreview = throw UnsupportedOperationException()
        override suspend fun install(preview: ExtensionPreview): ExtensionDetail = throw UnsupportedOperationException()
        override suspend fun upgrade(id: String, preview: ExtensionPreview): ExtensionDetail = throw UnsupportedOperationException()
        override suspend fun uninstall(id: String, keepData: Boolean, cascade: Boolean, members: Boolean): ExtensionRemoval =
            throw UnsupportedOperationException()
    }

    @Test
    fun pureModelHandlesCompactionRebaseNumbersSteppingAndComplexLists() {
        val base = buildJsonObject {
            put("sync_interval_minutes", 5)
            put("digest_mode", "compact")
            put("proxy", buildJsonObject { put("host", "proxy.local"); put("port", 8080) })
        }
        val draft = SpatialExtensionsModel.setAt(base, listOf("proxy", "host"), JsonPrimitive("new-proxy.local"))
        val fresh = buildJsonObject {
            put("sync_interval_minutes", 15)
            put("digest_mode", "compact")
            put("proxy", buildJsonObject { put("host", "proxy.local"); put("port", 8080) })
        }
        // 3-way rebase preserves user's proxy.host edit AND keeps remote's sync_interval_minutes=15.
        val rebased = SpatialExtensionsModel.rebase(base, draft, fresh)
        assertEquals(JsonPrimitive(15), rebased["sync_interval_minutes"])
        assertEquals(JsonPrimitive("new-proxy.local"), SpatialExtensionsModel.valueAt(rebased, listOf("proxy", "host")))

        // Compaction strips empty strings/optional empty arrays but keeps required entry-list explicit [].
        val entryListField = ExtensionField(
            name = "accounts",
            type = "array",
            required = true,
            items = ExtensionItems(type = "object", fields = listOf(ExtensionField(name = "email", type = "string"))),
            secret = ExtensionEntrySecret(name = "pw", title = "Password"),
        )
        val keepEmpty = SpatialExtensionsModel.keepEmptyArrayFields(listOf(entryListField))
        assertTrue("accounts" in keepEmpty)
        assertTrue(SpatialExtensionsModel.hasComplexListFields(listOf(entryListField)))
        val compacted = SpatialExtensionsModel.compact(
            buildJsonObject {
                put("accounts", JsonArray(emptyList()))
                put("optional_tags", JsonArray(emptyList()))
                put("empty_str", "")
                put("ok", "yes")
            },
            keepEmpty,
        )
        assertEquals(JsonArray(emptyList()), compacted["accounts"])
        assertNull(compacted["optional_tags"])
        assertNull(compacted["empty_str"])
        assertEquals(JsonPrimitive("yes"), compacted["ok"])

        // Number validation & stepping.
        assertEquals(JsonPrimitive(42L) to null, SpatialExtensionsModel.parseNumber(" 42 ", integer = true))
        assertEquals(null to "integer", SpatialExtensionsModel.parseNumber("4.5", integer = true))
        assertEquals(JsonPrimitive(4.5) to null, SpatialExtensionsModel.parseNumber("4.5", integer = false))
        assertEquals(null to "number", SpatialExtensionsModel.parseNumber("NaN", integer = false))

        val intField = ExtensionField(name = "n", type = "integer", minimum = 1.0, maximum = 10.0, step = 5L)
        assertEquals(10L, SpatialExtensionsModel.stepInteger(intField, 8L, up = true))
        assertEquals(1L, SpatialExtensionsModel.stepInteger(intField, 3L, up = false))

        // Machine & string array helpers.
        assertEquals(
            JsonArray(listOf(JsonPrimitive("m1"), JsonPrimitive("m2"))),
            SpatialExtensionsModel.toggleMachineSelection(listOf("m1"), "m2", on = true),
        )
        assertNull(SpatialExtensionsModel.toggleMachineSelection(listOf("m1"), "m1", on = false))
        assertEquals(
            JsonArray(listOf(JsonPrimitive("orgA"), JsonPrimitive("orgB"))),
            SpatialExtensionsModel.parseStringArrayInput(" orgA, orgB , orgA ", uniqueItems = true),
        )
    }

    @Test
    fun liveCoordinatorExercisesCascade409ConfigConflict400FieldErrorSecretsContributionsHandoffAndSplitGlobalAuto() {
        val lock = Any()
        val hubGen = AtomicLong(1L)
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(extensions = SpatialParityCodecs.demoExtensions()),
            ),
        )
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

        val refreshListCalls = AtomicInteger(0)
        val recordedRevisions = mutableListOf<String?>()
        val usedPreserveEntries = mutableListOf<Boolean>()
        var conflictOnce = true
        var rejectOnce = true
        val globalSetStarted = CountDownLatch(1)
        val globalSetRelease = CompletableDeferred<Unit>()
        var gateGlobalSet = false
        var globalAutoValue = true

        val complexEntryField = ExtensionField(
            name = "accounts",
            type = "array",
            items = ExtensionItems(type = "object", fields = listOf(ExtensionField(name = "addr", type = "string"))),
            secret = ExtensionEntrySecret(name = "pw", title = "Password"),
        )
        var serverDetail = SpatialExtensionsModel.demoDetail("feishu-connector").let { d ->
            d.copy(form = d.form + complexEntryField)
        }

        val fakeApi = FakeExtensionManagement(
            onExtension = { id ->
                if (id == "feishu-connector") serverDetail else SpatialExtensionsModel.demoDetail(id)
            },
            onSetEnabled = { _, enabled, cascade ->
                if (!enabled && !cascade) {
                    throw ExtensionHasDependents(
                        dependents = listOf(ExtensionDependent("github-connector", "GitHub Review Sync")),
                        message = "has dependents",
                    )
                }
                serverDetail = serverDetail.copy(
                    extension = serverDetail.extension.copy(enabled = enabled, status = if (enabled) "running" else "disabled"),
                )
                serverDetail
            },
            onSetAutoUpgrade = { _, auto ->
                serverDetail = serverDetail.copy(extension = serverDetail.extension.copy(autoUpgrade = auto))
                serverDetail
            },
            onAutoUpgradesGet = { globalAutoValue },
            onAutoUpgradesSet = { next ->
                if (gateGlobalSet) {
                    gateGlobalSet = false
                    globalSetStarted.countDown()
                    globalSetRelease.await()
                }
                globalAutoValue = next
                next
            },
            onSetContribution = { _, pt, cid, en ->
                serverDetail = serverDetail.copy(
                    contributions = serverDetail.contributions?.map { c ->
                        if (c.point == pt && c.id == cid) c.copy(enabled = en) else c
                    },
                )
                serverDetail
            },
            onSetConfig = { _, cfg, rev ->
                recordedRevisions += rev
                usedPreserveEntries += false
                serverDetail = serverDetail.copy(config = cfg, revision = "rev-plain")
                serverDetail
            },
            onSetConfigPreserving = { _, cfg, rev ->
                recordedRevisions += rev
                usedPreserveEntries += true
                if (rejectOnce) {
                    rejectOnce = false
                    throw ExtensionConfigRejected("proxy.host", "Invalid hostname")
                }
                if (conflictOnce) {
                    conflictOnce = false
                    val remoteCfg = buildJsonObject {
                        put("sync_interval_minutes", 30)
                        put("digest_mode", "compact")
                        put("auto_reply_drafts", false)
                    }
                    serverDetail = serverDetail.copy(config = remoteCfg, revision = "demo-rev-feishu-2")
                    throw ExtensionSettingsMoved("settings moved", currentRevision = "demo-rev-feishu-2", currentConfig = remoteCfg)
                }
                serverDetail = serverDetail.copy(config = cfg, revision = "demo-rev-feishu-3")
                serverDetail
            },
            onSetSecret = { _, name, value ->
                serverDetail = serverDetail.copy(
                    secrets = serverDetail.secrets.map {
                        if (it.name == name) it.copy(set = true, hint = value.takeLast(4)) else it
                    },
                )
                serverDetail
            },
            onClearSecret = { _, name ->
                serverDetail = serverDetail.copy(
                    secrets = serverDetail.secrets.map {
                        if (it.name == name) it.copy(set = false, hint = null, reference = null) else it
                    },
                )
                serverDetail
            },
            onRemoveHandoffRule = { _, ruleId ->
                serverDetail = serverDetail.copy(handoffRules = serverDetail.handoffRules.filterNot { it.id == ruleId })
                serverDetail
            },
        )

        val coordinator = SpatialExtensionsCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { hubGen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeExtensionManagementLocked = { null },
            onRequestExtensionsListRefresh = { refreshListCalls.incrementAndGet() },
            apiProvider = { fakeApi },
        )

        try {
            // 1. Open detail & load schema form.
            coordinator.openExtension("feishu-connector", expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.detailLoading && state.value.extensions.selectedDetail?.extension?.id == "feishu-connector" }
            assertEquals("demo-rev-feishu-1", state.value.extensions.selectedDetail?.revision)

            // 2. Disable triggers 409 ExtensionHasDependents -> pendingCascade prompt; confirming cascade disables & refreshes list.
            coordinator.requestSetEnabled("feishu-connector", enabled = false, cascade = false, expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.mutatingExtension && state.value.extensions.pendingCascade != null }
            assertEquals("github-connector", state.value.extensions.pendingCascade!!.dependents.single().id)

            coordinator.requestSetEnabled("feishu-connector", enabled = false, cascade = true, expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.mutatingExtension && state.value.extensions.selectedDetail?.extension?.enabled == false }
            assertEquals(SpatialExtensionNoticeKind.CascadeDisabled, state.value.extensions.feedback?.noticeKind)
            assertEquals(1, refreshListCalls.get())
            assertEquals("disabled", state.value.hubParity.extensions.first { it.id == "feishu-connector" }.status)

            // 3. Per-extension auto-upgrade & contribution switch preserve unsaved config draft!
            coordinator.updateDraftField(listOf("proxy", "host"), JsonPrimitive("corp.example.test"), expectedHubGen = 1L)
            coordinator.setAutoUpgrade("feishu-connector", auto = false, expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.mutatingExtension && state.value.extensions.selectedDetail?.extension?.autoUpgrade == false }
            assertEquals(JsonPrimitive("corp.example.test"), SpatialExtensionsModel.valueAt(state.value.extensions.draftConfig, listOf("proxy", "host")))

            coordinator.setContribution("feishu-connector", "connectors", "calendar", enabled = false, expectedHubGen = 1L)
            awaitCondition { state.value.extensions.mutatingContributionKeys.isEmpty() && state.value.extensions.feedback?.noticeKind == SpatialExtensionNoticeKind.ContributionSaved }
            assertEquals(false, state.value.extensions.selectedDetail?.contributions?.first { it.id == "calendar" }?.enabled)
            assertEquals(JsonPrimitive("corp.example.test"), SpatialExtensionsModel.valueAt(state.value.extensions.draftConfig, listOf("proxy", "host")))

            // 4. Config save uses setConfigPreservingEntries (because entry list exists), maps 400 field error inline,
            // then handles 409 settings_moved with 3-way rebase preserving user's proxy.host + remote's sync_interval_minutes=30!
            coordinator.saveConfig("feishu-connector", expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.savingConfig && state.value.extensions.fieldErrors.containsKey("proxy.host") }
            assertTrue(usedPreserveEntries.last())
            assertEquals("demo-rev-feishu-1", recordedRevisions.last())

            // Retry hits 409 settings_moved -> draft rebased, conflict state set, no data loss!
            coordinator.saveConfig("feishu-connector", expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.savingConfig && state.value.extensions.configConflict != null }
            assertEquals(SpatialExtensionNoticeKind.ConfigConflict, state.value.extensions.feedback?.noticeKind)
            assertEquals("demo-rev-feishu-2", state.value.extensions.configConflict?.latestRevision)
            assertEquals(JsonPrimitive(30), state.value.extensions.draftConfig["sync_interval_minutes"])
            assertEquals(JsonPrimitive("corp.example.test"), SpatialExtensionsModel.valueAt(state.value.extensions.draftConfig, listOf("proxy", "host")))

            // Apply rebased draft onto latest revision -> succeeds with expectedRevision == demo-rev-feishu-2!
            coordinator.saveConfig("feishu-connector", expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.savingConfig && state.value.extensions.configConflict == null }
            assertEquals("demo-rev-feishu-2", recordedRevisions.last())
            assertEquals(SpatialExtensionNoticeKind.ConfigSaved, state.value.extensions.feedback?.noticeKind)
            assertEquals("demo-rev-feishu-3", state.value.extensions.selectedDetail?.revision)

            // 5. Write-only secret set bumps secretSaveEpoch (never stored in state!) and clearSecret clears hint.
            val beforeSecretEpoch = state.value.extensions.secretSaveEpoch
            coordinator.setSecret("feishu-connector", "webhook_token", "demo-token-9876", expectedHubGen = 1L)
            awaitCondition { state.value.extensions.mutatingSecretNames.isEmpty() && state.value.extensions.secretSaveEpoch == beforeSecretEpoch + 1L }
            assertEquals("9876", state.value.extensions.selectedDetail?.secrets?.first { it.name == "webhook_token" }?.hint)

            coordinator.clearSecret("feishu-connector", "webhook_token", expectedHubGen = 1L)
            awaitCondition { state.value.extensions.mutatingSecretNames.isEmpty() && state.value.extensions.feedback?.noticeKind == SpatialExtensionNoticeKind.SecretCleared }
            assertFalse(state.value.extensions.selectedDetail!!.secrets.first { it.name == "webhook_token" }.set)

            // 6. Remove hand-off rule removes rule cleanly.
            coordinator.removeHandoffRule("feishu-connector", "hr-demo-1", expectedHubGen = 1L)
            awaitCondition { state.value.extensions.removingHandoffIds.isEmpty() && state.value.extensions.selectedDetail?.handoffRules?.isEmpty() == true }
            assertEquals(SpatialExtensionNoticeKind.HandoffRuleRemoved, state.value.extensions.feedback?.noticeKind)

            // 7. Split global auto-upgrade lanes: refresh during in-flight toggle must NEVER wedge togglingGlobalAutoUpgrades!
            coordinator.refreshGlobalAutoUpgrades(expectedHubGen = 1L)
            awaitCondition { state.value.extensions.globalAutoUpgradesLoaded && state.value.extensions.globalAutoUpgrades == true }
            gateGlobalSet = true
            coordinator.setGlobalAutoUpgrades(false, expectedHubGen = 1L)
            assertTrue(globalSetStarted.await(2, TimeUnit.SECONDS))
            assertTrue(state.value.extensions.togglingGlobalAutoUpgrades)
            coordinator.refreshGlobalAutoUpgrades(expectedHubGen = 1L)
            globalSetRelease.complete(Unit)
            awaitCondition { !state.value.extensions.togglingGlobalAutoUpgrades && state.value.extensions.globalAutoUpgrades == false }

            // 404 degrades gracefully and stays unsupported across transient errors.
            fakeApi.onAutoUpgradesGet = { null }
            coordinator.refreshGlobalAutoUpgrades(expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.globalAutoUpgradesSupported && state.value.extensions.globalAutoUpgrades == null }
            fakeApi.onAutoUpgradesSet = { throw HubFailure(HubError.Protocol, status = 500) }
            coordinator.setGlobalAutoUpgrades(true, expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.togglingGlobalAutoUpgrades && state.value.extensions.feedback?.isError == true }
            assertFalse(state.value.extensions.globalAutoUpgradesSupported)
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun packConfirmSendsCascadeFalseKeyedLanesSerializeAndPreserveCascadeAndSnapshotless409FetchesFresh() {
        val lock = Any()
        val hubGen = AtomicLong(1L)
        val state = MutableStateFlow(SpatialUiState())
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

        val setEnabledCalls = mutableListOf<Pair<Boolean, Boolean>>() // (enabled, cascade)
        val plainSetConfigCalls = mutableListOf<Pair<JsonObject, String?>>()
        val contribStarted = CountDownLatch(1)
        val contribRelease = CompletableDeferred<Unit>()
        var gateContrib = false
        var pack409Once = true
        var snapshotless409Once = true

        var packDetail = SpatialExtensionsModel.demoDetail("feishu-connector").copy(
            packMembersFollow = true,
            packOn = listOf(ExtensionDependent("member-a", "Member A")),
            revision = "pack-rev-1",
            config = buildJsonObject {
                put("sync_interval_minutes", 5)
                put("digest_mode", "compact")
            },
        )

        val fakeApi = FakeExtensionManagement(
            onExtension = { packDetail },
            onSetEnabled = { _, enabled, cascade ->
                synchronized(setEnabledCalls) { setEnabledCalls += (enabled to cascade) }
                if (!enabled && !cascade && pack409Once) {
                    pack409Once = false
                    throw ExtensionHasDependents(
                        dependents = listOf(ExtensionDependent("ext-dep", "External Dependent")),
                        message = "external dependent active",
                    )
                }
                packDetail = packDetail.copy(
                    extension = packDetail.extension.copy(enabled = enabled, status = if (enabled) "running" else "disabled"),
                    packOn = if (enabled) packDetail.packOn else emptyList(),
                )
                packDetail
            },
            onSetContribution = { _, pt, cid, en ->
                if (gateContrib) {
                    gateContrib = false
                    contribStarted.countDown()
                    contribRelease.await()
                }
                packDetail = packDetail.copy(
                    contributions = packDetail.contributions?.map { c ->
                        if (c.point == pt && c.id == cid) c.copy(enabled = en) else c
                    },
                )
                packDetail
            },
            onSetConfig = { _, cfg, rev ->
                synchronized(plainSetConfigCalls) { plainSetConfigCalls += (cfg to rev) }
                if (snapshotless409Once) {
                    snapshotless409Once = false
                    // Simulate remote change on another field WITHOUT returning currentConfig/currentRevision in 409.
                    packDetail = packDetail.copy(
                        config = buildJsonObject {
                            put("sync_interval_minutes", 45)
                            put("digest_mode", "compact")
                        },
                        revision = "pack-rev-2",
                    )
                    throw ExtensionSettingsMoved("moved without snapshot", currentRevision = null, currentConfig = null)
                }
                packDetail = packDetail.copy(config = cfg, revision = "pack-rev-3")
                packDetail
            },
        )

        val coordinator = SpatialExtensionsCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { hubGen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeExtensionManagementLocked = { null },
            apiProvider = { fakeApi },
        )

        try {
            coordinator.openExtension("feishu-connector", expectedHubGen = 1L)
            awaitCondition { state.value.extensions.selectedDetail?.revision == "pack-rev-1" }

            // 1. P2-2: While a contribution write is in flight, other lanes are fenced out!
            gateContrib = true
            coordinator.setContribution("feishu-connector", "connectors", "inbox", enabled = false, expectedHubGen = 1L)
            assertTrue(contribStarted.await(2, TimeUnit.SECONDS))
            coordinator.requestSetEnabled("feishu-connector", enabled = false, cascade = false, expectedHubGen = 1L)
            assertNull("Pack prompt must not open while another mutation is active", state.value.extensions.pendingCascade)
            assertTrue(setEnabledCalls.isEmpty())
            contribRelease.complete(Unit)
            awaitCondition { state.value.extensions.mutatingContributionKeys.isEmpty() }

            // 2. P2-1: Disabling a pack opens pre-wire pack prompt (isPack=true, 0 wire calls).
            coordinator.requestSetEnabled("feishu-connector", enabled = false, cascade = false, packConfirmed = false, expectedHubGen = 1L)
            assertNotNull(state.value.extensions.pendingCascade)
            assertTrue(state.value.extensions.pendingCascade!!.isPack)
            assertEquals("member-a", state.value.extensions.pendingCascade!!.dependents.single().id)
            assertTrue(setEnabledCalls.isEmpty())

            // P2-2b: Running an unrelated contribution toggle while pendingCascade is shown must NOT erase the prompt!
            coordinator.setContribution("feishu-connector", "connectors", "calendar", enabled = false, expectedHubGen = 1L)
            awaitCondition {
                state.value.extensions.mutatingContributionKeys.isEmpty() &&
                    state.value.extensions.selectedDetail?.contributions?.first { it.id == "calendar" }?.enabled == false
            }
            assertNotNull("Unrelated contribution response must never erase pendingCascade", state.value.extensions.pendingCascade)
            assertTrue(state.value.extensions.pendingCascade!!.isPack)

            // Confirming the pack prompt sends packConfirmed=true, cascade=false -> hub returns 409 has_dependents!
            coordinator.requestSetEnabled("feishu-connector", enabled = false, cascade = false, packConfirmed = true, expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.mutatingExtension && state.value.extensions.pendingCascade?.isPack == false }
            assertEquals(listOf(false to false), setEnabledCalls)
            assertEquals("ext-dep", state.value.extensions.pendingCascade!!.dependents.single().id)

            // Confirming the second (dependents) prompt sends cascade=true and disables cleanly.
            coordinator.requestSetEnabled("feishu-connector", enabled = false, cascade = true, packConfirmed = true, expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.mutatingExtension && state.value.extensions.selectedDetail?.extension?.enabled == false }
            assertEquals(listOf(false to false, false to true), setEnabledCalls)
            assertNull(state.value.extensions.pendingCascade)

            // 3. Invalid number error blocks saveConfig; valid edit uses plain setConfig (no complex lists)
            // and recovers from a snapshotless 409 (!latestLoaded) by fetching fresh detail & rebasing!
            coordinator.updateDraftNumber(listOf("sync_interval_minutes"), "not-an-int", integer = true, expectedHubGen = 1L)
            coordinator.saveConfig("feishu-connector", expectedHubGen = 1L)
            assertTrue(plainSetConfigCalls.isEmpty())
            coordinator.resetDraftToSaved(expectedHubGen = 1L)

            coordinator.updateDraftField(listOf("digest_mode"), JsonPrimitive("detailed"), expectedHubGen = 1L)
            coordinator.saveConfig("feishu-connector", expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.savingConfig && state.value.extensions.configConflict != null }
            assertFalse(state.value.extensions.configConflict!!.latestLoaded)

            // Retrying saveConfig fetches pack-rev-2, rebases digest_mode="detailed" onto sync_interval_minutes=45, and saves!
            coordinator.saveConfig("feishu-connector", expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.savingConfig && state.value.extensions.configConflict == null }
            val (savedCfg, savedRev) = plainSetConfigCalls.last()
            assertEquals("pack-rev-2", savedRev)
            assertEquals(JsonPrimitive(45), savedCfg["sync_interval_minutes"])
            assertEquals(JsonPrimitive("detailed"), savedCfg["digest_mode"])
            assertEquals("pack-rev-3", state.value.extensions.selectedDetail?.revision)
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun demoModeSupportsStatefulCascadeConfigSecretsContributionsHandoffAndGlobalAuto() {
        val lock = Any()
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(extensions = SpatialParityCodecs.demoExtensions()),
            ),
        )
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val demoJson = listOf(
            File("../core/demo/src/main/assets/demo/Demo.en.json"),
            File("android/core/demo/src/main/assets/demo/Demo.en.json"),
        ).first { it.isFile }.readText()
        val demoHub = DemoHub(demoJson, scope)

        val coordinator = SpatialExtensionsCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { demoHub },
            activeExtensionManagementLocked = { null },
        )

        try {
            coordinator.refreshGlobalAutoUpgrades()
            assertEquals(true, state.value.extensions.globalAutoUpgrades)
            coordinator.setGlobalAutoUpgrades(false)
            assertEquals(false, state.value.extensions.globalAutoUpgrades)

            coordinator.openExtension("feishu-connector")
            assertEquals("feishu-connector", state.value.extensions.selectedDetail?.extension?.id)

            // Disabling feishu-connector triggers Demo dependent cascade prompt for github-connector!
            coordinator.requestSetEnabled("feishu-connector", enabled = false, cascade = false)
            assertNotNull(state.value.extensions.pendingCascade)
            assertEquals("github-connector", state.value.extensions.pendingCascade!!.dependents.single().id)
            coordinator.requestSetEnabled("feishu-connector", enabled = false, cascade = true)
            assertNull(state.value.extensions.pendingCascade)
            assertEquals("disabled", state.value.hubParity.extensions.first { it.id == "feishu-connector" }.status)
            assertEquals("disabled", state.value.hubParity.extensions.first { it.id == "github-connector" }.status)

            // Save config, toggle contribution, set/clear secret, remove handoff rule in Demo mode.
            coordinator.updateDraftNumber(listOf("sync_interval_minutes"), "15", integer = true)
            coordinator.saveConfig("feishu-connector")
            assertEquals(JsonPrimitive(15L), state.value.extensions.selectedDetail?.config?.get("sync_interval_minutes"))

            coordinator.setContribution("feishu-connector", "connectors", "inbox", enabled = false)
            assertEquals(false, state.value.extensions.selectedDetail?.contributions?.first { it.id == "inbox" }?.enabled)

            coordinator.setSecret("feishu-connector", "webhook_token", "demo-val-4321")
            assertEquals("4321", state.value.extensions.selectedDetail?.secrets?.first { it.name == "webhook_token" }?.hint)
            coordinator.clearSecret("feishu-connector", "webhook_token")
            assertFalse(state.value.extensions.selectedDetail!!.secrets.first { it.name == "webhook_token" }.set)

            coordinator.removeHandoffRule("feishu-connector", "hr-demo-1")
            assertTrue(state.value.extensions.selectedDetail!!.handoffRules.isEmpty())

            // Read-only builtin voice-realtime refuses edits cleanly.
            coordinator.openExtension("voice-realtime")
            assertTrue(state.value.extensions.selectedDetail!!.readOnly)
            coordinator.requestSetEnabled("voice-realtime", enabled = false)
            assertEquals(true, state.value.extensions.selectedDetail!!.extension.enabled)
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun wave33StringsMaintainStrictTrilingualParityAndServerBranding() {
        val resRoot = listOf(
            File("src/main/res"),
            File("android/spacepro/src/main/res"),
        ).first { it.isDirectory }
        val en = File(resRoot, "values/strings.xml").readText()
        val zh = File(resRoot, "values-zh/strings.xml").readText()
        val ja = File(resRoot, "values-ja/strings.xml").readText()

        val required = listOf(
            "spacepro_ext_notice_enabled",
            "spacepro_ext_notice_disabled",
            "spacepro_ext_notice_cascade_disabled",
            "spacepro_ext_notice_auto_upgrade_saved",
            "spacepro_ext_notice_global_auto_saved",
            "spacepro_ext_notice_contribution_saved",
            "spacepro_ext_notice_config_saved",
            "spacepro_ext_notice_config_conflict",
            "spacepro_ext_notice_secret_saved",
            "spacepro_ext_notice_secret_cleared",
            "spacepro_ext_notice_handoff_removed",
            "spacepro_ext_err_unsupported",
            "spacepro_ext_global_auto_upgrade_title",
            "spacepro_ext_cascade_title",
            "spacepro_ext_cascade_confirm",
            "spacepro_ext_readonly_badge",
            "spacepro_ext_enabled_switch",
            "spacepro_ext_auto_upgrade_switch",
            "spacepro_ext_config_title",
            "spacepro_ext_conflict_apply_cta",
            "spacepro_ext_conflict_discard_cta",
            "spacepro_ext_config_save_cta",
            "spacepro_ext_secrets_title",
            "spacepro_ext_secret_save_cta",
            "spacepro_ext_secret_clear_confirm",
            "spacepro_ext_contributions_title",
            "spacepro_ext_schedules_toggle",
            "spacepro_ext_permissions_toggle",
            "spacepro_ext_handoff_rules_title",
            "spacepro_ext_handoff_remove_confirm",
        )
        for (name in required) {
            val token = "name=\"$name\""
            assertTrue("Missing $name in en", en.contains(token))
            assertTrue("Missing $name in zh", zh.contains(token))
            assertTrue("Missing $name in ja", ja.contains(token))
        }

        // Strict Persona server branding parity across all 3 locales.
        assertTrue(en.contains("Settings changed elsewhere on the Persona server."))
        assertTrue(zh.contains("Persona 服务器上的设置已在别处更新"))
        assertTrue(ja.contains("Persona サーバー上で設定が別の場所から変更されました。"))
        assertTrue(en.contains("Stored write-only on the Persona server"))
        assertTrue(zh.contains("以只写方式保存在 Persona 服务器中"))
        assertTrue(ja.contains("Persona サーバーに書き込み専用で保存され"))
    }

    @Test
    fun wave33ReviewHardeningDirtyRefreshConflictImmediateMachineSaveAndKeyedSeqFencing() {
        val lock = Any()
        val hubGen = AtomicLong(1L)
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(extensions = SpatialParityCodecs.demoExtensions()),
            ),
        )
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

        val baseDetail = SpatialExtensionsModel.demoDetail("feishu-connector").copy(
            config = buildJsonObject {
                put("sync_interval_minutes", 5)
                put("digest_mode", "compact")
                put("target_machines", JsonArray(emptyList()))
            },
            revision = "rev-1",
        )
        var serverDetail = baseDetail
        val preserveCalls = mutableListOf<Pair<JsonObject, String?>>()
        var failImmediateOnce = false
        var conflictImmediateOnce = false

        val contrib1Started = CountDownLatch(1)
        val contrib1Release = CompletableDeferred<Unit>()
        val contrib1Exited = CountDownLatch(1)
        val contrib2Started = CountDownLatch(1)
        val contrib2Release = CompletableDeferred<Unit>()
        val contribInvocation = AtomicInteger(0)
        var gateReload = false
        val reloadStarted = CountDownLatch(1)
        val reloadRelease = CompletableDeferred<Unit>()

        val fakeApi = FakeExtensionManagement(
            onExtension = {
                if (gateReload) {
                    reloadStarted.countDown()
                    reloadRelease.await()
                }
                serverDetail
            },
            onSetAutoUpgrade = { _, auto ->
                serverDetail = serverDetail.copy(
                    extension = serverDetail.extension.copy(autoUpgrade = auto),
                    config = buildJsonObject {
                        put("sync_interval_minutes", 30)
                        put("digest_mode", "compact")
                        put("target_machines", JsonArray(emptyList()))
                    },
                    revision = "rev-3",
                )
                serverDetail
            },
            onSetConfigPreserving = { _, cfg, rev ->
                synchronized(preserveCalls) { preserveCalls += (cfg to rev) }
                if (failImmediateOnce) {
                    failImmediateOnce = false
                    throw IllegalStateException("server rejected machine toggle")
                }
                if (conflictImmediateOnce) {
                    conflictImmediateOnce = false
                    serverDetail = serverDetail.copy(
                        config = buildJsonObject {
                            put("sync_interval_minutes", 60)
                            put("digest_mode", "compact")
                            put("target_machines", JsonArray(emptyList()))
                        },
                        revision = "rev-4",
                    )
                    throw ExtensionSettingsMoved(
                        "moved during immediate toggle",
                        currentRevision = "rev-4",
                        currentConfig = serverDetail.config,
                    )
                }
                serverDetail = serverDetail.copy(config = cfg, revision = "rev-5")
                serverDetail
            },
            onSetContribution = { _, _, _, en ->
                val call = contribInvocation.incrementAndGet()
                if (call == 1) {
                    contrib1Started.countDown()
                    try {
                        contrib1Release.await()
                    } finally {
                        contrib1Exited.countDown()
                    }
                } else {
                    contrib2Started.countDown()
                    contrib2Release.await()
                }
                serverDetail.copy(
                    contributions = serverDetail.contributions?.map { c ->
                        if (c.id == "inbox") c.copy(enabled = en) else c
                    },
                )
            },
        )

        val coordinator = SpatialExtensionsCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { hubGen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeExtensionManagementLocked = { null },
            apiProvider = { fakeApi },
        )

        try {
            coordinator.openExtension("feishu-connector", expectedHubGen = 1L)
            awaitCondition { state.value.extensions.selectedDetail?.revision == "rev-1" }

            // 1. P1: Dirty manual refresh when server config/revision moved MUST rebase AND enter configConflict!
            coordinator.updateDraftField(listOf("digest_mode"), JsonPrimitive("detailed"), expectedHubGen = 1L)
            serverDetail = baseDetail.copy(
                config = buildJsonObject {
                    put("sync_interval_minutes", 45)
                    put("digest_mode", "compact")
                    put("target_machines", JsonArray(emptyList()))
                },
                revision = "rev-2",
            )
            coordinator.reloadSelectedExtension(expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.detailLoading && state.value.extensions.selectedDetail?.revision == "rev-2" }
            assertEquals(JsonPrimitive(45), state.value.extensions.draftConfig["sync_interval_minutes"])
            assertEquals(JsonPrimitive("detailed"), state.value.extensions.draftConfig["digest_mode"])
            assertNotNull("Dirty refresh with remote divergence must enter configConflict", state.value.extensions.configConflict)
            assertEquals("rev-2", state.value.extensions.configConflict!!.latestRevision)
            assertEquals(SpatialExtensionNoticeKind.ConfigConflict, state.value.extensions.feedback?.noticeKind)

            // Clear conflict and verify dirty non-config mutation (setAutoUpgrade) returning newer revision also enters configConflict.
            coordinator.discardConflictDraftAndLoadLatest("feishu-connector", expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.detailLoading && state.value.extensions.configConflict == null }
            coordinator.updateDraftField(listOf("digest_mode"), JsonPrimitive("detailed"), expectedHubGen = 1L)
            coordinator.setAutoUpgrade("feishu-connector", auto = false, expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.mutatingExtension && state.value.extensions.selectedDetail?.revision == "rev-3" }
            assertNotNull("Dirty non-config mutation with remote config divergence must enter configConflict", state.value.extensions.configConflict)
            assertEquals(JsonPrimitive(30), state.value.extensions.draftConfig["sync_interval_minutes"])
            assertEquals(JsonPrimitive("detailed"), state.value.extensions.draftConfig["digest_mode"])

            // 2. P2: Machine-list toggle saves immediately via setConfigPreservingEntries, preserves unrelated dirty draft,
            // rolls back ONLY target_machines on failure, and recovers cleanly from 409 ExtensionSettingsMoved!
            coordinator.discardConflictDraftAndLoadLatest("feishu-connector", expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.detailLoading && state.value.extensions.configConflict == null }
            coordinator.updateDraftField(listOf("digest_mode"), JsonPrimitive("detailed"), expectedHubGen = 1L)

            // 2a. Failure rolls back target_machines only and preserves dirty digest_mode="detailed".
            failImmediateOnce = true
            val nextMachines = JsonArray(listOf(JsonPrimitive("mac-studio")))
            coordinator.saveConfigFieldImmediately("feishu-connector", listOf("target_machines"), nextMachines, expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.savingConfig && state.value.extensions.feedback?.isError == true }
            assertEquals(JsonArray(emptyList()), state.value.extensions.draftConfig["target_machines"])
            assertEquals(JsonPrimitive("detailed"), state.value.extensions.draftConfig["digest_mode"])
            // Wire payload sent ONLY server base ("compact") + toggled target_machines, NOT unsaved "detailed"!
            val (failedPayload, _) = preserveCalls.last()
            assertEquals(JsonPrimitive("compact"), failedPayload["digest_mode"])
            assertEquals(nextMachines, failedPayload["target_machines"])

            // 2b. 409 ExtensionSettingsMoved preserves immediatePath + value and rebases remote sync_interval_minutes=60.
            conflictImmediateOnce = true
            coordinator.saveConfigFieldImmediately("feishu-connector", listOf("target_machines"), nextMachines, expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.savingConfig && state.value.extensions.configConflict != null }
            assertEquals(listOf("target_machines"), state.value.extensions.configConflict!!.immediatePath)
            assertEquals("rev-4", state.value.extensions.configConflict!!.latestRevision)
            assertEquals(JsonPrimitive(60), state.value.extensions.draftConfig["sync_interval_minutes"])
            assertEquals(JsonPrimitive("detailed"), state.value.extensions.draftConfig["digest_mode"])
            assertEquals(nextMachines, state.value.extensions.draftConfig["target_machines"])

            // Confirming conflict applies immediate machine toggle at rev-4 and STILL keeps unrelated dirty digest_mode="detailed"!
            coordinator.saveConfig("feishu-connector", expectedHubGen = 1L)
            awaitCondition { !state.value.extensions.savingConfig && state.value.extensions.selectedDetail?.revision == "rev-5" }
            assertNull(state.value.extensions.configConflict)
            assertEquals(nextMachines, state.value.extensions.selectedDetail?.config?.get("target_machines"))
            assertEquals(JsonPrimitive("compact"), state.value.extensions.selectedDetail?.config?.get("digest_mode"))
            assertEquals(JsonPrimitive("detailed"), state.value.extensions.draftConfig["digest_mode"])

            // 3. P2: Stale keyed mutation finally MUST NEVER clear a replacement op's busy key.
            coordinator.setContribution("feishu-connector", "connectors", "inbox", enabled = false, expectedHubGen = 1L)
            assertTrue(contrib1Started.await(2, TimeUnit.SECONDS))
            synchronized(lock) { coordinator.clearLocked() }
            // Reset busy key manually as hub teardown would, then start op #2 on the same key before releasing op #1.
            state.value = state.value.copy(
                extensions = state.value.extensions.copy(mutatingContributionKeys = emptySet()),
            )
            coordinator.setContribution("feishu-connector", "connectors", "inbox", enabled = false, expectedHubGen = 1L)
            assertTrue(contrib2Started.await(2, TimeUnit.SECONDS))
            assertTrue("connectors/inbox" in state.value.extensions.mutatingContributionKeys)
            contrib1Release.complete(Unit)
            assertTrue(contrib1Exited.await(2, TimeUnit.SECONDS))
            synchronized(lock) {
                assertTrue(
                    "Stale op #1 finally must never clear op #2 busy key",
                    "connectors/inbox" in state.value.extensions.mutatingContributionKeys,
                )
            }
            contrib2Release.complete(Unit)
            awaitCondition { state.value.extensions.mutatingContributionKeys.isEmpty() }

            // 4. P2-4: Immediate field save cancelling an in-flight detail reload MUST clear detailLoading=false!
            gateReload = true
            coordinator.reloadSelectedExtension(expectedHubGen = 1L)
            assertTrue(reloadStarted.await(2, TimeUnit.SECONDS))
            assertTrue(state.value.extensions.detailLoading)
            coordinator.saveConfigFieldImmediately(
                "feishu-connector",
                listOf("target_machines"),
                JsonArray(emptyList()),
                expectedHubGen = 1L,
            )
            assertFalse("Immediate save cancelling reload must clear detailLoading immediately", state.value.extensions.detailLoading)
            awaitCondition { !state.value.extensions.savingConfig }
            assertFalse(state.value.extensions.detailLoading)
            gateReload = false
        } finally {
            reloadRelease.complete(Unit)
            contrib1Release.complete(Unit)
            contrib2Release.complete(Unit)
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }
}
