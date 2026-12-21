package mail

import (
	"strings"
	"testing"

	gomessage "github.com/emersion/go-message"
)

func TestMultipartPreview(t *testing.T) {
	boundary := "part_" + strings.Repeat("a", 64)
	start, end := "--"+boundary+"\r\n", "\r\n--"+boundary+"--\r\n"
	outer := "Content-Type: multipart/alternative; boundary=\"" + boundary + "\"\r\n\r\n"
	const plain = "Content-Type: text/plain; charset=utf-8\r\n\r\n"
	const encoded = "Content-Transfer-Encoding: quoted-printable\r\n" + plain
	part := start + encoded + "Ready=20to=20ship" + end
	html := "--alt\ncOnTeNt-TyPe: text/html\nContent-Transfer-Encoding: base64\n\nPHA+SGk8L3A+\n--alt--\n"
	file := start + "Content-Disposition: attachment; filename=notes.txt\r\n" + plain + "file only\r\n"
	for _, tc := range []struct{ name, header, body, want string }{
		{"declared", outer, part, "Ready to ship"},
		{"declared with preamble", outer, "--other\r\n" + plain + "Preamble\r\n" + part, "Ready to ship"},
		{"missing type", "\r\n", part, "Ready to ship"},
		{"missing header section", "", part, "Ready to ship"},
		{"wrong text type", plain, "\r\n" + part, "Ready to ship"},
		{"missing boundary", "Content-Type: multipart/mixed\r\n\r\n", "\r\n" + part, "Ready to ship"},
		{"wrong boundary", "Content-Type: multipart/alternative; boundary=other\r\n\r\n", part, "Ready to ship"},
		{"bad parameter", "Content-Type: multipart/mixed; boundary=bad value\r\n\r\n", part, "Ready to ship"},
		{"nested", "Content-Type: multipart/mixed; boundary=outer\r\n\r\n", "--outer\r\n" + plain + part + "\r\n--outer--\r\n", "Ready to ship"},
		{"LF and HTML", plain, html, "Hi"},
		{"file before text", outer, file + part, "Ready to ship"},
		{"only file", outer, "\r\n" + file + end, ""},
		{"only headers", plain, start + encoded, ""},
		{"partial header", plain, start + "Content-Transfer-Encoding: quoted-pr", ""},
		{"unknown encoding", plain, start + "Content-Transfer-Encoding: unknown\r\n" + plain + "data" + end, ""},
		{"normal sentence", plain, "Read about Content-Type: multipart/mixed.", "Read about Content-Type: multipart/mixed."},
		{"normal dashes", plain, "--release\r\nMeeting today", "--release Meeting today"},
		{"normal header example", plain, "Content-Type: text/plain", "Content-Type: text/plain"},
		{"dash signature", plain, "-- \r\nContent-Type: text/plain", "-- Content-Type: text/plain"},
		{"ordinary body without headers", "", "Meeting today", "Meeting today"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Snippet([]byte(tc.header), []byte(tc.body), false, SnippetRunes); got != tc.want {
				t.Errorf("list preview = %q, want %q", got, tc.want)
			}
			if tc.header == "" {
				return // Only the list fetch can omit the entire header section.
			}
			raw := []byte(tc.header + tc.body)
			if got := strings.Join(strings.Fields(TextFromRaw(raw)), " "); got != tc.want {
				t.Errorf("raw preview = %q, want %q", got, tc.want)
			}
			var msg MailMessage
			ParseMessage(raw, &msg)
			if got := strings.Join(strings.Fields(msg.Text), " "); got != tc.want {
				t.Errorf("full text = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMultipartPreviewBrokenHeaderSection(t *testing.T) {
	header := []byte("invalid field\r\n\r\n")
	body := []byte("Content-Type: text/html\r\n\r\n<p>Still readable</p>")
	if got := Snippet(header, body, false, SnippetRunes); got != "Still readable" {
		t.Fatalf("preview from self-contained body = %q", got)
	}
}

func TestMultipartPreviewCutBeforeReadableText(t *testing.T) {
	// The preamble starts with a blank line. Treating the body as another
	// whole message would turn every part header into default text/plain.
	const header = "Content-Type: multipart/alternative; boundary=b\r\n\r\n"
	body := "\r\n--b\r\nContent-Type: text/plain\r\n\r\n\r\n--b\r\nContent-Type: text/html\r\n\r\n" +
		"<style>" + strings.Repeat(" ", SnippetBytes) + "</style><p>Later</p>\r\n--b--\r\n"
	if got := Snippet([]byte(header), []byte(body[:SnippetBytes]), true, SnippetRunes); got != "" {
		t.Errorf("cut preview = %q, want empty", got)
	}
	if got := Snippet([]byte(header), []byte(body), false, SnippetRunes); got != "Later" {
		t.Errorf("complete preview = %q, want Later", got)
	}
}

func TestMultipartPreviewLongBoundaryMismatch(t *testing.T) {
	const header = "Content-Type: multipart/mixed; boundary=declared\r\n\r\n"
	const actual = "--observed\r\nContent-Type: text/plain\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n"
	const declared = "--declared\r\nContent-Type: text/plain\r\n\r\nFrom declared\r\n--declared--\r\n"
	for _, size := range []int{512, 5000} {
		padding := strings.Repeat(" ", size)
		for _, tc := range []struct{ name, body, want string }{
			{"different boundary", actual + "From=20observed" + padding + "\r\n--observed--\r\n", "From observed"},
			{"real boundary after preamble", actual + strings.Repeat("Preamble\r\n", size/8) + declared, "From declared"},
			{"only a similar delimiter", actual + "From=20observed\r\n--observed--\r\n" + padding + "\r\n--declared-extra\r\n", "From observed"},
			{"attachment", "--observed\r\nContent-Disposition: attachment; filename=notes.txt\r\nContent-Type: text/plain\r\n\r\nPrivate" + padding + "\r\n--observed--\r\n", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw := []byte(header + tc.body)
				if got := strings.TrimSpace(TextFromRaw(raw)); got != tc.want {
					t.Errorf("raw preview = %q, want %q", got, tc.want)
				}
				if got := Snippet([]byte(header), []byte(tc.body), false, SnippetRunes); got != tc.want {
					t.Errorf("snippet = %q, want %q", got, tc.want)
				}
				var msg MailMessage
				ParseMessage(raw, &msg)
				if got := strings.TrimSpace(msg.Text); got != tc.want {
					t.Errorf("full message = %q, want %q", got, tc.want)
				}
			})
		}
	}
}

func TestMultipartPreviewDoesNotPromoteAnIncompletePreamble(t *testing.T) {
	const header = "Content-Type: multipart/mixed; boundary=declared\r\n\r\n"
	const prefix = "--other\r\nContent-Type: text/plain\r\n\r\nPreamble\r\n"
	if got := Snippet([]byte(header), []byte(prefix), true, SnippetRunes); got != "" {
		t.Fatalf("truncated preamble became preview: %q", got)
	}
	// A budget smaller than the preamble must leave the declared parser
	// in charge, including the bytes the conflicting-prefix check consumed.
	body := prefix + strings.Repeat("preamble line\r\n", 64) + "--declared\r\nContent-Type: text/plain\r\n\r\nMessage\r\n--declared--\r\n"
	e, err := gomessage.Read(strings.NewReader(header + body))
	if err != nil {
		t.Fatal(err)
	}
	left := 300
	if got := strings.TrimSpace(textFromEntity(e, 0, false, &left)); got != "Message" || left > 0 {
		t.Fatalf("replayed message=%q, budget remaining=%d", got, left)
	}
}

func TestMultipartPreviewNestedMismatches(t *testing.T) {
	const header = "Content-Type: multipart/mixed; boundary=wrong-outer\r\n\r\n"
	const prefix = "--outer\r\nContent-Type: multipart/alternative; boundary=wrong-inner\r\n\r\n--inner\r\nContent-Type: text/plain\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\nMeeting=20notes\r\n"
	const body = prefix + "--inner--\r\n--outer--\r\n"
	raw := []byte(header + body)
	var msg MailMessage
	ParseMessage(raw, &msg)
	for k, got := range map[string]string{
		"preview":                 Snippet([]byte(header), []byte(body), false, SnippetRunes),
		"cut after closing lines": Snippet([]byte(header), []byte(body), true, SnippetRunes),
		"raw":                     TextFromRaw(raw),
		"full":                    msg.Text,
	} {
		if strings.TrimSpace(got) != "Meeting notes" {
			t.Errorf("%s returned %q", k, got)
		}
	}
	if got := Snippet([]byte(header), []byte(prefix), true, SnippetRunes); got != "" {
		t.Errorf("incomplete preamble leaked %q", got)
	}
}
