package persona.core.domain.tasks

import persona.core.contracts.Item
import persona.core.contracts.MessageSource
import persona.core.domain.sourceMetadata
import persona.core.domain.sourceOf
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.WorkItem
import persona.core.domain.lines.isTurnInterrupt

/** Display-only partition: the repository and timeline keep every original record and fold range. */
data class AssistantConversation(
    val foreground: List<ChatLine>,
    val background: List<ChatLine>,
    val supervisionActivities: Map<String, SupervisionActivity> = emptyMap(),
) {
    companion object {
        /**
         * [folding]: the main and leader conversations fold their background rounds (#4314, #6595, [BackgroundFolding]); null
         * leaves every round as it was; with any [folding], a routed internal card review ([InternalCardReview]) folds into
         * one line whatever [BackgroundFolding.rounds] says. [inline] (Glass, #4339 C13, iOS `ChatLines.lines`): a quiet round stays in the
         * conversation rather than going to the background record: a supervision round folds into one "Handled in the
         * background" line (with [folding]), and the scheduled and follow-up rounds read as they are unless the background
         * rounds fold. [supervisingConversation]: true for the main and leader conversations; a standalone scheduled or
         * follow-up conversation owns its scheduled/follow-up exchanges and never strips them into the background record.
         */
        fun project(
            lines: List<ChatLine>,
            items: List<Item>,
            folding: BackgroundFolding? = null,
            inline: Boolean = false,
            supervisingConversation: Boolean = true,
            collaborationRoles: Boolean = false,
        ): AssistantConversation {
            val quiet = mutableSetOf<String>()
            val hints = mutableSetOf<String>()
            val quietRoundOf = mutableMapOf<String, String>()
            val quietRounds = mutableMapOf<String, MutableList<Item>>()
            var quietRound: String? = null
            // The folded round each item belongs to (its first input's id), and each such round's source and items.
            val roundOf = mutableMapOf<String, String>()
            val rounds = mutableMapOf<String, Pair<MessageSource, MutableList<Item>>>()
            var round: String? = null
            items.sortedBy { it.seq }.forEach { item ->
                if (item.kind == "text" && item.role == "user") {
                    val injected = item.injected
                    val metadata = sourceMetadata(item.text.orEmpty())
                    // Only structured provenance can move a whole exchange out of the conversation.
                    val source = when {
                        item.source != null || injected != null || metadata.found -> sourceOf(item)
                        // Older hubs can persist the canonical supervision frame without provenance fields.
                        collaborationRoles -> sourceOf(item)?.takeIf { it.kind == BackgroundFolding.supervision.kind }
                        else -> null
                    }
                    val systemHint = injected?.kind == "system" && injected.state != "supervise"
                    if (systemHint) hints += item.id
                    else {
                        val isSupervision = source?.kind == "supervision" || injected?.kind == "supervision"
                        val isScheduledOrFollowup = injected?.kind != "limit_continue" &&
                            injected?.state !in setOf("limit_continue", "wake") &&
                            (source?.kind in setOf("patrol", "routine", "schedule") ||
                                (source?.kind == "followup" && !source.conversationId.isNullOrBlank()) ||
                                (injected?.kind == "followup" && injected.state in setOf("once", "daily", "interval")) ||
                                injected?.kind in setOf("routine", "patrol", "schedule"))
                        val ownerVisible = source?.ownerVisible == true
                        val roleActivity = collaborationRoles && isSupervision
                        val quietCandidate = !ownerVisible && !inline && (isSupervision || (supervisingConversation && isScheduledOrFollowup))
                        // A round lasts until the next genuine input, a queued one included; a folded one is drawn, not moved.
                        // A routed internal card review (web #22683) folds whatever the background rounds switch says.
                        round = folding?.takeUnless { ownerVisible && !roleActivity }?.let { f ->
                            InternalCardReview.of(item)?.messageSource
                                ?: source?.takeIf { roleActivity && it.kind == BackgroundFolding.supervision.kind }
                                ?: BackgroundFolding.supervision.takeIf { (inline || !supervisingConversation) && isSupervision }
                                ?: BackgroundFolding.sourceOf(item)?.takeIf { f.rounds }
                        }?.let { folded ->
                            rounds[item.id] = folded to mutableListOf()
                            item.id
                        }
                        quietRound = if (round == null && quietCandidate) {
                            quietRounds[item.id] = mutableListOf()
                            item.id
                        } else null
                    }
                } else if (item.kind == "image" && item.role == "user" && item.toolUseId == null) {
                    quietRound = null
                    round = null
                }
                quietRound?.let { id -> quietRoundOf[item.id] = id; quietRounds.getValue(id) += item }
                round?.let { id -> roundOf[item.id] = id; rounds.getValue(id).second += item }
                // An upstream refusal (#2528) is the user's to see in Persona's chats too, as on the web.
                // A silent model_switch notice (#26575) stays until ModelChanges.markReplyModels folds it onto the next reply.
                if ((item.role == "system" || item.kind == "notice" || item.kind == "recap") &&
                    item.modelRefusal == null &&
                    item.modelSwitch == null
                ) hints += item.id
            }
            if (quietRounds.isNotEmpty()) {
                val results = items.filter { it.kind == "tool_result" && it.toolUseId != null }.associateBy { it.toolUseId!! }
                for ((id, ordered) in quietRounds) {
                    val live = lines.any { line ->
                        line is ChatLine.Work && line.live && (
                            (line.id == persona.core.domain.lines.LiveWorkId && quietRound == id) ||
                                quietRoundOf[line.id.removePrefix("w-")] == id ||
                                line.steps.any { quietRoundOf[it.originalId()] == id }
                            )
                    }
                    if (!supervisionVisible(ordered, results, live)) ordered.mapTo(quiet) { it.id }
                }
            }
            val quietGroups = lines.filterIsInstance<ChatLine.Work>().filter { line ->
                line.id.removePrefix("w-") in quiet || line.steps.any { it.originalId() in quiet }
            }.mapTo(mutableSetOf()) { it.id }
            if (quietRound != null && quietRound in quiet) quietGroups += persona.core.domain.lines.LiveWorkId
            val record = mutableListOf<ChatLine>()
            val visible = lines.mapNotNull { line ->
                val hidden = when (line) {
                    is ChatLine.Row -> line.id in quiet || line.id in hints
                    is ChatLine.UserImages -> line.images.all { it.id in quiet }
                    is ChatLine.Work -> line.id in quietGroups
                    is ChatLine.Step -> line.groupId in quietGroups || line.step.originalId() in hints
                    is ChatLine.End -> line.groupId in quietGroups
                    // What a quiet run's work looked at goes with its work line.
                    is ChatLine.Viewed -> "w-" + line.id.removePrefix("vi-") in quietGroups
                    is ChatLine.ApiError -> line.id in quiet
                    is ChatLine.EmptyResponse -> line.user.id in quiet
                    is ChatLine.Recaps, is ChatLine.Wakes -> true
                    is ChatLine.Extra -> (line.payload as? AssistantExtra.Feed)?.item?.let(AssistantTaskCards::isBackgroundEvent) == true
                    else -> false
                }
                if (hidden) { record += line; null }
                else if (line is ChatLine.Work) {
                    val clean = line.steps.filterNot { it.originalId() in hints }
                    if (clean != line.steps) record += line
                    if (clean.isEmpty() && !line.live) null else line.copy(steps = clean)
                } else line
            }
            if (folding == null) return AssistantConversation(visible, record)
            // A server scope="background" fold at the tail has no client round of its own; still run the fold pass so
            // it is represented as a lazy unified member instead of a raw work line (#35466).
            val hasUnifiedServerFolds = folding.unified &&
                items.any { it.kind == "fold" && it.fold?.scope == "background" }
            if (rounds.isEmpty() && !hasUnifiedServerFolds) return AssistantConversation(visible, record)
            val activities = mutableMapOf<String, SupervisionActivity>()
            val foreground = fold(visible, items, folding, roundOf, rounds, liveRound = round,
                activities = activities.takeIf { collaborationRoles })
            return AssistantConversation(foreground, record, activities)
        }

        /**
         * Each folded round's lines, which are consecutive, become one [BackgroundRound] line followed by them while it is
         * open; a round that must stay shown ([supervisionVisible]) keeps its lines as they are. With
         * [BackgroundFolding.unified], consecutive folded rounds coalesce into one [UnifiedBackgroundGroup] summary row.
         */
        private fun fold(
            lines: List<ChatLine>, items: List<Item>, folding: BackgroundFolding, roundOf: Map<String, String>,
            rounds: Map<String, Pair<MessageSource, List<Item>>>, liveRound: String?,
            activities: MutableMap<String, SupervisionActivity>?,
        ): List<ChatLine> {
            val workRound = mutableMapOf<String, String>()
            fun of(line: ChatLine): String? = when (line) {
                is ChatLine.Row -> line.row.item?.id?.let(roundOf::get) ?: line.row.steps.firstNotNullOfOrNull { roundOf[it.originalId()] }
                is ChatLine.UserImages -> line.images.firstNotNullOfOrNull { roundOf[it.id] }
                // Working with nothing of this run yet: the run belongs to the round the last input started.
                is ChatLine.Work -> (if (line.id == persona.core.domain.lines.LiveWorkId) liveRound
                    else roundOf[line.id.removePrefix("w-")] ?: line.steps.firstNotNullOfOrNull { roundOf[it.originalId()] })
                    ?.also { workRound[line.id] = it }
                is ChatLine.Collaboration -> roundOf[line.call.use.id]
                is ChatLine.Step -> workRound[line.groupId]
                is ChatLine.End -> workRound[line.groupId]
                is ChatLine.Viewed -> workRound["w-" + line.id.removePrefix("vi-")]
                is ChatLine.ApiError -> roundOf[line.item.id]
                is ChatLine.EmptyResponse -> roundOf[line.user.id]
                else -> null
            }
            val owners = lines.map(::of)
            val results = items.filter { it.kind == "tool_result" && it.toolUseId != null }.associateBy { it.toolUseId!! }
            val out = ArrayList<ChatLine>(lines.size)

            /** One foldable run ready to be emitted or coalesced into a unified group. */
            class FoldedBlock(
                val member: UnifiedFoldMember,
                val lineId: String,
                val round: BackgroundRound?,
                val members: List<ChatLine>,
                val open: Boolean,
            )

            fun emitRoundBlock(block: FoldedBlock) {
                val round = block.round ?: return
                out += ChatLine.Extra(block.lineId, round)
                if (block.open) out += block.members
                else out += block.members.filterIsInstance<ChatLine.Collaboration>()
            }

            var groupBuffer = ArrayList<FoldedBlock>()
            fun flushGroup() {
                if (groupBuffer.isEmpty()) return
                val blocks = groupBuffer
                groupBuffer = ArrayList()
                if (!folding.unified) {
                    blocks.forEach { emitRoundBlock(it) }
                    return
                }
                val members = blocks.map { it.member }
                if (members.size == 1) {
                    val only = blocks.single()
                    when (val member = members.single()) {
                        is UnifiedFoldMember.Round -> emitRoundBlock(only)
                        is UnifiedFoldMember.ServerFold -> out += ChatLine.Extra(member.id, member)
                    }
                    return
                }
                val group = coalesceUnifiedGroups(members, folding.open, folding.reveal).single()
                out += ChatLine.Extra(group.id, group)
                if (group.open) {
                    // Timeline expansion: each member keeps its own header and per-round disclosure.
                    blocks.forEach { b ->
                        when (val member = b.member) {
                            is UnifiedFoldMember.Round -> emitRoundBlock(b)
                            is UnifiedFoldMember.ServerFold -> out += ChatLine.Extra(member.id, member)
                        }
                    }
                } else {
                    // Keep the rare role-activity collaboration rows visible under the summary.
                    blocks.forEach { b -> out += b.members.filterIsInstance<ChatLine.Collaboration>() }
                }
            }

            /**
             * A server `scope="background"` placeholder arrives as a `fold` step inside a Work line. Only a line that
             * consists solely of such placeholders is absorbed into the unified run; mixed work lines keep their normal
             * fold rendering so no tool step is lost.
             */
            fun serverBackgroundBlocks(line: ChatLine.Work): List<FoldedBlock>? {
                if (!folding.unified) return null
                val folded = line.steps.mapNotNull { step ->
                    (step as? persona.core.domain.lines.WorkItem.Folded)?.item?.item?.takeIf {
                        it.kind == "fold" && it.fold?.scope == "background"
                    }
                }
                if (folded.isEmpty() || folded.size != line.steps.size) return null
                return folded.map { foldItem ->
                    val fold = foldItem.fold!!
                    val member = UnifiedFoldMember.ServerFold(
                        foldItem = foldItem,
                        category = serverFoldCounts(fold).firstOrNull()?.kind ?: BackgroundFoldCategories.NOTICE,
                        rounds = serverFoldRounds(fold),
                        categories = serverFoldCounts(fold),
                    )
                    FoldedBlock(member = member, lineId = foldItem.id, round = null, members = emptyList(), open = false)
                }
            }

            var i = 0
            while (i < lines.size) {
                val id = owners[i]
                if (id == null) {
                    val serverBlocks = (lines[i] as? ChatLine.Work)?.let(::serverBackgroundBlocks)
                    if (serverBlocks != null) {
                        // Absorb the placeholder(s) into the current unified run; a later real line flushes it.
                        groupBuffer += serverBlocks
                        i++; continue
                    }
                    flushGroup()
                    out += lines[i]; i++; continue
                }
                // Up to the round's last line, so a round is one fold whatever is drawn between its parts.
                val end = owners.lastIndexOf(id)
                val members = lines.subList(i, end + 1)
                i = end + 1
                val live = members.any { (it is ChatLine.Work && it.live) || (it is ChatLine.Collaboration && it.live) }
                val (source, ordered) = rounds.getValue(id)
                val isReview = source.kind == InternalCardReview.KIND
                // Card reviews always fold. Owner-visible replies and requests keep their regular chat rows.
                val legacyPromoted = !isReview && supervisionVisible(ordered, results, live)
                val category = if (folding.unified) {
                    unifiedRoundCategory(ordered, results, source, folding.active, folding.leaderFocused)
                } else null
                val promoted = if (folding.unified) !isReview && category == null else legacyPromoted
                val lineId = BackgroundFolding.lineId(id)
                val disclosureId = if (promoted) id else lineId
                val open = disclosureId in folding.open || ordered.any { it.id == folding.reveal }
                if (activities != null && source.kind == BackgroundFolding.supervision.kind) {
                    val input = ordered.first()
                    val activity = SupervisionActivity(
                        input = input,
                        source = source,
                        promoted = promoted,
                        live = live,
                        open = open,
                        failed = !live && (ordered.any(::isTurnInterrupt) || members.any { it is ChatLine.ApiError }),
                        model = ordered.lastOrNull { it.role == "assistant" && !it.model.isNullOrBlank() }?.model,
                    )
                    activities[id] = activity
                    if (!promoted) activities[lineId] = activity
                }
                if (promoted) {
                    flushGroup()
                    out += members; continue
                }
                val record = members.filterNot { it is ChatLine.Collaboration }
                val summary = if (live) null else backgroundSummary(ordered, results, source)
                val round = BackgroundRound(lineId, source, live, open, record, summary)
                val resolvedCategory = category ?: BackgroundFoldCategories.NOTICE
                groupBuffer += FoldedBlock(
                    member = UnifiedFoldMember.Round(
                        round = round,
                        category = resolvedCategory,
                        settledApproval = resolvedCategory == BackgroundFoldCategories.SETTLED_APPROVAL,
                    ),
                    lineId = lineId,
                    round = round,
                    members = members,
                    open = open,
                )
            }
            flushGroup()
            return out
        }
    }
}

/** Display state for one supervision turn. Its reply, requests and work remain their own transcript rows. */
data class SupervisionActivity(
    val input: Item,
    val source: MessageSource,
    val promoted: Boolean,
    val live: Boolean,
    val open: Boolean,
    val failed: Boolean,
    val model: String?,
)

private fun WorkItem.originalId(): String = when (this) {
    is WorkItem.Tool -> call.use.id
    is WorkItem.Thought -> item.id
    is WorkItem.Folded -> item.id
    is WorkItem.Narration -> item.id
}
