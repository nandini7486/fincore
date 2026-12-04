package email

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"time"
)

// TLS modes for SMTP.
const (
	TLSStartTLS = "starttls" // required: refuse to send if the server does not offer it
	TLSNone     = "none"     // plain text: Mailpit on Docker's private network only
)

// SMTP sends messages to one SMTP server (a relay or Mailpit).
type SMTP struct {
	Addr     string // host:port
	From     string // envelope sender and From header
	TLS      string // TLSStartTLS (default) or TLSNone
	Username string // optional; PLAIN auth, which Go refuses without TLS except to localhost
	Password string
	// Timeout covers the whole conversation. Default 30s.
	Timeout time.Duration
	// TLSConfig overrides the STARTTLS settings (tests).
	TLSConfig *tls.Config
}

// PermanentError is a 5xx reply: sending again would get the same answer.
type PermanentError struct{ Err error }

func (e PermanentError) Error() string { return e.Err.Error() }
func (e PermanentError) Unwrap() error { return e.Err }

// Send delivers msg (from Build) to one recipient. A 5xx reply is returned
// as a PermanentError; anything else that fails is temporary.
func (s *SMTP) Send(ctx context.Context, to string, msg []byte) (err error) {
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	host, _, err := net.SplitHostPort(s.Addr)
	if err != nil {
		return fmt.Errorf("SMTP address: %w", err)
	}
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", s.Addr)
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() }) // shutdown ends a stuck conversation
	defer stop()

	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return classify(err)
	}
	defer c.Close()
	defer func() { err = classify(err) }()
	if err := c.Hello("fincore"); err != nil {
		return err
	}
	switch s.TLS {
	case TLSNone:
	case TLSStartTLS, "":
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("the SMTP server does not offer STARTTLS; not sending in plain text")
		}
		cfg := s.TLSConfig
		if cfg == nil {
			cfg = &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
		}
		if err := c.StartTLS(cfg); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown SMTP TLS mode %q", s.TLS)
	}
	if s.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", s.Username, s.Password, host)); err != nil {
			return err
		}
	}
	if err := c.Mail(s.From); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

func classify(err error) error {
	var te *textproto.Error
	if errors.As(err, &te) && te.Code >= 500 && te.Code <= 599 {
		return PermanentError{err}
	}
	return err
}
