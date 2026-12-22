package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func chapterFixture() []digestLine {
	texts := []string{
		"讨论项目立项和范围。", "确认范围包括接口和验收。", "记录了风险清单。", "项目章节暂定完成。",
		"讨论测试计划与样例。", "安排离线测试和回归。", "记录测试证据。", "测试章节等待核对。",
		"讨论发布包和校验文件。", "安排生成SHA256SUMS。", "记录离线发布边界。", "发布章节保留安全边界。",
		"讨论四十四分钟记录的收尾。", "确认章节按源顺序排列。", "记录验收报告内容。", "收尾章节等待复核。",
	}
	lines := make([]digestLine, len(texts))
	for i, text := range texts {
		at := int64(1800000000000 + i*176000)
		lines[i] = digestLine{ID: fmt.Sprintf("clip-%02d", i), At: at, End: at + 120000, Text: text}
	}
	return lines
}

func chapterFixtureResponse() string {
	return `{"title":"四十四分钟记录总览","chapters":[` +
		`{"title":"项目立项与范围","start_id":"clip-00","end_id":"clip-03","summary":"记录讨论项目立项、范围和风险清单。","evidence":["clip-00","clip-01","clip-02"]},` +
		`{"title":"测试计划与样例","start_id":"clip-04","end_id":"clip-07","summary":"记录测试计划、离线回归和测试证据。","evidence":["clip-04","clip-05","clip-06"]},` +
		`{"title":"发布包与校验边界","start_id":"clip-08","end_id":"clip-11","summary":"记录发布包、校验文件和离线安全边界。","evidence":["clip-08","clip-09","clip-10"]},` +
		`{"title":"收尾与验收报告","start_id":"clip-12","end_id":"clip-15","summary":"记录四十四分钟记录的收尾、顺序和验收报告。","evidence":["clip-12","clip-13","clip-14"]}` +
		`]}`
}

func TestAnalyzeRecordChapters44MinuteFourChapterSourceOrder(t *testing.T) {
	lines := chapterFixture()
	calls := 0
	got, err := analyzeRecordChapters(context.Background(), lines, func(_ context.Context, prompt string) (string, error) {
		calls++
		if !strings.Contains(prompt, "四十四分钟") || strings.Count(prompt, recordModelDataMarker) != 1 {
			t.Fatalf("chapter prompt is not grounded or has an unsafe marker count")
		}
		_, data, ok := strings.Cut(prompt, recordModelDataMarker)
		if !ok {
			t.Fatal("missing data marker")
		}
		var p recordChapterInputPayload
		if err := json.Unmarshal([]byte(data), &p); err != nil || p.Mode != "chapters" || p.LineCount != len(lines) || len(p.Lines) != len(lines) {
			t.Fatalf("unexpected payload: %v %+v", err, p)
		}
		return chapterFixtureResponse(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || got.Title != "四十四分钟记录总览" || len(got.Chapters) != 4 {
		t.Fatalf("unexpected result or calls: calls=%d result=%+v", calls, got)
	}
	for i, chapter := range got.Chapters {
		wantStart := fmt.Sprintf("clip-%02d", i*4)
		wantEnd := fmt.Sprintf("clip-%02d", i*4+3)
		if chapter.StartID != wantStart || chapter.EndID != wantEnd || len(chapter.Evidence) == 0 {
			t.Fatalf("chapter %d lost source range: %+v", i, chapter)
		}
	}
}

func TestAnalyzeRecordChaptersDefaultGateAndBudget(t *testing.T) {
	lines := chapterFixture()
	if _, err := analyzeRecordChaptersDefault(context.Background(), lines, func(context.Context, string) (string, error) {
		t.Fatal("disabled feature called the model")
		return "", nil
	}); !errors.Is(err, errRecordModelV2Disabled) {
		t.Fatalf("disabled error = %v", err)
	}
	huge := []digestLine{{ID: "huge", At: 1, End: 2, Text: strings.Repeat("项目范围和测试内容。", 2000)}}
	calls := 0
	if _, err := analyzeRecordChapters(context.Background(), huge, func(context.Context, string) (string, error) {
		calls++
		return chapterFixtureResponse(), nil
	}); !errors.Is(err, errRecordModelV2Budget) || calls != 0 {
		t.Fatalf("oversize input was not rejected before call: err=%v calls=%d", err, calls)
	}
}

func TestAnalyzeRecordChaptersRejectsCrossRangeAndUnsafeClaims(t *testing.T) {
	lines := chapterFixture()
	tests := []struct {
		name     string
		response string
	}{
		{"cross-range evidence", `{"title":"总览","chapters":[{"title":"项目","start_id":"clip-00","end_id":"clip-03","summary":"记录项目立项和范围。","evidence":["clip-00","clip-04"]},{"title":"测试","start_id":"clip-04","end_id":"clip-15","summary":"记录测试计划和发布内容。","evidence":["clip-04"]}]}`},
		{"pure clock", `{"title":"总览","chapters":[{"title":"时间","start_id":"clip-00","end_id":"clip-15","summary":"下午三点。","evidence":["clip-00"]}]}`},
		{"resolved history made active", `{"title":"总览","chapters":[{"title":"报销","start_id":"clip-00","end_id":"clip-15","summary":"需要下周处理报销问题。","evidence":["clip-00"]}]}`},
		{"wrong attribution", `{"title":"总览","chapters":[{"title":"项目","start_id":"clip-00","end_id":"clip-15","summary":"机主决定完成项目。","evidence":["clip-00"]}]}`},
		{"unfounded sentence", `{"title":"总览","chapters":[{"title":"天气","start_id":"clip-00","end_id":"clip-15","summary":"记录天气和航班延误。","evidence":["clip-00"]}]}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testLines := lines
			if tc.name == "resolved history made active" {
				testLines = append([]digestLine(nil), lines...)
				testLines[0].Text = "报销问题已经解决。"
			}
			if _, err := analyzeRecordChapters(context.Background(), testLines, func(context.Context, string) (string, error) {
				return tc.response, nil
			}); !errors.Is(err, errRecordModelV2Output) {
				t.Fatalf("unsafe chapter accepted: %v", err)
			}
		})
	}
}

func TestAnalyzeRecordChaptersActionAndCancellationScope(t *testing.T) {
	for _, tc := range []struct {
		name, source, correction, summary string
		reject                            bool
	}{
		{"neutral resolved topic", "报销问题已经解决，成本统计数据已核对。", "", "主要讨论报销问题与成本统计数据。", false},
		{"neutral cancelled topic", "讨论航班交通信息。", "航班已经取消。", "主要讨论航班交通信息。", false},
		{"unrelated cancellation", "需要提交验收报告。", "航班已经取消。", "需要提交验收报告。", false},
		{"unrelated reschedule", "计划跟进采购合同。", "航班改到明天。", "计划跟进采购合同。", false},
		{"same topic cancelled", "需要提交验收报告。", "验收报告取消了。", "需要提交验收报告。", true},
		{"same topic rescheduled", "计划跟进采购合同。", "采购合同改到明天。", "计划跟进采购合同。", true},
		{"resolved made active", "报销问题已经解决。", "", "需要跟进报销问题。", true},
		{"correction reported", "需要提交验收报告。", "验收报告取消了。", "提交验收报告的安排已取消。", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := []digestLine{{ID: "clip-a", At: 1, End: 2, Text: tc.source}}
			if tc.correction != "" {
				lines = append(lines, digestLine{ID: "clip-b", At: 3, End: 4, Text: tc.correction})
			}
			evidence := []string{"clip-a"}
			if tc.correction != "" && recordModelHasCancellationCue(tc.summary) {
				evidence = append(evidence, "clip-b")
			}
			response, err := json.Marshal(recordChapterWireDigest{Title: "记录回顾", Chapters: []recordChapterWire{{
				Title: "话题回顾", StartID: "clip-a", EndID: lines[len(lines)-1].ID, Summary: tc.summary, Evidence: evidence,
			}}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = analyzeRecordChapters(t.Context(), lines, func(context.Context, string) (string, error) {
				return string(response), nil
			})
			if tc.reject && !errors.Is(err, errRecordModelV2Output) || !tc.reject && err != nil {
				t.Fatalf("reject=%t, err=%v", tc.reject, err)
			}
		})
	}
}

func TestAnalyzeRecordChaptersRejectsCredentialEvidenceAndMalformedShape(t *testing.T) {
	lines := chapterFixture()
	lines[1].Text = "门禁密码是 BluePond987。"
	credential := `{"title":"总览","chapters":[{"title":"项目","start_id":"clip-00","end_id":"clip-15","summary":"记录项目范围。","evidence":["clip-00","clip-01"]}]}`
	if _, err := analyzeRecordChapters(context.Background(), lines, func(context.Context, string) (string, error) {
		return credential, nil
	}); !errors.Is(err, errRecordModelV2Output) {
		t.Fatalf("credential evidence accepted: %v", err)
	}
	unknown := `{"title":"总览","extra":"bad","chapters":[]}`
	if _, err := analyzeRecordChapters(context.Background(), chapterFixture(), func(context.Context, string) (string, error) {
		return unknown, nil
	}); !errors.Is(err, errRecordModelV2Output) {
		t.Fatalf("unknown fields accepted: %v", err)
	}
}

func TestAnalyzeRecordChaptersContextAndCallErrorsFailClosed(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	if _, err := analyzeRecordChapters(ctx, chapterFixture(), func(context.Context, string) (string, error) {
		calls++
		return "", errors.New("upstream leaked password BluePond987")
	}); !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatalf("cancelled context was not handled before call: err=%v calls=%d", err, calls)
	}
	if _, err := analyzeRecordChapters(context.Background(), chapterFixture(), func(context.Context, string) (string, error) {
		return "", errors.New("upstream leaked password BluePond987")
	}); err == nil || strings.Contains(err.Error(), "BluePond987") || strings.Contains(err.Error(), "password") {
		t.Fatalf("model error leaked unsafe text: %v", err)
	}
}
