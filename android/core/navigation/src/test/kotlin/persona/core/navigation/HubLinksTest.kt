package persona.core.navigation

import org.junit.Assert.*
import org.junit.Test

class HubLinksTest {
    private val hub = "http://hub.example.com:18660"
    private val hubs = listOf(hub, "https://[2001:db8::1]:18661", "192.0.2.10:18660")

    private fun page(url: String, on: List<String> = hubs) = HubLinks.page(url, on)

    @Test fun opensTheLinksTheAssistantWrites() {
        assertEquals(HubPage.Agent("m1", "6f1c3a2e-0000-4000-8000-000000000001"),
            page("$hub/s/m1/6f1c3a2e-0000-4000-8000-000000000001"))
        assertEquals(HubPage.Screen(TodoDetailRoute("todo_1")), page("$hub/todos?id=todo_1"))
        assertEquals(HubPage.Conversation("abc-1"), page("$hub/persona/abc-1"))
    }

    @Test fun ignoresTheQueryAndFragment() {
        assertEquals(HubPage.Agent("m1", "abc-1"), page("$hub/s/m1/abc-1?view=chat#item-42"))
        assertEquals(HubPage.Conversation("abc-1"), page("$hub/persona/abc-1#at"))
        assertEquals(HubPage.Screen(TodoDetailRoute("todo 1")), page("$hub/todos?view=x&id=todo%201"))
    }

    @Test fun aMessageOfAConversation() {
        // Claude's item ids hold `#`: the hub query-escapes them (#2531)
        assertEquals(HubPage.Agent("m1", "abc-1", "a1b2#3"), page("$hub/s/m1/abc-1?at=a1b2%233"))
        assertEquals(HubPage.Agent("m1", "abc-1", "item-42"), page("$hub/s/m1/abc-1?view=chat&at=item-42#x"))
        assertEquals(HubPage.Agent("m1", "abc-1", "item-42"), page("$hub/t/m1/space/slot/abc-1?at=item-42"))
        assertEquals(HubPage.Conversation("abc-1", "item 7"), page("$hub/persona/abc-1?at=item+7"))
        assertEquals(HubPage.Conversation("abc-1", "item-7"), page("$hub/persona/abc-1?at=item-7"))
        // an empty anchor is no anchor; Persona's own page has no message to land on
        assertEquals(HubPage.Agent("m1", "abc-1"), page("$hub/s/m1/abc-1?at="))
        assertEquals(HubPage.Conversation(null), page("$hub/persona?at=item-7"))
        assertEquals(HubPage.Screen(TodoDetailRoute("todo_1")), page("$hub/todos?id=todo_1&at=item-7"))
    }

    @Test fun decodesPathSegments() {
        assertEquals(HubPage.Agent("mac book", "a+b"), page("$hub/s/mac%20book/a+b"))
        assertNull(page("$hub/s/m1/%E0%A4%A"))
    }

    @Test fun knowsTheOtherPages() {
        assertEquals(HubPage.Agent("m1", "abc-1"), page("$hub/t/m1/space/slot/abc-1"))
        assertEquals(HubPage.Screen(AgentsRoute), page("$hub/t/m1/space/slot"))
        assertEquals(HubPage.Conversation(null), page(hub))
        assertEquals(HubPage.Conversation(null), page("$hub/"))
        assertEquals(HubPage.Conversation(null), page("$hub/persona"))
        assertEquals(HubPage.NewConversation, page("$hub/persona/new"))
        assertEquals(HubPage.Screen(TodoDetailRoute("todo_1")), page("$hub/todos/todo_1"))
        assertEquals(HubPage.Screen(TodosRoute), page("$hub/todos"))
        assertEquals(HubPage.Knowledge("docs"), page("persona://kb/docs"))
        assertEquals(HubPage.KnowledgeEntry("docs", "notes/plan.md"), page("persona://kb/docs/notes/plan.md"))
        assertNull(page("persona://kb/unknown"))
        assertEquals(HubPage.Screen(InboxRoute), page("$hub/inbox"))
        assertEquals(HubPage.Screen(InboxItemRoute("mail:1")), page("$hub/inbox/mail:1"))
        assertEquals(HubPage.Screen(AgentsRoute), page("$hub/agents"))
        assertEquals(HubPage.Screen(SettingsRoute), page("$hub/settings"))
        assertEquals(HubPage.Screen(MachinesRoute), page("$hub/machines"))
        assertEquals(HubPage.Screen(MachineDetailRoute("m1")), page("$hub/machines/m1"))
    }

    /** Dashboards (#15017): the reserved extension `-pages` opens as an extension page; its title comes from the page. */
    @Test fun dashboardsPagesOpenAsExtensionPages() {
        val page = HubPage.Screen(ExtensionUiRoute("-pages", "pg_0123456789abcdef", ""))
        assertEquals(page, page("$hub/extension/-pages/pg_0123456789abcdef"))
        assertEquals(HubPage.Screen(ExtensionUiRoute("-pages", "index", "")), page("$hub/extension/-pages/index"))
        val opened = HubLinks.parse("persona://open/extension/-pages/pg_0123456789abcdef", emptyList())
        assertEquals(page, (opened as HubLinks.Result.Page).page)
    }

    @Test fun legacyAndCanonicalSentLinksOpenTheNestedLedger() {
        val sent = HubPage.Screen(SettingsPageRoute(SettingsPage.Sent))
        listOf("/settings?tab=sent", "/settings/sent", "/settings/sent/", "/settings?tab=connectors&connector=-sent").forEach {
            assertEquals(it, sent, page("$hub$it"))
        }
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.Connectors)), page("$hub/settings?tab=connectors"))
        assertNull(page("$hub/settings/sent/more"))
        assertNull(page("https://other.example.com/settings/sent"))
    }

    @Test fun webSettingsTabLinksResolvePromotedAndGroupedPages() {
        assertEquals(HubPage.Screen(SavedPromptsRoute), page("$hub/settings?tab=prompts"))
        assertEquals(HubPage.Screen(AssistantRepositoriesRoute), page("$hub/settings?tab=repositories"))
        assertEquals(HubPage.Screen(AssistantSkillsRoute), page("$hub/settings?tab=skills"))
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.Triage)), page("$hub/settings?tab=automation"))
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.StandingAuthorizations)), page("$hub/settings?tab=safety"))
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.StandingAuthorizations)), page("$hub/settings?tab=permissions"))
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.General)), page("$hub/settings?tab=general"))
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.Appearance)), page("$hub/settings?tab=appearance"))
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.Advanced)), page("$hub/settings?tab=advanced"))
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.Labs)), page("$hub/settings?tab=labs"))
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.Labs)), page("$hub/settings/labs"))
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.Labs)), page("persona://open/settings/labs"))
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.Labs)), page("persona://settings/labs"))
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.Managers)), page("$hub/settings?tab=managers"))
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.Devices)), page("$hub/settings?tab=devices"))
    }

    @Test fun webIntegrationsAndSourcesLinksResolveUnifiedAndChildDestinations() {
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.Integrations)), page("$hub/settings?tab=integrations"))
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.Integrations)), page("$hub/settings/integrations"))
        assertEquals(HubPage.Screen(ExtensionMarketRoute), page("$hub/settings?tab=integrations&integration=-market"))
        assertEquals(HubPage.Screen(ExtensionMarketsRoute), page("$hub/settings?tab=integrations&integration=-markets"))
        assertEquals(
            HubPage.Screen(ExtensionCatalogRoute("official", "chat-ext", "work")),
            page("$hub/settings?tab=integrations&integration=-market/official/chat-ext@work"),
        )
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.Sent)), page("$hub/settings?tab=integrations&integration=-sent"))
        assertEquals(
            HubPage.Screen(ExtensionUiRoute(persona.core.contracts.api.SUBSCRIPTIONS_UI, "pages", "")),
            page("$hub/settings?tab=integrations&integration=-sources"),
        )
        assertEquals(
            HubPage.Screen(ExtensionUiRoute(persona.core.contracts.api.SUBSCRIPTIONS_UI, "pages", "", state = """{"c":"github"}""", manager = "work")),
            page("$hub/settings?tab=integrations&integration=-sources%2F%257B%2522c%2522%253A%2522github%2522%257D&manager=work"),
        )
        assertEquals(
            HubPage.Screen(ExtensionRoute("larkx", manager = "work")),
            page("$hub/settings?tab=integrations&integration=ext:larkx@work"),
        )
        assertEquals(
            HubPage.Screen(ExtensionUiRoute("larkx", "home", "", manager = "work")),
            page("$hub/settings?tab=integrations&integration=ext:larkx@work/ui/home"),
        )
        assertEquals(
            HubPage.Screen(ChannelRoute("wechat")),
            page("$hub/settings?tab=integrations&integration=channel:wechat"),
        )
        assertEquals(
            HubPage.Screen(ConnectorRoute("github", "work")),
            page("$hub/settings?tab=integrations&integration=connector:github&manager=work"),
        )
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.Mail)), page("$hub/settings?tab=integrations&integration=builtin:mail"))
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.Feishu)), page("$hub/settings?tab=integrations&integration=builtin:feishu"))
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.FeishuBot)), page("$hub/settings?tab=integrations&integration=builtin:feishu-bot"))
        assertEquals(HubPage.Screen(ConnectorRoute("imessage", null)), page("$hub/settings?tab=integrations&integration=builtin:imessage"))
        assertEquals(HubPage.Screen(SettingsPageRoute(SettingsPage.PhoneData)), page("$hub/settings?tab=integrations&integration=builtin:phone"))
        assertEquals(
            HubPage.Screen(ExtensionUiRoute(persona.core.contracts.api.SUBSCRIPTIONS_UI, "pages", "", state = "s1", manager = "work")),
            page("$hub/settings?tab=sources&state=s1&manager=work"),
        )
        assertEquals(
            HubPage.Screen(ExtensionUiRoute(persona.core.contracts.api.SUBSCRIPTIONS_UI, "pages", "", state = "s2")),
            page("$hub/settings/sources?state=s2"),
        )
    }

    @Test fun savedPromptsRepositoriesAndSkillsParentRestoreRemainIntact() {
        for (route in listOf<androidx.navigation3.runtime.NavKey>(SavedPromptsRoute, AssistantRepositoriesRoute, AssistantSkillsRoute)) {
            val resolved = Router().parse(RouteInput.Internal(route))
            assertEquals(route, resolved?.key)
            val stack = mutableListOf(AssistantRoute, route)
            restoreSecondaryParents(stack)
            assertEquals(listOf(AssistantRoute, SettingsRoute, route), stack)
        }
    }

    @Test fun taskReportLinksOpenTheNativeReader() {
        val expected = HubPage.Screen(TaskReportRoute("todo 1", "rpt+1", "team a"))
        val links = listOf(
            "$hub/report/todo%201/rpt%2B1?manager=team%20a",
            "persona://open/report/todo%201/rpt%2B1?manager=team%20a#ignored",
            "persona://open?route=%2Freport%2Ftodo%25201%2Frpt%252B1%3Fmanager%3Dteam%2520a",
        )
        links.forEach { assertEquals(it, expected, page(it)) }
        assertEquals(
            HubPage.Screen(TaskReportRoute("t1", "r1")),
            page("$hub/report/t1/r1?manager=%20&unknown=dropped"),
        )
        val parsed = HubLinks.parse(
            "persona://open/report/t1/r1?manager=work&hub=hub-b",
            listOf(HubLinks.Hub("hub-b", emptyList())),
        )
        assertEquals(HubLinks.Result.Page(HubPage.Screen(TaskReportRoute("t1", "r1", "work")), "hub-b"), parsed)
    }

    @Test fun taskReportLinksRejectEmptyTraversalAndNonCanonicalSegments() {
        val invalid = listOf(
            "/report/t1", "/report/t1/r1/extra", "/report/t1/r1/", "/report//r1", "/report/t1//r1",
            "/report//t1/r1", "/report/%20/r1", "/report/t1/%20", "/report/t1/%2E", "/report/%2E%2E/r1",
            "/report/t1/a%2Fb", "/report/a%2Fb/r1", "/report/t1/a%5Cb", "/report/t1/%00", "/report/t1/%E0%A4%A",
            "/report/t1/r1?manager=bad%0A",
        )
        invalid.forEach { path ->
            assertNull("web $path", page("$hub$path"))
            assertNull("app $path", page("persona://open$path"))
        }
        val traversal = HubLinks.parse("persona://open/report/t1/%2e%2e", emptyList())
        assertEquals(HubLinks.Result.Rejected(HubLinks.Reason.Unsafe), traversal)
        val slash = HubLinks.parse("$hub/report/t1/a%2Fb", listOf(HubLinks.Hub("", hubs)))
        assertEquals(HubLinks.Result.Rejected(HubLinks.Reason.NotAPage), slash)
    }

    @Test fun leavesPagesWithoutAScreenToTheWeb() {
        listOf(
            "/s/m1", "/s/m1/abc-1/more", "/kb/spells/x", "/admin", "/api/v1/sessions", "/assets/app.js",
            "/persona/abc/more", "/todos/a/b", "/extension/x",
            "/health", "/health/sleep", "/tracks/work", "/tracks/new",
            "/agents/archived", "/requests/req-1",
            "/overview/more", "/starred/more", "/workspace-board/more", "/routines/more",
            "/space/m1", "/space/m1/s1/more", "/space/a%2Fb/s1",
            "/terminal/m1", "/terminal/m1/sess-1/more",
            "/subscriptions/more",
            "/personal-todos/unknown", "/personal-todos/items/pt-1", "/personal-todos/items/pt-1/more",
            "/personal-todos/calendar/bogus", "/personal-todos/calendar/week/not-a-date",
        ).forEach { assertNull(it, page("$hub$it")) }
    }

    @Test fun opensExistingNativeWebPagesAndAppLinks() {
        val expected = listOf(
            "/overview" to HubPage.Screen(OverviewRoute),
            "/starred" to HubPage.Screen(StarredMessagesRoute),
            "/workspace-board" to HubPage.Screen(WorkspaceBoardRoute),
            "/routines" to HubPage.Screen(SidebarScheduleRoute),
            "/personal-todos" to HubPage.Screen(PersonalTodosRoute),
            "/personal-todos/list" to HubPage.Screen(PersonalTodosRoute),
            "/personal-todos/board" to HubPage.Screen(PersonalTodosRoute),
            "/personal-todos/calendar" to HubPage.Screen(PersonalTodosRoute),
            "/personal-todos/calendar/week" to HubPage.Screen(PersonalTodosRoute),
            "/personal-todos/calendar/week/2026-12-09?manager=work" to HubPage.Screen(PersonalTodosRoute),
            "/personal-todos/calendar/default/2026-12-09" to HubPage.Screen(PersonalTodosRoute),
            "/personal-todos/items/pt%201?manager=work" to HubPage.Screen(PersonalTodoDetailRoute("work", "pt 1")),
            "/todos?view=calendar&mode=week&date=2026-12-09" to HubPage.Screen(PersonalTodosRoute),
            "/todos?view=calendar&id=todo_1" to HubPage.Screen(TodoDetailRoute("todo_1")),
            "/space/mac%201/my%20space" to HubPage.Screen(SpaceRoute("mac 1/my space", "my space")),
            "/space/m1/work%2Fsub" to HubPage.Screen(SpaceRoute("m1/work/sub", "work/sub")),
            "/terminal" to HubPage.Screen(TerminalPanesRoute),
            "/terminal?view=terminals" to HubPage.Screen(TerminalPanesRoute),
            "/terminal/m1/sess-1" to HubPage.Screen(TerminalRoute("m1", "sess-1")),
            "/terminal/mac%201/pane%3Ap+1" to HubPage.Screen(TerminalRoute("mac 1", "pane:p+1")),
            "/subscriptions" to HubPage.Screen(ExtensionUiRoute(persona.core.contracts.api.SUBSCRIPTIONS_UI, "pages", "")),
            "/subscriptions?state=%7B%22ext%22%3A%22apps%22%7D&manager=work" to HubPage.Screen(
                ExtensionUiRoute(persona.core.contracts.api.SUBSCRIPTIONS_UI, "pages", "", state = """{"ext":"apps"}""", manager = "work"),
            ),
        )
        for ((path, expectedPage) in expected) {
            assertEquals("web $path", expectedPage, page("$hub$path"))
            assertEquals("open $path", expectedPage, page("persona://open$path"))
        }
        assertEquals(
            HubPage.Screen(SpaceRoute("m1/work", "work")),
            page("persona://open?route=%2Fspace%2Fm1%2Fwork"),
        )
        assertEquals(
            HubPage.Screen(TerminalRoute("m1", "pane:p-1")),
            page("persona://open?route=%2Fterminal%2Fm1%2Fpane%253Ap-1"),
        )
    }

    @Test fun parsesAllDeclaredPersonaPageHostsAndRoutesThem() {
        val hubProfile = listOf(HubLinks.Hub("hub-1", listOf(hub)))
        assertEquals(
            HubLinks.Result.Page(HubPage.Agent("m1", "s1", itemId = "msg#1", view = "term"), "hub-1"),
            HubLinks.parse("persona://session/m1/s1?at=msg%231&view=term&hub=hub-1", hubProfile),
        )
        assertEquals(
            HubLinks.Result.Page(HubPage.Screen(TodoDetailRoute("todo 1")), "hub-1"),
            HubLinks.parse("persona://task/todo%201?hub=hub-1", hubProfile),
        )
        assertEquals(
            HubLinks.Result.Page(HubPage.Knowledge("docs")),
            HubLinks.parse("persona://kb/docs", hubProfile),
        )
        assertEquals(
            HubLinks.Result.Page(HubPage.KnowledgeEntry("docs", "notes/plan.md")),
            HubLinks.parse("persona://kb/docs/notes/plan.md", hubProfile),
        )
        assertEquals(
            HubLinks.Result.Page(HubPage.Screen(SettingsPageRoute(SettingsPage.Sent))),
            HubLinks.parse("persona://settings/sent", hubProfile),
        )
        assertEquals(
            HubLinks.Result.Page(HubPage.Screen(SettingsPageRoute(SettingsPage.Labs))),
            HubLinks.parse("persona://settings/labs", hubProfile),
        )
        assertEquals(
            HubLinks.Result.Page(HubPage.Screen(ExtensionRoute("github"))),
            HubLinks.parse("persona://settings/extensions/github", hubProfile),
        )
        assertEquals(
            HubLinks.Result.Page(HubPage.Screen(ExtensionUiRoute("weather", "today", "", state = """{"d":1}"""))),
            HubLinks.parse("persona://extension/weather/today?state=%7B%22d%22%3A1%7D", hubProfile),
        )
        assertEquals(
            HubLinks.Result.Rejected(HubLinks.Reason.External),
            HubLinks.parse("persona://task/todo_1?hub=unknown-hub", hubProfile),
        )
        assertEquals(
            HubLinks.Result.Rejected(HubLinks.Reason.Unsafe),
            HubLinks.parse("persona://session/m1/s1%00bad", hubProfile),
        )
        assertEquals(
            HubLinks.Result.Rejected(HubLinks.Reason.NotAPage),
            HubLinks.parse("persona://session/m1", hubProfile),
        )
        assertEquals(
            HubLinks.Result.Rejected(HubLinks.Reason.NotAPage),
            HubLinks.parse("persona://extension/weather", hubProfile),
        )

        val router = Router()
        assertEquals(OverviewRoute, router.parse(RouteInput.DeepLink("persona://open/overview"))?.key)
        assertEquals(AppTab.Persona, router.parse(RouteInput.DeepLink("persona://open/overview"))?.tab)
        assertEquals(StarredMessagesRoute, router.parse(RouteInput.DeepLink("persona://open/starred"))?.key)
        assertEquals(WorkspaceBoardRoute, router.parse(RouteInput.DeepLink("persona://open/workspace-board"))?.key)
        assertEquals(SidebarScheduleRoute, router.parse(RouteInput.DeepLink("persona://open/routines"))?.key)
        assertEquals(PersonalTodosRoute, router.parse(RouteInput.DeepLink("persona://open/personal-todos"))?.key)
        assertEquals(
            PersonalTodoDetailRoute("work", "pt-1"),
            router.parse(RouteInput.DeepLink("persona://open/personal-todos/items/pt-1?manager=work"))?.key,
        )
        val space = router.parse(RouteInput.DeepLink("persona://open/space/m1/app"))
        assertEquals(AppTab.Agents, space?.tab)
        assertEquals(SpaceRoute("m1/app", "app"), space?.key)
        val panes = router.parse(RouteInput.DeepLink("persona://open/terminal"))
        assertEquals(AppTab.Agents, panes?.tab)
        assertEquals(TerminalPanesRoute, panes?.key)
        val terminal = router.parse(RouteInput.DeepLink("persona://open/terminal/m1/pane:p-1"))
        assertEquals(AppTab.Agents, terminal?.tab)
        assertEquals(TerminalRoute("m1", "pane:p-1"), terminal?.key)
        assertEquals(
            TodoDetailRoute("t-1"),
            router.parse(RouteInput.DeepLink("persona://task/t-1"))?.key,
        )
        assertEquals(
            ExtensionRoute("github"),
            router.parse(RouteInput.DeepLink("persona://settings/extensions/github"))?.key,
        )
        assertEquals(
            ExtensionUiRoute("weather", "today", ""),
            router.parse(RouteInput.DeepLink("persona://extension/weather/today"))?.key,
        )
    }

    @Test fun androidManifestDeclaresEveryPersonaPageHostSupportedByHubLinks() {
        val manifest = java.io.File(
            System.getProperty("persona.repo.root"),
            "android/app/src/main/AndroidManifest.xml",
        ).readText()
        val declared = Regex("""android:scheme="persona"\s+android:host="([^"]+)"""")
            .findAll(manifest)
            .map { it.groupValues[1] }
            .toSet()
        val missing = HubLinks.pageHosts - declared
        assertTrue(
            "AndroidManifest.xml is missing persona:// hosts handled by HubLinks: $missing (declared: $declared)",
            missing.isEmpty(),
        )
    }

    @Test fun onlyOnTheHubsOwnAddresses() {
        assertNull(page("http://other.example.com:18660/s/m1/abc-1"))
        assertNull(page("http://hub.example.com/s/m1/abc-1"))
        assertNull(page("http://hub.example.com:18661/s/m1/abc-1"))
        assertNull(page("$hub/s/m1/abc-1", emptyList()))
        assertNull(page("http://user@hub.example.com:18660/s/m1/abc-1"))
        assertEquals(HubPage.Agent("m1", "abc-1"), page("persona://session/m1/abc-1"))
        assertNull(page("not a url"))
        // the host's case, IPv6 literals, an address given without a scheme, and the default ports
        assertEquals(HubPage.Agent("m1", "a"), page("http://HUB.example.com:18660/s/m1/a"))
        assertEquals(HubPage.Agent("m1", "a"), page("https://[2001:db8::1]:18661/s/m1/a"))
        assertEquals(HubPage.Agent("m1", "a"), page("http://192.0.2.10:18660/s/m1/a"))
        assertEquals(HubPage.Agent("m1", "a"), page("https://hub.example.com/s/m1/a", listOf("https://hub.example.com")))
        assertEquals(HubPage.Agent("m1", "a"), page("https://hub.example.com:443/s/m1/a", listOf("https://hub.example.com/")))
    }

    @Test fun aHubUnderASubPathServesItsPagesThere() {
        val proxied = listOf("https://proxy.example.com/persona/")
        assertEquals(HubPage.Agent("m1", "a"), page("https://proxy.example.com/persona/s/m1/a", proxied))
        assertEquals(HubPage.Conversation(null), page("https://proxy.example.com/persona", proxied))
        assertNull(page("https://proxy.example.com/s/m1/a", proxied))
        assertNull(page("https://proxy.example.com/personas/s/m1/a", proxied))
    }

    @Test fun notificationsAndInboxHistoryLinksOpenHistoryAtOptionalFocus() {
        assertEquals(HubPage.Screen(InboxHistoryRoute()), page("$hub/notifications"))
        assertEquals(HubPage.Screen(InboxHistoryRoute("ntf-42")), page("$hub/notifications/ntf-42"))
        assertEquals(HubPage.Screen(InboxHistoryRoute("run:r2")), page("$hub/notifications/run%3Ar2"))
        assertEquals(HubPage.Screen(InboxHistoryRoute()), page("$hub/inbox?view=history"))
        assertEquals(HubPage.Screen(InboxHistoryRoute("ntf-42")), page("$hub/inbox?view=history&focus=ntf-42"))
        assertEquals(HubPage.Screen(InboxHistoryRoute()), page("persona://open/notifications"))
        assertEquals(HubPage.Screen(InboxHistoryRoute("ntf-7")), page("persona://open/notifications/ntf-7"))
        assertEquals(HubPage.Screen(InboxHistoryRoute("ntf-9")), page("persona://open/inbox?view=history&focus=ntf-9"))
        assertEquals(HubPage.Screen(InboxHistoryRoute("ntf-11")), page("persona://open?route=%2Fnotifications%2Fntf-11"))
        assertEquals(HubPage.Screen(InboxHistoryRoute("ntf-12")), page("persona://open?route=%2Finbox%3Fview%3Dhistory%26focus%3Dntf-12"))
        assertEquals(HubPage.Screen(InboxRoute), page("$hub/inbox?view=list"))
        assertNull(page("$hub/notifications/a/b"))

        val router = Router()
        val resolved = router.parse(RouteInput.DeepLink("persona://open/notifications/ntf-42"))
        assertNotNull(resolved)
        assertEquals(AppTab.Persona, resolved!!.tab)
        assertEquals(InboxRoute, resolved.key)
        assertTrue(resolved.inboxHistory)
        assertEquals("ntf-42", resolved.inboxHistoryFocus)

        val resolvedInboxHistory = router.parse(RouteInput.DeepLink("persona://open/inbox?view=history&focus=run%3A9"))
        assertNotNull(resolvedInboxHistory)
        assertEquals(AppTab.Persona, resolvedInboxHistory!!.tab)
        assertEquals(InboxRoute, resolvedInboxHistory.key)
        assertTrue(resolvedInboxHistory.inboxHistory)
        assertEquals("run:9", resolvedInboxHistory.inboxHistoryFocus)
    }

    @Test fun tokenlessFileOpenLinksParseCleanlyWithoutExpectingToken() {
        // Direct machine+path form copied from web conversations (`web/src/lib/url-sign.ts` `fileOpenRoutePath`).
        assertEquals(
            HubPage.Screen(
                HubFileRoute(
                    machineId = "m1",
                    path = "/repo/report.pdf",
                    cwd = "/repo",
                    inline = true,
                    fileName = "report.pdf",
                ),
            ),
            page("$hub/file?machine=m1&path=%2Frepo%2Freport.pdf&cwd=%2Frepo&inline=1&name=report.pdf"),
        )
        assertEquals(
            HubPage.Screen(HubFileRoute(machineId = "m1", path = "notes.md", download = true)),
            page("$hub/file?machine=m1&path=notes.md&download=1&inline=1"),
        )
        assertEquals(
            HubPage.Screen(HubFileRoute(machineId = "m1", path = "a.txt")),
            page("persona://open/file?machine=m1&path=a.txt"),
        )

        // Target form for machine file downloads extracts machine+path for native authenticated opening.
        assertEquals(
            HubPage.Screen(
                HubFileRoute(
                    machineId = "mac 1",
                    path = "docs/spec.pdf",
                    cwd = "/work",
                    targetApiPath = "/api/v1/machines/mac%201/file/download?path=docs%2Fspec.pdf&cwd=%2Fwork",
                    download = true,
                    fileName = "spec.pdf",
                ),
            ),
            page("$hub/file?target=%2Fapi%2Fv1%2Fmachines%2Fmac%25201%2Ffile%2Fdownload%3Fpath%3Ddocs%252Fspec.pdf%26cwd%3D%252Fwork&download=1&name=spec.pdf"),
        )

        // General allowed `/api/v1/...` target form (e.g. session image, mail attachment, remote-image).
        assertEquals(
            HubPage.Screen(
                HubFileRoute(
                    targetApiPath = "/api/v1/sessions/s1/image?name=a.png",
                    inline = false,
                ),
            ),
            page("$hub/file?target=%2Fapi%2Fv1%2Fsessions%2Fs1%2Fimage%3Fname%3Da.png"),
        )
        assertEquals(
            HubPage.Screen(
                HubFileRoute(
                    targetApiPath = "/api/v1/remote-image?url=https%3A%2F%2Fexample.com%2Fa.png",
                    inline = false,
                ),
            ),
            page("$hub/file?target=%2Fapi%2Fv1%2Fremote-image%3Furl%3Dhttps%253A%252F%252Fexample.com%252Fa.png"),
        )
        assertEquals(
            HubPage.Screen(
                HubFileRoute(
                    targetApiPath = "/api/v1/remote-image/thumb?id=1",
                    inline = false,
                ),
            ),
            page("$hub/file?target=%2Fapi%2Fv1%2Fremote-image%2Fthumb%3Fid%3D1"),
        )

        // Rejects unsafe targets, disallowed API prefixes (including lookalike prefix), traversal, and embedded credentials.
        assertNull(page("$hub/file"))
        assertNull(page("$hub/file?machine=m1"))
        assertNull(page("$hub/file?target=%2Fapi%2Fv1%2Fauth%2Ftokens"))
        assertNull(page("$hub/file?target=%2Fapi%2Fv1%2Fremote-image-evil%3Furl%3Dhttps%253A%252F%252Fexample.com%252Fa.png"))
        assertNull(page("$hub/file?target=%2Fapi%2Fv1%2Fmachines%2F..%2Fauth%2Ftokens"))
        assertNull(page("$hub/file?target=%2Fapi%2Fv1%2Fsessions%2Fs1%2Fimage%3Fname%3Da.png%26token%3Djd_leak"))
        assertNull(page("$hub/file?target=%2Fapi%2Fv1%2Fsessions%2Fs1%2Fimage%3Fname%3Da.png%26SIG%3Dv1.a.b"))
        assertNull(page("$hub/file?target=https%3A%2F%2Fevil.example.com%2Fapi%2Fv1%2Fsessions%2Fs1"))

        val router = Router()
        val resolved = router.parse(RouteInput.DeepLink("persona://open/file?machine=m1&path=report.pdf"))
        assertNotNull(resolved)
        assertEquals(AppTab.Persona, resolved!!.tab)
        assertEquals(HubFileRoute(machineId = "m1", path = "report.pdf"), resolved.key)
    }
}
