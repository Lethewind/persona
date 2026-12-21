package persona.feature.chat

import android.content.Context
import android.content.res.Resources
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.BitmapRegionDecoder
import android.graphics.ImageDecoder
import android.graphics.Rect
import android.net.Uri
import android.os.Build
import persona.core.contracts.ImageLimits
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatComposerService
import persona.core.contracts.api.DraftUploadState
import persona.core.designsystem.jpegBytes
import kotlin.math.roundToInt

/**
 * Long pictures (#35106, docs/protocol/protocol.md "Long pictures"): a tall screenshot scaled as a whole to
 * `max_side` becomes an unreadable strip, so it is cut along its long side into ordered slices that keep the original
 * short side, each at most `max_side` long, with a small overlap so no line of text is cut in half. Ordinary pictures
 * never come here. The web composer (`web/src/lib/image-slices.ts`) uses the same three gates and numbers (#36170).
 */
internal object LongImageSlicing {
    /** Output pixels two neighbouring slices share. */
    const val OVERLAP = 48
    /** The budget steps never take the short side below this. */
    const val MIN_SHORT_SIDE = 720
    /** The middle short side the budget steps try: this share of the first one. */
    const val SHORT_SIDE_STEP = 0.8
}

/** One slice in source pixels along the picture's long side. */
internal data class SliceRange(val start: Int, val length: Int)

/** How a long picture is cut and encoded: the slices' short side, their JPEG quality, and how many of [total] are sent. */
data class LongImageSlices(val shortSide: Int, val quality: Int, val kept: Int, val total: Int) {
    /** Only the first [kept] slices fit the message; the user was told. */
    val partial: Boolean get() = kept < total
}

/** One try in the budget steps: slices of [shortSide] at JPEG [quality]. */
internal data class SliceStep(val shortSide: Int, val quality: Int)

/**
 * The short side a long picture of [width] × [height] is sliced at (its own, at most [maxSide]), or null when it is not
 * sliced (#36170). The same three gates as web `shouldSlice`, in exact integer math: an orientation-aware aspect past
 * 2.5:1 tall (`2 * long > 5 * short`) or 3:1 wide (`long > 3 * short`); the whole picture scaled to [maxSide] would
 * leave the short side below 600 px (`short * maxSide < 600 * long`); and at `s0 = min(short, maxSide)` the rounded
 * long side is at least 1.5× [maxSide] (`2 * scaledLong >= 3 * maxSide`).
 */
internal fun longImageShortSide(width: Int, height: Int, maxSide: Int): Int? {
    if (width <= 0 || height <= 0 || maxSide <= 0) return null
    val long = maxOf(width, height).toLong()
    val short = minOf(width, height).toLong()
    // 1. Orientation-aware aspect ratio.
    val aspectLong = if (height >= width) 2L * long > 5L * short else long > 3L * short
    if (!aspectLong) return null
    // 2. The whole picture scaled to maxSide must squeeze the short side below 600 px.
    if (short * maxSide.toLong() >= 600L * long) return null
    // 3. The slices at s0 must gain at least 1.5× maxSide of long side. scaledLong is round(long * s0 / short),
    //    computed as exact integer half-up so it matches the web gate with no floating-point tie.
    val side = minOf(short, maxSide.toLong()).toInt()
    val scaledLong = (2L * long * side + short) / (2L * short)
    if (2L * scaledLong < 3L * maxSide.toLong()) return null
    return side
}

/**
 * The slices of a picture [long] × [short] source pixels for slices of [targetShort] output pixels across: each covers
 * what becomes [maxSide] output pixels along the long side, neighbours share [overlap] output pixels, and the last one
 * ends at the picture's end (it overlaps its neighbour by at least as much), so every slice has the same size.
 */
internal fun sliceRanges(long: Int, short: Int, maxSide: Int, targetShort: Int, overlap: Int = LongImageSlicing.OVERLAP): List<SliceRange> {
    require(long > 0 && short > 0 && maxSide > 0 && targetShort in 1..short) { "bad slice geometry" }
    // floor(maxSide / k) and ceil(overlap / k) for k = targetShort / short, in exact integer arithmetic.
    val full = (maxSide.toLong() * short / targetShort).toInt().coerceAtLeast(1)
    if (long <= full) return listOf(SliceRange(0, long))
    val shared = ((overlap.toLong() * short + targetShort - 1) / targetShort).toInt()
    val step = (full - shared).coerceAtLeast(1)
    val count = (long - full + step - 1) / step + 1
    return List(count) { index -> SliceRange(if (index == count - 1) long - full else index * step, full) }
}

/**
 * The budget steps for a long picture first sliced at [firstSide]: that side at the photo quality, then at the fallback
 * quality, then smaller short sides (a fifth smaller, then [LongImageSlicing.MIN_SHORT_SIDE]) at the fallback quality.
 */
internal fun sliceSteps(firstSide: Int): List<SliceStep> {
    val sides = mutableListOf(firstSide)
    for (side in listOf(maxOf(LongImageSlicing.MIN_SHORT_SIDE, (firstSide * LongImageSlicing.SHORT_SIDE_STEP).roundToInt()), LongImageSlicing.MIN_SHORT_SIDE)) {
        if (side < sides.last() && side >= LongImageSlicing.MIN_SHORT_SIDE) sides += side
    }
    return listOf(SliceStep(firstSide, PHOTO_JPEG_QUALITY), SliceStep(firstSide, PHOTO_JPEG_FALLBACK_QUALITY)) +
        sides.drop(1).map { SliceStep(it, PHOTO_JPEG_FALLBACK_QUALITY) }
}

/**
 * What a long picture takes in a message: [slices] with the JPEG byte count of each slice sent ([bytes]), or no slices
 * when not even one fits or it fits as one piece (#35244, [single]); then [minBytes] is the smallest a slice could be
 * (that piece), for the ordinary handling of a picture: admitted as one, or spilled / refused over the limits.
 */
internal class LongImagePlan(
    val slices: LongImageSlices?, val bytes: List<Long>, val minBytes: Long = bytes.minOrNull() ?: 0L,
    /** Set when it fits as one piece (#35244): that piece goes as an ordinary picture of [minBytes], no split. */
    val single: LongImageSlices? = null,
)

/**
 * Fits a long picture first sliced at [firstSide] into [countRoom] more pictures and [byteRoom] more base64 bytes: the
 * first step of [sliceSteps] whose slices all fit (and each is within `image_bytes`) wins; when none does, the longest
 * run of the last step's slices from the start that fits. [count] gives a step's number of slices without encoding;
 * [measure] encodes a step's first slices (at least as many as fit by count) and returns their JPEG byte counts in order.
 */
internal fun planLongImage(
    firstSide: Int, limits: ImageLimits, countRoom: Int, byteRoom: Long,
    count: (SliceStep) -> Int, measure: (SliceStep) -> List<Long>,
): LongImagePlan {
    val steps = sliceSteps(firstSide)
    for ((index, step) in steps.withIndex()) {
        val total = count(step)
        val last = index == steps.lastIndex
        // A step with more slices than the message holds cannot fit whole; only the last one is cut short.
        if (total > countRoom && !last) continue
        val bytes = measure(step)
        if (total <= countRoom && bytes.size == total && fitsBytes(bytes, limits, byteRoom)) {
            // One piece is not a split (#35218): the picture goes as an ordinary one, with no badge, note or lock on
            // markup, sized like the piece it would have been.
            if (total == 1) return LongImagePlan(null, bytes, minBytes = bytes.single(), single = LongImageSlices(step.shortSide, step.quality, 1, 1))
            return LongImagePlan(LongImageSlices(step.shortSide, step.quality, total, total), bytes)
        }
        if (!last) continue
        var kept = 0
        var used = 0L
        for (size in bytes) {
            val base64 = ImageLimits.base64Bytes(size)
            if (kept >= countRoom || size > limits.imageBytes || used + base64 > byteRoom) break
            kept++
            used += base64
        }
        return if (kept > 0) LongImagePlan(LongImageSlices(step.shortSide, step.quality, kept, total), bytes.take(kept))
        else LongImagePlan(null, emptyList(), minBytes = bytes.minOrNull() ?: 0L)
    }
    error("sliceSteps is never empty")
}

private fun fitsBytes(bytes: List<Long>, limits: ImageLimits, byteRoom: Long): Boolean =
    bytes.all { it <= limits.imageBytes } && bytes.sumOf { ImageLimits.base64Bytes(it) } <= byteRoom

/** How many more pictures and base64 bytes a message holds beside [held] (their base64 lengths). */
internal fun pictureRoom(held: List<Long>, limits: ImageLimits): Pair<Int, Long> =
    (limits.perMessage - held.size).coerceAtLeast(0) to
        ((limits.requestBytes - ImageLimits.BODY_ROOM).coerceAtLeast(0L) - held.sum()).coerceAtLeast(0L)

/**
 * A local picture's size as shown (any EXIF turn applied) and whether its slices can be decoded one region at a time:
 * a PNG or WebP stored as shown. Others (a JPEG may be turned) are decoded once at the slices' width and cut.
 */
internal data class PictureGeometry(val width: Int, val height: Int, val regions: Boolean) {
    val long: Int get() = maxOf(width, height)
    val short: Int get() = minOf(width, height)
    val tall: Boolean get() = height >= width
}

/** Stops a decode once its header is read. */
private class HeaderRead : RuntimeException()

/** [uri]'s geometry, or null when it cannot be read. Blocking. */
internal fun pictureGeometry(context: Context, uri: Uri): PictureGeometry? = runCatching {
    val resolver = context.contentResolver
    val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
    resolver.openInputStream(uri)?.use { BitmapFactory.decodeStream(it, null, bounds) }
    if (bounds.outWidth <= 0 || bounds.outHeight <= 0) return@runCatching null
    // ImageDecoder reports the size as shown (an EXIF turn applied); reading stops at the header. Stored size otherwise.
    var shown: android.util.Size? = null
    val _ = runCatching { ImageDecoder.decodeBitmap(ImageDecoder.createSource(resolver, uri)) { _, info, _ -> shown = info.size; throw HeaderRead() } }
    val width = shown?.width?.takeIf { it > 0 } ?: bounds.outWidth
    val height = shown?.height?.takeIf { it > 0 } ?: bounds.outHeight
    val stored = bounds.outWidth == width && bounds.outHeight == height
    PictureGeometry(width, height, regions = stored && bounds.outMimeType in setOf("image/png", "image/webp"))
}.getOrNull()

/** A long picture's slices for [step] under [maxSide], in order. */
internal fun pictureSliceRanges(geometry: PictureGeometry, maxSide: Int, step: SliceStep): List<SliceRange> =
    sliceRanges(geometry.long, geometry.short, maxSide, minOf(step.shortSide, geometry.short))

/**
 * The first [limit] slices of the long picture at [uri] for [step], each as JPEG through the photo path
 * ([jpegBytes] at `max_side`), passed in order to [each]. A PNG or WebP is decoded one region at a time; any other picture
 * (or one the region decoder cannot read) is decoded once at the slices' width and cut. Blocking: call it off the main thread.
 */
internal fun encodeLongImageSlices(
    context: Context, uri: Uri, geometry: PictureGeometry, maxSide: Int, step: SliceStep,
    limit: Int = Int.MAX_VALUE, each: (ByteArray) -> Unit,
) {
    val ranges = pictureSliceRanges(geometry, maxSide, step).take(limit)
    val regions = if (!geometry.regions) null else runCatching { openRegionDecoder(context, uri) }.getOrNull()
    if (regions != null) {
        try {
            val sample = Integer.highestOneBit((geometry.short / step.shortSide).coerceAtLeast(1))
            for (range in ranges) {
                val rect = if (geometry.tall) Rect(0, range.start, geometry.width, range.start + range.length)
                    else Rect(range.start, 0, range.start + range.length, geometry.height)
                val options = BitmapFactory.Options().apply { inSampleSize = sample; inPreferredConfig = Bitmap.Config.ARGB_8888 }
                val slice = checkNotNull(regions.decodeRegion(rect, options)) { "region decode failed" }
                try { each(slice.jpegBytes(maxSide, step.quality)) } finally { slice.recycle() }
            }
        } finally { regions.recycle() }
        return
    }
    // One decode at the slices' short side (ImageDecoder applies the EXIF turn), cut in the same places.
    val scale = step.shortSide.toDouble() / geometry.short
    val whole = ImageDecoder.decodeBitmap(ImageDecoder.createSource(context.contentResolver, uri)) { decoder, _, _ ->
        decoder.allocator = ImageDecoder.ALLOCATOR_SOFTWARE
        decoder.setTargetSize(maxOf(1, (geometry.width * scale).roundToInt()), maxOf(1, (geometry.height * scale).roundToInt()))
    }
    try {
        val scaledLong = if (geometry.tall) whole.height else whole.width
        for (range in ranges) {
            val start = (range.start * scale).roundToInt().coerceIn(0, scaledLong - 1)
            val length = (range.length * scale).roundToInt().coerceIn(1, scaledLong - start)
            val slice = if (geometry.tall) Bitmap.createBitmap(whole, 0, start, whole.width, length)
                else Bitmap.createBitmap(whole, start, 0, length, whole.height)
            try { each(slice.jpegBytes(maxSide, step.quality)) } finally { if (slice !== whole) slice.recycle() }
        }
    } finally { whole.recycle() }
}

@Suppress("DEPRECATION")
private fun openRegionDecoder(context: Context, uri: Uri): BitmapRegionDecoder? =
    context.contentResolver.openInputStream(uri)?.use { input ->
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) BitmapRegionDecoder.newInstance(input)
        else BitmapRegionDecoder.newInstance(input, false)
    }

/** A long picture candidate for [planComposerPhotos]: [plan] fits it into the pictures and base64 bytes left by then. */
class LongPhoto internal constructor(internal val plan: (countRoom: Int, byteRoom: Long) -> LongImagePlan?)

/**
 * [uri] as a long picture candidate, or null when it is an ordinary picture (or cannot be read): it then goes as any
 * picture does. Its [LongPhoto.plan] encodes slices, so call that off the main thread too. Blocking.
 */
internal fun longPhoto(context: Context, uri: Uri, limits: ImageLimits): LongPhoto? {
    val geometry = pictureGeometry(context, uri) ?: return null
    val firstSide = longImageShortSide(geometry.width, geometry.height, limits.maxSide) ?: return null
    return LongPhoto { countRoom, byteRoom ->
        runCatching {
            planLongImage(firstSide, limits, countRoom, byteRoom,
                count = { pictureSliceRanges(geometry, limits.maxSide, it).size },
                measure = { step ->
                    val sizes = mutableListOf<Long>()
                    // Never more than the message holds: the rest could not go anyway.
                    encodeLongImageSlices(context, uri, geometry, limits.maxSide, step, limit = maxOf(countRoom, 1)) { sizes += it.size.toLong() }
                    sizes
                })
        }.getOrNull()
    }
}

/**
 * A picked picture as a candidate for [planComposerPhotos]: a long one is measured as slices once the room for it is
 * known; any other is measured whole, as before. Blocking: call it off the main thread.
 */
internal fun pickedPhotoCandidate(context: Context, attachment: ComposerAttachment, uri: Uri, limits: ImageLimits): PhotoCandidate {
    val long = longPhoto(context, uri, limits)
    return PhotoCandidate(attachment, if (long != null) null else measurePhotoBytes(context, uri, limits), long)
}

/** The pictures and base64 bytes this draft leaves the photo [id]: what its other pictures do not take. */
internal fun ChatComposerState.sliceRoom(id: String, limits: ImageLimits): Pair<Int, Long> =
    pictureRoom(attachments.filter { it.id != id && it.image && it.uploadState != DraftUploadState.Invalid }
        .flatMap { heldPictureBase64(it, limits) }, limits)

/** The note a message carries for a long picture sent as slices, in the app's language ([ChatComposerState.longImageNote]). */
internal fun longImageNote(resources: Resources): (attached: Int, total: Int) -> String = { attached, total ->
    if (attached < total) resources.getString(R.string.chat_composer_long_image_note_partial, total, attached)
    else resources.getString(R.string.chat_composer_long_image_note, attached)
}

/** [uploadAttachment] for this draft's [attachment]: a long picture goes as slices into the room its other pictures leave. */
internal suspend fun ChatComposerState.uploadDraftAttachment(
    context: Context, service: ChatComposerService, session: SessionKey, attachment: ComposerAttachment,
    destination: String?, limits: ImageLimits, onStaged: suspend (Long) -> Unit,
): String = uploadAttachment(context, service, session, attachment, destination = destination, limits = limits,
    sliceRoom = { sliceRoom(attachment.id, limits) },
    onSliced = { slices -> updateAttachment(attachment.id) { it.copy(slices = slices) } }, onStaged = onStaged)
