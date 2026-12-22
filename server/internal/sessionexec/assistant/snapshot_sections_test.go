package assistant

import "testing"

func TestSectionKeyDirectSnapshotASCIIColons(t *testing.T) {
	for _, tc := range []struct {
		line string
		want string
	}{
		{
			line: "- 等用户点「开始」的计划: 12-08 21:05 Fix bug (plan_1)",
			want: "- 等用户点「开始」的计划",
		},
		{
			line: "- Plans waiting for the user's Start: 12-08 21:05 Fix bug (plan_1)",
			want: "- Plans waiting for the user's Start",
		},
		{
			line: "- ユーザーの「開始」待ちの計画: 12-08 21:05 Fix bug (plan_1)",
			want: "- ユーザーの「開始」待ちの計画",
		},
		{
			line: "- Recent plan actions: 21:06 plan_1 started (starting) Fix bug [todo_1]",
			want: "- Recent plan actions",
		},
		{
			line: "- 最近已处理的计划: 21:06 plan_1 started (starting) Fix bug [todo_1]",
			want: "- 最近已处理的计划",
		},
		{
			line: "- Now: 2026-12-09 Wed 09:30 (Asia/Shanghai)",
			want: "- Now",
		},
		{
			line: "- 飞书未读会话 3 个（免打扰的不算）：group: hello",
			want: "- 飞书未读会话",
		},
	} {
		if got := SectionKey(tc.line); got != tc.want {
			t.Errorf("SectionKey(%q) = %q, want %q", tc.line, got, tc.want)
		}
	}
}
