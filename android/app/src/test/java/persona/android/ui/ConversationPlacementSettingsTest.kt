package persona.android.ui

import persona.feature.settings.*

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assert
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertIsSelected
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.nio.file.Files
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.RuleChain
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEdit
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementEditor
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementGroupedUndoEdit
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.UIPlacementVisibilityEdit
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.SavedPrompt
import persona.core.contracts.generated.UIPlacementAdoptRecommendation
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementClearOverride
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementEntryChoices
import persona.core.contracts.generated.UIPlacementEntryVariantID
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementMoveBefore
import persona.core.contracts.generated.UIPlacementProtectedUndo
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementSetEntryVariant
import persona.core.contracts.generated.UIPlacementSetVisibility
import persona.core.contracts.generated.UIPlacementTarget
import persona.core.contracts.generated.UIPlacementUndoGroupedAdoption
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalWindowLayout
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.WindowLayout
import persona.core.moduleapi.SecondaryAction
import persona.core.moduleapi.SecondaryPlacementRegion
import persona.feature.chat.ConversationHeaderAction as Action
import persona.feature.chat.ComposerTool
import persona.feature.chat.LocalSavedPromptPlacements
import persona.feature.chat.LocalSavedPrompts
import persona.feature.chat.MessageFooterAction
import persona.feature.chat.MessageProcessBlock
import persona.feature.chat.SavedPromptPlacement
import persona.feature.chat.SavedPromptPlacementSource
import persona.feature.chat.savedPromptDraftOwner

@RunWith(AndroidJUnit4::class)
@Config(application = android.app.Application::class, sdk = [35], qualifiers = "en-w400dp-h1000dp-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class ConversationPlacementSettingsTest {
    private val rule = createComposeRule()
    @get:Rule val host = RuleChain.outerRule(ComponentActivityHostRule()).around(rule)
    private val editor = Editor()
    private val regular = mutableStateOf(false)
    private val appStyle = mutableStateOf(AppStyle.Glass)
    private val dark = mutableStateOf(false)
    private val phone = UIPlacementScope("android:compact")
    private val tablet = UIPlacementScope("android:regular")
    private val global = UIPlacementScope("global")
    private val region = UIPlacementRegionID("core/conversation.header")
    private val promptRegion = UIPlacementRegionID("core/composer.saved-prompts")
    private val baseline = listOf(UIPlacementBucket(UIPlacementScope("global"), region, entries = Action.entries.map {
        UIPlacementEntry(it.id, UIPlacementBinding(hosts = listOf("android")), it.defaultVisibility)
    }))
    private val recommendation = UIPlacementRecommendation("recommendation", baseline)
    private val work = AssistantManagerChoice.Choice("hub", "work")
    private val home = AssistantManagerChoice.Choice("hub", "home", generation = 1)
    private val review = SavedPrompt("review", "Review changes", "Review the latest changes.")
    private val summary = SavedPrompt("summary", "Summarize", "Summarize this conversation.")

    @Test fun multipleActionsUseTheVisibleWindowScopeAndRestoreOnlyTheSelectedLeaf() {
        showPublic(snapshot("old", accepted = false))
        open("Search")
        choice("Show in More").assertIsSelected()
        choice("Restore default").assertIsNotEnabled()
        choice("Pin to top bar").performClick()
        rule.onNodeWithText("Saving layout…").assertExists()
        row("Search", "Show in More").assertIsNotEnabled()
        rule.runOnIdle {
            val (preview, change) = editor.visibilityEdits.single()
            assertEquals("old", preview.layout.revision.raw)
            assertEquals(Action.Find.id, change.target.id)
            assertEquals(phone, change.target.scope)
            assertEquals(UIPlacementVisibility.Pinned, change.visibility)
            assertTrue(change.adoptBinding)
            editor.complete(snapshot("pinned", Triple(phone, Action.Find, UIPlacementVisibility.Pinned)))
        }
        row("Search", "Pin to top bar").assertIsEnabled()
        select("Files", "Hide")
        rule.runOnIdle {
            val change = editor.visibilityEdits.last().second
            assertEquals(Action.Files.id, change.target.id)
            assertEquals(phone, change.target.scope)
            assertEquals(UIPlacementVisibility.Hidden, change.visibility)
            editor.complete(snapshot("hidden", Triple(phone, Action.Find, UIPlacementVisibility.Pinned),
                Triple(phone, Action.Files, UIPlacementVisibility.Hidden)))
        }
        row("Files", "Hide").assertIsEnabled()

        rule.runOnIdle { regular.value = true }
        rule.onNodeWithText("Editing the large-screen layout.", substring = true).assertExists()
        row("Files", "Show in More").assertIsEnabled()
        select("Files", "Pin to top bar")
        rule.runOnIdle {
            assertEquals(tablet, editor.visibilityEdits.last().second.target.scope)
            editor.complete(snapshot("both", Triple(phone, Action.Files, UIPlacementVisibility.Hidden),
                Triple(tablet, Action.Files, UIPlacementVisibility.Pinned)))
        }
        select("Files", "Restore default")
        rule.runOnIdle {
            val change = editor.visibilityEdits.last().second
            assertEquals(tablet, change.target.scope)
            assertEquals(Action.Files.id, change.target.id)
            assertNull(change.visibility)
            editor.complete(snapshot("restored", Triple(phone, Action.Files, UIPlacementVisibility.Hidden)))
            regular.value = false
        }
        row("Files", "Hide").assertIsEnabled()
    }

    @Test fun legacyAndOfflineAreReadOnlyAndConflictShowsTheReconciledChoice() {
        showPublic(null, UIPlacementAccess.Unsupported)
        rule.onNodeWithText("Update the hub to edit this layout.").assertExists()
        row("Search", "Show in More").assertIsNotEnabled()
        row("New chat", "Pin to top bar").assertIsNotEnabled()

        rule.runOnIdle { editor.state.value = UIPlacementEditorState(snapshot("ready"), UIPlacementAccess.Ready) }
        select("Search", "Pin to top bar")
        rule.runOnIdle {
            editor.complete(snapshot("conflict", Triple(phone, Action.Find, UIPlacementVisibility.Hidden)), UIPlacementEditResult.Conflict)
        }
        rule.onNodeWithText("The layout has changed. Review the current choice and try again.").assertExists()
        row("Search", "Hide").assertIsEnabled()

        rule.runOnIdle { editor.state.value = editor.state.value.copy(access = UIPlacementAccess.Unavailable) }
        rule.onNodeWithText("Layout editing is temporarily unavailable.", substring = true).assertExists()
        row("Search", "Hide").assertIsNotEnabled()
        rule.onNodeWithText("Try again").performClick()
        rule.runOnIdle {
            assertEquals(1, editor.refreshes)
            assertEquals(1, editor.visibilityEdits.size)
        }
    }

    @Test fun protectedUndoRowSendsTheRevisionBoundUndoAndHidesAfterRestore() {
        val adopted = snapshot("adopted", Triple(phone, Action.Find, UIPlacementVisibility.Pinned))
            .copy(protectedUndo = UIPlacementProtectedUndo(revision = UIPlacementRevision("adopted"), scopes = listOf(phone)))
        editor.state.value = UIPlacementEditorState(adopted, UIPlacementAccess.Ready)
        show { ProtectedUndoPlacementItem(editor) }
        rule.onNodeWithText("Undo last layout change").assertIsEnabled()
        rule.onNodeWithText("Undo last layout change").performClick()
        rule.runOnIdle {
            val (preview, change) = editor.edits.single()
            assertEquals("adopted", preview.layout.revision.raw)
            assertTrue(change is UIPlacementGroupedUndoEdit)
            assertEquals(UIPlacementRevision("adopted"), (change as UIPlacementGroupedUndoEdit).revision)
            val operation = change.patch(preview).operations.single() as UIPlacementUndoGroupedAdoption
            assertEquals(UIPlacementRevision("adopted"), operation.revision)
            editor.complete(snapshot("restored", Triple(phone, Action.Find, UIPlacementVisibility.More)))
        }
        rule.runOnIdle {}
        rule.onNodeWithText("Undo last layout change").assertDoesNotExist()
    }

    @Test fun protectedUndoConflictKeepsTheRereadStateAndShowsTheReconciledMessage() {
        val adopted = snapshot("adopted", Triple(phone, Action.Find, UIPlacementVisibility.Pinned))
            .copy(protectedUndo = UIPlacementProtectedUndo(UIPlacementRevision("adopted")))
        editor.state.value = UIPlacementEditorState(adopted, UIPlacementAccess.Ready)
        show { ProtectedUndoPlacementItem(editor) }
        rule.onNodeWithText("Undo last layout change").performClick()
        rule.runOnIdle {
            assertEquals(1, editor.edits.size)
            // The reader has already reread the newer owner state; its marker is gone.
            editor.complete(snapshot("concurrent", Triple(phone, Action.Find, UIPlacementVisibility.Hidden)),
                UIPlacementEditResult.Conflict)
        }
        rule.onNodeWithText("The layout has changed. Review the current choice and try again.").assertExists()
        rule.onNodeWithText("Undo last layout change").assertDoesNotExist()
    }

    @Test fun protectedUndoRowIsAbsentOnOldHubsWithoutAMarker() {
        editor.state.value = UIPlacementEditorState(snapshot("legacy"), UIPlacementAccess.Ready)
        show { ProtectedUndoPlacementItem(editor) }
        rule.onNodeWithText("Undo last layout change").assertDoesNotExist()
        assertTrue(editor.edits.isEmpty())
    }

    @Test fun privateEditorWritesTheVisibleAssistantsPromptAndDismissesTheOldSelectionOnSwitch() {
        val assistant = mutableStateOf(work)
        val prompts = mutableStateOf(listOf(review, summary))
        editor.state.value = privateState(work, prompts.value, UIPlacementVisibility.More, adopt = false)
        show {
            val source = SavedPromptPlacementSource(assistant.value, editor) { prompts.value }
            CompositionLocalProvider(LocalSavedPromptPlacements provides source, LocalSavedPrompts provides prompts.value) {
                SavedPromptPlacementSettings(if (assistant.value == work) "Work" else "Home")
            }
        }
        rule.onNodeWithText("Private layout for Work.", substring = true).assertExists()
        select(review.name, "Above draft")
        rule.runOnIdle {
            val (preview, edit) = editor.visibilityEdits.single()
            assertEquals(savedPromptDraftOwner(work.hubId, work.shown), preview.layout.owner)
            assertEquals(promptRegion, edit.target.regionId)
            assertEquals(phone, edit.target.scope)
            assertEquals(SavedPromptPlacement.id(review.id), edit.target.id)
            assertEquals(UIPlacementVisibility.Pinned, edit.visibility)
            assertTrue(edit.adoptBinding)
            editor.complete(privateState(work, prompts.value, UIPlacementVisibility.Pinned).snapshot!!)
        }
        row(review.name, "Above draft").assertIsEnabled()
        open(review.name)
        rule.runOnIdle {
            assistant.value = home
            prompts.value = listOf(summary)
            // Keep the previous assistant's read in the editor until the new request resolves.
        }
        rule.onNodeWithText("Private layout for Home.", substring = true).assertExists()
        rule.onNodeWithText(review.name).assertDoesNotExist()
        row(summary.name, "In / menu").assertIsNotEnabled()
        rule.onNodeWithText("Loading layout…").assertExists()
        rule.runOnIdle { editor.state.value = privateState(home, prompts.value, UIPlacementVisibility.More) }
        row(summary.name, "In / menu").assertIsEnabled()
    }

    @Test fun selectionAndImageExportAreSeparateMessageChoices() {
        val original = chatSnapshot(accepted = true)
        showChatSections(UIPlacementEditorState(original, UIPlacementAccess.Ready))
        open("Message actions")
        for ((title, entry) in listOf(
            "Select messages" to SecondaryAction.SelectMessages,
            "Export selected messages as images" to SecondaryAction.ExportImage,
        )) {
            row(title, "Hide").performScrollTo().assertIsEnabled()
            select(title, "Show in toolbar")
            rule.runOnIdle {
                val (preview, edit) = editor.edits.last()
                val set = edit.patch(preview).operations.single() as UIPlacementSetVisibility
                assertEquals(UIPlacementTarget(phone, MessageFooterAction.region.id, entry.id), set.target)
                assertEquals(UIPlacementVisibility.Pinned, set.visibility)
                editor.complete(original)
            }
        }
    }

    @Test fun composerAndMessageSectionsUseTheExistingEditorAndResetOnlyTheOpenSection() {
        showChatSections(UIPlacementEditorState(chatSnapshot(), UIPlacementAccess.Ready))
        rule.onNodeWithText("Copy").assertDoesNotExist()
        rule.onNodeWithText("Attach from this device").assertDoesNotExist()
        open("Message actions")
        row("Copy", "Show in toolbar").assertIsEnabled()
        open("Message actions")
        open("Composer tools")
        select("Attach from this device", "Show in toolbar")
        rule.runOnIdle {
            val (preview, edit) = editor.edits.single()
            val patch = edit.patch(preview)
            val adoption = patch.operations.first() as UIPlacementAdoptRecommendation
            val visibility = patch.operations.last() as UIPlacementSetVisibility
            assertEquals(listOf(visibility.target), adoption.confirmed.map { it.target })
            assertEquals(phone, visibility.target.scope)
            assertEquals(ComposerTool.region.id, visibility.target.regionId)
            assertEquals(ComposerTool.LocalAttachment.id, visibility.target.id)
            editor.complete(chatSnapshot(accepted = true, pinnedLocal = true))
        }
        row("Attach from this device", "Show in toolbar").assertIsEnabled()
        select("Attach from this device", "Move up")
        rule.runOnIdle {
            val (preview, edit) = editor.edits.last()
            val move = edit.patch(preview).operations.last() as UIPlacementMoveBefore
            assertEquals(ComposerTool.LocalAttachment.id, move.target.id)
            assertEquals(ComposerTool.Attachments.id, move.beforeId)
            editor.complete(chatSnapshot(accepted = true, pinnedLocal = true,
                composerOrder = listOf(ComposerTool.LocalAttachment.id, ComposerTool.Attachments.id)))
        }
        open("Restore defaults for this section")
        rule.runOnIdle {
            val (preview, edit) = editor.edits.last()
            val clears = edit.patch(preview).operations.map { it as UIPlacementClearOverride }
            assertEquals(3, clears.size)
            assertTrue(clears.all { it.target.scope == phone && it.target.regionId == ComposerTool.region.id })
            editor.complete(chatSnapshot(accepted = true))
        }
        row("Attach from this device", "Show in More").assertIsEnabled()
        open("Composer tools")
        open("Message actions")
        row("Quote", "Hide").assertIsEnabled()

        rule.runOnIdle { regular.value = true }
        open("Message actions")
        select("Copy", "Show in More")
        rule.runOnIdle {
            val (preview, edit) = editor.edits.last()
            val set = edit.patch(preview).operations.last() as UIPlacementSetVisibility
            assertEquals(tablet, set.target.scope)
            assertEquals(MessageFooterAction.Copy.id, set.target.id)
            editor.complete(chatSnapshot(accepted = true))
        }
    }

    @Test fun backgroundActivityOffersOnlyCollapsedAndExpandedAndSavesPinnedTarget() {
        val initial = processBlocksSnapshot()
        editor.state.value = UIPlacementEditorState(initial, UIPlacementAccess.Ready)
        show { MessageProcessBlockPlacementSettings(editor) }
        open("Message process blocks")
        row("Background activity", "Collapsed").assertIsEnabled()

        open("Background activity")
        // The two-state fold switch never offers the generic More/Hide vocabulary.
        choice("Collapsed").assertExists()
        choice("Expanded").assertExists()
        choice("Show in More").assertDoesNotExist()
        choice("Hide").assertDoesNotExist()
        choice("Expanded").performClick()
        rule.runOnIdle {
            val (preview, change) = editor.visibilityEdits.single()
            // The fold toggle is one global decision: the write target must be global, never android:compact.
            assertEquals(UIPlacementTarget(global, MessageProcessBlock.region.id, MessageProcessBlock.BackgroundActivity.id),
                change.target)
            assertEquals(UIPlacementVisibility.Pinned, change.visibility)
            assertTrue(change.adoptBinding)
            editor.complete(processBlocksSnapshot(accepted = true, pinned = true))
        }
        row("Background activity", "Expanded").assertIsEnabled()

        // Switching back to Collapsed writes Hidden to the same target.
        select("Background activity", "Collapsed")
        rule.runOnIdle {
            val change = editor.visibilityEdits.last().second
            assertEquals(UIPlacementVisibility.Hidden, change.visibility)
            assertEquals(MessageProcessBlock.BackgroundActivity.id, change.target.id)
            editor.complete(processBlocksSnapshot(accepted = true))
        }
        row("Background activity", "Collapsed").assertIsEnabled()
    }

    @Test fun backgroundActivitySectionCapturesEveryStyleAndAppearance() {
        editor.state.value = UIPlacementEditorState(processBlocksSnapshot(accepted = true), UIPlacementAccess.Ready)
        show {
            // The collapsible section emits its disclosure row and content column as siblings; the real JListPage
            // item hosts them vertically, so the capture wraps them in a column the same way showChatSections does.
            Column(Modifier.verticalScroll(rememberScrollState())) {
                MessageProcessBlockPlacementSettings(editor)
            }
        }
        open("Message process blocks")
        capture("background-activity") { row("Background activity", "Collapsed").assertIsEnabled() }
    }

    @Test fun backgroundActivityRowIsReadOnlyWhenTheHubOmitsTheLeaf() {
        // An older Hub's catalog has no core/message.process-blocks bucket for Android: the governed row cannot
        // target a write, so it is disabled and the section explains the hub update (the fold itself falls back to
        // the legacy boolean in ChatPageState).
        val oldHub = processBlocksSnapshot(advertised = false)
        editor.state.value = UIPlacementEditorState(oldHub, UIPlacementAccess.Ready)
        show { MessageProcessBlockPlacementSettings(editor) }
        open("Message process blocks")
        row("Background activity", "Collapsed").assertIsNotEnabled()
        rule.onNodeWithText("Update the hub to edit this layout.").assertExists()
        assertTrue(editor.edits.isEmpty())
    }

    @Test fun backgroundActivityResetClearsTheGlobalOverrideNotAWindowScope() {
        // A pinned global choice (the fixed write path) must be resettable through a global clear_override.
        editor.state.value = UIPlacementEditorState(processBlocksSnapshot(accepted = true, pinned = true), UIPlacementAccess.Ready)
        show { MessageProcessBlockPlacementSettings(editor) }
        open("Message process blocks")
        row("Background activity", "Expanded").assertIsEnabled()

        open("Restore defaults for this section")
        rule.runOnIdle {
            val (preview, edit) = editor.edits.single()
            val clears = edit.patch(preview).operations.filterIsInstance<UIPlacementClearOverride>()
            assertEquals(1, clears.size)
            val clear = clears.single()
            assertEquals(global, clear.target.scope)
            assertEquals(MessageProcessBlock.region.id, clear.target.regionId)
            assertEquals(MessageProcessBlock.BackgroundActivity.id, clear.target.id)
            assertEquals(UIPlacementLeaf.Visibility, clear.leaf)
            // The reset must never address an android:compact window override for this global leaf.
            assertTrue(clears.none { it.target.scope == phone })
            editor.complete(processBlocksSnapshot(accepted = true))
        }
        row("Background activity", "Collapsed").assertIsEnabled()
    }

    @Test fun backgroundActivityStaleWindowOverrideStillReadsButWritesGlobal() {
        // A row written by the earlier window-scope build leaves an android:compact override. The form projection
        // still shows its effective value, but every NEW edit is bound to global AND atomically clears the legacy
        // window leaf in the same PATCH, so the receipt converges immediately instead of staying shadowed (#36137 r2).
        val historicalCompact = UIPlacementSnapshot(
            UIPlacementLayout(
                revision = UIPlacementRevision("process"),
                baseline = listOf(UIPlacementBucket(global, MessageProcessBlock.region.id,
                    entries = listOf(UIPlacementEntry(MessageProcessBlock.BackgroundActivity.id,
                        UIPlacementBinding(hosts = listOf("android")), UIPlacementVisibility.Hidden)))),
                overrides = listOf(UIPlacementBucket(phone, MessageProcessBlock.region.id,
                    entries = listOf(UIPlacementEntry(MessageProcessBlock.BackgroundActivity.id,
                        visibility = UIPlacementVisibility.Pinned)))),
            ),
            UIPlacementRecommendation("process-catalog", listOf(UIPlacementBucket(global, MessageProcessBlock.region.id,
                entries = listOf(UIPlacementEntry(MessageProcessBlock.BackgroundActivity.id,
                    UIPlacementBinding(hosts = listOf("android")), UIPlacementVisibility.Hidden))))),
        )
        editor.state.value = UIPlacementEditorState(historicalCompact, UIPlacementAccess.Ready)
        show { MessageProcessBlockPlacementSettings(editor) }
        open("Message process blocks")
        row("Background activity", "Expanded").assertIsEnabled()

        open("Background activity")
        choice("Collapsed").performClick()
        rule.runOnIdle {
            val (preview, edit) = editor.edits.single()
            val patch = edit.patch(preview)
            val set = patch.operations.filterIsInstance<UIPlacementSetVisibility>().single()
            assertEquals(global, set.target.scope)
            assertEquals(UIPlacementVisibility.Hidden, set.visibility)
            val clears = patch.operations.filterIsInstance<UIPlacementClearOverride>()
            assertEquals(listOf(phone), clears.map { it.target.scope })
            assertEquals(UIPlacementLeaf.Visibility, clears.single().leaf)
            // The reader applies the PATCH receipt layout directly: the legacy bucket is gone and global Hidden wins.
            val receipt = historicalCompact.copy(layout = historicalCompact.layout.copy(
                revision = UIPlacementRevision("process-2"),
                overrides = listOf(UIPlacementBucket(global, MessageProcessBlock.region.id,
                    entries = listOf(UIPlacementEntry(MessageProcessBlock.BackgroundActivity.id,
                        visibility = UIPlacementVisibility.Hidden)))),
            ))
            editor.complete(receipt)
        }
        row("Background activity", "Collapsed").assertIsEnabled()
    }

    @Test fun backgroundActivityGlobalSwitchAndResetClearCompactAndRegularOverridesAtomically() {
        // Round-2 review gap #1 (P1): both legacy android:compact and android:regular buckets outrank global in the
        // layer order. A global switch and the section reset must each clear both narrow leaves in the same PATCH,
        // and the receipt must project the new global value for the current window immediately.
        val legacySnapshot = legacyWindowProcessBlocksSnapshot(
            listOf(phone, tablet), UIPlacementVisibility.Pinned,
        )
        editor.state.value = UIPlacementEditorState(legacySnapshot, UIPlacementAccess.Ready)
        show { MessageProcessBlockPlacementSettings(editor) }
        open("Message process blocks")
        // The compact projection is pinned by the legacy android:compact bucket.
        row("Background activity", "Expanded").assertIsEnabled()

        open("Background activity")
        choice("Collapsed").performClick()
        rule.runOnIdle {
            val (preview, edit) = editor.edits.single()
            val patch = edit.patch(preview)
            val set = patch.operations.filterIsInstance<UIPlacementSetVisibility>().single()
            assertEquals(global, set.target.scope)
            assertEquals(UIPlacementVisibility.Hidden, set.visibility)
            val clearScopes = patch.operations.filterIsInstance<UIPlacementClearOverride>()
                .map { it.target.scope }.toSet()
            assertEquals(setOf(phone, tablet), clearScopes)
            // Receipt after the atomic batch: global Hidden, both narrow leaves removed.
            editor.complete(legacyWindowReceipt(
                UIPlacementVisibility.Hidden,
                listOf(UIPlacementBucket(global, MessageProcessBlock.region.id,
                    entries = listOf(UIPlacementEntry(MessageProcessBlock.BackgroundActivity.id,
                        visibility = UIPlacementVisibility.Hidden)))),
            ))
        }
        row("Background activity", "Collapsed").assertIsEnabled()

        // A global Pinned plus both legacy buckets: the section reset clears global + both narrow scopes together.
        val pinnedAndLegacy = legacyWindowProcessBlocksSnapshot(
            listOf(phone, tablet), UIPlacementVisibility.Pinned, globalPinned = true,
        )
        editor.state.value = editor.state.value.copy(snapshot = pinnedAndLegacy)
        rule.runOnIdle { }
        open("Restore defaults for this section")
        rule.runOnIdle {
            val (preview, edit) = editor.edits.last()
            val patch = edit.patch(preview)
            val clearScopes = patch.operations.filterIsInstance<UIPlacementClearOverride>()
                .map { it.target.scope }.toSet()
            assertEquals(setOf(global, phone, tablet), clearScopes)
            assertTrue(patch.operations.all { it is UIPlacementClearOverride })
            editor.complete(legacyWindowReceipt(UIPlacementVisibility.Hidden, overrides = emptyList()))
        }
        row("Background activity", "Collapsed").assertIsEnabled()
    }

    private fun legacyWindowProcessBlocksSnapshot(
        narrowScopes: List<UIPlacementScope>,
        narrowVisibility: UIPlacementVisibility,
        globalPinned: Boolean = false,
    ): UIPlacementSnapshot {
        val catalog = listOf(UIPlacementBucket(global, MessageProcessBlock.region.id,
            entries = listOf(UIPlacementEntry(MessageProcessBlock.BackgroundActivity.id,
                UIPlacementBinding(hosts = listOf("android")), UIPlacementVisibility.Hidden))))
        val overrides = buildList {
            if (globalPinned) {
                add(UIPlacementBucket(global, MessageProcessBlock.region.id,
                    entries = listOf(UIPlacementEntry(MessageProcessBlock.BackgroundActivity.id,
                        visibility = UIPlacementVisibility.Pinned))))
            }
            narrowScopes.forEach { scope ->
                add(UIPlacementBucket(scope, MessageProcessBlock.region.id,
                    entries = listOf(UIPlacementEntry(MessageProcessBlock.BackgroundActivity.id,
                        visibility = narrowVisibility))))
            }
        }
        return UIPlacementSnapshot(
            UIPlacementLayout(revision = UIPlacementRevision("legacy"), baseline = catalog, overrides = overrides),
            UIPlacementRecommendation("process-catalog", catalog),
        )
    }

    private fun legacyWindowReceipt(
        globalVisibility: UIPlacementVisibility,
        overrides: List<UIPlacementBucket>,
    ): UIPlacementSnapshot {
        val catalog = listOf(UIPlacementBucket(global, MessageProcessBlock.region.id,
            entries = listOf(UIPlacementEntry(MessageProcessBlock.BackgroundActivity.id,
                UIPlacementBinding(hosts = listOf("android")), UIPlacementVisibility.Hidden))))
        return UIPlacementSnapshot(
            UIPlacementLayout(revision = UIPlacementRevision("legacy-receipt"), baseline = catalog, overrides = overrides),
            UIPlacementRecommendation("process-catalog", catalog),
        )
    }

    private fun processBlocksSnapshot(
        advertised: Boolean = true,
        accepted: Boolean = false,
        pinned: Boolean = false,
    ): UIPlacementSnapshot {
        val host = UIPlacementBinding(hosts = listOf("android"))
        val catalog = if (advertised) {
            listOf(UIPlacementBucket(UIPlacementScope("global"), MessageProcessBlock.region.id,
                entries = listOf(UIPlacementEntry(
                    MessageProcessBlock.BackgroundActivity.id, host, UIPlacementVisibility.Hidden))))
        } else emptyList()
        val overrides = if (pinned) {
            listOf(UIPlacementBucket(global, MessageProcessBlock.region.id,
                entries = listOf(UIPlacementEntry(MessageProcessBlock.BackgroundActivity.id,
                    visibility = UIPlacementVisibility.Pinned))))
        } else emptyList()
        return UIPlacementSnapshot(
            UIPlacementLayout(
                revision = UIPlacementRevision("process"),
                baseline = if (accepted) catalog else emptyList(),
                overrides = overrides,
            ),
            UIPlacementRecommendation("process-catalog", catalog),
        )
    }

    private val compact = UIPlacementEntryVariantID("compact")
    private val full = UIPlacementEntryVariantID("full")
    private val model = UIPlacementTarget(phone, ComposerTool.region.id, ComposerTool.Model.id)
    private val modelChoices = UIPlacementEntryChoices(phone, model.regionId, ComposerTool.Model.id,
        variants = listOf(full, compact), visibilities = UIPlacementVisibility.ALL)

    private fun modelSnapshot(choices: List<UIPlacementEntryChoices>?, variant: UIPlacementEntryVariantID? = null): UIPlacementSnapshot {
        val base = chatSnapshot(accepted = true)
        val overrides = variant?.let {
            listOf(UIPlacementBucket(phone, model.regionId, listOf(UIPlacementEntry(ComposerTool.Model.id, variant = it))))
        }.orEmpty()
        return base.copy(layout = base.layout.copy(overrides = overrides), entryPresentation = true,
            recommendation = base.recommendation.copy(entryChoices = choices))
    }

    @Test fun modelDisplayRequiresNegotiationAndChoicesForThisEntryAndWindow() {
        val offered = modelSnapshot(listOf(modelChoices))
        showChatSections(UIPlacementEditorState(modelSnapshot(null), UIPlacementAccess.Ready))
        open("Composer tools")
        row("Model", "Show in toolbar").assertIsEnabled()
        for (preview in listOf(modelSnapshot(null), offered.copy(entryPresentation = false), modelSnapshot(listOf(
            modelChoices.copy(scope = UIPlacementScope("web:compact")), modelChoices.copy(scope = tablet),
            modelChoices.copy(id = ComposerTool.Expand.id), modelChoices.copy(regionId = region),
            modelChoices.copy(variants = listOf(UIPlacementEntryVariantID("future"))),
        )))) {
            rule.runOnIdle { editor.state.value = UIPlacementEditorState(preview, UIPlacementAccess.Ready) }
            rule.onNodeWithText("Compact").assertDoesNotExist()
            rule.onNodeWithText("Full name").assertDoesNotExist()
            rule.onNodeWithText("Restore model display").assertDoesNotExist()
        }
        rule.runOnIdle { editor.state.value = UIPlacementEditorState(modelSnapshot(listOf(modelChoices.copy(variants = listOf(compact)))), UIPlacementAccess.Ready) }
        rule.onNodeWithText("Compact").assertIsEnabled()
        rule.onNodeWithText("Full name").assertDoesNotExist()
        assertTrue(editor.edits.isEmpty())
    }

    @Test fun modelDisplaySendsOnlyTheSelectedLeafAndUsesTheConfirmedResult() {
        val choices = listOf(modelChoices)
        val original = modelSnapshot(choices)
        showChatSections(UIPlacementEditorState(original, UIPlacementAccess.Ready))
        open("Composer tools")
        rule.onNodeWithText("Full name").assertIsSelected().assert(SemanticsMatcher.expectValue(
            SemanticsProperties.StateDescription, "Model preview: Sonnet with its name"))
        open("Compact")
        rule.runOnIdle {
            val (preview, edit) = editor.edits.single()
            val patch = edit.patch(preview)
            assertEquals(original.layout.revision, patch.revision)
            assertEquals(UIPlacementSetEntryVariant(target = model, variant = compact), patch.operations.single())
            editor.complete(modelSnapshot(choices, compact))
        }
        rule.onNodeWithText("Compact").assertIsSelected().assert(SemanticsMatcher.expectValue(
            SemanticsProperties.StateDescription, "Model preview: icon only"))
        open("Restore model display")
        rule.runOnIdle {
            val (preview, edit) = editor.edits.last()
            assertEquals(UIPlacementClearOverride(target = model, leaf = UIPlacementLeaf.EntryVariant), edit.patch(preview).operations.single())
            editor.complete(original)
        }
        rule.onNodeWithText("Restore model display").assertDoesNotExist()
        rule.onNodeWithText("Full name").assertIsSelected()
    }

    @Test fun regularModelRestoresOnlyTheCurrentComposerAndKeepsTheConfirmedPreviewOnFailure() {
        val phoneOnly = modelSnapshot(listOf(modelChoices, modelChoices.copy(scope = tablet)), compact)
        val regularModel = model.copy(scope = tablet)
        val regularBucket = UIPlacementBucket(tablet, model.regionId, entries = listOf(
            UIPlacementEntry(ComposerTool.Model.id, visibility = UIPlacementVisibility.More, variant = compact)))
        val both = phoneOnly.copy(layout = phoneOnly.layout.copy(overrides = phoneOnly.layout.overrides + regularBucket))
        regular.value = true
        showChatSections(UIPlacementEditorState(both, UIPlacementAccess.Ready))
        open("Composer tools")
        rule.onNodeWithText("Compact").assertIsSelected()
        open("Full name")
        rule.onNodeWithText("Compact").assertIsSelected().assertIsNotEnabled()
        rule.runOnIdle {
            val (preview, edit) = editor.edits.single()
            assertEquals(UIPlacementSetEntryVariant(target = regularModel, variant = full), edit.patch(preview).operations.single())
            editor.complete(both, UIPlacementEditResult.Failed)
        }
        rule.onNodeWithText("Compact").assertIsSelected().assertIsEnabled()
        open("Restore defaults for this section")
        rule.runOnIdle {
            val (preview, edit) = editor.edits.last()
            val clears = edit.patch(preview).operations.map { it as UIPlacementClearOverride }
            assertEquals(setOf(UIPlacementLeaf.EntryVariant, UIPlacementLeaf.Visibility), clears.map { it.leaf }.toSet())
            assertTrue(clears.all { it.target == regularModel })
            editor.complete(phoneOnly)
        }
        rule.onNodeWithText("Full name").assertIsSelected()
        rule.onNodeWithText("Restore model display").assertDoesNotExist()
        rule.runOnIdle { regular.value = false }
        open("Composer tools")
        rule.onNodeWithText("Compact").assertIsSelected()
    }

    @Test fun arrowButtonsReorderOnlyPeersAndRespectBoundsAndSaving() {
        val original = chatSnapshot(accepted = true)
        showChatSections(UIPlacementEditorState(original, UIPlacementAccess.Ready))
        open("Composer tools")
        rule.onNodeWithContentDescription("Move Attach from this device up").assertIsNotEnabled()
        val down = rule.onNodeWithContentDescription("Move Attach from this device down")
        down.assertIsEnabled().performClick()
        down.assertIsNotEnabled()
        rule.runOnIdle {
            val (preview, edit) = editor.edits.single()
            val moves = edit.patch(preview).operations.map { it as UIPlacementMoveBefore }
            assertEquals(ComposerTool.ReferenceFile.id, moves.last().target.id)
            assertEquals(ComposerTool.LocalAttachment.id, moves.last().beforeId)
            assertTrue(moves.all { it.target.scope == phone && it.target.regionId == ComposerTool.region.id })
            editor.complete(original)
        }
        open("Composer tools")
        open("Message actions")
        rule.onNodeWithContentDescription("Move Quote up").assertDoesNotExist()
        rule.onNodeWithContentDescription("Move Quote down").assertDoesNotExist()
    }

    @Test fun modelPreviewsInAllStyles() = captureModelDisplay("standard")

    @Config(fontScale = 2f)
    @Test fun modelPreviewsAtLargeText() = captureModelDisplay("large")

    private fun captureModelDisplay(size: String) {
        showChatSections(UIPlacementEditorState(modelSnapshot(listOf(modelChoices), compact), UIPlacementAccess.Ready))
        open("Composer tools")
        capture("model-display-$size") { rule.onNodeWithText("Restore model display").performScrollTo().assertIsEnabled() }
    }

    @Test fun chatSectionsKeepNativeDefaultsWhenLegacyOrUnavailable() {
        showChatSections(UIPlacementEditorState(access = UIPlacementAccess.Unsupported))
        open("Message actions")
        rule.onNodeWithText("Update the hub to edit this layout.").assertExists()
        row("Copy", "Show in toolbar").assertIsNotEnabled()
        open("Message actions")
        open("Composer tools")
        rule.runOnIdle {
            editor.state.value = UIPlacementEditorState(chatSnapshot(accepted = true, pinnedLocal = true), UIPlacementAccess.Unavailable)
        }
        rule.onNodeWithText("Layout editing is temporarily unavailable.", substring = true).assertExists()
        row("Attach from this device", "Show in More").assertIsNotEnabled()
    }

    @Test fun capturesTheNewAppearanceGroups() = captureChatSections("chat-groups")

    @Config(fontScale = 2f)
    @Test fun capturesTheNewAppearanceGroupsAtLargeText() = captureChatSections("chat-groups-large")

    private fun captureChatSections(name: String) {
        showChatSections(UIPlacementEditorState(chatSnapshot(accepted = true, pinnedLocal = true), UIPlacementAccess.Ready))
        open("Message actions")
        capture("$name-messages") { row("Quote", "Hide").assertIsEnabled() }
        capture("$name-selection") { row("Export selected messages as images", "Hide").performScrollTo().assertIsEnabled() }
        rule.onNodeWithText("Message actions").performScrollTo().performClick()
        rule.onNodeWithText("Composer tools").performScrollTo().performClick()
        capture("$name-composer") {
            row("Attach from this device", "Show in toolbar").assertIsEnabled()
            rule.onNodeWithText("Message actions").assertExists()
            rule.onNodeWithText("Saved prompt shortcuts").assertExists()
        }
    }

    private fun showChatSections(state: UIPlacementEditorState) {
        editor.state.value = state
        val prompts = listOf(review)
        val privateEditor = Editor().apply { this.state.value = privateState(work, prompts, UIPlacementVisibility.More) }
        val privateSource = SavedPromptPlacementSource(work, privateEditor) { prompts }
        show {
            Column(Modifier.verticalScroll(rememberScrollState())) {
                ConversationHeaderPlacementSettings(editor, collapsible = true)
                MessagePlacementSettings(editor)
                ComposerPlacementSettings(editor)
                CompositionLocalProvider(LocalSavedPromptPlacements provides privateSource, LocalSavedPrompts provides prompts) {
                    SavedPromptPlacementSettings("Work", collapsible = true)
                }
            }
        }
    }

    private fun chatSnapshot(
        accepted: Boolean = false, pinnedLocal: Boolean = false, composerOrder: List<UIPlacementID>? = null,
    ): UIPlacementSnapshot {
        val host = UIPlacementBinding(hosts = listOf("android"))
        val catalog = baseline + listOf(
            UIPlacementBucket(UIPlacementScope("global"), MessageFooterAction.region.id, entries = MessageFooterAction.actions.map {
                UIPlacementEntry(it.id, host, it.defaultVisibility)
            }),
            UIPlacementBucket(UIPlacementScope("global"), ComposerTool.region.id, entries = ComposerTool.entries.map {
                UIPlacementEntry(it.id, host, it.defaultVisibility)
            }),
        )
        val overrides = buildList {
            if (accepted) add(UIPlacementBucket(phone, MessageFooterAction.region.id,
                entries = listOf(UIPlacementEntry(MessageFooterAction.Quote.id, visibility = UIPlacementVisibility.Hidden))))
            if (pinnedLocal) add(UIPlacementBucket(phone, ComposerTool.region.id, order = composerOrder,
                entries = listOf(UIPlacementEntry(ComposerTool.LocalAttachment.id, visibility = UIPlacementVisibility.Pinned))))
        }
        return UIPlacementSnapshot(UIPlacementLayout(revision = UIPlacementRevision("chat"), baseline = if (accepted) catalog else emptyList(),
            overrides = overrides), UIPlacementRecommendation("chat-catalog", catalog))
    }

    @Test fun directionBadgeCanBeShownInlineButHasNoOverflowMenu() {
        showSecondaryPages(secondarySnapshot("old", accepted = false))
        open("Conversation list")
        row("Direction icon", "Hide").assertIsEnabled()
        open("Direction icon")
        choice("Move to More").assertDoesNotExist()
        choice("Show").performClick()
        rule.runOnIdle {
            val (_, change) = editor.visibilityEdits.single()
            assertEquals(SecondaryAction.ConversationDirectionMark.id, change.target.id)
            assertEquals(phone, change.target.scope)
            assertEquals(UIPlacementVisibility.Pinned, change.visibility)
            assertTrue(change.adoptBinding)
        }
    }

    @Test fun secondaryPagesEditAndRestoreTheCurrentWindow() {
        val preview = secondarySnapshot("old", accepted = false)
        showSecondaryPages(preview)
        val groups = listOf("Inbox", "Tasks", "Agents", "Terminal", "Files and Git", "Web and document previews")
        groups.forEach { rule.onNodeWithText(it).assertExists() }
        rule.onNodeWithText("Inbox list").assertDoesNotExist()
        open("Inbox")
        open("Inbox list")
        row("Search Inbox", "Show").assertIsEnabled()
        select("Search Inbox", "Move to More")
        val first = editor.edits.single().let { (base, edit) -> edit.patch(base) }
        assertEquals(preview.layout.revision, first.revision)
        assertEquals(phone, (first.operations[1] as UIPlacementSetVisibility).target.scope)
        assertEquals(SecondaryAction.InboxSearch.id, (first.operations[0] as UIPlacementAdoptRecommendation).confirmed.single().target.id)

        val inboxList = SecondaryPlacementRegion.InboxList.region.id
        val inboxDetail = SecondaryPlacementRegion.InboxDetail.region.id
        val search = SecondaryAction.InboxSearch.id
        val status = SecondaryAction.InboxStatus.id
        val changed = listOf(
            UIPlacementBucket(phone, inboxList, entries = listOf(UIPlacementEntry(search, visibility = UIPlacementVisibility.More)),
                order = listOf(SecondaryAction.InboxSources.id, SecondaryAction.InboxFilters.id)),
            UIPlacementBucket(phone, inboxDetail, entries = listOf(UIPlacementEntry(status, visibility = UIPlacementVisibility.Hidden))),
            UIPlacementBucket(tablet, inboxList, entries = listOf(UIPlacementEntry(search, visibility = UIPlacementVisibility.Hidden))),
        )
        editor.complete(secondarySnapshot("edited", overrides = changed))
        row("Search Inbox", "Move to More").assertIsEnabled()
        // A row move is scoped to one section. The page reset clears that page's visibility and order leaves.
        rule.onNodeWithContentDescription("Move Filter by source down").assertIsEnabled().performClick()
        val moves = editor.edits.last().let { (base, edit) -> edit.patch(base).operations.filterIsInstance<UIPlacementMoveBefore>() }
        assertTrue(moves.isNotEmpty() && moves.all { it.target.regionId == inboxList && it.target.scope == phone })
        editor.complete(secondarySnapshot("reordered", overrides = changed))
        open("Restore Inbox defaults")
        val reset = editor.edits.last().let { (base, edit) -> edit.patch(base).operations }
            .filterIsInstance<UIPlacementClearOverride>()
        assertEquals(setOf(inboxList, inboxDetail), reset.map { it.target.regionId }.toSet())
        assertTrue(reset.all { it.target.scope == phone })
        editor.complete(secondarySnapshot("restored", overrides = changed.takeLast(1)))
        row("Search Inbox", "Show").assertIsEnabled()
        rule.runOnIdle { regular.value = true }
        // The independent tablet layout retains its own preference. Its grouping can be reopened after resizing.
        open("Inbox list")
        row("Search Inbox", "Hide").assertIsEnabled()
    }

    @Test fun secondaryGroupIsReadOnlyOnOlderAndUnavailableHubs() {
        showSecondaryPages(secondarySnapshot("current"), UIPlacementAccess.Unsupported)
        open("Terminal")
        rule.onNodeWithText("Update the hub to edit this layout.").assertExists()
        row("Wrap lines", "Move to More").assertIsNotEnabled()
        rule.runOnIdle {
            editor.state.value = UIPlacementEditorState(secondarySnapshot("cached"), UIPlacementAccess.Unavailable)
        }
        rule.onNodeWithText("Layout editing is temporarily unavailable.", substring = true).assertExists()
        row("Wrap lines", "Move to More").assertIsNotEnabled()
        assertTrue(editor.edits.isEmpty())
    }

    @Test fun existingMenuToolsStayVisibleUntilTheUserHidesOne() {
        showSecondaryPages(secondarySnapshot("old", accepted = false))
        fun toggle(title: String) { rule.onNodeWithText(title).performScrollTo().performClick() }
        toggle("Agents")
        toggle("Agent menu")
        capture("agent-menu") { row("Branch to new chat", "Move to More").performScrollTo().assertIsEnabled() }
        row("Share conversation", "Move to More").assertIsEnabled()
        toggle("Agents")
        toggle("Files and Git")
        toggle("File preview")
        capture("file-preview") { row("Share", "Move to More").performScrollTo().assertIsEnabled() }
        toggle("File preview")
        toggle("File browser")
        capture("file-browser") { row("Share", "Move to More").performScrollTo().assertIsEnabled() }
        for (tool in listOf("Open terminal here", "Download folder as ZIP", "Compress")) {
            row(tool, "Move to More").assertIsEnabled()
        }
        toggle("Files and Git")
        toggle("Web and document previews")
        capture("link-preview") { row("Share", "Move to More").performScrollTo().assertIsEnabled() }
        row("Open in Lark", "Move to More").assertIsEnabled()
        select("Share", "Hide")
        val changes = editor.edits.single().let { (base, edit) -> edit.patch(base).operations }
        val change = changes.filterIsInstance<UIPlacementSetVisibility>().single()
        assertEquals(SecondaryAction.LinkShare.id, change.target.id)
        assertEquals(phone, change.target.scope)
        assertEquals(UIPlacementVisibility.Hidden, change.visibility)
    }

    @Test fun capturesTheSecondaryGroupsInEveryStyleAndAppearance() {
        showSecondaryPages(secondarySnapshot("current"))
        capture("secondary-groups") {
            rule.onNodeWithText("Agents").assertExists()
            rule.onNodeWithText("Web and document previews").assertExists()
        }
        open("Files and Git")
        open("Workspace tabs")
        capture("secondary-workspace") { row("Git tab", "Show").assertIsEnabled() }
    }

    private fun showSecondaryPages(snapshot: UIPlacementSnapshot, access: UIPlacementAccess = UIPlacementAccess.Ready) {
        editor.state.value = UIPlacementEditorState(snapshot, access)
        show {
            Column(Modifier.verticalScroll(rememberScrollState())) {
                secondaryPlacementGroups.forEach { group -> SecondaryPagePlacementSettings(editor, group) }
            }
        }
    }

    private fun secondarySnapshot(
        revision: String,
        accepted: Boolean = true,
        overrides: List<UIPlacementBucket> = emptyList(),
    ): UIPlacementSnapshot {
        val catalog = SecondaryPlacementRegion.entries.map { surface ->
            UIPlacementBucket(UIPlacementScope("global"), surface.region.id, entries = surface.actions.map { action ->
                UIPlacementEntry(action.id, UIPlacementBinding(hosts = listOf("android")), action.defaultVisibility)
            })
        }
        return UIPlacementSnapshot(UIPlacementLayout(revision = UIPlacementRevision(revision),
            baseline = if (accepted) catalog else emptyList(), overrides = overrides), UIPlacementRecommendation("secondary-catalog", catalog))
    }

    @Test fun rendersTheEditorInEveryStyleAndAppearance() = capturePublic("standard")

    @Config(fontScale = 2f)
    @Test fun rendersTheEditorAtLargeTextSize() = capturePublic("large-text")

    @Test fun rendersThePrivateEditorInEveryStyleAndAppearance() {
        val prompts = listOf(review, summary)
        editor.state.value = privateState(work, prompts, UIPlacementVisibility.Pinned)
        val source = SavedPromptPlacementSource(work, editor) { prompts }
        show {
            CompositionLocalProvider(LocalSavedPromptPlacements provides source, LocalSavedPrompts provides prompts) {
                SavedPromptPlacementSettings("Work")
            }
        }
        capture("private") { row(review.name, "Above draft").assertIsEnabled() }
    }

    private fun capturePublic(size: String) {
        showPublic(snapshot("pinned", Triple(phone, Action.Find, UIPlacementVisibility.Pinned)))
        capture(size) { row("Search", "Pin to top bar").assertIsEnabled() }
    }

    private fun capture(name: String, verify: () -> Unit) {
        val base = File(System.getenv("PERSONA_PLACEMENT_SHOTS") ?: "build/reports/tests/conversation-layout-shots").apply { mkdirs() }
        val output = Files.createTempDirectory(base.toPath(), "$name-").toFile()
        for (style in AppStyle.entries) for (isDark in listOf(false, true)) {
            rule.runOnIdle { appStyle.value = style; dark.value = isDark }
            verify()
            val theme = if (isDark) "dark" else "light"
            val image = rule.onNodeWithTag("editor").captureToImage().asAndroidBitmap()
            File(output, "$name-${style.name.lowercase()}-$theme.png").outputStream().use {
                assertTrue(image.compress(Bitmap.CompressFormat.PNG, 100, it))
            }
        }
    }

    private fun row(title: String, value: String) = rule.onNode(hasText(title) and hasText(value))
    private fun choice(label: String) = rule.onNode(hasText(label) and hasAnyAncestor(isDialog()))
    private fun open(title: String) { rule.onNodeWithText(title).performClick() }
    private fun select(title: String, label: String) { open(title); choice(label).performClick() }

    private fun showPublic(snapshot: UIPlacementSnapshot?, access: UIPlacementAccess = UIPlacementAccess.Ready) {
        editor.state.value = UIPlacementEditorState(snapshot, access)
        show { ConversationHeaderPlacementSettings(editor) }
    }

    private fun show(body: @Composable () -> Unit) {
        rule.setContent {
            PersonaTheme(darkTheme = dark.value, reduceMotion = true, style = appStyle.value) {
                CompositionLocalProvider(LocalConversationPlacements provides AppConversationPlacements,
                    LocalWindowLayout provides WindowLayout(regular = regular.value)) {
                    Box(Modifier.width(360.dp).background(PersonaTheme.palette.background).testTag("editor")) { body() }
                }
            }
        }
    }

    private fun snapshot(
        revision: String,
        vararg placements: Triple<UIPlacementScope, Action, UIPlacementVisibility>,
        accepted: Boolean = true,
    ) = UIPlacementSnapshot(
        UIPlacementLayout(
            revision = UIPlacementRevision(revision),
            baseline = if (accepted) baseline else emptyList(),
            overrides = placements.groupBy { it.first }.map { (scope, entries) ->
                UIPlacementBucket(scope, region, entries = entries.map { (_, action, visibility) ->
                    UIPlacementEntry(action.id, visibility = visibility)
                })
            },
        ),
        recommendation,
    )

    private fun privateState(assistant: AssistantManagerChoice.Choice, prompts: List<SavedPrompt>,
                             visibility: UIPlacementVisibility, adopt: Boolean = true): UIPlacementEditorState {
        val baseline = listOf(UIPlacementBucket(
            UIPlacementScope("global"), promptRegion, entries = prompts.map {
                UIPlacementEntry(SavedPromptPlacement.id(it.id), UIPlacementBinding(hosts = listOf("android")),
                    if (it == review) visibility else UIPlacementVisibility.More)
            },
        ))
        val layout = UIPlacementLayout(
            revision = UIPlacementRevision("current"),
            baseline = if (adopt) baseline else emptyList(),
            owner = requireNotNull(savedPromptDraftOwner(assistant.hubId, assistant.shown)),
        )
        return UIPlacementEditorState(UIPlacementSnapshot(layout, UIPlacementRecommendation("rec", baseline)), UIPlacementAccess.Ready, assistant)
    }

    private class Editor : UIPlacementEditor {
        override val state = MutableStateFlow(UIPlacementEditorState())
        val edits = mutableListOf<Pair<UIPlacementSnapshot, UIPlacementEdit>>()
        val visibilityEdits get() = edits.mapNotNull { (preview, edit) -> (edit as? UIPlacementVisibilityEdit)?.let { preview to it } }
        private val replies = Channel<UIPlacementEditResult>(Channel.UNLIMITED)
        var refreshes = 0

        override fun refresh() { refreshes++ }
        override suspend fun edit(preview: UIPlacementSnapshot, change: UIPlacementEdit): UIPlacementEditResult {
            edits.add(preview to change)
            return replies.receive()
        }

        fun complete(snapshot: UIPlacementSnapshot, result: UIPlacementEditResult = UIPlacementEditResult.Saved) {
            state.value = state.value.copy(snapshot = snapshot, access = UIPlacementAccess.Ready)
            assertTrue(replies.trySend(result).isSuccess)
        }
    }
}
