package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	backlogSummaryTool = "steam_backlog_summary"
	backlogMarkTool    = "steam_backlog_mark"
	tonightPickTool    = "steam_tonight_pick"
	pickGameTool       = "steam_pick_game"

	neverPlayed  = "never_played"
	triedUnder2h = "tried_under_2h"
	longTerm     = "long_term"
	twoHours     = 120
	twentyHours  = 1200

	moodAny      = "any"
	moodQuick    = "quick_session"
	moodContinue = "continue_playing"
	moodBacklog  = "clear_backlog"
	moodHidden   = "hidden_gem"

	defaultTonightMinutes = 60
	maxTonightMinutes     = 24 * 60
	defaultTonightLimit   = 5
	maxTonightLimit       = 20

	problemBacklogStore problem = "backlog_store_unavailable"
	backlogStatusSchema         = `"type":"string","enum":["unplayed","playing","queued","paused","completed","dropped"]`
	pickGameDescription         = "Rank owned Steam games for the time and mood you have tonight. Optionally filter by local tag or title. Reasons use playtime, status, personal ratings and shared tags."
	pickGameSchema              = `{"type":"object","properties":{
		"available_minutes":{"type":"integer","minimum":1,"maximum":1440,"default":60},
		"mood":{"type":"string","enum":["any","quick_session","continue_playing","clear_backlog","hidden_gem"],"default":"any"},
		"tag":{"type":"string","description":"Exact tag, up to 32 characters."},
		"query":{"type":"string","description":"Title substring, up to 100 characters."},
		"include_completed":{"type":"boolean","default":false},
		"limit":{"type":"integer","minimum":1,"maximum":20,"default":5}}}`
)

var backlogBuckets = [...]string{
	neverPlayed, triedUnder2h, string(BacklogPlaying), longTerm,
	string(BacklogQueued), string(BacklogPaused), string(BacklogCompleted), string(BacklogDropped),
}

var backlogTools = []wire.ConnectorTool{
	{
		Name: backlogSummaryTool,
		Description: "Count Steam library games by playtime, recent activity and local backlog status. Counts can overlap. " +
			"Pass a bucket, status or pagination to list titles. Use next_offset for the next page.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` + pageProperties + `,
			"bucket":{"type":"string","enum":["never_played","tried_under_2h","playing","long_term","queued","paused","completed","dropped"]},
			"status":{` + backlogStatusSchema + `}}}`),
	},
	{
		Name: backlogMarkTool,
		Description: "Save a personal backlog annotation on this device for one Steam AppID. Update any of status, rating, note, and tags. " +
			"Omitted fields are kept. Use clear:true alone with the AppID to remove the annotation.",
		InputSchema: json.RawMessage(`{"type":"object","required":["appid"],"properties":{
			"appid":{"type":"integer","minimum":1,"maximum":4294967295},
			"status":{` + backlogStatusSchema + `},
			"rating":{"type":"integer","minimum":0,"maximum":5,"description":"Personal rating from 1 to 5 stars. Use 0 to clear the rating."},
			"note":{"type":"string","description":"Up to 240 characters. An empty string clears the note."},
			"tags":{"type":"array","description":"Up to eight nonblank tags of up to 32 characters each. An empty array clears the tags.","items":{"type":"string"}},
			"clear":{"type":"boolean","default":false}}}`),
	},
	{
		Name:        tonightPickTool,
		Description: pickGameDescription,
		InputSchema: json.RawMessage(pickGameSchema),
	},
	{
		Name:        pickGameTool,
		Description: "Alias for steam_tonight_pick. " + pickGameDescription,
		InputSchema: json.RawMessage(pickGameSchema),
	},
}

type backlogGame struct {
	game
	Status BacklogStatus
	Rating int
}

func annotatedGame(g game, entry BacklogEntry) backlogGame {
	return backlogGame{game: g, Status: entry.Status, Rating: entry.Rating}
}

func (g backlogGame) toolItem() toolGame {
	item := gameForTool(g.game, g.Rating)
	item.Status = g.Status
	return item
}

// Use the dedicated recent list when it covers the whole two-week window.
// With a partial or unavailable recent list, retain library minutes for missing titles.
func backlogGames(owned *gameList, recent reading[gameList], entries map[uint32]BacklogEntry) []backlogGame {
	minutes := make(map[uint32]uint32)
	complete := recent.Data != nil && !recent.Stale && !recent.Data.Truncated
	if recent.Data != nil {
		for _, g := range recent.Data.Games {
			minutes[g.AppID] = g.Playtime2Weeks
		}
	}
	games := make([]backlogGame, 0, len(owned.Games))
	for _, g := range owned.Games {
		if played, ok := minutes[g.AppID]; ok || complete {
			g.Playtime2Weeks = played
		}
		games = append(games, annotatedGame(g, entries[g.AppID]))
	}
	return games
}

func (g backlogGame) inBucket(bucket string) bool {
	switch bucket {
	case neverPlayed:
		return g.PlaytimeForever == 0 && g.Status != BacklogCompleted && g.Status != BacklogDropped
	case triedUnder2h:
		return g.PlaytimeForever > 0 && g.PlaytimeForever < twoHours
	case string(BacklogPlaying):
		return g.Status == BacklogPlaying || g.Playtime2Weeks > 0
	case longTerm:
		return g.PlaytimeForever >= twentyHours
	default:
		return string(g.Status) == bucket
	}
}

func backlogCounts(games []backlogGame) map[string]int {
	counts := make(map[string]int, len(backlogBuckets))
	for _, bucket := range backlogBuckets {
		counts[bucket] = 0
		for _, g := range games {
			if g.inBucket(bucket) {
				counts[bucket]++
			}
		}
	}
	return counts
}

type backlogSummaryArgs struct {
	Offset *int          `json:"offset"`
	Limit  *int          `json:"limit"`
	Bucket string        `json:"bucket"`
	Status BacklogStatus `json:"status"`
}

func (args backlogSummaryArgs) matches(games []backlogGame) []backlogGame {
	matches := make([]backlogGame, 0, len(games))
	for _, g := range games {
		if (args.Bucket == "" || g.inBucket(args.Bucket)) && (args.Status == "" || g.Status == args.Status) {
			matches = append(matches, g)
		}
	}
	slices.SortFunc(matches, func(a, b backlogGame) int { return compareName(a.game, b.game) })
	return matches
}

type backlogMarkArgs struct {
	AppID            uint32         `json:"appid"`
	Status           *BacklogStatus `json:"status"`
	Rating           *int           `json:"rating"`
	Note             *string        `json:"note"`
	Tags             *[]string      `json:"tags"`
	Clear            bool           `json:"clear"`
	allowEmptyStatus bool
}

func (args backlogMarkArgs) apply(entry BacklogEntry) BacklogEntry {
	if args.Status != nil {
		entry.Status = *args.Status
	}
	if args.Rating != nil {
		entry.Rating = *args.Rating
	}
	if args.Note != nil {
		entry.Note = *args.Note
	}
	if args.Tags != nil {
		entry.Tags = *args.Tags
	}
	return entry
}

func (args backlogMarkArgs) validate() error {
	if args.AppID == 0 {
		return invalid("Provide a positive integer Steam AppID.")
	}
	hasFields := args.Status != nil || args.Rating != nil || args.Note != nil || args.Tags != nil
	if args.Clear {
		if hasFields {
			return invalid("Use clear:true with only the AppID.")
		}
		return nil
	}
	if !hasFields {
		return invalid("Provide a status, rating, note, tags, or clear:true.")
	}
	if args.Status != nil && *args.Status == "" && !args.allowEmptyStatus {
		return invalid("Provide a valid Steam backlog status.")
	}
	if err := validateBacklogEntry(args.apply(BacklogEntry{})); err != nil {
		return invalid(err.Error())
	}
	return nil
}

func parseBacklogRatingInput(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "0" {
		return 0, nil
	}
	rating, err := strconv.Atoi(raw)
	if err != nil || rating < 1 || rating > maxBacklogRating {
		return 0, errors.New("invalid Steam backlog rating")
	}
	return rating, nil
}

func cleanBacklogNoteInput(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", errors.New("invalid UTF-8 in backlog note")
	}
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return ' '
		}
		return r
	}, normalized)
	cleaned = strings.TrimSpace(cleaned)
	if utf8.RuneCountInString(cleaned) > maxBacklogNoteRunes {
		return "", errors.New("backlog note exceeds length limit")
	}
	return cleaned, nil
}

func parseBacklogTagsInput(raw string) ([]string, error) {
	if !utf8.ValidString(raw) {
		return nil, errors.New("invalid UTF-8 in backlog tags")
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || r == ',' || r == '，' || r == '、' || r == ';' || r == '；'
	})
	tags := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		tag := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, strings.TrimSpace(part))
		if tag == "" {
			continue
		}
		if utf8.RuneCountInString(tag) > maxBacklogTagRunes {
			return nil, errors.New("backlog tag exceeds length limit")
		}
		key := strings.ToLower(tag)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		tags = append(tags, tag)
		if len(tags) > maxBacklogTags {
			return nil, errors.New("backlog tag count exceeds limit")
		}
	}
	return tags, nil
}

func (d *steamData) backlogMarkID(ctx context.Context) (string, problem) {
	if issue := d.keyReadIssue(); issue != "" {
		return "", issue
	}
	return d.confirmedAccountID(ctx, true)
}

func (a *app) markBacklog(ctx context.Context, id string, args backlogMarkArgs) (*BacklogEntry, problem) {
	var result *BacklogEntry
	var issue problem
	err := a.backlog.edit(id, args.AppID, func(entry BacklogEntry) (*BacklogEntry, error) {
		if err := ctx.Err(); err != nil {
			issue = sanitizeError(err)
			return nil, err
		}
		next := args.apply(entry)
		if args.Clear || !next.hasAnnotation() {
			return &BacklogEntry{PinnedAchievements: entry.PinnedAchievements}, nil
		}
		next.UpdatedAt = a.clock().UTC()
		result = new(next)
		result.PinnedAchievements = nil
		return &next, nil
	})
	if issue != "" {
		return nil, issue
	}
	if err != nil {
		return nil, problemBacklogStore
	}
	return result, ""
}

func (a *app) backlogEntries(d *steamData, p reading[player]) (map[uint32]BacklogEntry, problem) {
	id, issue := d.readID(p)
	if issue != "" {
		return nil, issue
	}
	entries, err := a.backlog.List(id)
	if err != nil {
		return nil, problemBacklogStore
	}
	return entries, ""
}

func (a *app) readBacklog(ctx context.Context, d *steamData, t *text, out map[string]any) ([]backlogGame, map[uint32]BacklogEntry, bool) {
	p := d.toolAccount(ctx, out, t)
	owned := d.ownedGames(ctx, p, false)
	describeReading(out, "library", owned, t)
	if owned.Data == nil {
		return nil, nil, false
	}
	entries, issue := a.backlogEntries(d, p)
	if issue != "" {
		describeReading(out, "backlog", reading[BacklogEntry]{Issue: issue}, t)
		return nil, nil, false
	}
	var recent reading[gameList]
	if len(owned.Data.Games) > 0 {
		recent = d.recentGames(ctx, p, false)
		describeReading(out, "recent_games", recent, t)
	}
	out["available"], out["truncated"] = true, owned.Data.Truncated
	out["owned_game_count"] = owned.Data.Total
	return backlogGames(owned.Data, recent, entries), entries, true
}

func (a *app) callBacklogTool(ctx context.Context, d *steamData, t *text, name string, raw json.RawMessage, out map[string]any) error {
	switch name {
	case backlogSummaryTool:
		var args backlogSummaryArgs
		if !decodeArgs(raw, &args) ||
			args.Bucket != "" && !slices.Contains(backlogBuckets[:], args.Bucket) ||
			args.Status != "" && !slices.Contains(backlogStatuses[:], args.Status) {
			return invalid("Use a supported backlog bucket or status and bounded pagination.")
		}
		page := listArgs{Limit: args.Limit}
		if args.Offset != nil {
			page.Offset = *args.Offset
		}
		if !page.valid() {
			return invalid("Use an offset from 0 to 20000 and a limit from 1 to 50.")
		}
		games, _, ok := a.readBacklog(ctx, d, t, out)
		if ok {
			out["counts"], out["analyzed_game_count"] = backlogCounts(games), len(games)
			if args.Bucket != "" || args.Status != "" || args.Offset != nil || args.Limit != nil {
				matches := listPage(out, args.matches(games), page)
				items := make([]toolGame, 0, len(matches))
				for _, g := range matches {
					items = append(items, g.toolItem())
				}
				out["games"] = items
			}
		}
	case backlogMarkTool:
		var args backlogMarkArgs
		if !utf8.Valid(raw) || !decodeArgs(raw, &args) {
			return invalid("Invalid Steam backlog annotation.")
		}
		if err := args.validate(); err != nil {
			return err
		}
		id, issue := d.backlogMarkID(ctx)
		var entry *BacklogEntry
		if issue == "" {
			entry, issue = a.markBacklog(ctx, id, args)
		}
		if issue != "" {
			describeReading(out, "backlog", reading[BacklogEntry]{Issue: issue}, t)
			return nil
		}
		out["available"], out["appid"], out["annotation"] = true, args.AppID, entry
	case tonightPickTool, pickGameTool:
		args := tonightArgs{AvailableMinutes: defaultTonightMinutes, Mood: moodAny, Limit: defaultTonightLimit}
		if !decodeArgs(raw, &args) || !args.valid() {
			return invalid("Use a supported mood, 1–1440 available minutes, at most 32 characters for tag and 100 for query, and a limit of 1–20.")
		}
		games, entries, ok := a.readBacklog(ctx, d, t, out)
		if ok {
			out["available_minutes"], out["mood"] = args.AvailableMinutes, args.Mood
			out["picks"] = newTonightPool(games, entries).picks(args, &t.backlog)
		}
	}
	return nil
}

type tonightArgs struct {
	AvailableMinutes int    `json:"available_minutes"`
	Mood             string `json:"mood"`
	Tag              string `json:"tag"`
	Query            string `json:"query"`
	IncludeCompleted bool   `json:"include_completed"`
	Limit            int    `json:"limit"`
}

func (args tonightArgs) valid() bool {
	switch args.Mood {
	case moodAny, moodQuick, moodContinue, moodBacklog, moodHidden:
	default:
		return false
	}
	return args.AvailableMinutes >= 1 && args.AvailableMinutes <= maxTonightMinutes &&
		args.Limit >= 1 && args.Limit <= maxTonightLimit &&
		(args.Tag == "" || strings.TrimSpace(args.Tag) != "") &&
		utf8.RuneCountInString(args.Tag) <= maxBacklogTagRunes && utf8.RuneCountInString(args.Query) <= maxQueryRunes
}

type tonightPick struct {
	toolGame
	Reason string `json:"reason"`
}

type tonightPool struct {
	games       []backlogGame
	tags        map[uint32][]string
	preferences map[string]int
}

func (g backlogGame) preferenceSource() bool {
	return g.Status != BacklogDropped && (g.Rating >= 4 || g.Playtime2Weeks > 0 && (g.Rating == 0 || g.Rating >= 3))
}

func newTonightPool(games []backlogGame, entries map[uint32]BacklogEntry) tonightPool {
	pool := tonightPool{games: games, tags: make(map[uint32][]string), preferences: make(map[string]int)}
	for _, item := range games {
		for _, raw := range entries[item.AppID].Tags {
			tag := strings.ToLower(strings.TrimSpace(raw))
			if tag == "" || slices.Contains(pool.tags[item.AppID], tag) {
				continue
			}
			pool.tags[item.AppID] = append(pool.tags[item.AppID], tag)
			if item.preferenceSource() {
				pool.preferences[tag]++
			}
		}
	}
	return pool
}

func (pool tonightPool) picks(args tonightArgs, t *backlogText) []tonightPick {
	tag := strings.TrimSpace(args.Tag)
	query := strings.ToLower(strings.TrimSpace(args.Query))
	type candidate struct {
		backlogGame
		reason string
		score  int
	}
	candidates := make([]candidate, 0, min(len(pool.games), args.Limit))
	for _, g := range pool.games {
		if g.Status == BacklogDropped || (g.Status == BacklogCompleted && !args.IncludeCompleted) ||
			!strings.Contains(strings.ToLower(g.Name), query) {
			continue
		}
		tags := pool.tags[g.AppID]
		if tag != "" && !slices.ContainsFunc(tags, func(value string) bool {
			return strings.EqualFold(value, tag)
		}) {
			continue
		}
		score, reason := scoreTonight(g, args, t)
		switch g.Rating {
		case 4, 5:
			score += 12 + 6*(g.Rating-4)
			reason = joinText(fmt.Sprintf(t.pickRating, g.Rating), reason)
		case 1, 2:
			score -= 12 + 6*(2-g.Rating)
		}
		matches := 0
		for _, value := range tags {
			sources := pool.preferences[value]
			if g.preferenceSource() {
				sources--
			}
			if sources > 0 {
				matches++
			}
		}
		if matches > 0 {
			score += 6 * min(matches, 3)
			reason = joinText(reason, t.pickTags)
		}
		candidates = append(candidates, candidate{backlogGame: g, reason: reason, score: score})
	}
	slices.SortFunc(candidates, func(a, b candidate) int {
		if byScore := cmp.Compare(b.score, a.score); byScore != 0 {
			return byScore
		}
		return compareName(a.game, b.game)
	})
	top := candidates[:min(len(candidates), args.Limit)]
	picks := make([]tonightPick, 0, len(top))
	for _, g := range top {
		picks = append(picks, tonightPick{toolGame: g.toolItem(), Reason: g.reason})
	}
	return picks
}

func scoreTonight(g backlogGame, args tonightArgs, t *backlogText) (int, string) {
	score, strongest, reason := 0, 0, t.pickFamiliar
	add := func(weight int, signal string) {
		score += weight
		if weight > strongest {
			strongest, reason = weight, signal
		}
	}
	active := g.Playtime2Weeks > 0
	unplayed, tried := g.inBucket(neverPlayed), g.inBucket(triedUnder2h)
	recorded := g.PlaytimeForever
	if active {
		recorded = g.Playtime2Weeks
		add(24+int(min(recorded, 60))/10, t.pickRecent)
	}
	// Steam reports aggregate minutes. This signal favors games with a small observed time commitment.
	fits := recorded > 0 && recorded <= uint32(args.AvailableMinutes)
	if fits {
		add(12, t.pickTime)
	}
	switch g.Status {
	case BacklogPlaying:
		add(36, t.pickPlaying)
	case BacklogQueued:
		add(30, t.pickQueued)
	case BacklogPaused:
		add(8, t.pickPaused)
	}
	switch {
	case unplayed:
		add(18, t.pickUnplayed)
	case tried:
		add(14, t.pickTried)
	case g.inBucket(longTerm):
		add(10, t.pickLongTerm)
	}

	switch args.Mood {
	case moodQuick:
		if fits {
			add(64, t.pickTime)
		}
	case moodContinue:
		if g.Status == BacklogPlaying {
			add(80, t.pickPlaying)
		} else if active {
			add(50, t.pickRecent)
		}
	case moodBacklog:
		if g.Status == BacklogQueued {
			add(75, t.pickQueued)
		} else if unplayed {
			add(50, t.pickUnplayed)
		}
	case moodHidden:
		if tried && !active {
			add(85, t.pickTried)
		}
	}
	if g.Status == BacklogCompleted {
		return score - 60, t.pickCompleted
	}
	return score, reason
}
