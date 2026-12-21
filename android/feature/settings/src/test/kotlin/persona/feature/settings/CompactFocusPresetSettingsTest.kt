package persona.feature.settings

import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.*
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.CompactFocusPresetId
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEdit
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementEditor
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementManagerID
import persona.core.contracts.generated.UIPlacementOwnerKind
import persona.core.contracts.generated.UIPlacementOwnerRef
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementPreset
import persona.core.contracts.generated.UIPlacementProtectedUndo
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class CompactFocusPresetSettingsTest {
    @get:Rule val rule = createComposeRule()

    private val owner = UIPlacementOwnerRef(UIPlacementOwnerKind.HubPublic, "hub", UIPlacementManagerID("owner"))
    private val global = UIPlacementScope("global")
    private val headerRegion = UIPlacementRegionID("core/conversation.header")
    private val processRegion = UIPlacementRegionID("core/message.process-blocks")
    private val filesId = UIPlacementID("core/conversation.files")
    private val newChatId = UIPlacementID("core/conversation.new-chat")
    private val bgId = UIPlacementID("core/message.background-activity")

    private fun entry(id: UIPlacementID, visibility: UIPlacementVisibility) = UIPlacementEntry(
        id = id,
        visibility = visibility,
        binding = UIPlacementBinding(hosts = listOf("android")),
    )

    private val preset = UIPlacementPreset(
        id = CompactFocusPresetId,
        overrides = listOf(
            UIPlacementBucket(
                scope = global, regionId = headerRegion, limit = 2,
                entries = listOf(entry(filesId, UIPlacementVisibility.More), entry(newChatId, UIPlacementVisibility.More)),
            ),
            UIPlacementBucket(
                scope = global, regionId = processRegion,
                entries = listOf(entry(bgId, UIPlacementVisibility.Hidden)),
            ),
        ),
    )

    private fun snapshot(
        withPreset: Boolean,
        withPresetUndo: Boolean = false,
        bgVisibility: UIPlacementVisibility = UIPlacementVisibility.Pinned,
    ): UIPlacementSnapshot {
        val baseline = listOf(
            UIPlacementBucket(
                global, headerRegion, limit = 4,
                entries = listOf(entry(filesId, UIPlacementVisibility.Pinned), entry(newChatId, UIPlacementVisibility.Pinned)),
            ),
            UIPlacementBucket(
                global, processRegion, entries = listOf(entry(bgId, bgVisibility)),
            ),
        )
        return UIPlacementSnapshot(
            layout = UIPlacementLayout(owner, UIPlacementRevision("rev-1"), baseline = baseline),
            recommendation = UIPlacementRecommendation(
                digest = "digest-1",
                baseline = baseline,
                presets = if (withPreset) listOf(preset) else null,
            ),
            protectedUndo = if (withPresetUndo) {
                UIPlacementProtectedUndo(
                    revision = UIPlacementRevision("rev-1"),
                    presetId = CompactFocusPresetId,
                    scopes = listOf(global),
                )
            } else null,
        )
    }

    private fun editorFor(
        snapshot: UIPlacementSnapshot,
        patches: MutableList<UIPlacementPatch>,
        access: UIPlacementAccess = UIPlacementAccess.Ready,
    ): UIPlacementEditor =
        object : UIPlacementEditor {
            override val state = MutableStateFlow(UIPlacementEditorState(snapshot, access))
            override fun refresh() = Unit
            override suspend fun edit(preview: UIPlacementSnapshot, change: UIPlacementEdit): UIPlacementEditResult {
                patches += change.patch(preview)
                return UIPlacementEditResult.Saved
            }
        }

    private fun render(editor: UIPlacementEditor) {
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                InterfaceLayoutSettingsPage(editor, "Assistant", null, emptyList(), {}, {})
            }
        }
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun oldHubWithoutPresetsHidesTheCompactFocusEntry() {
        val patches = mutableListOf<UIPlacementPatch>()
        render(editorFor(snapshot(withPreset = false), patches))
        rule.onNodeWithText("Compact Focus").assertDoesNotExist()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun readOnlyHubHidesTheCompactFocusTriggerEvenWhenPresetAdvertised() {
        val patches = mutableListOf<UIPlacementPatch>()
        render(editorFor(snapshot(withPreset = true), patches, UIPlacementAccess.ReadOnly))
        rule.onNodeWithText("Compact Focus").assertDoesNotExist()
        assertEquals(0, patches.size)
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun presetEntryOpensConfirmationAndAppliesOnePresetTaggedBatch() {
        val patches = mutableListOf<UIPlacementPatch>()
        render(editorFor(snapshot(withPreset = true), patches))

        rule.onNodeWithText("Compact Focus").performClick()
        rule.onNodeWithText("Apply Compact Focus?").assertExists()
        rule.onNodeWithText("Apply").performClick()
        rule.waitForIdle()

        val patch = patches.single()
        assertEquals(CompactFocusPresetId, patch.presetId)
        assertEquals(UIPlacementRevision("rev-1"), patch.revision)
        // One region limit plus three visibility leaves; all entries are already adopted here.
        assertEquals(4, patch.operations.size)
        assertNull(patch.operations.singleOrNull { it.op == "undo_grouped_adoption" })
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun presetProtectedUndoUsesDistinctPresetCopyAndStillUsesGroupedUndo() {
        val patches = mutableListOf<UIPlacementPatch>()
        val editor = editorFor(snapshot(withPreset = true, withPresetUndo = true), patches)
        render(editor)

        rule.onNodeWithText("Undo Compact Focus").assertExists()
        rule.onNodeWithText("Undo Compact Focus").performClick()
        rule.waitForIdle()

        val patch = patches.single()
        assertNull(patch.presetId)
        assertEquals("undo_grouped_adoption", patch.operations.single().op)
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun confirmationDisclosesSameSizeAndroidScopeAndGlobalReachWhenGlobalChange() {
        val patches = mutableListOf<UIPlacementPatch>()
        render(editorFor(snapshot(withPreset = true), patches))

        rule.onNodeWithText("Compact Focus").performClick()
        rule.onNodeWithText("Apply Compact Focus?").assertExists()

        // The copy must not claim the change is local to this device; it reaches every Android device of the same
        // layout size on the Hub.
        rule.onNodeWithText("every Android device using this layout size", substring = true).assertExists()
        // The background-activity leaf differs (pinned -> hidden), so the global cross-client disclosure is shown.
        rule.onNodeWithText("Background Activity is a global switch", substring = true).assertExists()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun confirmationKeepsSameSizeScopeButOmitsGlobalDisclosureWhenNoGlobalChange() {
        val patches = mutableListOf<UIPlacementPatch>()
        // The global switch already matches (hidden + adopted); only header leaves differ, so globalChangeCount == 0.
        render(editorFor(snapshot(withPreset = true, bgVisibility = UIPlacementVisibility.Hidden), patches))

        rule.onNodeWithText("Compact Focus").performClick()
        rule.onNodeWithText("Apply Compact Focus?").assertExists()

        rule.onNodeWithText("every Android device using this layout size", substring = true).assertExists()
        rule.onNodeWithText("Background Activity is a global switch", substring = true).assertDoesNotExist()
    }
}
