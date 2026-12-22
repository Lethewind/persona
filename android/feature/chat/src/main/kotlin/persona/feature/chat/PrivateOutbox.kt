package persona.feature.chat

import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.ui.Alignment
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.res.stringResource
import java.util.UUID
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import persona.core.contracts.Session
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.OutboxCommand
import persona.core.contracts.api.OutboxView
import persona.core.designsystem.ContentTokens
import persona.core.designsystem.JButton
import persona.core.designsystem.JDialog
import persona.core.designsystem.JSwitchRow
import persona.core.designsystem.JTextButton
import persona.core.designsystem.JTextField
import persona.core.designsystem.Tokens

// The lab composer has no normal-send callback, uploads, draft sync or automatic replay.
@Composable
internal fun PrivateOutbox(session: Session, actions: ChatActions, shared: MutableState<OutboxView?>? = null, useBody: Boolean = false): Boolean =
    key(session.machineId, session.sessionId) {
        BoundOutbox(session, actions, shared, useBody)
    }

@Composable
private fun BoundOutbox(session: Session, actions: ChatActions, shared: MutableState<OutboxView?>?, useBody: Boolean): Boolean {
    val scope = rememberCoroutineScope()
    var view by remember { mutableStateOf<OutboxView?>(null) }
    var busy by remember { mutableStateOf(false) }
    var failed by remember { mutableStateOf(false) }
    var draft by remember { mutableStateOf("") }
    var pendingId by remember { mutableStateOf<String?>(null) }
    var disabling by remember { mutableStateOf(false) }
    var cancelId by remember { mutableStateOf<String?>(null) }
    var discarding by remember { mutableStateOf(false) }
    var releaseId by remember { mutableStateOf<String?>(null) }
    fun submit(action: String, id: String? = null) {
        if (busy || (failed && action != "status")) return
        val cmd = OutboxCommand(action, view?.revision?.takeUnless { action == "status" }, id, draft.takeIf { action == "hold" })
        if (action == "hold") pendingId = id
        busy = true
        scope.launch {
            try {
                val next = actions.privateOutbox(session, cmd)
                check(next.session == session.sessionId)
                if (next.rows.any { it.id == pendingId }) {
                    draft = ""
                    pendingId = null
                }
                view = next
                shared?.value = next
                failed = false
            } catch (e: CancellationException) {
                throw e
            } catch (_: Exception) {
                shared?.value = null
                failed = true
            } finally {
                busy = false
            }
        }
    }
    LaunchedEffect(Unit) { submit("status") }
    val current = view
    if (current?.bound == false && draft.isEmpty() && !failed) return false
    val ready = !busy && !failed
    val pending = current?.pending.orEmpty()
    // Bounded status reads only. Never repeat an action after a lost response.
    val watching = current?.rows?.lastOrNull {
        it.state == "queued" || it.state == "unknown" || (it.state == "consumed" && it.reply == null)
    }
    LaunchedEffect(current?.enabled, watching?.id, failed) {
        if (current?.enabled == true && watching != null && !failed) {
            repeat(36) {
                kotlinx.coroutines.delay(5000)
                if (!busy && releaseId == null && !disabling && cancelId == null && !discarding) submit("status")
            }
        }
    }
    fun retry() = submit("status")
    fun send() = submit("hold", pendingId ?: UUID.randomUUID().toString())
    fun cancel(id: String) { cancelId = id }
    fun recover(id: String) = submit("check", id)
    fun confirm(id: String) { releaseId = id }
    fun dismiss() {
        releaseId = null
        disabling = false
        cancelId = null
        discarding = false
    }
    val touch = Modifier.heightIn(min = Tokens.MinTouch.android)
    val announce = Modifier.semantics { liveRegion = LiveRegionMode.Polite }

    Column(Modifier.fillMaxWidth().heightIn(max = Tokens.Size.box300).verticalScroll(rememberScrollState()).padding(horizontal = Tokens.Space.m)) {
        // Only a PC-bound chat in an explicitly enabled lab build has a mode preference.
        if (current?.bound == true) {
            JSwitchRow(
                title = stringResource(R.string.focus_mode),
                checked = current.enabled,
                enabled = ready && pending.isEmpty() && draft.isEmpty(),
                onCheckedChange = { enable -> if (enable) submit("enable") else disabling = true },
                modifier = touch,
            )
        }
        JTextButton(stringResource(if (busy) R.string.focus_busy else R.string.focus_refresh),
            onClick = ::retry, enabled = !busy, modifier = touch)
        if (failed) Text(stringResource(R.string.focus_failure), announce, color = MaterialTheme.colorScheme.error)
        if (current?.enabled == false && draft.isNotEmpty()) {
            fun cancel() { discarding = true }
            JTextButton(stringResource(R.string.focus_discard), onClick = ::cancel, enabled = ready, modifier = touch)
        }
        if (current?.enabled == true) {
            Text(stringResource(R.string.focus_tip))
            if (current.full) Text(stringResource(R.string.focus_full), color = MaterialTheme.colorScheme.error)
            if (current.archived > 0) Text(stringResource(R.string.focus_archived, current.archived))
            for (row in pending + current.rows.filter { it.state == "cancelled" || it.state == "consumed" }.takeLast(3).asReversed()) {
                val label = when (row.state) {
                    "held" -> R.string.focus_held
                    "queued" -> R.string.focus_queued
                    "consumed" -> if (row.reply.isNullOrBlank()) R.string.focus_consumed else R.string.focus_replied
                    "cancelled" -> R.string.focus_cancelled
                    else -> R.string.focus_unknown
                }
                Text("#" + (current.archived + current.rows.indexOf(row) + 1) + " · " + row.id.takeLast(8) + " · " + stringResource(label))
                if (row.state == "consumed" && (!useBody || row.body == null)) {
                    row.reply?.takeIf { it.isNotBlank() }?.let { reply ->
                        androidx.compose.foundation.text.selection.SelectionContainer {
                            Text(reply, color = MaterialTheme.colorScheme.primary)
                        }
                    }
                }
                if (row.state == "held") {
                    FlowRow {
                        JTextButton(stringResource(R.string.focus_continue), onClick = { confirm(row.id) },
                            enabled = ready && row == pending.firstOrNull(), modifier = touch)
                        JTextButton(stringResource(R.string.focus_cancel), onClick = { cancel(row.id) },
                            enabled = ready, modifier = touch)
                    }
                } else if (row.state == "queued" || row.state == "unknown") {
                    JTextButton(stringResource(R.string.focus_check), onClick = { recover(row.id) },
                        enabled = ready, modifier = touch)
                }
            }
            // After status recovery the draft is editable. Keep its ID until acknowledged.
            JTextField(draft, { draft = it }, modifier = Modifier.fillMaxWidth(), label = stringResource(R.string.focus_draft),
                maxLines = 4, enabled = ready)
            JButton(stringResource(R.string.focus_save), onClick = ::send,
                enabled = ready && !current.full && draft.isNotBlank(), modifier = touch.fillMaxWidth())
        }
    }
    if (disabling || releaseId != null || cancelId != null || discarding) {
        val release = releaseId
        val cancelled = cancelId
        val (warning, label) = when {
            release != null -> stringResource(R.string.focus_confirm, release.takeLast(8)) to R.string.focus_continue
            cancelled != null -> stringResource(R.string.focus_cancel_warning, cancelled.takeLast(8)) to R.string.focus_cancel
            discarding -> stringResource(R.string.focus_discard_warning) to R.string.focus_discard
            else -> stringResource(R.string.focus_disable_warning) to R.string.focus_disable
        }
        fun confirm() {
            when {
                release != null -> submit("release-once", release)
                cancelled != null -> submit("cancel", cancelled)
                discarding -> { draft = ""; pendingId = null }
                disabling -> submit("disable")
            }
            dismiss()
        }
        JDialog(
            onDismiss = ::dismiss,
            title = stringResource(R.string.focus_mode),
            text = warning,
            confirm = stringResource(label) to ::confirm,
            dismiss = stringResource(android.R.string.cancel) to ::dismiss,
            confirmEnabled = ready,
        )
    }
    return current?.enabled != false || failed || busy || draft.isNotEmpty()
}

// Render only authenticated, consumed pairs when the normal reader has no history.
@Composable
internal fun PrivateTranscript(view: OutboxView, modifier: Modifier = Modifier) {
    if (!view.enabled || !view.bound) return
    val turns = view.rows.filter { it.state == "consumed" && !it.body.isNullOrBlank() }
    LazyColumn(modifier, reverseLayout = true, contentPadding = PaddingValues(Tokens.Space.l),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.l)) {
        items(turns.asReversed(), key = { it.id }) { row ->
            Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(ContentTokens.rowGap)) {
                Surface(Modifier.align(Alignment.End).widthIn(max = Tokens.Size.box300),
                    shape = MaterialTheme.shapes.large, color = MaterialTheme.colorScheme.secondaryContainer) {
                    androidx.compose.foundation.text.selection.SelectionContainer {
                        Text(row.body.orEmpty(), Modifier.padding(Tokens.Space.m))
                    }
                }
                row.reply?.takeIf { it.isNotBlank() }?.let { text ->
                    androidx.compose.foundation.text.selection.SelectionContainer {
                        Text(text, Modifier.padding(horizontal = Tokens.Space.xs))
                    }
                }
            }
        }
    }
}
