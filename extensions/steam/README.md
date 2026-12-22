# Steam

Steam 0.3.43 lets you browse the public Store, watch prices locally, plan sale budgets, organize scenario game collections, and maintain spoiler-safe living guides in **Personal › Steam**, even before connecting an account. A SteamID64 adds your public Steam wishlist. A personal Web API key adds your profile, recently played games, searchable library, local game annotations, achievements and playtime recap. Friends Radar, Inbox alerts and gaming profile memory are optional.

Steam displays saved snapshots immediately and refreshes expired entries in the background. Updates redraw the Steam page and Overview card automatically. Steam looks up missing artwork for visible library, recently played, and wishlist games. Cover paths and image bytes survive restarts, including hashed paths for modern titles. The disk budget for images and data defaults to 256 MiB and can be set to 32–2,048 MiB under **Advanced**. The image cache can hold up to 8,192 files. Open **Storage & cache** under **Library › Steam settings** in any account mode to inspect protected essential data alongside rebuildable caches, clear only rebuildable caches without touching ratings, notes, price targets, or history, or jump straight to **Settings › Extensions › Steam** to adjust the cache limit. [Refresh and storage behavior](../../docs/extensions/steam.md#refresh-and-storage) · [Issue #1484](https://github.com/nwverse/persona-extensions/issues/1484)

The four tabs remain **Today**, **Library**, **Wishlist**, and **Discover**. **Today**, **Library**, and **Discover** link cleanly to **My Collections**, **My guides / Wiki**, and **Classic topics & drills** (including Mahjong Soul) without adding a fifth primary tab. **Wishlist** mounts your active **Sale purchase list** beside Deal Radar and **Sale budget**, while **Library** mounts **Backlog clearing** and **Achievement route** entries alongside **Insights & recap**. Without an account, Steam opens Discover first; local collections, guides, and Mahjong Soul remain available.

## Scenario collections, living guides and workspace collaboration

- **Scenario collections & three-layer preferences**: Create persistent local lists for **3-Player Co-op**, **Solo Relax**, **Deck Commute**, **Sale Decisions**, **Backlog Clear**, or custom scenarios. Track games across four states (**Candidate**, **Shortlisted**, **Played**, **Rejected**) with explicit rejection reasons. Your **Preference Profile** keeps global rules and protected hard exclusions separate from per-collection scene rules and one-off session constraints—AI cannot silently relax global hard exclusions.
- **Spoiler-safe living guides & local Wiki**: Build stage-by-stage local guides without requiring AI. Advance stages as you play, filter chapters and Wiki entries by spoiler policy (**Current stage only**, **Allow next stage**, or **Unrestricted**), browse builds and comparison tables, record personal notes that AI revisions never overwrite, and verify entries against cached official patch updates.
- **Three integrated scenarios**: **Sale purchase lists** reuse deterministic local budgets and target prices; **Achievement routes** project pinned sprint targets and confirmed Steam unlock progress inside your living guide without fabricating Steam state; **Backlog clearing lists** reuse Tonight's Pick ranking and scoped monthly playtime recaps.
- **Bound side-panel collaboration**: Open **Discuss this collection** or **Discuss this guide or Wiki entry** to collaborate in a Persona side panel or sheet bound to that exact object (or fall back to an editable `persona://compose` draft on older clients). Bound threads read scoped excerpts through `steam_workspace_read` and propose revision-checked incremental updates through `steam_workspace_apply`, which always requires explicit user approval and leaves personal notes, reading progress, and global preferences untouched.

**My guides** puts pinned guides first, then recently read guides. Open a saved guide from there, **Today**, or a game page to resume the last chapter. If that chapter is gone, the guide opens at the beginning. Reading and pinning do not change the revision date. When a cached official update is newer than the guide, the guide shows the headline and date. Opening a guide never waits for Steam news or starts an AI conversation.

Everyday pages use Persona UI DSL v8–v15. On v15, guide and Store tabs, Tonight filters, co-op modes and eligible recap periods switch locally. Earlier clients use extension-handled controls. The host handles detail navigation: **Back** restores the previous list and **Refresh** stays on the detail page.

The Mahjong Soul hand analyzer and practice drills run locally. Only the interactive Web table uses the offline Static Web Bundle. Other clients use the regular Steam UI. [Guides and Mahjong Soul](../../docs/extensions/steam.md#guides-and-mahjong-soul)

## Setup

Steam uses read-only requests and creates no Steam login sessions. Open **Setup steps** or **Open Settings** on the Connect card to choose an access tier. Connector status shows the active mode. Existing profile settings and Web API keys continue to work; the retired server-side QR sign-in setting is ignored. [Issue #1467](https://github.com/nwverse/persona-extensions/issues/1467) · [Issue #1480](https://github.com/nwverse/persona-extensions/issues/1480)

- **Public Store browse, search, and public news** work with zero account and zero API key. Search Store games, browse Featured Specials and Top Sellers, inspect game details, and save local price targets directly on **Personal › Steam**. Pass an AppID to `steam_game_news` for one game's updates.
- **Public access** uses a 17-digit SteamID64 or a `steamcommunity.com/profiles/<SteamID64>` URL in **Settings › Extensions › Steam**. Leave the key blank and set **My profile** and **Game details** to **Public** (and uncheck **Always keep my total playtime private even if users can see my game details**) so Steam can share the wishlist and playtime. You can browse prices, save local targets, and opt in to Inbox alerts, while a compact top banner explains how to unlock the full library later. [Your Steam profile](https://steamcommunity.com/my/) · [Steam privacy settings](https://steamcommunity.com/my/edit/settings)
- **Personal Web API key access** also accepts `steamcommunity.com/id/<vanity>` URLs or plain vanity names. Register a personal key (any domain label such as `localhost` works; requires a non-limited Steam account) and paste it into **Personal Steam Web API key (optional)**. The Hub stores it as an encrypted secret. The extension uses it only for reads and follows Steam's privacy settings. Set **Friends List** to **Public** if you enable Friends Radar. [Steam Web API key registration](https://steamcommunity.com/dev/apikey) · [Full Steam setup](../../docs/extensions/steam.md#setup)

## Settings layout

Steam 0.3.43 requires Persona Hub build `202612130046` or later. The Market retains a signed compatibility release for eligible older Hubs. [Compatible releases](../../docs/releases.md#compatible-releases)

Open **Settings › Extensions › Steam** for four groups of controls.

- **Account & connection** shows the Steam profile URL or SteamID64 and the optional personal Web API key together before setup.
- **Inbox & sync** groups Steam Inbox events, sale roundups, wishlist event types, the discount threshold, the daily event cap, and triage rules.
- The main settings form keeps all four feature toggles visible. These control Friends Radar, patch notes summaries, gaming profile memory export, and game discovery.
- **More configuration & advanced settings** holds the Store country or region override, memory export dimensions and item limit, and the discovery result limit.

Leave **Store country or region override** blank or select **Automatic** to use the public profile location when a key is configured and Steam shares it. Prices and searches default to `US` when that location is unavailable or the key is blank. Choose a region to compare prices or research games there. [Store country resolution](../../docs/extensions/steam.md#store-country-or-region)

## Local price watches and sale budgets

Open a Store game outside your wishlist and library. Choose **Watch price locally** to track price changes without a threshold, or edit the target and choose **Save and watch locally**. **Wishlist** lists local watches separately from the Steam wishlist. Open a row for details or use its menu to edit the target or stop watching. Clearing a threshold keeps the watch; stopping a watch keeps any saved threshold. Nothing changes on Steam.

Watches use the existing target file and its 200-entry limit per account. Watches made before setup stay separate. Prices normally refresh every 30 minutes in batches of up to 50 games. After setup, optional Inbox scans also check local watches. A confirmed wishlist or library match removes the duplicate watch. A currency change requires a new target confirmation. Matching an observed low is not a new record, and an individual target alert takes priority over a sale roundup.

Open **Sale budget** to enter an amount in the displayed Store currency. The planner combines the two lists by AppID and reports excluded free games, missing or stale prices, and other currencies. It considers met targets first, then larger discounts, new or matched local lows, and finally wishlist order (local watches follow in AppID order). It skips a game if it would exceed the remaining budget. Savings use known original prices only. This local calculation neither calls AI nor buys games.

## Achievements and game updates

**Achievements** reports the number of successfully scanned games against the owned library when available. Completion rates describe this sample, not every owned game.

- In game details, pin up to five locked achievements per game. **Insights & recap** checks games with pinned targets first within its 12-game scan, even below 75% completion. Pins are local to your Steam account. Steam-confirmed unlocks remove them; clearing a backlog annotation does not.
- Ask `steam_achievement_hunter` for one game's AppID to find the most commonly unlocked achievements you still need and see your recent unlocks. If Steam supplies only counts or the public unlock rates, the tool shows the progress Steam shares and global rankings. Locked hidden achievements display their hidden status with their names and descriptions withheld.
- Open **Personal › Steam › Recent official updates** to browse the latest headlines for your played games. Ask `steam_game_news` for a specific AppID or omit it to check up to four games by default. The tool uses recent playtime first and falls back to lifetime playtime if the recent list is empty or unavailable. [Tool arguments and limits](../../docs/extensions/steam.md#assistant-tools)

## Backlog and tonight's picks

Use **Next session** in the annotation editor to remember where to resume. The note appears in game details and on the current or most recent game in **Today**. **Tonight's Pick** ranks games locally: 4–5 stars raise a game's score, 1–2 stars lower it, and shared custom tags with other recent or highly rated games add a small bonus. The time and mood controls switch between precomputed picks on UI v15; older clients use the same ranking on the extension.

In **Personal › Steam**, sort **Game library** by **Playtime**, **Last played**, or **Name**, and filter by play status (**All**, **Played**, or **Unplayed 0m**) alongside search. Library rows show the official Steam last-played date when recorded and a compact personal star rating (`★ 1`–`★ 5`) harmonized with any local status badge. Open a game from the library or recently played list to view official Steam **Last played** separately from local **Annotation updated**, and edit its optional local status, personal rating (Unrated or 1–5 ★), personal note (up to 240 characters), and custom tags (comma- or space-separated, up to eight tags). The **Backlog & local progress** section shows library counts. Use **Clear annotation** in game details to remove status, rating, note, and tags without changing pinned achievements.

- `steam_library` lists or searches owned games. Sort by `playtime` (default), `last_played`, or `name` and use `play_status` to choose `all` (default), `played`, or `unplayed`. Steam supplies the optional `last_played_at` in UTC. Use lifetime minutes to identify zero-minute titles.
- `steam_backlog_summary` counts games by lifetime minutes, recent activity and local status. Pass `bucket`, `status`, or a page size to list games. Counts can overlap.
- `steam_backlog_mark` updates any of `status`, `rating`, `note`, and `tags` for one `appid`. Use 1–5 stars for `rating`, `0` to clear the rating, or `clear: true` with the AppID to remove the entire annotation. Omitted fields retain their values.
- `steam_tonight_pick` and its alias `steam_pick_game` rank games from your library by `available_minutes` and `mood` and give a reason for each pick. Filter by local `tag` or title `query`. The result contains five candidates by default, up to 20.

The library, backlog title lists and picks include local ratings and Steam last-played timestamps when available. Backlog annotations require the Web API key tier and are saved locally by SteamID64 in `PERSONA_EXTENSION_DATA_DIR/steam-store-v1/backlog.json`. [Tool arguments and storage details](../../docs/extensions/steam.md#backlog-and-tonights-picks) · [Issue #1470](https://github.com/nwverse/persona-extensions/issues/1470)

## Playtime recap

Open **Personal › Steam › Library › Insights & recap** or call `steam_playtime_recap`. Choose `month` (default), `quarter`, `year`, or `all` observed history, and set `top_n` from 1 to 20 (default 5). A comparison needs two complete local observations at least 24 hours apart within the selected period. The recap shows the actual UTC dates and the games present in both snapshots. New entries do not contribute their lifetime minutes to playtime gains, and removed games do not count as backlog progress. Without a comparable baseline, current totals and recent playtime are still available. [Recap periods and calculations](../../docs/extensions/steam.md#playtime-recap)

**Value** estimates library value from cached paid prices in the current Store currency, not purchase history. It counts unpriced games, free games and excluded foreign prices separately. The hourly ranking divides the same eligible prices by lifetime hours played, with a one-hour minimum.

## Gaming profile memory

With a personal Web API key, enable **Export gaming profile to assistant memory** to let Persona use a compact profile built from data already available locally. The four selectable dimensions are game and genre preferences, active games, backlog progress, and milestones. Preferences include examples of high-rated and low-rated or dropped games. Active games include official last-played dates when available. Genre data comes from previous Store game details reads, and achievement milestones use progress already read. Account identifiers, credentials, friends, personal notes and tags stay out of the export. Turning off export or clearing all dimensions returns zero entries, makes zero Steam requests, and uses zero extra context tokens. [Profile limits and Hub routing](../../docs/extensions/steam.md#gaming-profile-memory)

## Game research

Use `steam_store_tags` to find localized Store tags, `steam_store_search` to filter by gameplay, price, sale, language and platform, and `steam_game_details` to compare a shortlist. Search marks games in your library or wishlist when Steam shares those datasets. Details include current regional prices, Deck status, player modes, and overall and 30-day review percentages and counts. [Research arguments and data sources](../../docs/extensions/steam.md#game-research)

The **Steam game discovery** skill is an optional contribution. Enable it under **Settings › Extensions › Steam › Contributions**. Turning off **Steam game research tools and skill** hides the three tools and withdraws the skill from the assistant's next refresh.

The optional AI action in **Tonight's Pick** asks AI to choose only from games you own. This uses library tools, not Store research. **Today** and **Discover** instead ask AI to find new games and exclude owned titles. If Steam cannot confirm ownership, check the shortlist against your library.

Store discovery and guide creation use separate opt-in skills. If a required contribution is off or the extension cannot publish its skill, the entry opens Steam settings instead. Local setup enables an editable draft in a new Persona conversation, not automatic sending or confirmed tool access. The current SDK reports active contributions but not the target conversation’s permissions. Only a successful check for that session can confirm collaboration. A missing tool in chat does not mean the skill is off.

## Friends Radar

From **Today**, tap one friend or choose one to four friends to compare libraries. The result is the intersection of your games and every readable selected library. The page names skipped friends and explains why they were skipped. If none can be read, it does not present your own library as shared.

The mode filters use public Steam Store categories for the current page, with a 24-hour cache and bounded detail lookups. **All** includes single-player and unclassified games; **Co-op**, **Multiplayer** and **PvP** require matching categories. Missing Store data does not hide the ownership match. The UI supports four friends; the existing `steam_coop_overlap` tool still accepts up to five.

**Friends Radar** is off by default. Enable it in **Settings › Extensions › Steam** to show **Friends in game** on the Steam page and expose `steam_friends_radar` and `steam_coop_overlap`. While it is off, the extension sends zero friend requests and adds zero friend tool definitions to assistant context.

Friends Radar requires a personal Web API key and a public Steam Friends List. Steam privacy settings govern which friends' presence and game details are visible. The enabled radar saves friend rosters for six hours and presence for two minutes before revalidating them. Shared libraries are read for the current overlap request. [Friends Radar inputs, paging and privacy](../../docs/extensions/steam.md#friends-radar)

## Tools

The connector advertises these tools to coding Agents. The Hub's `memory_sources` routing uses profile entries for assistant conversation recall and withholds the extension's connector reads and data-directory discovery skill in that conversation. Open **Playtime recap** in the Steam page to see the same report from the UI. [Persona memory source routing](https://github.com/nwverse/persona/blob/main/docs/extensions/extensions.md#memory-sources)

| Tool | What it does |
| --- | --- |
| `steam_profile` | Reads visible player presence, current game and library count. |
| `steam_recent_games` | Reads playtime from the last two weeks. |
| `steam_library` | Lists, searches, sorts and filters owned games, with last-played times and personal ratings when available. |
| `steam_achievements` | Reads unlocked and total achievements for one game. |
| `steam_achievement_hunter` | Ranks locked achievements and lists dated unlocks. |
| `steam_game_news` | Reads recent official game updates, with optional plain-text excerpts. |
| `steam_wishlist` | Lists wishlist titles and regional prices. |
| `steam_wishlist_deals` | Checks deals, target prices, local lows and giveaways on demand. |
| `steam_backlog_summary` | Counts and filters games by progress and activity. |
| `steam_backlog_mark` | Saves or clears a local status, rating, note and tags. |
| `steam_tonight_pick`, `steam_pick_game` | Rank games for a time budget and mood. |
| `steam_playtime_recap` | Compares sampled playtime and local progress by period. |
| `steam_topic_list`, `steam_topic_get` | List saved guides or read a guide, optionally filtering sections and tables by keyword. |
| `steam_topic_context` | Read the latest guide or Mahjong review handoff and available cached progress. |
| `steam_topic_upsert`, `steam_topic_delete` | Edit local guide content without changing Steam. |
| `steam_workspace_read`, `steam_workspace_apply` | Read scoped excerpts for a bound collection or living guide and propose approval-gated incremental updates. |
| `steam_mahjong_analyze` | Rank discards for a closed 14-tile Riichi hand, accounting for visible tiles. |
| `steam_storage_stats` | Reports essential data and rebuildable cache sizes, counts and the configured cache limit. |
| `steam_store_tags` | Finds localized Store tags when research is enabled. |
| `steam_store_search` | Finds Store games by tags, budget and platform when research is enabled. |
| `steam_game_details` | Compares genres, features, prices, Deck status and reviews when research is enabled. |
| `steam_friends_radar` | Shows visible friend activity when Friends Radar is enabled. |
| `steam_coop_overlap` | Finds shared games when Friends Radar is enabled. |

## Token settings

The table shows which features can add assistant context or trigger Inbox triage. Turning off a feature brings its extra token use to zero. On-demand recap and local snapshot storage make no model calls. A requested tool response consumes tokens when used in a conversation. [Issue #1282](https://github.com/nwverse/persona-extensions/issues/1282)

| Setting | Default | Token impact |
| --- | --- | --- |
| `friends_radar_enabled` | Off | Off keeps friend data and both friend tool definitions out of context and skips all friend requests. |
| `inbox_events_enabled` | Off | Starts wishlist scans for alerts about prices, releases, demos and limited-time giveaways. Turning it off stops scans, Inbox notifications and their token use. |
| `triage_rules` | Empty | Supplies custom triage rules for Steam wishlist alerts, up to 4,000 characters. Leave blank to use the global Inbox rules. |
| `inbox_max_events_per_day` | 5 (1–50) | Caps new alerts per Steam account and UTC day. |
| `patch_notes_summary_enabled` | Off | Adds plain-text excerpts of up to 700 characters per post for summaries. Off returns headline metadata and uses zero excerpt tokens. |
| `sale_roundup_enabled` | Off | Requires Inbox events. Off uses zero roundup tokens. Individual alerts follow the Inbox settings. |
| `memory_export_enabled` | Off | Off returns an empty profile with zero additional context tokens or Steam requests. |
| `memory_export_dimensions` | All four | Choose `playstyle`, `active_games`, `backlog_progress` and `milestones`. An empty list stops export. |
| `memory_max_items` | 20 (1–100) | Caps exported profile entries. Their text shares a 2,048-byte budget. |
| `discovery_tools_enabled` | On | Off hides the research tools, rejects calls and withdraws the skill with zero research context tokens. |
| `discovery_max_results` | 15 (1–50) | Caps tags and search candidates per call. Details batches also have a ceiling of 10 games. |
| Steam game discovery contribution | Off | The optional skill has its own Contributions switch and follows the research gate and Hub delivery rules. |

Choose the triggers in `wishlist_event_triggers`. The discount threshold defaults to 50%. Open a wishlist game to view its Store price, locally observed low and Store/Community links, and set or clear a target (for example, `99` or `19.99`). Account targets and watches share `steam-store-v1/wishlist-targets.json`. A saved threshold takes precedence over legacy `wishlist_target_prices` rules for the same game.

With alerts enabled and a resolved SteamID64, the extension checks the wishlist and account watches at startup and every six hours. Saving a threshold alone does not start monitoring. A local-low alert needs an earlier price in the same currency. Each price is announced once per sale window. Releases and demos use their own versions. Both access tiers store price observations and Inbox cursors atomically under `steam-store-v1`. [Wishlist alerts and deduplication](../../docs/extensions/steam.md#wishlist-inbox-alerts)

Use `steam_wishlist_deals` for an on-demand list of deals, target prices met, local lows and giveaways, including when Inbox alerts are off.

## Development

The root package owns HTTP and host integration, account and alert policies, UI DSL views and the domain-specific `i18n*.go` files. It embeds `persona-extension.json`, `mahjong_assets/*.png`, `skills/steam-game-discovery/SKILL.md` and `skills/steam-game-guide/SKILL.md`. Keep the protected Web-only `web/static/mahjong-table/` bundle separate: the manifest pins its file sizes and hashes, and `fallback_ui` points to `steam`.

| Package | Responsibility |
| --- | --- |
| `internal/cache` | Coalesced reads, stale-while-revalidate, retry delays, disk LRU, debounced jobs and bounded batches. The root supplies Steam cache limits, error policy and view invalidation. |
| `internal/local` | Locked, atomic JSON records under `steam-store-v1`, with an in-memory mode when there is no data directory. Cache files remain separate under `steam-cache-v1`. |
| `internal/market` | Integer price calculations, currency and threshold validation, recorded lows and deterministic sale planning. |
| `internal/series` | UTC day sampling shared by price and playtime histories. |
| `internal/mahjong` | Riichi hand analysis, improving draws and discard rankings. |
| `internal/workspace` | Account/public scopes, opaque object references, optimistic revisions and atomic versioned stores. |
| `internal/collection` | Scenario game collections, four-state transitions, three-layer preference resolution and hard-exclusion enforcement. |
| `internal/guide` | Stage-based living guides, spoiler-safe projection, Wiki search, builds, personal notes and patch review tracking. |

The packages do not import the root, read global configuration or depend on `wire`. The v1 paths and JSON envelopes are unchanged. The regression suite covers guide and note resumption, personalized picks, achievement pins and guide freshness (S13–S16), then local watches, budgets, shared libraries and recap coverage (S17–S20).

From the repository root, run the focused checks and build a package.

```sh
go -C extensions/steam test -race -count=1 ./...
go -C extensions/steam vet ./...
python3 scripts/manifest.py check steam
./scripts/package.sh steam
python3 -I scripts/test-package.py
./scripts/ci.sh pkg steam
```

The package supports Linux and macOS on amd64 and arm64. The tests use synthetic data and local HTTP test servers.
