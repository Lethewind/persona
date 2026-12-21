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
}
