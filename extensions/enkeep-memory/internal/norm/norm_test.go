package norm

import "testing"

func TestQ(t *testing.T) {
	cases := map[string]string{
		"Ｈｅｌｌｏ, World!": "helloworld",
		"上线​时间：周五。":     "上线时间周五",
		"  A-B  c ":     "abc",
	}
	for in, want := range cases {
		if got := Q(in); got != want {
			t.Errorf("Q(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMatch(t *testing.T) {
	line := "我们定了：发布窗口改到下周三晚上，回滚由值班同学负责。"
	cases := []struct {
		quote       string
		ok, partial bool
		name        string
	}{
		{"发布窗口改到下周三晚上", true, false, "substring"},
		{"发布窗口改到下周三晚上 ，", true, false, "punctuation ignored"},
		{"发布窗口……值班同学负责", true, true, "fragments in order"},
		{"值班同学负责……发布窗口", false, false, "fragments out of order"},
		{"发布窗口改到下周四", false, false, "changed content"},
		{"下周", false, false, "too short"},
	}
	for _, c := range cases {
		ok, partial := Match(c.quote, line)
		if ok != c.ok || partial != c.partial {
			t.Errorf("%s: Match(%q) = %v,%v want %v,%v", c.name, c.quote, ok, partial, c.ok, c.partial)
		}
	}
	if ok, _ := Match("好的", "好的"); !ok {
		t.Error("a short quote that is the whole line matches")
	}
}

func TestParse(t *testing.T) {
	l := Parse(7, "14:03 Quasar Mockel: the deploy is on Friday: confirmed")
	if l.N != 7 || l.Time != "14:03" || l.Speaker != "Quasar Mockel" || l.Body != "the deploy is on Friday: confirmed" {
		t.Fatalf("%+v", l)
	}
	if l := Parse(3, "09:00 我: 收到"); l.Speaker != Me || l.Body != "收到" {
		t.Fatalf("%+v", l)
	}
	if l := Parse(1, "no time here"); l.Speaker != "" || l.Body != "no time here" {
		t.Fatalf("%+v", l)
	}
}

func TestTokensAndJaccard(t *testing.T) {
	if n := Tokens("你好世界"); n != 4 {
		t.Errorf("Tokens(han) = %d", n)
	}
	if n := Tokens("abcdefg"); n != 2 {
		t.Errorf("Tokens(latin) = %d", n)
	}
	if j := Jaccard("每周二例会同步进度", "每周二例会同步进展"); j < 0.6 {
		t.Errorf("near duplicates: %v", j)
	}
	if j := Jaccard("每周二例会", "发布前需要审批"); j > 0.1 {
		t.Errorf("unrelated: %v", j)
	}
}

func TestBigramSetExactParity(t *testing.T) {
	refBigrams := func(s string) map[string]bool {
		q := Q(s)
		rs := []rune(q)
		out := map[string]bool{}
		for i := 0; i+1 < len(rs); i++ {
			out[string(rs[i:i+2])] = true
		}
		if len(rs) == 1 {
			out[q] = true
		}
		return out
	}
	refMetrics := func(a, b string) (shared int, jaccard, overlap float64) {
		ba, bb := refBigrams(a), refBigrams(b)
		for k := range ba {
			if bb[k] {
				shared++
			}
		}
		if len(ba) == 0 || len(bb) == 0 {
			if Q(a) == Q(b) {
				return shared, 1, 1
			}
			return shared, 0, 0
		}
		jaccard = float64(shared) / float64(len(ba)+len(bb)-shared)
		overlap = float64(shared) / float64(min(len(ba), len(bb)))
		return shared, jaccard, overlap
	}

	samples := []string{
		"",
		"   !!!   ",
		"a",
		"b",
		"中",
		"ab",
		"abcabcabc",
		"weekly release checklist before deploy",
		"weekly release checklist before rollout",
		"run smoke test before deployment",
		"每周二例会同步进度",
		"每周二例会同步进展",
		"Alpha-123 / Beta_456!",
	}
	sets := make([]BigramSet, len(samples))
	for i, s := range samples {
		sets[i] = NewBigramSet(s)
	}
	for i := range samples {
		for j := range samples {
			wantS, wantJ, wantO := refMetrics(samples[i], samples[j])
			if gotS := SharedSets(sets[i], sets[j]); gotS != wantS {
				t.Fatalf("SharedSets(%q, %q) = %d, want %d", samples[i], samples[j], gotS, wantS)
			}
			if gotJ := JaccardSets(sets[i], sets[j]); gotJ != wantJ {
				t.Fatalf("JaccardSets(%q, %q) = %.17g, want %.17g", samples[i], samples[j], gotJ, wantJ)
			}
			if gotO := OverlapSets(sets[i], sets[j]); gotO != wantO {
				t.Fatalf("OverlapSets(%q, %q) = %.17g, want %.17g", samples[i], samples[j], gotO, wantO)
			}
			for _, thr := range []float64{0.25, 0.5, 0.60, 0.85, 1.0} {
				if got, want := JaccardSetsAtLeast(sets[i], sets[j], thr), wantJ >= thr; got != want {
					t.Fatalf("JaccardSetsAtLeast(%q, %q, %.2f) = %v, want %v (J=%.17g)", samples[i], samples[j], thr, got, want, wantJ)
				}
			}
		}
	}
}
