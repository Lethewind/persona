package persona.spacepro.state

import java.net.URLEncoder
import java.nio.charset.StandardCharsets
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import kotlinx.serialization.KSerializer
import kotlinx.serialization.SerializationException
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody.Companion.toRequestBody
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.DeviceNotificationPreferences
import persona.core.contracts.api.DeviceSettings
import persona.core.contracts.api.DoneNotification
import persona.core.contracts.api.HubTranslatePrefs
import persona.core.contracts.api.HubUpdateActionUnsupportedException
import persona.core.contracts.api.HubUpdateConflictException
import persona.core.contracts.api.HubUpdateRecord
import persona.core.contracts.api.HubUpdateStatus
import persona.core.contracts.api.HubUpdates
import persona.core.contracts.api.HubUpdatesUnsupported
import persona.core.contracts.api.QuietHours
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.HubRoute
import persona.core.hub.HttpDeviceSettings
import persona.core.hub.OkHttpHubConnection

internal class HubUpdateSyncStaleException : IllegalStateException("server_update_sync_stale")

internal data class ResolvedUpdatesApi(
    val api: HubUpdates,
    val connection: OkHttpHubConnection?,
    val isRouteCurrent: () -> Boolean,
)

/**
 * Route-pinned [HubUpdates] client for SpacePro: pins every `/api/v1/hub/update*` request to the
 * verified [expectedRoute] captured before preflight so a dropped/replaced route never causes
 * `OkHttpHubConnection.awaitRoute()` to silently dispatch a reviewed Install/Cancel/Auto mutation
 * across a route change.
 */
internal class RouteBoundHttpHubUpdates(
    private val connection: OkHttpHubConnection,
    private val expectedRoute: HubRoute,
    private val isRouteCurrent: () -> Boolean,
) : HubUpdates {
    override suspend fun status(): HubUpdateStatus = try {
        read(call(BASE, "GET"), HubUpdateStatus.serializer())
    } catch (failure: HubFailure) {
        if (failure.status == 404) throw HubUpdatesUnsupported()
        throw failure
    }

    override suspend fun check(): HubUpdateStatus = check(preview = false)

    override suspend fun check(preview: Boolean): HubUpdateStatus {
        val body = buildJsonObject { if (preview) put("preview", true) }
        val response = read(call("$BASE/check?async=1", "POST", body), JsonObject.serializer())
        val id = checkId(response) ?: return checkStatus(response)
        if (!CHECK_ID.matches(id)) throw HubFailure(HubError.Protocol)
        return withTimeoutOrNull(CHECK_WAIT_MILLIS) { awaitCheck(id) } ?: throw HubFailure(HubError.Timeout)
    }

    private suspend fun awaitCheck(id: String): HubUpdateStatus {
        while (true) {
            delay(CHECK_POLL_MILLIS)
            val encodedId = URLEncoder.encode(id, StandardCharsets.UTF_8.name()).replace("+", "%20")
            val response = read(call("$BASE/check/$encodedId", "GET"), JsonObject.serializer())
            val pending = checkId(response) ?: return checkStatus(response)
            if (pending != id) throw HubFailure(HubError.Protocol)
        }
    }

    private fun checkId(response: JsonObject): String? =
        decode { response["check_id"]?.jsonPrimitive?.contentOrNull }

    private fun checkStatus(response: JsonObject): HubUpdateStatus =
        decode { JsonCodec.decodeFromJsonElement(HubUpdateStatus.serializer(), response) }

    override suspend fun start(now: Boolean): HubUpdateStatus = start(now, confirmClientCompat = null)

    override suspend fun start(now: Boolean, confirmClientCompat: String?): HubUpdateStatus = try {
        read(
            call(
                BASE,
                "POST",
                buildJsonObject {
                    if (now) put("now", true)
                    confirmClientCompat?.takeIf { it.isNotBlank() }?.let { put("confirm_client_compat", it) }
                },
            ),
            HubUpdateStatus.serializer(),
        )
    } catch (failure: HubFailure) {
        if (failure.status == 409) {
            decodeConflictStatus(failure.body)?.let { throw HubUpdateConflictException(it) }
        }
        throw failure
    }

    private fun decodeConflictStatus(raw: String?): HubUpdateStatus? {
        if (raw.isNullOrBlank()) return null
        val obj = runCatching { JsonCodec.parseToJsonElement(raw) as? JsonObject }.getOrNull() ?: return null
        if ("upgrade" !in obj && "confirm_client_compat" !in obj && "can_update" !in obj) return null
        return runCatching { JsonCodec.decodeFromJsonElement(HubUpdateStatus.serializer(), obj) }.getOrNull()
    }

    override suspend fun settings(auto: Boolean?, noticeSeen: Boolean?): HubUpdateStatus =
        settings(auto, noticeSeen, hideUpdateNotice = null, source = null)

    override suspend fun settings(
        auto: Boolean?,
        noticeSeen: Boolean?,
        hideUpdateNotice: Boolean?,
    ): HubUpdateStatus = settings(auto, noticeSeen, hideUpdateNotice, source = null)

    override suspend fun settings(
        auto: Boolean?,
        noticeSeen: Boolean?,
        hideUpdateNotice: Boolean?,
        source: String?,
    ): HubUpdateStatus = try {
        read(
            call(
                "$BASE/settings",
                "PUT",
                buildJsonObject {
                    auto?.let { put("auto", it) }
                    noticeSeen?.let { put("auto_notice_seen", it) }
                    hideUpdateNotice?.let { put("hide_update_notice", it) }
                    source?.let { put("source", it) }
                },
            ),
            HubUpdateStatus.serializer(),
        )
    } catch (failure: HubFailure) {
        if (failure.status in UNSUPPORTED_STATUSES) throw HubUpdateActionUnsupportedException()
        throw failure
    }

    override suspend fun cancel(): HubUpdateStatus = try {
        read(call("$BASE/cancel", "POST", JsonObject(emptyMap())), HubUpdateStatus.serializer())
    } catch (failure: HubFailure) {
        if (failure.status in UNSUPPORTED_STATUSES) throw HubUpdateActionUnsupportedException()
        throw failure
    }

    override suspend fun history(): List<HubUpdateRecord> {
        val list = read(call("$BASE/history", "GET"), JsonObject.serializer())["history"]
        return if (list == null || list is JsonNull) {
            emptyList()
        } else {
            decode { JsonCodec.decodeFromJsonElement(ListSerializer(HubUpdateRecord.serializer()), list) }
        }
    }

    private fun <T> read(body: String, serializer: KSerializer<T>): T =
        decode { JsonCodec.decodeFromString(serializer, body) }

    private inline fun <T> decode(block: () -> T): T = try {
        block()
    } catch (error: SerializationException) {
        throw HubFailure(HubError.Protocol, cause = error)
    } catch (error: IllegalArgumentException) {
        throw HubFailure(HubError.Protocol, cause = error)
    }

    private suspend fun call(path: String, method: String, body: JsonObject? = null): String {
        if (!isRouteCurrent()) throw HubFailure(HubError.NoNetwork)
        return connection.request(
            path = path,
            method = method,
            body = body?.toString()?.toRequestBody(JSON_MEDIA_TYPE),
            expectedRoute = expectedRoute,
        ).use { response ->
            if (!isRouteCurrent()) throw CancellationException("Hub route changed")
            if (!response.isSuccessful) throw HubFailure.from(response)
            response.body?.string().orEmpty()
        }
    }

    private companion object {
        const val BASE = "/api/v1/hub/update"
        val CHECK_ID = Regex("[0-9a-f]{32}")
        const val CHECK_POLL_MILLIS = 2_000L
        const val CHECK_WAIT_MILLIS = 13 * 60_000L
        val JSON_MEDIA_TYPE = "application/json; charset=utf-8".toMediaType()
        val UNSUPPORTED_STATUSES = setOf(404, 405, 501)
    }
}

internal data class ResolvedDeviceApi(
    val api: DeviceSettings,
    val connection: OkHttpHubConnection?,
    val hasDeviceId: Boolean,
    val isRouteCurrent: () -> Boolean,
    val savePartialPreferences: (suspend (input: Boolean?, done: DoneNotification?) -> DeviceNotificationPreferences)? = null,
)

internal fun decodeDeviceNotificationPreferences(data: JsonObject): DeviceNotificationPreferences {
    val doneWire = (data["done"] as? JsonPrimitive)?.contentOrNull
    val quietObj = data["quiet"] as? JsonObject
    val mutedValue = data["muted_managers"]
    return DeviceNotificationPreferences(
        input = (data["input"] as? JsonPrimitive)?.booleanOrNull ?: throw HubFailure(HubError.Protocol),
        done = DoneNotification.entries.firstOrNull { it.wire == doneWire } ?: throw HubFailure(HubError.Protocol),
        lockDetails = (data["lock_details"] as? JsonPrimitive)?.booleanOrNull ?: false,
        longTurnSeconds = (data["long_turn_seconds"] as? JsonPrimitive)?.intOrNull,
        doneDelaySeconds = (data["done_delay_seconds"] as? JsonPrimitive)?.intOrNull,
        liveActivity = (data["live_activity"] as? JsonPrimitive)?.booleanOrNull ?: true,
        muteWhileDesktop = (data["mute_while_desktop"] as? JsonPrimitive)?.booleanOrNull,
        mutedManagers = when (mutedValue) {
            is JsonArray -> mutedValue.mapNotNull { (it as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank) }
            JsonNull -> emptyList()
            else -> null
        },
        quiet = quietObj?.let { q ->
            QuietHours(
                enabled = (q["enabled"] as? JsonPrimitive)?.booleanOrNull ?: false,
                start = (q["start"] as? JsonPrimitive)?.contentOrNull?.takeIf { QuietHours.minutes(it) != null }
                    ?: QuietHours.DEFAULT_START,
                end = (q["end"] as? JsonPrimitive)?.contentOrNull?.takeIf { QuietHours.minutes(it) != null }
                    ?: QuietHours.DEFAULT_END,
                tz = (q["tz"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank),
            )
        },
        translate = (data["translate"] as? JsonObject)?.let {
            runCatching { JsonCodec.decodeFromJsonElement(HubTranslatePrefs.serializer(), it) }.getOrNull()
        },
    )
}

/**
 * Shared generation-fenced transport, lock, error formatting, and test-hook context used by
 * [SpatialServerUpdatesCoordinator], [SpatialPairedDevicesCoordinator], and [SpatialNotificationsCoordinator].
 */
internal class SpatialServerSettingsRuntime(
    val hubStorageLock: Any,
    val state: MutableStateFlow<SpatialUiState>,
    val defaultScope: CoroutineScope,
    val currentGenLocked: () -> Long,
    val isCurrentHubGen: (Long) -> Boolean,
    val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    val activeTokenLocked: () -> String?,
    val activeDeviceIdLocked: () -> String?,
    val activeScopeLocked: () -> CoroutineScope?,
    val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
) {
    internal var hubUpdatesOverride: HubUpdates? = null
    internal var deviceSettingsOverride: DeviceSettings? = null
    internal var partialDevicePrefsSaveOverride: (suspend (input: Boolean?, done: DoneNotification?) -> DeviceNotificationPreferences)? = null
    internal var beforeStartDispatchHookForTest: (() -> Unit)? = null
    internal var beforeCancelDispatchHookForTest: (() -> Unit)? = null
    internal var beforeAutoDispatchHookForTest: (() -> Unit)? = null
    internal var beforeRefreshCommitLockHookForTest: (() -> Unit)? = null
    internal var updatesRouteCurrentOverrideForTest: (() -> Boolean)? = null

    fun buildUpdatesApiLocked(hubGen: Long): ResolvedUpdatesApi? {
        hubUpdatesOverride?.let {
            val routeCheck = updatesRouteCurrentOverrideForTest
            return ResolvedUpdatesApi(
                api = it,
                connection = null,
                isRouteCurrent = { isCurrentHubGen(hubGen) && (routeCheck?.invoke() ?: true) },
            )
        }
        val conn = activeLiveConnectionLocked() ?: return null
        val route = conn.route.value ?: return null
        val isRouteCurrent: () -> Boolean = {
            isCurrentHubGen(hubGen) &&
                synchronized(hubStorageLock) { activeLiveConnectionLocked() === conn } &&
                conn.route.value === route
        }
        return ResolvedUpdatesApi(
            api = RouteBoundHttpHubUpdates(
                connection = conn,
                expectedRoute = route,
                isRouteCurrent = isRouteCurrent,
            ),
            connection = conn,
            isRouteCurrent = isRouteCurrent,
        )
    }

    fun buildDeviceApiLocked(hubGen: Long): ResolvedDeviceApi? {
        deviceSettingsOverride?.let {
            return ResolvedDeviceApi(
                api = it,
                connection = null,
                hasDeviceId = true,
                isRouteCurrent = { isCurrentHubGen(hubGen) },
                savePartialPreferences = partialDevicePrefsSaveOverride,
            )
        }
        val conn = activeLiveConnectionLocked() ?: return null
        // Require a verified connection route; never fall back to an unverified stored URL during reconnection or mismatch.
        val route = conn.route.value ?: return null
        val address = route.endpoint.url.takeIf(String::isNotBlank) ?: return null
        val token = activeTokenLocked()?.takeIf(String::isNotBlank) ?: return null
        val deviceId = activeDeviceIdLocked()?.trim().orEmpty()
        val isRouteCurrent: () -> Boolean = {
            isCurrentHubGen(hubGen) &&
                synchronized(hubStorageLock) { activeLiveConnectionLocked() === conn } &&
                conn.route.value === route
        }
        val api = HttpDeviceSettings(
            baseUrl = address,
            token = token,
            preferenceDeviceId = deviceId,
            client = conn.http.client,
            isCurrent = isRouteCurrent,
        )
        val partialSaver: (suspend (Boolean?, DoneNotification?) -> DeviceNotificationPreferences)? =
            if (deviceId.isEmpty()) {
                null
            } else {
                { input, done ->
                    if (!isRouteCurrent()) throw CancellationException("Pairing or route changed")
                    val path = HttpUrl.Builder()
                        .scheme("https")
                        .host("hub.local")
                        .addPathSegment("api")
                        .addPathSegment("v1")
                        .addPathSegment("devices")
                        .addPathSegment(deviceId)
                        .addPathSegment("prefs")
                        .build()
                        .encodedPath
                    val payload = SpatialServerSettingsModel.partialNotificationPrefsPayload(
                        input = input,
                        done = done,
                    )
                    val body = payload.toString().toRequestBody("application/json; charset=utf-8".toMediaType())
                    conn.request(
                        path = path,
                        method = "PUT",
                        body = body,
                        expectedRoute = route,
                    ).use { response ->
                        if (!isRouteCurrent()) throw CancellationException("Pairing or route changed")
                        if (!response.isSuccessful) throw HubFailure.from(response)
                        val text = response.body?.string().orEmpty()
                        val obj = try {
                            if (text.isBlank()) JsonObject(emptyMap()) else JsonCodec.parseToJsonElement(text).jsonObject
                        } catch (error: SerializationException) {
                            throw HubFailure(HubError.Protocol, cause = error)
                        } catch (error: IllegalArgumentException) {
                            throw HubFailure(HubError.Protocol, cause = error)
                        }
                        decodeDeviceNotificationPreferences(obj)
                    }
                }
            }
        return ResolvedDeviceApi(
            api = api,
            connection = conn,
            hasDeviceId = deviceId.isNotEmpty(),
            isRouteCurrent = isRouteCurrent,
            savePartialPreferences = partialSaver,
        )
    }

    fun isUnavailableMode(mode: WorkspaceMode): Boolean =
        mode == WorkspaceMode.Unpaired || (mode as? WorkspaceMode.Live)?.connectionState == ConnectionState.Revoked

    fun formatSettingsError(
        err: Throwable,
        languageTag: String,
        isWrite: Boolean = false,
    ): String {
        if (err is HubUpdateSyncStaleException) return "server_update_sync_stale"
        val formatted = SpatialErrorFormatting.formatUserFacingError(
            error = err,
            languageTag = languageTag,
            includeDeliveryDoubt = isWrite,
        )
        if (isWrite && formatted == "hub_err_unknown") {
            return "settings_err_uncertain"
        }
        return formatted
    }

    fun handlePairingExpired(
        err: Throwable?,
        hubGen: Long,
        conn: OkHttpHubConnection?,
        isRouteCurrent: (() -> Boolean)? = null,
    ) {
        if (err is HubFailure && err.kind == HubError.PairingExpired && conn != null) {
            val stillCurrent = synchronized(hubStorageLock) {
                currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn
            } && (isRouteCurrent == null || isRouteCurrent())
            if (stillCurrent) conn.revoke()
        }
    }

    suspend fun <T> runNetworkCall(isOverride: Boolean, block: suspend () -> T): T =
        if (isOverride) block() else withContext(ioDispatcher) { block() }
}
