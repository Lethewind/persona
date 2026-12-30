package persona.core.hub

import org.junit.Assert.assertEquals
import org.junit.Test
import persona.core.contracts.api.ItemsQuery

/** #35466: the fold flags land on exactly the reads the spec allows, in the asserted parameter order. */
class ItemsQueryParametersTest {
    private fun params(query: ItemsQuery): List<Pair<String, String>> =
        HubChatTransport.itemsQueryParameters(query)

    @Test fun latestPageCarriesFoldBackgroundAndTheDefaultWorkFold() {
        assertEquals(
            listOf("lazy_images" to "1", "turns" to "2", "fold_work" to "1", "fold_background" to "1"),
            params(ItemsQuery(foldBackground = true)),
        )
    }

    @Test fun beforeSeqForwardPagingCarriesFoldBackgroundAfterTheCursor() {
        assertEquals(
            listOf(
                "lazy_images" to "1", "turns" to "2", "fold_work" to "1",
                "fold_background" to "1", "before_seq" to "120",
            ),
            params(ItemsQuery(beforeSeq = 120, foldBackground = true)),
        )
    }

    @Test fun plainLatestOmitsFoldBackground() {
        assertEquals(
            listOf("lazy_images" to "1", "turns" to "2", "fold_work" to "1"),
            params(ItemsQuery()),
        )
    }

    @Test fun afterSeqIncrementalNeverCarriesFoldBackground() {
        // The invariant rejects the combination; an incremental read is built without the flag.
        assertEquals(
            listOf("lazy_images" to "1", "after_seq" to "42"),
            params(ItemsQuery(afterSeq = 42)),
        )
    }

    @Test fun rangeExpansionCarriesFoldWorkButNeverFoldBackground() {
        assertEquals(
            listOf(
                "lazy_images" to "1", "from_seq" to "10", "through_seq" to "30", "fold_work" to "1",
            ),
            params(ItemsQuery(fromSeq = 10, throughSeq = 30, foldWork = true)),
        )
    }

    @Test fun ordinaryRangeReadCarriesNeitherFoldFlag() {
        assertEquals(
            listOf("lazy_images" to "1", "from_seq" to "10", "through_seq" to "30"),
            params(ItemsQuery(fromSeq = 10, throughSeq = 30)),
        )
    }

    @Test fun foldBackgroundCannotBeCombinedWithIncrementalOrRange() {
        try {
            ItemsQuery(afterSeq = 1, foldBackground = true)
            throw AssertionError("expected require failure")
        } catch (_: IllegalArgumentException) {
        }
        try {
            ItemsQuery(fromSeq = 1, throughSeq = 2, foldBackground = true)
            throw AssertionError("expected require failure")
        } catch (_: IllegalArgumentException) {
        }
    }

    @Test fun foldWorkRequiresARange() {
        try {
            ItemsQuery(foldWork = true)
            throw AssertionError("expected require failure")
        } catch (_: IllegalArgumentException) {
        }
    }

    @Test fun timelineFoldClassesCarriesTimelineMetaAndOmitsLegacyFoldBackground() {
        assertEquals(
            listOf(
                "lazy_images" to "1", "turns" to "2", "fold_work" to "1",
                "timeline_meta" to "1", "fold_classes" to "patrol_followup,supervision",
            ),
            params(
                ItemsQuery(
                    timelineMeta = true,
                    // Unsorted set input must serialize deterministically in sorted wire order.
                    foldClasses = linkedSetOf(
                        persona.core.contracts.generated.TimelineEntryClass.Supervision,
                        persona.core.contracts.generated.TimelineEntryClass.PatrolFollowup,
                    ),
                ),
            ),
        )
        assertEquals(
            listOf(
                "lazy_images" to "1", "turns" to "2", "fold_work" to "1",
                "timeline_meta" to "1", "fold_classes" to "patrol_followup",
                "before_seq" to "88",
            ),
            params(
                ItemsQuery(
                    beforeSeq = 88,
                    timelineMeta = true,
                    foldClasses = setOf(persona.core.contracts.generated.TimelineEntryClass.PatrolFollowup),
                ),
            ),
        )
    }

    @Test fun adoptedTimelineWithAllClassesOutsideOmitsBothFoldClassesAndFoldBackground() {
        assertEquals(
            listOf("lazy_images" to "1", "turns" to "2", "fold_work" to "1", "timeline_meta" to "1"),
            params(ItemsQuery(timelineMeta = true, foldClasses = emptySet())),
        )
    }

    @Test fun timelineFoldClassesCannotCombineWithLegacyIncrementalOrRangeReads() {
        val patrol = setOf(persona.core.contracts.generated.TimelineEntryClass.PatrolFollowup)
        try {
            ItemsQuery(foldBackground = true, timelineMeta = true, foldClasses = patrol)
            throw AssertionError("expected require failure")
        } catch (_: IllegalArgumentException) {
        }
        try {
            ItemsQuery(afterSeq = 10, timelineMeta = true, foldClasses = patrol)
            throw AssertionError("expected require failure")
        } catch (_: IllegalArgumentException) {
        }
        try {
            ItemsQuery(fromSeq = 1, throughSeq = 5, timelineMeta = true, foldClasses = patrol)
            throw AssertionError("expected require failure")
        } catch (_: IllegalArgumentException) {
        }
    }

    @Test fun includeBeforeClearEmitsParameterBeforeCursorAndPreservesFoldOptions() {
        assertEquals(
            listOf(
                "lazy_images" to "1", "turns" to "2", "fold_work" to "1",
                "include_before_clear" to "1", "before_seq" to "42",
            ),
            params(ItemsQuery(beforeSeq = 42, includeBeforeClear = true)),
        )
        assertEquals(
            listOf(
                "lazy_images" to "1", "turns" to "2", "fold_work" to "1",
                "timeline_meta" to "1", "fold_classes" to "patrol_followup",
                "include_before_clear" to "1", "before_seq" to "20",
            ),
            params(
                ItemsQuery(
                    beforeSeq = 20,
                    timelineMeta = true,
                    foldClasses = setOf(persona.core.contracts.generated.TimelineEntryClass.PatrolFollowup),
                    includeBeforeClear = true,
                ),
            ),
        )
    }

    @Test fun includeBeforeClearRequiresBeforeSeqAndRejectsLatestIncrementalOrRange() {
        try {
            ItemsQuery(includeBeforeClear = true)
            throw AssertionError("expected require failure")
        } catch (_: IllegalArgumentException) {
        }
        try {
            ItemsQuery(afterSeq = 10, includeBeforeClear = true)
            throw AssertionError("expected require failure")
        } catch (_: IllegalArgumentException) {
        }
        try {
            ItemsQuery(fromSeq = 1, throughSeq = 5, includeBeforeClear = true)
            throw AssertionError("expected require failure")
        } catch (_: IllegalArgumentException) {
        }
    }
}
