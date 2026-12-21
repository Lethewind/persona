package bgmatch

import (
	"bufio"
	"strings"
	"testing"
)

func TestSplitLineBoundaries(t *testing.T) {
	const chunk = 256 << 10
	// Split both the marker and the outer type key across successive reads.
	start := `{"padding":"`
	middle := `","message":{"content":"<task-notification><result>`
	start += strings.Repeat("x", chunk-len(start)-strings.Index(middle, "notification")) + middle
	end := `</result></task-notification>"},"ty`
	start += strings.Repeat("y", 2*chunk-len(start)-len(end)) + end
	notice := start + `pe":"user"}` + "\n"
	var lines Lines
	for _, kind := range []string{"api-request-blob", "api-request-shape", "api-request", "tools-used"} {
		history := start + `pe":"` + kind + `"}` + "\n"
		r := bufio.NewReaderSize(strings.NewReader(history+notice), chunk)
		if line, n, err := lines.Read(r); err != nil || n != int64(len(history)) || line != nil {
			t.Fatalf("%s: returned %d bytes, consumed %d, err %v", kind, len(line), n, err)
		}
		line, n, err := lines.Read(r)
		if err != nil || n != int64(len(notice)) || string(line) != notice || !ParseEligible(line, true, false) {
			t.Fatalf("notification after %s: returned %d bytes, consumed %d, err %v", kind, len(line), n, err)
		}
	}
}

func TestSkipLargeRows(t *testing.T) {
	var lines Lines
	for _, row := range []string{
		`{"type":"api-request-blob","text":"<task-notification>` + strings.Repeat("x", 96<<10) + `"}`,
		`{"type":"tools-used","text":"<task-notification>` + strings.Repeat("x", 600<<10) + `"}`,
		`{"type":"user","text":"<task-notification>` + strings.Repeat("x", maxSplitLine) + `"}`,
	} {
		r := bufio.NewReaderSize(strings.NewReader(row+"\n{}\n"), 256<<10)
		if line, n, err := lines.Read(r); err != nil || n != int64(len(row)+1) || line != nil {
			t.Fatalf("returned %d bytes, consumed %d, err %v", len(line), n, err)
		}
		if line, _, err := lines.Read(r); err != nil || string(line) != "{}\n" {
			t.Fatal("lost the next row after skipping a large record")
		}
	}
}

func TestInvalidUTF8BeforeRecordType(t *testing.T) {
	for _, size := range []int{96 << 10, 600 << 10} {
		// Raw result bytes precede the outer type, as in truncated command output.
		prefix := `{"message":{"content":"<task-notification><task-id>job</task-id><status>completed</status><result>` +
			strings.Repeat("x", size) + "\xff\xfe" + `</result></task-notification>"},"type":"`
		for _, tc := range []struct {
			kind   string
			notify bool
		}{
			{"user", true}, {"attachment", true}, {"queue-operation", true},
			{"api-request-blob", false}, {"api-request-shape", false}, {"api-request", false}, {"tools-used", false},
		} {
			row := prefix + tc.kind + "\"}\n"
			var lines Lines
			line, n, err := lines.Read(bufio.NewReaderSize(strings.NewReader(row), 256<<10))
			if err != nil || n != int64(len(row)) || (line != nil) != tc.notify || tc.notify && string(line) != row {
				t.Errorf("%s (%d bytes): returned %d bytes, consumed %d, err %v", tc.kind, size, len(line), n, err)
			}
			if ParseEligible([]byte(row), true, false) != tc.notify {
				t.Errorf("%s (%d bytes): unexpected parse eligibility", tc.kind, size)
			}
		}
	}
}
