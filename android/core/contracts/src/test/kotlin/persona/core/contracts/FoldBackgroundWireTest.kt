package persona.core.contracts

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/** #35466: `fold.scope/rounds/categories` decode additively and stay backward compatible with old hubs. */
class FoldBackgroundWireTest {
    @Test fun decodesBackgroundScopeRoundsAndCategories() {
        val fold = JsonCodec.decodeFromString<Fold>(
            """
            {
              "through_seq": 42,
              "scope": "background",
              "rounds": 5,
              "categories": [
                {"kind": "supervision", "count": 2},
                {"kind": "settled_approval", "count": 1},
                {"kind": "some_future_category", "count": 2}
              ]
            }
            """.trimIndent(),
        )
        assertEquals("background", fold.scope)
        assertEquals(5, fold.rounds)
        assertEquals(3, fold.categories.size)
        assertEquals("supervision", fold.categories[0].kind)
        assertEquals(2, fold.categories[0].count)
        // Unknown forward-compatible kinds are retained as data (the domain normalizes the label).
        assertEquals("some_future_category", fold.categories[2].kind)
        assertEquals(2, fold.categories[2].count)
    }

    @Test fun missingNewFieldsDefaultToOriginalWorkSemantics() {
        val fold = JsonCodec.decodeFromString<Fold>(
            """{"through_seq": 7, "items": 3}""",
        )
        assertEquals(null, fold.scope)
        assertEquals(0, fold.rounds)
        assertTrue(fold.categories.isEmpty())
        assertEquals(7, fold.throughSeq)
        assertEquals(3, fold.items)
    }

    @Test fun malformedOptionalCategoryEntryDoesNotFailDecoding() {
        // A category count with a missing/non-numeric count is tolerated by the lenient wire normalizer.
        val fold = JsonCodec.decodeFromString<Fold>(
            """{"scope":"background","categories":[{"kind":"patrol"}]}""",
        )
        assertEquals("background", fold.scope)
        assertEquals(1, fold.categories.size)
        assertEquals("patrol", fold.categories[0].kind)
        assertEquals(0, fold.categories[0].count)
    }

    @Test fun itemCarriesBackgroundFoldThroughTheWire() {
        val item = JsonCodec.decodeFromString<Item>(
            """
            {
              "id": "fold-1#0", "seq": 10, "role": "assistant", "kind": "fold",
              "fold": {"through_seq": 30, "scope": "background", "rounds": 2,
                       "categories": [{"kind": "patrol", "count": 2}]}
            }
            """.trimIndent(),
        )
        assertEquals("fold", item.kind)
        assertEquals("background", item.fold?.scope)
        assertEquals(2, item.fold?.rounds)
        assertEquals("patrol", item.fold?.categories?.single()?.kind)
    }
}
