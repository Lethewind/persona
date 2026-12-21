package persona.core.domain.tasks

import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.TaskPlan

/**
 * Live pending signals for one chat's unified fold classification (#35466). Pending interactions keep their ask /
 * permission cards fail-visible; open plan cards (and plans with deferred confirmation tasks) keep their `task_plan`
 * round from settling into [BackgroundFoldCategories.SETTLED_APPROVAL]. Plans are scoped to [sessionId] like the web
 * (`plan.conversation === sid`); a plan with a blank conversation (older hub) still counts.
 */
fun activePendingSignals(
    sessionId: String,
    interactions: List<Interaction>,
    plans: Map<String, TaskPlan>,
): ActivePendingSignals = ActivePendingSignals(
    activeToolUseIds = interactions.mapNotNull { it.toolUseId?.takeIf(String::isNotBlank) }.toSet(),
    activeInteractionIds = interactions.map { it.id }.toSet(),
    activePlanIds = plans.values
        .filter { it.isPendingStart && (it.conversation.isBlank() || it.conversation == sessionId) }
        .map { it.id }
        .toSet(),
)

/**
 * Category vocabulary for the unified heterogeneous background fold (#35466), mirroring the web
 * `BackgroundFoldCategory` / `BackgroundSummaryCategory` keys. The wire `fold.categories[].kind` uses the same strings;
 * unknown forward-compatible kinds normalize to [NOTICE] for the breakdown while still counting.
 */
object BackgroundFoldCategories {
    const val SUPERVISION = "supervision"
    const val CONVERSATION = "conversation"
    const val PATROL = "patrol"
    const val SCHEDULED_TASK = "scheduled_task"
    const val INTERNAL_REVIEW = "internal_review"
    const val SETTLED_APPROVAL = "settled_approval"
    const val EXTENSION = "extension"
    const val NOTICE = "notice"
    const val AUTO_FORWARD = "auto_forward"
    const val AUTO_ROUTED = "auto_routed"
    const val AUTO_SECTION = "auto_section"

    /** Display/order of the category breakdown (web `CATEGORY_ORDER`). */
    val ORDER: List<String> = listOf(
        SUPERVISION, CONVERSATION, PATROL, SCHEDULED_TASK, INTERNAL_REVIEW, SETTLED_APPROVAL,
        EXTENSION, NOTICE, AUTO_FORWARD, AUTO_ROUTED, AUTO_SECTION,
    )
    val KNOWN: Set<String> = ORDER.toSet()

    /** Normalize a wire/source category to a known key; unknown kinds fall back to [NOTICE] (counts stay intact). */
    fun normalize(kind: String?): String = if (kind != null && kind in KNOWN) kind else NOTICE
}

/**
 * Live pending signals used to keep active approval/decision/plan cards fail-visible while their settled rounds
 * collapse (#35466). Empty sets mean "nothing known active"; the classifier treats a still-resultless ask as active
 * regardless, so a missing signal never buries a waiting card.
 */
data class ActivePendingSignals(
    val activeToolUseIds: Set<String> = emptySet(),
    val activeInteractionIds: Set<String> = emptySet(),
    val activePlanIds: Set<String> = emptySet(),
)

/** One category count in a unified summary, already normalized to a known [BackgroundFoldCategories] key. */
data class BackgroundCategoryCount(val kind: String, val count: Int)

/**
 * One chronological member of a unified background group: a client-classified background round or a server-side
 * `KindFold(scope="background")` placeholder.
 */
sealed interface UnifiedFoldMember {
    val id: String
    /** Primary category for the member (server folds may contribute several via [ServerFold.categories]). */
    val category: String
    /** Logical events/rounds this member represents (a server fold may summarize many rounds). */
    val count: Int
    val live: Boolean

    data class Round(
        val round: BackgroundRound,
        override val category: String,
        /** True when the round's owner-facing ask/plan has settled and it is presented as a collapsed approval. */
        val settledApproval: Boolean = false,
    ) : UnifiedFoldMember {
        override val id: String get() = round.id
        override val count: Int get() = 1
        override val live: Boolean get() = round.live
    }

    data class ServerFold(
        val foldItem: Item,
        override val category: String,
        val rounds: Int,
        val categories: List<BackgroundCategoryCount>,
    ) : UnifiedFoldMember {
        override val id: String get() = foldItem.id
        override val count: Int get() = rounds.coerceAtLeast(1)
        override val live: Boolean get() = false
    }
}

/**
 * One compact summary row standing for a run of consecutive non-user background activity. [count] is the total
 * logical events (server folds contribute their round count), [counts] is the ordered category breakdown.
 */
data class UnifiedBackgroundGroup(
    val id: String,
    val count: Int,
    val counts: List<BackgroundCategoryCount>,
    val live: Boolean,
    val open: Boolean,
    val members: List<UnifiedFoldMember>,
)

/** Stable group id for a run whose first member is [firstId] (the `bg-…` round id or the fold item id). */
fun unifiedGroupId(firstId: String): String = "bg-group-" + firstId.removePrefix("bg-")

/** Number of logical rounds a server background fold summarizes (`fold.rounds`, else the category sum, else 1). */
fun serverFoldRounds(fold: persona.core.contracts.Fold): Int {
    if (fold.rounds > 0) return fold.rounds
    val categorySum = fold.categories.filter { it.count > 0 }.sumOf { it.count }
    return if (categorySum > 0) categorySum else 1
}

/** Normalized category counts carried by a server background fold; empty categories default to one supervision round. */
fun serverFoldCounts(fold: persona.core.contracts.Fold): List<BackgroundCategoryCount> {
    val positive = fold.categories.filter { it.count > 0 }
    if (positive.isEmpty()) {
        return listOf(BackgroundCategoryCount(BackgroundFoldCategories.SUPERVISION, serverFoldRounds(fold)))
    }
    val merged = LinkedHashMap<String, Int>()
    for (c in positive) {
        val key = BackgroundFoldCategories.normalize(c.kind)
        merged[key] = (merged[key] ?: 0) + c.count
    }
    return orderedCounts(merged)
}

/** Order a raw category tally by [BackgroundFoldCategories.ORDER], appending any unknown keys deterministically. */
fun orderedCounts(raw: Map<String, Int>): List<BackgroundCategoryCount> {
    val result = ArrayList<BackgroundCategoryCount>(raw.size)
    for (kind in BackgroundFoldCategories.ORDER) {
        raw[kind]?.takeIf { it > 0 }?.let { result += BackgroundCategoryCount(kind, it) }
    }
    raw.keys.filter { it !in BackgroundFoldCategories.KNOWN }.sorted().forEach { kind ->
        raw[kind]?.takeIf { it > 0 }?.let { result += BackgroundCategoryCount(kind, it) }
    }
    return result
}

/** Tally a sequence of unified members into the ordered category breakdown. */
fun tallyUnifiedMembers(members: List<UnifiedFoldMember>): List<BackgroundCategoryCount> {
    val raw = LinkedHashMap<String, Int>()
    fun bump(kind: String, n: Int) {
        if (n <= 0) return
        val key = BackgroundFoldCategories.normalize(kind)
        raw[key] = (raw[key] ?: 0) + n
    }
    for (member in members) {
        when (member) {
            is UnifiedFoldMember.ServerFold -> member.categories.forEach { bump(it.kind, it.count) }
            is UnifiedFoldMember.Round -> bump(member.category, member.count)
        }
    }
    return orderedCounts(raw)
}

/** Total logical events across members (server folds count their summarized rounds). */
fun unifiedMemberCount(members: List<UnifiedFoldMember>): Int = members.sumOf { it.count }

/**
 * Bounded continuation for a lazy server background-fold page (#35466). The range read walks `from_seq` forward while
 * the hub reports [ItemsResponse.more]; the next cursor is one past the last returned seq. Returns null when the page
 * is complete, the hub already reached [throughSeq], or the cursor would not advance (a guard against a fold-induced
 * infinite paging loop).
 */
fun backgroundFoldNextFromSeq(currentFrom: Int, throughSeq: Int, lastSeq: Int?, more: Boolean): Int? {
    if (!more) return null
    val last = lastSeq ?: return null
    if (last >= throughSeq) return null
    val next = last + 1
    return if (next > currentFrom && next <= throughSeq) next else null
}

/** Hard cap on continuation pages for one background-fold expansion (mirrors the range-read budget). */
const val MAX_BACKGROUND_FOLD_PAGES = 20

/**
 * Coalesce consecutive members into unified groups. The caller passes members already in timeline order and only
 * foldable ones; a group stays one row for the whole run. [openIds] / [revealId] decide expansion, matching the
 * per-round open-set mechanism.
 */
fun coalesceUnifiedGroups(
    members: List<UnifiedFoldMember>,
    openIds: Set<String> = emptySet(),
    revealId: String? = null,
): List<UnifiedBackgroundGroup> {
    if (members.isEmpty()) return emptyList()
    // A run is the whole consecutive list; the projection splits runs on real user boundaries before calling.
    val id = unifiedGroupId(members.first().id)
    // The projection already resolved each member round's own open state from the open set and a search/?at= reveal
    // matched against that round's item ids; propagate it so a hit inside one member opens the whole group (#35946).
    val open = id in openIds || members.any {
        it.id == revealId || it.id in openIds || (it as? UnifiedFoldMember.Round)?.round?.open == true
    }
    return listOf(
        UnifiedBackgroundGroup(
            id = id,
            count = unifiedMemberCount(members),
            counts = tallyUnifiedMembers(members),
            live = members.any { it.live },
            open = open,
            members = members,
        ),
    )
}
