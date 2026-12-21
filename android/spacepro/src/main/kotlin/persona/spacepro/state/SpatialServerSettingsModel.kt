package persona.spacepro.state

import java.util.TimeZone
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.CoreText
import persona.core.contracts.api.DeviceNotificationPreferences
import persona.core.contracts.api.DoneNotification
import persona.core.contracts.api.HubRelease
import persona.core.contracts.api.HubUpdateRecord
import persona.core.contracts.api.HubUpdateStatus
import persona.core.contracts.api.PairedDevice
import persona.core.contracts.api.PairedDevices
import persona.core.contracts.api.QuietHours
import persona.core.hub.HubFailure

/** Validation outcome for HH:MM quiet-hours input before persisting to the Persona server. */
sealed interface QuietHoursValidation {
    data class Valid(val start: String, val end: String) : QuietHoursValidation
    data object InvalidTimeFormat : QuietHoursValidation
    data object EmptyWindow : QuietHoursValidation
    data object Unsupported : QuietHoursValidation
}

/** Structured compatibility impact derived from a 409/preflight [HubUpdateStatus]. */
data class ClientCompatImpact(
    val newlyIncompatibleCount: Int,
    val previouslyIncompatibleCount: Int,
    val onlineNewlyIncompatibleCount: Int,
)

/** Identity, safety warnings, compatibility impact, and confirmation token of the displayed update candidate, revalidated before calling `api.start`. */
data class UpdateCandidateFingerprint(
    val version: String,
    val build: Long,
    val candidateId: String?,
    val bad: Boolean,
    val held: String?,
    val upgrade: persona.core.contracts.generated.HubUpgradeStatus? = null,
    val confirmClientCompat: String? = null,
) {
    /** Release identity ignoring compatibility impact and confirmation token. */
    fun releaseOnly(): UpdateCandidateFingerprint = copy(upgrade = null, confirmClientCompat = null)

    /** Release + compatibility impact ignoring confirmation token (for matching tokenless server pushes). */
    fun withoutToken(): UpdateCandidateFingerprint = copy(confirmClientCompat = null)
}

/** Identity of the active in-progress server update targeted by Cancel, revalidated before calling `api.cancel()`. */
data class UpdateCancelTarget(
    val version: String,
    val build: Long,
    val latestVersion: String?,
    val latestBuild: Long?,
    val candidateId: String?,
    val attemptId: String?,
    val epoch: String? = null,
)

/** Unsaved Quiet Hours editor draft persisted across LazyColumn disposal and Settings section switches. */
data class QuietHoursDraft(
    val enabled: Boolean,
    val start: String,
    val end: String,
    val validationError: QuietHoursValidation? = null,
)

/**
 * Immutable Wave 19 Settings state for native Persona Server Updates, Paired Devices,
 * and Notification / Quiet-Hours management.
 */
data class SpatialServerSettingsState(
    val hubGeneration: Long = 0L,
    // 1. Persona Server Updates
    val updatesLoaded: Boolean = false,
    val updatesLoading: Boolean = false,
    val updatesBusy: Boolean = false,
    val updatesChecking: Boolean = false,
    val updatesSupported: Boolean = true,
    val updateStatus: HubUpdateStatus? = null,
    val updatesStatusStale: Boolean = false,
    val updateHistory: List<HubUpdateRecord> = emptyList(),
    val updateHistoryStale: Boolean = false,
    val pendingCompatConfirmStatus: HubUpdateStatus? = null,
    val pendingCompatNow: Boolean = false,
    val updatesError: String? = null,
    val updatesHardBlocked: Boolean = false,
    // 2. Paired Devices
    val devicesLoaded: Boolean = false,
    val devicesLoading: Boolean = false,
    val devicesSupported: Boolean = true,
    val devicesTemporarilyUnavailable: Boolean = false,
    val devicesUnsupportedReason: String? = null,
    val pairedDevices: PairedDevices? = null,
    val localDeviceId: String? = null,
    val revokingDeviceIds: Set<String> = emptySet(),
    val pendingRevokeDeviceId: String? = null,
    val devicesError: String? = null,
    val deviceRevokeErrors: Map<String, String> = emptyMap(),
    // 3. Notifications & Quiet Hours
    val notificationsLoaded: Boolean = false,
    val notificationsLoading: Boolean = false,
    val notificationsBusy: Boolean = false,
    val notificationsRefreshVersion: Long = 0L,
    val devicePrefsAvailable: Boolean = true,
    val devicePrefs: DeviceNotificationPreferences? = null,
    val devicePrefsFetchFailed: Boolean = false,
    val devicePrefsFetchError: String? = null,
    val devicePrefsError: String? = null,
    val quietHoursSaveFailed: Boolean = false,
    val quietHoursError: String? = null,
    val quietHoursDraft: QuietHoursDraft? = null,
    val lowDistractionSupported: Boolean = false,
    val lowDistractionEnabled: Boolean = false,
    val lowDistractionFetchFailed: Boolean = false,
    val lowDistractionFetchError: String? = null,
    val lowDistractionError: String? = null,
) {
    val notificationsError: String?
        get() = devicePrefsFetchError ?: lowDistractionFetchError

    override fun toString(): String =
        "SpatialServerSettingsState(hubGeneration=$hubGeneration, updatesLoaded=$updatesLoaded, " +
            "updatesSupported=$updatesSupported, devicesLoaded=$devicesLoaded, devicesSupported=$devicesSupported, " +
            "notificationsLoaded=$notificationsLoaded, devicePrefsAvailable=$devicePrefsAvailable, " +
            "lowDistractionSupported=$lowDistractionSupported, hasPendingCompat=${pendingCompatConfirmStatus != null})"
}

/** Pure Kotlin validation, eligibility, and offline Demo helpers for Wave 19 Server Settings. */
object SpatialServerSettingsModel {
    internal const val DEMO_CURRENT_DEVICE_ID = "dev_pico_a1b2c3"
    internal const val DEMO_MAC_DEVICE_ID = "dev_mac_d4e5f6"
    internal const val DEMO_IPHONE_DEVICE_ID = "dev_ios_7890ab"
    internal const val DEMO_RELEASE_NOTES_SENTINEL = "__spacepro_demo_release_notes__"

    /**
     * Returns a compact distinguishing identifier for a paired device row and its revocation prompt.
     * Falls back to the full ID whenever two active devices share the same 6-character suffix.
     */
    fun shortDeviceId(deviceId: String, allDeviceIds: Collection<String> = emptyList()): String? {
        val clean = deviceId.trim()
        if (clean.isEmpty()) return null
        if (clean.length <= 8) return "#$clean"
        val suffix = clean.takeLast(6)
        val collides = allDeviceIds.count { it.trim().takeLast(6) == suffix } > 1
        return if (collides) "#$clean" else "#$suffix"
    }

    /** True when a write outcome is ambiguous (delivery uncertain, timeout, transport failure, or 5xx). */
    fun isAmbiguousWriteError(err: Throwable): Boolean = when (err) {
        is HubFailure -> err.delivered == "unknown" ||
            err.code == "assistant_in_doubt" ||
            err.status == null ||
            err.status == 408 ||
            (err.status ?: 0) >= 500
        else -> true
    }

    fun isCurrentDevice(
        devices: PairedDevices?,
        deviceId: String,
        localDeviceId: String? = null,
    ): Boolean {
        val cleanId = deviceId.trim()
        if (cleanId.isEmpty()) return false
        val serverCurrentId = devices?.currentId?.trim().orEmpty()
        if (serverCurrentId.isNotEmpty() && serverCurrentId == cleanId) return true
        val knownLocalId = localDeviceId?.trim().orEmpty()
        return knownLocalId.isNotEmpty() && knownLocalId == cleanId
    }

    fun hasResolvedCurrentDevice(
        devices: PairedDevices?,
        localDeviceId: String? = null,
    ): Boolean = !devices?.currentId.isNullOrBlank() || !localDeviceId.isNullOrBlank()

    fun canRevokeDevice(
        devices: PairedDevices?,
        device: PairedDevice,
        localDeviceId: String? = null,
    ): Boolean =
        hasResolvedCurrentDevice(devices, localDeviceId) &&
            device.id.isNotBlank() &&
            device.revokedAt.isNullOrBlank() &&
            !isCurrentDevice(devices, device.id, localDeviceId)

    fun isFailedStatus(status: HubUpdateStatus?): Boolean =
        status != null && (
            !status.error.isNullOrBlank() ||
                status.state.equals("failed", ignoreCase = true) ||
                status.state.equals("error", ignoreCase = true)
            )

    /** True when the server is actively checking for updates or executing an update phase. */
    fun isInProgress(status: HubUpdateStatus?): Boolean {
        if (status == null) return false
        if (status.working) return true
        val phase = status.state.trim().lowercase()
        return phase == "checking" || phase == "staging" || phase == "applying"
    }

    fun canStartUpdate(status: HubUpdateStatus?): Boolean =
        status != null &&
            status.canUpdate &&
            !isInProgress(status) &&
            !status.isHardBlocked &&
            !isFailedStatus(status) &&
            status.latest?.newer == true

    fun canCancelUpdate(status: HubUpdateStatus?): Boolean =
        status != null && status.working && status.canCancel && !status.cancelling

    /** Extracts the active update identity (including epoch, candidateId, latest release, and install attempt ID) targeted by Cancel. */
    fun cancelTarget(status: HubUpdateStatus?): UpdateCancelTarget? {
        if (status == null) return null
        return UpdateCancelTarget(
            version = status.version,
            build = status.build,
            latestVersion = status.latest?.version?.trim()?.takeIf(String::isNotEmpty),
            latestBuild = status.latest?.build,
            candidateId = status.upgrade?.candidateId?.raw?.trim()?.takeIf(String::isNotEmpty),
            attemptId = status.upgrade?.attempt?.id?.raw?.trim()?.takeIf(String::isNotEmpty),
            epoch = status.upgrade?.epoch?.raw?.trim()?.takeIf(String::isNotEmpty),
        )
    }

    /** True only when a 409/preflight conflict carries a scoped confirmation token for a newer release, canUpdate is true, and is NOT checking/working, hard-blocked, or failed. */
    fun canConfirmClientCompat(status: HubUpdateStatus?): Boolean =
        status != null &&
            status.canUpdate &&
            status.latest?.newer == true &&
            !isInProgress(status) &&
            !status.isHardBlocked &&
            !isFailedStatus(status) &&
            status.isClientCompatWarning &&
            !status.confirmClientCompat.isNullOrBlank()

    /** Extracts the displayed update candidate identity, warning flags, compatibility impact, and confirmation token so install can revalidate before starting. */
    fun candidateFingerprint(status: HubUpdateStatus?): UpdateCandidateFingerprint? {
        val latest = status?.latest?.takeIf { it.newer } ?: return null
        return UpdateCandidateFingerprint(
            version = latest.version,
            build = latest.build,
            candidateId = status.upgrade?.candidateId?.raw?.takeIf(String::isNotBlank),
            bad = latest.bad,
            held = latest.held?.trim()?.takeIf(String::isNotEmpty),
            upgrade = status.upgrade,
            confirmClientCompat = status.confirmClientCompat?.trim()?.takeIf(String::isNotEmpty),
        )
    }

    /**
     * Canonical token-protection key used identically for both recording and lookup, regardless of `latest.newer`,
     * broadcast-redacted fields (`affectedClients`, `checks`), revision bumps, compatibility counts, transient
     * install `attempt` metadata, or `bad`/`held` flags.
     */
    fun tokenRequirementKey(status: HubUpdateStatus?): UpdateCandidateFingerprint? {
        if (status == null) return null
        val latest = status.latest
        val candidateId = status.upgrade?.candidateId?.raw?.takeIf(String::isNotBlank)
        if (latest == null && candidateId == null) return null
        return UpdateCandidateFingerprint(
            version = latest?.version.orEmpty(),
            build = latest?.build ?: 0L,
            candidateId = candidateId,
            bad = false,
            held = null,
            upgrade = status.upgrade?.copy(
                revision = 0,
                newlyIncompatibleCount = null,
                previouslyIncompatibleCount = null,
                affectedClients = null,
                checks = null,
                attempt = null,
            ),
            confirmClientCompat = null,
        )
    }

    /**
     * True when [incoming] carries a strictly older [HubUpgradeStatus.revision] within the exact same
     * non-blank [HubUpgradeStatus.epoch] as [current], meaning [incoming] is a delayed out-of-order replay.
     */
    fun isOlderUpgradeRevision(
        current: HubUpdateStatus?,
        incoming: HubUpdateStatus?,
    ): Boolean {
        val curUpg = current?.upgrade ?: return false
        val incUpg = incoming?.upgrade ?: return false
        val curEpoch = curUpg.epoch.raw.trim()
        val incEpoch = incUpg.epoch.raw.trim()
        if (curEpoch.isEmpty() || curEpoch != incEpoch) return false
        return curUpg.revision > 0 && incUpg.revision < curUpg.revision
    }

    /**
     * True when [incoming] represents the same compatibility impact as [authorized], allowing redacted
     * WebSocket broadcasts (which carry no confirmation token and omit `affectedClients` / scrub check details)
     * to match the exact same `(epoch, revision, candidateId, risk, counts)` without discarding valid
     * confirmation state, while still failing closed on any genuine revision, risk, count, or unredacted detail change.
     */
    fun isMatchingCompatUpgrade(
        incoming: persona.core.contracts.generated.HubUpgradeStatus?,
        authorized: persona.core.contracts.generated.HubUpgradeStatus?,
        incomingHasToken: Boolean,
    ): Boolean {
        if (incoming == authorized) return true
        if (incoming == null || authorized == null) return false
        val incEpoch = incoming.epoch.raw.trim()
        val authEpoch = authorized.epoch.raw.trim()
        if (incEpoch != authEpoch) return false
        if (incoming.revision != authorized.revision) return false
        if (incoming.candidateId?.raw?.trim() != authorized.candidateId?.raw?.trim()) return false
        if (incoming.risk != authorized.risk) return false
        if (incoming.newlyIncompatibleCount != authorized.newlyIncompatibleCount) return false
        if (incoming.previouslyIncompatibleCount != authorized.previouslyIncompatibleCount) return false
        if (incoming.attempt?.phase != authorized.attempt?.phase) return false
        val sameVersionedSnapshot = incEpoch.isNotEmpty() && incoming.revision > 0
        val redactedBroadcast = !incomingHasToken && sameVersionedSnapshot
        val clientsMatch = incoming.affectedClients == authorized.affectedClients ||
            (redactedBroadcast && incoming.affectedClients.isNullOrEmpty())
        if (!clientsMatch) return false
        return incoming.checks == authorized.checks || redactedBroadcast
    }

    /** Preserves authorized detail fields (`affectedClients`, `checks`) when committing a matching versioned redacted broadcast. */
    fun mergeRedactedUpgrade(
        incoming: persona.core.contracts.generated.HubUpgradeStatus?,
        authorized: persona.core.contracts.generated.HubUpgradeStatus?,
    ): persona.core.contracts.generated.HubUpgradeStatus? {
        if (incoming == null || authorized == null) return incoming
        val sameVersionedSnapshot = incoming.epoch.raw.trim().isNotEmpty() &&
            incoming.epoch.raw.trim() == authorized.epoch.raw.trim() &&
            incoming.revision > 0 &&
            incoming.revision == authorized.revision
        if (!sameVersionedSnapshot) return incoming
        val nextClients = if (incoming.affectedClients.isNullOrEmpty() && !authorized.affectedClients.isNullOrEmpty()) {
            authorized.affectedClients
        } else {
            incoming.affectedClients
        }
        val nextChecks = if (!authorized.checks.isNullOrEmpty()) {
            authorized.checks
        } else {
            incoming.checks
        }
        return incoming.copy(
            affectedClients = nextClients,
            checks = nextChecks,
        )
    }

    /**
     * True when [push] carries no new update semantics compared to [baseline]: either verbatim equality
     * or a matching versioned redacted broadcast projection of the exact same `(epoch, revision)` snapshot.
     */
    fun isEquivalentPushToStatus(
        push: HubUpdateStatus,
        baseline: HubUpdateStatus,
    ): Boolean {
        if (push == baseline) return true
        if (!push.confirmClientCompat.isNullOrBlank()) return false
        if (push.version != baseline.version ||
            push.build != baseline.build ||
            push.channel != baseline.channel ||
            effectiveUpdateSource(push) != effectiveUpdateSource(baseline) ||
            (push.development?.configured == true) != (baseline.development?.configured == true) ||
            push.state != baseline.state ||
            push.canUpdate != baseline.canUpdate ||
            push.canCancel != baseline.canCancel ||
            push.cancelling != baseline.cancelling ||
            push.auto != baseline.auto ||
            push.autoNotice != baseline.autoNotice ||
            push.error != baseline.error
        ) {
            return false
        }
        val pLatest = push.latest
        val bLatest = baseline.latest
        if (pLatest?.version != bLatest?.version ||
            pLatest?.build != bLatest?.build ||
            pLatest?.newer != bLatest?.newer ||
            pLatest?.bad != bLatest?.bad ||
            pLatest?.held != bLatest?.held
        ) {
            return false
        }
        val pUpg = push.upgrade ?: return false
        val bUpg = baseline.upgrade ?: return false
        val pEpoch = pUpg.epoch.raw.trim()
        if (pEpoch.isEmpty() || pEpoch != bUpg.epoch.raw.trim() || pUpg.revision <= 0 || pUpg.revision != bUpg.revision) {
            return false
        }
        return isMatchingCompatUpgrade(pUpg, bUpg, incomingHasToken = false)
    }

    /** True when [incoming] targets the exact same candidate & compatibility impact as [authorized], allowing redacted broadcasts. */
    fun matchesCandidateCompatProjection(
        incoming: HubUpdateStatus,
        authorized: HubUpdateStatus,
    ): Boolean {
        val incFp = candidateFingerprint(incoming) ?: return false
        val authFp = candidateFingerprint(authorized) ?: return false
        return incFp.releaseOnly() == authFp.releaseOnly() &&
            incFp.bad == authFp.bad &&
            incFp.held == authFp.held &&
            isMatchingCompatUpgrade(
                incoming = incoming.upgrade,
                authorized = authorized.upgrade,
                incomingHasToken = !incoming.confirmClientCompat.isNullOrBlank(),
            )
    }

    /** Summarizes newly vs previously incompatible paired apps from [HubUpdateStatus.upgrade]. */
    fun clientCompatImpact(status: HubUpdateStatus): ClientCompatImpact {
        val upgrade = status.upgrade ?: return ClientCompatImpact(0, 0, 0)
        val clients = upgrade.affectedClients.orEmpty()
        val newly = upgrade.newlyIncompatibleCount
            ?: clients.count { !it.previouslyIncompatible }
        val previously = upgrade.previouslyIncompatibleCount
            ?: clients.count { it.previouslyIncompatible }
        val onlineNewly = clients.count { it.online && !it.previouslyIncompatible }
        return ClientCompatImpact(
            newlyIncompatibleCount = newly.coerceAtLeast(0),
            previouslyIncompatibleCount = previously.coerceAtLeast(0),
            onlineNewlyIncompatibleCount = onlineNewly.coerceAtLeast(0),
        )
    }

    /** Normalizes the hub's effective update source (`release`, `beta`, `web-dev`) matching server/internal/hub/selfupdate.go. */
    fun effectiveUpdateSource(status: HubUpdateStatus?): String? {
        if (status == null) return null
        val explicit = status.source?.trim()?.lowercase().orEmpty()
        if (explicit.isNotEmpty()) return explicit
        return when (status.channel.trim().lowercase()) {
            "beta" -> "beta"
            "web-dev" -> "web-dev"
            "release", "docker" -> "release"
            else -> "release"
        }
    }

    /** True when automatic updates on [status] control development automatic adoption (`web-dev`). */
    fun isDevelopmentUpdateSource(status: HubUpdateStatus?): Boolean =
        effectiveUpdateSource(status) == "web-dev"

    /** Builds a partial `PUT /api/v1/devices/{id}/prefs` JSON payload containing ONLY explicitly edited fields. */
    fun partialNotificationPrefsPayload(
        input: Boolean? = null,
        done: DoneNotification? = null,
    ): JsonObject = buildJsonObject {
        input?.let { put("input", it) }
        done?.let { put("done", it.wire) }
    }

    /** Validates and normalizes start/end clock inputs ("HH:MM"), rejecting empty windows when enabled. */
    fun validateQuietHours(
        enabled: Boolean,
        rawStart: String,
        rawEnd: String,
    ): QuietHoursValidation {
        val startMinutes = QuietHours.minutes(rawStart.trim()) ?: return QuietHoursValidation.InvalidTimeFormat
        val endMinutes = QuietHours.minutes(rawEnd.trim()) ?: return QuietHoursValidation.InvalidTimeFormat
        if (enabled && startMinutes == endMinutes) {
            return QuietHoursValidation.EmptyWindow
        }
        return QuietHoursValidation.Valid(
            start = QuietHours.clock(startMinutes),
            end = QuietHours.clock(endMinutes),
        )
    }

    fun demoUpdateStatus(): HubUpdateStatus = HubUpdateStatus(
        version = "1.14.0",
        build = 1400,
        channel = "release",
        canUpdate = true,
        latest = HubRelease(
            version = "1.14.2",
            build = 1402,
            released = "2026-12-17T08:00:00Z",
            notes = DEMO_RELEASE_NOTES_SENTINEL,
            newer = true,
        ),
        state = "available",
        auto = false,
        lastCheck = "2026-12-18T08:30:00Z",
    )

    fun demoUpdateHistory(): List<HubUpdateRecord> = listOf(
        HubUpdateRecord(
            fromVersion = "1.13.4",
            toVersion = "1.14.0",
            toBuild = 1400,
            started = "2026-12-10T03:00:00Z",
            ended = "2026-12-10T03:01:12Z",
            result = "updated",
            auto = true,
        ),
    )

    fun demoPairedDevices(): PairedDevices = PairedDevices(
        currentId = DEMO_CURRENT_DEVICE_ID,
        devices = listOf(
            PairedDevice(
                id = DEMO_CURRENT_DEVICE_ID,
                name = "PICO Space Pro",
                kind = "headset",
                role = "full",
                platform = "pico",
                lastSeen = "2026-12-18T10:00:00Z",
            ),
            PairedDevice(
                id = DEMO_MAC_DEVICE_ID,
                name = "Mac Studio Desktop",
                kind = "desktop",
                role = "full",
                platform = "macos",
                lastSeen = "2026-12-18T09:58:00Z",
            ),
            PairedDevice(
                id = DEMO_IPHONE_DEVICE_ID,
                name = "iPhone 16 Pro",
                kind = "phone",
                role = "full",
                platform = "ios",
                lastSeen = "2026-12-17T22:15:00Z",
            ),
        ),
        onlineIds = setOf(DEMO_CURRENT_DEVICE_ID, DEMO_MAC_DEVICE_ID),
    )

    fun demoNotificationPrefs(): DeviceNotificationPreferences = DeviceNotificationPreferences(
        input = true,
        done = DoneNotification.Long,
        quiet = QuietHours(
            enabled = true,
            start = QuietHours.DEFAULT_START,
            end = QuietHours.DEFAULT_END,
            tz = TimeZone.getDefault().id,
        ),
    )
}
