package persona.feature.inbox

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.layout.SubcomposeLayout
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.rememberTextMeasurer
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Constraints
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import persona.core.moduleapi.SecondaryAction.InboxHandOff
import persona.core.moduleapi.SecondaryAction.InboxStatus
import persona.core.moduleapi.SecondaryPlacementRegion
import persona.core.moduleapi.rememberSecondaryPlacement
import persona.core.contracts.InboxSuggestion
import persona.core.designsystem.*
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon
import persona.core.designsystem.icons.PhIcons
import persona.core.domain.inbox.InboxFollowTarget
import persona.core.domain.inbox.InboxTier
import persona.core.domain.inbox.canCreateInboxPersonalTodo
import persona.core.domain.inbox.canGovernInboxTaskLinks
import persona.core.domain.inbox.supportsInboxPersonalTodos
import persona.core.domain.inbox.supportsTasksInbox
import persona.core.domain.inbox.terminalThreadState
import persona.core.navigation.AppTab
import persona.core.navigation.ChatRoute
import persona.core.navigation.ConversationKind
import persona.core.navigation.Navigator
import persona.core.navigation.TodoDetailRoute
import persona.core.inbox.*

/**
 * An inbox item's detail: source-specific meta and "View original", the current state, the suggestion, ✦ Summary, Recap,
 * then the Handling chain (its three newest entries, all once expanded) and Related. Items with event fields, and legacy
 * chat/mail items whose originals must stay unmounted until an explicit source action, open here ([inboxRowPage]). Record
 * lookup and its loading / missing / failed states belong to the history package.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun InboxEventScreen(
    repository: InboxRepository,
    route: InboxEventRoute,
    navigator: Navigator,
    externalSources: persona.core.contracts.api.ExternalSourcesApi? = null,
) {
    val inbox by repository.snapshot.collectAsStateWithLifecycle()
    val listedRecord = inbox.records.inboxRecord(route.itemId)
    var lookup by remember(route.itemId) { mutableStateOf<InboxItemLookupResult?>(null) }
    var lookupAttempt by remember(route.itemId) { mutableIntStateOf(0) }
    LaunchedEffect(repository, route.itemId, listedRecord, lookupAttempt) {
        if (listedRecord == null) {
            lookup = null
            lookup = readInboxItem(repository, route.itemId)
        } else lookup = null
    }
    val record = listedRecord ?: (lookup as? InboxItemLookupResult.Found)?.record
    val pages = LocalInboxItemPages.current
    val landing = LocalInboxLanding.current
    val feedback = LocalAppFeedback.current
    val res = LocalResources.current
    val scope = rememberCoroutineScope()
    var refreshing by remember { mutableStateOf(false) }
    var markingDone by remember { mutableStateOf(false) }
    var error by remember(route.itemId) { mutableStateOf<String?>(null) }
    var errorSuggestionVersion by remember(route.itemId) { mutableStateOf<Long?>(null) }
    var errorHandOffPhase by remember(route.itemId) { mutableStateOf<HandOffBarPhase?>(null) }
    var stale by rememberSaveable(route.itemId) { mutableStateOf(false) }
    val currentItemId by rememberUpdatedState(route.itemId)
    var lineageRevision by remember(route.itemId) { mutableIntStateOf(0) }
    val open = LocalLarkLinkOpener.current
    val handOff = rememberInboxHandOffBarModel(repository, route.itemId)
    val handOffPhase = handOff?.state?.collectAsStateWithLifecycle()?.value?.phase
    fun setError(message: String?) {
        error = message
        errorSuggestionVersion = if (message == null) null
            else (repository.snapshot.value.records.inboxRecord(route.itemId) ?: record)?.event?.suggestion?.version
        errorHandOffPhase = if (message == null) null else handOff?.state?.value?.phase ?: handOffPhase
    }
    val currentSuggestionVersion = record?.event?.suggestion?.version
    LaunchedEffect(route.itemId, currentSuggestionVersion, handOffPhase) {
        if (error == null) return@LaunchedEffect
        val newSuggestionArrived = currentSuggestionVersion != null && currentSuggestionVersion != errorSuggestionVersion
        val handOffTriggered = handOffPhase != null && handOffPhase != errorHandOffPhase && handOffPhase !is HandOffBarPhase.Idle
        if (newSuggestionArrived || handOffTriggered) {
            error = null
            errorSuggestionVersion = null
            errorHandOffPhase = null
        }
    }
    val composers = rememberReplyComposers(repository)
    var drafting by rememberSaveable(route.itemId) { mutableStateOf(false) }
    val mailAccess = LocalMailAccess.current
    val effectiveDone = record?.let { inboxRecordIsDone(it) } == true
    val draftComposer = if (record != null && !effectiveDone && inboxSupportsDraftReply(record, mailAccess) && record.event.suggestion?.kind != "reply") {
        composers.get(ReplyTarget.Inbox(record.item.id), record.agent?.draft.orEmpty())
    } else null
    fun openHandOff(destination: HandOffDestination) {
        val target = destination.target
        if (target?.kind == HandOffKind.Agent) {
            navigator.navigate(ChatRoute(target.machineId, target.sessionId, ConversationKind.Agent))
        } else {
            val session = destination.session
            if (session != null) navigator.navigate(ChatRoute(session.machineId, session.sessionId, ConversationKind.Assistant))
            else navigator.selectTab(AppTab.Persona)
        }
    }
    val clock = LocalInboxClock.current
    val zone = LocalInboxZone.current
    val nowText = record?.let { inboxNowForRow(it, res, currentLocale, now = clock(), zone = zone, done = effectiveDone) }
    val nowKey = record?.let {
        it.event.now?.takeUnless { key -> effectiveDone && key == "waiting" }
            ?: if (effectiveDone && it.event.doneBy == "superseded") "done_superseded" else null
    }
    val oldMark = record?.let { eventMark(it) }
    val activeFollowTarget = record?.let { inboxActiveFollowTarget(it, effectiveDone) }
    val threadState = record?.connector?.threadState?.let(::terminalThreadState)
    val hubFeatures = LocalHubFeatures.current
    val managerRoster = LocalManagerRoster.current
    val viewerRole by repository.viewerRole.collectAsStateWithLifecycle()
    val tasksInboxAvailable = remember(hubFeatures, managerRoster, record?.manager) {
        supportsTasksInbox(hubFeatures, managerRoster, record?.manager)
    }
    val canGovernTaskLinks = remember(tasksInboxAvailable, viewerRole) {
        canGovernInboxTaskLinks(tasksInboxAvailable = tasksInboxAvailable, viewerRole = viewerRole)
    }
    val personalTodosAvailable = remember(hubFeatures, managerRoster, record?.manager) {
        supportsInboxPersonalTodos(hubFeatures, managerRoster, record?.manager)
    }
    val canAddPersonalTodo = remember(personalTodosAvailable, viewerRole, effectiveDone) {
        canCreateInboxPersonalTodo(
            personalTodosAvailable = personalTodosAvailable,
            viewerRole = viewerRole,
            isDone = effectiveDone,
        )
    }
    val processingAction: (@Composable () -> Unit)? = record?.let { current ->
        inboxProcessingSession(current)?.let { session ->
            {
                JTextButton(stringResource(R.string.inbox_event_processing_chat), onClick = {
                    navigator.navigate(inboxConversationRoute(session.machineId, session.sessionId, current.item.id))
                })
            }
        }
    }
    val sayAction: (@Composable () -> Unit)? = record?.takeIf { !effectiveDone && it.event.suggestion == null }?.let { current ->
        val capturedRouteId = route.itemId
        { InboxSayAction(repository, current, oldMark,
            onStale = { if (currentItemId == capturedRouteId) stale = it },
            actionScope = scope,
            onError = { if (currentItemId == capturedRouteId) setError(it) },
            isRouteActive = { currentItemId == capturedRouteId }) }
    }
    val stateActions: (@Composable () -> Unit)? = if (sayAction == null) processingAction else ({
        FlowRow {
            processingAction?.invoke()
            sayAction.invoke()
        }
    })
    fun go(target: ChainTarget) {
        val shown = record ?: return
        when (target) {
            is ChainTarget.Page -> navigator.navigate(target.key)
            ChainTarget.Source -> navigator.navigate(pages.open(shown))
            is ChainTarget.Url -> open?.invoke(target.url, inbox.contentSource)
            // Another item's chain opens it from outside the list: a list beside it moves to it (#9053).
            is ChainTarget.Item -> navigator.navigate(inbox.records.firstOrNull { it.item.id == target.id }
                ?.let { inboxRowPage(it, pages).also { page -> landing?.landBeside(it, page) } } ?: InboxEventRoute(target.id))
            ChainTarget.Inline, ChainTarget.None -> Unit
        }
    }
    val placement = rememberSecondaryPlacement(SecondaryPlacementRegion.InboxDetail)
    var revealHandOff by rememberSaveable(route.itemId) { mutableStateOf(false) }
    val canHandOff = handOff != null && (!effectiveDone || listedRecord == null)
    val handOffShown = placement.pinned(InboxHandOff) || placement.more(InboxHandOff) && revealHandOff
    val detailActions = placement.order(listOf(InboxStatus, InboxHandOff))
    val statusLabel = stringResource(if (effectiveDone) R.string.inbox_move_back else R.string.inbox_done)
    val handOffLabel = stringResource(R.string.inbox_hand_to_ai)
    val changeStatus: () -> Unit = {
        if (record != null) {
            markingDone = true
            val capturedRouteId = route.itemId
            scope.launch {
                try { repository.setDone(record.item.id, !effectiveDone); if (currentItemId == capturedRouteId) setError(null); navigator.back() }
                catch (e: CancellationException) { throw e }
                catch (e: Exception) { if (currentItemId == capturedRouteId && feedback?.failure(e, operation = true) != true) setError(res.getString(R.string.inbox_failed_retry)) }
                finally { markingDone = false }
            }
        }
    }
    JListPage(
        title = record?.item?.title?.takeIf { it.isNotBlank() } ?: stringResource(R.string.inbox_item),
        onBack = navigator::back, largeTitle = false, refreshing = refreshing,
        onRefresh = {
            scope.launch {
                refreshing = true
                try {
                    repository.refreshNow()
                    setError(null)
                    if (record == null) lookupAttempt++
                } catch (e: CancellationException) { throw e } catch (_: Exception) { } finally { refreshing = false }
            }
        },
        actions = {
            if (record != null && placement.pinned(InboxStatus)) {
                JIconButton(PersonaIcons.success, statusLabel, changeStatus, enabled = !markingDone)
            }
            InboxDetailMore(detailActions.filter(placement::more).mapNotNull { action ->
                when (action) {
                    InboxStatus -> record?.let { JAction(statusLabel, PersonaIcons.success, enabled = !markingDone, onClick = changeStatus) }
                    InboxHandOff -> if (canHandOff) JAction(handOffLabel, PersonaIcons.agentChat, checked = revealHandOff) {
                        revealHandOff = !revealHandOff
                    } else null
                    else -> null
                }
            })
            if (record != null) InboxSameMatterMenu(
                repository = repository,
                record = record,
                onLinked = { lineageRevision++ },
                externalSources = externalSources,
                onFolderMoved = { if (listedRecord == null) lookupAttempt++ },
            )
        },
        bottomBar = if (record == null || handOff == null) null else ({
            InboxHandOffBar(
                repository = repository,
                model = handOff,
                record = record,
                newAgent = record?.let { item -> { navigator.navigate(newAgentForInbox(item, handOff.state.value.input)) } },
                // A completed item opened from history can still be handed off; live Done rows stay read-only.
                enabled = canHandOff,
                offerHandOff = handOffShown,
                onDraftReply = if (draftComposer != null) ({ setError(null); drafting = true }) else null,
                onOpen = { destination -> setError(null); openHandOff(destination) },
            )
        }),
    ) {
        if (record == null) {
            when (val result = lookup) {
                null -> item("event-loading") { JLoading(text = stringResource(R.string.inbox_loading)) }
                is InboxItemLookupResult.Failed -> item("event-failed") {
                    JNotice(stringResource(R.string.inbox_refresh_failed), actionLabel = stringResource(R.string.inbox_retry),
                        onAction = { lookupAttempt++ })
                }
                InboxItemLookupResult.Missing -> item("event-missing") { StatusText(stringResource(R.string.inbox_item_missing)) }
                is InboxItemLookupResult.Found -> Unit
            }
            return@JListPage
        }
        item("event-source") {
            val translated = rememberItemTranslation(record)
            val meta = inboxRowThirdLine(record, res, translated?.preview?.ifBlank { null })
            Column(Modifier.fillMaxWidth().padding(bottom = Tokens.Space.s), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                    if (meta.isNotBlank()) Text(meta, Modifier.weight(1f), style = PersonaTheme.type.caption,
                        color = PersonaTheme.palette.ink3, maxLines = 2, overflow = TextOverflow.Ellipsis)
                    else Spacer(Modifier.weight(1f))
                    threadState?.let { JTag(stringResource(inboxThreadStateLabelRes(it))) }
                    JTextButton(stringResource(R.string.inbox_event_view_source), { navigator.navigate(pages.open(record)) }, icon = PhIcons.ArrowSquareOut)
                }
                record.item.folder?.takeIf { it.isNotEmpty() }?.let { folderPath ->
                    InboxRowFolderBadge(folderPath)
                }
            }
        }
        // A suggested reply to a mail cannot be sent while the hub's mail module is off (#15995): it is not offered.
        val suggestion = record.event.suggestion?.takeUnless { it.kind == "reply" && !mailAccess.offersReply(record) }
        if (nowText != null) item("event-state") {
            EventStateLine(EventMark.Now(nowText, inboxNowStatus(nowKey), problem = nowKey == "failed",
                key = nowKey), Modifier.padding(bottom = Tokens.Space.s), stateActions)
        } else if (oldMark != null && oldMark !is EventMark.Suggests) item("event-state") {
            EventStateLine(oldMark, Modifier.padding(bottom = Tokens.Space.s), stateActions)
        } else item("event-state") {
            EventFallbackState(record, Modifier.padding(bottom = Tokens.Space.s), stateActions)
        }
        val stateLineShowsWaiting = nowText != null && nowKey == "waiting"
        activeFollowTarget?.takeIf { it is InboxFollowTarget.Task || !stateLineShowsWaiting }?.let { target ->
            item("event-follow-target") {
                InboxActiveFollowCard(
                    record = record,
                    target = target,
                    stateLineShowsWaiting = stateLineShowsWaiting,
                    onOpenTask = { taskId -> navigator.navigate(TodoDetailRoute(taskId)) },
                    modifier = Modifier.padding(bottom = Tokens.Space.s),
                )
            }
        }
        record.item.summary?.takeIf { it.isNotBlank() }?.let { summary ->
            item("event-summary") {
                Row(Modifier.fillMaxWidth().padding(bottom = Tokens.Space.s), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                    JIcon(PersonaIcons.ai, null, size = Tokens.Space.m, tint = PersonaTheme.palette.accent, decorative = true)
                    Text(summary, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink)
                }
            }
        }
        // "Suggestion updated" stays over the new suggestion until the user answers again (the card is drawn anew for it).
        if (stale && !effectiveDone) item("event-stale") {
            JNotice(stringResource(R.string.inbox_suggestion_stale), Modifier.padding(bottom = Tokens.Space.s), icon = PhIcons.ArrowsClockwise)
        }
        if (suggestion != null && !effectiveDone) item("event-suggestion:${record.item.id}:${suggestion.version}") {
            val capturedRouteId = route.itemId
            SuggestionCard(repository, record.item.id, suggestion, Modifier.padding(bottom = Tokens.Space.s),
                needsYou = record.item.needsYou,
                eligibleForSenders = record.isEligibleForInboxSenders && suggestion.kind == "reply",
                onStale = { if (currentItemId == capturedRouteId) stale = it },
                actionScope = scope,
                onError = { if (currentItemId == capturedRouteId) setError(it) },
                isRouteActive = { currentItemId == capturedRouteId })
        }
        error?.let { message -> item("event-error") { StatusText(message, isError = true) } }
        record.event.recap?.let { recap ->
            item("event-recap") {
                JCard(Modifier.padding(bottom = Tokens.Space.s)) {
                    Text(stringResource(R.string.inbox_event_recap), style = PersonaTheme.type.headline, color = PersonaTheme.palette.ink)
                    Spacer(Modifier.padding(top = Tokens.Space.xs))
                    Text(recap, style = PersonaTheme.type.body, color = PersonaTheme.palette.ink)
                }
            }
        }
        val showTaskWorkflowSection = record.event.linkedTasks.isNotEmpty() ||
            record.event.linkedPersonalTodos.isNotEmpty() ||
            canGovernTaskLinks ||
            canAddPersonalTodo
        if (showTaskWorkflowSection) {
            item("event-task-links") {
                val capturedRouteId = route.itemId
                InboxTaskLinksSection(
                    record = record,
                    repository = repository,
                    navigator = navigator,
                    canGovern = canGovernTaskLinks,
                    actionScope = scope,
                    onError = { if (currentItemId == capturedRouteId) setError(it) },
                    onMutated = { if (listedRecord == null) lookupAttempt++ },
                    isRouteActive = { currentItemId == capturedRouteId },
                    modifier = Modifier.padding(bottom = Tokens.Space.s),
                    canAddPersonalTodo = canAddPersonalTodo,
                    personalTodosAvailable = personalTodosAvailable,
                )
            }
        }
        eventChain(record, inbox.sessions, inbox.mutes, ::go)
        item("event-line") { InboxLineSection(repository, record, navigator, reload = lineageRevision) }
        if (record.event.related.isNotEmpty()) {
            item("event-related-header") { JSectionHeader(stringResource(R.string.inbox_event_related), count = record.event.related.size) }
            itemsIndexed(record.event.related, key = { _, it -> "event-related:${it.id}" }) { index, related ->
                JGroupItem(GroupPosition.of(index, record.event.related.size)) {
                    JRow(related.title.ifBlank { related.id },
                        leadingIcon = if (related.source == "mail") PhIcons.EnvelopeSimple else PhIcons.ChatCircleDots,
                        onClick = { go(ChainTarget.Item(related.id)) })
                }
            }
        }
        item("event-end") { Spacer(Modifier.padding(top = Tokens.Space.xxl)) }
    }
    if (drafting && record != null && draftComposer != null) {
        InboxDraftSheet(repository, record, draftComposer, navigator, onDismiss = { drafting = false; setError(null) })
    }
}

/** The page's first tag: the section the event is in (In progress says who is on it), none for a done one. */
@Composable
private fun eventTag(record: InboxRecord): Pair<String, Status?>? {
    val item = record.item
    // The manager filed it (looked and found nothing for the user): it says so rather than a bare Done.
    if (inboxRecordIsDone(record)) {
        return stringResource(
            when {
                record.event.doneBy == "superseded" || record.event.now == "done_superseded" -> R.string.inbox_now_done_superseded
                record.event.doneBy == "aged_out" || record.event.now == "done_aged_out" -> R.string.inbox_now_done_aged_out
                record.event.doneBy == "manager" -> R.string.inbox_done_by_manager
                else -> R.string.inbox_done
            },
        ) to null
    }
    return when (item.section) {
        "working" -> stringResource(R.string.inbox_section_working) to Status.Working
        InboxTier.Action.wire -> stringResource(R.string.inbox_bay_needs_you) to Status.NeedsYou
        InboxTier.Fyi.wire -> inboxTierTitle(InboxTier.Fyi) to null
        InboxTier.Noise.wire -> inboxTierTitle(InboxTier.Noise) to null
        else -> null
    }
}

/** A state line even for an older hub's suggestion, tier-only or done item: reuse the page's existing words. */
@Composable
private fun EventFallbackState(record: InboxRecord, modifier: Modifier = Modifier, action: (@Composable () -> Unit)? = null) {
    val (word, status) = eventTag(record) ?: return
    JInlineStatus(word, modifier, tone = when (status) {
        Status.Working -> InlineTone.Busy
        Status.NeedsYou -> InlineTone.Caution
        else -> InlineTone.Done
    }, action = action)
}

/** Where the processing stands, as one line: who is on it, "AI is preparing a suggestion", or that it failed. */
@Composable
internal fun EventStateLine(mark: EventMark, modifier: Modifier = Modifier, action: (@Composable () -> Unit)? = null) {
    when (mark) {
        is EventMark.Working -> AdaptiveEventStateLine(stringResource(mark.word), modifier, InlineTone.Busy, action = action)
        EventMark.Preparing -> AdaptiveEventStateLine(stringResource(R.string.inbox_handling_preparing), modifier,
            InlineTone.Busy, action = action)
        is EventMark.Failed -> AdaptiveEventStateLine(mark.reason?.let { stringResource(R.string.inbox_handling_failed_reason, it) }
            ?: stringResource(R.string.inbox_handling_failed), modifier, InlineTone.Failed, action = action)
        is EventMark.Suggests -> Unit
        is EventMark.Now -> {
            val icon = inboxNowIcon(mark.key)
            AdaptiveEventStateLine(mark.text, modifier, icon.tone, icon.icon, action)
        }
    }
}

/** Keep the existing inline status while its whole sentence and actions fit; otherwise give the actions the next line. */
@Composable
private fun AdaptiveEventStateLine(
    text: String,
    modifier: Modifier = Modifier,
    tone: InlineTone,
    icon: PhIcon? = null,
    action: (@Composable () -> Unit)? = null,
) {
    if (action == null) {
        JInlineStatus(text, modifier, tone = tone, icon = icon, maxLines = Int.MAX_VALUE)
        return
    }
    val textMeasurer = rememberTextMeasurer()
    val textStyle = PersonaTheme.type.caption
    var actionWidth by remember(text, LocalDensity.current) { mutableIntStateOf(0) }
    // Keep the widest real measurement: actions that wrap must not make the inline / stacked choice oscillate.
    val measuredAction: @Composable () -> Unit = {
        Box(Modifier.onSizeChanged { actionWidth = maxOf(actionWidth, it.width) }) { action() }
    }
    SubcomposeLayout(modifier) { constraints ->
        val textWidth = textMeasurer.measure(AnnotatedString(text), style = textStyle, maxLines = 1, softWrap = false).size.width
        // Probe only the icon, spacing and padding; the real sentence and actions enter semantics exactly once.
        val chromeWidth = subcompose("event-state-chrome-width") {
            JInlineStatus("", Modifier.width(IntrinsicSize.Max), tone = tone, icon = icon, action = { Spacer(Modifier) })
        }.single().measure(constraints.copy(minWidth = 0, maxWidth = Constraints.Infinity)).width
        val stacked = chromeWidth + textWidth + actionWidth > constraints.maxWidth
        val content = subcompose("event-state-content") {
            if (!stacked) {
                JInlineStatus(text, Modifier.fillMaxWidth(), tone = tone, icon = icon, action = measuredAction)
            } else {
                val palette = PersonaTheme.palette
                val ink = when (tone) {
                    InlineTone.Busy -> palette.ink2
                    InlineTone.Caution -> palette.cautionText
                    InlineTone.Failed -> palette.danger.text
                    InlineTone.Done -> palette.done.text
                }
                Column(Modifier.fillMaxWidth().clip(PersonaTheme.shapes.controlShape)
                    .background(PersonaTheme.palette.statusSurface)) {
                    Row(Modifier.fillMaxWidth().semantics(mergeDescendants = true) {}
                        .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                        when {
                            icon != null -> JIcon(icon, null, size = Tokens.Space.l, tint = ink)
                            tone == InlineTone.Busy -> JSpinner(Modifier.size(Tokens.Size.markS), color = ink,
                                stroke = SpinnerTokens.compactStroke)
                            tone == InlineTone.Caution -> JIcon(PhIcons.Warning, null, size = Tokens.Space.Standard.l,
                                tint = palette.caution)
                            tone == InlineTone.Failed -> JIcon(PhIcons.WarningCircle, null, size = Tokens.Space.Standard.l,
                                tint = palette.danger.dot)
                            tone == InlineTone.Done -> JIcon(PersonaIcons.success, null, size = Tokens.Space.Standard.l,
                                tint = palette.positive)
                        }
                        Text(text, Modifier.weight(1f), style = textStyle, color = ink)
                    }
                    Row(Modifier.fillMaxWidth().padding(horizontal = Tokens.Space.m).padding(bottom = Tokens.Space.xs),
                        horizontalArrangement = Arrangement.End) { measuredAction() }
                }
            }
        }.single().measure(constraints)
        layout(content.width, content.height) { content.place(0, 0) }
    }
}

/** A row's event line under its preview: the suggestion's kind and first line, or where the processing stands. */
@Composable
internal fun EventRowMark(mark: EventMark) {
    val palette = PersonaTheme.palette
    when (mark) {
        is EventMark.Suggests -> Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            JIcon(PhIcons.Sparkle, null, size = Tokens.Space.m, tint = palette.accent, decorative = true)
            Text(stringResource(R.string.inbox_suggestion_row, stringResource(mark.kind), mark.line), style = PersonaTheme.type.caption,
                color = palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
        }
        is EventMark.Working -> JStateLabel(stringResource(mark.word), Status.Working)
        EventMark.Preparing -> JStateLabel(stringResource(R.string.inbox_handling_preparing), Status.Working)
        is EventMark.Failed -> JStateLabel(stringResource(R.string.inbox_handling_failed), Status.NeedsYou, problem = true)
        is EventMark.Now -> Unit
    }
}

/**
 * The suggestion and its buttons. Edit opens [SuggestionEditor]; a stale suggestion (the hub has a newer one) says
 * "Suggestion updated" and the page redraws from the item the hub answers with. A retry of the same answer keeps its client id.
 */
@Composable
internal fun SuggestionCard(repository: InboxRepository, itemId: String, suggestion: InboxSuggestion, modifier: Modifier = Modifier,
    /** In Needs you the card is marked as the user's to decide; a conclusion in FYI is just read. */
    needsYou: Boolean = true,
    /** True for open IM reply suggestions eligible for `GET /api/v1/inbox/{id}/senders`. */
    eligibleForSenders: Boolean = false,
    /** True when the answer found a newer suggestion (the page says "Suggestion updated"), false when the user answers again. */
    onStale: (Boolean) -> Unit = {},
    /** Host scope that outlives this card so error feedback still runs when an error payload clears or files the item. */
    actionScope: CoroutineScope = rememberCoroutineScope(),
    /** Optional page-level error slot shown even after the card unmounts (e.g. `502 assistant_in_doubt` or `409 inbox_item_done`). */
    onError: ((String?) -> Unit)? = null,
    /** False once the host screen has switched to a different item (e.g. Tablet detail switch), suppressing stale UI/toast side effects. */
    isRouteActive: () -> Boolean = { true },
) {
    val palette = PersonaTheme.palette
    val feedback = LocalAppFeedback.current
    val res = LocalResources.current
    val buttons = suggestionButtons(suggestion)
    val senders = rememberInboxSenders(repository, itemId, suggestion.version, enabled = eligibleForSenders)
    val senderSelection = senders.selection
    var busy by remember(itemId, suggestion.version) { mutableStateOf<SuggestionAction?>(null) }
    var editing by rememberSaveable(itemId, suggestion.version) { mutableStateOf(false) }
    var notice by remember(itemId, suggestion.version) { mutableStateOf<String?>(null) }
    var last by remember(itemId, suggestion.version) { mutableStateOf<SuggestionRequest?>(null) }
    fun act(action: SuggestionAction, text: String?) {
        if (busy != null) return
        if (action == SuggestionAction.Confirm && !senderSelection.canSend) return
        val chosenSender = if (action == SuggestionAction.Confirm && senderSelection.hasOptions) senderSelection.effectiveKey else null
        val request = last?.takeIf {
            it.itemId == itemId && it.version == suggestion.version &&
                it.action == action && it.text == text && it.selectedSender == chosenSender
        } ?: SuggestionRequest(itemId, suggestion.version, action, text, selectedSender = chosenSender)
        last = request
        busy = action
        notice = null
        onError?.invoke(null)
        onStale(false)
        actionScope.launch {
            try {
                val outcome = repository.actOnSuggestion(request)
                if (!isRouteActive()) return@launch
                editing = false
                notice = null
                onError?.invoke(null)
                onStale(outcome == SuggestionOutcome.Stale)
            } catch (e: CancellationException) { throw e }
            catch (e: Exception) {
                if (!isRouteActive()) return@launch
                val latest = repository.snapshot.value.records.inboxRecord(itemId)
                val cardGone = latest != null && (latest.item.isDone || latest.event.suggestion?.version != suggestion.version)
                if (cardGone) editing = false
                if (action == SuggestionAction.Confirm && isInboxSenderInvalidation(e, chosenSender != null)) {
                    last = null
                    senders.refreshAfterInvalidation()
                    val refreshed = res.getString(R.string.inbox_sender_refreshed_notice)
                    if (cardGone && onError != null) onError(refreshed) else notice = refreshed
                } else {
                    val handled = feedback?.failure(e, operation = true) == true
                    if (cardGone || !handled) {
                        val message = operationFeedback(e).text.resolve(res)
                        if (cardGone && onError != null) onError(message)
                        else if (!handled) notice = message
                    }
                }
            }
            finally { if (isRouteActive()) busy = null }
        }
    }
    JCard(modifier, status = if (needsYou) Status.NeedsYou else null) {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            JIcon(PhIcons.Sparkle, null, size = Tokens.Space.l, tint = palette.accent, decorative = true)
            Text(stringResource(suggestionKindLabel(suggestion)), style = PersonaTheme.type.caption, color = palette.ink2, maxLines = 1)
        }
        suggestion.replyPublisher?.let {
            Spacer(Modifier.padding(top = Tokens.Space.xs))
            Text(stringResource(R.string.inbox_suggestion_reply_publisher, it), style = PersonaTheme.type.caption,
                color = palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
        }
        Spacer(Modifier.padding(top = Tokens.Space.xs))
        Text(suggestion.text, style = PersonaTheme.type.body, color = palette.ink)
        suggestion.note?.takeIf { it.isNotBlank() }?.let {
            Spacer(Modifier.padding(top = Tokens.Space.xs))
            Text(stringResource(R.string.inbox_suggestion_note, it), style = PersonaTheme.type.caption, color = palette.ink3)
        }
        if (senderSelection.hasOptions || senderSelection.loading) {
            Spacer(Modifier.padding(top = Tokens.Space.s))
            OutboundSenderPicker(senders, enabled = busy == null)
        }
        notice?.let { JNotice(it, Modifier.padding(top = Tokens.Space.s), status = Status.NeedsYou) }
        Spacer(Modifier.padding(top = Tokens.Space.s))
        Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            JButton(stringResource(buttons.confirm), { act(SuggestionAction.Confirm, null) }, Modifier.weight(1f), size = JButtonSize.Small,
                enabled = busy == null && senderSelection.canSend, loading = busy == SuggestionAction.Confirm)
            if (buttons.editable) JButton(stringResource(R.string.inbox_suggestion_edit), { notice = null; editing = true }, Modifier.weight(1f),
                kind = JButtonKind.Secondary, size = JButtonSize.Small, enabled = busy == null)
            JButton(stringResource(R.string.inbox_suggestion_reject), { act(SuggestionAction.Reject, null) }, Modifier.weight(1f),
                kind = JButtonKind.Quiet, size = JButtonSize.Small, enabled = busy == null, loading = busy == SuggestionAction.Reject)
        }
    }
    if (editing) SuggestionEditor(itemId, suggestion, buttons, senders, busy, notice = notice,
        onConfirm = { text -> act(SuggestionAction.Confirm, confirmText(suggestion, text)) },
        onInstruct = { words -> act(SuggestionAction.Instruct, words.trim()) },
        onDismiss = { if (busy == null) { editing = false; notice = null } })
}

/** Edit: the suggestion's text to change and confirm, or "Say something" to tell the processing conversation instead. */
@Composable
private fun SuggestionEditor(
    itemId: String,
    suggestion: InboxSuggestion,
    buttons: SuggestionButtons,
    senders: OutboundSenderPickerState,
    busy: SuggestionAction?,
    notice: String? = null,
    onConfirm: (String) -> Unit,
    onInstruct: (String) -> Unit,
    onDismiss: () -> Unit,
) {
    var text by rememberSaveable(itemId, suggestion.version) { mutableStateOf(suggestion.text) }
    var words by rememberSaveable(itemId, suggestion.version) { mutableStateOf("") }
    val senderSelection = senders.selection
    JSheet(onDismiss = onDismiss, title = stringResource(R.string.inbox_suggestion_editor_title), dismissible = busy == null, scrollable = true) {
        Column(Modifier.fillMaxWidth().imePadding(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
            if (senderSelection.hasOptions || senderSelection.loading) OutboundSenderPicker(senders, enabled = busy == null)
            JTextField(text, { text = it }, Modifier.fillMaxWidth(), label = stringResource(suggestionKindLabel(suggestion)), minLines = 3, maxLines = 10)
            notice?.let { JNotice(it, status = Status.NeedsYou) }
            JButton(stringResource(buttons.confirm), { onConfirm(text) }, Modifier.fillMaxWidth(), size = JButtonSize.Medium,
                enabled = busy == null && text.isNotBlank() && senderSelection.canSend, loading = busy == SuggestionAction.Confirm)
            JDivider()
            JTextField(words, { words = it }, Modifier.fillMaxWidth(), label = stringResource(R.string.inbox_suggestion_say),
                placeholder = stringResource(R.string.inbox_suggestion_say_hint), minLines = 2)
            JButton(stringResource(R.string.inbox_suggestion_say_send), { onInstruct(words) }, Modifier.fillMaxWidth(), kind = JButtonKind.Secondary,
                size = JButtonSize.Medium, enabled = busy == null && words.isNotBlank(), loading = busy == SuggestionAction.Instruct)
        }
    }
}
