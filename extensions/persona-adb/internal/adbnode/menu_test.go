package adbnode

import "testing"

func TestFindPasteMenuChinese(t *testing.T) {
	xmlDoc := `<?xml version='1.0' encoding='UTF-8'?>
<hierarchy><node index="0" text="" resource-id="android:id/content" class="android.widget.FrameLayout" bounds="[0,0][1080,2400]">
<node text="全选" class="android.widget.TextView" bounds="[120,1800][220,1860]"/>
<node text="粘贴" class="android.widget.TextView" bounds="[240,1800][340,1860]"/>
<node text="复制" bounds="[360,1800][460,1860]"/>
</node></hierarchy>`
	m, err := FindPasteMenu(xmlDoc)
	if err != nil {
		t.Fatalf("FindPasteMenu: %v", err)
	}
	if m.Label != "粘贴" {
		t.Fatalf("label = %q", m.Label)
	}
	if m.X != 290 || m.Y != 1830 {
		t.Fatalf("center = %d,%d want 290,1830", m.X, m.Y)
	}
}

func TestFindPasteMenuContentDescEnglish(t *testing.T) {
	xmlDoc := `<hierarchy><node text="" content-desc="Paste" bounds="[10,20][90,80]"/></hierarchy>`
	m, err := FindPasteMenu(xmlDoc)
	if err != nil {
		t.Fatalf("FindPasteMenu: %v", err)
	}
	if m.X != 50 || m.Y != 50 || m.Source != "content-desc" {
		t.Fatalf("got %+v", m)
	}
}

func TestFindPasteMenuMissing(t *testing.T) {
	xmlDoc := `<hierarchy><node text="复制" bounds="[0,0][10,10]"/></hierarchy>`
	if _, err := FindPasteMenu(xmlDoc); err == nil {
		t.Fatal("expected error when no Paste entry")
	}
}

func TestBoundsCenter(t *testing.T) {
	cases := []struct {
		b    string
		x, y int
		ok   bool
	}{
		{"[0,0][100,200]", 50, 100, true},
		{"[120,1800][340,1860]", 230, 1830, true},
		{"bad", 0, 0, false},
		{"[0,0][0,0]", 0, 0, false},
	}
	for _, c := range cases {
		x, y, ok := boundsCenter(c.b)
		if ok != c.ok || x != c.x || y != c.y {
			t.Errorf("boundsCenter(%q) = %d,%d,%v want %d,%d,%v", c.b, x, y, ok, c.x, c.y, c.ok)
		}
	}
}

func TestShellSingleQuote(t *testing.T) {
	got := shellSingleQuote("it's 中文")
	want := `'it'\''s 中文'`
	if got != want {
		t.Fatalf("quote = %q want %q", got, want)
	}
}
