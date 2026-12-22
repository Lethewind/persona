package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// This is an opt-in offline smoke test. It reads committed local gateway-v1
// files only and never calls the model or writes plugin state.
func TestRecordDigestHistoricalFallbackGatewayV1Smoke(t *testing.T) {
	root := os.Getenv("RAYNEO_GATEWAY_V1")
	if root == "" {
		t.Skip("set RAYNEO_GATEWAY_V1 to an explicit local gateway-v1 directory to run this smoke test")
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		t.Skip("explicit RAYNEO_GATEWAY_V1 directory is unavailable")
	}
	files, err := filepath.Glob(filepath.Join(root, "*.json"))
	if err != nil || len(files) == 0 {
		t.Skip("local gateway-v1 data is unavailable")
	}
	loc := time.FixedZone("Asia/Singapore", 8*60*60)
	bySession := map[string][]digestLine{}
	for _, path := range files {
		contents, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var record gatewayRecord
		if err := json.Unmarshal(contents, &record); err != nil {
			t.Fatal(err)
		}
		for _, clip := range record.Clips {
			row := clip.Row
			if time.UnixMilli(row.At).In(loc).Format(time.DateOnly) != "2026-12-19" {
				continue
			}
			bySession[row.Session] = append(bySession[row.Session], digestLine{ID: row.Key, Text: row.Text, At: row.At, End: row.End})
		}
	}
	if len(bySession) != 7 {
		t.Fatalf("expected 7 Dec 19 Sessions, got %d", len(bySession))
	}
	for session, lines := range bySession {
		sort.Slice(lines, func(i, j int) bool { return lines[i].At < lines[j].At })
		digest, ok := recordDigestHistoricalFallback(lines)
		if !ok {
			t.Fatalf("fallback failed for Session %s (%d Clips)", session, len(lines))
		}
		if strings.Contains(digest.Summary.Text, "这段智记共") || strings.Contains(digest.Summary.Text, "按时间分段整理") {
			t.Fatalf("fixed fallback summary survived for Session %s: %q", session, digest.Summary.Text)
		}
		if digest.Title == recordDigestLocalClip(lines[0].Text, 28) {
			t.Fatalf("first Clip became title for Session %s: %q", session, digest.Title)
		}
		if len(lines) > 96 && len(digest.Chapters) < 2 {
			t.Fatalf("long Session %s has no semantic chapter split: %d chapters", session, len(digest.Chapters))
		}
		t.Logf("Session %s: %d Clips, %d chapters, title=%q", session, len(lines), len(digest.Chapters), digest.Title)
		displayLines, ok := recordDigestSafeDisplayLines(lines)
		if !ok {
			t.Fatalf("safe display filtering failed for Session %s", session)
		}
		lineIndex := make(map[string]int, len(displayLines))
		for i, line := range displayLines {
			lineIndex[line.ID] = i
		}
		next := 0
		for _, chapter := range digest.Chapters {
			start, startOK := lineIndex[chapter.StartID]
			end, endOK := lineIndex[chapter.EndID]
			if !startOK || !endOK || start != next || end < start || len(chapter.Evidence) == 0 {
				t.Fatalf("invalid chapter coverage for Session %s: %+v next=%d", session, chapter, next)
			}
			for _, id := range chapter.Evidence {
				if _, ok := lineIndex[id]; !ok {
					t.Fatalf("chapter evidence %s is not a real Clip in Session %s", id, session)
				}
			}
			next = end + 1
		}
		if next != len(displayLines) {
			t.Fatalf("chapter coverage stopped at %d/%d for Session %s", next, len(displayLines), session)
		}
	}
}

func TestRecordDigestHistoricalFallbackSyntheticLongMultiTopicSession(t *testing.T) {
	const count = 144
	base := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	lines := make([]digestLine, count)
	for i := range lines {
		at := base.Add(time.Duration(i) * 2 * time.Minute)
		text := "项目测试记录：核对接口样例和回归证据。"
		if i >= count/3 && i < 2*count/3 {
			text = "出行安排记录：机场接送和停车路线仍待核对。"
		} else if i >= 2*count/3 {
			text = "发布准备记录：校验文件和离线发布边界等待复核。"
		}
		lines[i] = digestLine{ID: fmt.Sprintf("synthetic-%03d", i), Text: text, At: at.UnixMilli(), End: at.Add(30 * time.Second).UnixMilli()}
	}
	digest, ok := recordDigestHistoricalFallback(lines)
	if !ok {
		t.Fatal("synthetic fallback failed")
	}
	if digest.Title == "" || digest.Title == recordDigestLocalClip(lines[0].Text, 28) || digest.Summary.Text == "" || strings.Contains(digest.Summary.Text, "按时间分段整理") {
		t.Fatalf("placeholder fallback output: %+v", digest)
	}
	display, ok := recordDigestSafeDisplayLines(lines)
	if !ok {
		t.Fatal("safe synthetic display lines failed")
	}
	next := 0
	positions := make(map[string]int, len(display))
	for i, line := range display {
		positions[line.ID] = i
	}
	for _, chapter := range digest.Chapters {
		start, startOK := positions[chapter.StartID]
		end, endOK := positions[chapter.EndID]
		if !startOK || !endOK || start != next || end < start || len(chapter.Evidence) == 0 {
			t.Fatalf("non-contiguous chapter: %+v next=%d", chapter, next)
		}
		last := -1
		for _, id := range chapter.Evidence {
			i, exists := positions[id]
			if !exists || i < start || i > end || i <= last {
				t.Fatalf("invalid chapter evidence %q in %+v", id, chapter)
			}
			last = i
		}
		next = end + 1
	}
	if next != len(display) || len(digest.Chapters) < 2 {
		t.Fatalf("chapter coverage=%d/%d chapters=%d", next, len(display), len(digest.Chapters))
	}
	sections, info := recordDigestBuildJournalPage("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", digest, lines, time.UTC, "2026-12-19", "", 1)
	if len(sections) == 0 || info.Total == 0 {
		t.Fatalf("synthetic V2 page did not render: sections=%d info=%+v", len(sections), info)
	}
}
