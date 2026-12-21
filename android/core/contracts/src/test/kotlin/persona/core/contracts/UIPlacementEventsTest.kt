package persona.core.contracts

import java.io.File
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.generated.UIPlacementInvalidation
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementSetEntryVariant
import persona.core.contracts.generated.UIPlacementSetSlot
import persona.core.contracts.generated.UIPlacementUndoGroupedAdoption

class UIPlacementEventsTest {
    private fun entryPresentationCases(): List<JsonObject> {
        val fixture = File(System.getProperty("persona.repo.root"), "spec/fixtures/ui-placements/entry-presentation.json")
        return JsonCodec.parseToJsonElement(fixture.readText()).jsonObject.getValue("cases").jsonArray
            .map { it.jsonObject }
    }

    private fun entryPresentationCase(name: String): JsonObject =
        entryPresentationCases().single { it.getValue("name").jsonPrimitive.content == name }

    @Test fun roundTripsEntryChoicesAndTypedOperations() {
        val input = entryPresentationCase("entry_presentation").getValue("input").jsonObject
        val recommendation = JsonCodec.decodeFromJsonElement(UIPlacementRecommendation.serializer(), input.getValue("recommendation"))
        val patch = JsonCodec.decodeFromJsonElement(UIPlacementPatch.serializer(), input.getValue("patch"))
        val choice = requireNotNull(recommendation.entryChoices).first()
        assertEquals(choice.slots?.first(), patch.operations.filterIsInstance<UIPlacementSetSlot>().single().slot)
        assertEquals(choice.variants?.last(), patch.operations.filterIsInstance<UIPlacementSetEntryVariant>().single().variant)
        assertEquals(input["recommendation"], JsonCodec.encodeToJsonElement(UIPlacementRecommendation.serializer(), recommendation))
        assertEquals(input["patch"], JsonCodec.encodeToJsonElement(UIPlacementPatch.serializer(), patch))
    }

    @Test fun roundTripsProtectedUndoOperation() {
        val input = entryPresentationCase("protected_undo_operation").getValue("input").jsonObject
        val patch = JsonCodec.decodeFromJsonElement(UIPlacementPatch.serializer(), input.getValue("patch"))
        val undo = patch.operations.single() as UIPlacementUndoGroupedAdoption
        assertEquals("undo_grouped_adoption", undo.op)
        assertEquals(patch.revision, undo.revision)
        assertEquals(input["patch"], JsonCodec.encodeToJsonElement(UIPlacementPatch.serializer(), patch))
    }

    @Test fun decodesSharedInvalidationAndAuthenticatedHelloOwner() {
        val cases = File(System.getProperty("persona.repo.root"), "spec/fixtures/ui-placements/wire.json").readText()
        val case = JsonCodec.parseToJsonElement(cases).jsonObject.getValue("cases").jsonArray.single().jsonObject
        val payload = case.getValue("expected").jsonObject.getValue("invalidation").jsonObject
        val frame = JsonObject(payload + ("type" to JsonPrimitive("ui_placements_changed")))
        val event = ServerEvent.decode(frame) as UIPlacementsChangedEvent
        assertEquals(JsonCodec.decodeFromJsonElement(UIPlacementInvalidation.serializer(), payload), event.invalidation)
        assertEquals(frame, JsonCodec.encodeToJsonElement(ServerEventSerializer, event))

        val owner = payload.getValue("owner")
        val hello = ServerEvent.decode("""{"type":"hello","features":["ui_placements_v1"],"ui_placements_owner":$owner}""") as Hello
        assertEquals(listOf(UIPlacementsFeature), hello.features)
        assertEquals(event.invalidation.owner, hello.uiPlacementsOwner)
        assertNull((ServerEvent.decode("""{"type":"hello"}""") as Hello).uiPlacementsOwner)
        // A malformed optional placement identity must leave the ordinary hello usable.
        assertNull((ServerEvent.decode("""{"type":"hello","ui_placements_owner":"bad"}""") as Hello).uiPlacementsOwner)
    }
}
