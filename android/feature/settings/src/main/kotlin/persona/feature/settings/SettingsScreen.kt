package persona.feature.settings

import android.provider.Settings
import android.Manifest
import android.os.Build
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.activity.compose.BackHandler
import androidx.compose.foundation.layout.*
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import persona.core.designsystem.*
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcons
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LifecycleEventEffect
import persona.core.contracts.api.*
import persona.core.navigation.LocalDetailKey
import persona.core.navigation.ExtensionRoute
import persona.core.navigation.SettingsPage
import persona.core.navigation.SettingsPageRoute
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

@Composable
internal fun Action(label: String, enabled: Boolean = true, onClick: () -> Unit) {
    JButton(label, onClick, kind = JButtonKind.Secondary, size = JButtonSize.Small, enabled = enabled)
}

@Composable
internal fun SettingsCaption(text: String, modifier: Modifier = Modifier) {
    Text(text, modifier, style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink3)
}

@Composable
fun SettingsScreen(
    services: SettingsServices,
    initialPage: String = "settings",
    onPhoneData: (() -> Unit)? = null,
    onDemo: (() -> Unit)? = null,
    onExitDemo: (() -> Unit)? = null,
    onOpen: ((SettingsPage) -> Unit)? = null,
    onBack: (() -> Unit)? = null,
    /** Opens a page by key (one AI use of "Model configuration"); without it such pages open inside this one. */
    onNavigate: ((androidx.navigation3.runtime.NavKey) -> Unit)? = null,
    onClose: (() -> Unit)? = null,
) {
    SettingsContent(services.bound(), initialPage, onPhoneData, onDemo, onExitDemo, onOpen, onBack, onNavigate, onClose)
}

@Composable
private fun SettingsContent(
    services: SettingsServices,
    initialPage: String,
    onPhoneData: (() -> Unit)?,
    onDemo: (() -> Unit)?,
    onExitDemo: (() -> Unit)?,
    onOpen: ((SettingsPage) -> Unit)?,
    onBack: (() -> Unit)?,
    onNavigate: ((androidx.navigation3.runtime.NavKey) -> Unit)?,
    onClose: (() -> Unit)?,
) {
    val pageState = rememberSaveable(initialPage) { mutableStateOf(settingsPageFromInitialPage(initialPage)?.toInitialPage() ?: initialPage) }
    var page by pageState
    val searchQueryState = rememberSaveable { mutableStateOf("") }
    val parentsState = rememberSaveable { mutableStateOf(emptyList<String>()) }
    var parents by parentsState
    val purposeManagerState = rememberSaveable(initialPage) { mutableStateOf<String?>(null) }
    var purposeManager by purposeManagerState
    val purposeState = rememberSaveable(initialPage) { mutableStateOf<String?>(null) }
    var purpose by purposeState
    val extensionState = rememberSaveable(initialPage) { mutableStateOf<String?>(null) }
    var extension by extensionState
    val extensionManagerState = rememberSaveable(initialPage) { mutableStateOf<String?>(null) }
    var extensionManager by extensionManagerState
    val connectorManagerState = rememberSaveable(initialPage) { mutableStateOf<String?>(null) }
    var connectorManager by connectorManagerState
    val channelState = rememberSaveable(initialPage) { mutableStateOf<String?>(null) }
    var channel by channelState
    val managerState = rememberSaveable(initialPage) { mutableStateOf<String?>(null) }
    var manager by managerState
    /** `ssh:<hub id>` or `proxy:<hub id>`: a hub's tunnel page under Settings › Hubs. */
    val tunnelPageState = rememberSaveable(initialPage) { mutableStateOf<String?>(null) }
    var tunnelPage by tunnelPageState
    val pairingDiagnosticsState = rememberSaveable(initialPage) { mutableStateOf(false) }
    var pairingDiagnostics by pairingDiagnosticsState
    var diagnosticsExport by rememberSaveable(initialPage) { mutableStateOf(false) }
    // Model providers's own steps when they open in place: one provider, adding one, importing from ~/.zshrc.
    val providerState = rememberSaveable(initialPage) { mutableStateOf<String?>(null) }
    var provider by providerState
    val providerStepState = rememberSaveable(initialPage) { mutableStateOf<String?>(null) }
    var providerStep by providerStepState
    // The first group's pages read and write the current assistant's settings alone (docs/assistant/managers.md "Clients").
    val assistant = currentAssistant()
    val mine = services.forCurrentAssistant()
    val knowledgeSelection = mine.knowledgeSelection.takeUnless { services.demo }
    val knowledgeAvailability = remember(knowledgeSelection, assistant.id, services.hubAddress) {
        knowledgeSelection?.let { KnowledgeSelectionAvailability(it) }
    }
    val knowledgeSelectionAvailable = knowledgeAvailability?.state?.collectAsState()?.value == true
    // The assistant the first group's pages are of, for the pages they open (null: a hub without a roster, the default's).
    val owner = assistant.takeIf { it.roster != null }?.id
    // A switch while one of its pages is open here goes back to the list: no page shows one assistant's settings once
    // another is current (the shell closes such pages it opened itself).
    var shownFor by rememberSaveable(initialPage) { mutableStateOf(assistant.id) }
    LaunchedEffect(assistant.id) {
        if (shownFor == assistant.id) return@LaunchedEffect
        shownFor = assistant.id
        ProviderImportRequests.cancel()
        if (initialPage == "settings" && isAssistantSettingsPage(page)) {
            page = "settings"; parents = emptyList(); purpose = null; purposeManager = null; extension = null; extensionManager = null
            connectorManager = null; channel = null; provider = null; providerStep = null
        }
    }
    val desktops = services.desktops?.collectAsState()?.value.orEmpty()
    val context = LocalContext.current
    // Read here: the settings list below is a LazyColumn builder, where composition locals cannot be read.
    val appStyleStore = LocalAppStyleStore.current
    val scope = rememberCoroutineScope()
    val connection by services.connection.state.collectAsState()
    LaunchedEffect(knowledgeAvailability, page, connection, assistant.id) {
        if (knowledgeAvailability != null && page == "settings" && connection == ConnectionState.Online) knowledgeAvailability.probe()
    }
    val machinesState = services.sessions.machines.collectAsState()
    val pairedState = services.pairing.isPaired.collectAsState()
    val paired by pairedState
    val deviceController = remember(services) { DeviceSettingsState(services.deviceSettings, services.disconnect) }
    val deviceStateState = deviceController.state.collectAsState()
    val deviceState by deviceStateState
    // The signed-in Mac's row says "Mute phone" when it is on: read this device's preferences once a desktop shows.
    LaunchedEffect(desktops.isNotEmpty(), page) {
        if (desktops.isNotEmpty() && page == "settings" && paired && services.deviceSettings != null && deviceState.preferences == null) deviceController.loadPreferences()
    }
    val confirmDisconnectState = remember { mutableStateOf(false) }
    var confirmDisconnect by confirmDisconnectState
    val updateController = rememberAppUpdateState(services)
    val updateStatusState = updateController.state.collectAsState()
    val updateStatus by updateStatusState
    val update = updateStatus.latest
    val updateMessage = updateStatus.message
    val updateNow by produceState(java.time.Instant.now(), page, updateStatus.lastChecked) {
        if (page == "about") while (true) {
            value = java.time.Instant.now()
            delay(60_000)
        }
    }
    val updateSubtitle = listOfNotNull(
        updateStatus.lastChecked?.let { stringResource(R.string.settings_update_last_checked,
            agoText(context.resources, java.time.Instant.ofEpochMilli(it), updateNow)) },
        services.hubAddress?.let { stringResource(R.string.settings_update_source, it) },
    ).joinToString("\n").ifEmpty { null }
    val updateIncompatibility = when (updateStatus.result) {
        AppUpdateState.Result.NoApk -> R.string.settings_update_no_apk_detail
        AppUpdateState.Result.PackageMismatch -> R.string.settings_update_package_mismatch_detail
        AppUpdateState.Result.SignatureMismatch -> R.string.settings_update_signature_mismatch_detail
        else -> null
    }
    val busy = updateStatus.checking
    val installing = updateStatus.installing
    LifecycleEventEffect(Lifecycle.Event.ON_RESUME) {
        if (!services.demo) scope.launch { updateController.check() }
    }
    val extensionService = mine.extensions.takeUnless { services.demo }
    val extensionsAvailable by remember(extensionService) { extensionService?.available ?: kotlinx.coroutines.flow.flowOf(false) }.collectAsState(false)
    val inboxSources by remember(extensionService) { extensionService?.inboxSourcesAvailable ?: kotlinx.coroutines.flow.flowOf(false) }.collectAsState(false)
    // Each assistant's own: a switch never shows the last one's count, not even while the new one's is read (or fails).
    val extensionSummaryState = remember(assistant.id) { mutableStateOf<String?>(null) }
    var extensionSummary by extensionSummaryState
    val connectorsService = mine.connectors.takeUnless { services.demo }
    var mailAccounts by remember(assistant.id) { mutableStateOf<List<MailAccount>?>(null) }
    var larkStatus by remember(assistant.id) { mutableStateOf<LarkStatus?>(null) }
    val larkChats = LocalLarkFeatures.current.chats
    // The hub's mail module (#15995), decided by the shell: off, Settings offers no mail row or page and asks no mail route.
    val mailAccess = LocalMailAccess.current
    val translationPrefs = services.translation?.prefs?.collectAsState()?.value
    val translationValue = when {
        services.demo || translationPrefs == null -> null
        translationPrefs.enabled -> TranslationPrefs.languageName(translationPrefs.target)
        else -> stringResource(R.string.settings_off)
    }
    var hubConnectors by remember(assistant.id) { mutableStateOf<List<HubConnector>>(emptyList()) }
    val phoneOn = remember(page) {
        listOf(
            Manifest.permission.READ_CONTACTS,
            Manifest.permission.READ_CALENDAR,
            Manifest.permission.ACCESS_FINE_LOCATION,
        ).count {
            androidx.core.content.ContextCompat.checkSelfPermission(context, it) == android.content.pm.PackageManager.PERMISSION_GRANTED
        }
    }
    // The row's count, read again whenever the settings list is shown or the hub reconnects.
    LaunchedEffect(extensionService, extensionsAvailable, page, connection, assistant.id) {
        if (extensionService == null || !extensionsAvailable || page != "settings" || connection != ConnectionState.Online) return@LaunchedEffect
        extensionSummary = try { ExtensionText.listSummary(context.resources, extensionService.extensions().filter { assistant.owns(it.manager) }) }
        catch (error: CancellationException) { throw error } catch (_: Exception) { extensionSummary }
    }
    // Extensions' UI slots (docs/extensions/extensions.md "UI slots"): refresh when Settings or Settings › Extensions shows,
    // so the tab badge and the Extensions page stay current. Cards load only on the Extensions page when a tap can open them.
    val slots = services.extensionSlots.takeUnless { services.demo }
    val slotsState = slots?.state?.collectAsState()?.value ?: ExtensionSlotsState()
    val slotCards = if ((page == "plugins" || page == "integrations") && onNavigate != null) {
        rememberExtensionCards(slots, onOpen = { onNavigate(it) }, onSettings = { id -> onNavigate(ExtensionRoute(id, manager = owner)) })
    } else emptyList()
    LaunchedEffect(slots, page, connection) {
        if (slots != null && (page == "settings" || page == "plugins" || page == "integrations") && connection == ConnectionState.Online) slots.load()
    }
    // The hub's Lark module (#15995): read here once, and handed to the list, the channel's page and the bot's page.
    val larkBot = rememberLarkBotEntry()
    val channelSource = mine.channels.takeUnless { services.demo }
    val channelService = remember(channelSource, larkBot) { channelSource?.let(larkBot::listing) }
    val channelsAvailable by remember(channelService) { channelService?.available ?: kotlinx.coroutines.flow.flowOf(false) }.collectAsState(false)
    val channelListState = remember(assistant.id) { mutableStateOf<List<HubChannel>?>(null) }
    var channelList by channelListState
    // Like "Extensions"': read again whenever the settings list is shown or the hub reconnects.
    LaunchedEffect(channelService, channelsAvailable, page, connection, assistant.id) {
        if (channelService == null || !channelsAvailable || page != "settings" || connection != ConnectionState.Online) return@LaunchedEffect
        channelList = try { channelService.channels() }
        catch (error: CancellationException) { throw error } catch (_: Exception) { channelList }
    }
    // Settings › Hub version's row value (iOS `hubSummary`): read when the list shows or the hub reconnects, then each push.
    val hubUpdates = services.hubUpdates.takeUnless { services.demo }
    val hubUpdateStatusState = remember(hubUpdates) { mutableStateOf<persona.core.contracts.api.HubUpdateStatus?>(null) }
    var hubUpdateStatus by hubUpdateStatusState
    LaunchedEffect(hubUpdates, page, connection) {
        if (hubUpdates == null || page != "settings" || connection != ConnectionState.Online) return@LaunchedEffect
        hubUpdateStatus = try { hubUpdates.status() }
        catch (error: CancellationException) { throw error } catch (_: Exception) { hubUpdateStatus }
    }
    LaunchedEffect(hubUpdates) {
        hubUpdates?.pushes?.collect { push ->
            hubUpdateStatus = if (push.redacted && hubUpdateStatus != null) {
                hubUpdateStatus!!.mergingRedactedEvent(push.status)
            } else {
                push.status
            }
        }
    }
    LaunchedEffect(connectorsService, page, connection, larkChats, mailAccess, assistant.id) {
        if (connectorsService == null || page != "connectors" || connection != ConnectionState.Online) return@LaunchedEffect
        try {
            mailAccounts = if (mailAccess == MailAccess.Live) runCatching { connectorsService.mailAccounts() }.getOrNull() else null
            // Lark's status is the Lark extension's (`/api/v1/lark/status`): only asked while the hub has it.
            larkStatus = if (larkChats) runCatching { connectorsService.larkStatus() }.getOrNull() else null
            // The current assistant's alone: a merged list (a hub that answers every manager's) is filtered by each one's stamp.
            hubConnectors = runCatching { connectorsService.connectors(all = true) }.getOrDefault(emptyList()).filter { assistant.owns(it.manager) }
        } catch (_: Exception) {}
    }
    val back: () -> Unit = onBack ?: {
        if (parents.isNotEmpty()) {
            page = parents.last()
            parents = parents.dropLast(1)
        } else page = when {
            page == "mail-add" -> "mail"
            page in setOf("sent", "connectors/sent", "phone", "mail", "feishu", "feishu-bot") || page.startsWith("connector/") -> "connectors"
            page.startsWith("capability/") -> "integrations"
            else -> "settings"
        }
    }
    BackHandler(page != "settings" && onBack == null, onBack = back)
    val detailKey = LocalDetailKey.current
    fun open(destination: SettingsPage) {
        if (onOpen != null) onOpen(destination) else {
            parents = parents + page
            page = destination.toInitialPage()
        }
    }
    val deviceFeedback: @Composable () -> Unit = {
        deviceState.message?.let { JNotice(it.text(), status = Status.NeedsYou) }
        if (deviceState.needsCleanup) Action(stringResource(R.string.settings_retry_cleanup), enabled = !deviceState.busy) {
            scope.launch { deviceController.disconnect() }
        }
    }
    val connectorItems: LazyListScope.() -> Unit = {
        val connectorRows = connectorRows(hubConnectors, lark = larkChats, mail = mailAccess)
        fun connectorPosition(row: ConnectorRow) = GroupPosition.of(connectorRows.indexOf(row), connectorRows.size)
        item {
            JGroupItem(connectorPosition(ConnectorRow.Phone)) {
                JRow(
                    selected = detailKey == SettingsPageRoute(SettingsPage.PhoneData),
                    title = stringResource(R.string.settings_diag_phone),
                    leadingIcon = PhIcons.DeviceMobile,
                    subtitle = stringResource(R.string.settings_row_phone_subtitle),
                    value = ConnectorText.device(phoneOn),
                    onClick = { if (onOpen == null && onPhoneData != null) onPhoneData() else open(SettingsPage.PhoneData) },
                )
            }
        }
        if (ConnectorRow.Mail in connectorRows) item {
            JGroupItem(connectorPosition(ConnectorRow.Mail)) {
                JRow(
                    selected = detailKey == SettingsPageRoute(SettingsPage.Mail),
                    title = stringResource(R.string.settings_row_mail),
                    leadingIcon = PhIcons.EnvelopeSimple,
                    subtitle = stringResource(R.string.settings_row_mail_subtitle),
                    value = ConnectorText.mail(mailAccounts),
                    onClick = { open(SettingsPage.Mail) },
                )
            }
        }
        if (ConnectorRow.Lark in connectorRows) item {
            JGroupItem(connectorPosition(ConnectorRow.Lark)) {
                JRow(
                    selected = detailKey == SettingsPageRoute(SettingsPage.Feishu),
                    title = stringResource(R.string.settings_row_lark),
                    leadingIcon = PhIcons.ChatCircleDots,
                    subtitle = stringResource(R.string.settings_row_lark_subtitle),
                    value = ConnectorText.lark(larkStatus),
                    onClick = { open(SettingsPage.Feishu) },
                )
            }
        }
        connectorRows.filterIsInstance<ConnectorRow.Hub>().forEach { row ->
            val c = row.connector
            item {
                JGroupItem(connectorPosition(row)) {
                    JRow(
                        title = connectorTitle(c, hubConnectors, LocalManagerRoster.current),
                        leadingIcon = PhIcons.PlugsConnected,
                        subtitle = listOfNotNull(c.account, c.via).joinToString(" · ").ifEmpty { ConnectorText.state(c) },
                        value = ConnectorText.summary(c),
                        onClick = {
                            onNavigate?.invoke(persona.core.navigation.ConnectorRoute(c.id, c.manager)) ?: run {
                                connectorManager = c.manager
                                page = "connector/${c.id}"
                            }
                        },
                    )
                }
            }
        }
        item {
            SettingsCaption(
                stringResource(R.string.settings_connectors_caption),
                Modifier.padding(horizontal = pagePadding, vertical = Tokens.Space.s),
            )
        }
        // The host-owned ledger entry follows every connector, as on the web (#2521).
        if (services.sent != null && !services.demo) item {
            JGroupItem(GroupPosition.Single, Modifier.padding(top = Tokens.Space.s)) {
                JRow(selected = detailKey == SettingsPageRoute(SettingsPage.Sent), title = stringResource(R.string.settings_sent_title),
                    leadingIcon = PhIcons.PaperPlaneTilt, subtitle = stringResource(R.string.settings_sent_subtitle), onClick = { open(SettingsPage.Sent) })
            }
        }
    }
    SettingsPageContent(
        services = services, mine = mine, assistant = assistant, owner = owner, larkBot = larkBot, mailAccess = mailAccess, channelService = channelService,
        pageState = pageState, searchQueryState = searchQueryState,
        purposeManagerState = purposeManagerState, purposeState = purposeState,
        extensionState = extensionState, extensionManagerState = extensionManagerState,
        connectorManagerState = connectorManagerState, channelState = channelState,
        managerState = managerState, tunnelPageState = tunnelPageState,
        pairingDiagnosticsState = pairingDiagnosticsState, providerState = providerState,
        providerStepState = providerStepState, confirmDisconnectState = confirmDisconnectState,
        machinesState = machinesState, pairedState = pairedState, connection = connection, context = context, desktops = desktops,
        deviceController = deviceController, deviceStateState = deviceStateState,
        updateController = updateController, updateStatusState = updateStatusState,
        update = update, updateMessage = updateMessage, updateSubtitle = updateSubtitle,
        updateIncompatibility = updateIncompatibility, busy = busy, installing = installing, scope = scope,
        extensionSummaryState = extensionSummaryState, extensionsAvailable = extensionsAvailable,
        inboxSources = inboxSources, channelsAvailable = channelsAvailable, channelListState = channelListState,
        knowledgeSelection = knowledgeSelection, knowledgeSelectionAvailable = knowledgeSelectionAvailable,
        translationValue = translationValue, hubUpdateStatusState = hubUpdateStatusState,
        slots = slots, slotsState = slotsState, slotCards = slotCards, phoneOn = phoneOn, onPhoneData = onPhoneData,
        parentsState = parentsState, detailKey = detailKey,
        back = back, openPage = ::open, openDiagnosticsExport = {
            if (onBack == null) {
                parents = parents + page
                page = "about-export"
            } else diagnosticsExport = true
        }, deviceFeedback = deviceFeedback, connectorItems = connectorItems,
        onNavigate = onNavigate, onClose = onClose, onDemo = onDemo, onExitDemo = onExitDemo,
    )
    // Routed Back leaves a page in one step. Pairing handles its own steps before returning to Settings or Hubs.
    if (onBack != null) BackHandler(page != "settings" && page != "pair" && page != "hubs-add", onBack = onBack)
    // An AI use opened inside "Model configuration" (no navigation host) closes before the page does.
    BackHandler(page == "models" && purpose != null) { purpose = null }
    BackHandler(page == "plugins" && extension != null) { extension = null }
    BackHandler(page == "channels" && channel != null) { channel = null }
    BackHandler(page == "managers" && manager != null) { manager = null }
    BackHandler(page == "providers" && (provider != null || providerStep != null)) { if (providerStep != null) providerStep = null else provider = null }
    BackHandler(page == "hubs" && tunnelPage != null) { tunnelPage = null }
    if (diagnosticsExport && onBack != null) {
        val close = { diagnosticsExport = false }
        BackHandler(onBack = close)
        JFullScreen(onDismiss = close) {
            services.developing?.let { DevelopingDiagnosticsExportPage(it, onBack = close) }
        }
    }
    if (pairingDiagnostics && (page == "pair" || page == "hubs-add")) {
        val close = { pairingDiagnostics = false }
        JFullScreen(onDismiss = close) { DiagnosticsScreen(services, onBack = close, footer = deviceFeedback) }
    }
    if (confirmDisconnect) JDialog(
        onDismiss = { confirmDisconnect = false }, title = stringResource(R.string.settings_disconnect_title),
        text = stringResource(R.string.settings_disconnect_text),
        destructive = true, confirmEnabled = !deviceState.busy,
        confirm = stringResource(R.string.settings_disconnect) to { confirmDisconnect = false; scope.launch { deviceController.disconnect() }; Unit },
    )
}

/* A non-Unit return keeps these page reads in SettingsContent's recomposition scope. */
@Composable
private fun SettingsPageContent(
    services: SettingsServices,
    mine: SettingsServices,
    assistant: CurrentAssistant,
    owner: String?,
    larkBot: LarkBotEntry,
    mailAccess: MailAccess,
    channelService: ChannelManagement?,
    pageState: MutableState<String>,
    searchQueryState: MutableState<String>,
    purposeManagerState: MutableState<String?>,
    purposeState: MutableState<String?>,
    extensionState: MutableState<String?>,
    extensionManagerState: MutableState<String?>,
    connectorManagerState: MutableState<String?>,
    channelState: MutableState<String?>,
    managerState: MutableState<String?>,
    tunnelPageState: MutableState<String?>,
    pairingDiagnosticsState: MutableState<Boolean>,
    providerState: MutableState<String?>,
    providerStepState: MutableState<String?>,
    confirmDisconnectState: MutableState<Boolean>,
    machinesState: State<List<persona.core.contracts.Machine>>,
    pairedState: State<Boolean>,
    connection: ConnectionState,
    context: android.content.Context,
    desktops: List<persona.core.contracts.HubDesktop>,
    deviceController: DeviceSettingsState,
    deviceStateState: State<DeviceSettingsUiState>,
    updateController: AppUpdateState,
    updateStatusState: State<AppUpdateState.State>,
    update: AppUpdate?,
    updateMessage: Int?,
    updateSubtitle: String?,
    updateIncompatibility: Int?,
    busy: Boolean,
    installing: Boolean,
    scope: kotlinx.coroutines.CoroutineScope,
    extensionSummaryState: MutableState<String?>,
    extensionsAvailable: Boolean,
    inboxSources: Boolean,
    channelsAvailable: Boolean,
    channelListState: MutableState<List<HubChannel>?>,
    knowledgeSelection: persona.core.contracts.api.KnowledgeSelection?,
    knowledgeSelectionAvailable: Boolean,
    translationValue: String?,
    hubUpdateStatusState: MutableState<HubUpdateStatus?>,
    slots: ExtensionSlots?,
    slotsState: ExtensionSlotsState,
    slotCards: List<ExtensionCardSlot>,
    phoneOn: Int,
    onPhoneData: (() -> Unit)?,
    parentsState: MutableState<List<String>>,
    detailKey: androidx.navigation3.runtime.NavKey?,
    back: () -> Unit,
    openPage: (SettingsPage) -> Unit,
    openDiagnosticsExport: () -> Unit,
    deviceFeedback: @Composable () -> Unit,
    connectorItems: LazyListScope.() -> Unit,
    onNavigate: ((androidx.navigation3.runtime.NavKey) -> Unit)?,
    onClose: (() -> Unit)?,
    onDemo: (() -> Unit)?,
    onExitDemo: (() -> Unit)?,
): String {
    var page by pageState
    var parents by parentsState
    var searchQuery by searchQueryState
    var purposeManager by purposeManagerState
    var purpose by purposeState
    var extension by extensionState
    var extensionManager by extensionManagerState
    var connectorManager by connectorManagerState
    var channel by channelState
    var manager by managerState
    var tunnelPage by tunnelPageState
    var pairingDiagnostics by pairingDiagnosticsState
    var provider by providerState
    var providerStep by providerStepState
    var confirmDisconnect by confirmDisconnectState
    val machines by machinesState
    val paired by pairedState
    val deviceState by deviceStateState
    val updateStatus by updateStatusState
    var extensionSummary by extensionSummaryState
    var channelList by channelListState
    var hubUpdateStatus by hubUpdateStatusState
    val connectorsService = mine.connectors.takeUnless { services.demo }
    val externalSourcesApi = rememberExternalSourcesApi(mine)
    val openExternalSources: (() -> Unit)? = if (!services.demo && externalSourcesApi != null) {
        { parents = parents + page; page = "external-sources" }
    } else null
    val openTodo: ((String) -> Unit)? = onNavigate?.let { nav -> { id -> nav(persona.core.navigation.TodoDetailRoute(id)) } }
    val hubUpdates = services.hubUpdates.takeUnless { services.demo }
    fun checkUpdate() { scope.launch { updateController.check(manual = true) } }
    fun open(destination: SettingsPage) = openPage(destination)
    val updateValue = when {
        busy -> stringResource(R.string.settings_update_checking)
        installing -> stringResource(R.string.settings_update_installing)
        update != null -> stringResource(R.string.settings_update_found)
        else -> null
    }
    // The first group's pages while the current assistant is offline (several assistants): what it has can't be read or
    // changed now, so they say so, as its inbox and to-dos do, rather than look empty or failed (docs/assistant/managers.md).
    if (assistant.offline != null && isAssistantSettingsPage(page)) AssistantOfflinePage(page, assistant, back) else when (page) {
        "integrations" -> IntegrationsPage(
            services = services,
            mine = mine,
            assistant = assistant,
            owner = owner,
            channelService = channelService,
            mailAccess = mailAccess,
            channelsAvailable = channelsAvailable,
            extensionsAvailable = extensionsAvailable,
            inboxSources = inboxSources,
            phonePermissionsOn = phoneOn,
            connection = connection,
            slots = slots,
            slotsState = slotsState,
            slotCards = slotCards,
            detailKey = detailKey,
            onBack = back,
            onOpenDestination = { dest ->
                when (dest) {
                    is IntegrationDestination.Channel -> onNavigate?.invoke(persona.core.navigation.ChannelRoute(dest.channelId)) ?: run {
                        channel = dest.channelId
                        open(SettingsPage.Channels)
                    }
                    is IntegrationDestination.MarketExtension ->
                        onNavigate?.invoke(persona.core.navigation.ExtensionCatalogRoute(dest.marketId, dest.extensionId, manager = dest.manager))
                    is IntegrationDestination.Extension -> onNavigate?.invoke(ExtensionRoute(dest.extensionId, manager = dest.manager)) ?: run {
                        extension = dest.extensionId
                        extensionManager = dest.manager
                        open(SettingsPage.Extensions)
                    }
                    is IntegrationDestination.Connector -> onNavigate?.invoke(persona.core.navigation.ConnectorRoute(dest.connectorId, dest.manager)) ?: run {
                        parents = parents + page
                        connectorManager = dest.manager
                        page = "connector/${dest.connectorId}"
                    }
                    is IntegrationDestination.Capability -> onNavigate?.invoke(
                        persona.core.navigation.CapabilityDetailRoute(dest.kind, dest.id, dest.manager),
                    ) ?: run {
                        parents = parents + page
                        connectorManager = dest.manager
                        page = "capability/${dest.kind}/${dest.id}"
                    }
                    is IntegrationDestination.Page ->
                        if (dest.page == SettingsPage.PhoneData && onNavigate == null && onPhoneData != null) onPhoneData()
                        else open(dest.page)
                }
            },
            onNavigate = onNavigate,
            onOpenPage = ::open,
            onOpenExternalSources = openExternalSources,
        )
        "external-sources" -> ExternalSourcesSettingsEntry(services, externalSourcesApi, assistant.id, back, openTodo, onNavigate)
        "connectors" -> JListPage(title = stringResource(R.string.settings_section_connectors), onBack = back) {
            connectorItems()
            if (openExternalSources != null) {
                item("connectors-external-sources") {
                    JGroupItem(GroupPosition.Single, Modifier.padding(top = Tokens.Space.s)) {
                        JRow(
                            title = stringResource(R.string.settings_ext_src_section),
                            leadingIcon = PhIcons.LinkSimple,
                            subtitle = stringResource(R.string.settings_ext_src_subtitle),
                            onClick = openExternalSources,
                        )
                    }
                }
            }
        }
        "pair" -> PairingScreen(services.pairing, services.sessions, onReady = back,
            onDiagnostics = { pairingDiagnostics = true }, diagnostics = services.diagnostics, onBack = back,
            footer = { onDemo?.let { Action(stringResource(R.string.settings_try_demo), onClick = it) }; deviceFeedback() },
            machines = services.machines.takeUnless { services.demo }, attempts = services.pairingAttempts,
            mainReadiness = services.readiness.takeUnless { services.demo }, skipWelcome = true)
        "capsule" -> CapsuleSettingsPage(services.capsule, back)
        "digital-assistant" -> DigitalAssistantSettingsPage(services.digitalAssistantModel, connection, services.demo, back)
        "knowledge-selection" -> KnowledgeSelectionPage(knowledgeSelection, connectorsService, back)
        // The current assistant's computers alone: their Claude Code / Codex / Antigravity settings.
        "claude" -> ClaudeSettingsPage(services.sessions, services.machines.takeUnless { services.demo }, back, owns = { assistant.ownsOn(it.id, it.manager) })
        "codex" -> ClaudeSettingsPage(services.sessions, services.machines.takeUnless { services.demo }, back, AgentSettingsKind.Codex,
            owns = { assistant.ownsOn(it.id, it.manager) })
        "agy" -> ClaudeSettingsPage(services.sessions, services.machines.takeUnless { services.demo }, back, AgentSettingsKind.Agy,
            owns = { assistant.ownsOn(it.id, it.manager) })
        "models" -> purpose?.let { id -> ModelPurposePage(services.models.takeUnless { services.demo }, id, onBack = { purpose = null },
                providers = services.providers.takeUnless { services.demo }, manager = purposeManager, machines = machines,
                onOpenOrigin = { target ->
                    when (val parsed = parseOriginJumpTarget(target)) {
                        is OriginJumpTarget.Purpose -> onNavigate?.invoke(persona.core.navigation.ModelPurposeRoute(parsed.id, purposeManager))
                            ?: run { purpose = parsed.id }
                        is OriginJumpTarget.Agent -> when (parsed.tab) {
                            "claude" -> open(SettingsPage.ClaudeCode)
                            "codex" -> open(SettingsPage.Codex)
                            "agy" -> open(SettingsPage.Agy)
                        }
                        OriginJumpTarget.Providers -> open(SettingsPage.Providers)
                        null -> Unit
                    }
                }) }
            ?: ModelConfigurationPage(services.models.takeUnless { services.demo }, back,
                onPurpose = { id, owner -> onNavigate?.invoke(persona.core.navigation.ModelPurposeRoute(id, owner)) ?: run { purposeManager = owner; purpose = id } },
                providers = services.providers.takeUnless { services.demo }, onProviders = { open(SettingsPage.Providers) }, machines = machines,
                execution = services.execution.takeUnless { services.demo }, assistant = services.assistant,
                assistantManagement = services.assistantManagement.takeUnless { services.demo }, events = services.connection.events)
        "plugins" -> extension?.let { id -> ExtensionPage(services.extensions.takeUnless { services.demo }, id, onBack = { extension = null },
                manager = extensionManager,
                machines = services.sessions.machines,
                launchers = services.providers.takeUnless { services.demo }?.let { p -> { p.launchers() } },
                onUpgrade = onNavigate?.let { navigate -> { market, ext -> navigate(persona.core.navigation.ExtensionCatalogRoute(market, ext, manager = extensionManager)) } },
                trust = services.extensionTrust.takeUnless { services.demo },
                models = services.models.takeUnless { services.demo },
                launcherModels = services.agentCreation.takeUnless { services.demo }?.let { creation ->
                    { machineId, launcher -> creation.launcherModels(machineId, launcher) }
                },
                onModel = onNavigate?.let { navigate -> { id, owner -> navigate(persona.core.navigation.ModelPurposeRoute(id, owner)) } }) }
            ?: ExtensionsPage(mine.extensions.takeUnless { services.demo }, back,
                onExtension = { id, manager -> onNavigate?.invoke(persona.core.navigation.ExtensionRoute(id, manager = manager)) ?: run { extension = id; extensionManager = manager } },
                onMarket = onNavigate?.let { navigate -> { navigate(persona.core.navigation.ExtensionMarketRoute) } },
                slots = {
                    if (onNavigate != null && (assistant.roster == null || assistant.id == assistant.roster?.defaultManagerId)) extensionSlotItems(slotsState, slotCards,
                        selected = { place -> detailKey == persona.core.navigation.ExtensionUiRoute(place.extension, place.id, place.title.ifBlank { place.id }) },
                        onOpen = { place -> onNavigate(persona.core.navigation.ExtensionUiRoute(place.extension, place.id, place.title.ifBlank { place.id })) })
                })
        "channels" -> channel?.let { id -> ChannelPage(channelService, id, onBack = { channel = null }, onOpen = onNavigate, larkBot = larkBot, externalSources = externalSourcesApi, onOpenTodo = openTodo) }
            ?: ChannelsPage(channelService, back,
                onChannel = { id -> onNavigate?.invoke(persona.core.navigation.ChannelRoute(id)) ?: run { channel = id } },
                // Installed for the current assistant, whose channels these are.
                onMarketExtension = onNavigate?.let { navigate -> { market, id -> navigate(persona.core.navigation.ExtensionCatalogRoute(market, id, manager = owner)) } })
        "ready", "notify", "notification-background" -> {
            val preferences = NotificationPreferences(
                controller = deviceController,
                available = paired && services.deviceSettings != null,
                desktops = desktops,
                onDesktops = { open(SettingsPage.Desktops) },
                pushGrading = rememberPushGradingApi(services),
                assistantManagement = mine.assistantManagement.takeUnless { services.demo },
                assistant = assistant,
                assistantRepository = services.assistant,
                onNavigate = onNavigate,
                extensions = mine.extensions.takeUnless { services.demo },
            )
            ReadinessScreen(services.sessions, services.diagnostics,
                backgroundOnly = true, titleOverride = stringResource(R.string.settings_notification_background_title),
                readiness = null, onNavigate = onNavigate,
                onDiagnostics = { open(SettingsPage.Diagnostics) }, onDone = back, onBack = back,
                header = NotificationBackgroundHeader(services.capsule, { open(SettingsPage.Capsule) },
                    stringResource(R.string.settings_notification_background_checks_header), preferences), footer = {
                    SettingsCaption(stringResource(R.string.settings_notify_system_footer), Modifier.padding(vertical = Tokens.Space.s))
                    deviceFeedback()
                })
        }
        "agent-settings" -> {
            val styleStore = LocalAppStyleStore.current
            val homeTerminalAvailable by (services.homeTerminalAvailable
                ?: remember { kotlinx.coroutines.flow.flowOf(true) }).collectAsState(initial = services.homeTerminalAvailable == null)
            JListPage(title = stringResource(R.string.settings_home_agents), onBack = back) {
                val entries = listOf(SettingsPage.ClaudeCode to R.string.settings_row_claude, SettingsPage.Codex to R.string.settings_row_codex,
                    SettingsPage.Agy to R.string.settings_row_agy, SettingsPage.Triage to R.string.settings_triage_title)
                itemsIndexed(entries) { index, (destination, title) -> JGroupItem(GroupPosition.of(index, entries.size)) {
                    JRow(stringResource(title), onClick = { open(destination) })
                } }
                val displaySettings = services.agentsDisplay.takeUnless { services.demo }
                if (displaySettings != null) item("herdr-tab-name") {
                    AgentHerdrTabNameSetting(displaySettings)
                }
                if (displaySettings != null) item("hide-agent-introduced-unread") {
                    AgentQuietIntroducedUnreadSetting(displaySettings)
                }
                if (styleStore != null && !services.demo && homeTerminalAvailable) item("put-in-terminal") {
                    PutInTerminalSetting(styleStore)
                }
                services.readSettings?.takeUnless { services.demo }?.let { preferences -> item("manual-read") { ManualReadSection(preferences) } }
            }
        }
        "desktops" -> DesktopsPage(deviceController, services.desktops.takeUnless { services.demo }, paired && services.deviceSettings != null, back)
        "storage" -> StoragePage(back, services.clearCacheFiles, footer = deviceFeedback)
        "providers" -> {
            val providerService = mine.providers.takeUnless { services.demo }
            // Take the link only after this destination's provider service can open it. Leaving the providers page or
            // switching assistants cancels it, so a later service cannot replay a key-bearing link (#5428).
            var importLink by remember(page, assistant.id) { mutableStateOf<String?>(null) }
            var importGeneration by remember(page, assistant.id) { mutableLongStateOf(0L) }
            DisposableEffect(page, assistant.id) { onDispose { ProviderImportRequests.cancel() } }
            val requestedImport = ProviderImportRequests.pending.value
            LaunchedEffect(requestedImport, providerService != null) {
                if (requestedImport != null) {
                    val link = ProviderImportRequests.takeIfReady(providerService != null)
                    if (link != null) {
                        importLink = link
                        importGeneration = ProviderImportRequests.generation.longValue
                    }
                }
            }
            if (importLink != null && providerService != null) {
                NewProviderPage(providerService, onBack = { ProviderImportRequests.cancel(); importLink = null; providerStep = null },
                    onSaved = { importLink = null; providerStep = null }, readiness = services.readiness,
                    machines = machines, importLink = importLink, importGeneration = importGeneration)
            } else when {
                providerStep == "add" && providerService != null -> NewProviderPage(providerService, onBack = { providerStep = null }, onSaved = { providerStep = null },
                    readiness = services.readiness, machines = machines)
                providerStep == "import" && providerService != null -> ProviderImportPage(providerService, machines, onBack = { providerStep = null }, onDone = { providerStep = null })
                provider != null -> ProviderDetailPage(providerService, provider!!, machines, onBack = { provider = null },
                    onEditInChannels = services.execution.takeUnless { services.demo }?.let {
                        { channelName ->
                            ExecutionChannelNavigation.requestOpen(channelName)
                            provider = null
                            open(SettingsPage.ModelConfig)
                        }
                    })
                else -> ProvidersPage(providerService, machines, back,
                    onOpen = { name -> onNavigate?.invoke(persona.core.navigation.ModelProviderRoute(name)) ?: run { provider = name } },
                    onAdd = { providerStep = "add" }, onImport = { providerStep = "import" },
                    selected = { name -> detailKey == persona.core.navigation.ModelProviderRoute(name) })
            }
        }
        "devices" -> DevicesPage(deviceController, paired && services.deviceSettings != null, back, deviceFeedback,
            connect = services.deviceSettings.takeUnless { services.demo })
        "managers" -> manager?.let { id -> ManagerPage(services.managers.takeUnless { services.demo }, id, onBack = { manager = null },
            devices = services.deviceSettings.takeUnless { services.demo }, machines = machines) }
            ?: ManagersPage(services.managers.takeUnless { services.demo }, back,
                onManager = { id -> onNavigate?.invoke(persona.core.navigation.ManagerRoute(id)) ?: run { manager = id } })
        "sent", "connectors/sent" -> SentAsYouPage(mine.sent.takeUnless { services.demo }, back,
            // A chat opens by its ids in the hub's group, as every other page's link to one does.
            onChat = onNavigate?.let { navigate -> { machine, session -> navigate(persona.core.navigation.ChatRoute(machine, session)) } })
        "hub-update" -> HubUpdatePage(
            updates = hubUpdates,
            machines = machines,
            onBack = back,
            online = connection == ConnectionState.Online,
            onMachine = onNavigate,
            hubOps = rememberHubOpsApi(services),
            hubIdentity = services.hubIdentity ?: services.hubAddress,
            readSettings = services.readSettings.takeUnless { services.demo },
        )
        "sharing-links" -> SharingSiteSettingsPage(
            api = services.sharingSite.takeUnless { services.demo },
            onBack = back,
            online = connection == ConnectionState.Online,
            hubIdentity = services.hubIdentity ?: services.hubAddress,
        )
        "hubs" -> tunnelPage?.takeIf { services.tunnels != null }?.let { opened ->
            if (opened.startsWith("access:")) HubAccessPage(services.tunnels!!, opened.substringAfter(':'), onBack = { tunnelPage = null })
            else HubTunnelPage(services.tunnels!!, opened.substringAfter(':'),
                if (opened.startsWith("ssh:")) TunnelKind.Ssh else TunnelKind.Proxy, onBack = { tunnelPage = null })
        } ?: HubsScreen(services.hubs ?: HubGroups.None, services.addHub?.let { { page = "hubs-add" } }, back, deviceFeedback,
            tunnels = services.tunnels, onTunnel = { hubId, kind -> tunnelPage = (if (kind == TunnelKind.Ssh) "ssh:" else "proxy:") + hubId },
            onAccess = { hubId -> tunnelPage = "access:$hubId" })
        // Adding a hub is the pairing page with an adding service; it returns to the hub list.
        "hubs-add" -> PairingScreen(services.addHub ?: services.pairing, services.sessions,
            onReady = { page = "hubs" }, onDiagnostics = { pairingDiagnostics = true }, diagnostics = services.diagnostics,
            onBack = { page = "hubs" }, skipWelcome = true, attempts = services.pairingAttempts)
        "diag" -> DiagnosticsScreen(services, onBack = back, onPairing = { open(SettingsPage.Pairing) }, footer = deviceFeedback)
        "general" -> GeneralSettingsPage(services, translationValue, updateValue, detailKey, ::open, back, deviceFeedback)
        "advanced" -> AdvancedSettingsPage(services, detailKey, ::open, back, deviceFeedback)
        "labs" -> LabsPage(services, assistant, connection, onBack = back, footer = deviceFeedback)
        "style" -> {
            val layoutAvailable = services.hasInterfaceLayout()
            JListPage(title = stringResource(R.string.settings_style_title), onBack = back) {
                if (layoutAvailable) item("interface-layout") {
                    JGroupItem(GroupPosition.Single, Modifier.padding(bottom = Tokens.Space.l)) {
                        JRow(stringResource(R.string.settings_layout_title), subtitle = stringResource(R.string.settings_layout_detail),
                            leadingIcon = PersonaIcons.options, titleLines = 2, subtitleLines = Int.MAX_VALUE,
                            onClick = { open(SettingsPage.InterfaceLayout) })
                    }
                }
                item { AppearanceSettings(agentsDisplay = services.agentsDisplay) }
                item { deviceFeedback() }
            }
        }
        "interface-layout" -> InterfaceLayoutSettingsPage(services.uiPlacements,
            assistant.roster.assistantDisplayName(assistant.id, LocalPersonaName.current),
            services.sidebarNavigation, services.sidebarOrganizerPages, onBack = back, onSidebar = { open(SettingsPage.SidebarPages) })
        "sidebar-pages" -> SidebarPagesSettingsPage(services.sidebarNavigation, services.sidebarOrganizerPages, onBack = back)
        "language" -> LanguagePage(onBack = back, footer = deviceFeedback)
        "persona" -> JListPage(title = stringResource(R.string.settings_avatar_title), onBack = back) {
            item { PersonaSettings(demo = services.demo) }
            item { deviceFeedback() }
        }
        "about-export" -> services.developing?.let { DevelopingDiagnosticsExportPage(it, onBack = back) }
        "about" -> JListPage(title = stringResource(R.string.settings_home_about), onBack = back) {
            item { AboutSettingsPage(developing = services.developing, onExport = openDiagnosticsExport) }
            item { JGroupItem(GroupPosition.Single, Modifier.padding(top = Tokens.Space.m)) {
                JRow(stringResource(R.string.settings_update_check), subtitle = updateSubtitle, subtitleLines = 6, value = when {
                    busy -> stringResource(R.string.settings_update_checking)
                    installing -> stringResource(R.string.settings_update_installing)
                    updateStatus.result == AppUpdateState.Result.Failed -> stringResource(R.string.settings_update_check_failed)
                    update != null -> stringResource(R.string.settings_update_found)
                    services.demo -> stringResource(R.string.settings_demo_mode)
                    updateStatus.result == AppUpdateState.Result.UpToDate -> stringResource(R.string.settings_update_up_to_date)
                    updateStatus.result == AppUpdateState.Result.NoApk -> stringResource(R.string.settings_update_no_apk)
                    updateStatus.result == AppUpdateState.Result.PackageMismatch -> stringResource(R.string.settings_update_package_mismatch)
                    updateStatus.result == AppUpdateState.Result.SignatureMismatch -> stringResource(R.string.settings_update_signature_mismatch)
                    else -> updateMessage?.let { stringResource(it) } ?: stringResource(R.string.settings_update_check_hint)
                }, enabled = !services.demo && !busy && !installing, onClick = ::checkUpdate)
            } }
            if (!services.demo) item { AppUpdateRecovery(updateController) }
            if (update != null || updateMessage != null || updateIncompatibility != null) item {
                JCard(Modifier.padding(top = Tokens.Space.m)) {
                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
                        update?.let { latest ->
                            Text(stringResource(R.string.settings_update_new_version, latest.versionName), style = PersonaTheme.type.headline, color = PersonaTheme.palette.ink)
                            if (latest.releaseNotes.isNotBlank()) Text(latest.releaseNotes, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
                            AppUpdateInstallButton(updateController)
                        }
                        if (updateMessage == null) updateIncompatibility?.let { SettingsCaption(stringResource(it)) }
                        updateMessage?.let { SettingsCaption(stringResource(it)) }
                    }
                }
            }
            item { deviceFeedback() }
        }
        "phone" -> JListPage(title = stringResource(R.string.settings_phone_data_title), onBack = back) {
            item { JNotice(stringResource(R.string.settings_phone_data_notice)) }
            item { SettingsCaption(stringResource(R.string.settings_phone_data_caption), Modifier.padding(vertical = Tokens.Space.m)) }
            item { Action(stringResource(R.string.settings_phone_data_manage)) { PhoneReadiness.open(context, listOf(appDetails)) } }
            item { deviceFeedback() }
        }
        "translate" -> TranslationSettingsPage(services.translation.takeUnless { services.demo }, services.models.takeUnless { services.demo },
            services.connectors.takeUnless { services.demo }, onBack = back, pickingAtStart = TranslationPreview.take(),
            onModel = { onNavigate?.invoke(persona.core.navigation.ModelPurposeRoute("translate")) ?: run { purposeManager = null; purpose = "translate"; page = "models" } })
        "standing-authorizations" -> StandingAuthorizationsPage(
            source = mine.standing.takeUnless { services.demo },
            machines = machines,
            onBack = back,
            models = mine.models.takeUnless { services.demo },
            assistantManagement = mine.assistantManagement.takeUnless { services.demo },
        )
        "triage" -> TriageSettingsPage(mine.triage.takeUnless { services.demo }, mine.models.takeUnless { services.demo }, onBack = back,
            onModel = { onNavigate?.invoke(persona.core.navigation.ModelPurposeRoute("agent.triage", owner)) ?: run {
                purposeManager = owner; purpose = "agent.triage"; page = "models" } })
        // The hub's mail module is off (#15995): a link or a saved page lands on one line, and no mail route is asked.
        "mail", "mail-add" -> if (mailAccess == MailAccess.StoredOnly) ModuleOffPage(stringResource(R.string.settings_src_mail_title),
            stringResource(R.string.settings_mail_module_off), back)
            else if (page == "mail") MailAccountsPage(connectorsService, onBack = back, onAdd = { page = "mail-add" }, externalSources = externalSourcesApi, onOpenTodo = openTodo)
            else AddMailAccountPage(connectorsService, onBack = { page = "mail" }, onAdded = { page = "mail" })
        "feishu-bot" -> FeishuBotPage(mine.feishuBot.takeUnless { services.demo }, back, larkBot)
        "feishu" -> FeishuConnectorPage(connectorsService, onBack = back, onAgentModel = {
            // The model of the current assistant's agent there, as the page's connector is that one's.
            onNavigate?.invoke(persona.core.navigation.ModelPurposeRoute("lark.agent", owner)) ?: run { purposeManager = owner; purpose = "lark.agent"; page = "models" }
        }, externalSources = externalSourcesApi, onOpenTodo = openTodo)
        // "Messages" has its own page, as on iOS: "Hand to Persona", its steps on the Mac, "Conversations" (MessagesConnector.kt).
        else -> if (page == "connector/imessage") {
            MessagesConnectorPage(connectorsService, onBack = back)
        } else if (page.startsWith("connector/")) {
            HubConnectorPage(connectorsService, connectorId = page.removePrefix("connector/"), onBack = back, manager = connectorManager, externalSources = externalSourcesApi, onOpenTodo = openTodo)
        } else if (page.startsWith("capability/")) {
            val rest = page.removePrefix("capability/")
            val capKind = rest.substringBefore('/')
            val capId = rest.substringAfter('/', "")
            CapabilityDetailPage(
                capabilitiesApi = services.capabilitiesCatalog.takeUnless { services.demo },
                modulesApi = services.assistantModules.takeUnless { services.demo },
                managersApi = services.managers.takeUnless { services.demo },
                managerId = connectorManager?.takeIf(String::isNotBlank) ?: assistant.id,
                kind = capKind,
                id = capId,
                onBack = back,
                onNavigate = onNavigate,
                onOpenPage = ::open,
            )
        } else SettingsHomePage(
            services, searchQuery, { searchQuery = it }, extensionsAvailable, inboxSources, extensionSummary, channelsAvailable, channelList,
            knowledgeSelectionAvailable, connection, translationValue, hubUpdateStatus,
            updateValue, detailKey, ::open, onNavigate, onClose, onDemo, onExitDemo, footer = {
                if (paired) JButton(stringResource(R.string.settings_disconnect_forget), { confirmDisconnect = true },
                    Modifier.fillMaxWidth().padding(top = Tokens.Space.section), kind = JButtonKind.Destructive, enabled = !deviceState.busy)
                deviceFeedback()
            },
        )
    }
    return page
}

internal fun shouldRequestNotificationPermission(item: ReadyItem, sdkInt: Int, requested: Boolean): Boolean =
    item.id == "notifications" && item.satisfied == false && sdkInt >= 33 && !requested

@Composable
fun ReadinessScreen(
    sessions: SessionsRepository,
    diagnostics: SettingsDiagnostics? = null,
    notificationsOnly: Boolean = false,
    showTitle: Boolean = true,
    onDiagnostics: () -> Unit,
    onDone: () -> Unit,
    onBack: (() -> Unit)? = onDone,
    header: LazyListScope.() -> Unit = {},
    footer: @Composable () -> Unit = {},
    /** The main conversation's steps before the phone's (docs/assistant/onboarding.md 4.5), on hubs that offer them. */
    readiness: AssistantReadinessSource? = null,
    /** Opens a step's page ("Model providers", "Machines"); null during the first checklist, whose buttons then open help only. */
    onNavigate: ((androidx.navigation3.runtime.NavKey) -> Unit)? = null,
    onLater: (() -> Unit)? = null,
    /** Ordinary device settings reuse the checks, without finishing or dismissing first-run setup. */
    backgroundOnly: Boolean = false,
    titleOverride: String? = null,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val preferences = remember { context.getSharedPreferences("settings-readiness", android.content.Context.MODE_PRIVATE) }
    var notificationRequested by remember { mutableStateOf(preferences.getBoolean("notification-requested", false)) }
    // The GitHub star prompts (#5761): finish() tells them setup is done.
    val starPrompt = persona.core.designsystem.LocalStarPrompt.current
    val readinessOn by remember(readiness) { readiness?.available ?: kotlinx.coroutines.flow.flowOf(false) }.collectAsState(false)
    var main by remember(readiness) { mutableStateOf<AssistantReadiness?>(null) }
    var probing by remember { mutableStateOf(false) }
    var mainHelp by remember { mutableStateOf<ReadinessHelp?>(null) }
    suspend fun loadMain(probe: Boolean = false) {
        val source = readiness ?: return
        if (probe) probing = true
        try { main = source.readiness(probe) }
        catch (error: CancellationException) { throw error }
        catch (_: Exception) { /* An older hub or a moment offline: the phone's items as before. */ }
        finally { if (probe) probing = false }
    }
    fun mainAction(action: ReadinessActionId, step: ReadinessStep) {
        action.help?.let { mainHelp = it; return }
        if (action == ReadinessActionId.TestAssistant) { scope.launch { loadMain(probe = true) }; return }
        val destination = action.settingsDestination(step.launcher ?: main?.launcher, step.machine)
        // The first checklist has no navigation: "Add a computer" says how instead.
        if (destination != null && onNavigate != null) onNavigate(destination)
        else mainHelp = if (action == ReadinessActionId.AddComputer) ReadinessHelp.AddComputer else ReadinessHelp.HowToConnectModel
    }
    val records = remember(context) { ReadinessRecords(context) }
    var system by remember { mutableStateOf<SystemKind?>(null) }
    var items by remember { mutableStateOf(emptyList<ReadyItem>()) }
    var revision by remember { mutableIntStateOf(0) }
    var testMessage by remember { mutableStateOf<Int?>(null) }
    val machines by sessions.machines.collectAsState()
    fun refresh() { scope.launch {
        val detected = system ?: withContext(Dispatchers.IO) { detectedPhoneSystem(context) }
        system = detected
        items = PhoneReadiness.items(context, detected)
        if (detected.name == PhoneReadiness.HyperOS) { delay(1_000); items = PhoneReadiness.items(context, detected) }
    } }
    val machinesSeen = machines.joinToString(",") { "${it.id}:${it.online}" }
    LaunchedEffect(readinessOn, machinesSeen) { if (readinessOn && !notificationsOnly && !backgroundOnly) loadMain() }
    val notifications = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { refresh() }
    val localNetwork = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { refresh() }
    LifecycleEventEffect(Lifecycle.Event.ON_RESUME) { refresh(); if (readinessOn && !notificationsOnly && !backgroundOnly) scope.launch { loadMain() } }
    LaunchedEffect(Unit) {
        refresh()
        try { sessions.refresh() } catch (error: CancellationException) { throw error } catch (_: Exception) { }
    }
    var backgroundExpanded by rememberSaveable { mutableStateOf(false) }
    val (primaryItems, deferredItems) = remember(items, notificationsOnly, backgroundOnly) {
        partitionReadinessItems(items, notificationsOnly = notificationsOnly, backgroundOnly = backgroundOnly)
    }
    fun openItem(item: ReadyItem, requestNotifications: Boolean) {
        when {
            requestNotifications -> {
                val firstRequest = !preferences.getBoolean("notification-requested", false)
                preferences.edit().putBoolean("notification-requested", true).apply()
                notificationRequested = true
                if (firstRequest) notifications.launch(Manifest.permission.POST_NOTIFICATIONS)
            }
            item.id == "local-network" && PairingLocalNetwork.missing(context) &&
                !preferences.getBoolean("local-network-requested", false) -> {
                preferences.edit().putBoolean("local-network-requested", true).apply()
                localNetwork.launch(PairingLocalNetwork.Permission)
            }
            else -> if (!PhoneReadiness.open(context, item.targets)) {
                testMessage = R.string.settings_ready_open_failed
            }
        }
    }
    fun finish(later: Boolean) {
        items.filter { !notificationsOnly || it.id == "notifications" || it.id.startsWith("channel") }.forEach { item ->
            val decision = when (item.satisfied) {
                true -> "verified"
                false -> "skipped"
                null -> "guided"
            }
            records.record(item.id, decision)
        }
        if (!notificationsOnly) {
            listOf("machines", "lock-test", "cellular-test").forEach { id ->
                if (records.decision(id) == null) records.record(id, "skipped")
            }
            records.pending(false)
            // "Later" for the main conversation too: the hub stops offering the whole list (its card still shows).
            // onDone() leaves the page and cancels its scope, so the request starts now and is not cancelled with it.
            if (later && main?.ready == false && main?.dismissed == false) readiness?.let { source ->
                scope.launch(start = kotlinx.coroutines.CoroutineStart.UNDISPATCHED) {
                    withContext(kotlinx.coroutines.NonCancellable) { try { source.dismiss(true) } catch (_: Exception) { } }
                }
            }
            // Setup finished (Done, not Later): the GitHub star toast once per phone, which the app shell shows when it is
            // up (StarPromptWelcome), past this page's leaving (#5761).
            if (!later && !backgroundOnly) starPrompt?.onboarded()
        }
        onDone()
    }
    val title = titleOverride ?: stringResource(if (notificationsOnly) R.string.settings_ready_notifications else R.string.settings_ready_title)
    val checklist: LazyListScope.() -> Unit = {
        header()
        val mainSteps = main?.takeIf { readinessOn && !notificationsOnly && !backgroundOnly }
        if (mainSteps != null) {
            item("main-header") { JSectionHeader(stringResource(R.string.settings_ready_main_header)) }
            item("main-steps") {
                MainConversationSteps(mainSteps, probing, ::mainAction,
                    // Without a page to go to, "Confirm computer" has nothing to open; "Connect a model" opens how to.
                    allowed = { onNavigate != null || it != ReadinessActionId.ConfirmComputer })
            }
            item("phone-header") { JSectionHeader(stringResource(R.string.settings_ready_phone_header)) }
        }
        if (notificationsOnly) item { JSectionHeader(stringResource(R.string.settings_ready_channels_header)) }
        item {
            Column(Modifier.padding(vertical = Tokens.Space.m), verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                SettingsCaption(system?.let { stringResource(R.string.settings_ready_system, PhoneReadiness.systemName(context, it.name), it.version) }
                    ?: stringResource(R.string.settings_ready_detecting))
                SettingsCaption(stringResource(R.string.settings_ready_about))
            }
        }
        items(primaryItems, key = { it.id }) { item ->
            val skipped = remember(item.id, revision) { records.skipped(item.id) }
            val requestNotifications = shouldRequestNotificationPermission(item, Build.VERSION.SDK_INT, notificationRequested)
            ReadinessItemCard(
                item = item,
                skipped = skipped,
                requestNotifications = requestNotifications,
                onOpen = { openItem(item, requestNotifications) },
                onToggleSkip = { records.record(item.id, if (skipped) "pending" else "skipped"); revision++ },
            )
        }
        if (deferredItems.isNotEmpty()) {
            item("background-disclosure") {
                ReadinessBackgroundDisclosure(
                    deferredItems = deferredItems,
                    expanded = backgroundExpanded,
                    onToggle = { backgroundExpanded = !backgroundExpanded },
                )
            }
            if (backgroundExpanded) {
                items(deferredItems, key = { it.id }) { item ->
                    val skipped = remember(item.id, revision) { records.skipped(item.id) }
                    ReadinessItemCard(
                        item = item,
                        skipped = skipped,
                        requestNotifications = false,
                        onOpen = { openItem(item, requestNotifications = false) },
                        onToggleSkip = { records.record(item.id, if (skipped) "pending" else "skipped"); revision++ },
                    )
                }
            }
        }
        if (!notificationsOnly) {
            // The hub's computer step says it for the beginner; the per-machine versions stay for older hubs.
            if (mainSteps == null && !backgroundOnly) {
                item { JSectionHeader(stringResource(R.string.settings_section_computers), count = machines.size) }
                if (machines.isEmpty()) item { JEmptyState(stringResource(R.string.settings_ready_no_machines), stringResource(R.string.settings_ready_no_machines_detail)) }
                itemsIndexed(machines) { index, machine ->
                    JGroupItem(GroupPosition.of(index, machines.size)) {
                        val missing = stringResource(R.string.settings_not_provided)
                        JRow(machine.displayName, value = stringResource(if (machine.online) R.string.settings_online else R.string.settings_offline))
                        JRow(stringResource(R.string.settings_ready_row_persona_version), value = machine.nodeVersion ?: missing)
                        JRow(stringResource(R.string.settings_ready_row_terminal), value = machine.herdrVersion ?: missing)
                        JRow("Claude", value = machine.claudeVersion ?: missing)
                        if (machine.nodeMismatch == true) SettingsCaption(stringResource(R.string.settings_ready_node_mismatch), Modifier.padding(Tokens.Space.m))
                    }
                }
                item { Action(stringResource(R.string.settings_ready_skip_machines)) { records.record("machines", "skipped"); revision++; testMessage = R.string.settings_ready_skipped_machines } }
            }
            item { LockScreenTestSection(diagnostics, onCheckSettings = ::refresh) }
            item { Action(stringResource(R.string.settings_ready_skip_lock)) { records.record("lock-test", "skipped"); revision++; testMessage = R.string.settings_ready_skipped_lock } }
            item {
                JCard(Modifier.padding(vertical = Tokens.Space.m), status = Status.Unknown) {
                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                        Text(stringResource(R.string.settings_ready_cellular), style = PersonaTheme.type.headline, color = PersonaTheme.palette.ink)
                        SettingsCaption(stringResource(R.string.settings_ready_cellular_about))
                        FlowRow(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                            Action(stringResource(R.string.settings_ready_cellular_works)) { records.record("cellular-test", "confirmed"); revision++; preferences.edit().putString("cellular-test", CellularTest.Confirmed).apply(); testMessage = R.string.settings_ready_cellular_recorded }
                            Action(stringResource(R.string.settings_ready_skip)) { records.record("cellular-test", "skipped"); revision++; testMessage = R.string.settings_ready_skipped_cellular }
                        }
                    }
                }
            }
            items(listOfNotNull(if (backgroundOnly) null else "machines" to R.string.settings_ready_machines_check, "lock-test" to R.string.settings_lock_test_title, "cellular-test" to R.string.settings_ready_cellular_test)) { (id, title) ->
                val skipped = remember(id, revision) { records.skipped(id) }
                if (skipped) SettingsCaption(stringResource(R.string.settings_ready_skipped_item, stringResource(title)))
            }
            item { Action(stringResource(R.string.settings_diag_title), onClick = onDiagnostics) }
        }
        item {
            Column(Modifier.padding(vertical = Tokens.Space.m), verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
                testMessage?.let { JNotice(stringResource(it)) }
                if (!backgroundOnly) SettingsCaption(stringResource(R.string.settings_ready_skip_note))
                if (!backgroundOnly) FlowRow(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                    Action(stringResource(R.string.settings_ready_skip_rest), enabled = items.isNotEmpty(), onClick = { finish(later = true) })
                    JButton(stringResource(R.string.settings_done), { finish(later = false) }, size = JButtonSize.Small, enabled = items.isNotEmpty())
                }
                footer()
            }
        }
    }
    if (onLater == null) {
        JListPage(title, onBack = onBack, largeTitle = showTitle && onBack == null,
            scrollUnderBottom = notificationsOnly, content = checklist)
    } else CompositionLocalProvider(
        LocalRootBack provides null, LocalRootLeading provides pairingTitleInset, LocalHomeChrome provides null,
    ) {
        JListPage(title, largeTitle = false, actions = { JTextButton(stringResource(R.string.settings_ready_set_up_later), onLater) },
            scrollUnderBottom = false, content = checklist)
    }
    mainHelp?.let { help ->
        ReadinessHelpDialog(help, main?.machine?.name, onDismiss = { mainHelp = null }, onAction = { action ->
            main?.steps?.firstOrNull { it.primaryAction() == action }?.let { mainAction(action, it) }
                ?: run { if (action == ReadinessActionId.ConnectModel) mainAction(action, ReadinessStep(ReadinessStep.MODEL)) }
        }, canConnectModel = onNavigate != null)
    }
}

/** Reuses the settings checklist for the first successful pairing. */
@Composable
fun OnboardingScreen(services: SettingsServices, onDone: () -> Unit) {
    OnboardingContent(services.bound(), onDone)
}

@Composable
private fun OnboardingContent(services: SettingsServices, onDone: () -> Unit) {
    val context = LocalContext.current
    val records = remember(context) { ReadinessRecords(context) }
    // The app stopped during the engine step after pairing: that step comes back before the checklist.
    var engine by rememberSaveable { mutableStateOf(records.enginePending()?.takeIf { services.machines != null }) }
    engine?.let { machine ->
        EngineSelectionScreen(machine, services.sessions, services.machines, pairing = true, onDone = {
            records.enginePending(null); engine = null
        })
        return
    }
    var diagnostics by rememberSaveable { mutableStateOf(false) }
    BackHandler(onBack = onDone)
    ReadinessScreen(services.sessions, services.diagnostics, notificationsOnly = false, showTitle = false,
        onDiagnostics = { diagnostics = true }, onDone = onDone, onBack = null, onLater = onDone,
        readiness = services.readiness.takeUnless { services.demo })
    if (diagnostics) {
        val close = { diagnostics = false }
        JFullScreen(onDismiss = close) { DiagnosticsScreen(services, onBack = close) }
    }
}

/** One of the first group's pages ([page]) while [assistant] is offline: its title and [JAssistantOffline]. */
@Composable
private fun AssistantOfflinePage(page: String, assistant: persona.core.contracts.api.CurrentAssistant, onBack: () -> Unit) {
    val title = when (settingsPageFromInitialPage(page)) {
        SettingsPage.Providers -> R.string.settings_providers_title
        SettingsPage.ModelConfig -> R.string.settings_home_models
        SettingsPage.AgentSettings -> R.string.settings_home_agents
        SettingsPage.Triage -> R.string.settings_triage_title
        SettingsPage.Integrations -> R.string.settings_home_integrations
        SettingsPage.Extensions -> R.string.settings_section_extensions
        SettingsPage.Channels -> R.string.settings_src_channels_title
        SettingsPage.ClaudeCode -> R.string.settings_row_claude
        SettingsPage.Codex -> R.string.settings_row_codex
        SettingsPage.Agy -> R.string.settings_row_agy
        SettingsPage.Mail -> R.string.settings_src_mail_title
        SettingsPage.Feishu -> R.string.settings_src_lark_title
        SettingsPage.FeishuBot -> R.string.settings_feishu_bot_title
        SettingsPage.Sent -> R.string.settings_sent_title
        SettingsPage.KnowledgeSelection -> R.string.settings_knowledge_selection_title
        SettingsPage.StandingAuthorizations -> R.string.settings_standing_title
        else -> if (page == "external-sources") R.string.settings_ext_src_section else R.string.settings_section_connectors
    }
    JListPage(title = stringResource(title), onBack = onBack) { item("offline") { JAssistantOffline(assistant) } }
}
