package persona.core.hub

import java.io.IOException
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.async
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.serialization.SerializationException
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody.Companion.toRequestBody
import persona.core.contracts.JsonCodec
import persona.core.contracts.SavedPromptsEvent
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEdit
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementEditor
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementEntryPresentationFeature
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.UIPlacementsChangedEvent
import persona.core.contracts.UIPlacementsFeature
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.SocketHello
import persona.core.contracts.generated.UIPlacementAdoptRecommendation
import persona.core.contracts.generated.UIPlacementClearOverride
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementManagerID
import persona.core.contracts.generated.UIPlacementOwnerKind
import persona.core.contracts.generated.UIPlacementOwnerRef
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementReceipt
import persona.core.contracts.generated.UIPlacementRejectCode
import persona.core.contracts.generated.UIPlacementRejection
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementSetEntryVariant
import persona.core.contracts.generated.UIPlacementSetSlot

/** One pairing's public or assistant-private layout. Each reader owns its own state, invalidations and writes. */
class UIPlacementsReader internal constructor(
    scope: CoroutineScope,
    private val connection: HubConnection,
    private val assistant: StateFlow<AssistantManagerChoice.Choice>?,
    private val write: suspend (SocketHello, UIPlacementOwnerRef, UIPlacementPatch) -> UIPlacementReceipt,
    private val read: suspend (SocketHello, UIPlacementOwnerRef) -> UIPlacementSnapshot?,
) : UIPlacementEditor {
    constructor(
        scope: CoroutineScope,
        connection: OkHttpHubConnection,
        assistant: StateFlow<AssistantManagerChoice.Choice>? = null,
    ) : this(
        scope, connection, assistant,
        { socket, owner, patch -> connection.placementRequest(socket, owner, patch) },
        { socket, owner -> connection.placementRequest<UIPlacementSnapshot>(socket, owner) },
    )

    private data class Source(val socket: SocketHello?, val assistant: AssistantManagerChoice.Choice?)

    private val cache = mutableMapOf<UIPlacementOwnerRef, UIPlacementSnapshot>()
    private val active = MutableStateFlow<Session?>(null)
    private val editor = MutableStateFlow(UIPlacementEditorState())
    override val state = editor.asStateFlow()

    init {
        scope.launch {
            val sources = assistant?.let { combine(connection.currentHello, it, ::Source) }
                ?: connection.currentHello.map { Source(it, null) }
            sources.collectLatest { source ->
                if (!source.isCurrent()) return@collectLatest
                val (socket, choice) = source
                val publicOwner = socket?.hello?.uiPlacementsOwner?.takeIf {
                    !socket.hello.readOnly && it.kind == UIPlacementOwnerKind.HubPublic &&
                        it.hubScope.isNotBlank() && it.hubScope == socket.hello.hubId && it.managerId.raw.isNotBlank()
                }
                val owner = if (choice == null) publicOwner else
                    choice.hubId?.takeIf { it.isNotBlank() && it == socket?.hello?.hubId }
                        ?.let { UIPlacementOwnerRef(UIPlacementOwnerKind.AssistantPrivate, it, UIPlacementManagerID(choice.shown)) }
                // The owner announcement also identifies a Hub with placement routes when its public Manager is offline.
                val privateRoute = choice != null && publicOwner != null
                val access = when {
                    socket == null -> UIPlacementAccess.Unavailable
                    socket.hello.readOnly -> UIPlacementAccess.ReadOnly
                    UIPlacementsFeature !in socket.hello.features && !privateRoute ->
                        if (publicOwner == null) UIPlacementAccess.Unsupported else UIPlacementAccess.Unavailable
                    owner == null -> UIPlacementAccess.Unavailable
                    else -> UIPlacementAccess.Loading
                }
                editor.value = UIPlacementEditorState(owner?.let(cache::get), access, choice)
                if (socket == null || owner == null || access != UIPlacementAccess.Loading) return@collectLatest

                coroutineScope {
                    val session = Session(this, socket, owner, source)
                    active.value = session
                    launch(start = CoroutineStart.UNDISPATCHED) {
                        connection.events.collect { event ->
                            when (event) {
                                is UIPlacementsChangedEvent -> {
                                    val hint = event.invalidation
                                    if (hint.owner == owner && hint.revision.raw.isNotBlank() && hint.scopes.isNotEmpty()) {
                                        val _ = session.refreshes.trySend(hint.revision)
                                    }
                                }
                                is SavedPromptsEvent -> if (choice?.owns(event.manager) == true) {
                                    val _ = session.refreshes.trySend(null)
                                }
                                else -> Unit
                            }
                        }
                    }
                    try {
                        session.load(null)
                        // Hints that arrive during a request are checked against its canonical reply.
                        for (revision in session.refreshes) session.load(revision)
                    } finally {
                        active.value = null
                        session.refreshes.cancel()
                    }
                }
            }
        }
    }

    private fun Source.isCurrent() = socket == connection.currentHello.value && assistant == this@UIPlacementsReader.assistant?.value

    override fun refresh() {
        val session = active.value
        if (session != null) {
            val _ = session.refreshes.trySend(null)
        } else if (state.value.access == UIPlacementAccess.Unavailable) {
            connection.reconnect()
        }
    }

    override suspend fun edit(preview: UIPlacementSnapshot, change: UIPlacementEdit): UIPlacementEditResult {
        val session = active.value ?: return UIPlacementEditResult.Unavailable
        // An edit survives closing Settings. A socket or assistant change retires its request and response.
        return try {
            session.scope.async { session.save(preview, change) }.await()
        } catch (_: CancellationException) {
            currentCoroutineContext().ensureActive()
            UIPlacementEditResult.Unavailable
        }
    }

    private inner class Session(
        val scope: CoroutineScope,
        private val socket: SocketHello,
        private val owner: UIPlacementOwnerRef,
        private val source: Source,
    ) {
        val refreshes = Channel<UIPlacementRevision?>(Channel.CONFLATED)
        private val requests = Mutex()
        private val current get() = source.isCurrent()

        suspend fun load(hint: UIPlacementRevision?) = requests.withLock {
            if (!current) return@withLock
            val shown = state.value
            if (shown.access == UIPlacementAccess.Ready && hint != null && hint == shown.snapshot?.layout?.revision) return@withLock
            if (shown.access == UIPlacementAccess.Unavailable) editor.value = shown.copy(access = UIPlacementAccess.Loading)
            readLatest()
        }

        suspend fun save(preview: UIPlacementSnapshot, change: UIPlacementEdit): UIPlacementEditResult = requests.withLock {
            val shown = state.value
            if (!current || shown.access != UIPlacementAccess.Ready) return@withLock UIPlacementEditResult.Unavailable
            if (shown.snapshot !== preview) return@withLock UIPlacementEditResult.Conflict
            val patch = change.patch(preview)
            if (!preview.entryPresentation && patch.requiresEntryPresentation()) return@withLock UIPlacementEditResult.Unavailable
            editor.value = shown.copy(access = UIPlacementAccess.Saving)
            val result = try {
                val receipt = write(socket, owner, patch)
                // The receipt is authoritative for both the new revision and the revision-bound undo marker. An
                // absent marker (older Hub or a consumed/stale undo) decodes to null and clears the preview's marker.
                val acceptedSnapshot = preview.copy(
                    layout = receipt.layout,
                    protectedUndo = receipt.protectedUndo,
                )
                if (accept(acceptedSnapshot)) UIPlacementEditResult.Saved else UIPlacementEditResult.Failed
            } catch (failure: IOException) {
                (failure as? HubFailure).layoutEditResult()
            } catch (_: SerializationException) {
                UIPlacementEditResult.Failed
            }
            if (!current) return@withLock UIPlacementEditResult.Unavailable
            when (result) {
                UIPlacementEditResult.Saved -> Unit
                UIPlacementEditResult.Unavailable -> unavailable()
                // The edit may have raced another writer or lost its receipt. Re-read once and leave the choice to the user.
                UIPlacementEditResult.Conflict, UIPlacementEditResult.Failed -> readLatest()
            }
            result
        }

        private suspend fun readLatest() {
            val loaded = try {
                read(socket, owner)?.copy(entryPresentation = socket.entryPresentation(owner))
            } catch (failure: IOException) {
                if ((failure as? HubFailure)?.status == 404 && current) {
                    editor.value = UIPlacementEditorState(access = UIPlacementAccess.Unsupported, assistant = source.assistant)
                    return
                }
                null
            } catch (_: SerializationException) {
                null
            }
            if (!accept(loaded) && current) unavailable()
        }

        private fun accept(loaded: UIPlacementSnapshot?): Boolean {
            if (!current || loaded?.layout?.owner != owner || loaded.layout.revision.raw.isBlank()) return false
            if (source.assistant == null) cache[owner] = loaded
            editor.value = UIPlacementEditorState(loaded, UIPlacementAccess.Ready, source.assistant)
            return true
        }

        private fun unavailable() {
            editor.value = state.value.copy(access = UIPlacementAccess.Unavailable)
        }
    }
}

private fun HubFailure?.layoutEditResult(): UIPlacementEditResult {
    val rejection = this?.body?.let { body ->
        runCatching { JsonCodec.decodeFromString<UIPlacementRejection>(body) }.getOrNull()
    }
    val code = rejection?.code
    return when {
        this?.status == 503 -> UIPlacementEditResult.Unavailable
        // reread is the server's explicit instruction to replace the local preview with the newest state. The
        // protected undo reports it on every revision mismatch; the save loop then reads once and never replays.
        rejection?.reread == true || this?.status == 409 ||
            code == UIPlacementRejectCode.RevisionConflict ||
            code == UIPlacementRejectCode.RecommendationConflict -> UIPlacementEditResult.Conflict
        else -> UIPlacementEditResult.Failed
    }
}

private fun SocketHello.entryPresentation(owner: UIPlacementOwnerRef) =
    owner.kind == UIPlacementOwnerKind.HubPublic && UIPlacementsFeature in hello.features && UIPlacementEntryPresentationFeature in hello.features

private fun UIPlacementPatch.requiresEntryPresentation() = operations.any { operation ->
    when (operation) {
        is UIPlacementSetSlot, is UIPlacementSetEntryVariant -> true
        is UIPlacementClearOverride -> operation.leaf.isPresentation()
        is UIPlacementAdoptRecommendation -> operation.confirmed.any { it.leaf.isPresentation() }
        else -> false
    }
}

private fun UIPlacementLeaf.isPresentation() = this == UIPlacementLeaf.Slot || this == UIPlacementLeaf.EntryVariant

private suspend inline fun <reified T> OkHttpHubConnection.placementRequest(
    socket: SocketHello,
    owner: UIPlacementOwnerRef,
    patch: UIPlacementPatch? = null,
): T = withContext(RequestManager("")) {
    val selected = route.value ?: throw HubFailure(HubError.NoNetwork)
    if (currentHello.value != socket) throw HubFailure(HubError.NoNetwork)
    val body = patch?.let { JsonCodec.encodeToString(UIPlacementPatch.serializer(), it).toRequestBody("application/json".toMediaType()) }
    val path = if (owner.kind == UIPlacementOwnerKind.AssistantPrivate) {
        HttpUrl.Builder().scheme("https").host("example.com").addPathSegments("api/v1/managers")
            .addPathSegment(owner.managerId.raw).addPathSegments("navigation/placements").build().encodedPath
    } else if (socket.entryPresentation(owner)) {
        "/api/v1/navigation/placements?view=$UIPlacementEntryPresentationFeature"
    } else "/api/v1/navigation/placements"
    request(
        path,
        method = if (patch == null) "GET" else "PATCH",
        body = body,
        expectedRoute = selected,
    ).use { response ->
        val payload = response.body ?: throw HubFailure(HubError.Protocol)
        JsonCodec.decodeFromString<T>(payload.string())
    }
}
