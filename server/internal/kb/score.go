package kb

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// modelScore is a 0–100 relevance score as a model writes it in its JSON. Models sometimes quote it ("80") or write a
// fraction (80.5): both read as that number, rounded. Anything else (a word, a value outside 0–100, an object) reads
// as -1, which applyTags ignores, so the chat, project, recording or item keeps the relevance it had. Before #1099
// such a field failed the whole answer: a chat's summary, a project's rewrite, a recording's title and summary, or a
// batch of up to 20 tagged items.
// null and an absent field leave it at 0, as the int field it replaces did.
type modelScore int

func (s *modelScore) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if bytes.Equal(data, []byte("null")) {
		return nil
	}
	text := string(data)
	if len(data) > 0 && data[0] == '"' {
		if json.Unmarshal(data, &text) != nil {
			*s = -1
			return nil
		}
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err != nil {
		*s = -1
		return nil
	}
	r := math.Round(f)
	if !(r >= 0 && r <= 100) { // NaN and ±Inf fail this too
		*s = -1
		return nil
	}
	*s = modelScore(r)
	return nil
}

// chatStaleAfter is the inactivity threshold beyond which an unlocked chat's P0/P1 importance steps down one tier.
const chatStaleAfter = 30 * 24 * time.Hour

// calibrateChatScore grounds a model's raw importance/relevance output in observable chat signals (owner participation,
// chat kind, ended thread state, inactivity, and importance/relevance band consistency) so P0/P1 stay selective rather
// than clustering most work chats at P1. Locked chats and invalid scores (< 0) are preserved as-is.
func calibrateChatScore(c *Chat, importance string, relevance int, now time.Time) (string, int) {
	if c == nil || c.Locked {
		return importance, relevance
	}
	validImp := importanceRe.MatchString(importance)
	validRel := relevance >= 0 && relevance <= 100

	if c.Ended() {
		if importance == "P0" || importance == "P1" {
			importance = "P2"
		}
		if validRel && relevance > 60 {
			relevance = 60
		}
	}

	if validImp && validRel {
		switch c.Kind {
		case "bot":
			if importance == "P0" && relevance < 85 {
				importance = "P1"
			}
			if importance == "P1" && relevance < 80 {
				importance = "P2"
			}
			if importance == "P2" && relevance < 35 {
				importance = "P3"
			}
		case "group":
			if !c.Mine {
				if importance == "P0" && relevance < 85 {
					importance = "P1"
				}
				if importance == "P1" && relevance < 80 {
					importance = "P2"
				}
			} else {
				if importance == "P0" && relevance < 80 {
					importance = "P1"
				}
				if importance == "P1" && relevance < 70 {
					importance = "P2"
				}
			}
		}

		if importance == "P0" && relevance < 70 {
			importance = "P1"
		}
		if importance == "P1" && relevance < 50 {
			importance = "P2"
		}
		if importance == "P3" && relevance > 39 {
			relevance = 39
		}
	}

	if validImp && !c.LastAt.IsZero() && !now.IsZero() && now.Sub(c.LastAt) > chatStaleAfter {
		switch importance {
		case "P0":
			importance = "P1"
		case "P1":
			importance = "P2"
		}
	}
	return importance, relevance
}

const (
	authoredDocMinBodyBytes       = 500
	authoredDocMinNonWhitespace   = 150
	authoredDocLongBodyBytes      = 2048
	authoredDocRelevanceFloor     = 55
	authoredDocLongRelevanceFloor = 60
)

// calibrateItemScore keeps a substantive document authored by the owner at a bounded importance and relevance floor.
// Higher model scores are preserved, malformed scores keep their existing ignore behavior, and locked fields are
// returned with their stored values.
func calibrateItemScore(it *Item, importance string, relevance int) (string, int) {
	if it == nil || it.Locked {
		return importance, relevance
	}
	if taggingFieldLocked(&it.Tagging, "importance") {
		importance = it.Importance
	}
	if taggingFieldLocked(&it.Tagging, "relevance") {
		relevance = it.Relevance
	}
	floor, ok := authoredDocScoreFloor(it)
	if !ok {
		return importance, relevance
	}
	if !taggingFieldLocked(&it.Tagging, "importance") && importanceRe.MatchString(importance) && importanceOrder(importance) > 2 {
		importance = "P2"
	}
	if !taggingFieldLocked(&it.Tagging, "relevance") && relevance >= 0 && relevance < floor {
		relevance = floor
	}
	return importance, relevance
}

func authoredDocScoreFloor(it *Item) (int, bool) {
	if it == nil || it.Kind != KindDoc || !slices.Contains(it.Signals, kbwire.SignalAuthored) {
		return 0, false
	}
	bodyBytes := max(it.BodyBytes, len(it.Content))
	if bodyBytes < authoredDocMinBodyBytes {
		return 0, false
	}
	nonWhitespace := 0
	for _, r := range it.Content {
		if !unicode.IsSpace(r) {
			nonWhitespace++
			if nonWhitespace >= authoredDocMinNonWhitespace {
				break
			}
		}
	}
	if nonWhitespace < authoredDocMinNonWhitespace {
		return 0, false
	}
	if bodyBytes >= authoredDocLongBodyBytes {
		return authoredDocLongRelevanceFloor, true
	}
	return authoredDocRelevanceFloor, true
}

// derivePersonTagging computes a lightweight, deterministic importance/relevance score for a person from their linked
// scored chats and live projects (without extra model calls). Direct DM/mail chats take precedence; group-only contacts
// receive a bounded score reflecting group size dilution, owner participation, and linked live projects.
func (s *Store) derivePersonTagging(p *Person) (importance string, relevance int, fromDirect bool, ok bool) {
	if s == nil || p == nil || p.Status == "ignored" {
		return "", 0, false, false
	}
	// Direct DM/mail chats carry the strongest signal for the person.
	bestDirectImp, bestDirectRel := "", -1
	bestGroupScore, scoredChats := 0, 0
	for _, cid := range p.Chats {
		c, exists := s.Chat(cid)
		if !exists || (c.Importance == "" && c.Relevance <= 0) {
			continue
		}
		if c.Kind == "dm" || c.Kind == "mail" {
			if bestDirectRel < 0 || importanceOrder(c.Importance) < importanceOrder(bestDirectImp) ||
				(importanceOrder(c.Importance) == importanceOrder(bestDirectImp) && c.Relevance > bestDirectRel) {
				bestDirectImp, bestDirectRel = c.Importance, c.Relevance
			}
			continue
		}
		scoredChats++
		factor := 0.65
		if n := len(c.People); n > 20 {
			factor = 0.30
		} else if n > 5 {
			factor = 0.45
		}
		score := int(math.Round(float64(c.Relevance) * factor))
		if c.Mine {
			score += 8
		}
		if score > bestGroupScore {
			bestGroupScore = score
		}
	}
	if bestDirectRel >= 0 {
		return bestDirectImp, bestDirectRel, true, true
	}

	bestProjRel, scoredProjects := 0, 0
	for _, slug := range p.Projects {
		pr, exists := s.Project(slug)
		if !exists || !pr.Live() || pr.Status == "ignored" {
			continue
		}
		if pr.Importance == "" && pr.Relevance <= 0 {
			continue
		}
		scoredProjects++
		if pr.Relevance > bestProjRel {
			bestProjRel = pr.Relevance
		}
	}
	if scoredChats == 0 && scoredProjects == 0 {
		return "", 0, false, false
	}
	projScore := int(math.Round(float64(bestProjRel) * 0.70))
	rel := max(bestGroupScore, projScore)
	if scoredChats > 1 {
		rel += min(12, (scoredChats-1)*4)
	}
	if scoredProjects > 0 {
		rel += min(10, scoredProjects*5)
	}
	rel = max(10, min(65, rel))
	switch {
	case rel >= 60:
		return "P1", rel, false, true
	case rel >= 30:
		return "P2", rel, false, true
	default:
		return "P3", rel, false, true
	}
}

// deriveTopicTagging computes a lightweight importance/relevance signal for a topic with curated points from its linked
// live projects, linked chats, and point count.
func (s *Store) deriveTopicTagging(t *Topic) (importance string, relevance int, ok bool) {
	if s == nil || t == nil || t.Points <= 0 {
		return "", 0, false
	}
	bestProjRel := 0
	for _, slug := range t.Projects {
		if pr, exists := s.Project(slug); exists && pr.Live() && pr.Status != "ignored" && pr.Relevance > bestProjRel {
			bestProjRel = pr.Relevance
		}
	}
	bestChatRel := 0
	for _, cid := range t.Chats {
		if c, exists := s.Chat(cid); exists && c.Relevance > bestChatRel {
			bestChatRel = c.Relevance
		}
	}
	return topicScore(t, bestProjRel, bestChatRel)
}

func topicScore(t *Topic, bestProjRel, bestChatRel int) (string, int, bool) {
	srcRel := max(bestProjRel, int(math.Round(float64(bestChatRel)*0.80)))
	pointBonus := min(25, t.Points*5)
	var rel int
	if srcRel > 0 {
		rel = min(90, int(math.Round(float64(srcRel)*0.75))+pointBonus)
	} else {
		rel = min(50, 15+t.Points*5)
	}
	switch {
	case rel >= 75:
		return "P1", rel, true
	case rel >= 40:
		return "P2", rel, true
	default:
		return "P3", rel, true
	}
}

func importanceOrder(s string) int {
	if !importanceRe.MatchString(s) {
		return 4
	}
	return int(s[1] - '0')
}
