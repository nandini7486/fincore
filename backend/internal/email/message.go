package email

import (
	"bytes"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"strings"
	"time"
)

// Message is one email as queued.
type Message struct {
	ID      string // email_messages.id; also the Message-ID
	To      string
	Subject string
	Body    string
	Created time.Time
}

// Build returns msg in RFC 5322 form, from the address from, with CRLF line
// endings: headers, then the body as quoted-printable UTF-8. It is the only
// place headers are written, and it refuses any header value holding a line
// break or other control character, so no field can add a header.
func Build(from string, msg Message) ([]byte, error) {
	if !ValidAddress(from) {
		return nil, fmt.Errorf("sender address %q is not a plain address", from)
	}
	if !ValidAddress(msg.To) {
		return nil, fmt.Errorf("%s", invalidRecipient)
	}
	domain := from[strings.LastIndexByte(from, '@')+1:]
	var b bytes.Buffer
	for _, h := range [][2]string{
		{"From", "FinCore <" + from + ">"},
		{"To", msg.To},
		{"Subject", mime.QEncoding.Encode("utf-8", msg.Subject)},
		{"Date", msg.Created.UTC().Format(time.RFC1123Z)},
		{"Message-ID", "<" + msg.ID + "@" + domain + ">"},
		{"MIME-Version", "1.0"},
		{"Content-Type", "text/plain; charset=utf-8"},
		{"Content-Transfer-Encoding", "quoted-printable"},
		// Tells mail servers and clients not to auto-reply (RFC 3834).
		{"Auto-Submitted", "auto-generated"},
	} {
		if strings.ContainsFunc(h[1], isControl) {
			return nil, fmt.Errorf("header %s holds a control character", h[0])
		}
		b.WriteString(h[0] + ": " + h[1] + "\r\n")
	}
	b.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&b)
	// Every line break becomes CRLF, a lone CR included: no bare CR or LF
	// reaches the server (SMTP smuggling relies on them).
	body := strings.NewReplacer("\r\n", "\r\n", "\r", "\r\n", "\n", "\r\n").Replace(msg.Body)
	if !strings.HasSuffix(body, "\r\n") {
		body += "\r\n" // SMTP ends the data with CRLF anyway; send exactly what was built
	}
	if _, err := qp.Write([]byte(body)); err != nil {
		return nil, err
	}
	if err := qp.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f }
