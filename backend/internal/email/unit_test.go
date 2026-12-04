package email_test

import (
	"bytes"
	"io"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/nandini7486/fincore/backend/internal/email"
)

func TestValidAddress(t *testing.T) {
	for _, ok := range []string{
		"alice@example.com",
		"a.b+receipts@sub.example.co.in",
		"x@y",
		"o'brien+tag@example.com",
	} {
		if !email.ValidAddress(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{
		"",
		"alice",
		"Alice <alice@example.com>",          // a display name
		"<alice@example.com>",                // angle brackets
		"alice@example.com (Alice)",          // a comment
		"alice@example.com, bob@example.com", // two recipients
		"alice@example.com\r\nBcc: x@evil.test",
		"alice@example.com\nBcc: x@evil.test",
		"alice@example.com\rX",
		"alice@exa\x00mple.com",
		// net/mail accepts these unquoted: only our own check stops them.
		"alice\u0085@example.com", // NEL, a C1 control and a line break
		"alice@exa\u0085mple.com",
		"alice\u2028@example.com", // line separator
		"alice\u2029@example.com", // paragraph separator
		"alice@example.com\t",
		"alice@\xffexample.com",
		strings.Repeat("a", 250) + "@b.cd", // over 254 bytes
		"zoë@example.com",                  // non-ASCII: no SMTPUTF8 here
		"alice @example.com",
	} {
		if email.ValidAddress(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCleanName(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"Alice", "Alice"},
		{"  Alice   Smith ", "Alice Smith"},
		{"Mallory\r\nBcc: victim@example.com", "Mallory Bcc: victim@example.com"},
		{"Mallory\n\nYour account is locked. Visit evil.test", "Mallory Your account is locked. Visit evil.test"},
		{"Ali‮ecila", "Ali ecila"},          // right-to-left override
		{"Ali​ce", "Ali ce"},                // zero-width space (format character)
		{"Bob\x00\x07\x1b[31m", "Bob [31m"}, // NUL, bell, escape
		{"\xff\xfeBob", "Bob"},              // invalid UTF-8
		{"", "there"},
		{"\r\n\t", "there"},
		{"Zoë Ñandú ₹", "Zoë Ñandú ₹"},
		{"Mallory\u0085Bcc: x", "Mallory Bcc: x"},       // NEL
		{"Mallory\u2028\u2029Bcc: x", "Mallory Bcc: x"}, // line and paragraph separators
	} {
		if got := email.CleanName(c.in); got != c.want {
			t.Errorf("CleanName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	long := email.CleanName(strings.Repeat("é", 500))
	if n := len([]rune(long)); n != 80 || !strings.HasSuffix(long, "…") {
		t.Errorf("a 500-character name became %d characters: %q", n, long)
	}
}

func build(t *testing.T, m email.Message) []byte {
	t.Helper()
	raw, err := email.Build("receipts@fincore.test", m)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

var sample = email.Message{
	ID:      "0b6d3c7e-3f6a-4c7e-9f00-1a2b3c4d5e6f",
	To:      "bob@example.com",
	Subject: "Payment received: ₹2,500.00",
	Body:    "Hi Bob,\n\nYou received ₹2,500.00 from Alice.\n.\n" + strings.Repeat("long line ", 30) + "\n=3D not an escape\n",
	Created: time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC),
}

// The message parses, every header is what we set, and the subject and body
// decode back to exactly the text queued.
func TestBuildRoundTrips(t *testing.T) {
	raw := build(t, sample)
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"From":                      "FinCore <receipts@fincore.test>",
		"To":                        "bob@example.com",
		"Date":                      "Fri, 04 Dec 2026 06:00:00 +0000",
		"Message-Id":                "<0b6d3c7e-3f6a-4c7e-9f00-1a2b3c4d5e6f@fincore.test>",
		"Mime-Version":              "1.0",
		"Content-Type":              "text/plain; charset=utf-8",
		"Content-Transfer-Encoding": "quoted-printable",
		"Auto-Submitted":            "auto-generated",
	}
	for k, v := range want {
		if got := msg.Header.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if len(msg.Header) != len(want)+1 { // + Subject
		t.Errorf("headers %v: want exactly %d", msg.Header, len(want)+1)
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if err != nil || subject != sample.Subject {
		t.Errorf("subject decodes to %q, %v", subject, err)
	}
	body, err := io.ReadAll(quotedprintable.NewReader(msg.Body))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.ReplaceAll(string(body), "\r\n", "\n"); got != sample.Body {
		t.Errorf("body decodes to %q", got)
	}
	// SMTP needs CRLF everywhere and lines of at most 998 bytes; quoted-
	// printable keeps them at 76.
	for i, line := range strings.Split(string(raw), "\r\n") {
		if strings.ContainsAny(line, "\r\n") {
			t.Fatalf("line %d has a bare CR or LF: %q", i, line)
		}
		if len(line) > 78 {
			t.Fatalf("line %d is %d bytes", i, len(line))
		}
	}
}

// No field can add a header: a line break anywhere is refused, and the
// subject's encoding cannot smuggle one in.
func TestBuildRefusesHeaderInjection(t *testing.T) {
	inject := "\r\nBcc: victim@example.com"
	for name, m := range map[string]email.Message{
		"To":         {ID: sample.ID, To: "bob@example.com" + inject, Subject: "x", Created: sample.Created},
		"To LF":      {ID: sample.ID, To: "bob@example.com\nBcc: victim@example.com", Subject: "x", Created: sample.Created},
		"Message-ID": {ID: sample.ID + inject, To: "bob@example.com", Subject: "x", Created: sample.Created},
		"To name":    {ID: sample.ID, To: "Bob <bob@example.com>", Subject: "x", Created: sample.Created},
	} {
		if raw, err := email.Build("receipts@fincore.test", m); err == nil {
			t.Errorf("%s: built %q", name, raw)
		}
	}
	for _, from := range []string{"receipts@fincore.test" + inject, "FinCore <receipts@fincore.test>", ""} {
		if _, err := email.Build(from, sample); err == nil {
			t.Errorf("from %q accepted", from)
		}
	}
	// The subject is ours, but even a line break in it is encoded, not sent.
	m := sample
	m.Subject = "Payment" + inject
	raw := build(t, m)
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if msg.Header.Get("Bcc") != "" || bytes.Contains(raw, []byte("\r\nBcc:")) {
		t.Fatalf("a Bcc header got through:\n%s", raw)
	}
}

func TestDefaultBackoff(t *testing.T) {
	for _, c := range []struct {
		attempts int
		want     time.Duration
	}{{0, 30 * time.Second}, {1, 30 * time.Second}, {2, time.Minute}, {3, 2 * time.Minute}, {7, 32 * time.Minute}, {8, time.Hour}, {9, time.Hour}, {1 << 20, time.Hour}} {
		if got := email.DefaultBackoff(c.attempts); got != c.want {
			t.Errorf("DefaultBackoff(%d) = %v, want %v", c.attempts, got, c.want)
		}
	}
}

func TestIST(t *testing.T) {
	if got := email.IST(time.Date(2026, 12, 4, 18, 45, 0, 0, time.UTC)); got != "5 Dec 2026, 00:15 IST" {
		t.Fatalf("IST = %q", got)
	}
}
