// Package email sends payment receipts and security emails (ADR 0017).
//
// Outbox handlers queue one email_messages row per email, in the outbox
// transaction, with the address, subject and body fixed. A Sender then sends
// queued messages over SMTP, outside any transaction, retrying temporary
// failures.
package email

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
	_ "time/tzdata" // IST is formatted even where the image has no zoneinfo
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/money"
	"github.com/nandini7486/fincore/backend/internal/outbox"
	"github.com/nandini7486/fincore/backend/internal/payments"
	"github.com/nandini7486/fincore/backend/internal/platform/ids"
)

// Kinds of email; email_messages.kind.
const (
	KindPaymentSent          = "payment.sent"
	KindPaymentReceived      = "payment.received"
	KindTopUpReceived        = "topup.received"
	KindSessionsEnded        = "security.sessions_ended"
	KindPasswordChanged      = "security.password_changed"
	KindWebhookCreated       = "security.webhook_created"
	KindWebhookSecretRotated = "security.webhook_secret_rotated"
	invalidRecipient         = "invalid recipient address"
	maxNameRunes             = 80
	maxURLRunes              = 300
	receiptFooter            = "You get receipts because they are turned on. To stop them, turn off \"Email receipts\" in the FinCore dashboard. Security emails are always sent."
	securityFooter           = "This is a security email. It is always sent, even when receipts are turned off."
)

// Handlers returns the outbox handlers that queue emails. With enabled
// false (no SMTP server configured) nothing is queued, and the security
// events, which only email acts on, are acknowledged so they are not
// retried forever.
func Handlers(enabled bool) map[string]outbox.Handler {
	if !enabled {
		return map[string]outbox.Handler{
			outbox.SessionsEnded:        outbox.Ignore,
			outbox.PasswordChanged:      outbox.Ignore,
			outbox.WebhookCreated:       outbox.Ignore,
			outbox.WebhookSecretRotated: outbox.Ignore,
		}
	}
	return map[string]outbox.Handler{
		outbox.PaymentSucceeded:     queueReceipts,
		outbox.TopUpSucceeded:       queueReceipts,
		outbox.SessionsEnded:        queueSecurity,
		outbox.PasswordChanged:      queueSecurity,
		outbox.WebhookCreated:       queueSecurity,
		outbox.WebhookSecretRotated: queueSecurity,
	}
}

// person is a user as an email needs them.
type person struct {
	id, name, address string
	receipts          bool
}

// queueReceipts queues the sender's and the receiver's receipts for a
// payment or a top-up, for those who have receipts turned on.
func queueReceipts(ctx context.Context, tx pgx.Tx, e outbox.Event) error {
	var ev outbox.SucceededEvent
	if err := json.Unmarshal(e.Payload, &ev); err != nil {
		return fmt.Errorf("decode %s payload: %w", e.Type, err)
	}
	if (ev.Type != string(payments.Transfer) && ev.Type != string(payments.TopUp)) || !ids.IsUUID(ev.PaymentID) ||
		!ids.IsUUID(ev.SenderAccountID) || !ids.IsUUID(ev.ReceiverAccountID) || ev.AmountMinor <= 0 {
		return fmt.Errorf("%s payload is incomplete or invalid", e.Type)
	}
	// The treasury (a top-up's sender) has no owner: LEFT JOIN.
	var s, r struct {
		id, name, address *string
		receipts          *bool
	}
	err := tx.QueryRow(ctx, `
		SELECT su.id, su.name, su.email, su.email_receipts, ru.id, ru.name, ru.email, ru.email_receipts
		FROM accounts sa
		LEFT JOIN users su ON su.id = sa.user_id
		JOIN accounts ra ON ra.id = $2
		LEFT JOIN users ru ON ru.id = ra.user_id
		WHERE sa.id = $1`, ev.SenderAccountID, ev.ReceiverAccountID,
	).Scan(&s.id, &s.name, &s.address, &s.receipts, &r.id, &r.name, &r.address, &r.receipts)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("accounts of payment %s not found", ev.PaymentID)
	}
	if err != nil {
		return fmt.Errorf("look up payment parties: %w", err)
	}
	if r.id == nil {
		return fmt.Errorf("receiver account %s has no owner", ev.ReceiverAccountID)
	}
	receiver := person{*r.id, *r.name, *r.address, *r.receipts}
	when := e.CreatedAt
	amount := money.FormatINR(ev.AmountMinor)

	if ev.Type == string(payments.TopUp) {
		if !receiver.receipts {
			return nil
		}
		return queue(ctx, tx, e.ID, KindTopUpReceived, receiver, "Money added: "+amount, fmt.Sprintf(
			"%s was added to your account ending %s.\n\nPayment ID: %s\nTime: %s",
			amount, tail(ev.ReceiverAccountID), ev.PaymentID, IST(when)), receiptFooter)
	}
	if s.id == nil {
		return fmt.Errorf("sender account %s has no owner", ev.SenderAccountID)
	}
	sender := person{*s.id, *s.name, *s.address, *s.receipts}
	if sender.receipts {
		if err := queue(ctx, tx, e.ID, KindPaymentSent, sender, "Payment sent: "+amount, fmt.Sprintf(
			"You sent %s to %s.\n\nFrom your account ending %s\nPayment ID: %s\nTime: %s",
			amount, CleanName(receiver.name), tail(ev.SenderAccountID), ev.PaymentID, IST(when)), receiptFooter); err != nil {
			return err
		}
	}
	if receiver.receipts {
		return queue(ctx, tx, e.ID, KindPaymentReceived, receiver, "Payment received: "+amount, fmt.Sprintf(
			"You received %s from %s.\n\nTo your account ending %s\nPayment ID: %s\nTime: %s",
			amount, CleanName(sender.name), tail(ev.ReceiverAccountID), ev.PaymentID, IST(when)), receiptFooter)
	}
	return nil
}

// queueSecurity queues the email for a security event. These cannot be
// turned off.
func queueSecurity(ctx context.Context, tx pgx.Tx, e outbox.Event) error {
	var ev outbox.SecurityEvent
	if err := json.Unmarshal(e.Payload, &ev); err != nil {
		return fmt.Errorf("decode %s payload: %w", e.Type, err)
	}
	if !ids.IsUUID(ev.UserID) || ev.At.IsZero() {
		return fmt.Errorf("%s payload is incomplete or invalid", e.Type)
	}
	var u person
	err := tx.QueryRow(ctx, `SELECT id, name, email, email_receipts FROM users WHERE id = $1`, ev.UserID).
		Scan(&u.id, &u.name, &u.address, &u.receipts)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("user %s not found", ev.UserID)
	}
	if err != nil {
		return fmt.Errorf("look up user: %w", err)
	}
	when := IST(ev.At)
	switch e.Type {
	case outbox.SessionsEnded:
		return queue(ctx, tx, e.ID, KindSessionsEnded, u, "Security alert: you were signed out everywhere", fmt.Sprintf(
			"At %s a sign-in token for your account was used a second time. Tokens are used once, so it may have been copied. "+
				"To be safe, we signed you out on every device.\n\n"+
				"Sign in again with your password. If you did not expect this, change your password after signing in.", when), securityFooter)
	case outbox.PasswordChanged:
		return queue(ctx, tx, e.ID, KindPasswordChanged, u, "Security alert: your password was changed", fmt.Sprintf(
			"At %s the password of your FinCore account was changed, and every other device was signed out.\n\n"+
				"If this was you, there is nothing to do. If it was not, ask your administrator to reset your password at once.", when), securityFooter)
	case outbox.WebhookCreated:
		return queue(ctx, tx, e.ID, KindWebhookCreated, u, "Security alert: a webhook was added", fmt.Sprintf(
			"At %s a webhook was added to your account:\n\n    %s\n\n"+
				"FinCore will send it the details of every payment to or from your accounts. "+
				"If you did not add it, remove it in the dashboard and sign out everywhere.", when, cleanURL(ev.URL)), securityFooter)
	case outbox.WebhookSecretRotated:
		return queue(ctx, tx, e.ID, KindWebhookSecretRotated, u, "Security alert: a webhook secret was changed", fmt.Sprintf(
			"At %s the signing secret of this webhook was changed:\n\n    %s\n\n"+
				"The old secret keeps working for 24 hours. If you did not change it, rotate it again and sign out everywhere.",
			when, cleanURL(ev.URL)), securityFooter)
	}
	return fmt.Errorf("no security email for %s", e.Type)
}

// queue inserts one message. An address that is not a plain address is
// stored as failed and never sent (ADR 0017: header injection).
func queue(ctx context.Context, tx pgx.Tx, eventID, kind string, to person, subject, text, footer string) error {
	body := fmt.Sprintf("Hi %s,\n\n%s\n\n-- \nFinCore\n%s\n", CleanName(to.name), text, footer)
	status, lastErr, address := "pending", (*string)(nil), to.address
	if !ValidAddress(address) {
		msg := invalidRecipient
		status, lastErr, address = "failed", &msg, stripControl(address, 320)
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO email_messages (user_id, event_id, kind, to_address, subject, body, status, last_error)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (event_id, kind) DO NOTHING`,
		to.id, eventID, kind, address, subject, body, status, lastErr)
	if err != nil {
		return fmt.Errorf("queue %s email: %w", kind, err)
	}
	return nil
}

// ValidAddress reports whether s is a plain address (no display name, no
// comment) of printable ASCII that may go in a To header and RCPT TO.
// net/mail alone accepts some Unicode line breaks (NEL, U+2028), and this
// sender does not offer SMTPUTF8, so anything outside ! to ~ is refused.
func ValidAddress(s string) bool {
	if s == "" || len(s) > 254 || strings.ContainsFunc(s, func(r rune) bool { return r < '!' || r > '~' }) {
		return false
	}
	a, err := mail.ParseAddress(s)
	return err == nil && a.Name == "" && a.Address == s
}

// CleanName makes a user's name safe to show in an email: no control
// characters (line breaks could fake extra lines) and no direction
// overrides (U+202E can make a name read backwards), at most 80 characters.
func CleanName(s string) string {
	s = stripControl(s, 4*maxNameRunes)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > maxNameRunes {
		s = string([]rune(s)[:maxNameRunes-1]) + "…"
	}
	if s == "" {
		return "there"
	}
	return s
}

func cleanURL(s string) string {
	s = strings.Join(strings.Fields(stripControl(s, 4*maxURLRunes)), "")
	if utf8.RuneCountInString(s) > maxURLRunes {
		s = string([]rune(s)[:maxURLRunes-1]) + "…"
	}
	return s
}

// stripControl replaces control and format characters (which include the
// bidirectional controls) and line and paragraph separators with a space, and cuts s to at most n bytes.
func stripControl(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) || r == utf8.RuneError {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, " "))
	for len(s) > n {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

// tail is the last 4 characters of an account ID, as shown in receipts.
func tail(accountID string) string { return accountID[len(accountID)-4:] }

var ist = mustZone("Asia/Kolkata")

func mustZone(name string) *time.Location {
	l, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return l
}

// IST formats t as "4 Dec 2026, 11:30 IST".
func IST(t time.Time) string { return t.In(ist).Format("2 Jan 2006, 15:04") + " IST" }
