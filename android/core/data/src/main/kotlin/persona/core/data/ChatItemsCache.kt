package persona.core.data

import persona.core.contracts.Item
import persona.core.contracts.SessionKey
import persona.core.contracts.parseTime
import persona.core.domain.lines.LineItem
import persona.core.domain.lines.Fold
import persona.core.domain.lines.FoldCategory
import persona.core.domain.lines.TaskNote

data class CachedChat(
    val items: List<Item> = emptyList(),
    val history: String? = null,
    val covered: Int = 0,
    val hasMore: Boolean? = null,
)

/**
 * What of a chat may be cached: its committed part only. While a live synthetic projection inflates [covered] past
 * persisted history ([committedToSeq]), the items past the watermark are left out and the cursor stays at it, so a
 * restart reads that tail again instead of restoring a projection the persisted lines have since replaced.
 */
internal fun committedSnapshot(
    items: List<Item>, history: String?, covered: Int, hasMore: Boolean?, committedToSeq: Int?,
): CachedChat {
    val committed = committedToSeq?.takeIf { it in 0 until covered } ?: return CachedChat(items, history, covered, hasMore)
    return CachedChat(items.filter { it.seq <= committed }, history, committed, hasMore)
}

/**
 * Repairs a cache an older build wrote with a stale synthetic projection beside the persisted copy of the same user
 * message: two user items at one seq and block with the same non-empty client message id but different ids. Which copy
 * is current cannot be told offline, so the cache is cut before the first such seq and the cursor moved back to it:
 * the catch-up read after restore brings that tail back from the hub. Messages with different client ids, other blocks
 * of a line and anything else are kept.
 */
internal fun CachedChat.withoutDuplicateUserProjections(): CachedChat {
    val seen = HashMap<Triple<Int, Int, String>, String>()
    var cut: Int? = null
    for (item in items) {
        val clientId = item.clientMsgId?.takeIf { it.isNotEmpty() } ?: continue
        if (item.role != "user") continue
        val key = Triple(item.seq, item.id.substringAfterLast('#', "").toIntOrNull() ?: 0, clientId)
        val first = seen.putIfAbsent(key, item.id)
        if (first != null && first != item.id) cut = minOf(cut ?: item.seq, item.seq)
    }
    val at = cut ?: return this
    val kept = items.filter { it.seq < at }
    // Nothing before the cut: no cache at all, so the chat opens on the latest page as it would the first time.
    if (kept.isEmpty()) return CachedChat()
    return copy(items = kept, covered = minOf(covered, at - 1))
}

interface ChatItemsCache {
    suspend fun retain(session: SessionKey) {}
    suspend fun release(session: SessionKey) {}
    suspend fun clear(session: SessionKey) {}
    suspend fun load(session: SessionKey): CachedChat
    suspend fun save(session: SessionKey, snapshot: CachedChat)
}

internal fun Item.lineItem() = LineItem(this,
    fold?.let {
        Fold(it.items, it.tools, it.thoughts, it.throughSeq, it.throughId, parseTime(it.until),
            scope = it.scope, rounds = it.rounds,
            categories = it.categories.map { c -> FoldCategory(c.kind, c.count) })
    },
    task?.let { TaskNote(it.kind, it.title, it.status, it.toolUseId, it.taskId, it.detail, it.exitCode) })
