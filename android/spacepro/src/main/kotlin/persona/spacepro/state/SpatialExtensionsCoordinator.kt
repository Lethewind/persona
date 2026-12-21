package persona.spacepro.state

import kotlin.math.abs
import kotlin.math.ceil
import kotlin.math.floor
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.put
import persona.core.contracts.api.ExtensionChoice
import persona.core.contracts.api.ExtensionConfigRejected
import persona.core.contracts.api.ExtensionContribution
import persona.core.contracts.api.ExtensionDependency
import persona.core.contracts.api.ExtensionDependent
import persona.core.contracts.api.ExtensionDetail
import persona.core.contracts.api.ExtensionField
import persona.core.contracts.api.ExtensionHasDependents
import persona.core.contracts.api.ExtensionItems
import persona.core.contracts.api.ExtensionManagement
import persona.core.contracts.api.ExtensionNodeState
import persona.core.contracts.api.ExtensionPermission
import persona.core.contracts.api.ExtensionSecret
import persona.core.contracts.api.ExtensionSettingsMoved
import persona.core.contracts.api.HandoffRule
import persona.core.contracts.api.HubExtension
import persona.core.contracts.generated.ExtensionScheduleID
import persona.core.contracts.generated.ExtensionScheduleRule
import persona.core.contracts.generated.ExtensionScheduleRun
import persona.core.contracts.generated.ExtensionScheduleState
import persona.core.contracts.generated.ExtensionScheduleView
import persona.core.demo.DemoHub
import persona.core.domain.ShareRedact
import persona.core.hub.HubFailure
import persona.core.hub.OkHttpHubConnection

/**
 * Pure Kotlin configuration, validation, conflict-rebase, redaction, and Demo parity helpers
 * for the Wave 33 Native Extensions Manager.
 */
object SpatialExtensionsModel {
    private val ARRAY_INDEX = Regex("0|[1-9]\\d*")

    /** Formats a nested path into the hub's dotted validation-error path (`proxy.host`). */
    fun fieldPath(path: List<String>): String = buildString {
        for (part in path) {
            when {
                ARRAY_INDEX.matches(part) -> append('[').append(part).append(']')
                isEmpty() -> append(part)
                else -> append('.').append(part)
            }
        }
    }

    /** Reads a nested JSON value at [path]; returns null for absent or JSON null. */
    fun valueAt(obj: JsonObject, path: List<String>): JsonElement? {
        var current: JsonElement = obj
        for (segment in path) {
            current = when (current) {
                is JsonArray -> {
                    val idx = segment.takeIf { ARRAY_INDEX.matches(it) }?.toIntOrNull() ?: return null
                    current.getOrNull(idx) ?: return null
                }
                is JsonObject -> current[segment] ?: return null
                else -> return null
            }
        }
        return current.takeIf { it != JsonNull }
    }

    /** Sets or removes a nested JSON value at [path], pruning emptied object groups. */
    fun setAt(obj: JsonObject, path: List<String>, value: JsonElement?): JsonObject =
        (setNested(obj, path, value) as? JsonObject) ?: JsonObject(emptyMap())

    private fun setNested(current: JsonElement?, path: List<String>, value: JsonElement?): JsonElement? {
        val key = path.firstOrNull() ?: return value
        val rest = path.drop(1)
        val out = (current as? JsonObject)?.toMutableMap() ?: mutableMapOf()
        if (rest.isEmpty()) {
            if (value == null) out.remove(key) else out[key] = value
            return JsonObject(out)
        }
        val next = setNested(out[key], rest, value)
        if (next == null || (next is JsonObject && next.isEmpty())) {
            out.remove(key)
        } else {
            out[key] = next
        }
        return JsonObject(out)
    }

    /** Top-level array fields whose explicit `[]` must survive compaction rather than restoring defaults. */
    fun keepEmptyArrayFields(form: List<ExtensionField>): Set<String> = form.filter { field ->
        (field.isEntryList && field.required == true) ||
            (field.isObjectList && (field.required == true || field.hasNonEmptyDefaultList))
    }.mapTo(mutableSetOf()) { it.name }

    /** Whether [form] includes host-managed entry lists or plain object lists that require `preserve_entries=1`. */
    fun hasComplexListFields(form: List<ExtensionField>): Boolean =
        form.any { it.isEntryList || it.isObjectList }

    /** Strips nulls, empty strings, and empty optional arrays/objects to match hub JSON Schema semantics. */
    fun compact(obj: JsonObject, keepEmptyArrays: Set<String> = emptySet()): JsonObject = JsonObject(
        obj.mapNotNull { (key, value) ->
            when {
                value == JsonNull -> null
                value is JsonPrimitive && value.isString && value.content.isEmpty() -> null
                value is JsonArray && value.isEmpty() && key !in keepEmptyArrays -> null
                value is JsonArray -> key to JsonArray(value.map { item -> if (item is JsonObject) compact(item) else item })
                value is JsonObject -> compact(value).takeIf { it.isNotEmpty() }?.let { key to it }
                else -> key to value
            }
        }.toMap(),
    )

    /**
     * 3-way rebase: applies every field edited between [base] and [draft] onto [fresh]
     * so unrelated settings updated on another device are preserved when resolving `409 settings_moved`.
     */
    fun rebase(
        base: JsonObject,
        draft: JsonObject,
        fresh: JsonObject,
        keepEmptyArrays: Set<String> = emptySet(),
    ): JsonObject {
        val baseCompact = compact(base, keepEmptyArrays)
        val draftCompact = compact(draft, keepEmptyArrays)
        if (baseCompact == draftCompact) return fresh
        val edits = mutableListOf<Pair<List<String>, JsonElement?>>()
        fun walk(a: JsonObject, b: JsonObject, at: List<String>) {
            for (k in (a.keys + b.keys)) {
                val x = a[k]
                val y = b[k]
                if ((x is JsonObject || x == null) && (y is JsonObject || y == null)) {
                    walk(x ?: JsonObject(emptyMap()), y ?: JsonObject(emptyMap()), at + k)
                } else if (x != y) {
                    edits += (at + k) to x
                }
            }
        }
        walk(draftCompact, baseCompact, emptyList())
        return edits.fold(fresh) { acc, (path, value) -> setAt(acc, path, value) }
    }

    /** Returns whether the current draft differs from [detail]'s saved config (or holds invalid number text). */
    fun isDirty(detail: ExtensionDetail?, draft: JsonObject, numberErrors: Map<String, String>): Boolean {
        if (detail == null) return false
        val keep = keepEmptyArrayFields(detail.form)
        return compact(draft, keep) != compact(detail.config, keep) || numberErrors.isNotEmpty()
    }

    /** Every dotted path rendered by the native spatial schema form (matching `ExtensionConfigRejected.field`). */
    fun drawnFieldPaths(form: List<ExtensionField>): Set<String> = buildSet {
        for (field in form) {
            when {
                field.type == "object" -> {
                    add(field.name)
                    field.fields.orEmpty().forEach { child -> add("${field.name}.${child.name}") }
                }
                else -> add(field.name)
            }
        }
    }

    /** Parses a numeric text input; returns `(JsonPrimitive?, errorKind?)` where `errorKind` is `"integer"` or `"number"`. */
    fun parseNumber(raw: String, integer: Boolean): Pair<JsonPrimitive?, String?> {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return null to null
        val parsed = trimmed.toDoubleOrNull()?.takeIf { it.isFinite() }
            ?: return null to if (integer) "integer" else "number"
        val isWhole = parsed == floor(parsed) && abs(parsed) < 1e15
        if (integer && !isWhole) return null to "integer"
        return (if (isWhole) JsonPrimitive(parsed.toLong()) else JsonPrimitive(parsed)) to null
    }

    /** Steps an integer field value by [ExtensionField.step] (default 1), clamped to `[minimum, maximum]`. */
    fun stepInteger(field: ExtensionField, current: Long?, up: Boolean): Long {
        val start = current
            ?: (field.fallback as? JsonPrimitive)?.contentOrNull?.toDoubleOrNull()?.toLong()
            ?: field.minimum?.let { ceil(it).toLong() }
            ?: 0L
        val step = (field.step ?: 1L).coerceAtLeast(1L)
        var next = if (up) {
            if (start > Long.MAX_VALUE - step) Long.MAX_VALUE else start + step
        } else {
            if (start < Long.MIN_VALUE + step) Long.MIN_VALUE else start - step
        }
        field.minimum?.let { next = maxOf(next, ceil(it).toLong()) }
        field.maximum?.let { next = minOf(next, floor(it).toLong()) }
        return next
    }

    /** Toggles one machine ID inside a `format: machine` array field; returns null when emptied. */
    fun toggleMachineSelection(selected: List<String>, machineId: String, on: Boolean): JsonArray? {
        val next = selected.filterNot { it == machineId } + listOfNotNull(machineId.takeIf { on })
        return next.takeIf { it.isNotEmpty() }?.let { JsonArray(it.map(::JsonPrimitive)) }
    }

    /** Toggles one choice inside an enum string-array field; returns null when emptied. */
    fun toggleChoiceSelection(selected: List<String>, value: String, on: Boolean): JsonArray? {
        val next = selected.filterNot { it == value } + listOfNotNull(value.takeIf { on })
        return next.takeIf { it.isNotEmpty() }?.let { JsonArray(it.map(::JsonPrimitive)) }
    }

    /** Splits comma/newline-separated string-array text into a JSON array (null when empty). */
    fun parseStringArrayInput(raw: String, uniqueItems: Boolean = false): JsonArray? {
        val items = raw.split(',', '\n', '\r', '，')
            .map(String::trim)
            .filter(String::isNotEmpty)
        val deduped = if (uniqueItems) items.distinct() else items
        return deduped.takeIf { it.isNotEmpty() }?.let { JsonArray(it.map(::JsonPrimitive)) }
    }

    /** Credential-redacted, surrogate-safe user-facing error message. */
    fun redactError(err: Throwable, languageTag: String): String {
        val raw = SpatialErrorFormatting.formatUserFacingError(err, languageTag)
        val redacted = ShareRedact.stripHubCredentialsInText(raw).trim()
        return SpatialKnowledgeWriteModel.truncateSurrogateSafe(redacted, 320)
    }

    /** Builds rich Demo-mode [ExtensionDetail] fixtures aligned with [SpatialParityCodecs.demoExtensions]. */
    fun demoDetail(id: String, baseExt: HubExtension? = null): ExtensionDetail {
        val fallbackExt = baseExt ?: SpatialParityCodecs.demoExtensions().firstOrNull { it.id == id }
            ?: HubExtension(id = id, name = id, kind = "tools", status = "stopped", enabled = true)
        return when (id) {
            "voice-realtime" -> ExtensionDetail(
                extension = fallbackExt.copy(
                    nodes = listOf(
                        ExtensionNodeState(machineId = "mac-studio", version = "1.4.2", state = "running"),
                        ExtensionNodeState(machineId = "mbp-16", version = "1.4.2", state = "running"),
                    ),
                ),
                publisher = "Persona Core",
                origin = "builtin",
                readOnly = true,
                permissions = listOf(
                    ExtensionPermission("voice.stream", "Stream headset audio", "Forwards microphone PCM frames to the Persona server."),
                    ExtensionPermission("nodes.status", "Inspect connected computers", "Reads online voice worker status across paired nodes."),
                ),
                contributions = listOf(
                    ExtensionContribution(point = "voice", id = "stt", title = "Realtime Dictation", enabled = true, canDisable = false),
                    ExtensionContribution(point = "voice", id = "dictation", title = "Spatial Voice Orb", enabled = true, canDisable = false),
                ),
            )
            "feishu-connector" -> ExtensionDetail(
                extension = fallbackExt.copy(
                    autoUpgrade = true,
                    market = "official",
                ),
                publisher = "Persona Official",
                homepage = "https://persona.example.test/extensions/feishu",
                origin = "market:official/feishu-connector",
                readOnly = false,
                revision = "demo-rev-feishu-1",
                form = listOf(
                    ExtensionField(
                        name = "sync_interval_minutes",
                        type = "integer",
                        title = "Sync interval (minutes)",
                        description = "How often the Persona server polls team channels.",
                        default = JsonPrimitive(5),
                        minimum = 1.0,
                        maximum = 60.0,
                        step = 5L,
                    ),
                    ExtensionField(
                        name = "digest_mode",
                        type = "string",
                        title = "Digest mode",
                        default = JsonPrimitive("compact"),
                        enum = listOf(
                            ExtensionChoice(JsonPrimitive("compact"), "Compact"),
                            ExtensionChoice(JsonPrimitive("detailed"), "Detailed"),
                            ExtensionChoice(JsonPrimitive("mentions"), "Mentions only"),
                        ),
                    ),
                    ExtensionField(
                        name = "auto_reply_drafts",
                        type = "boolean",
                        title = "Auto-prepare reply drafts",
                        description = "Drafts suggested replies for high-priority inbox threads.",
                        default = JsonPrimitive(false),
                        confirm = "Allow this extension to prepare suggested reply drafts automatically?",
                    ),
                    ExtensionField(
                        name = "worker_machines",
                        type = "array",
                        title = "Sync computers",
                        description = "Computers allowed to run local calendar indexing.",
                        items = ExtensionItems(type = "string", format = "machine"),
                    ),
                    ExtensionField(
                        name = "proxy",
                        type = "object",
                        title = "Network proxy",
                        fields = listOf(
                            ExtensionField(name = "host", type = "string", title = "Proxy host", format = "hostname"),
                            ExtensionField(name = "port", type = "integer", title = "Port", minimum = 1.0, maximum = 65535.0),
                        ),
                    ),
                ),
                config = buildJsonObject {
                    put("sync_interval_minutes", 5)
                    put("digest_mode", "compact")
                    put("auto_reply_drafts", false)
                },
                secrets = listOf(
                    ExtensionSecret(
                        name = "app_secret",
                        title = "App Secret",
                        description = "Write-only credential used to sign tenant API requests.",
                        required = true,
                        set = true,
                        hint = "7f2a",
                    ),
                    ExtensionSecret(
                        name = "webhook_token",
                        title = "Webhook Verification Token",
                        description = "Optional token for inbound event signature verification.",
                        required = false,
                        set = false,
                    ),
                ),
                permissions = listOf(
                    ExtensionPermission("inbox.write", "Deliver inbox items", "Publishes incoming messages into your Persona Inbox."),
                    ExtensionPermission("network.egress", "Outbound HTTPS", "Connects to configured Feishu API endpoints."),
                ),
                contributions = listOf(
                    ExtensionContribution(point = "connectors", id = "inbox", title = "Team Inbox Sync", enabled = true, canDisable = true),
                    ExtensionContribution(point = "connectors", id = "calendar", title = "Calendar Summary", enabled = true, canDisable = true),
                    ExtensionContribution(point = "schedules", id = "morning-digest", title = "Morning Digest", enabled = true, canDisable = true),
                ),
                schedules = listOf(
                    ExtensionScheduleView(
                        id = ExtensionScheduleID("morning-digest"),
                        title = "Morning Digest",
                        rule = ExtensionScheduleRule(),
                        ruleText = "Every day at 08:30",
                        durable = true,
                        state = ExtensionScheduleState.On,
                        nextText = "Next: Mon, Dec 21, 08:30 GMT+8",
                        lastRun = ExtensionScheduleRun(statusText = "Succeeded · 2h ago"),
                    ),
                ),
                handoffRules = listOf(
                    HandoffRule(
                        id = "hr-demo-1",
                        reference = "feishu-tenant-token",
                        launcher = "claude",
                        machine = "mac-studio",
                        at = "2026-12-18T10:15:00Z",
                    ),
                ),
            )
            "github-connector" -> ExtensionDetail(
                extension = fallbackExt.copy(
                    autoUpgrade = false,
                    market = "official",
                ),
                publisher = "Persona Official",
                origin = "market:official/github-connector",
                readOnly = false,
                revision = "demo-rev-github-1",
                form = listOf(
                    ExtensionField(
                        name = "org_allowlist",
                        type = "array",
                        title = "Organizations",
                        description = "Comma-separated organizations to track.",
                        items = ExtensionItems(type = "string"),
                        uniqueItems = true,
                    ),
                    ExtensionField(
                        name = "poll_seconds",
                        type = "integer",
                        title = "Poll interval (seconds)",
                        default = JsonPrimitive(60),
                        minimum = 15.0,
                        maximum = 3600.0,
                        step = 15L,
                    ),
                ),
                config = buildJsonObject {
                    put("poll_seconds", 60)
                },
                secrets = listOf(
                    ExtensionSecret(
                        name = "github_token",
                        title = "Personal Access Token",
                        description = "Required read-only token for pull requests and check runs.",
                        required = true,
                        set = false,
                    ),
                ),
                permissions = listOf(
                    ExtensionPermission("github.read", "Read pull requests & checks", "Tracks CI status and review comments."),
                ),
                depends = listOf(
                    ExtensionDependency(id = "feishu-connector", name = "Feishu Connector", state = "ok", installed = "2.1.0"),
                ),
                contributions = listOf(
                    ExtensionContribution(point = "connectors", id = "github-pr", title = "PR Review Feed", enabled = true, canDisable = true),
                ),
            )
            else -> ExtensionDetail(
                extension = fallbackExt.copy(
                    autoUpgrade = false,
                    autoUpgradePaused = if (fallbackExt.enabled == false) "disabled" else null,
                    market = "community",
                ),
                publisher = "Community",
                origin = "market:community/$id",
                readOnly = false,
                revision = "demo-rev-$id-1",
                form = listOf(
                    ExtensionField(
                        name = "vault_path",
                        type = "string",
                        title = "Vault path",
                        description = "Relative or absolute directory to index into the Knowledge base.",
                    ),
                    ExtensionField(
                        name = "watch_changes",
                        type = "boolean",
                        title = "Watch filesystem changes",
                        default = JsonPrimitive(true),
                    ),
                ),
                config = buildJsonObject {
                    put("vault_path", "~/Notes")
                    put("watch_changes", true)
                },
                permissions = listOf(
                    ExtensionPermission("kb.write", "Write knowledge docs", "Indexes markdown notes into Docs entries."),
                ),
                contributions = listOf(
                    ExtensionContribution(point = "knowledge", id = "markdown-index", title = "Markdown Indexer", enabled = false, canDisable = true),
                ),
            )
        }
    }
}

/**
 * Coordinates Wave 33 Native Extensions Manager operations against [ExtensionManagement]
 * (`HttpExtensionManagement`) with strict `hubGen`/connection/seq fencing, split read/write lanes,
 * `finally` lock-release guarantees, `409 has_dependents` cascade confirmation, `409 settings_moved`
 * 3-way draft rebasing, write-only secret handling, and stateful Demo mode parity.
 */
internal class SpatialExtensionsCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val activeExtensionManagementLocked: () -> ExtensionManagement?,
    private val onRequestExtensionsListRefresh: (Long) -> Unit = {},
    private val apiProvider: ((Long) -> ExtensionManagement?)? = null,
) {
    private var detailJob: Job? = null
    private var detailSeq: Long = 0L
    private var writeJob: Job? = null
    private var writeSeq: Long = 0L
    private var globalAutoReadJob: Job? = null
    private var globalAutoReadSeq: Long = 0L
    private var globalAutoWriteJob: Job? = null
    private var globalAutoWriteSeq: Long = 0L
    private var keyedOpSeq: Long = 0L
    private val contributionJobs = mutableMapOf<String, Job>()
    private val contributionSeqs = mutableMapOf<String, Long>()
    private val secretJobs = mutableMapOf<String, Job>()
    private val secretSeqs = mutableMapOf<String, Long>()
    private val handoffJobs = mutableMapOf<String, Job>()
    private val handoffSeqs = mutableMapOf<String, Long>()

    // Stateful in-memory overlay for Demo mode.
    private val demoDetailsById = mutableMapOf<String, ExtensionDetail>()
    private var demoGlobalAutoUpgrades: Boolean = true
    private var demoRevCounter: Int = 2

    /** Cancels all in-flight jobs and clears Demo overlays on hub teardown; caller MUST hold [hubStorageLock]. */
    fun clearLocked() {
        cancelExtensionScopedJobsLocked()
        globalAutoReadJob?.cancel(); globalAutoReadJob = null; globalAutoReadSeq++
        globalAutoWriteJob?.cancel(); globalAutoWriteJob = null; globalAutoWriteSeq++
        demoDetailsById.clear()
        demoGlobalAutoUpgrades = true
        demoRevCounter = 2
    }

    private fun cancelExtensionScopedJobsLocked() {
        detailJob?.cancel(); detailJob = null; detailSeq++
        writeJob?.cancel(); writeJob = null; writeSeq++
        keyedOpSeq++
        contributionJobs.values.forEach { it.cancel() }; contributionJobs.clear(); contributionSeqs.clear()
        secretJobs.values.forEach { it.cancel() }; secretJobs.clear(); secretSeqs.clear()
        handoffJobs.values.forEach { it.cancel() }; handoffJobs.clear(); handoffSeqs.clear()
    }

    private fun activeApiLocked(hubGen: Long): ExtensionManagement? {
        apiProvider?.let { return it(hubGen) }
        return activeExtensionManagementLocked()
    }

    private fun isDemoLocked(): Boolean =
        activeDemoHubLocked() != null && activeLiveConnectionLocked() == null && apiProvider == null

    private fun hasActiveExtensionMutationLocked(): Boolean {
        val ext = state.value.extensions
        return ext.mutatingExtension ||
            ext.savingConfig ||
            ext.mutatingContributionKeys.isNotEmpty() ||
            ext.mutatingSecretNames.isNotEmpty() ||
            ext.removingHandoffIds.isNotEmpty() ||
            writeJob?.isActive == true ||
            contributionJobs.values.any { it.isActive } ||
            secretJobs.values.any { it.isActive } ||
            handoffJobs.values.any { it.isActive }
    }

    fun dismissFeedback(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(extensions = it.extensions.copy(feedback = null)) }
        }
    }

    fun dismissCascadePrompt(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(extensions = it.extensions.copy(pendingCascade = null)) }
        }
    }

    // ---- Hub-wide Auto-Upgrade Toggle (split read/write lanes) ----

    fun refreshGlobalAutoUpgrades(expectedHubGen: Long? = null) {
        val hubGen: Long
        val readSeq: Long
        val writeSeqSnap: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.extensions.togglingGlobalAutoUpgrades || globalAutoWriteJob?.isActive == true) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            globalAutoReadJob?.cancel()
            readSeq = ++globalAutoReadSeq
            writeSeqSnap = globalAutoWriteSeq
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (
                    currentGenLocked() != hubGen ||
                    globalAutoReadSeq != readSeq ||
                    globalAutoWriteSeq != writeSeqSnap ||
                    state.value.extensions.togglingGlobalAutoUpgrades
                ) {
                    return
                }
                state.update {
                    it.copy(
                        extensions = it.extensions.copy(
                            globalAutoUpgradesSupported = true,
                            globalAutoUpgradesLoaded = true,
                            globalAutoUpgrades = demoGlobalAutoUpgrades,
                        ),
                    )
                }
            }
            return
        }

        if (api == null) return

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching { api.autoUpgrades() }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (
                    currentGenLocked() != hubGen ||
                    activeLiveConnectionLocked() !== connection ||
                    globalAutoReadSeq != readSeq ||
                    globalAutoWriteSeq != writeSeqSnap ||
                    state.value.extensions.togglingGlobalAutoUpgrades
                ) {
                    return@launch
                }
                globalAutoReadJob = null
                result.onSuccess { auto ->
                    state.update {
                        it.copy(
                            extensions = it.extensions.copy(
                                globalAutoUpgradesSupported = auto != null,
                                globalAutoUpgradesLoaded = true,
                                globalAutoUpgrades = auto,
                            ),
                        )
                    }
                }.onFailure { failure ->
                    if (isRouteUnsupported(failure)) {
                        state.update {
                            it.copy(
                                extensions = it.extensions.copy(
                                    globalAutoUpgradesSupported = false,
                                    globalAutoUpgradesLoaded = true,
                                    globalAutoUpgrades = null,
                                ),
                            )
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (
                currentGenLocked() == hubGen &&
                activeLiveConnectionLocked() === connection &&
                globalAutoReadSeq == readSeq &&
                globalAutoWriteSeq == writeSeqSnap &&
                !state.value.extensions.togglingGlobalAutoUpgrades
            ) {
                if (job.isActive) globalAutoReadJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun setGlobalAutoUpgrades(auto: Boolean, expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.extensions.togglingGlobalAutoUpgrades || globalAutoWriteJob?.isActive == true) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            globalAutoReadJob?.cancel(); globalAutoReadJob = null; globalAutoReadSeq++
            globalAutoWriteJob?.cancel()
            seq = ++globalAutoWriteSeq
            state.update {
                it.copy(
                    extensions = it.extensions.copy(
                        togglingGlobalAutoUpgrades = true,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || globalAutoWriteSeq != seq) return
                demoGlobalAutoUpgrades = auto
                state.update {
                    it.copy(
                        extensions = it.extensions.copy(
                            globalAutoUpgradesSupported = true,
                            globalAutoUpgradesLoaded = true,
                            globalAutoUpgrades = auto,
                            togglingGlobalAutoUpgrades = false,
                            feedback = SpatialExtensionFeedback(noticeKind = SpatialExtensionNoticeKind.GlobalAutoUpgradeSaved),
                        ),
                    )
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && globalAutoWriteSeq == seq) {
                    state.update { it.copy(extensions = it.extensions.copy(togglingGlobalAutoUpgrades = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val result = runCatching { api.setAutoUpgrades(auto) }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || globalAutoWriteSeq != seq) {
                        return@launch
                    }
                    globalAutoWriteJob = null
                    result.onSuccess { confirmed ->
                        state.update {
                            it.copy(
                                extensions = it.extensions.copy(
                                    globalAutoUpgradesSupported = true,
                                    globalAutoUpgradesLoaded = true,
                                    globalAutoUpgrades = confirmed,
                                    togglingGlobalAutoUpgrades = false,
                                    feedback = SpatialExtensionFeedback(noticeKind = SpatialExtensionNoticeKind.GlobalAutoUpgradeSaved),
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                extensions = current.extensions.copy(
                                    globalAutoUpgradesSupported = current.extensions.globalAutoUpgradesSupported && !unsupported,
                                    globalAutoUpgrades = if (unsupported) null else current.extensions.globalAutoUpgrades,
                                    togglingGlobalAutoUpgrades = false,
                                    feedback = SpatialExtensionFeedback(
                                        noticeKind = if (unsupported) SpatialExtensionNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && globalAutoWriteSeq == seq) {
                        globalAutoWriteJob = null
                        if (state.value.extensions.togglingGlobalAutoUpgrades) {
                            state.update { it.copy(extensions = it.extensions.copy(togglingGlobalAutoUpgrades = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && globalAutoWriteSeq == seq) {
                if (job.isActive) globalAutoWriteJob = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Open / Reload / Close Detail ----

    fun openExtension(id: String, expectedHubGen: Long? = null) {
        val cleanId = id.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val sameExt = state.value.extensions.selectedExtensionId == cleanId
            if (sameExt && hasActiveExtensionMutationLocked()) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            if (!sameExt) {
                cancelExtensionScopedJobsLocked()
            } else {
                detailJob?.cancel(); detailJob = null
            }
            seq = ++detailSeq
            state.update { current ->
                current.copy(
                    extensions = current.extensions.copy(
                        selectedExtensionId = cleanId,
                        selectedDetail = if (sameExt) current.extensions.selectedDetail else null,
                        detailLoading = true,
                        detailError = null,
                        draftConfig = if (sameExt) current.extensions.draftConfig else JsonObject(emptyMap()),
                        numberInputs = if (sameExt) current.extensions.numberInputs else emptyMap(),
                        numberErrors = if (sameExt) current.extensions.numberErrors else emptyMap(),
                        fieldErrors = emptyMap(),
                        configConflict = if (sameExt) current.extensions.configConflict else null,
                        pendingCascade = if (sameExt) current.extensions.pendingCascade else null,
                        mutatingExtension = if (sameExt) current.extensions.mutatingExtension else false,
                        savingConfig = if (sameExt) current.extensions.savingConfig else false,
                        mutatingContributionKeys = if (sameExt) current.extensions.mutatingContributionKeys else emptySet(),
                        mutatingSecretNames = if (sameExt) current.extensions.mutatingSecretNames else emptySet(),
                        removingHandoffIds = if (sameExt) current.extensions.removingHandoffIds else emptySet(),
                        feedback = if (sameExt) current.extensions.feedback else null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (
                    currentGenLocked() != hubGen ||
                    detailSeq != seq ||
                    state.value.extensions.selectedExtensionId != cleanId ||
                    hasActiveExtensionMutationLocked()
                ) {
                    return
                }
                val detail = demoDetailForLocked(cleanId)
                applyLoadedDetailLocked(cleanId, detail)
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && detailSeq == seq) {
                    state.update { it.copy(extensions = it.extensions.copy(detailLoading = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val result = runCatching { api.extension(cleanId) }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (
                        currentGenLocked() != hubGen ||
                        activeLiveConnectionLocked() !== connection ||
                        detailSeq != seq ||
                        state.value.extensions.selectedExtensionId != cleanId ||
                        hasActiveExtensionMutationLocked()
                    ) {
                        return@launch
                    }
                    detailJob = null
                    result.onSuccess { detail ->
                        applyLoadedDetailLocked(cleanId, detail)
                    }.onFailure { failure ->
                        state.update { current ->
                            if (current.extensions.selectedExtensionId != cleanId) return@update current
                            current.copy(
                                extensions = current.extensions.copy(
                                    detailLoading = false,
                                    detailError = SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (
                        currentGenLocked() == hubGen &&
                        activeLiveConnectionLocked() === connection &&
                        detailSeq == seq
                    ) {
                        detailJob = null
                        if (state.value.extensions.detailLoading && state.value.extensions.selectedExtensionId == cleanId) {
                            state.update { it.copy(extensions = it.extensions.copy(detailLoading = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (
                currentGenLocked() == hubGen &&
                activeLiveConnectionLocked() === connection &&
                detailSeq == seq &&
                state.value.extensions.selectedExtensionId == cleanId &&
                !hasActiveExtensionMutationLocked()
            ) {
                if (job.isActive) detailJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun reloadSelectedExtension(expectedHubGen: Long? = null) {
        val selectedId = synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            if (hasActiveExtensionMutationLocked()) return
            state.value.extensions.selectedExtensionId
        } ?: return
        openExtension(selectedId, expectedHubGen = expectedHubGen)
    }

    fun closeExtension(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            cancelExtensionScopedJobsLocked()
            state.update { current ->
                current.copy(
                    extensions = current.extensions.copy(
                        selectedExtensionId = null,
                        selectedDetail = null,
                        detailLoading = false,
                        detailError = null,
                        draftConfig = JsonObject(emptyMap()),
                        numberInputs = emptyMap(),
                        numberErrors = emptyMap(),
                        fieldErrors = emptyMap(),
                        configConflict = null,
                        pendingCascade = null,
                        mutatingExtension = false,
                        savingConfig = false,
                        mutatingContributionKeys = emptySet(),
                        mutatingSecretNames = emptySet(),
                        removingHandoffIds = emptySet(),
                        feedback = null,
                    ),
                )
            }
        }
    }

    // ---- Enable / Disable (with 409 has_dependents & pack member confirmation) ----

    fun requestSetEnabled(
        id: String,
        enabled: Boolean,
        cascade: Boolean = false,
        packConfirmed: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = id.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            val detail = extState.selectedDetail ?: return
            if (detail.readOnly || hasActiveExtensionMutationLocked()) return
            // Pack confirmation before hitting wire when turning off a pack whose members follow it.
            // Confirming the pack prompt sends packConfirmed=true with cascade=false so the hub can still
            // raise 409 has_dependents if unrelated extensions depend on the pack or its members.
            if (!enabled && !cascade && !packConfirmed && detail.packMembersFollow && detail.packOn.isNotEmpty()) {
                state.update {
                    it.copy(
                        extensions = it.extensions.copy(
                            pendingCascade = SpatialExtensionCascadePrompt(
                                extensionId = cleanId,
                                extensionName = detail.extension.name.ifBlank { cleanId },
                                dependents = detail.packOn,
                                isPack = true,
                            ),
                            feedback = null,
                        ),
                    )
                }
                return
            }
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            detailJob?.cancel(); detailJob = null; detailSeq++
            writeJob?.cancel()
            seq = ++writeSeq
            state.update {
                it.copy(
                    extensions = it.extensions.copy(
                        detailLoading = false,
                        mutatingExtension = true,
                        pendingCascade = if (cascade || packConfirmed) null else it.extensions.pendingCascade,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || writeSeq != seq || state.value.extensions.selectedExtensionId != cleanId) return
                val detail = demoDetailForLocked(cleanId)
                // Demo cascade scenario: feishu-connector is depended on by github-connector while not disabled.
                if (!enabled && !cascade && cleanId == "feishu-connector") {
                    val github = demoDetailForLocked("github-connector")
                    if (github.extension.status != "disabled") {
                        state.update {
                            it.copy(
                                extensions = it.extensions.copy(
                                    mutatingExtension = false,
                                    pendingCascade = SpatialExtensionCascadePrompt(
                                        extensionId = cleanId,
                                        extensionName = detail.extension.name.ifBlank { cleanId },
                                        dependents = listOf(
                                            ExtensionDependent(
                                                id = github.extension.id,
                                                name = github.extension.name,
                                            ),
                                        ),
                                        isPack = false,
                                    ),
                                ),
                            )
                        }
                        return
                    }
                }
                val hasMissingRequiredSecret = detail.secrets.any { it.required == true && !it.set && it.reference == null }
                val nextStatus = when {
                    !enabled -> "disabled"
                    hasMissingRequiredSecret -> "needs_setup"
                    else -> "running"
                }
                val updated = detail.copy(
                    extension = detail.extension.copy(
                        enabled = enabled,
                        status = nextStatus,
                        autoUpgradePaused = if (!enabled && detail.extension.autoUpgrade != null) "disabled" else null,
                    ),
                )
                demoDetailsById[cleanId] = updated
                if (!enabled && cascade && cleanId == "feishu-connector") {
                    val dep = demoDetailForLocked("github-connector")
                    val disabledDep = dep.copy(
                        extension = dep.extension.copy(
                            enabled = false,
                            status = "disabled",
                            autoUpgradePaused = if (dep.extension.autoUpgrade != null) "disabled" else null,
                        ),
                    )
                    demoDetailsById["github-connector"] = disabledDep
                    syncExtensionInParityListLocked(disabledDep.extension)
                }
                val notice = when {
                    enabled -> SpatialExtensionNoticeKind.Enabled
                    cascade -> SpatialExtensionNoticeKind.CascadeDisabled
                    else -> SpatialExtensionNoticeKind.Disabled
                }
                applyMutatedDetailLocked(cleanId, updated, notice = notice, clearSaving = false, clearCascade = true)
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && writeSeq == seq) {
                    state.update { it.copy(extensions = it.extensions.copy(mutatingExtension = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val result = runCatching { api.setEnabled(cleanId, enabled, cascade) }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                var shouldRefreshList = false
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || writeSeq != seq) {
                        return@launch
                    }
                    writeJob = null
                    result.onSuccess { updated ->
                        val notice = when {
                            enabled -> SpatialExtensionNoticeKind.Enabled
                            cascade -> SpatialExtensionNoticeKind.CascadeDisabled
                            else -> SpatialExtensionNoticeKind.Disabled
                        }
                        applyMutatedDetailLocked(cleanId, updated, notice = notice, clearSaving = false, clearCascade = true)
                        shouldRefreshList = cascade || updated.packMembersFollow
                    }.onFailure { failure ->
                        if (failure is ExtensionHasDependents) {
                            state.update { current ->
                                val name = current.extensions.selectedDetail?.extension?.name?.ifBlank { null } ?: cleanId
                                current.copy(
                                    extensions = current.extensions.copy(
                                        mutatingExtension = false,
                                        pendingCascade = SpatialExtensionCascadePrompt(
                                            extensionId = cleanId,
                                            extensionName = name,
                                            dependents = failure.dependents,
                                            isPack = false,
                                        ),
                                        feedback = null,
                                    ),
                                )
                            }
                        } else {
                            state.update { current ->
                                current.copy(
                                    extensions = current.extensions.copy(
                                        mutatingExtension = false,
                                        feedback = SpatialExtensionFeedback(
                                            detail = SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                            isError = true,
                                        ),
                                    ),
                                )
                            }
                        }
                    }
                }
                if (shouldRefreshList) {
                    onRequestExtensionsListRefresh(hubGen)
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                        writeJob = null
                        if (state.value.extensions.mutatingExtension) {
                            state.update { it.copy(extensions = it.extensions.copy(mutatingExtension = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                if (job.isActive) writeJob = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Per-Extension Auto-Upgrade Toggle ----

    fun setAutoUpgrade(id: String, auto: Boolean, expectedHubGen: Long? = null) {
        val cleanId = id.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            val detail = extState.selectedDetail ?: return
            if (detail.readOnly || !detail.fromMarket || hasActiveExtensionMutationLocked()) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            detailJob?.cancel(); detailJob = null; detailSeq++
            writeJob?.cancel()
            seq = ++writeSeq
            state.update { it.copy(extensions = it.extensions.copy(detailLoading = false, mutatingExtension = true, feedback = null)) }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || writeSeq != seq || state.value.extensions.selectedExtensionId != cleanId) return
                val detail = demoDetailForLocked(cleanId)
                val updated = detail.copy(
                    extension = detail.extension.copy(
                        autoUpgrade = auto,
                        autoUpgradePaused = if (detail.extension.enabled == false) "disabled" else null,
                    ),
                )
                demoDetailsById[cleanId] = updated
                applyMutatedDetailLocked(cleanId, updated, notice = SpatialExtensionNoticeKind.AutoUpgradeSaved, clearSaving = false)
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && writeSeq == seq) {
                    state.update { it.copy(extensions = it.extensions.copy(mutatingExtension = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val result = runCatching { api.setAutoUpgrade(cleanId, auto) }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || writeSeq != seq) return@launch
                    writeJob = null
                    result.onSuccess { updated ->
                        applyMutatedDetailLocked(cleanId, updated, notice = SpatialExtensionNoticeKind.AutoUpgradeSaved, clearSaving = false)
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                extensions = current.extensions.copy(
                                    mutatingExtension = false,
                                    feedback = SpatialExtensionFeedback(
                                        noticeKind = if (unsupported) SpatialExtensionNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                        writeJob = null
                        if (state.value.extensions.mutatingExtension) {
                            state.update { it.copy(extensions = it.extensions.copy(mutatingExtension = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                if (job.isActive) writeJob = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Per-Contribution Switch ----

    fun setContribution(
        id: String,
        point: String,
        contributionId: String,
        enabled: Boolean,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = id.trim()
        val cleanPoint = point.trim()
        val cleanContrib = contributionId.trim()
        if (cleanId.isEmpty() || cleanPoint.isEmpty() || cleanContrib.isEmpty()) return
        val key = "$cleanPoint/$cleanContrib"
        val hubGen: Long
        val opSeq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            val detail = extState.selectedDetail ?: return
            if (detail.readOnly || hasActiveExtensionMutationLocked()) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            detailJob?.cancel(); detailJob = null; detailSeq++
            opSeq = ++keyedOpSeq
            contributionSeqs[key] = opSeq
            state.update {
                it.copy(
                    extensions = it.extensions.copy(
                        detailLoading = false,
                        mutatingContributionKeys = it.extensions.mutatingContributionKeys + key,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || contributionSeqs[key] != opSeq || state.value.extensions.selectedExtensionId != cleanId) return
                contributionSeqs.remove(key)
                val detail = demoDetailForLocked(cleanId)
                val updated = detail.copy(
                    contributions = detail.contributions?.map { c ->
                        if (c.point == cleanPoint && c.id == cleanContrib) c.copy(enabled = enabled) else c
                    },
                )
                demoDetailsById[cleanId] = updated
                applyMutatedDetailLocked(
                    cleanId,
                    updated,
                    notice = SpatialExtensionNoticeKind.ContributionSaved,
                    clearSaving = false,
                    clearMutating = false,
                    clearContributionKey = key,
                )
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && contributionSeqs[key] == opSeq) {
                    contributionSeqs.remove(key)
                    state.update {
                        it.copy(extensions = it.extensions.copy(mutatingContributionKeys = it.extensions.mutatingContributionKeys - key))
                    }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val result = runCatching { api.setContribution(cleanId, cleanPoint, cleanContrib, enabled) }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || contributionSeqs[key] != opSeq) return@launch
                    contributionJobs.remove(key)
                    contributionSeqs.remove(key)
                    result.onSuccess { updated ->
                        applyMutatedDetailLocked(
                            cleanId,
                            updated,
                            notice = SpatialExtensionNoticeKind.ContributionSaved,
                            clearSaving = false,
                            clearMutating = false,
                            clearContributionKey = key,
                        )
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                extensions = current.extensions.copy(
                                    mutatingContributionKeys = current.extensions.mutatingContributionKeys - key,
                                    feedback = SpatialExtensionFeedback(
                                        noticeKind = if (unsupported) SpatialExtensionNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && contributionSeqs[key] == opSeq) {
                        contributionJobs.remove(key)
                        contributionSeqs.remove(key)
                        if (key in state.value.extensions.mutatingContributionKeys) {
                            state.update {
                                it.copy(
                                    extensions = it.extensions.copy(
                                        mutatingContributionKeys = it.extensions.mutatingContributionKeys - key,
                                    ),
                                )
                            }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && contributionSeqs[key] == opSeq) {
                if (job.isActive) contributionJobs[key] = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Schema-Driven Configuration Draft & Save (`expectedRevision`, 400 field error, 409 settings_moved) ----

    fun updateDraftField(path: List<String>, value: JsonElement?, expectedHubGen: Long? = null) {
        if (path.isEmpty()) return
        val dotted = SpatialExtensionsModel.fieldPath(path)
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val detail = state.value.extensions.selectedDetail ?: return
            if (detail.readOnly) return
            state.update { current ->
                current.copy(
                    extensions = current.extensions.copy(
                        draftConfig = SpatialExtensionsModel.setAt(current.extensions.draftConfig, path, value),
                        fieldErrors = current.extensions.fieldErrors - dotted,
                        numberInputs = current.extensions.numberInputs - dotted,
                        numberErrors = current.extensions.numberErrors - dotted,
                    ),
                )
            }
        }
    }

    fun updateDraftNumber(path: List<String>, rawText: String, integer: Boolean, expectedHubGen: Long? = null) {
        if (path.isEmpty()) return
        val dotted = SpatialExtensionsModel.fieldPath(path)
        val (primitive, errorKind) = SpatialExtensionsModel.parseNumber(rawText, integer)
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val detail = state.value.extensions.selectedDetail ?: return
            if (detail.readOnly) return
            state.update { current ->
                val nextDraft = if (errorKind == null) {
                    SpatialExtensionsModel.setAt(current.extensions.draftConfig, path, primitive)
                } else {
                    current.extensions.draftConfig
                }
                current.copy(
                    extensions = current.extensions.copy(
                        draftConfig = nextDraft,
                        numberInputs = current.extensions.numberInputs + (dotted to rawText),
                        numberErrors = if (errorKind == null) {
                            current.extensions.numberErrors - dotted
                        } else {
                            current.extensions.numberErrors + (dotted to errorKind)
                        },
                        fieldErrors = current.extensions.fieldErrors - dotted,
                    ),
                )
            }
        }
    }

    fun resetDraftToSaved(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val detail = state.value.extensions.selectedDetail ?: return
            state.update { current ->
                current.copy(
                    extensions = current.extensions.copy(
                        draftConfig = detail.config,
                        numberInputs = emptyMap(),
                        numberErrors = emptyMap(),
                        fieldErrors = emptyMap(),
                    ),
                )
            }
        }
    }

    fun saveConfig(id: String, expectedHubGen: Long? = null) {
        val cleanId = id.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val detailSnapshot: ExtensionDetail
        val draftSnapshot: JsonObject
        val conflictSnapshot: SpatialExtensionConfigConflict?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            val detail = extState.selectedDetail ?: return
            if (detail.readOnly || hasActiveExtensionMutationLocked()) return
            if (extState.numberErrors.isNotEmpty()) return
            if (!SpatialExtensionsModel.isDirty(detail, extState.draftConfig, extState.numberErrors) && extState.configConflict == null) return
            detailSnapshot = detail
            draftSnapshot = extState.draftConfig
            conflictSnapshot = extState.configConflict
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            detailJob?.cancel(); detailJob = null; detailSeq++
            writeJob?.cancel()
            seq = ++writeSeq
            state.update {
                it.copy(
                    extensions = it.extensions.copy(
                        detailLoading = false,
                        savingConfig = true,
                        fieldErrors = emptyMap(),
                        feedback = null,
                    ),
                )
            }
        }

        val keepEmpty = SpatialExtensionsModel.keepEmptyArrayFields(detailSnapshot.form)
        val preserveEntries = SpatialExtensionsModel.hasComplexListFields(detailSnapshot.form)

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || writeSeq != seq || state.value.extensions.selectedExtensionId != cleanId) return
                val payload = SpatialExtensionsModel.compact(draftSnapshot, keepEmpty)
                val detail = demoDetailForLocked(cleanId)
                val updated = detail.copy(
                    config = payload,
                    revision = "demo-rev-$cleanId-${demoRevCounter++}",
                )
                demoDetailsById[cleanId] = updated
                applyMutatedDetailLocked(
                    cleanId,
                    updated,
                    notice = SpatialExtensionNoticeKind.ConfigSaved,
                    clearSaving = true,
                    clearMutating = false,
                    savedConfig = true,
                )
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && writeSeq == seq) {
                    state.update { it.copy(extensions = it.extensions.copy(savingConfig = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                // If recovering from a 409 conflict without a server snapshot, fetch fresh base & rebase first.
                var effectiveDraft = draftSnapshot
                var latestBaseConfig = conflictSnapshot?.latestConfig ?: detailSnapshot.config
                var effectiveRevision = conflictSnapshot?.latestRevision ?: detailSnapshot.revision
                if (conflictSnapshot != null && !conflictSnapshot.latestLoaded) {
                    val freshResult = runCatching { api.extension(cleanId) }
                    val freshErr = freshResult.exceptionOrNull()
                    if (freshErr is CancellationException) throw freshErr
                    val fresh = freshResult.getOrElse { failure ->
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                                writeJob = null
                                state.update { current ->
                                    current.copy(
                                        extensions = current.extensions.copy(
                                            savingConfig = false,
                                            feedback = SpatialExtensionFeedback(
                                                detail = SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                        }
                        return@launch
                    }
                    effectiveDraft = SpatialExtensionsModel.rebase(
                        base = detailSnapshot.config,
                        draft = draftSnapshot,
                        fresh = fresh.config,
                        keepEmptyArrays = keepEmpty,
                    )
                    latestBaseConfig = fresh.config
                    effectiveRevision = fresh.revision
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || writeSeq != seq) return@launch
                        state.update { current ->
                            current.copy(
                                extensions = current.extensions.copy(
                                    selectedDetail = fresh,
                                    draftConfig = effectiveDraft,
                                    numberInputs = emptyMap(),
                                    configConflict = SpatialExtensionConfigConflict(
                                        extensionId = cleanId,
                                        latestRevision = fresh.revision,
                                        latestConfig = fresh.config,
                                        latestLoaded = true,
                                        immediatePath = conflictSnapshot.immediatePath,
                                        immediateValue = conflictSnapshot.immediateValue,
                                    ),
                                ),
                            )
                        }
                    }
                }

                val immediatePath = conflictSnapshot?.immediatePath
                val payload = if (immediatePath != null) {
                    SpatialExtensionsModel.compact(
                        SpatialExtensionsModel.setAt(latestBaseConfig, immediatePath, conflictSnapshot.immediateValue),
                        keepEmpty,
                    )
                } else {
                    SpatialExtensionsModel.compact(effectiveDraft, keepEmpty)
                }
                val result = runCatching {
                    if (preserveEntries || immediatePath != null) {
                        api.setConfigPreservingEntries(cleanId, payload, effectiveRevision)
                    } else {
                        api.setConfig(cleanId, payload, effectiveRevision)
                    }
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || writeSeq != seq) return@launch
                    writeJob = null
                    result.onSuccess { updated ->
                        if (immediatePath != null) {
                            applyImmediateFieldSavedLocked(cleanId, immediatePath, updated, keepEmpty)
                        } else {
                            applyMutatedDetailLocked(
                                cleanId,
                                updated,
                                notice = SpatialExtensionNoticeKind.ConfigSaved,
                                clearSaving = true,
                                clearMutating = false,
                                savedConfig = true,
                            )
                        }
                    }.onFailure { failure ->
                        when (failure) {
                            is ExtensionConfigRejected -> {
                                val drawn = SpatialExtensionsModel.drawnFieldPaths(
                                    state.value.extensions.selectedDetail?.form ?: detailSnapshot.form,
                                )
                                val reason = SpatialExtensionsModel.redactError(failure, state.value.selectedLanguageTag)
                                state.update { current ->
                                    if (failure.field.isNotBlank() && failure.field in drawn) {
                                        current.copy(
                                            extensions = current.extensions.copy(
                                                savingConfig = false,
                                                fieldErrors = mapOf(failure.field to reason),
                                                feedback = null,
                                            ),
                                        )
                                    } else {
                                        val msg = listOf(failure.field, reason).filter(String::isNotBlank).joinToString(": ")
                                        current.copy(
                                            extensions = current.extensions.copy(
                                                savingConfig = false,
                                                fieldErrors = emptyMap(),
                                                feedback = SpatialExtensionFeedback(detail = msg, isError = true),
                                            ),
                                        )
                                    }
                                }
                            }
                            is ExtensionSettingsMoved -> {
                                val remoteConfig = failure.currentConfig
                                val remoteRevision = failure.currentRevision
                                val latestLoaded = remoteConfig != null && remoteRevision != null
                                state.update { current ->
                                    val prevDetail = current.extensions.selectedDetail ?: detailSnapshot
                                    val nextDetail = if (remoteConfig != null) {
                                        prevDetail.copy(
                                            config = remoteConfig,
                                            revision = remoteRevision ?: prevDetail.revision,
                                        )
                                    } else {
                                        prevDetail
                                    }
                                    val nextDraft = if (remoteConfig != null) {
                                        SpatialExtensionsModel.rebase(
                                            base = prevDetail.config,
                                            draft = current.extensions.draftConfig,
                                            fresh = remoteConfig,
                                            keepEmptyArrays = keepEmpty,
                                        )
                                    } else {
                                        current.extensions.draftConfig
                                    }
                                    current.copy(
                                        extensions = current.extensions.copy(
                                            selectedDetail = nextDetail,
                                            draftConfig = nextDraft,
                                            numberInputs = if (remoteConfig != null) emptyMap() else current.extensions.numberInputs,
                                            savingConfig = false,
                                            fieldErrors = emptyMap(),
                                            configConflict = SpatialExtensionConfigConflict(
                                                extensionId = cleanId,
                                                latestRevision = remoteRevision,
                                                latestConfig = remoteConfig,
                                                latestLoaded = latestLoaded,
                                                immediatePath = immediatePath,
                                                immediateValue = conflictSnapshot?.immediateValue,
                                            ),
                                            feedback = SpatialExtensionFeedback(
                                                noticeKind = SpatialExtensionNoticeKind.ConfigConflict,
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                            else -> {
                                state.update { current ->
                                    current.copy(
                                        extensions = current.extensions.copy(
                                            savingConfig = false,
                                            feedback = SpatialExtensionFeedback(
                                                detail = SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                        writeJob = null
                        if (state.value.extensions.savingConfig) {
                            state.update { it.copy(extensions = it.extensions.copy(savingConfig = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                if (job.isActive) writeJob = job
            } else {
                job.cancel()
            }
        }
    }

    /**
     * Immediately persists a single machine-list switch change via `setConfigPreservingEntries`
     * (`docs/extensions/extensions.md` machine-list immediate save), preserving any unrelated
     * unsaved draft edits and rolling back only [path] if the server rejects the change.
     */
    fun saveConfigFieldImmediately(
        id: String,
        path: List<String>,
        value: JsonElement?,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = id.trim()
        if (cleanId.isEmpty() || path.isEmpty()) return
        val dotted = SpatialExtensionsModel.fieldPath(path)
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val detailSnapshot: ExtensionDetail
        val conflictSnapshot: SpatialExtensionConfigConflict?
        val rollbackValue: JsonElement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            val detail = extState.selectedDetail ?: return
            if (detail.readOnly || hasActiveExtensionMutationLocked()) return
            detailSnapshot = detail
            conflictSnapshot = extState.configConflict
            rollbackValue = SpatialExtensionsModel.valueAt(extState.draftConfig, path)
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            detailJob?.cancel(); detailJob = null; detailSeq++
            writeJob?.cancel()
            seq = ++writeSeq
            state.update { current ->
                current.copy(
                    extensions = current.extensions.copy(
                        detailLoading = false,
                        draftConfig = SpatialExtensionsModel.setAt(current.extensions.draftConfig, path, value),
                        fieldErrors = current.extensions.fieldErrors - dotted,
                        savingConfig = true,
                        feedback = null,
                    ),
                )
            }
        }

        val keepEmpty = SpatialExtensionsModel.keepEmptyArrayFields(detailSnapshot.form)

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || writeSeq != seq || state.value.extensions.selectedExtensionId != cleanId) return
                val detail = demoDetailForLocked(cleanId)
                val nextServerConfig = SpatialExtensionsModel.compact(
                    SpatialExtensionsModel.setAt(detail.config, path, value),
                    keepEmpty,
                )
                val updated = detail.copy(
                    config = nextServerConfig,
                    revision = "demo-rev-$cleanId-${demoRevCounter++}",
                )
                demoDetailsById[cleanId] = updated
                applyImmediateFieldSavedLocked(cleanId, path, updated, keepEmpty)
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && writeSeq == seq) {
                    state.update { current ->
                        current.copy(
                            extensions = current.extensions.copy(
                                draftConfig = SpatialExtensionsModel.setAt(current.extensions.draftConfig, path, rollbackValue),
                                savingConfig = false,
                            ),
                        )
                    }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                var savedBase = conflictSnapshot?.latestConfig ?: detailSnapshot.config
                var expectedRevision = conflictSnapshot?.latestRevision ?: detailSnapshot.revision
                if (conflictSnapshot != null && !conflictSnapshot.latestLoaded) {
                    val freshResult = runCatching { api.extension(cleanId) }
                    val freshErr = freshResult.exceptionOrNull()
                    if (freshErr is CancellationException) throw freshErr
                    val fresh = freshResult.getOrElse { failure ->
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                                writeJob = null
                                state.update { current ->
                                    current.copy(
                                        extensions = current.extensions.copy(
                                            draftConfig = SpatialExtensionsModel.setAt(current.extensions.draftConfig, path, rollbackValue),
                                            savingConfig = false,
                                            feedback = SpatialExtensionFeedback(
                                                detail = SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                        }
                        return@launch
                    }
                    savedBase = fresh.config
                    expectedRevision = fresh.revision
                }

                val payload = SpatialExtensionsModel.compact(
                    SpatialExtensionsModel.setAt(savedBase, path, value),
                    keepEmpty,
                )
                val result = runCatching { api.setConfigPreservingEntries(cleanId, payload, expectedRevision) }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || writeSeq != seq) return@launch
                    writeJob = null
                    result.onSuccess { updated ->
                        applyImmediateFieldSavedLocked(cleanId, path, updated, keepEmpty)
                    }.onFailure { failure ->
                        if (failure is ExtensionSettingsMoved) {
                            val remoteConfig = failure.currentConfig
                            val remoteRevision = failure.currentRevision
                            val latestLoaded = remoteConfig != null && remoteRevision != null
                            state.update { current ->
                                val prevDetail = current.extensions.selectedDetail ?: detailSnapshot
                                val nextDetail = if (remoteConfig != null) {
                                    prevDetail.copy(
                                        config = remoteConfig,
                                        revision = remoteRevision ?: prevDetail.revision,
                                    )
                                } else {
                                    prevDetail
                                }
                                val nextDraft = if (remoteConfig != null) {
                                    val rebased = SpatialExtensionsModel.rebase(
                                        base = prevDetail.config,
                                        draft = current.extensions.draftConfig,
                                        fresh = remoteConfig,
                                        keepEmptyArrays = keepEmpty,
                                    )
                                    SpatialExtensionsModel.setAt(rebased, path, value)
                                } else {
                                    current.extensions.draftConfig
                                }
                                current.copy(
                                    extensions = current.extensions.copy(
                                        selectedDetail = nextDetail,
                                        draftConfig = nextDraft,
                                        numberInputs = if (remoteConfig != null) {
                                            current.extensions.numberInputs.filterKeys { it in current.extensions.numberErrors }
                                        } else {
                                            current.extensions.numberInputs
                                        },
                                        savingConfig = false,
                                        fieldErrors = emptyMap(),
                                        configConflict = SpatialExtensionConfigConflict(
                                            extensionId = cleanId,
                                            latestRevision = remoteRevision,
                                            latestConfig = remoteConfig,
                                            latestLoaded = latestLoaded,
                                            immediatePath = path,
                                            immediateValue = value,
                                        ),
                                        feedback = SpatialExtensionFeedback(
                                            noticeKind = SpatialExtensionNoticeKind.ConfigConflict,
                                            isError = true,
                                        ),
                                    ),
                                )
                            }
                        } else {
                            val reason = SpatialExtensionsModel.redactError(failure, state.value.selectedLanguageTag)
                            state.update { current ->
                                current.copy(
                                    extensions = current.extensions.copy(
                                        draftConfig = SpatialExtensionsModel.setAt(current.extensions.draftConfig, path, rollbackValue),
                                        savingConfig = false,
                                        feedback = SpatialExtensionFeedback(detail = reason, isError = true),
                                    ),
                                )
                            }
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                        writeJob = null
                        if (state.value.extensions.savingConfig) {
                            state.update { current ->
                                current.copy(
                                    extensions = current.extensions.copy(
                                        draftConfig = SpatialExtensionsModel.setAt(current.extensions.draftConfig, path, rollbackValue),
                                        savingConfig = false,
                                    ),
                                )
                            }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && writeSeq == seq) {
                if (job.isActive) writeJob = job
            } else {
                job.cancel()
            }
        }
    }

    private fun applyImmediateFieldSavedLocked(
        id: String,
        path: List<String>,
        updated: ExtensionDetail,
        keepEmpty: Set<String>,
    ) {
        state.update { current ->
            val updatedParity = updatedHubParity(current.hubParity, updated.extension)
            if (current.extensions.selectedExtensionId != id) {
                return@update current.copy(
                    hubParity = updatedParity,
                    extensions = current.extensions.copy(savingConfig = false),
                )
            }
            val prev = current.extensions
            val prevDetail = prev.selectedDetail
            val confirmedAtPath = SpatialExtensionsModel.valueAt(updated.config, path)
            val rebased = if (prevDetail != null) {
                SpatialExtensionsModel.rebase(prevDetail.config, prev.draftConfig, updated.config, keepEmpty)
            } else {
                prev.draftConfig
            }
            val mergedDraft = SpatialExtensionsModel.setAt(rebased, path, confirmedAtPath)
            val keepOtherEdits = SpatialExtensionsModel.compact(mergedDraft, keepEmpty) !=
                SpatialExtensionsModel.compact(updated.config, keepEmpty) || prev.numberErrors.isNotEmpty()
            val nextDraft = if (keepOtherEdits) mergedDraft else updated.config
            val nextConflict = when {
                prev.configConflict == null -> null
                prev.configConflict.immediatePath != null -> null
                keepOtherEdits -> prev.configConflict.copy(
                    latestRevision = updated.revision,
                    latestConfig = updated.config,
                    latestLoaded = true,
                )
                else -> null
            }
            current.copy(
                hubParity = updatedParity,
                extensions = prev.copy(
                    selectedDetail = updated,
                    draftConfig = nextDraft,
                    numberInputs = if (keepOtherEdits) prev.numberInputs else emptyMap(),
                    numberErrors = if (keepOtherEdits) prev.numberErrors else emptyMap(),
                    fieldErrors = emptyMap(),
                    configConflict = nextConflict,
                    savingConfig = false,
                    configSaveEpoch = if (!keepOtherEdits) prev.configSaveEpoch + 1L else prev.configSaveEpoch,
                    feedback = SpatialExtensionFeedback(noticeKind = SpatialExtensionNoticeKind.ConfigSaved),
                ),
            )
        }
    }

    /** Discards the unsaved draft after `409 settings_moved` and loads the latest server config cleanly. */
    fun discardConflictDraftAndLoadLatest(id: String, expectedHubGen: Long? = null) {
        val cleanId = id.trim()
        if (cleanId.isEmpty()) return
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            if (state.value.extensions.selectedExtensionId != cleanId) return
            if (hasActiveExtensionMutationLocked()) return
            state.update { current ->
                current.copy(
                    extensions = current.extensions.copy(
                        configConflict = null,
                        fieldErrors = emptyMap(),
                        numberInputs = emptyMap(),
                        numberErrors = emptyMap(),
                        draftConfig = current.extensions.selectedDetail?.config ?: JsonObject(emptyMap()),
                        feedback = null,
                    ),
                )
            }
        }
        openExtension(cleanId, expectedHubGen = expectedHubGen)
    }

    // ---- Write-Only Secrets (`setSecret`, `setSecretReference`, `clearSecret`) ----

    fun setSecret(
        id: String,
        name: String,
        value: String,
        isReference: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = id.trim()
        val cleanName = name.trim()
        val cleanValue = value.trim()
        if (cleanId.isEmpty() || cleanName.isEmpty() || cleanValue.isEmpty()) return
        val hubGen: Long
        val opSeq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            val detail = extState.selectedDetail ?: return
            if (detail.readOnly || hasActiveExtensionMutationLocked()) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            detailJob?.cancel(); detailJob = null; detailSeq++
            opSeq = ++keyedOpSeq
            secretSeqs[cleanName] = opSeq
            state.update {
                it.copy(
                    extensions = it.extensions.copy(
                        detailLoading = false,
                        mutatingSecretNames = it.extensions.mutatingSecretNames + cleanName,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || secretSeqs[cleanName] != opSeq || state.value.extensions.selectedExtensionId != cleanId) return
                secretSeqs.remove(cleanName)
                val detail = demoDetailForLocked(cleanId)
                val hintLast4 = if (isReference) null else cleanValue.takeLast(4).takeIf { cleanValue.length >= 4 }
                val updatedSecrets = detail.secrets.map { s ->
                    if (s.name == cleanName) {
                        s.copy(
                            set = true,
                            hint = hintLast4,
                            reference = if (isReference) persona.core.contracts.api.SecretReference(reference = cleanValue) else null,
                        )
                    } else {
                        s
                    }
                }
                val stillNeedsSetup = updatedSecrets.any { it.required == true && !it.set && it.reference == null }
                val nextExt = if (!stillNeedsSetup && detail.extension.status == "needs_setup") {
                    detail.extension.copy(status = "running", enabled = true, needsSetup = emptyList())
                } else {
                    detail.extension
                }
                val updated = detail.copy(extension = nextExt, secrets = updatedSecrets)
                demoDetailsById[cleanId] = updated
                applyMutatedDetailLocked(
                    cleanId,
                    updated,
                    notice = SpatialExtensionNoticeKind.SecretSaved,
                    clearSaving = false,
                    clearMutating = false,
                    clearSecretName = cleanName,
                    bumpSecretEpoch = true,
                )
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && secretSeqs[cleanName] == opSeq) {
                    secretSeqs.remove(cleanName)
                    state.update {
                        it.copy(extensions = it.extensions.copy(mutatingSecretNames = it.extensions.mutatingSecretNames - cleanName))
                    }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val result = runCatching {
                    if (isReference) api.setSecretReference(cleanId, cleanName, cleanValue)
                    else api.setSecret(cleanId, cleanName, cleanValue)
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || secretSeqs[cleanName] != opSeq) return@launch
                    secretJobs.remove(cleanName)
                    secretSeqs.remove(cleanName)
                    result.onSuccess { updated ->
                        applyMutatedDetailLocked(
                            cleanId,
                            updated,
                            notice = SpatialExtensionNoticeKind.SecretSaved,
                            clearSaving = false,
                            clearMutating = false,
                            clearSecretName = cleanName,
                            bumpSecretEpoch = true,
                        )
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                extensions = current.extensions.copy(
                                    mutatingSecretNames = current.extensions.mutatingSecretNames - cleanName,
                                    feedback = SpatialExtensionFeedback(
                                        noticeKind = if (unsupported) SpatialExtensionNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && secretSeqs[cleanName] == opSeq) {
                        secretJobs.remove(cleanName)
                        secretSeqs.remove(cleanName)
                        if (cleanName in state.value.extensions.mutatingSecretNames) {
                            state.update {
                                it.copy(
                                    extensions = it.extensions.copy(
                                        mutatingSecretNames = it.extensions.mutatingSecretNames - cleanName,
                                    ),
                                )
                            }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && secretSeqs[cleanName] == opSeq) {
                if (job.isActive) secretJobs[cleanName] = job
            } else {
                job.cancel()
            }
        }
    }

    fun clearSecret(id: String, name: String, expectedHubGen: Long? = null) {
        val cleanId = id.trim()
        val cleanName = name.trim()
        if (cleanId.isEmpty() || cleanName.isEmpty()) return
        val hubGen: Long
        val opSeq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            val detail = extState.selectedDetail ?: return
            if (detail.readOnly || hasActiveExtensionMutationLocked()) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            detailJob?.cancel(); detailJob = null; detailSeq++
            opSeq = ++keyedOpSeq
            secretSeqs[cleanName] = opSeq
            state.update {
                it.copy(
                    extensions = it.extensions.copy(
                        detailLoading = false,
                        mutatingSecretNames = it.extensions.mutatingSecretNames + cleanName,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || secretSeqs[cleanName] != opSeq || state.value.extensions.selectedExtensionId != cleanId) return
                secretSeqs.remove(cleanName)
                val detail = demoDetailForLocked(cleanId)
                val updatedSecrets = detail.secrets.map { s ->
                    if (s.name == cleanName) s.copy(set = false, hint = null, reference = null) else s
                }
                val needsSetup = updatedSecrets.any { it.required == true && !it.set && it.reference == null }
                val nextExt = if (needsSetup && detail.extension.enabled != false) {
                    detail.extension.copy(status = "needs_setup")
                } else {
                    detail.extension
                }
                val updated = detail.copy(extension = nextExt, secrets = updatedSecrets)
                demoDetailsById[cleanId] = updated
                applyMutatedDetailLocked(
                    cleanId,
                    updated,
                    notice = SpatialExtensionNoticeKind.SecretCleared,
                    clearSaving = false,
                    clearMutating = false,
                    clearSecretName = cleanName,
                )
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && secretSeqs[cleanName] == opSeq) {
                    secretSeqs.remove(cleanName)
                    state.update {
                        it.copy(extensions = it.extensions.copy(mutatingSecretNames = it.extensions.mutatingSecretNames - cleanName))
                    }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val result = runCatching { api.clearSecret(cleanId, cleanName) }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || secretSeqs[cleanName] != opSeq) return@launch
                    secretJobs.remove(cleanName)
                    secretSeqs.remove(cleanName)
                    result.onSuccess { updated ->
                        applyMutatedDetailLocked(
                            cleanId,
                            updated,
                            notice = SpatialExtensionNoticeKind.SecretCleared,
                            clearSaving = false,
                            clearMutating = false,
                            clearSecretName = cleanName,
                        )
                    }.onFailure { failure ->
                        state.update { current ->
                            current.copy(
                                extensions = current.extensions.copy(
                                    mutatingSecretNames = current.extensions.mutatingSecretNames - cleanName,
                                    feedback = SpatialExtensionFeedback(
                                        detail = SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && secretSeqs[cleanName] == opSeq) {
                        secretJobs.remove(cleanName)
                        secretSeqs.remove(cleanName)
                        if (cleanName in state.value.extensions.mutatingSecretNames) {
                            state.update {
                                it.copy(
                                    extensions = it.extensions.copy(
                                        mutatingSecretNames = it.extensions.mutatingSecretNames - cleanName,
                                    ),
                                )
                            }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && secretSeqs[cleanName] == opSeq) {
                if (job.isActive) secretJobs[cleanName] = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Remembered Hand-off Rules (`removeHandoffRule`) ----

    fun removeHandoffRule(id: String, ruleId: String, expectedHubGen: Long? = null) {
        val cleanId = id.trim()
        val cleanRule = ruleId.trim()
        if (cleanId.isEmpty() || cleanRule.isEmpty()) return
        val hubGen: Long
        val opSeq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val extState = state.value.extensions
            if (extState.selectedExtensionId != cleanId) return
            if (hasActiveExtensionMutationLocked()) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            detailJob?.cancel(); detailJob = null; detailSeq++
            opSeq = ++keyedOpSeq
            handoffSeqs[cleanRule] = opSeq
            state.update {
                it.copy(
                    extensions = it.extensions.copy(
                        detailLoading = false,
                        removingHandoffIds = it.extensions.removingHandoffIds + cleanRule,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || handoffSeqs[cleanRule] != opSeq || state.value.extensions.selectedExtensionId != cleanId) return
                handoffSeqs.remove(cleanRule)
                val detail = demoDetailForLocked(cleanId)
                val updated = detail.copy(handoffRules = detail.handoffRules.filterNot { it.id == cleanRule })
                demoDetailsById[cleanId] = updated
                applyMutatedDetailLocked(
                    cleanId,
                    updated,
                    notice = SpatialExtensionNoticeKind.HandoffRuleRemoved,
                    clearSaving = false,
                    clearMutating = false,
                    clearHandoffRuleId = cleanRule,
                )
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && handoffSeqs[cleanRule] == opSeq) {
                    handoffSeqs.remove(cleanRule)
                    state.update {
                        it.copy(extensions = it.extensions.copy(removingHandoffIds = it.extensions.removingHandoffIds - cleanRule))
                    }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val result = runCatching { api.removeHandoffRule(cleanId, cleanRule) }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || handoffSeqs[cleanRule] != opSeq) return@launch
                    handoffJobs.remove(cleanRule)
                    handoffSeqs.remove(cleanRule)
                    result.onSuccess { updated ->
                        applyMutatedDetailLocked(
                            cleanId,
                            updated,
                            notice = SpatialExtensionNoticeKind.HandoffRuleRemoved,
                            clearSaving = false,
                            clearMutating = false,
                            clearHandoffRuleId = cleanRule,
                        )
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                extensions = current.extensions.copy(
                                    removingHandoffIds = current.extensions.removingHandoffIds - cleanRule,
                                    feedback = SpatialExtensionFeedback(
                                        noticeKind = if (unsupported) SpatialExtensionNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialExtensionsModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && handoffSeqs[cleanRule] == opSeq) {
                        handoffJobs.remove(cleanRule)
                        handoffSeqs.remove(cleanRule)
                        if (cleanRule in state.value.extensions.removingHandoffIds) {
                            state.update {
                                it.copy(
                                    extensions = it.extensions.copy(
                                        removingHandoffIds = it.extensions.removingHandoffIds - cleanRule,
                                    ),
                                )
                            }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && handoffSeqs[cleanRule] == opSeq) {
                if (job.isActive) handoffJobs[cleanRule] = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Internal State Application Helpers (caller MUST hold hubStorageLock) ----

    private fun applyLoadedDetailLocked(id: String, detail: ExtensionDetail) {
        state.update { current ->
            val updatedParity = updatedHubParity(current.hubParity, detail.extension)
            if (current.extensions.selectedExtensionId != id) {
                return@update current.copy(hubParity = updatedParity)
            }
            val prev = current.extensions
            val prevDetail = prev.selectedDetail
            val wasDirty = SpatialExtensionsModel.isDirty(prevDetail, prev.draftConfig, prev.numberErrors)
            val followServer = prevDetail == null || (!wasDirty && prev.configConflict == null)
            val keepEmpty = SpatialExtensionsModel.keepEmptyArrayFields(detail.form)
            val remoteDiverged = !followServer && hasRemoteConfigDiverged(prevDetail, detail, keepEmpty)
            val shouldRebase = !followServer && (prev.configConflict != null || remoteDiverged)
            val nextDraft = when {
                followServer -> detail.config
                shouldRebase -> SpatialExtensionsModel.rebase(prevDetail.config, prev.draftConfig, detail.config, keepEmpty)
                else -> prev.draftConfig
            }
            val nextConflict = when {
                followServer -> null
                prev.configConflict != null -> prev.configConflict.copy(
                    latestRevision = detail.revision,
                    latestConfig = detail.config,
                    latestLoaded = true,
                )
                remoteDiverged -> SpatialExtensionConfigConflict(
                    extensionId = id,
                    latestRevision = detail.revision,
                    latestConfig = detail.config,
                    latestLoaded = true,
                )
                else -> null
            }
            val nextNumberInputs = when {
                followServer -> emptyMap()
                shouldRebase -> prev.numberInputs.filterKeys { it in prev.numberErrors }
                else -> prev.numberInputs
            }
            val nextFeedback = if (remoteDiverged && prev.configConflict == null) {
                SpatialExtensionFeedback(noticeKind = SpatialExtensionNoticeKind.ConfigConflict, isError = true)
            } else {
                prev.feedback
            }
            current.copy(
                hubParity = updatedParity,
                extensions = prev.copy(
                    selectedDetail = detail,
                    detailLoading = false,
                    detailError = null,
                    draftConfig = nextDraft,
                    numberInputs = nextNumberInputs,
                    numberErrors = if (followServer) emptyMap() else prev.numberErrors,
                    configConflict = nextConflict,
                    feedback = nextFeedback,
                ),
            )
        }
    }

    private fun applyMutatedDetailLocked(
        id: String,
        detail: ExtensionDetail,
        notice: SpatialExtensionNoticeKind,
        clearSaving: Boolean,
        clearMutating: Boolean = true,
        savedConfig: Boolean = false,
        clearCascade: Boolean = false,
        clearContributionKey: String? = null,
        clearSecretName: String? = null,
        bumpSecretEpoch: Boolean = false,
        clearHandoffRuleId: String? = null,
    ) {
        state.update { current ->
            val updatedParity = updatedHubParity(current.hubParity, detail.extension)
            val prev = current.extensions
            val nextContribs = if (clearContributionKey != null) prev.mutatingContributionKeys - clearContributionKey else prev.mutatingContributionKeys
            val nextSecrets = if (clearSecretName != null) prev.mutatingSecretNames - clearSecretName else prev.mutatingSecretNames
            val nextHandoffs = if (clearHandoffRuleId != null) prev.removingHandoffIds - clearHandoffRuleId else prev.removingHandoffIds
            val nextSecretEpoch = if (bumpSecretEpoch) prev.secretSaveEpoch + 1L else prev.secretSaveEpoch
            if (prev.selectedExtensionId != id) {
                return@update current.copy(
                    hubParity = updatedParity,
                    extensions = prev.copy(
                        mutatingExtension = if (clearMutating) false else prev.mutatingExtension,
                        savingConfig = if (clearSaving) false else prev.savingConfig,
                        mutatingContributionKeys = nextContribs,
                        mutatingSecretNames = nextSecrets,
                        removingHandoffIds = nextHandoffs,
                        secretSaveEpoch = nextSecretEpoch,
                    ),
                )
            }
            val prevDetail = prev.selectedDetail
            val wasDirty = SpatialExtensionsModel.isDirty(prevDetail, prev.draftConfig, prev.numberErrors)
            val followServer = savedConfig || (!wasDirty && prev.configConflict == null)
            val keepEmpty = SpatialExtensionsModel.keepEmptyArrayFields(detail.form)
            val remoteDiverged = !followServer && prevDetail != null && hasRemoteConfigDiverged(prevDetail, detail, keepEmpty)
            val shouldRebase = !followServer && prevDetail != null && (prev.configConflict != null || remoteDiverged)
            val nextDraft = when {
                followServer -> detail.config
                shouldRebase -> SpatialExtensionsModel.rebase(prevDetail.config, prev.draftConfig, detail.config, keepEmpty)
                else -> prev.draftConfig
            }
            val nextConflict = when {
                savedConfig -> null
                prev.configConflict != null -> prev.configConflict.copy(
                    latestRevision = detail.revision,
                    latestConfig = detail.config,
                    latestLoaded = true,
                )
                remoteDiverged -> SpatialExtensionConfigConflict(
                    extensionId = id,
                    latestRevision = detail.revision,
                    latestConfig = detail.config,
                    latestLoaded = true,
                )
                else -> null
            }
            val nextNumberInputs = when {
                followServer -> emptyMap()
                shouldRebase -> prev.numberInputs.filterKeys { it in prev.numberErrors }
                else -> prev.numberInputs
            }
            current.copy(
                hubParity = updatedParity,
                extensions = prev.copy(
                    selectedDetail = detail,
                    detailLoading = false,
                    detailError = null,
                    draftConfig = nextDraft,
                    numberInputs = nextNumberInputs,
                    numberErrors = if (followServer) emptyMap() else prev.numberErrors,
                    fieldErrors = if (savedConfig) emptyMap() else prev.fieldErrors,
                    configConflict = nextConflict,
                    pendingCascade = if (clearCascade) null else prev.pendingCascade,
                    mutatingExtension = if (clearMutating) false else prev.mutatingExtension,
                    savingConfig = if (clearSaving) false else prev.savingConfig,
                    mutatingContributionKeys = nextContribs,
                    mutatingSecretNames = nextSecrets,
                    removingHandoffIds = nextHandoffs,
                    secretSaveEpoch = nextSecretEpoch,
                    configSaveEpoch = if (savedConfig) prev.configSaveEpoch + 1L else prev.configSaveEpoch,
                    feedback = SpatialExtensionFeedback(noticeKind = notice),
                ),
            )
        }
    }

    private fun hasRemoteConfigDiverged(
        previous: ExtensionDetail,
        incoming: ExtensionDetail,
        keepEmpty: Set<String>,
    ): Boolean {
        val prevCompact = SpatialExtensionsModel.compact(previous.config, keepEmpty)
        val nextCompact = SpatialExtensionsModel.compact(incoming.config, keepEmpty)
        if (prevCompact != nextCompact) return true
        return previous.revision != null && incoming.revision != null && previous.revision != incoming.revision
    }

    private fun updatedHubParity(parity: HubParitySnapshot, updated: HubExtension): HubParitySnapshot {
        if (updated.id.isBlank() || parity.extensions.none { it.id == updated.id }) return parity
        return parity.copy(extensions = parity.extensions.map { if (it.id == updated.id) updated else it })
    }

    private fun syncExtensionInParityListLocked(updated: HubExtension) {
        if (updated.id.isBlank()) return
        state.update { current -> current.copy(hubParity = updatedHubParity(current.hubParity, updated)) }
    }

    private fun demoDetailForLocked(id: String): ExtensionDetail {
        val fromList = state.value.hubParity.extensions.firstOrNull { it.id == id }
        val base = demoDetailsById.getOrPut(id) { SpatialExtensionsModel.demoDetail(id, fromList) }
        if (fromList == null) return base
        val synced = base.copy(
            extension = base.extension.copy(
                version = fromList.version ?: base.extension.version,
                upgrade = fromList.upgrade,
                status = fromList.status.ifBlank { base.extension.status },
                enabled = fromList.enabled ?: base.extension.enabled,
            ),
        )
        demoDetailsById[id] = synced
        return synced
    }

    private fun isRouteUnsupported(err: Throwable): Boolean {
        if (err is UnsupportedOperationException) return true
        val hf = err as? HubFailure ?: return false
        return hf.status == 404 || hf.status == 405 || hf.status == 501
    }
}
