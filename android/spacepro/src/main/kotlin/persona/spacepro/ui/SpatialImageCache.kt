package persona.spacepro.ui

import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.util.Base64
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import persona.core.contracts.ImagePayload
import persona.core.contracts.SessionKey
import java.util.concurrent.atomic.AtomicLong

/**
 * Pure Kotlin bounded LRU byte cache (JVM-testable without Android dependencies) so headset RAM stays strictly
 * capped regardless of how many chat screenshots or photos the user inspects across sessions.
 */
internal class BoundedMemoryLru<K, V>(
    val maxEntries: Int = 24,
    val maxBytes: Long = 24L * 1024L * 1024L,
) {
    init {
        require(maxEntries > 0) { "maxEntries must be positive" }
        require(maxBytes > 0L) { "maxBytes must be positive" }
    }

    private data class Entry<V>(val value: V, val bytes: Long)

    private val lock = Any()
    private val map = LinkedHashMap<K, Entry<V>>(16, 0.75f, true)
    private var totalBytes: Long = 0L
    private var generation: Long = 0L

    fun currentGeneration(): Long = synchronized(lock) { generation }

    fun get(key: K): V? = synchronized(lock) { map[key]?.value }

    fun put(key: K, value: V, sizeBytes: Long) = synchronized(lock) {
        putLocked(key, value, sizeBytes)
    }

    /**
     * Atomically inserts only if [expectedGeneration] matches the current clear generation,
     * [sharedEpoch] (if supplied) matches [expectedEpoch], and [checkActive] (if supplied) confirms
     * the caller has not been cancelled while waiting for [lock].
     */
    fun putIfGeneration(
        key: K,
        value: V,
        sizeBytes: Long,
        expectedGeneration: Long,
        checkActive: (() -> Unit)? = null,
        sharedEpoch: AtomicLong? = null,
        expectedEpoch: Long = 0L,
    ): Boolean = synchronized(lock) {
        checkActive?.invoke()
        if (generation != expectedGeneration) return@synchronized false
        if (sharedEpoch != null && sharedEpoch.get() != expectedEpoch) return@synchronized false
        putLocked(key, value, sizeBytes)
        true
    }

    private fun putLocked(key: K, value: V, sizeBytes: Long) {
        val clampedBytes = sizeBytes.coerceAtLeast(1L)
        if (clampedBytes > maxBytes) return
        map.remove(key)?.let { previous -> totalBytes -= previous.bytes }
        map[key] = Entry(value, clampedBytes)
        totalBytes += clampedBytes
        evictLocked()
    }

    fun size(): Int = synchronized(lock) { map.size }

    fun bytesUsed(): Long = synchronized(lock) { totalBytes }

    fun clear() = synchronized(lock) {
        generation += 1L
        map.clear()
        totalBytes = 0L
    }

    private fun evictLocked() {
        val it = map.entries.iterator()
        while ((map.size > maxEntries || totalBytes > maxBytes) && it.hasNext()) {
            val eldest = it.next()
            totalBytes -= eldest.value.bytes
            it.remove()
        }
    }
}

/**
 * Spatial-safe chat image decoder & bounded LRU cache. Caps decoded dimensions at [MAX_DIMENSION_PX]
 * using power-of-two `inSampleSize` so high-resolution photos never cause OOM inside the spatial UI process.
 */
internal object SpatialImageCache {
    const val MAX_DIMENSION_PX = 1600
    private val cache = BoundedMemoryLru<String, ImageBitmap>(
        maxEntries = 24,
        maxBytes = 24L * 1024L * 1024L,
    )

    fun cacheKey(sessionKey: SessionKey, itemId: String): String = "${sessionKey.path}#$itemId"

    fun peek(sessionKey: SessionKey, itemId: String): ImageBitmap? =
        cache.get(cacheKey(sessionKey, itemId))

    /** Captures the cache epoch before async fetch/decode so teardown invalidates in-flight results. */
    fun currentGeneration(): Long = cache.currentGeneration()

    /** Clears all decoded images on disconnect, hub replacement, or demo exit so prior hub media never lingers in RAM. */
    fun clear() {
        cache.clear()
    }

    internal fun sizeForTest(): Int = cache.size()

    fun decodeAndCache(
        sessionKey: SessionKey,
        itemId: String,
        bytes: ByteArray,
        expectedGeneration: Long = currentGeneration(),
    ): ImageBitmap? {
        if (bytes.isEmpty()) return null
        if (cache.currentGeneration() != expectedGeneration) return null
        val bitmap = decodeSampledBitmap(bytes, MAX_DIMENSION_PX) ?: return null
        val img = bitmap.asImageBitmap()
        val stored = cache.putIfGeneration(
            key = cacheKey(sessionKey, itemId),
            value = img,
            sizeBytes = bitmap.allocationByteCount.toLong(),
            expectedGeneration = expectedGeneration,
        )
        return if (stored) img else null
    }

    fun decodeInlinePayload(
        sessionKey: SessionKey,
        itemId: String,
        payload: ImagePayload?,
        expectedGeneration: Long = currentGeneration(),
    ): ImageBitmap? {
        val encoded = payload?.data?.takeIf(String::isNotBlank) ?: return null
        if (cache.currentGeneration() != expectedGeneration) return null
        val bytes = runCatching { Base64.decode(encoded, Base64.DEFAULT) }.getOrNull() ?: return null
        return decodeAndCache(sessionKey, itemId, bytes, expectedGeneration = expectedGeneration)
    }

    internal fun computeSampleSize(width: Int, height: Int, maxDimension: Int = MAX_DIMENSION_PX): Int {
        if (width <= 0 || height <= 0 || maxDimension <= 0) return 1
        var sample = 1
        var w = width
        var h = height
        while (w > maxDimension || h > maxDimension) {
            sample *= 2
            w /= 2
            h /= 2
        }
        return sample
    }

    private fun decodeSampledBitmap(bytes: ByteArray, maxDimension: Int): Bitmap? {
        val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        val _ = BitmapFactory.decodeByteArray(bytes, 0, bytes.size, bounds)
        val sampleSize = computeSampleSize(bounds.outWidth, bounds.outHeight, maxDimension)
        val opts = BitmapFactory.Options().apply {
            inSampleSize = sampleSize
            inPreferredConfig = Bitmap.Config.ARGB_8888
        }
        return runCatching { BitmapFactory.decodeByteArray(bytes, 0, bytes.size, opts) }.getOrNull()
    }
}
