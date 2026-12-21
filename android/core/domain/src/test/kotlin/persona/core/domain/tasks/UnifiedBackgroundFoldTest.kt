package persona.core.domain.tasks

import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.Injected
import persona.core.contracts.Item
import persona.core.contracts.MessageSource
import persona.core.contracts.ModelRefusal
import persona.core.contracts.PlanTask
import persona.core.contracts.TaskPlan
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.LineItem
import persona.core.domain.lines.LineOptions
import persona.core.domain.lines.chatLines

/** #35466: heterogeneous unified background coalescing, settled-approval collapse and fail-visible boundaries. */
class UnifiedBackgroundFoldTest {
    private fun user(n: Int, text: String, source: MessageSource? = null) =
        Item("u$n", n, ts = "2026-12-20T10:00:${n.toString().padStart(2, '0')}Z", role = "user", kind = "text",
            text = text, source = source)
    private fun reply(n: Int, text: String = "Done") =
        Item("a$n", n, role = "assistant", kind = "text", text = text)
    private fun use(n: Int, tool: String, input: kotlinx.serialization.json.JsonObject? = null) =
        Item("use$n", n, role = "assistant", kind = "tool_use", toolUseId = "call$n", toolName = tool, toolInput = input)
    private fun result(n: Int, call: Int, text: String = "ok", error: Boolean? = null) =
        Item("res$n", n, role = "user", kind = "tool_result", toolUseId = "call$call", text = text, isError = error)

    private fun project(items: List<Item>, folding: BackgroundFolding = BackgroundFolding(unified = true)): List<ChatLine> =
        AssistantConversation.project(chatLines(items.map(::LineItem), LineOptions()).lines, items, folding).foreground

    private fun groups(lines: List<ChatLine>): List<UnifiedBackgroundGroup> =
        lines.mapNotNull { (it as? ChatLine.Extra)?.payload as? UnifiedBackgroundGroup }

    private fun rounds(lines: List<ChatLine>): List<BackgroundRound> =
        lines.mapNotNull { (it as? ChatLine.Extra)?.payload as? BackgroundRound }

    @Test fun heterogeneousRoundsBetweenTwoUserMessagesCoalesceIntoOneGroupWithBreakdown() {
        val conv = MessageSource("conversation", "c2", "Release plan")
        val patrol = MessageSource("patrol", title = "Daily check")
        val items = listOf(
            user(1, "My question"), reply(2),
            user(3, "Check the build", conv), use(4, "Bash"), result(5, 4), reply(6, "Build green"),
            user(7, "Daily check", patrol), reply(8, "All quiet"),
            user(9, "Next question"), reply(10),
        )
        val group = groups(project(items)).single()
        assertEquals(2, group.count)
        assertEquals(listOf(BackgroundFoldCategories.CONVERSATION, BackgroundFoldCategories.PATROL),
            group.counts.map { it.kind })
        assertEquals(listOf(1, 1), group.counts.map { it.count })
        // The individual round headers are not emitted while the group is collapsed.
        assertTrue(rounds(project(items)).isEmpty())
        // The real user messages stay in the stream around the group.
        val lines = project(items)
        val groupIndex = lines.indexOfFirst { (it as? ChatLine.Extra)?.payload is UnifiedBackgroundGroup }
        assertTrue(groupIndex > 0)
        assertEquals("u9", lines[groupIndex + 1].id)
    }

    @Test fun separateRunsAroundRealUserMessagesBecomeSeparateGroups() {
        val conv = MessageSource("conversation", "c2", "Plan")
        val patrol = MessageSource("patrol", title = "Patrol")
        val items = listOf(
            user(1, "First"),
            user(2, "Background one", conv), reply(3),
            user(4, "Background two", patrol), reply(5),
            user(6, "Real reply question"), reply(7),
            user(8, "Background three", conv), reply(9),
            user(10, "Background four", patrol), reply(11),
            user(12, "Done"),
        )
        val all = project(items)
        val groups = groups(all)
        assertEquals(2, groups.size)
        assertEquals(2, groups[0].count)
        assertEquals(2, groups[1].count)
        // A real user message sits between the two group rows.
        fun ChatLine.isGroup() = (this as? ChatLine.Extra)?.payload is UnifiedBackgroundGroup
        val firstGroup = all.indexOfFirst { it.isGroup() }
        val secondGroup = all.drop(firstGroup + 1).indexOfFirst { it.isGroup() } + firstGroup + 1
        assertTrue(firstGroup < secondGroup)
        assertTrue(all.subList(firstGroup, secondGroup).any { it.id == "u6" })
    }

    @Test fun settledAskUserRoundIsClassifiedSettledApprovalAndCollapsesIntoGroup() {
        val conv = MessageSource("conversation", "c2", "Release")
        val patrol = MessageSource("patrol", title = "Patrol")
        val settledAsk = buildJsonObject { put("interaction_id", "ia-1") }
        val items = listOf(
            user(1, "Go"),
            user(2, "Approve the release", conv),
            use(3, "ask_user", buildJsonObject { put("question", "Ship it?") }),
            result(4, 3, settledAsk.toString()),
            use(5, "Bash"), result(6, 5),
            user(7, "Daily patrol", patrol), reply(8),
            user(9, "Thanks"),
        )
        val category = unifiedRoundCategory(
            items.filter { it.seq in 2..6 },
            items.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! },
            conv, ActivePendingSignals(),
        )
        assertEquals(BackgroundFoldCategories.SETTLED_APPROVAL, category)
        val group = groups(project(items)).single()
        assertEquals(2, group.count)
        assertEquals(BackgroundFoldCategories.SETTLED_APPROVAL, group.counts.first { it.kind == BackgroundFoldCategories.SETTLED_APPROVAL }.kind)
        assertEquals(1, group.counts.first { it.kind == BackgroundFoldCategories.SETTLED_APPROVAL }.count)
    }

    @Test fun pendingAskUserWithoutResultStaysFailVisible() {
        val conv = MessageSource("conversation", "c2", "Release")
        val items = listOf(
            user(1, "Go"),
            user(2, "Approve?", conv),
            use(3, "ask_user", buildJsonObject { put("question", "Ship it?") }),
            user(4, "Next"),
        )
        val category = unifiedRoundCategory(
            items.filter { it.seq in 2..3 },
            emptyMap(), conv, ActivePendingSignals(),
        )
        assertNull(category)
        val lines = project(items)
        assertTrue("The waiting round must be promoted, not grouped", groups(lines).isEmpty())
        assertTrue("The pending user/ask line stays visible", lines.any { it.id == "u2" })
    }

    @Test fun pendingAskUserWithActiveInteractionIdStaysFailVisible() {
        val conv = MessageSource("conversation", "c2", "Release")
        val receipt = buildJsonObject { put("interaction_id", "ia-live") }.toString()
        val ordered = listOf(
            user(2, "Approve?", conv),
            use(3, "ask_user"), result(4, 3, receipt),
        )
        val results = ordered.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! }
        assertNull(unifiedRoundCategory(ordered, results, conv, ActivePendingSignals(activeInteractionIds = setOf("ia-live"))))
        assertEquals(
            BackgroundFoldCategories.SETTLED_APPROVAL,
            unifiedRoundCategory(ordered, results, conv, ActivePendingSignals(activeInteractionIds = setOf("other"))),
        )
    }

    @Test fun urgentCallAndRefusalAlwaysStayOwnerVisible() {
        val conv = MessageSource("conversation", "c2", "On-call")
        val urgent = listOf(user(2, "Call", conv), use(3, "urgent_call"))
        // urgent_call is an explicit ring and always stays expanded.
        assertEquals("owner", roundSignal(urgent, emptyMap(), ActivePendingSignals()))

        val refusal = listOf(user(2, "Do it", conv),
            Item("r3", 3, role = "assistant", kind = "text", text = "I can't", modelRefusal = ModelRefusal()))
        assertEquals("owner", roundSignal(refusal, emptyMap(), ActivePendingSignals()))
    }

    @Test fun serverFoldCountsTolerateUnknownKindsAndMissingCategories() {
        val fold = persona.core.contracts.Fold(
            scope = "background", rounds = 3,
            categories = listOf(
                persona.core.contracts.FoldCategoryCount("patrol", 2),
                persona.core.contracts.FoldCategoryCount("future_kind", 1),
            ),
        )
        val counts = serverFoldCounts(fold)
        assertEquals(listOf("patrol", "notice"), counts.map { it.kind })
        assertEquals(3, counts.sumOf { it.count })
        assertEquals(3, serverFoldRounds(fold))

        val empty = persona.core.contracts.Fold(scope = "background")
        assertEquals(1, serverFoldRounds(empty))
        assertEquals(listOf(BackgroundFoldCategories.SUPERVISION), serverFoldCounts(empty).map { it.kind })
    }

    @Test fun continuationCursorFollowsMoreAndStopsAtTheBoundary() {
        assertEquals(6, backgroundFoldNextFromSeq(currentFrom = 1, throughSeq = 10, lastSeq = 5, more = true))
        assertNull(backgroundFoldNextFromSeq(1, 10, 5, more = false))
        assertNull(backgroundFoldNextFromSeq(1, 10, 10, more = true))
        // A cursor that did not move past the current from must not spin.
        assertNull(backgroundFoldNextFromSeq(5, 10, 4, more = true))
        assertNull(backgroundFoldNextFromSeq(1, 10, null, more = true))
    }

    @Test fun serverBackgroundFoldPlaceholderProjectsAsLazyServerFoldMember() {
        val foldItem = Item(
            "bgfold1#0", 20, role = "assistant", kind = "fold",
            fold = persona.core.contracts.Fold(
                throughSeq = 40, scope = "background", rounds = 2,
                categories = listOf(persona.core.contracts.FoldCategoryCount("patrol", 2)),
            ),
        )
        // A real user message frames the tail run; the server fold is the background activity in it.
        val items = listOf(user(1, "Question"), reply(2), foldItem)
        val lines = project(items)
        val serverFolds = lines.mapNotNull { (it as? ChatLine.Extra)?.payload as? UnifiedFoldMember.ServerFold }
        // Either a standalone ServerFold row or a group containing it; the placeholder must not render as raw work.
        val groupWithServer = groups(lines).flatMap { g ->
            g.members.filterIsInstance<UnifiedFoldMember.ServerFold>()
        }
        assertTrue(serverFolds.isNotEmpty() || groupWithServer.isNotEmpty())
        val member = (serverFolds + groupWithServer).single()
        assertEquals("bgfold1#0", member.id)
        assertEquals(2, member.count)
        assertEquals(BackgroundFoldCategories.PATROL, member.categories.single().kind)
    }

    @Test fun groupOpenStateHonorsGroupAndMemberIds() {        val member = UnifiedFoldMember.Round(
            BackgroundRound("bg-u2", MessageSource("patrol"), live = false, open = false, lines = emptyList()),
            BackgroundFoldCategories.PATROL,
        )
        val closed = coalesceUnifiedGroups(listOf(member))
        assertFalse(closed.single().open)
        val byGroup = coalesceUnifiedGroups(listOf(member), openIds = setOf(closed.single().id))
        assertTrue(byGroup.single().open)
        val byMember = coalesceUnifiedGroups(listOf(member), revealId = "bg-u2")
        assertTrue(byMember.single().open)
        assertNotNull(unifiedGroupId("bg-u2"))
    }

    // #35946 follow-up P1: the unified roundSignal scan must keep the fail-visible injected supervision
    // promotion (state="supervise", level="user") that the legacy supervisionVisible check had.
    @Test fun userLevelSupervisionInjectionStaysOwnerVisibleInUnifiedPath() {
        val userLevel = Item(
            "u2", 2, role = "user", kind = "text", text = "Supervision needs the owner",
            injected = Injected(kind = "system", state = "supervise", level = "user"),
        )
        val ordered = listOf(userLevel, reply(3, "Handled"))
        assertEquals("owner", roundSignal(ordered, emptyMap(), ActivePendingSignals()))
        assertNull(
            unifiedRoundCategory(ordered, emptyMap(), MessageSource("supervision"), ActivePendingSignals()),
        )
        // A non-user supervision level still folds normally: the rule is specifically level="user".
        val infoLevel = Item(
            "u2", 2, role = "user", kind = "text", text = "Routine supervision note",
            injected = Injected(kind = "system", state = "supervise", level = "info"),
        )
        assertEquals(
            BackgroundFoldCategories.SUPERVISION,
            unifiedRoundCategory(
                listOf(infoLevel, reply(3)), emptyMap(),
                MessageSource("supervision"), ActivePendingSignals(),
            ),
        )
        // End-to-end through the chat projection (the app projects with inline=true): the user-level round is
        // promoted verbatim instead of being absorbed into the unified summary group.
        val items = listOf(user(1, "Go"), userLevel, reply(3, "Handled"), user(4, "Thanks"))
        val lines = AssistantConversation.project(
            chatLines(items.map(::LineItem), LineOptions()).lines,
            items,
            BackgroundFolding(unified = true),
            inline = true,
        ).foreground
        assertTrue(groups(lines).isEmpty())
        assertTrue(lines.any { it.id == "u2" })
    }

    // #35946 follow-up P2: when two consecutive folded rounds merge, a search/?at= hit inside one member
    // sets that member round's open flag; the group must inherit it instead of staying collapsed.
    @Test fun openMemberRoundPropagatesToCoalescedGroup() {
        val first = UnifiedFoldMember.Round(
            BackgroundRound("bg-u2", MessageSource("conversation", "c2"), live = false, open = false, lines = emptyList()),
            BackgroundFoldCategories.CONVERSATION,
        )
        val second = UnifiedFoldMember.Round(
            BackgroundRound("bg-u7", MessageSource("patrol"), live = false, open = true, lines = emptyList()),
            BackgroundFoldCategories.PATROL,
        )
        val group = coalesceUnifiedGroups(listOf(first, second)).single()
        assertTrue(group.open)
        // The group id/reveal matching alone cannot see an item id inside a member; the round flag is the carrier.
        val closed = coalesceUnifiedGroups(listOf(first, second.mapRoundOpen(false)))
        assertFalse(closed.single().open)
    }

    private fun UnifiedFoldMember.Round.mapRoundOpen(open: Boolean): UnifiedFoldMember.Round =
        copy(round = round.copy(open = open))

    @Test fun revealHitInsideSecondRoundOpensWholeUnifiedGroupAndBody() {
        val conv = MessageSource("conversation", "c2", "Release plan")
        val patrol = MessageSource("patrol", title = "Daily check")
        val items = listOf(
            user(1, "My question"), reply(2),
            user(3, "Check the build", conv), use(4, "Bash"), result(5, 4), reply(6, "Build green"),
            user(7, "Daily check", patrol), reply(8, "All quiet"),
            user(9, "Next question"), reply(10),
        )
        val lines = project(items, BackgroundFolding(unified = true, reveal = "a8"))
        val group = groups(lines).single()
        assertTrue("A reveal inside the second member opens the merged group", group.open)
        assertTrue(rounds(lines).any { it.id == "bg-u7" && it.open })
        assertTrue("The revealed round's body is emitted", lines.any { it.id == "a8" })
        // Without the reveal the same run stays one collapsed summary row.
        val collapsed = groups(project(items)).single()
        assertFalse(collapsed.open)
    }

    // #35946 follow-up P2: open task_plan cards are live pending signals; their round must not settle into
    // settled_approval and fold while the Start button still awaits the owner.
    @Test fun activePendingSignalsCollectsOpenPlansScopedToSession() {
        val interactions = listOf(
            Interaction(id = "ia-1", toolUseId = "call-1"),
            Interaction(id = "ia-2"),
        )
        val plans = mapOf(
            "p-open" to TaskPlan(id = "p-open", conversation = "c1", state = "open"),
            "p-blank" to TaskPlan(id = "p-blank", conversation = "", state = "open"),
            "p-other" to TaskPlan(id = "p-other", conversation = "c2", state = "open"),
            "p-dismissed" to TaskPlan(id = "p-dismissed", conversation = "c1", state = "dismissed"),
            "p-deferred" to TaskPlan(
                id = "p-deferred", conversation = "c1", state = "started",
                tasks = listOf(PlanTask(permissionDeferred = true)),
            ),
        )
        val signals = activePendingSignals("c1", interactions, plans)
        assertEquals(setOf("call-1"), signals.activeToolUseIds)
        assertEquals(setOf("ia-1", "ia-2"), signals.activeInteractionIds)
        assertEquals(setOf("p-open", "p-blank", "p-deferred"), signals.activePlanIds)
    }

    @Test fun openTaskPlanRoundStaysFailVisibleAndCollapsesAfterClose() {
        val conv = MessageSource("conversation", "c2", "Release")
        val receipt = buildJsonObject { put("plan_id", "plan-1") }.toString()
        val items = listOf(
            user(1, "Go"),
            user(2, "Plan the release", conv),
            use(3, "task_plan"), result(4, 3, receipt),
            reply(5, "Plan ready"),
        )
        val results = items.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! }
        val ordered = items.filter { it.seq in 2..5 }
        val openSignals = ActivePendingSignals(activePlanIds = setOf("plan-1"))
        assertEquals("owner", roundSignal(ordered, results, openSignals))
        assertNull(unifiedRoundCategory(ordered, results, conv, openSignals))
        val openLines = project(items, BackgroundFolding(unified = true, active = openSignals))
        assertTrue("An awaiting plan card is promoted, not grouped", groups(openLines).isEmpty())
        assertTrue(openLines.any { it.id == "u2" })

        // Once the plan is closed/dismissed (no active plan id), the same settled round collapses.
        assertEquals(
            BackgroundFoldCategories.SETTLED_APPROVAL,
            unifiedRoundCategory(ordered, results, conv, ActivePendingSignals()),
        )
        val closedLines = project(items, BackgroundFolding(unified = true))
        val closedRound = rounds(closedLines).single()
        assertFalse(closedRound.open)
        assertFalse("The collapsed plan round's body is hidden", closedLines.any { it.id == "u2" })
    }

    // #36137 Phase 3B / Plan A: every non-user round without an active owner-action requirement merges into ONE
    // contiguous group. This mirrors server TestFoldBackgroundPlanAUnifiedBoundary fixture-for-fixture.
    private fun planAItems(activePlanIds: Set<String> = emptySet()): List<Item> {
        val supervision = MessageSource("supervision")
        val conversation = MessageSource("conversation", "c2", "Relay")
        val patrol = MessageSource("patrol", title = "Daily patrol")
        val followup = MessageSource("followup", "main", "daily follow-up")
        return listOf(
            user(1, "real question"), reply(2, "real answer"),
            // patrol round
            user(10, "patrol tick", patrol), use(11, "Bash"), result(12, 11, "ok"), reply(13, "All quiet"),
            // autonomous acceptance closeout: accepted, no user_check, Chinese receipt + closing prose
            user(20, "supervise the finished task", supervision),
            use(21, "task_review", buildJsonObject {
                put("verdict", "accepted"); put("summary", "all checks pass")
            }),
            result(22, 21, "验收通过，任务已自主关单。"),
            reply(23, "已完成验收并关闭任务，无需你操作。"),
            // settled / auto-dispatched task_plan summary: plan no longer active
            user(30, "dispatch the plan", supervision),
            use(31, "task_plan", buildJsonObject { put("plan_id", "plan-done-1") }),
            result(32, 31, """{"plan_id":"plan-done-1","state":"completed","dispatched":3}"""),
            reply(33, "Dispatched 3 tasks — 3 completed."),
            // scheduled follow-up
            user(40, "scheduled follow-up", followup),
            reply(41, "follow-up report ready"),
            use(42, "Bash"), result(43, 42, "ok"),
            // relay from another conversation
            user(50, "relay result", conversation),
            reply(51, "the other conversation finished its research"),
            user(60, "next real question"), reply(61, "next answer"),
        )
    }

    private fun projectPlanA(activePlanIds: Set<String> = emptySet()): List<ChatLine> =
        AssistantConversation.project(
            chatLines(planAItems().map(::LineItem), LineOptions()).lines,
            planAItems(),
            BackgroundFolding(unified = true, active = ActivePendingSignals(activePlanIds = activePlanIds)),
            inline = true,
        ).foreground

    @Test fun planAAllSettledNonUserRoundsMergeIntoOneContiguousGroup() {
        val lines = projectPlanA()
        val group = groups(lines).single()
        assertEquals("All five background rounds merge without splitting", 5, group.count)
        assertTrue("Both real exchanges survive around the group", lines.any { it.id == "u1" } && lines.any { it.id == "u60" })
        assertTrue("The real answer lines stay raw", lines.any { it.id == "a2" } && lines.any { it.id == "a61" })
        assertTrue("Collapsed group emits no per-round headers", rounds(lines).isEmpty())
        // The acceptance closeout is classified as plain supervision, the settled plan as settled approval.
        val categories = group.counts.map { it.kind }
        assertTrue(categories.contains(BackgroundFoldCategories.SUPERVISION))
        assertTrue(categories.contains(BackgroundFoldCategories.SETTLED_APPROVAL))
        assertTrue(categories.contains(BackgroundFoldCategories.PATROL))
        assertTrue(categories.contains(BackgroundFoldCategories.CONVERSATION))
    }

    @Test fun planAActiveStartCardSplitsTheRunAndStaysRaw() {
        val lines = projectPlanA(activePlanIds = setOf("plan-done-1"))
        val merged = groups(lines)
        assertEquals("Two folds separated by the open Start round", 2, merged.size)
        assertEquals(2, merged[0].count) // patrol + acceptance
        assertEquals(2, merged[1].count) // follow-up + relay
        assertTrue("The active plan round's opening stays visible", lines.any { it.id == "u30" })
        // The plan round itself is promoted: no group claims its settled-approval member.
        assertTrue(merged.none { g -> g.members.any { it.id == "bg-u30" } })
    }

    @Test fun planAAcceptedWithUserCheckAndNeedsUserStayOwnerVisible() {
        val conv = MessageSource("supervision")
        val userCheck = listOf(
            user(10, "supervise", conv),
            use(11, "task_review", buildJsonObject { put("verdict", "accepted"); put("user_check", true) }),
            result(12, 11, """{"background":true}"""),
            reply(13, "Please confirm the acceptance."),
        )
        val userCheckResults = userCheck.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! }
        assertEquals("owner", roundSignal(userCheck, userCheckResults, ActivePendingSignals()))
        assertNull(unifiedRoundCategory(userCheck, userCheckResults, conv, ActivePendingSignals()))
        val projected = AssistantConversation.project(
            chatLines(userCheck.map(::LineItem), LineOptions()).lines,
            userCheck, BackgroundFolding(unified = true), inline = true,
        ).foreground
        assertTrue(groups(projected).isEmpty())
        assertTrue(projected.any { it.id == "u10" })

        val needsUser = listOf(
            user(20, "supervise", conv),
            use(21, "task_review", buildJsonObject { put("verdict", "needs_user") }),
            result(22, 21, "needs decision"),
            reply(23, "Please decide."),
        )
        val needsResults = needsUser.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! }
        assertEquals("owner", roundSignal(needsUser, needsResults, ActivePendingSignals()))
        assertNull(unifiedRoundCategory(needsUser, needsResults, conv, ActivePendingSignals()))
    }

    @Test fun planAMalformedOrInFlightTaskReviewFailsClosedToOwner() {
        val conv = MessageSource("supervision")
        // A review call whose arguments are not a JSON object leaves the verdict unknown: fail closed.
        val malformedArgs = Item("use11", 11, role = "assistant", kind = "tool_use", toolUseId = "call11",
            toolName = "task_review", toolInput = kotlinx.serialization.json.JsonPrimitive("not-an-object"))
        val items = listOf(user(10, "supervise", conv), malformedArgs, result(12, 11, "ok"))
        val results = items.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! }
        assertEquals("owner", roundSignal(items, results, ActivePendingSignals()))
        // A still-unpaired review call is a live turn and stays fail-visible, like the server's unpaired-call boundary.
        val inFlight = listOf(user(20, "supervise", conv), use(21, "task_review", buildJsonObject { put("verdict", "accepted") }))
        assertEquals("owner", roundSignal(inFlight, emptyMap(), ActivePendingSignals()))
    }

    @Test fun planAIncompleteStoredTaskReviewFailsClosedToOwner() {
        val conv = MessageSource("supervision")
        // An oversized persisted review row carries stored.complete=false with truncated arguments; the server's
        // ownerFacingToolOutcome fails closed before inspecting the verdict or result.
        val truncated = Item("use14", 14, role = "assistant", kind = "tool_use", toolUseId = "call14",
            toolName = "task_review", toolInput = buildJsonObject { put("verdict", "accepted") },
            stored = persona.core.contracts.StoredItem(complete = false))
        val items = listOf(user(13, "supervise", conv), truncated, result(15, 14, "Accepted."))
        val results = items.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! }
        assertEquals("owner", roundSignal(items, results, ActivePendingSignals()))

        // The same accepted closeout folds once the durable copy is complete (or the marker is absent).
        val complete = truncated.copy(stored = persona.core.contracts.StoredItem(complete = true))
        val completeItems = listOf(user(13, "supervise", conv), complete, result(15, 14, "Accepted."))
        val completeResults = completeItems.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! }
        assertNull(roundSignal(completeItems, completeResults, ActivePendingSignals()))
    }

    @Test fun planAIncompleteStoredTaskReviewWithErrorResultStillFailsClosed() {
        // Round-1 review gap #2: the Stored.Complete guard must run before the result.isError skip, exactly like the
        // server ownerFacingToolOutcome ordering. An incomplete truncated review with an ERROR outcome is still owner.
        val conv = MessageSource("supervision")
        val truncated = Item("use14", 14, role = "assistant", kind = "tool_use", toolUseId = "call14",
            toolName = "task_review", toolInput = buildJsonObject { put("verdict", "accepted") },
            stored = persona.core.contracts.StoredItem(complete = false))
        val errorResult = result(15, 14, "truncated args blown up", error = true)
        val items = listOf(user(13, "supervise", conv), truncated, errorResult)
        val results = items.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! }
        assertEquals("owner", roundSignal(items, results, ActivePendingSignals()))
        assertTrue(supervisionVisible(items, results, live = false))

        // Contrast: a COMPLETE review with an error outcome is skipped by the generic error rule and is not owner
        // (terminal errors are caught separately by isTerminalBlockingError on the answer/notice).
        val complete = truncated.copy(stored = persona.core.contracts.StoredItem(complete = true))
        val completeItems = listOf(user(13, "supervise", conv), complete, errorResult)
        val completeResults = completeItems.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! }
        assertNull(roundSignal(completeItems, completeResults, ActivePendingSignals()))
        assertFalse(supervisionVisible(completeItems, completeResults, live = false))
    }

    @Test fun planATaskReviewDistinguishesMissingFieldsFromWrongTypes() {
        // Round-1 review gap #5: Go json.Unmarshal into {Verdict string; UserCheck bool} errors on a present-but-wrong
        // type and fails closed; a missing/null field takes the zero value and folds for a plain accepted closeout.
        val conv = MessageSource("supervision")
        fun signalFor(input: kotlinx.serialization.json.JsonObject, error: Boolean = false): String? {
            val call = use(40, "task_review", input)
            val receipt = result(41, 40, "Accepted.", error = error)
            val items = listOf(user(39, "supervise", conv), call, receipt)
            val results = items.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! }
            return roundSignal(items, results, ActivePendingSignals())
        }

        // Wrong-typed verdict (numeric / boolean / object) -> decode error -> owner.
        assertEquals("owner", signalFor(buildJsonObject { put("verdict", 123) }))
        assertEquals("owner", signalFor(buildJsonObject { put("verdict", true) }))
        assertEquals("owner", signalFor(buildJsonObject {
            put("verdict", kotlinx.serialization.json.buildJsonObject { put("x", "y") })
        }))
        // Wrong-typed user_check (string / number) even with an accepted verdict -> owner.
        assertEquals("owner", signalFor(buildJsonObject {
            put("verdict", "accepted"); put("user_check", "true")
        }))
        // Round-2 P2: the discriminating quoted value is "false". kotlinx booleanOrNull leniently parses it to false,
        // which would fold the round; Go json.Unmarshal rejects the string for a bool field and fails closed owner.
        assertEquals("owner", signalFor(buildJsonObject {
            put("verdict", "accepted"); put("user_check", "false")
        }))
        assertEquals("owner", signalFor(buildJsonObject {
            put("verdict", "accepted"); put("user_check", 1)
        }))
        // The same wrong type is fail-visible through the legacy supervisionVisible scan too.
        val stringCheck = listOf(
            user(50, "supervise", conv),
            use(51, "task_review", buildJsonObject { put("verdict", "accepted"); put("user_check", "true") }),
            result(52, 51, "Accepted."),
        )
        val stringCheckResults = stringCheck.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! }
        assertTrue(supervisionVisible(stringCheck, stringCheckResults, live = false))

        // Quoted "false" must likewise stay owner-visible through the legacy scan (not fold as a false boolean).
        val quotedFalseCheck = listOf(
            user(53, "supervise", conv),
            use(54, "task_review", buildJsonObject { put("verdict", "accepted"); put("user_check", "false") }),
            result(55, 54, "Accepted."),
        )
        val quotedFalseResults = quotedFalseCheck.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! }
        assertTrue(supervisionVisible(quotedFalseCheck, quotedFalseResults, live = false))

        // Missing / null fields keep Go zero values: verdict "" falls to default (fold), user_check false folds.
        assertNull(signalFor(buildJsonObject { }))
        assertNull(signalFor(buildJsonObject { put("verdict", kotlinx.serialization.json.JsonNull) }))
        assertNull(signalFor(buildJsonObject { put("verdict", "accepted") }))
        assertNull(signalFor(buildJsonObject {
            put("verdict", "accepted"); put("user_check", kotlinx.serialization.json.JsonNull)
        }))
        // A correctly typed boolean user_check=true still asks the owner to confirm -> visible.
        assertEquals("owner", signalFor(buildJsonObject {
            put("verdict", "accepted"); put("user_check", true)
        }))
    }

    @Test fun planAAskEscalateReceiptRejectsDuplicateAndEscapedDuplicateKeys() {
        // Round-1 review gap #3, mirrored from server fold_supervision_test.go duplicate-key cases: kotlinx's
        // JsonObject last-value-wins must not let a duplicate/escaped key smuggle a background:true past the check.
        val failClosed = listOf(
            """{"background":false,"background":true}""",
            """{"background":true,"message":"a","message":"b"}""",
            """{"background":true,"back\u0067round":false}""",
            """{"background":true}{"x":1}""",
            """{"background":true} The user is asked now.""",
            """{"background":true,"extra":1}""",
            """{"background":true,"message":123}""",
            """[{"background":true}]""",
            """{"message":"1 card went up the chain."}""",
            """{"background":"true"}""",
            """{"background":true,}""",
            // Round-2 P3: a literal (unescaped) C0 control inside a string is invalid JSON for Go's decoder.
            "{\"background\":true,\"message\":\"a\nb\"}",
            "{\"background\":true,\"message\":\"a\tb\"}",
            "{\"background\":true,\"message\":\"a\u0000b\"}",
        )
        failClosed.forEach { body ->
            assertFalse("expected fail-closed for $body", parseInternalAskEscalateJSON(body))
            val item = Item("res", 1, role = "user", kind = "tool_result", toolUseId = "c", text = body)
            assertFalse("internalAskEscalateResult should reject $body", internalAskEscalateResult(item))
        }

        // The canonical minimal and message-bearing receipts remain internal (folded).
        assertTrue(parseInternalAskEscalateJSON("""{"background":true}"""))
        assertTrue(parseInternalAskEscalateJSON("""{"background":true,"message":"climbed to main"}"""))
        // Escaped control sequences are valid JSON and decode to the control character; only raw ones are rejected.
        assertTrue(parseInternalAskEscalateJSON("{\"background\":true,\"message\":\"a\\nb\"}"))

        // An escaped key that is NOT a duplicate is an ordinary valid key only when it is one of the allowed names;
        // an escaped "message" decodes to message and is accepted with a string value.
        assertTrue(parseInternalAskEscalateJSON("""{"background":true,"mes\u0073age":"ok"}"""))

        // End-to-end roundSignal: a duplicate-key receipt that parses to background:true must stay owner-visible.
        val conv = MessageSource("conversation", "c2", "Custody")
        val dupRound = listOf(
            user(60, "escalate", conv),
            use(61, "ask_escalate"),
            result(62, 61, """{"background":false,"background":true}"""),
        )
        val dupResults = dupRound.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! }
        assertEquals("owner", roundSignal(dupRound, dupResults, ActivePendingSignals()))
    }

    @Test fun planATerminalCutoffCoversQuotaModelAndMediaPatterns() {
        // Round-1 review gap #4: terminalCutoffText must match the full assistantwire.CutOff set so terminal cutoffs
        // persisted as plain text by older nodes are not wrongly folded.
        fun terminal(text: String): Boolean = isTerminalBlockingError(
            Item("a", 1, role = "assistant", kind = "text", text = text),
        )
        listOf(
            "You've hit your session limit · resets 4:20pm (Asia/Shanghai)",
            "You’ve hit your weekly limit · resets Sep 28, 4pm (UTC)",
            "RESOURCE_EXHAUSTED (code 429): Individual quota reached",
            "⚠️ Third-party quota reached",
            "Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at 12:00",
            "The 'claude-opus-9' model is not supported when using this account.",
            "mediaresolve: inline media budget exceeded: 25165824 bytes",
            "API Error: mediaresolve: request media exceeds limit 25165824",
            "API 错误：mediaresolve: request inline media budget exceeded", // i18n-ignore: hub marker
            "Prompt is too long · automatic compaction failed: context overflow",
            "This conversation was compacted natively by another session, compaction is sealed and cannot be resumed to that account.",
        ).forEach { text -> assertTrue("expected terminal cutoff: $text", terminal(text)) }

        // Ordinary prose that merely quotes/discusses the same phrases is not a whole-line cutoff.
        listOf(
            "You've hit your target of 90%. Next, the rate limit will reset soon.",
            "Prompt is too long means your request exceeds the model window.",
            "This explains why The 'some-model' model is not supported when using a different plan.",
            "We hit a mediaresolve note while discussing the inline media budget exceeded error.",
        ).forEach { text -> assertFalse("must not treat prose as cutoff: $text", terminal(text)) }
    }

    @Test fun planAInternalAskEscalateFoldsButOwnerEscalationStaysVisible() {
        val conv = MessageSource("conversation", "c2", "Custody")
        val internalReceipt = """{"background":true,"message":"moved up one level internally"}"""
        val internal = listOf(
            user(10, "escalate quietly", conv),
            use(11, "ask_escalate"), result(12, 11, internalReceipt), reply(13, "Handled internally."),
        )
        val internalResults = internal.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! }
        assertNull(roundSignal(internal, internalResults, ActivePendingSignals()))
        assertEquals(BackgroundFoldCategories.CONVERSATION,
            unifiedRoundCategory(internal, internalResults, conv, ActivePendingSignals()))
        assertTrue(internalAskEscalateResult(internalResults.getValue("call11")))

        // Legacy plain-text internal chain receipt still recognized.
        val legacy = Item("res12", 12, role = "user", kind = "tool_result", toolUseId = "call11",
            text = "The card went one level up its custody chain, to supervisor-2.")
        assertTrue(internalAskEscalateResult(legacy))

        // A non-internal receipt means the escalation reached the owner: fail visible.
        val ownerReceipt = Item("res12", 12, role = "user", kind = "tool_result", toolUseId = "call11",
            text = "The owner was asked whether to postpone it")
        assertFalse(internalAskEscalateResult(ownerReceipt))
        val ownerRound = listOf(user(20, "escalate", conv), use(21, "ask_escalate"), ownerReceipt)
        val ownerResults = mapOf("call21" to ownerReceipt.copy(toolUseId = "call21"))
        assertEquals("owner", roundSignal(ownerRound, ownerResults, ActivePendingSignals()))
    }

    @Test fun planAParkedReviewEscalatedToOwnerStaysVisible() {
        val conv = MessageSource("supervision")
        val escalatedReceipt = """{"verdict":"parked","needs_user":true}"""
        val items = listOf(
            user(10, "review", conv),
            use(11, "task_review", buildJsonObject { put("verdict", "parked") }),
            result(12, 11, escalatedReceipt),
        )
        val results = items.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! }
        assertEquals("owner", roundSignal(items, results, ActivePendingSignals()))
        assertTrue(taskReviewEscalatedToOwner(results.getValue("call11")))

        // A parked review with a plain background receipt is not owner-facing and folds.
        val quiet = listOf(
            user(20, "review", conv),
            use(21, "task_review", buildJsonObject { put("verdict", "parked") }),
            result(22, 21, """{"background":true}"""),
        )
        val quietResults = quiet.filter { it.kind == "tool_result" }.associateBy { it.toolUseId!! }
        assertNull(roundSignal(quiet, quietResults, ActivePendingSignals()))
    }

    @Test fun planATerminalApiErrorSplitsTheRunAndStaysVisible() {
        val supervision = MessageSource("supervision")
        // The terminal error that ends the turn is the assistant error answer (renders as an error card); the hub
        // notice shape is covered directly by isTerminalBlockingError/roundSignal below.
        val errorAnswer = Item("a31", 31, role = "assistant", kind = "text", text = "API Error: 502 boom")
        val errorNotice = Item("err1", 30, role = "assistant", kind = "notice", text = "API 错误： boom")
        val items = listOf(
            user(1, "q"), reply(2, "a"),
            user(10, "patrol tick", MessageSource("patrol", title = "Patrol")),
            use(11, "Bash"), result(12, 11, "ok"),
            user(20, "supervision tick", supervision),
            errorAnswer,
            user(40, "patrol again", MessageSource("patrol", title = "Patrol 2")),
            use(41, "Bash"), result(42, 41, "ok"),
        )
        val rawLines = chatLines(items.map(::LineItem), LineOptions()).lines
        val lines = AssistantConversation.project(
            rawLines,
            items, BackgroundFolding(unified = true), inline = true,
        ).foreground
        // Each patrol run is a single member and therefore emits its own round header; the promoted error sits
        // between them instead of being absorbed into one contiguous group.
        assertEquals("The terminal error splits the patrol runs into two folded rounds", 2, rounds(lines).size)
        val errorIndex = lines.indexOfFirst { it.id == "a31" }
        val firstFoldIndex = lines.indexOfFirst { (it as? ChatLine.Extra)?.payload is BackgroundRound }
        val secondFoldIndex = lines.indexOfLast { (it as? ChatLine.Extra)?.payload is BackgroundRound }
        assertTrue("The blocking error card survives raw: ${lines.map { it.id }}", errorIndex >= 0)
        assertTrue("The error sits between the two folds", firstFoldIndex < errorIndex && errorIndex < secondFoldIndex)
        assertEquals("owner", roundSignal(listOf(errorAnswer), emptyMap(), ActivePendingSignals()))
        assertEquals("owner", roundSignal(listOf(errorNotice), emptyMap(), ActivePendingSignals()))
    }

    @Test fun planARetryingApiErrorNoticeIsNotTerminalAndFolds() {
        val retrying = Item("retry1", 31, role = "assistant", kind = "notice",
            text = "API 错误： Overloaded（正在重试）")
        assertFalse(isTerminalBlockingError(retrying))
        val terminal = Item("err1", 31, role = "assistant", kind = "notice", text = "API 错误： boom")
        assertTrue(isTerminalBlockingError(terminal))
        // An assistant answer marked isError is terminal even without a parseable marker.
        val failedAnswer = Item("a2", 2, role = "assistant", kind = "text", text = "Something failed", isError = true)
        assertTrue(isTerminalBlockingError(failedAnswer))
        // A normal narration reply is not a blocking error.
        val narration = Item("a3", 3, role = "assistant", kind = "text", text = "Working…", narration = true)
        assertFalse(isTerminalBlockingError(narration))
    }

    @Test fun backgroundActivityFoldVisibilityMapsToLegacyFallback() {
        // hidden folds by default; pinned expands; an absent leaf falls back to the canonical boolean (default folded).
        assertTrue(BackgroundActivityFold.folds(UIPlacementVisibility.Hidden, legacyFolded = false))
        assertFalse(BackgroundActivityFold.folds(UIPlacementVisibility.Pinned, legacyFolded = true))
        assertTrue(BackgroundActivityFold.folds(null, legacyFolded = true))
        assertFalse(BackgroundActivityFold.folds(null, legacyFolded = false))
        assertTrue(BackgroundActivityFold.folds(UIPlacementVisibility.Unknown("future"), legacyFolded = true))
        assertFalse(BackgroundActivityFold.folds(UIPlacementVisibility.Unknown("future"), legacyFolded = false))
        // "more" is not a legal background-activity state (the bridge rejects it): treat it like the legacy default.
        assertTrue(BackgroundActivityFold.folds(UIPlacementVisibility.More, legacyFolded = true))
        assertFalse(BackgroundActivityFold.folds(UIPlacementVisibility.More, legacyFolded = false))
        assertEquals("core/message.background-activity", BackgroundActivityFold.PLACEMENT_ID)
        assertEquals("core/message.process-blocks", BackgroundActivityFold.REGION_ID)
    }
}
