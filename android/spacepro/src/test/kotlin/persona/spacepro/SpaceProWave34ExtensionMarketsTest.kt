package persona.spacepro

import java.io.File
import java.time.Instant
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.flowOf
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.CatalogExtension
import persona.core.contracts.api.ExtensionCatalog
import persona.core.contracts.api.ExtensionDependent
import persona.core.contracts.api.ExtensionDetail
import persona.core.contracts.api.ExtensionFailedMember
import persona.core.contracts.api.ExtensionHasDependents
import persona.core.contracts.api.ExtensionManagement
import persona.core.contracts.api.ExtensionMarket
import persona.core.contracts.api.ExtensionOpStep
import persona.core.contracts.api.ExtensionOperation
import persona.core.contracts.api.ExtensionPackMember
import persona.core.contracts.api.ExtensionPartialUninstall
import persona.core.contracts.api.ExtensionPermission
import persona.core.contracts.api.ExtensionPreview
import persona.core.contracts.api.ExtensionRemoval
import persona.core.contracts.api.ExtensionUiContext
import persona.core.contracts.api.ExtensionUiPlace
import persona.core.contracts.api.ExtensionUiResult
import persona.core.contracts.api.ExtensionView
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.MarketSignature
import persona.core.contracts.api.PreviewManifest
import persona.core.demo.DemoHub
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.HubParitySnapshot
import persona.spacepro.state.SpatialExtensionMarketsCoordinator
import persona.spacepro.state.SpatialExtensionMarketsModel
import persona.spacepro.state.SpatialExtensionsModel
import persona.spacepro.state.SpatialExtensionsTab
import persona.spacepro.state.SpatialMarketNoticeKind
import persona.spacepro.state.SpatialParityCodecs
import persona.spacepro.state.SpatialUiState

class SpaceProWave34ExtensionMarketsTest {

    private fun awaitCondition(timeoutMs: Long = 3_000L, predicate: () -> Boolean) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (predicate()) return
            Thread.sleep(10L)
        }
        assertTrue("Condition not met within ${timeoutMs}ms", predicate())
    }

    private class FakeMarketApi(
        var onExtension: suspend (String) -> ExtensionDetail = { id -> SpatialExtensionsModel.demoDetail(id) },
        var onCatalog: suspend (String, String?, Boolean) -> ExtensionCatalog = { _, _, _ -> ExtensionCatalog() },
        var onAddMarket: suspend (String, String?) -> ExtensionMarket = { spec, tok ->
            ExtensionMarket(id = "added", spec = spec, name = spec, hasToken = !tok.isNullOrBlank())
        },
        var onRefreshMarket: suspend (String) -> ExtensionMarket = { id -> ExtensionMarket(id = id, spec = id, name = id) },
        var onSetToken: suspend (String, String) -> ExtensionMarket = { id, tok ->
            ExtensionMarket(id = id, spec = id, name = id, hasToken = tok.isNotBlank())
        },
        var onRemoveMarket: suspend (String) -> Unit = {},
        var onPreview: suspend (String, String) -> ExtensionPreview = { market, id ->
            ExtensionPreview(
                previewId = "prev-$id",
                manifest = PreviewManifest(id = id, name = id, version = "1.0.0"),
                permissionsDigest = "sha256:test",
                expiresAt = Instant.parse("2026-12-20T12:00:00Z").toString(),
                market = market,
            )
        },
        var onInstall: suspend (ExtensionPreview) -> ExtensionDetail = { preview ->
            ExtensionDetail(
                extension = HubExtension(
                    id = preview.manifest?.id ?: "ext",
                    name = preview.manifest?.name ?: "Ext",
                    kind = "connectors",
                    status = "running",
                    version = preview.manifest?.version ?: "1.0.0",
                    source = "installed",
                    enabled = true,
                ),
            )
        },
        var onUpgrade: suspend (String, ExtensionPreview) -> ExtensionDetail = { id, preview ->
            ExtensionDetail(
                extension = HubExtension(
                    id = id,
                    name = preview.manifest?.name ?: id,
                    kind = "connectors",
                    status = "running",
                    version = preview.manifest?.version ?: "2.0.0",
                    source = "installed",
                    enabled = true,
                ),
            )
        },
        var onUninstall: suspend (String, Boolean, Boolean, Boolean) -> ExtensionRemoval = { _, _, _, _ -> ExtensionRemoval() },
        var onStartFromMarket: suspend (String, String) -> ExtensionOperation = { _, id ->
            ExtensionOperation(id = "op-$id", kind = "install", extension = id, state = ExtensionOperation.Running)
        },
        var onAgree: suspend (ExtensionPreview, String?) -> ExtensionOperation = { preview, up ->
            ExtensionOperation(
                id = "op-agree",
                kind = if (up != null) "upgrade" else "install",
                extension = up ?: preview.manifest?.id.orEmpty(),
                state = ExtensionOperation.Succeeded,
            )
        },
        var onOperation: suspend (String) -> ExtensionOperation = { id ->
            ExtensionOperation(id = id, state = ExtensionOperation.Succeeded)
        },
        var onRetryOperation: suspend (String) -> ExtensionOperation = { id ->
            ExtensionOperation(id = id, state = ExtensionOperation.Succeeded)
        },
        var onCancelOperation: suspend (String) -> Unit = {},
    ) : ExtensionManagement {
        override val available: Flow<Boolean> = flowOf(true)
        override suspend fun extensions(): List<HubExtension> = emptyList()
        override suspend fun extension(id: String): ExtensionDetail = onExtension(id)
        override suspend fun setEnabled(id: String, enabled: Boolean, cascade: Boolean): ExtensionDetail =
            SpatialExtensionsModel.demoDetail(id)
        override suspend fun setAutoUpgrade(id: String, auto: Boolean): ExtensionDetail =
            SpatialExtensionsModel.demoDetail(id)
        override suspend fun setContribution(id: String, point: String, contribution: String, enabled: Boolean): ExtensionDetail =
            SpatialExtensionsModel.demoDetail(id)
        override suspend fun setConfig(id: String, config: JsonObject): ExtensionDetail =
            SpatialExtensionsModel.demoDetail(id)
        override suspend fun setConfig(id: String, config: JsonObject, expectedRevision: String?): ExtensionDetail =
            SpatialExtensionsModel.demoDetail(id)
        override suspend fun setSecret(id: String, name: String, value: String): ExtensionDetail =
            SpatialExtensionsModel.demoDetail(id)
        override suspend fun setSecretReference(id: String, name: String, reference: String): ExtensionDetail =
            SpatialExtensionsModel.demoDetail(id)
        override suspend fun clearSecret(id: String, name: String): ExtensionDetail =
            SpatialExtensionsModel.demoDetail(id)
        override suspend fun removeHandoffRule(id: String, rule: String): ExtensionDetail =
            SpatialExtensionsModel.demoDetail(id)
        override suspend fun uiPlaces(placement: String, launcher: String?, machine: String?): List<ExtensionUiPlace> =
            emptyList()
        override suspend fun renderUi(extension: String, ui: String, context: ExtensionUiContext?, state: String?): ExtensionView =
            throw UnsupportedOperationException()
        override suspend fun uiAction(
            extension: String,
            ui: String,
            action: String,
            context: ExtensionUiContext?,
            state: String?,
            values: Map<String, String>?,
        ): ExtensionUiResult = throw UnsupportedOperationException()
        override suspend fun markets(): List<ExtensionMarket> = emptyList()
        override suspend fun addMarket(spec: String, token: String?): ExtensionMarket = onAddMarket(spec, token)
        override suspend fun removeMarket(id: String) = onRemoveMarket(id)
        override suspend fun refreshMarket(id: String): ExtensionMarket = onRefreshMarket(id)
        override suspend fun setMarketToken(id: String, token: String): ExtensionMarket = onSetToken(id, token)
        override suspend fun catalog(query: String, market: String?, refresh: Boolean): ExtensionCatalog =
            onCatalog(query, market, refresh)
        override suspend fun previewFromMarket(market: String, extension: String): ExtensionPreview =
            onPreview(market, extension)
        override suspend fun install(preview: ExtensionPreview): ExtensionDetail = onInstall(preview)
        override suspend fun upgrade(id: String, preview: ExtensionPreview): ExtensionDetail = onUpgrade(id, preview)
        override suspend fun uninstall(id: String, keepData: Boolean, cascade: Boolean, members: Boolean): ExtensionRemoval =
            onUninstall(id, keepData, cascade, members)
        override suspend fun startFromMarket(market: String, extension: String): ExtensionOperation =
            onStartFromMarket(market, extension)
        override suspend fun agree(preview: ExtensionPreview, upgradeOf: String?): ExtensionOperation =
            onAgree(preview, upgradeOf)
        override suspend fun operation(id: String): ExtensionOperation = onOperation(id)
        override suspend fun retryOperation(id: String): ExtensionOperation = onRetryOperation(id)
        override suspend fun cancelOperation(id: String) = onCancelOperation(id)
    }

    @Test
    fun pureModelComputesStandingActionsPermissionsExpiryAndRedaction() {
        val upgradable = CatalogExtension(
            market = "official",
            id = "feishu",
            name = "Feishu",
            version = "2.2.0",
            installed = "2.1.0",
            fromThisMarket = true,
            upgradable = true,
        )
        assertEquals(SpatialExtensionMarketsModel.CatalogStanding.Upgradable, SpatialExtensionMarketsModel.standing(upgradable))
        assertEquals(
            listOf(SpatialExtensionMarketsModel.CatalogAction.Upgrade, SpatialExtensionMarketsModel.CatalogAction.Uninstall),
            SpatialExtensionMarketsModel.actions(upgradable, canInstall = true),
        )
        assertTrue(SpatialExtensionMarketsModel.actions(upgradable, canInstall = false).isEmpty())

        val installed = CatalogExtension(market = "official", id = "gh", name = "GH", installed = "1.0.0", fromThisMarket = true)
        assertEquals(SpatialExtensionMarketsModel.CatalogStanding.Installed, SpatialExtensionMarketsModel.standing(installed))
        assertEquals(
            listOf(SpatialExtensionMarketsModel.CatalogAction.Uninstall),
            SpatialExtensionMarketsModel.actions(installed, canInstall = true),
        )

        val elsewhere = CatalogExtension(market = "community", id = "local", name = "Local", installed = "1.0.0", installedSource = "hub.json")
        assertEquals(SpatialExtensionMarketsModel.CatalogStanding.InstalledElsewhere, SpatialExtensionMarketsModel.standing(elsewhere))
        assertTrue(SpatialExtensionMarketsModel.actions(elsewhere, canInstall = true).isEmpty())

        val unavailable = CatalogExtension(market = "official", id = "win", name = "Win", problem = "No linux-arm64 package")
        assertEquals(SpatialExtensionMarketsModel.CatalogStanding.Unavailable, SpatialExtensionMarketsModel.standing(unavailable))
        assertTrue(SpatialExtensionMarketsModel.actions(unavailable, canInstall = true).isEmpty())

        val available = CatalogExtension(market = "official", id = "linear", name = "Linear", version = "1.1.0")
        assertEquals(SpatialExtensionMarketsModel.CatalogStanding.Available, SpatialExtensionMarketsModel.standing(available))
        assertEquals(
            listOf(SpatialExtensionMarketsModel.CatalogAction.Install),
            SpatialExtensionMarketsModel.actions(available, canInstall = true),
        )

        val renamed = CatalogExtension(
            market = "official",
            id = "feishu-v2",
            name = "Feishu",
            version = "2.2.0",
            installed = "2.1.0",
            fromThisMarket = true,
            upgradable = true,
            renameFrom = "feishu-connector",
        )
        assertEquals("feishu-connector", SpatialExtensionMarketsModel.installedExtensionId(renamed))
        assertEquals("linear", SpatialExtensionMarketsModel.installedExtensionId(available))

        val fixedNow = Instant.parse("2026-12-20T10:00:00Z")
        val validPreview = ExtensionPreview(
            previewId = "p1",
            manifest = PreviewManifest(id = "feishu", version = "2.2.0"),
            expiresAt = "2026-12-20T10:10:00Z",
            upgrade = true,
            morePermissions = true,
            addedPermissions = listOf(ExtensionPermission("calendar.read", "Calendar")),
        )
        assertTrue(SpatialExtensionMarketsModel.asksForMorePermissions(validPreview))
        assertTrue(SpatialExtensionMarketsModel.canConfirmPreview(validPreview, fixedNow))
        assertFalse(SpatialExtensionMarketsModel.isPreviewExpired(validPreview, fixedNow))

        val expiredPreview = validPreview.copy(expiresAt = "2026-12-20T09:59:59Z")
        assertTrue(SpatialExtensionMarketsModel.isPreviewExpired(expiredPreview, fixedNow))
        assertFalse(SpatialExtensionMarketsModel.canConfirmPreview(expiredPreview, fixedNow))

        assertTrue(SpatialExtensionMarketsModel.isGitHubMarket("github:owner/repo"))
        assertFalse(SpatialExtensionMarketsModel.isGitHubMarket("https://example.test/index.json"))
        assertEquals("2026-12-20 09:00", SpatialExtensionMarketsModel.formatFetchedAt("2026-12-20T09:00:00Z"))

        val redacted = SpatialExtensionMarketsModel.redactError(
            IllegalStateException("Auth failed Bearer secret-token-999"),
            "en",
        )
        assertFalse(redacted.contains("secret-token-999"))
    }

    @Test
    fun liveCoordinatorCoversCatalogRegistrySyncPreviewUpgradeExpiryAndUninstallFlows() {
        val lock = Any()
        val hubGen = AtomicLong(1L)
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(
                    extensions = SpatialParityCodecs.demoExtensions(),
                    extensionsCanInstall = true,
                    extensionsMarketsEnabled = true,
                ),
            ),
        )
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val fixedNow = Instant.parse("2026-12-20T10:00:00Z")

        val catalogCalls = mutableListOf<Triple<String, String?, Boolean>>()
        val addCalls = mutableListOf<Pair<String, String?>>()
        val tokenCalls = mutableListOf<Pair<String, String>>()
        val removedMarkets = mutableListOf<String>()
        val upgradeCalls = mutableListOf<String>()
        val uninstallCalls = mutableListOf<List<Any>>()
        val changedCount = AtomicInteger(0)
        val mutatedIds = mutableListOf<String>()
        val uninstalledIds = mutableListOf<String>()

        var currentMarkets = listOf(
            ExtensionMarket(id = "official", spec = "official", name = "Official", official = true, signature = MarketSignature("signed")),
            ExtensionMarket(id = "community", spec = "github:org/ext", name = "Community", official = false, hasToken = false),
        )
        var returnExpiredPreview = false
        var failMarket404Once = false
        var uninstallMode = "cascade" // "cascade" -> "warnings" -> "partial"

        val fakeApi = FakeMarketApi(
            onCatalog = { q, m, r ->
                synchronized(catalogCalls) { catalogCalls += Triple(q, m, r) }
                ExtensionCatalog(
                    markets = currentMarkets,
                    extensions = listOf(
                        CatalogExtension(market = "official", id = "linear-sync", name = "Linear", version = "1.1.0"),
                        CatalogExtension(
                            market = "official",
                            id = "feishu-v2",
                            name = "Feishu",
                            version = "2.2.0",
                            installed = "2.1.0",
                            fromThisMarket = true,
                            upgradable = true,
                            renameFrom = "feishu-connector",
                        ),
                    ),
                    platform = "linux-arm64",
                )
            },
            onAddMarket = { spec, tok ->
                if (failMarket404Once) {
                    failMarket404Once = false
                    throw HubFailure(HubError.Protocol, status = 404)
                }
                synchronized(addCalls) { addCalls += (spec to tok) }
                val added = ExtensionMarket(id = "custom-1", spec = spec, name = "Custom", hasToken = tok != null)
                currentMarkets = currentMarkets + added
                added
            },
            onSetToken = { id, tok ->
                synchronized(tokenCalls) { tokenCalls += (id to tok) }
                currentMarkets = currentMarkets.map { if (it.id == id) it.copy(hasToken = tok.isNotBlank()) else it }
                currentMarkets.first { it.id == id }
            },
            onRemoveMarket = { id ->
                synchronized(removedMarkets) { removedMarkets += id }
                currentMarkets = currentMarkets.filterNot { it.id == id }
            },
            onPreview = { market, id ->
                ExtensionPreview(
                    previewId = "prev-$id",
                    manifest = PreviewManifest(id = id, name = id, version = "2.2.0"),
                    permissionsDigest = "sha256:ok",
                    expiresAt = if (returnExpiredPreview) {
                        fixedNow.minusSeconds(5L).toString()
                    } else {
                        fixedNow.plusSeconds(300L).toString()
                    },
                    upgrade = id == "feishu-v2",
                    market = market,
                )
            },
            onUpgrade = { upgradeOf, preview ->
                synchronized(upgradeCalls) { upgradeCalls += upgradeOf }
                ExtensionDetail(
                    extension = HubExtension(
                        id = preview.manifest?.id ?: upgradeOf,
                        name = "Feishu",
                        kind = "connectors",
                        status = "running",
                        version = "2.2.0",
                        source = "installed",
                        enabled = true,
                    ),
                )
            },
            onUninstall = { id, keepData, cascade, members ->
                synchronized(uninstallCalls) { uninstallCalls += listOf(id, keepData, cascade, members) }
                when (uninstallMode) {
                    "cascade" -> {
                        if (!cascade) {
                            throw ExtensionHasDependents(
                                dependents = listOf(ExtensionDependent("github-connector", "GitHub")),
                                message = "has dependents",
                            )
                        }
                        ExtensionRemoval(warnings = listOf("Remove lingering webhook in Feishu console."))
                    }
                    "partial" -> {
                        throw ExtensionPartialUninstall(
                            removed = listOf("member-a"),
                            failed = listOf(ExtensionFailedMember("member-b", "busy")),
                            remaining = listOf("pack-x", "member-b"),
                            message = "partial",
                        )
                    }
                    else -> ExtensionRemoval()
                }
            },
        )

        val coordinator = SpatialExtensionMarketsCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { hubGen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeExtensionManagementLocked = { null },
            onExtensionsChanged = { changedCount.incrementAndGet() },
            onExtensionMutated = { _, id -> synchronized(mutatedIds) { mutatedIds += id } },
            onExtensionUninstalled = { _, id -> synchronized(uninstalledIds) { uninstalledIds += id } },
            apiProvider = { fakeApi },
            nowProvider = { fixedNow },
            pollIntervalMs = 5L,
            searchDebounceMs = 0L,
        )

        try {
            // 1. Selecting Market tab auto-loads catalog; filtering + search + forceRefresh forward exact args.
            coordinator.selectTab(SpatialExtensionsTab.Market, expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.catalogLoading && state.value.extensionMarkets.catalog != null }
            assertEquals(Triple("", null, false), catalogCalls.last())

            coordinator.selectCatalogMarket("community", expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.catalogLoading && catalogCalls.size >= 2 }
            assertEquals(Triple("", "community", false), catalogCalls.last())

            coordinator.updateCatalogQuery("linear", expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.catalogLoading && catalogCalls.size >= 3 }
            assertEquals(Triple("linear", "community", false), catalogCalls.last())

            coordinator.refreshCatalog(forceRefresh = true, expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.catalogLoading && catalogCalls.size >= 4 }
            assertEquals(Triple("linear", "community", true), catalogCalls.last())

            // 2. Market registry mutations: 404 Unsupported, add, setToken, clearToken, remove (resets selectedMarketId!).
            failMarket404Once = true
            coordinator.addMarket("github:org/new", "ghp_secret", expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.marketActionBusy && state.value.extensionMarkets.feedback?.isError == true }
            assertEquals(SpatialMarketNoticeKind.Unsupported, state.value.extensionMarkets.feedback?.noticeKind)

            coordinator.addMarket("github:org/new", "ghp_secret", expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.marketActionBusy && state.value.extensionMarkets.marketAddEpoch == 1L }
            assertEquals(SpatialMarketNoticeKind.MarketAdded, state.value.extensionMarkets.feedback?.noticeKind)
            assertEquals("github:org/new" to "ghp_secret", addCalls.last())

            coordinator.setMarketToken("community", "ghp_updated", expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.marketActionBusy && state.value.extensionMarkets.marketTokenEpoch == 1L }
            assertEquals(SpatialMarketNoticeKind.MarketTokenSaved, state.value.extensionMarkets.feedback?.noticeKind)
            assertEquals("community" to "ghp_updated", tokenCalls.last())

            coordinator.setMarketToken("community", "", expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.marketActionBusy && state.value.extensionMarkets.marketTokenEpoch == 2L }
            assertEquals(SpatialMarketNoticeKind.MarketTokenCleared, state.value.extensionMarkets.feedback?.noticeKind)

            coordinator.removeMarket("community", expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.marketActionBusy && !state.value.extensionMarkets.catalogLoading && state.value.extensionMarkets.selectedMarketId == null }
            assertEquals(listOf("community"), removedMarkets)

            // 3. Expired preview is rejected cleanly with PreviewExpired; valid rename upgrade invokes api.upgrade("feishu-connector", preview).
            returnExpiredPreview = true
            coordinator.startPreview("official", "feishu-v2", upgradeOf = "feishu-connector", expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.previewing && state.value.extensionMarkets.activePreview != null }
            coordinator.confirmPreview(expectedHubGen = 1L)
            assertNull(state.value.extensionMarkets.activePreview)
            assertEquals(SpatialMarketNoticeKind.PreviewExpired, state.value.extensionMarkets.feedback?.noticeKind)
            assertTrue(upgradeCalls.isEmpty())

            returnExpiredPreview = false
            coordinator.startPreview("official", "feishu-v2", upgradeOf = "feishu-connector", expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.previewing && state.value.extensionMarkets.activePreview != null }
            coordinator.confirmPreview(expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.committingPreview && state.value.extensionMarkets.activePreview == null }
            assertEquals(listOf("feishu-connector"), upgradeCalls)
            assertEquals(SpatialMarketNoticeKind.Upgraded, state.value.extensionMarkets.feedback?.noticeKind)
            assertTrue(changedCount.get() >= 1)
            assertTrue(mutatedIds.isNotEmpty())

            // 4. Uninstall with 409 cascade escalation -> cleanup warnings notice, plus 409 partial_uninstall report.
            coordinator.openUninstallPrompt("feishu-connector", "Feishu Connector", isPack = true, expectedHubGen = 1L)
            coordinator.updateUninstallOptions(keepData = false, includeMembers = true, expectedHubGen = 1L)
            coordinator.confirmUninstall(cascade = false, expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.uninstalling && state.value.extensionMarkets.uninstallPrompt?.awaitingCascade == true }
            assertEquals("github-connector", state.value.extensionMarkets.uninstallPrompt!!.cascadeDependents.single().id)

            coordinator.confirmUninstall(cascade = true, expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.uninstalling && state.value.extensionMarkets.uninstallPrompt == null }
            assertEquals(listOf("feishu-connector", false, true, true), uninstallCalls.last())
            assertNotNull(state.value.extensionMarkets.removalWarnings)
            assertEquals("Remove lingering webhook in Feishu console.", state.value.extensionMarkets.removalWarnings!!.warnings.single())
            assertEquals(listOf("feishu-connector"), uninstalledIds)

            uninstallMode = "partial"
            val catalogBeforePartial = synchronized(catalogCalls) { catalogCalls.size }
            coordinator.openUninstallPrompt("pack-x", "Pack X", isPack = true, expectedHubGen = 1L)
            coordinator.confirmUninstall(cascade = false, expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.uninstalling && state.value.extensionMarkets.partialUninstall != null }
            awaitCondition { synchronized(catalogCalls) { catalogCalls.size } > catalogBeforePartial }
            val partial = state.value.extensionMarkets.partialUninstall!!
            assertEquals(listOf("member-a"), partial.removed)
            assertEquals("member-b", partial.failed.single().id)
            assertEquals(listOf("pack-x", "member-b"), partial.remaining)
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun liveCoordinatorHandlesSteppedExtensionOperationsConsentRetryAndCancel() {
        val lock = Any()
        val state = MutableStateFlow(
            SpatialUiState(
                hubFeatures = setOf("extension_operations"),
                hubParity = HubParitySnapshot(extensionsCanInstall = true, extensionsMarketsEnabled = true),
            ),
        )
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val fixedNow = Instant.parse("2026-12-20T10:00:00Z")
        val pollCount = AtomicInteger(0)
        val canceledOps = mutableListOf<String>()
        var failOnAgree = true

        val consentPreview = ExtensionPreview(
            previewId = "prev-stepped",
            manifest = PreviewManifest(id = "linear-sync", name = "Linear", version = "1.1.0"),
            permissionsDigest = "sha256:stepped",
            expiresAt = fixedNow.plusSeconds(300L).toString(),
            market = "official",
        )

        val fakeApi = FakeMarketApi(
            onStartFromMarket = { _, id ->
                ExtensionOperation(
                    id = "op-1",
                    kind = "install",
                    extension = id,
                    name = "Linear",
                    state = ExtensionOperation.Running,
                    steps = listOf(ExtensionOpStep(id = "download", state = "running", bytes = 50, total = 100)),
                )
            },
            onOperation = { id ->
                if (pollCount.incrementAndGet() == 1) {
                    ExtensionOperation(
                        id = id,
                        kind = "install",
                        extension = "linear-sync",
                        name = "Linear",
                        state = ExtensionOperation.NeedsConsent,
                        preview = consentPreview,
                    )
                } else {
                    ExtensionOperation(id = id, kind = "install", extension = "linear-sync", state = ExtensionOperation.Succeeded)
                }
            },
            onAgree = { _, _ ->
                if (failOnAgree) {
                    failOnAgree = false
                    ExtensionOperation(
                        id = "op-1",
                        kind = "install",
                        extension = "linear-sync",
                        name = "Linear",
                        state = ExtensionOperation.Failed,
                        retryable = true,
                        error = "temporary network error",
                    )
                } else {
                    ExtensionOperation(id = "op-1", kind = "install", extension = "linear-sync", state = ExtensionOperation.Succeeded)
                }
            },
            onRetryOperation = { id ->
                ExtensionOperation(id = id, kind = "install", extension = "linear-sync", state = ExtensionOperation.Succeeded)
            },
            onCancelOperation = { id -> synchronized(canceledOps) { canceledOps += id } },
        )

        val coordinator = SpatialExtensionMarketsCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeExtensionManagementLocked = { null },
            apiProvider = { fakeApi },
            nowProvider = { fixedNow },
            pollIntervalMs = 5L,
            searchDebounceMs = 0L,
        )

        try {
            // 1. Start stepped preview -> polls running -> stops at needs_consent with preview.
            coordinator.startPreview("official", "linear-sync", expectedHubGen = 1L)
            awaitCondition {
                !state.value.extensionMarkets.previewing &&
                    state.value.extensionMarkets.activeOperation?.state == ExtensionOperation.NeedsConsent &&
                    state.value.extensionMarkets.activePreview != null
            }

            // 2. Agree -> fails retryably -> retryActiveOperation succeeds!
            coordinator.confirmPreview(expectedHubGen = 1L)
            awaitCondition {
                !state.value.extensionMarkets.committingPreview &&
                    state.value.extensionMarkets.activeOperation?.state == ExtensionOperation.Failed
            }
            assertTrue(state.value.extensionMarkets.activeOperation!!.retryable)

            coordinator.retryActiveOperation(expectedHubGen = 1L)
            awaitCondition {
                !state.value.extensionMarkets.committingPreview &&
                    state.value.extensionMarkets.activeOperation == null &&
                    state.value.extensionMarkets.feedback?.noticeKind == SpatialMarketNoticeKind.Installed
            }

            // 3. Start another stepped op and cancel via cancelActiveOperation.
            pollCount.set(0)
            coordinator.startPreview("official", "linear-sync", expectedHubGen = 1L)
            awaitCondition { state.value.extensionMarkets.activeOperation?.state == ExtensionOperation.NeedsConsent }
            coordinator.cancelActiveOperation(expectedHubGen = 1L)
            assertNull(state.value.extensionMarkets.activeOperation)
            assertNull(state.value.extensionMarkets.activePreview)
            assertEquals(SpatialMarketNoticeKind.OperationCanceled, state.value.extensionMarkets.feedback?.noticeKind)
            awaitCondition { canceledOps.contains("op-1") }
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun demoModeSupportsFullMarketRegistryInstallUpgradeAndCascadeUninstall() {
        val lock = Any()
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(
                    extensions = SpatialParityCodecs.demoExtensions(),
                    extensionsCanInstall = true,
                    extensionsMarketsEnabled = true,
                ),
            ),
        )
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val demoJson = listOf(
            File("../core/demo/src/main/assets/demo/Demo.en.json"),
            File("android/core/demo/src/main/assets/demo/Demo.en.json"),
        ).first { it.isFile }.readText()
        val demoHub = DemoHub(demoJson, scope)
        val uninstalled = mutableListOf<String>()

        val coordinator = SpatialExtensionMarketsCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { demoHub },
            activeExtensionManagementLocked = { null },
            onExtensionUninstalled = { _, id -> uninstalled += id },
        )

        try {
            coordinator.selectTab(SpatialExtensionsTab.Market)
            val catalog = state.value.extensionMarkets.catalog
            assertNotNull(catalog)
            assertEquals(2, catalog!!.markets.size)
            assertEquals(5, catalog.extensions.size)

            // Add, set token, and remove custom market.
            coordinator.addMarket("github:demo-org/my-pack", "tok_demo")
            assertEquals(3, state.value.extensionMarkets.catalog!!.markets.size)
            val addedId = state.value.extensionMarkets.catalog!!.markets.last().id
            coordinator.setMarketToken(addedId, "")
            assertFalse(state.value.extensionMarkets.catalog!!.markets.first { it.id == addedId }.hasToken)
            coordinator.removeMarket(addedId)
            assertEquals(2, state.value.extensionMarkets.catalog!!.markets.size)

            // Preview + install linear-sync.
            coordinator.startPreview("official", "linear-sync")
            assertNotNull(state.value.extensionMarkets.activePreview)
            coordinator.confirmPreview()
            assertEquals(SpatialMarketNoticeKind.Installed, state.value.extensionMarkets.feedback?.noticeKind)
            assertTrue(state.value.hubParity.extensions.any { it.id == "linear-sync" })

            // Preview + upgrade feishu-connector (v2.1.0 -> v2.2.0 with addedPermissions).
            coordinator.startPreview("official", "feishu-connector", upgradeOf = "feishu-connector")
            val upPreview = state.value.extensionMarkets.activePreview
            assertNotNull(upPreview)
            assertTrue(SpatialExtensionMarketsModel.asksForMorePermissions(upPreview!!))
            coordinator.confirmPreview()
            assertEquals(SpatialMarketNoticeKind.Upgraded, state.value.extensionMarkets.feedback?.noticeKind)
            val upgraded = state.value.hubParity.extensions.first { it.id == "feishu-connector" }
            assertEquals("2.2.0", upgraded.version)
            assertNull(upgraded.upgrade)

            // Cascade uninstall feishu-connector while github-connector is enabled.
            coordinator.openUninstallPrompt("feishu-connector", "Feishu Connector", isPack = false)
            coordinator.confirmUninstall(cascade = false)
            assertTrue(state.value.extensionMarkets.uninstallPrompt!!.awaitingCascade)
            assertEquals("github-connector", state.value.extensionMarkets.uninstallPrompt!!.cascadeDependents.single().id)
            coordinator.confirmUninstall(cascade = true)
            assertNull(state.value.extensionMarkets.uninstallPrompt)
            assertFalse(state.value.hubParity.extensions.any { it.id == "feishu-connector" })
            assertEquals("disabled", state.value.hubParity.extensions.first { it.id == "github-connector" }.status)
            assertEquals(listOf("feishu-connector"), uninstalled)
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun wave34StringsMaintainStrictTrilingualParityAndServerBranding() {
        val resRoot = listOf(
            File("src/main/res"),
            File("android/spacepro/src/main/res"),
        ).first { it.isDirectory }
        val en = File(resRoot, "values/strings.xml").readText()
        val zh = File(resRoot, "values-zh/strings.xml").readText()
        val ja = File(resRoot, "values-ja/strings.xml").readText()

        val keyRegex = Regex("""name="(spacepro_mkt_[a-z0-9_]+)"""")
        val enKeys = keyRegex.findAll(en).map { it.groupValues[1] }.toSet()
        val zhKeys = keyRegex.findAll(zh).map { it.groupValues[1] }.toSet()
        val jaKeys = keyRegex.findAll(ja).map { it.groupValues[1] }.toSet()
        assertTrue("Expected Wave 34 market strings to be defined", enKeys.size >= 80)
        assertEquals("zh must match en Wave 34 keys exactly", enKeys, zhKeys)
        assertEquals("ja must match en Wave 34 keys exactly", enKeys, jaKeys)

        // Strict Persona server branding parity across all 3 locales.
        assertTrue(en.contains("Extension installed on the Persona server."))
        assertTrue(zh.contains("扩展已安装到 Persona 服务器。"))
        assertTrue(ja.contains("Persona サーバーに拡張機能をインストールしました。"))
    }

    @Test
    fun wave34AuditHardeningCoversPackProbeConsentReadErrorAndPollBudgetExhaustion() {
        val lock = Any()
        val state = MutableStateFlow(
            SpatialUiState(
                hubFeatures = setOf("extension_operations"),
                hubParity = HubParitySnapshot(extensionsCanInstall = true, extensionsMarketsEnabled = true),
            ),
        )
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val fixedNow = Instant.parse("2026-12-20T10:00:00Z")
        val uninstallCalls = mutableListOf<List<Any>>()
        val syncInstallCalls = AtomicInteger(0)
        var failDetailProbe = false
        var failConsentRead = true

        val consentPreview = ExtensionPreview(
            previewId = "prev-budget",
            manifest = PreviewManifest(id = "linear-sync", name = "Linear", version = "1.1.0"),
            permissionsDigest = "sha256:budget",
            expiresAt = fixedNow.plusSeconds(300L).toString(),
            market = "official",
        )

        val fakeApi = FakeMarketApi(
            onExtension = { id ->
                if (failDetailProbe) throw IllegalStateException("detail fetch failed")
                SpatialExtensionsModel.demoDetail(id).copy(
                    extensionPack = listOf(ExtensionPackMember(id = "member-a", version = "1.0.0")),
                )
            },
            onUninstall = { id, keepData, cascade, members ->
                synchronized(uninstallCalls) { uninstallCalls += listOf(id, keepData, cascade, members) }
                ExtensionRemoval()
            },
            onInstall = { _ ->
                syncInstallCalls.incrementAndGet()
                SpatialExtensionsModel.demoDetail("linear-sync")
            },
            onStartFromMarket = { _, id ->
                if (failConsentRead) {
                    ExtensionOperation(id = "op-noprev", kind = "install", extension = id, state = ExtensionOperation.NeedsConsent, preview = null)
                } else {
                    ExtensionOperation(id = "op-budget", kind = "install", extension = id, state = ExtensionOperation.NeedsConsent, preview = consentPreview)
                }
            },
            onOperation = { id ->
                if (id == "op-noprev") {
                    throw IllegalStateException("Bearer secret-op-token failed reading preview")
                }
                ExtensionOperation(id = id, kind = "install", extension = "linear-sync", state = ExtensionOperation.Running)
            },
            onAgree = { _, _ ->
                ExtensionOperation(id = "op-budget", kind = "install", extension = "linear-sync", state = ExtensionOperation.Running)
            },
        )

        val coordinator = SpatialExtensionMarketsCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeExtensionManagementLocked = { null },
            apiProvider = { fakeApi },
            nowProvider = { fixedNow },
            pollIntervalMs = 2L,
            searchDebounceMs = 0L,
            maxOpPolls = 2,
        )

        try {
            // 1. P2-1: Market-tab uninstall (isPack = null) probes api.extension(id), detects pack members, and passes members=true!
            coordinator.openUninstallPrompt("feishu-connector", "Feishu Pack", isPack = null, expectedHubGen = 1L)
            awaitCondition { state.value.extensionMarkets.uninstallPrompt?.resolvingPack == false }
            assertTrue(state.value.extensionMarkets.uninstallPrompt!!.isPack)
            coordinator.updateUninstallOptions(keepData = true, includeMembers = true, expectedHubGen = 1L)
            coordinator.confirmUninstall(cascade = false, expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.uninstalling && state.value.extensionMarkets.uninstallPrompt == null }
            assertEquals(listOf("feishu-connector", true, false, true), uninstallCalls.last())

            // Probe error gracefully clears resolvingPack without blocking uninstall.
            failDetailProbe = true
            coordinator.openUninstallPrompt("feishu-connector", "Feishu", isPack = null, expectedHubGen = 1L)
            awaitCondition { state.value.extensionMarkets.uninstallPrompt?.resolvingPack == false }
            assertFalse(state.value.extensionMarkets.uninstallPrompt!!.isPack)
            coordinator.dismissUninstallPrompt(expectedHubGen = 1L)

            // 2. P2-2: Fetch failure when re-reading previewless needs_consent op surfaces redacted error feedback.
            failConsentRead = true
            coordinator.startPreview("official", "linear-sync", expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.previewing && state.value.extensionMarkets.feedback?.isError == true }
            assertNull(state.value.extensionMarkets.activePreview)
            assertFalse(state.value.extensionMarkets.feedback!!.detail.orEmpty().contains("secret-op-token"))
            coordinator.cancelActiveOperation(expectedHubGen = 1L)

            // 3. P2-3: Poll-budget exhaustion clears activePreview so confirmPreview can NEVER issue a duplicate sync install!
            failConsentRead = false
            coordinator.startPreview("official", "linear-sync", expectedHubGen = 1L)
            awaitCondition { !state.value.extensionMarkets.previewing && state.value.extensionMarkets.activePreview != null }
            coordinator.confirmPreview(expectedHubGen = 1L)
            awaitCondition {
                !state.value.extensionMarkets.committingPreview &&
                    state.value.extensionMarkets.activeOperation?.state == ExtensionOperation.Running
            }
            assertNull("Poll-budget exhaustion must clear stale activePreview", state.value.extensionMarkets.activePreview)
            coordinator.confirmPreview(expectedHubGen = 1L)
            assertEquals("confirmPreview must never fall back to sync install while stepped op is active", 0, syncInstallCalls.get())
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }
}
