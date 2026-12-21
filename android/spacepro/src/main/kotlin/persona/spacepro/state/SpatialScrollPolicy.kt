package persona.spacepro.state

import persona.core.contracts.SessionKey

/**
 * Identifies the bottom-most visible content state of a chat or terminal list so follow-bottom
 * auto-scroll tracks both new items AND in-place streaming token growth without yanking users reading history.
 */
internal data class ScrollTailFingerprint(
    val sessionKey: SessionKey,
    val itemCount: Int,
    val tailLength: Int,
    val tailId: String,
    val tailRevision: Int = 0,
    val headId: String = "",
)

/** Pure JVM-testable follow-bottom scroll policy shared by [ConversationPane] and [LiveTerminalPanel] (Wave 4). */
internal object SpatialFollowBottomPolicy {
    const val DEFAULT_BOTTOM_SLOP_PX = 48

    /**
     * Returns true when the list is empty or the user is pinned at the actual bottom of the viewport.
     * When [lastVisibleBottomPx] and [viewportEndPx] are supplied, a tall last item whose bottom
     * extends past `viewportEndPx + bottomSlopPx` is NOT treated as pinned — preventing streaming
     * updates from yanking readers inspecting earlier paragraphs inside a long Markdown chunk.
     */
    fun isNearBottom(
        totalCount: Int,
        lastVisibleIndex: Int?,
        thresholdItems: Int = 1,
        lastVisibleBottomPx: Int? = null,
        viewportEndPx: Int? = null,
        bottomSlopPx: Int = DEFAULT_BOTTOM_SLOP_PX,
    ): Boolean {
        if (totalCount <= 0) return true
        val lastVisible = lastVisibleIndex ?: return true
        val lastIdx = totalCount - 1
        if (lastVisibleBottomPx != null && viewportEndPx != null) {
            if (lastVisible < lastIdx) return false
            return lastVisibleBottomPx <= viewportEndPx + bottomSlopPx.coerceAtLeast(0)
        }
        if (totalCount <= 1) return true
        return lastVisible >= (lastIdx - thresholdItems.coerceAtLeast(0))
    }

    /** Computes remaining bottom overflow in pixels when the last item extends below [viewportEndPx]. */
    fun bottomOverflowPx(lastItemBottomPx: Int, viewportEndPx: Int): Int =
        (lastItemBottomPx - viewportEndPx).coerceAtLeast(0)

    /**
     * Decides whether a new tail state should scroll to bottom:
     * - Always scrolls on initial load or when switching to a different session.
     * - While in the same session, scrolls ONLY when [wasPinnedToBottom] is true AND content actually changed
     *   (new items added or active streaming tail grew).
     */
    fun shouldAutoScroll(
        wasPinnedToBottom: Boolean,
        previous: ScrollTailFingerprint?,
        current: ScrollTailFingerprint?,
    ): Boolean {
        if (current == null || current.itemCount <= 0) return false
        if (previous == null || previous.sessionKey != current.sessionKey) return true
        if (!wasPinnedToBottom) return false
        val pureHeadPrepend = previous.headId.isNotEmpty() &&
            current.headId.isNotEmpty() &&
            current.headId != previous.headId &&
            current.itemCount > previous.itemCount &&
            current.tailId == previous.tailId &&
            current.tailLength == previous.tailLength &&
            current.tailRevision == previous.tailRevision
        if (pureHeadPrepend) return false
        return current.itemCount > previous.itemCount ||
            current.tailId != previous.tailId ||
            current.tailLength != previous.tailLength ||
            current.tailRevision != previous.tailRevision
    }
}

/**
 * Pure JVM-testable state machine tracking user bottom-pin intent across manual scrolling and
 * asynchronous Markdown layout expansions (both tail and non-tail visible rows).
 */
internal class SpatialBottomPinTracker(initialPinned: Boolean = true) {
    var stickToBottom: Boolean = initialPinned
        private set
    private var wasScrolling: Boolean = false

    fun onScrollStateSample(isScrollInProgress: Boolean, isNearBottom: Boolean): Boolean {
        if (isScrollInProgress || wasScrolling || isNearBottom) {
            stickToBottom = isNearBottom
        }
        wasScrolling = isScrollInProgress
        return stickToBottom
    }

    fun reset(pinned: Boolean = true) {
        stickToBottom = pinned
        wasScrolling = false
    }
}

/** Pure clamped zoom & drag-pan math for [SpatialImageLightbox] (Wave 4). */
internal object SpatialLightboxPan {
    const val MIN_ZOOM = 1f
    const val MAX_ZOOM = 2.5f
    const val ZOOM_STEP = 0.5f

    fun clampZoom(value: Float): Float =
        if (value.isFinite()) value.coerceIn(MIN_ZOOM, MAX_ZOOM) else MIN_ZOOM

    fun zoomIn(current: Float): Float = clampZoom(current + ZOOM_STEP)

    fun zoomOut(current: Float): Float = clampZoom(current - ZOOM_STEP)

    /**
     * Clamps translation `(offsetX, offsetY)` strictly within the fitted zoomed image's overflow bounds
     * (`ContentScale.Fit`, matching `ImageMath.clampPan`) so dragging a zoomed wide/tall screenshot never
     * pans it off-screen and zooming back to `1x` always recenters `(0, 0)`.
     */
    fun clampOffset(
        offsetX: Float,
        offsetY: Float,
        zoom: Float,
        viewportWidthPx: Float,
        viewportHeightPx: Float,
        imageWidthPx: Float = 0f,
        imageHeightPx: Float = 0f,
    ): Pair<Float, Float> {
        val safeZoom = clampZoom(zoom)
        if (safeZoom <= MIN_ZOOM || !viewportWidthPx.isFinite() || !viewportHeightPx.isFinite() ||
            viewportWidthPx <= 0f || viewportHeightPx <= 0f
        ) {
            return 0f to 0f
        }
        val (fittedW, fittedH) = if (
            imageWidthPx.isFinite() && imageHeightPx.isFinite() &&
            imageWidthPx > 0f && imageHeightPx > 0f
        ) {
            val fitScale = minOf(viewportWidthPx / imageWidthPx, viewportHeightPx / imageHeightPx)
            (imageWidthPx * fitScale) to (imageHeightPx * fitScale)
        } else {
            viewportWidthPx to viewportHeightPx
        }
        val maxX = ((fittedW * safeZoom - viewportWidthPx) / 2f).coerceAtLeast(0f)
        val maxY = ((fittedH * safeZoom - viewportHeightPx) / 2f).coerceAtLeast(0f)
        val safeX = if (offsetX.isFinite()) offsetX.coerceIn(-maxX, maxX) else 0f
        val safeY = if (offsetY.isFinite()) offsetY.coerceIn(-maxY, maxY) else 0f
        return safeX to safeY
    }
}
