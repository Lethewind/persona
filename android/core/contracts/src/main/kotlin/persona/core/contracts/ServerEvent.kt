@file:OptIn(kotlinx.serialization.ExperimentalSerializationApi::class)

package persona.core.contracts

import persona.core.contracts.generated.UIPlacementOwnerRef

import persona.core.contracts.api.NavigationRecord
import persona.core.contracts.api.NavigationWire
import persona.core.contracts.api.SidebarPrefs
import persona.core.contracts.stream.NativeStreamSchema
import persona.core.contracts.generated.CountsView
import persona.core.contracts.generated.ExtensionMessagingChanged
import persona.core.contracts.generated.ExtensionNotification
import persona.core.contracts.generated.ExtensionUIStreamServerEnvelope
import kotlinx.serialization.KSerializer
import kotlinx.serialization.SerialName
import kotlinx.serialization.json.JsonNames
import kotlinx.serialization.Serializable
import kotlinx.serialization.KeepGeneratedSerializer
import kotlinx.serialization.SerializationException
import kotlinx.serialization.descriptors.PrimitiveKind
import kotlinx.serialization.descriptors.PrimitiveSerialDescriptor
import kotlinx.serialization.descriptors.SerialDescriptor
import kotlinx.serialization.descriptors.buildClassSerialDescriptor
import kotlinx.serialization.encoding.Decoder
import kotlinx.serialization.encoding.Encoder
import kotlinx.serialization.json.*

@Serializable(with = ServerEventSerializer::class)
sealed interface ServerEvent {
    companion object {
        /** Unknown events and invalid required payloads do not enter the event stream. */
        fun decode(text: String): ServerEvent? = runCatching {
            JsonCodec.decodeFromString<ServerEvent>(text).takeUnless { it === UnknownEvent }
        }.getOrNull()

        /** The same as [decode] for a frame already parsed, so a socket frame is read from text once. */
        fun decode(element: JsonElement): ServerEvent? = runCatching {
            JsonCodec.decodeFromJsonElement<ServerEvent>(element).takeUnless { it === UnknownEvent }
        }.getOrNull()
    }
}

/** Private native frames retain raw presence; generated envelopes are their typed dispatch projection. */
data class ExtensionUiStreamEvent(val raw: JsonObject) : ServerEvent {
    val envelope: ExtensionUIStreamServerEnvelope = JsonCodec.decodeFromJsonElement(ExtensionUIStreamServerEnvelope.serializer(), raw)
}

@KeepGeneratedSerializer
@Serializable(with = HelloSerializer::class)
data class Hello(
    @SerialName("server_version") val serverVersion: String? = null,
    @SerialName("client_id") val clientId: String? = null,
    val features: List<String> = emptyList(),
    @SerialName("hub_id") val hubId: String? = null,
    val endpoints: List<Endpoint> = emptyList(),
    @SerialName("tls_port") val tlsPort: Int? = null,
    val fp: String? = null,
    /** The hub's display name (docs/archive/operations/plan-hub-mesh.md 2.6). */
    @SerialName("hub_name") val hubName: String? = null,
    /** Every hub of this hub's mesh, itself included; only in the authenticated hello. */
    val mesh: HubMesh? = null,
    /** The hub's broadcast stream (#1574): its broadcasts carry `event_seq`, numbered within it. Absent on older hubs. */
    @SerialName("event_stream") val eventStream: String? = null,
    /** The stream's last broadcast number when this socket connected. */
    @SerialName("event_seq") val eventSeq: Long? = null,
    /** The hub replays every broadcast this client missed right after the hello: no refetch is needed. */
    val resumed: Boolean? = null,
    val channel: String? = null,
    val build: Long? = null,
    val protocol: Int? = null,
    @SerialName("min_client_protocol") val minClientProtocol: Int? = null,
    @SerialName("min_app_build") val minAppBuild: Long? = null,
    /** Dedicated hub-owned receipt protocol version; an extension's feature string cannot establish trust. */
    @SerialName("message_send_state") val messageSendState: Int? = null,
    /** Dedicated hub-owned to-do write receipt protocol version (`todo_send_state`, #10465 / #25289). */
    @SerialName("todo_send_state") val todoSendState: Int? = null,
    /** The pictures a message may carry; older hubs use the same documented defaults, not a four-picture cap. */
    @SerialName("image_limits") val imageLimits: ImageLimitsTable? = null,
    /** True when the authenticated socket session is read-only (`wsHello.read_only`). */
    @SerialName("read_only") val readOnly: Boolean = false,
    /** The Hub's fixed public layout owner, even when that Manager is offline. */
    @SerialName("ui_placements_owner") val uiPlacementsOwner: UIPlacementOwnerRef? = null,
) : ServerEvent {
    fun imageLimitsFor(agent: String? = null): ImageLimits =
        (imageLimits ?: ImageLimitsTable.Standard).forAgent(agent)
}

/** The event, and the client feature that asks for it, that replaces a hello's features on the same socket. */
const val FeaturesChangedFeature = "features_changed"

/** The features and public layout owner a hello to this socket would carry now, replacing the ones it had. */
data class FeaturesChangedEvent(val features: List<String>, val uiPlacementsOwner: UIPlacementOwnerRef?) : ServerEvent

@KeepGeneratedSerializer
@Serializable(with = HubMeshSerializer::class)
data class HubMesh(val hubs: List<MeshHub> = emptyList())

/** One hub of a mesh as the hub the client is connected to reports it; trusted because the hello is authenticated. */
@KeepGeneratedSerializer
@Serializable(with = MeshHubSerializer::class)
data class MeshHub(
    @SerialName("hub_id") val hubId: String = "",
    val name: String = "",
    val online: Boolean = false,
    val self: Boolean = false,
    val endpoints: List<String> = emptyList(),
    @SerialName("tls_port") val tlsPort: Int? = null,
    val fp: String? = null,
    val center: Boolean? = null,
)

@KeepGeneratedSerializer
@Serializable(with = ItemsEventSerializer::class)
data class ItemsEvent(
    @SerialName("machine_id") val machineId: String,
    @SerialName("session_id") val sessionId: String,
    val items: List<Item> = emptyList(), val history: String? = null,
    @SerialName("from_seq") val fromSeq: Int? = null,
    @SerialName("to_seq") val toSeq: Int? = null,
    val backlog: Boolean = false,
    @SerialName("has_more") val hasMore: Boolean? = null,
    @SerialName("more_after") val moreAfter: Boolean = false,
    @SerialName("tail_branches") val tailBranches: List<TailBranch>? = null,
    /** True when the hub pushed a degraded fallback snapshot rather than an authoritative page. */
    val fallback: Boolean = false,
    /** Stable persisted watermark when a live synthetic projection inflated [toSeq] past durable history. */
    @SerialName("committed_to_seq") val committedToSeq: Int? = null,
    /** Exclusive transcript lower bound after a direction clear; null when no clear floor is active. */
    @SerialName("clear_floor_seq") val clearFloorSeq: Int? = null,
) : ServerEvent

@KeepGeneratedSerializer
@Serializable(with = SessionsEventSerializer::class)
data class SessionsEvent(
    @SerialName("machine_id") val machineId: String, val sessions: List<Session> = emptyList(),
) : ServerEvent

/** A whole, authoritative row, including an empty Agent queue when undelivered is absent. */
@Serializable
data class SessionRowEvent(val session: Session) : ServerEvent

/** Session-scoped hub receipt, not proof of durable delivery to the Agent. */
@KeepGeneratedSerializer
@Serializable(with = MessageSendStateEventSerializer::class)
data class MessageSendStateEvent(
    @SerialName("machine_id") val machineId: String,
    @SerialName("session_id") val sessionId: String,
    @SerialName("client_msg_id") val clientMessageId: String,
    @WireEnum("processing", "delivered", "failed", "unknown", "kept") val state: String,
    @WireTime val at: String,
    /** Stamped by the authenticated socket, never read from or written to JSON. */
    @kotlinx.serialization.Transient val socketGeneration: Long? = null,
) : ServerEvent

/** Feature name declared in `?features=` and `client_hello.features` to receive `todo_send_state` frames. */
const val TodoSendStateFeature = "todo_send_state"

/**
 * Hub transport receipt for a to-do write sent with `X-Persona-Op-Id` (`todo_send_state`, #10465 / #25289).
 * A recorded answer returned as `delivered: "pending"` receives `unknown` first, then settles once to
 * `delivered` or `failed` for the same [clientOpId] when the manager reports `todo.answer_delivery`.
 */
@KeepGeneratedSerializer
@Serializable(with = TodoSendStateEventSerializer::class)
data class TodoSendStateEvent(
    @SerialName("todo_id") val todoId: String,
    @SerialName("client_op_id") val clientOpId: String,
    @WireEnum("processing", "delivered", "failed", "unknown") val state: String,
    @WireTime val at: String,
    /** Stamped by the authenticated socket, never read from or written to JSON. */
    @kotlinx.serialization.Transient val socketGeneration: Long? = null,
) : ServerEvent

/** Decodes an optional boolean flag tolerantly: only JSON boolean `true` reads as true; other shapes read as false. */
object LenientTrueBooleanSerializer : KSerializer<Boolean> {
    override val descriptor: SerialDescriptor = PrimitiveSerialDescriptor("LenientTrueBoolean", PrimitiveKind.BOOLEAN)
    override fun deserialize(decoder: Decoder): Boolean {
        val jsonDecoder = decoder as? JsonDecoder ?: return runCatching { decoder.decodeBoolean() }.getOrDefault(false)
        val primitive = jsonDecoder.decodeJsonElement() as? JsonPrimitive ?: return false
        return !primitive.isString && primitive.booleanOrNull == true
    }
    override fun serialize(encoder: Encoder, value: Boolean) = encoder.encodeBoolean(value)
}

/** A bounded runtime list invalidation hint, never a completed HTTP baseline. */
@Serializable
data class SessionsListEvent(
    val revision: String,
    @SerialName("space_order")
    @Serializable(with = LenientTrueBooleanSerializer::class)
    val spaceOrder: Boolean = false,
) : ServerEvent

@KeepGeneratedSerializer
@Serializable(with = MachinesEventSerializer::class)
data class MachinesEvent(
    val machines: List<Machine> = emptyList(),
) : ServerEvent

@KeepGeneratedSerializer
@Serializable(with = RevsEventSerializer::class)
data class RevsEvent(
    @SerialName("machine_id") val machineId: String, val revs: Map<String, Long> = emptyMap(),
) : ServerEvent

@KeepGeneratedSerializer
@Serializable(with = FleetEventSerializer::class)
data class FleetEvent(
    val fleet: FleetState,
) : ServerEvent

@KeepGeneratedSerializer
@Serializable(with = InteractionEventSerializer::class)
data class InteractionEvent(
    val interaction: Interaction,
) : ServerEvent

/**
 * A card ended (docs/protocol/protocol.md `interaction_resolved`). A question the assistant answered for the user says so
 * ([answeredBy] `assistant`), with why ([reason]) and what it answered, which Change Answer starts from (iOS `ServerEvent`).
 */
@KeepGeneratedSerializer
@Serializable(with = InteractionResolvedEventSerializer::class)
data class InteractionResolvedEvent(
    val id: String,
    @SerialName("answered_by") val answeredBy: String? = null,
    val reason: String? = null,
    /** By question text; raw, so a value that is not text drops alone and not the whole answer (iOS `Delegated.answers(in:)`). */
    @SerialName("answers") val answersJson: JsonElement? = null,
    /** The occurrence that ended; absent from an older hub, whose ID-only behavior stays unchanged. */
    @WireTime @SerialName("created_at") val createdAt: String? = null,
    @SerialName("answer_delivery") val answerDelivery: String? = null,
) : ServerEvent {
    val byAssistant: Boolean get() = answeredBy == DelegatedAnswer.ASSISTANT
    val answers: Map<String, String> get() = textValues(answersJson)
}

/**
 * The user changed an answer the assistant gave and the hub sent it to the Agent (docs/protocol/protocol.md
 * `interaction_reanswered`): [answers] names only the questions that changed.
 */
@KeepGeneratedSerializer
@Serializable(with = InteractionReansweredEventSerializer::class)
data class InteractionReansweredEvent(
    val id: String,
    /** `{answers}`, raw as [InteractionResolvedEvent.answersJson]. */
    @SerialName("resolution") val resolutionJson: JsonElement? = null,
) : ServerEvent {
    val answers: Map<String, String> get() = textValues((resolutionJson as? JsonObject)?.get("answers"))
}

/** A JSON object's text values; anything else, and anything that is no object, is left out. */
internal fun textValues(json: JsonElement?): Map<String, String> =
    (json as? JsonObject).orEmpty().mapNotNull { (key, value) -> (value as? JsonPrimitive)?.takeIf { it.isString }?.let { key to it.content } }.toMap()

@KeepGeneratedSerializer
@Serializable(with = EndpointsEventSerializer::class)
data class EndpointsEvent(
    val endpoints: List<Endpoint> = emptyList(),
) : ServerEvent

@KeepGeneratedSerializer
@Serializable(with = ClientHelloAckSerializer::class)
data class ClientHelloAck(
    val heartbeat: Heartbeat,
) : ServerEvent

@KeepGeneratedSerializer
@Serializable(with = PongSerializer::class)
data class Pong(
    val id: String,
) : ServerEvent

@KeepGeneratedSerializer
@Serializable(with = NotifyEventSerializer::class)
data class NotifyEvent(
    /** reply: an Agent still waiting on the user's answer ("Awaiting reply"), laid out as a finished turn's. */
    @WireEnum("interaction", "done", "assistant", "alert", "reply", "unknown") val kind: String,
    @SerialName("machine_id") val machineId: String,
    @SerialName("session_id") val sessionId: String,
    val title: String = "", val subtitle: String = "", val body: String = "",
    @SerialName("interaction_id") val interactionId: String? = null,
    /** alert: the caller's id; the same one again replaces the earlier alert (#5614). */
    val id: String? = null,
    /** This device is inside its quiet hours (the prefs' `quiet`): shown, but without a sound. */
    val quiet: Boolean = false,
    /** An extension's page and declared notification buttons; absent on older hubs and ordinary alerts. */
    @SerialName("extension_notification") val extensionNotification: ExtensionNotification? = null,
    @SerialName("delivery_id") val deliveryId: String? = null,
    /** An optional hub-validated app path this push opens (e.g. `/reviews/2026-W49`, #19485); absent on older hubs. */
    val link: String? = null,
    /** The to-do whose decision this notice asks for; absent for every other notice and on older hubs. */
    @SerialName("todo_id") val todoId: String? = null,
) : ServerEvent

/**
 * An extension changed the badge of its entry on the navigation (`nav_page`, docs/extensions/extensions.md "UI slots" "Badges"): `null`
 * clears it. The event is `extension_ui`; a hub before #1844 says `plugin_ui`, and a newer one sends both (the same badge
 * twice is no change). The app changes the badge without reading the list again.
 */
@KeepGeneratedSerializer
@Serializable(with = ExtensionUiEventSerializer::class)
data class ExtensionUiEvent(
    @SerialName("extension") @JsonNames("plugin") val extension: String,
    /** The UI it is about; none (only with [invalidate]): all of the extension's. */
    val id: String? = null,
    val badge: persona.core.contracts.api.ExtensionViewBadge? = null,
    /**
     * UI version 3 (`ui.invalidate`, only as `extension_ui`): the extension's data changed, the views on screen are drawn
     * again. Not a badge change: the badge stays.
     */
    val invalidate: Boolean = false,
    /** The manager that sent it ([pushManager]): none from the assistant the hub starts (docs/assistant/managers.md). */
    val manager: String? = null,
) : ServerEvent

@Serializable
data class WebBundleGrantRevoked(val manager: String, @SerialName("grant_id") val grantId: String) : ServerEvent

/**
 * A source subscription was saved, ran or was deleted (#2041, docs/extensions/subscriptions.md "API"): the subscription pages on
 * screen are drawn again.
 */
@KeepGeneratedSerializer
@Serializable(with = SubscriptionEventSerializer::class)
data class SubscriptionEvent(val id: String, val connector: String? = null, val revision: Long? = null, val state: String? = null,
                             val removed: Boolean = false) : ServerEvent

/** The hub's update status changed (docs/operations/hub-update.md "In the app"): `update` is what GET /api/v1/hub/update answers. */
@KeepGeneratedSerializer
@Serializable(with = HubUpdateEventSerializer::class)
data class HubUpdateEvent(
    val update: persona.core.contracts.api.HubUpdateStatus,
    val redacted: Boolean = false,
) : ServerEvent

/** A manager's knowledge-selection document was saved; its editor reads the whole document again. */
@KeepGeneratedSerializer
@Serializable(with = KnowledgeSelectionEventSerializer::class)
data class KnowledgeSelectionEvent(val manager: String? = null) : ServerEvent

/**
 * Content-free invalidation for one recording's live meeting state (`meeting_live`,
 * `docs/assistant/meeting-minutes.md` "The meeting_live event"): names which parts changed
 * and each part's revision when known. An absent [manager] names the hub's default assistant.
 */
@Serializable
data class MeetingLiveEvent(
    @SerialName("recording_id") val recordingId: String = "",
    val changed: List<String> = emptyList(),
    val revs: Map<String, Long> = emptyMap(),
    val manager: String? = null,
) : ServerEvent

/** One assistant's saved prompts changed. An absent manager names the hub's default assistant. */
@Serializable
data class SavedPromptsEvent(val manager: String? = null) : ServerEvent

/** One assistant's starred messages changed. An absent manager names the hub's default assistant. */
@Serializable
data class StarredMessagesEvent(val manager: String? = null) : ServerEvent

/** Content-free invalidation for one logical conversation's Conversation Topics board. */
@Serializable
data class ConversationTopicsEvent(val conversation: String, val version: Long = 0) : ServerEvent

/**
 * An extension's install, upgrade or uninstall moved on (docs/protocol/protocol.md "Extension install, upgrade and uninstall progress"): only to a client
 * that says `extension_operations`, and not replayed after a reconnect (the page lists them again).
 */
@KeepGeneratedSerializer
@Serializable(with = ExtensionOperationEventSerializer::class)
data class ExtensionOperationEvent(val operation: persona.core.contracts.api.ExtensionOperation, val manager: String? = null) : ServerEvent

/**
 * An extension's sign-in changed (#4507: signed in, out, expired, or the extension said so): only from a hub that says
 * `extension_auth`; the extension's page updates in place.
 */
@KeepGeneratedSerializer
@Serializable(with = ExtensionAuthEventSerializer::class)
data class ExtensionAuthEvent(val extension: String, val auth: persona.core.contracts.api.ExtensionAuth, val manager: String? = null) : ServerEvent

/**
 * The direction tree changed (#4352, docs/assistant/unified-entry.md "The direction tree"): a to-do, an Agent's session, a direction or
 * its name moved, so a drawer that is open follows a leader made, ended or renamed on another device at once. No
 * payload: the clients read `GET /api/v1/assistant/directions/tree` again (the default manager's alone).
 */
data object DirectionsEvent : ServerEvent

/**
 * The personal Agents and bots changed (`agents`): some rows of `GET /api/v1/agents/sessions`, or the list itself. No row
 * travels with it, so a page that shows them reads the list again.
 */
data object AgentsChangedEvent : ServerEvent

/**
 * The assistant's Dashboards places changed (#15017, `assistant_pages`, payload `{}`): a page was kept, pinned,
 * unpinned, renamed, removed or restored, or the switch in Settings › Assistant was turned. Only from a hub that
 * says `assistant_pages`; the clients read the extension places list (`GET /api/v1/extensions/-/ui`) again.
 */
data object AssistantPagesEvent : ServerEvent

data class AssistantSettingsChangedEvent(
    val manager: String? = null,
    /** Server-authoritative unarchived Persona chat total carried on `sidebar.unarchived_chat_count` (#26180). */
    val sidebarUnarchivedChatCount: Int? = null,
    /** True when the event carried a `sidebar` payload (live total push, no full settings reload needed). */
    val isSidebarUpdate: Boolean = sidebarUnarchivedChatCount != null,
) : ServerEvent

/**
 * Broadcast when an external watch rule is created, paused, resumed, deleted, or matched (`assistant_watches`, #21594).
 * An absent or blank [manager] refers to the default assistant.
 */
@Serializable
data class AssistantWatchesEvent(val manager: String? = null) : ServerEvent

/** Broadcast when an assistant notification record is created or acknowledged (`assistant_notifications`). */
@Serializable
data class AssistantNotificationsEvent(val manager: String? = null) : ServerEvent

/** Broadcast when the hub's push grading switch or held pushes change (`push_grading`). */
data object PushGradingEvent : ServerEvent

@Serializable
data class ModelProfileChangedEvent(val manager: String? = null) : ServerEvent

/**
 * Broadcast when a computer's (or legacy manager-wide) Persona-only session filter or its hidden-session accounting
 * changes (`proto.PersonaSessionFilterEventType`, #26244 / #26746). An absent [machineId] applies to the whole [manager].
 */
@Serializable
data class PersonaSessionFilterEvent(
    @SerialName("machine_id") val machineId: String? = null,
    val manager: String? = null,
) : ServerEvent

/**
 * The hub's navigation record changed (`PUT /api/v1/navigation`, docs/protocol/protocol.md "Navigation"):
 * carries the changed fields so every device updates at once.
 */
data class NavigationEvent(val record: NavigationRecord) : ServerEvent {
    constructor(start: String? = null, pages: SidebarPrefs? = null, overview: JsonElement? = null) :
        this(NavigationRecord(start = start, pages = pages, overview = overview))

    val start get() = record.start
    val pages get() = record.pages
    val overview get() = record.overview
}

/** Broadcast when the default manager updates the Workspace Board (`server/internal/assistant/workspace_board.go`). */
@Serializable
data class WorkspaceBoardEvent(
    val revision: Long? = null,
    val manager: String? = null,
) : ServerEvent

/** Broadcast when the Workspace Board enabled switch changes (`server/internal/assistant/workspace_board_settings.go`). */
@Serializable
data class WorkspaceBoardSettingsEvent(
    val enabled: Boolean? = null,
    val manager: String? = null,
) : ServerEvent

/**
 * Whose an extension push is (`extension_ui`, `extension_operation`, `extension_auth`): the hub puts a top-level
 * `manager` on every manager's but the assistant's it starts, so none is the assistant's (docs/assistant/managers.md,
 * the same extension id under several managers, #1834).
 */
fun pushManager(manager: String?): String = manager?.takeIf { it.isNotBlank() } ?: persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER

/**
 * The managers' roster changed (docs/assistant/managers.md: made, renamed, connected, gone): only to an app that asks for the
 * `managers` feature, and not replayed after a reconnect (the page reads the list again).
 */
data object ManagersEvent : ServerEvent

/**
 * Hub relay of one manager's canonical counts view (docs/protocol/counts.md, "The hub's relay").
 * [view] is null when the manager's connection to the hub ended; clients retain their last kept view.
 */
@KeepGeneratedSerializer
@Serializable(with = CountsEventSerializer::class)
data class CountsEvent(
    val manager: String = "",
    val view: CountsView? = null,
) : ServerEvent

data object UnknownEvent : ServerEvent

/** A malformed optional `pages` payload is ignored instead of wiping the arrangement or dropping the event. */
private fun decodeWorkspaceBoardEvent(obj: JsonObject): WorkspaceBoardEvent = WorkspaceBoardEvent(
    revision = (obj["revision"] as? JsonPrimitive)?.takeUnless { it.isString }?.longOrNull,
    manager = (obj["manager"] as? JsonPrimitive)?.takeIf { it.isString && it.content.isNotBlank() }?.content,
)

private fun decodeWorkspaceBoardSettingsEvent(obj: JsonObject): WorkspaceBoardSettingsEvent = WorkspaceBoardSettingsEvent(
    enabled = (obj["enabled"] as? JsonPrimitive)?.takeUnless { it.isString }?.booleanOrNull,
    manager = (obj["manager"] as? JsonPrimitive)?.takeIf { it.isString && it.content.isNotBlank() }?.content,
)

private fun decodeMeetingLiveEvent(obj: JsonObject): MeetingLiveEvent {
    val recordingId = (obj["recording_id"] as? JsonPrimitive)?.takeIf { it.isString }?.content.orEmpty()
    val changed = (obj["changed"] as? JsonArray)?.mapNotNull { element ->
        (element as? JsonPrimitive)?.takeIf { it.isString && it.content.isNotBlank() }?.content
    }.orEmpty()
    val revs = (obj["revs"] as? JsonObject)?.entries?.mapNotNull { (key, value) ->
        val primitive = (value as? JsonPrimitive)?.takeUnless { it.isString } ?: return@mapNotNull null
        val rev = primitive.longOrNull ?: primitive.doubleOrNull?.takeIf { it.isFinite() }?.toLong() ?: return@mapNotNull null
        key to rev
    }?.toMap().orEmpty()
    val manager = (obj["manager"] as? JsonPrimitive)?.takeIf { it.isString && it.content.isNotBlank() }?.content
    return MeetingLiveEvent(recordingId = recordingId, changed = changed, revs = revs, manager = manager)
}

/** A malformed optional extension payload degrades to the ordinary alert instead of dropping the whole event. */
private fun decodeNotifyEvent(json: Json, obj: JsonObject): NotifyEvent {
    val extension = try {
        when (val element = obj["extension_notification"]) {
            null, JsonNull -> null
            else -> Json(from = json) { coerceInputValues = false }.decodeFromJsonElement<ExtensionNotification>(element)
        }
    } catch (_: Exception) {
        null
    }
    return json.decodeFromJsonElement<NotifyEvent>(JsonObject(obj.filterKeys { it != "extension_notification" }))
        .copy(extensionNotification = extension)
}

object ServerEventSerializer : KSerializer<ServerEvent> {
    override val descriptor = buildClassSerialDescriptor("persona.core.contracts.ServerEvent")
    override fun deserialize(decoder: Decoder): ServerEvent {
        val input = decoder as? JsonDecoder ?: throw SerializationException("Events require JSON")
        val obj = input.decodeJsonElement() as? JsonObject ?: throw SerializationException("Expected event object")
        val type = (obj["type"] as? JsonPrimitive)?.takeIf { it.isString }?.content
        return when (type) {
            "hello" -> input.json.decodeFromJsonElement<Hello>(obj)
            FeaturesChangedFeature -> input.json.decodeFromJsonElement<Hello>(obj).let { FeaturesChangedEvent(it.features, it.uiPlacementsOwner) }
            "ui_placements_changed" -> UIPlacementsChangedEvent(input.json.decodeFromJsonElement(obj))
            "items" -> input.json.decodeFromJsonElement<ItemsEvent>(obj)
            "sessions" -> input.json.decodeFromJsonElement<SessionsEvent>(obj).let { event ->
                event.copy(sessions = event.sessions.map { it.copy(machineId = event.machineId) })
            }
            "session" -> input.json.decodeFromJsonElement<SessionRowEvent>(obj).also {
                require(it.session.machineId.isNotBlank() && it.session.sessionId.isNotBlank())
            }
            "message_send_state" -> {
                require((obj["state"] as? JsonPrimitive)?.content in setOf("processing", "delivered", "failed", "unknown", "kept"))
                input.json.decodeFromJsonElement<MessageSendStateEvent>(obj).also {
                    require(it.machineId.isNotBlank() && it.sessionId.isNotBlank() && it.clientMessageId.isNotBlank())
                    require(parseTime(it.at) != null)
                }
            }
            "todo_send_state" -> {
                require((obj["state"] as? JsonPrimitive)?.content in setOf("processing", "delivered", "failed", "unknown"))
                input.json.decodeFromJsonElement<TodoSendStateEvent>(obj).also {
                    require(it.todoId.isNotBlank() && it.clientOpId.isNotBlank())
                    require(parseTime(it.at) != null)
                }
            }
            "sessions_list" -> input.json.decodeFromJsonElement<SessionsListEvent>(obj).also {
                require(it.revision.isNotEmpty()) { "A list hint has a revision" }
            }
            "machines" -> input.json.decodeFromJsonElement<MachinesEvent>(obj)
            "revs" -> input.json.decodeFromJsonElement<RevsEvent>(obj)
            "fleet" -> input.json.decodeFromJsonElement<FleetEvent>(obj)
            "interaction" -> input.json.decodeFromJsonElement<InteractionEvent>(obj)
            "interaction_resolved" -> input.json.decodeFromJsonElement<InteractionResolvedEvent>(obj)
            "interaction_reanswered" -> input.json.decodeFromJsonElement<InteractionReansweredEvent>(obj)
            "endpoints" -> input.json.decodeFromJsonElement<EndpointsEvent>(obj)
            "client_hello_ack" -> input.json.decodeFromJsonElement<ClientHelloAck>(obj)
            "pong" -> input.json.decodeFromJsonElement<Pong>(obj)
            "notify" -> decodeNotifyEvent(input.json, obj)
            "extension_ui", "plugin_ui" -> input.json.decodeFromJsonElement<ExtensionUiEvent>(obj).also {
                require(it.invalidate || !it.id.isNullOrEmpty()) { "A badge names its UI" }
            }
            "extensions.web_bundle_grant_revoked" -> input.json.decodeFromJsonElement<WebBundleGrantRevoked>(obj).also {
                require(it.grantId.isNotBlank())
            }
            "extension_ui_stream" -> ExtensionUiStreamEvent(NativeStreamSchema.parse(obj.toString(), "UIStreamServerEnvelope"))
            "hub_update" -> input.json.decodeFromJsonElement<HubUpdateEvent>(obj)
            "kb_selection" -> input.json.decodeFromJsonElement<KnowledgeSelectionEvent>(obj)
            "meeting_live" -> decodeMeetingLiveEvent(obj)
            "managers" -> ManagersEvent
            "counts" -> decodeCountsEvent(obj)
            "subscription" -> input.json.decodeFromJsonElement<SubscriptionEvent>(obj)
            "extension_operation" -> input.json.decodeFromJsonElement<ExtensionOperationEvent>(obj).also {
                require(it.operation.id.isNotEmpty()) { "An operation has its id" }
            }
            "extension_auth" -> input.json.decodeFromJsonElement<ExtensionAuthEvent>(obj).also {
                require(it.extension.isNotEmpty()) { "A sign-in names its extension" }
            }
            "lock_test" -> input.json.decodeFromJsonElement<LockTestEvent>(obj).also {
                require(it.testId.isNotBlank() && it.dueAt.isNotBlank() && it.sentAt.isNotBlank())
            }
            "delta" -> input.json.decodeFromJsonElement<DeltaEvent>(obj)
            "live" -> input.json.decodeFromJsonElement<LiveEvent>(obj).also {
                require(it.machineId.isNotBlank() && it.sessionId.isNotBlank()) { "A live event names its session" }
            }
            "screen" -> input.json.decodeFromJsonElement<ScreenEvent>(obj)
            "tool_call" -> input.json.decodeFromJsonElement<ToolCallEvent>(obj)
            "hook_event" -> input.json.decodeFromJsonElement<HookEvent>(obj)
            "lark" -> input.json.decodeFromJsonElement<LarkEvent>(obj)
            "inbox" -> input.json.decodeFromJsonElement<InboxEvent>(obj)
            "messaging" -> {
                val manager = obj["manager"]?.let {
                    (it as? JsonPrimitive)?.takeIf { id -> id.isString && id.content.isNotBlank() }?.content
                        ?: return UnknownEvent
                }
                val change = input.json.decodeFromJsonElement<ExtensionMessagingChanged>(obj)
                if (change.source.isBlank()) UnknownEvent else MessagingEvent(change, manager)
            }
            "todos" -> input.json.decodeFromJsonElement<TodosEvent>(obj)
            "assistant_feed" -> input.json.decodeFromJsonElement<AssistantFeedEvent>(obj)
            "assistant_tray" -> input.json.decodeFromJsonElement<AssistantTrayEvent>(obj).also {
                val tray = it.tray
                require(it.conversation.isNotBlank() && tray != null && tray.epoch.raw.isNotBlank() && tray.rev >= 0) {
                    "An assistant_tray event names its conversation and tray"
                }
            }
            "assistant_saved_prompts" -> input.json.decodeFromJsonElement<SavedPromptsEvent>(obj)
            "assistant_starred" -> input.json.decodeFromJsonElement<StarredMessagesEvent>(obj)
            "assistant_message_reactions" -> input.json.decodeFromJsonElement<MessageReactionsEvent>(obj)
            "conversation_topics" -> input.json.decodeFromJsonElement<ConversationTopicsEvent>(obj).also {
                require(it.conversation.isNotBlank()) { "A conversation_topics event names its conversation" }
            }
            "directions" -> DirectionsEvent
            // A pin orders the bots, so its change is read as the list's.
            "agents", "agents.prefs" -> AgentsChangedEvent
            "assistant_pages" -> AssistantPagesEvent
            "assistant_settings" -> decodeAssistantSettingsEvent(obj)
            "assistant_watches" -> AssistantWatchesEvent(
                manager = (obj["manager"] as? JsonPrimitive)?.takeIf { it.isString && it.content.isNotBlank() }?.content,
            )
            "assistant_notifications" -> AssistantNotificationsEvent(
                manager = (obj["manager"] as? JsonPrimitive)?.takeIf { it.isString && it.content.isNotBlank() }?.content,
            )
            "push_grading" -> PushGradingEvent
            "model_profile" -> input.json.decodeFromJsonElement<ModelProfileChangedEvent>(obj)
            "persona_session_filter" -> PersonaSessionFilterEvent(
                machineId = (obj["machine_id"] as? JsonPrimitive)?.takeIf { it.isString && it.content.isNotBlank() }?.content,
                manager = (obj["manager"] as? JsonPrimitive)?.takeIf { it.isString && it.content.isNotBlank() }?.content,
            )
            "navigation" -> NavigationEvent(NavigationWire.decode(JsonObject(obj - "type")))
            "workspace_board" -> decodeWorkspaceBoardEvent(obj)
            "workspace_board_settings" -> decodeWorkspaceBoardSettingsEvent(obj)
            "task_plan" -> input.json.decodeFromJsonElement<TaskPlanEvent>(obj)
            "assistant_view" -> input.json.decodeFromJsonElement<AssistantViewEvent>(obj)
            "assistant_view_action" -> input.json.decodeFromJsonElement<AssistantViewActionEvent>(obj)
            "assistant_view_block" -> input.json.decodeFromJsonElement<AssistantViewBlockEvent>(obj).also {
                require(it.conversation.isNotEmpty() && it.key.isNotEmpty()) { "A block names its conversation and key" }
            }
            "assistant_surface_stream" -> input.json.decodeFromJsonElement<AssistantSurfaceStreamEvent>(obj).also {
                require(it.conversation.isNotEmpty() && it.surfaceId.isNotEmpty()) { "A surface stream names its conversation and surface_id" }
            }
            "personas" -> input.json.decodeFromJsonElement<PersonasEvent>(obj)
            "look" -> input.json.decodeFromJsonElement<LookEvent>(obj).let {
                it.copy(id = ProtocolCompatibility.canonicalBuiltin(it.id)!!, effective = ProtocolCompatibility.canonicalBuiltin(it.effective)!!)
            }
            "desktops" -> input.json.decodeFromJsonElement<DesktopsEvent>(obj)
            "terminal" -> input.json.decodeFromJsonElement<TerminalEvent>(obj).also { event ->
                if (!event.streamEnded && (event.epoch == null || event.seq == null || event.frameBytes == null)) {
                    throw SerializationException("Terminal frame requires epoch, seq and base64 data")
                }
            }
            "terminal_control" -> input.json.decodeFromJsonElement<TerminalControlEvent>(obj)
            "error" -> input.json.decodeFromJsonElement<ErrorEvent>(obj)
            else -> UnknownEvent
        }
    }

    override fun serialize(encoder: Encoder, value: ServerEvent) {
        val output = encoder as? JsonEncoder ?: throw SerializationException("Events require JSON")
        val (type, payload) = when (value) {
            is Hello -> "hello" to output.json.encodeToJsonElement(value)
            is FeaturesChangedEvent -> FeaturesChangedFeature to
                output.json.encodeToJsonElement(Hello(features = value.features, uiPlacementsOwner = value.uiPlacementsOwner))
            is UIPlacementsChangedEvent -> "ui_placements_changed" to output.json.encodeToJsonElement(value.invalidation)
            is ItemsEvent -> "items" to output.json.encodeToJsonElement(value)
            is SessionRowEvent -> "session" to output.json.encodeToJsonElement(value)
            is SessionsEvent -> "sessions" to output.json.encodeToJsonElement(value)
            is MessageSendStateEvent -> "message_send_state" to output.json.encodeToJsonElement(value)
            is TodoSendStateEvent -> "todo_send_state" to output.json.encodeToJsonElement(value)
            is SessionsListEvent -> "sessions_list" to output.json.encodeToJsonElement(value)
            is MachinesEvent -> "machines" to output.json.encodeToJsonElement(value)
            is RevsEvent -> "revs" to output.json.encodeToJsonElement(value)
            is FleetEvent -> "fleet" to output.json.encodeToJsonElement(value)
            is InteractionEvent -> "interaction" to output.json.encodeToJsonElement(value)
            is InteractionResolvedEvent -> "interaction_resolved" to output.json.encodeToJsonElement(value)
            is InteractionReansweredEvent -> "interaction_reanswered" to output.json.encodeToJsonElement(value)
            is EndpointsEvent -> "endpoints" to output.json.encodeToJsonElement(value)
            is ClientHelloAck -> "client_hello_ack" to output.json.encodeToJsonElement(value)
            is Pong -> "pong" to output.json.encodeToJsonElement(value)
            is NotifyEvent -> "notify" to output.json.encodeToJsonElement(value)
            is ExtensionUiStreamEvent -> "extension_ui_stream" to value.raw
            is ExtensionUiEvent -> "extension_ui" to output.json.encodeToJsonElement(value)
            is WebBundleGrantRevoked -> "extensions.web_bundle_grant_revoked" to output.json.encodeToJsonElement(value)
            is HubUpdateEvent -> "hub_update" to output.json.encodeToJsonElement(value)
            is KnowledgeSelectionEvent -> "kb_selection" to output.json.encodeToJsonElement(value)
            is MeetingLiveEvent -> "meeting_live" to output.json.encodeToJsonElement(value)
            ManagersEvent -> "managers" to JsonObject(emptyMap())
            is CountsEvent -> "counts" to buildJsonObject {
                put("manager", value.manager)
                put("view", value.view?.let { CountsWireJson.encodeToJsonElement(CountsView.serializer(), it) } ?: JsonNull)
            }
            is SubscriptionEvent -> "subscription" to output.json.encodeToJsonElement(value)
            is ExtensionOperationEvent -> "extension_operation" to output.json.encodeToJsonElement(value)
            is ExtensionAuthEvent -> "extension_auth" to output.json.encodeToJsonElement(value)
            is LockTestEvent -> "lock_test" to output.json.encodeToJsonElement(value)
            is DeltaEvent -> "delta" to output.json.encodeToJsonElement(value)
            is LiveEvent -> "live" to output.json.encodeToJsonElement(value)
            is ScreenEvent -> "screen" to output.json.encodeToJsonElement(value)
            is ToolCallEvent -> "tool_call" to output.json.encodeToJsonElement(value)
            is HookEvent -> "hook_event" to output.json.encodeToJsonElement(value)
            is LarkEvent -> "lark" to output.json.encodeToJsonElement(value)
            is InboxEvent -> "inbox" to output.json.encodeToJsonElement(value)
            is MessagingEvent -> "messaging" to buildJsonObject {
                output.json.encodeToJsonElement(value.change).jsonObject.forEach { (name, field) -> put(name, field) }
                value.manager?.let { put("manager", it) }
            }
            is TodosEvent -> "todos" to output.json.encodeToJsonElement(value)
            is AssistantFeedEvent -> "assistant_feed" to output.json.encodeToJsonElement(value)
            is AssistantTrayEvent -> "assistant_tray" to output.json.encodeToJsonElement(value)
            is SavedPromptsEvent -> "assistant_saved_prompts" to output.json.encodeToJsonElement(value)
            is StarredMessagesEvent -> "assistant_starred" to output.json.encodeToJsonElement(value)
            is MessageReactionsEvent -> "assistant_message_reactions" to output.json.encodeToJsonElement(value)
            is ConversationTopicsEvent -> "conversation_topics" to output.json.encodeToJsonElement(value)
            is NavigationEvent -> "navigation" to NavigationWire.json(value.record)
            is WorkspaceBoardEvent -> "workspace_board" to output.json.encodeToJsonElement(value)
            is WorkspaceBoardSettingsEvent -> "workspace_board_settings" to output.json.encodeToJsonElement(value)
            DirectionsEvent -> "directions" to JsonObject(emptyMap())
            AgentsChangedEvent -> "agents" to JsonObject(emptyMap())
            AssistantPagesEvent -> "assistant_pages" to JsonObject(emptyMap())
            is AssistantSettingsChangedEvent -> "assistant_settings" to buildJsonObject {
                value.manager?.let { put("manager", it) }
                if (value.isSidebarUpdate) {
                    put("sidebar", buildJsonObject {
                        value.sidebarUnarchivedChatCount?.let { put("unarchived_chat_count", it) }
                    })
                }
            }
            is AssistantWatchesEvent -> "assistant_watches" to buildJsonObject {
                value.manager?.takeIf(String::isNotBlank)?.let { put("manager", it) }
            }
            is AssistantNotificationsEvent -> "assistant_notifications" to buildJsonObject {
                value.manager?.takeIf(String::isNotBlank)?.let { put("manager", it) }
            }
            PushGradingEvent -> "push_grading" to JsonObject(emptyMap())
            is ModelProfileChangedEvent -> "model_profile" to output.json.encodeToJsonElement(value)
            is PersonaSessionFilterEvent -> "persona_session_filter" to buildJsonObject {
                value.machineId?.takeIf(String::isNotBlank)?.let { put("machine_id", it) }
                value.manager?.takeIf(String::isNotBlank)?.let { put("manager", it) }
            }
            is TaskPlanEvent -> "task_plan" to output.json.encodeToJsonElement(value)
            is AssistantViewEvent -> "assistant_view" to output.json.encodeToJsonElement(value)
            is AssistantViewActionEvent -> "assistant_view_action" to output.json.encodeToJsonElement(value)
            is AssistantViewBlockEvent -> "assistant_view_block" to output.json.encodeToJsonElement(value)
            is AssistantSurfaceStreamEvent -> "assistant_surface_stream" to output.json.encodeToJsonElement(value)
            is PersonasEvent -> "personas" to output.json.encodeToJsonElement(value)
            is LookEvent -> "look" to output.json.encodeToJsonElement(value)
            is DesktopsEvent -> "desktops" to output.json.encodeToJsonElement(value)
            is TerminalEvent -> "terminal" to output.json.encodeToJsonElement(value)
            is TerminalControlEvent -> "terminal_control" to output.json.encodeToJsonElement(value)
            is ErrorEvent -> "error" to output.json.encodeToJsonElement(value)
            UnknownEvent -> throw SerializationException("Unknown events cannot be sent")
        }
        output.encodeJsonElement(JsonObject(payload.jsonObject + ("type" to JsonPrimitive(type))))
    }
}

private fun decodeCountsEvent(obj: JsonObject): ServerEvent {
    val manager = (obj["manager"] as? JsonPrimitive)?.takeIf { it.isString && it.content.isNotBlank() }?.content
        ?: return UnknownEvent
    val rawView = obj["view"] ?: return UnknownEvent
    if (rawView is JsonNull) return CountsEvent(manager = manager, view = null)
    val parsed = parseCountsView(rawView) ?: return UnknownEvent
    return CountsEvent(manager = manager, view = parsed)
}

/**
 * Parses `sidebar.unarchived_chat_count` strictly as a non-negative integer (`>= 0`, #26180).
 * Explicit `0` is preserved; returns `null` when `sidebar` or `unarchived_chat_count` is omitted,
 * null, negative, fractional, overflowing `Int`, boolean, or a JSON string.
 */
fun parseSidebarUnarchivedChatCount(container: JsonObject): Int? {
    val sidebar = container["sidebar"] as? JsonObject ?: return null
    val primitive = sidebar["unarchived_chat_count"] as? JsonPrimitive ?: return null
    if (primitive.isString) return null
    val raw = primitive.content
    if (raw.isEmpty() || raw.any { it !in '0'..'9' }) return null
    val value = raw.toLongOrNull() ?: return null
    return if (value in 0L..Int.MAX_VALUE.toLong()) value.toInt() else null
}

private fun decodeAssistantSettingsEvent(obj: JsonObject): AssistantSettingsChangedEvent {
    val manager = (obj["manager"] as? JsonPrimitive)?.takeIf { it.isString }?.content
    val hasSidebar = "sidebar" in obj
    val count = if (hasSidebar) parseSidebarUnarchivedChatCount(obj) else null
    return AssistantSettingsChangedEvent(
        manager = manager,
        sidebarUnarchivedChatCount = count,
        isSidebarUpdate = hasSidebar,
    )
}

object CountsEventSerializer : WireSerializer<CountsEvent>(CountsEvent.generatedSerializer())

object HelloSerializer : WireSerializer<Hello>(Hello.generatedSerializer()) {
    override fun deserialize(decoder: Decoder): Hello {
        val input = decoder as? JsonDecoder ?: throw SerializationException("Wire models require JSON")
        val obj = input.decodeJsonElement() as? JsonObject ?: throw SerializationException("Expected hello object")
        val limits = parseImageLimitsTable(obj["image_limits"])
        val placementOwner = obj["ui_placements_owner"]?.let { owner ->
            runCatching {
                input.json.decodeFromJsonElement<UIPlacementOwnerRef>(owner)
            }.getOrNull()
        }
        val base = JsonObject(obj.filterKeys { it != "image_limits" && it != "ui_placements_owner" })
        return input.json.decodeFromJsonElement(
            object : WireSerializer<Hello>(Hello.generatedSerializer()) {},
            base,
        ).copy(imageLimits = limits, uiPlacementsOwner = placementOwner)
    }
}
object HubMeshSerializer : WireSerializer<HubMesh>(HubMesh.generatedSerializer())
object MeshHubSerializer : WireSerializer<MeshHub>(MeshHub.generatedSerializer())
object ItemsEventSerializer : WireSerializer<ItemsEvent>(ItemsEvent.generatedSerializer())
object MessageSendStateEventSerializer : WireSerializer<MessageSendStateEvent>(MessageSendStateEvent.generatedSerializer())
object TodoSendStateEventSerializer : WireSerializer<TodoSendStateEvent>(TodoSendStateEvent.generatedSerializer())
object SessionsEventSerializer : WireSerializer<SessionsEvent>(SessionsEvent.generatedSerializer())
object MachinesEventSerializer : WireSerializer<MachinesEvent>(MachinesEvent.generatedSerializer())
object RevsEventSerializer : WireSerializer<RevsEvent>(RevsEvent.generatedSerializer())
object FleetEventSerializer : WireSerializer<FleetEvent>(FleetEvent.generatedSerializer())
object InteractionEventSerializer : WireSerializer<InteractionEvent>(InteractionEvent.generatedSerializer())
object InteractionResolvedEventSerializer : WireSerializer<InteractionResolvedEvent>(InteractionResolvedEvent.generatedSerializer())
object InteractionReansweredEventSerializer : WireSerializer<InteractionReansweredEvent>(InteractionReansweredEvent.generatedSerializer())
object EndpointsEventSerializer : WireSerializer<EndpointsEvent>(EndpointsEvent.generatedSerializer())
object ClientHelloAckSerializer : WireSerializer<ClientHelloAck>(ClientHelloAck.generatedSerializer())
object PongSerializer : WireSerializer<Pong>(Pong.generatedSerializer())
object NotifyEventSerializer : WireSerializer<NotifyEvent>(NotifyEvent.generatedSerializer())
object ExtensionUiEventSerializer : WireSerializer<ExtensionUiEvent>(ExtensionUiEvent.generatedSerializer())
object HubUpdateEventSerializer : WireSerializer<HubUpdateEvent>(HubUpdateEvent.generatedSerializer())
object KnowledgeSelectionEventSerializer : WireSerializer<KnowledgeSelectionEvent>(KnowledgeSelectionEvent.generatedSerializer())
object SubscriptionEventSerializer : WireSerializer<SubscriptionEvent>(SubscriptionEvent.generatedSerializer())
object ExtensionOperationEventSerializer : WireSerializer<ExtensionOperationEvent>(ExtensionOperationEvent.generatedSerializer())
object ExtensionAuthEventSerializer : WireSerializer<ExtensionAuthEvent>(ExtensionAuthEvent.generatedSerializer())

@Serializable
data class MessageReactionsEvent(
    @SerialName("machine_id") val machineId: String,
    @SerialName("session_id") val sessionId: String,
    val history: String,
    val revision: Long,
    val manager: String? = null,
) : ServerEvent
