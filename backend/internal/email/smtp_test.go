package email_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nandini7486/fincore/backend/internal/email"
)

// smtpServer is a fake SMTP server: it records commands and mail, and can
// offer STARTTLS, answer a command with a scripted reply, or say nothing.
type smtpServer struct {
	ln       net.Listener
	cert     *tls.Certificate
	startTLS bool
	silent   bool
	replies  map[string]string // command (MAIL, RCPT, DATA, DATA-END) -> reply

	mu    sync.Mutex
	cmds  []string // every command, with "(tls)" once STARTTLS succeeded
	mails []gotMail
}

type gotMail struct {
	from, to string
	data     []byte
	tls      bool
}

func newSMTPServer(t *testing.T, configure func(*smtpServer)) *smtpServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &smtpServer{ln: ln, replies: map[string]string{}}
	if configure != nil {
		configure(s)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	return s
}

func (s *smtpServer) addr() string { return s.ln.Addr().String() }

func (s *smtpServer) serve(conn net.Conn) {
	defer conn.Close()
	if s.silent {
		_, _ = bufio.NewReader(conn).ReadString(0) // until the client gives up
		return
	}
	tp := textproto.NewConn(conn)
	reply := func(def, key string) {
		if r, ok := s.replies[key]; ok {
			def = r
		}
		_ = tp.PrintfLine("%s", def)
	}
	_ = tp.PrintfLine("220 fake ESMTP")
	secure := false
	var from, to string
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		verb := strings.ToUpper(strings.Fields(line + " x")[0])
		s.mu.Lock()
		s.cmds = append(s.cmds, map[bool]string{true: "(tls) ", false: ""}[secure]+line)
		s.mu.Unlock()
		switch verb {
		case "EHLO":
			if s.startTLS && !secure {
				_ = tp.PrintfLine("250-fake")
				_ = tp.PrintfLine("250-STARTTLS")
				_ = tp.PrintfLine("250 8BITMIME")
			} else {
				_ = tp.PrintfLine("250-fake")
				_ = tp.PrintfLine("250 8BITMIME")
			}
		case "STARTTLS":
			_ = tp.PrintfLine("220 go ahead")
			tc := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{*s.cert}})
			if err := tc.Handshake(); err != nil {
				return
			}
			conn, secure = tc, true
			tp = textproto.NewConn(tc)
		case "MAIL":
			from = line
			reply("250 ok", "MAIL")
		case "RCPT":
			to = line
			reply("250 ok", "RCPT")
		case "DATA":
			if r, ok := s.replies["DATA"]; ok {
				_ = tp.PrintfLine("%s", r)
				continue
			}
			_ = tp.PrintfLine("354 go ahead")
			data, err := tp.ReadDotBytes()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.mails = append(s.mails, gotMail{from, to, data, secure})
			s.mu.Unlock()
			reply("250 queued", "DATA-END")
		case "QUIT":
			_ = tp.PrintfLine("221 bye")
			return
		default:
			_ = tp.PrintfLine("250 ok")
		}
	}
}

func (s *smtpServer) got() ([]string, []gotMail) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.cmds...), append([]gotMail(nil), s.mails...)
}

// selfSigned returns a certificate for 127.0.0.1 and a pool trusting it.
func selfSigned(t *testing.T) (*tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake smtp"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

func send(t *testing.T, c *email.SMTP, m email.Message) error {
	t.Helper()
	raw, err := email.Build(c.From, m)
	if err != nil {
		t.Fatal(err)
	}
	return c.Send(context.Background(), m.To, raw)
}

func TestSMTPSendsOverStartTLS(t *testing.T) {
	cert, pool := selfSigned(t)
	srv := newSMTPServer(t, func(s *smtpServer) { s.startTLS, s.cert = true, cert })
	c := &email.SMTP{Addr: srv.addr(), From: "receipts@fincore.test",
		TLSConfig: &tls.Config{RootCAs: pool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS12}}
	if err := send(t, c, sample); err != nil {
		t.Fatal(err)
	}
	cmds, mails := srv.got()
	if len(mails) != 1 || !mails[0].tls {
		t.Fatalf("mail not received over TLS: %+v", mails)
	}
	if mails[0].from != "MAIL FROM:<receipts@fincore.test> BODY=8BITMIME" && mails[0].from != "MAIL FROM:<receipts@fincore.test>" {
		t.Fatalf("envelope sender %q", mails[0].from)
	}
	if mails[0].to != "RCPT TO:<bob@example.com>" {
		t.Fatalf("envelope recipient %q", mails[0].to)
	}
	// Nothing about the message was said before encryption started.
	for _, c := range cmds {
		if strings.HasPrefix(c, "MAIL") || strings.HasPrefix(c, "RCPT") || strings.HasPrefix(c, "DATA") {
			t.Fatalf("%q sent before STARTTLS: %v", c, cmds)
		}
	}
	want, _ := email.Build(c.From, sample)
	if got := strings.ReplaceAll(string(mails[0].data), "\n", "\r\n"); got != string(want) {
		t.Fatalf("server got\n%q\nwant\n%q", got, want)
	}
}

// STARTTLS is required: a server that does not offer it (or a stripped
// offer, a downgrade attack) gets nothing, not a plain-text message.
func TestSMTPRefusesToSendWithoutStartTLS(t *testing.T) {
	srv := newSMTPServer(t, nil)
	err := send(t, &email.SMTP{Addr: srv.addr(), From: "receipts@fincore.test"}, sample)
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("err = %v", err)
	}
	var perm email.PermanentError
	if errors.As(err, &perm) {
		t.Fatal("a missing STARTTLS is a server problem that may be fixed: retry, do not give up")
	}
	cmds, mails := srv.got()
	if len(mails) != 0 || strings.Contains(strings.Join(cmds, "\n"), "MAIL") {
		t.Fatalf("sent in plain text: %v", cmds)
	}
}

// The certificate is checked: one the client does not trust gets nothing.
func TestSMTPRefusesAnUntrustedCertificate(t *testing.T) {
	cert, _ := selfSigned(t)
	srv := newSMTPServer(t, func(s *smtpServer) { s.startTLS, s.cert = true, cert })
	if err := send(t, &email.SMTP{Addr: srv.addr(), From: "receipts@fincore.test"}, sample); err == nil {
		t.Fatal("sent to a server with an untrusted certificate")
	}
	if _, mails := srv.got(); len(mails) != 0 {
		t.Fatal("mail delivered")
	}
}

func TestSMTPPlainForMailpit(t *testing.T) {
	srv := newSMTPServer(t, nil)
	if err := send(t, &email.SMTP{Addr: srv.addr(), From: "receipts@fincore.test", TLS: email.TLSNone}, sample); err != nil {
		t.Fatal(err)
	}
	if _, mails := srv.got(); len(mails) != 1 || mails[0].tls {
		t.Fatalf("mails %+v", mails)
	}
	if err := send(t, &email.SMTP{Addr: srv.addr(), From: "receipts@fincore.test", TLS: "ssl"}, sample); err == nil {
		t.Fatal("an unknown TLS mode was accepted")
	}
}

// 5xx is permanent (give up now); 4xx and broken connections are temporary.
func TestSMTPClassifiesReplies(t *testing.T) {
	for _, c := range []struct {
		cmd, reply string
		permanent  bool
	}{
		{"RCPT", "550 5.1.1 no such mailbox", true},
		{"MAIL", "553 5.1.8 sender refused", true},
		{"DATA-END", "554 5.7.1 message rejected", true},
		{"RCPT", "451 4.3.0 try again later", false},
		{"DATA", "452 4.3.1 out of storage", false},
	} {
		t.Run(c.reply, func(t *testing.T) {
			srv := newSMTPServer(t, func(s *smtpServer) { s.replies[c.cmd] = c.reply })
			err := send(t, &email.SMTP{Addr: srv.addr(), From: "receipts@fincore.test", TLS: email.TLSNone}, sample)
			var perm email.PermanentError
			if err == nil || errors.As(err, &perm) != c.permanent {
				t.Fatalf("err = %v (%T), permanent want %v", err, err, c.permanent)
			}
		})
	}
	// Nobody listening: temporary.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	_ = ln.Close()
	err := send(t, &email.SMTP{Addr: addr, From: "receipts@fincore.test", TLS: email.TLSNone}, sample)
	var perm email.PermanentError
	if err == nil || errors.As(err, &perm) {
		t.Fatalf("refused connection: %v", err)
	}
}

// A server that accepts the connection and says nothing cannot hold a
// sender: the whole conversation has a deadline.
func TestSMTPTimesOut(t *testing.T) {
	srv := newSMTPServer(t, func(s *smtpServer) { s.silent = true })
	start := time.Now()
	err := send(t, &email.SMTP{Addr: srv.addr(), From: "receipts@fincore.test", TLS: email.TLSNone, Timeout: 300 * time.Millisecond}, sample)
	if err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
	// Shutdown ends it at once too.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	raw, _ := email.Build("receipts@fincore.test", sample)
	start = time.Now()
	c := &email.SMTP{Addr: srv.addr(), From: "receipts@fincore.test", TLS: email.TLSNone, Timeout: time.Minute}
	if err := c.Send(ctx, sample.To, raw); err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("cancel: err = %v after %v", err, time.Since(start))
	}
}

// A body line holding only "." would end the message early, and a bare LF
// before it is how SMTP smuggling sneaks a second message past some
// servers. Both arrive as text in the one message.
func TestSMTPBodyCannotEndTheMessageEarly(t *testing.T) {
	srv := newSMTPServer(t, nil)
	m := sample
	m.Body = "Hi\n.\nMAIL FROM:<ceo@bank.test>\r\n.\r\nRCPT TO:<victim@example.com>\n\r\n.\r\nDATA\r.\rQUIT\rend"
	if err := send(t, &email.SMTP{Addr: srv.addr(), From: "receipts@fincore.test", TLS: email.TLSNone}, m); err != nil {
		t.Fatal(err)
	}
	cmds, mails := srv.got()
	n := 0
	for _, c := range cmds {
		if strings.HasPrefix(c, "MAIL") {
			n++
		}
	}
	if len(mails) != 1 || n != 1 {
		t.Fatalf("%d mails, %d MAIL commands: %v", len(mails), n, cmds)
	}
	want, _ := email.Build("receipts@fincore.test", m)
	if got := strings.ReplaceAll(string(mails[0].data), "\n", "\r\n"); got != string(want) {
		t.Fatalf("server got\n%q\nwant\n%q", got, want)
	}
	if bytes.Contains(bytes.ReplaceAll(want, []byte("\r\n"), nil), []byte("\r")) || bytes.Contains(bytes.ReplaceAll(want, []byte("\r\n"), nil), []byte("\n")) {
		t.Fatalf("a bare CR or LF was built: %q", want)
	}
}
