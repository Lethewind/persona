package mail

import (
	"bytes"
	"testing"
)

func TestParseMessageMarksBodyDegradedWhenTruncatedAtMaxBodyBytes(t *testing.T) {
	exact := bytes.Repeat([]byte("a"), maxBodyBytes)

	t.Run("exact limit stays non-degraded", func(t *testing.T) {
		var raw bytes.Buffer
		raw.WriteString("Content-Type: text/plain; charset=utf-8\r\n\r\n")
		raw.Write(exact)
		var msg MailMessage
		ParseMessage(raw.Bytes(), &msg)
		if msg.BodyDegraded {
			t.Fatalf("BodyDegraded = true for exact %d-byte body, want false", maxBodyBytes)
		}
		if len(msg.Text) != maxBodyBytes {
			t.Fatalf("len(Text) = %d, want %d", len(msg.Text), maxBodyBytes)
		}
	})

	t.Run("single part exceeding limit marks degraded", func(t *testing.T) {
		var raw bytes.Buffer
		raw.WriteString("Content-Type: text/plain; charset=utf-8\r\n\r\n")
		raw.Write(exact)
		raw.WriteByte('b')
		var msg MailMessage
		ParseMessage(raw.Bytes(), &msg)
		if !msg.BodyDegraded {
			t.Fatalf("BodyDegraded = false for %d-byte body exceeding limit %d, want true", maxBodyBytes+1, maxBodyBytes)
		}
		if len(msg.Text) != maxBodyBytes {
			t.Fatalf("len(Text) = %d, want %d", len(msg.Text), maxBodyBytes)
		}
	})

	t.Run("second inline part dropped after budget exhausted marks degraded", func(t *testing.T) {
		var raw bytes.Buffer
		raw.WriteString("Content-Type: multipart/mixed; boundary=b\r\n\r\n")
		raw.WriteString("--b\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n")
		raw.Write(exact)
		raw.WriteString("\r\n--b\r\nContent-Type: text/plain; charset=utf-8\r\n\r\ntail\r\n--b--\r\n")
		var msg MailMessage
		ParseMessage(raw.Bytes(), &msg)
		if !msg.BodyDegraded {
			t.Fatalf("BodyDegraded = false when trailing part was dropped at cap, want true")
		}
		if len(msg.Text) != maxBodyBytes {
			t.Fatalf("len(Text) = %d, want %d", len(msg.Text), maxBodyBytes)
		}
	})
}
