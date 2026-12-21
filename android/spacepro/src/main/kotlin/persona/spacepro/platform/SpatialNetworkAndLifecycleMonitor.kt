package persona.spacepro.platform

import android.app.Activity
import android.app.Application
import android.content.Context
import android.content.pm.PackageManager
import android.net.ConnectivityManager
import android.net.IpPrefix
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.os.Build
import android.os.Bundle
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import persona.core.hub.HubNetwork
import persona.core.hub.HubNetworkTransport
import java.net.InetAddress
import java.util.Collections
import java.util.IdentityHashMap
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Pure JVM-testable network classification, bounded race-retry capture, and local-host matching helpers
 * for PICO Space Pro.
 */
internal object SpatialNetworkClassifier {
    const val LOCAL_NETWORK_PERMISSION: String = "android.permission.ACCESS_LOCAL_NETWORK"
    const val FALLBACK_NETWORK_ID: String = "spacepro"
    const val OFFLINE_NETWORK_ID: String = "offline"
    const val DEFAULT_STABLE_CAPTURE_ATTEMPTS: Int = 3

    fun classifyTransport(hasWifi: Boolean, hasCellular: Boolean): HubNetworkTransport = when {
        hasWifi -> HubNetworkTransport.Wifi
        hasCellular -> HubNetworkTransport.Cellular
        else -> HubNetworkTransport.Other
    }

    fun buildHubNetwork(
        networkId: String?,
        hasWifi: Boolean,
        hasCellular: Boolean,
        needsLocalNetworkPermission: Boolean,
        localNetworkPermissionGranted: Boolean,
        localHosts: Set<String> = emptySet(),
    ): HubNetwork = HubNetwork(
        id = networkId?.takeIf(String::isNotBlank) ?: OFFLINE_NETWORK_ID,
        available = !networkId.isNullOrBlank(),
        homeWifi = needsLocalNetworkPermission,
        localNetworkPermissionGranted = localNetworkPermissionGranted,
        localHosts = localHosts,
        transport = classifyTransport(hasWifi = hasWifi, hasCellular = hasCellular),
    )

    fun extractCandidateHosts(candidateUrls: List<String>): Set<String> = buildSet {
        for (url in candidateUrls) {
            val host = url.trim().toHttpUrlOrNull()?.host?.takeIf(String::isNotBlank) ?: continue
            add(host)
        }
    }

    fun findLocalHosts(
        candidateUrls: List<String>,
        resolveAddresses: (String) -> List<InetAddress>,
        isLocalAddress: (InetAddress) -> Boolean,
    ): Set<String> {
        val hosts = extractCandidateHosts(candidateUrls)
        if (hosts.isEmpty()) return emptySet()
        return buildSet {
            for (host in hosts) {
                val addresses = runCatching { resolveAddresses(host) }.getOrDefault(emptyList())
                if (addresses.any { addr -> runCatching { isLocalAddress(addr) }.getOrDefault(false) }) {
                    add(host)
                }
            }
        }
    }

    /**
     * Captures a network snapshot and verifies the active network did not transition during capture
     * (e.g. during DNS resolution or `onLost(A)` racing with `onAvailable(B)`). Retries up to
     * [maxAttempts] times before returning `null` so a single handoff transition never drops the
     * final active network state.
     */
    fun <T> captureWithStabilityRetry(
        maxAttempts: Int = DEFAULT_STABLE_CAPTURE_ATTEMPTS,
        lostToken: T? = null,
        readActive: () -> T?,
        buildSnapshot: (T?) -> HubNetwork,
    ): HubNetwork? {
        val attempts = maxAttempts.coerceAtLeast(1)
        var ignored = lostToken
        repeat(attempts) {
            val before = readActive()?.takeIf { it != ignored }
            val snapshot = buildSnapshot(before)
            val afterRaw = readActive()
            val after = afterRaw?.takeIf { it != ignored }
            if (after == before) {
                return snapshot
            }
            // If the platform moved on to a distinct live network, clear the stale lost-token filter on retry.
            if (afterRaw != null && afterRaw != ignored) {
                ignored = null
            }
        }
        return null
    }
}

/**
 * Thread-safe, identity-keyed multi-window activity foreground tracker.
 *
 * PICO Space Pro can run multiple activities simultaneously (e.g., `LaunchActivity` + QR scanner,
 * voice permission, or camera capture). Tracking active instances by object identity ensures:
 * - Duplicate `onActivityStarted` callbacks for the same activity never double-count.
 * - Switching between two in-app activities (`1 -> 2 -> 1`) never spuriously drops foreground cadence.
 * - `onActivityDestroyed` cleans up even if a platform edge case skipped `onActivityStopped`.
 */
internal class SpatialForegroundTracker(
    private val lock: Any = Any(),
) {
    internal data class Transition(
        val isForeground: Boolean,
        val becameForeground: Boolean,
        val changed: Boolean,
    )

    private val startedTokens: MutableSet<Any> = Collections.newSetFromMap(IdentityHashMap())

    val isForeground: Boolean
        get() = synchronized(lock) { startedTokens.isNotEmpty() }

    val startedCount: Int
        get() = synchronized(lock) { startedTokens.size }

    fun onActivityStarted(activityToken: Any): Transition = synchronized(lock) {
        val wasForeground = startedTokens.isNotEmpty()
        startedTokens.add(activityToken)
        val nowForeground = startedTokens.isNotEmpty()
        Transition(
            isForeground = nowForeground,
            becameForeground = !wasForeground && nowForeground,
            changed = wasForeground != nowForeground,
        )
    }

    fun onActivityStopped(activityToken: Any): Transition = synchronized(lock) {
        val wasForeground = startedTokens.isNotEmpty()
        startedTokens.remove(activityToken)
        val nowForeground = startedTokens.isNotEmpty()
        Transition(
            isForeground = nowForeground,
            becameForeground = false,
            changed = wasForeground != nowForeground,
        )
    }

    fun onActivityDestroyed(activityToken: Any): Transition = onActivityStopped(activityToken)

    fun reset() = synchronized(lock) {
        startedTokens.clear()
    }
}

/**
 * Captures the current Android [HubNetwork] snapshot for a hub's candidate URLs.
 * Returning `null` indicates the active system network kept flapping across retries so the caller
 * should skip applying an unstable snapshot.
 */
internal fun interface SpatialNetworkSnapshotProvider {
    fun capture(context: Context?, candidateUrls: List<String>, lostNetwork: Network?): HubNetwork?
}

/**
 * Wires Android's live `ConnectivityManager` default network callback and multi-activity foreground
 * lifecycle callbacks into `SpatialAppController`, with automatic callback re-registration on foreground
 * wake if initial registration failed transiently.
 */
internal class SpatialSystemConnectivityMonitor(
    private val application: Application,
    private val onForegroundChanged: (foreground: Boolean, wake: Boolean) -> Unit,
    private val onNetworkChanged: (lostNetwork: Network?) -> Unit,
    private val onCallbackRegistrationChanged: (Boolean) -> Unit = {},
) {
    private val started = AtomicBoolean(false)
    private val callbackLock = Any()
    private val foregroundTracker = SpatialForegroundTracker()
    private val callbackRegistered = AtomicBoolean(false)
    @Volatile
    private var registeredConnectivityManager: ConnectivityManager? = null
    @Volatile
    private var registeredNetworkCallback: ConnectivityManager.NetworkCallback? = null

    private val lifecycleCallbacks = object : Application.ActivityLifecycleCallbacks {
        override fun onActivityCreated(activity: Activity, savedInstanceState: Bundle?) = Unit
        override fun onActivityResumed(activity: Activity) = Unit
        override fun onActivityPaused(activity: Activity) = Unit
        override fun onActivitySaveInstanceState(activity: Activity, outState: Bundle) = Unit

        override fun onActivityStarted(activity: Activity) {
            val transition = foregroundTracker.onActivityStarted(activity)
            if (transition.changed) {
                if (transition.becameForeground && !callbackRegistered.get()) {
                    ensureNetworkCallbackRegistered()
                }
                onForegroundChanged(transition.isForeground, transition.becameForeground)
                if (transition.becameForeground) {
                    onNetworkChanged(null)
                }
            }
        }

        override fun onActivityStopped(activity: Activity) {
            val transition = foregroundTracker.onActivityStopped(activity)
            if (transition.changed) {
                onForegroundChanged(transition.isForeground, false)
            }
        }

        override fun onActivityDestroyed(activity: Activity) {
            val transition = foregroundTracker.onActivityDestroyed(activity)
            if (transition.changed) {
                onForegroundChanged(transition.isForeground, false)
            }
        }
    }

    fun start() {
        if (!started.compareAndSet(false, true)) return
        application.registerActivityLifecycleCallbacks(lifecycleCallbacks)
        ensureNetworkCallbackRegistered()
        onNetworkChanged(null)
    }

    fun stop() {
        if (!started.compareAndSet(true, false)) return
        val _ = runCatching { application.unregisterActivityLifecycleCallbacks(lifecycleCallbacks) }
        val (cm, callback) = synchronized(callbackLock) {
            val pair = registeredConnectivityManager to registeredNetworkCallback
            registeredConnectivityManager = null
            registeredNetworkCallback = null
            callbackRegistered.set(false)
            pair
        }
        onCallbackRegistrationChanged(false)
        if (cm != null && callback != null) {
            val _ = runCatching { cm.unregisterNetworkCallback(callback) }
        }
        foregroundTracker.reset()
    }

    private fun ensureNetworkCallbackRegistered() {
        val registeredNow = synchronized(callbackLock) {
            if (!started.get() || callbackRegistered.get()) return
            val cm = runCatching { application.getSystemService(ConnectivityManager::class.java) }.getOrNull()
                ?: return@synchronized false
            val callback = object : ConnectivityManager.NetworkCallback() {
                override fun onAvailable(network: Network) = onNetworkChanged(null)
                override fun onLost(network: Network) = onNetworkChanged(network)
                override fun onCapabilitiesChanged(network: Network, capabilities: NetworkCapabilities) =
                    onNetworkChanged(null)
                override fun onLinkPropertiesChanged(network: Network, properties: LinkProperties) =
                    onNetworkChanged(null)
            }
            val ok = runCatching {
                cm.registerDefaultNetworkCallback(callback)
                true
            }.getOrDefault(false)
            if (ok) {
                registeredConnectivityManager = cm
                registeredNetworkCallback = callback
                callbackRegistered.set(true)
            }
            ok
        }
        onCallbackRegistrationChanged(registeredNow)
    }

    companion object {
        fun snapshotNetworkFor(
            context: Context?,
            candidateUrls: List<String>,
            lostNetwork: Network? = null,
        ): HubNetwork? {
            if (context == null) {
                return HubNetwork(id = SpatialNetworkClassifier.FALLBACK_NETWORK_ID, available = true)
            }
            val cm = runCatching { context.getSystemService(ConnectivityManager::class.java) }.getOrNull()
                ?: return HubNetwork(id = SpatialNetworkClassifier.FALLBACK_NETWORK_ID, available = true)
            var activeReadFailed = false
            val stable = SpatialNetworkClassifier.captureWithStabilityRetry(
                lostToken = lostNetwork,
                readActive = {
                    runCatching { cm.activeNetwork }.getOrElse {
                        activeReadFailed = true
                        null
                    }
                },
                buildSnapshot = { network ->
                    if (activeReadFailed) {
                        HubNetwork(id = SpatialNetworkClassifier.FALLBACK_NETWORK_ID, available = true)
                    } else {
                        val properties = network?.let { runCatching { cm.getLinkProperties(it) }.getOrNull() }
                        val capabilities = network?.let { runCatching { cm.getNetworkCapabilities(it) }.getOrNull() }
                        val hasWifi = capabilities?.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) == true
                        val hasCellular = capabilities?.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR) == true
                        val needsPermission = Build.VERSION.SDK_INT >= 37 && context.applicationInfo.targetSdkVersion >= 37
                        val granted = !needsPermission ||
                            context.checkSelfPermission(SpatialNetworkClassifier.LOCAL_NETWORK_PERMISSION) ==
                            PackageManager.PERMISSION_GRANTED
                        val localHosts = if (network == null || granted) {
                            emptySet()
                        } else {
                            val prefixes = properties?.linkAddresses.orEmpty().map { link ->
                                IpPrefix(link.address, link.prefixLength)
                            }
                            if (prefixes.isEmpty()) {
                                emptySet()
                            } else {
                                SpatialNetworkClassifier.findLocalHosts(
                                    candidateUrls = candidateUrls,
                                    resolveAddresses = { host -> InetAddress.getAllByName(host).toList() },
                                    isLocalAddress = { addr -> prefixes.any { prefix -> prefix.contains(addr) } },
                                )
                            }
                        }
                        SpatialNetworkClassifier.buildHubNetwork(
                            networkId = network?.toString(),
                            hasWifi = hasWifi,
                            hasCellular = hasCellular,
                            needsLocalNetworkPermission = needsPermission,
                            localNetworkPermissionGranted = granted,
                            localHosts = localHosts,
                        )
                    }
                },
            )
            return if (activeReadFailed) {
                HubNetwork(id = SpatialNetworkClassifier.FALLBACK_NETWORK_ID, available = true)
            } else {
                stable
            }
        }
    }
}
