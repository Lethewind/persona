package persona.spacepro.state

import java.time.Instant
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.api.CatalogExtension
import persona.core.contracts.api.ExtensionCatalog
import persona.core.contracts.api.ExtensionDependency
import persona.core.contracts.api.ExtensionDependent
import persona.core.contracts.api.ExtensionHasDependents
import persona.core.contracts.api.ExtensionManagement
import persona.core.contracts.api.ExtensionMarket
import persona.core.contracts.api.ExtensionOperation
import persona.core.contracts.api.ExtensionPartialUninstall
import persona.core.contracts.api.ExtensionPermission
import persona.core.contracts.api.ExtensionPreview
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.MarketSignature
import persona.core.contracts.api.PreviewManifest
import persona.core.demo.DemoHub
import persona.core.domain.ShareRedact
import persona.core.hub.HubFailure
import persona.core.hub.OkHttpHubConnection

/**
 * Pure Kotlin helpers and Demo parity fixtures for Wave 34 Native Extension Markets,
 * Catalog Discovery, Consent Install/Upgrade, Stepped Operations, and Safe Uninstall.
 */
object SpatialExtensionMarketsModel {
    enum class CatalogStanding { Available, Installed, Upgradable, InstalledElsewhere, Unavailable }

    enum class CatalogAction { Install, Upgrade, Uninstall }

    private val ISO_DATE_TIME = Regex("""^(\d{4}-\d{2}-\d{2})T(\d{2}:\d{2})""")

    fun standing(ext: CatalogExtension): CatalogStanding = when {
        ext.upgradable && ext.problem.isNullOrBlank() -> CatalogStanding.Upgradable
        !ext.installed.isNullOrBlank() && (ext.fromThisMarket || ext.installedSource == "installed") -> CatalogStanding.Installed
        !ext.installed.isNullOrBlank() -> CatalogStanding.InstalledElsewhere
        !ext.problem.isNullOrBlank() -> CatalogStanding.Unavailable
        else -> CatalogStanding.Available
    }

    fun actions(ext: CatalogExtension, canInstall: Boolean): List<CatalogAction> {
        if (!canInstall) return emptyList()
        return buildList {
            val usable = ext.problem.isNullOrBlank()
            if (usable && ext.installed.isNullOrBlank()) add(CatalogAction.Install)
            if (usable && ext.upgradable) add(CatalogAction.Upgrade)
            if (!ext.installed.isNullOrBlank() && ext.fromThisMarket) add(CatalogAction.Uninstall)
        }
    }

    /** Authoritative installed extension ID for upgrade/uninstall actions (accounts for declared renames via `rename_from`). */
    fun installedExtensionId(ext: CatalogExtension): String =
        ext.renameFrom?.trim()?.takeIf(String::isNotEmpty) ?: ext.id

    fun asksForMorePermissions(preview: ExtensionPreview): Boolean =
        preview.upgrade && (preview.morePermissions || !preview.addedPermissions.isNullOrEmpty())

    fun canConfirmPreview(preview: ExtensionPreview, now: Instant = Instant.now()): Boolean =
        preview.canConfirm(now)

    fun isPreviewExpired(preview: ExtensionPreview, now: Instant = Instant.now()): Boolean =
        preview.expired(now)

    fun isGitHubMarket(spec: String): Boolean =
        spec.trim().startsWith("github:", ignoreCase = true)

    fun formatFetchedAt(iso: String?): String? =
        iso?.let { ISO_DATE_TIME.find(it) }?.let { "${it.groupValues[1]} ${it.groupValues[2]}" }

    fun redactError(err: Throwable, languageTag: String): String {
        val raw = SpatialErrorFormatting.formatUserFacingError(err, languageTag)
        val redacted = ShareRedact.stripHubCredentialsInText(raw).trim()
        return SpatialKnowledgeWriteModel.truncateSurrogateSafe(redacted, 320)
    }

    /** Representative Demo markets covering signed official and unsigned GitHub community indexes. */
    fun demoMarkets(): List<ExtensionMarket> = listOf(
        ExtensionMarket(
            id = "official",
            spec = "official",
            name = "Official Extensions",
            description = "Curated Persona server connectors, knowledge bridges, and spatial tools.",
            hasToken = false,
            extensions = 4,
            fetchedAt = "2026-12-20T09:00:00Z",
            signature = MarketSignature(state = "signed", keyId = "persona-official-2026"),
            official = true,
        ),
        ExtensionMarket(
            id = "community",
            spec = "github:persona-community/spatial-extensions",
            name = "Community Spatial Pack",
            description = "Community-maintained workflow bridges and workspace utilities.",
            hasToken = false,
            extensions = 1,
            fetchedAt = "2026-12-20T08:40:00Z",
            signature = MarketSignature(state = "unsigned"),
            official = false,
        ),
    )

    /** Representative Demo catalog items covering Available, Upgradable, Installed, Bundled, and Unavailable standings. */
    fun demoCatalogExtensions(installedById: Map<String, HubExtension>): List<CatalogExtension> {
        val feishuInstalled = installedById["feishu-connector"]
        val githubInstalled = installedById["github-connector"]
        val linearInstalled = installedById["linear-sync"]
        val notionInstalled = installedById["notion-bridge"]
        return listOf(
            CatalogExtension(
                market = "official",
                marketName = "Official Extensions",
                id = "feishu-connector",
                name = feishuInstalled?.name?.ifBlank { null } ?: "Feishu Connector",
                version = "2.2.0",
                description = "Bridges team inbox messages, calendar summaries, and review threads.",
                publisher = "Persona Official",
                tags = listOf("connectors", "inbox", "calendar"),
                permissions = listOf(
                    ExtensionPermission("inbox.write", "Deliver inbox items", "Publishes incoming messages into your Persona Inbox."),
                    ExtensionPermission("calendar.read", "Read calendar events", "Reads upcoming meetings for daily spatial summaries."),
                ),
                installed = feishuInstalled?.version,
                installedSource = feishuInstalled?.source,
                fromThisMarket = feishuInstalled != null,
                upgradable = feishuInstalled != null && feishuInstalled.version != "2.2.0",
            ),
            CatalogExtension(
                market = "official",
                marketName = "Official Extensions",
                id = "linear-sync",
                name = "Linear Issue Bridge",
                version = "1.1.0",
                description = "Syncs assigned Linear cycles and issue updates directly into Persona To-dos.",
                publisher = "Persona Official",
                tags = listOf("todos", "issues"),
                permissions = listOf(
                    ExtensionPermission("todos.write", "Create & update tasks", "Turns assigned Linear issues into actionable To-dos."),
                    ExtensionPermission("network.egress", "Outbound HTTPS", "Connects to api.linear.app."),
                ),
                installed = linearInstalled?.version,
                installedSource = linearInstalled?.source,
                fromThisMarket = linearInstalled != null,
                upgradable = false,
            ),
            CatalogExtension(
                market = "official",
                marketName = "Official Extensions",
                id = "github-connector",
                name = githubInstalled?.name?.ifBlank { null } ?: "GitHub Review Sync",
                version = "1.2.0",
                description = "Monitors pull requests, CI checks, and review threads across your repositories.",
                publisher = "Persona Official",
                tags = listOf("connectors", "git"),
                permissions = listOf(
                    ExtensionPermission("github.read", "Read pull requests & checks", "Tracks CI status and review comments."),
                ),
                installed = githubInstalled?.version,
                installedSource = githubInstalled?.source,
                fromThisMarket = githubInstalled != null,
                upgradable = false,
            ),
            CatalogExtension(
                market = "community",
                marketName = "Community Spatial Pack",
                id = "notion-bridge",
                name = "Notion Workspace Bridge",
                version = "0.9.0",
                description = "Indexes selected Notion databases into the Persona Knowledge workbench.",
                publisher = "Community",
                tags = listOf("knowledge", "docs"),
                permissions = listOf(
                    ExtensionPermission("kb.write", "Write knowledge docs", "Creates and updates Docs entries from Notion pages."),
                ),
                installed = notionInstalled?.version,
                installedSource = notionInstalled?.source,
                fromThisMarket = notionInstalled != null,
                upgradable = false,
            ),
            CatalogExtension(
                market = "official",
                marketName = "Official Extensions",
                id = "windows-gpu-bridge",
                name = "Windows GPU Telemetry",
                version = "0.5.0",
                description = "Streams DirectX and NVIDIA telemetry counters from Windows workstations.",
                publisher = "Persona Official",
                tags = listOf("telemetry", "windows"),
                problem = "No package available for this Persona server platform (linux-arm64).",
            ),
        )
    }

    fun demoPreview(ext: CatalogExtension, upgradeOf: String?, now: Instant): ExtensionPreview {
        val isUpgrade = upgradeOf != null || ext.upgradable
        val added = if (isUpgrade && ext.id == "feishu-connector") {
            listOf(
                ExtensionPermission(
                    key = "calendar.read",
                    title = "Read calendar events",
                    detail = "Added in v2.2.0 for daily spatial meeting briefings.",
                ),
            )
        } else {
            null
        }
        val bundle = if (ext.id == "notion-bridge") {
            listOf(
                ExtensionPreview(
                    previewId = "demo-prev-dep-markdown-utils",
                    manifest = PreviewManifest(id = "markdown-utils", name = "Markdown Parser Utils", version = "1.0.2"),
                    permissionsDigest = "sha256:demo-dep-digest",
                    expiresAt = now.plusSeconds(600L).toString(),
                ),
            )
        } else {
            emptyList()
        }
        val depends = if (ext.id == "notion-bridge") {
            listOf(ExtensionDependency(id = "markdown-utils", name = "Markdown Parser Utils", version = "1.0.2", state = "missing"))
        } else {
            emptyList()
        }
        return ExtensionPreview(
            previewId = "demo-prev-${ext.id}-${ext.version}",
            manifest = PreviewManifest(
                id = ext.id,
                name = ext.name,
                version = ext.version,
                description = ext.description,
                publisher = ext.publisher,
            ),
            permissions = ext.permissions,
            permissionsDigest = "sha256:demo-${ext.id}-${ext.version}",
            expiresAt = now.plusSeconds(600L).toString(),
            upgrade = isUpgrade,
            from = ext.installed,
            morePermissions = !added.isNullOrEmpty(),
            addedPermissions = added,
            market = ext.market,
            depends = depends,
            bundle = bundle,
        )
    }
}

/**
 * Coordinates Wave 34 Native Extension Markets, Catalog Discovery, Permission-Consent Install/Upgrade,
 * Stepped Operation Polling/Retry/Cancel, and Safe Market Uninstall with strict `hubGen`/connection/seq
 * fencing, `finally` lock releases, and stateful Demo mode parity.
 */
internal class SpatialExtensionMarketsCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val activeExtensionManagementLocked: () -> ExtensionManagement?,
    private val onExtensionsChanged: (Long) -> Unit = {},
    private val onExtensionMutated: (Long, String) -> Unit = { _, _ -> },
    private val onExtensionUninstalled: (Long, String) -> Unit = { _, _ -> },
    private val apiProvider: ((Long) -> ExtensionManagement?)? = null,
    private val nowProvider: () -> Instant = Instant::now,
    private val pollIntervalMs: Long = 500L,
    private val searchDebounceMs: Long = 220L,
    private val maxOpPolls: Int = MAX_OP_POLLS,
) {
    private var catalogJob: Job? = null
    private var catalogSeq: Long = 0L
    private var marketActionJob: Job? = null
    private var marketActionSeq: Long = 0L
    private var previewOpJob: Job? = null
    private var previewOpSeq: Long = 0L
    private var uninstallJob: Job? = null
    private var uninstallSeq: Long = 0L
    private var uninstallPackProbeJob: Job? = null
    private var uninstallPackProbeSeq: Long = 0L

    // Stateful in-memory Demo overlays.
    private val demoMarkets = mutableListOf<ExtensionMarket>()
    private var demoMarketSeq: Int = 1

    /** Cancels all in-flight market/catalog/install/uninstall jobs and clears Demo overlays on hub teardown. */
    fun clearLocked() {
        catalogJob?.cancel(); catalogJob = null; catalogSeq++
        marketActionJob?.cancel(); marketActionJob = null; marketActionSeq++
        previewOpJob?.cancel(); previewOpJob = null; previewOpSeq++
        uninstallJob?.cancel(); uninstallJob = null; uninstallSeq++
        uninstallPackProbeJob?.cancel(); uninstallPackProbeJob = null; uninstallPackProbeSeq++
        demoMarkets.clear()
        demoMarketSeq = 1
    }

    private fun activeApiLocked(hubGen: Long): ExtensionManagement? {
        apiProvider?.let { return it(hubGen) }
        return activeExtensionManagementLocked()
    }

    private fun isDemoLocked(): Boolean =
        activeDemoHubLocked() != null && activeLiveConnectionLocked() == null && apiProvider == null

    private fun isBusyWithInstallOrUninstallLocked(): Boolean {
        val m = state.value.extensionMarkets
        return m.previewing || m.committingPreview || m.uninstalling || m.activeOperation?.active == true
    }

    // ---- Tab, Registry & Feedback Controls ----

    fun selectTab(tab: SpatialExtensionsTab, expectedHubGen: Long? = null) {
        val shouldLoadCatalog: Boolean
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            shouldLoadCatalog = tab == SpatialExtensionsTab.Market && state.value.extensionMarkets.catalog == null
            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(activeTab = tab)) }
        }
        if (shouldLoadCatalog) {
            refreshCatalog(forceRefresh = false, expectedHubGen = expectedHubGen)
        }
    }

    fun setMarketsRegistryOpen(open: Boolean, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(marketsRegistryOpen = open)) }
        }
    }

    fun dismissFeedback(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(feedback = null)) }
        }
    }

    fun dismissPartialUninstall(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(partialUninstall = null)) }
        }
    }

    fun dismissRemovalWarnings(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(removalWarnings = null)) }
        }
    }

    // ---- Catalog Search, Filtering & Refresh ----

    fun updateCatalogQuery(query: String, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(searchQuery = query)) }
        }
        refreshCatalog(forceRefresh = false, debounce = true, expectedHubGen = expectedHubGen)
    }

    fun selectCatalogMarket(marketId: String?, expectedHubGen: Long? = null) {
        val normalized = marketId?.trim()?.takeIf(String::isNotEmpty)
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(selectedMarketId = normalized)) }
        }
        refreshCatalog(forceRefresh = false, debounce = false, expectedHubGen = expectedHubGen)
    }

    fun refreshCatalog(
        forceRefresh: Boolean = false,
        debounce: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val hubGen: Long
        val seq: Long
        val query: String
        val marketId: String?
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            query = state.value.extensionMarkets.searchQuery.trim()
            marketId = state.value.extensionMarkets.selectedMarketId
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            catalogJob?.cancel()
            seq = ++catalogSeq
            state.update {
                it.copy(
                    extensionMarkets = it.extensionMarkets.copy(
                        catalogLoading = true,
                        catalogError = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || catalogSeq != seq) return
                val catalog = buildDemoCatalogLocked(query, marketId)
                val keepMarket = marketId?.takeIf { id -> catalog.markets.any { it.id == id } }
                state.update {
                    it.copy(
                        extensionMarkets = it.extensionMarkets.copy(
                            catalog = catalog,
                            selectedMarketId = keepMarket,
                            catalogLoading = false,
                            catalogError = null,
                        ),
                    )
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && catalogSeq == seq) {
                    state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(catalogLoading = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                if (debounce && searchDebounceMs > 0L) {
                    delay(searchDebounceMs)
                }
                val result = runCatching { api.catalog(query = query, market = marketId, refresh = forceRefresh) }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || catalogSeq != seq) return@launch
                    catalogJob = null
                    result.onSuccess { catalog ->
                        state.update { current ->
                            val keepMarket = current.extensionMarkets.selectedMarketId?.takeIf { id ->
                                catalog.markets.any { it.id == id }
                            }
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    catalog = catalog,
                                    selectedMarketId = keepMarket,
                                    catalogLoading = false,
                                    catalogError = null,
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    catalogLoading = false,
                                    catalogError = SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && catalogSeq == seq) {
                        catalogJob = null
                        if (state.value.extensionMarkets.catalogLoading) {
                            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(catalogLoading = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && catalogSeq == seq) {
                if (job.isActive) catalogJob = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Market Registry Mutations (Add, Refresh, Set/Clear Write-Only Token, Remove) ----

    fun addMarket(spec: String, token: String? = null, expectedHubGen: Long? = null) {
        val cleanSpec = spec.trim()
        val cleanToken = token?.trim()?.takeIf(String::isNotEmpty)
        if (cleanSpec.isEmpty()) return
        runMarketMutation(
            expectedHubGen = expectedHubGen,
            demoAction = {
                val markets = ensureDemoMarketsLocked()
                val newId = "custom-${demoMarketSeq++}"
                val name = cleanSpec.substringAfterLast('/').ifBlank { cleanSpec }
                markets += ExtensionMarket(
                    id = newId,
                    spec = cleanSpec,
                    name = name,
                    hasToken = cleanToken != null,
                    extensions = 0,
                    fetchedAt = nowProvider().toString(),
                    signature = MarketSignature(state = "unsigned"),
                    official = false,
                )
            },
            liveAction = { api -> api.addMarket(cleanSpec, cleanToken) },
            notice = SpatialMarketNoticeKind.MarketAdded,
            bumpAddEpoch = true,
        )
    }

    fun refreshMarket(marketId: String, expectedHubGen: Long? = null) {
        val cleanId = marketId.trim()
        if (cleanId.isEmpty()) return
        runMarketMutation(
            expectedHubGen = expectedHubGen,
            demoAction = {
                val markets = ensureDemoMarketsLocked()
                val idx = markets.indexOfFirst { it.id == cleanId }
                if (idx >= 0) {
                    markets[idx] = markets[idx].copy(fetchedAt = nowProvider().toString(), error = null)
                }
            },
            liveAction = { api -> api.refreshMarket(cleanId) },
            notice = SpatialMarketNoticeKind.MarketRefreshed,
        )
    }

    fun setMarketToken(marketId: String, token: String, expectedHubGen: Long? = null) {
        val cleanId = marketId.trim()
        val cleanToken = token.trim()
        if (cleanId.isEmpty()) return
        val notice = if (cleanToken.isEmpty()) {
            SpatialMarketNoticeKind.MarketTokenCleared
        } else {
            SpatialMarketNoticeKind.MarketTokenSaved
        }
        runMarketMutation(
            expectedHubGen = expectedHubGen,
            demoAction = {
                val markets = ensureDemoMarketsLocked()
                val idx = markets.indexOfFirst { it.id == cleanId }
                if (idx >= 0) {
                    markets[idx] = markets[idx].copy(hasToken = cleanToken.isNotEmpty(), error = null)
                }
            },
            liveAction = { api -> api.setMarketToken(cleanId, cleanToken) },
            notice = notice,
            bumpTokenEpoch = true,
        )
    }

    fun removeMarket(marketId: String, expectedHubGen: Long? = null) {
        val cleanId = marketId.trim()
        if (cleanId.isEmpty()) return
        runMarketMutation(
            expectedHubGen = expectedHubGen,
            demoAction = {
                val markets = ensureDemoMarketsLocked()
                markets.removeAll { it.id == cleanId && !it.official }
            },
            liveAction = { api -> api.removeMarket(cleanId) },
            notice = SpatialMarketNoticeKind.MarketRemoved,
        )
    }

    private fun runMarketMutation(
        expectedHubGen: Long?,
        demoAction: () -> Unit,
        liveAction: suspend (ExtensionManagement) -> Unit,
        notice: SpatialMarketNoticeKind,
        bumpAddEpoch: Boolean = false,
        bumpTokenEpoch: Boolean = false,
    ) {
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.extensionMarkets.marketActionBusy || marketActionJob?.isActive == true) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            marketActionJob?.cancel()
            seq = ++marketActionSeq
            state.update {
                it.copy(extensionMarkets = it.extensionMarkets.copy(marketActionBusy = true, feedback = null))
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || marketActionSeq != seq) return
                demoAction()
                val query = state.value.extensionMarkets.searchQuery.trim()
                val marketId = state.value.extensionMarkets.selectedMarketId
                val catalog = buildDemoCatalogLocked(query, marketId)
                val keepMarket = marketId?.takeIf { id -> catalog.markets.any { it.id == id } }
                state.update { current ->
                    current.copy(
                        extensionMarkets = current.extensionMarkets.copy(
                            catalog = catalog,
                            selectedMarketId = keepMarket,
                            marketActionBusy = false,
                            marketAddEpoch = if (bumpAddEpoch) current.extensionMarkets.marketAddEpoch + 1L else current.extensionMarkets.marketAddEpoch,
                            marketTokenEpoch = if (bumpTokenEpoch) current.extensionMarkets.marketTokenEpoch + 1L else current.extensionMarkets.marketTokenEpoch,
                            feedback = SpatialMarketFeedback(noticeKind = notice),
                        ),
                    )
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && marketActionSeq == seq) {
                    state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(marketActionBusy = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            var succeeded = false
            try {
                val result = runCatching { liveAction(api) }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || marketActionSeq != seq) {
                        return@launch
                    }
                    marketActionJob = null
                    result.onSuccess {
                        succeeded = true
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    marketActionBusy = false,
                                    marketAddEpoch = if (bumpAddEpoch) current.extensionMarkets.marketAddEpoch + 1L else current.extensionMarkets.marketAddEpoch,
                                    marketTokenEpoch = if (bumpTokenEpoch) current.extensionMarkets.marketTokenEpoch + 1L else current.extensionMarkets.marketTokenEpoch,
                                    feedback = SpatialMarketFeedback(noticeKind = notice),
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    marketActionBusy = false,
                                    feedback = SpatialMarketFeedback(
                                        noticeKind = if (unsupported) SpatialMarketNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
                if (succeeded) {
                    refreshCatalog(forceRefresh = false, debounce = false, expectedHubGen = hubGen)
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && marketActionSeq == seq) {
                        marketActionJob = null
                        if (state.value.extensionMarkets.marketActionBusy) {
                            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(marketActionBusy = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && marketActionSeq == seq) {
                if (job.isActive) marketActionJob = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Permission-Consent Preview, Install & Upgrade (Sync & Stepped Operations) ----

    fun startPreview(
        market: String,
        extensionId: String,
        upgradeOf: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanMarket = market.trim()
        val cleanId = extensionId.trim()
        val cleanUpgradeOf = upgradeOf?.trim()?.takeIf(String::isNotEmpty)
        if (cleanMarket.isEmpty() || cleanId.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val useStepped: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isBusyWithInstallOrUninstallLocked()) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            useStepped = !isDemo && "extension_operations" in state.value.hubFeatures
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            previewOpJob?.cancel()
            seq = ++previewOpSeq
            state.update {
                it.copy(
                    extensionMarkets = it.extensionMarkets.copy(
                        previewTargetMarket = cleanMarket,
                        previewTargetId = cleanId,
                        previewUpgradeOf = cleanUpgradeOf,
                        previewing = true,
                        activePreview = null,
                        activeOperation = null,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || previewOpSeq != seq) return
                val installedById = state.value.hubParity.extensions.associateBy { it.id }
                val catalogItem = SpatialExtensionMarketsModel.demoCatalogExtensions(installedById)
                    .firstOrNull { it.id == cleanId && it.market == cleanMarket }
                    ?: CatalogExtension(market = cleanMarket, id = cleanId, name = cleanId, version = "1.0.0")
                val preview = SpatialExtensionMarketsModel.demoPreview(catalogItem, cleanUpgradeOf, nowProvider())
                state.update {
                    it.copy(
                        extensionMarkets = it.extensionMarkets.copy(
                            previewing = false,
                            activePreview = preview,
                        ),
                    )
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && previewOpSeq == seq) {
                    state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(previewing = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                if (useStepped) {
                    val startRes = runCatching { api.startFromMarket(cleanMarket, cleanId) }
                    val err = startRes.exceptionOrNull()
                    if (err is CancellationException) throw err
                    val started = startRes.getOrElse { failure ->
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                                previewOpJob = null
                                state.update { current ->
                                    current.copy(
                                        extensionMarkets = current.extensionMarkets.copy(
                                            previewing = false,
                                            feedback = SpatialMarketFeedback(
                                                detail = SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                        }
                        return@launch
                    }
                    pollOperationUntilStop(api, started, hubGen, connection, seq, isUpgrade = cleanUpgradeOf != null)
                } else {
                    val result = runCatching { api.previewFromMarket(cleanMarket, cleanId) }
                    val err = result.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) {
                            return@launch
                        }
                        previewOpJob = null
                        result.onSuccess { preview ->
                            state.update {
                                it.copy(
                                    extensionMarkets = it.extensionMarkets.copy(
                                        previewing = false,
                                        activePreview = preview,
                                    ),
                                )
                            }
                        }.onFailure { failure ->
                            state.update { current ->
                                current.copy(
                                    extensionMarkets = current.extensionMarkets.copy(
                                        previewing = false,
                                        feedback = SpatialMarketFeedback(
                                            detail = SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                            isError = true,
                                        ),
                                    ),
                                )
                            }
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                        previewOpJob = null
                        if (state.value.extensionMarkets.previewing) {
                            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(previewing = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                if (job.isActive) previewOpJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun confirmPreview(expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val preview: ExtensionPreview
        val upgradeOf: String?
        val existingOp: ExtensionOperation?
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val m = state.value.extensionMarkets
            if (m.committingPreview || m.previewing || m.uninstalling) return
            if (m.activeOperation != null && m.activeOperation.state != ExtensionOperation.NeedsConsent) return
            val active = m.activePreview ?: return
            if (!SpatialExtensionMarketsModel.canConfirmPreview(active, nowProvider())) {
                val expired = SpatialExtensionMarketsModel.isPreviewExpired(active, nowProvider())
                if (expired) {
                    state.update {
                        it.copy(
                            extensionMarkets = it.extensionMarkets.copy(
                                activePreview = null,
                                feedback = SpatialMarketFeedback(
                                    noticeKind = SpatialMarketNoticeKind.PreviewExpired,
                                    isError = true,
                                ),
                            ),
                        )
                    }
                }
                return
            }
            preview = active
            upgradeOf = m.previewUpgradeOf ?: if (active.upgrade) active.manifest?.id?.takeIf(String::isNotBlank) else null
            existingOp = m.activeOperation
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            previewOpJob?.cancel()
            seq = ++previewOpSeq
            state.update {
                it.copy(
                    extensionMarkets = it.extensionMarkets.copy(
                        committingPreview = true,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            var demoMutatedId: String? = null
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || previewOpSeq != seq) return
                demoMutatedId = applyDemoInstallOrUpgradeLocked(preview, upgradeOf)
            }
            demoMutatedId?.let { onExtensionMutated(hubGen, it) }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && previewOpSeq == seq) {
                    state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(committingPreview = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                if (existingOp != null && existingOp.state == ExtensionOperation.NeedsConsent) {
                    val agreeRes = runCatching { api.agree(preview, upgradeOf) }
                    val err = agreeRes.exceptionOrNull()
                    if (err is CancellationException) throw err
                    val resumed = agreeRes.getOrElse { failure ->
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                                previewOpJob = null
                                state.update { current ->
                                    current.copy(
                                        extensionMarkets = current.extensionMarkets.copy(
                                            committingPreview = false,
                                            feedback = SpatialMarketFeedback(
                                                detail = SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                        }
                        return@launch
                    }
                    pollOperationUntilStop(api, resumed, hubGen, connection, seq, isUpgrade = upgradeOf != null || preview.upgrade)
                } else {
                    val result = runCatching {
                        if (upgradeOf != null) api.upgrade(upgradeOf, preview)
                        else api.install(preview)
                    }
                    val err = result.exceptionOrNull()
                    if (err is CancellationException) throw err
                    var succeeded = false
                    var mutatedId: String? = null
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) {
                            return@launch
                        }
                        previewOpJob = null
                        result.onSuccess { detail ->
                            succeeded = true
                            mutatedId = detail.extension.id.ifBlank { upgradeOf ?: preview.manifest?.id.orEmpty() }
                            val notice = if (upgradeOf != null || preview.upgrade) {
                                SpatialMarketNoticeKind.Upgraded
                            } else {
                                SpatialMarketNoticeKind.Installed
                            }
                            state.update { current ->
                                current.copy(
                                    hubParity = upsertExtensionInParity(current.hubParity, detail.extension),
                                    extensionMarkets = current.extensionMarkets.copy(
                                        committingPreview = false,
                                        activePreview = null,
                                        activeOperation = null,
                                        previewTargetMarket = null,
                                        previewTargetId = null,
                                        previewUpgradeOf = null,
                                        feedback = SpatialMarketFeedback(noticeKind = notice),
                                    ),
                                )
                            }
                        }.onFailure { failure ->
                            state.update { current ->
                                current.copy(
                                    extensionMarkets = current.extensionMarkets.copy(
                                        committingPreview = false,
                                        feedback = SpatialMarketFeedback(
                                            detail = SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                            isError = true,
                                        ),
                                    ),
                                )
                            }
                        }
                    }
                    if (succeeded) {
                        mutatedId?.takeIf(String::isNotBlank)?.let { onExtensionMutated(hubGen, it) }
                        onExtensionsChanged(hubGen)
                        refreshCatalog(forceRefresh = false, debounce = false, expectedHubGen = hubGen)
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                        previewOpJob = null
                        if (state.value.extensionMarkets.committingPreview) {
                            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(committingPreview = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                if (job.isActive) previewOpJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun dismissPreview(expectedHubGen: Long? = null) {
        val opToCancel: ExtensionOperation?
        val hubGen: Long
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.extensionMarkets.committingPreview) return
            opToCancel = state.value.extensionMarkets.activeOperation?.takeIf { it.active }
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemoLocked()) null else activeApiLocked(hubGen)
            previewOpJob?.cancel(); previewOpJob = null; previewOpSeq++
            state.update {
                it.copy(
                    extensionMarkets = it.extensionMarkets.copy(
                        previewing = false,
                        activePreview = null,
                        activeOperation = null,
                        previewTargetMarket = null,
                        previewTargetId = null,
                        previewUpgradeOf = null,
                    ),
                )
            }
        }
        if (opToCancel != null && api != null) {
            scope.launch(Dispatchers.IO) {
                try {
                    api.cancelOperation(opToCancel.id)
                } catch (e: CancellationException) {
                    throw e
                } catch (_: Throwable) {
                    // Best-effort remote cancellation after local dismissal.
                }
            }
        }
    }

    fun retryActiveOperation(expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val op: ExtensionOperation
        val connection: OkHttpHubConnection?
        val scope: CoroutineScope
        val api: ExtensionManagement
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val curOp = state.value.extensionMarkets.activeOperation ?: return
            if (!curOp.failed || !curOp.retryable || state.value.extensionMarkets.committingPreview) return
            op = curOp
            connection = activeLiveConnectionLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = activeApiLocked(hubGen) ?: return
            previewOpJob?.cancel()
            seq = ++previewOpSeq
            state.update {
                it.copy(
                    extensionMarkets = it.extensionMarkets.copy(
                        committingPreview = true,
                        feedback = SpatialMarketFeedback(noticeKind = SpatialMarketNoticeKind.OperationRetried),
                    ),
                )
            }
        }
        val job = scope.launch(Dispatchers.IO) {
            try {
                val res = runCatching { api.retryOperation(op.id) }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                val retried = res.getOrElse { failure ->
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                            previewOpJob = null
                            state.update { current ->
                                current.copy(
                                    extensionMarkets = current.extensionMarkets.copy(
                                        committingPreview = false,
                                        feedback = SpatialMarketFeedback(
                                            detail = SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                            isError = true,
                                        ),
                                    ),
                                )
                            }
                        }
                    }
                    return@launch
                }
                pollOperationUntilStop(api, retried, hubGen, connection, seq, isUpgrade = retried.kind == "upgrade")
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                        previewOpJob = null
                        if (state.value.extensionMarkets.committingPreview) {
                            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(committingPreview = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                if (job.isActive) previewOpJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun cancelActiveOperation(expectedHubGen: Long? = null) {
        val hubGen: Long
        val op: ExtensionOperation
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            op = state.value.extensionMarkets.activeOperation ?: return
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemoLocked()) null else activeApiLocked(hubGen)
            previewOpJob?.cancel(); previewOpJob = null; previewOpSeq++
            state.update {
                it.copy(
                    extensionMarkets = it.extensionMarkets.copy(
                        previewing = false,
                        committingPreview = false,
                        activePreview = null,
                        activeOperation = null,
                        feedback = SpatialMarketFeedback(noticeKind = SpatialMarketNoticeKind.OperationCanceled),
                    ),
                )
            }
        }
        if (api != null) {
            scope.launch(Dispatchers.IO) {
                try {
                    api.cancelOperation(op.id)
                } catch (e: CancellationException) {
                    throw e
                } catch (_: Throwable) {
                    // Best-effort remote cancellation after local cancel.
                }
            }
        }
    }

    private suspend fun pollOperationUntilStop(
        api: ExtensionManagement,
        initial: ExtensionOperation,
        hubGen: Long,
        connection: OkHttpHubConnection?,
        seq: Long,
        isUpgrade: Boolean,
    ) {
        var currentOp = initial
        var polls = 0
        while (polls < maxOpPolls) {
            polls++
            if (currentOp.state == ExtensionOperation.NeedsConsent) {
                val withPreview = if (currentOp.preview != null) {
                    currentOp
                } else {
                    val opRes = runCatching { api.operation(currentOp.id) }
                    val opErr = opRes.exceptionOrNull()
                    if (opErr is CancellationException) throw opErr
                    opRes.getOrElse { failure ->
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                                previewOpJob = null
                                state.update { current ->
                                    current.copy(
                                        extensionMarkets = current.extensionMarkets.copy(
                                            previewing = false,
                                            committingPreview = false,
                                            activeOperation = currentOp,
                                            activePreview = null,
                                            feedback = SpatialMarketFeedback(
                                                detail = SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                        }
                        return
                    }
                }
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) return
                    previewOpJob = null
                    state.update {
                        it.copy(
                            extensionMarkets = it.extensionMarkets.copy(
                                previewing = false,
                                committingPreview = false,
                                activeOperation = withPreview,
                                activePreview = withPreview.preview,
                            ),
                        )
                    }
                }
                return
            }
            if (currentOp.state == ExtensionOperation.Succeeded) {
                val warnings = currentOp.warnings.orEmpty().filter(String::isNotBlank)
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) return
                    previewOpJob = null
                    val notice = when {
                        currentOp.kind == "uninstall" -> SpatialMarketNoticeKind.Uninstalled
                        isUpgrade || currentOp.kind == "upgrade" -> SpatialMarketNoticeKind.Upgraded
                        else -> SpatialMarketNoticeKind.Installed
                    }
                    state.update { current ->
                        current.copy(
                            extensionMarkets = current.extensionMarkets.copy(
                                previewing = false,
                                committingPreview = false,
                                activePreview = null,
                                activeOperation = null,
                                removalWarnings = if (warnings.isNotEmpty()) {
                                    SpatialRemovalWarningsNotice(currentOp.name ?: currentOp.extension, warnings)
                                } else {
                                    current.extensionMarkets.removalWarnings
                                },
                                feedback = SpatialMarketFeedback(noticeKind = notice),
                            ),
                        )
                    }
                }
                if (currentOp.kind == "uninstall" && currentOp.extension.isNotBlank()) {
                    onExtensionUninstalled(hubGen, currentOp.extension)
                } else if (currentOp.extension.isNotBlank()) {
                    onExtensionMutated(hubGen, currentOp.extension)
                }
                onExtensionsChanged(hubGen)
                refreshCatalog(forceRefresh = false, debounce = false, expectedHubGen = hubGen)
                return
            }
            if (currentOp.state == ExtensionOperation.Failed || currentOp.state == ExtensionOperation.Canceled) {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) return
                    previewOpJob = null
                    state.update { current ->
                        current.copy(
                            extensionMarkets = current.extensionMarkets.copy(
                                previewing = false,
                                committingPreview = false,
                                activePreview = null,
                                activeOperation = if (currentOp.state == ExtensionOperation.Failed) currentOp else null,
                                feedback = SpatialMarketFeedback(
                                    noticeKind = if (currentOp.state == ExtensionOperation.Canceled) SpatialMarketNoticeKind.OperationCanceled else null,
                                    detail = currentOp.error?.let { ShareRedact.stripHubCredentialsInText(it) },
                                    isError = currentOp.state == ExtensionOperation.Failed,
                                ),
                            ),
                        )
                    }
                }
                return
            }

            // Still running: publish step progress (replacing any prior preview card) and poll again.
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) return
                state.update {
                    it.copy(
                        extensionMarkets = it.extensionMarkets.copy(
                            activeOperation = currentOp,
                            activePreview = null,
                        ),
                    )
                }
            }
            if (pollIntervalMs > 0L) delay(pollIntervalMs)
            val nextRes = runCatching { api.operation(currentOp.id) }
            val err = nextRes.exceptionOrNull()
            if (err is CancellationException) throw err
            currentOp = nextRes.getOrElse { failure ->
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                        previewOpJob = null
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    previewing = false,
                                    committingPreview = false,
                                    feedback = SpatialMarketFeedback(
                                        detail = SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
                return
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                previewOpJob = null
                state.update {
                    it.copy(
                        extensionMarkets = it.extensionMarkets.copy(
                            previewing = false,
                            committingPreview = false,
                            activePreview = null,
                        ),
                    )
                }
            }
        }
    }

    // ---- Safe Market Extension Uninstall (2-Step, keepData, pack members, 409 cascade & partial_uninstall) ----

    fun openUninstallPrompt(
        extensionId: String,
        extensionName: String,
        isPack: Boolean? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = extensionId.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        val probeSeq: Long
        val connection: OkHttpHubConnection?
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val needsRemotePackProbe: Boolean
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isBusyWithInstallOrUninstallLocked()) return
            uninstallPackProbeJob?.cancel(); uninstallPackProbeJob = null
            probeSeq = ++uninstallPackProbeSeq
            val isDemo = isDemoLocked()
            connection = activeLiveConnectionLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            val knownPack = isPack ?: when {
                state.value.extensions.selectedExtensionId == cleanId && state.value.extensions.selectedDetail != null ->
                    state.value.extensions.selectedDetail!!.extensionPack.isNotEmpty()
                isDemo -> SpatialExtensionsModel.demoDetail(cleanId).extensionPack.isNotEmpty()
                api == null -> false
                else -> null
            }
            needsRemotePackProbe = knownPack == null && api != null
            state.update {
                it.copy(
                    extensionMarkets = it.extensionMarkets.copy(
                        uninstallPrompt = SpatialUninstallPrompt(
                            extensionId = cleanId,
                            extensionName = extensionName.ifBlank { cleanId },
                            isPack = knownPack == true,
                            resolvingPack = needsRemotePackProbe,
                            keepData = true,
                            includeMembers = false,
                        ),
                        partialUninstall = null,
                        feedback = null,
                    ),
                )
            }
        }
        if (!needsRemotePackProbe || api == null) return
        val job = scope.launch(Dispatchers.IO) {
            try {
                val res = runCatching { api.extension(cleanId) }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                val resolvedPack = res.getOrNull()?.extensionPack?.isNotEmpty() == true
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || uninstallPackProbeSeq != probeSeq) {
                        return@launch
                    }
                    uninstallPackProbeJob = null
                    state.update { current ->
                        val prompt = current.extensionMarkets.uninstallPrompt ?: return@update current
                        if (prompt.extensionId != cleanId) return@update current
                        current.copy(
                            extensionMarkets = current.extensionMarkets.copy(
                                uninstallPrompt = prompt.copy(
                                    isPack = resolvedPack,
                                    resolvingPack = false,
                                    includeMembers = if (resolvedPack) prompt.includeMembers else false,
                                ),
                            ),
                        )
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && uninstallPackProbeSeq == probeSeq) {
                        uninstallPackProbeJob = null
                        val prompt = state.value.extensionMarkets.uninstallPrompt
                        if (prompt != null && prompt.extensionId == cleanId && prompt.resolvingPack) {
                            state.update { current ->
                                val curPrompt = current.extensionMarkets.uninstallPrompt ?: return@update current
                                if (curPrompt.extensionId != cleanId) return@update current
                                current.copy(
                                    extensionMarkets = current.extensionMarkets.copy(
                                        uninstallPrompt = curPrompt.copy(resolvingPack = false),
                                    ),
                                )
                            }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && uninstallPackProbeSeq == probeSeq) {
                if (job.isActive) uninstallPackProbeJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun updateUninstallOptions(
        keepData: Boolean,
        includeMembers: Boolean,
        expectedHubGen: Long? = null,
    ) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            if (state.value.extensionMarkets.uninstalling) return
            val prompt = state.value.extensionMarkets.uninstallPrompt ?: return
            state.update {
                it.copy(
                    extensionMarkets = it.extensionMarkets.copy(
                        uninstallPrompt = prompt.copy(
                            keepData = keepData,
                            includeMembers = if (prompt.isPack) includeMembers else false,
                        ),
                    ),
                )
            }
        }
    }

    fun dismissUninstallPrompt(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            if (state.value.extensionMarkets.uninstalling) return
            uninstallPackProbeJob?.cancel(); uninstallPackProbeJob = null; uninstallPackProbeSeq++
            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(uninstallPrompt = null)) }
        }
    }

    fun confirmUninstall(cascade: Boolean = false, expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val prompt: SpatialUninstallPrompt
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isBusyWithInstallOrUninstallLocked()) return
            prompt = state.value.extensionMarkets.uninstallPrompt ?: return
            if (prompt.resolvingPack) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            uninstallJob?.cancel()
            seq = ++uninstallSeq
            state.update {
                it.copy(
                    extensionMarkets = it.extensionMarkets.copy(
                        uninstalling = true,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || uninstallSeq != seq) return
                // Mirror Wave 33 Demo dependency: removing feishu-connector while github-connector is active requires cascade!
                if (!cascade && prompt.extensionId == "feishu-connector") {
                    val github = state.value.hubParity.extensions.firstOrNull { it.id == "github-connector" }
                    if (github != null && github.status != "disabled") {
                        state.update {
                            it.copy(
                                extensionMarkets = it.extensionMarkets.copy(
                                    uninstalling = false,
                                    uninstallPrompt = prompt.copy(
                                        awaitingCascade = true,
                                        cascadeDependents = listOf(ExtensionDependent(github.id, github.name)),
                                    ),
                                ),
                            )
                        }
                        return
                    }
                }
                state.update { current ->
                    val nextList = current.hubParity.extensions.filterNot { it.id == prompt.extensionId }.map { ext ->
                        if (cascade && prompt.extensionId == "feishu-connector" && ext.id == "github-connector") {
                            ext.copy(enabled = false, status = "disabled")
                        } else {
                            ext
                        }
                    }
                    val nextCatalog = buildDemoCatalogLocked(
                        current.extensionMarkets.searchQuery.trim(),
                        current.extensionMarkets.selectedMarketId,
                        overrideExtensions = nextList,
                    )
                    current.copy(
                        hubParity = current.hubParity.copy(extensions = nextList),
                        extensionMarkets = current.extensionMarkets.copy(
                            catalog = if (current.extensionMarkets.catalog != null) nextCatalog else null,
                            uninstallPrompt = null,
                            uninstalling = false,
                            feedback = SpatialMarketFeedback(noticeKind = SpatialMarketNoticeKind.Uninstalled),
                        ),
                    )
                }
            }
            onExtensionUninstalled(hubGen, prompt.extensionId)
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && uninstallSeq == seq) {
                    state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(uninstalling = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val result = runCatching {
                    api.uninstall(
                        id = prompt.extensionId,
                        keepData = prompt.keepData,
                        cascade = cascade,
                        members = prompt.includeMembers,
                    )
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                var removedOk = false
                var partialRemoved = false
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || uninstallSeq != seq) {
                        return@launch
                    }
                    uninstallJob = null
                    result.onSuccess { removal ->
                        removedOk = true
                        val warnings = removal.warnings.orEmpty().filter(String::isNotBlank)
                        state.update { current ->
                            current.copy(
                                hubParity = current.hubParity.copy(
                                    extensions = current.hubParity.extensions.filterNot { it.id == prompt.extensionId },
                                ),
                                extensionMarkets = current.extensionMarkets.copy(
                                    uninstallPrompt = null,
                                    uninstalling = false,
                                    removalWarnings = if (warnings.isNotEmpty()) {
                                        SpatialRemovalWarningsNotice(prompt.extensionName, warnings)
                                    } else {
                                        current.extensionMarkets.removalWarnings
                                    },
                                    feedback = if (warnings.isEmpty()) {
                                        SpatialMarketFeedback(noticeKind = SpatialMarketNoticeKind.Uninstalled)
                                    } else {
                                        null
                                    },
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        when (failure) {
                            is ExtensionHasDependents -> {
                                state.update { current ->
                                    current.copy(
                                        extensionMarkets = current.extensionMarkets.copy(
                                            uninstalling = false,
                                            uninstallPrompt = prompt.copy(
                                                awaitingCascade = true,
                                                cascadeDependents = failure.dependents,
                                            ),
                                            feedback = null,
                                        ),
                                    )
                                }
                            }
                            is ExtensionPartialUninstall -> {
                                partialRemoved = true
                                state.update { current ->
                                    current.copy(
                                        extensionMarkets = current.extensionMarkets.copy(
                                            uninstalling = false,
                                            uninstallPrompt = null,
                                            partialUninstall = SpatialPartialUninstallReport(
                                                extensionName = prompt.extensionName,
                                                removed = failure.removed,
                                                failed = failure.failed,
                                                remaining = failure.remaining,
                                            ),
                                            feedback = null,
                                        ),
                                    )
                                }
                            }
                            else -> {
                                state.update { current ->
                                    current.copy(
                                        extensionMarkets = current.extensionMarkets.copy(
                                            uninstalling = false,
                                            feedback = SpatialMarketFeedback(
                                                detail = SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                        }
                    }
                }
                if (removedOk) {
                    onExtensionUninstalled(hubGen, prompt.extensionId)
                    onExtensionsChanged(hubGen)
                    if (state.value.extensionMarkets.catalog != null) {
                        refreshCatalog(forceRefresh = false, debounce = false, expectedHubGen = hubGen)
                    }
                } else if (partialRemoved) {
                    onExtensionsChanged(hubGen)
                    if (state.value.extensionMarkets.catalog != null) {
                        refreshCatalog(forceRefresh = false, debounce = false, expectedHubGen = hubGen)
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && uninstallSeq == seq) {
                        uninstallJob = null
                        if (state.value.extensionMarkets.uninstalling) {
                            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(uninstalling = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && uninstallSeq == seq) {
                if (job.isActive) uninstallJob = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Internal Helpers (caller MUST hold hubStorageLock) ----

    private fun ensureDemoMarketsLocked(): MutableList<ExtensionMarket> {
        if (demoMarkets.isEmpty()) {
            demoMarkets += SpatialExtensionMarketsModel.demoMarkets()
        }
        return demoMarkets
    }

    private fun buildDemoCatalogLocked(
        query: String,
        marketId: String?,
        overrideExtensions: List<HubExtension>? = null,
    ): ExtensionCatalog {
        val markets = ensureDemoMarketsLocked().toList()
        val installedById = (overrideExtensions ?: state.value.hubParity.extensions).associateBy { it.id }
        val allItems = SpatialExtensionMarketsModel.demoCatalogExtensions(installedById)
            .filter { item -> markets.any { it.id == item.market } }
        val filtered = allItems.filter { item ->
            val matchMarket = marketId.isNullOrBlank() || item.market == marketId
            val matchQuery = query.isBlank() ||
                item.name.contains(query, ignoreCase = true) ||
                item.id.contains(query, ignoreCase = true) ||
                item.description.orEmpty().contains(query, ignoreCase = true) ||
                item.tags.orEmpty().any { it.contains(query, ignoreCase = true) }
            matchMarket && matchQuery
        }
        return ExtensionCatalog(markets = markets, extensions = filtered, platform = "linux-arm64")
    }

    private fun applyDemoInstallOrUpgradeLocked(preview: ExtensionPreview, upgradeOf: String?): String? {
        val manifest = preview.manifest
        val id = upgradeOf ?: manifest?.id?.takeIf(String::isNotBlank) ?: return null
        val existing = state.value.hubParity.extensions.firstOrNull { it.id == id }
        val nextExt = if (existing != null) {
            existing.copy(
                version = manifest?.version ?: existing.version,
                status = if (existing.status == "disabled") "disabled" else "running",
                upgrade = null,
            )
        } else {
            HubExtension(
                id = id,
                name = manifest?.name?.ifBlank { null } ?: id,
                kind = "connectors",
                status = "running",
                version = manifest?.version ?: "1.0.0",
                source = "installed",
                enabled = true,
                description = manifest?.description,
                autoUpgrade = true,
                market = preview.market ?: "official",
            )
        }
        val notice = if (upgradeOf != null || preview.upgrade) {
            SpatialMarketNoticeKind.Upgraded
        } else {
            SpatialMarketNoticeKind.Installed
        }
        state.update { current ->
            val updatedList = if (current.hubParity.extensions.any { it.id == id }) {
                current.hubParity.extensions.map { if (it.id == id) nextExt else it }
            } else {
                current.hubParity.extensions + nextExt
            }
            val nextCatalog = buildDemoCatalogLocked(
                current.extensionMarkets.searchQuery.trim(),
                current.extensionMarkets.selectedMarketId,
                overrideExtensions = updatedList,
            )
            current.copy(
                hubParity = current.hubParity.copy(extensions = updatedList),
                extensionMarkets = current.extensionMarkets.copy(
                    catalog = nextCatalog,
                    committingPreview = false,
                    activePreview = null,
                    activeOperation = null,
                    previewTargetMarket = null,
                    previewTargetId = null,
                    previewUpgradeOf = null,
                    feedback = SpatialMarketFeedback(noticeKind = notice),
                ),
            )
        }
        return id
    }

    private fun upsertExtensionInParity(parity: HubParitySnapshot, ext: HubExtension): HubParitySnapshot {
        if (ext.id.isBlank()) return parity
        val list = parity.extensions
        val next = if (list.any { it.id == ext.id }) {
            list.map { if (it.id == ext.id) ext else it }
        } else {
            list + ext
        }
        return parity.copy(extensions = next)
    }

    private fun isRouteUnsupported(err: Throwable): Boolean {
        if (err is UnsupportedOperationException) return true
        val hf = err as? HubFailure ?: return false
        return hf.status == 404 || hf.status == 405 || hf.status == 501
    }

    companion object {
        private const val MAX_OP_POLLS = 240
    }
}
