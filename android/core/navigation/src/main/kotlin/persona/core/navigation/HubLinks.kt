package persona.core.navigation

import androidx.navigation3.runtime.NavKey
import java.net.URI
import java.net.URLDecoder
import persona.core.contracts.ProtocolCompatibility
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.SUBSCRIPTIONS_UI

/** A page of the hub's web app that Android can show itself (docs/protocol/deep-links.md). */
sealed interface HubPage {
    /** `/s/<machine>/<session>`, or the older `/t/<machine>/<space>/<slot>/<session>`. */
    data class Agent(
        val machineId: String,
        val sessionId: String,
        val itemId: String? = null,
        val view: String? = null,
    ) : HubPage

    /** `/persona/<conversation>`; null is Persona's own page. */
    data class Conversation(
        val sessionId: String?,
        val itemId: String? = null,
        val machineId: String? = null,
        val managerId: String? = null,
    ) : HubPage

    /** `/persona/new`: a blank conversation, distinct from the main conversation. */
    data object NewConversation : HubPage

    /** `/kb` or `/kb/<kind>`. */
    data class Knowledge(val kind: String? = null) : HubPage

    /** `/kb/<kind>/<id>`; an escaped slash in the last path segment is part of [id]. */
    data class KnowledgeEntry(val kind: String, val id: String) : HubPage

    /** A destination whose route key is shared with the rest of the app. */
    data class Screen(val key: NavKey) : HubPage
}

object HubLinks {
    /** All `persona://` page hosts that [parse] accepts; `AndroidManifest.xml` must declare each one. */
    val pageHosts: Set<String> = setOf("open", "session", "task", "kb", "settings", "extension")

    private val PERSONAL_TODO_VIEWS = setOf("list", "board", "calendar")
    private val CALENDAR_MODES = setOf("default", "day", "week", "month", "year")
    private val ISO_DATE = Regex("""^\d{4}-\d{2}-\d{2}$""")
    private val ALLOWED_FILE_TARGET_DIR_PREFIXES = listOf(
        "/api/v1/machines/",
        "/api/v1/sessions/",
        "/api/v1/mail/",
        "/api/v1/lark/",
        "/api/v1/connectors/",
        "/api/v1/messaging/",
        "/api/v1/review-shares/",
        "/api/v1/extensions/",
        "/api/v1/agents/",
        "/api/v1/avatars/",
        "/api/v1/personas/",
    )
    private const val REMOTE_IMAGE_PATH = "/api/v1/remote-image"
    private val MACHINE_FILE_DOWNLOAD_PATH = Regex("""^/api/v1/machines/([^/?#]+)/file/download$""")

    data class Hub(val id: String, val addresses: List<String>)

    sealed interface Result {
        data class Page(val page: HubPage, val hub: String? = null) : Result
        data class Rejected(val reason: Reason) : Result
    }

    enum class Reason { External, NotAPage, Unsafe }

    /**
     * Reads a paired hub's web link, a canonical app link, or an older app link. A web page carries the id of the hub
     * whose address matched. An app page carries an explicit `hub=` only when that hub is paired; without one it opens
     * on the current hub. No unknown hub falls back to the current one.
     */
    fun parse(url: String, hubs: Collection<Hub>): Result {
        val value = url.trim()
        val scheme = value.substringBefore(':', "").lowercase()
        val link = uri(value)
        if (link == null) return rejected(if (scheme in ProtocolCompatibility.appSchemes) Reason.Unsafe else Reason.External)
        when (link.scheme?.lowercase()) {
            "http", "https" -> return webPage(link, hubs)
            in ProtocolCompatibility.appSchemes -> Unit
            else -> return rejected(Reason.External)
        }
        if (link.rawUserInfo != null || link.port >= 0) return rejected(Reason.Unsafe)
        val query = query(link.rawQuery) ?: return rejected(Reason.Unsafe)
        val parts = segments(link.rawPath) ?: return rejected(Reason.Unsafe)
        if (parts.any { it.unsafeSegment() }) return rejected(Reason.Unsafe)
        val requestedHub = query.value("hub")
        val page = when (link.host?.lowercase()) {
            "open" -> openPage(link, parts, query) ?: return openFailure(link, parts, query)
            "session" -> if (parts.size == 2) agent(parts[0], parts[1], query) else null
            "task" -> if (parts.size == 1) HubPage.Screen(TodoDetailRoute(parts[0])) else null
            "kb" -> when {
                parts.size == 1 && knowledgeKind(parts[0]) != null -> HubPage.Knowledge(parts[0])
                parts.size >= 2 && knowledgeKind(parts[0]) != null -> HubPage.KnowledgeEntry(parts[0], parts.drop(1).joinToString("/"))
                else -> null
            }
            "settings" -> when (parts) {
                listOf("sent") -> HubPage.Screen(SettingsPageRoute(SettingsPage.Sent))
                listOf("labs") -> HubPage.Screen(SettingsPageRoute(SettingsPage.Labs))
                else -> if (parts.size == 2 && parts[0] == "extensions")
                    HubPage.Screen(ExtensionRoute(parts[1])) else null
            }
            "extension" -> if (parts.size == 2) extension(parts[0], parts[1], query) else null
            "terminal" -> if (parts.size == 1) HubPage.Screen(MachineDetailRoute(parts[0], subview = "terminal")) else null
            else -> null
        } ?: return rejected(Reason.NotAPage)
        if (requestedHub != null && hubs.none { it.id == requestedHub }) return rejected(Reason.External)
        return Result.Page(page, requestedHub)
    }

    /**
     * Compatibility wrapper for callers that only need a page, not its rejection reason or hub identity. It retains
     * the old wrapper's treatment of `view` as a display hint; new callers use [parse] to retain that state.
     */
    fun page(url: String, hubs: Collection<String>): HubPage? {
        val profiles = hubs.map { Hub("", listOf(it)) }
        return (parse(url, profiles) as? Result.Page)?.page?.let { page ->
            if (page is HubPage.Agent) page.copy(view = null) else page
        }
    }

    private fun webPage(link: URI, hubs: Collection<Hub>): Result {
        if (link.rawUserInfo != null) return rejected(Reason.Unsafe)
        val host = link.host?.lowercase()?.trim('[', ']')?.takeIf { it.isNotEmpty() } ?: return rejected(Reason.External)
        val path = link.rawPath.orEmpty()
        val match = hubs.flatMap { hub -> hub.addresses.mapNotNull { address -> base(address)?.let { hub to it } } }
            .filter { (_, base) -> base.host == host && base.port == port(link) }
            .filter { (_, base) -> path == base.path || path.startsWith("${base.path}/") }
            .maxByOrNull { (_, base) -> base.path.length } ?: return rejected(Reason.External)
        val (hub, base) = match
        val routePath = path.removePrefix(base.path)
        val parts = segments(routePath) ?: return rejected(Reason.NotAPage)
        val query = query(link.rawQuery) ?: return rejected(Reason.NotAPage)
        val page = route(parts, query, routePath) ?: return rejected(Reason.NotAPage)
        return Result.Page(page, hub.id)
    }

    /** The three forms behind `persona://open`: a path, the desktop's route=, and the Live Activity's typed ids. */
    private fun openPage(link: URI, parts: List<String>, query: Query): HubPage? {
        if (link.rawPath.orEmpty().startsWith("//") || parts.any { it == "." || it == ".." }) return null
        if (parts.isNotEmpty()) return route(parts, query, link.rawPath)
        if (!link.rawPath.isNullOrEmpty()) return null
        query.value("route")?.let { return routePage(it) }
        val machine = query.value("machine")
        val session = query.value("session")
        if (machine != null && session != null) return HubPage.Agent(machine, session)
        return null
    }

    /** Distinguish a malformed open link (unsafe) from a well-formed link to a path outside the route table. */
    private fun openFailure(link: URI, parts: List<String>, query: Query): Result {
        val unsafe = link.rawPath.orEmpty().startsWith("//") || parts.any { it == "." || it == ".." } ||
            parts.isEmpty() && link.rawPath.isNullOrEmpty() && query.value("route")?.let { !it.safeRoute() } == true
        return rejected(if (unsafe) Reason.Unsafe else Reason.NotAPage)
    }

    private fun routePage(route: String): HubPage? {
        if (!route.safeRoute()) return null
        val link = uri(route) ?: return null
        if (link.scheme != null || link.rawAuthority != null) return null
        val parts = segments(link.rawPath) ?: return null
        if (parts.any { it == "." || it == ".." || it.unsafeSegment() }) return null
        val query = query(link.rawQuery) ?: return null
        return route(parts, query, link.rawPath)
    }

    private fun route(p: List<String>, query: Query, rawPath: String?): HubPage? {
        if (p.any { it.isBlank() }) return null
        return when (ProtocolCompatibility.canonicalAssistantPath(p.firstOrNull())) {
            null -> HubPage.Conversation(null)
            "s" -> if (p.size == 3) agent(p[1], p[2], query) else null
            "t" -> when (p.size) {
                5 -> agent(p[1], p[4], query)
                4 -> HubPage.Screen(AgentsRoute) // the older place link retained by the original Android wrapper
                else -> null
            }
            "persona" -> when {
                p.size == 1 -> HubPage.Conversation(null)
                p.size == 2 && p[1] == "new" -> HubPage.NewConversation
                p.size == 2 -> HubPage.Conversation(p[1], at(query), query.value("machine"), query.value("manager"))
                else -> null
            }
            "overview" -> if (p.size == 1) HubPage.Screen(OverviewRoute) else null
            "starred" -> if (p.size == 1) HubPage.Screen(StarredMessagesRoute) else null
            "workspace-board" -> if (p.size == 1) HubPage.Screen(WorkspaceBoardRoute) else null
            "routines" -> if (p.size == 1) HubPage.Screen(SidebarScheduleRoute) else null
            "published" -> if (p.size == 1) HubPage.Screen(PublishedPagesRoute) else null
            "agents", "a" -> if (p.size == 1) HubPage.Screen(AgentsRoute) else null
            "compare" -> if (p.size == 2) HubPage.Screen(CompareRunsRoute(p[1])) else null
            "inbox" -> when (p.size) {
                1 -> if (query.value("view").equals("history", ignoreCase = true)) {
                    HubPage.Screen(InboxHistoryRoute(focus = query.value("focus")))
                } else {
                    HubPage.Screen(InboxRoute)
                }
                2 -> HubPage.Screen(InboxItemRoute(p[1], manager = query.value("manager")))
                else -> null
            }
            "notifications" -> when (p.size) {
                1 -> HubPage.Screen(InboxHistoryRoute(focus = query.value("focus")))
                2 -> HubPage.Screen(InboxHistoryRoute(focus = query.value("focus") ?: p[1]))
                else -> null
            }
            "todos" -> when {
                p.size == 2 -> HubPage.Screen(TodoDetailRoute(p[1]))
                p.size == 1 -> query.value("id")?.let { HubPage.Screen(TodoDetailRoute(it)) }
                    ?: if (query.value("view") == "calendar") HubPage.Screen(PersonalTodosRoute) else HubPage.Screen(TodosRoute)
                else -> null
            }
            "report" -> taskReport(p, query, rawPath)
            "personal-todos" -> personalTodos(p, query)
            "tasks" -> when {
                p.size == 2 -> query.value("manager")?.let { HubPage.Screen(CoreTaskDetailRoute(it, p[1])) }
                    ?: HubPage.Screen(TodoDetailRoute(p[1]))
                p.size == 1 -> query.value("id")?.let { id ->
                    query.value("manager")?.let { HubPage.Screen(CoreTaskDetailRoute(it, id)) }
                        ?: HubPage.Screen(TodoDetailRoute(id))
                } ?: HubPage.Screen(CoreTasksRoute)
                else -> null
            }
            "kb" -> when (p.size) {
                1 -> HubPage.Knowledge()
                2 -> knowledgeKind(p[1])?.let { HubPage.Knowledge(it.wire) }
                3 -> knowledgeKind(p[1])?.let { HubPage.KnowledgeEntry(it.wire, p[2]) }
                else -> null
            }
            "space" -> if (p.size == 3 && '/' !in p[1]) HubPage.Screen(SpaceRoute("${p[1]}/${p[2]}", p[2])) else null
            "terminal" -> when (p.size) {
                1 -> HubPage.Screen(TerminalPanesRoute)
                3 -> HubPage.Screen(TerminalRoute(p[1], p[2]))
                else -> null
            }
            "shell" -> when (p.size) {
                1 -> HubPage.Screen(HomeTerminalRoute())
                2 -> HubPage.Screen(HomeTerminalRoute(machineId = p[1]))
                3 -> HubPage.Screen(HomeTerminalRoute(machineId = p[1], terminal = p[2]))
                else -> null
            }
            "machines" -> when {
                p.size == 1 -> HubPage.Screen(MachinesRoute)
                p.size == 2 -> HubPage.Screen(MachineDetailRoute(p[1], range = query.value("range")))
                p.size == 3 && p[2] == "terminal" -> HubPage.Screen(MachineDetailRoute(p[1], subview = "terminal"))
                else -> null
            }
            "reviews" -> when (p.size) {
                1 -> HubPage.Screen(WeeklyReviewSettingsRoute(manager = query.value("manager")))
                2 -> HubPage.Screen(WeeklyReviewRoute(p[1], manager = query.value("manager")))
                else -> null
            }
            "subscriptions" -> if (p.size == 1) {
                HubPage.Screen(ExtensionUiRoute(SUBSCRIPTIONS_UI, "pages", "", state = query.value("state"), manager = query.value("manager")))
            } else null
            "settings" -> when {
                p == listOf("settings", "sent") -> HubPage.Screen(SettingsPageRoute(SettingsPage.Sent))
                p == listOf("settings", "labs") -> HubPage.Screen(SettingsPageRoute(SettingsPage.Labs))
                p == listOf("settings", "integrations") -> integrationSetting(query.value("integration"), query, fromPath = false)
                p.size >= 3 && p[1] == "integrations" -> integrationSetting(p.drop(2).joinToString("/"), query, fromPath = true)
                p == listOf("settings", "sources") -> HubPage.Screen(ExtensionUiRoute(SUBSCRIPTIONS_UI, "pages", "", state = query.value("state"), manager = query.value("manager")))
                p.size == 1 -> settings(query)
                else -> null
            }
            "extension", "plugin" -> if (p.size == 3) extension(p[1], p[2], query) else null
            "file" -> if (p.size == 1) fileOpen(query) else null
            else -> null
        }
    }

    private fun agent(machine: String, session: String, query: Query) = HubPage.Agent(
        machine, session, at(query), query.value("view")?.takeIf { it == "chat" || it == "term" },
    )

    private fun personalTodos(p: List<String>, query: Query): HubPage? = when {
        p.size == 1 -> HubPage.Screen(PersonalTodosRoute)
        p.size == 2 && p[1] in PERSONAL_TODO_VIEWS -> HubPage.Screen(PersonalTodosRoute)
        p.size == 3 && p[1] == "calendar" && p[2] in CALENDAR_MODES -> HubPage.Screen(PersonalTodosRoute)
        p.size == 4 && p[1] == "calendar" && p[2] in CALENDAR_MODES && ISO_DATE.matches(p[3]) -> HubPage.Screen(PersonalTodosRoute)
        p.size == 3 && p[1] == "items" -> query.value("manager")?.let { HubPage.Screen(PersonalTodoDetailRoute(it, p[2])) }
        else -> null
    }

    private fun extension(extension: String, ui: String, query: Query) =
        HubPage.Screen(ExtensionUiRoute(extension, ui, "", state = query.value("state")))

    /** Exact `/report/<todo>/<report>` segments; unlike a knowledge id, neither id may contain an escaped slash. */
    private fun taskReport(p: List<String>, query: Query, rawPath: String?): HubPage? {
        val raw = rawPath?.split('/') ?: return null
        if (p.size != 3 || raw.size != 4 || raw[0].isNotEmpty() || raw[1] != "report" ||
            raw[2].isEmpty() || raw[3].isEmpty() || !p[1].safeReportId() || !p[2].safeReportId()) return null
        val managerValue = query.value("manager")
        if (managerValue?.any { it.isISOControl() } == true) return null
        val manager = managerValue?.trim()?.takeIf { it.isNotEmpty() }
        return HubPage.Screen(TaskReportRoute(p[1], p[2], manager))
    }

    private fun String.safeReportId(): Boolean = isNotEmpty() && this == trim() && this != "." && this != ".." &&
        none { it == '/' || it == '\\' || it.isISOControl() }

    /**
     * Parses tokenless `/file?...` links copied from web conversations (`web/src/views/FileOpenPage.tsx`),
     * supporting both `?machine=<mid>&path=<path>[&cwd=...]`, and `?target=/api/v1/...` (including machine
     * file download targets) without ever expecting `?token=` in the URL.
     */
    private fun fileOpen(query: Query): HubPage? {
        val download = query.value("download") == "1"
        val inline = query.value("inline") == "1"
        val fileName = query.value("name")?.takeUnless { it.unsafeSegment() }
        val machine = query.value("machine")?.takeUnless { it.unsafeSegment() || '/' in it }
        val path = query.value("path")?.takeUnless { it.unsafeSegment() }
        if (machine != null && path != null) {
            val cwd = query.value("cwd")?.takeUnless { it.unsafeSegment() }
            return HubPage.Screen(
                HubFileRoute(
                    machineId = machine,
                    path = path,
                    cwd = cwd,
                    download = download,
                    inline = inline && !download,
                    fileName = fileName,
                ),
            )
        }
        val rawTarget = query.value("target")?.trim() ?: return null
        val safeTarget = safeFileTarget(rawTarget) ?: return null
        val targetUri = uri(safeTarget) ?: return null
        val targetQuery = query(targetUri.rawQuery) ?: return null
        val match = MACHINE_FILE_DOWNLOAD_PATH.matchEntire(targetUri.rawPath.orEmpty())
        if (match != null) {
            val mid = runCatching { URLDecoder.decode(match.groupValues[1].replace("+", "%2B"), "UTF-8") }
                .getOrNull()?.takeIf { it.isNotBlank() && !it.unsafeSegment() && '/' !in it }
            val targetPath = targetQuery.value("path")?.takeUnless { it.unsafeSegment() }
            if (mid != null && targetPath != null) {
                val targetCwd = targetQuery.value("cwd")?.takeUnless { it.unsafeSegment() }
                val targetInline = !download && (inline || targetQuery.value("inline") == "1")
                return HubPage.Screen(
                    HubFileRoute(
                        machineId = mid,
                        path = targetPath,
                        cwd = targetCwd,
                        targetApiPath = safeTarget,
                        download = download,
                        inline = targetInline,
                        fileName = fileName,
                    ),
                )
            }
        }
        return HubPage.Screen(
            HubFileRoute(
                targetApiPath = safeTarget,
                download = download,
                inline = !download && (inline || targetQuery.value("inline") == "1"),
                fileName = fileName,
            ),
        )
    }

    private fun safeFileTarget(raw: String): String? {
        if (!raw.safeRoute() || raw.length > 4096 || '#' in raw) return null
        val parsed = uri(raw) ?: return null
        if (parsed.scheme != null || parsed.rawAuthority != null || parsed.rawFragment != null) return null
        val rawPath = parsed.rawPath ?: return null
        val allowedPath = ALLOWED_FILE_TARGET_DIR_PREFIXES.any { rawPath.startsWith(it) } ||
            rawPath == REMOTE_IMAGE_PATH || rawPath.startsWith("$REMOTE_IMAGE_PATH/")
        if (!allowedPath) return null
        val lowerRawPath = rawPath.lowercase()
        if ("//" in rawPath || "%2f" in lowerRawPath || "%5c" in lowerRawPath) return null
        val pathSegments = segments(rawPath) ?: return null
        if (pathSegments.any { it == "." || it == ".." || it.unsafeSegment() }) return null
        val rawQuery = parsed.rawQuery
        if (rawQuery != null) {
            for (part in rawQuery.split('&')) {
                if (part.isEmpty()) continue
                val key = runCatching { decode(part.substringBefore('=')) }.getOrNull()?.lowercase() ?: return null
                if (key == "token" || key == "sig") return null
            }
        }
        return raw
    }

    private fun settings(query: Query): HubPage {
        val manager = query.value("manager")
        return when (query.value("tab")) {
            "sent" -> HubPage.Screen(SettingsPageRoute(SettingsPage.Sent))
            "models" -> HubPage.Screen(query.value("purpose")?.let { ModelPurposeRoute(it, manager) }
                ?: SettingsPageRoute(SettingsPage.ModelConfig))
            "prompts" -> HubPage.Screen(SavedPromptsRoute)
            "repositories" -> HubPage.Screen(AssistantRepositoriesRoute)
            "skills" -> HubPage.Screen(AssistantSkillsRoute)
            "automation" -> HubPage.Screen(SettingsPageRoute(SettingsPage.Triage))
            "safety", "permissions" -> HubPage.Screen(SettingsPageRoute(SettingsPage.StandingAuthorizations))
            "general" -> HubPage.Screen(SettingsPageRoute(SettingsPage.General))
            "appearance" -> HubPage.Screen(SettingsPageRoute(SettingsPage.Appearance))
            "advanced" -> HubPage.Screen(SettingsPageRoute(SettingsPage.Advanced))
            "labs" -> HubPage.Screen(SettingsPageRoute(SettingsPage.Labs))
            "integrations" -> integrationSetting(query.value("integration"), query, fromPath = false)
            "sources" -> HubPage.Screen(ExtensionUiRoute(SUBSCRIPTIONS_UI, "pages", "", state = query.value("state"), manager = manager))
            "extensions" -> HubPage.Screen(query.value("extension")?.let { ExtensionRoute(it, manager = manager) }
                ?: SettingsPageRoute(SettingsPage.Extensions))
            "connectors" -> when (query.value("connector")) {
                "-sent" -> HubPage.Screen(SettingsPageRoute(SettingsPage.Sent))
                null -> HubPage.Screen(SettingsPageRoute(SettingsPage.Connectors))
                else -> HubPage.Screen(ConnectorRoute(query.value("connector")!!, manager))
            }
            "hub" -> HubPage.Screen(SettingsPageRoute(SettingsPage.Hubs))
            "persona" -> HubPage.Screen(SettingsPageRoute(SettingsPage.Persona))
            "notifications" -> HubPage.Screen(SettingsPageRoute(SettingsPage.Notifications))
            "agents" -> HubPage.Screen(SettingsPageRoute(SettingsPage.AgentSettings))
            "channels" -> HubPage.Screen(query.value("channel")?.let { ChannelRoute(it) }
                ?: SettingsPageRoute(SettingsPage.Channels))
            "devices" -> HubPage.Screen(SettingsPageRoute(SettingsPage.Devices))
            "managers" -> HubPage.Screen(SettingsPageRoute(SettingsPage.Managers))
            "knowledge" -> HubPage.Screen(SettingsPageRoute(SettingsPage.KnowledgeSelection))
            "weekly-review" -> HubPage.Screen(WeeklyReviewSettingsRoute(manager = manager))
            else -> HubPage.Screen(SettingsRoute)
        }
    }

    private fun integrationSetting(sub: String?, query: Query, fromPath: Boolean): HubPage {
        val queryManager = query.value("manager")
        if (sub.isNullOrBlank()) return HubPage.Screen(SettingsPageRoute(SettingsPage.Integrations))
        fun splitOwner(raw: String): Pair<String, String?> {
            val idx = raw.lastIndexOf("@")
            return if (idx > 0 && idx < raw.lastIndex) raw.substring(0, idx) to raw.substring(idx + 1)
            else raw to null
        }
        val (head, headOwner) = splitOwner(sub.substringBefore("/"))
        val rest = sub.substringAfter("/", "").takeIf { "/" in sub }
        val owner = headOwner ?: queryManager
        return when {
            sub == "-market" -> HubPage.Screen(ExtensionMarketRoute)
            sub == "-markets" -> HubPage.Screen(ExtensionMarketsRoute)
            sub.startsWith("-market/") -> {
                val parts = sub.removePrefix("-market/").split("/", limit = 2)
                val market = parts.getOrNull(0)?.takeIf(String::isNotBlank)
                val rawExt = parts.getOrNull(1)?.takeIf(String::isNotBlank)
                if (market != null && rawExt != null) {
                    val (extId, extOwner) = splitOwner(rawExt)
                    HubPage.Screen(ExtensionCatalogRoute(market, extId, manager = extOwner ?: queryManager))
                } else HubPage.Screen(ExtensionMarketRoute)
            }
            head == "-sent" && rest == null -> HubPage.Screen(SettingsPageRoute(SettingsPage.Sent))
            head == "-sources" -> {
                val decodedRest = rest?.takeIf(String::isNotBlank)?.let { raw ->
                    if (fromPath) raw else try { URLDecoder.decode(raw.replace("+", "%2B"), "UTF-8") } catch (_: IllegalArgumentException) { raw }
                }
                val state = decodedRest ?: query.value("state")
                HubPage.Screen(ExtensionUiRoute(SUBSCRIPTIONS_UI, "pages", "", state = state, manager = owner))
            }
            sub.startsWith("ext:") -> {
                val body = sub.removePrefix("ext:")
                val uiIdx = body.indexOf("/ui/")
                if (uiIdx > 0) {
                    val (extId, extOwner) = splitOwner(body.substring(0, uiIdx))
                    val uiId = body.substring(uiIdx + 4).takeIf(String::isNotBlank)
                    if (extId.isNotBlank() && uiId != null) {
                        HubPage.Screen(ExtensionUiRoute(extId, uiId, "", state = query.value("state"), manager = extOwner ?: queryManager))
                    } else HubPage.Screen(SettingsPageRoute(SettingsPage.Integrations))
                } else {
                    val (extId, extOwner) = splitOwner(body)
                    if (extId.isNotBlank()) HubPage.Screen(ExtensionRoute(extId, manager = extOwner ?: queryManager))
                    else HubPage.Screen(SettingsPageRoute(SettingsPage.Integrations))
                }
            }
            sub.startsWith("channel:") -> {
                val (id, _) = splitOwner(sub.removePrefix("channel:"))
                if (id.isNotBlank()) HubPage.Screen(ChannelRoute(id))
                else HubPage.Screen(SettingsPageRoute(SettingsPage.Integrations))
            }
            sub.startsWith("connector:") -> {
                val (id, connOwner) = splitOwner(sub.removePrefix("connector:"))
                if (id.isNotBlank()) HubPage.Screen(ConnectorRoute(id, connOwner ?: queryManager))
                else HubPage.Screen(SettingsPageRoute(SettingsPage.Integrations))
            }
            sub.startsWith("builtin:") -> {
                val (id, builtinOwner) = splitOwner(sub.removePrefix("builtin:"))
                when (id) {
                    "mail" -> HubPage.Screen(SettingsPageRoute(SettingsPage.Mail))
                    "feishu", "lark" -> HubPage.Screen(SettingsPageRoute(SettingsPage.Feishu))
                    "feishu-bot", "feishu_bot" -> HubPage.Screen(SettingsPageRoute(SettingsPage.FeishuBot))
                    "imessage" -> HubPage.Screen(ConnectorRoute("imessage", builtinOwner ?: queryManager))
                    "github" -> HubPage.Screen(ConnectorRoute("github", builtinOwner ?: queryManager))
                    "phone" -> HubPage.Screen(SettingsPageRoute(SettingsPage.PhoneData))
                    "weekly-review" -> HubPage.Screen(WeeklyReviewSettingsRoute(manager = builtinOwner ?: queryManager))
                    else -> HubPage.Screen(SettingsPageRoute(SettingsPage.Integrations))
                }
            }
            else -> HubPage.Screen(SettingsPageRoute(SettingsPage.Integrations))
        }
    }

    /** The message a conversation's link names; an empty anchor is no anchor. */
    private fun at(query: Query): String? = query.value("at")

    private fun knowledgeKind(value: String): KnowledgeKind? = KnowledgeKind.fromWire(value)

    private data class Base(val host: String, val port: Int, val path: String)

    /** A hub address as host, port and path prefix; an address without a scheme (`host:port`) is http. */
    private fun base(address: String): Base? {
        val value = address.trim().let { if ("://" in it) it else "http://$it" }
        val u = uri(value) ?: return null
        val host = u.host?.lowercase()?.trim('[', ']')?.takeIf { it.isNotEmpty() } ?: return null
        if (u.scheme?.lowercase() !in setOf("http", "https") || u.rawUserInfo != null) return null
        return Base(host, port(u), u.rawPath.orEmpty().trimEnd('/'))
    }

    private fun port(u: URI): Int = if (u.port >= 0) u.port else if (u.scheme.equals("https", ignoreCase = true)) 443 else 80

    private fun uri(value: String): URI? = try { URI(value) } catch (_: java.net.URISyntaxException) { null }

    /** Query values use form decoding (`+` is a space); path segments do not. */
    private fun query(raw: String?): Query? = try {
        val values = linkedMapOf<String, String>()
        for (part in raw.orEmpty().split('&').filter { it.isNotEmpty() }) {
            val name = decode(part.substringBefore('='))
            if (name !in values) values[name] = decode(part.substringAfter('=', ""))
        }
        Query(values)
    } catch (_: IllegalArgumentException) { null }

    private data class Query(private val values: Map<String, String>) {
        fun value(name: String): String? = values[name]?.takeIf { it.isNotEmpty() }
    }

    private fun segments(path: String?): List<String>? = try {
        path.orEmpty().split('/').filter { it.isNotEmpty() }.map { URLDecoder.decode(it.replace("+", "%2B"), "UTF-8") }
    } catch (_: IllegalArgumentException) { null }

    private fun decode(value: String): String = URLDecoder.decode(value, "UTF-8")

    private fun String.unsafeSegment(): Boolean = any { it == '\\' || it.isISOControl() }

    private fun String.safeRoute(): Boolean = startsWith("/") && !startsWith("//") &&
        none { it == '\\' || it.isISOControl() }

    private fun rejected(reason: Reason) = Result.Rejected(reason)
}
